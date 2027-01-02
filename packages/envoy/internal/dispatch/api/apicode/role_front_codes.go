package apicode

import "net/http"

var (
	// GroupSetStale refuses a route only an administrator reaches under DISPATCH_ROLE_FRONT=enforce
	// while Dispatch holds no group set read from Google Workspace in the last 15 minutes, so it
	// does not know who the administrators are.
	GroupSetStale = v2Only("GROUP_SET_STALE", http.StatusServiceUnavailable, "DISPATCH_ROLE_FRONT is enforce and Dispatch holds no group set that Google Workspace was read for in the last 15 minutes, so it does not know who the administrators are. Try again once the role front's feed has sent a newer set.")

	// GroupSetterRequired refuses PUT /api/internal/groups to every caller but a verified
	// service-account token that the role front gave the role group-set.
	GroupSetterRequired = internalOnly("GROUP_SETTER_REQUIRED", http.StatusForbidden, "Only a verified service-account token that the role front gave the role group-set, under DISPATCH_ROLE_FRONT=enforce, sends the group set.")

	// GroupsBody refuses a group set that is not one JSON object giving as_of and groups once each.
	GroupsBody = internalOnly("GROUPS_BODY", http.StatusBadRequest, `The body is not one JSON object that gives each of its two keys once: {"as_of": the RFC 3339 time Google Workspace was read, "groups": {"<group address>": ["<member address>", ...], ...}}.`)

	// GroupAddressInvalid refuses a group set that names a group of another domain than
	// DISPATCH_ROLE_GROUP's, a group whose local part makes no group name, or a member by no email.
	GroupAddressInvalid = internalOnly("GROUP_ADDRESS_INVALID", http.StatusBadRequest, "A group of the set is not an address of DISPATCH_ROLE_GROUP's domain whose local part makes a group name, or a member is no email.")

	// GroupNamedTwice refuses a group set that names one group twice, in one spelling or in two.
	GroupNamedTwice = internalOnly("GROUP_NAMED_TWICE", http.StatusBadRequest, "The set names one group twice.")

	// GroupMembersNull refuses a group set that gives a group's members as null.
	GroupMembersNull = internalOnly("GROUP_MEMBERS_NULL", http.StatusBadRequest, "The set gives a group's members as null; a group with no member is [].")

	// GroupsAsOfAhead refuses a group set read more than a minute past Dispatch's clock.
	GroupsAsOfAhead = internalOnly("GROUPS_AS_OF_AHEAD", http.StatusBadRequest, "The set's as_of is more than a minute past Dispatch's clock; a set is read before it is sent.")

	// GroupsOutdated refuses a group set whose as_of is not after that of the set Dispatch holds.
	GroupsOutdated = internalOnly("GROUPS_OUTDATED", http.StatusConflict, "Dispatch holds a set that Google Workspace was read for at or after this set's as_of, which held_as_of gives; nothing was written.")
)

var (
	// GroupSetAged is an administrator's route while Dispatch holds no group set read in the last
	// 15 minutes under DISPATCH_ROLE_FRONT=enforce.
	GroupSetAged = Condition{"group set aged"}
	// GroupSetterMissing is PUT /api/internal/groups by a caller without the role group-set.
	GroupSetterMissing = Condition{"group setter missing"}
	// GroupsBodyMalformed is a group set that is not one JSON object giving as_of and groups once.
	GroupsBodyMalformed = Condition{"groups body malformed"}
	// GroupAddressRefused is a group of another domain, a local part that makes no group name, or a
	// member by no email.
	GroupAddressRefused = Condition{"group address refused"}
	// GroupRepeated is a group the set names twice.
	GroupRepeated = Condition{"group repeated"}
	// GroupMembersMissing is a group whose members the set gives as null.
	GroupMembersMissing = Condition{"group members missing"}
	// GroupsReadAhead is a set read more than a minute past Dispatch's clock.
	GroupsReadAhead = Condition{"groups read ahead"}
	// GroupsNotNewer is a set whose as_of is not after the held set's.
	GroupsNotNewer = Condition{"groups not newer"}
)
