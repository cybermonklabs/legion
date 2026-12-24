package intake

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func TestProjectWakeRehearsalPacesOnlyTheProjectDurable(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "faults")
	if err := os.WriteFile(file, []byte("ack-pace\n"), 0600); err != nil {
		t.Fatal(err)
	}
	observe := func(paceProject, paceShared bool) ([]time.Duration, []time.Duration) {
		start := time.Unix(0, 0)
		makeRun := func(pace bool) (consumerRun, *time.Time) {
			now := start
			if !pace {
				return consumerRun{}, &now
			}
			return consumerRun{projectWake: &projectWake{rehearsal: &wakeRehearsal{
				file: file, now: func() time.Time { return now },
				sleep: func(_ context.Context, duration time.Duration) error { now = now.Add(duration); return nil },
			}}}, &now
		}
		project, projectNow := makeRun(paceProject)
		shared, sharedNow := makeRun(paceShared)
		drive := func(run consumerRun, now *time.Time) []time.Duration {
			var acks []time.Duration
			for _, arrival := range []time.Duration{0, 30 * time.Second, time.Minute, 90 * time.Second} {
				if due := start.Add(arrival); due.After(*now) {
					*now = due
				}
				if err := run.ackWakeRehearsal(t.Context(), func() error { acks = append(acks, now.Sub(start)); return nil }, func() error { return nil }); err != nil {
					t.Fatal(err)
				}
			}
			return acks
		}
		return drive(project, projectNow), drive(shared, sharedNow)
	}
	wantProject := []time.Duration{0, time.Minute, 2 * time.Minute, 3 * time.Minute}
	wantShared := []time.Duration{0, 30 * time.Second, time.Minute, 90 * time.Second}
	check := func(project, shared []time.Duration) bool {
		return reflect.DeepEqual(project, wantProject) && reflect.DeepEqual(shared, wantShared)
	}
	if check(observe(false, false)) || check(observe(true, true)) {
		t.Fatal("the pace or shared-durable control failed to expose the incorrect acknowledgements")
	}
	if project, shared := observe(true, false); !check(project, shared) {
		t.Errorf("project acknowledgements = %v; shared = %v", project, shared)
	}
}
