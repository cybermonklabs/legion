// The roll every release-one row runs (twobuild_release_one_test.go, and
// twobuild_release_one_moved_test.go in dispatch_twobuild_same_test): the pinned base build
// release 1 serves beside (openReleaseOneBaseBuild), this tree's stamped server, one database the
// base migrated first and seeded through its own API (releaseOneLane), one NATS server, the
// listener stand-in both builds deliver through (twobuild_release_one_harness_test.go), and the
// reads of the shared database the rows judge by. It carries no build tag, so both inners hold it.

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// releaseOneArmMigration is the mirror's arm (f-migrations (M6)): a database migrated through it
// holds every trigger and function of release 1 and none of the copy's migrations.
const releaseOneArmMigration = 20261224170109

// openReleaseOneBaseBuild reads the base build DISPATCH_RELEASE_ONE_BASE_BUILD names, and fails the
// test before any server starts when its COMMIT is another commit than RELEASE_ONE_BASE_COMMIT
// (releaseOneRelease).
func openReleaseOneBaseBuild(t *testing.T) previousBuild {
	t.Helper()
	return openPinnedBuild(t, releaseOneBaseBuildVariable, releaseOneRelease, dispatchBuild, "release-one-base", "RELEASE_ONE_BASE_COMMIT")
}

// releaseOneTemplateRowsVariable names, comma-separated, the rows a target runs over release one's
// templates (releaseOneTemplates) made before its tests (makeReleaseOneTemplates), so no row's case
// pays for the base's migration, first boot and seed or for this tree's migrate step. A target that
// names none, as each single-row target of release one, makes them in its row's own case, so that
// case's base migrates and boots on an empty database.
const releaseOneTemplateRowsVariable = "DISPATCH_RELEASE_ONE_TEMPLATE_ROWS"

// releaseOneTemplates are the databases a roll clones. alone is one the base build migrated from
// empty, booted on and seeded through its own API (seedThroughTheEarlierBuild, and
// seedReleaseOnePosts, which leaves deliveries owed), for a row that writes through the base before
// release 1's migrations run. migrated is alone after current, this tree's server, ran its migrate
// step over it, as a rollout does. alone's key names the base's pin; migrated's also names current's
// stamp, which the step records as the release build a step-on process of current needs before it is
// ready (readiness.Check), and this tree's migration set, so a template is made again when any of
// them moves.
func releaseOneTemplates(t *testing.T, build previousBuild, current twoBuildExecutable) (alone, migrated storetest.Built) {
	t.Helper()
	migrations, err := store.MigrationsDigest()
	if err != nil {
		t.Fatalf("digest this tree's migration set: %v", err)
	}
	key := "release one's base alone at " + build.commit
	alone = storetest.Built{Key: key, From: storetest.Template1, Build: func(ctx context.Context, url string) error {
		bootAndSeedReleaseOneBase(t, url, build)
		return forgetReleaseOneTemplateProcesses(ctx, url)
	}}
	migrated = storetest.Built{Key: key + ", migrated by " + current.stamp + " over the migration set " + migrations, From: &alone,
		Build: func(ctx context.Context, url string) error {
			runReleaseOneMigrateStep(t, url, current)
			return forgetReleaseOneTemplateProcesses(ctx, url)
		}}
	return alone, migrated
}

// bootAndSeedReleaseOneBase has the base build migrate the empty database url and boot on it, and
// seeds it through that process.
func bootAndSeedReleaseOneBase(t *testing.T, url string, build previousBuild) {
	t.Helper()
	// The base's broadcast route reads each target from the listener's registry before it writes,
	// so the seed's boot has a listener that knows every session and refuses every send.
	seedListener := startReleaseOneListener(t, nil, releaseOneSeedSender)
	seedListener.failSends(func(string, string) bool { return true })
	phaseStarted := time.Now()
	runLaneSteps(t, url, func(t *testing.T, base *dispatchProcess, url string) {
		t.Logf("phase=base migration and first boot elapsed=%s", time.Since(phaseStarted))
		seedStarted := time.Now()
		seedThroughTheEarlierBuild(t, base, url)
		seedReleaseOnePosts(t, base)
		t.Logf("phase=base seed elapsed=%s", time.Since(seedStarted))
		phaseStarted = time.Now()
	}, map[string]string{"ENVOY_URL": seedListener.fronts[releaseOneSeedSender]}, []laneStep{{build.executable(), "boot"}})
	t.Logf("phase=base shutdown elapsed=%s", time.Since(phaseStarted))
}

// runReleaseOneMigrateStep runs current's migrate step on url, which the base alone booted on, and
// records it as the lane's second step, as runLaneSteps records a step.
func runReleaseOneMigrateStep(t *testing.T, url string, current twoBuildExecutable) {
	t.Helper()
	started := time.Now()
	database, err := store.Open(testwait.Context(t), url)
	if err != nil {
		t.Fatalf("open the template to migrate: %v", err)
	}
	defer database.Pool.Close()
	page := lanePage(t)
	commit := requireLaneMigrate(t, database, page, startLaneMigrate(t, current, url, page))
	migrateSQL(t, database, `insert into twobuild_harness.lane_steps values (2, $1, 'migrate')`, commit)
	t.Logf("phase=head migration elapsed=%s", time.Since(started))
}

// forgetReleaseOneTemplateProcesses deletes, once no process runs on url, what the template's
// processes left of themselves: their registrations (server_processes and each table of a
// process's own, server_process_*), the duties they held (duty_holds), the periods their leased
// loops served (duty_passes) and the mark of an earlier build's arrival their registrations stamped
// (owner_lock_legacy_mark). A row's first process of either build then starts as on a database no
// process has served: no registration is live in its heartbeat window, and each leased loop makes
// its first pass at its start, where a served period would have it wait a full interval (30 s for
// the block index).
func forgetReleaseOneTemplateProcesses(ctx context.Context, url string) error {
	config, err := store.ConnConfig(url)
	if err != nil {
		return err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `select tablename from pg_tables where schemaname = 'public' and tablename like 'server\_process\_%' order by tablename`)
	if err != nil {
		return err
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, table := range append(tables, "server_processes", "duty_holds", "duty_passes", "owner_lock_legacy_mark") {
		if _, err := conn.Exec(ctx, "delete from "+pgx.Identifier{"public", table}.Sanitize()); err != nil {
			return fmt.Errorf("delete the template processes' rows of %s: %w", table, err)
		}
	}
	return nil
}

// releaseOneLane is the roll's database: a clone of release one's migrated template, or of alone
// where migrated is false.
func releaseOneLane(t *testing.T, build previousBuild, current twoBuildExecutable, migrated bool) *store.Store {
	t.Helper()
	alone, onto := releaseOneTemplates(t, build, current)
	if !migrated {
		return storetest.OpenBuilt(t, alone)
	}
	return storetest.OpenBuilt(t, onto)
}

// makingReleaseOneTemplates is set while makeReleaseOneTemplates runs a row to make the templates it
// clones; newReleaseOneRoll then ends that row once its database is cloned.
var makingReleaseOneTemplates bool

// makeReleaseOneTemplates makes release one's templates before the tests where this binary holds a
// row releaseOneTemplateRowsVariable names that the run selects (releaseOneHeldRow), and reports
// whether that failed. Their steps start processes and fail through a *testing.T, which only m.Run
// gives, so it runs m with that row alone, in a mode where the row makes the templates it clones and
// ends, writing to a file in place of standard output and error: the case report reads standard
// output, so that run is no case of this one. The file is then copied to standard error, each line
// under a heading. testing supports a second m.Run, but writes the profiles of the first alone, so a
// run that lists tests, runs benchmarks or writes a profile makes no templates here and each row
// makes them.
func makeReleaseOneTemplates(m *testing.M) (failed bool) {
	rows := os.Getenv(releaseOneTemplateRowsVariable)
	for _, name := range []string{"test.list", "test.bench", "test.coverprofile", "test.cpuprofile", "test.memprofile", "test.blockprofile", "test.mutexprofile", "test.trace"} {
		if set := flag.Lookup(name); set != nil && set.Value.String() != "" {
			return false
		}
	}
	if rows == "" {
		return false
	}
	row, err := releaseOneHeldRow(strings.Split(rows, ","))
	if err != nil {
		fmt.Fprintf(os.Stderr, "release one's templates: not made before the tests, each row makes them: %v\n", err)
		return false
	}
	if row == "" {
		return false
	}
	began := time.Now()
	output, err := os.CreateTemp("", "release-one-templates-*.log")
	if err != nil {
		fmt.Fprintf(os.Stderr, "release one's templates: not made before the tests, each row makes them: %v\n", err)
		return false
	}
	defer func() { _ = os.Remove(output.Name()) }()
	previous := map[string]string{}
	for name, value := range map[string]string{"test.run": "^" + row + "$", "test.skip": ""} {
		previous[name] = flag.Lookup(name).Value.String()
		setReleaseOneFlag(name, value)
	}
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = output, output
	makingReleaseOneTemplates = true
	code := testwait.Run(m)
	makingReleaseOneTemplates = false
	os.Stdout, os.Stderr = stdout, stderr
	for name, value := range previous {
		setReleaseOneFlag(name, value)
	}
	written, err := os.ReadFile(output.Name())
	_ = output.Close()
	for line := range strings.Lines(strings.ReplaceAll(string(written), "\x16", "")) {
		fmt.Fprintf(os.Stderr, "release one's templates: %s", line)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "release one's templates: read their output: %v\n", err)
	}
	fmt.Fprintf(os.Stderr, "release one's templates: exit %d in %s\n", code, time.Since(began).Round(time.Millisecond))
	return code != 0
}

func setReleaseOneFlag(name, value string) {
	if err := flag.Set(name, value); err != nil {
		panic(fmt.Sprintf("set -%s to %q: %v", name, value, err))
	}
}

// releaseOneHeldRow answers the first of rows that this binary holds and the run's -test.run and
// -test.skip select, or "" where there is none. Under Go sharding, rules_go's test main gives the
// binary its shard's tests alone while -test.run names every shard's, so the rows are first narrowed
// to the shard's own tests where GO_TEST_SHARD_TESTS lists them (dispatch-build-test.sh).
func releaseOneHeldRow(rows []string) (string, error) {
	if list := os.Getenv("GO_TEST_SHARD_TESTS"); list != "" {
		listed, err := os.ReadFile(list)
		if err != nil {
			return "", err
		}
		own := strings.Fields(string(listed))
		rows = slices.DeleteFunc(rows, func(row string) bool { return !slices.Contains(own, row) })
	}
	matches := func(flagName, name string) bool {
		pattern, _, _ := strings.Cut(flag.Lookup(flagName).Value.String(), "/")
		matched, err := regexp.MatchString(pattern, name)
		return err == nil && matched
	}
	skips := flag.Lookup("test.skip").Value.String() != ""
	for _, row := range rows {
		if matches("test.run", row) && !(skips && matches("test.skip", row)) {
			return row, nil
		}
	}
	return "", nil
}

// releaseOneRoll is one row's roll: the base build beside this tree on one database and one NATS
// server, the listener stand-in with a front for each build, the stream its sends are published
// to, the stand-in model Rewrite and Define call, the project and issue the row writes on, made
// through the base, and whether this tree's migrate step has run on the database.
type releaseOneRoll struct {
	*twoBuilds
	listener  *releaseOneListener
	js        natsgo.JetStreamContext
	model     map[string]string
	project   string
	issue     string
	migrated  bool
	actionsAt time.Time
}

// newReleaseOneRoll opens the base build and the row's database (releaseOneLane: migrated past
// release 1's migrations, or the base's alone), and starts nothing. It fails the test unless the
// base booted first on that database: alone, or before this tree's migrate step.
func newReleaseOneRoll(t *testing.T, migrated bool) *releaseOneRoll {
	t.Helper()
	build := openReleaseOneBaseBuild(t)
	current := currentTwoBuildExecutable(t)
	database := releaseOneLane(t, build, current, migrated)
	if makingReleaseOneTemplates {
		t.Skip("TestMain ran this row to make the templates it clones")
	}
	if migrated {
		requireEarlierBuildFirst(t, database, build.commit)
	} else {
		requireEarlierBuildAlone(t, database, build.commit)
	}
	builds := &twoBuilds{dispatchPair: newPairOn(t, database), build: build, executable: current}
	conn := testnats.Connect(t, builds.nats)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open JetStream on the roll's NATS: %v", err)
	}
	declareClickHouseDurable(t, js)
	return &releaseOneRoll{
		twoBuilds: builds,
		listener:  startReleaseOneListener(t, conn, releaseOneBaseSender, releaseOneHeadSender),
		js:        js,
		model:     releaseOneModelEnv(t),
		migrated:  migrated,
		actionsAt: time.Now(),
	}
}

// baseEnv and headEnv are what a process of each build starts with: its front of the listener,
// the quick sweep, the stand-in model, and more.
func (r *releaseOneRoll) baseEnv(more ...map[string]string) map[string]string {
	return releaseOneEnv(r.listener.env(releaseOneBaseSender), append([]map[string]string{r.model}, more...)...)
}

func (r *releaseOneRoll) headEnv(more ...map[string]string) map[string]string {
	return releaseOneEnv(r.listener.env(releaseOneHeadSender), append([]map[string]string{r.model}, more...)...)
}

func (r *releaseOneRoll) logActions(t *testing.T) {
	t.Helper()
	t.Logf("phase=row actions elapsed=%s", time.Since(r.actionsAt))
}

// markPhase logs the row's actions since its last phase line as phase name, so a row's waits read
// apart in its log.
func (r *releaseOneRoll) markPhase(t *testing.T, name string) {
	t.Helper()
	t.Logf("phase=%s elapsed=%s", name, time.Since(r.actionsAt))
	r.actionsAt = time.Now()
}

func (r *releaseOneRoll) startBase(t *testing.T, more ...map[string]string) *dispatchProcess {
	t.Helper()
	r.logActions(t)
	started := time.Now()
	defer func() {
		t.Logf("phase=base boot elapsed=%s", time.Since(started))
		r.actionsAt = time.Now()
	}()
	return r.logOnFailure(t, "the base", r.startPrevious(t, r.baseEnv(more...)))
}

// logOnFailure has the test log, once it has failed, the last WARN and ERROR lines p logged, its
// embedding queue's lines and its block index's passes, so a row that gave up waiting on a pass of
// p shows what p refused, left or skipped, and answers p.
func (r *releaseOneRoll) logOnFailure(t *testing.T, name string, p *dispatchProcess) *dispatchProcess {
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		var lines []string
		for line := range strings.Lines(p.Output.String()) {
			if strings.Contains(line, "level=ERROR") || strings.Contains(line, "level=WARN") || strings.Contains(line, "embed") ||
				strings.Contains(line, "block index") || strings.Contains(line, "lease=block-index") {
				lines = append(lines, strings.TrimSpace(line))
			}
		}
		t.Logf("%s's last WARN, ERROR, embedding and block index lines (%d in all):\n%s", name, len(lines), strings.Join(lines[max(0, len(lines)-40):], "\n"))
	})
	return p
}

// startHead starts a process of this tree and returns once it is ready. On the base's database
// alone, the first start runs this tree's migrate step before it, beside any base process that
// serves, as a rollout runs the step before the new build's first process: a process of this tree
// is never ready on a database its migrate step has not prepared.
func (r *releaseOneRoll) startHead(t *testing.T, more ...map[string]string) *dispatchProcess {
	t.Helper()
	r.logActions(t)
	if !r.migrated {
		started := time.Now()
		r.migrateLane(t, r.executable)
		r.migrated = true
		t.Logf("phase=head migration elapsed=%s", time.Since(started))
	}
	started := time.Now()
	defer func() {
		t.Logf("phase=head boot elapsed=%s", time.Since(started))
		r.actionsAt = time.Now()
	}()
	return r.logOnFailure(t, "release 1", r.startCurrent(t, r.headEnv(more...)))
}

// makeIssue makes the row's project and issue through p, once.
func (r *releaseOneRoll) makeIssue(t *testing.T, p *dispatchProcess, prefix string) string {
	t.Helper()
	if r.issue != "" {
		return r.issue
	}
	r.project = uniqueProjectKey(t, prefix)
	p.createProject(t, r.project, "Release one "+prefix)
	r.issue, _ = p.createIssueIn(t, r.project, "Release one "+prefix, "# Spec\n\nThe row's issue.\n")
	return r.issue
}

// releaseOneSessionID is a session id of the row's own: a uuid, as a Stop requires one.
func releaseOneSessionID() string { return uuid.NewString() }

// ───── reads of the shared database ─────────────────────────────────────────

// releaseOneExec runs sql on database, failing the test on an error.
func releaseOneExec(t *testing.T, database *store.Store, what, sql string, args ...any) int64 {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return tag.RowsAffected()
}

// releaseOneScan reads one row of sql into into, failing the test on an error.
func releaseOneScan(t *testing.T, database *store.Store, what, sql string, args []any, into ...any) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), sql, args...).Scan(into...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// releaseOneExecAttempts is releaseOneExec for a statement that writes the attempts of a build that
// reserves no address.
func releaseOneExecAttempts(t *testing.T, database *store.Store, what, sql string, args ...any) {
	t.Helper()
	if _, err := storetest.ExecAttempts(context.Background(), database.Pool, sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// releaseOneScanAttempts is releaseOneScan for such a statement.
func releaseOneScanAttempts(t *testing.T, database *store.Store, what, sql string, args []any, into ...any) {
	t.Helper()
	if err := storetest.QueryAttempts(context.Background(), database.Pool, sql, args...).Scan(into...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// releaseOneStrings is every row of sql, one text column each.
func releaseOneStrings(t *testing.T, database *store.Store, what, sql string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return values
}

// releaseOneCount is the one number sql answers.
func releaseOneCount(t *testing.T, database *store.Store, what, sql string, args ...any) int {
	t.Helper()
	var count int
	releaseOneScan(t, database, what, sql, args, &count)
	return count
}

// releaseOneAttempt is one attempt of a post as the comment side holds it.
type releaseOneAttempt struct {
	Attempt int     `json:"attempt"`
	Target  string  `json:"target"`
	State   string  `json:"state"`
	Session *string `json:"session_id"`
	Reply   *string `json:"reply_id"`
	Error   *string `json:"error"`
}

// releaseOneAttempts is every attempt of the comment id, in order.
func releaseOneAttempts(t *testing.T, database *store.Store, id string) []releaseOneAttempt {
	t.Helper()
	var raw []byte
	releaseOneScan(t, database, "read the attempts of "+id, `
		select coalesce(json_agg(json_build_object('attempt', attempt, 'target', target, 'state', state,
		       'session_id', session_id, 'reply_id', reply_id::text, 'error', error) order by attempt, target), '[]')
		from comment_deliveries where comment_id = $1::uuid`, []any{id}, &raw)
	var attempts []releaseOneAttempt
	if err := json.Unmarshal(raw, &attempts); err != nil {
		t.Fatalf("decode the attempts of %s: %v", id, err)
	}
	return attempts
}

// requireReleaseOneNoFailedAttempt fails the test naming each attempt of the posts that reads
// failed.
func requireReleaseOneNoFailedAttempt(t *testing.T, database *store.Store, what string, posts ...string) {
	t.Helper()
	for _, post := range posts {
		for _, attempt := range releaseOneAttempts(t, database, post) {
			if attempt.State == "failed" {
				t.Errorf("%s: attempt %d of %s to %s reads failed: %v", what, attempt.Attempt, post, attempt.Target, attempt.Error)
			}
		}
	}
}

// awaitReleaseOneAttempt waits until attempt of the comment id is in a state settled accepts.
func awaitReleaseOneAttempt(t *testing.T, database *store.Store, id string, attempt int, what string, settled func(releaseOneAttempt) bool) releaseOneAttempt {
	t.Helper()
	return testwait.Until(t, what, func() (releaseOneAttempt, bool) {
		for _, one := range releaseOneAttempts(t, database, id) {
			if one.Attempt == attempt && settled(one) {
				return one, true
			}
		}
		return releaseOneAttempt{}, false
	})
}

// ageReleaseOneAttempts puts every pending attempt of the posts, its claim and its intent five
// minutes back, past model.DeliveryClaimLapse, so a sender reads them as owed now; five minutes is
// well inside contracts.DeliveryDuplicateWindow.
func ageReleaseOneAttempts(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	releaseOneExec(t, database, "age the attempts", `
		update comment_deliveries set created_at = created_at - interval '5 minutes',
		       claimed_at = claimed_at - interval '5 minutes'
		where comment_id = any($1::uuid[]) and state = 'pending'`, posts)
	releaseOneExec(t, database, "age the intents", `
		update delivery_intents set created_at = created_at - interval '5 minutes',
		       claimed_at = claimed_at - interval '5 minutes',
		       next_attempt_at = least(next_attempt_at, now())
		where post_id = any($1::uuid[]) and state = 'pending'`, posts)
}

// releaseOneOwner is the comment id's owner: the session its direct_session_id names, "" for none,
// and the role its carried mark names.
func releaseOneOwner(t *testing.T, database *store.Store, id string) (session, role string) {
	t.Helper()
	releaseOneScan(t, database, "read the owner of "+id,
		`select coalesce(direct_session_id, ''), coalesce(carried_role, '') from comments where id = $1::uuid`, []any{id}, &session, &role)
	return session, role
}

// releaseOneParties is the parties of the comment id's graph node, sorted, and whether it has one.
func releaseOneParties(t *testing.T, database *store.Store, id string) ([]string, bool) {
	t.Helper()
	var parties []string
	err := database.Pool.QueryRow(context.Background(),
		`select coalesce(parties, '{}') from graph_nodes where kind = 'comment' and id = $1`, id).Scan(&parties)
	if err == pgx.ErrNoRows {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read the node of %s: %v", id, err)
	}
	slices.Sort(parties)
	return parties, true
}

// runReleaseOneCensusTick runs one comment pass of the head's graph census from the test binary,
// built at the head, as one tick of a release-1 process runs it.
func runReleaseOneCensusTick(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := graphcensus.WriteOwedObjectNodes(testwait.Context(t), database, 8); err != nil {
		t.Fatalf("the head's census tick: %v", err)
	}
}

// copyReleaseOneMovedPosts runs release 1's copy of the moved posts to its end, as the release pass
// moved-posts-copy does after the migrations, and leaves it unmarked done: the migrate step of the
// row's first release-1 process then runs the rest of that pass, the drain of the block texts the
// copy queued and the done mark (cmd/dispatch's copyMovedPosts). storetest.CopyMovedPosts marks it
// done with no drain, for a row that starts no release-1 process after it.
func copyReleaseOneMovedPosts(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := store.CopyMovedPosts(testwait.Context(t), database.Pool, store.MovedPostsCopy{}); err != nil {
		t.Fatalf("copy the moved posts: %v", err)
	}
}

// awaitReleaseOneCopyDone runs the head's vector copy from the test binary until it records done.
func awaitReleaseOneCopyDone(t *testing.T, database *store.Store) {
	t.Helper()
	testwait.Until(t, "the head's vector copy to record done", func() (string, bool) {
		done, err := docs.CopyMovedEmbeddings(testwait.Context(t), database.Pool)
		return fmt.Sprintf("done=%v err=%v", done, err), err == nil && done
	})
}

// forgetReleaseOnePasses deletes every period a leased loop recorded as served (duty_passes): a
// process of either build started next makes each loop's first pass at its start, where a period a
// pass already served would have it skip that pass and wait a full interval (30 s for the block
// index, whose lease both builds share). A row calls it only while no process of either build
// runs, and only where its claim needs no served period to hold a pass back.
func forgetReleaseOnePasses(t *testing.T, database *store.Store) {
	t.Helper()
	releaseOneExec(t, database, "forget the periods the leased loops served", `delete from duty_passes`)
}

// awaitReleaseOnePassRecorded waits until lease's leased loop records a served period, which after a
// forgetReleaseOnePasses only a whole pass of a process started since records.
func awaitReleaseOnePassRecorded(t *testing.T, database *store.Store, lease, what string) {
	t.Helper()
	testwait.Until(t, what+": a pass of "+lease+" to be recorded", func() (int, bool) {
		passes := releaseOneCount(t, database, "count "+lease+"'s recorded passes",
			`select count(*) from duty_passes where lease = $1 or lease like $1 || '/%'`, lease)
		return passes, passes > 0
	})
}

// releaseOneTableDigests is a digest of every row of every table of the public schema, by table.
func releaseOneTableDigests(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	tables := releaseOneStrings(t, database, "list the tables",
		`select tablename from pg_tables where schemaname = 'public' order by tablename`)
	digests := map[string]string{}
	for _, table := range tables {
		var digest string
		releaseOneScan(t, database, "digest "+table, fmt.Sprintf(
			`select count(*)::text || ':' || coalesce(md5(string_agg(t::text, '|' order by t::text)), '') from %s t`,
			pgx.Identifier{table}.Sanitize()), nil, &digest)
		digests[table] = digest
	}
	return digests
}

// releaseOneQuietTables is every table whose rows did not change between two digests a span
// apart, with no request made between them: a table a serving process writes on its own clock
// (its registry row, a lease, a tick's cursor) is left out of a before-and-after comparison.
func releaseOneQuietTables(t *testing.T, database *store.Store, span time.Duration) map[string]string {
	t.Helper()
	first := releaseOneTableDigests(t, database)
	testwait.Span(t, span, "a table a serving process writes on its own clock shows only as a change between two digests: nothing announces the write, and the processes' timers run in other processes, which synctest does not reach")
	second := releaseOneTableDigests(t, database)
	quiet := map[string]string{}
	for table, digest := range second {
		if first[table] == digest {
			quiet[table] = digest
		}
	}
	return quiet
}

// requireReleaseOneTablesUnchanged fails the test naming each table of before whose rows changed.
func requireReleaseOneTablesUnchanged(t *testing.T, database *store.Store, before map[string]string, what string) {
	t.Helper()
	after := releaseOneTableDigests(t, database)
	var changed []string
	for _, table := range slices.Sorted(maps.Keys(before)) {
		if after[table] != before[table] {
			changed = append(changed, table)
		}
	}
	if len(changed) > 0 {
		t.Errorf("%s changed the rows of %v", what, changed)
	}
}

// releaseOnePostRows is every row post holds on both sides and in delivery_intents, as text, so a
// comparison sees a write of that post and none of a serving process's own writes elsewhere.
func releaseOnePostRows(t *testing.T, database *store.Store, post string) string {
	t.Helper()
	return strings.Join(releaseOneStrings(t, database, "read the rows of "+post, `
		select 'comments ' || row_to_json(c)::text from comments c where c.id = $1::uuid
		union all select 'comment_deliveries ' || row_to_json(d)::text from comment_deliveries d where d.comment_id = $1::uuid
		union all select 'messages ' || row_to_json(m)::text from messages m where m.id = $1::uuid
		union all select 'message_deliveries ' || row_to_json(d)::text from message_deliveries d where d.message_id = $1::uuid
		union all select 'delivery_intents ' || row_to_json(i)::text from delivery_intents i where i.post_id = $1::uuid
		order by 1`, post), "\n")
}

// releaseOneMovedPost is the comment of the message id: the copy and the mirror keep the id.
func releaseOneMovedPost(t *testing.T, database *store.Store, id string) bool {
	t.Helper()
	return releaseOneCount(t, database, "read the comment of "+id, `select count(*) from comments where id = $1::uuid`, id) == 1
}

// releaseOneShapes seeds, by SQL into the message tables while the base build serves the
// database alone, one post of each shape c-carry-history lists, as the base's own writers leave
// them (storetest.SeedMessageShapes), on the row's issue, for alice, the sessions and the role.
func releaseOneShapes(t *testing.T, database *store.Store, issue string, sessions [3]string, role string) storetest.MessageShapes {
	t.Helper()
	return storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
		IssueKey: issue, Login: dispatchTestLogin, Sessions: sessions, Role: role,
	})
}

// releaseOneMovedDiffs compares every pair the mirror keeps equal (storetest.MovedPairs) on
// database, as the store's carry test compares them: each message-side row with its comment-side
// twin, each twin with no message-side row, and each compared column by its rule. It answers one
// line for each difference, naming the pair, the key and the column.
func releaseOneMovedDiffs(t *testing.T, database *store.Store) []string {
	t.Helper()
	return releaseOneMovedDiffsAllowing(t, database, nil)
}

// releaseOneWindowMarkSQL is what a write of a window row changes: its text's hash, its embedded
// hash and when it was embedded.
const releaseOneWindowMarkSQL = `content_hash || ' ' || coalesce(embedded_hash, '') || ' ' || coalesce(embedded_at::text, '')`

// releaseOneEmbeddedWindows is each message_block window holding a vector on database, by id, with
// its releaseOneWindowMarkSQL, as a row reads them right before release 1's migrations.
func releaseOneEmbeddedWindows(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	windows := map[string]string{}
	for _, row := range releaseOneStrings(t, database, "read the embedded message_block windows", `
		select id || ' ' || `+releaseOneWindowMarkSQL+` from embeddings where kind = 'message_block' and embedding is not null`) {
		id, mark, _ := strings.Cut(row, " ")
		windows[id] = mark
	}
	return windows
}

// releaseOneUncopiedWindow reports whether a message_block window with no comment twin is one spec
// v37's "A moved post's index" leaves so until the vector copy reaches it: it existed and held a
// vector right before release 1's migrations (before, from releaseOneEmbeddedWindows), no build has
// written it since, and the copy, not ended, has not reached it. The copy lists windows by id and
// its cursor is the last window it copied (embeddings_copy.cursor), which can stand inside a post,
// so the window's own id is compared with the cursor. Every other window with no twin is a
// difference.
func releaseOneUncopiedWindow(t *testing.T, database *store.Store, before map[string]string) func(storetest.MovedPair, []string) bool {
	return func(pair storetest.MovedPair, key []string) bool {
		if pair.MessageTable != "embeddings" || len(key) != 1 {
			return false
		}
		id := "message/" + key[0]
		mark, held := before[id]
		if !held {
			return false
		}
		var now string
		var unreached bool
		releaseOneScan(t, database, "read the window "+id+" and the vector copy's progress", `
			select coalesce((select `+releaseOneWindowMarkSQL+` from embeddings where kind = 'message_block' and id = $1), ''),
			       not c.ended and (c.cursor is null or $1::text > c.cursor)
			from embeddings_copy c where c.singleton`, []any{id}, &now, &unreached)
		return now == mark && unreached
	}
}

// releaseOneCopyOneBatch runs one batch of the vector copy (docs.CopyMovedEmbeddingsBatch) from the
// test and commits it, requiring that the batch copied rows (its cursor moved: a batch another
// writer held leaves it where it was) and that the copy has not ended, with an embedded
// message_block window still past the cursor.
func releaseOneCopyOneBatch(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := testwait.Context(t)
	var before string
	releaseOneScan(t, database, "read the vector copy's cursor", `select coalesce(cursor, '') from embeddings_copy where singleton`, nil, &before)
	batch, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a batch of the vector copy: %v", err)
	}
	defer func() { _ = batch.Rollback(context.Background()) }()
	if done, err := docs.CopyMovedEmbeddingsBatch(ctx, batch); err != nil || done {
		t.Fatalf("a batch of the vector copy answered done=%v err=%v, want rows copied and the copy not done", done, err)
	}
	if err := batch.Commit(ctx); err != nil {
		t.Fatalf("commit a batch of the vector copy: %v", err)
	}
	var after string
	var ended, left bool
	releaseOneScan(t, database, "read the vector copy's progress after the batch", `
		select coalesce(c.cursor, ''), c.ended,
		       exists (select 1 from embeddings e where e.kind = 'message_block' and e.embedding is not null and e.id > c.cursor)
		from embeddings_copy c where c.singleton`, nil, &after, &ended, &left)
	if after == before || ended || !left {
		t.Fatalf("the vector copy's batch left its cursor at %q (it was %q), ended=%v, a window past it=%v; want the cursor moved past at least one window and short of the last", after, before, ended, left)
	}
}

// releaseOneMovedDiffsAllowing is releaseOneMovedDiffs, leaving out each message-side row with no
// comment-side twin that allow takes.
func releaseOneMovedDiffsAllowing(t *testing.T, database *store.Store, allow func(storetest.MovedPair, []string) bool) []string {
	t.Helper()
	var diffs []string
	for _, pair := range storetest.MovedPairs {
		type check struct {
			column storetest.MovedColumn
			holds  string
		}
		var checks []check
		for _, column := range pair.Columns {
			if column.Rule.IsExcluded() {
				continue
			}
			holds := column.Rule.Holds
			if column.Rule.IsSame() {
				message, comment := "m."+column.MessageColumn, "c."+column.CommentColumn
				if value, ok := pair.Defaults[pair.MessageTable+"."+column.MessageColumn]; ok {
					comment = "coalesce(" + comment + ", " + value + ")"
				}
				if value, ok := pair.Defaults[pair.CommentTable+"."+column.CommentColumn]; ok {
					message = "coalesce(" + message + ", " + value + ")"
				}
				holds = message + " is not distinct from " + comment
			}
			checks = append(checks, check{column: column, holds: holds})
		}
		keyText := func(keys []string) string {
			texts := make([]string, len(keys))
			for index, key := range keys {
				texts[index] = "(" + key + ")::text"
			}
			return strings.Join(texts, ", ")
		}
		selected := []string{"coalesce(m.moved_key, c.moved_key)", "m.moved_key is not null", "c.moved_key is not null"}
		for _, one := range checks {
			selected = append(selected, "case when m.moved_key is null or c.moved_key is null then true else coalesce(("+one.holds+"), false) end")
		}
		query := fmt.Sprintf(`
			select %s
			from (select %s.*, array[%s]::text[] as moved_key from %[2]s where %[4]s) m
			full join (select %[5]s.*, array[%[6]s]::text[] as moved_key from %[5]s where %[7]s) c on c.moved_key = m.moved_key
			order by 1`,
			strings.Join(selected, ", "),
			pair.MessageTable, keyText(pair.MessageKey), pair.Rows.Message,
			pair.CommentTable, keyText(pair.CommentKey), pair.Rows.Comment)
		rows, err := database.Pool.Query(context.Background(), query)
		if err != nil {
			diffs = append(diffs, fmt.Sprintf("%s: compare the pair's rows: %v", pair.Name(), err))
			continue
		}
		for rows.Next() {
			var rawKey []*string
			var message, comment bool
			equal := make([]bool, len(checks))
			destinations := []any{&rawKey, &message, &comment}
			for index := range checks {
				destinations = append(destinations, &equal[index])
			}
			if err := rows.Scan(destinations...); err != nil {
				diffs = append(diffs, fmt.Sprintf("%s: read a compared row: %v", pair.Name(), err))
				break
			}
			key := make([]string, len(rawKey))
			for index, value := range rawKey {
				key[index] = "<null>"
				if value != nil {
					key[index] = *value
				}
			}
			switch {
			case !comment:
				if allow == nil || !allow(pair, key) {
					diffs = append(diffs, fmt.Sprintf("%s: %s has no twin of the row keyed %v", pair.Name(), pair.CommentTable, key))
				}
				continue
			case !message:
				diffs = append(diffs, fmt.Sprintf("%s: %s holds a row keyed %v that no %s row is the twin of", pair.Name(), pair.CommentTable, key, pair.MessageTable))
				continue
			}
			for index, one := range checks {
				if !equal[index] {
					diffs = append(diffs, fmt.Sprintf("%s: %s.%s of the row keyed %v breaks its rule", pair.Name(), pair.CommentTable, one.column.CommentColumn, key))
				}
			}
		}
		if err := rows.Err(); err != nil {
			diffs = append(diffs, fmt.Sprintf("%s: compare the pair's rows: %v", pair.Name(), err))
		}
		rows.Close()
	}
	return diffs
}

// releaseOneOnTime is how soon a delivery a row calls on time reaches the listener after its write
// answers: a relay pass follows the commit within a second, and a held hold's standby takes over
// within a few.
const releaseOneOnTime = 15 * time.Second

// seedReleaseOnePosts writes, through p, a process of the earlier build serving the lane's
// database alone, an issue message, a direct message, a reply to it and a broadcast: posts with
// deliveries owed, which seedThroughTheEarlierBuild leaves out of every two-build lane, so every
// release-one row runs over moved posts whose attempts the copy carries. p delivers through a
// listener that refuses every send (releaseOneLane), so each attempt is left as that build leaves
// an attempt it could not send.
func seedReleaseOnePosts(t *testing.T, p *dispatchProcess) {
	t.Helper()
	key, _ := p.createIssueIn(t, seedProject, "The release-one seed", "# Spec\n\nThe moved posts' issue.\n")
	issueMessage := releaseOneIssueMessage(t, p, key, "A seeded issue message for the moved thread.", "session:"+seedCommenter, nil)
	direct := releaseOneDirectMessage(t, p, seedCommenter, "A seeded direct message.", "steer", nil)
	releaseOneDirectMessage(t, p, seedCommenter, "A seeded reply in the direct conversation.", "steer", &direct)
	releaseOneBroadcast(t, p, "A seeded broadcast.", seedCommenter, seedAsker)
	t.Logf("the release-one seed wrote issue message %s and direct conversation %s on %s", issueMessage, direct, key)
}

// requireReleaseOneDeliveredOnce fails the test unless the listener stood exactly one stored send
// of post to session, and no send of it failed, within within.
func requireReleaseOneDeliveredOnce(t *testing.T, roll *releaseOneRoll, post, session string, within time.Duration, what string) releaseOneSend {
	t.Helper()
	began := time.Now()
	stored := testwait.Until(t, what+": the listener to store one send of "+post+" to "+session, func() ([]releaseOneSend, bool) {
		var stored []releaseOneSend
		for _, send := range roll.listener.sendsOf(post, "") {
			if send.target == session && !send.duplicate && !send.kept {
				stored = append(stored, send)
			}
		}
		if len(stored) > 1 {
			t.Fatalf("%s: the listener stored %d sends of %s to %s, want one: %+v", what, len(stored), post, session, roll.listener.sendsOf(post, ""))
		}
		return stored, len(stored) == 1
	})
	if took := time.Since(began); took > within {
		t.Fatalf("%s: the listener stored the send of %s to %s after %v, want within %v", what, post, session, took, within)
	}
	return stored[0]
}

// awaitReleaseOneClaimsLapsed moves every claim on the posts' attempts and intents younger than
// model.DeliveryClaimLapse that far back, as the database's clock reads a claim once it lapsed, then
// waits until none is younger: a claim a process renews meanwhile lapses on the clock. From then on
// a sweep may take an attempt whose claimant went away.
func awaitReleaseOneClaimsLapsed(t *testing.T, database *store.Store, what string, posts ...string) {
	t.Helper()
	for _, table := range []struct{ name, post string }{
		{"comment_deliveries", "comment_id"}, {"message_deliveries", "message_id"}, {"delivery_intents", "post_id"},
	} {
		releaseOneExec(t, database, what+": lapse the claims of "+table.name, `
			update `+table.name+` set claimed_at = claimed_at - make_interval(secs => $2)
			where `+table.post+` = any($1::uuid[]) and claimed_at > now() - make_interval(secs => $2)`,
			posts, model.DeliveryClaimLapse.Seconds())
	}
	testwait.Until(t, what+": the claims on the posts' attempts and intents to lapse", func() (int, bool) {
		held := releaseOneCount(t, database, "count the claims not lapsed yet", `
			select (select count(*) from comment_deliveries where comment_id = any($1::uuid[]) and claimed_at > now() - make_interval(secs => $2))
			     + (select count(*) from message_deliveries where message_id = any($1::uuid[]) and claimed_at > now() - make_interval(secs => $2))
			     + (select count(*) from delivery_intents where post_id = any($1::uuid[]) and claimed_at > now() - make_interval(secs => $2))`,
			posts, model.DeliveryClaimLapse.Seconds())
		return held, held == 0
	})
}

// requireReleaseOneKeysOnce fails the test unless the session subjects took each key of post's
// sends once, duplicates counted.
func requireReleaseOneKeysOnce(t *testing.T, roll *releaseOneRoll, post, what string) {
	t.Helper()
	keys := roll.listener.keysOf(post)
	if len(keys) == 0 {
		t.Errorf("%s: post %s was never delivered", what, post)
	}
	for key, count := range keys {
		if count != 1 {
			t.Errorf("%s: the session subjects took %d publishes of %s under %s, want one", what, count, post, key)
		}
	}
}

// ───── (3) a carried pending attempt is sent once under its message key ─────

type releaseOneCarried struct {
	shapes   storetest.MessageShapes
	sessions [3]string
	role     string
	issue    string
	pending  string
	stranded string
	// strandedTo is the session the stranded attempt is to.
	strandedTo string
}

// seedReleaseOneCarried writes releaseOneCarried but its stranded attempt on roll's database, which
// the base alone has migrated, and leaves no process running: the shapes are written with no
// process serving, so no relay takes their attempts before the row's own processes start, and the
// pending attempt is left with no intent.
func seedReleaseOneCarried(t *testing.T, roll *releaseOneRoll, prefix string) releaseOneCarried {
	t.Helper()
	base := roll.startBase(t)
	carried := releaseOneCarried{
		issue:    roll.makeIssue(t, base, prefix),
		sessions: [3]string{releaseOneSessionID(), releaseOneSessionID(), releaseOneSessionID()},
		role:     "r-" + strings.ToLower(prefix), strandedTo: releaseOneSessionID(),
	}
	stop(t, base)
	carried.shapes = releaseOneShapes(t, roll.database, carried.issue, carried.sessions, carried.role)
	carried.pending = carried.shapes[storetest.ShapePendingDirect][0]
	releaseOneExec(t, roll.database, "leave the carried attempt with no intent",
		`delete from delivery_intents where post_id = $1::uuid`, carried.pending)
	return carried
}

// releaseOneLapseClaims puts the pending attempts of posts and their claims five minutes back,
// past model.DeliveryClaimLapse.
func releaseOneLapseClaims(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	releaseOneExec(t, database, "lapse the attempts' claims", `
		update message_deliveries set claimed_at = now() - interval '5 minutes', created_at = created_at - interval '5 minutes'
		where message_id = any($1::uuid[]) and state = 'pending'`, posts)
}

// strandReleaseOneCarried is seedReleaseOneCarried with its stranded attempt: a base message whose
// send a killed base process left claimed, its claim put back past the lapse.
func strandReleaseOneCarried(t *testing.T, roll *releaseOneRoll, prefix string) releaseOneCarried {
	t.Helper()
	carried := seedReleaseOneCarried(t, roll, prefix)
	hold := roll.listener.hold(func(sender, _ string) bool { return sender == releaseOneBaseSender })
	base := roll.startBase(t)
	awaitReleaseOnePublisher(t, base, "the base")
	carried.stranded = releaseOneDirectMessage(t, base, carried.strandedTo, "A base message whose send a kill strands.", "steer", nil)
	roll.listener.awaitArrival(t, releaseOneRelayWait, "the base's send to strand", func(a releaseOneArrival) bool {
		return a.sender == releaseOneBaseSender && strings.HasPrefix(a.key, carried.stranded)
	})
	killReleaseOneProcess(t, base)
	lapseReleaseOneHolds(t, roll.database)
	hold.Release()
	releaseOneLapseClaims(t, roll.database, carried.pending, carried.stranded)
	return carried
}

// lapseReleaseOneRegistrations puts the heartbeat of each registration of a process of commit a
// live window (processes.LiveWindow) back, as the registry reads a process killed that long ago, so
// release 1 counts none of them live. A row calls it only once no process of that build serves.
func lapseReleaseOneRegistrations(t *testing.T, database *store.Store, commit string) {
	t.Helper()
	releaseOneExec(t, database, "lapse the registrations of "+commit, `
		update server_processes set heartbeat_at = now() - make_interval(secs => $2) where commit = $1`,
		commit, (processes.LiveWindow + time.Second).Seconds())
}

// lapseReleaseOneHolds ends every duty hold now and wakes each standby, as duty's lapseHold does:
// the state a killed holder's holds reach once their TTL runs out (6 s for the outbox's
// publisher), so the next process takes the publisher and each leased duty at its start. A row
// calls it only once no process serves.
func lapseReleaseOneHolds(t *testing.T, database *store.Store) {
	t.Helper()
	releaseOneExec(t, database, "lapse the duty holds", `
		with lapsed as (update duty_holds set expires_at = now() where expires_at > now() returning name)
		select pg_notify('dispatch_duty_holds', name) from lapsed`)
}

func testCarriedPendingAttemptIsSentOnceUnderItsMessageKey(t *testing.T, baseLive bool) {
	t.Helper()
	var readings releaseOneOwnerlessReadings
	t.Run("roll", func(t *testing.T) {
		roll := newReleaseOneRoll(t, false)
		defer roll.logActions(t)
		readings.readRoll(t, roll.database)
		dispatchSlots.reserve(t, 2)
		carried := strandReleaseOneCarried(t, roll, "RCP")
		if !baseLive {
			lapseReleaseOneRegistrations(t, roll.database, roll.build.commit)
		}
		want := map[string]string{carried.pending: carried.sessions[0], carried.stranded: carried.strandedTo}
		sender := releaseOneHeadSender
		var base *dispatchProcess
		if baseLive {
			base = roll.startBase(t)
			awaitReleaseOnePublisher(t, base, "the base")
			sender = releaseOneBaseSender
		}
		head := roll.startHead(t)
		if !baseLive {
			awaitReleaseOnePublisher(t, head, "release 1")
		}
		for post, session := range want {
			send := requireReleaseOneDeliveredOnce(t, roll, post, session, releaseOneRelayWait, "the carried attempt")
			if send.key != post+":steer" || send.sender != sender {
				t.Errorf("the carried attempt of %s was sent by %s under %s, want %s under %s:steer", post, send.sender, send.key, sender, post)
			}
			if !baseLive {
				frame, _ := decodeReleaseOneFrame(t, send)
				if !strings.HasPrefix(frame.Event.Type, "comment.") {
					t.Errorf("release 1 sent the carried attempt of %s as a %s frame, want comment.*", post, frame.Event.Type)
				}
			}
		}
		releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, "the sweeps after the carried attempts' sends")
		for post := range want {
			requireReleaseOneKeysOnce(t, roll, post, "the carried attempt")
		}
		if base != nil {
			// The guard answers no by-id comment route of a direct post, and the base's comment
			// Retry of a carried issue message finds no comment of its own; neither writes a row of
			// the post.
			for _, leg := range []struct {
				post, what string
				status     int
				code       string
			}{
				{carried.pending, "the carried direct post", http.StatusForbidden, "THREAD_FORBIDDEN"},
				{carried.shapes[storetest.ShapeIssueMessage][0], "the carried issue message", http.StatusNotFound, ""},
			} {
				before := releaseOnePostRows(t, roll.database, leg.post)
				retry := releaseOneCall(t, base, http.MethodPost, "/api/v1/comments/"+leg.post+"/deliveries",
					map[string]any{"delivery": "steer", "target": "session:" + carried.sessions[0]}, asReleaseOnePerson())
				if retry.status != leg.status || (leg.code != "" && retry.code() != leg.code) {
					t.Errorf("a base tab's comment Retry of %s answered %s, want %d %s", leg.what, retry, leg.status, leg.code)
				}
				if after := releaseOnePostRows(t, roll.database, leg.post); after != before {
					t.Errorf("a base tab's comment Retry of %s changed its rows:\nbefore:\n%s\nafter:\n%s", leg.what, before, after)
				}
			}
		}
	})
	if makingReleaseOneTemplates {
		return
	}
	readings.require(t, 1)
}

// ───── (20) a base message Retry of a moved post is published once ──────────

// releaseOneSendsSince is every send of post the listener answered after the first count of them.
func releaseOneSendsSince(roll *releaseOneRoll, post string, count int) []releaseOneSend {
	sends := roll.listener.sendsOf(post, "")
	if len(sends) <= count {
		return nil
	}
	return sends[count:]
}

// requireReleaseOneRetryOnce fails the test unless, past the first count sends of post, exactly
// one send was stored, by sender where it is set, and every send was under the one key want.
func requireReleaseOneRetryOnce(t *testing.T, roll *releaseOneRoll, post string, count int, sender, want, what string) {
	t.Helper()
	releaseOneAwaitPasses(t, roll.database, releaseOneMaintenanceLease, 3, what)
	sends := releaseOneSendsSince(roll, post, count)
	stored := 0
	for _, send := range sends {
		if send.key != want {
			t.Errorf("%s: %s was published under %s, not %s alone: %+v", what, post, send.key, want, sends)
		}
		if sender != "" && send.sender != sender {
			t.Errorf("%s: the %s build published %s, want the %s build alone", what, send.sender, post, sender)
		}
		if !send.duplicate {
			stored++
		}
	}
	if len(sends) == 0 || stored > 1 {
		t.Errorf("%s: %d publishes of %s (%d stored), want one: %+v", what, len(sends), post, stored, sends)
	}
}
