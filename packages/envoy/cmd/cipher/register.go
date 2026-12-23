// packages/envoy/cmd/cipher/register.go
//
// cmdRegister implements "agent-secrets register [--wait SECONDS] [--session-id ID] [--projects
// KEYS] [--exec -- COMMAND [ARGS...]]": the one command a machine session (not an agent box)
// runs at launch to become a registered session root with agent-secrets-helper. With --exec the
// helper pins THIS process by pidfd, and the command execs as the very pid that was registered —
// shims/omp wraps omp this way, and omp becomes the session root every later `agent-secrets`
// invocation in its process tree signs through. The command also starts with OMP_SERVICE_REQUESTER
// naming the root the helper answered, that pid itself unless the register joined a session
// rooted elsewhere (withServiceRequester), which omp passes to the services its service broker
// runs for it, so the helper signs those as the session too. Without --exec the command names the
// session it runs inside, or the launcher above it, and the helper never pins this process, which
// ends with the command.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redact"
)

// helperConnectPatience is how long cmdRegister retries connecting to a still-starting helper
// before giving up (or, under --exec, warning and launching anyway) — the launch-ordering case
// tmux-resurrect hits at boot. The one file exec_wait_test.go adds to its build of agent-secrets
// (backoffHook) replaces it, so a row sees the give-up without waiting the whole patience;
// nothing else changes it.
var helperConnectPatience = 10 * time.Second

func cmdRegister(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("register", stderr)
	wait := flags.Int("wait", 0, "wait up to this many seconds for the helper to enroll the session (0 returns at once, as does a helper holding no launcher credential)")
	doExec := flags.Bool("exec", false, "after registering, exec the command that follows as this same process")
	sessionID := flags.String("session-id", "", "the omp session id this session keeps its broker identity under, across a restart of the helper or the machine")
	projectsFlag := flags.String("projects", "", "the Dispatch projects this session works on, project keys separated by spaces (\"PRIV CORE\"); default "+cipherclient.ProjectsVar)
	if err := flags.Parse(args); err != nil {
		return exitUsage(err)
	}
	if *wait < 0 || int64(*wait) > helper.MaxWaitSeconds {
		fmt.Fprintf(stderr, "agent-secrets register: --wait is whole seconds from 0 to %d %s\n", helper.MaxWaitSeconds, valueNotPrinted)
		return exitUsageError
	}
	projects, err := sessionProjectsFlag(*projectsFlag, flags)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets register: %v\n", err)
		return exitUsageError
	}
	command := flags.Args()
	if *doExec && len(command) == 0 {
		fmt.Fprintln(stderr, "agent-secrets register --exec needs -- COMMAND [ARGS...]")
		return exitUsageError
	}
	if !*doExec && len(command) > 0 {
		return refuseUnexpectedArgument(stderr, "register")
	}

	var path string
	if *doExec {
		var err error
		if path, err = exec.LookPath(command[0]); err != nil {
			fmt.Fprintf(stderr, "agent-secrets register: %v\n", err)
			return exitNotFound
		}
	}

	sock, named := helperSocket()
	if !named && !exists(sock) {
		fmt.Fprintf(stderr, "agent-secrets register: AGENT_SECRETS_HELPER_SOCK is unset and no helper socket is at %s (machine sessions only; an agent box has a key dir instead)\n", sock)
		return exitUsageError
	}

	req := helper.Request{WaitSeconds: *wait, Projects: projects}
	if *sessionID != "" {
		req.SessionID = sessionID
	}
	var launcherErr error
	if !*doExec {
		req.Attach = true
		req.RootPID, launcherErr = nearestLauncher()
	}

	resp, err := registerWithPatience(sock, req, helperConnectPatience)
	if !*doExec {
		if err != nil {
			fmt.Fprintf(stderr, "agent-secrets register: %v\n", err)
			if launcherErr != nil && !errors.Is(launcherErr, errNoLauncher) {
				fmt.Fprintf(stderr, "agent-secrets register: it named no session launcher, since finding one above this process failed: %v\n", launcherErr)
			}
			return 1
		}
		if resp.RootPID == 0 {
			fmt.Fprintf(stderr, "agent-secrets register: the agent-secrets-helper at %s did not attach the session to its launcher (it is from before this fix); restart it on this release, or relaunch the session under agent-secrets register --exec -- omp …\n", sock)
			return 1
		}
		if above, err := isAncestor(resp.RootPID); !above {
			why := ""
			if err != nil {
				why = fmt.Sprintf(" (reading this process's ancestry: %v)", err)
			}
			fmt.Fprintf(stderr, "agent-secrets register: the agent-secrets-helper at %s answered pid %d as the session's root, which is not an ancestor of this process%s, so that session is not this one; relaunch the session under agent-secrets register --exec -- omp …\n", sock, resp.RootPID, why)
			return 1
		}
		fmt.Fprintf(stdout, "%s\t%s\t%s\n", redact.OneLine(resp.RuntimeID), redact.OneLine(resp.EnrollmentID), redact.OneLine(resp.State))
		if resp.State == "refused" {
			fmt.Fprintf(stderr, "agent-secrets register: the broker refuses to enroll this session, and the helper asks no more: %s\n", resp.Error)
			return 1
		}
		if *wait > 0 && resp.State != "enrolled" {
			fmt.Fprintf(stderr, "agent-secrets register: not enrolled yet: %s\n", resp.Error)
			return 1
		}
		return 0
	}
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "agent-secrets: helper at %s unreachable (%v); this session has no secrets access until it is relaunched with the helper running\n", sock, err)
	case resp.State == "refused":
		fmt.Fprintf(stderr, "agent-secrets register: the broker refuses to enroll this session, and the helper asks no more (%s); launching anyway, with no secrets access\n", resp.Error)
	case *wait > 0 && resp.State != "enrolled" && resp.Code == helper.CodeNoCredential && resp.EnrollmentID != "":
		fmt.Fprintf(stderr, "agent-secrets register: launching anyway with the enrollment this session had, which the helper cannot replace if the broker has ended it until it holds a credential again: %v\n", noCredential(resp))
	case *wait > 0 && resp.State != "enrolled" && resp.Code == helper.CodeNoCredential:
		fmt.Fprintf(stderr, "agent-secrets register: launching anyway, and this session's agent-secrets calls fail until the helper holds a credential again: %v\n", noCredential(resp))
	case *wait > 0 && resp.State != "enrolled":
		fmt.Fprintf(stderr, "agent-secrets register: not enrolled yet (%s); launching anyway, and this session's secrets calls fail until the helper enrolls it\n", resp.Error)
	}
	root := 0
	if err == nil {
		root = resp.RootPID
	}
	env, err := withServiceRequester(os.Environ(), root)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets register: %v; launching anyway, and the helper signs for none of the services omp's service broker runs for this session\n", err)
	}
	if err := syscall.Exec(path, command, env); err != nil {
		fmt.Fprintf(stderr, "agent-secrets register: exec: %v\n", err)
		return exitCannotRun
	}
	return 0
}

// registerWithPatience retries the connection while the helper is absent (it may be starting
// with the user manager at boot), for patience at most, and retries a DRAINING answer (a helper
// install is about to restart) until the larger of patience and the --wait seconds has passed, so
// the session registers with the restarted helper rather than launching with no broker identity.
// req is the register request, its op set here.
func registerWithPatience(sock string, req helper.Request, patience time.Duration) (helper.Response, error) {
	req.Op = "register"
	start := time.Now()
	deadline := start.Add(patience)
	drainDeadline := start.Add(max(patience, time.Duration(req.WaitSeconds)*time.Second))
	for {
		resp, err := helper.Call(sock, req, time.Duration(req.WaitSeconds)*time.Second+10*time.Second)
		if err == nil {
			if !resp.OK {
				if resp.Code == helper.CodeDraining && time.Now().Before(drainDeadline) {
					time.Sleep(250 * time.Millisecond)
					continue
				}
				return resp, fmt.Errorf("%s: %s", resp.Code, resp.Error)
			}
			return resp, nil
		}
		if time.Now().After(deadline) {
			return helper.Response{}, err
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// sessionProjectsFlag is the projects a register or a helper enroll names: --projects when the
// command line sets it, AGENT_SECRETS_PROJECTS otherwise (cipherclient.TradeProjects), each read
// by the broker's own rule for a list (cipherclient.ParseProjectsSetting), so a list that is no
// list is refused, naming the setting and never the value, before the helper is asked.
func sessionProjectsFlag(raw string, flags *flagSet) ([]string, error) {
	if !flagGiven(flags, "projects") {
		return cipherclient.TradeProjects(os.Getenv)
	}
	return cipherclient.ParseProjectsSetting("--projects", raw)
}
