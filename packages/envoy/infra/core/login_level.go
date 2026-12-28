package core

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/nats-io/nats-server/v2/conf"

	"github.com/sjawhar/envoy/natslevel"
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
		subscribe := a.renderedSubscribe(u)
		if u.Name != a.Callout.ServiceUser {
			if admitsLoginRequests(subscribe) {
				return Authorization{}, InputErrorf(loginLevelInput, "loginLevel %d: %s %q may subscribe to %s, so it could answer a sign-in at any level; only the auth service's user %q may: narrow its subscribe.allow, or deny it that subject",
					level, u.label(i), u.Name, calloutRequestSubject, a.Callout.ServiceUser)
			}
			continue
		}
		if !holdsOnly(subscribe, calloutRequestSubject) && !holdsOnly(subscribe, loginLevelEntry(0)) {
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
			return InputErrorf(u.label(at), "%s %q: subscribe.allow[%d] %q names the queue of login level %d without loginLevel: declare %q, and set loginLevel",
				u.label(at), u.Name, i, entry, level, calloutRequestSubject)
		}
	}
	return nil
}

func (a Authorization) renderedSubscribe(u User) *Rules {
	if a.Held {
		if grant, known := u.heldGrant(); known {
			return &grant.Subscribe
		}
	}
	return u.Subscribe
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
// a subscribe entry on the callout's request subject, the level in server_metadata and its name in
// auth_users. The queue of level 0 is no mark by itself, since a deployment that has no level may
// declare it. A file with any mark must hold the level's queue, number and name, equal and in the
// form that Render writes, and let no user but the auth service's subscribe to that subject. It is
// an error for a file that fails this and for one that does not parse. nats-server keeps the last
// of two equal keys and its parser reports no other, so the marks are counted in the text too, its
// comment lines aside.
func LoginLevelOf(authConf []byte) (level int, set bool, err error) {
	parsed, err := conf.ParseWithChecks(string(authConf))
	if err != nil {
		return 0, false, fmt.Errorf("auth.conf: %w", err)
	}
	lines := strings.Split(string(authConf), "\n")
	users, err := confUsers(parsed, lines)
	if err != nil {
		return 0, false, err
	}
	for _, key := range []string{"server_metadata", "auth_users"} {
		if n := timesSpelled(lines, key); n > 1 {
			return 0, false, fmt.Errorf("auth.conf: %s stands %d times, and nats-server keeps the last alone", key, n)
		}
	}
	queued := false
	var answering []ConfUser
	for _, u := range users {
		if admitsLoginRequests(u.Subscribe) {
			answering = append(answering, u)
		}
		queued = queued || u.Subscribe != nil && slices.ContainsFunc(u.Subscribe.Allow, func(entry string) bool {
			_, ok := numberedLevelOfEntry(entry)
			return ok
		})
	}
	spelled := timesSpelled(lines, natslevel.MetadataKey)
	if !queued && spelled == 0 {
		return 0, false, nil
	}

	metadata, _ := plain(confValue(parsed, "server_metadata")).(map[string]any)
	reported, _ := plain(metadata[natslevel.MetadataKey]).(string)
	level, ok := natslevel.ParseNumber(reported)
	if !ok {
		return 0, false, fmt.Errorf("auth.conf: it holds a mark of a login level, and server_metadata reports no level as the text of %q", natslevel.MetadataKey)
	}
	authorization, _ := plain(confValue(parsed, "authorization")).(map[string]any)
	if err := confNamedOnce(authorization, "authorization", "auth_callout"); err != nil {
		return 0, false, err
	}
	callout, _ := plain(confValue(authorization, "auth_callout")).(map[string]any)
	if err := confNamedOnce(callout, "authorization.auth_callout", "auth_users"); err != nil {
		return 0, false, err
	}
	names, err := confSubjects(confValue(callout, "auth_users"), "authorization.auth_callout.auth_users")
	if err != nil {
		return 0, false, err
	}
	if len(names) == 0 || names[len(names)-1] != natslevel.UserName(level) {
		return 0, false, fmt.Errorf("auth.conf: server_metadata reports login level %d, and auth_users does not end in %q", level, natslevel.UserName(level))
	}
	if spelled != 2 {
		return 0, false, fmt.Errorf("auth.conf: %q stands %d times, not once in server_metadata and once in auth_users", natslevel.MetadataKey, spelled)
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
	return level, true, nil
}

func timesSpelled(lines []string, key string) int {
	times := 0
	for _, line := range lines {
		line = strings.ToLower(strings.TrimSpace(line))
		if !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "//") {
			times += strings.Count(line, key)
		}
	}
	return times
}
