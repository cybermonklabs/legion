package policyrev

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
)

func privateKind() proxyrules.Kind {
	return proxyrules.Kind{
		Name: "widgetsxread", Hosts: []string{"api.github.com", "uploads.github.com"},
		Headers: []string{"authorization"}, Variables: []string{}, Ways: []string{proxyrules.WaySwap, proxyrules.WayMint},
		Allow: []proxyrules.Allow{{Method: "GET", PathPrefix: "/repos/acme/widgets"}},
	}
}

// TestPrivateKindKeepsEveryRule reads back what EncodePrivateKind wrote. A nil list and an empty
// one mean opposite things for allow, and different things for headers.
func TestPrivateKindKeepsEveryRule(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*proxyrules.Kind)
		want   func(*proxyrules.Kind)
	}{
		{name: "a whole kind"},
		{name: "no allow, so any path", change: func(k *proxyrules.Kind) { k.Allow = nil }},
		{name: "an empty allow, so no path", change: func(k *proxyrules.Kind) { k.Allow = []proxyrules.Allow{} }},
		{name: "no header", change: func(k *proxyrules.Kind) { k.Headers = []string{} }},
		{
			name:   "absent headers, written as the one they mean",
			change: func(k *proxyrules.Kind) { k.Headers = nil },
			want:   func(k *proxyrules.Kind) { k.Headers = []string{"authorization"} },
		},
		{name: "the signing way", change: func(k *proxyrules.Kind) { k.Ways = []string{proxyrules.WaySign} }},
		{name: "the exchange way", change: func(k *proxyrules.Kind) { k.Ways = []string{proxyrules.WayExchange} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in, want := privateKind(), privateKind()
			if tc.change != nil {
				tc.change(&in)
				tc.change(&want)
			}
			if tc.want != nil {
				tc.want(&want)
			}
			raw, err := EncodePrivateKind(in)
			if err != nil {
				t.Fatal(err)
			}
			got, err := ProfileRow{Name: "WIDGETS_READ", ProxyKind: in.Name, PrivateKind: raw}.Kind("", nil)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(*got, want) {
				t.Fatalf("kind = %#v, want %#v", *got, want)
			}
		})
	}
}

// TestProfileRowKindRefusesADoubtfulKind: each row here would lose or widen a limit if it were
// read as no kind, or with a default in place of what it does not say.
func TestProfileRowKindRefusesADoubtfulKind(t *testing.T) {
	const whole = `{"name":"widgetsxread","hosts":["api.github.com"],"headers":["authorization"],"variables":[],"ways":["swap","mint"],"allow":[]}`
	declared := []proxyrules.Kind{
		{Name: "github", Hosts: []string{"api.github.com"}, Ways: []string{proxyrules.WayMint}},
		{Name: "declaredxread", Hosts: []string{"api.github.com"}, Ways: []string{proxyrules.WayMint}},
	}
	for _, tc := range []struct {
		name, profile, tag, proxyKind, private string
		want                                   error
	}{
		{name: "a kind nothing declares", proxyKind: "widgetsxread", want: ErrKindMissing},
		{name: "a null kind is no kind", proxyKind: "widgetsxread", private: "null", want: ErrKindMissing},
		{name: "a tag for a kind nothing declares", tag: "slack", proxyKind: "slack", want: ErrKindMissing},
		{name: "a tag and a row that names no kind", tag: "github", want: ErrKindAmbiguous},
		{name: "a tag for another declared kind", tag: "github", proxyKind: "declaredxread", want: ErrKindAmbiguous},
		{name: "a tag beside a private kind", tag: "github", proxyKind: "widgetsxread", private: whole, want: ErrKindAmbiguous},
		{name: "a tag that names the private kind", tag: "widgetsxread", proxyKind: "widgetsxread", private: whole, want: ErrKindAmbiguous},
		{
			name: "a kind the file declares too", profile: "DECLARED_READ", proxyKind: "declaredxread",
			private: `{"name":"declaredxread","hosts":["api.github.com"],"headers":["authorization"],"variables":[],"ways":["mint"],"allow":null}`, want: ErrKindAmbiguous,
		},
		{name: "a kind of another name", proxyKind: "gadgetsxread", private: whole, want: ErrKindAmbiguous},
		{name: "another profile's whole kind", profile: "GADGETS_READ", proxyKind: "widgetsxread", private: whole, want: ErrKindAmbiguous},
		{name: "a kind and no name", private: whole, want: ErrKindAmbiguous},
		{name: "no allow key", proxyKind: "widgetsxread", private: `{"name":"widgetsxread","hosts":["api.github.com"],"headers":["authorization"],"variables":[],"ways":["swap","mint"]}`, want: ErrKindInvalid},
		{name: "no headers key", proxyKind: "widgetsxread", private: `{"name":"widgetsxread","hosts":["api.github.com"],"variables":[],"ways":["swap","mint"],"allow":[]}`, want: ErrKindInvalid},
		{name: "null headers", proxyKind: "widgetsxread", private: `{"name":"widgetsxread","hosts":["api.github.com"],"headers":null,"variables":[],"ways":["swap","mint"],"allow":[]}`, want: ErrKindInvalid},
		{name: "no way", proxyKind: "widgetsxread", private: `{"name":"widgetsxread","hosts":["api.github.com"],"headers":["authorization"],"variables":[],"ways":[],"allow":[]}`, want: ErrKindInvalid},
		{name: "no host", proxyKind: "widgetsxread", private: `{"name":"widgetsxread","hosts":[],"headers":["authorization"],"variables":[],"ways":["swap","mint"],"allow":[]}`, want: ErrKindInvalid},
		{name: "a rule this build does not know", proxyKind: "widgetsxread", private: `{"name":"widgetsxread","hosts":["api.github.com"],"headers":["authorization"],"variables":[],"ways":["swap","mint"],"allow":[],"queries":["a"]}`, want: ErrKindInvalid},
		{name: "a second allow in capitals", proxyKind: "widgetsxread", private: `{"name":"widgetsxread","hosts":["api.github.com"],"headers":["authorization"],"variables":[],"ways":["swap","mint"],"allow":[],"ALLOW":null}`, want: ErrKindInvalid},
		{name: "no JSON", proxyKind: "widgetsxread", private: `{`, want: ErrKindInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := ProfileRow{Name: "WIDGETS_READ", ProxyKind: tc.proxyKind, PrivateKind: json.RawMessage(tc.private)}
			if tc.profile != "" {
				row.Name = tc.profile
			}
			kind, err := row.Kind(tc.tag, declared)
			if !errors.Is(err, tc.want) || kind != nil {
				t.Fatalf("Kind = %+v, %v; want no kind and %v", kind, err, tc.want)
			}
		})
	}
}

func TestProfileRowKindReadsADeclaredKind(t *testing.T) {
	declared := []proxyrules.Kind{{Name: "slack", Hosts: []string{"slack.com"}}, {Name: "github", Hosts: []string{"api.github.com"}}}
	for _, tag := range []string{"", "github"} {
		got, err := ProfileRow{Name: "WIDGETS_READ", ProxyKind: "github"}.Kind(tag, declared)
		if err != nil || got != &declared[1] {
			t.Fatalf("Kind under the tag %q = %+v, %v; want the declared kind", tag, got, err)
		}
	}
	if got, err := (ProfileRow{Name: "OPEN"}).Kind("", declared); got != nil || err != nil {
		t.Fatalf("Kind of a profile behind no proxy = %+v, %v; want neither", got, err)
	}
}

func TestPrivateKindName(t *testing.T) {
	for name, want := range map[string]string{"DEEL_API_KEY": "deelxapixkey", "TOKEN_2": "tokenxqc", "github.a-b": "githubqkaqlb"} {
		if got := PrivateKindName(name); got != want {
			t.Errorf("PrivateKindName(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestNoTwoProfilesShareAPrivateKindName: the gate takes the name from PrivateKindName on both sides, so
// it cannot see a collision. An uppercase name holds no dot and a dotted name holds one.
func TestNoTwoProfilesShareAPrivateKindName(t *testing.T) {
	seen := map[string]string{}
	for _, alphabet := range []string{"AJKLQX_09", "ajklqx.-09"} {
		names := []string{""}
		for range 4 {
			longer := make([]string, 0, len(names)*len(alphabet))
			for _, name := range names {
				for _, c := range alphabet {
					longer = append(longer, name+string(c))
				}
			}
			names = longer
			for _, name := range names {
				if strings.Contains(alphabet, ".") && !strings.Contains(name, ".") {
					continue
				}
				kind := PrivateKindName(name)
				if other, taken := seen[kind]; taken {
					t.Fatalf("the profiles %s and %s share the kind %s", other, name, kind)
				}
				seen[kind] = name
			}
		}
	}
}
