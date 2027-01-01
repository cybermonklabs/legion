package main

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/ssa"
)

const (
	natsPkg      = "github.com/nats-io/nats.go"
	jetstreamPkg = natsPkg + "/jetstream"
	busPkg       = "github.com/sjawhar/envoy/internal/bus"
)

type natsSite struct {
	at               end
	api, method      string
	crossing         via
	alternatives     []via
	receive          *end
	alsoReceive      []end
	subject          ssa.Value
	subjectField     string
	selectsTransport bool
	transport        string
	streamHeader     natsStreamHeader
	streamHeaderAt   string
	nameHow          string
	moreNames        []natsRendered
	call             ssa.CallInstruction
	refusal          string
}

func (w *world) nats() []row { return natsRows(w) }

func natsRows(worlds ...*world) []row {
	var rows []row
	registrationRows := make(map[int]bool)
	headers := make(map[int]natsHeaderCite)
	refusing := make(map[int]string)
	linked := natsCompilationWorlds(worlds)
	relays := natsHTTPRelays(linked)
	for _, w := range linked {
		configured, readers := w.natsDaemonLanes()
		for _, r := range configured {
			if _, hasReader := r.To.([]end); hasReader {
				registrationRows[len(rows)] = true
			}
			rows = append(rows, r)
		}
		for _, call := range w.calls {
			if site, ok := w.natsCall(call); ok {
				site.alternatives = append(site.alternatives, natsMergeVias(relays[call])...)
				r := site.row()
				if site.streamHeader.stream != "" {
					headers[len(rows)] = natsHeaderCite{site.streamHeader.stream, site.streamHeaderAt}
				}
				if site.refusal != "" {
					refusing[len(rows)] = site.refusal
				}
				if filters := readers[call]; len(filters) != 0 && site.receive != nil {
					r.Via = append(r.Via, natsMergeVias(filters)...)
					r.To = site.readers()
				}
				rows = append(rows, r)
			}
			rows = append(rows, w.natsResourceRows(call)...)
			rows = append(rows, w.natsRawStreamRows(call)...)
			rows = append(rows, w.natsBucketOpenRows(call)...)
			rows = append(rows, w.natsHeldRows(call)...)
			rows = append(rows, w.natsConnectRows(call)...)
			rows = append(rows, w.natsDialRows(call)...)
		}
	}
	rows = append(rows, natsRedpandaRows(linked)...)
	captures := natsStreamCaptures(rows)
	natsSenderRefusals(rows, refusing, captures)
	opened := natsUncapturedFilters(rows, captures)
	joinNATSRows(rows, registrationRows, captures, opened)
	natsServerEnds(rows, headers)
	return rows
}

func (s natsSite) row() row {
	crossings := []via{s.crossing}
	for _, n := range s.moreNames {
		v := s.crossing
		v.Name, v.Group, v.Pattern, v.Open = n.name, n.group, natsPattern(n.name), ""
		if s.nameHow != "" {
			v.How = strings.Replace(v.How, ", "+s.nameHow, ", "+n.how, 1)
		} else if n.how != "" {
			v.How += ", " + n.how
		}
		crossings = append(crossings, v)
	}
	var names []string
	for _, v := range crossings {
		if v.Name != "" {
			names = append(names, v.Name)
		}
	}
	if s.crossing.Name == "" {
		names = append(names, "(runtime subject)")
	}
	r := row{Kind: "nats", Name: strings.Join(names, ", "), From: []end{s.at}, Join: join{"call", s.api}}
	if s.crossing.Name == "" {
		r.Call = s.method
	}
	for _, v := range crossings {
		if s.selectsTransport {
			why := s.transport
			if why == "" {
				why = "bus.Client.PublishTakesJetStream chooses it from the deployed stream subjects: core NATS when no stream takes the subject, JetStream when one does"
			}
			v.How += ". The transport is chosen at run time, not in the code: " + why + ". This row lists both"
			stream := v
			stream.Medium = "jetstream"
			r.Via = append(r.Via, v, stream)
			continue
		}
		r.Via = append(r.Via, v)
	}
	r.Via = append(r.Via, s.alternatives...)
	if s.crossing.Role == "subscribe" {
		r.Join.Detail += " subscription"
	}
	switch {
	case s.receive != nil && s.crossing.Role == "subscribe":
		r.To = s.readers()
	case s.crossing.Open != "":
		r.To = openEnd{s.crossing.Open}
		if s.receive != nil {
			r.Join.Detail += fmt.Sprintf("; callback %s at %s:%d:%d", s.receive.Symbol, s.receive.File, s.receive.Line, s.receive.Col)
		}
	case s.receive != nil:
		r.To = s.readers()
	case s.crossing.Role == "subscribe":
		switch s.method {
		case "Fetch", "FetchBatch", "FetchBytes", "FetchNoWait":
			r.To = openEnd{"the pull returns the result to its caller, and SSA did not resolve where the messages are read"}
		default:
			r.To = openEnd{"the callback or channel reader could not be recovered from SSA"}
		}
	default:
		r.To = openEnd{"no compiled subscriber with a resolved filter and reader covers this subject"}
	}
	return r
}

func (s natsSite) readers() []end {
	return append([]end{*s.receive}, s.alsoReceive...)
}

func (w *world) natsCall(call ssa.CallInstruction) (natsSite, bool) {
	c := call.Common()
	f, args := callTarget(c)
	var valueHow string
	if f == nil {
		f, args, valueHow = w.natsMethodValueCall(c)
	}
	pkg := packagePath(f)
	switch pkg {
	case natsPkg, jetstreamPkg, busPkg, envoyBusPkg, webhookPkg, consumerNamesPkg:
	default:
		return natsSite{}, false
	}
	at, ok := w.callSite(call)
	if !ok {
		return natsSite{}, false
	}
	site := natsSite{
		call: call,
		at:   at, api: f.FullName(), method: f.Name(),
		crossing: via{Medium: "nats", Role: "subscribe", How: f.FullName()},
	}
	if pkg == natsPkg || pkg == jetstreamPkg {
		ok = w.natsSDKCall(&site, c, f, args)
	} else {
		ok = w.natsServiceCall(&site, c, f, args)
	}
	if !ok {
		return natsSite{}, false
	}
	if valueHow != "" {
		site.crossing.How += "; " + valueHow
	}
	if site.crossing.Medium == "jetstream" && site.crossing.Role == "publish" && site.crossing.Store != "" && !site.selectsTransport {
		if h, ok := w.natsPublishStreamHeader(c, pkg, args); ok && h.stream == site.crossing.Store {
			site.streamHeader, site.streamHeaderAt = h, w.subjectAt(h.at)
		}
	}
	if site.crossing.Name == "" && site.crossing.Open == "" {
		site.crossing.Open = "the subject has no fixed token that SSA could resolve"
		parent := call.Parent()
		if site.method == "PublishStoredAsync" && parent.Name() == "publishCopy" &&
			parent.Pkg != nil && parent.Pkg.Pkg.Path() == "github.com/sjawhar/envoy/internal/dispatch/outbox" {
			site.crossing.Open = fmt.Sprintf("this branch of %s (%s) sends only when subjectnames.OldForm changes the topic; whether it changes any topic the outbox sends is not decided from the code, and SSA did not resolve the subject", parent.Name(), w.subjectAt(parent.Pos()))
			site.streamHeader, site.streamHeaderAt = natsStreamHeader{}, ""
			return site, true
		}
		if pkg == busPkg && receiver(f) == "Sender" && site.crossing.Role == "publish" {
			site.alternatives = w.natsOutboxSubjects(c, f, args)
			for i := range site.alternatives {
				site.alternatives[i].Medium = site.crossing.Medium
				site.alternatives[i].Store = site.crossing.Store
			}
			if slices.ContainsFunc(site.alternatives, func(v via) bool { return v.Name != "" && v.Open == "" }) {
				site.crossing.Open = "some destinations are chosen at runtime in addition to the resolved subject families"
			}
		}
	}
	return site, true
}

func (w *world) natsSDKCall(site *natsSite, c *ssa.CallCommon, f *types.Func, args []ssa.Value) bool {
	pkg, owner := packagePath(f), receiver(f)
	if pkg == jetstreamPkg || (owner != "Conn" && owner != "Msg") {
		site.crossing.Medium = "jetstream"
	}
	subject, callback := 0, -1
	field := ""
	switch f.Name() {
	case "Publish", "PublishAsync", "PublishMsg", "PublishMsgAsync":
		site.crossing.Role = "publish"
		if pkg == jetstreamPkg && (f.Name() == "Publish" || f.Name() == "PublishMsg") {
			subject = 1
		}
		if f.Name() == "PublishMsg" || f.Name() == "PublishMsgAsync" {
			field = "Subject"
		}
	case "PublishRequest":
		if pkg != natsPkg || owner != "Conn" || len(args) < 2 {
			return false
		}
		waits, how := w.natsReplyWait(site.call, args[1])
		site.crossing.Role, site.crossing.Waits = "request", waits
		defer func() { site.crossing.How += "; " + how }()
	case "Request", "RequestWithContext", "RequestMsg", "RequestMsgWithContext":
		if pkg != natsPkg || owner != "Conn" {
			return false
		}
		site.crossing.Role, site.crossing.Waits = "request", true
		if strings.HasSuffix(f.Name(), "WithContext") {
			subject = 1
		}
		if strings.HasPrefix(f.Name(), "RequestMsg") {
			field = "Subject"
		}
	case "Respond", "RespondMsg":
		if pkg != natsPkg || owner != "Msg" {
			return false
		}
		site.crossing.Role = "reply"
		w.setNATSValue(site, natsReceiver(c), "Reply", "receiver's Reply field")
		if site.crossing.Name == "" && site.crossing.Open == "" {
			site.crossing.Open = "the reply subject is taken from the incoming message's reply inbox"
		}
		return true
	case "Subscribe":
		callback = 1
	case "QueueSubscribe":
		callback = 2
	case "SubscribeSync", "QueueSubscribeSync", "ChanSubscribe", "ChanQueueSubscribe", "PullSubscribe", "SubscribeChan":
	case "Consume", "Messages", "Fetch", "FetchBatch", "FetchNoWait", "FetchBytes", "Next":
		if owner == "MessageBatch" || owner == "MessagesContext" || (pkg != jetstreamPkg && owner != "Subscription") {
			return false
		}
		if f.Name() == "Consume" {
			w.setNATSCallback(site, args, 0)
		}
		recv := natsReceiver(c)
		v, field := consumerFilterValue(recv)
		w.setNATSValue(site, v, field, "filter of the subscription or consumer value")
		store, durable := w.natsStreamForConsumer(recv)
		site.setNATSStore(store, durable)
		if site.crossing.Name == "" && site.crossing.Open == "" {
			site.crossing.Open = "SSA could not resolve the pulling consumer's subject filter"
		}
		return true
	default:
		return false
	}
	w.setNATSArgument(site, args, subject, field)
	w.setNATSCallback(site, args, callback)
	if ch := map[string]int{"ChanSubscribe": 1, "ChanQueueSubscribe": 2}[f.Name()]; ch > 0 && ch < len(args) {
		if readers, how, ok := w.natsChanReader(args[ch]); ok {
			site.receive, site.alsoReceive = &readers[0], readers[1:]
			site.crossing.How += ", " + how
		}
	}
	if site.crossing.Medium == "jetstream" {
		store, durable := w.natsOptions(args, pkg)
		if durable == "" && f.Name() == "PullSubscribe" && len(args) > 1 {
			durable, _ = w.text(args[1])
		}
		site.setNATSStore(store, durable)
	}
	return true
}

func (w *world) setNATSArgument(site *natsSite, args []ssa.Value, idx int, field string) {
	if idx >= 0 && idx < len(args) {
		where := fmt.Sprintf("argument %d", idx+1)
		if field != "" {
			where += " field " + field
		}
		w.setNATSValue(site, args[idx], field, where)
	}
}

func (w *world) setNATSValue(site *natsSite, v ssa.Value, field, where string) {
	w.setNATSBinding(site, binding{value: v}, field, where)
}

func (w *world) setNATSBinding(site *natsSite, b binding, field, where string) {
	v := b.value
	site.subject, site.subjectField = v, field
	site.crossing.How += ", " + where
	if v == nil {
		return
	}
	names := w.natsValues(b, field)
	var resolved []natsRendered
	var open []string
	for _, n := range names {
		if n.name != "" {
			resolved = append(resolved, n)
		} else if n.how != "" {
			open = append(open, n.how)
		}
	}
	site.natsApplyNames(resolved, open)
}

func (site *natsSite) natsApplyNames(resolved []natsRendered, open []string) {
	switch {
	case len(resolved) == 0:
		if len(open) > 0 {
			site.crossing.How += ", " + strings.Join(open, "; ")
		}
	case len(open) > 0:
		site.crossing.Open = "on some paths the subject is decided at run time: " + strings.Join(open, "; ")
		site.moreNames = resolved
	default:
		site.crossing.Name, site.crossing.Group = resolved[0].name, resolved[0].group
		site.crossing.Pattern = natsPattern(resolved[0].name)
		site.nameHow = resolved[0].how
		if resolved[0].how != "" {
			site.crossing.How += ", " + resolved[0].how
		}
		site.moreNames = resolved[1:]
	}
}

func (w *world) setNATSCallback(site *natsSite, args []ssa.Value, idx int) {
	if idx >= 0 && idx < len(args) {
		if h, ok := w.callback(args[idx], 12); ok {
			site.receive = &h
		}
	}
}

func (s *natsSite) setNATSStore(store, durable string) {
	s.crossing.Store = store
	if store != "" {
		s.crossing.How += ", stream " + store
	}
	if durable != "" {
		s.crossing.How += ", durable " + durable
	}
}

func (w *world) callback(v ssa.Value, depth int) (end, bool) {
	if h, ok := w.handler(v); ok {
		return h, true
	}
	if h, ok := w.natsFactoryHandler(v); ok {
		return h, true
	}
	if depth > 0 {
		if h, ok, captured := w.natsCapturedCallback(peel(v), depth); captured {
			return h, ok
		}
	}
	param, ok := peel(v).(*ssa.Parameter)
	if !ok || depth == 0 {
		return end{}, false
	}
	fn := param.Parent()
	obj, ok := fn.Object().(*types.Func)
	if !ok || obj.Exported() {
		return end{}, false
	}
	node := w.graph.Nodes[fn]
	if node == nil || len(node.In) == 0 {
		return end{}, false
	}
	index := slices.Index(fn.Params, param)
	edges := slices.DeleteFunc(slices.Clone(node.In), func(edge *callgraph.Edge) bool {
		return edge.Caller != nil && w.natsNeverRuns(edge.Caller.Func)
	})
	if len(edges) == 0 {
		edges = node.In
	}
	var known end
	for i, edge := range edges {
		args := edge.Site.Common().Args
		if index < 0 || index >= len(args) {
			return end{}, false
		}
		h, ok := w.callback(args[index], depth-1)
		if !ok || i > 0 && h != known {
			return end{}, false
		}
		known = h
	}
	return known, true
}

func (w *world) natsNeverRuns(fn *ssa.Function) bool {
	if fn == nil || fn.Parent() != nil || fn.Signature.Recv() != nil || fn.Synthetic != "" || fn.TypeParams().Len() > 0 {
		return false
	}
	obj, ok := fn.Object().(*types.Func)
	if !ok || obj.Exported() || fn.Name() == "main" || fn.Name() == "init" {
		return false
	}
	if node := w.graph.Nodes[fn]; node != nil && len(node.In) > 0 {
		return false
	}
	return !w.natsIndex().taken[fn]
}

func (w *world) natsCapturedCallback(v ssa.Value, depth int) (h end, ok, captured bool) {
	free, _ := v.(*ssa.FreeVar)
	byReference := false
	if load, isLoad := v.(*ssa.UnOp); isLoad && load.Op == token.MUL {
		free, _ = load.X.(*ssa.FreeVar)
		byReference = true
	}
	if free == nil {
		return end{}, false, false
	}
	var values []ssa.Value
	for _, bound := range natsClosureBindings(free) {
		if !byReference {
			values = append(values, bound)
			continue
		}
		stored, ok := natsCapturedStores(bound)
		if !ok {
			return end{}, false, true
		}
		values = append(values, stored...)
	}
	if len(values) == 0 {
		return end{}, false, true
	}
	var known end
	for i, value := range values {
		h, ok := w.callback(value, depth-1)
		if !ok || i > 0 && h != known {
			return end{}, false, true
		}
		known = h
	}
	return known, true, true
}

func natsCapturedStores(a ssa.Value) ([]ssa.Value, bool) {
	alloc, ok := a.(*ssa.Alloc)
	if !ok {
		return nil, false
	}
	onlyRead := func(v ssa.Value) bool {
		for _, ref := range natsReferrers(v) {
			switch r := ref.(type) {
			case *ssa.UnOp:
				if r.Op != token.MUL {
					return false
				}
			case *ssa.DebugRef:
			default:
				return false
			}
		}
		return true
	}
	var out []ssa.Value
	for _, ref := range natsReferrers(alloc) {
		switch r := ref.(type) {
		case *ssa.Store:
			if r.Addr != ssa.Value(alloc) {
				return nil, false
			}
			out = append(out, r.Val)
		case *ssa.UnOp:
			if r.Op != token.MUL {
				return nil, false
			}
		case *ssa.MakeClosure:
			fn, ok := r.Fn.(*ssa.Function)
			if !ok {
				return nil, false
			}
			for k, bound := range r.Bindings {
				if bound == ssa.Value(alloc) && (k >= len(fn.FreeVars) || !onlyRead(fn.FreeVars[k])) {
					return nil, false
				}
			}
		case *ssa.DebugRef:
		default:
			return nil, false
		}
	}
	return out, true
}

func (w *world) natsFactoryHandler(v ssa.Value) (end, bool) {
	call, ok := peel(v).(*ssa.Call)
	if !ok {
		return end{}, false
	}
	fn := call.Common().StaticCallee()
	if fn == nil || len(fn.Blocks) == 0 {
		return end{}, false
	}
	var made *ssa.Function
	for _, block := range fn.Blocks {
		ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return)
		if !ok || len(ret.Results) != 1 {
			continue
		}
		var got *ssa.Function
		switch x := peel(ret.Results[0]).(type) {
		case *ssa.MakeClosure:
			got, _ = x.Fn.(*ssa.Function)
		case *ssa.Function:
			got = x
		}
		if got == nil || made != nil && got != made {
			return end{}, false
		}
		made = got
	}
	if made == nil {
		return end{}, false
	}
	return w.handler(made)
}

func consumerFilterValue(v ssa.Value) (ssa.Value, string) {
	call := natsConstruction(v)
	if call == nil {
		return nil, ""
	}
	f, args := callTarget(call.Common())
	switch packagePath(f) {
	case natsPkg:
		if f.Name() == "PullSubscribe" && len(args) > 0 {
			return args[0], ""
		}
	case jetstreamPkg:
		switch f.Name() {
		case "CreateConsumer", "CreateOrUpdateConsumer", "UpdateConsumer", "CreatePushConsumer", "CreateOrUpdatePushConsumer", "OrderedConsumer":
			for _, arg := range args {
				switch namedType(arg.Type()) {
				case "ConsumerConfig", "PushConsumerConfig", "OrderedConsumerConfig":
					return arg, "FilterSubject"
				}
			}
		}
	}
	return nil, ""
}

func loadedConsumer(load *ssa.UnOp) ssa.Value {
	addr, ok := load.X.(*ssa.Alloc)
	if !ok {
		return nil
	}
	var store *ssa.Store
	for _, use := range *addr.Referrers() {
		switch use := use.(type) {
		case *ssa.Store:
			if use.Addr != addr || store != nil {
				return nil
			}
			store = use
		case *ssa.MakeClosure:
			for i, binding := range use.Bindings {
				if binding == addr {
					for _, capturedUse := range *use.Fn.(*ssa.Function).FreeVars[i].Referrers() {
						if !readsLocal(capturedUse) {
							return nil
						}
					}
				}
			}
		default:
			if !readsLocal(use) {
				return nil
			}
		}
	}
	if store == nil || !store.Block().Dominates(load.Block()) {
		return nil
	}
	if store.Block() == load.Block() {
		instructions := load.Block().Instrs
		if slices.Index(instructions, ssa.Instruction(store)) >= slices.Index(instructions, ssa.Instruction(load)) {
			return nil
		}
	}
	return store.Val
}

func readsLocal(use ssa.Instruction) bool {
	switch use := use.(type) {
	case *ssa.UnOp:
		return use.Op == token.MUL
	case *ssa.FieldAddr:
		return !slices.ContainsFunc(*use.Referrers(), func(ref ssa.Instruction) bool { return !readsLocal(ref) })
	case *ssa.DebugRef:
		return true
	default:
		return false
	}
}
