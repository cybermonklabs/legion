package writerhold

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natslevel"
)

// check is the precondition on the render (step 1's: no static envoy-move user, and the render
// itself): for each server's parse, the render is $G alone, with
// auth_callout and the auth service's own user, so the hold's callout is the one door. It refuses,
// naming each finding: an accounts block or an account source outside $G (an operator or a
// resolver), a subject mapping, an import or an export, a gateway block, a leafnodes block, a
// cluster block without route authorization, no auth_callout or more than one authorization
// block, the static envoy-move user, any other static user or credential beside the auth service's
// own (the one user auth_callout's auth_users lists beside the name of the hub's login level, which
// admits no client), a login level that is not as core renders it, an auth service user granted more
// than subscribe $SYS.REQ.USER.AUTH and publish under $SYS._INBOX. (core.serviceGrantRefusal's rule),
// and declared servers whose renders name different auth service users. Once nothing is found it
// sets r.AuthUser to the one auth service user every server's render names.
func (r *Render) check() error {
	var findings []string
	seen := map[string]bool{}
	// services is each declared server's auth service user, in r.Servers' order.
	var services []string
	for _, pod := range r.Servers {
		found, service := renderFindings(r.parsed[pod], r.Files)
		for _, f := range found {
			if !seen[f] {
				seen[f] = true
				findings = append(findings, f)
			}
		}
		services = append(services, service)
	}
	if len(findings) == 0 {
		// Each server's render passed with one auth service user. A variable of the pod spec can
		// make it differ between servers, and then no one value is the auth service's.
		distinct := slices.Compact(slices.Sorted(slices.Values(services)))
		if len(distinct) == 1 {
			r.AuthUser = distinct[0]
			return nil
		}
		findings = append(findings, "the declared servers' renders name different auth service users: "+strings.Join(distinct, ", "))
	}
	return refusef(StepPreflight, "the render %s/%s: %s", r.Namespace, r.ConfigMapName, strings.Join(findings, "; "))
}

// The top-level keys nats-server reads as accounts from outside the configuration: operator mode's
// JWT accounts and their resolvers (server/opts.go processConfigFileLine, v2.15.1).
var accountSourceKeys = []string{
	"operator", "operators", "roots", "root", "root_operators", "root_operator",
	"resolver", "account_resolver", "accounts_resolver", "resolver_preload", "trusted", "trusted_keys",
}

const accountsKey = "accounts"

func accountKeys(m map[string]any) []string {
	return keysOf(m, append([]string{accountsKey}, accountSourceKeys...)...)
}

// renderFindings is every finding of check in one parse m, keys matched without case as
// nats-server matches them (strings.ToLower in each parse function of server/opts.go), and the auth
// service user that parse's one authorization block names ("" with a finding).
func renderFindings(m map[string]any, files map[string]string) ([]string, string) {
	var f []string
	for _, k := range keysOf(m, accountsKey) {
		f = append(f, accountFindings(k, m[k], files)...)
	}
	for _, k := range keysOf(m, "mappings", "maps") {
		f = append(f, fmt.Sprintf("a subject mapping block (%s: %s)", k, describeKeys(m[k])))
	}
	for _, k := range keysOf(m, accountSourceKeys...) {
		f = append(f, fmt.Sprintf("an account source outside $G (%s)", k))
	}
	for _, k := range keysOf(m, "gateway") {
		f = append(f, fmt.Sprintf("a gateway block (%s)", k))
	}
	for _, k := range keysOf(m, "leaf", "leafnodes") {
		f = append(f, fmt.Sprintf("a leafnodes block (%s)", k))
	}
	for _, k := range keysOf(m, "cluster") {
		if !routeAuthorized(m[k]) {
			f = append(f, fmt.Sprintf("a cluster block without route authorization (%s.authorization with a user and a password)", k))
		}
	}
	for _, k := range keysOf(m, "websocket", "ws", "mqtt") {
		f = append(f, listenerFindings(k, m[k])...)
	}
	for _, k := range keysOf(m, "no_auth_user") {
		f = append(f, fmt.Sprintf("no_auth_user %v: a client presenting no credential becomes a static user", m[k]))
	}
	auth := keysOf(m, "authorization")
	switch len(auth) {
	case 0:
		f = append(f, "no authorization block, so no auth_callout")
	case 1:
	default:
		// nats-server applies each in its map's order, so which one is in force is not known.
		f = append(f, fmt.Sprintf("more than one authorization block (%s)", strings.Join(auth, ", ")))
	}
	var service string
	for _, k := range auth {
		found, s := authorizationFindings(k, m, files)
		f = append(f, found...)
		service = s
	}
	return f, service
}

// keysOf are the keys of v, when it is a block, that equal one of names without case, sorted.
func keysOf(v any, names ...string) []string {
	m, _ := v.(map[string]any)
	var out []string
	for k := range m {
		if slices.Contains(names, strings.ToLower(k)) {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// value is the first of v's keys equal to one of names without case.
func value(v any, names ...string) (any, bool) {
	keys := keysOf(v, names...)
	if len(keys) == 0 {
		return nil, false
	}
	return v.(map[string]any)[keys[0]], true
}

func describeKeys(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return fmt.Sprintf("%v", v)
	}
	return strings.Join(sortedKeys(m), ", ")
}

// accountFindings names an accounts block, each account, and what each account declares that
// moves a subject or admits a client: its imports, its exports, its mappings and its users.
func accountFindings(key string, v any, files map[string]string) []string {
	var names []string
	accounts := map[string]any{}
	switch x := v.(type) {
	case map[string]any:
		names, accounts = sortedKeys(x), x
	case []any:
		for _, a := range x {
			names = append(names, fmt.Sprintf("%v", a))
		}
	}
	f := []string{fmt.Sprintf("an accounts block (%s: %s)", key, strings.Join(names, ", "))}
	for _, name := range sortedKeys(accounts) {
		account := accounts[name]
		for _, k := range keysOf(account, "imports") {
			f = append(f, fmt.Sprintf("account %s's imports (%s)", name, k))
		}
		for _, k := range keysOf(account, "exports") {
			f = append(f, fmt.Sprintf("account %s's exports (%s)", name, k))
		}
		for _, k := range keysOf(account, "mappings", "maps") {
			f = append(f, fmt.Sprintf("account %s's subject mappings (%s: %s)", name, k, describeKeys(account.(map[string]any)[k])))
		}
		for _, k := range keysOf(account, "users") {
			for _, u := range staticUsers(account.(map[string]any)[k], files) {
				f = append(f, fmt.Sprintf("static user %s in account %s", u.label, name))
			}
		}
	}
	return f
}

// routeAuthorized reports whether a cluster block authorizes its routes: an authorization block
// with a user and a password (nats-server's parseCluster takes no token and no users there).
func routeAuthorized(v any) bool {
	auth, ok := value(v, "authorization")
	if !ok {
		return false
	}
	user, _ := value(auth, "user", "username")
	pass, _ := value(auth, "pass", "password")
	return nonEmptyString(user) && nonEmptyString(pass)
}

func nonEmptyString(v any) bool {
	s, ok := v.(string)
	return ok && s != ""
}

// listenerFindings names a websocket or MQTT listener's own credential: its authorization's user
// or token, which admits a client past the callout, and its no_auth_user.
func listenerFindings(key string, v any) []string {
	var f []string
	for _, a := range keysOf(v, "authorization", "authentication") {
		auth := v.(map[string]any)[a]
		for _, k := range keysOf(auth, "user", "username", "token", "users") {
			f = append(f, fmt.Sprintf("a static credential in %s.%s (%s)", key, a, k))
		}
	}
	for _, k := range keysOf(v, "no_auth_user") {
		f = append(f, fmt.Sprintf("%s.%s %v: a client presenting no credential becomes a static user", key, k, v.(map[string]any)[k]))
	}
	return f
}

// staticUser is one entry of a users list: its nkey or its username, how a finding names it, and
// its permissions when it has its own.
type staticUser struct {
	nkey, username, label string
	permissions           any
	hasPermissions        bool
}

// staticUsers are the entries of a users list, each named by its username, or else by the comment
// line core.Authorization's render writes before it (Authorization.render, infra/core/nats_auth.go),
// or else by its nkey.
func staticUsers(v any, files map[string]string) []staticUser {
	list, _ := v.([]any)
	var out []staticUser
	for i, e := range list {
		u := staticUser{label: fmt.Sprintf("users[%d]", i)}
		if n, ok := value(e, "nkey"); ok {
			u.nkey, _ = n.(string)
		}
		if n, ok := value(e, "user", "username"); ok {
			u.username, _ = n.(string)
		}
		u.permissions, u.hasPermissions = value(e, "permission", "permissions", "authorization")
		switch {
		case u.username != "":
			u.label = u.username
		case u.nkey != "":
			u.label = u.nkey
			if name := commentName(files, u.nkey); name != "" {
				u.label = name + " (" + u.nkey + ")"
			}
		}
		out = append(out, u)
	}
	return out
}

// commentName is the comment on the line before the line that holds key in one of files, which is
// where core.Authorization's render names each keyed user, or "" when there is none.
func commentName(files map[string]string, key string) string {
	for _, name := range sortedKeys(files) {
		lines := strings.Split(files[name], "\n")
		for i, line := range lines {
			if i > 0 && strings.Contains(line, key) {
				if comment, ok := strings.CutPrefix(strings.TrimSpace(lines[i-1]), "#"); ok {
					return strings.TrimSpace(comment)
				}
			}
		}
	}
	return ""
}

// moveUser is the deployment's static move user, which its own hub program renders (no program of
// this repository does): it holds $JS.API.STREAM.UPDATE.* and $JS.API.STREAM.DELETE.* and connects
// past the callout; the callout cutover removes it.
const moveUser = "envoy-move"

func withoutLevel(authUsers []string, parsed map[string]any) ([]string, bool, error) {
	marked := slices.ContainsFunc(authUsers, func(name string) bool { return strings.HasPrefix(name, natslevel.MetadataKey) })
	keys := keysOf(parsed, "authorization", "server_metadata")
	for _, key := range keys {
		_, reported := value(parsed[key], natslevel.MetadataKey)
		marked = marked || reported
	}
	if !marked {
		return authUsers, false, nil
	}
	effective := make(map[string]any, len(keys))
	for _, key := range keys {
		effective[key] = parsed[key]
	}
	var text bytes.Buffer
	encoder := json.NewEncoder(&text)
	// nats-server's configuration has no \u escape, which Go's JSON writes for the > of a subject.
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(effective); err != nil {
		return authUsers, false, err
	}
	level, set, err := core.LoginLevelOf(text.Bytes())
	if err == nil && level > 0 && !natslevel.Has(level) {
		err = fmt.Errorf("this release has no record of login level %d", level)
	}
	if err != nil || !set {
		return authUsers, false, err
	}
	return authUsers[:len(authUsers)-1], true, nil
}

func unnumberedRequestEntry(entry string) bool {
	if !core.CalloutRequestEntry(entry) {
		return false
	}
	fields := strings.Fields(entry)
	level, _ := natslevel.ParseQueue(fields[len(fields)-1])
	return level == 0
}

// authorizationFindings names, in the top-level authorization block key: no auth_callout, a
// callout that places clients outside $G, a single user or a token, every static user but the
// auth service's own, and an auth service grant wider than the callout's. It returns too the auth
// service's user, the one entry auth_callout's auth_users lists beside the login level's name, once it
// names a user of the block, and "" otherwise.
func authorizationFindings(key string, parsed map[string]any, files map[string]string) ([]string, string) {
	var f []string
	v := parsed[key]
	if _, ok := v.(map[string]any); !ok {
		return []string{fmt.Sprintf("%s is not a block, so no auth_callout", key)}, ""
	}
	for _, k := range keysOf(v, "user", "username") {
		f = append(f, fmt.Sprintf("a static user %v in %s.%s", v.(map[string]any)[k], key, k))
	}
	for _, k := range keysOf(v, "token") {
		f = append(f, fmt.Sprintf("a static token in %s.%s", key, k))
	}
	callout, ok := value(v, "auth_callout", "auth_hook")
	var authUsers []string
	leveled := false
	if !ok {
		f = append(f, fmt.Sprintf("no auth_callout in %s", key))
	} else {
		if account, ok := value(callout, "account", "acc"); ok && account != "$G" {
			f = append(f, fmt.Sprintf("auth_callout places its clients in account %v, not $G", account))
		}
		if allowed, ok := value(callout, "allowed_accounts"); ok {
			if list, _ := allowed.([]any); len(list) > 0 {
				f = append(f, fmt.Sprintf("auth_callout's allowed_accounts %v, accounts beside $G", list))
			}
		}
		listed, _ := value(callout, "auth_users", "users")
		for _, u := range asList(listed) {
			authUsers = append(authUsers, fmt.Sprintf("%v", u))
		}
		var err error
		if authUsers, leveled, err = withoutLevel(authUsers, parsed); err != nil {
			f = append(f, "a login level the hold cannot read: "+err.Error())
		}
	}
	listed, _ := value(v, "users")
	users := staticUsers(listed, files)
	service := -1
	if len(authUsers) == 1 {
		for i, u := range users {
			if (u.nkey != "" && u.nkey == authUsers[0]) || (u.username != "" && u.username == authUsers[0]) {
				service = i
			}
		}
		if service < 0 {
			f = append(f, fmt.Sprintf("auth_callout's auth_users names %s, which is no user of %s", authUsers[0], key))
		}
	} else if ok {
		var labels []string
		for _, a := range authUsers {
			label := a
			if name := commentName(files, a); name != "" {
				label = name + " (" + a + ")"
			}
			labels = append(labels, label)
		}
		f = append(f, fmt.Sprintf("auth_callout's auth_users lists %d users (%s), where the auth service's own is the one static user", len(authUsers), strings.Join(labels, ", ")))
	}
	defaults, hasDefaults := value(v, "default_permission", "default_permissions", "permissions")
	for i, u := range users {
		switch {
		case i == service:
			perms, has := u.permissions, u.hasPermissions
			if !has {
				perms, has = defaults, hasDefaults
			}
			f = append(f, serviceGrantFindings(u.label, perms, has, leveled)...)
		case strings.HasPrefix(u.label, moveUser+" (") || u.label == moveUser:
			f = append(f, fmt.Sprintf("the static %s user, which connects past the callout", u.label))
		default:
			f = append(f, fmt.Sprintf("static user %s beside the auth service's own", u.label))
		}
	}
	if service < 0 {
		return f, ""
	}
	return f, authUsers[0]
}

// asList is v as a list: a list, or one value standing alone as nats-server's permission parse
// takes it (parsePermSubjects).
func asList(v any) []any {
	switch x := v.(type) {
	case nil:
		return nil
	case []any:
		return x
	default:
		return []any{x}
	}
}

// serviceGrantFindings names each way the auth service's user, label, is granted more than the
// callout needs: nats-server reads no permissions, or a direction with no allow list, as everything
// (server/client.go setPermissions), allow_responses lets it answer any request it receives, and an
// allow entry must be under $SYS._INBOX. to publish, or $SYS.REQ.USER.AUTH to subscribe, with any
// queue group but a numbered login level's, which leveled alone admits. A deny only narrows a grant,
// so none is read.
func serviceGrantFindings(label string, perms any, has, leveled bool) []string {
	if !has {
		return []string{fmt.Sprintf("the auth service's user %s has no permissions, so it may publish and subscribe to every subject", label)}
	}
	m, ok := perms.(map[string]any)
	if !ok {
		return []string{fmt.Sprintf("the auth service's user %s has permissions that are not a block", label)}
	}
	var f []string
	publish := keysOf(m, "pub", "publish", "import")
	subscribe := keysOf(m, "sub", "subscribe", "export")
	responses := keysOf(m, "publish_allow_responses", "allow_responses")
	for _, k := range responses {
		f = append(f, fmt.Sprintf("the auth service's user %s is granted %s", label, k))
	}
	for _, k := range sortedKeys(m) {
		if !slices.Contains(publish, k) && !slices.Contains(subscribe, k) && !slices.Contains(responses, k) {
			f = append(f, fmt.Sprintf("the auth service's user %s has a permission %s the hold does not read", label, k))
		}
	}
	if len(publish) == 0 {
		f = append(f, fmt.Sprintf("the auth service's user %s may publish to every subject", label))
	}
	if len(subscribe) == 0 {
		f = append(f, fmt.Sprintf("the auth service's user %s may subscribe to every subject", label))
	}
	for _, k := range publish {
		f = append(f, directionFindings(label, k, m[k], core.CalloutReplyEntry)...)
	}
	request := core.CalloutRequestEntry
	if !leveled {
		request = unnumberedRequestEntry
	}
	for _, k := range subscribe {
		f = append(f, directionFindings(label, k, m[k], request)...)
	}
	return f
}

// directionFindings names each allow entry of one direction's rules that fits is not, and an
// allow list that is empty or absent, which nats-server reads as every subject.
func directionFindings(label, key string, v any, fits func(string) bool) []string {
	allow := v
	if m, ok := v.(map[string]any); ok {
		allow, _ = value(m, "allow")
	}
	entries := asList(allow)
	if len(entries) == 0 {
		return []string{fmt.Sprintf("the auth service's user %s has no %s allow list, so it may %s every subject not denied", label, key, key)}
	}
	var f []string
	for _, e := range entries {
		if s, ok := e.(string); !ok || !fits(s) {
			f = append(f, fmt.Sprintf("the auth service's user %s is granted %s %v, beyond the callout's subscribe %s and publish under %s", label, key, e, core.CalloutRequestSubject, core.CalloutReplyPrefix))
		}
	}
	return f
}
