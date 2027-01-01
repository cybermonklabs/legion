package conversations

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
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
)

func (s *Server) ResolveDeliveryTarget(ctx context.Context, writer PostWriter, route model.Route, delivery string) DeliveryTarget {
	var role legionRole
	if route.Kind == "role" {
		var reached bool
		var reachErr error
		role, reached, reachErr = s.RoleReach(ctx, writer, route.ID)
		if reachErr != nil {
			slog.Warn("dispatch: a read the writer rule of a Legion role needs failed; the attempt is left to the next pass",
				"role", route.ID, "writer", writer.Author.ID, "error", reachErr)
			return DeliveryTarget{resolveError: storeReadPrefix + reachErr.Error(), reachHeld: true}
		}
		if !reached {
			return DeliveryTarget{resolveError: listenerwire.NoRoleHolderError(route.ID), reachHeld: true}
		}
	}
	if s.Deps.Envoy == nil {
		return s.unheldRoleTarget(ctx, role, DeliveryTarget{resolveError: listenerNotConfiguredText}, false)
	}
	var target dispatchenvoy.Session
	var err error
	if route.Kind == "role" {
		target, err = s.Deps.Envoy.Role(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNoRoleHolder) {
			return s.unheldRoleTarget(ctx, role, DeliveryTarget{resolveError: deliveryErrorText(err)}, true)
		}
	} else {
		target, err = s.Deps.Envoy.SessionIncludingStopped(ctx, route.ID)
		if errors.Is(err, dispatchenvoy.ErrNotFound) {
			return unknownSessionTarget(route.ID, err)
		}
	}
	if err != nil {
		return s.unheldRoleTarget(ctx, role, DeliveryTarget{resolveError: deliveryErrorText(err)}, false)
	}
	if target.State == dispatchenvoy.StateGone {
		return s.unheldRoleTarget(ctx, role, DeliveryTarget{
			sessionID: target.SessionID, title: target.Title, resolveError: contracts.NoLiveSession + " " + target.SessionID,
		}, true)
	}
	if !apiaccess.AdvertisesDelivery(target, delivery) {
		return DeliveryTarget{sessionID: target.SessionID, title: target.Title,
			resolveError: modeRefusalText(target.SessionID, target.Title, delivery)}
	}
	return DeliveryTarget{sessionID: target.SessionID, title: target.Title}
}

func modeRefusalText(sessionID, title, delivery string) string {
	return fmt.Sprintf("session %s (%s) does not advertise %s", sessionID, title, delivery)
}

type PostWriter struct {
	Author               model.Actor `json:"-" dispatch:"private"`
	IssueKey, ArtifactID *string     `json:"-" dispatch:"private"`
}

type DeliveryTarget struct {
	sessionID, title, resolveError string
	redirect                       *handoffRedirect[DeliveryTarget]
	// reachHeld marks a resolveError that Dispatch's own checks of a Legion role gave before any
	// send: the writer may not reach the role's project, the role is no Legion role that Dispatch
	// holds, or a read one of those checks needs did not answer. Nothing of the post goes to the
	// role, whichever path sends it (PrepareDeliveryAudience).
	reachHeld bool
}

type handoffRedirect[A any] struct {
	keepForRole    string
	listenerAnswer A
}

func unknownSessionTarget(sessionID string, err error) DeliveryTarget {
	answer := DeliveryTarget{sessionID: sessionID, resolveError: contracts.NoLiveSession + " " + sessionID}
	if !dispatchenvoy.HandsOff(err) {
		return answer
	}
	return DeliveryTarget{sessionID: sessionID, redirect: &handoffRedirect[DeliveryTarget]{listenerAnswer: answer}}
}

// unheldRoleTarget is where a send to a role goes when the listener named no live holder of it, or
// was not asked: answer is what the listener gave, and keeps says whether a Legion role may be
// kept for its next holder, as it may where the listener answered that nobody, or only a gone
// session, holds it. A token that is no Legion role takes answer. A Legion role that Dispatch
// does not hold (legion.HeldRoleProject) fails at once with the listener's no-holder text,
// whatever the listener's answer says of the role's project, and reachHeld holds it back from
// both the listener's role publish and the role service; a read that check needs that fails
// leaves the attempt to the next pass. A Legion role that Dispatch holds is kept (keptForRole)
// where keeps is set, and takes answer where it is not.
func (s *Server) unheldRoleTarget(ctx context.Context, role legionRole, answer DeliveryTarget, keeps bool) DeliveryTarget {
	if role.token == "" {
		return answer
	}
	_, held, err := legion.HeldRoleProject(ctx, s.Deps.Store.Pool, role.token)
	switch {
	case err != nil:
		slog.Warn("dispatch: a read of whether Dispatch holds the Legion role of a send failed; the attempt is left to the next pass",
			"role", role.token, "error", err)
		return DeliveryTarget{resolveError: storeReadPrefix + err.Error(), reachHeld: true}
	case !held:
		return DeliveryTarget{resolveError: listenerwire.NoRoleHolderError(role.token), reachHeld: true}
	case !keeps:
		return answer
	}
	return keptForRole(role, answer)
}

// roleReach says whether the writer may reach the role's project. A read it needs fails with an
// error, which a caller tells apart from a refusal: a refusal is the role's no-holder answer and
// ends the send, where a read that failed is a fault of this pass, so the attempt is left to the
// next one (retryableDeliveryFailure over storeReadPrefix).
func (s *Server) RoleReach(ctx context.Context, writer PostWriter, token string) (role legionRole, reached bool, err error) {
	role, ok := cutLegionRole(token)
	if !ok {
		return legionRole{}, true, nil
	}
	project, held, err := s.projectOfRole(ctx, role)
	if err != nil {
		return role, false, fmt.Errorf("read the project of Legion role %s: %w", token, err)
	}
	if !held {
		return role, true, nil
	}
	sees, err := s.writerSeesProject(ctx, writer, project)
	if err != nil {
		return role, false, fmt.Errorf("read whether the writer of a post to Legion role %s sees its project: %w", token, err)
	}
	return role, sees, nil
}

func init() {
	apiasks.ReachAnswersWith(func(s *core.Server) asking.Reach { return answerReach{server: &Server{Server: s}} })
}

// answerReach is the writer rule of a Legion role for the parties that an answer names.
type answerReach struct {
	server *Server
}

func (r answerReach) Reached(ctx context.Context, askID string, who model.Actor, targets []string) []string {
	return r.server.answerPartiesReached(ctx, who, askID, targets)
}

// answerPartiesReached drops from named each Legion role whose project this answer's writer does
// not see. A read it needs that fails drops nobody: the answer names the parties it named, as it
// did before this rule, rather than taking a fault of one read for a refusal.
func (s *Server) answerPartiesReached(ctx context.Context, actor model.Actor, askID string, named []string) []string {
	if len(named) == 0 {
		return named
	}
	writer := PostWriter{Author: actor}
	ask, err := s.AskReads().AskUnchecked(ctx, askID)
	if err != nil {
		slog.Warn("dispatch: read the request an answer names its parties on; every party it names stands",
			"ask", askID, "error", err)
		return named
	}
	writer.IssueKey, writer.ArtifactID = ask.IssueKey, ask.ArtifactID
	reached := slices.DeleteFunc(named, func(target string) bool {
		route, err := model.ParseRoute(target)
		if err != nil || route.Kind != "role" {
			return false
		}
		_, reached, err := s.RoleReach(ctx, writer, route.ID)
		if err != nil {
			slog.Warn("dispatch: a read the writer rule of a Legion role needs failed; the party this answer names stands",
				"ask", askID, "role", route.ID, "error", err)
			return false
		}
		return !reached
	})
	if len(reached) == 0 {
		return nil
	}
	return reached
}

// pinnedRoleRefusal judges a role target whose attempt already names a session, so a retry asks
// again what the first send asked: may this writer reach the role's project.
func (s *Server) pinnedRoleRefusal(ctx context.Context, writer PostWriter, target string) (string, bool, error) {
	token, ok := strings.CutPrefix(target, "role:")
	if !ok {
		return "", false, nil
	}
	_, reached, err := s.RoleReach(ctx, writer, token)
	if err != nil {
		return "", false, err
	}
	if reached {
		return "", false, nil
	}
	return listenerwire.NoRoleHolderError(token), true, nil
}

// resumedRoleRefusal asks again, for a role whose attempt resumes with a stored failure and no
// session, each check Dispatch makes of a Legion role before any send: the writer rule
// (pinnedRoleRefusal), then whether the role is a Legion role that Dispatch holds
// (unheldRoleTarget). A refusal is the role's no-holder answer; a read either check needs that
// fails is an error.
func (s *Server) resumedRoleRefusal(ctx context.Context, writer PostWriter, target string) (string, bool, error) {
	refused, denied, err := s.pinnedRoleRefusal(ctx, writer, target)
	if err != nil || denied {
		return refused, denied, err
	}
	token, ok := strings.CutPrefix(target, "role:")
	if !ok {
		return "", false, nil
	}
	if _, legionToken := cutLegionRole(token); !legionToken {
		return "", false, nil
	}
	_, held, err := legion.HeldRoleProject(ctx, s.Deps.Store.Pool, token)
	switch {
	case err != nil:
		return "", false, fmt.Errorf("read whether Dispatch holds Legion role %s: %w", token, err)
	case held:
		return "", false, nil
	}
	return listenerwire.NoRoleHolderError(token), true, nil
}

type legionRole struct {
	token, project, issue string
}

func cutLegionRole(token string) (legionRole, bool) {
	if project, ok := legionclaim.CutControllerToken(token); ok {
		return legionRole{token: token, project: project}, true
	}
	project, issue, _, ok := legionclaim.CutClaimToken(token)
	if !ok {
		return legionRole{}, false
	}
	return legionRole{token: token, project: project, issue: issue}, true
}

func (s *Server) projectOfRole(ctx context.Context, role legionRole) (string, bool, error) {
	if role.issue == "" {
		return legion.ControllerProject(ctx, s.Deps.Store.Pool, role.project)
	}
	project, ok := contracts.IssueProject(role.issue)
	if !ok {
		return "", false, nil
	}
	var held bool
	if err := s.Deps.Store.Pool.QueryRow(ctx, `select exists (select 1 from projects where key = $1)`, project).Scan(&held); err != nil {
		return "", false, fmt.Errorf("read whether Dispatch holds project %s: %w", project, err)
	}
	return project, held, nil
}

func (s *Server) writerSeesProject(ctx context.Context, writer PostWriter, project string) (bool, error) {
	viewer, err := access.RecordedViewer(ctx, s.Deps.Store.Pool, writer.Author)
	if err != nil {
		return false, fmt.Errorf("read what writer %s sees: %w", writer.Author.ID, err)
	}
	if viewer.All || slices.Contains(viewer.Sees, project) {
		return true, nil
	}
	posted, err := s.postProject(ctx, writer)
	if err != nil {
		return false, fmt.Errorf("read the project of the post of writer %s: %w", writer.Author.ID, err)
	}
	return posted == project, nil
}

func (s *Server) postProject(ctx context.Context, writer PostWriter) (string, error) {
	switch {
	case writer.IssueKey != nil:
		project, _ := contracts.IssueProject(*writer.IssueKey)
		return project, nil
	case writer.ArtifactID != nil:
		var project *string
		if err := s.Deps.Store.Pool.QueryRow(ctx, `select project_key from artifacts where id = $1`,
			*writer.ArtifactID).Scan(&project); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		return core.Deref(project), nil
	}
	return "", nil
}

func keptForRole(role legionRole, answer DeliveryTarget) DeliveryTarget {
	return DeliveryTarget{redirect: &handoffRedirect[DeliveryTarget]{keepForRole: role.token, listenerAnswer: answer}}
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

type AttemptClaim struct {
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
