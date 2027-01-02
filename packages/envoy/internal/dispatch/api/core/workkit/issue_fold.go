package workkit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// IssueFold is carried from the PATCH input to the existing status decision and issue.closed.
type IssueFold struct {
	Target      string `json:"-" dispatch:"private"`
	Reason      string `json:"-" dispatch:"private"`
	ExpectedSeq int64  `json:"-" dispatch:"private"`
	Unseen      bool   `json:"-" dispatch:"private"`
}

const foldTargetNotFoundText = "fold target %s not found"

func (fold IssueFold) seesTarget(ctx context.Context, q wirekit.Queryer, writer IssueWriter) (bool, error) {
	visible, err := IssuesVisibleTo(ctx, q, writer.CallerProject, []string{fold.Target})
	return visible[fold.Target], err
}

func (fold IssueFold) VerifyTarget(ctx context.Context, q wirekit.Queryer, writer IssueWriter) error {
	sees, err := fold.seesTarget(ctx, q, writer)
	if err != nil {
		return err
	}
	if fold.Unseen || !sees {
		return wirekit.Errorf(apicode.InvalidIssue, foldTargetNotFoundText, fold.Target)
	}
	return nil
}

func (fold IssueFold) Mark(actor model.Actor) *model.IssueCloseMark {
	return &model.IssueCloseMark{Disposition: model.IssueCloseCancelled, Actor: actor, FoldedInto: fold.Target,
		Reason: fold.Reason, ExpectedSeq: fold.ExpectedSeq}
}

func ProvenFoldActor(writer IssueWriter) bool {
	return writer.Actor.Kind == "session" && writer.Actor.Proven && writer.Credential != nil &&
		writer.Credential.Session != "" && writer.Actor.ID == writer.Credential.Session
}

func ReadCommittedCloseMark(ctx context.Context, q wirekit.Queryer, key string) (model.IssueCloseMark, int64, error) {
	mark := model.IssueCloseMark{Disposition: model.IssueCloseOrdinary}
	var raw []byte
	var seq int64
	err := q.QueryRow(ctx, `select payload->'close', seq from events where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1`, key).
		Scan(&raw, &seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return mark, 0, nil
	}
	if err != nil {
		return mark, 0, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &mark); err != nil {
			return mark, 0, fmt.Errorf("decode the committed close of %s: %w", key, err)
		}
	}
	return mark, seq, nil
}

func (fold IssueFold) VerifyRetry(ctx context.Context, q wirekit.Queryer, issue string, writer IssueWriter) error {
	mark, _, err := ReadCommittedCloseMark(ctx, q, issue)
	if err != nil {
		return err
	}
	if !ProvenFoldActor(writer) || mark.Disposition != model.IssueCloseCancelled ||
		mark.Actor.Kind != writer.Actor.Kind || mark.Actor.ID != writer.Actor.ID || mark.FoldedInto != fold.Target || mark.Reason != fold.Reason {
		if err := fold.VerifyTarget(ctx, q, writer); err != nil {
			return err
		}
		return wirekit.Errorf(apicode.IssueClosed, "issue is closed")
	}
	if mark.ExpectedSeq != fold.ExpectedSeq {
		return wirekit.Errorf(apicode.IssueChanged, "the issue changed since the sequence you read")
	}
	return nil
}
