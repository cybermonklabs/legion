package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

const (
	questionReadTool = "dispatch_get"
	questionTurns    = 8
)

type questionProser interface {
	Prose(ctx context.Context, system, input string, onText func(string) error) (string, int, error)
}

type questionWork struct{ *changeWork }

var _ question.Run = questionWork{}

func (w *changeWork) answerQuestion(ctx context.Context, login string) (string, error) {
	return w.answerAs(ctx, login, false)
}

func (w *changeWork) answerFirst(ctx context.Context, login string) error {
	answered, err := w.repliedWith(ctx, true)
	if err != nil || answered {
		return err
	}
	state, _ := json.Marshal(map[string]string{"request": w.run.Words})
	found, err := questionWork{w}.Decide(ctx, state, question.AsksQuestions())
	if err != nil {
		return err
	}
	if !question.Asks(found) {
		return nil
	}
	_, err = w.answerAs(ctx, login, true)
	return err
}

func (w *changeWork) repliedWith(ctx context.Context, thenPlan bool) (bool, error) {
	var replied bool
	err := w.a.s.deps.Store.Pool.QueryRow(ctx, `select exists (select from going_run_events where run_id = $1::uuid
		and name = 'reply' and (coalesce(data->>'then', '') = $2) = $3)`, w.run.ID, question.ThenPlan, thenPlan).Scan(&replied)
	return replied, err
}

func (w *changeWork) answerAs(ctx context.Context, login string, thenPlan bool) (string, error) {
	page, err := goingrun.ReadContext(ctx, w.a.s.deps.Store.Pool, w.run.ID, login)
	if err != nil {
		return "", err
	}
	earlier, err := w.earlierQuestions(ctx, login)
	if err != nil {
		return "", err
	}
	request := question.Request{Words: w.run.Words, Now: w.a.s.clock().Now(), Earlier: earlier, ThenPlan: thenPlan}
	if page != nil {
		request.Issue, request.Project, request.Path = page.Issue, page.Project, page.Path
	}
	if _, err := question.Answer(ctx, questionWork{w}, request); err != nil {
		var fault going.ProseFault
		if errors.As(err, &fault) {
			return "", changeplan.ModelFault{Fault: fault.Fault, Detail: "the words of an answer"}
		}
		return "", err
	}
	return agentwire.StateDone, nil
}

func (w questionWork) Get(ctx context.Context, label, path string) (question.Read, error) {
	caller, refusal := w.a.authorizeCall(ctx, w.request(agentwire.KindRoute))
	if refusal != nil {
		return question.Read{}, refusal
	}
	caller.actor = goingVisibilityActor(caller.actor)
	arguments, err := questionReadArguments(path)
	if err != nil {
		return question.Read{}, err
	}
	if !w.a.readsMounted(ctx, path) {
		return question.Read{}, goingAgentRefusal(agentwire.CodeCallFailed, "the command bar reads no route at %s", path)
	}
	answer := w.a.serveRead(ctx, caller, path)
	switch {
	case ctx.Err() != nil:
		return question.Read{}, ctx.Err()
	case answer.Status == 0 || answer.Status >= http.StatusInternalServerError && answer.Status != http.StatusServiceUnavailable:
		return question.Read{}, goingAgentRefusal(agentwire.CodeCallFailed, "a read of the question answered status %d", answer.Status)
	case answer.Cut:
		return question.Read{}, goingAgentRefusal(agentwire.CodeCallFailed, "a read of the question answered more than %d bytes", agentwire.CallBodyLimit)
	}
	body, err := agentwire.SavedResultBody(questionReadTool, arguments, w.step+1, 1, answer.Status, answer.Body, answer.Cut)
	if err != nil {
		return question.Read{}, err
	}
	frame, err := json.Marshal(question.StepData{Label: label})
	if err != nil {
		return question.Read{}, err
	}
	w.step++
	if _, refusal := w.a.step(ctx, agentwire.StepRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: w.step,
		Kind: agentwire.StepTool, Body: body, Note: label, Frames: []agentwire.Frame{{Name: question.FrameStep, Data: frame}}}); refusal != nil {
		return question.Read{}, refusal
	}
	return question.Read{Step: w.step, Status: answer.Status, Body: answer.Body}, nil
}

func (s *server) answersQuestions() bool {
	return s.plansChanges() && s.agentReads != nil
}

func (a *AgentListener) readsMounted(ctx context.Context, path string) bool {
	probe, err := http.NewRequestWithContext(ctx, http.MethodGet, a.s.deps.Origins.Canonical()+path, nil)
	if err != nil {
		return false
	}
	routes, matches := a.s.agentReads.(interface {
		Handler(*http.Request) (http.Handler, string)
	})
	if !matches {
		return true
	}
	_, pattern := routes.Handler(probe)
	return pattern != ""
}

func questionReadArguments(path string) (json.RawMessage, error) {
	asked, err := url.Parse(path)
	if err != nil || !strings.HasPrefix(asked.Path, "/api/") || asked.Host != "" || asked.Scheme != "" {
		return nil, goingAgentRefusal(agentwire.CodeBadRequest, "%q is no read of this server", path)
	}
	values := asked.Query()
	arguments := map[string]any{}
	for _, name := range []string{"limit", "offset"} {
		if value := values.Get(name); value != "" {
			number, err := strconv.Atoi(value)
			if err != nil {
				return nil, goingAgentRefusal(agentwire.CodeBadRequest, "the %s of %q is no number", name, path)
			}
			arguments[name] = number
			values.Del(name)
		}
	}
	asked.RawQuery = values.Encode()
	arguments["path"] = asked.RequestURI()
	return json.Marshal(arguments)
}

func questionReadPath(arguments json.RawMessage) (string, *agentwire.Error) {
	var args struct {
		Path   string `json:"path"`
		Limit  *int   `json:"limit"`
		Offset *int   `json:"offset"`
	}
	if json.Unmarshal(arguments, &args) != nil {
		return "", goingAgentRefusal(agentwire.CodeBadRequest, "a read's arguments must be a JSON object")
	}
	asked, err := url.Parse(args.Path)
	if err != nil || !strings.HasPrefix(asked.Path, "/api/") || asked.Host != "" || asked.Scheme != "" {
		return "", goingAgentRefusal(agentwire.CodeBadRequest, "name a path of this server's routes")
	}
	values := asked.Query()
	if args.Limit != nil {
		values.Set("limit", strconv.Itoa(*args.Limit))
	}
	if args.Offset != nil {
		values.Set("offset", strconv.Itoa(*args.Offset))
	}
	asked.RawQuery = values.Encode()
	return asked.RequestURI(), nil
}

func (w questionWork) Write(ctx context.Context, system, input string, onText func(string) error) (string, error) {
	if _, refusal := w.a.authorizeCall(ctx, w.request(agentwire.KindRoute)); refusal != nil {
		return "", refusal
	}
	if proser, streams := w.a.s.deps.Answerer.(questionProser); streams {
		written, tokens, err := proser.Prose(ctx, system, input, onText)
		w.tokens += tokens
		return written, err
	}
	written, tokens, err := w.a.s.deps.ChangeWriter.Write(ctx, system, input)
	w.tokens += tokens
	return written, err
}

func (w questionWork) Draw(ctx context.Context, block going.RunBlock) (going.BlockData, error) {
	spec, err := json.Marshal(block)
	if err != nil {
		return going.BlockData{}, err
	}
	request := w.request(agentwire.KindBlock)
	request.Block = spec
	answer, refusal := w.retried(ctx, request)
	if refusal != nil {
		if refusal.Code == agentwire.CodeBlockRefused {
			return going.BlockData{}, question.BlockRefusal{Reason: refusal.Message}
		}
		return going.BlockData{}, refusal
	}
	var drawn going.BlockData
	if err := json.Unmarshal(answer.Body, &drawn); err != nil {
		return going.BlockData{}, err
	}
	return drawn, w.Show(ctx, question.FrameStep, question.StepData{Label: "Counted " + strings.ToLower(block.Title[:1]) + block.Title[1:]})
}

func (w questionWork) Show(ctx context.Context, frame string, data any) error {
	encoded, err := json.Marshal(data)
	if err != nil {
		return err
	}
	frames := []agentwire.Frame{{Name: frame, Data: encoded}}
	if frame == question.FrameReply {
		w.step++
		if _, refusal := w.a.step(ctx, agentwire.StepRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: w.step,
			Kind: agentwire.StepModel, Body: json.RawMessage(`{}`), Note: "Replied", Frames: frames}); refusal != nil {
			return refusal
		}
		return nil
	}
	if _, refusal := w.a.frames(ctx, agentwire.FramesRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Frames: frames}); refusal != nil {
		return refusal
	}
	return nil
}

func (w *changeWork) earlierQuestions(ctx context.Context, login string) ([]question.Turn, error) {
	pool := w.a.s.deps.Store.Pool
	rows, err := pool.Query(ctx, `
		with recursive chain as (
			select r.continues as id, 1 as back from going_runs r where r.id = $1::uuid and r.author_login = $2
			union all
			select r.continues, chain.back + 1 from chain join going_runs r on r.id = chain.id
			where r.author_login = $2 and chain.back < $3
		)
		select r.id::text, r.words,
		  coalesce((select e.data->>'text' from going_run_events e
		    where e.run_id = r.id and e.name = 'reply' order by e.sequence desc limit 1), '')
		from chain join going_runs r on r.id = chain.id and r.author_login = $2
		order by chain.back desc
	`, w.run.ID, login, questionTurns)
	if err != nil {
		return nil, err
	}
	type earlierRun struct{ id, words, reply string }
	runs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (earlierRun, error) {
		var run earlierRun
		err := row.Scan(&run.id, &run.words, &run.reply)
		return run, err
	})
	if err != nil || len(runs) == 0 {
		return nil, err
	}
	caller, refusal := w.a.authorizeCall(ctx, w.request(agentwire.KindRoute))
	if refusal != nil {
		return nil, refusal
	}
	caller.actor = goingVisibilityActor(caller.actor)
	turns := make([]question.Turn, 0, len(runs))
	checked := map[string]bool{}
	withheld := false
	for _, run := range runs {
		if !withheld {
			readable, err := w.stillReadable(ctx, caller, run.id, checked)
			if err != nil {
				return nil, err
			}
			withheld = !readable
		}
		turn := question.Turn{Words: run.words, Answer: run.reply, Withheld: withheld}
		if withheld {
			turn.Answer = ""
		}
		turns = append(turns, turn)
	}
	return turns, nil
}

func (w *changeWork) stillReadable(ctx context.Context, caller resolvedCaller, run string, checked map[string]bool) (bool, error) {
	rows, err := w.a.s.deps.Store.Pool.Query(ctx, `select body from going_run_steps where run_id = $1::uuid and kind = $2 order by step`,
		run, agentwire.StepTool)
	if err != nil {
		return false, err
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		return false, err
	}
	for _, body := range bodies {
		saved, err := agentwire.ReadSavedResult(body)
		if err != nil {
			return false, nil
		}
		if saved.Status/100 != 2 {
			continue
		}
		if refusal := w.a.checkSavedRead(ctx, caller, run, saved.Tool, saved.Arguments, saved.Body, checked); refusal != nil {
			if refusal.Code == agentwire.CodeCallRefused {
				return false, nil
			}
			return false, refusal
		}
	}
	return true, nil
}
