package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

var processStart = time.Now()

// LogFileName is the file, in the plugin's state directory, that gets one line for each hook run:
// the hook, its host, when it started and how many milliseconds passed from its start to its exit.
const LogFileName = "agent-host-hooks.log"

type logLine struct {
	At   string  `json:"at"`
	Hook string  `json:"hook"`
	Host Host    `json:"host"`
	Ms   float64 `json:"ms"`
	Exit int     `json:"exit"`
	PID  int     `json:"pid"`
}

// PluginDataDirectory is the plugin's state directory for host: Codex reads PLUGIN_DATA, then
// CLAUDE_PLUGIN_DATA, and Claude Code reads CLAUDE_PLUGIN_DATA.
func (p *Process) PluginDataDirectory(host Host) (string, bool) {
	if host == Codex {
		if dir, ok := p.ConfiguredEnv("PLUGIN_DATA"); ok {
			return dir, true
		}
	}
	return p.ConfiguredEnv("CLAUDE_PLUGIN_DATA")
}

func logRun(process *Process, host Host, name string, _ time.Time, code int) {
	dir, ok := process.PluginDataDirectory(host)
	if !ok {
		return
	}
	line, err := json.Marshal(logLine{
		At:   processStart.UTC().Format(time.RFC3339Nano),
		Hook: name,
		Host: host,
		Ms:   float64(time.Since(processStart).Microseconds()) / 1000,
		Exit: code,
		PID:  os.Getpid(),
	})
	if err != nil {
		return
	}
	file, err := os.OpenFile(filepath.Join(dir, LogFileName), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return
	}
	_, _ = file.Write(append(line, '\n'))
	_ = file.Close()
}
