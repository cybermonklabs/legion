package core

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nkeys"

	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/natslevel"
)

const loginLevelInput = "loginLevel"

func (a Authorization) withLoginLevel() (Authorization, error) {
	if a.LoginLevel == nil {
		return a, a.numberedQueueRefusal()
	}
	level := *a.LoginLevel
	if level < 0 || (level > 0 && !natslevel.Has(level)) {
		return Authorization{}, InputErrorf(loginLevelInput, "loginLevel %d: the levels of this release are 0 to %d", level, natslevel.Newest())
	}
	if a.Callout == nil {
		return Authorization{}, InputErrorf(loginLevelInput, "loginLevel %d needs authCallout: a level says which auth services answer a sign-in, and the hub asks none", level)
	}
	users := slices.Clone(a.Users)
	for i, u := range users {
		if u.NKey == "" {
			continue
		}
		if u.Name != a.Callout.ServiceUser {
			if admitsLoginRequests(u.Subscribe) {
				return Authorization{}, InputErrorf(loginLevelInput, "loginLevel %d: %s %q may subscribe to %s, so it could answer a sign-in at any level; only the auth service's user %q may: narrow its subscribe.allow, or deny it that subject",
					level, u.label(i), u.Name, calloutRequestSubject, a.Callout.ServiceUser)
			}
			continue
		}
		if !holdsOnly(u.Subscribe, calloutRequestSubject) && !holdsOnly(u.Subscribe, loginLevelEntry(0)) {
			return Authorization{}, InputErrorf(u.label(i), "%s %q: with loginLevel, subscribe must be the one allow %q, alone or with the queue %q, and no deny: the render writes the level's queue into that entry",
				u.label(i), u.Name, calloutRequestSubject, natslevel.Queue(0))
		}
		users[i].Subscribe = &Rules{Allow: []string{loginLevelEntry(level)}}
	}
	a.Users = users
	return a, nil
}

func (a Authorization) numberedQueueRefusal() error {
	if a.Callout == nil {
		return nil
	}
	at := slices.IndexFunc(a.Users, func(u User) bool { return u.Name == a.Callout.ServiceUser })
	u := a.Users[at]
	for i, entry := range u.Subscribe.Allow {
		if level, ok := numberedLevelOfEntry(entry); ok {
			return InputErrorf(u.label(at), "%s %q: subscribe.allow[%d] %q names the queue of login level %d without loginLevel: declare %q, and set loginLevel on gcp:ClusteredNatsHub, the one hub that takes a level",
				u.label(at), u.Name, i, entry, level, calloutRequestSubject)
		}
	}
	return nil
}

func (a Authorization) loginLevelMetadata() string {
	if a.LoginLevel == nil {
		return ""
	}
	return "server_metadata: " + PyJSON(Object{{natslevel.MetadataKey, strconv.Itoa(*a.LoginLevel)}}, PyJSONOptions{EnsureASCII: true}) + "\n"
}

func loginLevelEntry(level int) string {
	return calloutRequestSubject + " " + natslevel.Queue(level)
}

func numberedLevelOfEntry(entry string) (int, bool) {
	subject, queue := splitQueue(entry)
	if !admitsLoginRequests(&Rules{Allow: []string{subject}}) {
		return 0, false
	}
	level, ok := natslevel.ParseQueue(queue)
	return level, ok && level > 0
}

func holdsOnly(rules *Rules, entry string) bool {
	return rules != nil && len(rules.Deny) == 0 && slices.Equal(rules.Allow, []string{entry})
}

func admitsLoginRequests(subscribe *Rules) bool {
	if subscribe == nil {
		return true
	}
	plain := Rules{}
	for _, entry := range subscribe.Allow {
		subject, _ := splitQueue(entry)
		plain.Allow = append(plain.Allow, subject)
	}
	for _, entry := range subscribe.Deny {
		if subject, queue := splitQueue(entry); queue == "" {
			plain.Deny = append(plain.Deny, subject)
		}
	}
	return admitsRequired(&plain, calloutRequestSubject)
}

func splitQueue(entry string) (subject, queue string) {
	fields := strings.Fields(entry)
	if len(fields) == 0 {
		return "", ""
	}
	return fields[0], strings.Join(fields[1:], " ")
}

// LoginLevelOf reads the login level that a server started on authConf, a hub's auth.conf,
// enforces. set is false for a file with none of a level's three marks: a numbered level's queue in
// a subscribe entry on the callout's request subject, a server_metadata that holds more than
// natslayout.FileEntryKey, and the level's name in auth_users. The queue of level 0 is no mark by
// itself, since a deployment that has no level may declare it. A file with any mark must hold the
// level's queue, number and name, equal and in the form that Render writes, and let no user but the
// auth service's subscribe to that subject. Its callout must be as Render writes it too, and the
// auth service's user no fallback user: a client with no credential would else answer sign-ins. It
// is an error for a file that fails this and for one that ConfUsers does not take.
func LoginLevelOf(authConf []byte) (level int, set bool, err error) {
	read, err := readConf(authConf)
	if err != nil {
		return 0, false, err
	}
	names, err := confStrings(read.callout["auth_users"], "authorization.auth_callout.auth_users")
	if err != nil {
		return 0, false, err
	}
	keys := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return strings.HasPrefix(name, natslevel.MetadataKey) })
	queued := false
	var answering []ConfUser
	for _, u := range read.users {
		if admitsLoginRequests(u.Subscribe) {
			answering = append(answering, u)
		}
		queued = queued || u.Subscribe != nil && slices.ContainsFunc(u.Subscribe.Allow, func(entry string) bool {
			_, ok := numberedLevelOfEntry(entry)
			return ok
		})
	}
	_, namesFile := read.metadata[natslayout.FileEntryKey]
	marked := read.metadata != nil && (!namesFile || len(read.metadata) > 1)
	if !queued && !marked && len(keys) == len(names) {
		return 0, false, nil
	}

	reported, _ := plain(read.metadata[natslevel.MetadataKey]).(string)
	level, ok := natslevel.ParseNumber(reported)
	if !ok {
		return 0, false, fmt.Errorf("auth.conf: it holds a mark of a login level, and server_metadata reports no level as the text of %q", natslevel.MetadataKey)
	}
	if !slices.Equal(names, append(keys, natslevel.UserName(level))) {
		return 0, false, fmt.Errorf("auth.conf: server_metadata reports login level %d, and %q is not the one name of a level in auth_users, at its end", level, natslevel.UserName(level))
	}
	if len(answering) != 1 {
		who := make([]string, len(answering))
		for i, u := range answering {
			who[i] = u.Name
		}
		if len(who) == 0 {
			who = []string{"no user"}
		}
		return 0, false, fmt.Errorf("auth.conf: login level %d: one user alone may subscribe to %s, and the file lets %s", level, calloutRequestSubject, strings.Join(who, ", "))
	}
	if !holdsOnly(answering[0].Subscribe, loginLevelEntry(level)) {
		return 0, false, fmt.Errorf("auth.conf: login level %d: the subscribe rules of %s are not the one allow %q", level, answering[0].Name, loginLevelEntry(level))
	}
	if err := read.calloutFault(keys, answering[0]); err != nil {
		return 0, false, fmt.Errorf("auth.conf: login level %d: %w", level, err)
	}
	return level, true, nil
}

func (r renderedConf) calloutFault(keys []string, service ConfUser) error {
	if r.noAuthUser == service.NKey {
		return fmt.Errorf("no_auth_user is %s, so a client that presents no credential becomes the auth service", service.Name)
	}
	issuer, _ := plain(r.callout["issuer"]).(string)
	if !isPublicKey(issuer, nkeys.PrefixByteAccount) {
		return fmt.Errorf("auth_callout holds no issuer that is an account's public key")
	}
	xkey, _ := plain(r.callout["xkey"]).(string)
	if !isPublicKey(xkey, nkeys.PrefixByteCurve) {
		return fmt.Errorf("auth_callout holds no xkey that is a curve public key")
	}
	account, _ := plain(r.callout["account"]).(string)
	if _, named := r.callout["account"]; account != service.Account || named && account == "" {
		return fmt.Errorf("auth_callout names the account %q, and %s is a user of the account %q", account, service.Name, service.Account)
	}
	declared := make([]string, len(r.users))
	for i, u := range r.users {
		declared[i] = u.NKey
	}
	slices.Sort(declared)
	if !slices.Equal(slices.Sorted(slices.Values(keys)), declared) {
		return fmt.Errorf("auth_users does not hold the key of each user and no other")
	}
	return nil
}
