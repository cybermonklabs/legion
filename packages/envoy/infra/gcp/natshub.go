package gcp

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/compute"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/projects"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/secretmanager"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/serviceaccount"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

const natsHubType = "envoy-infra:gcp:NatsHub"

const (
	defaultMachineType   = "e2-small"
	defaultDiskType      = "pd-balanced"
	defaultDiskSizeGb    = 20
	natsPort             = 4222
	monitorPort          = 8222
	dataDeviceName       = "data"
	tailnetAuthKeySuffix = "-tailnet-auth-key"
	cosImage             = "projects/cos-cloud/global/images/family/cos-stable"
	cloudPlatformScope   = "https://www.googleapis.com/auth/cloud-platform"
	confHeader           = "Rendered by envoy-infra. Public keys only."
)

const groupWait = 15 * time.Minute

const (
	bootAndPullsSec    = 300
	maxInitialDelaySec = 3600
)

var diskReadRates = map[string]int{"pd-balanced": 100, "pd-ssd": 200}

var refusedDiskTypes = map[string]string{
	"pd-standard": "its documented read is 0.12 MiB/s per GiB with no baseline, so the first boot's " +
		"full read of the disk takes over 8,500 s at any size, and the group waits at most 3600 s",
	"hyperdisk-balanced": "an E2 VM, as the default machineType e2-small is, attaches Hyperdisk " +
		"Balanced only by arrangement with Google's account team",
}

func initialDelaySec(sizeGb, rate int) int {
	work := sizeGb*1024 + sizeGb*16 + 1024
	return bootAndPullsSec + (5*work+4*rate-1)/(4*rate)
}

func maxDiskSizeGb(rate int) int {
	return ((maxInitialDelaySec-bootAndPullsSec)*4*rate/5 - 1024) / 1040
}

var (
	hostnameRule = regexp.MustCompile(`^[a-z][a-z0-9-]{0,24}[a-z0-9]$`)
	tagRule      = regexp.MustCompile(`^tag:[A-Za-z][A-Za-z0-9-]*$`)
	imageRule    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:-]*@sha256:[0-9a-f]{64}$`)
	secretIDRule = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
)

var healthCheckRanges = []string{"130.211.0.0/22", "35.191.0.0/16"}

type NatsHubArgs struct {
	Users              []NATSUserArgs          `pulumi:"users,optional"`
	TailnetAuthKey     pulumi.StringInput      `pulumi:"tailnetAuthKey" provider:"secret"`
	Hostname           string                  `pulumi:"hostname"`
	Tags               []string                `pulumi:"tags"`
	Zone               string                  `pulumi:"zone"`
	MachineType        *string                 `pulumi:"machineType,optional"`
	DiskType           *string                 `pulumi:"diskType,optional"`
	DiskSizeGb         *int                    `pulumi:"diskSizeGb,optional"`
	NatsImage          string                  `pulumi:"natsImage"`
	TailscaleImage     string                  `pulumi:"tailscaleImage"`
	TailnetDnsName     string                  `pulumi:"tailnetDnsName,optional"`
	Network            pulumi.StringPtrInput   `pulumi:"network,optional"`
	Subnetwork         pulumi.StringPtrInput   `pulumi:"subnetwork,optional"`
	Listener           *HubListenerArgs        `pulumi:"listener,optional"`
	SessionUser        *SessionUserArgs        `pulumi:"sessionUser,optional"`
	AuthCallout        *nats.AuthCalloutArgs   `pulumi:"authCallout,optional"`
	PrivateProjects    bool                    `pulumi:"privateProjects,optional"`
	ProtectedConsumers *ProtectedConsumersArgs `pulumi:"protectedConsumers,optional"`
}

type NATSUserArgs struct {
	Name              string           `pulumi:"name"`
	NKey              string           `pulumi:"nkey"`
	MachineID         *string          `pulumi:"machineId,optional"`
	ListenerMachineID *string          `pulumi:"listenerMachineId,optional"`
	GitHubWebhook     bool             `pulumi:"githubWebhook,optional"`
	DispatchMachineID *string          `pulumi:"dispatchMachineId,optional"`
	Daemon            bool             `pulumi:"daemon,optional"`
	ClickHouse        bool             `pulumi:"clickHouse,optional"`
	Permissions       *PermissionsArgs `pulumi:"permissions,optional"`
}

func (u *NATSUserArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "NatsUser") }

type PermissionsArgs struct {
	Publish   nats.RulesArgs `pulumi:"publish"`
	Subscribe nats.RulesArgs `pulumi:"subscribe"`
}

func (p *PermissionsArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "Permissions") }

type HubListenerArgs struct {
	Image                   string                 `pulumi:"image"`
	SeedSecret              string                 `pulumi:"seedSecret"`
	NKey                    string                 `pulumi:"nkey"`
	AllowedHosts            []string               `pulumi:"allowedHosts,optional"`
	SenderMessagesPerMinute *int                   `pulumi:"senderMessagesPerMinute,optional"`
	SenderMessageBurst      *int                   `pulumi:"senderMessageBurst,optional"`
	AgentSecretsUrl         string                 `pulumi:"agentSecretsUrl,optional"`
	AgentSecretsAudience    string                 `pulumi:"agentSecretsAudience,optional"`
	PublicUrl               string                 `pulumi:"publicUrl,optional"`
	Alarms                  *HubListenerAlarmsArgs `pulumi:"alarms,optional"`
}

func (l *HubListenerArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "HubListener")
	a.Describe(&l.Alarms, "Enable the VM listener's Cloud Logging and Cloud Monitoring alarms by supplying this object, which may be empty.")
}

// HubListenerAlarmsArgs enables Cloud Logging and Monitoring in the VM hub's project.
type HubListenerAlarmsArgs struct {
	NotificationChannels pulumi.StringArrayInput `pulumi:"notificationChannels,optional"`
}

func (a *HubListenerAlarmsArgs) Annotate(annotator infer.Annotator) {
	annotator.SetToken("gcp", "HubListenerAlarms")
	annotator.Describe(&a.NotificationChannels, "Cloud Monitoring notification channel names for the VM listener's alarms.")
}

type SessionUserArgs struct {
	Name  string                `pulumi:"name"`
	NKey  string                `pulumi:"nkey"`
	Allow *SessionUserAllowArgs `pulumi:"allow,optional"`
}

func (u *SessionUserArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "SessionUser")
	a.Describe(&u.Allow, "The session user's publish and subscribe allow lists, in place of those of its grant, which they may only narrow: "+
		"each entry lies within an entry of the grant's list in its direction, or is "+natsgrant.HeldNoPublish+", a subject nothing uses. "+
		"Its denies stay those the hub builds for it. Unset, the session user keeps its grant's allow lists.")
}

// SessionUserAllowArgs holds the allow lists that narrow those of the session user's grant.
type SessionUserAllowArgs struct {
	Publish   []string `pulumi:"publish"`
	Subscribe []string `pulumi:"subscribe"`
}

func (a *SessionUserAllowArgs) Annotate(annotator infer.Annotator) {
	annotator.SetToken("gcp", "SessionUserAllow")
	annotator.Describe(&a.Publish, "The subjects the session user may publish, at least one, each within its grant's publish list or "+natsgrant.HeldNoPublish+".")
	annotator.Describe(&a.Subscribe, "The subjects the session user may subscribe to, at least one, each within its grant's subscribe list or "+natsgrant.HeldNoPublish+".")
}

type NatsHub struct {
	pulumi.ResourceState
	NatsUrl       pulumi.StringOutput `pulumi:"natsUrl"`
	InstanceGroup pulumi.StringOutput `pulumi:"instanceGroup"`
}

type settings struct {
	vm              vm
	userData        string
	zone            string
	machineType     string
	diskType        string
	diskSizeGb      int
	initialDelaySec int
}

func newSettings(args *NatsHubArgs) (settings, error) {
	if input, ok := seededInput(args); ok {
		return settings{}, seedRefused(input)
	}
	if !hostnameRule.MatchString(args.Hostname) {
		return settings{}, core.InputErrorf("hostname", "hostname %q must match %s", args.Hostname, hostnameRule)
	}
	if args.TailnetDnsName != "" && !tailnetDNSNameRule.MatchString(args.TailnetDnsName) {
		return settings{}, core.InputErrorf("tailnetDnsName", "tailnetDnsName %q must match %s", args.TailnetDnsName, tailnetDNSNameRule)
	}
	if len(args.Tags) == 0 {
		return settings{}, core.InputErrorf("tags", "tags: at least one tag is required; the hub advertises its tags as its tailnet identity")
	}
	for i, tag := range args.Tags {
		if !tagRule.MatchString(tag) {
			return settings{}, core.InputErrorf("tags", "tags[%d] %q must match %s", i, tag, tagRule)
		}
	}
	if args.Zone == "" {
		return settings{}, core.InputErrorf("zone", "zone is required")
	}
	for _, image := range []struct{ field, ref string }{
		{"natsImage", args.NatsImage}, {"tailscaleImage", args.TailscaleImage},
	} {
		if !imageRule.MatchString(image.ref) {
			return settings{}, core.InputErrorf(image.field, "%s %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>",
				image.field, image.ref)
		}
	}
	s := settings{zone: args.Zone, machineType: defaultMachineType, diskType: defaultDiskType, diskSizeGb: defaultDiskSizeGb}
	if args.MachineType != nil {
		if *args.MachineType == "" {
			return settings{}, core.InputErrorf("machineType", "machineType is empty; leave it unset for %s", defaultMachineType)
		}
		s.machineType = *args.MachineType
	}
	if args.DiskType != nil {
		if *args.DiskType == "" {
			return settings{}, core.InputErrorf("diskType", "diskType is empty; leave it unset for %s", defaultDiskType)
		}
		s.diskType = *args.DiskType
	}
	rate, ok := diskReadRates[s.diskType]
	if !ok {
		reason, own := refusedDiskTypes[s.diskType]
		if !own {
			reason = "the hub takes pd-balanced or pd-ssd, the types whose documented read rates the " +
				"first boot's full read of the disk is timed by"
		}
		return settings{}, core.InputErrorf("diskType", "diskType %q: %s", s.diskType, reason)
	}
	if args.DiskSizeGb != nil {
		if *args.DiskSizeGb < 1 {
			return settings{}, core.InputErrorf("diskSizeGb", "diskSizeGb %d must be positive", *args.DiskSizeGb)
		}
		s.diskSizeGb = *args.DiskSizeGb
	}
	if largest := maxDiskSizeGb(rate); s.diskSizeGb > largest {
		return settings{}, core.InputErrorf("diskSizeGb", "diskSizeGb %d is too large for a %s data disk: the first boot reads "+
			"the disk whole, at an assumed %d MiB/s, before it formats it, and the group waits at most %d s "+
			"for that; the largest diskSizeGb that fits is %d", s.diskSizeGb, s.diskType, rate, maxInitialDelaySec, largest)
	}
	s.initialDelaySec = initialDelaySec(s.diskSizeGb, rate)
	if args.TailnetAuthKey == nil {
		return settings{}, core.InputErrorf("tailnetAuthKey", "tailnetAuthKey is required")
	}
	if args.Subnetwork != nil && args.Network == nil {
		return settings{}, core.InputErrorf("subnetwork", "subnetwork is set without network; the firewall needs the network the subnetwork belongs to")
	}
	var hubListener *listenerUser
	if args.Listener != nil {
		hubListener = &listenerUser{path: "listener", machineID: args.Hostname, nkey: args.Listener.NKey}
	}
	auth, err := authorization(args.Users, hubListener, args.SessionUser, args.AuthCallout, args.PrivateProjects, nil, args.ProtectedConsumers)
	if err != nil {
		return settings{}, err
	}
	conf, err := auth.Render([]string{confHeader})
	if err != nil {
		return settings{}, authorizationRefusal(err, "listener", true)
	}
	s.vm = vm{
		hostname:       args.Hostname,
		keySecret:      args.Hostname + tailnetAuthKeySuffix,
		tags:           args.Tags,
		natsImage:      args.NatsImage,
		tailscaleImage: args.TailscaleImage,
		natsConf:       conf,
	}
	if s.vm.listener, err = resolveListener(args); err != nil {
		return settings{}, err
	}
	if s.userData, err = s.vm.userData(); err != nil {
		return settings{}, fmt.Errorf("render the cloud-config: %w", err)
	}
	return s, nil
}

func resolveListener(args *NatsHubArgs) (*listener, error) {
	l := args.Listener
	if l == nil {
		return nil, nil
	}
	if !imageRule.MatchString(l.Image) {
		return nil, core.InputErrorf("listener.image", "listener.image %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", l.Image)
	}
	if !secretIDRule.MatchString(l.SeedSecret) {
		return nil, core.InputErrorf("listener.seedSecret", "listener.seedSecret %q must be a secret id in the hub's project, matching %s", l.SeedSecret, secretIDRule)
	}
	if l.SeedSecret == args.Hostname+tailnetAuthKeySuffix {
		return nil, core.InputErrorf("listener.seedSecret", "listener.seedSecret %q is the hub's own tailnet auth key secret", l.SeedSecret)
	}
	if args.TailnetDnsName == "" {
		return nil, core.InputErrorf("tailnetDnsName", "tailnetDnsName is required for a hub with a listener: the hub renders the "+
			"address its listener answers on from it, so a client reaching the hub by its tailnet name is served")
	}
	if err := core.CheckAllowedHosts("listener.allowedHosts", l.AllowedHosts); err != nil {
		return nil, err
	}
	if err := core.CheckBroker("listener.", l.AgentSecretsUrl, l.AgentSecretsAudience, l.PublicUrl); err != nil {
		return nil, err
	}
	rate, burst, err := core.CheckSenderLimit("listener.", l.SenderMessagesPerMinute, l.SenderMessageBurst)
	if err != nil {
		return nil, err
	}
	env, err := core.ListenerConfig{
		MachineID:               args.Hostname,
		Port:                    core.DefaultListenerPort,
		ListenHost:              "127.0.0.1",
		AllowedHosts:            append([]string{core.TailnetHostName(args.Hostname, args.TailnetDnsName)}, l.AllowedHosts...),
		SenderMessagesPerMinute: rate,
		SenderMessageBurst:      burst,
		AgentSecretsURL:         l.AgentSecretsUrl,
		AgentSecretsAudience:    l.AgentSecretsAudience,
		PublicURL:               l.PublicUrl,
	}.Env([]string{localNATS})
	if err != nil {
		return nil, err
	}
	return &listener{image: l.Image, seedSecret: l.SeedSecret, env: env, alarms: l.Alarms}, nil
}

func seededInput(args *NatsHubArgs) (string, bool) {
	type field struct{ path, value string }
	fields := []field{{"hostname", args.Hostname}, {"tailnetDnsName", args.TailnetDnsName},
		{"zone", args.Zone}, {"natsImage", args.NatsImage}, {"tailscaleImage", args.TailscaleImage}}
	for i, tag := range args.Tags {
		fields = append(fields, field{fmt.Sprintf("tags[%d]", i), tag})
	}
	if args.MachineType != nil {
		fields = append(fields, field{"machineType", *args.MachineType})
	}
	if args.DiskType != nil {
		fields = append(fields, field{"diskType", *args.DiskType})
	}
	for i, u := range args.Users {
		for _, id := range userMachineIDs(u) {
			if id.value != nil {
				fields = append(fields, field{fmt.Sprintf("users[%d].%s", i, id.name), *id.value})
			}
		}
	}
	if args.Listener != nil {
		fields = append(fields, field{"listener.image", args.Listener.Image}, field{"listener.seedSecret", args.Listener.SeedSecret},
			field{"listener.agentSecretsUrl", args.Listener.AgentSecretsUrl},
			field{"listener.agentSecretsAudience", args.Listener.AgentSecretsAudience},
			field{"listener.publicUrl", args.Listener.PublicUrl})
		for i, entry := range args.Listener.AllowedHosts {
			fields = append(fields, field{fmt.Sprintf("listener.allowedHosts[%d]", i), entry})
		}
	}
	for _, f := range calloutSeedFields(args.AuthCallout) {
		fields = append(fields, f)
	}
	for _, f := range protectedConsumersSeedFields(args.ProtectedConsumers) {
		fields = append(fields, f)
	}
	for _, f := range fields {
		if bus.HoldsSeed(f.value) {
			return f.path, true
		}
	}
	return "", false
}

func seedRefused(input string) error {
	return core.InputErrorf(seedInput(input), "%s: an nkey user seed, which is never an input of the hub (not echoed)", input)
}

func seedInput(path string) string {
	if i := strings.LastIndexByte(path, '['); i >= 0 && strings.HasSuffix(path, "]") {
		return path[:i]
	}
	return path
}

func calloutSeedFields(callout *nats.AuthCalloutArgs) []struct{ path, value string } {
	if callout == nil {
		return nil
	}
	return []struct{ path, value string }{
		{"authCallout.issuer", callout.Issuer}, {"authCallout.xkey", callout.XKey}, {"authCallout.serviceUser", callout.ServiceUser},
	}
}

func calloutRefusal(err error) error {
	var input *core.InputError
	if errors.As(err, &input) && input.Input == "callout" {
		return core.InputErrorf("authCallout", "authCallout: %w", input.Err)
	}
	return err
}

func authorizationRefusal(err error, listenerPath string, hostnameNamesListener bool) error {
	err = calloutRefusal(err)
	var input *core.InputError
	if errors.As(err, &input) {
		return err
	}
	if errors.Is(err, core.ErrTopologyRows) {
		return err
	}
	var generated *core.RenderedHubConfigError
	if errors.As(err, &generated) {
		return err
	}
	switch message := err.Error(); {
	case strings.HasPrefix(message, "sessionUser"), strings.HasPrefix(message, "noAuthUser"):
		return &core.InputError{Input: "sessionUser", Err: err}
	case strings.HasPrefix(message, "listener") && hostnameNamesListener && strings.Contains(message, ": name repeats users["):
		return &core.InputError{Input: "users", Err: err}
	case strings.HasPrefix(message, "listener") && listenerPath != "":
		return &core.InputError{Input: listenerPath, Err: err}
	}
	return &core.InputError{Input: "users", Err: err}
}

func refuseSeed(value pulumi.StringPtrInput, hub, input string) pulumi.StringPtrOutput {
	return value.ToStringPtrOutput().ApplyT(func(v *string) (*string, error) {
		if v != nil && bus.HoldsSeed(*v) {
			return nil, fmt.Errorf("%s: %w", hub, seedRefused(input))
		}
		return v, nil
	}).(pulumi.StringPtrOutput)
}

func refuseSeedInSecret(value pulumi.StringInput, hub, input string) pulumi.StringOutput {
	return pulumi.ToSecret(value.ToStringOutput().ApplyT(func(v string) (string, error) {
		if bus.HoldsSeed(v) {
			return "", fmt.Errorf("%s: %w", hub, seedRefused(input))
		}
		return v, nil
	})).(pulumi.StringOutput)
}

func userMachineIDs(u NATSUserArgs) [3]struct {
	name  string
	value *string
} {
	return [3]struct {
		name  string
		value *string
	}{
		{"machineId", u.MachineID}, {"listenerMachineId", u.ListenerMachineID}, {"dispatchMachineId", u.DispatchMachineID},
	}
}

type listenerUser struct {
	path      string
	machineID string
	nkey      string
	byToken   bool
}

func authorization(users []NATSUserArgs, l *listenerUser, session *SessionUserArgs, callout *nats.AuthCalloutArgs, privateProjects bool, staticPublishDeny []string, protected *ProtectedConsumersArgs) (core.Authorization, error) {
	inputs := core.HubAuthorization{
		Users: make([]core.HubUser, len(users)), Callout: callout.Core(),
		PrivateProjects: privateProjects, StaticPublishDeny: staticPublishDeny,
	}
	for i, entry := range users {
		user := core.User{Name: entry.Name, NKey: entry.NKey, HasSeed: true, ClickHouse: entry.ClickHouse}
		if entry.Permissions != nil {
			user.Publish = entry.Permissions.Publish.Core()
			user.Subscribe = entry.Permissions.Subscribe.Core()
		}
		inputs.Users[i] = core.HubUser{
			User: user, MachineID: entry.MachineID, ListenerMachineID: entry.ListenerMachineID,
			DispatchMachineID: entry.DispatchMachineID, Daemon: entry.Daemon, GitHubWebhook: entry.GitHubWebhook,
		}
	}
	if l != nil {
		inputs.Listener = &core.HubListenerUser{Path: l.path, MachineID: l.machineID, NKey: l.nkey, ByToken: l.byToken}
	}
	if session != nil {
		inputs.Session = &core.User{Name: session.Name, NKey: session.NKey}
		if session.Allow != nil {
			inputs.SessionAllow = &core.SessionAllow{Publish: session.Allow.Publish, Subscribe: session.Allow.Subscribe}
		}
	}
	if protected != nil {
		inputs.ProtectedConsumers = &core.HubUserInventory{Projects: protected.Projects, ListenerMachineIDs: protected.ListenerMachineIDs}
	}
	return inputs.Build()
}

func NewNatsHub(ctx *pulumi.Context, name string, args *NatsHubArgs, opts ...pulumi.ResourceOption) (*NatsHub, error) {
	if bus.HoldsSeed(name) {
		return nil, fmt.Errorf("%s: %w", natsHubType, core.SeedRefusal("the component's name"))
	}
	s, err := newSettings(args)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", natsHubType, name, err)
	}
	if err := providers.Require(ctx.Context(), natsHubType, "gcp", opts...); err != nil {
		return nil, err
	}

	comp := &NatsHub{}
	if err := ctx.RegisterComponentResource(natsHubType, name, comp, opts...); err != nil {
		return nil, err
	}
	child := pulumi.Parent(comp)
	hostname, keySecret := s.vm.hostname, s.vm.keySecret
	hubName := hostname + "-hub"

	account, err := serviceaccount.NewAccount(ctx, hubName, &serviceaccount.AccountArgs{
		AccountId: pulumi.String(hubName),
	}, child)
	if err != nil {
		return nil, err
	}

	secret, err := secretmanager.NewSecret(ctx, keySecret, &secretmanager.SecretArgs{
		SecretId:    pulumi.String(keySecret),
		Replication: secretmanager.SecretReplicationArgs{Auto: &secretmanager.SecretReplicationAutoArgs{}},
	}, child)
	if err != nil {
		return nil, err
	}
	version, err := secretmanager.NewSecretVersion(ctx, keySecret, &secretmanager.SecretVersionArgs{
		Secret:     secret.ID(),
		SecretData: refuseSeedInSecret(args.TailnetAuthKey, natsHubType+" "+name, "tailnetAuthKey"),
	}, child)
	if err != nil {
		return nil, err
	}
	accessor, err := secretmanager.NewSecretIamMember(ctx, keySecret+"-accessor", &secretmanager.SecretIamMemberArgs{
		SecretId: secret.ID(),
		Role:     pulumi.String("roles/secretmanager.secretAccessor"),
		Member:   account.Member,
	}, child)
	if err != nil {
		return nil, err
	}
	startupDeps := []pulumi.Resource{version, accessor}
	if l := s.vm.listener; l != nil {
		seedAccessor, err := secretmanager.NewSecretIamMember(ctx, hostname+"-listener-seed-accessor", &secretmanager.SecretIamMemberArgs{
			SecretId: pulumi.String(l.seedSecret),
			Role:     pulumi.String("roles/secretmanager.secretAccessor"),
			Member:   account.Member,
		}, child)
		if err != nil {
			return nil, err
		}
		startupDeps = append(startupDeps, seedAccessor)
		if l.alarms != nil {
			writer, err := projects.NewIAMMember(ctx, hostname+"-listener-log-writer", &projects.IAMMemberArgs{
				Project: account.Project,
				Role:    pulumi.String("roles/logging.logWriter"),
				Member:  account.Member,
			}, child)
			if err != nil {
				return nil, err
			}
			policies, err := newVMListenerAlarms(ctx, comp, account.Project, hostname, s.zone, l.alarms)
			if err != nil {
				return nil, err
			}
			startupDeps = append(startupDeps, writer)
			startupDeps = append(startupDeps, policies...)
		}
	}

	var network pulumi.StringOutput
	if args.Network == nil {
		created, err := compute.NewNetwork(ctx, hostname+"-network", &compute.NetworkArgs{
			AutoCreateSubnetworks: pulumi.Bool(true),
		}, child)
		if err != nil {
			return nil, err
		}
		network = created.SelfLink
	} else {
		network = refuseSeed(args.Network, natsHubType+" "+name, "network").Elem()
	}
	var subnetwork pulumi.StringPtrInput
	if args.Subnetwork != nil {
		subnetwork = refuseSeed(args.Subnetwork, natsHubType+" "+name, "subnetwork")
	}

	if _, err := compute.NewFirewall(ctx, hostname+"-health-checks", &compute.FirewallArgs{
		Network: network,
		Allows: compute.FirewallAllowArray{compute.FirewallAllowArgs{
			Protocol: pulumi.String("tcp"),
			Ports:    pulumi.StringArray{pulumi.String(strconv.Itoa(monitorPort))},
		}},
		SourceRanges: pulumi.ToStringArray(healthCheckRanges),
		TargetTags:   pulumi.StringArray{pulumi.String(hubName)},
	}, child); err != nil {
		return nil, err
	}

	health, err := compute.NewHealthCheck(ctx, hostname+"-healthz", &compute.HealthCheckArgs{
		HttpHealthCheck: compute.HealthCheckHttpHealthCheckArgs{
			Port:        pulumi.Int(monitorPort),
			RequestPath: pulumi.String("/healthz"),
		},
		CheckIntervalSec:   pulumi.Int(10),
		UnhealthyThreshold: pulumi.Int(6),
	}, child)
	if err != nil {
		return nil, err
	}

	template, err := compute.NewInstanceTemplate(ctx, hostname, &compute.InstanceTemplateArgs{
		NamePrefix:  pulumi.String(hostname + "-"),
		MachineType: pulumi.String(s.machineType),
		Disks: compute.InstanceTemplateDiskArray{
			compute.InstanceTemplateDiskArgs{SourceImage: pulumi.String(cosImage), Boot: pulumi.Bool(true)},
			compute.InstanceTemplateDiskArgs{
				DeviceName: pulumi.String(dataDeviceName),
				Boot:       pulumi.Bool(false),
				AutoDelete: pulumi.Bool(false),
				DiskSizeGb: pulumi.Int(s.diskSizeGb),
				DiskType:   pulumi.String(s.diskType),
			},
		},
		NetworkInterfaces: compute.InstanceTemplateNetworkInterfaceArray{compute.InstanceTemplateNetworkInterfaceArgs{
			Network:    network,
			Subnetwork: subnetwork,
			AccessConfigs: compute.InstanceTemplateNetworkInterfaceAccessConfigArray{
				compute.InstanceTemplateNetworkInterfaceAccessConfigArgs{},
			},
		}},
		ServiceAccount: compute.InstanceTemplateServiceAccountArgs{
			Email:  account.Email,
			Scopes: pulumi.StringArray{pulumi.String(cloudPlatformScope)},
		},
		Tags:     pulumi.StringArray{pulumi.String(hubName)},
		Metadata: pulumi.StringMap{"user-data": pulumi.String(s.userData)},
	}, child)
	if err != nil {
		return nil, err
	}

	wait := (time.Duration(s.initialDelaySec)*time.Second + groupWait).String()
	group, err := compute.NewInstanceGroupManager(ctx, hostname, &compute.InstanceGroupManagerArgs{
		BaseInstanceName: pulumi.String(hostname),
		Zone:             pulumi.String(s.zone),
		TargetSize:       pulumi.Int(1),
		Versions: compute.InstanceGroupManagerVersionArray{compute.InstanceGroupManagerVersionArgs{
			InstanceTemplate: template.SelfLinkUnique,
		}},
		StatefulDisks: compute.InstanceGroupManagerStatefulDiskArray{compute.InstanceGroupManagerStatefulDiskArgs{
			DeviceName: pulumi.String(dataDeviceName),
			DeleteRule: pulumi.String("NEVER"),
		}},
		AutoHealingPolicies: compute.InstanceGroupManagerAutoHealingPoliciesArgs{
			HealthCheck:     health.SelfLink,
			InitialDelaySec: pulumi.Int(s.initialDelaySec),
		},
		UpdatePolicy: compute.InstanceGroupManagerUpdatePolicyArgs{
			Type:                pulumi.String("PROACTIVE"),
			MinimalAction:       pulumi.String("REPLACE"),
			ReplacementMethod:   pulumi.String("RECREATE"),
			MaxSurgeFixed:       pulumi.Int(0),
			MaxUnavailableFixed: pulumi.Int(1),
		},
		WaitForInstances:       pulumi.Bool(true),
		WaitForInstancesStatus: pulumi.String("STABLE"),
	}, child, pulumi.DependsOn(startupDeps),
		pulumi.Timeouts(&pulumi.CustomTimeouts{Create: wait, Update: wait}))
	if err != nil {
		return nil, err
	}

	comp.NatsUrl = pulumi.String(fmt.Sprintf("nats://%s:%d", hostname, natsPort)).ToStringOutput()
	comp.InstanceGroup = group.Name
	return comp, nil
}
