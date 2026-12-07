package api

import (
	"context"
	"fmt"
	"log/slog"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A field that names an issue the server checked or derived - an issue's parent, a blocked_by
// entry, its ancestors, the issue its priority comes from, a reference a write moved - names no
// issue its reader does not see, in any answer: each such field reads as it would if that issue
// did not exist (spec R3). A missing issue is never named there, since the server refuses a key no
// issue holds, so a key such a field names tells its reader that the issue exists. Free text a
// person writes, a body, may name any key, and is answered as it was written.
//
// The reader sees an issue exactly when its own read of that issue answers it: a row of issues
// under the request's row security, which GET /api/v1/issues/{key} answers 200 for, and every
// other key 404, for every kind of viewer - a limited member, a credential that names its
// projects, a session (hiddenReferences). With no private project and no limited member a viewer
// sees every project (model.Viewer.SeesEveryProject), and no mask reads anything.
//
// The stored rows and the stored event payloads keep the true keys: a mask is applied to what one
// reader is answered and to nothing else, and a reader who sees the issue reads the key.

// maskStore reads the store's Pool field only when a mask sends a statement, which it does only
// after it checks the viewer and the keys it must read. A Store.Pool argument dereferences Store
// before those checks. With a store, that dereference sends no statement and has no other
// effect. With no store, as on a route table a test builds, it panics before the mask finds that
// it needs no read.
type maskStore struct{ source *store.Store }

func (q maskStore) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return q.source.Pool.Query(ctx, sql, args...)
}

func (q maskStore) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.source.Pool.QueryRow(ctx, sql, args...)
}

func (q maskStore) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	return q.source.Pool.SendBatch(ctx, batch)
}

// referenceSight is which of the issues, asks and documents one answer names the request's
// viewer does not see. Its zero value hides nothing.
type referenceSight struct {
	issues, asks, artifacts map[string]bool
}

// hidesIssue reports whether key names an issue the viewer does not see.
func (sight referenceSight) hidesIssue(key string) bool { return sight.issues[key] }

// hidesIssueOf reports whether key, an issue key or nil, names an issue the viewer does not see.
func (sight referenceSight) hidesIssueOf(key *string) bool { return key != nil && sight.issues[*key] }

// hidesNothing reports whether the sight hides no issue, ask or document of those it was read for.
func (sight referenceSight) hidesNothing() bool {
	return len(sight.issues) == 0 && len(sight.asks) == 0 && len(sight.artifacts) == 0
}

// referenceSightStatement reads which of $1 (issue keys), $2 (ask ids) and $3 (document ids)
// name a row the statement's viewer reads, each under its table's row security: the reads of
// GET /api/v1/issues/{key}, GET /api/v1/asks/{id} and GET /api/v1/artifacts/{id}. Each arm keys its
// table's primary key with a leakproof equality, so the policy runs on the rows the keys find.
const referenceSightStatement = `
	select 'issue', key from issues where key = any($1::text[])
	union all
	select 'ask', id::text from asks where id = any($2::text[]::uuid[])
	union all
	select 'artifact', id::text from artifacts where id = any($3::text[]::uuid[])`

// hiddenReferences is which of issues, asks and artifacts name a row the request's viewer does not
// see: those no row of their table answers through q, which reads under that viewer. An ask or a
// document id that is no uuid names no row, and is hidden. It reads nothing, and hides nothing,
// for a context with no viewer (the server's own work, the event relay's page) or a viewer that
// sees every project, and for no key at all.
func hiddenReferences(ctx context.Context, q queryer, issues, asks, artifacts []string) (referenceSight, error) {
	viewer, ok := store.ViewerFrom(ctx)
	if !ok || viewer.SeesEveryProject() {
		return referenceSight{}, nil
	}
	issues, asks, artifacts = distinctKeys(issues), distinctKeys(asks), distinctKeys(artifacts)
	if len(issues) == 0 && len(asks) == 0 && len(artifacts) == 0 {
		return referenceSight{}, nil
	}
	// A uuid's canonical text is the text the arm answers, so an id a payload wrote in another
	// form is compared in that form.
	askIDs, askOf := canonicalUUIDs(asks)
	artifactIDs, artifactOf := canonicalUUIDs(artifacts)
	rows, err := q.Query(ctx, referenceSightStatement, issues, askIDs, artifactIDs)
	if err != nil {
		return referenceSight{}, fmt.Errorf("read which issues, asks and documents the reader sees: %w", err)
	}
	defer rows.Close()
	seen := map[[2]string]bool{}
	for rows.Next() {
		var kind, key string
		if err := rows.Scan(&kind, &key); err != nil {
			return referenceSight{}, err
		}
		seen[[2]string{kind, key}] = true
	}
	if err := rows.Err(); err != nil {
		return referenceSight{}, err
	}
	sight := referenceSight{}
	for _, key := range issues {
		if !seen[[2]string{"issue", key}] {
			sight.issues = markHidden(sight.issues, key)
		}
	}
	for _, id := range asks {
		if canonical, parsed := askOf[id]; !parsed || !seen[[2]string{"ask", canonical}] {
			sight.asks = markHidden(sight.asks, id)
		}
	}
	for _, id := range artifacts {
		if canonical, parsed := artifactOf[id]; !parsed || !seen[[2]string{"artifact", canonical}] {
			sight.artifacts = markHidden(sight.artifacts, id)
		}
	}
	return sight, nil
}

// distinctKeys is keys sorted, each once, with no empty key.
func distinctKeys(keys []string) []string {
	keys = slices.Compact(slices.Sorted(slices.Values(keys)))
	if len(keys) > 0 && keys[0] == "" {
		keys = keys[1:]
	}
	return keys
}

// canonicalUUIDs is the canonical text of each of ids that parses as a uuid, and the canonical
// text of each such id by the id as given.
func canonicalUUIDs(ids []string) ([]string, map[string]string) {
	canonical := make([]string, 0, len(ids))
	of := make(map[string]string, len(ids))
	for _, id := range ids {
		parsed, err := uuid.Parse(id)
		if err != nil {
			continue
		}
		canonical = append(canonical, parsed.String())
		of[id] = parsed.String()
	}
	return canonical, of
}

// markHidden is hidden with key in it, made where hidden is nil.
func markHidden(hidden map[string]bool, key string) map[string]bool {
	if hidden == nil {
		hidden = map[string]bool{}
	}
	hidden[key] = true
	return hidden
}

// maskHiddenIssues sets to nil each of fields that names an issue the request's viewer does not
// see, in one read through q (hiddenReferences), and reads nothing where no field names an issue.
// Each field is an issue key an answer carries, such as an issue's parent.
func maskHiddenIssues(ctx context.Context, q queryer, fields ...**string) error {
	sight, err := hiddenReferences(ctx, q, namedIssues(fields), nil, nil)
	if err != nil {
		return err
	}
	maskIssueFields(sight, fields)
	return nil
}

// maskHiddenIssuesOfAnswer is maskHiddenIssues for the answer of a write that has committed, which
// a failed read can no longer refuse: it then sets every one of fields to nil, so the answer names
// no issue the reader may not see, and logs why.
func maskHiddenIssuesOfAnswer(ctx context.Context, q queryer, fields ...**string) {
	if err := maskHiddenIssues(ctx, q, fields...); err != nil {
		slog.Warn("dispatch: a write's answer could not read which issues its writer sees, so it names none of the issues its fields name", "error", err)
		for _, field := range fields {
			*field = nil
		}
	}
}

// namedIssues is the key each of fields names, the empty ones left out.
func namedIssues(fields []**string) []string {
	keys := make([]string, 0, len(fields))
	for _, field := range fields {
		if *field != nil {
			keys = append(keys, **field)
		}
	}
	return keys
}

// maskIssueFields sets to nil each of fields whose issue sight hides.
func maskIssueFields(sight referenceSight, fields []**string) {
	for _, field := range fields {
		if sight.hidesIssueOf(*field) {
			*field = nil
		}
	}
}

// issueSummaryParents is the parent field of each of issues, which maskHiddenIssues sets in place.
func issueSummaryParents(issues []model.IssueSummary) []**string {
	fields := make([]**string, len(issues))
	for index := range issues {
		fields[index] = &issues[index].Parent
	}
	return fields
}
