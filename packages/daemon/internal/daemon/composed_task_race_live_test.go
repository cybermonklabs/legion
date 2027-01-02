//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const composedOwnerLockNamespace int32 = 0x4F574E52

type composedOwnerHold struct {
	t     *testing.T
	issue string
	conn  *pgx.Conn
	tx    pgx.Tx
	done  bool
}

type composedRacer struct {
	name   string
	client *http.Client
	path   string
	body   any
}

type composedRaceAnswer struct {
	name   string
	status int
	body   []byte
}

func (f *composedOutside) holdIssueOwner(issue string) *composedOwnerHold {
	f.t.Helper()
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatalf("connect to Dispatch's database to hold %s's owner lock: %v", issue, err)
	}
	tx, err := conn.Begin(f.t.Context())
	if err != nil {
		_ = conn.Close(context.Background())
		f.t.Fatal(err)
	}
	if _, err := tx.Exec(f.t.Context(), `select pg_advisory_xact_lock($1::int4, hashtext($2::text))`,
		composedOwnerLockNamespace, "issue:"+issue); err != nil {
		_ = conn.Close(context.Background())
		f.t.Fatalf("hold %s's owner lock: %v", issue, err)
	}
	hold := &composedOwnerHold{t: f.t, issue: issue, conn: conn, tx: tx}
	f.t.Cleanup(hold.release)
	return hold
}

func (h *composedOwnerHold) queued() int {
	h.t.Helper()
	var waiting int
	if err := h.tx.QueryRow(h.t.Context(), `select count(*) from pg_locks
		where locktype = 'advisory' and not granted and objsubid = 2
		  and classid::int8 = ($1::int8 & 4294967295) and objid::int8 = (hashtext($2::text)::int8 & 4294967295)`,
		composedOwnerLockNamespace, "issue:"+h.issue).Scan(&waiting); err != nil {
		h.t.Fatalf("count the writes that wait for %s's owner lock: %v", h.issue, err)
	}
	return waiting
}

func (h *composedOwnerHold) release() {
	if h.done {
		return
	}
	h.done = true
	_ = h.tx.Rollback(context.Background())
	_ = h.conn.Close(context.Background())
}

func (f *composedOutside) raceInOrder(issue string, racers ...composedRacer) []composedRaceAnswer {
	f.t.Helper()
	hold := f.holdIssueOwner(issue)
	defer hold.release()
	base := hold.queued()
	answers := make([]chan composedRaceAnswer, len(racers))
	for i, racer := range racers {
		answers[i] = make(chan composedRaceAnswer, 1)
		go func(racer composedRacer, answer chan<- composedRaceAnswer) {
			status, body := f.sendUnchecked(racer.client, http.MethodPost, racer.path, racer.body)
			answer <- composedRaceAnswer{name: racer.name, status: status, body: body}
		}(racer, answers[i])
		testwait.WithinPolling(f.t, 20*time.Second, 10*time.Millisecond, "the request of "+racer.name+" to wait for "+issue+"'s owner lock", func() bool {
			select {
			case early := <-answers[i]:
				f.t.Fatalf("%s was answered %d %s while %s's owner lock was held", racer.name, early.status, early.body, issue)
			default:
			}
			return hold.queued() >= base+i+1
		})
	}
	hold.release()
	got := make([]composedRaceAnswer, len(racers))
	for i := range racers {
		got[i] = testwait.Receive(f.t, "the answer to "+racers[i].name, answers[i])
		evidence := map[string]any{"name": got[i].name, "status": got[i].status, "body": string(got[i].body)}
		if json.Valid(got[i].body) {
			evidence["body"] = json.RawMessage(got[i].body)
		}
		composedCapture(f.t, f.name+"-race-"+strings.ReplaceAll(racers[i].name, " ", "-")+".json", evidence,
			f.origin, "http://dispatch.example", f.board.base, "http://dispatch.example")
	}
	return got
}

func (f *composedOutside) sendUnchecked(client *http.Client, method, path string, input any) (int, []byte) {
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			return 0, []byte(err.Error())
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(context.Background(), method, f.origin+path, body)
	if err != nil {
		return 0, []byte(err.Error())
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return 0, []byte(fmt.Sprintf("%s %s: %v", method, path, err))
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return response.StatusCode, []byte(err.Error())
	}
	return response.StatusCode, answer
}

func oneTakeHolds(t *testing.T, answers []composedRaceAnswer) (composedRaceAnswer, composedGrant) {
	t.Helper()
	winner := slices.IndexFunc(answers, func(a composedRaceAnswer) bool { return a.status == http.StatusOK })
	for i, answer := range answers {
		if i != winner && answer.status == http.StatusOK {
			t.Fatalf("both the %s and the %s took the task: %s and %s", answers[winner].name, answer.name, answers[winner].body, answer.body)
		}
	}
	if winner < 0 {
		t.Fatalf("no racing take holds the task: %+v", answers)
	}
	var grant composedGrant
	if err := json.Unmarshal(answers[winner].body, &grant); err != nil || grant.Attempt == "" {
		t.Fatalf("the take of the %s answered %s (%v), want a grant", answers[winner].name, answers[winner].body, err)
	}
	for i, answer := range answers {
		if i == winner {
			continue
		}
		var refusal struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		if answer.status != http.StatusConflict || json.Unmarshal(answer.body, &refusal) != nil || refusal.Code != "RUN_REPORT_CONFLICT" ||
			!strings.Contains(refusal.Error, "held by team run "+grant.TeamRun) {
			t.Fatalf("the refused take of the %s answered %d %s, want a conflict that names the holder's team run %s", answer.name, answer.status, answer.body, grant.TeamRun)
		}
	}
	return answers[winner], grant
}
