// Command launch-adapter is the launch adapter: the `legion` a real-process proof's Sandbox runtime
// names (its sandbox.Options' Tools.Legion), so the real launcher of the daemon package's idle rig
// starts it as every role's process, outside any pod. A driver builds it from this checkout with
// `go build ./internal/daemon/testdata/launch-adapter/` (run in packages/daemon); it runs no copy
// of the test binary.
//
// The start command the runtime renders names the pod's own paths (/legion/…, /opt/legion/…,
// /var/run/legion/… and /usr/local/bin/bun), which a host does not have. For each launch the
// adapter:
//
//  1. reads LEGION_ISSUE and LEGION_ROLE from the launch's environment, which the runtime's
//     single-role launch sets;
//  2. reads the mapping file LEGION_E2E_LAUNCH_ADAPTER_MAP names, and refuses the launch, exit 1,
//     naming the issue and the role, where it holds no entry for both;
//  3. refuses it where the entry's pod root does not link /var/run/legion/private to the private
//     directory the entry names, which it reads as a link and never through: the boot token's file
//     is there, and the adapter never opens it;
//  4. rewrites the command by one rule: the pod root is put in front of each argument, each
//     environment value and each word of the `/bin/sh -c` start script that starts with /legion/,
//     /opt/legion/ or /var/run/legion/ or is /usr/local/bin/bun, and argv[0], this program, becomes
//     the real `legion` the mapping names, built from this checkout;
//  5. compares the rewritten command with the original token by token, and refuses the launch,
//     exit 1, naming the place and the kind of the first token that is anything but that rule
//     applied (internal/testlaunch's Compare), and naming no value;
//  6. writes the original and the rewritten command, with each credential of the argv redacted and
//     each environment value masked but those of the launch's names and the role's directories
//     (testlaunch.Diff), and each token the rewrite changed, into the directory the mapping names
//     as diffs (testlaunch.WriteDiff); the comparison of step 5 reads the whole command, unmasked;
//  7. execs the rewritten command (syscall.Exec), so the launcher's child is the real `legion
//     worker-shim`.
//
// It computes no contract, reads no package manifest and chooses no extension path: the image
// directory a pod's root links follows from the pod's image alone, which the driver knows.
//
// The mapping file is one JSON document, which the driver replaces whole as each pod becomes Ready
// (testlaunch.Mapping, WriteMapping):
//
//	{
//	  "legion": "<the real legion built from this checkout>",
//	  "diffs": "<the directory each launch's diff is written into, beside the run's evidence>",
//	  "pods": [
//	    {"issue": "<LEGION_ISSUE>", "role": "<LEGION_ROLE>", "root": "<the pod root>", "private": "<the role's private directory>"}
//	  ]
//	}
//
// A pod root holds the pod paths a launch names: opt/legion/pi-envoy and opt/legion/pi-legion, the
// pod image's packed plugin builds; var/run/legion/private, a link to the private directory of the
// role's launcher; legion, the issue's volume, with scratch, go and the workspace the launch names
// under workspaces; and usr/local/bin/bun, a link to the run's bun
// (packages/daemon/internal/daemon/launch_adapter_rig_test.go makes it). A host path the runtime is
// configured with that starts with one of the four prefixes would be moved too, so a driver keeps
// its own files, the agent's executable among them, outside them.
package main

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testlaunch"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "launch-adapter:", err)
		os.Exit(1)
	}
}

func run() error {
	issue, role := os.Getenv("LEGION_ISSUE"), os.Getenv("LEGION_ROLE")
	refuse := func(err error) error {
		return fmt.Errorf("refusing the launch of issue %q role %q: %w", issue, role, err)
	}
	path := os.Getenv(testlaunch.MapVariable)
	if path == "" {
		return refuse(errors.New(testlaunch.MapVariable + " is unset; it names the mapping file the driver writes"))
	}
	mapping, err := testlaunch.ReadMapping(path)
	if err != nil {
		return refuse(err)
	}
	pod, ok := mapping.Pod(issue, role)
	if !ok {
		return refuse(fmt.Errorf("the mapping %s holds no entry for that issue and role", path))
	}
	if err := pod.CheckPrivate(); err != nil {
		return refuse(err)
	}
	original := testlaunch.Command{Argv: os.Args, Env: os.Environ()}
	rewritten := testlaunch.Rewrite(original, pod.Root, mapping.Legion)
	if err := testlaunch.Compare(original, rewritten, pod.Root, mapping.Legion); err != nil {
		return refuse(fmt.Errorf("the rewritten command is more than the pod root put in front of each pod path: %w", err))
	}
	diff := testlaunch.NewDiff(pod, original, rewritten)
	file, err := testlaunch.WriteDiff(mapping.Diffs, diff)
	if err != nil {
		return refuse(err)
	}
	fmt.Fprintf(os.Stderr, "launch-adapter: issue %s role %s generation %s: %d tokens changed, under the pod root %s; diff %s\n",
		issue, role, diff.Generation, len(diff.Changed), pod.Root, file)
	if err := syscall.Exec(rewritten.Argv[0], rewritten.Argv, rewritten.Env); err != nil {
		return refuse(fmt.Errorf("exec %s: %w", rewritten.Argv[0], err))
	}
	return nil
}
