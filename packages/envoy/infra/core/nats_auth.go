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
	Name       string `json:"name"`
	NKey       string `json:"nkey"`
	Publish    *Rules `json:"publish"`
	Subscribe  *Rules `json:"subscribe"`
	HasSeed    bool   `json:"hasSeed"`
	ClickHouse bool   `json:"clickHouse"`
	Label      string `json:"-"`
}

func (u User) label(i int) string {
	if u.Label != "" {
		return u.Label
	}
	return fmt.Sprintf("users[%d]", i)
}

// Rules are one direction's permissions. Each entry is a subject pattern; a subscribe entry may
// instead be "<subject> <queue>", which scopes it to that queue group.
type Rules struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

// Authorization is a NATS server's static nkey authorization, and the callout that admits every
// other client when it has one.
type Authorization struct {
	Users              []User       `json:"users"`
	NoAuthUser         string       `json:"noAuthUser"`
	StaticUsersTCPOnly bool         `json:"-"`
	Callout            *AuthCallout `json:"callout"`
	PrivateProjects    bool         `json:"privateProjects"`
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
	u.Publish, u.Subscribe = &grant.Publish, &grant.Subscribe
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
			{"permissions", Object{{"publish", u.Publish.object()}, {"subscribe", u.Subscribe.object()}}},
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
		fallback, _ := a.user(a.NoAuthUser)
		b.WriteString("# " + a.NoAuthUser + ": a client presenting no credential becomes this user\n")
		b.WriteString("no_auth_user: " + PyJSON(fallback.NKey, PyJSONOptions{EnsureASCII: true}) + "\n")
	}
	b.WriteString(tail)
	return b.String()
}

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
