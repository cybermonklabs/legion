package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAStoppedArchitectsWorkGoesOnAndWhatItIsOwedWaitsForItsNextArchitect runs one story on real Dispatch and
// the daemon's own code. The architect of one issue opens an ask and is stopped while its issue stays active.
// The current report of a task starts its ready successor, whose start the runtime refuses. The daemon crashes
// while the record of that failure is committed and not yet in Dispatch, and a person answers the ask. The
// asks of a root in backlog and of a root in icebox are answered too. The next architect of each root then
// reads what it is owed.
func TestAStoppedArchitectsWorkGoesOnAndWhatItIsOwedWaitsForItsNextArchitect(t *testing.T) {
	t.Parallel()
	s := newObligationScenario(t)
	s.openTheArchitectsAsks()
	s.stopTheArchitect()
	s.reportWithAReadySuccessor()
	s.failTheSuccessorsStart()
	s.crashBeforeTheFailureIsSent()
	s.answerTheStoppedArchitectsAsk()
	s.answerTheParkedRoots()
	s.authorizeTheNextArchitects()
}

var errSuccessorRefused = errors.New("the controlled runtime refuses every start of the tester")

type obligationScenario struct {
	t                     *testing.T
	r                     *tasksRig
	client                *dispatch.HTTPClient
	observer              *store.Pool
	root, backlog, icebox string
	architect             claim.Token
	session               string
	launches              []string
	asks                  map[string]string
	agent                 *stepClaimant
	start                 reportTaskIdentity
	receipt               report.Receipt
	successor             string
	failure               obligationFailure

	mu      sync.Mutex
	boots   int
	refused []claim.Token
	heard   map[string][]shimwire.Prompt
}

type obligationFailure struct {
	row     int64
	payload record.RoleFailure
}

func newObligationScenario(t *testing.T) *obligationScenario {
	t.Helper()
	s := &obligationScenario{t: t, asks: map[string]string{}, heard: map[string][]shimwire.Prompt{}}
	s.r, s.client = newTypedPlanRigOf(t, 3, func(r *tasksRig) {
		r.cfg.LaunchFailureLimit = 1
		r.tune = s.tune
	})
	s.root, s.backlog, s.icebox = s.r.issues[0].key, s.r.issues[1].key, s.r.issues[2].key
	s.architect = s.r.tokenOf(s.root, claim.RoleArchitect)
	s.observer = observerPool(t, s.r.st.Pool())
	recordOutboxWrites(t, s.observer)
	s.r.pod.holdEffects(s.refuseTheTester)
	return s
}

func (s *obligationScenario) tune(o *overrides) {
	o.exitProcess = func(int, string) {}
	s.mu.Lock()
	s.boots++
	first := s.boots == 1
	s.mu.Unlock()
	if first {
		o.holdOutbox = func(row record.OutboxRow) bool {
			return row.Kind == record.OutboxKindRoleFailure && row.Issue == s.root
		}
	}
}

func (s *obligationScenario) refuseTheTester(ctx context.Context, method string, token claim.Token) error {
	if method != "Spawn" && method != "Resume" {
		return nil
	}
	role, err := storedClaimRole(ctx, s.observer, token)
	if err != nil || role != claim.RoleTester {
		return nil
	}
	s.mu.Lock()
	s.refused = append(s.refused, token)
	s.mu.Unlock()
	return errSuccessorRefused
}

func (s *obligationScenario) refusedStarts() []claim.Token {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.refused)
}

func (s *obligationScenario) hear(issue string) func(shimwire.Prompt) bool {
	return func(p shimwire.Prompt) bool {
		s.mu.Lock()
		s.heard[issue] = append(s.heard[issue], p)
		s.mu.Unlock()
		return false
	}
}

func (s *obligationScenario) heardBy(issue string) []shimwire.Prompt {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.heard[issue])
}

func (s *obligationScenario) openTheArchitectsAsks() {
	t, r := s.t, s.r
	t.Helper()
	built := "dispatch://" + s.root + "/artifact/plan-md#b-a"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false"}
Implement the change.
:::

:::plan_task{#c role="tester" needs=%[1]q attests=%[1]q}
Check the implementation.
:::
`, built))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan version 1 = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)
	s.agent, s.start = takeTypedPlanTask(r, "a")
	for _, issue := range []string{s.root, s.backlog, s.icebox} {
		s.asks[issue] = s.openAsk(issue, "Which of the two layouts should the change keep on "+issue+"?")
	}
	t.Logf("the architects opened the asks %v; the root %s reads %+v", s.asks, s.root, recordOf(t, s.observer, r.records, s.root))
}

func (s *obligationScenario) openAsk(issue, question string) string {
	t, r := s.t, s.r
	t.Helper()
	architect := s.signIn(r.workerOf(issue, claim.RoleArchitect).session)
	status, raw := architect.do(t, r.dispatch.base, http.MethodPost, "/api/v2/issues/"+issue+"/asks", map[string]any{"question": question})
	var opened struct {
		ID string `json:"id"`
	}
	if status != http.StatusCreated || json.Unmarshal(raw, &opened) != nil || opened.ID == "" {
		t.Fatalf("the architect session %s opened an ask on %s = %d %s, want 201 with its id", architect.id, issue, status, raw)
	}
	testwait.Eventually(t, "Dispatch to show the open ask "+opened.ID+" of "+issue, func() bool {
		ask, found := s.askOf(issue, opened.ID)
		return found && ask.State == "open"
	})
	return opened.ID
}

func (s *obligationScenario) askOf(issue, id string) (dispatch.WorkflowAsk, bool) {
	for _, ask := range readTypedPlan(s.t, s.client, issue).People.Asks {
		if ask.ID == id {
			return ask, true
		}
	}
	return dispatch.WorkflowAsk{}, false
}

type signedSession struct {
	id     string
	client *http.Client
	token  string
}

func (s *obligationScenario) signIn(session string) signedSession {
	t := s.t
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return signedSession{id: session, token: sharedScratchBroker().mint(session, s.r.cfg.Project, false, keyThumbprint(t, key)),
		client: &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}}
}

func (a signedSession) do(t *testing.T, base, method, path string, body any) (int, []byte) {
	t.Helper()
	return dispatchAnswerWithClient(t, a.client, base, method, path, body, func(req *http.Request) { req.Header.Set("Authorization", "DPoP "+a.token) })
}

func (a signedSession) get(base, path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Authorization", "DPoP "+a.token)
	response, err := a.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the session %s read %s = %d %s", a.id, path, response.StatusCode, raw)
	}
	return raw, nil
}

func (s *obligationScenario) stopTheArchitect() {
	t, r := s.t, s.r
	t.Helper()
	s.session = r.workerOf(s.root, claim.RoleArchitect).session
	if status, body := r.d.request(http.MethodPost, "/legion/v1/agents/stop", api.ClaimRequest{
		GrantID: (&handoffRow{t: t, d: r.d}).controllerGrant(), Issue: s.root, Role: string(claim.RoleArchitect),
	}, false); status != http.StatusOK {
		t.Fatalf("stop the architect of %s = %d %s, want 200", s.root, status, body)
	}
	testwait.Eventually(t, "the architect's process to end", func() bool {
		held := r.d.claim(s.architect)
		return held.State == "queued" && held.Locator == nil
	})
	s.launches = r.launchesOfRole(claim.RoleArchitect)
	if status := scratchIssueOf(t, r.dispatch.base, s.root).Status; status != "in_progress" {
		t.Fatalf("%s is %s in Dispatch after its architect stopped, want it still in_progress", s.root, status)
	}
}

func (s *obligationScenario) architectStillStopped(when string) {
	t, r := s.t, s.r
	t.Helper()
	held, again := r.d.claim(s.architect), r.launchesOfRole(claim.RoleArchitect)
	if held.State != "queued" || held.Locator != nil || !slices.Equal(again, s.launches) {
		t.Fatalf("%s the architect of %s is %s with process %v after launches %v, want it still stopped after %v",
			when, s.root, held.State, held.Locator, again, s.launches)
	}
}

func (s *obligationScenario) reportWithAReadySuccessor() {
	t, r := s.t, s.r
	t.Helper()
	head := r.repo.Commit(t, claim.IssueBranch(s.root), map[string]string{"a.txt": "implemented a\n"}, "implement a")
	facts := report.Facts{Summary: "Implemented a.", Commit: head, Body: `{"summary":"Implemented a."}`}
	s.receipt = submitTypedPlanReport(t, s.client, s.agent, s.start, facts)
	testwait.Eventually(t, "the tester of the ready task c to start", func() bool {
		s.successor = typedPlanSlot(t, readTypedPlan(t, s.client, s.root), "c").Attempt
		return s.successor != "" && len(s.refusedStarts()) != 0
	})
	view := readTypedPlan(t, s.client, s.root)
	var successor *dispatch.WorkflowAttempt
	for i := range view.Attempts {
		if view.Attempts[i].ID == s.successor {
			successor = &view.Attempts[i]
		}
	}
	if successor == nil || !slices.Contains(successor.Inputs, dispatch.WorkflowInput{Attempt: s.start.Run, Attests: true}) {
		t.Fatalf("the attempt %s of c is %+v, want it to take the reported attempt %s of a as its attested input", s.successor, successor, s.start.Run)
	}
	s.architectStillStopped("after the report of a started c,")
	t.Logf("with the architect %s stopped, the report %s of a at %s started c as attempt %s; refused starts %v",
		s.architect, s.receipt.ID, head, s.successor, s.refusedStarts())
}

func (s *obligationScenario) failTheSuccessorsStart() {
	t := s.t
	t.Helper()
	testwait.Eventually(t, "the daemon to commit the record of c's failed start", func() bool {
		rows := s.roleFailureRows("outbox")
		if len(rows) == 0 {
			return false
		}
		s.failure = rows[0]
		return true
	})
	f := s.failure.payload
	if f.Kind != "start_failed" || f.Role != claim.RoleTester || f.Cause == "" || !strings.Contains(f.Detail, errSuccessorRefused.Error()) {
		t.Fatalf("the committed record of c's failure is %+v, want a failed start of the tester naming the runtime's refusal", f)
	}
	if got := s.roleFailedEvents(); len(got) != 0 {
		t.Fatalf("Dispatch holds the role failures %+v of %s while their record is held unsent, want none", got, s.root)
	}
	topic := notifyRoleTopic(s.architect)
	testwait.Eventually(t, "the architect's topic to be told of c's failed launch", func() bool {
		for _, message := range s.r.notices.acceptedOn(topic) {
			var notice record.Notice
			if message.Message != "worker-died on "+s.root || json.Unmarshal([]byte(message.Payload), &notice) != nil {
				continue
			}
			if notice.Role != claim.RoleTester || !strings.Contains(notice.Reason, "attempt "+s.successor) ||
				notice.Failure == nil || !strings.Contains(notice.Failure.Detail, errSuccessorRefused.Error()) {
				t.Fatalf("the architect's topic was told %+v with failure %+v, want the failed start of c's attempt %s", notice, notice.Failure, s.successor)
			}
			return true
		}
		return false
	})
	s.architectStillStopped("after c's start failed,")
	t.Logf("the failure of c is outbox row %d %+v; the architect's topic heard %+v; the task launches are %+v",
		s.failure.row, f, s.r.notices.acceptedOn(topic), taskLaunchRows(t, s.observer, s.root))
}

func notifyRoleTopic(token claim.Token) string { return "notifications.role." + string(token) }

func (s *obligationScenario) roleFailureRows(table string) []obligationFailure {
	t := s.t
	t.Helper()
	rows, err := s.observer.Query(context.Background(), `select id, payload from `+table+` where issue = $1 and kind = $2 order by id`,
		s.root, string(record.OutboxKindRoleFailure))
	if err != nil {
		t.Fatalf("read the role failure rows of %s in %s: %v", s.root, table, err)
	}
	defer rows.Close()
	var read []obligationFailure
	for rows.Next() {
		var row obligationFailure
		var payload []byte
		if err := rows.Scan(&row.row, &payload); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(payload, &row.payload); err != nil {
			t.Fatalf("decode the role failure row %d: %v", row.row, err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return read
}

type roleFailedEvent struct {
	Key     string     `json:"key"`
	Kind    string     `json:"kind"`
	Role    string     `json:"role"`
	Task    string     `json:"task"`
	Session string     `json:"session"`
	Cause   string     `json:"cause"`
	Detail  string     `json:"detail"`
	Launch  uint64     `json:"launch"`
	At      *time.Time `json:"at"`
}

func (s *obligationScenario) roleFailedEvents() []roleFailedEvent {
	t := s.t
	t.Helper()
	var failed []roleFailedEvent
	testwait.Eventually(t, "Dispatch to answer a read of the events of "+s.root, func() bool {
		var ok bool
		failed, ok = s.readRoleFailedEvents()
		return ok
	})
	return failed
}

func (s *obligationScenario) readRoleFailedEvents() ([]roleFailedEvent, bool) {
	return s.roleFailedEventsVia(func(path string) ([]byte, error) {
		return personGet(&http.Client{Timeout: 3 * time.Second}, s.r.dispatch.base, "step-records", path)
	})
}

func (s *obligationScenario) roleFailedEventsVia(read func(path string) ([]byte, error)) ([]roleFailedEvent, bool) {
	t := s.t
	t.Helper()
	raw, err := read("/api/v2/issues/" + s.root + "/events?sort=-seq&limit=100")
	if err != nil {
		t.Logf("read the events of %s: %v", s.root, err)
		return nil, false
	}
	var page struct {
		Items []scratchEvent `json:"items"`
	}
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("decode the events of %s: %v: %s", s.root, err, raw)
	}
	events := page.Items
	if len(events) == 0 {
		t.Logf("the read of the events of %s named none, so it saw nothing: %s", s.root, raw)
		return nil, false
	}
	var failed []roleFailedEvent
	for _, event := range events {
		if event.Type != "issue.role_failed" {
			continue
		}
		var payload roleFailedEvent
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			t.Fatalf("decode the role failure event %d of %s: %v", event.ID, s.root, err)
		}
		failed = append(failed, payload)
	}
	return failed, true
}

func (s *obligationScenario) failuresOfC(events []roleFailedEvent) []roleFailedEvent {
	want := s.failure.payload
	var matched []roleFailedEvent
	for _, event := range events {
		if event.Role == string(want.Role) && event.Task == want.Task && event.Launch == want.Launch && event.Kind == want.Kind {
			matched = append(matched, event)
		}
	}
	return matched
}

func (s *obligationScenario) isTheCommittedFailure(got roleFailedEvent) bool {
	want := s.failure.payload
	return got.Key == s.root && got.Session == want.Session && got.Cause == want.Cause && got.Detail == want.Detail &&
		got.At != nil && got.At.Equal(want.At)
}

func (s *obligationScenario) explainMissingFailure() {
	t := s.t
	t.Helper()
	rows, err := s.observer.Query(context.Background(), `select id, attempts, coalesce(last_error, ''), next_at from outbox
		where issue = $1 and kind = $2 order by id`, s.root, string(record.OutboxKindRoleFailure))
	if err != nil {
		t.Logf("read the role failure rows of %s: %v", s.root, err)
	} else {
		for rows.Next() {
			var id int64
			var attempts int
			var last string
			var next time.Time
			if err := rows.Scan(&id, &attempts, &last, &next); err != nil {
				t.Logf("scan a role failure row: %v", err)
				break
			}
			t.Logf("outbox row %d of c's failure is still there: %d attempts, next at %s, last error %q", id, attempts, next, last)
		}
		rows.Close()
	}
	for line := range strings.Lines(s.r.logs.String()) {
		if strings.Contains(line, "role") && (strings.Contains(line, "fail") || strings.Contains(line, "outbox")) {
			t.Logf("daemon: %s", strings.TrimSpace(line))
		}
	}
	f := s.failure.payload
	probe := s.client.PostRoleFailure(context.Background(), s.root, dispatch.RoleFailure{Kind: f.Kind, Role: string(f.Role), Task: f.Task,
		Session: f.Session, Cause: f.Cause, Detail: f.Detail, Launch: f.Launch + 100, At: f.At})
	t.Logf("a direct post of the same failure as launch %d by the daemon's Dispatch client answered %v", f.Launch+100, probe)
}

func (s *obligationScenario) crashBeforeTheFailureIsSent() {
	t, r := s.t, s.r
	t.Helper()
	live := map[claim.Token]bool{}
	for token := range r.claims {
		live[token] = r.d.claim(token).Locator != nil
	}
	ctx := context.Background()
	if _, err := s.observer.Exec(ctx, `update leader set epoch = epoch + 1 where project = $1`, r.cfg.Project); err != nil {
		t.Fatalf("depose the daemon before it sends the failure: %v", err)
	}
	r.d.stopDeposed()
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	for token, c := range r.claims {
		if live[token] {
			c.reconnect()
		}
	}
	want := s.failure.payload
	var recovered []roleFailedEvent
	held := func() bool {
		events, ok := s.readRoleFailedEvents()
		recovered = s.failuresOfC(events)
		return ok && len(recovered) != 0
	}
	if !testwait.Holds(20*time.Second, 100*time.Millisecond, held) {
		s.explainMissingFailure()
		t.Fatalf("gave up waiting for Dispatch to hold the recovered failure of c: it holds %+v", s.roleFailedEvents())
	}
	got := recovered[0]
	if len(recovered) != 1 || !s.isTheCommittedFailure(got) {
		t.Fatalf("Dispatch holds %+v for the failure of c after the restart, want one record equal to the committed %+v", recovered, want)
	}
	testwait.Eventually(t, "the outbox row of c's failure to settle once", func() bool {
		return len(s.roleFailureRows("outbox")) == 0
	})
	written := 0
	for _, row := range s.roleFailureRows("outbox_written") {
		if row.payload.Role == want.Role && row.payload.Task == want.Task && row.payload.Launch == want.Launch && row.payload.Kind == want.Kind {
			written++
		}
	}
	if written != 1 {
		t.Fatalf("the daemon wrote %d rows for the failure of c, want the one it committed before the crash", written)
	}
	s.architectStillStopped("after the restart,")
	if ask, found := s.askOf(s.root, s.asks[s.root]); !found || ask.State != "open" {
		t.Fatalf("the ask %s of %s is %+v after the restart, want it still open", s.asks[s.root], s.root, ask)
	}
	t.Logf("after the restart Dispatch holds %+v; all role failures %+v; task launches %+v", got, s.roleFailedEvents(), taskLaunchRows(t, s.observer, s.root))
}

func (s *obligationScenario) answer(issue string) dispatch.WorkflowAsk {
	t, r := s.t, s.r
	t.Helper()
	id := s.asks[issue]
	status, body := r.dispatchRequest(http.MethodPut, "/api/v2/asks/"+id+"/state", map[string]any{
		"state": "answered", "text": "Keep the first layout.", "expected_edited_at": nil,
	}, "X-Dispatch-User", "step-records")
	if status != http.StatusOK {
		t.Fatalf("the person's answer to %s on %s = %d %s, want 200", id, issue, status, body)
	}
	var answered dispatch.WorkflowAsk
	testwait.Eventually(t, "Dispatch to hold the answer to "+id, func() bool {
		ask, found := s.askOf(issue, id)
		answered = ask
		return found && ask.State == "answered"
	})
	if answered.Answer == nil || answered.Answer.Text == nil || *answered.Answer.Text != "Keep the first layout." {
		t.Fatalf("the answered ask %s on %s holds %+v, want the person's text", id, issue, answered.Answer)
	}
	return answered
}

func (s *obligationScenario) answerTheStoppedArchitectsAsk() {
	t := s.t
	t.Helper()
	answered := s.answer(s.root)
	testwait.Eventually(t, "the daemon to mirror the answer to "+answered.ID, func() bool {
		var closed bool
		err := s.observer.QueryRow(context.Background(), `select exists (select 1 from root_asks where issue = $1 and ask = $2 and closed_seq is not null)`,
			s.root, answered.ID).Scan(&closed)
		return err == nil && closed
	})
	s.architectStillStopped("after the person answered its ask,")
	t.Logf("the answer %+v; outbox of %s: %v", answered.Answer, s.root, s.outboxOf(s.root))
}

func (s *obligationScenario) outboxOf(issue string) []string {
	rows, err := s.observer.Query(context.Background(), `select id, kind, payload::text from outbox_written where issue = $1 order by id`, issue)
	if err != nil {
		s.t.Fatalf("read the outbox writes of %s: %v", issue, err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		var id int64
		var kind, payload string
		if err := rows.Scan(&id, &kind, &payload); err != nil {
			s.t.Fatal(err)
		}
		read = append(read, fmt.Sprintf("%d %s %s", id, kind, payload))
	}
	return read
}

func (s *obligationScenario) architectStarts(issue string) int {
	var starts int
	if err := s.observer.QueryRow(context.Background(), `select count(*) from outbox_written where issue = $1 and kind = $2
		and payload->>'op' = 'start' and payload->>'role' = $3`, issue, string(record.OutboxKindSupervise), string(claim.RoleArchitect)).Scan(&starts); err != nil {
		s.t.Fatalf("count the architect starts of %s: %v", issue, err)
	}
	return starts
}

func (s *obligationScenario) keptDecisions(issue string) []string {
	rows, err := s.observer.Query(context.Background(), `select ref from parked_decisions where issue = $1 order by ref`, issue)
	if err != nil {
		s.t.Fatalf("read the kept decisions of %s: %v", issue, err)
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			s.t.Fatal(err)
		}
		refs = append(refs, ref)
	}
	return refs
}

func (s *obligationScenario) storedStatus(issue string) string {
	var status string
	if err := s.observer.QueryRow(context.Background(), `select status from issues where key = $1`, issue).Scan(&status); err != nil {
		s.t.Fatalf("read the status of %s: %v", issue, err)
	}
	return status
}

func (s *obligationScenario) answerTheParkedRoots() {
	t, r := s.t, s.r
	t.Helper()
	parked := map[string]string{s.backlog: "backlog", s.icebox: "icebox"}
	for _, issue := range []string{s.backlog, s.icebox} {
		r.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": parked[issue]}, http.StatusOK, nil)
	}
	for _, issue := range []string{s.backlog, s.icebox} {
		testwait.Eventually(t, "the daemon to hold "+issue+" in "+parked[issue], func() bool { return s.storedStatus(issue) == parked[issue] })
	}
	for _, issue := range []string{s.backlog, s.icebox} {
		state := parked[issue]
		starts := s.architectStarts(issue)
		s.answer(issue)
		ref := "dispatch://" + issue + "/ask/" + s.asks[issue]
		testwait.Eventually(t, "the daemon to keep the answer on the "+state+" root "+issue, func() bool {
			return slices.Contains(s.keptDecisions(issue), ref)
		})
		if now := s.architectStarts(issue); now != starts {
			t.Errorf("the answer on the %s root %s queued a start of its architect: %d starts before it and %d after, want none", state, issue, starts, now)
		}
		if stored, shown := s.storedStatus(issue), scratchIssueOf(t, r.dispatch.base, issue).Status; stored != state || shown != state {
			t.Errorf("the answer on the %s root %s moved it: the daemon holds %s and Dispatch shows %s, want both %s", state, issue, stored, shown, state)
		}
		if asks := readTypedPlan(t, s.client, issue).People.Asks; len(asks) != 1 || asks[0].ID != s.asks[issue] {
			t.Errorf("the answer on the %s root %s left the asks %+v, want only the answered ask %s", state, issue, asks, s.asks[issue])
		}
		t.Logf("the %s root %s keeps %v; its outbox %v", state, issue, s.keptDecisions(issue), s.outboxOf(issue))
	}
	if t.Failed() {
		t.FailNow()
	}
}

func (s *obligationScenario) authorizeTheNextArchitects() {
	t, r := s.t, s.r
	t.Helper()
	launched := s.architectLaunches()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/agents/retry", api.ClaimRequest{
		GrantID: (&handoffRow{t: t, d: r.d}).controllerGrant(), Issue: s.root, Role: string(claim.RoleArchitect),
	}, false); status != http.StatusAccepted {
		t.Fatalf("retry the architect of %s = %d %s, want 202", s.root, status, body)
	}
	s.joinNextArchitect(s.root, launched[s.root])
	for _, issue := range []string{s.backlog, s.icebox} {
		r.person(http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "todo"}, http.StatusOK, nil)
		s.joinNextArchitect(issue, launched[issue])
	}
	for _, issue := range []string{s.root, s.backlog, s.icebox} {
		ref := "dispatch://" + issue + "/ask/" + s.asks[issue]
		named := regexp.MustCompile(regexp.QuoteMeta("dispatch://"+issue+"/ask/") + `(` + regexp.QuoteMeta(s.asks[issue]) + `) \(ask-answered by [^)]*step-records\)`)
		if issue == s.root {
			named = regexp.MustCompile(`(` + regexp.QuoteMeta(s.asks[issue]) + `)`)
		}
		var told string
		testwait.Eventually(t, "the next architect of "+issue+" to be given the answer "+ref, func() bool {
			for _, p := range s.heardBy(issue) {
				if found := named.FindStringSubmatch(p.Message); found != nil {
					told = found[1]
					return true
				}
			}
			return false
		})
		next := s.signIn(r.claims[r.tokenOf(issue, claim.RoleArchitect)].session)
		s.followTheAnswer(next, issue, told)
		if issue == s.root {
			s.readTheRecoveredFailure(next)
		}
		t.Logf("the next architect of %s in session %s heard %d prompts: %+v", issue, next.id, len(s.heardBy(issue)), s.heardBy(issue))
	}
	if next := r.claims[s.architect]; next.session == s.session {
		t.Logf("the next architect of %s resumed the stopped session %s", s.root, s.session)
	}
	keys := map[string]bool{}
	for _, message := range r.notices.acceptedOn(notifyRoleTopic(s.architect)) {
		var notice record.Notice
		if message.Message == "worker-died on "+s.root && json.Unmarshal([]byte(message.Payload), &notice) == nil &&
			strings.Contains(notice.Reason, "attempt "+s.successor) {
			keys[message.DedupeKey] = true
		}
	}
	if len(keys) != 1 {
		t.Fatalf("the architect's topic keeps %d distinct notices of c's failed attempt %s for its next architect, want one: %+v",
			len(keys), s.successor, r.notices.acceptedOn(notifyRoleTopic(s.architect)))
	}
}

func (s *obligationScenario) architectLaunches() map[string]int {
	launched := map[string]int{}
	for _, issue := range []string{s.root, s.backlog, s.icebox} {
		launched[issue] = launchesOfToken(s.r.rt, s.r.tokenOf(issue, claim.RoleArchitect))
	}
	return launched
}

func (s *obligationScenario) joinNextArchitect(issue string, before int) {
	t, r := s.t, s.r
	t.Helper()
	token := r.tokenOf(issue, claim.RoleArchitect)
	testwait.Eventually(t, "the next architect of "+issue+" to launch", func() bool {
		return launchesOfToken(r.rt, token) > before
	})
	if former := r.claims[token]; former != nil {
		former.closeConn()
	}
	r.holdArchitectPrompt = s.hear(issue)
	r.agentOf(lastLaunch(t, r.rt, token))
	r.holdArchitectPrompt = nil
}

func (s *obligationScenario) followTheAnswer(next signedSession, issue, told string) {
	t := s.t
	t.Helper()
	status, raw := next.do(t, s.r.dispatch.base, http.MethodGet, "/api/v2/asks/"+told, nil)
	var read struct {
		ID       string `json:"id"`
		IssueKey string `json:"issue_key"`
		State    string `json:"state"`
		Answer   *struct {
			Text *string `json:"text"`
		} `json:"answer"`
	}
	if status != http.StatusOK || json.Unmarshal(raw, &read) != nil || read.ID != s.asks[issue] || read.IssueKey != issue ||
		read.State != "answered" || read.Answer == nil || read.Answer.Text == nil || *read.Answer.Text != "Keep the first layout." {
		t.Fatalf("the next architect of %s in session %s followed the ask %s it was told and read %d %s, want the person's saved answer to %s",
			issue, next.id, told, status, raw, s.asks[issue])
	}
}

func (s *obligationScenario) readTheRecoveredFailure(next signedSession) {
	t := s.t
	t.Helper()
	events, ok := s.roleFailedEventsVia(func(path string) ([]byte, error) { return next.get(s.r.dispatch.base, path) })
	found := s.failuresOfC(events)
	if !ok || len(found) != 1 || !s.isTheCommittedFailure(found[0]) {
		t.Fatalf("the next architect of %s in session %s reads the role failures %+v, want the one recovered failure of c equal to the committed %+v",
			s.root, next.id, events, s.failure.payload)
	}
}
