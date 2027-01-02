package issuekit

import ops "github.com/sjawhar/envoy/dispatchops/issues"

// ProjectNamesDescription is the text of the same name of the issue's write.
const ProjectNamesDescription = ops.ProjectNamesDescription

const AskedOfDescription = ops.LimitedAssigneeDescription + "No question is opened for or handed to a person who can't read its project: where the person in asked_of can't, or the one whom an ask without asked_of would wait on, the answer is 400 ASSIGNEE_NOT_ALLOWED and nothing is written. "
const LimitedLinkMentionDescription = "A limited member's Markdown mention of anyone outside that set does not notify them or list them in people. "
const LimitedCommentMentionDescription = ProjectNamesDescription + LimitedLinkMentionDescription + "An explicit person mention outside that set is refused with 400 MENTION_INPUT. "
