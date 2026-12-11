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
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/swaggest/jsonschema-go"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The three routes of an answer: the POST that asks a question, the stream that carries the
// answer, and the capability read. They are two requests rather than one because the server
// wraps every POST in its idempotency layer and that layer refuses to stream (keyedWrites), and
// because a deployment of more than one pod spreads the two across pods: everything a reader of
// the stream needs is the record's (going.go), so any pod serves the stream of a run another pod
// is answering, or of a run whose pod is gone.

// goingStreamPoll is how often an open stream reads the record for frames the run has stored
// since its last read. The frames are rows, so a reader learns of one by reading: this is the
// delay a reader may see on a frame, and its cost is five reads a second for as long as the
// stream is open, each one round trip of two statements (readGoingStream): about 6,000 reads for
// one reader that stays open over a run's whole 20-minute window (goingQuickTime). The readers
// one process serves are bounded (goingReadersPerRun, goingReadersPerPerson), and so are these
// reads.
const goingStreamPoll = 200 * time.Millisecond

// goingStreamGrace is how long past a run's ends_at the writes of a run may still run: enough for
// the terminal frame of a run reaching its deadline to be stored, and no more, so they do not
// outlive their run by much. A run that has stored no ending by then stored none because its
// server died, and a reader or the sweep ends it (goingRunState.Abandoned); before then they leave
// the ending to the run. A stream lives that grace past the moment a reader ends such a run, and
// a stream of a run already past it - the pod that took the POST is gone - gets that grace from
// now, which is the time this reader needs to end the run itself.
const goingStreamGrace = 5 * time.Second

// Answerer generates one answer from what Dispatch holds. It is declared here, with the methods
// the server calls, rather than taken as *going.Answerer, so a test injects a fake through Deps
// without an HTTP service behind it; nil is a deployment with no model configured
// (cmd/dispatch: DISPATCH_ANSWERER unset), where a run is still recorded and its stream carries
// the error frame contracts.GoingErrorNoModelConfigured.
type Answerer interface {
	// Run answers the request, handing emit each frame of the stream in order with exactly one
	// terminal frame last; the error it answers is emit's own.
	Run(ctx context.Context, request going.Request, emit func(going.Event) error) error
	// Blocks reports whether this process's model answers with blocks, and whether that is
	// known yet: the capability route's answer.blocks (going.Answerer.Blocks).
	Blocks() (blocks, known bool)
}

// createGoingRequestInput is one question as a caller asks it: the words, the project they are
// asked of, and the item the bar's context chip names where they were typed. An empty project
// asks of every project, as search reads its own filter.
type createGoingRequestInput struct {
	Words   string             `json:"words" required:"true"`
	Project string             `json:"project"`
	Context *goingContextInput `json:"context,omitempty"`
}

// goingContextInput is the context chip as the POST carries it: the page's path, and the
// project, issue and document block that page shows, each empty where it shows none. It is a type
// of its own beside goingContext, which the run's record answers it as, because the emitter
// refuses a Go type reflected as a request and a response both.
type goingContextInput struct {
	Path    string `json:"path"`
	Project string `json:"project"`
	Issue   string `json:"issue"`
	Block   string `json:"block"`
}

// goingContextPathMax and goingContextBlockMax bound the chip's two free-text fields, in UTF-16
// units: a page's path and a block id are each far shorter, and a record holds neither whole past
// these.
const (
	goingContextPathMax  = 2000
	goingContextBlockMax = 200
)

// goingCapability is what GET /api/v1/going/capability answers, and all it answers: each of the
// four things the command bar needs, apart, so the bar can tell a deployment that answers and
// cannot decide from one that does neither, and model_configured beside them, which says what
// answer.configured says for a client that reads that member alone. The optional agent_unavailable
// names why a configured answering model cannot serve the background agent's share.
// The models are named for operators to compare. No endpoint or credential has a field here.
type goingCapability struct {
	ModelConfigured  bool                    `json:"model_configured"`
	AgentUnavailable string                  `json:"agent_unavailable,omitempty"`
	Answer           goingAnswerCapability   `json:"answer"`
	Decision         goingDecisionCapability `json:"decision"`
	Session          goingSettingCapability  `json:"session"`
	Label            goingSettingCapability  `json:"label"`
}

// textModelSetting is what GET /api/v2/settings/text-model answers, and all it answers: whether
// an answering model is configured. No model name, endpoint, deployment name or credential has a
// field here, so none can appear in the answer.
type textModelSetting struct {
	ModelConfigured bool `json:"model_configured"`
}

// goingAnswerCapability is the answering model: whether one is configured, the model it was
// configured with ("" with none), and whether it answers with blocks.
type goingAnswerCapability struct {
	Configured bool        `json:"configured"`
	Model      string      `json:"model"`
	Blocks     goingBlocks `json:"blocks"`
}

// goingDecisionCapability is the decision model: whether a measured one is configured (a name
// the record does not hold is none, R13), its name ("" with none), and whether a call to it could
// be made now (Decider.Reachable; false with none).
type goingDecisionCapability struct {
	Configured bool   `json:"configured"`
	Model      string `json:"model"`
	Reachable  bool   `json:"reachable"`
}

// goingSettingCapability is whether one of the new-issue settings is set, as the bar reads it
// now (configuredNewIssue); its value is GET /api/v1/settings/new-issue's.
type goingSettingCapability struct {
	Configured bool `json:"configured"`
}

// goingBlocks is answer.blocks: true once a structured reply was accepted, false once the model
// service refused the structured request, and "unknown" while neither has happened, which is also
// what a deployment with no answering model reads (going.Answerer.Blocks).
type goingBlocks struct {
	blocks, known bool
}

// MarshalJSON writes the three states as the document declares them (JSONSchema).
func (b goingBlocks) MarshalJSON() ([]byte, error) {
	switch {
	case !b.known:
		return []byte(`"unknown"`), nil
	case b.blocks:
		return []byte("true"), nil
	}
	return []byte("false"), nil
}

// JSONSchema is answer.blocks as the OpenAPI document declares it: a boolean or the string
// "unknown", which no Go field type reflects into on its own.
func (goingBlocks) JSONSchema() (jsonschema.Schema, error) {
	known := jsonschema.Schema{}
	known.AddType(jsonschema.Boolean)
	unknown := jsonschema.Schema{}
	unknown.AddType(jsonschema.String)
	unknown.WithEnum("unknown")
	schema := jsonschema.Schema{}
	schema.WithDescription(`true once the model accepted a structured reply, false once its ` +
		`service refused one, "unknown" while neither has happened or with no answering model`)
	schema.WithAnyOf(known.ToSchemaOrBool(), unknown.ToSchemaOrBool())
	return schema, nil
}

// createGoingRequest answers POST /api/v1/going/requests: the question createGoingRequestFrom
// records and answers, for the asker goingAsker admits, its body read off the request.
//
// A credential that names one project may leave the requested project empty or name a project
// that access.CredentialCovers covers. A missing or uncovered private project gets the same
// 404 PROJECT_NOT_FOUND before anything is recorded.
func (s *server) createGoingRequest(w http.ResponseWriter, r *http.Request) {
	caller, credential, ok := s.goingAsker(w, r)
	if !ok {
		return
	}
	var input createGoingRequestInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.createGoingRequestFrom(w, r, caller, credential, input)
}

// goingAsker is who asks a question of either version of the route, as optionalActor resolved
// them, credential and all, and the credential that asked, which decides what the run may offer
// (goingCredential), or false once it has written the refusal of a caller that may not ask. The
// record holds the asker as a row holds an actor (model.Actor.Recorded), and the run keeps the
// credential for its searches (createGoingRequestFrom).
func (s *server) goingAsker(w http.ResponseWriter, r *http.Request) (model.Actor, goingCredential, bool) {
	// The caller's own credential names the writer: this route takes no `actor`, so a question
	// is recorded for whoever asked it - the person at the browser, the session a broker-issued
	// token proved, or the person a personal token belongs to - and the stream compares the
	// reader with it. Recorded, as every actor a row holds is (model.Actor.Recorded).
	caller, cookie, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, goingCredential{}, false
	}
	// A credential that names nobody asks nothing: see apicode.GoingAskerNamesNobody. The rule is
	// graphstore.ProvesAuthor, which lives beside the store that records an author, and which
	// every author-private read of the graph asks too, in Go and in SQL
	// (graphstore.AuthorIsSQL): a credential this route calls nobody is the credential those
	// reads call nobody. Refused here, before the record, so no run is stored and no quota is
	// spent on an answer no reader of it would ever be served.
	if !graphstore.ProvesAuthor(caller.Recorded()) {
		writeError(w, r, apicode.GoingAskerNamesNobody,
			"this credential names nobody, so the run it asked for would be nobody's to read: ask under a credential that names a session, a person or a workload")
		return model.Actor{}, goingCredential{}, false
	}
	// What the run may offer is the caller's to decide, and the caller is this request's: the
	// run is detached from it, and the row keeps no credential (model.Actor.Recorded).
	return caller, goingCredentialOf(r, caller, cookie), true
}

// createGoingRequestFrom records the question input asks for caller and starts its answer, the
// write both versions of the route make once each has read its body; credential is the asker's
// (goingAsker), which decides the actions and the reads the run may offer. It answers the stored
// run, whose id addresses the stream, as soon as the row is committed, and the answer itself runs
// behind it on s.detached, which shutdown waits for (server.detached): a run may take its
// window (goingQuickTime), which is far too long to hold an answer for.
//
// The record holds caller as a row holds an actor, which carries no credential; the run keeps
// caller's own, the credential that asked, and each of its searches reads what that credential
// may read at that search (goingSearch), so a run answers no item of a project its asker's
// credential does not read, nor one its asker lost while the run went on.
//
// A deployment with no model configured records the question exactly the same way and stores the
// run's error frame instead of answering it (startGoingRun), so a caller learns that from the
// stream, where every other failure of a run is reported, rather than from a status of the
// route's own.
func (s *server) createGoingRequestFrom(w http.ResponseWriter, r *http.Request, caller model.Actor, credential goingCredential, input createGoingRequestInput) {
	// The words are the run's text, which a person's page shows the first line of, so they are read
	// with line feeds alone (pmdoc.LineFeeds), as a comment's body is, before they are trimmed and
	// counted.
	words := strings.TrimSpace(pmdoc.LineFeeds(input.Words))
	if words == "" {
		writeError(w, r, apicode.GoingInput, "words is required: the question to answer")
		return
	}
	// Counted as search counts its own query, after trimming, so a question this route accepts
	// is one the answerer can send whole.
	if length := itemblocks.Units16(words); length > contracts.GoingWordsMax {
		capExceeded(w, r, "words", length, contracts.GoingWordsMax)
		return
	}
	project := strings.TrimSpace(input.Project)
	if project != "" && !projectKeyPattern.MatchString(project) {
		writeError(w, r, apicode.InvalidProject, projectKeyProblem("project", project))
		return
	}
	// The project comes from the body, not from the address, so this row is classed
	// scopeProjectInBody and withinProjectScope leaves the check here, as it leaves createIssueFrom's
	// (issue_create.go). It runs before the row is written. A credential that names one project
	// may ask of a project access.CredentialCovers covers, or omit the project.
	// An uncovered private project and a missing project get the same 404 PROJECT_NOT_FOUND.
	// A credential that names no project can still ask of a project Dispatch does not hold.
	// A run asked of a project reads that project alone. Otherwise it reads the project the model
	// names or falls back to the page. A scoped run reads only projects access.CredentialCovers
	// covers, and refuses an uncovered private project in the same words as a missing one
	// (goingReadRun.project), by the same rule as this check (goingAllowProject). It is offered
	// neither roster nor delivery (goingReadsFor).
	covers, scoped := s.callerProject(r)
	if scoped && project != "" {
		if err := goingAllowProject(r.Context(), s.deps.Store.Pool, covers, project); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	chip, refused := goingContextFrom(input.Context)
	if refused != nil {
		s.writeHandlerError(w, r, refused)
		return
	}
	start := goingRunStart{
		chip:    chip,
		actions: s.going.runnableBy(credential),
		reads:   s.goingReadsFor(credential, scoped),
	}
	// Detached from the request, as a broadcast's deliveries are (broadcasts.go): SIGTERM
	// cancels the server's lifetime before the HTTP drain begins, so a run bound to either the
	// request or the lifetime would be cut off with frames it had not stored, and a reader would
	// wait out the deadline for frames nothing was writing.
	//
	// On a connection mark of the run's own (store.ForConcurrentRead) and never the request's,
	// which detachedFrom keeps: the run outlives this handler, and its first search
	// holds one of the pool's connections while its cursor is open (store.Pool.Query). This
	// request's own mark is still in use at that moment - keyedWrites settles the
	// Idempotency-Key with an Exec on it the moment this handler returns - and the pool refuses
	// a second connection taken under a held mark (store.ErrNestedAcquire), so a shared mark
	// would lose that settle to the run's first search and the key would store no answer: a
	// repeat would then be recorded as a second question instead of being answered this run's
	// id.
	//
	// Taken before the question is recorded, as every other caller of ForConcurrentRead answers
	// its refusal (comment_create.go): a run that cannot be detached is a run nothing would
	// answer, so recording the question first would leave the caller a 201 and a stream that
	// only runs out its deadline.
	answering, err := store.ForConcurrentRead(detachedFrom(r.Context()))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// The run's searches are the answerer's, for the caller and the client of this request, which
	// are read off the request's line while this request is served (searchorigin.ForAnswerRun):
	// the run's own context masks that line (detachedFrom).
	origin := searchorigin.ForAnswerRun(r)
	request, err := s.recordGoingRequest(r.Context(), caller.Recorded(), project, words)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	// Taken here, in the order the POSTs land, so the newest question of a person is the one in
	// flight whichever detached run starts first (going_quick.go).
	turn := s.quick.take(goingQuickPerson(caller.Recorded()))
	s.detached.Go(func() {
		defer recoverDetachedPanic()
		s.startGoingRun(answering, origin, request, caller, start, turn)
	})
	// The answer is a copy the run does not read, so shaping it races nothing. It reads the words
	// where they stand, as a write's own answer does, before the write stores their tree behind its
	// commit, so for a caller that asked for the tree the store finds that reading in the process's
	// cache (priorityAnswer).
	answer := request
	shapeBuilt(wantsDisplayTrees(r), answer.shape)
	s.storeDisplayTrees(r.Context(), request.ID, walkedTexts(answer.texts)...)
	WriteJSON(w, http.StatusCreated, answer)
}

// goingContextFrom is the chip the POST carried, each field trimmed, and nil where it carried
// none or named nothing; a project or an issue that is no key, or a path or block past its bound,
// is refused with the field it is.
func goingContextFrom(input *goingContextInput) (*goingContext, error) {
	if input == nil {
		return nil, nil
	}
	chip := goingContext{
		Path:    strings.TrimSpace(input.Path),
		Project: strings.TrimSpace(input.Project),
		Issue:   strings.TrimSpace(input.Issue),
		Block:   strings.TrimSpace(input.Block),
	}
	switch {
	case chip == goingContext{}:
		return nil, nil
	case chip.Project != "" && !projectKeyPattern.MatchString(chip.Project):
		return nil, errorf(apicode.InvalidProject, "%s", projectKeyProblem("context.project", chip.Project))
	case chip.Issue != "" && !issueKeyPattern.MatchString(chip.Issue):
		return nil, errorf(apicode.GoingInput, "context.issue must be an issue key such as DEMO-12, or empty for none")
	case itemblocks.Units16(chip.Path) > goingContextPathMax:
		return nil, errorf(apicode.GoingInput, "context.path is longer than %d characters", goingContextPathMax)
	case itemblocks.Units16(chip.Block) > goingContextBlockMax:
		return nil, errorf(apicode.GoingInput, "context.block is longer than %d characters", goingContextBlockMax)
	}
	return &chip, nil
}

// startGoingRun answers one recorded run and stores its frames. The run itself is bounded by the
// window the record gave it (goingRequest.EndsAt), which is what every reader of the run reads
// too; the writes are bounded by that window and goingStreamGrace, because the terminal frame of
// a run reaching its deadline is stored at the moment the deadline passes and a context that
// ended with the run could not store it. origin is the run's searches' (goingSearch): the
// answerer, for the request that asked the question, and caller that request's live caller,
// whose credential the searches read access by.
//
// The run is bounded as going_quick.go says: it is its person's one question in flight until a
// newer one of theirs takes its turn, which ends it with ANSWER_SUPERSEDED as its author's cancel
// ends it with ANSWER_STOPPED; it asks a model only in one of the server's slots, which it waits
// for within its window; its window is goingQuickTime, whose end ends it with
// ANSWER_DID_NOT_ARRIVE where a model call waits on its reply then, and with SERVER_BUSY where
// none does: it waited for a slot or on the pacer, a read ran out of time, or the window was spent
// before its next model call; a call the model's capacity cannot fit into the time left - the
// pacer cannot, or the model service answered a 429 that agentloop did not or could not wait
// out - ends it with SERVER_BUSY too; and the server's shutdown ends it with SERVER_RESTARTED
// (endGoingRunsAtShutdown), as a reader or the sweep does once a run's server died under it. Each
// of the three stops - the newer question, the cancel and the shutdown - stores the run's ending
// first and then cancels the run with a cause naming that ending (going.Stop), so the answer stops
// at once and logs the stop as a stop.
//
// Words the fast tier answers - an issue's key, or a hit's own title or name (goingNamedHit) -
// are answered with that hit and ask no model at all: not the decider, not the answer (R2).
//
// A run with a decider decides first and stores the decision frame, which names the line on top
// of the bar, before the answer is asked anything; the answer only reads and changes nothing.
// A pause's answer is no run of the bar's agent: it writes no going_runs row, so History, the
// claim and the sweep of runs never read it (going_runs.go).
func (s *server) startGoingRun(ctx context.Context, origin searchorigin.Origin, request goingRequest, caller model.Actor, start goingRunStart, turn *goingQuickTurn) {
	storing, endStoring := s.clock().WithDeadline(ctx, request.EndsAt.Add(goingStreamGrace))
	defer endStoring()
	// The run's own cancel, which a cancel landing on this process calls (cancelGoingRequest):
	// the decision and the answer stop at once rather than at their next frame. The record's
	// writes are on storing, so a cancelled run still keeps what it reached. Its cause names the
	// ending stored for the run (going.Stop).
	running, cancel := context.WithCancelCause(storing)
	s.goingCancels.Store(request.ID, cancel)
	defer func() {
		s.goingCancels.Delete(request.ID)
		cancel(nil)
	}()
	// A newer question of the run's person ends this run: its record marked cancelled and its
	// ending ANSWER_SUPERSEDED stored, so it stores no further frame and every reader's stream
	// ends at once, and then its answer stopped. The write is made on a context of its own, since
	// the run's own ends as it returns, with a connection mark of its own, since the run may hold
	// one under its own.
	defer s.quick.leave(turn)
	superseded := context.AfterFunc(turn.ctx, func() {
		defer cancel(going.Stop{Code: contracts.GoingErrorAnswerSuperseded})
		marking, done := context.WithTimeout(store.ForConcurrentWorker(context.WithoutCancel(storing)), goingStreamGrace)
		defer done()
		if _, err := s.cancelGoingRun(marking, request.ID, contracts.GoingErrorAnswerSuperseded); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			slog.Warn("dispatch going: end a run a newer question of its person ended", "request", request.ID, "error", err)
		}
	})
	defer superseded()
	if s.goingStopping.Load() {
		// Shutdown began to end the runs before this one took its place among them
		// (endGoingRunsAtShutdown): it ends as each of those does, and asks nothing.
		s.endGoingRunAtShutdown(storing, request.ID, cancel)
		return
	}

	run := &goingRunning{s: s, origin: origin, request: request, caller: caller, start: start, storing: storing, running: running}
	answering, endAnswering := s.clock().WithDeadline(running, request.EndsAt)
	defer endAnswering()
	if answered, err := run.fastTier(answering); answered {
		goingRunStopped(request.ID, err)
		return
	}
	if s.deps.Answerer == nil {
		if _, err := endGoingRun(storing, s.deps.Store.Pool, request.ID, going.Fault(contracts.GoingErrorNoModelConfigured)); err != nil {
			slog.Warn("dispatch going: store the no-model-configured frame", "request", request.ID, "error", err)
		}
		return
	}
	release, slotted := s.quick.slot(answering)
	if !slotted {
		// Its window ended while it waited for a slot, or a cancel ended it: a run whose window
		// ended first had no model call waiting on a reply, since every slot was another
		// answer's, and ends with SERVER_BUSY, Dispatch too busy to finish its answer.
		if running.Err() == nil {
			if _, err := endGoingRun(storing, s.deps.Store.Pool, request.ID, going.Fault(contracts.GoingErrorServerBusy)); err != nil {
				slog.Warn("dispatch going: end a run that waited out its window for a slot", "request", request.ID, "error", err)
			}
		}
		return
	}
	defer release()

	if err := run.decide(answering); err != nil || running.Err() != nil {
		// Cancelled while it decided, or its decision frame could not be stored: nothing is
		// asked of the answer.
		goingRunStopped(request.ID, err)
		return
	}
	goingRunStopped(request.ID, run.answer(answering))
}

// goingRunning is one run as it answers: the origin its searches record (goingSearch), its
// request and start, and the context its frames are stored on and the one a cancel ends.
type goingRunning struct {
	s       *server
	origin  searchorigin.Origin
	request goingRequest
	caller  model.Actor
	start   goingRunStart
	storing context.Context
	running context.Context
}

// emit stores one frame of the run, ending it with a terminal frame. Each frame, the terminal
// one too, is stored on a connection mark of its own (store.ForConcurrentWorker). The answer
// sends its frames from a goroutine of its own, and one of the run's reads may hold a connection
// under the run's mark at that moment, for example a search that waits for a meaning slot. A
// store under that same mark would be refused as a second connection (store.ErrNestedAcquire),
// and the run would then store no ending. The two connections cannot wait on each other: the
// answer only reads, so a read of the run holds no lock that a frame store waits on, and no read
// waits on the store. A frame the record stores none of because a stop stored the run's ending
// under its answer is refused with that stop (stoppedUnder), so the answer logs the stop as the
// stop it is.
func (g *goingRunning) emit(event going.Event) error {
	storing := store.ForConcurrentWorker(g.storing)
	if event.Terminal() {
		_, err := endGoingRun(storing, g.s.deps.Store.Pool, g.request.ID, event)
		return err
	}
	_, err := appendGoingEvent(storing, g.s.deps.Store.Pool, g.request.ID, event)
	if errors.Is(err, pgx.ErrNoRows) {
		return g.stoppedUnder(storing, err)
	}
	return err
}

// fastTier answers words the fast tier answers (goingNamedHit) with no model call: the item frame
// of the hit they name, where the search found one, and the end. It answers whether it answered
// them, with an error where a frame could not be stored. A search that fails answers false, and
// the run asks the models as it would of any other words.
func (g *goingRunning) fastTier(ctx context.Context) (bool, error) {
	hit, named, err := g.s.goingNamedHit(ctx, g.origin, g.request.Words, g.request.Project, g.request.Author, g.caller)
	if err != nil {
		slog.Warn("dispatch going: the fast tier's search failed, so the run asks the models", "request", g.request.ID, "error", err)
		return false, nil
	}
	if !named {
		return false, nil
	}
	items := 0
	if hit != nil {
		if err := g.emit(going.Item(*hit)); err != nil {
			return true, err
		}
		items = 1
	}
	return true, g.emit(going.End(0, items))
}

// decide makes the run's decision and stores its frame, where it came to one: the answer runs the
// same with a decision or without one. It answers an error where the frame could not be stored.
func (g *goingRunning) decide(ctx context.Context) error {
	decision, decided := g.s.goingDecide(ctx, g.request.Words, g.start)
	if !decided || g.running.Err() != nil {
		return nil
	}
	return g.emit(going.Event{Name: contracts.GoingEventDecision, Data: decision})
}

// answer asks the answer of the run, with every read tool its caller may call, each made as the
// run's author: the block's fill makes its read through the same functions, and the roster read is
// what the roster frame reports.
func (g *goingRunning) answer(ctx context.Context) error {
	// A search the answer's reads reach in process is recorded as the answerer's, for the client
	// that asked for the run (searchorigin.WithAnswerer), as the answer's own searches are
	// (goingSearch).
	ctx = searchorigin.WithAnswerer(ctx, g.origin)
	reads := g.s.goingRunReads(g.request, g.start)
	page := ""
	if g.start.chip != nil {
		page = g.start.chip.Issue
	}
	return g.s.deps.Answerer.Run(ctx, going.Request{
		Words:  g.request.Words,
		Page:   page,
		Search: g.s.goingSearch(g.origin, g.request.Project, g.request.Author, g.caller),
		Bodies: g.s.goingBodies(g.request),
		Reads:  reads.funcs,
		OnOutcome: func(outcome going.Outcome) error {
			return g.finish(ctx, reads, outcome)
		},
	}, g.emit)
}

// finish is the run's outcome, once the answer has written its last text frame: the block the
// structured reply wrote and the roster frame.
func (g *goingRunning) finish(ctx context.Context, reads *goingReadRun, outcome going.Outcome) error {
	if g.running.Err() != nil {
		// Stopped under the answer: whatever stopped it stored the run's ending first
		// (cancelGoingRun, endGoingRunAtShutdown), so the run stores nothing more.
		return g.running.Err()
	}
	if outcome.StructuredOutput != "" {
		// After every text frame and before the ending (R3): the block the structured reply
		// wrote, filled from its read, and how fresh the roster the run read was. Neither
		// counts against the answer's word cut.
		if block, drawn := reads.block(ctx, outcome.Final, g.request.Words); drawn {
			if err := g.emit(going.Event{Name: contracts.GoingEventBlock, Data: block}); err != nil {
				return err
			}
		}
		if roster, read := reads.rosterRead(); read {
			if err := g.emit(going.Event{Name: contracts.GoingEventRoster, Data: roster}); err != nil {
				return err
			}
		}
	}
	return nil
}

// goingRunStopped says why a run's frames stopped short, where that is worth an operator's
// reading: nil is a run that stored its ending, and pgx.ErrNoRows a frame the record stored none
// of because the run's ending was stored under the answer - by a reader at the deadline or the
// sweep, by its author's cancel or a newer question of its person, or by the shutdown (going.go,
// cancelGoingRun). Either way the run has the one ending every reader of it is written, or none
// that whoever reads it past its ends_at writes, exactly as for a run whose pod died.
func goingRunStopped(requestID string, err error) {
	switch {
	case err == nil, errors.Is(err, pgx.ErrNoRows), errors.Is(err, context.Canceled):
	default:
		slog.Warn("dispatch going: the answer's frames could not be stored", "request", requestID, "error", err)
	}
}

// goingSearch is the one search the answerer makes, within the project the question was asked
// of. It reads every kind the index holds, as the question is of all of them. It searches as the
// run's author, the credential that asked the question and the only one the stream serves, so
// the answer is drawn from what that credential may read and no more: author is that credential as
// the record holds it, which the author rule compares, and caller the credential itself, which
// each search resolves again (access.Resolve), so the projects it reads are the ones that
// credential reads when the search runs. Each search is one record of the answerer's, for origin,
// the asking request's caller and client (searchorigin.ForAnswerRun), which runSearch stores when
// it returns, with its time and status: a statement its bound ended is the bare errSearchTimedOut
// here, and the record names it timed_out, the status a route's search records with its 503
// SEARCH_TIMEOUT.
func (s *server) goingSearch(origin searchorigin.Origin, project string, author, caller model.Actor) func(context.Context, string) ([]going.Hit, error) {
	return func(ctx context.Context, q string) ([]going.Hit, error) {
		found, err := s.runGoingSearch(ctx, origin, q, project, author, caller, false)
		if err != nil {
			return nil, err
		}
		hits := make([]going.Hit, 0, len(found.Results))
		for _, result := range found.Results {
			hits = append(hits, going.Hit{Kind: result.Kind, ID: result.ID, Title: goingHitTitle(result), Href: result.Href})
		}
		return hits, nil
	}
}

// runGoingSearch shares the project boundary between the exact-name tier and the answerer's
// searches. An explicit project receives the same refusal as a tool read. The search SQL
// applies the scope to each candidate, including when no project was asked of. The route
// supplies the project, the limit and the offset, so the model cannot widen the search past what
// the caller asked of. The answerer's search runs inside its run's own deadline, so it waits for
// a meaning slot rather than being refused busy; the exact-name tier reads keywords alone and
// takes no slot.
func (s *server) runGoingSearch(ctx context.Context, origin searchorigin.Origin, words, project string, author, caller model.Actor, keywordsOnly bool) (displaymodel.SearchResponse, error) {
	scope := deref(author.Project)
	if scope != "" && project != "" {
		if err := goingAllowProject(ctx, s.deps.Store.Pool, scope, project); err != nil {
			return displaymodel.SearchResponse{}, goingReadError(err)
		}
	}
	viewer, err := access.Resolve(ctx, s.deps.Store.Pool, caller)
	if err != nil {
		return displaymodel.SearchResponse{}, err
	}
	// No display tree: the answerer and the exact-name tier read a hit's names and its href, never
	// its markdown, so reading each hit for display would be work no reader of their answers ever
	// sees, which is what these parameters leaving trees unset says.
	return s.runSearch(ctx, origin, searchParameters{text: words, project: project, limit: searchDefaultLimit,
		keywordsOnly: keywordsOnly, waitForMeaning: !keywordsOnly, who: author, viewer: viewer, goingScope: scope})
}

// goingHitTitle names one hit to the model and to the reader: an issue's own title for a hit the
// issue owns, and the document's name for every other, which is what search shows each of them
// under.
func goingHitTitle(result displaymodel.SearchResult) string {
	if result.Owner.Kind == "issue" {
		return result.Owner.Title
	}
	return result.Owner.Name
}

// goingBodies is each hit's own stored text, the text search ranked, cut to
// contracts.GoingHitRuneMax runes a hit and keyed as going.Hit.Key keys it (goingItemText), read
// for run requestID: the comments and messages among them are recorded as the run's before the
// texts are handed on (recordGoingPosts), so a delete of one withdraws the run's answer
// (goingWithdrawal).
func (s *server) goingBodies(request goingRequest) func(context.Context, []going.Hit) (map[string]string, error) {
	return func(ctx context.Context, hits []going.Hit) (map[string]string, error) {
		texts, err := goingItemText(ctx, s.deps.Store.Pool, hits, contracts.GoingHitRuneMax, deref(request.Author.Project))
		if err != nil {
			return nil, err
		}
		if err := s.recordGoingPosts(ctx, request.ID, hits, texts); err != nil {
			return nil, err
		}
		return texts, nil
	}
}

// streamGoingAnswer writes one run's answer as server-sent events, each frame as the run stores
// it: GET /api/v1/going/requests/{id}/stream (streamGoingFrames, with no hold).
func (s *server) streamGoingAnswer(w http.ResponseWriter, r *http.Request) {
	s.streamGoingFrames(w, r, nil)
}

// streamGoingAnswerV2 writes one run's answer as GET /api/v2/going-requests/{id}/stream carries
// it: the frames of the answer as it is final, and only the kinds /api/v2 names, held until the
// run's ending is stored and then written with that ending (streamGoingFrames,
// holdGoingV2Frame). So a reader is written the answer the check let through, whole, and never
// an answer a replace frame voided.
func (s *server) streamGoingAnswerV2(w http.ResponseWriter, r *http.Request) {
	s.streamGoingFrames(w, r, holdGoingV2Frame)
}

// goingHold takes one frame that does not end the stream into the frames a stream holds back
// until the run's ending, and answers what it then holds.
type goingHold func(held []goingEvent, frame goingEvent) []goingEvent

// holdGoingV2Frame is the hold of the /api/v2 stream: a replace frame voids every frame held
// before it, a text, item, cut, changed or none frame is held, and a decision, block or roster
// frame is never written.
func holdGoingV2Frame(held []goingEvent, frame goingEvent) []goingEvent {
	switch frame.Event.Name {
	case contracts.GoingEventReplace:
		return held[:0]
	case contracts.GoingEventText, contracts.GoingEventItem, contracts.GoingEventCut, contracts.GoingEventChanged,
		contracts.GoingEventNone:
		return append(held, frame)
	}
	return held
}

// streamGoingFrames writes one run's stream. It serves the record and not the process that took
// the POST, so the stream of a run this pod never ran is the same stream, and a reader that drops
// resumes from the frame it holds (Last-Event-ID). With no hold each frame is written as it is
// read; with one, every frame read before the run's ending is handed to it, and the frames it
// holds are written once the ending is read, just before that ending.
//
// A run past its ends_at and goingStreamGrace with no terminal frame stored is ended by this
// reader with SERVER_RESTARTED, and the stream ends on whatever terminal frame that write answers
// (endGoingRun settles which one): the run's own writes end with that grace, so its server died.
// That is how a stream ends when the pod that took the POST is gone: nothing else stores that
// run's ending until the sweep reaches it (sweepGoingRequests, once a maintenance pass). Inside
// that grace the reader leaves the ending to the run, which stores ANSWER_DID_NOT_ARRIVE (a model
// call waiting on its reply) or SERVER_BUSY (no model call waiting on a reply) at its ends_at. A
// run given a post that has since been deleted is written goingWithdrawal's frame and nothing
// else.
//
// The server's shutdown ends the stream at its next wait with nothing more written
// (server.lifetime), as it ends the stream of an agent run: a reader of a run another pod
// answers, or of a run whose pod is gone, would otherwise hold the shutdown until the run's
// ends_at, minutes away, and it resumes on another pod from the frame it holds. Past
// goingReadersPerRun (4) streams of one short answer, or goingReadersPerPerson (20) of one
// person's short answers (goingQuickPerson), on this process, the next is refused
// 429 GOING_RUN_READERS_FULL, in a goingRunReaders count of its own (server.goingAnswerReaders,
// separate from the agent-run streams' server.goingReaders).
func (s *server) streamGoingFrames(w http.ResponseWriter, r *http.Request, hold goingHold) {
	request, ok := s.readCallersGoingRequest(w, r)
	if !ok {
		return
	}
	release, refusal := s.goingAnswerReaders.admit(request.ID, goingQuickPerson(request.Author))
	if refusal != "" {
		writeError(w, r, apicode.GoingRunReadersFull, refusal)
		return
	}
	defer release()
	id := request.ID
	// after is the last sequence the reader holds, and read the last this reader has read: the
	// two differ only while a hold keeps frames back, which it writes with the ending.
	after := goingResumeFrom(r)
	read := after
	var held []goingEvent

	// Past this point the answer is a stream: its status and headers are written before the
	// first frame is read, and a failure after them can only end the stream.
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	stream := http.NewResponseController(w)
	if err := stream.Flush(); err != nil {
		return
	}

	// The stream lives until the moment a reader ends a run its server died under, its ends_at and
	// goingStreamGrace, and a grace past that, and at least that grace from now, so a run already
	// past that moment has the time this reader needs to end it; the caller's own going away, or
	// the server's shutdown, ends it sooner.
	until := request.EndsAt.Add(2 * goingStreamGrace)
	if soonest := s.clock().Now().Add(goingStreamGrace); until.Before(soonest) {
		until = soonest
	}
	ctx, done := s.clock().WithDeadline(r.Context(), until)
	defer done()
	// The stream ends with the server's lifetime too, so a shutdown waits for no open stream.
	defer context.AfterFunc(s.lifetime, done)()
	polls := cmp.Or[clock.Clock](s.deps.GoingStreamPollClock, clock.Real())
	for {
		frames, state, err := s.readGoingStream(ctx, id, read)
		if err != nil {
			// pgx.ErrNoRows is the run's rows removed under this reader an hour after it was
			// asked, by the sweep or by a process of the release before; there is nothing left to read.
			return
		}
		if state.Withdrawn {
			// None of the frames this poll read, and none held, is written: the withdrawal stands
			// in the place of the run's ending, unless this reader already holds that ending
			// (goingWithdrawal).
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
			read = frame.Sequence
			if hold != nil && !frame.Event.Terminal() {
				held = hold(held, frame)
				continue
			}
			for _, kept := range held {
				if err := writeGoingFrame(w, kept); err != nil {
					return
				}
			}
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
			// The run has stored its one ending. This reader stops on having written that
			// frame, never on the run merely holding one: a terminal frame committed between
			// the read of the frames and the read of this state is not in hand yet, and one
			// more poll answers it, with every frame before it. A reader that has read past that
			// sequence is at the end of a stream that is over.
			if read >= state.Terminal {
				return
			}
		case state.Abandoned:
			if _, err := endGoingRun(ctx, s.deps.Store.Pool, id, going.Fault(contracts.GoingErrorServerRestarted)); err != nil {
				slog.Warn("dispatch going: end the run of a server that died", "request", id, "error", err)
				return
			}
			// Read again rather than writing that frame here: the answer may have stored frames
			// between this reader's last read and its ending, and they belong to the stream
			// before the frame that ends it.
		default:
			if polls.Sleep(ctx, goingStreamPoll) != nil {
				return
			}
		}
	}
}

// goingResumeFrom is the sequence a reader holds, from the Last-Event-ID header the stream's own
// `id:` lines set: the stream answers the frames past it. Anything that is not a sequence this
// stream could have written is no resumption point, and the whole stream is answered, which is
// what a reader with nothing in hand is answered too.
func goingResumeFrom(r *http.Request) int {
	resume, err := strconv.Atoi(strings.TrimSpace(r.Header.Get("Last-Event-ID")))
	// A number past an integer column's range (fitsIntegerColumn) is no sequence this stream could
	// have written either: going_events holds its sequence as an integer, so a larger value cannot
	// bind against that column and the read that carries the stream would fail rather than answer
	// the frames past it.
	if err != nil || resume < 0 || !fitsIntegerColumn(resume) {
		return 0
	}
	return resume
}

// writeGoingFrame writes one stored frame as server-sent events: its sequence as the frame's id,
// so a reader that drops resumes after it, its name as the event, and the stored JSON as the
// data. The payload is the bytes the record holds (scanGoingEvent keeps them), so the frame a
// reader is written is the frame that was stored.
func writeGoingFrame(w http.ResponseWriter, frame goingEvent) error {
	data, err := json.Marshal(frame.Event.Data)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", frame.Sequence, frame.Event.Name, data)
	return err
}

// readCallersGoingRequest is the run the path's {id} names when it is the caller's own, and
// false once it has answered the request: 404 GOING_REQUEST_NOT_FOUND for a run the record does
// not hold, an id that is not a uuid, and a run that is another caller's, which are one answer
// (apicode.GoingRequestNotFound). The stream and the cancel read a run through it alike.
func (s *server) readCallersGoingRequest(w http.ResponseWriter, r *http.Request) (goingRequest, bool) {
	// Resolved once rather than through requireAuthenticated and a second resolution: the actor
	// is what a run's author is compared with, and a credential resolves at a cost - a token
	// row, the sign-in issuer's confirmation - worth paying once.
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return goingRequest{}, false
	}
	id := r.PathValue("id")
	// Decided before the read, not after: readGoingRequest casts $1::uuid, so an id that is not
	// a uuid comes back as a Postgres error rather than pgx.ErrNoRows, and an id nobody could
	// hold is answered exactly as one nobody does.
	if _, err := uuid.Parse(id); err != nil {
		writeGoingRequestNotFound(w, r)
		return goingRequest{}, false
	}
	request, err := s.readGoingRequest(r.Context(), id)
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

// writeGoingRequestNotFound is the stream's one refusal; see apicode.GoingRequestNotFound for why
// every run a caller may not read is answered with it.
func writeGoingRequestNotFound(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.GoingRequestNotFound, "no answer run of that id is yours to read")
}

// goingRunIsTheCallers is whether a run whose recorded author is author is the caller's, the one
// test of a run's owner the stream, the cancel (readCallersGoingRequest) and a write made for a
// run (withinGoingRun) all apply. It is the whole credential, through model.Actor.SameCredential
// and never SameAs alone, which would make any two personal tokens one writer: a run is read by
// the credential that asked it. A run whose author names nobody is nobody's, and that is a test of
// its own - graphstore.NamesCredential, asked here of the author the row holds, as
// graphstore.AuthorCredentialIsSQL asks it in SQL - because SameCredential calls two credentials
// that name nobody the one credential: without it, such a row would be served to every holder of
// the deployment's shared token, which resolves as {} exactly as that author does, and a write
// that token makes would count as made for that run. The POST refuses such an asker before
// anything is recorded, so no row the POST writes carries one. It asks the row no question of the
// author rule (graphstore.ProvesAuthor): a row recorded before model.Actor's Proven existed, by a
// broker session that names no owner and no workload, names that session, which the rule now
// counts as nobody, and the session that asked it still presents the same credential.
func goingRunIsTheCallers(author, caller model.Actor) bool {
	return graphstore.NamesCredential(author) && author.SameCredential(caller)
}

// getGoingCapability answers GET /api/v1/going/capability: what the command bar can do here, each
// part apart, and model_configured beside them. Any caller Dispatch admits
// may read it, which is why the answer names the models and nothing of where they are served - no
// endpoint and no credential. It calls no model: answer.blocks is what this process's runs have
// learned so far, and decision.reachable one read of the decision model's token file.
func (s *server) getGoingCapability(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	var capability goingCapability
	if s.deps.Answerer != nil {
		blocks, known := s.deps.Answerer.Blocks()
		capability.ModelConfigured = true
		capability.AgentUnavailable = s.goingAgentUnavailable()
		capability.Answer = goingAnswerCapability{Configured: true, Model: s.deps.AnswerModel, Blocks: goingBlocks{blocks: blocks, known: known}}
	}
	if decider := s.deps.Decider; decider != nil {
		capability.Decision = goingDecisionCapability{Configured: true, Model: decider.Model(), Reachable: decider.Reachable(r.Context())}
	}
	newIssue := s.configuredNewIssue()
	capability.Session.Configured = newIssue.Session != ""
	capability.Label.Configured = newIssue.Label != ""
	WriteJSON(w, http.StatusOK, capability)
}

// getTextModelSetting answers GET /api/v2/settings/text-model: whether an answering model is
// configured, the fact answer.configured of GET /api/v1/going/capability says, and nothing else.
// Any caller Dispatch admits may read it. It calls no model.
func (s *server) getTextModelSetting(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, textModelSetting{ModelConfigured: s.deps.Answerer != nil})
}
