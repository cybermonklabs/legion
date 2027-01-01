package issuekit

const ProjectNamesDescription = "A limited member can name only themselves, the project owner, and people who wrote, acted, or were named on items the member can read in the project. "
const LimitedAssigneeDescription = ProjectNamesDescription + "Other emails are refused with 400 ASSIGNEE_NOT_ALLOWED. "
const LimitedLinkMentionDescription = "A limited member's Markdown mention of anyone outside that set does not notify them or list them in people. "
const LimitedCommentMentionDescription = ProjectNamesDescription + LimitedLinkMentionDescription + "An explicit person mention outside that set is refused with 400 MENTION_INPUT. "
const LimitedPrioritiesDescription = "A limited member reads advances empty and advances_revision 0, and their write leaves the issue's advances as they are, whatever priorities or revision it names. "
const LimitedCreatePrioritiesDescription = "A limited member's new issue has no priorities of its own in advances, whatever the create names. "
