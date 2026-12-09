package judge

import "testing"

// TestRepeatedMemberReadsAMemberAsEncodingJSONDoes: a reply names a member twice where a later
// name is an earlier one as encoding/json reads it into Ask's answer: the same name, the same
// name in an escaped spelling, or the same name in another case, which encoding/json matches to
// the same field. A reply that names each member once, in the schema's order or another, names
// none twice, and neither does a value that is no JSON object, which Ask's own read refuses.
func TestRepeatedMemberReadsAMemberAsEncodingJSONDoes(t *testing.T) {
	for _, c := range []struct{ name, reply, want string }{
		{"each member once", `{"reason":"r","purpose":"ordinary","verdict":"deny"}`, ""},
		{"each member once in another order", `{"verdict":"deny","reason":"r","purpose":"ordinary"}`, ""},
		{"the same name", `{"reason":"r","purpose":"ordinary","verdict":"deny","verdict":"grant"}`, "verdict"},
		{"an escaped spelling", `{"reason":"r","purpose":"ordinary","verdict":"deny","verd\u0069ct":"grant"}`, "verdict"},
		{"another case", `{"reason":"r","purpose":"ordinary","verdict":"deny","VERDICT":"grant"}`, "VERDICT"},
		{"a repeated reason", `{"reason":"r","reason":"s","purpose":"ordinary","verdict":"deny"}`, "reason"},
		{"no object", `["verdict","verdict"]`, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := repeatedMember([]byte(c.reply)); got != c.want {
				t.Errorf("repeatedMember(%s) = %q; want %q", c.reply, got, c.want)
			}
		})
	}
}
