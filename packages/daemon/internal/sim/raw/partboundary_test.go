package raw

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Admission reconciliation is work of the process that wrote it, not of the release that was
// ready before it. Both boot-marker spellings keep nanosecond precision; a boot whose first line
// is readiness keeps that boundary.
func TestAReleaseOwnsItsBootReconciliationBeforeReadiness(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, start, released string
		markers               []string
	}{
		{
			name: "process start", start: "2001-03-05T11:00:00.123456789Z", released: "2001-03-05T11:00:05.234567891Z",
			markers: []string{
				`{"time":"2001-03-05T11:00:00.123456789Z","level":"INFO","msg":"daemon: opening the store; a connection error that the next attempt can clear is tried again"}`,
				`{"time":"2001-03-05T11:00:00.123456790Z","level":"INFO","msg":"daemon: stale-plugin relaunches install"}`,
				`{"time":"2001-03-05T11:00:00.123456791Z","level":"INFO","msg":"legion workflow boot stage","stage":"prompts"}`,
			},
		},
		{
			name: "first boot stage", start: "2001-03-05T11:00:00.123456789Z", released: "2001-03-05T11:00:05.234567891Z",
			markers: []string{
				`{"time":"2001-03-05T11:00:00.123456789Z","level":"INFO","msg":"legion workflow boot stage","stage":"prompts"}`,
				`{"time":"2001-03-05T11:00:01Z","level":"INFO","msg":"legion workflow boot stage","stage":"store"}`,
			},
		},
		{name: "readiness only", start: "2001-03-05T11:01:00.345678912Z", released: "2001-03-05T11:01:05.234567891Z"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			manifest := shortWindow(t)
			manifest.Parts[0].Release, manifest.Parts[0].Rule = "legion-v19.57.3", "legion-v19.57.3"
			manifest.Parts = append(manifest.Parts, RawPart{
				Start: mustAt(t, "2001-03-05T10:59:00Z"), Release: "legion-v20.42.5",
				Commit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Rule: "legion-v20.42.5",
			})
			lines := []string{
				bootLine,
				`{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
			}
			lines = append(lines, row.markers...)
			reconciled := fmt.Sprintf(`{"time":%q,"level":"INFO","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`, row.released)
			ready := `{"time":"2001-03-05T11:01:00.345678912Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`
			if len(row.markers) > 0 {
				lines = append(lines, reconciled, ready)
			} else {
				lines = append(lines, ready, reconciled)
			}
			dir := writeRawDir(t, manifest, map[string]string{
				RawLogFile:                     jsonLines(lines...),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:30:00", "todo", "", nil),
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			want := []window.Part{
				{From: mustAt(t, "2001-03-05T09:00:05Z"), To: mustAt(t, row.start), Release: "legion-v19.57.3",
					Commit: manifest.Parts[0].Commit, Rule: "legion-v19.57.3"},
				{From: mustAt(t, row.start), To: manifest.To, Release: "legion-v20.42.5",
					Commit: manifest.Parts[1].Commit, Rule: "legion-v20.42.5"},
			}
			if !reflect.DeepEqual(w.Parts, want) {
				t.Errorf("Parts = %+v; want %+v", w.Parts, want)
			}
			slots := w.Issues["ACME-1"].Timeline.Slots
			if len(slots) != 1 || !slots[0].End.Equal(mustAt(t, row.released)) {
				t.Fatalf("reconciled slots = %+v; want the logged release", slots)
			}
			var release string
			for _, part := range w.Parts {
				if !slots[0].End.Before(part.From) && slots[0].End.Before(part.To) {
					release = part.Release
				}
			}
			if release != "legion-v20.42.5" {
				t.Errorf("reconciliation belongs to %q; want legion-v20.42.5", release)
			}
			if len(row.markers) > 0 {
				if len(w.Boots) != 2 || !w.Boots[1].At.Equal(w.Parts[1].From) ||
					!w.Boots[1].Started.Equal(mustAt(t, "2001-03-05T11:01:00.345678912Z")) {
					t.Errorf("Boots = %+v; want the part at the trace's process start, before readiness", w.Boots)
				}
			}
		})
	}
}

func TestAProcessStartWithoutReadinessDoesNotMatchAPart(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	manifest.Parts = append(manifest.Parts, RawPart{
		Start: mustAt(t, "2001-03-05T11:00:00Z"), Release: "legion-v22.14.1",
		Commit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Rule: "legion-v22.14.1",
	})
	dir := writeRawDir(t, manifest, map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"daemon: opening the store; a connection error that the next attempt can clear is tried again"}`),
	})
	if _, err := Build(dir, BuildOptions{}); err == nil || !strings.Contains(err.Error(), "boot") {
		t.Fatalf("Build = %v; want refusal of the unmatched part", err)
	}
}
