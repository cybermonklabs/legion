package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"
)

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
	case o.day != "" && (o.from != "" || o.until != ""):
		return time.Time{}, time.Time{}, errors.New("writer takes --day or --from and --until, not both")
	case o.day != "":
		day, err := time.Parse(time.DateOnly, o.day)
		if err != nil {
			return time.Time{}, time.Time{}, errors.New("--day must be YYYY-MM-DD")
		}
		return day, day.AddDate(0, 0, 1), nil
	case o.from == "" || o.until == "":
		return time.Time{}, time.Time{}, errors.New("writer requires --day YYYY-MM-DD, or --from and --until in RFC 3339")
	}
	from, err := time.Parse(time.RFC3339, o.from)
	if err != nil {
		return time.Time{}, time.Time{}, errors.New("--from must be RFC 3339")
	}
	until, err := time.Parse(time.RFC3339, o.until)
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

func appBotUser(login string) bool { return strings.HasSuffix(login, "[bot]") }

func mergeOf(update mainUpdate, merges map[string][]writerPull, commit string) (*writerPull, *runActor) {
	if pulls := mergesAs(merges, commit); mergeArrival(update) && len(pulls) == 1 {
		return &pulls[0], pulls[0].MergedBy
	}
	return nil, update.Actor
}

// intervalMerges names what a live read needs to judge the interval's commits from the cutover's
// write (or where the phase is not known): the head of each pull request merged then, whose bot
// check runs decide whether it merged within the known limit, and the login of each person who
// made a commit then, whose permission decides whether it went through the admin bypass.
func intervalMerges(r *writerRecord, from, until time.Time, phases []phaseChange) (heads, logins []string) {
	arrival := arrivals(r.Main, r.Activity, r.ForceBases)
	for _, commit := range r.Main {
		landed, arrived := landing(arrival, commit.SHA)
		if !arrived || !within(landed, from, until) {
			continue
		}
		if phase, known := phaseIn(phases, landed); known && phase != phaseFromWrite {
			continue
		}
		pull, actor := mergeOf(arrival[commit.SHA], r.Merges, commit.SHA)
		if pull != nil && !slices.Contains(heads, pull.Head.SHA) {
			heads = append(heads, pull.Head.SHA)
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

func (c *apiClient) writerRulesetHistory(ctx context.Context, repo string, rulesetID int64, until time.Time) ([]writerRulesetVersion, error) {
	path := fmt.Sprintf("/repos/%s/rulesets/%d/history", repo, rulesetID)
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
			return nil, fmt.Errorf("version %d of ruleset %d: detail does not match its history entry", version.VersionID, rulesetID)
		}
		versions[i].State = read.State
	}
	return versions, nil
}

func (c *apiClient) writerPermissions(ctx context.Context, repo string, logins []string) (map[string]string, error) {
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

func requiresMergeBot(version writerRulesetVersion, repo string, target writerTarget) (bool, error) {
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
	on, err := state.onBranch(repo, target.Branch)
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
			required = required || check.Context == target.Check && check.IntegrationID != nil && *check.IntegrationID == target.AppID
		}
	}
	return on && required, nil
}

func phasesOf(history []writerRulesetVersion, repo string, target writerTarget, end time.Time) ([]phaseChange, error) {
	versions := slices.Clone(history)
	seen := map[int64]bool{}
	for _, version := range versions {
		if version.VersionID <= 0 || version.UpdatedAt.IsZero() || seen[version.VersionID] {
			return nil, fmt.Errorf("ruleset %d's history has an unreadable or repeated version %d", target.RulesetID, version.VersionID)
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
		required, err := requiresMergeBot(version, repo, target)
		if err != nil {
			return nil, fmt.Errorf("version %d of ruleset %d: %w", version.VersionID, target.RulesetID, err)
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
		out.unread("ruleset %d's version history was not read", d.target.RulesetID)
		return
	}
	phases, err := phasesOf(d.r.RulesetHistory, d.r.Repo, d.target, d.end)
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
		out.unread("ruleset %d's history holds no version from before %s, when %s landed", d.target.RulesetID, landed.Format(time.RFC3339), commit)
	}
	return phase, known
}

// checkOutside judges a commit that no journal row holds. Before the cutover's write and after a
// rollback, the rules decide and it is listed. From the write, it is a human admin's merge or push
// through the bypass, or a pull request's merge within the known limit, whoever merged it; else it
// fails. Only an admin's commit needs its actor: a merge within the known limit needs no one's.
func (d *writerDay) checkOutside(out *result, commit string, phase writerPhase) {
	pull, actor := mergeOf(d.ix.arrival[commit], d.r.Merges, commit)
	kind := "push"
	if mergeArrival(d.ix.arrival[commit]) {
		kind = "merge"
	}
	what := d.describeMerge(commit)
	admin := actor != nil && !appBotUser(actor.Login) && d.r.Permissions[actor.Login] == "admin"
	if phase != phaseFromWrite {
		label := kind + " that " + d.target.Branch + "'s rules allowed"
		if admin {
			label = "admin's " + kind
		}
		out.summary = append(out.summary, fmt.Sprintf("%s, %s: commit %s (%s)", label, phase, commit, what))
		return
	}
	if admin {
		out.summary = append(out.summary, fmt.Sprintf("admin's %s, %s: commit %s (%s)", kind, phase, commit, what))
		return
	}
	permissionUnread := actor != nil && actor.Login != "" && !appBotUser(actor.Login) && d.r.Permissions[actor.Login] == ""
	unreadPermission := func() {
		out.unread("the repository permission of %s, who made commit %s on %s, was not read", actor.Login, commit, d.target.Branch)
	}
	if pull != nil {
		listed, unknown, fault := d.knownLimit(commit, *pull, what)
		switch {
		case listed != "":
			out.summary = append(out.summary, listed)
		case permissionUnread:
			unreadPermission()
		case unknown != "":
			out.unread("%s", unknown)
		default:
			out.fail("%s", fault)
		}
		return
	}
	switch {
	case actor == nil || actor.Login == "":
		out.unread("who made commit %s on %s was not read", commit, d.target.Branch)
		return
	case permissionUnread:
		unreadPermission()
		return
	}
	who := actor.Login
	if !appBotUser(actor.Login) {
		who = fmt.Sprintf("%s (%s permission)", actor.Login, d.r.Permissions[actor.Login])
	}
	out.fail("commit %s on %s (%s) has no journal row, and from the cutover's write a %s by %s is neither a merge within the known limit nor an admin's through the bypass", commit, d.target.Branch, what, kind, who)
}

// knownLimit judges a pull request's merge with no journal row from the cutover's write: it is
// within the known limit where it is one squash commit with one parent of a head on which a success
// of the bot's check from its App stood when the branch took it. It returns the line that lists
// such a merge, or what could not be read, or the fault.
func (d *writerDay) knownLimit(commit string, pull writerPull, what string) (listed, unknown, fault string) {
	if parents := len(d.walk[d.at[commit]].Parents); parents != 1 {
		return "", "", fmt.Sprintf("commit %s on %s (%s) has no journal row and %d parents: from the cutover's write a merge within the known limit is one squash commit with one parent", commit, d.target.Branch, what, parents)
	}
	runs, read := d.ownRuns(pull.Head.SHA)
	if !read {
		return "", fmt.Sprintf("%s check runs at #%d's merged head %s were not read", d.target.Check, pull.Number, pull.Head.SHA), ""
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
			return "", fmt.Sprintf("%s check run %d on #%d's merged head %s has unreadable completion evidence", d.target.Check, run.ID, pull.Number, pull.Head.SHA), ""
		case stood && run.Status == "completed":
			return fmt.Sprintf("within the known limit, %s: commit %s (%s), under %s success (check run %d, posted %s)",
				phaseFromWrite, commit, what, d.target.Check, run.ID, run.StartedAt.UTC().Format(time.RFC3339)), "", ""
		}
	}
	return "", "", fmt.Sprintf("commit %s on %s (%s) has no journal row, and no %s success of App %d stood on #%d's head %s when it merged: %s took it at %s",
		commit, d.target.Branch, what, d.target.Check, d.target.AppID, pull.Number, pull.Head.SHA, d.target.Branch, took.Format(time.RFC3339))
}

// checkTrainMerges judges the times of the train's merges that the merge-bot session's record gives
// for each UTC day, from the train's own log: none may be from the cutover's write until a way
// back. Each day of the span that reaches the write needs the record's times for it; a day wholly
// before the write, or after a rollback, needs none. A day the record gives as null or as anything
// but a list of times is unreadable.
func (d *writerDay) checkTrainMerges(out *result) {
	var raw map[string]json.RawMessage
	if d.r.Session != nil {
		raw = d.r.Session.TrainMerges
	}
	given := map[string][]time.Time{}
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		var times []time.Time
		if err := json.Unmarshal(raw[key], &times); err != nil || times == nil {
			var compact bytes.Buffer
			text := strings.TrimSpace(string(raw[key]))
			if json.Compact(&compact, raw[key]) == nil {
				text = compact.String()
			}
			out.unread("the merge-bot session's record gives %s for the train's merges on %s, not a list of times", text, key)
			continue
		}
		given[key] = times
		day, err := time.Parse(time.DateOnly, key)
		if err != nil {
			out.unread("the merge-bot session's record gives the train's merges under %q, which is no UTC day YYYY-MM-DD", key)
			continue
		}
		for _, at := range times {
			if !utcDay(at).Equal(day) {
				out.unread("the merge-bot session's record lists a merge of the train at %s under %s, another day", at.UTC().Format(time.RFC3339), key)
			}
		}
	}
	for day := utcDay(d.start); day.Before(d.end); day = day.AddDate(0, 0, 1) {
		key := day.Format(time.DateOnly)
		if _, present := raw[key]; present {
			if _, readable := given[key]; !readable {
				continue
			}
		}
		times, ok := given[key]
		if !ok {
			from, until := day, day.AddDate(0, 0, 1)
			if d.start.After(from) {
				from = d.start
			}
			if d.end.Before(until) {
				until = d.end
			}
			switch {
			case !reachesFromWrite(d.phases, from, until):
			case d.r.Session == nil:
				out.unread("the merge-bot session's record was not read, so the train's merges on %s, a day from the cutover's write, are unknown", key)
			default:
				out.unread("the merge-bot session's record gives no times of the train's merges on %s, a day from the cutover's write", key)
			}
			continue
		}
		var listed []string
		for _, at := range slices.SortedFunc(slices.Values(times), time.Time.Compare) {
			stamp := at.UTC().Format(time.RFC3339)
			if !utcDay(at).Equal(day) {
				continue
			}
			if !within(at, d.start, d.end) {
				listed = append(listed, stamp+", outside the span")
				continue
			}
			phase, known := phaseIn(d.phases, at)
			switch {
			case !known:
				out.unread("ruleset %d's history holds no version from before %s, when the train merged", d.target.RulesetID, stamp)
				listed = append(listed, stamp+", in no phase the ruleset's history gives")
				continue
			case phase == phaseFromWrite:
				out.fail("the merge-bot session's record gives a merge of the train at %s, %s: between the cutover and a way back the train merges nothing", stamp, phase)
			}
			listed = append(listed, stamp+", "+phase.String())
		}
		if len(listed) == 0 {
			listed = []string{"none"}
		}
		out.summary = append(out.summary, fmt.Sprintf("the train's merges on %s, from the merge-bot session's record: %s", key, strings.Join(listed, "; ")))
	}
}

// reachesFromWrite reports whether any instant from from until until falls in a phase from the
// cutover's write. phases are in time order, each holding until the next.
func reachesFromWrite(phases []phaseChange, from, until time.Time) bool {
	for i, change := range phases {
		if change.phase == phaseFromWrite && change.at.Before(until) && (i+1 == len(phases) || phases[i+1].at.After(from)) {
			return true
		}
	}
	return false
}
