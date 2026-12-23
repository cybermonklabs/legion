import { beforeEach, describe, expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import type { Page } from "@playwright/test";
import { Window } from "happy-dom";
import {
  type AnchoredOpenGeometry,
  aliasConversationDrawn,
  anchoredOpenDifferences,
  browserRequestTiming,
  type CalibrationPair,
  type Control,
  type ConversationReadSetup,
  type ConversationStage,
  compareFrozenParity,
  compareParity,
  conversationNameSelector,
  conversationStageDifferences,
  conversationTreeText,
  cropPaintPNG,
  decodePaintPNG,
  expectedCandidate,
  failRow,
  firstWitnessFrame,
  frozenThreadBase,
  isThreadRegistryRead,
  type Json,
  liveUpdateDiagnostics,
  negativeControl,
  oracleHoldsAnswer,
  type PaintedPair,
  type PaintImage,
  type PairRumState,
  type ParityRecord,
  type ParitySnapshot,
  paintFramesFromRelease,
  paintWitnessGreen,
  paintWitnessGreenPrefix,
  type ReplyPairKey,
  type ReplyUpdatePair,
  type RetiredQuestionStage,
  type RetiredThreadStage,
  type ReversePinStage,
  ROW_UNFINISHED,
  refetchIntervalWaitMs,
  relativeUpdateContentDifferences,
  relativeUpdateDifferences,
  relativeUpdateSettled,
  relativeUpdateWitnessDifferences,
  replyPairContentDifferences,
  replyPairDifferences,
  replyPairKeys,
  replyPairSettled,
  replyPairWitnessDifferences,
  retentionRowFailures,
  retiredThreadDifferences,
  reversePinDifferences,
  rowRecord,
  SELECTED_FAILURES,
  type SelectedAgentCorrection,
  type SelectedConversationProof,
  type SelectedFailure,
  seatDifferences,
  selectedProofDifferences,
  splitRowFailures,
  stageContentDifferences,
  summarizeCalibration,
  threadRegistryHasTitle,
  withPaintDeadline,
} from "../acceptance/inbox-thread-parity-compare";
import {
  type BlockRecord,
  type PairSummary,
  type ParityLaunchConfig,
  pairState,
  summarizeBlock,
} from "../acceptance/inbox-thread-parity-judge";
import type { StagedParityRecord } from "../acceptance/inbox-thread-parity-stages";
import { PRESS_KINDS } from "../inbox-open-press-record";
import {
  freshRegistryAnswer,
  observePairPage,
  type PageReads,
  type PairBrowserObservation,
  readQuietly,
  readsSettled,
  waitForSettledReads,
} from "../inbox-thread-pair-observations";
import { BASE_BASE, CANDIDATE_BASE } from "../inbox-thread-pair-seats";

/** Build B's commit as a launch names it in DISPATCH_E2E_THREAD_BASE, the commit every frozen
 *  oracle read of these fixtures ran at. */
const THREAD_BASE = "0123456789abcdef0123456789abcdef01234567";
restoreEnvironment(["DISPATCH_E2E_THREAD_BASE"]);
beforeEach(() => {
  process.env.DISPATCH_E2E_THREAD_BASE = THREAD_BASE;
});

test("the frozen base is the commit DISPATCH_E2E_THREAD_BASE names, which every oracle read is held to, and an unset or malformed one is refused by name", () => {
  expect(frozenThreadBase()).toBe(THREAD_BASE);
  const other = "f".repeat(40);
  process.env.DISPATCH_E2E_THREAD_BASE = other;
  expect(selectedProofDifferences(frozenProofs())).toContain(
    `selected-proof:retention.withdrawn.oracle.commit: "${other}" -> "${THREAD_BASE}"`
  );
  for (const given of [
    undefined,
    "",
    THREAD_BASE.slice(1),
    THREAD_BASE.toUpperCase(),
    `${THREAD_BASE} `,
  ]) {
    if (given === undefined) delete process.env.DISPATCH_E2E_THREAD_BASE;
    else process.env.DISPATCH_E2E_THREAD_BASE = given;
    expect(() => frozenThreadBase()).toThrow(
      `DISPATCH_E2E_THREAD_BASE names build B's 40-hex commit, the base the run's refs name; it is ${given === undefined ? "unset" : JSON.stringify(given)}`
    );
  }
});

const browserObservation = (registry = false): PairBrowserObservation => ({
  inputs: [{ at: 10, kind: "pointerdown", row: "reply:root" }],
  events: [{ at: 105, id: "event-1", type: "message.created" }],
  timers: [],
  fetches: [
    {
      calledAt: 20,
      path: registry ? "/api/v1/agents/states" : "/api/v1/comments/root",
      event: null,
      timer: null,
      fetchFulfilledAt: registry ? 105 : 30,
      registryTitles: [],
    },
  ],
});

const turn = (id: string, text: string) => ({ id, text, unread: false });
const nativePaintFixture = (paintedFrame = 2) => ({
  baselineWitness: false,
  verifiedFrames: 6,
  frames: Array.from({ length: 5 }, (_, offset) => ({
    index: offset + 1,
    frameTimeTicks: 1_000 + (offset + 1) * 16.6667,
    commandedAt: 100,
    completedAt: 100 + Math.round((offset + 1) * 16.6667),
    chromiumPostCompletionTimestamp: 1_000 + (offset + 1) * 16.6667,
    hasDamage: true,
    witness: offset + 1 >= paintedFrame,
    pngSHA256: "a".repeat(64),
  })),
  crop: { before: "before.png", after: "paint.png", changedPixels: true },
});

/** The kinds whose base completes an open, each of which a recording of the whole parity spec
 *  holds records of. */
const RECORDED_KINDS = PRESS_KINDS.filter((kind) => kind !== "retired-decision");

/** `records` with a record of each recorded kind they hold none of. */
function withEveryKind(records: ParityRecord[]): ParityRecord[] {
  return [
    ...records,
    ...RECORDED_KINDS.filter(
      (kind) => !records.some((record) => record.key.startsWith(`${kind}/`))
    ).map((kind) => ({ key: `${kind}/first`, evidence: { recorded: true } })),
  ];
}

const base: ParitySnapshot = {
  schema: 1,
  fixture: "inbox-thread-parity-1",
  records: withEveryKind([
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
  ]),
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

  test.each(RECORDED_KINDS)(
    "fails %s, a kind the comparison needs, where neither recording holds a record of it",
    (kind) => {
      const without = (snapshot: ParitySnapshot): ParitySnapshot => ({
        ...snapshot,
        records: snapshot.records.filter((record) => !record.key.startsWith(`${kind}/`)),
      });
      const missing = `${kind}: neither recording holds a record of this kind`;
      expect(compareParity(without(base), without(candidate()))).toEqual([missing]);
      expect(compareParity(without(base), without(base), "base")).toEqual([missing]);
    }
  );

  test("a narrow run fails the kinds it left out with no --kinds, passes against the kinds it recorded, and fails a kind it names that neither recording holds", async () => {
    const scratch = process.env.TMPDIR;
    if (scratch === undefined) throw new Error("the CLI fixture requires TMPDIR");
    const directory = await mkdtemp(join(scratch, "narrow-kinds-cli-"));
    try {
      const recorded = ["issue-comment", "issue-message"];
      const narrow = (snapshot: ParitySnapshot): ParitySnapshot => ({
        ...snapshot,
        records: snapshot.records.filter(
          (record) =>
            record.key.startsWith("reader/") ||
            recorded.some((kind) => record.key.startsWith(`${kind}/`))
        ),
      });
      expect(compareParity(narrow(base), narrow(candidate()), "candidate", recorded)).toEqual([]);
      const basePath = join(directory, "base.json");
      const candidatePath = join(directory, "candidate.json");
      await writeFile(basePath, JSON.stringify(narrow(base)));
      await writeFile(candidatePath, JSON.stringify(narrow(candidate())));
      const run = async (...kinds: string[]) => {
        const child = Bun.spawn(
          [
            process.execPath,
            fileURLToPath(new URL("../acceptance/inbox-thread-parity-compare.ts", import.meta.url)),
            basePath,
            candidatePath,
            ...kinds,
          ],
          { stderr: "pipe", stdout: "pipe" }
        );
        const [code, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
        return { code, stderr };
      };
      const unnamed = await run();
      expect({
        code: unnamed.code,
        failures: unnamed.stderr.split("\n").filter((line) => line.startsWith("FAIL: ")),
      }).toEqual({
        code: 1,
        failures: RECORDED_KINDS.filter((kind) => !recorded.includes(kind)).map(
          (kind) => `FAIL: ${kind}: neither recording holds a record of this kind`
        ),
      });
      expect((await run("--kinds=issue-comment,issue-message")).code).toBe(0);
      const missing = await run("--kinds=issue-comment,agent");
      expect({
        code: missing.code,
        failures: missing.stderr.split("\n").filter((line) => line.startsWith("FAIL: ")),
      }).toEqual({
        code: 1,
        failures: ["FAIL: agent: neither recording holds a record of this kind"],
      });
      expect((await run("--kinds=issue-comment,retired-decision")).code).toBe(2);
    } finally {
      await rm(directory, { force: true, recursive: true });
    }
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

  test("the reader-excerpt control reaches reader evidence after its setup captures", () => {
    const recorded = structuredClone(base);
    recorded.records.splice(2, 0, {
      key: "reader/issue-comment/bob/isolated/setup",
      surface: { turns: [turn("root", "Root")], actions: [], folds: [], quotes: [] },
    });
    const clean = expectedCandidate(recorded);
    expect(compareParity(recorded, clean)).toEqual([]);
    const faulty = negativeControl(clean, "reader-excerpt");
    expect(
      compareParity(recorded, faulty).some((difference) =>
        difference.startsWith("reader/bob.evidence.used")
      )
    ).toBe(true);
  });

  test("keeps live update times from separate runs as diagnostics, never as the later-update judgement", () => {
    const changed = candidate();
    changed.updates[0] = { key: "issue-comment/add", milliseconds: 251 };
    expect(compareParity(base, changed)).toEqual([]);
    expect(liveUpdateDiagnostics(base, changed)).toEqual([
      "updates.issue-comment/add: candidate 251 ms, base 250 ms, from separate runs",
    ]);
    const missing = candidate();
    missing.updates = [];
    expect(compareParity(base, missing)).toContain("missing update issue-comment/add");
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

  test("rejects a candidate whose failed-read outcome differs from the base's, naming only that outcome", () => {
    const failed: StagedParityRecord = {
      key: "spec-comment/failed/document-404",
      stage: "placed",
      surface: {
        turns: [turn("spec-comment/root", "Root"), turn("fallback", "Selected thread")],
        actions: [{ name: "Send", disabled: true }],
        folds: [],
        quotes: ["Quoted words"],
      },
    };
    const recorded = structuredClone(base);
    recorded.records.push(structuredClone(failed));
    const clean = candidate();
    clean.records.push(structuredClone(failed));
    expect(compareParity(recorded, clean)).toEqual([]);
    const failures = compareParity(recorded, negativeControl(clean, "failed-read"));
    expect(failures.length).toBeGreaterThan(0);
    for (const failure of failures) expect(failure).toStartWith(`${failed.key}.surface.`);
  });
});

describe("the single-record controls applied to one kind's records", () => {
  /** `snapshot` with a decision's Reply row recorded after every other record. */
  const withDecisionReply = (snapshot: ParitySnapshot): ParitySnapshot => {
    const question = turn("question", "Which list ships first?");
    snapshot.records.push(
      {
        key: "decision-reply/open",
        surface: {
          turns: [question],
          actions: [
            { name: "Change answer", disabled: false },
            { name: "Write a reply", disabled: false },
          ],
          folds: [],
          quotes: [],
        },
      },
      {
        key: "decision-reply/closed",
        surface: { turns: [question], actions: [], folds: [], quotes: [] },
      },
      {
        key: "decision-reply/read",
        evidence: {
          mount: [],
          short: [],
          hidden: [],
          sustained: [{ read_through: "2026-01-01T00:10:00Z" }],
        },
      }
    );
    return snapshot;
  };

  for (const [control, changed] of [
    ["missing-action", "decision-reply/open.surface.actions"],
    ["forbidden-action", "decision-reply/closed.surface.actions"],
    ["mount-read", "decision-reply/read.evidence.mount"],
    ["wrong-read-set", "decision-reply/read.evidence.sustained"],
  ] as const) {
    test(`the ${control} control given a kind changes that kind's record alone, and fails on it`, () => {
      const recorded = withDecisionReply(structuredClone(base));
      const clean = withDecisionReply(candidate());
      expect(compareParity(recorded, clean)).toEqual([]);
      const failures = compareParity(recorded, negativeControl(clean, control, "decision-reply"));
      expect(failures.length).toBeGreaterThan(0);
      for (const failure of failures) expect(failure).toStartWith(changed);
    });
  }

  test("the failed-read control given a kind changes that kind's failure record alone, and fails on it", () => {
    const failure = (kind: string): StagedParityRecord => ({
      key: `${kind}/failed/document-404`,
      stage: "placed",
      surface: {
        turns: [turn(`${kind}/root`, "Root"), turn("pane:fallback", "Selected thread")],
        actions: [],
        folds: [],
        quotes: [],
      },
    });
    const recorded = structuredClone(base);
    recorded.records.push(failure("spec-comment"), failure("decision-reply"));
    const clean = candidate();
    clean.records.push(failure("spec-comment"), failure("decision-reply"));
    expect(compareParity(recorded, clean)).toEqual([]);
    const failures = compareParity(
      recorded,
      negativeControl(clean, "failed-read", "decision-reply")
    );
    expect(failures.length).toBeGreaterThan(0);
    for (const failure of failures)
      expect(failure).toStartWith("decision-reply/failed/document-404.surface.");
  });

  test("a kind with no record the control changes, or a kind given to a control that takes none, is refused", () => {
    expect(() => negativeControl(candidate(), "missing-action", "decision-reply")).toThrow(
      "control missing-action needs"
    );
    expect(() => negativeControl(candidate(), "drop-answer", "issue-comment")).toThrow(
      "control drop-answer takes no kind"
    );
  });
});

describe("a retired question's open thread against the base's live control", () => {
  const at = "reply-pair/retired-decision/add.thread";
  const stage = (name: string, folds: RetiredThreadStage["folds"]): RetiredThreadStage => ({
    stage: name,
    turns: [
      turn("retired-decision/seed-0", "The first reply"),
      { id: "retired-decision/block", text: "The newest reply", unread: true },
    ],
    folds,
  });
  const live = (): RetiredThreadStage[] => [
    stage("before", [{ name: "Show 3 earlier replies", expanded: false }]),
    stage("after", [{ name: "Show fewer replies", expanded: true }]),
  ];

  test("the live control's folds, replies and New marks at every stage pass", () => {
    expect(retiredThreadDifferences(live(), live(), at)).toEqual([]);
  });

  test("a retired thread that leaves out the live control's fold, or draws it otherwise, fails naming only that fold", () => {
    const dropped = live();
    dropped[0].folds = [];
    const failures = retiredThreadDifferences(dropped, live(), at);
    expect(failures.length).toBeGreaterThan(0);
    for (const failure of failures) expect(failure).toStartWith(`${at}.before.folds`);
    const collapsed = live();
    collapsed[1].folds[0].expanded = false;
    expect(retiredThreadDifferences(collapsed, live(), at)).toEqual([
      `${at}.after.folds.0.expanded: true -> false`,
    ]);
  });

  test("a retired thread whose reply drops its New mark, or that misses a stage, fails naming only that", () => {
    const read = live();
    read[0].turns[1].unread = false;
    expect(retiredThreadDifferences(read, live(), at)).toEqual([
      `${at}.before.turns.1.unread: true -> false`,
    ]);
    const failures = retiredThreadDifferences(live().slice(0, 1), live(), at);
    expect(failures.length).toBeGreaterThan(0);
    for (const failure of failures) expect(failure).toStartWith(`${at}.stages`);
  });

  test("a live control that draws no fold at any stage fails, since it holds the retired folds to nothing", () => {
    const unfolded = live().map((each) => ({ ...each, folds: [] }));
    expect(retiredThreadDifferences(unfolded, unfolded, at)).toEqual([
      `${at}: the base live control draws no fold at any stage, so no retired fold is held to it`,
    ]);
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

  test("uses the current alias map for a reply written after the observer was installed", () => {
    const entry = reverseStage("b", holding, "current");
    const id = "a-reply-created-after-open";
    const body = `The reply may quote its own identifier ${id}.`;
    entry.stage.authoritative.turns.push(message("reverse-pin/reply", body));
    entry.stage.drawn.turns.push(message(id, body));
    expect(reversePinDifferences(entry, "agent/root")).toContain(
      `new-client:withdrawal.drawn.turns.2.id: "reverse-pin/reply" -> "${id}"`
    );
    const drawn = aliasConversationDrawn(entry.stage.drawn, { [id]: "reverse-pin/reply" });
    expect(
      reversePinDifferences({ ...entry, stage: { ...entry.stage, drawn } }, "agent/root")
    ).toEqual([]);
    expect(drawn.turns[2].body).toBe(body);
    expect(entry.stage.drawn.turns[2].id).toBe(id);
    const wrong = aliasConversationDrawn(entry.stage.drawn, {
      "a-different-reply": "reverse-pin/reply",
    });
    expect(
      reversePinDifferences({ ...entry, stage: { ...entry.stage, drawn: wrong } }, "agent/root")
        .length
    ).toBeGreaterThan(0);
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

  test("reads the renamed AgentName after navigation links to the same live view", () => {
    const page = new Window();
    try {
      page.document.body.innerHTML = `
        <section data-testid="inbox-pane">
          <header>
            <span title="Old session">Old session</span>
            <a data-inbox-owner href="/agents/selected/live">Open page</a>
          </header>
          <section data-inbox-thread="root">
            <p><a href="/agents/selected/live">Live view</a></p>
            <article data-inbox-thread-turn="reply">
              <span data-agent-name="selected" data-agent-state="running">
                <span aria-label="Running" role="img"></span><a href="/agents/selected/live">Renamed</a> (for Alice)
              </span>
            </article>
          </section>
        </section>`;
      const pane = page.document.querySelector('[data-testid="inbox-pane"]');
      expect(pane?.querySelector(conversationNameSelector("selected"))?.textContent).toBe(
        "Renamed"
      );
    } finally {
      page.close();
    }
  });

  for (const name of ["Old session", null]) {
    test(`rejects a ${name === null ? "missing" : "stale"} selected name despite other renamed text`, () => {
      const page = new Window();
      try {
        page.document.body.innerHTML = `
          <section data-testid="inbox-pane">
            <a data-inbox-owner href="/agents/selected/live">Open page</a>
            <p>Renamed</p>
            <a href="/agents/selected/live">Renamed</a>
            <span data-agent-name="other"><a href="/agents/other/live">Renamed</a></span>
            ${
              name === null
                ? ""
                : `<span data-agent-name="selected"><a href="/agents/selected/live">${name}</a></span>`
            }
          </section>`;
        const pane = page.document.querySelector('[data-testid="inbox-pane"]');
        const observed =
          pane?.querySelector(conversationNameSelector("selected"))?.textContent ?? "";
        expect(observed).toBe(name ?? "");
        const proofs = frozenProofs();
        const update = proofs[0].updates?.find((update) => update.kind === "registry-rename");
        if (update?.titles === undefined) throw new Error("missing registry update fixture");
        update.titles.selected = observed;
        expect(selectedProofDifferences(proofs).some((failure) => failure.includes("title"))).toBe(
          true
        );
      } finally {
        page.close();
      }
    });
  }
});

function frozenProofs(): SelectedConversationProof[] {
  const current = selectedConversation().records.at(-1)?.correction?.stages[3];
  if (current === undefined) throw new Error("missing selected stage fixture");
  const stage = structuredClone(current);
  stage.authoritative.source = {
    commit: THREAD_BASE,
    process: "b",
    path: "/api/v1/messages/agent/root",
    membershipPath: "/api/v1/me/replies?kind=agent&state=inbox",
  };
  const old = structuredClone(stage.authoritative);
  old.turns[0].withdrawn = false;
  old.turns[1] = message("agent/reply", "Reply current", true);
  const interaction = { draft: "Kept draft", focused: true, start: 2, end: 5 };
  const scope = {
    session: "session",
    root: "agent/root",
    members: ["agent/root", "agent/reply"],
    windows: [["other/root"]],
    requests: [
      {
        method: "GET",
        path: "/api/v1/agents/session/messages",
        status: 200,
        roots: ["other/root"],
        members: ["other/root", "other/reply"],
      },
      {
        method: "GET",
        path: "/api/v1/agents/session/messages?root=agent/root",
        status: 200,
        roots: ["agent/root"],
        members: ["agent/root", "agent/reply"],
      },
    ],
  };
  const stages = [
    "selected",
    "read",
    "edit-refused",
    "refresh",
    "withdrawn",
    "registry-updated",
    "replied",
  ].map((key) => {
    const value = { ...structuredClone(stage), key };
    if (key === "selected" || key === "read" || key === "edit-refused" || key === "refresh") {
      value.authoritative.turns = [
        message("agent/root", "Root current"),
        message("agent/reply", "Reply current", key === "selected"),
      ];
      value.drawn.turns = structuredClone(value.authoritative.turns);
    }
    if (key === "replied") {
      value.authoritative.turns.push(message("agent/answer", "Answer current", true));
      value.drawn.turns = structuredClone(value.authoritative.turns);
    }
    return value;
  });
  const other = structuredClone(stage);
  other.key = "other-reader";
  other.authoritative.reader = "bob";
  other.authoritative.admitted = false;
  other.drawn = {
    ...other.drawn,
    reader: "bob",
    selected: false,
    root: null,
    turns: [],
  };
  const updates = (["refresh", "withdrawal", "registry-rename", "reply"] as const).map((kind) => ({
    kind,
    reader: "alice",
    mutatedAt: 50,
    releasedAt: 100,
    seats: { ...CANDIDATE_BASE },
    selected: {
      releasedAt: 100,
      releaseFrame: 0,
      receipt: {
        at: 105,
        kind:
          kind === "registry-rename" ? ("fetch-promise" as const) : ("websocket-message" as const),
        ids: [kind === "registry-rename" ? "/api/v1/agents/states:20" : "event-1"],
      },
      receiptFrame: 0,
      contentAt: 112,
      paintedAt: 133,
      paintedFrame: 2,
      framePeriodMs: 16.6667,
      focusVisible: true,
    },
    control: {
      releasedAt: 100,
      releaseFrame: 0,
      receipt: {
        at: 105,
        kind:
          kind === "registry-rename" ? ("fetch-promise" as const) : ("websocket-message" as const),
        ids: [kind === "registry-rename" ? "/api/v1/agents/states:20" : "event-1"],
      },
      receiptFrame: 0,
      contentAt: 115,
      paintedAt: 133,
      paintedFrame: 2,
      framePeriodMs: 16.6667,
      focusVisible: true,
    },
    nativePaint: { selected: nativePaintFixture(), control: nativePaintFixture() },
    observations: {
      selected: browserObservation(kind === "registry-rename"),
      control: browserObservation(kind === "registry-rename"),
    },
    readSetup: pairReadSetup(),
    selectedContent: structuredClone(stage.authoritative),
    controlContent: structuredClone(stage.authoritative),
    selectedEvents: kind === "registry-rename" ? [] : ["event-1"],
    controlEvents: kind === "registry-rename" ? [] : ["event-1"],
    selectedResponsePolicy: kind === "registry-rename" ? ("held" as const) : ("unheld" as const),
    controlResponsePolicy: kind === "registry-rename" ? ("held" as const) : ("unheld" as const),
    ...(kind === "registry-rename"
      ? {
          titles: { expected: "Renamed", selected: "Renamed", control: "Renamed" },
          registryDelivery: {
            selected: {
              pollIntervalBeforeMs: 1_000,
              pollIntervalAfterMs: 1_000,
              reads: [
                {
                  path: "/api/v1/agents/states?id=session",
                  requestedAt: 60,
                  arrivedAt: 70,
                  hasTitle: true,
                  held: true,
                  forwardedAt: 100,
                },
              ],
            },
            control: {
              pollIntervalBeforeMs: 1_000,
              pollIntervalAfterMs: 1_000,
              reads: [
                {
                  path: "/api/v1/agents",
                  requestedAt: 65,
                  arrivedAt: 75,
                  hasTitle: true,
                  held: true,
                  forwardedAt: 100,
                },
              ],
            },
          },
        }
      : {}),
    settledMs: 3_200,
    registryAnswers: {
      selected: { startedAt: 1_000, landedAt: 1_040 },
      control: { startedAt: 1_000, landedAt: 1_050 },
    },
  }));
  const common = { reader: "alice", root: "agent/root", scope };
  const failed = { pending: false, unavailable: true, turns: 0 };
  const held = { at: 15, drawn: structuredClone(stage.drawn), interaction };
  // The order both builds allow: the held answer is computed (10) before the failure (30), the
  // refresh is queued (40), the held answer is released (50) and delivered (55) with the content
  // it holds, and the follow-up read it lets go (56) draws the failure (65).
  const heldRead = () => ({
    id: "proxy-request-1",
    process: "a",
    path: "/api/v1/agents/session/messages?root=agent/root",
    status: 200,
    computedAt: 10,
    deliveredAt: 55,
    reads: [{ sentAt: 56, status: 503 }],
  });
  const realized = () => [
    { at: 55, drawn: structuredClone(stage.drawn), interaction },
    {
      at: 65,
      drawn: { ...structuredClone(stage.drawn), unavailable: true, root: null, turns: [] },
      interaction,
    },
  ];
  const oracleOf = (kind: SelectedFailure): ConversationStage["authoritative"] => {
    const read = structuredClone(stage.authoritative);
    if (kind === "deleted") read.turns[0] = { ...read.turns[0], deleted: true, body: "" };
    if (kind === "admission-removed") read.admitted = false;
    return read;
  };
  return [
    { ...structuredClone(common), kind: "retention", stages: [...stages, other], updates },
    ...(["stale-selected", "stale-list"] as const).map((kind) => ({
      ...structuredClone(common),
      kind,
      stages: [structuredClone(stage)],
      stale: {
        old: structuredClone(old),
        current: structuredClone(stage.authoritative),
        returned: structuredClone(old.turns),
        listRoots: ["agent/root"],
        oldUnread: true,
        computedAt: 10,
        markedAt: 20,
        changedAt: 30,
        appliedAt: 40,
        releasedAt: 50,
        deliveredAt: 60,
        finishedAt: 70,
        before: interaction,
        after: interaction,
        expectedParent: "agent/reply",
        actualParent: "agent/reply",
        observations: [{ at: 65, drawn: structuredClone(stage.drawn) }],
      },
    })),
    ...SELECTED_FAILURES.map((kind) => ({
      ...structuredClone(common),
      kind,
      stages: [{ ...structuredClone(stage), key: "recovered" }],
      failure: {
        held: { selected: structuredClone(held), control: structuredClone(held) },
        heldReads: { selected: heldRead(), control: heldRead() },
        listed: { at: 20, roots: ["agent/other"] },
        old: { selected: structuredClone(old.turns), control: structuredClone(old.turns) },
        oracle: { selected: oracleOf(kind), control: oracleOf(kind) },
        rootAnswer: { status: 200, roots: [] },
        answered: { selected: { ...failed }, control: { ...failed } },
        changedAt: 30,
        queuedAt: 40,
        releasedAt: 50,
        finishedAt: 70,
        interaction: {
          failed: { selected: { ...interaction }, control: { ...interaction } },
          recovered: { selected: { ...interaction }, control: { ...interaction } },
        },
        observations: { selected: realized(), control: realized() },
      },
    })),
  ];
}

/** A paired page as `withoutRum` leaves it, and one whose server's RUM configuration loaded the
 *  SDK. */
const RUM_ABSENT: PairRumState = { config: false, sdk: false };
const RUM_LOADED: PairRumState = { config: true, sdk: true };

function pairReadSetup(): ConversationReadSetup {
  return {
    readStart: "scheduled",
    minimumIntervalMs: 1000,
    checkedAt: 100,
    selected: { inFlight: 0, lastObservedAt: 20, requests: [] },
    control: { inFlight: 0, lastObservedAt: 20, requests: [] },
    press: {
      preparedAt: 7,
      dispatchedAt: 8,
      finishedAt: 12,
      targets: [0, 1].map(() => ({
        row: "reply:root",
        selectedBefore: "reply:decoy",
        readyAt: 6,
        x: 10,
        y: 20,
      })),
    },
    rum: { selected: { ...RUM_ABSENT }, control: { ...RUM_ABSENT } },
  };
}

const retiredStage = (turns: { id: string; text: string }[]): RetiredQuestionStage => {
  const expected = {
    reader: "alice",
    question: "Which retained reading ships first?",
    options: ["The list", "The thread", "Other"],
    state: "open",
    replies: turns.map((turn) => ({ id: turn.id, body: turn.text, deleted: false, edited: false })),
    menu: [
      { action: "hand-on", disabled: false },
      { action: "decline", disabled: false },
      { action: "define", disabled: true },
    ],
    primary: { name: "Ask back", disabled: true },
    replyComposer: false,
  };
  return {
    source: {
      commit: THREAD_BASE,
      process: "b",
      paths: ["/asks/retired", "/text/retired", "/issue", "/inbox", "/artifact/retired"],
      rules: ["validation", "schema", "owner", "membership", "reader", "state", "menu", "reply"],
    },
    facts: {
      retiredAt: "2026-01-01T00:00:00Z",
      retiredHeader: "?1",
      blockValid: true,
      blockId: "retired-block",
      ownBlock: true,
      member: true,
      ownerOpen: true,
      waitingOnPerson: "alice",
      answer: null,
      readThrough: null,
      schema: {
        pageVersion: 3,
        pageCreatable: 3,
        frozenVersion: 3,
        fleet: [{ version: 3, creatable: 3 }],
      },
      read: {
        readiness: {
          document: `sha256:${"0".repeat(64)}`,
          admission: { state: "refused", code: "DOCUMENT_RETIRED", otherwise: "writable" },
          node: { type: "ask", attrs: { blockId: "retired-block" } },
        },
      },
    },
    expected,
    drawn: { ...structuredClone(expected), retiredNotice: true, retiredContextDrawn: true },
  };
};

function replyPair(key: ReplyPairKey): ReplyUpdatePair {
  const [kind, update] = key.split("/") as [ReplyUpdatePair["thread"], ReplyUpdatePair["update"]];
  const root = turn(`${kind}/root`, "Root words");
  const added = { ...turn(`${kind}/live`, `bob · Paired ${kind} reply added.`), unread: true };
  const edited = {
    ...turn(`${kind}/live`, `bob · edited Paired ${kind} reply edited.`),
    unread: true,
  };
  const [before, after] =
    update === "add"
      ? [[root], [root, added]]
      : update === "edit"
        ? [
            [root, added],
            [root, edited],
          ]
        : [[root, edited], [root]];
  const application = {
    releasedAt: 100,
    releaseFrame: 0,
    receipt: { at: 105, kind: "websocket-message" as const, ids: ["event-1"] },
    receiptFrame: 0,
    contentAt: 112,
    paintedAt: 133,
    paintedFrame: 2,
    framePeriodMs: 16.6667,
    focusVisible: true,
  };
  const event = `${kind === "agent" || kind === "issue-message" ? "message" : "comment"}.${
    update === "add" ? "created" : update === "edit" ? "edited" : "deleted"
  }:reply`;
  return {
    thread: kind,
    update,
    reader: "alice",
    reply: `${kind}/live`,
    text: update === "add" ? `Paired ${kind} reply added.` : `Paired ${kind} reply edited.`,
    mutatedAt: 40,
    answeredAt: 45,
    releasedAt: 100,
    seats: { ...CANDIDATE_BASE },
    selected: { ...application },
    control: { ...application, contentAt: 115 },
    selectedEvents: [event],
    controlEvents: [event],
    arrivals: { selected: [60], control: [70] },
    observations: { selected: browserObservation(), control: browserObservation() },
    readSetup: pairReadSetup(),
    retired:
      kind !== "retired-decision"
        ? undefined
        : {
            kind: "retired-versus-live",
            selectedRoot: "retired",
            controlRoot: "live",
            before: retiredStage(before),
            after: retiredStage(after),
            writes: { selected: "retired-reply", control: "live-reply" },
          },
    before: { selected: structuredClone(before), control: structuredClone(before) },
    after: { selected: structuredClone(after), control: structuredClone(after) },
    witness: { selected: structuredClone(after), control: structuredClone(after) },
    settledMs: 3_200,
    beforeSettledMs: 900,
    navigations: { selected: 0, control: 0 },
    nativePaint: { selected: nativePaintFixture(), control: nativePaintFixture() },
  };
}

const replyPairRecords = () =>
  replyPairKeys().map((key) => ({ key: `reply-pair/${key}`, replyPair: replyPair(key) }));

/** `pair` with its selected page's first paint `frames` frames after its partner's, and its
 *  native witness frames as a recording of that paint holds them. */
const paintedLater = <T extends PaintedPair>(pair: T, frames: number): T => {
  pair.selected.paintedFrame = 2 + frames;
  pair.selected.paintedAt = 100 + Math.round((2 + frames) * 16.6667);
  pair.nativePaint = { selected: nativePaintFixture(2 + frames), control: nativePaintFixture() };
  return pair;
};

describe("the frozen selected-conversation proof", () => {
  test("accepts independent content, bounded reads, late stale answers and relative updates", () => {
    expect(selectedProofDifferences(frozenProofs())).toEqual([]);
  });

  test("refuses a retention proof without a reply to the selected conversation under equal delivery, or without the stage read after it", () => {
    const unreplied = frozenProofs();
    unreplied[0].updates = unreplied[0].updates?.filter((update) => update.kind !== "reply");
    expect(selectedProofDifferences(unreplied)).toEqual([
      "selected-proof:retention.updates.length: 4 -> 3",
      'selected-proof:retention.updates.3: "reply" -> undefined',
    ]);
    const unread = frozenProofs();
    unread[0].stages = unread[0].stages.filter((stage) => stage.key !== "replied");
    const failures = selectedProofDifferences(unread);
    expect(failures).toContain("selected-proof:retention: the frozen oracle observed no reply");
    expect(failures.some((failure) => failure.startsWith("selected-proof:retention.stages"))).toBe(
      true
    );
  });

  for (const form of SELECTED_FAILURES) {
    const at = `selected-proof:${form}`;
    const failing = (
      change: (failure: NonNullable<SelectedConversationProof["failure"]>) => void
    ) => {
      const proofs = frozenProofs();
      const proof = proofs.find((entry) => entry.kind === form);
      if (proof?.failure === undefined) throw new Error(`missing ${form} fixture`);
      change(proof.failure);
      return selectedProofDifferences(proofs);
    };
    const content = JSON.stringify({ pending: false, unavailable: false, turns: 2 });
    const pending = JSON.stringify({ pending: true, unavailable: false, turns: 2 });
    const failed = JSON.stringify({ pending: false, unavailable: true, turns: 0 });

    test(`passes a ${form} proof in the order the refetch hold gives: the older answer delivered, then the follow-up read drawing the failure on both pages`, () => {
      expect(failing(() => undefined)).toEqual([]);
    });

    test(`${form === "admission-removed" ? "passes" : "refuses"} a ${form} proof in which neither page sent a read after the held answer`, () => {
      expect(
        failing((failure) => {
          failure.heldReads.selected.reads = [];
          failure.heldReads.control.reads = [];
        })
      ).toEqual(
        form === "admission-removed"
          ? []
          : (["selected", "control"] as const).map(
              (side) => `${at}.${side}: no follow-up read was answered after the held answer`
            )
      );
    });

    test(`refuses a ${form} proof whose released older answer draws the old content again after the failure`, () => {
      expect(
        failing((failure) => {
          failure.observations.selected.push({
            at: 68,
            drawn: structuredClone(failure.held.selected.drawn),
            interaction: failure.interaction.failed.selected,
          });
        })
      ).toEqual([
        `${at}.selected: ${content} drawn after the failure ${failed}`,
        `${at}.views: the candidate drew ${content}, ${failed}, ${content} where the control drew ${content}, ${failed}`,
      ]);
    });

    test(`refuses a ${form} proof whose candidate draws a view the control never draws`, () => {
      expect(
        failing((failure) => {
          failure.observations.selected.splice(1, 0, {
            at: 60,
            drawn: {
              ...structuredClone(failure.held.selected.drawn),
              turns: failure.held.selected.drawn.turns.slice(1),
            },
            interaction: failure.interaction.failed.selected,
          });
        })
      ).toEqual([
        `${at}.views: the candidate drew ${content}, ${JSON.stringify({ pending: false, unavailable: false, turns: 1 })}, ${failed} where the control drew ${content}, ${failed}`,
      ]);
    });

    test(`refuses a ${form} proof whose candidate loses a draft the base control keeps once the failure is drawn`, () => {
      expect(
        failing((failure) => {
          failure.interaction.failed.selected = {
            draft: null,
            focused: false,
            start: null,
            end: null,
          };
        })
      ).toEqual([
        `${at}.interaction.failed.draft: "Kept draft" -> null`,
        `${at}.interaction.failed.focused: true -> false`,
        `${at}.interaction.failed.start: 2 -> null`,
        `${at}.interaction.failed.end: 5 -> null`,
      ]);
    });

    test(`refuses a ${form} proof whose candidate drew otherwise than the base control while held or once failed, whose page read again while its read was held, whose held answer was computed after the failure, or whose form did not take`, () => {
      expect(
        failing((failure) => {
          failure.held.selected.drawn.pending = true;
        })
      ).toEqual([
        `${at}.held.pending: false -> true`,
        `${at}.views: the candidate drew ${pending}, ${content}, ${failed} where the control drew ${content}, ${failed}`,
      ]);
      expect(
        failing((failure) => {
          failure.answered.selected = { pending: false, unavailable: false, turns: 2 };
          failure.observations.selected[1].drawn = structuredClone(failure.held.selected.drawn);
        })
      ).toEqual([
        `${at}.answered.unavailable: true -> false`,
        `${at}.answered.turns: 0 -> 2`,
        `${at}.views: the candidate drew ${content} where the control drew ${content}, ${failed}`,
      ]);
      expect(
        failing((failure) => {
          failure.interaction.recovered.selected = {
            ...failure.interaction.recovered.control,
            focused: false,
          };
        })
      ).toEqual([`${at}.interaction.recovered.focused: true -> false`]);
      expect(
        failing((failure) => {
          failure.oracle.selected = structuredClone(failure.oracle.selected);
          failure.oracle.selected.status = 404;
          failure.oracle.selected.code = "NOT_FOUND";
          failure.oracle.selected.turns = [];
        })
      ).toEqual([`${at}.oracle.status: 200 -> 404`, `${at}.oracle.code: null -> "NOT_FOUND"`]);
      expect(
        failing((failure) => {
          failure.heldReads.selected.computedAt = failure.changedAt;
        })
      ).toEqual([`${at}: invalid failure delivery order`]);
      expect(
        failing((failure) => {
          failure.heldReads.control.reads.unshift({ sentAt: 45, status: 200 });
        })
      ).toEqual([
        `${at}.control: the page read its conversation again while its held read was out`,
      ]);
      expect(
        failing((failure) => {
          failure.heldReads.selected.reads = [];
        })
      ).toEqual(
        form === "admission-removed"
          ? []
          : [`${at}.selected: no follow-up read was answered after the held answer`]
      );
      expect(
        failing((failure) => {
          failure.listed.roots.push("agent/root");
        })
      ).toEqual([
        `${at}: the selected page's list answer before the failure holds the root, so the page draws it from the list and never reads the failure`,
      ]);
      expect(
        failing((failure) => {
          failure.listed.at = failure.changedAt;
        })
      ).toEqual([
        `${at}: no answer of the session's list reached the selected page before the failure`,
      ]);
      if (form === "deleted")
        expect(
          failing((failure) => {
            for (const read of [failure.oracle.selected, failure.oracle.control])
              read.turns[0] = { ...read.turns[0], deleted: false, body: "Root current" };
          })
        ).toEqual([`${at}: the frozen oracle does not read the root as deleted`]);
      if (form === "admission-removed")
        expect(
          failing((failure) => {
            failure.oracle.selected.admitted = true;
            failure.oracle.control.admitted = true;
          })
        ).toEqual([`${at}: the frozen oracle still admits the reader`]);
      const uncovered = frozenProofs().filter((proof) => proof.kind !== form);
      expect(selectedProofDifferences(uncovered)[0]).toStartWith("selected-proof:coverage");
    });
  }

  /** `form`'s proof with each page drawing the conversation, then the empty view a dismissed
   *  thread leaves, and `pendingOn` drawing a pending view between them whose two samples are
   *  `span` ms apart: after the empty view where `after` is set, else before it. */
  const pendingSequence = (
    form: SelectedFailure,
    pendingOn: "selected" | "control",
    span: number,
    after = false
  ) => {
    const proofs = frozenProofs();
    const failure = proofs.find((entry) => entry.kind === form)?.failure;
    if (failure === undefined) throw new Error(`missing ${form} fixture`);
    const content = failure.held.selected.drawn;
    const empty = { ...structuredClone(content), selected: false, root: null, turns: [] };
    const interaction = failure.interaction.failed.selected;
    failure.answered = {
      selected: { pending: false, unavailable: false, turns: 0 },
      control: { pending: false, unavailable: false, turns: 0 },
    };
    failure.finishedAt = 200;
    for (const side of ["selected", "control"] as const) {
      const pending =
        side === pendingOn
          ? [60, 60 + span].map((at) => ({ at, drawn: { ...empty, pending: true }, interaction }))
          : [];
      const emptied = [{ at: 65 + span, drawn: structuredClone(empty), interaction }];
      failure.observations[side] = [
        { at: 55, drawn: structuredClone(content), interaction },
        ...(after ? [...emptied, ...pending] : [...pending, ...emptied]),
      ];
    }
    return selectedProofDifferences(proofs);
  };
  const views = (...drawn: string[]) => drawn.join(", ");
  const shown = JSON.stringify({ pending: false, unavailable: false, turns: 2 });
  const waiting = JSON.stringify({ pending: true, unavailable: false, turns: 0 });
  const emptied = JSON.stringify({ pending: false, unavailable: false, turns: 0 });

  for (const [run, pendingOn] of [
    ["oc-accept3", "selected"],
    ["oc-accept2", "control"],
  ] as const) {
    const [candidate, control] =
      pendingOn === "selected"
        ? [views(shown, waiting, emptied), views(shown, emptied)]
        : [views(shown, emptied), views(shown, waiting, emptied)];
    const at = "selected-proof:admission-removed";

    test(`passes an admission-removed proof whose ${pendingOn} page drops the thread through one pending frame, as in run ${run}`, () => {
      expect(pendingSequence("admission-removed", pendingOn, 2)).toEqual([]);
    });

    test(`refuses an admission-removed proof whose ${pendingOn} page holds the pending view over 34 ms, or draws it where the other page does not bracket it, as in run ${run} otherwise`, () => {
      expect(pendingSequence("admission-removed", pendingOn, 35)).toEqual([
        `${at}.views: the candidate drew ${candidate} where the control drew ${control}`,
      ]);
      expect(pendingSequence("admission-removed", pendingOn, 2, true)).toEqual([
        `${at}.${pendingOn}: ${waiting} drawn after the failure ${emptied}`,
        `${at}.views: the candidate drew ${
          pendingOn === "selected" ? views(shown, emptied, waiting) : views(shown, emptied)
        } where the control drew ${
          pendingOn === "selected" ? views(shown, emptied) : views(shown, emptied, waiting)
        }`,
      ]);
    });
  }

  test("refuses the same one-frame pending view in a deleted proof, whose sequences stay whole", () => {
    expect(pendingSequence("deleted", "selected", 2)).toEqual([
      `selected-proof:deleted.views: the candidate drew ${views(shown, waiting, emptied)} where the control drew ${views(shown, emptied)}`,
    ]);
  });

  test("records a retention update's drawn content failure as its pair's content result, and an oracle read that failed, was refused or answered another reader or conversation, or a name not read, as none", () => {
    const [retention] = frozenProofs();
    const stage = retention.stages.find((entry) => entry.key === "refresh");
    const update = retention.updates?.find((entry) => entry.kind === "refresh");
    if (stage === undefined || update === undefined) throw new Error("missing refresh fixture");
    const unread = structuredClone(stage);
    unread.authoritative.reader = "bob";
    expect(conversationStageDifferences(unread, "alice", "agent/root")).not.toEqual([]);
    expect(stageContentDifferences(unread, "alice", "agent/root")).toEqual([]);
    for (const refuse of [
      (read: typeof stage.authoritative) => {
        read.reader = "bob";
      },
      (read: typeof stage.authoritative) => {
        read.status = 403;
      },
      (read: typeof stage.authoritative) => {
        read.admitted = false;
      },
      (read: typeof stage.authoritative) => {
        read.root = "other/root";
      },
      (read: typeof stage.authoritative) => {
        read.turns = read.turns.slice(1);
      },
    ]) {
      const refused = structuredClone(stage);
      refuse(refused.authoritative);
      refused.drawn.turns[1].body = "A reply body drawn against a refused read.";
      expect(conversationStageDifferences(refused, "alice", "agent/root")).not.toEqual([]);
      expect(stageContentDifferences(refused, "alice", "agent/root")).toEqual([]);
    }
    const wordless = structuredClone(stage);
    wordless.authoritative.turns[1].body = "";
    expect(conversationStageDifferences(wordless, "alice", "agent/root")).toEqual([
      "selected-agent-current:refresh.drawn.turns.1: the authoritative message has no rendered words",
    ]);
    expect(stageContentDifferences(wordless, "alice", "agent/root")).toEqual([]);
    const rename = retention.updates?.find((entry) => entry.kind === "registry-rename");
    if (rename === undefined) throw new Error("missing rename fixture");
    const named = structuredClone(rename);
    named.titles = { expected: "Renamed", selected: "Renamed", control: "Old name" };
    expect(relativeUpdateContentDifferences(named, "rename")).toEqual([
      'rename.title: "Old name" -> "Renamed"',
    ]);
    named.titles = { expected: "Renamed", selected: "", control: "Renamed" };
    expect(relativeUpdateContentDifferences(named, "rename")).toEqual([
      'rename.title: "Renamed" -> ""',
    ]);
    const control = structuredClone(rename);
    control.controlMismatch = ["control: selected-agent-current:refresh.drawn.turns.1.body: x"];
    expect(relativeUpdateContentDifferences(control, "rename")).toEqual(control.controlMismatch);
    expect(relativeUpdateDifferences(control, "alice", "rename")).toEqual(
      expect.arrayContaining(control.controlMismatch)
    );
    stage.drawn.turns[1].body = "A reply body only the candidate drew.";
    const drawn = stageContentDifferences(stage, "alice", "agent/root");
    expect(drawn).toEqual([
      'selected-agent-current:refresh.drawn.turns.1.body: "A reply body only the candidate drew." -> expected "Reply current"',
    ]);
    update.mismatch = drawn;
    expect(relativeUpdateDifferences(update, "alice", "refresh")).toEqual(drawn);
    const fixed = JSON.parse(
      readFileSync(
        fileURLToPath(new URL("../acceptance/inbox-thread-parity-launch.json", import.meta.url)),
        "utf8"
      )
    ) as ParityLaunchConfig;
    const block: BlockRecord = {
      job: 1,
      arm: "candidate",
      pairing: "ab",
      first: "selected",
      round: 1,
      runs: 1,
      rows: "selected-conversation",
      offset: 0,
      configSha256: "",
      exit: 1,
    };
    const pairs = () =>
      summarizeBlock(fixed, block, [
        {
          path: "run/parity.json",
          snapshot: {
            records: [{ key: "agent/selected-proof/retention", selectedProof: retention }],
          } as unknown as ParitySnapshot,
        },
      ]);
    const withdrawal = retention.updates?.find((entry) => entry.kind === "withdrawal");
    if (withdrawal === undefined) throw new Error("missing withdrawal fixture");
    withdrawal.oracleFailure = [
      "selected-agent-current:withdrawn.authoritative.admitted: true -> false",
    ];
    expect(relativeUpdateDifferences(withdrawal, "alice", "withdrawal")).toEqual(
      withdrawal.oracleFailure
    );
    const summary = (kind: string) =>
      pairs().find((pair) => pair.kind === `selected-conversation/${kind}`);
    expect(summary("refresh")).toMatchObject({ recorded: true, content: drawn, oracle: [] });
    expect(summary("withdrawal")).toMatchObject({
      recorded: true,
      content: [],
      oracle: withdrawal.oracleFailure,
    });
    expect(summary("registry-rename")).toMatchObject({ recorded: true, content: [], oracle: [] });
  });

  test("keep the selected page's content result on a pair whose control read failed, and give every pair of a row the row's oracle failures", () => {
    const [retention] = frozenProofs();
    const refresh = retention.updates?.find((entry) => entry.kind === "refresh");
    if (refresh === undefined) throw new Error("missing refresh fixture");
    refresh.mismatch = ['selected-agent-current:refresh.drawn.turns.1.body: "x" -> expected "y"'];
    refresh.crashedAfterRead = "Error: the refresh stage was never read";
    expect(relativeUpdateDifferences(refresh, "alice", "refresh")).toContain(
      "refresh: the control page's stage read failed: Error: the refresh stage was never read"
    );
    const fixed = JSON.parse(
      readFileSync(
        fileURLToPath(new URL("../acceptance/inbox-thread-parity-launch.json", import.meta.url)),
        "utf8"
      )
    ) as ParityLaunchConfig;
    const block: BlockRecord = {
      job: 1,
      arm: "candidate",
      pairing: "ab",
      first: "selected",
      round: 1,
      runs: 1,
      rows: "selected-conversation",
      offset: 0,
      configSha256: "",
      exit: 1,
    };
    const oracle = ["selected-agent-current:other-reader.drawn.selected: false -> true"];
    const pairs = summarizeBlock(fixed, block, [
      {
        path: "run/parity.json",
        snapshot: {
          records: [
            {
              key: "agent/selected-proof/retention",
              selectedProof: retention,
              row: { content: [], oracle, checks: [] },
            },
          ],
        } as unknown as ParitySnapshot,
      },
    ]);
    const summary = (kind: string) =>
      pairs.find((pair) => pair.kind === `selected-conversation/${kind}`);
    expect(summary("refresh")).toMatchObject({
      content: refresh.mismatch,
      oracle,
      crashedAfterRead: refresh.crashedAfterRead,
    });
    expect(summary("withdrawal")).toMatchObject({ content: [], oracle, crashedAfterRead: null });
  });

  test("judge a retention pair's content once its pages' reads settled, compare the frame both painted in apart from ids, and leave a pair that never settled no content result but a failed check", () => {
    const [retention] = frozenProofs();
    const refresh = retention.updates?.find((entry) => entry.kind === "refresh");
    if (refresh === undefined) throw new Error("missing refresh fixture");
    const drawnOf = (turns: ConversationStage["drawn"]["turns"], root: string) => ({
      drawn: {
        reader: "alice",
        root,
        selected: true,
        unavailable: false,
        pending: false,
        expanded: true,
        turns: structuredClone(turns),
      },
      title: null,
    });
    expect(relativeUpdateWitnessDifferences(refresh, "refresh")).toBeNull();
    refresh.witness = {
      selected: drawnOf(refresh.selectedContent.turns, "agent/root"),
      control: drawnOf(
        refresh.controlContent.turns.map((turn) => ({ ...turn, id: `control/${turn.id}` })),
        "agent/control-root"
      ),
    };
    expect(relativeUpdateWitnessDifferences(refresh, "refresh")).toEqual([]);
    refresh.witness.selected.drawn.turns[1].body = "A reply only the candidate drew.";
    const witness = relativeUpdateWitnessDifferences(refresh, "refresh") ?? [];
    expect(witness).toHaveLength(1);
    expect(witness[0]).toStartWith("refresh.witness.turns.1.body");
    expect(relativeUpdateContentDifferences(refresh, "refresh")).toEqual([]);
    expect(relativeUpdateDifferences(refresh, "alice", "refresh")).toEqual([]);
    refresh.mismatch = ['selected-agent-current:refresh.drawn.turns.1.body: "x" -> expected "y"'];
    expect(relativeUpdateContentDifferences(refresh, "refresh")).toEqual(refresh.mismatch);
    refresh.settledMs = null;
    expect(relativeUpdateContentDifferences(refresh, "refresh")).toEqual([]);
    expect(relativeUpdateDifferences(refresh, "alice", "refresh")).toContain(
      "refresh: the pages' reads did not settle within 15000 ms of the release"
    );
  });

  test("leave a retention page with no registry answer requested after the release and landed before its content read no usable answer, and record each page's answer", () => {
    const fetch = (path: string, calledAt: number, fetchFulfilledAt: number | null) => ({
      calledAt,
      path,
      event: null,
      timer: null,
      fetchFulfilledAt,
      registryTitles: [],
    });
    const releasedAt = 100;
    const readAt = 300;
    const stale = [fetch("/api/v1/agents/states", 50, 120)];
    expect(freshRegistryAnswer(stale, releasedAt, readAt)).toBeNull();
    const fetches = [
      ...stale,
      fetch("/api/v1/agents/states", 110, 160),
      fetch("/api/v1/agents", 210, 260),
      fetch("/api/v1/agents/states", 250, null),
      fetch("/api/v1/agents/states", 270, 301),
      fetch("/api/v1/conversations/agent", 280, 290),
    ];
    expect(freshRegistryAnswer(fetches, releasedAt, readAt)).toEqual({
      startedAt: 210,
      landedAt: 260,
    });
    expect(freshRegistryAnswer(fetches.slice(0, 2), releasedAt, readAt)).toEqual({
      startedAt: 110,
      landedAt: 160,
    });
    const [retention] = frozenProofs();
    const rename = retention.updates?.find((entry) => entry.kind === "registry-rename");
    if (rename === undefined) throw new Error("missing rename fixture");
    rename.settledMs = 3_200;
    rename.registryAnswers = {
      selected: freshRegistryAnswer(fetches, releasedAt, readAt),
      control: freshRegistryAnswer(stale, releasedAt, readAt),
    };
    rename.mismatch = ['selected-agent-current:registry-updated.drawn.turns.1.body: "x" -> "y"'];
    expect(relativeUpdateSettled(rename)).toBe(false);
    expect(relativeUpdateContentDifferences(rename, "registry-rename")).toEqual([]);
    expect(relativeUpdateDifferences(rename, "alice", "registry-rename")).toContain(
      "registry-rename: the control page applied no registry answer requested after the release before its content was read"
    );
    const fixed = JSON.parse(
      readFileSync(
        fileURLToPath(new URL("../acceptance/inbox-thread-parity-launch.json", import.meta.url)),
        "utf8"
      )
    ) as ParityLaunchConfig;
    const block: BlockRecord = {
      job: 1,
      arm: "candidate",
      pairing: "ab",
      first: "selected",
      round: 1,
      runs: 1,
      rows: "selected-conversation",
      offset: 0,
      configSha256: "",
      exit: 0,
    };
    const summarize = () =>
      summarizeBlock(fixed, block, [
        {
          path: "run/parity.json",
          snapshot: {
            records: [{ key: "agent/selected-proof/retention", selectedProof: retention }],
          } as unknown as ParitySnapshot,
        },
      ]).find((pair) => pair.kind === "selected-conversation/registry-rename") as PairSummary;
    expect(summarize()).toMatchObject({ unsettled: true, content: [] });
    expect(pairState(summarize(), "none")).toBe("unsettled");
    rename.registryAnswers.control = { startedAt: 120, landedAt: 180 };
    expect(relativeUpdateSettled(rename)).toBe(true);
    expect(summarize()).toMatchObject({ unsettled: false, content: rename.mismatch });
  });

  test("settle a pair's pages once no read is in flight on either for 1.2 s and at least the given time has passed", () => {
    const quiet = { inFlight: 0, quietSince: 1_800 };
    expect(readsSettled([quiet, quiet], 3_000, 3_000)).toBe(true);
    expect(readsSettled([quiet, quiet], 2_999, 0)).toBe(false);
    expect(readsSettled([quiet, quiet], 3_000, 3_001)).toBe(false);
    expect(readsSettled([quiet, { inFlight: 1, quietSince: 0 }], 3_000, 3_000)).toBe(false);
    expect(readsSettled([quiet, { inFlight: 0, quietSince: 1_801 }], 3_000, 3_000)).toBe(false);
  });

  test("leave a pair with no usable answer where its settle time is missing or past the 15 s bound, a retention page's fresh registry answer is missing, or the reads before a reply change did not settle, and record no witness where a page never painted", () => {
    const [retention] = frozenProofs();
    const refresh = retention.updates?.find((entry) => entry.kind === "refresh");
    if (refresh === undefined) throw new Error("missing refresh fixture");
    expect(relativeUpdateSettled(refresh)).toBe(true);
    refresh.settledMs = 15_000;
    expect(relativeUpdateSettled(refresh)).toBe(true);
    refresh.settledMs = 15_001;
    expect(relativeUpdateSettled(refresh)).toBe(false);
    expect(relativeUpdateDifferences(refresh, "alice", "refresh")).toContain(
      "refresh: the pages' reads did not settle within 15000 ms of the release"
    );
    delete refresh.settledMs;
    expect(relativeUpdateSettled(refresh)).toBe(false);
    refresh.settledMs = 3_200;
    const answers = refresh.registryAnswers;
    delete refresh.registryAnswers;
    expect(relativeUpdateSettled(refresh)).toBe(false);
    refresh.registryAnswers = { selected: answers?.selected ?? null } as typeof answers;
    expect(relativeUpdateSettled(refresh)).toBe(false);
    expect(relativeUpdateDifferences(refresh, "alice", "refresh")).toContain(
      "refresh: the control page applied no registry answer requested after the release before its content was read"
    );
    refresh.registryAnswers = answers;
    refresh.witness = {
      selected: { drawn: retention.stages[0].drawn, title: null },
      control: { drawn: retention.stages[0].drawn, title: null },
    };
    expect(relativeUpdateWitnessDifferences(refresh, "refresh")).toEqual([]);
    refresh.control.paintedFrame = null;
    expect(relativeUpdateWitnessDifferences(refresh, "refresh")).toBeNull();
    const key = "issue-comment/edit";
    const reply = replyPair(key);
    reply.after.selected = structuredClone(reply.before.selected);
    expect(replyPairSettled(reply)).toBe(true);
    expect(replyPairContentDifferences(reply, key)).not.toEqual([]);
    reply.settledMs = 15_001;
    expect(replyPairContentDifferences(reply, key)).toEqual([]);
    reply.settledMs = 3_200;
    reply.beforeSettledMs = null;
    expect(replyPairContentDifferences(reply, key)).toEqual([]);
    expect(replyPairDifferences(reply, key)).toContain(
      `${key}: the pages' reads before the change did not settle within 15000 ms of the wait's start`
    );
    expect(replyPairDifferences(reply, key)).not.toContain(
      `${key}: the pages' reads did not settle within 15000 ms of the release`
    );
    delete reply.beforeSettledMs;
    expect(replyPairSettled(reply)).toBe(false);
    const unpainted = replyPair(key);
    expect(replyPairWitnessDifferences(unpainted, key)).toEqual([]);
    unpainted.selected.paintedFrame = null;
    expect(replyPairWitnessDifferences(unpainted, key)).toBeNull();
  });

  test("settle only within the bound: a wait that starts past it is unsettled however quiet the pages are, and one that starts before the release floor waits for it", async () => {
    let clock = 10_000;
    const now = spyOn(Date, "now").mockImplementation(() => clock);
    try {
      // A read of `ticking` moves the clock on a tenth of a second, so each poll of the wait reads
      // a later time whatever its real pause took.
      const page = (reads: PageReads, onRead = () => {}) =>
        ({
          evaluate: async () => {
            onRead();
            return { ...reads };
          },
        }) as unknown as Pick<Page, "evaluate">;
      const quiet = page({ inFlight: 0, quietSince: 0 });
      const ticking = page({ inFlight: 0, quietSince: 0 }, () => {
        clock += 100;
      });
      expect(await waitForSettledReads([quiet, quiet], clock - 20_000, clock - 5_000)).toBeNull();
      const floor = clock + 250;
      expect(
        await waitForSettledReads([ticking, quiet], floor, floor + 5_000)
      ).toBeGreaterThanOrEqual(floor);
      const busy = page({ inFlight: 1, quietSince: 0 });
      expect(await waitForSettledReads([ticking, busy], 0, clock + 250)).toBeNull();
    } finally {
      now.mockRestore();
    }
  });

  test("read content again while a read is in flight on its page, within the bound, and say whether the last read was quiet", async () => {
    const now = spyOn(Date, "now").mockReturnValue(10_000);
    try {
      const reads = [
        { value: "while a read answers", inFlight: 1 },
        { value: "settled", inFlight: 0 },
      ];
      let index = 0;
      expect(await readQuietly(async () => reads[index++], 15_000)).toEqual({
        value: "settled",
        quiet: true,
      });
      expect(index).toBe(2);
      expect(await readQuietly(async () => ({ value: "busy", inFlight: 2 }), 9_999)).toEqual({
        value: "busy",
        quiet: false,
      });
    } finally {
      now.mockRestore();
    }
  });

  test("count every API read and the identity read toward the quiet time, and let a registry poll keep a page from settling while in flight without restarting it", async () => {
    let script: ((polls: readonly string[]) => void) | undefined;
    let polls: readonly string[] = [];
    await observePairPage({
      addInitScript: async (run: (polls: readonly string[]) => void, value: readonly string[]) => {
        script = run;
        polls = value;
      },
    } as unknown as Page);
    const win = new Window({ url: "http://localhost/" });
    const pending: ((response: Response) => void)[] = [];
    Object.assign(win, {
      fetch: () => {
        const { promise, resolve } = Promise.withResolvers<Response>();
        pending.push(resolve);
        return promise;
      },
    });
    const saved = Object.fromEntries(
      (["window", "document", "location"] as const).map((name) => [
        name,
        Reflect.get(globalThis, name),
      ])
    );
    Object.assign(globalThis, { window: win, document: win.document, location: win.location });
    try {
      script?.(polls);
      const reads = Reflect.get(win, "__pairReads") as PageReads;
      const call = (path: string) =>
        (win.fetch as unknown as (path: string) => Promise<Response>)(path);
      reads.quietSince = 0;
      const whoami = call("/auth/whoami");
      expect(reads.inFlight).toBe(1);
      pending.shift()?.(new Response("{}"));
      await whoami;
      expect(reads.inFlight).toBe(0);
      expect(reads.quietSince).toBeGreaterThan(0);
      reads.quietSince = 0;
      const poll = call("/api/v1/agents/states");
      expect(reads.inFlight).toBe(1);
      expect(readsSettled([reads], 10_000, 0)).toBe(false);
      pending.shift()?.(new Response("[]"));
      await poll;
      expect(reads).toEqual({ inFlight: 0, quietSince: 0 });
      expect(readsSettled([reads], 10_000, 0)).toBe(true);
      const read = call("/api/v1/conversations/agent");
      pending.shift()?.(new Response("{}"));
      await read;
      expect(reads.quietSince).toBeGreaterThan(0);
    } finally {
      Object.assign(globalThis, saved);
    }
  });

  test("check that the other reader's page and the edit attempt reached the selected seat's build, and give that check to every pair of the row", () => {
    const base = "/assets/index-CdUmUIpL.js";
    const candidate = "/assets/index-DDAZSiT1.js";
    const page = "the other reader's page loaded";
    expect(seatDifferences(page, "b", base, base)).toEqual([]);
    const wrong = seatDifferences(page, "b", base, candidate);
    expect(wrong).toEqual([
      `row: off its seat: the other reader's page loaded ${candidate}, not build b's ${base}`,
    ]);
    expect(seatDifferences(page, "a", candidate, null)).toEqual([
      `row: off its seat: the other reader's page loaded nothing, not build a's ${candidate}`,
    ]);
    expect(
      seatDifferences("the edit attempt was answered by", "b", "process b", "process a")
    ).toEqual([
      "row: off its seat: the edit attempt was answered by process a, not build b's process b",
    ]);
    const [retention] = frozenProofs();
    for (const update of retention.updates ?? []) update.seats = { ...BASE_BASE };
    const fixed = JSON.parse(
      readFileSync(
        fileURLToPath(new URL("../acceptance/inbox-thread-parity-launch.json", import.meta.url)),
        "utf8"
      )
    ) as ParityLaunchConfig;
    const pairs = summarizeBlock(
      fixed,
      {
        job: 1,
        arm: "candidate",
        pairing: "bb",
        first: "selected",
        round: 1,
        runs: 1,
        rows: "selected-conversation",
        offset: 0,
        configSha256: "",
        exit: 1,
      },
      [
        {
          path: "run/parity.json",
          snapshot: {
            records: [
              {
                key: "agent/selected-proof/retention",
                selectedProof: retention,
                row: { content: [], oracle: [], checks: wrong },
              },
            ],
          } as unknown as ParitySnapshot,
        },
      ]
    );
    expect(pairs).toHaveLength(4);
    for (const pair of pairs) {
      expect(pair.checks).toContain(wrong[0]);
      expect(pairState(pair, "none")).toBe("check failed");
    }
  });

  test("leave no recorded pair of a retention row measured when the row failed or was cut off after its pairs", () => {
    const fixed = JSON.parse(
      readFileSync(
        fileURLToPath(new URL("../acceptance/inbox-thread-parity-launch.json", import.meta.url)),
        "utf8"
      )
    ) as ParityLaunchConfig;
    const states = (row: { content: string[]; oracle: string[]; checks: string[] }) => {
      const [retention] = frozenProofs();
      return summarizeBlock(
        fixed,
        {
          job: 1,
          arm: "candidate",
          pairing: "ab",
          first: "selected",
          round: 1,
          runs: 1,
          rows: "selected-conversation",
          offset: 0,
          configSha256: "",
          exit: 1,
        },
        [
          {
            path: "run/parity.json",
            snapshot: {
              records: [{ key: "agent/selected-proof/retention", selectedProof: retention, row }],
            } as unknown as ParitySnapshot,
          },
        ]
      ).map((pair) => pairState(pair, "none"));
    };
    const clean = { content: [], oracle: [], checks: [] };
    expect(states(rowRecord(clean, true))).toEqual(Array(4).fill("not later"));
    expect(rowRecord(clean, false).checks).toEqual([ROW_UNFINISHED]);
    expect(states(rowRecord(clean, false))).toEqual(Array(4).fill("check failed"));
    const failed: { content: string[]; oracle: string[]; checks: string[] } = {
      content: [],
      oracle: [],
      checks: [],
    };
    failRow(failed, new Error("the other reader's page never drew"));
    expect(failed.checks).toEqual([
      "row: the row failed after its pairs were recorded: Error: the other reader's page never drew",
    ]);
    expect(states(rowRecord(failed, true))).toEqual(Array(4).fill("check failed"));
  });

  test("rejects a candidate oracle even when the wrong actual and expected content agree", () => {
    const proofs = frozenProofs();
    const stage = proofs[0].stages[0];
    stage.authoritative.source = {
      commit: "candidate",
      process: "a",
      path: "/api/v1/agents/session/messages?root=agent/root",
      membershipPath: "/api/v1/me/replies?kind=agent&state=inbox",
    };
    stage.authoritative.turns = [message("agent/root", "Common wrong content")];
    stage.drawn.turns = structuredClone(stage.authoritative.turns);
    expect(selectedProofDifferences(proofs).some((failure) => failure.includes("oracle"))).toBe(
      true
    );
  });

  test("rejects a held request that was not computed before the write", () => {
    const proofs = frozenProofs();
    const stale = proofs[1].stale;
    if (stale === undefined) throw new Error("missing stale fixture");
    stale.computedAt = 35;
    expect(selectedProofDifferences(proofs).some((failure) => failure.includes("order"))).toBe(
      true
    );
  });

  test("rejects an old list captured after marks or without its old root and New state", () => {
    for (const change of ["after-marks", "missing-root", "read"] as const) {
      const proofs = frozenProofs();
      const stale = proofs[2].stale;
      if (stale === undefined) throw new Error("missing stale fixture");
      if (change === "after-marks") stale.markedAt = 5;
      else if (change === "missing-root") stale.listRoots = [];
      else stale.oldUnread = false;
      expect(selectedProofDifferences(proofs).some((failure) => failure.includes("old-list"))).toBe(
        true
      );
    }
  });

  for (const kind of ["refresh", "withdrawal", "registry-rename"] as const) {
    test(`counts a ${kind} that first paints a frame later than its partner, without rejecting the pair`, () => {
      const proofs = frozenProofs();
      const update = proofs[0].updates?.find((entry) => entry.kind === kind);
      if (update === undefined) throw new Error("missing update fixture");
      paintedLater(update, 1);
      expect(selectedProofDifferences(proofs)).toEqual([]);
      expect(paintFramesFromRelease(update)).toEqual({ selected: 3, control: 2 });
    });
  }

  for (const kind of ["refresh", "withdrawal", "registry-rename"] as const) {
    test(`refuses a ${kind} whose pages load RUM unequally, or record no RUM, as unavailable`, () => {
      const failures = (change: (setup: ConversationReadSetup) => void) => {
        const proofs = frozenProofs();
        const setup = proofs[0].updates?.find((entry) => entry.kind === kind)?.readSetup;
        if (setup === undefined) throw new Error("missing update fixture");
        change(setup);
        return selectedProofDifferences(proofs);
      };
      const unequal = failures((setup) => {
        setup.rum = { selected: RUM_LOADED, control: RUM_ABSENT };
      });
      expect(
        unequal.some((failure) =>
          failure.includes("comparative proof unavailable: the pages load RUM unequally")
        )
      ).toBe(true);
      const missing = failures((setup) => {
        delete setup.rum;
      });
      expect(
        missing.some((failure) =>
          failure.includes("comparative proof unavailable: missing each page's RUM state")
        )
      ).toBe(true);
      const equal = failures((setup) => {
        setup.rum = { selected: RUM_LOADED, control: RUM_LOADED };
      });
      expect(equal).toEqual([]);
    });
  }

  test("rejects incomplete proof coverage and unequal delivery", () => {
    const proofs = frozenProofs();
    expect(selectedProofDifferences(proofs.slice(0, 2)).length).toBeGreaterThan(0);
    const update = proofs[0].updates?.[0];
    if (update === undefined) throw new Error("missing update fixture");
    update.controlEvents = ["different-event"];
    expect(selectedProofDifferences(proofs).some((failure) => failure.includes("delivery"))).toBe(
      true
    );
  });
});

describe("equal-delivery reply pairs", () => {
  test("requires an independent retired-question oracle, not the live timing control", () => {
    const pair = replyPair("retired-decision/add");
    delete pair.retired;
    expect(
      replyPairDifferences(pair, "retired-decision/add").some((failure) =>
        failure.includes("missing independent retired-question oracle")
      )
    ).toBe(true);
  });

  test("requires both prepared pointer targets before either real press", () => {
    const pair = replyPair("issue-comment/add");
    delete pair.readSetup?.press;
    expect(
      replyPairDifferences(pair, "issue-comment/add").some((failure) =>
        failure.includes("missing two-phase press setup")
      )
    ).toBe(true);
  });

  test("refuse as unavailable a pair whose pages load RUM unequally or record no RUM", () => {
    for (const key of replyPairKeys()) {
      const unequal = replyPair(key);
      unequal.readSetup = {
        ...pairReadSetup(),
        rum: { selected: RUM_ABSENT, control: RUM_LOADED },
      };
      expect(replyPairDifferences(unequal, key)).toEqual([
        `${key}: comparative proof unavailable: the pages load RUM unequally (selected ${JSON.stringify(RUM_ABSENT)}, control ${JSON.stringify(RUM_LOADED)})`,
      ]);
      const missing = replyPair(key);
      delete missing.readSetup?.rum;
      expect(replyPairDifferences(missing, key)).toEqual([
        `${key}: comparative proof unavailable: missing each page's RUM state at the release`,
      ]);
      const equal = replyPair(key);
      equal.readSetup = { ...pairReadSetup(), rum: { selected: RUM_LOADED, control: RUM_LOADED } };
      expect(replyPairDifferences(equal, key)).toEqual([]);
    }
  });

  test("accept the same first paint frame for every reply update", () => {
    for (const key of replyPairKeys())
      expect(replyPairDifferences(replyPair(key), key)).toEqual([]);
  });

  test("count a pair whose selected page first paints a reply update a frame later, without rejecting it", () => {
    for (const key of replyPairKeys()) {
      const pair = paintedLater(replyPair(key), 1);
      expect(replyPairDifferences(pair, key), key).toEqual([]);
      expect(paintFramesFromRelease(pair), key).toEqual({ selected: 3, control: 2 });
    }
  });

  test("reject a reply pair whose page navigated between the open and the settle, or whose navigations were not counted, for every kind", () => {
    for (const key of replyPairKeys()) {
      for (const side of ["selected", "control"] as const) {
        const reloaded = replyPair(key);
        reloaded.navigations = { selected: 0, control: 0, [side]: 1 };
        expect(replyPairDifferences(reloaded, key), key).toEqual([
          `${key}.navigations.${side}: 0 -> 1`,
        ]);
      }
      const uncounted = replyPair(key);
      delete uncounted.navigations;
      expect(replyPairDifferences(uncounted, key), key).toEqual([
        `${key}: the pages' navigations from the open to the settle were not counted`,
      ]);
    }
  });

  test("reject builds that drew different content after the change", () => {
    const after = replyPair("answered-ask/add");
    after.after.selected.splice(0, 1);
    expect(
      replyPairDifferences(after, "answered-ask/add").some((failure) =>
        failure.startsWith("answered-ask/add.after")
      )
    ).toBe(true);
  });

  test("give a reply pair whose pages drew different content its content result, painted or not, keep a crash after the drawn read on its pair, and list a run that recorded no pair", () => {
    const differing = replyPair("issue-comment/edit");
    differing.before.selected[1].text = "bob · A reply only the candidate drew.";
    const content = replyPairContentDifferences(differing, "issue-comment/edit");
    expect(content).toHaveLength(1);
    expect(content[0]).toStartWith("issue-comment/edit.before");
    expect(replyPairDifferences(differing, "issue-comment/edit")).toEqual(content);
    const undelivered = replyPair("issue-message/edit");
    undelivered.controlEvents = ["message.created:reply"];
    expect(replyPairDifferences(undelivered, "issue-message/edit")).not.toEqual([]);
    expect(replyPairContentDifferences(undelivered, "issue-message/edit")).toEqual([]);
    const unpainted = replyPair("answered-ask/add");
    unpainted.after.selected.splice(0, 1);
    unpainted.selected.paintedFrame = null;
    const late = replyPair("agent/add");
    late.selected.paintedFrame = null;
    const crashed = replyPair("decision/add");
    crashed.crashedAfterRead = "Error: the written ask has no conversation";
    expect(replyPairDifferences(crashed, "decision/add")).toContain(
      "decision/add: a step after the drawn turns were read failed: Error: the written ask has no conversation"
    );
    const fixed = JSON.parse(
      readFileSync(
        fileURLToPath(new URL("../acceptance/inbox-thread-parity-launch.json", import.meta.url)),
        "utf8"
      )
    ) as ParityLaunchConfig;
    const block: BlockRecord = {
      job: 1,
      arm: "candidate",
      pairing: "ab",
      first: "selected",
      round: 1,
      runs: 1,
      rows: "all",
      offset: 0,
      configSha256: "",
      exit: 1,
    };
    const rowed = replyPair("open-ask/add");
    const records = [differing, undelivered, unpainted, late, crashed, rowed].map((replyPair) => ({
      key: `reply-pair/${replyPair.thread}/${replyPair.update}`,
      replyPair,
      ...(replyPair === rowed
        ? { row: { content: ["row: a drawn difference"], checks: ["row: a failed check"] } }
        : {}),
    }));
    rowed.hookDelays = [0, 2];
    const pairs = summarizeBlock(fixed, block, [
      { path: "run/parity.json", snapshot: { records } as unknown as ParitySnapshot },
    ]);
    const summary = (kind: string) => pairs.find((pair) => pair.kind === kind);
    expect(summary("issue-comment/edit")).toMatchObject({
      recorded: true,
      content: replyPairContentDifferences(differing, "reply-pair/issue-comment/edit"),
    });
    expect(summary("issue-message/edit")?.content).toEqual([]);
    expect(summary("issue-message/edit")?.checks).not.toEqual([]);
    expect(summary("answered-ask/add")).toMatchObject({
      frames: null,
      content: replyPairContentDifferences(unpainted, "reply-pair/answered-ask/add"),
    });
    expect(summary("answered-ask/add")?.content).not.toEqual([]);
    expect(summary("agent/add")).toMatchObject({ frames: null, content: [], recorded: true });
    expect(summary("decision/add")).toMatchObject({
      content: [],
      crashedAfterRead: "Error: the written ask has no conversation",
    });
    expect(summary("spec-comment/add")).toMatchObject({
      recorded: false,
      frames: null,
      content: [],
      run: "pair 0",
    });
    expect(summary("open-ask/add")?.content).toContain("row: a drawn difference");
    expect(summary("open-ask/add")?.checks).toContain("row: a failed check");
    expect(summary("open-ask/add")).toMatchObject({ hookDelays: 0, partnerHookDelays: 2 });
  });

  test("judge a reply pair's content once its pages' reads settled: a difference only in the frame both painted in is the witness's, a settled one is content, and a pair that never settled has none and a failed check", () => {
    const key = "issue-comment/edit";
    const transient = replyPair(key);
    transient.witness = {
      selected: structuredClone(transient.before.selected),
      control: structuredClone(transient.after.control),
    };
    expect(replyPairContentDifferences(transient, key)).toEqual([]);
    expect(replyPairDifferences(transient, key)).toEqual([]);
    const witness = replyPairWitnessDifferences(transient, key) ?? [];
    expect(witness).toHaveLength(1);
    expect(witness[0]).toStartWith(`${key}.witness.1.text`);
    const settled = replyPair(key);
    settled.after.selected = structuredClone(settled.before.selected);
    const content = replyPairContentDifferences(settled, key);
    expect(content).toHaveLength(1);
    expect(content[0]).toStartWith(`${key}.after.1.text`);
    expect(replyPairWitnessDifferences(settled, key)).toEqual([]);
    const unsettled = replyPair(key);
    unsettled.after.selected = structuredClone(unsettled.before.selected);
    unsettled.settledMs = null;
    expect(replyPairContentDifferences(unsettled, key)).toEqual([]);
    expect(replyPairDifferences(unsettled, key)).toContain(
      `${key}: the pages' reads did not settle within 15000 ms of the release`
    );
    const unrecorded = replyPair(key);
    delete unrecorded.witness;
    expect(replyPairWitnessDifferences(unrecorded, key)).toBeNull();
    const fixed = JSON.parse(
      readFileSync(
        fileURLToPath(new URL("../acceptance/inbox-thread-parity-launch.json", import.meta.url)),
        "utf8"
      )
    ) as ParityLaunchConfig;
    const block: BlockRecord = {
      job: 1,
      arm: "candidate",
      pairing: "ab",
      first: "selected",
      round: 1,
      runs: 1,
      rows: "all",
      offset: 0,
      configSha256: "",
      exit: 0,
    };
    unsettled.thread = "spec-comment";
    unrecorded.thread = "answered-ask";
    unrecorded.beforeSettledMs = 15_001;
    const records = [transient, unsettled, unrecorded].map((replyPair) => ({
      key: `reply-pair/${replyPair.thread}/${replyPair.update}`,
      replyPair,
    }));
    const pairs = summarizeBlock(fixed, block, [
      { path: "run/parity.json", snapshot: { records } as unknown as ParitySnapshot },
    ]);
    const summary = (kind: string) => pairs.find((pair) => pair.kind === kind);
    expect(summary(key)).toMatchObject({
      content: [],
      unsettled: false,
      witness: replyPairWitnessDifferences(transient, `reply-pair/${key}`),
    });
    expect(pairState(summary(key) as PairSummary, "none")).toBe("not later");
    expect(summary("spec-comment/edit")).toMatchObject({ content: [], unsettled: true });
    expect(pairState(summary("spec-comment/edit") as PairSummary, "none")).toBe("unsettled");
    expect(summary("answered-ask/edit")).toMatchObject({ unsettled: true, witness: null });
  });

  test("judge the retired document candidate/candidate captures, as candidate/base's is judged", () => {
    const calibration = replyPair("retired-decision/edit");
    const proof = calibration.retired;
    if (proof === undefined || proof.after === undefined)
      throw new Error("missing retired fixture");
    proof.kind = "retired-calibration";
    calibration.seats = { selected: "a", control: "a", first: "selected" };
    expect(replyPairContentDifferences(calibration, "retired-decision/edit")).toEqual([]);
    proof.after.drawn.retiredNotice = false;
    expect(replyPairContentDifferences(calibration, "retired-decision/edit")).toEqual([
      "retired-decision/edit.retired.after: the real retired context was not drawn",
    ]);
  });

  test("split a retention row's own failures into drawn differences and checks, leaving each update's to its pair", () => {
    const [retention] = frozenProofs();
    const split = (proof: SelectedConversationProof) =>
      splitRowFailures(retentionRowFailures(proof), proof.stages, "alice", "agent/root");
    expect(retentionRowFailures(retention)).toEqual([]);
    const changed = structuredClone(retention);
    for (const stage of changed.stages)
      if (stage.key === "refresh" || stage.key === "selected")
        stage.drawn.turns[1].body = "A reply body only the candidate drew.";
    changed.stages[0].drawn.reader = "bob";
    changed.stages[1].authoritative.turns[1].body = "";
    expect(split(changed)).toEqual({
      content: [
        'selected-agent-current:selected.drawn.turns.1.body: "A reply body only the candidate drew." -> expected "Reply current"',
      ],
      oracle: [],
      checks: [
        'selected-agent-current:selected.drawn.reader: "alice" -> "bob"',
        "selected-agent-current:read.drawn.turns.1: the authoritative message has no rendered words",
      ],
    });
  });

  test("give a row stage's failures to the oracle where its frozen read holds no answer, on either reader's stage", () => {
    const [retention] = frozenProofs();
    const stage = (proof: SelectedConversationProof, key: string) => {
      const found = proof.stages.find((entry) => entry.key === key);
      if (found === undefined) throw new Error(`missing ${key} stage`);
      return found;
    };
    const split = (proof: SelectedConversationProof) =>
      splitRowFailures(retentionRowFailures(proof), proof.stages, "alice", "agent/root");
    const refused = structuredClone(retention);
    stage(refused, "selected").authoritative.admitted = false;
    expect(split(refused)).toMatchObject({
      content: [],
      oracle: expect.arrayContaining([
        "selected-agent-current:selected.authoritative.admitted: true -> false",
        "selected-agent-current:selected.drawn.selected: false -> true",
      ]),
    });
    const drawnForBob = structuredClone(retention);
    stage(drawnForBob, "other-reader").drawn.selected = true;
    expect(split(drawnForBob)).toEqual({
      content: ["selected-agent-current:other-reader.drawn.selected: false -> true"],
      oracle: [],
      checks: [],
    });
    const elsewhere = structuredClone(drawnForBob);
    stage(elsewhere, "other-reader").authoritative.root = "other/root";
    expect(split(elsewhere)).toMatchObject({
      content: [],
      oracle: expect.arrayContaining([
        "selected-agent-current:other-reader.drawn.selected: false -> true",
      ]),
    });
  });

  test("hold an oracle read an answer only where it can be compared with the page, by reader", () => {
    const [retention] = frozenProofs();
    const of = (key: string) => {
      const found = retention.stages.find((entry) => entry.key === key);
      if (found === undefined) throw new Error(`missing ${key} stage`);
      return structuredClone(found);
    };
    const holds = (stage: ConversationStage) => oracleHoldsAnswer(stage, "alice", "agent/root");
    const selected = of("selected");
    expect(holds(selected)).toBe(true);
    for (const fault of [
      (read: ConversationStage["authoritative"]) => {
        read.admitted = false;
      },
      (read: ConversationStage["authoritative"]) => {
        read.status = 403;
      },
      (read: ConversationStage["authoritative"]) => {
        read.reader = "bob";
      },
      (read: ConversationStage["authoritative"]) => {
        read.root = "other/root";
      },
      (read: ConversationStage["authoritative"]) => {
        read.turns = read.turns.slice(1);
      },
    ]) {
      const faulty = structuredClone(selected);
      fault(faulty.authoritative);
      expect(holds(faulty)).toBe(false);
    }
    const other = of("other-reader");
    expect(holds(other)).toBe(true);
    const refusedEmpty = structuredClone(other);
    refusedEmpty.authoritative.status = 404;
    refusedEmpty.authoritative.turns = [];
    expect(holds(refusedEmpty)).toBe(true);
    const refusedExposing = structuredClone(other);
    refusedExposing.authoritative.status = 404;
    expect(holds(refusedExposing)).toBe(false);
    const asSelecting = structuredClone(other);
    asSelecting.authoritative.reader = "alice";
    expect(holds(asSelecting)).toBe(false);
    const admittedRootless = structuredClone(other);
    admittedRootless.authoritative.admitted = true;
    expect(holds(admittedRootless)).toBe(true);
    admittedRootless.authoritative.turns = admittedRootless.authoritative.turns.slice(1);
    expect(holds(admittedRootless)).toBe(false);
  });

  test("reject a pair whose base control does not show the change", () => {
    for (const key of [
      "decision/add",
      "decision/edit",
      "decision/delete",
      "decision-reply/add",
      "decision-reply/edit",
      "decision-reply/delete",
    ] as const) {
      const pair = replyPair(key);
      [pair.after.control, pair.after.selected] = [
        structuredClone(pair.before.control),
        structuredClone(pair.before.selected),
      ];
      expect(
        replyPairDifferences(pair, key).some((failure) => failure.includes("does not show")),
        key
      ).toBe(true);
    }
  });

  test("reject unequal or missing live-event delivery and a release before the write answered", () => {
    const unequal = replyPair("issue-message/edit");
    unequal.controlEvents = ["message.created:reply"];
    expect(
      replyPairDifferences(unequal, "issue-message/edit").some((failure) =>
        failure.includes("delivery.events")
      )
    ).toBe(true);
    const missing = replyPair("agent/add");
    missing.selectedEvents = [];
    missing.controlEvents = [];
    expect(
      replyPairDifferences(missing, "agent/add").some((failure) =>
        failure.includes("missing equal live-event delivery")
      )
    ).toBe(true);
    const early = replyPair("issue-comment/add");
    early.answeredAt = 120;
    expect(
      replyPairDifferences(early, "issue-comment/add").some((failure) =>
        failure.includes("before the common release")
      )
    ).toBe(true);
  });

  test("requires both copies of the change's event to arrive before release", () => {
    const pair = replyPair("issue-comment/add");
    pair.arrivals.control = [101];
    expect(
      replyPairDifferences(pair, "issue-comment/add").some((failure) =>
        failure.includes("held before release")
      )
    ).toBe(true);
  });

  test("a Node release stamp cannot stand for an actual browser receipt", () => {
    const pair = replyPair("issue-comment/add");
    pair.selected.receipt = null;
    expect(
      replyPairDifferences(pair, "issue-comment/add").some((failure) =>
        failure.includes("missing browser receipt")
      )
    ).toBe(true);
  });

  test("rejects a receipt stamp not backed by the page's own matching event observation", () => {
    const pair = replyPair("issue-comment/add");
    pair.selected.receipt = { at: 100, kind: "websocket-message", ids: ["event-1"] };
    expect(
      replyPairDifferences(pair, "issue-comment/add").some((failure) =>
        failure.includes("not backed by browser observations")
      )
    ).toBe(true);
  });

  test("rejects paint before actual receipt even if the receipt follows the final frame command", () => {
    const pair = replyPair("issue-comment/add");
    pair.selected.receipt = { at: 500, kind: "websocket-message", ids: ["event-1"] };
    pair.observations.selected.events[0].at = 500;
    expect(
      replyPairDifferences(pair, "issue-comment/add").some((failure) =>
        failure.includes("paint precedes actual browser receipt")
      )
    ).toBe(true);
  });

  test("requires full-decoder verification of every sampled frame, including negative frames", () => {
    const pair = replyPair("issue-comment/add");
    if (pair.nativePaint === undefined) throw new Error("missing native evidence");
    pair.nativePaint.selected.verifiedFrames = 1;
    expect(
      replyPairDifferences(pair, "issue-comment/add").some((failure) =>
        failure.includes("full PNG verification")
      )
    ).toBe(true);
  });

  test("reject a missing native paint or a change outside the pane", () => {
    const unpainted = replyPair("spec-comment/delete");
    unpainted.selected.paintedFrame = null;
    unpainted.selected.paintedAt = null;
    expect(
      replyPairDifferences(unpainted, "spec-comment/delete").some((failure) =>
        failure.includes("missing visible paint frame")
      )
    ).toBe(true);
    const offscreen = replyPair("document-comment/add");
    offscreen.control.focusVisible = false;
    expect(
      replyPairDifferences(offscreen, "document-comment/add").some((failure) =>
        failure.includes("not visible")
      )
    ).toBe(true);
  });
});

const staleOverwrite = (kind: "stale-list" | "stale-selected") =>
  `selected-proof:${kind}: stale overwrite: ${[
    "selected-agent-current:late-response.drawn.turns.0.withdrawn: true -> false",
    "selected-agent-current:late-response.drawn.turns.1.deleted: true -> false",
    "selected-agent-current:late-response.drawn.turns.1.unread: false -> true",
    'selected-agent-current:late-response.drawn.turns.1.body: "" -> "Reply current"',
  ].join("; ")}`;
const readOutsideTheScope = (path: string) =>
  `selected-proof:reads.2: extra page, larger limit or unrelated conversation read ${path}`;

/** The difference each executable control is rejected for: the evidence it changed. */
const NAMED_DIFFERENCES = {
  "proof-oracle": `selected-proof:retention.withdrawn.oracle.commit: "${THREAD_BASE}" -> "candidate"`,
  "proof-extra-page": readOutsideTheScope("/api/v1/agents/session/messages?offset=50"),
  "proof-larger-limit": readOutsideTheScope("/api/v1/agents/session/messages?limit=200"),
  "proof-unrelated-read": readOutsideTheScope("/api/v1/messages/unrelated"),
  "proof-stale-selected": staleOverwrite("stale-selected"),
  "proof-stale-list": staleOverwrite("stale-list"),
  "proof-missing-reply-pair": "reply-pair/issue-comment/add: missing equal-delivery reply pair",
  "proof-retired-missing-content":
    "reply-pair/retired-decision/add.retired.after.content-and-actions.replies.length: 2 -> 1",
  "proof-retired-stale-content":
    'reply-pair/retired-decision/edit.retired.after.content-and-actions.replies.1.body: "bob · edited Paired retired-decision reply edited." -> "bob · Paired retired-decision reply added."',
  "proof-retired-actions":
    'reply-pair/retired-decision/delete.retired.after.menu.3: undefined -> {"action":"rewrite","disabled":false}',
  "proof-retired-empty-control": "reply-pair/retired-decision/add: empty base control",
  "selected-blank": "selected-agent-current:withdrawn.drawn.turns.length: 2 -> 0",
  "selected-stale": 'selected-agent-current:withdrawn.drawn.turns.1.body: "" -> "Reply current"',
  "selected-withdrawn": "selected-agent-current:withdrawn.drawn.turns.0.withdrawn: true -> false",
  "selected-deleted":
    'selected-agent-current:withdrawn.drawn.turns.1.body: "" -> "Words the deletion removed"',
  "selected-access": "selected-agent-current:withdrawn.drawn.unavailable: true -> false",
  "selected-not-found": "selected-agent-current:withdrawn.drawn.unavailable: true -> false",
  "selected-unavailable": "selected-agent-current:withdrawn.drawn.unavailable: true -> false",
  "selected-reader":
    'selected-agent-current:withdrawn.authoritative.reader: "alice" -> "another-reader"',
  "selected-other-conversation":
    'selected-agent-current:withdrawn.drawn.conversation: "agent/root" -> "another-conversation"',
  "selected-cross-reader": "selected-agent-current:other-reader.drawn.turns.length: 0 -> 2",
  "selected-deselected": "selected-agent-current:withdrawn.drawn.selected: true -> false",
  "proof-window-roots":
    "selected-proof:reads.0: ordinary window membership differs from every frozen window",
  "proof-lost-interaction": 'selected-proof:stale-selected.interaction.draft: "Kept draft" -> null',
} satisfies Partial<Record<Control, string>>;

/** Holds a control's failures to the difference it names. */
function expectNamedDifference(control: keyof typeof NAMED_DIFFERENCES, failures: string[]): void {
  expect(failures, control).toContain(NAMED_DIFFERENCES[control]);
}

describe("the executable frozen proof bundle", () => {
  const bundle = () => {
    const snapshot = candidate();
    snapshot.records.push(
      ...frozenProofs().map((selectedProof) => ({
        key: `agent/selected-proof/${selectedProof.kind}`,
        selectedProof,
      })),
      ...replyPairRecords()
    );
    return snapshot;
  };

  test("replaces the historical empty-pane record only with a complete frozen proof", () => {
    expect(compareFrozenParity(selectedBase(), bundle())).toEqual([]);
    expect(compareFrozenParity(selectedBase(), candidate()).length).toBeGreaterThan(0);
  });

  test("a changed list window, a lost draft, focus and selection, and a deselected conversation each fail naming only their own difference", () => {
    const lost = ["draft", "focused", "start", "end"] as const;
    const was = { draft: '"Kept draft"', focused: "true", start: "2", end: "5" };
    const now = { draft: "null", focused: "false", start: "null", end: "null" };
    const interaction = (path: string) =>
      lost.map(
        (field) => `selected-proof:stale-selected.${path}.${field}: ${was[field]} -> ${now[field]}`
      );
    for (const [control, failures] of [
      ["proof-window-roots", [NAMED_DIFFERENCES["proof-window-roots"]]],
      [
        "proof-lost-interaction",
        [...interaction("interaction"), ...interaction("interaction-after-delivery")],
      ],
      ["selected-deselected", [NAMED_DIFFERENCES["selected-deselected"]]],
    ] as const) {
      expect(
        compareFrozenParity(selectedBase(), negativeControl(bundle(), control)),
        control
      ).toEqual([...failures]);
    }
  });

  test("an ordinary read of an unchanged frozen window passes, however often the page reads it", () => {
    const reread = bundle();
    const retention = reread.records.find(
      (record) => record.selectedProof?.kind === "retention"
    )?.selectedProof;
    if (retention === undefined) throw new Error("missing retention proof");
    const [window] = retention.scope.requests;
    retention.scope.requests.push(structuredClone(window), structuredClone(window));
    expect(compareFrozenParity(selectedBase(), reread)).toEqual([]);
  });

  test("requires one equal-delivery reply pair for every compared reply key", () => {
    for (const key of replyPairKeys()) {
      const missing = bundle();
      missing.records = missing.records.filter((record) => record.key !== `reply-pair/${key}`);
      expect(
        compareFrozenParity(selectedBase(), missing).some((failure) =>
          failure.includes(`reply-pair/${key}`)
        ),
        key
      ).toBe(true);
    }
    const extra = bundle();
    extra.records.push({
      key: "reply-pair/agent/edit",
      replyPair: replyPair("issue-comment/add"),
    });
    expect(
      compareFrozenParity(selectedBase(), extra).some((failure) =>
        failure.includes("unexpected reply pair reply-pair/agent/edit")
      )
    ).toBe(true);
    // One pair painted a frame later is no difference of its own: the launch's judge counts it.
    const later = bundle();
    const pair = later.records.find((record) => record.key === "reply-pair/agent/add")?.replyPair;
    if (pair === undefined) throw new Error("missing agent reply pair");
    paintedLater(pair, 1);
    expect(compareFrozenParity(selectedBase(), later)).toEqual([]);
  });

  /** The controls the changed-window row holds to their whole list of failures. */
  const listedWhole: Partial<Record<keyof typeof NAMED_DIFFERENCES, true>> = {
    "proof-window-roots": true,
    "proof-lost-interaction": true,
    "selected-deselected": true,
  };
  for (const control of (
    Object.keys(NAMED_DIFFERENCES) as (keyof typeof NAMED_DIFFERENCES)[]
  ).filter((control) => listedWhole[control] === undefined)) {
    test(`rejects the executable ${control} control`, () => {
      expectNamedDifference(
        control,
        compareFrozenParity(selectedBase(), negativeControl(bundle(), control))
      );
    });
  }

  test("accepts a recording that stops sampling at both pages' first paint", () => {
    // Every pair of the bundle paints at frame 2 on both pages, so its recording ends there, its
    // baseline frame verified beside the two sampled.
    const stopped = bundle();
    for (const record of stopped.records)
      for (const pair of record.replyPair === undefined
        ? (record.selectedProof?.updates ?? [])
        : [record.replyPair])
        for (const side of [pair.nativePaint?.selected, pair.nativePaint?.control]) {
          if (side === undefined) throw new Error("missing native paint");
          side.frames = side.frames.slice(0, 2);
          side.verifiedFrames = 3;
        }
    expect(compareFrozenParity(selectedBase(), stopped)).toEqual([]);
  });
});

test("the CLI requires and judges frozen paired proof artifacts and their controls", async () => {
  const scratch = process.env.TMPDIR;
  if (scratch === undefined) throw new Error("the CLI fixture requires TMPDIR");
  const directory = await mkdtemp(join(scratch, "selected-proof-cli-"));
  try {
    const basePath = join(directory, "base.json");
    const candidatePath = join(directory, "candidate.json");
    const pairedPath = join(directory, "paired");
    await mkdir(pairedPath);
    await writeFile(basePath, JSON.stringify(selectedBase()));
    await writeFile(candidatePath, JSON.stringify(candidate()));
    await writeFile(
      join(pairedPath, "parity.json"),
      JSON.stringify({
        schema: 1,
        fixture: "inbox-thread-parity-1",
        records: [
          ...frozenProofs().map((selectedProof) => ({
            key: `agent/selected-proof/${selectedProof.kind}`,
            selectedProof,
          })),
          ...replyPairRecords(),
        ],
        updates: [],
      })
    );
    const script = fileURLToPath(
      new URL("../acceptance/inbox-thread-parity-compare.ts", import.meta.url)
    );
    const run = async (args: string[]) => {
      const child = Bun.spawn([process.execPath, script, basePath, candidatePath, ...args], {
        env: { ...process.env, DISPATCH_E2E_THREAD_BASE: THREAD_BASE },
        stdout: "pipe",
        stderr: "pipe",
      });
      const [code, stdout, stderr] = await Promise.all([
        child.exited,
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
      ]);
      return { code, stdout, stderr };
    };
    const paired = [`--selected-proof=${pairedPath}`];
    expect((await run(paired)).code).toBe(2);
    expect((await run(["--correction=selected-agent-current"])).code).toBe(1);
    const args = ["--correction=selected-agent-current", ...paired];
    const passing = await run(args);
    expect(passing.code, passing.stderr).toBe(0);
    for (const control of [
      "proof-oracle",
      "proof-unrelated-read",
      "proof-stale-selected",
      "proof-stale-list",
      "proof-window-roots",
      "proof-lost-interaction",
      "selected-deselected",
      "proof-missing-reply-pair",
      "proof-retired-missing-content",
      "proof-retired-stale-content",
      "proof-retired-actions",
      "proof-retired-empty-control",
    ] as const) {
      const failed = await run([
        ...args,
        `--control=${control}`,
        join(directory, `${control}.json`),
      ]);
      expect(failed.code, `${failed.stdout}\n${failed.stderr}`).toBe(1);
      expectNamedDifference(
        control,
        failed.stderr
          .split("\n")
          .filter((line) => line.startsWith("FAIL: "))
          .map((line) => line.slice("FAIL: ".length))
      );
    }
    const scoped = await run([
      ...args,
      "--control=missing-action:issue-comment",
      join(directory, "missing-action-issue-comment.json"),
    ]);
    expect(scoped.code, `${scoped.stdout}\n${scoped.stderr}`).toBe(1);
    const scopedFailures = scoped.stderr
      .split("\n")
      .filter((line) => line.startsWith("FAIL: "))
      .map((line) => line.slice("FAIL: ".length));
    expect(scopedFailures.length).toBeGreaterThan(0);
    for (const failure of scopedFailures) expect(failure).toStartWith("issue-comment/");
    const unknownKind = await run([
      ...args,
      "--control=missing-action:no-such-kind",
      join(directory, "missing-action-no-such-kind.json"),
    ]);
    expect(unknownKind.code, unknownKind.stderr).toBe(2);
  } finally {
    await rm(directory, { recursive: true, force: true });
  }
});

describe("canonical conversation body text", () => {
  test("preserves paragraph boundaries without splitting inline text nodes", () => {
    const tree = {
      type: "doc",
      content: [
        { type: "paragraph", content: [{ type: "text", text: "PARITY_agent_root." }] },
        {
          type: "blockquote",
          content: [{ type: "paragraph", content: [{ type: "text", text: "Quoted root words." }] }],
        },
        {
          type: "paragraph",
          content: [
            { type: "text", text: "The root " },
            { type: "text", text: "pass" },
            { type: "text", text: "age stays in this thread." },
          ],
        },
      ],
    };
    expect(conversationTreeText(tree)).toBe(
      "PARITY_agent_root. Quoted root words. The root passage stays in this thread."
    );
    const domShaped = {
      type: "section",
      content: [
        { type: "p", content: [{ type: "text", text: "PARITY_agent_root." }] },
        {
          type: "blockquote",
          content: [{ type: "p", content: [{ type: "text", text: "Quoted root words." }] }],
        },
        {
          type: "p",
          content: [
            { type: "text", text: "The root " },
            { type: "span", content: [{ type: "text", text: "pass" }] },
            { type: "text", text: "age stays in this thread." },
          ],
        },
      ],
    };
    expect(conversationTreeText(domShaped)).toBe(
      "PARITY_agent_root. Quoted root words. The root passage stays in this thread."
    );
  });

  for (const body of ["Root changed", "Rootcurrent", "Root cur rent"]) {
    test(`does not normalize a real word change away: ${body}`, () => {
      const stage = frozenProofs()[0].stages[0];
      stage.drawn.turns[0].body = body;
      expect(
        conversationStageDifferences(stage, "alice", "agent/root").some((failure) =>
          failure.includes(".body")
        )
      ).toBe(true);
    });
  }
});

describe("browser request timing evidence", () => {
  test("records network phases on the browser's absolute clock without rounding", () => {
    expect(
      browserRequestTiming({
        startTime: 1_000,
        requestStart: 2.5,
        responseStart: 10.25,
        responseEnd: 12.75,
      })
    ).toEqual({
      startedAt: 1_000,
      sentAt: 1_002.5,
      responseStartAt: 1_010.25,
      finishedAt: 1_012.75,
    });
  });

  test("does not invent a finish for an in-flight or unavailable network phase", () => {
    expect(
      browserRequestTiming({
        startTime: 1_000,
        requestStart: 2,
        responseStart: -1,
        responseEnd: -1,
      })
    ).toEqual({
      startedAt: 1_000,
      sentAt: 1_002,
      responseStartAt: null,
      finishedAt: null,
    });
    expect(
      browserRequestTiming({
        startTime: -1,
        requestStart: -1,
        responseStart: -1,
        responseEnd: -1,
      })
    ).toEqual({ startedAt: null, sentAt: null, responseStartAt: null, finishedAt: null });
  });
});

describe("controlled-frame visible-paint comparator and registry delivery control", () => {
  test("passes equal paint frames and does not count a commit without paint", () => {
    const proofs = frozenProofs();
    const update = proofs[0].updates?.find((entry) => entry.kind === "refresh");
    if (update === undefined) throw new Error("missing refresh update");
    update.selected.contentAt = 120;
    update.control.contentAt = 110;
    expect(selectedProofDifferences(proofs)).toEqual([]);

    const commitOnly = frozenProofs();
    const commitUpdate = commitOnly[0].updates?.find((entry) => entry.kind === "refresh");
    if (commitUpdate === undefined) throw new Error("missing refresh update");
    commitUpdate.selected.paintedFrame = null;
    commitUpdate.selected.paintedAt = null;
    expect(selectedProofDifferences(commitOnly).some((failure) => failure.includes("paint"))).toBe(
      true
    );

    const offscreen = frozenProofs();
    const offscreenUpdate = offscreen[0].updates?.find((entry) => entry.kind === "refresh");
    if (offscreenUpdate === undefined) throw new Error("missing refresh update");
    offscreenUpdate.selected.focusVisible = false;
    expect(selectedProofDifferences(offscreen).some((failure) => failure.includes("visible"))).toBe(
      true
    );
  });

  test("requires a PNG witness, not a DOM commit or an animation-frame callback", () => {
    const frames = nativePaintFixture(3).frames;
    expect(firstWitnessFrame(frames.slice(0, 2), 0)).toBeUndefined();
    expect(firstWitnessFrame(frames, 0)?.index).toBe(3);
    const proofs = frozenProofs();
    const update = proofs[0].updates?.[0];
    if (update?.nativePaint === undefined) throw new Error("missing native paint");
    update.nativePaint.selected.frames.forEach((frame) => {
      frame.witness = false;
    });
    expect(
      selectedProofDifferences(proofs).some((failure) => failure.includes("PNG witness"))
    ).toBe(true);
  });

  test("reads the witness from decoded native PNG pixels and preserves the changed crop", async () => {
    const image: PaintImage = {
      width: 6,
      height: 6,
      channels: 3,
      pixels: Buffer.alloc(6 * 6 * 3),
    };
    const rect = { x: 0, y: 0, width: 6, height: 6 };
    const before = cropPaintPNG(image, rect);
    expect(paintWitnessGreen(decodePaintPNG(before))).toBe(false);
    expect(await paintWitnessGreenPrefix(before)).toBe(false);
    image.pixels[(2 * 6 + 2) * 3 + 1] = 255;
    const after = cropPaintPNG(image, rect);
    expect(after.equals(before)).toBe(false);
    expect(paintWitnessGreen(decodePaintPNG(after))).toBe(true);
    expect(await paintWitnessGreenPrefix(after)).toBe(true);
    expect(() => decodePaintPNG(Buffer.from("not a PNG"))).toThrow();
  });

  test("counts a delayed registry delivery's later paint, and rejects an unheld or cadence-changed one", () => {
    const delayed = frozenProofs();
    const rename = delayed[0].updates?.find((entry) => entry.kind === "registry-rename");
    if (rename === undefined || rename.registryDelivery === undefined)
      throw new Error("missing rename update");
    rename.selected.receiptFrame = 3;
    rename.selected.receipt = {
      at: 150,
      kind: "fetch-promise",
      ids: ["/api/v1/agents/states:20"],
    };
    rename.observations.selected.fetches[0].fetchFulfilledAt = 150;
    rename.selected.paintedFrame = 5;
    rename.selected.paintedAt = 183;
    rename.registryDelivery.selected.reads[0].forwardedAt = 150;
    rename.nativePaint = { selected: nativePaintFixture(5), control: nativePaintFixture() };
    expect(selectedProofDifferences(delayed)).toEqual([]);
    expect(paintFramesFromRelease(rename)).toEqual({ selected: 5, control: 2 });

    const unheld = frozenProofs();
    const unheldRename = unheld[0].updates?.find((entry) => entry.kind === "registry-rename");
    if (unheldRename?.registryDelivery === undefined) throw new Error("missing rename delivery");
    unheldRename.registryDelivery.selected.reads[0].held = false;
    unheldRename.registryDelivery.selected.reads[0].forwardedAt = 70;
    expect(selectedProofDifferences(unheld).some((failure) => failure.includes("registry"))).toBe(
      true
    );

    const changedCadence = frozenProofs();
    const cadenceRename = changedCadence[0].updates?.find(
      (entry) => entry.kind === "registry-rename"
    );
    if (cadenceRename?.registryDelivery === undefined) throw new Error("missing rename delivery");
    cadenceRename.registryDelivery.selected.pollIntervalAfterMs = 250;
    expect(
      selectedProofDifferences(changedCadence).some((failure) => failure.includes("cadence"))
    ).toBe(true);
  });

  test("summarizes predeclared identical-build calibration pairs and marks any later pair unavailable", () => {
    const baseUpdate = frozenProofs()[0].updates?.[0];
    if (baseUpdate === undefined) throw new Error("missing update fixture");
    const pair = (fixture: number, deltaFrames: number) => {
      const update = structuredClone(baseUpdate);
      update.selected.paintedFrame = update.selected.releaseFrame + 2 + deltaFrames;
      update.control.paintedFrame = update.control.releaseFrame + 2;
      update.selected.paintedAt = 100 + Math.round((2 + deltaFrames) * 16.6667);
      update.nativePaint = {
        selected: nativePaintFixture(2 + deltaFrames),
        control: nativePaintFixture(),
      };
      return {
        fixture,
        kind: "refresh" as const,
        complete: true,
        bothRootsInWindow: true,
        update,
        instrumentFailures: [],
        error: null,
      };
    };
    const clean = summarizeCalibration([pair(1, 0), pair(2, -1), pair(3, 0)]);
    expect(clean.comparativeProofAvailable).toBe(true);
    expect(clean.byKind.refresh).toEqual({
      declared: 3,
      completed: 3,
      incomplete: 0,
      rejected: 0,
      deltasFrames: [0, -1, 0],
      minFrames: -1,
      medianFrames: 0,
      maxFrames: 0,
    });

    const noisy = summarizeCalibration([
      pair(1, 0),
      pair(2, 1),
      {
        fixture: 3,
        kind: "refresh",
        complete: false,
        bothRootsInWindow: true,
        update: null,
        instrumentFailures: ["incomplete"],
        error: "timeout",
      },
    ]);
    expect(noisy.comparativeProofAvailable).toBe(false);
    expect(noisy.byKind.refresh.rejected).toBe(1);
    expect(noisy.byKind.refresh.incomplete).toBe(1);
  });

  test("does not call an empty calibration available evidence", () => {
    expect(summarizeCalibration([]).comparativeProofAvailable).toBe(false);
  });

  test("summarizes reply-pair calibration by update key and marks any later pair unavailable", () => {
    const pair = (fixture: number, frames: number): CalibrationPair => ({
      fixture,
      kind: "issue-comment/edit",
      complete: true,
      update: paintedLater(replyPair("issue-comment/edit"), frames),
      instrumentFailures: [],
      error: null,
    });
    const clean = summarizeCalibration([pair(1, 0), pair(2, -1)]);
    expect(clean.comparativeProofAvailable).toBe(true);
    expect(clean.byKind).toEqual({
      "issue-comment/edit": {
        declared: 2,
        completed: 2,
        incomplete: 0,
        rejected: 0,
        deltasFrames: [0, -1],
        minFrames: -1,
        medianFrames: -0.5,
        maxFrames: 0,
      },
    });

    const later = summarizeCalibration([pair(1, 0), pair(2, 1)]);
    expect(later.comparativeProofAvailable).toBe(false);
    expect(later.byKind["issue-comment/edit"].rejected).toBe(1);

    const unequal = pair(3, 0);
    if (unequal.update === null || !("after" in unequal.update))
      throw new Error("missing reply calibration update");
    unequal.update.after.control = [];
    const incomplete = summarizeCalibration([pair(1, 0), unequal]);
    expect(incomplete.comparativeProofAvailable).toBe(false);
    expect(incomplete.byKind["issue-comment/edit"].incomplete).toBe(1);
  });
});

describe("native-paint wait deadlines", () => {
  test("returns a completed native operation", async () => {
    expect(
      await withPaintDeadline(
        "first-frame",
        () => Promise.resolve(42),
        50,
        () => ({ command: "beginFrame" })
      )
    ).toBe(42);
  });

  test("fails a stalled operation with its stage and last protocol state", async () => {
    await expect(
      withPaintDeadline(
        "selected/first-frame",
        () => new Promise<never>(() => {}),
        5,
        () => ({ command: "HeadlessExperimental.beginFrame", answered: false })
      )
    ).rejects.toThrow(/selected\/first-frame.*HeadlessExperimental\.beginFrame.*"answered":false/);
  });

  test("keeps a protocol refusal and names the waiting stage", async () => {
    await expect(
      withPaintDeadline(
        "control/enable",
        () => Promise.reject(new Error("method not found")),
        50,
        () => ({ command: "HeadlessExperimental.enable" })
      )
    ).rejects.toThrow(/control\/enable.*method not found.*HeadlessExperimental\.enable/);
  });
});

describe("equal refetch-interval state at common delivery", () => {
  test("lets a never-read side start immediately", () => {
    expect(refetchIntervalWaitMs([null, null], 10_000, 1_000)).toBe(0);
  });

  test("waits for the later side to leave the app refetch interval", () => {
    expect(refetchIntervalWaitMs([8_000, 9_700], 10_000, 1_000)).toBe(700);
  });

  test("treats one recent side as unready even when the other is idle", () => {
    expect(refetchIntervalWaitMs([null, 9_250], 10_000, 1_000)).toBe(250);
  });
});

describe("an anchored thread's placed open", () => {
  // A desktop column 489 px tall, the thread's root and first unread reply below the comment's
  // mark in the document, as the spec-comment fixture's open draws them.
  const placed = (change: Partial<AnchoredOpenGeometry> = {}): AnchoredOpenGeometry => ({
    layout: "desktop",
    viewport: { width: 1280, height: 720 },
    scroller: { top: 205, bottom: 694 },
    mark: { top: 240, bottom: 262 },
    root: { top: 385, bottom: 470 },
    firstUnread: { id: "spec-comment/under-deleted", top: 585, bottom: 750 },
    ...change,
  });
  const snapshot = (anchoredOpen: AnchoredOpenGeometry): ParitySnapshot => ({
    schema: 1,
    fixture: "inbox-thread-parity-1",
    records: withEveryKind([{ key: "spec-comment/anchored-open/desktop", anchoredOpen }]),
    updates: [],
  });

  test("passes an open with the first unread reply's start and the mark in the column", () => {
    expect(anchoredOpenDifferences(placed(), "open")).toEqual([]);
  });

  test("fails an open that puts the first unread reply at the top and the mark above the column where both fit", () => {
    const failures = anchoredOpenDifferences(
      placed({
        mark: { top: -156, bottom: -134 },
        root: { top: -11, bottom: 74 },
        firstUnread: { id: "spec-comment/under-deleted", top: 206, bottom: 371 },
      }),
      "open"
    );
    expect(failures).toHaveLength(1);
    expect(failures[0]).toContain("the comment's mark at -156..-134 is out of the column 205..694");
  });

  test("lets the reply win where the mark and the reply's start cannot be in the column together", () => {
    expect(
      anchoredOpenDifferences(
        placed({
          mark: { top: -400, bottom: -378 },
          firstUnread: { id: "spec-comment/under-deleted", top: 206, bottom: 371 },
        }),
        "open"
      )
    ).toEqual([]);
  });

  test("fails an open whose first unread reply starts outside the column, and one missing a mark or a reply", () => {
    expect(
      anchoredOpenDifferences(
        placed({ firstUnread: { id: "spec-comment/under-deleted", top: 694, bottom: 860 } }),
        "open"
      )[0]
    ).toContain("starts at 694, outside the column 205..694");
    expect(anchoredOpenDifferences(placed({ mark: null }), "open")).toEqual([
      "open (desktop, 1280x720): the comment's mark is not drawn",
    ]);
    expect(anchoredOpenDifferences(placed({ firstUnread: null }), "open")).toEqual([
      "open (desktop, 1280x720): no unread reply is drawn",
    ]);
    expect(anchoredOpenDifferences(undefined, "open")).toEqual([
      "open: no anchored open was measured",
    ]);
  });

  test("holds a candidate's open to the rule rather than to the base's offset", () => {
    const base = snapshot(placed({ mark: { top: 400, bottom: 422 } }));
    expect(compareParity(base, snapshot(placed()))).toEqual([]);
    expect(compareParity(base, structuredClone(base), "base")).toEqual([]);
    const failures = compareParity(
      base,
      snapshot(
        placed({
          mark: { top: -156, bottom: -134 },
          firstUnread: { id: "spec-comment/under-deleted", top: 206, bottom: 371 },
        })
      )
    );
    expect(failures).toHaveLength(1);
    expect(failures[0]).toContain("spec-comment/anchored-open/desktop (desktop, 1280x720)");
  });
});
