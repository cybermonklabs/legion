package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/redact"
)

// The files a pod's enrolment keeps in its directory. agent-secrets enroll --pod, agent-secrets
// renew and a PodKeeper read and write the same ones, so a program that reads the key and the
// enrollment id reads them alike whichever of them wrote them.
const (
	PodKeyFile             = "key.pem"
	PodEnrollmentFile      = "enrollment"
	PodEnrollmentErrorFile = "enrollment.error"
	PodKeyWaitFile         = "enrollment.wait"
	PodLockFile            = "enroll.lock"
)

// PodPersonService is the service a pod logs in as when it names none: a person's pod.
const PodPersonService = "person"

const (
	// PodOutageBudget is how long an enrolment waits out the waits a broker asks for.
	PodOutageBudget = 2 * time.Minute
	// PodLostKeyPoll and PodLostKeyWait are how often and how long an enrolment asks again while
	// the broker holds a live enrollment of another key for the pod, as when a restart emptied the
	// directory and lost that key.
	PodLostKeyPoll = time.Minute
	PodLostKeyWait = time.Hour
	podLoginMargin = 2 * time.Minute
)

// ProofSigner signs a call's proof.
type ProofSigner interface {
	Sign(method, url string) (string, error)
}

// BrokerAnswer is what an enrolment reads of a broker's refusal.
type BrokerAnswer struct {
	Status     int
	Code       string
	RetryAfter time.Duration
	// NotLive is a renewal of an enrollment the broker holds no longer.
	NotLive bool
	// Final is a renewal the broker refuses for good, NotLive among them.
	Final bool
}

// PodBroker is the broker a pod enrols at, and how the errors of its calls read. The CLI gives
// its own client, so each line words the broker as its other commands do; a PodKeeper gives one
// on this package's calls.
type PodBroker interface {
	TokenLogin(ctx context.Context, token, request string) (credentialID string, ends time.Time, err error)
	// CreatePodEnrollment's leaseEnds is zero where the client reads no lease end of the answer.
	CreatePodEnrollment(ctx context.Context, launcher ProofSigner, runtimeID, thumbprint, podToken string, projects []string) (enrollmentID string, alreadyLive bool, leaseEnds time.Time, err error)
	RenewPodEnrollment(ctx context.Context, session ProofSigner, enrollmentID, podToken string) (leaseEnds time.Time, err error)
	// Answer is the broker's answer that err carries, false where it carries none.
	Answer(err error) (BrokerAnswer, bool)
}

// PodClock is the clock an enrolment reads and waits on.
type PodClock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// PodStep is what an enrolment tried when it failed, in the words of its lines.
type PodStep string

const (
	PodStepLogIn PodStep = "log in"
	PodStepEnrol PodStep = "enrol"
	PodStepRenew PodStep = "renew the lease of the enrollment it already holds"
)

// PodIdentity is the account and pod a projected token names.
type PodIdentity struct {
	Subject string
	PodUID  string
}

func (p PodIdentity) String() string {
	return fmt.Sprintf("account %s, pod uid %s", p.Subject, p.PodUID)
}

// PodKeyWait is the wait for the end of a live enrollment of another key for the pod.
type PodKeyWait struct {
	Identity PodIdentity
	Made     time.Time
	Deadline time.Time
	// Held is the broker's refusal to enrol the key while that enrollment is live.
	Held error
	Poll time.Duration
	Wait time.Duration
}

// PodWords words the lines of an enrolment, which name the settings of the program that runs
// it.
type PodWords interface {
	// Line is text as one of the program's lines.
	Line(text string) string
	// TokenFile names the setting that names the token file, and Dir the directory.
	TokenFile() string
	Dir() string
	// Failed is the line for err, which ended the enrolment at step.
	Failed(step PodStep, identity PodIdentity, err error) string
	// KeyWait is the line for the start of a wait, and KeyWaitEnded the line for its end, which
	// ends the enrolment.
	KeyWait(wait PodKeyWait) string
	KeyWaitEnded(wait PodKeyWait) string
}

// PodEnrolConfig is one enrolment of a pod.
type PodEnrolConfig struct {
	Broker    PodBroker
	Address   cipheraddr.Address
	Service   string
	TokenFile string
	Dir       string
	// Projects are sent as given; the key's wait records them sorted.
	Projects []string
	Clock    PodClock
	Words    PodWords
	// Report takes each line, as the lines go to stderr under the CLI.
	Report func(line string)
	// Key is the key to enrol, which the enrolment writes to key.pem where that file is missing
	// or holds another key once the enrollment is made; nil enrols the key in Dir, or one it
	// makes there. Key waits out no live enrollment of another key: the broker's refusal ends
	// the enrolment.
	Key *ecdsa.PrivateKey
}

// PodEnrollment is an enrollment of the pod and the key it signs with.
type PodEnrollment struct {
	EnrollmentID string
	Key          *ecdsa.PrivateKey
	// LeaseEnds is when the broker's answer said the lease ends, zero where the broker's client
	// reads none. Enrolled is an enrollment the enrolment made, not one of the key's it found
	// live.
	LeaseEnds time.Time
	Enrolled  bool
}

// Sign signs a call of the enrollment.
func (e PodEnrollment) Sign(method, url string) (string, error) {
	return proof.Sign(e.Key, e.EnrollmentID, method, url, time.Now())
}

// PodEnrolError is the failure that ended an enrolment, and the line it reported.
type PodEnrolError struct {
	Line string
	Err  error
}

func (e *PodEnrolError) Error() string { return e.Line }

func (e *PodEnrolError) Unwrap() error { return e.Err }

// PodOutage is a wait the broker asked for that runs past the enrolment's bound.
type PodOutage struct {
	Answer     error
	RetryAfter time.Duration
	Tried      time.Duration
	Bound      time.Duration
}

func (e *PodOutage) Error() string {
	return fmt.Sprintf("%v; tried for %s, and the wait of %s the broker asked for runs past the %s an enrolment waits out an outage for",
		e.Answer, e.Tried.Round(time.Second), e.RetryAfter, e.Bound)
}

func (e *PodOutage) Unwrap() error { return e.Answer }

// PodEnrollmentBody is the body of a pod's enrollment call.
func PodEnrollmentBody(runtimeID, thumbprint, podToken string, projects []string) ([]byte, error) {
	return json.Marshal(struct {
		Kind       string   `json:"kind"`
		RuntimeID  string   `json:"runtime_id"`
		Thumbprint string   `json:"thumbprint"`
		PodToken   string   `json:"pod_token"`
		Projects   []string `json:"projects,omitempty"`
	}{Kind: "pod", RuntimeID: runtimeID, Thumbprint: thumbprint, PodToken: podToken, Projects: projects})
}

// ReadPodToken reads the projected token in path, which the setting named names.
func ReadPodToken(path, named string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read the file %s names: %w", named, redact.File(err))
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("the token file %s names is empty", named)
	}
	return token, nil
}

func podClaims(token, named string) (PodIdentity, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return PodIdentity{}, fmt.Errorf("the projected service-account token in the file %s names is not a JWT", named)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return PodIdentity{}, fmt.Errorf("the claims of the projected token in the file %s names are not base64url", named)
	}
	var claims struct {
		Subject    string `json:"sub"`
		Kubernetes struct {
			Pod struct {
				UID string `json:"uid"`
			} `json:"pod"`
		} `json:"kubernetes.io"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return PodIdentity{}, fmt.Errorf("the claims of the projected token in the file %s names are not JSON", named)
	}
	id := PodIdentity{Subject: claims.Subject, PodUID: claims.Kubernetes.Pod.UID}
	if id.PodUID == "" {
		return PodIdentity{}, errors.New("the projected token is bound to no pod (it names no kubernetes.io.pod.uid), so it enrolls nothing: a pod must present the token its own projection mounts, not one `kubectl create token` minted")
	}
	if id.Subject == "" {
		return PodIdentity{}, errors.New("the projected token names no subject (sub), so it names no ServiceAccount to log in as")
	}
	return id, nil
}

type podLauncherSigner struct {
	key          *ecdsa.PrivateKey
	credentialID string
}

func (s *podLauncherSigner) Sign(method, url string) (string, error) {
	return proof.SignLauncher(s.key, s.credentialID, method, url, time.Now())
}

type podEnrolment struct {
	PodEnrolConfig
	ctx            context.Context
	keys           PodKeyDir
	outages        *podOutages
	identity       PodIdentity
	token          string
	launcherKey    *ecdsa.PrivateKey
	launcher       *podLauncherSigner
	credentialEnds time.Time
	step           PodStep
	deadline       time.Time
	bounded        bool
	waiting        bool
	asked          []string
}

// podStop is a failure whose line says all of it.
type podStop struct{ line string }

func (e *podStop) Error() string { return e.line }

// EnrolPod enrols the pod with cfg.Key, the key in the directory, or a key it makes there, and
// writes the enrollment's id to the directory. A key whose enrollment is live stays enrolled: its
// lease is renewed and its id written again. It answers the enrollment; a failure is a
// PodEnrolError whose line it reported, or ctx's error.
func EnrolPod(ctx context.Context, cfg PodEnrolConfig) (PodEnrollment, error) {
	clk := cfg.Clock
	started := clk.Now()
	r := &podEnrolment{PodEnrolConfig: cfg, ctx: ctx, keys: PodKeyDir{Path: cfg.Dir, Named: cfg.Words.Dir()},
		asked:   slices.Sorted(slices.Values(cfg.Projects)),
		outages: &podOutages{ctx: ctx, clock: clk, answer: cfg.Broker.Answer, started: started, end: started.Add(PodOutageBudget)}}
	if err := r.readToken(); err != nil {
		return PodEnrollment{}, r.stop(err)
	}
	identity, err := podClaims(r.token, r.Words.TokenFile())
	if err != nil {
		return PodEnrollment{}, r.stop(r.stopLine(err))
	}
	r.identity = identity
	if r.launcherKey, err = proof.NewKey(); err != nil {
		return PodEnrollment{}, r.stop(r.stopLine(fmt.Errorf("generate the login key: %w", err)))
	}
	var key *ecdsa.PrivateKey
	var thumbprint string
	var made time.Time
	if cfg.Key != nil {
		key = cfg.Key
		if thumbprint, err = proof.Thumbprint(&key.PublicKey); err != nil {
			return PodEnrollment{}, r.stop(r.stopLine(fmt.Errorf("thumbprint: %w", err)))
		}
	} else if key, thumbprint, made, err = r.keys.Load(r.asked, clk.Now()); err != nil {
		return PodEnrollment{}, r.stop(r.stopLine(err))
	}
	r.bind(made)
	if err := r.outages.call(r.logIn); err != nil {
		return PodEnrollment{}, r.stop(err)
	}
	if key == nil {
		made = clk.Now()
		if key, thumbprint, err = r.keys.Make(made, r.asked); err != nil {
			return PodEnrollment{}, r.stop(r.stopLine(err))
		}
		r.bind(made)
	}
	for {
		var enrollmentID string
		var alreadyLive bool
		var leaseEnds time.Time
		err := r.ask(PodStepEnrol, true, func(ctx context.Context) (err error) {
			enrollmentID, alreadyLive, leaseEnds, err = r.Broker.CreatePodEnrollment(ctx, r.launcher, r.identity.PodUID, thumbprint, r.token, r.Projects)
			return err
		})
		if !r.slotHeld(err) || made.IsZero() {
			if err != nil {
				return PodEnrollment{}, r.stop(err)
			}
			return r.keep(PodEnrollment{EnrollmentID: enrollmentID, Key: key, LeaseEnds: leaseEnds, Enrolled: !alreadyLive})
		}
		wait := PodKeyWait{Identity: r.identity, Made: made, Deadline: r.deadline, Held: err, Poll: PodLostKeyPoll, Wait: PodLostKeyWait}
		if !clk.Now().Add(PodLostKeyPoll).Before(r.deadline) {
			return PodEnrollment{}, r.stop(&podStop{r.Words.KeyWaitEnded(wait)})
		}
		if !r.waiting {
			r.waiting = true
			r.outages.end = r.deadline
			r.refuse(r.Words.KeyWait(wait))
		}
		select {
		case <-ctx.Done():
			return PodEnrollment{}, ctx.Err()
		case <-clk.After(PodLostKeyPoll):
		}
	}
}

func (r *podEnrolment) ask(step PodStep, asLauncher bool, call func(context.Context) error) error {
	return r.outages.call(func() error {
		if err := r.readToken(); err != nil {
			return err
		}
		loggedIn := false
		if asLauncher && r.loginDue() {
			if err := r.logIn(); err != nil {
				return err
			}
			loggedIn = true
		}
		r.step = step
		err := r.within(call)
		if !asLauncher || loggedIn || !r.launcherRefused(err) {
			return err
		}
		if err := r.logIn(); err != nil {
			return err
		}
		r.step = step
		return r.within(call)
	})
}

func (r *podEnrolment) logIn() error {
	r.step = PodStepLogIn
	if err := r.readToken(); err != nil {
		return err
	}
	request, err := record.Sign(r.launcherKey, r.Address.Raw(), []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: r.identity.PodUID, Service: r.Service},
	}, "", "", nil, time.Now())
	if err != nil {
		return r.stopLine(fmt.Errorf("sign the login request: %w", err))
	}
	return r.within(func(ctx context.Context) error {
		id, ends, err := r.Broker.TokenLogin(ctx, r.token, request)
		if err != nil {
			return err
		}
		r.launcher, r.credentialEnds = &podLauncherSigner{key: r.launcherKey, credentialID: id}, ends
		return nil
	})
}

func (r *podEnrolment) loginDue() bool {
	return r.launcher == nil || !r.credentialEnds.IsZero() && !r.Clock.Now().Add(podLoginMargin).Before(r.credentialEnds)
}

func (r *podEnrolment) bind(made time.Time) {
	if made.IsZero() {
		return
	}
	r.deadline = made.Add(PodLostKeyWait)
	if !r.Clock.Now().Before(r.deadline) {
		return
	}
	r.bounded = true
	if r.deadline.Before(r.outages.end) {
		r.outages.end = r.deadline
	}
}

func (r *podEnrolment) within(call func(context.Context) error) error {
	if !r.bounded {
		return call(r.ctx)
	}
	ctx, cancel := context.WithTimeout(r.ctx, r.deadline.Sub(r.Clock.Now()))
	defer cancel()
	return call(ctx)
}

func (r *podEnrolment) readToken() error {
	token, err := ReadPodToken(r.TokenFile, r.Words.TokenFile())
	if err != nil {
		return r.stopLine(err)
	}
	r.token = token
	return nil
}

func (r *podEnrolment) keep(enrollment PodEnrollment) (PodEnrollment, error) {
	if !enrollment.Enrolled {
		if err := r.ask(PodStepRenew, false, func(ctx context.Context) error {
			// A renewal that names no lease end keeps the end the enrolment named, as the keeper's
			// renewals do.
			ends, err := r.Broker.RenewPodEnrollment(ctx, enrollment, enrollment.EnrollmentID, r.token)
			if err == nil && !ends.IsZero() {
				enrollment.LeaseEnds = ends
			}
			return err
		}); err != nil {
			return PodEnrollment{}, r.stop(err)
		}
	}
	if r.Key != nil {
		if err := r.keys.Restore(enrollment.Key); err != nil {
			return PodEnrollment{}, r.stop(r.stopLine(err))
		}
	}
	if err := WriteFileAtomic(filepath.Join(r.Dir, PodEnrollmentFile), []byte(enrollment.EnrollmentID+"\n")); err != nil {
		return PodEnrollment{}, r.stop(&podStop{r.Words.Line(fmt.Sprintf("write %s in %s: %v", PodEnrollmentFile, r.keys.Named, redact.File(err)))})
	}
	for _, file := range []struct{ name, what string }{
		{PodEnrollmentErrorFile, "the earlier refusal in " + PodEnrollmentErrorFile},
		{PodKeyWaitFile, "the record of the key's wait in " + PodKeyWaitFile},
	} {
		if err := os.Remove(filepath.Join(r.Dir, file.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			r.report(r.Words.Line(fmt.Sprintf("remove %s in %s: %v", file.what, r.keys.Named, redact.File(err))))
		}
	}
	return enrollment, nil
}

func (r *podEnrolment) stopLine(err error) *podStop {
	return &podStop{r.Words.Line(err.Error())}
}

// stop reports the line for err, which ends the enrolment.
func (r *podEnrolment) stop(err error) error {
	var stop *podStop
	var line string
	if errors.As(err, &stop) {
		line = stop.line
	} else {
		line = r.Words.Failed(r.step, r.identity, err)
	}
	r.refuse(line)
	return &PodEnrolError{Line: line, Err: err}
}

// refuse reports line, and records it in the directory beside a key, where the commands that
// sign with that key read why it has no enrollment. An enrolment of a key held in memory records
// it only beside that key: a key.pem that holds another key is another enrolment's, whose
// readers would take the refusal for theirs.
func (r *podEnrolment) refuse(line string) {
	r.report(line)
	path := filepath.Join(r.Dir, PodKeyFile)
	if !podFileExists(path) {
		return
	}
	if r.Key != nil {
		if held, err := LoadPEMKey(path, r.keys.keyFile()); err != nil || !held.Equal(r.Key) {
			return
		}
	}
	if err := WriteFileAtomic(filepath.Join(r.Dir, PodEnrollmentErrorFile), []byte(line+"\n")); err != nil {
		r.report(r.Words.Line(fmt.Sprintf("record that refusal in %s in %s: %v", PodEnrollmentErrorFile, r.keys.Named, redact.File(err))))
	}
}

func (r *podEnrolment) report(line string) {
	if r.Report != nil {
		r.Report(line)
	}
}

func (r *podEnrolment) slotHeld(err error) bool {
	return podSlotHeld(r.Broker.Answer, err)
}

// podSlotHeld says that err is the broker's 409 ALREADY_ENROLLED: an enrollment of another key
// of the pod is live, and the broker enrols no other key for the pod until that lease ends.
func podSlotHeld(answer func(error) (BrokerAnswer, bool), err error) bool {
	a, ok := answer(err)
	return ok && a.Status == http.StatusConflict && a.Code == "ALREADY_ENROLLED"
}

func (r *podEnrolment) launcherRefused(err error) bool {
	answer, ok := r.Broker.Answer(err)
	return ok && answer.Status == http.StatusUnauthorized && answer.Code == "LAUNCHER_INVALID"
}

type podOutages struct {
	ctx     context.Context
	clock   PodClock
	answer  func(error) (BrokerAnswer, bool)
	started time.Time
	end     time.Time
}

// call makes attempt again after each wait the broker asks for, while the wait ends before the
// bound.
func (o *podOutages) call(attempt func() error) error {
	for {
		err := attempt()
		answer, ok := o.answer(err)
		if !ok || answer.RetryAfter <= 0 {
			return err
		}
		now := o.clock.Now()
		if !now.Add(answer.RetryAfter).Before(o.end) {
			return &PodOutage{Answer: err, RetryAfter: answer.RetryAfter, Tried: now.Sub(o.started), Bound: o.end.Sub(o.started)}
		}
		select {
		case <-o.ctx.Done():
			return o.ctx.Err()
		case <-o.clock.After(answer.RetryAfter):
		}
	}
}
