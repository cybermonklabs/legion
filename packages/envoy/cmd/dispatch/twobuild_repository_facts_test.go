//go:build twobuild && testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	repositoryFactsFor = flag.Duration("repository-facts-for", 2*time.Second,
		"how long both builds write together in each part of TestBothBuildsShareTheFactsOfARepository that runs both")
	repositoryFactsControl = flag.String("repository-facts-control", "",
		"the trigger to take out, one of repositoryFactsTriggers, so that TestBothBuildsShareTheFactsOfARepository must fail")
)

var repositoryFactsTriggers = map[string]string{
	"github_repository_decision_from_old": "github_repository_visibility",
	"github_repository_decision_to_old":   "github_repository_generations",
	"github_repository_files_clear":       "github_repository_generations",
	"merge_window_followed_pair":          "merge_window_repositories",
	"repository_base_from_window":         "merge_window_repositories",
}

const (
	repositoryFactsWithin = 3 * time.Second
	repositoryFactsPath   = "facts.txt"
	repositoryFactsLine   = "the one line of the file"
)

var repositoryFactsCommit, repositoryFactsNextCommit = strings.Repeat("c", 40), strings.Repeat("d", 40)

var repositoryFactsIDs = map[string]int64{"acme/facts-a": 3131, "acme/facts-b": 3132, "acme/facts-c": 3133, "acme/facts-d": 3134}

type repositoryFactsAnswer struct {
	id       int64
	commit   string
	readable bool
}

type repositoryFactsStep struct {
	answer  repositoryFactsAnswer
	earlier bool
	commit  string
	line    bool
}

var (
	repositoryFactsFirst  = repositoryFactsAnswer{id: 4141, commit: repositoryFactsCommit, readable: true}
	repositoryFactsSecond = repositoryFactsAnswer{id: 4242, commit: repositoryFactsNextCommit, readable: true}
	repositoryFactsNone   = repositoryFactsAnswer{}

	repositoryFactsChanges = map[string][]repositoryFactsStep{
		"acme/changed-a": {
			{repositoryFactsFirst, true, repositoryFactsCommit, true},
			{repositoryFactsSecond, true, repositoryFactsNextCommit, true},
			{repositoryFactsSecond, false, repositoryFactsCommit, false},
		},
		"acme/changed-b": {
			{repositoryFactsFirst, true, repositoryFactsCommit, true},
			{repositoryFactsSecond, true, repositoryFactsNextCommit, true},
			{repositoryFactsSecond, false, repositoryFactsNextCommit, true},
			{repositoryFactsNone, true, repositoryFactsNextCommit, false},
			{repositoryFactsSecond, false, repositoryFactsCommit, false},
		},
		"acme/changed-c": {
			{repositoryFactsFirst, true, repositoryFactsCommit, true},
			{repositoryFactsSecond, true, repositoryFactsNextCommit, true},
			{repositoryFactsSecond, false, repositoryFactsNextCommit, true},
			{repositoryFactsNone, false, repositoryFactsNextCommit, false},
			{repositoryFactsSecond, false, repositoryFactsCommit, false},
		},
		"acme/changed-d": {
			{repositoryFactsFirst, true, repositoryFactsCommit, true},
			{repositoryFactsSecond, false, repositoryFactsNextCommit, true},
			{repositoryFactsSecond, false, repositoryFactsNextCommit, true},
			{repositoryFactsNone, true, repositoryFactsNextCommit, false},
			{repositoryFactsSecond, false, repositoryFactsCommit, false},
		},
	}
)

// TestBothBuildsShareTheFactsOfARepository runs an earlier build and this tree's on one database, as a
// release and a return to the earlier build do. In each round GitHub changes its answer about a
// repository, and every running build is asked for lines of a file there. The first build asks GitHub
// and stores what follows from the answer. The second must answer by what the first stored, whichever of
// the two comes first. It may ask GitHub itself only after a refusal that was stored without the
// repository's id. The older form's change of a repository clears its files. Before each
// stop the test closes its unused connections, since a server that stops waits 5 seconds for one that never
// sent a request. Beside them the default branch
// of another repository moves, and the database must name it and its newest commit whichever build applies a
// push or reads GitHub, which for a second still answers every other request with the commit before.
func TestBothBuildsShareTheFactsOfARepository(t *testing.T) {
	t.Parallel()
	forEachEarlierBuild(t, func(t *testing.T, build previousBuild) {
		t.Parallel()
		if !build.earlier {
			t.Skip("this lane uses the head as both builds, and the case needs an earlier one")
		}
		bothBuildsShareTheFactsOfARepository(t, build)
	})
}

func bothBuildsShareTheFactsOfARepository(t *testing.T, build previousBuild) {
	t.Helper()
	b := twoBuildsOn(t, build, twoBuildCurrentBeside(t, build), previousOnlyDatabase(t, build))
	dispatchSlots.reserve(t, 2)
	facts := openRepositoryFacts(t, b.database, openRepositoryBranch(t, b.database, b.nats))
	env := facts.env(t)
	deadlocks := rollDeadlocks(t, b.database)

	previous := b.startPrevious(t, env)
	facts.branch.await(t, "the earlier build's first read of the default branch", false)
	facts.during(t, "the earlier build alone", []*dispatchProcess{previous}, func() {})

	var current *dispatchProcess
	facts.during(t, "the earlier build while this one migrates and starts", []*dispatchProcess{previous}, func() {
		facts.reach(repositoryFactsMigrating)
		page := lanePage(t)
		requireLaneMigrate(t, b.database, page, startLaneMigrate(t, b.executable, b.databaseURL(t), page, nil))
		if *repositoryFactsControl != "" {
			facts.takeOut(t, *repositoryFactsControl)
		}
		facts.reach(repositoryFactsMigrated)
		current = b.startCurrent(t, env)
	})
	both := func() []*dispatchProcess { return []*dispatchProcess{previous, current} }
	together := func() {
		testwait.Span(t, *repositoryFactsFor, "a wrong answer shows only in a round that meets it, so more rounds find more")
	}
	facts.during(t, "both builds", both(), together)
	facts.change(t, previous, current)

	facts.during(t, "this build while the earlier one stops", []*dispatchProcess{current}, func() { facts.stop(t, previous) })
	facts.during(t, "this build while the earlier one comes back", []*dispatchProcess{current}, func() { previous = b.startPrevious(t, env) })
	facts.during(t, "both builds after the return", both(), func() {
		facts.branch.rename(t, "trunk", false)
		together()
	})

	facts.during(t, "the earlier build while this one stops", []*dispatchProcess{previous}, func() { facts.stop(t, current) })
	facts.branch.moveUnseen(t)
	facts.during(t, "the earlier build alone again", []*dispatchProcess{previous}, func() { facts.branch.rename(t, "main", true) })
	facts.during(t, "the earlier build while this one comes forward again", []*dispatchProcess{previous}, func() { current = b.startCurrent(t, env) })
	facts.during(t, "this build while the earlier one stops for good", []*dispatchProcess{current}, func() { facts.stop(t, previous) })
	facts.during(t, "this build alone", []*dispatchProcess{current}, func() {})
	if ended := rollDeadlocks(t, b.database) - deadlocks; ended != 0 {
		t.Errorf("PostgreSQL ended %d statement(s) on a deadlock, want none", ended)
	}
	t.Logf("%d rounds, the slowest answer after %v; %d pushes, the slowest applied after %v", facts.rounds, facts.slowest, facts.branch.pushes, facts.branch.slowest)
}

type repositoryFactsSchema int

const (
	repositoryFactsBefore repositoryFactsSchema = iota
	repositoryFactsMigrating
	repositoryFactsMigrated
)

type repositoryFacts struct {
	database *store.Store
	github   *repositoryFactsGitHub
	branch   *repositoryBranch

	mu      sync.Mutex
	schema  repositoryFactsSchema
	rounds  int
	next    map[string]int
	named   []string
	slowest time.Duration
	faults  []error
}

func openRepositoryFacts(t *testing.T, database *store.Store, branch *repositoryBranch) *repositoryFacts {
	t.Helper()
	repositories := slices.AppendSeq(slices.Collect(maps.Keys(repositoryFactsIDs)), maps.Keys(repositoryFactsChanges))
	slices.Sort(repositories)
	for at, repository := range repositories {
		if _, err := database.Pool.Exec(testwait.Context(t), `insert into projects (key, name, default_assignee, default_repo) values ($1, $1, 'alice', $2)`,
			fmt.Sprintf("FACT%d", at), repository); err != nil {
			t.Fatalf("make the project of %s: %v", repository, err)
		}
	}
	return &repositoryFacts{database: database, next: map[string]int{}, branch: branch,
		github: &repositoryFactsGitHub{branch: branch, answers: map[string]repositoryFactsAnswer{}, asked: map[string]int{}}}
}

func (f *repositoryFacts) env(t *testing.T) map[string]string {
	t.Helper()
	_, pemText := githubtest.Key(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("GitHub requests that the double does not know: %q", f.github.unknownRequests())
		}
	})
	env := f.branch.env(t)
	maps.Copy(env, map[string]string{
		"DISPATCH_GITHUB_API_BASE": githubtest.Server(t, githubtest.Spec{Handle: f.github.serve}),
		"DISPATCH_APP_CLIENT_ID":   "Iv1.repository-facts",
		"DISPATCH_APP_PEM_B64":     pemText,
		"DISPATCH_PPROF_PORT":      "0",
	})
	return env
}

func (f *repositoryFacts) stop(t *testing.T, build *dispatchProcess) {
	t.Helper()
	dispatchTestClient.CloseIdleConnections()
	f.branch.whileEventsMove(func() { stop(t, build) })
}

func (f *repositoryFacts) reach(schema repositoryFactsSchema) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.schema = schema
}

func (f *repositoryFacts) takeOut(t *testing.T, trigger string) {
	t.Helper()
	table, known := repositoryFactsTriggers[trigger]
	if !known {
		t.Fatalf("-repository-facts-control names %q, want one of %q", trigger, slices.Sorted(maps.Keys(repositoryFactsTriggers)))
	}
	if _, err := f.database.Pool.Exec(testwait.Context(t), `drop trigger `+trigger+` on `+table); err != nil {
		t.Fatalf("take out the trigger that serves the earlier build: %v", err)
	}
}

func (f *repositoryFacts) during(t *testing.T, phase string, builds []*dispatchProcess, act func()) {
	t.Helper()
	began := time.Now()
	ctx, ended := testwait.Context(t), make(chan struct{})
	var writers sync.WaitGroup
	write := func(repository string, once func() error) {
		writers.Go(func() {
			for {
				if err := once(); err != nil {
					f.mu.Lock()
					f.faults = append(f.faults, fmt.Errorf("%s: %s: %w", phase, repository, err))
					f.mu.Unlock()
					return
				}
				select {
				case <-ended:
					return
				default:
				}
			}
		})
	}
	for repository := range repositoryFactsIDs {
		write(repository, func() error { return f.round(ctx, repository, builds) })
	}
	write(repositoryBranchRepo, func() error { return f.branch.push(ctx) })
	endWriters := sync.OnceFunc(func() { close(ended); writers.Wait() })
	defer endWriters()
	act()
	endWriters()
	if err := errors.Join(f.faults...); err != nil {
		t.Fatal(err)
	}
	f.branch.require(t, phase)
	if f.schema == repositoryFactsMigrated {
		f.requireStored(t, phase)
	}
	t.Logf("%s: %v", phase, time.Since(began).Round(time.Millisecond))
}

func (f *repositoryFacts) round(ctx context.Context, repository string, builds []*dispatchProcess) error {
	f.mu.Lock()
	round := f.next[repository]
	f.next[repository]++
	f.rounds++
	schema, named := f.schema, slices.Contains(f.named, repository)
	f.mu.Unlock()
	readable := round%2 == 0
	before := f.github.answerFrom(repository, repositoryFactsAnswer{repositoryFactsIDs[repository], repositoryFactsCommit, readable})
	if err := f.endAuthority(ctx, repository); err != nil {
		return err
	}
	asked := 0
	for at := range builds {
		build := builds[(round/2+at)%len(builds)]
		if err := f.ask(ctx, build, repository, repositoryFactsCommit, repositoryFactsIDs[repository], readable); err != nil {
			return fmt.Errorf("round %d, answer %d of %d: %w", round, at+1, len(builds), err)
		}
		now := f.github.questions(repository) - before
		again := now == 2 && readable && schema != repositoryFactsBefore && !named
		if now != max(asked, 1) && !again {
			return fmt.Errorf("round %d: GitHub was asked %d times for %d answers, and %d times before the last one: the first build asks once, and the next one answers by the decision that the first one stored. "+
				"Only the first answer after a refusal that was stored without an id may cost a second question",
				round, now, at+1, asked)
		}
		asked = now
	}
	if readable && schema == repositoryFactsMigrated && !named {
		f.mu.Lock()
		f.named = append(f.named, repository)
		f.mu.Unlock()
	}
	return nil
}

func (f *repositoryFacts) endAuthority(ctx context.Context, repository string) error {
	started := time.Now()
	if err := pgx.BeginFunc(ctx, f.database.Pool, func(tx pgx.Tx) error {
		_, err := dispatchgithub.EndAuthority(ctx, tx, dispatchgithub.AuthorityChange{Repositories: []string{repository}})
		return err
	}); err != nil {
		return fmt.Errorf("end the authority over the repository: %w", err)
	}
	if took := time.Since(started); took > repositoryFactsWithin {
		return fmt.Errorf("the end of the authority over the repository took %v, want at most %v", took, repositoryFactsWithin)
	}
	return nil
}

func (f *repositoryFacts) change(t *testing.T, previous, current *dispatchProcess) {
	t.Helper()
	ctx := testwait.Context(t)
	for repository, steps := range repositoryFactsChanges {
		for at, step := range steps {
			f.github.answerFrom(repository, step.answer)
			if err := f.endAuthority(ctx, repository); err != nil {
				t.Fatalf("%s, step %d: %v", repository, at+1, err)
			}
			build := current
			if step.earlier {
				build = previous
			}
			if err := f.ask(ctx, build, repository, step.commit, step.answer.id, step.line); err != nil {
				t.Errorf("%s, step %d: %v", repository, at+1, err)
			}
			if !step.answer.readable {
				var refused bool
				if err := f.database.Pool.QueryRow(ctx, `select visibility = '' and visibility_repository_id = $2
					from github_repository_generations where repository = $1`, repository, steps[at-1].answer.id).Scan(&refused); err != nil || !refused {
					t.Errorf("%s, step %d: a refusal is stored with the id that stood: %t (%v), want true", repository, at+1, refused, err)
				}
			}
		}
		var kept int
		if err := f.database.Pool.QueryRow(ctx, `select count(*) from github_snippet_files where repository = $1 and commit_sha = $2 and not undrawable`, repository, repositoryFactsCommit).Scan(&kept); err != nil {
			t.Fatalf("%s: count the stored files: %v", repository, err)
		}
		if kept != 0 {
			t.Errorf("%s: %d stored files after the change of the repository, want none", repository, kept)
		}
	}
}

func (f *repositoryFacts) ask(ctx context.Context, build *dispatchProcess, repository, commit string, id int64, readable bool) error {
	name := "this build"
	if build.earlierBuild {
		name = "the earlier build"
	}
	path := "/api/v2/repositories/" + repository + "/snippet?blob=" + commit + "/" + repositoryFactsPath + "&from=1"
	started := time.Now()
	answer, err := build.trySendWithin(ctx, http.MethodGet, path, "", asUser(dispatchTestLogin))
	took := time.Since(started)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	f.mu.Lock()
	f.slowest = max(f.slowest, took)
	f.mu.Unlock()
	var body struct {
		Snippet *struct {
			Lines []string `json:"lines"`
		} `json:"snippet"`
	}
	if answer.status != http.StatusOK {
		return fmt.Errorf("%s: %s", name, answer)
	}
	if err := json.Unmarshal(answer.body, &body); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if took > repositoryFactsWithin {
		return fmt.Errorf("%s answered after %v, want at most %v", name, took, repositoryFactsWithin)
	}
	var got, want []string
	if body.Snippet != nil {
		got = body.Snippet.Lines
	}
	if readable {
		want = []string{repositoryFactsLine}
	}
	if !slices.Equal(got, want) {
		return fmt.Errorf("%s gave the lines %q, want %q, as GitHub lets Dispatch read the repository: %s", name, got, want, answer)
	}
	if got, want := answer.header.Get(contracts.GitHubSnippetRepositoryIDHeader), strconv.FormatInt(id, 10); readable && got != want {
		return fmt.Errorf("%s names repository %q, want %s", name, got, want)
	}
	return nil
}

func (f *repositoryFacts) requireStored(t *testing.T, phase string) {
	t.Helper()
	for repository, id := range repositoryFactsIDs {
		want := []string{fmt.Sprintf("PUBLIC of repository %d", id)}
		if !f.github.reads(repository) {
			want = []string{fmt.Sprintf(" of repository %d", id)}
			if !slices.Contains(f.named, repository) {
				want = append(want, " of repository 0")
			}
		}
		var got string
		var confirmed bool
		if err := f.database.Pool.QueryRow(testwait.Context(t), `select coalesce(visibility, 'no decision') || ' of repository ' || coalesce(visibility_repository_id, 0),
			repository_id is null or repository_id is not distinct from visibility_repository_id
			from github_repository_generations where repository = $1`, repository).Scan(&got, &confirmed); err != nil {
			t.Fatalf("%s: read the decision on %s: %v", phase, repository, err)
		}
		if !slices.Contains(want, got) || !confirmed {
			t.Errorf("%s: the stored decision on %s is %q (the evidence is of the same repository: %t), want one of %q", phase, repository, got, confirmed, want)
		}
	}
}

type repositoryFactsGitHub struct {
	branch *repositoryBranch

	mu      sync.Mutex
	answers map[string]repositoryFactsAnswer
	asked   map[string]int
	unknown []string
}

func (g *repositoryFactsGitHub) answerFrom(repository string, answer repositoryFactsAnswer) (asked int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[repository] = answer
	return g.asked[repository]
}

func (g *repositoryFactsGitHub) questions(repository string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.asked[repository]
}

func (g *repositoryFactsGitHub) reads(repository string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.answers[repository].readable
}

func (g *repositoryFactsGitHub) unknownRequests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.unknown)
}

func (g *repositoryFactsGitHub) serve(w http.ResponseWriter, r *http.Request) {
	status, body := g.answer(r)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (g *repositoryFactsGitHub) answer(r *http.Request) (status int, body any) {
	permissions := map[string]string{"checks": "write", "contents": "read", "metadata": "read", "pull_requests": "read"}
	unknown := func(what string) (int, any) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.unknown = append(g.unknown, what)
		return http.StatusNotFound, map[string]string{"message": "Not Found"}
	}
	switch request := r.Method + " " + r.URL.Path; {
	case request == "GET /app/installations", request == "GET /app/hook/deliveries":
		return http.StatusOK, []any{}
	case request == "GET /app":
		return http.StatusOK, map[string]any{"id": 1, "slug": "repository-facts"}
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/installation"), request == "GET /app/installations/1":
		return http.StatusOK, map[string]any{"id": 1, "app_slug": "repository-facts", "permissions": permissions}
	case request == "POST /app/installations/1/access_tokens":
		var asked struct {
			Permissions map[string]string `json:"permissions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err == nil && len(asked.Permissions) != 0 {
			permissions = asked.Permissions
		}
		return http.StatusCreated, map[string]any{"token": "ghs_repository_facts", "expires_at": time.Now().Add(time.Hour), "permissions": permissions}
	case request == "POST /graphql":
		var query struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		err := json.NewDecoder(r.Body).Decode(&query)
		if err == nil && strings.HasPrefix(query.Query, "query GitHubSnippet") {
			return http.StatusOK, g.repository(query.Variables)
		}
		if err == nil && query.Variables["owner"] == repositoryBranchOwner && query.Variables["name"] == repositoryBranchName {
			if body, known := g.branch.answer(r, query.Query); known {
				return http.StatusOK, body
			}
		}
		return unknown(fmt.Sprintf("%s %.80q (%v)", request, query.Query, err))
	case strings.HasPrefix(r.URL.Path+"/", "/repos/"+repositoryBranchRepo+"/"):
		if body, known := g.branch.answer(r, ""); known {
			return http.StatusOK, body
		}
		return unknown(request)
	default:
		return unknown(request)
	}
}

func (g *repositoryFactsGitHub) repository(variables map[string]any) any {
	repository := fmt.Sprintf("%v/%v", variables["owner"], variables["name"])
	g.mu.Lock()
	defer g.mu.Unlock()
	g.asked[repository]++
	answer := g.answers[repository]
	if !answer.readable {
		return map[string]any{"data": map[string]any{"repository": nil}, "errors": []any{map[string]any{
			"type": "NOT_FOUND", "path": []string{"repository"}, "message": "Could not resolve to a Repository with the name '" + repository + "'."}}}
	}
	found := map[string]any{"databaseId": answer.id, "visibility": "PUBLIC"}
	if variables["e0"] == answer.commit && variables["p0"] == repositoryFactsPath {
		text := repositoryFactsLine + "\n"
		found["c0"] = map[string]any{"oid": answer.commit, "file": map[string]any{
			"object": map[string]any{"byteSize": len(text), "isBinary": false, "isTruncated": false, "text": text}}}
	}
	return map[string]any{"data": map[string]any{"repository": found}}
}
