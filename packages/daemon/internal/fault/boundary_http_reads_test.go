package fault_test

import (
	"go/ast"
	"go/types"
	"strings"
)

// httpReads recognizes wire statuses used as a decision, not statuses carried
// to a log, delivered to a client, or passed to a policy. Inspect arithmetic
// below the comparison too: a response divided by 100 is still a status read.
func httpReads(info *types.Info, n ast.Node) []boundaryRead {
	if call, ok := n.(*ast.CallExpr); ok {
		obj := objectOf(info, call.Fun)
		if isFunc(obj, "github.com/sjawhar/envoy/httpoutage", "Is") {
			return []boundaryRead{{identifierPos(call.Fun), "httpoutage.Is"}}
		}
		if fn, ok := obj.(*types.Func); ok {
			if recv := fn.Signature().Recv(); recv != nil && fn.Name() == "Permanent" && pointsTo(recv.Type(), "github.com/sjawhar/envoy/internal/cipherclient", "RefusedError") {
				return []boundaryRead{{identifierPos(call.Fun), "cipherclient.RefusedError.Permanent"}}
			}
		}
	}
	var reads []boundaryRead
	for _, operand := range comparedOperands(n) {
		ast.Inspect(boundaryOperand(info, operand), func(node ast.Node) bool {
			expr, ok := node.(ast.Expr)
			if !ok {
				return false
			}
			if call, ok := expr.(*ast.CallExpr); ok {
				return info.Types[call.Fun].IsType()
			}
			if sel, ok := expr.(*ast.SelectorExpr); ok {
				for _, field := range []struct{ path, typ, name, display string }{
					{"net/http", "Response", "StatusCode", "http.Response.StatusCode"},
					{daemonModule + "/internal/dispatch", "Error", "Status", "dispatch.Error.Status"},
					{daemonModule + "/internal/githubrest", "Answer", "Status", "githubrest.Answer.Status"},
					{daemonModule + "/internal/cipher", "APIError", "Status", "cipher.APIError.Status"},
				} {
					if sel.Sel.Name == field.name && fieldOf(info, sel, field.path, field.typ) {
						reads = append(reads, boundaryRead{sel.Sel.Pos(), field.display})
						return false
					}
				}
			}
			if obj, ok := objectOf(info, expr).(*types.Const); ok && inPackage(obj, "net/http") && strings.HasPrefix(obj.Name(), "Status") {
				reads = append(reads, boundaryRead{identifierPos(expr), "http." + obj.Name()})
				return false
			}
			return true
		})
	}
	return reads
}

// HTTP's status type is shared. These packages (or files in a package that
// calls several systems) own the named clients. Unknown clients are still
// checked, with "daemon API" as the label. The Kubernetes and Envoy policies
// of dispatch://INFRA-6266 own their reads separately. claimstart compares the
// handler's own reply, which has not crossed a boundary.
func httpBoundary(path, file string) string {
	switch strings.TrimPrefix(path, daemonModule+"/") {
	case "internal/notify", "internal/controller":
		return "" // Envoy policy of dispatch://INFRA-6266.
	case "internal/runtime/sandbox":
		if file == "busy.go" {
			return ""
		} // Kubernetes policy of dispatch://INFRA-6266.
	case "internal/api":
		if file == "claimstart.go" {
			return ""
		} // HTTP answer composed by this handler.
	case "internal/dispatch":
		return "Dispatch"
	case "internal/githubrest", "internal/appauth", "internal/ghbranch", "internal/leakguard":
		return "GitHub"
	case "internal/cipher":
		return "broker"
	case "internal/workspace", "internal/repocache":
		return "bucket"
	case "internal/daemon", "internal/supervise":
		switch file {
		case "awaiting_catchup.go", "outbox.go", "planted_http_dispatch.go":
			return "Dispatch"
		case "daemon.go", "planted_http_broker.go":
			return "broker"
		case "base_rules.go", "rate_reading.go", "repository_limits.go", "review_body.go", "review_permission.go", "planted_http_github.go":
			return "GitHub"
		case "planted_http_bucket.go":
			return "bucket"
		}
	}
	return "daemon API"
}
