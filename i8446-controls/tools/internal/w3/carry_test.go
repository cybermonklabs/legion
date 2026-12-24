package w3

import "testing"

func TestALineMapsAcrossTheHunksBeforeItAndNotThroughOneThatChangesIt(t *testing.T) {
	diff := "diff --git a/f b/f\n--- a/f\n+++ b/f\n@@ -3,2 +2,0 @@\n-x\n-y\n@@ -10,0 +9,3 @@\n+a\n+b\n+c\n@@ -12 +14 @@\n-p\n+q\n"
	for _, c := range []struct {
		old, want int
		ok        bool
	}{
		{2, 2, true}, {3, 0, false}, {4, 0, false}, {5, 3, true}, {10, 8, true}, {11, 12, true}, {12, 0, false}, {13, 14, true},
	} {
		got, ok := mapLine(diff, c.old)
		if ok != c.ok || got != c.want {
			t.Errorf("mapLine(%d) = %d, %v; want %d, %v", c.old, got, ok, c.want, c.ok)
		}
	}
}

func TestTwoFilesThatDifferOnlyInCommentsHoldTheSameTokens(t *testing.T) {
	a := []byte("package p\n\n// F is doc.\nfunc F() int {\n\tx := 1 // trailing\n\ttype s struct {\n\t\tlong int // why\n\t\tb    int\n\t}\n\treturn x\n}\n")
	b := []byte("package p\n\nfunc F() int {\n\tx := 1\n\ttype s struct {\n\t\tlong int\n\t\tb int\n\t}\n\treturn x\n}\n")
	if !SameTokens(a, b) {
		t.Error("files that differ only in comments and alignment hold different tokens")
	}
	c := []byte("package p\n\nfunc F() int {\n\tx := 2\n\ttype s struct {\n\t\tlong int\n\t\tb int\n\t}\n\treturn x\n}\n")
	if SameTokens(b, c) {
		t.Error("files whose code differs hold the same tokens")
	}
}
