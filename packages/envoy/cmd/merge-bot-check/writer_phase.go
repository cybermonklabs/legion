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

func intervalMerges(r *writerRecord, from, until time.Time, phases []phaseChange, target writerTarget) (heads, logins []string) {
	arrival := arrivals(r.Main, r.Activity, r.ForceBases)
	for _, commit := range r.Main {
		landed, arrived := landing(arrival, commit.SHA)
		if !arrived || !within(landed, from, until) {
			continue
		}
		pull, actor := mergeOf(arrival[commit.SHA], r.Merges, commit.SHA)
		if pull != nil && target.isBot(pull.MergedBy) {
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
	switch {
	case pull != nil && d.target.isBot(pull.MergedBy):
		d.checkKnownLimit(out, commit, *pull, what)
		return
	case actor == nil || actor.Login == "":
		out.unread("who made commit %s on %s was not read", commit, d.target.Branch)
		return
	case admin:
		out.summary = append(out.summary, fmt.Sprintf("admin's %s, %s: commit %s (%s)", kind, phase, commit, what))
		return
	}
	who := actor.Login
	if !appBotUser(actor.Login) {
		permission := d.r.Permissions[actor.Login]
		if permission == "" {
			out.unread("the repository permission of %s, who made commit %s on %s, was not read", actor.Login, commit, d.target.Branch)
			return
		}
		who = fmt.Sprintf("%s (%s permission)", actor.Login, permission)
	}
	out.fail("commit %s on %s (%s) has no journal row, and from the cutover's write a %s by %s is neither App %d's merge within the known limit nor an admin's through the bypass", commit, d.target.Branch, what, kind, who, d.target.AppID)
}

func (d *writerDay) checkKnownLimit(out *result, commit string, pull writerPull, what string) {
	runs, read := d.ownRuns(pull.Head.SHA)
	if !read {
		out.unread("%s check runs at #%d's merged head %s were not read", d.target.Check, pull.Number, pull.Head.SHA)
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
			out.unread("%s check run %d on #%d's merged head %s has unreadable completion evidence", d.target.Check, run.ID, pull.Number, pull.Head.SHA)
			return
		case stood && run.Status == "completed":
			out.summary = append(out.summary, fmt.Sprintf("within the known limit, %s: commit %s (%s), under %s success (check run %d, posted %s)",
				phaseFromWrite, commit, what, d.target.Check, run.ID, run.StartedAt.UTC().Format(time.RFC3339)))
			return
		}
	}
	out.fail("commit %s on %s (%s) has no journal row, and no %s success of App %d stood on #%d's head %s when it merged: %s took it at %s",
		commit, d.target.Branch, what, d.target.Check, d.target.AppID, pull.Number, pull.Head.SHA, d.target.Branch, took.Format(time.RFC3339))
}
