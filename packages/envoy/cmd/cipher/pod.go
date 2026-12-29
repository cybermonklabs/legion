package main

import (
	"context"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
)

const defaultPodTokenFile = "/var/run/legion/agent-secrets-token/token"

type podIdentity struct {
	Subject string
	PodUID  string
}

func (p podIdentity) runtimeID() string { return p.PodUID }

func (p podIdentity) String() string {
	return fmt.Sprintf("account %s, pod uid %s", p.Subject, p.PodUID)
}

func podClaims(token string) (podIdentity, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return podIdentity{}, errors.New("the projected service-account token in the file --pod-token-file names is not a JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return podIdentity{}, errors.New("the claims of the projected token in the file --pod-token-file names are not base64url")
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
		return podIdentity{}, errors.New("the claims of the projected token in the file --pod-token-file names are not JSON")
	}
	id := podIdentity{Subject: claims.Subject, PodUID: claims.Kubernetes.Pod.UID}
	if id.PodUID == "" {
		return podIdentity{}, errors.New("the projected token is bound to no pod (it names no kubernetes.io.pod.uid), so it enrolls nothing: a pod must present the token its own projection mounts, not one `kubectl create token` minted")
	}
	if id.Subject == "" {
		return podIdentity{}, errors.New("the projected token names no subject (sub), so it names no ServiceAccount to log in as")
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

func (c *client) CreatePodEnrollment(ctx context.Context, signer proofSigner, runtimeID, thumbprint, podToken string, projects []string) (enrollmentID string, alreadyLive bool, err error) {
	body, err := json.Marshal(struct {
		Kind       string   `json:"kind"`
		RuntimeID  string   `json:"runtime_id"`
		Thumbprint string   `json:"thumbprint"`
		PodToken   string   `json:"pod_token"`
		Projects   []string `json:"projects,omitempty"`
	}{Kind: "pod", RuntimeID: runtimeID, Thumbprint: thumbprint, PodToken: podToken, Projects: projects})
	if err != nil {
		return "", false, err
	}
	status, raw, err := c.doProofStatus(ctx, signer, http.MethodPost, "/v1/enrollments", body)
	if err != nil {
		return "", false, err
	}
	var result struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	if err := c.decode(raw, &result, "decode enrollment response"); err != nil {
		return "", false, err
	}
	if result.EnrollmentID == "" {
		return "", false, errors.New("the broker's enrollment answered no enrollment_id")
	}
	return result.EnrollmentID, status == http.StatusOK, nil
}

const personLoginService = "person"

func cmdEnrollPod(service, tokenFile, out string, projects podProjects, stdout, stderr io.Writer) int {
	const prefix = "agent-secrets enroll"
	base := brokerBaseURL()
	if service == "" {
		service = personLoginService
	}
	for _, missing := range []struct {
		absent bool
		say    string
	}{
		{tokenFile == "", "--pod-token-file is required: it names the pod's projected service-account token file"},
		{out == "", "--out (or AGENT_SECRETS_KEY_DIR) is required"},
		{base.Empty(), brokerURLVar + " is required: it names the secrets broker this pod enrolls at"},
	} {
		if missing.absent {
			fmt.Fprintf(stderr, "%s --pod: %s\n", prefix, missing.say)
			return exitUsageError
		}
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		fmt.Fprintf(stderr, "%s --pod: make %s: %v\n", prefix, outDir, redact.File(err))
		return 1
	}
	unlock, err := lockEnrollDir(filepath.Join(out, enrollLockFile), func() {
		fmt.Fprintf(stderr, "%s --pod: another enroll --pod holds the enrollment lock in %s, as one does while it waits up to %s for a lost key's lease to end, so this run waits until that run ends\n", prefix, outDir, lostKeyWait)
	})
	if err != nil {
		if errors.Is(err, errNoEnrollLock) {
			fmt.Fprintf(stderr, "%s --pod: %v\n", prefix, err)
			return exitUsageError
		}
		fmt.Fprintf(stderr, "%s --pod: %v\n", prefix, err)
		return 1
	}
	defer unlock()
	return enrolPod(context.Background(), clock.Real(), service, tokenFile, out, projects, base, prefix, stdout, stderr)
}

const (
	lostKeyPoll = time.Minute
	lostKeyWait = time.Hour
	loginMargin = 2 * time.Minute
)

const (
	stepLogIn = "log in"
	stepEnrol = "enrol"
	stepRenew = "renew the lease of the enrollment it already holds"
)

type podEnrolment struct {
	ctx            context.Context
	clk            podClock
	c              *client
	base           cipheraddr.Address
	service        string
	tokenFile      string
	out            string
	projects       podProjects
	prefix         string
	stdout         io.Writer
	stderr         io.Writer
	outages        *podOutages
	identity       podIdentity
	token          string
	launcherKey    *ecdsa.PrivateKey
	launcher       *podLauncherSigner
	credentialEnds time.Time
	step           string
	deadline       time.Time
	bounded        bool
	waiting        bool
	asked          []string
}

type podStop struct{ line string }

func (e *podStop) Error() string { return e.line }

func enrolPod(ctx context.Context, clk podClock, service, tokenFile, out string, projects podProjects, base cipheraddr.Address, prefix string, stdout, stderr io.Writer) int {
	started := clk.Now()
	r := &podEnrolment{ctx: ctx, clk: clk, c: newClient(base), base: base, service: service, tokenFile: tokenFile, out: out,
		projects: projects, prefix: prefix, stdout: stdout, stderr: stderr, asked: slices.Sorted(slices.Values(projects.keys)),
		outages: &podOutages{ctx: ctx, clock: clk, started: started, end: started.Add(podOutageBudget)}}
	if err := r.readToken(); err != nil {
		return stopPod(r, err)
	}
	identity, err := podClaims(r.token)
	if err != nil {
		return stopPod(r, r.stopLine(err))
	}
	r.identity = identity
	if r.launcherKey, err = proof.NewKey(); err != nil {
		return stopPod(r, &podStop{fmt.Sprintf("%s --pod: generate the login key: %v", prefix, err)})
	}
	key, thumbprint, made, err := loadPodKey(out, r.asked, clk.Now())
	if err != nil {
		return stopPod(r, r.stopLine(err))
	}
	r.bind(made)
	if err := r.outages.call(r.logIn); err != nil {
		return stopPod(r, err)
	}
	if key == nil {
		made = clk.Now()
		if key, thumbprint, err = makePodKey(out, made, r.asked); err != nil {
			return stopPod(r, r.stopLine(err))
		}
		r.bind(made)
	}
	for {
		var enrollmentID string
		var alreadyLive bool
		err := r.ask(stepEnrol, true, func(ctx context.Context) (err error) {
			enrollmentID, alreadyLive, err = r.c.CreatePodEnrollment(ctx, r.launcher, r.identity.runtimeID(), thumbprint, r.token, r.projects.keys)
			return err
		})
		held := slotHeld(err)
		if held == nil || made.IsZero() {
			if err != nil {
				return stopPod(r, err)
			}
			return keepPod(r, key, enrollmentID, alreadyLive)
		}
		if !clk.Now().Add(lostKeyPoll).Before(r.deadline) {
			return stopPod(r, &podStop{fmt.Sprintf("%s --pod: this pod (%s) could not enrol: an enrollment of another key for this pod stayed live through every ask up to %s, %s after enroll --pod made the key in %s (%s), so something still renews that enrollment or a broker outage holds its lease; asked %s",
				prefix, identity, r.deadline.UTC().Format(time.RFC3339), lostKeyWait, outDir, refusalWords(held), brokerSource(base))})
		}
		if !r.waiting {
			r.waiting = true
			r.outages.end = r.deadline
			r.refuse(fmt.Sprintf("%s --pod: this pod (%s) holds a key in %s that enroll --pod made at %s, and the broker refuses to enrol it while an enrollment of another key for this pod is live (%s), as when a restart of the pod's VM empties that directory, so enroll --pod asks again every %s until that enrollment's lease ends, up to %s, %s after it made the key",
				prefix, identity, outDir, made.UTC().Format(time.RFC3339), refusalWords(held), lostKeyPoll, r.deadline.UTC().Format(time.RFC3339), lostKeyWait))
		}
		select {
		case <-ctx.Done():
			return 1
		case <-clk.After(lostKeyPoll):
		}
	}
}

func (r *podEnrolment) ask(step string, asLauncher bool, call func(context.Context) error) error {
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
		if !asLauncher || loggedIn || !launcherRefused(err) {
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
	r.step = stepLogIn
	if err := r.readToken(); err != nil {
		return err
	}
	request, err := record.Sign(r.launcherKey, r.base.Raw(), []record.AuthorizationDetail{
		{Type: "launcher_credential", Identifier: r.identity.PodUID, Service: r.service},
	}, "", "", nil, time.Now())
	if err != nil {
		return &podStop{fmt.Sprintf("%s --pod: sign the login request: %v", r.prefix, err)}
	}
	return r.within(func(ctx context.Context) error {
		id, ends, err := r.c.TokenLogin(ctx, r.token, request)
		if err != nil {
			return err
		}
		r.launcher, r.credentialEnds = &podLauncherSigner{key: r.launcherKey, credentialID: id}, ends
		return nil
	})
}

func (r *podEnrolment) loginDue() bool {
	return r.launcher == nil || !r.credentialEnds.IsZero() && !r.clk.Now().Add(loginMargin).Before(r.credentialEnds)
}

func (r *podEnrolment) bind(made time.Time) {
	if made.IsZero() {
		return
	}
	r.deadline = made.Add(lostKeyWait)
	if !r.clk.Now().Before(r.deadline) {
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
	ctx, cancel := context.WithTimeout(r.ctx, r.deadline.Sub(r.clk.Now()))
	defer cancel()
	return call(ctx)
}

func (r *podEnrolment) readToken() error {
	token, err := readPodToken(r.tokenFile)
	if err != nil {
		return r.stopLine(err)
	}
	r.token = token
	return nil
}

func keepPod(r *podEnrolment, key *ecdsa.PrivateKey, enrollmentID string, alreadyLive bool) int {
	if alreadyLive {
		session := &fileSigner{key: key, enrollmentID: enrollmentID}
		if err := r.ask(stepRenew, false, func(ctx context.Context) error {
			_, err := r.c.RenewEnrollment(ctx, session, enrollmentID, r.token)
			return err
		}); err != nil {
			return stopPod(r, err)
		}
	}
	if err := writeFileAtomic(filepath.Join(r.out, enrollmentFile), []byte(enrollmentID+"\n")); err != nil {
		return stopPod(r, &podStop{fmt.Sprintf("%s --pod: write %s in %s: %v", r.prefix, enrollmentFile, outDir, redact.File(err))})
	}
	for _, file := range []struct{ name, what string }{
		{enrollmentErrorFile, "the earlier refusal in " + enrollmentErrorFile},
		{lostKeyMarker, "the record of the key's wait in " + lostKeyMarker},
	} {
		if err := os.Remove(filepath.Join(r.out, file.name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(r.stderr, "%s --pod: remove %s in %s: %v\n", r.prefix, file.what, outDir, redact.File(err))
		}
	}
	fmt.Fprintf(r.stderr, "%s --pod: enrolled; keep this lease alive with: AGENT_SECRETS_KEY_DIR=%s agent-secrets renew --pod-token-file %s\n",
		r.prefix, shellword.Word(r.out), shellword.Word(r.tokenFile))
	fmt.Fprintln(r.stdout, idWords(r.base, enrollmentID))
	return 0
}

func (r *podEnrolment) refuse(line string) { recordPodRefusal(r.stderr, r.out, r.prefix, line) }

func (r *podEnrolment) stopLine(err error) *podStop {
	return &podStop{fmt.Sprintf("%s --pod: %v", r.prefix, err)}
}

func stopPod(r *podEnrolment, err error) int {
	var stop *podStop
	switch {
	case errors.As(err, &stop):
		r.refuse(stop.line)
	case r.step == stepLogIn:
		r.refuse(podRefusal(r.prefix, r.step, r.identity, r.base, err) + personLoginRefusal(r.service, err))
	case r.step == stepEnrol:
		r.refuse(podRefusal(r.prefix, r.step, r.identity, r.base, err) + r.projects.refusal(err))
	default:
		r.refuse(podRefusal(r.prefix, r.step, r.identity, r.base, err))
	}
	return 1
}

func slotHeld(err error) *apiError {
	var refused *apiError
	if !errors.As(err, &refused) || refused.Status != http.StatusConflict || refused.Code != "ALREADY_ENROLLED" {
		return nil
	}
	return refused
}

func launcherRefused(err error) bool {
	var refused *apiError
	return errors.As(err, &refused) && refused.Status == http.StatusUnauthorized && refused.Code == "LAUNCHER_INVALID"
}

func recordPodRefusal(stderr io.Writer, out, prefix, line string) {
	fmt.Fprintln(stderr, line)
	if !exists(filepath.Join(out, keyFile)) {
		return
	}
	if err := writeFileAtomic(filepath.Join(out, enrollmentErrorFile), []byte(line+"\n")); err != nil {
		fmt.Fprintf(stderr, "%s --pod: record that refusal in %s in %s: %v\n", prefix, enrollmentErrorFile, outDir, redact.File(err))
	}
}

func podRefusal(prefix, what string, identity podIdentity, base cipheraddr.Address, err error) string {
	var outage *podOutage
	if errors.As(err, &outage) {
		return fmt.Sprintf("%s --pod: this pod (%s) could not %s: %v; asked %s", prefix, identity, what, outage, brokerSource(base))
	}
	var refused *apiError
	if errors.As(err, &refused) {
		return fmt.Sprintf("%s --pod: this pod (%s) could not %s: %s; asked %s", prefix, identity, what, refusalWords(refused), brokerSource(base))
	}
	return fmt.Sprintf("%s --pod: this pod (%s) could not %s: %s", prefix, identity, what, refusalText(brokerSource(base), err))
}

const podOutageBudget = 2 * time.Minute

type podClock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

type podOutages struct {
	ctx     context.Context
	clock   podClock
	started time.Time
	end     time.Time
}

func (o *podOutages) call(attempt func() error) error {
	for {
		err := attempt()
		var refused *apiError
		if !errors.As(err, &refused) || refused.RetryAfter <= 0 {
			return err
		}
		now := o.clock.Now()
		if !now.Add(refused.RetryAfter).Before(o.end) {
			return &podOutage{answer: refused, tried: now.Sub(o.started), bound: o.end.Sub(o.started)}
		}
		select {
		case <-o.ctx.Done():
			return o.ctx.Err()
		case <-o.clock.After(refused.RetryAfter):
		}
	}
}

type podOutage struct {
	answer *apiError
	tried  time.Duration
	bound  time.Duration
}

func (e *podOutage) Error() string {
	cause := "the broker could not serve the call"
	switch {
	case e.answer.Code == issuerUnavailable:
		cause = "the broker could not check the pod's token, because its issuer's discovery document or key set could not be read"
	case e.answer.Status == http.StatusTooManyRequests:
		cause = "the broker turned the call away, as too many came from this pod, its address or its account"
	}
	return fmt.Sprintf("%s (%s); tried for %s, and the wait of %s the broker asked for runs past the %s enroll --pod waits out an outage for",
		cause, refusalWords(e.answer), e.tried.Round(time.Second), e.answer.RetryAfter, e.bound)
}

func (e *podOutage) Unwrap() error { return e.answer }

func refusalWords(refused *apiError) string {
	if refused.withheld {
		return fmt.Sprintf("HTTP %d: %s", refused.Status, refused.Message)
	}
	code := redact.OneLine(refused.Code)
	if code == "" {
		code = "UNKNOWN"
	}
	return fmt.Sprintf("HTTP %d %s: %s", refused.Status, code, refused.Message)
}

type podProjects struct {
	keys []string
	flag bool
}

// refusal is what enroll --pod adds to its line when the broker refused the list
// PROJECTS_NEED_A_PERSON, as it refuses a list from every pod but a person's. The broker's words
// are its own, which every client reads, and cannot say where this command read the list, so the
// line names the setting and says what a service's pod does with it. It never names the list.
// Any other answer adds nothing.
func (p podProjects) refusal(err error) string {
	var refused *apiError
	if !errors.As(err, &refused) || refused.Code != "PROJECTS_NEED_A_PERSON" {
		return ""
	}
	if p.flag {
		return ". The list came from --projects: only a person's pod names projects, so a service's pod enrols without --projects"
	}
	return ". The list came from " + cipherclient.ProjectsVar + ": only a person's pod names projects, so unset it for a service's pod"
}

func personLoginRefusal(service string, err error) string {
	var refused *apiError
	if service != personLoginService || !errors.As(err, &refused) || refused.Code != "ACCOUNT_NOT_LISTED" {
		return ""
	}
	return ". With no --service the pod logs in as a person's pod (" + personLoginService + "), which only a pod of a role namespace the broker's BROKER_PERSON_ROSTER_GROUPS names is: a pod of a service names its service with --service"
}

func (c *client) TokenLogin(ctx context.Context, token, request string) (string, time.Time, error) {
	body, err := json.Marshal(map[string]string{"token": token, "request": request})
	if err != nil {
		return "", time.Time{}, err
	}
	raw, err := c.do(ctx, http.MethodPost, c.route("/v1/launcher-credentials/token"), body, nil)
	if err != nil {
		return "", time.Time{}, err
	}
	var result struct {
		CredentialID string    `json:"credential_id"`
		ExpiresAt    time.Time `json:"expires_at"`
	}
	if err := c.decode(raw, &result, "decode token login response"); err != nil {
		return "", time.Time{}, err
	}
	if result.CredentialID == "" {
		return "", time.Time{}, errors.New("the broker's token login answered no credential_id")
	}
	return result.CredentialID, result.ExpiresAt, nil
}

type keyWaitRecord struct {
	Thumbprint string    `json:"thumbprint"`
	Made       time.Time `json:"made"`
	Projects   []string  `json:"projects"`
}

func loadPodKey(dir string, projects []string, now time.Time) (key *ecdsa.PrivateKey, thumbprint string, made time.Time, err error) {
	path := filepath.Join(dir, keyFile)
	if !exists(path) {
		return nil, "", time.Time{}, nil
	}
	if key, err = loadKey(path, outKeyFile); err != nil {
		return nil, "", time.Time{}, err
	}
	if thumbprint, err = proof.Thumbprint(&key.PublicKey); err != nil {
		return nil, "", time.Time{}, fmt.Errorf("thumbprint: %w", err)
	}
	wait, ok := readKeyWait(dir)
	switch {
	case !ok || wait.Thumbprint != thumbprint || exists(filepath.Join(dir, enrollmentFile)):
		return key, thumbprint, time.Time{}, nil
	case !slices.Equal(wait.Projects, projects):
		if err := os.Remove(filepath.Join(dir, lostKeyMarker)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, "", time.Time{}, fmt.Errorf("remove %s in %s, which names other projects than this run asks for: %w", lostKeyMarker, outDir, redact.File(err))
		}
		return key, thumbprint, time.Time{}, nil
	}
	if wait.Made.After(now) {
		wait.Made = now.UTC()
		if err := writeKeyWait(dir, wait); err != nil {
			return nil, "", time.Time{}, err
		}
		return key, thumbprint, now, nil
	}
	return key, thumbprint, wait.Made, nil
}

func readKeyWait(dir string) (keyWaitRecord, bool) {
	data, err := os.ReadFile(filepath.Join(dir, lostKeyMarker))
	if err != nil {
		return keyWaitRecord{}, false
	}
	var wait keyWaitRecord
	if json.Unmarshal(data, &wait) != nil || wait.Thumbprint == "" || wait.Made.IsZero() {
		return keyWaitRecord{}, false
	}
	return wait, true
}

func makePodKey(dir string, now time.Time, projects []string) (key *ecdsa.PrivateKey, thumbprint string, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, "", fmt.Errorf("make %s: %w", outDir, redact.File(err))
	}
	if key, err = proof.NewKey(); err != nil {
		return nil, "", fmt.Errorf("generate key: %w", err)
	}
	if thumbprint, err = proof.Thumbprint(&key.PublicKey); err != nil {
		return nil, "", fmt.Errorf("thumbprint: %w", err)
	}
	pemBytes, err := encodeKeyPEM(key)
	if err != nil {
		return nil, "", err
	}
	if err := writeKeyWait(dir, keyWaitRecord{Thumbprint: thumbprint, Made: now.UTC(), Projects: projects}); err != nil {
		return nil, "", err
	}
	if err := os.Remove(filepath.Join(dir, enrollmentFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, "", fmt.Errorf("remove the %s of the key that is gone from %s: %w", enrollmentFile, outDir, redact.File(err))
	}
	if err := writeFileAtomic(filepath.Join(dir, keyFile), pemBytes); err != nil {
		return nil, "", fmt.Errorf("write %s: %w", outKeyFile, redact.File(err))
	}
	return key, thumbprint, nil
}

func writeKeyWait(dir string, wait keyWaitRecord) error {
	data, err := json.Marshal(wait)
	if err != nil {
		return err
	}
	if err := writeFileAtomic(filepath.Join(dir, lostKeyMarker), append(data, '\n')); err != nil {
		return fmt.Errorf("write %s in %s: %w", lostKeyMarker, outDir, redact.File(err))
	}
	return nil
}

const outKeyFile = "key.pem in " + outDir

const outDir = "the directory --out (or AGENT_SECRETS_KEY_DIR) names"

const enrollLockFile = "enroll.lock"

var errNoEnrollLock = errors.New("enroll --pod runs only on a Linux pod: this platform has no flock to serialize concurrent enrollments on")
