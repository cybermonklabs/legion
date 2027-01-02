package issuekit

import ops "github.com/sjawhar/envoy/dispatchops/issues"

// ProjectNamesDescription is the text of the same name of the issue's write.
const ProjectNamesDescription = ops.ProjectNamesDescription

const AskedOfDescription = ops.LimitedAssigneeDescription + "No question is opened for or handed to a person who can't read its project: where the person in asked_of can't, or the one whom an ask without asked_of would wait on, the answer is 400 ASSIGNEE_NOT_ALLOWED and nothing is written. "
const LimitedLinkMentionDescription = "A limited member's Markdown mention of anyone outside that set does not notify them or list them in people. "
const LimitedCommentMentionDescription = ProjectNamesDescription + LimitedLinkMentionDescription + "An explicit person mention outside that set is refused with 400 MENTION_INPUT. "
const LimitedCreateDescription = "A limited member creates an issue only in a project that names them, and with a credential for some projects only in one of those. Any other project, parent or blocker is refused as one that does not exist, whether it is public or private. " +
	ops.LimitedAssigneeDescription + "A limited member's create takes no priorities: whatever advances names, up to its limit of ids, the create gives the issue no priority of its own, and the answer has advances empty and advances_revision 0. "
