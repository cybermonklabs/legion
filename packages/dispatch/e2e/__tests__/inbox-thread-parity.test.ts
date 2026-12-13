import { describe, expect, test } from "bun:test";
import {
  compareParity,
  expectedCandidate,
  negativeControl,
  type ParitySnapshot,
} from "../acceptance/inbox-thread-parity-compare";

const turn = (id: string, text: string) => ({ id, text, unread: false });
const base: ParitySnapshot = {
  schema: 1,
  fixture: "inbox-thread-parity-1",
  records: [
    {
      key: "issue-comment/open",
      surface: {
        turns: [
          turn("root", "Root"),
          turn("selected", "Selected"),
          turn("descendant", "Descendant"),
          turn("answer", "Answer"),
          turn("other", "Other branch"),
        ],
        actions: [{ name: "Send", disabled: true }],
        folds: [],
        quotes: [],
      },
    },
    {
      key: "issue-comment/legacy",
      surface: {
        turns: [turn("selected", "Selected")],
        actions: [{ name: "Send", disabled: true }],
        folds: [],
        quotes: [],
      },
      legacy: { source: "issue-comment/open", members: ["selected", "descendant", "answer"] },
    },
    {
      key: "reader/bob",
      evidence: { focused: { reply_block: null }, used: { reply_block: null } },
    },
    { key: "issue-comment/own-send", evidence: { stored: true, refreshed: true } },
    {
      key: "issue-comment/closed",
      surface: { turns: [turn("root", "Root")], actions: [], folds: [], quotes: [] },
    },
    {
      key: "issue-message/read",
      evidence: {
        mount: [],
        short: [],
        hidden: [],
        sustained: [{ read_through: "2026-01-01T00:00:00Z" }],
      },
    },
  ],
  updates: [{ key: "issue-comment/add", milliseconds: 250 }],
};

function candidate(): ParitySnapshot {
  const copy = structuredClone(base);
  const legacy = copy.records[1];
  if (legacy?.surface === undefined) throw new Error("missing legacy surface");
  legacy.surface.turns = [
    turn("selected", "Selected"),
    turn("descendant", "Descendant"),
    turn("answer", "Answer"),
  ];
  return copy;
}

describe("the Inbox parity comparison", () => {
  test("allows only the selected legacy subtree, with the base's text and order", () => {
    expect(compareParity(base, candidate())).toEqual([]);
  });

  test("does not require the repair when comparing two base recordings", () => {
    expect(compareParity(base, structuredClone(base), "base")).toEqual([]);
  });

  test("rejects a legacy reference that would change an already drawn New mark", () => {
    const incoherent = structuredClone(base);
    const selected = incoherent.records[1]?.surface?.turns[0];
    if (selected === undefined) throw new Error("missing legacy turn");
    selected.unread = true;
    expect(() => expectedCandidate(incoherent)).toThrow("legacy reference");
  });

  for (const control of [
    "drop-descendant",
    "drop-answer",
    "other-branch",
    "reader-excerpt",
    "own-refresh",
    "missing-action",
    "forbidden-action",
    "mount-read",
    "wrong-read-set",
  ] as const) {
    test(`rejects the ${control} negative control`, () => {
      const faulty = negativeControl(candidate(), control);
      expect(compareParity(base, faulty).length).toBeGreaterThan(0);
    });
  }

  test("rejects a later live update", () => {
    const changed = candidate();
    changed.updates[0] = { key: "issue-comment/add", milliseconds: 251 };
    expect(compareParity(base, changed)).toContain(
      "updates.issue-comment/add: 251 ms exceeds base 250 ms"
    );
  });

  test("rejects omitted records and duplicate record identities", () => {
    const missing = candidate();
    missing.records.pop();
    expect(compareParity(base, missing).length).toBeGreaterThan(0);
    const duplicate = candidate();
    duplicate.records.push(structuredClone(duplicate.records[0]));
    expect(() => compareParity(base, duplicate)).toThrow(/duplicate/i);
  });

  test("refuses an empty or malformed recording rather than accepting absent evidence", () => {
    expect(() => compareParity({ ...base, records: [] }, candidate())).toThrow();
    expect(() =>
      compareParity(base, { ...candidate(), schema: 2 } as unknown as ParitySnapshot)
    ).toThrow();
  });

  test("does not allow changed action state, quotes, edit marks, or ordinary order", () => {
    for (const field of ["actions", "quotes", "turns"] as const) {
      const changed = candidate();
      const surface = changed.records[0]?.surface;
      if (surface === undefined) throw new Error("missing surface");
      if (field === "actions") surface.actions[0] = { name: "Send", disabled: false };
      if (field === "quotes") surface.quotes.push("An invented excerpt");
      if (field === "turns") surface.turns.reverse();
      expect(compareParity(base, changed).length).toBeGreaterThan(0);
    }
  });
});
