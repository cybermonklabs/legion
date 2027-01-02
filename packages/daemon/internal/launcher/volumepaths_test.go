package launcher

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTheTrimmerSweepsTheFourCacheRootsInOrder(t *testing.T) {
	t.Parallel()
	want := []ReclaimableRoot{
		{Path: "/legion/scratch/tmp", Entry: GoBuildTrees},
		{Path: "/legion/go/build", Entry: GoCacheEntries},
		{Path: "/legion/scratch/cache", Entry: ImmediateChildren, Except: []string{"ms-playwright", "legion-claude-code"}},
		{Path: "/legion/scratch/bun/install/cache", Entry: ImmediateChildren},
	}
	if len(ReclaimableRoots) != len(want) {
		t.Fatalf("the trimmer holds %d reclaimable roots, want the %d of this case: %+v", len(ReclaimableRoots), len(want), ReclaimableRoots)
	}
	for at, root := range ReclaimableRoots {
		if root.Path != want[at].Path || root.Entry != want[at].Entry || !slices.Equal(root.Except, want[at].Except) {
			t.Errorf("reclaimable root %d is %+v, want %+v", at, root, want[at])
		}
	}
}

func TestEveryTrimmerPathIsAnAbsoluteCleanPathOfThePodsVolume(t *testing.T) {
	t.Parallel()
	if VolumeRoot != "/legion" {
		t.Fatalf("VolumeRoot is %q, want the issue volume's mount point /legion (sandbox.TreeRoot)", VolumeRoot)
	}
	examined := 0
	check := func(what, path string) {
		examined++
		switch {
		case !filepath.IsAbs(path):
			t.Errorf("%s %q is not absolute", what, path)
		case filepath.Clean(path) != path:
			t.Errorf("%s %q is not clean: it would be deleted as %q", what, path, filepath.Clean(path))
		case !strings.HasPrefix(path, VolumeRoot+"/"):
			t.Errorf("%s %q is not on the pod's volume %s", what, path, VolumeRoot)
		}
	}
	for _, root := range ReclaimableRoots {
		check("the reclaimable root", root.Path)
		for _, name := range root.Except {
			examined++
			if name == "" || strings.ContainsRune(name, filepath.Separator) || name != filepath.Base(name) {
				t.Errorf("the exception %q of %s is not one base name", name, root.Path)
			}
		}
	}
	for _, path := range ProtectedPaths {
		check("the protected path", path)
	}
	if examined == 0 {
		t.Fatal("the case examined no path at all: both lists are empty")
	}
	if want := len(ReclaimableRoots) + len(ProtectedPaths) + 2; examined != want {
		t.Errorf("the case examined %d paths, want the %d of the two lists and the cache home's two exceptions", examined, want)
	}
}

func TestTheProtectedPathsAndTheReclaimableRootsNestOnlyAsExceptions(t *testing.T) {
	t.Parallel()
	under := func(path, ancestor string) bool { return strings.HasPrefix(path, ancestor+"/") }
	pairs := 0
	for at, root := range ReclaimableRoots {
		for _, other := range ReclaimableRoots[at+1:] {
			pairs++
			if root.Path == other.Path || under(root.Path, other.Path) || under(other.Path, root.Path) {
				t.Errorf("the reclaimable roots %s and %s are one inside the other, so an entry would be judged by two rules", root.Path, other.Path)
			}
		}
		for _, protected := range ProtectedPaths {
			pairs++
			if root.Path == protected || under(root.Path, protected) {
				t.Errorf("the reclaimable root %s is protected by %s, so the trimmer would delete inside a path the other list keeps", root.Path, protected)
			}
			if !under(protected, root.Path) {
				continue
			}
			name, _, nested := strings.Cut(strings.TrimPrefix(protected, root.Path+"/"), "/")
			if nested || !slices.Contains(root.Except, name) {
				t.Errorf("the protected path %s lies under the reclaimable root %s without being one of its exceptions %v", protected, root.Path, root.Except)
			}
		}
		for _, name := range root.Except {
			pairs++
			if kept := root.Path + "/" + name; !slices.Contains(ProtectedPaths, kept) {
				t.Errorf("the exception %s of %s is not in ProtectedPaths, where a reader of that list alone would look for it", kept, root.Path)
			}
		}
	}
	if pairs == 0 {
		t.Fatal("the case compared no pair of paths at all")
	}
}

func TestEachRolesTmpAndVarTmpAreItsOwnDirectoriesOnThePodsVolumeHiddenFromEveryOtherRole(t *testing.T) {
	t.Parallel()
	const rolesDir = "/var/run/legion/roles"
	cover := (Config{RolesDir: rolesDir, PodUID: "pod-1"}).cover()
	var hidden []string
	for _, replaced := range cover.replaced() {
		if replaced.kind == roleHidden {
			hidden = append(hidden, replaced.path)
		}
	}
	sources := map[string]string{}
	for _, replaced := range cover.replaced() {
		if replaced.path != "/tmp" && replaced.path != "/var/tmp" {
			continue
		}
		for _, role := range []string{"implementer", "tester"} {
			source := replaced.from(filepath.Join(rolesDir, role), filepath.Join(rolesDir, RoleHomesDir, role))
			what := fmt.Sprintf("the %s role's %s, bound from %s,", role, replaced.path, source)
			if !strings.HasPrefix(source, VolumeRoot+"/") || filepath.Clean(source) != source {
				t.Errorf("%s is not a clean path on the pod's volume %s, which no ephemeral-storage limit counts", what, VolumeRoot)
			}
			if earlier, ok := sources[source]; ok {
				t.Errorf("%s is %s too", what, earlier)
			}
			sources[source] = what
			if !slices.ContainsFunc(hidden, func(path string) bool { return strings.HasPrefix(source, path+"/") }) {
				t.Errorf("%s is under no path the cover hides (%v), so another role reads it", what, hidden)
			}
			for _, root := range ReclaimableRoots {
				if source == root.Path || strings.HasPrefix(source, root.Path+"/") {
					t.Errorf("%s is under the reclaimable root %s, which the trimmer empties", what, root.Path)
				}
			}
		}
	}
	if len(sources) != 4 {
		t.Errorf("the cover binds %d role temporary directories for two roles, want each role's /tmp and /var/tmp: %v", len(sources), sources)
	}
}

func TestEachRolesHomeLayerIsItsPodsOwnDirectoryOnThePodsVolumeHiddenFromEveryOtherRole(t *testing.T) {
	t.Parallel()
	const rolesDir = "/var/run/legion/roles"
	layers := map[string]string{}
	for _, pod := range []string{"0f1e2d3c-pod-a", "4b5a6978-pod-b"} {
		cover := (Config{RolesDir: rolesDir, PodUID: pod}).cover()
		if err := cover.validate("the test"); err != nil {
			t.Fatalf("the cover of the pod %s: %v", pod, err)
		}
		var hidden []string
		for _, replaced := range cover.replaced() {
			if replaced.kind == roleHidden {
				hidden = append(hidden, replaced.path)
			}
		}
		for _, role := range []string{"implementer", "tester"} {
			layer := cover.homeLayerOf(role)
			what := fmt.Sprintf("the %s role's home layer in the pod %s, %s,", role, pod, layer)
			if !strings.HasPrefix(layer, VolumeRoot+"/") || filepath.Clean(layer) != layer {
				t.Errorf("%s is not a clean path on the pod's volume %s, which no ephemeral-storage limit counts", what, VolumeRoot)
			}
			if strings.HasPrefix(layer, rolesDir+"/") {
				t.Errorf("%s is under the roles directory, whose role-homes volume the pod's ephemeral-storage limit counts", what)
			}
			if earlier, ok := layers[layer]; ok {
				t.Errorf("%s is %s too: a pod after it on a volume that outlives its pod would mount that layer over a newer image's home", what, earlier)
			}
			layers[layer] = what
			if !slices.ContainsFunc(hidden, func(path string) bool { return strings.HasPrefix(layer, path+"/") }) {
				t.Errorf("%s is under no path the cover hides (%v), so another role reads it", what, hidden)
			}
			for _, root := range ReclaimableRoots {
				if layer == root.Path || strings.HasPrefix(layer, root.Path+"/") {
					t.Errorf("%s is under the reclaimable root %s, which the trimmer empties", what, root.Path)
				}
			}
		}
	}
	if len(layers) != 4 {
		t.Errorf("the covers of two pods give %d home layers for two roles each, want four: %v", len(layers), layers)
	}
}

func TestACoverWhoseHomeLayersParentHoldsAnotherOfItsPathsIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	base := RoleCover{
		RolesDir: filepath.Join(dir, "roles"), Home: filepath.Join(dir, "home"),
		HomeMounts: filepath.Join(dir, "home-mounts"), FixedRoot: filepath.Join(dir, "fixed"),
		TempDir: filepath.Join(dir, "role-tmp"), HomeLayers: filepath.Join(dir, "role-homes", "pod"),
	}
	if err := base.validate("the test"); err != nil {
		t.Fatalf("control: the cover with its home layers apart from its other paths: %v", err)
	}
	for name, change := range map[string]func(*RoleCover){
		"a pod UID left empty, so the pod's directory is the parent itself": func(c *RoleCover) { c.HomeLayers = filepath.Join(dir, "role-homes") },
		"a parent in the roles directory":                                   func(c *RoleCover) { c.HomeLayers = filepath.Join(dir, "roles", "role-homes", "pod") },
		"a parent in the roles directory named with a trailing slash": func(c *RoleCover) {
			c.RolesDir, c.HomeLayers = filepath.Join(dir, "roles")+"/", filepath.Join(dir, "roles", "role-homes", "pod")
		},
		"a parent that is the temporary directory": func(c *RoleCover) { c.HomeLayers = filepath.Join(dir, "role-tmp", "pod") },
	} {
		cover := base
		change(&cover)
		err := cover.validate("the test")
		if err == nil || !strings.Contains(err.Error(), "which the cover hides whole, holds or lies in") {
			t.Errorf("a cover with %s (roles %s, home layers %s) answers %v, want a refusal: the cover hides the parent whole", name, cover.RolesDir, cover.HomeLayers, err)
		}
	}
	slashed := base
	slashed.HomeLayers = filepath.Join(dir, "role-homes", "pod") + "/"
	if err := slashed.validate("the test"); err != nil || slashed.homeLayersRoot() != filepath.Join(dir, "role-homes") {
		t.Errorf("a cover with home layers %s answers %v and hides %s whole, want no refusal and %s hidden", slashed.HomeLayers, err, slashed.homeLayersRoot(), filepath.Join(dir, "role-homes"))
	}
}
