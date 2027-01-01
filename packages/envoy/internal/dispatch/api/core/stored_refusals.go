package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
)

// RoleAttempt names one attempt of a post to a role: the id of its comment or message, its target and its number.
type RoleAttempt struct {
	Post, Target string
	Attempt      int
}

const storedRefusalsSQL = `with asked as (
		select * from unnest($1::text[], $2::text[], $3::bigint[]) as asked(post, target, attempt)
	)
	select d.comment_id::text, d.target, d.attempt, d.state, coalesce(d.session_id, ''), coalesce(d.error, ''), c.author,
		coalesce(c.issue_key, ''), coalesce(a.project_key, '')
	from asked
	join comment_deliveries d on d.comment_id = asked.post::uuid and d.target = asked.target and d.attempt = asked.attempt
	join comments c on c.id = d.comment_id
	left join artifacts a on a.id = c.artifact_id
	union all
	select d.message_id::text, m.target, d.attempt, d.state, coalesce(d.session_id, ''), coalesce(d.error, ''), m.author,
		coalesce(m.issue_key, ''), ''
	from asked
	join message_deliveries d on d.message_id = asked.post::uuid and d.attempt = asked.attempt
	join messages m on m.id = d.message_id and m.target = asked.target`

// StoredRefusals answers which of attempts every reader of readers reads as stored, where access.ReadsDelivery would give it the
// form of one that Dispatch keeps for the role. That is an attempt to a Legion role that failed with the listener's no-holder text
// (listenerwire.NoRoleHolderError) and reached no session, of a post that is not in a project that the role's name gives, whose
// author's person (access.RecordedViewer) does not read such a project, for readers that are all that person. The writer rule of a
// Legion role refuses that writer with that text before it asks who holds the role, and a role of a project that nobody made fails
// with the same text, so the attempt tells its writer nothing of who holds the role, and the two read alike. A reader that is
// another person, a post in the role's project, an attempt that holds anything else, and every attempt where a read fails keep the
// kept form.
func StoredRefusals(ctx context.Context, q store.Queryer, readers []model.Viewer, attempts []RoleAttempt) (func(RoleAttempt) bool, error) {
	kept := func(RoleAttempt) bool { return false }
	untold := func(target string) func(model.Viewer) bool {
		return func(reader model.Viewer) bool { return !access.ReadsDelivery(reader, target, "") }
	}
	var posts, targets []string
	var numbers []int64
	for _, attempt := range attempts {
		if legionRole(attempt.Target) && slices.ContainsFunc(readers, untold(attempt.Target)) {
			posts, targets, numbers = append(posts, attempt.Post), append(targets, attempt.Target), append(numbers, int64(attempt.Attempt))
		}
	}
	if len(posts) == 0 {
		return kept, nil
	}
	type storedAttempt struct {
		RoleAttempt
		state, session, failure string
		author                  []byte
		issue, document         string
	}
	rows, err := q.Query(ctx, storedRefusalsSQL, posts, targets, numbers)
	if err != nil {
		return kept, fmt.Errorf("read the attempts that a writer may read as refused: %w", err)
	}
	var stored []storedAttempt
	var row storedAttempt
	scans := []any{&row.Post, &row.Target, &row.Attempt, &row.state, &row.session, &row.failure, &row.author, &row.issue, &row.document}
	if _, err := pgx.ForEachRow(rows, scans, func() error {
		held := row
		held.author = slices.Clone(row.author)
		stored = append(stored, held)
		return nil
	}); err != nil {
		return kept, fmt.Errorf("read the attempts that a writer may read as refused: %w", err)
	}
	authors := map[string]model.Viewer{}
	shown := map[RoleAttempt]bool{}
	for _, attempt := range stored {
		role := strings.TrimPrefix(attempt.Target, "role:")
		posted := attempt.document
		if project, ok := contracts.IssueProject(attempt.issue); ok {
			posted = project
		}
		if attempt.state != model.DeliveryStateFailed || attempt.session != "" || attempt.failure != listenerwire.NoRoleHolderError(role) ||
			slices.Contains(legionclaim.RoleProjects(role), posted) {
			continue
		}
		writer, read := authors[string(attempt.author)]
		if !read {
			var author model.Actor
			if err := json.Unmarshal(attempt.author, &author); err != nil {
				return kept, fmt.Errorf("read the author of post %s: %w", attempt.Post, err)
			}
			if writer, err = access.RecordedViewer(ctx, q, author); err != nil {
				return kept, err
			}
			authors[string(attempt.author)] = writer
		}
		other := func(reader model.Viewer) bool {
			return untold(attempt.Target)(reader) && reader.Person != writer.Person
		}
		if writer.Person != "" && untold(attempt.Target)(writer) && !slices.ContainsFunc(readers, other) {
			shown[attempt.RoleAttempt] = true
		}
	}
	return func(attempt RoleAttempt) bool { return shown[attempt] }, nil
}

func legionRole(target string) bool {
	token, role := strings.CutPrefix(target, "role:")
	if !role {
		return false
	}
	_, _, _, claim := legionclaim.CutClaimToken(token)
	_, controller := legionclaim.CutControllerToken(token)
	return claim || controller
}
