package launcher

import (
	"errors"
	"io/fs"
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
	root := m.ghRoot(nil)
	if root == "" {
		answer.Error = "this launcher knows its gh directory only from a start"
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
