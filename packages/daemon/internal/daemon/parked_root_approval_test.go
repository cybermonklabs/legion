package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type parkedApprovalTransport struct {
	patches     int
	beforePatch func()
	keys        []string
	replies     []int
}

func (trace *parkedApprovalTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPatch {
		return http.DefaultTransport.RoundTrip(req)
	}
	trace.patches++
	if trace.patches == 1 && trace.beforePatch != nil {
		trace.beforePatch()
	}
	trace.keys = append(trace.keys, req.Header.Get(dispatch.IdempotencyKeyHeader))
	reply, err := http.DefaultTransport.RoundTrip(req)
	if err == nil {
		trace.replies = append(trace.replies, reply.StatusCode)
	}
	return reply, err
}

func TestPersistedHandoverRespectsThePersonsLaterParkInDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		status       string
		laterPark    bool
		explicitZero bool
		queued       bool
		keyed        bool
		labelFirst   bool
		retitle      bool
		superseded   bool
	}{
		{name: "first label handover", status: "triage"},
		{name: "historical keyed approval before later backlog", status: "backlog", laterPark: true, keyed: true},
		{name: "first keyed approval handover", status: "backlog", keyed: true},
		{name: "first keyed approval after parking a labelled proposal", status: "backlog", keyed: true, labelFirst: true},
		{name: "first keyed approval with a concurrent retitle", status: "backlog", keyed: true, retitle: true},
		{name: "an approval superseded by a change request", status: "backlog", keyed: true, superseded: true},
		{name: "first approval handover", status: "backlog", queued: true},
		{name: "first historical approval handover", status: "backlog"},
		{name: "queued approval before later backlog", status: "backlog", laterPark: true, queued: true},
		{name: "historical missing approval sequence before later backlog", status: "backlog", laterPark: true},
		{name: "historical explicit zero before later backlog", status: "backlog", laterPark: true, explicitZero: true},
		{name: "historical missing approval sequence before later icebox", status: "icebox", laterPark: true},
		{name: "historical label handover before later triage", status: "triage", laterPark: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPersonHandoverRig(t, 1)
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			root := r.create(asSession, tc.name, nil)
			if root.Status != "triage" {
				t.Fatalf("premise: the unlabelled root was created at %s, want triage", root.Status)
			}
			if tc.labelFirst {
				root = r.addLabel(root.Key, asPerson, dispatch.LegionLabel)
				root = r.setStatus(root.Key, tc.status)
			} else {
				if tc.status != "triage" {
					r.setStatus(root.Key, tc.status)
				}
				root = r.addLabel(root.Key, asPerson, dispatch.LegionLabel)
			}
			if root.Status != tc.status {
				t.Fatalf("premise: adding the label left the root at %s, want %s", root.Status, tc.status)
			}
			trace := &parkedApprovalTransport{}
			wire := dispatch.New(r.baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, r.cfg.Project, trace))
			intentSeq := root.LastSeq
			if tc.status != "triage" {
				review := r.approve(root.PrimaryArtifactID)
				approved := r.newestEvent(root.Key, "artifact.approved", func(event scratchEvent) bool {
					return event.Actor == (scratchActor{Kind: "user", ID: "smoke"}) && event.version() == review.Version
				})
				intentSeq = approved.Seq
				if tc.queued {
					raw, found, err := wire.IssueEvent(ctx, root.Key, approved.ID)
					if err != nil || !found {
						t.Fatalf("read the approval event %d: found=%t, err=%v", approved.ID, found, err)
					}
					fact, _, err := intake.DecodeDispatchEvent(r.cfg.Project, root.Key, raw)
					if err != nil {
						t.Fatalf("decode the approval event: %v", err)
					}
					approval, ok := fact.(intake.DispatchArtifact)
					if !ok || !approval.PersonApproval() || approval.Mark.Seq != intentSeq {
						t.Fatalf("premise: read the person's approval at %d, got %+v", intentSeq, fact)
					}
					w := &workflowRuntime{dispatch: wire}
					approval, err = w.prepareArtifact(ctx, approval)
					if err != nil {
						t.Fatalf("prepare the approval against Dispatch: %v", err)
					}
					engine := workflow.New(records, workflow.Config{Project: r.cfg.Project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
					applyFact(t, pool, "dispatch", approved.factID(), approval, engine)
				}
			}
			if !tc.queued {
				write := record.PersonHandoverStatusWrite("todo", tc.status)
				if tc.keyed {
					write.ApprovalSeq = intentSeq
				}
				enqueueOutbox(t, pool, records, mustOutboxRow(t, root.Key, write, time.Now()))
			}
			row := record.OutboxRow{Issue: root.Key, Kind: record.OutboxKindDispatchStatus}
			if err := pool.QueryRow(ctx, `select id, payload, created_at from outbox where issue = $1 and kind = $2`,
				row.Issue, row.Kind).Scan(&row.ID, &row.Payload, &row.CreatedAt); err != nil {
				t.Fatalf("read the persisted handover for %s: %v", root.Key, err)
			}
			if tc.explicitZero {
				if err := pool.QueryRow(ctx, `update outbox set payload = payload || '{"approvalSeq":0}'::jsonb where id = $1 returning payload`,
					row.ID).Scan(&row.Payload); err != nil {
					t.Fatalf("store the historical explicit zero: %v", err)
				}
			}
			if tc.queued || tc.keyed {
				var payload record.StatusWrite
				if err := json.Unmarshal(row.Payload, &payload); err != nil || payload.ApprovalSeq != intentSeq {
					t.Fatalf("the queued handover must retain approval %d: payload=%s, err=%v", intentSeq, row.Payload, err)
				}
			}
			if !tc.queued && !tc.keyed {
				var fields map[string]json.RawMessage
				if err := json.Unmarshal(row.Payload, &fields); err != nil {
					t.Fatal(err)
				}
				sequence, present := fields["approvalSeq"]
				if present != tc.explicitZero || present && string(sequence) != "0" {
					t.Fatalf("premise: wrong historical payload: %s", row.Payload)
				}
			}
			if tc.laterPark {
				todo := r.setStatus(root.Key, "todo")
				parked := r.setStatus(root.Key, tc.status)
				stop := r.newestEvent(root.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == parked.LastSeq })
				if todo.LastSeq <= intentSeq || stop.Seq <= todo.LastSeq || stop.status() != tc.status || stop.Actor != (scratchActor{Kind: "user", ID: "smoke"}) {
					t.Fatalf("premise: intent %d, person Todo %d, later person park %+v", intentSeq, todo.LastSeq, stop)
				}
			}
			if tc.superseded {
				r.requestChanges(root.PrimaryArtifactID, "Please explain the limit.")
				current, err := wire.Approval(ctx, root.PrimaryArtifactID)
				if err != nil || current.Seq <= intentSeq || current.State != "changes_requested" {
					t.Fatalf("premise: the current decision did not supersede approval %d: %+v, %v", intentSeq, current, err)
				}
			}
			if got := readIssue(t, pool, root.Key); got != nil {
				t.Fatalf("premise: no intake populated a local stop record: %+v", got)
			}
			before, events := r.issue(root.Key), r.issueEvents(root.Key)
			if tc.retitle {
				trace.beforePatch = func() {
					changed := r.patch(root.Key, asPerson, map[string]any{"title": "A clarified title"})
					if changed.LastSeq != before.LastSeq+1 || changed.Status != before.Status {
						t.Fatalf("premise: the retitle changed %s/%d to %s/%d", before.Status, before.LastSeq, changed.Status, changed.LastSeq)
					}
				}
			}
			var persisted record.OutboxRow
			if err := pool.QueryRow(ctx, `select payload, created_at from outbox where id = $1`, row.ID).Scan(&persisted.Payload, &persisted.CreatedAt); err != nil {
				t.Fatalf("reload handover row %d after Dispatch's writes: %v", row.ID, err)
			}
			if !slices.Equal(persisted.Payload, row.Payload) || !persisted.CreatedAt.Equal(row.CreatedAt) {
				t.Fatalf("the original persisted row %d changed while Dispatch moved: before %s, after %s", row.ID, row.Payload, persisted.Payload)
			}
			row.Payload = persisted.Payload
			row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
			runner := &outbox{pool: pool, records: records, dispatchProject: r.cfg.Project, dispatch: wire, log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("execute persisted handover %d: %v", row.ID, err)
			}
			after := r.issue(root.Key)
			if tc.laterPark || tc.superseded {
				if trace.patches != 0 || after.Status != tc.status || after.LastSeq != before.LastSeq {
					t.Fatalf("stale handover sent %d PATCH requests and left %s at %s/%d, want %s/%d with no PATCH", trace.patches, root.Key, after.Status, after.LastSeq, tc.status, before.LastSeq)
				}
				requireEventsUnchanged(t, r.baseURL, root.Key, "executing the stale handover", events)
				return
			}
			if tc.retitle {
				if !slices.Equal(trace.replies, []int{http.StatusConflict, http.StatusOK}) ||
					len(trace.keys) != 2 || trace.keys[0] == "" || trace.keys[1] == "" || trace.keys[0] == trace.keys[1] ||
					after.Status != "todo" || after.LastSeq != before.LastSeq+2 {
					t.Fatalf("retitled handover got replies %v with keys %v and left %s/%d, want one rejected and one accepted request",
						trace.replies, trace.keys, after.Status, after.LastSeq)
				}
				return
			}
			if trace.patches != 1 || after.Status != "todo" || after.LastSeq <= before.LastSeq {
				t.Fatalf("first handover sent %d PATCH requests and left %s at %s/%d, want one accepted Todo after %d", trace.patches, root.Key, after.Status, after.LastSeq, before.LastSeq)
			}
		})
	}
}

func TestFreshSpecApprovalLeavesTheRootParkedUntilThePersonsTodo(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			r := newPersonHandoverRig(t, 1)
			r.boot()
			root := r.create(asSession, "Approval while the root is parked", map[string]any{"labels": []string{dispatch.LegionLabel}})
			r.admit(root.Key)
			generation := r.record(root.Key).Generation
			stopped := r.setStatus(root.Key, status)
			stop := r.newestEvent(root.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == stopped.LastSeq })
			r.applied(stop)
			before := r.record(root.Key)
			if generation == 0 || before.Generation != generation || before.StoppedBy != root.Key || before.Status != status {
				t.Fatalf("premise: the person stopped the admitted generation %d at %s, got %+v", generation, status, before)
			}

			review := r.approve(root.PrimaryArtifactID)
			approved := r.newestEvent(root.Key, "artifact.approved", func(event scratchEvent) bool {
				return event.Actor == (scratchActor{Kind: "user", ID: "smoke"}) && event.version() == review.Version
			})
			r.applied(approved)
			r.notQueued(root.Key, status, 0)
			if after := r.record(root.Key); after.Generation != generation || after.StoppedBy != root.Key {
				t.Fatalf("approval changed the parked generation %d: %+v", generation, after)
			}

			todo := r.setStatus(root.Key, "todo")
			resume := r.newestEvent(root.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == todo.LastSeq })
			if resume.Seq <= approved.Seq || resume.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || resume.status() != "todo" {
				t.Fatalf("expected a separate person Todo after approval %d, got %+v", approved.Seq, resume)
			}
			r.applied(resume)
			testwait.Eventually(t, "the person's Todo to open the next generation", func() bool {
				next := r.record(root.Key)
				return next.Generation == generation+1 && next.StoppedBy == "" && next.LastDispatchSeq >= resume.Seq
			})
			daemon := scratchActor{Kind: "session", ID: dispatch.DaemonSession(root.Key)}
			for _, event := range r.issueEvents(root.Key) {
				if event.Seq > stop.Seq && event.Seq <= resume.Seq && event.Type == "issue.updated" && event.Actor == daemon && event.status() == "todo" {
					t.Fatalf("unexpected daemon Todo between the park and the person's move: %+v", event)
				}
			}
		})
	}
}

func TestAHistoryStoppedRootKeepsItsCurrentApprovalForThePersonsTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		newerReview       bool
		newerStop         bool
		approvalAfterTodo bool
	}{
		{name: "the approval while stopped"},
		{name: "the approval follows Todo before first admission", approvalAfterTodo: true},
		{name: "a newer approved version", newerReview: true},
		{name: "a newer stop", newerStop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPersonHandoverRig(t, 1)
			root := r.create(asSession, "Approval before Legion records the root", map[string]any{"labels": []string{dispatch.LegionLabel}})
			r.setStatus(root.Key, "todo")
			parked := r.setStatus(root.Key, "backlog")
			var todo scratchIssue
			if tc.approvalAfterTodo {
				todo = r.setStatus(root.Key, "todo")
			}
			review := r.approve(root.PrimaryArtifactID)
			if tc.newerReview {
				version := r.editDocument(root.PrimaryArtifactID, insertAtEnd("Use the revised plan."))
				review = r.approve(root.PrimaryArtifactID)
				if review.Version != version {
					t.Fatalf("approved version = %d, want edited version %d", review.Version, version)
				}
			}
			approved := r.newestEvent(root.Key, "artifact.approved", func(event scratchEvent) bool {
				return event.version() == review.Version && event.Actor == review.Actor
			})
			if approved.Seq <= parked.LastSeq || review.CreatedAt.IsZero() {
				t.Fatalf("premise: named approval should follow the stop and have its original time: %+v, %+v", approved, review)
			}
			if tc.newerStop {
				r.setStatus(root.Key, "todo")
				parked = r.setStatus(root.Key, "icebox")
			}
			r.onTheBus(root.Key, approved)
			beforeBoot := parked.LastSeq
			if tc.approvalAfterTodo {
				beforeBoot = todo.LastSeq
			}
			change := r.newestEvent(root.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == beforeBoot })
			r.onTheBus(root.Key, change)
			var recorded bool
			if err := r.pool.QueryRow(t.Context(), `select exists (select from issues where key = $1)`, root.Key).Scan(&recorded); err != nil || recorded {
				t.Fatalf("the fixture has a local issue before the daemon starts: recorded=%t err=%v", recorded, err)
			}
			recordOutboxWrites(t, r.pool)

			starts := make(chan record.SuperviseRequest, 2)
			r.tune = func(o *overrides) {
				o.beforeStartTask = func(ctx context.Context, row record.OutboxRow, start record.SuperviseRequest) {
					if row.Issue == root.Key && start.Role == claim.RoleArchitect {
						select {
						case starts <- start:
						case <-ctx.Done():
						}
					}
				}
			}
			r.boot()
			if !tc.approvalAfterTodo {
				requireNoHistoryRootAdmission(t, r, root.Key, parked.Status)
				r.notQueued(root.Key, parked.Status, 0)
				todo = r.setStatus(root.Key, "todo")
			}
			resume := r.newestEvent(root.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == todo.LastSeq })
			if resume.Seq <= parked.LastSeq || resume.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || resume.status() != "todo" {
				t.Fatalf("expected the person's direct Todo after the last stop: %+v", resume)
			}
			if tc.approvalAfterTodo && approved.Seq <= resume.Seq {
				t.Fatalf("premise: approval %d should follow the person's Todo %d", approved.Seq, resume.Seq)
			}
			var start record.SuperviseRequest
			select {
			case start = <-starts:
			case <-testwait.Context(t).Done():
				t.Fatalf("the person's Todo never starts the root's architect; daemon log:\n%s", r.logs.String())
			}
			if tc.approvalAfterTodo && (r.processed("dispatch", resume.factID()) || r.processed("dispatch", approved.factID())) {
				t.Fatal("the first architect must get the standing approval from the boot listing before either preboot event is applied")
			}
			var decisions []record.DecisionMark
			if start.Kept != nil {
				decisions = start.Kept.Decisions
			}
			if tc.newerStop {
				if len(decisions) != 0 {
					t.Fatalf("the architect received an approval from before the newer stop: %+v", decisions)
				}
				return
			}
			if len(decisions) != 1 {
				t.Fatalf("the architect got %d kept decisions, want the current approval: %+v", len(decisions), decisions)
			}
			got := decisions[0]
			if got.Issue != root.Key || got.Ref != dispatch.DocumentRef(root.Key, true, "") || got.Actor != "user:smoke" ||
				got.Decision != record.DecisionDesignApproved || !got.At.Equal(review.CreatedAt) ||
				got.Artifact != root.PrimaryArtifactID || got.Version != review.Version || got.Seq != approved.Seq {
				t.Fatalf("the architect got approval %+v, want %s version %d at %s by user:smoke, sequence %d",
					got, root.PrimaryArtifactID, review.Version, review.CreatedAt, approved.Seq)
			}
		})
	}
	t.Run("boot isolates a stale Todo from other roots", checkHistoryRootAdmissionRead)
}

func requireNoHistoryRootAdmission(t *testing.T, r *personHandoverRig, key, status string) {
	t.Helper()
	if got := r.issue(key); got.Status != status {
		t.Fatalf("Dispatch shows %s at %s, want %s", key, got.Status, status)
	}
	if row := readIssue(t, r.pool, key); row != nil {
		t.Fatalf("the daemon recorded %s despite its Dispatch status %s: %+v", key, status, row)
	}
	requireNoHistoryRootStart(t, r, key)
}

func requireNoHistoryRootStart(t *testing.T, r *personHandoverRig, key string) {
	t.Helper()
	var slotted, reserved bool
	var starts int
	if err := r.pool.QueryRow(t.Context(), `select
		exists (select from slots where issue = $1),
		exists (select from admission_slot_reservations where issue = $1),
		(select count(*) from outbox_written where issue = $1 and kind = $2 and payload->>'op' = 'start')`,
		key, string(record.OutboxKindSupervise)).Scan(&slotted, &reserved, &starts); err != nil {
		t.Fatalf("read the admission of %s: %v", key, err)
	}
	if slotted || reserved || starts != 0 {
		t.Fatalf("%s had slot=%t, reservation=%t, %d start writes, want none", key, slotted, reserved, starts)
	}
	for _, call := range r.rt.Calls() {
		if call.Spec.Issue == key && (call.Method == "Spawn" || call.Method == "Resume") {
			t.Fatalf("%s launched a worker: %+v", key, call)
		}
	}
}

func checkHistoryRootAdmissionRead(t *testing.T) {
	r := newPersonHandoverRig(t, 4)
	type approvedRoot struct {
		issue    scratchIssue
		review   scratchReview
		approval scratchEvent
	}
	makeParkedRoot := func(title, blocker string) approvedRoot {
		t.Helper()
		root := r.create(asSession, title, map[string]any{"labels": []string{dispatch.LegionLabel}})
		r.setStatus(root.Key, "todo")
		root = r.setStatus(root.Key, "backlog")
		review := r.approve(root.PrimaryArtifactID)
		approved := r.newestEvent(root.Key, "artifact.approved", func(event scratchEvent) bool {
			return event.Actor == review.Actor && event.version() == review.Version
		})
		if blocker != "" {
			root = r.patch(root.Key, asPerson, map[string]any{"blocked_by": []string{blocker}})
		}
		r.onTheBus(root.Key, approved)
		if row := readIssue(t, r.pool, root.Key); row != nil {
			t.Fatalf("premise: %s already has a local row: %+v", root.Key, row)
		}
		return approvedRoot{issue: root, review: review, approval: approved}
	}
	moveToTodo := func(root approvedRoot) (scratchIssue, scratchEvent) {
		t.Helper()
		todo := r.setStatus(root.issue.Key, "todo")
		resume := r.newestEvent(todo.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == todo.LastSeq })
		if resume.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || resume.status() != "todo" || resume.Seq <= root.approval.Seq {
			t.Fatalf("expected a direct person Todo after the approval: %+v", resume)
		}
		r.onTheBus(todo.Key, resume)
		return todo, resume
	}
	closed, _ := moveToTodo(makeParkedRoot("Collect the depot receipts", ""))
	skewed, _ := moveToTodo(makeParkedRoot("Archive the safety advisories", ""))
	retitledRoot := makeParkedRoot("Route the missing freight vouchers", "")
	retitled, _ := moveToTodo(retitledRoot)
	blocker := r.create(asSession, "Unfinished blocker", nil)
	bootBlocked := makeParkedRoot("Archive the quarterly billing records", blocker.Key)
	blocked, _ := moveToTodo(bootBlocked)
	liveBlocked := makeParkedRoot("Publish the warehouse inventory report", blocker.Key)
	livePark := r.newestEvent(liveBlocked.issue.Key, "issue.updated", func(event scratchEvent) bool {
		return event.Seq == liveBlocked.issue.LastSeq
	})
	r.onTheBus(liveBlocked.issue.Key, livePark)
	client := typedPlanDispatchClient(t, r.cfg)
	view, err := client.WorkflowSnapshot(t.Context(), blocked.Key)
	if err != nil || !view.Open || !view.Labeled || view.Status != "todo" || view.Admission.Eligible ||
		!slices.Contains(view.Admission.BlockedBy, blocker.Key) {
		t.Fatalf("premise: %s is an open labelled Todo blocked by %s: %+v, %v", blocked.Key, blocker.Key, view, err)
	}
	recordOutboxWrites(t, r.pool)
	for _, statement := range []string{
		`create table history_admission_written (issue text)`,
		`create function record_history_admission() returns trigger language plpgsql as $$
			begin insert into history_admission_written (issue) values (new.key); return null; end $$`,
		`create trigger record_history_admission after insert on issues for each row execute function record_history_admission()`,
	} {
		if _, err := r.pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("record local issue inserts: %v", err)
		}
	}

	target, err := url.Parse(r.baseURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	route := proxy.Director
	proxy.Director = func(req *http.Request) {
		route(req)
		req.Header.Del("Accept-Encoding")
	}
	cutListing := func(response *http.Response) error {
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		response.Body = io.NopCloser(bytes.NewReader(body))
		if err != nil {
			return err
		}
		var page struct {
			Items []scratchIssue `json:"items"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return err
		}
		for _, captured := range []scratchIssue{closed, skewed, retitled, blocked} {
			if !slices.ContainsFunc(page.Items, func(issue scratchIssue) bool {
				return issue.Key == captured.Key && issue.Status == "todo" && issue.LastSeq == captured.LastSeq
			}) {
				return fmt.Errorf("boot listing did not capture %s at Todo %d", captured.Key, captured.LastSeq)
			}
		}
		ctx := response.Request.Context()
		if err := patchHistoryAdmissionIssue(ctx, r.baseURL, closed.Key, `{"status":"done"}`); err != nil {
			return err
		}
		return patchHistoryAdmissionIssue(ctx, r.baseURL, retitled.Key, `{"title":"Still the same Todo"}`)
	}
	var listOnce, historyOnce sync.Once
	var listErr, historyErr error
	proxy.ModifyResponse = func(response *http.Response) error {
		req := response.Request
		if req.Method != http.MethodGet || response.StatusCode != http.StatusOK {
			return nil
		}
		switch {
		case req.URL.Path == "/api/v2/issues" && req.URL.Query().Get("project") == r.cfg.Project:
			listOnce.Do(func() { listErr = cutListing(response) })
			return listErr
		case req.URL.Path == "/api/v2/issues/"+skewed.Key+"/events" && req.URL.Query().Get("after") == "0":
			historyOnce.Do(func() {
				historyErr = patchHistoryAdmissionIssue(req.Context(), r.baseURL, skewed.Key, `{"status":"done"}`)
			})
			return historyErr
		}
		return nil
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(server.Close)
	r.cfg.DispatchURL = server.URL
	r.scratch.acceptProofsAt(server.URL)

	starts := map[string]chan record.SuperviseRequest{
		retitled.Key:          make(chan record.SuperviseRequest, 1),
		blocked.Key:           make(chan record.SuperviseRequest, 1),
		liveBlocked.issue.Key: make(chan record.SuperviseRequest, 1),
	}
	r.tune = func(o *overrides) {
		o.beforeStartTask = func(_ context.Context, row record.OutboxRow, start record.SuperviseRequest) {
			ch := starts[row.Issue]
			if ch != nil && start.Role == claim.RoleArchitect {
				select {
				case ch <- start:
				default:
				}
			}
		}
	}
	r.boot()
	checkClosed := func() {
		t.Helper()
		for _, todo := range []scratchIssue{closed, skewed} {
			close := r.newestEvent(todo.Key, "issue.closed", nil)
			if close.Seq <= todo.LastSeq || close.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || close.status() != "done" {
				t.Fatalf("expected the person's close after captured Todo %d: %+v", todo.LastSeq, close)
			}
			requireNoHistoryRootAdmission(t, r, todo.Key, "done")
			var inserted bool
			if err := r.pool.QueryRow(t.Context(), `select exists (select from history_admission_written where issue = $1)`,
				todo.Key).Scan(&inserted); err != nil || inserted {
				t.Fatalf("the stale Todo of %s created a local row: inserted=%t, err=%v", todo.Key, inserted, err)
			}
		}
	}
	checkClosed()
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the Todo captured at boot to record its first generation and standing approval", func() bool {
		if readIssue(t, r.pool, blocked.Key) == nil {
			return false
		}
		if err := historyRootPrepared(t.Context(), r, blocked.Key, bootBlocked.approval.Seq); err != nil {
			t.Fatalf("the blocked Todo %d captured at boot created a row without its prepared approval: %v", blocked.LastSeq, err)
		}
		return true
	})
	select {
	case start := <-starts[retitled.Key]:
		if start.Kept == nil || len(start.Kept.Decisions) != 1 || start.Kept.Decisions[0].Seq != retitledRoot.approval.Seq {
			t.Fatalf("the retitled Todo started with %+v, want its standing approval %d", start.Kept, retitledRoot.approval.Seq)
		}
	case <-testwait.Context(t).Done():
		t.Fatalf("the retitled Todo did not start after the other issues' stale reads:\n%s", r.logs.String())
	}

	var boot int64
	if err := r.pool.QueryRow(t.Context(), `select max(id) from daemon_boot where project = $1`, r.cfg.Project).Scan(&boot); err != nil {
		t.Fatalf("read the first native boot: %v", err)
	}
	testwait.Eventually(t, "the native boot's first issue roster pass to finish", func() bool {
		return r.processed("daemon", bootPassEvent(r.cfg.Project, boot))
	})
	js, err := jetstream.New(testnats.Connect(t, r.cfg.NatsURLs[0]))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream, err := js.Stream(testwait.Context(t), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	liveKey := liveBlocked.issue.Key
	awaitLiveIssueEvent := func(event scratchEvent) {
		t.Helper()
		unscoped, _ := historyAdmissionNotification(t, stream, dispatchSubject(liveKey, event.Type), event, 0)
		scoped, _ := historyAdmissionNotification(t, stream, dispatchSubject(r.cfg.Project+"."+liveKey, event.Type), event, 0)
		dispatchHandled(t, js, r.cfg.Project, max(unscoped, scoped))
	}
	awaitLiveIssueEvent(liveBlocked.approval)
	awaitLiveIssueEvent(livePark)
	requireNoHistoryRootAdmission(t, r, liveKey, "backlog")

	_, liveTodo := moveToTodo(liveBlocked)
	awaitLiveIssueEvent(liveTodo)
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the live blocked Todo to record its first generation and standing approval", func() bool {
		if readIssue(t, r.pool, liveKey) == nil {
			return false
		}
		if err := historyRootPrepared(t.Context(), r, liveKey, liveBlocked.approval.Seq); err != nil {
			t.Fatalf("the live blocked Todo %d created a row without its prepared approval: %v", liveTodo.Seq, err)
		}
		return true
	})
	for _, root := range []approvedRoot{bootBlocked, liveBlocked} {
		key := root.issue.Key
		view, err := client.WorkflowSnapshot(t.Context(), key)
		if err != nil || view.Status != "todo" || view.Admission.Eligible || !slices.Contains(view.Admission.BlockedBy, blocker.Key) {
			t.Fatalf("Dispatch does not show %s waiting at Todo for %s: %+v, %v", key, blocker.Key, view, err)
		}
		requireNoHistoryRootStart(t, r, key)
	}

	beforeClose, err := stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatalf("read JetStream's position before closing %s: %v", blocker.Key, err)
	}
	finished := r.setStatus(blocker.Key, "done")
	closeEvent := r.newestEvent(blocker.Key, "issue.closed", func(event scratchEvent) bool { return event.Seq == finished.LastSeq })
	if closeEvent.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || closeEvent.status() != "done" {
		t.Fatalf("the person did not close the blocker %s: %+v", blocker.Key, closeEvent)
	}
	for _, root := range []approvedRoot{bootBlocked, liveBlocked} {
		key := root.issue.Key
		subject := dispatchSubject(r.cfg.Project+"."+key, report.TaskDependencyChangedEvent)
		_, raw := historyAdmissionNotification(t, stream, subject, closeEvent, beforeClose.State.LastSeq)
		var wake report.TaskDependencyWake
		if err := json.Unmarshal([]byte(raw), &wake); err != nil || wake != report.NewTaskDependencyWake(closeEvent.ID, key, r.cfg.Project) {
			t.Fatalf("the close of %s did not publish the dependency wake for %s: %s, %v", blocker.Key, key, raw, err)
		}
		view, err := client.WorkflowSnapshot(t.Context(), key)
		if err != nil || !view.Admission.Eligible || len(view.Admission.BlockedBy) != 0 {
			t.Fatalf("Dispatch did not make %s eligible after %s closed: %+v, %v", key, blocker.Key, view, err)
		}
		select {
		case start := <-starts[key]:
			if start.Kept == nil || len(start.Kept.Decisions) != 1 {
				t.Fatalf("the first architect of %s got %+v, want one standing approval", key, start.Kept)
			}
			got := start.Kept.Decisions[0]
			if got.Issue != key || got.Ref != dispatch.DocumentRef(key, true, "") || got.Decision != record.DecisionDesignApproved ||
				got.Actor != "user:smoke" || !got.At.Equal(root.review.CreatedAt) || got.Artifact != root.issue.PrimaryArtifactID ||
				got.Version != root.review.Version || got.Seq != root.approval.Seq {
				t.Fatalf("the first architect of %s got approval %+v, want %s version %d at %s by user:smoke, sequence %d",
					key, got, root.issue.PrimaryArtifactID, root.review.Version, root.review.CreatedAt, root.approval.Seq)
			}
		case <-testwait.Context(t).Done():
			t.Fatalf("the first architect of %s did not start after its blocker %s closed:\n%s", key, blocker.Key, r.logs.String())
		}
	}
	checkClosed()
}

func historyRootPrepared(ctx context.Context, r *personHandoverRig, key string, approval int64) error {
	return historyRootPreparedInGeneration(ctx, r, key, approval, 1)
}

func historyRootPreparedInGeneration(ctx context.Context, r *personHandoverRig, key string, approval, wantGeneration int64) error {
	var keptSeq, generation int64
	if err := r.pool.QueryRow(ctx, `select kept.seq, issue.generation
		from parked_decisions kept join issues issue on issue.key = kept.issue
		where kept.issue = $1 and kept.ref = $2`,
		key, dispatch.DocumentRef(key, true, "")).Scan(&keptSeq, &generation); err != nil {
		return err
	}
	if keptSeq != approval || generation != wantGeneration {
		return fmt.Errorf("%s kept approval %d in generation %d, want approval %d in generation %d", key, keptSeq, generation, approval, wantGeneration)
	}
	return nil
}

func historyAdmissionNotification(t *testing.T, stream jetstream.Stream, subject string, event scratchEvent, after uint64) (uint64, string) {
	t.Helper()
	ctx := testwait.Context(t)
	next := after + 1
	var sequence uint64
	var payload string
	testwait.Eventually(t, fmt.Sprintf("Dispatch event %s to publish to %s", event.factID(), subject), func() bool {
		for {
			message, err := stream.GetMsg(ctx, next, jetstream.WithGetMsgSubject(subject))
			if err != nil {
				return false
			}
			next = message.Sequence + 1
			var envelope struct {
				EventID string `json:"event_id"`
				Payload string `json:"payload"`
			}
			if json.Unmarshal(message.Data, &envelope) == nil && envelope.EventID == event.factID() {
				sequence, payload = message.Sequence, envelope.Payload
				return true
			}
		}
	})
	return sequence, payload
}

func patchHistoryAdmissionIssue(ctx context.Context, base, key, body string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, base+"/api/v1/issues/"+key, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	signedInAsThePerson(req)
	response, err := scratchDispatchClient.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		reply, _ := io.ReadAll(response.Body)
		return fmt.Errorf("update %s before admission: %s %s", key, response.Status, reply)
	}
	return nil
}

func TestAHistoryStoppedRootKeepsItsApprovalWhenThePersonReopensIt(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 1)
	blocker := r.create(asSession, "Receive the depot access list", nil)
	root := newHistoryReadmissionRoot(r, blocker.Key, "Schedule the depot inspection", "Inspect only the depots on the approved access list.")
	observer := observeHistoryReadmission(r, root.issue.Key)
	observer.awaitParked(root)

	key := root.issue.Key
	closed := historyPersonStatusEvent(r, r.setStatus(key, "done"), "issue.closed")
	if closed.Seq <= root.approved.Seq {
		t.Fatalf("premise: the person's close must follow the approval %d, got %+v", root.approved.Seq, closed)
	}
	observer.handled(key, closed)
	observer.statusFrom(key, closed, false)
	requireNoHistoryRootAdmission(t, r, key, "done")

	todo := historyPersonStatusEvent(r, r.setStatus(key, "todo"), "issue.updated")
	if todo.Seq <= closed.Seq {
		t.Fatalf("premise: the person's Todo must reopen the close %d, got %+v", closed.Seq, todo)
	}
	change, fact, err := intake.ReadTaskIssueLifecycle(t.Context(), observer.client.IssueEvent, intake.IssueHint{
		Issue: key, Revision: todo.Seq, Event: todo.ID, Kind: todo.Type, Lifecycle: true,
	})
	if err != nil || !change.Resumed || !change.Reopened || change.OwnTodo || fact.DispatchUser() != "smoke" {
		t.Fatalf("premise: Dispatch event %s is the person's native reopen, got %+v, %+v, %v", todo.factID(), change, fact, err)
	}
	observer.handled(key, todo)
	observer.statusFrom(key, todo, true)
	observer.blockedGeneration(key, blocker.Key, todo)
	observer.currentReview(root.issue, root.review, root.approved)

	blockerClose, after := observer.closeBlocker(blocker.Key)
	observer.released(key, blockerClose, after)
	start := observer.firstStart(t, key)
	requireHistoryStartApproval(t, key, start, root.issue, root.review, root.approved)
}

func TestFirstArchitectOfABlockedTodoGetsOnlyTheStandingReview(t *testing.T) {
	t.Parallel()
	r := newPersonHandoverRig(t, 3)
	blocker := r.create(asSession, "Receive the laboratory inventory", nil)
	cases := []struct {
		name        string
		title       string
		spec        string
		reviewState string
		root        historyReadmissionRoot
		review      scratchReview
		event       scratchEvent
	}{
		{
			name: "approval still stands", title: "Label the reagent shelves",
			spec: "Use the inventory category on each shelf label.",
		},
		{
			name: "changes requested after Todo", title: "Move the spare microscopes",
			spec: "Move idle instruments to the shared equipment room.", reviewState: "changes_requested",
		},
		{
			name: "new approval after Todo", title: "Replace the incubator probes",
			spec: "Replace only probes outside the calibration tolerance.", reviewState: "approved",
		},
	}
	var keys []string
	for i := range cases {
		tc := &cases[i]
		tc.root = newHistoryReadmissionRoot(r, blocker.Key, tc.title, tc.spec)
		keys = append(keys, tc.root.issue.Key)
	}
	observer := observeHistoryReadmission(r, keys...)
	for i := range cases {
		tc := &cases[i]
		root := tc.root
		key, artifact := root.issue.Key, root.issue.PrimaryArtifactID
		observer.awaitParked(root)
		todo := historyPersonStatusEvent(r, r.setStatus(key, "todo"), "issue.updated")
		if todo.Seq <= root.approved.Seq {
			t.Fatalf("premise: the person moved %s to Todo after approval %d, got %+v", key, root.approved.Seq, todo)
		}
		observer.handled(key, todo)
		observer.statusFrom(key, todo, true)
		observer.blockedGeneration(key, blocker.Key, todo)
		if err := historyRootPrepared(t.Context(), r, key, root.approved.Seq); err != nil {
			t.Fatalf("premise: %s has its original approval in the blocked generation: %v", key, err)
		}
		observer.noGate(root.issue)

		switch tc.reviewState {
		case "changes_requested":
			tc.review = r.requestChanges(artifact, "Name who will check that the instruments are idle.")
			if tc.review.Version != root.review.Version {
				t.Fatalf("premise: the changes request reviews the approved version %d, got %+v", root.review.Version, tc.review)
			}
		case "approved":
			version := r.editDocument(artifact, insertAtEnd("Log each replacement in the maintenance register."))
			tc.review = r.approve(artifact)
			if version <= root.review.Version || tc.review.Version != version {
				t.Fatalf("premise: the person approved the revised version %d after %d, got %+v", version, root.review.Version, tc.review)
			}
		default:
			tc.review, tc.event = root.review, root.approved
		}
		if tc.reviewState != "" {
			tc.event = historyPersonReviewEvent(r, root.issue, tc.review, todo.Seq)
			observer.handled(key, tc.event)
			testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "apply the newer review while the root is blocked", func() bool {
				return r.processed("dispatch", tc.event.factID())
			})
		}
		observer.currentReview(root.issue, tc.review, tc.event)
		observer.blockedGeneration(key, blocker.Key, todo)
		observer.noGate(root.issue)
	}

	blockerClose, after := observer.closeBlocker(blocker.Key)
	for _, tc := range cases {
		observer.released(tc.root.issue.Key, blockerClose, after)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key := tc.root.issue.Key
			start := observer.firstStart(t, key)
			if tc.review.State == "changes_requested" {
				ref := dispatch.DocumentRef(key, true, "")
				if start.Kept != nil && (start.Kept.Approved > 0 ||
					slices.ContainsFunc(start.Kept.Decisions, func(mark record.DecisionMark) bool {
						return mark.Ref == ref && mark.Decision == record.DecisionDesignApproved
					})) {
					t.Fatalf("the first architect of %s received a spec approval superseded by applied changes request %s at %d: %+v",
						key, tc.event.factID(), tc.event.Seq, start.Kept)
				}
				return
			}
			requireHistoryStartApproval(t, key, start, tc.root.issue, tc.review, tc.event)
		})
	}
}

func TestFirstArchitectOfAReadmittedBlockedTodoGetsThePersonsNewReview(t *testing.T) {
	t.Parallel()
	t.Run("delivered review", func(t *testing.T) {
		firstArchitectOfAReadmittedBlockedTodo(t, false)
	})
	t.Run("review committed before release but missing from the local record", func(t *testing.T) {
		firstArchitectOfAReadmittedBlockedTodo(t, true)
	})
}

func firstArchitectOfAReadmittedBlockedTodo(t *testing.T, missed bool) {
	t.Helper()
	r := newPersonHandoverRig(t, 1)
	blocker := r.create(asSession, "Receive the safety inspection list", nil)
	root := newHistoryReadmissionRoot(r, blocker.Key, "Inspect the safety cabinets", "Inspect every cabinet on the list.")
	key, artifact := root.issue.Key, root.issue.PrimaryArtifactID
	if missed {
		r.tune = func(o *overrides) {
			o.dropConsumedEvent = func(fact intake.Fact) bool {
				review, ok := fact.(intake.DispatchArtifact)
				return ok && review.Key == key && review.Kind == intake.DispatchArtifactChangesRequested
			}
		}
	}
	observer := observeHistoryReadmission(r, key)
	observer.awaitParked(root)

	firstTodo := historyPersonStatusEvent(r, r.setStatus(key, "todo"), "issue.updated")
	if firstTodo.Seq <= root.approved.Seq {
		t.Fatalf("premise: first Todo %d must follow approval %d", firstTodo.Seq, root.approved.Seq)
	}
	observer.handled(key, firstTodo)
	observer.statusFrom(key, firstTodo, true)
	observer.blockedGeneration(key, blocker.Key, firstTodo)
	if err := historyRootPrepared(t.Context(), r, key, root.approved.Seq); err != nil {
		t.Fatalf("premise: blocked generation 1 must hold approval %s: %v", root.approved.factID(), err)
	}
	observer.noGate(root.issue)

	park := historyPersonStatusEvent(r, r.setStatus(key, "backlog"), "issue.updated")
	if park.Seq <= firstTodo.Seq {
		t.Fatalf("premise: Backlog %d must follow first Todo %d", park.Seq, firstTodo.Seq)
	}
	observer.handled(key, park)
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the blocked root to record the person's Backlog in generation 1", func() bool {
		row := readIssue(t, r.pool, key)
		return row != nil && row.Generation == 1 && row.LastDispatchSeq >= park.Seq && row.Status == "backlog"
	})
	requireNoHistoryRootStart(t, r, key)

	secondTodo := historyPersonStatusEvent(r, r.setStatus(key, "todo"), "issue.updated")
	if secondTodo.Seq <= park.Seq {
		t.Fatalf("premise: second Todo %d must follow Backlog %d", secondTodo.Seq, park.Seq)
	}
	observer.handled(key, secondTodo)
	observer.statusFrom(key, secondTodo, true)
	row := observer.blockedAtGeneration(key, blocker.Key, secondTodo, 2)
	if row.TreeRun() != 2 || row.ReadmittedGeneration != 2 || row.ReadmittedSeq != secondTodo.Seq {
		t.Fatalf("premise: generation 2 of %s must come from the person's Todo %s at %d, got %+v", key, secondTodo.factID(), secondTodo.Seq, row)
	}
	if err := historyRootPreparedInGeneration(t.Context(), r, key, root.approved.Seq, 2); err != nil {
		t.Fatalf("premise: readmission must leave approval %s available for replacement: %v", root.approved.factID(), err)
	}
	observer.noGate(root.issue)

	review := r.requestChanges(artifact, "List who will verify each inspection.")
	if review.Version != root.review.Version || review.CarriesVersion != nil {
		t.Fatalf("premise: want a direct changes request on approved version %d of %s, got %+v", root.review.Version, artifact, review)
	}
	changed := historyPersonReviewEvent(r, root.issue, review, secondTodo.Seq)
	observer.handled(key, changed)
	r.applied(changed)
	observer.currentReview(root.issue, review, changed)
	if missed {
		if err := historyRootPreparedInGeneration(t.Context(), r, key, root.approved.Seq, 2); err != nil {
			t.Fatalf("premise: Dispatch holds the newer review %s, but the blocked local root must still hold the old approval: %v", changed.factID(), err)
		}
	}

	ctx := testwait.Context(t)
	for _, event := range []scratchEvent{changed, root.approved} {
		subject := dispatchSubject(key, event.Type)
		seq, _ := historyAdmissionNotification(t, observer.stream, subject, event, 0)
		message, err := observer.stream.GetMsg(ctx, seq)
		if err != nil {
			t.Fatalf("read the original %s for replay: %v", event.factID(), err)
		}
		ack, err := observer.js.Publish(ctx, subject, message.Data)
		if err != nil {
			t.Fatalf("replay %s: %v", event.factID(), err)
		}
		if ack.Duplicate || ack.Sequence <= seq {
			t.Fatalf("replay of %s was not a fresh stream delivery after %d: %+v", event.factID(), seq, ack)
		}
		dispatchHandled(t, observer.js, r.cfg.Project, ack.Sequence)
	}
	observer.currentReview(root.issue, review, changed)
	observer.blockedAtGeneration(key, blocker.Key, secondTodo, 2)
	observer.noGate(root.issue)

	closed, after := observer.closeBlocker(blocker.Key)
	observer.released(key, closed, after)
	start := observer.firstStartOfGeneration(t, key, 2)
	if start.Kept == nil || start.Kept.Approved != 0 || len(start.Kept.Decisions) != 1 {
		t.Fatalf("the first architect of %s received %+v, want only the changes request %s at %d with approval %s absent",
			key, start.Kept, changed.factID(), changed.Seq, root.approved.factID())
	}
	got := start.Kept.Decisions[0]
	ref := dispatch.DocumentRef(key, true, "")
	if got.Issue != key || got.Ref != ref || got.Decision != record.DecisionDesignChangesRequested ||
		got.Actor != "user:smoke" || !got.At.Equal(review.CreatedAt) || got.Artifact != artifact ||
		got.Version != review.Version || got.Seq != changed.Seq {
		t.Fatalf("the first architect of %s received %+v, want changes request %s for %s version %d at %s by user:smoke, sequence %d, with approval %s at %d absent",
			key, got, changed.factID(), artifact, review.Version, review.CreatedAt, changed.Seq, root.approved.factID(), root.approved.Seq)
	}
	if named := fmt.Sprintf("%s (%s by user:smoke)", ref, record.DecisionDesignChangesRequested); !strings.Contains(start.Task, named) {
		t.Fatalf("the first architect of %s did not receive the changes request %s in its task: %q", key, named, start.Task)
	}
}

func TestFirstArchitectOfAReadmittedBlockedTodoGetsACommittedApproval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		beforeTodo bool
	}{
		{name: "first approval committed after Todo but missing from the local record"},
		{name: "new approval committed during the label stop but missing from the local record", beforeTodo: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPersonHandoverRig(t, 1)
			blocker := r.create(asSession, "Receive the laboratory inspection list", nil)
			root := newHistoryParkedRoot(r, blocker.Key, "Inspect the laboratory cabinets", "Inspect every cabinet on the list.")
			key, artifact := root.issue.Key, root.issue.PrimaryArtifactID
			var previous scratchEvent
			var previousVersion int
			if tc.beforeTodo {
				review := r.approve(artifact)
				previous = historyPersonReviewEvent(r, root.issue, review, root.park.Seq)
				previousVersion = review.Version
			}
			r.tune = func(o *overrides) {
				o.dropConsumedEvent = func(fact intake.Fact) bool {
					review, ok := fact.(intake.DispatchArtifact)
					return ok && review.Key == key && review.ArtifactID == artifact &&
						review.Kind == intake.DispatchArtifactApproved && review.Version > previousVersion
				}
			}
			observer := observeHistoryReadmission(r, key)
			observer.handled(key, root.park)
			if tc.beforeTodo {
				observer.handled(key, previous)
			}
			requireNoHistoryRootAdmission(t, r, key, "backlog")

			firstTodo := historyPersonStatusEvent(r, r.setStatus(key, "todo"), "issue.updated")
			observer.handled(key, firstTodo)
			observer.blockedGeneration(key, blocker.Key, firstTodo)
			if tc.beforeTodo {
				if err := historyRootPrepared(t.Context(), r, key, previous.Seq); err != nil {
					t.Fatalf("premise: generation 1 must retain the prior approval %s: %v", previous.factID(), err)
				}
			}
			observer.noGate(root.issue)

			stop := historyPersonStatusEvent(r, r.addLabel(key, asPerson, "inspection"), "issue.updated")
			observer.handled(key, stop)
			requireHeldRootBeforeSecondStart(t, r, key, stop.Seq)
			requireNoHistoryRootStart(t, r, key)

			var review scratchReview
			var approved scratchEvent
			if tc.beforeTodo {
				version := r.editDocument(artifact, insertAtEnd("Record each cabinet number in the inspection log."))
				review = r.approve(artifact)
				approved = historyPersonReviewEvent(r, root.issue, review, stop.Seq)
				if version <= previousVersion || review.Version != version {
					t.Fatalf("premise: the new review must approve the revised version %d after %d, got %+v", version, previousVersion, review)
				}
				observer.handled(key, approved)
				r.applied(approved)
				requireHeldRootBeforeSecondStart(t, r, key, stop.Seq)
				requireNoHistoryRootStart(t, r, key)
			}

			restored := historyPersonStatusEvent(r, r.addLabel(key, asPerson, dispatch.LegionLabel), "issue.updated")
			observer.handled(key, restored)
			requireHeldRootBeforeSecondStart(t, r, key, stop.Seq)
			todo := historyPersonStatusEvent(r, r.setStatus(key, "todo"), "issue.updated")
			var payload struct {
				TodoAfterStop int64 `json:"todo_after_stop"`
			}
			if err := json.Unmarshal(todo.Payload, &payload); err != nil || payload.TodoAfterStop != stop.Seq {
				t.Fatalf("premise: person Todo %s must name the label stop at %d, got %+v (%v)", todo.factID(), stop.Seq, payload, err)
			}
			observer.handled(key, todo)
			observer.statusFrom(key, todo, true)
			row := observer.blockedAtGeneration(key, blocker.Key, todo, 2)
			if row.TreeRun() != 2 || row.ReadmittedGeneration != 2 || row.ReadmittedSeq != todo.Seq {
				t.Fatalf("premise: generation 2 of %s must come from person Todo %s at %d, got %+v", key, todo.factID(), todo.Seq, row)
			}
			if tc.beforeTodo {
				if approved.Seq >= todo.Seq {
					t.Fatalf("premise: approval at %d must precede Todo at %d", approved.Seq, todo.Seq)
				}
				if err := historyRootPreparedInGeneration(t.Context(), r, key, previous.Seq, 2); err != nil {
					t.Fatalf("premise: the blocked root must still hold the older approval %s: %v", previous.factID(), err)
				}
			} else {
				review = r.approve(artifact)
				approved = historyPersonReviewEvent(r, root.issue, review, todo.Seq)
				observer.handled(key, approved)
				r.applied(approved)
				var kept bool
				err := r.pool.QueryRow(t.Context(), `select exists (select from parked_decisions where issue = $1 and ref = $2)`,
					key, dispatch.DocumentRef(key, true, "")).Scan(&kept)
				if err != nil || kept {
					t.Fatalf("premise: %s must have no retained primary review, found=%t (%v)", key, kept, err)
				}
			}
			if review.CarriesVersion != nil {
				t.Fatalf("premise: %s must be a direct approval, got %+v", approved.factID(), review)
			}
			observer.currentReview(root.issue, review, approved)
			observer.blockedAtGeneration(key, blocker.Key, todo, 2)
			observer.noGate(root.issue)

			closed, after := observer.closeBlocker(blocker.Key)
			observer.released(key, closed, after)
			start := observer.firstStartOfGeneration(t, key, 2)
			requireHistoryStartApproval(t, key, start, root.issue, review, approved)
			if ref := dispatch.DocumentRef(key, true, ""); !strings.Contains(start.Task, ref) {
				t.Fatalf("the first architect of %s did not receive the reviewed specification %s in its task: %q", key, ref, start.Task)
			}
		})
	}
}

type historyReadmissionRoot struct {
	issue    scratchIssue
	park     scratchEvent
	review   scratchReview
	approved scratchEvent
}

func newHistoryReadmissionRoot(r *personHandoverRig, blocker, title, spec string) historyReadmissionRoot {
	r.t.Helper()
	root := newHistoryParkedRoot(r, blocker, title, spec)
	root.review = r.approve(root.issue.PrimaryArtifactID)
	root.approved = historyPersonReviewEvent(r, root.issue, root.review, root.park.Seq)
	return root
}

func newHistoryParkedRoot(r *personHandoverRig, blocker, title, spec string) historyReadmissionRoot {
	r.t.Helper()
	issue := r.create(asSession, title, map[string]any{"labels": []string{dispatch.LegionLabel}, "spec": "# Spec\n\n" + spec + "\n"})
	r.patch(issue.Key, asPerson, map[string]any{"blocked_by": []string{blocker}})
	firstTodo := historyPersonStatusEvent(r, r.setStatus(issue.Key, "todo"), "issue.updated")
	park := historyPersonStatusEvent(r, r.setStatus(issue.Key, "backlog"), "issue.updated")
	if park.Seq <= firstTodo.Seq {
		r.t.Fatalf("premise: %s was parked after its first Todo %d, got %+v", issue.Key, firstTodo.Seq, park)
	}
	return historyReadmissionRoot{issue: issue, park: park}
}

func historyPersonStatusEvent(r *personHandoverRig, changed scratchIssue, kind string) scratchEvent {
	r.t.Helper()
	event := r.newestEvent(changed.Key, kind, func(event scratchEvent) bool { return event.Seq == changed.LastSeq })
	if event.ID <= 0 || event.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || event.status() != changed.Status {
		r.t.Fatalf("premise: %s at %s/%d is the person's stored move, got %+v", changed.Key, changed.Status, changed.LastSeq, event)
	}
	return event
}

func historyPersonReviewEvent(r *personHandoverRig, issue scratchIssue, review scratchReview, after int64) scratchEvent {
	r.t.Helper()
	event := r.newestEvent(issue.Key, "artifact."+review.State, func(event scratchEvent) bool {
		return event.Seq > after && event.version() == review.Version && event.Actor == review.Actor
	})
	if event.ID <= 0 || review.CreatedAt.IsZero() || event.Actor != (scratchActor{Kind: "user", ID: "smoke"}) {
		r.t.Fatalf("premise: the person reviewed %s version %d after %d, got %+v and %+v",
			issue.PrimaryArtifactID, review.Version, after, review, event)
	}
	return event
}

type historyReadmissionObserver struct {
	r      *personHandoverRig
	client *dispatch.HTTPClient
	js     jetstream.JetStream
	stream jetstream.Stream
	starts map[string]chan record.SuperviseRequest
}

func observeHistoryReadmission(r *personHandoverRig, keys ...string) historyReadmissionObserver {
	return observeHistoryReadmissionOfGeneration(r, 0, keys...)
}

func observeHistoryReadmissionOfGeneration(r *personHandoverRig, generation uint64, keys ...string) historyReadmissionObserver {
	t := r.t
	t.Helper()
	recordOutboxWrites(t, r.pool)
	starts := make(map[string]chan record.SuperviseRequest, len(keys))
	first := make(map[string]*sync.Once, len(keys))
	for _, key := range keys {
		starts[key] = make(chan record.SuperviseRequest, 1)
		first[key] = new(sync.Once)
	}
	tune := r.tune
	r.tune = func(o *overrides) {
		if tune != nil {
			tune(o)
		}
		o.beforeStartTask = func(_ context.Context, row record.OutboxRow, start record.SuperviseRequest) {
			if once := first[row.Issue]; once != nil && start.Role == claim.RoleArchitect && (generation == 0 || start.Generation == generation) {
				once.Do(func() { starts[row.Issue] <- start })
			}
		}
	}
	r.boot()
	var boot int64
	if err := r.pool.QueryRow(t.Context(), `select max(id) from daemon_boot where project = $1`, r.cfg.Project).Scan(&boot); err != nil {
		t.Fatalf("read the native boot: %v", err)
	}
	testwait.Eventually(t, "the native boot's first issue roster pass to finish", func() bool {
		return r.processed("daemon", bootPassEvent(r.cfg.Project, boot))
	})
	js, err := jetstream.New(testnats.Connect(t, r.cfg.NatsURLs[0]))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream, err := js.Stream(testwait.Context(t), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	return historyReadmissionObserver{r: r, client: typedPlanDispatchClient(t, r.cfg), js: js, stream: stream, starts: starts}
}

func (o historyReadmissionObserver) awaitParked(root historyReadmissionRoot) {
	r := o.r
	r.t.Helper()
	o.handled(root.issue.Key, root.park)
	o.handled(root.issue.Key, root.approved)
	o.currentReview(root.issue, root.review, root.approved)
	requireNoHistoryRootAdmission(r.t, r, root.issue.Key, "backlog")
}

func (o historyReadmissionObserver) handled(key string, event scratchEvent) {
	t, project := o.r.t, o.r.cfg.Project
	t.Helper()
	unscoped, _ := historyAdmissionNotification(t, o.stream, dispatchSubject(key, event.Type), event, 0)
	scoped, _ := historyAdmissionNotification(t, o.stream, dispatchSubject(project+"."+key, event.Type), event, 0)
	dispatchHandled(t, o.js, project, max(unscoped, scoped))
}

func (o historyReadmissionObserver) statusFrom(key string, event scratchEvent, open bool) {
	t := o.r.t
	t.Helper()
	view, err := o.client.WorkflowSnapshot(t.Context(), key)
	if err != nil || view.Open != open || view.Status != event.status() || !view.Labeled || view.Parent != nil || view.People == nil {
		t.Fatalf("premise: %s is a labeled root at status %s, open=%t, got %+v, %v", key, event.status(), open, view, err)
	}
	status := view.People.Status
	source := status.Changed
	if status.Value != event.status() || status.IssueRevision != view.Revision || source == nil ||
		source.EventID != event.ID || source.Sequence != event.Seq || source.Actor.Name() != "user:smoke" {
		t.Fatalf("premise: %s's workflow status must come from %s at %d by user:smoke, got %+v", key, event.factID(), event.Seq, status)
	}
}

func (o historyReadmissionObserver) blockedGeneration(key, blocker string, todo scratchEvent) {
	o.blockedAtGeneration(key, blocker, todo, 1)
}

func (o historyReadmissionObserver) blockedAtGeneration(key, blocker string, todo scratchEvent, generation uint64) *record.Issue {
	r, t := o.r, o.r.t
	t.Helper()
	view, err := o.client.WorkflowSnapshot(t.Context(), key)
	if err != nil || !view.Open || !view.Labeled || view.Status != "todo" || view.Parent != nil ||
		view.Admission.Eligible || !slices.Equal(view.Admission.BlockedBy, []string{blocker}) {
		t.Fatalf("premise: %s is a labeled root at Todo blocked by %s, got %+v, %v", key, blocker, view, err)
	}
	var row *record.Issue
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, fmt.Sprintf("%s to record the person's Todo at %d", key, todo.Seq), func() bool {
		row = readIssue(t, r.pool, key)
		return row != nil && row.LastDispatchSeq >= todo.Seq && row.Generation >= generation
	})
	if row.Generation != generation || row.Tree != key || row.Status != "todo" || row.StoppedBy != "" {
		t.Fatalf("premise: %s has generation %d at the person's Todo and no local stop, got %+v", key, generation, row)
	}
	requireNoHistoryRootStart(t, r, key)
	return row
}

func (o historyReadmissionObserver) currentReview(issue scratchIssue, review scratchReview, event scratchEvent) {
	t := o.r.t
	t.Helper()
	current, err := o.client.Approval(t.Context(), issue.PrimaryArtifactID)
	if err != nil || current.State != review.State || current.Seq != event.Seq ||
		current.By.Name() != "user:smoke" || current.Version == nil || *current.Version != review.Version ||
		!current.At.Equal(review.CreatedAt) || (review.State == "approved" && !current.Stands()) {
		t.Fatalf("premise: Dispatch holds %s at %s/%d as the current %s for %s version %d by user:smoke, got %+v, %v",
			event.factID(), review.CreatedAt, event.Seq, review.State, issue.PrimaryArtifactID, review.Version, current, err)
	}
}

func (o historyReadmissionObserver) noGate(issue scratchIssue) {
	t := o.r.t
	t.Helper()
	var gate bool
	err := o.r.pool.QueryRow(t.Context(), `select exists (select from design_gates where issue = $1 or artifact_id = $2)`,
		issue.Key, issue.PrimaryArtifactID).Scan(&gate)
	if err != nil || gate {
		t.Fatalf("premise: no local design gate for %s or its document %s, found=%t, err=%v", issue.Key, issue.PrimaryArtifactID, gate, err)
	}
}

func (o historyReadmissionObserver) closeBlocker(blocker string) (scratchEvent, uint64) {
	t := o.r.t
	t.Helper()
	info, err := o.stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream position before closing %s: %v", blocker, err)
	}
	closed := historyPersonStatusEvent(o.r, o.r.setStatus(blocker, "done"), "issue.closed")
	return closed, info.State.LastSeq
}

func (o historyReadmissionObserver) released(key string, closed scratchEvent, after uint64) {
	t, project := o.r.t, o.r.cfg.Project
	t.Helper()
	subject := dispatchSubject(project+"."+key, report.TaskDependencyChangedEvent)
	_, raw := historyAdmissionNotification(t, o.stream, subject, closed, after)
	var wake report.TaskDependencyWake
	if err := json.Unmarshal([]byte(raw), &wake); err != nil || wake != report.NewTaskDependencyWake(closed.ID, key, project) {
		t.Fatalf("premise: closing the blocker at %s produced the dependency wake for %s, got %s, %v", closed.factID(), key, raw, err)
	}
	view, err := o.client.WorkflowSnapshot(t.Context(), key)
	if err != nil || !view.Open || !view.Admission.Eligible || len(view.Admission.BlockedBy) != 0 {
		t.Fatalf("premise: %s became eligible after %s, got %+v, %v", key, closed.factID(), view, err)
	}
}

func (o historyReadmissionObserver) firstStart(t *testing.T, key string) record.SuperviseRequest {
	t.Helper()
	return o.firstStartOfGeneration(t, key, 1)
}

func (o historyReadmissionObserver) firstStartOfGeneration(t *testing.T, key string, generation uint64) record.SuperviseRequest {
	t.Helper()
	var start record.SuperviseRequest
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the architect's first task", func() bool {
		select {
		case start = <-o.starts[key]:
			return true
		default:
			return false
		}
	})
	if start.Generation != generation {
		t.Fatalf("the first architect of %s started in generation %d, want %d: %+v", key, start.Generation, generation, start)
	}
	return start
}

func requireHistoryStartApproval(t *testing.T, key string, start record.SuperviseRequest, issue scratchIssue, review scratchReview, event scratchEvent) {
	t.Helper()
	if start.Kept == nil || len(start.Kept.Decisions) != 1 {
		t.Fatalf("the first architect of %s got %+v, want the standing approval %s at %d", key, start.Kept, event.factID(), event.Seq)
	}
	got := start.Kept.Decisions[0]
	if got.Issue != key || got.Ref != dispatch.DocumentRef(key, true, "") || got.Decision != record.DecisionDesignApproved ||
		got.Actor != "user:smoke" || !got.At.Equal(review.CreatedAt) || got.Artifact != issue.PrimaryArtifactID ||
		got.Version != review.Version || got.Seq != event.Seq {
		t.Fatalf("the first architect of %s got approval %+v, want %s version %d at %s by user:smoke, event %s sequence %d",
			key, got, issue.PrimaryArtifactID, review.Version, review.CreatedAt, event.factID(), event.Seq)
	}
}
