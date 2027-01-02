package lossnotes

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

var start = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

type brokerRoute struct {
	asked  chan []cipherwire.AccessLoss
	answer chan int
}

func (b brokerRoute) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body cipherwire.AccessLosses
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/access-losses" {
		http.Error(w, fmt.Sprintf("%s %s with the losses %v", r.Method, r.URL.Path, err), http.StatusBadRequest)
		return
	}
	b.asked <- body.Losses
	select {
	case status := <-b.answer:
		w.WriteHeader(status)
		_, _ = io.WriteString(w, http.StatusText(status))
	case <-r.Context().Done():
	}
}

type rig struct {
	*testing.T
	brokerRoute
	database *store.Store
	clock    *clocktest.Fake
	registry *metrics.Registry
	logs     *logtest.Recorder
}

func newRig(t *testing.T) *rig {
	r := &rig{
		T: t, brokerRoute: brokerRoute{asked: make(chan []cipherwire.AccessLoss, 1), answer: make(chan int)},
		database: storetest.Open(t), clock: clocktest.New(start), registry: metrics.New(), logs: &logtest.Recorder{},
	}
	logtest.SetDefault(t, r.logs)
	return r
}

func (r *rig) broker() Broker {
	r.Helper()
	server := httptest.NewServer(r.brokerRoute)
	r.Cleanup(server.Close)
	token := filepath.Join(r.TempDir(), "token")
	if err := os.WriteFile(token, []byte("account-token"), 0o600); err != nil {
		r.Fatalf("write the token file: %v", err)
	}
	return cipher.New(server.URL, token)
}

func (r *rig) run(broker Broker) {
	ctx, stop := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		newSender(r.database.Pool, broker, r.clock, r.registry).run(ctx)
	}()
	r.Cleanup(func() {
		stop()
		testwait.ReceiveInCleanup(r, "the sender to end", ended)
	})
}

func (r *rig) note(at time.Time) string {
	r.Helper()
	var id string
	if err := r.database.Pool.QueryRow(context.Background(), `
		insert into access_losses (person, project, recorded_at) values ('lost@example.com', 'PRIV', $1) returning id::text
	`, at).Scan(&id); err != nil {
		r.Fatalf("write a note: %v", err)
	}
	return id
}

func (r *rig) wantKept(when string, want ...string) {
	r.Helper()
	var kept []string
	if err := r.database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(id::text order by recorded_at), '{}') from access_losses`).Scan(&kept); err != nil {
		r.Fatalf("read the notes: %v", err)
	}
	if !slices.Equal(kept, want) {
		r.Fatalf("%s, the notes kept are %v, want %v", when, kept, want)
	}
}

func (r *rig) wantAsked(what string, ids ...string) {
	r.Helper()
	var got []string
	for _, loss := range testwait.Receive(r, what, r.asked) {
		got = append(got, loss.ID)
	}
	if !slices.Equal(got, ids) {
		r.Fatalf("%s holds the notes %v, want %v", what, got, ids)
	}
}

func (r *rig) answered(status int) {
	r.Helper()
	r.answer <- status
	r.idle()
}

func (r *rig) idle() {
	r.Helper()
	r.clock.AwaitArmedAt(r, "the sender's wait for its next look", r.clock.Now().Add(lookEvery))
}

func (r *rig) hold(statement string) (release func()) {
	r.Helper()
	tx, err := r.database.Pool.Begin(context.Background())
	if err != nil {
		r.Fatalf("begin: %v", err)
	}
	release = func() { _ = tx.Rollback(context.Background()) }
	r.Cleanup(release)
	if _, err := tx.Exec(context.Background(), statement); err != nil {
		r.Fatalf("%s: %v", statement, err)
	}
	return release
}

func (r *rig) wantOldest(when string, seconds int) {
	r.Helper()
	if text := string(r.registry.Text(OldestMetric)); !strings.Contains(text, fmt.Sprintf("\n%s %d\n", OldestMetric, seconds)) {
		r.Errorf("%s, the gauge says %q, want %d", when, text, seconds)
	}
}

func (r *rig) failureLines() (lines []string) {
	for _, record := range r.logs.Records() {
		var fields []string
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key != "site" {
				fields = append(fields, attr.String())
			}
			return true
		})
		if line := strings.Join(fields, " "); strings.HasPrefix(line, "oldest_seconds=") {
			lines = append(lines, line)
		}
	}
	return lines
}

//nolint:paralleltest // logtest.SetDefault replaces the process's logger.
func TestTheGaugeStaysZeroWhenAnEmptyQueueCannotBeRead(t *testing.T) {
	r := newRig(t)
	r.run(r.broker())
	r.idle()
	r.wantKept("after the first successful read")
	r.wantOldest("after a successful empty read", 0)

	release := r.hold(`lock table access_losses`)
	for _, elapsed := range []time.Duration{statementTimeout, time.Hour + time.Minute} {
		r.clock.Advance(lookEvery)
		r.clock.AwaitArmedAt(r, "the deadline of the blocked read", r.clock.Now().Add(statementTimeout))
		r.clock.Advance(elapsed)
		r.idle()
	}
	r.wantOldest("after failed reads for more than an hour", 0)

	release()
	r.clock.Advance(lookEvery)
	r.idle()
	r.wantOldest("after the next successful empty read", 0)
}

//nolint:paralleltest // logtest.SetDefault replaces the process's logger.
func TestTheGaugeReportsTheAgeOfTheOldestWaitingNote(t *testing.T) {
	r := newRig(t)
	note := r.note(start)
	r.run(r.broker())
	r.wantAsked("the first request", note)
	r.answered(http.StatusNotFound)

	r.clock.Advance(59 * time.Minute)
	r.wantAsked("the request at 59 minutes", note)
	r.wantOldest("after the read at 59 minutes", 3540)
	r.answered(http.StatusNotFound)

	release := r.hold(`lock table access_losses`)
	r.clock.Advance(lookEvery)
	r.clock.AwaitArmedAt(r, "the deadline of the blocked read", r.clock.Now().Add(statementTimeout))
	r.clock.Advance(2 * time.Minute)
	r.idle()
	r.wantOldest("after a known waiting note aged past the hour during a read failure", 3661)

	release()
	r.clock.Advance(lookEvery)
	r.wantAsked("the request after reads resume", note)
	r.wantOldest("after reading a note older than an hour", 3662)
	r.answered(http.StatusNoContent)
	r.wantKept("after the broker acknowledges the note")
	r.wantOldest("after the broker acknowledges the note", 0)
}

//nolint:paralleltest // logtest.SetDefault replaces the process's logger.
func TestADeleteThatHangsIsGivenUp(t *testing.T) {
	r := newRig(t)
	note := r.note(start.Add(-time.Minute))
	r.run(r.broker())
	r.wantAsked("the request", note)
	r.wantOldest("before the broker's acknowledgement", 60)
	release := r.hold(`select from access_losses for update`)
	r.answer <- http.StatusNoContent
	r.clock.AwaitArmedAt(r, "the end of a delete that hangs", start.Add(statementTimeout))
	r.clock.Advance(statementTimeout)
	r.idle()
	r.wantOldest("after the broker acknowledged the note and deletion hung", 0)
	release()
	r.clock.Advance(lookEvery)
	r.wantAsked("the request after the delete that hung", note)
	r.wantOldest("while retrying the acknowledged note", 0)
	r.answered(http.StatusNoContent)
	r.wantKept("after the next delete")
}

//nolint:paralleltest // logtest.SetDefault replaces the process's logger.
func TestTheGaugeSeesPastAFullAcknowledgedBatch(t *testing.T) {
	r := newRig(t)
	var batch []string
	for i := range cipherwire.MaxAccessLosses {
		batch = append(batch, r.note(start.Add(-2*time.Hour+time.Duration(i)*time.Millisecond)))
	}
	waiting := r.note(start.Add(-61 * time.Minute))
	r.run(r.broker())
	r.wantAsked("the first full request", batch...)
	r.wantOldest("before the first batch is acknowledged", 7200)

	release := r.hold(`select from access_losses for update`)
	r.answer <- http.StatusNoContent
	r.clock.AwaitArmedAt(r, "the end of the blocked batch delete", start.Add(statementTimeout))
	r.wantOldest("while the first batch delete hangs", 3660)
	r.clock.Advance(statementTimeout)
	r.idle()
	r.wantOldest("after the first batch delete times out", 3665)

	r.clock.Advance(lookEvery)
	r.wantAsked("the retry of the first batch", batch...)
	r.wantOldest("while retrying the acknowledged batch", 3666)
	release()
	r.answer <- http.StatusNoContent
	r.wantAsked("the request for the waiting note", waiting)
	r.wantOldest("while sending the waiting note", 3666)
	r.answered(http.StatusNoContent)
	r.wantKept("after both batches are deleted")
	r.wantOldest("after the waiting note is acknowledged", 0)
}

//nolint:paralleltest // logtest.SetDefault replaces the process's logger.
func TestEachLossIsSentUntilItsYes(t *testing.T) {
	r := newRig(t)
	first := r.note(start)
	r.run(r.broker())

	r.wantAsked("the first request", first)
	second := r.note(start.Add(time.Millisecond))
	r.answered(http.StatusNotFound)
	r.wantKept("after a 404", first, second)

	r.clock.Advance(time.Second)
	r.wantAsked("the request after a 404", first, second)
	r.answered(http.StatusInternalServerError)
	r.wantKept("after a 500", first, second)
	refused := "oldest_seconds=0 error_types=[*ciphercontrol.RefusedError] upstream_status=404"
	if lines := r.failureLines(); !slices.Equal(lines, []string{refused}) {
		t.Errorf("two failures within a minute wrote %q, want only %q", lines, refused)
	}

	r.clock.Advance(time.Minute - time.Second)
	r.wantAsked("the request a minute after the loss", first, second)
	r.wantOldest("a minute after the loss", 60)
	r.answered(http.StatusOK)
	r.wantKept("after a 200 with a page, which is no yes", first, second)
	noYes := "oldest_seconds=60 error_types=[*ciphercontrol.RefusedError] upstream_status=200"
	if lines := r.failureLines(); !slices.Equal(lines, []string{refused, noYes}) {
		t.Errorf("the failures of a minute wrote %q, want %q and %q", lines, refused, noYes)
	}

	r.clock.Advance(time.Second)
	r.wantAsked("the request that gets its yes", first, second)
	third := r.note(start.Add(time.Minute))
	r.answered(http.StatusNoContent)
	r.wantKept("after the yes to the first two", third)

	r.clock.Advance(time.Second)
	r.wantAsked("the request of the third note", third)
	r.answered(http.StatusNoContent)
	r.wantKept("after each yes")
	r.wantOldest("after each yes", 0)
}

//nolint:paralleltest // logtest.SetDefault replaces the process's logger.
func TestAFullRequestIsFollowedAtOnce(t *testing.T) {
	r := newRig(t)
	var ids []string
	for i := range cipherwire.MaxAccessLosses + 1 {
		ids = append(ids, r.note(start.Add(time.Duration(i)*time.Millisecond)))
	}
	r.run(r.broker())
	r.wantAsked("the full request", ids[:cipherwire.MaxAccessLosses]...)
	r.answer <- http.StatusNoContent
	r.wantAsked("the request right after a full one", ids[cipherwire.MaxAccessLosses:]...)
	r.answered(http.StatusNoContent)
	r.wantKept("after both requests")
}

//nolint:paralleltest // logtest.SetDefault replaces the process's logger.
func TestWithoutABrokerOnlyOldNotesGo(t *testing.T) {
	r := newRig(t)
	r.note(start.Add(-24*time.Hour - time.Second))
	young := r.note(start.Add(-24*time.Hour + time.Second))
	r.run(nil)
	r.idle()
	r.wantKept("with no broker set", young)
	r.wantOldest("with no broker set", 24*60*60-1)
}

func (r *rig) noteToken(at time.Time) string {
	r.Helper()
	var id string
	if err := r.database.Pool.QueryRow(context.Background(), `
		insert into access_losses (agent_token, recorded_at) values (gen_random_uuid()::text, $1) returning id::text
	`, at).Scan(&id); err != nil {
		r.Fatalf("write a note of an agent token: %v", err)
	}
	return id
}

//nolint:paralleltest // logtest.SetDefault replaces the process's logger.
func TestTheNotesOfAgentTokensHoldUpNoOther(t *testing.T) {
	r := newRig(t)
	token := r.noteToken(start.Add(-time.Hour))
	first := r.note(start)
	r.run(r.broker())
	r.wantAsked("the request of the person's note", first)
	r.wantOldest("with a token's note that is an hour older", 3600)
	r.answer <- http.StatusNoContent
	r.wantAsked("the request right after it", token)
	r.answered(http.StatusBadRequest)
	r.wantKept("after a broker that knows no such note refused it", token)

	second := r.note(start.Add(time.Millisecond))
	r.clock.Advance(lookEvery)
	r.wantAsked("the request of the next person's note", second)
	r.answer <- http.StatusNoContent
	r.wantAsked("the token's note again", token)
	r.wantOldest("while the token's note waits", 3601)
	r.answered(http.StatusNoContent)
	r.wantKept("after each yes")
	r.wantOldest("after each yes", 0)
}
