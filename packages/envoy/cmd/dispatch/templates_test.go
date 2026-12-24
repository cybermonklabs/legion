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

var restoreTemplate = storetest.Filled{Key: "the restore test's short specs of each version kind", Fill: fillRestoreTemplate}

var restoreKinds textversionstest.VersionKinds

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
