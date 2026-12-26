package core

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/bus"
)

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

type Rules struct {
	Allow []string `json:"allow"`
	Deny  []string `json:"deny"`
}

type Authorization struct {
	Users              []User       `json:"users"`
	NoAuthUser         string       `json:"noAuthUser"`
	StaticUsersTCPOnly bool         `json:"-"`
	Callout            *AuthCallout `json:"callout"`
	PrivateProjects    bool         `json:"privateProjects"`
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

// ServerConfig is the whole configuration of a hub of one server that the auth callout admits to: the authorization
// Render writes, then JetStream's sync_interval set to always, since that one server holds the only copy of each store
// and a write it acknowledged must survive a power loss; and, with PrivateProjects, monitoring on loopback alone.
func (a Authorization) ServerConfig(header []string) (string, error) {
	granted, err := a.validated()
	if err != nil {
		return "", InputErrorf("authorization", "authorization: %w", err)
	}
	if err := checkHeader(header); err != nil {
		return "", InputErrorf("configHeader", "configHeader: %w", err)
	}
	return granted.serverConfig(header), nil
}

func (a Authorization) serverConfig(header []string) string {
	config := a.render(header) + jetStreamLines
	if a.PrivateProjects {
		config += privateMonitorLines
	}
	return config
}

// HubFileStoreLimit is the file store limit of a hub of one server, which nats-server takes as given: above the
// reservation of every store the topology declares, whole, so that no create of one is refused for the limit that
// nats-server would otherwise set from the free disk.
const HubFileStoreLimit int64 = 2 << 40

var jetStreamLines = "# one server holds the only copy of each store: a write is on disk before the server acknowledges it\n" +
	"jetstream {\n  sync_interval: always\n  max_file_store: " + strconv.FormatInt(HubFileStoreLimit, 10) + "\n}\n"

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
	config := granted.serverConfig(configHeader)
	command := append([]string{"nats-server", "--config", configPath}, serverArgs...)
	return "set -eu; printf '%s' " + ShellQuote(config) + " > " + ShellQuote(configPath) + "; exec " + ShellJoin(command), nil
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
