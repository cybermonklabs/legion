//go:build editorengine && multiprocess && testhooks

package main

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

const editorCodeSetting = "DISPATCH_EDITOR_CODE"

func init() { defaultHookSettings[editorCodeSetting] = "on" }

func TestNoAcknowledgedEditIsLostWhenTheSwitchIsTurned(t *testing.T) {
	t.Parallel()
	goWriter := doctext.Go().Writer()
	for _, turn := range []struct {
		name, from, to string
		writers        []int
	}{
		{"on", "off", "on", []int{goWriter, doctext.EditorWriter}},
		{"off", "on", "off", []int{doctext.EditorWriter, goWriter}},
	} {
		t.Run(turn.name, func(t *testing.T) {
			t.Parallel()
			dispatchSlots.reserve(t, 2)
			run := newAcknowledgedEditsRun(t, startPairWithAHeldStore(t, map[string]string{editorCodeSetting: turn.from}))
			run.releaseWithAppendsHeld(t)
			replacement := run.pair.startProcessSettling(t, map[string]string{editorCodeSetting: turn.to}, 100*time.Millisecond)
			replacement.waitHealthy(t)
			run.requireEveryAcknowledgedEditStoredOnce(t, replacement)
			run.awaitVersionWithEveryEdit(t, replacement)
			typed := run.browser.send(t, run.ledger.marker(browserWriter))
			if state := run.browser.answer(t, typed); state != editAcknowledged {
				t.Fatalf("the edit %s typed after the switch is %s, want acknowledged:\n%s", typed.marker, state, replacement.Output.String())
			}
			stored := run.awaitVersionWithEveryEdit(t, replacement)
			if writers := writersInTurn(stored); !slices.Equal(writers, turn.writers) {
				t.Errorf("the versions come from the writers %v in turn, want %v", writers, turn.writers)
			}
		})
	}
}

type storedVersion struct {
	Number, Writer int
	Text           string
}

func (run *acknowledgedEditsRun) awaitVersionWithEveryEdit(t *testing.T, process *dispatchProcess) []storedVersion {
	t.Helper()
	return testwait.Until(t, "the newest version to hold every acknowledged edit once", func() ([]storedVersion, bool) {
		rows, err := run.pair.database.Pool.Query(testwait.Context(t), `
			select v.number, v.renderer_version, `+dispatchversions.TextOf("v")+`
			from artifact_versions v where v.artifact_id = $1 order by v.number`, run.artifactID)
		if err != nil {
			t.Fatalf("read the versions: %v", err)
		}
		stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedVersion])
		if err != nil {
			t.Fatalf("read the versions: %v\n%s", err, process.Output.String())
		}
		counts := run.ledger.count(t, stored[len(stored)-1].Text)
		return stored, counts.missing == 0 && counts.twice == 0
	})
}

func writersInTurn(stored []storedVersion) []int {
	var writers []int
	for _, version := range stored {
		writers = append(writers, version.Writer)
	}
	return slices.Compact(writers)
}
