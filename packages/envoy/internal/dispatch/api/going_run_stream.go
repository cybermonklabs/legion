package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	goingReadersPerRun    = 4
	goingReadersPerPerson = 20
	goingRunStreamIdle    = 5 * time.Minute
	goingRunStreamCheck   = 15 * time.Second
	goingStoppedByPerson  = "STOPPED: its person stopped it"
	goingEndFrame         = "end"
)

type GoingRunEventSignal struct {
	mu   sync.Mutex
	runs map[string]*goingRunWaiters
}

type goingRunWaiters struct {
	woken   chan struct{}
	waiting int
}

func NewGoingRunEventSignal() *GoingRunEventSignal {
	return &GoingRunEventSignal{runs: map[string]*goingRunWaiters{}}
}

func (g *GoingRunEventSignal) Notify(run string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if waiters := g.runs[run]; waiters != nil {
		close(waiters.woken)
		delete(g.runs, run)
	}
}

func (g *GoingRunEventSignal) NotifyRunChanged(run string) {
	g.Notify(run)
	g.Notify("")
}

func (g *GoingRunEventSignal) Wake() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, waiters := range g.runs {
		close(waiters.woken)
	}
	clear(g.runs)
}

func (g *GoingRunEventSignal) wait(run string) (<-chan struct{}, func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	waiters := g.runs[run]
	if waiters == nil {
		waiters = &goingRunWaiters{woken: make(chan struct{})}
		g.runs[run] = waiters
	}
	waiters.waiting++
	return waiters.woken, func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		waiters.waiting--
		if waiters.waiting == 0 && g.runs[run] == waiters {
			delete(g.runs, run)
		}
	}
}

type goingRunReaders struct {
	mu       sync.Mutex
	byRun    map[string]int
	byPerson map[string]int
}

func (g *goingRunReaders) admit(run, login string) (func(), string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.byRun == nil {
		g.byRun, g.byPerson = map[string]int{}, map[string]int{}
	}
	switch {
	case g.byRun[run] >= goingReadersPerRun:
		return nil, fmt.Sprintf("this run already has %d streams open; close one before opening another", goingReadersPerRun)
	case g.byPerson[login] >= goingReadersPerPerson:
		return nil, fmt.Sprintf("you already have %d streams open for your runs; close one before opening another", goingReadersPerPerson)
	}
	g.byRun[run]++
	g.byPerson[login]++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if g.byRun[run]--; g.byRun[run] == 0 {
			delete(g.byRun, run)
		}
		if g.byPerson[login]--; g.byPerson[login] == 0 {
			delete(g.byPerson, login)
		}
	}, ""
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
	case chip.Project != "" && !projectKeyPattern.MatchString(chip.Project):
		return nil, errorf(apicode.InvalidProject, "%s", projectKeyProblem("context.project", chip.Project))
	case chip.Issue != "" && !text.IsIssueKey(chip.Issue):
		return nil, errorf(apicode.GoingInput, "context.issue must be an issue key or empty")
	case text.Units16(chip.Path) > 2000:
		return nil, errorf(apicode.GoingInput, "context.path is longer than 2000 characters")
	case text.Units16(chip.Block) > 200:
		return nil, errorf(apicode.GoingInput, "context.block is longer than 200 characters")
	}
	return &chip, nil
}

func (s *server) createGoingRun(w http.ResponseWriter, r *http.Request) {
	grant, err := grantedRun(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	var input goingRunInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	words := strings.TrimSpace(input.Words)
	if words == "" {
		writeError(w, r, apicode.GoingInput, "words is required: what the run is to do")
		return
	}
	if length := text.Units16(words); length > contracts.GoingWordsMax {
		capExceeded(w, r, "words", length, contracts.GoingWordsMax)
		return
	}
	chip, err := goingContextFrom(input.Context)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	level := input.Level
	switch {
	case input.Kind != "" && input.Kind != "new_issue":
		writeError(w, r, apicode.GoingInput, "kind must be new_issue or empty")
		return
	case input.Kind == "new_issue" && level != "" && level != "fast":
		writeError(w, r, apicode.GoingInput, "a new-issue run uses the fast level")
		return
	case input.Kind == "new_issue":
		level = "fast"
	case level == "":
		level = "standard"
	}
	switch level {
	case "fast", "standard", "deep":
	default:
		writeError(w, r, apicode.GoingInput, "level must be fast, standard or deep")
		return
	}
	mode := input.Mode
	switch mode {
	case "":
		mode = "ask"
	case "ask", "auto_review":
	default:
		writeError(w, r, apicode.RunModeUnknown, "mode must be ask or auto_review")
		return
	}
	switch input.Line {
	case "", "ask", "do", "file":
	default:
		writeError(w, r, apicode.GoingInput, "line must be ask, do, file or empty")
		return
	}
	run := goingrun.NewRun{ID: uuid.NewString(), Login: grant.login, Words: words, Context: chip,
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
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	started, err := goingrun.Create(ctx, tx, run, goingrun.Grant{Kind: grant.kind, Login: grant.login,
		Generation: grant.generation, Expires: grant.expires, Token: grant.token})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		writeGoingRunNotFound(w, r)
	case errors.Is(err, goingrun.ErrQueueFull):
		writeError(w, r, apicode.GoingRunQueueFull, "too many runs are queued; wait for one to start or stop one")
	case errors.Is(err, goingrun.ErrNotLatest):
		writeError(w, r, apicode.GoingRunNotLatest, "continue the conversation from its newest run")
	case errors.Is(err, goingrun.ErrNotEnded):
		writeError(w, r, apicode.GoingRunNotEnded, "wait for the run to end or stop it before following up")
	case err != nil:
		s.writeHandlerError(w, r, err)
	default:
		if err := tx.Commit(ctx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		s.goingRunEvents.NotifyRunChanged(started.ID)
		WriteJSON(w, http.StatusCreated, started)
	}
}

func writeGoingRunNotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.GoingRunNotFound, "run not found")
}

func (s *server) callGoingRun(w http.ResponseWriter, r *http.Request) (string, model.Actor, bool) {
	caller, ok := s.actingPersonWithCredential(w, r)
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
	parsed, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeGoingRunNotFound(w, r)
		return "", false
	}
	return parsed.String(), true
}

func (s *server) getGoingRun(w http.ResponseWriter, r *http.Request) {
	id, caller, ok := s.callGoingRun(w, r)
	if ok {
		s.writeGoingRun(w, r, id, caller)
	}
}

func (s *server) writeGoingRun(w http.ResponseWriter, r *http.Request, id string, caller model.Actor) {
	if answer, ok := s.readGoingRunWithPlan(w, r, id, caller); ok {
		WriteJSON(w, http.StatusOK, answer)
	}
}

type stopGoingRunStateInput struct {
	State string `json:"state"`
}

func (s *server) stopMyGoingRun(w http.ResponseWriter, r *http.Request) {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return
	}
	ctx := goingrun.WithRecordLogger(r.Context(), nil, s.deps.BuildCommit)
	if err := goingrun.Stop(ctx, s.deps.Store.Pool, id, model.CanonicalLogin(caller.ID), goingStoppedByPerson); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeGoingRunNotFound(w, r)
		} else {
			s.writeHandlerError(w, r, err)
		}
		return
	}
	s.goingRunEvents.NotifyRunChanged(id)
	s.writeGoingRun(w, r, id, caller)
}

func (s *server) replayGoingStop(w http.ResponseWriter, r *http.Request, stored []byte) bool {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return false
	}
	answer, ok := s.readGoingRunWithPlan(w, r, id, caller)
	if !ok {
		return false
	}
	encoded, err := json.Marshal(answer)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	var held struct {
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}
	if json.Unmarshal(stored, &held) != nil || held.Recipients == nil {
		WriteJSON(w, http.StatusOK, answer)
		return false
	}
	WriteJSON(w, http.StatusOK, recipientJSON{body: encoded, recipients: s.replayedWriteRecipients(r.Context(), held.Recipients)})
	return false
}

func (s *server) streamGoingRunEvents(w http.ResponseWriter, r *http.Request) {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return
	}
	login := model.CanonicalLogin(caller.ID)
	run, err := goingrun.Read(r.Context(), s.deps.Store.Pool, id, login)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeGoingRunNotFound(w, r)
		} else {
			s.writeHandlerError(w, r, err)
		}
		return
	}
	release, refusal := s.goingReaders.admit(id, login)
	if refusal != "" {
		writeError(w, r, apicode.GoingRunReadersFull, refusal)
		return
	}
	defer release()
	after, err := strconv.ParseInt(strings.TrimSpace(r.Header.Get("Last-Event-ID")), 10, 64)
	if err != nil || after < 0 {
		after = 0
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	stream := http.NewResponseController(w)
	if err := stream.Flush(); err != nil {
		return
	}
	idle := time.NewTimer(goingRunStreamIdle)
	defer idle.Stop()
	check := time.NewTicker(goingRunStreamCheck)
	defer check.Stop()
	pass := func() bool {
		woken, done := s.goingRunEvents.wait(id)
		defer done()
		state, frames, err := goingrun.Frames(r.Context(), s.deps.Store.Pool, id, login, after)
		if err != nil {
			return false
		}
		if len(frames) > 0 {
			readable, err := s.readableGoingFrames(r, caller, id, run.Words, frames)
			if err != nil {
				return false
			}
			for _, frame := range readable {
				if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", frame.Sequence, frame.Name, frame.Data); err != nil {
					return false
				}
			}
			after = frames[len(frames)-1].Sequence
			if len(readable) > 0 {
				if err := stream.Flush(); err != nil {
					return false
				}
				idle.Reset(goingRunStreamIdle)
			}
		}
		if len(frames) == goingrun.FrameBatch {
			return true
		}
		if goingrun.Ended(state) {
			return false
		}
		select {
		case <-woken:
		case <-check.C:
		case <-idle.C:
			_, _ = fmt.Fprint(w, "event: keepalive\ndata: {}\n\n")
			_ = stream.Flush()
			return false
		case <-r.Context().Done():
			return false
		case <-s.lifetime.Done():
			return false
		}
		return true
	}
	for pass() {
	}
}

func (s *server) readableGoingFrames(r *http.Request, admitted model.Actor, id, typed string, frames []goingrun.Frame) ([]goingrun.Frame, error) {
	caller, err := s.goingStreamCaller(r, admitted)
	if err != nil {
		return nil, err
	}
	reader, err := s.goingPlanReader(r.Context(), s.deps.Store.Pool, caller)
	if err != nil {
		return nil, err
	}
	reader.run = id
	unread := false
	if slices.ContainsFunc(frames, func(frame goingrun.Frame) bool { return goingrun.WorkerFrame(frame.Name) }) {
		if unread, err = reader.inputsHidden(r.Context(), id); err != nil {
			return nil, err
		}
	}
	texts := make([]string, len(frames))
	for at := range frames {
		if frames[at].Name == goingEndFrame {
			if frames[at], err = goingKnownEnd(frames[at]); err != nil {
				return nil, err
			}
		}
		if texts[at], err = goingFrameWords(frames[at].Data); err != nil {
			return nil, err
		}
	}
	hides, err := reader.namesHidden(r.Context(), typed, texts)
	if err != nil {
		return nil, err
	}
	readable := make([]goingrun.Frame, 0, len(frames))
	for at, frame := range frames {
		if !goingrun.KnownFrame(frame.Name) || (unread && goingrun.WorkerFrame(frame.Name)) {
			continue
		}
		if hides[at] {
			left, some, err := frame.Withheld()
			if err != nil {
				return nil, err
			}
			if !some {
				continue
			}
			frame = left
		}
		readable = append(readable, frame)
	}
	return readable, nil
}

func goingKnownEnd(frame goingrun.Frame) (goingrun.Frame, error) {
	var held map[string]json.RawMessage
	if err := json.Unmarshal(frame.Data, &held); err != nil {
		return frame, err
	}
	var reason string
	if json.Unmarshal(held["reason"], &reason) != nil || reason == "" || goingReasonDispatchWrote(reason) {
		return frame, nil
	}
	held["reason"], _ = json.Marshal(goingEndUnknown)
	data, err := json.Marshal(held)
	if err != nil {
		return frame, err
	}
	frame.Data = data
	return frame, nil
}

func (s *server) goingStreamCaller(r *http.Request, admitted model.Actor) (model.Actor, error) {
	if _, presented := ciphertoken.Presented(r); presented {
		return admitted, s.brokerTokenCheck(r)
	}
	current, _, err := s.optionalActor(r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, nil)))
	if err != nil {
		return model.Actor{}, err
	}
	if !current.Credential.Holds(model.ScopePerson) {
		return model.Actor{}, errNoPagePerson
	}
	admitted.Credential = current.Credential
	return admitted, nil
}

func goingFrameWords(data []byte) (string, error) {
	var held any
	if err := json.Unmarshal(data, &held); err != nil {
		return "", err
	}
	var words []string
	var read func(any)
	read = func(value any) {
		switch value := value.(type) {
		case string:
			words = append(words, value)
		case []any:
			for _, one := range value {
				read(one)
			}
		case map[string]any:
			for name, one := range value {
				if name != "text" {
					words = append(words, name)
				}
				read(one)
			}
		}
	}
	read(held)
	return strings.Join(words, "\n"), nil
}
