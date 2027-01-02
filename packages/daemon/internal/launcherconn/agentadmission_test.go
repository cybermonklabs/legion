package launcherconn

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var (
	admits = shimwire.LauncherHello{AgentPrograms: []string{"claude-code"},
		Orders: []string{shimwire.LauncherOrderAdmission, shimwire.LauncherOrderRelease}}
	// admitsWithoutRelease is the hello of a launcher from before the release: it takes admission orders, and no
	// close or release.
	admitsWithoutRelease = shimwire.LauncherHello{AgentPrograms: []string{"claude-code"}, Orders: []string{shimwire.LauncherOrderAdmission}}
)

type admissionEnd struct {
	status shimwire.LauncherAdmissionStatus
	err    error
}

func admission(t *testing.T, r Agents, pod string, generation uint64, op shimwire.AdmissionOp) <-chan admissionEnd {
	t.Helper()
	ended := make(chan admissionEnd, 1)
	go func() {
		status, err := r.AgentAdmission(t.Context(), workerToken, pod, generation, op)
		ended <- admissionEnd{status, err}
	}()
	return ended
}

func TestAnAdmissionOrderNamesItsOpAndEndsWithTheLaunchersAnswer(t *testing.T) {
	t.Parallel()
	malformed := &shimwire.LauncherOrderError{Code: shimwire.OrderMalformed, Message: "A release takes a closed gate."}
	for _, tc := range []struct {
		name   string
		op     shimwire.AdmissionOp
		answer shimwire.LauncherAdmissionAnswer
		want   shimwire.LauncherAdmissionStatus
		err    error
	}{
		{"a close with what is still to send", shimwire.AdmissionOpClose,
			shimwire.LauncherAdmissionAnswer{Status: &shimwire.LauncherAdmissionStatus{Closed: true, EndsUnsent: true, WaitsUnsent: true}},
			shimwire.LauncherAdmissionStatus{Closed: true, EndsUnsent: true, WaitsUnsent: true}, nil},
		{"a release", shimwire.AdmissionOpRelease,
			shimwire.LauncherAdmissionAnswer{Status: &shimwire.LauncherAdmissionStatus{Closed: true, Released: true}},
			shimwire.LauncherAdmissionStatus{Closed: true, Released: true}, nil},
		{"a refused release", shimwire.AdmissionOpRelease, shimwire.LauncherAdmissionAnswer{Error: malformed}, shimwire.LauncherAdmissionStatus{}, malformed},
		{"a launcher without a runner", shimwire.AdmissionOpClose, shimwire.LauncherAdmissionAnswer{Unsupported: true},
			shimwire.LauncherAdmissionStatus{}, runtime.ErrOrderNotTaken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, peer := serveAgentLogin(t, admits, agentLoginState(7, openAgent))
			ended := admission(t, r, loginPod, 7, tc.op)
			asked := answerOf[shimwire.LauncherAdmission](t, peer)
			if asked.ID == "" || asked.Generation != 7 || asked.Op != tc.op {
				t.Fatalf("the launcher got %+v, want %s of generation 7 under an id", asked, tc.op)
			}
			tc.answer.ID = asked.ID
			if err := peer.write.WriteFrame(tc.answer); err != nil {
				t.Fatal(err)
			}
			got := <-ended
			if got.status != tc.want {
				t.Errorf("the order ended with %+v, want %+v", got.status, tc.want)
			}
			var refused, wanted *shimwire.LauncherOrderError
			switch {
			case errors.As(tc.err, &wanted):
				if !errors.As(got.err, &refused) || *refused != *wanted {
					t.Errorf("the order ended with %v, want the launcher's own refusal %+v", got.err, *wanted)
				}
			case !errors.Is(got.err, tc.err):
				t.Errorf("the order ended with %v, want %v", got.err, tc.err)
			}
		})
	}
}

func TestAnAdmissionOrderGoesOnlyToALauncherThatTakesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		hello shimwire.LauncherHello
		agent *shimwire.LauncherAgent
		pod   string
		err   error
	}{
		{"a launcher that does not take it", bothOrders, openAgent, loginPod, runtime.ErrOrderNotTaken},
		{"another pod", admits, openAgent, "pod-other", runtime.ErrAgentNotOpen},
		{"no conversation open yet", admits, nil, loginPod, runtime.ErrAgentNotOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, _ := serveAgentLogin(t, tc.hello, agentLoginState(7, tc.agent))
			if got := <-admission(t, r, tc.pod, 7, shimwire.AdmissionOpClose); !errors.Is(got.err, tc.err) {
				t.Errorf("the order ended with %v, want %v", got.err, tc.err)
			}
		})
	}
}

// A launcher that takes admission orders and not the release gets no close and no release, so its gate is never closed
// for a suspend that it could not finish. Its status and open still go to it, and TakesRelease says which launcher
// takes the release.
//
// Control (run first): a daemon that sends a close to each launcher that takes admission orders sends it to the
// launcher without the release, whose gate would close, and the case fails.
func TestACloseGoesOnlyToALauncherThatTakesTheRelease(t *testing.T) {
	t.Parallel()
	for _, op := range []shimwire.AdmissionOp{shimwire.AdmissionOpClose, shimwire.AdmissionOpRelease} {
		r, _ := serveAgentLogin(t, admitsWithoutRelease, agentLoginState(7, openAgent))
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		_, err := r.AgentAdmission(ctx, workerToken, loginPod, 7, op)
		cancel()
		if !errors.Is(err, runtime.ErrOrderNotTaken) {
			t.Errorf("a %s to a launcher without the release ended with %v, want ErrOrderNotTaken", op, err)
		}
		if r.TakesRelease(workerToken, loginPod) {
			t.Error("TakesRelease of a launcher without the release = true")
		}
	}
	r, peer := serveAgentLogin(t, admitsWithoutRelease, agentLoginState(7, openAgent))
	ended := admission(t, r, loginPod, 7, shimwire.AdmissionOpStatus)
	asked := answerOf[shimwire.LauncherAdmission](t, peer)
	if asked.Op != shimwire.AdmissionOpStatus {
		t.Fatalf("the launcher without the release got %+v, want the status", asked)
	}
	if err := peer.write.WriteFrame(shimwire.LauncherAdmissionAnswer{ID: asked.ID, Status: &shimwire.LauncherAdmissionStatus{}}); err != nil {
		t.Fatal(err)
	}
	if got := <-ended; got.err != nil {
		t.Fatalf("the status of a launcher without the release ended with %v", got.err)
	}
	if r, _ := serveAgentLogin(t, admits, agentLoginState(7, openAgent)); !r.TakesRelease(workerToken, loginPod) {
		t.Error("TakesRelease of a launcher that takes the release = false")
	}
}

// PodRuns reads what each open launcher connection of a pod runs, with the number of its connection: the fence of a
// suspend compares it with what the agents reported.
func TestPodRunsReadsEachOpenLauncherConnectionOfThePod(t *testing.T) {
	t.Parallel()
	r, _ := serveAgentLogin(t, admits, agentLoginState(7, openAgent))
	runs := r.launchers.PodRuns(loginPod)
	sequence, connected := r.AgentConnection(workerToken, loginPod, 7)
	if run, ok := runs[workerToken]; len(runs) != 1 || !ok || run.Generation != 7 || !connected || run.Connection != sequence {
		t.Fatalf("PodRuns(%s) = %+v, want %s running generation 7 on connection %d", loginPod, runs, workerToken, sequence)
	}
	if runs := r.launchers.PodRuns("pod-other"); len(runs) != 0 {
		t.Errorf("PodRuns of another pod = %+v, want none", runs)
	}
}
