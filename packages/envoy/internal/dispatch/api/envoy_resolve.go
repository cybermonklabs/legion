package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
)

var errStaleResolution = errors.New("listener resolution is stale")

const resolutionAttempts = 2

func resolveThenLock[R, T any](
	ctx context.Context,
	resolve func(context.Context) (R, error),
	write func(context.Context, R) (T, error),
	stale error,
) (T, error) {
	var zero T
	for range resolutionAttempts {
		resolved, err := resolve(ctx)
		if err != nil {
			return zero, err
		}
		result, err := write(ctx, resolved)
		if !errors.Is(err, errStaleResolution) {
			return result, err
		}
	}
	return zero, stale
}

func (s *server) resolveDeliveryTarget(ctx context.Context, writer postWriter, route model.Route, delivery string) deliveryTarget {
	var role legionRole
	var known bool
	if route.Kind == "role" {
		var reached bool
		var reachErr error
		role, known, reached, reachErr = s.roleReach(ctx, writer, route.ID)
		if reachErr != nil {
			slog.Warn("dispatch: a read the writer rule of a Legion role needs failed; the attempt is left to the next pass",
				"role", route.ID, "writer", writer.author.ID, "error", reachErr)
			return deliveryTarget{resolveError: storeReadPrefix + reachErr.Error(), reachHeld: true}
		}
		if !reached {
			return deliveryTarget{resolveError: listenerwire.NoRoleHolderError(route.ID), reachHeld: true}
		}
	}
	if s.deps.Envoy == nil {
		return deliveryTarget{resolveError: listenerNotConfiguredText}
	}
	var target dispatchenvoy.Session
	var err error
	if route.Kind == "role" {
		target, err = s.deps.Envoy.Role(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
			return s.unheldRoleTarget(ctx, role, known, deliveryTarget{resolveError: deliveryErrorText(err)}, dispatchenvoy.RoleAnswers(err))
		}
	} else {
		target, err = s.deps.Envoy.SessionIncludingStopped(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNotFound) {
			return unknownSessionTarget(route.ID, err)
		}
	}
	if err != nil {
		return deliveryTarget{resolveError: deliveryErrorText(err)}
	}
	if target.State == dispatchenvoy.StateGone {
		answer := deliveryTarget{
			sessionID: target.SessionID, title: target.Title, resolveError: contracts.NoLiveSession + " " + target.SessionID,
		}
		if route.Kind == "role" {
			return s.unheldRoleTarget(ctx, role, known, answer, false)
		}
		return answer
	}
	if !advertisesDelivery(target, delivery) {
		return deliveryTarget{sessionID: target.SessionID, title: target.Title,
			resolveError: modeRefusalText(target.SessionID, target.Title, delivery)}
	}
	return deliveryTarget{sessionID: target.SessionID, title: target.Title}
}

func modeRefusalText(sessionID, title, delivery string) string {
	return fmt.Sprintf("session %s (%s) does not advertise %s", sessionID, title, delivery)
}

type postWriter struct {
	author               model.Actor
	issueKey, artifactID *string
}

type deliveryTarget struct {
	sessionID, title, resolveError string
	redirect                       *handoffRedirect[deliveryTarget]
	// reachHeld marks a resolveError the writer rule of a Legion role gave: the writer may not
	// reach the role's project, or a read that rule needs did not answer. Nothing of the post goes
	// to the role, whichever path sends it (prepareDeliveryAudience).
	reachHeld bool
}

type handoffRedirect[A any] struct {
	keepForRole    string
	listenerAnswer A
}

func unknownSessionTarget(sessionID string, err error) deliveryTarget {
	answer := deliveryTarget{sessionID: sessionID, resolveError: contracts.NoLiveSession + " " + sessionID}
	if !dispatchenvoy.HandsOff(err) {
		return answer
	}
	return deliveryTarget{sessionID: sessionID, redirect: &handoffRedirect[deliveryTarget]{listenerAnswer: answer}}
}

func (s *server) unheldRoleTarget(ctx context.Context, role legionRole, known bool, answer deliveryTarget, answers bool) deliveryTarget {
	if !known {
		return answer
	}
	if answers {
		return deliveryTarget{redirect: &handoffRedirect[deliveryTarget]{keepForRole: role.token, listenerAnswer: answer}}
	}
	return s.keptForRole(ctx, role, answer)
}

// roleReach says whether the writer may reach the role's project. A read it needs fails with an
// error, which a caller tells apart from a refusal: a refusal is the role's no-holder answer and
// ends the send, where a read that failed is a fault of this pass, so the attempt is left to the
// next one (retryableDeliveryFailure over storeReadPrefix).
func (s *server) roleReach(ctx context.Context, writer postWriter, token string) (role legionRole, known, reached bool, err error) {
	role, ok := cutLegionRole(token)
	if !ok {
		return legionRole{}, false, true, nil
	}
	project, held, err := s.projectOfRole(ctx, role)
	if err != nil {
		return role, false, false, fmt.Errorf("read the project of Legion role %s: %w", token, err)
	}
	known = held || role.issue != ""
	if !held {
		return role, known, true, nil
	}
	sees, err := s.writerSeesProject(ctx, writer, project)
	if err != nil {
		return role, known, false, fmt.Errorf("read whether the writer of a post to Legion role %s sees its project: %w", token, err)
	}
	return role, known, sees, nil
}

// pinnedRoleRefusal judges a role target whose attempt already names a session, so a retry asks
// again what the first send asked: may this writer reach the role's project.
func (s *server) pinnedRoleRefusal(ctx context.Context, writer postWriter, target string) (string, bool, error) {
	token, ok := strings.CutPrefix(target, "role:")
	if !ok {
		return "", false, nil
	}
	_, _, reached, err := s.roleReach(ctx, writer, token)
	if err != nil {
		return "", false, err
	}
	if reached {
		return "", false, nil
	}
	return listenerwire.NoRoleHolderError(token), true, nil
}

type legionRole struct {
	token, project, issue, role string
}

func cutLegionRole(token string) (legionRole, bool) {
	if project, ok := legionclaim.CutControllerToken(token); ok {
		return legionRole{token: token, project: project}, true
	}
	project, issue, role, ok := legionclaim.CutClaimToken(token)
	if !ok {
		return legionRole{}, false
	}
	return legionRole{token: token, project: project, issue: issue, role: role}, true
}

func (s *server) projectOfRole(ctx context.Context, role legionRole) (string, bool, error) {
	if role.issue == "" {
		return legion.ControllerProject(ctx, s.deps.Store.Pool, role.project)
	}
	project, ok := contracts.IssueProject(role.issue)
	if !ok {
		return "", false, nil
	}
	var held bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `select exists (select 1 from projects where key = $1)`, project).Scan(&held); err != nil {
		return "", false, fmt.Errorf("read whether Dispatch holds project %s: %w", project, err)
	}
	return project, held, nil
}

func (s *server) writerSeesProject(ctx context.Context, writer postWriter, project string) (bool, error) {
	viewer, err := access.RecordedViewer(ctx, s.deps.Store.Pool, writer.author)
	if err != nil {
		return false, fmt.Errorf("read what writer %s sees: %w", writer.author.ID, err)
	}
	if viewer.All || slices.Contains(viewer.Sees, project) {
		return true, nil
	}
	posted, err := s.postProject(ctx, writer)
	if err != nil {
		return false, fmt.Errorf("read the project of the post of writer %s: %w", writer.author.ID, err)
	}
	return posted == project, nil
}

func (s *server) postProject(ctx context.Context, writer postWriter) (string, error) {
	switch {
	case writer.issueKey != nil:
		project, _ := contracts.IssueProject(*writer.issueKey)
		return project, nil
	case writer.artifactID != nil:
		var project *string
		if err := s.deps.Store.Pool.QueryRow(ctx, `select project_key from artifacts where id = $1`,
			*writer.artifactID).Scan(&project); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		return deref(project), nil
	}
	return "", nil
}

func (s *server) keptForRole(ctx context.Context, role legionRole, answer deliveryTarget) deliveryTarget {
	if !s.roleKnown(ctx, role) {
		return answer
	}
	return deliveryTarget{redirect: &handoffRedirect[deliveryTarget]{keepForRole: role.token, listenerAnswer: answer}}
}

func (s *server) roleKnown(ctx context.Context, role legionRole) bool {
	if role.issue == "" {
		return true
	}
	record, err := legion.ReadClaimRecord(ctx, s.deps.Store.Pool, role.issue, role.role)
	if err != nil {
		slog.Warn("dispatch: read the claim of a role with no live holder", "role", role.token, "error", err)
		return true
	}
	return record.IssueHeld && (!record.DaemonNamed || record.DaemonToken == role.project) &&
		(record.Claimed || slices.Contains(legionclaim.Roles, role.role))
}

func advertisesDelivery(target dispatchenvoy.Session, delivery string) bool {
	if target.State == dispatchenvoy.StateStopped && len(target.Capabilities) == 0 {
		return true
	}
	return hasCapability(target.Capabilities, delivery)
}

func hasCapability(capabilities []string, value string) bool {
	for _, capability := range capabilities {
		if capability == value {
			return true
		}
	}
	return false
}

const listenerNotConfiguredText = "envoy listener: ENVOY_URL is not configured"

const listenerUnreachablePrefix = "envoy listener: "

const listenerAnsweredPrefix = "envoy listener answered: "

const listenerAccountTokenPrefix = "envoy listener account token: "

// storeReadPrefix begins the failure of an attempt that a read of Dispatch's own store did not
// answer, so nothing is known of the target yet: the next pass asks again
// (retryableDeliveryFailure).
const storeReadPrefix = "dispatch store: "

func deliveryErrorText(err error) string {
	reason := strings.TrimPrefix(err.Error(), "envoy listener unavailable: ")
	switch {
	case errors.Is(err, dispatchenvoy.ErrAccountToken):
		return listenerAccountTokenPrefix + err.Error()
	case errors.Is(err, dispatchenvoy.ErrUnreachable):
		return listenerUnreachablePrefix + reason
	case errors.Is(err, dispatchenvoy.ErrUnavailable):
		return listenerAnsweredPrefix + reason
	}
	return err.Error()
}

const listenerTakeoverWindow = 12 * time.Second

func retryableDeliveryFailure(failure string) bool {
	switch {
	case failure == listenerNotConfiguredText:
		return false
	case failure == receiptTimeoutText,
		failure == storeUnconfirmedText,
		strings.HasPrefix(failure, listenerUnreachablePrefix),
		strings.HasPrefix(failure, listenerAccountTokenPrefix),
		strings.HasPrefix(failure, storeReadPrefix),
		strings.HasPrefix(failure, contracts.NoLiveSession):
		return true
	}
	return false
}

type attemptClaim struct {
	attempt   int
	claimedAt time.Time
}

func deliveryOutcome(deliveryError string, queued bool) (string, *string) {
	switch {
	case deliveryError != "":
		return model.DeliveryStateFailed, &deliveryError
	case queued:
		return model.DeliveryStateQueued, nil
	}
	return model.DeliveryStateSent, nil
}

func receiptError(failure *string) string {
	if failure == nil {
		return ""
	}
	return *failure
}

func settleDeliveryAttempt[T any](
	ctx context.Context,
	s *server,
	reported T,
	settle func(context.Context, pgx.Tx) (T, error),
	answered func(context.Context, pgx.Tx) (row T, mine bool, replyID *string, err error),
	receiptOf func(T) model.Event,
	stated func(b *store.WriteBatch, attempt T) error,
) (T, error) {
	var zero T
	tx, err := s.beginDeliverySettlement(ctx)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback(ctx)
	if err := s.deps.Events.LockOwners(ctx, tx, receiptOf(reported)); err != nil {
		return zero, err
	}
	var attempt T
	wrote := false
	if settle != nil {
		attempt, err = settle(ctx, tx)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return zero, err
		}
		wrote = err == nil
	}
	if !wrote {
		settled, mine, replyID, err := answered(ctx, tx)
		if err != nil {
			return zero, err
		}
		if !mine || replyID == nil {
			if err := tx.Commit(ctx); err != nil {
				return zero, err
			}
			return settled, nil
		}
		attempt = settled
	}
	var event model.Event
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		if err := s.deps.Events.QueueAppend(b, receiptOf(attempt), func(written model.Event) { event = written }); err != nil {
			return err
		}
		if stated == nil || !wrote {
			return nil
		}
		return stated(b, attempt)
	}); err != nil {
		return zero, err
	}
	if err := tx.Commit(ctx); err != nil {
		return zero, err
	}
	s.publish(ctx, event)
	return attempt, nil
}
