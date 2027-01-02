package policy_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
)

// valueCheck is a Loader.CheckValue that answers err and records each check it is asked for, as
// "<name> <type> <value>".
type valueCheck struct {
	mu     sync.Mutex
	err    error
	checks []string
}

func (c *valueCheck) check(_ context.Context, name, secretType, value string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.checks = append(c.checks, name+" "+secretType+" "+value)
	return c.err
}

func (c *valueCheck) answer(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.err = err
}

func (c *valueCheck) asked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.checks...)
}

// TestTheLoadersCheckRefusesOnlyAStoredValueAndChecksAgainAfterAnyOtherFailure: the loader's check
// of a value that decodes (Loader.CheckValue) is asked once for each version and type a pod reads,
// with the secret's name, type and value less its trailing line ending. A failure that is not the
// stored value's, a check that could not run, refuses nothing, writes one read-failed line, and is
// asked again at the next load; a failure wrapping secrets.ErrMintStoredValue refuses the secret
// value-malformed in the check's words; a check that passes serves the secret, and a load after it
// asks nothing of the same version. Named revert: refuse the secret on every failure of the check,
// and the first step refuses it; record a failed check as decoded, and the second load asks
// nothing.
// If this test fails because it is brittle, delete it.
func TestTheLoadersCheckRefusesOnlyAStoredValueAndChecksAgainAfterAnyOtherFailure(t *testing.T) {
	value := policytest.TypeValue(policy.TypeGitHubAppKMS)
	store := memory.New(policytest.TypeSecret("APP_KEY", typeOwner, policy.TierAgent, policy.TypeGitHubAppKMS, value+"\n"))
	check := &valueCheck{err: errors.New("GitHub could not be asked")}
	logged := policytest.CaptureLog(t)
	cur, err := policy.NewCurrent(t.Context(), policy.Loader{
		Store: store, Configuration: policy.Configuration{Prefix: policytest.Prefix}, CheckValue: check.check,
		Profiles: policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile("APP_KEY"))),
	}, time.Hour)
	if err != nil {
		t.Fatalf("NewCurrent: %v", err)
	}
	gained := logChecker(logged)
	want := "APP_KEY " + policy.TypeGitHubAppKMS + " " + value
	if asked := check.asked(); len(asked) != 1 || asked[0] != want {
		t.Fatalf("the first load asked the check %q; want once, %q", asked, want)
	}
	if _, served := cur.Get().Secrets["APP_KEY"]; !served || !strings.Contains(logged.String(), policy.ValueReadFailedMessage) {
		t.Fatalf("after a check that could not run APP_KEY is served %t, and the log reads:\n%s\nwant it served, the read failed and logged", served, logged)
	}

	check.answer(fmt.Errorf("%w: GitHub answers App 654321", secrets.ErrMintStoredValue))
	refresh(t, cur)
	if asked := check.asked(); len(asked) != 2 {
		t.Fatalf("the load after a check that could not run asked the check %d times in all; want it asked again, 2", len(asked))
	}
	if refusal := cur.Get().Refused[policytest.ID("APP_KEY")]; refusal.Reason != policy.ReasonValueMalformed || !strings.Contains(refusal.Detail, "GitHub answers App 654321") {
		t.Fatalf("after the check refused the stored value APP_KEY is refused as %+v; want %s in the check's words", refusal, policy.ReasonValueMalformed)
	}

	store.Put(policytest.TypeSecret("APP_KEY", typeOwner, policy.TierAgent, policy.TypeGitHubAppKMS, value))
	check.answer(nil)
	refresh(t, cur)
	if _, served := cur.Get().Secrets["APP_KEY"]; !served || len(check.asked()) != 3 {
		t.Fatalf("after a new version the check passed, APP_KEY is served %t and the check was asked %d times in all; want served, 3", served, len(check.asked()))
	}
	refresh(t, cur)
	if asked := check.asked(); len(asked) != 3 {
		t.Fatalf("a load of a version the check passed asked it again, %d times in all; want 3", len(asked))
	}
	if got := gained(); !strings.Contains(got, policy.ValueReadRecoveredMessage) {
		t.Fatalf("the loads after the failed check logged:\n%s\nwant the read recovered", got)
	}
}

// TestTheLoadersCheckRefusesAValueTheDeploymentDoesNotBind: a check failing as the deployment's
// binding (secrets.ErrMintNotBound) refuses the secret value-malformed at the first load, as a
// refused stored value does, so a secret that copies a bound secret's value is served to nobody.
// Named revert: read a binding failure as a read that failed, and the secret is served.
func TestTheLoadersCheckRefusesAValueTheDeploymentDoesNotBind(t *testing.T) {
	t.Parallel()
	store := memory.New(policytest.TypeSecret("APP_KEY", typeOwner, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS)))
	check := &valueCheck{err: fmt.Errorf("%w: secret APP_KEY", secrets.ErrMintNotBound)}
	cur, err := policy.NewCurrent(t.Context(), policy.Loader{
		Store: store, Configuration: policy.Configuration{Prefix: policytest.Prefix}, CheckValue: check.check,
		Profiles: policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile("APP_KEY"))),
	}, time.Hour)
	if err != nil {
		t.Fatalf("NewCurrent: %v", err)
	}
	set := cur.Get()
	if _, served := set.Secrets["APP_KEY"]; served || set.Refused[policytest.ID("APP_KEY")].Reason != policy.ReasonValueMalformed {
		t.Fatalf("APP_KEY, which the deployment does not bind, is served %t and refused as %+v; want it refused %s", served, set.Refused[policytest.ID("APP_KEY")], policy.ReasonValueMalformed)
	}
}

// TestACheckALoadsContextEndsRecordsNothing: a reload whose context ends while the loader's check of
// a new version waits on its upstream records nothing of that check: no read-failed line and no
// refusal, as for a store read the context cut short, and the next load checks that version again
// and serves it. Named revert: record a check its context cut short as a failed read, and the
// reload writes the read-failed line.
// If this test fails because it is brittle, delete it.
func TestACheckALoadsContextEndsRecordsNothing(t *testing.T) {
	value := policytest.TypeValue(policy.TypeGitHubAppKMS)
	store := memory.New(policytest.TypeSecret("APP_KEY", typeOwner, policy.TierAgent, policy.TypeGitHubAppKMS, value))
	var waits atomic.Bool
	var checks atomic.Int32
	check := func(ctx context.Context, _, _, _ string) error {
		checks.Add(1)
		if waits.Load() {
			<-ctx.Done()
			return fmt.Errorf("Cloud KMS did not answer: %w", ctx.Err())
		}
		return nil
	}
	logged := policytest.CaptureLog(t)
	cur, err := policy.NewCurrent(t.Context(), policy.Loader{
		Store: store, Configuration: policy.Configuration{Prefix: policytest.Prefix}, CheckValue: check,
		Profiles: policytest.Profiles(t, policytest.ProfilesFile(policytest.AppProfile("APP_KEY"))),
	}, time.Hour)
	if err != nil {
		t.Fatalf("NewCurrent: %v", err)
	}
	gained := logChecker(logged)
	store.Put(policytest.TypeSecret("APP_KEY", typeOwner, policy.TierAgent, policy.TypeGitHubAppKMS, value+" "))
	waits.Store(true)
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	_ = cur.Refresh(ctx)
	cancel()
	if got := gained(); strings.Contains(got, policy.ValueReadFailedMessage) || checks.Load() != 2 {
		t.Fatalf("a reload whose context ended in the check of the new version asked it %d times in all and logged:\n%s\nwant it asked once more and no read-failed line", checks.Load(), got)
	}
	waits.Store(false)
	refresh(t, cur)
	if _, served := cur.Get().Secrets["APP_KEY"]; !served || checks.Load() != 3 {
		t.Fatalf("the load after it served APP_KEY %t after %d checks in all; want it served, the new version checked again, 3", served, checks.Load())
	}
}
