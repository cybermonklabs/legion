package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func newBoundedControls(t *testing.T) *controls {
	t.Helper()
	k, _ := testChecker(t)
	base := migrationSet(map[string]string{"1_bounded.up.sql": `
		create table parent (id bigint primary key, note text);
		create table child (id bigint primary key, parent_id bigint, note text);
		create table third (id bigint primary key, parent_id bigint, note text);
		create table existing_fk_child (
			id bigint primary key,
			parent_id bigint,
			note text,
			constraint existing_fk_child_parent_fk foreign key (parent_id) references parent (id)
		);
		create table unvalidated (id bigint primary key, val integer);
		alter table unvalidated add constraint unvalidated_positive check (val > 0) not valid;
		create table document_blocks (id bigint primary key, body text);
		create index child_note on child (note);
		insert into parent (id) select generate_series(1, 100);
		insert into child (id, parent_id) select g, g from generate_series(1, 100) g;
		insert into third (id, parent_id) select g, g from generate_series(1, 100) g;
		insert into existing_fk_child (id, parent_id) select g, g from generate_series(1, 100) g;
		insert into unvalidated (id, val) select g, g from generate_series(1, 100) g;
	`})
	ch := fixtureChange(t, base, map[string]string{"2_unused.up.sql": "select 1;\n"})
	prefixes, err := k.buildPrefixes(judgingContext(t), ch, []int{0})
	if err != nil {
		t.Fatal(err)
	}
	return &controls{checker: k, base: base, snapshot: prefixes[0]}
}

func TestBoundedRuleNativeControls(t *testing.T) {
	c := newBoundedControls(t)
	const (
		boundedLimits = "set local lock_timeout = '250ms';\nset local statement_timeout = '1s';\n"
		shortLock     = "set local lock_timeout = '250ms';\n"
	)
	for _, row := range []struct {
		name, file, sql, want string
		check                 func(*testing.T, report)
	}{
		{
			name: "added_foreign_key_within_bounds",
			sql:  boundedLimits + "alter table child add constraint child_parent_fk foreign key (parent_id) references parent (id) not valid;\n",
			want: passing,
		},
		{
			name: "dropped_foreign_key_within_bounds",
			sql:  boundedLimits + "alter table existing_fk_child drop constraint existing_fk_child_parent_fk;\n",
			want: passing,
		},
		{
			name: "replaced_foreign_key_same_pair",
			sql: boundedLimits + `alter table existing_fk_child drop constraint existing_fk_child_parent_fk;
				alter table existing_fk_child add constraint existing_fk_child_parent_v2 foreign key (parent_id) references parent (id) not valid;`,
			want: passing,
		},
		{
			name: "unchanged_shared_foreign_key",
			sql:  boundedLimits + "lock table existing_fk_child in share row exclusive mode;\nlock table parent in share row exclusive mode;\n",
			want: "FAIL PASS PASS PASS PASS",
		},
		{
			name: "renamed_existing_foreign_key_same_oid",
			sql: boundedLimits + `alter table existing_fk_child rename constraint existing_fk_child_parent_fk to existing_fk_child_parent_renamed;
				lock table parent in share row exclusive mode;`,
			want: "FAIL PASS PASS PASS PASS",
		},
		{
			name: "added_and_dropped_foreign_key_in_one_file",
			sql: boundedLimits + `alter table child add constraint child_parent_tmp foreign key (parent_id) references parent (id) not valid;
				alter table child drop constraint child_parent_tmp;`,
			want: "FAIL PASS PASS PASS PASS",
		},
		{
			name: "third_table_locked_beside_foreign_key_pair",
			sql: boundedLimits + `alter table child add constraint child_parent_fk foreign key (parent_id) references parent (id) not valid;
				lock table third in share mode;`,
			want: "FAIL PASS PASS PASS PASS",
		},
		{
			name: "two_foreign_keys_to_different_tables",
			sql: boundedLimits + `alter table child add constraint child_parent_fk foreign key (parent_id) references parent (id) not valid;
				alter table third add constraint third_parent_fk foreign key (parent_id) references parent (id) not valid;`,
			want: "FAIL PASS PASS PASS PASS",
		},
		{
			name: "key_under_runner_default_statement_timeout",
			sql:  shortLock + "alter table child add constraint child_parent_fk foreign key (parent_id) references parent (id) not valid;\n",
			want: "PASS FAIL PASS PASS PASS",
			check: func(t *testing.T, r report) {
				if r.Facts.StatementTimeout == nil || *r.Facts.StatementTimeout != 5*time.Minute {
					t.Errorf("effective statement_timeout = %v, want 5m runner default", r.Facts.StatementTimeout)
				}
			},
		},
		{
			name: "statement_timeout_zero",
			sql:  shortLock + "set local statement_timeout = 0;\nlock table parent in share mode;\n",
			want: "PASS FAIL PASS PASS PASS",
			check: func(t *testing.T, r report) {
				if r.Facts.StatementTimeout == nil || *r.Facts.StatementTimeout != 0 {
					t.Errorf("effective statement_timeout = %v, want 0", r.Facts.StatementTimeout)
				}
			},
		},
		{
			name: "declared_statement_timeout_above_one_second",
			sql:  "-- pgmigrate:statement-timeout 2s\n" + shortLock + "lock table parent in share mode;\n",
			want: "PASS FAIL PASS PASS PASS",
			check: func(t *testing.T, r report) {
				if r.Facts.StatementTimeout == nil || *r.Facts.StatementTimeout != 2*time.Second {
					t.Errorf("effective statement_timeout = %v, want 2s declaration", r.Facts.StatementTimeout)
				}
			},
		},
		{
			name: "declared_120s_validate_constraint",
			sql:  "-- pgmigrate:statement-timeout 120s\n" + shortLock + "alter table unvalidated validate constraint unvalidated_positive;\n",
			want: passing,
			check: func(t *testing.T, r report) {
				if r.Facts.StatementTimeout == nil || *r.Facts.StatementTimeout != 120*time.Second {
					t.Errorf("effective statement_timeout = %v, want 120s declaration", r.Facts.StatementTimeout)
				}
				if !slices.ContainsFunc(r.Facts.Transactions[0].Locks, func(l existingLock) bool {
					return l.Relation.Name == "unvalidated" && l.Mode == shareUpdateExclusive
				}) {
					t.Errorf("validate constraint did not record SHARE UPDATE EXCLUSIVE on unvalidated: %+v", r.Facts.Transactions[0].Locks)
				}
			},
		},
		{
			name: "concurrent_index_drop_index_local_lock",
			sql:  "-- pgmigrate:non-transactional\ndrop index concurrently if exists child_note;\n",
			want: passing,
		},
		{
			name: "reindex_index_with_bounds",
			sql:  boundedLimits + "reindex index child_note;\n",
			want: passing,
		},
		{
			name: "document_block_position_pre_sql_lock_not_qualified_by_file_limits",
			file: documentBlockPositionMigration,
			sql:  boundedLimits + "alter table document_blocks add column position integer;\n",
			want: "PASS INCOMPLETE PASS PASS PASS",
			check: func(t *testing.T, r report) {
				if !r.Facts.ElapsedFromBegin {
					t.Error("capture did not start uncontended hold timing at transaction begin for pre-SQL lock")
				}
				if len(linesWith(reportText(r), "rule="+ruleStatementBound, "pre-SQL")) != 1 {
					t.Errorf("statement-bound incomplete line does not name pre-SQL request:\n%s", reportText(r))
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := judgingContext(t)
			var migration target
			if row.file != "" {
				migration = c.named(t, row.file, row.sql)
			} else {
				migration = c.target(t, row.sql)
			}
			got, err := c.checker.judge(ctx, c.snapshot, migration)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("report:\n%s", reportText(got))
			if summary := got.summary(); summary != row.want || got.passed() != (row.want == passing) {
				t.Errorf("one-table statement-bound reader-wait writer-bound hold = %s, passed %t; want %s", summary, got.passed(), row.want)
			}
			if row.check != nil {
				row.check(t, got)
			}
		})
	}

	t.Run("statement_timeout_set_after_slow_statement_refused_by_guard_3", func(t *testing.T) {
		migration := c.target(t, "lock table parent in share mode;\nset local statement_timeout = '1s';\n")
		_, err := c.checker.judge(judgingContext(t), c.snapshot, migration)
		var refused *guardRefusal
		if !errors.As(err, &refused) || refused.Guard != 3 {
			t.Fatalf("statement_timeout after work = %v, want guard 3 refusal", err)
		}
	})
}

func TestForeignKeySecondEndpointHoldControls(t *testing.T) {
	c := newBoundedControls(t)
	ctx := judgingContext(t)
	const dropWithWork = "alter table existing_fk_child drop constraint existing_fk_child_parent_fk;\nselect pg_sleep(0.20);\n"
	const addWithWork = "alter table child add constraint child_parent_fk foreign key (parent_id) references parent (id) not valid;\nselect pg_sleep(0.20);\n"

	t.Run("500ms_lock_timeout_fails_hold_in_ordinary_checker_judge", func(t *testing.T) {
		sql := "set local lock_timeout = '500ms';\nset local statement_timeout = '1s';\nalter table existing_fk_child drop constraint existing_fk_child_parent_fk;\n"
		got, err := c.checker.judge(ctx, c.snapshot, c.target(t, sql))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("report:\n%s", reportText(got))
		if want := "PASS PASS PASS PASS FAIL"; got.summary() != want || got.passed() {
			t.Errorf("one-table statement-bound reader-wait writer-bound hold = %s (passed %t), want %s", got.summary(), got.passed(), want)
		}
		if !strings.Contains(reportText(got), "shorter lock_timeout below 500ms") {
			t.Errorf("hold failure report does not name shorter lock_timeout remedy:\n%s", reportText(got))
		}
	})

	t.Run("450ms_lock_timeout_with_work_fails_hold_in_ordinary_checker_judge", func(t *testing.T) {
		sql := "set local lock_timeout = '450ms';\nset local statement_timeout = '1s';\n" + dropWithWork
		got, err := c.checker.judge(ctx, c.snapshot, c.target(t, sql))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("report:\n%s", reportText(got))
		if got.passed() {
			t.Errorf("expected over-bound first-endpoint hold to fail, got %s", got.summary())
		}
		if status := statusOf(t, got, ruleHold); status != statusFail {
			t.Errorf("hold = %s, want %s (%s)", status, statusFail, got.summary())
		}
		if !slices.ContainsFunc(got.Facts.Tables, func(tbl tableFact) bool {
			return tbl.Relation.Name == "existing_fk_child" && slices.ContainsFunc(tbl.Holds, func(h holdFact) bool { return h.Upper > blockingBound })
		}) {
			t.Errorf("no hold above %s recorded on existing_fk_child: %+v", blockingBound, got.Facts.Tables)
		}
		if !strings.Contains(reportText(got), "shorter lock_timeout below 500ms") {
			t.Errorf("hold failure report does not name shorter lock_timeout remedy:\n%s", reportText(got))
		}
	})

	t.Run("250ms_lock_timeout_with_work_passes_in_ordinary_checker_judge", func(t *testing.T) {
		sql := "set local lock_timeout = '250ms';\nset local statement_timeout = '1s';\n" + dropWithWork
		got, err := c.checker.judge(ctx, c.snapshot, c.target(t, sql))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("report:\n%s", reportText(got))
		if got.summary() != passing || !got.passed() {
			t.Errorf("one-table statement-bound reader-wait writer-bound hold = %s (passed %t), want %s", got.summary(), got.passed(), passing)
		}
	})

	t.Run("unfinished_first_endpoint_hold_is_incomplete", func(t *testing.T) {
		sql := "set local lock_timeout = '6s';\nset local statement_timeout = '1s';\n" + dropWithWork
		got, err := c.checker.judge(ctx, c.snapshot, c.target(t, sql))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("report:\n%s", reportText(got))
		if !slices.ContainsFunc(got.Facts.Missing, func(missing string) bool {
			return strings.Contains(missing, "table=public.existing_fk_child ") &&
				strings.Contains(missing, "mode="+accessExclusive)
		}) || got.passed() {
			t.Errorf("unfinished first-endpoint hold lost its missing evidence: %+v", got)
		}
		if !slices.ContainsFunc(got.Facts.Tables, func(tbl tableFact) bool {
			return tbl.Relation.Name == "existing_fk_child" && len(tbl.Holds) == 2 &&
				tbl.Holds[0].Upper > 0 && tbl.Holds[1].Upper > 0
		}) {
			t.Errorf("want only the two completed holds on existing_fk_child, with none manufactured for the unfinished attempt: %+v", got.Facts.Tables)
		}
	})

	var parentRel, existingChildRel, childRel savedRelation
	if err := c.checker.onCopy(ctx, c.snapshot, func(copied *cluster) error {
		cat, err := readCatalog(ctx, copied.admin)
		if err != nil {
			return err
		}
		for _, rel := range cat.relations {
			switch rel.Name {
			case "parent":
				parentRel = rel
			case "existing_fk_child":
				existingChildRel = rel
			case "child":
				childRel = rel
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if parentRel.OID == 0 || existingChildRel.OID == 0 || childRel.OID == 0 {
		t.Fatalf("missing bounded controls relations: parent=%+v existing_fk_child=%+v child=%+v", parentRel, existingChildRel, childRel)
	}

	for _, row := range []struct {
		name         string
		sql          string
		first        savedRelation
		firstMode    string
		holderStmt   string
		releaseAfter time.Duration
	}{
		{
			name:         "reader_only_holder_on_second_endpoint_exposes_dropped_key_first_endpoint_hold",
			sql:          "set local lock_timeout = '450ms';\nset local statement_timeout = '1s';\n" + dropWithWork,
			first:        existingChildRel,
			firstMode:    accessExclusive,
			holderStmt:   readerStatement(parentRel),
			releaseAfter: 350 * time.Millisecond,
		},
		{
			name:         "writer_only_holder_on_second_endpoint_exposes_added_key_first_endpoint_hold",
			sql:          "set local lock_timeout = '450ms';\nset local statement_timeout = '1s';\n" + addWithWork,
			first:        childRel,
			firstMode:    shareRowExclusive,
			holderStmt:   writerStatement(parentRel),
			releaseAfter: 350 * time.Millisecond,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			hold, committed := measureFirstEndpointHold(ctx, t, c, c.target(t, row.sql), row.first, row.firstMode, parentRel, row.holderStmt, row.releaseAfter)
			t.Logf("holder=%q releaseAfter=%v committed=%t hold-upper=%s", row.holderStmt, row.releaseAfter, committed, milliseconds(hold.Upper))
			if !committed {
				t.Fatalf("expected second-endpoint release at %v to commit, hold=%s", row.releaseAfter, milliseconds(hold.Upper))
			}
			if hold.Upper <= blockingBound {
				t.Errorf("hold-upper=%s, want over %s", milliseconds(hold.Upper), milliseconds(blockingBound))
			}
		})
	}
}

func measureFirstEndpointHold(ctx context.Context, t *testing.T, c *controls, migration target, first savedRelation, firstMode string, second savedRelation, holderStmt string, releaseAfter time.Duration) (holdFact, bool) {
	t.Helper()
	var hold holdFact
	var committed bool
	err := c.checker.onCopy(ctx, c.snapshot, func(copied *cluster) error {
		held, err := holdTableWith(ctx, copied, second, []string{holderStmt})
		if err != nil {
			return err
		}
		defer func() {
			if closeErr := held.close(); closeErr != nil {
				t.Errorf("close second-endpoint holders: %v", closeErr)
			}
		}()
		app, err := apply(ctx, copied, migration, inspection{})
		if err != nil {
			return err
		}
		defer app.abandon()
		select {
		case <-app.attempt.sent:
		case <-app.done:
			return fmt.Errorf("runner ended before sending SQL: %w", app.err)
		case <-ctx.Done():
			return ctx.Err()
		}
		var waitSeen time.Time
		for {
			_, waiting, err := waitingBehind(ctx, copied.admin, app.attempt.pid, held.pids())
			if err != nil {
				return err
			}
			if waiting {
				waitSeen = time.Now()
				break
			}
			select {
			case <-app.done:
				return fmt.Errorf("runner ended without waiting on %s: %w", second.name(), app.err)
			case <-time.After(pollInterval):
			}
		}
		granted, err := grantedRelationLocks(ctx, copied.admin, app.attempt.pid)
		if err != nil {
			return err
		}
		if !slices.Contains(granted, relationLock{OID: first.OID, Mode: firstMode}) {
			return fmt.Errorf("first endpoint %s was not already held %s while waiting on %s: %+v", first.name(), firstMode, second.name(), granted)
		}
		select {
		case <-app.attempt.over:
		case <-time.After(time.Until(waitSeen.Add(releaseAfter))):
			if _, err := held.release(ctx); err != nil {
				return fmt.Errorf("release %s: %w", second.name(), err)
			}
			select {
			case <-app.attempt.over:
			case <-app.done:
				return fmt.Errorf("runner ended before attempt completed: %w", app.err)
			case <-ctx.Done():
				return ctx.Err()
			}
		case <-ctx.Done():
			return ctx.Err()
		}
		hold = holdFact{Upper: app.attempt.ended.Sub(app.attempt.began)}
		committed = app.attempt.committed
		if committed {
			if err := app.finish(); err != nil {
				return err
			}
			return app.complete(migration)
		}
		if sqlState(app.attempt.err) != lockNotAvailable {
			return fmt.Errorf("uncommitted attempt ended with %v, want %s", app.attempt.err, lockNotAvailable)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hold, committed
}
