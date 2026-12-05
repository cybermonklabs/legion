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

// One chain, six append-only turns, two host types, and at most eight events after mounting.
// A replay can fit the ring or only its newest turn. Each host has a fixed page size.
// An outage event includes 0–2 offline writes before the next (separate) connection.
// A restarted history-capable host keeps turns without publishing them until a watch arms it.
// Reads settle in one event; auto and manual reads race for the same slot as in the hook.
const MAX_TURNS = 6;
const MAX_EVENTS = 8;
const MAX_WALK_EVENTS = 30;
function turnFrame(id: string, at: number): Turn {
  return {
    kind: "message",
    message: { at, id, parts: [{ text: id, type: "text" }], role: "user", streaming: false },
    seq: AGENT_STREAM_TRANSCRIPT_SEQ,
    v: 1,
  };
}

const turns = Array.from({ length: MAX_TURNS }, (_, index) =>
  turnFrame(`t${index + 1}`, index + 1)
);
// Processes number frames in disjoint ranges; the attachment itself takes the first number.
const sequence = (epoch: number, turn: number) => epoch * (MAX_TURNS + 1) + turn;
// Epoch 1 is the initial publisher. Every event in a walk can restart it.
const streamTurns = Array.from({ length: MAX_WALK_EVENTS + 2 }, (_, epoch) =>
  turns.map((turn, index) => ({ ...turn, seq: sequence(epoch, index + 1) }))
);
const bit = (turn: number) => 1 << (turn - 1);
const has = (mask: number, turn: number) => (mask & bit(turn)) !== 0;

interface Host {
  readonly pageable: boolean;
  readonly pageSize: number;
  readonly count: number;
  readonly epoch: number;
  readonly ringStart: number;
  readonly watched: boolean;
  readonly unwatchedThrough?: number;
}

function append(host: Host, count: number): Host {
  if (count === 0) return host;
  const end = host.count + count;
  return host.watched
    ? { ...host, count: end }
    : { ...host, count: end, unwatchedThrough: sequence(host.epoch, end) };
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
  const ring = streamTurns[host.epoch];
  const fromRing = Math.max(start, host.ringStart);
  const frames =
    fromRing === start ? ring.slice(start, end) : turns.slice(start, Math.min(end, fromRing));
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
type Target = "top" | `t${number}`;
interface Mount {
  readonly actual: Transcript;
  readonly replays: number;
  readonly link: Link;
  readonly delivered: number;
  /** Bit 1 proves the start; each later bit proves adjacency to the preceding turn. */
  readonly proof: number;
  readonly lastStreamed: number;
  readonly expired: readonly Target[];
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
  lastStreamed: 0,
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

const select = (view: Controls, target: string) =>
  target === "top" ? view.top : view.gaps.find(({ id }) => id === target);

// Oracle: only host order, delivered frames and continuity demonstrated on the wire.
// It never takes a replay count, cursor learned by the reducer, or expected gap from the view.
function oracle({ host, mount }: State, view: Controls): string | undefined {
  if (mount === undefined) return;
  const { delivered, proof } = mount;
  const shown = mount.actual.conversation.messages;
  let size = 0;
  let previous: number | undefined;
  let matchedMarks = 0;
  for (let at = 1; at <= host.count; at += 1) {
    if (!has(delivered, at)) continue;
    const id = `t${at}`;
    if (shown[size]?.id !== id) return `expected retained turn ${id} at index ${size}`;
    size += 1;
    let mark: Controls["gaps"][number] | undefined;
    for (const gap of view.gaps) {
      if (gap.id !== id) continue;
      if (mark !== undefined) return "duplicate inline line";
      mark = gap;
      matchedMarks += 1;
    }
    if (previous !== undefined && previous !== at - 1) {
      if (mark === undefined)
        return `actual hole between t${previous} and ${id} has no inline line`;
      // Every answered replay on the pageable host supplies a cursor if its suffix leaves a hole.
      if (mount.link === "live") {
        if (host.pageable && (mark.kind !== "gap" || mark.disabled)) {
          return `actual hole before ${id} has no enabled inline control after the replay`;
        }
        if (!host.pageable && mark.kind !== "unavailable") {
          return `actual hole before ${id} has no unavailable notice from the cursorless host`;
        }
      }
    }
    if (mark !== undefined && (previous === undefined || has(proof, at))) {
      return `inline line before ${id} remains after continuity was proved`;
    }
    if (previous === undefined) {
      if (at > 1 && view.top === undefined)
        return `older turns exist before ${id}, but no top line`;
      if (at > 1 && mount.link === "live" && host.pageable && view.top?.kind !== "page") {
        return `older turns exist before ${id}, but the host's replay left no top control`;
      }
      if (at === 1 && has(proof, 1) && view.top !== undefined) {
        return "top control at the proven first turn";
      }
    }
    previous = at;
  }
  if (shown.length !== size) return "extra or duplicate turn";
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
  | { kind: "write" | "sleep" | "wake" | "re-arm" }
  | { kind: "drop"; count: number }
  | { kind: "restart"; restored: boolean }
  | { kind: "connect"; replay: Replay | "none" }
  | { kind: "answer"; replay: Replay }
  | { kind: "read"; source: "press" | "auto"; target: Target; transient: boolean };

function* actions({ host, mount }: State, view: Controls | undefined): Iterable<Action> {
  if (host.count < MAX_TURNS) yield { kind: "write" };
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
    for (let count = 0; count <= 2 && host.count + count <= MAX_TURNS; count += 1) {
      yield { count, kind: "drop" };
    }
  }
  if (view === undefined) return;
  const auto = view.gaps.find((gap) => gap.kind === "gap" && !gap.disabled && !gap.error);
  if (auto !== undefined) {
    yield { kind: "read", source: "auto", target: auto.id as Target, transient: false };
    if (auto.kind === "gap" && auto.read.cursor.before.startsWith(`${host.epoch}:`)) {
      yield { kind: "read", source: "auto", target: auto.id as Target, transient: true };
    }
  }
  for (const target of ["top", ...view.gaps.map(({ id }) => id)] as Target[]) {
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

function provesPath(first: number, last: number, hasEdge: (edge: number) => boolean): boolean {
  for (let edge = first + 1; edge <= last; edge += 1) {
    if (!hasEdge(edge)) return false;
  }
  return true;
}

const hasError = (control: Controls["top"] | Controls["gaps"][number]) =>
  (control?.kind === "page" || control?.kind === "gap") && control.error;

function checkGapPage(
  previous: Controls,
  after: Controls,
  requested: string,
  earlier: string | undefined,
  closed: boolean,
  run: Run
) {
  const advanced = earlier !== undefined && earlier !== requested;
  const visible = [after.top, ...after.gaps];
  if (!advanced && !closed) {
    if (
      !visible.some(
        (control) =>
          (control?.kind === "page" || control?.kind === "gap") &&
          control.error &&
          control.read.cursor.before === requested
      )
    ) {
      run.fail(
        `gap page at ${requested} neither proved closure nor showed an error for a dead cursor`
      );
    }
    return;
  }

  const keptOtherError = (control: Controls["top"] | Controls["gaps"][number], before: string) =>
    before !== requested &&
    (control?.kind === "page" || control?.kind === "gap") &&
    control.error &&
    control.read.cursor.before === before;
  if (
    after.top?.kind === "page" &&
    after.top.error &&
    !keptOtherError(previous.top, after.top.read.cursor.before)
  ) {
    run.fail(`gap page at ${requested} introduced a top error`);
  }
  for (const gap of after.gaps) {
    if (
      gap.kind === "gap" &&
      gap.error &&
      !keptOtherError(select(previous, gap.id), gap.read.cursor.before)
    ) {
      run.fail(`gap page at ${requested} left an error before ${gap.id}`);
    }
  }
  if (
    !closed &&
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

function receiveFrame(actual: Transcript, frame: AgentStreamFrame): Transcript {
  const conversation = applyFrame(actual.conversation, frame);
  const history =
    conversation.messages === actual.conversation.messages
      ? actual.history
      : anchorPendingGap(actual.history, conversation);
  return { conversation, history };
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
    lastStreamed: 0,
    link: "waiting",
  };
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
      host = append(host, 1);
      if (mount === undefined || mount.link === "down") {
        run.coverage.add("offline turn");
        return { host, mount };
      }
      if (!host.watched) {
        run.coverage.add("unwatched turn");
        return { host, mount };
      }
      const at = host.count;
      run.coverage.add("live turn");
      return {
        host,
        mount: {
          ...mount,
          actual: receiveFrame(mount.actual, streamTurns[host.epoch][at - 1]),
          delivered: mount.delivered | bit(at),
          lastStreamed: at,
          proof: at > 1 && mount.lastStreamed === at - 1 ? mount.proof | bit(at) : mount.proof,
        },
      };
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
          lastStreamed: 0,
          link: "down",
        },
      };
    case "restart":
      if (mount.link === "live") run.coverage.add(actionName(action));
      // The new publisher does not push a replay to an already open subscription.
      return {
        host: {
          ...host,
          epoch: host.epoch + 1,
          ringStart: action.restored ? 0 : host.count,
          unwatchedThrough: host.pageable ? sequence(host.epoch + 1, 0) : undefined,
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
      const frames = streamTurns[host.epoch].slice(start, host.count);
      const earlier = !host.pageable
        ? undefined
        : start === 0
          ? null
          : cursor(host, frames.length === 0 ? "tail" : start);
      const reply: AgentStreamReplay = {
        frames,
        session_id: "model",
        v: 1,
        ...(earlier === undefined ? {} : { earlier }),
        ...(host.unwatchedThrough === undefined ? {} : { unwatchedThrough: host.unwatchedThrough }),
      };
      const shape = `${frames.length === 0 ? "empty" : "nonempty"} ${earlier === null ? "null" : earlier === undefined ? "absent" : "cursor"}`;
      run.coverage.add(shape);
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
          lastStreamed: frames.length === 0 ? 0 : host.count,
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
      const control = select(view, target);
      if ((control?.kind !== "page" && control?.kind !== "gap") || control.disabled) {
        return run.fail(`no enabled control at ${target}`);
      }
      const { read } = control;
      const { actual, delivered, proof, replays } = mount;
      const busy = startRead(mount, read, run);
      const response = page(host, read.cursor.before, action.transient);
      let resubscribe = false;
      let provedEmpty = false;
      if (response.kind === "page") {
        const { earlier, end, frames, start, upperEdge } = response;
        mount = record(
          { ...mount, actual: acceptHistoryPage(busy, read, frames, earlier, replays) },
          start,
          end,
          start === 0,
          upperEdge
        );
        if (mount.expired.includes(target)) {
          mount = { ...mount, expired: mount.expired.filter((expired) => expired !== target) };
        }
        // The requested interval can already be empty. A successful reply that proves it
        // empty must clear its line rather than leave a permanent "Could not load" error.
        const gap = read.kind === "gap" ? read.cursor.newer.id : target;
        const edge = gap === "top" ? 1 : Number(gap.slice(1));
        provedEmpty = !has(proof, edge) && has(mount.proof, edge) && has(mount.delivered, edge);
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
      if (read.kind !== "top" && response.kind === "page") {
        // The visible anchor selects the interval. The host ledger, not the cursor's
        // metadata, tells whether every edge back to the preceding retained turn is proved.
        const upper = read.kind === "gap" ? Number(read.cursor.newer.id.slice(1)) : host.count;
        let lower = read.kind === "gap" ? upper - 1 : upper;
        while (lower > 0 && !has(delivered, lower)) lower -= 1;
        const pageProof = mount.proof;
        const closed =
          lower > 0 &&
          has(mount.delivered, upper) &&
          (lower === upper
            ? response.start < lower && lower <= response.end
            : provesPath(lower, upper, (edge) => has(pageProof, edge)));
        checkGapPage(view, afterView, read.cursor.before, response.earlier, closed, run);
      } else if (delivered === mount.delivered && !provedEmpty) {
        if (!hasError(after)) run.fail(`${outcome} at ${target} showed no retry error`);
        if (response.kind === "page") {
          if (
            after?.kind !== "page" ||
            after.read.kind !== "top" ||
            after.read.cursor.before !== (response.earlier ?? read.cursor.before)
          ) {
            run.fail(`duplicate direct top page at ${read.cursor.before} lost its retry cursor`);
          }
          run.coverage.add("duplicate direct top kept its retry");
        }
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
          lastStreamed: 0,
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
      "connect tail,drop +1,connect tail,restart empty,press top,answer tail,press top,press top",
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
    events: "connect tail,drop +0,restart empty,connect ring,press top,press top,press top",
    name: "R4 expired top, empty tail already delivered",
    outcome: "press top page",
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
  {
    events: "connect tail,drop +1,connect none,write,drop +0",
    initialTurns: 0,
    name: "the first live turn after an empty replay and an outage has a waiting top",
    outcome: "live turn",
    pageSize: MAX_TURNS,
    waitingTop: true,
  },
] as const;

function start(pageable: boolean, pageSize: number, count: number): State {
  return {
    // The initial publisher has already been armed; only its replay carries the watermark.
    host: {
      count,
      epoch: 1,
      pageable,
      pageSize,
      ringStart: 0,
      watched: true,
      ...(pageable && { unwatchedThrough: sequence(1, 0) }),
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

type ToolResult = Extract<AgentStreamFrame, { kind: "tool-result" }>;
type JournalRecord = Turn | ToolResult;

function toolJournal(nextId: "a60" | "a100", resultCount = 60): readonly JournalRecord[] {
  const user = turnFrame("u10", 10_000);
  const caller = turnFrame("a20", 20_000);
  const next = turnFrame(nextId, Number(nextId.slice(1)) * 1_000);
  const results = Array.from(
    { length: resultCount },
    (_, index): ToolResult => ({
      kind: "tool-result",
      result: {
        at: caller.message.at + index + 1,
        isError: false,
        output: `output ${index + 1}`,
        toolCallId: `r${index + 1}`,
        toolName: "read",
      },
      seq: caller.message.at + index + 1,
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
    ...results,
    { ...next, message: { ...next.message, role: "assistant" }, seq: next.message.at },
  ];
}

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
  // An edge at i proves that records i-1 and i are consecutive on the wire. Seeing
  // both records in different replies is not enough. State frames prove no such edge.
  const edges = new Set<number>();
  let actual = freshMount.actual;
  let replays = 0;
  let end = 0;
  let streamedEnd: number | undefined;

  const view = () => controls({ actual, link: "live" });
  function inspectJournal() {
    const turns: Turn["message"][] = [];
    const results: Record<string, ToolResult["result"]> = {};
    const { gaps } = view();
    let previous: number | undefined;
    for (const [index, frame] of records.entries()) {
      if (!delivered.has(index)) continue;
      if (frame.kind === "tool-result") {
        results[frame.result.toolCallId] = frame.result;
        continue;
      }
      turns.push(frame.message);
      if (previous !== undefined) {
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
    expect(actual.conversation.messages).toEqual(turns);
    expect(actual.conversation.results).toEqual(results);
  }

  function deliver(start: number, end: number) {
    for (let i = start; i < end; i += 1) {
      delivered.add(i);
      if (i > start) edges.add(i);
    }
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
      streamedEnd = start < end ? end : undefined;
      inspectJournal();
    },
    live(id: string) {
      trace.push(`live ${id}`);
      const index = indexOf(id);
      actual = receiveFrame(actual, records[index]);
      deliver(index, index + 1);
      if (streamedEnd === index) edges.add(index);
      end = index + 1;
      streamedEnd = end;
      inspectJournal();
    },

    read(target: string, whileInFlight?: () => void) {
      const beforeView = view();
      const control = select(beforeView, target);
      if ((control?.kind !== "page" && control?.kind !== "gap") || control.disabled) {
        return run.fail(`no enabled control at ${target}`);
      }
      const { read } = control;
      const { before } = read.cursor;
      trace.push(`request ${target} [${before}]`);
      const upper = beforeIndex.get(before);
      const stop = before === "tail" ? end : (upper ?? run.fail(`unknown cursor ${before}`));
      const start = pageStarts.reduce((previous, cut) => (cut < stop ? cut : previous), 0);
      const anchor = read.kind === "gap" ? indexOf(read.cursor.newer.id) : undefined;
      let lower = (anchor ?? records.length) - 1;
      while (lower >= 0 && (records[lower].kind !== "message" || !delivered.has(lower))) {
        lower -= 1;
      }
      actual = startRead({ actual, link: "live" }, read, run);
      // A page can be selected before the live frame that positions the pending gap.
      whileInFlight?.();
      const previous = whileInFlight === undefined ? beforeView : view();
      const earlier = start === 0 ? undefined : token(start);
      trace.push(`page [${ids[start]}, ${ids[stop] ?? "end"})`);
      actual = acceptHistoryPage(actual, read, records.slice(start, stop), earlier, replays);
      deliver(start, stop);
      if (upper !== undefined && start < stop) edges.add(upper);
      inspectJournal();
      if (read.kind !== "top") {
        const last = anchor ?? end - 1;
        const closed =
          lower >= 0 &&
          delivered.has(last) &&
          (lower === last
            ? start <= lower && lower < stop
            : provesPath(lower, last, (edge) => edges.has(edge)));
        checkGapPage(previous, view(), before, earlier, closed, run);
      }
    },
    get conversation() {
      return actual.conversation;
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
  // replay starts inside the batch, where the live stream stopped, so the wire proves no edge there.
  for (let index = 1; index <= 39; index += 1) walk.live(`r${index}`);
  walk.replay("r40");
  expect(select(walk.view(), "a60")).toMatchObject({ error: false, kind: "gap" });
  // The automatic read gets r22–r39, which the view holds, and proves the edge before r40.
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

for (const witness of witnesses) {
  test(witness.name, () => {
    const trace: string[] = [];
    const run = newRun(trace);
    let state = start(true, witness.pageSize, "initialTurns" in witness ? witness.initialTurns : 2);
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
        "waitingBefore" in witness &&
        action.kind === "write" &&
        `t${state.host.count}` === witness.waitingBefore
      ) {
        expect(view?.gaps).toContainEqual({ id: witness.waitingBefore, kind: "waiting" });
      }
    }
    if ("waitingTop" in witness) expect(view?.top).toEqual({ disabled: true, kind: "waiting" });
    if ("pendingTopEnd" in witness) {
      expect(view?.top).toMatchObject({
        disabled: false,
        error: false,
        kind: "page",
        read: { cursor: { before: cursor(state.host, witness.pendingTopEnd) }, kind: "top" },
      });
    }
    if ("provedBefore" in witness) {
      expect(has(state.mount?.proof ?? 0, witness.provedBefore)).toBe(true);
    }
    if ("finalTurns" in witness) {
      const turnIds = state.mount?.actual.conversation.messages.map(({ id }) => id);
      expect(turnIds).toEqual([...witness.finalTurns]);
    }
    if ("gapBefore" in witness) {
      const gap = view && select(view, witness.gapBefore);
      expect(gap).toMatchObject({ disabled: false, error: false, kind: "gap" });
    }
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
  return ({ host, mount }) => {
    if (mount === undefined) return JSON.stringify(host);
    const { actual, ...wire } = mount;
    return JSON.stringify([host, wire, id(actual.history), id(actual.conversation)]);
  };
}

for (const [pageable, pageSize, count] of [
  [true, 1, 2],
  [true, MAX_TURNS, 2],
  [true, MAX_TURNS, 0],
  [false, 1, 2],
  [false, 1, 0],
] as const) {
  test(`exhaustive history up to ${MAX_EVENTS} events (pageable=${pageable}, page size=${pageSize}, initial turns=${count})`, () => {
    const trace: string[] = [];
    const run = newRun(trace);
    const { coverage } = run;
    const reached = new Set<string>();
    const seen = new Set<string>();
    const key = stateKey();
    const checked = Array<number>(MAX_EVENTS).fill(0);
    const required = pageable
      ? witnesses
          .filter(
            (witness) =>
              witness.pageSize === pageSize &&
              ("initialTurns" in witness ? witness.initialTurns : 2) === count
          )
          .map(({ name, events }) => ({ name, path: events.split(",") }))
          .filter(({ path }) => path.length <= MAX_EVENTS)
      : [];
    interface Branch {
      state: State;
      view: Controls | undefined;
      events: string[];
      candidates: typeof required;
    }
    const initial = start(pageable, pageSize, count);
    let frontier: Branch[] = [
      { candidates: required, events: [], state: initial, view: inspect(initial, run) },
    ];
    seen.add(key(initial));
    for (let depth = 0; depth < MAX_EVENTS; depth += 1) {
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
          if (depth + 1 < MAX_EVENTS) {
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
    if (pageable && count === 0) expect(coverage).toContain("empty null");
    if (pageable && count === 2 && pageSize === MAX_TURNS) {
      expect(coverage).toContain("auto proved adjacency");
    }
    if (pageable && count === 2 && pageSize === 1) {
      expect(coverage).toContain("empty cursor");
      expect(coverage).toContain("restart restored");
      expect(coverage).toContain("restart empty");
      expect(coverage).toContain("expired request answered by fresh host");
      expect(coverage).toContain("duplicate direct top kept its retry");
      expect(coverage).toContain("expired direct top");
      for (const control of ["top", "inline"]) {
        for (const outcome of ["page", "duplicate", "transient", "expired"]) {
          expect(coverage).toContain(`press ${control} ${outcome}`);
        }
      }
      expect(coverage).toContain("auto inline page");
      expect(coverage).toContain("auto inline transient");
    }
    console.log(
      `Checked prefixes by depth, with identical suffixes reused (pageable=${pageable}, page size=${pageSize}, initial turns=${count}): ${checked.join(", ")}`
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

for (const [pageable, pageSize, count] of [
  [true, 1, 2],
  [true, MAX_TURNS, 2],
  [true, MAX_TURNS, 0],
  [false, 1, 2],
  [false, 1, 0],
] as const) {
  const profile = `pageable=${pageable}, page size=${pageSize}, initial turns=${count}`;
  test(`seeded history walks (${profile})`, () => {
    const coverage = new Set<string>();
    const traces: string[] = [];
    const reads: string[] = [];
    for (const [seed, length] of seededPaths) {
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
        let state = start(pageable, pageSize, count);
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
    console.log(`Seeded reads (${profile}): ${reads.join("; ") || "none"}`);
  });
}
