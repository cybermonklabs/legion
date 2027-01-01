package launcherconn

import (
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var admits = shimwire.LauncherHello{AgentPrograms: []string{"claude-code"}, Orders: []string{shimwire.LauncherOrderAdmission}}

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
