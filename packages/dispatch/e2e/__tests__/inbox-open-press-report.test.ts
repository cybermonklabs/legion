import { expect, test } from "bun:test";
import { Window } from "happy-dom";
import {
  compareJudgements,
  type Judgement,
  judgeRun,
  likeForLike,
  likeForLikeLines,
  prePressLines,
  type RunInput,
  sizingLines,
  timedPhasePressure,
  verdictLines,
} from "../acceptance/inbox-open-press-report";
import {
  type AskReplySeen,
  BOUND_MS,
  type BoundEvidence,
  DRAWN_THREAD_SCRIPT,
  deferredResponseBody,
  type InsertionProbeRecord,
  LAYOUTS,
  type Layout,
  type LayoutMoveRecord,
  type ListSize,
  type MarkEndEntry,
  type Mode,
  type MovesSeen,
  type PressKind,
  type PressRecord,
  type PressSeed,
  type ProbeSetting,
  parsePressure,
  REQUIRED_PRESSES,
  type RecordedSeed,
  type ResourceEntry,
  type ResponseEntry,
  type RumActionEvent,
  type RunHead,
  type RunShape,
  SEQUENCES,
  type SeedSize,
  type Sequence,
  type SizingFigure,
  type SizingUnit,
  type ThreadRowSeen,
  type ThreadView,
  threadReadsOf,
} from "../inbox-open-press-record";

const application = "00000000-0000-4000-8000-0000000000a1";
const build = "/assets/index-Example.js";
const startedAt = Date.parse("2026-01-02T00:00:00Z");

const rows = {
  agent: { drawn: '#inbox-pane [data-inbox-thread="agent-row"]', row: "agent-row" },
  "answered-ask": {
    drawn: '#inbox-pane [data-inbox-thread="ask-1"]',
    row: "reply:ask-1",
  },
  "issue-comment": {
    drawn: '#inbox-pane [data-inbox-thread="issue-comment-row"]',
    row: "issue-comment-row",
  },
  "retired-decision": {
    drawn: '#inbox-pane [data-inbox-decision="retired-decision-row"]',
    row: "retired-decision-row",
  },
  decision: { drawn: '#inbox-pane [data-ask-card="decision-row"]', row: "decision-row" },
  "decision-reply": {
    drawn: '#inbox-pane [data-inbox-decision="decision-reply-ask"]',
    row: "reply:decision-reply-ask",
  },
} as const;
type Kind = keyof typeof rows;

const members: Readonly<Record<string, readonly string[]>> = {
  "agent-row": ["message-1", "message-2"],
  "issue-comment-row": ["root-1", "reply-1", "reply-2"],
  "reply:decision-reply-ask": ["decision-reply-1"],
};

/** The long answered ask's 335 replies, oldest first, as its read answers them. */
const askReplies: readonly AskReplySeen[] = Array.from({ length: 335 }, (_, index) => ({
  created_at: `2026-01-02T00:0${Math.floor(index / 60)}:${String(index % 60).padStart(2, "0")}.25Z`,
  id: `ask-reply-${index + 1}`,
  words: `Reply ${index + 1} of the long thread: it stays where the reader left it.`,
}));
const askThreads: RecordedSeed["askThreads"] = {
  [rows["answered-ask"].row]: askReplies.map(({ id }) => id),
};
/** The text the seed wrote in each post of its threads: one paragraph of each turn's words, and
 *  each reply of the long answered ask. */
const texts: RecordedSeed["texts"] = Object.fromEntries([
  ...Object.values(members)
    .flat()
    .map((id) => [id, [`Words of ${id}`]]),
  ...askReplies.map(({ id, words }) => [id, [words]]),
]);
/** The reader's row of the ask before they read any reply of it, and after reading every one. */
const unreadRow: ThreadRowSeen = {
  read_through: "2026-01-01T23:59:59Z",
  reply_at: "2026-01-02T00:05:34.25Z",
  unread: true,
};
const readRow: ThreadRowSeen = { ...unreadRow, read_through: unreadRow.reply_at, unread: false };

/** What the page draws of the ask's thread: the first `drawn` of `shown`, three of them in view,
 *  each with its byline after its words, and a stand-in below the view for the rest. */
function drawnThread(
  drawn: number,
  changes: Partial<ThreadView> = {},
  shown: readonly AskReplySeen[] = askReplies
): ThreadView {
  return {
    drawn,
    folds: [],
    pendingInView: 0,
    rawInView: 0,
    replies: shown.slice(0, drawn).map((reply, index) => ({
      id: reply.id,
      inView: index < 3,
      index,
      text: `${reply.words}Planner · 2 minutes ago`,
    })),
    scrollEnd: 30_000,
    scrollTop: 0,
    standIns: drawn < shown.length ? 1 : 0,
    standInsInView: 0,
    tailInView: false,
    ...changes,
  };
}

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

/** The paint of the selected result's body at `at` that ended its open, as the page kept it at
 *  the mark: an element in view carrying the open's identifier, of generation `generation`. */
function bodyEnd(row: string, at: number, generation = 1): MarkEndEntry {
  return {
    header: false,
    holder: "markdown",
    identifier: `inbox-open:${generation}:${row}:body-1`,
    renderTime: at,
    tag: "p",
    words: "Turn 0: the ledger stays at its own place.",
  };
}

/** One press of `kind` whose page marked `context` (null: no mark), with its receiver's copy. A
 *  mark ends on its body's paint, and shows every turn it holds drawn with a closed fold over the
 *  rest, each in view with its byline and its body's one paragraph, the whole of the text the seed
 *  wrote in it, unless `changes` names what the page kept at it. */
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
  const turns = (members[row.row] ?? []).slice(0, -1);
  const words = (id: string) => `Words of ${id}`;
  const marked =
    changes.atMark !== undefined
      ? changes.atMark
      : context === null || context.over_bound_ms !== undefined
        ? null
        : {
            at: inputAt + ms,
            folded: 1,
            standIns: 0,
            thread: drawnThread(
              turns.length,
              { folds: [{ count: 1, open: false }] },
              turns.map((id) => ({
                created_at: "2026-01-02T00:00:00Z",
                id,
                words: words(id),
              }))
            ),
            turns,
            visible: true,
            holders: turns.flatMap((id) => [
              {
                part: "byline",
                post: id,
                question: false,
                tag: "span",
                whole: true,
                words: "alice",
              },
              {
                part: "markdown",
                post: id,
                question: false,
                tag: "p",
                whole: true,
                words: words(id),
              },
            ]),
            posts: turns.map((id) => ({ body: 1, id })),
          };
  const press: PressRecord = {
    atBound: null,
    clickedAt: startedAt + inputAt,
    endedAt: inputAt + ms + 50,
    index,
    input:
      sequence === "first" || index % 2 === 0
        ? { kind: "pointer" }
        : { keys: ["j", "Enter"], kind: "keys" },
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
    atMark:
      marked === null || marked.ending !== undefined
        ? marked
        : { ...marked, ending: [bodyEnd(row.row, marked.at)] },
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

/** A press over the bound, with what the pane showed there and the mark's `context`. */
function bound(
  layout: Layout,
  kind: Kind,
  sequence: Sequence,
  index: number,
  changes: Partial<PressRecord>,
  context: Readonly<Record<string, unknown>> = overBound
): Open {
  const inputAt = 1_000 + index * 2_000;
  return open(layout, kind, sequence, index, context, {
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

/** A figure of `value` in `unit`, measured by one whole Dispatch read in browser form. */
function measured(
  value: number,
  unit: SizingUnit,
  changes: Partial<SizingFigure> = {}
): SizingFigure {
  return {
    encoding: "gzip with display trees (Dispatch-Trees: 1), as a browser reads it",
    label: "measured",
    limits:
      "the largest list of the request log's sample; a larger one outside it is not ruled out",
    scope: "the whole list, unpaged, read once",
    source: {
      credential: "own",
      ended: "complete",
      read: "Dispatch read",
      request: "GET /api/v1/issues/{key}/comments",
      unit,
    },
    record: "dispatch://EXAMPLE-1/comment/00000000-0000-4000-8000-00000000000c",
    time: "2026-01-01T07:32:00Z",
    value,
    ...changes,
  };
}

const AGENT_REFUSAL =
  "GET /api/v1/agents/{session_id}/messages answered 403 OAUTH_SCOPE_REQUIRED to the session's own credential";

/** An unknown figure in `unit`, with its reason, whose read the route refused. */
function refused(unit: SizingUnit, reason = AGENT_REFUSAL): SizingFigure {
  const { value: _value, source, ...figure } = measured(0, unit);
  return {
    ...figure,
    label: "unknown",
    reason,
    source: {
      credential: "own",
      ended: "refused",
      read: "Dispatch read",
      request: "GET /api/v1/agents/{session_id}/messages",
      unit,
    },
  };
}

/** Every list the seed grew, each as large as its figure in each unit the figure names; the
 *  agent read holds more roots than the newest 50 it keeps whatever their read state. */
const grownLists = Object.fromEntries(
  (["issueComments", "documentComments", "messages", "agents", "ask"] as const).map((list) => [
    list,
    {
      size: {
        decoded: 5_000,
        items: 40,
        plain: 900,
        roots: list === "agents" ? 51 : 12,
        wire: 1_200,
      },
      target: {
        decoded: measured(5_000, "decoded"),
        items: measured(40, "items"),
        wire: measured(1_200, "wire"),
      },
    },
  ])
) as PressSeed["lists"];

/** Each kind's thread figure: the long comment thread, the long conversation, the answered ask's
 *  thread and the decision's reply at their rows' lengths, and the kinds no read could size. */
const threads: PressSeed["threads"] = {
  agent: { figure: measured(1, "replies"), row: rows.agent.row },
  "answered-ask": { figure: measured(335, "replies"), row: rows["answered-ask"].row },
  approval: {
    figure: refused("replies"),
    row: "approval-row",
    wire: { figure: measured(1_200, "wire"), size: 1_200 },
  },
  decision: {
    figure: refused("replies"),
    row: rows.decision.row,
    wire: { figure: measured(1_200, "wire"), size: 1_200 },
  },
  "decision-reply": {
    figure: measured(1, "replies"),
    row: rows["decision-reply"].row,
    wire: { figure: measured(1_200, "wire"), size: 1_200 },
  },
  "issue-comment": { figure: measured(2, "replies"), row: rows["issue-comment"].row },
  "issue-message": { figure: refused("replies"), row: "issue-message-row" },
  "open-ask": { figure: refused("replies"), row: "open-ask-row" },
  "retired-decision": { figure: refused("replies"), row: rows["retired-decision"].row },
};

/** The rest of a production seed beside its lists: 12 sections a document, each document anchored
 *  near both ends, and alice's older unread conversation behind the newest 50 of her read. */
const seedShape: Pick<PressSeed, "threads" | "documents" | "anchors" | "agentWindow"> = {
  agentWindow: { newerRoots: 50, olderOutsideNewest: true },
  anchors: {
    projectDocument: { "reply:runbook-0": 0, "reply:runbook-11": 11 },
    spec: { "reply:spec-1": 1, "reply:spec-10": 10 },
  },
  documents: {
    figures: {
      decisions: refused("sections"),
      decisionsText: measured(9_000, "text"),
      spec: measured(12, "sections"),
      specText: measured(12_000, "text"),
    },
    sections: 12,
    text: { decisions: 9_000, retiredDecisions: 9_100, spec: 12_000 },
  },
  threads,
};

function judge(
  opens: readonly Open[],
  options: {
    size?: SeedSize;
    layouts?: readonly Layout[];
    kinds?: readonly PressKind[];
    lists?: PressSeed["lists"];
    askThreads?: RecordedSeed["askThreads"];
    members?: PressSeed["members"];
    /** The seed's other fields in place of `seedShape`'s. */
    shape?: Partial<RunInput["seed"]>;
    mode?: Mode;
    probe?: ProbeSetting;
    /** The side the run's Job built, as its placement records it. */
    side?: "candidate" | "base";
  } = {}
): Judgement {
  const presses = opens.map(({ press }) => press);
  return judgeRun({
    presses,
    rum: opens.flatMap(({ rum }) => rum),
    run: {
      kinds: options.kinds ?? [...new Set(presses.map((press) => press.kind))],
      layouts: options.layouts ?? [...new Set(presses.map((press) => press.layout))],
      mode: options.mode ?? "gate",
      probe: options.probe ?? "off",
      ...(options.side === undefined ? {} : { placement: { side: options.side } }),
    },
    seed: {
      ...seedShape,
      askThreads: options.askThreads ?? askThreads,
      texts,
      lists: options.lists ?? grownLists,
      members: options.members ?? members,
      size: options.size ?? "production",
      ...options.shape,
    },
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

test.each(["pointer", "keys"] as const)(
  "repeated opens dispatched only as %s fail mixed-input coverage despite native paints",
  (kind) => {
    const opens = caseOf("intermediate", "agent").map((entry) => ({
      ...entry,
      press:
        entry.press.sequence === "first"
          ? entry.press
          : {
              ...entry.press,
              input: kind === "pointer" ? { kind } : { kind, keys: ["Enter"] },
            },
    }));
    const judgement = judge(opens);
    expect(failed(judgement)).toEqual([
      { gate: "driver", kind: "agent", layout: "intermediate", sequence: "repeated" },
    ]);
    expect(judgement.exitCode).toBe(1);
  }
);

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

test("a candidate's open over the bound whose pane showed no visible result is late content, which passes only with its recorded cause", () => {
  const pending = { ...overBound, request_pending: true, request_route: "/api/v1/comments/{id}" };
  const held: BoundEvidence = {
    ...noMatchAtBound,
    matches: [
      {
        box: { bottom: 400, height: 200, top: 200 },
        hiddenBy: '<div class="dispatch-markdown" data-markdown-pending="">',
        visible: false,
      },
    ],
  };
  const judged = (changes: Partial<PressRecord>, context?: Readonly<Record<string, unknown>>) =>
    judge(
      replace(
        caseOf("desktop", "issue-comment"),
        bound("desktop", "issue-comment", "first", 4, changes, context)
      )
    );
  const readOut = judged({ atBound: noMatchAtBound }, pending);
  const hiddenPart = judged({ atBound: held });
  const bare = judged({ atBound: noMatchAtBound });

  expect(pressOf(readOut, "desktop", "issue-comment", "first", 4)).toMatchObject({
    boundCause: "the press's own read /api/v1/comments/{id} was still out at the bound",
    boundClass: "late content",
    ms: Number.POSITIVE_INFINITY,
    outcome: "bound",
  });
  expect(failed(readOut)).toEqual([]);
  expect(readOut.verdict).toBe("pass");
  expect(pressOf(hiddenPart, "desktop", "issue-comment", "first", 4)).toMatchObject({
    boundCause:
      'the result stood in the page hidden by <div class="dispatch-markdown" data-markdown-pending=""> at the bound',
    boundClass: "late content",
  });
  expect(failed(hiddenPart)).toEqual([]);

  expect(pressOf(bare, "desktop", "issue-comment", "first", 4)).toMatchObject({
    boundCause: null,
    boundClass: "late content",
  });
  expect(bare.failures).toEqual([
    expect.objectContaining({
      detail:
        "first-4 (no recorded cause: no request_route, and no hidden part of the result at the bound)",
      gate: "bound",
    }),
  ]);
  // One late-content run of twenty leaves the 90th percentile inside the gate: the verdict fails
  // while the p90 column reads pass.
  expect(sequenceOf(bare, "desktop", "first").gates.p90).toBe("pass");
  expect(bare.exitCode).toBe(1);
  // The base's runs are figures for the cause record, not a verdict on the candidate.
  expect(
    failed(
      judge(
        replace(
          caseOf("desktop", "issue-comment"),
          bound("desktop", "issue-comment", "first", 4, { atBound: noMatchAtBound })
        ),
        { side: "base" }
      )
    )
  ).toEqual([]);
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
  expect(judgement.failures[0]?.detail).toBe(
    "repeated-0 (unexplained: atBound null, and no request_route)"
  );
});

test("supported-browser opens marked from a frame estimate have no element paint and fail native readiness", () => {
  const supported = { element_timing: "supported" };
  const judgement = judge(
    replace(
      caseOf("desktop", "issue-comment"),
      open("desktop", "issue-comment", "repeated", 3, { ...estimate(120), ...supported }),
      open("desktop", "issue-comment", "repeated", 9, { ...estimate(130), ...supported })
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

// R1: missing or invalid support data is a missing observation, never an unsupported browser,
// and the lab's Chromium supports Element Timing, so no support value spares an estimate.
test.each([
  ["no support field", {}],
  ["support false", { element_timing: false }],
  ["support of no known value", { element_timing: "bogus" }],
  ["support said unsupported", { element_timing: "unsupported" }],
] as const)(
  "a frame estimate with %s has no element paint and fails native readiness",
  (_, support) => {
    const judgement = judge(
      replace(
        caseOf("desktop", "issue-comment"),
        open("desktop", "issue-comment", "first", 6, { ...estimate(120), ...support })
      )
    );

    expect(pressOf(judgement, "desktop", "issue-comment", "first", 6).native).toBe(
      "no element paint"
    );
    expect(judgement.failures).toEqual([
      expect.objectContaining({ detail: "first-6 (no element paint)", gate: "native" }),
    ]);
  }
);

test("a native mark made before the result held its whole thread fails native readiness", () => {
  const early = open("desktop", "issue-comment", "first", 5, native(90), {
    atMark: { at: 1_090, folded: 0, turns: ["root-1"], visible: true },
  });
  const judgement = judge(replace(caseOf("desktop", "issue-comment"), early));

  expect(failed(judgement)).toEqual([
    { gate: "native", kind: "issue-comment", layout: "desktop", sequence: "first" },
  ]);
});

/** The mark of the issue comment thread's fifth first press, with every turn drawn by it. */
const markedAt = 1_000 + 4 * 2_000 + 108;

/** That press, whose page kept `ending` at its mark; with no `ending`, its record holds none at
 *  all, as one made before the page kept them. */
function keptAtMark(ending?: readonly MarkEndEntry[]): Open {
  const { press, rum } = open("desktop", "issue-comment", "first", 4, native(108));
  if (press.atMark === null) throw new Error("the fixture made no mark");
  const { ending: _kept, ...atMark } = press.atMark;
  return {
    press: { ...press, atMark: ending === undefined ? atMark : { ...atMark, ending } },
    rum,
  };
}

for (const [what, element, readiness] of [
  [
    "the thread's header",
    {
      header: true,
      holder: null,
      tag: "header",
      words: "PRESS-1 An issue as large as the largest",
    },
    "mark ended on a header",
  ],
  [
    "an element no holder kind names",
    { header: false, holder: null, tag: "div", words: "Open in the issue" },
    "mark ended on an untimed element",
  ],
] as const) {
  test(`a native mark that ended on ${what} fails native readiness, though every turn was drawn by it`, () => {
    const end = {
      ...element,
      identifier: "inbox-open:1:issue-comment-row:head",
      renderTime: markedAt,
    };
    const judgement = judge(
      replace(
        caseOf("desktop", "issue-comment"),
        keptAtMark([bodyEnd("issue-comment-row", markedAt - 30), end])
      )
    );

    expect(pressOf(judgement, "desktop", "issue-comment", "first", 4)).toMatchObject({
      endedOn: end,
      native: readiness,
    });
    expect(failed(judgement)).toEqual([
      { gate: "native", kind: "issue-comment", layout: "desktop", sequence: "first" },
    ]);
    expect(judgement.failures[0]?.detail).toBe(
      `first-4 (${readiness}: ${element.tag} "${element.words}")`
    );
  });
}

test("a native mark ends on the latest paint of its own open: a header painted before the body, an earlier selection's header, or a byline in a turn's head leaves it ready", () => {
  const head = {
    header: true,
    holder: null,
    identifier: "inbox-open:1:issue-comment-row:head",
    tag: "header",
    words: "PRESS-1",
  };
  for (const ending of [
    [{ ...head, renderTime: markedAt - 40 }, bodyEnd("issue-comment-row", markedAt)],
    [{ ...head, renderTime: markedAt }, bodyEnd("issue-comment-row", markedAt - 20, 2)],
    [
      bodyEnd("issue-comment-row", markedAt - 20),
      {
        header: true,
        holder: "byline",
        identifier: "inbox-open:1:issue-comment-row:byline-1",
        renderTime: markedAt,
        tag: "span",
        words: "Planner",
      },
    ],
  ]) {
    const judgement = judge(replace(caseOf("desktop", "issue-comment"), keptAtMark(ending)));

    expect(pressOf(judgement, "desktop", "issue-comment", "first", 4).native).toBe("ready");
    expect(failed(judgement)).toEqual([]);
  }
});

for (const [kept, ending] of [
  ["no entries at all, as a record made before the page kept them", undefined],
  ["no entry", []],
  [
    "only the insertion probe's entries",
    [
      {
        header: false,
        holder: "markdown",
        identifier: "inbox-open-probe:desktop/issue-comment/first-4:1",
        renderTime: markedAt,
        tag: "p",
        words: "Turn 0: the ledger stays at its own place.",
      },
    ],
  ],
] as const) {
  test(`a native mark whose page kept ${kept} at it fails native readiness: nothing shows the element that ended it`, () => {
    const judgement = judge(replace(caseOf("desktop", "issue-comment"), keptAtMark(ending)));

    expect(pressOf(judgement, "desktop", "issue-comment", "first", 4)).toMatchObject({
      endedOn: null,
      native: "no kept ending entry",
    });
    expect(failed(judgement)).toEqual([
      { gate: "native", kind: "issue-comment", layout: "desktop", sequence: "first" },
    ]);
  });
}

/** The issue comment thread's fifth first press, whose mark ended on a byline's paint with each
 *  turn in view holding its byline alone (`bylinesAlone`), as a page that marked before it put the
 *  turns' bodies in, or its byline and its body's paragraph, the whole of the text the seed wrote
 *  in it. */
function turnsAtMark(bylinesAlone: boolean): Open {
  const { press, rum } = open("desktop", "issue-comment", "first", 4, native(108));
  const { atMark } = press;
  const thread = atMark?.thread;
  if (atMark == null || thread == null) throw new Error("the fixture drew no thread");
  const { turns } = atMark;
  return {
    press: {
      ...press,
      atMark: {
        ...atMark,
        ending: [
          {
            header: true,
            holder: "byline",
            identifier: "inbox-open:1:issue-comment-row:byline-1",
            renderTime: markedAt,
            tag: "span",
            words: "alice",
          },
        ],
        holders: turns.flatMap((id) => [
          { part: "byline", post: id, question: false, tag: "span", whole: true, words: "alice" },
          ...(bylinesAlone
            ? []
            : [
                {
                  part: "markdown",
                  post: id,
                  question: false,
                  tag: "p",
                  whole: true,
                  words: `Words of ${id}`,
                },
              ]),
        ]),
        posts: turns.map((id) => ({ body: bylinesAlone ? 0 : 1, id })),
        thread: bylinesAlone
          ? { ...thread, replies: thread.replies.map((reply) => ({ ...reply, text: "" })) }
          : thread,
      },
    },
    rum,
  };
}

test("a native mark whose turns in view held their bylines alone fails whole, though native readiness finds it ready", () => {
  const judgement = judge(replace(caseOf("desktop", "issue-comment"), turnsAtMark(true)));

  expect(pressOf(judgement, "desktop", "issue-comment", "first", 4)).toMatchObject({
    completeness: [],
    native: "ready",
    whole: { verdict: "short" },
  });
  expect(failed(judgement)).toEqual([
    { gate: "whole", kind: "issue-comment", layout: "desktop", sequence: "first" },
  ]);
  expect(judgement.failures[0]?.detail).toBe(
    "first-4 (root-1 in view held its byline alone; reply-1 in view held its byline alone)"
  );
});

test("the same mark with each turn's body in view, the whole of the text the seed wrote in it, passes whole and keeps its time", () => {
  const judgement = judge(replace(caseOf("desktop", "issue-comment"), turnsAtMark(false)));

  expect(pressOf(judgement, "desktop", "issue-comment", "first", 4)).toMatchObject({
    ms: 108,
    native: "ready",
    whole: { verdict: "whole", why: [] },
  });
  expect(failed(judgement)).toEqual([]);
  expect(judgement.verdict).toBe("pass");
});

test("a native mark that showed a paragraph short of its block's words, or one whose words grew after it went into the page, fails whole", () => {
  const { press, rum } = turnsAtMark(false);
  if (press.atMark?.holders === undefined) throw new Error("the fixture kept no holders");
  const holders = press.atMark.holders.map((holder) =>
    holder.post !== "root-1" || holder.part !== "markdown"
      ? holder
      : { ...holder, words: "Words of" }
  );
  const partial = { press: { ...press, atMark: { ...press.atMark, holders } }, rum };
  const grown = {
    press: {
      ...press,
      atMark: {
        ...press.atMark,
        holders: press.atMark.holders.map((holder) =>
          holder.post === "reply-1" && holder.part === "markdown"
            ? { ...holder, whole: false }
            : holder
        ),
      },
    },
    rum,
  };

  expect(
    judge(replace(caseOf("desktop", "issue-comment"), partial)).failures.map(({ detail }) => detail)
  ).toEqual([`first-4 (p "Words of" of root-1 is not the whole of a block the seed wrote there)`]);
  expect(
    judge(replace(caseOf("desktop", "issue-comment"), grown)).failures.map(({ detail }) => detail)
  ).toEqual([`first-4 (p "Words of reply-1" changed after it went into the page)`]);
});

/** The decision's fifth first press, whose mark held its question, its two seeded options and the
 *  form's own Other row in view, the Other row holding `other`. */
function askAtMark(other: string): Open {
  const { press, rum } = open("desktop", "decision", "first", 4, native(108));
  if (press.atMark == null) throw new Error("the fixture made no mark");
  const holder = (part: "markdown" | "option", words: string) => ({
    part,
    post: null,
    question: part === "markdown",
    tag: part === "option" ? "span" : "p",
    whole: true,
    words,
  });
  const holders = [
    holder("markdown", "Ship it?"),
    holder("option", "Yes"),
    holder("option", "No"),
    holder("option", other),
  ];
  return { press: { ...press, atMark: { ...press.atMark, holders, posts: [] } }, rum };
}

test("a decision's mark whose options hold the seed's labels and the form's own Other row passes whole, and one whose Other row is cut short fails it", () => {
  const shape = { texts: { ...texts, [rows.decision.row]: ["Ship it?", "Yes", "No"] } };
  const decided = (other: string) =>
    pressOf(
      judge(replace(caseOf("desktop", "decision"), askAtMark(other)), { shape }),
      "desktop",
      "decision",
      "first",
      4
    ).whole;

  expect(decided("Other")).toEqual({ verdict: "whole", why: [] });
  expect(decided("Othe")).toEqual({
    verdict: "short",
    why: [`span "Othe" of ${rows.decision.row} is not the whole of a block the seed wrote there`],
  });
});

test("a native mark whose record kept no holders, or whose seed kept no texts, as ones made before they were kept, fails no gate and has unknown time", () => {
  const { press, rum } = turnsAtMark(true);
  if (press.atMark === null) throw new Error("the fixture made no mark");
  const { holders: _holders, posts: _posts, ...atMark } = press.atMark;
  const opens = replace(caseOf("desktop", "issue-comment"), { press: { ...press, atMark }, rum });

  for (const [judgement, why] of [
    [judge(opens), "the record kept no holders at the mark"],
    [
      judge(replace(caseOf("desktop", "issue-comment"), { press, rum }), {
        shape: { texts: undefined },
      }),
      "the seed kept no texts",
    ],
  ] as const) {
    expect(pressOf(judgement, "desktop", "issue-comment", "first", 4)).toMatchObject({
      ms: null,
      whole: { verdict: "unchecked", why: [why] },
    });
    expect(failed(judgement)).toEqual([]);
    expect(
      judgement.sequences.find(({ sequence }) => sequence === "first")?.counts.wholeUnchecked
    ).toBe(why === "the seed kept no texts" ? 20 : 1);
  }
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

/** An `/api/` read the press sent `at` ms after its input. */
function resource(url: string, inputAt: number, at = 5): ResourceEntry {
  return {
    decodedBodySize: 2_000,
    encodedBodySize: 600,
    name: url,
    requestStart: inputAt + at + 1,
    responseEnd: inputAt + at + 40,
    responseStart: inputAt + at + 30,
    startTime: inputAt + at,
    transferSize: 900,
  };
}

/** A press of the issue comment thread that made no mark, whose own read answered each of
 *  `statuses` in turn. */
function unmarked(
  sequence: Sequence,
  index: number,
  statuses: readonly number[],
  changes: Partial<PressRecord> = {}
): Open {
  const inputAt = 1_000 + index * 2_000;
  const { commentIds, ...read } = threadRead("issue-comment-row");
  return open("desktop", "issue-comment", sequence, index, null, {
    resources: statuses.map((_, at) => resource(read.url, inputAt, 5 + at * 100)),
    responses: statuses.map((status) =>
      status < 300 ? { ...read, commentIds, status } : { ...read, status }
    ),
    ...changes,
  });
}

test("a press that made no mark while its own read answered only errors is a failed attempt of unknown time, which fails no gate by itself", () => {
  const judgement = judge(
    replace(caseOf("desktop", "issue-comment"), unmarked("first", 3, [503, 500]))
  );

  expect(pressOf(judgement, "desktop", "issue-comment", "first", 3)).toMatchObject({
    attemptEvidence: "GET /api/v1/comments/issue-comment-row answered 503, 500",
    ms: null,
    outcome: "failed",
  });
  expect(sequenceOf(judgement, "desktop", "first").counts).toMatchObject({ failed: 1 });
  expect(failed(judgement)).toEqual([]);
  expect(judgement.verdict).toBe("pass");
});

test("each failed attempt counts over the target in the 90th percentile, so three of twenty fail the sequence's gate where two do not", () => {
  const failures = (count: number) =>
    judge(
      replace(
        caseOf("desktop", "issue-comment"),
        ...Array.from({ length: count }, (_, index) => unmarked("first", index, [500]))
      )
    );
  const two = failures(2);
  const three = failures(3);

  expect(sequenceOf(two, "desktop", "first").gates.p90).toBe("pass");
  expect(failed(three)).toEqual([
    { gate: "p90", kind: "issue-comment", layout: "desktop", sequence: "first" },
  ]);
  expect(sequenceOf(three, "desktop", "first").p90Note).toContain(
    "3 failed or abandoned attempts placed over the target"
  );
});

test("a press that made no mark whose page was hidden after its input is an abandoned attempt, and a hide before the input explains nothing", () => {
  const inputAt = 1_000 + 4 * 2_000;
  const hidden = unmarked("repeated", 4, [200], {
    visibility: [{ at: inputAt + 30, state: "hidden" }],
  });
  const before = unmarked("repeated", 4, [200], {
    visibility: [
      { at: inputAt - 500, state: "hidden" },
      { at: inputAt - 400, state: "visible" },
    ],
  });
  const abandoned = judge(replace(caseOf("desktop", "issue-comment"), hidden));
  const unexplained = judge(replace(caseOf("desktop", "issue-comment"), before));

  expect(pressOf(abandoned, "desktop", "issue-comment", "repeated", 4)).toMatchObject({
    attemptEvidence: "the page was hidden 30 ms after the press",
    ms: null,
    outcome: "abandoned",
  });
  expect(sequenceOf(abandoned, "desktop", "repeated").counts).toMatchObject({ abandoned: 1 });
  expect(failed(abandoned)).toEqual([]);
  expect(pressOf(unexplained, "desktop", "issue-comment", "repeated", 4).outcome).toBe("no mark");
  expect(failed(unexplained)).toEqual([
    { gate: "marks", kind: "issue-comment", layout: "desktop", sequence: "repeated" },
  ]);
});

test("a press that made no mark with no error status and no visibility move is unexplained and fails marks, naming the evidence it lacks", () => {
  const judgement = judge(replace(caseOf("desktop", "issue-comment"), unmarked("first", 3, [200])));

  expect(pressOf(judgement, "desktop", "issue-comment", "first", 3)).toMatchObject({
    attemptEvidence: null,
    outcome: "no mark",
  });
  expect(judgement.failures).toEqual([
    expect.objectContaining({
      detail: expect.stringContaining(
        "unexplained: no error status of its own read and no visibility move"
      ),
      gate: "marks",
      sequence: "first",
    }),
  ]);
});

/** `entry` with the page's mark of another row's open that started `startMs` after the press's
 *  input (page clock), and that mark's receiver copy unless `delivered` is false. */
function withPassedOpen(
  { press, rum }: Open,
  startMs: number,
  delivered = true,
  changes: Partial<PressRecord> = {}
): Open {
  if (press.inputAt === null) throw new Error("the fixture has no input");
  const context = native(30 + press.passedMarks.length);
  const at = press.inputAt + startMs + context.press_to_mark_ms;
  const copy: RumActionEvent = {
    action: { target: { name: "dispatch.inbox.open" }, type: "custom" },
    application: { id: application },
    context: { ...context, web_build: build },
    date: startedAt + at,
    session: { id: press.session ?? "" },
    type: "action",
    usr: { id: "alice" },
    view: { id: `view-${press.session}`, name: "/" },
  };
  return {
    press: { ...press, passedMarks: [...press.passedMarks, { at, context }], ...changes },
    rum: delivered ? [...rum, copy] : rum,
  };
}

test("an open of another row before the press's first input is the driver's move and one a later key passed is abandoned, both listed and neither timed in the case", () => {
  // Keys `j` and Enter: the first key 100 ms before the last, whose time is the press's input.
  const keys = open("desktop", "issue-comment", "repeated", 3, native(103));
  const firstKey = { clickedAt: keys.press.clickedAt - 100 };
  const judgement = judge(
    replace(
      caseOf("desktop", "issue-comment"),
      withPassedOpen(withPassedOpen(keys, -500, true, firstKey), -60, true, firstKey)
    )
  );

  expect(pressOf(judgement, "desktop", "issue-comment", "repeated", 3)).toMatchObject({
    ms: 103,
    outcome: "completed",
    passed: [
      { outcome: "driver move", startMs: -400 },
      { outcome: "abandoned", startMs: 40 },
    ],
  });
  expect(sequenceOf(judgement, "desktop", "repeated").n).toBe(REQUIRED_PRESSES);
  expect(failed(judgement)).toEqual([]);
});

test("an open of another row after a pointer press, and one whose mark the receiver never took, fail marks", () => {
  for (const passed of [
    withPassedOpen(open("desktop", "issue-comment", "repeated", 2, native(102)), 10),
    withPassedOpen(open("desktop", "issue-comment", "repeated", 2, native(102)), -500, false),
  ]) {
    const judgement = judge(replace(caseOf("desktop", "issue-comment"), passed));

    expect(
      pressOf(judgement, "desktop", "issue-comment", "repeated", 2).passed.map(
        ({ outcome }) => outcome
      )
    ).toEqual([passed.rum.length > 1 ? "unexplained" : "undelivered"]);
    expect(failed(judgement)).toEqual([
      { gate: "marks", kind: "issue-comment", layout: "desktop", sequence: "repeated" },
    ]);
  }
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

const ownerList = "http://press.example.test/api/v1/issues/PRESS-1/comments";

test("a comment read the page made before the press that holds the selected owner's whole list fails membership", () => {
  const inputAt = 1_000 + 2 * 2_000;
  const own = threadRead("issue-comment-row");
  const ownerWide = {
    ...threadRead("issue-comment-row", ["unrelated-1", "unrelated-2"]),
    url: ownerList,
  };
  const preloaded = open("desktop", "issue-comment", "first", 2, native(102), {
    prePress: [resource(ownerList, inputAt, -800)],
    resources: [resource(own.url, inputAt)],
    responses: [ownerWide, own],
  });
  const judgement = judge(replace(caseOf("desktop", "issue-comment"), preloaded));

  expect(pressOf(judgement, "desktop", "issue-comment", "first", 2).membership).toEqual([
    { foreign: 2, url: ownerList },
  ]);
  expect(failed(judgement)).toEqual([
    { gate: "membership", kind: "issue-comment", layout: "desktop", sequence: "first" },
  ]);
});

/** A line of the stack's access log, as `server.log` holds it. */
function accessLine(fields: Record<string, string | number>): string {
  return `time=${fields.time} level=INFO msg="dispatch: request" method=GET ${Object.entries(fields)
    .filter(([name]) => name !== "time")
    .map(([name, value]) => `${name}=${value}`)
    .join(" ")}`;
}

test("the reads before each press show each read's wire and decoded bytes and its handler time from the access log, and say which the log does not join", () => {
  const inputAt = 1_000 + 2 * 2_000;
  const { press } = open("desktop", "issue-comment", "first", 2, native(102), {
    prePress: [
      resource(ownerList, inputAt, -800),
      resource("http://press.example.test/api/v1/me/replies?state=inbox", inputAt, -400),
    ],
  });
  const log = [
    accessLine({
      bytes: 600,
      db_calls: 2,
      db_ms: 11,
      db_wait_ms: 0,
      elapsed_ms: 37,
      path: "/api/v1/issues/PRESS-1/comments",
      time: new Date(press.clickedAt - 770).toISOString(),
      user_agent: press.userAgent,
    }),
    accessLine({
      bytes: 600,
      elapsed_ms: 99,
      path: "/api/v1/issues/PRESS-1/comments",
      time: new Date(press.clickedAt - 770).toISOString(),
      user_agent: "inbox-open-press/desktop/issue-comment/first/3",
    }),
  ].join("\n");

  expect(prePressLines([press], log)).toEqual([
    "- desktop/issue-comment/first-2: 2 reads, wire 1200 B, decoded 4000 B, handler 37 ms (1 of 2 joined): `/api/v1/issues/PRESS-1/comments` wire 600 B, decoded 2000 B, handler 37 ms; `/api/v1/me/replies?state=inbox` wire 600 B, decoded 2000 B, handler not joined",
  ]);
  expect(
    prePressLines([open("desktop", "issue-comment", "first", 3, native(103)).press], log)
  ).toEqual([]);
});

test("a read whose access line gives no handler time shows that time unknown, never 0 ms", () => {
  const inputAt = 1_000 + 2 * 2_000;
  const { press } = open("desktop", "issue-comment", "first", 2, native(102), {
    prePress: [resource(ownerList, inputAt, -800)],
  });
  const log = accessLine({
    bytes: 600,
    path: "/api/v1/issues/PRESS-1/comments",
    time: new Date(press.clickedAt - 770).toISOString(),
    user_agent: press.userAgent,
  });

  expect(prePressLines([press], log)).toEqual([
    "- desktop/issue-comment/first-2: 1 read, wire 600 B, decoded 2000 B, handler unknown (1 of 1 joined): `/api/v1/issues/PRESS-1/comments` wire 600 B, decoded 2000 B, handler unknown",
  ]);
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

test("a profile run's percentiles decide no gate, while its other gates still fail it", () => {
  const late = caseOf("desktop", "retired-decision", { first: Array(20).fill(250) });
  const profiled = judge(late, { mode: "profile" });
  expect(p90Gates(profiled).map(({ sequence, p90 }) => [sequence, p90])).toEqual([
    ["first", "not gating"],
    ["repeated", "not gating"],
  ]);
  expect(failed(profiled)).toEqual([]);
  expect(profiled.verdict).toBe("pass");
  expect(profiled.exitCode).toBe(0);

  const estimateOnly = judge(
    replace(late, open("desktop", "retired-decision", "repeated", 0, estimate(90))),
    { mode: "profile" }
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
      target: grownLists.issueComments.target,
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
        target: { items: measured(1_022, "items") },
      },
    },
    size: "small",
  });

  expect(judgement.coverage).toEqual([]);
  expect(judgement.exitCode).toBe(3);
});

test.each([
  ["missing", undefined],
  ["text", "2593"],
  ["not a number", Number.NaN],
] as const)(
  "a list whose size in a targeted unit is %s fails coverage in that unit",
  (_, items) => {
    const { items: _items, ...rest } = grownLists.issueComments.size;
    const unknownItems = {
      ...grownLists,
      issueComments: {
        size: (items === undefined ? rest : { ...rest, items }) as unknown as ListSize,
        target: grownLists.issueComments.target,
      },
    };
    const judgement = judge(caseOf("desktop", "agent"), { lists: unknownItems });

    expect(judgement.coverage).toEqual([
      { list: "issueComments", size: null, target: 40, unit: "items" },
    ]);
    expect(judgement.verdict).toBe("fail");
    expect(judgement.exitCode).toBe(1);
  }
);

/** The seed's lists with the agent read's figure in `unit` put as `figure`, and its size in that
 *  unit `size`. */
function withAgentFigure(
  unit: keyof ListSize,
  figure: unknown,
  size: number = grownLists.agents.size[unit]
): PressSeed["lists"] {
  return {
    ...grownLists,
    agents: {
      size: { ...grownLists.agents.size, [unit]: size },
      target: { ...grownLists.agents.target, [unit]: figure as SizingFigure },
    },
  };
}

/** `figure` with its field `field` removed, as a stored copy of a seed with it cut out. */
function without(figure: SizingFigure, field: keyof SizingFigure): Partial<SizingFigure> {
  const { [field]: _removed, ...rest } = figure;
  return rest;
}

/** A measured figure in `unit` whose source has `changes`. */
function sourcedBy(
  unit: SizingUnit,
  changes: Record<string, unknown>,
  label: SizingFigure["label"] = "measured"
): SizingFigure {
  const figure = measured(5_000, unit, { label });
  return { ...figure, source: { ...figure.source, ...changes } as SizingFigure["source"] };
}

for (const [shape, unit, figure, problem] of [
  [
    "with its source removed",
    "decoded",
    without(measured(5_000, "decoded"), "source"),
    "no source",
  ],
  ["with its label removed", "decoded", without(measured(5_000, "decoded"), "label"), "no label"],
  [
    "whose source names no read",
    "decoded",
    sourcedBy("decoded", { read: "" }),
    "its source names no read",
  ],
  [
    "whose read is a write route",
    "decoded",
    sourcedBy("decoded", { request: "POST /api/v1/agents/{session_id}/messages" }),
    "its read POST /api/v1/agents/{session_id}/messages is not read-only",
  ],
  [
    "read with another identity",
    "decoded",
    sourcedBy("decoded", { credential: "another session's credential" }),
    "its read used another session's credential, not the reader's own access",
  ],
  [
    "read with a person's grant",
    "decoded",
    sourcedBy("decoded", { credential: "a person's grant" }),
    "its read used a person's grant, not the reader's own access",
  ],
  [
    "from a read-only source not on the permitted list",
    "decoded",
    sourcedBy("decoded", { read: "a copy of the production database" }),
    "its source's read a copy of the production database is not a permitted read",
  ],
  [
    "counting items from a wire-byte read",
    "items",
    sourcedBy("items", { unit: "wire" }),
    "its read measured wire, not items",
  ],
  [
    "reconstructed, counting items from a wire-byte read",
    "items",
    sourcedBy("items", { unit: "wire" }, "reconstructed"),
    "its read measured wire, not items",
  ],
  [
    "with its limits removed",
    "decoded",
    without(measured(5_000, "decoded"), "limits"),
    "no limits",
  ],
  ["with its time removed", "decoded", without(measured(5_000, "decoded"), "time"), "no time"],
  [
    "with its record removed",
    "decoded",
    without(measured(5_000, "decoded"), "record"),
    "no record",
  ],
  [
    "with its encoding removed",
    "decoded",
    without(measured(5_000, "decoded"), "encoding"),
    "no encoding",
  ],
  [
    "with its read scope removed",
    "decoded",
    without(measured(5_000, "decoded"), "scope"),
    "no read scope",
  ],
  [
    "labelled measured from a refused read",
    "decoded",
    sourcedBy("decoded", { ended: "refused" }),
    "a refused read labelled measured",
  ],
  [
    "labelled measured from a partial read",
    "decoded",
    sourcedBy("decoded", { ended: "partial" }),
    "a partial read labelled measured",
  ],
  [
    "labelled unknown with its reason removed",
    "decoded",
    without(refused("decoded"), "reason"),
    "an unknown figure with no reason",
  ],
  [
    "labelled unknown that gains decoded: 2000000",
    "decoded",
    { ...refused("decoded"), value: 2_000_000 },
    "an unknown figure holds the value 2000000",
  ],
] as const) {
  test(`an agent read's figure ${shape} fails coverage, naming why`, () => {
    const judgement = judge(caseOf("desktop", "agent"), { lists: withAgentFigure(unit, figure) });

    expect(judgement.coverage).toEqual([{ list: "agents", problem, unit }]);
    expect(judgement.exitCode).toBe(1);
  });
}

test("an unknown figure from a refused read, with its reason, holds no target: a list of any size in that unit passes coverage", () => {
  const judgement = judge(caseOf("desktop", "agent"), {
    lists: withAgentFigure("decoded", refused("decoded"), 1),
  });

  expect(judgement.coverage).toEqual([]);
  expect(judgement.exitCode).toBe(0);
});

/** A source that covered only part of what exists, as the agent read's thread reads did. */
const partly = {
  credential: "own",
  ended: "partial",
  read: "Dispatch read",
  request: "GET /api/v1/messages/{id}",
} as const;

test("the report prints each figure beside its label and its source, and an unknown one as unknown with its reason, never as a maximum", () => {
  const lists: PressSeed["lists"] = {
    ...grownLists,
    agents: {
      size: { ...grownLists.agents.size, decoded: 2_513_231, items: 400 },
      target: {
        decoded: refused("decoded"),
        items: measured(385, "items", {
          label: "lower bound",
          source: { ...partly, unit: "items" },
        }),
        roots: measured(47, "roots", {
          label: "reconstructed",
          source: { ...partly, unit: "roots" },
        }),
        wire: measured(1_200, "wire"),
      },
    },
  };
  const text = sizingLines({ ...seedShape, askThreads, lists, members, size: "production" }).join(
    "\n"
  );

  expect(text).toContain(
    `- agents: wire 1200 against 1200 measured; decoded 2513231 against unknown (${AGENT_REFUSAL}): this list's largest decoded is not proved; plain 900, no figure; items 400 against 385 lower bound; roots 51 against 47 reconstructed`
  );
  expect(text).toContain(
    `| agents | decoded | unknown | unknown | Dispatch read | GET /api/v1/agents/{session_id}/messages | own | decoded | refused | dispatch://EXAMPLE-1/comment/00000000-0000-4000-8000-00000000000c | 2026-01-01T07:32:00Z | gzip with display trees (Dispatch-Trees: 1), as a browser reads it | the whole list, unpaged, read once | the largest list of the request log's sample; a larger one outside it is not ruled out | ${AGENT_REFUSAL} |`
  );
  expect(text).toContain(
    "| agents | items | 385 | lower bound | Dispatch read | GET /api/v1/messages/{id} | own | items | partial |"
  );
  expect(text).not.toContain("at least");
  expect(judge(caseOf("desktop", "agent"), { lists }).coverage).toEqual([]);
});

test("a kind with no figure prints its reason and that its largest count is not proved, and holds no target", () => {
  const seed = {
    ...seedShape,
    askThreads,
    lists: grownLists,
    members,
    size: "production",
  } as const;
  const text = sizingLines(seed).join("\n");

  expect(text).toContain(
    `- decision (row \`decision-row\`): replies unknown, against unknown (${AGENT_REFUSAL}): this case's largest count is not proved`
  );
  expect(text).toContain(
    "- issue-comment (row `issue-comment-row`): 2 replies, against 2 measured"
  );
  expect(text).toContain(
    `- Documents: 12 sections; the largest spec 12 measured; the largest decision document unknown (${AGENT_REFUSAL}): the largest document's sections are not proved`
  );
  expect(text).not.toContain("at least");
  expect(judge(caseOf("desktop", "agent")).coverage).toEqual([]);
});

for (const [kind, value, changes, size] of [
  ["issue-comment", 84, {}, 2],
  ["agent", 91, {}, 1],
  [
    "answered-ask",
    335,
    { askThreads: { [rows["answered-ask"].row]: askReplies.slice(0, 40).map(({ id }) => id) } },
    40,
  ],
] as const) {
  test(`a long ${kind} thread under its figure in replies, counted from the seed's own record of that thread, fails coverage`, () => {
    const judgement = judge(caseOf("desktop", "agent"), {
      ...changes,
      shape: {
        threads: { ...threads, [kind]: { ...threads[kind], figure: measured(value, "replies") } },
      },
    });

    expect(judgement.coverage).toEqual([
      { list: `threads.${kind}`, size, target: value, unit: "replies" },
    ]);
    expect(judgement.exitCode).toBe(1);
  });
}

test("a measured thread figure whose row the seed recorded no thread of fails coverage, its size unknown", () => {
  const judgement = judge(caseOf("desktop", "agent"), {
    shape: {
      threads: { ...threads, decision: { ...threads.decision, figure: measured(3, "replies") } },
    },
  });

  expect(judgement.coverage).toEqual([
    { list: "threads.decision", size: null, target: 3, unit: "replies" },
  ]);
});

test("generated documents of fewer sections than a measured largest spec fail coverage", () => {
  const judgement = judge(caseOf("desktop", "agent"), {
    shape: {
      documents: {
        ...seedShape.documents,
        figures: { ...seedShape.documents.figures, spec: measured(20, "sections") },
      },
    },
  });

  expect(judgement.coverage).toEqual([
    { list: "documents.spec", size: 12, target: 20, unit: "sections" },
  ]);
});

for (const [document, text] of [
  ["spec", { decisions: 9_000, retiredDecisions: 9_100, spec: 11_999 }],
  ["decisions", { decisions: 8_999, retiredDecisions: 9_100, spec: 12_000 }],
  ["retiredDecisions", { decisions: 9_000, retiredDecisions: 8_999, spec: 12_000 }],
] as const) {
  test(`a ${document} document whose text the seed wrote under its figure in bytes fails coverage`, () => {
    const judgement = judge(caseOf("desktop", "agent"), {
      shape: { documents: { ...seedShape.documents, text } },
    });

    expect(judgement.coverage).toEqual([
      {
        list: `documents.${document}`,
        size: text[document],
        target: document === "spec" ? 12_000 : 9_000,
        unit: "text",
      },
    ]);
  });
}

for (const kind of ["approval", "decision", "decision-reply"] as const) {
  test(`a ${kind} thread whose read on the wire is under its figure in wire bytes fails coverage, whatever its replies reach`, () => {
    const judgement = judge(caseOf("desktop", "agent"), {
      shape: {
        threads: {
          ...threads,
          [kind]: { ...threads[kind], wire: { figure: measured(1_200, "wire"), size: 1_199 } },
        },
      },
    });

    expect(judgement.coverage).toEqual([
      { list: `threads.${kind}`, size: 1_199, target: 1_200, unit: "wire" },
    ]);
  });
}

test("a production seed recorded before it kept its thread and document figures, its anchors and its agent read's shape fails coverage on each", () => {
  const judgement = judgeRun({
    presses: caseOf("desktop", "agent").map(({ press }) => press),
    rum: caseOf("desktop", "agent").flatMap(({ rum }) => rum),
    run: { kinds: ["agent"], layouts: ["desktop"] },
    seed: { askThreads, lists: grownLists, members, size: "production" },
  });

  expect(judgement.coverage.map(({ list, problem }) => `${list}: ${problem}`)).toEqual([
    "threads.issue-comment: no figure",
    "threads.agent: no figure",
    "threads.answered-ask: no figure",
    "threads.decision: no figure",
    "threads.decision-reply: no figure",
    "threads.retired-decision: no figure",
    "threads.open-ask: no figure",
    "threads.approval: no figure",
    "threads.issue-message: no figure",
    "threads.approval: no figure",
    "threads.decision: no figure",
    "threads.decision-reply: no figure",
    "documents.spec: no figure",
    "documents.decisions: no figure",
    "documents.spec: no figure",
    "documents.decisions: no figure",
    "documents.retiredDecisions: no figure",
    "anchors.spec: the seed recorded no anchored sections",
    "anchors.projectDocument: the seed recorded no anchored sections",
    "agents: the seed recorded no shape of the agent read",
  ]);
  expect(judgement.exitCode).toBe(1);
});

test("an agent read whose conversations number 50 or fewer fails coverage, whatever its other units reach", () => {
  const capped = withAgentFigure("roots", measured(47, "roots"), 50);
  const judgement = judge(caseOf("desktop", "agent"), { lists: capped });

  expect(judgement.coverage).toEqual([
    {
      list: "agents",
      problem:
        "the read holds 50 roots, no more than the newest 50 it keeps whatever their read state, so a read capped there covers it whole",
      unit: "roots",
    },
  ]);
  expect(judgement.exitCode).toBe(1);
});

test("an agent read whose older unread conversation stands inside its newest 50 fails coverage", () => {
  const judgement = judge(caseOf("desktop", "agent"), {
    shape: { agentWindow: { newerRoots: 12, olderOutsideNewest: false } },
  });

  expect(judgement.coverage).toEqual([
    {
      list: "agents",
      problem:
        "alice's older unread conversation stands inside the newest 50 of the read, after 12 roots",
      unit: "roots",
    },
  ]);
});

for (const items of [2, 40]) {
  test(`an answered ask's thread cut to ${items} replies, as a display fold shows it, fails coverage through its count`, () => {
    const folded: PressSeed["lists"] = {
      ...grownLists,
      ask: {
        size: { ...grownLists.ask.size, items },
        target: { ...grownLists.ask.target, items: measured(335, "items") },
      },
    };
    const judgement = judge(caseOf("desktop", "agent"), { lists: folded });

    expect(judgement.coverage).toEqual([{ list: "ask", size: items, target: 335, unit: "items" }]);
  });
}

for (const [document, end, anchored] of [
  ["spec", "first", { "reply:spec-30": 30, "reply:spec-118": 118 }],
  ["projectDocument", "last", { "reply:runbook-1": 1, "reply:runbook-60": 60 }],
] as const) {
  test(`a ${document} whose anchored rows sit at sections ${Object.values(anchored).join(" and ")} of 120, none in its ${end} 2, fails coverage`, () => {
    const judgement = judge(caseOf("desktop", "agent"), {
      shape: {
        anchors: {
          projectDocument: { "reply:runbook-0": 0, "reply:runbook-118": 118 },
          spec: { "reply:spec-1": 1, "reply:spec-118": 118 },
          [document]: anchored,
        },
        documents: { ...seedShape.documents, sections: 120 },
      },
    });

    expect(judgement.coverage).toEqual([
      {
        list: `anchors.${document}`,
        problem: `no anchored row in its ${end} 2 sections (anchored at sections ${Object.values(anchored).join(", ")} of 120)`,
        unit: "sections",
      },
    ]);
  });
}

/** A press of the long answered ask whose mark found `view` of its thread, over the reader's
 *  unread row, with the context's read of the ask holding all 335 replies, and each reply in view
 *  holding the whole of its text. */
function askOpen(
  sequence: Sequence,
  index: number,
  view: ThreadView = drawnThread(40),
  changes: Partial<PressRecord> = {}
): Open {
  const ms = 120 + index;
  const said = new Map(askReplies.map(({ id, words }) => [id, words]));
  const inView = view.replies.flatMap(({ id, inView: seen }) =>
    id === null || !seen ? [] : [{ id, words: said.get(id) ?? "" }]
  );
  return open("desktop", "answered-ask", sequence, index, native(ms), {
    askRead: { replies: askReplies },
    atMark: {
      at: 1_000 + index * 2_000 + ms,
      folded: 0,
      holders: inView.map(({ id, words }) => ({
        part: "markdown",
        post: id,
        question: false,
        tag: "p",
        whole: true,
        words,
      })),
      posts: inView.map(({ id }) => ({ body: 1, id })),
      thread: view,
      turns: [],
      visible: true,
    },
    threadRow: unreadRow,
    ...changes,
  });
}

/** Both sequences of the answered ask's case, each mark finding its first 40 replies drawn. */
const askCase = () =>
  SEQUENCES.flatMap((sequence) => steady().map((_, index) => askOpen(sequence, index)));

test("an answered ask whose 335 replies drew their first 40 by the mark, the rest standing in below the view, is ready", () => {
  const judgement = judge(askCase());

  expect(failed(judgement)).toEqual([]);
  expect(pressOf(judgement, "desktop", "answered-ask", "first", 0)).toMatchObject({
    completeness: [],
    native: "ready",
    thread: { drawn: 40, folded: 0, read: 335 },
  });
  expect(judgement.verdict).toBe("pass");
});

test("an answered ask its reader has read is held to the base's fold over all but its newest two replies", () => {
  const folded = drawnThread(2, { folds: [{ count: 333, open: false }] }, askReplies.slice(333));
  const read = judge(replace(askCase(), askOpen("repeated", 2, folded, { threadRow: readRow })));
  const unread = judge(replace(askCase(), askOpen("repeated", 2, folded)));

  expect(failed(read)).toEqual([]);
  expect(pressOf(read, "desktop", "answered-ask", "repeated", 2).thread).toEqual({
    drawn: 2,
    folded: 333,
    read: 335,
  });
  expect(pressOf(unread, "desktop", "answered-ask", "repeated", 2).completeness).toEqual([
    'fold differs from the base: [{"count":333,"open":false}] where the base folds 0',
    "wrong reply drawn: 2 not the read's at their place, the first at 1 in view, where the read holds ask-reply-1",
    "undrawn with no stand-in: 333",
  ]);
  expect(failed(unread)).toEqual([
    { gate: "native", kind: "answered-ask", layout: "desktop", sequence: "repeated" },
  ]);
});

const swapped = [...askReplies.slice(1, 2), ...askReplies.slice(0, 1), ...askReplies.slice(2)];
const otherWords = askReplies.map((reply, index) =>
  index === 5 ? { ...reply, words: askReplies[6]?.words ?? "" } : reply
);
const unnamed = drawnThread(40);

/** Each way a mark can come before the thread its read gives: what the press holds in place of
 *  the ready press (`view`, the thread at the mark), and the problems that names. */
const NOT_READY: readonly (readonly [
  string,
  Partial<PressRecord> & { readonly view?: ThreadView },
  readonly string[],
])[] = [
  [
    "a stand-in for its undrawn replies in view",
    { view: drawnThread(40, { standInsInView: 1 }) },
    ["stand-in in view"],
  ],
  [
    "a reply body in view still waiting on its Markdown",
    { view: drawnThread(40, { pendingInView: 1 }) },
    ["pending body in view: 1"],
  ],
  [
    "two reply bodies in view drawn as raw Markdown",
    { view: drawnThread(40, { rawInView: 2 }) },
    ["raw Markdown in view: 2"],
  ],
  [
    "the view reaching below its last drawn reply",
    { view: drawnThread(40, { tailInView: true }) },
    ["undrawn replies in view: 295"],
  ],
  [
    "undrawn replies with no stand-in",
    { view: drawnThread(40, { standIns: 0 }) },
    ["undrawn with no stand-in: 295"],
  ],
  [
    "two replies drawn in each other's place",
    { view: drawnThread(40, {}, swapped) },
    [
      "wrong reply drawn: 2 not the read's at their place, the first at 1 in view, where the read holds ask-reply-1",
    ],
  ],
  [
    "a reply drawn under its own ID with another reply's words",
    { view: drawnThread(40, {}, otherWords) },
    [
      "wrong reply drawn: 1 not the read's at their place, the first at 6, where the read holds ask-reply-6",
    ],
  ],
  [
    "a reply drawn with no ID",
    {
      view: {
        ...unnamed,
        replies: unnamed.replies.map((reply) =>
          reply.index === 0 ? { ...reply, id: null } : reply
        ),
      },
    },
    [
      "wrong reply drawn: 1 not the read's at their place, the first at 1 in view, where the read holds ask-reply-1",
    ],
  ],
  [
    "a fold the base draws over no unread thread",
    { view: drawnThread(40, { folds: [{ count: 3, open: false }] }) },
    ['fold differs from the base: [{"count":3,"open":false}] where the base folds 0'],
  ],
  [
    "more replies drawn than its read holds",
    { view: drawnThread(335, { drawn: 336 }) },
    ["more replies drawn than the read shows: 336 of 335"],
  ],
  ["no read of the ask", { askRead: null }, ["no thread read"]],
  [
    "a read of the ask other than the seed's replies",
    { askRead: { replies: askReplies.slice(1) } },
    ["thread read differs from the seed: 334 replies read where the seed holds 335"],
  ],
  ["no read of the reader's row", { threadRow: null }, ["no Inbox row"]],
  [
    "an unread row with no read mark",
    { threadRow: { ...unreadRow, read_through: null } },
    ["no read mark on an unread row"],
  ],
  [
    "no thread read at the mark",
    { atMark: { at: 7_123, folded: 0, turns: [], visible: true } },
    ["no thread view at the mark"],
  ],
];

for (const [shape, { view, ...changes }, completeness] of NOT_READY) {
  test(`an answered ask's mark with ${shape} fails native readiness`, () => {
    const judgement = judge(replace(askCase(), askOpen("first", 3, view, changes)));

    expect(pressOf(judgement, "desktop", "answered-ask", "first", 3)).toMatchObject({
      completeness,
      native: "mark before the complete result",
    });
    expect(failed(judgement)).toEqual([
      { gate: "native", kind: "answered-ask", layout: "desktop", sequence: "first" },
    ]);
    expect(judgement.exitCode).toBe(1);
  });
}

test("an answered ask the seed read no replies of fails every native mark of it", () => {
  const judgement = judge(askCase(), { askThreads: {} });

  expect(pressOf(judgement, "desktop", "answered-ask", "repeated", 7).completeness).toEqual([
    "no seed replies",
  ]);
  expect(failed(judgement)).toEqual([
    { gate: "native", kind: "answered-ask", layout: "desktop", sequence: "first" },
    { gate: "native", kind: "answered-ask", layout: "desktop", sequence: "repeated" },
  ]);
});

/** The session's reply to the answered decision, as its ask's read answers it. */
const decisionReply: AskReplySeen = {
  created_at: "2026-01-02T00:00:01Z",
  id: "decision-reply-1",
  words: "Noted, list 1 ships short.",
};

/** A press of the decision's Reply row whose mark found `view` of its ask's thread. */
function decisionReplyOpen(sequence: Sequence, index: number, view: ThreadView): Open {
  const ms = 120 + index;
  return open("desktop", "decision-reply", sequence, index, native(ms), {
    askRead: { replies: [decisionReply] },
    atMark: { at: 1_000 + index * 2_000 + ms, folded: 0, thread: view, turns: [], visible: true },
    threadRow: {
      read_through: "2026-01-02T00:00:00Z",
      reply_at: decisionReply.created_at,
      unread: true,
    },
  });
}

test("a decision's Reply row is held at its mark to its ask's reply: drawn it is ready, missing it fails native", () => {
  const whole = drawnThread(1, {}, [decisionReply]);
  const opens = SEQUENCES.flatMap((sequence) =>
    steady().map((_, index) => decisionReplyOpen(sequence, index, whole))
  );
  const ready = judge(opens);
  const noReply = judge(
    replace(opens, decisionReplyOpen("first", 1, { ...whole, drawn: 0, replies: [], standIns: 0 }))
  );

  expect(pressOf(ready, "desktop", "decision-reply", "first", 1)).toMatchObject({
    completeness: [],
    native: "ready",
  });
  expect(failed(ready)).toEqual([]);
  expect(pressOf(noReply, "desktop", "decision-reply", "first", 1).native).toBe(
    "mark before the complete result"
  );
  expect(failed(noReply)).toEqual([
    { gate: "native", kind: "decision-reply", layout: "desktop", sequence: "first" },
  ]);
});

test("a decision's Reply row pressed after the page's gathered read answered its ask takes its thread from that batch, with no read of its own, and is ready", () => {
  // A trimmed lab record: the ask read the page's reference-reads batch answered before a press
  // whose cache it filled, so the press sent no ask read of its own.
  const batch = {
    items: [
      { body: { id: "other" }, read: "/api/v1/reference-targets?ref=x", status: 200 },
      {
        body: { replies: [{ ...decisionReply, body: decisionReply.words }] },
        read: "/api/v1/asks/decision-reply-ask",
        status: 200,
      },
      { body: {}, read: "/api/v1/asks/missing-ask", status: 404 },
    ],
  };
  const reads = threadReadsOf(
    "http://press.example.test/api/v1/reference-reads?read=%2Fapi%2Fv1%2Fasks%2Fdecision-reply-ask",
    batch
  );
  expect(reads.map(({ id, read }) => [id, read.replies.map((reply) => reply.id)])).toEqual([
    ["decision-reply-ask", ["decision-reply-1"]],
  ]);
  const opens = SEQUENCES.flatMap((sequence) =>
    steady().map((_, index) =>
      decisionReplyOpen(sequence, index, drawnThread(1, {}, [decisionReply]))
    )
  ).map(({ press, rum }) => ({ press: { ...press, askRead: reads[0]?.read ?? null }, rum }));

  expect(pressOf(judge(opens), "desktop", "decision-reply", "repeated", 2)).toMatchObject({
    completeness: [],
    native: "ready",
  });
});

const commentTurns = ["root-1", "reply-1", "reply-2"].map((id, index) => ({
  created_at: `2026-01-02T00:00:0${index}Z`,
  id,
  words: `Turn ${index}: the ledger stays at its own place.`,
}));

function stagedComment(
  changes: Partial<PressRecord> = {},
  view = drawnThread(2, {}, commentTurns)
) {
  return open("desktop", "issue-comment", "first", 0, native(120), {
    askRead: { replies: commentTurns.slice(1), root: commentTurns[0] },
    atMark: {
      at: 1_120,
      folded: 0,
      thread: view,
      turns: ["root-1", "reply-1"],
      visible: true,
    },
    threadRow: unreadRow,
    ...changes,
  });
}

test("a staged comment thread complete at the mark passes against its own read", () => {
  const judgement = judge(replace(caseOf("desktop", "issue-comment"), stagedComment()));
  expect(pressOf(judgement, "desktop", "issue-comment", "first", 0)).toMatchObject({
    completeness: [],
    native: "ready",
    thread: { drawn: 2, folded: 0, read: 3 },
  });
  expect(judgement.verdict).toBe("pass");
});

for (const [what, view, changes, problem] of [
  [
    "wrong words",
    drawnThread(
      2,
      {},
      commentTurns.map((turn, index) =>
        index === 1 ? { ...turn, words: "Another turn's entirely different words." } : turn
      )
    ),
    {},
    "wrong reply drawn",
  ],
  [
    "wrong order",
    drawnThread(2, {}, [
      ...commentTurns.slice(1, 2),
      ...commentTurns.slice(0, 1),
      ...commentTurns.slice(2),
    ]),
    {},
    "wrong reply drawn",
  ],
  [
    "a stand-in in view",
    drawnThread(2, { standInsInView: 1 }, commentTurns),
    {},
    "stand-in in view",
  ],
  ["no read", drawnThread(2, {}, commentTurns), { askRead: null }, "no thread read"],
  ["no row", drawnThread(2, {}, commentTurns), { threadRow: null }, "no Inbox row"],
  [
    "no view",
    drawnThread(2, {}, commentTurns),
    { atMark: { at: 1_120, folded: 0, turns: ["root-1", "reply-1"], visible: true } },
    "no thread view at the mark",
  ],
  [
    "no new fields",
    drawnThread(2, {}, commentTurns),
    {
      askRead: undefined,
      threadRow: undefined,
      atMark: { at: 1_120, folded: 0, turns: ["root-1", "reply-1"], visible: true },
    },
    "no thread read",
  ],
  [
    "a stand-in beside all turns with no read",
    drawnThread(3, { standIns: 1 }, commentTurns),
    {
      askRead: null,
      atMark: {
        at: 1_120,
        folded: 0,
        turns: ["root-1", "reply-1", "reply-2"],
        visible: true,
        thread: drawnThread(3, { standIns: 1 }, commentTurns),
      },
    },
    "no thread read",
  ],
  [
    "an observed stand-in but no new thread view",
    drawnThread(3, {}, commentTurns),
    {
      askRead: undefined,
      threadRow: undefined,
      atMark: {
        at: 1_120,
        folded: 0,
        standIns: 1,
        turns: ["root-1", "reply-1", "reply-2"],
        visible: true,
      },
    },
    "no thread read",
  ],
] as const) {
  test(`a staged comment thread with ${what} fails native completeness`, () => {
    const judgement = judge(
      replace(caseOf("desktop", "issue-comment"), stagedComment(changes, view))
    );
    const press = pressOf(judgement, "desktop", "issue-comment", "first", 0);
    expect(press.native).toBe("mark before the complete result");
    expect(press.completeness.some((line) => line.startsWith(problem))).toBe(true);
    expect(judgement.exitCode).toBe(1);
  });
}

test("a comment record with no thread view at its mark is not complete, whatever its turns and fold", () => {
  const opens = caseOf("desktop", "issue-comment").map(({ press, rum }) => {
    if (press.mark === null) throw new Error("the fixture has no mark");
    return {
      press: {
        ...press,
        atMark: {
          at: press.mark.at,
          ending: [bodyEnd("issue-comment-row", press.mark.at)],
          folded: 0,
          turns: ["root-1", "reply-1", "reply-2"],
          visible: true,
        },
      },
      rum,
    };
  });
  const judgement = judge(opens);
  const press = pressOf(judgement, "desktop", "issue-comment", "first", 0);
  expect(press.native).toBe("mark before the complete result");
  expect(press.completeness).toContain("no thread view at the mark");
  expect(judgement.exitCode).toBe(1);
});

test("stored-report comparison preserves every gate, attempt time and original failure", () => {
  const base = judge(caseOf("desktop", "issue-comment"));
  expect(compareJudgements(base, judge(caseOf("desktop", "issue-comment")))).toEqual([]);
  expect(
    compareJudgements(base, {
      ...base,
      presses: base.presses.map((press, index) => (index === 0 ? { ...press, ms: 121 } : press)),
    })
  ).toEqual(["presses"]);
  expect(
    compareJudgements(base, {
      ...base,
      failures: [
        {
          detail: "An original unexplained failure",
          gate: "native",
          kind: "issue-comment",
          layout: "desktop",
          sequence: "first",
        },
      ],
    })
  ).toEqual(["failures"]);
});

test("an open question's card does not need a selected conversation read", () => {
  const entry = open("desktop", "retired-decision", "first", 0, native(120), {
    atMark: { at: 1_120, folded: 0, thread: drawnThread(0, {}, []), turns: [], visible: true },
    kind: "open-ask",
  });
  expect(judge([entry]).presses[0]?.native).toBe("ready");
});

test("a required selected comment body read failure is unavailable proof, not empty membership", async () => {
  const response: ResponseEntry & { bodyError?: string; commentIds?: readonly string[] } = {
    ...threadRead(rows["issue-comment"].row),
    commentIds: undefined,
  };
  await deferredResponseBody(
    {
      json: () => Promise.reject(new Error("CDP response body evicted")),
    },
    () => {
      throw new Error("the failed selected body was accepted");
    },
    (error) => {
      response.bodyError = error instanceof Error ? error.message : String(error);
    }
  )();
  const judgement = judge(
    replace(caseOf("desktop", "issue-comment"), stagedComment({ responses: [response] }))
  );
  const press = pressOf(judgement, "desktop", "issue-comment", "first", 0);
  expect(press.native).toBe("mark before the complete result");
  expect(press.completeness).toContain(
    `body proof unavailable: ${response.url}: CDP response body evicted`
  );
  expect(press.membership).toEqual([
    {
      url: response.url,
      foreign: null,
      error: "CDP response body evicted",
    },
  ]);
  expect(judgement.exitCode).toBe(1);
});

test("an old whole-drawn record cannot turn an absent comment body into empty membership", () => {
  const response = { ...threadRead(rows["issue-comment"].row), commentIds: undefined };
  const missing = open("desktop", "issue-comment", "first", 0, native(120), {
    responses: [response],
  });
  const judgement = judge(replace(caseOf("desktop", "issue-comment"), missing));
  const press = pressOf(judgement, "desktop", "issue-comment", "first", 0);
  expect(press.native).toBe("ready");
  expect(press.membership).toEqual([
    {
      url: response.url,
      foreign: null,
      error: "comment membership body unavailable",
    },
  ]);
  expect(judgement.exitCode).toBe(1);
});

test("a fresh whole ThreadView retains the strict seed-order path across a normal closed fold", () => {
  const ids = ["root-1", "r1", "r2", "r3", "r4", "r5", "r6"];
  const shown = ["root-1", "r5", "r6"].map((id) => ({
    id,
    created_at: "2026-01-02T00:00:00Z",
    words: `Words of ${id}`,
  }));
  const view = drawnThread(3, { folds: [{ count: 4, open: false }] }, shown);
  const entry = open("desktop", "issue-comment", "first", 0, native(120), {
    atMark: {
      at: 1_120,
      folded: 4,
      standIns: 0,
      thread: view,
      turns: ["root-1", "r5", "r6"],
      visible: true,
    },
    responses: [
      {
        ...threadRead(rows["issue-comment"].row),
        commentIds: ids,
        url: "http://press.example.test/api/v1/issues/CORE-1/comments",
      },
    ],
  });
  const judgement = judge([entry], { members: { ...members, "issue-comment-row": ids } });
  expect(judgement.presses[0]).toMatchObject({ native: "ready", completeness: [], thread: null });
});

for (const field of [
  "drawn",
  "standIns",
  "standInsInView",
  "pendingInView",
  "rawInView",
  "tailInView",
] as const) {
  test(`a staged view without ${field} cannot claim the missing observation is zero`, () => {
    const view = drawnThread(2, {}, commentTurns);
    Reflect.deleteProperty(view, field);
    const judgement = judge(replace(caseOf("desktop", "issue-comment"), stagedComment({}, view)));
    expect(pressOf(judgement, "desktop", "issue-comment", "first", 0).native).toBe(
      "mark before the complete result"
    );
    expect(judgement.exitCode).toBe(1);
  });
}

for (const [what, changes] of [
  [
    "wrong turn order in a fresh whole ThreadView",
    {
      atMark: {
        at: 1_120,
        folded: 0,
        standIns: 0,
        turns: ["reply-1", "root-1", "reply-2"],
        visible: true,
        thread: drawnThread(3, {}, [
          ...commentTurns.slice(1, 2),
          ...commentTurns.slice(0, 1),
          ...commentTurns.slice(2),
        ]),
      },
    },
  ],
  [
    "a pending body in view in a fresh whole ThreadView",
    {
      atMark: {
        at: 1_120,
        folded: 0,
        standIns: 0,
        turns: ["root-1", "reply-1", "reply-2"],
        visible: true,
        thread: drawnThread(3, { pendingInView: 1 }, commentTurns),
      },
    },
  ],
  [
    "raw Markdown in view in a fresh whole ThreadView",
    {
      atMark: {
        at: 1_120,
        folded: 0,
        standIns: 0,
        turns: ["root-1", "reply-1", "reply-2"],
        visible: true,
        thread: drawnThread(3, { rawInView: 1 }, commentTurns),
      },
    },
  ],
  [
    "a stand-in in a fresh whole ThreadView",
    {
      atMark: {
        at: 1_120,
        folded: 0,
        standIns: 0,
        turns: ["root-1", "reply-1", "reply-2"],
        visible: true,
        thread: drawnThread(3, { standIns: 1 }, commentTurns),
      },
    },
  ],
] as const) {
  test(`${what} forbids the whole-drawn shortcut and fails without read evidence`, () => {
    const entry = open("desktop", "issue-comment", "first", 0, native(120), {
      responses: [threadRead(rows["issue-comment"].row)],
      ...changes,
    });
    const judgement = judge(replace(caseOf("desktop", "issue-comment"), entry));
    expect(pressOf(judgement, "desktop", "issue-comment", "first", 0).native).toBe(
      "mark before the complete result"
    );
    expect(judgement.exitCode).toBe(1);
  });
}

/** What the recorder's page reader (`DRAWN_THREAD_SCRIPT`) reads of the issue-comment thread with
 *  its three turns in view, laid out as Chromium lays it out: the last turn's body drawn, or still
 *  waiting for its engine, which leaves it empty at no size where it is placed. */
async function commentThreadRead(waiting: boolean): Promise<ThreadView> {
  const page = new Window();
  try {
    const turns = commentTurns.map(
      ({ id, words }) => `<article data-inbox-thread-turn="${id}"><div>${words}</div></article>`
    );
    page.document.body.innerHTML = `<section data-inbox-thread="${rows["issue-comment"].row}">${turns.join("")}</section>`;
    const last = page.document.querySelector('[data-inbox-thread-turn="reply-2"] > div');
    if (waiting) {
      last?.replaceChildren();
      last?.setAttribute("data-markdown-pending", "true");
    }
    for (const element of page.document.querySelectorAll("*")) {
      const empty = element.textContent === "";
      Object.defineProperty(element, "getBoundingClientRect", {
        configurable: true,
        value: () =>
          empty
            ? { bottom: 300, height: 0, left: 0, right: 0, top: 300, width: 0 }
            : { bottom: 400, height: 400, left: 0, right: 600, top: 0, width: 600 },
      });
    }
    new Function("window", "document", DRAWN_THREAD_SCRIPT)(page, page.document);
    const read: unknown = Reflect.get(page, "__drawnThread");
    if (typeof read !== "function") throw new Error("DRAWN_THREAD_SCRIPT installed no reader");
    return Reflect.apply(read, page, [page.document.querySelector("[data-inbox-thread]"), true]);
  } finally {
    await page.happyDOM.abort();
  }
}

test("an empty body still waiting for its engine in view counts as pending, and a mark taken over it is refused", async () => {
  const judged = async (waiting: boolean) => {
    const view = await commentThreadRead(waiting);
    const entry = open("desktop", "issue-comment", "first", 0, native(120), {
      atMark: {
        at: 1_120,
        folded: 0,
        standIns: 0,
        thread: view,
        turns: ["root-1", "reply-1", "reply-2"],
        visible: true,
      },
    });
    const judgement = judge(replace(caseOf("desktop", "issue-comment"), entry));
    return {
      native: pressOf(judgement, "desktop", "issue-comment", "first", 0).native,
      pendingInView: view.pendingInView,
    };
  };
  expect(await judged(false)).toEqual({ native: "ready", pendingInView: 0 });
  expect(await judged(true)).toEqual({
    native: "mark before the complete result",
    pendingInView: 1,
  });
});

/** The run's head and shape as the script and the spec write them, with `pressure` read 60 s
 *  apart: the node's disk stalled 3 s (some) and 1.2 s (full), its processors 0.6 s, the run's own
 *  container's disk 0.3 s, and the container's processor file has no full line. */
const runHead: RunHead = {
  commit: "0123456789abcdef0123456789abcdef01234567",
  cpus: 6,
  gvisor: false,
  image: null,
  node: "gke-example-node-a",
  pod: "legion-rt-example-pod",
  runnerClass: "build-nosandbox-spot",
};
const line = (avg10: number, avg60: number, total: number) => ({ avg10, avg300: 0, avg60, total });
const runShape: RunShape = {
  chromium: "156.0.0.0",
  elementTiming: true,
  endedAt: "2026-01-02T00:02:00.000Z",
  kinds: ["issue-comment"],
  layouts: ["desktop"],
  mode: "gate",
  pressure: {
    end: {
      at: "2026-01-02T00:01:30.000Z",
      cgroup: {
        cpu: { full: null, some: line(0.5, 0.25, 2_000_000) },
        io: { full: line(0, 0.1, 5_100_000), some: line(0.2, 0.5, 9_300_000) },
      },
      node: {
        cpu: { full: line(0, 0, 10), some: line(1, 1.5, 40_600_000) },
        io: { full: line(2.5, 2, 81_200_000), some: line(7.75, 5, 203_000_000) },
      },
    },
    start: {
      at: "2026-01-02T00:00:30.000Z",
      cgroup: {
        cpu: { full: null, some: line(0, 0, 2_000_000) },
        io: { full: line(0, 0, 5_100_000), some: line(0, 0, 9_000_000) },
      },
      node: {
        cpu: { full: line(0, 0, 10), some: line(0.5, 0.75, 40_000_000) },
        io: { full: line(0, 0.5, 80_000_000), some: line(0.25, 1, 200_000_000) },
      },
    },
  },
  processes: 2,
  samples: 20,
  seed: "production",
  startedAt: "2026-01-02T00:00:00.000Z",
  viewports: { desktop: LAYOUTS.desktop },
  workers: 1,
};

test("the report names the node the run ran on and the pressure over its timed presses beside its verdict", () => {
  const pressure = timedPhasePressure(runHead, runShape);
  expect(pressure).toEqual({
    from: "2026-01-02T00:00:30.000Z",
    node: "gke-example-node-a",
    pod: "legion-rt-example-pod",
    spans: [
      {
        end: { avg10: 7.75, avg60: 5 },
        line: "some",
        share: 0.05,
        source: "node io",
        stallUs: 3_000_000,
        start: { avg10: 0.25, avg60: 1 },
      },
      {
        end: { avg10: 2.5, avg60: 2 },
        line: "full",
        share: 0.02,
        source: "node io",
        stallUs: 1_200_000,
        start: { avg10: 0, avg60: 0.5 },
      },
      {
        end: { avg10: 1, avg60: 1.5 },
        line: "some",
        share: 0.01,
        source: "node cpu",
        stallUs: 600_000,
        start: { avg10: 0.5, avg60: 0.75 },
      },
      {
        end: { avg10: 0, avg60: 0 },
        line: "full",
        share: 0,
        source: "node cpu",
        stallUs: 0,
        start: { avg10: 0, avg60: 0 },
      },
      {
        end: { avg10: 0.2, avg60: 0.5 },
        line: "some",
        share: 0.005,
        source: "cgroup io",
        stallUs: 300_000,
        start: { avg10: 0, avg60: 0 },
      },
      {
        end: { avg10: 0, avg60: 0.1 },
        line: "full",
        share: 0,
        source: "cgroup io",
        stallUs: 0,
        start: { avg10: 0, avg60: 0 },
      },
      {
        end: { avg10: 0.5, avg60: 0.25 },
        line: "some",
        share: 0,
        source: "cgroup cpu",
        stallUs: 0,
        start: { avg10: 0, avg60: 0 },
      },
    ],
    to: "2026-01-02T00:01:30.000Z",
  });
  const judgement = judge(caseOf("desktop", "issue-comment"));
  expect(verdictLines(judgement, pressure)).toEqual([
    "Verdict: **pass** (exit 0).",
    "",
    "Node `gke-example-node-a`, pod `legion-rt-example-pod`.",
    "Pressure over the timed presses, 2026-01-02T00:00:30.000Z to 2026-01-02T00:01:30.000Z (stall, its share of that time, avg10 and avg60 at the start and the end):",
    "- node io some: 3000000 µs (5.0%), avg10 0.25 → 7.75, avg60 1 → 5",
    "- node io full: 1200000 µs (2.0%), avg10 0 → 2.5, avg60 0.5 → 2",
    "- node cpu some: 600000 µs (1.0%), avg10 0.5 → 1, avg60 0.75 → 1.5",
    "- node cpu full: 0 µs (0.0%), avg10 0 → 0, avg60 0 → 0",
    "- cgroup io some: 300000 µs (0.5%), avg10 0 → 0.2, avg60 0 → 0.5",
    "- cgroup io full: 0 µs (0.0%), avg10 0 → 0, avg60 0 → 0.1",
    "- cgroup cpu some: 0 µs (0.0%), avg10 0 → 0.5, avg60 0 → 0.25",
  ]);
});

test("a run recorded before its node and pressure were read says so rather than reading no stall", () => {
  const { node: _node, pod: _pod, ...olderHead } = runHead;
  const { pressure: _pressure, ...olderShape } = runShape;
  const pressure = timedPhasePressure(olderHead, olderShape);
  expect(pressure).toEqual({ from: null, node: null, pod: null, spans: null, to: null });
  expect(verdictLines(judge(caseOf("desktop", "issue-comment")), pressure).slice(2)).toEqual([
    "Node not recorded, pod not recorded.",
    "Pressure over the timed presses: not recorded.",
  ]);
});

test("a pressure stall file reads as its some and full lines, and a file with no some line as none", () => {
  expect(
    parsePressure(
      "some avg10=1.50 avg60=0.75 avg300=0.10 total=123456\nfull avg10=0.00 avg60=0.25 avg300=0.05 total=789\n"
    )
  ).toEqual({
    full: { avg10: 0, avg300: 0.05, avg60: 0.25, total: 789 },
    some: { avg10: 1.5, avg300: 0.1, avg60: 0.75, total: 123456 },
  });
  expect(parsePressure("some avg10=0.00 avg60=0.00 avg300=0.00 total=0\n")).toEqual({
    full: null,
    some: { avg10: 0, avg300: 0, avg60: 0, total: 0 },
  });
  expect(parsePressure("")).toBeNull();
});

// --- missing observations and the lower bound -------------------------------------------------

/** A missing observation's mark: a frame estimate in a browser that reports Element Timing, with
 *  the page's record of why no paint ended it, the lower bound `bound` its last hold gives, and
 *  the reader's scroll and resize of the window, and a scroll the page could not tell from its
 *  own, before completion where they are given (ms from the press). */
function missedPaint(
  ms: number,
  bound: { readonly ms: number; readonly kept_view: boolean },
  readerScrollMs?: number,
  readerResizeMs?: number,
  ambiguousScroll?: { readonly at_ms: number; readonly limit: string }
) {
  return {
    ...estimate(ms),
    element_timing: "supported",
    missed_paint: {
      ...(ambiguousScroll === undefined ? {} : { ambiguous_scroll: ambiguousScroll }),
      changes: [],
      checked_ms: ms,
      checks: {},
      commit_ms: 20,
      entries: [],
      incomplete: "target_unpainted",
      layout_changes: 0,
      lower_bound: { hold: bound.kept_view ? "pending_markdown" : "target_unpainted", ...bound },
      ...(readerResizeMs === undefined ? {} : { reader_resize: { at_ms: readerResizeMs } }),
      ...(readerScrollMs === undefined ? {} : { reader_scroll: { at_ms: readerScrollMs } }),
      targets: 1,
      unpainted: ["body"],
    },
  };
}

function sequenceOf(judgement: Judgement, layout: Layout, sequence: Sequence) {
  const found = judgement.sequences.find(
    (entry) => entry.layout === layout && entry.sequence === sequence
  );
  if (found === undefined) throw new Error(`no judged sequence ${layout}/${sequence}`);
  return found;
}

test("missing observations whose lower bound is 200 ms or less stay in their sequence as opens of unknown time, never measured ones", () => {
  const missed = (index: number) =>
    open("desktop", "agent", "first", index, missedPaint(150, { kept_view: true, ms: 150 }));
  const judgement = judge(replace(caseOf("desktop", "agent"), missed(0), missed(1), missed(2)));

  expect(pressOf(judgement, "desktop", "agent", "first", 0)).toMatchObject({
    byLowerBound: false,
    ms: null,
    native: "no element paint",
    outcome: "completed",
  });
  expect(sequenceOf(judgement, "desktop", "first")).toMatchObject({
    counts: { byLowerBound: 0, noElementPaint: 3 },
    gates: { p90: "not decided" },
    n: REQUIRED_PRESSES,
    p90Range: [117, Number.POSITIVE_INFINITY],
  });
  expect(judgement.byLowerBound).toBe(0);
});

test("missing observations whose bound passes 200 ms with no record that a hold kept their part from showing stay of unknown time", () => {
  const missed = (index: number) =>
    open("desktop", "agent", "first", index, missedPaint(320, { kept_view: false, ms: 300 }));
  const judgement = judge(replace(caseOf("desktop", "agent"), missed(0), missed(1), missed(2)));

  expect(pressOf(judgement, "desktop", "agent", "first", 1)).toMatchObject({
    byLowerBound: false,
    ms: null,
  });
  expect(sequenceOf(judgement, "desktop", "first")).toMatchObject({
    counts: { byLowerBound: 0 },
    gates: { p90: "not decided" },
    n: REQUIRED_PRESSES,
    p90Range: [117, Number.POSITIVE_INFINITY],
  });
  expect(judgement.byLowerBound).toBe(0);
});

test("missing observations whose hold kept their part from showing past 200 ms count above the target in the p90 verdict alone, apart from runs over the bound", () => {
  const missed = (index: number) =>
    open("desktop", "agent", "first", index, missedPaint(320, { kept_view: true, ms: 300 }));
  const judgement = judge(
    replace(
      caseOf("desktop", "agent"),
      missed(0),
      missed(1),
      missed(2),
      bound(
        "desktop",
        "agent",
        "repeated",
        5,
        { atBound: noMatchAtBound },
        {
          ...overBound,
          request_pending: true,
          request_route: "/api/v1/agents/{session_id}/messages",
        }
      )
    )
  );

  expect(pressOf(judgement, "desktop", "agent", "first", 0)).toMatchObject({
    byLowerBound: true,
    ms: null,
  });
  // The measured percentiles hold the 17 native times alone.
  expect(sequenceOf(judgement, "desktop", "first")).toMatchObject({
    counts: { byLowerBound: 3, lateContent: 0 },
    gates: { p90: "fail" },
    n: REQUIRED_PRESSES,
    p50: 111,
    p90: 118,
    p90Range: [Number.POSITIVE_INFINITY, Number.POSITIVE_INFINITY],
  });
  expect(sequenceOf(judgement, "desktop", "repeated")).toMatchObject({
    counts: { byLowerBound: 0, lateContent: 1 },
  });
  expect(failed(judgement)).toEqual([
    { gate: "native", kind: "agent", layout: "desktop", sequence: "first" },
    { gate: "p90", kind: "agent", layout: "desktop", sequence: "first" },
  ]);
  expect(judgement.failures[0]?.detail).toBe(
    "first-0 (no element paint), first-1 (no element paint), first-2 (no element paint)"
  );
  expect(judgement.byLowerBound).toBe(3);
});

test("a lab record whose missing observation carries the reader's scroll fails the scroll gate, its open still counted with unknown time", () => {
  const scrolled = open(
    "phone",
    "agent",
    "repeated",
    6,
    missedPaint(260, { kept_view: false, ms: 240 }, 90)
  );
  const judgement = judge(replace(caseOf("phone", "agent"), scrolled));

  expect(pressOf(judgement, "phone", "agent", "repeated", 6)).toMatchObject({
    ms: null,
    readerScroll: { at: 90, beforePaint: false },
  });
  expect(failed(judgement)).toEqual([
    { gate: "native", kind: "agent", layout: "phone", sequence: "repeated" },
    { gate: "scroll", kind: "agent", layout: "phone", sequence: "repeated" },
  ]);
  expect(sequenceOf(judgement, "phone", "repeated")).toMatchObject({
    counts: { readerScroll: 1 },
    n: REQUIRED_PRESSES,
  });
});

test("a lab record whose missing observation carries the reader's resize of the window fails the resize gate, its open still counted with unknown time", () => {
  const resized = open(
    "phone",
    "agent",
    "repeated",
    6,
    missedPaint(260, { kept_view: false, ms: 240 }, undefined, 110)
  );
  const judgement = judge(replace(caseOf("phone", "agent"), resized));

  expect(pressOf(judgement, "phone", "agent", "repeated", 6)).toMatchObject({
    ms: null,
    readerResize: { at: 110, beforePaint: false },
    readerScroll: null,
  });
  expect(failed(judgement)).toEqual([
    { gate: "native", kind: "agent", layout: "phone", sequence: "repeated" },
    { gate: "resize", kind: "agent", layout: "phone", sequence: "repeated" },
  ]);
  expect(sequenceOf(judgement, "phone", "repeated")).toMatchObject({
    counts: { readerResize: 1, readerScroll: 0 },
    gates: { resize: "fail", scroll: "pass" },
    n: REQUIRED_PRESSES,
  });
});

test("a lab record whose missing observation carries a scroll the page could not tell from its own fails the ambiguous gate, its open still counted with unknown time", () => {
  const ambiguous = open(
    "phone",
    "agent",
    "repeated",
    6,
    missedPaint(260, { kept_view: false, ms: 240 }, undefined, undefined, {
      at_ms: 120,
      limit: "mixed_frame",
    })
  );
  const judgement = judge(replace(caseOf("phone", "agent"), ambiguous));

  expect(pressOf(judgement, "phone", "agent", "repeated", 6)).toMatchObject({
    ambiguousScroll: { at: 120, beforePaint: false, limit: "mixed_frame" },
    ms: null,
    readerScroll: null,
  });
  expect(failed(judgement)).toEqual([
    { gate: "native", kind: "agent", layout: "phone", sequence: "repeated" },
    { gate: "ambiguous", kind: "agent", layout: "phone", sequence: "repeated" },
  ]);
  expect(sequenceOf(judgement, "phone", "repeated")).toMatchObject({
    counts: { ambiguousScroll: 1, readerScroll: 0 },
    gates: { ambiguous: "fail", scroll: "pass" },
    n: REQUIRED_PRESSES,
  });
});

// The lab's driver makes no reader's act at all, so any act the page records, even one before
// Chromium painted the element out of view, is one the page did not record as its own.
test.each([
  {
    gate: "scroll",
    field: "reader_scroll",
    act: { at_ms: 90 },
    detail:
      "the reader scrolled 90 ms after the press, before Chromium painted an element in view out of view, which the lab's driver never does",
  },
  {
    gate: "resize",
    field: "reader_resize",
    act: { at_ms: 110 },
    detail:
      "the reader resized the window 110 ms after the press, before Chromium painted an element in view out of view, which the lab's driver never does",
  },
  {
    gate: "ambiguous",
    field: "ambiguous_scroll",
    act: { at_ms: 120, limit: "mixed_frame" },
    detail:
      "a scroll 120 ms after the press, before Chromium painted an element in view out of view, could not be told from the page's own (mixed_frame), and the lab's driver never scrolls",
  },
] as const)(
  "a lab record whose missing observation carries $field made before the out-of-view paint fails the $gate gate, naming the act as made before that paint",
  ({ gate, field, act, detail }) => {
    const mark = missedPaint(260, { kept_view: false, ms: 240 });
    const flagged = open("phone", "agent", "repeated", 6, {
      ...mark,
      missed_paint: { ...mark.missed_paint, [field]: { ...act, before_paint: true } },
    });
    const judgement = judge(replace(caseOf("phone", "agent"), flagged));

    expect(failed(judgement)).toEqual([
      { gate: "native", kind: "agent", layout: "phone", sequence: "repeated" },
      { gate, kind: "agent", layout: "phone", sequence: "repeated" },
    ]);
    expect(judgement.failures[1]?.detail).toBe(`repeated-6 (${detail})`);
    expect(pressOf(judgement, "phone", "agent", "repeated", 6)).toMatchObject({ ms: null });
  }
);

// --- the insertion probe ----------------------------------------------------------------------

/** One element the insertion probe saw: when it was put in (null: before the press, so the probe
 *  saw no insertion of it), the identifier it carries (the probe's own for the press by default)
 *  and each paint of it, in ms from the press, with its frame's paint phase where given. */
interface Probed {
  readonly inserted?: number | null;
  readonly identifier?: string;
  readonly paints?: readonly {
    readonly at: number;
    readonly paintTime?: number;
    readonly identifier?: string;
    readonly shown?: boolean;
  }[];
  /** Out of the view the decision read: painted, perhaps, but not one the end rule reads. */
  readonly offscreen?: boolean;
}

const probePrefix = (layout: Layout, kind: Kind, sequence: Sequence, index: number) =>
  `inbox-open-probe:${layout}/${kind}/${sequence}-${index}:`;

/** A press of a probe run whose page marked a frame estimate `decided` ms after its press, as the
 *  base does, with the insertion probe's record of `elements`, its count of what it tagged, and
 *  what it saw move into view (`moves`, in ms from the press, element `n` the `n`th of
 *  `elements`), which a record made before the probe kept them lacks. */
function probedOpen(
  layout: Layout,
  kind: Kind,
  sequence: Sequence,
  index: number,
  decided: number,
  elements: readonly Probed[],
  tagged: Readonly<Record<string, number>> = { markdown: elements.length },
  moves?: MovesSeen
): Open {
  const inputAt = 1_000 + index * 2_000;
  const prefix = probePrefix(layout, kind, sequence, index);
  const identifierOf = (element: Probed, at: number) => element.identifier ?? `${prefix}${at + 1}`;
  const insertionProbe: InsertionProbeRecord = {
    decision: {
      inView: elements.flatMap((element, at) =>
        element.offscreen === true
          ? []
          : [
              {
                element: at + 1,
                identifier: identifierOf(element, at),
                name: `p: element ${at + 1}`,
              },
            ]
      ),
      moment: inputAt + decided,
    },
    entries: elements.flatMap((element, at) =>
      (element.paints ?? []).map((paint) => ({
        element: at + 1,
        identifier: paint.identifier ?? identifierOf(element, at),
        intersectionRect:
          paint.shown === false ? { height: 0, width: 0 } : { height: 20, width: 600 },
        ...(paint.paintTime === undefined ? {} : { paintTime: inputAt + paint.paintTime }),
        renderTime: inputAt + paint.at,
      }))
    ),
    insertions: elements.flatMap((element, at) =>
      element.inserted === null ? [] : [{ at: inputAt + (element.inserted ?? 10), element: at + 1 }]
    ),
    ...(moves === undefined ? {} : { moves: fromPress(moves, inputAt) }),
    prefix,
    tagged,
  };
  return open(layout, kind, sequence, index, estimate(decided), { insertionProbe });
}

/** `moves`, given in ms from a press made at `inputAt`, on the page clock. */
function fromPress(moves: MovesSeen, inputAt: number): MovesSeen {
  return {
    entered: moves.entered.map(({ at, element }) => ({ at: inputAt + at, element })),
    frameSamples: moves.frameSamples.map((at) => inputAt + at),
  };
}

/** Both sequences of a probe run's case, each press's one element painted at the given end. */
function probedCase(
  layout: Layout,
  kind: Kind,
  ends: Partial<Record<Sequence, readonly number[]>> = {}
): Open[] {
  return SEQUENCES.flatMap((sequence) =>
    (ends[sequence] ?? steady()).map((end, index) =>
      probedOpen(layout, kind, sequence, index, end + 20, [{ paints: [{ at: end }] }])
    )
  );
}

test("a gate-mode probe record gives the base's end through the shared end rule, and the base's frame estimate is not compared", () => {
  const atBound: BoundEvidence = {
    ...noMatchAtBound,
    matches: [{ box: { bottom: 400, height: 200, top: 200 }, hiddenBy: null, visible: true }],
  };
  const overBound = bound("desktop", "issue-comment", "repeated", 3, {
    atBound,
    insertionProbe: {
      decision: null,
      entries: [],
      insertions: [],
      prefix: probePrefix("desktop", "issue-comment", "repeated", 3),
      tagged: { markdown: 2 },
    },
  });
  const judgement = judge(replace(probedCase("desktop", "issue-comment"), overBound), {
    probe: "insertion",
  });

  expect(pressOf(judgement, "desktop", "issue-comment", "first", 4)).toMatchObject({
    markClass: "estimate",
    ms: 104,
    probe: { cause: null, decisionMs: 124, ms: 104, noFigure: false },
  });
  expect(sequenceOf(judgement, "desktop", "first")).toMatchObject({
    gates: { p90: "not gating" },
    p50: 109,
    p90: 117,
  });
  // Over the bound, the press is read from the pane at the bound, as a run without the probe is.
  expect(pressOf(judgement, "desktop", "issue-comment", "repeated", 3)).toMatchObject({
    boundClass: "unknown",
    outcome: "bound",
  });
});

test("another selection's entries never end a probe's open", () => {
  const earlier = probePrefix("desktop", "agent", "repeated", 2);
  const judgement = judge(
    replace(
      probedCase("desktop", "agent"),
      probedOpen(
        "desktop",
        "agent",
        "repeated",
        4,
        200,
        [{ paints: [{ at: 90 }] }, { identifier: `${earlier}7`, paints: [{ at: 120 }] }],
        { markdown: 1 }
      ),
      probedOpen(
        "desktop",
        "agent",
        "repeated",
        6,
        200,
        [
          { identifier: "inbox-open:3:thread-1:«r1»", paints: [{ at: 95 }] },
          { identifier: "inbox-open:4:thread-1:«r2»", paints: [{ at: 110 }] },
        ],
        {}
      )
    ),
    { probe: "insertion" }
  );

  for (const index of [4, 6]) {
    const press = pressOf(judgement, "desktop", "agent", "repeated", index);
    expect(press).toMatchObject({ ms: null, probe: { ms: null, noFigure: false } });
    expect(press.probe?.cause).toContain("other_selection");
  }
});

test("a base missing observation stays of unknown time, its cause saying the base's lower bound is one-sided", () => {
  const unpainted = (index: number) =>
    probedOpen("desktop", "agent", "first", index, 180, [{ paints: [{ at: 90 }] }, {}]);
  const judgement = judge(
    replace(probedCase("desktop", "agent"), unpainted(0), unpainted(1), unpainted(2)),
    { probe: "insertion" }
  );

  const press = pressOf(judgement, "desktop", "agent", "first", 0);
  expect(press).toMatchObject({ byLowerBound: false, ms: null, probe: { noFigure: false } });
  expect(press.probe?.cause).toContain("no_entry");
  expect(press.probe?.cause).toContain("one-sided");
  expect(sequenceOf(judgement, "desktop", "first")).toMatchObject({
    counts: { byLowerBound: 0, noFigure: 0 },
    p90Range: [117, Number.POSITIVE_INFINITY],
  });
  expect(judgement.byLowerBound).toBe(0);
});

test("a base repeated press that finds nothing in view put in for its open gets no figure, whatever the probe tagged elsewhere in the press", () => {
  const earlier = probePrefix("desktop", "retired-decision", "repeated", 1);
  const stale = [
    { identifier: `${earlier}1`, paints: [{ at: 60 }] },
    { identifier: `${earlier}2` },
  ];
  const judgement = judge(
    replace(
      probedCase("desktop", "retired-decision"),
      probedOpen("desktop", "retired-decision", "repeated", 3, 150, stale, {}),
      probedOpen("desktop", "retired-decision", "repeated", 5, 150, stale, { markdown: 2 }),
      // The application's only generation in view, on an element put in before the press.
      probedOpen(
        "desktop",
        "retired-decision",
        "repeated",
        7,
        150,
        [{ identifier: "inbox-open:3:thread-1:«r1»", inserted: null }],
        {}
      )
    ),
    { probe: "insertion" }
  );

  for (const index of [3, 5, 7]) {
    const press = pressOf(judgement, "desktop", "retired-decision", "repeated", index);
    expect(press, `repeated-${index}`).toMatchObject({
      ms: null,
      probe: { ms: null, noFigure: true },
    });
    expect(press.probe?.cause, `repeated-${index}`).toContain("other_selection");
  }
  expect(
    pressOf(judgement, "desktop", "retired-decision", "repeated", 5).probe?.taggedNothing
  ).toBe(false);
  // No figure is no open of unknown time: the percentile holds the 17 others alone. A press in
  // which the probe tagged nothing is counted apart, and decides nothing by that alone.
  expect(sequenceOf(judgement, "desktop", "repeated")).toMatchObject({
    counts: { noFigure: 3, taggedNothing: 2 },
    n: REQUIRED_PRESSES,
    p90Range: [118, 118],
  });
});

test("a probe's press with no demanded element in view at its decision is a missing observation of unknown time that names nothing_in_view, never one with no figure", () => {
  // The probe tagged nothing: the press's visible words are ones the shared list misses.
  const judgement = judge(
    replace(
      probedCase("desktop", "agent"),
      probedOpen("desktop", "agent", "repeated", 6, 180, [], {})
    ),
    { probe: "insertion" }
  );

  const press = pressOf(judgement, "desktop", "agent", "repeated", 6);
  expect(press).toMatchObject({
    byLowerBound: false,
    ms: null,
    probe: { ms: null, noFigure: false, taggedNothing: true },
  });
  expect(press.probe?.cause).toContain("nothing_in_view");
  expect(sequenceOf(judgement, "desktop", "repeated")).toMatchObject({
    counts: { noFigure: 0, taggedNothing: 1 },
    n: REQUIRED_PRESSES,
    p90Range: [117, 118],
  });
});

test("a first press with nothing in view put in for its open stays among its sequence's opens of unknown time", () => {
  const judgement = judge(
    replace(
      probedCase("desktop", "agent"),
      probedOpen("desktop", "agent", "first", 0, 180, []),
      probedOpen("desktop", "agent", "first", 1, 180, [
        { offscreen: true, paints: [{ at: 90, shown: false }] },
      ]),
      // The application's only generation in view, on an element put in before the press.
      probedOpen(
        "desktop",
        "agent",
        "first",
        2,
        180,
        [{ identifier: "inbox-open:3:thread-1:«r1»", inserted: null }],
        {}
      )
    ),
    { probe: "insertion" }
  );

  for (const index of [0, 1, 2]) {
    expect(pressOf(judgement, "desktop", "agent", "first", index), `first-${index}`).toMatchObject({
      ms: null,
      probe: { ms: null, noFigure: false },
    });
  }
  expect(pressOf(judgement, "desktop", "agent", "first", 1).probe?.cause).toContain(
    "nothing_in_view"
  );
  expect(pressOf(judgement, "desktop", "agent", "first", 2).probe?.cause).toContain(
    "other_selection"
  );
  expect(sequenceOf(judgement, "desktop", "first")).toMatchObject({
    counts: { noFigure: 0 },
    n: REQUIRED_PRESSES,
    p90Range: [117, Number.POSITIVE_INFINITY],
  });
});

test("a candidate's missing observation whose page saw no demanded element in view names nothing_in_view and keeps unknown time", () => {
  const missed = missedPaint(260, { kept_view: false, ms: 240 });
  const judgement = judge(
    replace(
      caseOf("desktop", "agent"),
      open("desktop", "agent", "first", 2, {
        ...missed,
        missed_paint: { ...missed.missed_paint, incomplete: "nothing_in_view" },
      })
    )
  );

  expect(pressOf(judgement, "desktop", "agent", "first", 2)).toMatchObject({
    missedCheck: "nothing_in_view",
    ms: null,
    native: "no element paint",
  });
  expect(sequenceOf(judgement, "desktop", "first").n).toBe(REQUIRED_PRESSES);
});

test("an early in-view paint followed by completion offscreen ends the probe's open at that paint, and a slice attached in view after it moves the end to the slice's paint", () => {
  const offscreen = probedOpen("desktop", "agent", "first", 4, 400, [
    { inserted: 20, paints: [{ at: 120 }] },
    { inserted: 300, offscreen: true, paints: [{ at: 380, shown: false }] },
    { inserted: 350, offscreen: true },
  ]);
  const inView = probedOpen("desktop", "agent", "first", 5, 400, [
    { inserted: 20, paints: [{ at: 120 }] },
    { inserted: 200, paints: [{ at: 230 }] },
    { inserted: 300, offscreen: true, paints: [{ at: 380, shown: false }] },
  ]);
  const judgement = judge(replace(probedCase("desktop", "agent"), offscreen, inView), {
    probe: "insertion",
  });

  expect(pressOf(judgement, "desktop", "agent", "first", 4).ms).toBe(120);
  expect(pressOf(judgement, "desktop", "agent", "first", 5).ms).toBe(230);
});

test("a completed result found before its final paint ends the probe's open at that paint, never at the decision or at a paint from before an insertion", () => {
  const late = probedOpen("desktop", "agent", "repeated", 7, 150, [
    { inserted: 20, paints: [{ at: 110 }] },
    { inserted: 140, paints: [{ at: 100 }, { at: 180 }] },
  ]);
  const judgement = judge(replace(probedCase("desktop", "agent"), late), { probe: "insertion" });

  expect(pressOf(judgement, "desktop", "agent", "repeated", 7)).toMatchObject({
    ms: 180,
    probe: { decisionMs: 150, ms: 180 },
  });
});

test("on the candidate the probe's end counts the application's own tags beside the probe's, so it is never empty", () => {
  const owned = (part: string) => `inbox-open:5:thread-1:${part}`;
  const judgement = judge(
    replace(
      probedCase("desktop", "agent"),
      probedOpen(
        "desktop",
        "agent",
        "first",
        2,
        200,
        [{ identifier: owned("«r1»"), paints: [{ at: 140 }] }, { paints: [{ at: 160 }] }],
        { byline: 1 }
      ),
      probedOpen(
        "desktop",
        "agent",
        "first",
        3,
        200,
        [
          { identifier: owned("«r1»"), paints: [{ at: 140 }] },
          { identifier: owned("«r2»"), paints: [{ at: 150 }] },
        ],
        {}
      )
    ),
    { probe: "insertion" }
  );

  expect(pressOf(judgement, "desktop", "agent", "first", 2).ms).toBe(160);
  expect(pressOf(judgement, "desktop", "agent", "first", 3).ms).toBe(150);
});

test("the eligibility control's probe ends beside the candidate gates' application ends name each cell whose 90th percentiles differ by more than 5 ms, and compare no cell with fewer presses", () => {
  const control = judge(
    [
      ...probedCase("desktop", "agent", {
        first: steady().map((ms) => ms + 6),
        repeated: steady().map((ms) => ms + 4),
      }),
      ...probedCase("phone", "agent", { first: steady(REQUIRED_PRESSES - 1) }),
    ],
    { probe: "insertion" }
  );
  const candidate = judge([...caseOf("desktop", "agent"), ...caseOf("phone", "agent")]);
  const cells = likeForLike(control, candidate);

  expect(
    cells.map(({ application, differs, layout, probe, sequence }) => [
      layout,
      sequence,
      probe.n,
      probe.p50,
      probe.p90,
      application.n,
      application.p50,
      application.p90,
      differs,
    ])
  ).toEqual([
    ["desktop", "first", 20, 115, 123, 20, 109, 117, true],
    ["desktop", "repeated", 20, 113, 121, 20, 109, 117, false],
    ["phone", "first", 19, 109, 117, 20, 109, 117, null],
    ["phone", "repeated", 20, 109, 117, 20, 109, 117, false],
  ]);
  const lines = likeForLikeLines(cells);
  expect(lines).toContain(
    "Base-against-candidate figures not like for like in 1 of 3 cells compared."
  );
  expect(lines.filter((line) => line.startsWith("| desktop | agent | first |"))).toEqual([
    "| desktop | agent | first | 20 | 115 | 123 | 20 | 109 | 117 | base-against-candidate figures not like for like |",
  ]);
  expect(lines.filter((line) => line.startsWith("| phone | agent | first |"))).toEqual([
    "| phone | agent | first | 19 | 109 | 117 | 20 | 109 | 117 | not compared: 19 presses of 20 |",
  ]);
});

test("on the base, every press of a retired decision gets no figure, named for the room the base refuses, enters no percentile and keeps the bound class its evidence gives; on the candidate the same presses are late content", () => {
  const atBound: BoundEvidence = {
    ...noMatchAtBound,
    paneText: "PRESS-1 Snooze Skip to the answer",
  };
  const nothingDrawn = (sequence: Sequence, index: number) =>
    bound("desktop", "retired-decision", sequence, index, {
      atBound,
      insertionProbe: {
        decision: { inView: [], moment: 1_000 + index * 2_000 + BOUND_MS },
        entries: [],
        insertions: [],
        prefix: probePrefix("desktop", "retired-decision", sequence, index),
        tagged: {},
      },
    });
  const opens = SEQUENCES.flatMap((sequence) =>
    steady().map((_, index) =>
      // The kind decides, not what one press shows: a press whose probe found an end has no
      // figure either.
      sequence === "first" && index === 0
        ? probedOpen("desktop", "retired-decision", sequence, index, 120, [
            { paints: [{ at: 100 }] },
          ])
        : nothingDrawn(sequence, index)
    )
  );
  const base = judge(opens, { probe: "insertion", side: "base" });

  for (const press of base.presses) {
    expect(press).toMatchObject({ byLowerBound: false, ms: null });
    expect(press.probe).toMatchObject({ ms: null, noFigure: true });
    expect(press.probe?.cause).toContain("its room is refused and it mounts no result");
  }
  // The press the base marked by a frame estimate never reached the bound; every other one did,
  // with nothing of the result in view there.
  expect(base.presses.map(({ boundClass }) => boundClass)).toEqual([
    null,
    ...Array(2 * REQUIRED_PRESSES - 1).fill("late content"),
  ]);
  for (const sequence of SEQUENCES) {
    const judged = sequenceOf(base, "desktop", sequence);
    expect(judged).toMatchObject({
      counts: {
        byLowerBound: 0,
        lateContent: sequence === "first" ? REQUIRED_PRESSES - 1 : REQUIRED_PRESSES,
        noFigure: REQUIRED_PRESSES,
        unknownBound: 0,
      },
      gates: { bound: "pass", p90: "not gating" },
      n: REQUIRED_PRESSES,
      p90: null,
      p90Range: null,
    });
    expect(judged.p90Note).toContain("the base cannot complete this kind");
  }
  // The one press the base marked by a frame estimate fails the native gate, as every base
  // estimate does; nothing of the kind's timing fails.
  expect(failed(base)).toEqual([
    { gate: "native", kind: "retired-decision", layout: "desktop", sequence: "first" },
  ]);

  // The candidate draws the retired decision, so the same presses over the bound are the late
  // content they are.
  const candidate = judge(opens, { probe: "insertion", side: "candidate" });
  expect(pressOf(candidate, "desktop", "retired-decision", "first", 3)).toMatchObject({
    boundClass: "late content",
    ms: Number.POSITIVE_INFINITY,
    probe: { noFigure: false },
  });
  expect(sequenceOf(candidate, "desktop", "first").counts).toMatchObject({
    lateContent: REQUIRED_PRESSES - 1,
    noFigure: 0,
  });
  // A run with no recorded side is the candidate's.
  expect(sequenceOf(judge(opens, { probe: "insertion" }), "desktop", "first").counts.noFigure).toBe(
    0
  );
});

test("on the base, a retired decision's press has no figure in a run without the probe too and enters no percentile, while its run over the bound keeps its class, so one with its result in view is unexplained", () => {
  const opens = SEQUENCES.flatMap((sequence) =>
    steady().map((_, index) =>
      bound("desktop", "retired-decision", sequence, index, { atBound: noMatchAtBound })
    )
  );
  const base = judge(opens, { side: "base" });

  for (const press of base.presses) {
    expect(press).toMatchObject({
      boundClass: "late content",
      byLowerBound: false,
      ms: null,
      probe: null,
    });
    expect(press.noFigure).toContain("its room is refused and it mounts no result");
  }
  for (const sequence of SEQUENCES) {
    const judged = sequenceOf(base, "desktop", sequence);
    expect(judged).toMatchObject({
      counts: { lateContent: REQUIRED_PRESSES, noFigure: REQUIRED_PRESSES, unknownBound: 0 },
      gates: { bound: "pass", p90: "not gating" },
      p90Range: null,
    });
    expect(judged.p90Note).toContain("the base cannot complete this kind");
  }
  expect(base.failures).toEqual([]);
  expect(base.exitCode).toBe(0);

  const inView = judge(
    replace(
      opens,
      bound("desktop", "retired-decision", "repeated", 7, {
        atBound: {
          ...noMatchAtBound,
          matches: [{ box: { bottom: 400, height: 200, top: 200 }, hiddenBy: null, visible: true }],
        },
      })
    ),
    { side: "base" }
  );
  expect(pressOf(inView, "desktop", "retired-decision", "repeated", 7)).toMatchObject({
    boundClass: "unknown",
    ms: null,
  });
  expect(failed(inView)).toEqual([
    { gate: "bound", kind: "retired-decision", layout: "desktop", sequence: "repeated" },
  ]);

  // The candidate's presses over the bound stay late content.
  const candidate = judge(opens, { side: "candidate" });
  expect(candidate.presses.every((press) => press.noFigure === null)).toBe(true);
  expect(sequenceOf(candidate, "desktop", "first").counts.lateContent).toBe(REQUIRED_PRESSES);
});

test("on the base, a decision whose block stands in the scroller at the bound while its card is below names the base's placement, the view left at another decision's card, and is late content", () => {
  const scroller = { bottom: 876, height: 657, top: 219 };
  const leftAtAnother: BoundEvidence = {
    cardInView: "other-decision",
    matches: [
      // The block: its header and question reach into the scroller's view.
      { box: { bottom: 1415, height: 615, top: 800 }, card: false, hiddenBy: null, visible: true },
      // Its card, below the scroller.
      { box: { bottom: 1415, height: 358, top: 1057 }, card: true, hiddenBy: null, visible: false },
    ],
    paneText: "Part 7 Which reading ships first?",
    scroller,
    scrollTop: 1816,
  };
  const pressed = (atBound: BoundEvidence) =>
    replace(
      probedCase("desktop", "decision"),
      bound("desktop", "decision", "first", 3, {
        atBound,
        insertionProbe: {
          decision: null,
          entries: [],
          insertions: [],
          prefix: probePrefix("desktop", "decision", "first", 3),
          tagged: {},
        },
      })
    );
  const base = judge(pressed(leftAtAnother), { probe: "insertion", side: "base" });

  const press = pressOf(base, "desktop", "decision", "first", 3);
  expect(press).toMatchObject({ boundClass: "late content", ms: Number.POSITIVE_INFINITY });
  expect(press.boundCause).toContain("another decision's card (other-decision)");
  expect(sequenceOf(base, "desktop", "first")).toMatchObject({
    counts: { lateContent: 1, unknownBound: 0 },
    gates: { bound: "pass" },
  });

  // The candidate marks the placed block itself, so its block in view at the bound is its result
  // shown, which no placement explains.
  const candidate = judge(pressed(leftAtAnother), { probe: "insertion", side: "candidate" });
  expect(pressOf(candidate, "desktop", "decision", "first", 3)).toMatchObject({
    boundCause: null,
    boundClass: "unknown",
  });
  expect(sequenceOf(candidate, "desktop", "first").gates.bound).toBe("fail");

  // Without another decision's card in view, or in a record that kept no card evidence, nothing
  // names the cause.
  for (const atBound of [
    { ...leftAtAnother, cardInView: null },
    {
      ...leftAtAnother,
      cardInView: undefined,
      matches: leftAtAnother.matches.map(({ box, hiddenBy, visible }) => ({
        box,
        hiddenBy,
        visible,
      })),
    },
  ]) {
    expect(
      pressOf(
        judge(pressed(atBound), { probe: "insertion", side: "base" }),
        "desktop",
        "decision",
        "first",
        3
      )
    ).toMatchObject({ boundCause: null, boundClass: "unknown" });
  }
});

// --- the layout-move credit -----------------------------------------------------------------------

/** A press's one element in view, painted out of view 58 ms after the press, then moved into view
 *  by the page's layout in the frame sampled at 90 ms, its entering record at 93 ms; in that frame
 *  another element, outside the view the decision read, painted at 92 ms and was presented at
 *  95 ms. */
const movedElements: readonly Probed[] = [
  { paints: [{ at: 60, paintTime: 58, shown: false }] },
  { offscreen: true, paints: [{ at: 95, paintTime: 92 }] },
];
const movedSeen: MovesSeen = { entered: [{ at: 93, element: 1 }], frameSamples: [75, 90] };

test("on the base, a probe record stored before the probe kept moves reads as unknown where the layout-move credit would be needed, never as a pass, and the same record with them ends at the frame that moved the element", () => {
  const judged = (moves?: MovesSeen) =>
    judge(
      replace(
        probedCase("desktop", "agent"),
        probedOpen("desktop", "agent", "first", 0, 120, movedElements, { markdown: 2 }, moves)
      ),
      { probe: "insertion", side: "base" }
    );
  const stored = judged();
  const press = pressOf(stored, "desktop", "agent", "first", 0);
  expect(press).toMatchObject({ ms: null, probe: { ms: null, noFigure: false } });
  expect(press.probe?.cause).toContain("painted_out_of_view");
  expect(sequenceOf(stored, "desktop", "first").p90Range).toEqual([117, 118]);
  expect(pressOf(judged(movedSeen), "desktop", "agent", "first", 0)).toMatchObject({
    ms: 95,
    probe: { cause: null, ms: 95 },
  });
});

const creditPrefix = "inbox-open:1:issue-comment-row:";
const movedCredit = { entered_ms: 93.5, id: "body:root", paint_id: "turn:2", render_ms: 99.5 };

/** The read-only record of a press made at `inputAt` that bears out `movedCredit`: the credited
 *  element, put in at 10 ms, painted out of view at 50 ms and entering view at 93.5 ms, in the frame
 *  sampled at 91 ms, in which `turn:2` painted at 92 ms and was presented at 99.5 ms; `changes`
 *  replaces what a row changes. */
function movesOf(
  inputAt: number,
  changes: { readonly paintedAt?: number; readonly record?: Partial<LayoutMoveRecord> } = {}
): LayoutMoveRecord {
  return {
    entered: [{ at: inputAt + 93.5, element: 1 }],
    entries: [
      {
        element: 1,
        identifier: `${creditPrefix}body:root`,
        intersectionRect: { height: 0, width: 0 },
        paintTime: inputAt + 50,
        renderTime: inputAt + 55,
      },
      {
        element: 2,
        identifier: `${creditPrefix}turn:2`,
        intersectionRect: { height: 20, width: 600 },
        paintTime: inputAt + (changes.paintedAt ?? 92),
        renderTime: inputAt + 99.5,
      },
    ],
    frameSamples: [inputAt + 75, inputAt + 91],
    insertions: [{ at: inputAt + 10, element: 1 }],
    ...changes.record,
  };
}

/** A first press of the issue comment whose native mark, `duration` ms after it, credits
 *  `credit`, with the read-only record `moves` gives for its input's time; none where it gives
 *  none. */
function creditedOpen(
  index: number,
  moves: (inputAt: number) => LayoutMoveRecord | undefined,
  credit: typeof movedCredit = movedCredit,
  duration = 99.5
): Open {
  const record = moves(1_000 + index * 2_000);
  return open(
    "desktop",
    "issue-comment",
    "first",
    index,
    { ...native(duration), moved_into_view: [credit] },
    record === undefined ? {} : { layoutMoves: record }
  );
}

test("a gating run's credited end that its press's read-only record bears out keeps its native time", () => {
  const judgement = judge(
    replace(
      caseOf("desktop", "issue-comment"),
      creditedOpen(4, (inputAt) => movesOf(inputAt))
    )
  );
  expect(pressOf(judgement, "desktop", "issue-comment", "first", 4)).toMatchObject({
    credit: { verdict: "borne out", why: null },
    markClass: "native",
    ms: 99.5,
  });
  expect(failed(judgement)).toEqual([]);
});

test("a gating run's credited end whose press's record keeps no moves, as one stored before the recorder kept them, has unknown time, never a pass", () => {
  const judgement = judge(
    replace(
      caseOf("desktop", "issue-comment"),
      ...[4, 5, 6].map((index) => creditedOpen(index, () => undefined))
    )
  );
  expect(pressOf(judgement, "desktop", "issue-comment", "first", 4)).toMatchObject({
    credit: { verdict: "unchecked" },
    markClass: "native",
    ms: null,
  });
  expect(failed(judgement)).toEqual([]);
  expect(sequenceOf(judgement, "desktop", "first")).toMatchObject({
    gates: { p90: "not decided" },
    p90Range: [117, Number.POSITIVE_INFINITY],
  });
});

test("a gating run's credited end that only an entering record the record set aside for a layout change bears out has unknown time, and fails nothing", () => {
  const judgement = judge(
    replace(
      caseOf("desktop", "issue-comment"),
      creditedOpen(4, (inputAt) =>
        movesOf(inputAt, {
          record: { entered: [], unsettled: [{ at: inputAt + 93.5, element: 1 }] },
        })
      )
    )
  );
  expect(pressOf(judgement, "desktop", "issue-comment", "first", 4)).toMatchObject({
    credit: { verdict: "unchecked" },
    ms: null,
  });
  expect(failed(judgement)).toEqual([]);
});

test.each([
  [
    "its frame's entry was painted before the frame's sample",
    (inputAt: number) => movesOf(inputAt, { paintedAt: 90 }),
    movedCredit,
    99.5,
    "no entry of turn:2 was painted in the frame that moved it",
  ],
  [
    "the mark puts its entering elsewhere",
    (inputAt: number) => movesOf(inputAt),
    { ...movedCredit, entered_ms: 80 },
    99.5,
    "its entering record stands elsewhere than 80 ms after the press",
  ],
  [
    "the element was put in again after it was painted out of view",
    (inputAt: number) =>
      movesOf(inputAt, {
        record: {
          insertions: [
            { at: inputAt + 10, element: 1 },
            { at: inputAt + 70, element: 1 },
          ],
        },
      }),
    movedCredit,
    99.5,
    "the record holds no paint of it out of view after its latest insertion before the mark and before it entered view",
  ],
  [
    "the element was put in again after its entering record and before the mark",
    (inputAt: number) =>
      movesOf(inputAt, {
        record: {
          insertions: [
            { at: inputAt + 10, element: 1 },
            { at: inputAt + 96, element: 1 },
          ],
        },
      }),
    movedCredit,
    99.5,
    "the record holds no paint of it out of view after its latest insertion before the mark and before it entered view",
  ],
  [
    "the record saw it enter no view",
    (inputAt: number) => movesOf(inputAt, { record: { entered: [] } }),
    movedCredit,
    99.5,
    "the record holds no entering record of it",
  ],
  [
    "the press its times give stands before the press's input",
    (inputAt: number) => movesOf(inputAt),
    { ...movedCredit, entered_ms: 99, render_ms: 105 },
    106,
    "the press its times give stands before the press's input",
  ],
  [
    "the open ends before the frame it credits",
    (inputAt: number) => movesOf(inputAt),
    { ...movedCredit, render_ms: 120 },
    99.5,
    "the open ended 99.5 ms after the press, before the frame it credits at 120 ms",
  ],
  [
    "the mark puts the frame's presentation at the press",
    (inputAt: number) => movesOf(inputAt),
    { ...movedCredit, render_ms: 0 },
    99.5,
    "the mark puts its entering or its frame's presentation at or before the press",
  ],
] as const)(
  "a gating run's credited end fails native where %s, its time unknown",
  (_, moves, credit, duration, why) => {
    const judgement = judge(
      replace(caseOf("desktop", "issue-comment"), creditedOpen(4, moves, credit, duration))
    );
    expect(pressOf(judgement, "desktop", "issue-comment", "first", 4)).toMatchObject({
      credit: { verdict: "not borne out" },
      ms: null,
    });
    expect(failed(judgement)).toEqual([
      { gate: "native", kind: "issue-comment", layout: "desktop", sequence: "first" },
    ]);
    expect(judgement.failures[0]?.detail).toBe(
      `first-4 (credited end not borne out by the press's record: body:root: ${why})`
    );
  }
);
