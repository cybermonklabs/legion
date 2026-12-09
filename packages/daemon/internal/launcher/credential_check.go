package launcher

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// checkGitHubCredential answers a LauncherCredentialCheck from one read of the hosts.yml it names
// under this launcher's gh directory (ghRoot): a regular file that is no link and holds at most
// ghconfig.MaxFileBytes (ghconfig.DirToken), so a check never waits on the file. A file that is not
// there yet is not OK, with no error.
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

// answerGitHubCredential shares the connection's serialized writer with the command loop.
// Its caller dispatches it before the queue, so a start awaiting its gh files cannot delay it.
func (m *manager) answerGitHubCredential(writer *shimwire.Writer, command shimwire.LauncherCredentialCheck) {
	if err := writer.WriteFrame(m.checkGitHubCredential(command)); err != nil {
		m.logf("launcher: answer the credential check %s: %v", command.ID, err)
	}
}
