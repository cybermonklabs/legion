package hook

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/agenthost/dispatchsettings"
	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func init() {
	register(Duty{
		Name:  "session-start",
		Short: "Record the session and print the Dispatch authored-ask summary (SessionStart)",
		Hosts: []Host{Claude, Codex},
		Run: func(ctx context.Context, run *Run) int {
			if run.Host == Codex {
				return codexSessionStart(ctx, run)
			}
			return claudeSessionStart(ctx, run)
		},
	})
}

var openAsksInputSchema = []zodField{
	{Key: "session_id", Min: 1},
	{Key: "cwd", Optional: true},
	{Key: "session_title", Optional: true},
	{Key: "source", Optional: true},
	{Key: "transcript_path", Optional: true},
}

// openAsksInput is what Claude Code's SessionStart hands the open-asks duty.
type openAsksInput struct {
	SessionID      string
	Cwd            *string
	SessionTitle   *string
	Source         *string
	TranscriptPath *string
}

func parseOpenAsksInput(value any) (openAsksInput, error) {
	object, err := parseZodObject(value, openAsksInputSchema)
	if err != nil {
		return openAsksInput{}, err
	}
	input := openAsksInput{}
	input.SessionID, _ = optionalString(object, "session_id")
	for key, target := range map[string]**string{"cwd": &input.Cwd, "session_title": &input.SessionTitle, "source": &input.Source, "transcript_path": &input.TranscriptPath} {
		if text, ok := optionalString(object, key); ok {
			*target = &text
		}
	}
	return input, nil
}

// podSession is the Codex pod's registered session: AGENT_SESSION_OMP_ID trimmed, under --host codex.
func (r *Run) podSession() (string, bool) {
	if r.Host != Codex {
		return "", false
	}
	value, ok := r.Lookup("AGENT_SESSION_OMP_ID")
	if !ok {
		return "", false
	}
	value = strings.TrimSpace(value)
	return value, value != ""
}

// projectDirectory is claudeProjectDirectory: CLAUDE_PROJECT_DIR when set to more than white space,
// else fallback.
func (r *Run) projectDirectory(fallback string) string {
	if directory, ok := r.ConfiguredEnv("CLAUDE_PROJECT_DIR"); ok {
		return directory
	}
	return fallback
}

func (r *Run) cwdOr(cwd *string) string {
	if cwd != nil {
		return *cwd
	}
	directory, _ := r.Getwd()
	return directory
}

// claudeSessionStart is session-hook's open-asks mode.
func claudeSessionStart(ctx context.Context, run *Run) int {
	value, err := run.ParseInput()
	if err != nil {
		return run.Crash(err)
	}
	input, err := parseOpenAsksInput(value)
	if err != nil {
		return run.Crash(err)
	}
	recordClaudeSession(ctx, run, input)
	chosen := dispatchsettings.SessionConfigFile(string(run.Host), run.SettingsEnv())
	if err := exportClaudeEnv(ctx, run, input, chosen); err != nil {
		return run.Crash(err)
	}
	if err := RecordChosenTitle(run.Process, input.SessionID, input.SessionTitle); err != nil {
		run.Warnf("could not record the session title — %s", hookkit.MessageFor(err))
	}
	directory := run.projectDirectory(run.cwdOr(input.Cwd))
	session := input.SessionID
	if pod, ok := run.podSession(); ok {
		session = pod
	}
	result := dispatchsettings.Resolve(ctx, chosen, run.SettingsEnv(), dispatchsettings.Options{
		Cwd:     directory,
		Session: session,
		Held:    &run.Held,
		Stderr:  run.Held.Writer(run.Stderr),
	})
	for _, warning := range result.Warnings {
		run.Out("envoy: " + warning + "\n")
	}
	dispatch := result.Dispatch
	switch {
	case dispatch.Enabled:
		read := openAsksRead(ctx, run, dispatch, session, directory)
		if read.Reason != "" {
			run.Out("Dispatch authored-ask summary unavailable: " + read.Reason + "\n")
			break
		}
		base := dispatch.URL
		if dispatch.PublicURL != nil {
			base = *dispatch.PublicURL
		}
		summary, err := FormatOpenAsksSummary(read.Snapshot, LinkBaseOf(base), read.AsOf)
		if err != nil {
			return run.Crash(err)
		}
		run.Out("Dispatch authored-ask summary:\n" + summary + "\n")
	case dispatch.Error != nil:
		run.Out("Dispatch authored-ask summary unavailable: " + *dispatch.Error + "\n")
	case dispatch.Notice != nil && result.Missing != nil && result.Missing.OldUserFileNotice != nil && strings.HasSuffix(*dispatch.Notice, *result.Missing.OldUserFileNotice):
		run.Out("Dispatch authored-ask summary unavailable: " + *dispatch.Notice + "\n")
	}
	return 0
}
