// Package gcp holds the components that run Envoy's infrastructure on Google Cloud.
package gcp

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/compute"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/secretmanager"
	"github.com/pulumi/pulumi-gcp/sdk/v10/go/gcp/serviceaccount"
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/providers"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/internal/bus"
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

// NatsHubArgs are the inputs of an envoy-infra:gcp:NatsHub.
type NatsHubArgs struct {
	Users           []NATSUserArgs        `pulumi:"users,optional"`
	TailnetAuthKey  pulumi.StringInput    `pulumi:"tailnetAuthKey" provider:"secret"`
	Hostname        string                `pulumi:"hostname"`
	Tags            []string              `pulumi:"tags"`
	Zone            string                `pulumi:"zone"`
	MachineType     *string               `pulumi:"machineType,optional"`
	DiskType        *string               `pulumi:"diskType,optional"`
	DiskSizeGb      *int                  `pulumi:"diskSizeGb,optional"`
	NatsImage       string                `pulumi:"natsImage"`
	TailscaleImage  string                `pulumi:"tailscaleImage"`
	TailnetDnsName  string                `pulumi:"tailnetDnsName,optional"`
	Network         pulumi.StringPtrInput `pulumi:"network,optional"`
	Subnetwork      pulumi.StringPtrInput `pulumi:"subnetwork,optional"`
	Listener        *HubListenerArgs      `pulumi:"listener,optional"`
	SessionUser     *SessionUserArgs      `pulumi:"sessionUser,optional"`
	AuthCallout     *nats.AuthCalloutArgs `pulumi:"authCallout,optional"`
	PrivateProjects bool                  `pulumi:"privateProjects,optional"`
}

// NATSUserArgs are one nkey user of the hub. Exactly one of machineId, listenerMachineId,
// dispatchMachineId, daemon, clickHouse, and permissions selects the user's grant. githubWebhook
// goes only with listenerMachineId. nkey is named as aws:User names it, so a consumer running both
// clouds spells a user alike.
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

// Annotate names the type gcp:NatsUser in the schema: generated SDKs append Args to an object
// type's name for its input type, so the Go name would reach consumers as NATSUserArgsArgs.
func (u *NATSUserArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "NatsUser") }

// PermissionsArgs are a user's explicit publish and subscribe rules, each nats:Rules, the one rules
// type every NATS component takes, whatever its cloud.
type PermissionsArgs struct {
	Publish   nats.RulesArgs `pulumi:"publish"`
	Subscribe nats.RulesArgs `pulumi:"subscribe"`
}

// Annotate names the type gcp:Permissions in the schema, for the reason NATSUserArgs's gives.
func (p *PermissionsArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "Permissions") }

// HubListenerArgs are the hub's own Envoy listener: its image, the Secret Manager secret in the
// hub's project that holds its NATS user's seed, and that seed's public key. The hub renders the
// user itself, named after the hub's hostname, the listener's machine id, and granted
// core.ListenerPermissions for that machine.
type HubListenerArgs struct {
	Image                   string   `pulumi:"image"`
	SeedSecret              string   `pulumi:"seedSecret"`
	NKey                    string   `pulumi:"nkey"`
	AllowedHosts            []string `pulumi:"allowedHosts,optional"`
	SenderMessagesPerMinute *int     `pulumi:"senderMessagesPerMinute,optional"`
	SenderMessageBurst      *int     `pulumi:"senderMessageBurst,optional"`
	AgentSecretsUrl         string   `pulumi:"agentSecretsUrl,optional"`
	AgentSecretsAudience    string   `pulumi:"agentSecretsAudience,optional"`
	PublicUrl               string   `pulumi:"publicUrl,optional"`
}

// Annotate names the type gcp:HubListener in the schema, for the reason NATSUserArgs's gives.
func (l *HubListenerArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "HubListener") }

// SessionUserArgs is the NATS user every client presenting no credential becomes: an agent session
// on any device that reaches the hub. It is granted core.SessionPermissions and has no seed, so its
// nkey is a public key whose seed nobody keeps.
type SessionUserArgs struct {
	Name string `pulumi:"name"`
	NKey string `pulumi:"nkey"`
}

// Annotate names the type gcp:SessionUser in the schema, for the reason NATSUserArgs's gives.
func (u *SessionUserArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "SessionUser") }

// NatsHub is NATS with JetStream on one Container-Optimized OS VM, joined to a tailnet. The VM is
// the one instance of a managed group, which recreates it when NATS's /healthz fails and keeps its
// data disk, which holds the stream and the VM's tailnet identity, across instances.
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
	auth, err := authorization(args.Users, hubListener, args.SessionUser, args.AuthCallout, args.PrivateProjects, nil)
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
	return &listener{image: l.Image, seedSecret: l.SeedSecret, env: env}, nil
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
		for _, kind := range userKinds(u) {
			if kind.id != nil {
				fields = append(fields, field{fmt.Sprintf("users[%d].%s", i, kind.input), *kind.id})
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

type userKind struct {
	input string
	kind  core.UserKind
	id    *string
	set   bool
	fixed []string
	grant func(string) core.Permissions
}

func userKinds(u NATSUserArgs) [6]userKind {
	builder := func(input string, kind core.UserKind, id *string, set bool, fixed []string) userKind {
		return userKind{input: input, kind: kind, id: id, set: set, fixed: fixed, grant: func(machineID string) core.Permissions {
			grant, _ := core.KindGrant(kind, machineID, u.GitHubWebhook)
			return grant
		}}
	}
	return [6]userKind{
		builder("machineId", core.KindHost, u.MachineID, u.MachineID != nil, nil),
		builder("listenerMachineId", core.KindListenerHost, u.ListenerMachineID, u.ListenerMachineID != nil, nil),
		builder("dispatchMachineId", core.KindDispatch, u.DispatchMachineID, u.DispatchMachineID != nil, core.DispatchReservedDurables()),
		builder("daemon", core.KindDaemon, nil, u.Daemon, nil),
		builder("clickHouse", core.KindClickHouse, nil, u.ClickHouse, nil),
		{input: "permissions", kind: core.KindPermissions, set: u.Permissions != nil, grant: func(string) core.Permissions {
			return core.Permissions{Publish: *u.Permissions.Publish.Core(), Subscribe: *u.Permissions.Subscribe.Core()}
		}},
	}
}

func selectedUserKind(where string, u NATSUserArgs) (userKind, error) {
	var selected userKind
	for _, kind := range userKinds(u) {
		if !kind.set {
			continue
		}
		if selected.set {
			return userKind{}, core.InputErrorf("users", "%s: %s and %s are both set; name one", where, selected.input, kind.input)
		}
		selected = kind
	}
	if !selected.set {
		return userKind{}, core.InputErrorf("users", "%s: name machineId, for its host's permission set, listenerMachineId, for a listener's own user, dispatchMachineId, for Dispatch's, daemon, for the daemon's, clickHouse, for the event store's reader's, or permissions", where)
	}
	return selected, nil
}

type listenerUser struct {
	path      string
	machineID string
	nkey      string
	byToken   bool
}

func authorization(users []NATSUserArgs, l *listenerUser, session *SessionUserArgs, callout *nats.AuthCalloutArgs, privateProjects bool, staticPublishDeny []string) (core.Authorization, error) {
	if len(users) == 0 && l == nil {
		return core.Authorization{}, core.InputErrorf("users", "users: at least one user is required, or a listener")
	}
	durables := map[string]string{}
	if l != nil {
		durables[bus.ListenerDurable(l.machineID)] = "the hub's own listener"
	}
	auth := core.Authorization{Users: make([]core.User, 0, len(users)+2)}
	for i, u := range users {
		where := fmt.Sprintf("users[%d]", i)
		if u.NKey == "" {
			return core.Authorization{}, core.InputErrorf("users", "%s: nkey is required", where)
		}
		kind, err := selectedUserKind(where, u)
		if err != nil {
			return core.Authorization{}, err
		}
		if u.GitHubWebhook && kind.input != "listenerMachineId" {
			return core.Authorization{}, core.InputErrorf(where+".githubWebhook",
				"%s.githubWebhook is set beside %s; it names the listener that receives GitHub's webhook, so only a listenerMachineId user takes it", where, kind.input)
		}
		if privateProjects && callout != nil && u.Name == callout.ServiceUser && kind.input != "permissions" {
			return core.Authorization{}, core.InputErrorf("privateProjects",
				"privateProjects: authCallout.serviceUser %q names %s, a %s user, whose seed its client stores; the auth service connects as a permissions user of its own",
				callout.ServiceUser, where, kind.input)
		}
		id := ""
		if kind.id != nil {
			id = *kind.id
			input := where + "." + kind.input
			if err := core.CheckMachineID(input, id); err != nil {
				return core.Authorization{}, err
			}
			for _, durable := range append([]string{bus.ListenerDurable(id)}, kind.fixed...) {
				if prior, ok := durables[durable]; ok {
					return core.Authorization{}, core.InputErrorf(input, "%s: %s gives the same durable name as %s", where, kind.input, prior)
				}
				durables[durable] = input
			}
		}
		perms := kind.grant(id)
		auth.Users = append(auth.Users, core.User{
			Name: u.Name, NKey: u.NKey, Publish: &perms.Publish, Subscribe: &perms.Subscribe, HasSeed: true, Kind: kind.kind,
		})
	}
	if l != nil && !l.byToken {
		if l.nkey == "" {
			return core.Authorization{}, core.InputErrorf(l.path+".nkey", "%s.nkey is required", l.path)
		}
		perms, _ := core.KindGrant(core.KindListener, l.machineID, false)
		auth.Users = append(auth.Users, core.User{
			Name: l.machineID, NKey: l.nkey, Publish: &perms.Publish, Subscribe: &perms.Subscribe, HasSeed: true,
			Label: "listener", Kind: core.KindListener,
		})
	}
	if session != nil {
		if session.NKey == "" {
			return core.Authorization{}, core.InputErrorf("sessionUser", "sessionUser.nkey is required")
		}
		perms, _ := core.KindGrant(core.KindSession, "", false)
		auth.Users = append(auth.Users, core.User{
			Name: session.Name, NKey: session.NKey, Publish: &perms.Publish, Subscribe: &perms.Subscribe,
			Label: "sessionUser", Kind: core.KindSession,
		})
		auth.NoAuthUser = session.Name
	}
	auth.Callout, auth.PrivateProjects, auth.StaticPublishDeny = callout.Core(), privateProjects, staticPublishDeny
	if err := refuseProtectedSubjects(auth, l); err != nil {
		return core.Authorization{}, err
	}
	return auth, nil
}

// refuseProtectedSubjects refuses the first keyed user of auth whose publish rules admit a subject
// every static user of a hub must be refused (core.AdmittedRequiredDenySubjects): either stream
// barrier, which only the held operator publishes, or either flow-control form of the context
// records. A user that allows one passes only with an explicit deny of each it allows, in its own
// rules or the hub's staticPublishDeny (core.WithPublishDeny), so a render a hub applies, and the
// one a failed reload leaves it on, refuse them all. The refusal is a core.InputError naming the
// user's input path, users[<i>], the listener's path or sessionUser, never its name, and each
// subject its rules admit. auth's users are users' in order, then the seeded listener's and the
// session user's, each of those two labelled.
func refuseProtectedSubjects(auth core.Authorization, l *listenerUser) error {
	for i, u := range auth.Users {
		admitted := core.AdmittedRequiredDenySubjects(core.WithPublishDeny(u.Publish, auth.StaticPublishDeny))
		if len(admitted) == 0 {
			continue
		}
		input, where := "users", fmt.Sprintf("users[%d]", i)
		switch u.Label {
		case "listener":
			input, where = l.path, l.path
		case "sessionUser":
			input, where = "sessionUser", "sessionUser"
		}
		return core.InputErrorf(input, "%s: its publish rules admit %s, which every static user of the hub must be refused: deny each explicitly in publish.deny",
			where, strings.Join(admitted, ", "))
	}
	return nil
}

// NewNatsHub registers a hub: its service account, the secret holding the tailnet auth key and
// the account's access to it, a network unless the consumer names one, the firewall rule letting
// Google's health checks reach NATS's monitoring port, the health check, the VM's template and its
// group of one. It refuses invalid inputs and a missing gcp provider before it registers anything.
//
// Each child's logical name starts with the hostname rather than the component's name: GCP names
// the network, firewall rule, health check and group after it, with a random suffix, and the
// hostname rule keeps those names valid there.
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
	readsSecrets := []pulumi.Resource{version, accessor}
	if l := s.vm.listener; l != nil {
		seedAccessor, err := secretmanager.NewSecretIamMember(ctx, hostname+"-listener-seed-accessor", &secretmanager.SecretIamMemberArgs{
			SecretId: pulumi.String(l.seedSecret),
			Role:     pulumi.String("roles/secretmanager.secretAccessor"),
			Member:   account.Member,
		}, child)
		if err != nil {
			return nil, err
		}
		readsSecrets = append(readsSecrets, seedAccessor)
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
	}, child, pulumi.DependsOn(readsSecrets),
		pulumi.Timeouts(&pulumi.CustomTimeouts{Create: wait, Update: wait}))
	if err != nil {
		return nil, err
	}

	comp.NatsUrl = pulumi.String(fmt.Sprintf("nats://%s:%d", hostname, natsPort)).ToStringOutput()
	comp.InstanceGroup = group.Name
	return comp, nil
}
