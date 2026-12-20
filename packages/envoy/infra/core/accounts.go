package core

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"
	"github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/verify"
	"github.com/sjawhar/envoy/topology"
)

// layoutInput is the input a refusal of a layout step's render names, as the clustered hub's
// schema spells it.
const layoutInput = "accountLayout"

// renderStep is the text of a's layout step for the declaration's inputs in, its header aside: a
// step places every client the callout admits, so a step without a callout is refused; otherwise
// it is renderLayout's text of the step's declaration (natslayout.Declared), built once here. Each
// refusal is an InputError naming accountLayout.
func renderStep(a Authorization, in natslayout.Inputs) (string, error) {
	if a.Callout == nil {
		return "", InputErrorf(layoutInput, "accountLayout %q needs authCallout: a layout step places every client the callout admits, and the hub has no callout", a.Layout)
	}
	l, err := natslayout.Declared(a.Layout, in)
	if err != nil {
		return "", InputErrorf(layoutInput, "accountLayout %q: %w", a.Layout, err)
	}
	return renderLayout(a, l)
}

// renderLayout is the text of l, a's layout, once the verifier passes l with the grants of a's
// static users, and once that text passes the render's own check of its service imports
// (deliveryRefusal); the verifier is judged on the very layout the text is written from. Each
// refusal is an InputError naming accountLayout, every rule and subject the verifier or the check
// refuses.
func renderLayout(a Authorization, l natslayout.Layout) (string, error) {
	if refusals := verify.Check(verify.InputFor(l, staticGrants(a))); len(refusals) > 0 {
		lines := make([]string, len(refusals))
		for i, r := range refusals {
			lines[i] = r.Error()
		}
		return "", InputErrorf(layoutInput, "accountLayout %q: the verifier refuses the layout: %s", l.Step, strings.Join(lines, "; "))
	}
	a.Layout = l.Step
	text := a.layoutText(l)
	if err := deliveryRefusal(text, l.Disjoint); err != nil {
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
	block, tail := a.calloutParts()
	b.WriteString("}\nauthorization {\n" + block + "}\n")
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

// deliveryRefusal is the render's check of text, a render's whole configuration, which it reads
// with nats-server's own parser: nats-server v2.15.4 subscribes each service import of an account
// (accounts.go addServiceImportSub) and delivers a message to every subscription that matches it
// (client.go processMsgResults), so a subject that reaches two service imports of an account is
// answered twice. It refuses, as a verify.Refusal of rule double-delivery, an account where two
// service imports' local subjects overlap, unless disjoint lists them as a pair of that account
// that holds (disjointRefusal); and, in an account whose JetStream is enabled, a service import
// whose local subject meets the server's own $JS.API.> import from the system account anywhere
// but the requests the server drops on it. A JetStream-disabled account gets that import only where
// no import of its covers $JS.API.INFO, which the verifier's jsapi-info rule refuses.
func deliveryRefusal(text string, disjoint []natslayout.DisjointPair) error {
	parsed, err := conf.Parse(text)
	if err != nil {
		return fmt.Errorf("nats-server's parser refuses the text: %w", err)
	}
	accounts, _ := parsed["accounts"].(map[string]any)
	names := make([]string, 0, len(accounts))
	for name := range accounts {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		fields, _ := accounts[name].(map[string]any)
		var locals []string
		entries, _ := fields["imports"].([]any)
		for _, entry := range entries {
			e, _ := entry.(map[string]any)
			service, ok := e["service"].(map[string]any)
			if !ok {
				continue
			}
			local, _ := service["subject"].(string)
			if to, ok := e["to"].(string); ok {
				local = to
			}
			locals = append(locals, local)
		}
		for k, x := range locals {
			for _, y := range locals[:k] {
				if !natsgrant.SubjectsOverlap(x, y) {
					continue
				}
				pair := slices.IndexFunc(disjoint, func(d natslayout.DisjointPair) bool {
					return d.Account == name && ((d.First == x && d.Second == y) || (d.First == y && d.Second == x))
				})
				if pair < 0 {
					return verify.Refusal{Rule: verify.RuleDoubleDelivery, Account: name, Subject: x, Detail: "a subject reaches both it and the service import " + y}
				}
				if err := disjointRefusal(disjoint[pair]); err != nil {
					return err
				}
			}
			if fields["jetstream"] != "enabled" {
				continue
			}
			if meet, ok := natsgrant.SubjectsMeet(x, jsAPIPrefix+">"); ok && !slices.ContainsFunc(serverDropped, func(d string) bool { return server.SubjectMatchesFilter(meet, d) }) {
				return verify.Refusal{Rule: verify.RuleDoubleDelivery, Account: name, Subject: x, Detail: "the server's own $JS.API.> import of a JetStream-enabled account also takes " + meet}
			}
		}
	}
	return nil
}

// disjointRefusal refuses a listed pair, as a verify.Refusal of rule disjoint-pair, that does not
// keep its two imports apart: forms that share a subject, a form that lies under not exactly one of
// the imports, and a client deny that does not cover every subject both imports match.
func disjointRefusal(d natslayout.DisjointPair) error {
	refuse := func(detail string, args ...any) error {
		return verify.Refusal{Rule: verify.RuleDisjointPair, Account: d.Account, Subject: d.Second, Detail: fmt.Sprintf(detail, args...)}
	}
	if natsgrant.SubjectsOverlap(d.FirstForm, d.SecondForm) {
		return refuse("its forms %s and %s share a subject", d.FirstForm, d.SecondForm)
	}
	for _, form := range []string{d.FirstForm, d.SecondForm} {
		if server.SubjectMatchesFilter(form, d.First) == server.SubjectMatchesFilter(form, d.Second) {
			return refuse("the form %s lies under both or neither of the imports %s and %s", form, d.First, d.Second)
		}
	}
	meet, _ := natsgrant.SubjectsMeet(d.First, d.Second)
	if !slices.ContainsFunc(d.ClientDeny, func(deny string) bool { return server.SubjectMatchesFilter(meet, deny) }) {
		return refuse("its client deny %v does not cover %s, which both imports match", d.ClientDeny, meet)
	}
	return nil
}
