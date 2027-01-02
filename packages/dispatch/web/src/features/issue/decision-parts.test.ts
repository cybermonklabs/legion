import { expect, test } from "bun:test";

import type { DecisionEntry } from "@legion/contracts";
import { type DecisionChangeBy, type DecisionPartRules, decisionParts } from "./decision-parts";

const BASE: DecisionEntry = {
  answer: null,
  answer_state: null,
  answered_at: null,
  answered_by: null,
  changed_at: "2026-12-01T10:00:00Z",
  changed_version: 1,
  cited: [],
  decided_by: null,
  declined: false,
  declined_note: null,
  document: null,
  from_ask: [],
  kept: null,
  kept_by: null,
  kept_text_sum: null,
  kind: "agent",
  multiple: null,
  node: { id: "n", kind: "block" },
  options: null,
  question: null,
  readings: [],
  ref: "n",
  replaced: false,
  resolution: null,
  selected: null,
  shaped: [],
  text: "",
  text_sha256: "",
  uncertainty: null,
  uncertainty_reason: null,
  urgency: null,
  waiting_review: false,
};

function entry(ref: string, partial: Partial<DecisionEntry> = {}): DecisionEntry {
  return { ...BASE, node: { id: ref, kind: "block" }, ref, ...partial };
}

function ask(ref: string, partial: Partial<DecisionEntry>): DecisionEntry {
  return entry(ref, { kind: "person", node: { id: ref, kind: "ask" }, ...partial });
}

const TIED = new Set(["tied-old", "tied-new", "changed", "kept-mine", "kept-theirs", "overtaken"]);
const CHANGES = new Map<string, DecisionChangeBy>([
  ["changed", { at: "2026-12-03T10:00:00Z", by: "alice" }],
]);

const RULES: DecisionPartRules = {
  changeOf: (one) => CHANGES.get(one.ref),
  inReview: (one) =>
    one.waiting_review && one.state !== "overtaken" && TIED.has(one.ref) && !CHANGES.has(one.ref),
  reader: "alice",
  restsOnStatement: (one) => TIED.has(one.ref),
};

const KEPT = {
  artifact_id: "spec",
  block_id: "d",
  changed_version: 1,
  kept_at: "2026-12-04T10:00:00Z",
  kept_by: "",
};

const refs = (list: readonly DecisionEntry[]) => list.map((one) => one.ref);

test("each entry stands in one part, in the signed order of parts, newest first", () => {
  const parts = decisionParts(
    [
      ask("open", { answer_state: "open" }),
      entry("tied-old", { changed_at: "2026-12-01T10:00:00Z", waiting_review: true }),
      entry("tied-new", { changed_at: "2026-12-02T10:00:00Z", waiting_review: true }),
      entry("note", { waiting_review: true }),
      entry("gone", { replaced: true }),
      entry("overtaken", {
        changed_at: "2026-11-29T10:00:00Z",
        state: "overtaken",
        waiting_review: true,
      }),
      entry("changed", { waiting_review: true }),
      entry("kept-mine", {
        kept: { ...KEPT, kept_by: "alice" },
        kept_by: "alice",
      }),
      entry("kept-theirs", {
        kept: { ...KEPT, kept_by: "bob" },
        kept_by: "bob",
      }),
      entry("bobs", { decided_by: { id: "bob", kind: "person" }, kind: "person" }),
      ask("answered", {
        answer: "Yes.",
        answer_state: "answered",
        answered_at: "2026-12-05T10:00:00Z",
        answered_by: "alice",
      }),
      ask("declined", {
        declined: true,
        kind: "declined",
        resolution: {
          actor: { id: "alice", kind: "user" },
          at: "2026-11-30T10:00:00Z",
          kind: "declined",
          reason: "",
        },
      }),
      ask("unanswered", {}),
    ] as DecisionEntry[],
    RULES
  );
  expect({
    agents: refs(parts.agents),
    open_questions: refs(parts.open_questions),
    others: refs(parts.others),
    review: refs(parts.review),
    yours: refs(parts.yours),
  }).toEqual({
    agents: ["note", "gone", "overtaken"],
    open_questions: ["open"],
    others: ["kept-theirs", "bobs"],
    review: ["tied-new", "tied-old"],
    yours: ["answered", "kept-mine", "changed", "declined"],
  });
});

test("with no reader every decision of a person stands under Decided by others", () => {
  const parts = decisionParts(
    [entry("kept-mine", { kept_by: "alice" }), entry("changed", { waiting_review: true })],
    { ...RULES, reader: undefined }
  );
  expect(refs(parts.yours)).toEqual([]);
  expect(refs(parts.others)).toEqual(["changed", "kept-mine"]);
});
