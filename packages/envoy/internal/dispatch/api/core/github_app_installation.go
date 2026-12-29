package core

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func GithubRepoPath(r *http.Request) (owner, name string, err error) {
	owner, name, err = ParseSourceRepo(r.PathValue("owner") + "/" + r.PathValue("repo"))
	if err != nil {
		return "", "", Errorf(apicode.InvalidRepository, `the path must name a repository "owner/name" (got %q)`,
			r.PathValue("owner")+"/"+r.PathValue("repo"))
	}
	return owner, name, nil
}
