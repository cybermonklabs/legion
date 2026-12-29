package enroll

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

const (
	enrollmentTookNameFromSignIn = "broker: an enrollment took a session name from a Dispatch sign-in of its own person"
	enrollmentTookNameDeclared   = "broker: an enrollment took a session name as BROKER_SESSION_HANDOVERS declares"
)

func signInTakes(capture *logtest.Recorder) []nameTake {
	return takesLogged(capture, enrollmentTookNameFromSignIn)
}

func takesLogged(capture *logtest.Recorder, message string) []nameTake {
	var takes []nameTake
	for _, r := range capture.Records() {
		if r.Message != message {
			continue
		}
		take := nameTake{Level: r.Level}
		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "session":
				take.Session = a.Value.String()
			case "from":
				take.From = a.Value.String()
			case "to":
				take.To = a.Value.String()
			case "enrollment":
				take.Enrollment = a.Value.String()
			}
			return true
		})
		takes = append(takes, take)
	}
	return takes
}

func TestAPersonsEnrolmentTakesTheNameTheirOwnDispatchSignInHolds(t *testing.T) {
	ctx := context.Background()
	const signIn = "consented:ada@example.com:4f1c2b9e-0000-4000-8000-000000000001"
	for _, c := range []struct {
		name, holder, person, refusal string
	}{
		{name: "the person's own sign-in", holder: signIn, person: "ada@example.com"},
		{name: "another person's sign-in", holder: signIn, person: "grace@example.com", refusal: "held by another person's Dispatch sign-in"},
		{name: "a machine's own identity", holder: "google:fleet@example-project.iam.gserviceaccount.com", person: "ada@example.com", refusal: "held by a machine's own Google identity"},
		{name: "a pod's account", holder: "account:system:serviceaccount:agent-sessions:agent-session", person: "ada@example.com", refusal: "held by a Kubernetes service account's pods"},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := newService(t)
			capture := &logtest.Recorder{}
			logtest.SetDefault(t, capture)
			const session = "01a294ea-93f5-736f-bfff-c003ea7fcb8f"
			if _, err := svc.Sessions.BindSession(ctx, session, c.holder, false, time.Now().Add(time.Hour)); err != nil {
				t.Fatalf("the holder %q claims %s: %v", c.holder, session, err)
			}
			cred := mintCredential(t, svc, str(c.person), nil, "host-devbox")
			enrolled, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "host-1", Thumbprint: "tp-host-1", SessionID: str(session)})
			if c.refusal != "" {
				if !errors.Is(err, ErrSessionHeld) {
					t.Fatalf("the enrolment over %q = %v, want ErrSessionHeld", c.holder, err)
				}
				if !strings.Contains(err.Error(), c.refusal) || !strings.Contains(err.Error(), session) {
					t.Fatalf("the refusal reads %q, want it to name %s and say %q", err, session, c.refusal)
				}
				for _, leaked := range []string{c.holder, "ada@example.com", "fleet@example-project", "agent-session", "4f1c2b9e"} {
					if strings.Contains(err.Error(), leaked) {
						t.Fatalf("the refusal reads %q, want nothing of who holds the name in it (%q)", err, leaked)
					}
				}
				if got := sessionNameHolder(t, svc, session); got != c.holder {
					t.Fatalf("%s is held by %q after the refusal, want %q still", session, got, c.holder)
				}
				if takes := signInTakes(capture); len(takes) != 0 {
					t.Fatalf("the refused enrolment logged takes %+v, want none", takes)
				}
				return
			}
			if err != nil {
				t.Fatalf("the person's enrolment over their own sign-in's name = %v, want it enrolled", err)
			}
			person := "person:" + c.person
			if got := sessionNameHolder(t, svc, session); got != person {
				t.Fatalf("%s is held by %q, want the person %q", session, got, person)
			}
			want := []nameTake{{Level: slog.LevelWarn, Session: session, From: c.holder, To: person, Enrollment: enrolled.ID.String()}}
			if got := signInTakes(capture); !slices.Equal(got, want) {
				t.Fatalf("the take logged %+v, want exactly %+v", got, want)
			}
			if takes := nameTakes(capture); len(takes) != 0 {
				t.Fatalf("the take also logged a paired-account take %+v, want none", takes)
			}
		})
	}
}

func TestAPersonsEnrolmentTakesAMachinesNameOnlyByADeclaredHandover(t *testing.T) {
	ctx := context.Background()
	const session = "01a294ea-93f5-736f-bfff-c003ea7fcb8f"
	const machine = "google:fleet@example-project.iam.gserviceaccount.com"
	for _, c := range []struct {
		name, person string
		declared     bool
		refusal      string
	}{
		{name: "no handover is declared", person: "ada@example.com", refusal: "held by a machine's own Google identity"},
		{name: "the handover names another person", person: "grace@example.com", declared: true, refusal: "held by a machine's own Google identity"},
		{name: "the handover names this person", person: "ada@example.com", declared: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := newService(t)
			capture := &logtest.Recorder{}
			logtest.SetDefault(t, capture)
			if c.declared {
				svc.Sessions.(*oauthstore.Store).SetSessionHandovers([]oauthstore.SessionHandover{{Session: session, From: machine, To: "person:ada@example.com"}})
			}
			if _, err := svc.Sessions.BindSession(ctx, session, machine, false, time.Now().Add(time.Hour)); err != nil {
				t.Fatalf("the machine claims %s: %v", session, err)
			}
			cred := mintCredential(t, svc, str(c.person), nil, "host-devbox")
			enrolled, err := svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: "host-1", Thumbprint: "tp-host-1", SessionID: str(session)})
			if c.refusal != "" {
				if !errors.Is(err, ErrSessionHeld) || !strings.Contains(err.Error(), c.refusal) {
					t.Fatalf("the enrolment = %v, want ErrSessionHeld saying %q", err, c.refusal)
				}
				if got := sessionNameHolder(t, svc, session); got != machine {
					t.Fatalf("%s is held by %q after the refusal, want the machine still", session, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("the declared person's enrolment = %v, want it enrolled", err)
			}
			if got := sessionNameHolder(t, svc, session); got != "person:ada@example.com" {
				t.Fatalf("%s is held by %q, want person:ada@example.com", session, got)
			}
			want := []nameTake{{Level: slog.LevelInfo, Session: session, From: machine, To: "person:ada@example.com", Enrollment: enrolled.ID.String()}}
			if got := takesLogged(capture, enrollmentTookNameDeclared); !slices.Equal(got, want) {
				t.Fatalf("the handover logged %+v, want exactly %+v", got, want)
			}
			if paired, signIn := nameTakes(capture), signInTakes(capture); len(paired) != 0 || len(signIn) != 0 {
				t.Fatalf("the handover also logged other takes: paired %+v, sign-in %+v", paired, signIn)
			}
		})
	}
}
