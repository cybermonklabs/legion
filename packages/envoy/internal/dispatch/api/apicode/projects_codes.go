package apicode

import (
	"net/http"
)

var (
	InvalidProject = both("INVALID_PROJECT", http.StatusBadRequest, "A project key the request names is malformed, or the project's input is invalid.")
)

var (
	ProjectExists   = both("PROJECT_EXISTS", http.StatusConflict, "A project with this key already exists, or a delivery-rank setting is already stored for the key.")
	ProjectNotFound = both("PROJECT_NOT_FOUND", http.StatusNotFound, "No project has the key the request names, or the caller cannot see it.")

	ProjectScope = both("PROJECT_SCOPE", http.StatusForbidden, "The credential names a project and the request falls outside it: for example the write belongs to a project the credential does not cover or to none, or the request lists Legion admission blocks.")

	ProjectScopeDeployment = both("PROJECT_SCOPE_DEPLOYMENT", http.StatusForbidden, "The credential names a project, and the write belongs to the deployment rather than to a project.")
)

var (
	ProjectAccessInput = v2Only("PROJECT_ACCESS_INPUT", http.StatusBadRequest, "An access write names neither an owner nor a visibility, a visibility other than public or private, or a person by no email.")

	ProjectOwnerRequired = v2Only("PROJECT_OWNER_REQUIRED", http.StatusForbidden, "Only the project's owner, as a full member, or an administrator of this Dispatch changes who may see the project.")

	OwnerNotAllowed = v2Only("OWNER_NOT_ALLOWED", http.StatusBadRequest, "The new owner is not a full member who has signed in.")

	AccessListFull = v2Only("ACCESS_LIST_FULL", http.StatusConflict, "The access list already names as many people as it holds.")

	// MachineLoginApprovalInFlight means the removal could not take the person's machine-login
	// approval lock. Retry the removal, under a new Idempotency-Key if the request was keyed.
	MachineLoginApprovalInFlight = v2Only("MACHINE_LOGIN_APPROVAL_IN_FLIGHT", http.StatusConflict, "The removal could not take the person's machine-login approval lock, which another write about the same person holds. Retry the removal, under a new Idempotency-Key if it was keyed.")

	AdminRequired = both("ADMIN_REQUIRED", http.StatusForbidden, "The route is an administrator's, and the caller is not an administrator of this Dispatch signed in as themselves rather than through an agent's credential.")

	MemberInput = v2Only("MEMBER_INPUT", http.StatusBadRequest, "A member write names a person by no email, or a kind other than full or restricted.")

	MemberNotFound = v2Only("MEMBER_NOT_FOUND", http.StatusNotFound, "Nobody has signed in with the email the member write names.")
	// MemberOwns refuses making a person restricted while they own a project or an access group,
	// since only a full member owns one.
	MemberOwns = v2Only("MEMBER_OWNS", http.StatusConflict, "The person owns a project or an access group, and only a full member owns one, so they are not made restricted.")

	AccessAccountRequired = both("ACCESS_ACCOUNT_REQUIRED", http.StatusForbidden, "Only a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names reads the access answers.")
	PrivacyStoreRequired  = v2Only("PRIVACY_STORE_REQUIRED", http.StatusForbidden, "The caller is not a listed privacy store, or acknowledges for a store other than its own.")
	PrivacyRevisionStale  = v2Only("PRIVACY_REVISION_STALE", http.StatusConflict, "The revision is not the project's newest switch to private.")
)

var (
	PrivateSwitchUnavailable = v2Only("PRIVATE_SWITCH_UNAVAILABLE", http.StatusConflict, "This Dispatch does not let the project be made private: DISPATCH_PRIVATE_SWITCH does not name it, or Dispatch signs in to NATS as a static user and so cannot tell Envoy which projects are private.")
	// PrivateListBehind follows a switch that stands, so it is no 5xx: a client repeats a keyed write
	// after one of those, and that repeat would read as done.
	PrivateListBehind = v2Only("PRIVATE_LIST_BEHIND", http.StatusConflict, "The project is private, but Envoy's list of private projects does not hold it yet. Dispatch goes on adding it. Send the switch to private again, under a new Idempotency-Key if it was keyed, to learn whether the list holds it.")
	// PrivateStoreBehind follows a switch that stands too.
	PrivateStoreBehind = v2Only("PRIVATE_STORE_BEHIND", http.StatusConflict, "The project is private, but its session database has not confirmed yet that it is closed to others. It keeps trying. Send the switch to private again, under a new Idempotency-Key if it was keyed, to learn whether it has.")

	// PrivateListAndStoreBehind is PrivateListBehind and PrivateStoreBehind at once. It is a code of its own because a
	// repeat of a kept refusal can keep nothing of it but its code.
	PrivateListAndStoreBehind = v2Only("PRIVATE_LIST_AND_STORE_BEHIND", http.StatusConflict, "The project is private, but neither Envoy's list of private projects nor the project's session database has confirmed it yet. Both keep trying. Send the switch to private again, under a new Idempotency-Key if it was keyed, to learn whether they have.")

	RestrictedMemberUnavailable = v2Only("RESTRICTED_MEMBER_UNAVAILABLE", http.StatusConflict, "Making a person a restricted member is not available in this release.")
)

var (
	ProjectRepositoryReaderRequired = v2Only("PROJECT_REPOSITORY_READER_REQUIRED", http.StatusForbidden, "Only a verified service-account token whose subject and issuer DISPATCH_PROJECT_REPOSITORY_READERS names reads a project's repositories.")
)
