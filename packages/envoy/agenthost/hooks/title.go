package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"

	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

func init() {
	register(Duty{
		Name:  "title",
		Short: "Record the session title that Claude Code gives at each prompt",
		Hosts: []Host{Claude},
		Run:   runTitle,
	})
}

func runTitle(_ context.Context, run *Invocation) int {
	if err := recordTitleFromStdin(run); err != nil {
		run.Warnf("could not record the session title — %s", kit.MessageFor(err))
	}
	return 0
}

func recordTitleFromStdin(run *Invocation) error {
	raw, err := run.ReadStdin()
	if err != nil {
		return err
	}
	value, err := kit.ParseJSON(raw)
	if err != nil {
		return err
	}
	object, ok := value.(map[string]json.RawMessage)
	if !ok {
		return errors.New("expected a JSON object, received " + kit.JSONStringify(raw))
	}
	session, ok := kit.JSONString(object["session_id"])
	if !ok || session == "" {
		return errors.New("session_id must be a non-empty string, received " + kit.JSONStringify(object["session_id"]))
	}
	title, present := object["session_title"]
	var chosen *string
	if present {
		text, ok := kit.JSONString(title)
		if !ok {
			return errors.New("session_title must be a string, received " + kit.JSONStringify(title))
		}
		chosen = &text
	}
	return RecordChosenTitle(run.Process, session, chosen)
}

// SessionTitleFile is the file that holds a Claude Code session's chosen title.
func SessionTitleFile(stateDirectory, session string) string {
	return filepath.Join(stateDirectory, "titles", kit.EncodeURIComponent(session)+".txt")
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
		if chosen, ok := kit.Configured(*title); ok {
			return kit.WriteAtomicStateFile(file, []byte(chosen+"\n"))
		}
	}
	return kit.RemoveFile(file)
}
