package docs

import (
	"context"
	"maps"

	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

func (l *Ledger) queuedOwedRows(rooms []string, lastActor *model.Actor, setLastActor bool, person *model.Actor, setPerson bool) {
	if l.owedRows == nil {
		l.owedRows = make(map[string]queuedOwedRow, len(rooms))
	}
	for _, room := range rooms {
		row := l.owedRows[room]
		if setLastActor {
			row.sourceSet, row.source = true, lastActor
		}
		if setPerson {
			row.personSet, row.person = true, person
		}
		l.owedRows[room] = row
	}
}

type queuedAskAuthor struct {
	actor    model.Actor
	replaces bool
}

func (l *Ledger) queuedAskAuthors(artifactID string, authors map[string]model.Actor, replaces bool) {
	if l.askAuthors == nil {
		l.askAuthors = make(map[string]map[string]queuedAskAuthor, 1)
	}
	queued := l.askAuthors[artifactID]
	if queued == nil {
		queued = make(map[string]queuedAskAuthor, len(authors))
		l.askAuthors[artifactID] = queued
	}
	for block, actor := range authors {
		if _, recorded := queued[block]; replaces || !recorded {
			queued[block] = queuedAskAuthor{actor: actor, replaces: replaces}
		}
	}
}

func (l *Ledger) queuedAuthors(artifactID string, authors []pendingAuthor) {
	if l.owedAuthors == nil {
		l.owedAuthors = make(map[string]map[string]model.Actor, 1)
	}
	owed := l.owedAuthors[artifactID]
	if owed == nil {
		owed = make(map[string]model.Actor, len(authors))
		l.owedAuthors[artifactID] = owed
	}
	for _, author := range authors {
		mergeAuthor(owed, author.actor)
	}
}

func (l *Ledger) recordSettlementCredit(ctx context.Context) error {
	for _, written := range l.versions {
		if err := deleteCapturedPendingAuthors(ctx, l.tx, written.artifactID, written.capture); err != nil {
			return err
		}
	}
	released := l.releasedAuthors()
	for artifactID, seed := range l.seeds {
		if err := recordAskAuthors(ctx, l.tx, artifactID, seededAskAuthors(seed)); err != nil {
			return err
		}
		if _, listed := released[artifactID][actorKey(seed.actor)]; listed {
			continue
		}
		if err := recordLatestEditSource(ctx, l.tx, artifactID, &seed.actor); err != nil {
			return err
		}
	}
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if write.actor == nil {
			continue
		}
		pending := pendingAuthorsOf(write.credits, func(key string) persistence.Version { return write.creditedBy[key] })
		if err := upsertPendingAuthors(ctx, l.tx, artifactID, pending); err != nil {
			return err
		}
		if err := recordLatestEditSource(ctx, l.tx, artifactID, write.actor); err != nil {
			return err
		}
		kept := writtenAskAuthors(write)
		anew := make(map[string]model.Actor, len(write.newAskBlockIDs))
		for id := range write.newAskBlockIDs {
			if author, written := kept[id]; written {
				anew[id] = author
				delete(kept, id)
			}
		}
		var plan appendPlan
		if err := queueAskAuthors(ctx, l.tx, &plan, artifactID, kept, false); err != nil {
			return err
		}
		if err := queueAskAuthors(ctx, l.tx, &plan, artifactID, anew, true); err != nil {
			return err
		}
		if err := plan.send(ctx, l.tx); err != nil {
			return err
		}
	}
	return nil
}

func seededAskAuthors(seed ledgerSeed) map[string]model.Actor {
	ids := seed.askBlocks
	authors := make(map[string]model.Actor, len(ids))
	for id := range ids {
		authors[id] = seed.actor
	}
	return authors
}

func writtenAskAuthors(write *liveWrite) map[string]model.Actor {
	authors := make(map[string]model.Actor, len(write.addedAskBlockIDs)+len(write.carriedAskAuthors))
	for id := range write.addedAskBlockIDs {
		authors[id] = *write.actor
	}
	maps.Copy(authors, write.carriedAskAuthors)
	return authors
}

func (l *Ledger) releasedAuthors() map[string]map[string]struct{} {
	released := make(map[string]map[string]struct{}, len(l.versions))
	for _, written := range l.versions {
		keys := released[written.artifactID]
		if keys == nil {
			keys = make(map[string]struct{}, len(written.version.Authors))
			released[written.artifactID] = keys
		}
		for _, actor := range written.version.Authors {
			keys[actorKey(actor)] = struct{}{}
		}
	}
	return released
}

func (l *Ledger) creditRooms() {
	for artifactID, seed := range l.seeds {
		state := l.service.lockState(artifactID)
		state.creditSeq.Add(1)
		state.registerAskAuthors(seed.askBlocks, seed.actor)
		l.service.unlockState(artifactID, state)
	}
	for _, artifactID := range l.order {
		write := l.live[artifactID]
		if write.actor == nil {
			continue
		}
		state := l.service.lockState(artifactID)
		state.creditSeq.Add(1)
		if write.actor != nil {
			state.registerCarriedAskAuthors(write.carriedAskAuthors)
			state.registerAskAuthors(write.addedAskBlockIDs, *write.actor)
		}
		l.service.unlockState(artifactID, state)
	}
}
