package claimwalk

import "testing"

// The reading replaces only the spans the walk marked, never braces of
// SQL's own: braces in a comment or a string literal are read as written,
// even where a pair of them holds a whole statement. PostgreSQL 18 reads such
// a text as written: here it joins the two pieces across the line comment
// and reads claims (table_to_xml('claims'::regclass, ...)). The bundled
// parser refuses the text as written, so the send refuses; were the braces
// read as a span, the reading would parse and hold no relation. The walk must
// not pass the send in silence: it lists the text or refuses the send.
func TestSSAReadsATextWhoseBracesSpanAStatement(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		"select 1 /* { */; select table_to_xml('cla' -- note\n'ims'::regclass, true, false, ''); /* } */",
		"select '{'; select table_to_xml('cla' -- note\n'ims'::regclass, true, false, ''); select '}'",
	} {
		t.Run(text, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, sendOf(text))
			if err == nil && len(texts) == 0 {
				t.Fatalf("the walk gives <nil> and lists nothing for %q, a text PostgreSQL 18 reads as reading claims: want it listed or the send refused", text)
			}
		})
	}
}
