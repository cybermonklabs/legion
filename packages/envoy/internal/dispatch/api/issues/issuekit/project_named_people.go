package issuekit

import askops "github.com/sjawhar/envoy/dispatchops/asks"

const ProjectNamesDescription = askops.ProjectNamesDescription
const LimitedAssigneeDescription = askops.LimitedAssigneeDescription
const AskedOfDescription = askops.AskedOfDescription
const LimitedLinkMentionDescription = "A limited member's Markdown mention of anyone outside that set does not notify them or list them in people. "
const LimitedCommentMentionDescription = ProjectNamesDescription + LimitedLinkMentionDescription + "An explicit person mention outside that set is refused with 400 MENTION_INPUT. "
const LimitedPrioritiesDescription = "A limited member reads advances empty and advances_revision 0, and their write leaves the issue's advances as they are, whatever priorities or revision it names. "
const LimitedRouteDescription = "A limited member, or an agent of theirs, can make only an agent the route whose login names the issue's project, or a role whose name gives a project that they see. Any other route, an id or a role that nobody has included, is refused alike with 400 ROUTE_INVALID, unless the issue has that route already. "
