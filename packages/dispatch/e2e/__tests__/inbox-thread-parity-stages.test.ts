import { describe, expect, test } from "bun:test";
import type { Surface } from "../acceptance/inbox-thread-parity-compare";
import {
  assertBaseStages,
  compareStages,
  DOCUMENT_CONTEXT_AT_MARK,
  type OpenStages,
  pressRecords,
  type StagedParityRecord,
  type StagedSnapshot,
  setupRecords,
  stageKey,
  withMarkStages,
} from "../acceptance/inbox-thread-parity-stages";

const decision = (actions: string[]): Surface => ({
  turns: [{ id: "question", text: "Which press goes first?", unread: false }],
  actions: actions.map((name) => ({ name, disabled: name === "Send" })),
  folds: [],
  quotes: [],
});
const completed = ["Skip to the answer", "First", "Second", "Reply", "Send"];
const snapshot = (records: StagedParityRecord[]): StagedSnapshot => ({
  schema: 1,
  fixture: "inbox-thread-parity-1",
  records,
  updates: [],
});
const placed = (key: string, surface: Surface): StagedParityRecord => ({
  key,
  stage: "placed",
  press: true,
  surface,
});
const marked = (key: string, surface: Surface): StagedParityRecord => ({
  key,
  stage: "mark",
  surface,
});
const without = (name: string) => completed.filter((action) => action !== name);

describe("the candidate's two captures of an open", () => {
  test("a decision may lack Skip to the answer at its completed-result mark", () => {
    const base = snapshot([placed("decision/first", decision(completed))]);
    const candidate = snapshot([
      placed("decision/first", decision(completed)),
      marked("decision/first", decision(without("Skip to the answer"))),
    ]);
    expect(compareStages(base, candidate, "candidate").failures).toEqual([]);
  });

  test("names the decision's Skip to the answer as its one document-context item, with both builds' source", () => {
    expect(DOCUMENT_CONTEXT_AT_MARK.map(({ kind, action }) => ({ kind, action }))).toEqual([
      { kind: "decision", action: "Skip to the answer" },
    ]);
    for (const item of DOCUMENT_CONTEXT_AT_MARK) {
      expect(item.sources.base).toContain("b5d250267c3126086841c5cf2901874bfeb7a212");
      expect(item.sources.candidate).toContain("ce0c57e0723078811d0b3fb1d9a6105733d411c8");
    }
  });

  test("a decision missing Skip to the answer after placement fails", () => {
    const base = snapshot([placed("decision/first", decision(completed))]);
    const candidate = snapshot([
      placed("decision/first", decision(without("Skip to the answer"))),
      marked("decision/first", decision(without("Skip to the answer"))),
    ]);
    const { failures } = compareStages(base, candidate, "candidate");
    expect(failures).toContain("decision/first.surface.actions.length: 5 -> 4");
    expect(failures.some((failure) => failure.startsWith("decision/first@mark"))).toBe(false);
  });

  test("any other action missing at the mark fails, on a decision or another kind", () => {
    const base = snapshot([
      placed("decision/first", decision(completed)),
      placed("spec-comment/first", decision(completed)),
    ]);
    const candidate = snapshot([
      placed("decision/first", decision(completed)),
      marked("decision/first", decision(without("Reply"))),
      placed("spec-comment/first", decision(completed)),
      marked("spec-comment/first", decision(without("Skip to the answer"))),
    ]);
    const { failures } = compareStages(base, candidate, "candidate");
    expect(failures).toContain("decision/first@mark.surface.actions.length: 5 -> 4");
    expect(failures).toContain("spec-comment/first@mark.surface.actions.length: 5 -> 4");
  });

  test("thread content and ask state at the mark are never exempt", () => {
    const base = snapshot([placed("decision/first", decision(completed))]);
    const early = decision(without("Skip to the answer"));
    early.turns[0] = { id: "question", text: "Which press", unread: false };
    early.actions[0] = { name: "First", disabled: true };
    const candidate = snapshot([
      placed("decision/first", decision(completed)),
      marked("decision/first", early),
    ]);
    expect(compareStages(base, candidate, "candidate").failures).toEqual([
      'decision/first@mark.surface.turns.0.text: "Which press goes first?" -> "Which press"',
      "decision/first@mark.surface.actions.0.disabled: false -> true",
    ]);
  });

  test("a candidate that never reaches its mark fails as a candidate failure, not a missing capture", () => {
    const base = snapshot([placed("decision/first", decision(completed))]);
    const candidate = snapshot([
      placed("decision/first", decision(completed)),
      {
        key: "decision/first",
        stage: "mark",
        failure: { kind: "no-mark", detail: "no completed-result mark within the press's bound" },
      },
    ]);
    expect(compareStages(base, candidate, "candidate").failures).toEqual([
      "candidate failure: decision/first@mark: no-mark: no completed-result mark within the press's bound",
    ]);
  });

  test("a candidate whose placement never settles fails as a candidate failure", () => {
    const base = snapshot([placed("decision/first", decision(completed))]);
    const candidate = snapshot([
      {
        ...placed("decision/first", decision(without("Skip to the answer"))),
        failure: { kind: "no-placement", detail: "the thread stands in its early stage" },
      },
      marked("decision/first", decision(without("Skip to the answer"))),
    ]);
    const staged = compareStages(base, candidate, "candidate");
    expect(staged.failures).toEqual([
      "candidate failure: decision/first: no-placement: the thread stands in its early stage",
    ]);
    expect(staged.expected.records).toEqual([]);
    expect(staged.candidate.records).toEqual([]);
  });

  test("an open with no capture at its mark is a missing capture", () => {
    const base = snapshot([placed("decision/first", decision(completed))]);
    const candidate = snapshot([placed("decision/first", decision(completed))]);
    expect(compareStages(base, candidate, "candidate").failures).toEqual([
      "missing record decision/first@mark",
    ]);
  });

  test("a base intermediate surface is never used as expected", () => {
    const base = snapshot([
      placed("decision/first", decision(completed)),
      marked("decision/first", decision(["Reply"])),
    ]);
    const candidate = snapshot([
      placed("decision/first", decision(completed)),
      marked("decision/first", decision(["Reply"])),
    ]);
    expect(() => compareStages(base, candidate, "candidate")).toThrow(
      "decision/first@mark: a base recording holds only completed results"
    );
    expect(() => assertBaseStages(base)).toThrow(
      "decision/first@mark: a base recording holds only completed results"
    );
  });

  test("two base recordings compare their completed results with no mark", () => {
    const base = snapshot([placed("decision/first", decision(completed))]);
    const staged = compareStages(base, structuredClone(base), "base");
    expect(staged.failures).toEqual([]);
    expect(staged.candidate.records).toEqual(base.records);
  });

  test("leaves records captured once to the ordinary comparison", () => {
    const evidence: StagedParityRecord = { key: "agent/read", evidence: { mount: [] } };
    const base = snapshot([placed("decision/first", decision(completed)), evidence]);
    const candidate = snapshot([
      placed("decision/first", decision(completed)),
      marked("decision/first", decision(completed)),
      evidence,
    ]);
    const staged = compareStages(base, candidate, "candidate");
    expect(staged.failures).toEqual([]);
    expect(staged.expected.records).toEqual([evidence]);
    expect(staged.candidate.records).toEqual([evidence]);
  });
});

describe("the records an open writes", () => {
  const surface = decision(completed);

  test("a base open writes its completed result alone, a candidate's its mark beside it", () => {
    expect(pressRecords("decision/first", { placed: { surface } })).toEqual([
      placed("decision/first", surface),
    ]);
    expect(pressRecords("decision/first", { mark: { surface }, placed: { surface } })).toEqual([
      placed("decision/first", surface),
      marked("decision/first", surface),
    ]);
    expect(stageKey(marked("decision/first", surface))).toBe("decision/first@mark");
    expect(stageKey(placed("decision/first", surface))).toBe("decision/first");
  });

  test("every setup open has both captures, and its failure also fails the interaction's own key", () => {
    const failed: OpenStages = {
      mark: { failure: { kind: "no-mark", detail: "the open's mark is over its bound" } },
      placed: { surface },
    };
    const entries = setupRecords("decision/open", failed, "decision/first");
    expect(entries.map(stageKey)).toEqual([
      "decision/first",
      "decision/first@mark",
      "decision/open",
    ]);
    expect(entries[2].failure).toEqual(failed.mark?.failure);
    expect(
      setupRecords("decision/open", { mark: { surface }, placed: { surface } }, "decision/first")
    ).toEqual(pressRecords("decision/first", { mark: { surface }, placed: { surface } }));
    const base = snapshot([
      placed("decision/first", surface),
      { key: "decision/open", stage: "placed", surface },
    ]);
    expect(compareStages(base, snapshot(entries), "candidate").failures).toEqual([
      "candidate failure: decision/first@mark: no-mark: the open's mark is over its bound",
      "candidate failure: decision/open: no-mark: the open's mark is over its bound",
    ]);
  });

  test("control data takes each open's completed result as its mark", () => {
    const records = withMarkStages(snapshot([placed("decision/first", surface)])).records;
    expect(records.map(stageKey)).toEqual(["decision/first", "decision/first@mark"]);
    expect(records[1]).toEqual(marked("decision/first", surface));
  });
});
