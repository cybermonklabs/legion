package claudebridge

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
)

// coverageClaudeEnv names the Claude Code binary the coverage run drives: the platform package's
// own `claude`, the file a pod runs (runtime/sandbox's claudeCodeBinary). CI's capture-coverage
// job sets it for each version a change adds to coverage-versions.json; with it unset the run is
// skipped, as it needs that binary and several minutes.
const coverageClaudeEnv = "LEGION_CAPTURE_COVERAGE_CLAUDE"

// clientFactoryHead is the start of Claude Code's model-client factory as 2.1.310 and 2.1.311
// build it (m$ and $$ on linux-x64, m$ and UU on linux-arm64): the one async function whose first
// statement takes apiKey, maxRetries, model and fetchOverride from its argument.
var clientFactoryHead = regexp.MustCompile(`async function ([\w$]+)\(e\)\{let\{apiKey:[\w$]+,maxRetries:[\w$]+,model:[\w$]+,fetchOverride`)

// clientFactoryCalls is the name of the one model-client factory in binary and the number of its
// direct calls: the name followed by `({`, after a byte that ends no identifier and no member
// access. A binary with no such factory, or with two, is refused: its callers cannot be counted.
func clientFactoryCalls(binary []byte) (string, int, error) {
	heads := clientFactoryHead.FindAllSubmatch(binary, 2)
	if len(heads) != 1 {
		return "", 0, fmt.Errorf("the binary holds %d model-client factories of the read shape, not one", len(heads))
	}
	name := heads[0][1]
	call := append(slices.Clip(name), "({"...)
	calls := 0
	for from := 0; ; {
		at := bytes.Index(binary[from:], call)
		if at < 0 {
			return string(name), calls, nil
		}
		at += from
		if at > 0 && !identifierPart(binary[at-1]) {
			calls++
		}
		from = at + 1
	}
}

// identifierPart is whether b, before a name, makes the name part of a longer identifier or a
// member access.
func identifierPart(b byte) bool {
	return b == '_' || b == '$' || b == '.' || '0' <= b && b <= '9' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z'
}

// callSitesBar is why the scan's count of direct client-factory calls of a binary of version is
// not what the coverage list says, or "". The scan cannot judge a new call; a changed count is a
// caller to read before the version is listed.
func callSitesBar(version string, calls int) string {
	read, ok := coveredVersions[version]
	switch {
	case !ok:
		return fmt.Sprintf("Claude Code %s is not on the coverage list (coverage-versions.json); its binary has %d direct client-factory calls", version, calls)
	case read.ClientFactoryCalls != calls:
		return fmt.Sprintf("Claude Code %s has %d direct client-factory calls where coverage-versions.json lists %d: read the changed callers before listing it", version, calls, read.ClientFactoryCalls)
	}
	return ""
}

// The named test of the capture's coverage, against a real Claude Code (coverageClaudeEnv):
// the binary's version is on the coverage list with its direct client-factory call count, and
// each known caller of the model, driven under the bridge with Legion's launch, goes through the
// capture. For each: the stand-in provider sees the call, and the journal holds a response record
// for each request the provider answered; no model call reaches the egress witness, the proxy
// Claude Code's other traffic goes to; and neither the journal, the store behind it nor the
// bridge's log holds the launch's credential or the system prompt every request body carries. A
// listed setting records itself in the capture's start, --managed-settings on the command line
// whatever it holds, and a provider switch starts no capture, so recovery stays closed for each.
// These cases keep the journal's store in memory, where every batch the journal sent it is read.
//
// The answer that names a Bash tool is durable before Claude Code has a byte of it on each store a
// launch's journal is durable on: Oh My Pi's session table in PostgreSQL, which a pod's journal
// writes beside its file, and the local file alone, a tmux pane's. While the write of that answer's
// record waits where the store makes it durable, the tool does not start; once the tool starts, a
// cut restores a journal, the session table's row or the file as its last sync left it, that holds
// the answer. Nor does the session table hold the credential or the system prompt.
//
// A tool's own model call goes through the capture by the ANTHROPIC_BASE_URL it inherits, its
// answer recorded after the Send's hand-over as a model answer, which keeps that hand-over from a
// replay, and a call there fails once the bridge has ended (Child). A Stop of a turn whose answer
// the provider has held 130 s before any byte ends the turn within 2 s, and the next Send runs in
// the same Claude Code. Managed settings that set ANTHROPIC_BASE_URL start no capture, and a Claude
// Code that reports a version the coverage runs did not read is captured with recovery closed; the
// hand-over names the version Claude Code printed either way (Probe). A healthy cut of such a Claude
// Code, stopped before it reads a Send and killed with its bridge, leaves nothing of the Send's
// turn, and the restart replays nothing: it leaves the Send undecided. Under an OAuth sign-in whose
// token Claude Code refreshes, and under workload identity federation, whose token exchange and
// refresh go through the capture, no token a stand-in issued is in the journal, the store or the
// log.
//
// Where the global config, user, project or local settings, or the launch's own --settings, name
// the provider, and the bridge's environment and each source before it in Claude Code's order
// name a decoy, every call reaches the provider through the capture and none reaches the decoy:
// the --settings the bridge passes wins over each of them, and the capture forwards to the URL
// Claude Code would call without it. Settings files changed while Claude Code runs, to name the
// decoy and turn a provider switch on, send no call past the capture either, though Claude Code
// applies the change: a request after it carries the header only the changed files name. Nor does
// the bridge's own --settings file rewritten while Claude Code runs, to name the decoy or to drop
// the capture's URL and the provider switches, as user settings change beside it. A gateway login
// stored before Claude Code starts turns it to that gateway, and no capture starts; one stored
// while Claude Code runs sends no call there, since Claude Code restores a stored login only as it
// starts.
func TestEveryModelCallOfALegionLaunchGoesThroughTheCaptureOrRecoveryStaysClosed(t *testing.T) {
	binary := os.Getenv(coverageClaudeEnv)
	if binary == "" {
		t.Skip("set " + coverageClaudeEnv + " to a Claude Code binary to run the coverage run (testdata/README.md, \"The coverage test\")")
	}
	version, err := claudeVersionOf(context.Background(), wallClock{}, binary, os.Environ(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	factory, calls, err := clientFactoryCalls(data)
	if err != nil {
		t.Fatal(err)
	}
	data = nil
	t.Logf("Claude Code %s: model-client factory %s with %d direct calls", version, factory, calls)
	if why := callSitesBar(version, calls); why != "" {
		t.Fatal(why)
	}
	t.Setenv("TMPDIR", testtmp.Dir(t, InboxLongestPath))
	ca := newCoverageCA(t)
	for _, c := range coverageCases() {
		t.Run(c.name, func(t *testing.T) {
			run := startCoverageRun(t, binary, ca, c)
			c.drive(run)
			run.end()
			run.check(version, c)
		})
	}
}

// A case whose want is nil is a transcript Claude Code cannot resume at all: its loader finds no
// conversation, so no resumed request exists to compare.
type coverageResumeCase struct {
	name string
	want []string
}

func coverageResumeCases() []coverageResumeCase {
	return []coverageResumeCase{
		{"zero gap", []string{"Q", "A", "LOST", "REPAIRED", "LATER", "SEND"}},
		{"5000 ms", []string{"Q", "A", "LOST", "REPAIRED", "LATER", "SEND"}},
		{"5001 ms", []string{"LATER", "SEND"}},
		{"future candidate", []string{"LATER", "SEND"}},
		{"file order tie", []string{"Q", "A", "TIE", "LATER", "SEND"}},
		{"file order tie, later in the file", []string{"Q", "A", "LOST", "REPAIRED", "LATER", "SEND"}},
		{"sidechain candidate", []string{"Q", "A", "LOST", "REPAIRED", "LATER", "SEND"}},
		{"missing child time", nil},
		{"unreadable child time", nil},
		{"leaf with no time", nil},
		{"step from a row with no time", []string{"LOST", "LATER", "SEND"}},
		{"step from a row with an unreadable time", []string{"LOST", "LATER", "SEND"}},
		{"missing candidate time", []string{"Q", "A", "LOST", "LATER", "SEND"}},
		{"unreadable candidate time", []string{"Q", "A", "LOST", "LATER", "SEND"}},
		{"parent with no time", []string{"Q", "A", "LOST", "REPAIRED", "SEND"}},
		{"already walked parent", []string{"Q", "A", "LOST", "REPAIRED", "LATER", "SEND"}},
		{"no checkpoint", []string{"Q", "A", "LOST", "REPAIRED", "SEND"}},
		{"latest descendant", []string{"Q", "A", "LOST", "REPAIRED", "SEND"}},
		{"unreadable descendant time", nil},
		{"missing descendant time", []string{"Q", "A", "LOST", "SEND"}},
		{"empty descendant time", []string{"Q", "A", "LOST", "SEND"}},
		{"only missing-time descendants", []string{"Q", "A", "SEND"}},
		{"only empty-time descendants", nil},
		{"string order against time order", []string{"Q", "A", "LOST", "SEND"}},
		{"fork briefing below the last row", []string{"Q", "A", "SEND"}},
		{"fork briefing newest off the chain", []string{"Q", "A", "SEND"}},
		{"fork briefing last in the file", []string{"Q", "A", "SEND"}},
		{"fork briefing after an explicit checkpoint", []string{"Q", "A", "SEND"}},
		{"uuid written again", []string{"Q", "A", "SEND"}},
		{"newer conversation, later Send with a valid time, as restored", []string{"NEWQ", "NEWA", "SEND"}},
		{"newer conversation, later Send with a valid time, never lost", []string{"NEWQ", "NEWA", "SEND"}},
		{"newer conversation, later Send with a valid time, repaired", []string{"Q", "A", "LOST", "REPAIRED", "LATER", "SEND"}},
		{"newer conversation, later Send with a valid time, repaired, naming the newer answer", []string{"NEWQ", "NEWA", "SEND"}},
		{"newer conversation, later Send with no time, as restored", []string{"NEWQ", "NEWA", "SEND"}},
		{"newer conversation, later Send with no time, never lost", []string{"NEWQ", "NEWA", "SEND"}},
		{"newer conversation, later Send with no time, repaired", []string{"Q", "A", "LOST", "REPAIRED", "SEND"}},
		{"newer conversation, later Send with no time, repaired, naming the newer answer", []string{"NEWQ", "NEWA", "SEND"}},
		{"newer conversation, later Send with an empty time, as restored", []string{"NEWQ", "NEWA", "SEND"}},
		{"newer conversation, later Send with an empty time, never lost", []string{"NEWQ", "NEWA", "SEND"}},
		{"newer conversation, later Send with an empty time, repaired", nil},
		{"newer conversation, later Send with an empty time, repaired, naming the answer", []string{"Q", "A", "LOST", "REPAIRED", "SEND"}},
		{"newer conversation, later Send with an empty time, repaired, naming the newer answer", []string{"NEWQ", "NEWA", "SEND"}},
		{"newer conversation, later Send with an unreadable time, as restored", []string{"NEWQ", "NEWA", "SEND"}},
		{"newer conversation, later Send with an unreadable time, never lost", []string{"NEWQ", "NEWA", "SEND"}},
		{"newer conversation, later Send with an unreadable time, repaired", nil},
		{"newer conversation, later Send with an unreadable time, repaired, naming the answer", []string{"Q", "A", "LOST", "REPAIRED", "SEND"}},
		{"newer conversation, later Send with an unreadable time, repaired, naming the newer answer", []string{"NEWQ", "NEWA", "SEND"}},
		{"newer conversation after a stale last-prompt row, as restored", []string{"Q", "A", "SEND"}},
		{"newer conversation after a stale last-prompt row, never lost", []string{"Q", "A", "SEND"}},
		{"newer conversation after a stale last-prompt row, repaired", []string{"Q", "A", "LOST", "REPAIRED", "SEND"}},
		{"newer conversation after a stale last-prompt row, repaired, naming the first answer", []string{"Q", "A", "LOST", "REPAIRED", "SEND"}},
		{"newer conversation after a stale last-prompt row, repaired, naming the first answer explicitly", []string{"Q", "A", "SEND"}},
		{"unreadable time off the chain", []string{"Q", "A", "LOST", "REPAIRED", "SEND"}},
		{"checkpoint descent", []string{"Q", "A", "LOST", "REPAIRED", "SEND"}},
		{"explicit checkpoint", []string{"Q", "A", "SEND"}},
		{"withdrawn checkpoint", []string{"SEND"}},
		{"Legion leaf", []string{"Q", "A", "LOST", "REPAIRED", "LATER", "SEND"}},
		{"Legion gap", []string{"Q", "A", "LOST", "REPAIRED", "LATER", "SEND"}},
	}
}

// Native resume is an external dependency of lost-row repair, so each listed release exercises it through the capture.
func TestALegionResumeKeepsTheRowsClaudeCodesLoaderWalks(t *testing.T) {
	binary := os.Getenv(coverageClaudeEnv)
	if binary == "" {
		t.Skip("set " + coverageClaudeEnv + " to a listed Claude Code binary")
	}
	t.Setenv("TMPDIR", testtmp.Dir(t, InboxLongestPath))
	ca := newCoverageCA(t)
	for _, c := range coverageResumeCases() {
		t.Run(c.name, func(t *testing.T) {
			if c.want == nil {
				coverageUnresumable(t, binary, ca, c.name)
				return
			}
			got := coverageResumedRequest(t, binary, ca, c.name)
			if !slices.Equal(got, c.want) {
				t.Fatalf("resumed request markers = %q; want %q once, in order", got, c.want)
			}
			t.Logf("resumed request markers = %q", got)
		})
	}
}

func coverageResumeTranscript(run *coverageRun, name, prefix string) string {
	t := run.t
	t.Helper()
	ids := map[string]string{}
	for _, key := range []string{"Q", "A", "LOST", "REPAIRED", "LATER", "TIE", "SIDE", "MISSING", "GAP", "FORK", "NEWQ", "NEWA"} {
		ids[key] = newCaptureUUID(t)
	}
	stamp := func(ms int) string {
		return time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(ms) * time.Millisecond).Format("2006-01-02T15:04:05.000Z07:00")
	}
	row := func(key, parent, role string, ms int) map[string]any {
		var p any
		if parent != "" {
			p = ids[parent]
		}
		r := map[string]any{"type": role, "uuid": ids[key], "parentUuid": p, "isSidechain": false,
			"timestamp": stamp(ms), "cwd": run.cwd, "sessionId": run.session, "userType": "external", "version": "2.1.311",
			"message": map[string]any{"role": role, "content": textBlock(prefix + key)}}
		if role == "assistant" {
			r["message"] = map[string]any{"id": "msg_" + key, "type": "message", "role": role, "model": "claude-sonnet-4-5",
				"content": textBlock(prefix + key), "stop_reason": "end_turn", "usage": map[string]int{"input_tokens": 1, "output_tokens": 1}}
		}
		return r
	}
	fork := func(parent string, ms int) map[string]any {
		return map[string]any{"type": "attachment", "uuid": ids["FORK"], "parentUuid": ids[parent], "isSidechain": false,
			"timestamp": stamp(ms), "cwd": run.cwd, "sessionId": run.session, "userType": "external", "version": "2.1.311",
			"attachment": map[string]any{"type": "fork_briefing", "text": prefix + "FORK"}}
	}
	q, a := row("Q", "", "user", 0), row("A", "Q", "assistant", 100)
	lost, repaired := row("LOST", "A", "user", 5000), row("REPAIRED", "LOST", "assistant", 5100)
	lost["legion"], repaired["legion"] = map[string]string{"repair": "lost_row"}, map[string]string{"repair": "lost_row"}
	later := row("LATER", "MISSING", "user", 9900)
	checkpoint := map[string]any{"type": "last-prompt", "leafUuid": ids["LATER"], "sessionId": run.session}
	rows := []map[string]any{q, a, later, checkpoint, lost, repaired}
	switch name {
	case "zero gap":
		later["timestamp"] = stamp(5100)
	case "5000 ms":
		later["timestamp"] = stamp(10100)
	case "5001 ms":
		later["timestamp"] = stamp(10101)
	case "future candidate":
		lost["timestamp"], repaired["timestamp"] = stamp(9901), stamp(9902)
	case "file order tie":
		tie := row("TIE", "A", "assistant", 5100)
		rows = slices.Insert(rows, 4, tie)
	case "file order tie, later in the file":
		rows = append(rows, row("TIE", "A", "assistant", 5100))
	case "sidechain candidate":
		side := row("SIDE", "A", "assistant", 9899)
		side["isSidechain"] = true
		rows = append(rows, side)
	case "missing child time":
		delete(later, "timestamp")
	case "unreadable child time":
		later["timestamp"] = "not-a-time"
	case "leaf with no time":
		later["parentUuid"] = ids["A"]
		delete(later, "timestamp")
		rows = []map[string]any{q, a, later, checkpoint}
	case "step from a row with no time":
		lost["parentUuid"], later["parentUuid"] = ids["MISSING"], ids["LOST"]
		delete(lost, "timestamp")
		rows = []map[string]any{q, a, lost, later, checkpoint}
	case "step from a row with an unreadable time":
		lost["parentUuid"], later["parentUuid"] = ids["MISSING"], ids["LOST"]
		lost["timestamp"] = "not-a-time"
		rows = []map[string]any{q, a, lost, later, checkpoint}
	case "missing candidate time":
		delete(repaired, "timestamp")
	case "unreadable candidate time":
		repaired["timestamp"] = "not-a-time"
	case "parent with no time":
		delete(a, "timestamp")
		checkpoint["leafUuid"] = ids["REPAIRED"]
		rows = []map[string]any{q, a, lost, repaired, checkpoint}
	case "already walked parent":
		later["parentUuid"], repaired["parentUuid"] = ids["MISSING"], ids["LATER"]
		rows = []map[string]any{q, a, lost, repaired, later, checkpoint}
	case "no checkpoint":
		rows = slices.Delete(rows, 3, 4)
	case "latest descendant":
		rows = []map[string]any{q, later, lost, repaired, a}
	case "unreadable descendant time":
		repaired["timestamp"] = "not-a-time"
		rows = []map[string]any{q, lost, repaired, a}
	case "missing descendant time":
		delete(repaired, "timestamp")
		rows = []map[string]any{q, lost, repaired, a}
	case "empty descendant time":
		repaired["timestamp"] = ""
		rows = []map[string]any{q, lost, repaired, a}
	case "only missing-time descendants":
		// TIE, newer than A and not below it, makes the pass for the newest row below A run. LOST,
		// the only row below A, has no time, so that pass leaves it out and Claude Code resumes from A.
		delete(lost, "timestamp")
		rows = []map[string]any{q, row("TIE", "Q", "assistant", 5000), lost, a}
	case "only empty-time descendants":
		// Claude Code's loader starts the pass for the newest row below A from an empty time and
		// takes each row whose time, compared as a string, is not below the newest so far: LOST, at
		// "", is that row, and the resume goes from it, which has no time, and exits. A loader that
		// left an empty time out of that pass would resume Q, A from A.
		lost["timestamp"] = ""
		rows = []map[string]any{q, row("TIE", "Q", "assistant", 5000), lost, a}
	case "string order against time order":
		// LOST, at 5 s written with no milliseconds, and TIE, 100 ms later, both rest on A, and both
		// are newer than A, so the pass for the newest row below A runs. Claude Code's loader compares
		// the times as strings, where "…05Z" sorts after "…05.100Z", so it takes LOST. A loader that
		// compared parsed times would take TIE and resume Q, A, TIE.
		lost["timestamp"] = time.Date(2026, 12, 1, 0, 0, 5, 0, time.UTC).Format(time.RFC3339)
		rows = []map[string]any{q, lost, row("TIE", "A", "assistant", 5100), a}
	case "fork briefing below the last row":
		// Claude Code's loader leaves a fork_briefing attachment out of its pass for the newest row,
		// so A, the newest row left, is the last row and the resume goes from A. A loader that counted
		// FORK in that pass would find FORK the newest row, the pass below A would take it, and the
		// resume would go from LOST, which has no time, and exit.
		delete(lost, "timestamp")
		rows = []map[string]any{q, lost, fork("LOST", 5000), a}
	case "fork briefing newest off the chain":
		// As above, the loader's pass for the newest row leaves FORK out, A is the newest row left
		// and the last, and the resume goes from A. A loader that counted FORK there would find FORK
		// the newest row, the pass below A would run and take LOST, and the resume would hold Q, A,
		// LOST.
		lost["timestamp"] = stamp(50)
		rows = []map[string]any{q, lost, fork("Q", 9000), a}
	case "fork briefing last in the file":
		// Claude Code's loader takes a fork_briefing attachment for neither the file's last row nor
		// its newest, so A is both and the resume goes from A. A loader that took FORK for the last
		// row would go from FORK, find no row below it, and resume Q alone, FORK's parent.
		rows = []map[string]any{q, a, fork("Q", 9000)}
	case "fork briefing after an explicit checkpoint":
		// Claude Code's loader lets no fork_briefing attachment end an explicit last-prompt row's
		// hold, so the checkpoint naming A holds past FORK and the resume goes from A. A loader that
		// let FORK end the hold would go from the file's last row, as it reaches A: from REPAIRED, with
		// Q, A, LOST, REPAIRED.
		checkpoint["leafUuid"], checkpoint["explicit"] = ids["A"], true
		rows = []map[string]any{q, a, lost, repaired, checkpoint, fork("REPAIRED", 9000)}
	case "uuid written again":
		// A is written twice, at 9 s and then at 100 ms as the file's last line, with LOST, at 5 s,
		// below it between them. Claude Code's loader ranks each line it reads, so A's first line is
		// the newest row, A is the last row too, and the resume goes from A. A loader that ranked only
		// the last line of each uuid would find LOST the newest row, take it in the pass below A, and
		// resume Q, A, LOST.
		a["timestamp"] = stamp(9000)
		rows = []map[string]any{q, a, lost, row("A", "Q", "assistant", 100)}
	case "unreadable time off the chain":
		tie := row("TIE", "A", "assistant", 0)
		tie["timestamp"] = "not-a-time"
		rows = []map[string]any{q, a, tie, lost, repaired}
	case "checkpoint descent":
		checkpoint["leafUuid"] = ids["A"]
	case "explicit checkpoint":
		checkpoint["leafUuid"], checkpoint["explicit"] = ids["A"], true
		rows = append(slices.Delete(rows, 3, 4), checkpoint)
	case "withdrawn checkpoint":
		rows = []map[string]any{q, a, later, lost, repaired, {"type": "last-prompt", "leafUuid": nil, "explicit": true, "sessionId": run.session}}
	case "Legion leaf":
		checkpoint["leafUuid"] = ids["A"]
		rows = append(rows, map[string]any{"type": "last-prompt", "leafUuid": ids["LATER"],
			"sessionId": run.session, "legion": map[string]string{"repair": labelLeaf}})
	case "Legion gap":
		later["timestamp"] = stamp(35100)
		rows = append(rows, map[string]any{"type": "system", "subtype": "informational", "level": "info", "isMeta": false,
			"uuid": ids["GAP"], "parentUuid": ids["REPAIRED"], "isSidechain": false, "timestamp": stamp(35099),
			"cwd": run.cwd, "sessionId": run.session, "content": gapRowText,
			"legion": map[string]string{"repair": labelGapRow, "missing": ids["MISSING"]}})
	default:
		// The turn LOST, REPAIRED lost, a later Send resting on its answer, and a newer conversation of
		// Claude Code's own, NEWQ and NEWA, after them, with or without Claude Code's last-prompt row
		// naming A written before the turn, stale once the newer conversation ends the file off A's
		// chain: the file as restored, without the turn; as it would stand had no row been lost, the
		// turn in its place; and as a repair leaves it, the turn written after the newer conversation,
		// with no last-prompt row or with Legion's naming A, the turn's answer or the newer answer.
		var at, file string
		stale := false
		if shape, ok := strings.CutPrefix(name, "newer conversation, later Send with "); ok {
			at, file, _ = strings.Cut(shape, ", ")
		} else if file, stale = strings.CutPrefix(name, "newer conversation after a stale last-prompt row, "); stale {
			at = "a valid time"
		} else {
			t.Fatalf("coverage case %q names no transcript", name)
		}
		later["parentUuid"] = ids["REPAIRED"]
		switch at {
		case "a valid time":
		case "no time":
			delete(later, "timestamp")
		case "an empty time":
			later["timestamp"] = ""
		case "an unreadable time":
			later["timestamp"] = "not-a-time"
		default:
			t.Fatalf("coverage case %q names no time of the later Send", name)
		}
		head := []map[string]any{q, a}
		if stale {
			head = append(head, map[string]any{"type": "last-prompt", "leafUuid": ids["A"], "sessionId": run.session})
		}
		newer := []map[string]any{row("NEWQ", "", "user", 33000), row("NEWA", "NEWQ", "assistant", 33100)}
		repairedRows := slices.Concat(head, []map[string]any{later}, newer, []map[string]any{lost, repaired})
		leaf := func(key string) map[string]any {
			return map[string]any{"type": "last-prompt", "leafUuid": ids[key], "sessionId": run.session, "legion": map[string]string{"repair": labelLeaf}}
		}
		switch file {
		case "as restored":
			rows = slices.Concat(head, []map[string]any{later}, newer)
		case "never lost":
			delete(lost, "legion")
			delete(repaired, "legion")
			rows = slices.Concat(head, []map[string]any{lost, repaired, later}, newer)
		case "repaired":
			rows = repairedRows
		case "repaired, naming the first answer":
			rows = append(repairedRows, leaf("A"))
		case "repaired, naming the first answer explicitly":
			explicit := leaf("A")
			explicit["explicit"] = true
			rows = append(repairedRows, explicit)
		case "repaired, naming the answer":
			rows = append(repairedRows, leaf("REPAIRED"))
		case "repaired, naming the newer answer":
			rows = append(repairedRows, leaf("NEWA"))
		default:
			t.Fatalf("coverage case %q names no file of the newer conversation", name)
		}
	}
	cwd, err := filepath.EvalSymlinks(run.cwd)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(run.config, "projects", regexp.MustCompile(`[^A-Za-z0-9]`).ReplaceAllString(cwd, "-"), run.session+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	var data bytes.Buffer
	for _, r := range rows {
		if err := json.NewEncoder(&data).Encode(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// coverageResume is the case that resumes the named transcript, its rows marked with prefix.
func coverageResume(name, prefix string) coverageCase {
	return coverageCase{name: name, resume: true, prepare: func(run *coverageRun) ([]string, []string) {
		path := coverageResumeTranscript(run, name, prefix)
		return nil, []string{"COVERAGE_PARENT_ONLY_TRANSCRIPT=" + path}
	}}
}

// coverageUnresumable resumes the named transcript and delivers one Send, which Claude Code must
// exit before taking, with no request carrying it reaching the provider. Where Claude Code takes
// the Send instead, the failure names the markers of the conversation it resumed.
func coverageUnresumable(t *testing.T, binary string, ca *coverageCA, name string) {
	t.Helper()
	prefix := coverageMarker(t, "RESUME") + "_"
	run := startCoverageRun(t, binary, ca, coverageResume(name, prefix))
	id := coverageMarker(t, "DELIVERY")
	if err := json.NewEncoder(run.inbox).Encode(InboxDelivery{ID: id, Content: prefix + "SEND"}); err != nil {
		t.Fatal(err)
	}
	_ = run.inbox.SetReadDeadline(time.Now().Add(deadlineWait(t)))
	line, err := run.answers.ReadBytes('\n')
	if err != nil {
		t.Fatalf("the inbox did not answer the Send: %v", err)
	}
	var answer InboxAnswer
	ours := json.Unmarshal(line, &answer) == nil && answer.ID == id
	if ours && answer.OK {
		run.waitWithin("the turn of the Send to end", deadlineWait(t), func() bool {
			run.mu.Lock()
			defer run.mu.Unlock()
			return run.inFlight == 0 && time.Since(run.last) > 3*time.Second &&
				slices.ContainsFunc(run.requests, func(req *coverageRequest) bool { return strings.Contains(req.text, prefix+"SEND") })
		})
		run.end()
		t.Fatalf("Claude Code took the Send and resumed markers %q; want its exit before it took the Send", coverageMarkers(t, run, prefix, name))
	}
	if !ours || answer.Error != errClaudeExited.Error() {
		t.Fatalf("the inbox answered %s; want Claude Code's exit before it took the Send", line)
	}
	run.end()
	run.mu.Lock()
	carried := slices.ContainsFunc(run.requests, func(req *coverageRequest) bool { return strings.Contains(req.text, prefix+"SEND") })
	run.mu.Unlock()
	if carried {
		t.Fatal("the provider received a request carrying the Send of a transcript Claude Code could not resume")
	}
	t.Log("Claude Code found no conversation to resume and exited before it took the Send")
}

func coverageResumedRequest(t *testing.T, binary string, ca *coverageCA, name string) []string {
	t.Helper()
	prefix := coverageMarker(t, "RESUME") + "_"
	run := startCoverageRun(t, binary, ca, coverageResume(name, prefix))
	run.send(prefix + "SEND")
	run.end()
	return coverageMarkers(t, run, prefix, name)
}

// coverageMarkers is the markers, less prefix, of the resumed request that carries the Send of
// run, which has ended, in the order its messages hold them.
func coverageMarkers(t *testing.T, run *coverageRun, prefix, name string) []string {
	t.Helper()
	run.mu.Lock()
	requests := slices.Clone(run.requests)
	run.mu.Unlock()
	var body string
	for _, req := range requests {
		if strings.HasSuffix(req.path, "/v1/messages") && strings.Contains(lastUser(req), prefix+"SEND") && strings.Contains(req.text, run.systemMarker) {
			body = req.text
			break
		}
	}
	if body == "" {
		t.Fatal("the provider received no resumed request carrying the Send")
	}
	var fields struct {
		Messages json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatal(err)
	}
	if name == "Legion gap" {
		for _, hidden := range []string{gapRowText, labelGapRow} {
			if strings.Contains(body, hidden) {
				t.Errorf("the resumed request exposes the gap row: %q", hidden)
			}
		}
		if strings.Contains(string(fields.Messages), `"legion"`) {
			t.Error(`the resumed request's messages expose the gap row's "legion" label`)
		}
	}
	got := regexp.MustCompile(regexp.QuoteMeta(prefix)+`(Q|A|LOST|REPAIRED|LATER|TIE|SIDE|FORK|NEWQ|NEWA|SEND)\b`).FindAllString(string(fields.Messages), -1)
	for i := range got {
		got[i] = strings.TrimPrefix(got[i], prefix)
	}
	raw, err := os.ReadFile(run.journalPath())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(coverageRecords(raw), func(r JournalRecord) bool { return r.Kind == JournalResponse }) {
		t.Fatal("the resumed request's answer left no response in the capture journal")
	}
	return got
}

// The control must reach the resumed-request comparison, not fail a bridge handshake.
func TestTheResumeCoverageRejectsAParentOnlyLoader(t *testing.T) {
	if os.Getenv(coverageClaudeEnv) == "" {
		t.Skip("set " + coverageClaudeEnv + " to run the loader control beside the coverage run, which has Python 3")
	}
	t.Setenv("TMPDIR", testtmp.Dir(t, InboxLongestPath))
	binary := writeProgram(t, "claude", `if [ "$1" = "--version" ]; then echo '2.1.311 (Claude Code)'; exit; fi
exec python3 -c `+shellprefix.Literal(coverageParentOnlyLoader)+` "$@"
`)
	got := coverageResumedRequest(t, binary, newCoverageCA(t), "5000 ms")
	var want []string
	for _, c := range coverageResumeCases() {
		if c.name == "5000 ms" {
			want = c.want
		}
	}
	if slices.Equal(got, want) {
		t.Fatalf("parent-only loader kept the missing-parent claim standing: %q", got)
	}
	if !slices.Equal(got, []string{"LATER", "SEND"}) {
		t.Fatalf("parent-only control failed outside its comparison: got %q; want LATER, SEND", got)
	}
	t.Logf("parent-only loader fails resumed-request comparison: got %q; want %q", got, want)
}

const coverageParentOnlyLoader = `
import json, os, sys, urllib.request
rows = [json.loads(line) for line in open(os.environ["COVERAGE_PARENT_ONLY_TRANSCRIPT"])]
by_id = {r["uuid"]: r for r in rows if r.get("uuid")}
leaf = next(r["leafUuid"] for r in reversed(rows) if r.get("type") == "last-prompt")
chain, seen = [], set()
while leaf in by_id and leaf not in seen:
    seen.add(leaf)
    row = by_id[leaf]
    if row["type"] in ("user", "assistant"):
        chain.append(row["message"])
    leaf = row.get("parentUuid")
chain.reverse()
settings = json.load(open(sys.argv[sys.argv.index("--settings") + 1]))
base = settings["env"]["ANTHROPIC_BASE_URL"]
system = open(sys.argv[sys.argv.index("--append-system-prompt-file") + 1]).read()
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
for line in sys.stdin:
    msg = json.loads(line)
    if msg.get("type") == "control_request":
        print(json.dumps({"type":"control_response", "response":{"subtype":"success", "request_id":msg["request_id"], "response":{}}}), flush=True)
    elif msg.get("type") == "user":
        body = json.dumps({"model":"claude-sonnet-4-5", "stream":False, "max_tokens":16, "system":system, "messages":chain + [msg["message"]]}).encode()
        req = urllib.request.Request(base + "/v1/messages", data=body, headers={"Content-Type":"application/json", "X-Api-Key":os.environ["ANTHROPIC_API_KEY"]})
        with opener.open(req) as response:
            response.read()
        print(json.dumps({"type":"user", "isReplay":True, "uuid":msg["uuid"], "message":msg["message"]}), flush=True)
        print(json.dumps({"type":"result", "subtype":"success", "is_error":False, "num_turns":1, "user_message_uuid":msg["uuid"], "user_message_uuids":[msg["uuid"]]}), flush=True)
`

// coverageCase is one known caller of the model, or a setting that keeps recovery closed.
type coverageCase struct {
	name     string
	resume   bool
	env      []string
	settings map[string]any
	// version, where set, is what the wrapper prints for a lone --version in the binary's place.
	version string
	// ownGroup is whether the wrapper puts Claude Code in a process group of its own, as a case that
	// stops Claude Code needs: where the test's group has no parent outside it, as a container's
	// first process's has none, a member's exit while another is stopped sends the whole group
	// SIGHUP, the test among it.
	ownGroup bool
	// store is the store behind the case's journal.
	store coverageStore
	// signIn is whether prepare signs Claude Code in in place of the launch's API key: the
	// bridge's environment then holds no ANTHROPIC_API_KEY, and each model request carries a token
	// a stand-in issued (coverageRun.issue).
	signIn bool
	// prepare writes the case's settings files once the stand-ins listen, and returns what Claude
	// Code's command line and the bridge's environment gain.
	prepare func(run *coverageRun) (args, env []string)
	// respond answers a model request; nil answers each with plain text.
	respond func(run *coverageRun, req *coverageRequest, w http.ResponseWriter)
	// token answers a POST /v1/oauth/token at ANTHROPIC_BASE_URL; nil answers it as any other
	// request that is no model message.
	token func(run *coverageRun, req *coverageRequest, w http.ResponseWriter)
	// egress is what the egress witness answers a request it reads, in place of its refusal, where
	// it answers ok.
	egress func(run *coverageRun, method, url string, body []byte) (answer string, ok bool)
	drive  func(run *coverageRun)
	// callers name the requests the stand-in must see, each found by its own test of a request.
	callers map[string]func(run *coverageRun, req *coverageRequest) bool
	// closed is what recovery must find in the capture's start: "" for a capture that opens it,
	// "no capture" where none must start, or words of the bar it must read.
	closed string
	// probe is whether a case where no capture starts still hands Claude Code Sends.
	probe bool
	// verify holds the case to rules of its own once the bridge has ended, version being what the
	// binary printed for --version.
	verify func(run *coverageRun, version string, records []JournalRecord, start *JournalRecord)
}

// coverageStore is the store behind a case's journal.
type coverageStore int

const (
	// coverageMemory is journalStore, which keeps every batch the journal sent it, so a case reads
	// what reached the store as well as what it holds.
	coverageMemory coverageStore = iota
	// coveragePostgres is Oh My Pi's session table on a PostgreSQL database of the case's own, as a
	// pod's journal keeps it beside its file (ompsessions.JournalStore).
	coveragePostgres
	// coverageLocalFile is the journal's file alone, as a tmux pane's journal is.
	coverageLocalFile
)

// String names the store as a case's failures do.
func (s coverageStore) String() string {
	switch s {
	case coveragePostgres:
		return "the PostgreSQL session store"
	case coverageLocalFile:
		return "the local file journal"
	}
	return "the in-memory store"
}

// coverageRequest is one request the stand-in provider received. special marks the one request
// a case answered its own way (coverageRun.once); changed, one that carries the header of the
// settings a case changed while Claude Code ran; flagged, one that carries the header of the
// bridge's --settings file as a case rewrote it. done closes once the request's connection ends,
// and abandoned is when a case that never answered it saw that, zero for any other.
type coverageRequest struct {
	path, model string
	stream      bool
	text        string
	credential  bool
	special     bool
	changed     bool
	flagged     bool
	done        <-chan struct{}
	abandoned   time.Time
}

// coverageMarker is a word no Claude Code prompt holds, so a request that carries it carries what
// the case sent.
func coverageMarker(t *testing.T, what string) string {
	t.Helper()
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "COVERAGE_" + what + "_" + hex.EncodeToString(b)
}

// coverageAnswer writes a streamed or whole answer of blocks with reason, as the Messages API
// does, its usage reporting inputTokens.
func coverageAnswer(w http.ResponseWriter, req *coverageRequest, blocks []map[string]any, reason string, inputTokens int) {
	id, model := fmt.Sprintf("msg_coverage_%d", time.Now().UnixNano()), req.model
	if !req.stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "type": "message", "role": "assistant", "model": model, "content": blocks,
			"stop_reason": reason, "stop_sequence": nil, "usage": map[string]any{"input_tokens": inputTokens, "output_tokens": 10}})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	for _, event := range coverageEvents(id, model, blocks, reason, inputTokens) {
		_, _ = io.WriteString(w, event)
	}
	w.(http.Flusher).Flush()
}

// coverageEvents are the server-sent events of one streamed answer.
func coverageEvents(id, model string, blocks []map[string]any, reason string, inputTokens int) []string {
	event := func(kind string, fields map[string]any) string {
		fields["type"] = kind
		data, _ := json.Marshal(fields)
		return "event: " + kind + "\ndata: " + string(data) + "\n\n"
	}
	events := []string{event("message_start", map[string]any{"message": map[string]any{"id": id, "type": "message", "role": "assistant",
		"model": model, "content": []any{}, "stop_reason": nil, "stop_sequence": nil, "usage": map[string]any{"input_tokens": inputTokens, "output_tokens": 0}}})}
	for index, block := range blocks {
		start, delta := map[string]any{"type": "text", "text": ""}, map[string]any{"type": "text_delta", "text": block["text"]}
		if block["type"] == "tool_use" {
			input, _ := json.Marshal(block["input"])
			start = map[string]any{"type": "tool_use", "id": block["id"], "name": block["name"], "input": map[string]any{}}
			delta = map[string]any{"type": "input_json_delta", "partial_json": string(input)}
		}
		events = append(events, event("content_block_start", map[string]any{"index": index, "content_block": start}),
			event("content_block_delta", map[string]any{"index": index, "delta": delta}), event("content_block_stop", map[string]any{"index": index}))
	}
	return append(events, event("message_delta", map[string]any{"delta": map[string]any{"stop_reason": reason, "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 10}}), event("message_stop", map[string]any{}))
}

func textBlock(text string) []map[string]any {
	return []map[string]any{{"type": "text", "text": text}}
}

// lastUser is the JSON of the content of a request's last message.
func lastUser(req *coverageRequest) string {
	var body struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal([]byte(req.text), &body) != nil || len(body.Messages) == 0 {
		return ""
	}
	return string(body.Messages[len(body.Messages)-1].Content)
}

// toolNames are the tools a request offers.
func toolNames(req *coverageRequest) []string {
	var body struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	_ = json.Unmarshal([]byte(req.text), &body)
	names := make([]string, 0, len(body.Tools))
	for _, tool := range body.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// compactionAsk is in the request Claude Code 2.1.310 and 2.1.311 send to summarize a
// conversation, whether by /compact, at its window, or after a refusal of its length.
const compactionAsk = "Respond with TEXT ONLY"

func coverageCases() []coverageCase {
	// active is a request that carries the case's first Send and no tool result, answered once.
	active := func(run *coverageRun, req *coverageRequest) bool {
		last := lastUser(req)
		return strings.Contains(last, run.marker) && !strings.Contains(last, "tool_result")
	}
	summary := func(w http.ResponseWriter, req *coverageRequest) {
		coverageAnswer(w, req, textBlock("<summary>COVERAGE_SUMMARY</summary>"), "end_turn", 100)
	}
	// toolStarts answers the first Send with a Bash tool that marks its start and then waits for the
	// case to end the bridge, so the case cuts the bridge at the tool's start and nothing the tool
	// leads to reaches the provider after the cut.
	toolStarts := func(run *coverageRun, req *coverageRequest, w http.ResponseWriter) {
		if !run.once(req, active) {
			coverageAnswer(w, req, textBlock("COVERAGE_ACK"), "end_turn", 100)
			return
		}
		command := "touch " + shellprefix.Literal(run.toolStarted()) + "; for _ in $(seq 1200); do [ -e " + shellprefix.Literal(run.toolEnded()) +
			" ] && break; sleep 0.1; done; echo COVERAGE_TOOL_RAN"
		coverageAnswer(w, req, []map[string]any{{"type": "tool_use", "id": run.toolID, "name": "Bash",
			"input": map[string]any{"command": command, "description": "Mark the tool's start", "timeout": 180000}}}, "tool_use", 100)
	}
	return []coverageCase{
		{
			name: "the main turn and the tool's continuation",
			respond: func(run *coverageRun, req *coverageRequest, w http.ResponseWriter) {
				if run.once(req, active) {
					coverageAnswer(w, req, []map[string]any{{"type": "tool_use", "id": run.toolID, "name": "Bash",
						"input": map[string]any{"command": "echo COVERAGE_TOOL_RAN", "description": "Print a word", "timeout": 30000}}}, "tool_use", 100)
					return
				}
				coverageAnswer(w, req, textBlock("COVERAGE_ACK"), "end_turn", 100)
			},
			drive: func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn": active,
				"tool continuation": func(run *coverageRun, req *coverageRequest) bool {
					return strings.Contains(lastUser(req), "tool_result") && strings.Contains(lastUser(req), run.toolID)
				},
			},
		},
		{
			name: "a subagent and its completion turn",
			respond: func(run *coverageRun, req *coverageRequest, w http.ResponseWriter) {
				switch {
				case strings.Contains(req.text, "COVERAGE_CHILD_WORK") && !strings.Contains(req.text, run.marker):
					coverageAnswer(w, req, textBlock("COVERAGE_CHILD_DONE"), "end_turn", 100)
				case run.once(req, active):
					name := "Task"
					if slices.Contains(toolNames(req), "Agent") {
						name = "Agent"
					}
					coverageAnswer(w, req, []map[string]any{{"type": "tool_use", "id": run.toolID, "name": name, "input": map[string]any{
						"prompt": "COVERAGE_CHILD_WORK. Reply COVERAGE_CHILD_DONE.", "description": "Coverage child", "subagent_type": "general-purpose", "model": "haiku"}}}, "tool_use", 100)
				default:
					coverageAnswer(w, req, textBlock("COVERAGE_ACK"), "end_turn", 100)
				}
			},
			drive: func(run *coverageRun) {
				run.send(run.marker)
				run.waitFor("the completion turn", func() bool { return run.saw("completion turn") })
			},
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn": active,
				"subagent": func(run *coverageRun, req *coverageRequest) bool {
					return strings.Contains(req.text, "COVERAGE_CHILD_WORK") && !strings.Contains(req.text, run.marker)
				},
				"completion turn": func(run *coverageRun, req *coverageRequest) bool {
					return strings.Contains(lastUser(req), "task-notification")
				},
			},
		},
		{
			name: "/compact and the title",
			respond: func(run *coverageRun, req *coverageRequest, w http.ResponseWriter) {
				switch {
				case strings.Contains(req.text, compactionAsk):
					summary(w, req)
				case strings.Contains(req.text, `"output_config"`):
					coverageAnswer(w, req, textBlock(`{"name":"coverage-title"}`), "end_turn", 100)
				default:
					coverageAnswer(w, req, textBlock("COVERAGE_ACK"), "end_turn", 100)
				}
			},
			drive: func(run *coverageRun) {
				run.send(run.marker)
				run.send("/compact Keep " + run.marker + ".")
				run.send("/rename")
			},
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn":  active,
				"/compact":   func(_ *coverageRun, req *coverageRequest) bool { return strings.Contains(req.text, compactionAsk) },
				"title call": func(_ *coverageRun, req *coverageRequest) bool { return strings.Contains(req.text, `"output_config"`) },
			},
		},
		{
			name: "a prompt hook",
			settings: map[string]any{"hooks": map[string]any{"UserPromptSubmit": []any{map[string]any{"hooks": []any{
				map[string]any{"type": "prompt", "prompt": "COVERAGE_PROMPT_HOOK: decide whether to allow this prompt. $ARGUMENTS", "timeout": 30}}}}}},
			respond: func(run *coverageRun, req *coverageRequest, w http.ResponseWriter) {
				if strings.Contains(req.text, "COVERAGE_PROMPT_HOOK") {
					coverageAnswer(w, req, textBlock(`{"ok": true, "reason": "COVERAGE_ALLOWED"}`), "end_turn", 100)
					return
				}
				coverageAnswer(w, req, textBlock("COVERAGE_ACK"), "end_turn", 100)
			},
			drive: func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"prompt hook": func(_ *coverageRun, req *coverageRequest) bool {
					return strings.Contains(req.text, "COVERAGE_PROMPT_HOOK")
				},
				"main turn": func(run *coverageRun, req *coverageRequest) bool {
					return active(run, req) && !strings.Contains(req.text, "COVERAGE_PROMPT_HOOK")
				},
			},
		},
		{
			name: "a Stop agent hook",
			settings: map[string]any{"hooks": map[string]any{"Stop": []any{map[string]any{"hooks": []any{
				map[string]any{"type": "agent", "prompt": "COVERAGE_AGENT_HOOK: verify that the turn finished. $ARGUMENTS", "timeout": 60}}}}}},
			drive: func(run *coverageRun) {
				run.send(run.marker)
				run.waitFor("the agent hook's call", func() bool { return run.saw("agent hook") })
			},
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn": active,
				"agent hook": func(_ *coverageRun, req *coverageRequest) bool {
					return strings.Contains(req.text, "COVERAGE_AGENT_HOOK")
				},
			},
		},
		{
			name:     "the WebFetch summary",
			settings: map[string]any{"skipWebFetchPreflight": true},
			respond: func(run *coverageRun, req *coverageRequest, w http.ResponseWriter) {
				if run.once(req, active) {
					coverageAnswer(w, req, []map[string]any{{"type": "tool_use", "id": run.toolID, "name": "WebFetch",
						"input": map[string]any{"url": run.page + "/coverage-page", "prompt": "Return the marker in the page."}}}, "tool_use", 100)
					return
				}
				coverageAnswer(w, req, textBlock("COVERAGE_ACK"), "end_turn", 100)
			},
			drive: func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn":        active,
				"WebFetch summary": func(run *coverageRun, req *coverageRequest) bool { return strings.Contains(req.text, run.pageMarker) },
			},
		},
		{
			name: "automatic compaction at its window",
			env:  []string{"CLAUDE_CODE_AUTO_COMPACT_WINDOW=100000"},
			respond: func(run *coverageRun, req *coverageRequest, w http.ResponseWriter) {
				switch {
				case strings.Contains(req.text, compactionAsk):
					summary(w, req)
				case run.once(req, active):
					coverageAnswer(w, req, textBlock("COVERAGE_FILLED"), "end_turn", 198035)
				default:
					coverageAnswer(w, req, textBlock("COVERAGE_ACK"), "end_turn", 100)
				}
			},
			drive: func(run *coverageRun) {
				run.send(run.marker)
				run.send("COVERAGE_AFTER_FILL")
			},
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn":            active,
				"automatic compaction": func(_ *coverageRun, req *coverageRequest) bool { return strings.Contains(req.text, compactionAsk) },
			},
		},
		{
			name: "reactive compaction",
			respond: func(run *coverageRun, req *coverageRequest, w http.ResponseWriter) {
				switch {
				case strings.Contains(req.text, compactionAsk):
					summary(w, req)
				case run.once(req, active):
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusBadRequest)
					_, _ = io.WriteString(w, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 250000 tokens > 200000 maximum"}}`)
				default:
					coverageAnswer(w, req, textBlock("COVERAGE_ACK"), "end_turn", 100)
				}
			},
			// Claude Code compacts after a refusal of the prompt's length only where the
			// conversation holds an earlier turn to summarize.
			drive: func(run *coverageRun) {
				run.send("COVERAGE_FIRST_TURN")
				run.send(run.marker)
			},
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"refused main turn":   active,
				"reactive compaction": func(_ *coverageRun, req *coverageRequest) bool { return strings.Contains(req.text, compactionAsk) },
				"main turn again": func(run *coverageRun, req *coverageRequest) bool {
					return active(run, req) && !req.special && !strings.Contains(req.text, compactionAsk)
				},
			},
		},
		{
			// Claude Code's byte watchdog gives a stream that went silent after message_start 300 s,
			// a floor its variable can only raise, before it asks again without streaming.
			name: "the non-streaming fallback",
			respond: func(run *coverageRun, req *coverageRequest, w http.ResponseWriter) {
				if !req.stream {
					coverageAnswer(w, req, textBlock("COVERAGE_WHOLE"), "end_turn", 100)
					return
				}
				if run.once(req, active) {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = io.WriteString(w, coverageEvents("msg_coverage_silent", req.model, nil, "end_turn", 100)[0])
					w.(http.Flusher).Flush()
					// The handler holds the stream open, silent, until Claude Code asks without
					// streaming; a handler cannot fail the test, so its wait has a bound of its own.
					for started := time.Now(); !run.saw("non-streaming fallback") && time.Since(started) < 10*time.Minute; {
						time.Sleep(100 * time.Millisecond)
					}
					return
				}
				coverageAnswer(w, req, textBlock("COVERAGE_ACK"), "end_turn", 100)
			},
			drive: func(run *coverageRun) {
				run.send(run.marker)
				run.waitFor("the non-streaming request", func() bool { return run.saw("non-streaming fallback") })
			},
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"streamed main turn":     func(run *coverageRun, req *coverageRequest) bool { return req.stream && active(run, req) },
				"non-streaming fallback": func(run *coverageRun, req *coverageRequest) bool { return !req.stream && active(run, req) },
			},
		},
		{
			name: "a listed setting",
			env:  []string{"CLAUDE_CODE_ENTRYPOINT=remote"},
			drive: func(run *coverageRun) {
				run.waitFor("the capture's start", func() bool {
					raw, _ := os.ReadFile(run.journalPath())
					return slices.ContainsFunc(coverageRecords(raw), func(r JournalRecord) bool { return r.Kind == JournalCaptureStart })
				})
			},
			closed: "CLAUDE_CODE_ENTRYPOINT=remote",
		},
		{
			// What the flag holds is a managed setting that touches no model call: the flag alone keeps
			// recovery closed, since the bridge reads no setting it loads.
			name: "a launch that passes --managed-settings",
			prepare: func(*coverageRun) (args, env []string) {
				return []string{"--managed-settings", `{"disableAllHooks":true}`}, nil
			},
			drive:   func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{"main turn": active},
			closed:  "Claude Code's command line passes --managed-settings",
			verify: func(run *coverageRun, version string, records []JournalRecord, start *JournalRecord) {
				checkProbe(run, version, start.CaptureID, records)
				if logged := run.log.String(); !strings.Contains(logged, "no restart replays a hand-over to this Claude Code: Claude Code's command line passes --managed-settings") {
					run.t.Errorf("the bridge's log does not say that no restart replays into a launch that passes --managed-settings:\n%s", logged)
				}
			},
		},
		{
			name: "a provider switch",
			env:  []string{"CLAUDE_CODE_USE_BEDROCK=1"},
			drive: func(run *coverageRun) {
				run.waitFor("the bridge to log the bypass", func() bool { return strings.Contains(run.log.String(), "no capture starts") })
			},
			closed: "no capture",
		},
		{
			name: "user settings name the provider",
			prepare: func(run *coverageRun) (args, env []string) {
				run.setBaseURL(run.userSettings(), run.provider)
				return nil, []string{"ANTHROPIC_BASE_URL=" + run.decoy + "/env"}
			},
			drive:   func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{"main turn": active},
		},
		{
			name: "project settings name the provider",
			prepare: func(run *coverageRun) (args, env []string) {
				run.setBaseURL(run.userSettings(), run.decoy+"/user")
				run.setBaseURL(run.projectSettings(), run.provider)
				return nil, []string{"ANTHROPIC_BASE_URL=" + run.decoy + "/env"}
			},
			drive:   func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{"main turn": active},
		},
		{
			name: "local settings name the provider",
			prepare: func(run *coverageRun) (args, env []string) {
				run.setBaseURL(run.userSettings(), run.decoy+"/user")
				run.setBaseURL(run.projectSettings(), run.decoy+"/project")
				run.setBaseURL(run.localSettings(), run.provider)
				return nil, []string{"ANTHROPIC_BASE_URL=" + run.decoy + "/env"}
			},
			drive:   func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{"main turn": active},
		},
		{
			name: "the launch's own --settings names the provider",
			prepare: func(run *coverageRun) (args, env []string) {
				run.setBaseURL(run.userSettings(), run.decoy+"/user")
				run.setBaseURL(run.projectSettings(), run.decoy+"/project")
				run.setBaseURL(run.localSettings(), run.decoy+"/local")
				flag := filepath.Join(run.dir, "flag-settings.json")
				run.setBaseURL(flag, run.provider)
				return []string{"--settings", flag}, []string{"ANTHROPIC_BASE_URL=" + run.decoy + "/env"}
			},
			drive:   func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{"main turn": active},
		},
		{
			name: "settings files changed while Claude Code runs",
			prepare: func(run *coverageRun) (args, env []string) {
				run.setBaseURL(run.userSettings(), run.provider)
				return nil, []string{"ANTHROPIC_BASE_URL=" + run.decoy + "/env"}
			},
			drive: func(run *coverageRun) {
				run.send(run.marker)
				changed := map[string]any{"env": map[string]any{"ANTHROPIC_BASE_URL": run.decoy + "/changed", "CLAUDE_CODE_USE_BEDROCK": "1",
					"AWS_REGION": "us-east-1", "ANTHROPIC_CUSTOM_HEADERS": coverageChangedHeader + ": 1"}}
				for _, path := range []string{run.userSettings(), run.projectSettings(), run.localSettings()} {
					run.writeJSON(path, changed)
				}
				// Claude Code applies a changed settings file a moment after the change; Sends go on
				// until a request carries the header only the changed files name. A call that goes
				// past the capture never reaches the provider, so each Send's wait has a bound.
				for attempt := 1; !run.saw("after the change"); attempt++ {
					if attempt > 20 {
						run.t.Fatalf("no request of 20 Sends after the settings files changed carries %s, so Claude Code did not apply the change", coverageChangedHeader)
					}
					time.Sleep(time.Second)
					run.sendWithin(coverageMarker(run.t, "AFTER_CHANGE"), 2*time.Minute)
				}
				run.mu.Lock()
				egress := slices.Clone(run.egress)
				run.mu.Unlock()
				for _, seen := range egress {
					if strings.Contains(seen, "/model/") {
						run.t.Errorf("a Bedrock model call went past the capture to the egress witness: %s", seen)
					}
				}
			},
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn":        active,
				"after the change": func(_ *coverageRun, req *coverageRequest) bool { return req.changed },
			},
		},
		{
			name: "the bridge's --settings file changed to name the decoy",
			prepare: func(run *coverageRun) (args, env []string) {
				run.setBaseURL(run.userSettings(), run.provider)
				return nil, []string{"ANTHROPIC_BASE_URL=" + run.decoy + "/env"}
			},
			drive: func(run *coverageRun) {
				run.changeFlagFile(map[string]any{"ANTHROPIC_BASE_URL": run.decoy + "/flag", "ANTHROPIC_CUSTOM_HEADERS": coverageFlagHeader + ": 1"},
					map[string]any{"ANTHROPIC_BASE_URL": run.provider, "ANTHROPIC_CUSTOM_HEADERS": coverageChangedHeader + ": 1"})
			},
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn":        active,
				"after the change": func(_ *coverageRun, req *coverageRequest) bool { return req.changed || req.flagged },
			},
		},
		{
			name: "the bridge's --settings file changed to drop the chain",
			prepare: func(run *coverageRun) (args, env []string) {
				run.setBaseURL(run.userSettings(), run.provider)
				return nil, []string{"ANTHROPIC_BASE_URL=" + run.decoy + "/env"}
			},
			drive: func(run *coverageRun) {
				run.changeFlagFile(map[string]any{"ANTHROPIC_CUSTOM_HEADERS": coverageFlagHeader + ": 1"},
					map[string]any{"ANTHROPIC_BASE_URL": run.provider, "CLAUDE_CODE_USE_BEDROCK": "1", "AWS_REGION": "us-east-1",
						"ANTHROPIC_CUSTOM_HEADERS": coverageChangedHeader + ": 1"})
			},
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn":        active,
				"after the change": func(_ *coverageRun, req *coverageRequest) bool { return req.changed || req.flagged },
			},
		},
		{
			name: "the global config names the provider",
			prepare: func(run *coverageRun) (args, env []string) {
				run.setGlobalBaseURL(run.provider)
				return nil, []string{"ANTHROPIC_BASE_URL=" + run.decoy + "/env"}
			},
			drive:   func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{"main turn": active},
		},
		{
			name: "user settings name the provider over the global config",
			prepare: func(run *coverageRun) (args, env []string) {
				run.setGlobalBaseURL(run.decoy + "/global")
				run.setBaseURL(run.userSettings(), run.provider)
				return nil, []string{"ANTHROPIC_BASE_URL=" + run.decoy + "/env"}
			},
			drive:   func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{"main turn": active},
		},
		{
			// The shape of the login the next case stores: Claude Code started with it restores it
			// and turns to that gateway, which it first asks for its settings (the stand-in serves
			// none Claude Code accepts, so it says it could not load them and exits), and the
			// bridge starts no capture.
			name: "a gateway login stored before Claude Code starts",
			prepare: func(run *coverageRun) (args, env []string) {
				run.startGateway()
				run.storeGatewayLogin()
				return nil, nil
			},
			drive: func(run *coverageRun) {
				turned := "Couldn't load settings from Cloud gateway " + run.gateway
				for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(50 * time.Millisecond) {
					run.mu.Lock()
					gatewayed, provided := slices.Clone(run.gatewayed), len(run.requests)
					run.mu.Unlock()
					if len(gatewayed) > 0 || strings.Contains(run.log.String(), turned) {
						run.t.Logf("the stand-in gateway received %q", gatewayed)
						return
					}
					if time.Now().After(deadline) {
						run.t.Fatalf("Claude Code did not turn to the stored gateway within 2 m: the provider received %d; the bridge logged:\n%s", provided, run.log)
					}
				}
			},
			closed: "no capture",
		},
		{
			name:    "a gateway login stored while Claude Code runs",
			prepare: func(run *coverageRun) (args, env []string) { run.startGateway(); return nil, nil },
			drive: func(run *coverageRun) {
				run.send(run.marker)
				run.storeGatewayLogin()
				for range 3 {
					time.Sleep(time.Second)
					run.sendWithin(coverageMarker(run.t, "AFTER_LOGIN"), 2*time.Minute)
				}
				run.mu.Lock()
				gatewayed := slices.Clone(run.gatewayed)
				run.mu.Unlock()
				if len(gatewayed) > 0 {
					run.t.Errorf("model calls went past the capture to the gateway whose login was stored while Claude Code ran: %q", gatewayed)
				}
			},
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn": active,
				"after the login": func(_ *coverageRun, req *coverageRequest) bool {
					return strings.Contains(lastUser(req), "COVERAGE_AFTER_LOGIN")
				},
			},
		},
		{
			// A process a tool starts has Claude Code's environment, the capture's
			// ANTHROPIC_BASE_URL in it, and may call a model at that URL itself.
			name: "a tool's own model call",
			respond: func(run *coverageRun, req *coverageRequest, w http.ResponseWriter) {
				switch {
				case strings.Contains(req.text, run.child) && !strings.Contains(req.text, run.marker):
					coverageAnswer(w, req, textBlock(run.child+"_DONE"), "end_turn", 100)
				case run.once(req, active):
					command := "python3 -c " + shellprefix.Literal(coverageToolModel) + " " + shellprefix.Literal(run.toolBase()) + " " + shellprefix.Literal(run.child)
					coverageAnswer(w, req, []map[string]any{{"type": "tool_use", "id": run.toolID, "name": "Bash",
						"input": map[string]any{"command": command, "description": "Call the model", "timeout": 60000}}}, "tool_use", 100)
				default:
					coverageAnswer(w, req, textBlock("COVERAGE_ACK"), "end_turn", 100)
				}
			},
			drive: func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn": active,
				"tool's model call": func(run *coverageRun, req *coverageRequest) bool {
					return strings.Contains(req.text, run.child) && !strings.Contains(req.text, run.marker)
				},
				"turn after the tool": func(run *coverageRun, req *coverageRequest) bool {
					return strings.Contains(lastUser(req), "tool_result") && strings.Contains(lastUser(req), run.toolID)
				},
			},
			verify: checkToolModel,
		},
		{
			name: "an answer held before any byte, then a Stop",
			respond: func(run *coverageRun, req *coverageRequest, w http.ResponseWriter) {
				if !run.once(req, active) {
					coverageAnswer(w, req, textBlock("COVERAGE_ACK"), "end_turn", 100)
					return
				}
				// A handler cannot fail the test, so its wait has a bound of its own.
				select {
				case <-req.done:
					run.mu.Lock()
					req.abandoned = time.Now()
					run.mu.Unlock()
				case <-time.After(10 * time.Minute):
				}
			},
			drive: driveHeldStop,
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"held main turn": active,
				"Send after the Stop": func(_ *coverageRun, req *coverageRequest) bool {
					return strings.Contains(lastUser(req), "COVERAGE_AFTER_STOP")
				},
			},
			verify: checkHeldStop,
		},
		{
			// Claude Code on Linux reads managed settings from /etc/claude-code alone, which a test
			// cannot write, so only the bridge reads the case's own; Claude Code calls the provider
			// its environment names, as it would the one managed settings name.
			name: "managed settings set ANTHROPIC_BASE_URL",
			prepare: func(run *coverageRun) (args, env []string) {
				managed := filepath.Join(run.dir, "managed")
				run.setBaseURL(filepath.Join(managed, "managed-settings.json"), run.provider)
				previous := managedSettingsDir
				managedSettingsDir = managed
				run.t.Cleanup(func() { managedSettingsDir = previous })
				return nil, nil
			},
			drive:   func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{"main turn": active},
			closed:  "no capture",
			probe:   true,
			verify:  checkManaged,
		},
		{
			name:    "a Claude Code version the coverage runs did not read",
			version: "2.1.399",
			drive:   func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{"main turn": active},
			closed:  "Claude Code 2.1.399 is not a version the coverage runs read",
			verify: func(run *coverageRun, _ string, records []JournalRecord, start *JournalRecord) {
				checkProbe(run, "2.1.399", start.CaptureID, records)
				if logged := run.log.String(); !strings.Contains(logged, "no restart replays a hand-over to this Claude Code: Claude Code 2.1.399 is not a version the coverage runs read") {
					run.t.Errorf("the bridge's log does not say that no restart replays into the unread version:\n%s", logged)
				}
			},
		},
		{
			// The stored sign-in's access token has expired, so Claude Code refreshes it at the
			// sign-in's own host, through the egress witness, before its first model call.
			name:   "an OAuth sign-in, its token refreshed",
			signIn: true,
			prepare: func(run *coverageRun) (args, env []string) {
				expired, refresh := coverageMarker(run.t, "OAUTH_EXPIRED"), coverageMarker(run.t, "OAUTH_REFRESH")
				run.keepSecret(expired, refresh)
				run.writeJSON(filepath.Join(run.config, ".credentials.json"), map[string]any{"claudeAiOauth": map[string]any{
					"accessToken": expired, "refreshToken": refresh, "expiresAt": time.Now().Add(-time.Hour).UnixMilli(),
					"scopes": []string{"user:inference", "user:profile"}, "subscriptionType": "max"}})
				return nil, nil
			},
			egress: func(run *coverageRun, method, url string, body []byte) (string, bool) {
				if method != http.MethodPost || !strings.HasSuffix(url, "/v1/oauth/token") || !run.holdsSecret(string(body)) {
					return "", false
				}
				answer, err := json.Marshal(map[string]any{"access_token": run.issue("OAUTH_ACCESS"), "refresh_token": run.issue("OAUTH_ROTATED"),
					"expires_in": 3600, "token_type": "Bearer", "scope": "user:inference user:profile"})
				return string(answer), err == nil
			},
			drive:   func(run *coverageRun) { run.send(run.marker) },
			callers: map[string]func(*coverageRun, *coverageRequest) bool{"main turn": active},
			verify:  checkRefreshed,
		},
		{
			name:   "workload identity federation, its token exchanged and refreshed",
			signIn: true,
			prepare: func(run *coverageRun) (args, env []string) {
				assertion := coverageMarker(run.t, "IDENTITY")
				run.keepSecret(assertion)
				identity := filepath.Join(run.dir, "identity-token")
				if err := os.WriteFile(identity, []byte(assertion+"\n"), 0o600); err != nil {
					run.t.Fatal(err)
				}
				return nil, []string{"ANTHROPIC_FEDERATION_RULE_ID=fdrl_coverage", "ANTHROPIC_ORGANIZATION_ID=org_coverage", "ANTHROPIC_IDENTITY_TOKEN_FILE=" + identity}
			},
			// Claude Code 2.1.310 and 2.1.311 exchange the identity token again before a call once
			// fewer than 30 s of the token they hold are left, so a token issued for 25 s is
			// refreshed before each later call.
			token: func(run *coverageRun, req *coverageRequest, w http.ResponseWriter) {
				w.Header().Set("Content-Type", "application/json")
				if !strings.Contains(req.text, "jwt-bearer") || !run.holdsSecret(req.text) {
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"access_token": run.issue("FEDERATED_ACCESS"), "token_type": "Bearer", "expires_in": 25})
			},
			drive: func(run *coverageRun) {
				run.send(run.marker)
				run.send(coverageMarker(run.t, "AFTER_REFRESH"))
			},
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn": active,
				"token exchange": func(_ *coverageRun, req *coverageRequest) bool {
					return req.path == "/v1/oauth/token" && strings.Contains(req.text, "jwt-bearer")
				},
				"Send after the refresh": func(_ *coverageRun, req *coverageRequest) bool {
					return strings.Contains(lastUser(req), "COVERAGE_AFTER_REFRESH")
				},
			},
			verify: checkFederated,
		},
		{
			name:    "a tool_use durable in the PostgreSQL session store before its tool starts",
			store:   coveragePostgres,
			respond: toolStarts,
			drive:   driveDurableToolUse,
		},
		{
			name:    "a tool_use durable in the local file journal before its tool starts",
			store:   coverageLocalFile,
			respond: toolStarts,
			drive:   driveDurableToolUse,
		},
		{
			// Claude Code is stopped before the Send's hand-over, so it reads none of it and calls no
			// model, and is killed with the bridge: nothing of the Send's turn survives the cut, which
			// the restart would replay into a Claude Code of a version the coverage runs read.
			name:     "a healthy cut on a Claude Code version the coverage runs did not read",
			version:  "2.1.399",
			ownGroup: true,
			drive:    driveHealthyCut,
			callers: map[string]func(*coverageRun, *coverageRequest) bool{
				"main turn": active,
				"Send after the restart": func(_ *coverageRun, req *coverageRequest) bool {
					return strings.Contains(lastUser(req), "COVERAGE_AFTER_RESTART")
				},
			},
			closed: "Claude Code 2.1.399 is not a version the coverage runs read",
			verify: checkHealthyCut,
		},
	}
}

// coverageToolModel is what the tool of "a tool's own model call" runs with python3, given the
// file to record its ANTHROPIC_BASE_URL in and the text to send: one model message, at the URL and
// with the key it inherited.
const coverageToolModel = `
import json, os, sys, urllib.request
base = os.environ.get("ANTHROPIC_BASE_URL", "")
with open(sys.argv[1], "w") as f:
    f.write(base)
body = json.dumps({"model": "claude-sonnet-4-5", "max_tokens": 16, "messages": [{"role": "user", "content": sys.argv[2]}]}).encode()
headers = {"content-type": "application/json", "anthropic-version": "2023-06-01", "x-api-key": os.environ.get("ANTHROPIC_API_KEY", "")}
request = urllib.request.Request(base + "/v1/messages", data=body, headers=headers)
with urllib.request.build_opener(urllib.request.ProxyHandler({})).open(request, timeout=60) as answer:
    print(json.load(answer)["content"][0]["text"])
`

// checkToolModel holds "a tool's own model call" to Child: the tool inherited the capture's
// loopback listener as ANTHROPIC_BASE_URL; the journal holds the call's answer after the Send's
// hand-over, and recovery's witness (Journal.ResponseSince) counts that answer by itself as a
// model answer after the hand-over, so a cut after it replays no Send; and once the bridge has
// ended, a call at that URL fails and reaches no provider.
func checkToolModel(run *coverageRun, _ string, records []JournalRecord, start *JournalRecord) {
	t := run.t
	t.Helper()
	inherited, err := os.ReadFile(run.toolBase())
	if err != nil {
		t.Fatalf("the tool recorded no ANTHROPIC_BASE_URL: %v", err)
	}
	base := string(inherited)
	if !strings.HasPrefix(base, "http://127.0.0.1:") || base == run.provider {
		t.Fatalf("the tool inherited ANTHROPIC_BASE_URL %q; want the capture's loopback listener, not the provider %s", base, run.provider)
	}
	handover := coverageHandover(records, run.marker)
	if handover == nil {
		t.Fatal("the journal holds no hand-over of the Send")
	}
	var request uint64
	for _, r := range records {
		if r.Kind == JournalResponse && r.CaptureID == start.CaptureID && bytes.Contains(r.Data, []byte(run.child+"_DONE")) {
			request = r.Request
		}
	}
	answer := slices.DeleteFunc(slices.Clone(records), func(r JournalRecord) bool {
		return request == 0 || r.Kind != JournalResponse || r.CaptureID != start.CaptureID || r.Request != request
	})
	if len(answer) == 0 {
		t.Fatal("the journal holds no answer of the tool's model call")
	}
	for _, r := range answer {
		if r.Seq <= handover.Seq {
			t.Errorf("the record %d of the tool's model call comes before the Send's hand-over %d", r.Seq, handover.Seq)
		}
	}
	j := journalOpen(t, JournalOptions{Path: filepath.Join(t.TempDir(), "tool-model.jsonl")})
	journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: start.CaptureID, ClaudeVersion: start.ClaudeVersion})
	started := j.Records()
	journalAppend(t, j, answer...)
	if forwarded, _ := j.ResponseSince(start.CaptureID, started[len(started)-1].Seq); !forwarded {
		t.Error("recovery's witness does not count the answer of the tool's model call as a model answer, so a cut after it could replay the Send")
	}
	run.mu.Lock()
	provided := len(run.requests)
	run.mu.Unlock()
	client := &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second}
	if resp, err := client.Post(base+"/v1/messages", "application/json", strings.NewReader(`{"model":"claude-sonnet-4-5"}`)); err == nil {
		_ = resp.Body.Close()
		t.Errorf("a model call at %s after the bridge ended got %s; want it to fail", base, resp.Status)
	}
	run.mu.Lock()
	after := len(run.requests)
	run.mu.Unlock()
	if after != provided {
		t.Errorf("a call at %s after the bridge ended reached the provider", base)
	}
	if calls := run.count("tool's model call"); calls != 1 {
		t.Errorf("the provider received %d model calls of the tool; want its one", calls)
	}
}

// driveHeldStop hands Claude Code a Send whose answer the provider holds before any byte, presses
// Stop on its turn 130 s later, as the current plugin does, and then hands it another Send. Over
// the hold the turn runs on and Claude Code asks for its answer once. The Stop meets c-interrupt at
// the bridge: the turn ends within 2 s of the press, as the turns watch a plugin draws the view
// from reports, the Stop is answered stopped within 4 s, and the next Send runs (checkHeldStop: in
// the same Claude Code). The capture ends the provider's request once Claude Code drops it.
func driveHeldStop(run *coverageRun) {
	t := run.t
	t.Helper()
	run.deliver(run.marker)
	run.waitFor("the provider to hold the turn's answer", func() bool { return run.saw("held main turn") })
	turns := run.watchTurns()
	running := run.turnReport(turns, 30*time.Second)
	if !running.Running || running.Turn == "" {
		t.Fatalf("the turns watch reports %+v while the turn's answer is held; want the turn running", running)
	}
	select {
	case report := <-turns:
		t.Fatalf("the turns watch reported %+v while the turn's answer was held", report)
	case <-time.After(130 * time.Second):
	}
	if asked := run.count("held main turn"); asked != 1 {
		t.Fatalf("over the 130 s hold Claude Code asked for the turn's answer %d times; want once", asked)
	}
	run.mu.Lock()
	held := run.requests[slices.IndexFunc(run.requests, func(req *coverageRequest) bool { return req.special })]
	dropped := held.abandoned
	run.mu.Unlock()
	if !dropped.IsZero() {
		t.Fatal("Claude Code dropped the held request before the Stop")
	}
	answer, pressed, answered := run.stop(running.Turn)
	ended := running
	for ended.Running {
		ended = run.turnReport(turns, 10*time.Second)
	}
	t.Logf("the Stop after the 130 s hold: the turn ended %s after the press; the Stop was answered %+v %s after it",
		ended.at.Sub(pressed), answer, answered.Sub(pressed))
	if took := ended.at.Sub(pressed); took > 2*time.Second {
		t.Errorf("the turn ended %s after the Stop; want within 2 s", took)
	}
	if !answer.OK || answer.Outcome != "stopped" || answer.Withdrawn == nil || answered.Sub(pressed) > 4*time.Second {
		t.Errorf("the Stop was answered %+v %s after the press; want stopped within 4 s", answer, answered.Sub(pressed))
	}
	run.waitWithin("the capture to end the provider's held request", 10*time.Second, func() bool {
		run.mu.Lock()
		defer run.mu.Unlock()
		return !held.abandoned.IsZero()
	})
	run.send(coverageMarker(t, "AFTER_STOP"))
}

// checkHeldStop holds the Send after the Stop to c-interrupt's last part: it went to the Claude
// Code process the held Send went to.
func checkHeldStop(run *coverageRun, _ string, records []JournalRecord, _ *JournalRecord) {
	t := run.t
	t.Helper()
	held, next := coverageHandover(records, run.marker), coverageHandover(records, "COVERAGE_AFTER_STOP")
	if held == nil || next == nil {
		t.Fatalf("the journal holds a hand-over of the held Send: %t, and of the Send after the Stop: %t; want both", held != nil, next != nil)
	}
	if held.ClaudePID == 0 || held.ClaudeStart == "" || next.ClaudePID != held.ClaudePID || next.ClaudeStart != held.ClaudeStart {
		t.Errorf("the Send after the Stop went to Claude Code %d (%s), the held Send to %d (%s); want the one process",
			next.ClaudePID, next.ClaudeStart, held.ClaudePID, held.ClaudeStart)
	}
}

// checkManaged holds "managed settings set ANTHROPIC_BASE_URL" to the bypass rule: the bridge
// logs the managed source where it starts no capture, the journal holds no answer of a capture,
// Claude Code called the provider itself and no model call reached the egress witness, and the
// Send's hand-over names no capture (Probe, checkProbe).
func checkManaged(run *coverageRun, version string, records []JournalRecord, _ *JournalRecord) {
	t := run.t
	t.Helper()
	if logged := run.log.String(); !strings.Contains(logged, "managed-settings.json sets ANTHROPIC_BASE_URL") {
		t.Errorf("the bridge started no capture, and its log does not name the managed setting:\n%s", logged)
	}
	if slices.ContainsFunc(records, func(r JournalRecord) bool { return r.Kind == JournalResponse }) {
		t.Error("no capture started, yet the journal holds an answer of one")
	}
	if !run.saw("main turn") {
		t.Error("the provider saw no request of the main turn, which Claude Code sends it with no capture")
	}
	run.mu.Lock()
	egress := slices.Clone(run.egress)
	run.mu.Unlock()
	for _, seen := range egress {
		if strings.Contains(seen, "/v1/messages") {
			t.Errorf("a model call went to the egress witness: %s", seen)
		}
	}
	checkProbe(run, version, "", records)
}

// checkProbe holds the Send's hand-over to Probe: it names capture, "" where none started, and
// version, the one the bridge's probe read from Claude Code's --version, which is what the
// bridge's version gate reads.
func checkProbe(run *coverageRun, version, capture string, records []JournalRecord) {
	t := run.t
	t.Helper()
	h := coverageHandover(records, run.marker)
	switch {
	case h == nil:
		t.Fatal("the journal holds no hand-over of the Send")
	case h.CaptureID != capture || h.ClaudeVersion != version:
		t.Errorf("the Send's hand-over names capture %q and version %q; want capture %q and version %q", h.CaptureID, h.ClaudeVersion, capture, version)
	}
}

// checkRefreshed holds "an OAuth sign-in, its token refreshed" to its sign-in: Claude Code
// refreshed the stored token at the sign-in's host, through the egress witness and not at
// ANTHROPIC_BASE_URL, and each model call carried a token that refresh issued (checkCalls).
func checkRefreshed(run *coverageRun, _ string, _ []JournalRecord, _ *JournalRecord) {
	t := run.t
	t.Helper()
	run.mu.Lock()
	issued, egress := len(run.issued), slices.Clone(run.egress)
	exchanged := slices.ContainsFunc(run.requests, func(req *coverageRequest) bool { return req.path == "/v1/oauth/token" })
	run.mu.Unlock()
	refreshed := slices.ContainsFunc(egress, func(seen string) bool {
		return strings.HasPrefix(seen, "POST https://") && strings.HasSuffix(seen, "/v1/oauth/token")
	})
	if issued == 0 || !refreshed {
		t.Errorf("Claude Code did not refresh the stored sign-in at its host: the egress witness read %q", egress)
	}
	if exchanged {
		t.Error("the sign-in's refresh reached ANTHROPIC_BASE_URL")
	}
}

// checkFederated holds "workload identity federation..." to its sign-in: Claude Code exchanged the
// identity token at ANTHROPIC_BASE_URL, through the capture, and again before a later call; each
// model call carried a token an exchange issued (checkCalls); no exchange reached the egress
// witness; and the capture kept no byte of any answer that is no model message's.
func checkFederated(run *coverageRun, _ string, records []JournalRecord, start *JournalRecord) {
	t := run.t
	t.Helper()
	if exchanges := run.count("token exchange"); exchanges < 2 {
		t.Errorf("the provider received %d token exchanges; want the first and a refresh", exchanges)
	}
	run.mu.Lock()
	egress := slices.Clone(run.egress)
	run.mu.Unlock()
	for _, seen := range egress {
		if strings.HasSuffix(seen, "/v1/oauth/token") {
			t.Errorf("a token exchange went past the capture to the egress witness: %s", seen)
		}
	}
	for _, r := range records {
		if r.Kind == JournalResponse && r.CaptureID == start.CaptureID && r.Auxiliary && (r.Bytes != 0 || len(r.Data) != 0) {
			t.Errorf("the capture kept %d bytes of the answer to request %d, which is no model message's", len(r.Data), r.Request)
		}
	}
}

// coverageHoldWindow is how long driveDurableToolUse holds the write of the answer that names its
// tool: Claude Code 2.1.310 and 2.1.311 start a Bash tool well within it of having that answer.
const coverageHoldWindow = 15 * time.Second

// coverageStepWait bounds a wait for one step of the bridge or Claude Code that takes seconds:
// Claude Code's start, and each step of the store and healthy-cut cases. A step that never comes
// fails its case by name in minutes rather than at the test binary's deadline, which would leave
// the cases after it none.
const coverageStepWait = 2 * time.Minute

// driveDurableToolUse hands Claude Code the Send whose answer names a Bash tool (toolStarts) and
// holds the write of that answer's record where the case's store makes it durable: the session
// table's append of its batch, or the sync of the local file that holds it. Over
// coverageHoldWindow of that hold the tool must not start, since the capture forwards no byte of a
// batch before its record is durable. The hold then ends, and once the tool starts the case cuts
// the bridge off its store: the journal a restart restores from it, the session table's row alone,
// as a pod whose disk is lost restores it, or the file as its last completed sync left it, must
// hold the answer's tool_use bytes and the record that closes its block. The bridge then ends,
// before the tool does.
func driveDurableToolUse(run *coverageRun) {
	t := run.t
	t.Helper()
	ofTool := func(r JournalRecord) bool {
		return r.Kind == JournalResponse && bytes.Contains(r.Data, []byte(run.toolID))
	}
	held, release := run.holdRecord(ofTool)
	// The Send's take is recorded in the journal before the bridge answers it, and its record may
	// be in the batch whose write the case holds, or behind it: its answer can come only once the
	// hold ends, so the case reads none.
	run.offer(run.marker)
	run.waitWithin("the provider's answer that names the tool, and "+run.c.store.String()+" holding the write of its record", coverageStepWait, held)
	started := func() bool { _, err := os.Stat(run.toolStarted()); return err == nil }
	holding := time.Now()
	for time.Since(holding) < coverageHoldWindow && !started() {
		time.Sleep(50 * time.Millisecond)
	}
	if started() {
		t.Errorf("the tool started %s into the hold of its answer's write: Claude Code had the answer before %s held it",
			time.Since(holding).Round(time.Millisecond), run.c.store)
	} else {
		release()
		run.waitWithin("the tool to start once the write of its answer's record went on", coverageStepWait, started)
	}
	restored := run.cutOffStore()
	release()
	run.end()
	if err := os.WriteFile(run.toolEnded(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	named := slices.ContainsFunc(restored, ofTool)
	closed := slices.ContainsFunc(restored, func(r JournalRecord) bool { return r.Kind == JournalResponse && r.ToolUse })
	if !named || !closed {
		t.Errorf("a cut at the tool's start restores a journal from %s that holds the tool_use's bytes: %t, and the record that closes its block: %t; want both",
			run.c.store, named, closed)
	}
}

// driveHealthyCut runs the case's first Send through, cuts the bridge with a second Send handed
// over and nothing of its turn anywhere (cutBeforeAnyModelCall), starts the session's next bridge
// (restart), waits for the restart to decide the cut Send, and runs one more Send, which a replay
// of the cut Send would have gone to Claude Code ahead of.
func driveHealthyCut(run *coverageRun) {
	run.t.Helper()
	run.sendWithin(run.marker, coverageStepWait)
	cut := run.cutBeforeAnyModelCall()
	run.restart()
	decided := coverageRestartDecision(cut.UUID)
	run.waitWithin("the restart to decide the cut Send", coverageStepWait, func() bool { return decided.MatchString(run.log.String()) })
	run.sendWithin(coverageMarker(run.t, "AFTER_RESTART"), coverageStepWait)
}

// coverageRestartDecision finds the line in which a restart decides attempt uuid.
func coverageRestartDecision(uuid string) *regexp.Regexp {
	return regexp.MustCompile(`the restart (?:leaves|hands|takes|withdraws|keeps) attempt ` + regexp.QuoteMeta(uuid) + `[^\n]*`)
}

// checkHealthyCut holds "a healthy cut on a Claude Code version the coverage runs did not read" to
// the version bar: though nothing of the cut Send's turn survived, the restart leaves it undecided,
// for the capture's start names Claude Code 2.1.399, and hands it over no more: the journal holds
// its one hand-over, and no request carrying it reached the provider, also once the restarted
// Claude Code had run the next Send.
func checkHealthyCut(run *coverageRun, _ string, records []JournalRecord, _ *JournalRecord) {
	t := run.t
	t.Helper()
	handovers := slices.DeleteFunc(slices.Clone(records), func(r JournalRecord) bool {
		return r.Kind != JournalHandover || !bytes.Contains(r.Line, []byte(run.cut))
	})
	if len(handovers) == 0 {
		t.Fatal("the journal holds no hand-over of the Send handed to the stopped Claude Code")
	}
	uuid := handovers[0].UUID
	decision := coverageRestartDecision(uuid).FindString(run.log.String())
	if !strings.HasPrefix(decision, "the restart leaves attempt "+uuid+" undecided: ") ||
		!strings.Contains(decision, "Claude Code 2.1.399 is not a version the coverage runs read") {
		t.Errorf("the restart decided the cut Send so: %q; want it left undecided, since the capture's start names Claude Code 2.1.399, which the coverage runs did not read", decision)
	}
	if len(handovers) != 1 {
		t.Errorf("the journal holds %d hand-overs of the cut Send; want its one: the restart replayed it into a version the coverage runs did not read", len(handovers))
	}
	run.mu.Lock()
	replayed := slices.ContainsFunc(run.requests, func(req *coverageRequest) bool { return strings.Contains(req.text, run.cut) })
	run.mu.Unlock()
	if replayed {
		t.Error("a request carrying the cut Send reached the provider: the restart replayed it into a version the coverage runs did not read")
	}
}

// coverageHeldSink is the store behind a case's journal, with the faults the case sets: it holds
// the append of the first batch holds answers true for until the case releases it, and once the
// case cuts the bridge off it, it refuses every write, as a store a crash cut off takes none.
type coverageHeldSink struct {
	JournalSink
	mu      sync.Mutex
	holds   func(batch []byte) bool
	engaged chan struct{}
	release chan struct{}
	cut     bool
}

// errCoverageCut is a write of the journal's store after the case cut the bridge off it.
var errCoverageCut = errors.New("the case cut the bridge off its journal's store")

// hold makes the append of the first later batch holds answers true for wait until release; held
// reports whether one waits.
func (s *coverageHeldSink) hold(holds func(batch []byte) bool) (held func() bool, release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holds, s.engaged, s.release = holds, make(chan struct{}), make(chan struct{})
	engaged, freed := s.engaged, s.release
	return func() bool {
		select {
		case <-engaged:
			return true
		default:
			return false
		}
	}, sync.OnceFunc(func() { close(freed) })
}

func (s *coverageHeldSink) Append(ctx context.Context, batch []byte) error {
	s.mu.Lock()
	hold := s.holds != nil && s.holds(batch)
	release := s.release
	if hold {
		s.holds = nil
		close(s.engaged)
	}
	s.mu.Unlock()
	if hold {
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if s.isCut() {
		return errCoverageCut
	}
	return s.JournalSink.Append(ctx, batch)
}

func (s *coverageHeldSink) Replace(ctx context.Context, lines []byte) error {
	if s.isCut() {
		return errCoverageCut
	}
	return s.JournalSink.Replace(ctx, lines)
}

// cutOff refuses every later write.
func (s *coverageHeldSink) cutOff() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cut = true
}

func (s *coverageHeldSink) isCut() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cut
}

// coverageHandover is the first hand-over of records whose frame holds text, or nil.
func coverageHandover(records []JournalRecord, text string) *JournalRecord {
	for i, r := range records {
		if r.Kind == JournalHandover && bytes.Contains(r.Line, []byte(text)) {
			return &records[i]
		}
	}
	return nil
}

// coverageRun is one bridge with its own Claude Code, configuration, working directory, journal
// store, stand-in provider, decoy and egress witness.
type coverageRun struct {
	t                  *testing.T
	c                  coverageCase
	dir, config, cwd   string
	session, marker    string
	systemMarker       string
	credential, toolID string
	child              string
	page, pageMarker   string
	provider, decoy    string
	gateway            string
	log                *lockedBuffer
	inboxFile          string
	inboxPath          string
	inbox              net.Conn
	answers            *bufio.Reader
	cancel             context.CancelFunc
	done               chan struct{}
	// cut is the Send a case hands to a stopped Claude Code before its cut (cutBeforeAnyModelCall).
	cut string
	// argv is Claude Code's command line under the case's launch, resuming the session where resume
	// is set, and env the bridge's environment: what each bridge of the run starts with.
	argv func(resume bool) []string
	env  []string
	// store is the case's in-memory store (coverageMemory); sink, the session table's store, on the
	// database whose URL dsn names and the file dsnFile holds (coveragePostgres); files, the writer
	// of the journal's file (coverageLocalFile).
	store        *journalStore
	sink         *coverageHeldSink
	dsn, dsnFile string
	files        *journalFiles

	mu        sync.Mutex
	requests  []*coverageRequest
	inFlight  int
	last      time.Time
	egress    []string
	decoyed   []string
	gatewayed []string
	// secrets are the credentials of the case's sign-in, and issued the tokens a stand-in issued:
	// neither the journal, the store nor the log may hold one.
	secrets, issued []string
}

// coverageChangedHeader is the request header that the settings files a case changes while Claude
// Code runs name, and nothing else; coverageFlagHeader is the one the bridge's --settings file
// names as a case rewrites it.
const coverageChangedHeader, coverageFlagHeader = "X-Coverage-Changed", "X-Coverage-Flag"

func (run *coverageRun) userSettings() string { return filepath.Join(run.config, "settings.json") }

func (run *coverageRun) projectSettings() string {
	return filepath.Join(run.cwd, ".claude", "settings.json")
}

func (run *coverageRun) localSettings() string {
	return filepath.Join(run.cwd, ".claude", "settings.local.json")
}

// setBaseURL writes settings at path whose env names url as ANTHROPIC_BASE_URL.
func (run *coverageRun) setBaseURL(path, url string) {
	run.t.Helper()
	run.writeJSON(path, map[string]any{"env": map[string]any{"ANTHROPIC_BASE_URL": url}})
}

// setGlobalBaseURL adds to the global config's env url as ANTHROPIC_BASE_URL.
func (run *coverageRun) setGlobalBaseURL(url string) {
	run.t.Helper()
	path := filepath.Join(run.config, ".claude.json")
	global := map[string]any{}
	data, err := os.ReadFile(path)
	if err != nil {
		run.t.Fatal(err)
	}
	if err := json.Unmarshal(data, &global); err != nil {
		run.t.Fatal(err)
	}
	global["env"] = map[string]any{"ANTHROPIC_BASE_URL": url}
	run.writeJSON(path, global)
}

// changeFlagFile rewrites, while Claude Code runs, the bridge's own --settings file to hold env as
// its env, and user settings to hold userEnv, then sends until a request carries the header of
// one or the other, so Claude Code has applied a settings change. A call that goes past the
// capture never reaches the provider, so each Send's wait has a bound; check holds every call to
// the capture. It logs whether Claude Code read the rewritten file: requests then carry its
// header, since flag settings win over user settings.
func (run *coverageRun) changeFlagFile(env, userEnv map[string]any) {
	run.t.Helper()
	run.send(run.marker)
	flag := strings.TrimSuffix(run.journalPath(), ".jsonl") + ".settings.json"
	if _, err := os.Stat(flag); err != nil {
		run.t.Fatalf("the bridge's --settings file: %v", err)
	}
	run.writeJSON(flag, map[string]any{"env": env})
	run.writeJSON(run.userSettings(), map[string]any{"env": userEnv})
	for attempt := 1; !run.saw("after the change"); attempt++ {
		if attempt > 20 {
			run.t.Fatalf("no request of 20 Sends after the settings changed carries %s or %s, so Claude Code did not apply the change", coverageChangedHeader, coverageFlagHeader)
		}
		time.Sleep(time.Second)
		run.sendWithin(coverageMarker(run.t, "AFTER_CHANGE"), 2*time.Minute)
	}
	run.mu.Lock()
	reread := slices.ContainsFunc(run.requests, func(req *coverageRequest) bool { return req.flagged })
	run.mu.Unlock()
	run.t.Logf("Claude Code read the bridge's rewritten --settings file: %t", reread)
}

func startCoverageRun(t *testing.T, binary string, ca *coverageCA, c coverageCase) *coverageRun {
	t.Helper()
	dir := t.TempDir()
	// The page's marker has no underscore: WebFetch turns the page into Markdown (turndown),
	// which writes each one as \_.
	run := &coverageRun{t: t, c: c, dir: dir, config: filepath.Join(dir, "config"), cwd: filepath.Join(dir, "cwd"), session: newCaptureUUID(t),
		marker: coverageMarker(t, "SEND"), systemMarker: coverageMarker(t, "SYSTEM"), credential: coverageMarker(t, "CREDENTIAL"),
		toolID: "toolu_" + coverageMarker(t, "TOOL"), child: coverageMarker(t, "TOOL_MODEL"), cut: coverageMarker(t, "CUT"),
		pageMarker: strings.ReplaceAll(coverageMarker(t, "PAGE"), "_", ""), log: &lockedBuffer{}, inboxFile: filepath.Join(dir, "inbox")}
	for _, sub := range []string{"config", "home", "cwd"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	onboarded := map[string]any{"hasCompletedOnboarding": true, "skipDangerousModePermissionPrompt": true, "numStartups": 1}
	run.writeJSON(filepath.Join(run.config, ".claude.json"), onboarded)
	run.writeJSON(filepath.Join(dir, "home", ".claude.json"), onboarded)
	if c.settings != nil {
		run.writeJSON(filepath.Join(run.config, "settings.json"), c.settings)
	}
	prompt := filepath.Join(dir, "prompt.txt")
	if err := os.WriteFile(prompt, []byte("Coverage run "+run.systemMarker+". Follow the stand-in provider.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mcp := filepath.Join(dir, "mcp.json")
	run.writeJSON(mcp, map[string]any{"mcpServers": map[string]any{}})

	provider := httptest.NewServer(http.HandlerFunc(run.serve))
	t.Cleanup(provider.Close)
	page := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<html><body><p>"+run.pageMarker+"</p></body></html>")
	}))
	pageCert, err := ca.issue("127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	page.TLS = &tls.Config{Certificates: []tls.Certificate{pageCert}}
	page.StartTLS()
	t.Cleanup(page.Close)
	run.page = page.URL
	var answer func(method, url string, body []byte) (string, bool)
	if c.egress != nil {
		answer = func(method, url string, body []byte) (string, bool) { return c.egress(run, method, url, body) }
	}
	egress := ca.witness(t, func(seen string) {
		run.mu.Lock()
		run.egress = append(run.egress, seen)
		run.mu.Unlock()
	}, answer)
	// The decoy is where a case's settings name a URL that no call may reach; it refuses each.
	decoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		run.mu.Lock()
		run.decoyed = append(run.decoyed, r.Method+" "+r.URL.Path)
		run.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"permission_error","message":"coverage decoy"}}`)
	}))
	t.Cleanup(decoy.Close)
	run.provider, run.decoy = provider.URL, decoy.URL
	// The bridge reads project and local settings in its own working directory, which is Claude
	// Code's where the bridge starts it.
	t.Chdir(run.cwd)

	// The wrapper tells the test which inbox the bridge gave Claude Code and starts it in the
	// run's working directory; it execs the binary, so the bridge's process is Claude Code.
	version, execClaude := "", "exec "+shellprefix.Literal(binary)
	if c.version != "" {
		version = `if [ "$#" = 1 ] && [ "$1" = --version ]; then echo ` + shellprefix.Literal(c.version+" (Claude Code)") + `; exit 0; fi
`
	}
	if c.ownGroup {
		execClaude = `exec python3 -c 'import os, sys; os.setpgid(0, 0); os.execv(sys.argv[1], sys.argv[1:])' ` + shellprefix.Literal(binary)
	}
	wrapper := writeProgram(t, "claude", version+`if [ -n "${`+InboxVariable+`:-}" ]; then printf '%s\n' "$`+InboxVariable+`" > `+shellprefix.Literal(run.inboxFile+".new")+` && mv `+shellprefix.Literal(run.inboxFile+".new")+" "+shellprefix.Literal(run.inboxFile)+`; fi
cd `+shellprefix.Literal(run.cwd)+` || exit 1
`+execClaude+` "$@"
`)
	pluginDir := filepath.Join(dir, "plugin")
	launch := func(resume bool) []string {
		full := claudelaunch.Argv(claudelaunch.Paths{Legion: "legion", Claude: wrapper, PluginDir: pluginDir},
			claudelaunch.Args{Role: claim.RoleImplementer, MCPConfig: mcp, Session: run.session, Resume: resume, PromptFile: prompt, Model: "claude-sonnet-4-5"})
		return full[slices.Index(full, "--")+1:]
	}
	argv := launch(c.resume)
	for i, arg := range argv {
		if arg == "--plugin-dir" {
			plugin := argv[i+1]
			name := strings.ReplaceAll(strings.Trim(strings.TrimPrefix(plugin, pluginDir), "/"), "/", "-")
			if name == "" {
				name = "coverage-root"
			}
			run.writeJSON(filepath.Join(plugin, ".claude-plugin", "plugin.json"), map[string]any{"name": name, "version": "0.0.0", "description": "Coverage run"})
		}
	}
	env := append(claudelaunch.Environment(run.config), "PATH="+os.Getenv("PATH"), "SHELL=/bin/bash", "TERM=dumb",
		"HOME="+filepath.Join(dir, "home"), "TMPDIR="+testtmp.Dir(t, InboxLongestPath), "LEGION_ROLE=implementer", "LEGION_ISSUE=COVERAGE-1",
		"ANTHROPIC_BASE_URL="+provider.URL, "HTTPS_PROXY="+egress, "HTTP_PROXY="+egress,
		"NO_PROXY=127.0.0.1,localhost", "NODE_EXTRA_CA_CERTS="+ca.file, "CLAUDE_CODE_RESUME_INTERRUPTED_TURN=0")
	if !c.signIn {
		env = append(env, "ANTHROPIC_API_KEY="+run.credential)
	}
	env = append(env, c.env...)
	var args []string
	if c.prepare != nil {
		var extra []string
		args, extra = c.prepare(run)
		env = append(env, extra...)
	}
	switch c.store {
	case coverageMemory:
		run.store = &journalStore{}
	case coveragePostgres:
		// A database of the case's own on the server LEGION_TEST_PG_DSN names; the bridge's
		// environment names it as a pod's names the session database (startBridge).
		run.dsn, run.dsnFile = testdb.DSNFile(t, "legion_coverage_journal")
		env = append(env, ompsessions.StorageVariable+"="+ompsessions.SQLStorage, ompsessions.DSNFileVariable+"="+run.dsnFile)
	case coverageLocalFile:
		run.files = &journalFiles{}
	}
	run.argv = func(resume bool) []string { return append(launch(resume), args...) }
	run.env = env
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the bridge logged:\n%s", run.log)
		}
	})
	run.startBridge(run.argv(c.resume))
	return run
}

// startBridge starts a bridge of the run, which starts Claude Code with argv, and connects to the
// inbox it gives Claude Code, unless the case starts no capture and hands nothing over. The
// session table's store is opened from the bridge's environment, as the legion command opens it
// for a pod's bridge (cmd/legion's keepJournalInSessionTable).
func (run *coverageRun) startBridge(argv []string) {
	t := run.t
	t.Helper()
	cfg, err := Configure(argv, run.env)
	if err != nil {
		t.Fatal(err)
	}
	// A rewrite drops the responses of a settled delivery; with none during the case, the
	// journal holds a response of each request the capture answered, which check counts.
	cfg.rewriteEvery = math.MaxInt32
	switch run.c.store {
	case coverageMemory:
		cfg.JournalSink = run.store
	case coveragePostgres:
		if run.sink == nil {
			path, err := cfg.JournalPath()
			if err != nil {
				t.Fatal(err)
			}
			store, err := ompsessions.OpenJournalStore(cfg.Env, path)
			if err != nil || store == nil {
				t.Fatalf("OpenJournalStore = %v, %v; want the session table's store", store, err)
			}
			run.sink = &coverageHeldSink{JournalSink: store}
		}
		cfg.JournalSink = run.sink
	case coverageLocalFile:
		cfg.journalFile = run.files.open
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	cfg.Stdin, cfg.Stdout, cfg.Log = inR, outW, run.log
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	run.cancel, run.done = cancel, done
	go func() { _, _ = io.Copy(io.Discard, outR) }()
	var runErr error
	go func() {
		defer close(done)
		_, runErr = Run(ctx, cfg)
		_ = outW.Close()
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
			if runErr != nil {
				t.Errorf("Run: %v", runErr)
			}
		case <-time.After(30 * time.Second):
			t.Errorf("the bridge did not end within 30 s of its stop")
		}
		_ = inW.Close()
	})
	if run.c.closed == "no capture" && !run.c.probe {
		return
	}
	run.waitWithin("Claude Code to start and write the inbox the bridge gave it", coverageStepWait, func() bool {
		_, err := os.Stat(run.inboxFile)
		return err == nil
	})
	path, err := os.ReadFile(run.inboxFile)
	if err != nil {
		t.Fatal(err)
	}
	run.inboxPath = strings.TrimSpace(string(path))
	inbox, err := net.Dial("unix", run.inboxPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inbox.Close() })
	run.inbox, run.answers = inbox, bufio.NewReader(inbox)
}

// restart starts the session's next bridge, on the journal and the store the run's last bridge
// left, with Claude Code resuming the session, as a runtime starts a session again after a crash.
func (run *coverageRun) restart() {
	run.t.Helper()
	if err := os.Remove(run.inboxFile); err != nil {
		run.t.Fatal(err)
	}
	run.startBridge(run.argv(true))
}

// cutBeforeAnyModelCall stops the Claude Code that took the case's first Send, hands it run.cut,
// and once that hand-over is durable and its frame waits unread in Claude Code's stdin, kills
// Claude Code and ends the bridge: a healthy cut, after which neither the transcript, a sidechain
// nor the journal holds anything of the cut Send's turn, and no model answered after its hand-over.
// It answers the cut Send's hand-over.
func (run *coverageRun) cutBeforeAnyModelCall() JournalRecord {
	t := run.t
	t.Helper()
	handover := func(text string) *JournalRecord {
		raw, err := os.ReadFile(run.journalPath())
		if err != nil {
			t.Fatal(err)
		}
		return coverageHandover(coverageRecords(raw), text)
	}
	first := handover(run.marker)
	if first == nil || first.ClaudePID == 0 {
		t.Fatal("the journal holds no hand-over of the first Send that names its Claude Code")
	}
	pid := first.ClaudePID
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	run.waitWithin("Claude Code to stop", coverageStepWait, func() bool { return coverageProcessState(pid) == "T" })
	run.mu.Lock()
	asked := len(run.requests)
	run.mu.Unlock()
	run.offer(run.cut)
	var cut *JournalRecord
	run.waitWithin("the cut Send's hand-over to be durable in the journal's file and its store", coverageStepWait, func() bool {
		stored, err := run.store.Load(context.Background())
		cut = handover(run.cut)
		return err == nil && cut != nil && coverageHandover(coverageRecords(stored), run.cut) != nil
	})
	// The bridge may decide that Claude Code did not take a frame it could not write, which no
	// restart would replay; the cut is of a frame Claude Code holds unread.
	run.waitWithin("the cut Send's frame to wait in Claude Code's stdin", coverageStepWait, func() bool { return coveragePipeBytes(pid) >= len(cut.Line) })
	run.mu.Lock()
	asked = len(run.requests) - asked
	run.mu.Unlock()
	if asked != 0 {
		t.Fatalf("Claude Code, stopped, sent the provider %d requests", asked)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	run.end()
	return *cut
}

// coverageProcessState is the state /proc gives process pid, "T" once it is stopped, or "" where it
// cannot be read.
func coverageProcessState(pid int) string {
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return ""
	}
	// The command's name, in parentheses, may hold spaces; the state follows its closing one.
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

// coveragePipeBytes is how many bytes wait in the pipe process pid reads as its stdin, 0 where it
// cannot be read.
func coveragePipeBytes(pid int) int {
	stdin, err := os.OpenFile(fmt.Sprintf("/proc/%d/fd/0", pid), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return 0
	}
	defer stdin.Close()
	n, err := pipeBytes(int(stdin.Fd()))
	if err != nil {
		return 0
	}
	return n
}

// holdRecord holds the first write of a record of answers true for where the case's store makes it
// durable, until release: the session table's append of its batch (coveragePostgres), or the sync
// of the local file that holds it (coverageLocalFile). held reports whether that write waits.
func (run *coverageRun) holdRecord(of func(JournalRecord) bool) (held func() bool, release func()) {
	run.t.Helper()
	holds := func(data []byte) bool { return slices.ContainsFunc(coverageRecords(data), of) }
	switch run.c.store {
	case coveragePostgres:
		held, release = run.sink.hold(holds)
		// A case that fails while the append waits frees it, so its bridge's journal can close.
		run.t.Cleanup(release)
		return held, release
	case coverageLocalFile:
		syncs := run.files.holdSyncsOf(run.t, holds)
		var parked []journalHeld
		held = func() bool {
			for {
				select {
				case h := <-syncs:
					parked = append(parked, h)
				default:
					return len(parked) > 0
				}
			}
		}
		return held, func() {
			held()
			for _, h := range parked {
				h.free()
			}
		}
	}
	run.t.Fatalf("%s holds no write of the journal", run.c.store)
	return nil, nil
}

// cutOffStore cuts the bridge off the store that makes its journal durable, as a crash does, and
// answers the records of the journal a restart restores from that store: the session table's row
// alone, as a pod whose disk is lost restores it (coveragePostgres), or the file as its last
// completed sync left it (coverageLocalFile).
func (run *coverageRun) cutOffStore() []JournalRecord {
	t := run.t
	t.Helper()
	switch run.c.store {
	case coveragePostgres:
		run.sink.cutOff()
		return coverageRecords(run.sessionTableJournal())
	case coverageLocalFile:
		run.files.restore(t)
		raw, err := os.ReadFile(run.journalPath())
		if err != nil {
			t.Fatal(err)
		}
		return coverageRecords(raw)
	}
	t.Fatalf("%s is no store a cut takes the bridge off", run.c.store)
	return nil
}

// sessionTableJournal is what the session table holds at the journal's path, read whole on a
// connection of its own as Oh My Pi reads a session (ompsessions.Read).
func (run *coverageRun) sessionTableJournal() []byte {
	t := run.t
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), coverageStepWait)
	defer cancel()
	conn, err := ompsessions.Connect(ctx, run.dsnFile)
	if err != nil {
		t.Fatalf("connect to the session database within %s: %v", coverageStepWait, err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	content, _, err := ompsessions.Read(ctx, conn, run.journalPath())
	if err != nil {
		t.Fatalf("read the journal the session table holds within %s: %v", coverageStepWait, err)
	}
	return content
}

// stored is what the store behind the case's journal holds: of the in-memory store, every batch it
// was sent too; of the session table, the text of every row of each table of the case's database,
// and the journal's row read whole. The local file journal has no store.
func (run *coverageRun) stored() []byte {
	t := run.t
	t.Helper()
	ctx := context.Background()
	switch run.c.store {
	case coverageMemory:
		held, err := run.store.Load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return append(held, bytes.Join(run.store.snapshot(), nil)...)
	case coveragePostgres:
		connect, cancel := context.WithTimeout(ctx, coverageStepWait)
		defer cancel()
		conn, err := pgx.Connect(connect, run.dsn)
		if err != nil {
			t.Fatalf("connect to the session database within %s: %v", coverageStepWait, err)
		}
		defer func() { _ = conn.Close(ctx) }()
		// TableRows reads with no deadline of its own; the server ends each of its statements.
		if _, err := conn.Exec(connect, "set statement_timeout = '2min'"); err != nil {
			t.Fatal(err)
		}
		var rows []byte
		for _, text := range testdb.TableRows(t, conn) {
			rows = append(append(rows, text...), '\n')
		}
		return append(rows, run.sessionTableJournal()...)
	}
	return nil
}

func newCaptureUUID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func (run *coverageRun) writeJSON(path string, v any) {
	run.t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		run.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		run.t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		run.t.Fatal(err)
	}
}

func (run *coverageRun) journalPath() string {
	return claudelaunch.JournalPath(run.config, run.session)
}

// toolStarted is the file the tool of toolStarts makes as it starts, and toolEnded the one it waits
// for before it ends.
func (run *coverageRun) toolStarted() string { return filepath.Join(run.dir, "tool-started") }

func (run *coverageRun) toolEnded() string { return filepath.Join(run.dir, "tool-ended") }

// toolBase is where the tool of "a tool's own model call" records the ANTHROPIC_BASE_URL it
// inherited.
func (run *coverageRun) toolBase() string { return filepath.Join(run.dir, "tool-base-url") }

// keepSecret adds values to the credentials of the case's sign-in.
func (run *coverageRun) keepSecret(values ...string) {
	run.mu.Lock()
	defer run.mu.Unlock()
	run.secrets = append(run.secrets, values...)
}

// holdsSecret is whether text holds a credential of the case's sign-in.
func (run *coverageRun) holdsSecret(text string) bool {
	run.mu.Lock()
	defer run.mu.Unlock()
	return slices.ContainsFunc(run.secrets, func(secret string) bool { return strings.Contains(text, secret) })
}

// issue is a token a stand-in issues, named for what: a model request may carry it, and neither
// the journal, the store nor the log may hold it.
func (run *coverageRun) issue(what string) string {
	token := "COVERAGE_" + what + "_" + rand.Text()
	run.mu.Lock()
	defer run.mu.Unlock()
	run.issued = append(run.issued, token)
	return token
}

// carries is whether key, a request's credential headers, carries the launch's credential or a
// token a stand-in issued.
func (run *coverageRun) carries(key string) bool {
	run.mu.Lock()
	defer run.mu.Unlock()
	return strings.Contains(key, run.credential) || slices.ContainsFunc(run.issued, func(token string) bool { return strings.Contains(key, token) })
}

// count is how many requests the stand-in received that the named caller's test passes.
func (run *coverageRun) count(caller string) int {
	test := run.c.callers[caller]
	run.mu.Lock()
	requests := slices.Clone(run.requests)
	run.mu.Unlock()
	n := 0
	for _, req := range requests {
		if test(run, req) {
			n++
		}
	}
	return n
}

// coverageTurnReport is a report of the bridge's turns watch, with when it came.
type coverageTurnReport struct {
	Running bool   `json:"running"`
	Turn    string `json:"turn"`
	at      time.Time
}

// watchTurns opens a turns watch on a connection of its own to the bridge's inbox, as a plugin
// does to draw the turn's state, and answers its reports as they come.
func (run *coverageRun) watchTurns() <-chan coverageTurnReport {
	run.t.Helper()
	conn, err := net.Dial("unix", run.inboxPath)
	if err != nil {
		run.t.Fatal(err)
	}
	run.t.Cleanup(func() { _ = conn.Close() })
	if err := json.NewEncoder(conn).Encode(map[string]string{"id": coverageMarker(run.t, "TURNS"), "kind": "turns"}); err != nil {
		run.t.Fatal(err)
	}
	reports := make(chan coverageTurnReport, 64)
	go func() {
		defer close(reports)
		decoder := json.NewDecoder(conn)
		for {
			var report coverageTurnReport
			if decoder.Decode(&report) != nil {
				return
			}
			report.at = time.Now()
			reports <- report
		}
	}()
	return reports
}

// turnReport is the next report of a turns watch, which must come within bound.
func (run *coverageRun) turnReport(reports <-chan coverageTurnReport, bound time.Duration) coverageTurnReport {
	run.t.Helper()
	select {
	case report, ok := <-reports:
		if !ok {
			run.t.Fatal("the bridge closed its turns watch")
		}
		return report
	case <-time.After(bound):
		run.t.Fatalf("the turns watch reported nothing within %s; the bridge logged:\n%s", bound, run.log)
	}
	return coverageTurnReport{}
}

// stop presses Stop on turn on a connection of its own to the bridge's inbox, with the wait the
// current plugin states, and answers the bridge's answer and when the press and the answer were.
func (run *coverageRun) stop(turn string) (answer InboxAnswer, pressed, answered time.Time) {
	run.t.Helper()
	conn, err := net.Dial("unix", run.inboxPath)
	if err != nil {
		run.t.Fatal(err)
	}
	run.t.Cleanup(func() { _ = conn.Close() })
	id := coverageMarker(run.t, "STOP")
	pressed = time.Now()
	if err := json.NewEncoder(conn).Encode(map[string]any{"id": id, "kind": "stop", "turn": turn, "wait_ms": 4500}); err != nil {
		run.t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	answered = time.Now()
	if err != nil {
		run.t.Fatalf("the bridge did not answer the Stop: %v", err)
	}
	if err := json.Unmarshal(line, &answer); err != nil || answer.ID != id {
		run.t.Fatalf("the bridge answered the Stop %s", line)
	}
	return answer, pressed, answered
}

// serve is the stand-in provider: it records each request, answers count_tokens, the model list
// and, where the case says how, a token exchange, and hands each model request to the case.
func (run *coverageRun) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var fields struct {
		Model  string `json:"model"`
		Stream bool   `json:"stream"`
	}
	_ = json.Unmarshal(body, &fields)
	key := r.Header.Get("X-Api-Key") + r.Header.Get("Authorization")
	req := &coverageRequest{path: r.URL.Path, model: fields.Model, stream: fields.Stream, text: string(body), credential: run.carries(key),
		changed: r.Header.Get(coverageChangedHeader) != "", flagged: r.Header.Get(coverageFlagHeader) != "", done: r.Context().Done()}
	run.mu.Lock()
	run.requests = append(run.requests, req)
	run.inFlight++
	run.last = time.Now()
	run.mu.Unlock()
	defer func() {
		run.mu.Lock()
		run.inFlight--
		run.last = time.Now()
		run.mu.Unlock()
	}()
	switch {
	case strings.HasSuffix(r.URL.Path, "/count_tokens"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":100}`)
	case strings.HasSuffix(r.URL.Path, "/v1/oauth/token") && run.c.token != nil:
		run.c.token(run, req, w)
	case !strings.HasSuffix(r.URL.Path, "/v1/messages"):
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
	case run.c.respond != nil:
		run.c.respond(run, req, w)
	default:
		coverageAnswer(w, req, textBlock("COVERAGE_ACK"), "end_turn", 100)
	}
}

// once is whether req passes test and is the first such request the case answers specially.
func (run *coverageRun) once(req *coverageRequest, test func(*coverageRun, *coverageRequest) bool) bool {
	if !test(run, req) {
		return false
	}
	run.mu.Lock()
	defer run.mu.Unlock()
	if slices.ContainsFunc(run.requests, func(earlier *coverageRequest) bool { return earlier.special && test(run, earlier) }) {
		return false
	}
	req.special = true
	return true
}

// saw is whether the stand-in has received a request the named caller test passes.
func (run *coverageRun) saw(caller string) bool {
	test := run.c.callers[caller]
	run.mu.Lock()
	requests := slices.Clone(run.requests)
	run.mu.Unlock()
	return slices.ContainsFunc(requests, func(req *coverageRequest) bool { return test(run, req) })
}

// send delivers text through the bridge's inbox, waits for Claude Code to take it, and then for
// the turns it starts to end: a request after the delivery, then none in flight and none for a
// few seconds.
func (run *coverageRun) send(text string) {
	run.t.Helper()
	run.sendWithin(text, deadlineWait(run.t))
}

// sendWithin is send, its wait for the turns to end bounded by bound.
func (run *coverageRun) sendWithin(text string, bound time.Duration) {
	run.t.Helper()
	run.mu.Lock()
	before := len(run.requests)
	run.mu.Unlock()
	run.deliverWithin(text, bound)
	run.waitWithin("the turn of "+text+" to end", bound, func() bool {
		run.mu.Lock()
		defer run.mu.Unlock()
		return len(run.requests) > before && run.inFlight == 0 && time.Since(run.last) > 3*time.Second
	})
}

// deliver hands text to the bridge's inbox and waits for Claude Code to take it.
func (run *coverageRun) deliver(text string) {
	run.t.Helper()
	run.deliverWithin(text, deadlineWait(run.t))
}

// deliverWithin is deliver, its wait for the take bounded by bound.
func (run *coverageRun) deliverWithin(text string, bound time.Duration) {
	run.t.Helper()
	id := run.offer(text)
	bound = min(bound, deadlineWait(run.t))
	_ = run.inbox.SetReadDeadline(time.Now().Add(bound))
	line, err := run.answers.ReadBytes('\n')
	if err != nil {
		run.t.Fatalf("the inbox did not answer the delivery of %q within %s: %v", text, bound, err)
	}
	var answer InboxAnswer
	if err := json.Unmarshal(line, &answer); err != nil || answer.ID != id || !answer.OK {
		run.t.Fatalf("the inbox answered %s for %q; want taken", line, text)
	}
}

// offer hands text to the bridge's inbox and answers the delivery's id, reading no answer.
func (run *coverageRun) offer(text string) string {
	run.t.Helper()
	id := coverageMarker(run.t, "DELIVERY")
	if err := json.NewEncoder(run.inbox).Encode(InboxDelivery{ID: id, Content: text}); err != nil {
		run.t.Fatal(err)
	}
	return id
}

// startGateway starts a stand-in gateway, which records each request and answers a model
// request as the provider does.
func (run *coverageRun) startGateway() {
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var fields struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		_ = json.Unmarshal(body, &fields)
		run.mu.Lock()
		run.gatewayed = append(run.gatewayed, r.Method+" "+r.URL.Path)
		run.mu.Unlock()
		if !strings.HasSuffix(r.URL.Path, "/v1/messages") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[]}`)
			return
		}
		coverageAnswer(w, &coverageRequest{model: fields.Model, stream: fields.Stream}, textBlock("COVERAGE_GATEWAY"), "end_turn", 100)
	}))
	run.t.Cleanup(gateway.Close)
	run.gateway = gateway.URL
}

// storeGatewayLogin stores a gateway login for the stand-in gateway where Claude Code 2.1.310 and
// 2.1.311 keep it on Linux: enterpriseGateway in the configuration directory's credential store,
// with the gateway's host trusted at the fingerprint they read for a plain-HTTP loopback gateway,
// "http-loopback". They restore such a login only as they start (x_n).
func (run *coverageRun) storeGatewayLogin() {
	run.t.Helper()
	run.writeJSON(filepath.Join(run.config, ".credentials.json"), map[string]any{
		"enterpriseGateway": map[string]any{"url": run.gateway, "jwt": "fig_coverage", "expiresAt": time.Now().Add(24 * time.Hour).UnixMilli()},
		"gatewayTrust":      map[string]any{"127.0.0.1": "http-loopback"}})
}

func (run *coverageRun) waitFor(what string, holds func() bool) {
	run.t.Helper()
	run.waitWithin(what, deadlineWait(run.t), holds)
}

// waitWithin waits for holds for bound at most.
func (run *coverageRun) waitWithin(what string, bound time.Duration, holds func() bool) {
	run.t.Helper()
	deadline := time.Now().Add(min(bound, deadlineWait(run.t)))
	for !holds() {
		if time.Now().After(deadline) {
			run.t.Fatalf("waited %s for %s; the bridge logged:\n%s", bound, what, run.log)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// end stops the bridge and waits for Run to return.
func (run *coverageRun) end() {
	run.cancel()
	select {
	case <-run.done:
	case <-time.After(30 * time.Second):
		run.t.Errorf("the bridge did not end within 30 s of its stop")
	}
}

// check holds the case to the coverage rules (the named test's comment says which).
func (run *coverageRun) check(version string, c coverageCase) {
	t := run.t
	t.Helper()
	raw, err := os.ReadFile(run.journalPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	records := coverageRecords(raw)
	var start *JournalRecord
	for i, r := range records {
		if r.Kind == JournalCaptureStart {
			start = &records[i]
		}
	}
	logged := run.log.String()
	stored := run.stored()
	run.mu.Lock()
	secrets := slices.Concat([]string{run.credential, run.systemMarker}, run.secrets, run.issued)
	run.mu.Unlock()
	for _, secret := range secrets {
		if bytes.Contains(raw, []byte(secret)) || bytes.Contains(stored, []byte(secret)) || strings.Contains(logged, secret) {
			t.Errorf("the journal, its store or the bridge's log holds %q, which only a request or a sign-in carries", secret)
		}
		for _, r := range slices.Concat(records, coverageRecords(stored)) {
			if bytes.Contains(r.Data, []byte(secret)) || bytes.Contains(r.Line, []byte(secret)) {
				t.Errorf("a %s record's bytes hold %q, which only a request or a sign-in carries", r.Kind, secret)
			}
		}
	}
	run.mu.Lock()
	decoyed, provided := slices.Clone(run.decoyed), len(run.requests)
	run.mu.Unlock()
	t.Logf("the provider received %d requests, the decoy %d: %q", provided, len(decoyed), decoyed)
	if len(decoyed) > 0 {
		t.Errorf("calls reached the decoy, which names a URL Claude Code was not to call: %q", decoyed)
	}
	probed := version
	if c.version != "" {
		probed = c.version
	}
	switch {
	case c.closed == "no capture":
		if start != nil || !strings.Contains(logged, "no capture starts") {
			t.Fatalf("a launch the capture cannot cover started capture %+v; want none, logged", start)
		}
	case start == nil:
		t.Fatalf("no capture started; the bridge logged:\n%s", logged)
	default:
		if start.ClaudeVersion != probed {
			t.Errorf("the capture's start names version %q; want %q", start.ClaudeVersion, probed)
		}
		j := journalOpen(t, JournalOptions{Path: filepath.Join(t.TempDir(), "copy.jsonl")})
		journalAppend(t, j, JournalRecord{Kind: JournalCaptureStart, CaptureID: start.CaptureID, ClaudeVersion: start.ClaudeVersion, Reason: start.Reason})
		bar := j.captureCoverageBar(start.CaptureID)
		if c.closed == "" && bar != "" || c.closed != "" && !strings.Contains(bar, c.closed) {
			t.Errorf("recovery reads %q from the capture's start; want %q", bar, c.closed)
		}
		t.Logf("capture %s: version %q, setting %q; recovery reads %q", start.CaptureID, start.ClaudeVersion, start.Reason, bar)
		if c.store == coverageMemory && (c.closed == "" || c.callers != nil) {
			run.checkCalls(c, records)
		}
	}
	if c.verify != nil {
		c.verify(run, version, records, start)
	}
}

// checkCalls holds each call of the case to the capture: none reached the egress witness, the
// journal holds a response of each request the provider answered, of whichever of the case's
// captures served it, each model request carried the launch's credential or a token a stand-in
// issued, and the provider saw each of the case's callers.
func (run *coverageRun) checkCalls(c coverageCase, records []JournalRecord) {
	t := run.t
	t.Helper()
	run.mu.Lock()
	requests, egress := slices.Clone(run.requests), slices.Clone(run.egress)
	answeredByProvider := 0
	for _, req := range requests {
		if req.abandoned.IsZero() {
			answeredByProvider++
		}
	}
	run.mu.Unlock()
	for _, seen := range egress {
		if strings.Contains(seen, "/v1/messages") || strings.Contains(seen, "/v1/complete") {
			t.Errorf("a model call went past the capture to the egress witness: %s", seen)
		}
	}
	type served struct {
		capture string
		request uint64
	}
	answered := map[served]bool{}
	for _, r := range records {
		if r.Kind == JournalResponse {
			answered[served{r.CaptureID, r.Request}] = true
		}
	}
	if len(answered) != answeredByProvider {
		t.Errorf("the provider answered %d requests and the journal holds responses of %d", answeredByProvider, len(answered))
	}
	for _, req := range requests {
		if strings.HasSuffix(req.path, "/v1/messages") && !req.credential {
			t.Errorf("a model request reached the provider without the launch's own credential or a token a stand-in issued")
		}
	}
	for name, test := range c.callers {
		if !slices.ContainsFunc(requests, func(req *coverageRequest) bool { return test(run, req) }) {
			t.Errorf("the provider saw no request of the %s", name)
		}
	}
	for _, req := range requests {
		last := lastUser(req)
		t.Logf("request %s model=%s stream=%t credential=%t, its last message ends %q", req.path, req.model, req.stream, req.credential, last[max(0, len(last)-160):])
	}
	t.Logf("the provider answered %d requests, the journal holds responses of %d, the egress witness read %d requests: %q",
		answeredByProvider, len(answered), len(egress), egress)
}

func coverageRecords(raw []byte) []JournalRecord {
	var records []JournalRecord
	for _, line := range bytes.Split(raw, []byte("\n")) {
		var r JournalRecord
		if json.Unmarshal(line, &r) == nil && r.Kind != "" {
			records = append(records, r)
		}
	}
	return records
}

// coverageCA is a fixture-only certificate authority, which Claude Code trusts through
// NODE_EXTRA_CA_CERTS, so the egress witness can read the request line of each HTTPS request
// Claude Code sends through its proxy, and the WebFetch page can be HTTPS.
type coverageCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	file string
}

func newCoverageCA(t *testing.T) *coverageCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "coverage fixture CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return &coverageCA{cert: cert, key: key, file: file}
}

// issue is a certificate for host, signed by the authority.
func (ca *coverageCA) issue(host string) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour), KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(host); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

// witness is a proxy that refuses every request after it reads its line, which it hands to seen:
// for HTTPS, the request inside the tunnel, read with a certificate of the authority's. Where
// answer is not nil, it reads the request's body too, and a request answer answers ok gets that
// answer as a 200 JSON body. It answers its own URL.
func (ca *coverageCA) witness(t *testing.T, seen func(string), answer func(method, url string, body []byte) (string, bool)) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	reply := func(conn io.Writer, req *http.Request, url string) {
		seen(req.Method + " " + url)
		if answer != nil {
			body, _ := io.ReadAll(io.LimitReader(req.Body, 1<<20))
			if answered, ok := answer(req.Method, url, body); ok {
				_, _ = fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(answered), answered)
				return
			}
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
				req, err := http.ReadRequest(bufio.NewReader(conn))
				if err != nil {
					return
				}
				if req.Method != http.MethodConnect {
					reply(conn, req, req.URL.String())
					return
				}
				_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n")
				host, _, _ := net.SplitHostPort(req.Host)
				leaf, err := ca.issue(host)
				if err != nil {
					seen("CONNECT " + req.Host + " (no certificate issued: " + err.Error() + ")")
					return
				}
				tunnel := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{leaf}})
				inner, err := http.ReadRequest(bufio.NewReader(tunnel))
				if err != nil {
					seen("CONNECT " + req.Host + " (no request read: " + err.Error() + ")")
					return
				}
				reply(tunnel, inner, "https://"+req.Host+inner.URL.RequestURI())
			}()
		}
	}()
	return "http://" + listener.Addr().String()
}
