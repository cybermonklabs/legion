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
	if len(ten.CheckRuns) != 2 || ten.CheckRuns[0].Conclusion != "failure" || ten.CheckRuns[1].Conclusion != "skipped" ||
		!ten.CheckRuns[1].Started.After(ten.CheckRuns[1].Completed) {
		t.Errorf("check attempts: %+v", ten.CheckRuns)
	}
	twenty := pullRequest(t, repo, 20)
	if len(twenty.Statuses) != 1 || twenty.Statuses[0].Context != "ci/status" {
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
		return v.Kind == kindStack && v.Subject == "#10" && strings.Contains(v.Why, "stack 8")
	}) {
		t.Errorf("unread historical stack: %+v", repo.UnreadSpans)
	}
	if !slices.ContainsFunc(collected.Unread, func(v window.UnreadableInput) bool {
		return v.Repo == "acme/repo-1" && v.Kind == kindChecks && v.Subject == fixtureForcedHead && strings.Contains(v.Detail, "#10") && v.Reason == "http-500"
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
		return v.Kind == kindRequiredChecks && v.Subject == "release" && strings.Contains(v.Why, "403")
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
		{repo: "acme/repo-1", kind: kindRequiredChecks, reason: "audit-unread", detail: "team"},
		{repo: "acme/repo-1", kind: kindReviewerPermission, reason: "audit-unread", detail: "team"},
		{repo: "acme/repo-1", kind: kindReviewerPermission, reason: ReasonRefused, detail: "installations: 403"},
		{repo: "acme/repo-1", kind: kindRequiredChecks, reason: ReasonRefused, detail: "organization rulesets: ruleset 3: 403"},
		{repo: "acme/repo-1", kind: kindRequiredChecks, subject: "release", reason: ReasonRefused, detail: "classic protection: 403"},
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
		return v.Kind == kindAudit || v.Kind == kindRequiredChecks || v.Kind == kindReviewerPermission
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
	for _, kind := range []string{kindAudit, kindRequiredChecks, kindReviewerPermission} {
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
	reads, readsMu := 0, sync.Mutex{}
	reader, err := newGitHubReader(Config{GitHubAPI: server.URL, GitHubTokens: map[string]string{"acme": "synthetic-token"},
		Stderr: io.Discard}, &reads, &readsMu)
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
			reads, mu := 0, sync.Mutex{}
			reader, err := newGitHubReader(Config{GitHubAPI: server.URL, GitHubTokens: map[string]string{"acme": "synthetic-token"},
				GitHubAdminTokens: map[string]string{"acme": fixtureAdminToken}, Stderr: io.Discard}, &reads, &mu)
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
	for _, kind := range []string{kindRequiredChecks, kindReviewerPermission, kindAudit} {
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
			for _, kind := range pullFactKinds {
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
		return v.Kind == kindRequiredChecks && strings.Contains(v.Why, "ruleset 3") && strings.Contains(v.Why, "403")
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
	reads, mu := 0, sync.Mutex{}
	reader, err := newGitHubReader(Config{GitHubAPI: server.URL, GitHubTokens: map[string]string{"acme": "synthetic-token"}}, &reads, &mu)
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
	if served != 0 || reads != 0 {
		t.Errorf("refused bodies sent %d requests, counted %d", served, reads)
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
	options := &recordedFixture{extra: 16}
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
	reads, mu := 0, sync.Mutex{}
	reader, err := newGitHubReader(f.cfg, &reads, &mu)
	if err != nil {
		t.Fatal(err)
	}
	query := `query($owner:String!,$name:String!){rateLimit{cost remaining resetAt limit} repository(owner:$owner,name:$name){p20:pullRequest(number:20){isDraft}}}`
	variables := map[string]any{"owner": "acme", "name": "repo-1"}
	for range 49 {
		if _, err := reader.query(context.Background(), "acme", query, variables); err != nil {
			t.Fatal(err)
		}
	}
	if reads != 50 {
		t.Fatalf("49 queries and the counted probe sent %d requests", reads)
	}
	var stop *BudgetStop
	if _, err := reader.query(context.Background(), "acme", query, variables); !errors.As(err, &stop) ||
		stop.Kind != SpendGraphQL || stop.Spent != 50 || stop.Next != 1 || stop.Limit != 100 {
		t.Fatalf("GraphQL points stop: %+v, %v", stop, err)
	}
	if reads != 50 {
		t.Fatalf("sent request 51: reads=%d", reads)
	}
}

func TestGraphQLUnexpectedCostStopsAndChargesTheDifference(t *testing.T) {
	t.Parallel()
	f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{queryLimit: 100, queryCost: 2})
	reads, mu := 0, sync.Mutex{}
	reader, err := newGitHubReader(f.cfg, &reads, &mu)
	if err != nil {
		t.Fatal(err)
	}
	query := `query($owner:String!,$name:String!){rateLimit{cost remaining resetAt limit} repository(owner:$owner,name:$name){p20:pullRequest(number:20){isDraft}}}`
	_, err = reader.query(context.Background(), "acme", query, map[string]any{"owner": "acme", "name": "repo-1"})
	var stop *BudgetStop
	if !errors.As(err, &stop) || stop.Bound != 1 || stop.Reported != 2 || stop.Query != query || stop.Spent != 3 {
		t.Fatalf("unexpected cost must charge the probe plus all reported points: %+v / %v", stop, err)
	}
	if reads != 2 {
		t.Errorf("sent %d requests after a cost surprise, want probe plus one query", reads)
	}
}

func TestKnownTinyLimitRefusesEvenTheFirstRequest(t *testing.T) {
	t.Parallel()
	f := recordedCollection(t, filepath.Join(t.TempDir(), "raw"), &recordedFixture{})
	reads, mu := 0, sync.Mutex{}
	reader, err := newGitHubReader(f.cfg, &reads, &mu)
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
	if reads != 0 || len(f.github.all()) != 0 {
		t.Fatal("a request was sent although one unit exceeded the known half-limit")
	}
}
