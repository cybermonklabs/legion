package daemon

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/promptrefs"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

var imageRoles = append(slices.Clone(claim.Roles), claim.RoleController)

type roleFiles struct {
	role      claim.Role
	root      string
	names     promptrefs.Names
	described string
}

func (g pluginGate) readRoleFiles() ([]roleFiles, error) {
	staged, err := filepath.Abs(g.roleFiles)
	if err != nil {
		return nil, fmt.Errorf("%s: resolve the role files %s: %w", g.label(), g.roleFiles, err)
	}
	own := prompts.RolePromptFiles()
	var roles []roleFiles
	var missing []string
	for _, role := range imageRoles {
		root := filepath.Join(staged, string(role), "omp")
		info, err := os.Stat(root)
		switch {
		case errors.Is(err, fs.ErrNotExist), err == nil && !info.IsDir():
			missing = append(missing, string(role))
			continue
		case err != nil:
			return nil, fmt.Errorf("%s: the role files of the %s in %s cannot be read: %w", g.label(), role, root, err)
		}
		names := roleNames(g.roleReferences, role, own)
		for _, kind := range [...]string{"skills", "agents"} {
			if err := names.Collect(staged, filepath.Join(root, kind)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("%s: the role files of the %s in %s have %s that cannot be read: %w", g.label(), role, root, kind, err)
			}
		}
		roles = append(roles, roleFiles{role: role, root: root, names: names,
			described: "with the role files of the " + string(role) + " in " + root + ", as its pod has them"})
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%s: the worker image holds no plugin, and %s holds no <role>/omp for the %s, where a role's Oh My Pi then gets its skills and task agents from: %s",
			g.label(), staged, strings.Join(missing, ", "), rebuildImage)
	}
	return roles, nil
}

func roleNames(references promptrefs.Names, role claim.Role, own map[claim.Role][]string) promptrefs.Names {
	counts := func(file string) bool {
		if slices.Contains(own[role], file) {
			return true
		}
		for _, files := range own {
			if slices.Contains(files, file) {
				return false
			}
		}
		return true
	}
	names := promptrefs.New()
	for _, kind := range promptrefs.Kinds {
		for name, files := range references[kind] {
			if kept := slices.DeleteFunc(slices.Clone(files), func(file string) bool { return !counts(file) }); len(kept) > 0 {
				names[kind][name] = kept
			}
		}
	}
	return names
}

func (g pluginGate) verifyRoleFiles(ctx context.Context) error {
	roles, err := g.readRoleFiles()
	if err != nil {
		return err
	}
	dir, probe, err := g.writeProbe("legion-names-probe-", pluginLoadProbe)
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	var refusals []error
	for _, files := range roles {
		check := promptCheck{names: files.names, skipAgentModels: g.skipAgentModels, remedy: rebuildImage}
		if err := bootprobe.Run(ctx, "OMP launch", g.retry, g.log, func(ctx context.Context) bootprobe.Outcome {
			return g.probeNames(ctx, probe, files, check)
		}); err != nil {
			if ctx.Err() != nil {
				return err
			}
			refusals = append(refusals, err)
		}
	}
	if err := errors.Join(refusals...); err != nil {
		return err
	}
	g.log.Info("boot gate: Oh My Pi starts without plugins, and each role finds in its own files each skill and task agent that its prompts and files name",
		"looked", g.roleFiles, "roles", len(roles))
	return nil
}

func (g pluginGate) probeNames(ctx context.Context, probe string, files roleFiles, check promptCheck) bootprobe.Outcome {
	exports := append(check.assignments(), promptRootsVariable+"="+shellprefix.Word(files.root))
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
