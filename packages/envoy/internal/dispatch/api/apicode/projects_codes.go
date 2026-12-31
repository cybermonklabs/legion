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
	ProjectAccessInput = both("PROJECT_ACCESS_INPUT", http.StatusBadRequest, "An access write names neither an owner nor a visibility, a visibility other than public or private, or a person by no email.")

	ProjectOwnerRequired = both("PROJECT_OWNER_REQUIRED", http.StatusForbidden, "Only the project's owner, as a full member, or an administrator of this Dispatch changes who may see the project.")

	OwnerNotAllowed = both("OWNER_NOT_ALLOWED", http.StatusBadRequest, "The new owner is not a full member who has signed in.")

	AccessListFull = both("ACCESS_LIST_FULL", http.StatusConflict, "The access list already names as many people as it holds.")

	// MachineLoginApprovalInFlight means the removal could not take the person's machine-login
	// approval lock. Retry the removal, under a new Idempotency-Key if the request was keyed.
	MachineLoginApprovalInFlight = both("MACHINE_LOGIN_APPROVAL_IN_FLIGHT", http.StatusConflict, "The removal could not take the person's machine-login approval lock, which another write about the same person holds. Retry the removal, under a new Idempotency-Key if it was keyed.")

	AdminRequired = both("ADMIN_REQUIRED", http.StatusForbidden, "The route is an administrator's, and the caller is not an administrator of this Dispatch signed in as themselves rather than through an agent's credential.")

	MemberInput = both("MEMBER_INPUT", http.StatusBadRequest, "A member write names a person by no email, or a kind other than full or restricted.")

	MemberNotFound = both("MEMBER_NOT_FOUND", http.StatusNotFound, "Nobody has signed in with the email the member write names.")
	// MemberOwns refuses making a person restricted while they own a project or an access group,
	// since only a full member owns one.
	MemberOwns = both("MEMBER_OWNS", http.StatusConflict, "The person owns a project or an access group, and only a full member owns one, so they are not made restricted.")

	AccessAccountRequired = both("ACCESS_ACCOUNT_REQUIRED", http.StatusForbidden, "Only a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names reads the access answers.")
	PrivacyStoreRequired  = both("PRIVACY_STORE_REQUIRED", http.StatusForbidden, "The caller is not a listed privacy store, or acknowledges for a store other than its own.")
	PrivacyRevisionStale  = both("PRIVACY_REVISION_STALE", http.StatusConflict, "The revision is not the project's open privacy preparation.")
)

var (
	PrivateSwitchUnavailable  = both("PRIVATE_SWITCH_UNAVAILABLE", http.StatusConflict, "The switch of a project to private is not turned on in this Dispatch.")
	PrivateSwitchRowRules     = both("PRIVATE_SWITCH_ROW_RULES", http.StatusConflict, "The database's row rules are off or cannot judge each table, so no project can become private.")
	PrivateSwitchSlackChannel = both("PRIVATE_SWITCH_SLACK_CHANNEL", http.StatusConflict, "Another private project lists one of the project's Slack channels.")

	RestrictedMemberUnavailable = both("RESTRICTED_MEMBER_UNAVAILABLE", http.StatusConflict, "Making a person a restricted member is not available in this release.")
)

var (
	// AccessListLocked means that the list could get no number, since a transaction that changes who
	// may see a project is still open. Ask again: the database ends one that is left open.
	AccessListLocked = v2Only("ACCESS_LIST_LOCKED", http.StatusServiceUnavailable, "A transaction that changes who may see a project is still open, so the access list has no number yet. Ask again.")

	AccessListUnavailable = v2Only("ACCESS_LIST_UNAVAILABLE", http.StatusServiceUnavailable, "This Dispatch keeps no access list, another server's pass over it has not ended, or this server is stopping.")
)

var (
	ProjectRepositoryReaderRequired = v2Only("PROJECT_REPOSITORY_READER_REQUIRED", http.StatusForbidden, "Only a verified service-account token whose subject and issuer DISPATCH_PROJECT_REPOSITORY_READERS names reads a project's repositories.")
)
