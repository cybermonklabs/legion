package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// ForceStart carries only a persisted request's identity until PrepareForceStart
// reads its authority. No actor, scope or force bit from an event grants permission.
type ForceStart struct {
	Issue      string
	RequestID  string
	RequestSeq int64
	Request    *dispatch.ForceStartRequest
	Target     ForceStartFence
	Root       ForceStartFence
	Prepared   bool
	Refusal    *Refusal
}

func (f ForceStart) namedIssue() (string, bool) { return f.Issue, true }

// ForceStartFence captures relationships as well as generation. A child's own
// TreeGeneration is not the owning root's current TreeRun.
type ForceStartFence struct {
	Present    bool
	Key        string
	Generation uint64
	TreeRun    uint64
	Tree       string
	Parent     string
}

func ForceStartFenceOf(issue *record.Issue) ForceStartFence {
	if issue == nil {
		return ForceStartFence{}
	}
	parent := ""
	if issue.Parent != nil {
		parent = *issue.Parent
	}
	return ForceStartFence{true, issue.Key, issue.Generation, issue.TreeRun(), issue.Tree, parent}
}

func ForceStartRefusal(code, message string) *Refusal {
	return &Refusal{Status: http.StatusConflict, Code: code, Message: message}
}

// PrepareForceStart serves both durable intake and the direct daemon route. It
// reads replay first, then snapshots local fences, then reads Dispatch outside
// the fact lock. Its caller bounds this entire preparation. A transport failure
// is an error, never a fabricated prerequisite refusal.
func PrepareForceStart(ctx context.Context, pool store.TxPool, records record.Store, client dispatch.Client, project string, fact ForceStart) (ForceStart, error) {
	if _, err := uuid.Parse(fact.RequestID); err != nil {
		return fact, fmt.Errorf("force start requires a request uuid: %w", err)
	}
	type prepared struct {
		decision *record.ForceStartDecision
		target   *record.Issue
		root     *record.Issue
	}
	read, err := store.ReadOnly(ctx, pool, "read force start replay and fences", func(ctx context.Context, tx pgx.Tx) (prepared, error) {
		var p prepared
		var err error
		p.decision, err = records.ForceStartDecision(ctx, tx, fact.RequestID)
		if err != nil || p.decision != nil {
			return p, err
		}
		p.target, err = records.Issue(ctx, tx, fact.Issue)
		if err != nil || p.target == nil {
			return p, err
		}
		if p.target.Tree == p.target.Key {
			p.root = p.target
			return p, nil
		}
		p.root, err = records.Issue(ctx, tx, p.target.Tree)
		return p, err
	})
	if err != nil {
		return fact, err
	}
	// The handler reads this same immutable row again under the fact lock. No
	// deadline, generation or Dispatch dependency can hide it.
	if read.decision != nil {
		return ForceStart{Issue: fact.Issue, RequestID: fact.RequestID, Prepared: true}, nil
	}
	fact.Prepared = true
	fact.Target, fact.Root = ForceStartFenceOf(read.target), ForceStartFenceOf(read.root)
	if client == nil {
		return fact, errors.New("force start requires the authenticated Dispatch client")
	}
	state, err := client.ForceStartRequest(ctx, fact.Issue, fact.RequestID)
	if err != nil {
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Status == http.StatusNotFound && refusal.Code == "FORCE_START_REQUEST_NOT_FOUND" {
			fact.Refusal = ForceStartRefusal("FORCE_START_REQUEST_NOT_FOUND", "Dispatch holds no authorized Force start request for this issue")
			return fact, nil
		}
		return fact, err
	}
	request := state.Request
	if request.RequestID != fact.RequestID || request.Issue != fact.Issue || request.Project != project || !strings.HasPrefix(fact.Issue, project+"-") || fact.RequestSeq != 0 && request.LastSeq != fact.RequestSeq {
		fact.Refusal = ForceStartRefusal("FORCE_START_REQUEST_FOREIGN", "the persisted Force start request does not name this project, issue and event")
		return fact, nil
	}
	if request.LastSeq <= 0 || request.Actor.Kind != "user" || request.Actor.ID == "" || !slices.Contains(request.Scopes, "force-start") || request.CreatedAt.IsZero() || !request.Deadline.After(request.CreatedAt) {
		fact.Refusal = ForceStartRefusal("FORCE_START_UNAUTHORIZED", "the persisted request has no resolved force-start authorization or canonical credential owner")
		return fact, nil
	}
	switch request.CredentialKind {
	case "cookie", "personal_token", "broker_token":
	default:
		fact.Refusal = ForceStartRefusal("FORCE_START_UNAUTHORIZED", "the persisted request has no recognized credential kind")
		return fact, nil
	}
	fact.Request = &request
	after := request.LastSeq
	if read.target != nil {
		after = min(after, read.target.LastDispatchSeq)
	}
	events, err := client.EventsAfter(ctx, fact.Issue, after)
	if err != nil {
		return fact, err
	}
	// A lifecycle event not yet applied locally is a separate fence from one
	// superseding the authorization. Unrelated edits on either side do not hold it.
	if read.target != nil && read.target.LastDispatchSeq < request.LastSeq {
		changed, err := ForceStartLifecycleChanged(events, read.target.LastDispatchSeq, request.LastSeq, read.target.HandedOver)
		if err != nil {
			return fact, err
		}
		if changed {
			fact.Refusal = ForceStartRefusal("FORCE_START_INTAKE_BEHIND", "a status, parent or Legion-label transition before this request is not applied locally")
		}
	}
	changed, err := ForceStartLifecycleChanged(events, request.LastSeq, 0, dispatch.CarriesLegionLabel(request.Labels))
	if err != nil {
		return fact, err
	}
	if changed {
		fact.Refusal = ForceStartRefusal("FORCE_START_SUPERSEDED", "a status, parent or Legion-label transition superseded this Force start request")
	}
	return fact, nil
}

// ForceStartLifecycleChanged examines every actor and tracks label membership
// from the stored raw-label baseline, including remove-then-restore. Through 0
// means the whole suffix. Comments, label order and unrelated edits do not count.
func ForceStartLifecycleChanged(events []json.RawMessage, after, through int64, handedOver bool) (bool, error) {
	for _, raw := range events {
		var event dispatchEvent
		if err := json.Unmarshal(raw, &event); err != nil {
			return false, err
		}
		if event.Seq <= after || through > 0 && event.Seq > through {
			continue
		}
		status, err := StatusChangeOf(raw)
		if err != nil {
			return false, err
		}
		if status.Changed {
			return true, nil
		}
		if !isIssueEvent(event.Type) {
			continue
		}
		var payload struct {
			Changed []string `json:"changed"`
			Labels  []string `json:"labels"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			return false, err
		}
		next := dispatch.CarriesLegionLabel(payload.Labels)
		if slices.Contains(payload.Changed, "parent") || next != handedOver {
			return true, nil
		}
		handedOver = next
	}
	return false, nil
}
