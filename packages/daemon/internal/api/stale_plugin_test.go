package api

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func newStaleHarness(t *testing.T) (*harness, *bytes.Buffer) {
	t.Helper()
	h := newHarness(t)
	logs := &bytes.Buffer{}
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(), Releaser: h.runtime, Trees: h.store,
		PluginRelaunchable: true,
		State:              fakeSource{}, StateTransactions: &fakeStateTransactions{tx: &fakeTx{}},
		Log:            slog.New(slog.NewJSONHandler(logs, nil)),
		ProjectRelease: &fakeProjectRelease{},
	}).Handler
	return h, logs
}
