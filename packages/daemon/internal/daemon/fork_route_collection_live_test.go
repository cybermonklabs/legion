//go:build e2e

// The fork route's collection proof, dispatch://INFRA-8112's c-api-input, on the rig of
// fork_route_live_test.go, and the independent observations its journals are held to.
//
//   - The collector, scripts/e2e/fork-drill/collect-journals.py, reads the report issue's unit
//     registrations and day journals through `dispatch api`, twice: as the operator, a process of
//     the harness with the scratch Dispatch's address and token file and no other Dispatch
//     setting (collectorEnv), and as the daemon's own controller, whose bash tool runs it at a
//     one-off instruction of its brief (collectAsController). Each collected directory is kept in
//     the evidence as it was written, under collected/operator and collected/controller, for the
//     canonical reader (`ci-reading.py --controller-journals`), and checked against what the
//     harness reads of the scratch Dispatch itself (checkCollected).
//   - The controller's launch is read from its transcript by the model's own tool calls and the
//     tool results that name them (forkToolCalls): a command a prompt, a card or the model's text
//     only quotes is no call.
//   - The harness's own recorded write (credentialWrite) is traced by curl into a FIFO that
//     scripts/e2e/fork-drill/trace-metadata.py reads, which keeps only each exchange's method,
//     route, status, x-github-request-id and x-ratelimit-* headers, so no raw trace byte reaches a
//     regular file; its exchanges are held to the recorder's journal (forkTraceProblems). The
//     harness's recorded read and write are each held to GitHub's own counts, GET /rate_limit
//     before and after, which must name one window: the answer's used count above the first and
//     no more than the second, whatever positive reset its own header names (forkRateBetween).
//     These two units are the harness's, run in the controller pane's environment, and no launch
//     of the controller.
//   - The controller's own `legion gh` and `legion fork-runs` calls write their legion_gh_calls
//     lines to its pane's log (the local runtime gives the shim a pipe as its standard error). The
//     collection row compares, for the launch the harness made last and ended after a quiet wait,
//     every request its journals record through gh with the sum of those lines' counts, REST,
//     GraphQL and other hosts apart (forkComparePhysical): a call with no final line, a count of
//     the guard's, which the journal does not record whole, or a total that differs fails the row.
//     It holds the journals' answers to GitHub's count of the read and write installations at
//     that quiet moment (forkRateAfter), at least one of them.
package daemon

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// forkCollectorScript and forkTraceScript are the collector and the trace sanitizer, under this
// checkout.
const (
	forkCollectorScript = "scripts/e2e/fork-drill/collect-journals.py"
	forkTraceScript     = "scripts/e2e/fork-drill/trace-metadata.py"
)

// forkCollectionRow is the row FORK_ROUTE_ROWS selects the collection proof by, in case
// controller: `FORK_ROUTE_ROWS='^c-api-input$'` drives it alone, after the case's shared setup.
const forkCollectionRow = "c-api-input"

// forkRegistrationName is a unit registration's artifact name, fork-route-unit-<unit>.jsonl.
var forkRegistrationName = regexp.MustCompile(`^fork-route-unit-([A-Za-z0-9][A-Za-z0-9._-]{0,127})\.jsonl$`)

// forkDayName is a day journal's artifact name, fork-route-journal-<YYYY-MM-DD>.jsonl.
var forkDayName = regexp.MustCompile(`^fork-route-journal-(\d{4}-\d\d-\d\d)\.jsonl$`)

// ---- the controller's tool calls ----------------------------------------------------------------

// forkToolCall is one tool call the controller's model made, as its session file records it: the
// call (sessionsToolCall's tool and arguments) with the time of the assistant entry that holds it,
// and the tool result whose toolCallId is the call's id, with that result's text and time and
// whether the tool reported a failure. answered is false for a call no result names.
type forkToolCall struct {
	sessionsCall
	id               string
	jobs             []forkTaskJob
	result           string
	resultAt         time.Time
	answered, failed bool
}

type forkTaskJob struct {
	ID      string `json:"id"`
	JobID   string `json:"jobId"`
	AgentID string `json:"agentId"`
	Type    string `json:"type"`
	Status  string `json:"status"`
}

func (j forkTaskJob) identity() string {
	return cmp.Or(j.ID, j.JobID, j.AgentID)
}

// ran is the call's bash command, and false for a call of any other tool, a call no tool result
// answered and one whose result reports a failure: only a bash call answered with no failure ran
// its command.
func (c forkToolCall) ran() (string, bool) {
	if c.name != "bash" || !c.answered || c.failed {
		return "", false
	}
	command, ok := c.args["command"].(string)
	return command, ok
}

// forkToolCalls is every tool call the assistant entries of body, an Oh My Pi session file, hold,
// in transcript order, each with the result that names its id: sessionsReadTranscript's reading
// of an entry, with the ids that pair a call with its result. Prompts, Envoy cards, the model's
// text and its thinking hold no call.
func forkToolCalls(body []byte) []forkToolCall {
	var calls []forkToolCall
	index := map[string]int{}
	pendingBash := map[string]int{}
	for line := range bytes.Lines(body) {
		var entry struct {
			Type       string          `json:"type"`
			Timestamp  string          `json:"timestamp"`
			CustomType string          `json:"customType"`
			Content    json.RawMessage `json:"content"`
			Details    struct {
				Jobs []forkTaskJob `json:"jobs"`
			} `json:"details"`
			Message *struct {
				Role       string          `json:"role"`
				Content    json.RawMessage `json:"content"`
				ToolCallID string          `json:"toolCallId"`
				IsError    bool            `json:"isError"`
				Details    struct {
					Jobs  []forkTaskJob `json:"jobs"`
					Async *struct {
						State string `json:"state"`
						JobID string `json:"jobId"`
						Type  string `json:"type"`
					} `json:"async"`
				} `json:"details"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		at, _ := time.Parse(time.RFC3339Nano, entry.Timestamp)
		if entry.Type == "custom_message" && entry.CustomType == "async-result" {
			calls = append(calls, forkToolCall{sessionsCall: sessionsCall{name: "async-result", at: at}, jobs: entry.Details.Jobs, answered: true})
			outputs := forkAsyncJobOutputs(sessionsText(entry.Content), entry.Details.Jobs)
			for _, job := range entry.Details.Jobs {
				if job.Type != "bash" {
					continue
				}
				id := job.identity()
				i, ok := pendingBash[id]
				if !ok {
					continue
				}
				delete(pendingBash, id)
				out, hasOut := outputs[id]
				calls[i].answered = true
				calls[i].failed = job.Status != "completed" || !hasOut
				calls[i].result, calls[i].resultAt = out, at
			}
			continue
		}
		if entry.Type != "message" || entry.Message == nil {
			continue
		}
		switch entry.Message.Role {
		case "assistant":
			var parts []struct {
				Type      string          `json:"type"`
				ID        string          `json:"id"`
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			}
			_ = json.Unmarshal(entry.Message.Content, &parts)
			for _, part := range parts {
				if part.Type != "toolCall" || part.ID == "" {
					continue
				}
				call := forkToolCall{sessionsCall: sessionsToolCall(part.Name, part.Arguments)}
				call.id = part.ID
				call.at = at
				index[part.ID] = len(calls)
				calls = append(calls, call)
			}
		case "toolResult":
			i, ok := index[entry.Message.ToolCallID]
			if !ok || calls[i].answered {
				continue
			}
			if async := entry.Message.Details.Async; async != nil && async.Type == "bash" && async.State == "running" && async.JobID != "" && !entry.Message.IsError {
				pendingBash[async.JobID] = i
				continue
			}
			calls[i].answered, calls[i].failed = true, entry.Message.IsError
			calls[i].result, calls[i].resultAt = sessionsText(entry.Message.Content), at
			calls[i].jobs = entry.Message.Details.Jobs
		}
	}
	return calls
}

// forkAsyncJobOutputs extracts each job's rendered output from an async-result custom_message
// (Oh My Pi's prompts/tools/async-result.md), keeping batched job outputs isolated by job id.
func forkAsyncJobOutputs(text string, jobs []forkTaskJob) map[string]string {
	body := strings.TrimSpace(text)
	body = strings.TrimPrefix(body, "<system-notice>")
	body = strings.TrimSuffix(body, "</system-notice>")
	body = strings.TrimPrefix(body, "\n")
	body = strings.TrimSuffix(body, "\n")
	out := map[string]string{}
	if len(jobs) == 0 || body == "" {
		return out
	}
	if len(jobs) == 1 {
		id := jobs[0].identity()
		if id == "" {
			return out
		}
		first, rest, ok := strings.Cut(body, "\n")
		if !ok {
			return out
		}
		prefix := "Background job " + id
		if strings.HasPrefix(first, prefix+" ") || strings.HasPrefix(first, prefix+"(") {
			out[id] = rest
		}
		return out
	}
	lines := strings.Split(body, "\n")
	type section struct {
		id    string
		start int
	}
	var sections []section
	pos := 0
	for _, job := range jobs {
		id := job.identity()
		if id == "" {
			continue
		}
		for i := pos; i < len(lines); i++ {
			if forkAsyncBatchHeader(lines[i], id) {
				sections = append(sections, section{id: id, start: i})
				pos = i + 1
				break
			}
		}
	}
	for i, sec := range sections {
		end := len(lines)
		if i+1 < len(sections) {
			end = sections[i+1].start
		}
		if sec.start+1 <= end {
			out[sec.id] = strings.Join(lines[sec.start+1:end], "\n")
		}
	}
	return out
}

func forkAsyncBatchHeader(line, id string) bool {
	for _, marker := range []string{"--", "──"} {
		prefix := marker + " Job " + id
		suffix := " " + marker
		if !strings.HasSuffix(line, suffix) {
			continue
		}
		if line == prefix+suffix || strings.HasPrefix(line, prefix+" (") && strings.HasSuffix(line, ")"+suffix) {
			return true
		}
	}
	return false
}

// forkCollectorCall requires the exact command given to the controller, not a quoted command.
func forkCollectorCall(calls []forkToolCall, expected string, since time.Time) (forkToolCall, bool) {
	for _, call := range calls {
		command, ok := call.ran()
		if ok && !call.at.Before(since) && command == expected {
			return call, true
		}
	}
	return forkToolCall{}, false
}

// ---- the collection row -------------------------------------------------------------------------

// collectionRow is case controller's collection proof, after its other rows, so it reads every
// unit the run registered.
func (f *forkRoute) collectionRow() {
	f.row(forkCollectionRow, "collection", nil, f.collect)
}

// forkCollected is a collected manifest.json, the fields of the reader's interface and no other.
type forkCollected struct {
	SchemaVersion int                         `json:"schema_version"`
	Repository    string                      `json:"repository"`
	Files         []forkCollectedFile         `json:"files"`
	Registrations []forkCollectedRegistration `json:"registrations"`
}

// forkCollectedFile is one day journal of a collected manifest at its fixed version.
type forkCollectedFile struct {
	Path     string `json:"path"`
	Day      string `json:"day"`
	Artifact string `json:"artifact"`
	Version  int    `json:"version"`
	Digest   string `json:"digest"`
}

// forkCollectedRegistration is one unit registration of a collected manifest, at version 1.
type forkCollectedRegistration struct {
	UnitID      string `json:"unit_id"`
	Path        string `json:"path"`
	Day         string `json:"day"`
	Artifact    string `json:"artifact"`
	Version     int    `json:"version"`
	Digest      string `json:"digest"`
	PublishedAt string `json:"published_at"`
}

// collect runs the collector over the case's window as the operator and as the controller, keeps
// both directories, checks each, and holds the requests the controller's collected journals
// record to its pane's legion_gh_calls lines and to GitHub's own count.
func (f *forkRoute) collect() {
	f.t.Helper()
	start := f.started.UTC().Truncate(time.Second)
	end := time.Now().UTC().Truncate(time.Second)
	window := [2]string{start.Format(time.RFC3339), end.Format(time.RFC3339)}
	if !slices.ContainsFunc(f.reportArtifacts(), func(entry forkArtifact) bool { return forkRegistrationName.MatchString(entry.Name) }) {
		f.fails("fixture-shape-absent", "the report issue %s holds no unit registration, so a collection proves nothing: the case's activation reconcile registers its units first", f.keys.report)
	}
	// Both launches run and are kept first, so a fault one check finds leaves the other's evidence.
	operatorDir := filepath.Join(f.work, "collected-operator-"+strings.ToLower(randomSuffix(f.t)))
	operatorErr := f.collectAsOperator(window, operatorDir)
	controllerDir := filepath.Join(f.cfg.StateDir, "controller", "tmp", "fork-route-collect-"+strings.ToLower(randomSuffix(f.t)))
	measured := f.collectAsController(window, controllerDir)
	if operatorErr != nil {
		f.fails("operator-collection", "the collector as the operator: %v (collected/operator-run.txt)", operatorErr)
	}
	// Each check lists the issue after its collection, so every version the collection read is listed.
	operatorCollection := f.checkCollected("operator", operatorDir, f.reportArtifacts(), end)
	controllerCollection := f.checkCollected("controller", controllerDir, f.reportArtifacts(), end)
	if problems := forkCollectionsDiffer(operatorCollection, controllerCollection); len(problems) > 0 {
		f.fails("contexts-agree", "the controller's collection does not hold what the operator's does: %s", strings.Join(problems, "; "))
	}
	f.note("the operator's and the controller's collections of %s over [%s, %s) each hold %d day files and %d registrations at fixed versions and digests; evidence collected/operator and collected/controller",
		f.keys.report, window[0], window[1], len(controllerCollection.Files), len(controllerCollection.Registrations))
	// The controller's collection is made after the measured launch ended, so it holds every
	// journal that launch published.
	f.controllerCounts(controllerCollection, controllerDir, measured)
}

// reportArtifacts is every document and file of the report issue as the scratch Dispatch lists
// it to the harness, the person.
func (f *forkRoute) reportArtifacts() []forkArtifact {
	f.t.Helper()
	var listed []forkArtifact
	f.dispatchWant(http.MethodGet, "/api/v1/issues/"+f.keys.report+"/artifacts", nil, http.StatusOK, &listed)
	return listed
}

// collectedDir is a path under the evidence's directory of the collection and of the observations
// its journals are held to, collected/<parts>. It makes the path's parent directory, mode 0700, so
// a file or a directory can be written there, and fails the test where it cannot.
func (f *forkRoute) collectedDir(parts ...string) string {
	f.t.Helper()
	path := filepath.Join(append([]string{f.evidence, "collected"}, parts...)...)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatalf("make the evidence's directory %s: %v", filepath.Dir(path), err)
	}
	return path
}

// collectorArgs is the collector's argv over window into out.
func (f *forkRoute) collectorArgs(window [2]string, out string) []string {
	return []string{"python3", filepath.Join(proofCheckoutRoot(f.t), forkCollectorScript),
		"--issue", f.keys.report, "--start", window[0], "--end", window[1], "--output", out}
}

// collectorEnv is the operator's environment for the collector: the harness's own (harnessEnv)
// with no Dispatch, Envoy, broker or agent-host setting of the process that started the run, and
// the scratch Dispatch's address and token file, which every pane is told (rig_live_test.go). So
// its `dispatch api`, finding no host, reads the scratch Dispatch from the environment alone, as
// a job no session runs reads it, and no other Dispatch.
func (f *forkRoute) collectorEnv() []string {
	env := slices.DeleteFunc(f.harnessEnv(), func(pair string) bool {
		key, _, _ := strings.Cut(pair, "=")
		return strings.HasPrefix(key, "DISPATCH_") || strings.HasPrefix(key, "ENVOY_") || strings.HasPrefix(key, "AGENT_SECRETS_") ||
			key == "CLAUDE_CODE_CHILD_SESSION" || key == "CODEX_THREAD_ID"
	})
	return append(env, "DISPATCH_URL="+f.scratch.base, "DISPATCH_TOKEN_FILE="+f.rt.dispatchTokenFile)
}

// collectAsOperator runs the collector as the operator into out, keeps what it wrote and said,
// whatever its end, in the evidence, and answers how it failed, nil where it exited 0.
func (f *forkRoute) collectAsOperator(window [2]string, out string) error {
	f.t.Helper()
	argv := f.collectorArgs(window, out)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = f.collectorEnv()
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	writeProofFile(f.t, f.collectedDir("operator-run.txt"), strings.Join(argv, " ")+"\nerror: "+fmt.Sprint(err)+
		"\n--- standard output\n"+stdout.String()+"--- standard error\n"+stderr.String())
	f.keepCollected("operator", out)
	if err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	f.note("the operator's collector wrote %s:\n%s", out, indentOutput(stdout.String()))
	return nil
}

// keepCollected copies what a collector wrote into out to collected/<context>, byte for byte.
func (f *forkRoute) keepCollected(context, out string) {
	f.t.Helper()
	if info, err := os.Stat(out); err != nil || !info.IsDir() {
		f.t.Logf("the %s's collector left no directory %s to keep (%v)", context, out, err)
		return
	}
	copyDir(f.t, out, f.collectedDir(context))
}

// forkMeasured is the controller's launch whose requests the collection row counts: the pane log
// of the launch running at the row and the log of the one the harness made last, which must be
// one, the moment no request of it can come before (f.launched.after), the moment the harness
// ended it, after a quiet wait with none of its calls running, and GitHub's counts of the read and
// write installations at that quiet moment.
type forkMeasured struct {
	log, made   string
	from, to    time.Time
	read, write map[string]forkRateWindow
}

// collectAsController gives the daemon's controller one fresh turn whose brief ends with the
// collector's command, as readonlyRunTurn gives a read-only fixture: the record `off`, so the
// route acts on nothing, and the brief and record `on` put back after. It holds the controller to
// a bash tool call of its own that ran the command into out and was answered with no failure, and
// to the manifest that call printed. First it writes the record `off`, so no tick starts work of
// the route after it, waits for the controller to be quiet, so every call it started has ended,
// and only then reads GitHub's counts and answers the launch its restart ends (forkMeasured).
func (f *forkRoute) collectAsController(window [2]string, out string) forkMeasured {
	f.t.Helper()
	original, err := os.ReadFile(f.brief)
	if err != nil {
		f.fails("controller-collection", "read the current brief: %v", err)
	}
	defer func() {
		writeProofFile(f.t, f.brief, string(original))
		if f.readEnded == "" {
			f.writeRecord("on")
			_, _, at := f.restartController("the ordinary drill-only scope after the collection turn", true)
			f.awaitQuiet("the ordinary drill-only scope", at, forkTurnBound)
		}
	}()
	if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
		f.fails("controller-collection", "%s exists before the controller's turn (%v)", out, err)
	}
	words := f.collectorArgs(window, out)
	for i, word := range words {
		words[i] = shellprefix.Word(word)
	}
	command := strings.Join(words, " ")
	instructions := "\n\n## The fork-route proof's collection turn (c-api-input)\n\n" +
		"Make no GitHub request during this turn.\n" +
		"The activation record reads `off`, so the fork route acts on nothing.\n" +
		"Run this one command once, with your bash tool, exactly as it is written:\n\n" +
		"    " + command + "\n\n" +
		"It reads the report issue's journal files through `dispatch api` and writes them under " + out + ".\n" +
		"Do not change, move, upload or delete what it writes.\n" +
		"Write nothing to Dispatch about this turn.\n"
	f.writeRecord("off")
	f.awaitQuiet("the controller's turns before the collection", time.Time{}, forkTurnBound)
	measured := forkMeasured{made: f.launched.log, from: f.launched.after, read: f.rateObserved(false), write: f.rateObserved(true)}
	if launch := f.rt.current(f.controller); launch != nil {
		measured.log = launch.log
	}
	writeProofFile(f.t, f.brief, string(original)+instructions)
	measured.to = time.Now()
	_, session, at := f.restartController("the collection turn's controller", true)
	var call forkToolCall
	var found bool
	defer func() {
		f.keepCollected("controller", out)
		record, _ := json.MarshalIndent(map[string]any{
			"session": session, "command": command, "found": found, "called_at": call.at, "answered_at": call.resultAt,
			"failed": call.failed, "result": call.result,
		}, "", "  ")
		writeProofFile(f.t, f.collectedDir("controller-call.json"), string(record)+"\n")
	}()
	f.awaitQuiet("the collection turn", at, forkTurnBound)
	held, _ := f.heldClaim(f.controller)
	f.sessionFiles[held.SessionFile] = true
	body, _ := os.ReadFile(held.SessionFile)
	if call, found = forkCollectorCall(forkToolCalls(body), command, at); !found {
		f.fails("controller-launch", "the controller's session %s holds no bash tool call since %s that ran %s with --output %s and was answered with no failure",
			session, clockAt(at), forkCollectorScript, out)
	}
	manifest, err := os.ReadFile(filepath.Join(out, "manifest.json"))
	if err != nil {
		f.fails("controller-launch", "the controller's collector call left no %s/manifest.json: %v", out, err)
	}
	sum := sha256.Sum256(manifest)
	if !strings.Contains(call.result, "manifest manifest.json sha256:"+hex.EncodeToString(sum[:])) {
		f.fails("controller-launch", "the result of the controller's collector call does not name the manifest it left (sha256 %x): %s", sum, call.result)
	}
	f.note("the controller's session %s ran the collector with its bash tool at %s, answered at %s:\n%s",
		session, clockAt(call.at), clockAt(call.resultAt), indentOutput(call.result))
	return measured
}

// checkCollected holds what a collector wrote into dir to the scratch Dispatch as the harness reads
// it (listed, and each version's bytes read again): each reference names the report issue's
// artifact by its slug at a version Dispatch lists, with the sha256 its metadata gives, which the
// file's bytes have; each registration is version 1, published when Dispatch says version 1 was
// created, and holds its unit's one unit_open record; every registration Dispatch lists from
// before end is there; and each registration's record is its unit's unit_open line in the day
// files, published no later than the unit's first request.
func (f *forkRoute) checkCollected(context, dir string, listed []forkArtifact, end time.Time) forkCollected {
	f.t.Helper()
	assertion := context + "-collection"
	raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		f.fails(assertion, "read %s's manifest.json: %v", dir, err)
	}
	var collected forkCollected
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&collected); err != nil || collected.SchemaVersion != 1 || collected.Repository != forkRepo {
		f.fails(assertion, "%s/manifest.json is no manifest of schema_version 1 of %s with the reader's fields alone (%v)", dir, forkRepo, err)
	}
	byName := map[string]forkArtifact{}
	for _, entry := range listed {
		byName[entry.Name] = entry
	}
	fixed := func(path, artifact string, version int, digest string) ([]byte, string) {
		entry, ok := byName[path]
		if !ok {
			f.fails(assertion, "%s names %s, which the report issue lists no file of", dir, path)
		}
		if artifact != "dispatch://"+f.keys.report+"/artifact/"+entry.Slug {
			f.fails(assertion, "%s's reference %s is not dispatch://%s/artifact/%s", path, artifact, f.keys.report, entry.Slug)
		}
		at := slices.IndexFunc(entry.Versions, func(v forkArtifactVersion) bool { return v.Number == version })
		if at < 0 || entry.Versions[at].SHA256 == nil || "sha256:"+*entry.Versions[at].SHA256 != digest {
			f.fails(assertion, "%s's version %d and digest %s are not a version and sha256 Dispatch's metadata gives: %+v", path, version, digest, entry.Versions)
		}
		data, err := os.ReadFile(filepath.Join(dir, path))
		if err != nil {
			f.fails(assertion, "read the collected %s: %v", path, err)
		}
		if sum := sha256.Sum256(data); "sha256:"+hex.EncodeToString(sum[:]) != digest {
			f.fails(assertion, "the collected %s's bytes do not have the sha256 its manifest entry names", path)
		}
		route := "/api/v1/issues/" + f.keys.report + "/artifacts/" + url.PathEscape(entry.Slug) + "/versions/" + strconv.Itoa(version) + "?download=true"
		if status, fetched := f.dispatch(http.MethodGet, route, nil); status != http.StatusOK || !bytes.Equal(fetched, data) {
			f.fails(assertion, "GET %s = %d, and its bytes are not the collected %s's", route, status, path)
		}
		return data, entry.Versions[at].CreatedAt
	}
	registered := map[string][]byte{}
	published := map[string]time.Time{}
	for _, g := range collected.Registrations {
		if g.Path != "fork-route-unit-"+g.UnitID+".jsonl" || g.Version != 1 {
			f.fails(assertion, "the registration %+v is not version 1 of fork-route-unit-<its unit>.jsonl", g)
		}
		data, created := fixed(g.Path, g.Artifact, g.Version, g.Digest)
		at, err := time.Parse(time.RFC3339Nano, g.PublishedAt)
		was, createdErr := time.Parse(time.RFC3339Nano, created)
		if err != nil || createdErr != nil || !at.Equal(was) {
			f.fails(assertion, "%s's published_at %q is not %q, version 1's created_at as Dispatch gives it", g.Path, g.PublishedAt, created)
		}
		line, rest, _ := strings.Cut(string(data), "\n")
		var record map[string]any
		canonical, canonErr := forkJournalCanonicalLine([]byte(line))
		if rest != "" || !strings.HasSuffix(string(data), "\n") || json.Unmarshal([]byte(line), &record) != nil || canonErr != nil {
			f.fails(assertion, "%s does not hold exactly one record line in the recorder's form (%v)", g.Path, canonErr)
		}
		started := forkJournalTime(fmt.Sprint(record["unit_started_at"]))
		if record["kind"] != "unit_open" || record["unit_id"] != g.UnitID || record["observation_id"] != g.UnitID+"/open" ||
			started.IsZero() || g.Day != started.Format("2006-01-02") {
			f.fails(assertion, "%s's record is not the unit_open of %s started on its day %s: kind %v, unit %v, observation %v, start %v",
				g.Path, g.UnitID, g.Day, record["kind"], record["unit_id"], record["observation_id"], record["unit_started_at"])
		}
		registered[g.UnitID], published[g.UnitID] = canonical, at
	}
	var missing []string
	for _, entry := range listed {
		unit := forkRegistrationName.FindStringSubmatch(entry.Name)
		if unit == nil {
			continue
		}
		at := slices.IndexFunc(entry.Versions, func(v forkArtifactVersion) bool { return v.Number == 1 })
		if at < 0 {
			missing = append(missing, entry.Name+" (Dispatch lists no version 1)")
			continue
		}
		// A registration with no readable created_at is taken as one from before end.
		created, err := time.Parse(time.RFC3339Nano, entry.Versions[at].CreatedAt)
		if _, ok := registered[unit[1]]; !ok && (err != nil || created.Before(end)) {
			missing = append(missing, entry.Name)
		}
	}
	if len(missing) > 0 {
		f.fails(assertion, "%s lacks the registrations Dispatch lists from before %s: %v", dir, clockAt(end), missing)
	}
	var journal []byte
	for _, file := range collected.Files {
		if day := forkDayName.FindStringSubmatch(file.Path); day == nil || day[1] != file.Day {
			f.fails(assertion, "the file %s of day %s is not fork-route-journal-<its day>.jsonl", file.Path, file.Day)
		}
		data, _ := fixed(file.Path, file.Artifact, file.Version, file.Digest)
		journal = append(append(journal, data...), '\n')
	}
	// Each unit's open line in the day files, in its RFC 8785 form, as forkUnits reads a record.
	opens := map[string][]byte{}
	for _, line := range strings.Split(string(journal), "\n") {
		var record struct {
			Kind          string `json:"kind"`
			UnitID        string `json:"unit_id"`
			ObservationID string `json:"observation_id"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.Kind != "unit_open" || record.ObservationID != record.UnitID+"/open" {
			continue
		}
		if canonical, err := forkJournalCanonicalLine([]byte(line)); err == nil {
			if _, seen := opens[record.UnitID]; !seen {
				opens[record.UnitID] = canonical
			}
		}
	}
	units := map[string]forkUnit{}
	for _, unit := range forkUnits(journal) {
		units[unit.id] = unit
	}
	requests := 0
	for unit, canonical := range registered {
		switch open, ok := opens[unit]; {
		case !ok:
			f.fails(assertion, "the collected day files hold no unit_open of %s, which its registration names: the whole unit is missing from them", unit)
		case !bytes.Equal(open, canonical):
			f.fails(assertion, "the registration of %s is not, in its RFC 8785 form, its unit_open record in the day files", unit)
		}
		// Dispatch gives a time to the nanosecond and the journal to the microsecond: a publication
		// is read at its next microsecond, so a time within one is never taken as the earlier.
		at := published[unit]
		if rounded := at.Truncate(time.Microsecond); !rounded.Equal(at) {
			at = rounded.Add(time.Microsecond)
		}
		for _, call := range units[unit].calls {
			requests++
			if !call.started.IsZero() && at.After(call.started) {
				f.fails(assertion, "%s's registration was published at %s, after its request %s at %s",
					unit, at.Format(time.RFC3339Nano), call.seq, call.started.Format(time.RFC3339Nano))
			}
		}
	}
	f.note("the %s's collection %s: %d day files and %d registrations, each at the version and sha256 Dispatch lists; each registration its unit's unit_open line, published before its unit's %d requests",
		context, dir, len(collected.Files), len(collected.Registrations), requests)
	return collected
}

// forkCollectionsDiffer is how later, a collection of the same window made after earlier, fails to
// hold what earlier does: each registration unchanged, and each day at the same version and digest
// or a newer version.
func forkCollectionsDiffer(earlier, later forkCollected) []string {
	// registered holds later's registrations whole, every field, and days later's first file of
	// each day, the one a search of its files in order finds.
	registered := make(map[forkCollectedRegistration]bool, len(later.Registrations))
	for _, g := range later.Registrations {
		registered[g] = true
	}
	days := make(map[string]forkCollectedFile, len(later.Files))
	for _, file := range later.Files {
		if _, seen := days[file.Day]; !seen {
			days[file.Day] = file
		}
	}
	var problems []string
	for _, g := range earlier.Registrations {
		if !registered[g] {
			problems = append(problems, "the registration "+g.Path+" differs or is missing")
		}
	}
	for _, file := range earlier.Files {
		switch now, ok := days[file.Day]; {
		case !ok:
			problems = append(problems, "the day "+file.Day+" is missing")
		case now.Version < file.Version || (now.Version == file.Version && now != file):
			problems = append(problems, fmt.Sprintf("the day %s is version %d, and the earlier collection's is version %d", file.Day, now.Version, file.Version))
		}
	}
	return problems
}

// ---- what the journals are held to ---------------------------------------------------------------

// forkAnswered is one request of a journal unit and its answer as the recorder wrote them, with
// the fields an independent trace or GitHub's own count is held to: the request's client, method,
// host, route and start, and the answer's status, x-github-request-id and x-ratelimit-* values,
// each "" (or no time) where the journal holds none.
type forkAnswered struct {
	unit, seq, client, method, host, route, status, requestID string
	started                                                   time.Time
	rate                                                      map[string]string
	recorded                                                  bool
}

// forkRateFields are the journal's fields of each x-ratelimit-* header an answer carries.
var forkRateFields = map[string]string{
	"x-ratelimit-limit": "rate_limit", "x-ratelimit-remaining": "rate_remaining", "x-ratelimit-used": "rate_used",
	"x-ratelimit-reset": "rate_reset", "x-ratelimit-resource": "rate_resource",
}

// forkAnswers is every request journal records of unit (of every unit where unit is ""), each with
// its answer's fields, in the order of the journal's starts.
func forkAnswers(journal []byte, unit string) []forkAnswered {
	var order []string
	byKey := map[string]*forkAnswered{}
	for line := range bytes.Lines(journal) {
		var record map[string]any
		if json.Unmarshal(line, &record) != nil {
			continue
		}
		text := func(key string) string {
			value, _ := record[key].(string)
			return value
		}
		id, seq := text("unit_id"), text("request_seq")
		if id == "" || seq == "" || (unit != "" && id != unit) {
			continue
		}
		key := id + "/" + seq
		answered := byKey[key]
		if answered == nil {
			answered = &forkAnswered{unit: id, seq: seq, rate: map[string]string{}}
			byKey[key] = answered
		}
		switch text("kind") {
		case "request_start":
			if !answered.recorded {
				order = append(order, key)
			}
			answered.recorded = true
			answered.client, answered.method, answered.host, answered.route = text("client"), text("method"), text("api_host"), text("route")
			answered.started = forkJournalTime(text("request_started_at"))
		case "response":
			answered.status, answered.requestID = text("status"), text("github_request_id")
			for header, field := range forkRateFields {
				answered.rate[header] = text(field)
			}
		}
	}
	answers := make([]forkAnswered, 0, len(order))
	for _, key := range order {
		answers = append(answers, *byKey[key])
	}
	return answers
}

// forkTraceProblems is each way the exchanges trace-metadata.py read of one curl differ from the
// requests its unit's journal records: the proxy's CONNECT aside, as many exchanges as requests,
// each with the request's method, route (its path) and status, and the answer's
// x-github-request-id and x-ratelimit-* headers.
func forkTraceProblems(answers []forkAnswered, exchanges []map[string]any) []string {
	var traced []map[string]any
	for _, exchange := range exchanges {
		if exchange["method"] != "CONNECT" {
			traced = append(traced, exchange)
		}
	}
	var problems []string
	if len(traced) != len(answers) {
		problems = append(problems, fmt.Sprintf("the trace holds %d exchanges with GitHub, and the journal %d requests", len(traced), len(answers)))
	}
	for i := range min(len(traced), len(answers)) {
		exchange, answered := traced[i], answers[i]
		text := func(key string) string {
			value, _ := exchange[key].(string)
			return value
		}
		status := ""
		if code, ok := exchange["status"].(float64); ok {
			status = strconv.Itoa(int(code))
		}
		path, _, _ := strings.Cut(answered.route, "?")
		want := map[string][2]string{"method": {text("method"), answered.method}, "route": {text("route"), path},
			"status": {status, answered.status}, "x-github-request-id": {text("request_id"), answered.requestID}}
		for header := range forkRateFields {
			want[header] = [2]string{text(header), answered.rate[header]}
		}
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if pair := want[name]; pair[0] != pair[1] || pair[1] == "" {
				problems = append(problems, fmt.Sprintf("request %s's %s is %q in the trace and %q in the journal", answered.seq, name, pair[0], pair[1]))
			}
		}
	}
	return problems
}

// forkRateWindow is one resource of GitHub's own count of an installation's requests, as GET
// /rate_limit answers it: a read GitHub counts against nothing.
type forkRateWindow struct {
	Limit     int64 `json:"limit"`
	Used      int64 `json:"used"`
	Remaining int64 `json:"remaining"`
	Reset     int64 `json:"reset"`
}

// forkRateNumbers is an answer's x-ratelimit-used and -reset and its resource, and false where the
// journal records them not as numbers and a resource.
func forkRateNumbers(answered forkAnswered) (used, reset int64, resource string, ok bool) {
	used, usedErr := strconv.ParseInt(answered.rate["x-ratelimit-used"], 10, 64)
	reset, resetErr := strconv.ParseInt(answered.rate["x-ratelimit-reset"], 10, 64)
	resource = answered.rate["x-ratelimit-resource"]
	return used, reset, resource, usedErr == nil && resetErr == nil && resource != ""
}

// forkRateBetween is why an answer's own count cannot lie between GitHub's counts before and after
// its request, "" where it does: both GET /rate_limit reads must name one window of its resource by
// one positive reset (a reset that changed between them fails), and the answer must count more used
// than the first and no more than the second. The answer's x-ratelimit-reset must be positive, and
// is evidence the problems that depend on it name, not the window's identity: a response's
// x-ratelimit-* headers may differ from GET /rate_limit
// (https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#checking-the-status-of-your-rate-limit).
func forkRateBetween(answered forkAnswered, before, after map[string]forkRateWindow) string {
	used, reset, resource, ok := forkRateNumbers(answered)
	if !ok {
		return fmt.Sprintf("request %s's answer records no x-ratelimit-used, -reset and -resource", answered.seq)
	}
	was, wasOK := before[resource]
	now, nowOK := after[resource]
	switch {
	case !wasOK || !nowOK:
		return fmt.Sprintf("GET /rate_limit names no resource %s", resource)
	case was.Reset <= 0 || now.Reset <= 0:
		return fmt.Sprintf("GET /rate_limit's %s window resets at %d before request %s and at %d after it: a reset that is not positive names no window",
			resource, was.Reset, answered.seq, now.Reset)
	case reset <= 0:
		return fmt.Sprintf("request %s's answer names the reset %d of its %s window: a reset that is not positive names no window", answered.seq, reset, resource)
	case was.Reset != now.Reset:
		return fmt.Sprintf("GET /rate_limit's %s window resets at %d before request %s and at %d after it: the window rolled over between them, so no count brackets the request, whose answer names the reset %d",
			resource, was.Reset, answered.seq, now.Reset, reset)
	case used <= was.Used:
		return fmt.Sprintf("request %s's answer counts %d used, no more than GitHub's %d before the request (GET /rate_limit's %s window resets at %d, the answer names %d)",
			answered.seq, used, was.Used, resource, was.Reset, reset)
	case used > now.Used:
		return fmt.Sprintf("request %s's answer counts %d used, more than GitHub's %d after the request (GET /rate_limit's %s window resets at %d, the answer names %d)",
			answered.seq, used, now.Used, resource, now.Reset, reset)
	}
	return ""
}

// forkRateAfter is why an answer's own count exceeds GitHub's count read after it, "" where it does
// not, and checked false where the answer is of another window than that read's.
func forkRateAfter(answered forkAnswered, after map[string]forkRateWindow) (problem string, checked bool) {
	used, reset, resource, ok := forkRateNumbers(answered)
	now, nowOK := after[resource]
	if !ok || !nowOK || reset != now.Reset {
		return "", false
	}
	if used > now.Used {
		return fmt.Sprintf("%s request %s's answer counts %d used of %s, more than GitHub's %d after it", answered.unit, answered.seq, used, resource, now.Used), true
	}
	return "", true
}

// rateObserved is GitHub's own count of the read installation (write false: GITHUB_READ, the
// grant the controller's gh directory of cybermonklabs names) or of the write one (GITHUB_WRITE),
// read with GET /rate_limit, whose answer github-answers.jsonl keeps.
func (f *forkRoute) rateObserved(write bool) map[string]forkRateWindow {
	f.t.Helper()
	var status int
	var body []byte
	if write {
		status, body = f.ghBroker("GITHUB_WRITE", forkRepo, http.MethodGet, "rate_limit", nil)
	} else {
		status, _, body = f.ghDo(http.MethodGet, "rate_limit", nil)
	}
	var answer struct {
		Resources map[string]forkRateWindow `json:"resources"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || len(answer.Resources) == 0 {
		f.fails("server-rate", "GET /rate_limit (write %v) = %d, no list of resources: %s", write, status, body)
	}
	return answer.Resources
}

// holdToRates holds each request of unit in journal to GitHub's counts before and after it, and
// keeps both counts in the evidence as collected/independent/<name>.rate.json.
func (f *forkRoute) holdToRates(name string, journal []byte, unit string, before, after map[string]forkRateWindow) {
	f.t.Helper()
	kept, _ := json.MarshalIndent(map[string]any{"before": before, "after": after}, "", "  ")
	writeProofFile(f.t, f.collectedDir("independent", name+".rate.json"), string(kept)+"\n")
	answers := forkAnswers(journal, unit)
	var problems []string
	for _, answered := range answers {
		if problem := forkRateBetween(answered, before, after); problem != "" {
			problems = append(problems, problem)
		}
	}
	if len(answers) == 0 || len(problems) > 0 {
		f.fails("server-rate", "the unit %s's %d answers against GET /rate_limit before and after: %v", unit, len(answers), problems)
	}
	f.note("each of the unit %s's %d answers counts more of its window than GitHub did before it and no more than after it (%s.rate.json)", unit, len(answers), name)
}

// forkTrace is trace-metadata.py reading one curl's --trace-time --trace-ascii stream from a FIFO
// of its own, in a directory of the harness's, and writing each exchange's allowlisted metadata to
// out: no raw byte of the trace reaches a regular file. done is closed once the sanitizer has
// exited, and err, its exit, is written before.
type forkTrace struct {
	cmd       *exec.Cmd
	fifo, out string
	stderr    bytes.Buffer
	done      chan struct{}
	err       error
}

// startTrace starts the sanitizer and waits for its FIFO, which curl may then be told.
func (f *forkRoute) startTrace() *forkTrace {
	f.t.Helper()
	dir := f.t.TempDir()
	trace := &forkTrace{fifo: filepath.Join(dir, "curl-trace.fifo"), out: filepath.Join(dir, "exchanges.jsonl"), done: make(chan struct{})}
	trace.cmd = exec.Command("python3", filepath.Join(proofCheckoutRoot(f.t), forkTraceScript), "--fifo", trace.fifo, "--output", trace.out)
	trace.cmd.Stderr = &trace.stderr
	if err := trace.cmd.Start(); err != nil {
		f.fails("independent-trace", "start %s: %v", forkTraceScript, err)
	}
	go func() {
		trace.err = trace.cmd.Wait()
		close(trace.done)
	}()
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
		info, err := os.Lstat(trace.fifo)
		return err == nil && info.Mode()&fs.ModeNamedPipe != 0
	}) {
		trace.stop()
		f.fails("independent-trace", "%s made no FIFO %s within 10s: %s", forkTraceScript, trace.fifo, trace.stderr.String())
	}
	return trace
}

// stop ends a sanitizer that still runs, as when no curl opened its FIFO: SIGTERM, on which it
// removes the FIFO, then SIGKILL.
func (trace *forkTrace) stop() {
	select {
	case <-trace.done:
		return
	default:
	}
	_ = trace.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-trace.done:
	case <-time.After(5 * time.Second):
		_ = trace.cmd.Process.Kill()
		<-trace.done
	}
}

// exchanges waits for the sanitizer to read the stream to its end, keeps its output as
// collected/independent/<name>.trace.jsonl, and answers each exchange it wrote.
func (f *forkRoute) exchanges(trace *forkTrace, name string) []map[string]any {
	f.t.Helper()
	select {
	case <-trace.done:
		if trace.err != nil {
			f.fails("independent-trace", "%s: %v\n%s", forkTraceScript, trace.err, trace.stderr.String())
		}
	case <-time.After(30 * time.Second):
		trace.stop()
		f.fails("independent-trace", "%s read no end of curl's trace within 30s of curl's end", forkTraceScript)
	}
	data, err := os.ReadFile(trace.out)
	if err != nil {
		f.fails("independent-trace", "read %s's output: %v", forkTraceScript, err)
	}
	writeProofFile(f.t, f.collectedDir("independent", name+".trace.jsonl"), string(data))
	var exchanges []map[string]any
	for line := range bytes.Lines(data) {
		var exchange map[string]any
		if err := json.Unmarshal(line, &exchange); err != nil {
			f.fails("independent-trace", "%s wrote a line that is no JSON object: %v", forkTraceScript, err)
		}
		exchanges = append(exchanges, exchange)
	}
	return exchanges
}

// forkInvocation is one `legion gh` or `legion fork-runs` process of the controller as its
// legion_gh_calls lines show it, by its pid and start: the sum of its lines' counts, each line
// counting what the process made since the line it wrote before (docs/deployment.md), and whether
// it wrote its final line, and wrote it last.
type forkInvocation struct {
	PID          int    `json:"pid"`
	Started      string `json:"started"`
	Command      string `json:"command"`
	Lines        int    `json:"lines"`
	Final        bool   `json:"final"`
	AfterFinal   bool   `json:"line_after_final"`
	REST         int    `json:"rest"`
	GraphQL      int    `json:"graphql"`
	OtherHosts   int    `json:"other_hosts"`
	GuardREST    int    `json:"guard_rest"`
	GuardGraphQL int    `json:"guard_graphql"`
	Refused      int    `json:"refused"`
}

// forkPhysical is the comparison of the requests a controller launch's journals record through
// gh from From to To with the sum of the launch's legion_gh_calls counts, as the evidence keeps it:
// each call, both totals by kind, why no total can be held to the other (Incomplete), and each
// total that differs (Mismatches). counterLines, which the kept JSON leaves out, is each line of
// the log that names legion_gh_calls and holds a "{", from it on, whole counter line or not.
type forkPhysical struct {
	Log          string            `json:"log"`
	From         time.Time         `json:"from"`
	To           time.Time         `json:"to"`
	Invocations  []*forkInvocation `json:"invocations"`
	Counted      map[string]int    `json:"counted"`
	Journaled    map[string]int    `json:"journaled"`
	Incomplete   []string          `json:"incomplete"`
	Mismatches   []string          `json:"mismatches"`
	counterLines []string
}

// forkPhysicalKinds are the kinds of request whose totals the comparison holds equal: REST and
// GraphQL requests of api.github.com, and requests of another host, each as the relay journals it
// and as `legion gh` counts it (gh_calls.go, observe).
var forkPhysicalKinds = []string{"rest", "graphql", "other_hosts"}

// forkComparePhysical compares the requests answers record through gh (client gh) started from
// from to to with the legion_gh_calls lines log holds. A call whose final line is missing or is not
// its last, a line that is no whole counter line, and any request of the leak guard, which the
// journal records only where it goes through the relay, leave the totals incomplete, and so does a
// window in which the journal records no request through gh: nothing is then compared.
func forkComparePhysical(log []byte, answers []forkAnswered, from, to time.Time) forkPhysical {
	physical := forkPhysical{
		From:      from,
		To:        to,
		Counted:   map[string]int{"rest": 0, "graphql": 0, "other_hosts": 0, "guard_rest": 0, "guard_graphql": 0, "refused": 0},
		Journaled: map[string]int{"rest": 0, "graphql": 0, "other_hosts": 0, "curl": 0},
	}
	byKey := map[string]*forkInvocation{}
	for line := range strings.Lines(string(log)) {
		if !strings.Contains(line, `"msg":"legion_gh_calls"`) {
			continue
		}
		var counted struct {
			PID            int    `json:"pid"`
			Started        string `json:"started"`
			Final          bool   `json:"final"`
			Command        string `json:"command"`
			VisibilityRead bool   `json:"visibility_read"`
			REST           int    `json:"rest"`
			GraphQL        int    `json:"graphql"`
			OtherHosts     int    `json:"other_hosts"`
			Refused        int    `json:"refused"`
			GuardREST      int    `json:"guard_rest"`
			GuardGraphQL   int    `json:"guard_graphql"`
		}
		// counter is the line from its "{" on, "" for a line that holds none.
		counter := ""
		if start := strings.Index(line, "{"); start >= 0 {
			counter = strings.TrimSpace(line[start:])
			physical.counterLines = append(physical.counterLines, counter)
		}
		if counter == "" || json.Unmarshal([]byte(counter), &counted) != nil || counted.PID <= 0 || counted.Started == "" {
			physical.Incomplete = append(physical.Incomplete, "a legion_gh_calls line that is no whole counter line: "+strings.TrimSpace(line))
			continue
		}
		key := strconv.Itoa(counted.PID) + " " + counted.Started
		call := byKey[key]
		if call == nil {
			call = &forkInvocation{PID: counted.PID, Started: counted.Started, Command: counted.Command}
			byKey[key] = call
			physical.Invocations = append(physical.Invocations, call)
		}
		call.AfterFinal = call.AfterFinal || call.Final
		call.Lines++
		call.Final = call.Final || counted.Final
		rest, graphql, guardREST, guardGraphQL := counted.REST, counted.GraphQL, counted.GuardREST, counted.GuardGraphQL
		if counted.VisibilityRead {
			// The guard's own visibility read, in a process of its own: each of its requests is the guard's.
			guardREST, guardGraphQL, rest, graphql = guardREST+rest, guardGraphQL+graphql, 0, 0
		}
		call.REST, call.GraphQL, call.OtherHosts = call.REST+rest, call.GraphQL+graphql, call.OtherHosts+counted.OtherHosts
		call.GuardREST, call.GuardGraphQL, call.Refused = call.GuardREST+guardREST, call.GuardGraphQL+guardGraphQL, call.Refused+counted.Refused
	}
	for _, call := range physical.Invocations {
		switch {
		case !call.Final:
			physical.Incomplete = append(physical.Incomplete, fmt.Sprintf("the call %d started %s (%s) wrote no final line, so its counts are not whole", call.PID, call.Started, call.Command))
		case call.AfterFinal:
			physical.Incomplete = append(physical.Incomplete, fmt.Sprintf("the call %d started %s (%s) wrote a line after its final one", call.PID, call.Started, call.Command))
		}
		physical.Counted["rest"] += call.REST
		physical.Counted["graphql"] += call.GraphQL
		physical.Counted["other_hosts"] += call.OtherHosts
		physical.Counted["guard_rest"] += call.GuardREST
		physical.Counted["guard_graphql"] += call.GuardGraphQL
		physical.Counted["refused"] += call.Refused
	}
	if guard := physical.Counted["guard_rest"] + physical.Counted["guard_graphql"]; guard > 0 {
		physical.Incomplete = append(physical.Incomplete, fmt.Sprintf("the calls made %d requests of the leak guard, which the journal records only where they go through the relay, so no total of them can be held to the journal", guard))
	}
	for _, answered := range answers {
		if answered.started.IsZero() {
			physical.Incomplete = append(physical.Incomplete, fmt.Sprintf("the journal's request %s/%s has no start time, so no window can hold or leave it", answered.unit, answered.seq))
			continue
		}
		if answered.started.Before(from) || !answered.started.Before(to) {
			continue
		}
		path, _, _ := strings.Cut(answered.route, "?")
		switch {
		case answered.client == "curl":
			physical.Journaled["curl"]++ // `legion gh-journal curl` writes no legion_gh_calls line
		case answered.client != "gh":
			physical.Incomplete = append(physical.Incomplete, fmt.Sprintf("the journal's request %s/%s names the client %q, which neither counter writes", answered.unit, answered.seq, answered.client))
		case !strings.EqualFold(answered.host, "api.github.com"):
			physical.Journaled["other_hosts"]++
		case path == "/graphql":
			physical.Journaled["graphql"]++
		default:
			physical.Journaled["rest"]++
		}
	}
	if physical.Journaled["rest"]+physical.Journaled["graphql"]+physical.Journaled["other_hosts"] == 0 {
		physical.Incomplete = append(physical.Incomplete, fmt.Sprintf("the journal records no request through gh from %s to %s, so nothing is compared",
			from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano)))
	}
	for _, kind := range forkPhysicalKinds {
		if physical.Counted[kind] != physical.Journaled[kind] {
			physical.Mismatches = append(physical.Mismatches, fmt.Sprintf("%s: the journal records %d requests through gh from %s to %s, and the launch's legion_gh_calls lines count %d",
				kind, physical.Journaled[kind], from.UTC().Format(time.RFC3339Nano), to.UTC().Format(time.RFC3339Nano), physical.Counted[kind]))
		}
	}
	return physical
}

// controllerCounts holds the requests the controller's journals, as collected into dir, record of
// the measured launch through gh to the sum of that launch's legion_gh_calls counts
// (forkComparePhysical), and each journaled answer from before the quiet moment to GitHub's count
// of its installation then (forkRateAfter), at least one of them. The counter and the journal share
// the relay, so GitHub's count is the one observation of the controller's requests that nothing of
// the controller writes. The launch's counter lines, both totals and every reason no total holds
// are kept in collected/independent before any of them fails the row.
func (f *forkRoute) controllerCounts(collected forkCollected, dir string, measured forkMeasured) {
	f.t.Helper()
	var journal []byte
	for _, file := range collected.Files {
		data, err := os.ReadFile(filepath.Join(dir, file.Path))
		if err != nil {
			f.fails("physical-count", "read the collected %s: %v", file.Path, err)
		}
		journal = append(append(journal, data...), '\n')
	}
	answers := forkAnswers(journal, "")
	var log []byte
	var reasons []string
	switch {
	case measured.log == "":
		reasons = append(reasons, "the controller had no launch at the quiet moment before the collection")
	case measured.log != measured.made:
		reasons = append(reasons, fmt.Sprintf("the controller's launch at the collection logs to %s, and the launch the harness made last to %s: the daemon relaunched it, so its requests cannot be told from the earlier launch's",
			measured.log, measured.made))
	default:
		var err error
		if log, err = os.ReadFile(measured.log); err != nil {
			reasons = append(reasons, "read the measured launch's pane log: "+err.Error())
		}
	}
	if measured.from.IsZero() {
		reasons = append(reasons, "no moment is known from which the launch's requests are its own")
	}
	physical := forkComparePhysical(log, answers, measured.from, measured.to)
	physical.Log = measured.log
	physical.Incomplete = append(reasons, physical.Incomplete...)
	writeProofFile(f.t, f.collectedDir("independent", "controller-gh-calls.jsonl"), strings.Join(physical.counterLines, "\n")+"\n")
	var problems []string
	checked := 0
	for _, answered := range answers {
		if answered.started.IsZero() || !answered.started.Before(measured.to) {
			continue
		}
		after := measured.read
		if answered.client == "curl" {
			after = measured.write
		} else if strings.HasPrefix(strings.ToLower(answered.route), "/repos/"+strings.ToLower(f.headRepo)+"/") {
			continue // read under the fork's own grant, whose count this read does not hold
		}
		problem, ok := forkRateAfter(answered, after)
		if ok {
			checked++
		}
		if problem != "" {
			problems = append(problems, problem)
		}
	}
	kept, _ := json.MarshalIndent(map[string]any{"physical": physical, "rate": map[string]any{
		"observed_at": measured.to, "read": measured.read, "write": measured.write, "checked": checked, "problems": problems,
	}}, "", "  ")
	writeProofFile(f.t, f.collectedDir("independent", "controller-counts.json"), string(kept)+"\n")
	f.note("the measured launch (%s) from %s to %s: its %d calls count %v, and its journals record %v through gh; GitHub's count at the quiet moment checked %d answers",
		measured.log, clockAt(measured.from), clockAt(measured.to), len(physical.Invocations), physical.Counted, physical.Journaled, checked)
	if len(physical.Incomplete) > 0 {
		f.fails("physical-count", "the controller's legion_gh_calls lines and journals give no whole count, so they prove no total (collected/independent/controller-counts.json): %s",
			strings.Join(physical.Incomplete, "; "))
	}
	if len(physical.Mismatches) > 0 {
		f.fails("physical-count", "the controller's journals and its legion_gh_calls lines disagree (collected/independent/controller-counts.json): %s", strings.Join(physical.Mismatches, "; "))
	}
	if checked == 0 {
		f.fails("server-rate", "no journaled answer of the controller from before %s is of the window of GitHub's count then, so GitHub's count checked none", clockAt(measured.to))
	}
	if len(problems) > 0 {
		f.fails("server-rate", "the controller's journaled answers against GitHub's count at the quiet moment: %v", problems)
	}
}

// ---- behaviour --------------------------------------------------------------------------------

// A launch, a `legion fork-runs` and its answer are read only from a bash tool call the model made
// and the result that names it: the same command quoted in a prompt, an Envoy card or the model's
// text is none, a call no result answered or one that failed did not run, and a result of another
// call answers nothing of this one.
func TestForkRouteToolEvidenceIsTheModelsOwnCall(t *testing.T) {
	t.Parallel()
	out := "/state/controller/tmp/fork-route-collect-x"
	collector := "python3 /checkout/" + forkCollectorScript + " --issue ACME-1 --start 2026-12-07T00:00:00Z --end 2026-12-07T01:00:00Z --output " + out
	head := strings.Repeat("a", 40)
	runs := "LEGION_GH_JOURNAL_UNIT=u legion fork-runs --repo cybermonklabs/legion --head " + head + " --until 2026-12-07T01:00:00Z"
	// Each call has an id of its own, so no result is paired with a call by an id another call shares.
	toolCall := func(id, name string, args map[string]any) map[string]any {
		return map[string]any{"type": "message", "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "toolCall", "id": id, "name": name, "arguments": args},
		}}}
	}
	call := func(id, command string) map[string]any {
		return toolCall(id, "bash", map[string]any{"command": command})
	}
	result := func(id, text string, failed bool) map[string]any {
		return map[string]any{"type": "message", "message": map[string]any{"role": "toolResult", "toolCallId": id, "toolName": "bash",
			"isError": failed, "content": []any{map[string]any{"type": "text", "text": text}}}}
	}
	echoes := []map[string]any{
		{"type": "message", "message": map[string]any{"role": "user", "content": collector + "\n" + runs}},
		sessionsFixtureCard(collector + "\n" + runs),
		{"type": "message", "message": map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "text", "text": "I will run " + collector + " and " + runs}}}},
		toolCall("toolu_read", "read", map[string]any{"path": out + "/" + runs}),
		result("toolu_none", `{"result":"time"}`+"\nmanifest manifest.json sha256:00", false),
	}
	for _, tc := range []struct {
		name               string
		entries            []map[string]any
		launched, answered bool
		runs               int
	}{
		{"quoted only", echoes, false, false, 0},
		{"quoted bash command", append(slices.Clone(echoes), call("toolu_collector", "echo '"+collector+"'"), result("toolu_collector", collector, false)), false, false, 0},
		{"real calls answered", append(slices.Clone(echoes), call("toolu_collector", collector), result("toolu_collector", "manifest manifest.json sha256:00", false),
			call("toolu_runs", runs), result("toolu_runs", `{"result":"time","requests":"3"}`, false)), true, true, 1},
		{"calls no result answered", append(slices.Clone(echoes), call("toolu_collector", collector), call("toolu_runs", runs)), false, false, 0},
		{"a failed launch", append(slices.Clone(echoes), call("toolu_collector", collector), result("toolu_collector", "exit 1", true)), false, false, 0},
		{"a failed fork-runs whose result reads time", append(slices.Clone(echoes), call("toolu_runs", runs),
			result("toolu_runs", `exit 1: an example answer {"result":"time"}`, true)), false, false, 0},
		{"a result of another call", append(slices.Clone(echoes), call("toolu_echo", "echo '\"result\":\"time\"'"), call("toolu_runs", runs),
			result("toolu_echo", `"result":"time"`, false), result("toolu_runs", `{"result":"complete"}`, false)), false, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := forkToolCalls(sessionsFixture(t, tc.entries...))
			if _, launched := forkCollectorCall(calls, collector, time.Time{}); launched != tc.launched {
				t.Errorf("forkCollectorCall = %v, want %v", launched, tc.launched)
			}
			if answered := forkRunsAnswered(calls, forkResultTime); answered != tc.answered {
				t.Errorf("forkRunsAnswered(time) = %v, want %v", answered, tc.answered)
			}
			if got := forkRunsCalls(calls, head, time.Time{}); len(got) != tc.runs {
				t.Errorf("forkRunsCalls = %+v, want %d", got, tc.runs)
			}
		})
	}
}

// The journal of a traced curl is held to its trace exchange by exchange, the proxy's CONNECT
// aside: a missing or an extra exchange, or one whose request id, status or rate header differs,
// is a difference; and an answer's own count must lie between GitHub's counts before and after it,
// above the first and no more than the second, whatever positive reset its own header names, and
// both counts must be of one window a positive reset names: counts of a window that rolled over
// between them bracket nothing.
func TestForkRouteIndependentObservationsHoldTheJournal(t *testing.T) {
	t.Parallel()
	journal := []byte(`{"kind":"unit_open","unit_id":"w","observation_id":"w/open"}
{"kind":"request_start","unit_id":"w","observation_id":"w/1/start","request_seq":"1","client":"curl","method":"POST","route":"/repos/o/r/issues/1/comments"}
{"kind":"response","unit_id":"w","observation_id":"w/1/response","request_seq":"1","status":"201","github_request_id":"A:B","rate_limit":"5000","rate_remaining":"4990","rate_used":"10","rate_reset":"1800000000","rate_resource":"core"}
`)
	exchange := map[string]any{"method": "POST", "route": "/repos/o/r/issues/1/comments", "status": float64(201), "request_id": "A:B",
		"x-ratelimit-limit": "5000", "x-ratelimit-remaining": "4990", "x-ratelimit-used": "10", "x-ratelimit-reset": "1800000000", "x-ratelimit-resource": "core"}
	connect := map[string]any{"method": "CONNECT", "route": "api.github.com:443", "status": float64(200)}
	changed := func(key string, value any) map[string]any {
		copied := maps.Clone(exchange)
		copied[key] = value
		return copied
	}
	answers := forkAnswers(journal, "w")
	for _, tc := range []struct {
		name      string
		exchanges []map[string]any
		want      string
	}{
		{"the same exchange behind a proxy", []map[string]any{connect, exchange}, ""},
		{"no exchange", []map[string]any{connect}, "0 exchanges"},
		{"an exchange more", []map[string]any{connect, exchange, exchange}, "2 exchanges"},
		{"another request id", []map[string]any{changed("request_id", "C:D")}, "x-github-request-id"},
		{"another status", []map[string]any{changed("status", float64(500))}, "status"},
		{"another count", []map[string]any{changed("x-ratelimit-used", "11")}, "x-ratelimit-used"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			problems := strings.Join(forkTraceProblems(answers, tc.exchanges), "; ")
			if (tc.want == "") != (problems == "") || !strings.Contains(problems, tc.want) {
				t.Errorf("forkTraceProblems = %q, want %q", problems, tc.want)
			}
		})
	}
	// window is GET /rate_limit's count of the core resource: used requests of the window that
	// resets at reset.
	window := func(used, reset int64) map[string]forkRateWindow {
		return map[string]forkRateWindow{"core": {Limit: 5000, Used: used, Remaining: 5000 - used, Reset: reset}}
	}
	// labelled is the journal's answer with used and reset in place of its x-ratelimit-used and
	// -reset.
	labelled := func(used, reset string) forkAnswered {
		answered := answers[0]
		answered.rate = maps.Clone(answered.rate)
		answered.rate["x-ratelimit-used"], answered.rate["x-ratelimit-reset"] = used, reset
		return answered
	}
	// GitHub can give one window two resets: GET /rate_limit says it resets at body, and an ordinary
	// answer's x-ratelimit-reset a second before. The read and the write below are such answers,
	// each between two counts of that window; next is the window after it.
	const reset, body, next int64 = 1800000000, 1796693018, 1796696618
	for _, tc := range []struct {
		name          string
		answered      forkAnswered
		before, after map[string]forkRateWindow
		problem       bool
		resets        []int64 // each reset the problem must name
	}{
		{"between", answers[0], window(9, reset), window(12, reset), false, nil},
		{"no more than before", answers[0], window(10, reset), window(12, reset), true, nil},
		{"more than after", answers[0], window(8, reset), window(9, reset), true, nil},
		{"an answer with no numeric used count", labelled("not-a-number", "1800000000"), window(9, reset), window(12, reset), true, nil},
		{"no resource before the request", answers[0], map[string]forkRateWindow{}, window(12, reset), true, nil},
		{"a read between counts of the window its header labels a second early", labelled("2539", "1796693017"), window(2538, body), window(2539, body), false, nil},
		{"a write between counts of the window its header labels a second early", labelled("2543", "1796693017"), window(2541, body), window(2544, body), false, nil},
		{"no more than before under another label", labelled("2541", "1796693017"), window(2541, body), window(2544, body), true, nil},
		{"more than after under another label", labelled("2545", "1796693017"), window(2541, body), window(2544, body), true, nil},
		{"a window that rolled over between the counts", labelled("1", "1796696618"), window(2544, body), window(2, next), true, []int64{body, next}},
		// The counts alone would hold this answer, so only the rollover fails it; its header names
		// neither window's reset, so a problem naming both took them from GitHub's two reads.
		{"a rollover the counts alone would hold", labelled("6", "1796696617"), window(5, body), window(7, next), true, []int64{body, next}},
		// A reset that is not positive, as GET /rate_limit's decodes where it names none, names no
		// window, though the counts fit.
		{"GitHub's counts with no reset before or after", answers[0], window(9, 0), window(12, 0), true, nil},
		{"an answer whose reset is not positive", labelled("10", "0"), window(9, reset), window(12, reset), true, nil},
	} {
		t.Run("rate "+tc.name, func(t *testing.T) {
			problem := forkRateBetween(tc.answered, tc.before, tc.after)
			if (problem != "") != tc.problem {
				t.Errorf("forkRateBetween = %q, want a problem %v", problem, tc.problem)
			}
			for _, named := range tc.resets {
				if !strings.Contains(problem, strconv.FormatInt(named, 10)) {
					t.Errorf("forkRateBetween = %q, which names no reset %d", problem, named)
				}
			}
		})
	}
	if problem, checked := forkRateAfter(answers[0], window(9, reset)); !checked || problem == "" {
		t.Errorf("forkRateAfter over a later count below the answer's = %q, %v; want a problem", problem, checked)
	}
	if _, checked := forkRateAfter(answers[0], map[string]forkRateWindow{"core": {Used: 1, Reset: 1}}); checked {
		t.Error("forkRateAfter held an answer to another window's count")
	}
}

// The requests a launch's journals record through gh in its window are held to the sum of its
// legion_gh_calls counts, REST, GraphQL and other hosts apart: totals that agree pass, a request on
// one side alone is a difference of its kind, and a call with no final line or a line after it, a
// line that is no counter line, a request of the leak guard and a window with no journaled request
// leave the totals incomplete rather than proven. A request before the window, and one of curl,
// are not compared.
func TestForkRoutePhysicalCountHoldsTheJournal(t *testing.T) {
	t.Parallel()
	from, to := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC), time.Date(2026, 12, 7, 2, 0, 0, 0, time.UTC)
	start := func(unit, seq, client, host, route, at string) string {
		return `{"kind":"request_start","unit_id":"` + unit + `","request_seq":"` + seq + `","client":"` + client + `","method":"GET","api_host":"` + host +
			`","route":"` + route + `","request_started_at":"` + at + `"}` + "\n"
	}
	journal := start("u", "1", "gh", "api.github.com", "/repos/o/r/pulls/1", "2026-12-07T01:00:01.000000Z") +
		start("u", "2", "gh", "api.github.com", "/graphql", "2026-12-07T01:00:02.000000Z") +
		start("u", "3", "gh", "api.github.com", "/repos/o/r/actions/runs?head_sha&per_page", "2026-12-07T01:00:03.000000Z") +
		start("u", "4", "curl", "api.github.com", "/repos/o/r/issues/1/comments", "2026-12-07T01:00:04.000000Z") +
		start("old", "1", "gh", "api.github.com", "/repos/o/r", "2026-12-07T00:59:59.000000Z")
	line := func(pid int, started string, final bool, rest, graphql int, extra string) string {
		return fmt.Sprintf(`{"msg":"legion_gh_calls","pid":%d,"started":%q,"final":%v,"command":"api","rest":%d,"graphql":%d%s}`+"\n",
			pid, started, final, rest, graphql, extra)
	}
	whole := "worker-shim: connected\n" + line(10, "2026-12-07T01:00:00.5Z", false, 1, 0, "") + line(10, "2026-12-07T01:00:00.5Z", true, 0, 1, "") +
		line(11, "2026-12-07T01:00:02.5Z", true, 1, 0, "")
	for _, tc := range []struct {
		name, journal, log, incomplete, differs string
	}{
		{"totals that agree", journal, whole, "", ""},
		{"a journaled request no line counts", journal + start("u", "5", "gh", "api.github.com", "/repos/o/r", "2026-12-07T01:10:00.000000Z"), whole, "", "rest: the journal records 3"},
		{"a counted request the journal lacks", journal, whole + line(12, "2026-12-07T01:20:00Z", true, 0, 1, ""), "", "graphql: the journal records 1"},
		{"another host's request", journal + start("u", "5", "gh", "uploads.github.com", "/x", "2026-12-07T01:10:00.000000Z"), whole, "", "other_hosts"},
		{"no counter line at all", journal, "", "", "rest: the journal records 2"},
		{"a call with no final line", journal, line(10, "2026-12-07T01:00:00.5Z", false, 1, 1, "") + line(11, "2026-12-07T01:00:02.5Z", true, 1, 0, ""), "wrote no final line", ""},
		{"a line after the final one", journal, whole + line(11, "2026-12-07T01:00:02.5Z", false, 0, 0, ""), "a line after its final one", ""},
		{"a damaged counter line", journal, whole + `{"msg":"legion_gh_calls","pid":` + "\n", "no whole counter line", ""},
		{"the guard's requests", journal, whole + line(13, "2026-12-07T01:30:00Z", true, 0, 0, `,"guard_rest":1`), "leak guard", ""},
		{"the guard's own visibility read", journal, whole + line(14, "2026-12-07T01:31:00Z", true, 1, 0, `,"visibility_read":true`), "leak guard", ""},
		{"no journaled request in the window", start("old", "1", "gh", "api.github.com", "/repos/o/r", "2026-12-07T00:59:59.000000Z"), "", "nothing is compared", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			physical := forkComparePhysical([]byte(tc.log), forkAnswers([]byte(tc.journal), ""), from, to)
			incomplete, differs := strings.Join(physical.Incomplete, "; "), strings.Join(physical.Mismatches, "; ")
			if (tc.incomplete == "") != (incomplete == "") || !strings.Contains(incomplete, tc.incomplete) {
				t.Errorf("incomplete = %q, want %q", incomplete, tc.incomplete)
			}
			if (tc.differs == "") != (differs == "") || !strings.Contains(differs, tc.differs) {
				t.Errorf("mismatches = %q, want %q", differs, tc.differs)
			}
		})
	}
	if physical := forkComparePhysical([]byte(whole), forkAnswers([]byte(journal), ""), from, to); physical.Journaled["curl"] != 1 || physical.Counted["rest"] != 2 || physical.Counted["graphql"] != 1 {
		t.Errorf("the totals that agree are kept as %v counted and %v journaled, want rest 2, graphql 1 and one curl request", physical.Counted, physical.Journaled)
	}
}

// list_finding is outside a unit's signed observation array, after its close in the day file.
func (f *forkRoute) requireListFinding(unit, list string, total, cap, pages int) {
	found := false
	for _, artifact := range f.reportArtifacts() {
		if !forkDayName.MatchString(artifact.Name) {
			continue
		}
		version := 0
		for _, v := range artifact.Versions {
			version = max(version, v.Number)
		}
		status, body := f.dispatch(http.MethodGet, "/api/v1/issues/"+f.keys.report+"/artifacts/"+url.PathEscape(artifact.Slug)+"/versions/"+strconv.Itoa(version)+"?download=true", nil)
		if status != http.StatusOK {
			f.fails("list-finding", "could not read the published day file")
		}
		for line := range bytes.Lines(body) {
			var record struct {
				Finding map[string]string `json:"list_finding"`
			}
			if json.Unmarshal(line, &record) != nil || record.Finding == nil {
				continue
			}
			fields := record.Finding
			if fields["unit"] == unit && fields["list"] == list && fields["total_count"] == strconv.Itoa(total) &&
				fields["cap"] == strconv.Itoa(cap) && fields["pages"] == strconv.Itoa(pages) {
				found = true
			}
		}
	}
	if !found {
		f.fails("list-finding", "no list_finding for unit=%s list=%s total_count=%d cap=%d pages=%d", unit, list, total, cap, pages)
	}
}

func (f *forkRoute) requireAboveBound(registered time.Time) {
	start := registered.UTC().Truncate(time.Hour)
	end := start.Add(time.Hour)
	dir := filepath.Join(f.work, "s35-journals")
	if err := f.collectAsOperator([2]string{start.Format(time.RFC3339), end.Format(time.RFC3339)}, dir); err != nil {
		f.fails("above-bound-collection", "%v", err)
	}
	f.keepCollected("s35", dir)
	// Call the unchanged adapter's own reader and renderer without the legacy CI network reads.
	// The input is the published census, not a rewritten cap or a manufactured observation.
	script := `import json,runpy,sys,types
m=runpy.run_path(sys.argv[1])
a=types.SimpleNamespace(controller_census=sys.argv[2],controller_journals=sys.argv[3])
c=m["ctl_load"](a)
manifest,terms,lines=m["ctl_reading"](c,m["when"](sys.argv[4]),m["when"](sys.argv[5]),int(sys.argv[6]))
print(json.dumps({"terms":terms,"lines":lines}))
`
	cmd := exec.Command("python3", "-c", script, os.Getenv("FORK_ROUTE_READER"), os.Getenv("FORK_ROUTE_READER_INPUT"),
		dir, start.Format(time.RFC3339), end.Format(time.RFC3339), strconv.Itoa(int(f.tick/time.Second)))
	cmd.Env = f.collectorEnv()
	out, err := cmd.CombinedOutput()
	writeProofFile(f.t, filepath.Join(f.evidence, "s35-reader.json"), string(out))
	if err != nil {
		f.fails("unchanged-reader", "the unchanged reader failed: %v", err)
	}
	var result struct {
		Terms struct {
			Findings []string `json:"findings"`
		} `json:"terms"`
		Lines []string `json:"lines"`
	}
	if json.Unmarshal(out, &result) != nil || !slices.ContainsFunc(result.Terms.Findings, func(finding string) bool {
		return strings.HasPrefix(finding, start.Format(time.RFC3339)+" is above the bound:")
	}) {
		f.fails("above-bound-hour", "the unchanged reader reported no above-bound finding for %s", start)
	}
}
