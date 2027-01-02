package launcher

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

type reviewCommands struct {
	run    func(context.Context, roleCommand) error
	beside func(context.Context, roleCommand) error
}

func (c reviewCommands) Run(ctx context.Context, command roleCommand) error {
	return c.run(ctx, command)
}
func (c reviewCommands) Beside(ctx context.Context, command roleCommand) error {
	return c.beside(ctx, command)
}

func TestReviewCloseCancelsKeygen(t *testing.T) {
	r := newLoginRig(t)
	started, result := make(chan struct{}), make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.login.commands = reviewCommands{run: func(ctx context.Context, _ roleCommand) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}}
	go func() { _, err := r.login.Open(ctx, r.env); result <- err }()
	<-started
	r.login.Close()
	select {
	case <-result:
	case <-time.After(100 * time.Millisecond):
		cancel()
		<-result
		t.Fatal("Close returned while keygen still ran: Open uses the parent context instead of the login context")
	}
}

func TestReviewNewEnrollmentWhileOldRefusalIsPending(t *testing.T) {
	r := newLoginRig(t)
	r.open(t)
	entered, release := make(chan struct{}), make(chan struct{})
	refused := make(chan struct{})
	calls := make(chan struct{}, 4)
	r.login.commands = reviewCommands{beside: func(ctx context.Context, _ roleCommand) error {
		calls <- struct{}{}
		select {
		case <-entered:
			<-ctx.Done()
			return ctx.Err()
		default:
			close(entered)
			<-release
			return exitedRoleCommand(roleCommand{Argv: []string{"agent-secrets"}}, shimwire.LauncherExit{Code: 76})
		}
	}}
	r.login.logf = func(format string, args ...any) {
		if strings.Contains(format, "permanently refused") {
			close(refused)
		}
	}
	if !r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "first", EnrollmentID: "old", Generation: 9}).OK {
		t.Fatal("first enrollment refused")
	}
	<-entered
	if !r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "second", EnrollmentID: "new", Generation: 9}).OK {
		t.Fatal("second enrollment refused")
	}
	close(release)
	<-refused
	<-calls
	select {
	case <-calls:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("new enrollment was acknowledged before old exit 76, but no renewer serves it")
	}
}

func TestReviewKeygenFailureDoesNotEchoStderr(t *testing.T) {
	r := newLoginRig(t)
	const fixture = "review-fixture-only-not-a-live-secret"
	r.login.commands = reviewCommands{run: func(_ context.Context, command roleCommand) error {
		_, _ = io.WriteString(command.Stderr, fixture)
		return errors.New("keygen failed")
	}}
	_, err := r.login.Open(t.Context(), r.env)
	if err == nil {
		t.Fatal("keygen failure not returned")
	}
	if strings.Contains(err.Error(), fixture) {
		t.Fatal("Open error contains the synthetic secret written to keygen stderr")
	}
	if strings.Contains(r.said.String(), fixture) {
		t.Fatalf("the launcher's log holds the synthetic secret keygen wrote to its stderr:\n%s", r.said)
	}
}

func TestReviewClosedLoginRefusesRequests(t *testing.T) {
	r := newLoginRig(t)
	r.open(t)
	r.login.Close()
	enrolled := r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "late", EnrollmentID: "old-generation", Generation: 9})
	token := r.login.Token(shimwire.AgentSecretsToken{ID: "late-token", Generation: 9})
	if enrolled.OK || token.OK {
		t.Fatalf("closed login accepted request: enrollment.OK=%v token.OK=%v", enrolled.OK, token.OK)
	}
}

func TestReviewRequestsBeforeOpenAreRefused(t *testing.T) {
	r := newLoginRig(t)
	enrolled := r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "early", EnrollmentID: "early", Generation: 9})
	token := r.login.Token(shimwire.AgentSecretsToken{ID: "early-token", Generation: 9})
	if enrolled.OK || token.OK {
		t.Fatalf("unopened login accepted request: enrollment.OK=%v token.OK=%v", enrolled.OK, token.OK)
	}
}

func TestReviewProviderKeysReachOnlyProgram(t *testing.T) {
	r := newLoginRig(t)
	dir := t.TempDir()
	const fixture = "review-provider-fixture"
	if err := os.WriteFile(filepath.Join(dir, "ANTHROPIC_API_KEY"), []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	r.login.providers = dir
	seenRun, seenBeside := make(chan []string, 1), make(chan []string, 1)
	r.login.commands = reviewCommands{
		run: func(_ context.Context, cmd roleCommand) error {
			seenRun <- slices.Clone(cmd.Env)
			_, err := io.WriteString(cmd.Stdout, loginThumbprint)
			return err
		},
		beside: func(ctx context.Context, cmd roleCommand) error {
			seenBeside <- slices.Clone(cmd.Env)
			<-ctx.Done()
			return ctx.Err()
		},
	}
	program, err := r.login.Open(t.Context(), r.env)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(program, "ANTHROPIC_API_KEY="+fixture) {
		t.Fatal("provider key absent from program env")
	}
	r.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "enroll", EnrollmentID: "current", Generation: 9})
	for name, env := range map[string][]string{"keygen": <-seenRun, "renew": <-seenBeside} {
		if slices.Contains(env, "ANTHROPIC_API_KEY="+fixture) {
			t.Errorf("provider key reached %s", name)
		}
	}
}

func TestReviewGenerationAcrossStopAndNewStart(t *testing.T) {
	old := newLoginRig(t)
	old.open(t)
	current := newLoginRig(t)
	current.login.generation = 10
	current.open(t)
	current.commands.m.child = &child{generation: 10, login: current.login}
	old.login.Close()
	result := current.commands.m.agentSecretsEnrollment(shimwire.AgentSecretsEnrollment{ID: "late", EnrollmentID: "old", Generation: 9})
	if result.OK {
		t.Fatal("old request reached new generation")
	}
	if _, err := os.Stat(filepath.Join(current.keyDir, agentSecretsEnrollmentFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old request wrote new enrollment")
	}
}

func TestReviewRetainedOldLoginCannotOverwriteNewEnrollment(t *testing.T) {
	old := newLoginRig(t)
	old.open(t)
	manager := old.commands.m
	retained := manager.runLogin()
	old.login.Close()
	current := newLoginRig(t)
	current.login.generation = 10
	current.login.keyDir = old.keyDir
	current.open(t)
	manager.child = &child{generation: 10, login: current.login}
	if got := current.login.Enroll(shimwire.AgentSecretsEnrollment{ID: "new", EnrollmentID: "new-generation", Generation: 10}); !got.OK {
		t.Fatal("new enrollment refused")
	}
	got := retained.Enroll(shimwire.AgentSecretsEnrollment{ID: "stale", EnrollmentID: "old-generation", Generation: 9})
	data, err := os.ReadFile(filepath.Join(old.keyDir, agentSecretsEnrollmentFile))
	if err != nil {
		t.Fatal(err)
	}
	if got.OK || string(data) != "new-generation\n" {
		t.Fatalf("request captured before stop overwrote new generation: accepted=%v file=%q", got.OK, data)
	}
}

func TestReviewOpenUsesBoundForKeygen(t *testing.T) {
	r := newLoginRig(t)
	r.login.commands = reviewCommands{run: func(ctx context.Context, _ roleCommand) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > agentSecretsKeygenBound {
			t.Error("keygen receives no startup bound")
		}
		return context.DeadlineExceeded
	}}
	if _, err := r.login.Open(context.Background(), r.env); err == nil {
		t.Fatal("bounded keygen failure permitted startup")
	}
}

func TestReviewProviderFileAndDispatchCredentialRules(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     []string
		file    string
		allowed bool
	}{
		{name: "file variable wins", env: []string{"ANTHROPIC_API_KEY_FILE=/role/provider"}, file: "ANTHROPIC_API_KEY", allowed: true},
		{name: "Dispatch token refused", env: []string{"DISPATCH_TOKEN_BROKER=1"}, file: "DISPATCH_TOKEN"},
		{name: "Dispatch token file refused", env: []string{"DISPATCH_TOKEN_BROKER=1"}, file: "DISPATCH_TOKEN_FILE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLoginRig(t)
			dir := t.TempDir()
			r.login.providers = dir
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte("review-provider-fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			env, err := r.login.Open(t.Context(), append(slices.Clone(r.env), tc.env...))
			if tc.allowed {
				if err != nil {
					t.Fatal(err)
				}
				if slices.Contains(env, tc.file+"=review-provider-fixture") {
					t.Fatal("file variable did not win")
				}
			} else if err == nil {
				t.Fatal("Dispatch credential from providers was accepted")
			}
		})
	}
}
