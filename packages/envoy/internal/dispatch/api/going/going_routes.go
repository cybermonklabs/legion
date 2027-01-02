package going

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/poolguard"
)

const goingStreamPoll = 200 * time.Millisecond

const shortCardSlots = 32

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

type createGoingRequestInput struct {
	Words   string             `json:"words" required:"true"`
	Project string             `json:"project"`
	Context *goingContextInput `json:"context,omitempty"`
}

type goingCapability struct {
	ModelConfigured bool                  `json:"model_configured"`
	Answer          goingAnswerCapability `json:"answer"`
	CanChange       bool                  `json:"can_change"`
	CanAnswer       bool                  `json:"can_answer"`
}

type goingAnswerCapability struct {
	Configured bool   `json:"configured"`
	Model      string `json:"model"`
}

func (s *Server) createGoingRequestFrom(w http.ResponseWriter, r *http.Request, caller model.Actor, input createGoingRequestInput) {
	words := strings.TrimSpace(lineending.ToLF(input.Words))
	if words == "" {
		core.WriteError(w, r, apicode.GoingInput, "words is required: the question to answer")
		return
	}
	if length := text.Units16(words); length > contracts.GoingWordsMax {
		core.CapExceeded(w, r, "words", length, contracts.GoingWordsMax)
		return
	}
	project := strings.TrimSpace(input.Project)
	if project != "" && !core.ProjectKeyPattern.MatchString(project) {
		core.WriteError(w, r, apicode.InvalidProject, core.ProjectKeyProblem("project", project))
		return
	}
	// scopeProjectInBody and withinProjectScope leaves the check here, as it leaves issuekit.CreateIssue's
	covers, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if project != "" {
		// What is about a hidden project isn't there for its own asker, so a project that nobody made is refused too, or a
		// caller who asked about both could tell which of them exists. The list of a token limited to one project counts while
		// its reader sees that project, which a private project's own daemon always does.
		viewer, err := s.ViewerAt(r.Context(), caller)
		unseen := !access.SeesEveryRow(viewer) && !viewer.Reads(project)
		if err == nil && !unseen && covers.Tied() {
			var private, found bool
			private, found, err = core.ProjectVisibility(r.Context(), s.Deps.Store.Pool, project)
			unseen = !found || !access.CredentialCovers(covers.Credential(viewer, caller.Credential), project, private)
		}
		if err == nil && unseen {
			err = core.ErrProjectNotFound()
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	var page string
	if input.Context != nil {
		place := &goingrun.Context{Issue: strings.TrimSpace(input.Context.Issue)}
		viewer, err := s.ViewerAt(r.Context(), caller)
		if err == nil {
			err = s.HideLostPlacesSeenBy(r.Context(), caller, viewer, &place)
		}
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if place != nil {
			page = place.Issue
		}
	}
	answering, err := poolguard.ForConcurrentRead(core.DetachedFrom(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	origin := searchorigin.ForAnswerRun(r)
	worker, admitted := s.Detached.Reserve()
	if !admitted {
		s.WriteHandlerError(w, r, core.ErrShuttingDown)
		return
	}
	defer worker.Release()
	request, err := s.RecordGoingRequest(r.Context(), caller, project, words)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	card, cancel := context.WithCancelCause(answering)
	s.ShortCardSlotsOnce.Do(func() { s.ShortCardSlots = make(chan struct{}, shortCardSlots) })
	stopShutdown := core.OnContextEnd(s.Lifetime, func() {
		cancel(going.Stop{Code: contracts.GoingErrorServerRestarted})
	})
	core.GoReserved(r.Context(), worker, func() {
		defer stopShutdown()
		defer cancel(nil)
		s.startGoingRun(answering, card, cancel, origin, request, caller, page)
	})
	answer := request
	texttrees.ShapeBuilt(texttrees.Wanted(r), answer.shape)
	graphkit.Of(s.Server).StoreDisplayTrees(r.Context(), request.ID, graphkit.WalkedTexts(answer.texts)...)
	routing.WriteJSON(w, http.StatusCreated, answer)
}

func (s *Server) startGoingRun(ctx, answering context.Context, cancel context.CancelCauseFunc, origin searchorigin.Origin, request GoingRequest, caller model.Actor, page string) {
	if s.Deps.Answerer == nil || s.Deps.Decider == nil {
		if _, err := endGoingRun(ctx, s.Deps.Store.Pool, request.ID, going.Fault(contracts.GoingErrorNoModelConfigured)); err != nil {
			slog.Warn("dispatch going: store the no-model-configured frame", "request", request.ID, "error", err)
		}
		return
	}
	finish := func(otherwise string) {
		code := shortCardEnding(answering, otherwise)
		if _, err := endGoingRun(ctx, s.Deps.Store.Pool, request.ID, going.Fault(code)); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("dispatch going: store the card's ending", append([]any{"request", request.ID}, apirefusal.LogFields(err)...)...)
		}
	}
	stopLease := s.keepGoingRunLeased(answering, cancel, request.ID)
	defer stopLease()
	hold := s.HoldShortCard(answering, cancel, request)
	if hold == nil {
		finish(contracts.GoingErrorServerBusy)
		return
	}
	defer releaseShortCard(hold)
	stopWatching := s.watchShortCard(answering, cancel, hold, request.ID)
	defer stopWatching()
	if !takeShortCardSlot(answering, s.ShortCardSlots) {
		finish(contracts.GoingErrorServerBusy)
		return
	}
	defer func() { <-s.ShortCardSlots }()
	if reason, err := s.shortCardStop(answering, request.ID); err != nil || reason != "" {
		if reason != "" {
			cancel(going.Stop{Code: reason})
		}
		finish(contracts.GoingErrorServerBusy)
		return
	}
	record := modelrun.Record{Aid: "bar-card", Run: request.ID, Outcome: "failed", Build: s.Deps.BuildCommit, Started: s.Clock().Now()}
	terminal := false
	emit := func(event going.Event) error {
		if event.Terminal() {
			if code := shortCardEnding(answering, ""); code != "" {
				event = going.Fault(code)
			}
			_, err := endGoingRun(ctx, s.Deps.Store.Pool, request.ID, event)
			terminal = err == nil
			if err == nil && event.Name == contracts.GoingEventEnd {
				record.Outcome, record.Whole = "answered", s.Clock().Now().Sub(record.Started)
			}
			return err
		}
		if err := answering.Err(); err != nil {
			return err
		}
		_, err := appendGoingEvent(ctx, s.Deps.Store.Pool, request.ID, event)
		if err == nil && event.Name == contracts.GoingEventText && record.FirstText == 0 {
			record.FirstText = s.Clock().Now().Sub(record.Started)
		}
		return err
	}
	search := s.goingSeed(request.ID, request.Project, request.Words, s.GoingSearch(origin, request.Project, request.Author, caller))
	err := s.Deps.Answerer.Run(answering, going.Request{
		Words: request.Words,
		Page:  page,
		Look: func(ctx context.Context) (going.Look, error) {
			ctx, cancel := context.WithTimeout(ctx, goingLineTime)
			defer cancel()
			return question.LookAtWords(ctx, decideBy(s.Deps.Decider), request.Words, page, request.Project)
		},
		Held: func(ctx context.Context, hits []going.Hit) (bool, error) {
			ctx, cancel := context.WithTimeout(ctx, goingLineTime)
			defer cancel()
			return question.HitsHold(ctx, decideBy(s.Deps.Decider), request.Words, hits)
		},
		Search: search,
		Bodies: s.GoingBodies(request.ID, caller),
		Named:  s.goingNamed(request.Project, caller),
		OnOutcome: func(outcome going.Outcome) error {
			record.Card = &modelrun.CardRun{ModelCalls: outcome.ModelCalls, Searches: outcome.Searches, SeedBodyChars: outcome.SeedBodyChars}
			if first := outcome.FirstCall; first.Metered {
				record.Card.FirstCall = &modelrun.CallTokens{Input: first.Input, CacheRead: first.CacheRead, CacheWrite: first.CacheWrite}
			}
			return nil
		},
		OnUsage: func(used agentloop.Usage) {
			record = conversationkit.WithUsage(record, used)
		},
	}, emit)
	if !terminal && answering.Err() != nil {
		finish(contracts.GoingErrorAnswerDidNotArrive)
	}
	modelrun.Log(s.Log(), record)
	switch {
	case err == nil:
	case errors.Is(err, pgx.ErrNoRows):
	default:
		slog.Warn("dispatch going: the answer's frames could not be stored", "request", request.ID, "error", err)
	}
}

func (s *Server) GoingSearch(origin searchorigin.Origin, project string, author, caller model.Actor) func(context.Context, string) (going.Found, error) {
	return func(ctx context.Context, q string) (going.Found, error) {
		ctx, viewer, err := core.SnapshotViewerOf(core.WithRequestViewer(ctx, caller), s.Deps.Store.Pool)
		if err != nil {
			return going.Found{}, err
		}
		parameters := searchkit.SearchParameters{Text: q, Project: project, Limit: searchkit.SearchDefaultLimit, Who: author, Viewer: viewer, WaitForMeaning: true}
		found, err := searchkit.Of(s.Server).RunSearch(ctx, origin, parameters)
		if err != nil {
			return going.Found{}, err
		}
		return goingFound(found), nil
	}
}

func (s *Server) goingNamed(project string, caller model.Actor) func(context.Context, []string) ([]going.Hit, error) {
	return func(ctx context.Context, keys []string) ([]going.Hit, error) {
		viewer, err := access.Resolve(ctx, s.Deps.Store.Pool, caller)
		if err != nil {
			return nil, err
		}
		return goingNamedIssues(ctx, s.Deps.Store.Pool, keys, project, viewer)
	}
}

func goingFound(found displaymodel.SearchResponse) going.Found {
	return going.Found{Hits: goingHits(found), Incomplete: found.Degraded != "" || found.Query.WordsLeftOut > 0}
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

func (s *Server) GoingBodies(requestID string, caller model.Actor) func(context.Context, []going.Hit) (map[string]going.Body, error) {
	return func(ctx context.Context, hits []going.Hit) (map[string]going.Body, error) {
		viewer, err := access.Resolve(ctx, s.Deps.Store.Pool, caller)
		if err != nil {
			return nil, err
		}
		texts, counted, err := goingItemText(ctx, s.Deps.Store.Pool, viewer, hits, contracts.GoingHitRuneMax)
		if err != nil {
			return nil, err
		}
		if err := s.RecordGoingSources(ctx, requestID, hits, texts, counted); err != nil {
			return nil, err
		}
		return texts, nil
	}
}

func (s *Server) readCallersGoingRequest(w http.ResponseWriter, r *http.Request) (GoingRequest, model.Actor, bool) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return GoingRequest{}, model.Actor{}, false
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		WriteGoingRequestNotFound(w, r)
		return GoingRequest{}, model.Actor{}, false
	}
	request, err := s.ReadGoingRequest(r.Context(), id.String(), actor)
	if errors.Is(err, pgx.ErrNoRows) {
		WriteGoingRequestNotFound(w, r)
		return GoingRequest{}, model.Actor{}, false
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return GoingRequest{}, model.Actor{}, false
	}
	if !GoingRunIsTheCallers(request.Author, actor) {
		WriteGoingRequestNotFound(w, r)
		return GoingRequest{}, model.Actor{}, false
	}
	return request, actor, true
}

func (s *Server) streamGoingAnswer(w http.ResponseWriter, r *http.Request) {
	request, actor, ok := s.readCallersGoingRequest(w, r)
	if !ok {
		return
	}
	id := request.ID
	login := shortCardPerson(request.Author)
	release, refusal := s.GoingReaders.Admit(id, login)
	if refusal != "" {
		core.WriteError(w, r, apicode.GoingRunReadersFull, refusal)
		return
	}
	defer release()
	after := goingResumeFrom(r)
	r = core.ObserveAndClearAuthTime(r)
	var answer *core.GoingAnswerTree
	read := after
	if texttrees.Wanted(r) {
		answer, read = &core.GoingAnswerTree{}, 0
	}

	httpanswer.Declare(w, httpanswer.EventStream)
	httpanswer.BeginFrame(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if err := http.NewResponseController(w).Flush(); err != nil {
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stopShutdown := core.OnContextEnd(s.Lifetime, cancel)
	defer stopShutdown()
	endWithdrawn := func(state GoingRunState) {
		ending, err := s.goingWithdrawal(ctx, id, state)
		if err != nil {
			slog.Warn("dispatch going: end a withdrawn run", "request", id, "error", err)
			return
		}
		if after < ending.Sequence {
			s.sendGoingFrame(w, r, ending)
		}
	}
	polls := cmp.Or[clock.Clock](s.Deps.GoingStreamPollClock, clock.Real())
	for {
		frames, state, err := s.ReadGoingStream(ctx, id, read)
		if err != nil || ctx.Err() != nil {
			return
		}
		if len(frames) != 0 {
			read = frames[len(frames)-1].Sequence
		}
		if err := answer.Streamed(frames); err != nil {
			slog.Warn("dispatch going: read an answer for its tree", "request", id, "error", err)
			return
		}
		frames = slices.DeleteFunc(frames, func(frame core.GoingEvent) bool { return frame.Sequence <= after })
		if s.CallerStillResolves(r) != nil {
			return
		}
		if state.Withdrawn {
			endWithdrawn(state)
			return
		}
		for _, frame := range frames {
			visible, err := s.canReplayShortCard(ctx, id, actor)
			if err != nil {
				return
			}
			if !visible {
				endWithdrawn(state)
				return
			}
			if !s.sendGoingFrame(w, r, frame) || frame.Event.Terminal() {
				return
			}
			after = frame.Sequence
		}
		switch {
		case state.Terminal > 0:
			if after >= state.Terminal {
				return
			}
		case state.PastDeadline:
			if _, err := endGoingRun(ctx, s.Deps.Store.Pool, id, going.Fault(contracts.GoingErrorAnswerDidNotArrive)); err != nil {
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
	if err != nil || resume < 0 || !core.FitsIntegerColumn(resume) {
		return 0
	}
	return resume
}

const goingFrameLines = "id: %d\nevent: %s\ndata: %s\n\n"

func (s *Server) sendGoingFrame(w http.ResponseWriter, r *http.Request, frame core.GoingEvent) bool {
	data, err := json.Marshal(frame.Event.Data)
	return err == nil && s.sendFrame(w, r, goingFrameLines, frame.Sequence, frame.Event.Name, data)
}

func WriteGoingRequestNotFound(w http.ResponseWriter, r *http.Request) {
	core.WriteError(w, r, apicode.GoingRequestNotFound, "no answer run of that id is yours to read")
}

func GoingRunIsTheCallers(author, caller model.Actor) bool {
	return graphstore.NamesCredential(author) && author.SameCredential(caller)
}

func (s *Server) getGoingCapability(w http.ResponseWriter, r *http.Request) {
	if s.Deps.Decider != nil {
		s.Deps.Decider.Warm()
	}
	configured := s.Deps.Answerer != nil
	routing.WriteJSON(w, http.StatusOK, goingCapability{
		ModelConfigured: configured,
		Answer:          goingAnswerCapability{Configured: configured, Model: s.Deps.AnswerModel},
		CanChange:       s.PlansChanges(),
		CanAnswer:       s.answersQuestions(),
	})
}
