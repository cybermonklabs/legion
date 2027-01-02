package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const r72Wait = 15 * time.Second
const r72SuppressEnv = "LEGION_TEST_R72_SUPPRESS"

func TestR72AdmissionReplacements(t *testing.T) {
	t.Parallel()
	switch mode := os.Getenv(r72SuppressEnv); mode {
	case "", "blocker-reconcile", "fresh-admission", "controller-copy":
	default:
		t.Fatalf("unknown %s value %q", r72SuppressEnv, mode)
	}
	t.Run("blocker-only-recovery", r72BlockerRecovery)
	t.Run("fresh-decision-after-refusal", r72FreshAdmission)
}

func r72BlockerRecovery(t *testing.T) {
	r := newPersonHandoverRig(t, 1)
	silence := r72Controller(t, r)
	run := randomSuffix(t)
	candidate := r.create(asPerson, "Candidate-"+run, map[string]any{"labels": []string{"legion"}})
	blocker := r.create(asPerson, "Blocker-"+run, nil)
	holder := r.create(asPerson, "Occupant-"+run, map[string]any{"labels": []string{"legion"}})
	var cut atomic.Int64
	var suppress atomic.Bool
	if os.Getenv(r72SuppressEnv) == "blocker-reconcile" {
		endpoint, err := url.Parse(r.baseURL)
		if err != nil {
			t.Fatal(err)
		}
		proxy := httputil.NewSingleHostReverseProxy(endpoint)
		front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if suppress.Load() && req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+candidate.Key+"/workflow" {
				cut.Add(1)
				http.Error(w, "R72 suppressed the current workflow read", http.StatusServiceUnavailable)
				return
			}
			proxy.ServeHTTP(w, req)
		}))
		t.Cleanup(front.Close)
		r.scratch.acceptProofsAt(front.URL)
		r.cfg.DispatchURL = front.URL
	}
	r.boot()
	r.admit(holder.Key)
	before := r.setStatus(candidate.Key, "todo")
	open := r72Snapshot(t, r, candidate.Key)
	if !open.Admission.Eligible {
		t.Fatalf("%s before adding a blocker was ineligible: %+v", candidate.Key, open.Admission)
	}
	added := r.patch(candidate.Key, asPerson, map[string]any{"blocked_by": []string{blocker.Key}})
	blocked := r72Snapshot(t, r, candidate.Key)
	if before.Status != "todo" || added.Status != before.Status || blocked.Revision <= open.Revision || blocked.Admission.Eligible ||
		!slices.Equal(blocked.Admission.BlockedBy, []string{blocker.Key}) {
		t.Fatalf("adding only blocker %s did not change %s's eligibility at todo: before=%+v after=%+v", blocker.Key, candidate.Key, open.Admission, blocked.Admission)
	}
	r.setStatus(holder.Key, "backlog")
	settled(t, r.d, "release the only slot while the candidate is blocked", func(state api.State) bool {
		return !slices.Contains(state.Admission.Active, holder.Key)
	})
	if starts := r72Starts(r, candidate.Key, claim.RoleArchitect); starts != 0 {
		t.Fatalf("the blocked root %s started %d times", candidate.Key, starts)
	}
	omitted := r72WithholdPublication(t, r.scratch, candidate.Key, "issue.updated", "issue.eligibility_changed")
	if r.cfg.DispatchURL != r.baseURL {
		suppress.Store(true)
	}
	removed := r.patch(candidate.Key, asPerson, map[string]any{"blocked_by": []string{}})
	eligible := r72Snapshot(t, r, candidate.Key)
	if removed.Status != "todo" || eligible.Revision <= blocked.Revision || !eligible.Admission.Eligible || len(eligible.Admission.BlockedBy) != 0 {
		t.Fatalf("removing only blocker %s did not make %s eligible at todo: %+v", blocker.Key, candidate.Key, eligible)
	}
	if !slices.Contains(omitted(), removed.LastSeq) {
		t.Fatalf("UNKNOWN: the blocker removal's revision %d was not withheld", removed.LastSeq)
	}
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	r.boot()
	if !testwait.Holds(r72Wait, testwait.Poll, func() bool { return r72Starts(r, candidate.Key, claim.RoleArchitect) > 0 }) {
		if suppress.Load() && cut.Load() == 0 {
			t.Fatal("UNKNOWN: the blocker control reached no current workflow read")
		}
		t.Fatalf("R72 blocker-reconcile: %s did not start after the lost blocker update (workflow reads cut: %d)", candidate.Key, cut.Load())
	}
	if got := r72Starts(r, candidate.Key, claim.RoleArchitect); got != 1 {
		t.Fatalf("%s started %d architects after recovery, want one", candidate.Key, got)
	}
	r72OneStatus(t, r, candidate.Key, "in_progress")
	silence()
}

func r72FreshAdmission(t *testing.T) {
	r := newPersonHandoverRig(t, 1)
	suppress := os.Getenv(r72SuppressEnv) == "fresh-admission"
	silence := r72Controller(t, r)
	candidate := r.create(asPerson, "Root rejected on the previous blocker revision", map[string]any{"labels": []string{"legion"}})
	blocker := r.create(asPerson, "Blocker that arrives at the grant", nil)
	endpoint, err := url.Parse(r.baseURL)
	if err != nil {
		t.Fatal(err)
	}
	type grant struct {
		Key      string
		Revision int64
		Status   int
		Code     string
		Cut      bool
	}
	type grantIn struct {
		Revision int64  `json:"expected_sequence"`
		Checked  bool   `json:"check_admission"`
		Status   string `json:"status"`
	}
	path := "/api/v1/issues/" + candidate.Key
	grants := make(chan grant, 16)
	var checkedGrant sync.Mutex
	var firstSeen bool
	var freshRevision atomic.Int64
	proxy := httputil.NewSingleHostReverseProxy(endpoint)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		// Ported for A S14 and later: the daemon sends its checked admission on /api/v2 (dispatch.HTTPClient.patchIssue).
		if req.Method != http.MethodPatch || req.URL.Path != path && req.URL.Path != "/api/v2/issues/"+candidate.Key {
			proxy.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Error(err)
			http.Error(w, "read admission request", http.StatusBadRequest)
			return
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		var input grantIn
		if err := json.Unmarshal(body, &input); err != nil || !input.Checked || input.Status != "in_progress" {
			proxy.ServeHTTP(w, req)
			return
		}
		checkedGrant.Lock()
		defer checkedGrant.Unlock()
		id := req.Header.Get(dispatch.IdempotencyKeyHeader)
		if !firstSeen {
			firstSeen = true
			status, answer := dispatchAnswerAs(t, r.baseURL, http.MethodPatch, path,
				map[string]any{"blocked_by": []string{blocker.Key}}, asPerson)
			if status != http.StatusOK {
				t.Errorf("add the blocker before the first grant: HTTP %d %s", status, answer)
				http.Error(w, "could not add blocker", http.StatusInternalServerError)
				return
			}
		} else if revision := freshRevision.Load(); suppress && revision > 0 && input.Revision >= revision {
			select {
			case grants <- grant{Key: id, Revision: input.Revision, Status: http.StatusServiceUnavailable, Cut: true}:
			default:
			}
			http.Error(w, "R72 suppressed the fresh admission", http.StatusServiceUnavailable)
			return
		}
		answer := httptest.NewRecorder()
		proxy.ServeHTTP(answer, req)
		for key, values := range answer.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
		var response struct{ Code string }
		_ = json.Unmarshal(answer.Body.Bytes(), &response)
		select {
		case grants <- grant{Key: id, Revision: input.Revision, Status: answer.Code, Code: response.Code}:
		default:
			t.Error("too many checked grants for one issue")
		}
	}))
	t.Cleanup(front.Close)
	r.scratch.acceptProofsAt(front.URL)
	r.cfg.DispatchURL = front.URL
	r.boot()
	r.setStatus(candidate.Key, "todo")
	refused := testwait.ReceiveWithin(t, r72Wait, "the first checked admission", "the real Dispatch refusal", grants)
	if refused.Key == "" || refused.Revision == 0 || refused.Status != http.StatusConflict || refused.Code != "ISSUE_CHANGED" {
		t.Fatalf("the first grant was not a revision refusal: %+v", refused)
	}
	blocked := r72Snapshot(t, r, candidate.Key)
	if blocked.Status != "todo" || blocked.Admission.Eligible || !slices.Equal(blocked.Admission.BlockedBy, []string{blocker.Key}) ||
		r72Starts(r, candidate.Key, claim.RoleArchitect) != 0 {
		t.Fatalf("the refused grant admitted %s while blocked: %+v", candidate.Key, blocked)
	}
	freshRevision.Store(blocked.Revision + 1)
	fresh := r.patch(candidate.Key, asPerson, map[string]any{"blocked_by": []string{}})
	timer := time.NewTimer(r72Wait)
	defer timer.Stop()
	for {
		select {
		case result := <-grants:
			if result.Revision < fresh.LastSeq && result.Status == http.StatusConflict {
				continue
			}
			if result.Cut {
				if result.Key == "" || result.Key == refused.Key || result.Revision < fresh.LastSeq {
					t.Fatalf("UNKNOWN: suppressed request was not a fresh decision: refused %+v, revision %d, cut %+v", refused, fresh.LastSeq, result)
				}
				if testwait.Holds(r72Wait, testwait.Poll, func() bool {
					return r72Starts(r, candidate.Key, claim.RoleArchitect) > 0
				}) {
					t.Fatalf("the suppressed grant launched an architect for %s", candidate.Key)
				}
				if starts := r72Starts(r, candidate.Key, claim.RoleArchitect); starts != 0 || r.issue(candidate.Key).Status != "todo" {
					t.Fatalf("the suppressed grant admitted %s: architect starts=%d", candidate.Key, starts)
				}
				t.Fatalf("R72 fresh-admission cut: refused %+v, suppressed %+v at or after blocker removal revision %d", refused, result, fresh.LastSeq)
			}
			if suppress {
				t.Fatalf("UNKNOWN: the fresh admission control passed a request without cutting it: %+v", result)
			}
			if result.Key == "" || result.Key == refused.Key || result.Revision < fresh.LastSeq || result.Status != http.StatusOK {
				t.Fatalf("R72 fresh-admission: refused %+v, after removing the blocker at %d got %+v", refused, fresh.LastSeq, result)
			}
			t.Logf("%s refused at revision %d under %s and granted at revision %d under %s", candidate.Key, refused.Revision, refused.Key, result.Revision, result.Key)
			testwait.WithinPolling(t, r72Wait, testwait.Poll, "the fresh grant's architect", func() bool {
				return r72Starts(r, candidate.Key, claim.RoleArchitect) > 0
			})
			if got := r72Starts(r, candidate.Key, claim.RoleArchitect); got != 1 {
				t.Fatalf("fresh grant for %s started %d architects, want one", candidate.Key, got)
			}
			r72OneStatus(t, r, candidate.Key, "in_progress")
			silence()
			return
		case <-timer.C:
			if suppress {
				t.Fatal("UNKNOWN: the fresh admission control intercepted no new checked request")
			}
			t.Fatalf("R72 fresh-admission: %s did not request a fresh grant after revision %d was refused", candidate.Key, refused.Revision)
		}
	}
}

func r72WithholdPublication(t *testing.T, board *scratchDispatch, issue string, kinds ...string) func() []int64 {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(t.Context()) })
	if _, err := conn.Exec(t.Context(), `create function r72_withhold_publication() returns trigger language plpgsql as $$
		begin new.published_at := '-infinity'; return new; end $$`); err != nil {
		t.Fatal(err)
	}
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	var values []string
	for _, kind := range kinds {
		values = append(values, quote(kind))
	}
	trigger := fmt.Sprintf(`create trigger r72_withhold_publication before insert on events for each row
		when (new.issue_key = %s and new.type in (%s)) execute function r72_withhold_publication()`, quote(issue), strings.Join(values, ","))
	if _, err := conn.Exec(t.Context(), trigger); err != nil {
		t.Fatal(err)
	}
	return func() []int64 {
		t.Helper()
		rows, err := conn.Query(t.Context(), `select id, seq, type from events where issue_key=$1 and published_at='-infinity' order by id`, issue)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var revisions []int64
		for rows.Next() {
			var id, revision int64
			var kind string
			if err := rows.Scan(&id, &revision, &kind); err != nil {
				t.Fatal(err)
			}
			revisions = append(revisions, revision)
			t.Logf("withheld publication for %s: %s, event %d, revision %d", issue, kind, id, revision)
		}
		if err := rows.Err(); err != nil || len(revisions) == 0 {
			t.Fatalf("UNKNOWN: withheld revisions for %s: %v (%v)", issue, revisions, err)
		}
		if _, err := conn.Exec(t.Context(), `drop trigger r72_withhold_publication on events`); err != nil {
			t.Fatal(err)
		}
		return revisions
	}
}

func r72Controller(t *testing.T, r *personHandoverRig) func() {
	t.Helper()
	project, err := claim.ProjectToken(r.cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	role := string(claim.ControllerToken(project))
	const session = "ses-r72-controller"
	registerProjectControllerAs(t, r.cfg.PostgresDSN, project, session)
	listener := newNoticeListener()
	listener.holds(role, session)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	r.cfg.EnvoyURL = server.URL
	tune := r.tune
	r.tune = func(o *overrides) {
		if tune != nil {
			tune(o)
		}
		o.controllerTicks = make(chan time.Time)
	}
	return func() {
		t.Helper()
		roleTopic := notify.RoleTopicPrefix + role
		legacyTopic := "notifications.legion." + project + ".controller"
		const planted = "planted R72 controller relay"
		plant := os.Getenv(r72SuppressEnv) == "controller-copy"
		if plant {
			res, err := http.Post(server.URL+"/v1/messages/publish", "application/json", strings.NewReader(
				fmt.Sprintf(`{"topic":%q,"message":%q}`, roleTopic, planted)))
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.StatusCode != http.StatusOK {
				t.Fatalf("controller receipt control returned %s", res.Status)
			}
		}
		var pending, retained int
		if err := r.pool.QueryRow(t.Context(), `select
			(select count(*) from outbox where kind = $1),
			(select count(*) from published_controller_notices where project = $2)`,
			record.OutboxKindControllerNotice, project).Scan(&pending, &retained); err != nil {
			t.Fatal(err)
		}
		accepted := append(listener.acceptedOn(roleTopic), listener.acceptedOn(legacyTopic)...)
		if plant && !slices.ContainsFunc(accepted, func(receipt listenerPublish) bool {
			return receipt.Topic == roleTopic && receipt.Message == planted
		}) {
			t.Fatalf("UNKNOWN: the controller listener did not record the planted receipt on %s", roleTopic)
		}
		if ticks := controllerTicks(t, r.pool); ticks != 0 || pending != 0 || retained != 0 || len(accepted) != 0 {
			t.Fatalf("R72 controller-copy: %s ran %d legacy ticks, queued %d controller copies, retained %d and sent %+v",
				r.cfg.Project, ticks, pending, retained, accepted)
		}
		t.Logf("registered controller %s received zero copies and had none pending", role)
	}
}

func r72Snapshot(t *testing.T, r *personHandoverRig, key string) dispatch.WorkflowSnapshot {
	t.Helper()
	client := dispatch.New(r.baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(r.scratch.token, nil))
	return readTypedPlan(t, client, key)
}

func r72Starts(r *personHandoverRig, issue string, role claim.Role) int {
	var count int
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role == role {
			count++
		}
	}
	return count
}

func r72OneStatus(t *testing.T, r *personHandoverRig, issue, status string) {
	t.Helper()
	var ids []int64
	for _, event := range scratchEventsOf(t, r.baseURL, issue) {
		if event.Type != "issue.updated" {
			continue
		}
		var update struct {
			Status  string   `json:"status"`
			Changed []string `json:"changed"`
		}
		if err := json.Unmarshal(event.Payload, &update); err != nil {
			t.Fatal(err)
		}
		if update.Status == status && slices.Contains(update.Changed, "status") {
			ids = append(ids, event.ID)
		}
	}
	if len(ids) != 1 {
		t.Fatalf("%s had %d status events for %s, want one: %v", issue, len(ids), status, ids)
	}
	t.Logf("%s reached %s in event %d", issue, status, ids[0])
}
