package claudelaunch

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// SettingsFile is the name of the user settings file Claude Code reads in its configuration directory.
const SettingsFile = "settings.json"

const (
	apiKeyHelperTTLVariable      = "CLAUDE_CODE_API_KEY_HELPER_TTL_MS"
	toolDescriptionLimitVariable = "CLAUDE_CODE_MAX_MCP_DESCRIPTION_LENGTH"
	toolDescriptionLimit         = "65536"
)

// Settings is what a launch may set in a role's Claude Code settings file.
type Settings struct {
	// APIKeyCommand is the shell command whose standard output is the Anthropic credential.
	APIKeyCommand string
	// PermissionMode is the permission mode each session of the role starts and resumes in.
	PermissionMode string
	// APIKeyHelperTTL is how long Claude Code keeps what APIKeyCommand printed before it runs it again.
	APIKeyHelperTTL time.Duration
}

type settingsDocument struct {
	APIKeyHelper string              `json:"apiKeyHelper,omitempty"`
	Permissions  settingsPermissions `json:"permissions,omitzero"`
	Env          map[string]string   `json:"env"`
}

type settingsPermissions struct {
	DefaultMode string `json:"defaultMode,omitempty"`
}

// JSON renders the settings file. It names no field that is not set, and always raises the length at which
// Claude Code cuts an MCP tool's description, since the architect's Legion tool is longer than the default.
func (s Settings) JSON() ([]byte, error) {
	document := settingsDocument{
		APIKeyHelper: s.APIKeyCommand,
		Permissions:  settingsPermissions{DefaultMode: s.PermissionMode},
		Env:          map[string]string{toolDescriptionLimitVariable: toolDescriptionLimit},
	}
	if s.APIKeyHelperTTL > 0 {
		document.Env[apiKeyHelperTTLVariable] = strconv.FormatInt(s.APIKeyHelperTTL.Milliseconds(), 10)
	}
	return json.Marshal(document)
}

// WriteSettings replaces the settings file of configDir whole and atomically, readable by the user modes names.
func WriteSettings(configDir string, s Settings, modes paneuser.Modes) error {
	raw, err := s.JSON()
	if err != nil {
		return fmt.Errorf("render the Claude Code settings: %w", err)
	}
	if err := modes.WriteFile(filepath.Join(configDir, SettingsFile), modes.File(), string(raw)); err != nil {
		return fmt.Errorf("write the Claude Code settings: %w", err)
	}
	return nil
}
