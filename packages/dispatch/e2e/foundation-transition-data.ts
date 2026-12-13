import type { BaseCitation, NativeStateAnchor, TransitionAnchor } from "./foundation-completion";

const web = "packages/dispatch/web/src/features/";
const boardSource: readonly BaseCitation[] = [
  { path: `${web}project/IssueBoard.tsx`, excerpt: "a status move remounts the article under its new\n  // column, so the old node cannot keep focus;" },
  { path: `${web}project/IssueBoard.tsx`, excerpt: 'className="flex w-max items-stretch gap-4"' },
  { path: `${web}project/IssueBoard.tsx`, excerpt: 'className={`w-72 shrink-0 snap-start ${boardFocusRing}`}' },
  { path: `${web}project/IssueBoard.tsx`, excerpt: '<div className="mt-3 space-y-3">' },
];
const threadSource: readonly BaseCitation[] = [
  { path: `${web}margin/ThreadList.tsx`, excerpt: "and React remounts a card that changes parents, dropping" },
  { path: `${web}margin/ThreadList.tsx`, excerpt: '{showResolved ? (\n            <section aria-label="Resolved" className="space-y-3">' },
  { path: `${web}margin/useMarginItems.ts`, excerpt: 'if (kind === "resolve") {\n            return { ...comment, resolved: true };\n          }' },
  { path: `${web}margin/useMarginItems.ts`, excerpt: "sortedThreads.filter((thread) => !(placement.get(thread.key) ?? thread.resolved))" },
];
const checkpoints = ["idle", "pending", "failed", "rollback", "retry", "done"] as const;
const extant = (native: readonly string[], destination: readonly boolean[]): readonly NativeStateAnchor[] =>
  checkpoints.map((checkpoint, index) => ({
    checkpoint, drawn: "extant", native: native[index] as string,
    placement: destination[index] ? "destination" : "origin",
  }));

export const BOARD_TRANSITIONS: readonly TransitionAnchor[] = [
  "flat-collapsed", "flat-expanded", "lanes-collapsed", "lanes-expanded",
].map((host) => ({
  tuple: { host: `board-${host}`, disclosure: "all-enabled-columns", operation: "Shift+L:todo:in_progress:0" },
  widths: [1440, 1024, 390],
  states: extant(["N0", "N1", "N2", "N2", "N3", "N3"], [false, true, false, false, true, true]),
  contents: [
    { id: "membership", place: "board", scope: "surface", changes: "Todo departure and In progress index-zero arrival; refusal reverses them; same-priority lane is unchanged" },
    { id: "counts-announcement", place: "board", scope: "surface", changes: "source/destination counts and actual keyboard announcement" },
    { id: "refusal", place: "board", scope: "surface", readable: true, changes: "real Board-level refusal, retained during retry and cleared only on success; no card-local content changes" },
  ],
  citations: boardSource,
}));

const threadContents: TransitionAnchor["contents"] = [
  { id: "resolve", place: "body-action", scope: "card", changes: "Resolve to Reopen during optimistic pending/retry; Resolve on refusal; Reopen saved" },
  { id: "saving", place: "status/write", scope: "card", changes: "Saving… and aria-busy only while the actual action is pending" },
  { id: "resolved", place: "status/record", scope: "card", changes: "only actual server resolver and resolved time; none invented by optimistic mutation" },
  { id: "refusal", place: "action-error", scope: "card", readable: true, changes: "real action refusal and retryable Retry on failure; cleared by retry" },
];
export const THREAD_TRANSITIONS: readonly TransitionAnchor[] = [
  ...(["desktop-column", "compact-expanded"] as const).flatMap((host) => [
    {
      tuple: { host, disclosure: "resolved-open", operation: "resolve-root" },
      widths: host === "desktop-column" ? [1440] : [1024],
      states: extant(["N0", "N1", "N2", "N2", "N3", "N3"], [false, true, false, false, true, true]),
      contents: threadContents, citations: threadSource,
    },
    {
      tuple: { host, disclosure: "resolved-closed", operation: "resolve-root" },
      widths: host === "desktop-column" ? [1440] : [1024],
      states: checkpoints.map((checkpoint): NativeStateAnchor => ({
        checkpoint,
        drawn: checkpoint === "pending" || checkpoint === "retry" ? "absent" : checkpoint === "done" ? "removed" : "extant",
        native: checkpoint === "idle" || checkpoint === "pending" ? "N0" : "N1",
        placement: checkpoint === "idle" || checkpoint === "failed" || checkpoint === "rollback" ? "origin" : "absent",
      })),
      contents: threadContents, citations: threadSource,
      unresolved: "The closed-list native-removal owned/lost outcome is awaiting the exact reviewed source rule. No next-card, Reopen, Reply or body handoff is assumed.",
    },
  ]),
  ...(["resolved-open", "resolved-closed"] as const).map((disclosure) => ({
    tuple: { host: "phone-thread-modal", disclosure, operation: "resolve-root" },
    widths: [390],
    states: extant(["N0", "N0", "N0", "N0", "N0", "N0"], [false, false, false, false, false, false]),
    contents: threadContents,
    citations: [
      ...threadSource,
      { path: `${web}margin/MarginSheet.tsx`, excerpt: 'className="min-h-full pb-32"' },
      { path: `${web}margin/MarginSheet.tsx`, excerpt: 'aria-label="Thread"' },
    ],
  })),
];

export const DECISION_TRANSITIONS: readonly TransitionAnchor[] = [{
  tuple: { host: "decisions-tree", disclosure: "subject-focused-unpinned", operation: "keep-review-to-yours" },
  widths: [1440, 1024, 390],
  states: extant(["N0", "N0", "N0", "N0", "N0", "N1"], [false, false, false, false, false, true]),
  contents: [
    { id: "keep", place: "entry-actions", scope: "card", changes: "remove only Keep on saved success, preserving its allocated room and conversation link" },
    { id: "change", place: "entry-actions", scope: "card", changes: "remove only Change on saved success, preserving its allocated room and conversation link" },
    { id: "standing", place: "status", scope: "card", changes: "waiting-review word/glyph to actual kept attribution/glyph, not source author or node time" },
    { id: "keep-refusal", place: "write-status", scope: "card", readable: true, changes: "actual Keep error only on refusal; Keep itself retries the unchanged hash" },
  ],
  citations: [
    { path: `${web}issue-page/decisions-filter/DecisionsFilterBody.drawn.test.tsx`, excerpt: "a kept decision moves to the reader's own decisions and the focus to the next" },
    { path: `${web}issue-page/decisions-filter/DecisionsFilterBody.drawn.test.tsx`, excerpt: 'expect(rowsOfPart(view, "yours")).toEqual([D("second"), D("kept"), "a-answered", "a-declined"]);' },
  ],
  unresolved: "Keep's next-Review focus opens the survivor body and closes the subject body. The exact bounded disclosure/flow term has not been approved beyond arrival/departure. No fitted F or final host datum is accepted.",
}];
