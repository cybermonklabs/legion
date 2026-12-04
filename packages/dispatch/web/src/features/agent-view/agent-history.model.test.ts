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
type Turn = Extract<AgentStreamFrame, { kind: "message" }>;
type Transcript = Parameters<typeof acceptHistoryReplay>[0];

/** Mulberry32, as in stored-reading.test.ts. */
function seededRandom(seed: number): () => number {
  let state = seed >>> 0;
  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let mixed = Math.imul(state ^ (state >>> 15), state | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return ((mixed ^ (mixed >>> 14)) >>> 0) / 2 ** 32;
  };
}

/** Only the host can interpret a cursor. An empty failed restore signs the current tail,
 * not a position inferred from the view. The tail bound is resolved when the page is read. */
class Host {
  readonly turns: Turn[] = [];
  readonly #tokens = new Map<string, { epoch: number; upper: number | "tail" }>();
  readonly #epochTokens = new Map<number | "tail", string>();
  #epoch = 1;
  #ringStart = 0;

  constructor(readonly pageable: boolean) {}

  write(): Turn {
    const at = this.turns.length + 1;
    const id = `t${at}`;
    const turn: Turn = {
      kind: "message",
      message: { at, id, parts: [{ text: id, type: "text" }], role: "user", streaming: false },
      seq: at,
      v: 1,
    };
    this.turns.push(turn);
    return turn;
  }

  restart(): void {
    this.#epoch += 1;
    this.#epochTokens.clear();
    this.#ringStart = this.turns.length;
  }

  restore(): void {
    this.#ringStart = 0;
  }

  #token(upper: number | "tail"): string {
    // Deterministic within one host epoch, just as the publisher signs a boundary.
    const existing = this.#epochTokens.get(upper);
    if (existing !== undefined) return existing;
    const token = `host-${this.#epoch}-cursor-${this.#tokens.size + 1}`;
    this.#epochTokens.set(upper, token);
    this.#tokens.set(token, { epoch: this.#epoch, upper });
    return token;
  }

  replay(limit: number) {
    const start = Math.max(this.#ringStart, this.turns.length - limit);
    const frames = this.turns.slice(start);
    const earlier = !this.pageable
      ? undefined
      : start === 0
        ? null
        : this.#token(frames.length === 0 ? "tail" : start);
    return { earlier, frames };
  }

  page(token: string, limit: number, fail: boolean) {
    if (!this.pageable) return { kind: "unsupported" } as const;
    const cursor = this.#tokens.get(token);
    if (cursor?.epoch !== this.#epoch) return { kind: "expired" } as const;
    // A later page can read the transcript even if the earlier restore did not read it.
    if (fail) return { kind: "transient" } as const;
    const end = cursor.upper === "tail" ? this.turns.length : cursor.upper;
    const start = Math.max(0, end - limit);
    return {
      earlier: start === 0 ? undefined : this.#token(start),
      frames: this.turns.slice(start, end),
      kind: "page",
    } as const;
  }
}

// Translate exactly the top and gap controls that useAgentStream exposes. Only this side reads
// reducer state. The oracle uses the host transcript and which frames reached this mount.
function controls({ history }: Transcript, connected: boolean) {
  const disabled =
    !connected ||
    history.beforeReplay !== undefined ||
    history.top.kind === "loading" ||
    history.loadingGap !== undefined ||
    history.top.kind === "probe";
  // Both negative-control revisions predate the selector. Read their actual top state
  // so the same test fails on the rendered controls rather than on a missing export.
  const legacyTop = () => {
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
  };
  const top =
    reducer.historyTopControl === undefined ? legacyTop() : reducer.historyTopControl(history);
  const control = top?.kind === "page" ? { ...top, disabled } : top;
  const gaps = history.gaps.map((gap) => ({
    beforeMessageId: gap.newer.id,
    ...(gap.kind === "unavailable"
      ? { kind: gap.kind }
      : {
          disabled,
          error: gap.error,
          kind: gap.kind,
          read: { cursor: gap, kind: "gap" } satisfies HistoryPageRead,
        }),
  }));
  return { control, gaps };
}

interface MountedView {
  actual: Transcript;
  readonly delivered: Set<string>;
  replays: number;
}

function generateSequence(seed: number, exercised: Set<string>): string {
  const random = seededRandom(seed);
  const int = (min: number, max: number) => min + Math.floor(random() * (max - min + 1));
  const variant = seed % 6;
  const host = new Host(variant !== 2);
  const trace: string[] = [];
  let view: MountedView | undefined;
  let connected = false;
  let waiting = true;
  let lastReplayLimit = 0;

  function failure(detail: string): Error {
    const steps = trace.map((step, i) => `${i + 1}. ${step}`).join("\n");
    return new Error(`R1 seed=${seed}: ${detail}\n${steps}`);
  }
  function mounted(): MountedView {
    if (view === undefined) throw failure("generator needs a mounted view");
    return view;
  }
  function shown() {
    return host.turns.filter(({ message }) => view?.delivered.has(message.id));
  }
  function missing() {
    const gaps: Turn[] = [];
    let seen = false;
    let skipped = false;
    for (const turn of host.turns) {
      if (view?.delivered.has(turn.message.id)) {
        if (skipped) gaps.push(turn);
        seen = true;
        skipped = false;
      } else if (seen) {
        skipped = true;
      }
    }
    return gaps;
  }
  function topLine() {
    // The responder alone supplies no initial replay or cursor to act on.
    const first = host.turns[0];
    if (view === undefined || view.replays === 0 || first === undefined) return undefined;
    if (!host.pageable) return "unavailable";
    return view.delivered.has(first.message.id) ? undefined : "page";
  }
  function check(label: string): void {
    trace.push(label);
    if (view === undefined) return;
    const ids = view.actual.conversation.messages.map(({ id }) => id);
    const expected = shown().map(({ message }) => message.id);
    // This also checks deduplication, retention within one mount, and delivery of new turns.
    if (ids.join() !== expected.join()) {
      throw failure(`shown turns should be [${expected}], got [${ids}]`);
    }
    const { control, gaps } = controls(view.actual, connected);
    const expectedGaps = missing().map(({ message }) => message.id);
    const actualGaps = gaps.map(({ beforeMessageId }) => beforeMessageId).sort();
    if (actualGaps.join() !== expectedGaps.sort().join()) {
      throw failure(`inline lines should be before [${expectedGaps}], got [${actualGaps}]`);
    }
    const gapKind = host.pageable ? "gap" : "unavailable";
    for (const gap of gaps) {
      if (gap.kind !== gapKind) {
        throw failure(`inline line before ${gap.beforeMessageId} should be ${gapKind}`);
      }
      if (gap.kind === "gap" && gap.disabled !== waiting) {
        throw failure(
          `inline paging before ${gap.beforeMessageId} should be ${waiting ? "disabled" : "enabled"}`
        );
      }
    }
    const line = topLine();
    if (control?.kind !== line) {
      throw failure(`top line should be ${line ?? "absent"}, got ${control?.kind ?? "absent"}`);
    }
    if (control?.kind === "page" && control.disabled !== waiting) {
      throw failure(`top paging should be ${waiting ? "disabled" : "enabled"}`);
    }
  }
  function mount(label: string): void {
    view = {
      actual: { conversation: EMPTY_CONVERSATION, history: EMPTY_HISTORY },
      delivered: new Set(),
      replays: 0,
    };
    check(label);
  }
  function disconnect(label: string): void {
    connected = false;
    waiting = true;
    if (view !== undefined) view.actual = { ...view.actual, history: pauseHistory(view.actual) };
    check(label);
  }
  function write(count: number): void {
    for (let i = 0; i < count; i += 1) {
      const frame = host.write();
      if (connected && view !== undefined) {
        const conversation = applyFrame(view.actual.conversation, frame);
        view.actual = {
          conversation,
          history: anchorPendingGap(view.actual.history, conversation),
        };
        view.delivered.add(frame.message.id);
        exercised.add(view.replays === 0 ? "turn before first replay" : "live turn");
      } else {
        exercised.add("offline turn");
      }
      check(`write ${frame.message.id} ${connected ? "on stream" : "offline"}`);
    }
  }
  function delivered(current: MountedView, frames: readonly Turn[]): void {
    for (const { message } of frames) current.delivered.add(message.id);
  }
  function replay(limit: number): void {
    const current = mounted();
    lastReplayLimit = limit;
    connected = true;
    waiting = false;
    current.actual = { ...current.actual, history: pauseHistory(current.actual) };
    const { earlier, frames } = host.replay(limit);
    current.replays += 1;
    current.actual = acceptHistoryReplay(
      current.actual,
      frames,
      earlier,
      current.replays,
      true,
      undefined
    );
    if (earlier === undefined) {
      current.actual = {
        ...current.actual,
        history: finishHistoryProbe(current.actual.history, host.pageable),
      };
      if (!host.pageable) exercised.add("unsupported probe");
    }
    delivered(current, frames);
    const cursor = earlier === null ? "null" : earlier === undefined ? "absent" : "cursor";
    const shape = `${frames.length === 0 ? "empty" : "frames"} replay ${cursor}`;
    exercised.add(shape);
    check(`${shape} [${frames.map(({ message }) => message.id)}] earlier=${earlier}`);
  }
  function restart(restore: boolean): void {
    disconnect("Claude restart");
    host.restart();
    if (restore) host.restore();
    if (host.pageable) exercised.add(restore ? "restore succeeds" : "restore fails");
    replay(Math.max(1, host.turns.length));
  }
  function press(target: string, limit: number, transient = false): void {
    const current = mounted();
    const before = controls(current.actual, connected);
    const requested =
      target === "top" ? before.control : before.gaps.find((gap) => gap.beforeMessageId === target);
    if (requested === undefined || requested.kind === "unavailable" || requested.disabled) {
      throw failure(`no enabled paging control at ${target}`);
    }
    const { read } = requested;
    const history = current.actual.history;
    const beforeCount = current.delivered.size;
    current.actual = { ...current.actual, history: beginHistoryPage(history, read) };
    const busy = controls(current.actual, connected);
    if (
      (busy.control?.kind === "page" && !busy.control.disabled) ||
      busy.gaps.some((gap) => gap.kind === "gap" && !gap.disabled)
    ) {
      throw failure(`only one history request can run while ${target} is loading`);
    }
    const reply = host.page(read.cursor.before, limit, transient);
    exercised.add(reply.kind);
    trace.push(`press ${target} before=${read.cursor.before} limit=${limit}: ${reply.kind}`);
    let resubscribe = false;
    if (reply.kind === "page") {
      current.actual = acceptHistoryPage(
        current.actual,
        read,
        reply.frames,
        reply.earlier,
        current.replays
      );
      delivered(current, reply.frames);
      if (current.delivered.size === beforeCount) exercised.add("duplicate page");
    } else {
      const rejected = rejectHistoryPage(
        history,
        read,
        reply.kind !== "transient",
        current.replays
      );
      current.actual = {
        ...current.actual,
        history: anchorPendingGap(rejected.history, current.actual.conversation),
      };
      resubscribe = rejected.resubscribe;
    }
    const after = controls(current.actual, connected);
    const result =
      target === "top" ? after.control : after.gaps.find((gap) => gap.beforeMessageId === target);
    if (current.delivered.size === beforeCount && !(result && "error" in result && result.error)) {
      throw failure(`completed press at ${target} must add a turn or show an error`);
    }
    check(
      reply.kind === "page"
        ? `page [${reply.frames.map(({ message }) => message.id)}] earlier=${reply.earlier}`
        : "page failure"
    );
    if (resubscribe) {
      // The publisher can still fail its restore on this watch. Repeat the same host replay,
      // rather than synthesizing a cursor from the rejected control.
      replay(lastReplayLimit);
    }
  }
  function outage(replayLimit?: number): void {
    disconnect("socket drops");
    const appended = int(3, 5);
    write(appended);
    replay(replayLimit ?? int(1, appended - 1));
    exercised.add("reconnect");
  }

  if (variant !== 3) {
    const initialTurns = int(6, 9);
    write(seed === 0 ? 2 : initialTurns);
  }
  mount("mount empty view");
  switch (variant) {
    case 0: {
      // The responder answers, but the initial replay never arrives. A later replay is
      // disjoint from the first live turn, so both ways into the same gap must be usable.
      connected = true;
      mounted().actual = { ...mounted().actual, history: pauseHistory(mounted().actual) };
      check("responder without first replay");
      const firstLive = host.turns.length;
      write(1);
      disconnect("socket drops before its first replay");
      const appended = int(3, 5);
      const tail = int(1, appended - 1);
      write(seed === 0 ? 3 : appended);
      replay(seed === 0 ? 2 : Math.min(tail, appended - 2));
      exercised.add("reconnect");
      if (seed !== 0) {
        // Leave at least one missing turn, then take the next page from the top
        // instead of restarting the gap's original cursor.
        const edge = missing()[0];
        press(edge.message.id, 1);
        if (missing()[0] !== host.turns[host.turns.indexOf(edge) - 1]) {
          throw failure("partial page did not move the gap to the first fetched turn");
        }
        exercised.add("gap-first partial page");
      }
      press("top", host.turns.indexOf(missing()[0]) - firstLive);
      exercised.add("top walks the gap");
      if (missing().length !== 0 || shown()[0] !== host.turns[firstLive]) {
        throw failure("top press did not finish the gap at the held turn");
      }
      press("top", host.turns.length);
      if (shown().length !== host.turns.length) throw failure("top walk stopped before the start");
      break;
    }
    case 1:
      restart(false);
      host.restore();
      replay(2);
      // Same host, but a normal replay gives an earlier top that is still not the first turn.
      replay(4);
      press("top", 2, true);
      press("top", 2);
      break;
    case 2:
      // A legacy publisher has no transcript reader. Its new ring is empty, but the host
      // transcript still contains the turns from before it restarted.
      restart(false);
      write(1);
      outage();
      break;
    case 3:
      replay(1);
      write(1);
      break;
    case 4: {
      replay(2);
      outage(1);
      // This page shrinks the inline gap without closing it.
      press(missing()[0].message.id, 1);
      outage();
      const targets = missing().map(({ message }) => message.id);
      restart(false);
      // Both old gap cursors expire even though the new host has already sent its empty replay.
      for (const target of targets) press(target, host.turns.length);
      replay(lastReplayLimit);
      // The new tail is shared. One contiguous page can fill both gaps and reach the start.
      press(targets[1], host.turns.length);
      write(1);
      break;
    }
    case 5:
      replay(2);
      restart(false);
      restart(false);
      press("top", 1);
      press("top", 1);
      press("top", host.turns.length);
      write(1);
      break;
  }

  const order: string[] = [];
  for (let i = 0; i < 18; i += 1) {
    const actions = ["live", "outage", "reconnect", "sleep/wake"];
    const gaps = missing();
    const canPageTop = topLine() === "page";
    if (host.pageable && gaps.length === 0) actions.push("restart");
    if (host.pageable && (gaps.length > 0 || canPageTop)) actions.push("page", "page");
    const action = actions[int(0, actions.length - 1)];
    order.push(action);
    switch (action) {
      case "live":
        write(int(1, 3));
        break;
      case "outage":
        outage();
        break;
      case "reconnect":
        disconnect("socket refresh");
        if (host.pageable) host.restore();
        replay(host.pageable ? host.turns.length : host.turns.length - 1);
        exercised.add("reconnect");
        break;
      case "sleep/wake":
        // MountedLiveViews removes a sleeping view instead of keeping its reducer around.
        view = undefined;
        connected = false;
        waiting = true;
        check("sleep unmounts view");
        write(int(1, 3));
        mount("wake mounts empty view");
        if (host.pageable) host.restore();
        replay(int(1, host.turns.length - (host.pageable ? 0 : 1)));
        exercised.add("sleep/wake");
        break;
      case "restart":
        if (random() < 0.5) {
          // A successful restore fills the ring before the relay asks.
          restart(true);
        } else {
          disconnect("socket drops before Claude restart");
          write(int(1, 3));
          restart(false);
          // A new live turn gives the retained history and failed restore's empty tail a gap.
          write(1);
        }
        break;
      case "page": {
        const slots = [...(canPageTop ? ["top"] : []), ...gaps.map(({ message }) => message.id)];
        const target = slots[int(0, slots.length - 1)];
        // Inline bridge pages overlap the retained side. With no overlap, an opaque cursor
        // cannot tell the view whether just one more turn or a whole interval is missing.
        const limit = gaps.length > 0 ? host.turns.length : int(1, 4);
        press(target, limit, random() < 0.25);
        break;
      }
    }
  }
  return order.join();
}

test("seeded live history sequences preserve the transcript and keep missing turns reachable (R1)", () => {
  const seeds = Array.from({ length: 25 }, (_, i) => i);
  const exercised = new Set<string>();
  const orders = new Set(seeds.map((seed) => generateSequence(seed, exercised)));
  const coverage = `R1 coverage for seed=${seeds.join(",")}`;
  expect(orders.size, coverage).toBe(seeds.length);
  expect([...exercised].sort(), coverage).toEqual(
    [
      "duplicate page",
      "empty replay absent",
      "empty replay cursor",
      "empty replay null",
      "expired",
      "frames replay absent",
      "frames replay cursor",
      "frames replay null",
      "gap-first partial page",
      "live turn",
      "offline turn",
      "page",
      "reconnect",
      "restore fails",
      "restore succeeds",
      "sleep/wake",
      "transient",
      "turn before first replay",
      "top walks the gap",
      "unsupported probe",
    ].sort()
  );
});
