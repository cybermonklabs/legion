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

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const releaseOneBridgeMigration = 20261230200104

func openReleaseOneBaseBuild(t *testing.T) previousBuild {
	t.Helper()
	return openPinnedBuild(t, releaseOneBaseBuildVariable, releaseOneRelease, "release-one-base", "RELEASE_ONE_BASE_COMMIT")
}

const coveredMigrationsBuildVariable = "DISPATCH_COVERED_MIGRATIONS_BUILD"

// coveredMigrationsRelease is the commit of @dispatch_covered_migrations_source in MODULE.bazel.
const coveredMigrationsRelease = "a2ce8e9a73cfafd1d0c033bc0190cd841fd06939"

// migrateByTheCoveredRelease brings the base's database to every migration that the baseline covers, since this tree
// refuses a database that lacks one.
func migrateByTheCoveredRelease(t *testing.T, url string, covered previousBuild) {
	t.Helper()
	database, err := store.Open(testwait.Context(t), url)
	if err != nil {
		t.Fatalf("open the template that the covered release migrates: %v", err)
	}
	defer database.Pool.Close()
	page := lanePage(t)
	requireLaneMigrate(t, database, page, startLaneMigrate(t, covered.executable(), url, page, nil))
}

const releaseOneTemplateRowsVariable = "DISPATCH_RELEASE_ONE_TEMPLATE_ROWS"

func releaseOneTemplates(t *testing.T, build previousBuild, current twoBuildExecutable) (alone, migrated storetest.Built) {
	t.Helper()
	migrations, err := storetest.MigrationsDigest()
	if err != nil {
		t.Fatalf("digest this tree's migration set: %v", err)
	}
	covered := openPinnedBuild(t, coveredMigrationsBuildVariable, coveredMigrationsRelease, "covered-migrations", "@dispatch_covered_migrations_source in MODULE.bazel")
	key := "release one's base alone at " + build.commit + ", migrated by the covered release " + covered.commit
	alone = storetest.Built{Key: key, From: storetest.Template1, Build: func(ctx context.Context, url string) error {
		bootAndSeedReleaseOneBase(t, url, build)
		migrateByTheCoveredRelease(t, url, covered)
		return forgetReleaseOneTemplateProcesses(ctx, url)
	}}
	migrated = storetest.Built{Key: key + ", migrated by " + current.stamp + " over the migration set " + migrations, From: &alone,
		Build: func(ctx context.Context, url string) error {
			runReleaseOneMigrateStep(t, url, current)
			return forgetReleaseOneTemplateProcesses(ctx, url)
		}}
	return alone, migrated
}

func bootAndSeedReleaseOneBase(t *testing.T, url string, build previousBuild) {
	t.Helper()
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

func runReleaseOneMigrateStep(t *testing.T, url string, current twoBuildExecutable) {
	t.Helper()
	started := time.Now()
	database, err := store.Open(testwait.Context(t), url)
	if err != nil {
		t.Fatalf("open the template to migrate: %v", err)
	}
	defer database.Pool.Close()
	page := lanePage(t)
	commit := requireLaneMigrate(t, database, page, startLaneMigrate(t, current, url, page, nil))
	migrateSQL(t, database, `insert into twobuild_harness.lane_steps values (2, $1, 'migrate')`, commit)
	t.Logf("phase=head migration elapsed=%s", time.Since(started))
}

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
	rows, err := conn.Query(ctx, `select tablename from pg_tables where schemaname = 'public' and (tablename like 'server\_process\_%' or tablename = 'owner_lock_legacy_mark') order by tablename`)
	if err != nil {
		return err
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, table := range append(tables, "server_processes", "duty_holds", "duty_passes") {
		if _, err := conn.Exec(ctx, "delete from "+pgx.Identifier{"public", table}.Sanitize()); err != nil {
			return fmt.Errorf("delete the template processes' rows of %s: %w", table, err)
		}
	}
	return nil
}

func releaseOneLane(t *testing.T, build previousBuild, current twoBuildExecutable, migrated bool) *store.Store {
	t.Helper()
	alone, onto := releaseOneTemplates(t, build, current)
	if !migrated {
		return storetest.OpenBuilt(t, alone)
	}
	return storetest.OpenBuilt(t, onto)
}

var makingReleaseOneTemplates bool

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
	declareClickHouseDurable(t, builds.nats)
	return &releaseOneRoll{
		twoBuilds: builds,
		listener:  startReleaseOneListener(t, conn, releaseOneBaseSender, releaseOneHeadSender),
		js:        js,
		model:     releaseOneModelEnv(t),
		migrated:  migrated,
		actionsAt: time.Now(),
	}
}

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

func (r *releaseOneRoll) logOnFailure(t *testing.T, name string, p *dispatchProcess) *dispatchProcess {
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		lines := slices.DeleteFunc(p.serverLines(), func(line dispatchlog.Line) bool {
			return line.Level != "ERROR" && line.Level != "WARNING" && !strings.Contains(line.Raw, "embed") &&
				!strings.Contains(line.Raw, "block index") && !strings.Contains(line.Raw, "block-index")
		})
		t.Logf("%s's last WARN, ERROR, embedding and block index lines (%d in all):\n%s", name, len(lines), rawLines(lines[max(0, len(lines)-40):]))
	})
	return p
}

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

func releaseOneSessionID() string { return uuid.NewString() }

func releaseOneStop(t *testing.T, roll *releaseOneRoll, session string, withdrawn ...string) {
	t.Helper()
	nc := testnats.Connect(t, roll.nats)
	answer, err := json.Marshal(map[string]any{"v": 1, "outcome": "stopped", "withdrawn": withdrawn})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := nc.Subscribe(contracts.AgentStreamControlSubject(session), func(msg *natsgo.Msg) {
		_ = msg.Respond(answer)
	}); err != nil {
		t.Fatalf("subscribe to %s's control subject: %v", session, err)
	}
	if err := nc.Flush(); err != nil {
		t.Fatalf("flush the Stop's subscription: %v", err)
	}
}

func releaseOneExec(t *testing.T, database *store.Store, what, sql string, args ...any) int64 {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return tag.RowsAffected()
}

func releaseOneScan(t *testing.T, database *store.Store, what, sql string, args []any, into ...any) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), sql, args...).Scan(into...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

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

func releaseOneCount(t *testing.T, database *store.Store, what, sql string, args ...any) int {
	t.Helper()
	var count int
	releaseOneScan(t, database, what, sql, args, &count)
	return count
}

type releaseOneAttempt struct {
	Attempt int     `json:"attempt"`
	Target  string  `json:"target"`
	State   string  `json:"state"`
	Session *string `json:"session_id"`
	Reply   *string `json:"reply_id"`
	Error   *string `json:"error"`
}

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

func runReleaseOneCensusTick(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := graphcensus.WriteOwedObjectNodes(testwait.Context(t), database, 8); err != nil {
		t.Fatalf("the head's census tick: %v", err)
	}
}

func forgetReleaseOnePasses(t *testing.T, database *store.Store) {
	t.Helper()
	releaseOneExec(t, database, "forget the periods the leased loops served", `delete from duty_passes`)
}

func awaitReleaseOnePassRecorded(t *testing.T, database *store.Store, lease, what string) {
	t.Helper()
	testwait.Until(t, what+": a pass of "+lease+" to be recorded", func() (int, bool) {
		passes := releaseOneCount(t, database, "count "+lease+"'s recorded passes",
			`select count(*) from duty_passes where lease = $1 or lease like $1 || '/%'`, lease)
		return passes, passes > 0
	})
}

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

var releaseOneFoldedTables = []string{"search_coverage_counts", "search_coverage_deltas"}

func releaseOneQuietTables(t *testing.T, database *store.Store, span time.Duration) map[string]string {
	t.Helper()
	first := releaseOneTableDigests(t, database)
	testwait.Span(t, span, "a table a serving process writes on its own clock shows only as a change between two digests: nothing announces the write, and the processes' timers run in other processes, which synctest does not reach")
	second := releaseOneTableDigests(t, database)
	quiet := map[string]string{}
	for table, digest := range second {
		if first[table] == digest && !slices.Contains(releaseOneFoldedTables, table) {
			quiet[table] = digest
		}
	}
	return quiet
}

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

func releaseOneMovedPost(t *testing.T, database *store.Store, id string) bool {
	t.Helper()
	return releaseOneCount(t, database, "read the comment of "+id, `select count(*) from comments where id = $1::uuid`, id) == 1
}

func releaseOneShapes(t *testing.T, database *store.Store, issue string, sessions [3]string, role string) storetest.MessageShapes {
	t.Helper()
	return storetest.SeedMessageShapes(t, database, storetest.MessageShapesOn{
		IssueKey: issue, Login: dispatchTestLogin, Sessions: sessions, Role: role,
	})
}

const releaseOneOnTime = 15 * time.Second

func seedReleaseOnePosts(t *testing.T, p *dispatchProcess) {
	t.Helper()
	key, _ := p.createIssueIn(t, seedProject, "The release-one seed", "# Spec\n\nThe moved posts' issue.\n")
	issueMessage := releaseOneIssueMessage(t, p, key, "A seeded issue message for the moved thread.", "session:"+seedCommenter, nil)
	direct := releaseOneDirectMessage(t, p, seedCommenter, "A seeded direct message.", "steer", nil)
	releaseOneDirectMessage(t, p, seedCommenter, "A seeded reply in the direct conversation.", "steer", &direct)
	releaseOneBroadcast(t, p, "A seeded broadcast.", seedCommenter, seedAsker)
	t.Logf("the release-one seed wrote issue message %s and direct conversation %s on %s", issueMessage, direct, key)
}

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

type releaseOneCarried struct {
	shapes     storetest.MessageShapes
	sessions   [3]string
	role       string
	issue      string
	pending    string
	stranded   string
	strandedTo string
}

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

func releaseOneLapseClaims(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	releaseOneExec(t, database, "lapse the attempts' claims", `
		update message_deliveries set claimed_at = now() - interval '5 minutes', created_at = created_at - interval '5 minutes'
		where message_id = any($1::uuid[]) and state = 'pending'`, posts)
}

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
		releaseOneAwaitPasses(t, roll.database, releaseOneDeliverySweepLease, 3, "the sweeps after the carried attempts' sends")
		for post := range want {
			requireReleaseOneKeysOnce(t, roll, post, "the carried attempt")
		}
		if base != nil {
			for _, leg := range []struct {
				post, what string
				status     int
				code       string
			}{
				{carried.pending, "the carried direct post", http.StatusForbidden, "THREAD_FORBIDDEN"},
				{carried.shapes[storetest.ShapeIssueMessage][0], "the carried issue message to nobody", http.StatusNotFound, "COMMENT_NOT_FOUND"},
			} {
				before := releaseOnePostRows(t, roll.database, leg.post)
				retry := releaseOneCall(t, base, http.MethodPost, "/api/v1/comments/"+leg.post+"/deliveries",
					map[string]any{"delivery": "steer", "target": "session:" + carried.sessions[0]}, asReleaseOnePerson())
				if retry.status != leg.status || retry.code() != leg.code {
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

func releaseOneSendsSince(roll *releaseOneRoll, post string, count int) []releaseOneSend {
	sends := roll.listener.sendsOf(post, "")
	if len(sends) <= count {
		return nil
	}
	return sends[count:]
}

func requireReleaseOneRetryOnce(t *testing.T, roll *releaseOneRoll, post string, count int, sender, want, what string) {
	t.Helper()
	releaseOneAwaitPasses(t, roll.database, releaseOneDeliverySweepLease, 3, what)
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
