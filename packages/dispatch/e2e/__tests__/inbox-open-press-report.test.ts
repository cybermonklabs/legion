import { expect, test } from "bun:test";
import { type Judgement, judgeRun } from "../acceptance/inbox-open-press-report";
import {
  BOUND_MS,
  type BoundEvidence,
  type Layout,
  type PressRecord,
  REQUIRED_PRESSES,
  type RumActionEvent,
  SEQUENCES,
  type SeedSize,
  type Sequence,
} from "../inbox-open-press-record";
import type { PressKind, PressSeed } from "../inbox-open-press-seed";

const application = "00000000-0000-4000-8000-0000000000a1";
const build = "/assets/index-Example.js";
const startedAt = Date.parse("2026-01-02T00:00:00Z");

const rows = {
  agent: { drawn: '#inbox-pane [data-inbox-thread="agent-row"]', row: "agent-row" },
  "issue-comment": {
    drawn: '#inbox-pane [data-inbox-thread="issue-comment-row"]',
    row: "issue-comment-row",
  },
  "retired-decision": {
    drawn: '#inbox-pane [data-inbox-decision-question="retired-decision-row"]',
    row: "retired-decision-row",
  },
} as const;
type Kind = keyof typeof rows;

const members: Readonly<Record<string, readonly string[]>> = {
  "agent-row": ["message-1", "message-2"],
  "issue-comment-row": ["root-1", "reply-1", "reply-2"],
};

const native = (ms: number) => ({
  duration_ms: ms,
  press_to_mark_ms: ms + 2,
  render_source: "element",
});
const estimate = (ms: number) => ({
  duration_ms: ms,
  press_to_mark_ms: ms + 2,
  render_bound_ms: 16,
  render_source: "frame_bound",
});
const overBound = { over_bound_ms: BOUND_MS };

interface Open {
  readonly press: PressRecord;
  readonly rum: readonly RumActionEvent[];
}

function threadRead(row: string, extra: readonly string[] = []) {
  return {
    commentIds: [...(members[row] ?? []), ...extra],
    method: "GET",
    status: 200,
    timingId: null,
    url: `http://press.example.test/api/v1/comments/${row}`,
  };
}

/** One press of `kind` whose page marked `context` (null: no mark), with its receiver's copy. */
function open(
  layout: Layout,
  kind: Kind,
  sequence: Sequence,
  index: number,
  context: Readonly<Record<string, unknown>> | null,
  changes: Partial<PressRecord> = {}
): Open {
  const row = rows[kind];
  const session =
    sequence === "first"
      ? `session-${layout}-${kind}-first-${index}`
      : `session-${layout}-${kind}-repeated`;
  const inputAt = 1_000 + index * 2_000;
  const ms = typeof context?.duration_ms === "number" ? context.duration_ms : 0;
  const thread = members[row.row] ?? [];
  const press: PressRecord = {
    atBound: null,
    atMark:
      context === null || context.over_bound_ms !== undefined
        ? null
        : { at: inputAt + ms, folded: 1, turns: thread.slice(0, -1), visible: true },
    clickedAt: startedAt + inputAt,
    endedAt: inputAt + ms + 50,
    index,
    input: sequence === "first" ? { kind: "pointer" } : { keys: ["j", "Enter"], kind: "keys" },
    inputAt,
    kind,
    landed: row.row,
    layout,
    longTasks: [],
    mark: context === null ? null : { at: inputAt + ms, context },
    passedMarks: [],
    prePress: [],
    probe: null,
    resources: [],
    responses: kind === "issue-comment" ? [threadRead(row.row)] : [],
    row,
    sequence,
    session,
    userAgent:
      sequence === "first"
        ? `inbox-open-press/${layout}/${kind}/first/${index}`
        : `inbox-open-press/${layout}/${kind}/repeated`,
    ...changes,
  };
  const event: RumActionEvent = {
    action: { target: { name: "dispatch.inbox.open" }, type: "custom" },
    application: { id: application },
    context: { ...context, web_build: build },
    date: press.clickedAt + ms,
    session: { id: session },
    type: "action",
    usr: { id: "alice" },
    view: { id: `view-${session}`, name: "/" },
  };
  return { press, rum: context === null ? [] : [event] };
}

/** A press over the bound, with what the pane showed there. */
function bound(
  layout: Layout,
  kind: Kind,
  sequence: Sequence,
  index: number,
  changes: Partial<PressRecord>
): Open {
  const inputAt = 1_000 + index * 2_000;
  return open(layout, kind, sequence, index, overBound, {
    endedAt: inputAt + BOUND_MS,
    ...changes,
  });
}

const steady = (count = REQUIRED_PRESSES) =>
  Array.from({ length: count }, (_, index) => 100 + index);

/** Both sequences of a case: a native open of each given duration, in order, or by default
 *  `REQUIRED_PRESSES` native opens under the gate. */
function caseOf(
  layout: Layout,
  kind: Kind,
  durations: Partial<Record<Sequence, readonly number[]>> = {}
): Open[] {
  return SEQUENCES.flatMap((sequence) =>
    (durations[sequence] ?? steady()).map((ms, index) =>
      open(layout, kind, sequence, index, native(ms))
    )
  );
}

function replace(opens: readonly Open[], ...next: readonly Open[]): Open[] {
  const key = ({ press }: Open) => `${press.layout}/${press.kind}/${press.sequence}/${press.index}`;
  const byKey = new Map(next.map((entry) => [key(entry), entry]));
  return opens.map((entry) => byKey.get(key(entry)) ?? entry);
}

/** Every list the seed grew, each as large as its target in each unit the target names. */
const grownLists = Object.fromEntries(
  (["issueComments", "documentComments", "messages", "agents", "ask"] as const).map((list) => [
    list,
    {
      size: { decoded: 5_000, items: 40, plain: 900, roots: 12, wire: 1_200 },
      target: { decoded: 5_000, items: 40, wire: 1_200 },
    },
  ])
) as PressSeed["lists"];

function judge(
  opens: readonly Open[],
  options: {
    size?: SeedSize;
    layouts?: readonly Layout[];
    kinds?: readonly PressKind[];
    lists?: PressSeed["lists"];
  } = {}
): Judgement {
  const presses = opens.map(({ press }) => press);
  return judgeRun({
    presses,
    rum: opens.flatMap(({ rum }) => rum),
    run: {
      kinds: options.kinds ?? [...new Set(presses.map((press) => press.kind))],
      layouts: options.layouts ?? [...new Set(presses.map((press) => press.layout))],
    },
    seed: { lists: options.lists ?? grownLists, members, size: options.size ?? "production" },
  });
}

const failed = (judgement: Judgement) =>
  judgement.failures.map(({ gate, layout, kind, sequence }) => ({ gate, kind, layout, sequence }));

function pressOf(
  judgement: Judgement,
  layout: Layout,
  kind: Kind,
  sequence: Sequence,
  index: number
) {
  const found = judgement.presses.find(
    (press) =>
      press.layout === layout &&
      press.kind === kind &&
      press.sequence === sequence &&
      press.index === index
  );
  if (found === undefined)
    throw new Error(`no judged press ${layout}/${kind}/${sequence}-${index}`);
  return found;
}

function p90Gates(judgement: Judgement) {
  return judgement.sequences.map(({ layout, kind, sequence, gates }) => ({
    kind,
    layout,
    p90: gates.p90,
    sequence,
  }));
}

const noMatchAtBound: BoundEvidence = {
  matches: [],
  paneText: "Anchor 3 of the spec holds this line",
  scroller: { bottom: 876, height: 800, top: 76 },
  scrollTop: 0,
};

test("a run whose every sequence holds 20 native opens under 200 ms passes every gate", () => {
  const judgement = judge(
    (["desktop", "phone"] as const).flatMap((layout) =>
      (["issue-comment", "agent"] as const).flatMap((kind) => caseOf(layout, kind))
    )
  );

  expect(failed(judgement)).toEqual([]);
  expect(p90Gates(judgement).map(({ p90 }) => p90)).toEqual(Array(8).fill("pass"));
  expect(judgement.verdict).toBe("pass");
  expect(judgement.exitCode).toBe(0);
});

for (const sequence of SEQUENCES) {
  test(`a third open over 200 ms puts the ${sequence} sequence's 90th percentile over the gate`, () => {
    const slow = (count: number) => [
      ...steady(REQUIRED_PRESSES - count),
      ...Array(count).fill(201),
    ];
    const twoSlow = judge(caseOf("desktop", "issue-comment", { [sequence]: slow(2) }));
    const threeSlow = judge(caseOf("desktop", "issue-comment", { [sequence]: slow(3) }));

    expect(twoSlow.verdict).toBe("pass");
    expect(failed(threeSlow)).toEqual([
      { gate: "p90", kind: "issue-comment", layout: "desktop", sequence },
    ]);
    expect(threeSlow.verdict).toBe("fail");
    expect(threeSlow.exitCode).toBe(1);
  });
}

test("an open over the bound whose pane showed no visible result is late content and ranks above every time", () => {
  const judgement = judge(
    replace(
      caseOf("desktop", "issue-comment"),
      bound("desktop", "issue-comment", "first", 4, { atBound: noMatchAtBound })
    )
  );

  expect(pressOf(judgement, "desktop", "issue-comment", "first", 4)).toMatchObject({
    boundClass: "late content",
    outcome: "bound",
  });
  expect(failed(judgement)).toEqual([]);
  expect(judgement.verdict).toBe("pass");
});

test("an open over the bound whose profile probe saw the result inside the bound is a missing paint observation", () => {
  const inputAt = 1_000 + 7 * 2_000;
  const judgement = judge(
    replace(
      caseOf("desktop", "issue-comment"),
      bound("desktop", "issue-comment", "repeated", 7, {
        probe: { found: inputAt + 180, jsonReads: [], native: null, painted: null, timeline: [] },
      })
    )
  );

  expect(pressOf(judgement, "desktop", "issue-comment", "repeated", 7)).toMatchObject({
    boundClass: "missing paint observation",
    outcome: "bound",
  });
  expect(failed(judgement)).toEqual([]);
  expect(judgement.verdict).toBe("pass");
});

test("an open over the bound whose pane showed the result visible in its scroller is unexplained and fails its case", () => {
  const atBound: BoundEvidence = {
    ...noMatchAtBound,
    matches: [{ box: { bottom: 400, height: 200, top: 200 }, hiddenBy: null, visible: true }],
  };
  const judgement = judge(
    replace(
      caseOf("desktop", "issue-comment"),
      bound("desktop", "issue-comment", "first", 2, { atBound })
    )
  );

  expect(pressOf(judgement, "desktop", "issue-comment", "first", 2)).toMatchObject({
    boundClass: "unknown",
    outcome: "bound",
  });
  expect(failed(judgement)).toEqual([
    { gate: "bound", kind: "issue-comment", layout: "desktop", sequence: "first" },
  ]);
  expect(judgement.exitCode).toBe(1);
});

test("an open over the bound with no evidence at all is unexplained and fails its case", () => {
  const judgement = judge(
    replace(caseOf("phone", "agent"), bound("phone", "agent", "repeated", 0, {}))
  );

  expect(pressOf(judgement, "phone", "agent", "repeated", 0).boundClass).toBe("unknown");
  expect(failed(judgement)).toEqual([
    { gate: "bound", kind: "agent", layout: "phone", sequence: "repeated" },
  ]);
});

test("supported-browser opens marked from a frame estimate have no element paint and fail native readiness", () => {
  const judgement = judge(
    replace(
      caseOf("desktop", "issue-comment"),
      open("desktop", "issue-comment", "repeated", 3, estimate(120)),
      open("desktop", "issue-comment", "repeated", 9, estimate(130))
    )
  );

  expect(failed(judgement)).toEqual([
    { gate: "native", kind: "issue-comment", layout: "desktop", sequence: "repeated" },
  ]);
  expect(
    judgement.sequences.find((entry) => entry.sequence === "repeated")?.counts.noElementPaint
  ).toBe(2);
  expect(judgement.exitCode).toBe(1);
});

test("a native mark made before the result held its whole thread fails native readiness", () => {
  const early = open("desktop", "issue-comment", "first", 5, native(90), {
    atMark: { at: 1_090, folded: 0, turns: ["root-1"], visible: true },
  });
  const judgement = judge(replace(caseOf("desktop", "issue-comment"), early));

  expect(failed(judgement)).toEqual([
    { gate: "native", kind: "issue-comment", layout: "desktop", sequence: "first" },
  ]);
});

test("a completed open with no mark fails the marks gate", () => {
  const judgement = judge(
    replace(caseOf("phone", "agent"), open("phone", "agent", "first", 11, null))
  );

  expect(pressOf(judgement, "phone", "agent", "first", 11)).toMatchObject({
    mark: "none",
    outcome: "no mark",
  });
  expect(failed(judgement)).toEqual([
    { gate: "marks", kind: "agent", layout: "phone", sequence: "first" },
  ]);
  expect(judgement.exitCode).toBe(1);
});

test("a mark the page made that the receiver never took fails the marks gate", () => {
  const made = open("phone", "agent", "repeated", 6, native(150));
  const judgement = judge(replace(caseOf("phone", "agent"), { press: made.press, rum: [] }));

  expect(pressOf(judgement, "phone", "agent", "repeated", 6).mark).toBe("undelivered");
  expect(failed(judgement)).toEqual([
    { gate: "marks", kind: "agent", layout: "phone", sequence: "repeated" },
  ]);
});

test("a comment read that holds an unrelated comment beside the selected thread fails membership", () => {
  const ownerWide = open("desktop", "issue-comment", "first", 0, native(100), {
    responses: [threadRead("issue-comment-row", ["unrelated-1", "unrelated-2"])],
  });
  const judgement = judge(replace(caseOf("desktop", "issue-comment"), ownerWide));

  expect(pressOf(judgement, "desktop", "issue-comment", "first", 0).membership).toEqual([
    { foreign: 2, url: "http://press.example.test/api/v1/comments/issue-comment-row" },
  ]);
  expect(failed(judgement)).toEqual([
    { gate: "membership", kind: "issue-comment", layout: "desktop", sequence: "first" },
  ]);
  expect(judgement.exitCode).toBe(1);
});

test("a comment read of another thread alone holds no member and passes membership", () => {
  const other = open("desktop", "issue-comment", "repeated", 1, native(101), {
    responses: [
      { ...threadRead("issue-comment-row"), commentIds: ["unrelated-1"] },
      threadRead("issue-comment-row"),
    ],
  });
  const judgement = judge(replace(caseOf("desktop", "issue-comment"), other));

  expect(pressOf(judgement, "desktop", "issue-comment", "repeated", 1).membership).toEqual([]);
  expect(failed(judgement)).toEqual([]);
});

test("an open that landed on another row is a driver error", () => {
  const wrong = open("phone", "agent", "repeated", 12, native(112), { landed: "decoy-row" });
  const judgement = judge(replace(caseOf("phone", "agent"), wrong));

  expect(pressOf(judgement, "phone", "agent", "repeated", 12).outcome).toBe("driver error");
  expect(failed(judgement)).toEqual([
    { gate: "driver", kind: "agent", layout: "phone", sequence: "repeated" },
  ]);
});

test("a run of a single case judges that case alone", () => {
  const judgement = judge(caseOf("intermediate", "agent"), {
    kinds: ["agent"],
    layouts: ["intermediate"],
  });

  expect(p90Gates(judgement)).toEqual([
    { kind: "agent", layout: "intermediate", p90: "pass", sequence: "first" },
    { kind: "agent", layout: "intermediate", p90: "pass", sequence: "repeated" },
  ]);
  expect(judgement.verdict).toBe("pass");
  expect(judgement.exitCode).toBe(0);
});

test("retired decision presses are included in percentile and native gates", () => {
  const opens = caseOf("desktop", "retired-decision");
  const passing = judge(opens);
  expect(p90Gates(passing)).toEqual([
    { kind: "retired-decision", layout: "desktop", p90: "pass", sequence: "first" },
    { kind: "retired-decision", layout: "desktop", p90: "pass", sequence: "repeated" },
  ]);
  expect(passing.exitCode).toBe(0);

  const late = judge(caseOf("desktop", "retired-decision", { first: Array(20).fill(250) }));
  expect(failed(late)).toEqual([
    { gate: "p90", kind: "retired-decision", layout: "desktop", sequence: "first" },
  ]);
  expect(late.exitCode).toBe(1);

  const estimateOnly = judge(
    replace(opens, open("desktop", "retired-decision", "repeated", 0, estimate(90)))
  );
  expect(failed(estimateOnly)).toEqual([
    { gate: "native", kind: "retired-decision", layout: "desktop", sequence: "repeated" },
  ]);
  expect(estimateOnly.exitCode).toBe(1);
});

test("a case the run names with no presses decides no percentile gate", () => {
  const judgement = judge(caseOf("desktop", "agent"), {
    kinds: ["agent"],
    layouts: ["desktop", "phone"],
  });

  expect(p90Gates(judgement).filter(({ layout }) => layout === "phone")).toEqual([
    { kind: "agent", layout: "phone", p90: "not decided", sequence: "first" },
    { kind: "agent", layout: "phone", p90: "not decided", sequence: "repeated" },
  ]);
  expect(judgement.exitCode).toBe(3);
});

test("a run below the press count decides no percentile gate and never passes", () => {
  const short = judge(caseOf("desktop", "agent", { repeated: [...steady(REQUIRED_PRESSES - 1)] }));
  const small = judge(caseOf("desktop", "agent"), { size: "small" });

  expect(p90Gates(short).map(({ sequence, p90 }) => [sequence, p90])).toEqual([
    ["first", "pass"],
    ["repeated", "not decided"],
  ]);
  expect(failed(short)).toEqual([]);
  expect(short.verdict).toBe("not decided");
  expect(short.exitCode).toBe(3);
  expect(p90Gates(small).map(({ p90 }) => p90)).toEqual(["not decided", "not decided"]);
  expect(small.exitCode).toBe(3);
});

test("a run below the press count still fails an open with no element paint", () => {
  const judgement = judge(
    replace(caseOf("desktop", "agent"), open("desktop", "agent", "first", 0, estimate(90))),
    { size: "small" }
  );

  expect(failed(judgement)).toEqual([
    { gate: "native", kind: "agent", layout: "desktop", sequence: "first" },
  ]);
  expect(judgement.exitCode).toBe(1);
});

test("opens of unknown time that could put the 90th percentile either side of the gate decide it not", () => {
  const missingPaint = (index: number) => {
    const inputAt = 1_000 + index * 2_000;
    return bound("desktop", "agent", "first", index, {
      probe: { found: inputAt + 150, jsonReads: [], native: null, painted: null, timeline: [] },
    });
  };
  const two = judge(replace(caseOf("desktop", "agent"), missingPaint(0), missingPaint(1)));
  const three = judge(
    replace(caseOf("desktop", "agent"), missingPaint(0), missingPaint(1), missingPaint(2))
  );

  expect(p90Gates(two).map(({ p90 }) => p90)).toEqual(["pass", "pass"]);
  expect(p90Gates(three).map(({ sequence, p90 }) => [sequence, p90])).toEqual([
    ["first", "not decided"],
    ["repeated", "pass"],
  ]);
  expect(failed(three)).toEqual([]);
  expect(three.exitCode).toBe(3);
});

test("a list under its target in one unit fails coverage, whatever its other units reach", () => {
  const underTheWire: PressSeed["lists"] = {
    ...grownLists,
    issueComments: {
      size: { decoded: 9_000, items: 90, plain: 900, roots: 12, wire: 1_199 },
      target: { decoded: 5_000, items: 40, wire: 1_200 },
    },
  };
  const judgement = judge(caseOf("desktop", "agent"), { lists: underTheWire });

  expect(judgement.coverage).toEqual([
    { list: "issueComments", size: 1_199, target: 1_200, unit: "wire" },
  ]);
  expect(judgement.verdict).toBe("fail");
  expect(judgement.exitCode).toBe(1);
  expect(judge(caseOf("desktop", "agent")).coverage).toEqual([]);
});

test("a small seed is held to no production target", () => {
  const judgement = judge(caseOf("desktop", "agent"), {
    lists: {
      ...grownLists,
      messages: {
        size: { decoded: 1, items: 1, plain: 1, roots: 1, wire: 1 },
        target: { items: 1_022 },
      },
    },
    size: "small",
  });

  expect(judgement.coverage).toEqual([]);
  expect(judgement.exitCode).toBe(3);
});
