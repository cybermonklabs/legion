package machine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestARestrictedMemberDeniesNoServicesLogin: a service's login a broker from before token logins
// opened, still pending, is denied by anyone signed in (TestAPendingServiceLoginIsNeverApprovedButMayBeDenied),
// but not by a person Dispatch calls a restricted member, who is no approver of a secret: their
// deny is refused record.ErrNotApprover and the login stays pending, while a full member's deny,
// the control, denies it. So is their deny of such a login whose request names the broker's
// address with a trailing slash, the same origin, which the decision reads as this broker's
// (record.VerifyStoredRequestObject). While Dispatch cannot say what kind of member the denying
// person is, the deny is refused *projectaccess.MemberKindUncheckable naming them, and the login
// stays pending; a read Dispatch does not answer at all ends before Dispatch stops waiting for the
// route it relays, and the deny is refused the same way. A restricted member's own machine login
// is theirs alone to decide: they deny it, asking Dispatch nothing.
func TestARestrictedMemberDeniesNoServicesLogin(t *testing.T) {
	const (
		guest  = "guest@outside.example"
		member = "bob@example.com"
	)
	kinds := map[string]string{guest: projectaccess.MemberRestricted, member: projectaccess.MemberFull}
	ctx := context.Background()
	decisions := func(t *testing.T, svc *Service, recordID string) int {
		t.Helper()
		var n int
		if err := svc.Store.Pool.QueryRow(ctx, `select count(*) from credential_request_events where record_id=$1`, recordID).Scan(&n); err != nil {
			t.Fatalf("count the decisions of %s: %v", recordID, err)
		}
		return n
	}
	asking := func(svc *Service, dispatch *projectaccesstest.Server) {
		svc.Enroll.Projects = projectaccess.New(dispatch.URL, dispatch.Account, nil)
	}

	t.Run("a restricted member's deny is refused", func(t *testing.T) {
		svc := newFixture(t)
		recordID, code, _ := insertServiceRecord(t, svc, record.AnyoneApprover)
		asking(svc, projectaccesstest.NewServer(t, nil, kinds))
		state, _, err := svc.ApplyDecision(ctx, recordID, false, guest, code, store.IssuerSubject{}, nil, nil)
		if !errors.Is(err, record.ErrNotApprover) || !strings.HasPrefix(err.Error(), "a person Dispatch calls a restricted member is no approver of") || !strings.Contains(err.Error(), "deny") {
			t.Fatalf("ApplyDecision(deny) by %s = %q, %v; want record.ErrNotApprover, opening by saying they are a restricted member and saying they deny none", guest, state, err)
		}
		if n := decisions(t, svc, recordID); n != 0 {
			t.Fatalf("the refused deny wrote %d decisions; want none, the login still pending", n)
		}
	})

	t.Run("a restricted member's deny of a login whose request names the broker with a trailing slash is refused", func(t *testing.T) {
		svc := newFixture(t)
		recordID, code, _ := insertServiceRecordFor(t, svc, record.AnyoneApprover, testAudience+"/")
		asking(svc, projectaccesstest.NewServer(t, nil, kinds))
		state, _, err := svc.ApplyDecision(ctx, recordID, false, guest, code, store.IssuerSubject{}, nil, nil)
		if !errors.Is(err, record.ErrNotApprover) || !strings.HasPrefix(err.Error(), "a person Dispatch calls a restricted member is no approver of") {
			t.Fatalf("ApplyDecision(deny) by %s of a login naming %s/ = %q, %v; want record.ErrNotApprover, opening by saying they are a restricted member", guest, testAudience, state, err)
		}
		if n := decisions(t, svc, recordID); n != 0 {
			t.Fatalf("the refused deny wrote %d decisions; want none, the login still pending", n)
		}
		// The control: the same login is a service's to everyone else, and a full member denies it.
		if state, _, err := svc.ApplyDecision(ctx, recordID, false, member, code, store.IssuerSubject{}, nil, nil); err != nil || state != "denied" {
			t.Fatalf("ApplyDecision(deny) by %s of the same login = %q, %v; want denied", member, state, err)
		}
	})

	t.Run("a full member's deny, the control, denies it", func(t *testing.T) {
		svc := newFixture(t)
		recordID, code, _ := insertServiceRecord(t, svc, record.AnyoneApprover)
		asking(svc, projectaccesstest.NewServer(t, nil, kinds))
		if state, credentialID, err := svc.ApplyDecision(ctx, recordID, false, member, code, store.IssuerSubject{}, nil, nil); err != nil || state != "denied" || credentialID != "" {
			t.Fatalf("ApplyDecision(deny) by %s = %q, %q, %v; want denied", member, state, credentialID, err)
		}
	})

	t.Run("while Dispatch cannot say, the deny is refused", func(t *testing.T) {
		svc := newFixture(t)
		recordID, code, _ := insertServiceRecord(t, svc, record.AnyoneApprover)
		down := projectaccesstest.NewServer(t, nil, kinds)
		down.SetDown(true)
		asking(svc, down)
		_, _, err := svc.ApplyDecision(ctx, recordID, false, member, code, store.IssuerSubject{}, nil, nil)
		var uncheckable *projectaccess.MemberKindUncheckable
		if !errors.As(err, &uncheckable) || uncheckable.Person != member {
			t.Fatalf("ApplyDecision(deny) by %s while Dispatch is down = %v; want MemberKindUncheckable naming them", member, err)
		}
		if n := decisions(t, svc, recordID); n != 0 {
			t.Fatalf("the refused deny wrote %d decisions; want none", n)
		}
		if down.Calls() == 0 {
			t.Fatal("the down Dispatch was never asked: the row is blind")
		}
	})

	t.Run("while Dispatch does not answer, the deny is refused within the wait of the route Dispatch relays", func(t *testing.T) {
		if projectaccess.RelayedReadBound >= dispatchRelayWait {
			t.Fatalf("projectaccess.RelayedReadBound is %s; want less than the %s Dispatch waits for the route", projectaccess.RelayedReadBound, dispatchRelayWait)
		}
		svc := newFixture(t)
		recordID, code, _ := insertServiceRecord(t, svc, record.AnyoneApprover)
		start := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
		reads := clocktest.New(start)
		svc.Clock = reads
		stalled := &stalledKind{asked: make(chan struct{}, 1)}
		svc.Enroll.Projects = stalled
		// The deny runs off the test goroutine, which moves the Service's clock once the read's
		// bound is armed on it. It runs under t.Context(), so a wait below that fails ends the
		// stalled read, and with it the deny, before t's cleanups close the database.
		denied := make(chan error, 1)
		go func() {
			_, _, err := svc.ApplyDecision(t.Context(), recordID, false, member, code, store.IssuerSubject{}, nil, nil)
			denied <- err
		}()
		testwait.Receive(t, "the deny's member-kind read to reach the Dispatch that does not answer", stalled.asked)
		// A read with no bound of its own arms nothing on the Service's clock, and one with
		// another bound arms another moment: either fails this wait, naming what was armed.
		reads.AwaitArmedAt(t, "the deny's member-kind read's bound, projectaccess.RelayedReadBound on the Service's clock", start.Add(projectaccess.RelayedReadBound))
		reads.Advance(projectaccess.RelayedReadBound)
		err := testwait.Receive(t, "the deny, once the Service's clock reached its member-kind read's bound", denied)
		var uncheckable *projectaccess.MemberKindUncheckable
		if !errors.As(err, &uncheckable) || uncheckable.Person != member {
			t.Fatalf("ApplyDecision(deny) by %s while Dispatch does not answer = %v; want MemberKindUncheckable naming them", member, err)
		}
		if n := decisions(t, svc, recordID); n != 0 {
			t.Fatalf("the refused deny wrote %d decisions; want none", n)
		}
	})

	t.Run("a restricted member's own machine login is theirs to deny, asking nothing", func(t *testing.T) {
		svc := newFixture(t)
		code, err := openLogin(t, svc, signMachineLogin(t, guest, "guest-host", ""))
		if err != nil {
			t.Fatalf("LoginDevice for %s: %v", guest, err)
		}
		view, err := svc.LookupByCode(ctx, code)
		if err != nil {
			t.Fatalf("LookupByCode: %v", err)
		}
		down := projectaccesstest.NewServer(t, nil, kinds)
		down.SetDown(true)
		asking(svc, down)
		if state, _, err := svc.ApplyDecision(ctx, view.RecordID, false, guest, code, store.IssuerSubject{}, nil, nil); err != nil || state != "denied" {
			t.Fatalf("ApplyDecision(deny) of their own machine login by %s = %q, %v; want denied", guest, state, err)
		}
		if n := down.Calls(); n != 0 {
			t.Fatalf("the deny of their own machine login asked Dispatch %d times; want none", n)
		}
	})
}

// dispatchRelayWait is how long Dispatch's server waits for the broker's answer to a route it
// relays (internal/dispatch/cipher's CallTimeout): a read of Dispatch that such a route makes
// must end before it, or the route answers nobody.
const dispatchRelayWait = 5 * time.Second

// stalledKind is a projectaccess.Access whose member-kind reads Dispatch never answers: each says
// it arrived on asked, whose buffer holds one, and then waits until its caller's context ends. It
// reads no deadline of that context, since a context of a clocktest.Fake reports its parent's
// deadline and never its own: the row reads the read's bound from what is armed on the fake
// instead. It answers no project.
type stalledKind struct {
	asked chan struct{}
}

func (s *stalledKind) Access(context.Context, string, string) (projectaccess.Answer, error) {
	return projectaccess.Answer{}, errors.New("stalledKind answers no project")
}

func (s *stalledKind) States(context.Context, []string) (map[string]projectaccess.Answer, error) {
	return nil, errors.New("stalledKind answers no project")
}

func (s *stalledKind) MemberKind(ctx context.Context, _ string) (string, error) {
	select {
	case s.asked <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return "", ctx.Err()
}
