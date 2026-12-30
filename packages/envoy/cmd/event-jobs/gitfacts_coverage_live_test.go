package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const coverageBase = `CREATE TABLE events.code_repositories (
    version UInt32,
    project LowCardinality(String),
    repository String,
    former_names Array(String),
    start_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree
ORDER BY (version, project, repository);
CREATE TABLE events.github_deliveries (
    fact_key String,
    repository String,
    kind LowCardinality(String),
    action LowCardinality(String),
    number UInt64,
    received_at DateTime64(3, 'UTC'),
    written_at DateTime64(3, 'UTC'),
    payload String,
    repository_id UInt64
) ENGINE = ReplicatedReplacingMergeTree(written_at)
ORDER BY fact_key;
CREATE TABLE IF NOT EXISTS events.git_merge_proofs (
    repo String,
    sha String,
    first_parent String,
    repository_id Nullable(UInt64),
    pr_state LowCardinality(String),
    pr Nullable(UInt64),
    merged_at Nullable(DateTime64(3, 'UTC')),
    evidence LowCardinality(String),
    files Array(Tuple(
        old_path String,
        new_path String,
        status LowCardinality(String),
        before_count Nullable(UInt32),
        after_count Nullable(UInt32),
        complete UInt8,
        declarations Array(Tuple(
            side LowCardinality(String),
            kind LowCardinality(String),
            name Nullable(String),
            count UInt32)),
        reason LowCardinality(String))),
    run_at DateTime64(3, 'UTC')
) ENGINE = ReplicatedReplacingMergeTree(run_at)
ORDER BY (repo, sha)`

const coverageGrants = `GRANT SELECT, INSERT ON events.git_merge_fact_versions TO events_git;
GRANT SELECT, INSERT ON events.git_merge_publications TO events_git;
GRANT SELECT, INSERT ON events.git_merge_repository_projects TO events_git;
GRANT SELECT ON events.git_merge_newest TO events_git;
GRANT SELECT ON events.git_merge_coverage TO events_git;
GRANT SELECT ON events.git_merge_registrations TO events_git`

var (
	schemaComment  = regexp.MustCompile(`(?m)^\s*--.*$`)
	coverageObject = regexp.MustCompile(`^(CREATE (TABLE|VIEW|OR REPLACE VIEW)( IF NOT EXISTS)? events\.(code_repositor|github_|git_merge_)|CREATE USER IF NOT EXISTS events_git |` +
		`GRANT .* ON (system\.(columns|replicas)|events\.(git_merge_\w+|github_pull_items)) TO events_git$)`)
)

type liveCoverage struct {
	t          *testing.T
	live       *telemetrytest.Store
	admin      []*telemetry.Client
	login      telemetry.Login
	worlds     int64
	statements []string
	root       string
}

func startLiveCoverage(t *testing.T, repositories ...string) *liveCoverage {
	t.Helper()
	l := connectLiveCoverage(t)
	for _, statement := range l.statements {
		l.exec(0, statement)
	}
	l.register(repositories...)
	return l
}

func connectLiveCoverage(t *testing.T) *liveCoverage {
	t.Helper()
	options := telemetrytest.EnvOptions()
	options.Replicas, options.WithoutCI = 2, true
	l := &liveCoverage{t: t, live: telemetrytest.Start(t, options)}
	for _, server := range l.live.Servers() {
		l.admin = append(l.admin, l.live.ServerClient(t, server, telemetrytest.Admin))
	}
	t.Cleanup(func() {
		for _, admin := range l.admin {
			if err := admin.Exec(context.WithoutCancel(t.Context()), "SYSTEM DROP CONNECTIONS CACHE"); err != nil {
				t.Error(err)
			}
		}
	})
	text := coverageBase
	for _, file := range []string{"testdata/schema.sql", "testdata/git_merge_coverage_schema.sql", "testdata/git_facts_schema.sql"} {
		read, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if found := testLoginSecret.FindStringSubmatch(string(read)); found != nil && found[1] == "events_git" {
			l.login = telemetry.Login{User: found[1], Password: found[2]}
		}
		text += ";\n" + string(read)
	}
	for statement := range strings.SplitSeq(schemaComment.ReplaceAllString(text+";\n"+coverageGrants, ""), ";") {
		if statement = strings.TrimSpace(statement); coverageObject.MatchString(statement) {
			l.statements = append(l.statements, statement)
		}
	}
	return l
}

func (l *liveCoverage) register(repositories ...string) {
	l.t.Helper()
	for _, repository := range repositories {
		l.exec(0, "INSERT INTO events.code_repositories (version, project, repository, former_names, start_at) VALUES (1, "+quote(coverageProject)+", "+
			quote(repository)+", [], "+quote(minute(0).Format(millisLayout))+")")
	}
	l.sync("code_repositories")
}

func (l *liveCoverage) exec(server int, statement string) {
	l.t.Helper()
	if err := l.admin[server].Exec(l.t.Context(), statement); err != nil {
		l.t.Fatalf("%s: %v", statement, err)
	}
}

func (l *liveCoverage) stopMerges() {
	l.t.Helper()
	for server := range l.admin {
		l.exec(server, "SYSTEM STOP MERGES events.git_merge_proofs")
	}
}

func (l *liveCoverage) sync(table string) {
	l.t.Helper()
	for server := range l.admin {
		l.exec(server, "SYSTEM SYNC REPLICA events."+table)
	}
}

func (l *liveCoverage) store() *replicatedCoverageStore {
	s := &replicatedCoverageStore{quorumTimeout: 20 * time.Second, settleFor: 20 * time.Second, pause: 20 * time.Millisecond, members: map[string]string{}}
	for _, server := range l.live.Servers() {
		s.members[l.live.QueryOn(l.t, server, telemetrytest.Admin, "SELECT replica_name FROM system.replicas WHERE database = 'events' AND table = 'git_merge_publications'")] = server
		s.replicas = append(s.replicas, replicaClient{address: server, client: l.live.ServerClient(l.t, server, l.login)})
	}
	return s
}

func (l *liveCoverage) impatientStore() *replicatedCoverageStore {
	s := l.store()
	s.quorumTimeout, s.settleFor = time.Second, time.Second
	return s
}

func (l *liveCoverage) insertProof(server, quorum int, row sourceRow) {
	l.t.Helper()
	text, err := json.Marshal(row)
	if err != nil {
		l.t.Fatal(err)
	}
	l.exec(server, "INSERT INTO events.git_merge_proofs SETTINGS deduplicate_insert = 'disable', async_insert = 0, insert_quorum_parallel = 0, insert_quorum = "+
		strconv.Itoa(quorum)+" FORMAT JSONEachRow\n"+string(text))
}

func (l *liveCoverage) world(t *testing.T, repository string) *coverageWorld {
	t.Helper()
	w := newCoverageWorldOf(t, repository)
	l.worlds++
	w.id += l.worlds
	w.github.id = w.id
	store := l.store()
	w.job.coverage.store = store
	w.onWrite = func(row sourceRow) { l.insertProof(0, 2, row) }
	w.onRead = func() {
		stream := quote(repository)
		var err error
		w.store.publications, err = rowsOf[publicationRow](t.Context(), store.replicas[1].client, "SELECT "+columnNames(publicationRow{})+
			" FROM events.git_merge_publications WHERE repo = "+stream+" AND phase = 'commit' ORDER BY seq"+committedRows)
		if err != nil {
			t.Fatal(err)
		}
		w.store.stored, err = rowsOf[storedFact](t.Context(), store.replicas[1].client, "SELECT "+columnNames(coverageFactRow{})+
			", content FROM events.git_merge_fact_versions WHERE repository_id = "+strconv.FormatInt(w.id, 10)+" ORDER BY source_run_at"+committedRows)
		if err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func (l *liveCoverage) begin(t *testing.T, repository string) (w *coverageWorld, first, second string) {
	t.Helper()
	w = l.world(t, repository)
	first = w.land(1, 10)
	second = w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 1, 0))
	w.mustRun(60)
	w.want("0..45 complete", "#1 ref_update no_lean_or_rocq_file | #2 ref_update complete")
	return w, first, second
}

func (l *liveCoverage) served(t *testing.T, repository string) []string {
	t.Helper()
	answers, failed := make([]string, len(l.admin)), make([]error, len(l.admin))
	var group sync.WaitGroup
	for n, replica := range l.store().replicas {
		group.Go(func() {
			answers[n], failed[n] = replica.client.Query(t.Context(), "SELECT seq, served, fault FROM events.git_merge_newest WHERE repo = "+quote(repository)+" FORMAT TabSeparatedRaw")
			answers[n] = strings.TrimSuffix(answers[n], "\n")
		})
	}
	group.Wait()
	if err := errors.Join(failed...); err != nil {
		t.Fatal(err)
	}
	return answers
}

func (l *liveCoverage) wantServed(t *testing.T, repository, want string) {
	t.Helper()
	for n, got := range l.served(t, repository) {
		if got != strings.ReplaceAll(want, " ", "\t") {
			t.Errorf("events.git_merge_newest on replica %d answers %q, want %q", n+1, got, want)
		}
	}
}

func (l *liveCoverage) rival(w *coverageWorld) publicationRow {
	row := w.newest()
	row.Seq, row.BaseVersion, row.Version = row.Seq+1, row.Version, uuid.NewString()
	return row
}

func claimOf(row publicationRow) publicationRow {
	row.Phase, row.Facts, row.Segments = "claim", []namedFact{}, []coverageInterval{}
	return row
}

func wantRefusal(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Fatalf("err = %v, want one that says %q", err, text)
	}
}

func TestMergeCoverageCommitsLive(t *testing.T) {
	repository := func(name string) string { return "example-org/coverage-" + name }
	l := startLiveCoverage(t, repository("stopped"), repository("pending"), repository("claim"))
	ctx := t.Context()
	const one = "#1 ref_update no_lean_or_rocq_file"

	t.Run("AStoppedAttemptsClaimBlocksNothing", func(t *testing.T) {
		w := l.world(t, repository("stopped"))
		w.land(1, 10)
		w.mustRun(60)
		if err := l.store().send(ctx, claimOf(l.rival(w))); err != nil {
			t.Fatal(err)
		}
		l.wantServed(t, w.repo, "1 0 newer_receipt_unresolved")
		w.mustRun(120)
		w.want("0..105 complete", one)
		l.wantServed(t, w.repo, "2 1 ")
	})

	t.Run("APendingCommitStopsTheRun", func(t *testing.T) {
		w := l.world(t, repository("pending"))
		w.land(1, 10)
		w.mustRun(60)
		rival, store := l.rival(w), l.store()
		if err := store.send(ctx, claimOf(rival)); err != nil {
			t.Fatal(err)
		}
		l.exec(1, "SYSTEM STOP FETCHES events.git_merge_publications")
		if err := l.impatientStore().send(ctx, rival); !telemetry.IsCode(err, 319) {
			t.Fatalf("the rival's commit = %v, want an unknown status", err)
		}
		wantRefusal(t, w.run(120), "is unresolved")
		if len(w.github.requests) != 0 {
			t.Fatalf("%d GitHub requests while a commit is unresolved, want none", len(w.github.requests))
		}
		unreachable := l.store()
		unreachable.replicas[0].client = telemetry.NewClient("http://127.0.0.1:1", l.login)
		if seq, err := unreachable.newestCommit(ctx, coverageStream{coverageProject, w.repo}); err == nil {
			t.Fatalf("the newest commit is %d while the replica that holds the pending one cannot be read; want a refusal", seq)
		}
		if err := unreachable.open(ctx); err == nil {
			t.Fatal("the pass opened with a replica that cannot be read")
		}
		if seq, err := (&replicatedCoverageStore{replicas: store.replicas[1:]}).newestCommit(ctx, coverageStream{coverageProject, w.repo}); err != nil || seq != 1 {
			t.Fatalf("control: the replica without the pending commit answers %d, %v; want 1 alone", seq, err)
		}
		if err := l.impatientStore().send(ctx, claimOf(l.rival(w))); !telemetry.IsCode(err, unsatisfiedQuorum) {
			t.Fatalf("a claim while a commit waits for its quorum = %v, want code %d, as insert_quorum_parallel = 0 gives", err, unsatisfiedQuorum)
		}
		l.exec(1, "SYSTEM START FETCHES events.git_merge_publications")
		testwait.Until(t, "the pending commit on both replicas", func() (string, bool) {
			got := strings.Join(l.served(t, w.repo), " and ")
			return got, got == "2\t0\tpublication_unconfirmed and 2\t0\tpublication_unconfirmed"
		})
		w.mustRun(180)
		w.want("0..165 complete", one)
		if newest := w.newest(); newest.Seq != 3 || newest.BaseVersion != rival.Version {
			t.Fatalf("publication %d follows %s, want number 3 after the rival's", newest.Seq, newest.BaseVersion)
		}
		confirmed := claimOf(rival)
		confirmed.Phase = "confirm"
		if owned, err := store.owned(ctx, confirmed); err != nil || owned != receiptOwned {
			t.Fatalf("the confirmation of the rival's commit is %s, %v; want it on every replica before the next run follows it", owned, err)
		}
		l.wantServed(t, w.repo, "3 1 ")
	})

	t.Run("AnUnconfirmedClaimSendsNoCommit", func(t *testing.T) {
		w := l.world(t, repository("claim"))
		w.land(1, 10)
		w.mustRun(60)
		patient := w.job.coverage.store
		w.job.coverage.store = l.impatientStore()
		l.exec(1, "SYSTEM STOP FETCHES events.git_merge_publications")
		wantRefusal(t, w.run(120), "claim number 2")
		held := l.live.QueryOn(t, l.live.Servers()[0], telemetrytest.Admin, "SELECT groupArray((seq, phase)) FROM (SELECT seq, phase FROM events.git_merge_publications WHERE repo = "+
			quote(w.repo)+" ORDER BY seq, phase)")
		if held != "[(1,'claim'),(1,'commit'),(1,'confirm'),(2,'claim')]" {
			t.Fatalf("the first replica holds %s, want the claim of number 2 alone", held)
		}
		l.exec(1, "SYSTEM START FETCHES events.git_merge_publications")
		l.sync("git_merge_publications")
		w.land(3, 110)
		l.exec(1, "SYSTEM STOP FETCHES events.git_merge_fact_versions")
		wantRefusal(t, w.run(180), "git_merge_fact_versions")
		l.wantServed(t, w.repo, "1 0 newer_receipt_unresolved")
		l.exec(1, "SYSTEM START FETCHES events.git_merge_fact_versions")
		l.sync("git_merge_fact_versions")
		w.job.coverage.store = patient
		w.mustRun(240)
		w.want("0..225 complete", one+" | #3 ref_update no_lean_or_rocq_file")
		l.wantServed(t, w.repo, "2 1 ")
	})
}

func TestMergeCoverageStatesLive(t *testing.T) {
	const repository, grown, two = "example-org/coverage-states", "example-org/coverage-grown", "#2 ref_update complete"
	l := startLiveCoverage(t, repository, grown)

	t.Run("AReplicaRegisteredDuringTheRunStopsTheCommit", func(t *testing.T) {
		w := l.world(t, grown)
		w.land(1, 10)
		w.mustRun(60)
		next, server := l.rival(w), l.live.Servers()[1]
		ofTable := " WHERE database = 'events' AND table = 'git_merge_publications'"
		path := l.live.QueryOn(t, server, telemetrytest.Admin, "SELECT zookeeper_path FROM system.replicas"+ofTable)
		key := l.live.QueryOn(t, server, telemetrytest.Admin, "SELECT sorting_key FROM system.tables"+ofTable)
		l.exec(1, "CREATE TABLE default.third_publications AS events.git_merge_publications ENGINE = ReplicatedMergeTree("+quote(path)+", 'replica-3') PARTITION BY project ORDER BY ("+key+") SETTINGS enable_block_number_column = 1")
		l.exec(1, "SYSTEM STOP FETCHES default.third_publications")
		wantRefusal(t, l.store().publish(t.Context(), next, nil, nil, w.store.stored), "no address reaches [replica-3]")
		if newest := w.newest(); newest.Seq != 1 {
			t.Fatalf("publication %d is committed while a replica that nothing reads is registered", newest.Seq)
		}
		if err := l.store().send(t.Context(), next); err != nil {
			t.Fatal(err)
		}
		_, err := l.store().base(t.Context(), coverageStream{coverageProject, w.repo})
		wantRefusal(t, err, "no address reaches [replica-3]")
		l.wantServed(t, w.repo, "2 0 publication_unconfirmed")
		l.exec(1, "DROP TABLE default.third_publications SYNC")
		w.mustRun(120)
		w.want("0..105 complete", "#1 ref_update no_lean_or_rocq_file")
	})

	t.Run("EveryStateIsServedByBothReplicas", func(t *testing.T) {
		w := l.world(t, repository)
		w.github.activity = nil
		w.land(1, 10)
		w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 65536, 4294967295))
		w.mustRun(60)
		w.want("0..10+1ms ref_log_gap | 10+1ms..45 complete", "#1 unproven incomplete? | "+two)
		l.wantServed(t, w.repo, "1 1 ")
		before := w.tip
		w.commit("direct", 50, map[string]string{leanFile: leanText + "-- more\n"})
		w.enter(refPush, before, w.tip, 50)
		w.write(w.source(w.tip, before, unreadFile(leanFile, "lean_timeout"), 51))
		w.list(7, "elsewhere", 55).base = ""
		w.mustRun(120)
		w.want("0..10+1ms ref_log_gap | 10+1ms..50+1ms complete | 50+1ms..105 pull_base_unknown", "#1 unproven incomplete? | "+two+" | direct push incomplete")
		l.wantServed(t, w.repo, "2 1 ")
		w.github.pulls = slices.Delete(w.github.pulls, 1, 3)
		w.mustRun(180)
		l.wantServed(t, w.repo, "3 1 ")
		w.github.refuse["repository"] = 404
		w.mustRun(240)
		l.wantServed(t, w.repo, "4 1 ")
		clear(w.github.refuse)
		w.git("", "-C", w.bare, "update-ref", "refs/heads/dev", w.tip)
		w.github.branch = "dev"
		w.github.otherRefs = map[string][]refEntry{"refs/heads/dev": {{id: 900, kind: refCreated, before: noCommit, after: w.tip, at: minute(200)}}}
		w.mustRun(300)
		l.wantServed(t, w.repo, "5 1 ")
		if got := w.newest(); got.Ref != "refs/heads/dev" || len(got.Segments) < 4 {
			t.Fatalf("publication %d has ref %s and %d intervals", got.Seq, got.Ref, len(got.Segments))
		}
		for n, server := range l.live.Servers() {
			if got := l.live.QueryOn(t, server, telemetrytest.Admin, "SELECT groupArray(project) FROM events.git_merge_repository_projects WHERE repository_id = "+
				strconv.FormatInt(w.id, 10)); got != "['"+coverageProject+"']" {
				t.Errorf("replica %d has the names %s of the repository after five publications, want its project once", n+1, got)
			}
		}
	})
}

func TestMergeCoveragePublicationsLive(t *testing.T) {
	repository := func(name string) string { return "example-org/coverage-" + name }
	l := startLiveCoverage(t, repository("raced"), repository("stray"))
	ctx := t.Context()

	t.Run("OneOfTwoAttemptsOwnsANumber", func(t *testing.T) {
		w := l.world(t, repository("raced"))
		w.land(1, 10)
		w.mustRun(60)
		first, second := l.rival(w), l.rival(w)
		a, b := l.store(), l.store()
		slices.Reverse(b.replicas)
		for store, row := range map[*replicatedCoverageStore]publicationRow{a: first, b: second} {
			if err := store.send(ctx, claimOf(row)); err != nil {
				t.Fatal(err)
			}
		}
		for store, row := range map[*replicatedCoverageStore]publicationRow{a: first, b: second} {
			if owned, err := store.owned(ctx, claimOf(row)); err != nil || owned != receiptOwned {
				t.Fatalf("a claim is %s, %v; want both attempts to hold theirs", owned, err)
			}
		}
		if err := a.send(ctx, first); err != nil {
			t.Fatal(err)
		}
		if err := b.send(ctx, second); err != nil {
			t.Fatalf("the second commit = %v; want the success that stores nothing", err)
		}
		mine, errMine := a.owned(ctx, first)
		other, errOther := b.owned(ctx, second)
		if mine != receiptOwned || other != receiptLost || errMine != nil || errOther != nil {
			t.Fatalf("the commits are %s (%v) and %s (%v); want the first owned and the second lost", mine, errMine, other, errOther)
		}
		base, err := a.base(ctx, coverageStream{coverageProject, w.repo})
		if err != nil {
			t.Fatal(err)
		}
		attempts := []publicationRow{first, second}
		results := make([]error, len(attempts))
		var group sync.WaitGroup
		for n, store := range []*replicatedCoverageStore{a, b} {
			attempts[n].Seq, attempts[n].BaseVersion, attempts[n].Version = 3, first.Version, uuid.NewString()
			group.Go(func() { results[n] = store.publish(ctx, attempts[n], nil, nil, base.facts) })
		}
		group.Wait()
		if (results[0] == nil) == (results[1] == nil) {
			t.Fatalf("two attempts at number 3 gave %v and %v; want one success", results[0], results[1])
		}
		l.wantServed(t, w.repo, "3 1 ")
	})

	t.Run("AStrayFactIsNotCarried", func(t *testing.T) {
		w := l.world(t, repository("stray"))
		w.land(1, 10)
		w.mustRun(60)
		named := w.newest().Facts[0].FactID
		n := slices.IndexFunc(w.store.stored, func(f storedFact) bool { return f.FactID == named })
		strays := []coverageFactRow{w.store.stored[n].coverageFactRow, w.store.stored[n].coverageFactRow}
		strays[0].FactID, strays[1].FactID = "00000000-0000-4000-8000-000000000000", "ffffffff-ffff-4fff-bfff-ffffffffffff"
		if err := l.store().insert(ctx, factRows, "deduplicate_insert = 'disable'", "", rowsBody(strays)); err != nil {
			t.Fatal(err)
		}
		w.mustRun(120)
		if got := w.newest().Facts; len(got) != 1 || got[0].FactID != named {
			t.Fatalf("the publication names %v; want only the fact its base names, %s", got, named)
		}
		l.wantServed(t, w.repo, "2 1 ")
	})

	t.Run("ARenameFollowsTheNewestOfTheFormerName", func(t *testing.T) {
		stream := coverageStream{coverageProject, repository("raced")}
		read, err := l.store().base(ctx, stream)
		if err != nil {
			t.Fatal(err)
		}
		attempt := func(repo string, seq uint64, base *basePublication) publicationRow {
			row := base.publicationRow
			row.Repo, row.Seq, row.BaseVersion, row.Version = repo, seq, base.Version, uuid.NewString()
			return row
		}
		if err := l.store().publish(ctx, attempt(stream.Repo, read.Seq+1, read), nil, nil, read.facts); err != nil {
			t.Fatal(err)
		}
		renamed := coverageStream{coverageProject, repository("renamed")}
		wantRefusal(t, l.store().publish(ctx, attempt(renamed.Repo, 1, read), read, nil, read.facts), "so no commit was sent")
		if newest, err := l.store().newestCommit(ctx, renamed); err != nil || newest != 0 {
			t.Fatalf("the newest commit of the new name is %d, %v; want none", newest, err)
		}
		if read, err = l.store().base(ctx, stream); err != nil {
			t.Fatal(err)
		}
		if err := l.store().publish(ctx, attempt(renamed.Repo, 1, read), read, nil, read.facts); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("ALoginThatCannotSetTheReadIsRefused", func(t *testing.T) {
		login := telemetry.Login{User: "coverage_readonly", Password: "readonly"}
		l.exec(0, "CREATE USER IF NOT EXISTS "+login.User+" IDENTIFIED WITH sha256_password BY '"+login.Password+"' SETTINGS readonly = 1")
		l.exec(0, "GRANT SELECT ON events.* TO "+login.User)
		store := l.store()
		for n, server := range l.live.Servers() {
			store.replicas[n].client = l.live.ServerClient(t, server, login)
		}
		if _, err := store.newestCommit(ctx, coverageStream{coverageProject, repository("raced")}); err == nil {
			t.Fatal("a readonly login read the newest commit, and it cannot ask for a sequential read")
		}
	})
}

func TestMergeCoverageBasesLive(t *testing.T) {
	repository := func(name string) string { return "example-org/bases-" + name }
	l := startLiveCoverage(t, repository("source"), repository("base"), repository("between"))
	ctx := t.Context()
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update complete"

	t.Run("ASourceWithoutItsClaimIsNotCarriedFrom", func(t *testing.T) {
		w := l.world(t, repository("source"))
		w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 1, 0))
		for _, at := range []int{60, 120, 180} {
			w.mustRun(at)
		}
		base := &basePublication{publicationRow: w.newest()}
		if named := base.Facts[0]; base.Seq != 3 || named != w.store.publications[0].Facts[0] {
			t.Fatalf("control: publication %d names %v, want number 3 with the fact of number 1", base.Seq, named)
		}
		if claimed, err := l.store().sourcesClaimed(ctx, base); err != nil || !claimed {
			t.Fatalf("control: the source's claim is found = %t, %v", claimed, err)
		}
		l.exec(0, "ALTER TABLE events.git_merge_publications DELETE WHERE repo = "+quote(w.repo)+" AND seq = 1 AND phase = 'claim' SETTINGS mutations_sync = 2")
		if claimed, err := l.store().sourcesClaimed(ctx, base); err != nil || claimed {
			t.Fatalf("the source's claim is found = %t, %v, after it is gone", claimed, err)
		}
		w.mustRun(240)
		w.want("0..225 publication_unusable", two)
		if newest := w.newest(); newest.BaseVersion != "" || slices.Contains(newest.Facts, base.Facts[0]) {
			t.Fatalf("the publication follows %q and names %v; want a new start with a fact of its own", newest.BaseVersion, newest.Facts)
		}
		w.mustRun(300)
		w.want("0..285 complete", two)
		l.wantServed(t, w.repo, "5 1 ")
	})

	t.Run("AWrongBaseIsNotContinued", func(t *testing.T) {
		w := l.world(t, repository("base"))
		w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 1, 0))
		w.mustRun(60)
		wrong := l.rival(w)
		wrong.BaseVersion = uuid.NewString()
		for _, row := range []publicationRow{claimOf(wrong), wrong} {
			if err := l.store().send(ctx, row); err != nil {
				t.Fatal(err)
			}
		}
		base := &basePublication{publicationRow: wrong}
		if receipts, err := l.store().receipts(ctx, base); err != nil || len(receipts) != 5 || base.follows(receipts) {
			t.Fatalf("receipts = %v, %v; want the claims and commits of numbers 1 and 2 and the confirmation of number 1, which do not follow each other", receipts, err)
		}
		w.mustRun(120)
		w.want("0..105 publication_unusable", two)
		w.mustRun(180)
		w.want("0..165 complete", two)
		l.wantServed(t, w.repo, "4 1 ")
	})

	t.Run("AResultOlderThanThePublishedOne", func(t *testing.T) {
		w, first, second := l.begin(t, repository("between"))
		w.write(w.source(second, first, provenFile(leanFile, 1, 0), 70))
		w.mustRun(120)
		w.want("0..105 complete", one+" | "+two)
		if last := w.store.stored[len(w.store.stored)-1]; last.SHA != second || *last.SourceRunAt != stampOf(minute(70)) {
			t.Fatalf("the newest fact is of %s at %s; want the second merge's with the time of minute 70", last.SHA, last.SourceRunAt.time())
		}
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 65))
		w.mustRun(180)
		w.want("0..165 complete", one+" | "+two)
		l.exec(0, "ALTER TABLE events.git_merge_proofs DELETE WHERE repo = "+quote(w.repo)+" AND sha = "+quote(second)+" SETTINGS mutations_sync = 2")
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 65))
		wantRefusal(t, w.run(240), "proofs_conflict")
		wrong := l.rival(w)
		wrong.BaseVersion = uuid.NewString()
		for _, row := range []publicationRow{claimOf(wrong), wrong} {
			if err := l.store().send(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		wantRefusal(t, w.run(300), "proofs_conflict")
		w.want("0..10+1ms publication_unusable | 10+1ms..285 proofs_conflict", one+" | #2 ref_update incomplete?")
		wantRefusal(t, w.run(360), "proofs_conflict")
		w.want("0..10+1ms complete | 10+1ms..345 proofs_conflict", one+" | #2 ref_update incomplete?")
	})
}

func (l *liveCoverage) compactProofs(t *testing.T, repository, sha string, confirmed, survivor int) {
	t.Helper()
	read := func(want func(final, sequential string) string) {
		t.Helper()
		for _, final := range []string{"FINAL", ""} {
			for _, sequential := range []string{"1", "0"} {
				for n, replica := range l.store().replicas {
					got, err := replica.client.Query(t.Context(), "SELECT arraySort(groupArray(files.after_count[1])) FROM events.git_merge_proofs "+final+
						" WHERE repo = "+quote(repository)+" AND sha = "+quote(sha)+" SETTINGS select_sequential_consistency = "+sequential+" FORMAT TabSeparatedRaw")
					if err != nil || strings.TrimSpace(got) != want(final, sequential) {
						t.Fatalf("control: the read %q with sequential consistency %s on replica %d gives %q, %v; want %s", final, sequential, n+1, got, err, want(final, sequential))
					}
				}
			}
		}
	}
	first, last := "["+strconv.Itoa(confirmed)+"]", "["+strconv.Itoa(survivor)+"]"
	unmerged, err := l.store().replicas[0].client.Query(t.Context(), "SELECT arraySort(groupArray(files.after_count[1])) FROM events.git_merge_proofs WHERE repo = "+
		quote(repository)+" AND sha = "+quote(sha)+" FORMAT TabSeparatedRaw")
	if err != nil || !strings.Contains(unmerged, "0") || !strings.Contains(unmerged, "1") {
		t.Fatalf("control: the rows before the merge give %q, %v; want both results", unmerged, err)
	}
	read(func(final, sequential string) string {
		switch {
		case sequential == "1" && confirmed != survivor:
			return first
		case final == "FINAL":
			return last
		}
		return strings.TrimSpace(unmerged)
	})
	for server := range l.admin {
		l.exec(server, "SYSTEM START MERGES events.git_merge_proofs")
	}
	testwait.Until(t, "one part of events.git_merge_proofs on both replicas", func() (string, bool) {
		for server := range l.admin {
			l.exec(server, "OPTIMIZE TABLE events.git_merge_proofs FINAL")
		}
		l.sync("git_merge_proofs")
		var parts []string
		for _, server := range l.live.Servers() {
			parts = append(parts, l.live.QueryOn(t, server, telemetrytest.Admin, "SELECT count() FROM system.parts WHERE active AND database = 'events' AND table = 'git_merge_proofs'"))
		}
		return strings.Join(parts, " and "), strings.Join(parts, " and ") == "1 and 1"
	})
	read(func(_, sequential string) string {
		if sequential == "1" && confirmed != survivor {
			return "[]"
		}
		return last
	})
}

func TestMergeCoverageSourcesLive(t *testing.T) {
	repository := func(name string) string { return "example-org/sources-" + name }
	l := startLiveCoverage(t, repository("tie"), repository("hidden"), repository("behind"))
	const one, two, tied = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update complete", "#2 ref_update incomplete"
	t.Run("AConflictThatAMergeRemoved", func(t *testing.T) {
		w := l.world(t, repository("tie"))
		l.stopMerges()
		first := w.land(1, 10)
		second := w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 1, 1))
		w.write(w.source(second, first, provenFile(leanFile, 1, 0), 21))
		w.github.refuse["repository"] = 404
		w.mustRun(60)
		w.want("0..45 repository_unreadable", "")
		clear(w.github.refuse)
		l.compactProofs(t, w.repo, second, 0, 0)
		wantRefusal(t, w.run(120), "proofs_conflict")
		w.want("0..10+1ms complete | 10+1ms..105 proofs_conflict", one+" | "+tied)
		wrong := l.rival(w)
		wrong.BaseVersion = uuid.NewString()
		for _, row := range []publicationRow{claimOf(wrong), wrong} {
			if err := l.store().send(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
		wantRefusal(t, w.run(180), "proofs_conflict")
		w.want("0..10+1ms publication_unusable | 10+1ms..165 proofs_conflict", one+" | "+tied)
		w.write(w.source(second, first, provenFile(leanFile, 1, 0), 190))
		w.mustRun(240)
		w.want("0..225 complete", one+" | "+two)
		l.wantServed(t, w.repo, "5 1 ")
	})
	t.Run("AConflictWithARowWithoutAQuorum", func(t *testing.T) {
		w := l.world(t, repository("hidden"))
		l.stopMerges()
		first := w.land(1, 10)
		second := w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 1, 1))
		l.insertProof(0, 0, w.source(second, first, provenFile(leanFile, 1, 0), 21))
		l.exec(1, "SYSTEM SYNC REPLICA events.git_merge_proofs LIGHTWEIGHT")
		w.github.refuse["repository"] = 404
		w.mustRun(60)
		clear(w.github.refuse)
		l.compactProofs(t, w.repo, second, 1, 0)
		wantRefusal(t, w.run(120), "proofs_replicas_differ")
		w.want("0..10 complete", "")
		w.land(3, 130)
		wantRefusal(t, w.run(180), "proofs_conflict")
		w.want("0..10+1ms complete | 10+1ms..130 proofs_conflict | 130..165 complete", one+" | "+tied+" | #3 ref_update no_lean_or_rocq_file")
	})
	t.Run("AReplicaThatIsBehind", func(t *testing.T) {
		w, first, second := l.begin(t, repository("behind"))
		path := l.live.QueryOn(t, l.live.Servers()[0], telemetrytest.Admin, "SELECT zookeeper_path FROM system.replicas WHERE database = 'events' AND table = 'git_merge_proofs'")
		l.exec(0, "CREATE TABLE default.third_proofs AS events.git_merge_proofs ENGINE = ReplicatedReplacingMergeTree("+quote(path)+", 'replica-3', run_at) ORDER BY (repo, sha)")
		l.exec(0, "SYSTEM STOP MERGES default.third_proofs")
		l.stopMerges()
		l.exec(1, "SYSTEM STOP FETCHES events.git_merge_proofs")
		l.insertProof(0, 2, w.source(second, first, provenFile(leanFile, 1, 1), 21))
		l.insertProof(0, 2, w.source(second, first, provenFile(leanFile, 1, 0), 21))
		wantRefusal(t, w.run(120), "REPLICA_IS_NOT_IN_QUORUM")
		if newest := w.newest(); newest.Seq != 1 {
			t.Fatalf("publication %d is committed from a replica that is behind", newest.Seq)
		}
		l.exec(0, "DROP TABLE default.third_proofs SYNC")
		l.exec(1, "SYSTEM START FETCHES events.git_merge_proofs")
		l.exec(1, "SYSTEM SYNC REPLICA events.git_merge_proofs LIGHTWEIGHT")
		l.compactProofs(t, w.repo, second, 0, 0)
		wantRefusal(t, w.run(180), "proofs_conflict")
		w.write(w.source(second, first, provenFile(leanFile, 1, 0), 190))
		w.mustRun(240)
		w.want("0..225 complete", one+" | "+two)
	})
	t.Run("AConflictThatOneReplicaLacks", func(t *testing.T) {
		at, store := stampOf(minute(1)), l.impatientStore()
		if err := l.store().name(t.Context(), coverageProject, []uint64{1}); err != nil {
			t.Fatal(err)
		}
		store.members = map[string]string{"one": store.replicas[0].address}
		l.exec(1, "SYSTEM STOP FETCHES events.git_merge_fact_versions")
		wantRefusal(t, store.remember(t.Context(), []coverageFactRow{{Project: coverageProject, RepositoryID: 1, SHA: "lacking", FactID: uuid.NewString(), Version: uuid.NewString(),
			Kind: kindConflict, Boundary: boundarySource, FirstParent: "parent", ProofRule: proofRule, SourceRunAt: &at, Evidence: resultIncomplete, Files: []coverageFile{}}}),
			"of the 1 new facts")
		l.exec(1, "SYSTEM START FETCHES events.git_merge_fact_versions")
	})
}

func TestMergeCoverageProofsLive(t *testing.T) {
	repository := func(name string) string { return "example-org/proofs-" + name }
	l := startLiveCoverage(t, repository("lag"), repository("new"), repository("missing"), repository("refused"))
	l.exec(0, "ALTER USER "+l.login.User+" SETTINGS async_insert = 0 READONLY, insert_quorum_parallel = 0 READONLY")
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update complete"
	onOne := func(t *testing.T, row sourceRow) {
		t.Helper()
		l.exec(1, "SYSTEM STOP FETCHES events.git_merge_proofs")
		l.insertProof(0, 0, row)
	}
	onBoth := func(t *testing.T) {
		t.Helper()
		l.exec(1, "SYSTEM START FETCHES events.git_merge_proofs")
		l.exec(1, "SYSTEM SYNC REPLICA events.git_merge_proofs LIGHTWEIGHT")
	}
	t.Run("AResultWithoutAQuorumAfterPublication", func(t *testing.T) {
		w, first, second := l.begin(t, repository("lag"))
		l.stopMerges()
		onOne(t, w.source(second, first, provenFile(leanFile, 1, 1), 70))
		wantRefusal(t, w.run(120), "proofs_replicas_differ")
		w.want("0..45 proofs_replicas_differ | 45..105 complete", one+" | "+two)
		onBoth(t)
		wantRefusal(t, w.run(180), "proofs_replicas_differ")
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 190))
		w.mustRun(240)
		w.want("0..225 complete", one+" | "+two)
		l.wantServed(t, w.repo, "4 1 ")
	})
	t.Run("AResultWithoutAQuorumBeforePublication", func(t *testing.T) {
		w, _, second := l.begin(t, repository("new"))
		third := w.commit("#3", 50, map[string]string{leanFile: leanText + "-- more\n"})
		w.enter(refPullMerge, second, third, 50)
		w.list(3, third, 50)
		w.mustRun(120)
		w.want("0..50 complete", one+" | "+two)
		onOne(t, w.source(third, second, provenFile(leanFile, 0, 0), 125))
		onBoth(t)
		w.mustRun(180)
		w.want("0..50 complete", one+" | "+two)
		w.write(w.source(third, second, provenFile(leanFile, 0, 0), 185))
		w.mustRun(240)
		w.want("0..225 complete", one+" | "+two+" | #3 ref_update complete")
	})
	t.Run("ARowTheWriterSkipped", func(t *testing.T) {
		w := l.world(t, repository("missing"))
		covered := func() string {
			return l.live.QueryOn(t, l.live.Servers()[1], telemetrytest.Admin, "SELECT groupArray((toString(covered_until), state)) FROM events.git_merge_coverage WHERE (repo, seq) IN "+
				"(SELECT repo, seq FROM events.git_merge_newest WHERE served AND repo = "+quote(w.repo)+")")
		}
		first := w.land(1, 10)
		w.mustRun(60)
		skipped := w.commit("#2", 50, map[string]string{leanFile: leanText})
		w.enter(refPullMerge, first, skipped, 50)
		w.list(2, skipped, 50)
		w.land(3, 60)
		wantRefusal(t, w.run(120), "source_row_missing")
		w.want("0..50 complete", one)
		if got, want := covered(), "[('"+minute(50).Format(millisLayout)+"','complete')]"; got != want {
			t.Fatalf("the coverage served is %s; want %s, up to the merge without a row", got, want)
		}
		w.write(w.source(skipped, first, provenFile(leanFile, 1, 0), 130))
		w.mustRun(180)
		w.want("0..165 complete", one+" | "+two+" | #3 ref_update no_lean_or_rocq_file")
		l.wantServed(t, w.repo, "3 1 ")
	})
	t.Run("AnUnreadableReplicaOrOlderTable", func(t *testing.T) {
		w := l.world(t, repository("refused"))
		w.land(1, 10)
		store := w.job.coverage.store.(*replicatedCoverageStore)
		reachable := store.replicas[1].client
		store.replicas[1].client = telemetry.NewClient("http://127.0.0.1:1", l.login)
		if _, err := store.proofs(t.Context(), []string{w.repo}); err == nil {
			t.Fatal("the proof results were read with one replica unreachable")
		}
		if err := w.run(60); err == nil || len(w.github.requests) != 0 {
			t.Fatalf("run = %v after %d GitHub requests; want a refusal before any", err, len(w.github.requests))
		}
		store.replicas[1].client = reachable
		l.exec(0, "DROP TABLE events.git_merge_proofs SYNC")
		l.exec(0, "CREATE TABLE events.git_merge_proofs (repo String, sha String, first_parent String, repository_id Nullable(UInt64), evidence String,"+
			" files Array(Tuple(old_path String, new_path String, status String, before_count Nullable(UInt32), after_count Nullable(UInt32), complete UInt8)),"+
			" run_at DateTime64(3, 'UTC')) ENGINE = ReplicatedReplacingMergeTree(run_at) ORDER BY (repo, sha)")
		wantRefusal(t, w.run(120), "not v5")
		if len(w.github.requests) != 0 {
			t.Fatalf("%d GitHub requests against a store without v5 rows, want none", len(w.github.requests))
		}
	})
}

func TestMergeCoverageResultsLive(t *testing.T) {
	repository := func(name string) string { return "example-org/results-" + name }
	l := startLiveCoverage(t, repository("conflict"), repository("older"), repository("v4"))
	l.exec(0, "ALTER USER "+l.login.User+" SETTINGS async_insert = 0 READONLY, insert_quorum_parallel = 0 READONLY")
	const one, two = "#1 ref_update no_lean_or_rocq_file", "#2 ref_update complete"
	t.Run("TwoResultsAtOneRun", func(t *testing.T) {
		w, first, second := l.begin(t, repository("conflict"))
		l.stopMerges()
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 21))
		w.write(w.source(second, first, provenFile(leanFile, 1, 0), 21))
		wantRefusal(t, w.run(120), "proofs_conflict")
		w.want("0..45 proofs_conflict | 45..105 complete", one+" | #2 ref_update incomplete")
		l.wantServed(t, w.repo, "2 1 ")
		l.compactProofs(t, w.repo, second, 0, 0)
		wantRefusal(t, w.run(180), "proofs_conflict")
		w.want("0..10+1ms complete | 10+1ms..45 proofs_conflict | 45..165 complete", one+" | #2 ref_update incomplete")
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 190))
		w.mustRun(240)
		w.want("0..225 complete", one+" | "+two)
	})
	t.Run("AChangedResultWithoutALaterRun", func(t *testing.T) {
		w, first, second := l.begin(t, repository("older"))
		l.exec(0, "ALTER TABLE events.git_merge_proofs DELETE WHERE repo = "+quote(w.repo)+" AND sha = "+quote(second)+" SETTINGS mutations_sync = 2")
		w.write(w.source(second, first, provenFile(leanFile, 1, 1), 15))
		wantRefusal(t, w.run(120), "proofs_conflict")
		w.want("0..45 proofs_conflict | 45..105 complete", one+" | #2 ref_update incomplete?")
		l.wantServed(t, w.repo, "2 1 ")
	})
	t.Run("ARowThatIsNotV5", func(t *testing.T) {
		w := l.world(t, repository("v4"))
		w.land(1, 10)
		w.landFiles(2, 20, map[string]string{leanFile: leanText}, proofResult{Evidence: "complete", Files: []coverageFile{}})
		wantRefusal(t, w.run(60), "proofs_unsupported")
		w.want("0..10+1ms complete | 10+1ms..45 proofs_unsupported", one+" | #2 ref_update incomplete?")
	})
}

func TestMergeCoverageMovesOlderLive(t *testing.T) {
	coverageMovesLive(t, "older", false)
}

func TestMergeCoverageMovesTiedLive(t *testing.T) {
	coverageMovesLive(t, "tied", true)
}

func coverageMovesLive(t *testing.T, name string, tied bool) {
	const moved = "MOVED"
	for _, stays := range []bool{false, true} {
		repository := fmt.Sprintf("example-org/moves-%s-%t", name, stays)
		t.Run(repository, func(t *testing.T) {
			l := startLiveCoverage(t, repository)
			w := l.world(t, repository)
			if tied {
				l.stopMerges()
			}
			w.losesTheNewestResult(t, tied, func(sha string) {
				if tied {
					l.compactProofs(t, repository, sha, 0, 0)
					return
				}
				l.exec(0, "ALTER TABLE events.git_merge_proofs DELETE WHERE repo = "+quote(repository)+" AND sha = "+quote(sha)+" SETTINGS mutations_sync = 2")
			})
			if stays {
				wantRefusal(t, w.run(180), "proofs_conflict")
				if tied {
					w.want("0..10+1ms complete | 10+1ms..165 proofs_conflict", "#1 ref_update no_lean_or_rocq_file | #2 ref_update incomplete")
				} else {
					w.want("0..105 proofs_conflict | 105..165 complete", "#1 ref_update no_lean_or_rocq_file | #2 ref_update incomplete?")
				}
				return
			}
			before := l.served(t, repository)
			if !strings.HasSuffix(before[0], "\t1\t") {
				t.Fatalf("control: the publication before the move is %q, want it served", before[0])
			}
			l.exec(0, "INSERT INTO events.code_repositories (version, project, repository, former_names, start_at) VALUES (2, "+quote(moved)+", "+
				quote(repository)+", [], "+quote(minute(0).Format(millisLayout))+")")
			l.sync("code_repositories")
			for _, at := range []int{180, 240} {
				err := w.run(at)
				w.project = moved
				w.want("0.."+strconv.Itoa(at-15)+" published_elsewhere", "")
				if err != nil {
					t.Fatal(err)
				}
			}
			for n, replica := range l.store().replicas {
				got, err := replica.client.Query(t.Context(), "SELECT project, fault, served FROM events.git_merge_newest ORDER BY project FORMAT TabSeparatedRaw")
				if want := coverageProject + "\tpublished_elsewhere\t0\n" + moved + "\tpublished_elsewhere\t0\n"; err != nil || got != want {
					t.Errorf("events.git_merge_newest on replica %d answers %q, %v; want %q", n+1, got, err, want)
				}
			}
		})
	}
}

func TestMergeCoverageNamesLive(t *testing.T) {
	const repository, unnamed = "example-org/coverage-names", 990001
	l := startLiveCoverage(t, repository)
	w := l.world(t, repository)
	w.land(1, 10)
	w.mustRun(60)
	ctx, id, row := t.Context(), uint64(unnamed), l.rival(w)
	fact := w.store.stored[0].coverageFactRow
	fact.RepositoryID, fact.FactID, fact.Version = id, uuid.NewString(), uuid.NewString()
	row.RepositoryID, row.Facts, row.Segments = &id, []namedFact{}, []coverageInterval{{RegistrationVersion: 1, RepositoryID: &id, Ref: row.Ref, From: stampOf(minute(0)), Until: stampOf(minute(1)), State: "partial", Reason: "ref_log_gap"}}
	confirmation := claimOf(row)
	confirmation.Phase = "confirm"
	rows := map[string]func(s *replicatedCoverageStore) error{
		"claim":  func(s *replicatedCoverageStore) error { return s.send(ctx, claimOf(row)) },
		"commit": func(s *replicatedCoverageStore) error { return s.send(ctx, row) },
		"confirmation": func(s *replicatedCoverageStore) error {
			return s.insert(ctx, publicationRows, "deduplicate_insert = 'disable'", "", rowsBody([]publicationRow{confirmation}))
		},
		"fact": func(s *replicatedCoverageStore) error {
			return s.insert(ctx, factRows, "deduplicate_insert = 'disable'", "", rowsBody([]coverageFactRow{fact}))
		},
	}
	refused := func(when string) {
		t.Helper()
		for n := range l.admin {
			store := l.store()
			store.replicas[0] = store.replicas[n]
			for what, send := range rows {
				if err := send(store); !telemetry.IsCode(err, 469) || !strings.Contains(err.Error(), "`named`") {
					t.Errorf("%s, a %s through replica %d = %v; want a refusal by the constraint named", when, what, n+1, err)
				}
			}
			if got := l.live.QueryOn(t, l.live.Servers()[n], telemetrytest.Admin, "SELECT (SELECT count() FROM "+publicationRows+" WHERE repository_id = 990001) + (SELECT count() FROM "+
				factRows+" WHERE repository_id = 990001)"); got != "0" {
				t.Errorf("%s, replica %d holds %s of the refused rows", when, n+1, got)
			}
		}
	}
	refused("without a name")
	name := string(rowsBody([]repositoryName{{id, coverageProject}}))
	for _, quorum := range []string{"0", "1"} {
		err := l.store().replicas[0].client.Exec(ctx, "INSERT INTO "+nameRows+" SETTINGS async_insert = 0, insert_quorum = "+quorum+", insert_quorum_parallel = 0 FORMAT JSONEachRow\n"+name)
		if !telemetry.IsCode(err, 469) || !strings.Contains(err.Error(), "`on_every_replica`") {
			t.Errorf("a name with a quorum of %s = %v; want a refusal by the constraint on_every_replica", quorum, err)
		}
	}
	for n, replica := range l.store().replicas {
		err := replica.client.Exec(ctx, "INSERT INTO "+nameRows+" SETTINGS async_insert = 0, insert_quorum = 0, insert_quorum_parallel = 0, "+
			"additional_table_filters = {'system.replicas': '0'} FORMAT JSONEachRow\n"+name)
		if !telemetry.IsCode(err, 469) || !strings.Contains(err.Error(), "`on_every_replica`") {
			t.Errorf("a name without a quorum through replica %d, with a filter that hides the replicas = %v; want a refusal by the constraint on_every_replica", n+1, err)
		}
		if got := l.live.QueryOn(t, l.live.Servers()[n], telemetrytest.Admin, "SELECT count() FROM "+nameRows+" WHERE repository_id = 990001"); got != "0" {
			t.Errorf("replica %d holds %s names that were refused, want none", n+1, got)
		}
	}
	l.exec(1, "SYSTEM STOP FETCHES "+nameRows)
	var unconfirmed *unconfirmedInsert
	if err := l.impatientStore().name(ctx, coverageProject, []uint64{id}); !errors.As(err, &unconfirmed) {
		t.Errorf("a name that one replica does not fetch = %v; want an unconfirmed insert", err)
	}
	refused("while one replica alone holds the name")
	l.exec(1, "SYSTEM START FETCHES "+nameRows)
	if err := l.store().name(ctx, coverageProject, []uint64{id}); err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"fact", "claim", "commit", "confirmation"} {
		if err := rows[what](l.store()); err != nil {
			t.Errorf("a %s once every replica holds the name = %v; want it stored", what, err)
		}
	}
	l.wantServed(t, w.repo, "2 1 ")
}

var (
	coverageTable  = regexp.MustCompile(`^CREATE TABLE(?: IF NOT EXISTS)? events\.(\w+) \(`)
	coverageEngine = regexp.MustCompile(`(ENGINE = Replicated\w*MergeTree)(?:\(([^)]*)\))?`)
)

func (l *liveCoverage) onReplica(statement, replica string) string {
	table := coverageTable.FindStringSubmatch(statement)
	if table == nil {
		return statement
	}
	return coverageEngine.ReplaceAllStringFunc(statement, func(engine string) string {
		parts := coverageEngine.FindStringSubmatch(engine)
		arguments := quote(l.root+"/"+table[1]) + ", " + quote(replica)
		if parts[2] != "" {
			arguments += ", " + parts[2]
		}
		return parts[1] + "(" + arguments + ")"
	})
}

func startReplaceableCoverage(t *testing.T, repositories ...string) *liveCoverage {
	t.Helper()
	l := connectLiveCoverage(t)
	l.root = "/clickhouse/tables/coverage_" + uuid.NewString()
	for server := range l.admin {
		l.exec(server, "DROP DATABASE events SYNC")
	}
	for server := range l.admin {
		l.exec(server, "CREATE DATABASE events ENGINE = Atomic")
		for _, statement := range l.statements {
			l.exec(server, l.onReplica(statement, "replica-"+strconv.Itoa(server+1)))
		}
	}
	l.register(repositories...)
	return l
}

const publicationsTable = "git_merge_publications"

var replaceableTables = []string{publicationsTable, "git_merge_fact_versions", "git_merge_repository_projects"}

func (l *liveCoverage) replace(ctx context.Context, replica, late string) error {
	var statements []string
	for _, table := range replaceableTables {
		statements = append(statements, "DROP TABLE events."+table+" SYNC")
	}
	for _, table := range slices.Backward(replaceableTables) {
		for _, statement := range l.statements {
			if found := coverageTable.FindStringSubmatch(statement); found != nil && found[1] == table {
				statements = append(statements, l.onReplica(statement, replica))
			}
		}
		if table != late {
			statements = append(statements, "SYSTEM SYNC REPLICA events."+table)
		}
	}
	for _, statement := range statements {
		if err := l.admin[1].Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

func (l *liveCoverage) relayed(t *testing.T, before func()) *replicatedCoverageStore {
	t.Helper()
	store := l.impatientStore()
	direct := store.replicas[0].client
	var once sync.Once
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		statement, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		if strings.HasPrefix(string(statement), "INSERT INTO "+publicationRows+" ") && strings.Contains(string(statement), `"phase":"confirm"`) {
			once.Do(before)
		}
		answer, err := direct.Query(r.Context(), string(statement))
		var refusal *telemetry.Error
		if errors.As(err, &refusal) {
			w.Header().Set("X-ClickHouse-Exception-Code", strconv.Itoa(refusal.Code))
			w.WriteHeader(refusal.Status)
			answer = refusal.Detail
		} else if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			answer = err.Error()
		}
		if _, err := io.WriteString(w, answer); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(relay.Close)
	store.replicas[0].client = telemetry.NewClient(relay.URL, l.login)
	return store
}

func (l *liveCoverage) unconfirmed(t *testing.T, repository string) (*coverageWorld, coverageStream) {
	t.Helper()
	w := l.world(t, repository)
	w.land(1, 10)
	w.mustRun(60)
	second := l.rival(w)
	for _, row := range []publicationRow{claimOf(second), second} {
		if err := l.store().send(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	l.wantServed(t, repository, "2 0 publication_unconfirmed")
	return w, coverageStream{coverageProject, repository}
}

func (l *liveCoverage) wantRows(t *testing.T, repository, want string) {
	t.Helper()
	for n, server := range l.live.Servers() {
		if got := l.live.QueryOn(t, server, telemetrytest.Admin, "SELECT arrayStringConcat(groupArray(row), ' ') FROM (SELECT toString(seq) || ' ' || phase AS row FROM "+publicationRows+
			" WHERE repo = "+quote(repository)+" ORDER BY seq, phase)"); got != want {
			t.Errorf("replica %d holds the rows %q of %s, want %q", n+1, got, repository, want)
		}
	}
}

const (
	twoConfirmed   = "1 claim 1 commit 1 confirm 2 claim 2 commit 2 confirm"
	threeConfirmed = twoConfirmed + " 3 claim 3 commit 3 confirm"
)

func TestMergeCoverageReplacementsLive(t *testing.T) {
	repository := func(name string) string { return "example-org/replaced-" + name }
	l := startReplaceableCoverage(t, repository("control"), repository("before"), repository("between"), repository("steady"))
	ctx := t.Context()
	steady := l.world(t, repository("steady"))
	steady.land(1, 10)
	steady.mustRun(60)

	t.Run("ControlTheSameReplicas", func(t *testing.T) {
		w, stream := l.unconfirmed(t, repository("control"))
		if base, err := l.store().base(ctx, stream); err != nil || base.Seq != 2 || base.fault != "" {
			t.Fatalf("the recovery = %+v, %v; want number 2 without a fault", base, err)
		}
		l.wantServed(t, w.repo, "2 1 ")
	})

	t.Run("BeforeTheConfirmation", func(t *testing.T) {
		w, stream := l.unconfirmed(t, repository("before"))
		recovering := l.store()
		if err := l.replace(ctx, "replica-3", ""); err != nil {
			t.Fatal(err)
		}
		_, err := recovering.base(ctx, stream)
		wantRefusal(t, err, "and the run began with")
		l.wantServed(t, w.repo, "2 0 publication_unconfirmed")
		l.wantRows(t, w.repo, strings.TrimSuffix(twoConfirmed, " 2 confirm"))
		l.wantServed(t, steady.repo, "1 1 ")
		w.mustRun(120)
		l.wantServed(t, w.repo, "3 1 ")
		l.wantRows(t, w.repo, threeConfirmed)
		l.wantServed(t, steady.repo, "1 1 ")
	})

	t.Run("BetweenTheCheckAndTheConfirmation", func(t *testing.T) {
		w, stream := l.unconfirmed(t, repository("between"))
		recovering := l.relayed(t, func() {
			if err := l.replace(ctx, "replica-4", ""); err != nil {
				t.Error(err)
			}
		})
		recovering.quorumTimeout, recovering.settleFor = 20*time.Second, 20*time.Second
		base, err := recovering.base(ctx, stream)
		if err != nil || base.Seq != 2 || base.fault != "" {
			t.Fatalf("the recovery = %+v, %v; want number 2, which the new replica holds too", base, err)
		}
		l.wantServed(t, w.repo, "2 1 ")
		l.wantRows(t, w.repo, twoConfirmed)
		l.wantServed(t, steady.repo, "1 1 ")
		wantRefusal(t, recovering.publish(ctx, l.rival(w), nil, nil, base.facts), "and the run began with")
		if newest := w.newest(); newest.Seq != 2 {
			t.Fatalf("number %d is committed by a run whose replicas were replaced, want none after number 2", newest.Seq)
		}
		w.mustRun(120)
		l.wantServed(t, w.repo, "3 1 ")
		l.wantServed(t, steady.repo, "1 1 ")
	})
}

func TestMergeCoverageLateReplacementsLive(t *testing.T) {
	repository := func(name string) string { return "example-org/late-" + name }
	l := startReplaceableCoverage(t, repository("behind"), repository("held"), repository("steady"))
	ctx := t.Context()
	steady := l.world(t, repository("steady"))
	steady.land(1, 10)
	steady.mustRun(60)

	t.Run("TheNewReplicaHasNoRowsYet", func(t *testing.T) {
		w, stream := l.unconfirmed(t, repository("behind"))
		recovering := l.relayed(t, func() {
			err := l.admin[0].Exec(ctx, "SYSTEM STOP REPLICATED SENDS "+publicationRows)
			if err := errors.Join(err, l.replace(ctx, "replica-3", publicationsTable)); err != nil {
				t.Error(err)
			}
		})
		_, err := recovering.base(ctx, stream)
		wantRefusal(t, err, "the confirmation of number 2 is unresolved")
		for _, repo := range []struct{ name, first string }{{w.repo, "2\t1\t"}, {steady.repo, "1\t1\t"}} {
			if got := l.served(t, repo.name); got[0] != repo.first || got[1] != "" {
				t.Errorf("%s is %q while the new replica has no rows; want %q and no answer", repo.name, got, repo.first)
			}
		}
		if err := w.run(120); err == nil {
			t.Error("a run published while one replica has no rows")
		}
		l.exec(0, "SYSTEM START REPLICATED SENDS "+publicationRows)
		l.sync(publicationsTable)
		testwait.Until(t, "both replicas to serve the recovered publication", func() (string, bool) {
			got := strings.Join(l.served(t, w.repo), " and ")
			return got, got == "2\t1\t and 2\t1\t"
		})
		l.wantRows(t, w.repo, twoConfirmed)
		w.mustRun(180)
		l.wantServed(t, w.repo, "3 1 ")
		l.wantServed(t, steady.repo, "1 1 ")
	})

	t.Run("TheConfirmationArrivesAfterTheNextRun", func(t *testing.T) {
		w, stream := l.unconfirmed(t, repository("held"))
		reached, release, answered := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		let := sync.OnceFunc(func() { close(release) })
		defer let()
		late := l.relayed(t, func() {
			close(reached)
			<-release
		})
		go func() {
			_, err := late.base(ctx, stream)
			answered <- err
		}()
		select {
		case <-reached:
		case err := <-answered:
			t.Fatalf("the recovery = %v before it sent its confirmation", err)
		}
		if err := l.replace(ctx, "replica-4", ""); err != nil {
			t.Fatal(err)
		}
		w.mustRun(120)
		l.wantServed(t, w.repo, "3 1 ")
		let()
		wantRefusal(t, <-answered, "changed while it was read")
		l.wantServed(t, w.repo, "3 1 ")
		l.wantRows(t, w.repo, threeConfirmed)

		again := l.rival(w)
		again.Seq = 2
		for _, row := range []publicationRow{claimOf(again), again} {
			if err := late.send(ctx, row); err != nil {
				t.Errorf("a late %s of number 2 = %v; want the success that stores nothing", row.Phase, err)
			}
		}
		l.wantServed(t, w.repo, "3 1 ")
		l.wantRows(t, w.repo, threeConfirmed)
		l.wantServed(t, steady.repo, "1 1 ")
	})
}

func (l *liveCoverage) readerView(t *testing.T) (view string) {
	t.Helper()
	const name, scope = "events.git_merge_served", "getSettingOrDefault('SQL_git_merge_project', '')"
	view = name + "_example"
	for _, statement := range l.statements {
		if !strings.HasPrefix(statement, "CREATE OR REPLACE VIEW "+name) {
			continue
		}
		if strings.Count(statement, scope) != 1 {
			t.Fatalf("%s takes its project from %s not once", name, scope)
		}
		for server := range l.admin {
			l.exec(server, strings.Replace(strings.Replace(statement, name, view, 1), scope, quote(coverageProject), 1))
		}
		return view
	}
	t.Fatalf("the schema has no view %s", name)
	return ""
}

func TestMergeCoverageCopiesLive(t *testing.T) {
	const disputed, steady, named = "example-org/copied-disputed", "example-org/copied-steady", "git_merge_repository_projects"
	l := startReplaceableCoverage(t, disputed, steady)
	ctx, view := t.Context(), l.readerView(t)
	w, other := l.world(t, disputed), l.world(t, steady)
	for _, world := range []*coverageWorld{w, other} {
		world.land(1, 10)
		world.mustRun(60)
	}
	read := func(server int, statement string) string {
		t.Helper()
		return l.live.QueryOn(t, l.live.Servers()[server], telemetrytest.Admin, statement)
	}
	answers := func(server int) string {
		t.Helper()
		return read(server, "SELECT arrayStringConcat(groupArray(answer), ', ') FROM (SELECT concat(repo, ' ', toString(served), ' ', fault) AS answer FROM "+view+" ORDER BY repo)")
	}
	reach := func(when, want string) {
		t.Helper()
		testwait.Until(t, "both replicas to answer a reader "+when, func() (string, bool) {
			got := []string{answers(0), answers(1)}
			for n, answer := range got {
				if strings.Contains(answer, disputed+" 1 ") && !strings.Contains(want, disputed+" 1 ") {
					t.Fatalf("%s replica %d serves %q, want %q", when, n+1, answer, want)
				}
			}
			return strings.Join(got, " and "), got[0] == want && got[1] == want
		})
	}
	reach("after the first run", disputed+" 1 , "+steady+" 1 ")
	id := uint64(w.id)
	if err := l.store().name(ctx, "OTHER", []uint64{id}); err != nil {
		t.Fatal(err)
	}
	const right = disputed + " 0 withheld, " + steady + " 1 "
	reach("after another project named the first repository", right)

	l.exec(0, "SYSTEM STOP REPLICATED SENDS "+nameRows)
	if err := l.replace(ctx, "replica-3", named); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "both replicas to be members again", func() (string, bool) {
		got := read(1, "SELECT concat(toString(active_replicas), ' of ', toString(total_replicas)) FROM system.replicas WHERE database = 'events' AND table = "+quote(named))
		return got, got == "2 of 2"
	})
	store := l.store()
	slices.Reverse(store.replicas)
	if err := store.insert(ctx, nameRows, "deduplicate_insert = 'disable'", "", rowsBody([]repositoryName{{id, coverageProject}})); err != nil {
		t.Fatal(err)
	}
	projects := "SELECT arrayStringConcat(arraySort(groupUniqArray(toString(project))), ' ') FROM " + nameRows + " WHERE repository_id = " + strconv.FormatUint(id, 10)
	if got := read(1, projects); got != coverageProject {
		t.Fatalf("the new replica has the names %q of the first repository, want %s alone", got, coverageProject)
	}
	if got := read(1, "SELECT concat(toString(served), ' ', fault, registration) FROM events.git_merge_newest WHERE repo = "+quote(disputed)); got != "1 " {
		t.Errorf("control: events.git_merge_newest on the new replica answers %q, want it served: the other project's name is not there", got)
	}
	if got, want := answers(1), disputed+" 0 withheld, "+steady+" 0 withheld"; got != want {
		t.Errorf("while a name is missing the new replica answers a reader %q, want %q", got, want)
	}
	if got := answers(0); strings.Contains(got, disputed+" 1 ") {
		t.Errorf("while a name is missing on the new replica the other one answers a reader %q, want %s withheld", got, disputed)
	}
	l.exec(0, "SYSTEM START REPLICATED SENDS "+nameRows)
	reach("after the names arrived", right)
	if got, want := read(1, projects), coverageProject+" OTHER"; got != want {
		t.Errorf("the new replica has the names %q of the first repository, want %q", got, want)
	}
}
