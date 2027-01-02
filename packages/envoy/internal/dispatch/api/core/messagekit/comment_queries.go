package messagekit

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const owedIndexesReadWhole = 256

func CommentsOwedIndexSQL(column string) string {
	owed := fmt.Sprintf(`from comment_block_state where owed_at is not null order by owed_at limit %d`, owedIndexesReadWhole+1)
	named := func(id string) string {
		return `md5(string_agg(` + id + `::text || '@' || floor(extract(epoch from s.owed_at) * 1000000)::bigint, ',' order by ` + id + `))`
	}
	return fmt.Sprintf(`coalesce(case when (select count(*) from (select %[1]s) o) <= %[2]d
			         then (select %[3]s from (select comment_id, owed_at %[1]s) s
			               join comments c on c.id = s.comment_id where c.%[5]s = $1)
			         else (select %[4]s from comments c
			               cross join lateral (select owed_at from comment_block_state where comment_id = c.id offset 0) s
			               where c.%[5]s = $1 and s.owed_at is not null)
			       end, '')`, owed, owedIndexesReadWhole, named("s.comment_id"), named("c.id"), column)
}

var ErrReplyOutsideOwner = wirekit.Errorf(apicode.InvalidComment, "reply_to must identify a comment on this owner")

func LoadAnswerTargets(ctx context.Context, q wirekit.Queryer, comments []model.Comment) error {
	answers := map[string]*model.Comment{}
	for index := range comments {
		if comment := &comments[index]; comment.Answers != nil {
			answers[comment.ID] = comment
		}
	}
	if len(answers) == 0 {
		return nil
	}
	targets, err := answerTargets(ctx, q, slices.Collect(maps.Keys(answers)))
	if err != nil {
		return err
	}
	for id, target := range targets {
		answers[id].AnswerTarget = &target
	}
	return nil
}

func answerTargets(ctx context.Context, q wirekit.Queryer, ids []string) (map[string]string, error) {
	rows, err := q.Query(ctx, `
		select c.id::text, coalesce(c.answer_target, answered.target)
		from comments c
		left join comment_deliveries answered on answered.comment_id = c.answers and answered.reply_id = c.id
		where c.id = any($1::uuid[]) and coalesce(c.answer_target, answered.target) is not null`, ids)
	if err != nil {
		return nil, fmt.Errorf("read the targets of answers: %w", err)
	}
	targets := map[string]string{}
	var id, target string
	_, err = pgx.ForEachRow(rows, []any{&id, &target}, func() error {
		targets[id] = target
		return nil
	})
	return targets, err
}
