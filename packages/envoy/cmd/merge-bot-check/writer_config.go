package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const writerDescription = `Checks the selected branch's first-parent history over --from until --until (RFC 3339), or over the UTC calendar day --day. Use a checkout fetched past the interval's end. An interval includes its start and excludes its end.
The ruleset's history determines the phase when each commit landed. Before the cutover's write and after a rollback, the bot must make no merges. While the ruleset requires the bot's check from its App, the checker accounts for journaled merges, admin bypasses, and merges by the shared App under a standing success. It also checks for standing bot successes on pull requests left open at the interval's end.
Live reads require the repository, branch, ruleset, and bot identity. Give the branch that was the repository's default during the interval when the ruleset selects ~DEFAULT_BRANCH. A replay reads those settings from the record.`

type writerTarget struct {
	Branch    string   `json:"branch"`
	RulesetID int64    `json:"ruleset_id"`
	AppID     int64    `json:"merge_bot_app_id"`
	Check     string   `json:"merge_bot_check"`
	Bot       runActor `json:"bot"`
}

func writerCommand() subcommand {
	command := newSubcommand("writer", writerDescription, collectWriter, checkWriter)
	command.flags = func(fs *flag.FlagSet, o *options) {
		fs.StringVar(&o.day, "day", "", "UTC calendar date, YYYY-MM-DD")
		fs.StringVar(&o.from, "from", "", "interval start, RFC 3339")
		fs.StringVar(&o.until, "until", "", "interval end, RFC 3339")
		fs.StringVar(&o.mainRef, "main-ref", "", "local git ref to check (defaults to origin/<branch>)")
		fs.StringVar(&o.writer.Branch, "branch", "", "GitHub branch to audit")
		fs.Int64Var(&o.writer.RulesetID, "ruleset-id", 0, "GitHub ruleset ID that records the cutover")
		fs.Int64Var(&o.writer.AppID, "merge-bot-app-id", 0, "GitHub App ID that posts the bot check")
		fs.StringVar(&o.writer.Check, "merge-bot-check", "", "name of the GitHub check the bot posts")
		fs.StringVar(&o.writer.Bot.Login, "bot-login", "", "GitHub login used by the merge bot")
		fs.Int64Var(&o.writer.Bot.ID, "bot-user-id", 0, "GitHub user ID of that login")
	}
	command.liveArgs = func(o *options, fs *flag.FlagSet) error {
		if _, _, err := writerSpan(*o); err != nil {
			return err
		}
		if !suppliedFlag(fs, "repo") {
			return errors.New("writer requires --repo for a live read")
		}
		if err := o.writer.validate(); err != nil {
			return err
		}
		if !suppliedFlag(fs, "main-ref") {
			o.mainRef = "origin/" + o.writer.Branch
		}
		return nil
	}
	command.replayArgs = func(o *options, fs *flag.FlagSet) error {
		t := o.writer
		return validateReplayArguments(fs,
			replayArgument{"day", validReplayTime(o.day, time.DateOnly), "be YYYY-MM-DD"},
			replayArgument{"from", validReplayTime(o.from, time.RFC3339), "be an RFC 3339 time"},
			replayArgument{"until", validReplayTime(o.until, time.RFC3339), "be an RFC 3339 time"},
			replayArgument{"main-ref", validReplayRef(o.mainRef), "name a git ref"},
			replayArgument{"branch", validBranch(t.Branch) == nil, "name a GitHub branch without refs/heads/"},
			replayArgument{"ruleset-id", t.RulesetID > 0, "be a positive GitHub ruleset ID"},
			replayArgument{"merge-bot-app-id", t.AppID > 0, "be a positive GitHub App ID"},
			replayArgument{"merge-bot-check", t.Check != "" && strings.TrimSpace(t.Check) == t.Check && !strings.ContainsAny(t.Check, "\r\n"), "name the bot check"},
			replayArgument{"bot-login", validBotLogin(t.Bot.Login) == nil, "name the GitHub bot user"},
			replayArgument{"bot-user-id", t.Bot.ID > 0, "be a positive GitHub user ID"},
		)
	}
	command.decodeReplay = decodeWriterReplay
	command.prepare = func(data any, o options, fs *flag.FlagSet) error {
		if o.fromFile == "" {
			return nil
		}
		r := data.(*writerRecord)
		if r.Target == nil && r.legacyDay() {
			if err := o.writer.validate(); err != nil {
				return fmt.Errorf("the record holds no writer target, so its replay needs --branch, --ruleset-id, --merge-bot-app-id, --merge-bot-check, --bot-login and --bot-user-id: %w", err)
			}
			target := o.writer
			r.Target = &target
		}
		return r.matchFlags(fs)
	}
	return command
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
	case t.Bot.Login == "" || strings.ContainsAny(t.Bot.Login, " \t\r\n/\\"):
		return errors.New("--bot-login must name the GitHub bot user")
	case t.Bot.ID <= 0:
		return errors.New("--bot-user-id must be a positive GitHub user ID")
	}
	return nil
}

func (t writerTarget) isBot(actor *runActor) bool { return actor != nil && *actor == t.Bot }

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
		{"merge-bot-check", t.Check}, {"bot-login", t.Bot.Login}, {"bot-user-id", strconv.FormatInt(t.Bot.ID, 10)},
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
