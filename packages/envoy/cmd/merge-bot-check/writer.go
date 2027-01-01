package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type writerRecord struct {
	Repo           string                      `json:"repo"`
	Target         *writerTarget               `json:"target,omitempty"`
	Day            string                      `json:"day,omitempty"`
	From           time.Time                   `json:"from,omitzero"`
	Until          time.Time                   `json:"until,omitzero"`
	ReadAt         time.Time                   `json:"read_at"`
	Journal        []writerJournalRow          `json:"journal"`
	MainRef        string                      `json:"main_ref"`
	Main           []mainCommit                `json:"main"`
	GitHubMain     string                      `json:"github_main"`
	TipCompare     string                      `json:"tip_compare,omitempty"`
	Merges         map[string][]writerPull     `json:"merges"`
	Activity       []mainUpdate                `json:"main_activity"`
	ForceBases     map[string]string           `json:"force_merge_bases"`
	OpenPulls      []writerPull                `json:"open_pulls"`
	ClosedPulls    []writerPull                `json:"closed_pulls"`
	PullHistory    map[int]writerPullHistory   `json:"pull_history,omitempty"`
	Checks         map[string][]writerCheckRun `json:"checks"`
	RulesetHistory []writerRulesetVersion      `json:"ruleset_history"`
	Permissions    map[string]string           `json:"permissions"`
	Ruleset        ruleset                     `json:"ruleset"`
	Session        *writerSession              `json:"session,omitempty"`
}

// writerSession is what the writer takes from the merge-bot session's record: the times of the
// train's merges for each UTC day, YYYY-MM-DD, from the train's own log, as the record gives them,
// and the version read.
type writerSession struct {
	TrainMerges map[string]json.RawMessage `json:"train_merges"`
	Source      *sessionRecordSource       `json:"source,omitempty"`
}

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
}

func (row writerJournalRow) unsettled() bool {
	return row.ConfirmedAt == nil && row.Action != mergebot.MergeFailurePosted && row.Action != mergebot.MergeDrained
}

func (row writerJournalRow) mergedOutside() bool {
	return row.ConfirmedAt == nil && row.RefusedKind == mergebot.RefusedMergedOutside
}

func (row writerJournalRow) gaveUp() *time.Time {
	if row.RefusedAt != nil {
		return row.RefusedAt
	}
	return row.FailurePostedAt
}

type writerPull struct {
	Number int `json:"number"`
	Head   struct {
		SHA  string `json:"sha"`
		Ref  string `json:"ref,omitempty"`
		Repo *struct {
			FullName string `json:"full_name"`
		} `json:"repo,omitempty"`
	} `json:"head"`
	MergedAt       *time.Time `json:"merged_at,omitempty"`
	MergeCommitSHA string     `json:"merge_commit_sha,omitempty"`
	MergedBy       *runActor  `json:"merged_by,omitempty"`
	CreatedAt      *time.Time `json:"created_at,omitempty"`
	ClosedAt       *time.Time `json:"closed_at,omitempty"`
	UpdatedAt      *time.Time `json:"updated_at,omitempty"`
}

type writerCheckRun struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	HeadSHA     string     `json:"head_sha"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	StartedAt   time.Time  `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	App         struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

func (r writerCheckRun) passed() bool {
	return cievidence.Conclusion(r.Conclusion).Class() == cievidence.ClassPass
}

func (r writerCheckRun) letsThrough() bool {
	class := cievidence.Conclusion(r.Conclusion).Class()
	return class == cievidence.ClassPass || class == cievidence.ClassNoResult
}

const writerWalkLimit = 7 * 24 * time.Hour

func collectWriter(ctx context.Context, c *apiClient, o options, r *writerRecord) error {
	r.Repo, r.Day, r.MainRef, r.ReadAt = o.repo, o.day, o.mainRef, time.Now().UTC()
	target := o.writer
	r.Target = &target
	from, until, err := writerSpan(o)
	if err != nil {
		return err
	}
	r.From, r.Until = from, until
	if err := c.writerResolve(ctx, o.repo, &target); err != nil {
		return err
	}
	if r.Journal, err = c.writerJournal(ctx, o.repo, from, until); err != nil {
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
	if err := c.get(ctx, "/repos/"+o.repo+"/git/ref/heads/"+url.PathEscape(target.Branch), &ref); err != nil {
		return err
	}
	r.GitHubMain = ref.Object.SHA
	if !commitid.Valid(r.GitHubMain) {
		return fmt.Errorf("GitHub's ref for %s names no commit", target.Branch)
	}
	if len(history) > 0 && history[0].SHA != r.GitHubMain {
		var compare struct {
			Status string `json:"status"`
		}
		if err := c.get(ctx, "/repos/"+o.repo+"/compare/"+url.PathEscape(history[0].SHA)+"..."+url.PathEscape(r.GitHubMain)+"?per_page=1", &compare); err != nil {
			return err
		}
		r.TipCompare = compare.Status
	}
	if err := walkMain(ctx, c, o.repo, history, from, r); err != nil {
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
	if r.ClosedPulls, err = c.closedSince(ctx, o.repo, until); err != nil {
		return err
	}
	if r.RulesetHistory, err = c.writerRulesetHistory(ctx, o.repo, target.RulesetID, until); err != nil {
		return err
	}
	if target.AppID == 0 {
		if target.AppID, err = writerAppOf(r.RulesetHistory, target, until); err != nil {
			return err
		}
	}
	phases, err := phasesOf(r.RulesetHistory, o.repo, target, until)
	if err != nil {
		return err
	}
	// The session's record is read where a day of the interval reaches the cutover's write, or
	// where --session names a file.
	if o.session != "" || reachesFromWrite(phases, from, until) {
		session, source, err := c.readSessionRecord(ctx, o)
		if err != nil {
			return err
		}
		r.Session = &writerSession{TrainMerges: session.TrainMerges}
		// A --session file, a test override, is not named in the record.
		if source.Issue != "" {
			r.Session.Source = &source
		}
	}
	var heads []string
	numbers := map[int]bool{}
	for _, row := range writerRows(r.Journal, until) {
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
	heads = append(heads, c.collectWriterPullHeads(ctx, r)...)
	merged, logins := intervalMerges(r, from, until, phases)
	heads = append(heads, merged...)
	r.Checks = map[string][]writerCheckRun{}
	for _, head := range heads {
		if _, read := r.Checks[head]; read || head == "" {
			continue
		}
		if r.Checks[head], err = c.writerBotRuns(ctx, o.repo, head, target); err != nil {
			return err
		}
	}
	if r.Permissions, err = c.writerPermissions(ctx, o.repo, logins); err != nil {
		return err
	}
	return c.get(ctx, fmt.Sprintf("/repos/%s/rulesets/%d", o.repo, target.RulesetID), &r.Ruleset)
}

func (c *apiClient) writerBotRuns(ctx context.Context, repo, head string, target writerTarget) ([]writerCheckRun, error) {
	path := "/repos/" + repo + "/commits/" + url.PathEscape(head) + "/check-runs"
	query := url.Values{"check_name": {target.Check}, "app_id": {strconv.FormatInt(target.AppID, 10)}, "filter": {"all"}}
	read, err := c.readListPages(ctx, listRead{key: "check_runs", limit: githubResultLimit}, path+"?"+query.Encode())
	if err != nil {
		return nil, err
	}
	if g := read.complete(); len(g) > 0 {
		if read.Total != nil && *read.Total > len(read.Rows) && *read.Total < githubResultLimit {
			return nil, fmt.Errorf("GitHub counts %d %s check runs of App %d at %s, but its list holds %d", *read.Total, target.Check, target.AppID, head, len(read.Rows))
		}
		return nil, fmt.Errorf("GitHub check runs at %s: %s %s", head, g[0].path, g[0].reason)
	}
	type githubCheck struct {
		ID          int64      `json:"id"`
		Name        string     `json:"name"`
		HeadSHA     string     `json:"head_sha"`
		Status      string     `json:"status"`
		Conclusion  *string    `json:"conclusion"`
		StartedAt   time.Time  `json:"started_at"`
		CompletedAt *time.Time `json:"completed_at"`
		App         struct {
			ID int64 `json:"id"`
		} `json:"app"`
	}
	rows, g := listRows[githubCheck](read, false)
	if len(g) > 0 {
		return nil, fmt.Errorf("GitHub check runs at %s: %s %s", head, g[0].path, g[0].reason)
	}
	runs := make([]writerCheckRun, 0, len(rows))
	for _, row := range rows {
		if row.HeadSHA != head {
			return nil, fmt.Errorf("GitHub check run %d at %s names head %q", row.ID, head, row.HeadSHA)
		}
		run := writerCheckRun{ID: row.ID, Name: row.Name, HeadSHA: row.HeadSHA, Status: row.Status, StartedAt: row.StartedAt, CompletedAt: row.CompletedAt, App: row.App}
		if row.Conclusion != nil {
			run.Conclusion = *row.Conclusion
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func (c *apiClient) closedSince(ctx context.Context, repo string, end time.Time) ([]writerPull, error) {
	path := "/repos/" + repo + "/pulls?state=closed&sort=updated&direction=desc"
	read, err := c.readListPages(ctx, listRead{stopAfterPage: func(page []json.RawMessage) bool {
		if len(page) == 0 {
			return false
		}
		var last writerPull
		return json.Unmarshal(page[len(page)-1], &last) == nil && last.UpdatedAt != nil && last.UpdatedAt.Before(end)
	}}, path)
	if err != nil {
		return nil, err
	}
	closed, err := listDecode[writerPull](read)
	if err != nil {
		return nil, err
	}
	pulls := []writerPull{}
	var newer time.Time
	for _, pull := range closed {
		if pull.UpdatedAt == nil || pull.CreatedAt == nil || pull.ClosedAt == nil {
			return nil, fmt.Errorf("GitHub's closed pull request #%d names no created_at, closed_at or updated_at", pull.Number)
		}
		if !newer.IsZero() && pull.UpdatedAt.After(newer) {
			return nil, fmt.Errorf("GitHub's closed pull requests are out of order at #%d", pull.Number)
		}
		newer = *pull.UpdatedAt
		if !pull.UpdatedAt.Before(end) {
			pulls = append(pulls, pull)
		}
	}
	return pulls, nil
}

func (c *apiClient) writerJournal(ctx context.Context, repo string, from, until time.Time) ([]writerJournalRow, error) {
	rows := []writerJournalRow{}
	at := map[int64]int{}
	for day := from.Truncate(24 * time.Hour); day.Before(until); day = day.AddDate(0, 0, 1) {
		source := "merge-bot journal on " + day.Format(time.DateOnly)
		raw, err := c.dispatchDayRaw(ctx, "journal", repo, day.Format(time.DateOnly))
		if err != nil {
			return nil, err
		}
		entries, g := readDispatchJournal(source, raw)
		if len(g) > 0 {
			return nil, fmt.Errorf("%s: %s %s", source, g[0].path, g[0].reason)
		}
		for _, entry := range entries {
			if entry.ID <= 0 || entry.IntendedAt.IsZero() || !slices.Contains(mergebot.MergeActions, entry.Action) {
				return nil, fmt.Errorf("%s: row %d has no ID, write time, or known action", source, entry.ID)
			}
			row := writerJournalRow{
				ID: entry.ID, Staging: entry.Staging, Action: entry.Action, MainBefore: entry.MainBefore,
				RefusedKind: entry.RefusedKind, RefusedReason: entry.RefusedReason, IntendedAt: entry.IntendedAt,
				PostedAt: entry.PostedAt, ConfirmedAt: entry.ConfirmedAt, RefusedAt: entry.RefusedAt, FailurePostedAt: entry.FailurePostedAt,
				Layers: make([]mergebot.MergeLayer, 0, len(entry.Layers)),
			}
			for _, layer := range entry.Layers {
				landed := time.Time{}
				if layer.LandedAt != nil {
					landed = *layer.LandedAt
				}
				row.Layers = append(row.Layers, mergebot.MergeLayer{Number: layer.Number, Head: layer.Head, Commit: layer.Commit, LandedAt: landed})
			}
			if i, seen := at[row.ID]; seen {
				rows[i] = row
				continue
			}
			at[row.ID] = len(rows)
			rows = append(rows, row)
		}
	}
	return rows, nil
}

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

func mergesAs(merges map[string][]writerPull, commit string) []writerPull {
	var pulls []writerPull
	for _, pull := range merges[commit] {
		if pull.MergedAt != nil && pull.MergeCommitSHA == commit {
			pulls = append(pulls, pull)
		}
	}
	return pulls
}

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

func walkMain(ctx context.Context, c *apiClient, repo string, history []mainCommit, from time.Time, r *writerRecord) error {
	r.Main, r.Merges, r.Activity, r.ForceBases = []mainCommit{}, map[string][]writerPull{}, []mainUpdate{}, map[string]string{}
	query := url.Values{"ref": {"refs/heads/" + r.Target.Branch}, "per_page": {"100"}}
	log := activityLog{c: c, next: "/repos/" + repo + "/activity?" + query.Encode()}
	arrival := map[string]mainUpdate{}
	floor := writerFloor(writerRows(r.Journal, r.Until), from)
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

func mergedRun(commits []string) int {
	run := 0
	for run < len(commits) && commits[run] != "" {
		run++
	}
	return run
}

func layerCommits(row writerJournalRow, byHead map[string]writerPull) []string {
	commits := make([]string, len(row.Layers))
	for i, layer := range row.Layers {
		commits[i] = layer.Commit
		if pull, merged := byHead[layer.Head]; commits[i] == "" && row.unsettled() && merged && pull.Number == layer.Number {
			commits[i] = pull.MergeCommitSHA
		}
	}
	return commits
}

func writerFloor(rows []writerJournalRow, start time.Time) time.Time {
	floor := start
	for _, row := range rows {
		if row.Action != mergebot.MergeDrained && row.IntendedAt.Before(floor) {
			floor = row.IntendedAt
		}
	}
	return floor
}

func writerRows(journal []writerJournalRow, end time.Time) []writerJournalRow {
	return slices.DeleteFunc(slices.Clone(journal), func(row writerJournalRow) bool { return !row.IntendedAt.Before(end) })
}

type writerDay struct {
	r                 *writerRecord
	target            writerTarget
	legacy            bool
	endLabel          string
	start, end, floor time.Time
	span              string
	walk              []mainCommit
	at                map[string]int
	tipIsGitHubMain   bool
	ix                writerIndex
	rows              []writerJournalRow
	commits           [][]string
	phases            []phaseChange
	phasesRead        bool
	squashes          map[string][]squashRef
}

type squashRef struct{ row, layer int }

func checkWriter(r *writerRecord, _ options) result {
	var out result
	target, err := r.writerTarget()
	if err != nil {
		out.unread("%v", err)
		return out
	}
	start, end, err := r.interval()
	if err != nil {
		out.unread("the writer's interval is unreadable: %v", err)
		return out
	}
	// endLabel names the span the run asked for: a --day run reports the day's end, whatever the
	// record also holds, and a --from/--until run reports the interval's end.
	endLabel := "interval's end"
	if r.Day != "" {
		endLabel = "day's end"
	}
	d := &writerDay{r: r, target: target, legacy: r.legacyDay(), start: start, end: end, span: spanName(start, end), endLabel: endLabel}
	d.rows = writerRows(r.Journal, end)
	if d.legacy {
		d.rows = r.Journal
	}
	switch {
	case r.ReadAt.Before(d.end):
		out.unread("the reading began at %s, before the %s", r.ReadAt.Format(time.RFC3339), d.endLabel)
		return out
	case r.Journal == nil:
		out.unread("the merge journal was not read")
		return out
	}
	for _, row := range d.rows {
		switch {
		case !d.legacy && (row.ID <= 0 || row.IntendedAt.IsZero() || !slices.Contains(mergebot.MergeActions, row.Action)):
			out.unread("journal row %d has no ID, write time, or known action", row.ID)
		case row.RefusedKind == "" && row.RefusedReason != "":
			out.unread("the journal row of %s records a refusal with no kind: %s", rowName(row), row.RefusedReason)
		case row.RefusedKind != "" && !slices.Contains(mergebot.RefusalKinds, row.RefusedKind):
			out.unread("the journal row of %s records refusal kind %q, which this check does not know", rowName(row), row.RefusedKind)
		}
	}
	if !d.readHistory(&out) {
		return out
	}
	if !d.legacy {
		d.readPhases(&out)
	}
	if d.phasesRead {
		d.checkTrainMerges(&out)
	}
	d.checkCommits(&out)
	d.checkRows(&out)
	d.checkStanding(&out)
	if r.Ruleset.ID == 0 || len(r.Ruleset.Rules) == 0 {
		out.unread("ruleset enumerated no rules")
	} else if !d.legacy && r.Ruleset.ID != d.target.RulesetID {
		out.unread("recorded ruleset %d differs from selected ruleset %d", r.Ruleset.ID, d.target.RulesetID)
	}
	checkBypassActors(&out, r.Ruleset)
	return out
}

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
		out.unread("%s's activity log was not read", d.target.Branch)
		return false
	}
	d.ix = indexRecord(r)
	d.floor = writerFloor(d.rows, d.start)
	boundary := -1
	for i, commit := range r.Main {
		if r.Merges[commit.SHA] == nil {
			out.unread("the pull request GitHub merged as %s, on %s's first-parent history, was not read", commit.SHA, r.MainRef)
			return false
		}
		if _, dated := d.ix.arrival[commit.SHA]; !dated {
			out.unread("no update of %s in its activity log brought %s, on %s's first-parent history", d.target.Branch, commit.SHA, r.MainRef)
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
		out.unread("whether %s's tip %s is on GitHub's %s %s was not read", r.MainRef, tip.SHA, d.target.Branch, r.GitHubMain)
		return false
	default:
		out.unread("%s's tip %s is not on GitHub's %s %s: GitHub compares them as %s; fetch %s or pass a ref of it", r.MainRef, tip.SHA, d.target.Branch, r.GitHubMain, r.TipCompare, d.target.Branch)
		return false
	}
	if at, _ := landing(d.ix.arrival, tip.SHA); !d.tipIsGitHubMain && at.Before(d.end) {
		out.unread("%s was not fetched past the %s: its tip %s landed at %s, and GitHub's %s is %s", r.MainRef, d.endLabel, tip.SHA, at.Format(time.RFC3339), d.target.Branch, r.GitHubMain)
		return false
	}
	d.commits = make([][]string, len(d.rows))
	d.squashes = map[string][]squashRef{}
	for k, row := range d.rows {
		d.commits[k] = layerCommits(row, d.ix.byHead)
		for j, commit := range d.commits[k] {
			if commit != "" {
				d.squashes[commit] = append(d.squashes[commit], squashRef{k, j})
			}
		}
	}
	return true
}

func (d *writerDay) checkCommits(out *result) {
	merged := 0
	for i := len(d.walk) - 2; i >= 0; i-- {
		commit := d.walk[i]
		landed, _ := landing(d.ix.arrival, commit.SHA)
		if !within(landed, d.start, d.end) {
			continue
		}
		merged++
		if pulls := mergesAs(d.r.Merges, commit.SHA); len(pulls) > 1 {
			out.unread("GitHub names %d merged pull requests for commit %s on %s", len(pulls), commit.SHA, d.target.Branch)
			continue
		}
		refs := d.squashes[commit.SHA]
		phase, known := d.phaseAt(out, commit.SHA, landed)
		switch {
		case len(refs) > 1 && !d.oneMerge(refs):
			out.fail("commit %s on %s is the squash commit of %d journal rows, not one", commit.SHA, d.target.Branch, len(refs))
		case len(refs) == 0 && d.legacy:
			out.fail("commit %s on %s (%s) has no journal row", commit.SHA, d.target.Branch, d.describeMerge(commit.SHA))
		// A legacy day record reads no ruleset history, so no commit of it has a known phase; it is
		// still judged against its journal, as it was before the interval form.
		case !d.legacy && !known:
		case len(refs) == 0:
			d.checkOutside(out, commit.SHA, phase)
		case !d.legacy && phase != phaseFromWrite:
			out.fail("commit %s on %s (%s) is a merge by the bot %s, when the bot merges nothing", commit.SHA, d.target.Branch, d.describeMerge(commit.SHA), phase)
		case d.rows[refs[0].row].mergedOutside():
			row := d.rows[refs[0].row]
			out.fail("commit %s on %s (#%d) is in a %s journal row the bot did not confirm as its merge: %s",
				commit.SHA, d.target.Branch, row.Layers[refs[0].layer].Number, row.Action, row.RefusedReason)
		}
	}
	if merged == 0 {
		out.unread("%s's first-parent history holds no commit %s", d.target.Branch, d.span)
	}
	out.summary = append(out.summary, fmt.Sprintf("%s: %d commits %s", d.target.Branch, merged, d.span))
}

func (d *writerDay) oneMerge(refs []squashRef) bool {
	k := slices.IndexFunc(refs, func(ref squashRef) bool { return d.rows[ref.row].ConfirmedAt != nil })
	if k < 0 {
		return false
	}
	confirmed := d.rows[refs[k].row]
	layer := confirmed.Layers[refs[k].layer]
	for i, ref := range refs {
		row := d.rows[ref.row]
		if i != k && (row.Action != mergebot.MergeFailurePosted || row.ConfirmedAt != nil || row.mergedOutside() || row.Staging != confirmed.Staging ||
			row.Layers[ref.layer].Number != layer.Number || row.Layers[ref.layer].Head != layer.Head) {
			return false
		}
	}
	return true
}

func (d *writerDay) countsAgain(k int) bool {
	if d.rows[k].ConfirmedAt == nil || len(d.commits[k]) == 0 {
		return false
	}
	for _, commit := range d.commits[k] {
		if refs := d.squashes[commit]; commit == "" || len(refs) < 2 || !d.oneMerge(refs) {
			return false
		}
	}
	return true
}

func mergeArrival(update mainUpdate) bool {
	return update.Type == "pr_merge" || update.Type == "merge_queue_merge"
}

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
		if d.countsAgain(k) {
			last = commits[len(commits)-1]
			continue
		}
		label := rowLabel(row)
		if row.MainBefore == "" {
			out.unread("the row of %s names no read of main", label)
			last = ""
			continue
		}
		if last != "" && !d.atOrAbove(row.MainBefore, last) {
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
			if d.checkLayer(out, row, prefix, i, commits[i], below) && row.unsettled() {
				out.unread("commit %s on %s is the merge of #%d at %s, whose journal row the bot has not confirmed", commits[i], d.target.Branch, row.Layers[i].Number, row.Layers[i].Head)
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

func rowName(row writerJournalRow) string {
	if len(row.Layers) == 0 {
		return "staging " + row.Staging
	}
	return rowLabel(row)
}

func second(at time.Time) time.Time { return at.UTC().Truncate(time.Second) }

func (d *writerDay) checkRead(out *result, row writerJournalRow, label string) {
	i, found := d.at[row.MainBefore]
	if !found {
		out.fail("the row of %s read %s at %s, a commit not on its first-parent history down to %s, the last commit that landed before %s",
			label, d.target.Branch, row.MainBefore, d.walk[len(d.walk)-1].SHA, d.floor.Format(time.RFC3339Nano))
		return
	}
	written := second(row.IntendedAt)
	if at, _ := landing(d.ix.arrival, row.MainBefore); at.After(written) {
		out.fail("the row of %s read main at %s, which reached main only at %s, after the row's write at %s", label, row.MainBefore, at.Format(time.RFC3339), row.IntendedAt.Format(time.RFC3339Nano))
	}
	for j := i - 1; j >= 0; j-- {
		next := d.walk[j]
		at, _ := landing(d.ix.arrival, next.SHA)
		if !at.Before(written) {
			break
		}
		if _, recorded := d.journalMerge(next.SHA); recorded {
			out.fail("the row of %s read main at %s, which main no longer held: %s replaced it at %s, before the row's write at %s", label, row.MainBefore, next.SHA, at.Format(time.RFC3339), row.IntendedAt.Format(time.RFC3339Nano))
			break
		}
	}
}

func (d *writerDay) journalMerge(sha string) (squashRef, bool) {
	refs := d.squashes[sha]
	i := slices.IndexFunc(refs, func(ref squashRef) bool { return !d.rows[ref.row].mergedOutside() })
	if i < 0 {
		return squashRef{}, false
	}
	return refs[i], true
}

// checkLayer judges one merged layer of a journal row. A bot merge is the merge its journal row
// records, at the head its group tested, with a success of the bot's check standing on that head:
// who GitHub names as the merger is not judged, since agents share the bot's App and a merge
// found done can be an agent's or an auto-merge within the known limit.
func (d *writerDay) checkLayer(out *result, row writerJournalRow, prefix string, i int, commit, below string) bool {
	layer := row.Layers[i]
	at, found := d.at[commit]
	switch {
	case !found && d.tipIsGitHubMain:
		out.fail("%s#%d's squash commit %s is not on %s's first-parent history down to %s", prefix, layer.Number, commit, d.target.Branch, d.walk[len(d.walk)-1].SHA)
		return false
	case !found:
		out.unread("%s holds %s only to %s: fetch it past #%d's merge %s", d.r.MainRef, d.target.Branch, d.walk[0].SHA, layer.Number, commit)
		return false
	}
	var parent string
	var parentOK bool
	if i == 0 {
		parent, parentOK = d.checkFirstParent(out, row, prefix, layer.Number, at)
	} else {
		parent, parentOK = checkParent(out, prefix, layer.Number, d.walk[at], below, belowLabel(row, i))
	}
	pulls := mergesAs(d.r.Merges, commit)
	k := slices.IndexFunc(pulls, func(p writerPull) bool { return p.Number == layer.Number })
	if k < 0 {
		out.fail("%sGitHub merged %s as %s, not as #%d", prefix, commit, d.describeMerge(commit), layer.Number)
		return false
	}
	pull := pulls[k]
	headOK := pull.Head.SHA == layer.Head
	if !headOK {
		out.fail("%s#%d merged at %s, not at %s, the head its group tested", prefix, layer.Number, pull.Head.SHA, layer.Head)
	}
	gate, gateOK := d.checkSuccess(out, row, pull)
	if gate != nil {
		kind, stack := "bot merge: ", ""
		if row.Action == mergebot.MergeFoundDone {
			kind = prefix
		}
		if len(row.Layers) > 1 {
			stack = fmt.Sprintf(", layer %d of %d of %s", i+1, len(row.Layers), rowLabel(row))
		}
		out.summary = append(out.summary, fmt.Sprintf("%s#%d at %s onto %s, merged %s, %s after its %s success (check run %d)%s",
			kind, layer.Number, pull.Head.SHA, parent, pull.MergedAt.UTC().Format(time.RFC3339), pull.MergedAt.Sub(gate.StartedAt), d.target.Check, gate.ID, stack))
	}
	return parentOK && headOK && gateOK
}

func belowLabel(row writerJournalRow, i int) string {
	if i == 0 {
		return "the commit its row read"
	}
	return fmt.Sprintf("#%d's squash commit, the layer below", row.Layers[i-1].Number)
}

func (d *writerDay) checkFirstParent(out *result, row writerJournalRow, prefix string, number, at int) (string, bool) {
	commit := d.walk[at]
	read, found := d.at[row.MainBefore]
	if !found || read <= at || len(commit.Parents) != 1 {
		return checkParent(out, prefix, number, commit, row.MainBefore, belowLabel(row, 0))
	}
	for j := at + 1; j < read; j++ {
		if ref, recorded := d.journalMerge(d.walk[j].SHA); recorded {
			out.fail("%s#%d's squash commit %s is on %s, which holds the bot's merge of #%d (%s) above %s, %s",
				prefix, number, commit.SHA, commit.Parents[0], d.rows[ref.row].Layers[ref.layer].Number, d.walk[j].SHA, row.MainBefore, belowLabel(row, 0))
			return commit.Parents[0], false
		}
	}
	return commit.Parents[0], true
}

func (d *writerDay) atOrAbove(sha, below string) bool {
	if sha == below {
		return true
	}
	i, found := d.at[sha]
	j, belowFound := d.at[below]
	return found && belowFound && i <= j
}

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

func (d *writerDay) ownRuns(head string) ([]writerCheckRun, bool) {
	runs := d.r.Checks[head]
	if runs == nil {
		return nil, false
	}
	var own []writerCheckRun
	seen := map[int64]bool{}
	for _, run := range runs {
		if run.Name == "" || run.App.ID <= 0 {
			return nil, false
		}
		if run.App.ID != d.target.AppID || run.Name != d.target.Check {
			continue
		}
		switch run.Status {
		case "completed", "queued", "in_progress", "requested", "waiting", "pending":
		default:
			return nil, false
		}
		if run.ID <= 0 || seen[run.ID] || run.StartedAt.IsZero() || run.HeadSHA != "" && run.HeadSHA != head {
			return nil, false
		}
		seen[run.ID] = true
		own = append(own, run)
	}
	slices.SortFunc(own, func(a, b writerCheckRun) int { return cmp.Compare(b.ID, a.ID) })
	return own, true
}

func (d *writerDay) checkSuccess(out *result, row writerJournalRow, pull writerPull) (*writerCheckRun, bool) {
	head := pull.Head.SHA
	runs, read := d.ownRuns(head)
	if !read {
		out.unread("%s check runs at #%d's merged head %s were not read", d.target.Check, pull.Number, head)
		return nil, false
	}
	i := slices.IndexFunc(runs, func(run writerCheckRun) bool { return !run.StartedAt.After(*pull.MergedAt) })
	if i < 0 {
		out.fail("#%d merged at %s with no %s check run of App %d posted before its merge", pull.Number, head, d.target.Check, d.target.AppID)
		return nil, false
	}
	gate, ok := runs[i], true
	merged := pull.MergedAt.UTC().Format(time.RFC3339)
	switch {
	case !gate.passed():
		out.fail("the %s run that let #%d merge (check run %d) is %s, not success", d.target.Check, pull.Number, gate.ID, gate.Conclusion)
		ok = false
	case gate.CompletedAt == nil || gate.CompletedAt.IsZero():
		out.unread("#%d's %s success (check run %d) has no completion time, so whether it completed by its merge at %s is unknown", pull.Number, d.target.Check, gate.ID, merged)
		ok = false
	case gate.CompletedAt.Before(gate.StartedAt):
		out.unread("#%d's %s success (check run %d) completed at %s, before it started at %s, so when it completed cannot be read", pull.Number, d.target.Check, gate.ID,
			gate.CompletedAt.UTC().Format(time.RFC3339), gate.StartedAt.UTC().Format(time.RFC3339))
		ok = false
	case gate.CompletedAt.After(*pull.MergedAt):
		out.fail("#%d's %s success (check run %d) completed at %s, after its merge at %s", pull.Number, d.target.Check, gate.ID, gate.CompletedAt.UTC().Format(time.RFC3339), merged)
		ok = false
	}
	if gate.StartedAt.Before(second(row.IntendedAt)) {
		out.fail("#%d's %s success (check run %d) was posted at %s, before its row read %s at %s", pull.Number, d.target.Check, gate.ID, gate.StartedAt.Format(time.RFC3339), d.target.Branch, row.IntendedAt.Format(time.RFC3339Nano))
		ok = false
	}
	if latest := runs[0]; !latest.passed() {
		out.fail("%s %s (check run %d, posted %s) replaced the success that let #%d merge at %s", d.target.Check, latest.Conclusion, latest.ID, latest.StartedAt.Format(time.RFC3339), pull.Number, head)
		ok = false
	}
	return &gate, ok
}

func (d *writerDay) checkStanding(out *result) {
	r := d.r
	if r.OpenPulls == nil {
		out.unread("open pull requests were not read")
	}
	if r.ClosedPulls == nil {
		out.unread("the pull requests closed since the %s were not read", d.endLabel)
	}
	type head struct {
		number int
		sha    string
	}
	var heads []head
	for pull, closed := range r.endpointPulls {
		sha, err := r.PullHistory[pull.Number].headAt(pull, d.end, closed)
		switch {
		case err != nil:
			out.unread("pull request #%d at the %s: %v", pull.Number, d.endLabel, err)
		case sha != "":
			heads = append(heads, head{pull.Number, sha})
		}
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
			out.unread("%s check runs at #%d's head %s were not read", d.target.Check, h.number, h.sha)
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
			out.fail("a %s %s from App %d (check run %d, posted %s) stands at the %s on #%d's head %s, which the bot is not merging%s",
				d.target.Check, runs[i].Conclusion, d.target.AppID, runs[i].ID, runs[i].StartedAt.Format(time.RFC3339), d.endLabel, h.number, h.sha, detail)
		}
	}
}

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
		commits := layerCommits(row, d.ix.byHead)
		switch {
		case row.ConfirmedAt != nil, !row.mergedOutside() && j < mergedRun(commits):
			return true, "", nil
		case row.unsettled():
			unknown = fmt.Sprintf("the journal has not settled the bot's merge of #%d at %s, on which %s success (check run %d) stands at the %s", row.Layers[j].Number, head, d.target.Check, runs[i].ID, d.endLabel)
		case row.gaveUp() != nil:
			if !row.gaveUp().Before(d.end) {
				return true, "", nil
			}
			gaveUp = row.gaveUp()
		case slices.ContainsFunc(runs[:i], func(run writerCheckRun) bool { return !run.passed() }):
			unknown = fmt.Sprintf("the journal does not show when the bot gave up #%d at %s, whose %s success (check run %d) stood at the %s", row.Layers[j].Number, head, d.target.Check, runs[i].ID, d.endLabel)
		}
	}
	return false, unknown, gaveUp
}

const repositoryAdminRole int64 = 5

func checkBypassActors(out *result, rules ruleset) {
	if rules.BypassActors == nil {
		out.unread("ruleset bypass_actors is unreadable")
		return
	}
	if len(rules.BypassActors) != 1 {
		out.fail("ruleset has %d bypass actors, not exactly one", len(rules.BypassActors))
	}
	for _, actor := range rules.BypassActors {
		if actor.ActorType == "RepositoryRole" && actor.ActorID != nil && *actor.ActorID == repositoryAdminRole && actor.BypassMode == "always" {
			continue
		}
		id := "with no id"
		if actor.ActorID != nil {
			id = fmt.Sprint(*actor.ActorID)
		}
		out.fail("ruleset bypass actor %s %s in mode %q is not RepositoryRole %d in mode %q", actor.ActorType, id, actor.BypassMode, repositoryAdminRole, "always")
	}
}
