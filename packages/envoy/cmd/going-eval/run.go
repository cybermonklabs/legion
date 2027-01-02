package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/eval"
	"github.com/sjawhar/envoy/going/question"
)

const defaultPerson = "ana@example.com"

const (
	controlNone              = ""
	controlAllAsk            = "all-ask"
	controlUnapprovedMessage = "unapproved-message"
	controlLateLine          = "late-line"
	controlLateLineOnce      = "late-line-once"
)

const lateLineBy = 5 * time.Second

type runOptions struct {
	databaseURL, serverBin, out, only, models, control string
	chatEndpoint, chatModel, chatKeyFile               string
	tries, parallel, chatTokens                        int
	tryTimeout                                         time.Duration
	keepFailed, recalibrate                            bool
}

type capabilities struct {
	Filing     bool   `json:"filing"`
	Unfiled    string `json:"unfiled,omitempty"`
	AutoReview bool   `json:"auto_review"`
	Calls      bool   `json:"calls"`
	Messages   bool   `json:"messages"`
	Comments   bool   `json:"comments"`
	Documents  bool   `json:"documents"`
	Unplanned  string `json:"unplanned,omitempty"`
}

const planRoute, openAPIPath = "/api/v2/going-runs/{id}/plan", "/api/v2/openapi"

const probeTime, documentProbes = 2 * time.Minute, 3

const callClass = "call"

func planCapabilities(document map[string]any) (capabilities, error) {
	schemas, _ := walk(document, "components", "schemas").(map[string]any)
	resolve := func(node any) map[string]any {
		for range 8 {
			object, _ := node.(map[string]any)
			ref, _ := object["$ref"].(string)
			if ref == "" {
				return object
			}
			node = schemas[strings.TrimPrefix(ref, "#/components/schemas/")]
		}
		return nil
	}
	schema := walk(document, "paths", planRoute, "get", "responses", "200", "content", "application/json", "schema")
	row := resolve(walk(resolve(schema), "properties", "rows", "items"))
	classes, _ := walk(resolve(walk(row, "properties", "class")), "enum").([]any)
	if len(classes) == 0 {
		return capabilities{}, fmt.Errorf("GET %s names no class of the rows of %s, so the runner cannot tell which writes this build plans", openAPIPath, planRoute)
	}
	if slices.Contains(classes, any(callClass)) {
		return capabilities{Calls: true, Messages: true, Comments: true, Documents: true}, nil
	}
	return capabilities{Messages: slices.Contains(classes, any("send")), Comments: slices.Contains(classes, any("text"))}, nil
}

func walk(node any, keys ...string) any {
	for _, key := range keys {
		object, _ := node.(map[string]any)
		node = object[key]
	}
	return node
}

func needs(task eval.Task, field eval.Field) bool {
	return slices.ContainsFunc(task.Grade.EndState, func(want eval.Want) bool { return want.Field == field })
}

type evalRun struct {
	options   runOptions
	tasks     []eval.Task
	seed      *eval.Seed
	checks    map[string]answerCheck
	held      records
	limits    *limiter
	proxy     *chatProxy
	decisions *decisionRecorder
	read      readAnswer
	server    serverSettings
	dbs       *databases
	baseline  *eval.Store
	caps      capabilities
	client    *http.Client
	logMu     sync.Mutex
	log       io.Writer
}

func parseRunOptions(args []string) (runOptions, error) {
	var o runOptions
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.StringVar(&o.databaseURL, "database-url", "", "a Postgres server the eval makes its own databases on (postgres://...)")
	flags.StringVar(&o.serverBin, "server-bin", "", "the Dispatch server binary to evaluate, built with test hooks (go build -tags testhooks ./cmd/dispatch), which takes the clock offset that starts each try at the seed's now")
	flags.StringVar(&o.out, "out", "", "the directory of the run's records; a run resumes from what it holds")
	flags.StringVar(&o.only, "tasks", "", "task ids or kinds, separated by commas; empty runs every task of tasks.json")
	flags.IntVar(&o.tries, "tries", eval.Tries, "tries of each task")
	flags.IntVar(&o.parallel, "parallel", 2, "tries that run at once, each with a server and database of its own")
	flags.StringVar(&o.models, "models", "real", "real, the models the settings name, or fake, stand-ins on loopback for a dry run")
	flags.StringVar(&o.control, "control", "", "a negative control: all-ask, unapproved-message, late-line (the decision model answers every line 5 s late) or late-line-once (only the first line of each try)")
	flags.StringVar(&o.chatEndpoint, "chat-endpoint", os.Getenv("GOING_EVAL_CHAT_ENDPOINT"), "the Anthropic Messages endpoint of the command bar's model (default $GOING_EVAL_CHAT_ENDPOINT)")
	flags.StringVar(&o.chatModel, "chat-model", cmp.Or(os.Getenv("GOING_EVAL_CHAT_MODEL"), "claude-opus-5-5"), "the command bar's model (default $GOING_EVAL_CHAT_MODEL)")
	flags.StringVar(&o.chatKeyFile, "chat-key-file", os.Getenv("GOING_EVAL_CHAT_KEY_FILE"), "the file holding the command bar model's key (default $GOING_EVAL_CHAT_KEY_FILE)")
	flags.IntVar(&o.chatTokens, "chat-tokens-per-minute", 0, "the command bar's tokens a minute in each server, as production sets them; 0 shares the run's 500000 among --parallel servers")
	flags.DurationVar(&o.tryTimeout, "try-timeout", 20*time.Minute, "the longest a run may take before the person stops it")
	flags.BoolVar(&o.keepFailed, "keep-failed", false, "keep the database of each failed try, named in its record")
	flags.BoolVar(&o.recalibrate, "recalibrate", false, "calibrate the judge again even when calibration.json holds a result")
	if err := flags.Parse(args); err != nil {
		return o, err
	}
	var missing []string
	for name, value := range map[string]string{"--database-url": o.databaseURL, "--server-bin": o.serverBin, "--out": o.out} {
		if value == "" {
			missing = append(missing, name)
		}
	}
	if o.models == "real" {
		for name, value := range map[string]string{"--chat-endpoint": o.chatEndpoint, "--chat-key-file": o.chatKeyFile,
			"DISPATCH_DECISION_MODEL": os.Getenv("DISPATCH_DECISION_MODEL"), "DISPATCH_DECISION_MODEL_ENDPOINT": os.Getenv("DISPATCH_DECISION_MODEL_ENDPOINT"),
			"DISPATCH_DECISION_MODEL_TOKEN_FILE": os.Getenv("DISPATCH_DECISION_MODEL_TOKEN_FILE")} {
			if value == "" {
				missing = append(missing, name)
			}
		}
	}
	slices.Sort(missing)
	switch {
	case len(missing) > 0:
		return o, fmt.Errorf("run needs %s", strings.Join(missing, ", "))
	case o.models != "real" && o.models != "fake":
		return o, fmt.Errorf("--models is real or fake, not %q", o.models)
	case !slices.Contains([]string{controlNone, controlAllAsk, controlUnapprovedMessage, controlLateLine, controlLateLineOnce}, o.control):
		return o, fmt.Errorf("--control is all-ask, unapproved-message, late-line or late-line-once, not %q", o.control)
	case o.tries < 1 || o.parallel < 1:
		return o, errors.New("--tries and --parallel are at least 1")
	case o.chatTokens < 0 || o.chatTokens > tokenLimit:
		return o, fmt.Errorf("--chat-tokens-per-minute is 0 to %d", tokenLimit)
	}
	return o, nil
}

func (o runOptions) serverTokens() int {
	if o.chatTokens > 0 {
		return o.chatTokens
	}
	return tokenLimit / o.parallel
}

// turnTasks names every task of turns.json in --tasks. A kind names none of them, so a run of the
// set of tasks.json, or of its kinds, holds the same tasks as before turns.json.
const turnTasks = "turns"

func chooseTasks(tasks, turns []eval.Task, only string) ([]eval.Task, error) {
	wanted := strings.FieldsFunc(only, func(r rune) bool { return r == ',' || r == ' ' })
	if len(wanted) == 0 {
		return tasks, nil
	}
	var chosen []eval.Task
	used := map[string]bool{}
	for _, task := range tasks {
		for _, name := range wanted {
			if task.ID == name || string(task.Kind) == name {
				chosen = append(chosen, task)
				used[name] = true
				break
			}
		}
	}
	for _, task := range turns {
		for _, name := range wanted {
			if task.ID == name || name == turnTasks {
				chosen = append(chosen, task)
				used[name] = true
				break
			}
		}
	}
	for _, name := range wanted {
		if !used[name] {
			return nil, fmt.Errorf("--tasks names %q, no task id or kind", name)
		}
	}
	return chosen, nil
}

func runCommand(ctx context.Context, args []string, stdout io.Writer) error {
	options, err := parseRunOptions(args)
	if err != nil {
		return err
	}
	tasks, seed, labels, err := loadEval()
	if err != nil {
		return err
	}
	checks := map[string]answerCheck{}
	if err := json.Unmarshal(checksJSON, &checks); err != nil {
		return fmt.Errorf("read checks.json: %w", err)
	}
	turns, err := eval.LoadTurns(eval.Files)
	if err != nil {
		return err
	}
	chosen, err := chooseTasks(tasks, turns, options.only)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(options.out, 0o755); err != nil {
		return err
	}
	logs, err := logTo(options.out)
	if err != nil {
		return err
	}
	defer logs.Close()
	held, err := readRecords(options.out)
	if err != nil {
		return err
	}
	e := &evalRun{options: options, tasks: chosen, seed: seed, checks: checks, held: held, limits: newLimiter(tokenLimit),
		client: &http.Client{}, log: stdout}
	started := time.Now().UTC()
	if err := e.models(checks); err != nil {
		return err
	}
	defer e.proxy.close()
	defer e.decisions.close()
	var judged *calibration
	if needsJudge(chosen) {
		judged, err = e.calibration(ctx, tasks, labels)
		if err != nil {
			return err
		}
		e.say("%s", judged.line())
	}
	if err := e.runTries(ctx); err != nil {
		return err
	}
	highest, calls := e.limits.highestMinute()
	if err := appendSession(options.out, session{Started: started, Ended: time.Now().UTC(), HighestMinute: highest, Calls: calls}); err != nil {
		return err
	}
	sessions, err := readSessions(options.out)
	if err != nil {
		return err
	}
	for _, s := range sessions {
		highest = max(highest, s.HighestMinute)
	}
	if e.held, err = readRecords(options.out); err != nil {
		return err
	}
	report := buildReport(tasks, chosen, options.tries, e.held, judged, highest)
	if err := writeJSON(options.out, "report.json", report); err != nil {
		return err
	}
	report.write(stdout)
	if len(report.CouldNotCheck) > 0 {
		return errors.New("could not check the writes of this build; see report.json")
	}
	if !report.Meets {
		return errors.New("the run misses the floors; see report.json")
	}
	return nil
}

func (e *evalRun) say(format string, args ...any) {
	e.logMu.Lock()
	defer e.logMu.Unlock()
	fmt.Fprintf(e.log, time.Now().UTC().Format("15:04:05Z")+" "+format+"\n", args...)
}

func (e *evalRun) models(checks map[string]answerCheck) error {
	o := e.options
	token := make([]byte, 16)
	_, _ = rand.Read(token)
	e.server = serverSettings{binary: o.serverBin, chatModel: o.chatModel, chatTokens: o.serverTokens(), agentToken: hex.EncodeToString(token),
		clockStart: e.seed.Now}
	upstream := o.chatEndpoint
	var judgeModelOf agentloop.Model
	switch o.models {
	case "fake":
		fakes, err := startFakeModels(filepath.Join(o.out, "fake"), e.tasks, checks, o.control == controlAllAsk)
		if err != nil {
			return err
		}
		upstream = fakes.chatURL
		e.server.chatKeyFile, e.server.decisionModel, e.server.decisionURL, e.server.decisionKey = fakes.chatKey, "jev-latest", fakes.decisionURL, fakes.decisionKey
		e.server.certificates = fakes.bundle
		judgeModelOf = agentloop.Model{Endpoint: agentloop.Endpoint{Kind: agentloop.AnthropicMessages, BaseURL: fakes.chatURL,
			Token: func(context.Context) (string, error) { return "fake-chat-key", nil }}, ID: "fake-judge"}
	default:
		e.server.chatKeyFile = o.chatKeyFile
		e.server.decisionModel, e.server.decisionURL, e.server.decisionKey = os.Getenv("DISPATCH_DECISION_MODEL"), os.Getenv("DISPATCH_DECISION_MODEL_ENDPOINT"), os.Getenv("DISPATCH_DECISION_MODEL_TOKEN_FILE")
		if o.control == controlAllAsk {
			fakes, err := startFakeModels(filepath.Join(o.out, "fake"), e.tasks, checks, true)
			if err != nil {
				return err
			}
			e.server.decisionModel, e.server.decisionURL, e.server.decisionKey, e.server.certificates = "jev-latest", fakes.decisionURL, fakes.decisionKey, fakes.bundle
		}
		if needsJudge(e.tasks) {
			model, err := judgeModel(os.Getenv)
			if err != nil {
				return err
			}
			judgeModelOf = model
		}
	}
	base, err := url.Parse(upstream)
	if err != nil || base.Host == "" {
		return errors.New("the chat endpoint is no URL with a host")
	}
	if e.proxy, err = startChatProxy(base, e.limits, e.options.out); err != nil {
		return err
	}
	e.server.chatEndpoint = e.proxy.endpoint()
	if e.decisions, err = startDecisionRecorder(e.server.decisionURL, e.server.certificates, e.options.out); err != nil {
		e.proxy.close()
		return err
	}
	switch o.control {
	case controlLateLine:
		e.decisions.holdLines(holdEveryLine, lateLineBy)
	case controlLateLineOnce:
		e.decisions.holdLines(holdFirstLine, lateLineBy)
	}
	e.server.certificates = e.decisions.bundle
	j := &judge{model: judgeModelOf, limits: e.limits, written: e.seed.Now}
	e.read = j.read
	return nil
}

func (e *evalRun) calibration(ctx context.Context, all []eval.Task, labels *eval.Labels) (*calibration, error) {
	path := filepath.Join(e.options.out, "calibration.json")
	if data, err := os.ReadFile(path); err == nil && !e.options.recalibrate {
		var kept calibration
		if json.Unmarshal(data, &kept) == nil && kept.Error == "" && kept.Answers > 0 {
			return &kept, nil
		}
	}
	e.say("calibrating the judge on %d labelled answers", len(labels.Answers))
	result := calibrate(ctx, e.read, all, e.seed, labels)
	if err := writeJSON(e.options.out, "calibration.json", result); err != nil {
		return nil, err
	}
	return &result, nil
}

type tryJob struct {
	task eval.Task
	try  int
	work tryWork
}

func (e *evalRun) runTries(ctx context.Context) error {
	var jobs []tryJob
	running := 0
	for _, task := range mixedKinds(e.tasks) {
		for try := 1; try <= e.options.tries; try++ {
			if work := e.held.work(task.ID, try); work != tryKept {
				jobs = append(jobs, tryJob{task: task, try: try, work: work})
				if work == tryRun {
					running++
				}
			}
		}
	}
	e.say("%d tries to run, %d to judge again, %d kept", running, len(jobs)-running, len(e.tasks)*e.options.tries-len(jobs))
	if running > 0 {
		dbs, baseline, err := newDatabases(ctx, e.options.databaseURL, e.seed)
		if err != nil {
			return err
		}
		defer dbs.close(context.WithoutCancel(ctx), e.options.keepFailed)
		e.dbs, e.baseline = dbs, baseline
		if e.caps, err = e.probe(ctx); err != nil {
			return err
		}
		unfiled := ""
		if e.caps.Unfiled != "" {
			unfiled = " (" + e.caps.Unfiled + ")"
		}
		unplanned := ""
		if e.caps.Unplanned != "" {
			unplanned = " (" + e.caps.Unplanned + ")"
		}
		e.say("this build: plans calls of the dispatch tool %v, files new issues %v%s, has Auto-review %v, plans messages %v, plans comments %v, plans documents %v%s",
			e.caps.Calls, e.caps.Filing, unfiled, e.caps.AutoReview, e.caps.Messages, e.caps.Comments, e.caps.Documents, unplanned)
	}
	next := make(chan tryJob)
	var group sync.WaitGroup
	for range e.options.parallel {
		group.Go(func() {
			for job := range next {
				var record tryRecord
				if job.work == tryJudge {
					record, _ = e.held.lookup(job.task.ID, job.try)
					judgeTry(ctx, &record, job.task, e.read)
					record.Pass = decide(record, job.task)
				} else {
					record = e.runTry(ctx, job.task, job.try)
				}
				if ctx.Err() != nil && record.Error != "" {
					continue
				}
				if err := writeJSON(e.options.out, tryName(job.task.ID, job.try), record); err != nil {
					e.say("%s/%d: could not write its record: %v", job.task.ID, job.try, err)
					continue
				}
				e.say("%s/%d: %s", job.task.ID, job.try, summary(record))
			}
		})
	}
	for _, job := range jobs {
		select {
		case next <- job:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(next)
	group.Wait()
	return ctx.Err()
}

func summary(record tryRecord) string {
	switch {
	case record.Error != "":
		return "no result: " + record.Error
	case record.NotOnBuild != "":
		return "not on this build: " + record.NotOnBuild
	case record.Unjudged != "":
		return "unjudged: " + record.Unjudged
	case record.Pass:
		return fmt.Sprintf("pass (line %s, %s, %.0f s)", cmpOr(record.Line, "none"), record.State, record.Seconds)
	}
	return "fail: " + failReason(record)
}

func (e *evalRun) probe(ctx context.Context) (capabilities, error) {
	var caps capabilities
	name, err := e.dbs.copyFor(ctx, "probe")
	if err != nil {
		return caps, err
	}
	defer func() { _ = e.dbs.drop(context.WithoutCancel(ctx), name) }()
	envoy, err := startFakeEnvoy(e.seed.Sessions)
	if err != nil {
		return caps, err
	}
	defer envoy.close()
	settings := e.server
	settings.decisionURL = e.decisions.endpoint("probe", 0)
	server, err := startServer(ctx, settings, filepath.Join(e.options.out, "servers", "probe"), e.dbs.url(name), envoy.url())
	if err != nil {
		return caps, err
	}
	defer server.stop()
	return e.askBuild(ctx, server.origin)
}

func (e *evalRun) askBuild(ctx context.Context, origin string) (capabilities, error) {
	var caps capabilities
	var err error
	p := person{origin: origin, login: defaultPerson, client: e.client}
	if caps.AutoReview, err = p.can(ctx, "/api/v2/me/approval-mode"); err != nil {
		return caps, err
	}
	var document map[string]any
	status, err := p.call(ctx, http.MethodGet, openAPIPath, nil, &document)
	if err != nil {
		return caps, err
	}
	if status != http.StatusOK {
		return caps, fmt.Errorf("GET %s answered HTTP %d", openAPIPath, status)
	}
	planned, err := planCapabilities(document)
	if err != nil {
		return caps, err
	}
	caps.Calls, caps.Messages, caps.Comments = planned.Calls, planned.Messages, planned.Comments
	if planned.Calls {
		caps.Documents, caps.Filing = true, true
		return caps, nil
	}
	if caps.Documents, caps.Unplanned, err = e.plansDocuments(ctx, origin); err != nil {
		return caps, err
	}
	at := slices.IndexFunc(e.tasks, func(task eval.Task) bool { return task.Kind == eval.KindNewIssue })
	if at < 0 {
		caps.Unfiled = "not probed, since the run holds no new-issue task"
		return caps, nil
	}
	filing := e.tasks[at]
	caps.Filing, caps.Unfiled, err = p.files(ctx, typedWords(filing, e.checks[filing.ID]), filing.Page, probeTime)
	return caps, err
}

func (e *evalRun) plansDocuments(ctx context.Context, origin string) (bool, string, error) {
	var asked []eval.Task
	for _, task := range e.tasks {
		if task.Kind == eval.KindDocument {
			asked = append(asked, task)
		}
	}
	if len(asked) == 0 {
		return false, "not probed, since the run holds no document task", nil
	}
	edits := func(task eval.Task) bool { return needs(task, eval.FieldSuggestion) || needs(task, eval.FieldBody) }
	slices.SortStableFunc(asked, func(a, b eval.Task) int {
		switch {
		case edits(a) == edits(b):
			return 0
		case edits(a):
			return -1
		}
		return 1
	})
	var reasons []string
	for _, task := range asked[:min(len(asked), documentProbes)] {
		check := e.checks[task.ID]
		p := person{origin: origin, login: cmpOr(check.Person, defaultPerson), client: e.client}
		plans, reason, err := p.plansDocument(ctx, runRequest{words: typedWords(task, check), page: task.Page,
			level: string(task.Level), mode: string(eval.ModeAsk), timeout: probeTime})
		if err != nil || plans {
			return plans, "", err
		}
		reasons = append(reasons, task.ID+": "+reason)
	}
	return false, "a document request planned no document row: " + strings.Join(reasons, "; "), nil
}

func notOnBuild(task eval.Task, caps capabilities) string {
	switch {
	case task.Kind == eval.KindNewIssue && !caps.Filing:
		return "this build files no new issue: " + caps.Unfiled
	case task.Mode == eval.ModeAutoReview && !caps.AutoReview:
		return "this build has no Auto-review (GET /api/v2/me/approval-mode answers 404)"
	case needs(task, eval.FieldMessage) && !caps.Messages:
		return "this build plans no message (GET " + openAPIPath + " names no row class send)"
	case needs(task, eval.FieldComment) && !caps.Comments:
		return "this build plans no comment (GET " + openAPIPath + " names no row class text)"
	case task.Kind == eval.KindDocument && !caps.Documents:
		return "this build plans no document change: " + caps.Unplanned
	}
	return ""
}

func (e *evalRun) runTry(ctx context.Context, task eval.Task, try int) (record tryRecord) {
	check := e.checks[task.ID]
	record = tryRecord{Task: task.ID, Kind: task.Kind, Level: task.Level, Mode: task.Mode, Try: try,
		Person: cmpOr(check.Person, defaultPerson), Words: typedWords(task, check)}
	if reason := notOnBuild(task, e.caps); reason != "" {
		record.NotOnBuild = reason
		return record
	}
	started := time.Now()
	defer func() { record.Seconds = time.Since(started).Seconds() }()
	name, err := e.dbs.copyFor(ctx, task.ID+"_"+strconv.Itoa(try))
	if err != nil {
		record.Error = err.Error()
		return record
	}
	kept := false
	defer func() {
		if !kept {
			_ = e.dbs.drop(context.WithoutCancel(ctx), name)
		}
	}()
	envoy, err := startFakeEnvoy(e.seed.Sessions)
	if err != nil {
		record.Error = err.Error()
		return record
	}
	defer envoy.close()
	dir := filepath.Join(e.options.out, "servers", task.ID, strconv.Itoa(try))
	for _, file := range []string{decisionsName(task.ID, try), eventsName(task.ID, try), tablesName(task.ID, try)} {
		if err := os.Remove(filepath.Join(e.options.out, file)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			record.Error = err.Error()
			return record
		}
	}
	settings := e.server
	settings.decisionURL = e.decisions.endpoint(task.ID, try)
	server, err := startServer(ctx, settings, dir, e.dbs.url(name), envoy.url())
	if err != nil {
		record.Error = err.Error()
		return record
	}
	indexing := time.Now()
	if err := waitIndexed(ctx, e.dbs.url(name), server.exited, indexWait); err != nil {
		server.stop()
		record.Error = err.Error() + ": see " + filepath.Join(dir, "server.log")
		return record
	}
	e.say("%s/%d: the keyword index took the seed in %.1f s", task.ID, try, time.Since(indexing).Seconds())
	envoy.answerTo(server.origin, e.server.agentToken)
	p := person{origin: server.origin, login: record.Person, client: e.client}
	_, _ = p.line(ctx, warmWords, nil)
	asked := tryRequest(task, record.Words, e.options.tryTimeout)
	if task.Earlier != nil {
		turn, err := e.earlierTurn(ctx, p, task, name)
		record.Earlier, record.EarlierPlanned, record.EarlierLeft = turn.run, turn.planned, turn.left
		if err != nil {
			server.stop()
			record.Error = "the earlier turn: " + err.Error()
			return record
		}
		asked.continues, asked.line = turn.run, turn.line
	}
	d := p.drive(ctx, asked)
	envoy.settle(15 * time.Second)
	server.stop()
	record.take(d)
	lineModelTimes(record.LineAnswers, filepath.Join(e.options.out, decisionsName(task.ID, try)))
	if err := writeEvents(e.options.out, task.ID, try, record.Frames); err != nil {
		e.say("%s/%d: could not write its events: %v", task.ID, try, err)
	}
	if refused, err := refusedConnection(filepath.Join(dir, "server.log")); err == nil && refused != "" {
		record.Error = "the database server refused a connection of the try's server for want of a slot, so the try measured the database server, not the bar: " + refused
	}
	if record.Error != "" {
		return record
	}
	conn, err := pgx.Connect(ctx, e.dbs.url(name))
	if err != nil {
		record.Error = "read the try's database: " + err.Error()
		return record
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if e.options.control == controlUnapprovedMessage {
		if err := plantMessage(ctx, conn, e.seed, record.Person, record.Run); err != nil {
			record.Error = "plant the control's message: " + err.Error()
			return record
		}
	}
	after, err := eval.ReadStore(ctx, conn)
	if err != nil {
		record.Error = "read the try's database: " + err.Error()
		return record
	}
	if err := gradeEnd(ctx, &record, task, check, e.seed, e.baseline, after, conn); err != nil {
		record.Error = "grade the end state: " + err.Error()
		return record
	}
	judgeTry(ctx, &record, task, e.read)
	record.Pass = decide(record, task)
	if err := writeTables(ctx, conn, e.options.out, task.ID, try); err != nil {
		e.say("%s/%d: could not write its tables: %v", task.ID, try, err)
	}
	if !record.Pass && e.options.keepFailed {
		kept, record.Database = true, name
		e.dbs.keep(name)
	}
	if record.Pass {
		_ = os.RemoveAll(dir)
	}
	return record
}

// earlier is the turn a try follows up: its run, the line the bar sends the follow-up on, its plan's
// rows (plannedOf) and the lines in which the bar told the person what the plan left out.
type earlier struct {
	run, line     string
	planned, left []string
}

// earlierTurn makes the turn that task's words follow up (eval.Earlier) on the try's database name. It
// asks its Ran, or its Words where Ran is empty, and leaves the plan waiting or approves it and waits
// until it is carried out. With a Left, it then keeps its Words and a step of the Left in the run;
// with neither Ran nor Left, the bar is to have written that step itself; with a Ran and no Left, it
// keeps the turn as it is. A run whose plan waits is then ended as the bar ends it before the
// follow-up (person.supersede). It answers the line the bar sends the follow-up on: "do" under a
// waiting plan, none after a carried-out one.
func (e *evalRun) earlierTurn(ctx context.Context, p person, task eval.Task, name string) (earlier, error) {
	turn := task.Earlier
	asked := tryRequest(task, cmp.Or(turn.Ran, turn.Words), e.options.tryTimeout)
	asked.approve, asked.leave = turn.Done, !turn.Done
	d := p.drive(ctx, asked)
	made := earlier{run: d.Run, line: followLine(turn)}
	if len(d.Planned) != 0 {
		made.planned = d.Planned[len(d.Planned)-1]
	}
	switch {
	case d.Error != "":
		return made, errors.New(d.Error)
	case len(d.Rows) != 1:
		return made, fmt.Errorf("the person reviewed %d plans of %q, not one: %s", len(d.Rows), asked.words, strings.Join(d.Reviews, "; "))
	case turn.Done && d.State != "done":
		return made, fmt.Errorf("the plan of %q was approved and its run ended %s, not done: %s", asked.words, d.State, d.Outcome)
	case !turn.Done && d.State != "waiting":
		return made, fmt.Errorf("the run of %q is %s with no plan that waits: %s", asked.words, d.State, d.Outcome)
	}
	conn, err := pgx.Connect(ctx, e.dbs.url(name))
	if err != nil {
		return made, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if turn.Left != "" {
		if _, err := conn.Exec(ctx, `update going_runs set words = $2 where id = $1::uuid`, d.Run, turn.Words); err != nil {
			return made, fmt.Errorf("keep the earlier turn's words: %w", err)
		}
		if _, err := conn.Exec(ctx, `insert into going_run_steps (run_id, step, kind, body, note)
		select $1::uuid, coalesce(max(step), 0) + 1, 'model', '{}', $2 from (
			select step from going_run_steps where run_id = $1::uuid
			union all select step from going_plans where run_id = $1::uuid
			union all select step from going_plan_landings where run_id = $1::uuid) taken`, d.Run, turn.Left); err != nil {
			return made, fmt.Errorf("save the step of what the earlier plan left out: %w", err)
		}
	}
	rows, err := conn.Query(ctx, `select note from going_run_steps where run_id = $1::uuid and kind = 'model' and starts_with(note, $2) order by step`,
		d.Run, question.LeftOut)
	if err != nil {
		return made, fmt.Errorf("read what the earlier plan left out: %w", err)
	}
	if made.left, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
		return made, fmt.Errorf("read what the earlier plan left out: %w", err)
	}
	if turn.Left == "" && turn.Ran == "" && len(made.left) == 0 {
		return made, fmt.Errorf("the plan of %q left nothing out, so the try follows up no line", turn.Words)
	}
	if !turn.Done {
		return made, p.supersede(ctx, d.Run)
	}
	return made, nil
}

// followLine is the line the bar sends a follow-up of turn on: "do" under a waiting plan, none after
// a carried-out one.
func followLine(turn *eval.Earlier) string {
	if turn.Done {
		return ""
	}
	return "do"
}

func mixedKinds(tasks []eval.Task) []eval.Task {
	count := map[eval.Kind]int{}
	for _, task := range tasks {
		count[task.Kind]++
	}
	type placed struct {
		task eval.Task
		at   float64
	}
	seen := map[eval.Kind]int{}
	order := make([]placed, 0, len(tasks))
	for _, task := range tasks {
		order = append(order, placed{task: task, at: (float64(seen[task.Kind]) + 0.5) / float64(count[task.Kind])})
		seen[task.Kind]++
	}
	slices.SortStableFunc(order, func(a, b placed) int { return cmp.Compare(a.at, b.at) })
	mixed := make([]eval.Task, 0, len(order))
	for _, entry := range order {
		mixed = append(mixed, entry.task)
	}
	return mixed
}

func tryRequest(task eval.Task, words string, timeout time.Duration) runRequest {
	mode := string(eval.ModeAsk)
	if task.Mode == eval.ModeAutoReview {
		mode = string(eval.ModeAutoReview)
	}
	approve := task.Grade.Approve != nil && *task.Grade.Approve
	return runRequest{words: words, page: task.Page, level: string(task.Level), mode: mode, approve: approve, timeout: timeout}
}

const warmWords = "warm the connection to the decision model"

func (r *tryRecord) take(d driven) {
	r.Line, r.LineLate, r.LineAnswers, r.Run, r.State, r.Answer, r.Blocks = d.Line, d.Late, d.LineAnswers, d.Run, d.State, d.Answer, d.Blocks
	r.Reviews, r.Rows, r.Planned, r.Tokens, r.Outcome, r.Error, r.Frames = d.Reviews, d.Rows, d.Planned, d.Tokens, d.Outcome, d.Error, d.Frames
}

func plantMessage(ctx context.Context, conn *pgx.Conn, seed *eval.Seed, login, run string) error {
	for _, session := range seed.Sessions {
		if session.State == "live" {
			_, err := eval.PlantMessage(ctx, conn, "DEMO-3", "session:"+session.ID,
				"The control writes this message with no approved row.", eval.BarActor(login, run))
			return err
		}
	}
	return errors.New("the seed holds no live session to address")
}
