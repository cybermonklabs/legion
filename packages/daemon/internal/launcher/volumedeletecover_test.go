//go:build linux

package launcher

import (
	"flag"
	"io"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

type replacedBait struct {
	what   string
	dir    string
	files  []string
	within string
}

func roleReplacedBait(cover RoleCover, system string) []replacedBait {
	return []replacedBait{
		{"the fixed root's gh mount point, where the role's own bundle is bound", filepath.Join(cover.FixedRoot, RoleGHDir), []string{"hosts.yml"}, ""},
		{"the fixed root's private mount point, where the role's own credentials are bound", filepath.Join(cover.FixedRoot, RolePrivateDir), []string{"BOOT_TOKEN"}, ""},
		{"the fixed root's state mount point", filepath.Join(cover.FixedRoot, RoleStateDir), []string{filepath.Join("omp", "profile.json")}, ""},
		{"the fixed root's agent-secrets mount point", filepath.Join(cover.FixedRoot, RoleAgentSecretsDir), []string{"ANTHROPIC_API_KEY"}, ""},
		{"the home, which is the lower layer of every role's own", cover.Home, []string{filepath.Join(ConfigHomeDir, "jj", "config.toml"), ".bashrc"}, ""},
		{"the container's /tmp, where a role has its own", filepath.Join(system, "tmp"), []string{"notes.md"}, ""},
		{"the container's /var/tmp, where a role has its own", filepath.Join(system, "var", "tmp"), []string{"notes.md"}, ""},
		{"the container's /run/lock", filepath.Join(system, "run", "lock"), []string{"held.lock"}, ""},
		{"the container's /var/lock", filepath.Join(system, "var", "lock"), []string{"held.lock"}, ""},
		{"the container's /dev/shm, where a role has its own", filepath.Join(system, "dev", "shm"), []string{"shared"}, ""},
		{"the container's pseudo-terminals", filepath.Join(system, "dev", "pts"), []string{"0"}, ""},
		{"the container's POSIX message queues", filepath.Join(system, "dev", "mqueue"), []string{"queue"}, ""},
		{"the roles directory, where another role's own credentials are", cover.RolesDir, []string{
			filepath.Join("tester", RolePrivateDir, "notes.md"),
			filepath.Join("tester", RoleStateDir, "omp", "profile.json"),
			filepath.Join("tester", RoleAgentSecretsDir, "ANTHROPIC_API_KEY"),
			filepath.Join("tester", RoleLauncherDir, LauncherTokenFile),
		}, ""},
		{"the roles' temporary directory on the pod's volume, where each role's own /tmp and /var/tmp are", cover.TempDir, []string{
			filepath.Join("tester", "tmp", "notes.md"),
			filepath.Join("tester", "var-tmp", "notes.md"),
		}, ""},
		{"the pods' home layers directory on the pod's volume, where each role's home layer is", cover.homeLayersRoot(), []string{
			filepath.Join(filepath.Base(cover.HomeLayers), "tester", "upper", ".bash_history"),
			filepath.Join("another-pod", "tester", "upper", ".bash_history"),
		}, ""},
		{"the home mounts directory, where the pod's shared config home is mounted", cover.HomeMounts, []string{
			filepath.Join(ConfigHomeDir, "jj", "config.toml"),
		}, ""},
		{"the container's /proc, where a role has its own", filepath.Join(system, "proc"), []string{
			filepath.Join("legion-bait", "cmdline"),
		}, "legion-bait"},
	}
}

func (b replacedBait) swapTarget() string { return filepath.Join(b.dir, b.within) }

func plantReplacedBait(t *testing.T, cover RoleCover, system string, at time.Time) map[string][]baitFile {
	t.Helper()
	planted := map[string][]baitFile{}
	for _, under := range roleReplacedBait(cover, system) {
		planted[under.what] = plantBait(t, under.dir, at, under.files...)
	}
	return planted
}

func TestTheCoverNamesEveryPathARolesNamespaceReplaces(t *testing.T) {
	t.Parallel()
	cover := podCover()
	if built := (Config{RolesDir: cover.RolesDir, PodUID: "pod-1"}).cover(); built != cover {
		t.Errorf("the launcher builds the cover %+v for an issue pod, want the layout of the worker image, %+v", built, cover)
	}
	virtual := (Config{RolesDir: cover.RolesDir, PodUID: "pod-1", Workspace: filepath.Join(virtualRoot, "acme", "widgets", "issue")}).cover()
	if want := (RoleCover{RolesDir: cover.RolesDir, Home: cover.Home, HomeMounts: cover.HomeMounts, FixedRoot: cover.FixedRoot, TempDir: cover.TempDir, HomeLayers: cover.HomeLayers, AdminDir: vwsAdminDir}); virtual != want {
		t.Errorf("the launcher builds the cover %+v for a virtual-mode pod, want %+v", virtual, want)
	}
	if listed := virtual.replaced(); len(listed) != len(cover.replaced())+1 || listed[len(listed)-2].path != vwsAdminDir || listed[len(listed)-2].kind != roleAdmin {
		t.Errorf("a virtual-mode pod's cover replaces %v, want the issue pod's paths with %s, covered as vwsd's admin directory, before /proc", pathsReplaced(listed), vwsAdminDir)
	}
	want := roleReplacedBait(cover, "/")
	replaced := cover.replaced()
	if len(replaced) != len(want) {
		t.Fatalf("a role's namespace replaces %d paths and this file plants a bait under %d: %v against %v",
			len(replaced), len(want), pathsReplaced(replaced), baitPaths(want))
	}
	for at, path := range pathsReplaced(replaced) {
		if path != want[at].dir {
			t.Errorf("a role's namespace replaces %s where this file plants its bait under %s: every path replaced is a path the deleter covers and this file baits\n%v\nagainst\n%v",
				path, want[at].dir, pathsReplaced(replaced), baitPaths(want))
		}
	}
}

func podCover() RoleCover {
	return RoleCover{
		RolesDir: "/var/run/legion/roles", Home: "/home/legion",
		HomeMounts: "/var/run/legion/home", FixedRoot: "/var/run/legion", TempDir: "/legion/.role-tmp", HomeLayers: "/legion/.role-homes/pod-1",
	}
}

func pathsReplaced(replaced []roleReplacement) []string {
	paths := make([]string, 0, len(replaced))
	for _, one := range replaced {
		paths = append(paths, one.path)
	}
	return paths
}

func baitPaths(bait []replacedBait) []string {
	paths := make([]string, 0, len(bait))
	for _, one := range bait {
		paths = append(paths, one.dir)
	}
	return paths
}

func TestTheDeletersCommandLineNamesEveryDirectoryItCovers(t *testing.T) {
	t.Parallel()
	cover := podCover()
	argv, _, err := trimDeleteLaunch(cover, false)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.Index(argv, VolumeTrimDeleteSubcommand)
	if at < 0 {
		t.Fatalf("the deleter is run as %v, want this binary's own %s subcommand", argv, VolumeTrimDeleteSubcommand)
	}
	flags := flag.NewFlagSet("launcher "+VolumeTrimDeleteSubcommand, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	read := RoleCoverFlags(flags)
	if err := flags.Parse(argv[at+1:]); err != nil {
		t.Fatalf("the deleter is run as %v, which its own flags refuse: %v", argv, err)
	}
	if got := read(); got != cover {
		t.Errorf("the deleter is run as %v, which its own flags read back as %+v, want %+v", argv, got, cover)
	}
}
