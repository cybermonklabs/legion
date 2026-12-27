package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func exactDone(payload record.StatusWrite) bool {
	return payload.Kind == record.CloseStatusRow && payload.Status == record.DoneStatus
}

func (w *markedStatusAttempt) close(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) error {
	if payload.CloseDisposition != nil {
		return payload.CloseDisposition
	}
	id, err := w.identity(ctx, row)
	if err != nil {
		return err
	}
	if id != nil && id.Issue != row.Issue {
		return fmt.Errorf("the marked close of %s has an identity for %s", row.Issue, id.Issue)
	}
	w.id = id
	if id != nil && id.MatchedSeq != 0 {
		return w.closeLanded(ctx, row, payload)
	}
	if id == nil && payload.ObservedSeq <= 0 {
		shown, err := w.closeIssue(ctx, row.Issue)
		if err != nil || shown.Status == record.DoneStatus {
			return err
		}
		return w.closeDisposition(payload, record.CloseLegacy, "Legion queued this close before it recorded the Dispatch sequence it decided on.")
	}
	client, ok := w.r.dispatch.(exactCloseClient)
	if !ok {
		return errors.New("the Dispatch client cannot read or send an exact close basis")
	}
	if id == nil && payload.Reason != "" && payload.CloseReason == nil && payload.ExactClose == nil {
		shown, err := w.closeIssue(ctx, row.Issue)
		if err != nil {
			return err
		}
		wanted, err := closeStands(ctx, w.r, row, payload)
		if err != nil || !wanted {
			return err
		}
		if shown.Status != payload.ObservedStatus || shown.Status == record.DoneStatus {
			return w.closeDisposition(payload, record.CloseObsolete, "Dispatch moved to another status before the close was sent.")
		}
		if err := w.keepCloseReason(ctx, row, &payload); err != nil {
			return err
		}
	}
	for range statusWriteReads {
		changed, err := w.closeAtBasis(ctx, row, payload, client)
		if err != nil || !changed {
			return err
		}
	}
	return fmt.Errorf("marked close of %s: Dispatch changed under each locked basis read", row.Issue)
}

func (w *markedStatusAttempt) closeAtBasis(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, client exactCloseClient) (bool, error) {
	id := w.id
	var guard *dispatch.ExactCloseGuard
	since := payload.ObservedSeq
	if id != nil {
		guard = id.ExactGuard
		if guard != nil || since <= 0 {
			since = id.ReadSeq
		} else {
			since = min(since, id.ReadSeq)
		}
	}
	basis, err := client.ExactCloseBasis(ctx, row.Issue, since)
	if err != nil {
		if id != nil {
			landed, _ := w.confirmClose(ctx, row)
			if landed {
				return false, w.closeLanded(ctx, row, payload)
			}
		}
		return false, fmt.Errorf("read the locked close basis of %s after %d: %v", row.Issue, since, err)
	}
	if basis.Issue != row.Issue || basis.LastSeq < since || id != nil && basis.LastSeq < id.ReadSeq {
		return false, fmt.Errorf("read a mismatched locked close basis of %s at %d after %d", basis.Issue, basis.LastSeq, since)
	}
	var classify *closeWindowBasis
	if guard == nil {
		classify = &closeWindowBasis{first: basis.FirstGuard, writer: basis.Actor}
		if evidence := payload.CloseWaitEvidence; evidence != nil && evidence.Generation == payload.CloseGeneration {
			classify.publications = evidence.Publications
		}
	}
	window, err := w.closeWindow(ctx, row.Issue, since, basis.LastSeq, classify)
	if err != nil {
		return false, err
	}
	if window.landed {
		return false, w.closeLanded(ctx, row, payload)
	}
	shown, err := w.closeIssue(ctx, row.Issue)
	if err != nil {
		return false, err
	}
	if shown.LastSeq > basis.LastSeq {
		return true, nil
	}
	if shown.LastSeq < basis.LastSeq {
		return false, fmt.Errorf("Dispatch issue %s at sequence %d is behind its locked close basis at %d", row.Issue, shown.LastSeq, basis.LastSeq)
	}
	if closeSuperseded(payload) {
		return false, w.cancelClose(ctx, row, payload, basis.LastSeq)
	}
	wanted, err := closeStands(ctx, w.r, row, payload)
	if err != nil {
		return false, err
	}
	if !wanted {
		if id != nil && basis.LastSeq == id.ReadSeq {
			return false, w.cancelClose(ctx, row, payload, basis.LastSeq)
		}
		if guard != nil || payload.ExactClose != nil {
			return false, w.closeDisposition(payload, record.CloseObsolete, "The issue was taken back into the workflow while the close waited.")
		}
		return false, nil
	}
	if id != nil && (id.ExactBasis == "" || id.ExactActor != basis.Actor) || basis.Actor == "" {
		return false, fmt.Errorf("cannot reproduce the saved marked close of %s with the current Dispatch actor and basis", row.Issue)
	}
	if payload.ExactClose != nil && (guard == nil || *guard != payload.ExactClose.Guard) {
		return false, fmt.Errorf("the saved hold and attempt of the close of %s disagree on its original guard", row.Issue)
	}
	if shown.Status != payload.ObservedStatus || shown.Status == record.DoneStatus {
		return false, w.closeDisposition(payload, record.CloseObsolete, "Dispatch moved to another status before the close could land.")
	}
	attempt := record.StatusWriteID{Issue: row.Issue, OutboxRow: row.ID, ExactActor: basis.Actor, ExactBasis: basis.State, ExactGuard: basis.FirstGuard}
	if id != nil {
		attempt = *id
	}
	attempt.ReadSeq = basis.LastSeq
	if guard != nil {
		state, err := client.ExactCloseState(ctx, *guard)
		if err != nil {
			return false, fmt.Errorf("read the original exact close guard of %s: %v", row.Issue, err)
		}
		switch state {
		case "obsolete":
			return false, w.closeDisposition(payload, record.CloseObsolete, "The exact choice or the approval package changed while the close waited.")
		case "waiting":
			return false, closeWait(payload, *guard, "")
		case "ready":
			if payload.ExactClose == nil || basis.FirstGuard != nil || id.ReadSeq == basis.LastSeq && !id.ExactGuarded {
				return false, closeWait(payload, *guard, "")
			}
		default:
			return false, fmt.Errorf("Dispatch returned unknown close guard state %q for %s", state, guard.AskID)
		}
		attempt.ExactGuarded = true
	} else {
		if window.hazard != "" || basis.OtherExactActivity || id != nil && basis.FirstGuard != nil {
			return false, w.closeDisposition(payload, record.CloseObsolete, "The close basis changed after Legion queued the close, and there is no original exact-offer guard.")
		}
		if id == nil {
			attempt.WriteID = uuid.NewString()
		}
	}
	return w.sendClose(ctx, row, payload, shown, client, attempt)
}

func closeSuperseded(payload record.StatusWrite) bool {
	return payload.Superseded || payload.ExactClose != nil && payload.ExactClose.Superseded
}

func (w *markedStatusAttempt) cancelClose(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, head int64) error {
	if w.id == nil || head > w.id.ReadSeq {
		return nil
	}
	if err := intake.FenceOwnWrite(ctx, w.r.dispatch, outboxOwnWrite(row, w.id.ReadSeq, payload.Status)); err != nil {
		return fmt.Errorf("fence the superseded close of %s: %v", row.Issue, err)
	}
	return fmt.Errorf("fenced the superseded close of %s at sequence %d and still owe its outcome", row.Issue, w.id.ReadSeq)
}

func (w *markedStatusAttempt) closeLanded(ctx context.Context, row record.OutboxRow, payload record.StatusWrite) error {
	w.r.log.Info("outbox found its marked close landed", "row", row.ID, "kind", row.Kind,
		"issue", row.Issue, "write_id", w.id.WriteID, "seq", w.id.ReadSeq)
	wanted, err := closeStands(ctx, w.r, row, payload)
	if err != nil {
		return err
	}
	if closeSuperseded(payload) || !wanted {
		return w.closeDisposition(payload, record.CloseSupersededLanded,
			fmt.Sprintf("Dispatch closed %s with Legion's write %s before Legion superseded that close.", row.Issue, w.id.WriteID))
	}
	if reason := closeReason(payload); reason.Refused != nil {
		return &statusWriteFailure{err: reason.Refused, wrote: statusWrites{status: true, reason: reason.Posted}}
	}
	return nil
}

func (w *markedStatusAttempt) closeDisposition(payload record.StatusWrite, kind record.CloseDispositionKind, detail string) *record.CloseDisposition {
	d := &record.CloseDisposition{Kind: kind, Detail: detail, Landed: kind == record.CloseSupersededLanded}
	if w.id != nil {
		d.WriteID, d.Guard = w.id.WriteID, w.id.ExactGuard
	}
	if d.Guard == nil && payload.ExactClose != nil {
		d.Guard = &payload.ExactClose.Guard
	}
	return d
}

func (w *markedStatusAttempt) closeIssue(ctx context.Context, key string) (dispatch.Issue, error) {
	shown, err := w.r.dispatch.IssueRow(ctx, key)
	if err != nil {
		return dispatch.Issue{}, fmt.Errorf("read Dispatch issue %s for its marked close: %v", key, err)
	}
	if shown.Key != key || shown.LastSeq < 1 || shown.Status == "" {
		return dispatch.Issue{}, fmt.Errorf("Dispatch did not identify the status and sequence of %s for its marked close", key)
	}
	return shown, nil
}

func closeReason(payload record.StatusWrite) record.CloseReason {
	if payload.ExactClose != nil {
		return record.CloseReason{Posted: payload.ExactClose.ReasonPosted, Refused: payload.ExactClose.ReasonRefused}
	}
	if payload.CloseReason != nil {
		return *payload.CloseReason
	}
	return record.CloseReason{}
}

func (w *markedStatusAttempt) keepCloseReason(ctx context.Context, row record.OutboxRow, payload *record.StatusWrite) error {
	reason := record.CloseReason{Posted: true}
	if err := w.r.message(ctx, row, record.MessagePost{Body: payload.Reason}); err != nil {
		refusal, permanent := dispatch.PermanentRefusal(err)
		if !permanent || dispatch.NoRoute(err) {
			return fmt.Errorf("post the reason of the marked close of %s: %v", row.Issue, err)
		}
		reason.Posted = false
		reason.Refused = &dispatch.Error{Status: refusal.Status, Code: refusal.Code, Message: storetext.FarSideError(refusal.Message)}
	}
	if err := store.Transact(ctx, w.r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.r.records.KeepCloseReason(ctx, tx, row, reason)
	}); err != nil {
		return err
	}
	payload.CloseReason = &reason
	return nil
}

func closeWait(payload record.StatusWrite, guard dispatch.ExactCloseGuard, detail string) *heldExactClose {
	reason := closeReason(payload)
	return &heldExactClose{wait: record.ExactCloseWait{Guard: guard, ReasonPosted: reason.Posted, ReasonRefused: reason.Refused}, detail: detail}
}

var errCloseNotSent = errors.New("the marked close no longer has a writable lease or attempt")

func (w *markedStatusAttempt) sendClose(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, shown dispatch.Issue, client exactCloseClient, attempt record.StatusWriteID) (bool, error) {
	var sent bool
	err := w.r.ownWrite(ctx, row, shown, payload.Status, func(err error) bool {
		return errors.Is(err, errCloseNotSent) || sent && markedUnlanded(err)
	}, func() error {
		var kept bool
		err := store.TransactScoped(ctx, w.r.pool, "prepare a marked close", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			issue, err := w.r.records.Issue(ctx, tx, row.Issue)
			if err != nil || !exactCloseStands(issue, payload) {
				return err
			}
			kept, err = w.r.records.PutStatusWriteAttempt(ctx, tx, attempt, row.LeaseToken)
			return err
		})
		if err != nil {
			return err
		}
		if !kept {
			return errCloseNotSent
		}
		w.id, sent = &attempt, true
		if attempt.ExactGuarded {
			_, err = client.CloseMarkedAtExactBasis(ctx, shown, *attempt.ExactGuard, attempt.WriteID, attempt.KeyRound)
		} else {
			_, err = w.r.dispatch.SetStatusMarked(ctx, shown, payload.Status, attempt.WriteID, attempt.KeyRound)
		}
		return err
	})
	if errors.Is(err, errOwnWriteFenced) {
		return true, nil
	}
	if !sent {
		return false, fmt.Errorf("prepare the marked close of %s at sequence %d: %v", row.Issue, shown.LastSeq, err)
	}
	return w.closeAnswer(ctx, row, payload, err)
}

func (w *markedStatusAttempt) closeAnswer(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, err error) (bool, error) {
	if err == nil {
		landed, readErr := w.confirmClose(ctx, row)
		if readErr != nil {
			return false, readErr
		}
		if landed {
			return false, w.closeLanded(ctx, row, payload)
		}
		return false, fmt.Errorf("Dispatch acknowledged the marked close of %s with write %s, and its event is still unread", row.Issue, w.id.WriteID)
	}
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Status == http.StatusConflict && refusal.Echoed {
		switch refusal.Code {
		case "ISSUE_CHANGED":
			return true, nil
		case dispatch.ParentContended:
			return false, w.retryCloseAfterParentContention(ctx, row, refusal)
		case dispatch.ExactOfferOpen:
			return false, w.closeBlocked(ctx, row, payload, err)
		case dispatch.ExactCloseStale:
			if w.id.ExactGuarded {
				return false, w.closeDisposition(payload, record.CloseObsolete, "Dispatch refused the saved exact close guard as obsolete.")
			}
		}
	}
	if dispatch.NoRouteAtV2(err) || dispatch.VerdictOf(err) != dispatch.Refused ||
		refusal != nil && (refusal.Code == dispatch.IdempotencyKeyReused || refusal.Code == dispatch.WriteIDTaken ||
			refusal.Code == "INVALID_JSON" || w.id.ExactGuarded && refusal.Code == "INVALID_ISSUE") {
		return false, fmt.Errorf("marked close of %s with write %s at sequence %d: %v", row.Issue, w.id.WriteID, w.id.ReadSeq, err)
	}
	if _, permanent := dispatch.PermanentRefusal(err); permanent {
		return false, w.closeDisposition(payload, record.CloseRefused, fmt.Sprintf("Dispatch refused the marked close of %s: %v", row.Issue, err))
	}
	return false, fmt.Errorf("marked close of %s with write %s at sequence %d: %v", row.Issue, w.id.WriteID, w.id.ReadSeq, err)
}

func (w *markedStatusAttempt) retryCloseAfterParentContention(ctx context.Context, row record.OutboxRow, refusal *dispatch.Error) error {
	attempt := *w.id
	var bumped bool
	err := store.Transact(ctx, w.r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		bumped, err = w.r.records.BumpExactCloseKey(ctx, tx, attempt, row.LeaseToken)
		return err
	})
	if err != nil {
		return err
	}
	if !bumped {
		return errCloseNotSent
	}
	return fmt.Errorf("Dispatch refused the marked close of %s at sequence %d without writing. Write %s will retry under key round %d: %w",
		row.Issue, attempt.ReadSeq, attempt.WriteID, attempt.KeyRound+1, refusal)
}

func (w *markedStatusAttempt) closeBlocked(ctx context.Context, row record.OutboxRow, payload record.StatusWrite, err error) error {
	blocked, ok := dispatch.BlockedExactClose(err)
	if !ok || !blocked.ValidFor(row.Issue) {
		return fmt.Errorf("Dispatch did not identify the blocker of the marked close of %s at sequence %d", row.Issue, w.id.ReadSeq)
	}
	if original := w.id.ExactGuard; original != nil {
		if blocked != *original {
			return closeWait(payload, *original, fmt.Sprintf("Dispatch's close refusal named ask %s at sequence %d. The close keeps its original guard for ask %s",
				blocked.AskID, w.id.ReadSeq, original.AskID))
		}
		return closeWait(payload, *original, "")
	}
	attempt := *w.id
	attempt.ExactBasis, attempt.ExactGuard = "offer", &blocked
	var kept bool
	if err := store.Transact(ctx, w.r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		kept, err = w.r.records.PutStatusWriteAttempt(ctx, tx, attempt, row.LeaseToken)
		return err
	}); err != nil {
		return err
	}
	if !kept {
		return errCloseNotSent
	}
	return closeWait(payload, blocked, fmt.Sprintf("Dispatch's locked basis at sequence %d showed no offer, and the close refusal identified ask %s",
		w.id.ReadSeq, blocked.AskID))
}

func (w *markedStatusAttempt) confirmClose(ctx context.Context, row record.OutboxRow) (bool, error) {
	id, err := w.identity(ctx, row)
	if err != nil {
		return false, err
	}
	if id != nil && id.WriteID == w.id.WriteID && id.MatchedSeq != 0 {
		return true, nil
	}
	shown, err := w.closeIssue(ctx, row.Issue)
	if err != nil {
		return false, err
	}
	window, err := w.closeWindow(ctx, row.Issue, w.id.ReadSeq, shown.LastSeq, nil)
	return window.landed, err
}

type closeWindowEvidence struct {
	landed bool
	hazard string
}

type closeWindowBasis struct {
	first        *dispatch.ExactCloseGuard
	writer       string
	publications []dispatch.DocumentPublication
}

type closeIssueEvent struct {
	ID      int64           `json:"id"`
	Issue   string          `json:"issue_key"`
	Seq     int64           `json:"seq"`
	Type    string          `json:"type"`
	Actor   dispatch.Actor  `json:"actor"`
	Payload json.RawMessage `json:"payload"`
}

func (w *markedStatusAttempt) closeWindow(ctx context.Context, issue string, since, head int64, basis *closeWindowBasis) (closeWindowEvidence, error) {
	var evidence closeWindowEvidence
	if since < 0 || head < since {
		return evidence, fmt.Errorf("invalid event bounds for %s's marked close: %d through %d", issue, since, head)
	}
	project, _, _ := strings.Cut(issue, "-")
	for seq := since; seq < head; {
		after := seq
		page, err := w.r.dispatch.EventsPage(ctx, issue, seq)
		if err != nil {
			return closeWindowEvidence{}, fmt.Errorf("read the close event window of %s after %d through %d: %v", issue, seq, head, err)
		}
		for _, raw := range page.Events {
			var event closeIssueEvent
			if err := json.Unmarshal(raw, &event); err != nil {
				return closeWindowEvidence{}, fmt.Errorf("decode a close event of %s after %d: %v", issue, seq, err)
			}
			if event.Seq > head {
				break
			}
			body := bytes.TrimSpace(event.Payload)
			if event.Issue != issue || event.Seq != seq+1 || event.ID <= 0 || event.Type == "" || len(body) == 0 || body[0] != '{' {
				return closeWindowEvidence{}, fmt.Errorf("incomplete event window for the close of %s: expected its event at %d, got %s at %d", issue, seq+1, event.Issue, event.Seq)
			}
			seq = event.Seq
			if intake.IsIssueEvent(event.Type) {
				fact, _, err := intake.DecodeDispatchEvent(project, issue, raw)
				if err != nil {
					return closeWindowEvidence{}, fmt.Errorf("decode the status of %s at sequence %d for its close: %v", issue, seq, err)
				}
				changed, ok := fact.(intake.DispatchIssue)
				if !ok || changed.Status == "" || event.Type == "issue.closed" && changed.Status != record.DoneStatus {
					return closeWindowEvidence{}, fmt.Errorf("invalid issue status event for the close of %s at sequence %d", issue, seq)
				}
				if w.id != nil && changed.WriteID == w.id.WriteID {
					if event.Type != "issue.closed" || seq <= w.id.ReadSeq {
						return closeWindowEvidence{}, fmt.Errorf("the marked close UUID of %s appears on an incompatible event at sequence %d", issue, seq)
					}
					evidence.landed = true
				}
			}
			if basis != nil {
				benign, err := benignCloseEvent(event, basis)
				if err != nil {
					return closeWindowEvidence{}, fmt.Errorf("classify a close event of %s at sequence %d: %v", issue, seq, err)
				}
				if !benign && evidence.hazard == "" {
					evidence.hazard = event.Type
				}
			}
		}
		if seq < head && (!page.More || page.Last != seq || seq == after) {
			return closeWindowEvidence{}, fmt.Errorf("incomplete event window for the close of %s: reached %d of %d", issue, seq, head)
		}
	}
	return evidence, nil
}

func benignCloseEvent(event closeIssueEvent, basis *closeWindowBasis) (bool, error) {
	switch event.Type {
	case "artifact.created", "artifact.version":
		return closeWaitPublicationMatches(event, basis)
	case "comment.created", "message.created":
		var post struct {
			ID    string `json:"id"`
			Issue string `json:"issue_key"`
			Body  string `json:"body"`
		}
		if err := json.Unmarshal(event.Payload, &post); err != nil {
			return false, err
		}
		id, err := uuid.Parse(post.ID)
		if err != nil || id == uuid.Nil || post.Issue != event.Issue || post.Body == "" {
			return false, fmt.Errorf("invalid %s payload for its issue", event.Type)
		}
		return true, nil
	case "ask.opened":
		var opened struct {
			ID    string `json:"id"`
			Issue string `json:"issue_key"`
			State string `json:"state"`
			Kind  string `json:"kind"`
		}
		if err := json.Unmarshal(event.Payload, &opened); err != nil {
			return false, err
		}
		id, err := uuid.Parse(opened.ID)
		if err != nil || id == uuid.Nil || opened.Issue != event.Issue || opened.State != "open" ||
			(opened.Kind != "approval" && opened.Kind != "question") {
			return false, errors.New("invalid ask.opened payload for its issue")
		}
		return basis.first != nil && opened.ID == basis.first.AskID, nil
	default:
		return false, nil
	}
}

func closeWaitPublicationMatches(event closeIssueEvent, basis *closeWindowBasis) (bool, error) {
	if len(basis.publications) == 0 || basis.writer == "" || event.Actor.Kind != "session" || event.Actor.ID != basis.writer {
		return false, nil
	}
	type version struct {
		Number int `json:"number"`
	}
	var payload struct {
		ArtifactID string  `json:"artifact_id"`
		Name       string  `json:"name"`
		Version    version `json:"version"`
		Artifact   struct {
			ID       string    `json:"id"`
			Issue    string    `json:"issue_key"`
			Name     string    `json:"name"`
			Slug     string    `json:"slug"`
			Versions []version `json:"versions"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return false, err
	}
	id, number, name := payload.ArtifactID, payload.Version.Number, payload.Name
	if event.Type == "artifact.created" {
		a := payload.Artifact
		if a.Issue != event.Issue || a.Slug != record.CloseWaitDocumentSlug || len(a.Versions) != 1 {
			return false, nil
		}
		id, number, name = a.ID, a.Versions[0].Number, a.Name
	}
	if id == "" || number <= 0 || name != record.CloseWaitDocumentName {
		return false, nil
	}
	for _, document := range basis.publications {
		if document.Issue == event.Issue && document.ArtifactID == id && document.Version == number && document.Writer == event.Actor.ID {
			return true, nil
		}
	}
	return false, nil
}
