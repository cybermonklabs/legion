package collect

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func recordedCollection(t *testing.T, out string, options *recordedFixture) *fixture {
	t.Helper()
	f := (&fixture{recorded: options}).build(t, out)
	f.cfg.GitDirs = nil
	f.cfg.GitHubAdminTokens = map[string]string{"acme": fixtureAdminToken}
	return f
}

// Every new raw kind must survive the real builder. This checks the facts a consumer reads,
// rather than merely checking that files with the expected names exist.
func TestCollectedRecordedFactsBuild(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	f := recordedCollection(t, out, &recordedFixture{failHead: true})
	collected, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	built, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	repo := built.Repositories["acme/repo-1"]
	ten := pullRequest(t, repo, 10)
	if ten.HeadRef != "legion/ACME-1" || len(ten.Drafts) != 3 || ten.Drafts[0].Draft || !ten.Drafts[1].Draft || ten.Drafts[2].Draft {
		t.Errorf("draft course/head ref: %+v / %q", ten.Drafts, ten.HeadRef)
	}
	if len(ten.Bases) != 2 || ten.Bases[0].Name != "release" || ten.Bases[1].Name != "main" {
		t.Errorf("base course: %+v", ten.Bases)
	}
	if len(ten.Stacks) != 5 || ten.Stacks[1].Number != 7 || ten.Stacks[1].Trunk != "main" || ten.Stacks[3].Number != 8 || ten.Stacks[3].Trunk != "" {
		t.Errorf("stack courses: %+v", ten.Stacks)
	}
	forced := headOf(t, ten, fixtureForcedHead)
	if forced.Before != f.head10 || !forced.At.Equal(at(t, "2001-03-05T10:20:00Z")) {
		t.Errorf("force push: %+v", forced)
	}
	if len(ten.CheckRuns) != 3 || ten.CheckRuns[0].Conclusion != "failure" || ten.CheckRuns[1].Conclusion != "skipped" ||
		!ten.CheckRuns[1].Started.After(ten.CheckRuns[1].Completed) || ten.CheckRuns[2].Status != "in_progress" {
		t.Errorf("check attempts: %+v", ten.CheckRuns)
	}
	twenty := pullRequest(t, repo, 20)
	if len(twenty.Statuses) != 2 || twenty.Statuses[0].State != "pending" || twenty.Statuses[1].State != "success" ||
		twenty.Statuses[1].Context != "ci/status" {
		t.Errorf("statuses: %+v", twenty.Statuses)
	}
	if !slices.ContainsFunc(repo.RequiredChecks, func(v window.RequiredChecksAt) bool {
		return v.Branch == "main" && v.Read && slices.Contains(v.Contexts, "ci/test")
	}) {
		t.Errorf("required checks: %+v", repo.RequiredChecks)
	}
	if !slices.ContainsFunc(repo.Permissions, func(v window.PermissionSpan) bool { return v.Login == "person-2" && v.Level == "write" }) {
		t.Errorf("team permission: %+v", repo.Permissions)
	}
	if p := pullRequest(t, repo, 77); p.LinkedIssue != "OTHERB-1" {
		t.Errorf("other-project binding: %+v", p)
	}
	if _, held := collected.Files["events/OTHERB-1.jsonl"]; !held {
		t.Fatal("the other project's linked issue was not read")
	}
	if !slices.ContainsFunc(repo.UnreadSpans, func(v window.UnreadSpan) bool {
		return v.Kind == window.FactStack && v.Subject == "#10" && strings.Contains(v.Why, "stack 8")
	}) {
		t.Errorf("unread historical stack: %+v", repo.UnreadSpans)
	}
	if !slices.ContainsFunc(collected.Unread, func(v window.UnreadableInput) bool {
		return v.Repo == "acme/repo-1" && v.Kind == window.FactChecks && v.Subject == fixtureForcedHead && strings.Contains(v.Detail, "#10") && v.Reason == "http-500"
	}) {
		t.Errorf("failed head scope: %+v", collected.Unread)
	}
	if _, err := os.Stat(filepath.Join(out, "checks", "acme__repo-1", f.head20+".jsonl")); err != nil {
		t.Error(err)
	}
	factsBody, err := os.ReadFile(filepath.Join(out, factsPath("acme/repo-1", 10)))
	if err != nil {
		t.Fatal(err)
	}
	facts, err := raw.ParsePullFacts(factsBody)
	if err != nil || facts.Complete == nil || !*facts.Complete || *facts.TimelineItems.PageInfo.HasNextPage || len(facts.TimelineItems.Nodes) != 8 {
		t.Fatalf("all selected timeline pages: %+v, %v", facts, err)
	}
	audit, err := os.ReadFile(filepath.Join(out, "audit", "acme.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(audit, []byte("must-not-retain")) || bytes.Contains(audit, []byte("token_id")) || !bytes.Contains(audit, []byte("old_repo_permission")) {
		t.Errorf("audit retained fields: %s", audit)
	}
	manifest := rawManifest(t, out)
	if !slices.ContainsFunc(manifest.Recorded, func(v raw.RawRecorded) bool {
		return v.Owner == "acme" && v.Kind == kindAudit && len(v.Families) == 6 && v.To.Equal(f.cfg.Now())
	}) {
		t.Errorf("audit interval/families: %+v", manifest.Recorded)
	}
	if !slices.ContainsFunc(repo.UnreadSpans, func(v window.UnreadSpan) bool {
		return v.Kind == window.FactRequiredChecks && v.Subject == "release" && strings.Contains(v.Why, "403")
	}) {
		t.Errorf("refused classic protection: %+v", repo.UnreadSpans)
	}
	var read88, read999 bool
	for _, p := range repo.PullRequests {
		read88 = read88 || p.Number == 88
		read999 = read999 || p.Number == 999
	}
	if !read88 || read999 {
		t.Errorf("week listing: has #88=%t, has future #999=%t", read88, read999)
	}
	// The audit page past the snapshots' read is read to the end of its Link chain, and the entry
	// after the read is not kept; every ruleset of the listing is read by its id, a tag one too.
	var nextAudit, tagRuleset bool
	for _, sent := range f.github.all() {
		nextAudit = nextAudit || (sent.path == "/orgs/acme/audit-log" && strings.Contains(sent.query, "after=next-cursor"))
		tagRuleset = tagRuleset || sent.path == "/repos/acme/repo-1/rulesets/2"
	}
	if !nextAudit || bytes.Contains(audit, []byte("repo.add_member")) {
		t.Errorf("audit paging: read the next page=%t, kept the entry after the snapshots:\n%s", nextAudit, audit)
	}
	if !tagRuleset {
		t.Error("the tag ruleset of the listing was not read by its id")
	}
}

// A refused piece of a snapshot and a refused audit family are each named in the manifest,
// scoped as raw.Build reads them, and an audit family left unread leaves every reconstruction of
// the owner's repositories unread and the owner's audit read unrecorded.
func TestAdminRefusalsAreScopedUnreadEntries(t *testing.T) {
	t.Parallel()
	f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"),
		&recordedFixture{orgRuleset: true, installationsRefused: true, auditRefused: true})
	got, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []struct{ repo, owner, kind, subject, reason, detail string }{
		{owner: "acme", kind: kindAudit, subject: "team", reason: "http-403", detail: "synthetic audit refusal"},
		{repo: "acme/repo-1", kind: window.FactRequiredChecks, reason: "audit-unread", detail: "team"},
		{repo: "acme/repo-1", kind: window.FactReviewerPermission, reason: "audit-unread", detail: "team"},
		{repo: "acme/repo-1", kind: window.FactReviewerPermission, reason: ReasonRefused, detail: "installations: 403"},
		{repo: "acme/repo-1", kind: window.FactRequiredChecks, reason: ReasonRefused, detail: "organization rulesets: ruleset 3: 403"},
		{repo: "acme/repo-1", kind: window.FactRequiredChecks, subject: "release", reason: ReasonRefused, detail: "classic protection: 403"},
	} {
		if !slices.ContainsFunc(got.Unread, func(v window.UnreadableInput) bool {
			return v.Repo == want.repo && v.Owner == want.owner && v.Kind == want.kind && v.Subject == want.subject &&
				v.Reason == want.reason && strings.Contains(v.Detail, want.detail)
		}) {
			t.Errorf("the manifest lacks %+v among %+v", want, got.Unread)
		}
	}
	if _, held := got.Files["audit/acme.jsonl"]; held {
		t.Error("an audit log with a refused family was written as a read")
	}
	if slices.ContainsFunc(got.Recorded, func(v raw.RawRecorded) bool {
		return v.Kind == kindAudit || v.Kind == window.FactRequiredChecks || v.Kind == window.FactReviewerPermission
	}) {
		t.Errorf("recorded a reconstruction without its audit log: %+v", got.Recorded)
	}
	if _, err := raw.Build(f.cfg.Out, raw.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
}

// A finished collection without an owner's admin grant names its facts unread for want of it; a
// resume given the grant reads them and names that want no more.
func TestAnAdminGrantGivenOnResumeClearsItsWant(t *testing.T) {
	t.Parallel()
	f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{})
	cfg := f.cfg
	cfg.GitHubAdminTokens = nil
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	wanting := func(v window.UnreadableInput) bool { return v.Reason == ReasonNoAdminGrant }
	if !slices.ContainsFunc(rawManifest(t, cfg.Out).Unread, wanting) {
		t.Fatal("the collection without the grant named no want of it, so this test means nothing")
	}
	cfg.GitHubAdminTokens, cfg.Resume = map[string]string{"acme": fixtureAdminToken}, true
	got, err := Collect(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	manifest := rawManifest(t, cfg.Out)
	if slices.ContainsFunc(manifest.Unread, wanting) || slices.ContainsFunc(got.Unread, wanting) {
		t.Errorf("the resume given the grant still names its want: %+v", manifest.Unread)
	}
	for _, kind := range []string{kindAudit, window.FactRequiredChecks, window.FactReviewerPermission} {
		if !slices.ContainsFunc(manifest.Recorded, func(v raw.RawRecorded) bool { return v.Kind == kind }) {
			t.Errorf("the resume given the grant recorded no %s: %+v", kind, manifest.Recorded)
		}
	}
}

// GitHub answers its GraphQL rate limit with a 200 whose errors name it. The reader waits for the
// reset the answer's rateLimit names, as it waits out a REST refusal, and sends the query again.
func TestAGraphQLRateLimitAnswerIsWaitedOutAndSentAgain(t *testing.T) {
	t.Parallel()
	now := time.Date(2001, 3, 5, 13, 30, 0, 0, time.UTC)
	reset := now.Add(10 * time.Minute)
	var mu sync.Mutex
	posts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		posts++
		post := posts
		mu.Unlock()
		limit := func(remaining int) string {
			return fmt.Sprintf(`"rateLimit":{"cost":1,"remaining":%d,"limit":5000,"resetAt":%q}`, remaining, reset.Format(time.RFC3339))
		}
		switch post {
		case 1:
			fmt.Fprintf(w, `{"data":{%s}}`, limit(4999))
		case 2:
			fmt.Fprintf(w, `{"data":{%s,"repository":null},"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`, limit(0))
		default:
			fmt.Fprintf(w, `{"data":{%s,"repository":{"p20":{"isDraft":false}}}}`, limit(4998))
		}
	}))
	t.Cleanup(server.Close)
	reader, err := newGitHubReader(Config{GitHubAPI: server.URL, GitHubTokens: map[string]string{"acme": "synthetic-token"},
		Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	reader.now = func() time.Time { return now }
	var waited []time.Duration
	reader.wait = func(_ context.Context, d time.Duration) error { waited = append(waited, d); return nil }
	query := `query($owner:String!,$name:String!){rateLimit{cost remaining resetAt limit} repository(owner:$owner,name:$name){p20:pullRequest(number:20){isDraft}}}`
	answer, err := reader.query(context.Background(), "acme", query, map[string]any{"owner": "acme", "name": "repo-1"})
	if err != nil {
		t.Fatalf("the query after the rate limit's reset: %v", err)
	}
	if answer.Data == nil || answer.Data.Repository["p20"] == nil {
		t.Errorf("the answer after the wait holds no pull request: %+v", answer)
	}
	mu.Lock()
	sent := posts
	mu.Unlock()
	if want := []time.Duration{reset.Add(rateLimitMargin).Sub(now)}; sent != 3 || !slices.Equal(waited, want) {
		t.Errorf("sent %d posts and waited %v, want the probe, the refused query and its second send after %v", sent, waited, want)
	}
}

// Only GitHub's 404 "Branch not protected" says a branch requires no context: a protection
// answered whole that names no required_status_checks, and a 404 of a branch GitHub does not
// have, are refusals, never none.
func TestOnlyBranchNotProtectedReadsAsNoProtection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		body   string
		none   bool
	}{
		{name: "not protected", status: http.StatusNotFound, body: `{"message":"Branch not protected"}`, none: true},
		{name: "no such branch", status: http.StatusNotFound, body: `{"message":"Branch not found"}`},
		{name: "no required checks member", status: http.StatusOK, body: `{"url":"https://example.invalid/protection","enforce_admins":{"enabled":true}}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.status)
				fmt.Fprint(w, row.body)
			}))
			t.Cleanup(server.Close)
			reader, err := newGitHubReader(Config{GitHubAPI: server.URL, GitHubTokens: map[string]string{"acme": "synthetic-token"},
				GitHubAdminTokens: map[string]string{"acme": fixtureAdminToken}, Stderr: io.Discard})
			if err != nil {
				t.Fatal(err)
			}
			c := &collection{github: reader}
			got, err := c.readProtection(context.Background(), &repoReads{name: "acme/repo-1", owner: "acme"}, "main")
			if err != nil {
				t.Fatal(err)
			}
			if got.None != row.none || (row.none == (got.Refusal != "")) || got.Protection != nil {
				t.Errorf("the protection read as %+v, want none=%t and a refusal otherwise", got, row.none)
			}
		})
	}
}

func TestCollectionWithoutAdminGrantSendsNoAdminRead(t *testing.T) {
	t.Parallel()
	f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{})
	f.cfg.GitHubAdminTokens = nil
	got, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, sent := range f.github.all() {
		if strings.HasPrefix(sent.path, "/orgs/") || strings.HasSuffix(sent.path, "/protection") ||
			strings.HasSuffix(sent.path, "/collaborators") || strings.HasSuffix(sent.path, "/teams") || strings.Contains(sent.query, "includes_parents") {
			t.Errorf("admin read without grant: %+v", sent)
		}
	}
	for _, kind := range []string{window.FactRequiredChecks, window.FactReviewerPermission, kindAudit} {
		if !slices.ContainsFunc(got.Unread, func(v window.UnreadableInput) bool {
			return v.Kind == kind && v.Reason == ReasonNoAdminGrant && (v.Repo == "acme/repo-1" || v.Owner == "acme")
		}) {
			t.Errorf("missing no-admin entry for %s: %+v", kind, got.Unread)
		}
	}
}

func TestGraphQLErrorsAreNamedReadFailures(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		alias  bool
		reason string
	}{
		{name: "no-data", reason: "no-data"}, {name: "errors-with-data", reason: "errors-with-data"}, {name: "alias-null", alias: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{queryError: row.reason, aliasError: row.alias})
			f.cfg.GitHubAdminTokens = nil
			got, err := Collect(context.Background(), f.cfg)
			if err != nil {
				t.Fatal(err)
			}
			for _, kind := range window.PullFactKinds() {
				if !slices.ContainsFunc(got.Unread, func(v window.UnreadableInput) bool {
					return v.Repo == "acme/repo-1" && v.Subject == "#20" && v.Kind == kind && v.Reason == "graphql-error"
				}) {
					t.Errorf("unnamed failed pull %s: %+v", kind, got.Unread)
				}
			}
			_, held := got.Files[factsPath("acme/repo-1", 10)]
			if held != row.alias {
				t.Errorf("successful alias file held=%t, want %t", held, row.alias)
			}
		})
	}
}

func TestOrganizationRulesetRefusalStaysUnread(t *testing.T) {
	t.Parallel()
	f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{orgRuleset: true})
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	built, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	repo := built.Repositories["acme/repo-1"]
	if !slices.ContainsFunc(repo.UnreadSpans, func(v window.UnreadSpan) bool {
		return v.Kind == window.FactRequiredChecks && strings.Contains(v.Why, "ruleset 3") && strings.Contains(v.Why, "403")
	}) {
		t.Errorf("organization refusal: %+v", repo.UnreadSpans)
	}
}

// The refused document is sent through the real request entry point, not just the lexer.
// The count proves that even a well-formed mutation never reaches the fake.
func TestMutationAndSubscriptionBodiesAreRefusedBeforeARequest(t *testing.T) {
	t.Parallel()
	var served int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { served++; fmt.Fprint(w, `{"data":{}}`) }))
	t.Cleanup(server.Close)
	reader, err := newGitHubReader(Config{GitHubAPI: server.URL, GitHubTokens: map[string]string{"acme": "synthetic-token"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`mutation DeleteBranch { deleteRef(input:{refId:"synthetic"}){clientMutationId} }`,
		`query Safe { viewer { login } } mutation Hidden { deleteRef(input:{refId:"synthetic"}){clientMutationId} }`,
		`subscription Events { viewer { login } }`,
		`query Broken { viewer { login }`,
	} {
		_, err := reader.query(context.Background(), "acme", body, map[string]any{})
		var refused *RefusedQuery
		if !errors.As(err, &refused) || refused.Query != body || !strings.Contains(err.Error(), "refused to send") {
			t.Errorf("attempted body %q: %v", body, err)
		}
	}
	if served != 0 {
		t.Errorf("refused bodies sent %d requests", served)
	}
	for _, query := range []string{`query Safe { repository(owner:"mutation",name:"subscription"){name} }`, "# mutation\nquery Safe { viewer { login } }", `query Safe { field(text:"""mutation subscription""") }`} {
		if err := queryOnly(query); err != nil {
			t.Errorf("query with operation words in a string/comment: %v", err)
		}
	}
}

func TestRecordedFilesAreReusedAndDeterministic(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	f := recordedCollection(t, filepath.Join(dirs, "first"), &recordedFixture{})
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	before := rawManifest(t, f.cfg.Out)
	mark := f.mark()
	cfg := f.cfg
	cfg.Resume = true
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	for _, sent := range f.github.since(mark.github) {
		if sent.path == "/graphql" || strings.HasPrefix(sent.path, "/orgs/") || strings.HasSuffix(sent.path, "/check-runs") || strings.HasSuffix(sent.path, "/statuses") || strings.HasSuffix(sent.path, "/protection") || strings.HasSuffix(sent.path, "/teams") || strings.HasSuffix(sent.path, "/collaborators") || strings.Contains(sent.query, "includes_parents") {
			t.Errorf("re-read finished recorded kind: %+v", sent)
		}
	}
	after := rawManifest(t, cfg.Out)
	for _, name := range slices.Sorted(maps.Keys(before.Files)) {
		if before.Files[name] != after.Files[name] {
			t.Errorf("reused file changed: %s", name)
		}
	}
	cfg.Resume, cfg.Out = false, filepath.Join(dirs, "second")
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	sameRawDirectories(t, f.cfg.Out, cfg.Out)
}

// The stopped run is served a limit whose half it reaches, and the uninterrupted run and the
// resume in the next reset window are served one and the same larger limit: a refusal is written
// whole, rate limit headers and all (the ruleset history's), so the two directories hold the same
// bytes only where GitHub gave the two collections the same answers.
func TestBudgetStopsBeforeUnit51AndResumeInTheNextWindowFinishes(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	// Each pull request of the week beyond the window's own costs one REST read, its timeline:
	// GraphQL reads the check runs and statuses of its head. Forty take the run past 50.
	options := &recordedFixture{extra: 40}
	f := recordedCollection(t, filepath.Join(dirs, "whole"), options)
	f.cfg.GitHubAdminTokens = nil
	later := f.cfg.Now().Add(2 * time.Hour)
	f.cfg.Now = func() time.Time { return later }
	options.coreLimit, options.reset = 1000, later.Add(time.Hour)
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	cfg := f.cfg
	cfg.Out = filepath.Join(dirs, "resumed")
	earlier := later.Add(-2 * time.Hour)
	cfg.Now = func() time.Time { return earlier }
	options.coreLimit, options.reset = 100, earlier.Add(time.Hour)
	mark := f.mark()
	_, err := Collect(context.Background(), cfg)
	var stop *BudgetStop
	if !errors.As(err, &stop) || stop.Kind != SpendREST || stop.Resource != "core" || stop.Spent != 50 || stop.Next != 1 || stop.Limit != 100 || !stop.Reset.Equal(options.reset) {
		t.Fatalf("half-budget stop: %+v / %v", stop, err)
	}
	if got := len(slices.DeleteFunc(f.github.since(mark.github), func(v request) bool { return v.path == "/graphql" })); got != 50 {
		t.Fatalf("sent %d REST requests before the stop, want 50", got)
	}
	finished := rawFiles(t, cfg.Out)
	if len(finished) < 5 {
		t.Fatal("budget stop kept no useful finished inputs")
	}
	if _, present := finished[raw.RawManifestFile]; present {
		t.Fatal("budget stop wrote a completion manifest")
	}
	cfg.Resume = true
	mark = f.mark()
	if _, err := Collect(context.Background(), cfg); !errors.As(err, &stop) {
		t.Fatalf("same-window resume bypassed budget: %v", err)
	}
	if len(f.github.since(mark.github)) != 0 {
		t.Fatal("same-window resume sent a request")
	}
	cfg.Now = func() time.Time { return later }
	options.coreLimit, options.reset = 1000, later.Add(time.Hour)
	mark = f.mark()
	collected, err := Collect(context.Background(), cfg)
	if err != nil {
		t.Fatalf("next reset window resume: %v", err)
	}
	// The 50 requests of the stopped run's window count no more in the window after its reset.
	sent := len(slices.DeleteFunc(f.github.since(mark.github), func(v request) bool { return v.path == "/graphql" }))
	if !slices.ContainsFunc(collected.GitHubSpend, func(v GitHubSpend) bool {
		return v.Kind == SpendREST && v.Spent == sent && v.Limit == 1000 && v.Reset.Equal(options.reset)
	}) {
		t.Errorf("the resume sent %d REST requests in the window that resets at %s, and spent %+v", sent, stamp(options.reset),
			collected.GitHubSpend)
	}
	sameRawDirectories(t, f.cfg.Out, cfg.Out)
}

func TestGraphQLProbeAndPointsStopBeforeUnit51(t *testing.T) {
	t.Parallel()
	f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{queryLimit: 100})
	reader, err := newGitHubReader(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	mark := f.github.count()
	query := `query($owner:String!,$name:String!){rateLimit{cost remaining resetAt limit} repository(owner:$owner,name:$name){p20:pullRequest(number:20){isDraft}}}`
	variables := map[string]any{"owner": "acme", "name": "repo-1"}
	for range 49 {
		if _, err := reader.query(context.Background(), "acme", query, variables); err != nil {
			t.Fatal(err)
		}
	}
	if sent := f.github.count() - mark; sent != 50 {
		t.Fatalf("49 queries and the counted probe sent %d requests", sent)
	}
	var stop *BudgetStop
	if _, err := reader.query(context.Background(), "acme", query, variables); !errors.As(err, &stop) ||
		stop.Kind != SpendGraphQL || stop.Spent != 50 || stop.Next != 1 || stop.Limit != 100 {
		t.Fatalf("GraphQL points stop: %+v, %v", stop, err)
	}
	if sent := f.github.count() - mark; sent != 50 {
		t.Fatalf("sent request 51: reads=%d", sent)
	}
}

func TestGraphQLUnexpectedCostStopsAndChargesTheDifference(t *testing.T) {
	t.Parallel()
	f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{queryLimit: 100, queryCost: 2})
	reader, err := newGitHubReader(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	mark := f.github.count()
	query := `query($owner:String!,$name:String!){rateLimit{cost remaining resetAt limit} repository(owner:$owner,name:$name){p20:pullRequest(number:20){isDraft}}}`
	_, err = reader.query(context.Background(), "acme", query, map[string]any{"owner": "acme", "name": "repo-1"})
	var stop *BudgetStop
	if !errors.As(err, &stop) || stop.Bound != 1 || stop.Reported != 2 || stop.Query != query || stop.Spent != 3 {
		t.Fatalf("unexpected cost must charge the probe plus all reported points: %+v / %v", stop, err)
	}
	if sent := f.github.count() - mark; sent != 2 {
		t.Errorf("sent %d requests after a cost surprise, want probe plus one query", sent)
	}
}

func TestKnownTinyLimitRefusesEvenTheFirstRequest(t *testing.T) {
	t.Parallel()
	f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{})
	reader, err := newGitHubReader(f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	token, _ := reader.tokenFor("acme")
	if err := reader.budget.spend(token, SpendREST, 0, "core", 1, f.cfg.Now().Add(time.Hour), f.cfg.Now()); err != nil {
		t.Fatal(err)
	}
	_, _, err = reader.read(context.Background(), "acme", reader.api.JoinPath("repos", "acme", "repo-1"))
	var stop *BudgetStop
	if !errors.As(err, &stop) || stop.Spent != 0 || stop.Next != 1 || stop.Limit != 1 {
		t.Fatalf("tiny-limit stop: %+v / %v", stop, err)
	}
	if len(f.github.all()) != 0 {
		t.Fatal("a request was sent although one unit exceeded the known half-limit")
	}
}

// A ruleset GitHub answers with a 200 that is no JSON object is a refusal the rules snapshot holds,
// a repository's and an organization's apart, as a protection answered so is: the snapshot still
// encodes, and the collection reads on rather than ending.
func TestARulesetAnsweredWithNoJSONObjectIsARefusal(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/repo-1/rulesets":
			fmt.Fprint(w, `[{"id":1,"target":"branch","source_type":"Repository","source":"acme/repo-1"},`+
				`{"id":3,"target":"branch","source_type":"Organization","source":"acme"}]`)
		case "/repos/acme/repo-1/rulesets/1":
			fmt.Fprint(w, `<html>a proxy's page</html>`)
		case "/orgs/acme/rulesets/3":
			fmt.Fprint(w, `[]`)
		default:
			t.Errorf("unexpected read: %s", r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	reader, err := newGitHubReader(Config{GitHubAPI: server.URL, GitHubTokens: map[string]string{"acme": "synthetic-token"},
		GitHubAdminTokens: map[string]string{"acme": fixtureAdminToken}, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	c := &collection{github: reader}
	r := &repoReads{name: "acme/repo-1", owner: "acme", id: 1, defaultBranch: "main"}
	if err := c.readRules(context.Background(), r); err != nil {
		t.Fatalf("the rules of rulesets answered with no JSON object: %v", err)
	}
	for _, want := range []string{
		"rulesets: ruleset 1: GitHub's answer of it is no JSON object",
		"organization rulesets: ruleset 3: GitHub's answer of it is no JSON object",
	} {
		if !slices.ContainsFunc(c.unread, func(v window.UnreadableInput) bool {
			return v.Repo == "acme/repo-1" && v.Kind == window.FactRequiredChecks && v.Reason == ReasonRefused && v.Detail == want
		}) {
			t.Errorf("the collection names no refusal %q among %+v", want, c.unread)
		}
	}
	if r.rules == nil || len(r.rules.Sets) != 0 {
		t.Errorf("the rules read: %+v", r.rules)
	}
}

// headReads is the path of each REST read of a head's check runs or statuses among the requests
// sent, and the number of heads each GraphQL query of heads' results named, in order.
func headReads(sent []request) (rest []string, batches []int) {
	for _, one := range sent {
		switch {
		case strings.HasSuffix(one.path, "/check-runs") || strings.HasSuffix(one.path, "/statuses"):
			rest = append(rest, one.path)
		case one.path == "/graphql" && strings.Contains(one.body, ":object("):
			batches = append(batches, strings.Count(one.body, ":object("))
		}
	}
	return rest, batches
}

// head10Runs is every check run both fakes give of head10, every attempt of each, as the window
// holds them.
func head10Runs(t *testing.T, f *fixture) []window.HeadCheckRun {
	return []window.HeadCheckRun{
		{Head: f.head10, ID: 1, Name: "ci/test", AppID: 7, AppSlug: "legion-reviewer", Status: "completed", Conclusion: "failure",
			Started: at(t, "2001-03-05T10:00:00Z"), Completed: at(t, "2001-03-05T10:01:00Z")},
		{Head: f.head10, ID: 2, Name: "ci/test", AppID: 7, AppSlug: "legion-reviewer", Status: "completed", Conclusion: "skipped",
			Started: at(t, "2001-03-05T10:03:00Z"), Completed: at(t, "2001-03-05T10:02:00Z")},
		{Head: f.head10, ID: 3, Name: "ci/lint", AppID: 15368, AppSlug: "github-actions", Status: "in_progress",
			Started: at(t, "2001-03-05T10:04:00Z")},
	}
}

// sameCheckRuns says whether two lists hold the same check runs in the same order.
func sameCheckRuns(a, b []window.HeadCheckRun) bool {
	return slices.EqualFunc(a, b, func(x, y window.HeadCheckRun) bool {
		return x.Head == y.Head && x.ID == y.ID && x.Name == y.Name && x.AppID == y.AppID && x.AppSlug == y.AppSlug &&
			x.Status == y.Status && x.Conclusion == y.Conclusion && x.Started.Equal(y.Started) && x.Completed.Equal(y.Completed)
	})
}

// A collection reads each head's check runs and statuses in GraphQL queries of at most headBatch
// heads, and sends no REST read of a head whose answer holds them whole: every check run, every
// attempt of each, with the App of its suite and in the small letters REST gives, and a head with
// no status at all as an empty read.
func TestHeadResultsAreReadInGraphQLBatches(t *testing.T) {
	t.Parallel()
	f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{extra: 20, noStatuses: true})
	f.cfg.GitHubAdminTokens = nil
	collected, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	rest, batches := headReads(f.github.all())
	if len(rest) != 0 {
		t.Errorf("read heads' results over REST although GraphQL gave them whole: %v", rest)
	}
	if len(batches) < 2 || batches[0] != headBatch || slices.Max(batches) > headBatch {
		t.Errorf("GraphQL queries of %v heads, want more than one, each of at most %d and the first one full", batches, headBatch)
	}
	asked, written := 0, 0
	for _, heads := range batches {
		asked += heads
	}
	for name := range collected.Files {
		if strings.HasPrefix(name, raw.RawChecksDir+"/") {
			written++
		}
	}
	if asked != written {
		t.Errorf("the queries named %d heads and the collection wrote the check runs of %d", asked, written)
	}
	built, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	repo := built.Repositories["acme/repo-1"]
	if got, want := pullRequest(t, repo, 10).CheckRuns, head10Runs(t, f); !sameCheckRuns(got, want) {
		t.Errorf("the check runs of head10 from GraphQL:\n%+v\nwant\n%+v", got, want)
	}
	if twenty := pullRequest(t, repo, 20); len(twenty.Statuses) != 0 || repo.UnreadAt(window.FactStatuses, "#20", at(t, "2001-03-05T11:00:00Z")) {
		t.Errorf("a head with no status: statuses %+v, unread spans %+v", twenty.Statuses, repo.UnreadSpans)
	}
	if body, err := os.ReadFile(filepath.Join(f.cfg.Out, headPath("acme/repo-1", f.head20, window.FactStatuses))); err != nil ||
		string(body) != "[]\n" {
		t.Errorf("the statuses of a head with none: %q, %v", body, err)
	}
}

// A head whose GraphQL answer may not hold every check run has them read over REST, every page:
// where its check suites or a suite's runs go on past their page, and where a suite of runs names
// no App, which REST names of each run. The window holds the runs the answer held whole gives.
func TestHeadCheckRunsTheAnswerMayLackAreReadOverREST(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"suites-next", "runs-next", "no-app"} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{headAnswer: answer, noStatuses: true})
			f.cfg.GitHubAdminTokens = nil
			if _, err := Collect(context.Background(), f.cfg); err != nil {
				t.Fatal(err)
			}
			rest, _ := headReads(f.github.all())
			if want := "/repos/acme/repo-1/commits/" + f.head10 + "/check-runs"; !slices.Equal(rest, []string{want, want}) {
				t.Errorf("REST reads of heads' results %v, want both pages of %s alone", rest, want)
			}
			built, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got, want := pullRequest(t, built.Repositories["acme/repo-1"], 10).CheckRuns, head10Runs(t, f); !sameCheckRuns(got, want) {
				t.Errorf("the check runs of head10 from REST:\n%+v\nwant\n%+v", got, want)
			}
		})
	}
}

// A head with a commit status has its statuses read over REST, which gives every status it was
// ever given with its creation; its check runs, which the GraphQL answer holds whole, are not.
func TestAHeadWithAStatusHasItsStatusesReadOverREST(t *testing.T) {
	t.Parallel()
	f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{})
	f.cfg.GitHubAdminTokens = nil
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	rest, _ := headReads(f.github.all())
	if want := "/repos/acme/repo-1/commits/" + f.head20 + "/statuses"; !slices.Equal(rest, []string{want}) {
		t.Errorf("REST reads of heads' results %v, want the statuses of head20 alone", rest)
	}
	built, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := []window.HeadStatus{
		{Head: f.head20, Context: "ci/status", State: "pending", At: at(t, "2001-03-05T11:00:00Z")},
		{Head: f.head20, Context: "ci/status", State: "success", At: at(t, "2001-03-05T11:01:00Z")},
	}
	if got := pullRequest(t, built.Repositories["acme/repo-1"], 20).Statuses; !slices.EqualFunc(got, want, func(a, b window.HeadStatus) bool {
		return a.Head == b.Head && a.Context == b.Context && a.State == b.State && a.At.Equal(b.At)
	}) {
		t.Errorf("the statuses of head20:\n%+v\nwant\n%+v", got, want)
	}
}

// A head GitHub's GraphQL answer gives no commit of, or names an error of, is read over REST, and
// GitHub's refusal there names it unread as the REST read alone did: no file of it is written,
// and the window holds the span it stood on unread.
func TestAHeadTheGraphQLAnswerLacksIsReadOverREST(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ answer, reason string }{{"null", "http-404"}, {"alias-error", "http-422"}} {
		t.Run(row.answer, func(t *testing.T) {
			t.Parallel()
			f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{headAnswer: row.answer})
			f.cfg.GitHubAdminTokens = nil
			collected, err := Collect(context.Background(), f.cfg)
			if err != nil {
				t.Fatal(err)
			}
			rest, _ := headReads(f.github.all())
			for kind, route := range map[string]string{window.FactChecks: "check-runs", window.FactStatuses: "statuses"} {
				if read := "/repos/acme/repo-1/commits/" + f.head10 + "/" + route; !slices.Contains(rest, read) {
					t.Errorf("no REST read %s among %v", read, rest)
				}
				if !slices.ContainsFunc(collected.Unread, func(v window.UnreadableInput) bool {
					return v.Repo == "acme/repo-1" && v.Kind == kind && v.Subject == f.head10 && v.Reason == row.reason &&
						strings.Contains(v.Detail, "#10")
				}) {
					t.Errorf("the %s of head10 are not named unread with %s: %+v", kind, row.reason, collected.Unread)
				}
				if _, held := collected.Files[headPath("acme/repo-1", f.head10, kind)]; held {
					t.Errorf("wrote the %s of head10, which GitHub refused", kind)
				}
			}
			built, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			repo := built.Repositories["acme/repo-1"]
			if ten := pullRequest(t, repo, 10); len(ten.CheckRuns) != 0 || !repo.UnreadAt(window.FactChecks, "#10", at(t, "2001-03-05T10:00:00Z")) {
				t.Errorf("head10 refused: check runs %+v, unread spans %+v", ten.CheckRuns, repo.UnreadSpans)
			}
		})
	}
}

// A commit a pull request's timeline and GraphQL facts place only at or after the inputs' end,
// the head the pull request stands on now among them, is no head the collection reads: the window
// holds no moment it stands on. A commit they place before the end, also where they place it
// after the end too, one they place with no time, and each head a read names are read.
func TestHeadsPastTheInputsEndAreNotRead(t *testing.T) {
	t.Parallel()
	end := at(t, "2001-03-05T13:30:00Z")
	sha := func(digit string) string { return strings.Repeat(digit, 40) }
	before, after, both, untimed, forced, forcedAfter := sha("a"), sha("b"), sha("c"), sha("d"), sha("e"), sha("f")
	nowAfter, nowForcedAfter, nowBoth, now, named := sha("1"), sha("2"), sha("3"), sha("4"), sha("5")
	c := &collection{end: end}
	r := &repoReads{
		name: "acme/repo-1", owner: "acme", numbers: []int{1, 2, 4}, week: []int{3},
		pulls: map[int]raw.PullRequest{1: {Number: 1, HeadSHA: nowAfter}, 2: {Number: 2, HeadSHA: nowForcedAfter},
			3: {Number: 3, HeadSHA: nowBoth}, 4: {Number: 4, HeadSHA: now}},
		timelines: map[int][]raw.TimelineEvent{
			1: {
				{Kind: raw.EventCommitted, Commit: before, At: end.Add(-time.Minute)},
				{Kind: raw.EventCommitted, Commit: both, At: end.Add(-time.Hour)},
				{Kind: raw.EventCommitted, Commit: after, At: end},
				{Kind: raw.EventForcePushed, Commit: both, At: end.Add(time.Hour)},
				{Kind: raw.EventCommitted, Commit: untimed},
				{Kind: raw.EventCommitted, Commit: nowAfter, At: end.Add(time.Minute)},
			},
			3: {
				{Kind: raw.EventForcePushed, Commit: nowBoth, At: end.Add(time.Minute)},
				{Kind: raw.EventCommitted, Commit: nowBoth, At: end.Add(-time.Minute)},
			},
		},
		facts: map[int]raw.RawPullFacts{2: {TimelineItems: &raw.PullFactTimeline{Nodes: []raw.PullFactEvent{
			{Type: "HeadRefForcePushedEvent", CreatedAt: end.Add(-time.Second), AfterCommit: &raw.FactCommit{OID: forced}},
			{Type: "HeadRefForcePushedEvent", CreatedAt: end.Add(time.Second), AfterCommit: &raw.FactCommit{OID: forcedAfter}},
			{Type: "HeadRefForcePushedEvent", CreatedAt: end.Add(time.Minute), AfterCommit: &raw.FactCommit{OID: nowForcedAfter}},
		}}}},
		reads: []mergeStateRead{{number: 2, headSHA: named, recordedHead: after, at: end.Add(time.Hour)}},
	}
	got := c.headsOf(r)
	want := map[string][]int{before: {1}, both: {1}, untimed: {1}, forced: {2}, named: {2}, after: {2}, nowBoth: {3}, now: {4}}
	if !maps.EqualFunc(got, want, slices.Equal[[]int]) {
		t.Errorf("heads read %v, want %v", got, want)
	}
}

// queryBound holds a query of heads' results to no fewer points than GitHub charged for it (1
// for 1 head, 2 for 10 and 3 for 15), so that no such query stops the collection as a cost above
// its bound, and still holds a query of pull requests' facts to its 1 point.
func TestQueryBoundCoversWhatGitHubChargedForHeads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ heads, charged, bound int }{{1, 1, 1}, {10, 2, 3}, {headBatch, 3, 4}} {
		batch := make([]headAsk, row.heads)
		for i := range batch {
			batch[i] = headAsk{sha: fmt.Sprintf("%040x", i+1)}
		}
		document := headsQuery(batch)
		if err := queryOnly(document); err != nil {
			t.Errorf("the query of %d heads: %v", row.heads, err)
		}
		if got := queryBound(document); got != row.bound || got < row.charged {
			t.Errorf("the bound of a query of %d heads is %d, want %d, no less than the %d GitHub charged", row.heads, got,
				row.bound, row.charged)
		}
	}
	facts := strings.Repeat(` p1:pullRequest(number:1){timelineItems(first:100){totalCount}}`, factsBatch)
	if got := queryBound(`query{repository(owner:"acme",name:"repo-1"){` + facts + `}}`); got != 1 {
		t.Errorf("the bound of a query of %d pull requests' facts is %d, want 1", factsBatch, got)
	}
}

// A repository whose pull-request listing GitHub refuses (for example a fork with pull requests
// disabled, which answers 404 on /pulls while /repos/<owner>/<name> answers 200) is named unread
// as a repository and does not end the collection; a fatal error such as 401 still ends it.
func TestARefusedWeekPullListingRecordsUnreadAndDoesNotStopTheCollection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		status  int
		wantErr bool
	}{
		{name: "404 pull requests disabled", status: http.StatusNotFound},
		{name: "401 unauthorized still fails", status: http.StatusUnauthorized, wantErr: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.status)
				fmt.Fprint(w, `{"message":"Not Found"}`)
			}))
			t.Cleanup(server.Close)
			reader, err := newGitHubReader(Config{GitHubAPI: server.URL, GitHubTokens: map[string]string{"acme": "synthetic-token"},
				Stderr: io.Discard})
			if err != nil {
				t.Fatal(err)
			}
			c := &collection{github: reader, out: t.TempDir()}
			err = c.readRecorded(context.Background(), &repoReads{name: "acme/fork-no-prs", owner: "acme"})
			if row.wantErr {
				if err == nil {
					t.Fatal("401 returned nil error")
				}
				return
			}
			if err != nil {
				t.Fatalf("404 ended readRecorded: %v", err)
			}
			if len(c.recorded) != 0 {
				t.Errorf("recorded facts for an unreadable repository: %+v", c.recorded)
			}
			if !slices.ContainsFunc(c.unread, func(u window.UnreadableInput) bool {
				return u.Kind == "repository" && u.Subject == "acme/fork-no-prs" && u.Reason == "http-404"
			}) {
				t.Errorf("missing repository unread entry: %+v", c.unread)
			}
		})
	}
}
