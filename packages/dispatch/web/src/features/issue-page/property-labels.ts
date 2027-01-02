import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";

export const PROPERTY_LABELS = Object.freeze({
  advances: "Advances",
  approval: "Approval",
  assignee: "Assignee",
  blocked_by: DISPATCH_NAMES.needs,
  blocks: DISPATCH_NAMES.needed_by,
  claim: "Claimed by",
  collaborators: "Collaborators",
  components: "Components",
  due_date: "Due date",
  external_links: "Links",
  files: "Artifacts",
  focused_node: "The row you are on",
  labels: "Labels",
  opened_by: "Opened by",
  parent: "Parent",
  priority: DISPATCH_NAMES.priority_level,
  pull_request: "Pull request",
  referenced_by: "Referenced by",
  repository: "Repository",
  route: "Messages go to",
  status: "Status",
  subscribers: "Subscribers",
  tasks: "Checklist",
  title: "Title",
  waiting_on_agents: "Waiting on agents",
  waiting_on_you: DISPATCH_NAMES.waiting_on_you,
} as const);

export const NO_VALUE_WORD = "None";
