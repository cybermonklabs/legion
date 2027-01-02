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

const (
	loginLevelInput = "loginLevel"
	loginJudgeInput = "loginJudge"

	judgeEntry = calloutRequestSubject + " " + natslevel.JudgeQueue
)

func (a Authorization) withLoginLevel() (Authorization, error) {
	if a.LoginLevel == nil && !a.LoginJudge {
		return a, a.writtenQueueRefusal()
	}
	level, input, setting := 0, loginJudgeInput, loginJudgeInput
	if a.LoginLevel != nil {
		level, input = *a.LoginLevel, loginLevelInput
		setting = fmt.Sprintf("%s %d", loginLevelInput, level)
	}
	if level < 0 || (level > 0 && !natslevel.Has(level)) {
		return Authorization{}, InputErrorf(input, "%s: the levels of this release are 0 to %d", setting, natslevel.Newest())
	}
	if a.Callout == nil {
		return Authorization{}, InputErrorf(input, "%s needs authCallout: it says which auth services are asked about a sign-in, and the hub asks none", setting)
	}
	users := slices.Clone(a.Users)
	for i, u := range users {
		if u.NKey == "" {
			continue
		}
		if u.Name != a.Callout.ServiceUser {
			if admitsLoginRequests(u.Subscribe) {
				return Authorization{}, InputErrorf(input, "%s: %s %q may subscribe to %s, so it could answer a sign-in in any queue; only the auth service's user %q may: narrow its subscribe.allow, or deny it that subject",
					setting, u.label(i), u.Name, calloutRequestSubject, a.Callout.ServiceUser)
			}
			continue
		}
		if !holdsOnly(u.Subscribe, calloutRequestSubject) && !holdsOnly(u.Subscribe, loginLevelEntry(0)) {
			return Authorization{}, InputErrorf(u.label(i), "%s %q: with %s, subscribe must be the one allow %q, alone or with the queue %q, and no deny: the render writes the queue itself",
				u.label(i), u.Name, input, calloutRequestSubject, natslevel.Queue(0))
		}
		users[i].Subscribe = &Rules{Allow: loginEntries(level, a.LoginJudge)}
	}
	a.Users = users
	return a, nil
}

func (a Authorization) writtenQueueRefusal() error {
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
		if isJudgeEntry(entry) {
			return InputErrorf(u.label(at), "%s %q: subscribe.allow[%d] %q names the judge's queue without loginJudge: declare %q, and set loginJudge on gcp:ClusteredNatsHub",
				u.label(at), u.Name, i, entry, calloutRequestSubject)
		}
	}
	return nil
}

func (a Authorization) loginNames() []string {
	var names []string
	if a.LoginLevel != nil {
		names = append(names, natslevel.UserName(*a.LoginLevel))
	}
	if a.LoginJudge {
		names = append(names, natslevel.JudgeName)
	}
	return names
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

func loginEntries(level int, judged bool) []string {
	entries := []string{loginLevelEntry(level)}
	if judged {
		entries = append(entries, judgeEntry)
	}
	return entries
}

func loginQueueOfEntry(entry string) string {
	subject, queue := splitQueue(entry)
	if !admitsLoginRequests(&Rules{Allow: []string{subject}}) {
		return ""
	}
	return queue
}

func numberedLevelOfEntry(entry string) (int, bool) {
	level, ok := natslevel.ParseQueue(loginQueueOfEntry(entry))
	return level, ok && level > 0
}

func isJudgeEntry(entry string) bool { return loginQueueOfEntry(entry) == natslevel.JudgeQueue }

func holdsOnly(rules *Rules, entries ...string) bool {
	return rules != nil && len(rules.Deny) == 0 && slices.Equal(rules.Allow, entries)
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
//
// The judge's queue and its name in auth_users are no marks of a level. A file holds both or none of them:
// the queue in the auth service's user's second entry, after the level's or envoy-auth, and the name once, at
// the end of auth_users. A file with them and no level must pass the same rules as one with a level, and
// answers level 0 and set false.
func LoginLevelOf(authConf []byte) (level int, set bool, err error) {
	read, err := readConf(authConf)
	if err != nil {
		return 0, false, err
	}
	names, err := confStrings(read.callout["auth_users"], "authorization.auth_callout.auth_users")
	if err != nil {
		return 0, false, err
	}
	names, judged := trimJudge(names)
	if slices.Contains(names, natslevel.JudgeName) {
		return 0, false, fmt.Errorf("auth.conf: auth_users holds the judge's name %q twice or before its end", natslevel.JudgeName)
	}
	keys := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return strings.HasPrefix(name, natslevel.MetadataKey) })
	queued, judgeQueued := false, false
	var answering []ConfUser
	for _, u := range read.users {
		if admitsLoginRequests(u.Subscribe) {
			answering = append(answering, u)
		}
		if u.Subscribe == nil {
			continue
		}
		judgeQueued = judgeQueued || slices.ContainsFunc(u.Subscribe.Allow, isJudgeEntry)
		queued = queued || slices.ContainsFunc(u.Subscribe.Allow, func(entry string) bool {
			_, ok := numberedLevelOfEntry(entry)
			return ok
		})
	}
	if judged != judgeQueued {
		return 0, false, fmt.Errorf("auth.conf: it holds one of the judge's two marks without the other: the queue %q in a subscribe entry, and %q at the end of auth_users", natslevel.JudgeQueue, natslevel.JudgeName)
	}
	_, namesFile := read.metadata[natslayout.FileEntryKey]
	marked := read.metadata != nil && (!namesFile || len(read.metadata) > 1)
	if !queued && !marked && len(keys) == len(names) {
		if !judged {
			return 0, false, nil
		}
		return 0, false, read.loginFault("the judge's queue", keys, answering, loginEntries(0, true))
	}

	reported, _ := plain(read.metadata[natslevel.MetadataKey]).(string)
	level, ok := natslevel.ParseNumber(reported)
	if !ok {
		return 0, false, fmt.Errorf("auth.conf: it holds a mark of a login level, and server_metadata reports no level as the text of %q", natslevel.MetadataKey)
	}
	if !slices.Equal(names, append(keys, natslevel.UserName(level))) {
		return 0, false, fmt.Errorf("auth.conf: server_metadata reports login level %d, and %q is not the one name of a level in auth_users, after the users' keys", level, natslevel.UserName(level))
	}
	if err := read.loginFault(fmt.Sprintf("login level %d", level), keys, answering, loginEntries(level, judged)); err != nil {
		return 0, false, err
	}
	return level, true, nil
}

func trimJudge(names []string) (rest []string, judged bool) {
	if last := len(names) - 1; last >= 0 && names[last] == natslevel.JudgeName {
		return names[:last], true
	}
	return names, false
}

func (r renderedConf) loginFault(setting string, keys []string, answering []ConfUser, entries []string) error {
	if len(answering) != 1 {
		who := make([]string, len(answering))
		for i, u := range answering {
			who[i] = u.Name
		}
		if len(who) == 0 {
			who = []string{"no user"}
		}
		return fmt.Errorf("auth.conf: %s: one user alone may subscribe to %s, and the file lets %s", setting, calloutRequestSubject, strings.Join(who, ", "))
	}
	if !holdsOnly(answering[0].Subscribe, entries...) {
		return fmt.Errorf("auth.conf: %s: the subscribe rules of %s are not the allow %q alone", setting, answering[0].Name, entries)
	}
	if err := r.calloutFault(keys, answering[0]); err != nil {
		return fmt.Errorf("auth.conf: %s: %w", setting, err)
	}
	return nil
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
