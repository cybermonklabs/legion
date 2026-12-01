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
			if read, ok := httpStatusField(info, expr); ok {
				reads = append(reads, read)
				return false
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

func httpStatusField(info *types.Info, expr ast.Expr) (boundaryRead, bool) {
	sel, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return boundaryRead{}, false
	}
	for _, field := range []struct{ path, typ, name, display string }{
		{"net/http", "Response", "StatusCode", "http.Response.StatusCode"},
		{dispatchPath, "Error", "Status", "dispatch.Error.Status"},
		{daemonModule + "/internal/githubrest", "Answer", "Status", "githubrest.Answer.Status"},
		{daemonModule + "/internal/cipher", "APIError", "Status", "cipher.APIError.Status"},
	} {
		if sel.Sel.Name == field.name && fieldOf(info, sel, field.path, field.typ) {
			return boundaryRead{sel.Sel.Pos(), field.display}, true
		}
	}
	return boundaryRead{}, false
}

const dispatchPath = daemonModule + "/internal/dispatch"

// rememberDispatchResponseCode records the local receiving the second result
// of DispatchResponse. Carrying that result isn't a decision; comparing it is.
func rememberDispatchResponseCode(info *types.Info, n ast.Node, codes map[types.Object]bool) {
	var code *ast.Ident
	var rhs []ast.Expr
	switch n := n.(type) {
	case *ast.AssignStmt:
		if len(n.Lhs) == 3 {
			code, _ = ast.Unparen(n.Lhs[1]).(*ast.Ident)
			rhs = n.Rhs
		}
	case *ast.ValueSpec:
		if len(n.Names) == 3 {
			code, rhs = n.Names[1], n.Values
		}
	}
	if code == nil || code.Name == "_" || len(rhs) != 1 {
		return
	}
	call, ok := ast.Unparen(rhs[0]).(*ast.CallExpr)
	if !ok {
		return
	}
	fn, ok := objectOf(info, call.Fun).(*types.Func)
	if ok && isFunc(fn, dispatchPath, "DispatchResponse") {
		if recv := fn.Signature().Recv(); recv != nil && pointsTo(recv.Type(), dispatchPath, "Error") {
			codes[info.ObjectOf(code)] = true
		}
	}
}

func dispatchCodeReads(info *types.Info, n ast.Node, codes map[types.Object]bool) []boundaryRead {
	var reads []boundaryRead
	for _, operand := range comparedOperands(n) {
		switch x := boundaryOperand(info, operand).(type) {
		case *ast.SelectorExpr:
			if read, ok := dispatchCodeField(info, x); ok {
				reads = append(reads, read)
			}
		case *ast.Ident:
			if codes[info.Uses[x]] {
				reads = append(reads, boundaryRead{x.Pos(), "dispatch.Error.DispatchResponse code"})
			}
		}
	}
	return reads
}

func dispatchCodeField(info *types.Info, expr ast.Expr) (boundaryRead, bool) {
	if sel, ok := expr.(*ast.SelectorExpr); ok && sel.Sel.Name == "Code" && fieldOf(info, sel, dispatchPath, "Error") {
		return boundaryRead{sel.Sel.Pos(), "dispatch.Error.Code"}, true
	}
	return boundaryRead{}, false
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
