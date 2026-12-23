package gcp

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsurl"
)

// dispatchEventStorePasswordKey is the key of the Secret <hostname>-dispatch that holds
// eventStore.schemaPassword, named as the setting the app reads it as.
const dispatchEventStorePasswordKey = "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"

// DispatchEventStoreArgs is the ClickHouse of Legion's event store, which Dispatch applies the
// event schema to (eventStore). Each field is an Input, since a consumer takes all three from the
// store's own outputs.
type DispatchEventStoreArgs struct {
	// Url is the base URL of ClickHouse's HTTP interface, DISPATCH_CLICKHOUSE_URL: an absolute
	// http(s) URL with no user, password, query or fragment.
	Url pulumi.StringInput `pulumi:"url"`
	// SchemaUser is the ClickHouse user the event schema's migrations run as,
	// DISPATCH_CLICKHOUSE_SCHEMA_USER.
	SchemaUser pulumi.StringInput `pulumi:"schemaUser"`
	// SchemaPassword is that user's password, DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD, which the app
	// reads from the Secret <hostname>-dispatch: the empty string for a user with no password.
	SchemaPassword pulumi.StringInput `pulumi:"schemaPassword" provider:"secret"`
}

// Annotate names the type gcp:DispatchEventStore in the schema, for the reason NATSUserArgs's
// gives.
func (e *DispatchEventStoreArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "DispatchEventStore") }

// refuseDispatchEventStore refuses eventStore set with any of its three Inputs missing, naming the
// first: Dispatch's boot refuses DISPATCH_CLICKHOUSE_URL without DISPATCH_CLICKHOUSE_SCHEMA_USER,
// and schemaPassword is sent even for a user with no password, as the empty string, so a password
// left out by mistake is refused rather than read as none. The values are judged once they resolve
// (dispatchEventStoreURL, dispatchEventStoreSchemaUser, dispatchEventStorePassword), so a value
// unknown at preview passes as it will at update.
func refuseDispatchEventStore(store *DispatchEventStoreArgs) error {
	if store == nil {
		return nil
	}
	for _, in := range []struct {
		input string
		value pulumi.StringInput
		what  string
	}{
		{"eventStore.url", store.Url, "the HTTP interface of the ClickHouse Dispatch applies the event schema to"},
		{"eventStore.schemaUser", store.SchemaUser, "the ClickHouse user the event schema's migrations run as"},
		{"eventStore.schemaPassword", store.SchemaPassword, "the password of eventStore.schemaUser, the empty string for a user with none"},
	} {
		if in.value == nil {
			return core.InputErrorf(in.input, "%s is required when eventStore is set: it is %s", in.input, in.what)
		}
	}
	return nil
}

// dispatchEventStoreURL is eventStore.url as DISPATCH_CLICKHOUSE_URL carries it, judged once it
// resolves as Dispatch's boot judges that setting (httpURLSetting in packages/envoy/cmd/dispatch):
// trimmed of surrounding space, an absolute http(s) URL with a host, and no user, password, query
// or fragment, nor an "@" past its host (natsurl.UserinfoPastHost), any of which could carry a
// credential into a plain environment variable. A seed is refused first (refuseDispatchSeed). Each
// refusal fails the output, so no child is registered with the value, and none quotes it.
func dispatchEventStoreURL(value pulumi.StringInput, dispatch string) pulumi.StringOutput {
	const input = "eventStore.url"
	return refuseDispatchSeed(value, dispatch, input).ApplyT(func(v string) (string, error) {
		raw := strings.TrimSpace(v)
		parsed, err := url.Parse(raw)
		switch {
		case err == nil && (urlCarriesExtras(raw, parsed) || natsurl.UserinfoPastHost(parsed)):
			return "", fmt.Errorf("%s: %w", dispatch, core.InputErrorf(input,
				"%s must carry no user, password, query or fragment: Dispatch refuses DISPATCH_CLICKHOUSE_URL holding one, and it renders as a plain environment variable (not echoed)", input))
		case err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "":
			return "", fmt.Errorf("%s: %w", dispatch, core.InputErrorf(input,
				"%s must be an absolute http(s) URL, such as http://<name>.<namespace>.svc.cluster.local:8123, as Dispatch requires of DISPATCH_CLICKHOUSE_URL (not echoed)", input))
		}
		return v, nil
	}).(pulumi.StringOutput)
}

// dispatchEventStoreSchemaUser is eventStore.schemaUser as DISPATCH_CLICKHOUSE_SCHEMA_USER carries
// it, judged once it resolves: a seed is refused (refuseDispatchSeed), and so is a blank value,
// which Dispatch's boot refuses beside DISPATCH_CLICKHOUSE_URL.
func dispatchEventStoreSchemaUser(value pulumi.StringInput, dispatch string) pulumi.StringOutput {
	const input = "eventStore.schemaUser"
	return refuseDispatchSeed(value, dispatch, input).ApplyT(func(v string) (string, error) {
		if strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("%s: %w", dispatch, core.InputErrorf(input,
				"%s is blank: Dispatch refuses DISPATCH_CLICKHOUSE_SCHEMA_USER blank beside DISPATCH_CLICKHOUSE_URL, since the event schema's migrations run as that user", input))
		}
		return v, nil
	}).(pulumi.StringOutput)
}

// dispatchEventStorePassword is eventStore.schemaPassword as the Secret <hostname>-dispatch holds
// it, a secret, with a seed refused once it resolves (refuseDispatchSeed). A blank value is taken:
// Dispatch's boot reads DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD trimmed, and an empty one as a schema
// user with no password. ToSecret marks the result secret whatever value's own marking.
func dispatchEventStorePassword(value pulumi.StringInput, dispatch string) pulumi.StringOutput {
	return pulumi.ToSecret(refuseDispatchSeed(value, dispatch, "eventStore.schemaPassword")).(pulumi.StringOutput)
}

// dispatchEventStoreEnv is what eventStore adds to the envoy-dispatch container of a Deployment
// whose roles include worker, in the order Dispatch's settings table lists the three: the URL and
// the user as values, judged once they resolve, and the password from the key
// dispatchEventStorePasswordKey of the Secret secretName.
func dispatchEventStoreEnv(store *DispatchEventStoreArgs, dispatch, secretName string) corev1.EnvVarArray {
	return corev1.EnvVarArray{
		corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_CLICKHOUSE_URL"), Value: dispatchEventStoreURL(store.Url, dispatch)},
		corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_CLICKHOUSE_SCHEMA_USER"), Value: dispatchEventStoreSchemaUser(store.SchemaUser, dispatch)},
		secretEnv(dispatchEventStorePasswordKey, secretName, dispatchEventStorePasswordKey),
	}
}
