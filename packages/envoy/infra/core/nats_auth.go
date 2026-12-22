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
)

// User is one nkey user of a NATS server's authorization block. Its JSON keys, and Rules' and
// Authorization's, are the names the aws:Authorization input spells its fields with.
type User struct {
	Name      string `json:"name"`      // ^[a-z0-9](?:[a-z0-9-]{0,46}[a-z0-9])?$
	NKey      string `json:"nkey"`      // nkey user public key; "" for a pending user, which is never rendered
	Publish   *Rules `json:"publish"`   // required with NKey unless ClickHouse, refused without
	Subscribe *Rules `json:"subscribe"` // required with NKey unless ClickHouse, refused without
	HasSeed   bool   `json:"hasSeed"`   // the consumer stores a seed for this user
	// ClickHouse makes the user the event store's reader, whose rules are ClickHousePermissions, so
	// publish and subscribe are refused beside it.
	ClickHouse bool `json:"clickHouse"`
	// Label, when set, is how a refusal names the user in place of users[<index>]: the input it
	// came from, for a user a component adds itself. It is never rendered.
	Label string `json:"-"`
}

// label is how a refusal names the user at index i of an authorization's users.
func (u User) label(i int) string {
	if u.Label != "" {
		return u.Label
	}
	return fmt.Sprintf("users[%d]", i)
}

// Rules are one direction's permissions. Each entry is a subject pattern; a subscribe entry may
// instead be "<subject> <queue>", which scopes it to that queue group.
type Rules struct {
	Allow []string `json:"allow"` // must name an entry: nats-server reads an empty subscribe allow as "everything"
	Deny  []string `json:"deny"`
}

// Authorization is a NATS server's static nkey authorization, and the callout that admits every
// other client when it has one.
type Authorization struct {
	Users      []User `json:"users"`
	NoAuthUser string `json:"noAuthUser"` // "" for none; else the Name of a keyed user without a seed
	// StaticUsersTCPOnly keeps every configured nkey user off the WebSocket listener.
	StaticUsersTCPOnly bool `json:"-"`
	// Callout is nil for a server with no auth service, which renders exactly today's text.
	Callout *AuthCallout `json:"callout"`
	// PrivateProjects says the deployment may make a project private (R12 of
	// dispatch://INFRA-3862): it needs Callout and no user but the auth service's.
	PrivateProjects bool `json:"privateProjects"`
	// StreamsOperatorMade is the hub component's streamsOperatorMade input (gcp:ClusteredNatsHub's):
	// every program beside the hub reads its streams and makes none (bus.StreamsOperatorMadeEnvVar),
	// so beside a callout every static user but the auth service's renders without a stream create,
	// update, delete or restore (renderedPublish). False renders every user exactly as given, callout
	// or not. It is never read from JSON: no input of `envoy-infra render nats-start-script`, or of
	// aws:NatsService's authorization it mirrors, carries it.
	StreamsOperatorMade bool `json:"-"`
}

var userName = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,46}[a-z0-9])?$`)

// Validate refuses an authorization nats-server would read otherwise than its fields say, and one
// that could admit a client past the auth service while a project is private (validateCallout).
// Every refusal names the field, and a user by its index and name.
//
// First it refuses a user's name, a rule entry (allow or deny, publish or subscribe, a queue group
// included), noAuthUser or a callout's issuer, xkey or serviceUser that holds an nkey seed
// (bus.HoldsSeed), naming its path and never the value, since a refusal quotes each and the
// rendered block writes them (seedField). The nkey field needs no such check: one that is not a
// user public key is refused without being quoted.
//
// A pending user (no NKey) stands for a seed the consumer stores before the server knows its key:
// it must have HasSeed, since without one it stands for nothing, and it is never rendered, so rules
// on it are refused. An authorization whose users are all pending, or that has none, is refused too:
// nats-server reads an authorization block with no users as no authentication at all
// (server/auth.go configureAuthorization).
//
// A clickHouse user is refused without an nkey, and with publish or subscribe beside it, each as a
// core.InputError naming that field of the user (User.granted). Every check after that reads its
// rules as ClickHousePermissions', the callout's included.
func (a Authorization) Validate() error {
	_, err := a.validated()
	return err
}

// validated is Validate's check, and returns the authorization as Render and StartScript render
// it: each clickHouse user holding ClickHousePermissions' rules. Only here is the grant filled in
// (User.granted), so the user's own checks, the callout's and the rendered block read one set.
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
	if err := a.validateFallback(); err != nil {
		return Authorization{}, err
	}
	if err := a.validateCallout(); err != nil {
		return Authorization{}, err
	}
	return a, nil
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
	case u.HasSeed:
		return fmt.Errorf("noAuthUser %q names a user with a seed (hasSeed); it is the identity of a client presenting no credential, which no seed authenticates", a.NoAuthUser)
	}
	return nil
}

// user returns the user named name: the first, since Validate refuses a name given twice.
func (a Authorization) user(name string) (User, bool) {
	for _, u := range a.Users {
		if u.Name == name {
			return u, true
		}
	}
	return User{}, false
}

// seedField names, by its path, the first name, rule entry, noAuthUser or callout field that holds
// an nkey user seed, or returns "". Every name is checked before any entry, so an entry's path
// quotes its user's name only once that name is known to hold none.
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
	if a.Callout != nil {
		return a.Callout.seedField()
	}
	return ""
}

// granted returns the user with the rules it is checked and rendered with: a clickHouse user's are
// ClickHousePermissions', any other user's its own. It refuses a clickHouse user without an nkey,
// whom the block never renders, so the grant would stand for nothing, and one with publish or
// subscribe, which the grant would set aside: each a core.InputError naming that field under
// label, the user's label, whose message names the user as Validate's other refusals do.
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
	u.Publish, u.Subscribe = &grant.Publish, &grant.Subscribe
	return u, nil
}

// validate refuses one user, as granted returns it, naming the field: a name the pattern refuses;
// for a pending user, no seed or a rule set; for a keyed user, a key that is not a user public key,
// a direction without rules, or rules nats-server would read otherwise than they say.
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

// validate refuses rules nats-server would read otherwise than they say: an empty allow list,
// which it never reads as "nothing" (an empty subscribe allow sets no restriction at all,
// server/client.go setPermissions); an entry that is neither a subject pattern nor
// "<subject> <queue>"; a queue-scoped entry outside subscribe, the one direction queue groups
// scope; and a queue-scoped subscribe deny, which nats-server before 2.15 enforces more loosely
// than it reads. Beside a plain deny it re-allows every other queue group, and alone it misses a
// wildcard subscription that covers its subject (v2.10.29 server/client.go:3044-3051, the deny
// filter at :1199-1203; v2.15.1 fixes both at :3454 and :1398-1402).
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

// isSubjectPattern reports whether s is a NATS subject or wildcard pattern: dot-separated non-empty
// tokens, * and > only as whole tokens, > only last, and no whitespace (unicode.IsSpace), control
// character (Cc) or surrogate. Whitespace matters beyond appearance: nats-server splits a
// permission entry on every Unicode space (server/opts.go checkPermSubjectArray, strings.Fields),
// so "a\u00a0q" would be enforced as subject a in queue group q. A surrogate has no UTF-8
// encoding, so Go reads one as invalid UTF-8.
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

// Render returns the authorization block nats-server reads: the header lines, each as
// "# <line>", then the block. Each keyed user is a comment naming it and one JSON object (keys
// sorted, non-ASCII raw: nats-server's config strings take no \u escape), a clickHouse user's
// holding ClickHousePermissions' rules; a pending user is not rendered. With a callout, its
// auth_callout block follows the users inside the block, and the top-level ping lines, then beside
// PrivateProjects the server tag's lines, end the text, all from calloutParts; without one the
// text is exactly what it was before callouts existed. no_auth_user is a top-level option, so it
// follows the block, naming the fallback user's key. The text ends with one newline.
func (a Authorization) Render(header []string) (string, error) {
	granted, err := a.validated()
	if err != nil {
		return "", err
	}
	if err := checkHeader(header); err != nil {
		return "", err
	}
	return granted.render(header), nil
}

// checkHeader refuses a header line holding an nkey seed (bus.HoldsSeed), which the rendered text
// would carry, and a line holding a line break. nats-server's config lexer ends a comment at \n or
// \r (conf/lex.go isNL), so a line holding either would carry the rest of it out of the comment and
// into the configuration.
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

// render is Render's text, for an authorization validated returns, each clickHouse user holding its
// grant, and a header checkHeader accepts.
func (a Authorization) render(header []string) string {
	var b strings.Builder
	for _, line := range header {
		b.WriteString("# " + line + "\n")
	}
	b.WriteString("authorization {\n  users: [\n")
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
		b.WriteString("    # " + u.Name + "\n")
		b.WriteString("    " + PyJSON(user, PyJSONOptions{SortKeys: true}) + "\n")
	}
	block, tail := a.calloutParts()
	b.WriteString("  ]\n" + block + "}\n")
	if a.NoAuthUser != "" {
		fallback, _ := a.user(a.NoAuthUser) // Validate has checked it names a keyed user
		b.WriteString("# " + a.NoAuthUser + ": a client presenting no credential becomes this user\n")
		b.WriteString("no_auth_user: " + PyJSON(fallback.NKey, PyJSONOptions{EnsureASCII: true}) + "\n")
	}
	b.WriteString(tail)
	return b.String()
}

// object is the rules as the block writes them: deny only when it names an entry.
func (r *Rules) object() Object {
	object := Object{{"allow", r.Allow}}
	if len(r.Deny) > 0 {
		object = append(object, Field{"deny", r.Deny})
	}
	return object
}

// StartScript returns the `sh -c` script that writes Render's text to configPath and execs
// nats-server with --config configPath and serverArgs. With PrivateProjects the written text ends
// with privateMonitorLines, which bind nats-server's monitoring to loopback. It refuses a config
// path or a server argument that holds an nkey seed (bus.HoldsSeed), which the script would carry,
// naming it and never the value, and a server argument that would set aside the rendered
// authorization (authorizationFlags). Each refusal is an InputError naming its input as a
// component's schema does: authorization (Validate's refusal, run once here), configPath,
// serverArgs and configHeader, checked in that order, so a caller passes a refusal on as it is.
func (a Authorization) StartScript(configHeader, serverArgs []string, configPath string) (string, error) {
	granted, err := a.validated()
	if err != nil {
		return "", InputErrorf("authorization", "authorization: %w", err)
	}
	if configPath == "" {
		return "", InputErrorf("configPath", "configPath is required with authorization: the start script writes the configuration there")
	}
	if bus.HoldsSeed(configPath) {
		return "", InputErrorf("configPath", "%w", SeedRefusal("configPath"))
	}
	for i, arg := range serverArgs {
		if bus.HoldsSeed(arg) {
			return "", InputErrorf("serverArgs", "%w", SeedRefusal(fmt.Sprintf("serverArgs[%d]", i)))
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(arg, "-"), "-"), "=")
		if why, ok := authorizationFlags[name]; ok && strings.HasPrefix(arg, "-") {
			// The value is not quoted: after -pass or -auth it is a credential.
			return "", InputErrorf("serverArgs", "serverArgs[%d] sets nats-server's -%s, which %s", i, name, why)
		}
	}
	if err := checkHeader(configHeader); err != nil {
		return "", InputErrorf("configHeader", "configHeader: %w", err)
	}
	config := granted.render(configHeader)
	if a.PrivateProjects {
		config += privateMonitorLines
	}
	command := append([]string{"nats-server", "--config", configPath}, serverArgs...)
	return "set -eu; printf '%s' " + ShellQuote(config) + " > " + ShellQuote(configPath) + "; exec " + ShellJoin(command), nil
}

// PrivateMonitorHost is the address a start script binds nats-server's monitoring to beside
// private projects (privateMonitorLines), and so the address a health check in the task reads it on:
// localhost would not do, since busybox wget on the hub's image takes ::1 for it whenever the
// loopback has IPv6, and nothing listens there.
const PrivateMonitorHost = "127.0.0.1"

// privateMonitorLines end a start script's configuration beside private projects. nats-server's
// monitoring answers /connz, /subsz and /jsz with no authentication, and they name every client's
// subjects, connections and consumers, a private project's among them. The `http` key sets the
// monitoring host (nats-server v2.15.1 server/opts.go:1278-1286), which no flag sets: a server
// argument's -m or --http_port replaces only the port (opts.go:5987-5989), and without the key the
// host is the client host, every address by default (opts.go:6068-6070). So the listener binds
// PrivateMonitorHost (server.go:3150, :3163), where aws:NatsService's container health check reads
// /healthz beside private projects (aws/rendering NatsLaunch), and no peer of the task reaches it,
// whatever its security group admits. Port 0 opens no listener of its own (server.go:3060, :4443):
// monitoring runs only where serverArgs open it, as before. The hubs render no such line: their
// servers' monitoring answers health checks from outside the server, which their own rules bound
// (gcp:ClusteredNatsHub refuses monitorNamespaces beside privateProjects; gcp:NatsHub admits only
// Google Cloud's health-check ranges).
const privateMonitorLines = "# private projects: monitoring answers on loopback alone, so no peer of the task reads /connz, /subsz or /jsz\n" +
	"http: \"" + PrivateMonitorHost + ":0\"\n"

// authorizationFlags are the nats-server flags a server argument must not set, with what each does
// to the rendered authorization. nats-server parses its arguments with Go's flag package, so each
// takes one dash or two (nats-server v2.10.29 server/opts.go:5343-5345, :5350-5351, :5368-5370).
// The rendered block has no cluster authorization, so a route opened or solicited by a flag is
// unauthenticated, and a server routed to it sees every message its users publish.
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
