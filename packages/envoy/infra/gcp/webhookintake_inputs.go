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

// WebhookIntakeArgs supplies the webhook receiver configuration, workload identities and alert channels.
type WebhookIntakeArgs struct {
	Project                     string                               `pulumi:"project"`
	Location                    string                               `pulumi:"location"`
	ReceiverImage               pulumi.StringInput                   `pulumi:"receiverImage,optional"`
	BacklogImage                pulumi.StringInput                   `pulumi:"backlogImage"`
	BacklogServiceAccount       pulumi.StringInput                   `pulumi:"backlogServiceAccount,optional"`
	BacklogRelayServiceAccount  pulumi.StringInput                   `pulumi:"backlogRelayServiceAccount,optional"`
	ReceiverServiceAccount      pulumi.StringInput                   `pulumi:"receiverServiceAccount,optional"`
	KubernetesReceiver          *WebhookIntakeKubernetesReceiverArgs `pulumi:"kubernetesReceiver,optional"`
	GitHubSecret                pulumi.StringInput                   `pulumi:"githubSecret,optional"`
	SlackSecret                 pulumi.StringInput                   `pulumi:"slackSecret,optional"`
	ListenerMember              pulumi.StringInput                   `pulumi:"listenerMember"`
	ResendMember                pulumi.StringInput                   `pulumi:"resendMember"`
	PageNotificationChannels    pulumi.StringArrayInput              `pulumi:"pageNotificationChannels"`
	PageUserLabels              pulumi.StringMapInput                `pulumi:"pageUserLabels,optional"`
	WarningNotificationChannels pulumi.StringArrayInput              `pulumi:"warningNotificationChannels"`
	FailedNotificationChannels  pulumi.StringArrayInput              `pulumi:"failedNotificationChannels"`
	ListenerCluster             string                               `pulumi:"listenerCluster"`
	ListenerLocation            string                               `pulumi:"listenerLocation"`
	ListenerNamespace           string                               `pulumi:"listenerNamespace"`
	ListenerContainer           string                               `pulumi:"listenerContainer"`
}

// WebhookIntakeKubernetesReceiverArgs identifies a receiver that the caller runs alongside the listener.
type WebhookIntakeKubernetesReceiverArgs struct {
	Member    pulumi.StringInput `pulumi:"member"`
	Container string             `pulumi:"container"`
}

// Annotate defines the caller-owned receiver schema.
func (r *WebhookIntakeKubernetesReceiverArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "WebhookIntakeKubernetesReceiver")
	a.Describe(&r.Member, "Single GKE service account principal in the component project's Workload Identity pool. Use the same principal form for the listener and resend identities in that pool. A name-based principal can act from any cluster in the pool with the same namespace and service account name.")
	a.Describe(&r.Container, "Receiver container name in the listener's GKE cluster, location and namespace. It writes backlog counts to stdout and application refusals to stderr.")
}

// Annotate describes the resource references and alert routing in the Pulumi schema.
func (a *WebhookIntakeArgs) Annotate(an infer.Annotator) {
	an.Describe(&a.Project, "Google Cloud project ID for Pub/Sub, Cloud Run and Monitoring.")
	an.Describe(&a.Location, "Google Cloud region for the Cloud Run services.")
	an.Describe(&a.ReceiverImage, "Cloud Run receiver container image pinned to a SHA-256 digest. Required in Cloud Run mode.")
	an.Describe(&a.BacklogImage, "Backlog evaluator and count relay container image pinned to a SHA-256 digest.")
	an.Describe(&a.BacklogServiceAccount, "Email of an existing dedicated service account with monitoring.timeSeries.list in this project. If omitted, the component creates the account and grants that permission.")
	an.Describe(&a.BacklogRelayServiceAccount, "Email of an existing dedicated service account for the count relay. If omitted, the component creates the account.")
	an.Describe(&a.ReceiverServiceAccount, "Email of an existing Google Cloud service account for the Cloud Run receiver. If omitted in Cloud Run mode, the component creates an account.")
	an.Describe(&a.KubernetesReceiver, "Caller-owned GKE receiver. Omit to deploy the Cloud Run receiver. The caller supplies the receiver's webhook secrets.")
	an.Describe(&a.GitHubSecret, "Secret Manager resource path projects/<project>/secrets/<secret> for the GitHub webhook secret. Required in Cloud Run mode.")
	an.Describe(&a.SlackSecret, "Secret Manager resource path projects/<project>/secrets/<secret> for the Slack signing secret. Required in Cloud Run mode.")
	member := "Use serviceAccount:<email>, a single subject in an external workload identity pool, or a Google Kubernetes Engine principal by service account UID: " +
		"principal://iam.googleapis.com/projects/<number>/locations/global/workloadIdentityPools/<project>.svc.id.goog/kubernetes.serviceaccount.uid/<uid>."
	sameForm := "must use the same principal form as kubernetesReceiver.member, either service account UID or a name in listenerNamespace."
	an.Describe(&a.ListenerMember, "Identity that reads the work queues and publishes failed deliveries. "+member+" With kubernetesReceiver, the listener must belong to the component project's GKE workload identity pool and "+sameForm)
	an.Describe(&a.ResendMember, "Identity that reads failed deliveries, publishes to the work queues, and publishes count records to the backlog topic. "+member+" With kubernetesReceiver, a resend account in the receiver's GKE workload identity pool "+sameForm)
	an.Describe(&a.PageNotificationChannels, "Cloud Monitoring notification channels for receiver refusals, work backlog, missing backlog measurement and listener restarts.")
	an.Describe(&a.PageUserLabels, "User labels to attach to CRITICAL Cloud Monitoring policies that page.")
	an.Describe(&a.WarningNotificationChannels, "Nonpaging Cloud Monitoring notification channels for repeated delivery failures, native backlog and unreconciled measurements.")
	an.Describe(&a.FailedNotificationChannels, "Nonpaging Cloud Monitoring notification channels for the failed subscription.")
	an.Describe(&a.ListenerCluster, "GKE cluster name for listener logs and restart metrics.")
	an.Describe(&a.ListenerLocation, "GKE region or zone for listener logs and restart metrics.")
	an.Describe(&a.ListenerNamespace, "Kubernetes namespace for listener logs and restart metrics.")
	an.Describe(&a.ListenerContainer, "Kubernetes container name for listener logs and restart metrics.")
}

const webhookIntakePoolPattern = `principal://iam\.googleapis\.com/projects/[1-9][0-9]*/locations/global/workloadIdentityPools/`

var (
	webhookIntakeProjectPattern = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	webhookIntakeRegionPattern  = regexp.MustCompile(`^[a-z][a-z0-9-]*[0-9]$`)
	webhookIntakeScopePattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*[a-z0-9]$|^[a-z0-9]$`)
	webhookIntakeSecretPattern  = regexp.MustCompile(`^projects/([a-z][a-z0-9-]*|[0-9]+)/secrets/[A-Za-z0-9_-]{1,255}$`)
	webhookIntakeAccountPattern = regexp.MustCompile(`^serviceAccount:[a-z0-9._-]+@[a-z0-9.-]+\.gserviceaccount\.com$`)
	webhookIntakeGKEUIDPattern  = regexp.MustCompile(`^` + webhookIntakePoolPattern + `[a-z][a-z0-9-]{4,28}[a-z0-9]\.svc\.id\.goog/kubernetes\.serviceaccount\.uid/[A-Za-z0-9_-]+$`)
	webhookIntakeGKENamePattern = regexp.MustCompile(`^` + webhookIntakePoolPattern + `[a-z][a-z0-9-]{4,28}[a-z0-9]\.svc\.id\.goog/subject/ns/[^/]+/sa/[^/]+$`)
	webhookIntakeExternalMember = regexp.MustCompile(`^` + webhookIntakePoolPattern + `[a-z0-9-]{4,32}/subject/[A-Za-z0-9_.:/@-]+$`)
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
		if !webhookIntakeScopePattern.MatchString(field.value) {
			return core.InputErrorf(field.path, "%s: must be a nonempty Kubernetes or GKE resource name", field.path)
		}
	}
	receiverInputs := []struct {
		path  string
		value pulumi.Input
	}{
		{"receiverImage", args.ReceiverImage}, {"githubSecret", args.GitHubSecret}, {"slackSecret", args.SlackSecret},
	}
	if receiver := args.KubernetesReceiver; receiver != nil {
		for _, field := range receiverInputs {
			if field.value != nil {
				return core.InputErrorf(field.path, "%s configures the Cloud Run receiver and cannot be used with kubernetesReceiver", field.path)
			}
		}
		if args.ReceiverServiceAccount != nil {
			return core.InputErrorf("receiverServiceAccount", "receiverServiceAccount configures the Cloud Run receiver and cannot be used with kubernetesReceiver")
		}
		if receiver.Member == nil {
			return core.InputErrorf("kubernetesReceiver.member", "kubernetesReceiver.member is required")
		}
		if !webhookIntakeScopePattern.MatchString(receiver.Container) || receiver.Container == args.ListenerContainer {
			return core.InputErrorf("kubernetesReceiver.container", "kubernetesReceiver.container must be a Kubernetes container name distinct from listenerContainer")
		}
	} else {
		for _, field := range receiverInputs {
			if field.value == nil {
				return core.InputErrorf(field.path, "%s is required in Cloud Run mode", field.path)
			}
		}
	}
	for _, field := range []struct {
		path  string
		value pulumi.Input
	}{
		{"backlogImage", args.BacklogImage},
		{"listenerMember", args.ListenerMember}, {"resendMember", args.ResendMember},
		{"pageNotificationChannels", args.PageNotificationChannels}, {"warningNotificationChannels", args.WarningNotificationChannels},
		{"failedNotificationChannels", args.FailedNotificationChannels},
	} {
		if field.value == nil {
			return core.InputErrorf(field.path, "%s: is required", field.path)
		}
	}
	return nil
}

func webhookIntakeImage(field string, image pulumi.StringInput) pulumi.StringOutput {
	return image.ToStringOutput().ApplyT(func(value string) (string, error) {
		if bus.HoldsSeed(value) {
			return "", core.SeedRefusal(field)
		}
		if !imageRule.MatchString(value) {
			return "", core.InputErrorf(field, "%s: must be pinned by digest as <repository>@sha256:<64 lowercase hex digits>", field)
		}
		if _, err := reference.ParseNormalizedNamed(value); err != nil {
			return "", core.InputErrorf(field, "%s: must be a valid container image reference", field)
		}
		return value, nil
	}).(pulumi.StringOutput)
}

func webhookIntakeAccountEmail(field string, input pulumi.StringInput) pulumi.StringOutput {
	return input.ToStringOutput().ApplyT(func(email string) (string, error) {
		if bus.HoldsSeed(email) {
			return "", core.SeedRefusal(field)
		}
		if !webhookIntakeAccountPattern.MatchString("serviceAccount:" + email) {
			return "", core.InputErrorf(field, "%s: must be a service account email", field)
		}
		return email, nil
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

func webhookIntakeKubernetesPrincipal(args *WebhookIntakeArgs, member string) bool {
	pool := "/workloadIdentityPools/" + args.Project + ".svc.id.goog/"
	if webhookIntakeGKEUIDPattern.MatchString(member) {
		return strings.Contains(member, pool)
	}
	if !webhookIntakeGKENamePattern.MatchString(member) {
		return false
	}
	_, account, ok := strings.Cut(member, pool+"subject/ns/"+args.ListenerNamespace+"/sa/")
	return ok && webhookIntakeScopePattern.MatchString(account)
}

func webhookIntakeKubernetesMember(args *WebhookIntakeArgs) pulumi.StringOutput {
	return args.KubernetesReceiver.Member.ToStringOutput().ApplyT(func(member string) (string, error) {
		if !webhookIntakeKubernetesPrincipal(args, member) {
			return "", core.InputErrorf("kubernetesReceiver.member", "kubernetesReceiver.member must be a single GKE service account principal in the component project's pool")
		}
		return member, nil
	}).(pulumi.StringOutput)
}

func webhookIntakeMembers(args *WebhookIntakeArgs, receiver pulumi.StringOutput) map[string]pulumi.StringOutput {
	members := pulumi.All(args.ListenerMember, args.ResendMember, receiver).ApplyT(func(vals []any) ([]string, error) {
		listener, resend, receiver := vals[0].(string), vals[1].(string), vals[2].(string)
		kubernetes := args.KubernetesReceiver != nil
		if kubernetes && !webhookIntakeKubernetesPrincipal(args, listener) {
			return nil, core.InputErrorf("listenerMember", "listenerMember must be a single GKE service account principal in the component project's pool when using kubernetesReceiver")
		}
		receiverByUID := kubernetes && webhookIntakeGKEUIDPattern.MatchString(receiver)
		for _, field := range []struct{ path, value string }{{"listenerMember", listener}, {"resendMember", resend}} {
			sameKubernetesPool := kubernetes && webhookIntakeKubernetesPrincipal(args, field.value)
			memberByUID := webhookIntakeGKEUIDPattern.MatchString(field.value)
			if !webhookIntakeAccountPattern.MatchString(field.value) &&
				!memberByUID &&
				!webhookIntakeExternalMember.MatchString(field.value) &&
				!sameKubernetesPool {
				return nil, core.InputErrorf(field.path, "%s: must be a single service account, GKE service account UID principal, or external workload identity subject", field.path)
			}
			if sameKubernetesPool && memberByUID != receiverByUID {
				return nil, core.InputErrorf(field.path, "%s: a GKE account in the receiver's pool must use the same principal form as kubernetesReceiver.member", field.path)
			}
			if field.value == receiver {
				return nil, core.InputErrorf(field.path, "%s: must differ from the receiver's service account", field.path)
			}
		}
		if listener == resend {
			return nil, core.InputErrorf("resendMember", "resendMember: must differ from listenerMember")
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
