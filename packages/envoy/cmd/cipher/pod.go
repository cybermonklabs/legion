package main

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/shellword"
)

const defaultPodTokenFile = "/var/run/legion/agent-secrets-token/token"

func (c *client) CreatePodEnrollment(ctx context.Context, signer proofSigner, runtimeID, thumbprint, podToken string, projects []string) (enrollmentID string, alreadyLive bool, err error) {
	body, err := cipherclient.PodEnrollmentBody(runtimeID, thumbprint, podToken, projects)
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

const personLoginService = cipherclient.PodPersonService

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
	lostKeyWait     = cipherclient.PodLostKeyWait
	podOutageBudget = cipherclient.PodOutageBudget
)

// enrolPod runs the enrolment the library holds, which agent-secrets renew and an in-process
// keeper share, with this CLI's client and its words.
func enrolPod(ctx context.Context, clk cipherclient.PodClock, service, tokenFile, out string, projects podProjects, base cipheraddr.Address, prefix string, stdout, stderr io.Writer) int {
	enrollment, err := cipherclient.EnrolPod(ctx, cipherclient.PodEnrolConfig{
		Broker: podBroker{c: newClient(base)}, Address: base, Service: service, TokenFile: tokenFile, Dir: out,
		Projects: projects.keys, Clock: clk,
		Words:  podWords{prefix: prefix, base: base, service: service, projects: projects},
		Report: func(line string) { fmt.Fprintln(stderr, line) },
	})
	if err != nil {
		return 1
	}
	fmt.Fprintf(stderr, "%s --pod: enrolled; keep this lease alive with: AGENT_SECRETS_KEY_DIR=%s agent-secrets renew --pod-token-file %s\n",
		prefix, shellword.Word(out), shellword.Word(tokenFile))
	fmt.Fprintln(stdout, idWords(base, enrollment.EnrollmentID))
	return 0
}

// podBroker is this CLI's client as the broker of a pod's enrolment and renewal, so their lines
// word the broker's answers as the CLI's other commands do.
type podBroker struct{ c *client }

func (b podBroker) TokenLogin(ctx context.Context, token, request string) (string, time.Time, error) {
	return b.c.TokenLogin(ctx, token, request)
}

// CreatePodEnrollment reads no lease end: enroll --pod prints none, and the answer's decode stays
// the one its other commands share.
func (b podBroker) CreatePodEnrollment(ctx context.Context, launcher cipherclient.ProofSigner, runtimeID, thumbprint, podToken string, projects []string) (string, bool, time.Time, error) {
	enrollmentID, alreadyLive, err := b.c.CreatePodEnrollment(ctx, launcher, runtimeID, thumbprint, podToken, projects)
	return enrollmentID, alreadyLive, time.Time{}, err
}

func (b podBroker) RenewPodEnrollment(ctx context.Context, session cipherclient.ProofSigner, enrollmentID, podToken string) (time.Time, error) {
	return b.c.RenewEnrollment(ctx, session, enrollmentID, podToken)
}

func (podBroker) Answer(err error) (cipherclient.BrokerAnswer, bool) {
	var refused *apiError
	if !errors.As(err, &refused) {
		return cipherclient.BrokerAnswer{}, false
	}
	return cipherclient.BrokerAnswer{
		Status: refused.Status, Code: refused.Code, RetryAfter: refused.RetryAfter,
		NotLive: refused.enrollmentEnded(), Final: refused.Permanent(),
	}, true
}

// podWords words the lines of enroll --pod.
type podWords struct {
	prefix   string
	base     cipheraddr.Address
	service  string
	projects podProjects
}

func (w podWords) Line(text string) string { return w.prefix + " --pod: " + text }

func (podWords) TokenFile() string { return podTokenSetting }

func (podWords) Dir() string { return outDir }

func (w podWords) Failed(step cipherclient.PodStep, identity cipherclient.PodIdentity, err error) string {
	line := podRefusal(w.prefix, string(step), identity, w.base, err)
	switch step {
	case cipherclient.PodStepLogIn:
		return line + personLoginRefusal(w.service, err)
	case cipherclient.PodStepEnrol:
		return line + w.projects.refusal(err)
	}
	return line
}

func (w podWords) KeyWait(wait cipherclient.PodKeyWait) string {
	return fmt.Sprintf("%s --pod: this pod (%s) holds a key in %s that enroll --pod made at %s, and the broker refuses to enrol it while an enrollment of another key for this pod is live (%s), as when a restart of the pod's VM empties that directory, so enroll --pod asks again every %s until that enrollment's lease ends, up to %s, %s after it made the key",
		w.prefix, wait.Identity, outDir, wait.Made.UTC().Format(time.RFC3339), heldWords(wait.Held), wait.Poll, wait.Deadline.UTC().Format(time.RFC3339), wait.Wait)
}

func (w podWords) KeyWaitEnded(wait cipherclient.PodKeyWait) string {
	return fmt.Sprintf("%s --pod: this pod (%s) could not enrol: an enrollment of another key for this pod stayed live through every ask up to %s, %s after enroll --pod made the key in %s (%s), so something still renews that enrollment or a broker outage holds its lease; asked %s",
		w.prefix, wait.Identity, wait.Deadline.UTC().Format(time.RFC3339), wait.Wait, outDir, heldWords(wait.Held), brokerSource(w.base))
}

func heldWords(err error) string {
	var refused *apiError
	if !errors.As(err, &refused) {
		return fmt.Sprint(err)
	}
	return refusalWords(refused)
}

func podRefusal(prefix, what string, identity cipherclient.PodIdentity, base cipheraddr.Address, err error) string {
	var outage *cipherclient.PodOutage
	if errors.As(err, &outage) {
		return fmt.Sprintf("%s --pod: this pod (%s) could not %s: %s; asked %s", prefix, identity, what, outageWords(outage), brokerSource(base))
	}
	var refused *apiError
	if errors.As(err, &refused) {
		return fmt.Sprintf("%s --pod: this pod (%s) could not %s: %s; asked %s", prefix, identity, what, refusalWords(refused), brokerSource(base))
	}
	return fmt.Sprintf("%s --pod: this pod (%s) could not %s: %s", prefix, identity, what, refusalText(brokerSource(base), err))
}

func outageWords(outage *cipherclient.PodOutage) string {
	var answer *apiError
	if !errors.As(outage.Answer, &answer) {
		return outage.Error()
	}
	cause := "the broker could not serve the call"
	switch {
	case answer.Code == issuerUnavailable:
		cause = "the broker could not check the pod's token, because its issuer's discovery document or key set could not be read"
	case answer.Status == http.StatusTooManyRequests:
		cause = "the broker turned the call away, as too many came from this pod, its address or its account"
	}
	return fmt.Sprintf("%s (%s); tried for %s, and the wait of %s the broker asked for runs past the %s enroll --pod waits out an outage for",
		cause, refusalWords(answer), outage.Tried.Round(time.Second), answer.RetryAfter, outage.Bound)
}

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

func podKeyDir(dir string) cipherclient.PodKeyDir {
	return cipherclient.PodKeyDir{Path: dir, Named: outDir}
}

func loadPodKey(dir string, projects []string, now time.Time) (key *ecdsa.PrivateKey, thumbprint string, made time.Time, err error) {
	return podKeyDir(dir).Load(projects, now)
}

func readKeyWait(dir string) (cipherclient.PodKeyWaitRecord, bool) {
	return podKeyDir(dir).KeyWait()
}

func makePodKey(dir string, now time.Time, projects []string) (key *ecdsa.PrivateKey, thumbprint string, err error) {
	return podKeyDir(dir).Make(now, projects)
}

func lockEnrollDir(path string, held func()) (func(), error) {
	unlock, err := cipherclient.LockPodFile(path, outDir, held)
	if errors.Is(err, cipherclient.ErrNoPodLock) {
		return nil, errNoEnrollLock
	}
	return unlock, err
}

const outKeyFile = "key.pem in " + outDir

const outDir = "the directory --out (or AGENT_SECRETS_KEY_DIR) names"

const enrollLockFile = cipherclient.PodLockFile

var errNoEnrollLock = errors.New("enroll --pod runs only on a Linux pod: this platform has no flock to serialize concurrent enrollments on")
