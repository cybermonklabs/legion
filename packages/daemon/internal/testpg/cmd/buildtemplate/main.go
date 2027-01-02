// Command buildtemplate is the builder of a postgres_snapshot (bazel/postgres/snapshot.bzl) that holds
// the daemon's test template, and the templates of the builders it is given with it.
package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testpg/daemontemplate"
)

const usage = `usage: buildtemplate clock | SOCKET_DIRECTORY [BUILDER ...]
clock: print the Unix time for the snapshot server's clock: the latest of the daemon's newest
migration and the clock of each BUILDER.
SOCKET_DIRECTORY: run each BUILDER with it, then make the daemon's template on the server that
listens there.
A BUILDER takes the same one argument, as //packages/envoy/internal/dispatch/store/storetest/cmd/buildtemplate does.`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "buildtemplate: %v\n", err)
		os.Exit(1)
	}
}

func run(argument string, builders []string) error {
	if argument == "clock" {
		at, err := clock(builders)
		if err != nil {
			return err
		}
		fmt.Println(at.Unix())
		return nil
	}
	for _, builder := range builders {
		cmd := exec.Command(builder, argument)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s %s: %w", builder, argument, err)
		}
	}
	if err := daemontemplate.BuildSnapshot(argument); err != nil {
		return err
	}
	fmt.Printf("buildtemplate: built %s for the Bazel snapshot\n", daemontemplate.SnapshotName)
	return nil
}

func clock(builders []string) (time.Time, error) {
	at, err := daemontemplate.SnapshotTime()
	if err != nil {
		return time.Time{}, err
	}
	for _, builder := range builders {
		var stdout bytes.Buffer
		cmd := exec.Command(builder, "clock")
		cmd.Stdout, cmd.Stderr = &stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return time.Time{}, fmt.Errorf("%s clock: %w", builder, err)
		}
		seconds, err := strconv.ParseInt(strings.TrimSpace(stdout.String()), 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("%s clock printed %q, not Unix seconds", builder, stdout.String())
		}
		if theirs := time.Unix(seconds, 0); theirs.After(at) {
			at = theirs
		}
	}
	return at, nil
}
