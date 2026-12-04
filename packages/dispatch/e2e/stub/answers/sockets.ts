/** Pure socket frame answerers for `/ws/live` and `/ws/doc/{artifact}` (plan D10).
 *
 *  Imports neither Playwright nor any harness module: the stub fixture passes the entries a row is
 *  served and each frame the page sends, and sends back the frames returned here. */
import type { LiveClientFrame, LiveServerFrame, LiveView } from "@legion/contracts/dispatch-api";

import type { StubDocAnswer, StubLiveAnswer } from "./answer";
import { answerHocuspocusFrame, type BuiltDocState, buildDocState } from "./builders/doc";
import { DEFAULT_OPENING_FRAMES, liveHeartbeatFrame, withSubscriptionId } from "./builders/live";
import { type RegisteredState, statesById } from "./states";
import type {
  DocInventoryEntry,
  FixtureRowAnswers,
  FixtureServeItem,
  InventoryEntry,
  LiveInventoryEntry,
} from "./types";

export type SocketTarget =
  | { readonly kind: "live" }
  | { readonly kind: "doc"; readonly path: string };

export type SocketFrame = string | Uint8Array;

export interface LiveSocketOptions {
  readonly states?: ReadonlyMap<string, RegisteredState>;
  /** Whether to fall back to `packages/contracts/fixtures/live/*.json` opening frames when a row
   *  serves no explicit `live` entry for the subscribed view. Defaults to `true`. */
  readonly defaults?: boolean;
}

export interface DocSocketOptions {
  readonly states?: ReadonlyMap<string, RegisteredState>;
}

export type SocketAnswererOptions = LiveSocketOptions & DocSocketOptions;

interface ParsedClientFrame {
  readonly type?: string;
  readonly sub?: string;
  readonly view?: LiveView;
}

function serveItemsOf(
  served: FixtureRowAnswers | readonly FixtureServeItem[]
): readonly FixtureServeItem[] {
  return Array.isArray(served) ? served : (served as FixtureRowAnswers).entries;
}

function itemEntries(item: FixtureServeItem): {
  readonly kind: "single" | "sequence" | "hold";
  readonly entries: readonly InventoryEntry[];
} {
  if ("sequence" in item) return { kind: "sequence", entries: item.sequence };
  if ("hold" in item) return { kind: "hold", entries: [item.hold] };
  return { kind: "single", entries: [item] };
}

function sameWindow(
  a: { readonly preset?: number; readonly from?: string; readonly to?: string },
  b: { readonly preset?: number; readonly from?: string; readonly to?: string }
): boolean {
  return a.preset === b.preset && a.from === b.from && a.to === b.to;
}

/** Whether a served `live` entry's subscribed view matches the view the page subscribed to. */
export function liveViewsMatch(served: LiveView, requested: LiveView): boolean {
  if (served.kind !== requested.kind) return false;
  switch (served.kind) {
    case "events":
      return true;
    case "agent":
      return requested.kind === "agent" && served.session_id === requested.session_id;
    case "legion":
      return requested.kind === "legion" && served.project === requested.project;
    case "legion_issue":
      return requested.kind === "legion_issue" && served.issue === requested.issue;
    case "pipeline":
      return (
        requested.kind === "pipeline" && (served.at === undefined || served.at === requested.at)
      );
    case "timeline":
      return (
        requested.kind === "timeline" &&
        served.query === requested.query &&
        sameWindow(served.window, requested.window)
      );
    case "measures":
      return (
        requested.kind === "measures" &&
        served.query === requested.query &&
        sameWindow(served.window, requested.window)
      );
  }
}

function parseLiveFrame(
  pageFrame: string | LiveClientFrame | ParsedClientFrame
): ParsedClientFrame | undefined {
  if (typeof pageFrame !== "string") return pageFrame;
  try {
    const parsed = JSON.parse(pageFrame) as unknown;
    return typeof parsed === "object" && parsed !== null
      ? (parsed as ParsedClientFrame)
      : undefined;
  } catch {
    return undefined;
  }
}

function extractArtifactId(pathOrUrl: string): string {
  const withoutOrigin =
    pathOrUrl.startsWith("http://") ||
    pathOrUrl.startsWith("https://") ||
    pathOrUrl.startsWith("ws://") ||
    pathOrUrl.startsWith("wss://")
      ? new URL(pathOrUrl).pathname
      : (pathOrUrl.split("?")[0] ?? pathOrUrl);
  const marker = "/ws/doc/";
  const idx = withoutOrigin.indexOf(marker);
  if (idx >= 0) {
    return decodeURIComponent(withoutOrigin.slice(idx + marker.length));
  }
  return decodeURIComponent(withoutOrigin.replace(/^\/+/, ""));
}

interface ResolvedLiveEntry {
  readonly view: LiveView;
  readonly answer: StubLiveAnswer;
}

interface LiveSlot {
  readonly kind: "single" | "sequence" | "hold";
  readonly entries: readonly ResolvedLiveEntry[];
  next: number;
}

function resolveLiveSlots(
  served: FixtureRowAnswers | readonly FixtureServeItem[],
  states: ReadonlyMap<string, RegisteredState>
): LiveSlot[] {
  const slots: LiveSlot[] = [];
  for (const item of serveItemsOf(served)) {
    const { kind, entries } = itemEntries(item);
    const resolved: ResolvedLiveEntry[] = [];
    for (const entry of entries) {
      if (entry.kind !== "live") continue;
      const state = states.get(entry.state);
      if (state === undefined) continue;
      const liveEntry = entry as LiveInventoryEntry;
      resolved.push({
        view: liveEntry.request(state.fixed).subscribe.view,
        answer: liveEntry.answer(state.fixed),
      });
    }
    if (resolved.length > 0) {
      slots.push({ kind, entries: resolved, next: 0 });
    }
  }
  return slots;
}

function resolveDocAnswers(
  served: FixtureRowAnswers | readonly FixtureServeItem[],
  states: ReadonlyMap<string, RegisteredState>
): Map<string, StubDocAnswer> {
  const docs = new Map<string, StubDocAnswer>();
  for (const item of serveItemsOf(served)) {
    const { entries } = itemEntries(item);
    for (const entry of entries) {
      if (entry.kind !== "doc") continue;
      const state = states.get(entry.state);
      if (state === undefined) continue;
      const docEntry = entry as DocInventoryEntry;
      const answer = docEntry.answer(state.fixed);
      const req = docEntry.request(state.fixed);
      docs.set(answer.artifactId, answer);
      if (req.artifactId !== answer.artifactId) {
        docs.set(req.artifactId, answer);
      }
    }
  }
  return docs;
}

function answerLiveFromSlots(
  slots: LiveSlot[],
  pageFrame: string | LiveClientFrame | ParsedClientFrame,
  defaults: boolean
): readonly LiveServerFrame[] {
  const parsed = parseLiveFrame(pageFrame);
  if (parsed === undefined) return [];
  if (parsed.type === "heartbeat") return [liveHeartbeatFrame()];
  if (parsed.type === "unsubscribe") return [];
  if (parsed.type !== "subscribe" || parsed.sub === undefined || parsed.view === undefined) {
    return [];
  }
  for (const slot of slots) {
    const first = slot.entries[0];
    if (first === undefined || !liveViewsMatch(first.view, parsed.view)) continue;
    const index = Math.min(slot.next, slot.entries.length - 1);
    const chosen = slot.entries[index] ?? first;
    if (slot.kind === "sequence") slot.next += 1;
    return chosen.answer.frames.map((frame) => withSubscriptionId(frame, parsed.sub as string));
  }
  if (defaults) {
    const fallback = DEFAULT_OPENING_FRAMES[parsed.view.kind];
    if (fallback !== undefined) {
      return [withSubscriptionId(fallback, parsed.sub)];
    }
  }
  return [];
}

export type LiveInboundFrame =
  | string
  | LiveClientFrame
  | { readonly type: "subscribe"; readonly sub: string; readonly view: LiveView }
  | { readonly type: "heartbeat" };

export interface LiveSocketAnswerer {
  answer(pageFrame: LiveInboundFrame): readonly LiveServerFrame[];
}

/** Creates a synchronous `/ws/live` frame answerer for one row's served entries. */
export function createLiveSocketAnswerer(
  served: FixtureRowAnswers | readonly FixtureServeItem[],
  options: LiveSocketOptions = {}
): LiveSocketAnswerer {
  const states = options.states ?? statesById;
  const defaults = options.defaults ?? true;
  const slots = resolveLiveSlots(served, states);
  return {
    answer(pageFrame) {
      return answerLiveFromSlots(slots, pageFrame, defaults);
    },
  };
}

/** Pure stateless `/ws/live` frame answerer: from the entries a row is served and one frame the
 *  page sent, returns the typed `LiveServerFrame`s to send back in order, carrying the page's
 *  subscription id. */
export function answerLiveFrame(
  served: FixtureRowAnswers | readonly FixtureServeItem[],
  pageFrame: LiveInboundFrame,
  options: LiveSocketOptions = {}
): readonly LiveServerFrame[] {
  return createLiveSocketAnswerer(served, options).answer(pageFrame);
}
export interface DocSocketAnswerer {
  answer(path: string, pageFrame: Uint8Array): readonly Uint8Array[];
}

/** Prepares a synchronous `/ws/doc/{artifact}` frame answerer for one row's served entries by
 *  building the Yjs document state of every served `doc` entry up front. */
export async function createDocSocketAnswerer(
  served: FixtureRowAnswers | readonly FixtureServeItem[],
  options: DocSocketOptions = {}
): Promise<DocSocketAnswerer> {
  const states = options.states ?? statesById;
  const docAnswers = resolveDocAnswers(served, states);
  const built = new Map<string, BuiltDocState>();
  for (const [artifactId, answer] of docAnswers) {
    built.set(artifactId, await buildDocState(answer));
  }
  return {
    answer(path, pageFrame) {
      const artifactId = extractArtifactId(path);
      const docState = built.get(artifactId);
      if (docState === undefined) return [];
      return answerHocuspocusFrame(docState, pageFrame);
    },
  };
}

/** Pure `/ws/doc/{artifact}` frame answerer: from the entries a row is served, the socket path,
 *  and one binary Hocuspocus frame the page sent, returns the binary frames to send back. */
export async function answerDocFrame(
  served: FixtureRowAnswers | readonly FixtureServeItem[],
  path: string,
  pageFrame: Uint8Array,
  options: DocSocketOptions = {}
): Promise<readonly Uint8Array[]> {
  const states = options.states ?? statesById;
  const docAnswers = resolveDocAnswers(served, states);
  const artifactId = extractArtifactId(path);
  const answer = docAnswers.get(artifactId);
  if (answer === undefined) return [];
  const docState = await buildDocState(answer);
  return answerHocuspocusFrame(docState, pageFrame);
}

export interface RowSocketAnswerer {
  answer(socket: SocketTarget, pageFrame: SocketFrame): readonly SocketFrame[];
}

/** Prepares a synchronous combined socket answerer for both `/ws/live` and `/ws/doc/{artifact}`
 *  for one row's served entries, so Playwright `ws.onMessage` handlers run synchronously with no
 *  inter-frame async races. */
export async function createRowSocketAnswerer(
  served: FixtureRowAnswers | readonly FixtureServeItem[],
  options: SocketAnswererOptions = {}
): Promise<RowSocketAnswerer> {
  const live = createLiveSocketAnswerer(served, options);
  const doc = await createDocSocketAnswerer(served, options);
  return {
    answer(socket, pageFrame) {
      if (socket.kind === "live") {
        if (typeof pageFrame !== "string") return [];
        return live.answer(pageFrame).map((frame) => JSON.stringify(frame));
      }
      const bytes =
        pageFrame instanceof Uint8Array ? pageFrame : new TextEncoder().encode(pageFrame);
      return doc.answer(socket.path, bytes);
    },
  };
}

/** Pure unified socket answerer: from the entries a row is served, which socket received the
 *  message (`live` or `doc`), and one frame the page sent, returns the wire frames to send back. */
export async function answerSocketFrame(
  served: FixtureRowAnswers | readonly FixtureServeItem[],
  socket: SocketTarget,
  pageFrame: SocketFrame,
  options: SocketAnswererOptions = {}
): Promise<readonly SocketFrame[]> {
  if (socket.kind === "live") {
    if (typeof pageFrame !== "string") return [];
    return answerLiveFrame(served, pageFrame, options).map((frame) => JSON.stringify(frame));
  }
  const bytes = pageFrame instanceof Uint8Array ? pageFrame : new TextEncoder().encode(pageFrame);
  return answerDocFrame(served, socket.path, bytes, options);
}
