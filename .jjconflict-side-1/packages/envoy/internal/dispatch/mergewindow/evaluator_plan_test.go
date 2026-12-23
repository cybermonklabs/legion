package mergewindow

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
)

// ownRank is the known rank of issue key, of the project its key names, at board rank board and
// made at made, which inherits no rank.
func ownRank(key, board string, made time.Time) DeliveryRank {
	project, _, _ := strings.Cut(key, "-")
	own := deliveryrank.Base{Issue: key, Project: project, Board: board, CreatedAt: made}
	return DeliveryRank{Known: true, HasIssue: true, IssueKey: key, Project: project, Ranked: deliveryrank.Ranked{Own: own, Effective: own}}
}

// plannedRank is the known rank of the issue of project at place on the board, which inherits no
// rank, as rank_test.go's issueAt is: its key names the place (ACME-20), its board rank is the
// place zero-padded, so the byte order of board ranks is the order of places, and it was made at
// the zero time. Two at one place of one project are of one issue.
func plannedRank(project string, place int) DeliveryRank {
	return ownRank(fmt.Sprintf("%s-%d", project, place), fmt.Sprintf("%04d", place), time.Time{})
}

// The post plan alone (planPosts), in the one order creates are made in (installationOrder, here of
// one repository), with no GitHub and no database: planPosts compares each head's verdict with the
// one posted there and answers the creates and the patches, and installationOrder orders the
// creates. The creates that free a pull request (a success) come first: a merge group's commit,
// then the higher delivery rank in the one board order across projects, a rank not read last; the
// head breaks a tie. The holds (a failure) come after them in that order, but for a hold that
// revokes a pass, at a head whose posted run passes, which goes before the first of them. A head
// whose verdict is posted already gets nothing, a head whose publication was not observed gets
// no new success, and a queue stay patches its published run's summary or, with none published,
// withholds one. The patches keep the order of the verdicts: patch orders them across repositories.
// The heads are named so their own order is not the plan's.
// Negative controls: ordering the successes by head, as they arrive from Evaluate, puts a-40
// before c-10; posting failures first puts d-held before b-group; posting the revoking hold with
// the others puts n-revoked after a-40. Each fails the test.
func TestEvaluatorPlansThePostOrder(t *testing.T) {
	t.Parallel()
	verdict := func(head, conclusion string, rank DeliveryRank) HeadVerdict {
		return HeadVerdict{Head: head, Conclusion: conclusion, Title: conclusion + " of " + head, Summary: "the lines of " + head, Rank: rank}
	}
	posted := func(v HeadVerdict, summary string) verdictRow {
		return verdictRow{id: 7, conclusion: v.Conclusion, title: v.Title, summary: summarySHA(summary), confirmed: true}
	}
	group := mergeGroupVerdict("b-group")
	verdicts := []HeadVerdict{
		verdict("a-40", "success", plannedRank("ACME", 40)),
		group,
		verdict("c-10", "success", plannedRank("ACME", 10)),
		verdict("d-held", "failure", plannedRank("ACME", 30)),
		verdict("e-unread", "failure", DeliveryRank{Unread: "the Dispatch issue of #5"}),
		verdict("f-20-patch", "success", plannedRank("ACME", 20)),
		verdict("g-20", "success", plannedRank("OTHER", 20)),
		verdict("h-30", "success", plannedRank("ACME", 30)),
		verdict("i-unobserved", "success", plannedRank("ACME", 10)),
		verdict("j-stay", "success", plannedRank("ACME", 10)),
		verdict("k-stay-unposted", "success", plannedRank("ACME", 10)),
		verdict("l-posted", "success", plannedRank("ACME", 10)),
		verdict("m-failure-patch", "failure", plannedRank("ACME", 40)),
		verdict("n-revoked", "failure", plannedRank("ACME", 50)),
	}
	at := func(head string) HeadVerdict {
		k := slices.IndexFunc(verdicts, func(v HeadVerdict) bool { return v.Head == head })
		if k < 0 {
			t.Fatalf("no verdict at %s", head)
		}
		return verdicts[k]
	}
	rows := map[string]verdictRow{
		"f-20-patch":      posted(at("f-20-patch"), "an older summary"),
		"j-stay":          posted(at("j-stay"), "an older summary"),
		"l-posted":        posted(at("l-posted"), at("l-posted").Summary),
		"m-failure-patch": posted(at("m-failure-patch"), "an older summary"),
		"n-revoked":       {id: 8, conclusion: "success", title: "success of n-revoked", summary: summarySHA("the lines of n-revoked"), confirmed: true},
	}
	unread := map[string]bool{"i-unobserved": true}
	stays := map[string][]int{"j-stay": {10}, "k-stay-unposted": {11}}

	creates, patches, kept, withheld := planPosts(verdicts, rows, unread, stays)
	var got []string
	for _, p := range installationOrder([]*publication{{member: &member{repo: "o/r"}, creates: creates}}) {
		got = append(got, "create "+p.create.verdict.Conclusion+" "+p.create.verdict.Head)
	}
	want := []string{
		"create failure n-revoked",
		"create success b-group",
		"create success c-10",
		"create success g-20",
		"create success h-30",
		"create success a-40",
		"create failure d-held",
		"create failure e-unread",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the creates are\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	var gotPatches []string
	for _, p := range patches {
		gotPatches = append(gotPatches, p.verdict.Conclusion+" "+p.verdict.Head)
	}
	if wantPatches := []string{"success f-20-patch", "success j-stay", "failure m-failure-patch"}; !slices.Equal(gotPatches, wantPatches) {
		t.Fatalf("the patches are %q, want %q", gotPatches, wantPatches)
	}
	if kept != 1 || withheld != 1 {
		t.Fatalf("the plan kept %d heads' runs and withheld %d, want one of each", kept, withheld)
	}
	stay := patches[slices.IndexFunc(patches, func(p change) bool { return p.verdict.Head == "j-stay" })]
	if stay.verdict.Title != rows["j-stay"].title || stay.summary != summarySHA(stay.verdict.Summary) || stay.verdict.Summary != queueStaySummary(at("j-stay"), []int{10}) {
		t.Fatalf("the queue stay's patch = %+v, want the published title and a summary that says why the run stays", stay)
	}
}

// The repositories of one installation share its bounds, so publish makes their creates in one
// order (installationOrder), with no GitHub and no database: comparePosts' order across both, the
// repository's name breaking a tie before the head. o/r is the pass's first repository, o/q its
// second and o/s its third. Every freeing create (a success) of any comes before a hold (a
// failure), a merge group's commit before a pull request's head, a group at a smaller positive
// queue position before one at a larger (o/r's z-front-group at 1 before either g-group at 2,
// though its head sorts last), and among pull requests' heads the higher delivery rank first
// whichever repository it is of; two posts of one issue in the two repositories go by the
// repository, though o/q's head sorts after o/r's, and so do the two repositories' merge groups at
// one head and position. A hold that revokes a pass goes just before the first freeing create of
// its own repository: o/q's q-revoked after o/r's z-front-group and before o/q's g-group. o/s has
// no freeing create, so its revoking hold goes with the other holds. A patch is no create of this
// order. Its rows hold the group order alone, with the queue and the publications read forward and
// reversed: a smaller position whatever the repository and head, a group's smallest positive
// position, placed groups before unplaced ones, and equal or no positions by repository then head.
// Negative controls: making each repository's plan in turn puts o/r's a-40 before o/q's e-20;
// putting every revoking hold before every freeing create puts q-revoked before z-front-group;
// putting them after every freeing create puts q-revoked after a-40. Each fails the test.
func TestEvaluatorPlansThePostOrderOfAnInstallation(t *testing.T) {
	t.Parallel()
	verdict := func(head, conclusion string, rank DeliveryRank) HeadVerdict {
		return HeadVerdict{Head: head, Conclusion: conclusion, Title: conclusion + " of " + head, Summary: "the lines of " + head, Rank: rank}
	}
	planOf := func(repo string, rows map[string]verdictRow, verdicts ...HeadVerdict) *publication {
		creates, _, _, _ := planPosts(verdicts, rows, nil, nil)
		return &publication{member: &member{repo: repo}, creates: creates}
	}
	patched := verdict("b-10-patch", "success", plannedRank("ACME", 10))
	first := planOf("o/r", map[string]verdictRow{
		patched.Head: {id: 7, conclusion: patched.Conclusion, title: patched.Title, summary: summarySHA("an older summary"), confirmed: true},
	},
		verdict("a-40", "success", plannedRank("ACME", 40)),
		patched,
		verdict("c-30", "success", plannedRank("ACME", 30)),
		mergeGroupVerdict("g-group"),
		mergeGroupVerdict("z-front-group"),
	)
	second := planOf("o/q", map[string]verdictRow{
		"q-revoked": {id: 8, conclusion: "success", title: "success of q-revoked", summary: summarySHA("the lines of q-revoked"), confirmed: true},
	},
		verdict("d-30", "success", plannedRank("ACME", 30)),
		verdict("e-20", "success", plannedRank("ACME", 20)),
		mergeGroupVerdict("g-group"),
		verdict("h-held", "failure", plannedRank("ACME", 40)),
		verdict("i-unread", "failure", DeliveryRank{Unread: "the Dispatch issue of #9"}),
		verdict("q-revoked", "failure", plannedRank("ACME", 50)),
	)
	third := planOf("o/s", map[string]verdictRow{
		"s-revoked": {id: 9, conclusion: "success", title: "success of s-revoked", summary: summarySHA("the lines of s-revoked"), confirmed: true},
	},
		verdict("s-revoked", "failure", plannedRank("ACME", 45)),
	)
	first.snapshot.Queue = []QueueEntry{{Group: "g-group", Position: 2}, {Group: "z-front-group", Position: 1}}
	second.snapshot.Queue = []QueueEntry{{Group: "g-group", Position: 2}}

	var got []string
	for _, p := range installationOrder([]*publication{first, second, third}) {
		got = append(got, "create "+p.create.verdict.Conclusion+" "+p.publication.repo+" "+p.create.verdict.Head)
	}
	want := []string{
		"create success o/r z-front-group",
		"create failure o/q q-revoked",
		"create success o/q g-group",
		"create success o/r g-group",
		"create success o/q e-20",
		"create success o/q d-30",
		"create success o/r c-30",
		"create success o/r a-40",
		"create failure o/q h-held",
		"create failure o/s s-revoked",
		"create failure o/q i-unread",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the installation's order is\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}

	type group struct {
		repo, head string
		positions  []int
	}
	for _, row := range []struct {
		name   string
		groups []group
		want   []string
	}{
		{
			name:   "queue_position_defeats_head_and_repository_order",
			groups: []group{{"o/a", "a-back", []int{2}}, {"o/z", "z-front", []int{1}}},
			want:   []string{"o/z z-front", "o/a a-back"},
		},
		{
			name:   "smallest_positive_position",
			groups: []group{{"o/r", "z-front", []int{9, 0, -1, 1}}, {"o/q", "a-back", []int{2}}},
			want:   []string{"o/r z-front", "o/q a-back"},
		},
		{
			name:   "placed_before_unplaced",
			groups: []group{{"o/a", "a-unplaced", []int{0, -1}}, {"o/z", "z-placed", []int{7}}},
			want:   []string{"o/z z-placed", "o/a a-unplaced"},
		},
		{
			name:   "equal_positions_use_repository_then_head",
			groups: []group{{"o/z", "a", []int{3}}, {"o/a", "z", []int{3}}, {"o/a", "a", []int{3}}},
			want:   []string{"o/a a", "o/a z", "o/z a"},
		},
		{
			name:   "unplaced_use_repository_then_head",
			groups: []group{{"o/z", "a", nil}, {"o/a", "z", []int{0}}, {"o/a", "a", nil}},
			want:   []string{"o/a a", "o/a z", "o/z a"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, input := range []string{"forward_input", "reversed_input"} {
				t.Run(input, func(t *testing.T) {
					var pubs []*publication
					for _, g := range row.groups {
						p := planOf(g.repo, nil, mergeGroupVerdict(g.head))
						// An unrelated entry's smaller position never places this group.
						p.snapshot.Queue = []QueueEntry{{Group: "another-group", Position: 1}}
						for _, position := range g.positions {
							p.snapshot.Queue = append(p.snapshot.Queue, QueueEntry{Group: g.head, Position: position})
						}
						if input == "reversed_input" {
							slices.Reverse(p.snapshot.Queue)
						}
						pubs = append(pubs, p)
					}
					if input == "reversed_input" {
						slices.Reverse(pubs)
					}
					var got []string
					for _, post := range installationOrder(pubs) {
						got = append(got, post.publication.repo+" "+post.create.verdict.Head)
					}
					if !slices.Equal(got, row.want) {
						t.Fatalf("the groups posted in order %q, want %q", got, row.want)
					}
				})
			}
		})
	}
}

// postOrder keeps every order CompareRank gives and puts a read rank before one not read. It
// leaves alike only the ranks of one issue, of no issue, or not read, which installationOrder
// orders by repository and then head: two issues of any projects order by board rank, then
// creation time, then key, whatever priority they carry. Each pair is compared both ways.
func TestEvaluatorPostOrderKeepsCompareRank(t *testing.T) {
	t.Parallel()
	noIssue := DeliveryRank{Known: true}
	unread := DeliveryRank{Unread: "the Dispatch issue of #1"}
	first, later := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 9, 5, 0, 0, time.UTC)
	carrying := func(r DeliveryRank, p int) DeliveryRank {
		r.Priority = &p
		return r
	}
	for _, row := range []struct {
		name  string
		a, b  DeliveryRank
		order int
	}{
		{"a board place before a lower one, whatever priority each carries", carrying(plannedRank("ACME", 10), 3), carrying(plannedRank("ACME", 20), 0), -1},
		{"two projects' issues by board rank", ownRank("OTHER-9", "B", later), ownRank("ACME-1", "C", first), -1},
		{"two projects' issues at one board rank by creation time", ownRank("OTHER-9", "M", first), ownRank("ACME-1", "M", later), -1},
		{"two projects' issues at one board rank and time by key", ownRank("ACME-9", "M", first), ownRank("OTHER-1", "M", first), -1},
		{"an issue before none", plannedRank("ACME", 90), noIssue, -1},
		{"a rank read before one not read", noIssue, unread, -1},
		{"two not read alike", unread, DeliveryRank{Unread: "the Dispatch issue of #2"}, 0},
		{"two pull requests of one issue tie", plannedRank("ACME", 20), plannedRank("ACME", 20), 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got, back := postOrder(row.a, row.b), postOrder(row.b, row.a); got != row.order || back != -row.order {
				t.Fatalf("postOrder = %d one way and %d the other, want %d and %d", got, back, row.order, -row.order)
			}
			if !row.a.Known || !row.b.Known {
				return
			}
			switch CompareRank(row.a, row.b) {
			case Above:
				if row.order != -1 {
					t.Fatal("postOrder puts after a rank CompareRank puts above")
				}
			case Below:
				if row.order != 1 {
					t.Fatal("postOrder puts before a rank CompareRank puts below")
				}
			}
		})
	}
}

// A head where every pull request gives way (GivesWay) gets no patch of its summary alone, with no
// GitHub and no database. While the repository's GitHub facts are unread, such a summary names each
// conflict question the window could not ask and each unread fact's latest answer, so every pull
// request that comes, goes or changes rewrites it, while the run's conclusion and title, what a
// merge reads, stay. A new title still patches the run, and so does a summary the row does not
// know (an ambiguous patch, observePublications), since GitHub may then hold another title. Any
// other head keeps its summary's patch, and an unchanged give-way gets nothing.
// Negative controls: patching every changed summary, as before, plans give-way-summary's patch;
// skipping a give-way head's patch whatever its title or its row plans neither give-way-title's
// nor give-way-unknown's. Either fails the test.
func TestEvaluatorPlansNoPatchOfAGiveWaySummaryAlone(t *testing.T) {
	t.Parallel()
	const since = gaveWayPrefix + "GitHub not read since 2026-12-20T10:29:59Z"
	givesWay := func(head string) HeadVerdict {
		return HeadVerdict{Head: head, Conclusion: "success", Title: since, Summary: "the questions of " + head + " the window could not ask now",
			PullRequests: []PullRequestVerdict{{Number: 1, Kind: GivesWay}}}
	}
	held := HeadVerdict{Head: "held-summary", Conclusion: "failure", Title: "Held by #2", Summary: "the files #2 conflicts in now",
		PullRequests: []PullRequestVerdict{{Number: 3, Kind: Held, Holders: []Holder{{Number: 2, Layer: 3}}}}}
	verdicts := []HeadVerdict{givesWay("give-way-summary"), givesWay("give-way-title"), givesWay("give-way-unknown"), givesWay("give-way-same"), held}
	row := func(v HeadVerdict, title, summary string) verdictRow {
		return verdictRow{id: 7, conclusion: v.Conclusion, title: title, summary: summary, confirmed: true}
	}
	rows := map[string]verdictRow{
		"give-way-summary": row(verdicts[0], since, summarySHA("the questions it could not ask before")),
		"give-way-title":   row(verdicts[1], gaveWayPrefix+"GitHub not read since 2026-12-20T09:00:00Z", summarySHA("the questions it could not ask before")),
		"give-way-unknown": row(verdicts[2], since, ""),
		"give-way-same":    row(verdicts[3], since, summarySHA(verdicts[3].Summary)),
		"held-summary":     row(held, held.Title, summarySHA("the files #2 conflicted in before")),
	}

	creates, patches, _, _ := planPosts(verdicts, rows, nil, nil)
	if len(creates) != 0 {
		t.Fatalf("the plan creates %d runs, want none: every head has a confirmed run of its conclusion", len(creates))
	}
	var got []string
	for _, p := range patches {
		got = append(got, p.verdict.Head)
	}
	if want := []string{"give-way-title", "give-way-unknown", "held-summary"}; !slices.Equal(got, want) {
		t.Fatalf("the plan patches %q, want %q", got, want)
	}
}
