package natslogin

import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestTheLoginIsPendingBeforeItStarts(t *testing.T) {
	t.Parallel()
	if err := new(Sets).LoginReady(); !errors.Is(err, natscallout.ErrLoginPending) {
		t.Fatalf("the health check before the auth service starts: %v, want %v", err, natscallout.ErrLoginPending)
	}
}

func TestTheProgramsReachTodaysServersAndTheNewOnes(t *testing.T) {
	t.Parallel()
	const refused = "no account is named that agents' pods run as"
	options := Options{
		NATS:     config.NATSCallout{Protected: &natsgrant.ProtectedConsumers{}},
		Programs: &natscallout.Programs{GoogleProjects: []string{"example-project"}},
	}
	written := &logtest.Buffer{}
	deps := natscallout.Deps{Log: slog.New(slog.NewTextHandler(written, nil))}
	answering := func() { t.Error("the login answers") }

	sets := new(Sets)
	err := sets.Start(t.Context(), &Login{options: options}, deps, answering, func(error) {})
	if err == nil || !strings.Contains(err.Error(), refused) {
		t.Errorf("the start at today's servers: %v, want an error with %q", err, refused)
	}
	sets.answerNewServers(t.Context(), options, deps, answering)
	if !strings.Contains(written.String(), refused) {
		t.Errorf("the start at the new servers wrote %q, want %q in it", written, refused)
	}
}
