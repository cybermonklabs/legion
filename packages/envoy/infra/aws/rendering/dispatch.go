package rendering

import (
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
)

const (
	DispatchPort = 8766
	BrokerPort   = 13380

	// AwsCliImage is the AWS CLI the components' one-shot tasks and Dispatch's broker caller run.
	AwsCliImage = "public.ecr.aws/aws-cli/aws-cli@sha256:bdb0dd07c54dfc7fe6526387dcf23eaab269875a20d647ae4de8196ea04d6bd4"

	BrokerCallerContainerName = "broker-caller"
	TailnetStateVolume        = "tsnet-state"
	tailnetStateDir           = "/var/lib/tailscale"
	brokerCallerTokenDir      = "/run/dispatch-broker-caller"
	brokerCallerTokenFile     = brokerCallerTokenDir + "/token"
)

const brokerCallerTokenLoop = `set -u
umask 077
trap 'exit 0' TERM INT
url="$EKS_CLUSTER_ENDPOINT/api/v1/namespaces/$TOKEN_NAMESPACE/serviceaccounts/$TOKEN_SERVICE_ACCOUNT/token"
body=$(printf '{"apiVersion":"authentication.k8s.io/v1","kind":"TokenRequest","spec":{"audiences":["%s"],"expirationSeconds":%s}}' "$TOKEN_AUDIENCE" "$TOKEN_SECONDS")
work=
while :; do
  pause=$RETRY_SECONDS
  if [ ! -d "$work" ] && ! work=$(mktemp -d); then
    echo "dispatch-broker-caller: mktemp -d failed; retrying in $pause s"
  elif ! printf '%s' "$EKS_CLUSTER_CA_DATA" | base64 -d > "$work/ca.crt"; then
    echo "dispatch-broker-caller: the cluster CA did not decode; retrying in $pause s"
  elif ! chmod 0755 "$TOKEN_DIR"; then
    echo "dispatch-broker-caller: chmod $TOKEN_DIR failed; retrying in $pause s"
  elif ! aws eks get-token --cluster-name "$EKS_CLUSTER_NAME" --output json > "$work/eks.json"; then
    echo "dispatch-broker-caller: aws eks get-token failed; retrying in $pause s"
  elif ! jq -er '.status.token | select(type == "string" and length > 0) | "Authorization: Bearer " + .' \
      "$work/eks.json" > "$work/auth"; then
    echo "dispatch-broker-caller: aws eks get-token returned no token; retrying in $pause s"
  elif ! status=$(curl -sS --max-time 20 --cacert "$work/ca.crt" -H @"$work/auth" \
      -H 'Content-Type: application/json' --data "$body" -o "$work/response" -w '%{http_code}' "$url"); then
    echo "dispatch-broker-caller: the TokenRequest did not complete; retrying in $pause s"
  elif [ "$status" != 201 ]; then
    echo "dispatch-broker-caller: the TokenRequest answered HTTP $status; retrying in $pause s"
  elif ! jq -er '.status.token | select(type == "string" and length > 0)' "$work/response" \
      > "$TOKEN_DIR/.token.tmp"; then
    echo "dispatch-broker-caller: the TokenRequest returned no token; retrying in $pause s"
  elif ! chmod 0644 "$TOKEN_DIR/.token.tmp" || ! mv -f "$TOKEN_DIR/.token.tmp" "$TOKEN_DIR/token"; then
    echo "dispatch-broker-caller: could not replace $TOKEN_DIR/token; retrying in $pause s"
  else
    echo "dispatch-broker-caller: token written"
    pause=$REFRESH_SECONDS
  fi
  if [ -d "$work" ]; then rm -f "$work/eks.json" "$work/auth" "$work/response"; fi
  rm -f "$TOKEN_DIR/.token.tmp"
  sleep "$pause" &
  wait $!
done
`

const dispatchConfigBootstrap = `set -eu; mkdir -p /home/envoy/.config/legion; printf '%s\n' "$DISPATCH_LEGION_ENVOY_CONFIG" > /home/envoy/.config/legion/envoy.json; exec /usr/local/bin/envoy-dispatch`

// DispatchContainers is what aws:Dispatch's service task runs, every value resolved: the Dispatch container, named
// Name, and beside it the broker caller with Broker, the NATS token writer for NatsAudience where it is set, and the
// tailnet sidecar with Tailnet. Each *Arn is a secret ECS injects.
type DispatchContainers struct {
	Name, Image, PublicURL, WebDist string
	NatsURL, EnvoyURL, FilesBucket  string
	LogGroup, Region, NatsAudience  string
	EcsExec                         bool
	ServiceIdentity                 DispatchServiceIdentity

	CredentialsArn, SigningKeyArn, AgentTokenArn, EnvoyTokenArn string

	SignIn     *DispatchSignIn
	GithubApp  *DispatchGithubApp
	EventStore *DispatchEventStore
	Broker     *DispatchBroker
	Tailnet    *Tailnet
}

type DispatchSignIn struct{ Issuer, ClientID, Group, ClientSecretArn string }

type DispatchGithubApp struct{ ClientID, PemArn string }

type DispatchEventStore struct {
	URL, User, PasswordArn string
	Read                   *DispatchEventStoreRead
}

type DispatchEventStoreRead struct{ User, PasswordArn string }

type DispatchBroker struct {
	URL, Namespace, ServiceAccount, Audience string
	EksName, EksEndpoint, EksCaData          string
}

type Tailnet struct {
	Image     string
	Tags      []string
	Hostname  string
	SecretArn string
}

// DispatchContainerDefinitions is aws:Dispatch's service task's containerDefinitions. Its volumes are
// BrokerCallerContainerName's with Broker, NatsTokenVolume with NatsAudience and TailnetStateVolume with
// Tailnet, each named so in the task.
func DispatchContainerDefinitions(c DispatchContainers) string {
	env := []core.Object{
		environment("HOME", "/home/envoy"),
		environment("DISPATCH_LISTEN_HOST", "0.0.0.0"),
		environment("DISPATCH_PORT", strconv.Itoa(DispatchPort)),
		environment("DISPATCH_IDENTITY", "cookie"),
	}
	env = append(env, c.ServiceIdentity.environment()...)
	if s := c.SignIn; s != nil {
		env = append(env,
			environment("DISPATCH_SIGNIN_ISSUER", s.Issuer),
			environment("DISPATCH_SIGNIN_CLIENT_ID", s.ClientID),
			environment("DISPATCH_SIGNIN_GROUP", s.Group))
	}
	if a := c.GithubApp; a != nil {
		env = append(env, environment("DISPATCH_APP_CLIENT_ID", a.ClientID))
	}
	if c.WebDist != "" {
		env = append(env, environment("DISPATCH_WEB_DIST", c.WebDist))
	}
	config := core.PyJSON(core.Object{
		{Key: "dispatch", Value: core.Object{{Key: "enabled", Value: true}, {Key: "serverUrl", Value: c.PublicURL}}},
		{Key: "envoy", Value: core.Object{{Key: "enabled", Value: true}, {Key: "natsUrls", Value: []string{c.NatsURL}}}},
	}, core.PyJSONOptions{EnsureASCII: true})
	env = append(env,
		environment("DISPATCH_FILE_STORE_BUCKET", c.FilesBucket),
		environment("DISPATCH_LEGION_ENVOY_CONFIG", config),
		environment("ENVOY_URL", c.EnvoyURL),
		environment("ENVOY_ALLOW_REMOTE_NATS", "1"))
	if e := c.EventStore; e != nil {
		env = append(env,
			environment("DISPATCH_CLICKHOUSE_URL", e.URL),
			environment("DISPATCH_CLICKHOUSE_SCHEMA_USER", e.User))
		if r := e.Read; r != nil {
			env = append(env, environment("DISPATCH_CLICKHOUSE_READ_USER", r.User))
		}
	}
	mounts := []core.Object{}
	if br := c.Broker; br != nil {
		env = append(env,
			environment("DISPATCH_AGENT_SECRETS_URL", br.URL),
			environment("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", brokerCallerTokenFile))
		mounts = append(mounts, mountAt(BrokerCallerContainerName, brokerCallerTokenDir, true))
	}
	reader := tokenReader{}
	if c.NatsAudience != "" {
		env = append(env, reader.environment())
		mounts = append(mounts, reader.mount())
	}
	secrets := []core.Object{
		secret("DATABASE_URL", c.CredentialsArn+":database_url::"),
		secret("DISPATCH_SIGNING_KEY", c.SigningKeyArn),
	}
	if s := c.SignIn; s != nil {
		secrets = append(secrets, secret("DISPATCH_SIGNIN_CLIENT_SECRET", s.ClientSecretArn))
	}
	secrets = append(secrets, secret("DISPATCH_AGENT_TOKEN", c.AgentTokenArn), secret("ENVOY_TOKEN", c.EnvoyTokenArn))
	if a := c.GithubApp; a != nil {
		secrets = append(secrets, secret("DISPATCH_APP_PEM_B64", a.PemArn))
	}
	if e := c.EventStore; e != nil {
		secrets = append(secrets, secret("DISPATCH_CLICKHOUSE_SCHEMA_PASSWORD", e.PasswordArn))
		if r := e.Read; r != nil {
			secrets = append(secrets, secret("DISPATCH_CLICKHOUSE_READ_PASSWORD", r.PasswordArn))
		}
	}
	dispatch := core.Object{
		{Key: "name", Value: c.Name},
		{Key: "image", Value: c.Image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
		{Key: "command", Value: []string{dispatchConfigBootstrap}},
		{Key: "portMappings", Value: []core.Object{portMapping(DispatchPort)}},
		{Key: "environment", Value: env},
		{Key: "mountPoints", Value: mounts},
		{Key: "secrets", Value: secrets},
	}
	if c.NatsAudience != "" {
		dispatch = append(dispatch, reader.dependsOn())
	}
	dispatch = append(dispatch,
		core.Field{Key: "healthCheck", Value: core.Object{
			{Key: "command", Value: []string{"CMD-SHELL", "curl -sf http://$(hostname -i | cut -d' ' -f1):" + strconv.Itoa(DispatchPort) + "/healthz || exit 1"}},
			{Key: "interval", Value: 30}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 3}, {Key: "startPeriod", Value: 30},
		}},
		core.Field{Key: "logConfiguration", Value: logConfiguration(c.LogGroup, c.Region, c.Name)},
	)
	containers := []core.Object{append(dispatch, EcsExecLabels(c.EcsExec)...)}
	if br := c.Broker; br != nil {
		containers = append(containers, core.Object{
			{Key: "name", Value: BrokerCallerContainerName},
			{Key: "image", Value: AwsCliImage},
			{Key: "essential", Value: false},
			{Key: "entryPoint", Value: []string{"/bin/sh", "-c"}},
			{Key: "command", Value: []string{brokerCallerTokenLoop}},
			{Key: "memory", Value: 256},
			{Key: "environment", Value: []core.Object{
				environment("AWS_REGION", c.Region),
				environment("EKS_CLUSTER_NAME", br.EksName),
				environment("EKS_CLUSTER_ENDPOINT", br.EksEndpoint),
				environment("EKS_CLUSTER_CA_DATA", br.EksCaData),
				environment("TOKEN_NAMESPACE", br.Namespace),
				environment("TOKEN_SERVICE_ACCOUNT", br.ServiceAccount),
				environment("TOKEN_AUDIENCE", br.Audience),
				environment("TOKEN_SECONDS", "3600"),
				environment("TOKEN_DIR", brokerCallerTokenDir),
				environment("REFRESH_SECONDS", "600"),
				environment("RETRY_SECONDS", "30"),
			}},
			{Key: "mountPoints", Value: []core.Object{mountAt(BrokerCallerContainerName, brokerCallerTokenDir, false)}},
			{Key: "logConfiguration", Value: logConfiguration(c.LogGroup, c.Region, BrokerCallerContainerName)},
		})
	}
	if c.NatsAudience != "" {
		containers = append(containers, TokenWriter{Image: c.Image, Audience: c.NatsAudience, LogGroup: c.LogGroup, Region: c.Region, Essential: true}.container())
	}
	if t := c.Tailnet; t != nil {
		containers = append(containers, TailnetSidecar(*t, c.LogGroup, c.Region, DispatchPort))
	}
	return core.PyJSON(containers, core.PyJSONOptions{EnsureASCII: true})
}

// TailnetSidecar is the Tailscale container that serves port on the tailnet as HTTPS, for aws:Dispatch and
// aws:SecretsBroker, keeping its node's state on TailnetStateVolume.
func TailnetSidecar(t Tailnet, group, region string, port int) core.Object {
	serve := `{"TCP":{"443":{"HTTPS":true}},"Web":{"${TS_CERT_DOMAIN}:443":{"Handlers":{"/":{"Proxy":"http://127.0.0.1:` + strconv.Itoa(port) + `"}}}}}`
	script := strings.Join([]string{
		"set -eu;",
		"mkdir -p /tmp/ts;",
		"echo '" + serve + "' > /tmp/ts/serve.json;",
		`export TS_AUTHKEY="${TS_OAUTH_SECRET}?ephemeral=false&preauthorized=true";`,
		"unset TS_OAUTH_SECRET;",
		"exec /usr/local/bin/containerboot",
	}, " ")
	return core.Object{
		{Key: "name", Value: "tailscale-sidecar"},
		{Key: "image", Value: t.Image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-c"}},
		{Key: "command", Value: []string{script}},
		{Key: "environment", Value: []core.Object{
			environment("TS_HOSTNAME", t.Hostname),
			environment("TS_USERSPACE", "true"),
			environment("TS_STATE_DIR", tailnetStateDir),
			environment("TS_SERVE_CONFIG", "/tmp/ts/serve.json"),
			environment("TS_EXTRA_ARGS", "--advertise-tags="+strings.Join(t.Tags, ",")),
			environment("TS_AUTH_ONCE", "true"),
		}},
		{Key: "secrets", Value: []core.Object{secret("TS_OAUTH_SECRET", t.SecretArn)}},
		{Key: "mountPoints", Value: []core.Object{mountAt(TailnetStateVolume, tailnetStateDir, false)}},
		{Key: "logConfiguration", Value: logConfiguration(group, region, "tailscale-sidecar")},
	}
}
