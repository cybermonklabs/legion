package launcher

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// checkGitHubCredential answers a launcher_credential_check at once, from one bounded read of the
// slot's hosts.yml it names, beneath this launcher's gh directory (ghRoot) and read as a regular
// file, never through a link (ghconfig.DirToken): OK where it holds a token whose SHA-256 is the
// check's digest, false where it holds another. A file the kubelet has not projected yet is a wait,
// false with no error, which the daemon asks again; a malformed check, a launcher with no gh
// directory configured and a read that fails for another reason are answered with the error.
func (m *manager) checkGitHubCredential(command shimwire.LauncherCredentialCheck) shimwire.LauncherCredentialCheckResult {
	answer := shimwire.LauncherCredentialCheckResult{ID: command.ID}
	if err := command.Validate(); err != nil {
		answer.Error = err.Error()
		return answer
	}
	root := m.ghRoot(os.Environ())
	if root == "" {
		answer.Error = "this launcher has no configured gh directory or LEGION_GH_OWNERS_DIR"
		return answer
	}
	token, err := ghconfig.DirToken(filepath.Join(root, filepath.Dir(filepath.FromSlash(command.HostsFile))))
	if errors.Is(err, fs.ErrNotExist) {
		return answer
	}
	if err != nil {
		answer.Error = err.Error()
		return answer
	}
	answer.OK = shimwire.GitHubTokenDigest(token) == command.TokenDigest
	return answer
}

// answerGitHubCredential writes the answer of command (checkGitHubCredential) on the connection's
// one writer, whose writes are serialized, as the command reader reads the check: it does not wait
// behind a queued start, which may itself wait for the slot's projected credential, so a check
// asked while a start waits is answered.
func (m *manager) answerGitHubCredential(writer *shimwire.Writer, command shimwire.LauncherCredentialCheck) {
	if err := writer.WriteFrame(m.checkGitHubCredential(command)); err != nil {
		m.logf("launcher: answer the credential check %s: %v", command.ID, err)
	}
}
