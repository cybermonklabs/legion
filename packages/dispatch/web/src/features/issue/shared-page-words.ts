/**
 * The words of the new issue page's list (`features/issue-page/page-words.ts` and
 * `page-structure.ts`) that today's issue page says too, through the header, the sidebar and the
 * controls both pages draw. Each table holds the keys that a module of today's pages reads from
 * one table of that list, and is named for it: `SHARED_CONTROL_LABELS` holds those of
 * `CONTROL_LABELS`. Today's modules read the words here. The new page's joined tables take
 * these values in at their declaration positions, preserving the order of the page's phrases.
 *
 * Both issue pages say these words. They are here, in a file of data that imports nothing,
 * because a chunk of today's pages may hold this file and holds nothing of the new page's word
 * list (`web/scripts/today-chunks.ts`, rule 1). Each table is frozen with its nested tables, as
 * the list's `freeze` freezes its own.
 */

/** The names of the properties the sidebar draws beside their values (`IssueSidebarGroups.tsx`),
 *  the name of the list of who worked the issue
 *  (`features/issue-page/IssueCollaboratorList.tsx`) and that of Referenced by's control
 *  (`features/issue-page/details-names.ts`), which `PROPERTY_LABELS`
 *  (`features/issue-page/page-structure.ts`) takes in. */
export const SHARED_PROPERTY_LABELS = Object.freeze({
  /** The priorities this issue or an issue above it advances, drawn with the control that
   *  adds and removes the issue's own priorities. */
  advances: "Advances",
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
  /** Every document and file of the issue, each opening its own address. */
  files: "Files and documents",
  opened_by: "Opened by",
  parent: "Parent",
  referenced_by: "Referenced by",
  repository: "Repository",
  /** Where a message on this issue goes, said rather than named. */
  route: "Messages go to",
  /** The spec's Markdown checklist: how many of its items are checked. */
  tasks: "Checklist",
} as const);

/** What the blocked-by editor says of its box once the reader opens it (`BlockedByControl.tsx`),
 *  which `HELP_LINES` (`features/issue-page/page-structure.ts`) takes in. */
export const SHARED_HELP_LINES = Object.freeze({
  /** What the blocked-by editor takes, as the box's description (`BlockedByControl.tsx`):
   *  issues with a space or a comma between them, which is what `issueKeysIn` splits on. */
  blocked_by:
    "Type the issues this one waits on, with a space or a comma between them, or save an empty box to remove them all.",
} as const);

/** The noun the sidebar's Checklist row writes its count with, `3 of 7 items`
 *  (`IssueSidebarGroups.tsx`), which `PROGRESS_NOUNS` (`features/issue-page/page-words.ts`)
 *  takes in. */
export const SHARED_PROGRESS_NOUNS = Object.freeze({
  tasks: "items",
} as const);

/** What the list of who worked the issue says of how it stands
 *  (`features/issue-page/IssueCollaboratorList.tsx`), which `STATE_LINES`
 *  (`features/issue-page/page-words.ts`) takes in. */
export const SHARED_STATE_LINES = Object.freeze({
  /** What the list of who worked the issue says where Legion's record of its agents could not
   *  be read, above the agents it lists without it: the Collaborators tab's words. */
  legion_record_unreadable: "Legion's record of this issue's agents could not be read.",
} as const);

/** What the list of who worked the issue says where it holds nobody
 *  (`features/issue-page/IssueCollaboratorList.tsx`), which `EMPTY_STATE_LINES`
 *  (`features/issue-page/page-words.ts`) takes in. */
export const SHARED_EMPTY_STATE_LINES = Object.freeze({
  /** What the list of who worked the issue, in Details' People section, says where nobody has:
   *  the Collaborators tab's words. */
  no_collaborators: "No one has worked this issue yet.",
} as const);

/** What the blocked-by editor and the list of who worked the issue say in answer to the
 *  reader's own act, which `ANSWER_LINES` (`features/issue-page/page-words.ts`) takes in. */
export const SHARED_ANSWER_LINES = Object.freeze({
  /** What a field's editor says while its own write is out, the blocked-by editor's among them
   *  (`BlockedByControl.tsx`): Dispatch has not answered, so it does not say the thing is done. */
  saving_field: "Saving…",
  /** What the list of who worked the issue says while its read, which the reader opened, is
   *  out, and when it failed (`features/issue-page/IssueCollaboratorList.tsx`): the
   *  Collaborators tab's words. */
  loading_collaborators: "Loading collaborators…",
  collaborators_unreadable: "Couldn't load who worked this issue.",
} as const);

/** The labels of the controls and headings that today's pages draw from the new page's list,
 *  which `CONTROL_LABELS` (`features/issue-page/page-words.ts`) takes in. */
export const SHARED_CONTROL_LABELS = Object.freeze({
  /** Opens the editor of a property with no value yet. */
  add: "Add",
  /** What the priorities' picker trigger draws in a row of Details while the issue advances
   *  none, and the words its name begins with, which `IssuePriorityLine.tsx`'s
   *  `addPriorityControlName` writes out with `CONTROL_LABELS.control_name_to` and the issue's
   *  key ("Add a priority to" followed by that key). */
  add_priority: "Add a priority",
  /** Leaves an editor with the value the issue had, in every editor the page opens. */
  cancel: "Cancel",
  /** Opens the editor of a property beside the value it already holds, where that value is
   *  drawn: the issues this one waits on (`BlockedByControl.tsx`). */
  edit: "Edit",
  /** Takes the failed read or write again (`DetailsErrorLine`), and a mention's delivery where
   *  that is safe. */
  retry: "Retry",
  /** Where an inherited repository comes from: the project's default, or an issue above this
   *  one, whose key follows `repository_from`. */
  repository_from: "from",
  repository_inherited: "from the project",
  /** The blocked-by editor's save, naming what it writes, as each editor's save does. */
  save_blocked_by: "Save what it waits on",
  /** Opens the editor of the issue's title: the button laid over the title's heading in the
   *  header's second row (`features/issue-page/IssueTitleRow.tsx`), which draws no words of its
   *  own and has the title as its description. */
  edit_title: "Edit title",
  /** The words of the list of who worked the issue, in Details' People section
   *  (`features/issue-page/IssueCollaboratorList.tsx`): its three lists, of Legion's
   *  agents, of every other agent and of people; how a person or an agent worked the issue,
   *  in words for the server's `reasons` tokens; each Legion role's list, by the role's token;
   *  and when a Legion agent started and which agent replaced it. */
  collaborator_reasons: Object.freeze({
    answered: "answered",
    assignee: "assigned",
    claimed: "claimed it",
    posted: "wrote here",
  } as const),
  collaborator_replaced_by: "replaced by",
  collaborator_roles: Object.freeze({
    architect: "architect",
    implementer: "implementer",
    merger: "merger",
    planner: "planner",
    reviewer: "reviewer",
    tester: "tester",
  } as const),
  collaborator_started: "started",
  collaborators_legion: "Legion agents",
  collaborators_others: "Other agents",
  collaborators_people: "People",
  /** Draws the next entries of the history under the last one drawn, which reads the next
   *  page of the issue's log first where 20 or fewer entries read are left to draw and an
   *  older page is unread; and the word after the count of the entries read and not drawn
   *  that it says in brackets, "Show more (25 left)" (`features/issue-page/IssueHistory.tsx`).
   *  Every other list of Details draws its next 20 entries by the same words, with the count of
   *  its entries not drawn (`features/issue-page/details-list-pages.tsx`'s `useListPages`). */
  show_more: "Show more",
  show_more_left: "left",
} as const);

/**
 * How the issue's pull request stands, in the page's own words, drawn on the header's pull
 * request link beside its number (`GitHubLink.tsx`): one word per state
 * `IssueDetails.pull_request.state` carries (`open`, `merged`, `closed`).
 * `PULL_REQUEST_STATE_WORDS` (`features/issue-page/page-words-n.ts`) takes it in.
 */
export const SHARED_PULL_REQUEST_STATE_WORDS = Object.freeze({
  closed: "Closed",
  merged: "Merged",
  open: "Open",
} as const);
