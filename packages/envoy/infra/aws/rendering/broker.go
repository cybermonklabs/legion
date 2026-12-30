package rendering

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	brokerStartPrefix  = "set -eu; umask 077; "
	brokerExec         = "exec /usr/local/bin/envoy-broker"
	defaultPodAudience = "agent-secrets"
)

// Broker is aws:SecretsBroker's service task, every value resolved: the broker container, named Name, and the
// tailnet sidecar with Tailnet. Each *Arn is a secret ECS injects; the broker's start writes each secret it reads
// from a file to a file only its user reads.
type Broker struct {
	Name, Image, PublicURL, SecretsPrefix, KeyArn string
	DatabaseURL, LogGroup, Region                 string

	EksOidcIssuer, PodTokenAudience, MachineLoginURL string
	ApiAccounts, Services, ServiceLogins             string

	SignIn  *BrokerSignIn
	Nats    *BrokerNats
	Tailnet *Tailnet
}

type BrokerSignIn struct{ Issuer, ClientID, Domain, ClientSecretArn string }

// BrokerNats is the NATS auth service's settings: the hub, the three seeds' secrets, the account's STS issuer
// (BROKER_AWS_STS_ISSUER), the audience each service's token carries (BROKER_NATS_AWS_AUDIENCE) and
// BROKER_NATS_SERVICES (NatsServicesSetting).
type BrokerNats struct {
	URLs                                []string
	SeedArn, IssuerSeedArn, XkeySeedArn string
	StsIssuer, Audience, Services       string
}

// NatsService is one AWS service the NATS auth service admits: its kind, its machine id where the kind takes one,
// and its task role, which its STS identity token names in its principal_id claim.
type NatsService struct{ Kind, MachineID, RoleArn string }

var natsServiceKinds = map[string]bool{
	natsgrant.KindListener: true, natsgrant.KindWebhookListener: true, natsgrant.KindDispatch: true, natsgrant.KindRoleService: false,
}

var roleARN = regexp.MustCompile(`^arn:aws:iam::[0-9]{12}:role/([A-Za-z0-9+.@_-]+/)*[A-Za-z0-9+.@_-]{1,64}$`)

// CheckNatsService refuses, naming input, an entry of a kind no AWS service takes, a machine id where the kind
// takes none, a missing machine id or one no BROKER_NATS_SERVICES entry takes where it takes one, and a machine id of
// Dispatch's that is no token of a role send's subject.
func CheckNatsService(input, kind, machine string) error {
	onMachine, known := natsServiceKinds[kind]
	switch {
	case !known:
		return core.InputErrorf(input, "%s.kind %q is no kind an AWS service takes: listener, webhook-listener, dispatch or role-service", input, kind)
	case !onMachine && machine != "":
		return core.InputErrorf(input, "%s names machine id %q, and a %s entry takes none", input, machine, kind)
	case onMachine && (!natsgrant.ServiceMachineID(machine) || bus.CheckListenerMachineID(machine) != nil):
		return core.InputErrorf(input, "%s names the machine id %q, which no BROKER_NATS_SERVICES entry takes", input, machine)
	}
	if kind == natsgrant.KindDispatch {
		if _, err := native.RoleSendSubject(native.RoleCallerDispatch, machine, ""); err != nil {
			return core.InputErrorf(input, "%s names the machine id %q, by which Dispatch cannot send to a role: %w", input, machine, err)
		}
	}
	return nil
}

// NatsServicesSetting is BROKER_NATS_SERVICES for an AWS setup: each service's kind, its machine or -, every project,
// and its task role's ARN, the account the auth service's STS provider reads. It refuses, naming natsServices[i], an
// entry CheckNatsService refuses, an ARN that names no role or holds = or , (which separate an entry's fields), and a
// role a second entry names: each service has a principal of its own.
func NatsServicesSetting(services []NatsService) (string, error) {
	entries := make([]string, len(services))
	seen := map[string]int{}
	for i, s := range services {
		input := fmt.Sprintf("natsServices[%d]", i)
		if err := CheckNatsService(input, s.Kind, s.MachineID); err != nil {
			return "", err
		}
		if !roleARN.MatchString(s.RoleArn) {
			return "", core.InputErrorf(input, "%s.roleArn %q is not an IAM role's ARN, arn:aws:iam::<account>:role/<path/name>, which the auth service reads: a service's STS identity token names its task role", input, s.RoleArn)
		}
		if other, twice := seen[s.RoleArn]; twice {
			return "", core.InputErrorf(input, "%s names the role natsServices[%d] names: give each service a task role of its own", input, other)
		}
		seen[s.RoleArn] = i
		entries[i] = s.name() + "/*=" + s.RoleArn
	}
	return strings.Join(entries, " "), nil
}

// NatsServiceNames is each of services as <kind>/<machine id>, with - for a kind that takes no machine id. It refuses,
// naming natsServices[i], a second listener of one machine id, whatever its kind: the two would share their durables.
func NatsServiceNames(services []NatsService) ([]string, error) {
	names := make([]string, len(services))
	listeners := map[string]int{}
	for i, s := range services {
		names[i] = s.name()
		if s.Kind != natsgrant.KindListener && s.Kind != natsgrant.KindWebhookListener {
			continue
		}
		input := fmt.Sprintf("natsServices[%d]", i)
		if other, twice := listeners[s.MachineID]; twice {
			return nil, core.InputErrorf(input, "%s names the machine id %q, which natsServices[%d] names: one listener serves a machine id", input, s.MachineID, other)
		}
		listeners[s.MachineID] = i
	}
	return names, nil
}

func (s NatsService) name() string { return s.Kind + "/" + cmp.Or(s.MachineID, "-") }

// CheckNatsListener refuses a listener that signs in through the auth service as a kind that its webhooks do not take:
// the hub lets a webhook-listener alone publish GitHub's and CI's messages. names are the auth service's
// NatsServiceNames.
func CheckNatsListener(machine string, webhooks, names []string) error {
	kind := natsgrant.KindListener
	if slices.Contains(webhooks, "github") {
		kind = natsgrant.KindWebhookListener
	}
	if slices.Contains(names, kind+"/"+machine) {
		return nil
	}
	return core.InputErrorf("natsServiceNames", "natsServiceNames %q holds no %s/%s: a listener with webhooks %q signs in as the kind %s, and the hub refuses GitHub's messages from any other; give its entry of aws:SecretsBroker's natsServices that kind", names, kind, machine, webhooks, kind)
}

// CheckStsIssuer refuses, naming input, an issuer URL the auth service cannot read keys from: not https, or holding a
// user, a query or a fragment.
func CheckStsIssuer(input, issuer string) error {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || strings.ContainsAny(issuer, "@?#") {
		return core.InputErrorf(input, "%s %q is not an issuer URL, https://<host>[/<path>] with no user, query or fragment: give the issuer of the account's outbound identity federation", input, issuer)
	}
	return nil
}

type secretFile struct{ variable, file, arn string }

func BrokerContainerDefinitions(b Broker) string {
	env := []core.Object{
		environment("AWS_REGION", b.Region),
		environment("BROKER_LISTEN_ADDR", "0.0.0.0:"+strconv.Itoa(BrokerPort)),
		environment("BROKER_PUBLIC_URL", b.PublicURL),
		environment("BROKER_SECRETS_PREFIX", b.SecretsPrefix),
		environment("BROKER_SECRETS_KMS_KEY_ARN", b.KeyArn),
	}
	if b.EksOidcIssuer != "" {
		env = append(env,
			environment("BROKER_K8S_OIDC_ISSUER", "https://"+strings.TrimPrefix(b.EksOidcIssuer, "https://")),
			environment("BROKER_K8S_OIDC_AUDIENCE", cmp.Or(b.PodTokenAudience, defaultPodAudience)))
	}
	var files []secretFile
	if s := b.SignIn; s != nil {
		files = append(files, secretFile{"AGENT_SECRETS_SIGNIN_CLIENT_SECRET", "/home/envoy/signin-client-secret", s.ClientSecretArn})
		env = append(env,
			environment("BROKER_SIGNIN_ISSUER", s.Issuer),
			environment("BROKER_SIGNIN_CLIENT_ID", s.ClientID),
			environment("BROKER_SIGNIN_CLIENT_SECRET_FILE", files[0].file),
			environment("BROKER_SIGNIN_DOMAIN", s.Domain))
	} else {
		env = append(env, environment("BROKER_SIGNIN", "off"))
	}
	if b.ApiAccounts != "" {
		env = append(env, environment("BROKER_API_ACCOUNTS", b.ApiAccounts))
	}
	if b.MachineLoginURL != "" {
		env = append(env, environment("BROKER_MACHINE_LOGIN_URL", b.MachineLoginURL))
	}
	env = append(env, environment("BROKER_TRUSTED_PROXY_HEADER", "X-Forwarded-For"))
	if b.Services != "" {
		env = append(env, environment("BROKER_SERVICES", b.Services))
	}
	if b.ServiceLogins != "" {
		env = append(env, environment("BROKER_SERVICE_LOGINS", b.ServiceLogins))
	}
	env = append(env, environment("BROKER_DATABASE_URL", b.DatabaseURL))
	if n := b.Nats; n != nil {
		seeds := []secretFile{
			{"AGENT_SECRETS_NATS_SEED", "/home/envoy/nats-seed", n.SeedArn},
			{"AGENT_SECRETS_NATS_ISSUER_SEED", "/home/envoy/nats-issuer-seed", n.IssuerSeedArn},
			{"AGENT_SECRETS_NATS_XKEY_SEED", "/home/envoy/nats-xkey-seed", n.XkeySeedArn},
		}
		files = append(files, seeds...)
		env = append(env,
			environment("BROKER_NATS_URLS", strings.Join(n.URLs, ",")),
			environment("BROKER_NATS_SEED_FILE", seeds[0].file),
			environment("BROKER_NATS_ISSUER_SEED_FILE", seeds[1].file),
			environment("BROKER_NATS_XKEY_SEED_FILE", seeds[2].file),
			environment("BROKER_AWS_STS_ISSUER", n.StsIssuer),
			environment("BROKER_NATS_AWS_AUDIENCE", n.Audience),
			environment("BROKER_NATS_SERVICES", n.Services))
	}
	command, secrets := brokerExec, []core.Object{}
	if len(files) > 0 {
		command = brokerStartPrefix
		for _, f := range files {
			command += "printf '%s' \"$" + f.variable + "\" > " + f.file + "; unset " + f.variable + "; "
			secrets = append(secrets, secret(f.variable, f.arn))
		}
		command += brokerExec
	}
	container := core.Object{
		{Key: "name", Value: b.Name},
		{Key: "image", Value: b.Image},
		{Key: "essential", Value: true},
		{Key: "entryPoint", Value: []string{"/bin/sh", "-ec"}},
		{Key: "command", Value: []string{command}},
		{Key: "portMappings", Value: []core.Object{portMapping(BrokerPort)}},
		{Key: "environment", Value: env},
		{Key: "secrets", Value: secrets},
		{Key: "healthCheck", Value: core.Object{
			{Key: "command", Value: []string{"CMD-SHELL", "curl -sf http://127.0.0.1:" + strconv.Itoa(BrokerPort) + "/healthz || exit 1"}},
			{Key: "interval", Value: 30}, {Key: "timeout", Value: 5}, {Key: "retries", Value: 3}, {Key: "startPeriod", Value: 30},
		}},
		{Key: "logConfiguration", Value: logConfiguration(b.LogGroup, b.Region, b.Name)},
	}
	containers := []core.Object{container}
	if t := b.Tailnet; t != nil {
		containers = append(containers, TailnetSidecar(*t, b.LogGroup, b.Region, BrokerPort))
	}
	return core.PyJSON(containers, core.PyJSONOptions{})
}
