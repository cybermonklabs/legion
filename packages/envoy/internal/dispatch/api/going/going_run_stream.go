package going

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"

	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const (
	goingRunStreamIdle   = 5 * time.Minute
	goingRunStreamCheck  = 15 * time.Second
	goingRunCallerCheck  = 200 * time.Millisecond
	goingStoppedByPerson = "STOPPED: its person stopped it"
)

func NewGoingRunEventSignal() *core.GoingRunEventSignal {
	return &core.GoingRunEventSignal{Runs: map[string]*core.GoingRunWaiters{}}
}

type goingContextInput struct {
	Path    string `json:"path"`
	Project string `json:"project"`
	Issue   string `json:"issue"`
	Block   string `json:"block"`
}

type goingRunInput struct {
	Words     string             `json:"words" required:"true"`
	Context   *goingContextInput `json:"context"`
	Kind      string             `json:"kind"`
	Level     string             `json:"level"`
	Mode      string             `json:"mode"`
	Continues string             `json:"continues"`
	Line      string             `json:"line"`
}

func goingContextFrom(input *goingContextInput) (*goingrun.Context, error) {
	if input == nil {
		return nil, nil
	}
	chip := goingrun.Context{Path: strings.TrimSpace(input.Path), Project: strings.TrimSpace(input.Project),
		Issue: strings.TrimSpace(input.Issue), Block: strings.TrimSpace(input.Block)}
	switch {
	case chip == (goingrun.Context{}):
		return nil, nil
	case chip.Project != "" && !core.ProjectKeyPattern.MatchString(chip.Project):
		return nil, core.Errorf(apicode.InvalidProject, "%s", core.ProjectKeyProblem("context.project", chip.Project))
	case chip.Issue != "" && !text.IsIssueKey(chip.Issue):
		return nil, core.Errorf(apicode.GoingInput, "context.issue must be an issue key or empty")
	case text.Units16(chip.Path) > 2000:
		return nil, core.Errorf(apicode.GoingInput, "context.path is longer than 2000 characters")
	case text.Units16(chip.Block) > 200:
		return nil, core.Errorf(apicode.GoingInput, "context.block is longer than 200 characters")
	}
	return &chip, nil
}

func (s *Server) createGoingRun(w http.ResponseWriter, r *http.Request) {
	grant, err := grantedRun(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	asker, ok := s.ActingPersonWithCredential(w, r)
	if !ok {
		return
	}
	var input goingRunInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	words := strings.TrimSpace(input.Words)
	if words == "" {
		core.WriteError(w, r, apicode.GoingInput, "words is required: what the run is to do")
		return
	}
	if length := text.Units16(words); length > contracts.GoingWordsMax {
		core.CapExceeded(w, r, "words", length, contracts.GoingWordsMax)
		return
	}
	chip, err := goingContextFrom(input.Context)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	level := input.Level
	switch {
	case input.Kind != "" && input.Kind != "new_issue":
		core.WriteError(w, r, apicode.GoingInput, "kind must be new_issue or empty")
		return
	case input.Kind == "new_issue" && level != "" && level != "fast":
		core.WriteError(w, r, apicode.GoingInput, "a new-issue run uses the fast level")
		return
	case input.Kind == "new_issue":
		level = "fast"
	case level == "":
		level = "standard"
	}
	switch level {
	case "fast", "standard", "deep":
	default:
		core.WriteError(w, r, apicode.GoingInput, "level must be fast, standard or deep")
		return
	}
	mode := input.Mode
	switch mode {
	case "":
		mode = "ask"
	case "ask", "auto_review":
	default:
		core.WriteError(w, r, apicode.RunModeUnknown, "mode must be ask or auto_review")
		return
	}
	switch input.Line {
	case "", "ask", "do", "file":
	default:
		core.WriteError(w, r, apicode.GoingInput, "line must be ask, do, file or empty")
		return
	}
	run := goingrun.NewRun{ID: uuid.NewString(), Asker: asker, Words: words, Context: chip,
		Kind: input.Kind, Level: level, Mode: mode, Line: input.Line, Origin: searchorigin.ForAnswerRun(r)}
	if continues := strings.TrimSpace(input.Continues); continues != "" {
		id, err := uuid.Parse(continues)
		if err != nil {
			writeGoingRunNotFound(w, r)
			return
		}
		follow := id.String()
		run.Continues = &follow
	}
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	started, err := goingrun.Create(ctx, tx, run, goingrun.Grant{Kind: grant.Kind, Login: grant.Login,
		Generation: grant.Generation, Expires: grant.Expires, Token: grant.Token})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
	case errors.Is(err, goingrun.ErrProjectUnseen):
		s.WriteHandlerError(w, r, core.ErrProjectNotFound())
	case errors.Is(err, goingrun.ErrIssueUnseen):
		s.WriteHandlerError(w, r, core.IssueNotFoundV2(chip.Issue))
	case errors.Is(err, goingrun.ErrQueueFull):
		core.WriteError(w, r, apicode.GoingRunQueueFull, "too many runs are queued; wait for one to start or stop one")
	case errors.Is(err, goingrun.ErrNotLatest):
		core.WriteError(w, r, apicode.GoingRunNotLatest, "continue the conversation from its newest run")
	case errors.Is(err, goingrun.ErrNotEnded):
		core.WriteError(w, r, apicode.GoingRunNotEnded, "wait for the run to end or stop it before following up")
	case err != nil:
		s.WriteHandlerError(w, r, err)
	default:
		if s.CommitAnswer(w, r, tx, http.StatusCreated, started) {
			s.GoingRunEvents.NotifyRunChanged(started.ID)
		}
	}
}

const goingRunMissingWords = "run not found"

func goingRunNotFound() *apicode.Refused {
	return core.Errorf(apicode.GoingRunNotFound, "%s", goingRunMissingWords)
}

func writeGoingRunNotFound(w http.ResponseWriter, r *http.Request) {
	refused := goingRunNotFound()
	core.WriteError(w, r, refused.Code, refused.Message)
}

func (s *Server) callGoingRun(w http.ResponseWriter, r *http.Request) (string, model.Actor, bool) {
	caller, ok := s.ActingPersonWithCredential(w, r)
	if !ok {
		return "", model.Actor{}, false
	}
	id, ok := parseGoingRunID(w, r)
	if !ok {
		return "", model.Actor{}, false
	}
	return id, caller, true
}

func parseGoingRunID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id, err := pathRunID(r)
	if err != nil {
		writeGoingRunNotFound(w, r)
	}
	return id, err == nil
}

func pathRunID(r *http.Request) (string, error) {
	parsed, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return "", goingRunNotFound()
	}
	return parsed.String(), nil
}

func (s *Server) getGoingRun(w http.ResponseWriter, r *http.Request) {
	id, caller, ok := s.callGoingRun(w, r)
	if ok {
		s.writeGoingRun(w, r, id, caller)
	}
}

func (s *Server) writeGoingRun(w http.ResponseWriter, r *http.Request, id string, caller model.Actor) {
	answer, err := s.readGoingRunWithPlan(r.Context(), s.Deps.Store.Pool, id, caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	answer.shape(reader)
	reader.Resolve()
	routing.WriteJSON(w, http.StatusOK, answer)
}

type stopGoingRunStateInput struct {
	State string `json:"state"`
}

func (s *Server) stopMyGoingRun(w http.ResponseWriter, r *http.Request) {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return
	}
	ctx := goingrun.WithRecordLogger(r.Context(), nil, s.Deps.BuildCommit)
	var stopped *goingRunWithPlan
	if err := goingrun.Stop(ctx, s.Deps.Store.Pool, id, caller, goingStoppedByPerson, func(tx pgx.Tx) error {
		answer, err := s.readGoingRunWithPlan(r.Context(), tx, id, caller)
		if err != nil {
			return err
		}
		texttrees.ShapeBuilt(texttrees.Wanted(r), answer.shape)
		stopped = &answer
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: answer})
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeGoingRunNotFound(w, r)
		} else {
			s.WriteHandlerError(w, r, err)
		}
		return
	}
	s.GoingRunEvents.NotifyRunChanged(id)
	if stopped == nil {
		s.writeGoingRun(w, r, id, caller)
		return
	}
	routing.WriteJSON(w, http.StatusOK, *stopped)
}

// The kept answer of a stop holds the run's plan, with the titles of the items that it changes. A stopped run doesn't
// change any more, so a repeat reads it anew once a row can be hidden, and the read leaves out a plan that its owner no
// longer sees.
func (s *Server) rereadStoppedGoingRun(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return nil, false
	}
	_, hides, err := s.ViewerHidingRows(r, s.RequestReader(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	if !hides {
		return stored, true
	}
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	s.writeGoingRun(w, r, id, caller)
	return nil, false
}

func (s *Server) ownGoingRun(ctx context.Context, id string, caller model.Actor) error {
	stop := core.AuthTimeOf(ctx).Span()
	_, err := goingrun.Read(ctx, s.Deps.Store.Pool, id, caller)
	stop()
	if errors.Is(err, pgx.ErrNoRows) {
		return goingRunNotFound()
	}
	return err
}

// RequireStartedRun refuses the kept answer of a start as a read of the run would, once the caller may not read it. The
// read resolves what the caller sees itself, and leaves out nothing for a full member while every project is public.
func (s *Server) RequireStartedRun(r *http.Request, stored []byte) error {
	var started goingrun.Run
	if json.Unmarshal(stored, &started) != nil || uuid.Validate(started.ID) != nil {
		return goingRunNotFound()
	}
	ctx := r.Context()
	caller, _, admitted := core.AdmittedCallerOf(r)
	if !admitted {
		return core.ErrNoAdmittedCaller
	}
	person, err := core.ActingPersonOf(ctx, s.Database(), caller, "")
	if err != nil {
		return err
	}
	person.Credential = caller.Credential
	return s.ownGoingRun(ctx, started.ID, person)
}

func (s *Server) streamGoingRunEvents(w http.ResponseWriter, r *http.Request) {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return
	}
	if err := s.ownGoingRun(r.Context(), id, caller); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	release, refusal := s.GoingReaders.Admit(id, model.CanonicalLogin(caller.ID))
	if refusal != "" {
		core.WriteError(w, r, apicode.GoingRunReadersFull, refusal)
		return
	}
	defer release()
	after, err := strconv.ParseInt(strings.TrimSpace(r.Header.Get("Last-Event-ID")), 10, 64)
	if err != nil || after < 0 {
		after = 0
	}
	httpanswer.Declare(w, httpanswer.EventStream)
	httpanswer.BeginFrame(w)
	r = core.ObserveAndClearAuthTime(r)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if err := http.NewResponseController(w).Flush(); err != nil {
		return
	}
	waits := cmp.Or[clock.Clock](s.Deps.GoingStreamPollClock, clock.Real())
	idle := waits.NewTimer(goingRunStreamIdle)
	defer idle.Stop()
	check := clock.NewTicker(waits, goingRunStreamCheck, false)
	defer check.Stop()
	callerCheck := clock.NewTicker(waits, goingRunCallerCheck, false)
	defer callerCheck.Stop()
	pass := func() bool {
		woken, done := s.GoingRunEvents.Wait(id)
		defer done()
		state, frames, err := goingrun.Frames(r.Context(), s.Deps.Store.Pool, id, caller, after)
		if err != nil {
			return false
		}
		for _, frame := range frames {
			if !s.sendFrame(w, r, goingFrameLines, frame.Sequence, frame.Name, frame.Data) {
				return false
			}
			after = frame.Sequence
		}
		if len(frames) > 0 {
			idle.Reset(goingRunStreamIdle)
		}
		if len(frames) == goingrun.FrameBatch {
			return true
		}
		if goingrun.Ended(state) {
			return false
		}
		for {
			select {
			case <-woken:
				return true
			case <-check.C():
				check.Took()
				check.Next()
				return true
			case <-callerCheck.C():
				if s.CallerStillResolves(r) != nil {
					return false
				}
				callerCheck.Took()
				callerCheck.Next()
			case <-idle.C():
				s.sendFrame(w, r, "event: keepalive\ndata: {}\n\n")
				return false
			case <-r.Context().Done():
				return false
			case <-s.Lifetime.Done():
				return false
			}
		}
	}
	for pass() {
	}
}
