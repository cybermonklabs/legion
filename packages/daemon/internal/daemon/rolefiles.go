package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

type roleFiles struct {
	roots     []string
	names     promptrefs.Names
	described string
}

func (g pluginGate) readRoleFiles() (roleFiles, error) {
	staged, err := filepath.Abs(g.roleFiles)
	if err != nil {
		return roleFiles{}, fmt.Errorf("%s: resolve the role files %s: %w", g.label(), g.roleFiles, err)
	}
	roots, err := filepath.Glob(filepath.Join(staged, "*", "omp"))
	if err != nil {
		return roleFiles{}, fmt.Errorf("%s: look for role files in %s: %w", g.label(), staged, err)
	}
	if len(roots) == 0 {
		return roleFiles{}, fmt.Errorf("%s: the worker image holds no plugin, and %s holds no <role>/omp, where a role's Oh My Pi then gets its skills and task agents from: %s", g.label(), staged, rebuildImage)
	}
	names := promptrefs.New()
	for _, root := range roots {
		for _, kind := range [...]string{"skills", "agents"} {
			if err := names.Collect(staged, filepath.Join(root, kind)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return roleFiles{}, fmt.Errorf("%s: the role files in %s have %s that cannot be read: %w", g.label(), root, kind, err)
			}
		}
	}
	return roleFiles{roots: roots, names: names, described: "with the role files in " + staged + ", as a role in a pod has them"}, nil
}

func (g pluginGate) verifyRoleFiles(ctx context.Context) error {
	files, err := g.readRoleFiles()
	if err != nil {
		return err
	}
	files.names.Merge(g.roleReferences)
	check := promptCheck{names: files.names, skipAgentModels: g.skipAgentModels, remedy: rebuildImage}
	dir, probe, err := g.writeProbe("legion-names-probe-", pluginLoadProbe)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if err := bootprobe.Run(ctx, "OMP launch", g.retry, g.log, func(ctx context.Context) bootprobe.Outcome {
		return g.probeNames(ctx, probe, files, check)
	}); err != nil {
		return err
	}
	g.log.Info("boot gate: Oh My Pi starts without plugins and finds each skill and task agent that the prompts of the roles name", "looked", files.described)
	return nil
}

func (g pluginGate) probeNames(ctx context.Context, probe string, files roleFiles, check promptCheck) bootprobe.Outcome {
	exports := append(check.assignments(), promptRootsVariable+"="+shellprefix.Word(strings.Join(files.roots, ":")))
	r, err := g.run(ctx, `export `+strings.Join(exports, " ")+`; exec `+omplaunch.WithPrefix(g.prefix, g.invocation)+` models `+discoveryFlags+` --json >/dev/null`, probe)
	if err != nil {
		return bootprobe.Outcome{Refusal: fmt.Errorf("%s: run the OMP launch probe: %w", g.label(), err)}
	}
	shown := omplaunch.WithPrefixShown(g.prefix, g.invocation)
	answered := strings.Contains(r.output, loadedMarker) || strings.Contains(r.output, notLoadedMarker)
	switch {
	case r.timedOut:
		return bootprobe.Outcome{Detail: r.killed(shown, g.timeout)}
	case r.exit == 0 && answered:
		if err := check.refusal(r.output, files.described); err != nil {
			return bootprobe.Outcome{Refusal: err}
		}
		return bootprobe.Outcome{Passed: true}
	case answered:
		return bootprobe.Outcome{Detail: r.tail}
	case r.exit != 0:
		return bootprobe.Outcome{Refusal: errors.New(r.quoting(fmt.Sprintf("OMP launch probe failed (%s) for launch command %q", r.end, shown)))}
	}
	return bootprobe.Outcome{Refusal: errors.New(r.quoting(fmt.Sprintf("the OMP launch command %q loaded no extension that --extension names", shown)))}
}
