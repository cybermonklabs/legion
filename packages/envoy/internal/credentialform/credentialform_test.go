package credentialform_test

import (
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/credentialform/credentialformtest"
)

func TestACredentialOfEachFormIsMaskedWhole(t *testing.T) {
	t.Parallel()
	for _, planted := range credentialformtest.Planteds(t) {
		for _, around := range []struct{ before, after string }{
			{"", ""}, {"before ", " after"}, {`{"token":"`, `"}`}, {"Bearer ", ", then more"}, {"é", "é"}, {"line\n", "\nline"},
		} {
			got, held := credentialform.Mask(around.before + planted.Text + around.after)
			if want := around.before + credentialform.Mark + around.after; got != want || !held {
				t.Errorf("Mask of %s between %q and %q = %q, %t; want %q, true", planted.Name, around.before, around.after, got, held, want)
			}
		}
	}
}

func TestTwoCredentialsWithNothingBetweenThemLeaveNoTail(t *testing.T) {
	t.Parallel()
	planteds := credentialformtest.Planteds(t)
	for _, first := range planteds {
		for _, second := range planteds {
			if got, _ := credentialform.Mask("a " + first.Text + second.Text + " z"); got != "a "+credentialform.Mark+" z" {
				t.Errorf("Mask of %s and then %s = %q; want one mark", first.Name, second.Name, got)
			}
		}
	}
}

func TestTextThatHoldsNoCredentialIsKept(t *testing.T) {
	t.Parallel()
	for _, text := range credentialformtest.Ordinary {
		if got, held := credentialform.Mask(text); got != text || held {
			t.Errorf("Mask(%q) = %q, %t; want it as it is, false", text, got, held)
		}
	}
}

// Spans skips bytes of a credential that it has found; this holds it to a search from every byte.
func TestSpansCoverWhatASearchFromEachByteFinds(t *testing.T) {
	t.Parallel()
	pieces := []string{
		"-----BEGIN PRIVATE KEY-----", "-----BEGIN RSA PRIVATE KEY-----", "-----END PRIVATE KEY-----", "BEGIN PRIVATE KEY-----", "END PRIVATE KEY-----", "-----",
		"eyJ", "eyJhbGciOiJFUzI1NiJ9", ".", ".", strings.Repeat("s", 43), "ghp_", "ghs_", "gh", "_", strings.Repeat("A", 36), strings.Repeat("A", 16),
		"github_pat_", "AKIA", "ASIA", "ya29.", "xoxd-", "xoxb-", "tskey-", "sk-ant-", "dsp_", "a", "Z", "%2B", " ", "\n", "é",
	}
	random := rand.New(rand.NewPCG(7, 350))
	held := 0
	for range 20000 {
		var text strings.Builder
		for range 1 + random.IntN(14) {
			text.WriteString(pieces[random.IntN(len(pieces))])
		}
		got := coverage(text.String(), credentialform.Spans(text.String()))
		if want := coverage(text.String(), fromEachByte(text.String())); got != want {
			t.Fatalf("Spans of %q cover\n%s, and a search from each byte\n%s", text.String(), got, want)
		}
		if strings.Contains(got, "x") {
			held++
		}
	}
	if held < 1000 {
		t.Errorf("%d of the texts held a credential, too few to test anything", held)
	}
}

func fromEachByte(text string) []credentialform.Span {
	var spans []credentialform.Span
	for _, form := range credentialform.Forms {
		for at := 0; at < len(text); {
			found := form.Whole.FindStringIndex(text[at:])
			if found == nil {
				break
			}
			spans = append(spans, credentialform.Span{From: at + found[0], To: at + found[1]})
			at += found[0] + 1
		}
	}
	return spans
}

func coverage(text string, spans []credentialform.Span) string {
	covered := []byte(strings.Repeat(".", len(text)))
	for _, span := range spans {
		for i := span.From; i < span.To; i++ {
			covered[i] = 'x'
		}
	}
	return string(covered)
}

// A search of each of these from every byte would read some 10^11 bytes, and a line of a log can be
// this long, so a cost that is square in the text's length shows as this test not ending.
func TestALongTextOfOneRepeatedOpeningIsMaskedInItsOwnLength(t *testing.T) {
	t.Parallel()
	for _, text := range []string{
		strings.Repeat("xoxb-", 1<<17),
		strings.Repeat("sk-ant-", 1<<16),
		strings.Repeat("-----BEGIN PRIVATE KEY-----", 1<<14),
		strings.Repeat("eyJ", 1<<17) + ".a." + strings.Repeat("s", 43),
	} {
		if got, _ := credentialform.Mask(text); got != credentialform.Mark {
			t.Errorf("Mask of %d bytes that open with %q left %d bytes; want one mark", len(text), text[:3], len(got))
		}
	}
}

func TestACutTextHoldsNoPartOfACredential(t *testing.T) {
	t.Parallel()
	const limit = 64
	for _, planted := range credentialformtest.Planteds(t) {
		opening := planted.Text[:4]
		for before := range limit + 1 {
			text := strings.Repeat("a", before) + " " + planted.Text + " " + strings.Repeat("b", limit)
			kept, cut := credentialform.MaskCut(text, limit)
			if strings.Contains(kept, opening) || strings.Contains(kept, "Secret") || len(kept) != limit || !cut {
				t.Fatalf("MaskCut of %s behind %d bytes = %q, %t; want %d bytes with no part of it, true", planted.Name, before, kept, cut, limit)
			}
		}
	}
}

func TestATextThatWasCutBeforeHoldsNoPartOfACredential(t *testing.T) {
	t.Parallel()
	for _, planted := range credentialformtest.Planteds(t) {
		for left := len(planted.Text) - 1; left >= 4; left-- {
			stored := "a " + planted.Text[:left]
			kept := credentialform.MaskCutAgain(stored, len(stored)+len(credentialform.Mark))
			if strings.Contains(kept, "No") || strings.Contains(kept, "NO") || strings.Contains(kept, "eyJ") {
				t.Fatalf("MaskCutAgain of the first %d bytes of %s = %q, want no part of the credential", left, planted.Name, kept)
			}
		}
		encoded := base64.StdEncoding.EncodeToString([]byte(planted.Text + "!!"))
		if kept := credentialform.MaskCutAgain(encoded[:len(encoded)/2], 1<<10); kept != "" {
			t.Errorf("MaskCutAgain of the first half of the base64 of %s = %q, want nothing", planted.Name, kept)
		}
	}
	for _, ordinary := range credentialformtest.Ordinary {
		text := ordinary + " and more"
		if kept := credentialform.MaskCutAgain(text, 1<<10); kept != text {
			t.Errorf("MaskCutAgain of %q = %q, want it whole", text, kept)
		}
	}
}

func TestACutTextIsReadToItsBoundAlone(t *testing.T) {
	t.Parallel()
	const reads = 16 << 10
	token := "sk-ant-" + strings.Repeat("a", 15000)
	kept, cut := credentialform.MaskCut(token+" "+strings.Repeat("b", 1<<20), 1<<20)
	if want := credentialform.Mark + " " + strings.Repeat("b", reads-len(token)-1); kept != want || !cut {
		t.Errorf("MaskCut of 1 MiB behind a token of %d bytes keeps %d bytes, cut %t; want the mark and the %d bytes up to 16 KiB, true", len(token), len(kept), cut, len(want)-len(credentialform.Mark))
	}
	for _, planted := range credentialformtest.Planteds(t) {
		for read := range len(planted.Text) + 1 {
			before := strings.Repeat("a", reads-read-1) + " "
			kept, _ := credentialform.MaskCut(before+planted.Text+" "+strings.Repeat("b", 100), 1<<20)
			rest, ok := strings.CutPrefix(kept, before)
			if !ok || strings.Contains(rest, "No") || strings.Contains(rest, "NO") || strings.Contains(rest, "eyJ") {
				t.Fatalf("MaskCut reads %d bytes of %s and keeps %q of it", read, planted.Name, rest)
			}
		}
	}
}

func TestACutTextThatIsTheBase64OfACredentialKeepsNothing(t *testing.T) {
	t.Parallel()
	const limit = 256
	rest := strings.Repeat("b", 1<<16)
	for _, planted := range credentialformtest.Planteds(t) {
		encoded := base64.StdEncoding.EncodeToString([]byte("before " + planted.Text + " " + rest))
		wrapped := strings.Join(slices.Collect(func(yield func(string) bool) {
			for line := range slices.Chunk([]byte(encoded), 76) {
				if !yield(string(line)) {
					return
				}
			}
		}), "\r\n")
		for name, text := range map[string]string{"in one line": encoded, "in lines of 76": wrapped, "of 16 KiB and less": encoded[:4*limit], "of 16 KiB and less in lines of 76": wrapped[:4*limit+2]} {
			if kept, cut := credentialform.MaskCut(text, limit); kept != "" || !cut {
				t.Errorf("MaskCut of the base64 of %s, %s, = %q, %t; want nothing, true", planted.Name, name, kept, cut)
			}
		}
	}
	for _, planted := range credentialformtest.Planteds(t) {
		hidden := planted.Text + strings.Repeat("!", 3+(3-len(planted.Text)%3)%3)
		for _, form := range []string{"AKIA", "ASIA"} {
			for _, size := range []int{limit - 4, limit, limit + 4, 4 * limit, 16 << 10, 1 << 16} {
				text := base64.StdEncoding.EncodeToString([]byte(hidden)) + form
				text += strings.Repeat("Z", max(16, size-len(text)))
				if kept, _ := credentialform.MaskCut(text, limit); kept != "" {
					t.Errorf("MaskCut of the base64 of %s with %s behind it, %d bytes in all, = %q; want nothing", planted.Name, form, len(text), kept)
				}
			}
		}
	}
	ordinary := base64.StdEncoding.EncodeToString([]byte("no credential " + rest))
	if kept, cut := credentialform.MaskCut(ordinary, limit); kept != ordinary[:limit] || !cut {
		t.Errorf("MaskCut of base64 that holds no credential = %q, %t; want its first %d bytes, true", kept, cut, limit)
	}
}

func TestABoundTextNamesItsLengthOnlyWhereItIsCut(t *testing.T) {
	t.Parallel()
	const limit = 64
	key := credentialformtest.Named(t, "a PEM private key").Text
	for _, row := range []struct{ text, want string }{
		{strings.Repeat("a", limit), strings.Repeat("a", limit)},
		{strings.Repeat("a", limit+1), strings.Repeat("a", limit) + "… (65 bytes)"},
		{key, credentialform.Mark},
		{key + strings.Repeat("a", limit), credentialform.Mark + strings.Repeat("a", limit-len(credentialform.Mark)) + fmt.Sprintf("… (%d bytes)", len(key)+limit)},
	} {
		if got := credentialform.MaskBound(row.text, limit); got != row.want {
			t.Errorf("MaskBound of %d bytes = %q, want %q", len(row.text), got, row.want)
		}
	}
}

func TestADottedNameThatEndsAtTheCutIsKept(t *testing.T) {
	t.Parallel()
	const reads = 16 << 10
	name := " .publicKeyJwk.kty.value"
	read := strings.Repeat("a", reads-len(name)) + name
	if kept, cut := credentialform.MaskCut(read+strings.Repeat("b", 100), 1<<20); kept != read || !cut {
		t.Errorf("MaskCut of a text whose first 16 KiB end with a dotted name ends with %q, %t; want %q, true", kept[len(kept)-min(len(kept), 40):], cut, name)
	}
}

func TestACutTextEndsAtACharacter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		text, kept string
		cut        bool
	}{
		{"", "", false},
		{"12345678", "12345678", false},
		{"123456789", "12345678", true},
		{"1234567é", "1234567", true},
		{"123456é9", "123456é", true},
		{"\xff\xfe345678", "\xff\xfe345678", false},
		{strings.Repeat("\x80", 1<<20), "", true},
		{strings.Repeat("é", 1<<20), "éééé", true},
	} {
		kept, cut := credentialform.MaskCut(row.text, 8)
		if kept != row.kept || cut != row.cut {
			t.Errorf("MaskCut of %d bytes = %q, %t; want %q, %t", len(row.text), kept, cut, row.kept, row.cut)
		}
	}
	short := "a " + credentialformtest.Planteds(t)[0].Text
	if kept, cut := credentialform.MaskCut(short, 16); kept != "a "+credentialform.Mark || cut {
		t.Errorf("MaskCut of a text that fits once it is masked = %q, %t; want the whole of it, false", kept, cut)
	}
}

// Not parallel: it reads the heap of the whole process.
func TestACutTextKeepsNoOtherTextInMemory(t *testing.T) {
	text := strings.Repeat("a", 1<<20)
	kept := make([]string, 1000)
	held := func() int64 {
		runtime.GC()
		var heap runtime.MemStats
		runtime.ReadMemStats(&heap)
		return int64(heap.HeapAlloc)
	}
	before := held()
	for i := range kept {
		kept[i], _ = credentialform.MaskCut(text, 256)
	}
	if grown := held() - before; grown > 1<<20 {
		t.Errorf("%d texts cut to 256 bytes hold %d bytes of memory", len(kept), grown)
	}
	runtime.KeepAlive(kept)
}
