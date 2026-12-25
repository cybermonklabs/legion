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

const Message = "legion alert"

const NoRecipientMessage = "legion alert has no recipient: no alert topic is set"

var ErrNoTopic = errors.New("no alert topic is set (" + TopicVariable + ")")

const TopicVariable = "LEGION_ALERT_TOPIC"

var topicName = regexp.MustCompile(`^projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/topics/[A-Za-z][A-Za-z0-9._~+%-]{2,254}$`)

const publishBound = 30 * time.Second

type Alert struct {
	Project string
	Kind    string
	Issue   string
	Role    string
	Detail  string
	URL     string
	Key     string
	Text    string
}

func Log(ctx context.Context, logger *slog.Logger, alert Alert) {
	attrs := []slog.Attr{slog.String("project", alert.Project), slog.String("kind", alert.Kind),
		slog.String("issue", alert.Issue)}
	if alert.Role != "" {
		attrs = append(attrs, slog.String("role", alert.Role))
	}
	attrs = append(attrs, slog.String("key", alert.Key), slog.String("text", alert.Text))
	logger.LogAttrs(ctx, slog.LevelWarn, Message, attrs...)
}

type Route struct {
	logger  *slog.Logger
	project string
	topic   string
	topics  *pubsub.ProjectsTopicsService
}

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

func (r *Route) Topic() string {
	if r == nil {
		return ""
	}
	return r.topic
}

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

const alertsPage = "https://cybermonklabs.github.io/legion/legion/running-legion/#alerts"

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
	return map[string]string{
		"origin":       "agent-infra",
		"level":        "notification",
		"subject":      "Legion daemon of " + r.project + ": " + summary,
		"url":          link,
		"program":      "Legion daemon of " + r.project,
		"key":          "legion/" + r.project + "/" + strings.TrimPrefix(alert.Key, "/"),
		"state":        "firing",
		"summary":      summary,
		"instructions": alert.Text,
	}
}
