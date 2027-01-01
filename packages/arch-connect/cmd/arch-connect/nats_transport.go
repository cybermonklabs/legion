package main

import (
	"go/constant"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/ssa"
)

const (
	envoyBusPkg = "github.com/sjawhar/envoy/envoybus"
	webhookPkg  = "github.com/sjawhar/envoy/internal/webhook"
)

func natsReceiver(c *ssa.CallCommon) ssa.Value {
	if c.IsInvoke() {
		return c.Value
	}
	if made, ok := c.Value.(*ssa.MakeClosure); ok {
		if fn, ok := made.Fn.(*ssa.Function); ok && strings.HasPrefix(fn.Synthetic, "bound method wrapper") && len(made.Bindings) == 1 {
			return made.Bindings[0]
		}
	}
	if c.StaticCallee() == nil {
		return nil
	}
	if len(c.Args) > 0 {
		return c.Args[0]
	}
	return nil
}

func natsConstruction(v ssa.Value) *ssa.Call {
	v = peel(v)
	if load, ok := v.(*ssa.UnOp); ok && load.Op == token.MUL {
		v = peel(loadedConsumer(load))
	}
	if result, ok := v.(*ssa.Extract); ok && result.Index == 0 {
		v = result.Tuple
	}
	call, _ := v.(*ssa.Call)
	return call
}

func (w *world) natsOptions(args []ssa.Value, pkg string) (store, durable string) {
	if len(args) == 0 {
		return "", ""
	}
	options := w.evaluator().stringSlice(binding{value: args[len(args)-1]})
	for _, option := range options {
		call, ok := peel(option.value).(*ssa.Call)
		if !ok {
			store, durable = "", ""
			continue
		}
		f, args := callTarget(call.Common())
		if packagePath(f) != pkg || len(args) == 0 {
			store, durable = "", ""
			continue
		}
		switch f.Name() {
		case "ExpectStream", "WithExpectStream":
			store, _ = w.text(args[0])
		case "Bind", "BindStream":
			value, _ := w.text(args[0])
			if value != "" && store != "" && value != store {
				return "", ""
			}
			if value != "" {
				store = value
			}
			if f.Name() == "Bind" && len(args) == 2 {
				durable, _ = w.text(args[1])
			}
		case "Durable":
			durable, _ = w.text(args[0])
		}
	}
	return store, durable
}

func (w *world) natsServiceCall(site *natsSite, c *ssa.CallCommon, f *types.Func, args []ssa.Value) bool {
	pkg, owner := packagePath(f), receiver(f)
	if ok, handled := w.natsConfirmedCall(site, f, args); handled {
		return ok
	}
	switch {
	case pkg == busPkg && owner == "Client":
		return w.natsBusClientCall(site, f, args)
	case pkg == busPkg && (owner == "Sender" || owner == "window"):
		switch f.Name() {
		case "PublishAsync", "PublishStoredAsync":
			site.crossing.Role, site.crossing.Medium = "publish", "jetstream"
			site.setNATSStore(natsPackageConstant(f.Pkg(), busPkg, "Stream"), "")
			site.refusal = w.natsSenderRefusal(site.call.Parent().Prog, f)
			field := ""
			if f.Name() == "PublishAsync" {
				field = "Topic"
			}
			w.setNATSArgument(site, args, 0, field)
		case "Request":
			site.crossing.Role = "request"
			site.crossing.How += ", the answer is returned through a channel"
			w.setNATSArgument(site, args, 0, "")
		default:
			return false
		}
	case pkg == webhookPkg && (owner == "Publisher" || owner == "heldPublisher"):
		if f.Name() != "PublishEachWithin" && f.Name() != "PublishHeldWithin" {
			return false
		}
		site.crossing.Role = "publish"
		site.selectsTransport = true
		w.setNATSArgument(site, args, 1, "Topic")
	case pkg == webhookPkg && owner == "storedCIPublisher" && f.Name() == "PublishStoredEachWithin":
		return w.natsBusClientCall(site, f, args)
	case owner == "Rooms" && (pkg == busPkg || pkg == envoyBusPkg):
		switch f.Name() {
		case "Publish":
			site.crossing.Role = "publish"
			w.setNATSArgument(site, args, 0, "")
		case "Subscribe":
			w.setNATSArgument(site, args, 0, "")
			w.setNATSCallback(site, args, 2)
		case "Request":
			site.crossing.Role, site.crossing.Waits = "request", true
			w.setNATSArgument(site, args, 1, "")
		case "Reply":
			site.crossing.Role = "reply"
			site.crossing.Open = "the reply subject is carried by the incoming room message"
		default:
			return false
		}
	case pkg == busPkg && owner == "APIRequester" && f.Name() == "RequestWithContext":
		site.crossing.Role, site.crossing.Waits = "request", true
		w.setNATSArgument(site, args, 1, "")
	case f.Name() == "Request" && (pkg == busPkg && owner == "RoleServiceRequester" || pkg == envoyBusPkg && owner == "RoleService"):
		site.crossing.Role, site.crossing.Waits = "request", true
		recv := natsReceiver(c)
		if makeCall := natsConstruction(recv); makeCall != nil {
			ctor, args := callTarget(makeCall.Common())
			if (packagePath(ctor) == envoyBusPkg && ctor.Name() == "ConnectRoleService" ||
				packagePath(ctor) == busPkg && ctor.Name() == "ConnectRoleServiceRequester") && len(args) > 4 {
				w.setNATSValue(site, args[4], "", "constructor "+ctor.FullName()+" argument 5")
				return true
			}
		}
		w.setNATSValue(site, recv, "subject", "receiver's configured subject")
	case pkg == busPkg && owner == "":
		return w.natsBusSubscription(site, f, args)
	default:
		return false
	}
	return true
}

func (w *world) natsBusClientCall(site *natsSite, f *types.Func, args []ssa.Value) bool {
	var subject int
	field := ""
	switch f.Name() {
	case "Subscribe", "SubscribeCore", "SubscribeQueue":
		if f.Name() == "Subscribe" && len(args) > 2 {
			site.crossing.Medium = "jetstream"
			store, _ := w.text(args[1])
			durable, _ := w.text(args[2])
			site.setNATSStore(store, durable)
			if c, ok := peel(args[0]).(*ssa.Const); ok && c.Value != nil && c.Value.Kind() == constant.String && constant.StringVal(c.Value) == "" &&
				w.natsBoundDurable(site, args[2], store) {
				subject = -1
			}
		}
		for i, arg := range args {
			if namedType(arg.Type()) == "MsgHandler" {
				w.setNATSCallback(site, args, i)
				break
			}
		}
	case "RequestCore":
		subject = 1
		site.crossing.Role, site.crossing.Waits = "request", true
	case "Publish", "PublishReportingDuplicate":
		field = "Topic"
		site.crossing.Role = "publish"
		site.selectsTransport = true
	case "PublishEachWithin", "PublishHeldWithin", "PublishWithin", "PublishReportingDuplicateWithin", "PublishAckWithin", "PublishAckWithinKeptFor", "PublishAckByKeyWithinKeptFor":
		subject, field = 1, "Topic"
		site.crossing.Role = "publish"
		site.selectsTransport = true
	case "PublishAckOn", "PublishAckByKeyOn":
		subject, field = 1, "Topic"
		site.crossing.Role = "publish"
		site.selectsTransport = true
		site.transport = "the caller's argument 3 (jetStream), a bool decided at run time, chooses core NATS (false) or JetStream (true)"
		if len(args) > 2 {
			if c, ok := peel(args[2]).(*ssa.Const); ok && c.Value != nil && c.Value.Kind() == constant.Bool {
				site.selectsTransport = false
				if constant.BoolVal(c.Value) {
					site.crossing.Medium = "jetstream"
					site.crossing.How += ", argument 3 is the constant true, so the send goes to JetStream"
				} else {
					site.crossing.How += ", argument 3 is the constant false, so the send is core NATS"
				}
			}
		}
	case "PublishCoreContext":
		subject = 1
		site.crossing.Role = "publish"
	case "PublishStoredAck", "PublishStoredAckKeptFor", "PublishStoredAs", "PublishCursorAt", "PublishRetained":
		subject = 1
		site.crossing.Role, site.crossing.Medium = "publish", "jetstream"
	case "PublishStoredEachWithin":
		subject, field = 1, "Topic"
		site.crossing.Role, site.crossing.Medium = "publish", "jetstream"
		if len(args) > 2 {
			store, _ := w.text(args[2])
			site.setNATSStore(store, "")
		}
	case "PublishEnrolledDirectSend":
		subject, field = 1, "Topic"
		site.crossing.Role, site.crossing.Medium = "publish", "jetstream"
	case "PublishCI", "PublishGithubRate":
		subject, field = 1, "Topic"
		site.crossing.Role, site.crossing.Medium = "publish", "jetstream"
		if f.Name() == "PublishCI" {
			site.setNATSStore(natsPackageConstant(f.Pkg(), "github.com/sjawhar/envoy/topology", "CIEventsStream"), "")
		} else {
			site.setNATSStore(natsPackageConstant(f.Pkg(), busPkg, "Stream"), "")
		}
	default:
		return false
	}
	w.setNATSArgument(site, args, subject, field)
	return true
}

func natsPackageConstant(pkg *types.Package, path, name string) string {
	if pkg.Path() != path {
		for _, imp := range pkg.Imports() {
			if imp.Path() == path {
				return natsPackageConstant(imp, path, name)
			}
		}
		return ""
	}
	if obj, ok := pkg.Scope().Lookup(name).(*types.Const); ok && obj.Val().Kind() == constant.String {
		return constant.StringVal(obj.Val())
	}
	return ""
}
