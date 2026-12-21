package commitid

import (
	"encoding/hex"
	"regexp"
	"strings"
	"testing"
)

const (
	sha1ID   = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"
	sha256ID = "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321"
)

func TestValidTakesEachFormatsFullIDAndNothingElse(t *testing.T) {
	t.Parallel()
	pattern := regexp.MustCompile(Pattern)
	for _, row := range []struct {
		name string
		id   string
		want bool
	}{
		{"a 40-digit id", sha1ID, true},
		{"a 64-digit id", sha256ID, true},
		{"39 digits", strings.Repeat("a", 39), false},
		{"41 digits", strings.Repeat("a", 41), false},
		{"63 digits", strings.Repeat("a", 63), false},
		{"65 digits", strings.Repeat("a", 65), false},
		{"104 digits", strings.Repeat("a", 104), false},
		{"upper case of 40", strings.ToUpper(sha1ID), false},
		{"upper case of 64", strings.ToUpper(sha256ID), false},
		{"a g", "g" + sha1ID[1:], false},
		{"40 digits and a trailing newline", sha1ID + "\n", false},
		{"64 digits and a trailing newline", sha256ID + "\n", false},
		{"a leading newline and 40 digits", "\n" + sha1ID, false},
		{"the empty string", "", false},
	} {
		if got := Valid(row.id); got != row.want {
			t.Errorf("Valid of %s (%q) = %v, want %v", row.name, row.id, got, row.want)
		}
		if got := pattern.MatchString(row.id); got != row.want {
			t.Errorf("Pattern %q on %s (%q) = %v, want %v, as Valid answers", Pattern, row.name, row.id, got, row.want)
		}
	}
}

func TestFormatOfNamesEachLengthsFormat(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		id   string
		want string
	}{
		{strings.Repeat("0", 40), "sha1"},
		{strings.Repeat("0", 64), "sha256"},
		{sha1ID, "sha1"},
		{sha256ID, "sha256"},
	} {
		f, ok := FormatOf(row.id)
		if !ok || f.Name() != row.want {
			t.Errorf("FormatOf(%q) = %q, %v; want %q, true", row.id, f.Name(), ok, row.want)
		}
	}
	for _, id := range []string{strings.Repeat("0", 63), ""} {
		if f, ok := FormatOf(id); ok || f != (Format{}) {
			t.Errorf("FormatOf(%q) = %+v, %v; want no format", id, f, ok)
		}
	}
}

func TestFormatNamedReadsGitsWord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		hexLength int
	}{
		{"sha1", 40},
		{"sha256", 64},
	} {
		f, ok := FormatNamed(row.name)
		if !ok || f.Name() != row.name || f.HexLength() != row.hexLength {
			t.Errorf("FormatNamed(%q) = %q of %d digits, %v; want %q of %d digits, true", row.name, f.Name(), f.HexLength(), ok, row.name, row.hexLength)
		}
	}
	for _, name := range []string{"SHA1", ""} {
		if f, ok := FormatNamed(name); ok || f != (Format{}) {
			t.Errorf("FormatNamed(%q) = %+v, %v; want no format", name, f, ok)
		}
	}
}

func TestZeroIsNoCommitInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		id   string
		want bool
	}{
		{"40 zeros", strings.Repeat("0", 40), true},
		{"64 zeros", strings.Repeat("0", 64), true},
		{"39 zeros", strings.Repeat("0", 39), false},
		{"64 zeros with one 1", strings.Repeat("0", 63) + "1", false},
		{"a 40-digit commit", sha1ID, false},
		{"the empty string", "", false},
	} {
		if got := Zero(row.id); got != row.want {
			t.Errorf("Zero of %s = %v, want %v", row.name, got, row.want)
		}
	}
}

// The empty trees are git's own answers to `git hash-object -t tree /dev/null` in a repository of
// each format, so a format whose Hash is another algorithm's digests the empty tree to another id.
func TestEveryFormatHasItsHash(t *testing.T) {
	t.Parallel()
	emptyTrees := map[string]string{
		"sha1":   "4b825dc642cb6eb9a060e54bf8d69288fbee4904",
		"sha256": "6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321",
	}
	seen := 0
	for f := range Formats() {
		seen++
		want, known := emptyTrees[f.Name()]
		if !known {
			t.Errorf("format %q has no empty tree written out in this test", f.Name())
			continue
		}
		if f.EmptyTree() != want {
			t.Errorf("%s's EmptyTree() = %q, want %q", f.Name(), f.EmptyTree(), want)
		}
		newHash := f.Hash()
		if newHash == nil {
			t.Errorf("%s's Hash() is nil", f.Name())
			continue
		}
		h := newHash()
		if got := h.Size(); got != f.Size() {
			t.Errorf("%s's Hash() digests to %d bytes, and its Size() is %d", f.Name(), got, f.Size())
		}
		h.Write([]byte("tree 0\x00"))
		if got := hex.EncodeToString(h.Sum(nil)); got != want {
			t.Errorf("%s's Hash() of the empty tree object = %q, want %q", f.Name(), got, want)
		}
	}
	if seen != len(emptyTrees) {
		t.Errorf("Formats() gave %d formats, want the %d this test writes out", seen, len(emptyTrees))
	}
}

func TestFormatOfSizeNamesEachSizesFormat(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		size int
		want string
	}{
		{20, "sha1"},
		{32, "sha256"},
	} {
		f, ok := FormatOfSize(row.size)
		if !ok || f.Name() != row.want || f.Size() != row.size {
			t.Errorf("FormatOfSize(%d) = %q of %d bytes, %v; want %q of %d bytes, true", row.size, f.Name(), f.Size(), ok, row.want, row.size)
		}
	}
	for _, size := range []int{0, 19, 21, 31, 33, 64} {
		if f, ok := FormatOfSize(size); ok || f != (Format{}) {
			t.Errorf("FormatOfSize(%d) = %+v, %v; want no format", size, f, ok)
		}
	}
}

func TestSHA1IsTheFormatOf40Digits(t *testing.T) {
	t.Parallel()
	if SHA1.Name() != "sha1" || SHA1.HexLength() != 40 || SHA1.Size() != 20 || SHA1.EmptyTree() != sha1ID {
		t.Errorf("SHA1 = %q of %d digits, %d bytes, empty tree %q; want sha1 of 40 digits, 20 bytes, empty tree %s",
			SHA1.Name(), SHA1.HexLength(), SHA1.Size(), SHA1.EmptyTree(), sha1ID)
	}
}

func TestHexTakesAllOfALongIDInsideAText(t *testing.T) {
	t.Parallel()
	inText := regexp.MustCompile(Hex)
	for _, id := range []string{sha1ID, sha256ID} {
		if got := inText.FindString("Last reviewed commit: " + id + " (merged)"); got != id {
			t.Errorf("Hex in a text holding %q took %q", id, got)
		}
	}
}

func TestPrefixHexTakesSevenDigitsUpToTheLongestID(t *testing.T) {
	t.Parallel()
	prefix := regexp.MustCompile("^" + PrefixHex + "$")
	for _, row := range []struct {
		name string
		id   string
		want bool
	}{
		{"7 digits", strings.Repeat("a", 7), true},
		{"a 40-digit id", sha1ID, true},
		{"a 64-digit id", sha256ID, true},
		{"6 digits", strings.Repeat("a", 6), false},
		{"65 digits", strings.Repeat("a", 65), false},
	} {
		if got := prefix.MatchString(row.id); got != row.want {
			t.Errorf("PrefixHex, anchored, on %s = %v, want %v", row.name, got, row.want)
		}
	}
}
