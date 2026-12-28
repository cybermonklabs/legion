package policygate

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

// The two sides find a profile's proxy kind in different places on purpose. Today's broker reads
// the profiles file, where a proxy block is a kind of its profile's own. The converted side reads
// what is left once the profile's entry has gone from the file: its row, its credential's row and
// the kinds the file declares. A rule the conversion lost is then a difference here, and is never
// found again in the entry it was lost from.

// todayKind is the kind of name as today's broker reads it, nil for none.
func todayKind(in Inputs, name string) *proxyrules.Kind {
	if name == "" {
		return nil
	}
	if kind := in.Set.ProxyRules().Kind(name); kind != nil {
		return kind
	}
	return in.Profiles.FileRules().Kind(name)
}

func convertedKind(in Inputs, row policyrev.ProfileRow, credential policyrev.CredentialAttributes) (*proxyrules.Kind, error) {
	return row.Kind(credential.Legacy[policy.TagProxy], in.Profiles.Kinds())
}

func todayRules(in Inputs, name, kindName string, allow []proxyrules.Allow) (proxyrules.Rules, error) {
	if kindName == "" {
		return proxyrules.Rules{}, nil
	}
	kind := todayKind(in, kindName)
	if kind == nil {
		return proxyrules.Rules{}, fmt.Errorf("profile %s has no proxy kind %s", name, kindName)
	}
	return boundRules(name, kind, allow), nil
}

// convertedRules is the rules the converted rows hold the profile's requests to. A row whose kind
// cannot be told binds a kind of no host, which admits no request: its broker releases nothing for
// it, and compareProxyKind says why.
func convertedRules(in Inputs, row policyrev.ProfileRow, credential policyrev.CredentialAttributes, allow []proxyrules.Allow) proxyrules.Rules {
	kind, err := convertedKind(in, row, credential)
	switch {
	case err != nil:
		kind = &proxyrules.Kind{}
	case kind == nil:
		return proxyrules.Rules{}
	}
	return boundRules(row.Name, kind, allow)
}

func boundRules(name string, kind *proxyrules.Kind, allow []proxyrules.Allow) proxyrules.Rules {
	return proxyrules.Rules{Names: []proxyrules.Binding{{Name: name, Inline: kind, Allow: allow}}}
}

// compareProxyKind compares the kind today's broker holds the profile to, named today, with the one
// the converted rows do, field by field. The request comparison asks only for the hosts and paths
// its cases name, so a host or a path added beyond them shows here alone. The profile's own allow
// is another limit, which compareDecisionScope compares apart.
func compareProxyKind(in Inputs, c Case, today string, row policyrev.ProfileRow, credential policyrev.CredentialAttributes, report *Report) error {
	if today != row.ProxyKind {
		c.Variant = "proxy kind"
		addDecisionDifference(report, c, today, row.ProxyKind)
		return nil
	}
	before := todayKind(in, today)
	after, err := convertedKind(in, row, credential)
	if before == nil {
		// No kind on either side: a profile behind no proxy, or a file entry today's broker
		// refuses for a kind nothing declares, which the converted row is refused for too.
		if after != nil || (err == nil) != (today == "") {
			c.Variant = "proxy kind"
			addDecisionDifference(report, c, "no proxy kind", fmt.Sprintf("kind %+v, error %v", after, err))
		}
		return nil
	}
	if err != nil {
		c.Variant = "proxy kind"
		addDecisionDifference(report, c, "the kind "+before.Name, err.Error())
		return nil
	}
	report.Sources["proxy kinds"]++
	// CanonicalScope writes both with their defaults and in one order, so what differs is a rule.
	// The allow rows are compared as written: of the rows that match a request and name a body, the
	// last one holds (proxyrules.Allow.Operation), so their order is a rule too.
	was, is := before.CanonicalScope(), after.CanonicalScope()
	was.Allow, is.Allow = before.Allow, after.Allow
	return compareFields(c, "proxy kind ", reflect.ValueOf(was), reflect.ValueOf(is), report)
}

// compareFields adds a difference for each field of was, a struct, that is holds another value of.
// It reads the fields from the type, so one added to the type later is compared too.
func compareFields(c Case, prefix string, was, is reflect.Value, report *Report) error {
	for i := range was.NumField() {
		old, now := was.Field(i).Interface(), is.Field(i).Interface()
		if reflect.DeepEqual(old, now) {
			continue
		}
		oldText, err := json.Marshal(old)
		if err != nil {
			return err
		}
		nowText, err := json.Marshal(now)
		if err != nil {
			return err
		}
		field, _, _ := strings.Cut(was.Type().Field(i).Tag.Get("json"), ",")
		c.Variant = prefix + field
		addDecisionDifference(report, c, string(oldText), string(nowText))
	}
	return nil
}
