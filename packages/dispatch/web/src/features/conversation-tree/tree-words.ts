import { ANALYSIS_WORDS } from "./analyses/analysis-words";
import { isProposalKind, type RowKind, type TreeRow } from "./assemble";
import type { NodeState } from "./conversation-wire";

export const GRAPH_WORDS = {
  absent: "This node is not in the graph of this issue.",
  earlier: "Show earlier comments",
  empty: "This issue has no node yet.",
  failed: "The graph could not be read.",
  label: "Graph",
  loading: "Loading the graph…",
} as const;

export const TREE_WORDS = {
  blankLine: "Write a new line",
  analyses: ANALYSIS_WORDS,
  acts: { accept: "Accept", edit: "Edit", reject: "Reject" },
  answerFailed: "Couldn't load the answer box.",
  closed: { declined: "Declined", resolved: "Closed", retracted: "Withdrawn" },
  contents: "Contents",
  editLabel: "Row words",
  fieldLabel: "Row words",
  empty: "Nothing has a place in the conversation yet.",
  failed: "The tree could not be read.",
  refreshFailed: "Couldn't refresh the tree.",
  fields: { failsWhen: "Fails when" },
  kinds: {
    answer: "answer",
    check: "check",
    constraint: "constraint",
    node: "node",
    post: "post",
    question: "question",
    requirement: "requirement",
    ...ANALYSIS_WORDS.kinds,
  } satisfies Record<RowKind, string>,
  notes: {
    changed: "Someone changed this meanwhile; nothing was written.",
    copied: "Copied",
    copyFailed: "Copy failed",
    issueClosed: "This issue is closed.",
    waitsForReopening: "Not saved: this issue is closed. It is sent when the issue is reopened.",
    hasChecks: "A check was added under it meanwhile; nothing was rejected.",
    nowhere: "This row cannot be saved here.",
    refused: "Dispatch refused this.",
    replyStays: "A reply stays with what it answers.",
    savedElsewhere:
      "Your first words are saved as another row; what stands here and under it is not.",
    textChanged: "Not saved: these words changed meanwhile.",
    undoChanged: "Changed since; not undone.",
    textUnsaved: (why: string) => `${why.replace(/[\s.]+$/u, "")}; yours stay here, not saved.`,
    noAnswer: "Dispatch did not answer",
    unknown: "Dispatch did not answer; the tree is read again.",
    keptDeleted: "This row cannot be written again as it was, so it stays deleted.",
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
    copy: "Copy reference",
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
  askedBack: "asked back",
  waits: "waits for you",
  writeLabel: {
    accept: "Accept the proposal",
    move: "Move the row",
    reject: "Reject the proposal",
    reopen: "Reopen the proposal",
    undo: "Undo",
  },
} as const;

export function kindWord({ kind, sign }: Pick<TreeRow, "kind" | "sign">): string {
  return sign?.name ?? TREE_WORDS.kinds[kind];
}

export function stateWord(kind: RowKind, state: NodeState): string {
  return state === "gone" && isProposalKind(kind) ? TREE_WORDS.rejected : TREE_WORDS.states[state];
}
