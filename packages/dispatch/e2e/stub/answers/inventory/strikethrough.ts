/** Inventory entries for `e2e/strikethrough.stub.e2e.ts`: a spec's first version, which holds
 *  tilde runs of different lengths (`inventory/past-version.ts`).
 *
 *  `strikethrough-issue-asks` and `strikethrough-issue-decisions` name no id of the state, so a
 *  row of another state whose `CORE-1` holds no ask and no decision is served them too. */
import { issueAsks } from "../builders/asks";
import { issueDecisions } from "../builders/issues";
import { defineGetEntry } from "../get-entry";
import { strikethroughState } from "../states/strikethrough";
import type { InventoryEntry } from "../types";
import { pastVersionEntries } from "./past-version";

export const strikethroughIssueAsks = defineGetEntry(strikethroughState, {
  id: "strikethrough-issue-asks",
  answer: () => issueAsks([]),
  compare: [{ kind: "length", pointer: "" }],
  path: "/api/v1/issues/CORE-1/asks",
  query: { state: "all" },
});

/** The Decisions read of an issue that holds no ask and no decision. */
export const strikethroughIssueDecisions = defineGetEntry(strikethroughState, {
  id: "strikethrough-issue-decisions",
  answer: () => issueDecisions(),
  compare: [
    { kind: "value", pointer: "/entries" },
    { kind: "value", pointer: "/document" },
    { kind: "length", pointer: "/decisions" },
    { kind: "length", pointer: "/open_questions" },
  ],
  path: "/api/v1/issues/CORE-1/decisions",
});

export const strikethroughInventory: readonly InventoryEntry[] = [
  ...pastVersionEntries(strikethroughState, {
    family: "strikethrough",
    title: "Tilde runs",
    session: "e2e-strikethrough",
    created: "2026-11-27T19:52:42.556251Z",
    specCreated: "2026-11-27T19:52:42.5568Z",
    size: 703,
    sha256: "8b0bda8064e50726a8a07b3e9f27542289c3c863b94ec9a30acfbe10162c997f",
    token: "sha256:a8e564091f423ae84c284a948ae1e668a46c8151d5a38ca417080c6203ffd09d",
    specText: "strikethrough-spec",
    versionText: "strikethrough-version",
  }),
  strikethroughIssueAsks,
  strikethroughIssueDecisions,
];
