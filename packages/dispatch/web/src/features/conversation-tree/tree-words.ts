import { isProposalKind, type RowKind } from "./assemble";
import type { NodeState } from "./conversation-wire";

export const TREE_WORDS = {
  acts: { accept: "Accept", edit: "Edit", reject: "Reject" },
  closed: { declined: "Declined", resolved: "Closed", retracted: "Withdrawn" },
  contents: "Contents",
  decided: "decided",
  editLabel: "Row words",
  fieldLabel: "Row words",
  kindMenu: "Kind of this row",
  empty: "No questions or posts yet.",
  emptyLabel: "Tree empty state",
  failed: "The tree could not be read.",
  fields: { by: "By", failsWhen: "Fails when", status: "Status" },
  kinds: {
    answer: "answer",
    check: "check",
    constraint: "constraint",
    post: "post",
    question: "question",
    requirement: "requirement",
  } satisfies Record<RowKind, string>,
  notes: {
    changed: "Someone changed this meanwhile; nothing was written.",
    hasChecks: "A check was added under it meanwhile; nothing was rejected.",
    nowhere: "This row cannot be saved here.",
    refused: "Dispatch refused this.",
    replyStays: "A reply stays with what it answers.",
    textChanged: "Someone changed these words meanwhile; yours stay here, not saved.",
    undoChanged: "Changed since; not undone.",
    unknown: "Dispatch did not answer; the tree is read again.",
    unsaved: "Not saved yet; trying again.",
  },
  crumbs: "Where this zoom stands",
  crumbsBetween: (count: number) =>
    `Show the ${count} ${count === 1 ? "level" : "levels"} in between`,
  failsWhen: "Fails when",
  needsFailsWhen: "needs Fails when",
  noFailsWhen: "not written yet: e adds it",
  wholeTree: "Whole tree",
  menu: {
    beside: "Write beside it",
    delete: "Delete",
    edit: "Edit",
    fold: "Fold",
    indent: "Indent",
    label: "Menu of this row",
    outdent: "Outdent",
    reopen: "Reopen",
    unfold: "Unfold",
    write: "Write under it",
    zoom: "Zoom in",
  },
  reports: {
    deleted: "Deleted; Ctrl+Z writes it again.",
    firstUnderIt: "Nothing stands above it under its parent: nothing to put it under.",
    notYours: "This row is not yours to move.",
    standsNowhere: "It cannot stand there.",
    topLevel: "It is already at the top.",
    writeMoveHeld: "This row moves with the one it belongs to.",
  },
  here: "you are here",
  requirements: (count: number) => `${count} ${count === 1 ? "requirement" : "requirements"}`,
  rejected: "rejected",
  states: {
    deleted: "deleted",
    gone: "deleted",
    live: "",
    overtaken: "overtaken",
    proposed: "proposed",
    rejected: "rejected",
    settled: "accepted",
    withdrawn: "withdrawn",
  } satisfies Record<NodeState, string>,
  takenBack: "Taken back by its writer.",
  by: "by",
  treeLabel: "Conversation tree",
  unanswered: "unanswered",
  /** An open question the person asked back on: it waits on the agent, not on the reader. */
  askedBack: "asked back",
  waits: "waits for you",
  writeLabel: {
    accept: "Accept the proposal",
    move: "Move the row",
    reject: "Reject the proposal",
    reopen: "Reopen the proposal",
    text: "Save the words",
    undo: "Undo",
  },
} as const;

/** The word for a row's state. A requirement or a check that is gone was rejected; any other row
    that is gone was deleted. */
export function stateWord(kind: RowKind, state: NodeState): string {
  return state === "gone" && isProposalKind(kind) ? TREE_WORDS.rejected : TREE_WORDS.states[state];
}
