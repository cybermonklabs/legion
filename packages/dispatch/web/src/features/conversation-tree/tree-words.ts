import type { RowKind } from "./assemble";
import type { NodeState } from "./conversation-wire";

export const TREE_WORDS = {
  acts: { accept: "Accept", edit: "Edit", reject: "Reject" },
  contents: "Contents",
  editLabel: "Edit the words",
  empty: "No questions or posts yet.",
  emptyLabel: "Tree empty state",
  failed: "The tree could not be read.",
  fields: { by: "By", status: "Status" },
  kinds: {
    answer: "answer",
    check: "check",
    constraint: "constraint",
    post: "post",
    question: "question",
    requirement: "requirement",
  } satisfies Record<RowKind, string>,
  map: "Map of the tree",
  mapLabel: "Map of the tree",
  notes: {
    changed: "Someone changed this meanwhile; nothing was written.",
    hasChecks: "A check was added under it meanwhile; nothing was rejected.",
    refused: "Dispatch refused this.",
    textChanged: "Someone changed these words meanwhile; yours stay here, not saved.",
    undoChanged: "Changed since; not undone.",
    unknown: "Dispatch did not answer; the tree is read again.",
  },
  requirements: (count: number) => `${count} ${count === 1 ? "requirement" : "requirements"}`,
  states: {
    gone: "rejected",
    live: "",
    overtaken: "overtaken",
    proposed: "proposed",
    settled: "accepted",
  } satisfies Record<NodeState, string>,
  treeLabel: "Conversation tree",
  unanswered: "unanswered",
  waits: "waits for you",
  writeLabel: {
    accept: "Accept the proposal",
    reject: "Reject the proposal",
    text: "Save the words",
    undo: "Undo",
  },
} as const;
