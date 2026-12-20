/**
 * The words the issue page shares with the command bar: the name of each
 * property of an issue, which the page draws beside its value, and the word for a property with no
 * value. A plan's row names each field it writes, and says a value it finds empty, as the page
 * does (`features/going/plan-rows.ts`), and a block's table heads a column that is an issue's field
 * by that field's name (`features/search/blocks/block-cells.ts`). The bar loads on today's pages,
 * and no chunk of today's pages holds `page-structure.ts` or the page's word list
 * (`web/scripts/today-chunks.ts`, rule (1)), so these words live here.
 *
 * Each word is written once, here. `page-words.ts` declares them among the page's own words:
 * `UNASKED_SOURCES` holds `PROPERTY_LABELS`, and `CONTROL_LABELS.none` is `NO_VALUE_WORD`, so
 * `DECLARED_WORDS` holds both.
 *
 * This module is data. It holds no React, touches no DOM and imports nothing, so no module of the
 * page's model or of its word list comes with it onto today's pages. Its table is made with
 * `Object.freeze`, which freezes it whole, since every value it holds is a string.
 */

/**
 * The name of every property the page draws beside its value, in the identity block and in the
 * panel's sections: the fewest plain words that read on their own, because the value beside it
 * is the author's and carries `AUTHOR_TEXT_ATTRIBUTE`.
 */
export const PROPERTY_LABELS = Object.freeze({
  /** The priorities the issue advances, its own and those an issue above it states
   *  (dispatch://INFRA-2947 R4, R16), which the panel's Development section draws with the
   *  control that adds and removes one (dispatch://INFRA-1196 R13). */
  advances: "Advances",
  /** The documents of the issue a reviewer approves, each with how it stands and why a
   *  reviewer sent it back (R13, R31): Details' row of the approval steps and their reasons. */
  approval: "Approval",
  assignee: "Assignee",
  /** The issues this one waits on (`blocked_by`). */
  blocked_by: "Blocked by",
  /** The issues that wait on this one: the other direction of `blocked_by`, which Dispatch
   *  reads as the references of kind `blocked_by` that point at the issue. */
  blocks: "Blocks",
  /** Who is working the issue, which is not where its messages go. */
  claim: "Claimed by",
  /** Everyone who worked the issue, running or not, which the panel opens on request. */
  collaborators: "Collaborators",
  components: "Components",
  /** The day the issue is due, a day of the calendar (`due_date`), which a row of Details draws
   *  beside Blocked by (`DueDateControl`). */
  due_date: "Due date",
  /** The issue's links out of Dispatch other than a pull request. */
  external_links: "Links",
  /** Every document and file of the issue, each opening its own address (R13). */
  files: "Files and documents",
  /** The heading of the panel's facts of the node the reader's focus is on (R12). A node is a
   *  row to the reader, the word the tree's own keys use (`useTreeKeymap.ts`). */
  focused_node: "The row you are on",
  labels: "Labels",
  opened_by: "Opened by",
  parent: "Parent",
  priority: "Priority",
  /** The issue's pull requests, each with its state (R13). */
  pull_request: "Pull request",
  referenced_by: "Referenced by",
  repository: "Repository",
  /** Where a message on this issue goes, said rather than named (R11). */
  route: "Messages go to",
  status: "Status",
  subscribers: "Subscribers",
  /** The checklist of the issue's spec, its Markdown task list: how many of its items are
   *  checked, which the header drew as a chip before Details held it (R13). */
  tasks: "Checklist",
  /** The issue's own title, which the identity block draws as itself; the name is what the
   *  shell's indicator calls a write of it. */
  title: "Title",
  /** The header's count of what waits on the reader, and the indicator of whose turn the issue
   *  is when nothing waits on them (R13). */
  waiting_on_agents: "Waiting on agents",
  waiting_on_you: "Waiting on you",
} as const);

/** The word for a property with no value: what a row of Details says of a property the issue has
 *  no value for (`CONTROL_LABELS.none` of `page-words.ts`, dispatch://INFRA-1196 R13), and what a
 *  plan's row says of a value it finds empty or clears (`plan-rows.ts`' `valueWords`). */
export const NO_VALUE_WORD = "None";
