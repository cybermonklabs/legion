package ohmypi_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/agentrun/ohmypi"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const conversation = "01a2c573-907b-73c1-982f-1973c7ba6c22"

// environment is the environment of a role that keeps its conversation in the sessions database, whose URL is in
// file.
func environment(home, file string) []string {
	return []string{"HOME=" + home, ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + file}
}

// prepare gives Oh My Pi for a test that does not read the conversation.
func prepare(t *testing.T) *ohmypi.OhMyPi {
	t.Helper()
	return prepareWith(t, "", environment(t.TempDir(), "/tmp/a7/sessions-url"))
}

func prepareWith(t *testing.T, sessions string, environment []string) *ohmypi.OhMyPi {
	t.Helper()
	program, err := ohmypi.Prepare(ohmypi.Settings{
		Program:     []string{"/opt/omp/bin/omp", "acp"},
		Environment: environment,
		Directory:   "/work",
		Socket:      "/tmp/a7/agent.sock",
		RoleText:    "/tmp/a7/role.md",
		Model:       "gateway/openai/gpt-5.4-nano",
		Sessions:    sessions,
	})
	if err != nil {
		t.Fatal(err)
	}
	return program
}

func TestCommandHoldsTheRolesSettings(t *testing.T) {
	t.Parallel()
	role := environment(t.TempDir(), "/tmp/a7/sessions-url")
	command := prepareWith(t, "", role).Command()
	want := []string{"/opt/omp/bin/omp", "acp", "--approval-mode", "yolo", "--append-system-prompt", "/tmp/a7/role.md", "--model", "gateway/openai/gpt-5.4-nano"}
	if !slices.Equal(command.Argv, want) || command.Directory != "/work" {
		t.Errorf("got the command %+v", command)
	}
	if !slices.Equal(command.Environment, append(role, "ENVOY_LAUNCHER_SOCKET=/tmp/a7/agent.sock")) {
		t.Errorf("got the environment %q", command.Environment)
	}
}

func TestTheSkillsAndTaskAgentsOfARoleInASharedHomeStandInADirectoryOfItsOwn(t *testing.T) {
	t.Parallel()
	const own = "/state/agents/a-claim/legion"
	program, err := ohmypi.Prepare(ohmypi.Settings{
		Program:     []string{"/opt/omp/bin/omp", "acp"},
		Environment: environment(t.TempDir(), "/tmp/a7/sessions-url"),
		RoleText:    "/tmp/a7/role.md",
		RoleFiles:   own,
	})
	if err != nil {
		t.Fatal(err)
	}
	if host, got := program.Skills(); host != "omp" || got != own+"/skills" {
		t.Errorf("the skills of %s go to %s, want %s/skills", host, got, own)
	}
	want := []string{"/opt/omp/bin/omp", "acp", "--approval-mode", "yolo", "--append-system-prompt", "/tmp/a7/role.md",
		"--extension", own, "--skill", own + "/skills"}
	if got := program.Command().Argv; !slices.Equal(got, want) {
		t.Errorf("the command is %q, want %q", got, want)
	}
}

func TestTheCommandAfterACompactionComesWithItsExtension(t *testing.T) {
	t.Parallel()
	role := environment(t.TempDir(), "/tmp/a7/sessions-url")
	program, err := ohmypi.Prepare(ohmypi.Settings{
		Program:     []string{"/opt/omp/bin/omp", "acp"},
		Environment: role,
		RoleText:    "/tmp/a7/role.md",

		AfterCompaction: "echo the goal",
		ExtensionFile:   "/tmp/a7/after-compaction.ts",
	})
	if err != nil {
		t.Fatal(err)
	}
	command := program.Command()
	if want := []string{"--extension", "/tmp/a7/after-compaction.ts"}; !slices.Equal(command.Argv[len(command.Argv)-2:], want) {
		t.Errorf("the command is %q, want %q at its end", command.Argv, want)
	}
	if want := "LEGION_AFTER_COMPACTION=echo the goal"; !slices.Contains(command.Environment, want) || !strings.Contains(ohmypi.Extension, "process.env.LEGION_AFTER_COMPACTION") {
		t.Errorf("the environment is %q, want %q, which the extension reads", command.Environment, want)
	}
}

// header is the first row of each conversation of Oh My Pi.
const header = `{"type":"session","version":3,"id":"` + conversation + `","timestamp":"2026-12-30T05:36:54.907Z","cwd":"/work"}`

func sessionFile(home string) string {
	return filepath.Join(home, ".omp", "agent", "sessions", "--work--", "2026-12-30T05-36-54-907Z_"+conversation+".jsonl")
}

// ways are the ways of the launcher to the conversation: in the sessions database by the URL in the file that the
// role reads, there by a URL of its own, or in the file in the home of the role.
var ways = map[string]func(*testing.T) (*ohmypi.OhMyPi, func(rows ...string)){
	"by the role's URL": func(t *testing.T) (*ohmypi.OhMyPi, func(rows ...string)) { return inTheDatabase(t, nil) },
	"by its own URL": func(t *testing.T) (*ohmypi.OhMyPi, func(rows ...string)) {
		return inTheDatabase(t, func(dsn string) string { return dsn })
	},
	"in its file": inAFile,
}

// inAPane is the program of a role whose files the launcher sees.
func inAPane(home string) (*ohmypi.OhMyPi, error) {
	return ohmypi.Prepare(ohmypi.Settings{
		Program:     []string{"/opt/omp/bin/omp", "acp"},
		Environment: []string{"HOME=" + home, ompsessions.StorageVariable + "=" + ompsessions.FileStorage},
		Directory:   "/work",
		SeesFiles:   true,
	})
}

// inAFile is inTheDatabase for a conversation in a file, in a home whose directory of Oh My Pi is a symlink.
func inAFile(t *testing.T) (*ohmypi.OhMyPi, func(rows ...string)) {
	t.Helper()
	home := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(home, ".omp")); err != nil {
		t.Fatal(err)
	}
	program, err := inAPane(home)
	if err != nil {
		t.Fatal(err)
	}
	path := sessionFile(home)
	return program, func(rows ...string) {
		t.Helper()
		flag := os.O_APPEND
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			rows = append([]string{header}, rows...)
		}
		if len(rows) == 0 {
			return
		}
		if rows[0] == header {
			flag = os.O_TRUNC
		}
		err := os.MkdirAll(filepath.Dir(path), 0o700)
		if err != nil {
			t.Error(err)
			return
		}
		file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|flag, 0o600)
		if err != nil {
			t.Error(err)
			return
		}
		_, err = file.WriteString(strings.Join(rows, "\n") + "\n")
		if err := errors.Join(err, file.Close()); err != nil {
			t.Error(err)
		}
	}
}

// inTheDatabase keeps the conversation in a sessions database, and gives the way to add rows to it. Rows that
// begin with the header take the place of the whole conversation. With url, the launcher gets its own URL of
// the database, which url makes from the real one, and the file that the role reads holds a URL that only the
// role can use.
func inTheDatabase(t *testing.T, url func(dsn string) string) (*ohmypi.OhMyPi, func(rows ...string)) {
	t.Helper()
	home := t.TempDir()
	dsn, file := testdb.DSNFile(t, "ohmypi")
	ctx := context.Background()
	conn, err := ompsessions.ConnectURL(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if err := ompsessions.CreateTables(ctx, conn); err != nil {
		t.Fatal(err)
	}
	sessions := ""
	if url != nil {
		sessions, file = url(dsn), filepath.Join(t.TempDir(), ompsessions.DSNFileName)
		role := ompsessions.Endpoint{SocketDir: "/var/run/legion/private/generation-1", Database: "sessions", User: "legion"}.AgentURL()
		if err := os.WriteFile(file, []byte(role), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	program := prepareWith(t, sessions, environment(home, file))
	saved := ompsessions.Absent
	return program, func(rows ...string) {
		t.Helper()
		if saved == ompsessions.Absent {
			rows = append([]string{header}, rows...)
		}
		if len(rows) == 0 {
			return
		}
		content := []byte(strings.Join(rows, "\n") + "\n")
		if rows[0] == header {
			err = ompsessions.Replace(ctx, conn, sessionFile(home), saved, content, time.Now())
			saved = 0
		} else {
			err = ompsessions.Append(ctx, conn, sessionFile(home), saved, content, time.Now())
		}
		saved += int64(len(content))
		if err != nil {
			t.Error(err)
		}
	}
}

const (
	question = `{"type":"message","id":"205cda59","parentId":"25e7a86b","timestamp":"2026-12-30T05:36:55.903Z","runtime":{"version":"18.18.6"},"message":{"role":"user","content":[{"type":"text","text":"What is the role word?"}],"attribution":"user","timestamp":1798609015629}}`
	mixed    = `{"type":"message","id":"b653de91","parentId":"8fdec0ff","timestamp":"2026-12-30T05:36:57.283Z","message":{"role":"user","content":[{"type":"text","text":"Say PICTURE only.\n\nThe note.\n\n  Second text."},{"type":"image","data":"UklGRoIA","mimeType":"image/webp"}],"attribution":"user"}}`
	steered  = `{"type":"message","id":"9d930ff7","parentId":"0f138519","timestamp":"2026-12-30T05:37:02.219Z","message":{"role":"user","content":[{"type":"text","text":"Say also the word STEER."}],"steering":true,"attribution":"user"}}`
	own      = `{"type":"message","id":"aaaaaaaa","timestamp":"2026-12-30T05:37:03.000Z","message":{"role":"user","content":[{"type":"text","text":"The job ended."}],"attribution":"agent"}}`
	shorter  = `{"type":"compaction","id":"86168235","parentId":"39d28bb6","timestamp":"2026-12-30T05:37:04.887Z","summary":"No prior history."}`

	earlier = `{"type":"message","id":"a0","message":{"role":"assistant","content":[{"type":"text","text":"A long answer from before."}],"model":"another","usage":{"cost":{"total":4}},"stopReason":"error","errorStatus":400,"errorMessage":"an old failure"}}`

	good    = `{"type":"message","id":"a1","message":{"role":"assistant","model":"openai/gpt-5.4-nano","usage":{"cost":{"input":0.25,"total":0.5}},"stopReason":"toolUse"}}`
	better  = `{"type":"message","id":"a2","message":{"role":"assistant","model":"openai/gpt-5.4-nano","usage":{"cost":{"total":0.25}},"stopReason":"stop"}}`
	failed  = `{"type":"message","id":"207c40e1","message":{"role":"assistant","content":[],"model":"openai/gpt-5.4-nano","usage":{"cost":{"input":0,"total":0}},"stopReason":"error","errorStatus":400,"errorId":400,"errorMessage":"400 scripted failure (type=invalid_request_error)"}}`
	refused = `{"type":"message","id":"c3","message":{"role":"assistant","content":[],"model":"openai/gpt-5.4-nano","usage":{"cost":{"total":0.25}},"stopReason":"error","errorId":0,"stopDetails":{"type":"refusal"},"errorMessage":"Refusal (cyber): This request breaks the policy."}}`
	policy  = `{"type":"message","id":"c6","message":{"role":"assistant","content":[],"model":"openai/gpt-5.4-nano","usage":{"cost":{"total":0.25}},"stopReason":"error","errorId":0,"stopDetails":{"type":"refusal"},"errorMessage":"Refusal (cyber): This request was refused by policy."}}`
	cut     = `{"type":"message","id":"c4","message":{"role":"assistant","content":[],"model":"openai/gpt-5.4-nano","usage":{"cost":{"total":0}},"stopReason":"error","errorStatus":503,"errorId":135168,"errorMessage":"503 upstream connect error: Connection refused"}}`
	again   = `{"type":"custom","id":"c5","parentId":"c4","timestamp":"2026-12-30T05:37:05.000Z","customType":"retry-replaced-turn","data":{"entryId":"c4","dropped":true}}`
	filter  = `{"type":"message","id":"c7","message":{"role":"assistant","content":[],"model":"openai/gpt-5.4-nano","usage":{"cost":{"total":0.25}},"stopReason":"error","errorMessage":"Provider finish_reason: content_filter","errorId":36864}}`
	shed    = `{"type":"message","id":"c8","message":{"role":"assistant","content":[],"model":"openai/gpt-5.4-nano","usage":{"cost":{"total":0}},"stopReason":"error","errorStatus":429,"errorId":135168,"errorMessage":"429 rate_limit_error: Anthropic refused high calls in two or more minutes in a row"}}`
	cooling = `{"type":"message","id":"c9","message":{"role":"assistant","content":[],"model":"openai/gpt-5.4-nano","usage":{"cost":{"total":0}},"stopReason":"error","errorId":0,"errorMessage":"The route is cooling (error: 429 Anthropic refused high calls)."}}`
	full    = `{"type":"message","id":"e5","message":{"role":"assistant","content":[],"model":"openai/gpt-5.4-nano","usage":{"cost":{"total":0}},"stopReason":"error","errorStatus":400,"errorId":8388608,"errorMessage":"400 prompt is too long: 210000 tokens > 200000 maximum"}}`
	busy    = `{"type":"message","id":"5490cfdb","message":{"role":"assistant","content":[],"model":"openai/gpt-5.4-nano","usage":{"cost":{"input":0,"total":0}},"stopReason":"error","errorStatus":529,"errorMessage":"529 scripted failure"}}`
)

// answered is the error with which Oh My Pi 19 answers a prompt when the turn failed.
func answered(data string) error {
	return &acp.RequestError{Code: -32603, Message: "Internal error: Provider request failed", Data: json.RawMessage(data)}
}

func TestEndingOfATurn(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	const model = "openai/gpt-5.4-nano"
	ended := acp.PromptResponse{StopReason: acp.StopReasonEndTurn}
	cases := map[string]struct {
		rows     []string
		response acp.PromptResponse
		failure  error
		want     journal.Ending
	}{
		"a completed turn of two model calls": {
			rows: []string{question, good, better}, response: ended,
			want: journal.Ending{Reason: launcherwire.EndReasonCompleted, Model: model, CostUSD: 0.75},
		},
		"a refused request, which Oh My Pi calls an end of the turn": {
			rows: []string{question, good, failed}, response: ended,
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, CostUSD: 0.5, Error: journal.TurnError{Code: "400", Message: "400 scripted failure (type=invalid_request_error)", Retryable: &no}},
		},
		"an overloaded model": {
			rows: []string{question, busy}, response: ended,
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, Error: journal.TurnError{Code: "529", Message: "529 scripted failure", Retryable: &yes}},
		},
		"an error that Oh My Pi's own new try repaired": {
			rows: []string{question, busy, better}, response: ended,
			want: journal.Ending{Reason: launcherwire.EndReasonCompleted, Model: model, CostUSD: 0.25},
		},
		"a model that refused after it began to answer, of which Oh My Pi keeps no row": {
			rows: []string{question, good}, response: acp.PromptResponse{StopReason: acp.StopReasonRefusal},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, CostUSD: 0.5, Error: journal.TurnError{Code: journal.CodeModelRefused, Message: "the model refused the request", Retryable: &no}},
		},
		"a model that refused at once": {
			rows: []string{question, refused}, response: acp.PromptResponse{StopReason: acp.StopReasonRefusal},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, CostUSD: 0.25, Error: journal.TurnError{Code: journal.CodeModelRefused, Message: "Refusal (cyber): This request breaks the policy.", Retryable: &no}},
		},
		"a model whose answer its provider held back as sensitive, which Oh My Pi calls an end of the turn": {
			rows: []string{question, strings.NewReplacer(`"type":"refusal"`, `"type":"sensitive"`, "Refusal (cyber): This request breaks the policy.", "The answer was held back.").Replace(refused)}, response: ended,
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, CostUSD: 0.25, Error: journal.TurnError{Code: journal.CodeModelRefused, Message: "The answer was held back.", Retryable: &no}},
		},
		"a model that refused at once, twice, and Oh My Pi marks both answers as replaced": {
			rows: []string{question, refused, strings.Replace(again, `"entryId":"c4"`, `"entryId":"c3"`, 1),
				strings.NewReplacer(`"c3"`, `"d3"`, "Refusal (cyber)", "Retry budget exhausted after 1 retry: Refusal (cyber)").Replace(refused),
				strings.NewReplacer(`"id":"c5"`, `"id":"d5"`, `"entryId":"c4"`, `"entryId":"d3"`).Replace(again)},
			response: acp.PromptResponse{StopReason: acp.StopReasonRefusal},
			want:     journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, CostUSD: 0.5, Error: journal.TurnError{Code: journal.CodeModelRefused, Message: "Retry budget exhausted after 1 retry: Refusal (cyber): This request breaks the policy.", Retryable: &no}},
		},
		"a message for which Oh My Pi asked the model nothing, because it waits out a rate limit": {
			rows: []string{strings.Replace(question, `"205cda59"`, `"f1"`, 1)}, response: ended,
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Message: "Oh My Pi ended the turn without an answer of the model"}},
		},
		"a rate limit that Oh My Pi's own new try replaced, and then it asked the model nothing": {
			rows: []string{question, shed, strings.Replace(again, `"entryId":"c4"`, `"entryId":"c8"`, 1)}, response: ended,
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, Error: journal.TurnError{Code: "429", Message: "429 rate_limit_error: Anthropic refused high calls in two or more minutes in a row", Retryable: &yes}},
		},
		"a model that refused with that word": {
			rows: []string{question, policy}, response: acp.PromptResponse{StopReason: acp.StopReasonRefusal},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, CostUSD: 0.25, Error: journal.TurnError{Code: journal.CodeModelRefused, Message: "Refusal (cyber): This request was refused by policy.", Retryable: &no}},
		},
		"a refused connection, which Oh My Pi 18 calls a refusal": {
			rows: []string{question, cut}, response: acp.PromptResponse{StopReason: acp.StopReasonRefusal},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, Error: journal.TurnError{Code: "503", Message: "503 upstream connect error: Connection refused", Retryable: &yes}},
		},
		"a model that refused after it began to answer, after a refused connection that Oh My Pi's own new try passed": {
			rows: []string{question, cut, again}, response: acp.PromptResponse{StopReason: acp.StopReasonRefusal},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, Error: journal.TurnError{Code: journal.CodeModelRefused, Message: "the model refused the request", Retryable: &no}},
		},
		"a content filter": {
			rows: []string{question, filter}, response: acp.PromptResponse{StopReason: acp.StopReasonRefusal},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, CostUSD: 0.25, Error: journal.TurnError{Code: journal.CodeModelRefused, Message: "Provider finish_reason: content_filter", Retryable: &no}},
		},
		"a rate limit whose text says refused": {
			rows: []string{question, shed}, response: acp.PromptResponse{StopReason: acp.StopReasonRefusal},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, Error: journal.TurnError{Code: "429", Message: "429 rate_limit_error: Anthropic refused high calls in two or more minutes in a row", Retryable: &yes}},
		},
		"an error without a status whose text says refused": {
			rows: []string{question, cooling}, response: acp.PromptResponse{StopReason: acp.StopReasonRefusal},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, Error: journal.TurnError{Message: "The route is cooling (error: 429 Anthropic refused high calls)."}},
		},
		"a refused connection also in Oh My Pi's own new try": {
			rows: []string{question, cut, again, strings.Replace(cut, `"c4"`, `"d4"`, 1)}, response: acp.PromptResponse{StopReason: acp.StopReasonRefusal},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, Error: journal.TurnError{Code: "503", Message: "503 upstream connect error: Connection refused", Retryable: &yes}},
		},
		"a full context": {
			rows: []string{question, full}, response: ended,
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, Error: journal.TurnError{Code: journal.CodeContextOverflow, Message: "400 prompt is too long: 210000 tokens > 200000 maximum", Retryable: &no}},
		},
		"a cancelled turn": {
			rows: []string{question, good}, response: acp.PromptResponse{StopReason: acp.StopReasonCancelled},
			want: journal.Ending{Reason: launcherwire.EndReasonStopped, Model: model, CostUSD: 0.5},
		},
		"a refused prompt": {
			failure: errors.New("no model"),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Message: "no model"}},
		},
		"a rate limit, with which Oh My Pi 19 answers the prompt": {
			rows: []string{question, good, shed}, failure: answered(`{"message":"429 rate_limit_error: slow down","provider":"gateway","model":"gpt-5.4-nano","retryable":true,"httpStatus":429,"retryAtMs":1798693200000}`),
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, CostUSD: 0.5, Error: journal.TurnError{Code: "429", Message: "429 rate_limit_error: slow down", Retryable: &yes, RetryAt: time.UnixMilli(1798693200000).UTC()}},
		},
		"an overloaded model, with which Oh My Pi 19 answers the prompt": {
			rows: []string{question, busy}, failure: answered(`{"message":"529 scripted failure","provider":"gateway","model":"gpt-5.4-nano","retryable":true,"httpStatus":529}`),
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, Error: journal.TurnError{Code: "529", Message: "529 scripted failure", Retryable: &yes}},
		},
		"a refused request, with which Oh My Pi 19 answers the prompt": {
			rows: []string{question, failed}, failure: answered(`{"message":"400 scripted failure (type=invalid_request_error)","provider":"gateway","model":"gpt-5.4-nano","retryable":false,"httpStatus":400}`),
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, Error: journal.TurnError{Code: "400", Message: "400 scripted failure (type=invalid_request_error)", Retryable: &no}},
		},
		"a status that no new try repairs, of which Oh My Pi 19 says that one can": {
			failure: answered(`{"message":"404 the route comes back","retryable":true,"httpStatus":404}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "404", Message: "404 the route comes back", Retryable: &yes}},
		},
		"a refused login, which a person can repair": {
			failure: answered(`{"message":"401 the key is old","retryable":false,"httpStatus":401}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "401", Message: "401 the key is old"}},
		},
		"a full context, of which the error has only the status": {
			rows: []string{question, full}, failure: answered(`{"message":"400 prompt is too long: 210000 tokens > 200000 maximum","retryable":false,"httpStatus":400}`),
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, Error: journal.TurnError{Code: journal.CodeContextOverflow, Message: "400 prompt is too long: 210000 tokens > 200000 maximum", Retryable: &no}},
		},
		"a context that no model can hold, so Oh My Pi 19 asked none": {
			failure: answered(`{"message":"The context does not fit.","retryable":false,"code":"context_overflow","route":"openai/gpt-5.4-nano"}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: journal.CodeContextOverflow, Message: "The context does not fit.", Retryable: &no}},
		},
		"a policy that refused the request with a status": {
			failure: answered(`{"message":"400 refused by policy","retryable":false,"httpStatus":400,"code":"cyber_policy"}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: journal.CodeModelRefused, Message: "400 refused by policy", Retryable: &no}},
		},
		"models that all wait, so Oh My Pi 19 asked none": {
			failure: answered(`{"message":"Every model cools down.","retryable":true,"code":"model_cooldown","retryAtMs":1798693200000}`),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "model_cooldown", Message: "Every model cools down.", Retryable: &yes, RetryAt: time.UnixMilli(1798693200000).UTC()}},
		},
		"a conversation that Oh My Pi has closed, so it can run no further turn": {
			failure: &acp.RequestError{Code: -32002, Message: "Resource not found: " + conversation, Data: json.RawMessage(`{"uri":"` + conversation + `"}`)},
			want:    journal.Ending{Reason: launcherwire.EndReasonInterrupted},
		},
		"an error that says nothing of the model": {
			failure: &acp.RequestError{Code: -32602, Message: "Invalid params"},
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "-32602", Message: "Invalid params"}},
		},
		"a refused connection, beside a new try that replaced another answer": {
			rows: []string{question, cut, strings.Replace(again, `"entryId":"c4"`, `"entryId":"a0"`, 1)}, response: acp.PromptResponse{StopReason: acp.StopReasonRefusal},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, Error: journal.TurnError{Code: "503", Message: "503 upstream connect error: Connection refused", Retryable: &yes}},
		},
		"a turn that a person stopped after the model had failed": {
			rows: []string{question, busy}, response: acp.PromptResponse{StopReason: acp.StopReasonCancelled},
			want: journal.Ending{Reason: launcherwire.EndReasonStopped, Model: model},
		},
		"a command without the model": {
			response: ended,
			want:     journal.Ending{Reason: launcherwire.EndReasonCompleted},
		},
	}
	for way, open := range ways {
		for name, tc := range cases {
			t.Run(way+", "+name, func(t *testing.T) {
				t.Parallel()
				program, keep := open(t)
				keep(question, earlier, shorter)
				agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
				agent.Put(conversation, "an old message")
				if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), conversation); err != nil {
					t.Fatal(err)
				}
				keep(tc.rows...)
				got, err := json.Marshal(program.Ending(tc.response, tc.failure))
				if err != nil {
					t.Fatal(err)
				}
				want, err := json.Marshal(tc.want)
				if err != nil {
					t.Fatal(err)
				}
				if string(got) != string(want) {
					t.Errorf("got %s, want %s", got, want)
				}
			})
		}
	}
}

func TestATurnThatOhMyPiStartsItself(t *testing.T) {
	t.Parallel()
	const line = `{"sessionId":"` + conversation + `","turnId":"b2f1b0e2-6d0a-4a1e-9c7a-0a2d9d3e4f5b","moreWorkOwed":false,"stopReason":`
	for name, tc := range map[string]struct {
		rows   []string
		end    string
		reason launcherwire.EndReason
		code   string
	}{
		"that completes":    {rows: []string{better}, end: `"end_turn"}`, reason: launcherwire.EndReasonCompleted},
		"that a stop ended": {rows: []string{better}, end: `"cancelled"}`, reason: launcherwire.EndReasonStopped},
		"that failed, before its rows are written": {end: `"end_turn","error":{"code":-32603,"message":"529 scripted failure","data":{"httpStatus":529}}}`,
			reason: launcherwire.EndReasonFailed, code: "529"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, keep := inTheDatabase(t, nil)
			keep(question, good)
			agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
			agent.Put(conversation, "an old message")
			if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), conversation); err != nil {
				t.Fatal(err)
			}
			start := program.Extension("_omp/turn/start", json.RawMessage(`{"sessionId":"`+conversation+`","turnId":"b2f1b0e2-6d0a-4a1e-9c7a-0a2d9d3e4f5b","cause":"agent","detail":"async-result"}`))
			if !start.Running || start.Result {
				t.Errorf("the start of the turn says %+v", start)
			}
			keep(tc.rows...)
			if end := program.Extension("_omp/turn/end", json.RawMessage(line+tc.end)); !end.Result || end.Running {
				t.Errorf("the end of the turn says %+v", end)
			}
			if got := program.Ending(acp.PromptResponse{}, nil); got.Reason != tc.reason || got.Error.Code != tc.code || got.CostUSD != 0.25*float64(len(tc.rows)) {
				t.Errorf("the turn ended as %+v, want %s %s and what this turn alone cost", got, tc.reason, tc.code)
			}
			keep(strings.Replace(busy, `"type":"message",`, `"type":"message","timestamp":"2026-12-30T05:37:04.887Z",`, 1))
			if got := program.Ending(acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil); got.Reason != launcherwire.EndReasonCompleted {
				t.Errorf("the turn of the next prompt ended as %+v, by a late row of the turn before", got)
			}
		})
	}
}

// Without the first flag, Oh My Pi holds back each turn it starts itself until the next prompt. Without the second, it
// does not say that a call to another agent runs, so the launcher takes its time for that of a call of the model. Without
// the capability of subagents, nobody can read what a subagent said and did.
func TestOhMyPiIsAskedForItsOwnTurnsItsCallsToOtherAgentsAndItsSubagents(t *testing.T) {
	t.Parallel()
	sent, err := json.Marshal(prepare(t).Capabilities())
	if err != nil {
		t.Fatal(err)
	}
	var asked struct {
		Meta struct {
			Omp struct {
				AgentTurns        bool `json:"agentTurns"`
				AgentMessageCalls bool `json:"agentMessageCalls"`
			} `json:"omp"`
		} `json:"_meta"`
		Subagents *struct{} `json:"subagents"`
	}
	if err := json.Unmarshal(sent, &asked); err != nil || !asked.Meta.Omp.AgentTurns || !asked.Meta.Omp.AgentMessageCalls || asked.Subagents == nil {
		t.Errorf("the capabilities %s do not ask for the turns that Oh My Pi starts itself, its calls to other agents and its subagents: %v", sent, err)
	}
}

// A job's ID starts again with each process of Oh My Pi, so the time of its start is part of what names it.
func TestTheBackgroundJobsAreThoseOfOhMyPisNewestList(t *testing.T) {
	program := prepare(t)
	lists := func(jobs string) []agentrun.Job {
		program.Extension("_omp/jobs", json.RawMessage(`{"sessionId":"`+conversation+`","jobs":[`+jobs+`]}`))
		return program.Background()
	}
	const (
		command  = `{"id":"sleep-1","type":"bash","label":"sleep 300","startedAt":1767142800000}`
		again    = `{"id":"sleep-1","type":"bash","label":"sleep 300","startedAt":1767142900000}`
		subagent = `{"id":"Reader","type":"task","label":"Read the file","startedAt":1767142801000}`
	)
	if got := program.Background(); len(got) != 0 {
		t.Errorf("before the first list the jobs are %+v", got)
	}
	first := lists(command + "," + subagent)
	if len(first) != 2 || first[0].Name != "sleep-1 (sleep 300)" || first[1].Name != "Reader (Read the file)" {
		t.Fatalf("the jobs are %+v, want the command and the subagent", first)
	}
	if got := lists(subagent); len(got) != 1 || got[0].ID != first[1].ID {
		t.Errorf("after the command ended the jobs are %+v, want the subagent", got)
	}
	if got := lists(again); len(got) != 1 || got[0].ID == first[0].ID {
		t.Errorf("the job %+v of a later process has the ID of an earlier one, %q", got, first[0].ID)
	}
	if got := lists(""); len(got) != 0 {
		t.Errorf("after an empty list the jobs are %+v", got)
	}
}

func TestEndingOfATurnAfterOhMyPiWroteTheConversationAgainAndShorter(t *testing.T) {
	t.Parallel()
	program, keep := inTheDatabase(t, nil)
	keep(question, earlier, strings.Replace(earlier, `"a0"`, `"b1"`, 1))
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	agent.Put(conversation, "an old message")
	if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), conversation); err != nil {
		t.Fatal(err)
	}
	keep(header, strings.Replace(earlier, "A long answer from before.", "", 1), busy)
	got := program.Ending(acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil)
	if got.Reason != launcherwire.EndReasonFailed || got.Error.Code != "529" || got.CostUSD != 0 {
		t.Errorf("the turn ended as %+v, want the failure of its own row, and no cost of the row from before", got)
	}
}

// A turn whose rows the launcher could not read leaves them to the next turn. That one takes over their cost, and
// not what they say about the end of the turn.
func TestTheRowsOfAnEarlierTurnDoNotEndThisOne(t *testing.T) {
	t.Parallel()
	const model = "openai/gpt-5.4-nano"
	now := func(rows ...string) []string {
		for i, row := range rows {
			rows[i] = strings.Replace(row, `","`, `","timestamp":"`+time.Now().UTC().Format(time.RFC3339Nano)+`","`, 1)
		}
		return rows
	}
	untimed := strings.Replace(shorter, `"timestamp":"2026-12-30T05:37:04.887Z",`, "", 1)
	no := false
	for name, tc := range map[string]struct {
		before    []string
		rows      []string
		want      journal.Ending
		compacted bool
	}{
		"a command without the model, after a message that no model answered": {
			before: []string{`{"type":"message","id":"f2","message":{"role":"user","content":[{"type":"text","text":"Go on."}],"attribution":"user"}}`},
			want:   journal.Ending{Reason: launcherwire.EndReasonCompleted},
		},
		"a command without the model": {
			want: journal.Ending{Reason: launcherwire.EndReasonCompleted, Model: model, CostUSD: 0.5},
		},
		"a compaction": {
			rows: []string{strings.Replace(untimed, "86168235", "c2", 1)}, compacted: true,
			want: journal.Ending{Reason: launcherwire.EndReasonCompleted, Model: model, CostUSD: 0.5},
		},
		"a turn whose model works": {
			rows: []string{better},
			want: journal.Ending{Reason: launcherwire.EndReasonCompleted, Model: model, CostUSD: 0.75},
		},
		"a turn whose model fails": {
			rows: []string{failed},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, CostUSD: 0.5, Error: journal.TurnError{Code: "400", Message: "400 scripted failure (type=invalid_request_error)", Retryable: &no}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, keep := inTheDatabase(t, nil)
			keep(question, earlier)
			silent := true
			agent := &agentruntest.Agent{ConfigDir: t.TempDir(), Answer: func() *acp.RequestError {
				if silent {
					return acp.NewInternalError(nil)
				}
				return nil
			}}
			agent.Put(conversation, "an old message")
			if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), conversation); err != nil {
				t.Fatal(err)
			}
			ended := acp.PromptResponse{StopReason: acp.StopReasonEndTurn}
			before := tc.before
			if before == nil {
				before = []string{good, busy, untimed}
			}
			keep(now(before...)...)
			if err := program.Settle(t.Context()); err == nil {
				t.Fatal("Oh My Pi gave its list, so this test shows nothing")
			}
			if got := program.Ending(ended, nil); !reflect.DeepEqual(got, journal.Ending{Reason: launcherwire.EndReasonCompleted}) || program.Compacted() {
				t.Fatalf("the turn that could not be read ended as %+v, compacted: %t", got, program.Compacted())
			}
			silent = false
			keep(now(tc.rows...)...)
			if err := program.Settle(t.Context()); err != nil {
				t.Fatal(err)
			}
			got, err := json.Marshal(program.Ending(ended, nil))
			if err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) || program.Compacted() != tc.compacted {
				t.Errorf("the next turn ended as %s, compacted: %t; want %s, compacted: %t", got, program.Compacted(), want, tc.compacted)
			}
		})
	}
}

// When Oh My Pi puts a turn back after a recovery, it copies the rows of the turn under new IDs (copyOf names the
// row that a copy is of). The copy of a model call costs nothing more: the call was paid once.
func TestACopyOfAModelCallCostsNothingMore(t *testing.T) {
	t.Parallel()
	const model = "openai/gpt-5.4-nano"
	copied := func(row, id, of string) string {
		return strings.Replace(row, `"id":"`+of+`"`, `"id":"`+id+`","copyOf":"`+of+`"`, 1)
	}
	for name, tc := range map[string]struct {
		before, rows []string
		cost         float64
	}{
		"a copy of a call of this turn": {
			rows: []string{good, copied(good, "a1-copy", "a1"), better}, cost: 0.75,
		},
		"a copy of a copy": {
			rows: []string{good, copied(good, "a1-copy", "a1"), copied(good, "a1-copy-2", "a1"), better}, cost: 0.75,
		},
		"a copy of a call that the launcher read at the start": {
			before: []string{good}, rows: []string{copied(good, "a1-copy", "a1"), better}, cost: 0.25,
		},
		"a second call that cost the same, which is no copy": {
			rows: []string{good, strings.Replace(good, `"id":"a1"`, `"id":"a9"`, 1), better}, cost: 1.25,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, keep := inTheDatabase(t, nil)
			keep(append([]string{question, earlier}, tc.before...)...)
			agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
			agent.Put(conversation, "an old message")
			if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), conversation); err != nil {
				t.Fatal(err)
			}
			keep(tc.rows...)
			got := program.Ending(acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil)
			if want := (journal.Ending{Reason: launcherwire.EndReasonCompleted, Model: model, CostUSD: tc.cost}); !reflect.DeepEqual(got, want) {
				t.Errorf("the turn ended as %+v, want %+v", got, want)
			}
		})
	}
}

// Without the rows, the launcher cannot tell a refusal of the model from an error whose text says refused.
func TestARefusalWithoutItsRowsCanBeTriedAgain(t *testing.T) {
	t.Parallel()
	program, keep := inTheDatabase(t, nil)
	agent := &agentruntest.Agent{ConfigDir: t.TempDir(), Answer: func() *acp.RequestError { return acp.NewInternalError(nil) }}
	agent.Put(conversation, "an old message")
	if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), conversation); err != nil {
		t.Fatal(err)
	}
	keep(question, refused)
	if err := program.Settle(t.Context()); err == nil {
		t.Fatal("Oh My Pi gave its list, so this test shows nothing")
	}
	want := journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Message: "the model refused the request"}}
	if got := program.Ending(acp.PromptResponse{StopReason: acp.StopReasonRefusal}, nil); !reflect.DeepEqual(got, want) {
		t.Errorf("the turn ended as %+v, want %+v", got, want)
	}
}

func TestACompactionCountsForOneTurn(t *testing.T) {
	t.Parallel()
	program, keep := inTheDatabase(t, nil)
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	agent.Put(conversation, "an old message")
	if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), conversation); err != nil {
		t.Fatal(err)
	}
	keep(question, shorter)
	for i, want := range []bool{true, false} {
		program.Ending(acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil)
		if got := program.Compacted(); got != want {
			t.Errorf("after turn %d, compacted: %t, want %t", i+1, got, want)
		}
	}
}

// Oh My Pi says only in a sentence that it compacted the conversation, and its conversation shows it.
func TestCompactionIsDoneWhenTheConversationShowsIt(t *testing.T) {
	t.Parallel()
	for way, open := range ways {
		for name, tc := range map[string]struct {
			rows []string
			says string
			want agentrun.Compaction
		}{
			"compacted":          {rows: []string{shorter}, says: "Compaction complete.", want: agentrun.Compaction{Done: true}},
			"nothing to compact": {says: "Nothing to compact", want: agentrun.Compaction{Reason: "Nothing to compact"}},
		} {
			t.Run(way+", "+name, func(t *testing.T) {
				t.Parallel()
				program, keep := open(t)
				keep(question, earlier, strings.Replace(shorter, "86168235", "b0", 1))
				agent := &agentruntest.Agent{ConfigDir: t.TempDir(), Play: func(turn *agentruntest.Turn) agentruntest.Outcome {
					if turn.Text() != "/compact Keep the role word." {
						t.Errorf("Oh My Pi got %q", turn.Text())
					}
					turn.Say(tc.says)
					keep(tc.rows...)
					return agentruntest.Outcome{}
				}}
				agent.Put(conversation, "an old message")
				runs, _ := launch(t, program, agent)
				got, err := testwait.Receive(t, "the orders of the agent", runs.orders).Compact(t.Context(), conversation, "Keep the role word.")
				if got != tc.want || err != nil {
					t.Errorf("the compaction was answered %+v (%v), want %+v", got, err, tc.want)
				}
			})
		}
	}
}

// Each of these turns runs in the runner. Oh My Pi answers its prompt before it writes the rows of the turn, and
// writes them when the launcher asks for the list of the conversations.
func TestEndOfATurnWhoseRowsComeAfterTheAnswer(t *testing.T) {
	t.Parallel()
	yes := true
	const model = "openai/gpt-5.4-nano"
	cases := map[string]struct {
		rows   []string
		list   *acp.RequestError
		refuse *acp.RequestError
		want   journal.Ending
	}{
		"the rows are there with the list": {
			rows: []string{question, good, better},
			want: journal.Ending{Reason: launcherwire.EndReasonCompleted, Model: model, CostUSD: 0.75},
		},
		"the rows show that the model failed": {
			rows: []string{question, good, busy},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Model: model, CostUSD: 0.5, Error: journal.TurnError{Code: "529", Message: "529 scripted failure", Retryable: &yes}},
		},
		"Oh My Pi wrote a part of the rows and gives no list": {
			rows: []string{question, good, busy}, list: acp.NewInternalError(nil),
			want: journal.Ending{Reason: launcherwire.EndReasonCompleted},
		},
		"the answer is an error, and Oh My Pi gives no list": {
			list: acp.NewInternalError(nil), refuse: &acp.RequestError{Code: -32603, Message: "no model"},
			want: journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Code: "-32603", Message: "no model"}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, keep := inTheDatabase(t, nil)
			agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
			agent.Put(conversation, "an old message")
			agent.Answer = func() *acp.RequestError {
				keep(tc.rows...)
				return tc.list
			}
			agent.Refuse = func(string) *acp.RequestError { return tc.refuse }
			end := run(t, program, agent)
			if retries := !end.NextTry.IsZero(); retries != (tc.want.Reason == launcherwire.EndReasonFailed) {
				t.Errorf("a new try: %t", retries)
			}
			if end.Unasked {
				t.Error("the turn counts as one that asked the model nothing, so a stop holds after it, and work that a death cuts off does not go on")
			}
			end.NextTry = time.Time{}
			got, err := json.Marshal(end.Ending)
			if err != nil {
				t.Fatal(err)
			}
			want, err := json.Marshal(tc.want)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Errorf("got %s, want %s", got, want)
			}
		})
	}
}

// speaks is Oh My Pi that says something while it writes a turn, and notes whether the runner hears it.
type speaks struct {
	*ohmypi.OhMyPi
	agent *agentruntest.Agent
	heard chan struct{}
	err   error
}

func (s *speaks) Update(update acpclient.Update) agentrun.Signal {
	select {
	case s.heard <- struct{}{}:
	default:
	}
	return s.OhMyPi.Update(update)
}

func (s *speaks) Settle(ctx context.Context) error {
	select {
	case <-s.heard:
	default:
	}
	s.agent.Work(func(turn *agentruntest.Turn) agentruntest.Outcome { return turn.Reply("The job ended.") })
	select {
	case <-s.heard:
	case <-ctx.Done():
		s.err = ctx.Err()
	}
	return nil
}

func TestTheRunnerHearsOhMyPiWhileItWritesTheTurn(t *testing.T) {
	t.Parallel()
	program, _ := inTheDatabase(t, nil)
	agent := &agentruntest.Agent{ConfigDir: t.TempDir(), Play: func(*agentruntest.Turn) agentruntest.Outcome {
		return agentruntest.Outcome{Silent: true}
	}}
	agent.Put(conversation, "an old message")
	speaker := &speaks{OhMyPi: program, agent: agent, heard: make(chan struct{}, 1)}
	run(t, speaker, agent)
	if speaker.err != nil {
		t.Errorf("the runner did not take what Oh My Pi said: %v", speaker.err)
	}
}

func TestSilentDatabaseDoesNotChangeOrHoldTheEndOfATurn(t *testing.T) {
	t.Parallel()
	var outage *testdb.OutageProxy
	program, keep := inTheDatabase(t, func(dsn string) string {
		outage = testdb.Outage(t, dsn)
		return outage.DSN
	})
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	agent.Put(conversation, "an old message")
	if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), conversation); err != nil {
		t.Fatal(err)
	}
	keep(question, busy)
	outage.Silence()
	began := time.Now()
	ending := program.Ending(acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil)
	if took := time.Since(began); took > 15*time.Second {
		t.Errorf("the end of the turn waited %s for the database, want some 5 seconds", took)
	}
	if !reflect.DeepEqual(ending, journal.Ending{Reason: launcherwire.EndReasonCompleted}) {
		t.Errorf("the turn ended as %+v, want completed with no model and no cost", ending)
	}
}

// launch lets the runner run the program until the end of the test, and gives the runner's socket. The agent
// takes the place of Oh My Pi.
func launch(t *testing.T, program agentrun.Program, agent *agentruntest.Agent, limits ...agentrun.CallLimits) (*world, string) {
	t.Helper()
	dir := testtmp.Dir(t, "agent.sock")
	runs := &world{agent: agent, orders: make(chan agentrun.Orders, 1), open: make(chan struct{}, 10), ended: make(chan journal.End, 1)}
	settings := agentrun.Settings{
		Agent: agentrun.Agent{Issue: "LEG-7", Role: "tester"}, Run: "g1", Conversation: conversation, Directory: "/work",
		SkillInstaller: "/opt/legion/bin/activate-role", RoleType: "tester", NewTries: 1,
		Socket: filepath.Join(dir, "agent.sock"), Clients: filepath.Join(dir, "acp.sock"),
		Journal: filepath.Join(dir, "journal"), Saved: filepath.Join(dir, "saved"),
		Log: slog.New(slog.NewTextHandler(t.Output(), nil)),
	}
	for _, limit := range limits {
		settings.Limits = limit
	}
	ctx, stop := context.WithCancel(context.Background())
	returned := make(chan error, 1)
	go func() { returned <- agentrun.Run(ctx, settings, program, runs, runs, runs) }()
	t.Cleanup(func() {
		stop()
		if err := <-returned; err != nil {
			t.Error(err)
		}
	})
	testwait.Receive(t, "the open conversation", runs.open)
	return runs, settings.Socket
}

// run is launch and one turn, and gives the end of the turn.
func run(t *testing.T, program agentrun.Program, agent *agentruntest.Agent, limits ...agentrun.CallLimits) journal.End {
	t.Helper()
	runs, socket := launch(t, program, agent, limits...)
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := json.NewEncoder(conn).Encode(launcherwire.TurnRequest{
		ID: "r1", Conversation: conversation, Message: "m1", Blocks: []acp.ContentBlock{acp.TextBlock("What is the role word?")},
	}); err != nil {
		t.Fatal(err)
	}
	return testwait.Receive(t, "the end of the turn", runs.ended)
}

// world is the host and the daemon of one run.
type world struct {
	agentrun.Daemon
	agent  *agentruntest.Agent
	orders chan agentrun.Orders
	open   chan struct{}
	ended  chan journal.End
}

func (w *world) Opened(orders agentrun.Orders) { w.orders <- orders }

func (w *world) Changed(agentrun.State) {
	select {
	case w.open <- struct{}{}:
	default:
	}
}

func (w *world) TurnEnded(_ context.Context, end journal.End) error {
	select {
	case w.ended <- end:
	default:
	}
	return nil
}

func (w *world) Run(context.Context, agentrun.Command) error { return nil }

// Send answers each saved report as Dispatch would take it.
func (w *world) Send(context.Context, string, launcherwire.SavedRequest) (int, string, error) {
	return 200, "{}", nil
}

func (w *world) Start(context.Context, agentrun.Command) (agentrun.Process, error) {
	client, served := net.Pipe()
	p := &process{Conn: client, served: served, over: make(chan struct{})}
	go func() {
		defer close(p.over)
		_ = w.agent.Serve(served)
		_ = served.Close()
	}()
	return p, nil
}

type process struct {
	net.Conn
	served net.Conn
	over   chan struct{}
}

func (p *process) Wait() error {
	<-p.over
	return nil
}

func (p *process) End(context.Context) error {
	_ = p.served.Close()
	<-p.over
	return nil
}

// Oh My Pi answers end_turn to a command of its own, such as /usage, and writes no row for it. So the conversation
// never shows the message, and only the end of its turn says that the command ran.
func TestACommandOfOhMyPiIsSavedOnceAndRunsOnce(t *testing.T) {
	t.Parallel()
	for name, offers := range map[string][]string{"that it offers": {"usage"}, "that it does not offer": {"compact"}} {
		t.Run("a command "+name, func(t *testing.T) {
			t.Parallel()
			program, keep := inTheDatabase(t, nil)
			keep(question, good)
			agent := &agentruntest.Agent{ConfigDir: t.TempDir(), Commands: offers, Play: func(turn *agentruntest.Turn) agentruntest.Outcome {
				turn.Say("No usage data.")
				return agentruntest.Outcome{}
			}}
			agent.Put(conversation, "an old message")
			_, socket := launch(t, program, agent)

			hub, err := net.Dial("unix", filepath.Join(filepath.Dir(socket), "acp.sock"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hub.Close() }()
			deadline, _ := testwait.Context(t).Deadline()
			if err := hub.SetDeadline(deadline); err != nil {
				t.Fatal(err)
			}
			heard, lines := map[string]int{}, bufio.NewScanner(hub)
			ask := func(id int, method string, params map[string]any, until ...string) {
				t.Helper()
				if err := json.NewEncoder(hub).Encode(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
					t.Fatal(err)
				}
				for _, want := range append(until, fmt.Sprint("answer ", id)) {
					for heard[want] == 0 {
						if !lines.Scan() {
							t.Fatalf("no %q from the hub (%v), only %v", want, lines.Err(), heard)
						}
						var line struct {
							ID     int               `json:"id"`
							Error  *acp.RequestError `json:"error"`
							Params struct {
								Update legionacp.MessageState `json:"update"`
							} `json:"params"`
						}
						switch err := json.Unmarshal(lines.Bytes(), &line); {
						case err != nil || line.Error != nil:
							t.Fatalf("the hub sent %s (%v)", lines.Bytes(), err)
						case line.ID != 0:
							heard[fmt.Sprint("answer ", line.ID)]++
						default:
							heard[strings.TrimSpace(line.Params.Update.SessionUpdate+" "+line.Params.Update.State)]++
						}
					}
				}
			}
			usage := map[string]any{
				"sessionId": conversation, "prompt": []acp.ContentBlock{acp.TextBlock("/usage")},
				"_meta": map[string]any{legionacp.KeyDeliveryID: "m-81"},
			}
			saved := legionacp.UpdateMessageState + " " + legionacp.MessageSaved
			ask(1, legionacp.MethodAttach, map[string]any{"_meta": map[string]any{legionacp.KeyAccess: legionacp.AccessWrite}})
			ask(2, acp.AgentMethodSessionPrompt, usage, saved)
			ask(3, acp.AgentMethodSessionPrompt, usage)
			if prompts := agent.Prompts(); !slices.Equal(prompts, []string{"/usage"}) || heard[saved] != 2 || heard[legionacp.UpdateTurnStarted] != 1 {
				t.Errorf("Oh My Pi got the prompts %q, and the hub said %v; want the command once, and saved once for each request", prompts, heard)
			}
		})
	}
}

// TestTheGateCountsATurnThatOhMyPiStartsItself closes turn admission on an idle agent, and Oh My Pi then starts a turn
// itself. The gate says that a turn is open and that input came, and it does not cancel the turn, which ends as Oh My
// Pi says.
func TestTheGateCountsATurnThatOhMyPiStartsItself(t *testing.T) {
	t.Parallel()
	program, keep := inTheDatabase(t, nil)
	keep(question, good)
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	agent.Put(conversation, "an old message")
	runs, socket := launch(t, program, agent)
	orders := testwait.Receive(t, "the orders of the agent", runs.orders)
	if got, want := orders.CloseAdmission(), (agentrun.Admission{Closed: true}); got != want {
		t.Fatalf("the close was answered %+v, want %+v", got, want)
	}

	const id = "b2f1b0e2-6d0a-4a1e-9c7a-0a2d9d3e4f5b"
	agent.Notify("_omp/turn/start", map[string]any{"sessionId": conversation, "turnId": id, "cause": "agent", "detail": "async-result"})
	open := testwait.Until(t, "the open turn in the journal", func() (journal.Turn, bool) {
		var saved struct{ Open journal.Turn }
		data, err := os.ReadFile(filepath.Join(filepath.Dir(socket), "journal", "state.json"))
		if err != nil || json.Unmarshal(data, &saved) != nil {
			return journal.Turn{}, false
		}
		return saved.Open, saved.Open.ID != ""
	})
	if open.Kind != journal.KindProgram || open.Stopped || open.Settled {
		t.Errorf("the journal has the open turn %+v, want one of the program that nothing stopped", open)
	}
	if got, want := orders.AdmissionStatus(), (agentrun.Admission{Closed: true, TurnOpen: true, InputSinceClose: true}); got != want {
		t.Errorf("during the turn the gate says %+v, want %+v", got, want)
	}

	keep(better)
	agent.Notify("_omp/turn/end", map[string]any{"sessionId": conversation, "turnId": id, "moreWorkOwed": false, "stopReason": acp.StopReasonEndTurn})
	if end := testwait.Receive(t, "the end of the turn", runs.ended); end.Turn != open.ID || end.Reason != launcherwire.EndReasonCompleted {
		t.Errorf("the turn %s ended as %+v, want it completed", open.ID, end)
	}
	if got, want := orders.AdmissionStatus(), (agentrun.Admission{Closed: true, InputSinceClose: true}); got != want {
		t.Errorf("after the turn the gate says %+v, want %+v", got, want)
	}
	for _, request := range agent.Requests() {
		if request.Method == acp.AgentMethodSessionCancel || request.Method == acp.AgentMethodSessionPrompt {
			t.Errorf("Oh My Pi got %s, want neither a cancel nor a prompt", request.Method)
		}
	}
}

// TestTheGateCountsAJobOfOhMyPi closes turn admission, and Oh My Pi then lists a background job, and later none. The gate
// says that a job runs for as long as the newest list has it, and the list is no input.
func TestTheGateCountsAJobOfOhMyPi(t *testing.T) {
	t.Parallel()
	program, keep := inTheDatabase(t, nil)
	keep(question, good)
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	agent.Put(conversation, "an old message")
	runs, _ := launch(t, program, agent)
	orders := testwait.Receive(t, "the orders of the agent", runs.orders)
	if got, want := orders.CloseAdmission(), (agentrun.Admission{Closed: true}); got != want {
		t.Fatalf("the close was answered %+v, want %+v", got, want)
	}
	lists := func(want agentrun.Admission, jobs ...map[string]any) {
		t.Helper()
		agent.Notify("_omp/jobs", map[string]any{"sessionId": conversation, "jobs": append([]map[string]any{}, jobs...)})
		testwait.Until(t, fmt.Sprintf("the gate to say %+v after a list of %d jobs", want, len(jobs)), func() (agentrun.Admission, bool) {
			got := orders.AdmissionStatus()
			return got, got == want
		})
	}
	lists(agentrun.Admission{Closed: true, JobsRunning: true}, map[string]any{"id": "sleep-1", "type": "bash", "label": "sleep 300", "startedAt": 1767142800000})
	lists(agentrun.Admission{Closed: true})
}

// TestASubagentChangesNothingOfItsAgent lets a subagent speak, use tokens and call a tool in its own conversation, first
// beside an idle agent and then during a turn. It begins no turn, is no input, and is no job beside the one that Oh My
// Pi lists. The turn ends with the model and the cost of the agent's own rows.
func TestASubagentChangesNothingOfItsAgent(t *testing.T) {
	t.Parallel()
	program, keep := inTheDatabase(t, nil)
	keep(question, good)
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	agent.Put(conversation, "an old message")
	runs, _ := launch(t, program, agent)
	orders := testwait.Receive(t, "the orders of the agent", runs.orders)
	if got, want := orders.CloseAdmission(), (agentrun.Admission{Closed: true}); got != want {
		t.Fatalf("the close was answered %+v, want %+v", got, want)
	}
	works := func() {
		agent.Send(map[string]any{"sessionUpdate": "subagent_update", "sessionId": "Reader", "title": "Read the file", "state": map[string]any{"state": "running"}})
		for _, update := range []map[string]any{
			{"sessionUpdate": "agent_message_chunk", "messageId": "k1", "content": map[string]any{"type": "text", "text": "I read."}},
			{"sessionUpdate": "usage_update", "used": 900, "size": 1000, "cost": map[string]any{"amount": 99, "currency": "USD"}},
			{"sessionUpdate": "tool_call", "toolCallId": "k2", "title": "sleep 300", "kind": "execute", "status": "in_progress"},
		} {
			agent.SendFrom("Reader", update)
		}
	}
	lists := func(want agentrun.Admission, jobs ...map[string]any) {
		t.Helper()
		agent.Notify("_omp/jobs", map[string]any{"sessionId": conversation, "jobs": append([]map[string]any{}, jobs...)})
		testwait.Until(t, fmt.Sprintf("the gate to say %+v after a list of %d jobs", want, len(jobs)), func() (agentrun.Admission, bool) {
			got := orders.AdmissionStatus()
			return got, got == want
		})
	}

	works()
	lists(agentrun.Admission{Closed: true, JobsRunning: true}, map[string]any{"id": "Reader", "type": "task", "label": "Read the file", "startedAt": 1767142800000})
	if jobs := program.Background(); len(jobs) != 1 {
		t.Errorf("the agent has the jobs %+v, want the one that Oh My Pi lists", jobs)
	}

	const turn = "b2f1b0e2-6d0a-4a1e-9c7a-0a2d9d3e4f5b"
	agent.Notify("_omp/turn/start", map[string]any{"sessionId": conversation, "turnId": turn, "cause": "agent", "detail": "async-result"})
	works()
	keep(better)
	agent.Notify("_omp/turn/end", map[string]any{"sessionId": conversation, "turnId": turn, "moreWorkOwed": false, "stopReason": acp.StopReasonEndTurn})
	if end := testwait.Receive(t, "the end of the turn", runs.ended); end.Reason != launcherwire.EndReasonCompleted || end.Model != "openai/gpt-5.4-nano" || end.CostUSD != 0.25 {
		t.Errorf("the turn ended as %+v, want it completed with the model and the cost of the agent's own rows", end)
	}
	works()
	lists(agentrun.Admission{Closed: true, InputSinceClose: true})
}

func TestClientsGetNoPlanMode(t *testing.T) {
	t.Parallel()
	program := prepare(t)
	if held := program.Withholds(); len(held) != 1 || held["plan"] != "plan_mode" {
		t.Errorf("Oh My Pi withholds %v, want only /plan", held)
	}
}

func TestOpenOfAnUnknownConversationHasItsOwnError(t *testing.T) {
	t.Parallel()
	program := prepare(t)
	client, served := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for lines := bufio.NewScanner(served); lines.Scan(); {
			var asked struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
			}
			_ = json.Unmarshal(lines.Bytes(), &asked)
			answer := `"result":{"protocolVersion":1,"agentCapabilities":{"loadSession":true}}`
			if asked.Method == acp.AgentMethodSessionLoad {
				answer = `"error":{"code":-32603,"message":"Internal error","data":{"details":"ACP session not found: ` + conversation + `"}}`
			}
			_, _ = fmt.Fprintf(served, `{"jsonrpc":"2.0","id":%s,%s}`+"\n", asked.ID, answer)
		}
	}()
	conn, err := acpclient.Connect(t.Context(), client, acpclient.Options{Client: acp.Implementation{Name: "test", Version: "1"}, Handler: agentruntest.Deaf{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = conn.Close()
		_ = served.Close()
		<-done
	})
	if _, err := program.Open(t.Context(), conn, conversation); !errors.Is(err, agentrun.ErrConversationGone) {
		t.Errorf("got %v, want ErrConversationGone", err)
	}
}

func TestTheQuestionAsksForTheConversationsOfTheDirectory(t *testing.T) {
	t.Parallel()
	program := prepare(t)
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	_ = program.Ask(t.Context(), agentruntest.Connect(t, agent), nil)
	asked := agent.Requests()
	if last := asked[len(asked)-1]; last.Method != acp.AgentMethodSessionList || string(last.Params) != `{"cwd":"/work"}` {
		t.Fatalf("the program got %s %s, want the question for the conversations of /work", last.Method, last.Params)
	}
}

// Where the launcher cannot read the conversation, it would never see a message in it, and would start its turn again
// with each repeat of the message.
func TestAStartWhoseConversationTheLauncherCannotReadIsRefused(t *testing.T) {
	t.Parallel()
	url := ompsessions.DSNFileVariable + "=/run/legion/url"
	for name, tc := range map[string]struct {
		storage   []string
		seesFiles bool
		names     string
	}{
		"no store is named":                            {[]string{url}, false, ompsessions.StorageVariable},
		"no store is named, and it sees the files":     {[]string{url}, true, ompsessions.StorageVariable},
		"files that it does not see":                   {[]string{url, ompsessions.StorageVariable + "=file"}, false, ompsessions.StorageVariable},
		"a database without its URL":                   {[]string{ompsessions.StorageVariable + "=" + ompsessions.SQLStorage}, false, ompsessions.DSNFileVariable},
		"a database without its URL, beside the files": {[]string{ompsessions.StorageVariable + "=" + ompsessions.SQLStorage}, true, ompsessions.DSNFileVariable},
	} {
		_, err := ohmypi.Prepare(ohmypi.Settings{
			Program:     []string{"/opt/omp/bin/omp", "acp"},
			Environment: append([]string{"HOME=" + t.TempDir()}, tc.storage...),
			Directory:   "/work",
			SeesFiles:   tc.seesFiles,
		})
		if err == nil || !strings.Contains(err.Error(), tc.names) {
			t.Errorf("%s: got %v, want an error that names %s", name, err, tc.names)
		}
	}
}

func TestConversationShowsAMessage(t *testing.T) {
	t.Parallel()
	for way, open := range ways {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			showsAMessage(t, open)
		})
	}
}

func TestAConversationThatCannotBeReadIsNoAnswer(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	sessions := filepath.Dir(filepath.Dir(sessionFile(home)))
	if err := os.MkdirAll(filepath.Dir(sessions), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessions, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	files, err := inAPane(home)
	if err != nil {
		t.Fatal(err)
	}
	for without, program := range map[string]*ohmypi.OhMyPi{
		"the database":           prepareWith(t, "postgres://nobody@127.0.0.1:1/none?connect_timeout=1", environment(t.TempDir(), "/tmp/a7/sessions-url")),
		"the directory of files": files,
	} {
		if found, err := program.Shows(conversation, []string{"m-1"}); err == nil {
			t.Errorf("Shows without %s = %+v and no error: the launcher then gives the message again", without, found)
		}
		if sent, err := program.SentAt(conversation); err == nil {
			t.Errorf("SentAt without %s = %v and no error: nobody hears why the writers are missing", without, sent)
		}
		if place, err := program.Place(conversation, agentrun.Sought{ID: "205cda59"}); err == nil {
			t.Errorf("Place without %s = %+v and no error", without, place)
		}
	}
}

func showsAMessage(t *testing.T, open func(*testing.T) (*ohmypi.OhMyPi, func(rows ...string))) {
	text := func(text string) []acp.ContentBlock { return []acp.ContentBlock{acp.TextBlock(text)} }
	program, keep := open(t)
	if found, err := program.Shows(conversation, []string{"m-1"}); found.ID != "" || err != nil {
		t.Fatalf("a conversation that is not kept yet: %+v, %v", found, err)
	}
	keep(question, good, mixed, steered, own)
	all := []acp.ContentBlock{
		acp.TextBlock("Say PICTURE only."), acp.ImageBlock("iVBORw0K", "image/png"),
		acp.ResourceBlock(acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{Uri: "file:///work/note.md", Text: "The note."}}),
		acp.TextBlock("  Second text.\n"),
	}
	at := time.Date(2026, 12, 30, 5, 36, 55, 903_000_000, time.UTC)
	none := agentrun.Place{}
	for name, tc := range map[string]struct {
		sought agentrun.Sought
		place  agentrun.Place
	}{
		"a text":                        {agentrun.Sought{Blocks: text("What is the role word?")}, agentrun.Place{Row: "205cda59", Later: 2}},
		"a text after a limit":          {agentrun.Sought{Blocks: text("What is the role word?"), Since: at}, none},
		"a part of a text":              {agentrun.Sought{Blocks: text("What is")}, none},
		"the first block alone":         {agentrun.Sought{Blocks: all[:1]}, none},
		"each kind of block":            {agentrun.Sought{Blocks: all}, agentrun.Place{Row: "b653de91", Later: 1}},
		"the texts without the picture": {agentrun.Sought{Blocks: []acp.ContentBlock{all[0], all[2], all[3]}}, none},
		"a message during a turn":       {agentrun.Sought{Blocks: text("Say also the word STEER.")}, agentrun.Place{Row: "9d930ff7"}},
		"the ID of its row":             {agentrun.Sought{ID: "9d930ff7"}, agentrun.Place{Row: "9d930ff7"}},
		"a message that nobody sent":    {agentrun.Sought{Blocks: text("The job ended.")}, none},
		"nothing to look for":           {agentrun.Sought{}, none},
	} {
		if place, err := program.Place(conversation, tc.sought); place != tc.place || err != nil {
			t.Errorf("%s: the place %+v (%v), want %+v", name, place, err, tc.place)
		}
	}
	keep(strings.Replace(shorter, `"summary"`, `"firstKeptEntryId":"a1","summary"`, 1))
	for text, want := range map[string]agentrun.Place{"What is the role word?": none, "Say also the word STEER.": {Row: "9d930ff7"}} {
		if place, err := program.Place(conversation, agentrun.Sought{Blocks: []acp.ContentBlock{acp.TextBlock(text)}}); place != want || err != nil {
			t.Errorf("after a compaction that kept the rows from a1 on, the place of %q is %+v (%v), want %+v", text, place, err, want)
		}
	}
	if place, err := program.Place(conversation, agentrun.Sought{Blocks: all}); place != (agentrun.Place{Row: "b653de91", Later: 1}) || err != nil {
		t.Errorf("after a compaction that kept it, the place of the message with a picture is %+v (%v)", place, err)
	}
	keep(shorter)
	if place, err := program.Place(conversation, agentrun.Sought{Blocks: text("What is the role word?")}); place != none || err != nil {
		t.Errorf("after a compaction the place is %+v (%v), want none", place, err)
	}
}

// If this regresses, a message that a person took back counts as in the conversation.
func TestTheConversationEndsAtItsPresentRow(t *testing.T) {
	t.Parallel()
	message := func(row, parent string) string {
		return fmt.Sprintf(`{"type":"message","id":%q,"parentId":%s,"message":{"role":"user","content":[{"type":"text","text":%q}],"tag":%q,"attribution":"user"}}`, row, parent, "Do "+row+".", "tag-"+row)
	}
	answer := func(row, parent string) string {
		return fmt.Sprintf(`{"type":"message","id":%q,"parentId":%q,"message":{"role":"assistant","content":[],"stopReason":"stop"}}`, row, parent)
	}
	back := func(row, parent string) string {
		return fmt.Sprintf(`{"type":"custom","id":%q,"parentId":%s,"customType":"session-rewind","data":{"entryId":"gone"}}`, row, parent)
	}
	late := func(row, parent, leaf string) string {
		return fmt.Sprintf(`{"type":"custom","id":%q,"parentId":%q,"activeLeafId":%s,"customType":"late"}`, row, parent, leaf)
	}
	both := []string{message("u1", "null"), answer("g1", "u1"), message("u2", `"g1"`), answer("g2", "u2")}
	for name, tc := range map[string]struct {
		rows        []string
		first, last string // what Shows and Place say of u1 and of u2
	}{
		"nothing was taken back":                         {nil, "read, 1 later", "read, 0 later"},
		"the last message was taken back":                {[]string{back("r1", `"g1"`)}, "read, 0 later", "gone"},
		"both were taken back":                           {[]string{back("r1", "null")}, "gone", "gone"},
		"a new message came after that":                  {[]string{back("r1", `"g1"`), message("u3", `"r1"`), answer("g3", "u3")}, "read, 1 later", "gone"},
		"a model was chosen after that":                  {[]string{back("r1", `"g1"`), `{"type":"model_change","id":"c1","parentId":"r1","model":"another"}`}, "read, 0 later", "gone"},
		"a late row of what went names the present end":  {[]string{back("r1", `"g1"`), late("l1", "g2", `"r1"`)}, "read, 0 later", "gone"},
		"a late row names the start":                     {[]string{late("l1", "g2", "null")}, "gone", "gone"},
		"a late row names a row that nobody has":         {[]string{back("r1", `"g1"`), late("l1", "g2", `"lost"`)}, "read, 0 later", "gone"},
		"a late row names the end that was there before": {[]string{late("l1", "u1", `"g2"`)}, "read, 1 later", "read, 0 later"},
	} {
		for way, open := range ways {
			t.Run(name+" "+way, func(t *testing.T) {
				t.Parallel()
				program, keep := open(t)
				keep(append(slices.Clone(both), tc.rows...)...)
				for row, want := range map[string]string{"u1": tc.first, "u2": tc.last} {
					shown, err := program.Shows(conversation, []string{"tag-" + row})
					if err != nil {
						t.Fatal(err)
					}
					place, err := program.Place(conversation, agentrun.Sought{ID: row})
					if err != nil {
						t.Fatal(err)
					}
					sent, err := program.SentAt(conversation)
					if err != nil {
						t.Fatal(err)
					}
					if id := sent["before:"+row]; (id == "tag-"+row) != (want != "gone") || id != "" && want == "gone" {
						t.Errorf("before %s stands %q, and the message is %s", row, id, want)
					}
					got := "gone"
					if shown.ID != "" || place.Row != "" {
						got = fmt.Sprintf("read, %d later", place.Later)
					}
					if got != want || shown.Read != (want != "gone") || (shown.ID == "") != (place.Row == "") {
						t.Errorf("%s: %s, with %+v and %+v, want %s", row, got, shown, place, want)
					}
				}
			})
		}
	}
}

func TestASideQuestionGoesToAnAside(t *testing.T) {
	t.Parallel()
	aside := map[string]any{"omp": map[string]any{"aside": true}}
	for name, tc := range map[string]struct {
		answer  map[string]any
		methods []string
	}{
		"the program opens one":            {aside, []string{acp.AgentMethodSessionFork}},
		"the program opens a second agent": {nil, []string{acp.AgentMethodSessionFork, acp.AgentMethodSessionClose}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, _ := inTheDatabase(t, nil)
			agent := &agentruntest.Agent{ConfigDir: t.TempDir(), CopyMeta: aside, Copies: func(copied *agentruntest.Copy) { copied.Meta = tc.answer }}
			session, err := program.Open(t.Context(), agentruntest.Connect(t, agent), "")
			if err != nil {
				t.Fatal(err)
			}
			before := len(agent.Requests())
			copied, _, err := program.Fork(t.Context(), session)
			asked := agent.Requests()[before:]
			var methods []string
			for _, request := range asked {
				methods = append(methods, request.Method)
			}
			if !slices.Equal(methods, tc.methods) || (err == nil) != (tc.answer != nil) || (copied == nil) != (tc.answer == nil) {
				t.Fatalf("got the copy %v (%v) after %q, want %q", copied, err, methods, tc.methods)
			}
			var got, want any
			if err := errors.Join(json.Unmarshal(asked[0].Params, &got), json.Unmarshal(fmt.Appendf(nil, `{"_meta":{"omp":{"aside":true}},"cwd":"/work","sessionId":%q}`, session.ID()), &want)); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("the program got %v, want %v", got, want)
			}
		})
	}
}

func TestOnlyAnOhMyPiThatSaysSoAnswersASideQuestion(t *testing.T) {
	t.Parallel()
	program := prepare(t)
	for offered, want := range map[string]bool{"null": false, "{}": false, `{"_meta":{"omp":{}}}`: false, `{"_meta":{"omp":{"aside":false}}}`: false, `{"_meta":{"omp":{"aside":true}}}`: true} {
		var capability *acp.SessionForkCapabilities
		if err := json.Unmarshal([]byte(offered), &capability); err != nil {
			t.Fatal(err)
		}
		if got := program.Forks(capability); got != want {
			t.Errorf("for session/fork with %s: %t, want %t", offered, got, want)
		}
	}
}

// If this regresses, a message that the model never read counts as read and is lost, or one that it read comes again.
func TestTheModelReadAMessageWhenAnAnswerFollowsIt(t *testing.T) {
	t.Parallel()
	program, keep := inTheDatabase(t, nil)
	message := func(row, tag string) string {
		return fmt.Sprintf(`{"type":"message","id":%q,"message":{"role":"user","content":[{"type":"text","text":"Go on."}],"tag":%q,"attribution":"user"}}`, row, tag)
	}
	answer := func(row, reason string) string {
		return fmt.Sprintf(`{"type":"message","id":%q,"message":{"role":"assistant","content":[],"stopReason":%q}}`, row, reason)
	}
	compacted := func(row, kept string) string {
		return fmt.Sprintf(`{"type":"compaction","id":%q,"firstKeptEntryId":%q,"summary":"Before."}`, row, kept)
	}
	skill := `{"type":"custom_message","id":"u7","customType":"skill-prompt","content":"The skill.","display":true,"attribution":"user","tag":"m-7"}`
	for _, step := range []struct {
		name string
		rows []string
		sent []string
		want agentrun.Shown
	}{
		{"its row alone", []string{message("u1", "m-1")}, []string{"m-1"}, agentrun.Shown{ID: "m-1"}},
		{"an ID that no row has", nil, []string{"m-9"}, agentrun.Shown{}},
		{"an answer that failed", []string{answer("e1", "error")}, []string{"m-1"}, agentrun.Shown{ID: "m-1"}},
		{"an answer that a stop ended", []string{answer("e2", "aborted")}, []string{"m-1"}, agentrun.Shown{ID: "m-1"}},
		{"an answer", []string{answer("g1", "toolUse")}, []string{"m-1"}, agentrun.Shown{ID: "m-1", Read: true}},
		{"a later message, after that answer", []string{message("u2", "m-2")}, []string{"m-2"}, agentrun.Shown{ID: "m-2"}},
		{"a compaction that kept it, and an answer", []string{compacted("c1", "u2"), answer("g2", "stop")}, []string{"m-2"}, agentrun.Shown{ID: "m-2", Read: true}},
		{"a compaction that took it away, and an answer", []string{message("u3", "m-3"), answer("e3", "error"), message("u4", "m-4"), compacted("c2", "u4"), answer("g3", "stop")},
			[]string{"m-3"}, agentrun.Shown{ID: "m-3"}},
		{"the message that this compaction kept", nil, []string{"m-4"}, agentrun.Shown{ID: "m-4", Read: true}},
		{"a compaction after the answer", nil, []string{"m-1"}, agentrun.Shown{ID: "m-1", Read: true}},
		{"a second try of a message", []string{message("u5", "m-5"), answer("g4", "stop"), message("u6", "m-6")}, []string{"m-5", "m-6"}, agentrun.Shown{ID: "m-6"}},
		{"a command of a skill, and an answer", []string{skill, answer("g5", "length")}, []string{"m-7"}, agentrun.Shown{ID: "m-7", Read: true}},
	} {
		keep(step.rows...)
		step.want.Message = step.want.ID
		if shown, err := program.Shows(conversation, step.sent); err != nil || !reflect.DeepEqual(shown, step.want) {
			t.Errorf("%s: %+v (%v), want %+v", step.name, shown, err, step.want)
		}
	}
}

func TestEachMessageOfTheLauncherStandsBehindTheCursorOfItsRow(t *testing.T) {
	t.Parallel()
	for way, open := range ways {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			program, keep := open(t)
			if sent, err := program.SentAt(conversation); len(sent) > 0 || err != nil {
				t.Errorf("a conversation that is not kept yet has %v (%v), want nothing", sent, err)
			}
			keep(question, good,
				`{"type":"message","id":"u1","message":{"role":"user","content":[{"type":"text","text":"Go on."}],"tag":"m-1","attribution":"user"}}`, better,
				`{"type":"custom_message","id":"u2","customType":"skill-prompt","content":"The skill.","display":true,"attribution":"user","tag":"m-2"}`, good)
			want := map[string]string{"before:u1": "m-1", "before:u2": "m-2"}
			if sent, err := program.SentAt(conversation); err != nil || !maps.Equal(sent, want) {
				t.Errorf("the messages are %v (%v), want %v", sent, err, want)
			}
		})
	}
}

func TestBlocksThatOhMyPiGivesToTheModel(t *testing.T) {
	t.Parallel()
	program := prepare(t)
	for name, tc := range map[string]struct {
		block acp.ContentBlock
		want  bool
	}{
		"a text":         {acp.TextBlock("a"), true},
		"a picture":      {acp.ImageBlock("AA==", "image/png"), true},
		"a file of text": {acp.ResourceBlock(acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{Uri: "file:///a", Text: "a"}}), true},
		"a link":         {acp.ResourceLinkBlock("a", "file:///a"), false},
		"a sound":        {acp.AudioBlock("AA==", "audio/wav"), false},
		"a document":     {acp.ResourceBlock(acp.EmbeddedResourceResource{BlobResourceContents: &acp.BlobResourceContents{Uri: "file:///a", Blob: "AA=="}}), false},
	} {
		if got := program.Takes(tc.block); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}

// If this regresses, Oh My Pi starts with its conversation in a file that the launcher does not see, and each message
// to it counts as unread.
// Oh My Pi keeps its sessions under XDG_DATA_HOME when it finds a directory of its own there, and never its skills.
func TestSkillsStayInTheAgentsDirectory(t *testing.T) {
	t.Parallel()
	home, data := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(data, "omp"), 0o700); err != nil {
		t.Fatal(err)
	}
	program, err := ohmypi.Prepare(ohmypi.Settings{Sessions: "postgres://nobody", Environment: []string{
		"HOME=" + home, "XDG_DATA_HOME=" + data, "OMP_SESSION_STORAGE=sql"}})
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(home, ".omp", "agent", "skills")
	if host, got := program.Skills(); host != "omp" || got != want {
		t.Errorf("the skills of %s go to %s, want %s", host, got, want)
	}
}
