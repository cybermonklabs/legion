package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const passRecordLine = "admission: a pass moved slots"

// passRecord is one record line of an admission pass, decoded from the JSON the daemon's logger
// writes: the slots in use after the pass, the cap, each slot the pass gave out, each slot it
// took back and each candidate of the line it passed over. An empty list and an absent one read
// alike, as nil.
type passRecord struct {
	Slots  int                 `json:"slots"`
	Cap    int                 `json:"cap"`
	Given  []record.SlotGiven  `json:"given"`
	Taken  []record.SlotTaken  `json:"taken"`
	Passed []record.SlotPassed `json:"passed"`
}

// passRecords is every record line logged holds, in order, with the length in bytes of each line
// as the handler wrote it.
func passRecords(t *testing.T, logged *bytes.Buffer) ([]passRecord, []int) {
	t.Helper()
	var records []passRecord
	var sizes []int
	for _, line := range loggedLines(t, logged, passRecordLine) {
		var pass passRecord
		if err := json.Unmarshal(line, &pass); err != nil {
			t.Fatalf("decode the record line %q: %v", line, err)
		}
		if len(pass.Given) == 0 {
			pass.Given = nil
		}
		if len(pass.Taken) == 0 {
			pass.Taken = nil
		}
		if len(pass.Passed) == 0 {
			pass.Passed = nil
		}
		records = append(records, pass)
		sizes = append(sizes, len(line))
	}
	return records, sizes
}

// loggedLines is every line logged holds whose message is msg, in order, each as the handler
// wrote it, failing t on a line that is no JSON object.
func loggedLines(t *testing.T, logged *bytes.Buffer, msg string) [][]byte {
	t.Helper()
	var lines [][]byte
	for _, line := range bytes.Split(logged.Bytes(), []byte("\n")) {
		if len(line) == 0 {
			continue
		}
		var head struct {
			Msg string `json:"msg"`
		}
		if err := json.Unmarshal(line, &head); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		if head.Msg == msg {
			lines = append(lines, line)
		}
	}
	return lines
}

func loggedMessage(t *testing.T, logged *bytes.Buffer, msg string) bool {
	t.Helper()
	return len(loggedLines(t, logged, msg)) > 0
}

// failingHandler fails every fact it is handed. Put after admission in a chain, it rolls back the
// fact's transaction after the pass has run in it.
type failingHandler struct{}

func (failingHandler) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, errors.New("the fact fails after the admission pass ran in its transaction")
}

// tickRolledBack applies one controller tick through the daemon's own chain of handlers with
// failingHandler behind admission, so the pass runs and its fact rolls back, and fails t where
// the fact applied.
func tickRolledBack(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	seedFixtureRank(t, pool, admission)
	chain := append(Handlers(record.NewStore(), acmeProject, admission.engine, admission), failingHandler{})
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "controller", "the pass", intake.ControllerTick{}, chain...); err == nil {
		t.Fatalf("the fact applied, want it to fail and roll back after the pass")
	}
}

// An admission pass that gives out or takes back a slot writes one record line once its fact
// commits: the slots in use after the pass, the cap, each slot it gave out with the kind of
// entry its issue stood as, each slot it took back with the path that took it, and each candidate
// of the line it passed over with its kind, its place in the line and why. The line is written
// through the daemon's own JSON handler, as cmd/legion's daemon logger writes it, so what a reader
// of a window decodes is what this decodes. A pass that moves no slot writes none, and so does a
// pass whose transaction rolls back, whose slots never moved. A pass over a thousand candidates
// still writes one line, under the 256 KiB a log entry may hold.
func TestAPassThatMovesASlotWritesOneRecordLine(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cap  int
		seed func(t *testing.T, pool *pgxpool.Pool, admission *Admission)
		want []passRecord
	}{
		{name: "a pass that gives out one slot", cap: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				acmeQueuedRoot(t, pool, "ACME-1", "a")
			},
			want: []passRecord{{Slots: 1, Cap: 1, Given: []record.SlotGiven{{Issue: "ACME-1", Kind: record.LineQueuedRoot.String()}}}},
		},
		{name: "a pass that takes one back", cap: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				seedSlottedInPhase(t, pool, acmeProject, "ACME-2", "a", phase.Accepting, func(issue *record.Issue) {
					issue.Status, issue.DispatchStatus = "needs_review", "needs_review"
				})
			},
			want: []passRecord{{Slots: 0, Cap: 1, Taken: []record.SlotTaken{{Issue: "ACME-2", Reason: record.TakenPastReview}}}},
		},
		{name: "a pass that passes over candidates for the cap, for a wait and for a held key", cap: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				// The line is the four queued roots by rank: the first takes the cap's one slot, the
				// second waits on an issue Dispatch has not finished, the third finds the cap full,
				// and the fourth is a key the boot's catch-up still holds, which stops the pass.
				acmeQueuedRoot(t, pool, "ACME-5", "a")
				seedWaitingForProject(t, pool, acmeProject, "ACME-6", "b")
				seedMirrorIn(t, pool, acmeProject, "ACME-6", "todo", "ACME-9")
				seedMirrorIn(t, pool, acmeProject, "ACME-9", "in_progress")
				acmeQueuedRoot(t, pool, "ACME-7", "c")
				acmeQueuedRoot(t, pool, "ACME-8", "d")
				admission.HoldForCatchUp("ACME-8")
			},
			want: []passRecord{{Slots: 1, Cap: 1,
				Given: []record.SlotGiven{{Issue: "ACME-5", Kind: record.LineQueuedRoot.String()}},
				Passed: []record.SlotPassed{
					{Issue: "ACME-6", Kind: record.LineQueuedRoot.String(), Place: 2, Reason: record.PassedWaits},
					{Issue: "ACME-7", Kind: record.LineQueuedRoot.String(), Place: 3, Reason: record.PassedCap},
					{Issue: "ACME-8", Kind: record.LineQueuedRoot.String(), Place: 4, Reason: record.PassedHeldKey},
				}}},
		},
		{name: "a pass that passes over a root the operator holds and roots whose cleanup is reserved", cap: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				// The first root's tree the operator opened under its key (api's spawn of a tree
				// architect): the promotion meets treelifecycle.ErrAuthorityHeld and passes it for the
				// operator's hold, which its own word names. The second root's workflow tree has its
				// cleanup reserved (treelifecycle.ErrCleanupReserved), which keeps the cleanup's
				// word: the control. The third's tree the operator opened and then closed, its
				// cleanup reserved and not confirmed: the promotion meets the reservation first, and
				// the word is the cleanup's too. The fourth takes the cap's one slot.
				acmeQueuedRoot(t, pool, "ACME-12", "a")
				acmeQueuedRoot(t, pool, "ACME-13", "b")
				acmeQueuedRoot(t, pool, "ACME-15", "bb")
				acmeQueuedRoot(t, pool, "ACME-14", "c")
				token, err := claim.ProjectToken(acmeProject)
				if err != nil {
					t.Fatal(err)
				}
				// The tree-lifecycle opens and the reservation take the project barrier, which only a
				// transaction the runner marked takes: the fixture's transaction stands for the runner's
				// (testpg.Held).
				held := testpg.Held(t, context.Background())
				inTx(t, pool, func(tx pgx.Tx) {
					records := record.NewStore()
					if _, err := records.OpenTreeLifecycle(held, tx, token, "ACME-12", treelifecycle.AuthorityOperator); err != nil {
						t.Fatalf("open the operator's tree under ACME-12: %v", err)
					}
					for _, opened := range []struct {
						key       string
						authority treelifecycle.Authority
					}{{"ACME-13", treelifecycle.AuthorityWorkflow}, {"ACME-15", treelifecycle.AuthorityOperator}} {
						if _, err := records.OpenTreeLifecycle(held, tx, token, opened.key, opened.authority); err != nil {
							t.Fatalf("open the %s tree of %s: %v", opened.authority, opened.key, err)
						}
						if _, err := treelifecycle.ReserveCleanup(held, tx, token, opened.key, opened.authority); err != nil {
							t.Fatalf("reserve the cleanup of %s's tree: %v", opened.key, err)
						}
					}
				})
			},
			// The operator's word is written out as the wire carries it, so a renamed word fails here.
			want: []passRecord{{Slots: 1, Cap: 1,
				Given: []record.SlotGiven{{Issue: "ACME-14", Kind: record.LineQueuedRoot.String()}},
				Passed: []record.SlotPassed{
					{Issue: "ACME-12", Kind: record.LineQueuedRoot.String(), Place: 1, Reason: record.SlotPassedReason("operator_tree")},
					{Issue: "ACME-13", Kind: record.LineQueuedRoot.String(), Place: 2, Reason: record.PassedTreeCleanup},
					{Issue: "ACME-15", Kind: record.LineQueuedRoot.String(), Place: 3, Reason: record.PassedTreeCleanup},
				}}},
		},
		{name: "a pass that moves no slot", cap: 1,
			seed: func(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
				// The holder keeps the cap's one slot and the queued root finds the cap full: the
				// pass passes it over and moves nothing, so it writes no record.
				seedSlottedInPhase(t, pool, acmeProject, "ACME-10", "a", phase.Implementing, nil)
				acmeQueuedRoot(t, pool, "ACME-11", "b")
			},
			want: nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			var logged bytes.Buffer
			admission := ruledAdmission(t, tc.cap, record.MainRule, slog.New(slog.NewJSONHandler(&logged, nil)))
			tc.seed(t, pool, admission)
			tickThrough(t, pool, admission, "the pass")
			if got, _ := passRecords(t, &logged); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the record lines of the pass = %+v, want %+v", got, tc.want)
			}
		})
	}

	t.Run("a slot taken back goes to the decision's next issue on the same pass, which reads again", func(t *testing.T) {
		pool := migratedPool(t)
		var logged bytes.Buffer
		admission := ruledAdmission(t, 1, record.MainRule, slog.New(slog.NewJSONHandler(&logged, nil)))
		seedSlottedInPhase(t, pool, acmeProject, "ACME-3", "a", phase.Accepting, func(issue *record.Issue) {
			issue.Status, issue.DispatchStatus = "needs_review", "needs_review"
		})
		acmeQueuedRoot(t, pool, "ACME-4", "b")
		tickThrough(t, pool, admission, "the release pass")
		want := []passRecord{{Slots: 1, Cap: 1,
			Given: []record.SlotGiven{{Issue: "ACME-4", Kind: record.LineQueuedRoot.String()}},
			Taken: []record.SlotTaken{{Issue: "ACME-3", Reason: record.TakenPastReview}}}}
		if got, _ := passRecords(t, &logged); !reflect.DeepEqual(got, want) {
			t.Fatalf("record lines of the release pass = %+v, want %+v", got, want)
		}
		drainRank(t, pool, admission)
		if accepted, _ := admission.RankDecision(); accepted == 0 {
			t.Fatal("no fresh read was asked after the pass changed the holders")
		}
		if got, _ := passRecords(t, &logged); !reflect.DeepEqual(got, want) {
			t.Fatalf("record lines after the fresh read = %+v, want %+v: the read moves no slot", got, want)
		}
	})

	t.Run("a pass whose transaction rolls back", func(t *testing.T) {
		pool := migratedPool(t)
		var logged bytes.Buffer
		admission := ruledAdmission(t, 1, record.MainRule, slog.New(slog.NewJSONHandler(&logged, nil)))
		acmeQueuedRoot(t, pool, "ACME-12", "a")
		tickRolledBack(t, pool, admission)
		assertSlots(t, pool, nil)
		if got, _ := passRecords(t, &logged); got != nil {
			t.Fatalf("the record lines of a pass that rolled back = %+v, want none: nothing it moved was kept", got)
		}
		if loggedMessage(t, &logged, "admission: slot taken") {
			t.Fatalf("a pass that rolled back logged its slot taken: the log of the slots runs on commit, and nothing committed")
		}
	})

	t.Run("a pass over a thousand candidates", func(t *testing.T) {
		const candidates = 1000
		pool := migratedPool(t)
		var logged bytes.Buffer
		admission := ruledAdmission(t, 1, record.MainRule, slog.New(slog.NewJSONHandler(&logged, nil)))
		key := func(i int) string { return fmt.Sprintf("ACME-%d", 1000+i) }
		inTx(t, pool, func(tx pgx.Tx) {
			records := record.NewStore()
			for i := range candidates {
				if err := seedPut(context.Background(), tx, records, record.Issue{Key: key(i), Repo: "acme/widgets", DefaultBranch: "main",
					GitHubRepo: "acme/widgets", Project: acmeProject, Title: key(i), Tree: key(i), Phase: phase.Admitted, Generation: 1,
					Status: "todo", Rank: fmt.Sprintf("%04d", i), HandedOver: true}); err != nil {
					t.Fatalf("put the waiting root %s: %v", key(i), err)
				}
			}
		})
		want := passRecord{Slots: 1, Cap: 1, Given: []record.SlotGiven{{Issue: key(0), Kind: record.LineQueuedRoot.String()}}}
		for i := 1; i < candidates; i++ {
			want.Passed = append(want.Passed, record.SlotPassed{Issue: key(i), Kind: record.LineQueuedRoot.String(), Place: i + 1,
				Reason: record.PassedCap})
		}

		tickThrough(t, pool, admission, "the pass")

		got, sizes := passRecords(t, &logged)
		if len(got) != 1 {
			t.Fatalf("the pass wrote %d record lines, want one", len(got))
		}
		if !reflect.DeepEqual(got[0], want) {
			t.Fatalf("the record line = %d given, %d taken, %d passed, slots %d of %d; want the first root given and the %d behind it passed for the cap, in their places",
				len(got[0].Given), len(got[0].Taken), len(got[0].Passed), got[0].Slots, got[0].Cap, candidates-1)
		}
		if limit := 256 << 10; sizes[0] >= limit {
			t.Fatalf("the record line is %d bytes, want it under %d, the most one log entry holds", sizes[0], limit)
		}
	})
}

// The pass records a slot given back by a child-held start boundary as a children wait.
func TestAPassRecordsTheSlotGivenBackAtAChildHeldStart(t *testing.T) {
	t.Parallel()
	const parent, child = "ACME-13", "ACME-14"
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := ruledAdmission(t, 1, record.MainRule, slog.New(slog.NewJSONHandler(&logged, nil)))
	seedSlottedInPhase(t, pool, acmeProject, parent, "a", phase.Implementing, nil)
	pwPullRequest(t, pool, parent, record.PullRequestOpen)
	openChild(t, pool, child, parent)

	applyThroughCompletion(t, pool, admission, "implementer-completed", intake.HandoffComplete{
		Generation: 1, Issue: parent, Role: claim.RoleImplementer,
		Claim: acmeToken(t, parent, claim.RoleImplementer), Summary: "implemented",
		Commit: "head-42", HandoffRecord: "implement-1", HandoffVersion: 1,
	})

	if got := issue(t, pool, parent); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Start != phase.Testing {
		t.Fatalf("%s after the pass = %s with wait %+v; want its testing start held by %s", parent, got.Phase, got.ChildrenWait, child)
	}
	want := []passRecord{{Slots: 0, Cap: 1, Taken: []record.SlotTaken{{Issue: parent, Reason: record.TakenChildrenWait}}}}
	if got, _ := passRecords(t, &logged); !reflect.DeepEqual(got, want) {
		t.Fatalf("the record lines of the pass = %+v, want %+v", got, want)
	}
}

func applyThroughCompletion(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string, fact intake.HandoffComplete) {
	t.Helper()
	seedFixtureRank(t, pool, admission)
	ctx := t.Context()
	counted := countedFixturePool(pool)
	routed, handlers := asTheDaemon(t, ctx, counted, id, fact, Handlers(record.NewStore(), acmeProject, admission.engine, admission))
	result, err := intake.ApplyFact(ctx, counted, "api", id, routed, handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s = %+v, %v", id, result.Refusal, err)
	}
	settleOwedPasses(t, pool, admission)
}

// A tree whose own root is admitted again while its project is paused gives back every slot of
// its generation before (releaseTreeSlots), and that release writes the record line of a pass
// that took slots back: each slot with the re-admission's own reason, the slots left in use after
// it, and nothing given out, since a paused project promotes nothing. The release still raises no
// slot-free wake: the project is paused, and its resume tells the controller of the capacity.
func TestAReadmissionDuringAPauseRecordsTheSlotsItTakesBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
	registerController(t, pool)
	runningTree(t, pool, false)
	takeSlot(t, pool, rmImplementing)
	pause := pauseTestProject(t, pool, fixedNow)
	apply(t, pool, admission, "root-backlog", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
	tree := map[string]bool{}
	for _, slot := range slots(t, pool) {
		if slot.Issue == rmRoot || slices.Contains(rmMembers, slot.Issue) {
			tree[slot.Issue] = true
		}
	}
	if len(tree) < 2 {
		t.Fatalf("the tree holds the slots %#v as its root comes back, want its root's and a member's: the case's premise", slots(t, pool))
	}
	logged.Reset()

	apply(t, pool, admission, "root-todo", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)

	got, _ := passRecords(t, &logged)
	if len(got) != 1 {
		t.Fatalf("the re-admission during the pause wrote %d record lines (%+v), want one for the slots it took back; the log:\n%s", len(got), got, logged.String())
	}
	taken := map[string]bool{}
	for _, slot := range got[0].Taken {
		if slot.Reason != record.TakenRootReadmitted {
			t.Fatalf("the record line takes %s back for %q, want %q", slot.Issue, slot.Reason, record.TakenRootReadmitted)
		}
		taken[slot.Issue] = true
	}
	if !reflect.DeepEqual(taken, tree) || got[0].Given != nil || got[0].Slots != len(slots(t, pool)) || got[0].Cap != 1 {
		t.Fatalf("the record line = %+v, want the slots of %v taken back, none given out, the %d slots left in use and the cap of 1",
			got[0], tree, len(slots(t, pool)))
	}
	for _, row := range effects(t, pool) {
		if notice, isNotice := row.payload.(record.ControllerNotice); isNotice && notice.Kind == record.SlotFreeNotice {
			t.Fatalf("the re-admission during the pause queued a slot-free wake %#v, want none while the project is paused", row)
		}
	}
	endTestPause(t, pool, pause, fixedNow)
}

// A P0 issue that would start outside the cap, held because the P0 holders have reached the P0
// bound, is passed over for the bound, not for the cap: the cap counts no P0 holder. Here one P0
// issue holds a slot under a bound of 2, so the first P0 root that waits starts, and the second is
// passed over at the bound.
func TestAP0IssueHeldAtTheBoundIsPassedOverForTheBound(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
	admission.UseP0Bound(new(2))
	waiting := p0Line(t, pool, 1, 2)

	tick(t, pool, admission, "tick")

	got, _ := passRecords(t, &logged)
	if len(got) != 1 || !slices.Contains(got[0].Given, record.SlotGiven{Issue: waiting[0], Kind: record.LineQueuedRoot.String()}) {
		t.Fatalf("the record lines = %+v, want one that gives %s its slot", got, waiting[0])
	}
	at := slices.IndexFunc(got[0].Passed, func(passed record.SlotPassed) bool { return passed.Issue == waiting[1] })
	if at < 0 || got[0].Passed[at].Reason != record.PassedP0Bound {
		t.Fatalf("the record line passes over %+v, want %s passed over for %q", got[0].Passed, waiting[1], record.PassedP0Bound)
	}
}
