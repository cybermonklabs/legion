package api

// 20261130223940 tmux-pane-environment: dispatch://INFRA-3930 -- a tmux pane gets the operator's
// own environment, changed only where Legion needs it, and a deployment may run its panes as a
// Unix user of their own. The pane environment is a surface of this contract, so the change takes
// an entry: a pane's environment is what the plugin reads, and every registered claim is
// relaunched once at the first boot of a daemon that carries a new number, onto the plugin of that
// number.
//
// What a pane inherits. Where the runtime used to build a pane's environment from an allow-list of
// names (`HOME`, `OMP_PROFILE`, `PATH`, the locale and the proxies), it now hands the pane the
// daemon's own environment less what Legion owns: a credential-shaped name and its `_FILE`
// pointer, a value holding a URL with a password, every `LEGION_*` name, the `PG*` names the
// daemon's database connection reads, the names that place Oh My Pi's sessions, the names of
// another agent's session, git's environment configuration, `TMUX` and `TMUX_PANE`, and the names
// a runtime or a launch sets itself. So a pane now reads `ELAN_HOME`, `XDG_CONFIG_HOME` and every
// other variable of the operator's own shell, and a deployment that depended on a name being
// dropped puts the drop in `runtime.tmux.pane_env` no longer: it takes the name out of the
// daemon's own environment.
//
// What the runtime no longer sets. The runtime sets no `XDG_CONFIG_HOME`, `XDG_CACHE_HOME`,
// `XDG_DATA_HOME` or `XDG_STATE_HOME`, and makes no `<state_dir>/home`: a pane's plugins, profile,
// Oh My Pi sessions, `envoy.json`, jj settings and Dispatch ledgers are the operator's own places
// from this entry on, and `runtime.tmux.pane_env` may set each of the four to keep the old ones.
// A launch searches both the pane's own sessions directory and the one this daemon's panes used
// before the entry, so a claim recorded before it resumes its session either way.
//
// What the runtime now sets. `PERSON_SIGNIN_TRADE=off` on every pane, which holds a pane off the
// person sign-in an operator made on this machine, now that a pane reads the operator's
// `XDG_STATE_HOME`. `PATH` is the daemon's own, unchanged by the runtime, and the daemon's boot
// and `legion config check` refuse a `PATH`, the daemon's own and `runtime.tmux.pane_env`'s, that
// does not lead with `<state_dir>/bin`, where the wrappers a pane's `gh`, `git` and `jj` are
// written. `runtime.tmux.pane_env` may set `PATH`, which the pane's own command exports.
//
// A pane user (`runtime.tmux.pane_user`). A deployment may name the Unix user its panes run as,
// through a sudo rule the operator writes for `legion worker-shim`. Such a pane's `HOME`, `USER`
// and `LOGNAME` are that user's, it carries none of the daemon account's own names
// (`TMPDIR`, `MAIL`, `DBUS_SESSION_BUS_ADDRESS`, `SSH_AUTH_SOCK`, every `XDG_*`), and its
// `LEGION_STATE_DIR` is `<state_dir>/panes`, a directory of the pane user's own, rather than the
// daemon's state directory, which the pane user may pass through and not write: the plugin writes
// its stall-exit reports and its jj attribution files there. A pane under a pane user reaches the
// daemon's private tmux server for nothing, so it registers with no tmux place and, on Claude
// Code, no window title.
const tmuxPaneEnvironmentContract = 20261130223940

func init() {
	registerEntry(contractEntry{id: tmuxPaneEnvironmentContract, slug: "tmux-pane-environment"})
}
