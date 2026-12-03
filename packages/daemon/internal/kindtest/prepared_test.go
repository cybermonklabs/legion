package kindtest

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// recorder is a testing.TB that keeps the failure or the skip readPrepared gives it and ends the
// goroutine it runs on, as a real test's FailNow and SkipNow do, so the test reads what a kind test
// would have been told.
type recorder struct {
	testing.TB
	failed, skipped string
}

func (r *recorder) Helper() {}

func (r *recorder) Fatalf(format string, args ...any) {
	r.failed = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func (r *recorder) Skipf(format string, args ...any) {
	r.skipped = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// A kind test under GITHUB_ACTIONS adopts the cluster of a set-up that passed and imported the
// image under test, named by the files .github/actions/kind/cluster.sh leaves (its name, the API
// server's port, the kind it fetched), and fails, naming PreparedEnv's directory and what is wrong
// with it, where the set-up has not ended, failed, or imported another image.
func TestARigAdoptsThePreparedClusterOfASetUpThatPassedAndFailsNamingAnyOther(t *testing.T) {
	// Not parallel: it calls t.Setenv.
	t.Setenv("GITHUB_ACTIONS", "true")
	image := ImageRepository + "@sha256:" + strings.Repeat("a", 64)
	setUp := func(t *testing.T, files map[string]string) string {
		dir := t.TempDir()
		for name, text := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(text+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return dir
	}
	read := func(t *testing.T, dir string) (*Rig, *recorder) {
		r, seen := &Rig{Image: image}, &recorder{TB: t}
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.readPrepared(seen, dir)
		}()
		<-done
		return r, seen
	}
	passed := map[string]string{"status": "0", "image": image, "name": "legion-rig-setup", "port": "41234"}

	t.Run("passed", func(t *testing.T) {
		dir := setUp(t, passed)
		r, seen := read(t, dir)
		if seen.failed != "" || seen.skipped != "" {
			t.Fatalf("a set-up that passed failed the test with %q and skipped it with %q, want neither", seen.failed, seen.skipped)
		}
		if r.prepared != dir || r.work != dir || r.Name != "legion-rig-setup" || r.Issuer != "https://127.0.0.1:41234" ||
			r.kind != filepath.Join(dir, "fetched", "kind") {
			t.Errorf("the rig adopted prepared %q, work %q, name %q, issuer %q and kind %q; want %s twice, legion-rig-setup, https://127.0.0.1:41234 and %s",
				r.prepared, r.work, r.Name, r.Issuer, r.kind, dir, filepath.Join(dir, "fetched", "kind"))
		}
	})

	for _, c := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"not ended", map[string]string{"image": image, "name": "legion-rig-setup", "port": "41234"},
			[]string{"cannot read that set-up's status"}},
		{"failed", map[string]string{"status": "1", "image": image, "name": "legion-rig-setup", "port": "41234"},
			[]string{"that set-up exited 1", "log"}},
		{"another image", map[string]string{"status": "0", "image": ImageRepository + "@sha256:" + strings.Repeat("b", 64), "name": "legion-rig-setup", "port": "41234"},
			[]string{image, "@sha256:" + strings.Repeat("b", 64)}},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := setUp(t, c.files)
			_, seen := read(t, dir)
			want := append([]string{"ci.yaml's kind job", dir, PreparedEnv}, c.want...)
			for _, part := range want {
				if !strings.Contains(seen.failed, part) {
					t.Errorf("the test failed with %q; want a failure naming %q", seen.failed, part)
				}
			}
			if seen.skipped != "" {
				t.Errorf("the test skipped with %q under GITHUB_ACTIONS=true; want a failure", seen.skipped)
			}
		})
	}
}
