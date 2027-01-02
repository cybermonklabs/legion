package docs

import (
	"context"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
)

type forkHistoryStore struct {
	VersionedStore
	update     []byte
	generation int64
}

func (p *forkHistoryStore) Load(context.Context, string) (persistence.LoadResult, error) {
	return persistence.LoadResult{Update: p.update, Version: 1}, nil
}

func (p *forkHistoryStore) LoadRoom(context.Context, string) (StoredLoad, error) {
	return StoredLoad{Update: p.update, Version: 1, Generation: p.generation}, nil
}

func (p *forkHistoryStore) LoadForEdit(context.Context, string, crdt.ClientID) (LoadedDocument, error) {
	return LoadedDocument{}, nil
}

type forkHistoryEditStore struct {
	forkHistoryStore
}

func (p *forkHistoryEditStore) LoadForEdit(ctx context.Context, _ string, client crdt.ClientID) (LoadedDocument, error) {
	doc, err := editDocument(ctx, memoryUpdates([][]byte{p.update}), client, maxUpdateItems)
	return LoadedDocument{Doc: doc, Stamp: DocumentStamp{Version: 1}, Generation: p.generation}, err
}

func TestAFirstForkTracksTheClientIDItsHistoryLeavesIt(t *testing.T) {
	t.Parallel()
	for _, fork := range []string{"warm", "cold", "cold one decode"} {
		t.Run(fork, func(t *testing.T) {
			room := newDocumentCopy(crdt.WithClientID(7))
			room.Transact(typeParagraph(room, "old"))
			service := &Service{srv: newRoomServer(websocket.NewServer())}
			write := &liveWrite{artifactID: "r", clientID: 7, state: newRoomState()}
			history := forkHistoryStore{update: crdt.EncodeStateAsUpdateV1(room, nil), generation: 3}
			var forked *crdt.Doc
			var err error
			switch fork {
			case "warm":
				forked, err = service.warmFork(context.Background(), write, room, preloadedEdit{})
			case "cold":
				service.persistence = &history
				forked, err = service.coldFork(context.Background(), write, historyHead{head: 1, generation: history.generation}, 0)
			default:
				service.persistence = &forkHistoryEditStore{forkHistoryStore: history}
				forked, err = service.coldFork(context.Background(), write, historyHead{head: 1, generation: history.generation}, 0)
			}
			if err != nil {
				t.Fatal(err)
			}
			if forked.ClientID() == 7 {
				t.Fatal("the fixture did not rotate the colliding client ID")
			}
			if write.clientID != forked.ClientID() {
				t.Fatalf("write client ID = %d, fork client ID = %d", write.clientID, forked.ClientID())
			}
			if fork != "warm" && write.generation != history.generation {
				t.Fatalf("the cold write's history generation = %d, want its load's %d", write.generation, history.generation)
			}
			forked.Transact(typeParagraph(forked, "new"))
			tracked, err := pmdoc.AuthoredTextRuns(forked.GetXmlFragment(fragmentName), write.clientID, 0, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(tracked) == 0 {
				t.Fatal("the write's client ID tracks none of its inserted text")
			}
		})
	}
}
