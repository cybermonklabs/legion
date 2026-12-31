package gcp

import (
	"regexp"
	"strings"

	"github.com/distribution/reference"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
)

// WebhookIntakeArgs supplies the receiver image, two Secret Manager references, workload identities and alert channels.
type WebhookIntakeArgs struct {
	Project                     string                  `pulumi:"project"`
	Location                    string                  `pulumi:"location"`
	ReceiverImage               pulumi.StringInput      `pulumi:"receiverImage"`
	GitHubSecret                pulumi.StringInput      `pulumi:"githubSecret"`
	SlackSecret                 pulumi.StringInput      `pulumi:"slackSecret"`
	ListenerMember              pulumi.StringInput      `pulumi:"listenerMember"`
	ResendMember                pulumi.StringInput      `pulumi:"resendMember"`
	PageNotificationChannels    pulumi.StringArrayInput `pulumi:"pageNotificationChannels"`
	WarningNotificationChannels pulumi.StringArrayInput `pulumi:"warningNotificationChannels"`
	FailedNotificationChannels  pulumi.StringArrayInput `pulumi:"failedNotificationChannels"`
	ListenerCluster             string                  `pulumi:"listenerCluster,optional"`
	ListenerLocation            string                  `pulumi:"listenerLocation,optional"`
	ListenerNamespace           string                  `pulumi:"listenerNamespace,optional"`
	ListenerContainer           string                  `pulumi:"listenerContainer,optional"`
}

// Annotate describes the resource references and alert routing in the Pulumi schema.
func (a *WebhookIntakeArgs) Annotate(an infer.Annotator) {
	an.Describe(&a.Project, "Google Cloud project ID for Pub/Sub, Cloud Run and Monitoring.")
	an.Describe(&a.Location, "Google Cloud region for the Cloud Run receiver.")
	an.Describe(&a.GitHubSecret, "Secret Manager resource path projects/<project>/secrets/<secret> for the GitHub webhook secret.")
	an.Describe(&a.SlackSecret, "Secret Manager resource path projects/<project>/secrets/<secret> for the Slack signing secret.")
	an.Describe(&a.ListenerMember, "IAM member for a single listener service account or workload identity subject.")
	an.Describe(&a.ResendMember, "IAM member for a single resend service account or workload identity subject.")
	an.Describe(&a.PageNotificationChannels, "Cloud Monitoring notification channels for receiver refusals, work backlog and listener restarts.")
	an.Describe(&a.WarningNotificationChannels, "Nonpaging Cloud Monitoring notification channels for events failing for an hour.")
	an.Describe(&a.FailedNotificationChannels, "Nonpaging Cloud Monitoring notification channels for the failed subscription.")
	an.Describe(&a.ListenerCluster, "Optional GKE cluster name for listener logs and restart metrics.")
	an.Describe(&a.ListenerLocation, "Optional GKE region or zone for listener logs and restart metrics.")
	an.Describe(&a.ListenerNamespace, "Optional Kubernetes namespace for listener logs and restart metrics.")
	an.Describe(&a.ListenerContainer, "Kubernetes container name for listener logs and restart metrics. Defaults to listener.")
}

var (
	webhookIntakeProjectPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	webhookIntakeRegionPattern  = regexp.MustCompile(`^[a-z][a-z0-9-]*[0-9]$`)
	webhookIntakeScopePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*[a-z0-9]$|^[a-z0-9]$`)
	webhookIntakeSecretPattern  = regexp.MustCompile(`^projects/([a-z][a-z0-9-]*|[0-9]+)/secrets/[A-Za-z0-9_-]{1,255}$`)
	webhookIntakeMemberPattern  = regexp.MustCompile(`^serviceAccount:[a-z0-9._-]+@[a-z0-9.-]+\.gserviceaccount\.com$|^principal://iam\.googleapis\.com/projects/[0-9]+/locations/global/workloadIdentityPools/[a-z0-9.-]+/subject/[A-Za-z0-9_.:/@%-]+$`)
	webhookIntakeChannelID      = regexp.MustCompile(`^[0-9]+$`)
)

func validateWebhookIntakeArgs(name string, args *WebhookIntakeArgs) error {
	if bus.HoldsSeed(name) {
		return core.SeedRefusal("the component's name")
	}
	if args == nil {
		return core.InputErrorf("args", "is required")
	}
	if !webhookIntakeProjectPattern.MatchString(args.Project) {
		return core.InputErrorf("project", "must be a Google Cloud project ID")
	}
	if !webhookIntakeRegionPattern.MatchString(args.Location) {
		return core.InputErrorf("location", "must be a Google Cloud region")
	}
	for _, field := range []struct{ path, value string }{
		{"listenerCluster", args.ListenerCluster}, {"listenerLocation", args.ListenerLocation},
		{"listenerNamespace", args.ListenerNamespace}, {"listenerContainer", args.ListenerContainer},
	} {
		if field.value != "" && !webhookIntakeScopePattern.MatchString(field.value) {
			return core.InputErrorf(field.path, "must be a Kubernetes or GKE resource name")
		}
	}
	for _, field := range []struct {
		path  string
		value pulumi.Input
	}{
		{"receiverImage", args.ReceiverImage}, {"githubSecret", args.GitHubSecret}, {"slackSecret", args.SlackSecret},
		{"listenerMember", args.ListenerMember}, {"resendMember", args.ResendMember},
		{"pageNotificationChannels", args.PageNotificationChannels}, {"warningNotificationChannels", args.WarningNotificationChannels},
		{"failedNotificationChannels", args.FailedNotificationChannels},
	} {
		if field.value == nil {
			return core.InputErrorf(field.path, "is required")
		}
	}
	return nil
}

func webhookIntakeImage(image pulumi.StringInput) pulumi.StringOutput {
	return image.ToStringOutput().ApplyT(func(value string) (string, error) {
		if bus.HoldsSeed(value) {
			return "", core.SeedRefusal("receiverImage")
		}
		if _, err := reference.ParseNormalizedNamed(value); err != nil {
			return "", core.InputErrorf("receiverImage", "must be a container image reference")
		}
		return value, nil
	}).(pulumi.StringOutput)
}

func webhookIntakeSecretRefs(args *WebhookIntakeArgs) pulumi.StringArrayOutput {
	return pulumi.All(args.GitHubSecret, args.SlackSecret).ApplyT(func(vals []any) ([]string, error) {
		github, slack := vals[0].(string), vals[1].(string)
		for _, field := range []struct{ path, value string }{{"githubSecret", github}, {"slackSecret", slack}} {
			if bus.HoldsSeed(field.value) {
				return nil, core.SeedRefusal(field.path)
			}
			if !webhookIntakeSecretPattern.MatchString(field.value) {
				return nil, core.InputErrorf(field.path, "must be a Secret Manager resource path (projects/<project>/secrets/<secret>)")
			}
		}
		if github == slack {
			return nil, core.InputErrorf("slackSecret", "must name a different secret from githubSecret")
		}
		return []string{github, slack}, nil
	}).(pulumi.StringArrayOutput)
}

func webhookIntakeMembers(args *WebhookIntakeArgs, receiver pulumi.StringOutput) map[string]pulumi.StringOutput {
	members := pulumi.All(args.ListenerMember, args.ResendMember, receiver).ApplyT(func(vals []any) ([]string, error) {
		listener, resend, receiver := vals[0].(string), vals[1].(string), vals[2].(string)
		for _, field := range []struct{ path, value string }{{"listenerMember", listener}, {"resendMember", resend}} {
			if !webhookIntakeMemberPattern.MatchString(field.value) {
				return nil, core.InputErrorf(field.path, "must be a single service account or workload identity subject")
			}
			if field.value == receiver {
				return nil, core.InputErrorf(field.path, "must differ from the receiver's service account")
			}
		}
		if listener == resend {
			return nil, core.InputErrorf("resendMember", "must differ from listenerMember")
		}
		return []string{listener, resend}, nil
	}).(pulumi.StringArrayOutput)
	return map[string]pulumi.StringOutput{
		core.IntakeReceiver: receiver,
		core.IntakeListener: members.Index(pulumi.Int(0)),
		core.IntakeResend:   members.Index(pulumi.Int(1)),
	}
}

type webhookIntakeAlertChannels struct {
	page, warning, failed pulumi.StringArrayOutput
}

func webhookIntakeChannels(args *WebhookIntakeArgs) webhookIntakeAlertChannels {
	channels := pulumi.All(args.PageNotificationChannels, args.WarningNotificationChannels, args.FailedNotificationChannels).
		ApplyT(func(vals []any) ([][]string, error) {
			result := make([][]string, len(vals))
			paging := make(map[string]bool)
			prefix := "projects/" + args.Project + "/notificationChannels/"
			for i, field := range []string{"pageNotificationChannels", "warningNotificationChannels", "failedNotificationChannels"} {
				values := vals[i].([]string)
				if len(values) == 0 {
					return nil, core.InputErrorf(field, "must contain at least one notification channel")
				}
				for _, value := range values {
					id, ok := strings.CutPrefix(value, prefix)
					if !ok || !webhookIntakeChannelID.MatchString(id) {
						return nil, core.InputErrorf(field, "must contain full Cloud Monitoring notification channel names in the component's project")
					}
					if i == 0 {
						paging[value] = true
					} else if paging[value] {
						return nil, core.InputErrorf(field, "must use different notification channels from pageNotificationChannels")
					}
				}
				result[i] = values
			}
			return result, nil
		})
	return webhookIntakeAlertChannels{
		page:    channels.ApplyT(func(v [][]string) []string { return v[0] }).(pulumi.StringArrayOutput),
		warning: channels.ApplyT(func(v [][]string) []string { return v[1] }).(pulumi.StringArrayOutput),
		failed:  channels.ApplyT(func(v [][]string) []string { return v[2] }).(pulumi.StringArrayOutput),
	}
}
