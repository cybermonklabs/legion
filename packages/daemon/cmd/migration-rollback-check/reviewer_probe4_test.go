//go:build cgo

package main

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// TestReviewer19552Probe4 runs check with no record on one new migration per case, where the previous
// commit holds the store migration below, at the head 8d2a5dab of cybermonklabs/legion#19552. It
// probes how previousNames ties an index to its table. Predictions written by the reviewer
// 2027-01-01T06:58Z, before any run:
//
//	pass        check returns no error
//	R:<KIND>    check refuses and the statement's own finding "<KIND> sha256:<sum of its text>" follows it
//	U           check refuses with no such finding for the statement
//
// also, when set, must appear in the error. The last line always fails on purpose, so that bazel prints
// the whole table.
func TestReviewer19552Probe4(t *testing.T) {
	const dir = daemon + "/internal/store/migrations/"
	const previous = "create schema side;\n" +
		"create table k1 (id integer);\n" +
		"create index k1_idx on k1 (id);\n" +
		"drop table public.k1;\n" +
		"create table public.k2 (id integer);\n" +
		"create index k2_idx on public.k2 (id);\n" +
		"drop table k2;\n" +
		"create materialized view mv1 as select 1 as id;\n" +
		"create index mv1_idx on mv1 (id);\n" +
		"drop materialized view mv1;\n" +
		"create temp table tt (id integer);\n" +
		"create index tt_idx on tt (id);\n" +
		"create temp table tt2 (id integer);\n" +
		"create index tt2_idx on tt2 (id);\n" +
		"drop table tt2;\n" +
		"create table dc (id integer, x integer);\n" +
		"create index dc_x on dc (x);\n" +
		"alter table dc drop column x;\n" +
		"create table m1 (id integer);\n" +
		"create index m1_idx on m1 (id);\n" +
		"create table m2 (id integer);\n" +
		"create index m2_idx on m2 (id);\n" +
		"drop table m1, m2;\n" +
		"create table n1 (id integer);\n" +
		"create index n_idx on n1 (id);\n" +
		"create table n2 (id integer);\n" +
		"create index if not exists n_idx on n2 (id);\n" +
		"drop table n2;\n" +
		"create table o1 (id integer);\n" +
		"create index o_idx on o1 (id);\n" +
		"create table o2 (id integer);\n" +
		"create index if not exists o_idx on o2 (id);\n" +
		"drop table o1;\n" +
		"create table rt (id integer);\n" +
		"create index rt_idx on rt (id);\n" +
		"alter table rt set schema side;\n" +
		"alter table side.rt rename to rt2;\n" +
		"alter table side.rt2 set schema public;\n" +
		"create table ir (id integer);\n" +
		"create index ir_a on ir (id);\n" +
		"alter index ir_a rename to ir_b;\n" +
		"drop table ir;\n" +
		"create table it (id integer);\n" +
		"create index it_a on it (id);\n" +
		"alter table it_a rename to it_b;\n" +
		"drop table it;\n" +
		"create table twin (id integer);\n" +
		"create index twin_pub on twin (id);\n" +
		"create table side.twin (id integer);\n" +
		"create index twin_side on side.twin (id);\n" +
		"drop table side.twin;\n" +
		"create table twin2 (id integer);\n" +
		"create index twin2_pub on twin2 (id);\n" +
		"create table side.twin2 (id integer);\n" +
		"create index twin2_side on side.twin2 (id);\n" +
		"drop table twin2;\n" +
		"create table host (id integer);\n" +
		"create index gone2 on host (id);\n" +
		"drop index public.gone2;\n" +
		"create table ow (id integer);\n" +
		"create sequence ow_seq owned by ow.id;\n" +
		"drop table ow;\n" +
		"create materialized view mv2 as select 1 as id;\n" +
		"create index mv2_idx on mv2 (id);\n" +
		"alter materialized view mv2 set schema side;\n" +
		"create table keep (id integer);\n" +
		"create index keep_idx on keep (id);\n" +
		"alter table keep rename to keep2;\n" +
		"alter table keep2 rename to keep3;\n"
	standard := map[string]string{dir + "20260101000000_previous.up.sql": previous}
	type probe struct{ name, sql, want, also string }
	matched, mismatched := 0, 0
	for _, tc := range []probe{
		{"control: index of a table dropped as public.name", "create table k1_idx (id integer);", "pass", ""},
		{"control: index of a table made as public.name, dropped with no schema", "create table k2_idx (id integer);", "pass", ""},
		{"control: index of a dropped materialized view", "create table mv1_idx (id integer);", "pass", ""},
		{"over-refusal: index on a temporary table named with no schema", "create table tt_idx (id integer);", "R:CREATE", takesName("tt_idx")},
		{"control: index of a temporary table that was dropped", "create table tt2_idx (id integer);", "pass", ""},
		{"over-refusal: index that DROP COLUMN removed", "create table dc_x (id integer);", "R:CREATE", takesName("dc_x")},
		{"control: index of the first of two dropped tables", "create table m1_idx (id integer);", "pass", ""},
		{"control: index of the second of two dropped tables", "create table m2_idx (id integer);", "pass", ""},
		{"index kept by its first table after IF NOT EXISTS on another, whose drop keeps it", "create table n_idx (id integer);", "R:CREATE", takesName("n_idx")},
		{"control: index of its first table, dropped after IF NOT EXISTS on another", "create table o_idx (id integer);", "pass", ""},
		{"index back in public after a move, a rename and a move back", "create table rt_idx (id integer);", "R:CREATE", takesName("rt_idx")},
		{"control: renamed index of a dropped table (new name)", "create table ir_b (id integer);", "pass", ""},
		{"control: renamed index of a dropped table (old name)", "create table ir_a (id integer);", "pass", ""},
		{"control: index renamed by ALTER TABLE, table dropped", "create table it_b (id integer);", "pass", ""},
		{"index of the public twin when the side twin is dropped", "create table twin_pub (id integer);", "R:CREATE", takesName("twin_pub")},
		{"control: index of the side twin", "create table twin_side (id integer);", "pass", ""},
		{"control: index of the dropped public twin", "create table twin2_pub (id integer);", "pass", ""},
		{"control: index of the kept side twin", "create table twin2_side (id integer);", "pass", ""},
		{"control: index dropped as public.name", "create table gone2 (id integer);", "pass", ""},
		{"over-refusal: sequence OWNED BY a dropped table", "create table ow_seq (id integer);", "R:CREATE", takesName("ow_seq")},
		{"control: index of a materialized view moved out of public", "create table mv2_idx (id integer);", "pass", ""},
		{"index of a table renamed twice", "create table keep_idx (id integer);", "R:CREATE", takesName("keep_idx")},
		{"table renamed twice", "create table keep3 (id integer);", "R:CREATE", takesName("keep3")},
		{"control: a table's middle name", "create table keep2 (id integer);", "pass", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := maps.Clone(claimsReader)
			maps.Copy(before, standard)
			gitRepository(t, before, map[string]string{recordedProbe: tc.sql + "\n"})
			useRecords(t)
			var out strings.Builder
			err := check(&out, "HEAD~1", "HEAD", false)
			got, text := "pass", ""
			if err != nil {
				text = err.Error()
				got = "U"
				own := regexp.MustCompile(regexp.QuoteMeta(tc.sql) + `\nrecord finding: ([A-Z ]+) sha256:` + fileSum(tc.sql))
				if m := own.FindStringSubmatch(text); m != nil {
					got = "R:" + m[1]
				}
			}
			verdict := "MATCH"
			if got != tc.want || (tc.also != "" && !strings.Contains(text, tc.also)) {
				verdict = "MISMATCH"
				mismatched++
			} else {
				matched++
			}
			if len(text) > 500 {
				text = text[:500] + "..."
			}
			t.Logf("PROBE side=%s %s | %s | want=%s got=%s | sql=%q | err=%q", probeSide, verdict, tc.name, tc.want, got, tc.sql, text)
		})
	}
	t.Run("names of the shipped migrations", func(t *testing.T) {
		all, err := migrations.All()
		if err != nil {
			t.Fatal(err)
		}
		files := map[string]string{}
		for _, m := range all {
			files[dir+m.Name] = m.SQL
		}
		start := time.Now()
		names, err := previousNames(files)
		took := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		sorted := slices.Sorted(maps.Keys(names))
		t.Logf("PROBE NAMES side=%s files=%d names=%d took=%s list=%s", probeSide, len(files), len(sorted), took, strings.Join(sorted, ","))
	})
	t.Errorf("PROBE SUMMARY side=%s matched=%d mismatched=%d (this line fails on purpose so that bazel prints the log)", probeSide, matched, mismatched)
}
