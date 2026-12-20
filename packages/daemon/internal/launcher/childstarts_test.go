// The walk loads the launcher and every package it imports from source and builds a call graph
// over the whole program, twice: without the race detector the test took 24 s at a 1.95 GB peak on
// a development host and 66 s at 2.34 GB in a pod, and the detector multiplies both. So the race
// build leaves this file out, and //packages/daemon/internal/launcher:launcher_norace_test, a build
// without the race detector, runs its test by name.

//go:build !race

package launcher

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/startwalk"
)

// launcherPackage is this package's import path, the one the launcher's process entry points are in.
const launcherPackage = "github.com/sjawhar/legion/daemon/internal/launcher"

// heldStart is one call of a process start the launcher's process may reach: how many call sites
// make it, and how its child is held from every reap of that process (the orphan reaper's passes,
// pidGuard.reapOrphans, and the controller pod's drain, pidGuard.reap), or why it never runs there.
type heldStart struct {
	sites int
	why   string
}

// heldStarts are those calls, each keyed by the function that makes it and the start it calls
// (startwalk.Start.Call). Any other start the walk reaches is one the reaper can take the exit of,
// which fails its own wait with `waitid: no child processes` (or under gVisor at times `wait: no
// child processes` or `waitid: no such process`). A count that changes fails too, in either
// direction, so a dependency that adds a start to a function already here, or a function here that
// no longer starts anything, is read again rather than let through on the old reason.
var heldStarts = map[string]heldStart{
	"(*" + launcherPackage + ".pidGuard).record -> (*os/exec.Cmd).Start":   {1, "the guard itself: it records the child's pid under the lock every reap holds"},
	"(*" + launcherPackage + ".roleProcess).start -> (*os/exec.Cmd).Start": {1, "a generation: its manager records the pid under its own lock as it starts it, and the orphan reaper skips every manager's child"},
	launcherPackage + ".runRoleShim -> (*os/exec.Cmd).Start":               {1, "role-init's shim, in role-init's own process: role-init's reaper skips its pid"},
	// A review role's role-init fills the launch commits the shared object store lacks
	// (prepareReviewObjects) with the workspace package's runner, started through roleSetupStarter,
	// before it starts the shim, and role-init reaps nothing until the shim runs (runRoleShim's
	// loop), so no reap can take the exit of a git it waits for.
	launcherPackage + ".roleSetupStarter -> (*os/exec.Cmd).Start": {1, "each review role's launch-commit fetch, made by role-init before runRoleShim, whose loop is role-init's first reap"},
	// The launcher's workspace read runs its jj in a process of its own, `legion launcher
	// workspace-read`, PID 1 of its own PID namespace, which reaps nothing: the launcher's process
	// never calls nestedReadStarter, and the walk reaches it only as a Starter procgroup.Run may be
	// handed.
	launcherPackage + ".nestedReadStarter -> (*os/exec.Cmd).Start": {1, "the workspace read's jj, in workspace-read's own process, which reaps no child (WorkspaceRead)"},
	// The session proxy's Cloud SQL connector reaches Google's credential and client-certificate
	// code, which can start a helper the machine's own configuration names. A pod names none: it
	// signs in as its own identity from the metadata server.
	"(*cloud.google.com/go/auth/internal/transport/cert.secureConnectSource).getClientCertificate -> (*os/exec.Cmd).Output": {1, "SecureConnect's certificate command, which runs only where ~/.secureConnect/context_aware_metadata.json names one; no pod holds that file"},
	"(*google.golang.org/api/internal/cert.secureConnectSource).getClientCertificate -> (*os/exec.Cmd).Output":              {1, "SecureConnect's certificate command, which runs only where ~/.secureConnect/context_aware_metadata.json names one; no pod holds that file"},
	"github.com/googleapis/enterprise-certificate-proxy/client.Cred -> (*os/exec.Cmd).Start":                                {1, "the enterprise certificate signer, which runs only where gcloud's certificate_config.json names one; no pod holds that file"},
	"(cloud.google.com/go/auth/credentials/internal/externalaccount.runtimeEnvironment).run -> (*os/exec.Cmd).Run":          {1, "an external-account credential's executable, which runs only for such a credentials file and GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES=1; a pod has neither"},
	"(golang.org/x/oauth2/google/externalaccount.runtimeEnvironment).run -> (*os/exec.Cmd).Run":                             {1, "an external-account credential's executable, which runs only for such a credentials file and GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES=1; a pod has neither"},
}

// The launcher's process — `legion launcher`, and `legion launcher role-init` in a role's
// namespaces — is its PID namespace's PID 1, which reaps every exited child it does not hold, so
// every child that process starts and waits for itself must start where no reap takes it: through
// pidGuard (a procgroup.Starter of the guard's), or as a generation its manager records. The
// leak-check install's run of the check once started with a bare cmd.Run, and the reaper took its
// exit before the install's own wait could. This check walks the call graph from launcher.Run and
// launcher.RoleInit and fails on every start it reaches that heldStarts does not hold, naming the
// call site and a path to it. A start through procgroup.NoReaper counts as such a start: it is
// where the walk ends up when code the launcher reaches is handed the start of a process that does
// not reap.
//
// The walk is internal/startwalk's: variable type analysis over the program, with its rules for
// the callbacks the standard library makes and for functions stored in package variables.
func TestEveryChildTheLaunchersProcessWaitsForStartsWhereNoReapTakesIt(t *testing.T) {
	t.Parallel()
	t.Run("this tree", func(t *testing.T) {
		sites := map[string][]startwalk.Start{}
		for _, start := range launcherProcessStarts(t, nil) {
			sites[start.Call()] = append(sites[start.Call()], start)
		}
		for call, starts := range sites {
			held, ok := heldStarts[call]
			switch {
			case !ok:
				for _, start := range starts {
					t.Errorf("%s starts a process outside the guard (%s at %s), so PID 1's reaper can take its exit; start it through pidGuard (a procgroup.Starter of the guard's), or add it to heldStarts with why no reap takes it. Reached by: %s",
						start.Caller, start.Callee, start.Site, start.Path)
				}
			case len(starts) != held.sites:
				t.Errorf("heldStarts allows %s at %d call sites, and the walk reaches %d: %v; read them again and set the count", call, held.sites, len(starts), starts)
			}
		}
		for call := range heldStarts {
			if len(sites[call]) == 0 {
				t.Errorf("heldStarts allows %s, which the walk no longer reaches. Remove it only if the code that started it is gone: if that code is still there, the walk has gone blind to it", call)
			}
		}
	})
}

// launcherProcessStarts walks the launcher's process from launcher.Run and launcher.RoleInit, with
// overlay (file contents in place of the files on disk), and answers every call outside the
// standard library of a process start it reaches, one per call site.
func launcherProcessStarts(t *testing.T, overlay map[string][]byte) []startwalk.Start {
	t.Helper()
	starts, err := startwalk.Walk(".", overlay,
		startwalk.Root{Path: launcherPackage, Func: "Run"}, startwalk.Root{Path: launcherPackage, Func: "RoleInit"})
	if err != nil {
		t.Fatal(err)
	}
	return starts
}
