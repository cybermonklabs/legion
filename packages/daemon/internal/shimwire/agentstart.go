package shimwire

import (
	"slices"
	"strconv"
	"strings"
)

const AgentStartName = "legion-start"
const agentExec = "exec \"$@\"\n"
const agentSetupBlock = `n=$1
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

// AgentStartScript finishes the daemon's preparation script with setup and the final agent exec.
func AgentStartScript(prefix string) string { return prefix + agentSetupBlock + agentExec }

// SplitAgentStart separates the daemon's wrapped argv after the worker-shim separator.
// Preparation receives its own positional words and cannot run the agent's final exec.
func SplitAgentStart(argv []string, entry string) (prepare, agent []string, ok bool) {
	if entry == "" || len(argv) == 0 {
		return nil, nil, false
	}
	if argv[0] == entry {
		return nil, slices.Clone(argv), true
	}
	const firstWord = 5
	if len(argv) <= firstWord || argv[0] != "/bin/sh" || argv[1] != "-c" || argv[3] != AgentStartName {
		return nil, nil, false
	}
	script := argv[2]
	if !strings.HasPrefix(script, "set -eu\n") || !strings.HasSuffix(script, agentSetupBlock+agentExec) {
		return nil, nil, false
	}
	n, err := strconv.Atoi(argv[4])
	if err != nil || n < 0 || n >= len(argv)-firstWord || strconv.Itoa(n) != argv[4] || argv[firstWord+n] != entry {
		return nil, nil, false
	}
	prepare = slices.Clone(argv[:firstWord+n])
	prepare[2] = strings.TrimSuffix(script, agentExec)
	return prepare, slices.Clone(argv[firstWord+n:]), true
}
