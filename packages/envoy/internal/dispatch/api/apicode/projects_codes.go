package apicode

import (
	"net/http"
)

var (
	InvalidProject = both("INVALID_PROJECT", http.StatusBadRequest)
)

var (
	ProjectExists   = both("PROJECT_EXISTS", http.StatusConflict)
	ProjectNotFound = both("PROJECT_NOT_FOUND", http.StatusNotFound)
	// ProjectScope refuses a write the caller's credential does not cover: an object of another
	// project, or one the scope check could not resolve to the caller's own.
	ProjectScope = both("PROJECT_SCOPE", http.StatusForbidden)
	// ProjectScopeDeployment refuses a project-scoped caller a write that belongs to the
	// deployment rather than to any one project.
	ProjectScopeDeployment = both("PROJECT_SCOPE_DEPLOYMENT", http.StatusForbidden)
)

var (
	// ProjectAccessInput refuses an access write that names neither an owner nor a visibility, a
	// visibility that is neither public nor private, or a person by no email.
	ProjectAccessInput = both("PROJECT_ACCESS_INPUT", http.StatusBadRequest)
	// ProjectOwnerRequired refuses an access write by a caller who sees the project and is neither
	// an administrator (DISPATCH_ADMINS) nor its owner while a full member.
	ProjectOwnerRequired = both("PROJECT_OWNER_REQUIRED", http.StatusForbidden)
	// OwnerNotAllowed refuses a transfer to a new owner who is no full member who has signed in.
	OwnerNotAllowed = both("OWNER_NOT_ALLOWED", http.StatusBadRequest)
	// AccessListFull refuses a person added to an access list that names its most already.
	AccessListFull = both("ACCESS_LIST_FULL", http.StatusConflict)
	// MachineLoginApprovalInFlight refuses a removal from an access list that owes the person's
	// machine logins a revocation while an approval of theirs is being relayed to the secrets
	// broker (store.ErrMachineLoginApprovalInFlight); the removal is tried again.
	MachineLoginApprovalInFlight = both("MACHINE_LOGIN_APPROVAL_IN_FLIGHT", http.StatusConflict)
	// AdminRequired refuses a member route to a caller who acts for no administrator.
	AdminRequired = both("ADMIN_REQUIRED", http.StatusForbidden)
	// MemberInput refuses a member write naming a person by no email, or a kind that is neither
	// full nor restricted.
	MemberInput = both("MEMBER_INPUT", http.StatusBadRequest)
	// MemberNotFound is a member write naming an email nobody has signed in with.
	MemberNotFound = both("MEMBER_NOT_FOUND", http.StatusNotFound)
	// MemberOwns refuses making a person restricted while they own a project or an access group,
	// since only a full member owns one.
	MemberOwns = both("MEMBER_OWNS", http.StatusConflict)
	// AccessAccountRequired refuses an access answer to a caller that is no verified service
	// account DISPATCH_ACCESS_ACCOUNTS names.
	AccessAccountRequired = both("ACCESS_ACCOUNT_REQUIRED", http.StatusForbidden)
	// PrivacyStoreRequired refuses a privacy-state read or acknowledgement from a caller that is
	// not a listed privacy store, or an acknowledgement for a store other than the caller's own.
	PrivacyStoreRequired = both("PRIVACY_STORE_REQUIRED", http.StatusForbidden)
	// PrivacyRevisionStale refuses an acknowledgement whose revision is not the project's latest
	// privacy preparation in the preparing state.
	PrivacyRevisionStale = both("PRIVACY_REVISION_STALE", http.StatusConflict)
)

var (
	// PrivateSwitchUnavailable refuses every switch of a project to private, which no release
	// before E6b's makes.
	PrivateSwitchUnavailable = both("PRIVATE_SWITCH_UNAVAILABLE", http.StatusConflict)
	// RestrictedMemberUnavailable refuses every making of a person into a restricted member, which
	// no release before E6b's makes.
	RestrictedMemberUnavailable = both("RESTRICTED_MEMBER_UNAVAILABLE", http.StatusConflict)
)

var (
	// ProjectRepositoryReaderRequired refuses GET /api/v2/access/projects/{key}/repositories, a
	// row served at /api/v2 alone whose answer names a private project's repositories, to an
	// authenticated caller other than a verified service-account token whose subject
	// DISPATCH_PROJECT_REPOSITORY_READERS lists. The rule is the api package's
	// listsServiceAccount (project_repositories.go).
	ProjectRepositoryReaderRequired = v2Only("PROJECT_REPOSITORY_READER_REQUIRED", http.StatusForbidden)
)
