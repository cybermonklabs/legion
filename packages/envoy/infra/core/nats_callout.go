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
	// Issuer is the public key of the account (A and 55 base32 characters) whose seed signs the
	// auth service's answers. nats-server v2.15.4 admits a client only on an answer that key signed,
	// sealed or not, holding a user JWT that key issued (server/auth_callout.go:171-193, :231-234,
	// :280-282).
	Issuer string `json:"issuer"`
	// XKey is a curve public key (X and 55 base32 characters). The server seals each request to the
	// service with it, so only the service reads a client's token; without it the request, the
	// token in it, crosses $SYS.REQ.USER.AUTH unsealed (v2.15.4 server/auth_callout.go:78-95,
	// :599-608).
	XKey string `json:"xkey"`
	// ServiceUser is the Name of the keyed user the auth service connects as.
	ServiceUser string `json:"serviceUser"`
}

// The callout block sets no authorization timeout, so nats-server's default of 2 s stands
// (server/const.go AUTH_TIMEOUT): the auth service must answer a client within 1.5 s. A longer
// timeout would promise the service time a Go client does not wait. nats-server sends a client its
// first PING 2 s after it connects, plus up to 20% (server/client.go setFirstPingTimer), also while
// the client's CONNECT still waits for the callout, and the handshake of nats.go v1.56.0 and
// earlier reads anything but PONG as an error ("nats: expected 'PONG', got 'PING'"), so such a Go
// client fails at about 2 s whatever timeout is set (nats_callout_timeout_live_test.go). The
// nats.go this module pins, v1.56.1-0.20261214110948-3817e088bf1f, answers that PING and keeps
// waiting (nats-io/nats.go#2301), but a client built on an earlier one does not, so the budget
// stays. nats.js 2.29.3 waits out that PING and was
// admitted on an answer at 1.0 s, 1.8 s and, under a 5 s timeout, 3.5 s. No nats-server 2.15.1
// setting delays the first PING past 2 s: a ping_interval below 2 s moves it earlier, and
// DisableShortFirstPing is `json:"-"` in server/opts.go (server/client.go:7122-7139).

// calloutPingLines are the top-level options a callout adds after the authorization block: the
// hub's backstop that drops a replica of the auth service that hangs from the callout's queue
// group, where the server's defaults (ping_interval 2 minutes, ping_max 2: server/const.go:120-123)
// keep it there 4 to 8 minutes while each client sent to it is refused. It is the only thing that
// acts when a replica's node loses its network; a liveness probe that restarts a replica whose
// process stops answering, in seconds, is dispatch://INFRA-840's to provide.
//
// nats-server v2.15.1 (server/client.go processPingTimer, :5943-6001) fires each connection's ping
// timer every ping_interval. It skips a client's PING when it read messages, subscriptions or a
// client PING from it within the interval (:5970-5978, :1684-1688, :2814-2818; a PONG does not
// count), and closes the connection as a "Stale Connection" when one more PING would exceed
// ping_max outstanding (:5983-5993). So a replica that hangs is closed 40 to 80 s later: 2 to 3
// intervals if it had sent nothing in the interval before, 3 to 4 if it sent data up to the hang;
// its queue subscription goes with it (nats_ping_live_test.go).
//
// A client whose event loop blocks, or whose link stalls, is kept for any stall shorter than 40 s,
// where 3 s would close it after 6 to 12 s; envoy-client's own 10 s Bun.spawnSync block is
// survived. The Legion daemon (its own natsauth.detectSilentCuts, on every connection its Connect
// opens), and Dispatch's server and the session listener's stream connection (envoy's
// bus.WithSilentCutDetection), ping the server every 1 s, and the TS plugins every 10 s, so the
// server does not ping those connections while they are up. The listener's role-lane and
// session-consumer connections, and other Go clients, keep nats.go's 2-minute ping, so the server
// pings each of them when it is idle for a whole interval: every 20 s instead of every 2 minutes.
// Apart from that, the server pings every client once an hour to measure its round trip (:5966,
// const.go:224). The first PING to a new client stays at 2 s (client.go:7128-7142), so the
// callout's 1.5 s answer budget is unchanged.
//
// It does not catch a replica whose request handler deadlocks while its process runs: nats.go
// answers a PING from its read loop (nats.go v1.55.0 processPing at nats.go:4278, called at parser.go:324), not
// from a handler, so the replica keeps its place in the group. Only the service can leave the
// group then, by unsubscribing or closing its connection; that is INFRA-840's to provide.
//
// ping_interval also governs a server's routes unless cluster.ping_interval is set, so the
// clustered hub pins the routes' own (gcp clusteredHubCluster). The lines are part of
// CalloutLines, whose change rolls the clustered hub's pods.
const calloutPingLines = "# a replica of the auth service that answers nothing is dropped from the callout's queue group within 80 s\n" +
	"ping_interval: \"20s\"\n" +
	"ping_max: 2\n"

// privateProjectsTagLines are the lines a callout adds after the ping lines beside
// PrivateProjects with no layout step (stepTagLines replaces them at a step): the server tag
// natsgrant.PrivateProjectsServerTag. nats-server v2.15.4 reads server_tags (server/opts.go:1914)
// and copies the server's tags into each authorization request it sends the auth service
// (claim.Server.Tags = s.getOpts().Tags, server/auth_callout.go:536). The request's server claim
// also carries the server's name, host, id, version, cluster and xkey (auth_callout.go:526-532,
// :542), and none of those says how the hub was rendered, so the tag is how a request can show
// that its hub was rendered with PrivateProjects. The auth service does not read it yet: its
// private-hub admission, which is to admit Dispatch's hub-admission proof and hold every listener
// to required privacy mode only on a request that carries the tag (natsgrant.HubAdmissionAudience,
// natsgrant.PrivacyRequiredSuffix), is later work (natsgrant's package comment). A hub rendered
// without PrivateProjects carries no private-projects tag. The comment line says only what the tag
// is, so it stays true once the auth service reads the tag, and that change rolls no hub.
//
// The lines are part of CalloutLines, so the clustered hub rolls its pods when the tag comes or
// goes (CalloutLines says why). nats-server also reloads server_tags (server/reload.go:381-391,
// :2343-2344), so a change of the tag alone reaches a running server whose file is reloaded, as
// the clustered hub's reloader does, before any restart. nats-server v2.15.4 keeps a callout
// connection's grant across a reload: it skips that connection's authorization, and closes it only
// when its account is gone (server/reload.go:3124-3145, :3192-3199) or when the reload changes a
// callout input (calloutInputsChanged, server/reload.go:2702-2704, :3228-3266; closed at
// :3058-3068, :3118-3121), and each connection it closes reconnects through the callout. On a
// server with an auth_callout and no trusted operator, the callout inputs are: the server tags;
// the authorization block's own user, password, token and proxy_required; no_auth_user; the client
// TLS block's verify_and_map; the --tlsverify flag; the number of user entries and the number of
// nkey entries; a user entry's name, password, account, connection deadline, proxy_required or
// allowed_connection_types; and an nkey entry's key, account, proxy_required or
// allowed_connection_types. A change of a user's permissions, or of the users' order (diffOptions
// sorts both lists first, :2201-2204), is none of them. A reload that changes the auth_callout
// block itself is refused (:2680-2689). So no reload shows that a callout connection holds the
// grant the auth service answers now.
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

// The auth service's grant as NATS defines it: the service subscribes to the authorization
// requests (server/auth_callout.go AuthCalloutSubject) and publishes only its answers, to the
// server's reply inbox under $SYS._INBOX. (server/events.go InboxPrefix).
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

// validate refuses a callout the server would read otherwise than it says, or that would send a
// client's token unsealed, naming the field: an issuer that is not an account public key, no xkey
// or one that is not a curve public key, a service user that names no keyed user of a, and a
// service user that is a's noAuthUser, as whom a client presenting no credential would answer
// every connection's authorization. Neither key is quoted: seedField has refused a seed in either,
// and a public key is checked by its shape alone. Each refusal is a core.InputError naming
// callout, so a component whose input carries the callout under another name can name that input.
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

// validateCallout refuses the callout (AuthCallout.validate) and, with PrivateProjects, every
// authorization that could admit a client past the auth service (R12 of dispatch://INFRA-3862): no
// callout; a noAuthUser, whom a client presenting no credential becomes; a service user granted
// more than the auth service's grant (serviceGrantRefusal), which nats-server admits by its seed
// alone and so would be a client past the service; and any user but the service's, each a static
// client user whose seed a client stores or could store, a pending one included. Each refusal
// names the field, and a user by its label (its index, or its input) and name; each of
// PrivateProjects' is a core.InputError naming privateProjects.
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
	service, _ := a.user(a.Callout.ServiceUser) // AuthCallout.validate has checked it names a keyed user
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

// serviceGrantRefusal names the first allow entry of the service user's rules that reaches past
// the auth service's grant: a publish entry not under $SYS._INBOX., or a subscribe entry, its queue
// group aside, other than $SYS.REQ.USER.AUTH. A deny only narrows a grant, so none is read. The
// entries are subject patterns (User.validate), whose tokens hold no '.', so an entry beginning
// $SYS._INBOX. matches only subjects under it.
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

// calloutParts are the callout's lines of Render's text, both "" without a callout: block, the
// auth_callout block inside the authorization block, after its users, and tail, the ping lines
// and, beside PrivateProjects, the server tag's lines, which end the text, or with a layout step
// the step's tag lines (stepTagLines). Render and CalloutLines both write them from here, so a line
// one writes the other holds. Validate refuses PrivateProjects without a callout, so no other text
// carries the tag; Render refuses a layout step without one.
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

// block is the callout's lines of the authorization block, which follow its users: auth_callout
// naming the issuer, with a layout step the account its users and the auth service's sit in
// (natslayout.ClientsAccount, every step's callout account), the key of every keyed user of users
// in their order, and the xkey. It writes no authorization timeout (see the budget above).
// auth_users is derived from users and never given: in config mode nats-server sends a keyed user
// it does not list to the callout, even one whose nkey signature was valid (v2.15.4
// server/auth.go:763-786), so a static user left out of it would be sent to the auth service,
// which knows no such client.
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
