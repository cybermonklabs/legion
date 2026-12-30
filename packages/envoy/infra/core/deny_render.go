package core

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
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
// it, "" for the top-level authorization block, the name the comment line before it gives it (else its
// nkey), its nkey, and its publish and subscribe permissions, each nil when absent. The deny digest and
// the reads do not read NKey; the snapshot comparison finds by it the input each entry was rendered from.
type ConfUser struct {
	Account, Name, NKey string
	Publish, Subscribe  *Rules
}

// ConfUsers reads every user of authConf, a file that Render wrote: the users of authorization.users,
// then those of each accounts.<name>.users, the accounts in sorted order and each list's users in the
// text's order. An absent permission is nil. The deny digest, the reads and the snapshot comparison take
// their users from it alone, so it must read what nats-server does. It takes a text that
// natslayout.PrepareConf takes, and in it only the keys that Render writes, each in its own spelling:
// nats-server reads other names for some of them, such as sub for subscribe, and keeps either of two
// that it finds.
func ConfUsers(authConf []byte) ([]ConfUser, error) {
	read, err := readConf(authConf)
	return read.users, err
}

// HasCallout is whether authConf, a file that ConfUsers takes, holds an auth callout.
func HasCallout(authConf []byte) (bool, error) {
	read, err := readConf(authConf)
	return read.callout != nil, err
}

type renderedConf struct {
	users             []ConfUser
	callout, metadata map[string]any
	noAuthUser        string
}

// The readers judge no link between two hubs. One that took the link out first would pass a file that it
// had not judged whole.
var errHubLink = errors.New("auth.conf: the file holds the link to the other hub; this check runs after the link is taken out")

func readConf(authConf []byte) (renderedConf, error) {
	read, err := readRenderedConf(authConf)
	if err != nil && holdsHubLink(string(authConf)) {
		return renderedConf{}, errHubLink
	}
	return read, err
}

func holdsHubLink(authConf string) bool {
	_, notClosed := natslayout.OpenHub(authConf)
	_, notLinked := natslayout.UnlinkOldHub(authConf)
	return notClosed == nil || notLinked == nil
}

func readRenderedConf(authConf []byte) (renderedConf, error) {
	prepared, err := natslayout.PrepareConf(authConf, natslayout.ConfAllowance{})
	if err != nil {
		return renderedConf{}, fmt.Errorf("auth.conf: %w", err)
	}
	parsed, err := conf.ParseWithChecks(string(prepared))
	if err != nil {
		return renderedConf{}, fmt.Errorf("auth.conf: %w", err)
	}
	return parsedConf(parsed, strings.Split(string(prepared), "\n"))
}

func parsedConf(parsed map[string]any, lines []string) (renderedConf, error) {
	top, err := confBlock(parsed, "its top level", "authorization", "accounts", "no_auth_user", "ping_interval", "ping_max", "server_tags", "server_metadata")
	if err != nil {
		return renderedConf{}, err
	}
	var read renderedConf
	if read.metadata, err = confBlock(top["server_metadata"], "server_metadata", natslevel.MetadataKey, natslayout.FileEntryKey); err != nil {
		return renderedConf{}, err
	}
	if entry, ok := read.metadata[natslayout.FileEntryKey]; ok {
		if text, _ := plain(entry).(string); !natslayout.IsFileEntry(text) {
			return renderedConf{}, fmt.Errorf("auth.conf: server_metadata's %s is not a ConfigMap's name and a hash", natslayout.FileEntryKey)
		}
	}
	noAuthUser, ok := plain(top["no_auth_user"]).(string)
	if top["no_auth_user"] != nil && !ok {
		return renderedConf{}, fmt.Errorf("auth.conf: no_auth_user is no text")
	}
	read.noAuthUser = noAuthUser
	authorization, err := confBlock(top["authorization"], "authorization", "users", "auth_callout", "timeout")
	if err != nil {
		return renderedConf{}, err
	}
	if read.callout, err = confBlock(authorization["auth_callout"], "authorization.auth_callout", "issuer", "auth_users", "xkey", "account"); err != nil {
		return renderedConf{}, err
	}
	if read.users, err = confUserList(authorization["users"], "", "authorization.users", lines); err != nil {
		return renderedConf{}, err
	}
	accounts, ok := plain(top["accounts"]).(map[string]any)
	if top["accounts"] != nil && !ok {
		return renderedConf{}, fmt.Errorf("auth.conf: accounts is no block")
	}
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		account, err := confBlock(accounts[name], "accounts."+name, "jetstream", "users", "exports", "imports")
		if err != nil {
			return renderedConf{}, err
		}
		users, err := confUserList(account["users"], name, "accounts."+name+".users", lines)
		if err != nil {
			return renderedConf{}, err
		}
		read.users = append(read.users, users...)
	}
	return read, nil
}

func confUserList(value any, account, path string, lines []string) ([]ConfUser, error) {
	list, ok := plain(value).([]any)
	if value != nil && !ok {
		return nil, fmt.Errorf("auth.conf: %s is no list", path)
	}
	users := make([]ConfUser, 0, len(list))
	for i, entry := range list {
		at := fmt.Sprintf("%s[%d]", path, i)
		user, err := confBlock(entry, at, "nkey", "permissions", "allowed_connection_types")
		if err != nil {
			return nil, err
		}
		nkey, ok := plain(user["nkey"]).(string)
		if !ok {
			return nil, fmt.Errorf("auth.conf: %s holds no nkey", at)
		}
		permissions, err := confBlock(user["permissions"], at+".permissions", "publish", "subscribe")
		if err != nil {
			return nil, err
		}
		u := ConfUser{Account: account, Name: confUserName(user, nkey, lines), NKey: nkey}
		if u.Publish, err = confRules(permissions["publish"], at+".permissions.publish"); err != nil {
			return nil, err
		}
		if u.Subscribe, err = confRules(permissions["subscribe"], at+".permissions.subscribe"); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, nil
}

func confUserName(user map[string]any, nkey string, lines []string) string {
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
	return nkey
}

func confRules(value any, path string) (*Rules, error) {
	if value == nil {
		return nil, nil
	}
	fields, err := confBlock(value, path, "allow", "deny")
	if err != nil {
		return nil, err
	}
	var rules Rules
	if rules.Allow, err = confStrings(fields["allow"], path+".allow"); err != nil {
		return nil, err
	}
	if rules.Deny, err = confStrings(fields["deny"], path+".deny"); err != nil {
		return nil, err
	}
	return &rules, nil
}

func confStrings(value any, path string) ([]string, error) {
	list, ok := plain(value).([]any)
	if value != nil && !ok {
		return nil, fmt.Errorf("auth.conf: %s is no list", path)
	}
	var texts []string
	for i, entry := range list {
		text, ok := plain(entry).(string)
		if !ok {
			return nil, fmt.Errorf("auth.conf: %s[%d] is no text", path, i)
		}
		texts = append(texts, text)
	}
	return texts, nil
}

func confBlock(value any, path string, known ...string) (map[string]any, error) {
	fields, ok := plain(value).(map[string]any)
	if value != nil && !ok {
		return nil, fmt.Errorf("auth.conf: %s is no block", path)
	}
	for _, key := range slices.Sorted(maps.Keys(fields)) {
		if !slices.Contains(known, key) {
			return nil, fmt.Errorf("auth.conf: %s holds the key %s, which no render writes", path, key)
		}
	}
	return fields, nil
}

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
		fallback, _ := a.user(a.NoAuthUser)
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
