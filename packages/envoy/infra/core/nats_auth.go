package core

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// User is one user of a hub's authorization. Kind is how a hub component built its grant, "" for a
// user no component built; a ClickHouse user's is KindClickHouse, whoever built it. Kind is never
// rendered: the held render, the layout steps' refusal and the snapshot comparison read it.
type User struct {
	Name       string   `json:"name"`
	NKey       string   `json:"nkey"`
	Publish    *Rules   `json:"publish"`
	Subscribe  *Rules   `json:"subscribe"`
	HasSeed    bool     `json:"hasSeed"`
	ClickHouse bool     `json:"clickHouse"`
	Label      string   `json:"-"`
	Kind       UserKind `json:"-"`
}

// UserKind is how a hub builds a static user's grant: the schema input that selects one of its
// builders, or a user the component adds itself. Each builder kind's value is that input's name.
type UserKind string

// The kinds of a hub's users: the six schema inputs of gcp:NatsHub's users, a host's set
// (machineId), a listener's own user (listenerMachineId, the webhook listener's set with
// githubWebhook), Dispatch's (dispatchMachineId), a daemon's (daemon), the event store's reader's
// (clickHouse) and an explicit set (permissions); then the users a component adds itself, its own
// listener's and the session user.
const (
	KindHost         UserKind = "machineId"
	KindListenerHost UserKind = "listenerMachineId"
	KindDispatch     UserKind = "dispatchMachineId"
	KindDaemon       UserKind = "daemon"
	KindClickHouse   UserKind = "clickHouse"
	KindPermissions  UserKind = "permissions"
	KindListener     UserKind = "listener"
	KindSession      UserKind = "sessionUser"
)

// UserKindOfInput is the kind the schema input named input selects, and whether input is one of
// the six that select a user's kind.
func UserKindOfInput(input string) (UserKind, bool) {
	switch kind := UserKind(input); kind {
	case KindHost, KindListenerHost, KindDispatch, KindDaemon, KindClickHouse, KindPermissions:
		return kind, true
	}
	return "", false
}

// KindGrant is the grant a hub builds for a user of kind on machine machineID, githubWebhook taking
// the webhook listener's set for a listener's own user: the one map from a builder kind to its
// grant, with the protected-family denies that a grant built on the listener grant takes where a
// hub renders it (natsgrant.FamilyDeny). It is false for KindPermissions, whose grant is the user's
// own rules, and for a kind no builder holds.
func KindGrant(kind UserKind, machineID string, githubWebhook bool) (Permissions, bool) {
	switch kind {
	case KindHost:
		return withFamilyDenies(HostPermissions(machineID), natsgrant.FamilyGrantHost), true
	case KindListenerHost:
		if githubWebhook {
			return withFamilyDenies(WebhookListenerHostPermissions(machineID), natsgrant.FamilyGrantListener), true
		}
		return withFamilyDenies(ListenerHostPermissions(machineID), natsgrant.FamilyGrantListener), true
	case KindDispatch:
		return withFamilyDenies(DispatchPermissions(machineID), natsgrant.FamilyGrantDispatch), true
	case KindDaemon:
		return DaemonPermissions(), true
	case KindClickHouse:
		return ClickHousePermissions(), true
	case KindListener:
		return withFamilyDenies(ListenerPermissions(machineID), natsgrant.FamilyGrantListener), true
	case KindSession:
		return SessionPermissions(), true
	}
	return Permissions{}, false
}

func (u User) label(i int) string {
	if u.Label != "" {
		return u.Label
	}
	return fmt.Sprintf("users[%d]", i)
}

type Rules struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

// Authorization is a hub's users, its fallback user and its callout, as its auth.conf renders them.
// StreamsOperatorMade says that every program beside the hub but the topology Job, which signs in
// through the auth service, reads its streams and makes none (bus.StreamsOperatorMadeEnvVar), so
// beside a callout each static user but the auth service's renders without a stream create, update,
// delete or restore (renderedPublish), and the auth service's is refused a grant wider than the
// auth service needs, since it renders as given.
// Layout declares a step of the account layout. EdgeMachines names the edge listeners whose
// inbox prefixes that step exports. Held restricts static writers that have no stop path.
// StaticPublishDeny adds denies after the held grants, so they apply in either render.
//
// LoginLevel is written in the login user's subscribe queue, server metadata and auth_users.
// A server takes a new level when it starts. Nil omits the level. Set 0 to lower a hub's level, and nil
// only to take its first raise back (infra/docs/nats-hub.md, "The login level").
//
// LoginJudge lets the login user also subscribe in natslevel.JudgeQueue, so that a second program sees each
// sign-in while the auth service answers it, and adds natslevel.JudgeName to auth_users. A server takes it
// when it starts. On a hub without a LoginLevel it also narrows who may answer: only the queue envoy-auth is
// left for that, so an auth service that subscribes in another queue, or in none, is locked out, and then
// nobody gets in. Look on the running servers at its queue first (infra/docs/nats-hub.md, "The judge's queue").
//
// Link is one side of the link to another set of servers, over which the message log moves.
//
// PrivateProjectsDaemon names the optional static daemon login alongside the callout service.
// It retains its daemon permissions and reads all projects, including private projects.
type Authorization struct {
	Users                 []User          `json:"users"`
	NoAuthUser            string          `json:"noAuthUser"`
	StaticUsersTCPOnly    bool            `json:"-"`
	Callout               *AuthCallout    `json:"callout"`
	PrivateProjects       bool            `json:"privateProjects"`
	PrivateProjectsDaemon string          `json:"-"`
	StreamsOperatorMade   bool            `json:"-"`
	Layout                natslayout.Step `json:"-"`
	EdgeMachines          []string        `json:"-"`
	Held                  bool            `json:"-"`
	StaticPublishDeny     []string        `json:"-"`
	LoginLevel            *int            `json:"-"`
	LoginJudge            bool            `json:"-"`
	Link                  *HubLink        `json:"-"`
}

var userName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,46}[a-z0-9])?$`)

func (a Authorization) Validate() error {
	_, err := a.validated()
	return err
}

func (a Authorization) validated() (Authorization, error) {
	if field := a.seedField(); field != "" {
		return Authorization{}, SeedRefusal(field)
	}
	if len(a.Users) == 0 {
		return Authorization{}, errors.New("users: an authorization needs at least one user")
	}
	users := make([]User, len(a.Users))
	keyed := 0
	for i, u := range a.Users {
		granted, err := u.granted(u.label(i))
		if err != nil {
			return Authorization{}, err
		}
		if err = granted.validate(); err != nil {
			return Authorization{}, fmt.Errorf("%s %q: %w", u.label(i), u.Name, err)
		}
		if u.NKey != "" {
			keyed++
		}
		users[i] = granted
	}
	if keyed == 0 {
		return Authorization{}, errors.New("users: every user is pending (no nkey), which renders a block naming no users, and nats-server reads that as no authentication at all")
	}
	a.Users = users
	for i, u := range a.Users {
		for j := range i {
			if a.Users[j].Name == u.Name {
				return Authorization{}, fmt.Errorf("%s %q: name repeats %s", u.label(i), u.Name, a.Users[j].label(j))
			}
			if u.NKey != "" && a.Users[j].NKey == u.NKey {
				return Authorization{}, fmt.Errorf("%s %q: nkey repeats %s %q", u.label(i), u.Name, a.Users[j].label(j), a.Users[j].Name)
			}
		}
	}
	for i, subject := range a.StaticPublishDeny {
		if !isSubjectPattern(subject) {
			return Authorization{}, InputErrorf("staticPublishDeny", "staticPublishDeny[%d] %q is no subject pattern; a publish deny is a plain subject", i, subject)
		}
	}
	if err := a.validateFallback(); err != nil {
		return Authorization{}, err
	}
	if err := a.validateCallout(); err != nil {
		return Authorization{}, err
	}
	return a.withLoginLevel()
}

func (a Authorization) validateFallback() error {
	if a.NoAuthUser == "" {
		return nil
	}
	switch u, ok := a.user(a.NoAuthUser); {
	case !ok:
		return fmt.Errorf("noAuthUser %q names no user", a.NoAuthUser)
	case u.NKey == "":
		return fmt.Errorf("noAuthUser %q names a pending user (no nkey); a client presenting no credential becomes a user the server knows", a.NoAuthUser)
	case u.HasSeed && u.Kind == KindClickHouse:
		return fmt.Errorf("noAuthUser %q is a ClickHouse reader and needs its own credential; omit noAuthUser or name a dedicated fallback user", a.NoAuthUser)
	case u.HasSeed:
		return fmt.Errorf("noAuthUser %q names a user with a seed (hasSeed); it is the identity of a client presenting no credential, which no seed authenticates", a.NoAuthUser)
	}
	return nil
}

func (a Authorization) validateFallbackScope() error {
	if a.NoAuthUser == "" {
		return nil
	}
	u, _ := a.user(a.NoAuthUser)
	for _, d := range []struct {
		field string
		rules *Rules
	}{{"publish", u.Publish}, {"subscribe", u.Subscribe}} {
		for i, entry := range d.rules.Allow {
			subject, _, _ := strings.Cut(entry, " ")
			first, _, _ := strings.Cut(subject, ".")
			if first == "*" || first == ">" {
				return InputErrorf("authorization", "authorization.noAuthUser %q: %s.allow[%d] %q must start with a literal subject token", u.Name, d.field, i, entry)
			}
		}
	}
	return nil
}

func (a Authorization) user(name string) (User, bool) {
	for _, u := range a.Users {
		if u.Name == name {
			return u, true
		}
	}
	return User{}, false
}

func (a Authorization) seedField() string {
	for i, u := range a.Users {
		if bus.HoldsSeed(u.Name) {
			return u.label(i) + ": name"
		}
	}
	for i, u := range a.Users {
		for _, d := range []struct {
			field string
			rules *Rules
		}{{"publish", u.Publish}, {"subscribe", u.Subscribe}} {
			if d.rules == nil {
				continue
			}
			for _, list := range []struct {
				field   string
				entries []string
			}{{d.field + ".allow", d.rules.Allow}, {d.field + ".deny", d.rules.Deny}} {
				if j := slices.IndexFunc(list.entries, bus.HoldsSeed); j >= 0 {
					return fmt.Sprintf("%s %q: %s[%d]", u.label(i), u.Name, list.field, j)
				}
			}
		}
	}
	if bus.HoldsSeed(a.NoAuthUser) {
		return "noAuthUser"
	}
	if bus.HoldsSeed(a.PrivateProjectsDaemon) {
		return "privateProjectsDaemon"
	}
	if a.Callout != nil {
		return a.Callout.seedField()
	}
	return ""
}

func (u User) granted(label string) (User, error) {
	if !u.ClickHouse {
		return u, nil
	}
	if u.NKey == "" {
		return User{}, InputErrorf(label+".nkey", "%s %q: nkey is required beside clickHouse: a pending user (no nkey) is never rendered, so the grant would stand for nothing", label, u.Name)
	}
	for _, d := range []struct {
		field string
		rules *Rules
	}{{"publish", u.Publish}, {"subscribe", u.Subscribe}} {
		if d.rules != nil {
			return User{}, InputErrorf(label+"."+d.field, "%s %q: %s is set beside clickHouse, whose rules are ClickHousePermissions; a clickHouse user takes neither publish nor subscribe", label, u.Name, d.field)
		}
	}
	grant := ClickHousePermissions()
	u.Publish, u.Subscribe, u.Kind = &grant.Publish, &grant.Subscribe, KindClickHouse
	return u, nil
}

func (u User) validate() error {
	if !userName.MatchString(u.Name) {
		return fmt.Errorf("name must match %s", userName)
	}
	directions := []struct {
		field string
		rules *Rules
	}{{"publish", u.Publish}, {"subscribe", u.Subscribe}}
	if u.NKey == "" {
		if !u.HasSeed {
			return errors.New("hasSeed is required for a pending user (no nkey): it is never rendered, so without a seed it stands for nothing")
		}
		for _, d := range directions {
			if d.rules != nil {
				return fmt.Errorf("%s is set on a pending user (no nkey), which is never rendered", d.field)
			}
		}
		return nil
	}
	if !IsUserPublicKey(u.NKey) {
		return errors.New("nkey is not a user public key (U and 55 base32 characters with a valid checksum); give the public key, never a seed")
	}
	for _, d := range directions {
		if d.rules == nil {
			return fmt.Errorf("%s is required for a user with an nkey", d.field)
		}
	}
	for _, d := range directions {
		if err := d.rules.validate(d.field); err != nil {
			return err
		}
	}
	return nil
}

func (r *Rules) validate(direction string) error {
	if len(r.Allow) == 0 {
		return fmt.Errorf(`%s.allow must name at least one entry; write [">"] to mean everything`, direction)
	}
	for _, list := range []struct {
		field   string
		entries []string
	}{{direction + ".allow", r.Allow}, {direction + ".deny", r.Deny}} {
		for i, entry := range list.entries {
			subject, queue, queued := strings.Cut(entry, " ")
			if !isSubjectPattern(subject) || (queued && !isSubjectPattern(queue)) {
				return fmt.Errorf(`%s[%d] %q is neither a subject pattern nor "<subject> <queue>"`, list.field, i, entry)
			}
			if queued && direction != "subscribe" {
				return fmt.Errorf(`%s[%d] %q names a queue group, which scopes only subscriptions; a %s rule is a plain subject`, list.field, i, entry, direction)
			}
			if queued && list.field == "subscribe.deny" {
				return fmt.Errorf(`%s[%d] %q names a queue group; nats-server before 2.15 does not enforce a queue-scoped subscribe deny as written: write a plain subject, or narrow subscribe.allow`, list.field, i, entry)
			}
		}
	}
	return nil
}

func isSubjectPattern(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	tokens := strings.Split(s, ".")
	for i, token := range tokens {
		if token == "" || strings.IndexFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return false
		}
		if strings.ContainsAny(token, "*>") && token != "*" && token != ">" {
			return false
		}
		if token == ">" && i != len(tokens)-1 {
			return false
		}
	}
	return true
}

// ErrTopologyRows marks a refusal of the render that no input causes: a fault of the declaration's
// inputs that topology's own rows give (natslayout.TopologyInputs), which only the code writes. A
// caller that names the input of each refusal finds it with errors.Is, and names none for it.
var ErrTopologyRows = errors.New("topology's own rows give the layout's declaration an input it refuses")

func (a Authorization) Render(header []string) (string, error) {
	return a.renderFrom(header, natslayout.TopologyInputs)
}

func (a Authorization) renderFrom(header []string, inputs func(edgeMachines []string) (natslayout.Inputs, error)) (string, error) {
	return a.renderUsing(header, inputs, Authorization.render, renderStep)
}

func (a Authorization) renderUsing(header []string, inputs func([]string) (natslayout.Inputs, error), flat func(Authorization, []string) string, layout func(Authorization, natslayout.Inputs) (string, error)) (string, error) {
	granted, err := a.validated()
	if err != nil {
		return "", err
	}
	granted, err = granted.withHeldGrants()
	if err != nil {
		return "", err
	}
	granted = granted.withStaticPublishDeny()
	if err := checkHeader(header); err != nil {
		return "", err
	}
	if err := granted.refuseLink(); err != nil {
		return "", err
	}
	if granted.Layout == natslayout.StepNone {
		if len(granted.EdgeMachines) > 0 {
			return "", InputErrorf("accountLayoutEdgeMachines", "accountLayoutEdgeMachines names edge machines with no accountLayout: only a layout step's exports name them")
		}
		text := flat(granted, header) + granted.linkText()
		if err := RenderedHubConfigRefusal(text, nil); err != nil {
			return "", err
		}
		return text, nil
	}
	var refused *natslayout.EdgeMachineError
	if errors.As(natslayout.CheckEdgeMachines(granted.EdgeMachines), &refused) {
		input := fmt.Sprintf("accountLayoutEdgeMachines[%d]", refused.Index)
		return "", InputErrorf(input, "%s: %w", input, refused)
	}
	in, err := inputs(granted.EdgeMachines)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrTopologyRows, err)
	}
	text, err := layout(granted, in)
	if err != nil {
		return "", err
	}
	text = granted.headerText(header) + text + granted.linkText()
	if err := RenderedHubConfigRefusal(text, nil); err != nil {
		return "", err
	}
	return text, nil
}

func (a Authorization) withStaticPublishDeny() Authorization {
	if len(a.StaticPublishDeny) == 0 {
		return a
	}
	users := slices.Clone(a.Users)
	for i := range users {
		users[i].Publish = WithPublishDeny(users[i].Publish, a.StaticPublishDeny)
	}
	a.Users = users
	return a
}

// WithPublishDeny is a copy of publish with each subject of deny that its deny list lacks added
// after it, in deny's order; publish itself is left as it was. The hub judges a user's rules for
// the protected subjects with the render's StaticPublishDeny added this way.
func WithPublishDeny(publish *Rules, deny []string) *Rules {
	rules := Rules{}
	if publish != nil {
		rules = Rules{Allow: publish.Allow, Deny: slices.Clone(publish.Deny)}
	}
	for _, subject := range deny {
		if !slices.Contains(rules.Deny, subject) {
			rules.Deny = append(rules.Deny, subject)
		}
	}
	return &rules
}

func checkHeader(header []string) error {
	for i, line := range header {
		if bus.HoldsSeed(line) {
			return SeedRefusal(fmt.Sprintf("header[%d]", i))
		}
		if strings.ContainsAny(line, "\r\n") {
			return fmt.Errorf("header[%d] holds a line break; each header line is one comment line", i)
		}
	}
	return nil
}

func (a Authorization) render(header []string) string {
	var b strings.Builder
	b.WriteString(a.headerText(header))
	b.WriteString("authorization {\n  users: [\n")
	a.writeUsers(&b, "    ")
	block, tail, timeout := a.calloutParts()
	b.WriteString("  ]\n" + block + timeout + "}\n")
	a.writeFallback(&b)
	b.WriteString(tail)
	return b.String()
}

func (a Authorization) headerText(header []string) string {
	var b strings.Builder
	for _, line := range header {
		b.WriteString("# " + line + "\n")
	}
	if a.Held {
		b.WriteString(HeldRenderMarker + "\n")
	}
	return b.String()
}

func (a Authorization) writeUsers(b *strings.Builder, indent string) {
	for _, u := range a.Users {
		if u.NKey == "" {
			continue
		}
		user := Object{
			{"nkey", u.NKey},
			{"permissions", Object{{"publish", a.renderedPublish(u).object()}, {"subscribe", u.Subscribe.object()}}},
		}
		if a.StaticUsersTCPOnly {
			user = append(user, Field{"allowed_connection_types", []string{"STANDARD"}})
		}
		b.WriteString(indent + "# " + u.Name + "\n")
		b.WriteString(indent + PyJSON(user, PyJSONOptions{SortKeys: true}) + "\n")
	}
}

func (a Authorization) writeFallback(b *strings.Builder) {
	if a.NoAuthUser == "" {
		return
	}
	fallback, _ := a.user(a.NoAuthUser)
	b.WriteString("# " + a.NoAuthUser + ": a client presenting no credential becomes this user\n")
	b.WriteString("no_auth_user: " + PyJSON(fallback.NKey, PyJSONOptions{EnsureASCII: true}) + "\n")
}

func (r *Rules) object() Object {
	object := Object{{"allow", r.Allow}}
	if len(r.Deny) > 0 {
		object = append(object, Field{"deny", r.Deny})
	}
	return object
}

func (a Authorization) StartScript(configHeader, serverArgs []string, configPath string) (string, error) {
	return a.startScriptUsing(configHeader, serverArgs, configPath, Authorization.render)
}

// AWSStartScript renders the AWS NATS TCP startup script with authorization and a scoped fallback.
func (a *Authorization) AWSStartScript(configHeader, serverArgs []string, configPath string) (string, error) {
	if a == nil {
		return "", InputErrorf("authorization", "authorization is required for the NATS client port")
	}
	config, err := a.AWSConfig(configHeader)
	if err != nil {
		return "", err
	}
	if err := checkStartScriptArgs(serverArgs, configPath); err != nil {
		return "", err
	}
	return natsStartCommand(config, configPath, serverArgs), nil
}

// AWSConfig renders the complete authorization used by a Fargate NATS member.
func (a Authorization) AWSConfig(header []string) (string, error) {
	granted, err := a.validated()
	if err != nil {
		return "", InputErrorf("authorization", "authorization: %w", err)
	}
	if err := granted.validateFallbackScope(); err != nil {
		return "", err
	}
	if err := checkHeader(header); err != nil {
		return "", InputErrorf("configHeader", "configHeader: %w", err)
	}
	config, err := a.Render(header)
	if err != nil {
		return "", InputErrorf("authorization", "authorization: %w", err)
	}
	if a.PrivateProjects {
		config += privateMonitorLines
	}
	return config, nil
}

func (a Authorization) startScriptUsing(configHeader, serverArgs []string, configPath string, render func(Authorization, []string) string) (string, error) {
	return a.startScript(configHeader, serverArgs, configPath, render)
}

func (a *Authorization) startScript(configHeader, serverArgs []string, configPath string, render func(Authorization, []string) string) (string, error) {
	if a == nil {
		return "", InputErrorf("authorization", "authorization is required for the NATS client port")
	}
	granted, err := a.validated()
	if err != nil {
		return "", InputErrorf("authorization", "authorization: %w", err)
	}
	if err := checkStartScriptArgs(serverArgs, configPath); err != nil {
		return "", err
	}
	if err := checkHeader(configHeader); err != nil {
		return "", InputErrorf("configHeader", "configHeader: %w", err)
	}
	config := render(granted, configHeader)
	if a.PrivateProjects {
		config += privateMonitorLines
	}
	if err := RenderedHubConfigRefusal(config, nil); err != nil {
		return "", err
	}
	return natsStartCommand(config, configPath, serverArgs), nil
}

func checkStartScriptArgs(serverArgs []string, configPath string) error {
	if configPath == "" {
		return InputErrorf("configPath", "configPath is required with authorization: the start script writes the configuration there")
	}
	if bus.HoldsSeed(configPath) {
		return InputErrorf("configPath", "%w", SeedRefusal("configPath"))
	}
	for i, arg := range serverArgs {
		if bus.HoldsSeed(arg) {
			return InputErrorf("serverArgs", "%w", SeedRefusal(fmt.Sprintf("serverArgs[%d]", i)))
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		if why, ok := authorizationFlags[name]; ok && strings.HasPrefix(arg, "-") {
			return InputErrorf("serverArgs", "serverArgs[%d] sets nats-server's -%s, which %s", i, name, why)
		}
	}
	return nil
}

func natsStartCommand(config, configPath string, serverArgs []string) string {
	command := append([]string{"nats-server", "--config", configPath}, serverArgs...)
	return "set -eu; printf '%s' " + ShellQuote(config) + " > " + ShellQuote(configPath) + "; exec " + ShellJoin(command)
}

const PrivateMonitorHost = "127.0.0.1"

const privateMonitorLines = "# private projects: monitoring answers on loopback alone, so no peer of the task reads /connz, /subsz or /jsz\n" +
	"http: \"" + PrivateMonitorHost + ":0\"\n"

var authorizationFlags = map[string]string{
	"c":              "loads another configuration file in place of the rendered one",
	"config":         "loads another configuration file in place of the rendered one",
	"auth":           "adds a token beside the rendered nkey users",
	"user":           "adds a user beside the rendered nkey users",
	"pass":           "sets a password beside the rendered nkey users",
	"cluster":        "opens or solicits a route that no client permission binds",
	"cluster_listen": "opens or solicits a route that no client permission binds",
	"routes":         "opens or solicits a route that no client permission binds",
}
