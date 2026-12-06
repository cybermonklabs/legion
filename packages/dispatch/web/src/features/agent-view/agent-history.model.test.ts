import { expect, test } from "bun:test";
import {
  AGENT_STREAM_TRANSCRIPT_SEQ,
  type AgentStreamFrame,
  type AgentStreamReplay,
  type AgentStreamReplayNeededFrame,
} from "@legion/contracts";

import * as reducer from "./agent-history";
import { applyFrame, EMPTY_CONVERSATION } from "./conversation";

const {
  acceptHistoryPage,
  acceptHistoryReplay,
  anchorPendingGap,
  beginHistoryPage,
  EMPTY_HISTORY,
  finishHistoryProbe,
  pauseHistory,
  rejectHistoryPage,
} = reducer;

type HistoryPageRead = reducer.HistoryPageRead;
type Transcript = Parameters<typeof acceptHistoryReplay>[0];
type Turn = Extract<AgentStreamFrame, { kind: "message" }>;
type ToolResult = Extract<AgentStreamFrame, { kind: "tool-result" }>;
type JournalRecord = Turn | ToolResult;

// One chain of append-only records, two host types, and at most eight events after mounting.
// A host writes its journal a group at a time. The turns journal is six turns, one per group.
// The records journal adds a batch of tool results and a steered message that the host sorts
// before the results and the publisher sends live after them, as Oh My Pi does.
// A replay can fit the ring or only its newest record. Each host has a fixed page size, in records.
// An outage event includes 0–2 offline writes before the next (separate) connection; a cut is a
// write whose link drops before the group's last live frame.
// A restarted history-capable host keeps records without publishing them until a watch arms it.
// Reads settle in one event; auto and manual reads race for the same slot as in the hook.
const MAX_TURNS = 6;
const MAX_EVENTS = 8;
const MAX_RECORD_EVENTS = 8;
const MAX_WALK_EVENTS = 30;
function turnFrame(id: string, at: number): Turn {
  return {
    kind: "message",
    message: { at, id, parts: [{ text: id, type: "text" }], role: "user", streaming: false },
    seq: AGENT_STREAM_TRANSCRIPT_SEQ,
    v: 1,
  };
}

function assistantTurn(id: string, at: number, calls: readonly string[] = []): Turn {
  const turn = turnFrame(id, at);
  return {
    ...turn,
    message: {
      ...turn.message,
      parts:
        calls.length === 0
          ? turn.message.parts
          : calls.map((toolCallId) => ({
              argsText: "{}",
              toolCallId,
              toolName: "read",
              type: "tool-call",
            })),
      role: "assistant",
    },
  };
}

function toolResult(toolCallId: string, at: number): ToolResult {
  return {
    kind: "tool-result",
    result: { at, isError: false, output: `output ${toolCallId}`, toolCallId, toolName: "read" },
    seq: AGENT_STREAM_TRANSCRIPT_SEQ,
    v: 1,
  };
}

const bit = (at: number) => 1 << (at - 1);
const has = (mask: number, at: number) => (mask & bit(at)) !== 0;
// Processes number frames in disjoint ranges; the attachment itself takes the first number.
const sequence = (records: number, epoch: number, rank: number) => epoch * (records + 1) + rank;

const replayState = [
  { kind: "turn", running: true, seq: 21_001, stoppable: true, turnId: "running", v: 1 },
  {
    kind: "settings",
    model: "model/one",
    models: ["model/one"],
    reported: true,
    seq: 21_002,
    thinking: null,
    v: 1,
  },
  { contextWindow: 100, kind: "context", seq: 21_003, tokens: 20, v: 1 },
  { commands: [{ name: "compact", source: "builtin" }], kind: "commands", seq: 21_004, v: 1 },
] as const satisfies readonly AgentStreamFrame[];

interface Journal {
  readonly name: "turns" | "records";
  /** Host order, as a page or a restored ring reads the records from the session's transcript. */
  readonly transcript: readonly JournalRecord[];
  /** Each publisher epoch's live copies, numbered in the order the publisher sends them. */
  readonly stream: readonly (readonly JournalRecord[])[];
  /** The record count after each group; a write appends one whole group. */
  readonly ends: readonly number[];
  /** Each group's record indices in the order its live frames are published. */
  readonly published: readonly (readonly number[])[];
  /** The 1-based position of each turn, by id. */
  readonly positions: ReadonlyMap<string, number>;
  /** The index of the turn that called each result, by the result's index. */
  readonly callers: ReadonlyMap<number, number>;
  /** Bit i: record i is a turn. */
  readonly turnMask: number;
  /** Frames a replay carries after its records; they hold no journal position. */
  readonly state: readonly AgentStreamFrame[];
}

/** Each group lists its records in host order and, in `live`, its publication order. */
function buildJournal(
  name: Journal["name"],
  groups: readonly {
    readonly records: readonly JournalRecord[];
    readonly live: readonly number[];
  }[],
  state: readonly AgentStreamFrame[]
): Journal {
  const records = groups.flatMap((group) => group.records);
  const ends: number[] = [];
  const published: number[][] = [];
  const rank: number[] = [];
  for (const group of groups) {
    const start = ends.at(-1) ?? 0;
    const order = group.live.map((index) => start + index);
    for (const [offset, index] of order.entries()) rank[index] = start + offset + 1;
    published.push(order);
    ends.push(start + group.records.length);
  }
  const positions = new Map<string, number>();
  const calls = new Map<string, number>();
  const callers = new Map<number, number>();
  let turnMask = 0;
  for (const [index, frame] of records.entries()) {
    if (frame.kind === "tool-result") {
      const caller = calls.get(frame.result.toolCallId);
      if (caller !== undefined) callers.set(index, caller);
      continue;
    }
    positions.set(frame.message.id, index + 1);
    turnMask |= bit(index + 1);
    for (const part of frame.message.parts) {
      if (part.type === "tool-call") calls.set(part.toolCallId, index);
    }
  }
  return {
    callers,
    ends,
    name,
    positions,
    published,
    state,
    // Epoch 1 is the initial publisher. Every event in a walk can restart it.
    stream: Array.from({ length: MAX_WALK_EVENTS + 2 }, (_, epoch) =>
      records.map((frame, index) => ({
        ...frame,
        seq: sequence(records.length, epoch, rank[index]),
      }))
    ),
    transcript: records.map((frame) => ({ ...frame, seq: AGENT_STREAM_TRANSCRIPT_SEQ })),
    turnMask,
  };
}

const turnsJournal = buildJournal(
  "turns",
  Array.from({ length: MAX_TURNS }, (_, index) => ({
    live: [0],
    records: [turnFrame(`t${index + 1}`, index + 1)],
  })),
  []
);
// Oh My Pi stamps a steered message when it is queued and sends it after the tool batch: the host
// sorts s1 before r1 and r2, and the live stream publishes it after them.
const recordsJournal = buildJournal(
  "records",
  [
    { live: [0], records: [turnFrame("t1", 1_000)] },
    { live: [0], records: [assistantTurn("t2", 2_000, ["r1", "r2"])] },
    {
      live: [1, 2, 0],
      records: [turnFrame("s1", 2_005), toolResult("r1", 2_011), toolResult("r2", 2_012)],
    },
    { live: [0], records: [assistantTurn("t3", 3_000)] },
  ],
  replayState
);
const journals = { records: recordsJournal, turns: turnsJournal } as const;

interface Host {
  readonly journal: Journal;
  readonly pageable: boolean;
  readonly pageSize: number;
  readonly count: number;
  readonly epoch: number;
  readonly ringStart: number;
  readonly watched: boolean;
  readonly unwatchedThrough?: number;
}

/** The index of the next group the host writes; the journal's group count once it wrote all. */
const nextGroup = ({ count, journal }: Host) => journal.ends.indexOf(count) + 1;

function append(host: Host, groups: number): Host {
  if (groups === 0) return host;
  const end = host.journal.ends[nextGroup(host) + groups - 1];
  return host.watched
    ? { ...host, count: end }
    : {
        ...host,
        count: end,
        unwatchedThrough: sequence(host.journal.transcript.length, host.epoch, end),
      };
}

function armingNotice(host: Host): AgentStreamReplayNeededFrame | undefined {
  if (host.watched || host.unwatchedThrough === undefined) return;
  return { kind: "replay-needed", seq: host.unwatchedThrough, v: 1 };
}

// Only the host translates these tokens. A tail cursor has no fixed position; a restart
// invalidates both kinds. The reducer gets the token and frames, not the ordinal boundary.
const cursor = (host: Host, end: number | "tail") => `${host.epoch}:${end}`;
function page(host: Host, before: string, transient: boolean) {
  const [epoch, upper] = before.split(":");
  if (Number(epoch) !== host.epoch) return { kind: "expired" } as const;
  if (transient) return { kind: "transient" } as const;
  const end = upper === "tail" ? host.count : Number(upper);
  const start = Math.max(0, end - host.pageSize);
  const ring = host.journal.stream[host.epoch];
  const fromRing = Math.max(start, host.ringStart);
  const frames =
    fromRing === start
      ? ring.slice(start, end)
      : host.journal.transcript.slice(start, Math.min(end, fromRing));
  if (fromRing > start && fromRing < end) frames.push(...ring.slice(fromRing, end));
  return {
    earlier: start === 0 ? undefined : cursor(host, start),
    end,
    frames,
    kind: "page",
    start,
    upperEdge: upper === "tail" ? undefined : end + 1,
  } as const;
}

type Link = "down" | "waiting" | "live";
interface Mount {
  readonly actual: Transcript;
  readonly replays: number;
  readonly link: Link;
  /** Bit i: the view received record i. */
  readonly delivered: number;
  /** Bit 1 proves the start; each later bit proves that record i follows record i-1. */
  readonly proof: number;
  readonly expired: readonly string[];
  readonly handledUnwatchedThrough: number;
}
interface State {
  readonly host: Host;
  readonly mount: Mount | undefined;
}
const freshMount: Mount = {
  actual: { conversation: EMPTY_CONVERSATION, history: EMPTY_HISTORY },
  delivered: 0,
  expired: [],
  handledUnwatchedThrough: 0,
  link: "down",
  proof: 0,
  replays: 0,
};

type PageControl = { disabled: boolean; error: boolean; read: HistoryPageRead };
interface Controls {
  readonly gaps: readonly (
    | { id: string; kind: "unavailable" | "waiting" }
    | ({ id: string; kind: "gap" } & PageControl)
  )[];
  readonly top:
    | ({ kind: "page" } & PageControl)
    | { kind: "waiting"; disabled: true }
    | { kind: "unavailable" }
    | undefined;
}

// Adapter: read exactly the controls the hook exposes. The fallback is the reviewed hook's
// top selector, so running this file at that revision tests behavior, not export availability.
function controls({
  actual: { conversation, history },
  link,
}: Pick<Mount, "actual" | "link">): Controls {
  const disabled =
    link !== "live" ||
    history.beforeReplay !== undefined ||
    history.top.kind === "loading" ||
    history.loadingGap !== undefined ||
    history.top.kind === "probe";
  function legacyTop() {
    const top = history.top.kind === "loading" ? history.top.page : history.top;
    if (top.kind === "page" || top.kind === "error") {
      return {
        error: top.kind === "error",
        kind: "page" as const,
        read: { cursor: top, kind: "top" } satisfies HistoryPageRead,
      };
    }
    if (top.kind === "unsupported" || (top.kind === "probe" && top.previous === "unsupported")) {
      return { kind: "unavailable" as const };
    }
  }
  const top =
    reducer.historyTopControl === undefined
      ? legacyTop()
      : reducer.historyTopControl(history, conversation.messages.length > 0);
  const gaps = history.gaps.map((gap) => ({
    id: gap.newer.id,
    ...(gap.kind !== "gap"
      ? { kind: gap.kind }
      : {
          disabled,
          error: gap.error,
          kind: gap.kind,
          read: { cursor: gap, kind: "gap" } satisfies HistoryPageRead,
        }),
  }));
  return { gaps, top: top?.kind === "page" ? { ...top, disabled } : top };
}

// The read a top press still owes, through the namespace as `historyTopControl` is: at a revision
// without the export, a case fails on the oracle's assertions, not on a missing function.
const topReadDue = (history: Transcript["history"]): HistoryPageRead | undefined =>
  reducer.dueTopRead?.(history);

/** The hook issues a press's next top read by itself whenever it could start a read. */
const dueRead = ({ actual: { history }, link }: Pick<Mount, "actual" | "link">) =>
  link === "live" && history.beforeReplay === undefined ? topReadDue(history) : undefined;

const select = (view: Controls, target: string) =>
  target === "top" ? view.top : view.gaps.find(({ id }) => id === target);

function provesPath(first: number, last: number, hasEdge: (edge: number) => boolean): boolean {
  for (let edge = first + 1; edge <= last; edge += 1) {
    if (!hasEdge(edge)) return false;
  }
  return true;
}

// Oracle: only host order, delivered frames and continuity demonstrated on the wire.
// It never takes a replay count, cursor learned by the reducer, or expected gap from the view.
function oracle({ host, mount }: State, view: Controls): string | undefined {
  if (mount === undefined) return;
  const { delivered, proof } = mount;
  const { transcript } = host.journal;
  const { messages: shown, results } = mount.actual.conversation;
  // The hook disables every control while it owes a press's next top read.
  const topDue = dueRead(mount) !== undefined;
  let size = 0;
  let shownResults = 0;
  let previous: number | undefined;
  let missingTurn = false;
  let matchedMarks = 0;
  for (let at = 1; at <= host.count; at += 1) {
    const frame = transcript[at - 1];
    if (!has(delivered, at)) {
      missingTurn ||= frame.kind === "message";
      continue;
    }
    if (frame.kind === "tool-result") {
      shownResults += 1;
      if (!Bun.deepEquals(results[frame.result.toolCallId], frame.result)) {
        return `delivered result ${frame.result.toolCallId} is not shown`;
      }
      continue;
    }
    const { id } = frame.message;
    if (shown[size]?.id !== id) return `expected retained turn ${id} at index ${size}`;
    size += 1;
    let mark: Controls["gaps"][number] | undefined;
    for (const gap of view.gaps) {
      if (gap.id !== id) continue;
      if (mark !== undefined) return "duplicate inline line";
      mark = gap;
      matchedMarks += 1;
    }
    if (previous !== undefined && missingTurn) {
      if (mark === undefined) {
        // The order check above matched every shown turn so far to the host's.
        return `actual hole between ${shown[size - 2].id} and ${id} has no inline line`;
      }
      // Every answered replay on the pageable host supplies a cursor if its suffix leaves a hole.
      if (mount.link === "live") {
        if (host.pageable && (mark.kind !== "gap" || (mark.disabled && !topDue))) {
          return `actual hole before ${id} has no enabled inline control after the replay`;
        }
        if (!host.pageable && mark.kind !== "unavailable") {
          return `actual hole before ${id} has no unavailable notice from the cursorless host`;
        }
      }
    }
    if (
      mark !== undefined &&
      (previous === undefined || provesPath(previous, at, (edge) => has(proof, edge)))
    ) {
      return `inline line before ${id} remains after continuity was proved`;
    }
    if (previous === undefined) {
      if (missingTurn && view.top === undefined)
        return `older turns exist before ${id}, but no top line`;
      if (missingTurn && mount.link === "live" && host.pageable && view.top?.kind !== "page") {
        return `older turns exist before ${id}, but the host's replay left no top control`;
      }
      if (at === 1 && has(proof, 1) && view.top !== undefined) {
        return "top control at the proven first turn";
      }
    }
    previous = at;
    missingTurn = false;
  }
  if (shown.length !== size) return "extra or duplicate turn";
  if (Object.keys(results).length !== shownResults) return "extra or duplicate result";
  if (matchedMarks !== view.gaps.length) return "inline line not attached to a delivered turn";
}

function record(
  mount: Mount,
  start: number,
  end: number,
  startProved: boolean,
  upperEdge?: number
): Mount {
  let { delivered, proof } = mount;
  for (let at = start + 1; at <= end; at += 1) {
    delivered |= bit(at);
    if (at > start + 1 || (at === 1 && startProved)) proof |= bit(at);
  }
  if (end > start && upperEdge !== undefined) proof |= bit(upperEdge);
  return { ...mount, delivered, proof };
}

type Replay = "tail" | "ring" | "restore" | "restore-tail";
type Action =
  | { kind: "write" | "cut" | "sleep" | "wake" | "re-arm" }
  | { kind: "drop"; count: number }
  | { kind: "restart"; restored: boolean }
  | { kind: "connect"; replay: Replay | "none" }
  | { kind: "answer"; replay: Replay }
  | { kind: "read"; source: "press" | "auto"; target: string; transient: boolean };

function* actions({ host, mount }: State, view: Controls | undefined): Iterable<Action> {
  const left = host.journal.ends.length - nextGroup(host);
  if (left > 0) yield { kind: "write" };
  if (mount === undefined) {
    yield { kind: "wake" };
    return;
  }
  yield { kind: "sleep" };
  yield { kind: "restart", restored: false };
  if (host.pageable) yield { kind: "restart", restored: true };
  if (mount.link === "down") yield { kind: "connect", replay: "none" };
  if (mount.link !== "down") yield { kind: "re-arm" };
  if (mount.link !== "live") {
    const replays: Replay[] = ["tail", "ring"];
    if (host.pageable && host.ringStart > 0) replays.push("restore", "restore-tail");
    for (const replay of replays) {
      yield mount.link === "down" ? { kind: "connect", replay } : { kind: "answer", replay };
    }
  }
  if (mount.link !== "down") {
    for (let count = 0; count <= 2 && count <= left; count += 1) {
      yield { count, kind: "drop" };
    }
    if (left > 0 && host.watched && host.journal.published[nextGroup(host)].length > 1) {
      yield { kind: "cut" };
    }
  }
  if (view === undefined) return;
  const auto = view.gaps.find((gap) => gap.kind === "gap" && !gap.disabled && !gap.error);
  if (auto !== undefined) {
    yield { kind: "read", source: "auto", target: auto.id, transient: false };
    if (auto.kind === "gap" && auto.read.cursor.before.startsWith(`${host.epoch}:`)) {
      yield { kind: "read", source: "auto", target: auto.id, transient: true };
    }
  }
  // A press reads on by itself, as the hook does, until a page adds a turn or reaches the start.
  const due = dueRead(mount);
  if (due !== undefined) {
    yield { kind: "read", source: "auto", target: "top", transient: false };
    if (due.cursor.before.startsWith(`${host.epoch}:`)) {
      yield { kind: "read", source: "auto", target: "top", transient: true };
    }
  }
  for (const target of ["top", ...view.gaps.map(({ id }) => id)]) {
    const control = select(view, target);
    if (control?.kind !== "page" && control?.kind !== "gap") continue;
    if (control.disabled) continue;
    yield { kind: "read", source: "press", target, transient: false };
    // An expired cursor cannot also suffer a transient failure in this host.
    if (control.read.cursor.before.startsWith(`${host.epoch}:`)) {
      yield { kind: "read", source: "press", target, transient: true };
    }
  }
}

const actionName = (action: Action): string => {
  switch (action.kind) {
    case "answer":
    case "connect":
      return `${action.kind} ${action.replay}`;
    case "drop":
      return `drop +${action.count}`;
    case "restart":
      return action.restored ? "restart restored" : "restart empty";
    case "read":
      return `${action.source} ${action.target}${action.transient ? " transient" : ""}`;
    default:
      return action.kind;
  }
};

interface Run {
  readonly coverage: Set<string>;
  readonly fail: (reason: string) => never;
}

const position = (journal: Journal, id: string, run: Run) =>
  journal.positions.get(id) ?? run.fail(`no turn ${id} in the journal`);

const hasError = (control: Controls["top"] | Controls["gaps"][number]) =>
  (control?.kind === "page" || control?.kind === "gap") && control.error;

/**
 * A read the session answered shows no error, except one the view already showed elsewhere and,
 * for a dead read whose interval host order has not proved, the error of its own dead cursor
 * (`allowedDeadCursor`).
 */
function checkNoNewError(
  previous: Controls,
  after: Controls,
  requested: string,
  read: "gap" | "top",
  run: Run,
  allowedDeadCursor?: string
) {
  const keptOtherError = (control: Controls["top"] | Controls["gaps"][number], before: string) =>
    before !== requested &&
    (control?.kind === "page" || control?.kind === "gap") &&
    control.error &&
    control.read.cursor.before === before;
  if (
    after.top?.kind === "page" &&
    after.top.error &&
    after.top.read.cursor.before !== allowedDeadCursor &&
    !keptOtherError(previous.top, after.top.read.cursor.before)
  ) {
    run.fail(`${read} page at ${requested} introduced a top error`);
  }
  for (const gap of after.gaps) {
    if (
      gap.kind === "gap" &&
      gap.error &&
      gap.read.cursor.before !== allowedDeadCursor &&
      !keptOtherError(select(previous, gap.id), gap.read.cursor.before)
    ) {
      run.fail(`${read} page at ${requested} left an error before ${gap.id}`);
    }
  }
}

/**
 * A gap or pending read the session answered. A read that gave a new older cursor adds no error
 * and, until it fulfills its interval, leaves an enabled continuation at that cursor. A dead read,
 * one that gave no older cursor or its own back, adds no error but its own cursor's, and that only
 * while host order has not proved its interval; it shows that error while it has not fulfilled
 * its interval; and no control may offer its cursor without an error, which the hook would read
 * again by itself for ever.
 */
function checkGapPage(
  previous: Controls,
  after: Controls,
  requested: string,
  earlier: string | undefined,
  proved: boolean,
  fulfilled: boolean,
  run: Run
) {
  const visible = [after.top, ...after.gaps];
  if (earlier === undefined || earlier === requested) {
    checkNoNewError(previous, after, requested, "gap", run, proved ? undefined : requested);
    const dead = visible.flatMap((control) =>
      (control?.kind === "page" || control?.kind === "gap") &&
      control.read.cursor.before === requested
        ? [control]
        : []
    );
    if (dead.some(({ error }) => !error)) {
      run.fail(
        `gap page at ${requested} reached a dead cursor, but a control offers it without an error`
      );
    }
    if (!fulfilled && !dead.some(({ error }) => error)) {
      run.fail(
        `gap page at ${requested} neither fulfilled its interval nor showed an error for a dead cursor`
      );
    }
    return;
  }

  checkNoNewError(previous, after, requested, "gap", run);
  if (
    !fulfilled &&
    !visible.some(
      (control) =>
        (control?.kind === "page" || control?.kind === "gap") &&
        !control.disabled &&
        !control.error &&
        control.read.cursor.before === earlier
    )
  ) {
    run.fail(`gap page at ${requested} left no usable continuation at ${earlier}`);
  }
}

// R1 for the top, as for a gap (dispatch://LINUX-2507/comment/4df06745-b65a-4f87-bd33-e1382fa378a8):
// a top read the session answered shows no error, and the press reads on until a page adds a
// turn or reaches the session's first record. Only a page that gives back the cursor it read is
// a dead end; a read that failed shows its error where the caller checks it.
function checkTopPage(
  previous: Controls,
  after: Controls,
  history: Transcript["history"],
  requested: string,
  earlier: string | undefined,
  addedTurn: boolean,
  run: Run
) {
  const due = topReadDue(history);
  if (earlier === requested) {
    if (
      after.top?.kind !== "page" ||
      !after.top.error ||
      after.top.read.cursor.before !== requested
    ) {
      run.fail(`top page at ${requested} gave back its own cursor and showed no error`);
    }
    if (due !== undefined) run.fail(`top page at ${requested} reads on at a dead cursor`);
    return;
  }
  checkNoNewError(previous, after, requested, "top", run);
  if (earlier === undefined || addedTurn) {
    if (due !== undefined) {
      run.fail(
        `top page at ${requested} ${earlier === undefined ? "reached the first record" : "added a turn"}, but the press reads on`
      );
    }
    if (
      earlier !== undefined &&
      (after.top?.kind !== "page" ||
        after.top.disabled ||
        after.top.error ||
        after.top.read.cursor.before !== earlier)
    ) {
      run.fail(`top page at ${requested} added a turn but left no usable top at ${earlier}`);
    }
    return;
  }
  run.coverage.add("top read on");
  if (due?.kind !== "top" || due.cursor.before !== earlier) {
    run.fail(
      `top page at ${requested} added no turn, but the press does not read on at ${earlier}`
    );
  }
  if (after.top?.kind !== "page" || after.top.error) {
    run.fail(`top page at ${requested} reads on without a top line free of errors`);
  }
}

function receiveFrame(actual: Transcript, frame: AgentStreamFrame): Transcript {
  const conversation = applyFrame(actual.conversation, frame);
  const history =
    conversation.messages === actual.conversation.messages
      ? actual.history
      : anchorPendingGap(actual.history, conversation);
  return { conversation, history };
}

/** Live frames deliver records but prove no adjacency, in whatever order they arrive. */
function publish(mount: Mount, host: Host, order: readonly number[]): Mount {
  let { actual, delivered } = mount;
  for (const index of order) {
    actual = receiveFrame(actual, host.journal.stream[host.epoch][index]);
    delivered |= bit(index + 1);
  }
  return { ...mount, actual, delivered };
}

/** Coverage of a replay's or page's records, which the host cuts at record boundaries. */
function coverReply(
  run: Run,
  journal: Journal,
  reply: "replay" | "page",
  start: number,
  end: number
) {
  if (reply === "replay" && journal.state.length > 0) {
    run.coverage.add(start === end ? "state-only replay" : "replay with state frames");
  }
  if (start === end) return;
  if (journal.transcript.slice(start, end).every(({ kind }) => kind === "tool-result")) {
    run.coverage.add(`results-only ${reply}`);
  }
  const inside = (index: number) => start <= index && index < end;
  for (const [index, caller] of journal.callers) {
    if (inside(index) !== inside(caller)) {
      run.coverage.add(`${reply} splits a call from its results`);
      return;
    }
  }
}

function startRead(
  mount: Pick<Mount, "actual" | "link">,
  read: HistoryPageRead,
  run: Run
): Transcript {
  const actual = { ...mount.actual, history: beginHistoryPage(mount.actual.history, read) };
  const loading = controls({ ...mount, actual });
  if (
    (loading.top?.kind === "page" && !loading.top.disabled) ||
    loading.gaps.some((gap) => gap.kind === "gap" && !gap.disabled)
  ) {
    run.fail("a second history read is enabled while the first is loading");
  }
  return actual;
}

// The hook intercepts this live frame before applying any conversation frames. It changes
// subscriptions, not chains. The watermark neither delivers a turn nor proves adjacency.
function hearNotice(
  mount: Mount,
  notice: AgentStreamReplayNeededFrame | undefined,
  run: Run
): Mount {
  if (notice === undefined) return mount;
  if (notice.seq <= mount.handledUnwatchedThrough) {
    run.coverage.add("replay covered queued notice");
    return mount;
  }
  run.coverage.add("replay requested by notice");
  return {
    ...mount,
    actual: { ...mount.actual, history: pauseHistory(mount.actual, true) },
    handledUnwatchedThrough: notice.seq,
    link: "waiting",
  };
}

// A read's interval runs from the last turn the view showed below the read's anchor (`lower`) up
// to the anchor (`last`): the gap's newer turn, or the host's newest record for a pending read. The
// read has fulfilled its interval once every record the host holds there, turn or tool result, has
// reached the view, and has proved it once host order joins each record there to the one before
// (`provesPath`). An empty interval (a pending read at the host's newest record) is fulfilled, and
// proved, once the page reaches that record.
// Fulfilled removes only the duty to continue: no further read can deliver anything there, so the
// read owes no continuation, and while a record there is missing it must leave a usable
// continuation or, when its page gives no new older cursor, show its error. Fulfilled does not
// forbid that error. The view cannot know that every record there arrived until host order proves
// it: a record there, such as a gap's newer turn, can have come live, and live arrival proves no
// edge. So a dead read whose interval is not proved may keep its own cursor's error, and a line
// left without one would be read again by the hook for ever. Proof is also the whole-view oracle's
// rule: a line stays while a turn is missing and goes once host order proves the path. These rules
// read only the host's ledger, never the view or the reducer's history.
function fulfills(
  lower: number,
  last: number,
  covers: boolean,
  delivered: (at: number) => boolean
): boolean {
  if (lower === last) return covers;
  for (let at = lower + 1; at <= last; at += 1) {
    if (!delivered(at)) return false;
  }
  return true;
}

function step(state: State, action: Action, view: Controls | undefined, run: Run): State {
  let { host, mount } = state;
  switch (action.kind) {
    case "sleep":
      return { host, mount: undefined };
    case "wake":
      run.coverage.add("sleep/wake");
      return { host, mount: freshMount };
    case "write": {
      const order = host.journal.published[nextGroup(host)];
      host = append(host, 1);
      if (mount === undefined || mount.link === "down") {
        run.coverage.add("offline turn");
        return { host, mount };
      }
      if (!host.watched) {
        run.coverage.add("unwatched turn");
        return { host, mount };
      }
      run.coverage.add("live turn");
      if (order.some((index, offset) => offset > 0 && index < order[offset - 1])) {
        run.coverage.add("live frames out of host order");
      }
      return { host, mount: publish(mount, host, order) };
    }
    default:
      if (mount === undefined) return run.fail("event requires a mount");
  }
  switch (action.kind) {
    case "drop":
      run.coverage.add(action.count === 0 ? "outage without offline turns" : "offline turn");
      return {
        host: append(host, action.count),
        mount: {
          ...mount,
          actual: { ...mount.actual, history: pauseHistory(mount.actual, true) },
          link: "down",
        },
      };
    case "cut": {
      // The link drops inside a write: the group's last live frame never arrives.
      const order = host.journal.published[nextGroup(host)];
      const lost = host.journal.transcript[order[order.length - 1]];
      host = append(host, 1);
      run.coverage.add(
        lost.kind === "message" ? "steered message lost in an outage" : "live result lost"
      );
      const cut = publish(mount, host, order.slice(0, -1));
      return {
        host,
        mount: {
          ...cut,
          actual: { ...cut.actual, history: pauseHistory(cut.actual, true) },
          link: "down",
        },
      };
    }
    case "restart":
      if (mount.link === "live") run.coverage.add(actionName(action));
      // The new publisher does not push a replay to an already open subscription.
      return {
        host: {
          ...host,
          epoch: host.epoch + 1,
          ringStart: action.restored ? 0 : host.count,
          unwatchedThrough: host.pageable
            ? sequence(host.journal.transcript.length, host.epoch + 1, 0)
            : undefined,
          // Keep the cursorless shape's existing behavior; it has no notice protocol.
          watched: !host.pageable,
        },
        mount,
      };
    case "re-arm": {
      const notice = armingNotice(host);
      if (notice === undefined) run.coverage.add("ordinary re-arm");
      if (host.watched) return state;
      return { host: { ...host, watched: true }, mount: hearNotice(mount, notice, run) };
    }
    case "connect":
    case "answer": {
      // The relay watches before asking for a reply. If the reply wins, its watermark
      // covers the notice queued on the live subject; if not, a watch can deliver the
      // notice before that reply (re-arm), or the request can remain unanswered.
      const notice = armingNotice(host);
      if (!host.watched) host = { ...host, watched: true };
      const actual =
        action.kind === "connect"
          ? { ...mount.actual, history: pauseHistory(mount.actual) }
          : mount.actual;
      if (action.replay === "none") {
        run.coverage.add("no replay");
        return { host, mount: hearNotice({ ...mount, actual, link: "waiting" }, notice, run) };
      }
      if (action.replay.startsWith("restore")) host = { ...host, ringStart: 0 };
      const limited = action.replay === "tail" || action.replay === "restore-tail";
      const start = Math.max(host.ringStart, limited ? host.count - 1 : 0);
      const records = host.journal.stream[host.epoch].slice(start, host.count);
      const earlier = !host.pageable
        ? undefined
        : start === 0
          ? null
          : cursor(host, records.length === 0 ? "tail" : start);
      const reply: AgentStreamReplay = {
        // State frames follow the records and hold no journal position.
        frames: [...records, ...host.journal.state],
        session_id: "model",
        v: 1,
        ...(earlier === undefined ? {} : { earlier }),
        ...(host.unwatchedThrough === undefined ? {} : { unwatchedThrough: host.unwatchedThrough }),
      };
      const shape = `${records.length === 0 ? "empty" : "nonempty"} ${earlier === null ? "null" : earlier === undefined ? "absent" : "cursor"}`;
      run.coverage.add(shape);
      coverReply(run, host.journal, "replay", start, host.count);
      const replays = mount.replays + 1;
      const through = reply.unwatchedThrough ?? 0;
      const retained =
        through > mount.handledUnwatchedThrough
          ? { ...actual, history: pauseHistory(actual, true) }
          : actual;
      const next = acceptHistoryReplay(
        retained,
        reply.frames,
        reply.earlier,
        replays,
        true,
        undefined
      );
      const replayed = record(
        {
          ...mount,
          actual:
            earlier === undefined
              ? { ...next, history: finishHistoryProbe(next.history, host.pageable) }
              : next,
          expired: [],
          handledUnwatchedThrough: Math.max(mount.handledUnwatchedThrough, through),
          link: "live",
          replays,
        },
        start,
        host.count,
        reply.earlier === null
      );
      if (mount.expired.length > 0) {
        const replied = controls(replayed);
        for (const target of mount.expired) {
          const control = select(replied, target);
          if (
            (control?.kind === "page" || control?.kind === "gap") &&
            !control.read.cursor.before.startsWith(`${host.epoch}:`)
          ) {
            run.fail(`${target} still uses an expired cursor after the new host answered`);
          }
        }
        run.coverage.add("expired request answered by fresh host");
      }
      return { host, mount: hearNotice(replayed, notice, run) };
    }
    case "read": {
      if (view === undefined) return run.fail("read requires controls");
      const { target, source } = action;
      let read: HistoryPageRead;
      if (source === "auto" && target === "top") {
        read = dueRead(mount) ?? run.fail("no top read is due");
      } else {
        const control = select(view, target);
        if ((control?.kind !== "page" && control?.kind !== "gap") || control.disabled) {
          return run.fail(`no enabled control at ${target}`);
        }
        read = control.read;
      }
      const { journal } = host;
      const { actual, delivered, proof, replays } = mount;
      const busy = startRead(mount, read, run);
      const response = page(host, read.cursor.before, action.transient);
      let resubscribe = false;
      let provedEmpty = false;
      if (response.kind === "page") {
        const { earlier, end, frames, start, upperEdge } = response;
        coverReply(run, journal, "page", start, end);
        mount = record(
          { ...mount, actual: acceptHistoryPage(busy, read, frames, earlier, replays) },
          start,
          end,
          start === 0,
          upperEdge
        );
        // The requested interval can already be empty. A successful reply that proves it
        // empty must clear its line rather than leave a permanent "Could not load" error.
        const gap = read.kind === "gap" ? read.cursor.newer.id : target;
        const edge = gap === "top" ? 1 : position(journal, gap, run);
        provedEmpty = !has(proof, edge) && has(mount.proof, edge) && has(mount.delivered, edge);
        // Through the namespace, as `dueTopRead` is, so an older reducer fails on the oracle.
        resubscribe = reducer.pageNeedsReplay?.(read, earlier) ?? false;
      } else {
        const rejected = rejectHistoryPage(
          actual.history,
          read,
          response.kind === "expired",
          replays
        );
        resubscribe = rejected.resubscribe;
        mount = {
          ...mount,
          actual: {
            ...actual,
            history: anchorPendingGap(rejected.history, actual.conversation),
          },
        };
      }
      // The host answers an expired cursor before anything else, so a page or a transient failure
      // shows that the target's cursor is live: a later replay owes it no replacement.
      if (response.kind !== "expired" && mount.expired.includes(target)) {
        if (response.kind === "transient")
          run.coverage.add("transient answer after an expired cursor");
        mount = { ...mount, expired: mount.expired.filter((expired) => expired !== target) };
      }
      const outcome =
        response.kind !== "page"
          ? response.kind
          : delivered !== mount.delivered
            ? "page"
            : "duplicate";
      run.coverage.add(`${source} ${target === "top" ? "top" : "inline"} ${outcome}`);
      if (provedEmpty && outcome === "duplicate") run.coverage.add(`${source} proved adjacency`);
      const afterView = controls(mount);
      const after = select(afterView, target);
      if (response.kind === "page" && read.kind === "top") {
        const addedTurn = (mount.delivered & ~delivered & journal.turnMask) !== 0;
        checkTopPage(
          view,
          afterView,
          mount.actual.history,
          read.cursor.before,
          response.earlier,
          addedTurn,
          run
        );
      } else if (response.kind === "page") {
        // The visible anchor selects the interval. The host ledger, not the cursor's
        // metadata, finds the shown turn before it.
        const last =
          read.kind === "gap" ? position(journal, read.cursor.newer.id, run) : host.count;
        let lower = read.kind === "gap" ? last - 1 : last;
        while (lower > 0 && !(has(delivered, lower) && has(journal.turnMask, lower))) lower -= 1;
        const covers = response.start < lower && lower <= response.end;
        const { delivered: reached, proof: proven } = mount;
        const proved =
          lower > 0 &&
          (lower === last ? covers : provesPath(lower, last, (edge) => has(proven, edge)));
        const fulfilled = lower > 0 && fulfills(lower, last, covers, (at) => has(reached, at));
        checkGapPage(view, afterView, read.cursor.before, response.earlier, proved, fulfilled, run);
      } else if (!hasError(after)) {
        run.fail(`${outcome} at ${target} showed no retry error`);
      }
      if (response.kind === "expired") {
        if (read.kind === "top") {
          run.coverage.add("expired direct top");
          // The client cannot read the epoch from an opaque token. Try a different candidate
          // once; without a new replay, a second expired answer must request one.
          const triedReplacement = mount.expired.includes("top");
          if (
            !resubscribe &&
            (triedReplacement ||
              after?.kind !== "page" ||
              after.read.cursor.before === read.cursor.before)
          ) {
            run.fail("expired top neither tried a different cursor nor requested a fresh replay");
          }
          if (triedReplacement) run.coverage.add("expired replacement requested replay");
        }
        if (!mount.expired.includes(target))
          mount = { ...mount, expired: [...mount.expired, target] };
      }
      if (resubscribe) {
        mount = {
          ...mount,
          actual: { ...mount.actual, history: pauseHistory(mount.actual) },
          link: "waiting",
        };
      }
      return { host, mount };
    }
  }
  return run.fail("unknown event");
}

// The exhaustive walk also reaches each fixed trace within its event bound.
const witnesses = [
  ...[1, MAX_TURNS].map((pageSize) => ({
    events:
      "connect tail,restart empty,write,press top,answer tail,auto t3 transient,drop +1,connect tail,press top",
    lastRead: { gapBefore: "t3" as const, gapEnd: 3, topEnd: 2 },
    name: `R7 the top's own cursor proves adjacency (page size=${pageSize})`,
    outcome: pageSize === 1 ? "press top duplicate" : "press top page",
    pageSize,
    provedBefore: 3,
  })),
  {
    events:
      "connect tail,drop +1,connect tail,restart empty,press top,answer tail,press top,auto top",
    name: "R6 the top page proves adjacency across an inline cursor",
    outcome: "press top duplicate",
    pageSize: 1,
    provedBefore: 3,
  },
  {
    events: "connect ring,restart empty,write,re-arm,answer ring,write",
    name: "R6 re-arm replays a turn recorded while the open view was unwatched",
    outcome: "replay requested by notice",
    pageSize: MAX_TURNS,
    finalTurns: ["t1", "t2", "t3", "t4"],
  },
  {
    events: "connect ring,restart empty,write,re-arm,write,answer tail",
    name: "R6 a bounded re-arm replay leaves a usable gap before the next live turn",
    outcome: "replay requested by notice",
    pageSize: 1,
    finalTurns: ["t1", "t2", "t4"],
    gapBefore: "t4",
    waitingBefore: "t4",
  },
  {
    events: "connect tail,restart empty,write,restart empty,re-arm,write,answer tail",
    name: "a first watch recovers history left unwatched across two publisher restarts",
    outcome: "replay requested by notice",
    pageSize: 1,
    finalTurns: ["t2", "t4"],
    gapBefore: "t4",
    waitingBefore: "t4",
  },
  {
    events: "connect none,write,restart empty,write,write,answer tail",
    name: "a bounded retry accounts for live turns shown after the first replay timed out",
    outcome: "replay covered queued notice",
    pageSize: 1,
    finalTurns: ["t3", "t5"],
    gapBefore: "t5",
  },
  {
    events: "connect tail,write,drop +0,connect tail,restart empty,press top,re-arm,answer tail",
    name: "a re-arm replay replaces an untried alternate for an expired top cursor",
    outcome: "expired request answered by fresh host",
    pageSize: 1,
  },
  {
    events: "restart empty,connect tail,restart empty,write,re-arm,write",
    initialTurns: 0,
    name: "re-arm revokes the start proved by an earlier empty replay",
    outcome: "replay requested by notice",
    pageSize: MAX_TURNS,
    waitingTop: true,
  },
  {
    events: "connect tail,restart empty,re-arm,write,restart empty,write,write,answer tail",
    name: "a replay covering a newer notice pauses at the latest displayed turn",
    outcome: "replay covered queued notice",
    pageSize: 1,
    finalTurns: ["t2", "t3", "t5"],
    gapBefore: "t5",
  },
  {
    events: "connect tail,drop +0,restart empty,connect ring,press top,press top,auto top",
    name: "R4 expired top, empty tail already delivered",
    outcome: "auto top page",
    pageSize: 1,
  },
  {
    events: "connect tail,restart empty,press top,answer ring,press top",
    name: "R4 expired top, watch supplies empty tail",
    outcome: "expired request answered by fresh host",
    pageSize: 1,
  },
  {
    events:
      "connect tail,drop +2,connect tail,auto t4 transient,restart empty,press t4,answer ring",
    name: "R4 expired inline walk renews its cursor on an empty reply",
    outcome: "expired request answered by fresh host",
    pageSize: 1,
  },
  {
    events: "restart empty,connect ring,drop +0,connect restore",
    name: "R4 empty tail replaced by the first turn",
    outcome: "nonempty null",
    pageSize: MAX_TURNS,
  },
  {
    events: "restart empty,connect ring,drop +0,connect restore-tail,press top",
    name: "R4 empty tail replaced by a bounded replay",
    outcome: "press top page",
    pageSize: 1,
  },
  {
    events: "connect none,write,drop +2,connect tail,press top",
    name: "R4 missing first replay, then an actual hole",
    outcome: "press top page",
    pageSize: 1,
  },
  {
    events: "connect tail,drop +2,restart empty,connect ring,press top,press top",
    name: "R5 tail read through the top anchors the missing interval",
    outcome: "press top page",
    pageSize: 1,
  },
  {
    events: "connect ring,drop +0,restart empty,connect ring,write,auto t3",
    name: "R5 duplicate automatic read proves adjacency",
    outcome: "auto proved adjacency",
    pageSize: MAX_TURNS,
  },
  {
    events:
      "connect tail,drop +2,connect tail,auto t4 transient,restart restored,press top,answer tail",
    name: "R5 expired top with a failed inline gap",
    outcome: "expired request answered by fresh host",
    pageSize: 1,
  },
  {
    events: "connect none,write",
    name: "R5 older turns before any replay",
    outcome: "live turn",
    pageSize: 1,
  },
  {
    events: "connect ring,drop +1,connect none,write,answer tail,auto t4",
    name: "a live turn after a replay timeout marks the retained gap and later fills it",
    outcome: "auto inline page",
    pageSize: MAX_TURNS,
    waitingBefore: "t4",
  },
  {
    events: "write,connect none,write,restart empty,drop +0,connect tail,press top",
    name: "a duplicate pending tail gives the top a continuation without an error",
    outcome: "press top duplicate",
    pageSize: 1,
    pendingTopEnd: 3,
  },
  {
    events: "connect tail,write,drop +0,connect tail,restart empty,press top,press top",
    name: "both opaque top candidates expired, so the second failure requests replay",
    outcome: "expired replacement requested replay",
    pageSize: 1,
  },
  // The press after a restart moves the top to the replay's replacement cursor, and a transient
  // answer there shows that the host reads it. The view has not seen that cursor expire, so the
  // replay after the next restart owes the top no replacement.
  {
    events:
      "connect tail,restart restored,re-arm,answer tail,press top,press top transient,drop +0,restart restored,connect tail",
    name: "a top cursor whose last answer was transient owes no replacement at the next replay",
    outcome: "transient answer after an expired cursor",
    pageSize: 1,
  },
  {
    events: "connect tail,drop +1,connect none,write,drop +0",
    initialTurns: 0,
    name: "the first live turn after an empty replay and an outage has a waiting top",
    outcome: "live turn",
    pageSize: MAX_TURNS,
    waitingTop: true,
  },
  // Review thread PRRT_kwDORFy7ds7AKJ9w: the press gets [t3], which the view holds, with an
  // older cursor. It shows no error and reads on by itself to t2.
  {
    events: "restart empty,connect tail,write,press top,auto top",
    name: "review thread AKJ9w: a top press answered with a held turn and an older cursor reads on (turns, page size=1)",
    outcome: "auto top page",
    pageSize: 1,
    readOn: { after: 4, end: 2 },
  },
  // Review thread PRRT_kwDORFy7ds7AKJ8o: r1 and r2 arrive live, the outage loses s1, which the
  // host sorts before them, and the reconnect's replay holds r2 alone. s1 keeps a line until a
  // page delivers it.
  ...[1, 2].map((pageSize) => ({
    closed: true,
    events: `connect ring,cut,connect tail,write,auto t3,${pageSize === 1 ? "auto t3," : ""}auto s1`,
    finalTurns: ["t1", "t2", "s1", "t3"],
    journal: "records" as const,
    name: `review thread AKJ8o: a steered message lost in an outage keeps its line until a page delivers it (records, page size=${pageSize})`,
    outcome: "auto proved adjacency",
    pageSize,
  })),
  // The shortest trace the records walk finds: r1, r2 and s1 arrive live before any replay; after
  // a restart a state-only replay leaves a pending line after s1, a press reads [r1, r2] from its
  // tail cursor and gives the cursor before r1, and t3 arrives live. The automatic read of that
  // cursor is answered with [t2, s1] and an older cursor, so it shows no error.
  {
    events: "connect none,write,restart empty,answer tail,press top,write,auto t3",
    finalTurns: ["t2", "s1", "t3"],
    journal: "records" as const,
    name: "an answered page at or below a line's older turn adds no error (records, page size=2)",
    outcome: "auto inline page",
    pageSize: 2,
  },
  // The same line read on: the next automatic read reaches the session's first record with [t1].
  // Host order now joins t1 through r2, but nothing to t3, which came live, so the line keeps its
  // own error.
  // A press reads the same page again and, since no page can prove more there, asks for a fresh
  // replay. Its cursor's page [r1, r2] proves that r2 precedes t3 and closes the line.
  {
    closed: true,
    events:
      "connect none,write,restart empty,answer tail,press top,write,auto t3,auto t3,press t3,answer tail,auto t3",
    finalTurns: ["t1", "t2", "s1", "t3"],
    journal: "records" as const,
    name: "a retry of a line no page can prove asks for a fresh replay, which closes it (records, page size=2)",
    outcome: "auto proved adjacency",
    pageSize: 2,
  },
] as const;

function start(journal: Journal, pageable: boolean, pageSize: number, count: number): State {
  return {
    // The initial publisher has already been armed; only its replay carries the watermark.
    host: {
      count,
      epoch: 1,
      journal,
      pageable,
      pageSize,
      ringStart: 0,
      watched: true,
      ...(pageable && { unwatchedThrough: sequence(journal.transcript.length, 1, 0) }),
    },
    mount: freshMount,
  };
}

function newRun(trace: string[]): Run {
  return {
    coverage: new Set<string>(),
    fail: (reason) => {
      throw new Error(`${reason}\n${trace.map((event, i) => `${i + 1}. ${event}`).join("\n")}`);
    },
  };
}

function inspect(state: State, run: Run): Controls | undefined {
  if (state.mount === undefined) return;
  const view = controls(state.mount);
  const failure = oracle(state, view);
  if (failure !== undefined) run.fail(failure);
  return view;
}

function toolJournal(
  nextId: "a60" | "a100",
  resultCount = 60,
  steered = false
): readonly JournalRecord[] {
  const user = turnFrame("u10", 10_000);
  const caller = turnFrame("a20", 20_000);
  const next = turnFrame(nextId, Number(nextId.slice(1)) * 1_000);
  // Oh My Pi stamps a steered message when it is queued and publishes it after the tool batch:
  // the host sorts U before the results, and its number follows theirs.
  const steer = turnFrame("U", caller.message.at + 5);
  const firstResultAt = caller.message.at + (steered ? 11 : 1);
  const results = Array.from(
    { length: resultCount },
    (_, index): ToolResult => ({
      kind: "tool-result",
      result: {
        at: firstResultAt + index,
        isError: false,
        output: `output ${index + 1}`,
        toolCallId: `r${index + 1}`,
        toolName: "read",
      },
      seq: firstResultAt + index,
      v: 1,
    })
  );
  return [
    { ...user, seq: user.message.at },
    {
      ...caller,
      message: {
        ...caller.message,
        parts: results.map(({ result: { toolCallId, toolName } }) => ({
          argsText: "{}",
          toolCallId,
          toolName,
          type: "tool-call",
        })),
        role: "assistant",
      },
      seq: caller.message.at,
    },
    ...(steered ? [{ ...steer, seq: firstResultAt + resultCount }] : []),
    ...results,
    { ...next, message: { ...next.message, role: "assistant" }, seq: next.message.at },
  ];
}

// This host cuts a journal at record boundaries, as the publisher's byte cap does. State
// frames are appended to a replay after the cut and have no position in the journal.
function journalWalk(records: readonly JournalRecord[], pageBreaks: readonly string[] = []) {
  const trace: string[] = [];
  const run = newRun(trace);
  const ids = records.map((frame) =>
    frame.kind === "message" ? frame.message.id : frame.result.toolCallId
  );
  const positions = new Map(ids.map((id, index) => [id, index]));
  const indexOf = (id: string) => positions.get(id) ?? run.fail(`no journal record ${id}`);
  const pageStarts = [0, ...pageBreaks.map(indexOf)];
  const token = (index: number) => `before:${ids[index]}`;
  const beforeIndex = new Map(ids.map((_, index) => [token(index), index]));
  const delivered = new Set<number>();
  // An edge at i proves that records i-1 and i are consecutive in the host's order: one reply
  // delivered both side by side, or a page ended at i-1 before its cursor's record i. Seeing both
  // records in different replies is not enough, and neither is live arrival in that order: Oh My
  // Pi publishes a steered message after results the host sorts it before. State frames prove none.
  const edges = new Set<number>();
  let actual = freshMount.actual;
  let replays = 0;
  let end = 0;

  const view = () => controls({ actual, link: "live" });
  function inspectJournal() {
    const turns: Turn["message"][] = [];
    const results: Record<string, ToolResult["result"]> = {};
    const { gaps, top } = view();
    let previous: number | undefined;
    for (const [index, frame] of records.entries()) {
      if (!delivered.has(index)) continue;
      if (frame.kind === "tool-result") {
        results[frame.result.toolCallId] = frame.result;
        continue;
      }
      turns.push(frame.message);
      if (previous === undefined) {
        if (top === undefined && records.slice(0, index).some(({ kind }) => kind === "message")) {
          run.fail(`older turns exist before ${frame.message.id}, but no top line`);
        }
      } else {
        let continuous = true;
        let missingTurn = false;
        for (let i = previous + 1; i <= index; i += 1) {
          continuous &&= edges.has(i);
          missingTurn ||= records[i].kind === "message" && !delivered.has(i);
        }
        const marked = gaps.some(({ id }) => id === frame.message.id);
        if (continuous && marked)
          run.fail(`inline line before ${frame.message.id} remains after continuity was proved`);
        if (missingTurn && !marked) run.fail(`missing turn before ${frame.message.id} has no line`);
      }
      previous = index;
    }
    // `firstSequence` is the view's record of when it first saw a turn (`applyFrame`), not part
    // of the turn the host's journal holds.
    expect(
      actual.conversation.messages.map(({ firstSequence: _seenAt, ...message }) => message)
    ).toEqual(turns);
    expect(actual.conversation.results).toEqual(results);
  }

  function deliver(start: number, end: number) {
    for (let i = start; i < end; i += 1) {
      delivered.add(i);
      if (i > start) edges.add(i);
    }
  }

  function enabledRead(target: string): HistoryPageRead {
    const control = select(view(), target);
    if ((control?.kind !== "page" && control?.kind !== "gap") || control.disabled) {
      return run.fail(`no enabled control at ${target}`);
    }
    return control.read;
  }

  // A stalled host answers with no records and the cursor it was given.
  function answer(
    read: HistoryPageRead,
    request: string,
    whileInFlight?: () => void,
    stalled = false
  ) {
    const beforeView = view();
    const { before } = read.cursor;
    trace.push(`${request} [${before}]`);
    const upper = beforeIndex.get(before);
    const stop = before === "tail" ? end : (upper ?? run.fail(`unknown cursor ${before}`));
    const start = stalled
      ? stop
      : pageStarts.reduce((previous, cut) => (cut < stop ? cut : previous), 0);
    const anchor = read.kind === "gap" ? indexOf(read.cursor.newer.id) : undefined;
    let lower = (anchor ?? records.length) - 1;
    while (lower >= 0 && (records[lower].kind !== "message" || !delivered.has(lower))) {
      lower -= 1;
    }
    actual = startRead({ actual, link: "live" }, read, run);
    // A page can be selected before the live frame that positions the pending gap.
    whileInFlight?.();
    const previous = whileInFlight === undefined ? beforeView : view();
    const earlier = stalled ? before : start === 0 ? undefined : token(start);
    const addedTurn = records
      .slice(start, stop)
      .some((frame, offset) => frame.kind === "message" && !delivered.has(start + offset));
    trace.push(`page [${ids[start]}, ${ids[stop] ?? "end"})`);
    actual = acceptHistoryPage(actual, read, records.slice(start, stop), earlier, replays);
    deliver(start, stop);
    if (upper !== undefined && start < stop) edges.add(upper);
    inspectJournal();
    const after = view();
    if (read.kind === "top") {
      checkTopPage(previous, after, actual.history, before, earlier, addedTurn, run);
      return;
    }
    // As `fulfills` and the proof of the exhaustive walk decide.
    const last = anchor ?? end - 1;
    const covers = start <= lower && lower < stop;
    const proved =
      lower >= 0 && (lower === last ? covers : provesPath(lower, last, (edge) => edges.has(edge)));
    const fulfilled = lower >= 0 && fulfills(lower, last, covers, (index) => delivered.has(index));
    checkGapPage(previous, after, before, earlier, proved, fulfilled, run);
  }

  return {
    replay(first: string | undefined, next?: string, tail: readonly AgentStreamFrame[] = []) {
      trace.push(`replay ${first ?? "state only"} up to ${next ?? "end"}`);
      end = next === undefined ? records.length : indexOf(next);
      const start = first === undefined ? end : indexOf(first);
      const earlier = start === 0 ? null : start === end ? "tail" : token(start);
      actual = acceptHistoryReplay(
        { ...actual, history: pauseHistory(actual, true) },
        [...records.slice(start, end), ...tail],
        earlier,
        ++replays,
        true,
        undefined
      );
      deliver(start, end);
      inspectJournal();
    },
    live(id: string) {
      trace.push(`live ${id}`);
      const index = indexOf(id);
      actual = receiveFrame(actual, records[index]);
      deliver(index, index + 1);
      end = Math.max(end, index + 1);
      inspectJournal();
    },
    read(target: string, whileInFlight?: () => void) {
      answer(enabledRead(target), `request ${target}`, whileInFlight);
    },
    /** The top read the hook issues by itself while a press reads on. */
    readOn() {
      answer(topReadDue(actual.history) ?? run.fail("no top read is due"), "read on");
    },
    stall(target: string) {
      answer(enabledRead(target), `stall ${target}`, undefined, true);
    },
    get conversation() {
      return actual.conversation;
    },
    get history() {
      return actual.history;
    },
    view,
  };
}

test("R8 a results-only page keeps the replay's position until it reaches the retained turn", () => {
  const walk = journalWalk(toolJournal("a100"), ["r22"]);
  walk.replay("u10", "r1");
  walk.replay("r40");
  expect(walk.view().gaps).toMatchObject([{ error: false, id: "a100", kind: "gap" }]);
  walk.read("a100"); // r22–r39, strictly before the replay's first result.
  expect(select(walk.view(), "a100")).toMatchObject({ read: { cursor: { before: "before:r22" } } });
  walk.read("a100"); // u10, a20, r1–r21, reaching the older turn without passing it.
  expect(walk.view().gaps).toEqual([]);
});

test("R8 the first live message positions a results-only replay's cursor", () => {
  const walk = journalWalk(toolJournal("a60"));
  walk.replay("u10", "r1");
  walk.replay("r40", "a60");
  walk.live("a60");
  expect(walk.view().gaps).toMatchObject([{ error: false, id: "a60", kind: "gap" }]);
  walk.read("a60");
  expect(walk.view().gaps).toEqual([]);
});

test("the assistant's tool calls can be fetched after their results", () => {
  const walk = journalWalk(toolJournal("a60"), ["r22"]);
  walk.replay("u10", "a20");
  walk.replay("r40", "a60", replayState);
  walk.live("a60");
  walk.read("a60");
  expect(walk.conversation.messages.map(({ id }) => id)).toEqual(["u10", "a60"]);
  walk.read("a60");
  expect(walk.conversation.messages.map(({ id }) => id)).toEqual(["u10", "a20", "a60"]);
  expect(walk.view()).toEqual({ gaps: [], top: undefined });
});

test("a live message positions a pending top read after a results-only page", () => {
  const walk = journalWalk(toolJournal("a60"), ["r22"]);
  walk.live("a20"); // The first subscription delivered a live turn but no replay.
  walk.replay("r40", "a60", replayState);
  walk.read("top");
  walk.read("top", () => {
    walk.live("a60");
    expect(walk.view().gaps).toMatchObject([{ disabled: true, id: "a60", kind: "gap" }]);
  });
  expect(walk.view()).toEqual({ gaps: [], top: undefined });
});

test("a state-only replay does not position a tail read before the next live message", () => {
  const walk = journalWalk(toolJournal("a60"));
  walk.live("a20");
  walk.replay(undefined, "a60", replayState);
  const [turn, settings, context, commands] = replayState;
  expect(walk.conversation).toMatchObject({ commands: commands.commands, context, settings, turn });
  walk.read("top", () => walk.live("a60"));
  expect(walk.view().gaps).toMatchObject([{ id: "a60", kind: "gap" }]);
  walk.read("a60"); // This answer contains a60 and proves the interval.
  expect(walk.view()).toEqual({ gaps: [], top: undefined });
});

// R1 (dispatch://LINUX-2507/comment/32508407-1ef2-47d8-802f-4cc632804ad9): a read the session
// answered adds its page and shows no error; an error shows only for a read that failed. The hook
// reads a gap that has no error by itself and stops at an error (useAgentStream.ts:441-458).
test("a page of tool results moves the gap on without an error", () => {
  const walk = journalWalk(toolJournal("a100"), ["r22"]);
  walk.replay("u10", "r1");
  walk.replay("r40");
  walk.read("a100"); // r22–r39: tool results only, new to the view.
  expect(select(walk.view(), "a100")).toMatchObject({
    error: false,
    read: { cursor: { before: "before:r22" } },
  });
  walk.read("a100");
  expect(walk.view().gaps).toEqual([]);
});

test("a page of results the view already holds closes the gap it proves, without an error", () => {
  const walk = journalWalk(toolJournal("a60"), ["r22"]);
  walk.replay("u10", "r1");
  // The view stays open while the batch's results stream live, then reconnects; the reconnect's
  // replay starts inside the batch, where the live stream stopped. Live arrival proves no edge.
  for (let index = 1; index <= 39; index += 1) walk.live(`r${index}`);
  walk.replay("r40");
  expect(select(walk.view(), "a60")).toMatchObject({ error: false, kind: "gap" });
  // The automatic read gets r22–r39, which the view holds. It proves the edges up to r40 but not
  // the one after a20, so the gap moves on without an error.
  walk.read("a60");
  expect(select(walk.view(), "a60")).toMatchObject({ error: false, kind: "gap" });
  // The gap's own control reads the rest, with no new replay, and proves the interval.
  walk.read("a60");
  expect(walk.view().gaps).toEqual([]);
});

test("a result from a disconnected replay advances the gap without proving continuity", () => {
  const walk = journalWalk(toolJournal("a60", 2), ["r1"]);
  walk.replay("u10", "a20");
  walk.replay("r1", "r2"); // This replay did not carry the missing a20.
  walk.replay("r2");
  walk.read("a60"); // The page gives only the already-held r1.
  expect(select(walk.view(), "a60")).toMatchObject({
    disabled: false,
    error: false,
    kind: "gap",
    read: { cursor: { before: "before:r1" } },
  });
  walk.read("a60");
  expect(walk.conversation.messages.map(({ id }) => id)).toEqual(["u10", "a20", "a60"]);
  expect(walk.view().gaps).toEqual([]);
});

// Review thread PRRT_kwDORFy7ds7AKJ8o (dispatch://LINUX-2507/comment/4df06745-b65a-4f87-bd33-e1382fa378a8):
// only frames one replay or one page delivered side by side prove two records adjacent. Oh My Pi
// publishes the steered U after the results the host sorts it before, so live order proves nothing.
test("review thread AKJ8o: a steered message lost in an outage keeps its line until a page delivers it", () => {
  const walk = journalWalk(toolJournal("a60", 60, true), ["r22"]);
  walk.replay("u10", "U"); // [u10, a20], earlier null.
  for (let index = 1; index <= 39; index += 1) walk.live(`r${index}`); // U is never published live.
  walk.replay("r40"); // The outage ends: [r40–r60, a60], cursor before:r40.
  walk.read("a60"); // The automatic read: r22–r39, cursor before:r22.
  expect(select(walk.view(), "a60")).toMatchObject({
    error: false,
    kind: "gap",
    read: { cursor: { before: "before:r22" } },
  });
  expect(walk.conversation.messages.map(({ id }) => id)).toEqual(["u10", "a20", "a60"]);
  walk.read("a60"); // The next automatic read: u10, a20, U, r1–r21.
  expect(walk.conversation.messages.map(({ id }) => id)).toEqual(["u10", "a20", "U", "a60"]);
  expect(walk.view().gaps).toEqual([]);
});

// Review thread PRRT_kwDORFy7ds7AKJ9w: a top read the session answered shows no error. The press
// reads on until a page adds a turn or reaches the session's first record.
test("review thread AKJ9w: a top press answered with tool results and an older cursor reads on to the turn", () => {
  const walk = journalWalk(toolJournal("a100", 40), ["r10"]);
  walk.replay("r30"); // [r30–r40, a100], cursor before:r30.
  walk.read("top"); // r10–r29 and cursor before:r10: no turn.
  expect(walk.view().top).toMatchObject({
    error: false,
    kind: "page",
    read: { cursor: { before: "before:r10" }, kind: "top" },
  });
  expect(topReadDue(walk.history)).toMatchObject({
    cursor: { before: "before:r10" },
    kind: "top",
  });
  walk.readOn(); // u10, a20, r1–r9.
  expect(walk.conversation.messages.map(({ id }) => id)).toEqual(["u10", "a20", "a100"]);
  expect(walk.view()).toEqual({ gaps: [], top: undefined });
});

test("a page that gives back the cursor it read shows the error, at the top and at a gap", () => {
  const top = journalWalk(toolJournal("a100", 40), ["r10"]);
  top.replay("r30");
  top.stall("top");
  expect(top.view().top).toMatchObject({
    error: true,
    read: { cursor: { before: "before:r30" }, kind: "top" },
  });
  expect(topReadDue(top.history)).toBeUndefined();

  const gap = journalWalk(toolJournal("a100"), ["r22"]);
  gap.replay("u10", "r1");
  gap.replay("r40");
  gap.stall("a100");
  expect(select(gap.view(), "a100")).toMatchObject({
    error: true,
    read: { cursor: { before: "before:r40" } },
  });
});

for (const witness of witnesses) {
  test(witness.name, () => {
    const trace: string[] = [];
    const run = newRun(trace);
    let state = start(
      journals["journal" in witness ? witness.journal : "turns"],
      true,
      witness.pageSize,
      ("initialTurns" in witness ? witness.initialTurns : undefined) ?? 2
    );
    let view = inspect(state, run);
    const events = witness.events.split(",");
    for (const [index, event] of events.entries()) {
      trace.push(event);
      const action = [...actions(state, view)].find((candidate) => actionName(candidate) === event);
      if (action === undefined) return run.fail(`witness event not enabled: ${event}`);
      if ("lastRead" in witness && index === events.length - 1) {
        const { gapBefore, gapEnd, topEnd } = witness.lastRead;
        expect(view?.top).toMatchObject({
          read: { cursor: { before: cursor(state.host, topEnd) }, kind: "top" },
        });
        expect(view && select(view, gapBefore)).toMatchObject({
          read: { cursor: { before: cursor(state.host, gapEnd) }, kind: "gap" },
        });
        expect(has(state.mount?.proof ?? 0, witness.provedBefore)).toBe(false);
      }
      if ("pendingTopEnd" in witness && index === events.length - 1) {
        expect(view?.top).toMatchObject({ read: { kind: "pending" } });
      }
      state = step(state, action, view, run);
      view = inspect(state, run);
      if (
        "readOn" in witness &&
        witness.readOn !== undefined &&
        index + 1 === witness.readOn.after
      ) {
        expect(view?.top).toMatchObject({ error: false, kind: "page" });
        expect(state.mount && topReadDue(state.mount.actual.history)).toMatchObject({
          cursor: { before: cursor(state.host, witness.readOn.end) },
          kind: "top",
        });
      }
      if (
        "waitingBefore" in witness &&
        action.kind === "write" &&
        `t${state.host.count}` === witness.waitingBefore
      ) {
        expect(view?.gaps).toContainEqual({ id: witness.waitingBefore, kind: "waiting" });
      }
    }
    if ("waitingTop" in witness) expect(view?.top).toEqual({ disabled: true, kind: "waiting" });
    if ("pendingTopEnd" in witness && witness.pendingTopEnd !== undefined) {
      expect(view?.top).toMatchObject({
        disabled: false,
        error: false,
        kind: "page",
        read: { cursor: { before: cursor(state.host, witness.pendingTopEnd) }, kind: "top" },
      });
    }
    if ("provedBefore" in witness && witness.provedBefore !== undefined) {
      expect(has(state.mount?.proof ?? 0, witness.provedBefore)).toBe(true);
    }
    if ("finalTurns" in witness && witness.finalTurns !== undefined) {
      const turnIds = state.mount?.actual.conversation.messages.map(({ id }) => id);
      expect(turnIds).toEqual([...witness.finalTurns]);
    }
    if ("gapBefore" in witness && witness.gapBefore !== undefined) {
      const gap = view && select(view, witness.gapBefore);
      expect(gap).toMatchObject({ disabled: false, error: false, kind: "gap" });
    }
    if ("closed" in witness) expect(view?.gaps).toEqual([]);
    expect(run.coverage).toContain(witness.outcome);
  });
}

// Compare the entire product state. Walk shortest prefixes first, so the first visit has
// enough events left to cover every suffix of later visits. Also expand fixed witness paths.
function stateKey(): (state: State) => string {
  // History and conversation are immutable and shared across many host/wire states.
  const byObject = new WeakMap<object, number>();
  const byValue = new Map<string, number>();
  function id(value: object): number {
    const cached = byObject.get(value);
    if (cached !== undefined) return cached;
    const encoded = JSON.stringify(value, (_key, part: unknown) =>
      part instanceof Set ? [...part] : part
    );
    const valueId = byValue.get(encoded) ?? byValue.size;
    byValue.set(encoded, valueId);
    byObject.set(value, valueId);
    return valueId;
  }
  return ({ host: { journal: _journal, ...host }, mount }) => {
    if (mount === undefined) return JSON.stringify(host);
    const { actual, ...wire } = mount;
    return JSON.stringify([host, wire, id(actual.history), id(actual.conversation)]);
  };
}

const profiles = [
  [turnsJournal, true, 1, 2],
  [turnsJournal, true, MAX_TURNS, 2],
  [turnsJournal, true, MAX_TURNS, 0],
  [turnsJournal, false, 1, 2],
  [turnsJournal, false, 1, 0],
  [recordsJournal, true, 1, 2],
  [recordsJournal, true, 2, 2],
  [recordsJournal, false, 1, 2],
] as const;

const profileName = (journal: Journal, pageable: boolean, pageSize: number, count: number) =>
  journal === turnsJournal
    ? `pageable=${pageable}, page size=${pageSize}, initial turns=${count}`
    : `${journal.name} journal, pageable=${pageable}, page size=${pageSize}, initial records=${count}`;

for (const [journal, pageable, pageSize, count] of profiles) {
  const profile = profileName(journal, pageable, pageSize, count);
  const bound = journal === turnsJournal ? MAX_EVENTS : MAX_RECORD_EVENTS;
  test(`exhaustive history up to ${bound} events (${profile})`, () => {
    const trace: string[] = [];
    const run = newRun(trace);
    const { coverage } = run;
    const reached = new Set<string>();
    const seen = new Set<string>();
    const key = stateKey();
    const checked = Array<number>(bound).fill(0);
    const required = pageable
      ? witnesses
          .filter(
            (witness) =>
              witness.pageSize === pageSize &&
              ("initialTurns" in witness ? witness.initialTurns : 2) === count &&
              ("journal" in witness ? witness.journal : "turns") === journal.name
          )
          .map(({ name, events }) => ({ name, path: events.split(",") }))
          .filter(({ path }) => path.length <= bound)
      : [];
    interface Branch {
      state: State;
      view: Controls | undefined;
      events: string[];
      candidates: typeof required;
    }
    const initial = start(journal, pageable, pageSize, count);
    let frontier: Branch[] = [
      { candidates: required, events: [], state: initial, view: inspect(initial, run) },
    ];
    seen.add(key(initial));
    for (let depth = 0; depth < bound; depth += 1) {
      const following: Branch[] = [];
      for (const { candidates, events, state, view } of frontier) {
        trace.length = 0;
        trace.push(...events);
        for (const action of actions(state, view)) {
          const event = actionName(action);
          const next =
            candidates.length === 0
              ? candidates
              : candidates.filter(({ path }) => path[depth] === event);
          trace.push(event);
          const updated = step(state, action, view, run);
          const updatedView = inspect(updated, run);
          checked[depth] += 1;
          for (const witness of next) {
            if (witness.path.length === trace.length) reached.add(witness.name);
          }
          if (depth + 1 < bound) {
            const id = key(updated);
            if (next.length > 0 || !seen.has(id)) {
              seen.add(id);
              following.push({
                candidates: next,
                events: [...trace],
                state: updated,
                view: updatedView,
              });
            }
          }
          trace.pop();
        }
      }
      frontier = following;
    }
    expect([...reached].sort()).toEqual(required.map(({ name }) => name).sort());
    if (pageable) {
      expect(coverage).toContain("ordinary re-arm");
      expect(coverage).toContain("unwatched turn");
      expect(coverage).toContain("replay requested by notice");
      expect(coverage).toContain("replay covered queued notice");
    } else {
      expect(coverage).not.toContain("replay requested by notice");
      expect(coverage).not.toContain("replay covered queued notice");
    }
    expect(coverage).toContain(pageable ? "nonempty cursor" : "nonempty absent");
    expect(coverage).toContain(pageable ? "nonempty null" : "empty absent");
    expect(coverage).toContain("no replay");
    expect(coverage).toContain("sleep/wake");
    expect(coverage).toContain("offline turn");
    expect(coverage).toContain("live turn");
    expect(coverage).toContain("outage without offline turns");
    if (journal === turnsJournal) {
      if (pageable && count === 0) expect(coverage).toContain("empty null");
      if (pageable && count === 2 && pageSize === MAX_TURNS) {
        expect(coverage).toContain("auto proved adjacency");
      }
      if (pageable && count === 2 && pageSize === 1) {
        expect(coverage).toContain("empty cursor");
        expect(coverage).toContain("restart restored");
        expect(coverage).toContain("restart empty");
        expect(coverage).toContain("expired request answered by fresh host");
        expect(coverage).toContain("expired direct top");
        for (const control of ["top", "inline"]) {
          for (const outcome of ["page", "duplicate", "transient", "expired"]) {
            expect(coverage).toContain(`press ${control} ${outcome}`);
            expect(coverage).toContain(`auto ${control} ${outcome}`);
          }
        }
        expect(coverage).toContain("top read on");
      }
    } else {
      expect(coverage).toContain("live frames out of host order");
      expect(coverage).toContain("steered message lost in an outage");
      expect(coverage).toContain("replay with state frames");
      expect(coverage).toContain("state-only replay");
      expect(coverage).toContain("results-only replay");
      expect(coverage).toContain("replay splits a call from its results");
      if (pageable) {
        expect(coverage).toContain("results-only page");
        expect(coverage).toContain("page splits a call from its results");
        expect(coverage).toContain("top read on");
        expect(coverage).toContain("auto top page");
        expect(coverage).toContain("auto top duplicate");
        expect(coverage).toContain("auto inline page");
        expect(coverage).toContain("auto inline duplicate");
        expect(coverage).toContain("auto proved adjacency");
      }
    }
    console.log(
      `Checked prefixes by depth, with identical suffixes reused (${profile}): ${checked.join(", ")}`
    );
  });
}

const seededPaths = [
  [17, 20],
  [113, 22],
  [271, 24],
  [577, 26],
  [1021, 27],
  [1747, 28],
  [2713, 29],
  [4093, MAX_WALK_EVENTS],
  [346946, MAX_WALK_EVENTS], // Reaches an inline page when the host starts empty.
] as const;

// The records journal's walks: each reaches an inline page, a lost steered message, live frames
// out of host order or a top press that reads on in at least one of its profiles.
const recordSeededPaths = [
  [1, MAX_WALK_EVENTS],
  [51, MAX_WALK_EVENTS],
  [77, MAX_WALK_EVENTS], // Live frames out of host order on the cursorless host.
  [82, MAX_WALK_EVENTS],
  [108, MAX_WALK_EVENTS],
  [162, MAX_WALK_EVENTS],
  [324, MAX_WALK_EVENTS],
  [341, MAX_WALK_EVENTS],
  [381, MAX_WALK_EVENTS],
] as const;

function seededIndex(seed: number): (length: number) => number {
  let bits = seed;
  return (length) => {
    // xorshift32: the action choices do not depend on Bun's test-order seed.
    bits ^= bits << 13;
    bits ^= bits >>> 17;
    bits ^= bits << 5;
    return (bits >>> 0) % length;
  };
}

for (const [journal, pageable, pageSize, count] of profiles) {
  const profile = profileName(journal, pageable, pageSize, count);
  test(`seeded history walks (${profile})`, () => {
    const coverage = new Set<string>();
    const traces: string[] = [];
    const reads: string[] = [];
    for (const [seed, length] of journal === turnsJournal ? seededPaths : recordSeededPaths) {
      const choose = seededIndex(seed);
      const trace: string[] = [];
      const traceText = () =>
        `${profile}, seed=${seed}, ${length} events\n${trace.map((event, i) => `${i + 1}. ${event}`).join("\n")}`;
      const run: Run = {
        coverage: new Set(),
        fail: (reason) => {
          throw new Error(reason);
        },
      };
      const requested: string[] = [];
      try {
        let state = start(journal, pageable, pageSize, count);
        let view = inspect(state, run);
        for (let i = 0; i < length; i += 1) {
          const enabled = [...actions(state, view)];
          const action = enabled[choose(enabled.length)];
          let event = actionName(action);
          const control =
            action.kind === "read" && view !== undefined ? select(view, action.target) : undefined;
          if (control?.kind === "page" || control?.kind === "gap") {
            event += ` [${control.read.cursor.before}]`;
            requested.push(event);
          }
          trace.push(event);
          state = step(state, action, view, run);
          view = inspect(state, run);
        }
      } catch (error) {
        throw new Error(`${traceText()}\n${error}`, { cause: error });
      }
      traces.push(traceText());
      if (requested.length > 0) reads.push(`${seed}: ${requested.join(", ")}`);
      for (const dimension of run.coverage) coverage.add(dimension);
    }
    const requireCoverage = (...dimensions: string[]) => {
      if (!dimensions.some((dimension) => coverage.has(dimension))) {
        throw new Error(`Missing ${dimensions.join(" or ")}\n${traces.join("\n\n")}`);
      }
    };
    if (pageable) {
      requireCoverage("press top page");
      requireCoverage("auto inline page", "press inline page", "auto proved adjacency");
      requireCoverage("replay requested by notice");
    } else {
      requireCoverage("nonempty absent");
      requireCoverage("ordinary re-arm");
      if (reads.length > 0) throw new Error(`Cursorless host read a page\n${traces.join("\n\n")}`);
    }
    if (journal === recordsJournal) {
      requireCoverage("live frames out of host order");
      requireCoverage("steered message lost in an outage");
      requireCoverage("results-only replay", "results-only page");
      requireCoverage("replay with state frames");
      if (pageable) {
        requireCoverage("page splits a call from its results");
        requireCoverage("top read on");
      }
    }
    console.log(`Seeded reads (${profile}): ${reads.join("; ") || "none"}`);
    console.log(`Seeded coverage (${profile}): ${[...coverage].sort().join("; ")}`);
  });
}
