//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/docs/roombus"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

func holdCloses(t *testing.T, service *Service) (closing <-chan struct{}, letClose func()) {
	t.Helper()
	reserved, released := make(chan struct{}, rebuildCloseLimit+1), make(chan struct{})
	letClose = sync.OnceFunc(func() { close(released) })
	testcleanup.Add(t, letClose)
	service.afterRetireReserved = func(string) {
		signal(reserved)
		<-released
	}
	return reserved, letClose
}

func TestAQuestionIsAnsweredWhileAnotherDocumentClosesForItsRebuild(t *testing.T) {
	t.Parallel()
	var closing <-chan struct{}
	var letClose func()
	pair := ownerQueryProcessesHearing(t, func(owner *Service) roombus.Receiver {
		closing, letClose = holdCloses(t, owner)
		return owner
	})
	kept, other := pair.artifactID, createDocument(t, pair.database, "# Other")
	openByRead(t, pair.taskA, kept)
	editWithVersion(t, pair.taskA, kept, "An edit.")

	type answers struct {
		of  []roombus.Answer
		err error
	}
	answered := make(chan answers, 1)
	standing := queryStanding(t, pair)
	go func() {
		of, err := pair.taskB.askRoomOwner(testwait.Context(t), standing, roombus.QueryHolds)
		answered <- answers{of, err}
	}()
	testwait.Receive(t, "the kept document to start its close", closing)

	body, err := json.Marshal(roombus.Query{ID: uuid.NewString(), Sender: pair.taskB.processID, Room: other, Kind: roombus.QueryHolds, Owner: pair.taskA.processID})
	if err != nil {
		t.Fatal(err)
	}
	if answer := sendOwnerQuestion(t, pair, body); answer.Holds {
		t.Errorf("the answer about the other document = %+v, want that nobody has it open", answer)
	}
	letClose()
	got := testwait.Receive(t, "the answer about the kept document", answered)
	if got.err != nil || len(got.of) != 1 || got.of[0].Holds {
		t.Errorf("the answers about the kept document = %+v, %v; want that its server closed it", got.of, got.err)
	}
}

func TestAServerClosesABoundedNumberOfDocumentsForRebuildsAtOneTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ids := createDocuments(t, database, rebuildCloseLimit+1)
	stopped := clocktest.New(time.Now())
	deps := testServiceDeps(database)
	deps.Clock, deps.RoomIdleClock = stopped, stopped
	service := newSeamService(t, deps)
	service.SetFormGate(formKept)
	closing, letClose := holdCloses(t, service)
	for _, id := range ids {
		openByRead(t, service, id)
		editWithVersion(t, service, id, "An edit.")
	}
	ask := func(id string) <-chan roombus.Answer {
		answered := make(chan roombus.Answer, 1)
		service.Queried(context.Background(), roombus.Query{ID: uuid.NewString(), Sender: "asker", Room: id, Kind: roombus.QueryHolds, Owner: service.processID},
			func(answer roombus.Answer) { answered <- answer })
		return answered
	}
	requireHeldAtOnce := func(what, id string) {
		t.Helper()
		select {
		case answer := <-ask(id):
			if !answer.Holds {
				t.Errorf("%s is answered %+v, want that the document is open", what, answer)
			}
		default:
			t.Errorf("%s waits for a close, want an answer at once", what)
		}
	}
	closes, last := ids[:rebuildCloseLimit], ids[rebuildCloseLimit]
	answers := []<-chan roombus.Answer{ask(closes[0])}
	testwait.Receive(t, "the first document to start its close", closing)
	requireHeldAtOnce("a second question about a document that closes", closes[0])

	for _, id := range closes[1:] {
		answers = append(answers, ask(id))
		testwait.Receive(t, "each document of the bound to start its close", closing)
	}
	requireHeldAtOnce("a question past the bound", last)

	letClose()
	for _, answered := range answers {
		if answer := testwait.Receive(t, "the answer after the close", answered); answer.Holds {
			t.Errorf("the answer after the close = %+v, want that the document is closed", answer)
		}
	}
	if answer := testwait.Receive(t, "the answer once the other closes have ended", ask(last)); answer.Holds {
		t.Errorf("the answer once the other closes have ended = %+v, want that the document is closed", answer)
	}
}

func TestARefusedQuestionClosesNothingWhenItComesAgain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, _ := newIdleClockService(t, database)
	openByRead(t, service, id)
	editWithVersion(t, service, id, "An edit.")
	query := roombus.Query{ID: uuid.NewString(), Sender: "asker", Room: id, Kind: roombus.QueryHolds, Owner: service.processID, Fence: 1}
	service.QueryRefused(query)
	answered := make(chan roombus.Answer, 1)
	service.Queried(context.Background(), query, func(answer roombus.Answer) { answered <- answer })
	if answer := testwait.Receive(t, "the answer to the question that came again", answered); !answer.Holds {
		t.Errorf("the answer = %+v, want that the document is open", answer)
	}
	requireOpen(t, service, id, "after a question that was refused before")
}

func TestAQuestionHoldsUpNoOtherWhileItsDocumentsRecordIsTaken(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, _ := newIdleClockService(t, database)
	openByRead(t, service, id)
	editWithVersion(t, service, id, "An edit.")
	state := service.lockState(id)
	unlock := sync.OnceFunc(func() { service.unlockState(id, state) })
	testcleanup.Add(t, unlock)
	returned, answered := make(chan struct{}), make(chan roombus.Answer, 1)
	go func() {
		defer close(returned)
		service.Queried(context.Background(), roombus.Query{ID: uuid.NewString(), Sender: "asker", Room: id, Kind: roombus.QueryHolds, Owner: service.processID},
			func(answer roombus.Answer) { answered <- answer })
	}()
	testwait.Receive(t, "the bus to be free for the next question while the document's record is taken", returned)
	unlock()
	testwait.Receive(t, "the answer once the record is free", answered)
}

func TestAServerNeverShowsTheTextBeforeARebuildThatItWasNotToldOf(t *testing.T) {
	t.Parallel()
	const rebuilt = "Rebuilt.\n"
	for name, first := range map[string]func(t *testing.T, service *Service, artifactID string) (want string){
		"a read": func(*testing.T, *Service, string) string { return rebuilt },
		"a page": func(t *testing.T, service *Service, artifactID string) string {
			t.Helper()
			admitSocket(t, newTestServer(t, service).URL, artifactID, "a page of the document that another server rebuilt")
			if text := liveMarkdownOf(t, service, artifactID); text != rebuilt {
				t.Errorf("the page starts with %q, want %q", text, rebuilt)
			}
			return rebuilt
		},
		"an edit": func(t *testing.T, service *Service, artifactID string) string {
			t.Helper()
			loaded := loadBeforeLock(context.Background(), t, service, artifactID)
			if err := applyAfterLoad(loaded, service, artifactID, replaceOp("Rebuilt.", "This edit."), nil); err != nil {
				t.Fatalf("edit the document that another server rebuilt: %v", err)
			}
			return "This edit.\n"
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			here, there, id := onTwoServers(t, "First.\n")
			openByRead(t, there, id)
			editWithVersion(t, there, id, "An edit.")
			corruptStoredHistory(t, here.store, id)
			if _, _, err := rebuildDocument(t, here, id, new(rebuilt)); err != nil {
				t.Fatalf("rebuild the document that the other server keeps open: %v", err)
			}
			requireOpen(t, there, id, "on the server that nobody told of the rebuild")
			requireStoredAndRead(t, there, id, first(t, there, id))
		})
	}
}
