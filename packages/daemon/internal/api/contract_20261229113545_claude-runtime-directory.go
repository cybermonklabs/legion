package api

// 20261229113545 claude-runtime-directory: mainEnvironment (runtime/sandbox) tells a role the
// runtime launches on Claude Code, and no other role, XDG_RUNTIME_DIR=/var/run/legion/state/claude-run,
// its own state directory under the fixed root, and that role's start wrapper makes the directory
// with mode 0700 before Claude Code starts. Why: Claude Code 2.1.339 and later refuse a mod socket
// whose link count is not 1, and gVisor's 9p, which carries the issue volume, reports two for every
// socket, so a socket under the role's CLAUDE_CONFIG_DIR leaves the role with no mod, no live view
// and no btw.
//
// A role's environment is part of the daemon API contract (version.go), so this adds an entry
// even though no HTTP request, answer or settings shape changes. The runtime owns the name, so
// pod.env, launch specs and provider keys cannot replace it, for every backend and not for Claude
// Code's roles alone: one rule for all, and no deployment sets the name today. An older worker
// under this daemon ignores the variable and puts its socket where it did before.
const claudeRuntimeDirectoryContract = 20261229113545

func init() {
	registerEntry(contractEntry{id: claudeRuntimeDirectoryContract, slug: "claude-runtime-directory"})
}
