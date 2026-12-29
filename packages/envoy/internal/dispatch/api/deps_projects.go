package api

type projectsDeps struct {
	// Admins are the deployment's administrators (cmd/dispatch: DISPATCH_ADMINS), each a lowercase
	// email: one signed in as themselves lists the members and sets a member's kind (members.go),
	// and reads and changes every project's access record (routeRow.AdminsReach,
	// project_access.go), though none of a private project's content its list does not give them;
	// an agent's credential acting for one is held to its own list (adminReaches). Empty names
	// nobody.
	Admins []string
	// AccessAccounts are the verified service-account tokens that read the project and person
	// access answers the secrets broker reads, each a subject bound to its issuer (cmd/dispatch:
	// DISPATCH_ACCESS_ACCOUNTS; access_answer.go, servesServiceToken). Empty names none, and those
	// routes admit no caller.
	AccessAccounts []ServiceSubject
	// PrivacyStores maps verified service-account pairs to the stores they represent.
	PrivacyStores PrivacyStores
	// ProjectRepositoryReaders are the verified service-account tokens that may read
	// GET /api/v2/access/projects/{key}/repositories, each a subject bound to its issuer
	// (cmd/dispatch: DISPATCH_PROJECT_REPOSITORY_READERS; listsServiceAccount). Empty refuses
	// every caller.
	ProjectRepositoryReaders []ServiceSubject
	// SessionMoveConsumers are the service accounts that may consume or record a session move
	// assignment, each a subject bound to its issuer. Empty refuses every caller.
	SessionMoveConsumers   []ServiceSubject
	ExclusionRosterReaders map[string]string
	// WorkspaceAddress reports which addresses must sign in through the configured Google domain.
	WorkspaceAddress func(email string) bool
	// PasskeyLinksAvailable allows an administrator to admit a restricted member by passkey.
	PasskeyLinksAvailable bool
}

type ProjectsDepsInput struct {
	// Admins and AccessAccounts are DISPATCH_ADMINS and DISPATCH_ACCESS_ACCOUNTS; see Deps.
	Admins         []string
	AccessAccounts []ServiceSubject
	// PrivacyStores is the configured service-account-to-store list. See Deps.
	PrivacyStores PrivacyStores
	// ProjectRepositoryReaders is DISPATCH_PROJECT_REPOSITORY_READERS. See
	// Deps.ProjectRepositoryReaders.
	ProjectRepositoryReaders []ServiceSubject
	// SessionMoveConsumers is DISPATCH_SESSION_MOVE_CONSUMERS. See Deps.SessionMoveConsumers.
	SessionMoveConsumers   []ServiceSubject
	ExclusionRosterReaders map[string]string
	WorkspaceAddress       func(email string) bool
	PasskeyLinksAvailable  bool
}
