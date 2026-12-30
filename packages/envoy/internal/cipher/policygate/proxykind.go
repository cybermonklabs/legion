package policygate

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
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
			now := "no proxy kind"
			switch {
			case err != nil:
				now = err.Error()
			case after != nil:
				now = "the kind " + after.Name
			}
			addDecisionDifference(report, c, "no proxy kind", now)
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
		field, _, _ := strings.Cut(was.Type().Field(i).Tag.Get("json"), ",")
		if rows, ok := old.([]proxyrules.Allow); ok {
			before, after, query, err := allowTexts(rows, now.([]proxyrules.Allow))
			if err != nil {
				return err
			}
			c.Variant = prefix + field + query
			addDecisionDifference(report, c, before, after)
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
		c.Variant = prefix + field
		addDecisionDifference(report, c, string(oldText), string(nowText))
	}
	return nil
}

// allowTexts is two lists of allow rows as a report prints them. An exact query can hold what nobody
// outside the broker may read, so it reads "omitted", and query then says whether one differs. The rows
// themselves are compared raw before this is asked.
func allowTexts(was, is []proxyrules.Allow) (before, after, query string, err error) {
	text := func(rows []proxyrules.Allow) (string, error) {
		rows = slices.Clone(rows)
		for i := range rows {
			if _, set := rows[i].QueryExact.Value(); set {
				rows[i].QueryExact = proxyrules.NewExactQuery("omitted")
			}
		}
		b, err := json.Marshal(rows)
		return string(b), err
	}
	if before, err = text(was); err != nil {
		return "", "", "", err
	}
	if after, err = text(is); err != nil {
		return "", "", "", err
	}
	for i := range max(len(was), len(is)) {
		var old, now proxyrules.ExactQuery
		if i < len(was) {
			old = was[i].QueryExact
		}
		if i < len(is) {
			now = is[i].QueryExact
		}
		if old != now {
			return before, after, ", with another exact query", nil
		}
	}
	return before, after, "", nil
}
