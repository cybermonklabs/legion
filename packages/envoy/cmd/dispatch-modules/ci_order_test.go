package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func TestCurrentModuleOrder(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	if srcdir := os.Getenv("TEST_SRCDIR"); srcdir != "" {
		root = t.TempDir()
		if err := runfilesRepository(root, filepath.Join(srcdir, os.Getenv("TEST_WORKSPACE")), os.Getenv("MODULE_ORDER_SKELETON")); err != nil {
			t.Fatal(err)
		}
		if err := checkSkippedAliases(root, os.Getenv("MODULE_ORDER_SKIPPED_ALIASES")); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := checkRepository(repo, false, t.Output()); err != nil {
		t.Fatal(err)
	}
}

func runfilesRepository(root, runfiles, skeleton string) error {
	sourceFiles := 0
	lay := func(dir, skip string, countSources bool) error {
		return filepath.WalkDir(dir, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(dir, name)
			switch {
			case err != nil:
				return err
			case rel == ".":
				return nil
			case rel == skip && entry.IsDir():
				return fs.SkipDir
			case rel == skip:
				return nil
			case entry.IsDir():
				return os.MkdirAll(filepath.Join(root, rel), 0o755)
			}
			if countSources && strings.HasPrefix(filepath.ToSlash(rel), tables.EnvoyTree+"/") && tables.IsNonTestGo(rel) {
				sourceFiles++
			}
			data, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			out, err := os.OpenFile(filepath.Join(root, rel), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				return err
			}
			_, err = out.Write(data)
			return errors.Join(err, out.Close())
		})
	}
	tree, err := filepath.EvalSymlinks(filepath.Join(runfiles, skeleton))
	if err != nil {
		return err
	}
	if err := lay(tree, "", true); err != nil {
		return err
	}
	if sourceFiles == 0 {
		return fmt.Errorf("the import skeleton holds no non-test Go source under %s", tables.EnvoyTree)
	}
	return lay(runfiles, filepath.FromSlash(skeleton), false)
}

func checkSkippedAliases(root, metadata string) error {
	if metadata == "" {
		return fmt.Errorf("MODULE_ORDER_SKIPPED_ALIASES is required")
	}
	var aliases []string
	if err := json.Unmarshal([]byte(metadata), &aliases); err != nil {
		return fmt.Errorf("read skipped source aliases: %w", err)
	}
	if aliases == nil {
		return fmt.Errorf("skipped source aliases must be a JSON array")
	}
	for _, alias := range aliases {
		if !fs.ValidPath(alias) || !strings.HasPrefix(alias, tables.EnvoyTree+"/") || strings.Contains(alias, "\\") {
			return fmt.Errorf("invalid skipped source alias %q", alias)
		}
	}
	if len(aliases) == 0 {
		return nil
	}
	set, err := tables.ReadModules(os.DirFS(root))
	if err != nil {
		return err
	}
	var problems []error
	for _, alias := range aliases {
		if pattern := tables.PackageRootThrough(alias); pattern != "" {
			problems = append(problems, fmt.Errorf("implicit package root %q may read through skipped source alias %q; the CI input tree cannot represent that source", pattern, alias))
		}
	}
	for _, claim := range set.ModuleClaims() {
		for _, alias := range aliases {
			if claimCrossesAlias(claim, alias) {
				problems = append(problems, fmt.Errorf("%s.md: claim %q may read through skipped source alias %q; the CI input tree cannot represent that claimed source", claim.Note, claim.Path, alias))
			}
		}
	}
	return errors.Join(problems...)
}

func claimCrossesAlias(claim tables.ModuleClaim, alias string) bool {
	parts := strings.Split(claim.Path, "/")
	aliasParts := strings.Split(alias, "/")
	if len(parts) < len(aliasParts) {
		return false
	}
	for i, part := range aliasParts {
		if parts[i] == part {
			continue
		}
		if claim.Kind != tables.GlobClaim {
			return false
		}
		matched, err := path.Match(parts[i], part)
		if err == nil && !matched {
			return false
		}
	}
	return true
}

func TestModuleOrderInputsRequireSource(t *testing.T) {
	t.Parallel()
	for _, source := range []bool{false, true} {
		t.Run(fmt.Sprintf("source=%t", source), func(t *testing.T) {
			t.Parallel()
			runfiles := t.TempDir()
			const skeleton = "bazel/go/workspace_import_skeleton"
			base := filepath.Join(runfiles, skeleton, tables.EnvoyTree)
			if err := os.MkdirAll(base, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(base, "go.mod"), []byte("module example.com/fixture\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if source {
				if err := os.WriteFile(filepath.Join(base, "app.go"), []byte("package app\n\nimport \"fmt\"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			root := t.TempDir()
			err := runfilesRepository(root, runfiles, skeleton)
			if !source {
				if err == nil || !strings.Contains(err.Error(), "no non-test Go source") {
					t.Fatalf("materializing a module-only skeleton returned %v; want missing source", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			imports, err := fileImports(os.DirFS(root), tables.EnvoyTree+"/app.go")
			if err != nil || len(imports) != 1 || imports[0].path != "fmt" {
				t.Fatalf("materialized imports = %v, %v; want fmt", imports, err)
			}
		})
	}
}

func TestModuleOrderRejectsClaimedSkippedAliases(t *testing.T) {
	t.Parallel()
	const alias = tables.EnvoyTree + "/internal/dispatch/rank/node_modules/alias"
	const rootAlias = tables.EnvoyTree + "/internal/dispatch/rootalias/node_modules"
	const parentAlias = tables.EnvoyTree + "/internal/dispatch/rank/bridge"
	for _, tc := range []struct {
		name, claim, metadata, want string
		rootPattern                 string
		physical                    bool
	}{
		{name: "an exact file claim through an alias", claim: alias + "/bad.go", metadata: `["` + alias + `"]`, want: alias + "/bad.go"},
		{name: "a wildcard claim through an alias", claim: tables.EnvoyTree + "/internal/dispatch/rank/node_modules/al*/bad.go", metadata: `["` + alias + `"]`, want: "al*/bad.go"},
		{name: "a directory claim of an alias", claim: alias, metadata: `["` + alias + `"]`, want: alias},
		{name: "a directory claim below an alias", claim: alias + "/nested", metadata: `["` + alias + `"]`, want: alias + "/nested"},
		{name: "a claim below an excluded root alias", claim: rootAlias + "/demo/bad.go", metadata: `["` + rootAlias + `"]`, want: rootAlias},
		{name: "an ordinary parent alias above excluded source", claim: parentAlias + "/node_modules/demo/bad.go", metadata: `["` + parentAlias + `"]`, want: parentAlias},
		{name: "an exact implicit starting root", metadata: `["packages/envoy/dispatchwire"]`, want: "packages/envoy/dispatchwire", rootPattern: "packages/envoy/dispatchwire"},
		{name: "a wildcard implicit starting root", metadata: `["packages/envoy/cmd/dispatch-shadow"]`, want: "packages/envoy/cmd/dispatch-shadow", rootPattern: "packages/envoy/cmd/dispatch*"},
		{name: "an empty wildcard suffix at an implicit root", metadata: `["packages/envoy/cmd/dispatch"]`, want: "packages/envoy/cmd/dispatch", rootPattern: "packages/envoy/cmd/dispatch*"},
		{name: "an alias above an exact implicit root", metadata: `["packages/envoy/internal"]`, want: "packages/envoy/internal", rootPattern: "packages/envoy/internal/dispatch"},
		{name: "an alias above a wildcard implicit root", metadata: `["packages/envoy/cmd"]`, want: "packages/envoy/cmd", rootPattern: "packages/envoy/cmd/dispatch*"},
		{name: "an unrelated command alias", metadata: `["packages/envoy/cmd/ordinary-shadow"]`},
		{name: "a nonstarting alias nested below an implicit root", metadata: `["packages/envoy/cmd/dispatch-shadow/nested"]`},
		{name: "missing metadata", want: "MODULE_ORDER_SKIPPED_ALIASES is required"},
		{name: "an explicit empty alias list", metadata: "[]"},
		{name: "metadata that is not an array", metadata: "null", want: "JSON array"},
		{name: "a scalar instead of an alias list", metadata: `"alias"`, want: "read skipped source aliases"},
		{name: "malformed metadata", metadata: "[", want: "read skipped source aliases"},
		{name: "an unsafe alias path", metadata: `["../alias"]`, want: "invalid skipped source alias"},
		{name: "a claim replaced with physical source", claim: tables.EnvoyTree + "/internal/dispatch/rank/checkable.go", metadata: `["` + alias + `"]`, physical: true},
		{name: "a wildcard that cannot cross the alias", claim: tables.EnvoyTree + "/internal/dispatch/rank/node_modules/other*/bad.go", metadata: `["` + alias + `"]`},
		{name: "an unrelated unclaimed alias", metadata: `["` + alias + `"]`},
		{name: "an unrelated ordinary parent alias", metadata: `["` + parentAlias + `"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			notes := filepath.Join(root, filepath.FromSlash(tables.ArchitectureDir))
			if err := os.MkdirAll(notes, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(notes, "dispatch-server.md"), []byte("---\ntitle: Dispatch server\n---\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			note := "---\ntitle: Lib\nparent: dispatch-server\npaths:\n  - '" + tables.EnvoyTree + "/internal/dispatch/rank'\n"
			if tc.claim != "" {
				note += "  - '" + tc.claim + "'\n"
			}
			if err := os.WriteFile(filepath.Join(notes, "dispatch-lib.md"), []byte(note+"---\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.physical {
				file := filepath.Join(root, filepath.FromSlash(tc.claim))
				if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte("package rank\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			err := checkSkippedAliases(root, tc.metadata)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("checkSkippedAliases returned %v; want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("checkSkippedAliases returned %v; want %q", err, tc.want)
			}
			if tc.rootPattern != "" {
				var rootRefusal string
				for line := range strings.Lines(err.Error()) {
					if strings.Contains(line, fmt.Sprintf("%q", tc.rootPattern)) && !strings.Contains(line, ".md") {
						rootRefusal = line
						break
					}
				}
				if rootRefusal == "" || !strings.Contains(rootRefusal, tc.want) {
					t.Fatalf("implicit-root refusal loses its root pattern or alias, or invents a module note: %v", err)
				}
			}
			if tc.claim != "" && (!strings.Contains(err.Error(), tc.claim) || !strings.Contains(err.Error(), "dispatch-lib.md") || !strings.Contains(err.Error(), "skipped source alias")) {
				t.Fatalf("alias refusal loses the claim or its owning note: %v", err)
			}
		})
	}
}
