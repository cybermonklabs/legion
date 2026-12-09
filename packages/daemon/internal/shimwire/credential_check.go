package shimwire

import "fmt"

// TypeLauncherCredentialCheck and TypeLauncherCredentialCheckResult are the wire types of a check
// of what a slot's gh files hold and of its answer.
const TypeLauncherCredentialCheck = "launcher_credential_check"
const TypeLauncherCredentialCheckResult = "launcher_credential_check_result"

// LauncherCredentialCheck asks the launcher whether its slot's gh files hold a credential now:
// HostsFile is the default owner's hosts.yml, relative to the slot's gh directory, and TokenDigest
// the hex SHA-256 of the token it must hold, as a start names them (LauncherGitHubCredential). The
// launcher answers at once from one bounded read of the file and never waits for it. Only a
// launcher whose hello advertised the check (LauncherHello.CredentialCheck) is sent one.
type LauncherCredentialCheck struct {
	ID          string `json:"id"`
	HostsFile   string `json:"hostsFile"`
	TokenDigest string `json:"tokenDigest"`
}

// LauncherCredentialCheckResult is the launcher's answer to LauncherCredentialCheck: OK where the
// file holds a token of that digest, false where it holds another or none yet, a projection that is
// not there yet among them, so the daemon tells a stale projection from a failed read. Error is a
// check the launcher could not make at all, such as a file outside the slot's gh directory.
type LauncherCredentialCheckResult struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (LauncherCredentialCheck) FrameType() string       { return TypeLauncherCredentialCheck }
func (LauncherCredentialCheckResult) FrameType() string { return TypeLauncherCredentialCheckResult }

// MarshalJSON writes the check with its wire type, as every frame is written.
func (f LauncherCredentialCheck) MarshalJSON() ([]byte, error) {
	type plain LauncherCredentialCheck
	return marshalFrame(TypeLauncherCredentialCheck, plain(f))
}

// MarshalJSON writes the answer with its wire type, as every frame is written.
func (f LauncherCredentialCheckResult) MarshalJSON() ([]byte, error) {
	type plain LauncherCredentialCheckResult
	return marshalFrame(TypeLauncherCredentialCheckResult, plain(f))
}

// Validate refuses a check the launcher could answer nothing true of, as ErrMalformedFrame: one
// that names no id to answer by, no digest of the shape GitHubTokenDigest gives, or a hosts file
// that is no hosts.yml beneath the slot's gh directory (ghHostsFile), so the launcher reads no
// other file and compares no other shape.
func (f LauncherCredentialCheck) Validate() error {
	if f.ID == "" || !digestShape.MatchString(f.TokenDigest) {
		return fmt.Errorf("%w: credential check requires an id and a SHA-256 digest", ErrMalformedFrame)
	}
	if !ghHostsFile(f.HostsFile) {
		return fmt.Errorf("%w: credential check hostsFile is no hosts.yml under the slot's gh directory", ErrMalformedFrame)
	}
	return nil
}

// Validate refuses an answer that names no check it answers, or that both passes and fails, as
// ErrMalformedFrame.
func (f LauncherCredentialCheckResult) Validate() error {
	if f.ID == "" || f.OK && f.Error != "" {
		return fmt.Errorf("%w: credential check result requires an id and cannot both pass and fail", ErrMalformedFrame)
	}
	return nil
}
