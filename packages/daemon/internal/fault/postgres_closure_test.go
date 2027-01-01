package fault_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestThePackagesThatUseFaultWithoutPostgresLinkNoPostgresDriver(t *testing.T) {
	t.Parallel()
	const modulePath = "github.com/sjawhar/legion/daemon"
	roots := []string{"fault", "claim", "registry", "procgroup", "paneuser"}
	dir := testcheckout.In(t, filepath.Join("..", ".."))
	path := filepath.Join(dir, "..", "..", ".github", "go-release-targets.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var targets struct{ Legion []string }
	if err := json.Unmarshal(raw, &targets); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if len(targets.Legion) == 0 {
		t.Fatalf("%s lists no Legion release target", path)
	}
	args := []string{"list", "-f", `{{.ImportPath}} {{join .Deps " "}}`}
	for _, root := range roots {
		args = append(args, "./internal/"+root)
	}
	for _, target := range targets.Legion {
		goos, goarch, ok := strings.Cut(target, "/")
		if !ok || goos == "" || goarch == "" {
			t.Fatalf("%s lists %q, which is not GOOS/GOARCH", path, target)
		}
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), testwait.Bounded(t, 45*time.Second, 5*time.Second))
			defer cancel()
			list := exec.CommandContext(ctx, "go", args...)
			list.Dir = dir
			list.Env = append(list.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+goarch)
			list.WaitDelay = time.Second
			out, err := testgo.Output(list)
			if err != nil {
				t.Fatal(err)
			}
			deps := make(map[string][]string)
			for line := range strings.Lines(string(out)) {
				if fields := strings.Fields(line); len(fields) > 0 {
					deps[fields[0]] = fields[1:]
				}
			}
			for _, root := range roots {
				pkg := modulePath + "/internal/" + root
				if !slices.Contains(deps[pkg], "runtime") {
					t.Fatalf("go list did not enumerate %s and its dependencies", pkg)
				}
				for _, dep := range deps[pkg] {
					if strings.HasPrefix(dep, "github.com/jackc/") {
						t.Errorf("%s links %s", pkg, dep)
					}
				}
				t.Logf("%s: enumerated %d dependencies", pkg, len(deps[pkg]))
			}
		})
	}
}
