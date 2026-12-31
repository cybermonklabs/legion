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

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sns"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"google.golang.org/api/option"
	"google.golang.org/api/pubsub/v1"

	"github.com/sjawhar/envoy/awsbody"
)

const Message = "legion alert"

const NoRecipientMessage = "legion alert has no recipient: no alert topic is set"

var ErrNoTopic = errors.New("no alert topic is set (" + TopicVariable + " or " + SNSTopicVariable + ")")

const TopicVariable = "LEGION_ALERT_TOPIC"
const SNSTopicVariable = "LEGION_ALERT_SNS_TOPIC_ARN"

var topicName = regexp.MustCompile(`^projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/topics/[A-Za-z][A-Za-z0-9._~+%-]{2,254}$`)

var snsTopicARN = regexp.MustCompile(`^arn:aws(?:-[a-z0-9-]+)?:sns:([a-z0-9-]+):[0-9]{12}:[A-Za-z0-9_-]{1,256}$`)

const publishBound = 30 * time.Second

type Alert struct {
	Project string
	Kind    string
	Issue   string
	Role    string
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
	publish func(context.Context, []byte) error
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
	route.topic = topic
	route.publish = func(ctx context.Context, data []byte) error {
		request := &pubsub.PublishRequest{Messages: []*pubsub.PubsubMessage{{Data: base64.StdEncoding.EncodeToString(data)}}}
		_, err := service.Projects.Topics.Publish(topic, request).Context(ctx).Do()
		return err
	}
	return route, nil
}

// NewSNSRoute publishes program notifications to a standard Amazon SNS topic.
func NewSNSRoute(ctx context.Context, logger *slog.Logger, project, topic string) (*Route, error) {
	matches := snsTopicARN.FindStringSubmatch(topic)
	if matches == nil {
		return nil, fmt.Errorf("%s must be the ARN of a standard SNS topic", SNSTopicVariable)
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(matches[1]))
	if err != nil {
		return nil, fmt.Errorf("load AWS workload configuration for the SNS alert topic %s", topic)
	}
	client := sns.NewFromConfig(cfg, func(options *sns.Options) {
		options.HTTPClient = awsbody.Client(options.HTTPClient)
	})
	return &Route{
		logger: logger, project: project, topic: topic,
		publish: func(ctx context.Context, data []byte) error {
			_, err := client.Publish(ctx, &sns.PublishInput{TopicArn: aws.String(topic), Message: aws.String(string(data))})
			var response *smithyhttp.ResponseError
			switch {
			case err == nil:
				return nil
			case ctx.Err() != nil:
				return ctx.Err()
			case errors.As(err, &response) && response.Response != nil && response.Response.Response != nil && response.HTTPStatusCode() != 0:
				return fmt.Errorf("SNS Publish failed with HTTP status %d", response.HTTPStatusCode())
			default:
				return errors.New("SNS Publish failed")
			}
		},
	}, nil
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
	if r.publish == nil {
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
	if err := r.publish(publish, data); err != nil {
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
	return map[string]string{
		"origin":       "legion",
		"level":        "notification",
		"subject":      "Legion daemon of " + r.project + ": " + summary,
		"url":          alertsPage,
		"program":      "Legion daemon of " + r.project,
		"key":          "legion/" + r.project + "/" + strings.TrimPrefix(alert.Key, "/"),
		"state":        "firing",
		"summary":      summary,
		"instructions": alert.Text,
	}
}
