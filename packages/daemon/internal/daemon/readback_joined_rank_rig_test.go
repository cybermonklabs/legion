package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type joinedRankScene struct {
	*joinedRig
	other           string
	watcher         string
	chain           string
	elsewhere       string
	queued          string
	queuedElsewhere string
}

func newJoinedRankScene(t *testing.T) *joinedRankScene {
	t.Helper()
	s := &joinedRankScene{}
	s.joinedRig = newJoinedRig(t, s.configure)
	return s
}

func (s *joinedRankScene) configure(r *ownerStepsRig) {
	r.t.Helper()
	r.cfg.AdmissionCap = 2
	tune := r.tune
	r.tune = func(o *overrides) {
		if tune != nil {
			tune(o)
		}
		edit := o.editIntakeSpec
		o.editIntakeSpec = func(spec *intake.ConsumerSpec) {
			if edit != nil {
				edit(spec)
			}
			spec.NakDelay, spec.NakDelayCap = 10*time.Millisecond, 40*time.Millisecond
			spec.GiveUpDeliveries, spec.GiveUpAfter = 3, 150*time.Millisecond
		}
	}
	project, first := r.cfg.Project, r.issues[0].key
	s.other = "OT" + randomSuffix(r.t)[:6]
	r.person(http.MethodPost, "/api/v2/projects", map[string]string{"key": s.other, "name": "Another board"}, http.StatusCreated, nil)
	var watcher, chain, elsewhere, queued, queuedElsewhere createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": s.other, "title": "Waits on the first issue"}, http.StatusCreated, &watcher)
	r.person(http.MethodPatch, "/api/v1/issues/"+watcher.Key, map[string]any{"blocked_by": []string{first}}, http.StatusOK, nil)
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "The chain above a queued root"}, http.StatusCreated, &chain)
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "Another chain"}, http.StatusCreated, &elsewhere)
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "Queued below the chain", "parent": chain.Key}, http.StatusCreated, &queued)
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": "Queued below another chain", "parent": elsewhere.Key}, http.StatusCreated, &queuedElsewhere)
	for _, key := range []string{queued.Key, queuedElsewhere.Key} {
		r.person(http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	}
	s.watcher, s.chain, s.elsewhere, s.queued, s.queuedElsewhere = watcher.Key, chain.Key, elsewhere.Key, queued.Key, queuedElsewhere.Key
	withoutRankOrderRoute(r)
}

func withoutRankOrderRoute(r *ownerStepsRig) {
	r.t.Helper()
	target, err := url.Parse(r.cfg.DispatchURL)
	if err != nil {
		r.t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	path := "/api/v2/projects/" + r.cfg.Project + "/rank-order"
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != path {
			forward.ServeHTTP(w, req)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": "NO_ROUTE", "error": "no route for GET " + path})
	}))
	r.t.Cleanup(front.Close)
	restarted := time.Now()
	r.dispatch.acceptProofsAt(front.URL)
	r.t.Logf("the scratch Dispatch restarted to accept proofs at the front proxy in %s", time.Since(restarted).Round(time.Millisecond))
	r.cfg.DispatchURL = front.URL
}

func (e joinedEvent) without(fields ...string) joinedEvent {
	copied := e.copy()
	for _, field := range fields {
		delete(copied.payload(), field)
	}
	return copied
}

func (e joinedEvent) payloadNumber(field string) (int64, bool) {
	value, found := e.payload()[field]
	if !found || value == nil {
		return 0, false
	}
	number, err := strconv.ParseInt(fmt.Sprint(value), 10, 64)
	return number, err == nil
}

func sameRankDecision(a, b *record.RankDecision) bool {
	return a != nil && b != nil && a.RequestedAt.Equal(b.RequestedAt) && a.ReadAt.Equal(b.ReadAt)
}

func (s *joinedRankScene) rankDecisionReading(wait time.Duration, after *record.RankDecision) (record.RankState, bool) {
	return s.rankSettled(wait, func(state record.RankState) bool {
		d := state.Decision
		if d == nil || state.Unread != nil || d.Committed != nil || after != nil && sameRankDecision(d, after) {
			return false
		}
		_, watched := d.ReadSet.Issues[s.watcher]
		return watched
	})
}

func (s *joinedRankScene) settingsUpdate() joinedEvent {
	s.t.Helper()
	events := s.projectEvents(s.cfg.Project)
	for i := len(events) - 1; i >= 0; i-- {
		if _, ordered := events[i].payload()["rank_order"]; events[i].typ() == "project.updated" && !ordered {
			return events[i]
		}
	}
	s.t.Fatalf("Dispatch stores no project.updated of %s without a committed order", s.cfg.Project)
	return nil
}

func (s *joinedRankScene) rootLines(ancestor string) []string {
	var roots []string
	for _, line := range loggedMessages(s.t, s.logs.String(), parentChangeQueuesRootLine) {
		if line["ancestor"] == ancestor {
			roots = append(roots, fmt.Sprint(line["issue"]))
		}
	}
	return roots
}

func joinedRankRead(project string) func(*http.Request) bool {
	return func(req *http.Request) bool {
		return req.Method == http.MethodPost && req.URL.Path == "/api/v2/projects/"+project+"/delivery-rank"
	}
}

func joinedLogRead(id int64) func(*http.Request) bool {
	return func(req *http.Request) bool {
		return req.Method == http.MethodGet && req.URL.Path == "/api/v2/events" && req.URL.Query().Get("after") == strconv.FormatInt(id-1, 10)
	}
}

func (j *joinedRig) rankState() record.RankState {
	j.t.Helper()
	state, err := store.ReadOnly(j.t.Context(), j.st.Pool(), "read the rank decision", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return j.records.RankState(ctx, tx, j.cfg.Project)
	})
	if err != nil {
		j.t.Fatal(err)
	}
	return state
}

func (j *joinedRig) projectSubject(kind string) string {
	return "notifications.dispatch.project." + j.cfg.Project + "." + kind
}

func joinedIssueSubject(e joinedEvent) string {
	return "notifications.dispatch.issue." + fmt.Sprint(e["project"]) + "." + e.issue() + "." + e.typ()
}

func (j *joinedRig) deliverOn(subject string, e joinedEvent) uint64 {
	j.t.Helper()
	raw, err := json.Marshal(e)
	if err != nil {
		j.t.Fatalf("encode the event of the notice on %s: %v", subject, err)
	}
	seq, err := putEnvelopeAt(j.js, subject, "dispatch", intake.DispatchEventID(e.id()), string(raw))
	if err != nil {
		j.t.Fatal(err)
	}
	return seq
}

func (j *joinedRig) notStored(subject string, id int64) []map[string]any {
	j.t.Helper()
	return slices.DeleteFunc(loggedMessages(j.t, j.logs.String(), intake.DispatchEventNotStoredLine), func(line map[string]any) bool {
		return line["subject"] != subject || line["event_id"] != intake.DispatchEventID(id)
	})
}

func (j *joinedRig) rankReceipts(id int64) int {
	j.t.Helper()
	return j.countReceipts("dispatch", "rank:"+j.cfg.Project+":"+intake.DispatchEventID(id))
}

func (j *joinedRig) logEvent(id int64) (joinedEvent, bool) {
	j.t.Helper()
	answer, err := personGet(&http.Client{Timeout: testwait.Remaining(j.t)}, j.dispatch.base, "step-records",
		"/api/v2/events?"+url.Values{"after": {strconv.FormatInt(id-1, 10)}, "limit": {"1"}}.Encode())
	if err != nil && strings.Contains(err.Error(), "POSITION_INVALID") {
		return nil, false
	}
	if err != nil {
		j.t.Fatalf("read Dispatch's event log at %d: %v", id, err)
	}
	var page struct {
		Items []joinedEvent `json:"items"`
	}
	if err := joinedDecode(answer, &page); err != nil {
		j.t.Fatalf("decode Dispatch's event log at %d: %v", id, err)
	}
	if len(page.Items) == 0 || page.Items[0].id() != id {
		return nil, false
	}
	return page.Items[0], true
}

func (j *joinedRig) storedEvent(id int64) (joinedEvent, bool) {
	j.t.Helper()
	var event joinedEvent
	found := testwait.Holds(5*time.Second, testwait.Poll, func() bool {
		var stored bool
		event, stored = j.logEvent(id)
		return stored
	})
	return event, found
}

func (j *joinedRig) withDispatchDatabase(what string, use func(conn *pgx.Conn) error) {
	j.t.Helper()
	conn, err := pgx.Connect(j.t.Context(), j.dispatch.database)
	if err != nil {
		j.t.Fatalf("open the scratch Dispatch's database to %s: %v", what, err)
	}
	defer conn.Close(context.Background())
	if err := use(conn); err != nil {
		j.t.Fatalf("%s: %v", what, err)
	}
}

func (j *joinedRig) lastEventID() int64 {
	j.t.Helper()
	var last int64
	j.withDispatchDatabase("read the highest event ID Dispatch assigned", func(conn *pgx.Conn) error {
		return conn.QueryRow(j.t.Context(), `select last_value from public.events_id_seq`).Scan(&last)
	})
	return last
}

func (j *joinedRig) skipEventIDs(n int64) (first, last int64) {
	j.t.Helper()
	j.withDispatchDatabase("skip event IDs", func(conn *pgx.Conn) error {
		return conn.QueryRow(j.t.Context(), `select last_value + 1, setval('public.events_id_seq', last_value + $1, true) from public.events_id_seq`, n).Scan(&first, &last)
	})
	return first, last
}

type joinedGiveUp struct {
	deliveries int
	reason     string
	lastError  string
}

func (j *joinedRig) givenUp(seq uint64) (joinedGiveUp, bool) {
	j.t.Helper()
	var given joinedGiveUp
	found := false
	err := store.Transact(j.t.Context(), j.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `select deliveries, coalesce(give_up_reason, ''), last_error from intake_failures
			where consumer = $1 and stream_seq = $2 and given_up_at is not null`,
			"legion-go-"+j.cfg.Project+"-dispatch", int64(seq)).Scan(&given.deliveries, &given.reason, &given.lastError)
		if err == pgx.ErrNoRows {
			return nil
		}
		found = err == nil
		return err
	})
	if err != nil {
		j.t.Fatalf("read the give-up of stream message %d: %v", seq, err)
	}
	return given, found
}

func (j *joinedRig) answered(seq uint64, prefix string) int {
	count := 0
	for _, answer := range j.acks.of(seq) {
		if len(answer) >= len(prefix) && answer[:len(prefix)] == prefix {
			count++
		}
	}
	return count
}

func (j *joinedRig) rankSettled(wait time.Duration, ready func(record.RankState) bool) (record.RankState, bool) {
	var state record.RankState
	ok := testwait.Holds(wait, testwait.Poll, func() bool {
		state = j.rankState()
		return ready(state)
	})
	return state, ok
}

func (j *joinedRig) projectEvents(project string) []joinedEvent {
	j.t.Helper()
	var found []joinedEvent
	for after := int64(0); ; {
		answer, err := personGet(&http.Client{Timeout: testwait.Remaining(j.t)}, j.dispatch.base, "step-records",
			"/api/v2/events?"+url.Values{"after": {strconv.FormatInt(after, 10)}, "limit": {"1000"}}.Encode())
		if err != nil {
			j.t.Fatalf("page Dispatch's event log after %d: %v", after, err)
		}
		var page struct {
			Items []joinedEvent `json:"items"`
		}
		if err := joinedDecode(answer, &page); err != nil {
			j.t.Fatalf("decode Dispatch's event log after %d: %v", after, err)
		}
		for _, event := range page.Items {
			if fmt.Sprint(event["project"]) == project && event["issue_key"] == nil {
				found = append(found, event)
			}
			after = event.id()
		}
		if len(page.Items) < 1000 {
			return found
		}
	}
}
