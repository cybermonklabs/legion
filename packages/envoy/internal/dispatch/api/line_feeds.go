package api

import (
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/lonecr"
)

func lineFeedsOf(text *string) *string {
	if text == nil {
		return nil
	}
	if lined := pmdoc.LineFeeds(*text); lined != *text {
		return &lined
	}
	return text
}

// errLoneCRActorID distinguishes the new lone-CR refusal of actor.id from the existing blank-actor
// ACTOR_KIND refusal so daemon/role-holder, agent JSON upload, follower and subscriber routes can
// preserve their compatibility refusals.
var errLoneCRActorID = errors.New("actor.id holds a lone carriage return")

type loneCRActorIDError struct {
	api *apiError
}

func (e loneCRActorIDError) Error() string        { return e.api.Error() }
func (e loneCRActorIDError) Unwrap() error        { return e.api }
func (e loneCRActorIDError) Is(target error) bool { return target == errLoneCRActorID }

func newLoneCRFieldError(code apicode.Code, field string) *apiError {
	return errorf(code, "%s holds a lone carriage return; remove the lone carriage return", field)
}

// writeAPIError answers err for a helper that holds no server: a refusal (*apiError) under its
// own code, and anything else as writeHandlerError answers an error it does not know, 500
// INTERNAL_ERROR with the fault logged. Holding no server, it logs to the default logger, which is
// where a server built with no Deps.Logger writes too (server.log).
func writeAPIError(w http.ResponseWriter, r *http.Request, err error) {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		writeError(w, r, apiErr.code, apiErr.message)
		return
	}
	writeError(w, r, apicode.InternalError, "internal server error")
	args := []any{"error", docs.LoggedFault(err)}
	if route := accesslog.RouteOf(r.Context()); route != "" {
		args = append(args, "route", route)
	}
	slog.Error("dispatch: API handler failed", args...)
}

func loneCRActorIDRefusal(supplied *model.Actor) error {
	if supplied == nil || supplied.Kind != "session" || strings.TrimSpace(supplied.ID) == "" {
		return nil
	}
	if !lonecr.HoldsALoneCR(supplied.ID) {
		return nil
	}
	return loneCRActorIDError{api: newLoneCRFieldError(apicode.ActorKind, "actor.id")}
}

// loneCRActSessionRefusal refuses value, the acting session a write names in field, where it holds
// a lone carriage return, unless it names a session other than provenSession, the one the
// credential proved, whose existing refusal is ACTOR_SESSION_MISMATCH. An empty provenSession
// refuses every lone-CR value: a write that never compares the named session with the
// credential's, such as an ask answer or decline that changes nothing (unchangedAnswerActSession).
func loneCRActSessionRefusal(field, value, provenSession string) error {
	if !lonecr.HoldsALoneCR(value) {
		return nil
	}
	if named := strings.TrimSpace(value); provenSession != "" && named != "" && named != provenSession {
		return nil
	}
	return newLoneCRFieldError(apicode.ActSessionInput, field)
}

func loneCRFollowerRefusal(sent string) error {
	if !lonecr.HoldsALoneCR(sent) {
		return nil
	}
	return newLoneCRFieldError(apicode.FollowerInput, "session_id")
}

func loneCRLabelsRefusal(field string, values []string) error {
	if !slices.ContainsFunc(values, lonecr.HoldsALoneCR) {
		return nil
	}
	if _, err := normalizeIssueLabels(values); err != nil {
		return nil
	}
	return newLoneCRFieldError(apicode.LabelsInput, field)
}

func loneCRExternalLinkRefusal(links []model.ExternalLink) error {
	hasLoneCR := false
	for _, link := range links {
		if err := validateExternalURL(link.URL); err != nil {
			return nil
		}
		if lonecr.HoldsALoneCR(link.URL) {
			hasLoneCR = true
		}
	}
	if !hasLoneCR {
		return nil
	}
	return newLoneCRFieldError(apicode.InvalidURL, "external_links.url")
}

func loneCRFixCheckRefusal(fixCheck *string) error {
	if fixCheck == nil || !lonecr.HoldsALoneCR(*fixCheck) {
		return nil
	}
	return newLoneCRFieldError(apicode.StepInput, "fix_check")
}

func loneCRArtifactNameRefusal(name string) error {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || !lonecr.HoldsALoneCR(name) {
		return nil
	}
	if newArtifactNameRefusal(trimmed) != nil {
		return nil
	}
	return newLoneCRFieldError(apicode.InvalidArtifact, "name")
}

func loneCRSessionGroupNameRefusal(name string) error {
	if strings.TrimSpace(name) == "" || !lonecr.HoldsALoneCR(name) {
		return nil
	}
	return newLoneCRFieldError(apicode.SessionGroupInput, "name")
}

func loneCRSessionGroupSessionsRefusal(field string, values []string) error {
	hasLoneCR := false
	for _, value := range values {
		if strings.TrimSpace(value) == "" {
			return nil
		}
		if lonecr.HoldsALoneCR(value) {
			hasLoneCR = true
		}
	}
	if !hasLoneCR {
		return nil
	}
	return newLoneCRFieldError(apicode.SessionGroupInput, field)
}

func loneCRDeployRefusal(url string, configFingerprint *string) error {
	if lonecr.HoldsALoneCR(url) {
		return newLoneCRFieldError(apicode.DeployInput, "url")
	}
	if configFingerprint != nil && validDeployFingerprint(*configFingerprint) && lonecr.HoldsALoneCR(*configFingerprint) {
		return newLoneCRFieldError(apicode.DeployInput, "config_fingerprint")
	}
	return nil
}

func loneCRDeliverySettingsRefusal(input *deliverySettingsInput) error {
	if _, _, err := parseSourceRepo(input.DeployRepo); err != nil {
		return nil
	}
	for _, required := range []struct {
		name  string
		value string
	}{
		{"deploy_workflow_path", input.DeployWorkflowPath},
		{"pr_checks_workflow_path", input.PRChecksWorkflowPath},
	} {
		if strings.TrimSpace(required.value) == "" {
			continue
		}
		if lonecr.HoldsALoneCR(required.value) {
			return newLoneCRFieldError(apicode.DeliverySettingsInput, required.name)
		}
	}
	for _, optional := range []struct {
		name  string
		value *string
	}{
		{"production_apply_step_name", input.ProductionApplyStepName},
		{"staging_e2e_job_name", input.StagingE2EJobName},
		{"staging_apply_job_name", input.StagingApplyJobName},
		{"pr_checks_rollup_job_name", input.PRChecksRollupJobName},
	} {
		if optional.value != nil && lonecr.HoldsALoneCR(*optional.value) {
			return newLoneCRFieldError(apicode.DeliverySettingsInput, optional.name)
		}
	}
	if _, refusal := trimmedProductionJobNames(input.ProductionJobNames); refusal == "" && slices.ContainsFunc(input.ProductionJobNames, lonecr.HoldsALoneCR) {
		return newLoneCRFieldError(apicode.DeliverySettingsInput, "production_job_names")
	}
	if len(input.PopulationAuthors) > 0 && slices.ContainsFunc(input.PopulationAuthors, lonecr.HoldsALoneCR) {
		return newLoneCRFieldError(apicode.DeliverySettingsInput, "population_authors")
	}
	if slices.ContainsFunc(input.ExcludedRepos, lonecr.HoldsALoneCR) {
		return newLoneCRFieldError(apicode.DeliverySettingsInput, "excluded_repos")
	}
	return nil
}

func loneCRBroadcastSessionsRefusal(sessionIDs []string) error {
	if !slices.ContainsFunc(sessionIDs, lonecr.HoldsALoneCR) {
		return nil
	}
	if !slices.ContainsFunc(sessionIDs, func(sessionID string) bool { return strings.TrimSpace(sessionID) != "" }) {
		return nil
	}
	return newLoneCRFieldError(apicode.BroadcastInput, "session_ids")
}

func loneCRDismissedRefusal(dismissed *[]string) error {
	if dismissed == nil || !slices.ContainsFunc(*dismissed, lonecr.HoldsALoneCR) {
		return nil
	}
	return newLoneCRFieldError(apicode.InvalidState, "dismissed")
}

func loneCRPinnedItemsRefusal(pinnedItems *[]string) error {
	if pinnedItems == nil || !slices.ContainsFunc(*pinnedItems, lonecr.HoldsALoneCR) {
		return nil
	}
	return newLoneCRFieldError(apicode.InvalidState, "pinned_items")
}

func loneCRInterruptTurnIDRefusal(turnID string) error {
	if !agentstream.ValidTurnID(turnID) || !lonecr.HoldsALoneCR(turnID) {
		return nil
	}
	return newLoneCRFieldError(apicode.InterruptInput, "turn_id")
}

func loneCRDesignGateArtifactRefusal(published []issueDesignGateInput) error {
	hasLoneCR := false
	for index, gate := range published {
		if gate.Step != inboxsql.RetiredDecisionsStep && !slices.Contains(model.GatedStepsKnown, gate.Step) {
			return nil
		}
		if slices.ContainsFunc(published[:index], func(earlier issueDesignGateInput) bool { return earlier.Step == gate.Step }) {
			return nil
		}
		if gate.ArtifactID == "" {
			return nil
		}
		if lonecr.HoldsALoneCR(gate.ArtifactID) {
			hasLoneCR = true
		}
	}
	if !hasLoneCR {
		return nil
	}
	return newLoneCRFieldError(apicode.InvalidIssue, "artifact_id")
}

func loneCRProjectControllerSessionRefusal(field string, session *string) error {
	if session == nil || strings.TrimSpace(*session) == "" || strings.TrimSpace(*session) != *session {
		return nil
	}
	if !lonecr.HoldsALoneCR(*session) {
		return nil
	}
	return newLoneCRFieldError(apicode.InvalidProject, field)
}

func loneCRResultScreenshotsRefusal(screenshots []string, dryRun bool) error {
	for _, screenshot := range screenshots {
		if !lonecr.HoldsALoneCR(screenshot) {
			continue
		}
		if dryRun {
			return newLoneCRFieldError(apicode.ResultInput, "screenshots")
		}
		ref, ok := text.ParseRef(screenshot, text.Origins{})
		if ok && ref.Kind == "artifact" && ref.IssueKey != "" {
			return newLoneCRFieldError(apicode.ResultInput, "screenshots")
		}
	}
	return nil
}

// loneCRNewIssueSettingsRefusal refuses a lone CR in a new-issue label or session that
// newIssueSettingsFrom would store, its trim taking the CR off or leaving the setting empty; a pair
// it refuses keeps that refusal.
func loneCRNewIssueSettingsRefusal(label, session string) error {
	switch _, problem := newIssueSettingsFrom(label, session); {
	case problem != "":
		return nil
	case lonecr.HoldsALoneCR(label):
		return newLoneCRFieldError(apicode.InvalidBody, "label")
	case lonecr.HoldsALoneCR(session):
		return newLoneCRFieldError(apicode.InvalidBody, "session")
	}
	return nil
}
