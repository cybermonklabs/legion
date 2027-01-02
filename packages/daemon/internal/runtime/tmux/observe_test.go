package tmux

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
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
	stdout := "%0\t@0\t\t\"sleep 3600\"\t1790103321\n" +
		"%1\t@1\tlegion-omp\t/bin/sh -c \"cd /w && /opt/legion worker-shim --connect unix:///s -- omp \\\"a\\n\\nb\\ttab\\\"\"\t1790103321\n" +
		"%2\t@1\tlegion-omp\t/bin/sh -c \"cd /w && /opt/legion worker-shim --connect unix:///s -- omp\"\t1790103322\n" +
		"%3\t@1\tlegion-omp\tbash\t1790103322\n" +
		"%4\t@5\tlegion-other\t/bin/sh -c \"legion worker-shim\"\t1790103322\n" +
		"%5\t@1\tlegion-omp\t/bin/sh -c \"legion worker-shim\"\t\n" +
		"%6\t@1\tlegion-omp\t/bin/sh -c \"cd /w && /opt/legion pane-host launcher --connect unix:///s -- claude\"\t1790103323\n"
	got := readUnknownPanes(stdout, "legion-omp", map[string]bool{"%2": true})
	want := []ownedPane{
		{id: "%1", window: "@1", activity: time.Unix(1790103321, 0)},
		{id: "%6", window: "@1", activity: time.Unix(1790103323, 0)},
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
