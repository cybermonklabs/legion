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

	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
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

const (
	goingContextBlocksMax    = 20
	goingContextSelectionMax = 4000
)

type goingContextInput struct {
	Path      string   `json:"path"`
	Project   string   `json:"project"`
	Issue     string   `json:"issue"`
	Block     string   `json:"block" description:"The reference of the block of a document that holds the start of the selected text, such as dispatch://KEY/spec#b-c1. When blocks is sent too, block must be the first of blocks."`
	Blocks    []string `json:"blocks" maxItems:"20" description:"The references of the blocks of documents that the selected text touches, in document order, at most 20; a longer list is refused. Each is at most 2,000 UTF-16 code units. The blocks are what the person sees: Dispatch reads each as the person and leaves out a block the person may not read."`
	Selection string   `json:"selection" maxLength:"4000" description:"The text the person selected, at most 4,000 UTF-16 code units; longer text is refused, and so is a selection without blocks. Dispatch keeps it only when the person may read every block in blocks and those blocks still hold the text."`
	Issues    []string `json:"issues"`
	Session   string   `json:"session"`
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
	if len(input.Issues) > goingplan.MaxRows {
		return nil, errorf(apicode.GoingInput, "context.issues holds %d issues, and one plan changes at most %d; select fewer", len(input.Issues), goingplan.MaxRows)
	}
	if len(input.Blocks) > goingContextBlocksMax {
		return nil, errorf(apicode.GoingInput, "context.blocks holds %d blocks, and a selection touches at most %d; select less text", len(input.Blocks), goingContextBlocksMax)
	}
	if text.Units16(input.Selection) > goingContextSelectionMax {
		return nil, errorf(apicode.GoingInput, "context.selection is longer than %d characters; select less text", goingContextSelectionMax)
	}
	chip := goingrun.Context{Path: strings.TrimSpace(input.Path), Project: strings.TrimSpace(input.Project),
		Issue: strings.TrimSpace(input.Issue), Block: strings.TrimSpace(input.Block), Selection: strings.TrimSpace(input.Selection),
		Session: strings.TrimSpace(input.Session)}
	for _, key := range input.Issues {
		if key = strings.TrimSpace(key); !slices.Contains(chip.Issues, key) {
			chip.Issues = append(chip.Issues, key)
		}
	}
	for _, ref := range input.Blocks {
		if ref = strings.TrimSpace(ref); !slices.Contains(chip.Blocks, ref) {
			chip.Blocks = append(chip.Blocks, ref)
		}
	}
	switch {
	case chip.Block != "" && len(chip.Blocks) != 0 && chip.Block != chip.Blocks[0]:
		return nil, errorf(apicode.GoingInput, "context.block must be the first of context.blocks, or empty")
	case len(chip.Blocks) == 0 && chip.Block != "":
		chip.Blocks = []string{chip.Block}
	case len(chip.Blocks) != 0:
		chip.Block = chip.Blocks[0]
	}
	switch {
	case chip.Path == "" && chip.Project == "" && chip.Issue == "" && chip.Block == "" && chip.Selection == "" && len(chip.Issues) == 0 && chip.Session == "":
		return nil, nil
	case chip.Project != "" && !projectKeyPattern.MatchString(chip.Project):
		return nil, errorf(apicode.InvalidProject, "%s", projectKeyProblem("context.project", chip.Project))
	case chip.Issue != "" && !text.IsIssueKey(chip.Issue):
		return nil, errorf(apicode.GoingInput, "context.issue must be an issue key or empty")
	case slices.ContainsFunc(chip.Issues, func(key string) bool { return !text.IsIssueKey(key) }):
		return nil, errorf(apicode.GoingInput, "context.issues must hold issue keys only")
	case chip.Session != "" && !text.IsSessionID(chip.Session):
		return nil, errorf(apicode.GoingInput, "context.session must be an agent session id or empty")
	case text.Units16(chip.Path) > 2000:
		return nil, errorf(apicode.GoingInput, "context.path is longer than 2000 characters")
	case slices.ContainsFunc(chip.Blocks, func(ref string) bool { return text.Units16(ref) > 2000 }):
		return nil, errorf(apicode.GoingInput, "context.block and context.blocks hold references of at most 2000 characters")
	case slices.ContainsFunc(chip.Blocks, func(ref string) bool { return !documentBlockRef(ref) }):
		return nil, errorf(apicode.GoingInput, "context.block and context.blocks must hold references of blocks of documents, such as dispatch://KEY/spec#b-<block id>")
	case chip.Selection != "" && len(chip.Blocks) == 0:
		return nil, errorf(apicode.GoingInput, "context.selection needs context.blocks, the blocks that hold the selected text")
	}
	return &chip, nil
}

func documentBlockRef(value string) bool {
	ref, ok := text.CanonicalBlockRef(value)
	return ok && text.InBound(ref)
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
	if again, err := goingrun.Repeated(ctx, tx, run, goingNewIssueRepeat); err != nil {
		s.writeHandlerError(w, r, err)
		return
	} else if again != "" {
		made, err := goingrun.Read(ctx, tx, again, grant.login)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, made)
		return
	}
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

func (s *server) streamGoingRunEvents(w http.ResponseWriter, r *http.Request) {
	s.whileCallerResolves(func(check *http.Request) error {
		return s.callerStillResolves(check.WithContext(context.WithValue(check.Context(), resolvedCallerKey{}, nil)))
	}, nil, s.followGoingRunEvents)(w, r)
}

func (s *server) followGoingRunEvents(w http.ResponseWriter, r *http.Request) {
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
	told := false
	pass := func() bool {
		woken, done := s.goingRunEvents.wait(id)
		defer done()
		state, frames, err := goingrun.Frames(r.Context(), s.deps.Store.Pool, id, login, after)
		if err != nil {
			return false
		}
		if len(frames) > 0 {
			readable, lost, err := s.readableGoingFrames(r, caller, run, frames)
			if err != nil {
				return false
			}
			tell := lost && !told
			if tell {
				if _, err := fmt.Fprintf(w, "event: %s\ndata: {\"blocks\":true}\n\nevent: %s\ndata: {\"text\":%q}\n\n",
					question.FrameReplace, goingReplyFrame, goingWordsHidden); err != nil {
					return false
				}
				told = true
			}
			for _, frame := range readable {
				if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", frame.Sequence, frame.Name, frame.Data); err != nil {
					return false
				}
			}
			after = frames[len(frames)-1].Sequence
			if tell || len(readable) > 0 {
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

func (s *server) readableGoingFrames(r *http.Request, admitted model.Actor, run goingrun.Run, frames []goingrun.Frame) ([]goingrun.Frame, bool, error) {
	caller, err := s.goingStreamCaller(r, admitted)
	if err != nil {
		return nil, false, err
	}
	sights, err := s.listedRunSights(r.Context(), caller, []string{run.ID})
	if err != nil {
		return nil, false, err
	}
	sight := sights[run.ID]
	reader, err := s.goingPlanReader(r.Context(), s.deps.Store.Pool, caller)
	if err != nil {
		return nil, false, err
	}
	texts := make([]string, len(frames))
	for at, frame := range frames {
		if sight.listed && frame.WordsThroughout() {
			continue
		}
		if texts[at], err = goingFrameWords(frame.Data); err != nil {
			return nil, false, err
		}
	}
	hides, err := reader.namesHidden(r.Context(), run.Words, texts)
	if err != nil {
		return nil, false, err
	}
	readable := make([]goingrun.Frame, 0, len(frames))
	for at, frame := range frames {
		if !goingrun.KnownFrame(frame.Name) {
			continue
		}
		if hides[at] || sight.hidden && frame.WordsThroughout() {
			left, some, err := frame.Withheld()
			if err != nil {
				return nil, false, err
			}
			if !some {
				continue
			}
			frame = left
		}
		readable = append(readable, frame)
	}
	return readable, sight.hidden, nil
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
