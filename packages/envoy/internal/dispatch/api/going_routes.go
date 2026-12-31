package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/poolguard"
)

const goingStreamPoll = 200 * time.Millisecond

const goingStreamGrace = 5 * time.Second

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
}

type goingAnswerCapability struct {
	Configured bool   `json:"configured"`
	Model      string `json:"model"`
}

type textModelSetting struct {
	ModelConfigured bool `json:"model_configured"`
}

func (s *server) createGoingRequestFrom(w http.ResponseWriter, r *http.Request, caller model.Actor, input createGoingRequestInput) {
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
	// scopeProjectInBody and withinProjectScope leaves the check here, as it leaves createIssueFrom's
	covers, scoped, err := s.CallerProject(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if scoped && project != "" {
		private, found, err := core.ProjectVisibility(r.Context(), s.Deps.Store.Pool, project)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		viewer, err := s.ViewerAt(r.Context(), caller)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if !found || !access.CredentialCovers(access.Credential{Listed: []string{covers}, Restricted: viewer.Restricted}, project, private) {
			s.WriteHandlerError(w, r, core.ErrProjectNotFound())
			return
		}
	}
	var page string
	if input.Context != nil {
		page = strings.TrimSpace(input.Context.Issue)
	}
	answering, err := poolguard.ForConcurrentRead(core.DetachedFrom(r.Context()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	origin := searchorigin.ForAnswerRun(r)
	request, err := s.recordGoingRequest(r.Context(), caller.Recorded(), project, words)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	windowed, endWindow := s.Clock().WithDeadline(answering, request.EndsAt)
	card, cancel := context.WithCancelCause(windowed)
	s.ShortCardSlotsOnce.Do(func() { s.ShortCardSlots = make(chan struct{}, shortCardSlots) })
	stopShutdown := context.AfterFunc(s.Lifetime, func() {
		cancel(going.Stop{Code: contracts.GoingErrorServerRestarted})
	})
	s.Detached.Go(func() {
		defer endWindow()
		defer stopShutdown()
		defer cancel(nil)
		s.startGoingRun(answering, card, cancel, origin, request, caller, page)
	})
	answer := request
	texttrees.ShapeBuilt(texttrees.Wanted(r), answer.shape)
	s.StoreDisplayTrees(r.Context(), request.ID, core.WalkedTexts(answer.texts)...)
	core.WriteJSON(w, http.StatusCreated, answer)
}

func (s *server) startGoingRun(ctx, answering context.Context, cancel context.CancelCauseFunc, origin searchorigin.Origin, request goingRequest, caller model.Actor, page string) {
	storing, endStoring := s.Clock().WithDeadline(ctx, request.EndsAt.Add(goingStreamGrace))
	defer endStoring()
	if s.Deps.Answerer == nil {
		if _, err := endGoingRun(storing, s.Deps.Store.Pool, request.ID, going.Fault(contracts.GoingErrorNoModelConfigured)); err != nil {
			slog.Warn("dispatch going: store the no-model-configured frame", "request", request.ID, "error", err)
		}
		return
	}
	finish := func(otherwise string) {
		code := shortCardEnding(answering, otherwise)
		if _, err := endGoingRun(storing, s.Deps.Store.Pool, request.ID, going.Fault(code)); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("dispatch going: store the card's ending", "request", request.ID, "error", err)
		}
	}
	hold := s.holdShortCard(answering, cancel, request)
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
			_, err := endGoingRun(storing, s.Deps.Store.Pool, request.ID, event)
			terminal = err == nil
			if err == nil && event.Name == contracts.GoingEventEnd {
				record.Outcome, record.Whole = "answered", s.Clock().Now().Sub(record.Started)
			}
			return err
		}
		if err := answering.Err(); err != nil {
			return err
		}
		_, err := appendGoingEvent(storing, s.Deps.Store.Pool, request.ID, event)
		if err == nil && event.Name == contracts.GoingEventText && record.FirstText == 0 {
			record.FirstText = s.Clock().Now().Sub(record.Started)
		}
		return err
	}
	search := s.goingSeed(request.ID, request.Project, request.Words, s.goingSearchForRequest(origin, request.Project, request.Author, caller, request.ID))
	err := s.Deps.Answerer.Run(answering, going.Request{
		Words:  request.Words,
		Page:   page,
		Search: search,
		Bodies: s.goingBodies(request.ID, caller),
		Named:  s.goingNamed(request.ID, request.Project, caller),
		OnOutcome: func(outcome going.Outcome) error {
			record.Card = &modelrun.CardRun{ModelCalls: outcome.ModelCalls, Searches: outcome.Searches, SeedBodyChars: outcome.SeedBodyChars}
			if first := outcome.FirstCall; first.Metered {
				record.Card.FirstCall = &modelrun.CallTokens{Input: first.Input, CacheRead: first.CacheRead, CacheWrite: first.CacheWrite}
			}
			return nil
		},
		OnUsage: func(used agentloop.Usage) {
			record = core.WithUsage(record, used)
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

var goingSourceTables = map[string]string{
	"document": "artifacts", "comment": "comments", "ask": "asks", "message": "messages",
}

func (s *server) goingSearch(origin searchorigin.Origin, project string, author, caller model.Actor) func(context.Context, string) (going.Found, error) {
	return func(ctx context.Context, q string) (going.Found, error) {
		ctx = core.WithRequestViewer(ctx, caller)
		viewer, err := s.RequestViewer(ctx)
		if err != nil {
			return going.Found{}, err
		}
		parameters := core.SearchParameters{Text: q, Project: project, Limit: core.SearchDefaultLimit, Who: author, Viewer: viewer, WaitForMeaning: true}
		found, err := s.RunSearch(ctx, origin, parameters)
		if err != nil {
			return going.Found{}, err
		}
		return going.Found{Hits: goingHits(found), Incomplete: found.Degraded != ""}, nil
	}
}

func (s *server) goingSearchForRequest(origin searchorigin.Origin, project string, author, caller model.Actor, requestID string) func(context.Context, string) (going.Found, error) {
	search := s.goingSearch(origin, project, author, caller)
	return func(ctx context.Context, q string) (going.Found, error) {
		found, err := search(ctx, q)
		if err != nil {
			return going.Found{}, err
		}
		var protection core.GoingCopyProtection
		for _, hit := range found.Hits {
			if hit.Kind == "issue" {
				protection.Projects = append(protection.Projects, core.LegionProjectOf(hit.ID))
				continue
			}
			protection.Add(store.SourceOf(goingSourceTables[hit.Kind], hit.ID, displaymodel.SearchProtection{}))
		}
		if err := s.keepGoingRequestSources(core.WithRequestViewer(ctx, caller), requestID, protection); err != nil {
			return going.Found{}, err
		}
		return found, nil
	}
}

func (s *server) goingNamed(requestID, project string, caller model.Actor) func(context.Context, []string) ([]going.Hit, error) {
	return func(ctx context.Context, keys []string) ([]going.Hit, error) {
		ctx = core.WithRequestViewer(ctx, caller)
		viewer, err := s.RequestViewer(ctx)
		if err != nil {
			return nil, err
		}
		hits, protection, err := goingNamedProtected(ctx, s.Deps.Store.Pool, keys, project, viewer)
		if err != nil {
			return nil, err
		}
		if err := s.keepGoingRequestSources(ctx, requestID, protection); err != nil {
			return nil, err
		}
		return hits, nil
	}
}

func (s *server) keepGoingRequestSources(ctx context.Context, requestID string, protection core.GoingCopyProtection) error {
	ctx, err := s.FillGoingSources(ctx, &protection)
	if err != nil {
		return err
	}
	return core.KeepGoingCopyProtection(ctx, s.Deps.Store.Pool, core.KeepGoingRequestProtection, requestID, protection)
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

func (s *server) goingBodies(requestID string, caller model.Actor) func(context.Context, []going.Hit) (map[string]going.Body, error) {
	return func(ctx context.Context, hits []going.Hit) (map[string]going.Body, error) {
		ctx = core.WithRequestViewer(ctx, caller)
		viewer, err := s.RequestViewer(ctx)
		if err != nil {
			return nil, err
		}
		texts, read, protection, err := goingItemTextProtected(ctx, s.Deps.Store.Pool, viewer, hits, contracts.GoingHitRuneMax)
		if err != nil {
			return nil, err
		}
		if err := s.keepGoingRequestSources(ctx, requestID, protection); err != nil {
			return nil, err
		}
		if err := s.recordGoingSources(ctx, requestID, hits, texts, read); err != nil {
			return nil, err
		}
		return texts, nil
	}
}

func (s *server) readCallersGoingRequest(w http.ResponseWriter, r *http.Request) (goingRequest, model.Actor, bool) {
	actor, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return goingRequest{}, model.Actor{}, false
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeGoingRequestNotFound(w, r)
		return goingRequest{}, model.Actor{}, false
	}
	request, err := s.readGoingRequest(r.Context(), id.String())
	if goingRowMissing(err) {
		writeGoingRequestNotFound(w, r)
		return goingRequest{}, model.Actor{}, false
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return goingRequest{}, model.Actor{}, false
	}
	if !goingRunIsTheCallers(request.Author, actor) {
		writeGoingRequestNotFound(w, r)
		return goingRequest{}, model.Actor{}, false
	}
	return request, actor, true
}

func (s *server) streamGoingAnswer(w http.ResponseWriter, r *http.Request) {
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
	var answer *core.GoingAnswerTree
	read := after
	if texttrees.Wanted(r) {
		answer, read = &core.GoingAnswerTree{}, 0
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	stream := http.NewResponseController(w)
	if err := stream.Flush(); err != nil {
		return
	}

	until := request.EndsAt.Add(goingStreamGrace)
	if soonest := s.Clock().Now().Add(goingStreamGrace); until.Before(soonest) {
		until = soonest
	}
	reading, cancel := context.WithCancel(core.WithoutReadAttempt(r.Context()))
	defer cancel()
	stopShutdown := context.AfterFunc(s.Lifetime, cancel)
	defer stopShutdown()
	ctx, done := s.Clock().WithDeadline(reading, until)
	defer done()
	polls := cmp.Or[clock.Clock](s.Deps.GoingStreamPollClock, clock.Real())
	for {
		frames, state, err := s.readAdmittedShortCardStream(ctx, request, read, actor)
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

func writeGoingFrame(w http.ResponseWriter, frame core.GoingEvent) error {
	data, err := json.Marshal(frame.Event.Data)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", frame.Sequence, frame.Event.Name, data)
	return err
}

func writeGoingRequestNotFound(w http.ResponseWriter, r *http.Request) {
	core.WriteError(w, r, apicode.GoingRequestNotFound, "no answer run of that id is yours to read")
}

// test of a run's owner the stream and a write made for a run (withinGoingRun) both apply. It is
func goingRunIsTheCallers(author, caller model.Actor) bool {
	return graphstore.NamesCredential(author) && author.SameCredential(caller)
}

func (s *server) getGoingCapability(w http.ResponseWriter, r *http.Request) {
	configured := s.Deps.Answerer != nil
	core.WriteJSON(w, http.StatusOK, goingCapability{
		ModelConfigured: configured,
		Answer:          goingAnswerCapability{Configured: configured, Model: s.Deps.AnswerModel},
	})
}

func (s *server) getTextModelSetting(w http.ResponseWriter, _ *http.Request) {
	core.WriteJSON(w, http.StatusOK, textModelSetting{ModelConfigured: s.Deps.Answerer != nil})
}
