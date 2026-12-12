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
  /** The synchronous fetch call's return boundary, not the response's completion. Resource
   *  Timing starts inside [at, returnedAt]; null means the call has not returned. */
  returnedAt: number | null;
  readonly order: number;
  readonly method: string;
  readonly path: string;
  readonly duringAct: boolean;
  readonly timerId: number | null;
  readonly stack: string;
}

export interface RecordedActGet {
  readonly path: string;
  readonly startTime: number;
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
 *  intact producer group identifies its later scheduled reads. Reply requires a pre-act group;
 *  Details may open one explicitly. No callback or timer is delayed or suppressed. */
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
    let entry: TrackedFetch | undefined;
    if (url.pathname.startsWith("/api/")) {
      entry = {
        at: scope.performance.now(),
        returnedAt: null,
        order: nextEventOrder++,
        method: (init?.method ?? (input instanceof Request ? input.method : "GET")).toUpperCase(),
        path: `${url.pathname}${url.search}`,
        duringAct: actStartedAt !== null,
        timerId: activeTimer?.id ?? null,
        stack: new Error().stack ?? "",
      };
      fetches.push(entry);
    }
    try {
      return nativeFetch(input, init);
    } finally {
      if (entry !== undefined) entry.returnedAt = scope.performance.now();
    }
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
      fetches: fetches.map((entry) => ({ ...entry })),
      timers: timers.map((timer) => ({ ...timer })),
      groups: groups.map((group) => ({ ...group, timerIds: [...group.timerIds] })),
      establishedGroupIds: [...establishedGroupIds],
    }),
  };
}

export interface ActGetAttribution {
  readonly actCaused: readonly TrackedFetch[];
  readonly actCausedRestarts: readonly TrackedTimerGroup[];
  readonly independentlyScheduled: readonly (TrackedFetch & {
    readonly producer: "history-catch-up";
    readonly groupId: number;
  })[];
  readonly matchedGets: readonly {
    readonly recorded: RecordedActGet;
    readonly fetch: TrackedFetch;
  }[];
  readonly unmatched: readonly TrackedFetch[];
  readonly unknown: readonly { readonly path: string; readonly reason: string }[];
}

/** Classifies every tracked GET occurrence, whether or not its answer has completed. Reply
 *  permits only an established pre-act useCatchUp group. Details may permit the single group
 *  it opens, after its required initial steps read. Restarts, incomplete groups and duplicate
 *  timer use still fail. A network GET joins only one same-path synchronous fetch call interval;
 *  ambiguous, duplicate or unmatched resources fail rather than borrow another occurrence. */
export function attributeActGets(
  recordedGets: readonly RecordedActGet[],
  initialGets: readonly string[],
  snapshot: ScheduledReadSnapshot,
  stepsPath: string,
  options: { readonly allowActOpenedCatchUpGroup?: boolean } = {}
): ActGetAttribution {
  const occurrences = snapshot.fetches
    .filter((entry) => entry.duringAct && entry.method === "GET")
    .sort((left, right) => left.order - right.order);
  const timers = new Map(snapshot.timers.map((timer) => [timer.id, timer]));
  const groups = new Map(snapshot.groups.map((group) => [group.id, group]));
  const established = new Set(snapshot.establishedGroupIds);
  const postActGroups = snapshot.groups.filter(
    (group) =>
      group.producer === "history-catch-up" &&
      group.timerIds.some((id) => timers.get(id)?.scheduledBeforeAct === false)
  );
  const requiresActOpenedCatchUpGroup =
    options.allowActOpenedCatchUpGroup === true && !initialGets.includes(stepsPath);
  const openedGroup = requiresActOpenedCatchUpGroup ? postActGroups[0] : undefined;
  const usedTimers = new Set<number>();
  const actCaused: TrackedFetch[] = [];
  const independentlyScheduled: ActGetAttribution["independentlyScheduled"][number][] = [];
  const unknown: ActGetAttribution["unknown"][number][] = [];
  for (const entry of occurrences) {
    const path = entry.path;
    if (entry.timerId === null) {
      if (
        options.allowActOpenedCatchUpGroup === true &&
        path === stepsPath &&
        actCaused.some((fetch) => fetch.path === stepsPath)
      )
        unknown.push({ path, reason: "an extra steps read has no catch-up timer provenance" });
      else actCaused.push(entry);
      continue;
    }
    const timer = timers.get(entry.timerId);
    const group = timer === undefined ? undefined : groups.get(timer.groupId);
    const intact = group?.timerIds.every((id) => {
      const member = timers.get(id);
      return (
        member !== undefined && (member.clearedOrder === null || member.clearedOrder > entry.order)
      );
    });
    const actOpened =
      group !== undefined &&
      group.id === openedGroup?.id &&
      group.finalized &&
      group.timerIds.every((id) => {
        const member = timers.get(id);
        return member?.callbackId === group.callbackId && member.scheduledBeforeAct === false;
      }) &&
      actCaused.some((fetch) => fetch.path === stepsPath && fetch.at <= entry.at);
    if (
      timer !== undefined &&
      !timer.scheduledBeforeAct &&
      !(options.allowActOpenedCatchUpGroup === true && path === stepsPath)
    ) {
      actCaused.push(entry);
      continue;
    }
    if (
      timer !== undefined &&
      group !== undefined &&
      (established.has(group.id) || actOpened) &&
      intact === true &&
      timer.firedAt !== null &&
      timer.firedAt <= entry.at &&
      !usedTimers.has(timer.id) &&
      path === stepsPath &&
      (initialGets.includes(path) || actOpened)
    ) {
      usedTimers.add(timer.id);
      independentlyScheduled.push({ ...entry, producer: "history-catch-up", groupId: group.id });
    } else {
      unknown.push({
        path,
        reason: "no intact permitted history catch-up producer for this fetch",
      });
    }
  }
  // Fetch records establish provenance before Resource Timing can report an answer. Its start
  // is captured synchronously inside fetch(), so only containment in that exact call interval
  // can join a completed resource. Neither response order nor temporal proximity is identity.
  const candidates = recordedGets.map((recorded) =>
    occurrences.filter(
      (entry) =>
        entry.path === recorded.path &&
        entry.returnedAt !== null &&
        entry.at <= recorded.startTime &&
        recorded.startTime <= entry.returnedAt
    )
  );
  const claims = new Map<TrackedFetch, number>();
  for (const matches of candidates) {
    if (matches.length !== 1) continue;
    const entry = matches[0];
    if (entry !== undefined) claims.set(entry, (claims.get(entry) ?? 0) + 1);
  }
  const matchedGets: ActGetAttribution["matchedGets"][number][] = [];
  for (const [index, recorded] of recordedGets.entries()) {
    const matches = candidates[index] ?? [];
    const entry = matches[0];
    if (matches.length === 1 && entry !== undefined && claims.get(entry) === 1) {
      matchedGets.push({ recorded, fetch: entry });
    } else {
      unknown.push({
        path: recorded.path,
        reason:
          matches.length === 0
            ? "no matching window.fetch call interval during the act window"
            : matches.length > 1
              ? "ambiguous window.fetch call intervals for this network GET"
              : "multiple recorded network GETs match one window.fetch occurrence",
      });
    }
  }
  const matchedFetches = new Set(matchedGets.map(({ fetch }) => fetch));
  const unmatched = occurrences.filter((entry) => !matchedFetches.has(entry));
  // A restart also fails when an in-flight fetch or the scheduler coalesced its immediate read.
  const actCausedRestarts = postActGroups.filter((group) => group.id !== openedGroup?.id);
  if (
    requiresActOpenedCatchUpGroup &&
    openedGroup === undefined &&
    !unknown.some(({ path }) => path === stepsPath)
  )
    unknown.push({
      path: stepsPath,
      reason: "Details registered no complete act-opened history catch-up group",
    });
  return { actCaused, actCausedRestarts, independentlyScheduled, matchedGets, unmatched, unknown };
}
