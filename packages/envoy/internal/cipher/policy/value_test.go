package policy_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/metrics"
)

// undecodable is a stored value no type's decoder reads: it is not JSON.
const undecodable = "not json"

// errReadRefused is what a refusing store answers a value read, as a store's permissions refuse
// a role the read: AWS IAM's words for it.
var errReadRefused = errors.New("AccessDeniedException: not authorized to perform: secretsmanager:GetSecretValue")

// refusingReads is a store whose Read answers errReadRefused while refusing is set.
type refusingReads struct {
	*memory.Store
	mu       sync.Mutex
	refusing bool
}

func (r *refusingReads) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	r.mu.Lock()
	refusing := r.refusing
	r.mu.Unlock()
	if refusing {
		return "", fmt.Errorf("read %s: %w", source, errReadRefused)
	}
	return r.Store.Read(ctx, source, secretstore.ReadOptions{})
}

func (r *refusingReads) refuse(refusing bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refusing = refusing
}

// valueCurrent is the Current a pod boots over store, read through its refusals (bootThrough).
func valueCurrent(t *testing.T, store *refusingReads) (*policy.Current, *metrics.Registry, fmt.Stringer) {
	t.Helper()
	return bootThrough(t, store)
}

// valueReads is how many values the policy over registry has read: its read="value" count.
func valueReads(t *testing.T, registry *metrics.Registry) int {
	t.Helper()
	for line := range strings.Lines(samplesOf(t, registry, "broker_policy_store_reads_total")) {
		if count, ok := strings.CutPrefix(line, `broker_policy_store_reads_total{read="value"} `); ok {
			n, err := strconv.Atoi(strings.TrimSpace(count))
			if err != nil {
				t.Fatalf("read=value sample %q: %v", line, err)
			}
			return n
		}
	}
	return 0
}

// logChecker answers, each time it is called, what logged gained since the call before.
func logChecker(logged fmt.Stringer) func() string {
	seen := 0
	return func() string {
		all := logged.String()
		gained := all[seen:]
		seen = len(all)
		return gained
	}
}

// refresh is cur.Refresh, failing t on its error.
func refresh(t *testing.T, cur *policy.Current) {
	t.Helper()
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatalf("Refresh: %v", err)
	}
}

// TestTheBootLoadRefusesAValueTheDecoderRefusesBeforeTheFirstRequest: NewCurrent reads each type
// secret's value before it answers, so the policy it answers already refuses a type secret
// whose value does not decode, as value-malformed with its owner, in one first_load
// RefusedMessage line and one broker_unservable_secrets series, while a type secret whose value
// decodes is served and a secret of no type is never read. A reload, and a reread of either name,
// read no value and write nothing, and the reread of the refused one answers its reason.
//
// The named revert: drop readValues' decode (take every read as decoded); the first load then
// serves BAD_APP and this test fails.
func TestTheBootLoadRefusesAValueTheDecoderRefusesBeforeTheFirstRequest(t *testing.T) {
	store := &refusingReads{Store: memory.New(
		typeSecret("BAD_APP", policy.TypeAzureLogin, undecodable),
		typeSecret("GOOD_LOGIN", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
		policytest.Secret("PLAIN_KEY", typeOwner, policy.TierAgent, undecodable),
	)}
	cur, registry, logged := valueCurrent(t, store)
	gained := logChecker(logged)
	bad := policytest.ID("BAD_APP")

	set := cur.Get()
	if _, served := set.Secrets["BAD_APP"]; served {
		t.Fatal("the first load serves BAD_APP, whose value the decoder refuses")
	}
	refusedAs(t, set, "BAD_APP", policy.ReasonValueMalformed)
	for _, name := range []string{"GOOD_LOGIN", "PLAIN_KEY"} {
		if _, served := set.Secrets[name]; !served {
			t.Fatalf("the first load does not serve %s", name)
		}
	}
	if got, want := gained(), noProfilesLine+valueRefusedLine(bad, typeOwner, true, decodeWhy(t, policy.TypeAzureLogin, undecodable)); got != want {
		t.Fatalf("the first load logged:\n%s\nwant:\n%s", got, want)
	}
	if got, want := samplesOf(t, registry, "broker_unservable_secrets"), unservable(bad, policy.ReasonValueMalformed, typeOwner); got != want {
		t.Fatalf("broker_unservable_secrets reads\n%s\nwant\n%s", got, want)
	}
	if n := valueReads(t, registry); n != 2 {
		t.Fatalf("the first load read %d values; want 2, one for each type secret and none for PLAIN_KEY", n)
	}

	refresh(t, cur)
	lk, err := cur.RefreshOne(context.Background(), "BAD_APP")
	if err != nil || lk.Served || lk.Reason != policy.ReasonValueMalformed || lk.Owner != typeOwner {
		t.Fatalf("RefreshOne(BAD_APP) = %+v, %v; want refused as %s", lk, err, policy.ReasonValueMalformed)
	}
	if lk, err := cur.RefreshOne(context.Background(), "GOOD_LOGIN"); err != nil || !lk.Served {
		t.Fatalf("RefreshOne(GOOD_LOGIN) = %+v, %v; want served", lk, err)
	}
	if got := gained(); got != "" {
		t.Fatalf("a reload and rereads of names whose values are decoded logged:\n%s", got)
	}
	if n := valueReads(t, registry); n != 2 {
		t.Fatalf("after a reload and two rereads the policy has read %d values; want the first load's 2", n)
	}
}

// TestANewVersionIsReadOnceAndASecretOfNoTypeIsNeverRead: the policy reads a type secret's value
// once for each version a load lists, never at each load: the boot reads it, two reloads and a
// reread read nothing, a new value is read by the one load that first lists it, and the load
// after reads nothing. A secret of no type is never read, however its value changes. A new value
// moves no policy Version, so a value write ends no grant.
//
// The named revert: decode on every load (ignore the decoded key); the second load's read=value
// count then fails this test.
func TestANewVersionIsReadOnceAndASecretOfNoTypeIsNeverRead(t *testing.T) {
	login := typeSecret("LOGIN_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin))
	store := &refusingReads{Store: memory.New(login, policytest.Secret("PLAIN_KEY", typeOwner, policy.TierAgent, "plain-v1"))}
	cur, registry, logged := valueCurrent(t, store)
	version := cur.Get().Version

	for _, step := range []struct {
		name  string
		act   func()
		reads int
	}{
		{"the first load", func() {}, 1},
		{"a reload over the same store", func() { refresh(t, cur) }, 1},
		{"a second reload", func() { refresh(t, cur) }, 1},
		{"rereads of both names", func() {
			for _, name := range []string{"LOGIN_KEY", "PLAIN_KEY"} {
				if lk, err := cur.RefreshOne(context.Background(), name); err != nil || !lk.Served {
					t.Fatalf("RefreshOne(%s) = %+v, %v; want served", name, lk, err)
				}
			}
		}, 1},
		{"a new value of the type secret", func() {
			// The same fields with a trailing line feed: new bytes, so a new version, which the
			// shape rule trims back to a value the decoder reads.
			changed := login
			changed.Value += "\n"
			store.Put(changed)
			refresh(t, cur)
		}, 2},
		{"the load after it", func() { refresh(t, cur) }, 2},
		{"a new value of the secret of no type", func() {
			store.Put(policytest.Secret("PLAIN_KEY", typeOwner, policy.TierAgent, "plain-v2"))
			refresh(t, cur)
		}, 2},
	} {
		step.act()
		if n := valueReads(t, registry); n != step.reads {
			t.Fatalf("after %s the policy has read %d values; want %d", step.name, n, step.reads)
		}
		if _, served := cur.Get().Secrets["LOGIN_KEY"]; !served {
			t.Fatalf("after %s LOGIN_KEY is not served", step.name)
		}
	}
	if cur.Get().Version != version {
		t.Fatal("new values moved the policy's Version; a value write must end no grant")
	}
	if logged.String() != noProfilesLine {
		t.Fatalf("reading values that decode logged:\n%s", logged)
	}
}

// TestARetagOfTheTypeOnTheSameVersionDecodesTheValueAgain: a retag of the type changes what the
// value is read as and leaves its version as it was, so the policy decodes the value again under
// the type each retag lists: a retag to azure-login reads it once more and refuses the
// google-login value, which names no tenant, as value-malformed, and the retag back reads it once
// more and serves it again, each with one line, the value's version the same throughout.
func TestARetagOfTheTypeOnTheSameVersionDecodesTheValueAgain(t *testing.T) {
	value := policytest.TypeValue(policy.TypeGoogleLogin)
	login := typeSecret("RETAGGED_KEY", policy.TypeGoogleLogin, value)
	store := &refusingReads{Store: memory.New(login)}
	cur, registry, logged := valueCurrent(t, store)
	gained := logChecker(logged)
	if got := gained(); got != noProfilesLine {
		t.Fatalf("the first load logged:\n%s", got)
	}
	id, version := policytest.ID("RETAGGED_KEY"), cur.Get().ValueVersion("RETAGGED_KEY")
	if version == "" {
		t.Fatal("the policy lists no version of RETAGGED_KEY's value")
	}
	azure := typeSecret("RETAGGED_KEY", policy.TypeAzureLogin, value)

	for _, step := range []struct {
		name   string
		secret memory.Secret
		reads  int
		served bool
		lines  string
	}{
		{"a type retag to azure-login", azure, 2, false, valueRefusedLine(id, typeOwner, false, decodeWhy(t, policy.TypeAzureLogin, value))},
		{"the type retag back", login, 3, true, servableLine(id, policy.ReasonValueMalformed, typeOwner, "servable")},
	} {
		store.Put(step.secret)
		refresh(t, cur)
		if got := cur.Get().ValueVersion("RETAGGED_KEY"); got != version {
			t.Fatalf("after %s the value's version is %q, was %q: a retag must leave it", step.name, got, version)
		}
		if n := valueReads(t, registry); n != step.reads {
			t.Fatalf("after %s the policy has read %d values; want %d", step.name, n, step.reads)
		}
		if _, served := cur.Get().Secrets["RETAGGED_KEY"]; served != step.served {
			t.Fatalf("after %s RETAGGED_KEY served = %t, want %t", step.name, served, step.served)
		}
		if got := gained(); got != step.lines {
			t.Fatalf("%s logged:\n%s\nwant:\n%s", step.name, got, step.lines)
		}
	}
}

// TestAFailedValueReadMarksNothingAndLogsWhenItStartsAndEnds: a read of a new value that the store
// refuses marks nothing: the secret, served before, stays served through three loads that each
// read again, and the run writes one ValueReadFailedMessage line, naming the secret, the version
// read and the store's refusal and never the value. The load whose read succeeds writes one
// ValueReadRecoveredMessage line, and, the value being one the decoder refuses, its
// RefusedMessage line; the load after writes nothing.
//
// The named revert: write the failure line on every failed read, not only the first of a run; the
// second failing load then fails this test.
func TestAFailedValueReadMarksNothingAndLogsWhenItStartsAndEnds(t *testing.T) {
	store := &refusingReads{Store: memory.New(typeSecret("APP_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))}
	cur, registry, logged := valueCurrent(t, store)
	gained := logChecker(logged)
	id := policytest.ID("APP_KEY")
	if n := valueReads(t, registry); n != 1 {
		t.Fatalf("the first load read %d values; want 1", n)
	}
	if got := gained(); got != noProfilesLine {
		t.Fatalf("the first load logged:\n%s", got)
	}

	store.refuse(true)
	store.Put(typeSecret("APP_KEY", policy.TypeGoogleLogin, undecodable))
	var failed string
	for load := 1; load <= 3; load++ {
		refresh(t, cur)
		if _, served := cur.Get().Secrets["APP_KEY"]; !served {
			t.Fatalf("after failing load %d APP_KEY is not served; a failed read must keep its state", load)
		}
		if n := valueReads(t, registry); n != 1+load {
			t.Fatalf("after failing load %d the policy has read %d values; want %d, one more for each load", load, n, 1+load)
		}
		failed += gained()
	}
	version := cur.Get().ValueVersion("APP_KEY")
	if strings.Count(failed, "\n") != 1 || !strings.HasPrefix(failed, "WARN "+policy.ValueReadFailedMessage+" name="+id+" version="+version+" error=") ||
		!strings.Contains(failed, "AccessDeniedException") || strings.Contains(failed, undecodable) {
		t.Fatalf("three failing loads logged:\n%s\nwant one %q line naming %s, version %s and the store's refusal, and never the value", failed, policy.ValueReadFailedMessage, id, version)
	}
	if got := samplesOf(t, registry, "broker_unservable_secrets"); got != "" {
		t.Fatalf("failed reads added broker_unservable_secrets series:\n%s", got)
	}

	store.refuse(false)
	refresh(t, cur)
	if got, want := gained(), "INFO "+policy.ValueReadRecoveredMessage+" name="+id+" version="+version+"\n"+valueRefusedLine(id, typeOwner, false, decodeWhy(t, policy.TypeGoogleLogin, undecodable)); got != want {
		t.Fatalf("the load whose read succeeds logged:\n%s\nwant:\n%s", got, want)
	}
	refresh(t, cur)
	if got := gained(); got != "" {
		t.Fatalf("the load after logged:\n%s", got)
	}
	if n := valueReads(t, registry); n != 5 {
		t.Fatalf("the policy has read %d values; want 5", n)
	}
}

// TestAMintTheDecoderRefusesRefusesTheSecretTheLoadCouldNotRead: a pod whose load could not read a
// value (its one failure line written) still refuses the secret once a mint's decoder refuses it
// (RefuseValue, at the version the policy lists), with one RefusedMessage line and one series; a
// refusal naming a version the policy no longer lists does nothing. Later loads that still cannot
// read keep the refusal while they list that version, and the first that lists a new version
// drops it, though that read fails too, writing ServableMessage. The load that reads that version
// and finds it refused refuses the secret again.
func TestAMintTheDecoderRefusesRefusesTheSecretTheLoadCouldNotRead(t *testing.T) {
	store := &refusingReads{Store: memory.New(typeSecret("APP_KEY", policy.TypeGoogleLogin, undecodable)), refusing: true}
	cur, registry, logged := valueCurrent(t, store)
	gained := logChecker(logged)
	id := policytest.ID("APP_KEY")
	if got, boot := strings.CutPrefix(gained(), noProfilesLine); !boot || strings.Count(got, "\n") != 1 || !strings.HasPrefix(got, "WARN "+policy.ValueReadFailedMessage+" name="+id) {
		t.Fatalf("the first load, whose read was refused, logged:\n%s\nwant the profiles line and one %q line", got, policy.ValueReadFailedMessage)
	}
	if _, served := cur.Get().Secrets["APP_KEY"]; !served {
		t.Fatal("the first load could not read APP_KEY's value and does not serve it; a failed read marks nothing")
	}

	cur.RefuseValue(context.Background(), "APP_KEY", "a-version-not-listed", policy.TypeGoogleLogin, nil)
	if _, served := cur.Get().Secrets["APP_KEY"]; !served {
		t.Fatal("a refusal at a version the policy does not list refused APP_KEY")
	}
	cur.RefuseValue(context.Background(), "APP_KEY", cur.Get().ValueVersion("APP_KEY"), policy.TypeGoogleLogin, nil)
	if _, served := cur.Get().Secrets["APP_KEY"]; served {
		t.Fatal("a mint's refusal at the listed version left APP_KEY served")
	}
	refusedAs(t, cur.Get(), "APP_KEY", policy.ReasonValueMalformed)
	if got, want := gained(), refusedLine(id, policy.ReasonValueMalformed, typeOwner, false, ""); got != want {
		t.Fatalf("the mint's refusal logged:\n%s\nwant:\n%s", got, want)
	}
	if got, want := samplesOf(t, registry, "broker_unservable_secrets"), unservable(id, policy.ReasonValueMalformed, typeOwner); got != want {
		t.Fatalf("broker_unservable_secrets reads\n%s\nwant\n%s", got, want)
	}

	refresh(t, cur)
	if lk, err := cur.RefreshOne(context.Background(), "APP_KEY"); err != nil || lk.Reason != policy.ReasonValueMalformed {
		t.Fatalf("RefreshOne(APP_KEY) after a load at the same version = %+v, %v; want still refused as %s", lk, err, policy.ReasonValueMalformed)
	}
	if got := gained(); got != "" {
		t.Fatalf("a load and a reread at the refused version, their reads still refused, logged:\n%s", got)
	}

	store.Put(typeSecret("APP_KEY", policy.TypeGoogleLogin, undecodable+" either"))
	refresh(t, cur)
	if _, served := cur.Get().Secrets["APP_KEY"]; !served {
		t.Fatal("the load that lists a new version keeps the old version's refusal")
	}
	if got, want := gained(), servableLine(id, policy.ReasonValueMalformed, typeOwner, "servable"); got != want {
		t.Fatalf("the load that lists a new version logged:\n%s\nwant:\n%s", got, want)
	}

	store.refuse(false)
	refresh(t, cur)
	refusedAs(t, cur.Get(), "APP_KEY", policy.ReasonValueMalformed)
	if got, want := gained(), "INFO "+policy.ValueReadRecoveredMessage+" name="+id+" version="+cur.Get().ValueVersion("APP_KEY")+"\n"+valueRefusedLine(id, typeOwner, false, decodeWhy(t, policy.TypeGoogleLogin, undecodable+" either")); got != want {
		t.Fatalf("the load that reads the new version logged:\n%s\nwant:\n%s", got, want)
	}
}

// TestASecretThatLeavesTheListingDropsItsValueRefusal: a refused value is the secret's while the
// listing holds it: a delete ends the refusal (ServableMessage, now=absent, and no series), the
// same value stored again is read again by the load that lists it and refused again, and a new
// value the decoder reads makes it servable.
func TestASecretThatLeavesTheListingDropsItsValueRefusal(t *testing.T) {
	store := &refusingReads{Store: memory.New(typeSecret("APP_KEY", policy.TypeGoogleLogin, undecodable))}
	cur, registry, logged := valueCurrent(t, store)
	gained := logChecker(logged)
	id := policytest.ID("APP_KEY")
	gained() // the first load's refusal, which TestTheBootLoadRefusesAValueTheDecoderRefusesBeforeTheFirstRequest pins

	for _, step := range []struct {
		name   string
		act    func()
		reads  int
		lines  string
		series string
	}{
		{"a delete", func() { store.Delete(id) }, 1, servableLine(id, policy.ReasonValueMalformed, typeOwner, "absent"), ""},
		{"the same value stored again", func() { store.Put(typeSecret("APP_KEY", policy.TypeGoogleLogin, undecodable)) }, 2,
			valueRefusedLine(id, typeOwner, false, decodeWhy(t, policy.TypeGoogleLogin, undecodable)), unservable(id, policy.ReasonValueMalformed, typeOwner)},
		{"a value the decoder reads", func() {
			store.Put(typeSecret("APP_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
		}, 3, servableLine(id, policy.ReasonValueMalformed, typeOwner, "servable"), ""},
	} {
		step.act()
		refresh(t, cur)
		if got := gained(); got != step.lines {
			t.Fatalf("after %s the load logged:\n%s\nwant:\n%s", step.name, got, step.lines)
		}
		if n := valueReads(t, registry); n != step.reads {
			t.Fatalf("after %s the policy has read %d values; want %d", step.name, n, step.reads)
		}
		if got := samplesOf(t, registry, "broker_unservable_secrets"); got != step.series {
			t.Fatalf("after %s broker_unservable_secrets reads\n%s\nwant\n%s", step.name, got, step.series)
		}
	}
}

// bootThrough is the Current a pod boots over store, with the store-read counter and
// broker_unservable_secrets on a registry of its own as main wires them, and the lines it writes
// captured from before its first load.
func bootThrough(t *testing.T, store secretstore.Store) (*policy.Current, *metrics.Registry, fmt.Stringer) {
	t.Helper()
	registry := metrics.New()
	loader := policy.Loader{Store: store, Configuration: policy.Configuration{Prefix: policytest.Prefix}, StoreReads: policy.NewStoreReads(registry)}
	logged := policytest.CaptureLog(t)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatalf("NewCurrent: %v", err)
	}
	policy.NewUnservableSecrets(registry, cur)
	return cur, registry, logged
}

// notText is a store whose Read answers each value as one that is not text, as Secrets Manager
// answers a secret whose value was stored as binary alone (secretstore.ErrValueNotText).
type notText struct{ secretstore.Store }

func (n notText) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	if _, err := n.Store.Read(ctx, source, secretstore.ReadOptions{}); err != nil {
		return "", err
	}
	return "", fmt.Errorf("read %s: %w", source, secretstore.ErrValueNotText)
}

// TestAValueThatIsNotTextIsRefusedAndReadOnce: a type secret whose store answers a value that is
// not text (secretstore.ErrValueNotText; here Secrets Manager's SecretBinary with no SecretString) is
// the decoder's case, not a failed read, since no mint could use it: the first load refuses it
// as value-malformed, in one first_load RefusedMessage line and one broker_unservable_secrets
// series, and writes no ValueReadFailedMessage. A reload and a reread read the value no more and
// write nothing.
func TestAValueThatIsNotTextIsRefusedAndReadOnce(t *testing.T) {
	local := memory.New(typeSecret("BINARY_APP", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
	cur, registry, logged := bootThrough(t, notText{local})
	gained := logChecker(logged)
	id := policytest.ID("BINARY_APP")

	refusedAs(t, cur.Get(), "BINARY_APP", policy.ReasonValueMalformed)
	if got, want := gained(), noProfilesLine+valueRefusedLine(id, typeOwner, true, secretstore.ErrValueNotText.Error()); got != want {
		t.Fatalf("the first load logged:\n%s\nwant:\n%s", got, want)
	}
	if got, want := samplesOf(t, registry, "broker_unservable_secrets"), unservable(id, policy.ReasonValueMalformed, typeOwner); got != want {
		t.Fatalf("broker_unservable_secrets reads\n%s\nwant\n%s", got, want)
	}
	refresh(t, cur)
	if lk, err := cur.RefreshOne(context.Background(), "BINARY_APP"); err != nil || lk.Reason != policy.ReasonValueMalformed {
		t.Fatalf("RefreshOne(BINARY_APP) = %+v, %v; want refused as %s", lk, err, policy.ReasonValueMalformed)
	}
	if got := gained(); got != "" {
		t.Fatalf("a reload and a reread of a value refused as no text logged:\n%s", got)
	}
	if n := valueReads(t, registry); n != 1 {
		t.Fatalf("after a reload and a reread the policy has read %d values; want the first load's 1", n)
	}
}

// stalledRead is a store whose next Read, once stall arms it, waits until released and then
// answers errReadRefused; every other read is the store's own.
type stalledRead struct {
	*memory.Store
	mu       sync.Mutex
	entered  chan struct{}
	released chan struct{}
}

// stall arms the next read, answering the channel it closes once that read is waiting and the
// one to close to let it fail.
func (s *stalledRead) stall() (entered <-chan struct{}, release chan<- struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entered, s.released = make(chan struct{}), make(chan struct{})
	return s.entered, s.released
}

func (s *stalledRead) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	s.mu.Lock()
	entered, released := s.entered, s.released
	s.entered, s.released = nil, nil
	s.mu.Unlock()
	if entered == nil {
		return s.Store.Read(ctx, source, secretstore.ReadOptions{})
	}
	close(entered)
	<-released
	return "", fmt.Errorf("read %s: %w", source, errReadRefused)
}

// TestAFailedReadRecordedAfterASuccessfulReadOfTheSameValueRecordsNothing: a reload and a reread
// read a new value outside the writer lock, so both can read it at once. When the reread's read
// succeeds and is recorded first, the reload's failed read of the same value is stale: it writes
// no ValueReadFailedMessage, and the next load, which reads nothing since that value is decoded,
// writes nothing either.
func TestAFailedReadRecordedAfterASuccessfulReadOfTheSameValueRecordsNothing(t *testing.T) {
	local := memory.New(typeSecret("APP_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
	store := &stalledRead{Store: local}
	cur, registry, logged := bootThrough(t, store)
	gained := logChecker(logged)
	if got := gained(); got != noProfilesLine {
		t.Fatalf("the first load logged:\n%s", got)
	}

	// A new value that decodes, so a new version for both to read.
	local.Put(typeSecret("APP_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)+"\n"))
	entered, release := store.stall()
	reloaded := make(chan error, 1)
	go func() { reloaded <- cur.Refresh(context.Background()) }()
	<-entered
	if lk, err := cur.RefreshOne(context.Background(), "APP_KEY"); err != nil || !lk.Served {
		t.Fatalf("RefreshOne(APP_KEY) while the reload's read waits = %+v, %v; want served", lk, err)
	}
	close(release)
	if err := <-reloaded; err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if got := gained(); got != "" {
		t.Fatalf("a failed read of a value the reread had read logged:\n%s", got)
	}
	if n := valueReads(t, registry); n != 3 {
		t.Fatalf("the policy has read %d values; want 3, the boot's, the reload's and the reread's", n)
	}

	refresh(t, cur)
	if got := gained(); got != "" {
		t.Fatalf("the load after logged:\n%s", got)
	}
	if _, served := cur.Get().Secrets["APP_KEY"]; !served {
		t.Fatal("APP_KEY, whose new value decodes, is not served")
	}
}

// lockedOutRead is a memory store whose next Read, once armRead arms it, waits until released and
// then answers the store's own value, and whose next List, once holdList arms it, waits until let
// go and then answers the store's listing as it stands then: a reread's value read
// that returns while a reload, stuck on a slow listing, holds the writer lock.
type lockedOutRead struct {
	*memory.Store
	mu                       sync.Mutex
	readEntered, readRelease chan struct{}
	listEntered, listRelease chan struct{}
}

// armRead arms the next value read, answering the channel it closes once that read is waiting and
// the one to close to let it answer.
func (s *lockedOutRead) armRead() (entered <-chan struct{}, release chan<- struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readEntered, s.readRelease = make(chan struct{}), make(chan struct{})
	return s.readEntered, s.readRelease
}

// holdList arms the next listing the same way.
func (s *lockedOutRead) holdList() (entered <-chan struct{}, release chan<- struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listEntered, s.listRelease = make(chan struct{}), make(chan struct{})
	return s.listEntered, s.listRelease
}

func (s *lockedOutRead) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	s.mu.Lock()
	entered, released := s.readEntered, s.readRelease
	s.readEntered, s.readRelease = nil, nil
	s.mu.Unlock()
	if entered != nil {
		close(entered)
		<-released
	}
	return s.Store.Read(ctx, source, secretstore.ReadOptions{})
}

func (s *lockedOutRead) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	s.mu.Lock()
	entered, released := s.listEntered, s.listRelease
	s.listEntered, s.listRelease = nil, nil
	s.mu.Unlock()
	if entered != nil {
		close(entered)
		<-released
	}
	return s.Store.List(ctx, prefix, opts)
}

// TestAValueReadWaitsForTheWriterLockOnlyWhileItsCallerDoes: a reread's value read records its
// outcome under the writer lock, and its wait for that lock ends with the reread's own context, as
// the reread's first wait for it does. So a reread whose deadline passes while a reload stuck on
// its listing holds the lock returns by that deadline and records nothing: the secret's state
// stays as the reread left it, and the reload, once its listing answers, reads that version again
// and records it itself. It runs in a synctest bubble, whose clock moves only once every goroutine
// of it is blocked, so the deadline passes while the reread waits for the lock and at no other
// step.
//
// The named revert: take the lock in readValues with a bare send on the writer lock, deaf to ctx;
// the reread then waits for the reload to let go, past its deadline, and this test fails.
func TestAValueReadWaitsForTheWriterLockOnlyWhileItsCallerDoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		local := memory.New(typeSecret("APP_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
		store := &lockedOutRead{Store: local}
		cur, registry, logged := bootThrough(t, store)
		gained := logChecker(logged)
		if got := gained(); got != noProfilesLine {
			t.Fatalf("the first load logged:\n%s", got)
		}
		id := policytest.ID("APP_KEY")

		// A new version no decoder reads, which this pod has not decoded: the reread lists it and
		// reads its value.
		local.Put(typeSecret("APP_KEY", policy.TypeGoogleLogin, undecodable))
		readEntered, readRelease := store.armRead()
		const deadline = 300 * time.Millisecond
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		rereadDone := make(chan struct{})
		go func() {
			defer close(rereadDone)
			_, _ = cur.RefreshOne(ctx, "APP_KEY")
		}()
		<-readEntered

		// A reload whose listing hangs takes the writer lock while the reread's value read is out.
		listEntered, listRelease := store.holdList()
		reloadDone := make(chan struct{})
		var reloadErr error
		go func() {
			defer close(reloadDone)
			reloadErr = cur.Refresh(context.Background())
		}()
		<-listEntered
		released := false
		letGo := func() {
			if !released {
				released = true
				close(listRelease)
			}
		}
		t.Cleanup(func() { letGo(); <-reloadDone; <-rereadDone })

		// The reread's value read answers and it waits for the writer lock the reload holds:
		// synctest.Wait returns once every other goroutine of the bubble is durably blocked, so
		// the deadline passes while it waits there, and the second Wait lets it answer.
		close(readRelease)
		synctest.Wait()
		time.Sleep(deadline)
		synctest.Wait()
		select {
		case <-rereadDone:
		default:
			t.Fatalf("RefreshOne(APP_KEY) with a %s deadline still waits on the writer lock a reload holds once that deadline has passed", deadline)
		}
		if got := gained(); got != "" {
			t.Fatalf("a reread whose deadline passed before it could record its value read logged:\n%s", got)
		}
		if _, served := cur.Get().Secrets["APP_KEY"]; !served {
			t.Fatal("a reread that recorded nothing refused APP_KEY")
		}

		letGo()
		<-reloadDone
		if reloadErr != nil {
			t.Fatalf("Refresh: %v", reloadErr)
		}
		if n := valueReads(t, registry); n != 3 {
			t.Fatalf("the policy has read %d values; want 3, the boot's, the reread's and the reload's read of the same version again", n)
		}
		refusedAs(t, cur.Get(), "APP_KEY", policy.ReasonValueMalformed)
		if got, want := gained(), valueRefusedLine(id, typeOwner, false, decodeWhy(t, policy.TypeGoogleLogin, undecodable)); got != want {
			t.Fatalf("the reload that read the version again logged:\n%s\nwant:\n%s", got, want)
		}
	})
}

// TestAMintsRefusalUnderAKeyARetagReplacedRefusesNothing: a mint refuses the value under the
// version and type its release decoded it as (RefuseValue), and a retag of the type leaves the
// version and makes another key, which the policy decodes afresh. So a refusal from a mint that
// decoded under the type before the retag refuses nothing, nor does one naming another version,
// and one under the key listed now refuses the secret, with one RefusedMessage line.
//
// The value names the fields of a google login and of an Azure login together, so one stored
// value decodes under either type (secrets.ParseValue) and the retag between them leaves the
// secret served: what is under test is the key a refusal is weighed against, not the decode.
func TestAMintsRefusalUnderAKeyARetagReplacedRefusesNothing(t *testing.T) {
	const value = `{"type":"authorized_user","client_id":"client","client_secret":"secret","refresh_token":"refresh","tenant_id":"tenant"}`
	secret := typeSecret("LOGIN_KEY", policy.TypeGoogleLogin, value)
	store := &refusingReads{Store: memory.New(secret)}
	cur, _, logged := valueCurrent(t, store)
	gained := logChecker(logged)
	id, version := policytest.ID("LOGIN_KEY"), cur.Get().ValueVersion("LOGIN_KEY")
	store.Put(typeSecret("LOGIN_KEY", policy.TypeAzureLogin, value))
	refresh(t, cur)
	if got := cur.Get().ValueVersion("LOGIN_KEY"); got != version {
		t.Fatalf("the type retag moved the value's version from %q to %q", version, got)
	}
	if _, served := cur.Get().Secrets["LOGIN_KEY"]; !served {
		t.Fatalf("the retagged secret is not served; refused %+v", cur.Get().Refused)
	}

	for _, stale := range []struct{ version, secretType string }{{version, policy.TypeGoogleLogin}, {"another-version", policy.TypeAzureLogin}} {
		cur.RefuseValue(context.Background(), "LOGIN_KEY", stale.version, stale.secretType, nil)
		if _, served := cur.Get().Secrets["LOGIN_KEY"]; !served {
			t.Fatalf("a mint's refusal at version %q as %s, a key the policy no longer lists, refused LOGIN_KEY", stale.version, stale.secretType)
		}
	}
	if got := gained(); got != noProfilesLine {
		t.Fatalf("the retag and the refusals of keys it replaced logged:\n%s", got)
	}
	cur.RefuseValue(context.Background(), "LOGIN_KEY", version, policy.TypeAzureLogin, nil)
	refusedAs(t, cur.Get(), "LOGIN_KEY", policy.ReasonValueMalformed)
	if got, want := gained(), refusedLine(id, policy.ReasonValueMalformed, typeOwner, false, ""); got != want {
		t.Fatalf("the mint's refusal under the listed key logged:\n%s\nwant:\n%s", got, want)
	}
}

// TestARefusalOfAStoredValueHoldsNoPartOfIt: a value refusal's detail is the decoder's words for
// what is wrong with a stored value, and a profile's refusal carries its source's, so no line the
// policy writes holds any part of a stored value. For each type secrets.ParseValue decodes
// (policy.Types), a secret whose whole value is the marker and one whose value is a JSON object of
// that type's fields holding the marker are refused value-malformed at the first load, and a
// profile of the github-app object profile-source-missing; every RefusedMessage line of them
// carries a detail, and no eight bytes of the marker appear anywhere in the log. The tests that
// pin those lines take the detail from the decoder itself (decodeWhy), so a decoder whose words
// quoted the value passes them and fails this one.
func TestARefusalOfAStoredValueHoldsNoPartOfIt(t *testing.T) {
	// marker appears in no name or other input here. It is digits alone, so the github-app object,
	// whose app_id holds it, passes the id check and is refused at its private_key, which
	// githubappjwt.ParseKey reads.
	const marker = "6271804935518260473917402658"
	objects := map[string]string{
		policy.TypeGitHubApp: `{"app_id": "` + marker + `", "private_key": "` + marker + `"}`,
		// The app_id passes the id check, so the object is refused at its kms_key_version, which
		// names no key version.
		policy.TypeGitHubAppKMS: `{"app_id": "` + marker + `", "kms_key_version": "` + marker + `"}`,
		// The account is keyed acme, since the decoder names an account once it reads it as a
		// login, and expires_at names a time, without which the object does not decode at all.
		policy.TypeGitHubInstallations: `{"shapeVersion": 1, "installations": {"acme": {"installation_id": 41, "token": "` + marker +
			`", "expires_at": "2030-01-01T00:00:00Z", "permissions": {"contents": "` + marker + `"}, "repository_selection": "` + marker +
			`", "repositories": ["` + marker + `"], "installation_repositories": ["` + marker + `"], "repository_scope": "` + marker + `"}}}`,
		policy.TypeGoogleLogin: `{"type": "` + marker + `", "client_id": "` + marker + `", "client_secret": "` + marker +
			`", "refresh_token": "` + marker + `"}`,
		policy.TypeGoogleServiceAccount: `{"service_account": "` + marker + `"}`,
		// The decoder takes any text but white space alone for either id.
		policy.TypeAzureLogin: `{"tenant_id": "` + marker + `", "client_id": " "}`,
		policy.TypeAnthropicFederation: `{"organization_id": "` + marker + `", "federation_rule_id": "` + marker +
			`", "service_account_id": "` + marker + `", "service_account": "` + marker + `", "workspace_id": "` + marker + `"}`,
		// The token_url is no method of Slack's, so the object is refused there.
		policy.TypeSlackLogin: `{"client_id": "` + marker + `", "token_url": "https://` + marker + `.example/api/oauth.v2.user.access", "refresh_token": "` + marker +
			`", "access_token": "` + marker + `", "expires_at": "` + marker + `", "resource": "` + marker + `", "client_secret": "` + marker + `"}`,
	}
	const profile = "GITHUB_APP_OBJECT_READ"
	var stored []memory.Secret
	want := map[string]string{profileKey(profile): policy.ReasonProfileSourceMissing}
	for _, secretType := range policy.Types {
		object, held := objects[secretType]
		if !held {
			t.Fatalf("the test stores no object of type %s", secretType)
		}
		tier := policy.TierAgent
		if secretType == policy.TypeAnthropicFederation {
			tier = policy.TierHuman
		}
		base := strings.ToUpper(strings.ReplaceAll(secretType, "-", "_"))
		for name, value := range map[string]string{base + "_TEXT": marker, base + "_OBJECT": object} {
			if policy.DecodeValue(secretType, value) == nil {
				t.Fatalf("the decoder reads the value of %s; want it refused", name)
			}
			stored = append(stored, policytest.TypeSecret(name, typeOwner, tier, secretType, value))
			want[policytest.ID(name)] = policy.ReasonValueMalformed
		}
	}
	logged := policytest.CaptureLog(t)
	cur := policytest.ProfiledCurrent(t, memory.New(stored...),
		policytest.ProfilesFile(`{"name": "`+profile+`", "source": "GITHUB_APP_OBJECT", `+acmeRead+`}`))
	written := logged.String()

	set := cur.Get()
	for id, reason := range want {
		if got := set.Refused[id]; got.Reason != reason {
			t.Errorf("%s is refused as %+v; want %s", id, got, reason)
		}
		named := false
		for line := range strings.Lines(written) {
			if !strings.HasPrefix(line, "ERROR "+policy.RefusedMessage+" name="+id+" ") {
				continue
			}
			named = named || strings.Contains(line, " reason="+reason+" ")
			if detailOf(t, line) == "" {
				t.Errorf("a %s line carries no detail:\n%s", policy.RefusedMessage, line)
			}
		}
		if !named {
			t.Errorf("no %s line refuses %s as %s; the log:\n%s", policy.RefusedMessage, id, reason, written)
		}
	}
	for line := range strings.Lines(written) {
		for i := 0; i+8 <= len(marker); i++ {
			if window := marker[i : i+8]; strings.Contains(line, window) {
				t.Errorf("a line holds %q, eight bytes of a stored value:\n%s", window, line)
				break
			}
		}
	}
}

// detailOf is the detail a RefusedMessage line carries, its last field, unquoted where slog's text
// output quotes it; "" for a line that carries none.
func detailOf(t *testing.T, line string) string {
	t.Helper()
	_, detail, found := strings.Cut(strings.TrimSuffix(line, "\n"), " detail=")
	if !found || !strings.HasPrefix(detail, `"`) {
		return detail
	}
	unquoted, err := strconv.Unquote(detail)
	if err != nil {
		t.Fatalf("the detail of %q is no quoted string: %v", line, err)
	}
	return unquoted
}
