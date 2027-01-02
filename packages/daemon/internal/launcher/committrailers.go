package launcher

import (
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	commitTrailersFile = "commit-trailers.toml"
	jjConfigVariable   = "JJ_CONFIG"
)

func withCommitTrailers(env []string, file string) []string {
	files := shimwire.EnvValue(env, jjConfigVariable)
	if files == "" {
		home := shimwire.EnvValue(env, "HOME")
		config := shimwire.EnvValue(env, "XDG_CONFIG_HOME")
		if !filepath.IsAbs(config) {
			config = filepath.Join(home, ".config")
		}
		files = strings.Join([]string{
			filepath.Join(config, "jj", "config.toml"), filepath.Join(home, ".jjconfig.toml"), filepath.Join(config, "jj", "conf.d"),
		}, string(filepath.ListSeparator))
	}
	return mergeEnv(env, []string{jjConfigVariable + "=" + files + string(filepath.ListSeparator) + file})
}

func writeCommitTrailers(dir string, env []string, conversation string) error {
	trailers := workspace.CommitTrailers{
		Session: conversation,
		Role:    claim.Role(shimwire.EnvValue(env, "LEGION_ROLE")),
		Issue:   shimwire.EnvValue(env, "LEGION_ISSUE_TRAILER"),
		Email:   shimwire.EnvValue(env, "JJ_EMAIL"),
	}
	if work := shimwire.EnvValue(env, "LEGION_WORKSPACE"); work != "" {
		trailers.Repositories = workspace.JJStores(work)
	}
	return writeBesideKey(dir, commitTrailersFile, strings.TrimSuffix(trailers.JJConfig(), "\n"))
}
