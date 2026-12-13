package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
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
	// PaneEnv is `runtime.tmux.pane_env`: plain variables added to every pane's environment, by
	// name, for what a pane needs and the daemon's own environment, which a pane otherwise
	// inherits whole (tmux.PaneEnvironment), does not carry
	// (a toolchain's home, a cache directory, a public dashboard URL). A name the runtime sets
	// itself is refused when the runtime is built (tmux.New), and here a credential-shaped one and
	// every one runtime.PaneVariableRefusal refuses — a variable that places the session a resume
	// reads, one the runtime sets on a Claude Code pane or on a resumed Oh My Pi pane
	// (OMP_SESSION_EXCLUSIVE), a launch secret's pointer, the identities of the issue's roles that
	// every workflow launch sets for the push step (LEGION_ROLE_IDENTITIES), the role catalog each
	// launch sets (LEGION_ROLE_PROFILE), the daemon's git base URL (LEGION_GIT_BASE_URL), and a
	// value that is a URL carrying a password: a secret reaches a pane as a file, never as a value
	// on tmux's command line.
	PaneEnv map[string]string
	// PaneUser is `runtime.tmux.pane_user`: the Unix user every pane of this deployment runs as,
	// "" for none, which is every pane as the daemon's own user. With it, the daemon starts each
	// pane's shim through the operator's sudo rule as that user, and makes as that user every act
	// on a workspace, every boot-gate run and every search of a recorded session
	// (internal/paneuser). It is read as a name alone; whether the host has such an account, and
	// whether the daemon may act as it, is boot's to say (daemon's readTmux, paneuser.Lookup),
	// since neither is in the file.
	PaneUser string
	// PiConfigFiles is `runtime.tmux.pi_config_files`: Oh My Pi settings overlays every pane names
	// in PI_CONFIG_FILES, in file order and before the pane's own role overlays
	// (`role_config_files`), so the later of them outranks the earlier. Legion names no overlay of
	// its own: the list is these, then the role's own, then those of each experiment arm the pane's
	// unit was drawn into (tmux's panePairs). Each is kept as an absolute path: an absolute one as
	// written, a relative one resolved against the file's directory, and against the working
	// directory too where the file was named by a relative path (resolveTmux). One whose settled
	// path holds `:`, which separates the overlays PI_CONFIG_FILES names, is refused by its entry's
	// number.
	PiConfigFiles []string
	// TakeOver is `runtime.tmux.take_over`: the runtime whose claims this daemon takes over from
	// the project's store, "" for none, and TakeOverKubernetes the one value accepted. With it, a
	// claim whose recorded process a daemon running the project under that runtime left in the
	// store (a Sandbox role process) is relaunched in a pane, charged nothing; and while the key
	// is set, every claim whose session file is found nowhere on this host starts a fresh agent,
	// this host's own claims among them, since nothing tells the two apart. Without it, the tmux
	// runtime refuses such a claim, and boot fails naming it and this key, and a missing session
	// is a refusal again. The store's hold makes a second daemon of the project on the same
	// database wait for the first and then stop (store.ProjectLock), but an issue pod outlives its
	// daemon outside that hold, so the operator still stops every process of the other runtime first.
	TakeOver string
	// SessionDSNFile is `runtime.tmux.session_dsn_file` kept as an absolute path: an absolute one
	// as written, and a relative one resolved against the file's directory, and against the
	// working directory too where the file was named by a relative path (resolveTmux). Under
	// `session_store: postgres` it is the file holding the postgres:// URL of the database every
	// pane's Oh My Pi is to keep its sessions in, which no daemon code reads yet; "" under
	// `session_store: files`.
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

// posixUserName is a Unix user name as the tools that make one write it: 1 to 32 characters of
// a-z, 0-9, `_` and `-`, beginning with a letter or an underscore. It is useradd's own default
// rule (shadow's NAME_REGEX, less the trailing `$` of a Samba machine account, which is no user
// to run panes as). A name this refuses is a name no host has an account for, and the loader
// says so where an operator reads it rather than leaving boot to answer that there is no such
// user.
var posixUserName = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// posixUserNameWords is posixUserName as a refusal says it.
const posixUserNameWords = "1 to 32 characters of a-z, 0-9, `_` and `-`, beginning with a letter or `_`"

// readTmux reads the `runtime.tmux` block: `pane_env`, a mapping of variable to plain value,
// `pane_user`, the Unix user every pane runs as, `pi_config_files`, a list of overlay paths,
// `take_over`, the runtime whose claims the daemon takes over, and `session_store`, files by
// default, with `session_dsn_file`, the one key postgres carries and files refuses, as
// runtime.kubernetes' session keys do; each optional. A take_over other than kubernetes, the one
// runtime whose claims the tmux runtime can take over, is named as written only where it has a
// key's shape (shapelessWord). A pane_user that is no Unix user name is named as written unless
// it holds a token's run (tokenShaped), which can be a credential pasted where the name goes and
// is named by its line alone: a user name's own grammar takes a "-", which a key's does not, so an
// ordinary name such as legion-pane still reads back. Each overlay path and the DSN file are kept
// as written; resolveTmux settles them as absolute paths, and refuses an overlay whose settled
// path holds `:`.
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

// readTmuxSessionStore reads `session_store` and the one key it carries into the block being read.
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

// readPaneEnv is `runtime.tmux.pane_env`: each name an environment variable's, a credential-shaped
// name refused, each value a plain scalar, and every variable runtime.PaneVariableRefusal refuses,
// named with its reason and never its value. What only the runtime knows — the names it sets on
// every pane, the git identity, the provider keys — tmux.New refuses at boot, and PATH, which a
// pane may be given here, is held to the launcher directory first by boot and by
// `legion config check` (daemon's readTmux, tmux.CheckLauncherFirst). The session REST budget is
// refused here too, so `legion config check` catches overrides of github_session_rest_budget
// before boot.
//
// One variable is read for its content and not its name alone: runtime.SpendAttributesVariable,
// the operator's own resource attributes, which the runtime appends the launch's issue and role
// to. runtime.SpendAttributesRefusal holds the detector's measured rules, and what it refuses is
// refused here, where a person reads the refusal — under `legion config check` as at boot
// — rather than at a launch nobody watches.
func readPaneEnv(value *yaml.Node, key string) (map[string]string, error) {
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of variable name to value", key)
	}
	env := map[string]string{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		nameNode, valueNode := value.Content[i], value.Content[i+1]
		name := nameNode.Value
		// The refusals below name the entry by its position, never its name, as envNameRefusal
		// does: a credential made only of letters, digits and underscores passes envVarName, and
		// these refusals are printed as they are.
		switch {
		case nameNode.Kind != yaml.ScalarNode || !envVarName.MatchString(name):
			return nil, envNameRefusal(key, i/2+1)
		case name == ghconfig.SessionRESTBudgetVariable:
			return nil, fmt.Errorf("%s entry %d: the daemon sets it from github_session_rest_budget on every pane itself", key, i/2+1)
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

// resolveTmux settles the file's `runtime.tmux` block: each overlay path, in file order and each
// once, and the sessions database's DSN file kept as absolute paths (absoluteUnderConfig), an
// absolute one as written and a relative one resolved against the file's directory, and against
// the working directory too where the file was named by a relative path (a refusal naming the key
// where the working directory cannot be read). PI_CONFIG_FILES separates its overlays with `:`, so
// an overlay is refused by its entry's number in the file: with one refusal where the entry as
// written holds `:`, and with another, which says the entry was resolved against the directories,
// where only the settled path holds it. Neither prints the entry, which need not be a path at all,
// or the settled path, which ends in the entry. tmux.New refuses a settled path holding `:` at
// boot, so the load refuses it, `legion config check` too.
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
