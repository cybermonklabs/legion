package core

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/natslayout/verify"
	"github.com/sjawhar/envoy/topology"
)

const layoutInput = "accountLayout"

func renderStep(a Authorization, in natslayout.Inputs) (string, error) {
	if a.Callout == nil {
		return "", InputErrorf(layoutInput, "accountLayout %q needs authCallout: a layout step places every client the callout admits, and the hub has no callout", a.Layout)
	}
	for i, u := range a.Users {
		if u.NKey != "" && u.Kind == KindClickHouse {
			return "", InputErrorf(layoutInput, "accountLayout %q: %s is a static clickHouse user, which no layout step places: in the callout's account its subscription of every reply inbox would receive every other client's replies, so the event store's reader connects through the auth service, which places it", a.Layout, u.label(i))
		}
	}
	if a.Layout == natslayout.StepNative {
		if err := a.refuseForNewServers(); err != nil {
			return "", err
		}
	}
	l, err := natslayout.Declared(a.Layout, in)
	if err != nil {
		return "", InputErrorf(layoutInput, "accountLayout %q: %w", a.Layout, err)
	}
	return renderLayout(a, l)
}

func (a Authorization) refuseForNewServers() error {
	if len(a.EdgeMachines) > 0 {
		return InputErrorf("accountLayoutEdgeMachines", "accountLayoutEdgeMachines names edge machines with accountLayout %q, where no edge listener has a place", a.Layout)
	}
	if err := a.refuseWiderService(layoutInput); err != nil {
		return err
	}
	for i, u := range a.Users {
		if u.Name != a.Callout.ServiceUser {
			return InputErrorf(layoutInput, "accountLayout %q: %s %q is a user of the file, and there every client connects through the auth service, so callout.serviceUser %q is the only user", a.Layout, u.label(i), u.Name, a.Callout.ServiceUser)
		}
	}
	return nil
}

func renderLayout(a Authorization, l natslayout.Layout) (string, error) {
	return judgedLayout(a, l, verify.Check)
}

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

var verifiedKinds = map[UserKind]string{KindDispatch: natsgrant.KindDispatch}

func staticKinds(a Authorization) map[string]string {
	kinds := map[string]string{}
	for _, u := range a.Users {
		if kind, ok := verifiedKinds[u.Kind]; ok && u.NKey != "" {
			kinds[u.Name] = kind
		}
	}
	if a.Callout != nil {
		kinds[a.Callout.ServiceUser] = verify.StaticAuthService
	}
	return kinds
}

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
			if i.Share {
				imported = append(imported, Field{"share", true})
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
	b.WriteString("}\nauthorization {\n")
	if l.CalloutAccount == natslayout.GlobalAccount {
		b.WriteString("  users: [\n")
		a.writeUsers(&b, "    ")
		b.WriteString("  ]\n")
	}
	b.WriteString(block + timeout + "}\n")
	a.writeFallback(&b)
	b.WriteString(tail)
	return b.String()
}

var responseTypes = map[topology.ResponseType]string{topology.ResponseSingleton: "singleton", topology.ResponseStream: "stream"}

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

const jsAPIPrefix = "$JS.API."

var serverDropped = []string{jsAPIPrefix + "DIRECT.GET.>", jsAPIPrefix + "CONSUMER.MSG.NEXT.>"}

var (
	contextStream = "KV_" + native.ContextRecordsBucket
	contextKeys   = "$KV." + native.ContextRecordsBucket + ".>"
)

var reservedAliasTokens = []string{"ACK", "FC", "SNAPSHOT", "EVENT"}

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

	clauseNamePlaceholder = "name-placeholder"
)

type deliveryFault struct {
	Refusal verify.Refusal
	Clause  string
}

func (f deliveryFault) Error() string {
	return f.Refusal.Error() + " (the render's check, clause " + f.Clause + ")"
}

func (f deliveryFault) Unwrap() error { return f.Refusal }

type checkInputs struct {
	Step      natslayout.Step
	Disjoint  []natslayout.DisjointPair
	Crossing  []string
	Streams   map[string][]string
	Consumers map[string][]string
	Captures  map[string][]string
	Families  []reviewed.Family
}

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
		Families:  reviewed.FamiliesAt(string(in.Layout.Step)),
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

func (in checkInputs) holder(stream string) string {
	for account, streams := range in.Streams {
		if slices.Contains(streams, stream) {
			return account
		}
	}
	return ""
}

func (in checkInputs) listed(account, x, y string) bool {
	return slices.ContainsFunc(in.Disjoint, func(d natslayout.DisjointPair) bool {
		return d.Account == account && ((d.First == x && d.Second == y) || (d.First == y && d.Second == x))
	})
}

func (in checkInputs) capturedFamilies(account string) []reviewed.Family {
	var out []reviewed.Family
	for _, f := range in.Families {
		if f.CaptureAccount[string(in.Step)] == account || slices.ContainsFunc(in.Captures[account], func(c string) bool { return natsgrant.SubjectsOverlap(c, f.Pattern) }) {
			out = append(out, f)
		}
	}
	return out
}

func deliveryRefusal(text string, in checkInputs) error {
	parsed, err := conf.ParseWithChecks(text)
	if err != nil {
		return fmt.Errorf("nats-server's parser refuses the text: %w", err)
	}
	read, err := parsedConf(parsed, strings.Split(text, "\n"))
	if err != nil {
		return err
	}
	c := deliveryCheck{in: in, accounts: textAccounts(parsed), users: read.users, context: in.holder(contextStream), notifications: in.holder(bus.Stream)}
	if c.placeholders(parsed); len(c.faults) > 0 {
		return errors.Join(c.faults...)
	}
	for _, a := range c.accounts {
		c.deliveries(a)
		c.aliases(a)
		c.streamImports(a)
		c.contextSource(a)
	}
	c.listings()
	return errors.Join(c.faults...)
}

type textAccount struct {
	name      string
	jetStream bool
	services  []natslayout.ServiceImport
	streams   []textStream
}

type textStream struct {
	natslayout.StreamImport
	arrives string
	err     error
}

func textAccounts(parsed map[string]any) []textAccount {
	accounts, _ := plain(parsed["accounts"]).(map[string]any)
	out := make([]textAccount, 0, len(accounts))
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		fields, _ := plain(accounts[name]).(map[string]any)
		a := textAccount{name: name, jetStream: jetStreamEnabled(plain(fields["jetstream"]))}
		entries, _ := plain(fields["imports"]).([]any)
		for _, entry := range entries {
			e, _ := plain(entry).(map[string]any)
			to := confString(e, "to")
			if ref, ok := plain(e["service"]).(map[string]any); ok {
				a.services = append(a.services, natslayout.ServiceImport{Subject: confString(ref, "subject"), From: confString(ref, "account"), Alias: to})
				continue
			}
			ref, ok := plain(e["stream"]).(map[string]any)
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

func confString(fields map[string]any, key string) string {
	s, _ := plain(fields[key]).(string)
	return s
}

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

func (c *deliveryCheck) account(name string) (textAccount, bool) {
	i := slices.IndexFunc(c.accounts, func(a textAccount) bool { return a.name == name })
	if i < 0 {
		return textAccount{}, false
	}
	return c.accounts[i], true
}

func (c *deliveryCheck) placeholders(parsed map[string]any) {
	accounts, _ := plain(parsed["accounts"]).(map[string]any)
	for _, account := range slices.Sorted(maps.Keys(accounts)) {
		var walk func(field string, value any)
		walk = func(field string, value any) {
			switch v := plain(value).(type) {
			case string:
				if token := verify.Placeholder(v); token != "" {
					c.fault(clauseNamePlaceholder, verify.RuleNamePlaceholder, account, v, "its %s holds %s, which nats-server reads as a mapping placeholder", field, token)
				}
			case []any:
				for _, member := range v {
					walk(field, member)
				}
			case map[string]any:
				_, mapped := v["stream"]
				for _, key := range slices.Sorted(maps.Keys(v)) {
					if !mapped || key != "to" {
						walk(field+" "+key, v[key])
					}
				}
			}
		}
		walk("name", account)
		fields, _ := plain(accounts[account]).(map[string]any)
		for _, key := range []string{"exports", "imports"} {
			walk(key, fields[key])
		}
	}
}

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

func (c *deliveryCheck) contextSource(a textAccount) {
	if a.name == c.notifications {
		return
	}
	refuse := func(from, subject string) {
		c.fault(clauseContextSource, verify.RuleContextSourceCrossing, from, subject, "a row of the context-source crossing is imported into %s, not %s", a.name, c.notifications)
	}
	for _, i := range a.services {
		if verify.CrossesContextSource(c.in.Step, c.in.Crossing, i.From, a.name, i.Subject) {
			refuse(i.From, i.Subject)
		}
	}
	for _, s := range a.streams {
		if verify.CrossesContextSource(c.in.Step, c.in.Crossing, s.From, a.name, s.Subject) {
			refuse(s.From, s.Subject)
		}
	}
}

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

func reaches(pattern string, f reviewed.Family) bool {
	meet, ok := natsgrant.SubjectsMeet(pattern, f.Pattern)
	return ok && !slices.ContainsFunc(f.Except, func(e string) bool { return server.SubjectMatchesFilter(meet, e) })
}

func literal(subject string) bool {
	return !slices.ContainsFunc(strings.Split(subject, "."), func(t string) bool { return t == "*" || t == ">" })
}

func aliasNames(tokens []string) []string {
	if k := slices.Index(tokens, "API"); k >= 0 {
		return tokens[k+1:]
	}
	return nil
}
