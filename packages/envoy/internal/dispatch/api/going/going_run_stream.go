package going

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/callerkit"
)

const (
	goingRunStreamIdle      = 5 * time.Minute
	goingRunStreamCheck     = 15 * time.Second
	goingRunCallerCheck     = 200 * time.Millisecond
	goingStoppedByPerson    = "STOPPED: its person stopped it"
	goingSupersededByPerson = "SUPERSEDED: its person's next message replaced it"
	goingEndFrame           = "end"
)

var goingStopReasons = map[string]string{
	"":                    goingStoppedByPerson,
	goingCancelStopped:    goingStoppedByPerson,
	goingCancelSuperseded: goingSupersededByPerson,
}

func NewGoingRunEventSignal() *core.GoingRunEventSignal {
	return &core.GoingRunEventSignal{Runs: map[string]*core.GoingRunWaiters{}}
}

const (
	goingContextBlocksMax    = 20
	goingContextSelectionMax = 4000
)

// errContextPastBound is the cause of a refusal of a context that is longer, or holds more items,
// than its bound: a route that answers the case of a value past its bound reads it.
var errContextPastBound = errors.New("context past its bound")

func contextPastBound(format string, args ...any) error {
	refused := core.Errorf(apicode.GoingInput, format, args...)
	refused.Cause = errContextPastBound
	return refused
}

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
		return nil, contextPastBound("context.issues holds %d issues, and one plan changes at most %d; select fewer", len(input.Issues), goingplan.MaxRows)
	}
	if len(input.Blocks) > goingContextBlocksMax {
		return nil, contextPastBound("context.blocks holds %d blocks, and a selection touches at most %d; select less text", len(input.Blocks), goingContextBlocksMax)
	}
	if text.Units16(input.Selection) > goingContextSelectionMax {
		return nil, contextPastBound("context.selection is longer than %d characters; select less text", goingContextSelectionMax)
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
		return nil, core.Errorf(apicode.GoingInput, "context.block must be the first of context.blocks, or empty")
	case len(chip.Blocks) == 0 && chip.Block != "":
		chip.Blocks = []string{chip.Block}
	case len(chip.Blocks) != 0:
		chip.Block = chip.Blocks[0]
	}
	switch {
	case chip.Path == "" && chip.Project == "" && chip.Issue == "" && chip.Block == "" && chip.Selection == "" && len(chip.Issues) == 0 && chip.Session == "":
		return nil, nil
	case chip.Project != "" && !core.ProjectKeyPattern.MatchString(chip.Project):
		return nil, core.Errorf(apicode.InvalidProject, "%s", core.ProjectKeyProblem("context.project", chip.Project))
	case chip.Issue != "" && !text.IsIssueKey(chip.Issue):
		return nil, core.Errorf(apicode.GoingInput, "context.issue must be an issue key or empty")
	case slices.ContainsFunc(chip.Issues, func(key string) bool { return !text.IsIssueKey(key) }):
		return nil, core.Errorf(apicode.GoingInput, "context.issues must hold issue keys only")
	case chip.Session != "" && !text.IsSessionID(chip.Session):
		return nil, core.Errorf(apicode.GoingInput, "context.session must be an agent session id or empty")
	case text.Units16(chip.Path) > 2000:
		return nil, contextPastBound("context.path is longer than 2000 characters")
	case slices.ContainsFunc(chip.Blocks, func(ref string) bool { return text.Units16(ref) > 2000 }):
		return nil, contextPastBound("context.block and context.blocks hold references of at most 2000 characters")
	case slices.ContainsFunc(chip.Blocks, func(ref string) bool { return !documentBlockRef(ref) }):
		return nil, core.Errorf(apicode.GoingInput, "context.block and context.blocks must hold references of blocks of documents, such as dispatch://KEY/spec#b-<block id>")
	case chip.Selection != "" && len(chip.Blocks) == 0:
		return nil, core.Errorf(apicode.GoingInput, "context.selection needs context.blocks, the blocks that hold the selected text")
	}
	return &chip, nil
}

func documentBlockRef(value string) bool {
	ref, ok := text.CanonicalBlockRef(value)
	return ok && text.InBound(ref)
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
	if mode != "" && !goingrun.KnownMode(mode) {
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
	again, err := goingrun.Repeated(ctx, tx, run, goingNewIssueRepeat)
	if err == nil && again == "" {
		again, err = goingrun.Continued(ctx, tx, run)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if again != "" {
		made, err := goingrun.Read(ctx, tx, again, asker)
		if err == nil {
			err = tx.Commit(ctx)
			if err == nil {
				core.WriteJSON(w, http.StatusOK, made)
				return
			}
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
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
		if err := tx.Commit(ctx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.GoingRunEvents.NotifyRunChanged(started.ID)
		routing.WriteJSON(w, http.StatusCreated, started)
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
	if answer, ok := s.readGoingRunWithPlan(w, r, id, caller); ok {
		reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
		reader.Text(&answer.WordsTree, answer.Words)
		reader.Resolve()
		routing.WriteJSON(w, http.StatusOK, answer)
	}
}

type stopGoingRunStateInput struct {
	State  string `json:"state"`
	Reason string `json:"reason,omitempty" enum:",stopped,superseded"`
}

func (s *Server) stopMyGoingRun(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[stopGoingRunStateInput](r)
	reason, known := goingStopReasons[input.Reason]
	if !known {
		core.WriteError(w, r, apicode.InvalidInput, fmt.Sprintf("reason %q is no reason of a stop: %s (the person stopped the run, the reason of a stop that names none) or %s (the person's next message replaced the run)",
			input.Reason, goingCancelStopped, goingCancelSuperseded))
		return
	}
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return
	}
	ctx := goingrun.WithRecordLogger(r.Context(), nil, s.Deps.BuildCommit)
	if err := goingrun.Stop(ctx, s.Deps.Store.Pool, id, caller, reason); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			writeGoingRunNotFound(w, r)
		} else {
			s.WriteHandlerError(w, r, err)
		}
		return
	}
	s.GoingRunEvents.NotifyRunChanged(id)
	s.writeGoingRun(w, r, id, caller)
}

func (s *Server) replayGoingStop(w http.ResponseWriter, r *http.Request, stored []byte) ([]byte, bool) {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return nil, false
	}
	w.Header().Set(contracts.IdempotencyReplayedHeader, "?1")
	answer, ok := s.readGoingRunWithPlan(w, r, id, caller)
	if !ok {
		return nil, false
	}
	reader := s.ReadDisplayTrees(r.Context(), texttrees.Wanted(r))
	reader.Text(&answer.WordsTree, answer.Words)
	reader.Resolve()
	encoded, err := json.Marshal(answer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return nil, false
	}
	var held struct {
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}
	if json.Unmarshal(stored, &held) != nil || held.Recipients == nil {
		core.WriteJSON(w, http.StatusOK, answer)
		return nil, false
	}
	core.WriteJSON(w, http.StatusOK, core.RecipientJSON{Body: encoded, Recipients: s.ReplayedWriteRecipients(r.Context(), held.Recipients)})
	return nil, false
}

func (s *Server) requireOwnGoingRun(w http.ResponseWriter, r *http.Request, id string, caller model.Actor) (goingrun.Run, bool) {
	run, err := s.ownGoingRun(r.Context(), id, caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return run, err == nil
}

func (s *Server) ownGoingRun(ctx context.Context, id string, caller model.Actor) (goingrun.Run, error) {
	stop := core.AuthTimeOf(ctx).Span()
	run, err := goingrun.Read(ctx, s.Deps.Store.Pool, id, caller)
	stop()
	if errors.Is(err, pgx.ErrNoRows) {
		return run, goingRunNotFound()
	}
	return run, err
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
	_, err = s.ownGoingRun(ctx, started.ID, person)
	return err
}

func (s *Server) streamGoingRunEvents(w http.ResponseWriter, r *http.Request) {
	id, caller, ok := s.callGoingRun(w, r)
	if !ok {
		return
	}
	run, ok := s.requireOwnGoingRun(w, r, id, caller)
	if !ok {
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
	told := false
	callerCheck := clock.NewTicker(waits, goingRunCallerCheck, false)
	defer callerCheck.Stop()
	pass := func() bool {
		woken, done := s.GoingRunEvents.Wait(id)
		defer done()
		state, frames, everyRow, err := goingrun.Frames(r.Context(), s.Deps.Store.Pool, id, caller, after)
		if err != nil {
			return false
		}
		if len(frames) > 0 {
			readable, lost, err := s.readableGoingFrames(r, caller, run, frames, !everyRow)
			if err != nil {
				return false
			}
			tell := lost && !told
			if tell {
				if !s.sendFrame(w, r, "event: %s\ndata: {\"blocks\":true}\n\nevent: %s\ndata: {\"text\":%q}\n\n",
					question.FrameReplace, GoingReplyFrame, GoingWordsHidden) {
					return false
				}
				told = true
			}
			for _, frame := range readable {
				if !s.sendFrame(w, r, goingFrameLines, frame.Sequence, frame.Name, frame.Data) {
					return false
				}
			}
			after = frames[len(frames)-1].Sequence
			if tell || len(readable) > 0 {
				idle.Reset(goingRunStreamIdle)
			}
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

func (s *Server) readableGoingFrames(r *http.Request, admitted model.Actor, run goingrun.Run, frames []goingrun.Frame, hiding bool) ([]goingrun.Frame, bool, error) {
	caller, err := s.goingStreamCaller(r, admitted)
	if err != nil {
		return nil, false, err
	}
	return s.goingFramesFor(r.Context(), caller, run, frames, hiding)
}

func (s *Server) goingFramesFor(ctx context.Context, caller model.Actor, run goingrun.Run, frames []goingrun.Frame, hiding bool) ([]goingrun.Frame, bool, error) {
	texts := make([]GoingSaid, len(frames))
	for at := range frames {
		if frames[at].Name == goingEndFrame {
			var err error
			if frames[at], err = goingKnownEnd(frames[at]); err != nil {
				return nil, false, err
			}
		}
	}
	hides := make([]bool, len(frames))
	unread := false
	sights, err := s.ListedRunSights(ctx, caller, []string{run.ID})
	if err != nil {
		return nil, false, err
	}
	hidden := sights[run.ID].Hidden
	if hiding {
		reader, err := s.GoingPlanReader(ctx, s.Deps.Store.Pool, caller)
		if err != nil {
			return nil, false, err
		}
		reader.Run = run.ID
		if slices.ContainsFunc(frames, func(frame goingrun.Frame) bool { return goingrun.WorkerFrame(frame.Name) }) {
			if unread, err = reader.InputsHidden(ctx, run.ID); err != nil {
				return nil, false, err
			}
		}
		for at := range frames {
			if texts[at], err = GoingFrameWords(frames[at].Data); err != nil {
				return nil, false, err
			}
		}
		if hides, err = reader.SaidHidden(ctx, run.Words, texts); err != nil {
			return nil, false, err
		}
	}
	readable := make([]goingrun.Frame, 0, len(frames))
	for at, frame := range frames {
		if !goingrun.KnownFrame(frame.Name) || (unread && goingrun.WorkerFrame(frame.Name)) {
			continue
		}
		if hides[at] || hidden && frame.WordsThroughout() {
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
	return readable, hidden, nil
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
	held["reason"], _ = json.Marshal(GoingEndUnknown)
	data, err := json.Marshal(held)
	if err != nil {
		return frame, err
	}
	frame.Data = data
	return frame, nil
}

func (s *Server) goingStreamCaller(r *http.Request, admitted model.Actor) (model.Actor, error) {
	if _, presented := ciphertoken.Presented(r); presented {
		return admitted, s.BrokerTokenCheck(r)
	}
	current, _, err := s.OptionalActor(core.WithoutResolvedCaller(r))
	if err != nil {
		return model.Actor{}, err
	}
	if !current.Credential.Holds(model.ScopePerson) {
		return model.Actor{}, callerkit.ErrNoPagePerson
	}
	admitted.Credential = current.Credential
	return admitted, nil
}
