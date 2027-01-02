package tmux

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestReadUnknownWindows(t *testing.T) {
	t.Parallel()
	stdout := "@0\t\t1790103302\n" +
		"@1\tlegion-omp\t1790103302\n" +
		"@2\tlegion-omp\t1790100000\n" +
		"@3\tlegion-other\t1790103302\n" +
		"@4\tlegion-omp\tnot-a-time\n" +
		"garbage\n"
	got := readUnknownWindows(stdout, "legion-omp", map[string]bool{"@1": true})
	want := []ownedWindow{{id: "@2", activity: time.Unix(1790100000, 0)}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("readUnknownWindows = %+v, want %+v", got, want)
	}
}

func TestReadUnknownPanes(t *testing.T) {
	t.Parallel()
	const shim = "/bin/sh -c \"cd /w && /opt/legion worker-shim --connect unix:///s -- omp \\\"a\\n\\nb\\ttab\\\"\""
	const launcher = "/bin/sh -c \"cd /w && /opt/legion pane-host launcher --connect unix:///s -- claude\""
	stdout := "%0\t@0\t\t\"sleep 3600\"\t1790103321\n" +
		"%1\t@1\tlegion-omp\t" + shim + "\t1790103321\n" +
		"%2\t@1\tlegion-omp\t/bin/sh -c \"cd /w && /opt/legion worker-shim --connect unix:///s -- omp\"\t1790103322\n" +
		"%3\t@1\tlegion-omp\tbash\t1790103322\n" +
		"%4\t@5\tlegion-other\t/bin/sh -c \"legion worker-shim\"\t1790103322\n" +
		"%5\t@1\tlegion-omp\t/bin/sh -c \"legion worker-shim\"\t\n" +
		"%6\t@1\tlegion-omp\t" + launcher + "\t1790103323\n"
	got := readUnknownPanes(stdout, "legion-omp", map[string]bool{"%2": true})
	want := []ownedPane{
		{id: "%1", window: "@1", command: shim, activity: time.Unix(1790103321, 0)},
		{id: "%6", window: "@1", command: launcher, activity: time.Unix(1790103323, 0)},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("readUnknownPanes = %+v, want %+v", got, want)
	}
}

func TestAGraceZeroSweepReapsOrphansWhoseActivityIsALaterSecondThanTheSweepBegan(t *testing.T) {
	t.Parallel()
	const socket = "legion-omp"
	began := time.Date(2026, 11, 16, 6, 35, 30, 980_000_000, time.UTC)
	windowsSecond, panesSecond := began.Truncate(time.Second).Add(time.Second), began.Truncate(time.Second).Add(2*time.Second)
	moment := began
	r := &Runtime{
		socket:    socket,
		now:       func() time.Time { return moment },
		log:       slog.New(slog.DiscardHandler),
		tracked:   map[string]*trackedProcess{},
		displaced: map[claim.Token]runtime.Locator{},
	}
	r.track(runtime.Locator{
		Runtime: runtime.RuntimeTmux, Claim: "legion-omp-legion-1-architect", Incarnation: "4242:1",
		Tmux: &runtime.TmuxLocator{Window: "@2", Pane: "%2"},
	}, "LEGION-1", ghrepo.Repository{}, "", claim.RoleArchitect)
	var kills [][]string
	r.run = func(_ context.Context, argv []string) (result, error) {
		switch verb(argv) {
		case "list-windows":
			moment = windowsSecond.Add(10 * time.Millisecond)
			return result{stdout: fmt.Sprintf("@1\t%[1]s\t%[2]d\n@2\t%[1]s\t%[2]d\n", socket, windowsSecond.Unix())}, nil
		case "list-panes":
			moment = panesSecond.Add(10 * time.Millisecond)
			return result{stdout: fmt.Sprintf("%%2\t@2\t%[1]s\t/bin/sh -c \"legion worker-shim\"\t%[2]d\n"+
				"%%3\t@2\t%[1]s\t/bin/sh -c \"legion worker-shim\"\t%[2]d\n", socket, panesSecond.Unix())}, nil
		case "kill-window", "kill-pane":
			kills = append(kills, argv)
			return result{}, nil
		}
		return result{}, fmt.Errorf("the stand-in tmux server answers no %q", argv)
	}
	if err := r.ReconcileOrphans(context.Background(), nil, 0); err != nil {
		t.Fatalf("ReconcileOrphans: %v", err)
	}
	if want := [][]string{killWindowArgv(socket, "@1"), killPaneArgv(socket, "%3")}; !reflect.DeepEqual(kills, want) {
		t.Errorf("a sweep with grace 0 begun at %s killed %q, want the orphan window listed active at %s and the orphan pane listed active at %s, %q",
			began.Format(time.RFC3339Nano), kills, windowsSecond.Format(time.RFC3339), panesSecond.Format(time.RFC3339), want)
	}
}

func TestRealTmuxOrphanSweepKeepsOnlyTheUnlocatedScopesPane(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	spawn := func(spec runtime.SpawnSpec) runtime.Locator {
		t.Helper()
		loc, err := r.rt.Spawn(ctx, spec)
		if err != nil {
			t.Fatalf("Spawn %s: %v", spec.Claim, err)
		}
		return loc
	}
	spec := r.spec("LEGION-4", "LEGION-4", claim.RoleArchitect)
	protected := spawn(spec)
	shared := spawn(r.spec("LEGION-4", "LEGION-4", claim.RoleTester))
	separate := spawn(r.spec("LEGION-5", "LEGION-5", claim.RoleArchitect))
	if protected.Tmux.Window != shared.Tmux.Window || protected.Tmux.Window == separate.Tmux.Window {
		t.Fatalf("want one orphan pane sharing the protected window and one in a separate window, got %v, %v, %v",
			protected.Tmux, shared.Tmux, separate.Tmux)
	}
	list := func(format string) []string {
		return strings.Fields(r.mustTmux("list-panes", "-a", "-F", format))
	}
	before := list("#{pane_id}")
	for _, loc := range []runtime.Locator{protected, shared, separate} {
		if !slices.Contains(before, loc.Tmux.Pane) {
			t.Fatalf("the pane %s of %s was absent before reconciliation: %v", loc.Tmux.Pane, loc.Claim, before)
		}
	}

	restarted := r.newRuntime()
	known := []runtime.Known{{Claim: spec.Claim, Generation: spec.Generation, UnresolvedScope: true}}
	if err := restarted.ReconcileOrphans(ctx, known, 0); err != nil {
		t.Fatalf("ReconcileOrphans: %v", err)
	}
	after := list("#{pane_id}")
	if !slices.Contains(after, protected.Tmux.Pane) {
		t.Errorf("the unresolved scope's pane %s was reaped: %v", protected.Tmux.Pane, after)
	}
	if slices.Contains(after, shared.Tmux.Pane) {
		t.Errorf("the unrelated orphan pane %s sharing the unresolved scope's window survived: %v", shared.Tmux.Pane, after)
	}
	if slices.Contains(list("#{window_id}"), separate.Tmux.Window) {
		t.Errorf("the unrelated unrecorded worker's orphan window %s survived", separate.Tmux.Window)
	}
}

func TestOrphanSweepKeepsAnUnlocatedLauncherWithAQuotedTokenPath(t *testing.T) {
	t.Parallel()
	const socket = "legion-omp"
	const knownClaim = "legion-omp-legion-4-architect"
	r := &Runtime{
		socket:   socket,
		stateDir: "/state $files",
		now:      func() time.Time { return time.Unix(1790103303, 0) },
		log:      slog.New(slog.DiscardHandler),
	}
	var kills [][]string
	r.run = func(_ context.Context, argv []string) (result, error) {
		switch verb(argv) {
		case "list-windows":
			return result{stdout: "@1\tlegion-omp\t1790103302\n"}, nil
		case "list-panes":
			return result{stdout: "%1\t@1\tlegion-omp\t" +
				`/bin/sh -c "exec /opt/legion pane-host launcher --connect unix:///s --token-file '/state \$files/secrets/legion-omp-legion-4-architect' --role architect"` +
				"\t1790103302\n%2\t@1\tlegion-omp\t" +
				`/bin/sh -c "exec /opt/legion pane-host launcher --connect unix:///s --token-file '/state \$files/secrets/legion-omp-legion-4-architect-next' --role architect"` +
				"\t1790103302\n"}, nil
		case "kill-window", "kill-pane":
			kills = append(kills, argv)
			return result{}, nil
		}
		return result{}, fmt.Errorf("the stand-in tmux server answers no %q", argv)
	}
	if err := r.ReconcileOrphans(context.Background(), []runtime.Known{{Claim: knownClaim, UnresolvedScope: true}}, 0); err != nil {
		t.Fatal(err)
	}
	if want := [][]string{killPaneArgv(socket, "%2")}; !reflect.DeepEqual(kills, want) {
		t.Errorf("the sweep requested %q, want only the unrelated pane to be killed with %q", kills, want)
	}
}
