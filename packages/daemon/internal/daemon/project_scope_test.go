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
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestAnotherProjectsIssuesAreNotThisDaemonsToAdmit(t *testing.T) {
	t.Parallel()
	// sweep is the outbox's sweep interval in this test, short so that the wait for a sweep stays short.
	const sweep = 200 * time.Millisecond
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

	board := newLiveDispatch(t, cfg.Project)
	board.show(own, "todo")
	board.sequence(own, "m", 1)
	board.listing()
	var started atomic.Bool
	dispatchServer := httptest.NewServer(sharedScratchBroker().answersWhoami(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RequestURI(), other) {
			t.Errorf("the daemon asked Dispatch about another project's issue: %s %s", r.Method, r.URL.RequestURI())
		}
		board.ServeHTTP(w, r)
	})))
	// lanes follows the outbox's lane permits (outbox_lanes.go lanePermits). A lane asks for its permit when the
	// sweep wakes it, inside the sweep, and holds it from its grant to the end of its pass. marked is set when a
	// lane first lists the sweep marker (below); quiet is set when no lane holds a permit after that.
	var lanes struct {
		sync.Mutex
		marked, quiet bool
	}
	laneCount := func(held int) {
		lanes.Lock()
		defer lanes.Unlock()
		if held == 0 && lanes.marked {
			lanes.quiet = true
		}
	}
	hold := func(row record.OutboxRow) bool {
		if strings.HasPrefix(row.Issue, other+"-") {
			t.Errorf("the outbox took up row %d of another project's issue %s", row.ID, row.Issue)
			return true
		}
		if row.Issue == own && row.Kind == record.OutboxKindClaimRelease {
			lanes.Lock()
			lanes.marked = true
			lanes.Unlock()
			return true
		}
		if row.Issue != own || row.Kind != record.OutboxKindSupervise {
			return false
		}
		var request record.SuperviseRequest
		if json.Unmarshal(row.Payload, &request) == nil && request.StartsWork() {
			started.Store(true)
		}
		return true
	}
	t.Cleanup(dispatchServer.Close)
	cfg.DispatchURL = dispatchServer.URL
	github := newBranchGitHub(t, nil, branchCreated)
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- run(runCtx, cfg, quietLogger(), bootEnviron(cfg, overrides{
			listen:  heldListen,
			runtime: fakeRuntime(fake.NewRuntime(), &built{}).runtime, clock: stillClock{}, workflowTokens: &workflowTokenRecorder{},
			githubAPI: github.url, owedRest: testOwedPassRest, holdOutbox: hold, outboxSweep: sweep, outboxLaneCount: laneCount,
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

	testwait.Eventually(t, "Dispatch to show "+own+" in_progress after its admission check", func() bool {
		return board.statusOf(own) == "in_progress"
	})
	if !slices.ContainsFunc(board.writes(), func(write liveDispatchWrite) bool {
		return write.Issue == own && write.Status == "in_progress" && write.CheckAdmission
	}) {
		t.Errorf("Dispatch shows %s in_progress with no status write that checked its admission, want the move made by the admission check", own)
	}
	testwait.Eventually(t, "the outbox to take up the start of "+own, started.Load)
	// The sweep marker is a claim release of own, a lane that nothing in the daemon wakes in this test. The test
	// writes it to the store directly, so no lane takes it up until a sweep wakes the lanes of the unfinished rows.
	// That sweep wakes them in the order of their issue keys (record UnfinishedLanes), and the other project's
	// running root sorts before own: a lane that would take up the other project's row has asked for its permit
	// before the marker's lane starts. When no lane holds a permit after the marker was listed, every lane that
	// sweep woke has ended its pass.
	if running >= own {
		t.Fatalf("%s sorts after %s: the sweep would wake the marker's lane first", running, own)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		row, err := record.NewOutboxRow(own, record.ClaimRelease{}, time.Now().UTC())
		if err != nil {
			return err
		}
		return records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatalf("queue the sweep marker of %s: %v", own, err)
	}
	testwait.Eventually(t, "a sweep of the outbox to wake the lanes, and each lane it woke to end its pass", func() bool {
		lanes.Lock()
		defer lanes.Unlock()
		return lanes.quiet
	})
	var attempts int
	var failure string
	if err := st.Pool().QueryRow(ctx, `select attempts, last_error from outbox where issue = $1`, running).Scan(&attempts, &failure); err != nil {
		t.Fatalf("read the seeded outbox row of %s: %v", running, err)
	}
	if attempts != 0 || failure != "" {
		t.Errorf("the seeded outbox row of %s has %d attempt(s) and error %q, want it unsent: the row is another project's", running, attempts, failure)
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
	t.Run("EnqueueUnder", func(t *testing.T) {
		replace := func(id int64, issue string) (bool, error) {
			var queued bool
			err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				queued, err = records.EnqueueUnder(ctx, tx, id, mustOutboxRow(t, issue, record.MessagePost{Body: "the reason"}, now))
				return err
			})
			return queued, err
		}
		foreign := seed(t, status(t, "OTHERPROJECT-30", now))
		before := rowsOf(t, "OTHERPROJECT-30")
		if queued, err := replace(foreign.ID, "OTHERPROJECT-30"); queued || err != nil {
			t.Errorf("EnqueueUnder of a row keyed OTHERPROJECT-30 = %t, %v; want false and no error", queued, err)
		}
		refused(t, record.OutboxKindDispatchMessage, "OTHERPROJECT-30", before)
		queued, err := replace(foreign.ID, "LEGION-30")
		if after := rowsOf(t, "OTHERPROJECT-30"); queued || err != nil || !slices.Equal(after, before) {
			t.Errorf("EnqueueUnder of a reason keyed LEGION-30 under the row keyed OTHERPROJECT-30 = %t, %v with that row %q, want it as it stood, %q", queued, err, after, before)
		}
		own := seed(t, status(t, "LEGION-30", now))
		queued, err = replace(own.ID, "LEGION-30")
		if got := rowsOf(t, "LEGION-30"); err != nil || !queued || len(got) != 1 ||
			!strings.HasPrefix(got[0], fmt.Sprintf("%d %s ", own.ID, record.OutboxKindDispatchMessage)) {
			t.Errorf("EnqueueUnder of the project's own row %d keyed LEGION-30 = %t, %v with the rows %q, want the reason in its place", own.ID, queued, err, got)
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

// TestTheBootSweepLeavesAMergedIssueOfAnotherProjectWhereItStands boots the daemon over two merged issues, one of its
// own project and one of OTHER's, and no notice reaches the daemon after the boot.
//
// The pull request of the project's own issue merged while the daemon was down. The implementer's report names the
// commit it pushed and the pull request by GitHub's ids, and the pull request merged at that commit into the protected
// default branch, so Dispatch counts the implementation delivered at the merge commit and makes the production task
// of that merge ready (envoy workflowstore deriveAttempts and generatedInputs; issue_close.go closeProductionChecks).
// The daemon's record of the issue stops one revision before the merge. A configured production check runs for each
// merge (spec R13), and the daemon takes the facts it missed from Dispatch's current workflow (R53): the boot's first
// task roster pass takes the production task, and once Dispatch shows the granted attempt ready to launch, the daemon
// starts its tester at the merge commit.
//
// OTHER-1 is OTHER's merged issue, admitted in the same store. Each project has its own daemon, so the boot leaves
// OTHER-1 as OTHER's daemon left it and asks Dispatch nothing about it.
func TestTheBootSweepLeavesAMergedIssueOfAnotherProjectWhereItStands(t *testing.T) {
	t.Parallel()
	const (
		revision     = 9
		production   = "generated/production/1/implement"
		implemented  = "5d1f4c7e-8b2a-4e61-9c3d-0a7b6e2f1c48"
		checking     = "c2a6e9d4-1f3b-4a8c-b5e7-3d9f0a1c6b25"
		implementer  = "implementer-session-1"
		repositoryID = 70001
		pullID       = 81001
	)
	head, merge, base := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	r := newBusRig(t)
	ctx := t.Context()
	own := r.key(1)
	merging := func(project, key, repo string, number int) (record.Issue, record.PullRequest) {
		return record.Issue{Key: key, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: key, Project: project, Title: key,
				Phase: phase.Merging, Generation: 1, Status: "retro", Rank: key},
			record.PullRequest{State: record.PullRequestMerged, Issue: key, Repo: repo, Number: number, Branch: "legion/" + key,
				HeadSHA: fmt.Sprintf("h%d", number), Failing: []string{}}
	}
	theirIssue, theirPR := merging("OTHER", "OTHER-1", "acme/other", 6)

	root := r.rootAt(own, phase.Admitted)
	root.LastDispatchSeq = revision - 1
	r.seedRoot(root)
	r.board.sequence(own, root.Rank, revision)
	r.board.listing()
	r.seed("OTHER's merged issue and both admission slots", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, theirIssue, phase.Merging); err != nil {
			return err
		}
		if err := r.records.PutPullRequest(ctx, tx, theirPR); err != nil {
			return err
		}
		for index, key := range []string{own, theirIssue.Key} {
			if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: index, AdmittedAt: time.Now().UTC()}); err != nil {
				return err
			}
		}
		return nil
	})
	implementation, err := r.st.ReserveTaskTake(ctx, own, "implement", 2)
	if err != nil {
		t.Fatalf("reserve the take of %s's implementation: %v", own, err)
	}
	if err := r.st.RecordTaskTake(ctx, implementation, implemented); err != nil {
		t.Fatalf("record the take of %s's implementation: %v", own, err)
	}
	team := implementation.TeamRun

	// Dispatch recorded the merge at the revision after the daemon's record of the issue. The board keeps that event
	// in the issue's own log alone, as boot_check_state_snapshot_test.go does: no notice of it reaches the daemon.
	finalized, err := json.Marshal(map[string]any{"id": 9001, "seq": revision, "type": "pull_request.finalized", "issue_key": own,
		"payload": map[string]any{"repository": liveRepo, "number": 1, "state": "merged"}})
	if err != nil {
		t.Fatal(err)
	}
	r.board.logEvents(own, finalized)
	implement := dispatch.WorkflowTask{ID: "implement", Role: "implementer", Needs: []string{}, Merges: new(true)}
	plan := &dispatch.WorkflowPlan{ID: "selected-" + own, Generation: 1, Source: "owner", ProductionCheckRole: "tester",
		Tasks: []dispatch.WorkflowTask{implement}}
	ended := time.Now().UTC().Add(-time.Hour)
	delivered := dispatch.WorkflowAttempt{ID: implemented, Task: "implement", TaskKey: "implement", TeamRun: team,
		TeamProject: r.cfg.Project, PlanID: plan.ID, Definition: implement, Current: true, Decision: "pass", PassStands: true, Delivered: true,
		Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: implementer, EndedAt: &ended, ReportWriteRoute: report.DurableWriteRoute,
			Placement: &report.Placement{Workspace: "issue", PlaceKey: own, Repository: liveRepo, Revision: base}}},
		Report: &report.Receipt{ID: "implementation-result", Issue: own, Run: implemented, Launch: 1, Session: implementer,
			Status: report.Applied, Facts: report.Facts{Summary: "Work published", Commit: head, PullRequest: &report.ResultPullRequest{
				Repository: liveRepo, Number: 1, RepositoryID: repositoryID, PullID: pullID}}}}
	merged := dispatch.WorkflowPull{Repository: liveRepo, Number: 1, RepositoryID: repositoryID, PullID: pullID, Head: head,
		Merge: merge, State: "merged", Base: "main", BaseCommit: base, Protected: true}
	tester := dispatch.WorkflowTask{ID: production, Role: "tester", Type: "production", Needs: []string{}, Repository: liveRepo, PullRequest: 1}
	// workflow is Dispatch's workflow of own: the production task ready, or, once granted is set, its attempt checking
	// taken by the team run and ready to launch, at the revision of the take.
	workflow := func(granted bool) dispatch.WorkflowSnapshot {
		check := dispatch.WorkflowTaskSlot{ID: production, Key: production, Role: "tester", Serves: new("implement"),
			ReadinessRevision: revision, Ready: true}
		snapshot := dispatch.WorkflowSnapshot{
			Issue: own, Project: r.cfg.Project, Revision: revision, Repository: new(liveRepo), Open: true, Labeled: true, Status: "in_progress",
			Admission: dispatch.WorkflowAdmission{Eligible: true}, Plan: plan,
			Attempts: []dispatch.WorkflowAttempt{delivered}, PullRequests: []dispatch.WorkflowPull{merged},
		}
		if granted {
			snapshot.Revision = revision + 1
			check.Ready, check.LaunchReady, check.Attempt, check.TeamRun = false, true, checking, team
			snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: checking, Task: production, TaskKey: production,
				TeamRun: team, TeamProject: r.cfg.Project, PlanID: plan.ID, Definition: tester, Current: true,
				Inputs: []dispatch.WorkflowInput{{Attempt: implemented}}})
		}
		snapshot.Tasks = []dispatch.WorkflowTaskSlot{
			{ID: "implement", Key: "implement", Role: "implementer", TeamRun: team, Attempt: implemented, ReadinessRevision: 2,
				DeliveryReady: new(true)},
			check,
		}
		return snapshot
	}
	r.board.showWorkflow(own, workflow(false))
	takenEvent, err := json.Marshal(map[string]any{"id": 9002, "seq": revision + 1, "type": report.TaskChangedEvent, "issue_key": own,
		"actor": map[string]string{"kind": "session", "id": dispatch.DaemonSession(own)}, "payload": map[string]string{"task": production}})
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var takes []dispatch.TaskTake
	var bindings []report.Binding
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if strings.Contains(req.URL.RequestURI(), "OTHER") {
			t.Errorf("the daemon asked Dispatch about %s, another project's issue: %s %s", theirIssue.Key, req.Method, req.URL.RequestURI())
		}
		switch {
		case req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+own+"/tasks/"+production+"/take":
			var take dispatch.TaskTake
			if err := json.NewDecoder(req.Body).Decode(&take); err != nil {
				t.Errorf("decode the take of %s's production task: %v", own, err)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			mu.Lock()
			takes = append(takes, take)
			first := len(takes) == 1
			mu.Unlock()
			if first {
				// Dispatch records the take at the next revision and shows the granted attempt ready to launch.
				r.board.logEvents(own, takenEvent)
				r.board.sequence(own, root.Rank, revision+1)
				r.board.showWorkflow(own, workflow(true))
			}
			writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: production, Attempt: checking, TeamRun: take.TeamRun})
			return true
		case req.Method == http.MethodPut && req.URL.Path == "/api/v2/issues/"+own+"/runs/"+checking+"/launches/1":
			var binding report.Binding
			if err := json.NewDecoder(req.Body).Decode(&binding); err != nil {
				t.Errorf("decode the launch binding of %s's production attempt: %v", own, err)
				w.WriteHeader(http.StatusBadRequest)
				return true
			}
			mu.Lock()
			bindings = append(bindings, binding)
			mu.Unlock()
			// Dispatch places a production check at the merge commit of the pull request that delivered its source.
			writeOutsideTaskTestJSON(t, w, report.Confirmation{ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{
				Workspace: "issue", PlaceKey: own, Repository: liveRepo, Revision: merge, PullRequest: 1,
				RepositoryID: repositoryID, PullID: pullID}})
			return true
		case req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+own+"/close":
			// Dispatch keeps an issue open while the production check of its merge has no standing pass.
			answerRefusal(w, http.StatusConflict, "CLOSE_CHECK_PENDING", own+" stays open: its checks "+production+" have no standing pass.")
			return true
		}
		return false
	})

	r.boot()
	pass := testwait.Until(t, "the boot's first task roster pass to end", func() (map[string]any, bool) {
		lines := r.lines(bootPassLine, map[string]any{"project": r.cfg.Project})
		if len(lines) == 0 {
			return nil, false
		}
		return lines[0], true
	})
	mu.Lock()
	taken := slices.Clone(takes)
	mu.Unlock()
	if len(taken) == 0 {
		t.Fatalf("the boot's first task roster pass ended (%v failed reconciles) and took no production task of %s, want %s taken: "+
			"Dispatch's workflow shows the merge that happened while the daemon was down and its production check ready", pass["failedReconciles"], own, production)
	}
	if take := taken[0]; take.TeamRun != team || take.ReadinessRevision != revision || take.RequestID == "" {
		t.Errorf("the take of %s's production task = %+v, want team run %s at readiness revision %d, the workflow's", own, take, team, revision)
	}
	var spawn fake.Call
	testwait.Eventually(t, "the daemon to start the tester of "+own+"'s production attempt "+checking, func() bool {
		for _, call := range r.rt.CallsOf("Spawn") {
			if call.Spec.Issue == own && call.Spec.Role == claim.RoleTester {
				spawn = call
				return true
			}
		}
		return false
	})
	launch, found, err := r.st.LatestTaskLaunch(ctx, own, production, checking)
	if err != nil || !found || launch.Claim != spawn.Spec.Claim || launch.TeamRun != team {
		t.Errorf("the launch of %s's production attempt %s = %+v (found %t, error %v), want the started tester's claim %s in team run %s",
			own, checking, launch, found, err, spawn.Spec.Claim, team)
	}
	if spawn.Spec.ReviewHead != merge || spawn.Spec.ReviewBase != base {
		t.Errorf("the tester of %s's production check starts at %q over base %q, want the merge commit %s of %s#1 over %s",
			own, spawn.Spec.ReviewHead, spawn.Spec.ReviewBase, merge, liveRepo, base)
	}
	mu.Lock()
	confirmed := slices.Clone(bindings)
	mu.Unlock()
	if len(confirmed) == 0 || confirmed[0].TeamRun != team || confirmed[0].BindingID != launch.BindingID {
		t.Errorf("the daemon bound the launch of %s's production attempt as %+v, want team run %s and the launch's binding %s first",
			own, confirmed, team, launch.BindingID)
	}

	var theirs *record.Issue
	var check *record.ProductionCheck
	var rows int
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if theirs, err = r.records.Issue(ctx, tx, theirIssue.Key); err != nil {
			return err
		}
		if check, err = r.records.NewestProductionCheck(ctx, tx, theirIssue.Key); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select count(*) from outbox where issue = $1`, theirIssue.Key).Scan(&rows)
	}); err != nil {
		t.Fatalf("read the records after the boot: %v", err)
	}
	if theirs == nil || theirs.Project != "OTHER" || theirs.Phase != phase.Merging || theirs.Status != "retro" || theirs.LingerUntil != nil {
		t.Errorf("%s after the boot = %+v, want OTHER's record merging and lingering nowhere, as OTHER's daemon left it", theirIssue.Key, theirs)
	}
	if check != nil {
		t.Errorf("%s's production check after the boot = %+v, want none: the issue is OTHER's", theirIssue.Key, check)
	}
	if rows != 0 {
		t.Errorf("the boot queued %d outbox rows keyed %s, want none: OTHER's daemon runs every row of its issues", rows, theirIssue.Key)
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
