package rendering

import (
	"cmp"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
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
	URLs                                           []string
	SeedArn, IssuerSeedArn, XkeySeedArn            string
	StsIssuer, Audience, Services                  string
	ProtectedProjects, ProtectedListenerMachineIDs []string
}

// NatsService is one AWS service the NATS auth service admits: its kind, its machine id where the kind takes one,
// and its task role, which its STS identity token names in its principal_id claim.
type NatsService struct{ Kind, MachineID, RoleArn string }

const (
	roleServiceRPCKind     = "role-service-rpc"
	roleServiceStorageKind = "role-service-storage"
)

// NatsServiceKinds are the kinds an AWS service's entry takes, each true where it names a machine.
var NatsServiceKinds = map[string]bool{
	"listener": true, "dispatch": true, "topology": false,
	roleServiceRPCKind: false, roleServiceStorageKind: false,
}

var roleARN = regexp.MustCompile(`^arn:aws:iam::[0-9]{12}:role/([A-Za-z0-9+.@_-]+/)*[A-Za-z0-9+.@_-]{1,64}$`)

func roleServicePair(a, b string) bool {
	return (a == roleServiceRPCKind && b == roleServiceStorageKind) ||
		(a == roleServiceStorageKind && b == roleServiceRPCKind)
}

// CheckNatsService refuses, naming input, an entry of a kind no AWS service takes, a machine id where the kind
// takes none, and a missing machine id or one no BROKER_NATS_SERVICES entry takes where it takes one.
func CheckNatsService(input, kind, machine string) error {
	onMachine, known := NatsServiceKinds[kind]
	switch {
	case !known:
		return core.InputErrorf(input, "%s.kind %q is no kind an AWS service takes: listener, dispatch, topology, role-service-rpc or role-service-storage", input, kind)
	case !onMachine && machine != "":
		return core.InputErrorf(input, "%s names machine id %q, and a %s entry takes none", input, machine, kind)
	case onMachine && (!natsgrant.ServiceMachineID(machine) || bus.CheckListenerMachineID(machine) != nil):
		return core.InputErrorf(input, "%s names the machine id %q, which no BROKER_NATS_SERVICES entry takes", input, machine)
	}
	return nil
}

// NatsServicesSetting is BROKER_NATS_SERVICES for an AWS setup: each service's kind, its machine or -, every project,
// and its task role's ARN, the account the auth service's STS provider reads. Only the exact role-service-rpc and
// role-service-storage pair may share a task role ARN, since each connects under its own CONNECT user.
func NatsServicesSetting(services []NatsService) (string, error) {
	type seenRole struct {
		first int
		kind  string
		count int
	}
	entries := make([]string, len(services))
	seen := map[string]seenRole{}
	for i, s := range services {
		input := fmt.Sprintf("natsServices[%d]", i)
		if err := CheckNatsService(input, s.Kind, s.MachineID); err != nil {
			return "", err
		}
		if !roleARN.MatchString(s.RoleArn) {
			return "", core.InputErrorf(input, "%s.roleArn %q is not an IAM role's ARN, arn:aws:iam::<account>:role/<path/name>, which the auth service reads: a service's STS identity token names its task role", input, s.RoleArn)
		}
		if prev, twice := seen[s.RoleArn]; twice {
			if prev.count != 1 || !roleServicePair(prev.kind, s.Kind) {
				return "", core.InputErrorf(input, "%s names the role natsServices[%d] names: give each service a task role of its own", input, prev.first)
			}
			prev.count++
			seen[s.RoleArn] = prev
		} else {
			seen[s.RoleArn] = seenRole{first: i, kind: s.Kind, count: 1}
		}
		entries[i] = s.Kind + "/" + cmp.Or(s.MachineID, "-") + "/*=" + s.RoleArn
	}
	return strings.Join(entries, " "), nil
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
		if len(n.ProtectedProjects) != 0 {
			env = append(env,
				environment("BROKER_NATS_LEGION_PROJECTS", strings.Join(n.ProtectedProjects, ",")),
				environment("BROKER_NATS_LISTENER_MACHINE_IDS", strings.Join(n.ProtectedListenerMachineIDs, ",")))
		}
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
