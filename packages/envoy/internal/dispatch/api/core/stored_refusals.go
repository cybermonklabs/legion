package core

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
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
	select d.comment_id::text, d.target, d.attempt, d.state, coalesce(d.session_id, ''), coalesce(d.error, ''), c.author
	from asked
	join comment_deliveries d on d.comment_id = asked.post::uuid and d.target = asked.target and d.attempt = asked.attempt
	join comments c on c.id = d.comment_id
	union all
	select d.message_id::text, m.target, d.attempt, d.state, coalesce(d.session_id, ''), coalesce(d.error, ''), m.author
	from asked
	join message_deliveries d on d.message_id = asked.post::uuid and d.attempt = asked.attempt
	join messages m on m.id = d.message_id and m.target = asked.target`

// StoredRefusals answers which of attempts every reader of readers reads as stored, where access.ReadsDelivery, judging the spelling
// of its target that sight gives (RoleSights), would give it the form of one that Dispatch keeps for the role. That is an attempt to
// a Legion role that failed with the listener's no-holder text (listenerwire.NoRoleHolderError) and reached no session, whose
// author's person (access.RecordedViewer) may not read what became of it, for readers that are all that person. An attempt holds
// that text where Dispatch refused the send before any send, as where the writer rule of a Legion role refuses its writer or the
// role is no Legion role that Dispatch holds, whether or not the role's issue part names the post's own project: the writer reads
// its own refused send as failed (the spec's R3). A reader that is another person, an attempt that holds anything else, and every
// attempt where a read fails keep the kept form.
func StoredRefusals(
	ctx context.Context, q store.Queryer, readers []model.Viewer, attempts []RoleAttempt, sight func(string) string,
) (func(RoleAttempt) bool, error) {
	kept := func(RoleAttempt) bool { return false }
	untold := func(target string) func(model.Viewer) bool {
		return func(reader model.Viewer) bool { return !access.ReadsDelivery(reader, sight(target), "") }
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
	}
	rows, err := q.Query(ctx, storedRefusalsSQL, posts, targets, numbers)
	if err != nil {
		return kept, fmt.Errorf("read the attempts that a writer may read as refused: %w", err)
	}
	var stored []storedAttempt
	var row storedAttempt
	scans := []any{&row.Post, &row.Target, &row.Attempt, &row.state, &row.session, &row.failure, &row.author}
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
		if attempt.state != model.DeliveryStateFailed || attempt.session != "" || attempt.failure != listenerwire.NoRoleHolderError(role) {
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

// RoleSights answers the spelling of each of targets that access.ReadsDelivery is to judge (RoleSightSQL). Where a read fails,
// every target keeps its spelling, and the error says which read failed.
func RoleSights(ctx context.Context, q store.Queryer, targets []string) (func(string) string, error) {
	keep := func(target string) string { return target }
	var asked []string
	for _, target := range targets {
		if legionRole(target) && !slices.Contains(asked, target) {
			asked = append(asked, target)
		}
	}
	if len(asked) == 0 {
		return keep, nil
	}
	rows, err := q.Query(ctx, `select asked.target, `+RoleSightSQL("asked.target")+` from unnest($1::text[]) as asked(target)`, asked)
	if err != nil {
		return keep, fmt.Errorf("read the Dispatch projects of the Legion roles %v: %w", asked, err)
	}
	spelt := map[string]string{}
	var target, sight string
	if _, err := pgx.ForEachRow(rows, []any{&target, &sight}, func() error {
		if sight != target {
			spelt[target] = sight
		}
		return nil
	}); err != nil {
		return keep, fmt.Errorf("read the Dispatch projects of the Legion roles %v: %w", asked, err)
	}
	return func(target string) string {
		if sight, ok := spelt[target]; ok {
			return sight
		}
		return target
	}, nil
}

// RoleSightSQL is the spelling of the target in the SQL text expression target that access.DeliveryClause is to judge. A Legion
// role that Dispatch holds whose project part is not the key of the Dispatch project it is a role of, as where its project's
// daemon reports another token, is spelt with that key in lower case (legion.HeldRoleTokenSQL): legion-<key>-<issue>-<role> for a
// role of an issue, and legion-<key>-controller for a project's controller. Who may read what became of a delivery to it is then
// who reads that project, as for a send that Dispatch took for a role of that project. Every other target, a role that Dispatch
// does not hold among them, keeps its spelling, so the projects that its name gives decide.
func RoleSightSQL(target string) string {
	return `(case when starts_with(` + target + `, 'role:') then coalesce('role:' || ` + legion.HeldRoleTokenSQL(`substr(`+target+`, 6)`) +
		`, ` + target + `) else ` + target + ` end)`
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
