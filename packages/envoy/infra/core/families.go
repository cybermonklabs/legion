package core

import (
	"slices"

	"github.com/sjawhar/envoy/natsgrant"
)

// familyWriter is the natsgrant writer a static user stands for: its builder's, or for a user no
// builder wrote, its own name, which the family table lists as static:<name>.
func (u User) familyWriter() string {
	switch u.Kind {
	case KindHost:
		return "Host"
	case KindListenerHost:
		return "ListenerHost"
	case KindListener:
		return "Listener"
	case KindDispatch:
		return "Dispatch"
	case KindDaemon:
		return "Daemon"
	case KindSession:
		return "SessionPattern"
	case KindClickHouse:
		return "ClickHouse"
	}
	return "static:" + u.Name
}

// withProtectionDenies is a with each keyed user refused the protected families it writes none of,
// when FamilyDenies is set, and each builder's user refused the protected consumer calls its owner
// does not keep, when Protected is set. An explicit permissions user keeps its own consumer rules.
func (a Authorization) withProtectionDenies() Authorization {
	if !a.FamilyDenies && a.Protected == nil {
		return a
	}
	users := slices.Clone(a.Users)
	for i, u := range users {
		if u.NKey == "" {
			continue
		}
		grant := natsgrant.Permissions{Publish: u.Publish.Allow, PublishDeny: u.Publish.Deny,
			Subscribe: u.Subscribe.Allow, SubscribeDeny: u.Subscribe.Deny}
		if a.Protected != nil && u.Kind != KindPermissions && u.Kind != "" {
			grant = a.Protected.Deny(grant, u.ConsumerOwner)
		}
		if a.FamilyDenies {
			grant = natsgrant.FamilyDenyForWriter(grant, u.familyWriter())
		}
		denied := rules(grant)
		users[i].Publish, users[i].Subscribe = &denied.Publish, &denied.Subscribe
	}
	a.Users = users
	return a
}
