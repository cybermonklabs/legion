import type { AgentStreamResponder } from "@legion/contracts";
import { LIVE_SOCKET_MAX_AGE_CLOSE } from "@legion/contracts/dispatch-api-constants";
import {
  LIVE_SOCKET_BUILD_RETIRED_CLOSE,
  LIVE_SOCKET_WEB_BUILD_PARAM,
} from "@legion/contracts/dispatch-api-limits";
import { utf8Bytes } from "@legion/contracts/dispatch-text-rules";
import { hashKey, type QueryClient, type QueryKey, useQueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import { applyDelta, applyRevs } from "../features/delivery/lib/applyDelta";
import type { DeliveryFreshness } from "../features/delivery/lib/freshness";
import { noteLiveFrame } from "../lib/read-observation";
import type { SocketRoundTrip } from "../lib/timing-contract";
import { runningBuild } from "./build";
import { ApiError } from "./client";
import { requireBuildReload } from "./event-compatibility";
import { askSignInAgain } from "./query-client";
import { reachable, unreachable } from "./reachability";
import type {
  DeliveryLiveBody,
  DeliveryLiveDelta,
  DeliveryLiveRevs,
  DeliveryLiveSnapshot,
  DeliveryLiveView,
  LiveAgentFrame,
  LiveClientFrame,
  LiveEnded,
  LiveError,
  LiveServerFrame,
  LiveSubscribe,
} from "./types";

export const LIVE_SOCKET_SILENT_MS = 45_000;

export const LIVE_SOCKET_STUCK_MS = 120_000;

export const RECONNECT_SPREAD_MS = 2_000;
const BASE_RECONNECT_DELAY_MS = 1_000;
const MAX_RECONNECT_DELAY_MS = 30_000;

export function reconnectDelayMs(attempt: number, random: () => number = Math.random): number {
  if (attempt === 0) {
    return random() * RECONNECT_SPREAD_MS;
  }
  const ceiling = Math.min(BASE_RECONNECT_DELAY_MS * 2 ** attempt, MAX_RECONNECT_DELAY_MS);
  return ceiling / 2 + random() * (ceiling / 2);
}

const SILENCE_CHECK_MS = 15_000;
const SIGN_IN_CHECK_MS = 30_000;
const SERVICE_RESTART = 1012;
const CALLER_GONE = 1008;
const REPLACED = 4000;

const ERROR_STATUS: Readonly<Partial<Record<string, number>>> = {
  BUILD_RETIRED: 410,
  DELIVERY_NOT_CONFIGURED: 404,
  INVALID_FRAME: 400,
  INVALID_QUERY: 400,
};

const BUILD_RETIRED: LiveError = {
  type: "error",
  code: "BUILD_RETIRED",
  message: "This page runs a version of Dispatch that is retired: reload it to receive updates",
};

export type LiveSocketConnection = "connecting" | "open" | "reconnecting" | "closed";

interface DeliveryLiveVerdict {
  readonly freshness: DeliveryFreshness;
  readonly stale: readonly string[];
}

export interface LiveSocketState {
  readonly state: LiveSocketConnection;
  readonly since: number | null;
  readonly stuck: boolean;
  readonly changedAt: string | null;
  readonly verdict: DeliveryLiveVerdict | null;
}

export interface EventsHandlers {
  since(): string | null;
  onStart(since: string, afterGap: boolean, replayComplete: boolean): void;
  onEvent(id: string, event: unknown): void;
}

interface MeasuredSocketRoundTrip extends SocketRoundTrip {
  record(roundTripMs: number | undefined): void;
  end(): void;
}

function createSocketRoundTrip(): MeasuredSocketRoundTrip {
  let latest: number | undefined;
  let ended = false;
  const waiting = new Set<(roundTripMs: number | undefined) => void>();
  const finish = (roundTripMs: number | undefined) => {
    for (const done of waiting) {
      waiting.delete(done);
      done(roundTripMs);
    }
  };
  return {
    latest: () => latest,
    waitForFirst(done: (roundTripMs: number | undefined) => void) {
      if (ended || latest !== undefined) {
        done(ended ? undefined : latest);
        return () => {};
      }
      waiting.add(done);
      return () => {
        waiting.delete(done);
      };
    },
    record(roundTripMs: number | undefined) {
      if (ended || roundTripMs === undefined) return;
      latest = roundTripMs;
      finish(roundTripMs);
    },
    end() {
      ended = true;
      finish(undefined);
    },
  };
}

export interface AgentHandlers {
  onResponder(data: AgentStreamResponder): void;
  onReplay(data: unknown): void;
  onFrame(data: unknown, receivedAt: number, roundTrip: SocketRoundTrip): void;
  onEnded(reason: LiveEnded["reason"]): void;
  onUnavailable(code: string, message: string): void;
}

export interface LiveSocket {
  subscribe(queryKey: QueryKey, view: DeliveryLiveView): Promise<DeliveryLiveBody>;
  subscribeEvents(handlers: EventsHandlers): () => void;
  subscribeAgent(sessionId: string, handlers: AgentHandlers): () => void;
  wakeAgent(sessionId: string): void;
  sleepAgent(sessionId: string): void;
  state(): LiveSocketState;
  eventsUp(): boolean;
  onState(listener: (state: LiveSocketState) => void): () => void;
  close(): void;
}

interface PendingLoad {
  readonly promise: Promise<DeliveryLiveBody>;
  readonly resolve: (body: DeliveryLiveBody) => void;
  readonly reject: (reason: unknown) => void;
}

interface DeliverySubscription {
  readonly kind: "delivery";
  readonly id: string;
  readonly hash: string;
  readonly queryKey: QueryKey;
  readonly view: DeliveryLiveView;
  seq: string | null;
  revs: DeliveryLiveRevs | null;
  pending: PendingLoad | null;
}

interface EventsSubscription {
  readonly kind: "events";
  readonly id: string;
  readonly handlers: EventsHandlers;
  gap: boolean;
  started: boolean;
  refusals: number;
  cancelRetry: (() => void) | undefined;
}

interface AgentSubscription {
  readonly kind: "agent";
  readonly id: string;
  readonly sessionId: string;
  handlers: AgentHandlers;
}

type Subscription = DeliverySubscription | EventsSubscription | AgentSubscription;

function liveSocketUrl(): string {
  const protocol = window.location.protocol === "https:" ? "wss:" : "ws:";
  const build = runningBuild();
  const query =
    build === "" ? "" : `?${new URLSearchParams({ [LIVE_SOCKET_WEB_BUILD_PARAM]: build })}`;
  return `${protocol}//${window.location.host}/ws/live${query}`;
}

function after(ms: number, fn: () => void): () => void {
  const handle = setTimeout(fn, ms);
  return () => clearTimeout(handle);
}

function resubscribeDelayMs(refusals: number): number {
  const ceiling = Math.min(BASE_RECONNECT_DELAY_MS * 2 ** refusals, MAX_RECONNECT_DELAY_MS);
  return ceiling * (0.75 + Math.random() * 0.5);
}

export function createLiveSocket(queryClient: QueryClient): LiveSocket {
  const cache = queryClient.getQueryCache();
  const subs = new Map<string, Subscription>();
  const byHash = new Map<string, DeliverySubscription>();
  const woken = new Map<
    string,
    { readonly heard: ((handlers: AgentHandlers) => void)[]; readonly sub: AgentSubscription }
  >();
  const listeners = new Set<(state: LiveSocketState) => void>();
  let roundTrip: MeasuredSocketRoundTrip | undefined;
  let current: LiveSocketState = {
    state: "closed",
    since: null,
    stuck: false,
    changedAt: null,
    verdict: null,
  };
  let changedSeq: bigint | null = null;
  let socket: WebSocket | null = null;
  let isOpen = false;
  let cancelReconnect: (() => void) | undefined;
  let stopSilenceCheck: (() => void) | undefined;
  let cancelStuck: (() => void) | undefined;
  let idleClose = false;
  let retired = false;
  let attempt = 0;
  let lastFrameAt = 0;
  let signInCheckedAt = Number.NEGATIVE_INFINITY;
  let nextId = 0;

  const update = (next: Partial<LiveSocketState>) => {
    current = { ...current, ...next };
    for (const listener of listeners) listener(current);
  };

  const send = (frame: LiveClientFrame) => {
    if (socket !== null && isOpen) socket.send(JSON.stringify(frame));
  };

  const subscribeFrame = (sub: Subscription): LiveSubscribe => {
    switch (sub.kind) {
      case "delivery":
        return sub.seq !== null && sub.revs !== null
          ? {
              type: "subscribe",
              sub: sub.id,
              view: sub.view,
              resume: { seq: sub.seq, revs: sub.revs },
            }
          : { type: "subscribe", sub: sub.id, view: sub.view };
      case "events": {
        const since = sub.handlers.since();
        return since === null
          ? { type: "subscribe", sub: sub.id, view: { kind: "events" } }
          : { type: "subscribe", sub: sub.id, view: { kind: "events" }, resume: { since } };
      }
      case "agent":
        return {
          type: "subscribe",
          sub: sub.id,
          view: { kind: "agent", session_id: sub.sessionId },
        };
    }
  };

  const sendSubscribe = (sub: Subscription) => {
    if (socket === null || !isOpen) return;
    socket.send(JSON.stringify(subscribeFrame(sub)));
    if (sub.kind !== "events") return;
    sub.cancelRetry?.();
    sub.cancelRetry = undefined;
    sub.started = false;
  };

  const resendLater = (sub: EventsSubscription) => {
    sub.cancelRetry?.();
    sub.cancelRetry = after(resubscribeDelayMs(sub.refusals), () => {
      sub.cancelRetry = undefined;
      sendSubscribe(sub);
    });
    sub.refusals += 1;
  };

  const held = <K extends Subscription["kind"]>(
    id: string,
    kind: K
  ): Extract<Subscription, { kind: K }> | undefined => {
    const sub = subs.get(id);
    if (sub === undefined) return undefined;
    if (sub.kind !== kind) {
      console.error(`live socket: a ${kind} frame for a ${sub.kind} subscription`, id);
      return undefined;
    }
    return sub as Extract<Subscription, { kind: K }>;
  };

  const noteChange = (seq: string, changedAt: string | null) => {
    const position = BigInt(seq);
    if (changedSeq !== null && position < changedSeq) return;
    changedSeq = position;
    if (changedAt !== current.changedAt) update({ changedAt });
  };

  const onSnapshot = (frame: DeliveryLiveSnapshot) => {
    const sub = held(frame.sub, "delivery");
    if (sub === undefined) return;
    sub.seq = frame.seq;
    sub.revs = frame.revs;
    queryClient.setQueryData(sub.queryKey, frame.body);
    sub.pending?.resolve(frame.body);
    sub.pending = null;
    noteChange(frame.seq, frame.changed_at);
  };

  const onDelta = (frame: DeliveryLiveDelta) => {
    const sub = held(frame.sub, "delivery");
    if (sub === undefined) return;
    if (sub.revs === null) {
      console.error("live socket: a delta arrived before its subscription's snapshot", frame);
      return;
    }
    queryClient.setQueryData<DeliveryLiveBody>(
      sub.queryKey,
      (data: DeliveryLiveBody | undefined) => (data === undefined ? data : applyDelta(data, frame))
    );
    sub.seq = frame.seq;
    sub.revs = applyRevs(sub.revs, frame.revs);
    noteChange(frame.seq, frame.changed_at);
    for (const run of frame.items.runs?.upsert ?? []) {
      void queryClient.invalidateQueries({ exact: true, queryKey: ["delivery", "run", run.id] });
    }
  };

  const onAgent = (frame: LiveAgentFrame, receivedAt: number, roundTrip: SocketRoundTrip) => {
    const sub = held(frame.sub, "agent");
    if (sub === undefined) return;
    switch (frame.event) {
      case "responder":
        return sub.handlers.onResponder(frame.data);
      case "replay":
        return sub.handlers.onReplay(frame.data);
      case "frame":
        return sub.handlers.onFrame(frame.data, receivedAt, roundTrip);
      default:
        console.error("live socket: an agent frame of an unknown event", frame satisfies never);
    }
  };

  const onEnded = (frame: LiveEnded) => {
    const sub = subs.get(frame.sub);
    if (sub === undefined) return;
    if (sub.kind === "events") {
      sub.gap = true;
      if (!sub.started) return resendLater(sub);
    }
    if (sub.kind === "agent") sub.handlers.onEnded(frame.reason);
    sendSubscribe(sub);
  };

  const failDelivery = (sub: DeliverySubscription, frame: LiveError) => {
    const failure = new ApiError(ERROR_STATUS[frame.code] ?? 500, {
      code: frame.code,
      error: frame.message,
    });
    if (sub.pending !== null) {
      sub.pending.reject(failure);
      sub.pending = null;
      return;
    }
    const query = cache.find({ exact: true, queryKey: sub.queryKey });
    query?.setState({
      ...query.state,
      error: failure,
      errorUpdateCount: query.state.errorUpdateCount + 1,
      errorUpdatedAt: Date.now(),
      fetchFailureReason: failure,
      status: "error",
    });
  };

  const failRetired = (sub: Subscription) => {
    if (sub.kind === "delivery") {
      failDelivery(sub, BUILD_RETIRED);
    } else if (sub.kind === "agent") {
      remove(sub, false);
      sub.handlers.onUnavailable(BUILD_RETIRED.code, BUILD_RETIRED.message);
    }
  };

  const onError = (frame: LiveError) => {
    const sub = frame.sub === undefined ? undefined : subs.get(frame.sub);
    if (sub === undefined) {
      console.error("live socket: Dispatch refused a frame this page sent", frame);
      return;
    }
    switch (sub.kind) {
      case "delivery":
        failDelivery(sub, frame);
        break;
      case "agent":
        remove(sub, false);
        sub.handlers.onUnavailable(frame.code, frame.message);
        break;
      case "events":
        console.error("live socket: Dispatch refused the event feed", frame);
        sub.gap = true;
        resendLater(sub);
        break;
    }
    if (frame.code === "INVALID_FRAME") refused();
  };

  const refused = () => {
    if (socket === null) return;
    letGo();
    retryLater();
  };

  const receive = (data: unknown, receivedAt: number, roundTrip: MeasuredSocketRoundTrip) => {
    lastFrameAt = Date.now();
    let parsed: unknown;
    try {
      parsed = JSON.parse(String(data));
    } catch (error) {
      console.error("live socket: a frame that is not JSON", data, error);
      return;
    }
    if (typeof parsed !== "object" || parsed === null || !("type" in parsed)) {
      console.error("live socket: a frame with no type", parsed);
      return;
    }
    const frame = parsed as LiveServerFrame;
    if (frame.type !== "error" || frame.code !== "INVALID_FRAME") attempt = 0;
    switch (frame.type) {
      case "heartbeat":
        roundTrip.record(frame.round_trip_ms);
        return;
      case "snapshot":
        return onSnapshot(frame);
      case "delta":
        return onDelta(frame);
      case "freshness":
        return update({ verdict: { freshness: frame.freshness, stale: frame.stale } });
      case "events_start": {
        const sub = held(frame.sub, "events");
        if (sub === undefined) return;
        sub.refusals = 0;
        sub.started = true;
        const afterGap = sub.gap;
        sub.gap = false;
        if (afterGap)
          for (const listener of feedBacks.get(queryClient) ?? []) listener(frame.replay_complete);
        return sub.handlers.onStart(frame.since, afterGap, frame.replay_complete);
      }
      case "event":
        return held(frame.sub, "events")?.handlers.onEvent(frame.id, frame.event);
      case "agent":
        return onAgent(frame, receivedAt, roundTrip);
      case "ended":
        return onEnded(frame);
      case "error":
        return onError(frame);
      default:
        console.error("live socket: a frame of an unknown type", frame satisfies never);
    }
  };

  const markGap = () => {
    for (const sub of subs.values()) if (sub.kind === "events") sub.gap = true;
  };

  const checkSignIn = () => {
    const now = Date.now();
    if (now - signInCheckedAt < SIGN_IN_CHECK_MS) return;
    signInCheckedAt = now;
    void askSignInAgain(queryClient);
  };

  const reconnecting = () => {
    if (current.state === "reconnecting") return;
    update({ since: Date.now(), state: "reconnecting" });
    cancelStuck = after(LIVE_SOCKET_STUCK_MS, () => update({ stuck: true }));
  };

  const detach = (): WebSocket | null => {
    const detached = socket;
    socket = null;
    isOpen = false;
    roundTrip?.end();
    roundTrip = undefined;
    for (const sub of subs.values()) if (sub.kind === "events") sub.started = false;
    stopSilenceCheck?.();
    stopSilenceCheck = undefined;
    return detached;
  };

  const letGo = () => {
    if (socket === null) return;
    detach()?.close(REPLACED);
    markGap();
    reconnecting();
  };

  const replaceIfSilent = () => {
    if (socket === null || Date.now() - lastFrameAt <= LIVE_SOCKET_SILENT_MS) return;
    letGo();
    open();
  };

  const onVisibility = () => {
    if (document.visibilityState === "visible") replaceIfSilent();
  };

  const onOffline = () => {
    unreachable();
    if (socket === null) return;
    letGo();
    retryLater();
  };

  const onOnline = () => {
    if (isOpen) return;
    attempt = 0;
    letGo();
    cancelReconnect?.();
    open();
  };

  const open = () => {
    cancelReconnect = undefined;
    const next = new WebSocket(liveSocketUrl());
    roundTrip?.end();
    const measured = createSocketRoundTrip();
    roundTrip = measured;
    socket = next;
    isOpen = false;
    lastFrameAt = Date.now();
    stopSilenceCheck?.();
    const check = setInterval(replaceIfSilent, SILENCE_CHECK_MS);
    stopSilenceCheck = () => clearInterval(check);
    next.addEventListener("open", () => {
      if (socket !== next) return;
      isOpen = true;
      lastFrameAt = Date.now();
      cancelStuck?.();
      cancelStuck = undefined;
      update({ since: null, state: "open", stuck: false });
      reachable("socket");
      for (const sub of subs.values()) sendSubscribe(sub);
    });
    next.addEventListener("message", (event) => {
      noteLiveFrame(typeof event.data === "string" ? utf8Bytes(event.data) : 0);
      if (socket === next) receive(event.data, event.timeStamp, measured);
    });
    next.addEventListener("error", () => {
      if (socket === next) lost(0);
    });
    next.addEventListener("close", (event) => {
      if (socket === next) lost(event.code);
    });
  };

  const lost = (code: number) => {
    const wasOpen = isOpen;
    detach();
    if (code === LIVE_SOCKET_BUILD_RETIRED_CLOSE) {
      retired = true;
      shutDown();
      for (const sub of [...subs.values()]) failRetired(sub);
      requireBuildReload();
      return;
    }
    if (wasOpen && code === LIVE_SOCKET_MAX_AGE_CLOSE) {
      open();
      return;
    }
    unreachable();
    markGap();
    if (!wasOpen || code === CALLER_GONE) checkSignIn();
    reconnecting();
    if (wasOpen && code === SERVICE_RESTART) attempt = 0;
    retryLater();
  };

  const retryLater = () => {
    cancelReconnect = after(reconnectDelayMs(attempt), open);
    attempt += 1;
  };

  const shutDown = () => {
    cancelReconnect?.();
    cancelReconnect = undefined;
    cancelStuck?.();
    cancelStuck = undefined;
    document.removeEventListener("visibilitychange", onVisibility);
    window.removeEventListener("offline", onOffline);
    window.removeEventListener("online", onOnline);
    detach()?.close(1000);
    update({ since: null, state: "closed", stuck: false });
  };

  const reportAgentSubscriptions = () => {
    let open = 0;
    for (const sub of subs.values()) if (sub.kind === "agent") open += 1;
    window.__dispatchLiveViews ??= {};
    window.__dispatchLiveViews.agentSubscriptions = open;
  };
  reportAgentSubscriptions();

  const add = (sub: Subscription) => {
    subs.set(sub.id, sub);
    if (sub.kind === "agent") reportAgentSubscriptions();
    if (retired) {
      failRetired(sub);
      return;
    }
    if (socket !== null) {
      sendSubscribe(sub);
    } else if (cancelReconnect === undefined) {
      document.addEventListener("visibilitychange", onVisibility);
      window.addEventListener("offline", onOffline);
      window.addEventListener("online", onOnline);
      update({ since: null, state: "connecting", stuck: false });
      open();
    }
  };

  const remove = (sub: Subscription, unsubscribe: boolean) => {
    if (subs.get(sub.id) !== sub) return;
    subs.delete(sub.id);
    if (sub.kind === "agent") reportAgentSubscriptions();
    if (sub.kind === "events") sub.cancelRetry?.();
    if (sub.kind === "delivery" && byHash.get(sub.hash) === sub) byHash.delete(sub.hash);
    if (unsubscribe) send({ type: "unsubscribe", sub: sub.id });
    if (subs.size > 0 || idleClose) return;
    idleClose = true;
    queueMicrotask(() => {
      idleClose = false;
      if (subs.size === 0) shutDown();
    });
  };

  const newId = () => {
    nextId += 1;
    return `s${nextId}`;
  };

  const stopCache = cache.subscribe((event) => {
    if (event.type !== "observerRemoved" && event.type !== "removed") return;
    const cached = cache.get(event.query.queryHash);
    if (cached !== undefined && cached !== event.query) return;
    if (event.type === "observerRemoved" && event.query.getObserversCount() > 0) return;
    const sub = byHash.get(event.query.queryHash);
    if (sub === undefined) return;
    remove(sub, true);
    if (event.type === "observerRemoved" && event.query.state.fetchStatus !== "idle") {
      void event.query.cancel({ revert: true });
    }
  });

  return {
    subscribe(queryKey, view) {
      const hash = hashKey(queryKey);
      const previous = byHash.get(hash);
      if (previous !== undefined) remove(previous, true);
      const pending = Promise.withResolvers<DeliveryLiveBody>();
      const sub: DeliverySubscription = {
        kind: "delivery",
        hash,
        id: newId(),
        pending,
        queryKey,
        revs: null,
        seq: null,
        view,
      };
      byHash.set(hash, sub);
      add(sub);
      return pending.promise;
    },
    subscribeEvents(handlers) {
      const sub: EventsSubscription = {
        kind: "events",
        id: newId(),
        handlers,
        gap: false,
        started: false,
        refusals: 0,
        cancelRetry: undefined,
      };
      add(sub);
      return () => remove(sub, true);
    },
    subscribeAgent(sessionId, handlers) {
      const early = woken.get(sessionId);
      if (early === undefined) {
        const sub: AgentSubscription = { kind: "agent", id: newId(), sessionId, handlers };
        add(sub);
        return () => remove(sub, true);
      }
      woken.delete(sessionId);
      let taken = true;
      queueMicrotask(() => {
        if (!taken) return;
        for (let index = 0; index < early.heard.length; index += 1) early.heard[index]?.(handlers);
        early.sub.handlers = handlers;
      });
      return () => {
        taken = false;
        remove(early.sub, true);
      };
    },
    wakeAgent(sessionId) {
      if (woken.has(sessionId)) return;
      for (const sub of subs.values()) {
        if (sub.kind === "agent" && sub.sessionId === sessionId) return;
      }
      const heard: ((handlers: AgentHandlers) => void)[] = [];
      const sub: AgentSubscription = {
        kind: "agent",
        id: newId(),
        sessionId,
        handlers: {
          onResponder: (data) => heard.push((handlers) => handlers.onResponder(data)),
          onReplay: (data) => heard.push((handlers) => handlers.onReplay(data)),
          onFrame: (data, receivedAt, roundTrip) =>
            heard.push((handlers) => handlers.onFrame(data, receivedAt, roundTrip)),
          onEnded: (reason) => heard.push((handlers) => handlers.onEnded(reason)),
          onUnavailable: (code, message) =>
            heard.push((handlers) => handlers.onUnavailable(code, message)),
        },
      };
      woken.set(sessionId, { heard, sub });
      add(sub);
    },
    sleepAgent(sessionId) {
      woken.delete(sessionId);
      for (const sub of [...subs.values()]) {
        if (sub.kind === "agent" && sub.sessionId === sessionId) remove(sub, true);
      }
    },
    state: () => current,
    eventsUp() {
      if (!isOpen) return false;
      for (const sub of subs.values()) {
        if (sub.kind === "events" && sub.started && sub.cancelRetry === undefined) return true;
      }
      return false;
    },
    onState(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
    close() {
      stopCache();
      for (const sub of subs.values()) if (sub.kind === "events") sub.cancelRetry?.();
      subs.clear();
      reportAgentSubscriptions();
      byHash.clear();
      woken.clear();
      shutDown();
    },
  };
}

const sockets = new WeakMap<QueryClient, LiveSocket>();

export function liveSocketFor(queryClient: QueryClient): LiveSocket {
  let live = sockets.get(queryClient);
  if (live === undefined) {
    live = createLiveSocket(queryClient);
    sockets.set(queryClient, live);
  }
  return live;
}

export function liveFeedUp(queryClient: QueryClient): boolean {
  return sockets.get(queryClient)?.eventsUp() === true;
}

const feedBacks = new WeakMap<QueryClient, Set<(replayComplete: boolean) => void>>();

export function onLiveFeedBack(
  queryClient: QueryClient,
  listener: (replayComplete: boolean) => void
): () => void {
  let listeners = feedBacks.get(queryClient);
  if (listeners === undefined) {
    listeners = new Set();
    feedBacks.set(queryClient, listeners);
  }
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

export function useLiveSocketState(): LiveSocketState {
  const live = liveSocketFor(useQueryClient());
  return useSyncExternalStore(live.onState, live.state);
}

export type LiveSocketPill = "none" | "reconnecting" | "stuck";

export function useLiveSocketPill(): LiveSocketPill {
  const live = liveSocketFor(useQueryClient());
  return useSyncExternalStore(live.onState, () => {
    const { stuck, state } = live.state();
    if (stuck) return "stuck";
    return state === "reconnecting" ? "reconnecting" : "none";
  });
}
