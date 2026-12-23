package core

import (
	"fmt"
	"strings"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// AuthCallout is a NATS server's authorization callout: every client that is not one of the
// authorization's keyed users is admitted, or refused, by the auth service (dispatch://INFRA-840),
// which reads the client's token and answers with that connection's grant. The server runs in
// config mode, with no accounts block, so the service places each client in the global account,
// $G, beside the static users.
type AuthCallout struct {
	Issuer      string `json:"issuer"`
	XKey        string `json:"xkey"`
	ServiceUser string `json:"serviceUser"`
}

const calloutPingLines = "# a replica of the auth service that answers nothing is dropped from the callout's queue group within 80 s\n" +
	"ping_interval: \"20s\"\n" +
	"ping_max: 2\n"

const privateProjectsTagLines = privateProjectsTagComment + "server_tags: [\"" + natsgrant.PrivateProjectsServerTag + "\"]\n"

// privateProjectsTagComment is privateProjectsTagLines' comment line, which a private hub's step
// render writes before its one server_tags line too (stepTagLines).
const privateProjectsTagComment = "# this hub is rendered with privateProjects: nats-server names this tag in each authorization request it sends the auth service\n"

// stepTagLines are the lines a layout step's render ends with in place of privateProjectsTagLines:
// the step's tag (natslayout.StepTag), which Cipher's placement reads from each authorization
// request, in one server_tags line beside the private-projects tag when the hub has one, since
// nats-server's parser keeps only the last of two server_tags keys (conf/parse.go at v2.15.4).
// They are part of CalloutLines, so a change of step rolls the clustered hub's pods.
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
	calloutRequestSubject = "$SYS.REQ.USER.AUTH"
	calloutReplyPrefix    = "$SYS._INBOX."
)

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
		return InputErrorf("callout", "callout.xkey is required: without it nats-server sends each connecting client's token to the auth service unsealed, on %s", calloutRequestSubject)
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
	}
	if !a.PrivateProjects {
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
	service, _ := a.user(a.Callout.ServiceUser)
	if field, entry, wide := serviceGrantRefusal(service); wide {
		return InputErrorf("privateProjects", "privateProjects: callout.serviceUser %q: %s %q is wider than the auth service's grant, which subscribes %s and publishes only its replies under %s; with a wider grant the service user is a client that connects past the auth service",
			service.Name, field, entry, calloutRequestSubject, calloutReplyPrefix)
	}
	for i, u := range a.Users {
		if u.Name == a.Callout.ServiceUser {
			continue
		}
		what := "a stored client seed"
		if !u.HasSeed {
			what = "a static client user"
		}
		return InputErrorf("privateProjects", "privateProjects: %s %q: %s while a project is private; every client connects through the auth service, so callout.serviceUser %q is the only user", u.label(i), u.Name, what, a.Callout.ServiceUser)
	}
	return nil
}

func serviceGrantRefusal(u User) (field, entry string, wide bool) {
	for i, e := range u.Publish.Allow {
		if !strings.HasPrefix(e, calloutReplyPrefix) || len(e) == len(calloutReplyPrefix) {
			return fmt.Sprintf("publish.allow[%d]", i), e, true
		}
	}
	for i, e := range u.Subscribe.Allow {
		if subject, _, _ := strings.Cut(e, " "); subject != calloutRequestSubject {
			return fmt.Sprintf("subscribe.allow[%d]", i), e, true
		}
	}
	return "", "", false
}

// CalloutLines is every line Render's text holds because of the callout, "" without one, for an
// authorization Validate accepts: the auth_callout block inside the authorization block, then the
// ping lines and the server tags' lines that end the text, the layout step's at a step
// (stepTagLines) and else, beside PrivateProjects, the private-projects tag's (calloutParts, which
// Render writes from too). nats-server v2.15.4 refuses a whole reload that changes its callout
// ("config reload not supported for AuthCallout": server/reload.go diffOptions has no case for it
// and refuses it at :2680-2689), so a server takes a changed block only when it restarts.
// The ping lines come and go only with that block, so the one reload of them the server would take
// is an edit of calloutPingLines itself (reload.go:2419-2422), which each connection applies when
// its timer next re-arms, within one interval of 20 s (reload.go:1171-1173 only logs;
// client.go:6280-6300). A change of the server tags alone does reload, and closes every callout
// connection (privateProjectsTagLines). A component that reloads its servers rolls them when this
// text changes, so every server takes a change at one known moment, its restart, after the
// component has written the new text (the clustered hub's ConfigMap), with each connection's timer
// started fresh; a reload of the tags comes whenever the file on a server changes (the kubelet's
// update of a mounted ConfigMap), which nothing orders. The clustered hub's pin of its routes'
// ping (gcp clusteredHubCluster) appears and goes with the callout, so it always arrives with such
// a roll. auth_users is in it, so a keyed user added or removed changes it.
func (a Authorization) CalloutLines() string {
	block, tail := a.calloutParts()
	return block + tail
}

func (a Authorization) calloutParts() (block, tail string) {
	if a.Callout == nil {
		return "", ""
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
	return a.Callout.block(a.Users, account), tail
}

func (c AuthCallout) block(users []User, account string) string {
	keys := []string{}
	for _, u := range users {
		if u.NKey != "" {
			keys = append(keys, u.NKey)
		}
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
