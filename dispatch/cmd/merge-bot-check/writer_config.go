package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
)

const writerDescription = `Checks the selected branch's first-parent history over --from until --until (RFC 3339), or over the UTC calendar day --day. Use a checkout fetched past the interval's end. An interval includes its start and excludes its end.
The ruleset's history determines the phase when each commit landed. Before the cutover's write and after a rollback, the bot merges nothing: a merge with a journal row fails, and every other merge or push passes and is listed with its actor. From the cutover's write, each commit is a bot merge, a merge found done at its tested head, a human admin's merge or push through the bypass, or a merge within the known limit: one squash commit of a head on which a success of the bot's check from its App stood when it merged, whoever merged it. A bot merge has a journal row, that success on its merged head, the head its group tested, and one squash commit with one parent on the commit its row read; the layers of a stack merge in stack order. No success of the bot's check may stand at the interval's end on an unmerged head that the bot is not merging.
A merge by the merge train goes through the admin bypass, so GitHub shows it as an admin's merge. The merge-bot session's record, the JSON that build-shadow reads too, gives the times of the train's merges for each UTC day, from the train's own log, under the key "train_merges": {"YYYY-MM-DD": ["<RFC 3339 time>", ...]}. None may be from the cutover's write until a way back. A day of the interval that reaches the cutover's write is UNKNOWN where the record does not give it; a day wholly before the write or after a rollback needs no record, and a live read reads the record only for an interval that reaches the write. ` + sessionRecordHelp + `
A live read takes what its flags leave out from GitHub's records: the branch from the repository's default branch; the ruleset from the rule that GitHub applies to the branch and that requires the bot's check, or, where no rule names that check, from the one ruleset that requires checks on the branch; and the App from the check's integration_id in that ruleset's versions written before the interval's end. The check is Dispatch's ` + checknames.MergeBotCheck + ` unless --merge-bot-check names another. --main-ref defaults to origin/<branch>, or to origin/HEAD, the checkout's record of the remote's default branch, when --branch is not given. Give the branch that was the repository's default during the interval when the ruleset selects ~DEFAULT_BRANCH. A replay reads those settings from the record.`

type writerTarget struct {
	Branch    string `json:"branch"`
	RulesetID int64  `json:"ruleset_id"`
	AppID     int64  `json:"merge_bot_app_id"`
	Check     string `json:"merge_bot_check"`
}

func writerCommand() subcommand {
	command := newSubcommand("writer", writerDescription, collectWriter, checkWriter)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.StringVar(&o.day, "day", "", "UTC calendar date, YYYY-MM-DD")
		fs.StringVar(&o.from, "from", "", "interval start, RFC 3339")
		fs.StringVar(&o.until, "until", "", "interval end, RFC 3339")
		fs.StringVar(&o.mainRef, "main-ref", "", "local git ref to check (defaults to origin/<branch>, or to origin/HEAD when --branch is not given)")
		fs.StringVar(&o.writer.Branch, "branch", "", "GitHub branch to audit (defaults to the repository's default branch)")
		fs.Int64Var(&o.writer.RulesetID, "ruleset-id", 0, "GitHub ruleset ID that records the cutover (defaults to the ruleset whose rule on the branch requires the bot check)")
		fs.Int64Var(&o.writer.AppID, "merge-bot-app-id", 0, "GitHub App ID that posts the bot check (defaults to the check's integration_id in the ruleset's versions)")
		fs.StringVar(&o.writer.Check, "merge-bot-check", "", "name of the GitHub check the bot posts (defaults to "+checknames.MergeBotCheck+")")
		sessionRecordFlags(fs, o)
	}
	command.liveOnlyFlags = []string{"session", "record-issue", "record-artifact"}
	command.liveArgs = func(o *options, fs *flag.FlagSet) error {
		if _, _, err := writerSpan(*o); err != nil {
			return err
		}
		if !suppliedFlag(fs, "repo") {
			return errors.New("writer requires --repo for a live read")
		}
		if suppliedFlag(fs, "session") && strings.TrimSpace(o.session) == "" {
			return errors.New("--session must name the merge-bot session's record")
		}
		if err := validateReplayArguments(fs, writerTargetArguments(o.writer)...); err != nil {
			return err
		}
		if !suppliedFlag(fs, "merge-bot-check") {
			o.writer.Check = checknames.MergeBotCheck
		}
		if !suppliedFlag(fs, "main-ref") {
			o.mainRef = "origin/HEAD"
			if o.writer.Branch != "" {
				o.mainRef = "origin/" + o.writer.Branch
			}
		}
		return nil
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		return validateReplayArguments(fs, append([]replayArgument{
			{"day", validReplayTime(o.day, time.DateOnly), "be YYYY-MM-DD"},
			{"from", validReplayTime(o.from, time.RFC3339), "be an RFC 3339 time"},
			{"until", validReplayTime(o.until, time.RFC3339), "be an RFC 3339 time"},
			{"main-ref", validReplayRef(o.mainRef), "name a git ref"},
		}, writerTargetArguments(o.writer)...)...)
	}
	command.decodeReplay = decodeWriterReplay
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		if o.fromFile == "" {
			return nil
		}
		r := data.(*writerRecord)
		if r.Target == nil && r.legacyDay() {
			if err := o.writer.validate(); err != nil {
				return fmt.Errorf("the record holds no writer target, so its replay needs --branch, --ruleset-id, --merge-bot-app-id and --merge-bot-check: %w", err)
			}
			target := o.writer
			r.Target = &target
		}
		return r.matchFlags(fs)
	}
	return command
}

// writerTargetArguments checks each target flag that a reader supplied; a live read takes the
// ones left out from GitHub's records.
func writerTargetArguments(t writerTarget) []replayArgument {
	return []replayArgument{
		{"branch", validBranch(t.Branch) == nil, "name a GitHub branch without refs/heads/"},
		{"ruleset-id", t.RulesetID > 0, "be a positive GitHub ruleset ID"},
		{"merge-bot-app-id", t.AppID > 0, "be a positive GitHub App ID"},
		{"merge-bot-check", t.Check != "" && strings.TrimSpace(t.Check) == t.Check && !strings.ContainsAny(t.Check, "\r\n"), "name the bot check"},
	}
}

func (t writerTarget) validate() error {
	switch {
	case t.RulesetID <= 0:
		return errors.New("--ruleset-id must be a positive GitHub ruleset ID")
	case t.Branch == "" || strings.HasPrefix(t.Branch, "-") || strings.HasPrefix(t.Branch, "refs/") || strings.ContainsAny(t.Branch, " \t\r\n~^:?*[\\"):
		return errors.New("--branch must name a GitHub branch without refs/heads/")
	case t.AppID <= 0:
		return errors.New("--merge-bot-app-id must be a positive GitHub App ID")
	case t.Check == "" || strings.TrimSpace(t.Check) != t.Check || strings.ContainsAny(t.Check, "\r\n"):
		return errors.New("--merge-bot-check must name the bot check")
	}
	return nil
}

// writerBranchRule is a rule as GitHub applies it to a branch, or as a ruleset version holds it,
// read for the checks it requires.
type writerBranchRule struct {
	Type       string `json:"type"`
	RulesetID  int64  `json:"ruleset_id"`
	Parameters struct {
		Checks []requiredCheck `json:"required_status_checks"`
	} `json:"parameters"`
}

// writerResolve takes the branch and the ruleset that the flags left out from GitHub's records:
// the repository's default branch, and the ruleset of the rule that GitHub applies to that branch
// and that requires the bot check. Before the cutover's write, or after its rollback, no rule
// names that check, and the one ruleset that requires checks on the branch is the one whose
// history would record the cutover.
func (c *apiClient) writerResolve(ctx context.Context, repo string, t *writerTarget) error {
	if t.Branch == "" {
		var meta struct {
			DefaultBranch string `json:"default_branch"`
		}
		if err := c.get(ctx, "/repos/"+repo, &meta); err != nil {
			return err
		}
		if validBranch(meta.DefaultBranch) != nil {
			return fmt.Errorf("GitHub names no default branch of %s: give --branch", repo)
		}
		t.Branch = meta.DefaultBranch
	}
	if t.RulesetID > 0 {
		return nil
	}
	rules, err := pageList[writerBranchRule](ctx, c, "/repos/"+repo+"/rules/branches/"+url.PathEscape(t.Branch), "")
	if err != nil {
		return err
	}
	naming, requiring := map[int64]bool{}, map[int64]bool{}
	for _, rule := range rules {
		if rule.Type != "required_status_checks" || rule.RulesetID <= 0 {
			continue
		}
		requiring[rule.RulesetID] = true
		if slices.ContainsFunc(rule.Parameters.Checks, func(check requiredCheck) bool { return check.Context == t.Check }) {
			naming[rule.RulesetID] = true
		}
	}
	chosen, what := naming, "require "+t.Check
	if len(naming) == 0 {
		chosen, what = requiring, "require checks"
	}
	ids := slices.Sorted(maps.Keys(chosen))
	switch len(ids) {
	case 0:
		return fmt.Errorf("no ruleset requires a check on %s: give --ruleset-id", t.Branch)
	case 1:
		t.RulesetID = ids[0]
		return nil
	}
	return fmt.Errorf("%s %s on %s: give --ruleset-id", idsPhrase("ruleset", ids), what, t.Branch)
}

// writerAppOf takes the App that the flags left out from the ruleset's own versions written
// before the interval's end: the integration_id with which they require the bot check.
func writerAppOf(history []writerRulesetVersion, t writerTarget, end time.Time) (int64, error) {
	apps := map[int64]bool{}
	for _, version := range history {
		if !version.UpdatedAt.Before(end) {
			continue
		}
		var state struct {
			Rules []writerBranchRule `json:"rules"`
		}
		if err := json.Unmarshal(version.State, &state); err != nil {
			return 0, fmt.Errorf("version %d of ruleset %d: its state was not read: %w", version.VersionID, t.RulesetID, err)
		}
		for _, rule := range state.Rules {
			for _, check := range rule.Parameters.Checks {
				if rule.Type == "required_status_checks" && check.Context == t.Check && check.IntegrationID != nil {
					apps[*check.IntegrationID] = true
				}
			}
		}
	}
	ids := slices.Sorted(maps.Keys(apps))
	if len(ids) != 1 {
		return 0, fmt.Errorf("ruleset %d requires %s from %s in its versions before %s: give --merge-bot-app-id",
			t.RulesetID, t.Check, idsPhrase("App", ids), end.Format(time.RFC3339))
	}
	return ids[0], nil
}

// idsPhrase names GitHub objects by ID for an error: "no App", "App 1", or "rulesets 1 and 2".
func idsPhrase(noun string, ids []int64) string {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = strconv.FormatInt(id, 10)
	}
	switch len(names) {
	case 0:
		return "no " + noun
	case 1:
		return noun + " " + names[0]
	}
	return noun + "s " + strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// legacyDay reports a record of one UTC day taken before the interval form, which judges every
// commit of the day against the journal and reads no ruleset history.
func (r *writerRecord) legacyDay() bool {
	return r.Day != "" && r.From.IsZero() && r.Until.IsZero() && r.RulesetHistory == nil
}

func (r *writerRecord) writerTarget() (writerTarget, error) {
	if r.Target == nil {
		return writerTarget{}, errors.New("writer target was not recorded")
	}
	if !repoName.MatchString(r.Repo) {
		return writerTarget{}, fmt.Errorf("writer repository %q is unreadable", r.Repo)
	}
	return *r.Target, r.Target.validate()
}

func decodeWriterReplay(raw []byte, data any) (string, error) {
	if _, g := decodeStrict[json.RawMessage]("writer record", raw, false); len(g) > 0 {
		return "", fmt.Errorf("writer record: %s %s", g[0].path, g[0].reason)
	}
	var collection struct {
		ReadError string `json:"read_error"`
	}
	if err := json.Unmarshal(raw, &collection); err != nil {
		return "", fmt.Errorf("writer record: %w", err)
	}
	if err := json.Unmarshal(raw, data); err != nil {
		return "", fmt.Errorf("writer record: %w", err)
	}
	return collection.ReadError, nil
}

func (r *writerRecord) matchFlags(fs *flag.FlagSet) error {
	t, err := r.writerTarget()
	if err != nil {
		return err
	}
	for _, input := range []struct{ flag, recorded string }{
		{"repo", r.Repo}, {"branch", t.Branch}, {"main-ref", r.MainRef},
		{"ruleset-id", strconv.FormatInt(t.RulesetID, 10)}, {"merge-bot-app-id", strconv.FormatInt(t.AppID, 10)},
		{"merge-bot-check", t.Check},
	} {
		if suppliedFlag(fs, input.flag) {
			value := fs.Lookup(input.flag).Value.String()
			if value != input.recorded && !(input.flag == "repo" && strings.EqualFold(value, input.recorded)) {
				return fmt.Errorf("--%s=%q differs from recorded %q", input.flag, value, input.recorded)
			}
		}
	}
	return r.matchIntervalFlags(fs)
}

func (r *writerRecord) matchIntervalFlags(fs *flag.FlagSet) error {
	haveDay := suppliedFlag(fs, "day")
	haveFrom := suppliedFlag(fs, "from")
	haveUntil := suppliedFlag(fs, "until")
	if !haveDay && !haveFrom && !haveUntil {
		return nil
	}

	from, until, err := r.interval()
	if err != nil {
		return fmt.Errorf("the writer's interval is unreadable: %w", err)
	}
	if haveDay {
		dayValue := fs.Lookup("day").Value.String()
		day, err := time.Parse(time.DateOnly, dayValue)
		if err != nil || !day.Equal(from) || !day.AddDate(0, 0, 1).Equal(until) {
			return fmt.Errorf("--day=%q differs from the recorded interval %s", dayValue, spanName(from, until))
		}
	}
	if haveFrom {
		if err := matchReplayTime("--from", fs.Lookup("from").Value.String(), from); err != nil {
			return err
		}
	}
	if haveUntil {
		return matchReplayTime("--until", fs.Lookup("until").Value.String(), until)
	}
	return nil
}
