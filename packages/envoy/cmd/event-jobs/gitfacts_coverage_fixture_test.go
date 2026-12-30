package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	coverageRepo    = "example-org/example-proofs"
	coverageProject = "EXAMPLE"
	coverageID      = 4242
	mainRef         = "refs/heads/main"
	noCommit        = "0000000000000000000000000000000000000000"
)

func minute(m int) time.Time { return factsT0.Add(time.Duration(m) * time.Minute) }

type coveragePull struct {
	number   int
	base     string
	baseID   int64
	head     string
	sha      string
	created  time.Time
	updated  time.Time
	mergedAt time.Time
}

type coverageGitHub struct {
	server *httptest.Server

	mu         sync.Mutex
	asked      string
	name       string
	id         int64
	branch     string
	now        time.Time
	pageSize   int
	pulls      []coveragePull
	activity   []refEntry
	otherRefs  map[string][]refEntry
	refuse     map[string]int
	onRequest  func(kind string, page int)
	requests   []string
	reportLast int
}

func newCoverageGitHub(t *testing.T, repository string) *coverageGitHub {
	t.Helper()
	g := &coverageGitHub{asked: repository, name: repository, id: coverageID, branch: "main", pageSize: 100, refuse: map[string]int{}}
	g.server = httptest.NewServer(g)
	t.Cleanup(g.server.Close)
	return g
}

func (g *coverageGitHub) pull(number int) *coveragePull {
	for n := range g.pulls {
		if g.pulls[n].number == number {
			return &g.pulls[n]
		}
	}
	return nil
}

func (g *coverageGitHub) link(w http.ResponseWriter, r *http.Request, relations map[string]url.Values) {
	var links []string
	for relation, values := range relations {
		query := r.URL.Query()
		for key := range values {
			query.Set(key, values.Get(key))
		}
		links = append(links, fmt.Sprintf(`<%s%s?%s>; rel="%s"`, g.server.URL, r.URL.Path, query.Encode(), relation))
	}
	if len(links) > 0 {
		w.Header().Set("Link", strings.Join(links, ", "))
	}
}

func (g *coverageGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	query := r.URL.Query()
	kind := strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/repos/"+g.asked), "/")
	page := max(1, atoi(query.Get("page")))
	request := cmp.Or(kind, "repository")
	if kind == "pulls" {
		request += " " + strconv.Itoa(page)
	}
	if g.onRequest != nil {
		g.onRequest(request, len(g.requests))
	}
	g.requests = append(g.requests, request)
	w.Header().Set("Date", g.now.Format(http.TimeFormat))
	if status := cmp.Or(g.refuse[request], g.refuse[kind]); status != 0 {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"message":"refused"}`))
		return
	}
	size := min(g.pageSize, cmp.Or(atoi(query.Get("per_page")), 30))
	switch kind {
	case "":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": g.id, "full_name": g.name, "default_branch": g.branch})
	case "pulls":
		pulls := slices.Clone(g.pulls)
		slices.SortStableFunc(pulls, func(a, b coveragePull) int {
			if query.Get("sort") == "updated" {
				return b.updated.Compare(a.updated)
			}
			return a.created.Compare(b.created)
		})
		last := max(1, (len(pulls)+size-1)/size)
		relations := map[string]url.Values{}
		if page < last {
			relations["next"] = url.Values{"page": {strconv.Itoa(page + 1)}}
			relations["last"] = url.Values{"page": {strconv.Itoa(cmp.Or(g.reportLast, last))}}
		}
		g.link(w, r, relations)
		answer := []map[string]any{}
		for _, p := range pulls[min((page-1)*size, len(pulls)):min(page*size, len(pulls))] {
			item := map[string]any{"number": p.number, "state": "open", "created_at": p.created.Format(time.RFC3339), "updated_at": p.updated.Format(time.RFC3339),
				"merged_at": nil, "merge_commit_sha": p.sha, "head": map[string]any{"sha": p.head},
				"base": map[string]any{"ref": p.base, "repo": map[string]any{"id": p.baseID}}}
			if !p.mergedAt.IsZero() {
				item["state"], item["merged_at"] = "closed", p.mergedAt.Format(time.RFC3339)
			}
			answer = append(answer, item)
		}
		_ = json.NewEncoder(w).Encode(answer)
	case "activity":
		var entries []refEntry
		ref := query.Get("ref")
		log := g.activity
		if ref != mainRef {
			log = g.otherRefs[ref]
		}
		for _, e := range slices.Backward(log) {
			entries = append(entries, e)
		}
		start := 0
		if after := query.Get("after"); after != "" {
			start = 1 + slices.IndexFunc(entries, func(e refEntry) bool { return strconv.FormatInt(e.id, 10) == after })
		}
		end := min(start+size, len(entries))
		if end < len(entries) {
			g.link(w, r, map[string]url.Values{"next": {"after": {strconv.FormatInt(entries[end-1].id, 10)}}})
		}
		answer := []map[string]any{}
		for _, e := range entries[start:end] {
			answer = append(answer, map[string]any{"id": e.id, "before": e.before, "after": e.after, "ref": ref,
				"timestamp": e.at.Format(time.RFC3339), "activity_type": e.kind})
		}
		_ = json.NewEncoder(w).Encode(answer)
	default:
		http.NotFound(w, r)
	}
}

func atoi(text string) int {
	n, _ := strconv.Atoi(text)
	return n
}

type fakeCoverageStore struct {
	registry     []registration
	publications []publicationRow
	claims       []publicationReceipt
	stored       []storedFact
	fault        string
	closed       []storedClose
	sources      [2][]sourceRow
	unconfirmed  [2][]sourceRow
	conflicts    []coverageFactRow
	unreadable   bool
	behind       bool
	refuseTies   error
	refusePublic error
	refuseOpen   error
	refuseNames  error
	onCommit     func()
}

func (f *fakeCoverageStore) open(context.Context) error { return f.refuseOpen }

func (f *fakeCoverageStore) registrations(context.Context) ([]registration, error) {
	return f.registry, nil
}

func (f *fakeCoverageStore) streams(context.Context) ([]coverageStream, error) {
	var streams []coverageStream
	for _, p := range f.publications {
		if s := (coverageStream{p.Project, p.Repo}); !slices.Contains(streams, s) {
			streams = append(streams, s)
		}
	}
	return streams, nil
}

func (f *fakeCoverageStore) newest(stream coverageStream) *publicationRow {
	var newest *publicationRow
	for n := range f.publications {
		if p := &f.publications[n]; p.Project == stream.Project && p.Repo == stream.Repo && (newest == nil || p.Seq > newest.Seq) {
			newest = p
		}
	}
	return newest
}

func (f *fakeCoverageStore) base(_ context.Context, stream coverageStream) (*basePublication, error) {
	newest := f.newest(stream)
	if newest == nil {
		return nil, nil
	}
	base := &basePublication{publicationRow: *newest, fault: f.fault}
	base.Segments = slices.Clone(base.Segments)
	receipts := slices.Clone(f.claims)
	for _, p := range f.publications {
		if p.Project == base.Project && p.Repo == base.Repo && (p.Seq == base.Seq || p.Seq+1 == base.Seq) || p.Version == base.BaseVersion {
			receipts = append(receipts, receiptOf(p))
		}
	}
	if base.usable() && !base.follows(receipts) {
		base.fault = "base_not_committed"
	}
	if base.usable() {
		for _, named := range newest.Facts {
			for _, fact := range f.stored {
				if fact.FactID == named.FactID && fact.Content == named.Content {
					if !slices.ContainsFunc(f.publications, func(p publicationRow) bool {
						claim := receiptOf(p)
						claim.Phase = "claim"
						return p.Version == fact.Version && slices.Contains(p.Facts, named) && slices.Contains(f.claims, claim)
					}) {
						return &basePublication{publicationRow: *newest, fault: "facts_outside_history"}, nil
					}
					base.facts = append(base.facts, fact)
				}
			}
		}
	}
	return base, nil
}

func receiptOf(p publicationRow) publicationReceipt {
	return publicationReceipt{p.Repo, p.Seq, "commit", p.Version, p.BaseVersion, p.Ref}
}

func (f *fakeCoverageStore) closes(context.Context, uint64, string) ([]storedClose, error) {
	return f.closed, nil
}

func newestRows(rows []sourceRow) []sourceRow {
	newest := map[[2]string]millis{}
	for _, row := range rows {
		key := [2]string{row.Repo, row.SHA}
		newest[key] = max(newest[key], row.RunAt)
	}
	return slices.DeleteFunc(slices.Clone(rows), func(row sourceRow) bool { return row.RunAt != newest[[2]string{row.Repo, row.SHA}] })
}

func finalRows(rows []sourceRow) []sourceRow {
	newest := newestRows(rows)
	var final []sourceRow
	for n, row := range newest {
		if !slices.ContainsFunc(newest[n+1:], func(later sourceRow) bool { return later.Repo == row.Repo && later.SHA == row.SHA }) {
			final = append(final, row)
		}
	}
	return final
}

func (f *fakeCoverageStore) compact() {
	for n, rows := range f.sources {
		f.sources[n] = finalRows(rows)
	}
}

func (f *fakeCoverageStore) proofs(_ context.Context, names []string) ([]proofRead, error) {
	if f.unreadable {
		return nil, errors.New("a replica cannot be read")
	}
	var reads []proofRead
	for n := range f.sources {
		named := func(rows []sourceRow) []sourceRow {
			return slices.DeleteFunc(slices.Clone(rows), func(row sourceRow) bool { return !slices.Contains(names, row.Repo) })
		}
		reads = append(reads, proofRead{finalRows(named(f.sources[n])), newestRows(named(slices.Concat(f.sources[n], f.unconfirmed[n])))})
	}
	if f.behind {
		reads[1].payload = nil
		return reads, errors.New("REPLICA_IS_NOT_IN_QUORUM")
	}
	return reads, nil
}

func (f *fakeCoverageStore) remember(_ context.Context, conflicts []coverageFactRow) error {
	if f.refuseTies != nil {
		return f.refuseTies
	}
	for _, row := range conflicts {
		shape := coverageFactRow{Project: row.Project, RepositoryID: row.RepositoryID, SHA: row.SHA, FactID: row.FactID, Version: row.Version, Kind: "conflict",
			Boundary: "source", FirstParent: row.FirstParent, ProofRule: "v5", SourceRunAt: row.SourceRunAt, Evidence: resultIncomplete, Files: []coverageFile{}}
		if !reflect.DeepEqual(row, shape) || row.SourceRunAt == nil || row.FirstParent == "" || row.RepositoryID == 0 {
			return fmt.Errorf("the conflict of %s breaks a constraint of the table", row.SHA)
		}
	}
	f.conflicts = append(f.conflicts, conflicts...)
	return nil
}

func (f *fakeCoverageStore) namedElsewhere(_ context.Context, project string, repositoryIDs []uint64) (bool, error) {
	named := func(id *uint64) bool { return id != nil && slices.Contains(repositoryIDs, *id) }
	return slices.ContainsFunc(f.publications, func(p publicationRow) bool {
		return p.Project != project && (named(p.RepositoryID) || slices.ContainsFunc(p.Segments, func(i coverageInterval) bool { return named(i.RepositoryID) }))
	}) || slices.ContainsFunc(slices.Concat(factRowsOf(f.stored), f.conflicts), func(row coverageFactRow) bool {
		return row.Project != project && named(&row.RepositoryID)
	}), f.refuseNames
}

func (f *fakeCoverageStore) latest(_ context.Context, project string, repositoryID uint64) ([]publishedResult, error) {
	return latestOf(slices.Concat(factRowsOf(f.stored), f.conflicts), project, repositoryID), nil
}

func latestOf(facts []coverageFactRow, project string, repositoryID uint64) []publishedResult {
	newest := map[string]millis{}
	var rows []publishedResult
	for _, fact := range facts {
		if fact.Project != project || fact.RepositoryID != repositoryID || fact.SourceRunAt == nil {
			continue
		}
		newest[fact.SHA] = max(newest[fact.SHA], *fact.SourceRunAt)
		tied := uint8(0)
		if fact.Kind == "conflict" {
			tied = 1
		}
		rows = append(rows, publishedResult{fact.SHA, *fact.SourceRunAt, fact.FirstParent, fact.ProofRule, proofResult{fact.Evidence, fact.Files}, tied})
	}
	return slices.DeleteFunc(rows, func(row publishedResult) bool { return row.RunAt != newest[row.SHA] })
}

func (f *fakeCoverageStore) publish(_ context.Context, row publicationRow, former *basePublication, fresh []coverageFactRow, kept []storedFact) error {
	if f.refusePublic != nil {
		return f.refusePublic
	}
	for _, fact := range slices.Concat(factRowsOf(kept), fresh) {
		tied := fact.Evidence == resultIncomplete && len(fact.Files) == 0
		for _, last := range latestOf(factRowsOf(f.stored), fact.Project, fact.RepositoryID) {
			if at := fact.SourceRunAt; last.SHA == fact.SHA && at != nil && (*at < last.RunAt ||
				*at == last.RunAt && !tied && !reflect.DeepEqual(last, publishedResult{fact.SHA, *at, fact.FirstParent, fact.ProofRule, proofResult{fact.Evidence, fact.Files}, 0})) {
				return fmt.Errorf("the fact of %s has a result of %s, and one of %s is published", fact.SHA, at.time(), last.RunAt.time())
			}
		}
	}
	row.Facts, row.Phase = []namedFact{}, "commit"
	for _, fact := range fresh {
		hashed := fact
		hashed.SourceRunAt = nil
		text, err := json.Marshal(hashed)
		if err != nil {
			return err
		}
		f.stored = append(f.stored, storedFact{fact, fmt.Sprintf("%x", sha256.Sum256(text))})
		row.Facts = append(row.Facts, namedFact{fact.FactID, f.stored[len(f.stored)-1].Content, fact.Version})
	}
	for _, fact := range kept {
		row.Facts = append(row.Facts, namedFact{fact.FactID, fact.Content, fact.Version})
	}
	if f.onCommit != nil {
		f.onCommit()
	}
	if former != nil {
		if newest := f.newest(coverageStream{former.Project, former.Repo}); newest.Seq != former.Seq {
			return fmt.Errorf("the former name has number %d, and the run read number %d", newest.Seq, former.Seq)
		}
	}
	if newest := f.newest(coverageStream{row.Project, row.Repo}); newest != nil && row.Seq != newest.Seq+1 || newest == nil && row.Seq != 1 {
		return fmt.Errorf("publication number %d does not follow the newest", row.Seq)
	}
	if err := publicationFault(row, slices.Concat(factRowsOf(kept), fresh)); err != nil {
		return err
	}
	claim := receiptOf(row)
	claim.Phase = "claim"
	f.publications, f.claims, f.fault = append(f.publications, row), append(f.claims, claim), ""
	return nil
}

func factRowsOf(facts []storedFact) []coverageFactRow {
	rows := make([]coverageFactRow, len(facts))
	for n, fact := range facts {
		rows[n] = fact.coverageFactRow
	}
	return rows
}

func publicationFault(row publicationRow, facts []coverageFactRow) error {
	id := func(p *uint64) uint64 {
		if p == nil {
			return 0
		}
		return *p
	}
	if (row.Ref == "") != (row.RepositoryID == nil) || len(row.Segments) == 0 {
		return errors.New("the publication's identity is half set, or it has no interval")
	}
	for n, s := range row.Segments {
		if s.From >= s.Until {
			return fmt.Errorf("interval %d is empty", n)
		}
		if (s.Reason == "") != (s.State == complete) {
			return fmt.Errorf("interval %d is %s for %q", n, s.State, s.Reason)
		}
		if s.State == complete && (id(s.RepositoryID) == 0 || id(s.RepositoryID) != id(row.RepositoryID) || s.Ref != row.Ref || s.Anchor == "" || s.Tip == "" ||
			s.ExtendedAt == nil || s.RegistrationVersion > row.RegistrationVersion) {
			return fmt.Errorf("interval %d is complete without its proof", n)
		}
		if n == 0 {
			continue
		}
		last := row.Segments[n-1]
		if order := cmp.Or(cmp.Compare(id(last.RepositoryID), id(s.RepositoryID)), cmp.Compare(last.Ref, s.Ref)); order > 0 || order == 0 && last.Until != s.From {
			return fmt.Errorf("interval %d does not follow the one before it", n)
		}
	}
	commits, pulls := map[string]bool{}, map[string]bool{}
	for _, f := range facts {
		scope := fmt.Sprintf("%d %s ", f.RepositoryID, f.Ref)
		if commits[scope+f.SHA] || f.PR != nil && pulls[scope+strconv.FormatUint(*f.PR, 10)] {
			return fmt.Errorf("two facts name commit %s or its pull request", f.SHA)
		}
		commits[scope+f.SHA] = true
		if f.PR != nil {
			pulls[scope+strconv.FormatUint(*f.PR, 10)] = true
		}
		if !slices.ContainsFunc(row.Segments, func(s coverageInterval) bool { return id(s.RepositoryID) == f.RepositoryID && s.Ref == f.Ref }) {
			return fmt.Errorf("the fact of %s belongs to no interval", f.SHA)
		}
		if (f.FirstParent == "") != (f.Boundary == boundaryUnproven) || f.SourceRunAt == nil && (f.Evidence != resultIncomplete || len(f.Files) > 0) {
			return fmt.Errorf("the fact of %s has a result without its source", f.SHA)
		}
	}
	return nil
}

type coverageWorld struct {
	t       *testing.T
	project string
	repo    string
	id      int64
	bare    string
	github  *coverageGitHub
	store   *fakeCoverageStore
	job     *gitFactsJob
	tip     string
	names   map[string]string
	nextID  int64
	clock   time.Time

	onWrite func(row sourceRow)
	onRead  func()
}

var everyShape = map[string]bool{refCreated: true, refDeleted: true, refForcePush: true, refPush: true, refPullMerge: true, refQueueMerge: true}

func newCoverageWorld(t *testing.T) *coverageWorld {
	t.Helper()
	return newCoverageWorldOf(t, coverageRepo)
}

func newCoverageWorldOf(t *testing.T, repository string) *coverageWorld {
	t.Helper()
	remotes := t.TempDir()
	w := &coverageWorld{t: t, project: coverageProject, repo: repository, id: coverageID, bare: filepath.Join(remotes, repository+".git"), github: newCoverageGitHub(t, repository), names: map[string]string{}}
	w.store = &fakeCoverageStore{registry: []registration{{Version: 1, Project: coverageProject, Repository: repository, FormerNames: []string{}, Start: stampOf(minute(0))}}}
	w.job = &gitFactsJob{github: newGitHubClient(w.github.server.URL, "", w.github.server.Client().Transport), gitBase: "file://" + remotes, git: "git",
		gitEnv: gitTestEnvironment(t), workDir: t.TempDir(), now: func() time.Time { return w.clock },
		coverage: &mergeCoverage{store: w.store, repositories: []string{repository}, verified: everyShape}}
	w.git("", "init", "-q", "--bare", "--initial-branch=main", w.bare)
	w.commit("root", -60, map[string]string{"README.md": "root\n"})
	w.enter(refCreated, noCommit, w.tip, -60)
	return w
}

func (w *coverageWorld) name(name, sha string) string {
	w.names[sha] = name
	return sha
}

func (w *coverageWorld) enter(kind, before, after string, at int) {
	w.nextID++
	w.github.activity = append(w.github.activity, refEntry{id: w.nextID, kind: kind, before: before, after: after, at: minute(at)})
}

func (w *coverageWorld) git(stdin string, args ...string) string {
	w.t.Helper()
	var stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Env, cmd.Stdin, cmd.Stderr = w.job.gitEnv, strings.NewReader(stdin), &stderr
	out, err := cmd.Output()
	if err != nil {
		w.t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func (w *coverageWorld) build(first, second string, at int, message string, files map[string]string) string {
	w.t.Helper()
	var stream strings.Builder
	fmt.Fprintf(&stream, "commit refs/heads/main\nmark :1\ncommitter Example <example@example.com> %d +0000\ndata %d\n%s\n", minute(at).Unix(), len(message), message)
	if first != "" {
		fmt.Fprintf(&stream, "from %s\n", first)
	}
	if second != "" {
		fmt.Fprintf(&stream, "merge %s\n", second)
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		fmt.Fprintf(&stream, "M 100644 inline %s\ndata %d\n%s\n", name, len(files[name]), files[name])
	}
	stream.WriteString("\nget-mark :1\n")
	return w.git(stream.String(), "-C", w.bare, "fast-import", "--quiet", "--force")
}

func (w *coverageWorld) commit(name string, at int, files map[string]string) string {
	w.t.Helper()
	w.tip = w.name(name, w.build(w.tip, "", at, name, files))
	return w.tip
}

func (w *coverageWorld) mergeCommit(name string, at int, files map[string]string) (sha, head string) {
	w.t.Helper()
	before := w.tip
	head = w.build(before, "", at-1, name+" head", files)
	w.tip = w.name(name, w.build(before, head, at, name, files))
	return w.tip, head
}

func (w *coverageWorld) list(number int, sha string, at int) *coveragePull {
	w.github.pulls = append(w.github.pulls, coveragePull{number: number, base: "main", baseID: w.id, head: "head-" + strconv.Itoa(number), sha: sha,
		created: minute(-1000 + number), updated: minute(at), mergedAt: minute(at)})
	return &w.github.pulls[len(w.github.pulls)-1]
}

func noProofs() proofResult { return proofResult{Evidence: resultNoFile, Files: []coverageFile{}} }

func provenFile(path string, before, after uint32) proofResult {
	name := "Example.theorem"
	return proofResult{Evidence: resultComplete, Files: []coverageFile{{OldPath: path, NewPath: path, Status: "M", Before: &before, After: &after, Complete: 1,
		Declarations: []coverageDeclaration{{Side: "before", Kind: "theorem", Name: &name, Count: before}, {Side: "after", Kind: "theorem", Name: &name, Count: after}}}}}
}

func unreadFile(path, reason string) proofResult {
	return proofResult{Evidence: resultIncomplete, Files: []coverageFile{{OldPath: path, NewPath: path, Status: "M", Declarations: []coverageDeclaration{}, Reason: reason}}}
}

func (w *coverageWorld) source(sha, firstParent string, result proofResult, at int) sourceRow {
	id := uint64(w.id)
	return sourceRow{proofResult: result, Repo: w.repo, SHA: sha, RepositoryID: &id, FirstParent: firstParent, RunAt: stampOf(minute(at))}
}

func (w *coverageWorld) write(row sourceRow) {
	for n := range w.store.sources {
		w.store.sources[n] = append(w.store.sources[n], row)
	}
	if w.onWrite != nil {
		w.onWrite(row)
	}
}

func under(name string, row sourceRow) sourceRow {
	row.Repo = name
	return row
}

func (w *coverageWorld) forget(sha string) {
	for n := range w.store.sources {
		w.store.sources[n] = slices.DeleteFunc(w.store.sources[n], func(row sourceRow) bool { return row.SHA == sha })
	}
}

func (w *coverageWorld) land(number, at int) string {
	w.t.Helper()
	return w.landFiles(number, at, map[string]string{fmt.Sprintf("notes/%d.md", number): "text\n"}, noProofs())
}

func (w *coverageWorld) landFiles(number, at int, files map[string]string, result proofResult) string {
	w.t.Helper()
	before := w.tip
	sha := w.commit("#"+strconv.Itoa(number), at, files)
	w.enter(refPullMerge, before, sha, at)
	w.list(number, sha, at)
	w.write(w.source(sha, before, result, at+1))
	return sha
}

func (w *coverageWorld) run(at int) error {
	w.t.Helper()
	w.clock, w.github.now, w.github.requests = minute(at), minute(at), nil
	return w.job.publishCoverage(w.t.Context())
}

func (w *coverageWorld) mustRun(at int) {
	w.t.Helper()
	if err := w.run(at); err != nil {
		w.t.Fatalf("run at minute %d: %v", at, err)
	}
}

func (w *coverageWorld) registered(version uint32, project, repository string, former ...string) registration {
	return registration{Version: version, Project: project, Repository: repository, FormerNames: append([]string{}, former...), Start: stampOf(minute(0))}
}

func (w *coverageWorld) rename(repository string) {
	w.t.Helper()
	if err := os.Symlink(w.bare, filepath.Join(filepath.Dir(w.bare), filepath.Base(repository)+".git")); err != nil {
		w.t.Fatal(err)
	}
	w.github.asked, w.github.name = repository, repository
}

func (w *coverageWorld) losesTheNewestResult(t *testing.T, tied bool, lose func(sha string)) {
	t.Helper()
	first := w.land(1, 10)
	second := w.landFiles(2, 20, map[string]string{leanFile: leanText}, provenFile(leanFile, 0, 1))
	if tied {
		w.write(w.source(second, first, provenFile(leanFile, 0, 0), 21))
		wantRefusal(t, w.run(60), "proofs_conflict")
		lose(second)
		return
	}
	w.mustRun(60)
	w.write(w.source(second, first, provenFile(leanFile, 0, 1), 70))
	w.mustRun(120)
	w.want("0..105 complete", "#1 ref_update no_lean_or_rocq_file | #2 ref_update complete")
	lose(second)
	w.write(w.source(second, first, provenFile(leanFile, 0, 0), 65))
}

func (w *coverageWorld) newest() publicationRow {
	w.t.Helper()
	if w.onRead != nil {
		w.onRead()
	}
	newest := w.store.newest(coverageStream{w.project, w.github.asked})
	if newest == nil {
		w.t.Fatal("nothing is published")
	}
	return *newest
}

func minutesOf(at millis) string {
	since := at.time().Sub(factsT0)
	text := strconv.Itoa(int(since.Truncate(time.Minute) / time.Minute))
	if rest := since % time.Minute; rest != 0 {
		text += "+" + rest.String()
	}
	return text
}

func (w *coverageWorld) intervals() string {
	w.t.Helper()
	var text []string
	for _, s := range w.newest().Segments {
		label := s.State
		if s.Reason != "" {
			label = s.Reason
		}
		text = append(text, fmt.Sprintf("%s..%s %s", minutesOf(s.From), minutesOf(s.Until), label))
	}
	return strings.Join(text, " | ")
}

func (w *coverageWorld) facts() string {
	w.t.Helper()
	named := map[string]bool{}
	for _, fact := range w.newest().Facts {
		named[fact.FactID] = true
	}
	var text []string
	for _, f := range w.store.stored {
		if named[f.FactID] {
			result := strings.TrimPrefix(f.Evidence, "declarations_")
			if f.SourceRunAt == nil {
				result += "?"
			}
			text = append(text, fmt.Sprintf("%s %s %s", cmp.Or(w.names[f.SHA], f.SHA), f.Boundary, result))
		}
	}
	slices.Sort(text)
	return strings.Join(text, " | ")
}

func (w *coverageWorld) want(intervals, facts string) {
	w.t.Helper()
	if got := w.intervals(); got != intervals {
		w.t.Errorf("intervals:\n got %s\nwant %s", got, intervals)
	}
	if got := w.facts(); got != facts {
		w.t.Errorf("facts:\n got %s\nwant %s", got, facts)
	}
}
