package helper

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
)

// Request is the client's one line. Op is register, sign, sign-request, sign-launcher,
// unregister, sessions, login, login-status, enroll-session-key, unenroll-session-key, or an
// installer's drain and undrain; an unrecognized op is answered BAD_REQUEST, `unknown op <op>`. A
// field the helper does not read is ignored.
type Request struct {
	Op              string   `json:"op"`
	Method          string   `json:"method,omitempty"`           // sign, sign-launcher: the HTTP method of the broker call
	URL             string   `json:"url,omitempty"`              // sign, sign-launcher: its absolute URL
	Secrets         []string `json:"secrets,omitempty"`          // sign-request: the requested agent_secret names
	Reason          string   `json:"reason,omitempty"`           // sign-request: why they're needed
	LifetimeSeconds *int     `json:"lifetime_seconds,omitempty"` // sign-request: how many seconds the grant lasts; nil for until the session ends
	Locations       []string `json:"locations,omitempty"`        // sign-request: the target that narrows its one secret, as the one detail's locations; nil for none
	WaitSeconds     int      `json:"wait_seconds,omitempty"`     // register: wait up to this many seconds, 0 to MaxWaitSeconds, for the enrollment, unless the helper holds no launcher credential
	RuntimeID       string   `json:"runtime_id,omitempty"`       // enroll-session-key: the session's runtime id on this machine
	Thumbprint      string   `json:"thumbprint,omitempty"`       // enroll-session-key: the session key's thumbprint
	SessionID       *string  `json:"session_id,omitempty"`       // enroll-session-key: optional registry session id; register: the omp session id this session is to be known by
	EnrollmentID    string   `json:"enrollment_id,omitempty"`    // unenroll-session-key: which enrollment to end
	Projects        []string `json:"projects,omitempty"`         // register, enroll-session-key: the Dispatch projects the session names, fixed at its first register
	// Attach is register only: the caller is `agent-secrets register` run without --exec, whose
	// own process ends with the command, so the helper never pins it. The caller is answered from
	// the session it is already in; outside one, the helper pins RootPID, and with no RootPID it
	// refuses NOT_A_SESSION. False (--exec, and every client from before this field) pins the
	// caller when it is in no session.
	Attach bool `json:"attach,omitempty"`
	// RootPID is register only: the session launcher (an `omp` process) above the caller that the
	// helper is to pin as the session's root when the caller is in no session. The client sends
	// the nearest `omp` ancestor it finds, and none when it finds none.
	RootPID int `json:"root_pid,omitempty"`

	// SessionLabel is sign-request only, and does not participate in the helper's identity check.
	SessionLabel *record.SessionLabel `json:"session_label,omitempty"`
}

// MaxWaitSeconds is the longest wait_seconds a register takes: the largest whole number of seconds
// that a request's int carries and whose span leaves an hour of a time.Duration (maxExchangeBound)
// for what the helper or its client adds to its own copy of the span, the helper its exchange bound
// and the client 10 s for the answer. That is about 292 years where an int is 64 bits. The client
// refuses a wait outside 0 to MaxWaitSeconds as a usage error and the helper answers it BAD_REQUEST.
const MaxWaitSeconds = min((math.MaxInt64-int64(maxExchangeBound))/int64(time.Second), math.MaxInt)

// Response is the helper's one line. Code and Error are set only when OK is false, except that
// a register reply carries the last broker error in Error while State is still "enrolling" (and
// Code NO_CREDENTIAL while the helper holds no launcher credential to enroll it with), and a
// login/login-status reply carries the confirmation code in Code while OK is true.
type Response struct {
	OK           bool   `json:"ok"`
	Code         string `json:"code,omitempty"`
	Error        string `json:"error,omitempty"`
	EnrollmentID string `json:"enrollment_id,omitempty"`
	RuntimeID    string `json:"runtime_id,omitempty"`
	// RootPID is register only: the pid the session's root is, so a client run without --exec can
	// see that the session is rooted above it (the launcher it named, or the root of the session
	// it is already in) and not at its own process, which ends with the command. A helper from
	// before this field sends none, and such a client refuses that answer.
	RootPID             int           `json:"root_pid,omitempty"`
	Service             bool          `json:"service,omitempty"` // register, with OK and without: the caller is a service of omp's service broker, so its session is the one its OMP_SERVICE_REQUESTER leads to, whose RootPID need not be above it
	Operator            string        `json:"operator,omitempty"`
	State               string        `json:"state,omitempty"`                 // register: enrolling | enrolled | refused (the broker refused the session for good, 403 RESTRICTED_MEMBER_ENROLLS_NOTHING, 400 SESSION_INVALID or 400 SESSION_RESERVED, named in Error; the helper asks no more)
	VerificationURI     string        `json:"verification_uri,omitempty"`      // login: where a person types the code, the broker's device authorization verification_uri; empty from a helper before this field
	LoginState          string        `json:"login_state,omitempty"`           // login/login-status: the most recent login's pending|issued|denied|expired; expired whenever LoginRefused and that login is not pending
	LoginReason         string        `json:"login_reason,omitempty"`          // login-status: beside an expired LoginState that is no dropped credential, how many polls in a row before the code lapsed the broker did not answer or answered with an outage; empty otherwise, and from a helper before this field
	CredentialHeld      bool          `json:"credential_held,omitempty"`       // login-status: the helper holds a launcher credential, whatever the most recent login's state
	CredentialExpiresAt string        `json:"credential_expires_at,omitempty"` // login-status: RFC3339, when the held credential lapses without a refresh; empty while none is held
	LoginRefused        bool          `json:"login_refused,omitempty"`         // login-status: the helper dropped the credential it held (the broker refused it or its refresh, or it reached its expiry), and no login has started or settled since
	CredentialDropped   string        `json:"credential_dropped,omitempty"`    // login-status: why, set exactly when LoginRefused (dropRefused, dropRefreshRefused or dropExpired); a helper from before this field sends LoginRefused alone
	MachineIdentity     bool          `json:"machine_identity,omitempty"`      // login-status, sign-launcher: the helper trades this machine's own identity (AGENT_SECRETS_MACHINE_IDENTITY) and holds no machine login; a helper before this field sends none, which reads as machine-login mode
	IdentityStopped     bool          `json:"identity_stopped,omitempty"`      // login-status, sign-launcher: beside MachineIdentity, the helper's trade loop stopped on a refusal no retry cures, and nothing trades again until the helper restarts
	LeaseExpires        string        `json:"lease_expires,omitempty"`         // enroll-session-key: RFC3339Nano
	Proof               string        `json:"proof,omitempty"`                 // sign: a session proof; sign-launcher: a launcher proof of the machine credential
	CredentialID        string        `json:"credential_id,omitempty"`         // sign-launcher: the machine credential the proof names, so a machine revoke can tell this machine's own login
	RequestObject       string        `json:"request_object,omitempty"`        // sign-request: the signed compact JWS
	SignerBinding       string        `json:"signer_binding,omitempty"`        // sign and sign-request: identifies the broker and the session enrollment and key that signed the reply
	Sessions            []SessionInfo `json:"sessions,omitempty"`
	Version             string        `json:"version,omitempty"` // version: the release the running helper was built as, so a client names the process serving the socket, not the binary on disk a pin move may have replaced
}

const (
	dropRefused        = "the broker refused the launcher credential (expired or revoked, or a proof it could not verify, such as clock skew or an AGENT_SECRETS_URL mismatch)"
	dropRefreshRefused = "the broker refused the machine login's refresh: it was revoked, lapsed, or its refresh token was reused"
	dropExpired        = "the launcher credential reached its expiry"
)

func NoCredentialReason(loginState, loginReason string, refused bool, dropped string) string {
	switch {
	case loginState == "pending":
		return "a machine login is waiting for a human to approve it"
	case dropped != "":
		return dropped
	case refused:
		return dropRefused
	case loginState == "denied":
		return "the most recent machine login was denied"
	case loginState == "expired" && loginReason != "":
		return "the most recent machine login expired before anyone approved it; " + loginReason
	case loginState == "expired":
		return "the most recent machine login expired before anyone approved it"
	case loginState == "":
		return "no machine login since the helper started, and none kept on this machine"
	default:
		return "the most recent machine login is " + loginState
	}
}

func (r Response) NoCredentialFailure() cipherclient.Failure {
	return modeFailure(r.MachineIdentity, r.IdentityStopped)
}

func modeFailure(machineIdentity, identityStopped bool) cipherclient.Failure {
	switch {
	case machineIdentity && identityStopped:
		return cipherclient.FailureIdentityStopped
	case machineIdentity:
		return cipherclient.FailureIdentityLapsed
	}
	return cipherclient.FailureNoMachineLogin
}

// SessionInfo is one registered session as `sessions` lists it: never a key.
type SessionInfo struct {
	PID          int    `json:"pid"`
	RuntimeID    string `json:"runtime_id"`
	EnrollmentID string `json:"enrollment_id"`
	State        string `json:"state"`
	RegisteredAt string `json:"registered_at"`
}

const (
	// CodeNotASession answers sign, sign-request or unregister from a process that descends from no
	// session `agent-secrets register` registered, and a register run without --exec from such a
	// process that names no session launcher (omp) above it.
	CodeNotASession = "NOT_A_SESSION"
	// CodeNotEnrolled answers sign or sign-request for a registered session that is still
	// enrolling: the helper holds a launcher credential, and its enroll loop has not succeeded yet.
	CodeNotEnrolled = "NOT_ENROLLED"
	// CodeNoCredential answers sign, sign-request or sign-launcher while the helper holds no
	// launcher credential: the machine was never logged in, its machine file is gone, or the broker
	// refused its login (revoked, lapsed, or a reused refresh token), until the operator logs the
	// machine in. A restart resumes a kept login, so it alone does not cause this. The helper then
	// enrolls no one, so a session has no broker identity, and the operator's shell has no machine
	// login to act as. A register reply for such a session carries it too, beside OK.
	CodeNoCredential = "NO_CREDENTIAL"
	// CodeInSession answers sign-launcher from a process inside a registered session's process
	// tree, or one whose ancestry the helper cannot follow to init (a parent it cannot read, a
	// loop, or past 64 processes), so a session's own commands cannot act as its operator. A
	// process that leaves its session's tree (a double fork or setsid, reparented to init or a
	// subreaper) is not refused, and the operator's user can stop the helper anyway: it guards a
	// session's own process tree, not a boundary against code running as that user.
	CodeInSession = "IN_SESSION"
	// CodeBadRequest answers a request that is not one JSON object per line, names an unknown op,
	// leaves out a field its op needs or sets one to a value its op does not take, or asks
	// sign-launcher for anything but one of the five operator routes under this helper's broker.
	CodeBadRequest = "BAD_REQUEST"
	// CodeUnidentified answers a caller the kernel could not identify, or one whose process exited
	// or changed while the helper was identifying it.
	CodeUnidentified = "PEER_UNIDENTIFIED"
	// CodeLoginFailed answers a login the helper could not start with the broker; the error says
	// why. When the helper does not know the outcome (the request may have reached the broker and
	// no answer the helper could read came back, or the login did not end within the helper's
	// bound), the error says that the outcome is unknown and that `agent-secrets machine login` is
	// safe to run again: no confirmation code was shown, so nobody can approve a login the broker
	// may hold, and it expires by itself.
	CodeLoginFailed = "LOGIN_FAILED"
	// CodeEnrollFailed answers an enroll-session-key whose outcome is known: the broker refused it,
	// or the helper never asked the broker (it holds no launcher credential, could not read a
	// sign-in, or could not send the request). This request made no enrollment; the error says why.
	CodeEnrollFailed = "ENROLL_FAILED"
	// CodeEnrollUnknown answers an enroll-session-key whose outcome the helper does not know: the
	// request may have reached the broker and no answer the helper could read came back, or the
	// operation did not end within the helper's bound. So the broker may have made the enrollment.
	// The same enroll again answers the enrollment the broker made, if it made one; the error says
	// why the outcome is unknown.
	CodeEnrollUnknown = "ENROLL_OUTCOME_UNKNOWN"
	// CodeUnenrollFailed answers an unenroll-session-key whose outcome is known: the broker refused
	// it, or the helper never asked the broker. This request revoked nothing; the error says why.
	CodeUnenrollFailed = "UNENROLL_FAILED"
	// CodeUnenrollUnknown answers an unenroll-session-key whose outcome the helper does not know:
	// the request may have reached the broker and no answer the helper could read came back, or the
	// operation did not end within the helper's bound. So the broker may have revoked the
	// enrollment. An unenroll is safe to run again; the error says why the outcome is unknown.
	CodeUnenrollUnknown = "UNENROLL_OUTCOME_UNKNOWN"
	// CodeKeygen answers a register the helper could not make the new session's signing key for;
	// the error says why.
	CodeKeygen = "KEYGEN"
	// CodeSign answers sign, sign-request or sign-launcher when signing the proof or the request
	// object failed; the error says why.
	CodeSign = "SIGN"
	// CodeDraining answers register and enroll-session-key once `drain` found no sessions: the
	// helper is about to be restarted, and the caller should retry against the new one.
	CodeDraining = "DRAINING"
	// CodeServiceSession answers register, sign, sign-request or unregister from a process below omp's
	// service broker (serviceBrokerArgs), with no registered session root between
	// them, for which Registry.Signer names no session: its own OMP_SERVICE_REQUESTER, or the one a
	// requester under the broker was started with, is unset or malformed, or names a process of
	// another boot, one that exited or is another one, or one in no session registered with this
	// helper; its requesters stay under the broker past four of them or name one twice; or its
	// ancestry holds a process started with the broker's argument whose executable cannot be read.
	// The broker runs the services of several omp sessions and descends from the one
	// that started it, so such a process signs as the session of the process its value names, not
	// by its ancestry. The error says which it was.
	CodeServiceSession = "SERVICE_SESSION_UNKNOWN"
)

const maxLine = 64 << 10

func DefaultSocket(getenv func(string) string) string {
	dir := getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = "/run/user/" + strconv.Itoa(os.Getuid())
	}
	return filepath.Join(dir, "agent-secrets", "helper.sock")
}

const UnitName = "agent-secrets-helper.service"

func UnitPath(getenv func(string) string) string {
	dir := getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(getenv("HOME"), ".config")
	}
	return filepath.Join(dir, "systemd", "user", UnitName)
}

func LegacyStatePath(socket string) string {
	return filepath.Join(filepath.Dir(socket), "sessions.json")
}

func StatePath(machineFile string) string {
	return filepath.Join(filepath.Dir(machineFile), "sessions.json")
}

func writeFileOwnerOnly(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func MigrateStateFile(from, to string) error {
	if from == "" || to == "" || from == to {
		return nil
	}
	if _, err := os.Stat(to); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := os.ReadFile(from)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := writeFileOwnerOnly(to, data); err != nil {
		return err
	}
	return os.Remove(from)
}

const BrokerCallWait = 30 * time.Second

const DefaultBrokerCallBound = BrokerCallWait - 10*time.Second

const DefaultExchangeBound = 5 * time.Second

const maxExchangeBound = time.Hour
const DefaultBrokerCallSlack = time.Second

const InstallRestartTimeout = DefaultBrokerCallBound + 10*time.Second

const DefaultDrainBound = 2 * InstallRestartTimeout

var ErrNoReply = errors.New("the helper gave no reply")

type noReplyError struct{ err error }

func (e *noReplyError) Error() string { return e.err.Error() }

func (e *noReplyError) Unwrap() []error { return []error{e.err, ErrNoReply} }

func Call(sock string, req Request, timeout time.Duration) (Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return CallContext(ctx, sock, req)
}

func CallContext(ctx context.Context, sock string, req Request) (Response, error) {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", sock)
	if err != nil {
		return Response{}, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	data, err := json.Marshal(req)
	if err != nil {
		return Response{}, err
	}
	if _, err := conn.Write(append(data, '\n')); err != nil {
		return Response{}, err
	}
	line, err := bufio.NewReaderSize(conn, maxLine).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return Response{}, &noReplyError{err: err}
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return Response{}, &noReplyError{err: fmt.Errorf("helper reply is not one JSON object: %w", err)}
	}
	return resp, nil
}
