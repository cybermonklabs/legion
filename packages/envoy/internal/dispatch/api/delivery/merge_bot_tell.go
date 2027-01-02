package delivery

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type MergeBotTeller struct {
	s         *core.Server
	testHooks mergeBotTellerTestHooks
}

var _ mergebot.Teller = (*MergeBotTeller)(nil)

func NewMergeBotTeller(deps core.Deps) *MergeBotTeller {
	return &MergeBotTeller{s: (&Server{Server: &core.Server{Deps: deps}}).Server}
}

func (t *MergeBotTeller) Tell(ctx context.Context, left mergebot.StagingLeft) (bool, error) {
	return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (bool, error) {
		return t.tellUnderSchema(ctx, left)
	})
}

func (t *MergeBotTeller) tellUnderSchema(ctx context.Context, left mergebot.StagingLeft) (told bool, err error) {
	s := t.s
	defer s.Detached.Wait()
	pool, err := s.ReadyPool()
	if err != nil {
		return false, err
	}
	var created *model.Event
	var commentID, stored string
	err = pool.InBackground(ctx, store.BackgroundStep{
		Name: "merge-bot-tell", Subject: left.IssueKey,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if left.IssueKey == "" {
				return nil
			}
			return issuekit.LockPatchOwners(ctx, tx, left.IssueKey)
		},
		Work: func(ctx context.Context, tx pgx.Tx) (err error) {
			tx = docs.FenceTransactionSchema(ctx, tx)
			quiet := left.IssueKey == ""
			if !quiet && mergeBotForkNotice(left) {
				if quiet, err = mergebotstore.ForkToldTx(ctx, tx, left); err != nil {
					return err
				}
			}
			inserted, err := mergebotstore.InsertTellTx(ctx, tx, left, "")
			if err != nil {
				return err
			}
			if !inserted {
				_ = tx.Rollback(ctx)
				return nil
			}
			told = true
			if quiet {
				return tx.Commit(ctx)
			}
			var mode, commit, ran, session string
			if left.Reason != mergebot.LeftFromFork {
				if mode, err = mergebotstore.StagingModeTx(ctx, tx, left); err != nil {
					return err
				}
				if commit, ran, err = mergebotstore.StagingCommitTx(ctx, tx, left); err != nil {
					return err
				}
				if ran == mergebot.ModeStage {
					mode = mergebot.ModeStage
				}
			}
			if mode == mergebot.ModeLand && ran == mergebot.ModeLand && mergeBotRepairs(left) {
				readErr, lostErr := documentkit.ReadOnSavepoint(ctx, tx, func(read pgx.Tx) (err error) {
					if err = t.testHooks.beforeRepairRead(ctx, read); err != nil {
						return err
					}
					session, err = mergeBotRepairSession(ctx, read, left)
					return err
				})
				if lostErr != nil || mergeBotReadPasses(readErr) {
					return errors.Join(readErr, lostErr)
				}
				if readErr != nil {
					session = ""
					s.Log().Warn("dispatch: the merge bot's departure comment has no delivery", "issue", left.IssueKey,
						"repo", left.Repo, "number", left.Number, "head", left.Head, "error", docs.LoggedError(readErr))
				}
			}
			body, err := mergeBotTellBody(left, mode, commit, session)
			if err != nil {
				return err
			}
			writes := writequeue.New(tx, writequeue.Hooks{})
			actor := mergeBotActor
			comments := conversationkit.Of(s)
			prepared, err := comments.PrepareIssueComment(writes.ReadContext(ctx), tx, core.IssueOwner(left.IssueKey), actor, body)
			if err != nil {
				return err
			}
			if session != "" {
				prepared.DeliverTo("session:"+session, "steer", core.AttemptDelivery{QueuesUnknownSession: true, RequestedBy: &actor})
			}
			created, stored, err = comments.QueuePreparedIssueComment(ctx, tx, writes, prepared)
			if err != nil {
				return err
			}
			if err := writes.AfterWrites(func(b *store.WriteBatch) error {
				payload, ok := created.Payload.(model.CommentEventPayload)
				if !ok {
					return fmt.Errorf("queued issue comment carries a %T payload, not a comment", created.Payload)
				}
				commentID = payload.ID
				b.Queue("", `update merge_bot_tells set comment_id=$5 where repo=$1 and number=$2 and head=$3 and staging=$4`, left.Repo, left.Number, left.Head, left.Staging, commentID)
				return nil
			}); err != nil {
				return err
			}
			return writes.Commit(ctx)
		},
	})
	if err != nil {
		return false, err
	}
	if created != nil {
		s.Publish(ctx, core.AppendedEvents(created)...)
		conversationkit.Of(s).StoreBodyDisplayTrees(ctx, commentID, stored)
	}
	return told, nil
}

var mergeBotActor = model.Actor{Kind: "system", ID: "merge-bot"}

func mergeBotForkNotice(left mergebot.StagingLeft) bool {
	return left.Reason == mergebot.LeftFromFork || left.Reason == mergebot.LeftNotReady && left.Test == string(mergebot.LeftOutFromFork)
}

func mergeBotHeldUnknown(left mergebot.StagingLeft) bool {
	return left.Reason == mergebot.LeftUnknown && left.UnknownCount >= 3
}

func mergeBotRepairs(left mergebot.StagingLeft) bool {
	switch left.Reason {
	case mergebot.LeftOwnFailure, mergebot.LeftFailedAlone, mergebot.LeftCheckNotProven, mergebot.LeftConflict, mergebot.LeftStaleStack:
		return true
	}
	return mergeBotHeldUnknown(left)
}

func mergeBotRepairSession(ctx context.Context, tx pgx.Tx, left mergebot.StagingLeft) (string, error) {
	agents, err := workflowstore.ReadPullAgents(ctx, tx, left.IssueKey, left.Repo, left.Number, left.Head)
	if err != nil {
		return "", fmt.Errorf("read the sessions that work #%d of %s on %s: %w", left.Number, left.Repo, left.IssueKey, err)
	}
	if agents.Merger != "" {
		held, err := legionkit.HoldsIssueRole(ctx, tx, left.IssueKey, "merger", agents.Merger)
		if err != nil {
			return "", err
		}
		if held {
			return agents.Merger, nil
		}
	}
	return agents.Reporter, nil
}

func mergeBotReadPasses(err error) bool {
	state := store.ReadSQLState(err)
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) ||
		state.ConnectionException() || state.TransactionRollback() || state.InsufficientResources() ||
		state.OperatorIntervention() || state.Is(pgerrcode.LockNotAvailable, store.TransactionTimeout)
}

func mergeBotTellBody(left mergebot.StagingLeft, mode, commit, session string) (string, error) {
	if left.Reason == mergebot.LeftFromFork {
		return fmt.Sprintf("#%d at %.12s was left out of merge bot group %s on %s.\n"+
			"Reason: its head branch is in a fork, and the merge bot takes only pull requests from branches of %s.\n"+
			"Run: none (the merge bot does not stage code from a fork)\n", left.Number, left.Head, left.Staging, left.Repo, left.Repo), nil
	}
	var reason string
	switch left.Reason {
	case mergebot.LeftOwnFailure:
		reason = "the failed test reads a file that this pull request changes"
	case mergebot.LeftCancelledThrice:
		reason = "the staging work was cancelled 3 times"
	case mergebot.LeftConflict:
		reason = "it conflicts with main and the pull requests before it in the staging"
	case mergebot.LeftUnknown:
		reason = "this unit failed when tested alone on main. The cause is unknown"
	case mergebot.LeftStalled:
		reason = "this staging ended without a result that lets it merge"
	case mergebot.LeftStaleStack:
		reason = "this stacked pull request does not include its current lower layer"
	case mergebot.LeftNotReady:
		reason = "it was not ready when the merge bot read it again"
	case mergebot.LeftFailedAlone:
		reason = "its staging held only it, or only its stack's layers, and failed on failed-target evidence that is not complete, which names no other cause"
	case mergebot.LeftLayerBelow:
		reason = "the layer it stands on left this staging, and a layer cannot stay in a group without it"
	case mergebot.LeftCheckNotProven:
		reason = "the staging run did not prove a check that this pull request's issue lists: the check did not run, or it did not pass"
	default:
		return "", fmt.Errorf("unknown staging departure reason %q", left.Reason)
	}
	body := fmt.Sprintf("#%d at %.12s left merge bot staging %s on %s.\nReason: %s.\n", left.Number, left.Head, left.Staging, left.Repo, reason)
	if commit != "" && left.Reason != mergebot.LeftConflict {
		body += "Staging commit: " + commit + "\n"
	}
	evidence := left.Test
	switch left.Reason {
	case mergebot.LeftConflict:
		body += "Run: none (no commit was built)\nFiles:\n"
	case mergebot.LeftUnknown, mergebot.LeftStalled:
		body += mergeBotTellRunLine(left)
		if mergeBotHeldUnknown(left) {
			body += "This unit is held until a new head.\n"
		}
		if left.Reason == mergebot.LeftStalled {
			body += mergeBotTellRetryLine(left)
		}
		body += "Cause details:\n"
		evidence = left.Detail
	case mergebot.LeftStaleStack:
		body += "Run: none (the worker refused the stack before a staging run started)\nThe merge bot holds this head until it changes.\n"
	case mergebot.LeftCancelledThrice:
		body += mergeBotTellRunLine(left) + mergeBotTellRetryLine(left) + "Cancelled work:\n"
	case mergebot.LeftNotReady:
		if left.Run > 0 || left.BuildPush > 0 {
			body += mergeBotTellRunLine(left)
		}
		body += "Not ready:\n"
	case mergebot.LeftFailedAlone:
		body += mergeBotTellRunLine(left) + "The merge bot holds these heads until a head of this unit changes.\nFailed tests:\n"
	case mergebot.LeftLayerBelow:
		body += mergeBotTellRunLine(left) + "Layer below:\n"
	case mergebot.LeftCheckNotProven:
		if left.Run > 0 || left.BuildPush > 0 {
			body += mergeBotTellRunLine(left)
		}
		body += "The merge bot holds this head until it changes.\nCheck:\n"
	case mergebot.LeftOwnFailure:
		if left.Run > 0 || left.BuildPush > 0 {
			body += mergeBotTellRunLine(left)
		}
		body += "Failed test:\n"
	}
	suffix := ""
	switch {
	case mode == mergebot.ModeStage:
		suffix = "\nThe merge bot is in stage mode: GitHub's merge queue still lands pull requests, and this staging tested the bot."
		if left.Reason == mergebot.LeftStalled || left.Reason == mergebot.LeftStaleStack {
			suffix = "\nThe merge bot is in stage mode: GitHub's merge queue still lands pull requests."
		}
	case session != "":
		suffix = "\nFor session " + session + ", the agent of this pull request: repair the change and push a new head. The merge bot tests that head in a later group. " +
			"If the change did not cause this, tell the issue's architect. Do not close the pull request, make it a draft, or end your task for it."
	}
	if left.Reason == mergebot.LeftStaleStack {
		return body + suffix, nil
	}
	room := contracts.DispatchBlockUnits - text.Units16(body) - text.Units16(suffix)
	logLine := ""
	if left.Reason == mergebot.LeftOwnFailure && left.Log != "" {
		logLine = "\nLog line:\n" + mergeBotTellEvidence([]string{left.Log}, room/2)
		room -= text.Units16(logLine)
	}
	return body + mergeBotTellEvidence(strings.Split(evidence, ", "), room) + logLine + suffix, nil
}

func mergeBotTellRunLine(left mergebot.StagingLeft) string {
	if left.BuildPush > 0 {
		run := mergebot.BuildTargetRun(mergebot.Staging{ID: left.Staging}, left.BuildPush)
		return "Run: build:" + run + "\n"
	}
	if left.Run > 0 {
		return fmt.Sprintf("Run: https://github.com/%s/actions/runs/%d\n", left.Repo, left.Run)
	}
	return "Run: none (no staging run was selected)\n"
}

func mergeBotTellRetryLine(left mergebot.StagingLeft) string {
	if left.RetryAfter.IsZero() {
		return ""
	}
	return fmt.Sprintf("The merge bot may test this pull request at this head again at %s.\n", left.RetryAfter.UTC().Format(time.RFC3339))
}

func mergeBotTellEvidence(items []string, limit int) string {
	var content bytes.Buffer
	units, width, kept, omitted := 0, 3, 0, 0
	markerRoom := len(fmt.Sprintf("\n... %d items omitted", len(items)))
	for _, item := range items {
		if omitted > 0 {
			omitted++
			continue
		}
		start, itemUnits, itemWidth, run := content.Len(), 0, width, 0
		if kept > 0 {
			itemUnits++
		}
		if units+itemUnits+2*itemWidth+2+markerRoom > limit {
			omitted++
			continue
		}
		if kept > 0 {
			content.WriteByte('\n')
		}
		for _, r := range item {
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) {
				continue
			}
			itemUnits += text.RuneUnits16(r)
			if r == '`' {
				run++
				itemWidth = max(itemWidth, run+1)
			} else {
				run = 0
			}
			if units+itemUnits+2*itemWidth+2+markerRoom > limit {
				omitted++
				break
			}
			content.WriteRune(r)
		}
		if omitted > 0 {
			content.Truncate(start)
			continue
		}
		units += itemUnits
		width = itemWidth
		kept++
	}
	fence := strings.Repeat("`", width)
	var out strings.Builder
	out.Grow(content.Len() + 2*width + 2 + markerRoom)
	out.WriteString(fence)
	out.WriteByte('\n')
	out.Write(content.Bytes())
	out.WriteByte('\n')
	out.WriteString(fence)
	if omitted > 0 {
		fmt.Fprintf(&out, "\n... %d items omitted", omitted)
	}
	return out.String()
}
