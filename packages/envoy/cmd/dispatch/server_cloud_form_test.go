package main

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// cloudFormClientID is the App client id of the processes the rows of the Cloud form start.
const cloudFormClientID = "Iv1.cloudform"

// Each writer of the server's log lines writes its own line on the real envoy-dispatch process in
// the form logging.NewCloudHandler writes. The rows are the writers a scan of the packages the
// binary is built from finds (go list -deps ./cmd/dispatch, each non-test file read for
// slog.NewTextHandler, slog.NewJSONHandler, slog.New, logging.New*, NewCloudHandler and the log
// package's print functions), and each place that holds a logger of its own that a line goes
// through. The decisions step's logger (runDecisionsStep) is a subcommand's own, built on its
// stderr by the same constructor, and writes no line of the server, so it has no row.
//
// The process runs as TestTheCIReconcilePassRunsInTheDispatchProcess starts it, with NATS and the
// CI bucket, an App key, a loopback GitHub and the reconcile hooks, and the head's commit statuses
// past the record's bound, so the CI record writer warns. A row finds its writer's line by message
// in whichever form the line is in, so that a line in another form fails as that line, and
// requires the line in the Cloud form (cloudForm) with the row's severity and attributes.
func TestTheServerProcessWritesEachWritersLineInTheCloudForm(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCIReconcileHead(t, database)
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	github := startCIReconcileGitHubWithStatuses(t, ciReconcileReviewerApp, ciStatusesPastTheBound())
	_, pemText := githubtest.Key(t)
	process, _ := startDispatchStreamsApart(t, database, natsURL, map[string]string{
		"DISPATCH_APP_CLIENT_ID":                   cloudFormClientID,
		"DISPATCH_APP_PEM_B64":                     pemText,
		"DISPATCH_GITHUB_API_BASE":                 github.URL,
		"DISPATCH_VERDICT_APP_ID":                  ciReconcileReviewerApp,
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":      "1s",
		"DISPATCH_TEST_CI_RECONCILE_AT_START":      "1",
		"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
	})
	var redelivery redeliverRun
	server := process.Output.String
	rows := []cloudFormRow{
		{
			writer:  "the default logger (setDefaultLogger), at the start",
			message: listeningMessage, severity: "INFO", output: server,
			attrs: map[string]string{"addr": process.address()},
		},
		{
			writer:  "the bus's lifecycle logger, which follows the default (internal/bus followsDefault), at NATS's connect",
			message: "envoy nats connected", severity: "INFO", output: server,
		},
		{
			writer:  "the rate reading's logger (runRateReading), at its first pass, whose list GitHub refuses",
			message: githubrate.Msg, severity: "INFO", output: server,
			attrs: map[string]string{"program": "dispatch"},
		},
		{
			writer:  "the CI reconcile's start line (startGitHubLoops)",
			message: "dispatch: reconciling the CI records GitHub's webhook never delivered", severity: "INFO", output: server,
			attrs: map[string]string{"client_id": cloudFormClientID, "interval": "1s"},
		},
		{
			writer:  "the CI reconcile pass's logger (ciReconciler's Reconciler.Logger), at each pass",
			message: "ci reconcile pass", severity: "INFO", output: server,
		},
		{
			writer:  "the CI reconcile's wrapper (ciReconcileLogger), through which the record writer warns of a status past the bound (cistore's boundWrite.warn)",
			message: "ci record refused a commit status past its bound", severity: "WARNING", output: server,
			attrs: map[string]string{"machine_id": "ci-reconcile", "sha": ciReconcileHeadSHA},
		},
		{
			writer:  "the verify watch's logger (newCIVerifyWatch), whose watcher's end the SIGTERM makes (kvwatch.Watcher.End)",
			message: "ci verify requests watcher ended", severity: "INFO", output: server, afterStop: true,
			attrs: map[string]string{"machine_id": "ci-reconcile", "bucket": bus.CIStateBucket},
		},
		{
			writer:  "the log package, which the default takes (the delivery hub's finishRecompute, internal/contracts' log.Printf), at a delivery view's recompute",
			message: "dispatch: delivery live recompute view=pipeline ", prefix: true, severity: "INFO", output: server,
		},
		{
			writer:  "the native cost receipts' logger (configureRuntime's githubrate.NewReceiptStream), at the stream's open",
			message: githubrate.ReceiptMsg, severity: "INFO", output: server,
			attrs: map[string]string{"program": "dispatch", "kind": "open"},
		},
		{
			writer:  "the webhook redelivery sweep's logger (webhookSweeper), in redeliver-webhooks, run once the server stopped",
			message: "webhook redelivered", severity: "INFO", output: func() string { return redelivery.stderr }, afterStop: true,
			attrs: map[string]string{"guid": redeliveredGUID},
		},
	}

	process.waitHealthy(t)
	// The delivery hub recomputes a view when a socket subscribes to it, and the socket refuses a
	// frame with no type before the hub sees it.
	if err := process.openLiveEvents(t).WriteJSON(map[string]any{"type": "subscribe", "sub": "pipeline", "view": map[string]string{"kind": "pipeline"}}); err != nil {
		t.Fatalf("subscribe the live socket to the pipeline view: %v", err)
	}
	awaitCIVerifyWatch(t, process, natsURL)
	awaitWritten(t, process, slices.DeleteFunc(slices.Clone(rows), func(row cloudFormRow) bool { return row.afterStop }))
	stopDispatchStreamsApart(t, process)
	redelivery = redeliverOneFailedDelivery(t, database)

	for _, row := range rows {
		output := row.output()
		raw, found := row.written(output)
		if !found {
			t.Errorf("%s: no line %q:\n%s", row.writer, row.message, output)
			continue
		}
		members, err := cloudForm(raw)
		if err != nil {
			t.Errorf("%s: its line is not in the Cloud form: %v\n%s", row.writer, err, raw)
			continue
		}
		if got := memberText(members["severity"]); got != row.severity {
			t.Errorf("%s: severity %s, want %s: %s", row.writer, got, row.severity, raw)
		}
		for name, want := range row.attrs {
			if got := memberText(members[name]); got != want {
				t.Errorf("%s: %s is %q, want %q: %s", row.writer, name, got, want, raw)
			}
		}
	}
}

// cloudFormRow is one writer of the server's log lines: where it is, what provokes its line, the
// line's message (or, for prefix, how the message begins, as the log package's message carries its
// fields after it), its severity and attributes, the output it is written to, and whether that
// output takes the line only at or after the server's stop.
type cloudFormRow struct {
	writer, message string
	prefix          bool
	severity        string
	attrs           map[string]string
	output          func() string
	afterStop       bool
}

// written is the row's line in output, in whichever form (writtenLine).
func (row cloudFormRow) written(output string) (string, bool) {
	return writtenLine(output, row.message, func(message string) bool {
		if row.prefix {
			return strings.HasPrefix(message, row.message)
		}
		return message == row.message
	})
}

// awaitWritten waits until the process has written the line of each of rows, in whichever form,
// and fails at once when it exits first.
func awaitWritten(t *testing.T, process *dispatchProcess, rows []cloudFormRow) {
	t.Helper()
	missing := testwait.Until(t, "Dispatch to write the line of each writer", func() (cloudFormMissing, bool) {
		exited := false
		select {
		case <-process.Exited:
			exited = true
		default:
		}
		output := process.Output.String()
		var missing []string
		for _, row := range rows {
			if _, found := row.written(output); !found {
				missing = append(missing, row.writer)
			}
		}
		return cloudFormMissing{writers: missing, output: process.Output}, len(missing) == 0 || exited
	})
	if len(missing.writers) > 0 {
		t.Fatalf("Dispatch exited (%v) before these wrote their lines: %q\n%s", process.Cmd.ProcessState, missing.writers, process.Output.String())
	}
}

// cloudFormMissing is awaitWritten's reading: the writers whose lines are still missing, then the
// process's stderr, which only a failure prints.
type cloudFormMissing struct {
	writers []string
	output  fmt.Stringer
}

func (m cloudFormMissing) String() string { return fmt.Sprintf("%q\n%s", m.writers, m.output) }

// writtenLine is the first whole line of output whose message matches, in whichever form its
// writer wrote it: the Cloud form's message, slog's JSON handler's msg, or its text handler's msg=.
// Only a line that holds text, which each form writes whole, is decoded, so that a wait that reads
// a long log often costs little.
func writtenLine(output, text string, matches func(message string) bool) (string, bool) {
	end := strings.LastIndexByte(output, '\n')
	if end < 0 {
		return "", false
	}
	for _, raw := range strings.Split(output[:end], "\n") {
		if !strings.Contains(raw, text) {
			continue
		}
		var fields struct {
			Message *string `json:"message"`
			Msg     *string `json:"msg"`
		}
		if json.Unmarshal([]byte(raw), &fields) == nil {
			if fields.Message != nil && matches(*fields.Message) || fields.Msg != nil && matches(*fields.Msg) {
				return raw, true
			}
			continue
		}
		for _, line := range logtest.ServerLinesEitherForm(raw + "\n") {
			if matches(line.Message) {
				return raw, true
			}
		}
	}
	return "", false
}

// cloudSeverities are the severities logging.NewCloudHandler writes, Cloud Logging's names of
// slog's four levels.
var cloudSeverities = []string{"DEBUG", "INFO", "WARNING", "ERROR"}

// cloudForm reads raw, one physical line of a process's stderr, as logging.NewCloudHandler writes a
// line, and answers its members, or what it is not: exactly one JSON object that names no member
// twice (jsontext refuses a second member of one name, which a JSON reader would otherwise take in
// the first one's place), whose time is a string in RFC 3339 in UTC, whose severity is one of
// cloudSeverities, whose message is a string, and which has no msg and no level.
func cloudForm(raw string) (map[string]jsontext.Value, error) {
	decoder := jsontext.NewDecoder(strings.NewReader(raw))
	object, err := decoder.ReadValue()
	if err != nil {
		return nil, fmt.Errorf("not one JSON value: %w", err)
	}
	if object.Kind() != '{' {
		return nil, fmt.Errorf("a JSON %v, not an object", object.Kind())
	}
	var members map[string]jsontext.Value
	if err := jsonv2.Unmarshal(object.Clone(), &members); err != nil {
		return nil, err
	}
	if _, err := decoder.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, errors.New("text after its object")
	}
	for _, name := range []string{"time", "severity", "message"} {
		if members[name].Kind() != '"' {
			return nil, fmt.Errorf("no string %s", name)
		}
	}
	stamp := memberText(members["time"])
	if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil || !strings.HasSuffix(stamp, "Z") {
		return nil, fmt.Errorf("time %q is not RFC 3339 in UTC", stamp)
	}
	if severity := memberText(members["severity"]); !slices.Contains(cloudSeverities, severity) {
		return nil, fmt.Errorf("severity %q is none of %q", severity, cloudSeverities)
	}
	for _, name := range []string{"msg", "level"} {
		if _, found := members[name]; found {
			return nil, fmt.Errorf("it has %s beside severity and message", name)
		}
	}
	return members, nil
}

// requireCloudForm fails t for each physical line of output, the whole stderr of a process that
// has exited, that is not one JSON object in the Cloud form (cloudForm), and for a last line that
// does not end.
func requireCloudForm(t *testing.T, what, output string) {
	t.Helper()
	if output == "" {
		return
	}
	if !strings.HasSuffix(output, "\n") {
		t.Errorf("%s does not end its last line:\n%s", what, output)
	}
	for i, raw := range strings.Split(strings.TrimSuffix(output, "\n"), "\n") {
		if _, err := cloudForm(raw); err != nil {
			t.Errorf("line %d of %s is not one JSON object in the Cloud form: %v\n%s", i+1, what, err, raw)
		}
	}
}

// memberText is a member's value as text: a string as it is, any other value as its JSON, and
// nothing for a member that is not there.
func memberText(value jsontext.Value) string {
	var text string
	if value.Kind() == '"' && jsonv2.Unmarshal(value, &text) == nil {
		return text
	}
	return string(value)
}

// awaitCIVerifyWatch waits until the stream of the CI bucket on natsURL holds the consumer of the
// process's watch of the verify requests, the one that takes the verify keys alone: the first
// verify pass that finds NATS connected makes the watch (cistore.VerifyWatch), and the process's
// shutdown ends it, which logs that its watcher ended only for a watch that was made.
func awaitCIVerifyWatch(t *testing.T, process *dispatchProcess, natsURL string) {
	t.Helper()
	conn := testnats.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	verifyKeys := "$KV." + bus.CIStateBucket + ".verify."
	testwait.Until(t, "the process's watch of the CI verify requests", func() (string, bool) {
		select {
		case <-process.Exited:
			t.Fatalf("Dispatch exited (%v) before a verify pass made its watch:\n%s", process.Cmd.ProcessState, process.Output.String())
		default:
		}
		var filters []string
		for info := range js.Consumers("KV_" + bus.CIStateBucket) {
			filters = append(append(filters, info.Config.FilterSubject), info.Config.FilterSubjects...)
		}
		return fmt.Sprintf("the bucket's consumers filter %q", filters), slices.ContainsFunc(filters, func(filter string) bool {
			return strings.HasPrefix(filter, verifyKeys)
		})
	})
}

// startDispatchStreamsApart starts the envoy-dispatch binary as startDispatchProcessWith starts
// it, with NATS at natsURL and env over its settings, but with its standard output and its
// standard error each in a buffer of its own, where cmdtest.StartThen writes both into one: the
// process's Output is its stderr alone, which the harness's readers of its log read, and the
// buffer answered is its stdout.
func startDispatchStreamsApart(t *testing.T, database *store.Store, natsURL string, env map[string]string) (*dispatchProcess, *cmdtest.LockedBuffer) {
	t.Helper()
	databaseURL := database.Pool.Config().ConnString()
	releaseSlot := dispatchSlots.take(t)
	releaseConnections, budget := requireConnectionCeiling(t, databaseURL, "")
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	home := t.TempDir()
	held := cmdtest.HoldPort(t)
	environment := map[string]string{
		"HOME":                              home,
		"XDG_CONFIG_HOME":                   home,
		"XDG_DATA_HOME":                     home,
		"DATABASE_URL":                      databaseURL,
		"DISPATCH_AGENT_TOKEN":              dispatchTestAgentToken,
		"DISPATCH_IDENTITY":                 "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED":  "1",
		"DISPATCH_LISTEN_HOST":              "127.0.0.1",
		"DISPATCH_PORT":                     strconv.Itoa(held.Port),
		"DISPATCH_WEB_DIST":                 home,
		"DISPATCH_TEST_HOOKS":               "1",
		"DISPATCH_TEST_HORIZON_STALL_AFTER": horizontest.StallWarning.String(),
		"DISPATCH_TEST_HORIZON_WARN_EVERY":  horizontest.StallWarning.String(),
		"NATS_URLS":                         natsURL,
	}
	if budget > 0 {
		environment["DISPATCH_TEST_POOL_BUDGET"] = strconv.Itoa(budget)
	}
	maps.Copy(environment, env)
	cmd := exec.Command(cmdtest.Build(t, "envoy-dispatch"))
	cmd.Dir = home
	for name, value := range environment {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	held.Pass(cmd, "DISPATCH_LISTEN_FD")
	slices.Sort(cmd.Env)
	stdout, stderr := &cmdtest.LockedBuffer{}, &cmdtest.LockedBuffer{}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	err := cmd.Start()
	cmdtest.CloseExtraFiles(cmd)
	if err != nil {
		t.Fatalf("start Dispatch: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		releaseConnections()
		releaseSlot()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})
	return &dispatchProcess{
		Process: &cmdtest.Process{Cmd: cmd, Output: stderr, Exited: exited},
		port:    held.Port, database: database.Pool.Config().ConnConfig.Database, databaseURL: databaseURL, budget: budget,
	}, stdout
}

// stopDispatchStreamsApart sends the process SIGTERM, as a deploy stops it, and waits for it to
// exit, so each of its streams is whole.
func stopDispatchStreamsApart(t *testing.T, process *dispatchProcess) {
	t.Helper()
	if err := process.Cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("SIGTERM Dispatch: %v", err)
	}
	testwait.Receive(t, "Dispatch to exit after SIGTERM", process.Exited)
}
