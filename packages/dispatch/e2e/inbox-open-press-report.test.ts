import { expect, test } from "bun:test";
import {
  type Judgement,
  judgeRun,
  prePressLines,
  type RunInput,
} from "./acceptance/inbox-open-press-report";
import {
  type AskReplySeen,
  type Layout,
  type MarkEndEntry,
  type Mode,
  type PressKind,
  type PressRecord,
  type PressSeed,
  type ProbeSetting,
  REQUIRED_PRESSES,
  type RecordedSeed,
  type ResourceEntry,
  type RumActionEvent,
  SEQUENCES,
  type SeedSize,
  type Sequence,
  type SizingFigure,
  type SizingUnit,
  type ThreadView,
} from "./inbox-open-press-record";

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

const askReplies: readonly AskReplySeen[] = Array.from({ length: 335 }, (_, index) => ({
  created_at: `2026-01-02T00:0${Math.floor(index / 60)}:${String(index % 60).padStart(2, "0")}.25Z`,
  id: `ask-reply-${index + 1}`,
  words: `Reply ${index + 1} of the long thread: it stays where the reader left it.`,
}));
const askThreads: RecordedSeed["askThreads"] = {
  [rows["answered-ask"].row]: askReplies.map(({ id }) => id),
};
const texts: RecordedSeed["texts"] = Object.fromEntries([
  ...Object.values(members)
    .flat()
    .map((id) => [id, [`Words of ${id}`]]),
  ...askReplies.map(({ id, words }) => [id, [words]]),
]);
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

const steady = (count = REQUIRED_PRESSES) =>
  Array.from({ length: count }, (_, index) => 100 + index);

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
    shape?: Partial<RunInput["seed"]>;
    mode?: Mode;
    probe?: ProbeSetting;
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

const ownerList = "http://press.example.test/api/v1/issues/PRESS-1/comments";

function accessLine(fields: Record<string, string | number>): string {
  return `time=${fields.time} level=INFO msg="dispatch: request" method=GET ${Object.entries(fields)
    .filter(([name]) => name !== "time")
    .map(([name, value]) => `${name}=${value}`)
    .join(" ")}`;
}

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
