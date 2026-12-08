package claimwalk

import (
	"slices"
	"strings"
	"testing"
)

// The two texts that branchSource's loop sends: the first where its condition
// holds, the second where it does not.
const (
	branchThen  = "select token from claims c"
	branchOther = "select token from claims d"
)

// sendLines is the lines of a function body, one statement to a line.
func sendLines(lines ...string) string {
	return "\t" + strings.Join(lines, "\n\t")
}

// branchSource is a main package whose Send runs statements, then a loop of
// one pass that names claims "claims c" where condition holds and appends
// " d" to it where it does not, and sends a select from that name. The
// name's value depends on itself, so only finite execution reads it. A
// condition the walk keeps gives the one text of its branch; an unread one
// gives both. prelude comes before Send, and imports beside context.
func branchSource(imports, prelude, statements, condition string) string {
	return supersetSource(imports, prelude+`
func Send(ctx context.Context, tx querier) {
`+statements+`
	name := "claims"
	for i := 0; i < 1; i++ {
		if `+condition+` {
			name = "claims c"
		} else {
			name = name + " d"
		}
	}
	tx.Query(ctx, "select token from "+name)
}`)
}

// reviewSource is a main package whose Send runs statements, then a loop of
// one pass that names claims where condition holds, and sends a select from
// the name, which is a table other than claims otherwise.
func reviewSource(statements, condition string) string {
	return supersetSource("", `func Send(ctx context.Context, tx querier) {
`+statements+`
	name := "issues"
	for i := 0; i < 1; i++ {
		if `+condition+` {
			name = "claims"
		}
	}
	tx.Query(ctx, "select token from "+name)
}`)
}

// listsOrRefusesTheSend fails the test where source, a program that sends a
// text that holds sent, gets neither a listed text that holds sent nor a
// refusal of the send on the line of its tx.Query: a send of claims that the
// walk passes in silence.
func listsOrRefusesTheSend(t *testing.T, source, sent string) {
	t.Helper()
	root, texts, err := walkSupersetTexts(t, source)
	if err != nil {
		refusesTheSend(t, root, source, err, texts)
		return
	}
	if !slices.ContainsFunc(texts, func(text string) bool { return strings.Contains(text, sent) }) {
		t.Fatalf("the walk lists %q and refuses nothing, but the program sends %q", texts, sent)
	}
}

// A number the walk keeps is Go's exact value, or the walk does not read it,
// and an unread condition makes finite execution take each branch, so the
// send of the branch that Go takes is listed, or refused where its text is
// unread. The programs of the first table are sends of claims that the walk
// must list or refuse: each computes a value that Go truncates, wraps or
// rounds, and tests it in a loop, a call, or an index.
//
// The rows of the second table hold what the walk keeps and what it does not.
// Each runs a loop of one pass that names claims "claims c" where its
// condition holds and "claims d" where it does not, so a condition that is
// kept gives its branch's text alone, and an unread one both texts: a value
// kept where Go gives another selects the wrong branch, and one dropped where
// it fits takes both.
func TestSSAIntegerOperationsKeepOnlyExactGoValues(t *testing.T) {
	t.Parallel()
	const claims = "select token from claims"
	for _, tc := range []struct{ name, source, sent string }{
		{"a loop that tests a/2 of 7", reviewSource(sendLines("a := 7"), "a/2 == 3"), claims},
		{"a called function that tests a/2 of 7", supersetSource("", `func pick(ctx context.Context, tx querier, a int) {
	name := "issues"
	for i := 0; i < 1; i++ {
		if a/2 == 3 {
			name = "claims"
		}
	}
	tx.Query(ctx, "select token from "+name)
}
func Send(ctx context.Context, tx querier) { pick(ctx, tx, 7) }`), claims},
		{"-7/2 is -3", reviewSource(sendLines("a := -7"), "a/2 == -3"), claims},
		{"a/2*2 of 7 is 6", reviewSource(sendLines("a := 7"), "a/2*2 == 6"), claims},
		{"a uint8 255 incremented", reviewSource(sendLines("var b uint8 = 255", "b++"), "b == 0"), claims},
		{"uint8 of the int 300", reviewSource(sendLines("var b int = 300", "c := uint8(b)"), "c == 44"), claims},
		{"an int64 overflow", supersetSource("", `func Send(ctx context.Context, tx querier) {
	var a int64 = 9223372036854775807
	name := "issues"
	for i := 0; i < 1; i++ {
		a++
		if a < 0 {
			name = "claims"
		}
	}
	tx.Query(ctx, "select token from "+name)
}`), claims},
		{"uint32 of the int -1", reviewSource(sendLines("var a int = -1"), "uint32(a) == 4294967295"), claims},
		{"an index after a uint8 wrap", supersetSource("", `func Send(ctx context.Context, tx querier) {
	var b uint8 = 255
	b++
	t := []string{"claims", "issues"}
	tx.Query(ctx, "select token from "+t[b])
}`), claims},
		{"a string cut to empty that hid the table", supersetSource("", `func Send(ctx context.Context, tx querier) {
	s := "-- "
	tx.Query(ctx, "select 1 "+s[:0]+"from claims")
}`), "select 1 from claims"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listsOrRefusesTheSend(t, tc.source, tc.sent)
		})
	}

	then := []string{branchThen}
	both := []string{branchThen, branchOther}
	const math = `; "math"`
	for _, tc := range []struct {
		name, imports, prelude, statements, condition string
		want                                          []string
	}{
		// Division and remainder truncate toward zero.
		{"7/2 is 3", "", "", sendLines("a := 7"), "a/2 == 3", then},
		{"-7/2 is -3", "", "", sendLines("a := -7"), "a/2 == -3", then},
		{"-7%2 is -1", "", "", sendLines("a := -7"), "a%2 == -1", then},
		{"7/2*2 is 6", "", "", sendLines("a := 7"), "a/2*2 == 6", then},
		{"4 summed from a counted loop is 6", "", "", sendLines("sum := 0", "for i := 0; i < 4; i++ {", "\tsum += i", "}"), "sum == 6", then},
		{"an integer divided by zero", "", "", sendLines("var a int = 7", "var z int"), "a/z == 0", both},
		{"the least int64 divided by -1", "", "", sendLines("var a int64 = -9223372036854775808", "var b int64 = -1"), "a/b == a", both},

		// A result is kept only where its type holds it, up to uint64's range.
		{"a uint8 254+1", "", "", sendLines("var b uint8 = 254", "b++"), "b == 255", then},
		{"a uint8 255+1", "", "", sendLines("var b uint8 = 255", "b++"), "b == 0", both},
		{"a uint8 0-1", "", "", sendLines("var b uint8", "b--"), "b == 255", both},
		{"an int64 one below its greatest +1", "", "", sendLines("var a int64 = 9223372036854775806", "a++"), "a == 9223372036854775807", then},
		{"an int64 greatest +1", "", "", sendLines("var a int64 = 9223372036854775807", "a++"), "a < 0", both},
		{"a uint64 one below its greatest +1", "", "", sendLines("var a uint64 = 18446744073709551614", "a++"), "a == 18446744073709551615", then},
		{"a uint64 greatest +1", "", "", sendLines("var a uint64 = 18446744073709551615", "a++"), "a == 0", both},
		{"an int32 2^16*2^14", "", "", sendLines("var a int32 = 65536", "a *= 16384"), "a == 1073741824", then},
		{"an int32 2^16*2^15", "", "", sendLines("var a int32 = 65536", "a *= 32768"), "a < 0", both},
		{"a named uint8 254+1", "", "type level uint8", sendLines("var b level = 254", "b++"), "b == 255", then},
		{"a named uint8 255+1", "", "type level uint8", sendLines("var b level = 255", "b++"), "b == 0", both},
		{"an int one below the architecture's greatest +1", math, "", sendLines("var n int = math.MaxInt - 1", "n++"), "n == math.MaxInt", then},
		{"an int greatest +1", math, "", sendLines("var n int = math.MaxInt", "n++"), "n < 0", both},
		{"a uintptr greatest +1", math, "", sendLines("var n uintptr = math.MaxUint", "n++"), "n == 0", both},

		// Unary - and ^ keep a result that the type holds. ^ of an unsigned
		// integer is taken within the type's width.
		{"-(-127) of an int8", "", "", sendLines("var a int8 = -127"), "-a == 127", then},
		{"-(-128) of an int8", "", "", sendLines("var a int8 = -128"), "-a == -128", both},
		{"-0 of a uint8", "", "", sendLines("var a uint8"), "-a == 0", then},
		{"-1 of a uint8", "", "", sendLines("var a uint8 = 1"), "-a == 255", both},
		{"^5 of a uint8", "", "", sendLines("var a uint8 = 5"), "^a == 250", then},
		{"^5 of an int8", "", "", sendLines("var a int8 = 5"), "^a == -6", then},
		{"^0 of a uint64", "", "", sendLines("var a uint64"), "^a == 18446744073709551615", then},

		// A left shift is kept where its result fits; a right shift is
		// arithmetic and a count past the width leaves 0 or -1.
		{"1<<7 of a uint8", "", "", sendLines("var a uint8 = 1"), "a<<7 == 128", then},
		{"1<<8 of a uint8", "", "", sendLines("var a uint8 = 1"), "a<<8 == 0", both},
		{"-1<<7 of an int8", "", "", sendLines("var a int8 = -1"), "a<<7 == -128", then},
		{"1<<7 of an int8", "", "", sendLines("var a int8 = 1"), "a<<7 == -128", both},
		{"1<<63 of a uint64", "", "", sendLines("var a uint64 = 1", "var s uint = 63"), "a<<s == 9223372036854775808", then},
		{"1<<63 of an int64", "", "", sendLines("var a int64 = 1", "var s uint = 63"), "a<<s < 0", both},
		{"1 shifted left by an enormous count", "", "", sendLines("var a int = 1", "var s uint = 1000000"), "a<<s == 0", both},
		{"-8>>1 of an int", "", "", sendLines("var a int = -8"), "a>>1 == -4", then},
		{"-8>>100 of an int", "", "", sendLines("var a int = -8"), "a>>100 == -1", then},
		{"a negative count of <<", "", "", sendLines("var a int = 1", "var s int = -1"), "a<<s == 0", both},
		{"a negative count of >>", "", "", sendLines("var a int = 8", "var s int = -1"), "a>>s == 0", both},

		// A conversion is kept where the target type holds the value. go/ssa
		// converts a constant to a constant of the new type with the same
		// value, so a converted constant and a converted computed value
		// are two rules.
		{"uint8 of the int 255", "", "", sendLines("var a int = 255"), "uint8(a) == 255", then},
		{"uint8 of the int 300", "", "", sendLines("var a int = 300"), "uint8(a) == 44", both},
		{"uint8 of a computed 255", "", "", sendLines("var a int = 254", "a++"), "uint8(a) == 255", then},
		{"uint8 of a computed 300", "", "", sendLines("var a int = 299", "a++"), "uint8(a) == 44", both},
		{"uint32 of a computed -1", "", "", sendLines("var a int = 0", "a--"), "uint32(a) == 4294967295", both},
		{"int64 of a computed uint64 greatest", "", "", sendLines("var a uint64 = 18446744073709551614", "a++"), "int64(a) == -1", both},
		{"uint64 of a computed uint32 greatest", "", "", sendLines("var a uint32 = 4294967294", "a++"), "uint64(a) == 4294967295", then},
		{"a named int32 of a computed 2^31", "", "type id int32", sendLines("var a int64 = 2147483647", "a++"), "id(a) == -2147483648", both},

		// Go rounds a floating-point or complex result, so the walk reads
		// none of them, a comparison included, whatever the kind of the
		// constants: the zero of a float type is the integer 0.
		{"1e16+1 of a float64", "", "", sendLines("a, b := 1e16, 1.0"), "a+b == a", both},
		{"16777216+1 of a float32", "", "", sendLines("var a float32 = 16777216", "var b float32 = 1"), "a+b == a", both},
		{"a zero float64", "", "", sendLines("var f float64"), "f == 0", both},
		{"2^53+1 of a complex128", "", "", sendLines("var z complex128 = 9007199254740992"), "z+1 == z", both},
		{"a float32 of a computed int", "", "", sendLines("var a int = 16777216", "a++"), "float32(a) == 16777216", both},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, texts, err := walkSupersetTexts(t, branchSource(tc.imports, tc.prelude, tc.statements, tc.condition))
			if err != nil || !slices.Equal(texts, tc.want) {
				t.Fatalf("the walk gives %v and lists %q, want %q", err, texts, tc.want)
			}
		})
	}

	// In-range arithmetic stays known, so a counted loop runs to its bound
	// and gives the one text it builds.
	t.Run("a counted loop runs to its bound", func(t *testing.T) {
		t.Parallel()
		_, texts, err := walkSupersetTexts(t, supersetSource("", `func Send(ctx context.Context, tx querier) {
	extra := ""
	for i := 0; i < 3; i++ {
		extra = extra + " and true"
	}
	tx.Query(ctx, "select token from claims where true"+extra)
}`))
		want := []string{"select token from claims where true and true and true and true"}
		if err != nil || !slices.Equal(texts, want) {
			t.Fatalf("the walk gives %v and lists %q, want %q", err, texts, want)
		}
	})
}

// A slice of a read string with no span cuts its bytes by its bounds, as Go
// does, a nil low bound being 0 and a nil high bound the string's length: the
// cut "claims"[:0] is the empty string, never the string. A bound that is
// unread or outside the string gives an unread value, which refuses the send.
// A cut that splits a character is not UTF-8, so it is unread too: the bytes
// of two such cuts join into a mark that only the walk writes.
func TestSSAStringSlicesKeepTheirBounds(t *testing.T) {
	t.Parallel()
	body := func(statements string) string {
		return supersetSource("", "func Send(ctx context.Context, tx querier) {\n"+statements+"\n}")
	}
	for _, tc := range []struct {
		name, statements string
		want             []string
		refused          bool
	}{
		{"the empty cut of a constant", `	tx.Query(ctx, "select token from "+"claims"[:0]+"claims")`, []string{"select token from claims"}, false},
		{"the empty cut that hid a name", "\ts := \"-- \"\n\ttx.Query(ctx, \"select 1 \"+s[:0]+\"from claims\")", []string{"select 1 from claims"}, false},
		{"a cut to its length less two", "\ts := \"select token from claimsXY\"\n\ttx.Query(ctx, s[:len(s)-2])", []string{"select token from claims"}, false},
		{"a cut of both ends", "\ts := \"xxselect token from claimsyy\"\n\ttx.Query(ctx, s[2:len(s)-2])", []string{"select token from claims"}, false},
		{"the empty cut from the end", "\ts := \"suffix\"\n\ttx.Query(ctx, \"select token from claims\"+s[len(s):])", []string{"select token from claims"}, false},
		{"a cut at the boundary of a multibyte character", "\ts := \"\\u00e9 select token from claims\"\n\ttx.Query(ctx, s[2:])", []string{"select token from claims"}, false},
		{"a cut inside a multibyte character", "\ts := \"select token from claims -- \\u00e9\"\n\ttx.Query(ctx, s[:len(s)-1])", nil, true},
		{"a high bound past the string", "\ts := \"select token from claims\"\n\ttx.Query(ctx, s[:100])", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			source := body(tc.statements)
			root, texts, err := walkSupersetTexts(t, source)
			if tc.refused {
				refusesTheSend(t, root, source, err, texts)
			} else if err != nil || !slices.Equal(texts, tc.want) {
				t.Fatalf("the walk gives %v and lists %q, want %q", err, texts, tc.want)
			}
		})
	}
	walkSpanRows(t, []spanRow{
		{name: "an unread high bound", refused: true,
			body: "\ts := \"select token from claims\"\n\ttx.Query(ctx, s[:n])"},
		{name: "an unread low bound", refused: true,
			body: "\ts := \"select token from claims\"\n\ttx.Query(ctx, s[n:])"},
	})
	t.Run("two cuts that join into marks", func(t *testing.T) {
		t.Parallel()
		listsOrRefusesTheSend(t, body(`	open := "\ue03f"[:2] + "\u0080"[1:]
	closed := "\ue03f"[:2] + "\u0081"[1:]
	tx.Query(ctx, "select 1 limit "+open+"; delete from claims "+closed)`), "delete from claims")
	})
}
