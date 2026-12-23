package main

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
)

// restoreTemplate is the template TestKeywordVersionsRestoreWritesEachWholeVectorBack clones:
// project ACME, the short specs that hold each kind of version the pass and the restore handle,
// and a comment, a message and an ask (textversionstest.WriteVersionKinds), and the fill of their
// events with every row whole, the message's row as a build before release 1 wrote it
// (baseFillMessageRow). The fill is textversions.FillToHorizon, the exported fill, since
// textversions' fill that does not rest between its batches is unexported: it rests after each
// batch as long as the batch ran, a few tens of milliseconds on the short specs, which every run
// of the binary pays. The rows it writes are the same. TestMain names it (storetest.RunProcesses),
// so the binary writes it once, before the tests.
var restoreTemplate = storetest.Filled{Key: "the restore test's short specs of each version kind", Fill: fillRestoreTemplate}

// restoreKinds is what restoreTemplate's Fill wrote: the writer's answer for the short specs. The
// Fill sets it, once: storetest runs a Filled's Fill once per test binary, before m.Run under
// RunProcesses, and otherwise inside the sync.Once that each OpenFilled of the template waits on,
// so a test that reads it after its OpenFilled of the template reads what the Fill set. No test
// changes it.
var restoreKinds textversionstest.VersionKinds

// fillRestoreTemplate is restoreTemplate's Fill. Its writers fail through
// textversionstest.WriteFixture, and take no connection they do not give back: textversionstest's
// writers run each statement on database's pool and each transaction through
// textversionstest.Commit, which rolls it back on every way out, its failer's panic included. The
// broker and the horizon hold no connection of their own between their reads, so there is nothing
// to close. It keeps what the writer answered in restoreKinds once the fill has returned.
func fillRestoreTemplate(ctx context.Context, database *store.Store) error {
	var kinds textversionstest.VersionKinds
	if err := textversionstest.WriteFixture(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		kinds = textversionstest.WriteVersionKinds(t, database, events.NewBroker())
	}); err != nil {
		return fmt.Errorf("write the versions of each kind: %w", err)
	}
	if err := textversions.FillToHorizon(ctx, database, events.NewHorizon(database.Pool), dispatchversions.HeadForm); err != nil {
		return fmt.Errorf("fill the versions' events: %w", err)
	}
	if written, err := database.Pool.Exec(ctx, baseFillMessageRow); err != nil || written.RowsAffected() != 1 {
		return fmt.Errorf("write the message's row as a build before release 1 wrote it: wrote %d rows, want 1 (%v)", written.RowsAffected(), err)
	}
	restoreKinds = kinds
	return nil
}

// baseFillMessageRow puts the row of the fixture's message.created in place as a build before
// release 1 wrote it, of kind message, with the vector that build's fill made (search_vector over
// search_text of its body). This build's fill writes that version under kind comment, so only a
// table such a build filled holds a row of kind message, and the restore must leave it as it is.
// The fill's cursor stands past the event, so no later fill writes the event's row again.
const baseFillMessageRow = `
	with written as (
		delete from search_text_versions v using events e
		 where e.id = v.event_id and e.type = 'message.created' and v.kind = 'comment'
		returning v.id, v.issue_key, v.project_key, v.event_id, v.event_seq, v.started_at, v.body, v.body_from)
	insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search)
	select 'message', id, issue_key, project_key, event_id, event_seq, started_at, body, body_from, search_vector('', search_text(body))
	  from written`
