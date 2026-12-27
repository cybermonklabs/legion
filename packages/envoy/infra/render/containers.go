package render

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/sjawhar/envoy/infra/aws/rendering"
)

type stringFlag struct{ name, input, help string }

type containerFlags struct {
	s      *subcommand
	values map[string]*string
	lists  map[string]*stringList
	given  map[string]bool
}

func newContainerFlags(name, synopsis string, stderr io.Writer, values []stringFlag, lists []stringFlag) *containerFlags {
	inputs := map[string]string{}
	for _, f := range append(append([]stringFlag(nil), values...), lists...) {
		if f.input != "" {
			inputs[f.input] = f.name
		}
	}
	c := &containerFlags{s: newSubcommand(name, synopsis, stderr, inputs), values: map[string]*string{}, lists: map[string]*stringList{}}
	for _, f := range values {
		c.values[f.name] = c.s.fs.String(f.name, "", f.help)
	}
	for _, f := range lists {
		list := &stringList{}
		c.lists[f.name] = list
		c.s.fs.Var(list, f.name, f.help)
	}
	return c
}

func (c *containerFlags) get(name string) string { return *c.values[name] }

func (c *containerFlags) parse(args []string, required ...string) (int, bool) {
	given, code, stop := c.s.parse(args, required...)
	c.given = given
	return code, stop
}

func (c *containerFlags) group(names ...string) (bool, error) {
	var set, unset []string
	for _, n := range names {
		if c.given[n] {
			set = append(set, "--"+n)
		} else {
			unset = append(unset, "--"+n)
		}
	}
	if len(set) > 0 && len(unset) > 0 {
		return false, fmt.Errorf("%s given without %s: give them together, or none", strings.Join(set, ", "), strings.Join(unset, ", "))
	}
	return len(unset) == 0, nil
}

func (c *containerFlags) print(stdout io.Writer, definitions string) int {
	return c.s.print(stdout, definitions+"\n")
}

var commonContainerFlags = []stringFlag{
	{"image", "image", "image: the image the task's containers run, by digest"},
	{"region", "", "the region, as ECS's awslogs driver and AWS_REGION name it"},
	{"log-group", "", "the task's log group"},
}

var tailnetFlags = []stringFlag{
	{"tailnet-image", "tailnet.image", "tailnet.image: the Tailscale sidecar's image"},
	{"tailnet-hostname", "tailnet.hostname", "tailnet.hostname"},
	{"tailnet-client-secret-arn", "tailnet.clientSecretArn", "tailnet.clientSecretArn: the OAuth client's secret, which ECS injects"},
}

func (c *containerFlags) tailnet() (*rendering.Tailnet, error) {
	on, err := c.group("tailnet-image", "tailnet-hostname", "tailnet-client-secret-arn", "tailnet-tag")
	if err != nil || !on {
		return nil, err
	}
	return &rendering.Tailnet{
		Image: c.get("tailnet-image"), Tags: *c.lists["tailnet-tag"], Hostname: c.get("tailnet-hostname"),
		SecretArn: c.get("tailnet-client-secret-arn"),
	}, nil
}

func dispatchContainers(args []string, stdout, stderr io.Writer) int {
	values := append(append([]stringFlag{
		{"name", "", "the component's name, which names Dispatch's container"},
		{"public-url", "", "Dispatch's URL, https://<listener.hostname> or https://<tailnet.dnsName>"},
		{"nats-url", "natsUrl", "natsUrl"},
		{"envoy-url", "envoyUrl", "envoyUrl"},
		{"files-bucket", "", "the files bucket the component makes"},
		{"credentials-secret-arn", "", "the database credentials' secret the component makes"},
		{"signing-key-secret-arn", "signingKeySecretArn", "signingKeySecretArn, or the secret the component makes"},
		{"agent-token-secret-arn", "agentTokenSecretArn", "agentTokenSecretArn, or the secret the component makes"},
		{"envoy-api-token-secret-arn", "envoyApiTokenSecretArn", "envoyApiTokenSecretArn"},
		{"web-dist", "webDist", "webDist"},
		{"nats-audience", "natsAudience", "natsAudience: with it, the task's token writer and NATS_SERVICE_TOKEN_FILE"},
		{"sign-in-issuer", "signIn.issuer", "signIn.issuer"},
		{"oidc-issuer", "oidcIssuer", "named service-token issuers, <alias>=<https URL>[,<alias>=<https URL>...]"},
		{"oidc-audience", "oidcAudience", "the service-token audience, separate from browser sign-in"},
		{"sign-in-client-id", "", "the sign-in client the component makes"},
		{"sign-in-group", "signIn.group", "signIn.group"},
		{"sign-in-client-secret-arn", "signInClientSecretArn", "signInClientSecretArn"},
		{"github-app-client-id", "githubAppClientId", "githubAppClientId"},
		{"github-app-pem-secret-arn", "githubAppPemSecretArn", "githubAppPemSecretArn"},
		{"event-store-url", "eventStore.url", "eventStore.url"},
		{"event-store-schema-user", "eventStore.schemaUser", "eventStore.schemaUser"},
		{"event-store-schema-password-secret-arn", "eventStore.schemaPasswordSecretArn", "eventStore.schemaPasswordSecretArn"},
		{"event-store-read-user", "eventStore.readUser", "eventStore.readUser"},
		{"event-store-read-password-secret-arn", "eventStore.readPasswordSecretArn", "eventStore.readPasswordSecretArn"},
		{"broker-url", "broker.url", "broker.url"},
		{"broker-namespace", "broker.namespace", "broker.namespace"},
		{"broker-service-account", "broker.serviceAccount", "broker.serviceAccount"},
		{"broker-audience", "broker.audience", "broker.audience"},
		{"eks-cluster-name", "broker.eksClusterName", "broker.eksClusterName"},
		{"eks-cluster-endpoint", "broker.eksClusterEndpoint", "broker.eksClusterEndpoint"},
		{"eks-cluster-ca-data", "broker.eksClusterCaData", "broker.eksClusterCaData"},
	}, commonContainerFlags...), tailnetFlags...)
	c := newContainerFlags("dispatch-containers", "--name <n> --image <ref> --public-url <url> --nats-url <url> --envoy-url <url> ... [flags]",
		stderr, values, []stringFlag{
			{"tailnet-tag", "tailnet.tags", "tailnet.tags: one tag; give it once per tag"},
			{"oidc-sts-issuer", "oidcStsIssuers", "one configured alias whose verified principal_id supplies the stable AWS role"},
			{"project-visibility-reader", "projectVisibilityReaders", "one exact <subject or STS role ARN>=<issuer alias> for the public-visibility route only"},
		})
	ecsExec := c.s.fs.Bool("ecs-exec", false, "ecsExec")
	if code, stop := c.parse(args, "name", "image", "public-url", "nats-url", "envoy-url", "files-bucket", "region", "log-group",
		"credentials-secret-arn", "signing-key-secret-arn", "agent-token-secret-arn", "envoy-api-token-secret-arn"); stop {
		return code
	}
	if c.given["nats-audience"] {
		if err := rendering.CheckNatsAudience("natsAudience", c.get("nats-audience")); err != nil {
			return c.s.refusedInput(err)
		}
	}
	d := rendering.DispatchContainers{
		Name: c.get("name"), Image: c.get("image"), PublicURL: c.get("public-url"), WebDist: c.get("web-dist"),
		NatsURL: c.get("nats-url"), EnvoyURL: c.get("envoy-url"), FilesBucket: c.get("files-bucket"),
		LogGroup: c.get("log-group"), Region: c.get("region"), NatsAudience: c.get("nats-audience"), EcsExec: *ecsExec,
		CredentialsArn: c.get("credentials-secret-arn"), SigningKeyArn: c.get("signing-key-secret-arn"),
		AgentTokenArn: c.get("agent-token-secret-arn"), EnvoyTokenArn: c.get("envoy-api-token-secret-arn"),
		ServiceIdentity: rendering.DispatchServiceIdentity{
			Issuer: c.get("oidc-issuer"), Audience: c.get("oidc-audience"),
			STSIssuers: *c.lists["oidc-sts-issuer"], ProjectVisibilityReaders: *c.lists["project-visibility-reader"],
		},
	}
	if err := d.ServiceIdentity.Check(); err != nil {
		return c.s.refusedInput(err)
	}
	groups := []struct {
		names []string
		set   func()
	}{
		{[]string{"sign-in-issuer", "sign-in-client-id", "sign-in-group", "sign-in-client-secret-arn"}, func() {
			d.SignIn = &rendering.DispatchSignIn{Issuer: c.get("sign-in-issuer"), ClientID: c.get("sign-in-client-id"),
				Group: c.get("sign-in-group"), ClientSecretArn: c.get("sign-in-client-secret-arn")}
		}},
		{[]string{"github-app-client-id", "github-app-pem-secret-arn"}, func() {
			d.GithubApp = &rendering.DispatchGithubApp{ClientID: c.get("github-app-client-id"), PemArn: c.get("github-app-pem-secret-arn")}
		}},
		{[]string{"event-store-url", "event-store-schema-user", "event-store-schema-password-secret-arn"}, func() {
			d.EventStore = &rendering.DispatchEventStore{URL: c.get("event-store-url"), User: c.get("event-store-schema-user"),
				PasswordArn: c.get("event-store-schema-password-secret-arn")}
		}},
		{[]string{"broker-url", "broker-namespace", "broker-service-account", "broker-audience", "eks-cluster-name", "eks-cluster-endpoint", "eks-cluster-ca-data"}, func() {
			d.Broker = &rendering.DispatchBroker{URL: c.get("broker-url"), Namespace: c.get("broker-namespace"),
				ServiceAccount: c.get("broker-service-account"), Audience: c.get("broker-audience"), EksName: c.get("eks-cluster-name"),
				EksEndpoint: c.get("eks-cluster-endpoint"), EksCaData: c.get("eks-cluster-ca-data")}
		}},
	}
	for _, g := range groups {
		on, err := c.group(g.names...)
		if err != nil {
			return c.s.usage(err.Error())
		}
		if on {
			g.set()
		}
	}
	read, err := c.group("event-store-read-user", "event-store-read-password-secret-arn")
	if err != nil {
		return c.s.usage(err.Error())
	}
	if read {
		if d.EventStore == nil {
			return c.s.usage("--event-store-read-user and --event-store-read-password-secret-arn given without the event store's flags (--event-store-url and the rest)")
		}
		d.EventStore.Read = &rendering.DispatchEventStoreRead{User: c.get("event-store-read-user"),
			PasswordArn: c.get("event-store-read-password-secret-arn")}
	}
	tailnet, err := c.tailnet()
	if err != nil {
		return c.s.usage(err.Error())
	}
	d.Tailnet = tailnet
	return c.print(stdout, rendering.DispatchContainerDefinitions(d))
}

func secretsBrokerContainers(args []string, stdout, stderr io.Writer) int {
	values := append(append([]stringFlag{
		{"name", "", "the component's name; the broker's container is <name>-broker"},
		{"public-url", "", "the broker's URL, https://<hostname> or https://<tailnet.dnsName>"},
		{"secrets-prefix", "secretsPrefix", "secretsPrefix"},
		{"kms-key-arn", "", "the agent secrets' key the component makes"},
		{"database-url", "", "BROKER_DATABASE_URL, the broker's own login on its store"},
		{"eks-oidc-issuer-url", "eksOidcIssuerUrl", "eksOidcIssuerUrl"},
		{"pod-token-audience", "podTokenAudience", "podTokenAudience"},
		{"machine-login-url", "machineLoginUrl", "machineLoginUrl"},
		{"sign-in-issuer", "signInIssuer", "signInIssuer, Google's where it is left out"},
		{"sign-in-client-id", "signInClientId", "signInClientId"},
		{"sign-in-domain", "signInDomain", "signInDomain"},
		{"sign-in-client-secret-arn", "signInClientSecretArn", "signInClientSecretArn"},
		{"nats-seed-secret-arn", "natsSeedSecretArn", "natsSeedSecretArn"},
		{"nats-issuer-seed-secret-arn", "natsIssuerSeedSecretArn", "natsIssuerSeedSecretArn"},
		{"nats-xkey-seed-secret-arn", "natsXkeySeedSecretArn", "natsXkeySeedSecretArn"},
		{"sts-issuer", "stsIssuer", "stsIssuer: the account's outbound identity federation issuer"},
		{"nats-audience", "natsAudience", "natsAudience: the audience each service's token carries"},
	}, commonContainerFlags...), tailnetFlags...)
	c := newContainerFlags("secrets-broker-containers", "--name <n> --image <ref> --public-url <url> --secrets-prefix <p> --kms-key-arn <arn> --database-url <url> ... [flags]",
		stderr, values, []stringFlag{
			{"tailnet-tag", "tailnet.tags", "tailnet.tags: one tag; give it once per tag"},
			{"api-account", "apiAccounts", "apiAccounts: one <caller>=<subject>; give it once per entry"},
			{"service", "services", "services: one <service>=<subject>; give it once per entry"},
			{"service-login", "serviceLogins", "serviceLogins: one <subject>=<service>; give it once per entry"},
			{"nats-url", "natsUrls", "natsUrls: one hub URL; give it once per URL"},
			{"nats-service", "natsServices", "natsServices: one <kind>/<machine id or ->=<task role ARN>; give it once per service"},
		})
	if code, stop := c.parse(args, "name", "image", "public-url", "secrets-prefix", "kms-key-arn", "database-url", "region", "log-group"); stop {
		return code
	}
	b := rendering.Broker{
		Name: c.get("name") + "-broker", Image: c.get("image"), PublicURL: c.get("public-url"), SecretsPrefix: c.get("secrets-prefix"),
		KeyArn: c.get("kms-key-arn"), DatabaseURL: c.get("database-url"), LogGroup: c.get("log-group"), Region: c.get("region"),
		EksOidcIssuer: c.get("eks-oidc-issuer-url"), PodTokenAudience: c.get("pod-token-audience"), MachineLoginURL: c.get("machine-login-url"),
		ApiAccounts: strings.Join(*c.lists["api-account"], " "), Services: strings.Join(*c.lists["service"], " "),
		ServiceLogins: strings.Join(*c.lists["service-login"], " "),
	}
	signIn, err := c.group("sign-in-client-id", "sign-in-domain", "sign-in-client-secret-arn")
	if err != nil {
		return c.s.usage(err.Error())
	}
	if signIn {
		issuer := c.get("sign-in-issuer")
		if issuer == "" {
			issuer = "https://accounts.google.com"
		}
		b.SignIn = &rendering.BrokerSignIn{Issuer: issuer, ClientID: c.get("sign-in-client-id"), Domain: c.get("sign-in-domain"),
			ClientSecretArn: c.get("sign-in-client-secret-arn")}
	}
	nats, err := c.group("nats-url", "nats-seed-secret-arn", "nats-issuer-seed-secret-arn", "nats-xkey-seed-secret-arn", "sts-issuer", "nats-audience")
	if err != nil {
		return c.s.usage(err.Error())
	}
	if !nats && c.given["nats-service"] {
		return c.s.usage("--nats-service given without the NATS auth service's flags (--nats-url and the rest)")
	}
	if nats {
		if err := rendering.CheckStsIssuer("stsIssuer", c.get("sts-issuer")); err != nil {
			return c.s.refusedInput(err)
		}
		if err := rendering.CheckNatsAudience("natsAudience", c.get("nats-audience")); err != nil {
			return c.s.refusedInput(err)
		}
		var services []rendering.NatsService
		for i, entry := range *c.lists["nats-service"] {
			head, arn, named := strings.Cut(entry, "=")
			kind, machine, _ := strings.Cut(head, "/")
			if !named {
				return c.s.refused("nats-service", fmt.Errorf("natsServices[%d] %q is not <kind>/<machine id or ->=<task role ARN>", i, entry))
			}
			if machine == "-" {
				machine = ""
			}
			services = append(services, rendering.NatsService{Kind: kind, MachineID: machine, RoleArn: arn})
		}
		setting, err := rendering.NatsServicesSetting(services)
		if err != nil {
			return c.s.refused("nats-service", err)
		}
		b.Nats = &rendering.BrokerNats{
			URLs: *c.lists["nats-url"], SeedArn: c.get("nats-seed-secret-arn"), IssuerSeedArn: c.get("nats-issuer-seed-secret-arn"),
			XkeySeedArn: c.get("nats-xkey-seed-secret-arn"), StsIssuer: c.get("sts-issuer"), Audience: c.get("nats-audience"), Services: setting,
		}
	}
	tailnet, err := c.tailnet()
	if err != nil {
		return c.s.usage(err.Error())
	}
	b.Tailnet = tailnet
	return c.print(stdout, rendering.BrokerContainerDefinitions(b))
}

func roleServiceProvisionContainers(args []string, stdout, stderr io.Writer) int {
	c := newContainerFlags("role-service-provision-containers",
		"--image <ref> --nats-url <url>... --nats-audience <aud> --authority-address <address> --buckets-seed-secret-arn <arn> --hub-auth-config <text> --region <r> --log-group <g>", stderr,
		append([]stringFlag{
			{"nats-audience", "natsAudience", "natsAudience: the audience the job's token writer asks STS for"},
			{"authority-address", "", "the generation authority's address, postgres://role_generation_provision@<authorityEndpoint>:5432/role_generation?sslmode=verify-full&sslrootcert=/etc/ssl/rds/global-bundle.pem in the component"},
			{"buckets-seed-secret-arn", "bucketsSeedSecretArn", "bucketsSeedSecretArn: the secret holding the hub's buckets user's seed, which ECS injects"},
			{"hub-auth-config", "hubAuthConfig", "the hub's actual final resolved authorization configuration text"},
		}, commonContainerFlags...),
		[]stringFlag{{"nats-url", "natsUrls", "natsUrls: one hub URL; give it once per URL"}})
	if code, stop := c.parse(args, "image", "nats-url", "nats-audience", "authority-address", "buckets-seed-secret-arn", "hub-auth-config", "region", "log-group"); stop {
		return code
	}
	if err := rendering.CheckNatsAudience("natsAudience", c.get("nats-audience")); err != nil {
		return c.s.refusedInput(err)
	}
	if strings.ContainsAny(c.get("authority-address"), "\r\n") {
		return c.s.refused("authority-address", errors.New("holds a line break"))
	}
	if strings.TrimSpace(c.get("hub-auth-config")) == "" {
		return c.s.refused("hub-auth-config", errors.New("hubAuthConfig must contain the hub's actual final resolved configuration"))
	}
	return c.print(stdout, rendering.ProvisionContainerDefinitions(rendering.Provision{
		Image: c.get("image"), Audience: c.get("nats-audience"), NatsURLs: *c.lists["nats-url"],
		AuthorityAddress: c.get("authority-address"), BucketsSeedArn: c.get("buckets-seed-secret-arn"),
		LogGroup: c.get("log-group"), Region: c.get("region"),
		HubAuthConfig: c.get("hub-auth-config"),
	}))
}
