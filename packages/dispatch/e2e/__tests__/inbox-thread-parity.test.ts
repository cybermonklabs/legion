import { describe, expect, test } from "bun:test";
import {
  type ConversationStage,
  compareParity,
  expectedCandidate,
  isThreadRegistryRead,
  type Json,
  negativeControl,
  type ParitySnapshot,
  type ReversePinStage,
  reversePinDifferences,
  type SelectedAgentCorrection,
  threadRegistryHasTitle,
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

const message = (id: string, body: string, unread = false) => ({
  id,
  body,
  deleted: false,
  edited: false,
  withdrawn: false,
  unread,
});

function selectedConversation(): ParitySnapshot {
  const snapshot = candidate();
  const first: ConversationStage = {
    key: "selected",
    authoritative: {
      reader: "alice",
      root: "agent/root",
      admitted: true,
      status: 200,
      code: null,
      turns: [message("agent/root", "Root current"), message("agent/reply", "Reply current", true)],
    },
    drawn: {
      reader: "alice",
      root: "agent/root",
      selected: true,
      unavailable: false,
      pending: false,
      expanded: true,
      turns: [message("agent/root", "Root current"), message("agent/reply", "Reply current", true)],
    },
  };
  const stages = ["selected", "read", "edit-refused", "withdrawn", "registry-updated"].map(
    (key) => {
      const stage = structuredClone(first);
      stage.key = key;
      if (key !== "selected") {
        stage.authoritative.turns[1].unread = false;
        stage.drawn.turns[1].unread = false;
      }
      if (key === "withdrawn" || key === "registry-updated") {
        stage.authoritative.turns[0].withdrawn = true;
        stage.drawn.turns[0].withdrawn = true;
        stage.authoritative.turns[1] = { ...stage.authoritative.turns[1], deleted: true, body: "" };
        stage.drawn.turns[1] = { ...stage.drawn.turns[1], deleted: true, body: "" };
      }
      return stage;
    }
  );
  const other = structuredClone(stages[4]);
  other.key = "other-reader";
  other.authoritative.reader = "bob";
  other.authoritative.admitted = false;
  other.drawn = {
    reader: "bob",
    root: null,
    selected: false,
    unavailable: false,
    pending: false,
    expanded: false,
    turns: [],
  };
  const correction: SelectedAgentCorrection = {
    kind: "selected-agent-current",
    reader: "alice",
    root: "agent/root",
    stages: [...stages, other],
  };
  snapshot.records.push({
    key: "agent/old-window",
    evidence: {
      initial: { count: 54, position: 53, unread: true },
      marks: { read_replies: ["agent/reply"] },
      editRefusal: "NOT_AN_ISSUE_MESSAGE",
      refreshed: true,
      transitions: stages.map(({ key }) => ({
        key,
        conversationWindow:
          key === "selected"
            ? { count: 54, position: 53, unread: true }
            : { count: 53, position: -1, unread: null },
        drawn: 1,
        surface: {
          turns: [turn("agent/root", "Root current")],
          actions: [],
          folds: [],
          quotes: [],
        },
      })),
    },
    correction,
  });
  return snapshot;
}

/** The recorded base: the same row, with no correction evidence, emptied after the withdrawal. */
function selectedBase(): ParitySnapshot {
  const snapshot = selectedConversation();
  const record = structuredClone(snapshot.records.at(-1));
  if (record === undefined) throw new Error("missing old-window record");
  delete record.correction;
  const transitions = record.evidence?.transitions as {
    key: string;
    surface: { turns: unknown[] };
  }[];
  for (const transition of transitions) {
    if (transition.key === "withdrawn" || transition.key === "registry-updated")
      transition.surface.turns = [];
  }
  snapshot.records = [...structuredClone(base.records), record];
  return snapshot;
}

const named = (failures: string[]) =>
  failures.filter((failure) => failure.startsWith("selected-agent-current:"));

describe("the named selected-agent-current correction", () => {
  test("judges the old root by its authoritative read only when the correction is named", () => {
    expect(compareParity(selectedBase(), selectedConversation(), "selected-agent-current")).toEqual(
      []
    );
    expect(compareParity(selectedBase(), selectedConversation()).length).toBeGreaterThan(0);
  });

  test("does not accept the base's emptied pane as the corrected conversation", () => {
    expect(
      named(compareParity(selectedBase(), selectedBase(), "selected-agent-current"))
    ).toContain("selected-agent-current: missing authoritative correction evidence");
  });

  test("rejects stale trailing words even when the current body's opening words remain", () => {
    const snapshot = selectedConversation();
    const stage = snapshot.records
      .at(-1)
      ?.correction?.stages.find((entry) => entry.key === "registry-updated");
    if (stage === undefined) throw new Error("missing registry stage");
    stage.drawn.turns[0].body = "Root current plus words from an old private result";
    expect(named(compareParity(selectedBase(), snapshot, "selected-agent-current"))).toContain(
      'selected-agent-current:registry-updated.drawn.turns.0.body: "Root current plus words from an old private result" -> expected "Root current"'
    );
  });

  test("refuses a self-consistent recording of another reader or conversation", () => {
    const snapshot = selectedConversation();
    const correction = snapshot.records.at(-1)?.correction;
    if (correction === undefined) throw new Error("missing correction");
    correction.reader = "bob";
    correction.root = "agent/other";
    for (const stage of correction.stages) {
      stage.authoritative.root = "agent/other";
      if (stage.key !== "other-reader") {
        stage.authoritative.reader = "bob";
        stage.drawn.reader = "bob";
        stage.authoritative.turns[0].id = "agent/other";
        stage.drawn.turns[0].id = "agent/other";
        stage.drawn.root = "agent/other";
      } else {
        stage.authoritative.reader = "carol";
        stage.drawn.reader = "carol";
      }
    }
    expect(named(compareParity(selectedBase(), snapshot, "selected-agent-current"))).toEqual([
      'selected-agent-current:reader: "alice" -> "bob"',
      'selected-agent-current:conversation: "agent/root" -> "agent/other"',
    ]);
  });

  test("keeps the base's list window, read marks and edit refusal for the old root", () => {
    const changed = selectedConversation();
    const evidence = changed.records.at(-1)?.evidence;
    if (evidence === undefined) throw new Error("missing evidence");
    evidence.marks = { read_replies: ["agent/reply", "agent/root"] };
    (evidence.transitions as { conversationWindow: Json }[])[1].conversationWindow = {
      count: 54,
      position: 53,
      unread: false,
    };
    const failures = compareParity(selectedBase(), changed, "selected-agent-current");
    expect(failures.some((failure) => failure.startsWith("agent/old-window.evidence.marks"))).toBe(
      true
    );
    expect(
      failures.some((failure) =>
        failure.startsWith("agent/old-window.evidence.transitions.1.conversationWindow")
      )
    ).toBe(true);
  });

  test("refuses a recording that never withdrew or deleted a message", () => {
    const changed = selectedConversation();
    const correction = changed.records.at(-1)?.correction;
    if (correction === undefined) throw new Error("missing correction");
    for (const stage of correction.stages) {
      for (const turns of [stage.authoritative.turns, stage.drawn.turns]) {
        for (const [index, entry] of turns.entries())
          turns[index] = {
            ...entry,
            withdrawn: false,
            deleted: false,
            body: entry.body || "Reply current",
          };
      }
    }
    expect(named(compareParity(selectedBase(), changed, "selected-agent-current"))).toEqual([
      "selected-agent-current:withdrawn: the recording withdrew no message",
      "selected-agent-current:withdrawn: the recording deleted no message",
    ]);
  });

  for (const [control, failure] of [
    ["selected-blank", "selected-agent-current:withdrawn.drawn.turns.length: 2 -> 0"],
    ["selected-stale", "selected-agent-current:withdrawn.drawn.turns.0.withdrawn: true -> false"],
    [
      "selected-withdrawn",
      "selected-agent-current:withdrawn.drawn.turns.0.withdrawn: true -> false",
    ],
    ["selected-deleted", "selected-agent-current:withdrawn.drawn.turns.1.deleted: true -> false"],
    ["selected-access", "selected-agent-current:withdrawn.drawn.unavailable: true -> false"],
    ["selected-not-found", "selected-agent-current:withdrawn.drawn.turns.length: 0 -> 2"],
    ["selected-unavailable", "selected-agent-current:withdrawn.drawn.unavailable: true -> false"],
    [
      "selected-reader",
      'selected-agent-current:withdrawn.authoritative.reader: "alice" -> "another-reader"',
    ],
    [
      "selected-other-conversation",
      'selected-agent-current:withdrawn.drawn.conversation: "agent/root" -> "another-conversation"',
    ],
    ["selected-cross-reader", "selected-agent-current:other-reader.drawn.selected: false -> true"],
  ] as const) {
    test(`rejects the ${control} correction control`, () => {
      const changed = negativeControl(selectedConversation(), control);
      expect(named(compareParity(selectedBase(), changed, "selected-agent-current"))).toContain(
        failure
      );
    });
  }

  for (const [status, code] of [
    [403, "THREAD_FORBIDDEN"],
    [404, "MESSAGE_NOT_FOUND"],
    [503, "ENVOY_UNAVAILABLE"],
  ] as const) {
    test(`accepts today's ${status} answer when the pane retains none of the conversation`, () => {
      const snapshot = selectedConversation();
      const stage = snapshot.records
        .at(-1)
        ?.correction?.stages.find((entry) => entry.key === "registry-updated");
      if (stage === undefined) throw new Error("missing registry stage");
      stage.authoritative = { ...stage.authoritative, status, code, turns: [] };
      stage.drawn = { ...stage.drawn, unavailable: true, expanded: false, root: null, turns: [] };
      expect(compareParity(selectedBase(), snapshot, "selected-agent-current")).toEqual([]);
    });
  }
});

function reverseStage(
  upstream: "a" | "b",
  answer: ReversePinStage["answer"],
  drawn: "current" | "released" | "blank" | "held"
): ReversePinStage {
  const stage = structuredClone(
    selectedConversation()
      .records.at(-1)
      ?.correction?.stages.find((entry) => entry.key === "withdrawn")
  );
  if (stage === undefined) throw new Error("missing withdrawal stage");
  stage.key = "withdrawal";
  if (drawn === "held")
    stage.drawn.turns = stage.drawn.turns.map((entry) => ({ ...entry, withdrawn: false }));
  if (drawn === "released" || drawn === "blank")
    stage.drawn = { ...stage.drawn, turns: [], unavailable: true };
  return { key: "withdrawal", upstream, answer, release: drawn === "released", stage };
}

const omitted = {
  path: "/api/v1/agents/s/messages?root=agent/root",
  upstream: "b",
  holdsRoot: false,
} as const;
const holding = { path: "/api/v1/agents/s/messages", upstream: "b", holdsRoot: true } as const;

describe("the candidate client against the base server", () => {
  test("accepts the release-in-progress outcome where the base's window omits the root", () => {
    expect(reversePinDifferences(reverseStage("b", omitted, "released"), "agent/root")).toEqual([]);
  });

  test("rejects an empty pane that takes the base's window as the conversation's absence", () => {
    expect(reversePinDifferences(reverseStage("b", omitted, "blank"), "agent/root")).toEqual([
      "new-client:withdrawal.release: true -> false",
    ]);
  });

  test("rejects cached turns shown as current after the base's window omitted the root", () => {
    expect(reversePinDifferences(reverseStage("b", omitted, "held"), "agent/root")).toEqual([
      "new-client:withdrawal.release: true -> false",
      "new-client:withdrawal.drawn.turns.length: 0 -> 2",
    ]);
  });

  test("accepts the root's row drawn from a base window that holds it", () => {
    expect(reversePinDifferences(reverseStage("b", holding, "current"), "agent/root")).toEqual([]);
  });

  test("rejects a release outcome where the base's window holds the root", () => {
    const failures = reversePinDifferences(reverseStage("b", holding, "released"), "agent/root");
    expect(failures).toContain("new-client:withdrawal.release: false -> true");
    expect(failures).toContain("new-client:withdrawal.drawn.turns.length: 2 -> 0");
  });

  test("rejects an answer from another build than the stage names", () => {
    expect(
      reversePinDifferences(
        reverseStage("b", { ...omitted, upstream: "a" }, "released"),
        "agent/root"
      )
    ).toEqual(['new-client:withdrawal.answer.upstream: "b" -> "a"']);
  });

  test("rejects a base-server stage with no observed base answer", () => {
    expect(reversePinDifferences(reverseStage("b", null, "current"), "agent/root")).toEqual([
      "new-client:withdrawal.answer: no observed base answer",
    ]);
  });

  test("rejects stale content once the pin returns to the candidate", () => {
    expect(reversePinDifferences(reverseStage("a", null, "held"), "agent/root")).toEqual([
      "new-client:withdrawal.drawn.turns.0.withdrawn: true -> false",
    ]);
  });
});

describe("the selected session's registry observation", () => {
  test("accepts the base page's list and the candidate page's named states read", () => {
    expect(isThreadRegistryRead(new URL("http://fixture/api/v1/agents"), "selected")).toBe(true);
    expect(
      isThreadRegistryRead(
        new URL("http://fixture/api/v1/agents/states?id=other&id=selected"),
        "selected"
      )
    ).toBe(true);
  });

  test("rejects another session's states and reads that are not registry reads", () => {
    expect(
      isThreadRegistryRead(new URL("http://fixture/api/v1/agents/states?id=other"), "selected")
    ).toBe(false);
    expect(
      isThreadRegistryRead(new URL("http://fixture/api/v1/agents/selected/messages"), "selected")
    ).toBe(false);
  });

  test("finds the selected title in either successful registry response shape", () => {
    const session = { session_id: "selected", title: "Renamed session" };
    expect(threadRegistryHasTitle([session], "selected", "Renamed session")).toBe(true);
    expect(threadRegistryHasTitle({ items: [session] }, "selected", "Renamed session")).toBe(true);
  });

  test("does not take an unrelated title, stale title or missing route as the rename", () => {
    for (const body of [
      [{ session_id: "other", title: "Renamed session" }],
      { items: [{ session_id: "selected", title: "Old session" }] },
      { code: "NOT_FOUND", error: "no route for GET /api/v1/agents/states" },
    ])
      expect(threadRegistryHasTitle(body, "selected", "Renamed session")).toBe(false);
  });
});
