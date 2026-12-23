package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/poolguard"
)

const goingStreamPoll = 200 * time.Millisecond

const goingStreamGrace = 5 * time.Second

const shortCardSlots = 32

type shortCardOwner struct {
	kind, id, owner, service string
	hasOwner, hasService     bool
}

func shortCardOwnerOf(actor model.Actor) shortCardOwner {
	key := shortCardOwner{kind: actor.Kind, id: actor.ID}
	if actor.Kind == "user" {
		key.id = model.CanonicalLogin(actor.ID)
	}
	if actor.Owner != nil {
		key.owner, key.hasOwner = model.CanonicalLogin(*actor.Owner), true
	}
	if actor.Service != nil {
		key.service, key.hasService = *actor.Service, true
	}
	return key
}

type shortCardTurn struct {
	cancel context.CancelCauseFunc
	asked  time.Time
}

type shortCardOwnerQueue struct {
	slot   chan struct{}
	latest *shortCardTurn
	refs   int
}

type shortCardQueue struct {
	mu     sync.Mutex
	owners map[shortCardOwner]*shortCardOwnerQueue
	slots  chan struct{}
}

// Register before starting the detached worker. A later question may immediately cancel a turn
// not yet in the model. A per-owner slot stays held until the old provider call actually returns.
func (q *shortCardQueue) register(owner shortCardOwner, turn *shortCardTurn) (chan struct{}, chan struct{}, func()) {
	q.mu.Lock()
	if q.owners == nil {
		q.owners = make(map[shortCardOwner]*shortCardOwnerQueue)
		q.slots = make(chan struct{}, shortCardSlots)
	}
	person := q.owners[owner]
	if person == nil {
		person = &shortCardOwnerQueue{slot: make(chan struct{}, 1)}
		q.owners[owner] = person
	}
	person.refs++
	if previous := person.latest; previous != nil {
		superseded := going.Stop{Code: going.AnswerSuperseded}
		if turn.asked.Before(previous.asked) {
			turn.cancel(superseded)
		} else {
			previous.cancel(superseded)
			person.latest = turn
		}
	} else {
		person.latest = turn
	}
	q.mu.Unlock()
	return person.slot, q.slots, func() {
		q.mu.Lock()
		defer q.mu.Unlock()
		if person.latest == turn {
			person.latest = nil
		}
		person.refs--
		if person.refs == 0 {
			delete(q.owners, owner)
		}
	}
}

func takeShortCardSlot(ctx context.Context, slot chan struct{}) bool {
	select {
	case slot <- struct{}{}:
		if ctx.Err() == nil {
			return true
		}
		<-slot
	case <-ctx.Done():
	}
	return false
}

func shortCardEnding(ctx context.Context, otherwise string) string {
	var stopped going.Stop
	if errors.As(context.Cause(ctx), &stopped) {
		return stopped.Code
	}
	return otherwise
}

// Answerer generates one answer from what Dispatch holds. It is declared here, with the one
// method the server calls, rather than taken as *going.Answerer, so a test injects a fake
// through Deps without an HTTP service behind it; nil is a deployment with no model configured
// (cmd/dispatch: DISPATCH_COMMAND_BAR_MODEL_* unset), where a run is still recorded and its stream
// carries the error frame contracts.GoingErrorNoModelConfigured.
type Answerer interface {
	Run(ctx context.Context, request going.Request, emit func(going.Event) error) error
}

type createGoingRequestInput struct {
	Words   string             `json:"words" required:"true"`
	Project string             `json:"project"`
	Context *goingContextInput `json:"context,omitempty"`
}

type goingCapability struct {
	ModelConfigured bool                  `json:"model_configured"`
	Answer          goingAnswerCapability `json:"answer"`
}

type goingAnswerCapability struct {
	Configured bool   `json:"configured"`
	Model      string `json:"model"`
}

type textModelSetting struct {
	ModelConfigured bool `json:"model_configured"`
}

func (s *server) goingAsker(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, false
	}
	if !graphstore.ProvesAuthor(caller.Recorded()) {
		writeError(w, r, apicode.GoingAskerNamesNobody,
			"this credential names nobody, so the run it asked for would be nobody's to read: ask under a credential that names a session, a person or a workload")
		return model.Actor{}, false
	}
	return caller, true
}

func (s *server) createGoingRequestFrom(w http.ResponseWriter, r *http.Request, caller model.Actor, input createGoingRequestInput) {
	words := strings.TrimSpace(pmdoc.LineFeeds(input.Words))
	if words == "" {
		writeError(w, r, apicode.GoingInput, "words is required: the question to answer")
		return
	}
	if length := text.Units16(words); length > contracts.GoingWordsMax {
		capExceeded(w, r, "words", length, contracts.GoingWordsMax)
		return
	}
	project := strings.TrimSpace(input.Project)
	if project != "" && !projectKeyPattern.MatchString(project) {
		writeError(w, r, apicode.InvalidProject, projectKeyProblem("project", project))
		return
	}
	// scopeProjectInBody and withinProjectScope leaves the check here, as it leaves createIssueFrom's
	if covers, scoped := s.callerProject(r); scoped && project != "" {
		private, found, err := projectVisibility(r.Context(), s.deps.Store.Pool, project)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		viewer, err := s.viewerAt(r.Context(), caller)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !found || !access.CredentialCovers(access.Credential{Listed: []string{covers}, Restricted: viewer.Restricted}, project, private) {
			s.writeHandlerError(w, r, errProjectNotFound())
			return
		}
	}
	var page string
	if input.Context != nil {
		page = strings.TrimSpace(input.Context.Issue)
	}
	answering, err := poolguard.ForConcurrentRead(detachedFrom(r.Context()))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	origin := searchorigin.ForAnswerRun(r)
	request, err := s.recordGoingRequest(r.Context(), caller.Recorded(), project, words)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	card, cancel := context.WithCancelCause(answering)
	ownerSlot, serverSlot, leave := s.shortCards.register(shortCardOwnerOf(caller), &shortCardTurn{cancel: cancel, asked: request.CreatedAt})
	stopShutdown := context.AfterFunc(s.lifetime, func() {
		cancel(going.Stop{Code: contracts.GoingErrorServerRestarted})
	})
	s.goingCancels.Store(request.ID, cancel)
	s.detached.Go(func() {
		defer leave()
		defer stopShutdown()
		defer s.goingCancels.Delete(request.ID)
		defer cancel(nil)
		s.startGoingRun(answering, card, ownerSlot, serverSlot, origin, request, caller, page)
	})
	answer := request
	shapeBuilt(wantsDisplayTrees(r), answer.shape)
	s.storeDisplayTrees(r.Context(), request.ID, walkedTexts(answer.texts)...)
	WriteJSON(w, http.StatusCreated, answer)
}

func (s *server) startGoingRun(ctx, card context.Context, ownerSlot, serverSlot chan struct{}, origin searchorigin.Origin, request goingRequest, caller model.Actor, page string) {
	storing, endStoring := s.clock().WithDeadline(ctx, request.EndsAt.Add(goingStreamGrace))
	defer endStoring()
	if s.deps.Answerer == nil {
		if _, err := endGoingRun(storing, s.deps.Store.Pool, request.ID, going.Fault(contracts.GoingErrorNoModelConfigured)); err != nil {
			slog.Warn("dispatch going: store the no-model-configured frame", "request", request.ID, "error", err)
		}
		return
	}
	answering, endAnswering := s.clock().WithDeadline(card, request.EndsAt)
	defer endAnswering()
	finish := func(otherwise string) {
		code := shortCardEnding(answering, otherwise)
		if _, err := endGoingRun(storing, s.deps.Store.Pool, request.ID, going.Fault(code)); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("dispatch going: store the card's ending", "request", request.ID, "error", err)
		}
	}
	if !takeShortCardSlot(answering, ownerSlot) {
		finish(contracts.GoingErrorServerBusy)
		return
	}
	defer func() { <-ownerSlot }()
	if !takeShortCardSlot(answering, serverSlot) {
		finish(contracts.GoingErrorServerBusy)
		return
	}
	defer func() { <-serverSlot }()
	if _, err := readGoingTerminalEvent(storing, s.deps.Store.Pool, request.ID); err == nil {
		return
	}
	record := modelrun.Record{Aid: "bar-card", Run: request.ID, Outcome: "failed", Build: s.deps.BuildCommit, Started: s.clock().Now()}
	terminal := false
	emit := func(event going.Event) error {
		if event.Terminal() {
			if code := shortCardEnding(answering, ""); code != "" {
				event = going.Fault(code)
			}
			_, err := endGoingRun(storing, s.deps.Store.Pool, request.ID, event)
			terminal = err == nil
			if err == nil && event.Name == contracts.GoingEventEnd {
				record.Outcome, record.Whole = "answered", s.clock().Now().Sub(record.Started)
			}
			return err
		}
		if err := answering.Err(); err != nil {
			return err
		}
		_, err := appendGoingEvent(storing, s.deps.Store.Pool, request.ID, event)
		if err == nil && event.Name == contracts.GoingEventText && record.FirstText == 0 {
			record.FirstText = s.clock().Now().Sub(record.Started)
		}
		return err
	}
	search := s.goingSearch(origin, request.Project, request.Author, caller)
	if s.deps.GoingFrozenSearch != nil {
		search = s.goingFrozenSeed(request.ID, request.Project, request.Words, search)
	}
	err := s.deps.Answerer.Run(answering, going.Request{
		Words:  request.Words,
		Page:   page,
		Search: search,
		Bodies: s.goingBodies(request.ID),
		Named:  s.goingNamed(request.Project, caller),
		OnOutcome: func(outcome going.Outcome) error {
			record.Card = &modelrun.CardRun{ModelCalls: outcome.ModelCalls, Searches: outcome.Searches, SeedBodyChars: outcome.SeedBodyChars}
			if first := outcome.FirstCall; first.Metered {
				record.Card.FirstCall = &modelrun.CallTokens{Input: first.Input, CacheRead: first.CacheRead, CacheWrite: first.CacheWrite}
			}
			return nil
		},
		OnUsage: func(used agentloop.Usage) {
			record = withUsage(record, used)
		},
	}, emit)
	if !terminal && answering.Err() != nil {
		finish(contracts.GoingErrorAnswerDidNotArrive)
	}
	modelrun.Log(s.log(), record)
	switch {
	case err == nil:
	case errors.Is(err, pgx.ErrNoRows):
	default:
		slog.Warn("dispatch going: the answer's frames could not be stored", "request", request.ID, "error", err)
	}
}

func (s *server) goingSearch(origin searchorigin.Origin, project string, author, caller model.Actor) func(context.Context, string) ([]going.Hit, error) {
	return func(ctx context.Context, q string) ([]going.Hit, error) {
		ctx = withRequestViewer(ctx, caller)
		viewer, err := s.requestViewer(ctx)
		if err != nil {
			return nil, err
		}
		parameters := searchParameters{text: q, project: project, limit: searchDefaultLimit, who: author, viewer: viewer, waitForMeaning: true}
		found, err := s.runSearch(ctx, origin, parameters)
		if err != nil {
			return nil, err
		}
		return goingHits(found), nil
	}
}

func (s *server) goingNamed(project string, caller model.Actor) func(context.Context, []string) ([]going.Hit, error) {
	return func(ctx context.Context, keys []string) ([]going.Hit, error) {
		viewer, err := access.Resolve(ctx, s.deps.Store.Pool, caller)
		if err != nil {
			return nil, err
		}
		return goingNamedIssues(ctx, s.deps.Store.Pool, keys, project, viewer)
	}
}

func goingHits(found displaymodel.SearchResponse) []going.Hit {
	hits := make([]going.Hit, 0, len(found.Results))
	for _, result := range found.Results {
		hits = append(hits, goingHitOf(result))
	}
	return hits
}

func goingHitTitle(result displaymodel.SearchResult) string {
	if result.Owner.Kind == "issue" {
		return result.Owner.Title
	}
	return result.Owner.Name
}

func (s *server) goingBodies(requestID string) func(context.Context, []going.Hit) (map[string]going.Body, error) {
	return func(ctx context.Context, hits []going.Hit) (map[string]going.Body, error) {
		texts, err := goingItemText(ctx, s.deps.Store.Pool, hits, contracts.GoingHitRuneMax)
		if err != nil {
			return nil, err
		}
		if err := s.recordGoingPosts(ctx, requestID, hits, texts); err != nil {
			return nil, err
		}
		return texts, nil
	}
}

func (s *server) readCallersGoingRequest(w http.ResponseWriter, r *http.Request) (goingRequest, bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return goingRequest{}, false
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeGoingRequestNotFound(w, r)
		return goingRequest{}, false
	}
	request, err := s.readGoingRequest(r.Context(), id.String())
	if errors.Is(err, pgx.ErrNoRows) {
		writeGoingRequestNotFound(w, r)
		return goingRequest{}, false
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return goingRequest{}, false
	}
	if !goingRunIsTheCallers(request.Author, actor) {
		writeGoingRequestNotFound(w, r)
		return goingRequest{}, false
	}
	return request, true
}

func (s *server) streamGoingAnswer(w http.ResponseWriter, r *http.Request) {
	request, ok := s.readCallersGoingRequest(w, r)
	if !ok {
		return
	}
	id := request.ID
	author := request.Author
	login := author.Kind + ":" + author.ID
	switch {
	case author.Kind == "user":
		login = model.CanonicalLogin(author.ID)
	case author.Owner != nil:
		login = model.CanonicalLogin(*author.Owner)
	}
	release, refusal := s.goingReaders.admit(id, login)
	if refusal != "" {
		writeError(w, r, apicode.GoingRunReadersFull, refusal)
		return
	}
	defer release()
	after := goingResumeFrom(r)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	stream := http.NewResponseController(w)
	if err := stream.Flush(); err != nil {
		return
	}

	until := request.EndsAt.Add(goingStreamGrace)
	if soonest := s.clock().Now().Add(goingStreamGrace); until.Before(soonest) {
		until = soonest
	}
	reading, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopShutdown := context.AfterFunc(s.lifetime, cancel)
	defer stopShutdown()
	ctx, done := s.clock().WithDeadline(reading, until)
	defer done()
	polls := cmp.Or[clock.Clock](s.deps.GoingStreamPollClock, clock.Real())
	for {
		frames, state, err := s.readGoingStream(ctx, id, after)
		if err != nil || ctx.Err() != nil {
			return
		}
		if state.Withdrawn {
			ending, err := s.goingWithdrawal(ctx, id, state)
			if err != nil {
				slog.Warn("dispatch going: end a withdrawn run", "request", id, "error", err)
				return
			}
			if after < ending.Sequence && writeGoingFrame(w, ending) == nil {
				_ = stream.Flush()
			}
			return
		}
		for _, frame := range frames {
			if err := writeGoingFrame(w, frame); err != nil {
				return
			}
			after = frame.Sequence
			if err := stream.Flush(); err != nil {
				return
			}
			if frame.Event.Terminal() {
				return
			}
		}
		switch {
		case state.Terminal > 0:
			if after >= state.Terminal {
				return
			}
		case state.PastDeadline:
			if _, err := endGoingRun(ctx, s.deps.Store.Pool, id, going.Fault(contracts.GoingErrorAnswerDidNotArrive)); err != nil {
				slog.Warn("dispatch going: end the run at its deadline", "request", id, "error", err)
				return
			}
		default:
			if polls.Sleep(ctx, goingStreamPoll) != nil {
				return
			}
		}
	}
}

func goingResumeFrom(r *http.Request) int {
	resume, err := strconv.Atoi(strings.TrimSpace(r.Header.Get("Last-Event-ID")))
	if err != nil || resume < 0 || !fitsIntegerColumn(resume) {
		return 0
	}
	return resume
}

func writeGoingFrame(w http.ResponseWriter, frame goingEvent) error {
	data, err := json.Marshal(frame.Event.Data)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", frame.Sequence, frame.Event.Name, data)
	return err
}

func writeGoingRequestNotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.GoingRequestNotFound, "no answer run of that id is yours to read")
}

// test of a run's owner the stream and a write made for a run (withinGoingRun) both apply. It is
func goingRunIsTheCallers(author, caller model.Actor) bool {
	return graphstore.NamesCredential(author) && author.SameCredential(caller)
}

func (s *server) getGoingCapability(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	configured := s.deps.Answerer != nil
	WriteJSON(w, http.StatusOK, goingCapability{
		ModelConfigured: configured,
		Answer:          goingAnswerCapability{Configured: configured, Model: s.deps.AnswerModel},
	})
}

func (s *server) getTextModelSetting(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, textModelSetting{ModelConfigured: s.deps.Answerer != nil})
}
