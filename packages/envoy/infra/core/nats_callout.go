package core

import (
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
)

type AuthCallout struct {
	Issuer      string `json:"issuer"`
	XKey        string `json:"xkey"`
	ServiceUser string `json:"serviceUser"`
}

const calloutPingLines = "# a replica of the auth service that answers nothing is dropped from the callout's queue group within 80 s\n" +
	"ping_interval: \"20s\"\n" +
	"ping_max: 2\n"

// RoutePingInterval is the ping interval each clustered hub writes into its NATS cluster block, so
// that the routes between its servers keep it beside the callout's shorter client ping (a route
// falls back to the top-level ping_interval).
const RoutePingInterval = "30s"

// RoutePingMax is the number of unanswered pings after which a clustered hub's server closes a route
// as stale, written beside RoutePingInterval.
const RoutePingMax = 2

const privateProjectsTagLines = privateProjectsTagComment + "server_tags: [\"" + natsgrant.PrivateProjectsServerTag + "\"]\n"

const privateProjectsTagComment = "# this hub is rendered with privateProjects: nats-server names this tag in each authorization request it sends the auth service\n"

func stepTagLines(step natslayout.Step, private bool) string {
	comment := "# this hub renders the account layout step " + string(step) + ": nats-server names its tag in each authorization request it sends the auth service\n"
	tags := []string{natslayout.StepTag(step)}
	if private {
		comment = privateProjectsTagComment + comment
		tags = []string{natsgrant.PrivateProjectsServerTag, natslayout.StepTag(step)}
	}
	return comment + "server_tags: " + PyJSON(tags, PyJSONOptions{EnsureASCII: true}) + "\n"
}

const (
	CalloutRequestSubject = "$SYS.REQ.USER.AUTH"
	CalloutReplyPrefix    = "$SYS._INBOX."
)

// CalloutReplyEntry reports whether a publish allow entry stays within the auth service's grant:
// a subject pattern under $SYS._INBOX., the server's reply inboxes. Entries are subject patterns,
// whose tokens hold no '.', so an entry beginning $SYS._INBOX. matches only subjects under it.
// serviceGrantRefusal and the writer hold's render check (writerhold's serviceGrantFindings) read
// a grant by it.
func CalloutReplyEntry(entry string) bool {
	return strings.HasPrefix(entry, CalloutReplyPrefix) && len(entry) > len(CalloutReplyPrefix)
}

// CalloutRequestEntry reports whether a subscribe allow entry stays within the auth service's
// grant: $SYS.REQ.USER.AUTH, with or without a queue group after a space.
func CalloutRequestEntry(entry string) bool {
	subject, _, _ := strings.Cut(entry, " ")
	return subject == CalloutRequestSubject
}

func (c AuthCallout) seedField() string {
	for _, f := range []struct{ field, value string }{
		{"callout.issuer", c.Issuer}, {"callout.xkey", c.XKey}, {"callout.serviceUser", c.ServiceUser},
	} {
		if bus.HoldsSeed(f.value) {
			return f.field
		}
	}
	return ""
}

func (c AuthCallout) validate(a Authorization) error {
	if !isPublicKey(c.Issuer, nkeys.PrefixByteAccount) {
		return InputErrorf("callout", "callout.issuer is not an account public key (A and 55 base32 characters with a valid checksum); give the public key of the account whose seed signs the auth service's answers, never the seed")
	}
	if c.XKey == "" {
		return InputErrorf("callout", "callout.xkey is required: without it nats-server sends each connecting client's token to the auth service unsealed, on %s", CalloutRequestSubject)
	}
	if !isPublicKey(c.XKey, nkeys.PrefixByteCurve) {
		return InputErrorf("callout", "callout.xkey is not a curve public key (X and 55 base32 characters with a valid checksum); give the public key, never the seed")
	}
	if u, ok := a.user(c.ServiceUser); !ok || u.NKey == "" {
		return InputErrorf("callout", "callout.serviceUser %q names no keyed user: the auth service connects as one of users, with an nkey", c.ServiceUser)
	}
	if c.ServiceUser == a.NoAuthUser {
		return InputErrorf("callout", "callout.serviceUser %q is noAuthUser: a client presenting no credential would become the auth service, and answer every connection's authorization", c.ServiceUser)
	}
	return nil
}

func (a Authorization) validateCallout() error {
	if a.Callout != nil {
		if err := a.Callout.validate(a); err != nil {
			return err
		}
		if a.StreamsOperatorMade {
			if err := a.refuseWiderService("streamsOperatorMade"); err != nil {
				return err
			}
		}
		for i, u := range a.Users {
			if a.StreamsOperatorMade && u.NKey != "" && u.Name != a.Callout.ServiceUser && len(a.renderedPublish(u).Allow) == 0 {
				return fmt.Errorf("%s %q: beside a callout, with the streams operator-made (streamsOperatorMade), a static user publishes no stream create, update, delete or restore, and it holds nothing else to publish; nats-server reads an empty publish allow list as every subject", u.label(i), u.Name)
			}
		}
	}
	return a.validatePrivateProjects()
}

func (a Authorization) validatePrivateProjects() error {
	if !a.PrivateProjects {
		if a.PrivateProjectsDaemon != "" {
			return InputErrorf("privateProjectsDaemon", "privateProjectsDaemon %q is set without privateProjects, and only a hub with private projects refuses the daemons' shared login: remove the input", a.PrivateProjectsDaemon)
		}
		return nil
	}
	if a.Callout == nil {
		return InputErrorf("privateProjects", "privateProjects: a project can be private only while the server admits each client through the auth service, and the authorization has no callout")
	}
	for i, u := range a.Users {
		if a.NoAuthUser != "" && u.Name == a.NoAuthUser {
			return InputErrorf("privateProjects", "privateProjects: %s %q is noAuthUser: a client presenting no credential would become it while a project is private", u.label(i), u.Name)
		}
	}
	if err := a.refuseWiderService("privateProjects"); err != nil {
		return err
	}
	rule := fmt.Sprintf("every client connects through the auth service, so callout.serviceUser %q is the only user", a.Callout.ServiceUser)
	if a.PrivateProjectsDaemon != "" {
		if err := a.validatePrivateProjectsDaemon(); err != nil {
			return err
		}
		rule = fmt.Sprintf("every other client connects through the auth service, so callout.serviceUser %q and privateProjectsDaemon %q are the only users", a.Callout.ServiceUser, a.PrivateProjectsDaemon)
	}
	for i, u := range a.Users {
		if u.Name == a.Callout.ServiceUser || u.Name == a.PrivateProjectsDaemon {
			continue
		}
		what := "a stored client seed"
		if !u.HasSeed {
			what = "a static client user"
		}
		return InputErrorf("privateProjects", "privateProjects: %s %q: %s while a project is private; %s", u.label(i), u.Name, what, rule)
	}
	return nil
}

func (a Authorization) validatePrivateProjectsDaemon() error {
	const input = "privateProjectsDaemon"
	if a.PrivateProjectsDaemon == a.Callout.ServiceUser {
		return InputErrorf(input, "privateProjectsDaemon %q is callout.serviceUser, the auth service's own user: name the daemons' shared login, or remove the input", a.PrivateProjectsDaemon)
	}
	u, ok := a.user(a.PrivateProjectsDaemon)
	if !ok || u.NKey == "" {
		return InputErrorf(input, "privateProjectsDaemon %q names no user with a key in the hub's file: remove the input once that login is gone", a.PrivateProjectsDaemon)
	}
	if field, entry, wide := daemonGrantRefusal(u); wide {
		return InputErrorf(input, "privateProjectsDaemon %q: %s %q is no right of a daemon: beside those of DaemonPermissions() this login may delete one project's earlier reader by its full name and hear %s",
			u.Name, field, entry, daemonEngineSubjects)
	}
	return nil
}

const daemonEngineSubjects = bus.DispatchTopicPrefix + "engine.>"

func daemonGrantRefusal(u User) (field, entry string, wide bool) {
	daemon := natsgrant.Daemon()
	return grantRefusal(u,
		func(e string) bool {
			return slices.Contains(daemon.Publish, e) || natsgrant.DeletesDaemonEarlierConsumer(e)
		},
		func(e string) bool { return slices.Contains(daemon.Subscribe, e) || e == daemonEngineSubjects })
}

func grantRefusal(u User, publishes, hears func(entry string) bool) (field, entry string, wide bool) {
	for i, e := range u.Publish.Allow {
		if !publishes(e) {
			return fmt.Sprintf("publish.allow[%d]", i), e, true
		}
	}
	for i, e := range u.Subscribe.Allow {
		if !hears(e) {
			return fmt.Sprintf("subscribe.allow[%d]", i), e, true
		}
	}
	return "", "", false
}

func (a Authorization) renderedPublish(u User) *Rules {
	if a.Callout == nil || !a.StreamsOperatorMade || u.Name == a.Callout.ServiceUser {
		return u.Publish
	}
	narrowed := natsgrant.ForCallout(natsgrant.Permissions{Publish: u.Publish.Allow, PublishDeny: u.Publish.Deny})
	return &Rules{Allow: narrowed.Publish, Deny: narrowed.PublishDeny}
}

func (a Authorization) refuseWiderService(setting string) error {
	service, _ := a.user(a.Callout.ServiceUser)
	if field, entry, wide := serviceGrantRefusal(service); wide {
		return InputErrorf(setting, "%s: callout.serviceUser %q: %s %q is wider than the auth service's grant, which subscribes %s and publishes only its replies under %s; with a wider grant the service user is a client that connects past the auth service",
			setting, service.Name, field, entry, CalloutRequestSubject, CalloutReplyPrefix)
	}
	return nil
}

func serviceGrantRefusal(u User) (field, entry string, wide bool) {
	return grantRefusal(u, CalloutReplyEntry, CalloutRequestEntry)
}

func (a Authorization) CalloutLines() string {
	block, tail, _ := a.calloutParts()
	return block + tail
}

func (a Authorization) calloutParts() (block, tail, timeout string) {
	if a.Callout == nil {
		return "", "", ""
	}
	tail = calloutPingLines
	account := ""
	switch {
	case a.Layout != natslayout.StepNone:
		account = natslayout.ClientsAccount
		tail += stepTagLines(a.Layout, a.PrivateProjects)
	case a.PrivateProjects:
		tail += privateProjectsTagLines
	}
	return a.Callout.block(a.Users, account, a.LoginLevel), tail + a.loginLevelMetadata(), "  timeout: 2\n"
}

func (c AuthCallout) block(users []User, account string, level *int) string {
	keys := []string{}
	for _, u := range users {
		if u.NKey != "" {
			keys = append(keys, u.NKey)
		}
	}
	if level != nil {
		keys = append(keys, natslevel.UserName(*level))
	}
	ascii := PyJSONOptions{EnsureASCII: true}
	text := "  auth_callout {\n" +
		"    issuer: " + PyJSON(c.Issuer, ascii) + "\n"
	if account != "" {
		text += "    account: " + PyJSON(account, ascii) + "\n"
	}
	return text +
		"    auth_users: " + PyJSON(keys, ascii) + "\n" +
		"    xkey: " + PyJSON(c.XKey, ascii) + "\n" +
		"  }\n"
}
