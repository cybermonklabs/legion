import { expect, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";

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

// One chain, six append-only turns, two host types, and at most seven events after mounting.
// A replay can fit the ring or only its newest turn. Each host has a fixed page size.
// An outage event includes 0–2 offline writes before the next (separate) connection.
// Reads settle in one event; auto and manual reads race for the same slot as in the hook.
const MAX_TURNS = 6;
const MAX_EVENTS = 7;
const turns: Turn[] = Array.from({ length: MAX_TURNS }, (_, index) => {
  const at = index + 1;
  const id = `t${at}`;
  return {
    kind: "message",
    message: { at, id, parts: [{ text: id, type: "text" }], role: "user", streaming: false },
    seq: at,
    v: 1,
  };
});
const bit = (turn: number) => 1 << (turn - 1);
const has = (mask: number, turn: number) => (mask & bit(turn)) !== 0;

interface Host {
  readonly pageable: boolean;
  readonly pageSize: number;
  readonly count: number;
  readonly epoch: number;
  readonly ringStart: number;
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
  return {
    earlier: start === 0 ? undefined : cursor(host, start),
    end,
    frames: turns.slice(start, end),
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
}
interface State {
  readonly host: Host;
  readonly mount: Mount | undefined;
}
const freshMount: Mount = {
  actual: { conversation: EMPTY_CONVERSATION, history: EMPTY_HISTORY },
  delivered: 0,
  expired: [],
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
function controls({ actual: { conversation, history }, link }: Mount): Controls {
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

const select = (view: Controls, target: Target) =>
  target === "top" ? view.top : view.gaps.find(({ id }) => id === target);

// Oracle: only host order, delivered frames and continuity demonstrated on the wire.
// It never takes a replay count, cursor learned by the reducer, or expected gap from the view.
function oracle({ host, mount }: State, view: Controls): string | undefined {
  if (mount === undefined) return;
  const { delivered, proof } = mount;
  const shown = mount.actual.conversation.messages;
  let size = 0;
  let previous: number | undefined;
  const marks = new Map(view.gaps.map((gap) => [gap.id, gap]));
  if (marks.size !== view.gaps.length) return "duplicate inline line";
  for (let at = 1; at <= host.count; at += 1) {
    if (!has(delivered, at)) continue;
    const id = `t${at}`;
    if (shown[size]?.id !== id) return `expected retained turn ${id} at index ${size}`;
    size += 1;
    const mark = marks.get(id);
    marks.delete(id);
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
  if (marks.size !== 0) return `inline line not attached to a delivered turn: ${[...marks.keys()]}`;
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
  | { kind: "write" | "sleep" | "wake" }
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
function step(state: State, action: Action, view: Controls | undefined, run: Run): State {
  let { host, mount } = state;
  switch (action.kind) {
    case "sleep":
      return { host, mount: undefined };
    case "wake":
      run.coverage.add("sleep/wake");
      return { host, mount: freshMount };
    case "write": {
      host = { ...host, count: host.count + 1 };
      if (mount === undefined || mount.link === "down") {
        run.coverage.add("offline turn");
        return { host, mount };
      }
      const at = host.count;
      const conversation = applyFrame(mount.actual.conversation, turns[at - 1]);
      run.coverage.add("live turn");
      return {
        host,
        mount: {
          ...mount,
          actual: { conversation, history: anchorPendingGap(mount.actual.history, conversation) },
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
        host: { ...host, count: host.count + action.count },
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
        },
        mount,
      };
    case "connect":
    case "answer": {
      const actual =
        action.kind === "connect"
          ? { ...mount.actual, history: pauseHistory(mount.actual) }
          : mount.actual;
      if (action.replay === "none") {
        run.coverage.add("no replay");
        return { host, mount: { ...mount, actual, link: "waiting" } };
      }
      if (action.replay.startsWith("restore")) host = { ...host, ringStart: 0 };
      const limited = action.replay === "tail" || action.replay === "restore-tail";
      const start = Math.max(host.ringStart, limited ? host.count - 1 : 0);
      const frames = turns.slice(start, host.count);
      const earlier = !host.pageable
        ? undefined
        : start === 0
          ? null
          : cursor(host, frames.length === 0 ? "tail" : start);
      const shape = `${frames.length === 0 ? "empty" : "nonempty"} ${earlier === null ? "null" : earlier === undefined ? "absent" : "cursor"}`;
      run.coverage.add(shape);
      const replays = mount.replays + 1;
      const next = acceptHistoryReplay(actual, frames, earlier, replays, true, undefined);
      const replayed = record(
        {
          ...mount,
          actual:
            earlier === undefined
              ? { ...next, history: finishHistoryProbe(next.history, host.pageable) }
              : next,
          expired: [],
          lastStreamed: frames.length === 0 ? 0 : host.count,
          link: "live",
          replays,
        },
        start,
        host.count,
        earlier === null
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
      return { host, mount: replayed };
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
      const busy = { ...actual, history: beginHistoryPage(actual.history, read) };
      const loading = controls({ ...mount, actual: busy });
      if (
        (loading.top?.kind === "page" && !loading.top.disabled) ||
        loading.gaps.some((gap) => gap.kind === "gap" && !gap.disabled)
      ) {
        run.fail("a second history read is enabled while the first is loading");
      }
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
      const after = select(controls(mount), target);
      if (
        delivered === mount.delivered &&
        !provedEmpty &&
        !(after && "error" in after && after.error)
      ) {
        run.fail(
          `${outcome} at ${target} neither added turns, proved the interval empty, nor showed an error`
        );
      }
      if (response.kind === "expired") {
        if (read.kind === "top") {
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

// Each fixed trace must also be reached by the exhaustive walk for that host.
const witnesses = [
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
    name: "a duplicate pending tail keeps its continuation and a visible error",
    outcome: "press top duplicate",
    pageSize: 1,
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
  return { host: { count, epoch: 1, pageable, pageSize, ringStart: 0 }, mount: freshMount };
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

for (const witness of witnesses) {
  test(witness.name, () => {
    const trace: string[] = [];
    const run = newRun(trace);
    let state = start(true, witness.pageSize, "initialTurns" in witness ? witness.initialTurns : 2);
    let view = inspect(state, run);
    for (const event of witness.events.split(",")) {
      trace.push(event);
      const action = [...actions(state, view)].find((candidate) => actionName(candidate) === event);
      if (action === undefined) return run.fail(`witness event not enabled: ${event}`);
      state = step(state, action, view, run);
      view = inspect(state, run);
      if ("waitingBefore" in witness && event === "write") {
        expect(view?.gaps).toContainEqual({ id: witness.waitingBefore, kind: "waiting" });
      }
    }
    if ("waitingTop" in witness) expect(view?.top).toEqual({ disabled: true, kind: "waiting" });
    expect(run.coverage).toContain(witness.outcome);
  });
}

// Exact product-state reuse only: include all reducer data (including Sets), independent host
// and wire facts, and remaining depth. Prefixes matching a witness are always expanded.
function key(state: State, remaining: number): string {
  return JSON.stringify([remaining, state], (_key, value: unknown) =>
    value instanceof Set ? [...value] : value
  );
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
    const required = pageable
      ? witnesses
          .filter(
            (witness) =>
              witness.pageSize === pageSize &&
              ("initialTurns" in witness ? witness.initialTurns : 2) === count
          )
          .map(({ name, events }) => ({ name, path: events.split(",") }))
      : [];
    function walk(state: State, remaining: number, candidates: typeof required): void {
      const view = inspect(state, run);
      if (remaining === 0) return;
      if (candidates.length === 0) {
        const id = key(state, remaining);
        if (seen.has(id)) return;
        seen.add(id);
      }
      for (const action of actions(state, view)) {
        const event = actionName(action);
        const next =
          candidates.length === 0
            ? candidates
            : candidates.filter(({ path }) => path[trace.length] === event);
        trace.push(event);
        const updated = step(state, action, view, run);
        for (const witness of next) {
          if (witness.path.length === trace.length) reached.add(witness.name);
        }
        walk(updated, remaining - 1, next);
        trace.pop();
      }
    }
    walk(start(pageable, pageSize, count), MAX_EVENTS, required);
    expect([...reached].sort()).toEqual(required.map(({ name }) => name).sort());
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
      for (const control of ["top", "inline"]) {
        for (const outcome of ["page", "duplicate", "transient", "expired"]) {
          expect(coverage).toContain(`press ${control} ${outcome}`);
        }
      }
      expect(coverage).toContain("auto inline page");
      expect(coverage).toContain("auto inline transient");
    }
  });
}
