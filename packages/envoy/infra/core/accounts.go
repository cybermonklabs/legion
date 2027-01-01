package core

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/nats-io/nats-server/v2/server"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout/reviewed"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout/verify"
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

var responseTypes = map[natslayout.ResponseType]string{natslayout.ResponseSingleton: "singleton", natslayout.ResponseStream: "stream"}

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

const (
	clauseServicePair    = "service-pair"
	clauseServerImport   = "server-import"
	clauseServiceMapping = "service-mapping"

	clauseStreamFamily  = "stream-family"
	clauseImportMapping = "import-mapping"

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
	Step     natslayout.Step
	Captures map[string][]string
	Families []reviewed.Family
}

func deliveryInputs(in verify.Input) checkInputs {
	c := checkInputs{
		Step:     in.Layout.Step,
		Captures: map[string][]string{},
		Families: reviewed.FamiliesAt(string(in.Layout.Step)),
	}
	for _, a := range in.Layout.Accounts {
		if a.JetStream == nil {
			continue
		}
		for _, stream := range a.JetStream.Streams {
			c.Captures[a.Name] = append(c.Captures[a.Name], in.Captures[stream]...)
		}
	}
	return c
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
	c := deliveryCheck{in: in, accounts: textAccounts(parsed)}
	if c.placeholders(parsed); len(c.faults) > 0 {
		return errors.Join(c.faults...)
	}
	for _, a := range c.accounts {
		c.serviceMappings(a)
		c.deliveries(a)
		c.streamImports(a)
	}
	return errors.Join(c.faults...)
}

type textAccount struct {
	name      string
	jetStream bool
	services  []natslayout.ServiceImport
	renamed   []natslayout.ServiceImport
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
			if ref, ok := plain(e["service"]).(map[string]any); ok {
				i := natslayout.ServiceImport{Subject: confString(ref, "subject"), From: confString(ref, "account")}
				if _, renamed := e["to"]; renamed {
					a.renamed = append(a.renamed, i)
				} else {
					a.services = append(a.services, i)
				}
				continue
			}
			ref, ok := plain(e["stream"]).(map[string]any)
			if !ok {
				continue
			}
			local := natslayout.SameName()
			switch mapping, prefix := confString(e, "to"), confString(e, "prefix"); {
			case mapping != "":
				local = natslayout.MapTo(mapping)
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
	in       checkInputs
	accounts []textAccount
	faults   []error
}

func (c *deliveryCheck) fault(clause string, rule verify.Rule, account, subject, format string, args ...any) {
	c.faults = append(c.faults, deliveryFault{Refusal: verify.Refusal{Rule: rule, Account: account, Subject: subject, Detail: fmt.Sprintf(format, args...)}, Clause: clause})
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
				for _, key := range slices.Sorted(maps.Keys(v)) {
					if key != "to" {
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

func (c *deliveryCheck) serviceMappings(a textAccount) {
	for _, i := range a.renamed {
		c.fault(clauseServiceMapping, verify.RuleImportMapping, a.name, i.Subject, "the service import from %s has a \"to\", and an account imports a service under its own name", i.From)
	}
}

func (c *deliveryCheck) deliveries(a textAccount) {
	for k, x := range a.services {
		for _, y := range a.services[:k] {
			if natsgrant.SubjectsOverlap(x.Subject, y.Subject) {
				c.fault(clauseServicePair, verify.RuleDoubleDelivery, a.name, x.Subject, "a subject reaches both it and the service import %s", y.Subject)
			}
		}
		if !a.jetStream {
			continue
		}
		if meet, ok := natsgrant.SubjectsMeet(x.Subject, jsAPIPrefix+">"); ok && !slices.ContainsFunc(serverDropped, func(d string) bool { return server.SubjectMatchesFilter(meet, d) }) {
			c.fault(clauseServerImport, verify.RuleDoubleDelivery, a.name, x.Subject, "the server's own $JS.API.> import of a JetStream-enabled account also takes %s", meet)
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
	}
}

func reaches(pattern string, f reviewed.Family) bool {
	meet, ok := natsgrant.SubjectsMeet(pattern, f.Pattern)
	return ok && !slices.ContainsFunc(f.Except, func(e string) bool { return server.SubjectMatchesFilter(meet, e) })
}
