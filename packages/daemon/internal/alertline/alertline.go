// Package alertline sends operational alerts to the people who run the deployment.
// Alerts reach the deployment's topic where one is configured, never the controller. Where no
// topic is configured, the alert reaches no person, and Deliver answers that failure (ErrNoTopic)
// with a line at ERROR beside the alert line.
//
// An alert is always written to the daemon's log as one alert line. Where the deployment names an
// alert topic (TopicVariable), the alert is also published to that Pub/Sub topic as a program's
// notification (programNotification), the JSON object agent-infra's alert sink reads from a program
// that publishes to an alert route itself. The sink groups ordinary alerts by key and UTC day.
// An alert can request one post across days from a sink that supports it. A publish that fails
// is the caller's error, so the caller tries the alert again rather than lose it.
package alertline

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"
)

// Message is the message of every alert line.
const Message = "legion alert"

// NoRecipientMessage is the message of the line at ERROR that Deliver writes beside the alert line
// of a route with no topic: the alert reached no person.
const NoRecipientMessage = "legion alert has no recipient: no alert topic is set"

// ErrNoTopic is Deliver's failure on a route with no topic: the alert line is written and no
// person receives the alert. A retry meets the same route: only a daemon started again with
// TopicVariable set has a topic, so a caller ends the alert's work on it rather than retry.
var ErrNoTopic = errors.New("no alert topic is set (" + TopicVariable + ")")

// TopicVariable is the daemon's environment variable that names the deployment's alert topic, a
// Pub/Sub topic's full name (projects/<project>/topics/<topic>). Unset, the alert line is the whole
// of each alert. A daemon of an earlier release ignores the variable.
const TopicVariable = "LEGION_ALERT_TOPIC"

// topicName is a Pub/Sub topic's full name, as Pub/Sub's own rules spell its parts.
var topicName = regexp.MustCompile(`^projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/topics/[A-Za-z][A-Za-z0-9._~+%-]{2,254}$`)

// publishBound bounds one publish, so a topic that does not answer holds the caller's work no
// longer than this before the caller tries again.
const publishBound = 30 * time.Second

// Alert is one alert: the Dispatch project key it is of, its kind (a record.NoticeKind, or the
// name of what the daemon saw), the issue it is about (the project key for one of no issue), the
// role it names where it names one, Detail where the line's subject names what failed beyond the
// issue and role (such as a watched workflow's repository and file), URL where the alert has a
// link of its own (such as a failed workflow run's GitHub URL, used in place of alertsPage), its
// key, which names this alert and no other of the project (an outbox row, a workflow run's
// attempt), and its whole text.
type Alert struct {
	Project string
	Kind    string
	Issue   string
	Role    string
	Detail  string
	URL     string
	Key     string
	Text    string

	// OncePerNotice sends the project-qualified Key as once_id for a sink that supports it.
	// Set it only when Key names one notice and stays the same on every retry.
	OncePerNotice bool
}

// Log writes alert as one entry at WARN, its fields beside the message, the role left out where
// the alert names none. The text is written whole: a post cuts it, the log keeps it.
func Log(ctx context.Context, logger *slog.Logger, alert Alert) {
	attrs := []slog.Attr{slog.String("project", alert.Project), slog.String("kind", alert.Kind),
		slog.String("issue", alert.Issue)}
	if alert.Role != "" {
		attrs = append(attrs, slog.String("role", alert.Role))
	}
	attrs = append(attrs, slog.String("key", alert.Key), slog.String("text", alert.Text))
	logger.LogAttrs(ctx, slog.LevelWarn, Message, attrs...)
}

// Route is where the daemon of one project sends its alerts: its log, and the deployment's alert
// topic where one is named.
type Route struct {
	logger  *slog.Logger
	project string
	topic   string
	topics  *pubsub.ProjectsTopicsService
}

// NewRoute is the alert route of project's daemon, logging to logger and publishing to topic, the
// value of TopicVariable; an empty topic publishes nothing. A topic that is not a topic's full name
// is refused. opts reach the Pub/Sub client: none in production, which then signs its requests with
// the daemon's own Google identity (Application Default Credentials).
func NewRoute(ctx context.Context, logger *slog.Logger, project, topic string, opts ...option.ClientOption) (*Route, error) {
	route := &Route{logger: logger, project: project}
	if topic == "" {
		return route, nil
	}
	if !topicName.MatchString(topic) {
		return nil, fmt.Errorf("%s is %q, which is not a Pub/Sub topic's full name, projects/<project>/topics/<topic>", TopicVariable, topic)
	}
	service, err := pubsub.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("make the Pub/Sub client of the alert topic %s: %w", topic, err)
	}
	route.topic, route.topics = topic, service.Projects.Topics
	return route, nil
}

// Topic is the route's alert topic, empty where the route is nil or has no topic.
func (r *Route) Topic() string {
	if r == nil {
		return ""
	}
	return r.topic
}

// Deliver writes alert's line and, where the route has a topic, publishes alert to it once
// (programNotification). It answers the publish's failure, naming the topic: the alert line alone
// reaches no person, so the caller tries the alert again. A route with no topic, or none at all
// (nil), publishes nothing: it writes a line at ERROR (NoRecipientMessage) after the alert line,
// naming the alert and TopicVariable, and answers ErrNoTopic, never success.
func (r *Route) Deliver(ctx context.Context, alert Alert) error {
	if r == nil {
		r = &Route{logger: slog.Default()}
	}
	Log(ctx, r.logger, alert)
	if r.topics == nil {
		r.logger.LogAttrs(ctx, slog.LevelError, NoRecipientMessage, slog.String("project", alert.Project),
			slog.String("kind", alert.Kind), slog.String("issue", alert.Issue), slog.String("key", alert.Key),
			slog.String("variable", TopicVariable))
		return fmt.Errorf("the alert %s has no recipient: %w", alert.Key, ErrNoTopic)
	}
	data, err := json.Marshal(r.programNotification(alert))
	if err != nil {
		return fmt.Errorf("encode the alert %s for the alert topic %s: %w", alert.Key, r.topic, err)
	}
	publish, cancel := context.WithTimeout(ctx, publishBound)
	defer cancel()
	request := &pubsub.PublishRequest{Messages: []*pubsub.PubsubMessage{{Data: base64.StdEncoding.EncodeToString(data)}}}
	if _, err := r.topics.Publish(r.topic, request).Context(publish).Do(); err != nil {
		return fmt.Errorf("publish the alert %s to the alert topic %s: %w", alert.Key, r.topic, err)
	}
	return nil
}

// alertsPage is the default link of an alert's line: the Alerts part of Legion's published page on
// running it, which names each kind of alert and its key. Alerts with no link of their own use it,
// because the daemon knows no address of Dispatch that a person opens: its dispatch_url is a
// service address.
const alertsPage = "https://cybermonklabs.github.io/legion/legion/running-legion/#alerts"

// programNotification is alert in the shape agent-infra's alert sink reads from a program that
// publishes to an alert route itself (its envoy-cluster/alertsink.go, programNotice): origin
// agent-infra, the one origin besides Cloud Monitoring and Datadog that the sink reads; level
// notification, which the sink posts as a line in the route's channel; the kind, the issue, the
// role and any detail as the line's subject, and alert.URL (or alertsPage when empty) as its link;
// the program, this project's daemon; the key, the alert's key under the daemon's project; once_id,
// the same key only when the alert opts in; and state firing, since a daemon alert never clears.
// A sink that supports once_id claims it without the day. The summary and the whole text as the
// instructions ride beside them for a reader that takes them, such as the sink's older path to
// an Envoy role. The line names neither, so the text stays whole in the daemon's alert line.
func (r *Route) programNotification(alert Alert) map[string]string {
	summary := alert.Kind + " on " + alert.Issue
	if alert.Role != "" {
		summary += ", role " + alert.Role
	}
	if alert.Detail != "" {
		summary += ": " + alert.Detail
	}
	link := alertsPage
	if alert.URL != "" {
		link = alert.URL
	}
	key := "legion/" + r.project + "/" + strings.TrimPrefix(alert.Key, "/")
	notification := map[string]string{
		"origin":       "agent-infra",
		"level":        "notification",
		"subject":      "Legion daemon of " + r.project + ": " + summary,
		"url":          link,
		"program":      "Legion daemon of " + r.project,
		"key":          key,
		"state":        "firing",
		"summary":      summary,
		"instructions": alert.Text,
	}
	if alert.OncePerNotice {
		notification["once_id"] = key
	}
	return notification
}
