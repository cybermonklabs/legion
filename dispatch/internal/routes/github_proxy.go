package routes

import (
	"log/slog"
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/accesslog"
	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapi"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

func (r *router) apiGithubRest(w http.ResponseWriter, req *http.Request) {
	login, ok := r.login(w, req)
	if !ok {
		return
	}
	var caller githubapi.Reader
	if database := r.ctx.apiDeps.Store; database != nil {
		reader, err := api.ReadGitHubReader(req.Context(), database, login)
		if err != nil {
			if !accesslog.ClosedByClient(w, err) {
				slog.Error("dispatch: the GitHub proxy could not read what its caller sees", apirefusal.LogFields(err)...)
			}
			apirefusal.Write(w, req, routing.FormOfPath(req), apicode.InternalError, "the GitHub proxy could not read what kind of member its caller is")
			return
		}
		if reader.Restricted() {
			apirefusal.Write(w, req, routing.FormOfPath(req), apicode.RestrictedMember, "the GitHub proxy is served to no restricted member")
			return
		}
		if !reader.SeesEverything() {
			caller = reader
		}
	}
	githubapi.ProxyREST(w, req, r.ctx.apiDeps.GitHub, r.ctx.gitHubFacts, caller)
}
