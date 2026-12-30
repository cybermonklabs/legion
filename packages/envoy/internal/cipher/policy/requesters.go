package policy

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// ReasonRequesterNotListed is the Reason of a Deny the requesters tag decided: neither the
// person the asking session is signed in as nor the service the asking pod proves is on the
// secret's list, so it is refused whatever its owner and tier would have given them.
const ReasonRequesterNotListed = "requester-not-listed"

// ReasonRequesterGroupUnread is the Reason of a Deny the requesters tag decided while it cannot
// say whether the requester is on it: no entry names the session's person or the pod's service,
// and a group entry names a group whose members the broker has not read in the last two hours, so
// the person may be a member. A new request is refused for it until the group is read; a live
// grant is paused, not ended (requests' stillAllowed), and releases again once a read lists the
// person; and no approval of a pending request is recorded while it stands.
const ReasonRequesterGroupUnread = "requester-group-unread"

// requesterNames is Requesters as a list of the emails, groups and service names it holds, nil
// when it is "". It is unexported because lists, just below, is its one caller: nothing outside
// this package reads a secret's requesters as a list.
func (secret Secret) requesterNames() []string {
	if secret.Requesters == "" {
		return nil
	}
	return strings.Fields(secret.Requesters)
}

// lists reports whether secret's requesters name r: the person whose session it is, a group
// groups admits that person to (record.GroupStanding, listed and fresh), or the service of the pod
// it is. Each sort is
// matched only by an entry of its own sort: a group entry only by a member of that group, and of
// the rest the @ tells a person from a service (ParseRequesters makes every person entry hold one
// and every service entry hold none): a login record.CanonicalLogin answers may be a GitHub login
// rather than an email, for a record decided before people were named by email, and such a login
// has a service name's own alphabet, so an operator named "legion-daemon" would otherwise be
// served every secret that lists the legion-daemon service. An empty Operator and an empty Service
// (a session has no service) match nothing, never an entry. A pod's Operator is empty unless
// BROKER_POD_OPERATORS maps the pod's account to the person its login carried
// (requests.Machine.requester).
//
// unread is, for a requester the list does not name, the address of each group that keeps it from
// saying so, in the tag's order: the requester has a person, and a group entry names a group whose
// last good read is not fresh (or a set with no group reader), so the person may be on it. A grant
// is paused for that and not ended (ReasonRequesterGroupUnread), and the pause names these groups
// (requests' RequesterGroupUnread), so whoever reads it knows which group's read to wait for. It is
// nil for a requester the list names, and for one it does not name with every group read fresh.
// Each group entry is looked at once, so its members, its freshness and the groups the pause names
// all come from one read: a read that lands just after the look cannot leave a pause that names no
// group.
func (secret Secret) lists(r Requester, groups record.Groups) (listed bool, unread []string) {
	operator := record.CanonicalLogin(r.Operator)
	for _, entry := range secret.requesterNames() {
		if group, member, fresh, ok := record.GroupStanding(groups, entry, operator); ok {
			if operator != "" && member && fresh {
				return true, nil
			}
			if operator != "" && !fresh {
				unread = append(unread, group)
			}
			continue
		}
		person := strings.Contains(entry, "@")
		if person && operator != "" && entry == operator {
			return true, nil
		}
		if !person && r.Service != "" && entry == r.Service {
			return true, nil
		}
	}
	return false, unread
}

// UnreadRequesterGroups is the address of each group name's requesters tag names whose members
// the set's group reader has not read in the last two hours (record.GroupStanding, not fresh), in
// the tag's order: the groups that make RequesterRestriction answer ReasonRequesterGroupUnread for
// a person no other entry lists. A paused grant's refusal names them (requests'
// RequesterGroupUnread), so whoever reads it knows which group's read to look for. It is nil for a
// name the set does not serve, and for one whose requesters name no such group.
func (s *Set) UnreadRequesterGroups(name string) []string {
	var unread []string
	for _, entry := range s.Secrets[name].requesterNames() {
		if group, _, fresh, ok := record.GroupStanding(s.Groups(), entry, ""); ok && !fresh {
			unread = append(unread, group)
		}
	}
	return unread
}

// RequesterFault is which condition of the requesters rules refuses a secret's requesters tag,
// as RequesterRule answers it. TagRules turns every fault but RequesterFaultNone into the one
// load reason ReasonRequestersNotOwner, so the fault is what tells those conditions apart for a
// caller that must say which flag fixes a write.
type RequesterFault int

const (
	// RequesterFaultNone is a tag set no requesters condition refuses.
	RequesterFaultNone RequesterFault = iota
	// RequesterFaultOwnerNotPerson is a google-service-account secret whose owner is neither a
	// person (ValidPersonOwner) nor a group (ValidGroupOwner). The token it mints acts as a
	// service account, which is given to the one person who owns the secret, or to the members of
	// the group that does, so a secret owned by shared or by a service can carry no such type and
	// no requesters list could make it servable.
	RequesterFaultOwnerNotPerson
	// RequesterFaultServiceBelowHumanTier is a google-service-account secret whose requesters
	// name a service at a tier that is not human. A service's pod may ask for such a token only
	// where a person approves each release of it, which human tier is.
	RequesterFaultServiceBelowHumanTier
	// RequesterFaultNotTheOwnerOnce is a google-service-account secret owned by a person whose
	// requesters do not name that person exactly once: no list at all, a list naming no person,
	// one naming somebody else, one naming more than one person, or one naming a group. The
	// secret is served to that one person, who is therefore on its list, beside the registered
	// services a human-tier secret may name as well.
	RequesterFaultNotTheOwnerOnce
	// RequesterFaultServiceOnDevAccount is a secret the deployment binds to a dev-<name> account
	// (TagSet.BoundAccount, devServiceAccount) whose requesters name a service, at either tier.
	// Such an account is one person's own, so no service may ask for its token, whatever type
	// the secret is.
	RequesterFaultServiceOnDevAccount
	// RequesterFaultNotTheOwnerGroupOnce is a google-service-account secret owned by a group whose
	// requesters do not name that group exactly once and no person: no list, another group, a
	// second group, or a person. The secret is served to the group's members, so the list names
	// the group, beside the registered services a human-tier secret may name as well.
	RequesterFaultNotTheOwnerGroupOnce
	// RequesterFaultUserDataUnlisted is a userdata secret that carries no requesters tag. Its
	// token is a person's own prefix of the secret's bucket, so who may hold a prefix is named,
	// never left to owner and tier alone.
	RequesterFaultUserDataUnlisted
	// RequesterFaultUserDataService is a userdata secret whose requesters name a service. A
	// service's pod acts for no person, so it has no prefix, and its every release would be
	// refused.
	RequesterFaultUserDataService
)

// RequesterRule answers which condition refuses t's requesters, and RequesterFaultNone for a set
// no such condition refuses. It holds the conditions most fundamental first: the owner is neither
// a person nor a group, so no list could make the secret servable; the list names a service below
// human tier; the list does not name that owner exactly once (a group owner: that group, once,
// and no person; a person owner: that person, once, and no group); a userdata secret names no
// list, or a list that names a service; the secret is bound to a dev-<name> account and the list
// names a service, which holds for every type.
//
// The loader reads none of these apart: it reads TagRules' reason, and every fault here is the
// one reason ReasonRequestersNotOwner. The fault exists for `agent-secrets`' tagRefusal, which
// says which flag fixes the write and so must name the condition that refused it rather than
// another that happens to be true beside it — a secret owned by shared is answered for its owner
// however its list and tier read, and a list naming a service at agent tier is answered for the
// tier and not for the person it leaves out.
func RequesterRule(t TagSet) RequesterFault {
	people, services, groups := SplitRequesters(t.Requesters)
	if t.Type == TypeGoogleServiceAccount || t.Type == TypeAnthropicFederation {
		switch {
		case !ValidPersonOwner(t.Owner) && !ValidGroupOwner(t.Owner):
			return RequesterFaultOwnerNotPerson
		case len(services) > 0 && t.Tier != TierHuman:
			return RequesterFaultServiceBelowHumanTier
		case ValidGroupOwner(t.Owner) && (len(people) > 0 || len(groups) != 1 || groups[0] != t.Owner):
			return RequesterFaultNotTheOwnerGroupOnce
		case ValidPersonOwner(t.Owner) && (len(people) != 1 || people[0] != t.Owner || len(groups) > 0):
			return RequesterFaultNotTheOwnerOnce
		}
	}
	if t.Type == TypeUserData {
		switch {
		case t.Requesters == "":
			return RequesterFaultUserDataUnlisted
		case len(services) > 0:
			return RequesterFaultUserDataService
		}
	}
	if id, _, bound := strings.Cut(t.BoundAccount, "@"); bound && devServiceAccount.MatchString(id) && len(services) > 0 {
		return RequesterFaultServiceOnDevAccount
	}
	return RequesterFaultNone
}

// ErrRequestersMissing is a requesters tag that names nobody: a tag that let no one ask would
// serve the secret to no session at all, which is a mistake rather than a policy.
var ErrRequestersMissing = errors.New("requesters names at least one person or service")

// ErrRequestersComma is a requesters tag that holds a comma: its entries are separated by spaces,
// as github-owners' and BROKER_SERVICES' are, since an AWS tag value takes a space and no comma.
var ErrRequestersComma = errors.New(`requesters separates its entries with spaces, not commas ("<email> <service>")`)

// ErrRequestersEntry is a requesters entry that names neither a person, a group nor a service:
// one holding an @ that is not a lowercase email of the form a person signs in under (an
// uppercase one is refused rather than lowercased, since the tag is compared against the sign-in
// as it is written), one starting group: whose address is no lowercase email, or one naming a
// service the deployment does not register.
var ErrRequestersEntry = errors.New("requesters names people by their lowercase sign-in email, groups as group:<lowercase email>, and services by their registered name")

// ParseRequesters reads a requesters tag for a caller that holds the deployment's registered
// service list — the loader (Configuration.RegisteredServices), the one reader whose answer
// decides whether the secret is served. People are named by lowercase email, groups as
// group:<lowercase email>, and services by name, separated by white space. It refuses a comma
// anywhere (ErrRequestersComma), a list that names nobody (ErrRequestersMissing), and an entry
// that is none of them (ErrRequestersEntry). An entry starting group: is a group, read before the
// @ it holds, and its address must be a lowercase email (ValidGroupOwner); any other entry holding
// an @ is a person, and must be the lowercase email their sign-in names them by (emailPattern),
// since Evaluate compares it against record.CanonicalLogin of the session's operator; any other
// entry is a service, and must be one of services, ALWAYS, so a nil or empty list refuses every
// service entry, exactly as the owner tag already refuses a name the deployment does not register
// (Loader.secret). ParseRequesterShapes checks a service entry's shape alone, for the one caller
// that holds no registered list. It answers the entries sorted, each once and joined by single
// spaces, so a Secret holding them stays comparable, two spellings of one list are one policy,
// and the value is one an AWS tag and a Secret Manager annotation both hold.
func ParseRequesters(raw string, services []string) (string, error) {
	return parseRequesters(raw, services, true)
}

// ParseRequesterShapes reads a requesters tag for a caller that holds no registered service list:
// `agent-secrets`, which never sees BROKER_SERVICES. It is ParseRequesters in every respect but
// one — an entry naming a service is checked for a service name's shape alone
// (record.ValidService) rather than against the registered list — so the CLI refuses a malformed
// tag before it writes, and the broker's answer to the write's reread (ReasonRequestersMalformed)
// is what catches a name no deployment registers. ParseRequesters exists for the loader, which
// holds that list and must apply it.
func ParseRequesterShapes(raw string) (string, error) {
	return parseRequesters(raw, nil, false)
}

// SplitGuards answers raw, a requesters tag as the store holds it, without the two rollback guard
// entries, and whether it held each: the project tags' (RequestersRollbackGuard) and the kinds'
// (KindsRollbackGuard), each wherever it stands. The rest is answered single-spaced when raw held
// either guard, and raw unchanged when it held neither, so a tag no guard was written into reaches
// ParseRequesters exactly as the store holds it. An entry is a run of characters between white
// space, as ParseRequesters reads it, so a guard joined to another entry by a comma is no guard,
// and ParseRequesters refuses that tag for its comma. It is the one reader of the guards: the
// policy load reads the list through it, and so does `agent-secrets secret`.
func SplitGuards(raw string) (rest string, project, kinds bool) {
	fields := strings.Fields(raw)
	kept := fields[:0]
	for _, field := range fields {
		switch field {
		case RequestersRollbackGuard:
			project = true
		case KindsRollbackGuard:
			kinds = true
		default:
			kept = append(kept, field)
		}
	}
	if !project && !kinds {
		return raw, false, false
	}
	return strings.Join(kept, " "), project, kinds
}

// WithGuards answers list, a requesters tag's text ("" for none), with the guards it names after
// its entries: the project tags' guard (RequestersRollbackGuard) where project is true, for a
// secret that carries a dispatch-project or a project-channels tag, and then the kinds' guard
// (KindsRollbackGuard) where kinds is true, for one that carries a proxy or a proxy-narrowed tag.
// Each guard list already holds is taken out first (SplitGuards), so each guard is written once,
// at its place, or not at all, and the answer is single-spaced: "" for a list of no entry and no
// guard named. It is the one writer of the guards, which `agent-secrets secret` writes through.
func WithGuards(list string, project, kinds bool) string {
	rest, _, _ := SplitGuards(list)
	entries := strings.Fields(rest)
	if project {
		entries = append(entries, RequestersRollbackGuard)
	}
	if kinds {
		entries = append(entries, KindsRollbackGuard)
	}
	return strings.Join(entries, " ")
}

// parseRequesters is the one reading behind both exported functions. registered says which check
// a service entry gets: membership of services, or a service name's shape alone.
func parseRequesters(raw string, services []string, registered bool) (string, error) {
	if strings.Contains(raw, ",") {
		return "", ErrRequestersComma
	}
	var requesters []string
	for _, entry := range strings.Fields(raw) {
		switch {
		case groupEntry(entry):
			if !ValidGroupOwner(entry) {
				return "", fmt.Errorf("%w, not %q", ErrRequestersEntry, entry)
			}
		case strings.Contains(entry, "@"):
			if !emailPattern.MatchString(entry) {
				return "", fmt.Errorf("%w, not %q", ErrRequestersEntry, entry)
			}
		case registered:
			if !slices.Contains(services, entry) {
				return "", fmt.Errorf("%w, not %q: no registered service has that name", ErrRequestersEntry, entry)
			}
		default:
			if !record.ValidService(entry) {
				return "", fmt.Errorf("%w, not %q", ErrRequestersEntry, entry)
			}
		}
		requesters = append(requesters, entry)
	}
	if len(requesters) == 0 {
		return "", ErrRequestersMissing
	}
	slices.Sort(requesters)
	return strings.Join(slices.Compact(requesters), " "), nil
}

// SplitRequesters splits a requesters tag into the people, the services and the groups it names,
// each list in the order the tag holds them and all nil for a tag that names nobody. An entry
// starting group: is a group, read first, since its address holds an @; of the rest the @ is the
// whole of the test: both parsers behind the tag make every person entry a lowercase email, which
// holds one, and every service entry a service name, which holds none (ParseRequesters against
// the deployment's registered list, ParseRequesterShapes against a service name's shape alone),
// so a reader of the split needs neither alphabet and no entry can be two of them. An entry is
// answered as it was written, a group's with its group: prefix, since a tag the loader read is
// already sorted, compacted and single-spaced and a caller comparing an entry against an owner
// tag compares it as the tag writes it.
func SplitRequesters(requesters string) (people, services, groups []string) {
	for _, entry := range strings.Fields(requesters) {
		switch {
		case groupEntry(entry):
			groups = append(groups, entry)
		case strings.Contains(entry, "@"):
			people = append(people, entry)
		default:
			services = append(services, entry)
		}
	}
	return people, services, groups
}

// groupEntry reports whether entry names a group (record.GroupOf): an entry that opens with the
// group form and names no address after it is no group's, and the service branch refuses it as no
// registered service and no service name's shape.
func groupEntry(entry string) bool {
	_, ok := record.GroupOf(entry)
	return ok
}

// devServiceAccount is the id, the part before the @, of a service account the deployment binds
// to one person: it binds each person's DEV_<NAME> secret to their own dev-<name> account, whose
// token therefore goes to that person and to nobody else. RequesterRule reads it to refuse a
// service entry on such a secret's requesters list.
var devServiceAccount = regexp.MustCompile(`^dev-[a-z0-9-]+$`)
