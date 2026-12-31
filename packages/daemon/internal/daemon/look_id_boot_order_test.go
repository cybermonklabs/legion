package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const runLeftLineText = "workflow: production check of a run that left with no merge closes as not run"

func TestTheBootGivesTheChecksTheirGenerationsBeforeTheListingsLeaves(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	cfg := workflowConfig(t, natsURL)
	project := cfg.Project
	root, child, readmitted := project+"-1", project+"-2", project+"-3"
	board := newLiveDispatch(t, project)
	board.place(root, record.DoneStatus, "", true)
	board.place(child, "backlog", root, false)
	board.place(readmitted, "backlog", "", true)
	board.retainIssueUpdate(root, 3, record.DoneStatus, "", false, "title")
	board.retainStatusChange(child, 4, "backlog", root, false)
	board.retainStatusChange(readmitted, 5, "backlog", "", false)
	board.listing()
	board.startCountingReads()
	cfg.DispatchURL = board.url
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	token, err := claim.ProjectToken(project)
	if err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	opened, lingers, wake := now.Add(-72*time.Hour), now.Add(24*time.Hour), now.Add(24*time.Hour)
	issue := func(key, tree string, parent *string, at phase.Phase, generation uint64, status, rank string, seq int64) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: project, Tree: tree, Parent: parent,
			Title: key, Phase: at, Generation: generation, Status: status, DispatchStatus: status, HandedOver: parent == nil, Rank: rank, LastDispatchSeq: seq}
	}
	olderCheck := func(key, tree string, number int) record.ProductionCheck {
		return record.ProductionCheck{Issue: key, Project: project, Tree: tree, Repo: "acme/widgets", Number: number, MergeSHA: "merge-" + key,
			Role: claim.RoleTester, OpenedAt: opened, BoundAt: opened.Add(336 * time.Hour), Looks: 1, LookWakeAt: &opened, WakeAt: &wake,
			LastWakeKind: "merge", LastWakeDetail: "merge-" + key, LastWakeAt: &opened}
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		closed := issue(root, root, nil, phase.Done, 1, "done", "U", 2)
		closed.LingerUntil = &lingers
		parent := root
		for _, write := range []record.Issue{closed, issue(child, root, &parent, phase.Done, 3, "done", "V", 3), issue(readmitted, readmitted, nil, phase.Admitted, 8, "todo", "W", 4)} {
			if _, err := seedIssueAt(ctx, tx, records, write, write.Phase); err != nil {
				return err
			}
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: readmitted, Index: 0, AdmittedAt: now}); err != nil {
			return err
		}
		for _, check := range []record.ProductionCheck{olderCheck(child, root, 42), olderCheck(readmitted, readmitted, 43)} {
			if err := records.PutProductionCheck(ctx, tx, check); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the issues and the checks as an older binary left them: %v", err)
	}
	for _, tree := range []string{root, readmitted} {
		if _, err := st.OpenTreeLifecycle(ctx, token, tree, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", tree, err)
		}
	}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	logs := &syncBuffer{}
	startDaemonLogging(t, cfg, o, jsonLogger(logs))

	check := func(key string) record.ProductionCheck { return readProductionCheck(t, st.Pool(), records, key) }
	childWorkflow := "/api/v2/issues/" + child + "/workflow"
	testwait.Eventually(t, "the relist's read of the workflow of "+child+" and the listing's leave of "+readmitted, func() bool {
		return board.pathReads(childWorkflow) > 0 && !check(readmitted).Open()
	})
	if got := check(readmitted); got.Outcome != record.CheckNotRun || got.OpenedGeneration != 7 {
		t.Fatalf("the re-admitted root's check after the boot = %+v, want it given generation 7 and closed as not run", got)
	}
	if got := check(child); !got.Open() || got.OpenedGeneration != 3 {
		t.Fatalf("the done child's check after the boot = %+v, want it given generation 3 and open", got)
	}
	repaired, left := -1, -1
	for i, line := range strings.Split(logs.String(), "\n") {
		switch {
		case repaired < 0 && strings.Contains(line, `"msg":"`+openChecksRepairLine+`"`):
			repaired = i
			if !strings.Contains(line, `"generations":2`) || !strings.Contains(line, `"looks":0`) {
				t.Fatalf("the repair's line = %s, want two checks given a generation and no look an id", line)
			}
		case left < 0 && strings.Contains(line, `"msg":"`+runLeftLineText+`"`) && strings.Contains(line, `"issue":"`+readmitted+`"`):
			left = i
		}
	}
	if repaired < 0 || left < 0 || repaired > left {
		t.Fatalf("the repair's line is line %d and the close's line %d, want the repair first\nlog:\n%s", repaired, left, logs.String())
	}
}
