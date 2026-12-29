package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	keptForgotten = 20261229143831
	criteriaRow   = "criteria artifact-criteria 7/8"
	specRow       = "spec artifact-spec 7/8"
)

func storageMigration(t *testing.T) (up, wayBack string) {
	t.Helper()
	file, err := os.ReadFile(os.Getenv("APPROVAL_STORAGE_MIGRATION"))
	if err != nil {
		t.Fatal(err)
	}
	var block []string
	for line := range strings.SplitSeq(string(file), "\n") {
		comment, isComment := strings.CutPrefix(line, "-- ")
		if isComment && (comment == "begin;" || len(block) > 0) {
			block = append(block, comment)
		}
	}
	return string(file), strings.Join(block, "\n")
}

func without(t *testing.T, block, from, to string) string {
	t.Helper()
	start := strings.Index(block, from)
	end := start + strings.Index(block[max(start, 0):], to)
	if start < 0 || end <= start {
		t.Fatalf("the way back does not hold %q before %q", from, to)
	}
	return block[:start] + block[end:]
}

type afterStorage struct {
	*publishedCatchUp
	before map[string]sentCatchUp
}

func newSharedRelease(t *testing.T) *publishedCatchUp {
	t.Helper()
	c := &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t)}
	c.gates(bothDesignSteps...)
	c.runner.gatedSteps = bothDesignSteps
	c.run(c.connect(), c.handler())
	return c
}

func leftByStorage(t *testing.T, state string) *afterStorage {
	t.Helper()
	c := &afterStorage{publishedCatchUp: newSharedRelease(t)}
	up, _ := storageMigration(t)
	if _, err := c.pool.Exec(t.Context(), up); err != nil {
		t.Fatalf("give the store the storage release's key: %v", err)
	}
	c.before = loadApprovalState(t, c.pool, state)
	c.row = record.OutboxRow{ID: c.before["criteria"].Row}
	return c
}

func (c *afterStorage) goesBack() {
	c.t.Helper()
	_, block := storageMigration(c.t)
	if _, err := c.pool.Exec(c.t.Context(), block); err != nil {
		c.t.Fatalf("the storage release's way back = %v, want it to run", err)
	}
}

func (c *afterStorage) goesBackUnguarded() {
	c.t.Helper()
	_, block := storageMigration(c.t)
	if _, err := c.pool.Exec(c.t.Context(), without(c.t, block, "do $way_back$", "alter table")); err != nil {
		c.t.Fatalf("the storage release's way back without its refusals = %v, want it to run", err)
	}
}

func (c *publishedCatchUp) refusesUnchanged(what, block string, names ...string) {
	c.t.Helper()
	state := func() []string {
		rows, err := c.pool.Query(c.t.Context(), `select 'approval ' || kept::text from readmitted_approvals kept
			union all select 'record ' || source || ' ' || event_id from processed_events
			union all select 'outbox ' || id || ' ' || payload::text from outbox
			union all select 'pending ' || delivery_id || ' ' || coalesce(kept_decisions::text, '') from pending_task_deliveries
			union all select 'version ' || version from schema_version
			union all select 'key ' || pg_get_constraintdef(oid) from pg_constraint where conrelid = 'readmitted_approvals'::regclass and contype = 'p' order by 1`)
		if err != nil {
			c.t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			c.t.Fatal(err)
		}
		return lines
	}
	before := state()
	_, err := c.pool.Exec(c.t.Context(), block)
	var refusal *pgconn.PgError
	if !errors.As(err, &refusal) || refusal.Code != "P0001" {
		c.t.Fatalf("%s = %v, want a refusal", what, err)
	}
	for _, name := range names {
		if !strings.Contains(refusal.Message, name) {
			c.t.Errorf("%s refuses with %q, want it to name %s", what, refusal.Message, name)
		}
	}
	if after := state(); !slices.Equal(after, before) {
		c.t.Fatalf("%s refused and left %q, want %q", what, after, before)
	}
}

func (c *publishedCatchUp) sharedWayBack() string {
	c.t.Helper()
	block, err := migrations.WayBack(keptForgotten)
	if err != nil {
		c.t.Fatal(err)
	}
	return block
}

func startsTask(kept string, at time.Time) supervise.Delivery {
	return supervise.Delivery{ID: "outbox:901", Task: "a person approved version 7", Generation: 2, QueuedAt: at, Kept: json.RawMessage(kept)}
}

func (c *publishedCatchUp) architect() supervise.Claim {
	return supervise.Claim{Token: storedArchitect(c.t, "INFRA-12"), Project: "infra", Tree: "INFRA-12", Issue: "INFRA-12", Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateReady, Session: "ses_infra_architect"}
}

func (c *publishedCatchUp) puts(task supervise.Delivery) {
	c.t.Helper()
	if _, err := c.sup.store.PutClaimAndDelivery(c.t.Context(), c.architect(), task); err != nil {
		c.t.Fatalf("write the architect's task: %v", err)
	}
}

func (c *publishedCatchUp) retires(task supervise.Delivery) {
	c.t.Helper()
	if _, err := c.sup.store.RetireDelivery(c.t.Context(), c.architect(), task.ID); err != nil {
		c.t.Fatalf("end the architect's task: %v", err)
	}
}

func (c *publishedCatchUp) staleGate(step record.DesignStep) {
	c.t.Helper()
	c.write("register the gate of the "+string(step), func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.records.PutGate(ctx, tx, record.DesignGate{Issue: "INFRA-12", Step: step, ArtifactID: "artifact-" + string(step), LatestVersion: 8,
			ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7}})
	})
}

func (c *publishedCatchUp) sendsWhatIsOwed() sentCatchUp {
	c.t.Helper()
	c.write("queue what the root is owed", func(ctx context.Context, tx pgx.Tx) error {
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
	})
	c.row = record.OutboxRow{}
	c.queuedOne()
	c.sends(notify.Published{}, nil)
	return c.sentAs()
}

func TestTheSharedRepairReleaseKeepsTheApprovalAfterTheStorageWayBack(t *testing.T) {
	const specTask = `{"step":"spec","artifact":"artifact-spec","approved":7,"latest":8}`
	t.Run("a catch-up and a start of this release, then its own way back", func(t *testing.T) {
		c := leftByStorage(t, "criteria-told-by-a-start")
		c.goesBack()
		c.approvalsAre("after the storage release's way back", specRow+" claimed")
		c.queuedOne()
		c.sends(notify.Published{}, nil)
		c.approvalsAre("once the spec's catch-up was told")
		spec := c.sentAs()
		c.refusesUnchanged("this release's way back once the spec was told", c.sharedWayBack(), "INFRA-12", "criteria", "spec", "admitted again")
		c.refusedByTheRecipient(spec, "first-of-the-spec")
		c.approvalsAre("once the spec's catch-up ended unread", specRow)
		task := startsTask(specTask, c.clock)
		c.puts(task)
		c.approvalsAre("while a start's task holds the spec", specRow+" held by "+task.ID)
		c.retires(task)
		c.approvalsAre("once that task ended with no turn", specRow)
		c.puts(task)
		task.ConfirmedAt = c.clock.Add(time.Minute)
		c.puts(task)
		c.approvalsAre("once the start's task was confirmed")
		c.retires(task)
		c.refusesUnchanged("this release's way back once a start told the spec", c.sharedWayBack(), "INFRA-12", "criteria", "spec", "admitted again")
	})
	t.Run("a re-admission of this release, then the roll forward", func(t *testing.T) {
		c := leftByStorage(t, "criteria-told-by-a-start")
		c.goesBack()
		c.staleGate(record.DesignStepSpec)
		c.readmit()
		c.approvalsAre("after this release admitted the root again", specRow)
		up, _ := storageMigration(t)
		if _, err := c.pool.Exec(t.Context(), up); err != nil {
			t.Fatalf("the roll forward = %v, want it to run", err)
		}
		c.approvalsAre("after the roll forward", specRow)
		var key, owed string
		if err := c.pool.QueryRow(t.Context(), `select (select pg_get_constraintdef(oid) from pg_constraint where conrelid = 'readmitted_approvals'::regclass and contype = 'p'),
			(select string_agg(event_id, ', ' order by event_id) from processed_events where source = 'kept-approval-owed')`).Scan(&key, &owed); err != nil {
			t.Fatal(err)
		}
		if key != "PRIMARY KEY (issue, step)" || owed != "INFRA-12 criteria 2, INFRA-12 spec 2, INFRA-12 spec 3" {
			t.Fatalf("after the roll forward the key is %q and the runs owed %q", key, owed)
		}
	})
	t.Run("a task and an approval that name no step and no document", func(t *testing.T) {
		c := leftByStorage(t, "a-task-names-the-criteria")
		const older = `{"approved":7,"latest":8}`
		if _, err := c.pool.Exec(t.Context(), "update readmitted_approvals set artifact = ''"); err != nil {
			t.Fatal(err)
		}
		if _, err := c.pool.Exec(t.Context(), "update pending_task_deliveries set kept_decisions = $1", older); err != nil {
			t.Fatal(err)
		}
		c.goesBack()
		task := startsTask(older, c.clock)
		task.ID = "outbox:900"
		c.puts(task)
		if got := approvalRowsOf(t, c.pool); len(got) != 1 || !strings.HasSuffix(got[0], " held by outbox:900") {
			t.Fatalf("the approvals while the older task holds = %q, want the one it names held", got)
		}
		task.ConfirmedAt = c.clock.Add(time.Minute)
		c.puts(task)
		c.approvalsAre("once the older task was confirmed")
	})
	t.Run("refused: the criteria's catch-up can still end unread beside the spec", func(t *testing.T) {
		c := leftByStorage(t, "criteria-told-spec-stored")
		_, block := storageMigration(t)
		c.refusesUnchanged("the storage release's way back", block, "INFRA-12", "criteria", "spec", c.before["criteria"].Key)
		c.goesBackUnguarded()
		c.refusedByTheRecipient(c.before["criteria"], "first-of-the-criteria")
		c.approvalsAre("without the refusal, once the criteria's catch-up ended unread: the criteria's is lost", specRow+" claimed")
	})
	t.Run("refused: both catch-ups can still end unread", func(t *testing.T) {
		c := leftByStorage(t, "both-told")
		_, block := storageMigration(t)
		c.refusesUnchanged("the storage release's way back", block, "INFRA-12", c.before["criteria"].Key, c.before["spec"].Key)
		c.goesBackUnguarded()
		c.refusedByTheRecipient(c.before["criteria"], "first-of-the-criteria")
		c.refusedByTheRecipient(c.before["spec"], "first-of-the-spec")
		c.approvalsAre("without the refusal, once both ended unread: the spec's is lost", criteriaRow)
	})
	t.Run("refused: a task names the criteria at the versions of the stored spec", func(t *testing.T) {
		c := leftByStorage(t, "a-task-names-the-criteria")
		_, block := storageMigration(t)
		c.refusesUnchanged("the storage release's way back", block, "INFRA-12", "criteria", "spec", "outbox:900")
		c.goesBackUnguarded()
		task := startsTask(`{"step":"criteria","artifact":"artifact-criteria","approved":7,"latest":8}`, c.clock)
		task.ID = "outbox:900"
		c.puts(task)
		c.approvalsAre("without the refusal, while the criteria's task waits: it holds the spec's", specRow+" held by "+task.ID)
		task.ConfirmedAt = c.clock.Add(time.Minute)
		c.puts(task)
		c.approvalsAre("without the refusal, once the criteria's task was confirmed: the spec's is lost")
	})
	t.Run("saved for the release before: the storage release's run, with no refusal for two owed steps", func(t *testing.T) {
		c := leftByStorage(t, "criteria-told-by-a-start")
		c.goesBack()
		c.queuedOne()
		c.sends(notify.Published{}, nil)
		block := without(t, c.sharedWayBack(), "  select string_agg(format('%s of %s', pair.steps", "end $way_back$;")
		if _, err := c.pool.Exec(t.Context(), block); err != nil {
			t.Fatalf("this release's way back without the refusal for two owed steps = %v, want it to run", err)
		}
		saveApprovalState(t, c.pool, "two-owed-steps", map[string]sentCatchUp{"criteria": c.before["criteria"], "spec": c.sentAs()})
	})
	t.Run("saved for the release before: a restoration across runs, with no refusal for it", func(t *testing.T) {
		c := newSharedRelease(t)
		c.root(phase.Implementing, "in_progress")
		c.staleGate(record.DesignStepCriteria)
		c.readmit()
		earlier := c.sendsWhatIsOwed()
		c.staleGate(record.DesignStepSpec)
		c.readmit()
		c.approvalsAre("after the second re-admission", specRow)
		spec := c.sendsWhatIsOwed()
		c.refusedByTheRecipient(earlier, "first-of-the-earlier-criteria")
		c.approvalsAre("once the earlier run's catch-up ended unread", criteriaRow)
		criteria := c.sendsWhatIsOwed()
		c.approvalsAre("once each approval was told")
		c.refusesUnchanged("this release's way back", c.sharedWayBack(), "INFRA-12", "criteria")
		block := without(t, c.sharedWayBack(), "  select string_agg(format('%s of %s', back.step", "  select string_agg(format('%s of %s', pair.steps")
		if _, err := c.pool.Exec(t.Context(), block); err != nil {
			t.Fatalf("this release's way back without the refusal for a restoration across runs = %v, want it to run", err)
		}
		saveApprovalState(t, c.pool, "restored-across-runs", map[string]sentCatchUp{"criteria": criteria, "spec": spec})
	})
}
