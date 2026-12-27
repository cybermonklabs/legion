package store

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestEveryVersionOfTheOldReleaseIsEmbeddedInOrder(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	if missing := versionsNotEmbedded(sOldVersions, all); len(missing) != 0 {
		t.Errorf("the old release's versions %v are not embedded in this build", missing)
	}
	if !slices.IsSorted(sOldVersions) || len(slices.Compact(slices.Clone(sOldVersions))) != len(sOldVersions) {
		t.Error("the old release's versions are not sorted, or name one version twice")
	}
	if missing := versionsNotEmbedded(append(slices.Clone(sOldVersions), 29991231235959), all); !slices.Equal(missing, []int{29991231235959}) {
		t.Errorf("a version no file holds is reported as %v, want it named", missing)
	}
}

func versionsNotEmbedded(versions []int, all []migrations.Migration) []int {
	var missing []int
	for _, version := range versions {
		if !slices.ContainsFunc(all, func(migration migrations.Migration) bool { return migration.Version == version }) {
			missing = append(missing, version)
		}
	}
	return missing
}

type preservedOutcome int

const (
	preservedGone preservedOutcome = iota
	preservedRewritten
	preservedKept
)

type preservedRows struct {
	name      string
	version   int
	statement string
	relation  string
	counted   []string
	controls  []string
	outcome   preservedOutcome
	original  bool
}

var preservedRowKeys = map[string]string{
	"outbox":                                 "r.id::text",
	"claims":                                 "r.token",
	"pending_task_deliveries":                "r.claim_token",
	"issues":                                 "r.key",
	"plan_tasks":                             "jsonb_build_array(r.issue, r.generation, r.task)::text",
	"issue_holds":                            "r.issue",
	"root_asks":                              "jsonb_build_array(r.issue, r.ask)::text",
	"processed_events":                       "jsonb_build_array(r.source, r.event_id)::text",
	"branch_refusals":                        "jsonb_build_array(r.issue, r.generation)::text",
	"close_comments":                         "r.key",
	"issue_releases":                         "jsonb_build_array(r.project, r.issue)::text",
	"pod_replacements":                       "jsonb_build_array(r.project, r.operation)::text",
	"pod_resumes":                            "r.id::text",
	"pod_wake_backstops":                     "r.id::text",
	"listener_reports":                       "r.project",
	"pod_release_give_ups":                   "r.id::text",
	"project_pause_pod_holds":                "r.id::text",
	"pod_holds":                              "r.id::text",
	"project_releases":                       "r.id::text",
	"claims_release_stopped_from_suspension": "r.token",
	"issue_release_worker_sessions":          "jsonb_build_array(r.issue_release_id, r.claim)::text",
	"pod_releases":                           "r.id::text",
}

const (
	operatorStopped   = "legion-legion-legion-101-implementer"
	controllerStopped = "legion-legion-legion-101-tester"
	daemonStopped     = "legion-legion-legion-101-reviewer"
	releaseStopped    = "legion-legion-legion-101-planner"
	idleReleased      = "legion-legion-legion-131-implementer"
	idleClaim         = "legion-legion-legion-121-implementer"
	staleExitSource   = "legion-legion-legion-122-implementer"
	stopMarked        = "legion-legion-legion-141-implementer"
	retiredUnmarked   = "legion-legion-legion-142-implementer"
	launchUncertain   = "legion-legion-legion-151-implementer"
	launchingClaim    = "legion-legion-legion-151-tester"
	queuedClaim       = "legion-legion-legion-125-implementer"
	idleReleaseLegion = `["legion", "LEGION-131"]`
	committedRelease  = `["legion", "LEGION-132"]`
	recordedRelease   = `["legion", "LEGION-134"]`
	closeCommentKey   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	obsoleteHolds     = 20261223231252
	daemonTaskWrites  = 20261224031636
	taskPreparation   = 20261224031758
	idleRelease       = 20261225235258
	suspension        = 20261225235259
	backstopWakes     = 20261225235300
	claimSuspension   = 20261225235301
	stopRuleMarks     = 20261225235303
	claimsOver        = 20261225235304
	claimsReleaseStop = 20261225235306
	providerNotices   = 20261225235355
	unownedRelease    = 20261225235356
)

var preservedStatements = []preservedRows{
	{name: "231252:485-512 a queued start of a held merge the loop rewrites, and no start it leaves as it was",
		version: obsoleteHolds, statement: "231252:485-512", relation: "outbox",
		counted: []string{"2001"}, controls: []string{"2002", "2003"}, outcome: preservedRewritten},
	{name: "231252:543-545 every task it releases, a person's hold among them, and no task of a done issue",
		version: obsoleteHolds, statement: "231252:543-545", relation: "plan_tasks",
		counted:  []string{`["LEGION-111", 1, "a"]`, `["LEGION-112", 1, "a"]`, `["LEGION-114", 1, "a"]`, `["LEGION-941", 1, "a"]`, `["LEGION-942", 1, "a"]`},
		controls: []string{`["LEGION-113", 1, "a"]`, `["LEGION-122", 1, "a"]`}, outcome: preservedRewritten},
	{name: "231252:582-587 every issue it moves, an escalated hold among them",
		version: obsoleteHolds, statement: "231252:582-587", relation: "issues",
		counted:  []string{"LEGION-111", "LEGION-112", "LEGION-114", "LEGION-941", "LEGION-942"},
		controls: []string{"LEGION-113", "LEGION-101"}, outcome: preservedRewritten},
	{name: "231252:543-587 the hold record of an issue a person's hold stops",
		version: obsoleteHolds, statement: "231252:543-587", relation: "issue_holds",
		counted: []string{"LEGION-111"}, controls: []string{"LEGION-101"}, outcome: preservedKept},
	{name: "231252:543-587 the open ask of an issue a person's hold stops",
		version: obsoleteHolds, statement: "231252:543-587", relation: "root_asks",
		counted: []string{`["LEGION-111", "ask-111"]`}, controls: []string{`["LEGION-111", "ask-110"]`}, outcome: preservedKept},
	{name: "231252:591 a queued hold notice it deletes",
		version: obsoleteHolds, statement: "231252:591", relation: "outbox",
		counted: []string{"2011"}, controls: []string{"2012"}, outcome: preservedGone},
	{name: "231252:595 a mark of a worker lost under a plan's hold",
		version: obsoleteHolds, statement: "231252:595", relation: "processed_events",
		counted: []string{`["sinks-held-worker-lost", "lost-1"]`}, controls: []string{`["dispatch", "kept-1"]`}, outcome: preservedGone},
	{name: "031636:76-77 an ancestry read it retags, with its heads",
		version: daemonTaskWrites, statement: "031636:76-77", relation: "outbox",
		counted: []string{"3001"}, controls: []string{"3002", "3004"}, outcome: preservedRewritten},
	{name: "031636:88-92 the preparation of an implementation task and of no task",
		version: daemonTaskWrites, statement: "031636:88-92", relation: "outbox",
		counted: []string{"3002", "3003"}, controls: []string{"3001", "3004", "3005", "3006"}, outcome: preservedGone},
	{name: "031636:94-95 each git write and its notices",
		version: daemonTaskWrites, statement: "031636:94-95", relation: "outbox",
		counted: []string{"3011", "3012", "3013", "3014", "3015"}, controls: []string{"3016"}, outcome: preservedGone},
	{name: "031636:97 every branch refusal",
		version: daemonTaskWrites, statement: "031636:97", relation: "branch_refusals",
		counted: []string{`["LEGION-101", 1]`}, outcome: preservedGone},
	{name: "031636:98 every close comment, an attempted one among them",
		version: daemonTaskWrites, statement: "031636:98", relation: "close_comments",
		counted: []string{closeCommentKey}, outcome: preservedGone},
	{name: "031758:45 every preparation row left",
		version: taskPreparation, statement: "031758:45", relation: "outbox",
		counted: []string{"3004", "3005", "3006"}, controls: []string{"3001"}, outcome: preservedGone},
	{name: "258:155-159 the rows of an uncommitted idle release, and not a row of another kind in its range",
		version: idleRelease, statement: "258:155-159", relation: "outbox",
		counted: []string{"1001", "1002", "1003"}, controls: []string{"1004", "1021", "1022", "1023"}, outcome: preservedGone},
	{name: "258:160 a start it strips of its release resume",
		version: idleRelease, statement: "258:160", relation: "outbox",
		counted: []string{"1010"}, controls: []string{"2003"}, outcome: preservedRewritten},
	{name: "258:178 a claim an idle release stopped, as the old release wrote it",
		version: idleRelease, statement: "258:178", relation: "claims",
		counted: []string{idleReleased}, controls: []string{daemonStopped, operatorStopped}, outcome: preservedRewritten, original: true},
	{name: "258:183 the role stop of a committed release, and not one 155-159 deleted",
		version: idleRelease, statement: "258:183", relation: "outbox",
		counted: []string{"1022"}, controls: []string{"1002"}, outcome: preservedGone},
	{name: "258:184 a workspace check it strips of its all-heads read",
		version: idleRelease, statement: "258:184", relation: "outbox",
		counted: []string{"1021"}, controls: []string{"1001", "1031"}, outcome: preservedRewritten},
	{name: "258:185 a teardown it strips of its read scope",
		version: idleRelease, statement: "258:185", relation: "outbox",
		counted: []string{"1023"}, controls: []string{"1003", "1032"}, outcome: preservedRewritten},
	{name: "258:186-187 the mark of an uncommitted idle release",
		version: idleRelease, statement: "258:186-187", relation: "issue_releases",
		counted: []string{idleReleaseLegion}, controls: []string{committedRelease, recordedRelease}, outcome: preservedGone},
	{name: "258:189 a mark whose dropped columns hold a wake and claims",
		version: idleRelease, statement: "258:189", relation: "issue_releases",
		counted: []string{committedRelease}, controls: []string{recordedRelease, idleReleaseLegion}, outcome: preservedRewritten},
	{name: "258:190 a replacement a pause holds",
		version: idleRelease, statement: "258:190", relation: "pod_replacements",
		counted: []string{`["legion", "replace-1"]`}, controls: []string{`["legion", "replace-2"]`}, outcome: preservedRewritten},
	{name: "258:192 an open wake of a released pod",
		version: idleRelease, statement: "258:192", relation: "pod_resumes",
		counted: []string{"1"}, controls: []string{"2"}, outcome: preservedGone},
	{name: "258:194 an unfired backstop",
		version: idleRelease, statement: "258:194", relation: "pod_wake_backstops",
		counted: []string{"1"}, controls: []string{"2"}, outcome: preservedGone},
	{name: "258:195 every listener report",
		version: idleRelease, statement: "258:195", relation: "listener_reports",
		counted: []string{"legion"}, outcome: preservedGone},
	{name: "258:196 every release give-up",
		version: idleRelease, statement: "258:196", relation: "pod_release_give_ups",
		counted: []string{"1"}, outcome: preservedGone},
	{name: "258:197 an open pause pod hold",
		version: idleRelease, statement: "258:197", relation: "project_pause_pod_holds",
		counted: []string{"1"}, controls: []string{"2"}, outcome: preservedGone},
	{name: "259:33 claims an operator and the controller stopped, as the old release wrote them",
		version: suspension, statement: "259:33", relation: "claims",
		counted: []string{operatorStopped, controllerStopped}, controls: []string{idleReleased, daemonStopped}, outcome: preservedRewritten, original: true},
	{name: "259:38 an operator-suspended pod hold",
		version: suspension, statement: "259:38", relation: "pod_holds",
		counted: []string{"1"}, controls: []string{"2"}, outcome: preservedGone},
	{name: "259:40 a claim whose dropped stop time is set",
		version: suspension, statement: "259:40", relation: "claims",
		counted: []string{operatorStopped}, controls: []string{controllerStopped}, outcome: preservedRewritten, original: true},
	{name: "300:18 a queued backstop wake",
		version: backstopWakes, statement: "300:18", relation: "outbox",
		counted: []string{"1050"}, controls: []string{"1051"}, outcome: preservedGone},
	{name: "301:52 every suspended claim, whatever stopped it",
		version: claimSuspension, statement: "301:52", relation: "claims",
		counted:  []string{operatorStopped, releaseStopped, daemonStopped, controllerStopped, idleReleased},
		controls: []string{idleClaim, stopMarked}, outcome: preservedRewritten, original: true},
	{name: "301:52 every pending delivery of a suspended claim, one that kept its phase task among them",
		version: claimSuspension, statement: "301:52", relation: "pending_task_deliveries",
		counted: []string{operatorStopped}, controls: []string{idleClaim, stopMarked}, outcome: preservedKept, original: true},
	{name: "301:53 a queued suspend it renames",
		version: claimSuspension, statement: "301:53", relation: "outbox",
		counted: []string{"1060"}, controls: []string{"2003"}, outcome: preservedRewritten},
	{name: "301:54 a start it strips of its exit wake",
		version: claimSuspension, statement: "301:54", relation: "outbox",
		counted: []string{"1061"}, controls: []string{"2003"}, outcome: preservedRewritten},
	{name: "301:55 every claim with a suspension source, a stale one among them",
		version: claimSuspension, statement: "301:55", relation: "claims",
		counted:  []string{operatorStopped, releaseStopped, daemonStopped, controllerStopped, staleExitSource, idleReleased},
		controls: []string{idleClaim}, outcome: preservedRewritten, original: true},
	{name: "301:56 a claim a step's preparation suspended",
		version: claimSuspension, statement: "301:56", relation: "claims",
		counted: []string{operatorStopped}, controls: []string{controllerStopped}, outcome: preservedRewritten, original: true},
	{name: "303:23 a claim an operator's stop retired, with its mark",
		version: stopRuleMarks, statement: "303:23", relation: "claims",
		counted: []string{stopMarked}, controls: []string{retiredUnmarked}, outcome: preservedRewritten, original: true},
	{name: "303:23 the pending delivery of a stop-marked claim",
		version: stopRuleMarks, statement: "303:23", relation: "pending_task_deliveries",
		counted: []string{stopMarked}, controls: []string{retiredUnmarked}, outcome: preservedKept, original: true},
	{name: "303:24 every queued start of a stop-marked claim's issue, one the stop outlived among them, with its write mark",
		version: stopRuleMarks, statement: "303:24", relation: "outbox",
		counted: []string{"1070"}, controls: []string{"1071"}, outcome: preservedRewritten},
	{name: "304:93 every retired claim",
		version: claimsOver, statement: "304:93", relation: "claims",
		counted: []string{stopMarked, retiredUnmarked}, controls: []string{queuedClaim}, outcome: preservedRewritten, original: true},
	{name: "304:94 a launch_uncertain claim with its locator",
		version: claimsOver, statement: "304:94", relation: "claims",
		counted: []string{launchUncertain}, controls: []string{launchingClaim}, outcome: preservedRewritten, original: true},
	{name: "304:94 the pending delivery of a launch_uncertain claim",
		version: claimsOver, statement: "304:94", relation: "pending_task_deliveries",
		counted: []string{launchUncertain}, controls: []string{launchingClaim}, outcome: preservedKept, original: true},
	{name: "306:31-37 every project release",
		version: claimsReleaseStop, statement: "306:31-37", relation: "project_releases",
		counted: []string{"1"}, outcome: preservedKept},
	{name: "306:35 every token of a claim a project release stopped",
		version: claimsReleaseStop, statement: "306:35", relation: "claims_release_stopped_from_suspension",
		counted: []string{releaseStopped}, outcome: preservedGone},
	{name: "355:19 a queued controller notice of provider errors, and not the architect's",
		version: providerNotices, statement: "355:19", relation: "outbox",
		counted: []string{"1080"}, controls: []string{"1081"}, outcome: preservedGone},
	{name: "356:89 every teardown left, one 258:185 rewrote among them",
		version: unownedRelease, statement: "356:89", relation: "outbox",
		counted: []string{"1023", "1032"}, controls: []string{"1031"}, outcome: preservedGone},
	{name: "356:90-92 every workspace check left, and not a close check",
		version: unownedRelease, statement: "356:90-92", relation: "outbox",
		counted: []string{"1021", "1031"}, controls: []string{"1040"}, outcome: preservedGone},
	{name: "356:94 every kept session of a release",
		version: unownedRelease, statement: "356:94", relation: "issue_release_worker_sessions",
		counted: []string{`[3, "legion-legion-legion-134-implementer"]`}, outcome: preservedGone},
	{name: "356:95 every released pod's record",
		version: unownedRelease, statement: "356:95", relation: "pod_releases",
		counted: []string{"1"}, outcome: preservedGone},
	{name: "356:96 every release mark left",
		version: unownedRelease, statement: "356:96", relation: "issue_releases",
		counted: []string{committedRelease, recordedRelease}, outcome: preservedGone},
}

type preservationVariant struct {
	name  string
	steps func() conversionSteps
	files bool
	alter string
	check func(t *testing.T, failures preservationFailures)
}

type preservationFailures map[string][]string

func (f preservationFailures) add(name, kind, detail string) {
	f[name] = append(f[name], kind+": "+detail)
}

func (f preservationFailures) has(name, kind string) bool {
	return slices.ContainsFunc(f[name], func(failure string) bool { return strings.HasPrefix(failure, kind+": ") })
}

const (
	preservedMissing = "missing"
	preservedImage   = "image"
	preservedExtra   = "extra"
	preservedEffect  = "effect"
	preservedSeed    = "seed"
)

const (
	insertedObsoleteHoldStarts = "231252 the starts it inserts, and no point row or row that stood before"
	insertedIdleReleaseStarts  = "258:161-177 the starts it inserts, and no row that stood before"
	archivedPreparation        = "031758 its own archive of every preparation row"
	joinWaitingTasks           = "031758 each task whose saved start waited for its join, and no task that did not wait or waited for another attempt"
	writeMarkSequence          = "303:25 the last value of the write mark sequence"
)

var preservedExtras = []string{insertedObsoleteHoldStarts, insertedIdleReleaseStarts, archivedPreparation, joinWaitingTasks, writeMarkSequence}

func TestTheConversionKeepsTheRowsEachDestructiveStatementTakesBeforeItsFileRuns(t *testing.T) {
	t.Parallel()
	template := preservationTemplate(t)
	weaker := func() conversionSteps {
		captures := slices.Clone(rowCaptures)
		for i := range captures {
			captures[i].where = "true"
		}
		return preservationStepsOf(captures)
	}
	variants := []preservationVariant{
		{name: "the captures", steps: preservationSteps, files: true, check: func(t *testing.T, failures preservationFailures) {
			for name, found := range failures {
				t.Errorf("%s: %s", name, strings.Join(found, "; "))
			}
		}},
		{name: "control: no capture", steps: func() conversionSteps { return conversionSteps{} }, files: true,
			check: func(t *testing.T, failures preservationFailures) {
				for _, rows := range preservedStatements {
					wantFailure(t, failures, rows.name, preservedMissing)
				}
				for _, name := range preservedExtras {
					wantFailure(t, failures, name, preservedMissing)
				}
			}},
		{name: "control: every row of each relation", steps: weaker, files: true, check: func(t *testing.T, failures preservationFailures) {
			for _, rows := range preservedStatements {
				if len(rows.controls) != 0 {
					wantFailure(t, failures, rows.name, preservedExtra)
				}
			}
		}},
		{name: "control: an image changed after its capture", steps: preservationSteps, files: true,
			alter: `update upgrade_captured_rows set row_image = row_image || '{"changed": true}';
				update upgrade_captured_values set value = jsonb_set(value, '{last_value}', to_jsonb((value->>'last_value')::bigint + 1))`,
			check: func(t *testing.T, failures preservationFailures) {
				for _, rows := range preservedStatements {
					wantFailure(t, failures, rows.name, preservedImage)
				}
				wantFailure(t, failures, writeMarkSequence, preservedImage)
			}},
		{name: "control: no file runs", steps: func() conversionSteps { return conversionSteps{before: preservationSteps().before} }, files: false, check: func(t *testing.T, failures preservationFailures) {
			for _, rows := range preservedStatements {
				if rows.outcome != preservedKept && !failures.has(rows.name, preservedSeed) {
					wantFailure(t, failures, rows.name, preservedEffect)
				}
			}
			wantFailure(t, failures, "306:35 every token of a claim a project release stopped", preservedSeed)
			wantFailure(t, failures, insertedObsoleteHoldStarts, preservedEffect)
			wantFailure(t, failures, insertedIdleReleaseStarts, preservedEffect)
		}},
	}
	clones := make([]string, len(variants))
	for i := range variants {
		clones[i] = cloneDatabase(t, template)
	}
	for i, variant := range variants {
		t.Run(variant.name, func(t *testing.T) {
			t.Parallel()
			variant.check(t, runPreservation(t, clones[i], variant))
		})
	}
}

func wantFailure(t *testing.T, failures preservationFailures, name, kind string) {
	t.Helper()
	if !failures.has(name, kind) {
		t.Errorf("%s: no %s failure, want one; found %q", name, kind, failures[name])
	}
}

func preservationTemplate(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	dsn := emptyDatabase(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the template database: %v", err)
	}
	defer st.Close()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	old := slices.DeleteFunc(slices.Clone(all), func(migration migrations.Migration) bool {
		return !slices.Contains(sOldVersions, migration.Version)
	})
	if applied, err := st.pool.pg.Migrate(ctx, old); err != nil || applied != len(sOldVersions) {
		t.Fatalf("migrate to the old release's %d versions: applied %d: %v", len(sOldVersions), applied, err)
	}
	if _, err := st.Pool().Exec(ctx, preservationSeed, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("seed the rows each destructive statement takes: %v", err)
	}
	return dsn
}

func cloneDatabase(t *testing.T, template string) string {
	t.Helper()
	ctx := t.Context()
	base, err := url.Parse(template)
	if err != nil {
		t.Fatalf("parse the template's address: %v", err)
	}
	adminURL := *base
	adminURL.Path = "/postgres"
	admin, err := pgxpool.New(ctx, adminURL.String())
	if err != nil {
		t.Fatalf("connect to the admin database: %v", err)
	}
	t.Cleanup(admin.Close)
	name := "legion_store_test_" + randomSuffix(t)
	if _, err := admin.Exec(ctx, "create database "+name+" template "+strings.TrimPrefix(base.Path, "/")+" strategy file_copy"); err != nil {
		t.Fatalf("clone %s from the template: %v", name, err)
	}
	t.Cleanup(func() {
		dropContext, cancel := testwait.TeardownContext(t)
		defer cancel()
		if err := testdb.Drop(dropContext, admin, name); err != nil {
			t.Errorf("drop %s: %v", name, err)
		}
	})
	clone := *base
	clone.Path = "/" + name
	return clone.String()
}

func runPreservation(t *testing.T, dsn string, variant preservationVariant) preservationFailures {
	t.Helper()
	ctx := t.Context()
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the cloned database: %v", err)
	}
	defer st.Close()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	recorded := make(map[int]bool, len(sOldVersions))
	for _, version := range sOldVersions {
		recorded[version] = true
	}
	pending, unknown := conversionRecognises(recorded, all)
	if len(unknown) != 0 || len(pending) == 0 {
		t.Fatalf("the old release's versions leave %d pending and %v unknown", len(pending), unknown)
	}
	session, err := st.pool.pg.Session(ctx)
	if err != nil {
		t.Fatalf("take a session: %v", err)
	}
	defer session.Release(ctx)
	steps := variant.steps()
	failures := preservationFailures{}
	err = session.Migrate(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
		c := &upgradeConversion{project: "LEGION", recorded: recorded, pending: pending}
		if err := tx.QueryRow(ctx, "select gen_random_uuid()::text").Scan(&c.id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, preservationCaptureTables); err != nil {
			return fmt.Errorf("create the capture tables: %w", err)
		}
		images := map[string]map[string]string{}
		for _, rows := range preservedStatements {
			if rows.original {
				images[rows.name] = preservedImages(ctx, t, tx, rows, failures)
			}
		}
		var sequence [2]string
		for _, migration := range pending {
			for _, rows := range preservedStatements {
				if !rows.original && rows.version == migration.Version {
					images[rows.name] = preservedImages(ctx, t, tx, rows, failures)
				}
			}
			if migration.Version == stopRuleMarks {
				if err := tx.QueryRow(ctx, "select last_value::text, is_called::text from outbox_write_mark_seq").Scan(&sequence[0], &sequence[1]); err != nil {
					return err
				}
			}
			if steps.before != nil {
				if err := steps.before(ctx, tx, c, migration.Version); err != nil {
					return fmt.Errorf("capture before %s: %w", migration.Name, err)
				}
			}
			if variant.files {
				if migration.Version == migrations.RetainedTaskHistory {
					if _, err := tx.Exec(ctx, "select set_config('legion.migrating_project', $1, true)", c.project); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(ctx, migration.SQL); err != nil {
					return fmt.Errorf("apply %s: %w", migration.Name, err)
				}
			}
			if _, err := tx.Exec(ctx, "insert into schema_version (version) values ($1::bigint)", migration.Version); err != nil {
				return err
			}
			if steps.after != nil {
				if err := steps.after(ctx, tx, c, migration.Version); err != nil {
					return fmt.Errorf("record after %s: %w", migration.Name, err)
				}
			}
			for _, rows := range preservedStatements {
				if rows.version == migration.Version {
					checkPreservedOutcome(ctx, t, tx, rows, images[rows.name], failures)
				}
			}
		}
		if variant.alter != "" {
			if _, err := tx.Exec(ctx, variant.alter); err != nil {
				return err
			}
		}
		for _, rows := range preservedStatements {
			checkPreservedCapture(ctx, t, tx, c.id, rows, images[rows.name], failures)
		}
		checkPreservedExtras(ctx, t, tx, c.id, sequence, failures)
		return nil
	})
	if err != nil {
		t.Fatalf("run the conversion's files with their captures: %v", err)
	}
	return failures
}

func preservedImages(ctx context.Context, t *testing.T, tx *pg.MigrationTx, rows preservedRows, failures preservationFailures) map[string]string {
	t.Helper()
	images := map[string]string{}
	var exists bool
	if err := tx.QueryRow(ctx, "select to_regclass($1) is not null", rows.relation).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		failures.add(rows.name, preservedSeed, rows.relation+" does not stand before its statement")
		return images
	}
	for _, key := range append(slices.Clone(rows.counted), rows.controls...) {
		var image string
		err := tx.QueryRow(ctx, "select to_jsonb(r)::text from "+rows.relation+" r where "+preservedRowKeys[rows.relation]+" = $1", key).Scan(&image)
		if err != nil {
			failures.add(rows.name, preservedSeed, fmt.Sprintf("row %s does not stand before its statement: %v", key, err))
			continue
		}
		images[key] = image
	}
	return images
}

func checkPreservedOutcome(ctx context.Context, t *testing.T, tx *pg.MigrationTx, rows preservedRows, images map[string]string, failures preservationFailures) {
	t.Helper()
	var exists bool
	if err := tx.QueryRow(ctx, "select to_regclass($1) is not null", rows.relation).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	for _, key := range rows.counted {
		var now *string
		if exists {
			err := tx.QueryRow(ctx, "select to_jsonb(r)::text from "+rows.relation+" r where "+preservedRowKeys[rows.relation]+" = $1", key).Scan(&now)
			if err != nil && err != pgx.ErrNoRows {
				t.Fatal(err)
			}
		}
		switch {
		case rows.outcome == preservedGone && now != nil:
			failures.add(rows.name, preservedEffect, fmt.Sprintf("row %s still stands after its file", key))
		case rows.outcome == preservedRewritten && (now == nil || *now == images[key]):
			failures.add(rows.name, preservedEffect, fmt.Sprintf("row %s is not rewritten by its file", key))
		case rows.outcome == preservedKept && now == nil:
			failures.add(rows.name, preservedEffect, fmt.Sprintf("row %s is gone after its file", key))
		}
	}
}

func checkPreservedCapture(ctx context.Context, t *testing.T, tx *pg.MigrationTx, conversion string, rows preservedRows, images map[string]string, failures preservationFailures) {
	t.Helper()
	captured := map[string]string{}
	query, err := tx.Query(ctx, `select row_key, row_image::text from upgrade_captured_rows
		where conversion_id = $1::uuid and version = $2 and statement = $3 and relation = $4`, conversion, rows.version, rows.statement, rows.relation)
	if err != nil {
		t.Fatal(err)
	}
	for query.Next() {
		var key, image string
		if err := query.Scan(&key, &image); err != nil {
			t.Fatal(err)
		}
		captured[key] = image
	}
	if err := query.Err(); err != nil {
		t.Fatal(err)
	}
	for _, key := range rows.counted {
		image, ok := captured[key]
		switch {
		case !ok:
			failures.add(rows.name, preservedMissing, fmt.Sprintf("row %s is not captured", key))
		case image != images[key]:
			failures.add(rows.name, preservedImage, fmt.Sprintf("row %s is captured as %s, want its whole row before its statement, %s", key, image, images[key]))
		}
	}
	for key := range captured {
		if !slices.Contains(rows.counted, key) {
			failures.add(rows.name, preservedExtra, fmt.Sprintf("row %s is captured, but its statement does not take it", key))
		}
	}
}

func checkPreservedExtras(ctx context.Context, t *testing.T, tx *pg.MigrationTx, conversion string, sequence [2]string, failures preservationFailures) {
	t.Helper()
	recorded := func(version int, relation string) []string {
		rows, err := tx.Query(ctx, `select row_key from upgrade_inserted_rows where conversion_id = $1::uuid and version = $2 and relation = $3
			order by row_key`, conversion, version, relation)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return keys
	}
	inserted := func(name string, version int, start string) {
		var id string
		switch err := tx.QueryRow(ctx, start).Scan(&id); {
		case err == pgx.ErrNoRows:
			failures.add(name, preservedEffect, "its file inserted no such start")
		case err != nil:
			t.Fatal(err)
		}
		keys := recorded(version, "outbox")
		if id != "" && !slices.Contains(keys, id) {
			failures.add(name, preservedMissing, fmt.Sprintf("row %s is not recorded as inserted", id))
		}
		for _, key := range keys {
			if key != id {
				failures.add(name, preservedExtra, fmt.Sprintf("row %s is recorded as inserted", key))
			}
		}
	}
	inserted(insertedObsoleteHoldStarts, obsoleteHolds,
		`select id::text from outbox where issue = 'LEGION-941' and kind = 'supervise' and payload->>'role' = 'merger'`)
	inserted(insertedIdleReleaseStarts, idleRelease,
		`select id::text from outbox where issue = 'LEGION-131' and kind = 'supervise' and payload->>'op' = 'start'`)

	archived := recorded(taskPreparation, "task_branch_rows_removed")
	if want := []string{"3004", "3005", "3006"}; !slices.Equal(archived, want) {
		kind := preservedExtra
		if len(archived) < len(want) {
			kind = preservedMissing
		}
		failures.add(archivedPreparation, kind, fmt.Sprintf("the archive rows recorded are %v, want %v", archived, want))
	}

	rows, err := tx.Query(ctx, `select jsonb_build_array(issue, generation, task, archived_row)::text from upgrade_join_wait_tasks
		where conversion_id = $1::uuid order by issue, task`, conversion)
	if err != nil {
		t.Fatal(err)
	}
	waits, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{`["LEGION-124", 1, "a", 3004]`}; !slices.Equal(waits, want) {
		kind := preservedExtra
		if !slices.Contains(waits, want[0]) {
			kind = preservedMissing
		}
		failures.add(joinWaitingTasks, kind, fmt.Sprintf("the join-waiting tasks recorded are %v, want %v", waits, want))
	}

	var last, called string
	err = tx.QueryRow(ctx, `select value->>'last_value', value->>'is_called' from upgrade_captured_values
		where conversion_id = $1::uuid and version = $2 and name = 'outbox_write_mark_seq'`, conversion, stopRuleMarks).Scan(&last, &called)
	switch {
	case err == pgx.ErrNoRows:
		failures.add(writeMarkSequence, preservedMissing, "the sequence's last value is not captured")
	case err != nil:
		t.Fatal(err)
	case [2]string{last, called} != sequence:
		failures.add(writeMarkSequence, preservedImage, fmt.Sprintf("the sequence is captured at %s (called %s), want %s (called %s)", last, called, sequence[0], sequence[1]))
	}
}

const preservationCaptureTables = `
create table if not exists upgrade_captured_rows (
	conversion_id uuid not null,
	version bigint not null,
	statement text not null,
	relation text not null,
	row_key text not null,
	row_image jsonb not null,
	primary key (conversion_id, version, statement, relation, row_key)
);
create table if not exists upgrade_inserted_rows (
	conversion_id uuid not null,
	version bigint not null,
	relation text not null,
	row_key text not null,
	primary key (conversion_id, version, relation, row_key)
);
create table if not exists upgrade_captured_values (
	conversion_id uuid not null,
	version bigint not null,
	name text not null,
	value jsonb not null,
	primary key (conversion_id, version, name)
);
create table if not exists upgrade_archived_rows (
	conversion_id uuid not null,
	relation text not null,
	row_key text not null,
	reason text not null check (reason in ('superseded', 'cancelled', 'not_delivered', 'spent', 'no_authority')),
	row_image jsonb not null,
	primary key (conversion_id, relation, row_key)
);
create table if not exists upgrade_join_wait_tasks (
	conversion_id uuid not null,
	issue text not null,
	generation bigint not null,
	task text not null,
	archived_row bigint not null,
	primary key (conversion_id, issue, generation, task)
);`

const preservationSeed = `
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo, default_branch)
select 'LEGION-' || n, 'LEGION-' || n, 'LEGION', 'issue ' || n, 'implementing', 1, 'in_progress', 'R' || n, 1,
  'acme/widgets', 'acme/widgets', 'main'
from unnest(array[101, 112, 114, 121, 122, 123, 124, 125, 126, 131, 132, 133, 134, 141, 142, 151]) n;
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, held_from, hold_reason,
  repo, github_repo, default_branch)
values ('LEGION-111', 'LEGION-111', 'LEGION', 'an escalated hold', 'held', 1, 'in_progress', 'R111', 1, 'implementing', 'escalated',
  'acme/widgets', 'acme/widgets', 'main');
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, issue_state, repo, github_repo, default_branch)
values ('LEGION-113', 'LEGION-113', 'LEGION', 'a done issue', 'done', 1, 'done', 'R113', 1, 'done', 'acme/widgets', 'acme/widgets', 'main');
insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, held_from, repo, github_repo, default_branch)
select 'LEGION-' || n, 'LEGION-' || n, 'LEGION', 'a held merge', 'held', 1, 'in_progress', 'R' || n, 1, 'merging',
  'acme/widgets', 'acme/widgets', 'main'
from unnest(array[941, 942]) n;
insert into issue_holds (issue, held_at) values ('LEGION-111', '2026-12-20T09:00:00Z'), ('LEGION-101', '2026-12-20T09:00:00Z');
insert into root_asks (issue, ask, kind, artifact, open, seq, waiting_on, waiting_on_seq, closed_by, closed_seq)
values ('LEGION-111', 'ask-111', 'question', 'spec', true, 3, 'human', 3, null, 0),
  ('LEGION-111', 'ask-110', 'question', 'spec', false, 1, null, 0, 'person', 2);
insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
select key, 1, 1, 'owner', 'plan-' || lower(key), 'legion-legion-' || lower(key) || '-architect', '2026-12-19T06:00:00Z'
from issues where key in ('LEGION-111', 'LEGION-112', 'LEGION-113', 'LEGION-114', 'LEGION-122', 'LEGION-124', 'LEGION-125',
  'LEGION-126', 'LEGION-941', 'LEGION-942');
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, hold_reason, running_kind, position, branch)
values ('LEGION-111', 1, 'a', 1, 'Make it.', 'held', 'escalated', '', 0, ''),
  ('LEGION-112', 1, 'a', 1, 'Make it.', 'held', '', '', 0, ''),
  ('LEGION-113', 1, 'a', 1, 'Make it.', 'held', '', '', 0, ''),
  ('LEGION-114', 1, 'a', 1, 'Make it.', 'held', 'children', '', 0, ''),
  ('LEGION-122', 1, 'a', 1, 'Make it.', 'waiting', '', '', 0, ''),
  ('LEGION-941', 1, 'a', 1, 'Make the change.', 'held', '', 'merge', 0, 'legion/LEGION-941'),
  ('LEGION-942', 1, 'a', 1, 'Make the change.', 'held', '', 'merge', 0, 'legion/LEGION-942');
insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, step_wait, step_wait_since, join_attempt)
values ('LEGION-124', 1, 'a', 1, 'Check it.', 'running', 'step', 1, 'join', '2026-12-20T09:00:00Z', 2),
  ('LEGION-125', 1, 'a', 1, 'Check it.', 'running', 'step', 1, '', null, 0),
  ('LEGION-126', 1, 'a', 1, 'Check it.', 'running', 'step', 1, 'join', '2026-12-20T09:00:00Z', 2);
insert into plan_steps (issue, generation, task, position, role, type, agent)
values ('LEGION-122', 1, 'a', 1, 'implementer', 'implementation', 'implementer'),
  ('LEGION-124', 1, 'a', 1, 'tester', 'testing', 'tester'),
  ('LEGION-125', 1, 'a', 1, 'tester', 'testing', 'tester'),
  ('LEGION-126', 1, 'a', 1, 'tester', 'testing', 'tester'),
  ('LEGION-941', 1, 'a', 1, 'implementer', 'implementation', 'implementer'),
  ('LEGION-941', 1, 'a', 2, 'reviewer', 'review', 'reviewer'),
  ('LEGION-942', 1, 'a', 1, 'implementer', 'implementation', 'implementer'),
  ('LEGION-942', 1, 'a', 2, 'reviewer', 'review', 'reviewer');
insert into step_starts (issue, task, kind, place, starts, claim, run, generation, entry, branch, role, entry_task, started_at, pr_repo, pr_number)
select key, 'a', 'merge', 0, 1, 'legion-legion-' || lower(key) || '-merger', 'open', 1, 3, 'legion/' || key, 'merger', 'Merge it.',
  '2026-12-20T08:00:00Z', 'acme/widgets', substr(key, 8)::integer
from issues where key in ('LEGION-941', 'LEGION-942');
insert into pull_requests (issue, repo, number, branch, head_sha, head_updated_at, failing, fix_attempts, blocked_attempts, check_runs,
  generation, snapshot, head_counted, state)
select key, 'acme/widgets', substr(key, 8)::integer, 'legion/' || key, '0123456789abcdef', '2026-12-20T08:00:00Z', '[]', 0, 0, '[]', 1,
  '', '', 'open'
from issues where key in ('LEGION-941', 'LEGION-942');
insert into core_obligation_tables (core, project, state)
values ('workflow', 'LEGION', '{"Table":{"Entries":[{"ID":{"Kind":"step","Subject":"LEGION-942/a/4/merger/3","Episode":5}}],
  "Highest":[{"Kind":"step","Subject":"LEGION-942/a/4/merger/3","Episode":5}],"LastEffect":10},"Issues":null}');
insert into core_live_obligations (core, project, issue, generation, kind, subject, episode)
values ('workflow', 'LEGION', 'LEGION-942', 1, 'step', 'LEGION-942/a/4/merger/3', 5);
insert into core_effects (core, subject, id, kind, effect)
values ('workflow', 'LEGION-942', 5, 'owe_entry', '{"Part":"workflow","Issue":"LEGION-942","Workflow":{"ID":5,"Kind":"owe_entry",
  "Owe":{"Claim":"legion-legion-legion-942-merger","Role":"merger","Task":"a","Place":4,"Phase":"merging","Entry":3}}}');
insert into processed_events (source, event_id) values ('sinks-held-worker-lost', 'lost-1'), ('dispatch', 'kept-1');

insert into claims (token, project, tree, issue, role, generation, state, suspended_by, step_suspended, stopped_at, retired_at_write_mark,
  session, session_file, locator, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
select token, 'legion', issue, issue, role, 1, state, source, step, stopped::timestamptz, mark, 'ses_' || token, 'ses_' || token || '.jsonl',
  case when state in ('suspended', 'launch_uncertain', 'idle') then jsonb_build_object('runtime', 'tmux', 'claim', token, 'incarnation', '1:2') end,
  0, 0, 0, 0
from (values
  ('legion-legion-legion-101-implementer', 'LEGION-101', 'implementer', 'suspended', 'operator', true, '2026-12-20T07:00:00Z', 0),
  ('legion-legion-legion-101-tester', 'LEGION-101', 'tester', 'suspended', 'controller', false, null, 0),
  ('legion-legion-legion-101-reviewer', 'LEGION-101', 'reviewer', 'suspended', 'daemon', false, null, 0),
  ('legion-legion-legion-101-planner', 'LEGION-101', 'planner', 'suspended', 'project_release', false, null, 0),
  ('legion-legion-legion-131-implementer', 'LEGION-131', 'implementer', 'suspended', 'released', false, null, 0),
  ('legion-legion-legion-121-implementer', 'LEGION-121', 'implementer', 'idle', '', false, null, 0),
  ('legion-legion-legion-122-implementer', 'LEGION-122', 'implementer', 'idle', 'exit', false, null, 0),
  ('legion-legion-legion-141-implementer', 'LEGION-141', 'implementer', 'retired', '', false, null, 50),
  ('legion-legion-legion-142-implementer', 'LEGION-142', 'implementer', 'retired', '', false, null, 0),
  ('legion-legion-legion-151-implementer', 'LEGION-151', 'implementer', 'launch_uncertain', '', false, null, 0),
  ('legion-legion-legion-151-tester', 'LEGION-151', 'tester', 'launching', '', false, null, 0),
  ('legion-legion-legion-125-implementer', 'LEGION-125', 'implementer', 'queued', '', false, null, 0))
  seed(token, issue, role, state, source, step, stopped, mark);
insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at, phase, generation, entry)
select token, 'delivery-' || token, 'Continue the work.', '2026-12-20T07:00:00Z', 'implementing', 1, 2
from claims where token in ('legion-legion-legion-101-implementer', 'legion-legion-legion-121-implementer',
  'legion-legion-legion-141-implementer', 'legion-legion-legion-142-implementer', 'legion-legion-legion-151-implementer',
  'legion-legion-legion-151-tester');

insert into project_pauses (project, began_at, by_kind, by_session, reason)
values ('LEGION', '2026-12-20T06:00:00Z', 'operator', '', 'hold the project for a move');
insert into issue_releases (project, issue, generation, first_row, boundary_row, last_row, started_row, role, kind, committed, teardown,
  suspended, wake_row)
values ('legion', 'LEGION-131', 1, 1001, 1002, 1004, 0, 'implementer', 'idle', false, '', '{legion-legion-legion-131-implementer}', 0),
  ('legion', 'LEGION-132', 1, 1021, 1022, 1023, 0, 'implementer', 'idle', true, 'reached', '{legion-legion-legion-132-implementer}', 1024),
  ('legion', 'LEGION-134', 1, 1031, 1031, 1032, 0, 'implementer', 'idle', true, 'reached', '{}', 0);
insert into pod_releases (project, issue, generation, roles, at, issue_release_id, claims)
select 'legion', issue, 1, 'implementer', '2026-12-20T08:00:00Z', id, 'legion-legion-legion-134-implementer'
from issue_releases where issue = 'LEGION-134';
insert into issue_release_worker_sessions (issue_release_id, claim, role, session)
select id, 'legion-legion-legion-134-implementer', 'implementer', 'ses_134' from issue_releases where issue = 'LEGION-134';
insert into pod_replacements (project, operation, issue, pod_uid, takes, target_uid, record, pause_hold_id)
values ('legion', 'replace-1', 'LEGION-101', 'uid-1', 'pod', 'uid-2', '{}', 7),
  ('legion', 'replace-2', 'LEGION-121', 'uid-3', 'pod', 'uid-4', '{}', null);
insert into pod_resumes (project, issue, role, kind, at, clock_at, claim, closed_at)
values ('legion', 'LEGION-101', 'implementer', 'release', '2026-12-20T08:00:00Z', '2026-12-20T08:00:00Z', 'legion-legion-legion-101-implementer', null),
  ('legion', 'LEGION-121', 'implementer', 'release', '2026-12-20T08:00:00Z', '2026-12-20T08:00:00Z', 'legion-legion-legion-121-implementer',
    '2026-12-20T08:30:00Z');
insert into pod_wake_backstops (project, issue, role, release_id, due_at, fired, claim)
values ('legion', 'LEGION-101', 'implementer', 3, '2026-12-20T10:00:00Z', false, 'legion-legion-legion-101-implementer'),
  ('legion', 'LEGION-121', 'implementer', 4, '2026-12-20T07:00:00Z', true, 'legion-legion-legion-121-implementer');
insert into listener_reports (project, ready_at) values ('legion', '2026-12-20T08:00:00Z');
insert into pod_release_give_ups (project, issue, issue_release_id, at) values ('legion', 'LEGION-101', 999, '2026-12-20T08:00:00Z');
insert into project_pause_pod_holds (pause_id, project, issue, held_at, ended_at, ended_why)
select id, 'LEGION', 'LEGION-101', '2026-12-20T06:00:00Z'::timestamptz, null::timestamptz, null from project_pauses
union all
select id, 'LEGION', 'LEGION-121', '2026-12-20T06:00:00Z'::timestamptz, '2026-12-20T06:30:00Z'::timestamptz, 'resumed' from project_pauses;
insert into pod_holds (project, issue, reason, first_at, at)
values ('legion', 'LEGION-101', 'unowned_operator_suspended', '2026-12-20T08:00:00Z', '2026-12-20T08:00:00Z'),
  ('legion', 'LEGION-121', 'unowned', '2026-12-20T08:00:00Z', '2026-12-20T08:00:00Z');
insert into project_releases (project, started_at, bound_at) values ('legion', '2026-12-20T05:00:00Z', '2026-12-20T05:30:00Z');
insert into branch_refusals (issue, generation, row_id, branch_write, kind, reason, refused_at)
values ('LEGION-101', 1, 3011, 'create', 'issue_branch', 'the base moved', '2026-12-20T08:00:00Z');
insert into close_comments (key, issue, repo, number, body_digest, marker, attempted_at, posted_at)
values (repeat('a', 64), 'LEGION-101', 'acme/widgets', 7, repeat('b', 64), repeat('c', 16), '2026-12-20T08:00:00Z', null);

insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
  (1001, 'issue_bundle', 'LEGION-131', '{"tree":"LEGION-131","generation":1,"role":"implementer","allHeads":true}', 0, now(), ''),
  (1002, 'supervise', 'LEGION-131', '{"op":"release","tree":"LEGION-131","role":"implementer","generation":1}', 0, now(), ''),
  (1003, 'issue_release', 'LEGION-131', '{"tree":"LEGION-131","generation":1,"readScope":"allHeads"}', 0, now(), ''),
  (1004, 'notice', 'LEGION-131', '{"kind":"phase-finished","role":"implementer"}', 0, now(), ''),
  (1010, 'supervise', 'LEGION-133', '{"op":"start","tree":"LEGION-133","role":"implementer","generation":1,"task":"Continue.","releaseResume":true}', 0, now(), ''),
  (1021, 'issue_bundle', 'LEGION-132', '{"tree":"LEGION-132","generation":1,"role":"implementer","allHeads":true}', 0, now(), ''),
  (1022, 'supervise', 'LEGION-132', '{"op":"release","tree":"LEGION-132","role":"implementer","generation":1}', 1, now(), ''),
  (1023, 'issue_release', 'LEGION-132', '{"tree":"LEGION-132","generation":1,"readScope":"allHeads","readConfirmed":true}', 1, now(), ''),
  (1031, 'issue_bundle', 'LEGION-134', '{"tree":"LEGION-134","generation":1,"role":"implementer"}', 0, now(), ''),
  (1032, 'issue_release', 'LEGION-134', '{"tree":"LEGION-134","generation":1}', 0, now(), ''),
  (1040, 'issue_bundle', 'LEGION-101', '{"tree":"LEGION-101","generation":1,"close":true}', 0, now(), ''),
  (1050, 'supervise', 'LEGION-101', '{"op":"start","tree":"LEGION-101","role":"implementer","generation":1,"wakeKind":"backstop","wakeDetail":"due"}', 0, now(), ''),
  (1051, 'supervise', 'LEGION-121', '{"op":"start","tree":"LEGION-121","role":"implementer","generation":1,"wakeKind":"message"}', 0, now(), ''),
  (1060, 'supervise', 'LEGION-101', '{"op":"suspend","tree":"LEGION-101","role":"tester","generation":1}', 2, now(), ''),
  (1061, 'supervise', 'LEGION-112', '{"op":"start","tree":"LEGION-112","role":"architect","generation":1,"exitWake":true}', 0, now(), ''),
  (1070, 'supervise', 'LEGION-141', '{"op":"start","tree":"LEGION-141","role":"implementer","generation":1,"task":"Continue."}', 0, now(), ''),
  (1071, 'supervise', 'LEGION-142', '{"op":"start","tree":"LEGION-142","role":"implementer","generation":1,"task":"Continue."}', 0, now(), ''),
  (1080, 'controller_notice', 'LEGION-101', '{"kind":"provider-errors","claim":"legion-legion-legion-101-implementer"}', 0, now(), ''),
  (1081, 'notice', 'LEGION-101', '{"kind":"provider-errors","claim":"legion-legion-legion-101-implementer"}', 0, now(), ''),
  (2001, 'supervise', 'LEGION-942', '{"op":"start","tree":"LEGION-942","role":"merger","generation":1,"entry":3,"phase":"merging","task":"Merge it.","planTask":"a"}', 1, now(), ''),
  (2002, 'supervise', 'LEGION-942', '{"op":"start","tree":"LEGION-942","role":"tester","generation":1,"phase":"testing","task":"Test it."}', 0, now(), ''),
  (2003, 'supervise', 'LEGION-125', '{"op":"start","tree":"LEGION-125","role":"implementer","generation":1,"task":"Continue."}', 0, now(), ''),
  (2011, 'notice', 'LEGION-101', '{"kind":"resting-root"}', 0, now(), ''),
  (2012, 'notice', 'LEGION-101', '{"kind":"held","reason":"escalated"}', 0, now(), ''),
  (3001, 'task_branch', 'LEGION-121', '{"generation":1,"task":"a","attempt":1,"readAttestations":true,"heads":{"b":"0123abc"}}', 0, now(), ''),
  (3002, 'task_branch', 'LEGION-122', '{"generation":1,"task":"a","attempt":1}', 0, now(), ''),
  (3003, 'task_branch', 'LEGION-123', '{"generation":1,"task":"zz","attempt":1}', 0, now(), ''),
  (3004, 'task_branch', 'LEGION-124', '{"generation":1,"task":"a","attempt":2}', 0, now(), ''),
  (3005, 'task_branch', 'LEGION-125', '{"generation":1,"task":"a","attempt":0}', 0, now(), ''),
  (3006, 'task_branch', 'LEGION-126', '{"generation":1,"task":"a","attempt":1}', 0, now(), ''),
  (3011, 'issue_branch', 'LEGION-101', '{"generation":1}', 0, now(), ''),
  (3012, 'task_pull_requests_close', 'LEGION-101', '{"generation":1}', 0, now(), ''),
  (3013, 'task_copy_remove', 'LEGION-101', '{"generation":1}', 0, now(), ''),
  (3014, 'notice', 'LEGION-101', '{"kind":"branch-refused"}', 0, now(), ''),
  (3015, 'controller_notice', 'LEGION-101', '{"kind":"task-join-failed"}', 0, now(), ''),
  (3016, 'notice', 'LEGION-101', '{"kind":"phase-finished"}', 0, now(), '');
select setval(pg_get_serial_sequence('outbox', 'id'), (select max(id) from outbox));`
