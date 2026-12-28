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
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/shellword"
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
	unlock, err := lockEnrollDir(filepath.Join(out, enrollLockFile))
	if err != nil {
		if errors.Is(err, errNoEnrollLock) {
			fmt.Fprintf(stderr, "%s --pod: %v\n", prefix, err)
			return exitUsageError
		}
		fmt.Fprintf(stderr, "%s --pod: %v\n", prefix, err)
		return 1
	}
	defer unlock()
	return enrolPod(clock.Real(), service, tokenFile, out, projects, base, prefix, stdout, stderr)
}

const (
	lostKeyPoll   = time.Minute
	lostKeyBudget = time.Hour
)

func enrolPod(clk podClock, service, tokenFile, out string, projects podProjects, base cipheraddr.Address, prefix string, stdout, stderr io.Writer) int {
	started := clk.Now()
	for waited := false; ; waited = true {
		code, held := enrolPodOnce(clk, service, tokenFile, out, projects, base, prefix, stdout, stderr)
		if held == nil {
			return code
		}
		if clk.Now().Sub(started) >= lostKeyBudget {
			recordPodRefusal(stderr, out, prefix, fmt.Sprintf("%s --pod: this pod (%s) could not enrol: its enrollment under a key that is not in %s stayed live for %s, four times the broker's default lease of 15 minutes, so something still renews it or a broker outage holds its lease (%s); asked %s",
				prefix, held.identity, outDir, lostKeyBudget, refusalWords(held.refused), brokerSource(base)))
			return 1
		}
		if !waited {
			recordPodRefusal(stderr, out, prefix, fmt.Sprintf("%s --pod: this pod (%s) holds a live enrollment under a key that is not in %s, as when a restart of the pod's VM empties that directory; the broker refuses a new key while that enrollment is live (%s), so enroll --pod waits for its lease to end and asks again every %s, for at most %s",
				prefix, held.identity, outDir, refusalWords(held.refused), lostKeyPoll, lostKeyBudget))
		}
		<-clk.After(lostKeyPoll)
	}
}

type lostKeyHold struct {
	identity podIdentity
	refused  *apiError
}

func heldByLostKey(err error, out string) *apiError {
	var refused *apiError
	if !errors.As(err, &refused) || refused.Status != http.StatusConflict || refused.Code != "ALREADY_ENROLLED" || exists(filepath.Join(out, enrollmentFile)) {
		return nil
	}
	return refused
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

func enrolPodOnce(clk podClock, service, tokenFile, out string, projects podProjects, base cipheraddr.Address, prefix string, stdout, stderr io.Writer) (int, *lostKeyHold) {
	ctx := context.Background()
	outages := podOutages{clock: clk, started: clk.Now()}
	refuse := func(line string) { recordPodRefusal(stderr, out, prefix, line) }
	token, err := readPodToken(tokenFile)
	if err != nil {
		refuse(fmt.Sprintf("%s --pod: %v", prefix, err))
		return 1, nil
	}
	identity, err := podClaims(token)
	if err != nil {
		refuse(fmt.Sprintf("%s --pod: %v", prefix, err))
		return 1, nil
	}
	launcherKey, err := proof.NewKey()
	if err != nil {
		refuse(fmt.Sprintf("%s --pod: generate the login key: %v", prefix, err))
		return 1, nil
	}
	c := newClient(base)
	var credentialID string
	var signErr error
	err = outages.call(func() error {
		request, err := record.Sign(launcherKey, base.Raw(), []record.AuthorizationDetail{
			{Type: "launcher_credential", Identifier: identity.PodUID, Service: service},
		}, "", "", nil, time.Now())
		if err != nil {
			signErr = err
			return err
		}
		credentialID, err = c.TokenLogin(ctx, token, request)
		return err
	})
	if signErr != nil {
		refuse(fmt.Sprintf("%s --pod: sign the login request: %v", prefix, signErr))
		return 1, nil
	}
	if err != nil {
		refuse(podRefusal(prefix, "log in", identity, base, err) + personLoginRefusal(service, err))
		return 1, nil
	}
	key, err := enrollSessionKey(out)
	if err != nil {
		refuse(fmt.Sprintf("%s --pod: %v", prefix, err))
		return 1, nil
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		refuse(fmt.Sprintf("%s --pod: thumbprint: %v", prefix, err))
		return 1, nil
	}
	launcher := &podLauncherSigner{key: launcherKey, credentialID: credentialID}
	var enrollmentID string
	var alreadyLive bool
	err = outages.call(func() (err error) {
		enrollmentID, alreadyLive, err = c.CreatePodEnrollment(ctx, launcher, identity.runtimeID(), thumbprint, token, projects.keys)
		return err
	})
	if refused := heldByLostKey(err, out); refused != nil {
		return 1, &lostKeyHold{identity: identity, refused: refused}
	}
	if err != nil {
		refuse(podRefusal(prefix, "enrol", identity, base, err) + projects.refusal(err))
		return 1, nil
	}
	if alreadyLive {
		session := &fileSigner{key: key, enrollmentID: enrollmentID}
		if err := outages.call(func() error {
			_, err := c.RenewEnrollment(ctx, session, enrollmentID, token)
			return err
		}); err != nil {
			refuse(podRefusal(prefix, "renew the lease of the enrollment it already holds", identity, base, err))
			return 1, nil
		}
	}
	if err := writeFileAtomic(filepath.Join(out, enrollmentFile), []byte(enrollmentID+"\n")); err != nil {
		refuse(fmt.Sprintf("%s --pod: write %s in %s: %v", prefix, enrollmentFile, outDir, redact.File(err)))
		return 1, nil
	}
	if err := os.Remove(filepath.Join(out, enrollmentErrorFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "%s --pod: remove the earlier refusal in %s in %s: %v\n", prefix, enrollmentErrorFile, outDir, redact.File(err))
	}
	fmt.Fprintf(stderr, "%s --pod: enrolled; keep this lease alive with: AGENT_SECRETS_KEY_DIR=%s agent-secrets renew --pod-token-file %s\n",
		prefix, shellword.Word(out), shellword.Word(tokenFile))
	fmt.Fprintln(stdout, idWords(base, enrollmentID))
	return 0, nil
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
	clock   podClock
	started time.Time
}

func (o podOutages) call(attempt func() error) error {
	end := o.started.Add(podOutageBudget)
	for {
		err := attempt()
		var refused *apiError
		if !errors.As(err, &refused) || refused.RetryAfter <= 0 {
			return err
		}
		now := o.clock.Now()
		if !now.Add(refused.RetryAfter).Before(end) {
			return &podOutage{answer: refused, tried: now.Sub(o.started)}
		}
		<-o.clock.After(refused.RetryAfter)
	}
}

type podOutage struct {
	answer *apiError
	tried  time.Duration
}

func (e *podOutage) Error() string {
	cause := "the broker could not serve the call"
	if e.answer.Code == issuerUnavailable {
		cause = "the broker could not check the pod's token, because its issuer's discovery document or key set could not be read"
	}
	return fmt.Sprintf("%s (%s); tried for %s, and the wait of %s the broker asked for runs past the %s enroll --pod waits out an outage for",
		cause, refusalWords(e.answer), e.tried.Round(time.Second), e.answer.RetryAfter, podOutageBudget)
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

func (c *client) TokenLogin(ctx context.Context, token, request string) (string, error) {
	body, err := json.Marshal(map[string]string{"token": token, "request": request})
	if err != nil {
		return "", err
	}
	raw, err := c.do(ctx, http.MethodPost, c.route("/v1/launcher-credentials/token"), body, nil)
	if err != nil {
		return "", err
	}
	var result struct {
		CredentialID string `json:"credential_id"`
	}
	if err := c.decode(raw, &result, "decode token login response"); err != nil {
		return "", err
	}
	if result.CredentialID == "" {
		return "", errors.New("the broker's token login answered no credential_id")
	}
	return result.CredentialID, nil
}

func enrollSessionKey(dir string) (*ecdsa.PrivateKey, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("make %s: %w", outDir, redact.File(err))
	}
	path := filepath.Join(dir, keyFile)
	if exists(path) {
		return loadKey(path, outKeyFile)
	}
	key, err := proof.NewKey()
	if err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}
	pemBytes, err := encodeKeyPEM(key)
	if err != nil {
		return nil, err
	}
	if err := writeFileAtomic(path, pemBytes); err != nil {
		return nil, fmt.Errorf("write %s: %w", outKeyFile, redact.File(err))
	}
	return key, nil
}

const outKeyFile = "key.pem in " + outDir

const outDir = "the directory --out (or AGENT_SECRETS_KEY_DIR) names"

const enrollLockFile = "enroll.lock"

var errNoEnrollLock = errors.New("enroll --pod runs only on a Linux pod: this platform has no flock to serialize concurrent enrollments on")
