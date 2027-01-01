package enroll

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/dispatchread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
)

const (
	carolLogin = "carol@example.com"
	bobLogin   = "bob@example.com"
	aliceLogin = "alice@example.com"
)

func withProjects(t *testing.T, svc *Service) *projectaccesstest.Server {
	t.Helper()
	dispatch := projectaccesstest.NewServer(t,
		map[string]projectaccesstest.Row{
			"PRIV": {Visibility: "private", Owner: carolLogin, Listed: []string{bobLogin}},
			"PUB":  {Visibility: "public", Owner: carolLogin},
		},
		map[string]string{bobLogin: projectaccess.MemberRestricted, aliceLogin: projectaccess.MemberFull, carolLogin: projectaccess.MemberFull})
	svc.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
	return dispatch
}

func enrolSession(t *testing.T, svc *Service, person, runtimeID string, projects ...string) (Enrollment, error) {
	t.Helper()
	cred := mintCredential(t, svc, str(person), nil, "devbox")
	return svc.Create(context.Background(), cred, Enrollment{Kind: "session", RuntimeID: runtimeID, Thumbprint: "tp-" + runtimeID, Projects: projects})
}

func TestASessionEnrollsWithProjectsItsPersonSees(t *testing.T) {
	svc := newService(t)
	withProjects(t, svc)
	for _, c := range []struct {
		person   string
		projects []string
	}{
		{carolLogin, []string{"PUB", "PRIV"}},
		{aliceLogin, []string{"PUB"}},
	} {
		enr, err := enrolSession(t, svc, c.person, "box-"+c.person, c.projects...)
		if err != nil {
			t.Fatalf("%s's session naming %v: %v", c.person, c.projects, err)
		}
		want := slices.Sorted(slices.Values(c.projects))
		if !slices.Equal(enr.Projects, want) {
			t.Errorf("%s's enrollment names %v, want %v", c.person, enr.Projects, want)
		}
		read, err := svc.Get(context.Background(), enr.ID.String())
		if err != nil || !slices.Equal(read.Projects, want) {
			t.Errorf("Get(%s's enrollment) = %v, %v; want the projects %v", c.person, read.Projects, err, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestASessionNamingAProjectItsPersonCannotSeeIsRefused(t *testing.T) {
	svc := newService(t)
	withProjects(t, svc)
	unseen, err := enrolSession(t, svc, aliceLogin, "box-alice", "PRIV", "PUB")
	if !errors.Is(err, ErrProjectNotVisible) || !strings.Contains(err.Error(), "PRIV") {
		t.Fatalf("alice's session naming PRIV and PUB = %+v, %v; want ErrProjectNotVisible naming PRIV", unseen, err)
	}
	_, missing := enrolSession(t, svc, aliceLogin, "box-alice-2", "NOPE")
	if !errors.Is(missing, ErrProjectNotVisible) || missing.Error() != strings.ReplaceAll(err.Error(), "PRIV", "NOPE") {
		t.Fatalf("alice's session naming NOPE = %v; want the refusal %q with NOPE in its place", missing, err)
	}
	var count int
	if err := svc.Store.Pool.QueryRow(context.Background(), `select count(*) from enrollments where runtime_id like 'box-alice%'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("refused enrollments wrote %d rows (%v); want none", count, err)
	}
}

func TestARestrictedMembersSignInSessionMustNameItsProjects(t *testing.T) {
	ctx := context.Background()
	enrolUnder := func(t *testing.T, svc *Service, cred Credential, runtimeID string, projects ...string) (Enrollment, error) {
		t.Helper()
		return svc.Create(ctx, cred, Enrollment{Kind: "session", RuntimeID: runtimeID, Thumbprint: "tp-" + runtimeID, Projects: projects})
	}
	svc := newService(t)
	withProjects(t, svc)
	signIn := personsSignIn(t, svc, bobLogin)
	if _, err := enrolUnder(t, svc, signIn, "box-bob-signin-none"); !errors.Is(err, ErrProjectsRequired) {
		t.Fatalf("a session under bob's sign-in naming no project = %v; want ErrProjectsRequired", err)
	}
	enr, err := enrolUnder(t, svc, signIn, "box-bob-signin-priv", "PRIV")
	if err != nil || !slices.Equal(enr.Projects, []string{"PRIV"}) {
		t.Fatalf("a session under bob's sign-in naming PRIV = projects %v, %v; want it enrolled naming [PRIV]", enr.Projects, err)
	}
	if enr, err := enrolSession(t, svc, aliceLogin, "box-alice-none"); err != nil || enr.Projects != nil {
		t.Fatalf("alice's session naming no project = %+v, %v; want it enrolled naming none", enr, err)
	}

	for _, c := range []struct {
		name  string
		serve func(t *testing.T, svc *Service)
		cause error
	}{
		{"Dispatch refuses the broker's account", func(t *testing.T, svc *Service) {
			dispatch := withProjects(t, svc)
			svc.Projects = projectaccess.New(dispatch.URL, projectaccesstest.StaticAccount("not-the-stand-ins-token"), nil)
		}, dispatchread.ErrBrokerRefused},
		{"Dispatch answers a member kind the broker does not know", func(t *testing.T, svc *Service) {
			dispatch := projectaccesstest.NewServer(t, nil, map[string]string{bobLogin: "guest"})
			svc.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
		}, projectaccess.ErrUnknownMemberKind},
		{"the kept member kind cannot be read while Dispatch is down", func(t *testing.T, svc *Service) {
			dispatch := withProjects(t, svc)
			dispatch.SetDown(true)
			keeps := projectaccess.New(dispatch.URL, dispatch.Account, nil)
			keeps.Keep(svc.Store, nil, nil)
			if _, err := svc.Store.Pool.Exec(t.Context(), `insert into person_member_kind (person, member_kind, as_of) values ($1, 'guest', now())`, bobLogin); err != nil {
				t.Fatal(err)
			}
			svc.Projects = keeps
		}, projectaccess.ErrKeptUnread},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := newService(t)
			c.serve(t, svc)
			signIn := personsSignIn(t, svc, bobLogin)
			if _, err := enrolUnder(t, svc, signIn, "box-bob-signin-unchecked"); !errors.Is(err, ErrProjectsUnchecked) || !errors.Is(err, c.cause) {
				t.Fatalf("a session under bob's sign-in naming no project = %v; want ErrProjectsUnchecked wrapping %v", err, c.cause)
			} else if strings.Contains(err.Error(), bobLogin) {
				t.Errorf("the answer to the enrollment names the person: %v", err)
			}
		})
	}
}

func TestAnEmptyListEnrollsWhenK3IsDownOrUnset(t *testing.T) {
	uncheckable := func(t *testing.T, err error, cause error, what string) {
		t.Helper()
		var refused *projectaccess.MemberKindUncheckable
		if !errors.As(err, &refused) || cause != nil && !errors.Is(err, cause) {
			t.Fatalf("%s = %v; want *projectaccess.MemberKindUncheckable (%v)", what, err, cause)
		}
	}
	t.Run("no client", func(t *testing.T) {
		svc := newService(t)
		if _, err := enrolSession(t, svc, bobLogin, "box-bob-unset"); err != nil {
			t.Fatalf("a session naming no project on a broker with no client: %v", err)
		}
		if _, err := enrolSession(t, svc, carolLogin, "box-carol-unset", "PRIV"); !errors.Is(err, ErrProjectsUnchecked) {
			t.Fatalf("a session naming PRIV on a broker with no client = %v; want ErrProjectsUnchecked", err)
		}
	})
	t.Run("Dispatch down", func(t *testing.T) {
		svc := newService(t)
		dispatch := withProjects(t, svc)
		dispatch.SetDown(true)
		_, err := enrolSession(t, svc, bobLogin, "box-bob-down")
		uncheckable(t, err, nil, "a restricted member's machine-login session naming no project while Dispatch is down")
		signIn := personsSignIn(t, svc, carolLogin)
		if _, err := svc.Create(context.Background(), signIn, Enrollment{Kind: "session", RuntimeID: "box-carol-signin-down", Thumbprint: "tp-box-carol-signin-down"}); err != nil {
			t.Fatalf("a sign-in's session naming no project while Dispatch is down: %v; want it enrolled as before", err)
		}
		naming := Enrollment{Kind: "session", RuntimeID: "box-carol-signin-priv", Thumbprint: "tp-box-carol-signin-priv", Projects: []string{"PRIV"}}
		if _, err := svc.Create(context.Background(), signIn, naming); !errors.Is(err, ErrProjectsUnchecked) {
			t.Fatalf("a sign-in's session naming PRIV while Dispatch is down = %v; want ErrProjectsUnchecked", err)
		}
		svc.Projects = projectaccess.New("http://"+testport.Refused(t), dispatch.Account, nil)
		_, err = svc.Create(context.Background(), signIn, naming)
		if !errors.Is(err, ErrProjectsUnchecked) || !errors.Is(err, dispatchread.ErrNoAnswer) {
			t.Fatalf("a sign-in's session naming PRIV while nobody listens at Dispatch's address = %v; want ErrProjectsUnchecked for dispatchread.ErrNoAnswer", err)
		}
		for _, address := range []string{carolLogin, url.QueryEscape(carolLogin)} {
			if strings.Contains(err.Error(), address) {
				t.Errorf("a sign-in's session naming PRIV while nobody listens at Dispatch's address = %q; want an error without %s", err, address)
			}
		}
	})
	t.Run("the answers grow too old while they are read", func(t *testing.T) {
		svc := newService(t)
		dispatch := withProjects(t, svc)
		client, now := projectaccess.New(dispatch.URL, dispatch.Account, nil), time.Now()
		client.UseClock(func() time.Time {
			now = now.Add(projectaccess.CacheTTL)
			return now
		})
		svc.Projects = client
		_, err := svc.Create(context.Background(), personsSignIn(t, svc, carolLogin), Enrollment{Kind: "session", RuntimeID: "box-carol-signin-aged", Thumbprint: "tp-box-carol-signin-aged", Projects: []string{"PRIV"}})
		if want := ErrProjectsUnchecked.Error() + ": projectaccess: the answers aged past 30s while 1 projects were checked"; !errors.Is(err, ErrProjectsUnchecked) || err.Error() != want {
			t.Fatalf("a sign-in's session naming PRIV while Dispatch's answers grow too old = %v; want %q", err, want)
		}
	})
	t.Run("Dispatch refuses the broker's account", func(t *testing.T) {
		svc := newService(t)
		dispatch := withProjects(t, svc)
		svc.Projects = projectaccess.New(dispatch.URL, projectaccesstest.StaticAccount("not-the-stand-ins-token"), nil)
		_, err := enrolSession(t, svc, aliceLogin, "box-alice-refused")
		uncheckable(t, err, dispatchread.ErrBrokerRefused, "a session naming no project while Dispatch refuses the broker's account")
	})
	t.Run("Dispatch answers a member kind the broker does not know", func(t *testing.T) {
		svc := newService(t)
		dispatch := projectaccesstest.NewServer(t, nil, map[string]string{aliceLogin: "guest"})
		svc.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
		_, err := enrolSession(t, svc, aliceLogin, "box-alice-guest")
		uncheckable(t, err, projectaccess.ErrUnknownMemberKind, "a session naming no project while Dispatch answers an unknown member kind")
	})
	t.Run("the broker cannot read its token file", func(t *testing.T) {
		svc := newService(t)
		dispatch := withProjects(t, svc)
		svc.Projects = projectaccess.New(dispatch.URL, ciphertoken.NewAccountToken("BROKER_PROJECT_ACCESS_TOKEN_FILE", filepath.Join(t.TempDir(), "missing-token")), nil)
		_, err := enrolSession(t, svc, aliceLogin, "box-alice-no-token")
		uncheckable(t, err, dispatchread.ErrBrokerRefused, "a session naming no project while the broker cannot read its token file")
		if calls := dispatch.Calls(); calls != 0 {
			t.Errorf("Dispatch was asked %d times; want none, since there is no token to ask with", calls)
		}
	})
}

// If this test fails because it is brittle, delete it.
func TestAPodNamesNoProjectOfItsOwn(t *testing.T) {
	svc := newService(t)
	dispatch := withProjects(t, svc)
	issuer, key := withPodVerifier(t, svc)
	cred := mintCredential(t, svc, nil, str("legion-daemon"), "cluster")
	_, err := svc.Create(context.Background(), cred, Enrollment{
		Kind: "pod", RuntimeID: "pod-uid-p", Thumbprint: "tp-pod-p", Projects: []string{"PUB"},
		PodToken: mintPodToken(t, issuer, key, "system:serviceaccount:legion:worker", "pod-uid-p"),
	})
	if !errors.Is(err, ErrProjectsNeedAPerson) {
		t.Fatalf("a pod naming PUB = %v; want ErrProjectsNeedAPerson", err)
	}
	seventeen := make([]string, 17)
	for i := range seventeen {
		seventeen[i] = "P" + string(rune('A'+i)) + "X"
	}
	for _, projects := range [][]string{{"priv"}, {"PRIV", "PRIV"}, seventeen} {
		if _, err := enrolSession(t, svc, carolLogin, "box-carol-"+strings.ToLower(projects[0]), projects...); !errors.Is(err, ErrProjectsInvalid) {
			t.Errorf("a session naming %v = %v; want ErrProjectsInvalid", projects, err)
		}
	}
	if calls := dispatch.Calls(); calls != 0 {
		t.Fatalf("Dispatch was asked %d times; want none, since each refusal comes before the question", calls)
	}
}

// TestNoMachineLoginEnrollsOnAnAnswerFromBeforeALoss is two copies of the broker on one database. One has
// Dispatch's answers about both people in its memory when the other one is told that alice lost access:
// before her enrolment, or while Dispatch's answer about the project is on its way to it.
func TestNoMachineLoginEnrollsOnAnAnswerFromBeforeALoss(t *testing.T) {
	for name, c := range map[string]struct {
		loss     wire.AccessLoss
		projects []string
		asking   bool
		want     error
	}{
		"the person lost the project": {loss: wire.AccessLoss{Person: aliceLogin, Project: "PRIV"}, projects: []string{"PRIV"}, want: ErrProjectNotVisible},
		"the person became limited":   {loss: wire.AccessLoss{Person: aliceLogin, Limited: true}, want: ErrRestrictedMember},
		"the person became limited while the project was asked about": {
			loss: wire.AccessLoss{Person: aliceLogin, Limited: true}, projects: []string{"PRIV"}, asking: true, want: ErrRestrictedMember,
		},
	} {
		t.Run(name, func(t *testing.T) {
			svc := newService(t)
			dispatch := withProjects(t, svc)
			dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: carolLogin, Listed: []string{aliceLogin}})
			svc.Projects = keepingClient(svc, dispatch)
			for _, person := range []string{aliceLogin, carolLogin} {
				if _, err := enrolSession(t, svc, person, "before-"+person, c.projects...); err != nil {
					t.Fatalf("%s's session before the loss: %v", person, err)
				}
			}

			loses := func() {
				if c.loss.Limited {
					dispatch.SetMemberKind(aliceLogin, projectaccess.MemberRestricted)
				} else {
					dispatch.SetRow("PRIV", projectaccesstest.Row{Visibility: "private", Owner: carolLogin})
				}
				c.loss.ID, c.loss.RecordedAt = uuid.NewString(), time.Now()
				if err := oauthstore.New(svc.Store.Pool).EndLost(context.WithoutCancel(t.Context()), []wire.AccessLoss{c.loss}); err != nil {
					t.Errorf("EndLost at the other copy: %v", err)
				}
			}
			if c.asking {
				svc.Projects = keepingClient(svc, dispatch)
				dispatch.WhileOnItsWay("PRIV", loses)
			} else {
				loses()
			}
			if _, err := enrolSession(t, svc, aliceLogin, "after-"+aliceLogin, c.projects...); !errors.Is(err, c.want) {
				t.Fatalf("alice's session after the loss = %v; want %v", err, c.want)
			}
			if _, err := enrolSession(t, svc, carolLogin, "after-"+carolLogin, c.projects...); err != nil {
				t.Errorf("carol's session after alice's loss = %v; want it enrolled", err)
			}
		})
	}
}

func keepingClient(svc *Service, dispatch *projectaccesstest.Server) *projectaccess.Client {
	client, now := projectaccess.New(dispatch.URL, dispatch.Account, nil), time.Now()
	client.UseClock(func() time.Time { return now })
	client.Keep(svc.Store, nil, nil)
	return client
}
