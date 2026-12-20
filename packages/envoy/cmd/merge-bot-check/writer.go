package main

import (
	"cmp"
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// writerRecord is one UTC day of main and the merge bot's journal of it, with what GitHub holds
// for each merge and head the check judges. A nil list, or a key missing from Merges or Checks, is
// a read that did not happen; an empty list is a read that found nothing.
type writerRecord struct {
	Repo   string    `json:"repo"`
	Day    string    `json:"day"`
	ReadAt time.Time `json:"read_at"`
	// Journal is the journal route's rows for the day (writerJournal).
	Journal []writerJournalRow `json:"journal"`
	MainRef string             `json:"main_ref"`
	// Main is MainRef's first-parent history in the checkout, newest first, from its tip down to the
	// walk's boundary: the first commit that landed before the floor (landing, writerFloor).
	Main []mainCommit `json:"main"`
	// GitHubMain is main's commit as GitHub answered after Main was read.
	GitHubMain string `json:"github_main"`
	// TipCompare is the status of GitHub's compare of Main's tip with GitHubMain, read where they
	// differ: ahead or identical where GitHub's main holds the tip.
	TipCompare string `json:"tip_compare,omitempty"`
	// Merges holds, for each commit of Main, the pull requests GitHub merged as that commit.
	Merges map[string][]writerPull `json:"merges"`
	// Activity is GitHub's activity log of main (GET /repos/{repo}/activity?ref=refs/heads/main),
	// newest first: each update of main, from and to which commit, when and by whom. It reaches
	// back to the update that brought the walk's boundary.
	Activity []mainUpdate `json:"main_activity"`
	// ForceBases holds, for each force push the walk met ("before...after", as GitHub's compare
	// names it), the merge base of its before and its after: the force push brought only the
	// commits above it.
	ForceBases map[string]string `json:"force_merge_bases"`
	OpenPulls  []writerPull      `json:"open_pulls"`
	// Checks holds every merge-bot check run of App 5341240 at each head the check judges: each
	// open pull request's head, each head a row of the day names, and each head GitHub merged one of
	// those pull requests at.
	Checks  map[string][]writerCheckRun `json:"checks"`
	Ruleset ruleset                     `json:"ruleset"`
}

// writerJournalRow is one entry of the journal route: one unit, a pull request or a stack's layers
// bottom first, or a drained row with no layer. RefusedKind is one of mergebot.RefusalKinds, ""
// for none; RefusedAt and FailurePostedAt are when the bot recorded the refusal and the failure
// post, nil where it recorded none and on a row a release before them refused or failed.
type writerJournalRow struct {
	ID              int64                 `json:"id"`
	Staging         string                `json:"staging"`
	Action          string                `json:"action"`
	MainBefore      string                `json:"main_before"`
	Layers          []mergebot.MergeLayer `json:"layers"`
	RefusedKind     string                `json:"refused_kind"`
	RefusedReason   string                `json:"refused_reason"`
	IntendedAt      time.Time             `json:"intended_at"`
	PostedAt        *time.Time            `json:"posted_at"`
	ConfirmedAt     *time.Time            `json:"confirmed_at"`
	RefusedAt       *time.Time            `json:"refused_at"`
	FailurePostedAt *time.Time            `json:"failure_posted_at"`
	RequestLostAt   *time.Time            `json:"request_lost_at"`
}

// unsettled is whether the journal has not settled the row yet: no merge confirmed, no failure
// posted, not drained. A refused row the bot can still confirm as found done. The bot also settles a
// row with request_lost_at once every layer's watch ended; layerCommits reads such a layer by its
// watch, layer by layer, since a newer row may journal only some of the layers.
func (row writerJournalRow) unsettled() bool {
	return row.ConfirmedAt == nil && row.Action != mergebot.MergeFailurePosted && row.Action != mergebot.MergeDrained
}

// mergedOutside is whether the bot refused the row's merges as made outside its landing.
func (row writerJournalRow) mergedOutside() bool {
	return row.ConfirmedAt == nil && row.RefusedKind == mergebot.RefusedMergedOutside
}

// gaveUp is when the bot recorded that it gave up the row's merge: its refusal, or its failure
// post where it recorded no refusal; nil where it recorded neither time, as a release before them
// did.
func (row writerJournalRow) gaveUp() *time.Time {
	if row.RefusedAt != nil {
		return row.RefusedAt
	}
	return row.FailurePostedAt
}

type writerPull struct {
	Number int `json:"number"`
	Head   struct {
		SHA string `json:"sha"`
	} `json:"head"`
	MergedAt       *time.Time `json:"merged_at,omitempty"`
	MergeCommitSHA string     `json:"merge_commit_sha,omitempty"`
	MergedBy       *runActor  `json:"merged_by,omitempty"`
}

type writerCheckRun struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	HeadSHA    string    `json:"head_sha"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	StartedAt  time.Time `json:"started_at"`
	App        struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

func (r writerCheckRun) passed() bool {
	return cievidence.Conclusion(r.Conclusion).Class() == cievidence.ClassPass
}

// letsThrough is whether GitHub lets a required check through on the run: "Required status checks
// must have a successful, skipped, or neutral status" (GitHub's documentation, "About protected
// branches").
func (r writerCheckRun) letsThrough() bool {
	class := cievidence.Conclusion(r.Conclusion).Class()
	return class == cievidence.ClassPass || class == cievidence.ClassNoResult
}

// writerWalkLimit stops a walk that finds no boundary: a commit committed this long before the
// floor ends it, the record holds no boundary, and the day is UNKNOWN.
const writerWalkLimit = 7 * 24 * time.Hour

// collectWriter reads the day's journal before main; main's history from git, then GitHub's main, so a
// tip GitHub holds shows the history whole up to that read; then down main's history, each
// commit's merged pull request and main's activity log until the walk's boundary (walkMain); and
// the ruleset last, as the state the day left.
func collectWriter(ctx context.Context, c *apiClient, o options, r *writerRecord) error {
	r.Repo, r.Day, r.MainRef, r.ReadAt = o.repo, o.day, o.mainRef, time.Now().UTC()
	day, err := time.Parse(time.DateOnly, o.day)
	if err != nil {
		return err
	}
	if r.Journal, err = c.writerJournal(ctx, o.repo, day); err != nil {
		return err
	}
	history, err := firstParentHistory(ctx, checkoutDir(), o.mainRef)
	if err != nil {
		return err
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.get(ctx, "/repos/"+o.repo+"/git/ref/heads/main", &ref); err != nil {
		return err
	}
	r.GitHubMain = ref.Object.SHA
	if len(history) > 0 && history[0].SHA != r.GitHubMain {
		var compare struct {
			Status string `json:"status"`
		}
		if err := c.get(ctx, "/repos/"+o.repo+"/compare/"+url.PathEscape(history[0].SHA)+"..."+url.PathEscape(r.GitHubMain)+"?per_page=1", &compare); err != nil {
			return err
		}
		r.TipCompare = compare.Status
	}
	if err := walkMain(ctx, c, o.repo, history, day, r); err != nil {
		return err
	}
	open, err := pageList[writerPull](ctx, c, "/repos/"+o.repo+"/pulls?state=open", "")
	if err != nil {
		return err
	}
	if open == nil {
		open = []writerPull{}
	}
	r.OpenPulls = open
	var heads []string
	numbers := map[int]bool{}
	for _, row := range r.Journal {
		for _, layer := range row.Layers {
			heads = append(heads, layer.Head)
			numbers[layer.Number] = true
		}
	}
	for _, pulls := range r.Merges {
		for _, pull := range pulls {
			if numbers[pull.Number] {
				heads = append(heads, pull.Head.SHA)
			}
		}
	}
	for _, pull := range open {
		heads = append(heads, pull.Head.SHA)
	}
	r.Checks = map[string][]writerCheckRun{}
	for _, head := range heads {
		if _, read := r.Checks[head]; read || head == "" {
			continue
		}
		path := "/repos/" + o.repo + "/commits/" + url.PathEscape(head) + "/check-runs?" +
			url.Values{"check_name": {contracts.MergeBotCheck}, "app_id": {strconv.FormatInt(legionAppID, 10)}, "filter": {"all"}}.Encode()
		runs, err := pageList[writerCheckRun](ctx, c, path, "check_runs")
		if err != nil {
			return err
		}
		if runs == nil {
			runs = []writerCheckRun{}
		}
		r.Checks[head] = runs
	}
	return c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", o.repo, cutoverRulesetID), &r.Ruleset)
}

// writerJournal is the journal route's rows for day: each row the bot wrote, posted or confirmed
// on it; each row a layer of which landed on it; and each unit row open at its start, one written
// before the day that the bot had neither confirmed nor posted failure for by then.
func (c *apiClient) writerJournal(ctx context.Context, repo string, day time.Time) ([]writerJournalRow, error) {
	var journal struct {
		Entries []writerJournalRow `json:"entries"`
	}
	if err := c.dispatchGet(ctx, "journal", repo, day.Format(time.DateOnly), &journal); err != nil {
		return nil, err
	}
	if journal.Entries == nil {
		journal.Entries = []writerJournalRow{}
	}
	return journal.Entries, nil
}

// mergedAs is every pull request GitHub merged as commit, each read whole for its merged_by,
// which GitHub's list of a commit's pull requests leaves out.
func (c *apiClient) mergedAs(ctx context.Context, repo, commit string) ([]writerPull, error) {
	listed, err := pageList[writerPull](ctx, c, "/repos/"+repo+"/commits/"+url.PathEscape(commit)+"/pulls", "")
	if err != nil {
		return nil, err
	}
	pulls := []writerPull{}
	for _, pull := range listed {
		if pull.MergedAt == nil || pull.MergeCommitSHA != commit {
			continue
		}
		var whole writerPull
		if err := c.get(ctx, fmt.Sprintf("/repos/%s/pulls/%d", repo, pull.Number), &whole); err != nil {
			return nil, err
		}
		pulls = append(pulls, whole)
	}
	return pulls, nil
}

// mergesAs is each pull request merges holds that GitHub merged as commit.
func mergesAs(merges map[string][]writerPull, commit string) []writerPull {
	var pulls []writerPull
	for _, pull := range merges[commit] {
		if pull.MergedAt != nil && pull.MergeCommitSHA == commit {
			pulls = append(pulls, pull)
		}
	}
	return pulls
}

// writerIndex is what a record's commits are looked up by: by head, the pull request GitHub merged
// at that head as a recorded commit of main; by commit, the update of main that brought it.
type writerIndex struct {
	byHead  map[string]writerPull
	arrival map[string]mainUpdate
}

func indexRecord(r *writerRecord) writerIndex {
	ix := writerIndex{byHead: map[string]writerPull{}, arrival: arrivals(r.Main, r.Activity, r.ForceBases)}
	for _, commit := range r.Main {
		for _, pull := range mergesAs(r.Merges, commit.SHA) {
			ix.byHead[pull.Head.SHA] = pull
		}
	}
	return ix
}

// walkMain records main's history down from its tip, with each commit's merged pull request, the
// activity log that dates it and each force push's merge base, to the walk's boundary: the first
// commit that landed before the floor (writerFloor of the day's journal). It stops sooner at a
// commit that nothing in the log read to its end dates, and at a commit committed writerWalkLimit
// before the floor.
func walkMain(ctx context.Context, c *apiClient, repo string, history []mainCommit, day time.Time, r *writerRecord) error {
	r.Main, r.Merges, r.Activity, r.ForceBases = []mainCommit{}, map[string][]writerPull{}, []mainUpdate{}, map[string]string{}
	log := activityLog{c: c, next: "/repos/" + repo + "/activity?ref=refs%2Fheads%2Fmain&per_page=100"}
	arrival := map[string]mainUpdate{}
	floor := writerFloor(r.Journal, day)
	for len(r.Main) < len(history) {
		if n := len(r.Main); n > 0 && landedBefore(arrival, r.Main[n-1].SHA, floor) {
			return nil
		}
		commit := history[len(r.Main)]
		if commit.CommittedAt.Before(floor.Add(-writerWalkLimit)) {
			return nil
		}
		pulls, err := c.mergedAs(ctx, repo, commit.SHA)
		if err != nil {
			return err
		}
		r.Main = append(r.Main, commit)
		r.Merges[commit.SHA] = pulls
		for _, dated := arrival[commit.SHA]; !dated && log.next != ""; _, dated = arrival[commit.SHA] {
			page, err := log.page(ctx)
			if err != nil {
				return err
			}
			r.Activity = append(r.Activity, page...)
			for _, push := range forcedUpdates(history, page) {
				if _, read := r.ForceBases[compareKey(push)]; !read {
					if r.ForceBases[compareKey(push)], err = c.mergeBase(ctx, repo, push); err != nil {
						return err
					}
				}
			}
			arrival = arrivals(history, r.Activity, r.ForceBases)
		}
		if _, dated := arrival[commit.SHA]; !dated {
			return nil
		}
	}
	return nil
}

// mergeBase is the merge base of a force push's before and after, as GitHub's compare answers it;
// a before GitHub no longer holds is an error.
func (c *apiClient) mergeBase(ctx context.Context, repo string, push mainUpdate) (string, error) {
	var compare struct {
		MergeBase struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	if err := c.get(ctx, "/repos/"+repo+"/compare/"+url.PathEscape(push.Before)+"..."+url.PathEscape(push.After)+"?per_page=1", &compare); err != nil {
		return "", err
	}
	if compare.MergeBase.SHA == "" {
		return "", fmt.Errorf("GitHub's compare of %s names no merge base", compareKey(push))
	}
	return compare.MergeBase.SHA, nil
}

// mergedRun is how many of a row's layers, from its lowest, merged: the length of the run of
// commits before the first "".
func mergedRun(commits []string) int {
	run := 0
	for run < len(commits) && commits[run] != "" {
		run++
	}
	return run
}

// layerCommits is the squash commit of each of row's layers: the one the row records, or for a row
// the journal has not settled, the commit GitHub merged the layer's pull request as at its head,
// as main's recorded commits show it; "" for a layer that has not merged. A layer whose watch ended
// (a row whose stack request id the bot did not record) takes no commit from GitHub: a watch that
// ended on the layer's merge at its tested head recorded the commit, and one that ended on a close,
// a new head or a newer row's journal of that layer and head holds no merge of its own, so a merge
// at that head is the newer row's.
func layerCommits(row writerJournalRow, byHead map[string]writerPull) []string {
	commits := make([]string, len(row.Layers))
	for i, layer := range row.Layers {
		commits[i] = layer.Commit
		if pull, merged := byHead[layer.Head]; commits[i] == "" && row.unsettled() && layer.WatchEndedAt.IsZero() && merged && pull.Number == layer.Number {
			commits[i] = pull.MergeCommitSHA
		}
	}
	return commits
}

// writerFloor is the time main's walk must reach back before: the day's start, or a row's read of
// main.
func writerFloor(rows []writerJournalRow, start time.Time) time.Time {
	floor := start
	for _, row := range rows {
		if row.Action != mergebot.MergeDrained && row.IntendedAt.Before(floor) {
			floor = row.IntendedAt
		}
	}
	return floor
}

func inDay(at, day time.Time) bool { return !at.Before(day) && at.Before(day.AddDate(0, 0, 1)) }

// writerDay is a record's day and main's history as the checks look it up.
type writerDay struct {
	r                 *writerRecord
	start, end, floor time.Time
	// walk is Main down to the boundary, its last commit; at indexes it.
	walk            []mainCommit
	at              map[string]int
	tipIsGitHubMain bool
	ix              writerIndex
	// rows are the day's journal rows, commits each one's layerCommits.
	rows    []writerJournalRow
	commits [][]string
}

// checkWriter holds the day's main to the bot's journal: every commit that landed on main on the
// day is the squash commit of a layer of one journal row of the day, merged by App 5341240's bot user
// at the head its group tested, on the commit the row read, which main held at the row's write,
// with the bot's merge-bot success standing at that head, posted after that write and before the
// merge. At the day's end no merge-bot run of App 5341240 that GitHub lets through stands on a head
// the bot is not merging, and the ruleset's bypass list passes required-set's rule.
func checkWriter(r *writerRecord, _ options) result {
	var out result
	start, err := time.Parse(time.DateOnly, r.Day)
	if err != nil {
		out.unread("writer day %q is unreadable", r.Day)
		return out
	}
	d := &writerDay{r: r, start: start, end: start.AddDate(0, 0, 1)}
	switch {
	case r.ReadAt.Before(d.end):
		out.unread("the reading began at %s, before the day's end", r.ReadAt.Format(time.RFC3339))
		return out
	case r.Journal == nil:
		out.unread("the merge journal was not read")
		return out
	}
	for _, row := range r.Journal {
		switch {
		case row.RefusedKind == "" && row.RefusedReason != "":
			out.unread("the journal row of %s records a refusal with no kind: %s", rowName(row), row.RefusedReason)
		case row.RefusedKind != "" && !slices.Contains(mergebot.RefusalKinds, row.RefusedKind):
			out.unread("the journal row of %s records refusal kind %q, which this check does not know", rowName(row), row.RefusedKind)
		}
	}
	if !d.readHistory(&out) {
		return out
	}
	d.checkCommits(&out)
	d.checkRows(&out)
	d.checkStanding(&out)
	if r.Ruleset.ID == 0 || len(r.Ruleset.Rules) == 0 {
		out.unread("ruleset enumerated no rules")
	}
	checkBypassActors(&out, r.Ruleset)
	return out
}

// readHistory indexes main's history and answers whether it covers the day: one first-parent chain
// from a tip GitHub's main holds, past the day's end, down to a commit that landed before the floor,
// with each commit's merged pull request read and the update of main that brought it.
func (d *writerDay) readHistory(out *result) bool {
	r := d.r
	if len(r.Main) == 0 {
		out.unread("%s's first-parent history was not read", r.MainRef)
		return false
	}
	for i := 1; i < len(r.Main); i++ {
		if len(r.Main[i-1].Parents) == 0 || r.Main[i-1].Parents[0] != r.Main[i].SHA {
			out.unread("%s's recorded history is not one first-parent chain at %s", r.MainRef, r.Main[i-1].SHA)
			return false
		}
	}
	switch {
	case r.Merges == nil:
		out.unread("the pull requests GitHub merged as %s's commits were not read", r.MainRef)
		return false
	case r.Activity == nil:
		out.unread("main's activity log was not read")
		return false
	}
	d.ix = indexRecord(r)
	d.rows = r.Journal
	d.floor = writerFloor(d.rows, d.start)
	boundary := -1
	for i, commit := range r.Main {
		if r.Merges[commit.SHA] == nil {
			out.unread("the pull request GitHub merged as %s, on %s's first-parent history, was not read", commit.SHA, r.MainRef)
			return false
		}
		if _, dated := d.ix.arrival[commit.SHA]; !dated {
			out.unread("no update of main in its activity log brought %s, on %s's first-parent history", commit.SHA, r.MainRef)
			return false
		}
		if landedBefore(d.ix.arrival, commit.SHA, d.floor) {
			boundary = i
			break
		}
	}
	if boundary < 0 {
		out.unread("%s's first-parent history ends at %s, and none of it landed before %s", r.MainRef, r.Main[len(r.Main)-1].SHA, d.floor.Format(time.RFC3339Nano))
		return false
	}
	d.walk = r.Main[:boundary+1]
	d.at = make(map[string]int, len(d.walk))
	for i, commit := range d.walk {
		d.at[commit.SHA] = i
	}
	tip := d.walk[0]
	d.tipIsGitHubMain = r.GitHubMain == tip.SHA
	switch {
	case d.tipIsGitHubMain || r.TipCompare == "ahead" || r.TipCompare == "identical":
	case r.TipCompare == "":
		out.unread("whether %s's tip %s is on GitHub's main %s was not read", r.MainRef, tip.SHA, r.GitHubMain)
		return false
	default:
		out.unread("%s's tip %s is not on GitHub's main %s: GitHub compares them as %s; fetch main or pass a ref of it", r.MainRef, tip.SHA, r.GitHubMain, r.TipCompare)
		return false
	}
	if at, _ := landing(d.ix.arrival, tip.SHA); !d.tipIsGitHubMain && at.Before(d.end) {
		out.unread("%s was not fetched past the day's end: its tip %s landed at %s, and GitHub's main is %s", r.MainRef, tip.SHA, at.Format(time.RFC3339), r.GitHubMain)
		return false
	}
	d.commits = make([][]string, len(d.rows))
	for k, row := range d.rows {
		d.commits[k] = layerCommits(row, d.ix.byHead)
	}
	return true
}

// checkCommits holds each commit that landed on main on the day to one row of the day whose layer
// it is.
func (d *writerDay) checkCommits(out *result) {
	type ref struct{ row, layer int }
	of := map[string][]ref{}
	for k, commits := range d.commits {
		for j, commit := range commits {
			if commit != "" {
				of[commit] = append(of[commit], ref{k, j})
			}
		}
	}
	merged := 0
	for i := len(d.walk) - 2; i >= 0; i-- {
		commit := d.walk[i]
		if at, _ := landing(d.ix.arrival, commit.SHA); !inDay(at, d.start) {
			continue
		}
		merged++
		if pulls := mergesAs(d.r.Merges, commit.SHA); len(pulls) > 1 {
			out.unread("GitHub names %d merged pull requests for commit %s on main", len(pulls), commit.SHA)
			continue
		}
		refs := of[commit.SHA]
		switch {
		case len(refs) == 0:
			out.fail("commit %s on main (%s) has no journal row", commit.SHA, d.describeMerge(commit.SHA))
		case len(refs) > 1:
			out.fail("commit %s on main is the squash commit of %d journal rows, not one", commit.SHA, len(refs))
		case d.rows[refs[0].row].mergedOutside():
			row := d.rows[refs[0].row]
			out.fail("commit %s on main (#%d) is in a %s journal row the bot did not confirm as its merge: %s",
				commit.SHA, row.Layers[refs[0].layer].Number, row.Action, row.RefusedReason)
		}
	}
	if merged == 0 {
		out.unread("main's first-parent history holds no commit on %s", d.r.Day)
	}
	out.summary = append(out.summary, fmt.Sprintf("main: %d commits on %s", merged, d.r.Day))
}

// mergeArrival is whether an update of main is a pull request's merge, not a push.
func mergeArrival(update mainUpdate) bool {
	return update.Type == "pr_merge" || update.Type == "merge_queue_merge"
}

// describeMerge names how commit sha came onto main: the pull request GitHub merged as it, who
// merged it and when, or, for a push, what it is and who pushed it when.
func (d *writerDay) describeMerge(sha string) string {
	pulls := mergesAs(d.r.Merges, sha)
	if update := d.ix.arrival[sha]; !mergeArrival(update) {
		what := "no pull request's merge"
		if len(pulls) > 0 {
			what = fmt.Sprintf("#%d's merge commit", pulls[0].Number)
		}
		return fmt.Sprintf("%s, pushed by %s at %s", what, actorLogin(update.Actor), update.Timestamp.UTC().Format(time.RFC3339))
	}
	if len(pulls) == 0 {
		return "no pull request's merge"
	}
	var names []string
	for _, pull := range pulls {
		names = append(names, fmt.Sprintf("#%d, merged by %s at %s", pull.Number, actorLogin(pull.MergedBy), pull.MergedAt.UTC().Format(time.RFC3339)))
	}
	return strings.Join(names, "; ")
}

func actorLogin(actor *runActor) string {
	if actor == nil || actor.Login == "" {
		return "an unread actor"
	}
	return actor.Login
}

// checkRows judges each row of the day in the order the bot wrote them. Each unit's read of main must
// be a commit main held at the row's write (checkRead), and the bot's last merge before it unless
// the journal shows a stop between them: a row that confirmed no merge, or a drain. A row's layers
// that merged must be a run from its lowest layer, each held to the bot's own merge (checkLayer):
// a confirmed row's, and the merged run of a row whose failure the bot posted or whose merge GitHub
// refused, which count as the bot's merges, unless it refused them as merged outside its landing;
// for a row the journal has not settled, a merge with nothing wrong is UNKNOWN.
func (d *writerDay) checkRows(out *result) {
	order := make([]int, len(d.rows))
	for k := range order {
		order[k] = k
	}
	slices.SortStableFunc(order, func(a, b int) int { return d.rows[a].IntendedAt.Compare(d.rows[b].IntendedAt) })
	last := ""
	for _, k := range order {
		row, commits := d.rows[k], d.commits[k]
		if row.Action == mergebot.MergeDrained {
			last = ""
			continue
		}
		if len(row.Layers) == 0 {
			out.unread("a %s journal row of staging %s holds no layer", row.Action, row.Staging)
			continue
		}
		label := rowLabel(row)
		if row.MainBefore == "" {
			out.unread("the row of %s names no read of main", label)
			last = ""
			continue
		}
		if last != "" && row.MainBefore != last {
			out.fail("the row of %s read main at %s, but the bot's merge before it made %s and the journal holds no stop between them", label, row.MainBefore, last)
		}
		last = ""
		d.checkRead(out, row, label)
		run := mergedRun(commits)
		for j := run + 1; j < len(commits); j++ {
			if commits[j] != "" {
				out.fail("the row of %s holds #%d's squash commit %s, but #%d, a layer below it, did not merge", label, row.Layers[j].Number, commits[j], row.Layers[run].Number)
			}
		}
		if row.mergedOutside() {
			continue
		}
		prefix := ""
		if row.Action == mergebot.MergeFoundDone {
			prefix = "found done: "
		}
		if row.ConfirmedAt != nil && run < len(commits) {
			out.unread("%sthe confirmed row of %s holds no squash commit for #%d", prefix, label, row.Layers[run].Number)
			continue
		}
		below := row.MainBefore
		for i := range run {
			recordedWatchMerge := row.RequestLostAt != nil && row.Layers[i].Commit != "" && !row.Layers[i].WatchEndedAt.IsZero()
			if d.checkLayer(out, row, prefix, i, commits[i], below) && row.unsettled() && !recordedWatchMerge {
				out.unread("commit %s on main is the merge of #%d at %s, whose journal row the bot has not confirmed", commits[i], row.Layers[i].Number, row.Layers[i].Head)
			}
			below = commits[i]
		}
		if row.ConfirmedAt != nil {
			last = below
		}
	}
}

func rowLabel(row writerJournalRow) string {
	names := make([]string, len(row.Layers))
	for i, layer := range row.Layers {
		names[i] = "#" + strconv.Itoa(layer.Number)
	}
	return strings.Join(names, "+")
}

// rowName names a row by its layers, or by its staging where it holds none.
func rowName(row writerJournalRow) string {
	if len(row.Layers) == 0 {
		return "staging " + row.Staging
	}
	return rowLabel(row)
}

// GitHub and git stamp whole seconds, so the checks compare a Dispatch time with one of theirs at
// the second: an order the stamps cannot show reads as kept.
func second(at time.Time) time.Time { return at.UTC().Truncate(time.Second) }

// checkRead holds the row's read of main to the commit main held at the row's write, which follows
// the read: on main's first-parent history, landed by then and not yet replaced.
func (d *writerDay) checkRead(out *result, row writerJournalRow, label string) {
	i, found := d.at[row.MainBefore]
	if !found {
		out.fail("the row of %s read main at %s, a commit not on main's first-parent history down to %s, the last commit that landed before %s",
			label, row.MainBefore, d.walk[len(d.walk)-1].SHA, d.floor.Format(time.RFC3339Nano))
		return
	}
	written := second(row.IntendedAt)
	if at, _ := landing(d.ix.arrival, row.MainBefore); at.After(written) {
		out.fail("the row of %s read main at %s, which reached main only at %s, after the row's write at %s", label, row.MainBefore, at.Format(time.RFC3339), row.IntendedAt.Format(time.RFC3339Nano))
	}
	if i > 0 {
		next := d.walk[i-1]
		if at, _ := landing(d.ix.arrival, next.SHA); at.Before(written) {
			out.fail("the row of %s read main at %s, which main no longer held: %s replaced it at %s, before the row's write at %s", label, row.MainBefore, next.SHA, at.Format(time.RFC3339), row.IntendedAt.Format(time.RFC3339Nano))
		}
	}
}

// checkLayer holds layer i of row, merged as commit, to the bot's own merge: commit on main, one
// commit on below, the pull request's merge by App 5341240's bot user at the head its group tested,
// with the merge-bot success that let it merge (checkSuccess). It reports whether all of that holds.
func (d *writerDay) checkLayer(out *result, row writerJournalRow, prefix string, i int, commit, below string) bool {
	layer := row.Layers[i]
	at, found := d.at[commit]
	switch {
	case !found && d.tipIsGitHubMain:
		out.fail("%s#%d's squash commit %s is not on main's first-parent history down to %s", prefix, layer.Number, commit, d.walk[len(d.walk)-1].SHA)
		return false
	case !found:
		out.unread("%s holds main only to %s: fetch it past #%d's merge %s", d.r.MainRef, d.walk[0].SHA, layer.Number, commit)
		return false
	}
	parent, parentOK := checkParent(out, prefix, layer.Number, d.walk[at], below, belowLabel(row, i))
	pulls := mergesAs(d.r.Merges, commit)
	k := slices.IndexFunc(pulls, func(p writerPull) bool { return p.Number == layer.Number })
	if k < 0 {
		out.fail("%sGitHub merged %s as %s, not as #%d", prefix, commit, d.describeMerge(commit), layer.Number)
		return false
	}
	pull := pulls[k]
	byOK := checkBotActor(out, fmt.Sprintf("%s#%d's merged_by", prefix, layer.Number), pull.MergedBy)
	headOK := pull.Head.SHA == layer.Head
	if !headOK {
		out.fail("%s#%d merged at %s, not at %s, the head its group tested", prefix, layer.Number, pull.Head.SHA, layer.Head)
	}
	gate, gateOK := d.checkSuccess(out, row, pull)
	if row.Action == mergebot.MergeFoundDone && gate != nil {
		out.summary = append(out.summary, fmt.Sprintf("found done: #%d at %s onto %s, merged %s, %s after its merge-bot success (check run %d)",
			layer.Number, pull.Head.SHA, parent, pull.MergedAt.UTC().Format(time.RFC3339), pull.MergedAt.Sub(gate.StartedAt), gate.ID))
	}
	return parentOK && byOK && headOK && gateOK
}

func belowLabel(row writerJournalRow, i int) string {
	if i == 0 {
		return "the commit its row read on main"
	}
	return fmt.Sprintf("#%d's squash commit, the layer below", row.Layers[i-1].Number)
}

// checkParent holds commit, a layer's squash commit on main, to one parent, below, which what
// names. It answers the parent and whether it is below.
func checkParent(out *result, prefix string, number int, commit mainCommit, below, what string) (string, bool) {
	if len(commit.Parents) != 1 {
		out.fail("%s#%d's squash commit %s has %d parents, not one", prefix, number, commit.SHA, len(commit.Parents))
		return "", false
	}
	if commit.Parents[0] != below {
		out.fail("%s#%d's squash commit %s is on %s, not on %s, %s", prefix, number, commit.SHA, commit.Parents[0], below, what)
		return commit.Parents[0], false
	}
	return commit.Parents[0], true
}

// ownRuns is App 5341240's merge-bot check runs at head, newest first, and whether they were read
// whole.
func (d *writerDay) ownRuns(head string) ([]writerCheckRun, bool) {
	runs := d.r.Checks[head]
	if runs == nil {
		return nil, false
	}
	var own []writerCheckRun
	for _, run := range runs {
		if run.App.ID != legionAppID || run.Name != contracts.MergeBotCheck {
			continue
		}
		if run.StartedAt.IsZero() {
			return nil, false
		}
		own = append(own, run)
	}
	slices.SortFunc(own, func(a, b writerCheckRun) int { return cmp.Compare(b.ID, a.ID) })
	return own, true
}

// checkSuccess holds the merged head of pull, a layer of row, to the merge-bot run GitHub merged
// it on, the newest of App 5341240's posted no later than the merge: a success, posted no earlier
// than the row's write. A head that merged keeps that success: no later run of the App replaces it.
// One exception: on a row whose stack request id the bot did not record (request_lost_at), drain
// posts failure at the rollback's handover on each layer still watched, and GitHub may then finish
// the merge it accepted on the success the bot posted before its call (spec v116 "No success
// stands"). There the run GitHub merged on is that success, posted no later than request_lost_at,
// with only failures of the App between it and the merge, and no run that is not a success after
// the merge. It answers that run, or nil where none, and whether all of that holds.
func (d *writerDay) checkSuccess(out *result, row writerJournalRow, pull writerPull) (*writerCheckRun, bool) {
	head := pull.Head.SHA
	runs, read := d.ownRuns(head)
	if !read {
		out.unread("merge-bot check runs at #%d's merged head %s were not read", pull.Number, head)
		return nil, false
	}
	i := slices.IndexFunc(runs, func(run writerCheckRun) bool { return !run.StartedAt.After(*pull.MergedAt) })
	if i < 0 {
		out.fail("#%d merged at %s with no merge-bot check run of App 5341240 posted before its merge", pull.Number, head)
		return nil, false
	}
	gate, ok, handedOver := runs[i], true, false
	if !gate.passed() && row.RequestLostAt != nil {
		if j := slices.IndexFunc(runs[i:], func(run writerCheckRun) bool { return run.passed() }); j >= 0 && !runs[i+j].StartedAt.After(*row.RequestLostAt) {
			gate, handedOver = runs[i+j], true
		}
	}
	if !gate.passed() {
		out.fail("the merge-bot run that let #%d merge (check run %d) is %s, not success", pull.Number, gate.ID, gate.Conclusion)
		ok = false
	}
	if gate.StartedAt.Before(second(row.IntendedAt)) {
		out.fail("#%d's merge-bot success (check run %d) was posted at %s, before its row read main at %s", pull.Number, gate.ID, gate.StartedAt.Format(time.RFC3339), row.IntendedAt.Format(time.RFC3339Nano))
		ok = false
	}
	replaced := runs[:1]
	if handedOver {
		replaced = runs[:i]
	}
	if k := slices.IndexFunc(replaced, func(run writerCheckRun) bool { return !run.passed() }); k >= 0 {
		latest := replaced[k]
		out.fail("merge-bot %s (check run %d, posted %s) replaced the success that let #%d merge at %s", latest.Conclusion, latest.ID, latest.StartedAt.Format(time.RFC3339), pull.Number, head)
		ok = false
	}
	return &gate, ok
}

// checkStanding holds each open pull request's current head and each head a row of the day names to
// no merge-bot run of App 5341240 that GitHub lets through standing at the day's end, unless that
// head merged by then, or the journal held the bot's landing of it then (landingAtEnd).
func (d *writerDay) checkStanding(out *result) {
	r := d.r
	if r.OpenPulls == nil {
		out.unread("open pull requests were not read")
	}
	type head struct {
		number int
		sha    string
	}
	var heads []head
	for _, pull := range r.OpenPulls {
		heads = append(heads, head{pull.Number, pull.Head.SHA})
	}
	for _, row := range d.rows {
		for _, layer := range row.Layers {
			heads = append(heads, head{layer.Number, layer.Head})
		}
	}
	seen := map[string]bool{}
	for _, h := range heads {
		if seen[h.sha] {
			continue
		}
		seen[h.sha] = true
		runs, read := d.ownRuns(h.sha)
		if !read {
			out.unread("merge-bot check runs at #%d's head %s were not read", h.number, h.sha)
			continue
		}
		i := slices.IndexFunc(runs, func(run writerCheckRun) bool { return run.StartedAt.Before(d.end) })
		if pull, merged := d.ix.byHead[h.sha]; i < 0 || !runs[i].letsThrough() || merged && landedBefore(d.ix.arrival, pull.MergeCommitSHA, d.end) {
			continue
		}
		landing, unknown, gaveUp := d.landingAtEnd(h.sha, runs, i)
		switch {
		case landing:
		case unknown != "":
			out.unread("%s", unknown)
		default:
			detail := ""
			if gaveUp != nil {
				detail = ": it gave up the merge at " + gaveUp.UTC().Format(time.RFC3339Nano)
			}
			out.fail("a merge-bot %s from App 5341240 (check run %d, posted %s) stands at the day's end on #%d's head %s, which the bot is not merging%s",
				runs[i].Conclusion, runs[i].ID, runs[i].StartedAt.Format(time.RFC3339), h.number, h.sha, detail)
		}
	}
}

// landingAtEnd is whether a journal row held the bot's landing of head at the day's end, where
// runs[i] stood on head then. The row was written before the end and not confirmed before it, and
// it posted runs[i]: a success started no earlier than the row's write, with no run of the App
// that is not a success after the write and before it. It holds the landing when its merge was
// confirmed at or after the end, when head is a layer of its merged run that merged then
// (checkRows), or when the bot gave the merge up (gaveUp) at or after the end. A row whose stack
// request id the bot did not record before the end (request_lost_at) holds it while head's layer
// is watched at the end, and gave it up when that layer's watch ended before the end (spec "A
// merge found done", c-writer). A row that gave it up before the end held nothing, and gaveUp
// names when. Where a row the journal has not settled could hold it, or a row whose give-up time
// the journal does not hold and whose success a later run replaced, unknown says so.
func (d *writerDay) landingAtEnd(head string, runs []writerCheckRun, i int) (landing bool, unknown string, gaveUp *time.Time) {
	for _, row := range d.rows {
		j := slices.IndexFunc(row.Layers, func(layer mergebot.MergeLayer) bool { return layer.Head == head })
		if j < 0 || !row.IntendedAt.Before(d.end) || row.ConfirmedAt != nil && row.ConfirmedAt.Before(d.end) {
			continue
		}
		written := second(row.IntendedAt)
		if !runs[i].passed() || runs[i].StartedAt.Before(written) || slices.ContainsFunc(runs[i+1:], func(run writerCheckRun) bool {
			return !run.passed() && run.StartedAt.After(written)
		}) {
			continue
		}
		if row.RequestLostAt != nil && row.RequestLostAt.Before(d.end) {
			end := row.Layers[j].WatchEndedAt
			if end.IsZero() || !end.Before(d.end) {
				return true, "", nil
			}
			gaveUp = &end
			continue
		}
		commits := layerCommits(row, d.ix.byHead)
		switch {
		case row.ConfirmedAt != nil, !row.mergedOutside() && j < mergedRun(commits):
			return true, "", nil
		case row.unsettled():
			unknown = fmt.Sprintf("the journal has not settled the bot's merge of #%d at %s, on which merge-bot success (check run %d) stands at the day's end", row.Layers[j].Number, head, runs[i].ID)
		case row.gaveUp() != nil:
			if !row.gaveUp().Before(d.end) {
				return true, "", nil
			}
			gaveUp = row.gaveUp()
		case slices.ContainsFunc(runs[:i], func(run writerCheckRun) bool { return !run.passed() }):
			unknown = fmt.Sprintf("the journal does not show when the bot gave up #%d at %s, whose merge-bot success (check run %d) stood at the day's end", row.Layers[j].Number, head, runs[i].ID)
		}
	}
	return false, unknown, gaveUp
}

// repositoryAdminRole is the actor_id of GitHub's repository Admin role in a ruleset's bypass list.
const repositoryAdminRole int64 = 5

// checkBypassActors lets only the repository Admin role bypass the ruleset, and only through a pull
// request: each entry must be RepositoryRole 5 in mode pull_request. GitHub returns bypass_actors
// only to a caller with write access to the ruleset, so a null or missing list is unread, not empty.
func checkBypassActors(out *result, rules ruleset) {
	if rules.BypassActors == nil {
		out.unread("ruleset bypass_actors is unreadable")
		return
	}
	for _, actor := range rules.BypassActors {
		if actor.ActorType == "RepositoryRole" && actor.ActorID != nil && *actor.ActorID == repositoryAdminRole && actor.BypassMode == "pull_request" {
			continue
		}
		id := "with no id"
		if actor.ActorID != nil {
			id = fmt.Sprint(*actor.ActorID)
		}
		out.fail("ruleset bypass actor %s %s in mode %q is not RepositoryRole %d in mode %q", actor.ActorType, id, actor.BypassMode, repositoryAdminRole, "pull_request")
	}
}
