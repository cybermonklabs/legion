//go:build awssetup

package aws_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/nats-io/nuid"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	envoyaws "github.com/sjawhar/envoy/infra/aws"
	"github.com/sjawhar/envoy/infra/buckets"
	envoynats "github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	setupRegion   = "example-region-1"
	setupAudience = "example-nats-login"
	setupZone     = "example-namespace.internal.example"
	setupMachine  = "example-machine"
	setupProject  = "EXAMPLE"
)

type setupKeys struct {
	auth, issuer, xkey, buckets, provision nkeys.KeyPair
}

func newSetupKeys(t *testing.T) setupKeys {
	t.Helper()
	make := func(create func() (nkeys.KeyPair, error)) nkeys.KeyPair {
		pair, err := create()
		require.NoError(t, err)
		return pair
	}
	return setupKeys{
		auth: make(nkeys.CreateUser), issuer: make(nkeys.CreateAccount), xkey: make(nkeys.CreateCurveKeys),
		buckets: make(nkeys.CreateUser), provision: make(nkeys.CreateUser),
	}
}

func publicKey(t *testing.T, pair nkeys.KeyPair) string {
	t.Helper()
	key, err := pair.PublicKey()
	require.NoError(t, err)
	return key
}

func seedOf(t *testing.T, pair nkeys.KeyPair) string {
	t.Helper()
	seed, err := pair.Seed()
	require.NoError(t, err)
	return string(seed)
}

// awsSetup is the tasks of one setup: each comes from the component that a stack would use.
type awsSetup struct {
	keys                              setupKeys
	hub                               []*setupTask
	topology                          *setupTask
	brokerDatabase, broker            *setupTask
	buckets, listener, dispatchListen *setupTask
	dispatchDatabase, dispatch        *setupTask
	roles, fanout, reads              *setupTask
	urls                              []string
	operator, stranger                string
	services                          map[string]string
	startPostgres                     func(t *testing.T)
}

func (s *awsSetup) members() []string {
	return []string{"example-bus", "example-bus-1", "example-bus-2"}
}

func (s *awsSetup) natsURLs() pulumi.StringArray { return pulumi.ToStringArray(s.urls) }

func exampleRole(name string) string {
	return "arn:aws:iam::" + setupAccount + ":role/envoy/" + name
}

func newAWSSetup(t *testing.T) *awsSetup {
	t.Helper()
	s := &awsSetup{keys: newSetupKeys(t), operator: exampleRole("example-operator"), stranger: exampleRole("example-stranger")}
	for _, member := range s.members() {
		s.urls = append(s.urls, "nats://"+member+"."+setupZone+":4222")
	}
	s.constructHub(t)

	broker, err := runDefaultBroker(t, minimalBrokerArgs())
	require.NoError(t, err)
	s.brokerDatabase = taskOf(t, broker, "agent-secrets-db-bootstrap-task")
	s.broker = taskOf(t, broker, "agent-secrets-broker-task", "broker."+setupZone)

	s.listener, s.buckets = s.constructListener(t, "example-listener", setupMachine, []string{"github", "slack"}, false)
	s.dispatchListen, _ = s.constructListener(t, "example-dispatch-listener", "dispatch", []string{}, true)

	dispatch := minimalDispatchArgs()
	dispatch.NatsUrl, dispatch.EnvoyUrl = pulumi.String(s.urls[0]), pulumi.String("http://example-dispatch-listener."+setupZone+":9020")
	dispatch.NatsAudience, dispatch.OwnReplyInbox, dispatch.RoleDelivery = setupAudience, true, "service"
	children, err := runDefaultDispatch(t, dispatch)
	require.NoError(t, err)
	s.dispatchDatabase, s.dispatch = taskOf(t, children, "dispatch-bootstrap-task"), taskOf(t, children, "dispatch-task", "dispatch."+setupZone)
	var credentials map[string]string
	value := children["dispatch-database-credentials-value"].Inputs["secretString"]
	if value.IsSecret() {
		value = value.SecretValue().Element
	}
	require.NoError(t, json.Unmarshal([]byte(value.StringValue()), &credentials))
	s.dispatchDatabase.secrets = map[string]string{"DISPATCH_DB_USERNAME": credentials["username"], "DISPATCH_DB_PASSWORD": credentials["password"]}
	s.dispatch.secrets = map[string]string{
		"DATABASE_URL": credentials["database_url"], "DISPATCH_SIGNING_KEY": randomText(t), "DISPATCH_AGENT_TOKEN": randomText(t),
		"ENVOY_TOKEN": s.dispatchListen.secrets["ENVOY_API_TOKEN"],
	}

	place := func(name string) (pulumi.StringInput, pulumi.StringArrayInput, pulumi.StringInput) {
		return pulumi.String("arn:aws:ecs:" + setupRegion + ":" + setupAccount + ":cluster/" + name), pulumi.ToStringArray([]string{"subnet-a", "subnet-b"}), pulumi.String("sg-example")
	}
	cluster, subnets, group := place("example")
	s.roles = taskOf(t, constructed(t, "envoy-infra:aws:RoleService", "example-roles", envoyaws.RoleServiceArgs{
		Image: exampleDispatchImage, NatsUrls: s.natsURLs(), NatsAudience: setupAudience, ClusterArn: cluster, SubnetIds: subnets, SecurityGroupId: group, IamPath: "/envoy/",
	}), "example-roles-task")
	s.fanout = taskOf(t, constructed(t, "envoy-infra:aws:Fanout", "example-fanout", envoyaws.FanoutArgs{
		Image: exampleDispatchImage, NatsUrls: s.natsURLs(), NatsAudience: setupAudience, ClusterArn: cluster, SubnetIds: subnets, SecurityGroupId: group, IamPath: "/envoy/",
	}), "example-fanout-task")
	s.reads = taskOf(t, constructed(t, "envoy-infra:aws:ReadService", "example-reads", envoyaws.ReadServiceArgs{
		Image: exampleDispatchImage, NatsUrls: s.natsURLs(), NatsAudience: setupAudience, ClusterArn: cluster, SubnetIds: subnets, SecurityGroupId: group, IamPath: "/envoy/",
	}), "example-reads-task")

	s.services = map[string]string{
		"topology/-/*": s.topology.role,
		"webhook-listener/" + setupMachine + "/*": s.listener.role,
		"dispatch-listener/dispatch/*":            s.dispatchListen.role,
		"dispatch/dispatch/*":                     s.dispatch.role,
		"role-service/-/*":                        s.roles.role,
		"role-storage/-/*":                        s.roles.role,
		"fanout/-/*":                              s.fanout.role,
		"fanout-answer/-/*":                       s.fanout.role,
		"catchup-store/-/*":                       s.reads.role,
		"catchup-answer/-/*":                      s.reads.role,
		"operator/-/*":                            s.operator,
	}
	return s
}

func (s *awsSetup) constructHub(t *testing.T) {
	t.Helper()
	args := clusterNatsArgs()
	args.MaxFileStoreGb, args.NatsImage = pulumi.IntRef(200), envoyaws.DefaultNatsImage
	publish, subscribe := buckets.Grant()
	var provision []string
	for name := range rolestoretest.Configs() {
		provision = append(provision, "$JS.API.STREAM.INFO."+name, "$JS.API.STREAM.CREATE."+name)
	}
	slices.Sort(provision)
	provision = append(provision, "$JS.API.INFO", "$KV."+bus.RoleGroupsBucket+".>", "$KV."+bus.RoleGroupsCopyBucket+".>")
	args.Authorization = &envoyaws.AuthorizationArgs{
		Users: []envoyaws.UserArgs{
			{
				Name: "example-auth", NKey: publicKey(t, s.keys.auth), HasSeed: true,
				Publish:   &envoynats.RulesArgs{Allow: []string{"$SYS._INBOX.>"}},
				Subscribe: &envoynats.RulesArgs{Allow: []string{"$SYS.REQ.USER.AUTH"}},
			},
			{
				Name: "example-buckets", NKey: publicKey(t, s.keys.buckets), HasSeed: true,
				Publish: &envoynats.RulesArgs{Allow: publish}, Subscribe: &envoynats.RulesArgs{Allow: subscribe},
			},
			{
				Name: "example-provision", NKey: publicKey(t, s.keys.provision), HasSeed: true,
				Publish: &envoynats.RulesArgs{Allow: provision}, Subscribe: &envoynats.RulesArgs{Allow: []string{"_INBOX_PROVISION.>"}},
			},
		},
		Callout: &envoynats.AuthCalloutArgs{Issuer: publicKey(t, s.keys.issuer), XKey: publicKey(t, s.keys.xkey), ServiceUser: "example-auth"},
	}
	args.Topology = &envoyaws.NatsTopologyArgs{
		Image: topologyJobImage, NatsAudience: setupAudience, TaskRoleArn: pulumi.String(exampleRole("example-topology")),
		Stores: []string{"ENVOY_MAILBOXES", "KV_envoy_session_records", "KV_envoy_fanout", "KV_envoy_fanout_liveness", "KV_envoy_private_projects"},
	}
	children := constructed(t, natsServiceType, "example-nats", args)
	route := randomText(t)
	for i, definition := range []string{"example-nats-task", "example-nats-1-task", "example-nats-2-task"} {
		member := taskOf(t, children, definition, s.members()[i]+"."+setupZone)
		member.role, member.secrets = "", map[string]string{"ENVOY_NATS_ROUTE_PASSWORD": route}
		s.hub = append(s.hub, member)
	}
	s.topology = taskOf(t, children, "example-nats-topology-task")
}

func (s *awsSetup) constructListener(t *testing.T, name, machine string, webhooks []string, forDispatch bool) (listener, provisioning *setupTask) {
	t.Helper()
	args := exampleListenerArgs()
	args.MachineID, args.NatsUrls, args.Webhooks = machine, s.natsURLs(), webhooks
	args.SeedSecretArn, args.NatsAudience, args.TaskRoleArn = nil, setupAudience, pulumi.String(exampleRole(name))
	args.CloudMapServiceName, args.DispatchEndpoints = name, forDispatch
	if forDispatch {
		args.GitHubWebhookSecretArn, args.SlackSigningSecretArn, args.ReviewerAppId, args.MentionTrigger, args.VerdictAppId = nil, nil, nil, nil, nil
	} else {
		args.BucketsSeedSecretArn = pulumi.String(listenerSecretArn + "buckets-seed-Ab12Cd")
		args.NatsTaskDefinitionArn = pulumi.String("arn:aws:ecs:" + setupRegion + ":" + setupAccount + ":task-definition/example-nats:1")
		args.NatsServiceArn = pulumi.String("arn:aws:ecs:" + setupRegion + ":" + setupAccount + ":service/example/example-nats")
	}
	children := constructed(t, webhookListenerType, name, args)
	listener = taskOf(t, children, name+"-task", name+"."+setupZone)
	listener.secrets = map[string]string{"ENVOY_API_TOKEN": randomText(t), "ENVOY_GITHUB_WEBHOOK_SECRET": randomText(t), "ENVOY_SLACK_SIGNING_SECRET": randomText(t)}
	if !forDispatch {
		provisioning = taskOf(t, children, name+"-buckets-task")
		for _, c := range provisioning.containers {
			for _, secret := range c.Secrets {
				provisioning.secrets[secret.Name] = seedOf(t, s.keys.buckets)
			}
		}
	}
	return listener, provisioning
}

var embeddedRDSRoots = regexp.MustCompile(`(?s)-----BEGIN CERTIFICATE-----.*-----END CERTIFICATE-----`)

// startDatabases runs PostgreSQL and each component's own job that makes its database's users there.
func (s *awsSetup) startDatabases(t *testing.T, r *setupRig) {
	t.Helper()
	master := randomText(t)
	brokerHost, dispatchHost := "", ""
	for _, e := range s.brokerDatabase.containers[0].Environment {
		if e.Name == "AGENT_SECRETS_DB_HOST" {
			brokerHost = e.Value
		}
	}
	for _, e := range s.dispatchDatabase.containers[0].Environment {
		if e.Name == "DISPATCH_DB_HOST" {
			dispatchHost = e.Value
		}
	}
	s.startPostgres = func(t *testing.T) {
		r.startPostgres(t, master, map[string]string{"agent_secrets": "agent_secrets", "dispatch_admin": ""}, brokerHost, dispatchHost)
	}
	s.startPostgres(t)
	s.brokerDatabase.secrets, s.dispatchDatabase.secrets["DISPATCH_MASTER_PASSWORD"] = map[string]string{"PGPASSWORD": master}, master
	command := s.brokerDatabase.containers[0].Command
	for i, text := range command {
		command[i] = embeddedRDSRoots.ReplaceAllLiteralString(text, strings.TrimSpace(r.rootPEM))
	}
	r.job(t, s.brokerDatabase)
	r.job(t, s.dispatchDatabase)
}

// startAuthService gives aws:SecretsBroker's task the settings of the NATS auth service, which the component has no
// input for.
func (s *awsSetup) startAuthService(t *testing.T, r *setupRig) {
	t.Helper()
	var entries []string
	for entry, role := range s.services {
		entries = append(entries, entry+"="+role)
	}
	slices.Sort(entries)
	s.broker.env = map[string]string{
		"BROKER_NATS_URLS": strings.Join(s.urls, ","), "BROKER_NATS_SERVICES": strings.Join(entries, " "),
		"BROKER_AWS_OIDC_ISSUER": "https://" + setupSTS, "BROKER_NATS_AWS_AUDIENCE": setupAudience,
		"BROKER_NATS_LEGION_PROJECTS": setupProject, "BROKER_NATS_LISTENER_MACHINE_IDS": setupMachine + ",dispatch",
	}
	for setting, pair := range map[string]nkeys.KeyPair{"BROKER_NATS_SEED_FILE": s.keys.auth, "BROKER_NATS_ISSUER_SEED_FILE": s.keys.issuer, "BROKER_NATS_XKEY_SEED_FILE": s.keys.xkey} {
		path := "/run/secrets/" + strings.ToLower(setting)
		s.broker.env[setting], s.broker.files[path] = path, r.file(t, strings.ToLower(setting), seedOf(t, pair))
	}
	r.start(t, s.broker)
	r.healthy(t, s.broker)
}

func (s *awsSetup) startHub(t *testing.T, r *setupRig) {
	t.Helper()
	for _, member := range s.hub {
		r.start(t, member)
		r.healthy(t, member)
	}
}

// operatorJetStream is the operator's login at the hub, by a role of their own.
func (s *awsSetup) operatorJetStream(t *testing.T, r *setupRig) nats.JetStreamContext {
	t.Helper()
	conn, err := r.dial(t, s.hub[0], natscred.ServiceUser, r.token(t, "aws", s.operator, setupAudience), natsgrant.OperatorInbox)
	require.NoError(t, err)
	js, err := conn.JetStream(nats.MaxWait(20 * time.Second))
	require.NoError(t, err)
	return js
}

// closeTheLog gives the log the two settings that the listener makes it without.
func (s *awsSetup) closeTheLog(t *testing.T, r *setupRig) {
	t.Helper()
	js := s.operatorJetStream(t, r)
	info, err := js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	config := info.Config
	config.DenyDelete, config.DenyPurge = true, true
	_, err = js.UpdateStream(&config)
	require.NoError(t, err)
}

// provisionRoles makes the stores of the role service, which no component makes.
func (s *awsSetup) provisionRoles(t *testing.T, r *setupRig) {
	t.Helper()
	conn, err := nats.Connect("nats://"+r.address(t, r.name(s.hub[0].name, "nats"))+":4222", nats.CustomInboxPrefix("_INBOX_PROVISION"),
		nats.Nkey(publicKey(t, s.keys.provision), s.keys.provision.Sign))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(nats.MaxWait(20 * time.Second))
	require.NoError(t, err)
	require.NoError(t, rolestoretest.ProvisionOn(js))
}

// TestTheAWSSetup runs, under Docker, the tasks that the AWS components define for one setup: three NATS servers, the
// auth service, the two listeners, Dispatch, the role service, fan-out and the read service.
// scripts/e2e/aws-setup.sh runs it, and keeps the containers' logs.
func TestTheAWSSetup(t *testing.T) {
	s := newAWSSetup(t)
	r := newSetupRig(t)
	t.Cleanup(r.keepLogs)

	roles := []string{s.stranger, s.broker.role}
	for _, role := range s.services {
		if !slices.Contains(roles, role) {
			roles = append(roles, role)
		}
	}
	r.startSTS(t, "aws", setupSTS, roles...)
	s.startDatabases(t, r)
	s.startHub(t, r)
	s.startAuthService(t, r)
	r.job(t, s.buckets)
	t.Log(r.job(t, s.topology))
	s.startListeners(t, r)
	s.closeTheLog(t, r)
	s.provisionRoles(t, r)
	t.Log(r.job(t, s.topology))
	s.startPrograms(t, r)

	t.Run("logins", func(t *testing.T) { s.signsEachProgramInAsItsRole(t, r) })
	t.Run("refused", func(t *testing.T) { s.refusesEveryOtherLogin(t, r, roles) })
	t.Run("made-again", func(t *testing.T) { s.keepsAMessageOverNewContainers(t, r) })
}

func (s *awsSetup) startListeners(t *testing.T, r *setupRig) {
	t.Helper()
	for _, listener := range []*setupTask{s.listener, s.dispatchListen} {
		r.start(t, listener)
		r.healthy(t, listener)
	}
}

func (s *awsSetup) programs() []*setupTask {
	return []*setupTask{s.dispatch, s.roles, s.reads, s.fanout}
}

func (s *awsSetup) startPrograms(t *testing.T, r *setupRig) {
	t.Helper()
	for _, program := range s.programs() {
		r.start(t, program)
	}
	for _, program := range s.programs() {
		r.healthy(t, program)
	}
}

// refusesEveryOtherLogin asks the hub for a login as the role service, with one thing wrong each time.
func (s *awsSetup) refusesEveryOtherLogin(t *testing.T, r *setupRig, roles []string) {
	t.Helper()
	r.startSTS(t, "other", "sts.other.example.internal", roles...)
	right := r.token(t, "aws", s.roles.role, setupAudience)
	_, err := r.dial(t, s.hub[0], natscred.RoleServiceUser, right, natsgrant.RoleServiceInbox)
	require.NoError(t, err, "the right token")
	_, err = nats.Connect("nats://" + r.address(t, r.name(s.hub[0].name, "nats")) + ":4222")
	require.ErrorIs(t, err, nats.ErrAuthorization, "no credential")
	for what, token := range map[string]string{
		"another issuer":                r.token(t, "other", s.roles.role, setupAudience),
		"another audience":              r.token(t, "aws", s.roles.role, "another-audience"),
		"a role that no setting names":  r.token(t, "aws", s.stranger, setupAudience),
		"the role of another service":   r.token(t, "aws", s.listener.role, setupAudience),
		"a signature that does not fit": right[:len(right)-8] + strings.Repeat("A", 8),
	} {
		_, err := r.dial(t, s.hub[0], natscred.RoleServiceUser, token, natsgrant.RoleServiceInbox)
		require.ErrorIs(t, err, nats.ErrAuthorization, what)
	}
}

// keepsAMessageOverNewContainers takes each container of the setup away while a message waits for its role, and makes
// all of them again: what ECS, EFS and Aurora keep is all that is left.
func (s *awsSetup) keepsAMessageOverNewContainers(t *testing.T, r *setupRig) {
	t.Helper()
	role := "example-waiting"
	require.Equal(t, native.RoleSendOutcomeStored, s.sendAsDispatch(t, r, role))
	require.Equal(t, 1, s.waiting(t, r))
	for _, task := range slices.Concat(s.programs(), []*setupTask{s.dispatchListen, s.listener, s.broker}, s.hub) {
		r.remove(t, task)
	}
	docker(t, "stop", r.name("aurora", "postgres"))
	r.discard(t, r.name("aurora", "postgres"))

	s.startPostgres(t)
	s.startHub(t, r)
	r.start(t, s.broker)
	r.healthy(t, s.broker)
	s.startListeners(t, r)
	s.startPrograms(t, r)
	require.Equal(t, 1, s.waiting(t, r))
	require.Equal(t, native.RoleSendOutcomeStored, s.sendAsDispatch(t, r, role))
	require.Equal(t, 2, s.waiting(t, r))
}

// waiting is how many role messages the hub keeps for a holder that has not come.
func (s *awsSetup) waiting(t *testing.T, r *setupRig) int {
	t.Helper()
	info, err := s.operatorJetStream(t, r).StreamInfo(native.RoleMailboxStream)
	require.NoError(t, err)
	return int(info.State.Msgs)
}

// sendAsDispatch sends a comment to role through the role service, with Dispatch's own login, and answers its outcome.
func (s *awsSetup) sendAsDispatch(t *testing.T, r *setupRig, role string) string {
	t.Helper()
	conn, err := r.dial(t, s.hub[0], natscred.ServiceUser, r.token(t, "aws", s.dispatch.role, setupAudience), natsgrant.DispatchOutboxInbox("dispatch"))
	require.NoError(t, err)
	defer conn.Close()
	publication := bus.PublishDedupePrefix + randomText(t)
	envelope, err := json.Marshal(contracts.Envelope{
		EventID: id.New(), Source: "dispatch", Topic: contracts.RoleTopicPrefix + contracts.RoleClaimKey(setupProject, role), DedupeKey: publication,
		SourceEventID: bus.DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: uuid.NewString()}),
		IssuedAt:      time.Now().UnixMilli(), PayloadSummary: "a comment that waits", TraceID: id.New(),
	})
	require.NoError(t, err)
	body, err := native.EncodeRoleSendRequest(native.RoleSendRequest{
		PublicationID: publication, Role: role, Project: setupProject, Projects: []string{setupProject}, Envelope: envelope,
		DeliveryMode: native.RoleDeliveryOrdinary, Authority: native.RoleRequestAuthority{Scope: &native.CanonicalScope{Scope: native.RoleScopeAll}},
	})
	require.NoError(t, err)
	subject, err := native.RoleSendSubject(native.RoleCallerDispatch, "dispatch", "")
	require.NoError(t, err)
	prefix, err := native.RoleServiceReplyPrefix(native.RoleCallerDispatch, "dispatch", "")
	require.NoError(t, err)
	replies, err := conn.SubscribeSync(prefix + ".>")
	require.NoError(t, err)
	require.NoError(t, conn.PublishRequest(subject, prefix+"."+nuid.Next(), body))
	reply, err := replies.NextMsg(native.RolePassWait + 5*time.Second)
	require.NoError(t, err)
	require.Empty(t, reply.Header.Get("Nats-Service-Error"))
	answer, err := native.DecodeRoleSendAnswer(reply.Data)
	require.NoError(t, err)
	t.Logf("the role service's answer for %s: %s %s", role, answer.Outcome, answer.Reason)
	return answer.Outcome
}

type hubLogin struct {
	IP   string `json:"ip"`
	User string `json:"authorized_user"`
}

// signsEachProgramInAsItsRole reads from the servers who is connected from each task's address.
func (s *awsSetup) signsEachProgramInAsItsRole(t *testing.T, r *setupRig) {
	t.Helper()
	logins := map[string][]string{}
	for _, member := range s.hub {
		out := docker(t, "exec", r.name(member.name, "nats"), "wget", "-qO-", "http://127.0.0.1:8222/connz?auth=true&limit=1024")
		var page struct {
			Connections []hubLogin `json:"connections"`
		}
		require.NoError(t, json.Unmarshal([]byte(out), &page))
		for _, login := range page.Connections {
			logins[login.IP] = append(logins[login.IP], login.User)
		}
	}
	for _, row := range []struct {
		task *setupTask
		want []string
	}{
		{s.listener, []string{"webhook-listener/" + setupMachine}},
		{s.dispatchListen, []string{"dispatch-listener/dispatch"}},
		{s.dispatch, []string{"dispatch/dispatch"}},
		{s.roles, []string{"role-service/" + s.roles.role, "role-storage/" + s.roles.role}},
		{s.fanout, []string{"fanout/" + s.fanout.role, "fanout-answer/" + s.fanout.role}},
		{s.reads, []string{"catchup-store/" + s.reads.role, "catchup-answer/" + s.reads.role}},
	} {
		address := r.address(t, r.name(row.task.name, row.task.containers[0].Name))
		got := slices.Compact(slices.Sorted(slices.Values(logins[address])))
		slices.Sort(row.want)
		require.Equal(t, row.want, got, "the logins of %s", row.task.name)
	}
	if r.evidence != "" {
		text := fmt.Sprintf("%v\n", logins)
		require.NoError(t, os.WriteFile(filepath.Join(r.evidence, "logins.txt"), []byte(text), 0o600))
	}
}
