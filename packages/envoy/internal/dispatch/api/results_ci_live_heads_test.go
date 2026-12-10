// results_ci_live_heads_test.go holds R3 of Dispatch's copy of intake's CI evidence: the copy
// keeps exactly the heads the results read can read. One set of issues and pull requests is read
// by ciHeadsOf at each input a results read supports, the scope of a check that names no
// repository and of each repository's, at no named commit and at each commit a reader can name
// (`?at=`), and the union of the heads those reads select is compared with the heads the copy's
// retention protects (delivery.Attributor.CIHeadsTheResultsReadCanRead), which one SQL relation
// gives both. Each head of the world then holds a revision 30 days old with check runs and commit
// statuses, and the retention keeps the rows of each protected head and deletes the rest.
package api

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The commits of the test: each the head of the pull requests its case (liveHeadsCases) names,
// and liveHeadsUnrelated, a commit no pull request heads, which the copy holds all the same.
const (
	liveHeadsOpen           = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
	liveHeadsNewest         = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	liveHeadsScopedOpen     = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
	liveHeadsScopedMerge    = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
	liveHeadsGlobalWidgets  = "b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5"
	liveHeadsGlobalInfra    = "b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6"
	liveHeadsBesideOpen     = "b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7"
	liveHeadsBesideOlder    = "b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8b8"
	liveHeadsBesideNewer    = "b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9b9"
	liveHeadsAloneOlder     = "babababababababababababababababababababa"
	liveHeadsAloneNewer     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	liveHeadsLinked         = "bcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbcbc"
	liveHeadsShared         = "bdbdbdbdbdbdbdbdbdbdbdbdbdbdbdbdbdbdbdbd"
	liveHeadsClosed         = "bebebebebebebebebebebebebebebebebebebebe"
	liveHeadsUnorderedTimed = "bfbfbfbfbfbfbfbfbfbfbfbfbfbfbfbfbfbfbfbf"
	liveHeadsUnorderedBare  = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	liveHeadsUnrelated      = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
)

// The repositories of the test: the one every issue of it resolves to, another its pull requests
// are in, and a third that holds a head of the copy at a commit the other two's pull requests
// head, which no pull request of it heads.
const (
	liveHeadsWidgets = "acme/widgets"
	liveHeadsInfra   = "acme/infra"
	liveHeadsTools   = "acme/tools"
)

// liveHeadsInput is one input of the results read: the repository scope of a check
// (ciRepoScopeOf, "" for a check that names no repository) and the commit a reader names
// (noCommitNamed where it names none).
type liveHeadsInput struct {
	scope, at string
}

// liveHeadsSelected is one head a read of a case selects, and an input whose read selects it.
type liveHeadsSelected struct {
	input liveHeadsInput
	head  delivery.CIHead
}

// liveHeadsWorld is the Dispatch the cases seed their issues and pull requests on.
type liveHeadsWorld struct {
	handler  http.Handler
	database *store.Store
}

// liveHeadsCase is one issue of the world, of a project of its own that resolves to
// liveHeadsWidgets. seed writes its pull requests and links. selected is each head a read of the
// issue selects, with an input whose read selects it, and the reads of the issue select no other
// head. unread is each head the retention protects though no read of the issue selects it now, and
// unordered each scope whose reads answer that they cannot order the issue's merges. outside is
// each head of the copy that no read of any issue selects and the retention does not protect.
type liveHeadsCase struct {
	name, project string
	seed          func(t *testing.T, world liveHeadsWorld, issue string)
	selected      []liveHeadsSelected
	unread        []delivery.CIHead
	unordered     []string
	outside       []delivery.CIHead
}

// heads is every head the case names, each once: the ones the retention keeps, then the others.
func (c liveHeadsCase) heads() []delivery.CIHead {
	var heads []delivery.CIHead
	for _, selected := range c.selected {
		heads = append(heads, selected.head)
	}
	heads = append(append(heads, c.unread...), c.outside...)
	slices.SortFunc(heads, compareLiveHeads)
	return slices.Compact(heads)
}

// compareLiveHeads orders heads by repository, then commit.
func compareLiveHeads(a, b delivery.CIHead) int {
	return cmp.Or(strings.Compare(a.Repo, b.Repo), strings.Compare(a.HeadSHA, b.HeadSHA))
}

// liveHeadsCases are the issues of the world, one for each way the results read selects a head
// and for each head it selects none of. writeHead stores a merged row with a time of merge that
// rises with its number, so of two merged pull requests the one of the higher number merged last.
func liveHeadsCases() []liveHeadsCase {
	head := delivery.CIHeadOf
	none := noCommitNamed
	return []liveHeadsCase{
		{
			name: "an open head", project: "LIVEA",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 10, liveHeadsOpen, "open", issue)
			},
			selected: []liveHeadsSelected{{liveHeadsInput{"", none}, head(liveHeadsWidgets, liveHeadsOpen)}},
		},
		{
			name: "the newest merged head with no open head", project: "LIVEB",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 20, liveHeadsNewest, "merged", issue)
			},
			selected: []liveHeadsSelected{{liveHeadsInput{"", none}, head(liveHeadsWidgets, liveHeadsNewest)}},
		},
		{
			name: "a repository's newest merge while another repository has an open head", project: "LIVEC",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsInfra, 30, liveHeadsScopedOpen, "open", issue)
				writeHead(t, world.database, liveHeadsWidgets, 31, liveHeadsScopedMerge, "merged", issue)
			},
			selected: []liveHeadsSelected{
				{liveHeadsInput{"", none}, head(liveHeadsInfra, liveHeadsScopedOpen)},
				{liveHeadsInput{liveHeadsWidgets, none}, head(liveHeadsWidgets, liveHeadsScopedMerge)},
			},
		},
		{
			name: "a repository's newest merge while another repository has the newest merge", project: "LIVED",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 40, liveHeadsGlobalWidgets, "merged", issue)
				writeHead(t, world.database, liveHeadsInfra, 41, liveHeadsGlobalInfra, "merged", issue)
			},
			selected: []liveHeadsSelected{
				{liveHeadsInput{"", none}, head(liveHeadsInfra, liveHeadsGlobalInfra)},
				{liveHeadsInput{liveHeadsWidgets, none}, head(liveHeadsWidgets, liveHeadsGlobalWidgets)},
			},
		},
		{
			name: "an older merge named beside an open head", project: "LIVEE",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 50, liveHeadsBesideOpen, "open", issue)
				writeHead(t, world.database, liveHeadsWidgets, 51, liveHeadsBesideOlder, "merged", issue)
				writeHead(t, world.database, liveHeadsWidgets, 52, liveHeadsBesideNewer, "merged", issue)
			},
			selected: []liveHeadsSelected{
				{liveHeadsInput{"", none}, head(liveHeadsWidgets, liveHeadsBesideOpen)},
				{liveHeadsInput{"", liveHeadsBesideOlder}, head(liveHeadsWidgets, liveHeadsBesideOlder)},
				{liveHeadsInput{"", liveHeadsBesideNewer}, head(liveHeadsWidgets, liveHeadsBesideNewer)},
			},
		},
		{
			name: "an older merge named with no open head", project: "LIVEF",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 60, liveHeadsAloneOlder, "merged", issue)
				writeHead(t, world.database, liveHeadsWidgets, 61, liveHeadsAloneNewer, "merged", issue)
			},
			selected: []liveHeadsSelected{
				{liveHeadsInput{"", none}, head(liveHeadsWidgets, liveHeadsAloneNewer)},
				{liveHeadsInput{"", liveHeadsAloneOlder}, head(liveHeadsWidgets, liveHeadsAloneOlder)},
			},
		},
		{
			// The issue resolves to acme/widgets and links a merged pull request of acme/infra, which
			// is attributed to no issue: a read naming no commit selects no head in every repository's
			// scope, where only attributed rows answer the newest merge (delivery.NewestPullRequestHead).
			name: "a linked merged head", project: "LIVEG",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				linkPullRequests(t, world.handler, issue, "https://github.com/acme/infra/pull/70")
				writeHead(t, world.database, liveHeadsInfra, 70, liveHeadsLinked, "merged", "")
			},
			selected: []liveHeadsSelected{{liveHeadsInput{"", liveHeadsLinked}, head(liveHeadsInfra, liveHeadsLinked)}},
		},
		{
			// acme/tools holds a head of the copy at the same commit, which no pull request of it
			// heads: a retention that keyed a head by its commit alone would keep it.
			name: "one commit in two repositories", project: "LIVEH",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 80, liveHeadsShared, "open", issue)
				writeHead(t, world.database, liveHeadsInfra, 81, liveHeadsShared, "open", issue)
			},
			selected: []liveHeadsSelected{
				{liveHeadsInput{"", none}, head(liveHeadsWidgets, liveHeadsShared)},
				{liveHeadsInput{"", none}, head(liveHeadsInfra, liveHeadsShared)},
			},
			outside: []delivery.CIHead{head(liveHeadsTools, liveHeadsShared)},
		},
		{
			name: "a closed pull request's head and a commit no pull request heads", project: "LIVEI",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 90, liveHeadsClosed, "closed", issue)
			},
			outside: []delivery.CIHead{head(liveHeadsWidgets, liveHeadsClosed), head(liveHeadsWidgets, liveHeadsUnrelated)},
		},
		{
			// No pull request of the issue is open, and #101 holds no time of its merge though the
			// rule this build judges by has offered it, so no read gives it one: the reads of the
			// issue's scope answer that they cannot order its merges and select no head
			// (fillMergeTimes). The retention keeps both heads all the same: an open pull request
			// that later appears in the scope, or a time of merge a later read learns, makes each
			// of them a head a read selects again, at a read that names its commit, so they are
			// heads the results read can read.
			name: "merges the read cannot order", project: "LIVEJ",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 100, liveHeadsUnorderedTimed, "merged", issue)
				writeHead(t, world.database, liveHeadsWidgets, 101, liveHeadsUnorderedBare, "merged", issue)
				if _, err := world.database.Pool.Exec(t.Context(),
					`update pull_request_heads set merged_at = null where repo = $1 and number = 101`, liveHeadsWidgets); err != nil {
					t.Fatalf("leave acme/widgets#101 with no time of merge: %v", err)
				}
			},
			unread:    []delivery.CIHead{head(liveHeadsWidgets, liveHeadsUnorderedTimed), head(liveHeadsWidgets, liveHeadsUnorderedBare)},
			unordered: []string{"", liveHeadsWidgets},
		},
	}
}

// liveHeadsInputs is every input the test reads each issue at: the scope of a check that names no
// repository and of each repository's, each at no named commit, at each commit of the world, and
// at liveHeadsUnrelated.
func liveHeadsInputs() []liveHeadsInput {
	commits := []string{noCommitNamed,
		liveHeadsOpen, liveHeadsNewest, liveHeadsScopedOpen, liveHeadsScopedMerge, liveHeadsGlobalWidgets,
		liveHeadsGlobalInfra, liveHeadsBesideOpen, liveHeadsBesideOlder, liveHeadsBesideNewer, liveHeadsAloneOlder,
		liveHeadsAloneNewer, liveHeadsLinked, liveHeadsShared, liveHeadsClosed, liveHeadsUnorderedTimed,
		liveHeadsUnorderedBare, liveHeadsUnrelated}
	var inputs []liveHeadsInput
	for _, scope := range []string{"", liveHeadsWidgets, liveHeadsInfra, liveHeadsTools} {
		for _, at := range commits {
			inputs = append(inputs, liveHeadsInput{scope: scope, at: at})
		}
	}
	return inputs
}

// liveHeadsRead is what ciHeadsOf answered for one issue at one input: each head it selected, as
// the copy keys it, and whether it could order the merges it read.
type liveHeadsRead struct {
	heads   []delivery.CIHead
	ordered bool
}

// readLiveHeads is ciHeadsOf's answer for issue at input, in a writer's read of its own.
func readLiveHeads(t *testing.T, served *server, issue string, input liveHeadsInput) liveHeadsRead {
	t.Helper()
	ctx := t.Context()
	heads, ordered, err := served.ciHeadsOf(ctx, issue, input.scope, newComparisonReader(ctx, served, input.at))
	if err != nil {
		t.Fatalf("read the CI heads of %s in scope %q at %q: %v", issue, input.scope, input.at, err)
	}
	read := liveHeadsRead{ordered: ordered}
	for _, head := range heads {
		read.heads = append(read.heads, delivery.CIHeadOf(served.deps.Renames.Canonical(head.Repo), head.HeadSHA))
	}
	return read
}

// writeLiveHeadRevision applies revision 1 of head at revisionAt, with one check run and one
// commit status, so the head holds a row in each table of the copy.
func writeLiveHeadRevision(t *testing.T, database *store.Store, head delivery.CIHead, revisionAt time.Time) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the revision of %s@%s: %v", head.Repo, head.HeadSHA, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	applied, err := delivery.ApplyCIHeadRevision(ctx, tx, delivery.CIHeadRevision{
		Head: head, Revision: 1, Settled: true, Complete: true, RevisionAt: revisionAt,
		Checks: []delivery.CopiedCheck{{AppID: 15368, CheckRunID: 1, AppSlug: "github-actions", Name: "go-checks",
			Status: "completed", Conclusion: "success", CompletedAt: revisionAt, URL: ciRunURL(1)}},
		Statuses: []delivery.CopiedStatus{{Context: "deploy/preview", State: "success", CreatedAt: revisionAt, StatusID: 1}},
	}, func(_, incoming delivery.CopiedCheck) (delivery.CopiedCheck, bool) { return incoming, true },
		func(_, incoming delivery.CopiedStatus) (delivery.CopiedStatus, bool) { return incoming, true })
	if err != nil || !applied.Applied {
		t.Fatalf("apply revision 1 of %s@%s = %+v, %v; want it applied", head.Repo, head.HeadSHA, applied, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the revision of %s@%s: %v", head.Repo, head.HeadSHA, err)
	}
}

// liveHeadRows is how many rows ci_heads, ci_head_checks and ci_head_statuses hold of head.
func liveHeadRows(t *testing.T, database *store.Store, head delivery.CIHead) [3]int {
	t.Helper()
	var rows [3]int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from ci_heads where repo = $1 and head_sha = $2),
			(select count(*) from ci_head_checks where repo = $1 and head_sha = $2),
			(select count(*) from ci_head_statuses where repo = $1 and head_sha = $2)`,
		head.Repo, head.HeadSHA).Scan(&rows[0], &rows[1], &rows[2]); err != nil {
		t.Fatalf("count the rows of %s@%s: %v", head.Repo, head.HeadSHA, err)
	}
	return rows
}

// TestTheRetentionKeepsExactlyTheHeadsTheResultsReadReads: R3. Over the issues of liveHeadsCases,
// the heads ciHeadsOf selects at every input of liveHeadsInputs are, with the heads of merges a
// read cannot order, exactly the heads the copy's retention protects, compared as the copy keys a
// head: by its repository and its commit, so two repositories at one commit are two heads. Each
// case's reads select its heads and no other, each by the input it names. Every head of the world
// holds a revision 30 days old with a check run and a commit status, and the retention keeps the
// rows of each protected head and deletes the rows of every other.
func TestTheRetentionKeepsExactlyTheHeadsTheResultsReadReads(t *testing.T) {
	t.Parallel()
	handler, database, served := resultsGitHubServed(t,
		map[string]bool{liveHeadsWidgets: true, liveHeadsInfra: true, liveHeadsTools: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, nil)
	world := liveHeadsWorld{handler: handler, database: database}
	cases := liveHeadsCases()
	issues := make([]string, len(cases))
	for index, each := range cases {
		issues[index] = issueInRepository(t, handler, each.project, liveHeadsWidgets, each.name).Key
		each.seed(t, world, issues[index])
	}

	inputs := liveHeadsInputs()
	reads := make([]map[liveHeadsInput]liveHeadsRead, len(cases))
	union := map[delivery.CIHead]bool{}
	for index := range cases {
		reads[index] = map[liveHeadsInput]liveHeadsRead{}
		for _, input := range inputs {
			read := readLiveHeads(t, served, issues[index], input)
			reads[index][input] = read
			for _, head := range read.heads {
				union[head] = true
			}
		}
	}
	protectedList, err := served.deps.Attributor.CIHeadsTheResultsReadCanRead(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read the heads the retention protects: %v", err)
	}
	protected := map[delivery.CIHead]bool{}
	for _, head := range protectedList {
		protected[head] = true
	}

	now := time.Now().UTC()
	for _, each := range cases {
		for _, head := range each.heads() {
			writeLiveHeadRevision(t, database, head, now.Add(-30*24*time.Hour))
		}
	}
	deleted, err := served.deps.Attributor.DeleteCIHeadsTheResultsReadCannotRead(t.Context(), database.Pool, now)
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}

	kept, gone := [3]int{1, 1, 1}, [3]int{}
	var outside int64
	want := slices.Collect(maps.Keys(union))
	for index, each := range cases {
		t.Run(each.name, func(t *testing.T) {
			selectedBy := map[delivery.CIHead]bool{}
			for _, selected := range each.selected {
				selectedBy[selected.head] = true
				head, input := selected.head, selected.input
				if read := reads[index][input]; !slices.Contains(read.heads, head) {
					t.Errorf("ciHeadsOf(%s) in scope %q at %q selects %v, want %s@%s among them", issues[index], input.scope, input.at, read.heads, head.Repo, head.HeadSHA)
				}
				if !protected[head] {
					t.Errorf("the retention does not protect %s@%s, which ciHeadsOf(%s) selects in scope %q at %q", head.Repo, head.HeadSHA, issues[index], input.scope, input.at)
				}
				if rows := liveHeadRows(t, database, head); rows != kept {
					t.Errorf("the copy holds %v rows (head, checks, statuses) of %s@%s after the retention, want %v: a read selects it", rows, head.Repo, head.HeadSHA, kept)
				}
			}
			for _, input := range inputs {
				for _, head := range reads[index][input].heads {
					if !selectedBy[head] {
						t.Errorf("ciHeadsOf(%s) in scope %q at %q selects %s@%s, which the case names no read of", issues[index], input.scope, input.at, head.Repo, head.HeadSHA)
					}
				}
			}
			for _, scope := range each.unordered {
				for _, input := range inputs {
					if read := reads[index][input]; input.scope == scope && (read.ordered || len(read.heads) > 0) {
						t.Errorf("ciHeadsOf(%s) in scope %q at %q = %v, ordered %t; want no head and the merges unordered", issues[index], scope, input.at, read.heads, read.ordered)
					}
				}
			}
			for _, head := range each.unread {
				if !protected[head] {
					t.Errorf("the retention does not protect %s@%s: an open pull request or a time of merge a later read learns makes it a head a read selects", head.Repo, head.HeadSHA)
				}
				if rows := liveHeadRows(t, database, head); rows != kept {
					t.Errorf("the copy holds %v rows (head, checks, statuses) of %s@%s after the retention, want %v: a later read can select it", rows, head.Repo, head.HeadSHA, kept)
				}
			}
			for _, head := range each.outside {
				if union[head] || protected[head] {
					t.Errorf("%s@%s is selected by a read (%t) or protected by the retention (%t), want neither: no open or merged pull request heads it", head.Repo, head.HeadSHA, union[head], protected[head])
				}
				if rows := liveHeadRows(t, database, head); rows != gone {
					t.Errorf("the copy holds %v rows (head, checks, statuses) of %s@%s after the retention, want none: no read can read it and its revision is 30 days old", rows, head.Repo, head.HeadSHA)
				}
			}
		})
		want = append(want, each.unread...)
		outside += int64(len(each.outside))
	}

	slices.SortFunc(want, compareLiveHeads)
	slices.SortFunc(protectedList, compareLiveHeads)
	if !slices.Equal(protectedList, want) {
		t.Errorf("the retention protects %v, want exactly %v: the heads ciHeadsOf selects at every input, and the heads of merges it cannot order", protectedList, want)
	}
	if deleted != outside {
		t.Errorf("the retention deleted %d heads, want %d: each head no read can read", deleted, outside)
	}
}
