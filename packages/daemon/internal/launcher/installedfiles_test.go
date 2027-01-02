package launcher

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"testing"
	"unicode"
)

// The installed-image inputs of TestInstalledLaunchFiles. A build Job of an installed image sets
// installedLaunchFilesVariable to the release's pins, `path=sha256` entries separated by commas or
// white space, and names its pairing: installedReportsVariable=1 for the image with launch
// reporting, or installedPreviousReaperVariable for the image before it.
const (
	installedLaunchFilesVariable    = "LEGION_TEST_INSTALLED_FILES"
	installedLaunchEntryVariable    = "LEGION_TEST_INSTALLED_ENTRY"
	installedReportsVariable        = "LEGION_TEST_INSTALLED_REPORTS"
	installedPreviousReaperVariable = "LEGION_TEST_PREVIOUS_SUBREAPER"
)

type installedLaunchKind int

const (
	// installedLaunchRegular is a regular file, pinned by the SHA-256 of its bytes.
	installedLaunchRegular installedLaunchKind = iota
	// installedLaunchLink is a symbolic link whose text is exactly its target. The file it
	// names is an entry of its own.
	installedLaunchLink
	// installedLaunchResolved is a path that may be a symbolic link: the regular file it
	// resolves to on the image is pinned, under its resolved path.
	installedLaunchResolved
	// installedLaunchAbsent is a path the image must not have; no pin may name it.
	installedLaunchAbsent
)

func (k installedLaunchKind) String() string {
	return [...]string{"regular file", "symbolic link", "resolved file", "absent path"}[k]
}

// installedLaunchOwner is who must own an installed path: root, or the image's own user, who owns
// the dotfiles the image copies in as that user.
type installedLaunchOwner int

const (
	installedLaunchRoot installedLaunchOwner = iota
	installedLaunchImageUser
)

type installedLaunchFile struct {
	path   string
	kind   installedLaunchKind
	target string
	owner  installedLaunchOwner
}

// installedLaunchTestHome is the installation home of the trees this test lays out. An installed
// image's home is read from its entry (installedLaunchHome).
const installedLaunchTestHome = "/opt/agent"

// installedLaunchChain is what both pairings install for an agent's launch under home: the entry
// and its wrappers, the reaper, the shell and interpreter they run, the helpers the wrapper
// starts, and the agent's preload. This list comes from the release's build inputs, not from the
// pins a Job is given, so a pin set that leaves one out is refused before any file is read.
func installedLaunchChain(home string) []installedLaunchFile {
	return []installedLaunchFile{
		{path: "/opt/omp/bin/omp", kind: installedLaunchLink, target: home + "/omp/omp"},
		{path: home + "/omp/omp", kind: installedLaunchRegular},
		{path: home + "/omp/omp.real", kind: installedLaunchRegular},
		{path: home + "/omp/omp-reaper", kind: installedLaunchRegular},
		{path: "/opt/omp/bin/omp.real", kind: installedLaunchRegular},
		{path: "/bin/sh", kind: installedLaunchResolved},
		{path: "/usr/bin/python3", kind: installedLaunchResolved},
		{path: "/usr/bin/readlink", kind: installedLaunchRegular},
		{path: "/usr/bin/dirname", kind: installedLaunchRegular},
		{path: "/usr/local/bin/theorem-session", kind: installedLaunchRegular},
		{path: "/usr/bin/timeout", kind: installedLaunchRegular},
		{path: home + "/session-home", kind: installedLaunchRegular},
		{path: home + "/farm-kubeconfig", kind: installedLaunchRegular},
		{path: home + "/omp/omp-settings-files", kind: installedLaunchRegular},
		{path: home + "/omp/route-drift", kind: installedLaunchRegular},
		{path: home + "/dotfiles/scripts/agent-secrets-session", kind: installedLaunchRegular, owner: installedLaunchImageUser},
		{path: home + "/omp/slack-mcp-request", kind: installedLaunchRegular},
		{path: home + "/omp/broker-gate", kind: installedLaunchRegular},
		{path: AgentPreloadModule, kind: installedLaunchRegular},
	}
}

// installedLaunchPairings are the expected inventories of the two image pairings under home: the
// image before launch reporting has no capability file, and the image with it adds the
// capability, the reaper's check, the resume extension and the preload's launch identity module.
func installedLaunchPairings(home string) map[string][]installedLaunchFile {
	return map[string][]installedLaunchFile{
		"previous": append(installedLaunchChain(home),
			installedLaunchFile{path: home + "/omp/launch-report-v1.json", kind: installedLaunchAbsent},
		),
		"reporting": append(installedLaunchChain(home),
			installedLaunchFile{path: home + "/omp/launch-report-v1.json", kind: installedLaunchRegular},
			installedLaunchFile{path: home + "/omp/omp-reaper-check", kind: installedLaunchRegular},
			installedLaunchFile{path: home + "/omp-hotfix/whole-resume.ts", kind: installedLaunchRegular},
			installedLaunchFile{path: PiLegionRoot + "/preload/launched-agent.ts", kind: installedLaunchRegular},
		),
	}
}

// installedLaunchHome reads the installation home of the image under root from its entry, which
// links to <home>/omp/omp. The pins name every path in full, so an entry that links to another
// home gives an inventory the pins do not match, and the check refuses it before it reads a file.
func installedLaunchHome(root string) (string, error) {
	target, err := os.Readlink(filepath.Join(root, "opt/omp/bin/omp"))
	if err != nil {
		return "", fmt.Errorf("read the installed entry's link: %w", err)
	}
	dir := filepath.Dir(target)
	home := filepath.Dir(dir)
	if !filepath.IsAbs(target) || filepath.Clean(target) != target || filepath.Base(target) != "omp" || filepath.Base(dir) != "omp" || home == "/" {
		return "", fmt.Errorf("the installed entry links to %q, not to <home>/omp/omp", target)
	}
	return home, nil
}

type installedLaunchPin struct {
	path, sha256 string
}

var installedLaunchDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// parseInstalledLaunchPins reads `path=sha256` entries separated by commas or white space.
func parseInstalledLaunchPins(value string) ([]installedLaunchPin, error) {
	fields := strings.FieldsFunc(value, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	if len(fields) == 0 {
		return nil, errors.New("the supplied pins are empty")
	}
	pins := make([]installedLaunchPin, 0, len(fields))
	for _, field := range fields {
		path, digest, ok := strings.Cut(field, "=")
		switch {
		case !ok:
			return nil, fmt.Errorf("pin %q is not path=sha256", field)
		case !filepath.IsAbs(path) || filepath.Clean(path) != path:
			return nil, fmt.Errorf("pin %q names %q, not a clean absolute path", field, path)
		case !installedLaunchDigest.MatchString(digest):
			return nil, fmt.Errorf("pin %q gives %q, not 64 lower-case hex digits", field, digest)
		}
		pins = append(pins, installedLaunchPin{path: path, sha256: digest})
	}
	return pins, nil
}

// installedLaunchCheck compares the installation under root with an expected inventory and its
// pins. Every path it names is an image path, which it reads under root.
type installedLaunchCheck struct {
	root string
	// owners maps each expected owner to the uid and gid it stands for.
	owners map[installedLaunchOwner][2]int
	// reads counts the files whose bytes the check read.
	reads int
	// observed records each checked path, for the Job's archive.
	observed []string
}

func (c *installedLaunchCheck) onDisk(path string) string {
	return filepath.Join(c.root, path)
}

// resolve returns the image path that path resolves to through every link, kept under root.
func (c *installedLaunchCheck) resolve(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(c.onDisk(path))
	if err != nil {
		return "", err
	}
	root, err := filepath.EvalSymlinks(c.root)
	if err != nil {
		return "", err
	}
	inside, err := filepath.Rel(root, resolved)
	if err != nil || inside == ".." || strings.HasPrefix(inside, "../") {
		return "", fmt.Errorf("%s resolves to %s, outside the checked root %s", path, resolved, root)
	}
	return filepath.Join("/", inside), nil
}

// pinned compares the expected inventory with the supplied pins. It reads no file's bytes: it
// resolves the links of the resolved entries alone. It returns the pin of each pinned image path.
func (c *installedLaunchCheck) pinned(expected []installedLaunchFile, pins []installedLaunchPin) (map[string]string, map[string]string, error) {
	var faults []string
	want := map[string]string{}
	resolvedFrom := map[string]string{}
	absent := map[string]bool{}
	for _, file := range expected {
		switch file.kind {
		case installedLaunchRegular:
			want[file.path] = file.path
		case installedLaunchResolved:
			resolved, err := c.resolve(file.path)
			if err != nil {
				faults = append(faults, fmt.Sprintf("resolve %s: %v", file.path, err))
				continue
			}
			want[resolved] = file.path
			resolvedFrom[file.path] = resolved
		case installedLaunchAbsent:
			absent[file.path] = true
		}
	}
	for _, file := range expected {
		if file.kind == installedLaunchLink {
			if _, ok := want[file.target]; !ok {
				faults = append(faults, fmt.Sprintf("the expected inventory names the link %s to %s, but not %s itself", file.path, file.target, file.target))
			}
		}
	}
	got := map[string]string{}
	for _, pin := range pins {
		if earlier, ok := got[pin.path]; ok {
			faults = append(faults, fmt.Sprintf("%s is pinned more than once (%s and %s)", pin.path, earlier, pin.sha256))
			continue
		}
		got[pin.path] = pin.sha256
		switch {
		case absent[pin.path]:
			faults = append(faults, fmt.Sprintf("%s is pinned, but this pairing must not have it", pin.path))
		case want[pin.path] == "":
			faults = append(faults, fmt.Sprintf("%s is pinned, but the expected inventory does not name it", pin.path))
		}
	}
	for _, path := range slices.Sorted(maps.Keys(want)) {
		if _, ok := got[path]; !ok {
			named := path
			if from := want[path]; from != path {
				named = fmt.Sprintf("%s (what %s resolves to)", path, from)
			}
			faults = append(faults, fmt.Sprintf("%s has no pin", named))
		}
	}
	if len(faults) > 0 {
		return nil, nil, errors.New(strings.Join(faults, "; "))
	}
	return got, resolvedFrom, nil
}

// describeMode names the kind of file a mode describes.
func describeMode(mode fs.FileMode) string {
	switch mode.Type() {
	case 0:
		return "regular file"
	case fs.ModeSymlink:
		return "symbolic link"
	case fs.ModeDir:
		return "directory"
	default:
		return "special file (" + mode.Type().String() + ")"
	}
}

func (c *installedLaunchCheck) owned(path string, info fs.FileInfo, owner installedLaunchOwner) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("%s has no owner this check can read", path)
	}
	want, ok := c.owners[owner]
	if !ok {
		return fmt.Errorf("%s: the check has no uid and gid for its expected owner %d", path, owner)
	}
	if int(stat.Uid) != want[0] || int(stat.Gid) != want[1] {
		return fmt.Errorf("%s is owned by %d:%d, not %d:%d", path, stat.Uid, stat.Gid, want[0], want[1])
	}
	if info.Mode().Type() != fs.ModeSymlink && info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s has mode %s, which its group or others can write", path, info.Mode().Perm())
	}
	return nil
}

// digest hashes the regular file at the image path, opened without following a link, and
// checks the opened file is the one its lstat found.
func (c *installedLaunchCheck) digest(path string, owner installedLaunchOwner) (string, error) {
	info, err := os.Lstat(c.onDisk(path))
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is a %s, not a regular file", path, describeMode(info.Mode()))
	}
	if err := c.owned(path, info, owner); err != nil {
		return "", err
	}
	file, err := os.OpenFile(c.onDisk(path), os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}
	defer file.Close()
	held, err := file.Stat()
	if err != nil {
		return "", err
	}
	if !os.SameFile(info, held) {
		return "", fmt.Errorf("%s changed while it was checked", path)
	}
	c.reads++
	sum := sha256.New()
	if _, err := io.Copy(sum, file); err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// check compares the installation with the expected inventory and the supplied pins value. It
// refuses a pin set that does not name exactly the expected pinned paths, each once, before it
// reads any file; then it checks each link's target and the kind, owner and bytes of each file.
func (c *installedLaunchCheck) check(expected []installedLaunchFile, value string) error {
	pins, err := parseInstalledLaunchPins(value)
	if err != nil {
		return err
	}
	got, resolvedFrom, err := c.pinned(expected, pins)
	if err != nil {
		return fmt.Errorf("the supplied pins do not match the expected inventory, so no file was read: %w", err)
	}
	var faults []string
	for _, file := range expected {
		switch file.kind {
		case installedLaunchLink:
			info, err := os.Lstat(c.onDisk(file.path))
			if err != nil {
				faults = append(faults, err.Error())
				continue
			}
			if info.Mode().Type() != fs.ModeSymlink {
				faults = append(faults, fmt.Sprintf("%s is a %s, not a symbolic link", file.path, describeMode(info.Mode())))
				continue
			}
			if err := c.owned(file.path, info, file.owner); err != nil {
				faults = append(faults, err.Error())
			}
			target, err := os.Readlink(c.onDisk(file.path))
			if err != nil {
				faults = append(faults, err.Error())
				continue
			}
			if target != file.target {
				faults = append(faults, fmt.Sprintf("%s links to %s, not %s", file.path, target, file.target))
				continue
			}
			c.observed = append(c.observed, fmt.Sprintf("%s link to %s", file.path, target))
		case installedLaunchAbsent:
			if _, err := os.Lstat(c.onDisk(file.path)); !errors.Is(err, fs.ErrNotExist) {
				faults = append(faults, fmt.Sprintf("%s must be absent from this pairing, and lstat gives %v", file.path, err))
				continue
			}
			c.observed = append(c.observed, fmt.Sprintf("%s absent", file.path))
		case installedLaunchRegular, installedLaunchResolved:
			path := file.path
			if file.kind == installedLaunchResolved {
				path = resolvedFrom[file.path]
			}
			digest, err := c.digest(path, file.owner)
			if err != nil {
				faults = append(faults, err.Error())
				continue
			}
			if digest != got[path] {
				faults = append(faults, fmt.Sprintf("%s has sha256 %s, not its pin %s", path, digest, got[path]))
				continue
			}
			if path != file.path {
				c.observed = append(c.observed, fmt.Sprintf("%s resolves to %s sha256 %s", file.path, path, digest))
			} else {
				c.observed = append(c.observed, fmt.Sprintf("%s sha256 %s", path, digest))
			}
		}
	}
	if len(faults) > 0 {
		return errors.New(strings.Join(faults, "; "))
	}
	return nil
}

// installedLaunchTree lays an expected inventory out under a fresh root, as an image would hold
// it, and returns the root and the pins of its files. The resolved entries are relative links to
// a file of another name, so their resolution is exercised.
func installedLaunchTree(t *testing.T, expected []installedLaunchFile) (string, []installedLaunchPin) {
	t.Helper()
	root := t.TempDir()
	write := func(path string) installedLaunchPin {
		onDisk := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(onDisk), 0o755); err != nil {
			t.Fatal(err)
		}
		text := []byte("the installed bytes of " + path + "\n")
		if err := os.WriteFile(onDisk, text, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(onDisk, 0o755); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(text)
		return installedLaunchPin{path: path, sha256: hex.EncodeToString(sum[:])}
	}
	var pins []installedLaunchPin
	for _, file := range expected {
		onDisk := filepath.Join(root, file.path)
		switch file.kind {
		case installedLaunchRegular:
			pins = append(pins, write(file.path))
		case installedLaunchResolved:
			target := file.path + ".resolved"
			pins = append(pins, write(target))
			if err := os.Symlink(filepath.Base(target), onDisk); err != nil {
				t.Fatal(err)
			}
		case installedLaunchLink:
			if err := os.MkdirAll(filepath.Dir(onDisk), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(file.target, onDisk); err != nil {
				t.Fatal(err)
			}
		}
	}
	return root, pins
}

func installedLaunchPinsValue(pins []installedLaunchPin) string {
	entries := make([]string, 0, len(pins))
	for _, pin := range pins {
		entries = append(entries, pin.path+"="+pin.sha256)
	}
	return strings.Join(entries, ",")
}

// ownCheck checks a tree this test laid out, which the test's own user owns for every role.
func ownCheck(root string) *installedLaunchCheck {
	own := [2]int{os.Getuid(), os.Getgid()}
	return &installedLaunchCheck{root: root, owners: map[installedLaunchOwner][2]int{installedLaunchRoot: own, installedLaunchImageUser: own}}
}

// requireLaunchFilesRefused fails unless err names each of faults.
func requireLaunchFilesRefused(t *testing.T, what string, err error, faults ...string) {
	t.Helper()
	if err == nil {
		t.Errorf("%s: the check passed a planted fault", what)
		return
	}
	for _, fault := range faults {
		if !strings.Contains(err.Error(), fault) {
			t.Errorf("%s: the check gave %q, which does not name %q", what, err, fault)
		}
	}
	t.Logf("%s: refused as planted: %v", what, err)
}

// installedLaunchPairing names the pairing an installed-image Job selects, or "" when none of the
// installed-image inputs is set, which is the explicit mark of a run outside such a Job.
func installedLaunchPairing() (string, error) {
	_, files := os.LookupEnv(installedLaunchFilesVariable)
	_, entry := os.LookupEnv(installedLaunchEntryVariable)
	reports, reporting := os.LookupEnv(installedReportsVariable)
	_, previous := os.LookupEnv(installedPreviousReaperVariable)
	switch {
	case !files && !entry && !reporting && !previous:
		return "", nil
	case reporting && previous:
		return "", fmt.Errorf("both %s and %s are set, which name different pairings", installedReportsVariable, installedPreviousReaperVariable)
	case reporting && reports == "1":
		return "reporting", nil
	case reporting:
		return "", fmt.Errorf("%s is %q, not 1", installedReportsVariable, reports)
	case previous:
		return "previous", nil
	default:
		return "", fmt.Errorf("an installed-image input is set, but neither %s=1 nor %s names the pairing", installedReportsVariable, installedPreviousReaperVariable)
	}
}

func TestInstalledLaunchFiles(t *testing.T) {
	t.Parallel()
	pairings := slices.Sorted(maps.Keys(installedLaunchPairings(installedLaunchTestHome)))
	controls := t.Run("control-wrong-byte", func(t *testing.T) {
		for _, pairing := range pairings {
			expected := installedLaunchPairings(installedLaunchTestHome)[pairing]
			root, pins := installedLaunchTree(t, expected)
			if err := ownCheck(root).check(expected, installedLaunchPinsValue(pins)); err != nil {
				t.Fatalf("%s: the check refused a complete, matching installation: %v", pairing, err)
			}
			for _, changed := range []string{"/opt/agent/omp/omp-reaper", "/bin/sh.resolved"} {
				onDisk := filepath.Join(root, changed)
				text, err := os.ReadFile(onDisk)
				if err != nil {
					t.Fatal(err)
				}
				text[len(text)/2] ^= 0x01
				if err := os.WriteFile(onDisk, text, 0o755); err != nil {
					t.Fatal(err)
				}
				requireLaunchFilesRefused(t, pairing+" "+changed, ownCheck(root).check(expected, installedLaunchPinsValue(pins)), changed+" has sha256 ")
				text[len(text)/2] ^= 0x01
				if err := os.WriteFile(onDisk, text, 0o755); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
	controls = t.Run("control-omitted-pin", func(t *testing.T) {
		for _, pairing := range pairings {
			expected := installedLaunchPairings(installedLaunchTestHome)[pairing]
			root, pins := installedLaunchTree(t, expected)
			for at, pin := range pins {
				check := ownCheck(root)
				err := check.check(expected, installedLaunchPinsValue(slices.Delete(slices.Clone(pins), at, at+1)))
				requireLaunchFilesRefused(t, pairing+" without "+pin.path, err, pin.path+" ", "has no pin", "no file was read")
				if check.reads != 0 {
					t.Errorf("%s without %s: the check read %d files before it refused the pin set", pairing, pin.path, check.reads)
				}
			}
			for _, value := range []string{"", " , \n"} {
				check := ownCheck(root)
				requireLaunchFilesRefused(t, fmt.Sprintf("%s with pins %q", pairing, value), check.check(expected, value), "the supplied pins are empty")
				if check.reads != 0 {
					t.Errorf("%s with empty pins: the check read %d files", pairing, check.reads)
				}
			}
			check := ownCheck(root)
			extra := append(slices.Clone(pins), installedLaunchPin{path: "/opt/agent/omp/unlisted", sha256: pins[0].sha256})
			requireLaunchFilesRefused(t, pairing+" with an unlisted pin", check.check(expected, installedLaunchPinsValue(extra)), "/opt/agent/omp/unlisted is pinned, but the expected inventory does not name it")
			if check.reads != 0 {
				t.Errorf("%s with an unlisted pin: the check read %d files", pairing, check.reads)
			}
		}
	}) && controls
	controls = t.Run("control-duplicate-pin", func(t *testing.T) {
		for _, pairing := range pairings {
			expected := installedLaunchPairings(installedLaunchTestHome)[pairing]
			root, pins := installedLaunchTree(t, expected)
			for _, other := range []string{pins[2].sha256, strings.Repeat("0", 64)} {
				check := ownCheck(root)
				twice := append(slices.Clone(pins), installedLaunchPin{path: pins[2].path, sha256: other})
				requireLaunchFilesRefused(t, pairing+" pinning "+pins[2].path+" twice", check.check(expected, installedLaunchPinsValue(twice)), pins[2].path+" is pinned more than once", "no file was read")
				if check.reads != 0 {
					t.Errorf("%s pinning %s twice: the check read %d files before it refused the pin set", pairing, pins[2].path, check.reads)
				}
			}
		}
	}) && controls
	t.Run("preimages", func(t *testing.T) {
		pairing, err := installedLaunchPairing()
		if err != nil {
			t.Fatal(err)
		}
		if pairing == "" {
			t.Skipf("none of %s, %s, %s or %s is set: this compares an installed image's files only in its build Job", installedLaunchFilesVariable, installedLaunchEntryVariable, installedReportsVariable, installedPreviousReaperVariable)
		}
		if !controls {
			t.Fatal("the manifest controls failed, so a comparison by this check would prove nothing")
		}
		value := os.Getenv(installedLaunchFilesVariable)
		if strings.TrimSpace(value) == "" {
			t.Fatalf("%s is unset or empty: the %s pairing's pins are missing", installedLaunchFilesVariable, pairing)
		}
		home, err := installedLaunchHome("/")
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: the installed entry links into the home %s", pairing, home)
		check := &installedLaunchCheck{root: "/", owners: map[installedLaunchOwner][2]int{installedLaunchRoot: {0, 0}, installedLaunchImageUser: {1000, 1000}}}
		err = check.check(installedLaunchPairings(home)[pairing], value)
		for _, line := range check.observed {
			t.Logf("%s: %s", pairing, line)
		}
		if err != nil {
			t.Fatalf("the %s pairing's installed files: %v", pairing, err)
		}
		t.Logf("%s: %d paths checked, %d files read", pairing, len(check.observed), check.reads)
	})
}

// TestInstalledLaunchFilesKinds holds the controls of the link target, the kinds and the owner
// that TestInstalledLaunchFiles checks on an installed image.
//
//nolint:paralleltest // it sets the installed-image variables the pairing is read from (t.Setenv).
func TestInstalledLaunchFilesKinds(t *testing.T) {
	expected := installedLaunchPairings(installedLaunchTestHome)["previous"]
	for _, row := range []struct {
		name   string
		plant  func(t *testing.T, root string, check *installedLaunchCheck)
		faults []string
	}{
		{
			name: "wrong link target",
			plant: func(t *testing.T, root string, _ *installedLaunchCheck) {
				link := filepath.Join(root, "opt/omp/bin/omp")
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("/opt/agent/omp/omp.real", link); err != nil {
					t.Fatal(err)
				}
			},
			faults: []string{"/opt/omp/bin/omp links to /opt/agent/omp/omp.real, not /opt/agent/omp/omp"},
		},
		{
			name: "link replaced by a file",
			plant: func(t *testing.T, root string, _ *installedLaunchCheck) {
				link := filepath.Join(root, "opt/omp/bin/omp")
				if err := os.Remove(link); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(link, []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			faults: []string{"/opt/omp/bin/omp is a", "not a symbolic link"},
		},
		{
			name: "file replaced by a link",
			plant: func(t *testing.T, root string, _ *installedLaunchCheck) {
				file := filepath.Join(root, "opt/agent/omp/omp-reaper")
				if err := os.Rename(file, file+".moved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("omp-reaper.moved", file); err != nil {
					t.Fatal(err)
				}
			},
			faults: []string{"/opt/agent/omp/omp-reaper is a", "not a regular file"},
		},
		{
			name: "capability present in the previous pairing",
			plant: func(t *testing.T, root string, _ *installedLaunchCheck) {
				if err := os.WriteFile(filepath.Join(root, "opt/agent/omp/launch-report-v1.json"), []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			faults: []string{"/opt/agent/omp/launch-report-v1.json must be absent"},
		},
		{
			name: "writable by its group",
			plant: func(t *testing.T, root string, _ *installedLaunchCheck) {
				if err := os.Chmod(filepath.Join(root, "opt/agent/omp/omp.real"), 0o775); err != nil {
					t.Fatal(err)
				}
			},
			faults: []string{"/opt/agent/omp/omp.real has mode", "its group or others can write"},
		},
		{
			name: "another owner",
			plant: func(_ *testing.T, _ string, check *installedLaunchCheck) {
				owner := check.owners[installedLaunchRoot]
				check.owners[installedLaunchRoot] = [2]int{owner[0] + 1, owner[1]}
			},
			faults: []string{"/opt/omp/bin/omp is owned by", "/opt/agent/omp/omp is owned by"},
		},
		{
			name: "another image user",
			plant: func(_ *testing.T, _ string, check *installedLaunchCheck) {
				owner := check.owners[installedLaunchImageUser]
				check.owners[installedLaunchImageUser] = [2]int{owner[0], owner[1] + 1}
			},
			faults: []string{"/opt/agent/dotfiles/scripts/agent-secrets-session is owned by"},
		},
		{
			name: "resolved file missing",
			plant: func(t *testing.T, root string, _ *installedLaunchCheck) {
				if err := os.Remove(filepath.Join(root, "usr/bin/python3.resolved")); err != nil {
					t.Fatal(err)
				}
			},
			faults: []string{"resolve /usr/bin/python3", "no file was read"},
		},
	} {
		root, pins := installedLaunchTree(t, expected)
		check := ownCheck(root)
		row.plant(t, root, check)
		requireLaunchFilesRefused(t, row.name, check.check(expected, installedLaunchPinsValue(pins)), row.faults...)
	}
	root, pins := installedLaunchTree(t, expected)
	if home, err := installedLaunchHome(root); err != nil || home != installedLaunchTestHome {
		t.Errorf("the home of a tree laid out under %s reads as %q, %v", installedLaunchTestHome, home, err)
	}
	// An image whose entry links to another home gives another inventory, which the release's
	// pins do not match: the check refuses it before it reads a file.
	check := ownCheck(root)
	moved := installedLaunchPairings("/srv/agent")["previous"]
	requireLaunchFilesRefused(t, "an entry that links to another home", check.check(moved, installedLaunchPinsValue(pins)), "/srv/agent/omp/omp has no pin", "no file was read")
	if check.reads != 0 {
		t.Errorf("an entry that links to another home: the check read %d files", check.reads)
	}
	link := filepath.Join(root, "opt/omp/bin/omp")
	for _, target := range []string{"/opt/agent/omp/omp.real", "/opt/agent/bin/omp", "/omp/omp", "opt/agent/omp/omp", "/opt/agent/omp/../omp/omp"} {
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		if home, err := installedLaunchHome(root); err == nil {
			t.Errorf("the entry's link to %q gave the home %q, want a refusal", target, home)
		}
	}
	for _, value := range []string{"/opt/agent/omp/omp", "opt/agent/omp/omp=" + strings.Repeat("a", 64), "/opt/agent/omp/omp=" + strings.Repeat("A", 64), "/opt/agent/omp/../omp/omp=" + strings.Repeat("a", 64)} {
		if _, err := parseInstalledLaunchPins(value); err == nil {
			t.Errorf("parseInstalledLaunchPins accepted the malformed pin %q", value)
		}
	}
	for _, row := range []struct {
		set     map[string]string
		pairing string
		refusal string
	}{
		{set: map[string]string{}, pairing: ""},
		{set: map[string]string{installedLaunchFilesVariable: "x"}, refusal: "names the pairing"},
		{set: map[string]string{installedReportsVariable: "1"}, pairing: "reporting"},
		{set: map[string]string{installedReportsVariable: "yes"}, refusal: "not 1"},
		{set: map[string]string{installedPreviousReaperVariable: "/opt/agent/omp/omp-reaper"}, pairing: "previous"},
		{set: map[string]string{installedReportsVariable: "1", installedPreviousReaperVariable: "x"}, refusal: "different pairings"},
	} {
		for _, name := range []string{installedLaunchFilesVariable, installedLaunchEntryVariable, installedReportsVariable, installedPreviousReaperVariable} {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
		for name, value := range row.set {
			t.Setenv(name, value)
		}
		pairing, err := installedLaunchPairing()
		switch {
		case row.refusal != "" && (err == nil || !strings.Contains(err.Error(), row.refusal)):
			t.Errorf("with %v the pairing is %q and %v, want a refusal naming %q", row.set, pairing, err, row.refusal)
		case row.refusal == "" && (err != nil || pairing != row.pairing):
			t.Errorf("with %v the pairing is %q and %v, want %q", row.set, pairing, err, row.pairing)
		}
	}
}
