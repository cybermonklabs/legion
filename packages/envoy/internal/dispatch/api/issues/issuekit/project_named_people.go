package issuekit

const ProjectNamesDescription = "A limited member can name only themselves, the project owner, and people who wrote, acted, or were named on items the member can read in the project. "
const LimitedAssigneeDescription = ProjectNamesDescription + "Other emails are refused with 400 ASSIGNEE_NOT_ALLOWED. "
const AskedOfDescription = LimitedAssigneeDescription + "No question is opened for or handed to a person who can't read its project: where the person in asked_of can't, or the one whom an ask without asked_of would wait on, the answer is 400 ASSIGNEE_NOT_ALLOWED and nothing is written. "
const LimitedLinkMentionDescription = "A limited member's Markdown mention of anyone outside that set does not notify them or list them in people. "
const LimitedCommentMentionDescription = ProjectNamesDescription + LimitedLinkMentionDescription + "An explicit person mention outside that set is refused with 400 MENTION_INPUT. "
const LimitedCreateDescription = "A limited member creates an issue only in a project that names them, and with a credential for some projects only in one of those. Any other project, parent or blocker is refused as one that does not exist, whether it is public or private. " +
	LimitedAssigneeDescription + "A limited member's create takes no priorities: whatever advances names, up to its limit of ids, the create gives the issue no priority of its own, and the answer has advances empty and advances_revision 0. "
const LimitedPrioritiesDescription = "A limited member reads advances empty and advances_revision 0, and their write leaves the issue's advances as they are, whatever priorities or revision it names. "
const LimitedRouteDescription = "A limited member, or an agent of theirs, can make only an agent the route whose login names the issue's project, or a role whose name gives a project that they see. Any other route, an id or a role that nobody has included, is refused alike with 400 ROUTE_INVALID, unless the issue has that route already. "
const LimitedRepositoryDescription = "A limited member can name only the default repository of a project that they see, or the repository that the issue has already, by itself or from its parent. " +
	"That holds for repo, for external and for each new link to a pull request or an issue of GitHub's in external_links, and for what a dry run previews. Any other repository, one that doesn't exist included, is refused alike with 400 INVALID_ISSUE, and nothing is written: " +
	"a full member of the project can set it. What the issue has already may be sent again. "
