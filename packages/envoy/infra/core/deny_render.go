package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/sjawhar/envoy/natslayout"
)

// The pod-template annotations a component that reloads its servers takes from a render
// (PodTemplateAnnotations), each changing the template, and so rolling the pods, when a change of
// the render is one nats-server will not take by a reload, or one that a reload does not prove
// each server took: the fallback user's key (nats-server refuses a reload that changes
// no_auth_user), the callout lines' digest (it refuses a reload that changes its callout,
// CalloutLines, whose lines hold the step's tag), the deny digest (DenyRenderDigestOf), since a
// reload proves neither that each server took a new deny nor that each callout connection took a
// new grant, and the held render's annotation, which only the held render (Authorization.Held)
// carries, since a reload proves neither that each server took the held grants nor that it gave
// them back.
const (
	NoAuthUserAnnotation  = "envoy-infra.sjawhar.dev/no-auth-user"
	AuthCalloutAnnotation = "envoy-infra.sjawhar.dev/auth-callout"
	DenyRenderAnnotation  = "envoy-infra.sjawhar.dev/deny-render"
	HeldRenderAnnotation  = "envoy-infra.sjawhar.dev/held-render"
)

// HeldRenderMarker is the comment line only the held render writes, which replaces the grants of
// the static writers with no stop path while a hold stands. The held render's pod template carries
// HeldRenderAnnotation, so entering the held render and leaving it each roll the pods, also where
// the held grants change no deny.
const HeldRenderMarker = "# envoy-infra held render: each static writer holds its held grant until the release render"

// ConfUser is one user of an auth.conf as nats-server reads it: the account whose users list holds
// it, "" for the top-level authorization block, the name the comment line before it gives it (else
// its user, else its nkey), its nkey, "" for a user with none, and its publish and subscribe
// permissions, each nil when absent. The deny digest and the reads do not read NKey; the snapshot
// comparison finds by it the input each entry was rendered from.
type ConfUser struct {
	Account, Name, NKey string
	Publish, Subscribe  *Rules
}

// ConfUsers reads every user of authConf with nats-server's configuration parser: the users of
// authorization.users, then those of each accounts.<name>.users, the accounts in sorted order and
// each list's users in the text's order. Each permission is normalized from the three forms
// nats-server takes, a subject, a list of subjects, or a map of allow and deny, each of those a
// subject or a list; an absent permission is nil. It is an error for a block to hold one setting
// under two of the names that nats-server reads it by, such as sub and SUBSCRIBE: nats-server walks
// a Go map and keeps either. The deny digest, the reads and the snapshot comparison take their users
// from it alone.
func ConfUsers(authConf []byte) ([]ConfUser, error) {
	parsed, err := conf.ParseWithChecks(string(authConf))
	if err != nil {
		return nil, fmt.Errorf("auth.conf: %w", err)
	}
	return confUsers(parsed, strings.Split(string(authConf), "\n"))
}

// confUsers is ConfUsers over the parsed text and its lines.
func confUsers(parsed map[string]any, lines []string) ([]ConfUser, error) {
	if err := confNamedOnce(parsed, "its top level", "authorization", "accounts"); err != nil {
		return nil, err
	}
	users, err := confUserList(confValue(parsed, "authorization"), "", "authorization", lines)
	if err != nil {
		return nil, err
	}
	accounts, ok := plain(confValue(parsed, "accounts")).(map[string]any)
	if confValue(parsed, "accounts") != nil && !ok {
		return nil, fmt.Errorf("auth.conf: accounts is no map of accounts")
	}
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		account, err := confUserList(accounts[name], name, "accounts."+name, lines)
		if err != nil {
			return nil, err
		}
		users = append(users, account...)
	}
	return users, nil
}

// confUserList is the users of block's users list, block being the authorization block or an
// account, each of account.
func confUserList(block any, account, path string, lines []string) ([]ConfUser, error) {
	if block == nil {
		return nil, nil
	}
	fields, ok := plain(block).(map[string]any)
	if !ok {
		return nil, fmt.Errorf("auth.conf: %s is no block", path)
	}
	if err := confNamedOnce(fields, path, "users"); err != nil {
		return nil, err
	}
	list := confValue(fields, "users")
	if list == nil {
		return nil, nil
	}
	entries, ok := plain(list).([]any)
	if !ok {
		return nil, fmt.Errorf("auth.conf: %s.users is no list", path)
	}
	users := make([]ConfUser, 0, len(entries))
	for i, entry := range entries {
		user, ok := plain(entry).(map[string]any)
		if !ok {
			return nil, fmt.Errorf("auth.conf: %s.users[%d] is no user", path, i)
		}
		where := fmt.Sprintf("%s.users[%d]", path, i)
		if err := confNamedOnce(user, where, "nkey", "user", "permissions"); err != nil {
			return nil, err
		}
		u := ConfUser{Account: account, Name: confUserName(user, lines)}
		u.NKey, _ = plain(confValue(user, "nkey")).(string)
		permissions, ok := plain(confValue(user, "permissions")).(map[string]any)
		if confValue(user, "permissions") != nil && !ok {
			return nil, fmt.Errorf("auth.conf: %s.permissions is no map", where)
		}
		if err := confNamedOnce(permissions, where+".permissions", "publish", "subscribe"); err != nil {
			return nil, err
		}
		var err error
		if u.Publish, err = confRules(confValue(permissions, "publish"), where+".permissions.publish"); err != nil {
			return nil, err
		}
		if u.Subscribe, err = confRules(confValue(permissions, "subscribe"), where+".permissions.subscribe"); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, nil
}

// confUserName is the name of user: the one word of the comment line that comes before its first
// value, over blank lines and a lone opening brace, as Render writes `# <name>` before each user;
// else its user field; else its nkey.
func confUserName(user map[string]any, lines []string) string {
	first := 0
	for _, value := range user {
		if line, ok := value.(interface{ Line() int }); ok && (first == 0 || line.Line() < first) {
			first = line.Line()
		}
	}
	for at := first - 2; at >= 0 && at < len(lines); at-- {
		line := strings.TrimSpace(lines[at])
		if line == "" || line == "{" {
			continue
		}
		if name, ok := strings.CutPrefix(line, "# "); ok && name != "" && !strings.ContainsFunc(name, func(r rune) bool { return r == ' ' || r == '\t' }) {
			return name
		}
		break
	}
	for _, key := range []string{"user", "nkey"} {
		if name, ok := plain(confValue(user, key)).(string); ok {
			return name
		}
	}
	return ""
}

// confRules normalizes one permission, at path, from the forms nats-server reads: a subject, a list
// of subjects, or a map of allow and deny, each a subject or a list. An absent permission is nil.
func confRules(value any, path string) (*Rules, error) {
	if value == nil {
		return nil, nil
	}
	if fields, ok := plain(value).(map[string]any); ok {
		if err := confNamedOnce(fields, path, "allow", "deny"); err != nil {
			return nil, err
		}
		allow, err := confSubjects(confValue(fields, "allow"), path+".allow")
		if err != nil {
			return nil, err
		}
		deny, err := confSubjects(confValue(fields, "deny"), path+".deny")
		if err != nil {
			return nil, err
		}
		return &Rules{Allow: allow, Deny: deny}, nil
	}
	allow, err := confSubjects(value, path)
	if err != nil {
		return nil, err
	}
	return &Rules{Allow: allow}, nil
}

// confSubjects is a subject or a list of subjects as a list, nil when absent.
func confSubjects(value any, path string) ([]string, error) {
	switch value := plain(value).(type) {
	case nil:
		return nil, nil
	case string:
		return []string{value}, nil
	case []any:
		subjects := make([]string, 0, len(value))
		for i, entry := range value {
			subject, ok := plain(entry).(string)
			if !ok {
				return nil, fmt.Errorf("auth.conf: %s[%d] is no subject", path, i)
			}
			subjects = append(subjects, subject)
		}
		return subjects, nil
	}
	return nil, fmt.Errorf("auth.conf: %s is neither a subject nor a list of subjects", path)
}

// confValue is the value of key in fields, its case aside, as nats-server reads its keys; nil when
// fields holds none.
func confValue(fields map[string]any, key string) any {
	for name, value := range fields {
		if strings.EqualFold(name, key) {
			return value
		}
	}
	return nil
}

var confOtherNames = map[string][]string{
	"auth_callout": {"auth_hook"},
	"auth_users":   {"users"},
	"permissions":  {"permission", "authorization"},
	"publish":      {"pub", "import"},
	"subscribe":    {"sub", "export"},
	"user":         {"username"},
}

func confNamedOnce(fields map[string]any, path string, settings ...string) error {
	for _, setting := range settings {
		var names []string
		for name := range fields {
			if folded := strings.ToLower(name); folded == setting || slices.Contains(confOtherNames[setting], folded) {
				names = append(names, name)
			}
		}
		if len(names) > 1 {
			slices.Sort(names)
			return fmt.Errorf("auth.conf: %s holds %s, which nats-server reads as one setting, in no fixed order", path, strings.Join(names, " and "))
		}
	}
	return nil
}

// plain is value without the parser's position, which ParseWithChecks wraps each value in.
func plain(value any) any {
	if token, ok := value.(interface{ Value() any }); ok {
		return token.Value()
	}
	return value
}

// DenyRenderDigestOf is the hex SHA-256 the deny-render annotation holds for authConf: of each
// user, in ConfUsers' order, whose publish or subscribe deny is not empty, with its name and those
// entries. So it changes exactly when a render adds or drops a deny of a user, also one whose
// entry another user holds, renames a user with a deny, or reorders the users with a deny, a held
// grant that adds a deny among them; a step's render, which moves the users into accounts, the
// held render's marker alone, a user added with no deny, and any change of an allow alone leave it
// as it was, and the step and the held render roll the pods through annotations of their own. The
// renderer calls it on its own text and the reads on the text a hub's ConfigMap holds.
func DenyRenderDigestOf(authConf []byte) (string, error) {
	users, err := ConfUsers(authConf)
	if err != nil {
		return "", err
	}
	type deniedUser struct {
		Name                       string
		PublishDeny, SubscribeDeny []string
	}
	var digest []deniedUser
	for _, u := range users {
		denied := deniedUser{Name: u.Name}
		if u.Publish != nil {
			denied.PublishDeny = u.Publish.Deny
		}
		if u.Subscribe != nil {
			denied.SubscribeDeny = u.Subscribe.Deny
		}
		if len(denied.PublishDeny) > 0 || len(denied.SubscribeDeny) > 0 {
			digest = append(digest, denied)
		}
	}
	encoded, err := json.Marshal(digest)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}

// PodTemplateAnnotations are the pod-template annotations a's render calls for: the fallback
// user's key (NoAuthUserAnnotation) with a noAuthUser, the callout lines' digest
// (AuthCalloutAnnotation) with a callout, the layout step's name (natslayout.StepAnnotation) with a
// Layout other than none, HeldRenderAnnotation with Held, whose render alone writes
// HeldRenderMarker, and always the deny digest of its text (DenyRenderAnnotation). It refuses an
// authorization Validate refuses. A component adds the annotations of its own values beside them.
func PodTemplateAnnotations(a Authorization) (map[string]string, error) {
	text, err := a.Render(nil)
	if err != nil {
		return nil, err
	}
	digest, err := DenyRenderDigestOf([]byte(text))
	if err != nil {
		return nil, err
	}
	annotations := map[string]string{DenyRenderAnnotation: digest}
	if a.NoAuthUser != "" {
		fallback, _ := a.user(a.NoAuthUser) // Render has validated that it names a keyed user
		annotations[NoAuthUserAnnotation] = fallback.NKey
	}
	if lines := a.CalloutLines(); lines != "" {
		sum := sha256.Sum256([]byte(lines))
		annotations[AuthCalloutAnnotation] = hex.EncodeToString(sum[:])
	}
	if a.Layout != natslayout.StepNone {
		annotations[natslayout.StepAnnotation] = string(a.Layout)
	}
	if a.Held {
		annotations[HeldRenderAnnotation] = "true"
	}
	return annotations, nil
}
