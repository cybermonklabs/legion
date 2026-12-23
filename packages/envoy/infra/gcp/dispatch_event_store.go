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

const dispatchEventStorePasswordKey = "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"

// DispatchEventStoreArgs is the ClickHouse of Legion's event store, which Dispatch applies the
// event schema to (eventStore). Each field is an Input, since a consumer takes all three from the
// store's own outputs.
type DispatchEventStoreArgs struct {
	Url            pulumi.StringInput `pulumi:"url"`
	SchemaUser     pulumi.StringInput `pulumi:"schemaUser"`
	SchemaPassword pulumi.StringInput `pulumi:"schemaPassword" provider:"secret"`
}

// Annotate names the type gcp:DispatchEventStore in the schema, for the reason NATSUserArgs's
// gives.
func (e *DispatchEventStoreArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "DispatchEventStore") }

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

func dispatchEventStorePassword(value pulumi.StringInput, dispatch string) pulumi.StringOutput {
	return pulumi.ToSecret(refuseDispatchSeed(value, dispatch, "eventStore.schemaPassword")).(pulumi.StringOutput)
}

func dispatchEventStoreEnv(store *DispatchEventStoreArgs, dispatch, secretName string) corev1.EnvVarArray {
	return corev1.EnvVarArray{
		corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_CLICKHOUSE_URL"), Value: dispatchEventStoreURL(store.Url, dispatch)},
		corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_CLICKHOUSE_SCHEMA_USER"), Value: dispatchEventStoreSchemaUser(store.SchemaUser, dispatch)},
		secretEnv(dispatchEventStorePasswordKey, secretName, dispatchEventStorePasswordKey),
	}
}
