package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	tmuxKey               = "runtime.tmux"
	tmuxSessionStoreKey   = tmuxKey + ".session_store"
	tmuxSessionDSNFileKey = tmuxKey + ".session_dsn_file"
	tmuxSessionFiles      = "files"
	tmuxSessionPostgres   = "postgres"
)

// Tmux is the settled `runtime.tmux` block, the mapping form of `runtime: tmux`: what every pane
// of the tmux runtime is told beyond what the runtime tells it itself. Nil when the file says
// `runtime: tmux`, names no runtime, or names kubernetes; a nil block is every key's default,
// which is why each of this type's readers takes a nil receiver.
type Tmux struct {
	PaneEnv        map[string]string
	PaneUser       string
	PiConfigFiles  []string
	TakeOver       string
	SessionDSNFile string
}

// TakeOverKubernetes is `runtime.tmux.take_over: kubernetes`, the one runtime the tmux runtime
// takes a project's claims over from.
const TakeOverKubernetes = "kubernetes"

// SessionDSN is the file holding the sessions database's URL, "" for a block that names none and
// for no block at all.
func (t *Tmux) SessionDSN() string {
	if t == nil {
		return ""
	}
	return t.SessionDSNFile
}

// InDatabase is whether every pane's Oh My Pi keeps its sessions as rows of the database
// SessionDSNFile names rather than as files (`session_store: postgres`).
func (t *Tmux) InDatabase() bool { return t.SessionDSN() != "" }

// SessionStore is `runtime.tmux.session_store` as the file spells it: "postgres" or "files".
func (t *Tmux) SessionStore() string {
	if t.InDatabase() {
		return tmuxSessionPostgres
	}
	return tmuxSessionFiles
}

var posixUserName = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

const posixUserNameWords = "1 to 32 characters of a-z, 0-9, `_` and `-`, beginning with a letter or `_`"

func readTmux(value *yaml.Node) (*Tmux, error) {
	block := &Tmux{}
	if value.Tag == "!!null" {
		return block, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, errors.New(tmuxKey + " must be a mapping")
	}
	fields, err := describedMembers(value, tmuxKey, tmuxKey)
	if err != nil {
		return nil, err
	}
	if node, ok := fields["pane_env"]; ok {
		if block.PaneEnv, err = readPaneEnv(node, tmuxKey+".pane_env"); err != nil {
			return nil, err
		}
	}
	if node, ok := fields["pane_user"]; ok {
		name, err := readString(node, tmuxKey+".pane_user")
		if err != nil {
			return nil, err
		}
		if name != nil {
			switch {
			case posixUserName.MatchString(*name):
			case tokenShaped(*name):
				return nil, fmt.Errorf("%s is no Unix user name: %s", lineOf(tmuxKey+".pane_user", node), posixUserNameWords)
			default:
				return nil, fmt.Errorf(tmuxKey+".pane_user is %q, which is no Unix user name: %s", *name, posixUserNameWords)
			}
			block.PaneUser = *name
		}
	}
	if node, ok := fields["pi_config_files"]; ok {
		if block.PiConfigFiles, err = readStrings(node, tmuxKey+".pi_config_files"); err != nil {
			return nil, err
		}
	}
	if node, ok := fields["take_over"]; ok {
		takeOver, err := readString(node, tmuxKey+".take_over")
		if err != nil {
			return nil, err
		}
		if takeOver != nil {
			if *takeOver != TakeOverKubernetes {
				if !keyShape(*takeOver) {
					return nil, shapelessWord(lineOf(tmuxKey+".take_over", node), TakeOverKubernetes)
				}
				return nil, fmt.Errorf(tmuxKey+".take_over is %q: the one runtime whose claims the tmux runtime takes over is %s", *takeOver, TakeOverKubernetes)
			}
			block.TakeOver = *takeOver
		}
	}
	if err := readTmuxSessionStore(fields, block); err != nil {
		return nil, err
	}
	return block, nil
}

func readTmuxSessionStore(fields map[string]*yaml.Node, block *Tmux) error {
	store, err := readString(fields["session_store"], tmuxSessionStoreKey)
	if err != nil {
		return err
	}
	kind := tmuxSessionFiles
	if store != nil {
		kind = *store
	}
	switch kind {
	case tmuxSessionFiles:
		if fields["session_dsn_file"] != nil {
			return fmt.Errorf("%s is not used when %s is %s; remove it", tmuxSessionDSNFileKey, tmuxSessionStoreKey, kind)
		}
		return nil
	case tmuxSessionPostgres:
		file, err := requiredString(fields["session_dsn_file"], tmuxSessionDSNFileKey,
			" with "+tmuxSessionStoreKey+" postgres: the file holding the postgres:// URL of the database every pane's Oh My Pi keeps its sessions in")
		if err != nil {
			return err
		}
		block.SessionDSNFile = file
		return nil
	}
	return errors.New(tmuxSessionStoreKey + " must be '" + tmuxSessionFiles + "' or '" + tmuxSessionPostgres + "'")
}

func readPaneEnv(value *yaml.Node, key string) (map[string]string, error) {
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of variable name to value", key)
	}
	env := map[string]string{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		nameNode, valueNode := value.Content[i], value.Content[i+1]
		name := nameNode.Value
		switch {
		case nameNode.Kind != yaml.ScalarNode || !envVarName.MatchString(name):
			return nil, envNameRefusal(key, i/2+1)
		case runtime.HoldsSecretValue(name):
			return nil, fmt.Errorf("%s entry %d names a credential-shaped variable: a secret reaches a pane as a file (provider_keys), never as a value on tmux's command line", key, i/2+1)
		}
		if _, seen := env[name]; seen {
			return nil, fmt.Errorf("%s entry %d names a variable an earlier entry names", key, i/2+1)
		}
		var read string
		if valueNode.Kind != yaml.ScalarNode || valueNode.Tag == "!!null" || valueNode.Decode(&read) != nil {
			return nil, fmt.Errorf("%s entry %d: its value must be a string", key, i/2+1)
		}
		if why := runtime.PaneVariableRefusal(name, read); why != "" {
			return nil, fmt.Errorf("%s entry %d: %s", key, i/2+1, why)
		}
		if name == runtime.SpendAttributesVariable {
			if why := spendAttributesRefusal(read); why != "" {
				return nil, fmt.Errorf("%s names %s with %s: %s", key, name, spendAttributesRule, why)
			}
		}
		env[name] = read
	}
	return env, nil
}

func resolveTmux(block *Tmux, configDir string) (*Tmux, error) {
	if block == nil {
		return nil, nil
	}
	settled := &Tmux{PaneEnv: block.PaneEnv, PaneUser: block.PaneUser, TakeOver: block.TakeOver}
	if block.SessionDSNFile != "" {
		dsnFile, err := absoluteUnderConfig(block.SessionDSNFile, configDir, tmuxSessionDSNFileKey)
		if err != nil {
			return nil, err
		}
		settled.SessionDSNFile = dsnFile
	}
	for index, path := range block.PiConfigFiles {
		if strings.Contains(path, ":") {
			return nil, fmt.Errorf(tmuxKey+".pi_config_files entry %d holds `:`, which separates the overlays PI_CONFIG_FILES names", index+1)
		}
		resolved, err := absoluteUnderConfig(path, configDir, tmuxKey+".pi_config_files")
		if err != nil {
			return nil, err
		}
		if strings.Contains(resolved, ":") {
			return nil, fmt.Errorf(tmuxKey+".pi_config_files entry %d, resolved against the directory of legion.yaml (and the working directory where legion.yaml is named by a relative path), holds `:`, which separates the overlays PI_CONFIG_FILES names", index+1)
		}
		if !slices.Contains(settled.PiConfigFiles, resolved) {
			settled.PiConfigFiles = append(settled.PiConfigFiles, resolved)
		}
	}
	return settled, nil
}
