package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func approvalsOwed(t *testing.T, pool *store.Pool, root string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select step || ' ' || approved_version || '/' || latest_version
		|| case when held_by_delivery is null then '' else ' held' end from readmitted_approvals where issue = $1 order by step`, root)
	if err != nil {
		t.Fatalf("read the approvals owed: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the approvals owed: %v", err)
	}
	return owed
}

func (r *owingStart) wantOwed(when string, want ...string) {
	r.t.Helper()
	if owed := approvalsOwed(r.t, r.pool, r.key); !slices.Equal(owed, want) {
		r.t.Fatalf("the approvals owed %s are %q, want %q", when, owed, want)
	}
}

func (r *owingStart) hears(ev supervise.Event) {
	r.t.Helper()
	if err := r.machine().Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("handle %T for the architect: %v", ev, err)
	}
	r.waitMachine()
}

func (r *owingStart) turnOfTheStartBegins() string {
	r.t.Helper()
	r.admitPass()
	r.finishes(r.runs(r.startRow()))
	r.bringUp()
	task := r.machine().Claim().Pending
	if task == nil {
		r.t.Fatal("the ready architect holds no task, want its start's")
	}
	r.wantOwed("while the start is held", "criteria 7/8 held", "spec 7/8")
	r.hears(supervise.StreamTurnStart{Claim: r.token, DeliveryID: task.ID})
	r.wantOwed("once the start's turn began", "spec 7/8")
	return task.ID
}

func (r *owingStart) turnOfTheStartEndsInAProviderError(start string) {
	r.t.Helper()
	r.hears(supervise.StreamTurnEnd{Claim: r.token})
	r.hears(supervise.StreamPromptResult{Claim: r.token, DeliveryID: start, AgentInvoked: true, Error: "overloaded_error", HTTPStatus: 529})
	owed := r.machine().Claim().Pending
	if owed == nil || owed.ID != start || !owed.ConfirmedAt.IsZero() || owed.ProviderErrorRetries != 1 {
		r.t.Fatalf("the architect holds %+v after the provider error, want its start's task taken back", owed)
	}
}

func (r *owingStart) sendsTheCatchUps() {
	r.t.Helper()
	for range 4 {
		rows := catchUpRows(r.t, r.pool, r.key)
		if len(rows) == 0 {
			return
		}
		r.finishes(r.runs(rows[0]))
	}
	r.t.Fatalf("the catch-ups of %s do not end, after %q", r.key, r.sentCatchUps())
}

func (r *owingStart) sentCatchUps() []string {
	var sent []string
	for _, payload := range r.runner.notices.(*outboxPublisher).payloads() {
		if notice, ok := payload.(record.Notice); ok && notice.CatchUp != nil {
			sent = append(sent, notice.CatchUp.Decided)
		}
	}
	return sent
}

func (r *owingStart) aLaterAdmissionDecides() {
	r.t.Helper()
	r.write("decide on the criteria in the next run", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set generation = generation + 1, tree_generation = tree_generation + 1 where key = $1`, r.key); err != nil {
			return err
		}
		root, err := r.records.Issue(ctx, tx, r.key)
		if err != nil {
			return err
		}
		return record.MarkApprovalDecided(ctx, tx, r.records, *root, record.DesignStepCriteria)
	})
}

func (r *owingStart) isParkedAndHandedOverAgain(owed ...string) {
	r.t.Helper()
	before := r.issue().Generation
	r.park()
	r.runSuspend()
	r.apply("todo-again", intake.DispatchIssue{Key: r.key, ResolvedRepo: "acme/widgets", Seq: r.nextSeq(), Type: "issue.updated",
		Status: "todo", StatusChanged: true, Title: "root", Rank: "A", HandedOver: true})
	if root := r.issue(); root.Generation != before+1 || root.Status != "in_progress" {
		r.t.Fatalf("the root handed over again = %+v, want its run %d admitted", root, before+1)
	}
	r.wantOwed("once the next run was admitted", owed...)
}

func (r *owingStart) sendsTheOpenings() (told []int) {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, kind, issue, payload, created_at from outbox
		where issue = $1 and kind = 'notice' and payload->>'kind' = 'design-approved' order by id`, r.key)
	if err != nil {
		r.t.Fatalf("read the openings that wait to be told: %v", err)
	}
	openings, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (opening record.OutboxRow, err error) {
		return opening, row.Scan(&opening.ID, &opening.Kind, &opening.Issue, &opening.Payload, &opening.CreatedAt)
	})
	if err != nil {
		r.t.Fatalf("read the openings that wait to be told: %v", err)
	}
	for _, opening := range openings {
		r.finishes(r.runs(opening))
	}
	for _, payload := range r.runner.notices.(*outboxPublisher).payloads() {
		if notice, ok := payload.(record.Notice); ok && notice.Kind == "design-approved" {
			told = append(told, notice.Version)
		}
	}
	return told
}

func (r *owingStart) isAdmittedAgain() {
	r.t.Helper()
	r.write("admit the root to its next run", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set generation = generation + 1, tree_generation = tree_generation + 1 where key = $1`, r.key); err != nil {
			return err
		}
		root, err := r.records.Issue(ctx, tx, r.key)
		if err != nil {
			return err
		}
		return admit.KeepStaleApproval(ctx, tx, r.records, config.DesignGateRootIssues.Steps(), *root)
	})
	r.wantOwed("once the next run was admitted", "criteria 7/8", "spec 7/8")
}

func aStartOfAnEarlierRunTellsWhatItHolds(t *testing.T) {
	for _, tc := range []struct {
		name        string
		during      func(r *owingStart)
		taken, done []string
		tells       bool
	}{
		{"the next run is owed the same approval", (*owingStart).isAdmittedAgain, []string{"criteria 7/8 held", "spec 7/8"}, []string{"spec 7/8"}, true},
		{"a catch-up of the next run told the same approval", func(r *owingStart) {
			r.isAdmittedAgain()
			r.write("catch up on what the next run is owed", func(ctx context.Context, tx pgx.Tx) error {
				return r.engine.CatchUpOnWhatTheTreeIsOwed(ctx, tx, r.key)
			})
			r.sendsTheCatchUps()
			if heard := r.sentCatchUps(); strings.Count(strings.Join(heard, "\n"), toldCriteria) != 1 {
				r.t.Fatalf("the catch-ups of the next run say %q, want %q told once", heard, toldCriteria)
			}
		}, nil, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			start := r.turnOfTheStartBegins()
			tc.during(r)
			r.turnOfTheStartEndsInAProviderError(start)
			r.wantOwed("after the provider error", tc.taken...)
			held := r.machine().Claim()
			task, _, _, err := r.sup.deps.RootTask(r.ctx, held, *held.Pending)
			if err != nil {
				t.Fatalf("read what the start of the earlier run says now: %v", err)
			}
			if tells := strings.Contains(task, toldCriteria); tells != tc.tells {
				t.Errorf("the start of the earlier run tells the criteria's approval: %t, want %t, in %q", tells, tc.tells, task)
			}
			r.takeTheTask()
			r.wantOwed("once the architect did the start of the earlier run", tc.done...)
		})
	}
}

func (r *owingStart) isHeldAsAnEarlierReleaseHolds(owed record.KeptApproval, delivery string) {
	r.t.Helper()
	r.write("hold an approval that the start does not name", func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutGate(ctx, tx, approvedOlder(r.key, owed)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "delete from outbox where issue = $1 and kind = 'notice'", r.key); err != nil {
			return err
		}
		if err := r.records.DropReadmittedApproval(ctx, tx, r.key); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into readmitted_approvals (issue, step, artifact, approved_version, latest_version, held_by_claim, held_by_delivery)
			values ($1, $2, $3, $4, $5, $6, $7)`, r.key, owed.Step, owed.Artifact, owed.Approved, owed.Latest, r.token, delivery)
		return err
	})
}

func aStartThatHoldsAnApprovalItDoesNotNameLosesNone(t *testing.T) {
	replaced := criteriaApproval
	replaced.Artifact = "artifact-replaced"
	for _, tc := range []struct {
		name string
		owed record.KeptApproval
		row  string
		told string
	}{
		{"another step", specApproval, "spec 7/8", toldSpec},
		{"another document of its step", replaced, "criteria 7/8", toldCriteria},
	} {
		for _, sent := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the start sent already: %t", tc.name, sent), func(t *testing.T) {
				t.Parallel()
				r := newOwingStart(t)
				r.admitPass()
				r.finishes(r.runs(r.startRow()))
				start := r.machine().Claim().Pending.ID
				if sent {
					r.bringUp()
				}
				r.isHeldAsAnEarlierReleaseHolds(tc.owed, start)
				if !sent {
					r.bringUp()
					for _, prompt := range r.prompts() {
						if strings.Contains(prompt.Message, toldCriteria) || strings.Contains(prompt.Message, toldSpec) {
							t.Errorf("the start says %q, want it silent on an approval that it does not hold", prompt.Message)
						}
					}
				}
				r.wantOwed("before the start's turn", tc.row+" held")
				r.hears(supervise.StreamTurnStart{Claim: r.token, DeliveryID: start})
				r.wantOwed("once the start's turn began", tc.row)
				r.sendsTheCatchUps()
				if heard := r.sentCatchUps(); strings.Count(strings.Join(heard, "\n"), tc.told) != 1 {
					t.Errorf("the catch-ups say %q, want %q told once", heard, tc.told)
				}
				r.wantOwed("once the catch-up was sent")
			})
		}
	}
}

func aReplacedApprovalThatAStartHeldIsNeverTold(t *testing.T) {
	newer := criteriaApproval
	newer.Approved, newer.Latest = 8, 9
	const toldNewer = "A person approved version 8 of the Verification document"
	for _, tc := range []struct {
		name    string
		approve func(r *owingStart)
		opened  []int
		next    []string
		kept    int
	}{
		{"the newer approval opens the gate", func(r *owingStart) {
			r.apply("criteria-approved", intake.DispatchArtifact{Key: r.key, ArtifactID: criteriaApproval.Artifact, Kind: intake.DispatchArtifactApproved,
				Version: criteriaApproval.Latest, Actor: alice, Mark: record.EventMark{Seq: r.nextSeq()}})
		}, []int{8}, []string{"spec 7/8"}, 0},
		{"the newer approval is below the latest version", func(r *owingStart) {
			r.write("approve a newer version of the criteria", func(ctx context.Context, tx pgx.Tx) error {
				return r.records.PutGate(ctx, tx, approvedOlder(r.key, newer))
			})
		}, nil, []string{"criteria 8/9", "spec 7/8"}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			r.admitPass()
			r.runStarts()
			r.wantOwed("while the start waits", "criteria 7/8 held", "spec 7/8")
			tc.approve(r)
			r.bringUp()
			r.takeTheTask()
			r.wantOwed("once the start was confirmed", "criteria 7/8", "spec 7/8")
			if opened := r.sendsTheOpenings(); !slices.Equal(opened, tc.opened) {
				t.Errorf("the architect is told of the openings %v, want %v", opened, tc.opened)
			}
			r.sendsTheCatchUps()
			r.wantOwed("once the run's catch-ups were sent", "criteria 7/8")
			r.isParkedAndHandedOverAgain(tc.next...)
			r.runStarts()
			r.bringUp()
			r.takeTheTask()
			r.sendsTheCatchUps()
			r.wantOwed("once the start and the catch-ups of the next run ended")
			heard := r.sentCatchUps()
			for _, prompt := range r.prompts() {
				heard = append(heard, prompt.Message)
			}
			if said := strings.Join(heard, "\n"); strings.Contains(said, toldCriteria) || strings.Count(said, toldNewer) != tc.kept {
				t.Errorf("the architect heard %q, want the replaced approval never and %q %d times", heard, toldNewer, tc.kept)
			}
		})
	}
}

func aReplacedStartLosesNoApproval(t *testing.T) {
	for _, tc := range []struct {
		name    string
		replace func(r *owingStart)
	}{
		{"by the root's next start", func(r *owingStart) {
			root := r.issue()
			r.write("start the architect again", func(ctx context.Context, tx pgx.Tx) error { return r.engine.StartArchitect(ctx, tx, root) })
			r.finishes(r.runs(r.startRow()))
		}},
		{"by the task of an owner's step", func(r *owingStart) {
			root := r.issue()
			root.Phase, root.Status = phase.Accepting, "needs_review"
			r.put(root)
			seedAcceptanceRun(r.t, r.pool, r.key, "default", 1, r.token, record.RunOpen, time.Now())
			enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, r.key, record.SuperviseRequest{Op: "start", Tree: r.key, Role: claim.RoleArchitect,
				Generation: root.GenerationOf("start", claim.RoleArchitect), Phase: phase.Accepting, Task: "Accept the widget.",
				OwnerStep: &record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}}, time.Now()))
			r.finishes(r.runs(r.startRow()))
		}},
		{"by the operator's task", func(r *owingStart) {
			r.hears(supervise.RequestDeliver{Claim: r.token, Task: "Read the log of the last run."})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			start := r.turnOfTheStartBegins()
			r.turnOfTheStartEndsInAProviderError(start)
			r.wantOwed("after the provider error", "criteria 7/8 held", "spec 7/8")
			before := len(r.prompts())
			r.sendsTheCatchUps()
			r.wantOwed("once the other step's catch-up was told", "criteria 7/8 held")
			tc.replace(r)
			if task := r.machine().Claim().Pending; task == nil || task.ID == start {
				t.Fatalf("the architect holds %+v, want the newer task in the place of its start's %s", task, start)
			}
			r.takeTheTask()
			r.sendsTheCatchUps()
			heard := r.sentCatchUps()
			for _, prompt := range r.prompts()[before:] {
				heard = append(heard, prompt.Message)
			}
			for _, words := range []string{toldCriteria, toldSpec} {
				if times := strings.Count(strings.Join(heard, "\n"), words); times != 1 {
					t.Errorf("the architect was told %q %d times after its start was replaced, want once, in %q", words, times, heard)
				}
			}
			r.wantOwed("once every message was sent")
		})
	}
}

func aReplacedStartQueuesNothingToTell(t *testing.T) {
	spent := approvedOlder(mainPathRoot, criteriaApproval)
	spent.ApprovedVersion = new(spent.LatestVersion)
	for _, tc := range []struct {
		name     string
		gate     record.DesignGate
		withheld bool
	}{
		{"it is withheld", unclassifiedGate(mainPathRoot, criteriaApproval), true},
		{"a person approved the latest version", spent, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			r.turnOfTheStartEndsInAProviderError(r.turnOfTheStartBegins())
			r.sendsTheCatchUps()
			r.write("change the gate of the criteria", func(ctx context.Context, tx pgx.Tx) error { return r.records.PutGate(ctx, tx, tc.gate) })
			r.hears(supervise.RequestDeliver{Claim: r.token, Task: "Read the log of the last run."})
			if queued := catchUpRows(t, r.pool, r.key); len(queued) != 0 {
				t.Errorf("%d catch-ups are queued once the start was replaced, and the first says %q, want none", len(queued), noticeText(t, queued[0]))
			}
			r.wantOwed("once the start was replaced", "criteria 7/8")
			if !tc.withheld {
				return
			}
			r.takeTheTask()
			r.write("let the gate of the criteria tell its approval", func(ctx context.Context, tx pgx.Tx) error {
				if err := r.records.PutGate(ctx, tx, approvedOlder(r.key, criteriaApproval)); err != nil {
					return err
				}
				return r.engine.CatchUpOnWhatTheTreeIsOwed(ctx, tx, r.key)
			})
			r.sendsTheCatchUps()
			if heard := r.sentCatchUps(); strings.Count(strings.Join(heard, "\n"), toldCriteria) != 1 {
				t.Errorf("the architect heard %q once the approval could be told, want %q told once", heard, toldCriteria)
			}
			r.wantOwed("once the approval was told")
		})
	}
}

func aTakenBackStartRestoresNoOldApproval(t *testing.T) {
	newer := criteriaApproval
	newer.Approved, newer.Latest = 8, 9
	gate := func(change func(gate *record.DesignGate)) func(*owingStart) {
		return func(r *owingStart) {
			criteria := approvedOlder(r.key, criteriaApproval)
			change(&criteria)
			r.write("change the gate of the criteria", func(ctx context.Context, tx pgx.Tx) error { return r.records.PutGate(ctx, tx, criteria) })
		}
	}
	for _, tc := range []struct {
		name   string
		during func(r *owingStart)
		want   []string
	}{
		{"nothing", func(*owingStart) {}, []string{"criteria 7/8 held", "spec 7/8"}},
		{"a person approved the latest version", gate(func(gate *record.DesignGate) { gate.ApprovedVersion = new(8) }), []string{"spec 7/8"}},
		{"the step was registered on another document", gate(func(gate *record.DesignGate) {
			gate.ArtifactID, gate.LatestVersion, gate.ApprovedVersion, gate.ApprovedMark = "artifact-other", 1, nil, record.EventMark{}
		}), []string{"spec 7/8"}},
		{"the step was registered on the approved version", gate(func(gate *record.DesignGate) { gate.LatestVersion = 7 }), []string{"spec 7/8"}},
		{"a later admission decided on the step", (*owingStart).aLaterAdmissionDecides, []string{"spec 7/8"}},
		{"a newer approval was kept", func(r *owingStart) {
			r.write("keep the newer approval", func(ctx context.Context, tx pgx.Tx) error {
				return r.records.KeepReadmittedApproval(ctx, tx, r.key, newer)
			})
		}, []string{"criteria 8/9", "spec 7/8"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			start := r.turnOfTheStartBegins()
			tc.during(r)
			r.turnOfTheStartEndsInAProviderError(start)
			r.wantOwed("after the provider error", tc.want...)
		})
	}
}

func eachWriteThatTakesATaskBackRestoresItsApproval(t *testing.T) {
	for _, tc := range []struct {
		name  string
		write func(ctx context.Context, claims supervise.Store, c supervise.Claim, d supervise.Delivery) error
	}{
		{"the task alone", func(ctx context.Context, claims supervise.Store, c supervise.Claim, d supervise.Delivery) error {
			return claims.PutDelivery(ctx, c.Token, d)
		}},
		{"the task with its claim", func(ctx context.Context, claims supervise.Store, c supervise.Claim, d supervise.Delivery) error {
			_, err := claims.PutClaimAndDelivery(ctx, supervise.StoredClaim(c), d)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			r.turnOfTheStartBegins()
			held := r.machine().Claim()
			task := *held.Pending
			task.ConfirmedAt = time.Time{}
			if err := tc.write(r.ctx, r.sup.deps.Store, held, task); err != nil {
				t.Fatalf("write the start's task back unconfirmed: %v", err)
			}
			r.wantOwed("once the task was taken back", "criteria 7/8 held", "spec 7/8")
		})
	}
}

func theStoreTheDaemonOpensRestoresAnApproval(t *testing.T) {
	pool := isolatedOutboxPool(t)
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.PostgresDSN, cfg.Gates.Design = pool.Config().ConnString(), config.DesignGateRootIssues.Steps()
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	root := cfg.Project + "-1"
	token, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := json.Marshal(record.KeptDecisions{KeptApproval: criteriaApproval})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	task := supervise.Delivery{ID: "outbox:900", Task: "Own " + root + ".", Generation: 1, QueuedAt: now, ConfirmedAt: now, Kept: kept}
	seedWorkflowTree(t, cfg.PostgresDSN, project, record.Issue{Key: root, Tree: root, Project: cfg.Project, Repo: "acme/widgets",
		GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "root", Phase: phase.Implementing, Status: "in_progress", Generation: 1,
		HandedOver: true, Rank: "U"},
		supervise.Claim{Token: token, Project: project, Tree: root, Issue: root, Role: claim.RoleArchitect, Generation: 1,
			State: supervise.StateWorking, Session: "ses_architect", Locator: pluginTestLocator(token), LastTurnStart: now, Pending: &task})
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutGate(ctx, tx, approvedOlder(root, criteriaApproval))
	}); err != nil {
		t.Fatalf("register the gate of the criteria: %v", err)
	}
	boot, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens, o.githubAPI = &workflowTokenRecorder{}, repositoriesGitHub(t)
	var owed []string
	o.supervising = func(s *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		defer stop()
		task.ConfirmedAt = time.Time{}
		if err := s.deps.Store.PutDelivery(boot, token, task); err != nil {
			t.Errorf("write the start's task back unconfirmed: %v", err)
		}
		owed = approvalsOwed(t, pool, root)
	}
	ended := run(boot, cfg, quietLogger(), bootEnviron(cfg, o))
	if want := []string{"criteria 7/8 held"}; !slices.Equal(owed, want) {
		t.Fatalf("the approvals owed once the booted daemon took the task back are %q, want %q; the boot ended with %v", owed, want, ended)
	}
}
