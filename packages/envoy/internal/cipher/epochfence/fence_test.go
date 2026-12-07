package epochfence_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/epochfence"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// TestParseRefusesAMalformedEpoch: Parse reads exactly <project>/<digits>, the project a whole
// Dispatch project key (contracts.ProjectKeyPattern) and the digits Dispatch's own epoch rule
// (no sign, no comma, no space, no leading zero) for a value from 1 to 2^63-1, and refuses every
// other value with ErrInput, which each fenced route answers 400 EPOCH_INPUT. FromHeader reads the
// header's field lines: none is no epoch, served as before; one is Parse's, an empty value
// included; two are ErrInput whatever each holds.
func TestParseRefusesAMalformedEpoch(t *testing.T) {
	t.Parallel()
	refused := []string{
		"",
		"INFRA",
		"INFRA/",
		"/1",
		"INFRA/0",
		"infra/1",
		"INFRA/-1",
		"INFRA/+1",
		"INFRA/9223372036854775808",
		"INFRA/12345678901234567890",
		"INFRA/01",
		"INFRA/1/2",
		"INFRA/1,INFRA/2",
		"INFRA/ 1",
		"INFRA/1 ",
		"INFRA/0x1",
	}
	for _, value := range refused {
		if got, err := epochfence.Parse(value); !errors.Is(err, epochfence.ErrInput) {
			t.Errorf("Parse(%q) = %+v, %v; want epochfence.ErrInput", value, got, err)
		}
		header := http.Header{}
		header.Add(epochfence.Header, value)
		if got, err := epochfence.FromHeader(header); !errors.Is(err, epochfence.ErrInput) {
			t.Errorf("FromHeader of the one field line %s: %q = %+v, %v; want epochfence.ErrInput", epochfence.Header, value, got, err)
		}
	}
	for value, want := range map[string]epochfence.Epoch{
		"INFRA/1":                   {Project: "INFRA", Value: 1},
		"INFRA/9223372036854775807": {Project: "INFRA", Value: 9223372036854775807},
	} {
		if got, err := epochfence.Parse(value); err != nil || got != want {
			t.Errorf("Parse(%q) = %+v, %v; want %+v", value, got, err, want)
		}
		header := http.Header{}
		header.Add(epochfence.Header, value)
		if got, err := epochfence.FromHeader(header); err != nil || got == nil || *got != want {
			t.Errorf("FromHeader of the one field line %s: %q = %+v, %v; want %+v", epochfence.Header, value, got, err, want)
		}
	}

	if got, err := epochfence.FromHeader(http.Header{}); got != nil || err != nil {
		t.Errorf("FromHeader of no %s field line = %+v, %v; want nil, nil: no epoch, served as before", epochfence.Header, got, err)
	}
	twice := http.Header{}
	twice.Add(epochfence.Header, "INFRA/1")
	twice.Add(epochfence.Header, "INFRA/1")
	if got, err := epochfence.FromHeader(twice); !errors.Is(err, epochfence.ErrInput) {
		t.Errorf("FromHeader of two %s field lines = %+v, %v; want epochfence.ErrInput", epochfence.Header, got, err)
	}
}

const (
	// workerSubject is the ServiceAccount the daemon's worker pods run as, which BROKER_SERVICES
	// binds to the daemon's service, so the daemon's login enrols them (enroll.Service.Create).
	workerSubject = "system:serviceaccount:legion:worker"
	// daemonService is the service the daemon's launcher login logs in as.
	daemonService = "legion-daemon"
	// podAudience is the audience of each worker pod's projected token.
	podAudience = "legion-broker-pod"
	// fencedSession is the session name the pod-session writes register and release.
	fencedSession = "implementer-g1"
)

// fenceRig is raiseRig with the stores of the other fenced writes beside its request machine: the
// enrollment service (enroll.Service), which verifies a worker pod's token against a local OIDC
// issuer, and the token exchange's store (oauthstore.Store); and the daemon's launcher login, the
// one its sessions enrol under (raiseRig.session), as the credential it enrols and revokes pods
// with.
type fenceRig struct {
	*raiseRig
	enroll   *enroll.Service
	sessions *oauthstore.Store
	issuer   *oidctest.Issuer
	key      *oidctest.Key
	daemon   enroll.Credential
}

func newFenceRig(t *testing.T) *fenceRig {
	t.Helper()
	r := newRaiseRig(t)
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "signing-key")
	keys, err := oidc.NewKeys(context.Background(), issuer.URL())
	if err != nil {
		t.Fatalf("oidc.NewKeys: %v", err)
	}
	pods, err := kubernetes.New(kubernetes.Config{Issuer: issuer.URL(), Keys: keys})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	accounts, err := kubernetes.New(kubernetes.Config{})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	fleets, err := google.New(google.Config{})
	if err != nil {
		t.Fatalf("google.New: %v", err)
	}
	subjects, err := identity.NewRegistry([]identity.Provider{accounts, fleets}, nil)
	if err != nil {
		t.Fatalf("identity.NewRegistry: %v", err)
	}
	r.session(t, daemonSubject)
	service, host, subject := daemonService, "test-host", daemonSubject
	return &fenceRig{
		raiseRig: r,
		enroll: &enroll.Service{Store: r.st, Lease: time.Hour, Pod: pods.PodVerifier([]string{podAudience}),
			Subjects: subjects, Policy: subjects.Policy(), ServicesByAccount: map[string]string{workerSubject: daemonService}},
		sessions: oauthstore.New(r.st.Pool),
		issuer:   issuer, key: key,
		daemon: enroll.Credential{ID: r.logins[daemonSubject], Service: &service, Host: host, Subject: &subject},
	}
}

// pod is the enrolment of worker pod uid at epoch, its projected token minted now.
func (r *fenceRig) pod(t *testing.T, uid string, epoch *epochfence.Epoch) enroll.Enrollment {
	t.Helper()
	claims := r.issuer.Claims(workerSubject, podAudience)
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": uid}}
	return enroll.Enrollment{Kind: "pod", RuntimeID: uid, Thumbprint: "tp-" + uid, PodToken: r.issuer.Mint(t, r.key, claims), Epoch: epoch}
}

// enrolled is pod uid enrolled with no epoch, the enrollment a revoke ends and a second enrolment
// meets.
func (r *fenceRig) enrolled(t *testing.T, uid string) enroll.Enrollment {
	t.Helper()
	enr, err := r.enroll.Create(context.Background(), r.daemon, r.pod(t, uid, nil))
	if err != nil {
		t.Fatalf("enrol pod %s: %v", uid, err)
	}
	return enr
}

// storeWrite is one fenced write's store call, made at epoch under ctx: it answers what it wrote
// (the request's id for a request, "" for any other) and its error.
type storeWrite func(ctx context.Context, epoch *epochfence.Epoch) (string, error)

// fencedStoreWrites are the store calls of the five fenced writes (the plan's list L1), each the
// daemon's: heldAt is which of the call's fence reads the row's hold stops it at, counted from 1,
// where the fence holds the write's epoch; where it holds no row the call's first read refuses
// it, so it is held there. prepare writes what the call needs and answers the call.
var fencedStoreWrites = []struct {
	name    string
	heldAt  int
	prepare func(t *testing.T, r *fenceRig) storeWrite
}{
	{"enroll.Service.Create", 1, func(t *testing.T, r *fenceRig) storeWrite {
		return func(ctx context.Context, e *epochfence.Epoch) (string, error) {
			_, err := r.enroll.Create(ctx, r.daemon, r.pod(t, "pod-uid-enrolled", e))
			return "", err
		}
	}},
	// Its first read, createAttempt's, lets the write through to an insert that meets the live
	// enrollment, and its second, recoverConflict's, is held.
	{"enroll.Service.Create meeting a live enrollment", 2, func(t *testing.T, r *fenceRig) storeWrite {
		r.enrolled(t, "pod-uid-live")
		return func(ctx context.Context, e *epochfence.Epoch) (string, error) {
			_, err := r.enroll.Create(ctx, r.daemon, r.pod(t, "pod-uid-live", e))
			return "", err
		}
	}},
	{"enroll.Service.RevokeWithEpoch", 1, func(t *testing.T, r *fenceRig) storeWrite {
		id := r.enrolled(t, "pod-uid-revoked").ID.String()
		return func(ctx context.Context, e *epochfence.Epoch) (string, error) {
			return "", r.enroll.RevokeWithEpoch(ctx, r.daemon, id, record.LauncherActor(r.daemon.ID.String()), e)
		}
	}},
	{"oauthstore.Store.RegisterPodSession", 1, func(t *testing.T, r *fenceRig) storeWrite {
		return func(ctx context.Context, e *epochfence.Epoch) (string, error) {
			_, err := r.sessions.RegisterPodSession(ctx, daemonSubject, "pod-uid-registered", fencedSession, "", 0, e)
			return "", err
		}
	}},
	{"oauthstore.Store.ReleasePodSessions", 1, func(t *testing.T, r *fenceRig) storeWrite {
		if _, err := r.sessions.RegisterPodSession(context.Background(), daemonSubject, "pod-uid-released", fencedSession, "", 0, nil); err != nil {
			t.Fatalf("register pod-uid-released for %s: %v", fencedSession, err)
		}
		return func(ctx context.Context, e *epochfence.Epoch) (string, error) {
			_, err := r.sessions.ReleasePodSessions(ctx, daemonSubject, []string{fencedSession}, e)
			return "", err
		}
	}},
	// Its first read is the pool's (epochfence.Peek), which runs no hold; the read its
	// transaction makes is held.
	{"requests.Machine.CreateWithEpoch", 1, func(t *testing.T, r *fenceRig) storeWrite {
		enrollment, key := r.session(t, daemonSubject)
		signed, err := record.Sign(key, brokerAudience, []record.AuthorizationDetail{{
			Type: record.KindAgentSecret, Identifier: askedSecret, Actions: []string{"inject"},
		}}, "ACME-1 pays the contractors", "", nil, time.Now())
		if err != nil {
			t.Fatalf("sign the request object: %v", err)
		}
		return func(ctx context.Context, e *epochfence.Epoch) (string, error) {
			request, err := r.machine.CreateWithEpoch(ctx, enrollment, signed, "", e)
			return request.ID, err
		}
	}},
}

// waitingBackends is how many backends of r's database wait on a lock. Each test has a database
// of its own (storetest.Open), so one that waits while a write is held is the raise.
func (r *fenceRig) waitingBackends(t *testing.T) int {
	t.Helper()
	var waiting int
	if err := r.st.Pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting); err != nil {
		t.Fatalf("read the backends waiting on a lock: %v", err)
	}
	return waiting
}

// TestNoLowerEpochWriteCommitsAfterARaiseCommits forces the order of each fenced write's store
// call and a raise. The write runs at epoch 4 with a hold (epochfence.WithHold) that stops it
// right after its fence read, inside its transaction; the raise to 5 then starts, and the test
// waits until the raise waits on a lock (lockwaittest.Waiting), which only the held write holds,
// or has returned; only then is the write let go. Two rows for each call: against a raise from 4
// to 5, the write read the fence at 4 before the raise moved it, so it commits, the raise waits
// for it, and a request it wrote is one the raise's read after its row update ends; against the
// first raise of its account and project, the write read no row, which locks nothing, so the raise
// commits while the write is held, and the write is refused EPOCH_NOT_RAISED. A write that commits
// after the raise has committed fails either row.
//
// The named controls: move the check in enroll.Service.RevokeWithEpoch to a read on the pool before
// its transaction begins, and its row against a raise from 4 fails, since the raise waits for
// nothing and the revoke commits after it; serve a write that reads no fence row, and each row
// against the first raise fails, since the write commits after the raise.
func TestNoLowerEpochWriteCommitsAfterARaiseCommits(t *testing.T) {
	t.Parallel()
	for _, w := range fencedStoreWrites {
		for _, c := range []struct {
			name string
			from int64
		}{
			{"a write at 4 against a raise from 4 to 5", 4},
			{"a write at 4 against the first raise of its account and project, to 5", 0},
		} {
			t.Run(w.name+": "+c.name, func(t *testing.T) {
				t.Parallel()
				r := newFenceRig(t)
				if c.from > 0 {
					if _, err := r.raise(t.Context(), c.from); err != nil {
						t.Fatalf("the raise to %d before the write: %v", c.from, err)
					}
				}
				write := w.prepare(t, r)
				heldAt := w.heldAt
				if c.from == 0 {
					heldAt = 1
				}

				reached, gate := make(chan struct{}), make(chan struct{})
				var letGo sync.Once
				release := func() { letGo.Do(func() { close(gate) }) }
				t.Cleanup(release)
				var reads atomic.Int32
				hold := func() {
					if int(reads.Add(1)) == heldAt {
						close(reached)
						<-gate
					}
				}
				type wrote struct {
					id  string
					err error
				}
				writing := make(chan wrote, 1)
				var writeReturned atomic.Bool
				go func() {
					epoch := at(4)
					id, err := write(epochfence.WithHold(context.Background(), hold), &epoch)
					writeReturned.Store(true)
					writing <- wrote{id, err}
				}()
				// The write stands at its hold, or has returned before it: a request the pool's
				// first read refuses (epochfence.Peek) reaches no hold, and the raise then runs
				// after it.
				held := testwait.Until(t, "the write to reach its hold, or to return", func() (bool, bool) {
					select {
					case <-reached:
						return true, true
					default:
						return false, writeReturned.Load()
					}
				})

				type raiseAnswer struct {
					raised epochfence.Raised
					err    error
				}
				raising := make(chan raiseAnswer, 1)
				var raiseReturned atomic.Bool
				go func() {
					raised, err := r.raise(context.Background(), 5)
					raiseReturned.Store(true)
					raising <- raiseAnswer{raised, err}
				}()
				raisedFirst := false
				if held {
					testwait.Until(t, "the raise to wait on the held write's lock, or to return", func() (int, bool) {
						waiting := r.waitingBackends(t)
						return waiting, waiting > 0 || raiseReturned.Load()
					})
					raisedFirst = raiseReturned.Load()
				}
				release()
				got := testwait.Receive(t, "the write to end once it was let go", writing)
				raise := testwait.Receive(t, "the raise to end", raising)
				if raise.err != nil {
					t.Fatalf("the raise to 5: %v", raise.err)
				}
				if epoch, ok := r.fence(t, daemonAccount); !ok || epoch != 5 {
					t.Fatalf("the fence of %s is %d (row %t) after the raise; want 5", daemonAccount, epoch, ok)
				}

				if got.err == nil && raisedFirst {
					t.Errorf("%s at epoch 4 committed after the raise to 5 had committed: no write of a lower epoch commits after a raise", w.name)
				}
				var refusal *epochfence.Refusal
				switch c.from {
				case 4:
					if got.err != nil || raisedFirst {
						t.Errorf("%s at epoch 4, held after it read the fence at 4 = %v, the raise returned first %t; want it committed, the raise waiting for it", w.name, got.err, raisedFirst)
					}
					if got.id != "" && !slices.Contains(raise.raised.RequestsEnded, got.id) {
						t.Errorf("the raise to 5 ended the requests %v; want the epoch-4 request %s, which committed before the raise read the older requests", raise.raised.RequestsEnded, got.id)
					}
				default:
					if !errors.As(got.err, &refusal) || *refusal != (epochfence.Refusal{Code: epochfence.EpochNotRaised, Project: fencedProject, Sent: 4, Fence: 0}) {
						t.Errorf("%s at epoch 4, held after it read no fence row = %v; want EPOCH_NOT_RAISED naming %s, epoch 4 and the fence's 0", w.name, got.err, fencedProject)
					}
				}
			})
		}
	}
}
