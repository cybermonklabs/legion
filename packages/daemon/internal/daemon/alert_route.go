package daemon

import (
	"context"
	"log/slog"
	"os"

	"google.golang.org/api/option"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/config"
)

// alertRouteFromEnvironment is the alert route of the daemon of project: its alert topic is the
// value of alertline.TopicVariable in the daemon's environment, and none where that is unset. A
// value that names no topic is refused, and the boot stops on it. opts reach the Pub/Sub client,
// none in production.
func alertRouteFromEnvironment(ctx context.Context, log *slog.Logger, project string, opts ...option.ClientOption) (*alertline.Route, error) {
	return alertline.NewRoute(ctx, log, project, os.Getenv(alertline.TopicVariable), opts...)
}

// alertsLeaveController is whether the daemon's alerts go to the alert route, to the people who
// run the deployment, rather than to the project's controller, by profile, the project's
// role_profile, and alertTopic, the topic of the daemon's alert route (alertline.TopicVariable).
// They do for a project of the rebuilt profile, whatever the topic, since its controller's inbound
// stream carries no alert (dispatch://INFRA-6331 R12): each controller notice of an alert kind and
// each failed run of a watched workflow goes to the route, and where the route has no topic it
// reaches no person, which the route answers as a failure (alertline.ErrNoTopic) rather than tell
// the controller. For a project of the legacy profile they do once the topic names one; with none,
// the alert line alone would reach no person, so the controller is told each as a daemon of an
// earlier release told it: an alert's notice on its role topic (the outbox's controllerNotice), and
// the watched workflows in its registration, its prompt and its sandbox launch
// (watchedWorkflowsFor).
func alertsLeaveController(profile config.RoleProfile, alertTopic string) bool {
	return profile == config.RoleProfileRebuilt || alertTopic != ""
}

// alertTopic is the topic of w's alert route: "" for a route with none, and for a daemon with no
// workflow (no dispatch_url), which has no outbox and no GitHub intake to raise an alert from.
func (w *workflowRuntime) alertTopic() string {
	if w == nil {
		return ""
	}
	return w.alerts.Topic()
}

// watchedWorkflowsFor gives watched, a project's watched workflows, to one side, by the project's
// role_profile and the topic of the daemon's alert route (alertsLeaveController): to the daemon's
// GitHub intake, which sends each failed run to the route (intake.ConsumerSpec.WatchedWorkflows),
// for a project of the rebuilt profile and for one whose route has a topic; to the controller,
// which follows each workflow's completed runs itself, for a project of the legacy profile while
// the route has no topic. The other side gets none.
func watchedWorkflowsFor(watched []config.WatchedWorkflow, profile config.RoleProfile, alertTopic string) (controller, alerted []config.WatchedWorkflow) {
	if alertsLeaveController(profile, alertTopic) {
		return nil, watched
	}
	return watched, nil
}
