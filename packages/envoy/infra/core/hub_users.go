package core

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// HubUser selects the topology grant to build for a static NATS account.
type HubUser struct {
	User
	MachineID         *string
	ListenerMachineID *string
	DispatchMachineID *string
	Daemon            bool
	GitHubWebhook     bool
}

// HubListenerUser describes a companion listener that may have its own static account.
type HubListenerUser struct {
	Path      string
	MachineID string
	NKey      string
	ByToken   bool
}

// HubUserInventory names the protected project consumers and listener durables of a hub.
type HubUserInventory struct {
	Projects           []string
	ListenerMachineIDs []string
}

// HubAuthorization builds static grants before the component adds its transport settings.
// Names spells, in the component's own schema, the inputs that a refusal names. SessionAllow, with a
// Session, narrows the allow lists of the session user's grant.
type HubAuthorization struct {
	Users              []HubUser
	Listener           *HubListenerUser
	Session            *User
	SessionAllow       *SessionAllow
	Callout            *AuthCallout
	NoAuthUser         string
	PrivateProjects    bool
	StaticPublishDeny  []string
	ProtectedConsumers *HubUserInventory
	AllowPendingUsers  bool
	Names              HubInputNames
}

// SessionAllow is the session user's publish and subscribe allow lists in place of those of its
// grant (SessionPermissions). Each entry lies within an entry of the grant's allow list in its
// direction, or is natsgrant.HeldNoPublish, a subject nothing uses, so a list admits nothing the
// grant does not. The grant's denies stay as the hub builds them from its own allow lists, so a
// change of SessionAllow alone leaves the render's deny digest (DenyRenderDigestOf) as it was.
type SessionAllow struct {
	Publish, Subscribe []string
}

func (a SessionAllow) within(user User) error {
	for _, d := range []struct {
		field        string
		given, grant []string
	}{{"publish", a.Publish, user.Publish.Allow}, {"subscribe", a.Subscribe, user.Subscribe.Allow}} {
		for i, entry := range d.given {
			where := fmt.Sprintf("%s.allow[%d]", d.field, i)
			if bus.HoldsSeed(entry) {
				return InputErrorf("sessionUser", "sessionUser %q: %w", user.Name, SeedRefusal(where))
			}
			if entry != natsgrant.HeldNoPublish && !slices.ContainsFunc(d.grant, func(allow string) bool { return admits(allow, entry) }) {
				return InputErrorf("sessionUser", "sessionUser %q: %s %q is outside the session user's grant, whose allow lists sessionUser.allow may only narrow",
					user.Name, where, entry)
			}
		}
	}
	return nil
}

func admits(allow, entry string) bool {
	subject, queue, _ := strings.Cut(entry, " ")
	allowSubject, allowQueue, queued := strings.Cut(allow, " ")
	return bus.SubjectContains(allowSubject, subject) && (!queued || allowQueue == queue)
}

// HubInputNames spells the inputs that Build's refusals name where a component's schema differs
// from the Google hubs'. The zero value spells theirs: a user's one permissions input, the
// authCallout input, and a listener input that may stand in for users.
//
// Callout is the auth callout input's name, when it is not authCallout. UserPublishSubscribe says
// that a user gives rules of its own in its publish and subscribe inputs, as aws:User does.
// NoListener says that the component takes no listener input, so only users give the hub a user.
type HubInputNames struct {
	Callout              string
	UserPublishSubscribe bool
	NoListener           bool
}

func (n HubInputNames) callout() string {
	if n.Callout == "" {
		return "authCallout"
	}
	return n.Callout
}

// selector names the input of u that selects kind. A user's publish and subscribe inputs each
// select its own rules, so the one that u sets is named, publish first.
func (n HubInputNames) selector(kind UserKind, u HubUser) string {
	if kind != KindPermissions || !n.UserPublishSubscribe {
		return string(kind)
	}
	if u.Publish == nil {
		return "subscribe"
	}
	return "publish"
}

// ownRules names the inputs that give a user rules of its own.
func (n HubInputNames) ownRules() string {
	if n.UserPublishSubscribe {
		return "publish and subscribe"
	}
	return string(KindPermissions)
}

func (args HubAuthorization) Build() (Authorization, error) {
	if len(args.Users) == 0 && args.Listener == nil {
		if args.Names.NoListener {
			return Authorization{}, InputErrorf("users", "users: at least one user is required")
		}
		return Authorization{}, InputErrorf("users", "users: at least one user is required, or a listener")
	}
	protected, err := args.protectedConsumers()
	if err != nil {
		return Authorization{}, err
	}
	durables := make(map[string]string)
	if args.Listener != nil {
		durables[bus.ListenerDurable(args.Listener.MachineID)] = "the hub's own listener"
	}
	auth := Authorization{
		Users: make([]User, 0, len(args.Users)+2), NoAuthUser: args.NoAuthUser,
		Callout: args.Callout, PrivateProjects: args.PrivateProjects, StaticPublishDeny: args.StaticPublishDeny,
	}
	for i, entry := range args.Users {
		user, err := args.staticUser(entry, fmt.Sprintf("users[%d]", i), durables, protected)
		if err != nil {
			return Authorization{}, err
		}
		auth.Users = append(auth.Users, user)
	}
	if l := args.Listener; l != nil {
		if err := checkProtectedListener(protected, l.MachineID, l.Path); err != nil {
			return Authorization{}, err
		}
		if !l.ByToken {
			if l.NKey == "" {
				return Authorization{}, InputErrorf(l.Path+".nkey", "%s.nkey is required", l.Path)
			}
			if protected == nil {
				return Authorization{}, InputErrorf("protectedConsumers", "protectedConsumers is required for the hub's seeded listener: its grant can reach protected consumers")
			}
			user := User{Name: l.MachineID, NKey: l.NKey, HasSeed: true, Label: "listener", Kind: KindListener}
			auth.Users = append(auth.Users, topologyUser(user, l.MachineID, false, protected))
		}
	}
	if session := args.Session; session != nil {
		if session.NKey == "" {
			return Authorization{}, InputErrorf("sessionUser", "sessionUser.nkey is required")
		}
		user := topologyUser(User{Name: session.Name, NKey: session.NKey, Label: "sessionUser", Kind: KindSession}, "", false, protected)
		if allow := args.SessionAllow; allow != nil {
			if err := allow.within(user); err != nil {
				return Authorization{}, err
			}
			user.Publish.Allow, user.Subscribe.Allow = slices.Clone(allow.Publish), slices.Clone(allow.Subscribe)
		}
		auth.Users = append(auth.Users, user)
		auth.NoAuthUser = session.Name
	}
	listenerPath := ""
	if args.Listener != nil {
		listenerPath = args.Listener.Path
	}
	if err := auth.RefuseProtectedSubjects(listenerPath); err != nil {
		return Authorization{}, err
	}
	return auth, nil
}

func (args HubAuthorization) protectedConsumers() (*natsgrant.ProtectedConsumers, error) {
	if args.ProtectedConsumers == nil {
		return nil, nil
	}
	pc, err := natsgrant.NewProtectedConsumers(args.ProtectedConsumers.Projects, args.ProtectedConsumers.ListenerMachineIDs)
	if err != nil {
		input := "protectedConsumers"
		if refused, ok := errors.AsType[*natsgrant.ProtectedListError](err); ok {
			input += "." + refused.List
		}
		return nil, InputErrorf(input, "protectedConsumers.%w", err)
	}
	return pc, nil
}

func (args HubAuthorization) staticUser(u HubUser, where string, durables map[string]string, protected *natsgrant.ProtectedConsumers) (User, error) {
	if u.NKey == "" && !args.AllowPendingUsers {
		return User{}, InputErrorf("users", "%s: nkey is required", where)
	}
	kind, machine, err := u.selectKind(where, args.AllowPendingUsers, args.Names)
	if err != nil {
		return User{}, err
	}
	if u.GitHubWebhook && kind != KindListenerHost {
		beside := "is set beside " + args.Names.selector(kind, u)
		if kind == "" {
			beside = "is set on a pending user (no nkey)"
		}
		return User{}, InputErrorf(where+".githubWebhook",
			"%s.githubWebhook %s; it names the listener that receives GitHub's webhook, so only a listenerMachineId user takes it", where, beside)
	}
	if args.PrivateProjects && args.Callout != nil && u.Name == args.Callout.ServiceUser && kind != KindPermissions {
		named := "a " + string(kind) + " user"
		if kind == "" {
			named = "a pending user (no nkey)"
		}
		own := "a permissions user of its own"
		if args.Names.UserPublishSubscribe {
			own = "a user of its own that sets publish and subscribe"
		}
		return User{}, InputErrorf("privateProjects",
			"privateProjects: %s.serviceUser %q names %s, %s, whose seed its client stores; the auth service connects as %s",
			args.Names.callout(), args.Callout.ServiceUser, where, named, own)
	}
	user := u.User
	user.Kind = kind
	if kind == KindPermissions || kind == "" {
		return user, nil
	}
	if u.NKey == "" {
		return User{}, InputErrorf(where+".nkey", "%s.nkey is required beside %s: a pending user is never rendered", where, kind)
	}
	user.HasSeed, user.ClickHouse = true, false
	machineID := ""
	if machine != nil {
		machineID = *machine
		input := where + "." + string(kind)
		if err := CheckMachineID(input, machineID); err != nil {
			return User{}, err
		}
		names := []string{bus.ListenerDurable(machineID)}
		if kind == KindDispatch {
			names = append(names, DispatchReservedDurables()...)
		}
		for _, durable := range names {
			if prior, exists := durables[durable]; exists {
				return User{}, InputErrorf(input, "%s: %s gives the same durable name as %s", where, kind, prior)
			}
			durables[durable] = input
		}
	}
	if kind == KindListenerHost || kind == KindDispatch {
		if err := checkProtectedListener(protected, machineID, where+"."+string(kind)); err != nil {
			return User{}, err
		}
	}
	if protected == nil && (kind == KindListenerHost || kind == KindDaemon) {
		return User{}, InputErrorf("protectedConsumers", "protectedConsumers is required for a %s user: its grant can reach protected consumers", kind)
	}
	return topologyUser(user, machineID, u.GitHubWebhook, protected), nil
}

func (u HubUser) selectKind(where string, allowPending bool, names HubInputNames) (UserKind, *string, error) {
	options := [...]struct {
		kind UserKind
		id   *string
		set  bool
	}{
		{KindHost, u.MachineID, u.MachineID != nil},
		{KindListenerHost, u.ListenerMachineID, u.ListenerMachineID != nil},
		{KindDispatch, u.DispatchMachineID, u.DispatchMachineID != nil},
		{KindDaemon, nil, u.Daemon},
		{KindClickHouse, nil, u.ClickHouse},
		{KindPermissions, nil, u.Publish != nil || u.Subscribe != nil},
	}
	var selected UserKind
	var machine *string
	for _, option := range options {
		if !option.set {
			continue
		}
		if selected != "" {
			return "", nil, InputErrorf("users", "%s: %s and %s are both set; name one", where, names.selector(selected, u), names.selector(option.kind, u))
		}
		selected, machine = option.kind, option.id
	}
	if selected == "" && !(allowPending && u.NKey == "" && u.HasSeed) {
		return "", nil, InputErrorf("users", "%s: name machineId, for its host's permission set, listenerMachineId, for a listener's own user, dispatchMachineId, for Dispatch's, daemon, for the daemon's, clickHouse, for the event store's reader's, or %s", where, names.ownRules())
	}
	return selected, machine, nil
}

func checkProtectedListener(pc *natsgrant.ProtectedConsumers, id, where string) error {
	if pc != nil && !slices.Contains(pc.ListenerMachineIDs(), id) {
		return InputErrorf("protectedConsumers.listenerMachineIds",
			"protectedConsumers.listenerMachineIds must include %s's machine id %q", where, id)
	}
	return nil
}

func topologyUser(user User, machineID string, githubWebhook bool, protected *natsgrant.ProtectedConsumers) User {
	grant, _ := KindGrant(user.Kind, machineID, githubWebhook)
	if protected != nil {
		var owner natsgrant.ConsumerOwner
		switch user.Kind {
		case KindHost:
			owner = natsgrant.ListenerPairOwner(machineID)
		case KindListener, KindListenerHost:
			owner = natsgrant.SessionListenerOwner(machineID)
			if githubWebhook {
				owner = natsgrant.WebhookListenerOwner(machineID)
			}
		case KindDispatch:
			owner = natsgrant.DispatchOwner(machineID)
		case KindDaemon:
			owner = natsgrant.DaemonOwner()
		case KindClickHouse:
			owner = natsgrant.ClickHouseOwner()
		}
		grant = WithProtectedConsumerDenies(grant, protected, owner)
	}
	user.Publish, user.Subscribe = &grant.Publish, &grant.Subscribe
	return user
}

// RefuseProtectedSubjects verifies the effective static publish restrictions of a hub.
func (auth Authorization) RefuseProtectedSubjects(listenerPath string) error {
	for i, user := range auth.Users {
		if user.NKey == "" {
			continue
		}
		admitted := AdmittedRequiredDenySubjects(WithPublishDeny(user.Publish, auth.StaticPublishDeny))
		if len(admitted) == 0 {
			continue
		}
		input, where := "users", fmt.Sprintf("users[%d]", i)
		switch user.Label {
		case "listener":
			input, where = listenerPath, listenerPath
		case "sessionUser":
			input, where = "sessionUser", "sessionUser"
		}
		return InputErrorf(input, "%s: its publish rules admit %s, which every static user of the hub must be refused: deny each explicitly in publish.deny",
			where, strings.Join(admitted, ", "))
	}
	return nil
}
