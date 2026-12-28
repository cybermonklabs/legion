package core

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/nats-io/nats-server/v2/server"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout/reviewed"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout/verify"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// layoutInput is the input a refusal of a layout step's render names, as the clustered hub's
// schema spells it.
const layoutInput = "accountLayout"

// renderStep is the text of a's layout step for the declaration's inputs in, its header aside: a
// step places every client the callout admits, so a step without a callout is refused, and so is a
// keyed clickHouse user, named by its input path and never its name: no step places a static
// reader, which the callout's account would hold, where its subscription of every reply inbox
// would receive every other client's replies, so the event store's reader connects through the
// auth service, which places it. Otherwise it is renderLayout's text of the step's declaration
// (natslayout.Declared), built once here. Each refusal is an InputError naming accountLayout.
func renderStep(a Authorization, in natslayout.Inputs) (string, error) {
	if a.Callout == nil {
		return "", InputErrorf(layoutInput, "accountLayout %q needs authCallout: a layout step places every client the callout admits, and the hub has no callout", a.Layout)
	}
	for i, u := range a.Users {
		if u.NKey != "" && u.Kind == KindClickHouse {
			return "", InputErrorf(layoutInput, "accountLayout %q: %s is a static clickHouse user, which no layout step places: in the callout's account its subscription of every reply inbox would receive every other client's replies, so the event store's reader connects through the auth service, which places it", a.Layout, u.label(i))
		}
	}
	l, err := natslayout.Declared(a.Layout, in)
	if err != nil {
		return "", InputErrorf(layoutInput, "accountLayout %q: %w", a.Layout, err)
	}
	return renderLayout(a, l)
}

// renderLayout is the text of l, a's layout, once the verifier passes l with the grants of a's
// static users and the kinds of those its rules read (staticKinds), and once that text passes the
// render's own check (deliveryRefusal), whose inputs beside the text come from the input the
// verifier judged; the verifier is judged on the very layout the text is written from. A refusal
// is an InputError naming accountLayout that joins the verifier's refusals, each a verify.Refusal,
// or else the check's, each a deliveryFault.
func renderLayout(a Authorization, l natslayout.Layout) (string, error) {
	return judgedLayout(a, l, verify.Check)
}

// judgedLayout is renderLayout with judge in verify.Check's place, so that a test can stand in a
// verifier that passes a faulty declaration and show the render's own check still refuses its text.
func judgedLayout(a Authorization, l natslayout.Layout, judge func(verify.Input) []verify.Refusal) (string, error) {
	in := verify.InputFor(l, staticGrants(a))
	in.StaticKinds = staticKinds(a)
	if refusals := judge(in); len(refusals) > 0 {
		errs := make([]error, len(refusals))
		for i, r := range refusals {
			errs[i] = r
		}
		return "", InputErrorf(layoutInput, "accountLayout %q: the verifier refuses the layout: %w", l.Step, errors.Join(errs...))
	}
	a.Layout = l.Step
	text := a.layoutText(l)
	if err := deliveryRefusal(text, deliveryInputs(in)); err != nil {
		return "", InputErrorf(layoutInput, "accountLayout %q: the render's check refuses its text: %w", l.Step, err)
	}
	return text, nil
}

// staticGrants are the grants of a's keyed users, each as the static occupant of its name: the one
// set of grants the render holds, since the auth service answers every other occupant, whose kinds
// Cipher's and verify's own tests judge.
func staticGrants(a Authorization) verify.Grants {
	grants := verify.Grants{}
	for _, u := range a.Users {
		if u.NKey == "" {
			continue
		}
		grants[natslayout.Occupant{Kind: natslayout.KindStatic, User: u.Name}] = natsgrant.Permissions{
			Publish: u.Publish.Allow, PublishDeny: u.Publish.Deny,
			Subscribe: u.Subscribe.Allow, SubscribeDeny: u.Subscribe.Deny,
		}
	}
	return grants
}

// verifiedKinds are the natsgrant kinds of the static users whose kind a rule of the verifier
// reads, by the hub's kind of each: Dispatch's.
var verifiedKinds = map[UserKind]string{KindDispatch: natsgrant.KindDispatch}

// staticKinds are the natsgrant kinds of a's keyed users whose kind verifiedKinds names, by the
// user's name, as staticGrants keys their grants.
func staticKinds(a Authorization) map[string]string {
	kinds := map[string]string{}
	for _, u := range a.Users {
		if kind, ok := verifiedKinds[u.Kind]; ok && u.NKey != "" {
			kinds[u.Name] = kind
		}
	}
	return kinds
}

// layoutText is the text of l for a, whose Layout is l's step, with no header: the accounts block,
// each account under a comment saying why it stands apart, with its JetStream, a's keyed users in
// the callout account, its exports and its imports, each one JSON object (keys sorted); then the
// authorization block, which holds the callout alone; then the fallback user and the callout's
// tail, as render writes them.
func (a Authorization) layoutText(l natslayout.Layout) string {
	var b strings.Builder
	b.WriteString("accounts {\n")
	for _, account := range l.Accounts {
		b.WriteString("  # " + account.Why + "\n  " + account.Name + " {\n")
		if account.JetStream != nil {
			b.WriteString("    jetstream: enabled\n")
		}
		if account.Name == l.CalloutAccount {
			b.WriteString("    users: [\n")
			a.writeUsers(&b, "      ")
			b.WriteString("    ]\n")
		}
		var exports, imports []Object
		for _, e := range account.ServiceExports {
			export := Object{{"service", e.Subject}, {"accounts", e.To}}
			if e.Response.Type != 0 {
				export = append(export, Field{"response_type", responseTypes[e.Response.Type]})
			}
			if e.Response.Threshold != 0 {
				export = append(export, Field{"response_threshold", e.Response.Threshold.String()})
			}
			exports = append(exports, export)
		}
		for _, e := range account.StreamExports {
			exports = append(exports, Object{{"stream", e.Subject}, {"accounts", e.To}})
		}
		for _, i := range account.ServiceImports {
			imported := Object{{"service", Object{{"account", i.From}, {"subject", i.Subject}}}}
			if i.Alias != "" {
				imported = append(imported, Field{"to", i.Alias})
			}
			imports = append(imports, imported)
		}
		for _, i := range account.StreamImports {
			imported := Object{{"stream", Object{{"account", i.From}, {"subject", i.Subject}}}}
			switch {
			case i.Local.Mapping() != "":
				imported = append(imported, Field{"to", i.Local.Mapping()})
			case i.Local.Prefix() != "":
				imported = append(imported, Field{"prefix", i.Local.Prefix()})
			}
			imports = append(imports, imported)
		}
		writeEntries(&b, "exports", exports)
		writeEntries(&b, "imports", imports)
		b.WriteString("  }\n")
	}
	block, tail, timeout := a.calloutParts()
	b.WriteString("}\nauthorization {\n" + block + timeout + "}\n")
	a.writeFallback(&b)
	b.WriteString(tail)
	return b.String()
}

// responseTypes are nats-server's names of a service export's response types.
var responseTypes = map[topology.ResponseType]string{topology.ResponseSingleton: "singleton", topology.ResponseStream: "stream"}

// writeEntries writes an account's exports or imports list, one object a line, or nothing for none.
func writeEntries(b *strings.Builder, key string, entries []Object) {
	if len(entries) == 0 {
		return
	}
	b.WriteString("    " + key + ": [\n")
	for _, entry := range entries {
		b.WriteString("      " + PyJSON(entry, PyJSONOptions{SortKeys: true}) + "\n")
	}
	b.WriteString("    ]\n")
}

// jsAPIPrefix is the JetStream API's subject prefix, and serverDropped the requests a
// JetStream-enabled account's own $JS.API.> import from the system account does not answer:
// nats-server v2.15.4 drops a request on that import whose subject starts with either
// (client.go processServiceImport), so the account's own JetStream never answers a direct get or
// a pull's next request it imports from elsewhere.
const jsAPIPrefix = "$JS.API."

var serverDropped = []string{jsAPIPrefix + "DIRECT.GET.>", jsAPIPrefix + "CONSUMER.MSG.NEXT.>"}

// The render's check keeps its own copies of these values of the verifier's, so that a fault in
// the verifier's copies cannot also pass the configuration text.

// The context records' stream, and the keys of its bucket, which the bucket's source copies into
// the notification stream.
var (
	contextStream = "KV_" + native.ContextRecordsBucket
	contextKeys   = "$KV." + native.ContextRecordsBucket + ".>"
)

// reservedAliasTokens are the tokens after $JS. that JetStream writes subjects under itself, which
// no alias may take. A domain's token is not among them: the hub's chart refuses every JetStream
// domain (chart_domain.go).
var reservedAliasTokens = []string{"ACK", "FC", "SNAPSHOT", "EVENT"}

// The clauses of the render's check, each the name its deliveryFault values carry: of
// double-delivery, of disjoint-pair, of jsapi-alias, of the protected stream-import refusal, and of
// context-source-crossing, in that order.
const (
	clausePairUnlisted = "pair-unlisted"
	clauseServerImport = "server-import"

	clauseListing       = "listing"
	clauseFormsOverlap  = "forms-overlap"
	clauseFormPlacement = "form-placement"
	clauseDenyCover     = "deny-cover"
	clauseClientGrant   = "client-grant"

	clauseSameName         = "same-name"
	clauseAliasUnderAPI    = "alias-under-api"
	clauseAliasPrefix      = "alias-prefix"
	clauseReservedToken    = "reserved-token"
	clauseSubjectLiteral   = "subject-literal"
	clauseAliasLiteral     = "alias-literal"
	clauseAliasUnderImport = "alias-under-import"
	clauseAliasUnderStream = "alias-under-stream"
	clauseAliasFamily      = "alias-family"
	clauseAliasNames       = "alias-names"

	clauseStreamFamily  = "stream-family"
	clauseContextKeys   = "context-keys"
	clauseImportMapping = "import-mapping"

	clauseContextSource = "context-source"
)

// deliveryFault is one refusal of the render's check: the refusal the verifier writes for the same
// fault, by its rule, account and subject, and the clause of the check that found it.
type deliveryFault struct {
	Refusal verify.Refusal
	Clause  string
}

func (f deliveryFault) Error() string {
	return f.Refusal.Error() + " (the render's check, clause " + f.Clause + ")"
}

func (f deliveryFault) Unwrap() error { return f.Refusal }

// checkInputs are what the render's check judges a text by that the text does not hold: the step,
// the listed disjoint pairs, the exported subjects of the context-source crossing's rows, and by
// account, the streams each JetStream-enabled account holds, the consumers on them and the subjects
// they capture; and the protected family table's rows.
type checkInputs struct {
	Step      natslayout.Step
	Disjoint  []natslayout.DisjointPair
	Crossing  []string
	Streams   map[string][]string
	Consumers map[string][]string
	Captures  map[string][]string
	Families  []reviewed.Family
}

// deliveryInputs are the check's inputs from in, the verifier's input for the layout the text is
// written from, never from its verdict: the layout's step, pairs, context-source rows and streams,
// in's consumers and captures, and reviewed's family rows.
func deliveryInputs(in verify.Input) checkInputs {
	var crossing []string
	for _, s := range in.Layout.ContextSourceServices {
		crossing = append(crossing, s.Subject)
	}
	for _, s := range in.Layout.ContextSourceStreams {
		crossing = append(crossing, s.Subject)
	}
	c := checkInputs{
		Step:      in.Layout.Step,
		Disjoint:  in.Layout.Disjoint,
		Crossing:  crossing,
		Streams:   map[string][]string{},
		Consumers: map[string][]string{},
		Captures:  map[string][]string{},
		Families:  reviewed.Families(),
	}
	for _, a := range in.Layout.Accounts {
		if a.JetStream == nil {
			continue
		}
		c.Streams[a.Name] = a.JetStream.Streams
		c.Consumers[a.Name] = in.AccountConsumers[a.Name]
		for _, stream := range a.JetStream.Streams {
			c.Captures[a.Name] = append(c.Captures[a.Name], in.Captures[stream]...)
		}
	}
	return c
}

// holder is the account that holds stream, "" for none.
func (in checkInputs) holder(stream string) string {
	for account, streams := range in.Streams {
		if slices.Contains(streams, stream) {
			return account
		}
	}
	return ""
}

// listed reports whether a pair of account lists the service imports whose local subjects are x
// and y.
func (in checkInputs) listed(account, x, y string) bool {
	return slices.ContainsFunc(in.Disjoint, func(d natslayout.DisjointPair) bool {
		return d.Account == account && ((d.First == x && d.Second == y) || (d.First == y && d.Second == x))
	})
}

// capturedFamilies are the families a stream of account captures at the step: those the family
// table says the account captures, and those a capture of the account overlaps.
func (in checkInputs) capturedFamilies(account string) []reviewed.Family {
	var out []reviewed.Family
	for _, f := range in.Families {
		if f.CaptureAccount[string(in.Step)] == account || slices.ContainsFunc(in.Captures[account], func(c string) bool { return natsgrant.SubjectsOverlap(c, f.Pattern) }) {
			out = append(out, f)
		}
	}
	return out
}

// deliveryRefusal is the render's check of text, a render's whole configuration, read with
// nats-server's own parser, beside in, what the text does not hold. It carries the verifier's three
// delivery rules, its protected stream-import refusal and its context-source crossing rule, each
// clause judging the text, so a text that holds a fault is refused even where its declaration would
// pass the verifier. It returns every refusal it finds, each a deliveryFault, joined.
//
// Double-delivery: nats-server v2.15.4 subscribes each service import of an account
// (accounts.go addServiceImportSub) and delivers a message to every subscription that matches it
// (client.go processMsgResults), so a subject that reaches two service imports of an account is
// answered twice. No two service imports of an account overlap unless in lists them as a pair of
// that account; and in an account whose JetStream is enabled, no service import meets the server's
// own $JS.API.> import from the system account but on the requests the server drops on it. A
// JetStream-disabled account gets that import only where no import of its covers $JS.API.INFO,
// which the verifier's jsapi-info rule refuses.
//
// Disjoint-pair: each listed pair is the context source's flow-control pair in the account
// that holds the notification stream, from the account that holds the context records; its forms
// share no subject and each lies under exactly one of its imports; its client deny covers every
// subject both imports match; and no user the text places in its account publishes such a subject.
//
// Jsapi-alias: a JetStream API request, but a direct get or a pull's next request, that a
// JetStream-enabled account imports from another account crosses under an alias, which the
// account's own JetStream does not answer: a literal under $JS.<alias>.API. whose alias token is no
// token JetStream writes under, onto one literal subject, that lies under no other import of the
// account, no stream import of it and no protected family, and names no stream or consumer the
// account holds.
//
// The protected stream-import refusal: a stream import, judged on the subject its messages arrive
// on (verify.EffectiveImportSubject), reaches no protected family a stream of its account captures,
// nor a context record's key in the account that holds the context records; one whose mapping the
// server would refuse is refused under import-mapping.
//
// Context-source crossing: no account but the one that holds the notification stream imports a
// row of the context-source crossing, judged on the subject the exporter names, so each row crosses
// into Notifications alone. The refusal names the exporting account, as the verifier's does.
func deliveryRefusal(text string, in checkInputs) error {
	parsed, err := conf.ParseWithChecks(text)
	if err != nil {
		return fmt.Errorf("nats-server's parser refuses the text: %w", err)
	}
	users, err := confUsers(parsed, strings.Split(text, "\n"))
	if err != nil {
		return err
	}
	c := deliveryCheck{in: in, accounts: textAccounts(parsed), users: users, context: in.holder(contextStream), notifications: in.holder(bus.Stream)}
	for _, a := range c.accounts {
		c.deliveries(a)
		c.aliases(a)
		c.streamImports(a)
		c.contextSource(a)
	}
	c.listings()
	return errors.Join(c.faults...)
}

// textAccount is one account of a text as nats-server's parser reads it: whether its JetStream is
// enabled, and its service and stream imports.
type textAccount struct {
	name      string
	jetStream bool
	services  []natslayout.ServiceImport
	streams   []textStream
}

// textStream is a stream import of a text's account, with the subject its messages arrive on
// (verify.EffectiveImportSubject), or the error of a mapping the server would refuse.
type textStream struct {
	natslayout.StreamImport
	arrives string
	err     error
}

// textAccounts are the accounts of parsed by name: each service import under its "to" as Alias,
// and each stream import put where its "to" or "prefix" says.
func textAccounts(parsed map[string]any) []textAccount {
	accounts, _ := plain(confValue(parsed, "accounts")).(map[string]any)
	out := make([]textAccount, 0, len(accounts))
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		fields, _ := plain(accounts[name]).(map[string]any)
		a := textAccount{name: name, jetStream: jetStreamEnabled(plain(confValue(fields, "jetstream")))}
		entries, _ := plain(confValue(fields, "imports")).([]any)
		for _, entry := range entries {
			e, _ := plain(entry).(map[string]any)
			to := confString(e, "to")
			if ref, ok := plain(confValue(e, "service")).(map[string]any); ok {
				a.services = append(a.services, natslayout.ServiceImport{Subject: confString(ref, "subject"), From: confString(ref, "account"), Alias: to})
				continue
			}
			ref, ok := plain(confValue(e, "stream")).(map[string]any)
			if !ok {
				continue
			}
			local := natslayout.SameName()
			switch prefix := confString(e, "prefix"); {
			case to != "":
				local = natslayout.MapTo(to)
			case prefix != "":
				local = natslayout.WithPrefix(prefix)
			}
			s := natslayout.StreamImport{Subject: confString(ref, "subject"), From: confString(ref, "account"), Local: local}
			arrives, err := verify.EffectiveImportSubject(s)
			a.streams = append(a.streams, textStream{StreamImport: s, arrives: arrives, err: err})
		}
		out = append(out, a)
	}
	return out
}

// confString is the string value of key in fields, "" for none.
func confString(fields map[string]any, key string) string {
	s, _ := plain(confValue(fields, key)).(string)
	return s
}

// jetStreamEnabled reports whether value, an account's jetstream field, enables its JetStream, as
// nats-server v2.15.4 reads the field (opts.go parseJetStreamForAccount): true, "enabled" or
// "enable", or a map of limits.
func jetStreamEnabled(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		return strings.EqualFold(v, "enabled") || strings.EqualFold(v, "enable")
	case map[string]any:
		return true
	}
	return false
}

// deliveryCheck is one run of the render's check: its inputs, the text's accounts and users, the
// accounts that hold the context records and the notification stream, and the faults found so far.
type deliveryCheck struct {
	in            checkInputs
	accounts      []textAccount
	users         []ConfUser
	context       string
	notifications string
	faults        []error
}

func (c *deliveryCheck) fault(clause string, rule verify.Rule, account, subject, format string, args ...any) {
	c.faults = append(c.faults, deliveryFault{Refusal: verify.Refusal{Rule: rule, Account: account, Subject: subject, Detail: fmt.Sprintf(format, args...)}, Clause: clause})
}

// account is the text's account name, and false for none.
func (c *deliveryCheck) account(name string) (textAccount, bool) {
	i := slices.IndexFunc(c.accounts, func(a textAccount) bool { return a.name == name })
	if i < 0 {
		return textAccount{}, false
	}
	return c.accounts[i], true
}

// deliveries judges a's service imports by double-delivery.
func (c *deliveryCheck) deliveries(a textAccount) {
	for k, x := range a.services {
		for _, y := range a.services[:k] {
			if natsgrant.SubjectsOverlap(x.LocalSubject(), y.LocalSubject()) && !c.in.listed(a.name, x.LocalSubject(), y.LocalSubject()) {
				c.fault(clausePairUnlisted, verify.RuleDoubleDelivery, a.name, x.LocalSubject(), "a subject reaches both it and the service import %s", y.LocalSubject())
			}
		}
		if !a.jetStream {
			continue
		}
		if meet, ok := natsgrant.SubjectsMeet(x.LocalSubject(), jsAPIPrefix+">"); ok && !slices.ContainsFunc(serverDropped, func(d string) bool { return server.SubjectMatchesFilter(meet, d) }) {
			c.fault(clauseServerImport, verify.RuleDoubleDelivery, a.name, x.LocalSubject(), "the server's own $JS.API.> import of a JetStream-enabled account also takes %s", meet)
		}
	}
}

// listings judges each listed pair by disjoint-pair.
func (c *deliveryCheck) listings() {
	notifications := c.notifications
	held, ok := c.account(notifications)
	pairImport := func(local string) bool {
		return ok && slices.ContainsFunc(held.services, func(i natslayout.ServiceImport) bool {
			return i.From == c.context && i.LocalSubject() == local && natsgrant.OverlapsFlowControlForm(local)
		})
	}
	for _, d := range c.in.Disjoint {
		refuse := func(clause, subject, format string, args ...any) {
			c.fault(clause, verify.RuleDisjointPair, d.Account, subject, format, args...)
		}
		if d.Account != notifications || d.First == d.Second || !pairImport(d.First) || !pairImport(d.Second) {
			refuse(clauseListing, d.Second, "a listing other than the context source's flow-control pair in %s", notifications)
		}
		if natsgrant.SubjectsOverlap(d.FirstForm, d.SecondForm) {
			refuse(clauseFormsOverlap, d.Second, "its forms %s and %s share a subject", d.FirstForm, d.SecondForm)
		}
		for _, form := range []string{d.FirstForm, d.SecondForm} {
			if server.SubjectMatchesFilter(form, d.First) == server.SubjectMatchesFilter(form, d.Second) {
				refuse(clauseFormPlacement, form, "the form lies under both or neither of the imports %s and %s", d.First, d.Second)
			}
		}
		meet, ok := natsgrant.SubjectsMeet(d.First, d.Second)
		if !ok {
			continue
		}
		if !slices.ContainsFunc(d.ClientDeny, func(deny string) bool { return server.SubjectMatchesFilter(meet, deny) }) {
			refuse(clauseDenyCover, d.Second, "its client deny %v does not cover %s, which both imports match", d.ClientDeny, meet)
		}
		for _, u := range c.users {
			if u.Account == d.Account && publishes(u.Publish, meet) {
				refuse(clauseClientGrant, d.Second, "the grant of %s allows a subject of %s, which both imports match", u.Name, meet)
			}
		}
	}
}

// aliases judges a's service imports by jsapi-alias.
func (c *deliveryCheck) aliases(a textAccount) {
	if !a.jetStream {
		return
	}
	for k, i := range a.services {
		if i.From == a.name || !strings.HasPrefix(i.Subject, jsAPIPrefix) || slices.ContainsFunc(serverDropped, func(d string) bool { return server.SubjectMatchesFilter(i.Subject, d) }) {
			continue
		}
		refuse := func(clause, format string, args ...any) {
			c.fault(clause, verify.RuleJSAPIAlias, a.name, i.Subject, format, args...)
		}
		alias := i.Alias
		tokens := strings.Split(alias, ".")
		switch {
		case alias == "":
			refuse(clauseSameName, "a JetStream API request crosses into a JetStream-enabled account under its own name, which the account's own JetStream also answers")
		case strings.HasPrefix(alias, jsAPIPrefix):
			refuse(clauseAliasUnderAPI, "its alias %s lies under %s", alias, jsAPIPrefix)
		case len(tokens) < 4 || tokens[0] != "$JS" || tokens[2] != "API":
			refuse(clauseAliasPrefix, "its alias %s lies under no $JS.<alias>.API. prefix", alias)
		case slices.Contains(reservedAliasTokens, tokens[1]):
			refuse(clauseReservedToken, "its alias token %s is a token JetStream writes under", tokens[1])
		}
		if !literal(i.Subject) {
			refuse(clauseSubjectLiteral, "it maps onto more than one subject")
		}
		if alias == "" {
			continue
		}
		if !literal(alias) {
			refuse(clauseAliasLiteral, "its alias %s is no literal subject", alias)
		}
		for m, other := range a.services {
			if m != k && server.SubjectMatchesFilter(alias, other.LocalSubject()) {
				refuse(clauseAliasUnderImport, "its alias %s lies under the import %s", alias, other.LocalSubject())
			}
		}
		for _, s := range a.streams {
			if s.err == nil && server.SubjectMatchesFilter(alias, s.arrives) {
				refuse(clauseAliasUnderStream, "its alias %s lies under the stream import %s", alias, s.arrives)
			}
		}
		for _, f := range c.in.Families {
			if server.SubjectMatchesFilter(alias, f.Pattern) {
				refuse(clauseAliasFamily, "its alias %s lies in the protected family %s", alias, f.Pattern)
			}
		}
		for _, name := range aliasNames(tokens) {
			if slices.Contains(c.in.Streams[a.name], name) {
				refuse(clauseAliasNames, "its alias names %s, a stream the account holds", name)
			}
			if slices.Contains(c.in.Consumers[a.name], name) {
				refuse(clauseAliasNames, "its alias names %s, a consumer the account holds", name)
			}
		}
	}
}

// streamImports judges a's stream imports by the protected stream-import refusal.
func (c *deliveryCheck) streamImports(a textAccount) {
	families := c.in.capturedFamilies(a.name)
	for _, s := range a.streams {
		if s.err != nil {
			c.fault(clauseImportMapping, verify.RuleImportMapping, a.name, s.LocalSubject(), "the stream import of %s from %s: %v", s.Subject, s.From, s.err)
			continue
		}
		for _, f := range families {
			if reaches(s.arrives, f) {
				c.fault(clauseStreamFamily, verify.RuleProtectedStreamImport, a.name, s.arrives, "the stream import from %s reaches %s, which a stream of %s captures", s.From, f.Pattern, a.name)
			}
		}
		if a.name == c.context && natsgrant.SubjectsOverlap(s.arrives, contextKeys) {
			c.fault(clauseContextKeys, verify.RuleProtectedStreamImport, a.name, s.arrives, "the stream import from %s reaches a context record's key, which the bucket's source copies into the notification stream", s.From)
		}
	}
}

// contextSource judges a's imports by context-source-crossing.
func (c *deliveryCheck) contextSource(a textAccount) {
	if a.name == c.notifications {
		return
	}
	refuse := func(from, subject string) {
		c.fault(clauseContextSource, verify.RuleContextSourceCrossing, from, subject, "a row of the context-source crossing is imported into %s, not %s", a.name, c.notifications)
	}
	for _, i := range a.services {
		if slices.Contains(c.in.Crossing, i.Subject) {
			refuse(i.From, i.Subject)
		}
	}
	for _, s := range a.streams {
		if slices.Contains(c.in.Crossing, s.Subject) {
			refuse(s.From, s.Subject)
		}
	}
}

// publishes reports whether rules, a user's publish permission in the text, let it publish some
// subject of pattern: an allow entry overlaps pattern and no deny entry holds their meeting, where
// no permission, or one that names no allow, allows every subject, as nats-server reads it.
func publishes(rules *Rules, pattern string) bool {
	allow, deny := []string{">"}, []string(nil)
	if rules != nil {
		deny = rules.Deny
		if len(rules.Allow) > 0 {
			allow = rules.Allow
		}
	}
	for _, entry := range allow {
		meet, ok := natsgrant.SubjectsMeet(entry, pattern)
		if ok && !slices.ContainsFunc(deny, func(d string) bool { return server.SubjectMatchesFilter(meet, d) }) {
			return true
		}
	}
	return false
}

// The render's check keeps its own copies of these helpers of the verifier's, so that a fault in
// the verifier's copies cannot also pass the configuration text.

// reaches reports whether some subject of pattern is f's own: pattern meets f's pattern outside
// every row f leaves out, as the verifier asks it.
func reaches(pattern string, f reviewed.Family) bool {
	meet, ok := natsgrant.SubjectsMeet(pattern, f.Pattern)
	return ok && !slices.ContainsFunc(f.Except, func(e string) bool { return server.SubjectMatchesFilter(meet, e) })
}

// literal reports whether subject holds no wildcard token.
func literal(subject string) bool {
	return !slices.ContainsFunc(strings.Split(subject, "."), func(t string) bool { return t == "*" || t == ">" })
}

// aliasNames are the tokens an alias carries after its API token, among them any stream or
// consumer name it holds.
func aliasNames(tokens []string) []string {
	if k := slices.Index(tokens, "API"); k >= 0 {
		return tokens[k+1:]
	}
	return nil
}
