package hook

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func init() {
	register(Duty{
		Name:  "title",
		Short: "Record the session title that Claude Code gives at each prompt",
		Hosts: []Host{Claude},
		Run:   runTitle,
	})
}

func runTitle(_ context.Context, run *Run) int {
	if err := recordTitleFromStdin(run); err != nil {
		run.Warnf("could not record the session title — %s", hookkit.MessageFor(err))
	}
	return 0
}

func recordTitleFromStdin(run *Run) error {
	raw, err := run.ReadStdin()
	if err != nil {
		return err
	}
	value, err := hookkit.ParseJSON(raw)
	if err != nil {
		return err
	}
	object, ok := value.(map[string]json.RawMessage)
	if !ok {
		return errors.New("expected a JSON object, received " + hookkit.JSONStringify(raw))
	}
	session, ok := hookkit.JSONString(object["session_id"])
	if !ok || session == "" {
		return errors.New("session_id must be a non-empty string, received " + hookkit.JSONStringify(object["session_id"]))
	}
	title, present := object["session_title"]
	var chosen *string
	if present {
		text, ok := hookkit.JSONString(title)
		if !ok {
			return errors.New("session_title must be a string, received " + hookkit.JSONStringify(title))
		}
		chosen = &text
	}
	return RecordChosenTitle(run.Process, session, chosen)
}

// SessionTitleFile is the file that holds a Claude Code session's chosen title.
func SessionTitleFile(stateDirectory, session string) string {
	return filepath.Join(stateDirectory, "titles", hookkit.EncodeURIComponent(session)+".txt")
}

// RecordChosenTitle writes title as the session's chosen title under CLAUDE_PLUGIN_DATA, or removes
// the file when title holds no text.
func RecordChosenTitle(p *Process, session string, title *string) error {
	pluginData, ok := p.ConfiguredEnv("CLAUDE_PLUGIN_DATA")
	if !ok {
		return nil
	}
	file := SessionTitleFile(pluginData, session)
	if title != nil {
		if chosen, ok := hookkit.Configured(*title); ok {
			return hookkit.WriteAtomicStateFile(file, []byte(chosen+"\n"))
		}
	}
	return hookkit.RemoveForce(file)
}
