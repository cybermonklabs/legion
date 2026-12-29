// Package api writes artifact_reviews outside docs.QueueReview in each shape the rule refuses.
package api

import (
	"regexp"

	"github.com/jackc/pgx/v5"
)

// loadReviews is the plant: an insert of a review beside the read.
func loadReviews(query func(string, ...any)) {
	query(`select id, version, state from artifact_reviews where artifact_id = $1`) // allowed: a read
	_ = "insert into artifact_reviews (id) values ($1)"                             // want `^reviewwrite: a write of artifact_reviews outside docs\.QueueReview \(internal/dispatch/docs/approval_review\.go\): "insert into artifact_reviews \(id\) values \(\$1\)"\. Record a review through docs\.QueueReview instead`
}

// names holds a write under each name a statement gives the table, each reported, and a
// statement of each shape that is no write of the table, which the rule
// allows.
func names(query func(string, ...any)) {
	query(`insert into artifact_reviews (id) values ($1)`)                            // want `^reviewwrite: a write of artifact_reviews outside`
	query(`INSERT INTO public.artifact_reviews (id) values ($1)`)                     // want `^reviewwrite: a write of artifact_reviews outside`
	query(`insert into "artifact_reviews" (id) values ($1)`)                          // want `^reviewwrite: a write of artifact_reviews outside`
	query(`insert into "public"."artifact_reviews" (id) values ($1)`)                 // want `^reviewwrite: a write of artifact_reviews outside`
	query(`merge into artifact_reviews using x on true when matched then do nothing`) // want `^reviewwrite: a write of artifact_reviews outside`
	query(`copy artifact_reviews from stdin`)                                         // want `^reviewwrite: a write of artifact_reviews outside`
	query(`update artifact_reviews set event_seq = 1`)                                // want `^reviewwrite: a write of artifact_reviews outside`
	query(`update only artifact_reviews set event_seq = 1`)                           // want `^reviewwrite: a write of artifact_reviews outside`
	query(`update public.artifact_reviews set event_seq = 1`)                         // want `^reviewwrite: a write of artifact_reviews outside`
	query(`insert into artifact_reviews_archive (id) values ($1)`)                    // allowed: another table whose name starts the same way
	query(`update artifact_reviewsx set a = 1`)                                       // allowed: another table whose name starts the same way
	query(`select * from artifact_reviews`)                                           // allowed: a read
	query("insert into " + reviewTable() + " (id) values ($1)")                       // allowed: a table name built at run time is beyond the rule
}

// reviewTable is the table's name, as a call returns it at run time.
func reviewTable() string { return "artifact_reviews" }

// Identifiers that name the table.
var (
	reviews = pgx.Identifier{"artifact_reviews"}         // want `^reviewwrite: a pgx\.Identifier naming artifact_reviews, which a CopyFrom writes rows into, outside docs\.QueueReview`
	others  = pgx.Identifier{"artifact_reviews_archive"} // allowed: an identifier naming another table
)

// reviewWrite is the rule's own pattern, its words apart by \s+.
var reviewWrite = regexp.MustCompile(`\b(?:insert\s+into|update)\s+artifact_reviews\b`) // allowed: the pattern folds to no write of the table
