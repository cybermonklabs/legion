package testbin

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
)

// installedEntryVariable names the installed Oh My Pi entry of a build Job's image, such as
// /opt/omp/bin/omp. Only an installed-image Job sets it.
const installedEntryVariable = "LEGION_TEST_INSTALLED_ENTRY"

type nativeFile struct {
	size   int64
	sha256 string
}

// nativeFiles reads each regular file under dir, keyed by its path relative to dir.
func nativeFiles(dir string) (map[string]nativeFile, error) {
	files := map[string]nativeFile{}
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if !entry.Type().IsRegular() {
			return fmt.Errorf("%s is not a regular file", path)
		}
		file, err := os.Open(path)
		if err != nil {
			return err
		}
		defer file.Close()
		sum := sha256.New()
		size, err := io.Copy(sum, file)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		files[relative] = nativeFile{size: size, sha256: hex.EncodeToString(sum.Sum(nil))}
		return nil
	})
	return files, err
}

// compareNatives compares the natives an independent extraction left in independent with the
// cache fillNativesCache filled at fill: the same regular files, each of the same size and SHA-256.
// An independent extraction that holds no file proves nothing, so it is an error of its own.
func compareNatives(independent, fill string) error {
	want, err := nativeFiles(independent)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("independent extraction is empty: %s does not exist", independent)
	}
	if err != nil {
		return fmt.Errorf("independent extraction %s: %w", independent, err)
	}
	if len(want) == 0 {
		return fmt.Errorf("independent extraction is empty: %s holds no file", independent)
	}
	got, err := nativeFiles(fill)
	if err != nil {
		return fmt.Errorf("filled cache %s: %w", fill, err)
	}
	var faults []string
	for _, name := range slices.Sorted(maps.Keys(want)) {
		extracted := want[name]
		filled, ok := got[name]
		switch {
		case !ok:
			faults = append(faults, fmt.Sprintf("%s is missing from the filled cache", name))
		case filled.size != extracted.size:
			faults = append(faults, fmt.Sprintf("%s has size %d in the filled cache and %d in the independent extraction", name, filled.size, extracted.size))
		case filled.sha256 != extracted.sha256:
			faults = append(faults, fmt.Sprintf("%s has sha256 %s in the filled cache and %s in the independent extraction", name, filled.sha256, extracted.sha256))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		if _, ok := want[name]; !ok {
			faults = append(faults, fmt.Sprintf("%s is extra in the filled cache: the independent extraction has no such file", name))
		}
	}
	if len(faults) > 0 {
		return fmt.Errorf("the filled cache %s differs from the independent extraction %s: %s", fill, independent, strings.Join(faults, "; "))
	}
	return nil
}

func writeNatives(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func envValue(env []string, name string) string {
	for _, entry := range env {
		if key, value, ok := strings.Cut(entry, "="); ok && key == name {
			return value
		}
	}
	return ""
}

func TestInstalledNativesMatchAnIndependentExtraction(t *testing.T) {
	t.Parallel()
	controls := t.Run("comparator-controls", func(t *testing.T) {
		natives := map[string]string{
			"pi_natives.linux-x64-modern.node":   "a native module of this platform",
			"pi_natives.linux-x64-baseline.node": "another native module of this platform",
		}
		const changed = "pi_natives.linux-x64-modern.node"
		for _, row := range []struct {
			name   string
			plant  func(t *testing.T, independent, fill string)
			faults []string
		}{
			{name: "same files", plant: func(*testing.T, string, string) {}},
			{
				name: "deleted file",
				plant: func(t *testing.T, _, fill string) {
					if err := os.Remove(filepath.Join(fill, changed)); err != nil {
						t.Fatal(err)
					}
				},
				faults: []string{changed + " is missing from the filled cache"},
			},
			{
				name: "one byte shorter",
				plant: func(t *testing.T, _, fill string) {
					if err := os.Truncate(filepath.Join(fill, changed), int64(len(natives[changed])-1)); err != nil {
						t.Fatal(err)
					}
				},
				faults: []string{fmt.Sprintf("%s has size %d in the filled cache and %d", changed, len(natives[changed])-1, len(natives[changed]))},
			},
			{
				name: "one changed byte",
				plant: func(t *testing.T, _, fill string) {
					text := []byte(natives[changed])
					text[len(text)/2] ^= 0x01
					if err := os.WriteFile(filepath.Join(fill, changed), text, 0o600); err != nil {
						t.Fatal(err)
					}
				},
				faults: []string{changed + " has sha256 "},
			},
			{
				name: "extra file",
				plant: func(t *testing.T, _, fill string) {
					writeNatives(t, fill, map[string]string{"pi_natives.extra.node": "x"})
				},
				faults: []string{"pi_natives.extra.node is extra in the filled cache"},
			},
			{
				name: "empty independent directory",
				plant: func(t *testing.T, independent, _ string) {
					if err := os.RemoveAll(independent); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(independent, 0o700); err != nil {
						t.Fatal(err)
					}
				},
				faults: []string{"independent extraction is empty"},
			},
			{
				name: "absent independent directory",
				plant: func(t *testing.T, independent, _ string) {
					if err := os.RemoveAll(independent); err != nil {
						t.Fatal(err)
					}
				},
				faults: []string{"independent extraction is empty"},
			},
		} {
			dir := t.TempDir()
			independent, fill := filepath.Join(dir, "independent"), filepath.Join(dir, "fill")
			writeNatives(t, independent, natives)
			writeNatives(t, fill, natives)
			row.plant(t, independent, fill)
			err := compareNatives(independent, fill)
			if len(row.faults) == 0 {
				if err != nil {
					t.Errorf("%s: compareNatives refused two equal trees: %v", row.name, err)
				}
				continue
			}
			if err == nil {
				t.Errorf("%s: compareNatives passed a planted fault", row.name)
				continue
			}
			for _, fault := range row.faults {
				if !strings.Contains(err.Error(), fault) {
					t.Errorf("%s: compareNatives gave %q, which does not name %q", row.name, err, fault)
				}
			}
			t.Logf("%s: refused as planted: %v", row.name, err)
		}
	})
	t.Run("installed", func(t *testing.T) {
		entry := os.Getenv(installedEntryVariable)
		if entry == "" {
			t.Skipf("%s is unset: this runs only in an installed-image build Job", installedEntryVariable)
		}
		if !controls {
			t.Fatal("the comparator's controls failed, so a comparison by it would prove nothing")
		}
		env := RequireJobPod(t)
		resolved, err := lookpath.ResolveSessionAgent(entry)
		if err != nil {
			t.Fatalf("resolve the installed entry %s: %v", entry, err)
		}
		t.Logf("%s resolves to %s", entry, resolved)
		extract := exec.Command(resolved, "config", "get", "compaction.remoteEndpoint", "--json")
		extract.Dir, extract.Env = t.TempDir(), env
		if out, err := extract.CombinedOutput(); err != nil {
			t.Fatalf("%s config get under the fresh HOME %s: %v\n%s", resolved, envValue(env, "HOME"), err, out)
		}
		independent := filepath.Join(envValue(env, "HOME"), ".omp", "natives")
		fill, err := fillNativesCache(filepath.Join(t.TempDir(), "cache"), entry)
		if err != nil {
			t.Fatalf("fill a fresh natives cache from %s: %v", entry, err)
		}
		if err := compareNatives(independent, fill); err != nil {
			t.Fatal(err)
		}
		files, err := nativeFiles(independent)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range slices.Sorted(maps.Keys(files)) {
			t.Logf("native %s size %d sha256 %s matches in the independent extraction and the filled cache", name, files[name].size, files[name].sha256)
		}
	})
}
