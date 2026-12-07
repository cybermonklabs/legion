package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/pgdsn"
)

// settingsLinePrefix begins the one line each clone prints after its shape-seed line, once it made
// the database: `shape-seed-settings {json}` (settingsLine).
const settingsLinePrefix = "shape-seed-settings "

// cloneStep is one run of the clone step, `dispatch-seed --clone-from <template> --database-url
// <url> [--replace]`: the database the URL names, made a copy of a shape's template, which the
// template step made on the same server (templateStep) and named in its hand-off file. The browser
// harness makes each stack's database with it.
type cloneStep struct {
	template    string
	databaseURL string
	replace     bool
}

// run runs the step and answers its exit status: 0 where it made the database, 1 where it failed,
// refused a database that exists or passed a bound, and 2 where the template is no shape's or the
// URL names no database. It runs under the clone step's bound of the template's shape (shapeBounds,
// times DISPATCH_SEED_BOUND_SCALE), from its start, and once it made the database prints its
// shape-seed line, with the bytes of the template, and then its shape-seed-settings line
// (readSettingsLine); a step past a bound then names it on stderr and exits 1, and a step that
// cannot read those settings prints no settings line, names why on stderr and exits 1.
func (s cloneStep) run(ctx context.Context, stdout, stderr io.Writer) int {
	shape, ok := shapeOfTemplate(s.template)
	if !ok {
		fmt.Fprintf(stderr, "dispatch-seed: --clone-from %q names no shape's template, dispatch_shape_<shape>_<16 hex> of a shape among %s\n", s.template, strings.Join(shapeNames(), ", "))
		return 2
	}
	scale, err := boundScale()
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
		return 2
	}
	server, err := url.Parse(s.databaseURL)
	if err != nil {
		fmt.Fprintln(stderr, "dispatch-seed: --database-url does not parse")
		return 2
	}
	target := strings.TrimPrefix(server.Path, "/")
	if target == "" || strings.Contains(target, "/") {
		fmt.Fprintln(stderr, "dispatch-seed: --database-url names no database for --clone-from to make")
		return 2
	}
	if _, isTemplate := shapeOfTemplate(strings.TrimSuffix(target, buildingSuffix)); isTemplate {
		fmt.Fprintf(stderr, "dispatch-seed: --database-url names %s, a shape's template, which a clone never makes or replaces\n", target)
		return 2
	}

	step := startStep(shape, stepClone, shapeBounds[shape], scale)
	bounded, cancel := context.WithDeadline(ctx, step.deadline())
	defer cancel()
	var made bool
	_, err = takeStepSlot(bounded, *server, shape, stepClone)
	var conn *pgx.Conn
	if err == nil {
		conn, err = connectServer(bounded, *server, "--database-url")
	}
	if err == nil {
		defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
		step.readDisk(bounded, conn)
		made, err = s.clone(bounded, conn, target)
	}
	took := time.Since(step.began)
	var over bool
	if made {
		over = step.report(stdout, stderr, target, took, databaseBytes(ctx, conn, s.template))
	} else {
		over = step.overTime(stderr, took)
	}
	if made && err == nil {
		var line settingsLine
		if line, err = readSettingsLine(bounded, s.databaseURL, shape, target); err == nil {
			line.print(stdout)
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "dispatch-seed: %v\n", err)
	}
	if over || err != nil {
		return 1
	}
	return 0
}

// clone makes target on conn's server a copy of the template's files, and answers whether it made
// it. It takes the template's hold while it copies, so no sweep drops the template under it
// (sweepShapeTemplates). With --replace it first drops target with no FORCE (docs/testing.md), and
// without it refuses a target that exists, naming it. The copy runs with JIT off, as each database
// a seed makes does and as production's does.
func (s cloneStep) clone(ctx context.Context, conn *pgx.Conn, target string) (bool, error) {
	if _, err := conn.Exec(ctx, lockShared, shapeHoldClass, s.template); err != nil {
		return false, fmt.Errorf("take the hold on %s: %w", s.template, err)
	}
	// A connection the bound closed took the hold with it, and the release fails on it.
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), unlockShared, shapeHoldClass, s.template) }()
	if s.replace {
		if err := execWhileInUse(ctx, conn, "drop database if exists "+identifier(target)); err != nil {
			return false, fmt.Errorf("drop %s before the clone: %w", target, err)
		}
	} else if exists, err := databaseExists(ctx, conn, target); err != nil {
		return false, err
	} else if exists {
		return false, fmt.Errorf("the database %s exists: --clone-from makes a database the server does not hold, and --replace drops it first", target)
	}
	if err := execWhileInUse(ctx, conn, cloneStatement(target, s.template)); err != nil {
		return false, fmt.Errorf("clone %s into %s: %w", s.template, target, err)
	}
	if _, err := conn.Exec(ctx, testdb.WithoutJIT(identifier(target))); err != nil {
		return true, fmt.Errorf("turn JIT off on %s: %w", target, err)
	}
	return true, nil
}

// settingsLine is one shape-seed-settings line: the shape and the database the clone made, and
// three server settings a measure on that database rests on, each as SHOW answers it on a
// connection to the database that carries the store's session settings, as each connection a
// Dispatch server opens there does. The browser harness sets shared_buffers and
// max_parallel_workers_per_gather by shape (packages/dispatch/e2e/harness-postgres.ts), and jit is
// off under every shape: the store's session settings and the clone's database
// (testdb.WithoutJIT) both set it.
type settingsLine struct {
	Shape                       string `json:"shape"`
	Database                    string `json:"database"`
	SharedBuffers               string `json:"shared_buffers"`
	JIT                         string `json:"jit"`
	MaxParallelWorkersPerGather string `json:"max_parallel_workers_per_gather"`
}

// readSettingsLine reads the settingsLine of target, the database of shape that databaseURL names,
// through a connection of its own opened from store.ConnConfig, under ctx. A connect or a SHOW that
// fails is its error, naming the setting.
func readSettingsLine(ctx context.Context, databaseURL, shape, target string) (settingsLine, error) {
	config, err := store.ConnConfig(databaseURL)
	if err != nil {
		return settingsLine{}, err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return settingsLine{}, pgdsn.ConnectError("--database-url", databaseURL, err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	line := settingsLine{Shape: shape, Database: target}
	for _, setting := range []struct {
		name  string
		value *string
	}{
		{"shared_buffers", &line.SharedBuffers},
		{"jit", &line.JIT},
		{"max_parallel_workers_per_gather", &line.MaxParallelWorkersPerGather},
	} {
		if err := conn.QueryRow(ctx, "show "+setting.name).Scan(setting.value); err != nil {
			return settingsLine{}, fmt.Errorf("read SHOW %s on %s for its shape-seed-settings line: %w", setting.name, target, err)
		}
	}
	return line, nil
}

// print prints the line to stdout.
func (l settingsLine) print(stdout io.Writer) {
	encoded, err := json.Marshal(l)
	if err != nil {
		// A settingsLine holds strings alone, which always encode.
		panic("dispatch-seed: encode a shape-seed-settings line: " + err.Error())
	}
	fmt.Fprintf(stdout, "%s%s\n", settingsLinePrefix, encoded)
}
