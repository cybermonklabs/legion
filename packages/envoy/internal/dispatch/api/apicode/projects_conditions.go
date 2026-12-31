package apicode

var (
	ProjectMissing = Condition{"project missing"}
)

var (
	// BodyProjectMalformed is a project a request's body names that is no project key: POST
	// /api/v2/going-requests.
	BodyProjectMalformed = Condition{"body project malformed"}
)

var (
	// ProjectInputInvalid is a project's key, name, default assignee, gated steps or default
	// repository the write refuses, or a patch that names none of them.
	ProjectInputInvalid = Condition{"project input invalid"}
	// ProjectKeyHeld is a project's key another project has.
	ProjectKeyHeld = Condition{"project key held"}
)

var (
	// QueryProjectMalformed is a project a request's query names that is no project key: the
	// project filter of GET /api/v2/nodes, /search-results and /related-check-stats.
	QueryProjectMalformed = Condition{"query project malformed"}
)

var (
	// DeploymentMemberScoped is a body member that belongs to the deployment rather than to a
	// project, written by a credential scoped to one project through a row whose own class is a
	// project's write: PATCH /api/v2/projects/{key}'s default_repository. A row whose whole write
	// belongs to the deployment is refused the same code in front of its handler, from its class.
	DeploymentMemberScoped = Condition{"deployment member written under a project scope"}
)

var (
	// CallerReadsNoProjectRepositories is a read of a project's repositories by an authenticated
	// caller that is no listed reader: GET /api/v2/access/projects/{key}/repositories. The
	// route's caller rule (callerProjectRepositoryReader) decides it in front of every layer that
	// reads the request.
	CallerReadsNoProjectRepositories = Condition{"caller reads no project repositories"}
)

var (
	// AccessInputInvalid is an access write naming neither an owner nor a visibility, a visibility
	// that is neither public nor private, or a person by no email.
	AccessInputInvalid = Condition{"project access input invalid"}
	// AccessNotOwned is an access write by a caller who is neither an administrator nor the
	// project's owner, each a full member.
	AccessNotOwned = Condition{"project access written by neither its owner nor an administrator"}
	// AccessOwnerNotAllowed is a transfer to an owner who is no full member who has signed in.
	AccessOwnerNotAllowed = Condition{"new project owner no full member"}
	// DefaultAssigneeNotOwner is a project create, of a key no project holds, whose default assignee,
	// who becomes its owner, is no full member who has signed in: a login nobody has signed in with
	// and a restricted member's are one condition, whose one answer does not tell them apart (GET
	// /api/v1/users, which lists everyone who has signed in, does).
	DefaultAssigneeNotOwner = Condition{"default assignee no full member who has signed in"}
	// AccessListAtCapacity is a person added to an access list that names its most already.
	AccessListAtCapacity = Condition{"project access list full"}
	// MachineApprovalPending is a removal that owes a person's machine logins a revocation while an
	// approval of theirs is being relayed to the secrets broker.
	MachineApprovalPending = Condition{"machine login approval in flight during an access removal"}
	// AdminMissing is a member route called by a person who is no administrator.
	AdminMissing = Condition{"caller no administrator"}
	// MemberInputInvalid is a member write naming a person by no email, or a kind that is neither
	// full nor restricted.
	MemberInputInvalid = Condition{"member input invalid"}
	// MemberUnknown is a member write naming an email nobody has signed in with.
	MemberUnknown = Condition{"member nobody signed in as"}
	// MemberStillOwns is a person made restricted while they own a project or an access group.
	MemberStillOwns = Condition{"member still owns a project or a group"}
	// AccessAccountMissing is an access answer read by a caller that is no verified service
	// account DISPATCH_ACCESS_ACCOUNTS names.
	AccessAccountMissing   = Condition{"caller no access account"}
	AccessListChallenge    = Condition{"access list question without a challenge"}
	AccessListHeld         = Condition{"open transaction that changes who may see a project"}
	AccessListNotAnswered  = Condition{"no access list kept, its pass held by another server, or the server stopping"}
	PrivacyStoreMissing    = Condition{"caller is not a listed privacy store or does not represent the named store"}
	PrivacyRevisionNotOpen = Condition{"revision is not the project's open privacy preparation"}
	// AccessPersonMissing is a read of a person's access answer that names no person.
	AccessPersonMissing = Condition{"access answer names no person"}
)

var (
	// PrivateSwitchOff is a switch of a project to private where DISPATCH_PRIVATE_SWITCH is not on.
	PrivateSwitchOff = Condition{"switch to private not turned on"}
	// PrivateSwitchRules is a switch of a project to private while the database's row rules are off
	// or cannot judge each table.
	PrivateSwitchRules = Condition{"switch to private without the row rules"}
	// PrivateSwitchChannel is a switch to private of a project one of whose Slack channels another
	// private project lists.
	PrivateSwitchChannel = Condition{"switch to private with another private project's Slack channel"}
	// RestrictedMemberOff is a person made a restricted member, refused in every release before
	// E6b's.
	RestrictedMemberOff = Condition{"restricted member not available"}
)
