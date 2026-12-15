// results_ci_live_heads_test.go holds Dispatch's copy of intake's CI evidence to a rule: the copy
// keeps exactly the heads the results read can read. One set of issues and pull requests is read
// at each input a results read supports: by issueCIHeads in the scope of a check that names no
// repository and of each repository's, at no named commit and at each commit a reader can name
// (`?at=`), and, at no named commit, as a check that names a branch in `branches` is read in each
// of those scopes (comparedWith, headBases). Each head of the world holds a revision 30 days old
// with check runs and commit statuses. The protected set is the rows surviving the real retention
// statement: the heads the reads select, and the merges they cannot yet order. Read-only requests
// carry their own answers without changing the stored rows that decide retention.
package api

import (
	"cmp"
	"context"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	liveHeadsMixedCase      = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
	liveHeadsDeleted        = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
	liveHeadsSurvivingLink  = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
	liveHeadsReadOnlyStored = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
	liveHeadsTransient      = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
	liveHeadsPartMerge      = "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"
	liveHeadsWholeBare      = "c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9"
)

// The repositories of the test: the one every issue of it resolves to, another its pull requests
// are in, and a third that holds a head of the copy at a commit the other two's pull requests
// head, which no pull request of it heads.
const (
	liveHeadsWidgets          = "acme/widgets"
	liveHeadsMixedCaseWidgets = "Acme/Widgets"
	liveHeadsInfra            = "acme/infra"
	liveHeadsTools            = "acme/tools"
)

// liveHeadsPartBranch is the branch of a part's pull request, which a branch-scoped check names;
// writeHead stores every other pull request of the test on legion/work.
const liveHeadsPartBranch = "legion/live-part"

// liveHeadsInput is one input of the results read: the repository scope of a check
// (ciRepoScopeOf, "" for a check that names no repository), the commit a reader names
// (noCommitNamed where it names none), and the branch the check names in `branches`, "" for a
// check that names none. A check that names a branch is read only where no commit is named: a
// named commit answers every check of the issue at that commit (comparedWith).
type liveHeadsInput struct {
	scope, at, branches string
}

// String names the input in a failure: its scope, its commit and, where it names one, its branch.
func (input liveHeadsInput) String() string {
	described := "in scope " + strconv.Quote(input.scope) + " at " + strconv.Quote(input.at)
	if input.branches != "" {
		described += " on the branch " + strconv.Quote(input.branches)
	}
	return described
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
// each head of the copy that no read of the stored rows selects and retention does not protect.
// answers are the heads a read-only request learned from GitHub and carries for that request
// alone. transient is each head selected only with those answers, never from the stored rows.
type liveHeadsCase struct {
	name, project string
	seed          func(t *testing.T, world liveHeadsWorld, issue string)
	selected      []liveHeadsSelected
	unread        []delivery.CIHead
	unordered     []string
	outside       []delivery.CIHead
	answers       func(issue string) delivery.CommitPulls
	transient     []liveHeadsSelected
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
			selected: []liveHeadsSelected{{liveHeadsInput{"", none, ""}, head(liveHeadsWidgets, liveHeadsOpen)}},
		},
		{
			name: "the newest merged head with no open head", project: "LIVEB",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 20, liveHeadsNewest, "merged", issue)
			},
			selected: []liveHeadsSelected{{liveHeadsInput{"", none, ""}, head(liveHeadsWidgets, liveHeadsNewest)}},
		},
		{
			name: "a repository's newest merge while another repository has an open head", project: "LIVEC",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsInfra, 30, liveHeadsScopedOpen, "open", issue)
				writeHead(t, world.database, liveHeadsWidgets, 31, liveHeadsScopedMerge, "merged", issue)
			},
			selected: []liveHeadsSelected{
				{liveHeadsInput{"", none, ""}, head(liveHeadsInfra, liveHeadsScopedOpen)},
				{liveHeadsInput{liveHeadsWidgets, none, ""}, head(liveHeadsWidgets, liveHeadsScopedMerge)},
			},
		},
		{
			name: "a repository's newest merge while another repository has the newest merge", project: "LIVED",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 40, liveHeadsGlobalWidgets, "merged", issue)
				writeHead(t, world.database, liveHeadsInfra, 41, liveHeadsGlobalInfra, "merged", issue)
			},
			selected: []liveHeadsSelected{
				{liveHeadsInput{"", none, ""}, head(liveHeadsInfra, liveHeadsGlobalInfra)},
				{liveHeadsInput{liveHeadsWidgets, none, ""}, head(liveHeadsWidgets, liveHeadsGlobalWidgets)},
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
				{liveHeadsInput{"", none, ""}, head(liveHeadsWidgets, liveHeadsBesideOpen)},
				{liveHeadsInput{"", liveHeadsBesideOlder, ""}, head(liveHeadsWidgets, liveHeadsBesideOlder)},
				{liveHeadsInput{"", liveHeadsBesideNewer, ""}, head(liveHeadsWidgets, liveHeadsBesideNewer)},
			},
		},
		{
			name: "an older merge named with no open head", project: "LIVEF",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 60, liveHeadsAloneOlder, "merged", issue)
				writeHead(t, world.database, liveHeadsWidgets, 61, liveHeadsAloneNewer, "merged", issue)
			},
			selected: []liveHeadsSelected{
				{liveHeadsInput{"", none, ""}, head(liveHeadsWidgets, liveHeadsAloneNewer)},
				{liveHeadsInput{"", liveHeadsAloneOlder, ""}, head(liveHeadsWidgets, liveHeadsAloneOlder)},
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
			selected: []liveHeadsSelected{{liveHeadsInput{"", liveHeadsLinked, ""}, head(liveHeadsInfra, liveHeadsLinked)}},
		},
		{
			// acme/widgets#80 and acme/infra#80 head one commit and were observed at one moment:
			// pull requests that share their number, head and times but not their repository are
			// two heads. acme/tools holds a head of the copy at that commit, which no pull request
			// of it heads: a retention that keyed a head by its commit alone would keep it.
			name: "one commit in two repositories", project: "LIVEH",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 80, liveHeadsShared, "open", issue)
				writeHead(t, world.database, liveHeadsInfra, 80, liveHeadsShared, "open", issue)
				if _, err := world.database.Pool.Exec(t.Context(), `update pull_request_heads
					set checked_at = '2026-11-01T12:00:00Z', event_at = '2026-11-01T12:00:00Z' where issue_key = $1`, issue); err != nil {
					t.Fatalf("observe both repositories' heads at one moment: %v", err)
				}
			},
			selected: []liveHeadsSelected{
				{liveHeadsInput{"", none, ""}, head(liveHeadsWidgets, liveHeadsShared)},
				{liveHeadsInput{"", none, ""}, head(liveHeadsInfra, liveHeadsShared)},
				{liveHeadsInput{liveHeadsWidgets, none, ""}, head(liveHeadsWidgets, liveHeadsShared)},
				{liveHeadsInput{liveHeadsInfra, none, ""}, head(liveHeadsInfra, liveHeadsShared)},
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
			// No pull request of the issue is open, and acme/widgets#101 holds no time of its merge
			// though the rule this build judges by has offered it, so no read gives it one: the reads
			// of the issue's scope answer that they cannot order its merges and select no head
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
		{
			// The pull request's row keeps GitHub's mixed-case spelling, Acme/Widgets, and is the only
			// row at its commit, so only a comparison without case matches it to the copy's lower-case
			// key: the read in the scope of acme/widgets selects it that way, and the retention must keep it.
			name: "a stored head under a mixed-case repository", project: "LIVEK",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsMixedCaseWidgets, 110, liveHeadsMixedCase, "open", issue)
				var repos []string
				if err := world.database.Pool.QueryRow(t.Context(),
					`select array_agg(repo order by repo) from pull_request_heads where head_sha = $1`, liveHeadsMixedCase).Scan(&repos); err != nil {
					t.Fatalf("read the repositories of the pull requests at %s: %v", liveHeadsMixedCase, err)
				}
				if !slices.Equal(repos, []string{liveHeadsMixedCaseWidgets}) {
					t.Fatalf("the pull requests at %s are of %v, want %s alone, with no lower-case twin", liveHeadsMixedCase, repos, liveHeadsMixedCaseWidgets)
				}
			},
			selected: []liveHeadsSelected{{liveHeadsInput{liveHeadsWidgets, none, ""}, head(liveHeadsWidgets, liveHeadsMixedCase)}},
		},
		{
			name: "a deleted issue's orphan and independently linked head", project: "LIVEL",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				const deleted = "LIVEL-2"
				if _, err := world.database.Pool.Exec(t.Context(), `
					insert into issues (key, project_key, number, title, created_by, rank)
					values ($1, 'LIVEL', 2, 'An issue to delete', '{"kind":"user","id":"alice"}', 'V')`, deleted); err != nil {
					t.Fatalf("create the issue to delete: %v", err)
				}
				writeHead(t, world.database, liveHeadsWidgets, 120, liveHeadsDeleted, "open", deleted)
				writeHead(t, world.database, liveHeadsInfra, 121, liveHeadsSurvivingLink, "open", deleted)
				if _, err := world.database.Pool.Exec(t.Context(), `
					insert into issue_external_links (issue_key, url, kind)
					values ($1, 'https://github.com/acme/widgets/pull/120', 'pr')`, deleted); err != nil {
					t.Fatalf("link the orphaned pull request from the issue to delete: %v", err)
				}
				linkPullRequests(t, world.handler, issue, "https://github.com/acme/infra/pull/121")
				// Keep the production foreign keys: deleting the issue nulls both attributions
				// and cascades its own link, but leaves the other issue's independent link.
				for _, statement := range []string{
					`delete from messages where issue_key = $1`,
					`delete from asks where issue_key = $1`,
					`delete from comments where issue_key = $1`,
					`delete from issues where key = $1`,
				} {
					if _, err := world.database.Pool.Exec(t.Context(), statement, deleted); err != nil {
						t.Fatalf("delete the issue and its items: %v", err)
					}
				}
				var issues, links, unattributed, independent int
				if err := world.database.Pool.QueryRow(t.Context(), `
					select (select count(*) from issues where key = $1),
						(select count(*) from issue_external_links where issue_key = $1),
						(select count(*) from pull_request_heads where issue_key is null
							and ((repo = $2 and number = 120) or (repo = $3 and number = 121))),
						(select count(*) from issue_external_links where issue_key = $4
							and url = 'https://github.com/acme/infra/pull/121')`,
					deleted, liveHeadsWidgets, liveHeadsInfra, issue).Scan(&issues, &links, &unattributed, &independent); err != nil {
					t.Fatalf("read the deletion's foreign-key effects: %v", err)
				}
				if issues != 0 || links != 0 || unattributed != 2 || independent != 1 {
					t.Fatalf("after deletion: issues=%d links=%d unattributed heads=%d independent links=%d; want 0, 0, 2, 1",
						issues, links, unattributed, independent)
				}
			},
			selected: []liveHeadsSelected{{liveHeadsInput{"", none, ""}, head(liveHeadsInfra, liveHeadsSurvivingLink)}},
			outside:  []delivery.CIHead{head(liveHeadsWidgets, liveHeadsDeleted)},
		},
		{
			name: "read-only answers beside an independently stored head", project: "LIVEM",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 130, liveHeadsReadOnlyStored, "open", issue)
			},
			answers: func(issue string) delivery.CommitPulls {
				return delivery.CommitPulls{AtHead: true, Heads: []delivery.PullRequestHead{{
					Repo: liveHeadsWidgets, Number: 131, HeadSHA: liveHeadsTransient, BaseRef: "main",
					State: "open", IssueKey: &issue, AttributionComplete: true,
				}}}
			},
			selected:  []liveHeadsSelected{{liveHeadsInput{"", none, ""}, head(liveHeadsWidgets, liveHeadsReadOnlyStored)}},
			transient: []liveHeadsSelected{{liveHeadsInput{"", none, ""}, head(liveHeadsWidgets, liveHeadsTransient)}},
			outside:   []delivery.CIHead{head(liveHeadsWidgets, liveHeadsTransient)},
		},
		{
			// No pull request of the issue is open. acme/widgets#140, on the part's branch, merged
			// with a time of merge; acme/widgets#141, on the issue's own branch, merged later and
			// holds none, which no read gives it, so every read of the issue's whole scope answers
			// that it cannot order the merges and selects no head, as in "merges the read cannot
			// order". A check that names the part's branch reads acme/widgets#140 alone, whose merge
			// needs no order, and selects its final head now (headBases): the retention keeps the
			// head a branch-scoped check reads.
			name: "a part's merge that a check naming its branch reads", project: "LIVEN",
			seed: func(t *testing.T, world liveHeadsWorld, issue string) {
				writeHead(t, world.database, liveHeadsWidgets, 140, liveHeadsPartMerge, "merged", issue)
				writeHead(t, world.database, liveHeadsWidgets, 141, liveHeadsWholeBare, "merged", issue)
				if _, err := world.database.Pool.Exec(t.Context(),
					`update pull_request_heads set head_ref = $2 where repo = $1 and number = 140`, liveHeadsWidgets, liveHeadsPartBranch); err != nil {
					t.Fatalf("put acme/widgets#140 on the part's branch: %v", err)
				}
				if _, err := world.database.Pool.Exec(t.Context(),
					`update pull_request_heads set merged_at = null where repo = $1 and number = 141`, liveHeadsWidgets); err != nil {
					t.Fatalf("leave acme/widgets#141 with no time of merge: %v", err)
				}
			},
			selected: []liveHeadsSelected{
				{liveHeadsInput{"", none, liveHeadsPartBranch}, head(liveHeadsWidgets, liveHeadsPartMerge)},
				{liveHeadsInput{liveHeadsWidgets, none, liveHeadsPartBranch}, head(liveHeadsWidgets, liveHeadsPartMerge)},
			},
			unread:    []delivery.CIHead{head(liveHeadsWidgets, liveHeadsWholeBare)},
			unordered: []string{"", liveHeadsWidgets},
		},
	}
}

// liveHeadsInputs is every input the test reads each issue at: the scope of a check that names no
// repository and of each repository's, each at no named commit, at each commit of the world, and
// at liveHeadsUnrelated, and, at no named commit, as a check that names liveHeadsPartBranch.
func liveHeadsInputs() []liveHeadsInput {
	commits := []string{noCommitNamed,
		liveHeadsOpen, liveHeadsNewest, liveHeadsScopedOpen, liveHeadsScopedMerge, liveHeadsGlobalWidgets,
		liveHeadsGlobalInfra, liveHeadsBesideOpen, liveHeadsBesideOlder, liveHeadsBesideNewer, liveHeadsAloneOlder,
		liveHeadsAloneNewer, liveHeadsLinked, liveHeadsShared, liveHeadsClosed, liveHeadsUnorderedTimed,
		liveHeadsUnorderedBare, liveHeadsUnrelated, liveHeadsMixedCase, liveHeadsDeleted,
		liveHeadsSurvivingLink, liveHeadsReadOnlyStored, liveHeadsTransient, liveHeadsPartMerge, liveHeadsWholeBare}
	var inputs []liveHeadsInput
	for _, scope := range []string{"", liveHeadsWidgets, liveHeadsInfra, liveHeadsTools} {
		for _, at := range commits {
			inputs = append(inputs, liveHeadsInput{scope: scope, at: at})
		}
		inputs = append(inputs, liveHeadsInput{scope: scope, at: noCommitNamed, branches: liveHeadsPartBranch})
	}
	return inputs
}

// liveHeadsRead is the heads one issue's check CI proves is read at for one input: each head the
// read selected, as the copy keys it, and whether it could order the merges it read.
type liveHeadsRead struct {
	heads   []delivery.CIHead
	ordered bool
}

// readLiveHeads is what the results read selects for issue at input, using the request's own
// reader, each selection keyed as the copy keys it (delivery.CIHeadOf): issueCIHeads' answer for a
// check that names no branch, and readBranchCIHeads' for one that names input.branches.
func readLiveHeads(t *testing.T, ctx context.Context, reader *comparisonReader, issue string, input liveHeadsInput) liveHeadsRead {
	t.Helper()
	var heads []delivery.NewestHead
	var ordered bool
	if input.branches == "" {
		var err error
		if heads, ordered, err = reader.server.issueCIHeads(ctx, issue, input.scope, reader); err != nil {
			t.Fatalf("read the CI heads of %s %v: %v", issue, input, err)
		}
	} else {
		heads, ordered = readBranchCIHeads(t, ctx, reader, issue, input)
	}
	read := liveHeadsRead{ordered: ordered}
	for _, head := range heads {
		read.heads = append(read.heads, delivery.CIHeadOf(head.Repo, head.HeadSHA))
	}
	return read
}

// readBranchCIHeads is what deriveCIResults reads a before_merge check at, with no commit named,
// where the check names input.branches in `branches` and input.scope in `ci_repo`: the subjects of
// its comparison (comparedWith, headBases), as ciHeadsOf keys them, read again while a merge-time
// fill moves the reader's generation, and whether its merges could be ordered.
func readBranchCIHeads(t *testing.T, ctx context.Context, reader *comparisonReader, issue string, input liveHeadsInput) ([]delivery.NewestHead, bool) {
	t.Helper()
	checks := []displaymodel.CheckBlock{{
		IssueKey: issue, When: docs.CheckWhenBeforeMerge, Branches: []string{input.branches}, CIRepo: input.scope,
	}}
	reader.learnPartBranches(checks)
	for {
		generation := reader.fills.generation
		compared := reader.comparedWith(ctx, checks[0])
		if compared.headReadErr != nil {
			t.Fatalf("read the CI heads of %s %v: %v", issue, input, compared.headReadErr)
		}
		if generation == reader.fills.generation {
			return ciHeadsOf(compared.subjects), !compared.unordered
		}
	}
}

// writeLiveHeadRevision applies revision 1 of head at revisionAt (applyCIRevision), with one check
// run and one commit status, so the head holds a row in each table of the copy.
func writeLiveHeadRevision(t *testing.T, database *store.Store, head delivery.CIHead, revisionAt time.Time) {
	t.Helper()
	applied := applyCIRevision(t, database.Pool, delivery.CIHeadRevision{
		Head: head, Revision: 1, Settled: true, Complete: true, RevisionAt: revisionAt,
		Checks: []delivery.CopiedCheck{{CheckRun: cievidence.CheckRun{AppID: ciParityAppID, ID: 1, AppSlug: "github-actions", Name: "go-checks",
			Status: ciRunCompleted, Conclusion: "success", CompletedAt: revisionAt, URL: ciRunURL(1)}}},
		Statuses: []delivery.CopiedStatus{{Status: cievidence.Status{Context: "deploy/preview", State: "success", CreatedAt: revisionAt, ID: 1}}},
	})
	if !applied.Applied {
		t.Fatalf("apply revision 1 of %s@%s = %+v; want it applied", head.Repo, head.HeadSHA, applied)
	}
}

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

// TestTheRetentionKeepsExactlyTheHeadsTheResultsReadReads: Over the issues of liveHeadsCases,
// the heads the results read selects at every input of liveHeadsInputs, by issueCIHeads and as a
// check naming a branch, are, with the heads of merges a read cannot order, exactly the heads the
// copy's retention protects, compared as the copy keys a head: by its repository and its commit,
// so two repositories at one commit are two heads. Each case's reads select its heads and no
// other, each by the input it names, before any head of the world holds a revision. Every head
// then gets a revision 30 days old with a check run and a commit status, and the retention keeps
// the rows of each protected head and deletes the rows of every other.
func TestTheRetentionKeepsExactlyTheHeadsTheResultsReadReads(t *testing.T) {
	t.Parallel()
	options := resultsGitHubOptions(t,
		map[string]bool{liveHeadsWidgets: true, liveHeadsMixedCaseWidgets: true, liveHeadsInfra: true, liveHeadsTools: true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, nil)
	handler, database, _, served := newRegisteredTestServer(t, options)
	world := liveHeadsWorld{handler: handler, database: database}
	cases := liveHeadsCases()
	issues := make([]string, len(cases))
	now := time.Now().UTC()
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
			read := readLiveHeads(t, t.Context(), newComparisonReader(t.Context(), served, input.at), issues[index], input)
			reads[index][input] = read
			for _, head := range read.heads {
				union[head] = true
			}
		}
	}
	for _, each := range cases {
		for _, head := range each.heads() {
			writeLiveHeadRevision(t, database, head, now.Add(-30*24*time.Hour))
		}
	}

	// Read each case with a read-only credential, carrying any GitHub answers only in the
	// request's existing HeadAnswers. No read adds physical protection for a transient head.
	readOnlyContext := context.WithValue(t.Context(), resolvedCallerKey{}, resolvedCaller{
		actor: model.Actor{Credential: &model.Credential{ReadOnly: true}},
	})
	readOnly := make([]map[liveHeadsInput]liveHeadsRead, len(cases))
	for index, each := range cases {
		readOnly[index] = map[liveHeadsInput]liveHeadsRead{}
		for _, input := range inputs {
			reader := newComparisonReader(readOnlyContext, served, input.at)
			if each.answers != nil {
				reader.answers.Add(each.answers(issues[index]))
			}
			readOnly[index][input] = readLiveHeads(t, readOnlyContext, reader, issues[index], input)
			if each.answers == nil {
				before, after := reads[index][input], readOnly[index][input]
				if before.ordered != after.ordered || !slices.Equal(before.heads, after.heads) {
					t.Errorf("the read-only read of %s %v = %+v, want the stored selection %+v",
						issues[index], input, after, before)
				}
			}
			after := readLiveHeads(t, t.Context(), newComparisonReader(t.Context(), served, input.at), issues[index], input)
			before := reads[index][input]
			if before.ordered != after.ordered || !slices.Equal(before.heads, after.heads) {
				t.Errorf("after the read-only read, the stored read of %s %v = %+v, want unchanged %+v",
					issues[index], input, after, before)
			}
		}
		for _, head := range each.heads() {
			if rows := liveHeadRows(t, database, head); rows != [3]int{1, 1, 1} {
				t.Errorf("the copy holds %v rows of %s@%s before retention, want its aged head, check and status unchanged",
					rows, head.Repo, head.HeadSHA)
			}
		}
	}
	deleted, err := served.deps.Attributor.DeleteCIHeadsTheResultsReadCannotRead(t.Context(), database.Pool, now)
	if err != nil {
		t.Fatalf("run the retention: %v", err)
	}
	rows, err := database.Pool.Query(t.Context(), `select repo, head_sha from ci_heads order by repo, head_sha`)
	if err != nil {
		t.Fatalf("read the heads surviving retention: %v", err)
	}
	protectedList, err := pgx.CollectRows(rows, pgx.RowToStructByPos[delivery.CIHead])
	if err != nil {
		t.Fatalf("collect the heads surviving retention: %v", err)
	}
	protected := map[delivery.CIHead]bool{}
	for _, head := range protectedList {
		protected[head] = true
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
					t.Errorf("the read of %s %v selects %v before its copy rows were aged, want %s@%s among them", issues[index], input, read.heads, head.Repo, head.HeadSHA)
				}
				if !protected[head] {
					t.Errorf("the retention does not protect %s@%s, which the read of %s %v selects", head.Repo, head.HeadSHA, issues[index], input)
				}
				if rows := liveHeadRows(t, database, head); rows != kept {
					t.Errorf("the copy holds %v rows (head, checks, statuses) of %s@%s after the retention, want %v: a read selects it", rows, head.Repo, head.HeadSHA, kept)
				}
			}
			for _, selected := range append(slices.Clone(each.selected), each.transient...) {
				head, input := selected.head, selected.input
				if read := readOnly[index][input]; !slices.Contains(read.heads, head) {
					t.Errorf("the read-only read of %s %v selects %v, want %s@%s among them",
						issues[index], input, read.heads, head.Repo, head.HeadSHA)
				}
			}
			readOnlySelected := maps.Clone(selectedBy)
			for _, selected := range each.transient {
				readOnlySelected[selected.head] = true
			}
			for _, input := range inputs {
				for _, head := range readOnly[index][input].heads {
					if !readOnlySelected[head] {
						t.Errorf("the read-only read of %s %v selects unexpected %s@%s",
							issues[index], input, head.Repo, head.HeadSHA)
					}
				}
			}
			for _, input := range inputs {
				for _, head := range reads[index][input].heads {
					if !selectedBy[head] {
						t.Errorf("the read of %s %v selects %s@%s, which the case names no read of", issues[index], input, head.Repo, head.HeadSHA)
					}
				}
			}
			// A scope whose merges cannot be ordered is the issue's whole scope there: a check that
			// names a branch orders the merges on its branch alone.
			for _, scope := range each.unordered {
				for _, input := range inputs {
					if read := reads[index][input]; input.scope == scope && input.branches == "" && (read.ordered || len(read.heads) > 0) {
						t.Errorf("the read of %s %v = %v, ordered %t; want no head and the merges unordered", issues[index], input, read.heads, read.ordered)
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
		t.Errorf("the retention protects %v, want exactly %v: the heads the results read selects at every input, and the heads of merges it cannot order", protectedList, want)
	}
	if deleted != outside {
		t.Errorf("the retention deleted %d heads, want %d: each head no read can read", deleted, outside)
	}
}
