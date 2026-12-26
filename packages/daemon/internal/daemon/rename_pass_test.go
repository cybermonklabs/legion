package daemon

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const renameFrom, renameTo = "sjawhar/legion", "cybermonklabs/legion"

type renameSeed struct {
	key, repo, branch string
	check, note       bool
}

func seedRenameRecords(t *testing.T, pool *store.Pool, project string, seeds ...renameSeed) {
	t.Helper()
	ctx := context.Background()
	records := record.NewStore()
	opened := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	closed := opened.Add(time.Hour)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for at, seed := range seeds {
			if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: seed.key, Project: project, Tree: seed.key, Title: seed.key,
				Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", HandedOver: true, Rank: "A",
				LastDispatchSeq: 1, Repo: seed.repo, DefaultBranch: "main", GitHubRepo: seed.repo}, phase.Done); err != nil {
				return err
			}
			if seed.branch != "" {
				number := 700 + at
				if seed.branch == "release/shared" {
					number = 7
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: seed.key, Repo: seed.repo, Number: number,
					Branch: seed.branch, HeadSHA: "head", State: record.PullRequestMerged}); err != nil {
					return err
				}
			}
			if seed.check {
				if err := records.PutProductionCheck(ctx, tx, record.ProductionCheck{Issue: seed.key, Project: project, Tree: seed.key,
					Repo: seed.repo, Number: 7, OpenedAt: opened, BoundAt: closed, Role: claim.RoleImplementer, Looks: 1,
					ClosedAt: &closed, Outcome: record.CheckRecorded}); err != nil {
					return err
				}
			}
			if seed.note {
				if err := records.PutRepoNote(ctx, tx, record.RepoNote{Issue: seed.key, ResolvedRepo: seed.repo, Note: "noted", PostedAt: opened}); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the issues of the rename pass: %v", err)
	}
}

func storedRepositoryNames(t *testing.T, pool *store.Pool, key string) map[string]string {
	t.Helper()
	names := map[string]string{}
	for _, read := range []struct{ column, sql string }{
		{"issues.repo", "select repo from issues where key = $1"},
		{"issues.github_repo", "select github_repo from issues where key = $1"},
		{"pull_requests.repo", "select repo from pull_requests where issue = $1"},
		{"production_checks.repo", "select repo from production_checks where issue = $1"},
		{"repo_notes.resolved_repo", "select resolved_repo from repo_notes where issue = $1"},
		{"cleared_pull_requests.repo", "select repo from cleared_pull_requests where issue = $1"},
	} {
		var name string
		switch err := pool.QueryRow(context.Background(), read.sql, key).Scan(&name); err {
		case nil:
			names[read.column] = name
		case pgx.ErrNoRows:
		default:
			t.Fatalf("read %s of %s: %v", read.column, key, err)
		}
	}
	return names
}

func namedAll(names map[string]string, repo string) bool {
	for _, name := range names {
		if name != repo {
			return false
		}
	}
	return len(names) > 0
}

type renameLine struct {
	Level   string         `json:"level"`
	Msg     string         `json:"msg"`
	Table   string         `json:"table"`
	Written int            `json:"written"`
	Failed  int            `json:"failed"`
	Left    map[string]int `json:"left"`
	Issue   string         `json:"issue"`
	From    string         `json:"from"`
	To      string         `json:"to"`
	Kept    string         `json:"kept"`
	Branch  string         `json:"branch"`
	Reason  string         `json:"reason"`
	Error   string         `json:"error"`
}

func renameLines(t *testing.T, logged, msg string) []renameLine {
	t.Helper()
	var lines []renameLine
	for text := range strings.SplitSeq(logged, "\n") {
		if !strings.Contains(text, msg) {
			continue
		}
		var line renameLine
		if err := json.Unmarshal([]byte(text), &line); err != nil {
			t.Fatalf("decode the log line %s: %v", text, err)
		}
		if line.Msg == msg {
			lines = append(lines, line)
		}
	}
	return lines
}

type renameTableTally struct {
	written, failed, left int
}

func renameTables(t *testing.T, logged string) map[string]renameTableTally {
	t.Helper()
	tables := map[string]renameTableTally{}
	for _, line := range renameLines(t, logged, renameTableLine) {
		tables[line.Table] = renameTableTally{written: line.Written, failed: line.Failed, left: line.Left[renameFrom]}
	}
	return tables
}

func renameBoot(t *testing.T, cfg config.Config, logged *syncBuffer) *daemon {
	t.Helper()
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{missing: map[string]bool{"implement " + renameFrom: true, "review " + renameFrom: true}}
	o.githubAPI = newNamedGitHub(t, map[string]string{renameFrom: "301 " + renameTo, renameTo: renameTo + "@main"}).url
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logged, nil)))
	if got := renameTables(t, logged.String()); len(got) != len(record.RenameTables) {
		t.Fatalf("the boot's rename pass logged the tables %+v by /healthz, want each of %v", got, record.RenameTables)
	}
	return d
}

func transferredRepositories() *repositories {
	repos := newRepositories("LEGION", transferredLegion)
	repos.fill(ghrepo.MustParse(renameTo))
	answerInstalled(repos, renameFrom, false)
	return repos
}

func TestTheBootWritesEachRenamesNewNameOverItsOldOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := workflowConfigOn(t, workflowNATS(t), liveTreeBoard)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename(renameFrom, "CyberMonkLabs/Legion"))
	p := cfg.Project
	seedRenameRecords(t, pool, p,
		renameSeed{key: p + "-1", repo: renameFrom, branch: "legion/" + p + "-1", check: true, note: true},
		renameSeed{key: p + "-2", repo: renameFrom, branch: "release/shared"},
		renameSeed{key: p + "-3", repo: renameTo, branch: "release/shared"},
		renameSeed{key: p + "-4", repo: "SJAWHAR/Legion"},
		renameSeed{key: p + "-6", repo: "acme/widgets", branch: "legion/" + p + "-6", check: true, note: true},
	)
	if _, err := pool.Exec(context.Background(), `insert into repo_notes (issue, resolved_repo, note, posted_at) values ($1, $2, 'not admitted', now())`,
		p+"-9", renameFrom); err != nil {
		t.Fatal(err)
	}
	for issue, repo := range map[string]string{p + "-1": "SJAWHAR/Legion", p + "-6": "acme/widgets"} {
		if _, err := pool.Exec(context.Background(), `insert into cleared_pull_requests (repo, number, issue, head_updated_at, cleared_at)
			values ($1, 6, $2, now(), now())`, repo, issue); err != nil {
			t.Fatal(err)
		}
	}

	var logged syncBuffer
	d := renameBoot(t, cfg, &logged)
	stored := map[string]map[string]string{}
	for _, key := range []string{p + "-1", p + "-2", p + "-3", p + "-4", p + "-9"} {
		stored[key] = storedRepositoryNames(t, pool, key)
		if names := stored[key]; !namedAll(names, renameTo) {
			t.Errorf("%s's stored names after the boot = %v, want each on %s, as GitHub spells it", key, names, renameTo)
		}
	}
	if names := stored[p+"-2"]; names["pull_requests.repo"] != "" {
		t.Errorf("%s's pull request = %v, want it deleted: %s-3's holds release/shared on %s", p+"-2", names, p, renameTo)
	}
	if names := storedRepositoryNames(t, pool, p+"-6"); len(names) != 6 || !namedAll(names, "acme/widgets") {
		t.Errorf("%s's stored names = %v, want all six left on acme/widgets", p+"-6", names)
	}
	deleted := renameLines(t, logged.String(), renameDeletedLine)
	if len(deleted) != 1 || deleted[0].Issue != p+"-2" || deleted[0].Kept != p+"-3" || deleted[0].Branch != "release/shared" || deleted[0].Level != "WARN" {
		t.Errorf("deletion lines = %+v, want one WARN line naming %s-2 deleted and %s-3 kept on release/shared", deleted, p, p)
	}
	if left := renameLines(t, logged.String(), renameLeftLine); len(left) != 0 {
		t.Errorf("lines of a pair left = %+v, want none: GitHub shows the transfer", left)
	}
	want := map[string]renameTableTally{"issues": {written: 3}, "pull_requests": {written: 1}, "cleared_pull_requests": {written: 2},
		"production_checks": {written: 1}, "repo_notes": {written: 2}, "merge_snapshot": {written: 1}, "pull_request_links": {}, "outbox": {}, "review_assignments": {}}
	addEmptyHistoryRenameTallies(want)
	if got := renameTables(t, logged.String()); !reflect.DeepEqual(got, want) {
		t.Errorf("table lines of the first boot = %+v, want %+v", got, want)
	}

	d.stop()
	rebindHeldPorts(t, &cfg)
	var again syncBuffer
	renameBoot(t, cfg, &again)
	want = map[string]renameTableTally{"issues": {}, "pull_requests": {}, "cleared_pull_requests": {}, "production_checks": {}, "repo_notes": {},
		"merge_snapshot": {}, "pull_request_links": {}, "outbox": {}, "review_assignments": {}}
	addEmptyHistoryRenameTallies(want)
	if got := renameTables(t, again.String()); !reflect.DeepEqual(got, want) {
		t.Errorf("table lines of the second boot = %+v, want nothing written and nothing left", got)
	}
	if lines := renameLines(t, again.String(), renameDeletedLine); len(lines) != 0 {
		t.Errorf("deletion lines of the second boot = %+v, want none", lines)
	}
}

func TestARenameWriteThatFailsIsLoggedAndTheNextBootWritesIt(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := workflowConfigOn(t, workflowNATS(t), liveTreeBoard)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.RepositoryRenames = transferredLegion
	p := cfg.Project
	refused, written := p+"-5", p+"-7"
	seedRenameRecords(t, pool, p,
		renameSeed{key: refused, repo: renameFrom, branch: "legion/" + refused},
		renameSeed{key: written, repo: renameFrom},
	)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `create function refuse_the_rename() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses the write of %', old.issue; end $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `create trigger refuse_the_rename before update on pull_requests for each row
		when (old.issue = '`+refused+`') execute function refuse_the_rename()`); err != nil {
		t.Fatal(err)
	}

	var logged syncBuffer
	d := renameBoot(t, cfg, &logged)
	if names := storedRepositoryNames(t, pool, refused); !namedAll(names, renameFrom) {
		t.Errorf("%s's stored names after the refused write = %v, want each left on %s", refused, names, renameFrom)
	}
	if names := storedRepositoryNames(t, pool, written); !namedAll(names, renameTo) {
		t.Errorf("%s's stored names = %v, want the pass to go on and write %s", written, names, renameTo)
	}
	failed := renameLines(t, logged.String(), renameFailedLine)
	if len(failed) != 1 || failed[0].Issue != refused || failed[0].Level != "WARN" || !strings.Contains(failed[0].Error, "the test refuses the write of "+refused) {
		t.Errorf("failure lines = %+v, want one WARN line naming %s and the database's refusal", failed, refused)
	}
	want := map[string]renameTableTally{"issues": {written: 1, failed: 1, left: 1}, "pull_requests": {failed: 1, left: 1},
		"cleared_pull_requests": {}, "production_checks": {}, "repo_notes": {}, "merge_snapshot": {}, "pull_request_links": {}, "outbox": {}, "review_assignments": {}}
	addEmptyHistoryRenameTallies(want)
	if got := renameTables(t, logged.String()); !reflect.DeepEqual(got, want) {
		t.Errorf("table lines of the first boot = %+v, want %+v", got, want)
	}

	d.stop()
	if _, err := pool.Exec(ctx, "drop trigger refuse_the_rename on pull_requests"); err != nil {
		t.Fatal(err)
	}
	rebindHeldPorts(t, &cfg)
	var again syncBuffer
	renameBoot(t, cfg, &again)
	if names := storedRepositoryNames(t, pool, refused); !namedAll(names, renameTo) {
		t.Errorf("%s's stored names after the next boot = %v, want each on %s", refused, names, renameTo)
	}
	want = map[string]renameTableTally{"issues": {written: 1}, "pull_requests": {written: 1}, "cleared_pull_requests": {}, "production_checks": {},
		"repo_notes": {}, "merge_snapshot": {}, "pull_request_links": {}, "outbox": {}, "review_assignments": {}}
	addEmptyHistoryRenameTallies(want)
	if got := renameTables(t, again.String()); !reflect.DeepEqual(got, want) {
		t.Errorf("table lines of the next boot = %+v, want %+v", got, want)
	}
}

type renamePodRuntime struct{ *releaseRuntime }

func (r renamePodRuntime) IssuePod(issue string) (string, bool) {
	if _, present := r.IssueSandbox(issue); present {
		return releasedPodUID, true
	}
	return "", true
}

func TestAnIssueWithALivePodKeepsItsNamesUntilItsPodEnds(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	if _, err := rig.pool.Exec(ctx, "update issues set repo = $2, github_repo = $2 where key = $1", rig.issue.Key, renameFrom); err != nil {
		t.Fatal(err)
	}
	rig.podBuiltFrom(renameFrom)
	var logged syncBuffer
	rig.w.log = slog.New(slog.NewJSONHandler(&logged, nil))
	rig.w.repositories = transferredRepositories()
	rig.w.launched = map[string]ghbranch.Repository{strings.ToLower(rig.issue.Key): {Name: ghrepo.MustParse(renameFrom), DefaultBranch: "main"}}
	rt := renamePodRuntime{rig.rt}
	rig.runner.podEnded = rig.w.podEndsOn(rt)

	rig.w.renameAtBoot(ctx, rt)
	if names := storedRepositoryNames(t, rig.pool, rig.issue.Key); !namedAll(names, renameFrom) {
		t.Fatalf("%s's stored names after the boot = %v, want them left on %s under its live pod", rig.issue.Key, names, renameFrom)
	}
	kept := renameLines(t, logged.String(), renameKeptLine)
	if len(kept) != 1 || kept[0].Issue != rig.issue.Key || !strings.Contains(kept[0].Reason, rig.rt.sandboxName) {
		t.Fatalf("kept lines = %+v, want one naming %s and its Sandbox %s", kept, rig.issue.Key, rig.rt.sandboxName)
	}

	rig.w.releaseIdlePods(ctx)
	rig.drain(t)
	if _, suspended := rig.rt.reads(); suspended != 1 {
		t.Fatalf("Sandbox teardowns = %d, want the release's one", suspended)
	}
	if names := storedRepositoryNames(t, rig.pool, rig.issue.Key); !namedAll(names, renameTo) {
		t.Fatalf("%s's stored names after its pod's release = %v, want each on %s", rig.issue.Key, names, renameTo)
	}
	if _, held := rig.w.launched[strings.ToLower(rig.issue.Key)]; held {
		t.Fatalf("the repository kept for %s outlived its pod", rig.issue.Key)
	}
	if got := renameTables(t, logged.String())["issues"]; got != (renameTableTally{written: 1}) {
		t.Fatalf("the pod end's issues line = %+v, want one row written and none left", got)
	}
}

func TestTheNextPodAfterARenameWorksTheNewName(t *testing.T) {
	t.Parallel()
	rig := newIdleRig(t)
	ctx := context.Background()
	key := rig.issue.Key
	if _, err := rig.pool.Exec(ctx, "update issues set repo = $2, github_repo = $2 where key = $1", key, renameFrom); err != nil {
		t.Fatal(err)
	}
	rig.podBuiltFrom(renameFrom)
	rig.w.repositories = transferredRepositories()
	rig.w.liveWake = make(chan struct{}, 1)
	rig.runner.podEnded = rig.w.podEndsOn(renamePodRuntime{rig.rt})
	var atTeardown struct {
		repo string
		err  error
	}
	rig.rt.beforeAuthorize = func() {
		atTeardown.err = rig.pool.QueryRow(ctx, "select repo from issues where key = $1", key).Scan(&atTeardown.repo)
	}

	rig.w.releaseIdlePods(ctx)
	rig.drain(t)
	if read, suspended := rig.rt.reads(); suspended != 1 || len(read) != 1 {
		t.Fatalf("Sandbox teardowns = %d after %d workspace reads, want the release's one after its one read", suspended, len(read))
	}
	if atTeardown.err != nil || atTeardown.repo != renameFrom {
		t.Fatalf("at the release's teardown %s's record names %q (%v), want %s", key, atTeardown.repo, atTeardown.err, renameFrom)
	}
	if names := storedRepositoryNames(t, rig.pool, key); !namedAll(names, renameTo) {
		t.Errorf("%s's stored names after its release's pod end = %v, want each on %s", key, names, renameTo)
	}
	select {
	case <-rig.w.liveWake:
	default:
		t.Errorf("the pod end woke no read of the live records, want one: its pass wrote %s's rows", key)
	}
	rig.w.records = rig.issues
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error { return rig.w.refreshCacheRepositories(ctx, tx) }); err != nil {
		t.Fatalf("read the live records again: %v", err)
	}
	if cached := repositoryNames(rig.w.cacheRepositories()); !slices.Equal(cached, []string{renameTo}) {
		t.Errorf("the cache set after the read of the live records = %v, want [%s]", cached, renameTo)
	}

	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	launches := specs{stateDir: t.TempDir(), project: "legion", prompts: composer, appOwners: noAppOwners, repository: rig.w.issueLaunchRepository}
	spec, err := launches.SpawnSpec(ctx, rig.machine.Claim())
	if err != nil {
		t.Fatalf("build the next launch of %s: %v", rig.token, err)
	}
	if spec.Repository.String() != renameTo || spec.DefaultBranch != "main" {
		t.Errorf("the next launch's spec works %s at %s, want %s at main: the pod after the rename works the new name",
			spec.Repository, spec.DefaultBranch, renameTo)
	}
}

func TestAReleaseThatKeepsTheVolumeLeavesTheIssueOnItsOldName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		kept   bool
		want   string
		issues renameTableTally
	}{
		{name: "a release that keeps the issue's volume", kept: true, want: renameFrom, issues: renameTableTally{left: 1}},
		{name: "a release that keeps no volume", kept: false, want: renameTo, issues: renameTableTally{written: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newIdleRig(t)
			ctx := context.Background()
			key := rig.issue.Key
			if _, err := rig.pool.Exec(ctx, "update issues set repo = $2, github_repo = $2 where key = $1", key, renameFrom); err != nil {
				t.Fatal(err)
			}
			rig.podBuiltFrom(renameFrom)
			var logged syncBuffer
			rig.w.log = slog.New(slog.NewJSONHandler(&logged, nil))
			rig.w.repositories = transferredRepositories()
			rig.runner.podEnded = rig.w.podEndsOn(renamePodRuntime{rig.rt})
			if tc.kept {
				rig.rt.ScriptKeptVolume(key, time.Now().Add(-time.Hour))
			}

			rig.w.releaseIdlePods(ctx)
			rig.drain(t)
			if _, suspended := rig.rt.reads(); suspended != 1 {
				t.Fatalf("Sandbox teardowns = %d, want the release's one", suspended)
			}
			if names := storedRepositoryNames(t, rig.pool, key); !namedAll(names, tc.want) {
				t.Errorf("%s's stored names after its release's pod end = %v, want each on %s", key, names, tc.want)
			}
			kept := renameLines(t, logged.String(), renameKeptLine)
			switch {
			case tc.kept && (len(kept) != 1 || kept[0].Issue != key || kept[0].Reason != renameKeptVolume):
				t.Errorf("kept lines = %+v, want one naming %s with the reason %q", kept, key, renameKeptVolume)
			case !tc.kept && len(kept) != 0:
				t.Errorf("kept lines = %+v, want none: the runtime keeps no volume of %s", kept, key)
			}
			if got := renameTables(t, logged.String())["issues"]; got != tc.issues {
				t.Errorf("the pod end's issues line = %+v, want %+v", got, tc.issues)
			}
			if tc.kept {
				rig.rt.ScriptKeptVolume(key, time.Time{})
				rig.w.podEndsOn(renamePodRuntime{rig.rt})(ctx, []string{key})
				if names := storedRepositoryNames(t, rig.pool, key); !namedAll(names, renameTo) {
					t.Errorf("%s's stored names after a pod end with no kept volume left = %v, want each on %s", key, names, renameTo)
				}
				if got := renameTables(t, logged.String())["issues"]; got != (renameTableTally{written: 1}) {
					t.Errorf("the issues line of the pod end with no kept volume left = %+v, want one row written and none left", got)
				}
			}
		})
	}
}

type presenceRuntime struct {
	*fake.Runtime
	pods   map[string]string
	unread map[string]bool
}

func (r presenceRuntime) IssuePodImage(string) runtime.PodImage { return runtime.PodImageConfigured }

func (r presenceRuntime) IssueSandbox(string) (string, bool) { return "", false }

func (r presenceRuntime) IssuePod(issue string) (string, bool) {
	if r.unread[issue] {
		return "", false
	}
	return r.pods[issue], true
}

func TestABootKeepsEachIssueWhoseWorkspaceTheRuntimeMayStillHold(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedRenameRecords(t, pool, "LEGION",
		renameSeed{key: "LEGION-1", repo: renameFrom}, renameSeed{key: "LEGION-2", repo: renameFrom}, renameSeed{key: "LEGION-3", repo: renameFrom},
		renameSeed{key: "LEGION-4", repo: renameFrom})
	var logged syncBuffer
	w := &workflowRuntime{pool: pool, dispatchProject: "LEGION", stateDir: t.TempDir(), repositories: transferredRepositories(),
		log: slog.New(slog.NewJSONHandler(&logged, nil))}
	rt := presenceRuntime{Runtime: fake.NewRuntime(), unread: map[string]bool{"LEGION-1": true},
		pods: map[string]string{"LEGION-2": "pod-of-legion-2"}}
	rt.ScriptKeptVolume("LEGION-4", time.Now().Add(-time.Hour))
	w.renameAtBoot(context.Background(), rt)

	for key, repo := range map[string]string{"LEGION-1": renameFrom, "LEGION-2": renameFrom, "LEGION-3": renameTo, "LEGION-4": renameFrom} {
		if names := storedRepositoryNames(t, pool, key); !namedAll(names, repo) {
			t.Errorf("%s's stored names = %v, want them on %s", key, names, repo)
		}
	}
	reasons := map[string]string{}
	for _, line := range renameLines(t, logged.String(), renameKeptLine) {
		reasons[line.Issue] = line.Reason
	}
	if want := map[string]string{"LEGION-1": "the runtime cannot say whether it holds a pod of the issue",
		"LEGION-2": "the runtime holds its pod pod-of-legion-2", "LEGION-4": renameKeptVolume}; !reflect.DeepEqual(reasons, want) {
		t.Errorf("kept lines = %v, want %v", reasons, want)
	}
	if got := renameTables(t, logged.String())["issues"]; got != (renameTableTally{written: 1, left: 3}) {
		t.Errorf("issues line = %+v, want one written and the three kept left", got)
	}
}

func TestUnderTmuxAnIssueKeepsItsNamesWhileItsWorkspaceIsUnderTheOldName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	records := record.NewStore()
	until := time.Now().Add(-time.Minute)
	const spelled = "Sjawhar/Legion"
	root := record.Issue{Key: "LEGION-208", Repo: renameFrom, DefaultBranch: "main", GitHubRepo: renameFrom, Project: "LEGION", Tree: "LEGION-208",
		Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until}
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: spelled, DefaultBranch: "main", GitHubRepo: spelled, Project: "LEGION", Tree: root.Key,
		Parent: &parent, Title: "child", Phase: phase.Done, Generation: 1, Status: "done", Rank: "V"}
	putOutboxIssue(t, pool, records, root)
	putOutboxIssue(t, pool, records, child)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", root.Key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("admit the tree: %v", err)
	}
	stateDir := t.TempDir()
	located, err := workspace.Location(stateDir, ghrepo.MustParse(spelled), child.Key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(located.Dir, 0o755); err != nil {
		t.Fatal(err)
	}

	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store = st
	var logged syncBuffer
	w := &workflowRuntime{pool: pool, dispatchProject: "LEGION", stateDir: stateDir, repositories: transferredRepositories(),
		log: slog.New(slog.NewJSONHandler(&logged, nil))}
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: st,
		project: "legion", stateDir: stateDir, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runner.podEnded = w.podEndsOn(rt)

	if err := runner.execute(ctx, mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "tree_close", Tree: root.Key, Role: claim.RoleArchitect,
		Generation: 1, Linger: 1}, time.Now())); err != nil {
		t.Fatalf("close the tree: %v", err)
	}
	if names := storedRepositoryNames(t, pool, root.Key); !namedAll(names, renameTo) {
		t.Fatalf("%s's stored names after its tree's close = %v, want each on %s", root.Key, names, renameTo)
	}
	if names := storedRepositoryNames(t, pool, child.Key); !namedAll(names, spelled) {
		t.Fatalf("%s's stored names after its tree's close = %v, want them left on %s while its workspace is there", child.Key, names, spelled)
	}
	kept := renameLines(t, logged.String(), renameKeptLine)
	if len(kept) != 1 || kept[0].Issue != child.Key || !strings.Contains(kept[0].Reason, located.Dir) {
		t.Fatalf("kept lines = %+v, want one naming %s and its workspace %s", kept, child.Key, located.Dir)
	}

	if err := os.RemoveAll(located.Dir); err != nil {
		t.Fatal(err)
	}
	w.renameAtBoot(ctx, rt)
	if names := storedRepositoryNames(t, pool, child.Key); !namedAll(names, renameTo) {
		t.Fatalf("%s's stored names after a boot with its workspace gone = %v, want each on %s", child.Key, names, renameTo)
	}
}

type closingRuntime struct {
	*fake.Runtime
	stopped int
}

func (r *closingRuntime) SuspendIssue(ctx context.Context, _, _ string, authorize func(context.Context) (bool, error),
	_ ...func(context.Context, runtime.ActRead) error) error {
	act, err := authorize(ctx)
	if err == nil && act {
		r.stopped++
	}
	return err
}

func (r *closingRuntime) IssuePodImage(string) runtime.PodImage { return runtime.PodImageConfigured }

func (r *closingRuntime) IssueSandbox(issue string) (string, bool) {
	return "sandbox-of-" + issue, true
}

func (r *closingRuntime) IssuePod(string) (string, bool) { return "", true }

type closeAuthority struct {
	outboxTrees
	authorized bool
}

func (c closeAuthority) IssueSuspension(context.Context, string, store.IssueClose, func(string) bool) (bool, error) {
	return c.authorized, nil
}

func (c closeAuthority) EndPausePodHold(context.Context, string, string, store.PausePodHoldEnd, time.Time) (bool, error) {
	return false, nil
}

func TestAnIssueCloseEndsItsPodOnlyWhenTheStoreAuthorizedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		authorized bool
		want       string
	}{
		{name: "a close the store authorized", authorized: true, want: renameTo},
		{name: "a close the store refused", authorized: false, want: renameFrom},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			const key = "LEGION-208"
			seedRenameRecords(t, pool, "LEGION", renameSeed{key: key, repo: renameFrom, branch: "legion/" + key, check: true, note: true})
			rt := &closingRuntime{Runtime: fake.NewRuntime()}
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			sup.deps.Runtime = rt
			w := &workflowRuntime{pool: pool, dispatchProject: "LEGION", stateDir: t.TempDir(), repositories: transferredRepositories(),
				log: quietLogger(), launched: map[string]ghbranch.Repository{strings.ToLower(key): {Name: ghrepo.MustParse(renameFrom), DefaultBranch: "main"}}}
			runner := &outbox{pool: pool, records: record.NewStore(), project: "legion", dispatchProject: "LEGION", supervisor: sup,
				trees: closeAuthority{authorized: tc.authorized}, log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			runner.podEnded = w.podEndsOn(rt)

			if err := runner.execute(ctx, mustOutboxRow(t, key, record.IssueSuspend{Tree: key, Generation: 1, TreeGeneration: 1}, time.Now())); err != nil {
				t.Fatalf("run the close: %v", err)
			}
			if names := storedRepositoryNames(t, pool, key); len(names) != 5 || !namedAll(names, tc.want) {
				t.Fatalf("%s's stored names after the close = %v, want all five on %s", key, names, tc.want)
			}
			if want := map[bool]int{true: 1, false: 0}[tc.authorized]; rt.stopped != want {
				t.Fatalf("the close stopped the pod %d times, want %d: the runtime acts only on the store's authorization", rt.stopped, want)
			}
			if _, held := w.launched[strings.ToLower(key)]; held != !tc.authorized {
				t.Fatalf("the repository kept for %s held = %t after the close, want %t", key, held, !tc.authorized)
			}
		})
	}
}

func renameRuntime(t *testing.T, pool *store.Pool, installs appauth.Installations, githubAPI string, logged *syncBuffer) *workflowRuntime {
	t.Helper()
	repos := newRepositories("LEGION", transferredLegion)
	return &workflowRuntime{pool: pool, dispatchProject: "LEGION", stateDir: t.TempDir(), installs: installs, repositories: repos,
		defaultBranches: newDefaultBranches(roleTokens{}, repos, githubAPI, defaultBranchTTL, time.Now), log: slog.New(slog.NewJSONHandler(logged, nil))}
}

func TestAPairConfiguredBeforeItsTransferIsLeftUntilGitHubShowsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	seedRenameRecords(t, pool, "LEGION", renameSeed{key: "LEGION-1", repo: renameFrom, note: true}, renameSeed{key: "LEGION-2", repo: renameFrom})
	installs := &installations{}
	github := newNamedGitHub(t, map[string]string{renameTo: renameTo + "@main"}).url
	rt := fake.NewRuntime()
	var logged syncBuffer
	w := renameRuntime(t, pool, installs, github, &logged)

	w.renameAtBoot(ctx, rt)
	for _, key := range []string{"LEGION-1", "LEGION-2"} {
		if names := storedRepositoryNames(t, pool, key); !namedAll(names, renameFrom) {
			t.Fatalf("%s's stored names after the boot = %v, want them left on %s: GitHub does not show the transfer", key, names, renameFrom)
		}
	}
	left := renameLines(t, logged.String(), renameLeftLine)
	if want := "the implement and review Apps are still installed on " + renameFrom; len(left) != 1 || left[0].Level != "WARN" ||
		left[0].From != renameFrom || left[0].To != renameTo || left[0].Reason != want {
		t.Fatalf("lines of a pair left = %+v, want one WARN line naming %s, %s and %q", left, renameFrom, renameTo, want)
	}
	if got := renameTables(t, logged.String()); got["issues"] != (renameTableTally{left: 2}) || got["repo_notes"] != (renameTableTally{left: 1}) {
		t.Fatalf("the boot's table lines = %+v, want nothing written and every row left", got)
	}

	installs.setMissing(true, "implement "+renameFrom, "review "+renameFrom)
	w.readPairs(ctx, false)
	w.podEndsOn(rt)(ctx, []string{"LEGION-1"})
	for key, repo := range map[string]string{"LEGION-1": renameTo, "LEGION-2": renameFrom} {
		if names := storedRepositoryNames(t, pool, key); !namedAll(names, repo) {
			t.Fatalf("%s's stored names after LEGION-1's pod end = %v, want them on %s", key, names, repo)
		}
	}

	renameRuntime(t, pool, installs, github, &logged).renameAtBoot(ctx, rt)
	if names := storedRepositoryNames(t, pool, "LEGION-2"); !namedAll(names, renameTo) {
		t.Fatalf("LEGION-2's stored names after the next boot = %v, want each on %s", names, renameTo)
	}
	if left := renameLines(t, logged.String(), renameLeftLine); len(left) != 1 {
		t.Fatalf("lines of a pair left = %+v, want the first boot's alone", left)
	}
}

func TestAPairWhoseReadsDoNotAnswerIsLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		github func(t *testing.T) string
		fail   []string
		reason string
	}{
		{name: "an installation read of the new name", fail: []string{"implement " + renameTo},
			github: func(t *testing.T) string {
				return newNamedGitHub(t, map[string]string{renameTo: renameTo + "@main"}).url
			},
			reason: "GitHub has not answered both role Apps' installation reads of " + renameTo + ": the implement App's installation on " +
				renameTo + " could not be read: GitHub answered 502"},
		{name: "a read of the new name's name and default branch",
			github: func(t *testing.T) string {
				return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }})
			},
			reason: "the name and default branch of " + renameTo + " could not be read: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			seedRenameRecords(t, pool, "LEGION", renameSeed{key: "LEGION-1", repo: renameFrom})
			installs := &installations{missing: map[string]bool{"implement " + renameFrom: true, "review " + renameFrom: true}}
			installs.setFailing(&appauth.TransientError{Err: errors.New("GitHub answered 502")}, tc.fail...)
			var logged syncBuffer
			renameRuntime(t, pool, installs, tc.github(t), &logged).renameAtBoot(context.Background(), fake.NewRuntime())
			if names := storedRepositoryNames(t, pool, "LEGION-1"); !namedAll(names, renameFrom) {
				t.Fatalf("LEGION-1's stored names = %v, want them left on %s: GitHub's read did not answer", names, renameFrom)
			}
			left := renameLines(t, logged.String(), renameLeftLine)
			if len(left) != 1 || left[0].Level != "WARN" || left[0].From != renameFrom || !strings.HasPrefix(left[0].Reason, tc.reason) {
				t.Fatalf("lines of a pair left = %+v, want one WARN line naming %s and starting %q", left, renameFrom, tc.reason)
			}
		})
	}
}

func TestAPairWhoseNewNameARoleAppIsNotInstalledOnIsLeft(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedRenameRecords(t, pool, "LEGION", renameSeed{key: "LEGION-1", repo: renameFrom, note: true})
	installs := &installations{missing: map[string]bool{"implement " + renameFrom: true, "review " + renameFrom: true, "review " + renameTo: true}}
	var logged syncBuffer
	renameRuntime(t, pool, installs, newNamedGitHub(t, map[string]string{renameTo: renameTo + "@main"}).url, &logged).
		renameAtBoot(context.Background(), fake.NewRuntime())
	if names := storedRepositoryNames(t, pool, "LEGION-1"); !namedAll(names, renameFrom) {
		t.Fatalf("LEGION-1's stored names = %v, want them left on %s: the review App is not installed on %s", names, renameFrom, renameTo)
	}
	left := renameLines(t, logged.String(), renameLeftLine)
	if want := "the review App is not installed on " + renameTo; len(left) != 1 || left[0].Level != "WARN" ||
		left[0].From != renameFrom || left[0].To != renameTo || left[0].Reason != want {
		t.Fatalf("lines of a pair left = %+v, want one WARN line naming %s, %s and %q", left, renameFrom, renameTo, want)
	}
	if got := renameTables(t, logged.String()); got["issues"] != (renameTableTally{left: 1}) || got["repo_notes"] != (renameTableTally{left: 1}) {
		t.Fatalf("the boot's table lines = %+v, want nothing written and every row left", got)
	}
}

func TestAGitHubRedirectOfAPairsOldNameShowsItsTransfer(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	privatePEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	const moved = "/repositories/1146927990/installation"
	var mu sync.Mutex
	var asked []string
	server := githubtest.Serve(t, githubtest.Spec{
		Record: func(r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			asked = append(asked, r.URL.Path)
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/" + renameFrom + "/installation":
				http.Redirect(w, r, moved, http.StatusMovedPermanently)
			case moved, "/repos/" + renameTo + "/installation":
				fmt.Fprint(w, `{"id":77}`)
			case "/repos/" + renameTo:
				fmt.Fprint(w, `{"full_name":"`+renameTo+`","default_branch":"main"}`)
			default:
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	installs := appauth.New(config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: privatePEM},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: privatePEM},
	}, appauth.Options{BaseURL: server.URL, HTTPClient: server.Client(), Stderr: io.Discard})
	pool := isolatedOutboxPool(t)
	seedRenameRecords(t, pool, "LEGION", renameSeed{key: "LEGION-1", repo: renameFrom, branch: "legion/LEGION-1"})
	var logged syncBuffer
	w := renameRuntime(t, pool, installs, server.URL, &logged)

	w.renameAtBoot(context.Background(), fake.NewRuntime())
	if served := w.repositories.serving(ghrepo.MustParse(renameFrom)); served.String() != renameTo {
		t.Fatalf("a record on %s is served as %s, want %s: GitHub redirects the old name", renameFrom, served, renameTo)
	}
	if names := storedRepositoryNames(t, pool, "LEGION-1"); !namedAll(names, renameTo) {
		t.Fatalf("LEGION-1's stored names after the boot = %v, want each on %s", names, renameTo)
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(asked, moved) {
		t.Fatalf("GitHub was asked %v, want no read of the installation its redirect names", asked)
	}
}

type transferredGitHub struct {
	apps  *appauth.Manager
	url   string
	mu    sync.Mutex
	asked []string
}

func newTransferredGitHub(t *testing.T) *transferredGitHub {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	privatePEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	github := &transferredGitHub{}
	server := githubtest.Serve(t, githubtest.Spec{
		Record: func(r *http.Request) {
			github.mu.Lock()
			defer github.mu.Unlock()
			github.asked = append(github.asked, r.Method+" "+r.URL.Path)
		},
		Handle: func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/" + renameFrom + "/installation":
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
			case "/repos/" + renameTo + "/installation":
				fmt.Fprint(w, `{"id":77}`)
			case "/app/installations":
				fmt.Fprint(w, `[{"id":77,"account":{"login":"`+ghrepo.MustParse(renameTo).Owner()+`"}}]`)
			case "/app/installations/77":
				fmt.Fprint(w, `{"id":77,"permissions":{"actions":"write","checks":"write","contents":"write","metadata":"read","pull_requests":"write","statuses":"write","workflows":"write"}}`)
			case "/app/installations/77/access_tokens":
				mintedToken(w, "installation-token", exchangeBody(t, r))
			case "/app":
				fmt.Fprintf(w, `{"slug":"legion-test-%s"}`, jwtIssuer(t, r))
			case "/users/legion-test-1[bot]", "/users/legion-test-2[bot]":
				fmt.Fprint(w, `{"id":42}`)
			case "/repos/" + renameTo:
				fmt.Fprint(w, `{"full_name":"`+renameTo+`","default_branch":"main"}`)
			default:
				githubtest.Unexpected(t, w, r)
			}
		},
	})
	github.url = server.URL
	github.apps = appauth.New(config.GitHubApps{
		Implement: config.GitHubApp{AppID: "1", PrivateKey: privatePEM},
		Review:    config.GitHubApp{AppID: "2", PrivateKey: privatePEM},
	}, appauth.Options{BaseURL: server.URL, HTTPClient: server.Client(), Stderr: io.Discard})
	return github
}

func (g *transferredGitHub) take() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	asked := g.asked
	g.asked = nil
	return asked
}

func TestTheRenamePassSendsGitHubNoRequestForAPairNoRowNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	github := newTransferredGitHub(t)
	pool := isolatedOutboxPool(t)
	seedRenameRecords(t, pool, "LEGION", renameSeed{key: "LEGION-1", repo: renameTo, branch: "legion/LEGION-1", check: true, note: true},
		renameSeed{key: "LEGION-2", repo: "acme/widgets"})
	rt := fake.NewRuntime()
	process := func(logged *syncBuffer) *workflowRuntime {
		w := renameRuntime(t, pool, github.apps, github.url, logged)
		w.defaultBranches = newDefaultBranches(github.apps, w.repositories, github.url, defaultBranchTTL, time.Now)
		return w
	}

	var boot syncBuffer
	process(&boot).renameAtBoot(ctx, rt)
	if asked := github.take(); len(asked) != 0 {
		t.Errorf("the boot's rename pass sent GitHub %v, want no request: no row names %s", asked, renameFrom)
	}
	if left := renameLines(t, boot.String(), renameLeftLine); len(left) != 0 {
		t.Errorf("the boot's lines of a pair left = %+v, want none: no row names %s", left, renameFrom)
	}
	want := map[string]renameTableTally{"issues": {}, "pull_requests": {}, "cleared_pull_requests": {}, "production_checks": {}, "repo_notes": {},
		"merge_snapshot": {}, "pull_request_links": {}, "outbox": {}, "review_assignments": {}}
	addEmptyHistoryRenameTallies(want)
	if got := renameTables(t, boot.String()); !reflect.DeepEqual(got, want) {
		t.Errorf("the boot's table lines = %+v, want each table's, nothing written and nothing left", got)
	}

	var podEnd syncBuffer
	process(&podEnd).podEndsOn(rt)(ctx, []string{"LEGION-1", "LEGION-2"})
	if asked := github.take(); len(asked) != 0 {
		t.Errorf("the pod end's rename pass sent GitHub %v, want no request: no row of its issues names %s", asked, renameFrom)
	}
	if lines := renameLines(t, podEnd.String(), renameLeftLine); len(lines) != 0 {
		t.Errorf("the pod end's lines of a pair left = %+v, want none", lines)
	}
	if lines := renameLines(t, podEnd.String(), renameTableLine); len(lines) != 0 {
		t.Errorf("the pod end's table lines = %+v, want none: no row of its issues names %s", lines, renameFrom)
	}

	seedRenameRecords(t, pool, "LEGION", renameSeed{key: "LEGION-3", repo: renameFrom})
	var next syncBuffer
	process(&next).renameAtBoot(ctx, rt)
	asked := github.take()
	for _, read := range []string{"GET /repos/" + renameFrom + "/installation", "GET /repos/" + renameTo + "/installation", "GET /repos/" + renameTo} {
		if !slices.Contains(asked, read) {
			t.Errorf("the next boot's rename pass sent GitHub %v, want %s among them: LEGION-3 names %s", asked, read, renameFrom)
		}
	}
	if names := storedRepositoryNames(t, pool, "LEGION-3"); !namedAll(names, renameTo) {
		t.Errorf("LEGION-3's stored names after the next boot = %v, want each on %s", names, renameTo)
	}
}

func TestReplacingARenamePairMigratesHeldMergeDependencies(t *testing.T) {
	t.Parallel()
	const oldest, middle, latest = "acme/first", "acme/second", "acme/third"
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	const key, reused, newcomer = "LEGION-1", "LEGION-2", "LEGION-3"
	for _, issue := range []string{key, reused, newcomer} {
		recordtest.Seed(t, pool, record.Issue{Key: issue, Tree: issue, Project: "LEGION", Repo: oldest, GitHubRepo: oldest,
			DefaultBranch: "main", Generation: 1, Status: "in_progress"}, phase.Implementing)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_merge_dependencies (issue, repo, number)
		values ($1, $2, 42), ($1, 'acme/unrelated', 43)`, key, oldest); err != nil {
		t.Fatal(err)
	}
	records := record.NewStore()
	const originalID, reusedID = 5042, 6042
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.ReplacePullRequestLinks(ctx, tx, key, []record.PullRequestLink{{Issue: key, Repo: oldest, Number: 42}}); err != nil {
			return err
		}
		marked, err := records.MarkPullRequestMergeDependency(ctx, tx, key, oldest, 42, originalID)
		if err == nil && !marked {
			return fmt.Errorf("the original dependency was not marked")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pass := renamePass{pool: pool, project: "LEGION", log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		transferred: func(_ context.Context, pair ghrepo.Rename) (ghrepo.Repository, string) { return pair.To, "" },
		keep:        func(string, []string) string { return renameKeptVolume }, written: func() {}}
	pass.renames = ghrepo.MustRenames(ghrepo.MustRename(oldest, middle))
	pass.run(ctx, nil)

	// The retired name now names a different repository's #42.
	if _, err := pool.Exec(ctx, `insert into pull_request_merge_dependencies (issue, repo, number)
		values ($1, $2, 42)`, reused, oldest); err != nil {
		t.Fatal(err)
	}
	pass.renames = ghrepo.MustRenames(ghrepo.MustRename(middle, latest))
	pass.run(ctx, nil)
	var repo string
	var found, unrelated, reusedCopied bool
	err := pool.QueryRow(ctx, `select repo,
		exists (select 1 from pull_request_merge_dependencies where issue = $1 and repo = $2 and number = 42),
		exists (select 1 from pull_request_merge_dependencies where issue = $1 and repo = $2 and number = 43),
		exists (select 1 from pull_request_merge_dependencies where issue = $3 and repo = $2 and number = 42)
		from issues where key = $1`, key, latest, reused).Scan(&repo, &found, &unrelated, &reusedCopied)
	if err != nil || repo != oldest || !found || unrelated || reusedCopied {
		t.Fatalf("kept issue repo = %q, migrated dependency = %t, unrelated match = %t, reused name match = %t: %v", repo, found, unrelated, reusedCopied, err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.ReplacePullRequestLinks(ctx, tx, newcomer, []record.PullRequestLink{
			{Issue: newcomer, Repo: oldest, Number: 42},
			{Issue: newcomer, Repo: latest, Number: 42},
		})
	}); err != nil {
		t.Fatal(err)
	}
	var inherited bool
	if err := pool.QueryRow(ctx, `select exists (
		select 1 from pull_request_merge_dependencies where issue = $1 and repo = $2 and number = 42)`,
		newcomer, oldest).Scan(&inherited); err != nil || inherited {
		t.Fatalf("unverified link to #42 at the reused repository name inherited a dependency: %t, %v", inherited, err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.ObserveLinkedPullRequestIdentity(ctx, tx, newcomer, oldest, 42, reusedID); err != nil {
			return err
		}
		if err := records.ObserveLinkedPullRequestIdentity(ctx, tx, newcomer, latest, 42, originalID); err != nil {
			return err
		}
		got, err := records.PullRequestMergeDependencies(ctx, tx, newcomer)
		if err != nil {
			return err
		}
		if len(got) != 1 || got[0] != (record.PullRequestMergeDependency{Repo: latest, Number: 42}) {
			return fmt.Errorf("dependency must follow the original GitHub identity to %s: %+v", latest, got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFlowRenameRunsWhenOnlyRepositoryHistoryNamesTheOldRepo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, seed, read string
	}{
		{"legacy-window", `insert into flow_boots (project, first_boot_at) values ('LEGION', now());
			insert into flow_legacy_repos (project, repo) values ('LEGION', 'sjawhar/legion')`,
			`select repo from flow_legacy_repos where project='LEGION'`},
		{"merge-observation", `insert into flow_merge_observations (project, repo, number, issue, first_recorded_at)
			values ('LEGION', 'sjawhar/legion', 91, 'LEGION-999', now())`,
			`select repo from flow_merge_observations where project='LEGION'`},
		{"delivery", `insert into flow_runs (project, issue, began_at, began_by, ended_at, ended_by,
			delivered_at, delivery_repo, delivery_pr_repo, delivery_pr_number)
			values ('LEGION', 'LEGION-999', now(), 'admission', now(), 'done', now(), 'sjawhar/legion', 'sjawhar/legion', 91)`,
			`select delivery_repo from flow_runs where project='LEGION' and delivery_pr_repo='cybermonklabs/legion'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			if _, err := pool.Exec(ctx, tc.seed); err != nil {
				t.Fatal(err)
			}
			github := newTransferredGitHub(t)
			var logged syncBuffer
			w := renameRuntime(t, pool, github.apps, github.url, &logged)
			w.defaultBranches = newDefaultBranches(github.apps, w.repositories, github.url, defaultBranchTTL, time.Now)
			w.renameAtBoot(ctx, fake.NewRuntime())
			var got string
			if err := pool.QueryRow(ctx, tc.read).Scan(&got); err != nil || got != renameTo {
				t.Fatalf("rename with only %s: got %q (%v), want %q\n%s", tc.name, got, err, renameTo, logged.String())
			}
		})
	}
}

func addEmptyHistoryRenameTallies(want map[string]renameTableTally) {
	want["flow_runs"] = renameTableTally{}
	want["flow_merge_observations"] = renameTableTally{}
	want["flow_legacy_repos"] = renameTableTally{}
	want["pull_request_merge_dependencies"] = renameTableTally{}
}

func TestFlowRenameKeepsHistoryWhileALiveWorkspaceKeepsTheOldName(t *testing.T) {
	t.Parallel()
	for _, replayRepo := range []string{renameFrom, renameTo} {
		t.Run(replayRepo, func(t *testing.T) {
			t.Parallel()
			idle := newIdleRig(t)
			r := &flowDeliveryRig{t: t, pool: idle.pool, records: record.NewStore(), issue: idle.issue, number: 91,
				now: time.Now().UTC().Truncate(time.Microsecond)}
			r.issue.Repo, r.issue.GitHubRepo = renameFrom, renameFrom
			renames := transferredRepositories().renames
			r.engine = workflow.New(r.records, workflow.Config{Project: r.issue.Project, Repositories: testRepositories,
				RepositoryRenames: renames, Clock: func() time.Time { return r.now }}, slog.New(slog.NewJSONHandler(&r.log, nil)), workflowtest.Core)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `update issues set repo=$2, github_repo=$2 where key=$1`, r.issue.Key, renameFrom); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into flow_boots (project, first_boot_at) values ($1,$2)`, r.issue.Project, r.now); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into flow_legacy_repos (project,repo) values ($1,$2)`, r.issue.Project, renameFrom); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `insert into flow_merge_observations (project, repo, number, issue, first_recorded_at)
					values ($1,$2,$3,$4,'-infinity')`, r.issue.Project, renameFrom, r.number, r.issue.Key); err != nil {
					return err
				}
				return tx.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by)
					values ($1,$2,$3,'admission') returning id`, r.issue.Project, r.issue.Key, r.now).Scan(&r.run)
			})
			idle.podBuiltFrom(renameFrom)
			idle.w.repositories = transferredRepositories()
			idle.w.launched = map[string]ghbranch.Repository{strings.ToLower(r.issue.Key): {Name: ghrepo.MustParse(renameFrom), DefaultBranch: "main"}}
			idle.w.renameAtBoot(t.Context(), renamePodRuntime{idle.rt})
			if names := storedRepositoryNames(t, r.pool, r.issue.Key); !namedAll(names, renameFrom) {
				t.Fatalf("live workspace: got stored names %v, want names on %s", names, renameFrom)
			}
			if reasons := r.readFlowReasons(); !slices.Contains(reasons[renameFrom], "merges-before-record") {
				t.Errorf("old repository still in use: got reasons %v, want merges-before-record for %s", reasons, renameFrom)
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return r.records.ReplacePullRequestLinks(ctx, tx, r.issue.Key, []record.PullRequestLink{{Repo: replayRepo, Number: r.number}})
			})
			r.now = r.now.Add(time.Minute)
			r.fact("replay-merge", intake.PullRequestLinkReadDone{Issue: r.issue.Key, Repo: replayRepo, Number: r.number,
				Branch: claim.IssueBranch(r.issue.Key), HeadRepo: replayRepo, BaseRepo: replayRepo, Base: "main",
				HeadSHA: "head", MergeSHA: "merge", State: record.PullRequestMerged})
			r.wantDelivery(r.run, time.Time{})
			if !strings.Contains(r.log.String(), `"reason":"merge-before-record"`) {
				t.Fatalf("undated replay on %s reached no legacy delivery judgment\n%s", replayRepo, &r.log)
			}
			idle.w.renamePass(func(string, []string) string { return "" }).run(t.Context(), nil)
			if names := storedRepositoryNames(t, r.pool, r.issue.Key); !namedAll(names, renameTo) {
				t.Fatalf("after workspace release: got stored names %v, want names on %s", names, renameTo)
			}
			var oldRows int
			if err := r.pool.QueryRow(t.Context(), `select
				(select count(*) from flow_merge_observations where project=$1 and repo=$2) +
				(select count(*) from flow_legacy_repos where project=$1 and repo=$2) +
				(select count(*) from flow_repo_renames where project=$1 and old_repo=$2)`,
				r.issue.Project, renameFrom).Scan(&oldRows); err != nil || oldRows != 0 {
				t.Fatalf("old-spelling history after release: got %d (%v), want zero", oldRows, err)
			}
			if reasons := r.readFlowReasons(); !slices.Contains(reasons[renameTo], "merges-before-record") {
				t.Fatalf("after workspace release: got reasons %v, want merges-before-record for %s", reasons, renameTo)
			}
		})
	}
}

func TestFlowReadingCountsKeptRunsUnderConfirmedRepositoryName(t *testing.T) {
	t.Parallel()
	idle := newIdleRig(t)
	r := &flowDeliveryRig{t: t, pool: idle.pool, records: record.NewStore(), issue: idle.issue,
		now: time.Now().UTC().Truncate(time.Microsecond)}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set repo=$2, github_repo=$2 where key=$1`, r.issue.Key, renameFrom); err != nil {
			return err
		}
		waiting := runningRoot("LEGION-209", phase.Admitted)
		waiting.Status, waiting.DispatchStatus = "todo", "todo"
		waiting.Repo, waiting.GitHubRepo = renameTo, renameTo
		if err := recordtest.WriteIssue(ctx, tx, r.records, waiting); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into flow_runs (project, issue, began_at, began_by, delivered_at, delivery_repo, delivery_pr_repo, delivery_pr_number)
			values ($1,$2,$3,'admission',$3,$4,$4,91)`, r.issue.Project, r.issue.Key, r.now, renameFrom)
		return err
	})
	read := func() []record.FlowReading {
		t.Helper()
		var readings []record.FlowReading
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			_, result, err := r.records.FlowReadingsTx(ctx, tx, r.issue.Project, r.now, map[string][]string{
				renameFrom: {"merges-before-record", "reconcile-owed"},
				renameTo:   {"reconcile-owed", "repository-change-pending"},
			})
			readings = result
			return err
		})
		return readings
	}
	wantOld := record.FlowReading{Repo: renameFrom, InFlight: 1, Delivered: 1, Reasons: []string{"merges-before-record", "reconcile-owed"}}
	wantCurrent := record.FlowReading{Repo: renameTo, Reasons: []string{"reconcile-owed", "repository-change-pending"}}
	if got := read(); !reflect.DeepEqual(got, []record.FlowReading{wantCurrent, wantOld}) {
		t.Fatalf("before confirmation: got readings %+v, want separate readings on both spellings", got)
	}
	idle.podBuiltFrom(renameFrom)
	idle.w.repositories = transferredRepositories()
	idle.w.launched = map[string]ghbranch.Repository{strings.ToLower(r.issue.Key): {Name: ghrepo.MustParse(renameFrom), DefaultBranch: "main"}}
	idle.w.renameAtBoot(t.Context(), renamePodRuntime{idle.rt})
	if names := storedRepositoryNames(t, r.pool, r.issue.Key); !namedAll(names, renameFrom) {
		t.Fatalf("live workspace: got stored names %v, want names on %s", names, renameFrom)
	}
	wantCurrent.InFlight, wantCurrent.Delivered = 1, 1
	wantCurrent.Reasons = []string{"merges-before-record", "reconcile-owed", "repository-change-pending"}
	if got := read(); !reflect.DeepEqual(got, []record.FlowReading{wantCurrent}) {
		t.Fatalf("after confirmation: got readings %+v, want %+v only", got, wantCurrent)
	}
	src := source{records: r.records, project: r.issue.Project, flowReasons: func(context.Context, pgx.Tx, time.Time) (map[string][]string, error) {
		return map[string][]string{}, nil
	}}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		flow, err := src.flowState(ctx, tx, r.now)
		if err != nil {
			return err
		}
		data, err := json.Marshal(flow)
		if err != nil {
			return err
		}
		var served api.FlowAdmission
		if err := json.Unmarshal(data, &served); err != nil {
			return err
		}
		if len(served.Repositories) != 1 || len(served.Runs) != 1 {
			t.Fatalf("state after confirmation: want one reading and one run: %s", data)
		}
		reading, run := served.Repositories[0], served.Runs[0]
		if reading.InFlight != 1 || reading.Delivered != 1 || run.Repo != reading.Repo ||
			run.DeliveryRepo == nil || *run.DeliveryRepo != reading.Repo || run.DeliveredAt == nil || !run.DeliveredAt.Equal(r.now) {
			t.Fatalf("canonical counts cannot be reproduced from the serialized run: %s", data)
		}
		return nil
	})
}
