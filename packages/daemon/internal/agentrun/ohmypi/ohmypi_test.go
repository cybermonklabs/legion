package ohmypi_test

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/agentrun/ohmypi"
)

const conversation = "01a2c573-907b-73c1-982f-1973c7ba6c22"

func prepare(t *testing.T) (*ohmypi.OhMyPi, string) {
	t.Helper()
	home := t.TempDir()
	program, err := ohmypi.Prepare(ohmypi.Settings{
		Program:     []string{"/opt/omp/bin/omp", "acp"},
		Environment: []string{"HOME=" + home},
		Directory:   "/work",
		Socket:      "/tmp/a7/agent.sock",
		RoleText:    "/tmp/a7/role.md",
		Model:       "gateway/openai/gpt-5.4-nano",
	})
	if err != nil {
		t.Fatal(err)
	}
	return program, home
}

func TestCommandHoldsTheRolesSettings(t *testing.T) {
	t.Parallel()
	program, home := prepare(t)
	command := program.Command()
	want := []string{"/opt/omp/bin/omp", "acp", "--approval-mode", "yolo", "--append-system-prompt", "/tmp/a7/role.md", "--model", "gateway/openai/gpt-5.4-nano"}
	if !slices.Equal(command.Argv, want) || command.Directory != "/work" {
		t.Errorf("got the command %+v", command)
	}
	if !slices.Equal(command.Environment, []string{"HOME=" + home, "ENVOY_LAUNCHER_SOCKET=/tmp/a7/agent.sock"}) {
		t.Errorf("got the environment %q", command.Environment)
	}
}

func keep(t *testing.T, home string, rows ...string) {
	t.Helper()
	path := filepath.Join(home, ".omp", "agent", "sessions", "--work--", "2026-12-30T05-36-54-907Z_"+conversation+".jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if _, err := file.WriteString(strings.Join(rows, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
}

const (
	question = `{"type":"message","id":"205cda59","parentId":"25e7a86b","timestamp":"2026-12-30T05:36:55.903Z","runtime":{"version":"18.18.6"},"message":{"role":"user","content":[{"type":"text","text":"What is the role word?"}],"attribution":"user","timestamp":1798609015629}}`
	mixed    = `{"type":"message","id":"b653de91","parentId":"8fdec0ff","timestamp":"2026-12-30T05:36:57.283Z","message":{"role":"user","content":[{"type":"text","text":"Say PICTURE only.\n\nThe note.\n\n  Second text."},{"type":"image","data":"UklGRoIA","mimeType":"image/webp"}],"attribution":"user"}}`
	steered  = `{"type":"message","id":"9d930ff7","parentId":"0f138519","timestamp":"2026-12-30T05:37:02.219Z","message":{"role":"user","content":[{"type":"text","text":"Say also the word STEER."}],"steering":true,"attribution":"user"}}`
	own      = `{"type":"message","id":"aaaaaaaa","timestamp":"2026-12-30T05:37:03.000Z","message":{"role":"user","content":[{"type":"text","text":"The job ended."}],"attribution":"agent"}}`
	shorter  = `{"type":"compaction","id":"86168235","parentId":"39d28bb6","timestamp":"2026-12-30T05:37:04.887Z","summary":"No prior history."}`

	good   = `{"type":"message","id":"a1","message":{"role":"assistant","model":"openai/gpt-5.4-nano","usage":{"cost":{"input":0.25,"total":0.5}},"stopReason":"toolUse"}}`
	better = `{"type":"message","id":"a2","message":{"role":"assistant","model":"openai/gpt-5.4-nano","usage":{"cost":{"total":0.25}},"stopReason":"stop"}}`
	failed = `{"type":"message","id":"207c40e1","message":{"role":"assistant","content":[],"model":"openai/gpt-5.4-nano","usage":{"cost":{"input":0,"total":0}},"stopReason":"error","errorStatus":400,"errorId":400,"errorMessage":"400 scripted failure (type=invalid_request_error)"}}`
	busy   = `{"type":"message","id":"5490cfdb","message":{"role":"assistant","content":[],"model":"openai/gpt-5.4-nano","usage":{"cost":{"input":0,"total":0}},"stopReason":"error","errorStatus":529,"errorMessage":"529 scripted failure"}}`
)

func TestEndingOfATurn(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	const model = "openai/gpt-5.4-nano"
	ended := acp.PromptResponse{StopReason: acp.StopReasonEndTurn}
	for name, tc := range map[string]struct {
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
		"a cancelled turn": {
			rows: []string{question, good}, response: acp.PromptResponse{StopReason: acp.StopReasonCancelled},
			want: journal.Ending{Reason: launcherwire.EndReasonStopped, Model: model, CostUSD: 0.5},
		},
		"a refused prompt": {
			failure: errors.New("no model"),
			want:    journal.Ending{Reason: launcherwire.EndReasonFailed, Error: journal.TurnError{Message: "no model"}},
		},
		"a command without the model": {
			response: ended,
			want:     journal.Ending{Reason: launcherwire.EndReasonCompleted},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			program, home := prepare(t)
			keep(t, home, question, good, failed)
			agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
			agent.Put(conversation, "an old message")
			if _, err := program.Open(t.Context(), agentruntest.Connect(t, agent), conversation); err != nil {
				t.Fatal(err)
			}
			keep(t, home, tc.rows...)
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

func TestOpenOfAnUnknownConversationHasItsOwnError(t *testing.T) {
	t.Parallel()
	program, _ := prepare(t)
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

func TestConversationShowsAMessage(t *testing.T) {
	t.Parallel()
	text := func(text string) []acp.ContentBlock { return []acp.ContentBlock{acp.TextBlock(text)} }
	program, home := prepare(t)
	if found, err := program.Shows(conversation, agentrun.Sought{Blocks: text("What is the role word?")}); found || err != nil {
		t.Fatalf("a conversation without a file: %t, %v", found, err)
	}
	keep(t, home, question, good, mixed, steered, own)
	all := []acp.ContentBlock{
		acp.TextBlock("Say PICTURE only."), acp.ImageBlock("iVBORw0K", "image/png"),
		acp.ResourceBlock(acp.EmbeddedResourceResource{TextResourceContents: &acp.TextResourceContents{Uri: "file:///work/note.md", Text: "The note."}}),
		acp.TextBlock("  Second text.\n"),
	}
	at := time.Date(2026, 12, 30, 5, 36, 55, 903_000_000, time.UTC)
	none := agentrun.Place{}
	for name, tc := range map[string]struct {
		sought agentrun.Sought
		want   bool
		place  agentrun.Place
	}{
		"a text":                        {agentrun.Sought{Blocks: text("What is the role word?")}, true, agentrun.Place{Row: "205cda59", Later: 2}},
		"a text after a limit":          {agentrun.Sought{Blocks: text("What is the role word?"), Since: at}, false, none},
		"a part of a text":              {agentrun.Sought{Blocks: text("What is")}, false, none},
		"a part, and any others":        {agentrun.Sought{Blocks: text("What is"), More: true}, false, none},
		"each kind of block":            {agentrun.Sought{Blocks: all}, true, agentrun.Place{Row: "b653de91", Later: 1}},
		"the first block and others":    {agentrun.Sought{Blocks: all[:1], More: true}, true, agentrun.Place{Row: "b653de91", Later: 1}},
		"the texts without the picture": {agentrun.Sought{Blocks: []acp.ContentBlock{all[0], all[2], all[3]}}, false, none},
		"a message during a turn":       {agentrun.Sought{Blocks: text("Say also the word STEER.")}, true, agentrun.Place{Row: "9d930ff7"}},
		"the ID of its row":             {agentrun.Sought{ID: "9d930ff7"}, true, agentrun.Place{Row: "9d930ff7"}},
		"a message that nobody sent":    {agentrun.Sought{Blocks: text("The job ended.")}, false, none},
		"nothing to look for":           {agentrun.Sought{}, false, none},
	} {
		if found, err := program.Shows(conversation, tc.sought); found != tc.want || err != nil {
			t.Errorf("%s: shown %t (%v), want %t", name, found, err, tc.want)
		}
		if place, err := program.Place(conversation, tc.sought); place != tc.place || err != nil {
			t.Errorf("%s: the place %+v (%v), want %+v", name, place, err, tc.place)
		}
	}
	keep(t, home, shorter)
	if place, err := program.Place(conversation, agentrun.Sought{Blocks: text("What is the role word?")}); place != none || err != nil {
		t.Errorf("after a compaction the place is %+v (%v), want none", place, err)
	}
}

func TestBlocksThatOhMyPiGivesToTheModel(t *testing.T) {
	t.Parallel()
	program, _ := prepare(t)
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
