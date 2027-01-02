package routes

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/accesslog"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/apirefusal"
	"github.com/cybermonklabs/legion/dispatch/internal/auth"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

const forwardedForRefusal = "Dispatch reads the address of a caller behind a trusted proxy from the second-to-last entry of one X-Forwarded-For line, " +
	"the entry the proxy appends, and this request carries no such line"

func (r *router) resolveClientAddress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		address, err := auth.ResolveForwardedAddress(req, r.ctx.trustedProxies)
		if err != nil {
			accesslog.Refused(w, req, addressWords(), func(w http.ResponseWriter, req *http.Request) {
				apirefusal.Write(w, req, routing.FormOfPath(req), apicode.ForwardedForInvalid, forwardedForRefusal)
			}, r.ctx.apiDeps.Shares)
			return
		}
		next.ServeHTTP(w, req.WithContext(auth.WithForwardedAddress(req.Context(), address)))
	})
}
