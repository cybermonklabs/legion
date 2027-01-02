package shimwire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const (
	TypeLauncherHarnessChallenge = "launcher_harness_challenge"
	TypeLauncherHarnessProof     = "launcher_harness_proof"

	TypeLauncherRegister       = "launcher_register"
	TypeLauncherRegisterAnswer = "launcher_register_answer"

	TypeLauncherHarnessState       = "launcher_harness_state"
	TypeLauncherHarnessStateAnswer = "launcher_harness_state_answer"

	TypeLauncherWorkspaceRelease       = "launcher_workspace_release"
	TypeLauncherWorkspaceReleaseAnswer = "launcher_workspace_release_answer"
	TypeLauncherExecutorRetire         = "launcher_executor_retire"
	TypeLauncherExecutorRetireAnswer   = "launcher_executor_retire_answer"
)

// The states of an answer to LauncherWorkspaceRelease and LauncherExecutorRetire. Only
// LifecycleReleased, LifecycleRetired and LifecycleRefused are outcomes, which the daemon keeps under
// the opId of the request; LifecyclePending and LifecycleStale keep nothing.
const (
	LifecycleReleased = "released"
	LifecycleRetired  = "retired"
	LifecyclePending  = "pending"
	LifecycleStale    = "stale"
	LifecycleRefused  = "refused"
)

// MaxHarnessProofBytes bounds LauncherHarnessProof.Proof, so that the proof's line fits MaxHelloBytes,
// the bound of each line before the daemon accepts the connection.
const MaxHarnessProofBytes = 3072

const (
	harnessEnrollmentsPath = "/v1/harness-enrollments/"
	harnessNonceBytes      = 32
	maxProofURLBytes       = 1024
	releaseOpPrefix        = "launch-stop:"
	retireOpPrefix         = "executor-end:"
	podHostPrefix          = "pod:"
	paneHostPrefix         = "host:"
)

// HarnessRoleTextFile is the one file that a start to a harness carries, the role's text: the name of the
// daemon's system prompt file, which the runtime package names SystemPromptFile.
const HarnessRoleTextFile = "system-prompt.md"

var (
	harnessClaim = regexp.MustCompile(`^[a-z][a-z0-9-]{0,127}$`)
	compactJWS   = regexp.MustCompile(`^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$`)
	releaseOpRun = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	harnessNonce = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
)

// ValidHarnessClaim reports whether claim has the shape of a claim token in a harness's hello and in
// the path of its enrolment proof.
func ValidHarnessClaim(claim string) bool { return harnessClaim.MatchString(claim) }

// ValidateEnrolled checks the hello of a harness that holds its connection itself: it names a claim and
// the program AgentProgramGoHarness alone, offers all four of HarnessRegister, HarnessState,
// WorkspaceRelease and ExecutorRetire, and names nothing of a pod (no token, sandbox, role, pod UID,
// launcher, pool, actor or leak check), because the daemon proves the harness by its enrolment
// (LauncherHarnessChallenge) and not by a pod.
func (f LauncherHello) ValidateEnrolled() error {
	switch {
	case !ValidHarnessClaim(f.Claim):
		return fmt.Errorf("%w: a harness's launcher_hello names claim %q, which is no claim token", ErrMalformedFrame, f.Claim)
	case f.Token != "" || f.Sandbox != "" || f.Role != "" || f.PodUID != "" || f.LauncherID != "":
		return fmt.Errorf("%w: a harness's launcher_hello names a token, sandbox, role, podUid or launcherId, which only a pod's launcher names", ErrMalformedFrame)
	case f.Pool || f.Actor:
		return fmt.Errorf("%w: a harness's launcher_hello says pool or actor", ErrMalformedFrame)
	case f.LeakCheckTag != "" || f.LeakCheckInstalled:
		return fmt.Errorf("%w: a harness's launcher_hello names a leak check", ErrMalformedFrame)
	case !slices.Equal(f.AgentPrograms, []string{AgentProgramGoHarness}):
		return fmt.Errorf("%w: a harness's launcher_hello names agentPrograms %q, want only %q", ErrMalformedFrame, f.AgentPrograms, AgentProgramGoHarness)
	case !f.HarnessRegister || !f.HarnessState || !f.WorkspaceRelease || !f.ExecutorRetire:
		return fmt.Errorf("%w: a harness's launcher_hello does not offer all of harnessRegister, harnessState, workspaceRelease and executorRetire", ErrMalformedFrame)
	}
	return nil
}

func (f LauncherHello) offersHarness() bool {
	return f.Claim != "" || f.HarnessRegister || f.HarnessState || f.WorkspaceRelease || f.ExecutorRetire ||
		slices.Contains(f.AgentPrograms, AgentProgramGoHarness)
}

// LauncherHarnessChallenge is the daemon's first line to a harness whose hello ValidateEnrolled took.
// ProofURL is the URL of the secrets broker's route that verifies the harness's enrolment for the claim
// of the hello and a nonce that the daemon made for this connection alone. The harness answers with
// LauncherHarnessProof, signed for this URL with the method POST.
type LauncherHarnessChallenge struct {
	ProofURL string `json:"proofURL"`
}

// LauncherHarnessProof answers LauncherHarnessChallenge. Proof is the broker's proof, signed with the
// key of the harness pod's enrolment, for the method POST and the ProofURL of the challenge.
type LauncherHarnessProof struct {
	Proof string `json:"proof"`
}

// Validate checks that ProofURL has the shape of the URL of an enrolment proof: an absolute http or https
// URL without user, query or fragment whose path ends in `/v1/harness-enrollments/<claim>/<nonce>`, where
// the nonce is 32 bytes in base64url without padding, and of at most 1024 bytes, so that the broker's
// proof for it fits MaxHarnessProofBytes. This is a shape check alone, not the guard against a signing
// oracle: only the signer knows the configured broker, so it checks the scheme, host and path prefix
// against that broker and the nonce against its own side's TLS exporter, and signs nothing else.
func (f LauncherHarnessChallenge) Validate() error {
	_, err := f.claim()
	return err
}

// ValidateFor is Validate, and it also checks that the URL names claim.
func (f LauncherHarnessChallenge) ValidateFor(claim string) error {
	named, err := f.claim()
	if err != nil {
		return err
	}
	if named != claim {
		return fmt.Errorf("%w: launcher_harness_challenge proofURL names claim %q, and this connection serves %q", ErrMalformedFrame, named, claim)
	}
	return nil
}

func (f LauncherHarnessChallenge) claim() (string, error) {
	malformed := func(what string) (string, error) {
		return "", fmt.Errorf("%w: launcher_harness_challenge proofURL %s", ErrMalformedFrame, what)
	}
	if f.ProofURL == "" || len(f.ProofURL) > maxProofURLBytes {
		return malformed(fmt.Sprintf("is empty or longer than %d bytes", maxProofURLBytes))
	}
	u, err := url.Parse(f.ProofURL)
	switch {
	case err != nil:
		return malformed("does not parse")
	case u.Scheme != "https" && u.Scheme != "http":
		return malformed(fmt.Sprintf("has the scheme %q", u.Scheme))
	case u.Host == "" || u.Opaque != "" || u.User != nil:
		return malformed("names no host, or names a user")
	case u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "":
		return malformed("has a query, a fragment or an escaped path")
	case u.String() != f.ProofURL:
		return malformed("is not in its canonical form")
	}
	at := strings.LastIndex(u.Path, harnessEnrollmentsPath)
	if at < 0 {
		return malformed("is no harness enrolment route")
	}
	named, nonce, ok := strings.Cut(u.Path[at+len(harnessEnrollmentsPath):], "/")
	if !ok || !ValidHarnessClaim(named) || !harnessNonce.MatchString(nonce) {
		return malformed("does not end in a claim and a nonce")
	}
	if raw, err := base64.RawURLEncoding.Strict().DecodeString(nonce); err != nil || len(raw) != harnessNonceBytes {
		return malformed("has a nonce that is not 32 bytes in base64url")
	}
	return named, nil
}

// Validate checks that Proof is a compact JWS of at most MaxHarnessProofBytes.
func (f LauncherHarnessProof) Validate() error {
	if len(f.Proof) > MaxHarnessProofBytes || !compactJWS.MatchString(f.Proof) {
		return fmt.Errorf("%w: launcher_harness_proof carries no compact JWS of at most %d bytes", ErrMalformedFrame, MaxHarnessProofBytes)
	}
	return nil
}

// LauncherRegister registers the session of a harness's run of Generation for the claim of its
// connection, in place of `POST /legion/v1/claims/register` with a boot token: the connection proves the
// claim. The first registration, a repeat after a lost answer and the one after a restart of the harness
// are the same line. Session is the session's UUID, and PluginContract is the daemon API contract that
// the harness was built for.
type LauncherRegister struct {
	ID             string `json:"id"`
	Generation     uint64 `json:"generation"`
	Session        string `json:"session"`
	PluginContract int    `json:"pluginContract"`
}

// LauncherRegisterAnswer has either the answer of `POST /legion/v1/claims/register` or an Error. As on
// that route, a worker's answer names its tree, issue and promptAgents, and a controller's names none.
type LauncherRegisterAnswer struct {
	*claim.RegisterResponse
	ID    string `json:"id"`
	Error string `json:"error,omitempty"`
}

func (f LauncherRegister) Validate() error {
	if err := validateAgentRequest(TypeLauncherRegister, f.ID, f.Generation, f.Session); err != nil {
		return err
	}
	switch {
	case !canonicalUUID(f.Session):
		return fmt.Errorf("%w: launcher_register session %q is no canonical UUID", ErrMalformedFrame, f.Session)
	case f.PluginContract < 0:
		return fmt.Errorf("%w: launcher_register pluginContract is %d", ErrMalformedFrame, f.PluginContract)
	}
	return nil
}

func (f LauncherRegisterAnswer) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_register_answer carries no id", ErrMalformedFrame)
	case (f.RegisterResponse != nil) == (f.Error != ""):
		return fmt.Errorf("%w: launcher_register_answer carries not exactly one of a registration and an error", ErrMalformedFrame)
	case f.RegisterResponse != nil && (f.ClaimToken == "" || f.Generation == 0 || f.Secret == "" || f.Role == ""):
		return fmt.Errorf("%w: launcher_register_answer carries a registration without its claimToken, generation, secret or role", ErrMalformedFrame)
	case f.RegisterResponse != nil && f.Role != claim.RoleController && (f.Tree == "" || f.Issue == "" || f.PromptAgents == nil):
		return fmt.Errorf("%w: launcher_register_answer carries a worker's registration without its tree, issue or promptAgents", ErrMalformedFrame)
	}
	return nil
}

// LauncherHarnessState replaces the whole state of the sessions of the harness's run of Generation for
// the claim of its connection. The harness sends it after each saved change and on each new connection.
// Revision is saved and only grows. It lists only the sessions for which the daemon has something to do:
// those that keep their broker identity and those that hold a workspace.
type LauncherHarnessState struct {
	ID         string                   `json:"id"`
	Generation uint64                   `json:"generation"`
	Revision   uint64                   `json:"revision"`
	Sessions   []LauncherHarnessSession `json:"sessions"`
}

// LauncherHarnessSession is one session of a LauncherHarnessState. KeepIdentity says that the secrets
// broker must keep the session's registration, and a line that leaves it out is malformed. A Parent that
// the state does not list is an idle session.
type LauncherHarnessSession struct {
	Session      string                    `json:"session"`
	Parent       string                    `json:"parent,omitempty"`
	KeepIdentity bool                      `json:"keepIdentity"`
	Workspace    *LauncherHarnessWorkspace `json:"workspace,omitempty"`
}

// LauncherHarnessWorkspace is the exact binding of a held workspace. ExecutorIncarnation is the UUID of
// the executor's registration, and HostRef is `pod:<pod UID>` or `host:<host>`. A child that works in its
// parent's workspace has the same values.
type LauncherHarnessWorkspace struct {
	Revision            uint64 `json:"revision"`
	ExecutorID          string `json:"executorId"`
	ExecutorIncarnation string `json:"executorIncarnation"`
	HostRef             string `json:"hostRef"`
}

// LauncherHarnessStateAnswer has either the saved Revision or an Error.
type LauncherHarnessStateAnswer struct {
	ID       string `json:"id"`
	Revision uint64 `json:"revision,omitempty"`
	Error    string `json:"error,omitempty"`
}

// UnmarshalJSON requires the sessions array: a line without it, or with null, could read as a state that
// holds nothing, and a state replaces the whole of the last one. It refuses null for id, generation and
// revision. Each error it returns, a field of the wrong JSON type among them, is an ErrMalformedFrame.
func (f *LauncherHarnessState) UnmarshalJSON(data []byte) error {
	type plain LauncherHarnessState
	var line struct {
		plain
		Sessions *[]LauncherHarnessSession `json:"sessions"`
	}
	if err := json.Unmarshal(data, &line); err != nil {
		if errors.Is(err, ErrMalformedFrame) {
			return err
		}
		return fmt.Errorf("%w: launcher_harness_state: %w", ErrMalformedFrame, err)
	}
	if line.Sessions == nil {
		return fmt.Errorf("%w: launcher_harness_state carries no sessions array", ErrMalformedFrame)
	}
	if err := refuseNull(data, "launcher_harness_state", "id", "generation", "revision"); err != nil {
		return err
	}
	*f = LauncherHarnessState(line.plain)
	f.Sessions = *line.Sessions
	if f.Sessions == nil {
		f.Sessions = []LauncherHarnessSession{}
	}
	return nil
}

// UnmarshalJSON requires keepIdentity, and refuses null for session. Each error it returns, a field of the
// wrong JSON type among them, is an ErrMalformedFrame.
func (s *LauncherHarnessSession) UnmarshalJSON(data []byte) error {
	type plain LauncherHarnessSession
	var row struct {
		plain
		KeepIdentity *bool `json:"keepIdentity"`
	}
	if err := json.Unmarshal(data, &row); err != nil {
		return fmt.Errorf("%w: a harness session: %w", ErrMalformedFrame, err)
	}
	if row.KeepIdentity == nil {
		return fmt.Errorf("%w: a harness session carries no keepIdentity", ErrMalformedFrame)
	}
	if err := refuseNull(data, "a harness session", "session"); err != nil {
		return err
	}
	*s = LauncherHarnessSession(row.plain)
	s.KeepIdentity = *row.KeepIdentity
	return nil
}

// UnmarshalJSON refuses null for each field of a workspace, since a workspace is whole or absent. Each
// error it returns, a field of the wrong JSON type among them, is an ErrMalformedFrame.
func (w *LauncherHarnessWorkspace) UnmarshalJSON(data []byte) error {
	type plain LauncherHarnessWorkspace
	var held plain
	if err := json.Unmarshal(data, &held); err != nil {
		return fmt.Errorf("%w: a harness workspace: %w", ErrMalformedFrame, err)
	}
	if err := refuseNull(data, "a harness workspace", "revision", "executorId", "executorIncarnation", "hostRef"); err != nil {
		return err
	}
	*w = LauncherHarnessWorkspace(held)
	return nil
}

func refuseNull(data []byte, what string, keys ...string) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrMalformedFrame, what, err)
	}
	for _, key := range keys {
		if raw, given := fields[key]; given && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%w: %s carries null for %s", ErrMalformedFrame, what, key)
		}
	}
	return nil
}

// Validate checks what the daemon can know of a state: valid UUIDs, no session twice, no circle of
// parents, a whole workspace or none, and one executorId and one hostRef for each executorIncarnation.
// What the claim holds, the epoch and the revision before are the daemon's to check.
func (f LauncherHarnessState) Validate() error {
	malformed := func(format string, args ...any) error {
		return fmt.Errorf("%w: launcher_harness_state "+format, append([]any{ErrMalformedFrame}, args...)...)
	}
	switch {
	case f.ID == "":
		return malformed("carries no id")
	case f.Generation == 0:
		return malformed("carries no generation")
	case f.Revision == 0:
		return malformed("carries no revision")
	}
	parents := make(map[string]string, len(f.Sessions))
	executors := make(map[string]LauncherHarnessWorkspace)
	for _, s := range f.Sessions {
		if !canonicalUUID(s.Session) {
			return malformed("session %q is no canonical UUID", s.Session)
		}
		if _, twice := parents[s.Session]; twice {
			return malformed("lists session %s twice", s.Session)
		}
		if s.Parent != "" && !canonicalUUID(s.Parent) {
			return malformed("session %s has the parent %q, which is no canonical UUID", s.Session, s.Parent)
		}
		parents[s.Session] = s.Parent
		if s.Workspace == nil {
			if !s.KeepIdentity {
				return malformed("lists session %s, which neither keeps its identity nor holds a workspace", s.Session)
			}
			continue
		}
		if err := s.Workspace.validate(); err != nil {
			return malformed("session %s %v", s.Session, err)
		}
		held := *s.Workspace
		if prior, ok := executors[held.ExecutorIncarnation]; ok && (prior.ExecutorID != held.ExecutorID || prior.HostRef != held.HostRef) {
			return malformed("names two executors or two hosts for the executorIncarnation %s", held.ExecutorIncarnation)
		}
		executors[held.ExecutorIncarnation] = held
	}
	const (
		walking = iota + 1
		rooted
	)
	marks := make(map[string]int, len(parents))
	for start := range parents {
		var chain []string
		at := start
		for {
			parent, listed := parents[at]
			if !listed || marks[at] == rooted {
				break
			}
			if marks[at] == walking {
				return malformed("has a circle of parents through session %s", at)
			}
			marks[at] = walking
			chain = append(chain, at)
			if parent == "" {
				break
			}
			at = parent
		}
		for _, session := range chain {
			marks[session] = rooted
		}
	}
	return nil
}

func (w LauncherHarnessWorkspace) validate() error {
	switch {
	case w.Revision == 0:
		return errors.New("has a workspace without its revision")
	case !word(w.ExecutorID):
		return errors.New("has a workspace without an executorId")
	case !canonicalUUID(w.ExecutorIncarnation):
		return fmt.Errorf("has a workspace whose executorIncarnation %q is no canonical UUID", w.ExecutorIncarnation)
	case !validHostRef(w.HostRef):
		return fmt.Errorf("has a workspace whose hostRef %q is neither pod:<uid> nor host:<host>", w.HostRef)
	}
	return nil
}

func (f LauncherHarnessStateAnswer) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_harness_state_answer carries no id", ErrMalformedFrame)
	case (f.Revision != 0) == (f.Error != ""):
		return fmt.Errorf("%w: launcher_harness_state_answer carries not exactly one of a revision and an error", ErrMalformedFrame)
	}
	return nil
}

// ReleaseOpID is the opId of the release of the workspace of the launch that Dispatch confirmed with run
// and launch. For a task, run is the ID of its attempt.
func ReleaseOpID(run string, launch uint64) string {
	return releaseOpPrefix + run + ":" + strconv.FormatUint(launch, 10)
}

// RetireOpID is the opId of the retirement of the executor whose registration is incarnation. It names no
// launch, because a launch can see two executors when the first one dies.
func RetireOpID(incarnation string) string { return retireOpPrefix + incarnation }

func validReleaseOpID(op string) bool {
	rest, prefixed := strings.CutPrefix(op, releaseOpPrefix)
	run, launch, separated := strings.Cut(rest, ":")
	n, err := strconv.ParseUint(launch, 10, 64)
	return prefixed && separated && releaseOpRun.MatchString(run) && err == nil && n != 0 && strconv.FormatUint(n, 10) == launch
}

// LauncherLifecycleTarget is what a LauncherWorkspaceRelease names beside its id: the run, the opId, the
// session of the launch, and the workspace that the daemon froze when it decided the stop. A repeat has a
// new id and the same target.
type LauncherLifecycleTarget struct {
	Generation uint64                   `json:"generation"`
	OpID       string                   `json:"opId"`
	Session    string                   `json:"session"`
	Workspace  LauncherHarnessWorkspace `json:"workspace"`
}

// LauncherWorkspaceRelease orders the release of the workspace of the session of a launch that Dispatch
// confirmed. Its opId is ReleaseOpID of that launch.
type LauncherWorkspaceRelease struct {
	ID string `json:"id"`
	LauncherLifecycleTarget
}

// LauncherWorkspaceReleaseAnswer answers a LauncherWorkspaceRelease of the same id and opId. State is
// LifecycleReleased, LifecyclePending, LifecycleStale or LifecycleRefused. WorkspaceRevision and Reason
// are optional in every state: the harness may name the revision it released, and the reason of a state.
type LauncherWorkspaceReleaseAnswer struct {
	ID                string `json:"id"`
	OpID              string `json:"opId"`
	State             string `json:"state"`
	WorkspaceRevision uint64 `json:"workspaceRevision,omitempty"`
	Reason            string `json:"reason,omitempty"`
}

// LauncherExecutorEnded is the positive statement that an executor ended. For a pod, it has the pod UID,
// the container's incarnation and the source, as the node confirmed them to the daemon. For a pane, the
// service that owns the cgroup states that the executor and all its tools have ended.
type LauncherExecutorEnded struct {
	PodUID               string `json:"podUid,omitempty"`
	ContainerIncarnation string `json:"containerIncarnation,omitempty"`
	Source               string `json:"source"`
	Statement            string `json:"statement,omitempty"`
}

// LauncherExecutorRetire orders the retirement of an executor that ended. Its opId is RetireOpID of
// ExecutorIncarnation.
type LauncherExecutorRetire struct {
	ID                  string                `json:"id"`
	Generation          uint64                `json:"generation"`
	OpID                string                `json:"opId"`
	Session             string                `json:"session"`
	ExecutorID          string                `json:"executorId"`
	ExecutorIncarnation string                `json:"executorIncarnation"`
	HostRef             string                `json:"hostRef"`
	Ended               LauncherExecutorEnded `json:"ended"`
}

// LauncherExecutorRetireAnswer answers a LauncherExecutorRetire of the same id and opId. State is
// LifecycleRetired, LifecyclePending, LifecycleStale or LifecycleRefused. Reason is optional in every state.
type LauncherExecutorRetireAnswer struct {
	ID     string `json:"id"`
	OpID   string `json:"opId"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

func (f LauncherWorkspaceRelease) Validate() error {
	t := f.LauncherLifecycleTarget
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_workspace_release carries no id", ErrMalformedFrame)
	case t.Generation == 0:
		return fmt.Errorf("%w: launcher_workspace_release carries no generation", ErrMalformedFrame)
	case !validReleaseOpID(t.OpID):
		return fmt.Errorf("%w: launcher_workspace_release opId %q is not launch-stop:<run>:<launch>", ErrMalformedFrame, t.OpID)
	case !canonicalUUID(t.Session):
		return fmt.Errorf("%w: launcher_workspace_release session %q is no canonical UUID", ErrMalformedFrame, t.Session)
	}
	if err := t.Workspace.validate(); err != nil {
		return fmt.Errorf("%w: launcher_workspace_release %v", ErrMalformedFrame, err)
	}
	return nil
}

func (f LauncherWorkspaceReleaseAnswer) Validate() error {
	switch {
	case f.ID == "" || !validReleaseOpID(f.OpID):
		return fmt.Errorf("%w: launcher_workspace_release_answer carries no id, or an opId %q that is not launch-stop:<run>:<launch>", ErrMalformedFrame, f.OpID)
	case !validLifecycleAnswer(f.State, LifecycleReleased):
		return fmt.Errorf("%w: launcher_workspace_release_answer state %q is not released, pending, stale or refused", ErrMalformedFrame, f.State)
	}
	return nil
}

// ValidFor reports whether e is a positive statement of the end of the executor on host: for `pod:<uid>`
// the same pod UID, a container incarnation and a source; for `host:<host>` a statement and a source.
func (e LauncherExecutorEnded) ValidFor(host string) bool {
	if !word(e.Source) {
		return false
	}
	switch {
	case strings.HasPrefix(host, podHostPrefix):
		return word(e.PodUID) && host == ExecutorHostRef(e.PodUID) && word(e.ContainerIncarnation) && e.Statement == ""
	case strings.HasPrefix(host, paneHostPrefix):
		return strings.TrimSpace(e.Statement) != "" && e.PodUID == "" && e.ContainerIncarnation == ""
	}
	return false
}

func (f LauncherExecutorRetire) Validate() error {
	switch {
	case f.ID == "":
		return fmt.Errorf("%w: launcher_executor_retire carries no id", ErrMalformedFrame)
	case f.Generation == 0:
		return fmt.Errorf("%w: launcher_executor_retire carries no generation", ErrMalformedFrame)
	case !canonicalUUID(f.Session):
		return fmt.Errorf("%w: launcher_executor_retire session %q is no canonical UUID", ErrMalformedFrame, f.Session)
	case !word(f.ExecutorID):
		return fmt.Errorf("%w: launcher_executor_retire carries no executorId", ErrMalformedFrame)
	case !canonicalUUID(f.ExecutorIncarnation):
		return fmt.Errorf("%w: launcher_executor_retire executorIncarnation %q is no canonical UUID", ErrMalformedFrame, f.ExecutorIncarnation)
	case f.OpID != RetireOpID(f.ExecutorIncarnation):
		return fmt.Errorf("%w: launcher_executor_retire opId %q is not %q", ErrMalformedFrame, f.OpID, RetireOpID(f.ExecutorIncarnation))
	case !validHostRef(f.HostRef):
		return fmt.Errorf("%w: launcher_executor_retire hostRef %q is neither pod:<uid> nor host:<host>", ErrMalformedFrame, f.HostRef)
	case !f.Ended.ValidFor(f.HostRef):
		return fmt.Errorf("%w: launcher_executor_retire ended is no positive statement of the end on %s", ErrMalformedFrame, f.HostRef)
	}
	return nil
}

func (f LauncherExecutorRetireAnswer) Validate() error {
	switch {
	case f.ID == "" || !validRetireOpID(f.OpID):
		return fmt.Errorf("%w: launcher_executor_retire_answer carries no id, or an opId %q that is not executor-end:<incarnation>", ErrMalformedFrame, f.OpID)
	case !validLifecycleAnswer(f.State, LifecycleRetired):
		return fmt.Errorf("%w: launcher_executor_retire_answer state %q is not retired, pending, stale or refused", ErrMalformedFrame, f.State)
	}
	return nil
}

func validRetireOpID(op string) bool {
	incarnation, ok := strings.CutPrefix(op, retireOpPrefix)
	return ok && canonicalUUID(incarnation)
}

// validLifecycleAnswer reports whether state is one that part 8's table allows for an answer whose success
// is success. workspaceRevision and reason are optional there, so no state requires or refuses either.
func validLifecycleAnswer(state, success string) bool {
	return state == success || state == LifecyclePending || state == LifecycleStale || state == LifecycleRefused
}

// ValidateEnrolledHarness checks a start for a harness that holds its connection itself. Such a start
// carries no secret, so that the daemon can send it again to each process of the harness that holds the
// connection: it names the claim and an agent of AgentProgramGoHarness, and it carries no argv, no env,
// no GitHub credential, no provider keys, no tool servers, no resume, and no command of the agent order
// (executable, beside, pluginDirs or skillInstaller), and of files only the role's text, under the name of
// Agent.RoleTextFile.
func (f LauncherStart) ValidateEnrolledHarness() error {
	malformed := func(what string) error {
		return fmt.Errorf("%w: launcher_start to a harness %s", ErrMalformedFrame, what)
	}
	if err := f.validate(false); err != nil {
		return err
	}
	order := f.Agent
	switch {
	case order == nil || order.Program != AgentProgramGoHarness:
		return malformed("orders no agent of " + AgentProgramGoHarness)
	case !ValidHarnessClaim(f.Claim):
		return malformed(fmt.Sprintf("names claim %q, which is no claim token", f.Claim))
	case len(f.Argv) != 0:
		return malformed("carries an argv")
	case len(f.Env) != 0:
		return malformed("carries env")
	case f.GitHubCredential != nil:
		return malformed("carries a gitHubCredential")
	case f.ResumeSessionID != "":
		return malformed("names a resumeSessionId")
	case order.ProviderEnvDir != "":
		return malformed("names a providerEnvDir")
	case len(order.ToolServers) != 0:
		return malformed("names toolServers")
	case order.Executable != "":
		return malformed("names an executable")
	case len(order.Beside) != 0:
		return malformed("names beside commands")
	case len(order.PluginDirs) != 0:
		return malformed("names pluginDirs")
	case order.SkillInstaller != "":
		return malformed("names a skillInstaller")
	case order.RoleTextFile == "":
		return malformed("names no roleTextFile")
	case path.Base(order.RoleTextFile) != HarnessRoleTextFile:
		return malformed(fmt.Sprintf("names the roleTextFile %q, whose name is not %s", order.RoleTextFile, HarnessRoleTextFile))
	}
	if _, prompt := f.Files[HarnessRoleTextFile]; !prompt || len(f.Files) != 1 {
		return malformed("carries files other than the role's text " + HarnessRoleTextFile)
	}
	return nil
}

func canonicalUUID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id != uuid.Nil && id.String() == s
}

func word(s string) bool {
	return s != "" && !strings.ContainsFunc(s, unicode.IsSpace)
}

func validHostRef(host string) bool {
	if rest, ok := strings.CutPrefix(host, podHostPrefix); ok {
		return word(rest) && !strings.Contains(rest, ":")
	}
	rest, ok := strings.CutPrefix(host, paneHostPrefix)
	return ok && word(rest)
}

func (LauncherHarnessChallenge) FrameType() string       { return TypeLauncherHarnessChallenge }
func (LauncherHarnessProof) FrameType() string           { return TypeLauncherHarnessProof }
func (LauncherRegister) FrameType() string               { return TypeLauncherRegister }
func (LauncherRegisterAnswer) FrameType() string         { return TypeLauncherRegisterAnswer }
func (LauncherHarnessState) FrameType() string           { return TypeLauncherHarnessState }
func (LauncherHarnessStateAnswer) FrameType() string     { return TypeLauncherHarnessStateAnswer }
func (LauncherWorkspaceRelease) FrameType() string       { return TypeLauncherWorkspaceRelease }
func (LauncherWorkspaceReleaseAnswer) FrameType() string { return TypeLauncherWorkspaceReleaseAnswer }
func (LauncherExecutorRetire) FrameType() string         { return TypeLauncherExecutorRetire }
func (LauncherExecutorRetireAnswer) FrameType() string   { return TypeLauncherExecutorRetireAnswer }

func (f LauncherHarnessChallenge) MarshalJSON() ([]byte, error) {
	type plain LauncherHarnessChallenge
	return marshalFrame(TypeLauncherHarnessChallenge, plain(f))
}

func (f LauncherHarnessProof) MarshalJSON() ([]byte, error) {
	type plain LauncherHarnessProof
	return marshalFrame(TypeLauncherHarnessProof, plain(f))
}

func (f LauncherRegister) MarshalJSON() ([]byte, error) {
	type plain LauncherRegister
	return marshalFrame(TypeLauncherRegister, plain(f))
}

func (f LauncherRegisterAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherRegisterAnswer
	return marshalFrame(TypeLauncherRegisterAnswer, plain(f))
}

// MarshalJSON writes an empty state's sessions as [], never null.
func (f LauncherHarnessState) MarshalJSON() ([]byte, error) {
	type plain LauncherHarnessState
	if f.Sessions == nil {
		f.Sessions = []LauncherHarnessSession{}
	}
	return marshalFrame(TypeLauncherHarnessState, plain(f))
}

func (f LauncherHarnessStateAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherHarnessStateAnswer
	return marshalFrame(TypeLauncherHarnessStateAnswer, plain(f))
}

func (f LauncherWorkspaceRelease) MarshalJSON() ([]byte, error) {
	type plain LauncherWorkspaceRelease
	return marshalFrame(TypeLauncherWorkspaceRelease, plain(f))
}

func (f LauncherWorkspaceReleaseAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherWorkspaceReleaseAnswer
	return marshalFrame(TypeLauncherWorkspaceReleaseAnswer, plain(f))
}

func (f LauncherExecutorRetire) MarshalJSON() ([]byte, error) {
	type plain LauncherExecutorRetire
	return marshalFrame(TypeLauncherExecutorRetire, plain(f))
}

func (f LauncherExecutorRetireAnswer) MarshalJSON() ([]byte, error) {
	type plain LauncherExecutorRetireAnswer
	return marshalFrame(TypeLauncherExecutorRetireAnswer, plain(f))
}
