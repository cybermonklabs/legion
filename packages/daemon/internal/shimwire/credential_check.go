package shimwire

import "fmt"

const TypeLauncherCredentialCheck = "launcher_credential_check"
const TypeLauncherCredentialCheckResult = "launcher_credential_check_result"

// LauncherCredentialCheck asks a pod's launcher whether a hosts.yml its slot reads holds a token:
// HostsFile is that file's slash path under the slot's gh directory (`<owner>/hosts.yml`), and
// TokenDigest the GitHubTokenDigest of the token it should hold. The launcher answers from one
// bounded read of the file as it is now, never a wait. Only a launcher whose hello said
// CredentialCheck is sent this frame: a launcher before it closes its connection on a frame it
// does not know.
type LauncherCredentialCheck struct {
	ID          string `json:"id"`
	HostsFile   string `json:"hostsFile"`
	TokenDigest string `json:"tokenDigest"`
}

// LauncherCredentialCheckResult answers one LauncherCredentialCheck. OK is the file holding the
// token of the digest; not OK with no Error is a file that holds another token or is not there
// yet. Error is a check refused or a read that failed: a malformed check, a launcher that knows no
// gh directory, or a file that is no regular hosts.yml within its bound or names no token.
type LauncherCredentialCheckResult struct {
	ID    string `json:"id"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (LauncherCredentialCheck) FrameType() string       { return TypeLauncherCredentialCheck }
func (LauncherCredentialCheckResult) FrameType() string { return TypeLauncherCredentialCheckResult }
func (f LauncherCredentialCheck) MarshalJSON() ([]byte, error) {
	type plain LauncherCredentialCheck
	return marshalFrame(TypeLauncherCredentialCheck, plain(f))
}
func (f LauncherCredentialCheckResult) MarshalJSON() ([]byte, error) {
	type plain LauncherCredentialCheckResult
	return marshalFrame(TypeLauncherCredentialCheckResult, plain(f))
}
func (f LauncherCredentialCheck) Validate() error {
	if f.ID == "" || !digestShape.MatchString(f.TokenDigest) {
		return fmt.Errorf("%w: credential check requires an id and a SHA-256 digest", ErrMalformedFrame)
	}
	if !ghHostsFile(f.HostsFile) {
		return fmt.Errorf("%w: credential check hostsFile is no hosts.yml under the slot's gh directory", ErrMalformedFrame)
	}
	return nil
}
func (f LauncherCredentialCheckResult) Validate() error {
	if f.ID == "" || f.OK && f.Error != "" {
		return fmt.Errorf("%w: credential check result requires an id and cannot both pass and fail", ErrMalformedFrame)
	}
	return nil
}
