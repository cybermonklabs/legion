//go:build testhooks

package pgmigrate

import (
	"strings"
	"testing"
)

// If this test fails because it is brittle, delete it.
func TestOperatorRunLexingIsLinear(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		piece    string
		multiple int
	}{
		{"+-", 16},
		{"/*+*/", 8},
		{"+/**/", 8},
	} {
		text := strings.Repeat(c.piece, 64<<10/len(c.piece))
		scanned := lexingWork(text)
		t.Logf("%q: %d bytes read over %d bytes of text, %.2f times its length",
			c.piece, scanned, len(text), float64(scanned)/float64(len(text)))
		if scanned > c.multiple*len(text) {
			t.Errorf("%q: this reading examined %d bytes over a text of %d, %.1f times its length and past the %d it needs: a run is being read more than once",
				c.piece, scanned, len(text), float64(scanned)/float64(len(text)), c.multiple)
		}
	}
}

func lexingWork(text string) int {
	scanned := 0
	hooks := &lexHooks{opCharRead: func() { scanned++ }}
	hooks.opRunScanned = func(run opRun, slash, dash int) {
		at := run.from
		if slash >= 0 {
			scanned += slash + 2
		} else {
			scanned += run.to - at
		}
		dashEnd := run.to
		if slash >= 0 {
			dashEnd = at + slash
		}
		if dash >= 0 {
			scanned += dash + 2
		} else {
			scanned += dashEnd - at
		}
		scanned += run.stop - run.plus
		switch {
		case run.qualify >= 0:
			scanned += run.stop - 1 - run.qualify
		case run.stop-1 > at:
			scanned += run.stop - 1 - at
		}
	}
	redactedQueryWith(text, hooks)
	return scanned
}

func redactedQueryWith(text string, hooks *lexHooks) string {
	return redactReadings(text, readingWith(text, true, hooks), readingWith(text, false, hooks))
}

func readingWith(text string, standardConformingStrings bool, hooks *lexHooks) reading {
	var r reading
	l := lexer{text: text, standardConformingStrings: standardConformingStrings, emit: func(token sqlToken) {
		r.tokens = append(r.tokens, token)
	}, failAt: -1, hooks: *hooks}
	r.failure = l.lex()
	return r
}
