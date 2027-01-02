package hookkit

import "testing"

func TestHeldCountsUTF16UnitsAsBun(t *testing.T) {
	for _, c := range []struct {
		held  []string
		texts map[string]string
	}{
		{[]string{"abcdefghé"}, map[string]string{"abcdefghé": `"abcdefghé"`, "say abcdefghé now": `"say abcdefghé now"`}},
		{[]string{"abcdefghé:!"}, map[string]string{"x abcdefghé:! y": `"x <withheld> y"`, "abcdefghé:": `"<withheld>"`}},
		{[]string{"😀😀😀😀😀"}, map[string]string{"a😀😀😀😀😀b": `"a<withheld>b"`, "😀😀😀😀😀😀": `"<withheld>"`, "😀😀😀😀": `"😀😀😀😀"`}},
		{[]string{"abcdefghi😀"}, map[string]string{"abcdefghi😃": `"<withheld>\ude03"`, "zabcdefghi😀z": `"z<withheld>z"`}},
		{[]string{"0123456789"}, map[string]string{"é0123456789é": `"é<withheld>é"`, "😀0123456789😀": `"😀<withheld>😀"`}},
	} {
		var held Held
		for _, value := range c.held {
			held.Hold(value)
		}
		for text, want := range c.texts {
			if got := QuoteJS(held.Scrub(text)); got != want {
				t.Errorf("holding %q, scrub(%q) = %s, Bun gives %s", c.held, text, got, want)
			}
		}
	}
}
