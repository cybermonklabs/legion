package codexacp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	acp "github.com/coder/acp-go-sdk"

	"github.com/sjawhar/envoy/acpclient"
)

type movingCodex struct {
	t                   *testing.T
	home                string
	calls               []string
	closeErr, resumeErr error
	next                *acpclient.Session
}

func (m *movingCodex) config() string {
	data, err := os.ReadFile(filepath.Join(m.home, "config.toml"))
	if err != nil {
		m.t.Fatal(err)
	}
	return string(data)
}

func (m *movingCodex) ID() acp.SessionId { return rootThread }

func (m *movingCodex) Close(context.Context) error {
	m.calls = append(m.calls, "close")
	return m.closeErr
}

func (m *movingCodex) Resume(_ context.Context, id acp.SessionId, r acpclient.ReopenRequest) (*acpclient.Session, error) {
	if !strings.Contains(m.config(), fmt.Sprintf("[projects.%q]\ntrust_level = \"untrusted\"", r.Cwd)) {
		m.t.Errorf("the session reopened in %s before its trust decision was recorded:\n%s", r.Cwd, m.config())
	}
	m.calls = append(m.calls, fmt.Sprintf("resume %s in %s", id, r.Cwd))
	return m.next, m.resumeErr
}

func newMovingCodex(t *testing.T) *movingCodex {
	t.Helper()
	m := &movingCodex{t: t, home: t.TempDir(), next: &acpclient.Session{}}
	writeFixture(t, filepath.Join(m.home, "config.toml"), "model = \"gpt-5.5\"\n")
	return m
}

func TestMoveReopensTheSameConversationInTheNewDirectory(t *testing.T) {
	t.Parallel()
	m, dir := newMovingCodex(t), t.TempDir()
	moved, err := Move(t.Context(), m, m, m.home, dir)
	if err != nil {
		t.Fatal(err)
	}
	if moved != m.next {
		t.Error("Move answered another session than the one it reopened")
	}
	if want := []string{"close", "resume " + rootThread + " in " + dir}; !reflect.DeepEqual(m.calls, want) {
		t.Fatalf("Codex got %q, want %q: a resume of an open session changes no directory", m.calls, want)
	}
}

func TestMoveReportsWhichStepFailed(t *testing.T) {
	t.Parallel()
	refused, dir := errors.New("refused"), t.TempDir()
	closing := newMovingCodex(t)
	closing.closeErr = refused
	if _, err := Move(t.Context(), closing, closing, closing.home, dir); !errors.Is(err, refused) {
		t.Errorf("a refused close answered %v", err)
	} else if !errors.Is(err, ErrStayed) {
		t.Errorf("a refused close does not say that the session is open: %v", err)
	}
	if want := []string{"close"}; !reflect.DeepEqual(closing.calls, want) {
		t.Errorf("after a refused close Codex got %q", closing.calls)
	}
	reopening := newMovingCodex(t)
	reopening.next, reopening.resumeErr = nil, refused
	if moved, err := Move(t.Context(), reopening, reopening, reopening.home, dir); !errors.Is(err, refused) || errors.Is(err, ErrStayed) || moved != nil {
		t.Errorf("a refused resume answered %v, %v", moved, err)
	}
	unsettled := newMovingCodex(t)
	unsettled.resumeErr = context.Canceled
	if moved, err := Move(t.Context(), unsettled, unsettled, unsettled.home, dir); !errors.Is(err, context.Canceled) || moved != unsettled.next {
		t.Errorf("a session that Codex reopened beside an error answered %v, %v: Codex holds it open", moved, err)
	}
	missing := newMovingCodex(t)
	if _, err := Move(t.Context(), missing, missing, missing.home, filepath.Join(dir, "not-yet")); !errors.Is(err, ErrStayed) || !errors.Is(err, fs.ErrNotExist) || len(missing.calls) != 0 {
		t.Errorf("a checkout that does not exist yet answered %v after %q", err, missing.calls)
	}
	relative := newMovingCodex(t)
	if _, err := Move(t.Context(), relative, relative, relative.home, "widgets-7"); err == nil || len(relative.calls) != 0 {
		t.Errorf("a relative directory answered %v after %q", err, relative.calls)
	}
}

func TestAgentLostTellsADeadCodexFromARefusedPrompt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		lost bool
	}{
		"Codex was killed": {&acp.RequestError{Code: 1001, Message: "The Codex app-server was killed by SIGKILL"}, true},
		"named by another": {fmt.Errorf("prompt: %w", &acp.RequestError{Code: 1001}), true},
		"a model error":    {&acp.RequestError{Code: -32603, Message: "Internal error"}, false},
		"no sign-in":       {&acp.RequestError{Code: -32000}, false},
		"no ACP answer":    {errors.New("closed"), false},
		"no error":         {nil, false},
	} {
		if got := AgentLost(tc.err); got != tc.lost {
			t.Errorf("%s: AgentLost = %v, want %v", name, got, tc.lost)
		}
	}
}
