package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAnotherProjectsIssuesAreNotThisDaemonsToAdmit(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.AdmissionCap = 2
	other := "OTHER" + randomSuffix(t)
	running, stale, waiting := other+"-1", other+"-2", other+"-3"
	own := cfg.Project + "-1"

	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the shared store: %v", err)
	}
	t.Cleanup(st.Close)
	migrateTestStore(t, ctx, cfg.PostgresDSN, st)
	records := record.NewStore()
	now := time.Now().UTC()
	var base int
	root := func(key, status, rank string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: other, Title: "Another project's root", Phase: phase.Admitted, Generation: 1, Status: status, Rank: rank}
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		taken, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		for _, slot := range taken {
			base = max(base, slot.Index+1)
		}
		for _, issue := range []record.Issue{root(running, "in_progress", "a"), root(stale, "backlog", "b"), root(waiting, "todo", "0")} {
			if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
				return err
			}
		}
		for index, key := range []string{running, stale} {
			if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: base + index, AdmittedAt: now}); err != nil {
				return err
			}
		}
		row, err := record.NewOutboxRow(running, record.OrdinaryStatusWrite("in_progress", "todo", ""), now.Add(-time.Minute))
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("seed another project's admission: %v", err)
	}
	t.Cleanup(func() {
		if _, err := st.Pool().Exec(context.Background(), `delete from outbox where issue like $1`, other+"-%"); err != nil {
			t.Errorf("remove the seeded outbox row: %v", err)
		}
	})

	ownRun := make(chan struct{})
	var ownOnce sync.Once
	dispatchServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if servedBootCall(t, w, r, own[:strings.Index(own, "-")]) {
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/v1/issues/"+own) || strings.HasPrefix(r.URL.Path, "/api/v2/issues/"+own) {
			ownOnce.Do(func() { close(ownRun) })
		}
		if strings.Contains(r.URL.Path, other) {
			t.Errorf("the daemon asked Dispatch about another project's issue: %s %s", r.Method, r.URL.Path)
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues" {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode([]map[string]any{{"key": own, "title": "This project's root", "status": "todo", "parent": nil, "rank": "m", "labels": []string{dispatch.LegionLabel}, "resolved_repo": "acme/widgets"}}); err != nil {
			t.Errorf("write Dispatch issues: %v", err)
		}
	}))
	t.Cleanup(dispatchServer.Close)
	cfg.DispatchURL = dispatchServer.URL
	github := newBranchGitHub(t, nil, branchCreated)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- run(runCtx, cfg, quietLogger(), bootEnviron(cfg, overrides{
			listen:  heldListen,
			runtime: fakeRuntime(fake.NewRuntime(), &built{}).runtime, clock: stillClock{}, workflowTokens: &workflowTokenRecorder{},
			githubAPI: github.url, owedRest: testOwedPassRest,
		}))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("run: %v", err)
			}
		case <-time.After(15 * time.Second):
			t.Error("daemon did not stop")
		}
	})
	awaitHealthz(t, cfg, done)

	active := testwait.Until(t, "admission to hold "+own, func() ([]string, bool) {
		var state struct {
			Admission struct {
				Active []string `json:"active"`
			} `json:"admission"`
		}
		response, err := operatorGet(context.Background(), pollClient, "http://127.0.0.1:"+strconv.Itoa(cfg.Port)+"/legion/v1/state")
		if err != nil {
			return nil, false
		}
		defer response.Body.Close()
		if err := json.NewDecoder(response.Body).Decode(&state); err != nil || response.StatusCode != http.StatusOK {
			return nil, false
		}
		return state.Admission.Active, slices.Contains(state.Admission.Active, own)
	})
	if !slices.Equal(active, []string{own}) {
		t.Fatalf("admission is %v, want %s alone: another project's slots and waiting root are not this daemon's", active, own)
	}

	select {
	case <-ownRun:
	case <-time.After(60 * time.Second):
		t.Fatalf("the outbox never reached Dispatch for %s after admitting it", own)
	}

	var slots []string
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		all, err := records.Slots(ctx, tx)
		for _, slot := range all {
			if strings.HasPrefix(slot.Issue, other+"-") {
				slots = append(slots, fmt.Sprintf("%s@%d", slot.Issue, slot.Index))
			}
		}
		return err
	}); err != nil {
		t.Fatalf("read the slots: %v", err)
	}
	if want := []string{fmt.Sprintf("%s@%d", running, base), fmt.Sprintf("%s@%d", stale, base+1)}; !reflect.DeepEqual(slots, want) {
		t.Errorf("another project's slots = %v, want %v, untouched", slots, want)
	}
	var foreign []branchCreate
	for _, create := range github.created() {
		if strings.HasPrefix(create.ref, "refs/heads/legion/"+other+"-") {
			foreign = append(foreign, create)
		}
	}
	if len(foreign) != 0 {
		t.Errorf("GitHub saw %d branch create(s) for another project's issues: %+v, want none", len(foreign), foreign)
	}
}

func TestTheProjectsRecordsReadNoRecordOfAnotherProjectsIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	raw := record.NewStore()
	records := projectRecords{Store: raw, project: "LEGION"}
	of := func(project, key, tree, status string, stands phase.Phase) record.Issue {
		issue := record.Issue{Key: key, Tree: tree, Project: project, Title: key, Phase: stands, Generation: 1, Status: status,
			DispatchStatus: status, Rank: key, HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
		if key != tree {
			parent := tree
			issue.Parent = &parent
		}
		return issue
	}
	queued := func(project, key string) record.Issue {
		issue := of(project, key, key, "todo", phase.Admitted)
		parent := "LEGION-1"
		issue.Parent, issue.Ancestry = &parent, []string{parent}
		return issue
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range []record.Issue{
			of("LEGION", "LEGION-1", "LEGION-1", "in_progress", phase.Implementing),
			of("LEGION", "LEGION-2", "LEGION-1", "in_progress", phase.Implementing),
			queued("LEGION", "LEGION-3"),
			of("OTHERPROJECT", "OTHERPROJECT-1", "OTHERPROJECT-1", "in_progress", phase.Implementing),
			of("OTHERPROJECT", "OTHERPROJECT-2", "OTHERPROJECT-1", "in_progress", phase.Implementing),
			queued("OTHERPROJECT", "OTHERPROJECT-3"),
		} {
			if _, err := seedIssueAt(ctx, tx, raw, issue, issue.Phase); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record both projects' issues: %v", err)
	}
	read := func(t *testing.T, through func(pgx.Tx) error) {
		t.Helper()
		if err := store.Transact(ctx, pool, func(_ context.Context, tx pgx.Tx) error { return through(tx) }); err != nil {
			t.Fatal(err)
		}
	}
	keysOf := func(issues []record.Issue) []string {
		keys := []string{}
		for _, issue := range issues {
			keys = append(keys, issue.Key)
		}
		return keys
	}

	t.Run("Issue", func(t *testing.T) {
		read(t, func(tx pgx.Tx) error {
			theirs, err := raw.Issue(ctx, tx, "OTHERPROJECT-1")
			if err != nil || theirs == nil {
				t.Fatalf("the raw store's record of OTHERPROJECT-1 = %v, %v; want OTHERPROJECT's record", theirs, err)
			}
			got, err := records.Issue(ctx, tx, "OTHERPROJECT-1")
			if err != nil || got != nil {
				t.Errorf("the project's record of OTHERPROJECT-1 = %+v, %v; want none: the record is OTHERPROJECT's", got, err)
			}
			own, err := records.Issue(ctx, tx, "LEGION-1")
			if err != nil || own == nil || own.Key != "LEGION-1" || own.Project != "LEGION" || own.Phase != phase.Implementing {
				t.Errorf("the project's record of LEGION-1 = %+v, %v; want LEGION's record of it", own, err)
			}
			return nil
		})
	})
	t.Run("TreeIssues", func(t *testing.T) {
		read(t, func(tx pgx.Tx) error {
			theirs, err := raw.TreeIssues(ctx, tx, "OTHERPROJECT-1")
			if err != nil || !reflect.DeepEqual(keysOf(theirs), []string{"OTHERPROJECT-1", "OTHERPROJECT-2"}) {
				t.Fatalf("the raw store's tree of OTHERPROJECT-1 = %v, %v; want OTHERPROJECT's two records", keysOf(theirs), err)
			}
			got, err := records.TreeIssues(ctx, tx, "OTHERPROJECT-1")
			if err != nil || len(got) != 0 {
				t.Errorf("the project's tree of OTHERPROJECT-1 = %v, %v; want no member: the tree is OTHERPROJECT's", keysOf(got), err)
			}
			own, err := records.TreeIssues(ctx, tx, "LEGION-1")
			if want := []string{"LEGION-1", "LEGION-2"}; err != nil || !reflect.DeepEqual(keysOf(own), want) {
				t.Errorf("the project's tree of LEGION-1 = %v, %v; want %v", keysOf(own), err, want)
			}
			return nil
		})
	})
	t.Run("Issues", func(t *testing.T) {
		read(t, func(tx pgx.Tx) error {
			got, err := records.Issues(ctx, tx)
			if want := []string{"LEGION-1", "LEGION-2", "LEGION-3"}; err != nil || !reflect.DeepEqual(keysOf(got), want) {
				t.Errorf("the project's records = %v, %v; want %v, none of OTHERPROJECT's", keysOf(got), err, want)
			}
			return nil
		})
	})
	t.Run("QueuedRootsUnder", func(t *testing.T) {
		read(t, func(tx pgx.Tx) error {
			theirs, err := raw.QueuedRootsUnder(ctx, tx, "LEGION-1")
			if err != nil || !slices.Contains(keysOf(theirs), "OTHERPROJECT-3") {
				t.Fatalf("the raw store's queued roots under LEGION-1 = %v, %v; want OTHERPROJECT-3 among them", keysOf(theirs), err)
			}
			got, err := records.QueuedRootsUnder(ctx, tx, "LEGION-1")
			if want := []string{"LEGION-3"}; err != nil || !reflect.DeepEqual(keysOf(got), want) {
				t.Errorf("the project's queued roots under LEGION-1 = %v, %v; want %v, none of OTHERPROJECT's", keysOf(got), err, want)
			}
			return nil
		})
	})
}

func TestTheProjectsRecordsWriteNoOutboxRowOfAnotherProjectsIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	raw := record.NewStore()
	var logs syncBuffer
	records := projectRecords{Store: raw, project: "LEGION", log: jsonLogger(&logs)}
	now := time.Now().UTC().Truncate(time.Microsecond)
	later := now.Add(time.Hour)
	write := func(t *testing.T, through func(pgx.Tx) error) {
		t.Helper()
		if err := store.Transact(ctx, pool, func(_ context.Context, tx pgx.Tx) error { return through(tx) }); err != nil {
			t.Fatal(err)
		}
	}
	rowsOf := func(t *testing.T, key string) []string {
		t.Helper()
		found, err := pool.Query(ctx, `select concat_ws(' ', id, kind, payload, next_at, lease_token, lease_until)
			from outbox where issue = $1 order by id`, key)
		if err != nil {
			t.Fatalf("read the outbox rows keyed %s: %v", key, err)
		}
		rows, err := pgx.CollectRows(found, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the outbox rows keyed %s: %v", key, err)
		}
		return rows
	}
	seed := func(t *testing.T, row record.OutboxRow) record.OutboxRow {
		t.Helper()
		write(t, func(tx pgx.Tx) error {
			var err error
			row.ID, err = raw.EnqueueID(ctx, tx, row)
			return err
		})
		return row
	}
	refused := func(t *testing.T, kind record.OutboxKind, key string, before []string) {
		t.Helper()
		if after := rowsOf(t, key); !slices.Equal(after, before) {
			t.Errorf("the rows keyed %s after the project's write = %q, want them as they stood, %q: the key is OTHERPROJECT's", key, after, before)
		}
		warned := 0
		for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			var entry map[string]any
			if json.Unmarshal([]byte(line), &entry) == nil && entry["level"] == "WARN" && entry["kind"] == string(kind) &&
				entry["issue"] == key && entry["project"] == "LEGION" {
				warned++
			}
		}
		if warned != 1 {
			t.Errorf("the write logged %d Warn lines naming the %s row keyed %s and the project LEGION, want one; the log:\n%s",
				warned, kind, key, logs.String())
		}
		logs.Reset()
	}
	status := func(t *testing.T, key string, due time.Time) record.OutboxRow {
		return mustOutboxRow(t, key, record.OrdinaryStatusWrite("in_progress", "todo", ""), due)
	}

	t.Run("Enqueue", func(t *testing.T) {
		write(t, func(tx pgx.Tx) error { return records.Enqueue(ctx, tx, status(t, "OTHERPROJECT-1", now)) })
		refused(t, record.OutboxKindDispatchStatus, "OTHERPROJECT-1", nil)
		write(t, func(tx pgx.Tx) error { return records.Enqueue(ctx, tx, status(t, "LEGION-1", now)) })
		if got := rowsOf(t, "LEGION-1"); len(got) != 1 {
			t.Errorf("the project's own rows keyed LEGION-1 = %q, want the one row written", got)
		}
	})
	t.Run("EnqueueStart", func(t *testing.T) {
		start := func(key, task string) record.OutboxRow {
			return mustOutboxRow(t, key, record.SuperviseRequest{Op: "start", Tree: key, Role: claim.RoleImplementer, Generation: 1,
				Phase: phase.Implementing, Task: task}, now)
		}
		seed(t, start("OTHERPROJECT-2", "Implement it."))
		before := rowsOf(t, "OTHERPROJECT-2")
		write(t, func(tx pgx.Tx) error {
			return records.EnqueueStart(ctx, tx, start("OTHERPROJECT-2", "Implement it again."))
		})
		refused(t, record.OutboxKindSupervise, "OTHERPROJECT-2", before)
		seed(t, start("LEGION-2", "Implement it."))
		write(t, func(tx pgx.Tx) error { return records.EnqueueStart(ctx, tx, start("LEGION-2", "Implement it again.")) })
		if got := rowsOf(t, "LEGION-2"); len(got) != 1 || !strings.Contains(got[0], "Implement it again.") {
			t.Errorf("the project's own rows keyed LEGION-2 = %q, want the one start, carrying the new task", got)
		}
	})
	t.Run("EnqueueID", func(t *testing.T) {
		enqueue := func(key string) (int64, error) {
			var id int64
			err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				id, err = records.EnqueueID(ctx, tx, status(t, key, now))
				return err
			})
			return id, err
		}
		if id, err := enqueue("OTHERPROJECT-3"); id != 0 || !errors.Is(err, claim.ErrKeyOfAnotherProject) {
			t.Errorf("EnqueueID of a row keyed OTHERPROJECT-3 = %d, %v; want 0 and claim.ErrKeyOfAnotherProject: its caller would name a row by that id", id, err)
		}
		refused(t, record.OutboxKindDispatchStatus, "OTHERPROJECT-3", nil)
		if id, err := enqueue("LEGION-3"); err != nil || id == 0 || len(rowsOf(t, "LEGION-3")) != 1 {
			t.Errorf("EnqueueID of the project's own row keyed LEGION-3 = %d, %v with the rows %q, want the id of the one row written",
				id, err, rowsOf(t, "LEGION-3"))
		}
	})
	t.Run("ExpediteOutbox", func(t *testing.T) {
		row := seed(t, status(t, "OTHERPROJECT-4", later))
		before := rowsOf(t, "OTHERPROJECT-4")
		write(t, func(tx pgx.Tx) error {
			_, err := records.ExpediteOutbox(ctx, tx, row, now)
			return err
		})
		refused(t, record.OutboxKindDispatchStatus, "OTHERPROJECT-4", before)
		own := seed(t, status(t, "LEGION-4", later))
		write(t, func(tx pgx.Tx) error {
			_, err := records.ExpediteOutbox(ctx, tx, own, now)
			return err
		})
		var due time.Time
		if err := pool.QueryRow(ctx, `select next_at from outbox where id = $1`, own.ID).Scan(&due); err != nil || !due.Equal(now) {
			t.Errorf("the project's own row %d keyed LEGION-4 is due at %s (%v), want it expedited to %s", own.ID, due, err, now)
		}
	})
	t.Run("EnqueueDesignGates", func(t *testing.T) {
		gates := func(key, artifact string) record.DesignGatesPublish {
			return record.DesignGatesPublish{Issue: key, Gates: []record.DesignGateDocument{{Step: record.DesignStepSpec, ArtifactID: artifact}}}
		}
		write(t, func(tx pgx.Tx) error {
			if err := raw.EnqueueDesignGates(ctx, tx, gates("OTHERPROJECT-5", "spec-1"), now); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update outbox set lease_token = 'otherproject-lease', lease_until = $2 where issue = $1`, "OTHERPROJECT-5", later)
			return err
		})
		before := rowsOf(t, "OTHERPROJECT-5")
		write(t, func(tx pgx.Tx) error {
			return records.EnqueueDesignGates(ctx, tx, gates("OTHERPROJECT-5", "spec-2"), now)
		})
		refused(t, record.OutboxKindDesignGatesPublish, "OTHERPROJECT-5", before)
		write(t, func(tx pgx.Tx) error { return records.EnqueueDesignGates(ctx, tx, gates("LEGION-5", "spec-2"), now) })
		if got := rowsOf(t, "LEGION-5"); len(got) != 1 {
			t.Errorf("the project's own rows keyed LEGION-5 = %q, want the one publication written", got)
		}
	})
	t.Run("EnqueueGatedSteps", func(t *testing.T) {
		write(t, func(tx pgx.Tx) error {
			return raw.EnqueueGatedSteps(ctx, tx, record.GatedStepsPublish{Project: "OTHERPROJECT", Steps: []record.DesignStep{}}, now)
		})
		before := rowsOf(t, "OTHERPROJECT")
		steps := []record.DesignStep{record.DesignStepSpec}
		write(t, func(tx pgx.Tx) error {
			return records.EnqueueGatedSteps(ctx, tx, record.GatedStepsPublish{Project: "OTHERPROJECT", Steps: steps}, now)
		})
		refused(t, record.OutboxKindGatedStepsPublish, "OTHERPROJECT", before)
		write(t, func(tx pgx.Tx) error {
			return records.EnqueueGatedSteps(ctx, tx, record.GatedStepsPublish{Project: "LEGION", Steps: steps}, now)
		})
		if got := rowsOf(t, "LEGION"); len(got) != 1 {
			t.Errorf("the project's own rows keyed LEGION = %q, want the one publish written", got)
		}
	})
	t.Run("DropCatchUps", func(t *testing.T) {
		catchUp := func(key string) record.OutboxRow {
			return mustOutboxRow(t, key, record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, CatchUp: &record.CatchUp{Generation: 1, Launch: 1}}, now)
		}
		seed(t, catchUp("OTHERPROJECT-6"))
		before := rowsOf(t, "OTHERPROJECT-6")
		write(t, func(tx pgx.Tx) error {
			_, err := records.DropCatchUps(ctx, tx, "OTHERPROJECT-6")
			return err
		})
		refused(t, record.OutboxKindNotice, "OTHERPROJECT-6", before)
		seed(t, catchUp("LEGION-6"))
		write(t, func(tx pgx.Tx) error {
			_, err := records.DropCatchUps(ctx, tx, "LEGION-6")
			return err
		})
		if got := rowsOf(t, "LEGION-6"); len(got) != 0 {
			t.Errorf("the project's own rows keyed LEGION-6 after the drop = %q, want its catch-up dropped", got)
		}
	})
	t.Run("DropStatusWrites", func(t *testing.T) {
		seed(t, status(t, "OTHERPROJECT-7", now))
		before := rowsOf(t, "OTHERPROJECT-7")
		write(t, func(tx pgx.Tx) error { return records.DropStatusWrites(ctx, tx, "OTHERPROJECT-7") })
		refused(t, record.OutboxKindDispatchStatus, "OTHERPROJECT-7", before)
		seed(t, status(t, "LEGION-7", now))
		write(t, func(tx pgx.Tx) error { return records.DropStatusWrites(ctx, tx, "LEGION-7") })
		if got := rowsOf(t, "LEGION-7"); len(got) != 0 {
			t.Errorf("the project's own rows keyed LEGION-7 after the drop = %q, want its status write dropped", got)
		}
	})
	t.Run("DropUnfencedCheckWakes", func(t *testing.T) {
		unfenced := func(key string) record.OutboxRow {
			return mustOutboxRow(t, key, record.CheckWakeDue{Look: 1, OpenedAt: now, Reason: "an earlier release's wake"}, now)
		}
		seed(t, unfenced("OTHERPROJECT-10"))
		before := rowsOf(t, "OTHERPROJECT-10")
		write(t, func(tx pgx.Tx) error {
			return records.DropUnfencedCheckWakes(ctx, tx, record.ProductionCheck{Issue: "OTHERPROJECT-10", OpenedAt: now})
		})
		refused(t, record.OutboxKindCheckWake, "OTHERPROJECT-10", before)
		seed(t, unfenced("LEGION-10"))
		seed(t, mustOutboxRow(t, "LEGION-10", record.CheckWakeDue{Look: 1, WakeAt: now.Add(time.Hour), Reason: "this release's wake"}, now))
		write(t, func(tx pgx.Tx) error {
			return records.DropUnfencedCheckWakes(ctx, tx, record.ProductionCheck{Issue: "LEGION-10", OpenedAt: now})
		})
		if got := rowsOf(t, "LEGION-10"); len(got) != 1 {
			t.Errorf("the project's own rows keyed LEGION-10 after the drop = %q, want the wake that names its time alone", got)
		}
	})
	gated := func(t *testing.T, project, key string) {
		t.Helper()
		write(t, func(tx pgx.Tx) error {
			if err := recordtest.WriteIssue(ctx, tx, raw, record.Issue{Key: key, Tree: key, Project: project, Title: key, Phase: phase.Admitted, Generation: 1,
				Status: "todo", DispatchStatus: "todo", Rank: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}); err != nil {
				return err
			}
			return raw.PutGate(ctx, tx, record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: "spec-1", LatestVersion: 1})
		})
	}
	forgetNothing := func(context.Context, pgx.Tx, string, record.KeptDecisions, []record.QueuedChanges) error {
		return nil
	}
	gateStands := func(t *testing.T, key string) bool {
		t.Helper()
		var stands bool
		write(t, func(tx pgx.Tx) error {
			gates, err := raw.GatesOf(ctx, tx, key)
			stands = record.SpecGate(gates) != nil
			return err
		})
		return stands
	}
	for _, generation := range []struct {
		name        string
		theirs, own string
		clear       func(tx pgx.Tx, key string) ([]string, error)
	}{
		{"ClearGeneration", "OTHERPROJECT-8", "LEGION-8", func(tx pgx.Tx, key string) ([]string, error) {
			return records.ClearGeneration(ctx, tx, record.Issue{Key: key, Tree: key}, forgetNothing)
		}},
		{"ClearTreeGeneration", "OTHERPROJECT-9", "LEGION-9", func(tx pgx.Tx, key string) ([]string, error) {
			return records.ClearTreeGeneration(ctx, tx, key, 0, forgetNothing)
		}},
	} {
		t.Run(generation.name, func(t *testing.T) {
			gated(t, "OTHERPROJECT", generation.theirs)
			var emptied []string
			write(t, func(tx pgx.Tx) error {
				var err error
				emptied, err = generation.clear(tx, generation.theirs)
				return err
			})
			refused(t, record.OutboxKindDesignGatesPublish, generation.theirs, nil)
			if len(emptied) != 0 || !gateStands(t, generation.theirs) {
				t.Errorf("the project's clear of %s answered %q and left its gate standing = %t, want nothing emptied and OTHERPROJECT's gate standing",
					generation.theirs, emptied, gateStands(t, generation.theirs))
			}
			gated(t, "LEGION", generation.own)
			write(t, func(tx pgx.Tx) error {
				var err error
				emptied, err = generation.clear(tx, generation.own)
				return err
			})
			if !slices.Equal(emptied, []string{generation.own}) || gateStands(t, generation.own) {
				t.Errorf("the project's clear of %s answered %q and left its gate standing = %t, want its own gate emptied and named",
					generation.own, emptied, gateStands(t, generation.own))
			}
		})
	}
}

func TestTheFirstRosterReadLeavesAMergedIssueOfAnotherProjectWhereItStands(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		records func(record.Store) record.Store
	}{
		{name: "the project's records", records: func(raw record.Store) record.Store { return projectRecords{Store: raw, project: "LEGION"} }},
		{name: "the raw store", records: func(raw record.Store) record.Store { return raw }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := openOutboxStore(t, isolatedOutboxPool(t))
			pool := st.Pool()
			raw := record.NewStore()
			records := row.records(raw)
			const own, theirs, team = "LEGION-301", "OTHER-1", "LEGION-302"
			const run, attempt = "3f0d5a8e-6b1c-4e0a-9a51-2c6f4b0b7d11", "9b2e7c44-0f3a-4d6e-8c1b-5a7d2e9f3c20"
			passed := strings.Repeat("e", 40)
			stands := func(issue *record.Issue) string {
				if issue == nil {
					return "no record"
				}
				return fmt.Sprintf("%s's record in %s, status %s, merge %+v, lingering until %v", issue.Project, issue.Phase, issue.Status, issue.Merge, issue.LingerUntil)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				for _, key := range []string{own, theirs} {
					issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
						Project: claim.ProjectOfKey(key), Title: key, Phase: phase.Merging, Generation: 1, Status: "in_progress", Rank: key}
					if _, err := seedIssueAt(ctx, tx, raw, issue, phase.Merging); err != nil {
						return err
					}
					passing := "default"
					if key == theirs {
						// OTHER-1's merged pull is at the head of a second task, m, so a take of its merge would not be its last:
						// it would open OTHER-1's production check and queue its rows, which the assertions below must see.
						version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
							GivenBy: "owner", GivenAt: time.Now().UTC()}
						tasks := []record.PlanTask{{Issue: key, Generation: 1, PlanVersion: 1, Task: "m", BlockText: "Task m.", Merges: true,
							State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}}}
						steps := []record.PlanStep{
							{Issue: key, Generation: 1, Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-m"},
							{Issue: key, Generation: 1, Task: "m", Position: 2, Role: "tester", Type: "testing", Agent: "tester-m"},
						}
						if err := raw.PutPlan(ctx, tx, version, tasks, steps); err != nil {
							return err
						}
						passing = "m"
					}
					if err := raw.SetPassedHead(ctx, tx, key, 1, passing, passed); err != nil {
						return err
					}
					seeded, err := raw.Issue(ctx, tx, key)
					if err != nil {
						return err
					}
					if seeded == nil || seeded.Phase != phase.Merging || seeded.Merge.Merged() {
						return fmt.Errorf("%s stands as %s, want it merging with no merge", key, stands(seeded))
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("record the merging issues of both projects: %v", err)
			}
			snapshot := func(key string, revision int64, number int) dispatch.WorkflowSnapshot {
				return dispatch.WorkflowSnapshot{Issue: key, Project: claim.ProjectOfKey(key), Revision: revision, Open: true, Status: "in_progress", Labeled: true,
					Plan: &dispatch.WorkflowPlan{ID: "plan-" + key, Generation: 1, Source: "owner", Tasks: []dispatch.WorkflowTask{{ID: "default", Needs: []string{}}}},
					PullRequests: []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: number, Head: passed, Merge: strings.Repeat("d", 40),
						State: "merged", Base: "main", Protected: true}}}
			}
			ours, outside := snapshot(own, 9, 1), snapshot(theirs, 8, 6)
			outside.Tasks = []dispatch.WorkflowTaskSlot{{ID: "needed", Key: "needed", Attempt: attempt, TeamRun: run, ReadinessRevision: 8}}
			outside.Attempts = []dispatch.WorkflowAttempt{{ID: attempt, Task: "needed", TaskKey: "needed", TeamRun: run, TeamProject: "LEGION", TeamIssue: team,
				Current: true, Definition: dispatch.WorkflowTask{ID: "needed", Role: "implementer", Needs: []string{}}}}
			board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body any
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/v1/issues" && r.URL.Query().Get("project") == "LEGION":
					body = []map[string]any{{"key": own, "status": "in_progress", "labels": []string{dispatch.LegionLabel}, "last_seq": ours.Revision}}
				case outsideTaskRosterRequest(r, "LEGION"):
					body = map[string]any{"grants": []dispatch.OutsideTaskGrant{{Issue: theirs, Revision: outside.Revision, Task: "needed", Attempt: attempt,
						TeamRun: run, TeamIssue: team}}}
				case cutoverSnapshot(r, own):
					body = ours
				case cutoverSnapshot(r, theirs):
					body = outside
				default:
					t.Errorf("unexpected Dispatch request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				writeOutsideTaskTestJSON(t, w, body)
			}))
			t.Cleanup(board.Close)
			client := dispatch.New(board.URL, 1, board.Client().Transport)
			w := &workflowRuntime{bootStore: st, pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", projectID: "legion",
				log: quietLogger(), now: time.Now, issueReconcileWake: make(chan struct{}, 1)}
			w.engine = workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Linger: time.Hour, ProductionCheckBound: time.Hour, ProductionCheckRole: claim.RoleTester}, quietLogger(), w.workflowCore)
			applied := make(chan string, 4)
			queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
				err := w.applyTaskSnapshot(ctx, snapshot, client, nil)
				if err != nil {
					t.Errorf("apply the snapshot of %s: %v", snapshot.Issue, err)
				}
				applied <- snapshot.Issue
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			queue.prepare = w.prepareTaskWorkflow
			rostering, stop := context.WithCancel(ctx)
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				queue.runRoster(rostering)
			}()
			t.Cleanup(func() {
				stop()
				<-stopped
			})

			for read := 1; read <= 2; read++ {
				queue.requestRoster()
				var got []string
				for range 2 {
					got = append(got, testwait.ReceiveWithin(t, taskCutoverObservation, fmt.Sprintf("a snapshot of roster read %d", read),
						"the roster lists LEGION-301 and grants OTHER-1 to LEGION-302", applied))
				}
				if slices.Sort(got); !slices.Equal(got, []string{own, theirs}) {
					t.Fatalf("roster read %d applied the snapshots of %q, want %s and %s", read, got, own, theirs)
				}
				var mine, their *record.Issue
				var check *record.ProductionCheck
				var rows, takes int
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					if mine, err = raw.Issue(ctx, tx, own); err != nil {
						return err
					}
					if their, err = raw.Issue(ctx, tx, theirs); err != nil {
						return err
					}
					if check, err = raw.NewestProductionCheck(ctx, tx, theirs); err != nil {
						return err
					}
					if err := tx.QueryRow(ctx, `select count(*) from outbox where issue = $1`, theirs).Scan(&rows); err != nil {
						return err
					}
					return tx.QueryRow(ctx, `select count(*) from core_events e
						cross join lateral jsonb_array_elements(nullif(e.effects, 'null'::jsonb)) x(effect)
						where e.subject = $1 and x.effect #>> '{Workflow,Kind}' = 'take_merge'`, own).Scan(&takes)
				}); err != nil {
					t.Fatalf("read the records after roster read %d: %v", read, err)
				}
				if mine == nil || mine.Phase != phase.Verifying || takes != 1 {
					t.Fatalf("after roster read %d %s stands as %s with its merge taken %d times; want it in verifying with its merge taken once: Dispatch shows its protected merge at its passed head",
						read, own, stands(mine), takes)
				}
				if their == nil || their.Project != "OTHER" || their.Phase != phase.Merging || their.Status != "in_progress" || their.LingerUntil != nil || their.Merge.Merged() {
					t.Errorf("after roster read %d %s stands as %s, want OTHER's record merging with no merge and lingering nowhere, as OTHER's daemon left it", read, theirs, stands(their))
				}
				if check != nil {
					t.Errorf("after roster read %d %s's production check = %+v, want none: the issue is OTHER's", read, theirs, check)
				}
				if rows != 0 {
					t.Errorf("after roster read %d the outbox holds %d rows keyed %s, want none: OTHER's daemon runs every row of its issues", read, rows, theirs)
				}
			}
		})
	}
}

func acrossProjectsBasis() record.GateBasis {
	return record.GateBasis{Issue: "LEGION-1", ArtifactID: "artifact-legion-1", Version: 3, Approval: record.EventMark{Seq: 40, At: time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)},
		Approver: "user:alice", Serves: []string{"dispatch://LEGION-1/spec#b-r1@v3"}, Reason: "OTHR-2 delivers r1 of LEGION-1.", Session: "session-architect",
		RegisteredAt: time.Date(2026, 11, 20, 11, 0, 0, 0, time.UTC)}
}

func TestARestingRootOfAnotherProjectDoesNotHoldTheSignOff(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	raw := record.NewStore()
	engine := workflow.New(projectRecords{Store: raw, project: "LEGION"}, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	otherParent := "OTHR-1"
	putOutboxIssue(t, pool, raw, record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION", Title: "ancestor", Phase: phase.Accepting, Generation: 1,
		Status: "needs_review", DispatchStatus: "needs_review", Rank: "A", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	openTree(t, pool, "LEGION", "LEGION-1")
	putOutboxIssue(t, pool, raw, record.Issue{Key: "OTHR-2", Tree: "OTHR-2", Project: "OTHR", Title: "resting root", Parent: &otherParent, Phase: phase.Planning,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", HandedOver: true, Repo: "acme/gadgets", DefaultBranch: "main", GitHubRepo: "acme/gadgets"})
	openTree(t, pool, "OTHR", "OTHR-2")
	putOutboxGate(t, pool, raw, record.OpenOnBasis(record.DesignGate{Issue: "OTHR-2", ArtifactID: "artifact-othr-2", LatestVersion: 1}, acrossProjectsBasis()))

	judged := func() *intake.Refusal {
		t.Helper()
		var refusal *intake.Refusal
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			entry, err := openStepNow(ctx, tx, raw, "LEGION-1")
			if err != nil {
				return err
			}
			refusal, err = engine.SignOffRefusal(ctx, tx, intake.SignOff{Issue: "LEGION-1", By: architectTopicToken(t, "LEGION-1"), Generation: 1, Entry: entry})
			return err
		}); err != nil {
			t.Fatalf("judge the sign-off of LEGION-1: %v", err)
		}
		return refusal
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		gates, err := raw.GatesRestingOn(ctx, tx, "LEGION-1")
		if err == nil && (len(gates) != 1 || gates[0].Issue != "OTHR-2") {
			err = fmt.Errorf("the gates resting on LEGION-1 = %+v, want OTHR-2's", gates)
		}
		return err
	}); err != nil {
		t.Fatalf("premise: %v", err)
	}
	if refusal := judged(); refusal != nil {
		t.Fatalf("the sign-off of LEGION-1 while OTHR-2 rests on it = %+v, want it taken: a resting root holds no sign-off", refusal)
	}
}

func TestARegistrationOnAnAncestorAnotherProjectsDaemonRecordsAcceptedIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	raw := record.NewStore()
	engine := workflow.New(projectRecords{Store: raw, project: "OTHR"}, workflow.Config{Project: "OTHR", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	putOutboxIssue(t, pool, raw, record.Issue{Key: "LEGION-1", Tree: "LEGION-1", Project: "LEGION", Title: "ancestor", Phase: phase.Retro, Generation: 1,
		Status: "retro", DispatchStatus: "needs_review", Rank: "A", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	openTree(t, pool, "LEGION", "LEGION-1")
	putOutboxIssue(t, pool, raw, record.Issue{Key: "OTHR-2", Tree: "OTHR-2", Project: "OTHR", Title: "root", Phase: phase.Admitted, Generation: 1,
		Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true, Repo: "acme/gadgets", DefaultBranch: "main", GitHubRepo: "acme/gadgets"})
	openTree(t, pool, "OTHR", "OTHR-2")

	basis := acrossProjectsBasis()
	basis.RegisteredAt = time.Time{}
	result, err := intake.ApplyFact(ctx, pool, "api", "gate:OTHR-2:across", intake.GateRegistered{Issue: "OTHR-2", ArtifactID: "artifact-othr-2", Version: 1,
		DispatchVersion: 1, Since: record.EventMark{Seq: 5}, Basis: &basis, ViewOf: "LEGION-1"}, engine)
	if err != nil || result.Refusal == nil || result.Refusal.Code != "BASIS_ACCEPTED" || !strings.Contains(result.Refusal.Message, "LEGION-1") {
		t.Fatalf("OTHR-2's registration on LEGION-1, which LEGION's daemon records in retro = %+v, %v; want BASIS_ACCEPTED naming LEGION-1", result.Refusal, err)
	}
	var gates int
	if err := pool.QueryRow(ctx, "select count(*) from design_gates where issue = 'OTHR-2'").Scan(&gates); err != nil || gates != 0 {
		t.Fatalf("design gates of OTHR-2 after the refused registration = %d, %v; want none", gates, err)
	}
}
