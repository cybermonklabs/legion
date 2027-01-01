package main

import (
	"cmp"
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
)

type natsResource int

const (
	natsNoResource natsResource = iota
	natsStreamDefinition
	natsConsumerDefinition
	natsKeyValueUse
)

var (
	natsConsumerMakers      = []string{"CreateConsumer", "CreateOrUpdateConsumer", "UpdateConsumer", "CreatePushConsumer", "CreateOrUpdatePushConsumer", "UpdatePushConsumer", "OrderedConsumer"}
	natsStreamMakers        = []string{"CreateStream", "UpdateStream", "CreateOrUpdateStream"}
	natsBucketMakers        = []string{"KeyValue", "CreateKeyValue", "UpdateKeyValue", "CreateOrUpdateKeyValue"}
	natsLegacySubscriptions = []string{"PullSubscribe", "Subscribe", "SubscribeSync", "QueueSubscribe", "QueueSubscribeSync", "ChanSubscribe", "ChanQueueSubscribe"}
	natsBusBucketMakers     = []string{"OpenKeyValue", "OpenKeyValueWaiting", "EnsureKeyValue", "CreateCopiedBucket", "CreateMissingCopiedBucket"}
	natsBusKeyValueRoles    = map[string]string{
		"Get": "read", "GetLatest": "read", "GetRevision": "read", "GetWithin": "read", "ReadStored": "read",
		"ReadFromLeader": "read", "ReadRevisionFromLeader": "read", "GetFromLeader": "read", "GetLatestFromLeader": "read",
		"GetRevisionFromLeader": "read", "NewestFromLeader": "read", "LastRevisionFromLeader": "read", "ReadHistory": "read",
		"HeldEntries": "read", "StoredKeys": "read",
		"Put": "write", "PutString": "write", "Create": "write", "Update": "write", "PutWithin": "write", "CreateWithin": "write",
		"UpdateWithin": "write", "Delete": "write", "DeleteWithin": "write", "DeleteWithHeader": "write", "DeleteAt": "write",
		"Purge":     "write",
		"WatchKeys": "watch", "WatchFilteredKeys": "watch",
	}
)

func natsResourceKind(f *types.Func) (natsResource, string) {
	if f == nil {
		return natsNoResource, ""
	}
	name := f.Name()
	setup := "create"
	if strings.HasPrefix(name, "Update") {
		setup = "update"
	}
	switch packagePath(f) {
	case natsPkg:
		switch {
		case name == "AddStream" || name == "UpdateStream":
			return natsStreamDefinition, setup
		case name == "AddConsumer" || name == "UpdateConsumer":
			return natsConsumerDefinition, setup
		case receiver(f) == "KeyValue":
			return natsKeyValueRole(name)
		}
	case jetstreamPkg:
		switch {
		case slices.Contains(natsStreamMakers, name):
			return natsStreamDefinition, setup
		case slices.Contains(natsConsumerMakers, name):
			return natsConsumerDefinition, setup
		case receiver(f) == "KeyValue":
			return natsKeyValueRole(name)
		}
	case busPkg:
		if role, ok := natsBusKeyValueRoles[name]; ok && receiver(f) == "KeyValue" {
			return natsKeyValueUse, role
		}
	}
	return natsNoResource, ""
}

func natsDefines(kind natsResource) string {
	switch kind {
	case natsStreamDefinition:
		return "stream"
	case natsConsumerDefinition:
		return "consumer"
	}
	return ""
}

func natsKeyValueRole(name string) (natsResource, string) {
	switch name {
	case "Get", "GetRevision", "History", "Keys", "ListKeys", "ListKeysFiltered":
		return natsKeyValueUse, "read"
	case "Put", "PutString", "Create", "Update", "Delete", "Purge":
		return natsKeyValueUse, "write"
	case "Watch", "WatchAll", "WatchFiltered":
		return natsKeyValueUse, "watch"
	}
	return natsNoResource, ""
}

func natsMakesHandle(f *types.Func) bool {
	if f == nil {
		return false
	}
	name := f.Name()
	switch packagePath(f) {
	case jetstreamPkg:
		return slices.Contains(natsConsumerMakers, name) || slices.Contains(natsStreamMakers, name) || slices.Contains(natsBucketMakers, name) ||
			name == "Stream" || name == "Consumer" || name == "PushConsumer"
	case natsPkg:
		return name == "KeyValue" || name == "CreateKeyValue" || (strings.HasPrefix(receiver(f), "JetStream") && slices.Contains(natsLegacySubscriptions, name))
	case busPkg:
		return receiver(f) == "" && slices.Contains(natsBusBucketMakers, name)
	}
	return false
}

func natsMakesStream(f *types.Func) bool {
	return packagePath(f) == jetstreamPkg && (f.Name() == "Stream" || slices.Contains(natsStreamMakers, f.Name()))
}

func natsMakesBucket(f *types.Func) bool {
	switch packagePath(f) {
	case natsPkg:
		return f.Name() == "KeyValue" || f.Name() == "CreateKeyValue"
	case jetstreamPkg:
		return slices.Contains(natsBucketMakers, f.Name())
	case busPkg:
		return receiver(f) == "" && slices.Contains(natsBusBucketMakers, f.Name())
	}
	return false
}

func natsForwardsHandle(f *types.Func, args []ssa.Value, c *ssa.CallCommon) ssa.Value {
	if packagePath(f) != busPkg {
		return nil
	}
	switch {
	case receiver(f) == "" && f.Name() == "WrapKeyValue" && len(args) > 1:
		return args[1]
	case receiver(f) == "" && f.Name() == "NewKeyValue" && len(args) > 0:
		return args[0]
	case receiver(f) == "KeyValue" && slices.Contains([]string{"Legacy", "WatchHandle", "CountingSends", "ReadingFromLeader"}, f.Name()):
		return natsReceiverValue(c)
	}
	return nil
}

func natsConfigArg(args []ssa.Value) int {
	for i, arg := range args {
		if strings.HasSuffix(namedType(arg.Type()), "Config") {
			return i
		}
	}
	return -1
}

func natsStringArg(args []ssa.Value, nth int) int {
	for i, arg := range args {
		if basic, ok := arg.Type().Underlying().(*types.Basic); ok && basic.Info()&types.IsString != 0 {
			if nth == 0 {
				return i
			}
			nth--
		}
	}
	return -1
}

func natsStringSliceArg(args []ssa.Value) int {
	for i, arg := range args {
		if s, ok := arg.Type().Underlying().(*types.Slice); ok {
			if basic, ok := s.Elem().Underlying().(*types.Basic); ok && basic.Info()&types.IsString != 0 {
				return i
			}
		}
	}
	return -1
}

func natsValueHow(how string) string {
	if how == "" || how == "constant" {
		return ""
	}
	return "; value: " + how
}

func natsNameStrings(names []natsName) []string {
	var out []string
	for _, n := range names {
		out = append(out, n.name)
	}
	return natsUniqueSorted(out)
}

func (t *natsTracer) configOrigins(cfg binding) []natsOrigin {
	var origins []natsOrigin
	if _, ok := cfg.value.Type().Underlying().(*types.Pointer); ok {
		origins = t.ptrOrigins(cfg, nil)
	} else {
		origins = t.valueOrigins(cfg, nil)
	}
	if len(origins) == 0 {
		return []natsOrigin{{open: "SSA found no write that supplies this configuration"}}
	}
	return origins
}

func (t *natsTracer) originStrings(o natsOrigin, typ types.Type, field string, list bool) ([]natsName, []string) {
	index := natsFieldIndex(typ, field)
	if index < 0 {
		return nil, nil
	}
	leaves, reasons := t.fieldLeaves(o, index)
	if list {
		var items []natsLeaf
		for _, leaf := range leaves {
			more, r := t.stringsIn(leaf)
			items = append(items, more...)
			reasons = append(reasons, r...)
		}
		leaves = items
	}
	names, more := t.resolveAll(leaves)
	return names, append(reasons, more...)
}

func (t *natsTracer) configStrings(cfg binding, field string) ([]natsName, []string) {
	var names []natsName
	var reasons []string
	for _, o := range t.configOrigins(cfg) {
		n, r := t.originStrings(o, cfg.value.Type(), field, false)
		names = append(names, n...)
		reasons = append(reasons, r...)
	}
	return names, reasons
}

func (t *natsTracer) handleNames(h natsHandle, field string, nth int) ([]natsName, []string) {
	if i := natsConfigArg(h.args); i >= 0 {
		return t.configStrings(binding{h.args[i], h.frame}, field)
	}
	if i := natsStringArg(h.args, nth); i >= 0 {
		return t.strings(natsLeaf{at: binding{h.args[i], h.frame}, pos: h.pos})
	}
	return nil, []string{fmt.Sprintf("%s gives no %s", h.f.FullName(), strings.ToLower(field))}
}

func (t *natsTracer) handleNamesOf(recv binding, accept func(*types.Func) bool, field, what string) ([]natsName, []string) {
	names, reasons, _, guessed := t.natsHandleNames(recv, accept, field, what)
	return append(names, guessed.names...), append(reasons, guessed.reasons...)
}

type natsHandleSet struct {
	names         []natsName
	reasons, lost []string
	why           []string
}

func (g natsHandleSet) natsProved() bool {
	stores := map[string]bool{}
	for _, n := range g.names {
		stores[n.name] = true
	}
	return len(stores) <= 1 && (len(stores) == 0 || len(g.lost) == 0)
}

func (g natsHandleSet) natsUnresolved(what string) string {
	var stores []string
	for _, n := range g.names {
		stores = append(stores, n.name)
	}
	why := natsFirst(g.why)
	if stores = natsUniqueSorted(stores); len(stores) > 0 {
		why += fmt.Sprintf("; those writes name the %ss %s", what, strings.Join(stores, ", "))
	}
	if lost := natsUnique(g.lost); len(lost) > 0 {
		why += fmt.Sprintf("; %d of them the trace cannot follow: %s", len(lost), natsFirst(lost))
	}
	return why
}

func (t *natsTracer) natsHandleNames(recv binding, accept func(*types.Func) bool, field, what string) (names []natsName, reasons, lost []string, guessed natsHandleSet) {
	handles := t.handles(recv)
	if len(handles) == 0 {
		why := []string{fmt.Sprintf("no %s handle reaches the call", what)}
		return nil, why, why, guessed
	}
	var found natsHandleSet
	for _, h := range handles {
		into := &found
		if h.guess != "" {
			into = &guessed
			guessed.why = append(guessed.why, h.guess)
		}
		switch {
		case h.open != "":
			into.reasons = append(into.reasons, h.open)
			into.lost = append(into.lost, h.open)
		case accept(h.f):
			n, r := t.handleNames(h, field, 0)
			for i := range n {
				n[i].opened = t.natsOpenedSite(h, n[i])
			}
			into.names = append(into.names, n...)
			into.reasons = append(into.reasons, r...)
		default:
			why := fmt.Sprintf("the handle comes from %s, which does not make a %s", h.f.FullName(), what)
			into.reasons = append(into.reasons, why)
			into.lost = append(into.lost, why)
		}
	}
	return found.names, found.reasons, found.lost, guessed
}

type natsStore struct {
	name, how string
	opened    token.Pos
}

func (t *natsTracer) stores(names []natsName, reasons []string, what string) []natsStore {
	var out []natsStore
	for _, n := range names {
		if slices.ContainsFunc(out, func(s natsStore) bool { return s.name == n.name && s.opened == n.opened }) {
			continue
		}
		out = append(out, natsStore{n.name, fmt.Sprintf("; %s %q%s", what, n.name, t.w.natsAt(n.pos)), n.opened})
	}
	if len(out) == 0 {
		why := natsFirst(reasons)
		if why == "" {
			why = "no " + what + " name reaches the call"
		}
		out = append(out, natsStore{how: fmt.Sprintf("; %s unresolved: %s", what, why)})
	}
	return out
}

func (t *natsTracer) streamVias(f *types.Func, args []ssa.Value, role string, at *frame) []via {
	api := f.FullName()
	i := natsConfigArg(args)
	if i < 0 {
		return []via{{Medium: "jetstream", Role: role, How: api, Open: "the call has no stream config argument"}}
	}
	cfg := binding{args[i], at}
	typ := cfg.value.Type()
	where := fmt.Sprintf("%s in argument %d of %s", natsTypeName(typ), i+1, api)
	var out []via
	for _, o := range t.configOrigins(cfg) {
		names, nameWhy := t.originStrings(o, typ, "Name", false)
		subjects, subjectWhy := t.originStrings(o, typ, "Subjects", true)
		subjectWhy = natsUnique(subjectWhy)
		for _, store := range t.stores(names, nameWhy, "stream") {
			for _, s := range subjects {
				out = append(out, via{Medium: "jetstream", Store: store.name, Name: s.name, Pattern: natsPattern(s.name), Role: role, Group: s.group,
					How: "Subjects of " + where + t.w.natsAt(s.pos) + store.how + natsValueHow(s.how)})
			}
			switch {
			case len(subjectWhy) > 0:
				out = append(out, via{Medium: "jetstream", Store: store.name, Role: role, How: "Subjects of " + where + store.how, Open: strings.Join(subjectWhy, "; ")})
			case len(subjects) == 0 && store.name != "":
				out = append(out, via{Medium: "jetstream", Store: store.name, Name: store.name, Pattern: natsPattern(store.name), Role: role,
					How: where + " sets no Subjects, so the server gives the stream its name as subject" + store.how})
			case len(subjects) == 0:
				out = append(out, via{Medium: "jetstream", Role: role, How: where + store.how, Open: "the stream config sets no Subjects and its name is unresolved"})
			}
		}
	}
	return out
}

func (t *natsTracer) durable(o natsOrigin, typ types.Type) string {
	if natsFieldIndex(typ, "Durable") < 0 {
		return "ordered consumer, no durable"
	}
	var why []string
	for _, field := range []string{"Durable", "Name"} {
		names, r := t.originStrings(o, typ, field, false)
		why = append(why, r...)
		var quoted []string
		for _, n := range names {
			quoted = append(quoted, fmt.Sprintf("%q", n.name))
		}
		if quoted = natsUniqueSorted(quoted); len(quoted) > 0 {
			label := "durable "
			if field == "Name" {
				label = "consumer name "
			}
			return label + strings.Join(quoted, " or ")
		}
	}
	if first := natsFirst(why); first != "" {
		return "durable unresolved: " + first
	}
	return "no durable name, so the consumer is ephemeral"
}

func (t *natsTracer) natsDurableNames(o natsOrigin, typ types.Type) ([]string, []string) {
	if natsFieldIndex(typ, "Durable") < 0 {
		return nil, nil
	}
	var why []string
	for _, field := range []string{"Durable", "Name"} {
		names, r := t.originStrings(o, typ, field, false)
		why = append(why, r...)
		if got := natsNameStrings(names); len(got) > 0 {
			return got, why
		}
	}
	return nil, why
}

func (t *natsTracer) consumerVias(c *ssa.CallCommon, f *types.Func, args []ssa.Value, role string, at *frame, only string) []via {
	api := f.FullName()
	var streams []natsName
	var streamWhy []string
	if i := natsStringArg(args, 0); i >= 0 {
		streams, streamWhy = t.strings(natsLeaf{at: binding{args[i], at}, pos: c.Pos()})
	} else if recv := natsReceiverValue(c); recv != nil {
		streams, streamWhy = t.handleNamesOf(binding{recv, at}, natsMakesStream, "Name", "stream")
	} else {
		streamWhy = []string{"the call names no stream"}
	}
	stores := t.stores(streams, streamWhy, "stream")
	i := natsConfigArg(args)
	if i < 0 && only != "" {
		return nil
	}
	if i < 0 {
		var out []via
		for _, store := range stores {
			out = append(out, via{Medium: "jetstream", Store: store.name, Role: role, How: api + store.how, Open: "the call has no consumer config argument"})
		}
		return out
	}
	cfg := binding{args[i], at}
	typ := cfg.value.Type()
	where := fmt.Sprintf("filter of %s in argument %d of %s", natsTypeName(typ), i+1, api)
	var out []via
	for _, o := range t.configOrigins(cfg) {
		if only != "" {
			if names, why := t.natsDurableNames(o, typ); len(why) > 0 || !slices.Equal(names, []string{only}) {
				continue
			}
		}
		durable := t.durable(o, typ)
		var filters []natsName
		var why []string
		for _, field := range []string{"FilterSubject", "FilterSubjects"} {
			n, r := t.originStrings(o, typ, field, field == "FilterSubjects")
			filters = append(filters, n...)
			why = append(why, r...)
		}
		why = natsUnique(why)
		for _, store := range stores {
			for _, n := range filters {
				out = append(out, via{Medium: "jetstream", Store: store.name, Name: n.name, Pattern: natsPattern(n.name), Role: role, Group: n.group,
					How: where + t.w.natsAt(n.pos) + ", " + durable + store.how + natsValueHow(n.how)})
			}
			head := where + ", " + durable + store.how
			switch {
			case len(why) > 0:
				out = append(out, via{Medium: "jetstream", Store: store.name, Role: role, How: head, Open: strings.Join(why, "; ")})
			case len(filters) == 0:
				out = append(out, via{Medium: "jetstream", Store: store.name, Role: role, How: head,
					Open: "the config sets no FilterSubject or FilterSubjects, so the consumer reads every subject of its stream"})
			}
		}
	}
	return out
}

func (t *natsTracer) keyValueVias(c *ssa.CallCommon, f *types.Func, args []ssa.Value, role string, at *frame) []via {
	api := f.FullName()
	var buckets []natsName
	var bucketWhy, lost []string
	var guessed natsHandleSet
	if recv := natsReceiverValue(c); recv != nil {
		buckets, bucketWhy, lost, guessed = t.natsHandleNames(binding{recv, at}, natsMakesBucket, "Bucket", "bucket")
	} else {
		bucketWhy = []string{"the call has no bucket receiver"}
	}
	var unproved *natsStore
	if guessed.natsProved() {
		buckets = append(buckets, guessed.names...)
		bucketWhy = append(bucketWhy, guessed.reasons...)
		lost = append(lost, guessed.lost...)
	} else {
		t.natsGuessed = true
		unproved = &natsStore{how: "; bucket unresolved: " + guessed.natsUnresolved("bucket")}
	}
	var keys []natsName
	var why []string
	every := false
	where := api
	switch {
	case f.Name() == "WatchAll" || f.Name() == "Keys" || f.Name() == "ListKeys":
		every = true
	case natsStringSliceArg(args) >= 0:
		i := natsStringSliceArg(args)
		where = fmt.Sprintf("keys, argument %d of %s", i+1, api)
		items, r := t.stringsIn(natsLeaf{at: binding{args[i], at}, pos: c.Pos()})
		keys, why = t.resolveAll(items)
		why = append(r, why...)
		every = len(keys) == 0 && len(why) == 0
	case natsStringArg(args, 0) >= 0:
		i := natsStringArg(args, 0)
		where = fmt.Sprintf("key, argument %d of %s", i+1, api)
		keys, why = t.strings(natsLeaf{at: binding{args[i], at}, pos: c.Pos()})
	default:
		why = []string{"the call gives no key"}
	}
	why = natsUnique(why)
	var out []via
	var stores []natsStore
	if len(buckets) > 0 || unproved == nil {
		stores = t.stores(buckets, bucketWhy, "bucket")
	}
	if unproved != nil {
		stores = append(stores, *unproved)
	}
	if len(buckets) > 0 && len(lost) > 0 {
		stores = append(stores, natsStore{how: "; bucket unresolved: " + natsFirst(lost)})
	}
	for _, store := range stores {
		switch {
		case every && store.name == "":
			out = append(out, via{Medium: "nats-kv", Role: role, How: api + " covers every key" + store.how, Open: "every key of a bucket the trace could not name", Opened: t.w.natsOpenerAt(store.opened)})
		case every:
			out = append(out, via{Medium: "nats-kv", Store: store.name, Name: ">", Pattern: true, Role: role, How: api + " covers every key" + store.how, Opened: t.w.natsOpenerAt(store.opened)})
		}
		for _, k := range keys {
			out = append(out, via{Medium: "nats-kv", Store: store.name, Name: k.name, Pattern: natsPattern(k.name), Role: role, Group: k.group,
				How: where + t.w.natsAt(k.pos) + store.how + natsValueHow(k.how), Opened: t.w.natsOpenerAt(store.opened)})
		}
		if len(why) > 0 {
			out = append(out, via{Medium: "nats-kv", Store: store.name, Role: role, How: where + store.how, Open: strings.Join(why, "; "), Opened: t.w.natsOpenerAt(store.opened)})
		}
	}
	return out
}

func natsMergeVias(vias []via) []via {
	type key struct {
		medium, store, name string
		pattern             bool
		role, group, open   string
		opened              natsOpener
	}
	order := map[key]int{}
	var out []via
	var hows [][]string
	for _, v := range vias {
		k := key{medium: v.Medium, store: v.Store, name: v.Name, pattern: v.Pattern, role: v.Role, group: v.Group, open: v.Open}
		if v.Opened != nil {
			k.opened = *v.Opened
		}
		i, ok := order[k]
		if !ok {
			i = len(out)
			order[k] = i
			out = append(out, v)
			hows = append(hows, nil)
		}
		hows[i] = append(hows[i], v.How)
	}
	for i := range out {
		out[i].How = strings.Join(natsUniqueSorted(hows[i]), "; ")
	}
	slices.SortStableFunc(out, func(x, y via) int {
		return cmp.Or(strings.Compare(x.Store, y.Store), strings.Compare(x.Name, y.Name), strings.Compare(x.Role, y.Role),
			strings.Compare(x.Open, y.Open), strings.Compare(x.How, y.How))
	})
	return out
}

func (w *world) natsResourceRows(call ssa.CallInstruction) []row {
	c := call.Common()
	f, args := callTarget(c)
	kind, role := natsResourceKind(f)
	if kind == natsNoResource {
		return nil
	}
	at, ok := w.callSite(call)
	if !ok {
		return nil
	}
	t := w.natsTracer()
	unit, joined := "subject", ""
	build := func(at *frame) []via {
		switch kind {
		case natsStreamDefinition:
			return t.streamVias(f, args, role, at)
		case natsConsumerDefinition:
			return t.consumerVias(c, f, args, role, at, "")
		}
		return t.keyValueVias(c, f, args, role, at)
	}
	switch kind {
	case natsStreamDefinition:
		joined = "a stream definition: the parts that publish into or read these subjects are rows of their own, joined through via"
	case natsConsumerDefinition:
		joined = "a consumer definition: the stream's publishers and the consumer's readers are rows of their own, joined through via"
	case natsKeyValueUse:
		unit = "key"
		joined = "shared bucket state: the other writers, readers and watchers of these keys are rows of their own, joined through via"
	}
	var vias []via
	if kind == natsStreamDefinition {
		vias = natsMergeVias(build(nil))
		if i := natsConfigArg(args); i >= 0 {
			vias = w.natsGuardedStores(call, args[i], vias)
		}
	} else {
		vias = natsMergeVias(t.natsByCaller(call.Parent(), call, build, 0))
		if len(vias) == 0 && len(t.natsDropped) > 0 {
			medium := "nats-kv"
			if kind == natsConsumerDefinition {
				medium = "jetstream"
			}
			vias = []via{{Medium: medium, Role: role, How: f.FullName() + t.w.natsAt(c.Pos()),
				Open: "no call reaches this one: " + strings.Join(natsUniqueSorted(t.natsDropped), "; ")}}
		}
	}
	if defines := natsDefines(kind); defines != "" {
		for i := range vias {
			if vias[i].Medium == "jetstream" {
				vias[i].Defines = defines
			}
		}
	}
	var names, open []string
	for _, v := range vias {
		if v.Name != "" {
			names = append(names, v.Name)
		} else if v.Open != "" {
			open = append(open, v.Open)
		}
	}
	names = natsUniqueSorted(names)
	r := row{Kind: "nats", Name: strings.Join(names, ", "), From: []end{at}, Join: join{"call", f.FullName()}, Via: vias}
	reason := joined
	if len(names) == 0 {
		r.Name, r.Call = "(runtime "+unit+")", f.Name()
		if reason = natsFirst(open); reason == "" {
			reason = "the call gives no resolvable " + unit
		}
	}
	r.To = openEnd{reason}
	if kind == natsKeyValueUse && *natsKVOpensOnly {
		natsHoldKeyValueUse(&r)
	}
	return []row{r}
}

func (w *world) natsStreamForConsumer(v ssa.Value) (string, string) {
	if v == nil {
		return "", ""
	}
	t := w.natsTracer()
	handles := t.handles(binding{value: v})
	var stores, durables []string
	storeOpen, durableOpen := len(handles) == 0, len(handles) == 0
	for _, h := range handles {
		if h.open != "" {
			storeOpen, durableOpen = true, true
			continue
		}
		s, sOK, d, dOK := t.consumerHandle(h)
		stores, durables = append(stores, s...), append(durables, d...)
		storeOpen, durableOpen = storeOpen || !sOK, durableOpen || !dOK
	}
	var store, durable string
	if stores = natsUniqueSorted(stores); len(stores) == 1 && !storeOpen {
		store = stores[0]
	}
	if durables = natsUniqueSorted(durables); len(durables) == 1 && !durableOpen {
		durable = durables[0]
	}
	return store, durable
}

func (t *natsTracer) consumerHandle(h natsHandle) ([]string, bool, []string, bool) {
	name := h.f.Name()
	var streams, durables []natsName
	var streamWhy, durableWhy []string
	switch packagePath(h.f) {
	case jetstreamPkg:
		if !slices.Contains(natsConsumerMakers, name) && name != "Consumer" && name != "PushConsumer" {
			return nil, false, nil, false
		}
		config := natsConfigArg(h.args)
		used := 0
		if i := natsStringArg(h.args, 0); i >= 0 && (config >= 0 || natsStringArg(h.args, 1) >= 0) {
			streams, streamWhy = t.strings(natsLeaf{at: binding{h.args[i], h.frame}, pos: h.pos})
			used = 1
		} else if h.recv != nil {
			streams, streamWhy = t.handleNamesOf(binding{h.recv, h.frame}, natsMakesStream, "Name", "stream")
		} else {
			streamWhy = []string{"the call names no stream"}
		}
		switch {
		case config >= 0:
			cfg := binding{h.args[config], h.frame}
			if natsFieldIndex(cfg.value.Type(), "Durable") < 0 {
				durableWhy = []string{"an ordered consumer has no durable"}
				break
			}
			for _, o := range t.configOrigins(cfg) {
				n, r := t.originStrings(o, cfg.value.Type(), "Durable", false)
				if len(n) == 0 && len(r) == 0 {
					n, r = t.originStrings(o, cfg.value.Type(), "Name", false)
				}
				if len(n) == 0 && len(r) == 0 {
					r = []string{"the config names no durable"}
				}
				durables = append(durables, n...)
				durableWhy = append(durableWhy, r...)
			}
		case natsStringArg(h.args, used) >= 0:
			durables, durableWhy = t.strings(natsLeaf{at: binding{h.args[natsStringArg(h.args, used)], h.frame}, pos: h.pos})
		default:
			durableWhy = []string{"the call names no durable"}
		}
	case natsPkg:
		if !slices.Contains(natsLegacySubscriptions, name) {
			return nil, false, nil, false
		}
		if name == "PullSubscribe" && len(h.args) > 1 {
			durables, durableWhy = t.strings(natsLeaf{at: binding{h.args[1], h.frame}, pos: h.pos})
		}
		if len(h.args) > 0 {
			if _, ok := h.args[len(h.args)-1].Type().Underlying().(*types.Slice); ok {
				options, why := t.stringsIn(natsLeaf{at: binding{h.args[len(h.args)-1], h.frame}, pos: h.pos})
				streamWhy = append(streamWhy, why...)
				for _, option := range options {
					call, ok := natsResolve(option.at).value.(*ssa.Call)
					if !ok {
						continue
					}
					f, args := callTarget(call.Common())
					if packagePath(f) != natsPkg {
						continue
					}
					at := func(i int) natsLeaf { return natsLeaf{at: binding{args[i], option.at.frame}, pos: call.Pos()} }
					switch {
					case f.Name() == "Durable" && len(args) == 1:
						n, r := t.strings(at(0))
						durables, durableWhy = append(durables, n...), append(durableWhy, r...)
					case f.Name() == "Bind" && len(args) == 2:
						n, r := t.strings(at(0))
						streams, streamWhy = append(streams, n...), append(streamWhy, r...)
						n, r = t.strings(at(1))
						durables, durableWhy = append(durables, n...), append(durableWhy, r...)
					case f.Name() == "BindStream" && len(args) == 1:
						n, r := t.strings(at(0))
						streams, streamWhy = append(streams, n...), append(streamWhy, r...)
					}
				}
			}
		}
	default:
		return nil, false, nil, false
	}
	return natsNameStrings(streams), len(streams) > 0 && len(streamWhy) == 0, natsNameStrings(durables), len(durables) > 0 && len(durableWhy) == 0
}
