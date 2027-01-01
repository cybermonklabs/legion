package main

import (
	"go/types"

	"golang.org/x/tools/go/ssa"
)

const consumerNamesPkg = "github.com/sjawhar/envoy/consumernames"

func (w *world) natsConfirmedCall(site *natsSite, f *types.Func, args []ssa.Value) (ok, handled bool) {
	pkg, owner := packagePath(f), receiver(f)
	subject, field := 0, ""
	switch {
	case pkg == busPkg && owner == "Client" && f.Name() == "requestConfirmed":
		subject = 1
	case pkg == busPkg && owner == "Client" && f.Name() == "requestConfirmedMsg":
		subject, field = 1, "Subject"
	case pkg == busPkg && owner == "" && f.Name() == "RequestConfirmedOnConn":
		subject = 2
	case pkg == busPkg && owner == "" && f.Name() == "RequestConfirmedMsgOnConn":
		subject, field = 2, "Subject"
	case pkg == consumerNamesPkg && owner == "Requester" && f.Name() == "Request":
		subject, field = 1, "Subject"
	case pkg == busPkg && owner == "Client" && (f.Name() == "StartRequestStoredTo" || f.Name() == "StartRequestStoredWithin"):
		if f.Name() == "StartRequestStoredWithin" {
			subject = 1
		}
		site.crossing.Role, site.crossing.Medium = "publish", "jetstream"
		site.crossing.How += ", a stored send that waits for the stream's acknowledgement"
	default:
		return false, false
	}
	if natsForwardingEntry(site.call.Parent()) {
		return false, true
	}
	if site.crossing.Role != "publish" {
		site.crossing.Role, site.crossing.Waits = "request", true
		site.crossing.How += ", a confirmed request whose publish goes through the function value publishConfirmedOn hands to publishConfirmedWith (internal/bus/confirm.go:72, :57)"
	}
	w.setNATSArgument(site, args, subject, field)
	return true, true
}

func natsForwardingEntry(fn *ssa.Function) bool {
	if fn == nil {
		return false
	}
	obj, ok := fn.Object().(*types.Func)
	if !ok {
		return false
	}
	pkg, owner := packagePath(obj), receiver(obj)
	switch {
	case pkg == busPkg && owner == "Client" && (obj.Name() == "requestConfirmed" || obj.Name() == "requestConfirmedMsg"):
		return true
	case pkg == busPkg && owner == "" && (obj.Name() == "RequestConfirmedOnConn" || obj.Name() == "RequestConfirmedMsgOnConn"):
		return true
	case pkg == busPkg && owner == "APIRequester" && obj.Name() == "RequestWithContext":
		return true
	case obj.Name() == "Request" && fn.Signature.Recv() != nil:
		requester := fn.Prog.ImportedPackage(consumerNamesPkg)
		if requester == nil {
			return false
		}
		iface, ok := requester.Pkg.Scope().Lookup("Requester").(*types.TypeName)
		if !ok {
			return false
		}
		it, ok := iface.Type().Underlying().(*types.Interface)
		return ok && types.Implements(fn.Signature.Recv().Type(), it)
	}
	return false
}

func natsSendsItsMessage(f *types.Func) bool {
	pkg, owner := packagePath(f), receiver(f)
	switch {
	case pkg == busPkg && owner == "Client" && f.Name() == "requestConfirmedMsg":
		return true
	case pkg == busPkg && owner == "" && f.Name() == "RequestConfirmedMsgOnConn":
		return true
	case pkg == consumerNamesPkg && owner == "Requester" && f.Name() == "Request":
		return true
	}
	return false
}
