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

	ProjectScope = both("PROJECT_SCOPE", http.StatusForbidden)

	ProjectScopeDeployment = both("PROJECT_SCOPE_DEPLOYMENT", http.StatusForbidden)
)

var (
	ProjectAccessInput = both("PROJECT_ACCESS_INPUT", http.StatusBadRequest)

	ProjectOwnerRequired = both("PROJECT_OWNER_REQUIRED", http.StatusForbidden)

	OwnerNotAllowed = both("OWNER_NOT_ALLOWED", http.StatusBadRequest)

	AccessListFull = both("ACCESS_LIST_FULL", http.StatusConflict)

	// MachineLoginApprovalInFlight means the removal could not take the person's machine-login
	// approval lock. Retry the removal, under a new Idempotency-Key if the request was keyed.
	MachineLoginApprovalInFlight = both("MACHINE_LOGIN_APPROVAL_IN_FLIGHT", http.StatusConflict)

	AdminRequired = both("ADMIN_REQUIRED", http.StatusForbidden)

	MemberInput = both("MEMBER_INPUT", http.StatusBadRequest)

	MemberNotFound = both("MEMBER_NOT_FOUND", http.StatusNotFound)
	// MemberOwns refuses making a person restricted while they own a project or an access group,
	// since only a full member owns one.
	MemberOwns = both("MEMBER_OWNS", http.StatusConflict)

	AccessAccountRequired = both("ACCESS_ACCOUNT_REQUIRED", http.StatusForbidden)
	// PrivacyStoreRequired refuses a privacy-state read or acknowledgement from a caller that is
	// not a listed privacy store, or an acknowledgement for a store other than the caller's own.
	PrivacyStoreRequired = both("PRIVACY_STORE_REQUIRED", http.StatusForbidden)
	// PrivacyRevisionStale refuses an acknowledgement whose revision is not the project's latest
	// privacy preparation in the preparing state.
	PrivacyRevisionStale = both("PRIVACY_REVISION_STALE", http.StatusConflict)
)

var (
	PrivateSwitchUnavailable = both("PRIVATE_SWITCH_UNAVAILABLE", http.StatusConflict)

	RestrictedMemberUnavailable = both("RESTRICTED_MEMBER_UNAVAILABLE", http.StatusConflict)
)

var (
	ProjectRepositoryReaderRequired = v2Only("PROJECT_REPOSITORY_READER_REQUIRED", http.StatusForbidden)
)
