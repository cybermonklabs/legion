package main

import "testing"

func TestLeanRecordUpdate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		raw        bool
		count      uint32
	}{
		{"callback field update", "{ draft with fn := run }", true, 0},
		{"plain structure instance stays readable", "{ info := facts, fn := run }", false, 0},
		{"callback field followed by a projection", "{ draft with fn := run, info := item.fn }", true, 0},
		{"dotted field with trivia before assignment", "{ draft with detail.fn /- callback -/ := run }", true, 0},
		{"later callback field", "{ draft with info := facts, fn := run }", true, 0},
		{"callback field separated by layout", "{ draft with\n    info := facts\n    fn := run }", true, 0},
		{"parser callback value", "Lean.Parser.Parser.fn", true, 0},
		{"shorthand callback field", "{ draft with fn }", true, 0},
		{"shorthand callback field followed by another field", "{ draft with fn, info := facts }", true, 0},
		{"callback field assigned a hole", "{ draft with fn := _ }", true, 0},
		{"field value projection", "{ draft with cell := item.fn }", false, 0},
		{"field condition projection", "{ draft with cell := if item.fn = target then left else right }", false, 0},
		{"nested record value projection", "{ draft with cell := { piece with item := source.fn } }", false, 0},
		{"outer callback field after nested record", "{ draft with cell := { item := source.fn }, fn := run }", true, 0},
		{"local binding in field value", "{ draft with cell := let fn := run; fn }", false, 0},
		{"aligned named argument in field value", "{ draft with\n    cell := run (\n    fn := action) }", false, 0},
		{"placeholder in field value", "{ draft with cell := (sorry : Nat) }", false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := readLean([]byte("import Lean\ndef exampleRecord := "+row.body+"\n"), nil)
			if got.raw != row.raw || got.rewrites || got.certain != !row.raw {
				t.Errorf("raw = %t, rewrites = %t, certain = %t, want %t, false, %t", got.raw, got.rewrites, got.certain, row.raw, !row.raw)
			}
			if got.count != row.count || len(got.declarations) != 1 || got.declarations[0].Count != row.count {
				t.Errorf("count = %d, declarations = %+v, want one declaration with count %d", got.count, got.declarations, row.count)
			}
			if row.count > 0 {
				t.Logf("file and declaration count = %d", got.count)
			}
		})
	}
}
