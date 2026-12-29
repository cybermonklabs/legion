package gcp

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/natsurl"
)

const (
	dispatchEventStoreSchemaPasswordKey = "DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD"
	dispatchEventStoreReadPasswordKey   = "DISPATCH_CLICKHOUSE_READ_PASSWORD"
)

type DispatchEventStoreArgs struct {
	Url            pulumi.StringInput `pulumi:"url"`
	SchemaUser     pulumi.StringInput `pulumi:"schemaUser"`
	SchemaPassword pulumi.StringInput `pulumi:"schemaPassword" provider:"secret"`
	ReadUser       pulumi.StringInput `pulumi:"readUser,optional"`
	ReadPassword   pulumi.StringInput `pulumi:"readPassword,optional" provider:"secret"`
}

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
	return core.PairRefusal("eventStore.readUser", store.ReadUser != nil, "eventStore.readPassword", store.ReadPassword != nil,
		"Dispatch reads the store's views as eventStore.readUser with eventStore.readPassword; set both, or neither, and Dispatch reads none of them and says telemetry not configured")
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

func dispatchEventStoreUser(value pulumi.StringInput, dispatch, input, blank string) pulumi.StringOutput {
	return refuseDispatchSeed(value, dispatch, input).ApplyT(func(v string) (string, error) {
		if strings.TrimSpace(v) == "" {
			return "", fmt.Errorf("%s: %w", dispatch, core.InputErrorf(input, "%s is blank: %s", input, blank))
		}
		return v, nil
	}).(pulumi.StringOutput)
}

func dispatchEventStorePassword(value pulumi.StringInput, dispatch, input string) pulumi.StringOutput {
	return pulumi.ToSecret(refuseDispatchSeed(value, dispatch, input)).(pulumi.StringOutput)
}

func dispatchEventStoreSecretData(store *DispatchEventStoreArgs, dispatch string) pulumi.StringMap {
	data := pulumi.StringMap{
		dispatchEventStoreSchemaPasswordKey: dispatchEventStorePassword(store.SchemaPassword, dispatch, "eventStore.schemaPassword"),
	}
	if store.ReadUser != nil {
		data[dispatchEventStoreReadPasswordKey] = dispatchEventStorePassword(store.ReadPassword, dispatch, "eventStore.readPassword")
	}
	return data
}

func dispatchEventStoreEnv(store *DispatchEventStoreArgs, dispatch, secretName string, runsAPI, runsWorker bool) corev1.EnvVarArray {
	reads := (runsAPI || runsWorker) && store.ReadUser != nil
	if !runsWorker && !reads {
		return nil
	}
	env := corev1.EnvVarArray{
		corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_CLICKHOUSE_URL"), Value: dispatchEventStoreURL(store.Url, dispatch)},
	}
	if runsWorker {
		env = append(env,
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_CLICKHOUSE_SCHEMA_USER"), Value: dispatchEventStoreUser(store.SchemaUser, dispatch, "eventStore.schemaUser",
				"Dispatch requires DISPATCH_CLICKHOUSE_SCHEMA_USER beside DISPATCH_CLICKHOUSE_URL when its roles include worker, since the event schema's migrations run as that user")},
			secretEnv(dispatchEventStoreSchemaPasswordKey, secretName, dispatchEventStoreSchemaPasswordKey))
	}
	if reads {
		env = append(env,
			corev1.EnvVarArgs{Name: pulumi.String("DISPATCH_CLICKHOUSE_READ_USER"), Value: dispatchEventStoreUser(store.ReadUser, dispatch, "eventStore.readUser",
				"Dispatch reads none of the store's views with DISPATCH_CLICKHOUSE_READ_USER blank, and its Legion board says telemetry not configured")},
			secretEnv(dispatchEventStoreReadPasswordKey, secretName, dispatchEventStoreReadPasswordKey))
	}
	return env
}
