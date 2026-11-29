package shimwire

import "github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"

// The start wrapper is the script a role's agent argv runs in when its launch has work to do before
// the agent starts: the daemon renders the argv (internal/runtime/sandbox's startArgv),
// `/bin/sh -c <StartScript> legion-start <n> <setup…> <agent…>`, and the role's shim runs it as its
// child. The script is built here, in a package the pod's own code imports too, so that
// internal/launcher's tests run the very text the daemon renders.

// setupBlock runs the deployment's setup command (runtime.kubernetes.setup), whose words are the
// wrapper's positional parameters after their count: $1 is the count n, the n words after it the
// command, and the rest the agent's argv. It shifts the count away, runs the first n words in a
// subshell that keeps only them as its "$@" and execs them, with stdin from /dev/null, so the
// command never reads the RPC frames the shim writes to the agent, and stdout on stderr, so it
// never writes into the frame stream the shim reads. A command that exits non-zero ends the
// wrapper with its status before Oh My Pi starts, after a line naming the status; otherwise its n
// words are shifted away and "$@" is the agent's argv alone. A count of 0 runs nothing.
const setupBlock = `n=$1
shift
if [ "$n" -gt 0 ]; then
  (
    i=0
    for word do
      if [ "$i" -eq 0 ]; then set --; fi
      [ "$i" -lt "$n" ] || break
      set -- "$@" "$word"
      i=$((i + 1))
    done
    exec "$@"
  ) </dev/null 1>&2 || {
    status=$?
    echo "legion setup: runtime.kubernetes.setup exited $status; not starting Oh My Pi" >&2
    exit "$status"
  }
  shift "$n"
fi
`

// startExec is the wrapper's last line: its exec into the agent's argv, which is all that is left
// of its positional parameters by then.
const startExec = `exec "$@"` + "\n"

// nestUnder is the command a nested wrapper runs its work under: util-linux's unshare, which makes
// a user namespace nested under the shim's and maps the current uid and gid, 1000 in a role's, to
// themselves. It is called by its path in the worker image, as the installs call flock and bun, and
// the image's build holds unshare to that path (packages/daemon/docker/worker.Dockerfile).
const nestUnder = "/usr/bin/unshare --user --map-current-user --"

// StartScript is the start wrapper's script: `set -eu`, then first, the blocks a launch runs before
// the setup command (the Claude Code install and the plugin install, "" for none), then the setup
// command (setupBlock), then `exec "$@"` into the agent's argv, which runs only once everything
// before it has succeeded, so that the shim's child is the agent itself from then on. The script
// reads its positional parameters as startArgv lays them out: the setup command's word count, its
// words, and then the agent's argv. The setup words are never quoted into the script, so the shell
// never parses them again.
//
// nested is the start of a microVM pod's role. There, the work before the exec (first and the setup
// command) runs in a user namespace nested under the shim's (nestUnder), and the wrapper execs the
// agent in the shim's own namespace. The reason: a process that the work leaves running lives to
// the end of the generation, and a role can change what a later generation's setup command runs.
// In a gVisor pod, Yama refuses such a process ptrace access to the agent, because the process is
// not the agent's ancestor. A microVM guest has no Yama, and the agent is made not dumpable only by
// its own preload, after its exec. Not being dumpable refuses only access that starts after the
// prctl: a tracer attached to the wrapper before its exec stays attached to the agent, and a
// descriptor of the agent's /proc/<pid>/mem opened before the preload ran stays open. A process of
// the nested namespace holds no CAP_SYS_PTRACE in the shim's namespace, so the kernel refuses it
// every ptrace access to the wrapper and to the agent, before the exec and after it, whatever the
// agent's dumpable state (cap_ptrace_access_check, Linux's security/commoncap.c). The nested shell
// gets the wrapper's own $0 and parameters, so it names itself as the wrapper does and reads the
// same words. It runs with stdin from /dev/null and stdout on stderr, so no process the work leaves
// holds the RPC frames the shim writes to the agent or the frame stream the shim reads. A failure
// of the work exits the nested shell non-zero, after the setup block's own line where the setup
// command failed, and `set -e` makes that status the wrapper's exit. Otherwise the wrapper shifts
// the count and the setup words away itself, and execs the agent.
func StartScript(first string, nested bool) string {
	work := "set -eu\n" + first + setupBlock
	if !nested {
		return work + startExec
	}
	return "set -eu\n" +
		nestUnder + " /bin/sh -c " + shellprefix.Literal(work) + ` "$0" "$@" </dev/null 1>&2` + "\n" +
		`shift "$(($1 + 1))"` + "\n" +
		startExec
}
