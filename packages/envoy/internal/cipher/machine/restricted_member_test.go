package machine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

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
		svc := newFixture(t)
		recordID, code, _ := insertServiceRecord(t, svc, record.AnyoneApprover)
		stalled := &stalledKind{}
		svc.Enroll.Projects = stalled
		_, _, err := svc.ApplyDecision(ctx, recordID, false, member, code, store.IssuerSubject{}, nil, nil)
		var uncheckable *projectaccess.MemberKindUncheckable
		if !errors.As(err, &uncheckable) || uncheckable.Person != member {
			t.Fatalf("ApplyDecision(deny) by %s while Dispatch does not answer = %v; want MemberKindUncheckable naming them", member, err)
		}
		if n := decisions(t, svc, recordID); n != 0 {
			t.Fatalf("the refused deny wrote %d decisions; want none", n)
		}
		stalled.requireBounded(t)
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
// relays (internal/dispatch/cipher's defaultTimeout): a read of Dispatch that such a route makes
// must end before it, or the route answers nobody.
const dispatchRelayWait = 5 * time.Second

type stalledKind struct {
	mu        sync.Mutex
	unbounded int
	bounds    []time.Duration
}

func (s *stalledKind) Access(context.Context, string, string) (projectaccess.Answer, error) {
	return projectaccess.Answer{}, errors.New("stalledKind answers no project")
}

func (s *stalledKind) States(context.Context, []string) (map[string]projectaccess.Answer, error) {
	return nil, errors.New("stalledKind answers no project")
}

func (s *stalledKind) MemberKind(ctx context.Context, _ string) (string, error) {
	deadline, bounded := ctx.Deadline()
	s.mu.Lock()
	if !bounded {
		s.unbounded++
		s.mu.Unlock()
		return "", errors.New("stalledKind: a member-kind read with no deadline")
	}
	s.bounds = append(s.bounds, time.Until(deadline))
	s.mu.Unlock()
	<-ctx.Done()
	return "", ctx.Err()
}

func (s *stalledKind) requireBounded(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unbounded != 0 || len(s.bounds) == 0 {
		t.Fatalf("the deny asked %d member-kind reads with no deadline and %d with one; want at least one read, each bounded", s.unbounded, len(s.bounds))
	}
	for _, bound := range s.bounds {
		if bound >= dispatchRelayWait {
			t.Fatalf("the deny read a member kind with %s to run; want less than the %s Dispatch waits for the route", bound, dispatchRelayWait)
		}
	}
}
