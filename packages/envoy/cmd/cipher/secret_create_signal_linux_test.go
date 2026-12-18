//go:build linux && (amd64 || arm64)

// packages/envoy/cmd/cipher/secret_create_signal_linux_test.go
//
// A signal between the store making a secret and that secret holding its value, in a real process:
// TestCreateSignalHelper runs `secret create NEW_TEST` against its own fake store and fake broker,
// printing each store call and each reread as it is made, and the tests signal it while it reads a
// value piped in, or while a store call is in flight, once or twice.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"golang.org/x/sys/unix"
	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestCreateSignalHelper is the process the tests below signal. It creates on GCP's fake Secret
// Manager, or, with AGENT_SECRETS_CREATE_STORE=aws, on awstest.Local through the AWS backend, or,
// with AGENT_SECRETS_CREATE_STORE=memory, on the memory store's file AGENT_SECRETS_CREATE_FILE
// names, printing APPLIED <call> once a memory write has changed the file.
// AGENT_SECRETS_CREATE_ADD makes the GCP store answer AddSecretVersion "unavailable" without
// storing the value, or "lost" (Unavailable) once it has stored it. AGENT_SECRETS_CREATE_HOLD,
// <method>:<duration>, holds each call of that method that long before the store answers it, so a
// signal can arrive while it is in flight; <method>:signal holds it until this process has received
// a signal, so the signal arrives while it is in flight whatever the load; <method>:self-<SIGNAL>
// (self-INT, self-HUP) sends this process that signal as the call begins and holds the call until
// the signal is received and from then on, never answering it, so the call ends only at its own
// deadline, which the signal is sure to come before. AGENT_SECRETS_CREATE_HELD_ANSWER=DeadlineExceeded
// makes the GCP store answer a self-held call DEADLINE_EXCEEDED once the signal is received, as a
// call whose time ran out answers, and print DEADLINE <method> <time left> with the time the call had
// left of its deadline when it arrived. AGENT_SECRETS_CREATE_DEADLINE
// is the deadline on each store call (testStores.callDeadline). It prints READING at its first read of
// the value, CALL <method> at each store call (on AWS, CreateSecret alone), CREATED once a held GCP
// CreateSecret has made the secret, SIGNALLED <signal> each time it receives a signal it does not
// ignore, REREAD <name> at each broker reread, and RETURNED <exit code> when the create returns.
func TestCreateSignalHelper(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (awstest.Use, t.Setenv at use.go:36); it signals the test process or changes its signal handling (a signal to this process (unix.Kill) at secret_create_signal_linux_test.go:77); it sets a package variable the package's other tests read (secretStdin set at secret_create_signal_linux_test.go:141).
	if os.Getenv("AGENT_SECRETS_CREATE_HELPER") == "" {
		t.Skip("subprocess helper")
	}
	stores := newTestStores(t)
	if d := os.Getenv("AGENT_SECRETS_CREATE_DEADLINE"); d != "" {
		deadline, err := time.ParseDuration(d)
		if err != nil {
			t.Fatal(err)
		}
		stores.callDeadline = secretstore.CallDeadline(deadline)
	}
	signalled := acknowledgeSignals()
	held, holdFor, _ := strings.Cut(os.Getenv("AGENT_SECRETS_CREATE_HOLD"), ":")
	heldAnswer := os.Getenv("AGENT_SECRETS_CREATE_HELD_ANSWER")
	if heldAnswer != "" && heldAnswer != "DeadlineExceeded" {
		t.Fatalf("AGENT_SECRETS_CREATE_HELD_ANSWER is %q; it answers DeadlineExceeded alone", heldAnswer)
	}
	var hold func()
	switch name, self := strings.CutPrefix(holdFor, "self-"); {
	case holdFor == "signal":
		hold = func() { <-signalled }
	case self:
		sig := unix.SignalNum("SIG" + name)
		if sig == 0 {
			t.Fatalf("AGENT_SECRETS_CREATE_HOLD names no signal %q", name)
		}
		hold = func() {
			if err := unix.Kill(os.Getpid(), sig); err != nil {
				t.Error(err)
			}
			<-signalled
			if heldAnswer != "" {
				return
			}
			select {}
		}
	default:
		d, err := time.ParseDuration(holdFor)
		if held != "" && err != nil {
			t.Fatal(err)
		}
		hold = func() { time.Sleep(d) }
	}
	switch os.Getenv("AGENT_SECRETS_CREATE_STORE") {
	case "aws":
		local := awstest.NewLocal()
		served := servedBy(local)
		startSecretBroker(t, func(name string) Reread {
			fmt.Println("REREAD", name)
			return served(name)
		})
		awstest.Use(t, &stores.aws, announcedCreate{Local: local, held: held == "CreateSecret", hold: hold}, testAccount, adaSignIn)
	case "memory":
		path := os.Getenv("AGENT_SECRETS_CREATE_FILE")
		served := memoryServedBy(path)
		startSecretBrokerWith(t, memorySettings(path), func(name string) Reread {
			fmt.Println("REREAD", name)
			return served(name)
		})
		stores.memory.Applied = func(call string) { fmt.Println("APPLIED", call) }
	default:
		fake := gcptest.NewFakeSecretManager()
		switch os.Getenv("AGENT_SECRETS_CREATE_ADD") {
		case "unavailable":
			fake.RefuseMethods = map[string]codes.Code{"AddSecretVersion": codes.Unavailable}
		case "lost":
			fake.AnswerAfter = map[string]codes.Code{"AddSecretVersion": codes.Unavailable}
		}
		if os.Getenv("AGENT_SECRETS_CREATE_LOST_INITIAL_ANSWER") != "" {
			if fake.AnswerAfter == nil {
				fake.AnswerAfter = map[string]codes.Code{}
			}
			fake.AnswerAfter["CreateSecret"] = codes.Unavailable
		}
		if heldAnswer != "" {
			if fake.RefuseMethods == nil {
				fake.RefuseMethods = map[string]codes.Code{}
			}
			fake.RefuseMethods[held] = codes.DeadlineExceeded
		}
		slowGet, _ := time.ParseDuration(os.Getenv("AGENT_SECRETS_CREATE_PLANT_SLOW_GET"))
		fake.BeforeCall = func(method string) {
			fmt.Println("CALL", method)
			// Plant, scratch only: the fake answers GetSecret this late, as a loaded runner did.
			if method == "GetSecret" && slowGet > 0 {
				time.Sleep(slowGet)
			}
			if method == held && method != "CreateSecret" {
				if heldAnswer != "" {
					fake.Mu.Lock()
					i := len(fake.Methods) - 1
					for i > 0 && fake.Methods[i] != method {
						i--
					}
					left := fake.Deadlines[i]
					fake.Mu.Unlock()
					fmt.Println("DEADLINE", method, left.Round(time.Second))
				}
				hold()
			}
		}
		fake.AfterCall = func(method string) {
			if method == "CreateSecret" && method == held {
				fmt.Println("CREATED")
				hold()
			}
		}
		gcptest.UseFake(t, &stores.gcp, fake)
		gcptest.UseIdentity(t, &stores.gcp, "authorized_user", "ada@example.com")
		served := gcpServedBy(fake, gcpTestSettings())
		startSecretBrokerWith(t, gcpTestSettings(), func(name string) Reread {
			fmt.Println("REREAD", name)
			return served(name)
		})
	}
	secretStdin = &onFirstRead{r: os.Stdin, first: func() { fmt.Println("READING") }}
	code := runSecretForms(stores.env(), []string{"create", "NEW_TEST", "--owner", "ada@example.com", "--tier", "agent"}, os.Stdout, os.Stderr)
	fmt.Println("RETURNED", code)
}

// acknowledgeSignals prints SIGNALLED <signal> each time this process receives one of
// createSignals, and answers a channel closed at the first. It watches only the signals this
// process did not inherit as ignored, as watchCreateSignals does, so an ignored one stays ignored;
// os/signal hands each signal to every channel watching it, so the create's own watch gets it too,
// and exitBySignal's signal.Reset ends both.
func acknowledgeSignals() <-chan struct{} {
	signalled := make(chan struct{})
	var watched []os.Signal
	for _, sig := range createSignals {
		if !signal.Ignored(sig) {
			watched = append(watched, sig)
		}
	}
	if len(watched) == 0 {
		return signalled
	}
	seen := make(chan os.Signal, 8)
	signal.Notify(seen, watched...)
	go func() {
		first := sync.OnceFunc(func() { close(signalled) })
		for sig := range seen {
			fmt.Println("SIGNALLED", signalNoun(sig))
			first()
		}
	}()
	return signalled
}

// announcedCreate is awstest.Local printing CALL CreateSecret at each CreateSecret, and, where held,
// answering it only once hold returns, or with its context's error once that ends first, as the AWS
// SDK does.
type announcedCreate struct {
	*awstest.Local
	held bool
	hold func()
}

func (a announcedCreate) CreateSecret(ctx context.Context, in *secretsmanager.CreateSecretInput, o ...func(*secretsmanager.Options)) (*secretsmanager.CreateSecretOutput, error) {
	fmt.Println("CALL CreateSecret")
	if a.held {
		released := make(chan struct{})
		go func() {
			a.hold()
			close(released)
		}()
		select {
		case <-released:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return a.Local.CreateSecret(ctx, in, o...)
}

// createProcess is a TestCreateSignalHelper process: its standard input, a pipe held open until
// the test writes or closes it, everything it printed, and a channel closed once it has been waited
// for, with what the wait answered.
type createProcess struct {
	t       *testing.T
	cmd     *exec.Cmd
	stdin   io.WriteCloser
	out     *syncWriter
	waited  chan struct{}
	waitErr error
}

// startCreate starts cmd, a command that runs TestCreateSignalHelper, with env added to its
// environment, killing it if the test ends first. Where this test process is itself killed and
// runs no cleanup, the helper is killed with it (its parent-death signal), so it does not outlive
// the test binary holding a store call for up to an hour (heldDeadline). The signal follows the
// thread that started the helper, so one goroutine holds that thread from Start until the helper
// has been waited for, and it is the one that waits: the rows read the end from waited.
func startCreate(t *testing.T, cmd *exec.Cmd, env ...string) *createProcess {
	t.Helper()
	cmd.Env = append(append(os.Environ(), "AGENT_SECRETS_CREATE_HELPER=1"), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	p := &createProcess{t: t, cmd: cmd, stdin: stdin, out: &syncWriter{}, waited: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = p.out, p.out
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			started <- err
			return
		}
		started <- nil
		p.waitErr = cmd.Wait()
		close(p.waited)
	}()
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-p.waited
	})
	return p
}

// helperCommand runs TestCreateSignalHelper with each of createSignals at its default action
// (`env --default-signal`), so it does not inherit one this test process ignores (a job run in the
// background of a script ignores SIGINT and SIGQUIT, nohup SIGHUP), at which the create rightly
// goes on.
func helperCommand() *exec.Cmd {
	return exec.Command("env", "--default-signal=HUP,INT,QUIT,TERM", os.Args[0], "-test.run=^TestCreateSignalHelper$")
}

// waitFor returns once the process has printed want, failing the test once the moment the waits of
// these tests give up has passed (waitsGaveUp).
func (p *createProcess) waitFor(want string) {
	p.t.Helper()
	if !testwait.HeldBeforeGiveUp(p.t, func() bool { return strings.Contains(p.out.String(), want) }) {
		p.t.Fatalf("the create never printed %q, %s before the test binary's deadline: %q", want, waitMargin, p.out.String())
	}
}

// signal sends sig to the process.
func (p *createProcess) signal(sig syscall.Signal) {
	p.t.Helper()
	if err := p.cmd.Process.Signal(sig); err != nil {
		p.t.Fatal(err)
	}
}

// endedBy waits for the process and fails the test unless sig ended it, the create never having
// returned. The wait's one bound is the moment the waits of these tests give up (waitsGaveUp): a
// process sig did not end fails the test then, and is killed. That bound decides only whether the
// process ended; whether the signal, not the store call's own deadline, ended it is the row's to
// show (endsAtOnceBy).
func (p *createProcess) endedBy(sig syscall.Signal) string {
	p.t.Helper()
	if _, ok := testwait.Received(p.t, p.waited); !ok {
		_ = p.cmd.Process.Kill()
		<-p.waited
		p.t.Fatalf("the create had not ended %s before the test binary's deadline, output %q; want it ended by %s by then", waitMargin, p.out.String(), sig)
	}
	out := p.out.String()
	if ws := p.cmd.ProcessState.Sys().(syscall.WaitStatus); !ws.Signaled() || ws.Signal() != sig || strings.Contains(out, "RETURNED") {
		p.t.Fatalf("the create ended %v, output %q; want it ended by %s before it returned", p.cmd.ProcessState, out, sig)
	}
	return out
}

// heldDeadline is the deadline on each store call (AGENT_SECRETS_CREATE_DEADLINE) of the rows whose
// second signal interrupts the first signal's cleanup: with the store holding its answer for an
// hour, the signal must end the process without waiting for that answer.
const heldDeadline = "AGENT_SECRETS_CREATE_DEADLINE=1h"

// endsAtOnceBy sends sig and answers the output after endedBy has read its actual wait status.
// The store call stays held (heldDeadline), so a signal path that waits behind it cannot end while
// the test waits. The wait status must name sig, not an exit of the create's own. This measures
// the cause of the end, not elapsed time in another process that the machine can starve alone.
func (p *createProcess) endsAtOnceBy(sig syscall.Signal) string {
	p.t.Helper()
	p.signal(sig)
	return p.endedBy(sig)
}

// A signal after the store has created the container but before its answer arrives must wait
// for that answer and delete the container, just as a signal while reading the value does. The
// store holds its answer until the process has received the signal.
func TestCreateSignalBeforeTheCreateAnswerDeletesTheEmptySecret(t *testing.T) {
	t.Parallel()
	p := startCreate(t, helperCommand(), "AGENT_SECRETS_CREATE_HOLD=CreateSecret:signal")
	p.waitFor("CREATED")
	p.signal(syscall.SIGTERM)
	out := p.endedBy(syscall.SIGTERM)
	if strings.Count(out, "CALL DeleteSecret") != 1 || !strings.Contains(out, "REREAD NEW_TEST") || strings.Contains(out, "CALL AddSecretVersion") {
		t.Fatalf("output %q; want the empty secret deleted once and reread, with no value added", out)
	}
}

// A second signal while the first waits on a CreateSecret the store never answers ends the
// process without waiting for that call, naming the empty secret that may stay and its cleanup
// command. The second is sent only once the process has received the first, so the two cannot merge.
func TestCreateSecondSignalBeforeTheCreateAnswerNamesWhatMayStay(t *testing.T) {
	t.Parallel()
	p := startCreate(t, helperCommand(), "AGENT_SECRETS_CREATE_HOLD=CreateSecret:1h", heldDeadline)
	p.waitFor("CREATED")
	p.signal(syscall.SIGINT)
	p.waitFor("SIGNALLED interrupt")
	out := p.endsAtOnceBy(syscall.SIGTERM)
	if !strings.Contains(out, "a second signal") || !strings.Contains(out, clearEmptySecret) {
		t.Fatalf("output %q; want the interrupted create's empty secret and its cleanup command", out)
	}
}

// A signal while the create settles a CreateSecret whose answer was lost waits for that settling,
// which deletes the empty secret it made and rereads once. The read back is held until the process
// has received the signal.
func TestCreateSignalDuringInitialRecoveryDeletesTheEmptySecret(t *testing.T) {
	t.Parallel()
	p := startCreate(t, helperCommand(), "AGENT_SECRETS_CREATE_LOST_INITIAL_ANSWER=1", "AGENT_SECRETS_CREATE_HOLD=GetSecret:signal")
	p.waitFor("CALL GetSecret")
	p.signal(syscall.SIGHUP)
	out := p.endedBy(syscall.SIGHUP)
	if strings.Count(out, "CALL DeleteSecret") != 1 || strings.Count(out, "REREAD NEW_TEST") != 1 || strings.Contains(out, "CALL AddSecretVersion") {
		t.Fatalf("output %q; want initial recovery to delete and reread once, without adding a value", out)
	}
}

// TestCreateSignalWhileReadingDeletesTheEmptySecret: a hang-up, an interrupt, a quit or a
// termination while the create reads a value piped in ends the process by that signal, the value
// never stored: on GCP, whose create made the empty secret first, after deleting it and asking
// the broker to reread the name; on the memory store, whose create makes nothing before the
// value, with no write at all.
func TestCreateSignalWhileReadingDeletesTheEmptySecret(t *testing.T) {
	t.Parallel()
	for _, store := range []string{"gcp", "memory"} {
		for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM} {
			t.Run(store+"/"+unix.SignalName(sig), func(t *testing.T) {
				env, file := createStoreEnv(t, store)
				p := startCreate(t, helperCommand(), env...)
				p.waitFor("READING")
				p.signal(sig)
				out := p.endedBy(sig)
				switch store {
				case "gcp":
					if strings.Count(out, "CALL DeleteSecret") != 1 || !strings.Contains(out, "REREAD NEW_TEST") || strings.Contains(out, "CALL AddSecretVersion") {
						t.Fatalf("output %q; want the empty secret deleted once and reread, and no value added", out)
					}
				case "memory":
					if strings.Contains(out, "APPLIED") || len(readMemoryFile(t, file)) != 0 {
						t.Fatalf("output %q, file %v; want no write: the create made nothing before the value", out, readMemoryFile(t, file))
					}
				}
			})
		}
	}
}

// createStoreEnv is the helper's environment for a create on store, gcp or memory, and for memory
// the empty secrets file it writes.
func createStoreEnv(t *testing.T, store string) (env []string, file string) {
	t.Helper()
	if store != "memory" {
		return nil, ""
	}
	file = filepath.Join(t.TempDir(), "secrets.json")
	writeMemoryFile(t, file, nil)
	return []string{"AGENT_SECRETS_CREATE_STORE=memory", "AGENT_SECRETS_CREATE_FILE=" + file}, file
}

// TestCreateSignalWhileTheAddIsInFlightWaitsForItsAnswer: a signal that arrives while the add of
// the value is in flight waits for the store's answer before it decides anything; the store holds
// that answer until the process has received the signal. An add the store answered with no
// definite refusal never leads to a delete, since the add may have stored the value, or may still:
// one refused as unavailable is listed, found empty, and kept, the create saying a late add may
// still land; one the store carried out and whose answer was lost is listed, found holding a
// version, and kept, the create saying the value may have been stored; both reread the name. One
// the store answered as done has stored the value: the create says so, on the line a create that
// ends as it should prints, and asks the broker to reread the name. The process then ends by that
// signal.
func TestCreateSignalWhileTheAddIsInFlightWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, add string
		sig       syscall.Signal
		want      []string
		not       []string
	}{
		{"the add refused as unavailable", "unavailable", syscall.SIGINT,
			[]string{"CALL ListSecretVersions", "a late add may still land", "REREAD NEW_TEST"}, []string{"CALL DeleteSecret", "may have been stored"}},
		{"the add carried out and its answer lost", "lost", syscall.SIGTERM,
			[]string{"CALL ListSecretVersions", "may have been stored", "REREAD NEW_TEST"}, []string{"CALL DeleteSecret"}},
		{"the add answered as done", "", syscall.SIGINT,
			[]string{"created NEW_TEST in GCP Secret Manager project", "REREAD NEW_TEST"}, []string{"CALL ListSecretVersions", "CALL DeleteSecret"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := startCreate(t, helperCommand(), "AGENT_SECRETS_CREATE_HOLD=AddSecretVersion:signal", "AGENT_SECRETS_CREATE_ADD="+row.add)
			p.waitFor("READING")
			_, _ = io.WriteString(p.stdin, "shh")
			_ = p.stdin.Close()
			p.waitFor("CALL AddSecretVersion")
			p.signal(row.sig)
			out := p.endedBy(row.sig)
			for _, want := range row.want {
				if !strings.Contains(out, want) {
					t.Fatalf("output %q; want %q", out, want)
				}
			}
			for _, not := range row.not {
				if strings.Contains(out, not) {
					t.Fatalf("output %q; want no %q", out, not)
				}
			}
		})
	}
}

// TestCreateSignalDuringAnAWSCreateThatSucceedsSaysItWasStored: on AWS, a signal that arrives while
// the one CreateSecret is in flight waits for its answer; one the store answers as done has made
// the secret with its value, so the create says it was stored, on the line a create that ends as
// it should prints, asks the broker to reread the name, and only then ends by the signal.
func TestCreateSignalDuringAnAWSCreateThatSucceedsSaysItWasStored(t *testing.T) {
	t.Parallel()
	p := startCreate(t, helperCommand(), "AGENT_SECRETS_CREATE_STORE=aws", "AGENT_SECRETS_CREATE_HOLD=CreateSecret:signal")
	p.waitFor("READING")
	_, _ = io.WriteString(p.stdin, "shh")
	_ = p.stdin.Close()
	p.waitFor("CALL CreateSecret")
	p.signal(syscall.SIGTERM)
	out := p.endedBy(syscall.SIGTERM)
	if n := strings.Count(out, "created NEW_TEST in AWS Secrets Manager account"); n != 1 || !strings.Contains(out, "REREAD NEW_TEST") {
		t.Fatalf("output %q says %d times that NEW_TEST was created; want once, and the name reread", out, n)
	}
}

// TestCreateFirstSignalDuringAnAWSCreateSaysWhatTheStoreMayHold: a first signal that arrives while
// AWS's one CreateSecret is in flight waits for it; a CreateSecret that then runs out of its
// deadline may have made the secret with its value, and the signal's cleanup says so, once, naming
// the command that tells which, before the process ends by the signal. The helper sends itself the
// signal as the call begins (self-HUP), so the signal comes inside the deadline however loaded the
// machine.
func TestCreateFirstSignalDuringAnAWSCreateSaysWhatTheStoreMayHold(t *testing.T) {
	t.Parallel()
	p := startCreate(t, helperCommand(), "AGENT_SECRETS_CREATE_STORE=aws", "AGENT_SECRETS_CREATE_HOLD=CreateSecret:self-HUP", "AGENT_SECRETS_CREATE_DEADLINE=500ms")
	p.waitFor("READING")
	_, _ = io.WriteString(p.stdin, "shh")
	_ = p.stdin.Close()
	p.waitFor("SIGNALLED hang-up")
	out := p.endedBy(syscall.SIGHUP)
	for _, want := range []string{"did not answer within 500ms", "`agent-secrets secret show NEW_TEST`"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output %q; want %q", out, want)
		}
	}
	if n := strings.Count(out, "the store may hold NEW_TEST"); n != 1 {
		t.Fatalf("output %q says %d times what the store may hold; want once", out, n)
	}
}

// TestCreateSignalWaitsOnAnAddUntilItsTimeRunsOut: a signal that comes while the add of the value is
// in flight waits for that add, which carries the deadline on each store call, and the add then ends
// as one that ran out of time (DEADLINE_EXCEEDED), which may have stored the value or may still: the
// create lists the secret's versions, finds none, keeps the secret, says a late add may still land,
// asks the broker to reread the name, and ends by the signal. The helper sends itself the signal as
// the add begins (self-INT), so the signal comes while the add is in flight however loaded the
// machine, and the store answers the add DEADLINE_EXCEEDED once the signal has come.
//
// The store answers the add, rather than the add running out at a short deadline, because the one
// deadline bounds every store call of the create: at 500 ms, a loaded runner kept the fake's answer
// to the cleanup's read of the secret past it (#10199's merge group, run 50173848175), and the
// create then left the secret unread. The row runs at heldDeadline, so no call the store answers
// can run out, and checks that the add arrived with that deadline. That a call the store never
// answers ends at its deadline is TestSecretCreateEndsAStoreCallThatNeverAnswersAtItsDeadline's.
func TestCreateSignalWaitsOnAnAddUntilItsTimeRunsOut(t *testing.T) {
	t.Parallel()
	p := startCreate(t, helperCommand(), "AGENT_SECRETS_CREATE_HOLD=AddSecretVersion:self-INT", "AGENT_SECRETS_CREATE_HELD_ANSWER=DeadlineExceeded", heldDeadline)
	p.waitFor("READING")
	_, _ = io.WriteString(p.stdin, "shh")
	_ = p.stdin.Close()
	p.waitFor("SIGNALLED interrupt")
	out := p.endedBy(syscall.SIGINT)
	for _, want := range []string{"CALL ListSecretVersions", "answered DeadlineExceeded", "a late add may still land", "REREAD NEW_TEST"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output %q; want %q", out, want)
		}
	}
	if strings.Contains(out, "CALL DeleteSecret") {
		t.Fatalf("output %q; want no delete after an add whose answer was lost", out)
	}
	// The add arrived with the deadline on each store call, an hour, less the time it took to reach
	// the store.
	_, after, found := strings.Cut(out, "DEADLINE AddSecretVersion ")
	left, err := time.ParseDuration(strings.TrimSpace(strings.SplitN(after, "\n", 2)[0]))
	if !found || err != nil || left <= 59*time.Minute || left > time.Hour {
		t.Fatalf("output %q; want the add to arrive with the hour of heldDeadline left of its deadline (%v)", out, err)
	}
}

// Scratch control rows, not part of any change. The plant makes the fake answer GetSecret 600 ms
// late, as a loaded runner did in run 50173848175. Main's row, at a 500 ms deadline on each store
// call, must leave the secret unread as CI's did; this change's row must pass.
func TestPlantCreateSignalMainShapeLeavesTheSecretUnread(t *testing.T) {
	t.Parallel()
	p := startCreate(t, helperCommand(), "AGENT_SECRETS_CREATE_HOLD=AddSecretVersion:self-INT", "AGENT_SECRETS_CREATE_DEADLINE=500ms", "AGENT_SECRETS_CREATE_PLANT_SLOW_GET=600ms")
	p.waitFor("READING")
	_, _ = io.WriteString(p.stdin, "shh")
	_ = p.stdin.Close()
	p.waitFor("SIGNALLED interrupt")
	out := p.endedBy(syscall.SIGINT)
	if !strings.Contains(out, "before cleanup failed, so it is left as it is") || strings.Contains(out, "CALL ListSecretVersions") {
		t.Fatalf("control did not reproduce: output %q; want CI's \"before cleanup failed\" and no versions listed", out)
	}
	t.Log("reproduced: main's row leaves the secret unread and lists no versions, CI's failure")
}

func TestPlantCreateSignalFixShapeListsTheVersions(t *testing.T) {
	t.Parallel()
	p := startCreate(t, helperCommand(), "AGENT_SECRETS_CREATE_HOLD=AddSecretVersion:self-INT", "AGENT_SECRETS_CREATE_HELD_ANSWER=DeadlineExceeded", heldDeadline, "AGENT_SECRETS_CREATE_PLANT_SLOW_GET=600ms")
	p.waitFor("READING")
	_, _ = io.WriteString(p.stdin, "shh")
	_ = p.stdin.Close()
	p.waitFor("SIGNALLED interrupt")
	out := p.endedBy(syscall.SIGINT)
	for _, want := range []string{"CALL ListSecretVersions", "answered DeadlineExceeded", "a late add may still land", "REREAD NEW_TEST"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output %q; want %q", out, want)
		}
	}
	if strings.Contains(out, "CALL DeleteSecret") {
		t.Fatalf("output %q; want no delete after an add whose answer was lost", out)
	}
	t.Log("fixed: this change's row lists the versions and keeps the secret under the slow read")
}

// TestCreateSecondSignalEndsAtOnceNamingWhatMayStay: a second signal that comes while the first one
// waits on a store call in flight ends the process by that second signal, without waiting on the
// call, and says on one line the state the store may be left in and the command that clears
// or settles it: on GCP, while the add of the value is in flight, the secret may stay empty or
// holding the value, which `secret show` tells apart and gcloud clears; while the delete of the
// empty secret is in flight, that empty secret may stay, which gcloud clears; on AWS, while the
// one CreateSecret is in flight, the store may hold the secret with its value or nothing at all,
// which `secret show` tells apart. The same signal twice and two different ones both do.
func TestCreateSecondSignalEndsAtOnceNamingWhatMayStay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		env           []string
		piped         bool   // the value is piped in before the first signal, which then comes while the add is in flight
		hung          string // the call the first signal's cleanup waits on
		first, second syscall.Signal
		want, not     []string
	}{
		{"GCP, the add in flight", []string{"AGENT_SECRETS_CREATE_HOLD=AddSecretVersion:1h", heldDeadline}, true, "CALL AddSecretVersion", syscall.SIGINT, syscall.SIGINT,
			[]string{"a second signal (interrupt)", newTestID, "empty or holding the value", "`agent-secrets secret show NEW_TEST`", "`" + clearEmptySecret + "`"},
			[]string{"CALL ListSecretVersions", "CALL DeleteSecret"}},
		{"GCP, the delete in flight", []string{"AGENT_SECRETS_CREATE_HOLD=DeleteSecret:1h", heldDeadline}, false, "CALL DeleteSecret", syscall.SIGTERM, syscall.SIGTERM,
			[]string{"a second signal (termination)", "the empty secret " + newTestID, "another writer may now hold that name", "agent-secrets-create label is", "`" + clearEmptySecret + "`"},
			[]string{"holding the value", "REREAD"}},
		{"AWS, the create in flight", []string{"AGENT_SECRETS_CREATE_STORE=aws", "AGENT_SECRETS_CREATE_HOLD=CreateSecret:1h", heldDeadline}, true, "CALL CreateSecret", syscall.SIGHUP, syscall.SIGTERM,
			[]string{"a second signal (termination)", "the store may hold NEW_TEST", "or no NEW_TEST at all", "`agent-secrets secret show NEW_TEST`"},
			[]string{"REREAD"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := startCreate(t, helperCommand(), row.env...)
			p.waitFor("READING")
			if row.piped {
				_, _ = io.WriteString(p.stdin, "shh")
				_ = p.stdin.Close()
				p.waitFor(row.hung)
				p.signal(row.first)
				// The second goes only once the process has the first, so the two cannot merge.
				p.waitFor("SIGNALLED " + signalNoun(row.first))
			} else {
				p.signal(row.first)
				p.waitFor(row.hung)
			}
			out := p.endsAtOnceBy(row.second)
			for _, want := range row.want {
				if !strings.Contains(out, want) {
					t.Fatalf("output %q; want %q", out, want)
				}
			}
			for _, not := range row.not {
				if strings.Contains(out, not) {
					t.Fatalf("output %q; want no %q", out, not)
				}
			}
		})
	}
}

// TestCreateSignalInheritedIgnoredStaysIgnored: a hang-up or an interrupt the process inherited as
// ignored, as under nohup or a shell trap that ignores it, stays ignored while the create reads a
// value piped in: the read goes on, nothing is deleted, and the whole value is stored once the
// pipe closes, on GCP and on the memory store.
func TestCreateSignalInheritedIgnoredStaysIgnored(t *testing.T) {
	t.Parallel()
	requireSignalDispositions(t)
	for _, store := range []string{"gcp", "memory"} {
		t.Run(store, func(t *testing.T) {
			env, file := createStoreEnv(t, store)
			p := startCreate(t, exec.Command("bash", "-c", `trap '' HUP INT; exec "$0" -test.run='^TestCreateSignalHelper$'`, os.Args[0]), env...)
			p.waitFor("READING")
			// The create's watch on the signals is in place by the read: a signal it watched would
			// have a handler of its own and be ignored no longer.
			pid := p.cmd.Process.Pid
			for _, sig := range []syscall.Signal{syscall.SIGHUP, syscall.SIGINT} {
				if !ignores(t, pid, sig) || catches(t, pid, sig) {
					t.Fatalf("while the create reads, %s is ignored %t and caught %t; want it ignored, as inherited, and not caught", unix.SignalName(sig), ignores(t, pid, sig), catches(t, pid, sig))
				}
			}
			p.signal(syscall.SIGHUP)
			p.signal(syscall.SIGINT)
			_, _ = io.WriteString(p.stdin, "piped-value")
			_ = p.stdin.Close()
			if _, ok := testwait.Received(t, p.waited); !ok {
				t.Fatalf("the create had not ended after its value came, %s before the test binary's deadline; output %q", waitMargin, p.out.String())
			}
			if out := p.out.String(); p.waitErr != nil || !strings.Contains(out, "RETURNED 0") || !strings.Contains(out, "created NEW_TEST") || strings.Contains(out, "CALL DeleteSecret") {
				t.Fatalf("the create ended %v, output %q; want the value stored and nothing deleted", p.waitErr, out)
			}
			if store == "memory" {
				if secrets := readMemoryFile(t, file); len(secrets) != 1 || secrets[0].Value != "piped-value" {
					t.Fatalf("the memory file holds %v; want NEW_TEST with the whole value", secrets)
				}
			}
		})
	}
}
