package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/checknames"
)

const writerDescription = "Checks who merged into main over an interval, by the phase of the cutover, against the merge bot's journal.\n" +
	"The interval is --from until --until (RFC 3339), or the UTC day --day. A commit lands on main when the update of main that brought it happened, as main's activity log records it (a force push brings the commits above the merge base of its before and after, from GitHub's compare); never by its committer date or its pull request's merged_at, which GitHub stamps up to a second later. Each commit on main's first-parent history that landed in the interval takes its phase from ruleset 12331919's version history at its landing: from the cutover's write while the version then in force applies to main, is active and requires merge-bot from App 5341240, after a rollback of the cutover once a later version does not, and before the cutover's write while none has. A rollback before the cutover's write writes nothing, so its interval reads as before the write. GitHub stamps whole seconds, so a commit that landed in the second of a version's write is judged from the cutover's write where the version in force before that second or a version written in it is the cutover's. A history with no version from before a commit's landing, or a version missing its rules, conditions, enforcement or required-check parameters, is UNKNOWN.\n" +
	"From the cutover's write, each commit is a bot merge or a merge found done (a layer of a row of the journal, judged by the journal's rules below whoever merged it), an admin's merge or push through the bypass, or a merge within the known limit. A commit no row names passes as an admin's where its actor holds admin permission on the repository (an App's bot user never does), and as within the known limit where legion-implementer[bot] merged it and the newest merge-bot run of App 5341240 started by the update of main completed successfully by that update. A pending replacement fails the check and unreadable timing gives UNKNOWN. Before the cutover's write and after a rollback, a commit a row names is a merge by the bot and fails, and every other commit passes.\n" +
	"The journal's rules: the journal lists each row the bot wrote, posted or confirmed on a UTC day of the interval, each row a layer of which landed on such a day, and each unit row open at such a day's start; a row written at or after the interval's end is left out. A row's layer is merged by legion-implementer[bot] at the head its group tested; a row's first layer is one commit on the commit the row read on main, which main held at the row's write, and each later layer one commit on the layer below; the next row read the commit the last merge made, unless the journal shows a stop (a row that confirmed no merge, or a drain) between them. A row's merged layers are a run from its lowest layer: a confirmed row's, and the run of a row whose failure the bot posted or whose merge GitHub refused, which count as the bot's merges unless its refused_kind says the merge was outside its landing. The newest merge-bot check run of App 5341240 posted at each merged head before its merge is a success posted no earlier than the row's write, and it still stands. At the interval's end no merge-bot run of App 5341240 that GitHub lets through (success, neutral, skipped) stands on the head of a pull request open then, or a head the journal names, that the bot was not merging; the bot stops merging a head when it records its refusal (refused_at) or its failure post (failure_posted_at). A merge or a standing success that only a journal row not yet settled explains, one on a row whose give-up time the journal does not hold and whose success was replaced after the interval's end, or a refusal with no refused_kind or an unknown one, is UNKNOWN. The ruleset's bypass list passes required-set's rule: exactly one entry, RepositoryRole 5 in mode always.\n" +
	"The report lists each merge found done with its head, its parent and the time from its success to the merge, and, with its actor and phase, each admin's merge or push, each merge within the known limit, and each other merge or push before the cutover's write or after a rollback.\n" +
	"Evidence: the journal of each UTC day the interval touches; --main-ref's first-parent history in the checkout, fetched past the interval's end, with GitHub's main after it and, where they differ, GitHub's compare of the two; down that history, each commit's merged pull request with its merged_by, main's activity log and GitHub's compare of each force push in it, to the first commit that landed before the interval and every row's write, or to the first the log read to its end cannot date; every open pull request, and the closed ones, newest update first, back to the first updated before the interval's end. The timeline of a pull request updated since the endpoint establishes whether it was open then. An open pull request whose head could have changed needs head ref activity establishing its earlier head, or the result is UNKNOWN. The checker also reads the merge-bot check runs of App 5341240 at each judged head and at the head of each pull request legion-implementer[bot] merged in the interval, a list whose length differs from its total_count being UNKNOWN; ruleset 12331919's version history (GET /repos/{repo}/rulesets/12331919/history) and each version written before the interval's end; the repository permission (GET /repos/{repo}/collaborators/{login}/permission) of each actor of a commit in the interval that is not an App's bot user and did not land before the cutover's write or after a rollback, where a permission cannot change the verdict; and ruleset 12331919, read last."

type writerPhase int

const (
	phaseBeforeWrite writerPhase = iota
	phaseFromWrite
	phaseRolledBack
)

func (p writerPhase) String() string {
	switch p {
	case phaseFromWrite:
		return "from the cutover's write"
	case phaseRolledBack:
		return "after a rollback of the cutover"
	}
	return "before the cutover's write"
}

type phaseChange struct {
	at    time.Time
	phase writerPhase
}

func writerSpan(o options) (time.Time, time.Time, error) {
	switch {
	case o.day != "" && (o.from != "" || o.intervalUntil != ""):
		return time.Time{}, time.Time{}, errors.New("writer takes --day or --from and --until, not both")
	case o.day != "":
		day, err := time.Parse(time.DateOnly, o.day)
		if err != nil {
			return time.Time{}, time.Time{}, errors.New("--day must be YYYY-MM-DD")
		}
		return day, day.AddDate(0, 0, 1), nil
	case o.from == "" || o.intervalUntil == "":
		return time.Time{}, time.Time{}, errors.New("writer requires --day YYYY-MM-DD, or --from and --until in RFC 3339")
	}
	from, err := time.Parse(time.RFC3339, o.from)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("--from must be RFC 3339")
	}
	until, err := time.Parse(time.RFC3339, o.intervalUntil)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("--until must be RFC 3339")
	}
	if !from.Before(until) {
		return time.Time{}, time.Time{}, errors.New("--until must come after --from")
	}
	return from.UTC(), until.UTC(), nil
}

func (r *writerRecord) interval() (time.Time, time.Time, error) {
	if r.From.IsZero() && r.Until.IsZero() {
		day, err := time.Parse(time.DateOnly, r.Day)
		if err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("the record names no interval, and its day %q is no date", r.Day)
		}
		return day, day.AddDate(0, 0, 1), nil
	}
	if !r.From.Before(r.Until) {
		return time.Time{}, time.Time{}, fmt.Errorf("its from %s is not before its until %s", r.From.Format(time.RFC3339), r.Until.Format(time.RFC3339))
	}
	return r.From.UTC(), r.Until.UTC(), nil
}

func spanName(from, until time.Time) string {
	if from.Equal(from.Truncate(24*time.Hour)) && until.Equal(from.AddDate(0, 0, 1)) {
		return "on " + from.Format(time.DateOnly)
	}
	return "from " + from.Format(time.RFC3339Nano) + " until " + until.Format(time.RFC3339Nano)
}

func isLegionBot(actor *runActor) bool { return actor != nil && *actor == stagingBot }

func appBotUser(login string) bool { return strings.HasSuffix(login, "[bot]") }

func mergeOf(update mainUpdate, merges map[string][]writerPull, commit string) (*writerPull, *runActor) {
	if pulls := mergesAs(merges, commit); mergeArrival(update) && len(pulls) == 1 {
		return &pulls[0], pulls[0].MergedBy
	}
	return nil, update.Actor
}

func intervalMerges(r *writerRecord, from, until time.Time, phases []phaseChange) (heads, logins []string) {
	arrival := arrivals(r.Main, r.Activity, r.ForceBases)
	for _, commit := range r.Main {
		landed, arrived := landing(arrival, commit.SHA)
		if !arrived || !within(landed, from, until) {
			continue
		}
		pull, actor := mergeOf(arrival[commit.SHA], r.Merges, commit.SHA)
		if pull != nil && isLegionBot(pull.MergedBy) {
			heads = append(heads, pull.Head.SHA)
		}
		if phase, known := phaseIn(phases, landed); known && phase != phaseFromWrite {
			continue
		}
		if actor != nil && actor.Login != "" && !appBotUser(actor.Login) && !slices.Contains(logins, actor.Login) {
			logins = append(logins, actor.Login)
		}
	}
	return heads, logins
}

type writerRulesetVersion struct {
	VersionID int64           `json:"version_id"`
	UpdatedAt time.Time       `json:"updated_at"`
	State     json.RawMessage `json:"state,omitempty"`
}

func (c *apiClient) rulesetHistory(ctx context.Context, repo string, until time.Time) ([]writerRulesetVersion, error) {
	path := fmt.Sprintf("/repos/%s/rulesets/%d/history", repo, cutoverRulesetID)
	list, err := c.readListPages(ctx, listRead{}, path)
	if err != nil {
		return nil, err
	}
	versions, g := listRows[writerRulesetVersion](list, false)
	if len(g) > 0 {
		return nil, fmt.Errorf("GitHub %s: %s %s", path, g[0].path, g[0].reason)
	}
	for i, version := range versions {
		if !version.UpdatedAt.Before(until) {
			continue
		}
		var read writerRulesetVersion
		if err := c.get(ctx, fmt.Sprintf("%s/%d", path, version.VersionID), &read); err != nil {
			return nil, err
		}
		if read.VersionID != version.VersionID || !read.UpdatedAt.Equal(version.UpdatedAt) {
			return nil, fmt.Errorf("version %d of ruleset %d: detail does not match its history entry", version.VersionID, cutoverRulesetID)
		}
		versions[i].State = read.State
	}
	return versions, nil
}

func (c *apiClient) permissions(ctx context.Context, repo string, logins []string) (map[string]string, error) {
	permissions := map[string]string{}
	for _, login := range logins {
		var answer struct {
			Permission string `json:"permission"`
		}
		if err := c.get(ctx, "/repos/"+repo+"/collaborators/"+url.PathEscape(login)+"/permission", &answer); err != nil {
			return nil, err
		}
		permissions[login] = answer.Permission
	}
	return permissions, nil
}

func requiresMergeBot(version writerRulesetVersion, repo string) (bool, error) {
	raw, err := json.Marshal(version)
	if err != nil {
		return false, err
	}
	read, g := decodeStrict[rulesetVersionRow]("ruleset history", raw, false)
	switch {
	case read.State == nil:
		return false, errors.New("its state was not read")
	case read.State.Rules == nil:
		return false, errors.New("its state holds no rules")
	case len(g) > 0:
		return false, fmt.Errorf("%s %s", g[0].path, g[0].reason)
	}
	if read.State.Target == "" {
		return false, errors.New("its state names no target")
	}
	conditions, g := decodeStrict[rulesetConditions]("ruleset conditions", read.State.Conditions, false)
	if len(g) > 0 {
		return false, fmt.Errorf("state.conditions: %s %s", g[0].path, g[0].reason)
	}
	state := rulesetState{Target: read.State.Target, Enforcement: read.State.Enforcement, Conditions: conditions}
	on, err := state.onMain(repo)
	if err != nil {
		return false, err
	}
	required := false
	for _, raw := range read.State.Rules {
		rule, g := decodeStrict[struct {
			Type string `json:"type"`
		}]("ruleset rule", raw, false)
		if len(g) > 0 || rule.Type == "" {
			return false, errors.New("its state holds a rule with unreadable type")
		}
		if rule.Type != "required_status_checks" {
			continue
		}
		status, g := decodeStrict[struct {
			Parameters struct {
				Checks []requiredCheck `json:"required_status_checks"`
			} `json:"parameters"`
		}]("required_status_checks rule", raw, false)
		if len(g) > 0 {
			return false, fmt.Errorf("required_status_checks rule: %s %s", g[0].path, g[0].reason)
		}
		for _, check := range status.Parameters.Checks {
			if check.Context == "" {
				return false, errors.New("required_status_checks rule names no context for a check")
			}
			required = required || check.Context == checknames.MergeBotCheck && check.IntegrationID != nil && *check.IntegrationID == legionAppID
		}
	}
	return on && required, nil
}

func phasesOf(history []writerRulesetVersion, repo string, end time.Time) ([]phaseChange, error) {
	versions := slices.Clone(history)
	seen := map[int64]bool{}
	for _, version := range versions {
		if version.VersionID <= 0 || version.UpdatedAt.IsZero() || seen[version.VersionID] {
			return nil, fmt.Errorf("ruleset %d's history has an unreadable or repeated version %d", cutoverRulesetID, version.VersionID)
		}
		seen[version.VersionID] = true
	}
	slices.SortStableFunc(versions, func(a, b writerRulesetVersion) int {
		return cmp.Or(a.UpdatedAt.Compare(b.UpdatedAt), cmp.Compare(a.VersionID, b.VersionID))
	})
	var phases []phaseChange
	wrote := false
	for _, version := range versions {
		if !version.UpdatedAt.Before(end) {
			break
		}
		required, err := requiresMergeBot(version, repo)
		if err != nil {
			return nil, fmt.Errorf("version %d of ruleset %d: %w", version.VersionID, cutoverRulesetID, err)
		}
		wrote = wrote || required
		phase := phaseBeforeWrite
		switch {
		case required:
			phase = phaseFromWrite
		case wrote:
			phase = phaseRolledBack
		}
		phases = append(phases, phaseChange{version.UpdatedAt, phase})
	}
	return phases, nil
}

func phaseIn(phases []phaseChange, landed time.Time) (writerPhase, bool) {
	s := second(landed)
	var held []writerPhase
	for _, change := range phases {
		switch at := second(change.at); {
		case at.Before(s):
			held = []writerPhase{change.phase}
		case at.Equal(s):
			held = append(held, change.phase)
		}
	}
	switch {
	case len(held) == 0:
		return 0, false
	case slices.Contains(held, phaseFromWrite):
		return phaseFromWrite, true
	}
	return held[len(held)-1], true
}

func (d *writerDay) readPhases(out *result) {
	if d.r.RulesetHistory == nil {
		out.unread("ruleset %d's version history was not read", cutoverRulesetID)
		return
	}
	phases, err := phasesOf(d.r.RulesetHistory, d.r.Repo, d.end)
	if err != nil {
		out.unread("%v", err)
		return
	}
	d.phases, d.phasesRead = phases, true
}

func (d *writerDay) phaseAt(out *result, commit string, landed time.Time) (writerPhase, bool) {
	if !d.phasesRead {
		return 0, false
	}
	phase, known := phaseIn(d.phases, landed)
	if !known {
		out.unread("ruleset %d's history holds no version from before %s, when %s landed", cutoverRulesetID, landed.Format(time.RFC3339), commit)
	}
	return phase, known
}

func (d *writerDay) checkOutside(out *result, commit string, phase writerPhase) {
	pull, actor := mergeOf(d.ix.arrival[commit], d.r.Merges, commit)
	kind := "push"
	if mergeArrival(d.ix.arrival[commit]) {
		kind = "merge"
	}
	what := d.describeMerge(commit)
	admin := actor != nil && !appBotUser(actor.Login) && d.r.Permissions[actor.Login] == "admin"
	if phase != phaseFromWrite {
		label := kind + " that main's rules allowed"
		if admin {
			label = "admin's " + kind
		}
		out.summary = append(out.summary, fmt.Sprintf("%s, %s: commit %s (%s)", label, phase, commit, what))
		return
	}
	switch {
	case pull != nil && isLegionBot(pull.MergedBy):
		d.checkKnownLimit(out, commit, *pull, what)
		return
	case actor == nil || actor.Login == "":
		out.unread("who made commit %s on main was not read", commit)
		return
	case admin:
		out.summary = append(out.summary, fmt.Sprintf("admin's %s, %s: commit %s (%s)", kind, phase, commit, what))
		return
	}
	who := actor.Login
	if !appBotUser(actor.Login) {
		permission := d.r.Permissions[actor.Login]
		if permission == "" {
			out.unread("the repository permission of %s, who made commit %s on main, was not read", actor.Login, commit)
			return
		}
		who = fmt.Sprintf("%s (%s permission)", actor.Login, permission)
	}
	out.fail("commit %s on main (%s) has no journal row, and from the cutover's write a %s by %s is neither App 5341240's merge within the known limit nor an admin's through the bypass", commit, what, kind, who)
}

func (d *writerDay) checkKnownLimit(out *result, commit string, pull writerPull, what string) {
	runs, read := d.ownRuns(pull.Head.SHA)
	if !read {
		out.unread("merge-bot check runs at #%d's merged head %s were not read", pull.Number, pull.Head.SHA)
		return
	}
	took, _ := landing(d.ix.arrival, commit)
	started := make([]judgedRun, 0, len(runs))
	for _, run := range runs {
		if !run.StartedAt.After(took) {
			started = append(started, judgedRun{ID: run.ID, Conclusion: run.Conclusion, StartedAt: run.StartedAt, CompletedAt: run.CompletedAt})
		}
	}
	if len(started) > 0 {
		newest, stood, g := standingRun("checks", pull.Head.SHA, started, took)
		i := slices.IndexFunc(runs, func(run writerCheckRun) bool { return run.ID == newest.ID })
		run := runs[i]
		switch {
		case len(g) > 0 || run.Status == "completed" && (run.Conclusion == "" || run.CompletedAt == nil || run.CompletedAt.Before(run.StartedAt)):
			out.unread("merge-bot check run %d on #%d's merged head %s has unreadable completion evidence", run.ID, pull.Number, pull.Head.SHA)
			return
		case stood && run.Status == "completed":
			out.summary = append(out.summary, fmt.Sprintf("within the known limit, %s: commit %s (%s), under merge-bot success (check run %d, posted %s)",
				phaseFromWrite, commit, what, run.ID, run.StartedAt.UTC().Format(time.RFC3339)))
			return
		}
	}
	out.fail("commit %s on main (%s) has no journal row, and no merge-bot success of App 5341240 stood on #%d's head %s when it merged: main took it at %s",
		commit, what, pull.Number, pull.Head.SHA, took.Format(time.RFC3339))
}
