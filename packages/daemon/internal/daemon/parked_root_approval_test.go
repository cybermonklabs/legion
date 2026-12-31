package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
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
				if status := r.mirrored(root.Key, parked.LastSeq); status != parked.Status {
					t.Fatalf("the daemon mirrored %s before the person's Todo, want %s", status, parked.Status)
				}
				r.notQueued(root.Key, parked.Status, 0)
				if err := r.pool.QueryRow(t.Context(), `select exists (select from issues where key = $1)`, root.Key).Scan(&recorded); err != nil || recorded {
					t.Fatalf("the history-stopped root has a local row before the person's Todo: recorded=%t err=%v", recorded, err)
				}
				select {
				case start := <-starts:
					t.Fatalf("the approval started an architect before the person's Todo: %+v", start)
				default:
				}
				todo = r.setStatus(root.Key, "todo")
			}
			resume := r.newestEvent(root.Key, "issue.updated", func(event scratchEvent) bool { return event.Seq == todo.LastSeq })
			if resume.Seq <= parked.LastSeq || resume.Actor != (scratchActor{Kind: "user", ID: "smoke"}) || resume.status() != "todo" {
				t.Fatalf("expected the person's direct Todo after the last stop: %+v", resume)
			}
			if tc.approvalAfterTodo && approved.Seq <= resume.Seq {
				t.Fatalf("premise: approval %d should follow the person's Todo %d", approved.Seq, resume.Seq)
			}
			if !tc.approvalAfterTodo {
				r.applied(resume)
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
}
