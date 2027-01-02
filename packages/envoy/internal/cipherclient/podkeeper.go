package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/leasetime"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
)

// PodKeeperConfig is a pod that keeps its own enrollment at the broker, in the process that
// needs it.
type PodKeeperConfig struct {
	// Broker is the broker: https, or http on a loopback host.
	Broker cipheraddr.Address
	// Service is the broker-side service the pod's account logs in as; "" logs in as a person's
	// pod (PodPersonService).
	Service string
	// TokenFile is the pod's projected service-account token, read again before every call.
	TokenFile string
	// Dir holds the pod's key and enrollment id in the files agent-secrets enroll --pod writes
	// there, PodKeyFile and PodEnrollmentFile, in the same form.
	Dir string
	// Projects are the projects a person's pod names; none for a service's pod.
	Projects []string
	HTTP     *http.Client
	Log      *slog.Logger
}

// PodKeeper enrols its pod, or takes up the live enrollment of the key its directory holds, and
// keeps the enrollment alive: it renews the lease at a third of what is left of it, and enrols
// again with the same key when the broker holds the enrollment no longer.
type PodKeeper struct {
	cfg    PodKeeperConfig
	broker *podHTTPBroker
	log    *slog.Logger
	clock  clock.Clock
	model  leasetime.Model

	mu           sync.Mutex
	started      bool
	enrollmentID string
	// key is the key the keeper enrols, nil until Start enrols; it is the same key for the
	// keeper's whole life.
	key *ecdsa.PrivateKey
	// leaseID is the enrollment the keeper holds live, "" while it holds none, and leaseEnds the
	// end of its lease as the broker last named it.
	leaseID   string
	leaseEnds time.Time
	err       error
	done      chan struct{}
}

const (
	keeperTokenSetting = "PodKeeperConfig.TokenFile"
	keeperDirNamed     = "the directory PodKeeperConfig.Dir names"
)

// NewPodKeeper checks cfg; the keeper calls nothing before Start.
func NewPodKeeper(cfg PodKeeperConfig) (*PodKeeper, error) {
	cfg.Broker = cipheraddr.New(WithoutTrailingSlashes(strings.TrimSpace(cfg.Broker.Raw())))
	if cfg.Service == "" {
		cfg.Service = PodPersonService
	}
	switch {
	case cfg.Broker.Empty():
		return nil, errors.New("cipherclient: a pod keeper names no broker")
	case !TrustedBrokerURL(cfg.Broker.Raw()):
		return nil, errors.New("cipherclient: a pod keeper's broker must be an https URL, or http on a loopback host")
	case cfg.TokenFile == "":
		return nil, errors.New("cipherclient: a pod keeper names no projected token file")
	case cfg.Dir == "":
		return nil, errors.New("cipherclient: a pod keeper names no directory for its key and enrollment")
	case !record.ValidService(cfg.Service):
		return nil, ErrInvalidPodService
	}
	httpClient := cfg.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	return &PodKeeper{
		cfg: cfg, broker: &podHTTPBroker{http: redirects.Refused(httpClient), broker: cfg.Broker}, log: log,
		clock: clock.Real(), model: leasetime.Production(), done: make(chan struct{}),
	}, nil
}

// Start enrols the pod and returns once Dir names a live enrollment; from then on the keeper
// keeps it alive until ctx ends. A failure is a *PodEnrolError whose line the keeper logged,
// ctx's error where ctx ended first, or an error of Dir or its lock (ErrNoPodLock on a platform
// with no flock); after one, nothing runs.
func (k *PodKeeper) Start(ctx context.Context) error {
	k.mu.Lock()
	if k.started {
		k.mu.Unlock()
		return errors.New("cipherclient: a pod keeper starts once")
	}
	k.started = true
	k.mu.Unlock()
	enrollment, err := k.enrol(ctx, nil)
	if err != nil {
		k.finish(err)
		return err
	}
	k.setEnrollment(enrollment)
	k.log.InfoContext(ctx, "cipherclient: the pod's enrollment is live", "enrollment", enrollment.EnrollmentID,
		"lease_expires_at", leaseWords(enrollment.LeaseEnds), "enrolled", enrollment.Enrolled)
	go k.keep(ctx, enrollment)
	return nil
}

// EnrollmentID is the enrollment Dir names, "" before Start enrols.
func (k *PodKeeper) EnrollmentID() string {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.enrollmentID
}

// Lease is the enrollment the keeper holds live and the end of its lease, as the broker last
// named it. It is "" and the zero time while the keeper holds no live lease: before Start enrols,
// once the keeper's clock reaches that end, also while renewals fail, from the broker's answer
// that the enrollment is not live until an enrolment succeeds again, and once the keeper stops.
// A renewal whose answer names no lease end keeps the end before it.
func (k *PodKeeper) Lease() (enrollmentID string, ends time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.leaseID == "" || !k.clock.Now().Before(k.leaseEnds) {
		return "", time.Time{}
	}
	return k.leaseID, k.leaseEnds
}

// Key is the key the keeper enrols, nil before Start enrols. It stays the same key for the
// keeper's whole life: each enrolment after the broker ends an enrollment enrols it again and
// writes it back to Dir. Sign with it, not with the key that Dir's PodKeyFile holds: another
// enrolment can replace or remove that file while the keeper holds a live lease of this key.
func (k *PodKeeper) Key() *ecdsa.PrivateKey {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.key
}

// Wait returns once the keeper stops, after Start: nil once ctx ended, else what stopped it, a
// failed Start's error or a *PodRenewalRefused, the broker's refusal of a renewal for good.
func (k *PodKeeper) Wait() error {
	<-k.done
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.err
}

func (k *PodKeeper) keep(ctx context.Context, enrollment PodEnrollment) {
	// One backoff runs across the keeper's enrolments. It resets only after an enrollment that
	// lasted: one renewed and then held live for at least the backoff's cap. A broker that takes
	// each enrolment, renews it or lets the keeper take it up, and then soon holds it not live
	// would otherwise have the keeper log in and enrol again every first backoff, without end.
	backoff := k.model.BackoffInitial
	live := k.clock.Now()
	for {
		renewed := false
		err := RenewPodLease(ctx, PodRenewConfig{
			Broker: k.broker, Session: enrollment, EnrollmentID: enrollment.EnrollmentID,
			TokenFile: k.cfg.TokenFile, TokenSetting: keeperTokenSetting, Model: k.model, Clock: k.clock,
			Retrying: func(failed PodRenewal) {
				k.log.WarnContext(ctx, "cipherclient: the pod's enrollment was not renewed", "enrollment", enrollment.EnrollmentID, "error", failed.Err, "retry_in", failed.Wait)
			},
			Renewed: func(leaseEnds time.Time) {
				renewed = true
				k.renewedTo(leaseEnds)
				k.log.InfoContext(ctx, "cipherclient: the pod's enrollment was renewed", "enrollment", enrollment.EnrollmentID, "lease_expires_at", leaseWords(leaseEnds))
			},
		})
		var refused *PodRenewalRefused
		if !errors.As(err, &refused) || !refused.Answer.NotLive {
			k.finish(err)
			return
		}
		k.dropLease()
		var wait time.Duration
		if renewed && k.clock.Now().Sub(live) >= k.model.BackoffMax {
			backoff = k.model.BackoffInitial
		} else {
			wait, backoff = backoff, k.model.NextBackoff(backoff)
		}
		k.log.WarnContext(ctx, "cipherclient: the broker holds the pod's enrollment no longer, so the pod enrols again", "enrollment", enrollment.EnrollmentID, "error", err, "retry_in", wait)
		if wait > 0 && k.clock.Sleep(ctx, wait) != nil {
			k.finish(nil)
			return
		}
		next, ok := k.enrolAgain(ctx, enrollment.Key, &backoff)
		if !ok {
			k.finish(nil)
			return
		}
		k.setEnrollment(next)
		k.log.InfoContext(ctx, "cipherclient: the pod enrolled again", "enrollment", next.EnrollmentID, "ended_enrollment", enrollment.EnrollmentID, "lease_expires_at", leaseWords(next.LeaseEnds))
		enrollment, live = next, k.clock.Now()
	}
}

// enrolAgain enrols key until an enrolment succeeds, false once ctx ends. A failed enrolment
// waits backoff, which then doubles. A refusal because another key's enrollment of the pod is
// live (409 ALREADY_ENROLLED) waits PodLostKeyPoll instead and leaves backoff as it is, as
// agent-secrets enroll --pod waits for a lost key: that refusal lasts until the other
// enrollment's lease ends, and each try logs the pod in again. The keeper asks with no end,
// where enroll --pod stops after PodLostKeyWait, since it holds no lease meanwhile and Lease says
// so, and it takes the pod's enrollment back once the other lease ends.
func (k *PodKeeper) enrolAgain(ctx context.Context, key *ecdsa.PrivateKey, backoff *time.Duration) (PodEnrollment, bool) {
	for {
		enrollment, err := k.enrol(ctx, key)
		if err == nil {
			return enrollment, true
		}
		if ctx.Err() != nil {
			return PodEnrollment{}, false
		}
		wait := *backoff
		if podSlotHeld(k.broker.Answer, err) {
			wait = PodLostKeyPoll
		} else {
			*backoff = k.model.NextBackoff(*backoff)
		}
		k.log.WarnContext(ctx, "cipherclient: the pod's enrolment failed", "error", err, "retry_in", wait)
		if k.clock.Sleep(ctx, wait) != nil {
			return PodEnrollment{}, false
		}
	}
}

// enrol enrols the pod under Dir's lock. key is the key the keeper holds: an enrolment after
// ENROLLMENT_NOT_LIVE enrols it again, whatever key.pem holds by then and also when key.pem is
// gone. Start gives nil, which enrols the key in Dir or one it makes there.
func (k *PodKeeper) enrol(ctx context.Context, key *ecdsa.PrivateKey) (PodEnrollment, error) {
	if err := os.MkdirAll(k.cfg.Dir, 0o700); err != nil {
		return PodEnrollment{}, fmt.Errorf("make %s: %w", keeperDirNamed, redact.File(err))
	}
	unlock, err := LockPodFileContext(ctx, k.clock, filepath.Join(k.cfg.Dir, PodLockFile), keeperDirNamed, func() {
		k.log.InfoContext(ctx, "cipherclient: another enrolment holds the enrollment lock of the pod's directory, so this one waits for it", "longest", PodLostKeyWait)
	})
	if err != nil {
		return PodEnrollment{}, err
	}
	defer unlock()
	return EnrolPod(ctx, PodEnrolConfig{
		Broker: k.broker, Address: k.cfg.Broker, Service: k.cfg.Service, TokenFile: k.cfg.TokenFile, Dir: k.cfg.Dir,
		Projects: k.cfg.Projects, Clock: k.clock, Words: keeperWords{}, Key: key,
		Report: func(line string) { k.log.WarnContext(ctx, line) },
	})
}

// leaseWords is a lease end as the keeper's lines give it.
func leaseWords(ends time.Time) string { return ends.UTC().Format(time.RFC3339) }

// setEnrollment has the keeper name enrollment, and hold its lease.
func (k *PodKeeper) setEnrollment(enrollment PodEnrollment) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.enrollmentID = enrollment.EnrollmentID
	k.leaseID, k.leaseEnds = enrollment.EnrollmentID, enrollment.LeaseEnds
	k.key = enrollment.Key
}

// renewedTo moves the lease's end to the end a renewal named, where it named one.
func (k *PodKeeper) renewedTo(ends time.Time) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if !ends.IsZero() {
		k.leaseEnds = ends
	}
}

func (k *PodKeeper) dropLease() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.leaseID, k.leaseEnds = "", time.Time{}
}

func (k *PodKeeper) finish(err error) {
	k.mu.Lock()
	k.err = err
	k.leaseID, k.leaseEnds = "", time.Time{}
	k.mu.Unlock()
	close(k.done)
}

// keeperWords words a keeper's lines, which name its settings.
type keeperWords struct{}

func (keeperWords) Line(text string) string { return "cipherclient: pod enrolment: " + text }

func (keeperWords) TokenFile() string { return keeperTokenSetting }

func (keeperWords) Dir() string { return keeperDirNamed }

func (w keeperWords) Failed(step PodStep, identity PodIdentity, err error) string {
	return w.Line(fmt.Sprintf("this pod (%s) could not %s: %v", identity, step, err))
}

func (w keeperWords) KeyWait(wait PodKeyWait) string {
	return w.Line(fmt.Sprintf("this pod (%s) holds a key in %s made at %s, and the broker refuses to enrol it while an enrollment of another key for this pod is live (%v), so it asks again every %s until that enrollment's lease ends, up to %s, %s after the key was made",
		wait.Identity, keeperDirNamed, wait.Made.UTC().Format(time.RFC3339), wait.Held, wait.Poll, wait.Deadline.UTC().Format(time.RFC3339), wait.Wait))
}

func (w keeperWords) KeyWaitEnded(wait PodKeyWait) string {
	return w.Line(fmt.Sprintf("this pod (%s) could not enrol: an enrollment of another key for this pod stayed live through every ask up to %s, %s after the key in %s was made (%v), so something still renews that enrollment or a broker outage holds its lease",
		wait.Identity, wait.Deadline.UTC().Format(time.RFC3339), wait.Wait, keeperDirNamed, wait.Held))
}

// podHTTPBroker is the broker of a pod's enrolment over this package's broker calls.
type podHTTPBroker struct {
	http   *http.Client
	broker cipheraddr.Address
}

func (s *AccountSession) podBroker() *podHTTPBroker {
	return &podHTTPBroker{http: s.http, broker: s.cfg.Broker}
}

// TokenLogin reads expires_at, with which an enrolment logs in again before the credential ends.
func (b *podHTTPBroker) TokenLogin(ctx context.Context, token, request string) (string, time.Time, error) {
	credential, expiresAt, err := b.login(ctx, token, request)
	if err != nil {
		return "", time.Time{}, err
	}
	var ends time.Time
	if len(expiresAt) > 0 && json.Unmarshal(expiresAt, &ends) != nil {
		return "", time.Time{}, errors.New("the broker named a launcher credential whose expires_at is no RFC 3339 time")
	}
	return credential, ends, nil
}

// login logs the pod in with its projected token, and answers the credential and its expires_at
// unread: a pod's account session uses the credential alone, and a value it never reads must not
// refuse its registration.
func (b *podHTTPBroker) login(ctx context.Context, token, request string) (string, json.RawMessage, error) {
	body, err := json.Marshal(map[string]string{"token": token, "request": request})
	if err != nil {
		return "", nil, err
	}
	_, raw, err := brokerCall(ctx, b.http, b.broker, http.MethodPost, "/v1/launcher-credentials/token", body, nil)
	if err != nil {
		return "", nil, fmt.Errorf("log in the pod: %w", err)
	}
	var login struct {
		CredentialID string          `json:"credential_id"`
		ExpiresAt    json.RawMessage `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &login); err != nil || login.CredentialID == "" {
		return "", nil, errors.New("the broker took the projected token and named no launcher credential")
	}
	return login.CredentialID, login.ExpiresAt, nil
}

func (b *podHTTPBroker) CreatePodEnrollment(ctx context.Context, launcher ProofSigner, runtimeID, thumbprint, podToken string, projects []string) (string, bool, time.Time, error) {
	body, err := PodEnrollmentBody(runtimeID, thumbprint, podToken, projects)
	if err != nil {
		return "", false, time.Time{}, err
	}
	status, raw, err := brokerCall(ctx, b.http, b.broker, http.MethodPost, "/v1/enrollments", body, launcher.Sign)
	if err != nil {
		return "", false, time.Time{}, fmt.Errorf("enrol the pod: %w", err)
	}
	var enrolled struct {
		EnrollmentID   string          `json:"enrollment_id"`
		LeaseExpiresAt json.RawMessage `json:"lease_expires_at"`
	}
	if err := json.Unmarshal(raw, &enrolled); err != nil || enrolled.EnrollmentID == "" || url.PathEscape(enrolled.EnrollmentID) != enrolled.EnrollmentID {
		return "", false, time.Time{}, errors.New("the broker enrolled the pod and named no usable enrollment")
	}
	// The lease end only words the keeper's line, and the renewal that follows reads the lease
	// again, so an answer without a readable one still enrols the pod.
	var leaseEnds time.Time
	if json.Unmarshal(enrolled.LeaseExpiresAt, &leaseEnds) != nil {
		leaseEnds = time.Time{}
	}
	return enrolled.EnrollmentID, status == http.StatusOK, leaseEnds, nil
}

func (b *podHTTPBroker) RenewPodEnrollment(ctx context.Context, session ProofSigner, enrollmentID, podToken string) (time.Time, error) {
	if enrollmentID == "" || url.PathEscape(enrollmentID) != enrollmentID {
		return time.Time{}, errors.New("the enrollment id is none a call's path can carry")
	}
	var body []byte
	if podToken != "" {
		var err error
		if body, err = json.Marshal(map[string]string{"pod_token": podToken}); err != nil {
			return time.Time{}, err
		}
	}
	_, raw, err := brokerCall(ctx, b.http, b.broker, http.MethodPost, "/v1/enrollments/"+enrollmentID+"/renew", body, session.Sign)
	if err != nil {
		return time.Time{}, fmt.Errorf("renew the pod's enrollment: %w", err)
	}
	var renewed struct {
		LeaseExpiresAt time.Time `json:"lease_expires_at"`
	}
	if err := json.Unmarshal(raw, &renewed); err != nil {
		return time.Time{}, errors.New("the broker's renewal is not JSON")
	}
	return renewed.LeaseExpiresAt, nil
}

func (b *podHTTPBroker) Answer(err error) (BrokerAnswer, bool) {
	var refusal *SessionRefusal
	if !errors.As(err, &refusal) {
		return BrokerAnswer{}, false
	}
	ended := notLive(err)
	return BrokerAnswer{
		Status: refusal.Status, Code: refusal.Code, RetryAfter: refusal.retryAfter,
		NotLive: ended, Final: ended || refusal.Code == "POD_TOKEN_REQUIRED",
	}, true
}
