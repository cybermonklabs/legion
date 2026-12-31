package gcp_test

import (
	"strings"
	"testing"

	p "github.com/pulumi/pulumi-go-provider"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/common/tokens"
	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/internal/pulumitest"
)

func TestWebhookIntakeConstructLinksListenerToOtherSubscription(t *testing.T) {
	t.Parallel()
	const (
		project      = "example-intake"
		member       = "serviceAccount:listener@example-intake.iam.gserviceaccount.com"
		component    = "envoy-infra:gcp:WebhookIntake"
		topic        = "gcp:pubsub/topic:Topic"
		subscription = "gcp:pubsub/subscription:Subscription"
		subscriber   = "gcp:pubsub/subscriptionIAMMember:SubscriptionIAMMember"
	)
	identity := resource.URN("urn:pulumi:stack::project::gcp:serviceaccount/account:Account::example-listener")
	inputs := map[string]property.Value{
		"project":                     property.New(project),
		"location":                    property.New("us-central1"),
		"receiverImage":               property.New("us-central1-docker.pkg.dev/example-intake/images/receiver:trial"),
		"githubSecret":                property.New("projects/example-intake/secrets/github"),
		"slackSecret":                 property.New("projects/example-intake/secrets/slack"),
		"listenerMember":              property.New(member).WithDependencies([]resource.URN{identity}),
		"resendMember":                property.New("serviceAccount:resend@example-intake.iam.gserviceaccount.com"),
		"pageNotificationChannels":    property.New(property.NewArray([]property.Value{property.New("projects/example-intake/notificationChannels/1")})),
		"warningNotificationChannels": property.New(property.NewArray([]property.Value{property.New("projects/example-intake/notificationChannels/2")})),
		"failedNotificationChannels":  property.New(property.NewArray([]property.Value{property.New("projects/example-intake/notificationChannels/3")})),
	}
	providers := map[tokens.Package]p.ProviderReference{
		"gcp": {Urn: resource.URN("urn:pulumi:s::p::pulumi:providers:gcp::example"), ID: "example-id"},
	}
	m := &pulumitest.Mocks{Computed: func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		var collection string
		switch args.TypeToken {
		case topic:
			collection = "topics"
		case subscription:
			collection = "subscriptions"
		case "gcp:serviceaccount/account:Account":
			const email = "receiver@example-intake.iam.gserviceaccount.com"
			return "", resource.PropertyMap{"email": resource.NewProperty(email), "member": resource.NewProperty("serviceAccount:" + email)}
		default:
			return "", nil
		}
		name := args.Name + "-" + collection + "-physical"
		return "projects/" + project + "/" + collection + "/" + name, resource.PropertyMap{"name": resource.NewProperty(name)}
	}}
	response, err := pulumitest.Construct(t, m, component, "example", inputs, false, providers)
	require.NoError(t, err)
	read := response.State.Get("listenerOther").AsString()
	write := response.State.Get("resendOther").AsString()
	subName, ok := strings.CutPrefix(read, "pubsub://"+project+"/")
	require.True(t, ok, "listener received an invalid Pub/Sub address %q", read)
	topicName, ok := strings.CutPrefix(write, "pubsub://"+project+"/")
	require.True(t, ok, "resend received an invalid Pub/Sub address %q", write)

	var otherSubscription pulumitest.Registration
	for _, reg := range m.Registrations() {
		if reg.Type == subscription && reg.Name+"-subscriptions-physical" == subName {
			otherSubscription = reg
			break
		}
	}
	require.NotNil(t, otherSubscription.RPC, "listener address %s does not name a created subscription", read)
	require.Equal(t, "projects/"+project+"/topics/"+topicName, otherSubscription.Inputs["topic"].StringValue())

	var otherGrant pulumitest.Registration
	for _, reg := range m.Registrations() {
		if reg.Type == subscriber && reg.Inputs["subscription"].StringValue() == "projects/"+project+"/subscriptions/"+subName {
			otherGrant = reg
			break
		}
	}
	require.NotNil(t, otherGrant.RPC, "no subscriber access on %s", read)
	require.Equal(t, member, otherGrant.Inputs["member"].StringValue())
	require.Contains(t, otherGrant.RPC.GetPropertyDependencies()["member"].GetUrns(), string(identity))
}
