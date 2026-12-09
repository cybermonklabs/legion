/** A timer registered by the page, with its callback identity and synchronous scheduling turn. */
export interface TrackedTimer {
  readonly id: number;
  readonly callbackId: number;
  readonly groupId: number;
  readonly delayMs: number;
  readonly scheduledAt: number;
  readonly scheduledBeforeAct: boolean;
  readonly scheduledStack: string;
  clearedAt: number | null;
  clearedOrder: number | null;
  firedAt: number | null;
}

export interface TrackedTimerGroup {
  readonly id: number;
  readonly callbackId: number;
  readonly turn: number;
  readonly timerIds: number[];
  finalized: boolean;
  producer: "history-catch-up" | null;
}

export interface TrackedFetch {
  readonly at: number;
  readonly order: number;
  readonly method: string;
  readonly path: string;
  readonly duringAct: boolean;
  readonly timerId: number | null;
  readonly stack: string;
}

export interface ScheduledReadSnapshot {
  readonly actStartedAt: number | null;
  readonly fetches: readonly TrackedFetch[];
  readonly timers: readonly TrackedTimer[];
  readonly groups: readonly TrackedTimerGroup[];
  readonly establishedGroupIds: readonly number[];
}

interface ScheduledReadTracker {
  markActStart(): void;
  read(): ScheduledReadSnapshot;
}

declare global {
  interface Window {
    __dispatchScheduledReads?: ScheduledReadTracker;
  }
}

/** Self-contained page init script, like installActTiming. The isolated scope lets tests drive
 *  native timer callbacks and task boundaries without changing the browser proof's clock.
 *
 *  useCatchUp registers one callback at six exact delays in one synchronous turn. That complete,
 *  intact producer group must exist before the act. An arbitrary old timer is not evidence of
 *  independence, even when it reads the same URL. No callback or timer is delayed or suppressed. */
export function installScheduledReadTracker(isolated?: unknown): void {
  const scope = (isolated ?? window) as Window & typeof globalThis;
  const nativeSetTimeout = scope.setTimeout.bind(scope);
  const nativeClearTimeout = scope.clearTimeout.bind(scope);
  const nativeFetch = scope.fetch.bind(scope);
  const nativeQueueMicrotask = scope.queueMicrotask.bind(scope);
  const catchUpDelays = [2_000, 5_000, 15_000, 45_000, 120_000, 300_000];
  let actStartedAt: number | null = null;
  let nextCallbackId = 1;
  let nextTimerId = 1;
  // Browser timestamps can share one clock tick, so causality uses event order.
  let nextEventOrder = 0;
  let turn = 0;
  let turnOpen = false;
  let activeTimer: TrackedTimer | null = null;
  const callbackIds = new WeakMap<object, number>();
  const turnGroups = new Map<object, TrackedTimerGroup>();
  const groups: TrackedTimerGroup[] = [];
  const timers: TrackedTimer[] = [];
  const pendingTimers = new Map<number, TrackedTimer>();
  const establishedGroupIds: number[] = [];
  const fetches: TrackedFetch[] = [];

  scope.setTimeout = ((handler: TimerHandler, timeout?: number, ...args: unknown[]): number => {
    if (typeof handler !== "function") return nativeSetTimeout(handler, timeout, ...args);
    if (!turnOpen) {
      turnOpen = true;
      nativeQueueMicrotask(() => {
        for (const group of turnGroups.values()) {
          group.finalized = true;
          const matches =
            group.timerIds.length === catchUpDelays.length &&
            group.timerIds.every((id, at) => timers[id - 1]?.delayMs === catchUpDelays[at]);
          group.producer = matches ? "history-catch-up" : null;
        }
        turnGroups.clear();
        turnOpen = false;
        turn += 1;
      });
    }
    let callbackId = callbackIds.get(handler);
    if (callbackId === undefined) {
      callbackId = nextCallbackId++;
      callbackIds.set(handler, callbackId);
    }
    let group = turnGroups.get(handler);
    if (group === undefined) {
      group = {
        id: groups.length + 1,
        callbackId,
        turn,
        timerIds: [],
        finalized: false,
        producer: null,
      };
      groups.push(group);
      turnGroups.set(handler, group);
    }
    const record: TrackedTimer = {
      id: nextTimerId++,
      callbackId,
      groupId: group.id,
      delayMs: Number(timeout) || 0,
      scheduledAt: scope.performance.now(),
      scheduledBeforeAct: actStartedAt === null,
      scheduledStack: new Error().stack ?? "",
      clearedAt: null,
      clearedOrder: null,
      firedAt: null,
    };
    timers.push(record);
    group.timerIds.push(record.id);
    const handle = nativeSetTimeout(() => {
      pendingTimers.delete(handle);
      const previous = activeTimer;
      activeTimer = record;
      record.firedAt = scope.performance.now();
      try {
        return handler.apply(scope, args);
      } finally {
        activeTimer = previous;
      }
    }, timeout);
    pendingTimers.set(handle, record);
    return handle;
  }) as typeof scope.setTimeout;

  scope.clearTimeout = ((handle?: number): void => {
    if (typeof handle === "number") {
      const record = pendingTimers.get(handle);
      if (record !== undefined) {
        record.clearedAt = scope.performance.now();
        record.clearedOrder = nextEventOrder++;
        pendingTimers.delete(handle);
      }
    }
    nativeClearTimeout(handle);
  }) as typeof scope.clearTimeout;

  scope.fetch = ((input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const rawUrl =
      typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    const url = new URL(rawUrl, scope.location.href);
    if (url.pathname.startsWith("/api/")) {
      fetches.push({
        at: scope.performance.now(),
        order: nextEventOrder++,
        method: (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase(),
        path: `${url.pathname}${url.search}`,
        duringAct: actStartedAt !== null,
        timerId: activeTimer?.id ?? null,
        stack: new Error().stack ?? "",
      });
    }
    return nativeFetch(input, init);
  }) as typeof scope.fetch;

  scope.__dispatchScheduledReads = {
    markActStart: () => {
      if (actStartedAt !== null) throw new Error("The read-attribution act already started");
      actStartedAt = scope.performance.now();
      const byId = new Map(timers.map((timer) => [timer.id, timer]));
      for (const group of groups) {
        if (group.producer !== "history-catch-up") continue;
        const intact = group.timerIds.every((id) => {
          const timer = byId.get(id);
          return (
            timer !== undefined &&
            timer.callbackId === group.callbackId &&
            timer.scheduledBeforeAct &&
            timer.clearedAt === null
          );
        });
        if (intact) establishedGroupIds.push(group.id);
      }
    },
    read: () => ({
      actStartedAt,
      fetches: [...fetches],
      timers: timers.map((timer) => ({ ...timer })),
      groups: groups.map((group) => ({ ...group, timerIds: [...group.timerIds] })),
      establishedGroupIds: [...establishedGroupIds],
    }),
  };
}

/** Matches every network GET to its fetch record. Only the established useCatchUp group reading
 *  this issue's steps is independent. Restarted groups are act-caused; an old timer with no
 *  recognized producer, a cleared group, duplicate timer use or missing transport is unknown.
 *  Records remain in the snapshot and result; none are silently discarded or excused by URL. */
export function attributeActGets(
  recordedGets: readonly string[],
  initialGets: readonly string[],
  snapshot: ScheduledReadSnapshot,
  stepsPath: string
): {
  readonly actCaused: readonly TrackedFetch[];
  readonly actCausedRestarts: readonly TrackedTimerGroup[];
  readonly independentlyScheduled: readonly (TrackedFetch & {
    readonly producer: "history-catch-up";
    readonly groupId: number;
  })[];
  readonly unknown: readonly { readonly path: string; readonly reason: string }[];
} {
  const remaining = snapshot.fetches.filter((entry) => entry.duringAct && entry.method === "GET");
  const timers = new Map(snapshot.timers.map((timer) => [timer.id, timer]));
  const groups = new Map(snapshot.groups.map((group) => [group.id, group]));
  const established = new Set(snapshot.establishedGroupIds);
  const usedTimers = new Set<number>();
  const actCaused: TrackedFetch[] = [];
  const independentlyScheduled: (TrackedFetch & {
    readonly producer: "history-catch-up";
    readonly groupId: number;
  })[] = [];
  const unknown: { readonly path: string; readonly reason: string }[] = [];
  for (const path of recordedGets) {
    const index = remaining.findIndex((entry) => entry.path === path);
    if (index === -1) {
      unknown.push({ path, reason: "no matching window.fetch provenance during the act window" });
      continue;
    }
    const entry = remaining.splice(index, 1)[0];
    if (entry === undefined) throw new Error("The matching fetch record disappeared");
    if (entry.timerId === null) {
      actCaused.push(entry);
      continue;
    }
    const timer = timers.get(entry.timerId);
    if (timer !== undefined && !timer.scheduledBeforeAct) {
      actCaused.push(entry);
      continue;
    }
    const group = timer === undefined ? undefined : groups.get(timer.groupId);
    const intact = group?.timerIds.every((id) => {
      const member = timers.get(id);
      return (
        member !== undefined && (member.clearedOrder === null || member.clearedOrder > entry.order)
      );
    });
    if (
      timer !== undefined &&
      group !== undefined &&
      established.has(group.id) &&
      intact === true &&
      timer.firedAt !== null &&
      timer.firedAt <= entry.at &&
      !usedTimers.has(timer.id) &&
      path === stepsPath &&
      initialGets.includes(path)
    ) {
      usedTimers.add(timer.id);
      independentlyScheduled.push({ ...entry, producer: "history-catch-up", groupId: group.id });
    } else {
      unknown.push({ path, reason: "no intact pre-act history catch-up producer for this fetch" });
    }
  }
  for (const entry of remaining) {
    unknown.push({
      path: entry.path,
      reason: "fetch provenance has no matching recorded network GET",
    });
  }
  // A restart also fails when an in-flight fetch or the scheduler coalesced its immediate read.
  const actCausedRestarts = snapshot.groups.filter(
    (group) =>
      group.producer === "history-catch-up" &&
      group.timerIds.some((id) => timers.get(id)?.scheduledBeforeAct === false)
  );
  return { actCaused, actCausedRestarts, independentlyScheduled, unknown };
}
