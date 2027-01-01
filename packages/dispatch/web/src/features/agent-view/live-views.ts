import { AGENT_STREAM_WATCH_TTL_MS } from "@legion/contracts/agent-stream-constants";
import { isSessionId } from "@legion/contracts/dispatch-text-rules";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import { defineDraftStore } from "../../contributions/draft";
import { type DraftKind, draftStore } from "../writes/draft-store";
import { pageStorage, readEntry, shape } from "../writes/tab-storage";
import { DEFAULT_PANE_SHARE } from "./workspace-width";

export interface LivePlace {
  readonly id: string;
  readonly dispatchTurn?: string;
  readonly top: number;
}

export type LiveViewState = "live" | "live 30s" | "asleep";

interface LiveDraft {
  readonly text: string;
  readonly pendingAttachments: number;
  readonly interruptedAttachment: boolean;
}

const EMPTY_DRAFT: LiveDraft = { interruptedAttachment: false, pendingAttachments: 0, text: "" };

const LIVE_DRAFTS: DraftKind<LiveDraft> = {
  empty: EMPTY_DRAFT,
  fields: ({ interruptedAttachment, pendingAttachments }) => ({
    unfinishedAttachment: interruptedAttachment || pendingAttachments > 0,
  }),
  isEmpty: ({ interruptedAttachment, pendingAttachments, text }) =>
    text === "" && pendingAttachments === 0 && !interruptedAttachment,
  kept: ({ text }) => text,
  parse: (text, entry) => ({
    interruptedAttachment: entry.unfinishedAttachment === true,
    pendingAttachments: 0,
    text,
  }),
  same: (left, right) =>
    left.text === right.text &&
    left.pendingAttachments === right.pendingAttachments &&
    left.interruptedAttachment === right.interruptedAttachment,
};

export interface AttachmentTarget {
  readonly sessionId: string;
}

interface Entry {
  awake: boolean;
  hadActivity: boolean;
  place: LivePlace | null;
}

export interface LiveViewSnapshot {
  readonly draftChars: number;
  readonly state: LiveViewState;
}

export interface DispatchLiveViews {
  views?: Record<string, LiveViewSnapshot>;
  agentSubscriptions?: number;
  [key: string]: unknown;
}

declare global {
  interface Window {
    __dispatchLiveViews?: DispatchLiveViews;
    __dispatchNoViewSleep?: boolean;
  }
}

const NOTHING_MOUNTED: readonly string[] = [];

const openStorageKey = (login: string) => `dispatch.agents.open:${login}`;
const assignmentStorageKey = (login: string) => `dispatch.agents.last-live:${login}`;
const shareStorageKey = (login: string) => `dispatch.agents.pane-share:${login}`;
const storedArray = shape.array(shape.unknown);
const storedSessionId = (id: unknown): id is string => shape.string(id) && isSessionId(id);

interface PaneAssignment {
  left: string;
  right: string | null;
}

export class LiveViews {
  readonly #entries = new Map<string, Entry>();
  readonly #drafts = draftStore("live", LIVE_DRAFTS);
  readonly #listeners = new Set<() => void>();
  readonly #targets = new Map<string, AttachmentTarget>();
  #left: string | null = null;
  #right: string | null = null;
  #linger: number | undefined;
  #preferredLinger: string | null = null;
  #fallbackLinger: string | null = null;
  #last: PaneAssignment | null = null;
  #mounted: readonly string[] = NOTHING_MOUNTED;
  #open: readonly string[] = NOTHING_MOUNTED;
  #paneShare = DEFAULT_PANE_SHARE;
  #login: string | null = null;
  #ended = false;

  constructor(login?: string) {
    if (login === undefined) this.#drafts.signedIn(undefined);
    else this.restore(login);
  }

  restore(login: string): void {
    if (this.#ended || login === this.#login) return;
    this.#reset();
    this.#login = login;
    this.#drafts.signedIn(login);
    const storage = pageStorage();
    if (storage !== undefined) {
      const stored = readEntry(storage, openStorageKey(login));
      if (storedArray(stored)) this.#open = [...new Set(stored.filter(storedSessionId))];

      const last = readEntry(storage, assignmentStorageKey(login));
      if (storedArray(last)) {
        const [left, right] = last.filter(
          (id): id is string => shape.string(id) && this.#open.includes(id)
        );
        if (left !== undefined) {
          this.#last = { left, right: right !== left ? (right ?? null) : null };
        }
      }

      const share = readEntry(storage, shareStorageKey(login));
      if (shape.number(share) && share > 0 && share < 1) this.#paneShare = share;
    }
    this.#changed();
  }

  isFor(login: string): boolean {
    return !this.#ended && this.#login === login;
  }

  signOut(login: string): void {
    this.#drafts.signedOut(login);
    if (this.isFor(login)) this.end();
  }

  end(): void {
    if (this.#ended) return;
    this.#ended = true;
    this.#drafts.reload();
    this.#reset();
    this.#login = null;
    this.#changed();
  }

  #reset(): void {
    this.#clearLinger();
    this.#last = null;
    this.#paneShare = DEFAULT_PANE_SHARE;
    this.#entries.clear();
    this.#targets.clear();
    this.#open = NOTHING_MOUNTED;
    this.#left = null;
    this.#right = null;
  }

  opened = (login: string): readonly string[] =>
    login === this.#login ? this.#open : NOTHING_MOUNTED;
  mounted = (): readonly string[] => this.#mounted;

  lastAssignment(login: string): PaneAssignment | null {
    return login === this.#login ? this.#last : null;
  }

  paneShare(login: string): number {
    return login === this.#login ? this.#paneShare : DEFAULT_PANE_SHARE;
  }

  setPaneShare(login: string, share: number): void {
    if (login !== this.#login || share === this.#paneShare) return;
    this.#paneShare = share;
    this.#save(shareStorageKey, share);
    this.#notify();
  }

  #remember(left: string | null, right: string | null): void {
    if (left === (this.#last?.left ?? null) && right === (this.#last?.right ?? null)) return;
    this.#last = left === null ? null : { left, right };
    this.#save(assignmentStorageKey, [left, right]);
  }

  keepOpen(sessionId: string): void {
    if (this.#login === null) return;
    if (this.#addOpen(sessionId)) {
      this.#saveOrder();
      this.#changed();
    }
  }

  #addOpen(sessionId: string): boolean {
    if (!isSessionId(sessionId) || this.#open.includes(sessionId)) return false;
    this.#open = [...this.#open, sessionId];
    return true;
  }

  #saveOrder(): void {
    this.#save(openStorageKey, this.#open);
  }

  #save(key: (login: string) => string, value: unknown): void {
    if (this.#login === null) return;
    try {
      pageStorage()?.setItem(key(this.#login), JSON.stringify(value));
    } catch {}
  }

  reorder(sessionId: string, to: number): void {
    const from = this.#open.indexOf(sessionId);
    if (from < 0 || to < 0 || to >= this.#open.length || from === to) return;
    const order = [...this.#open];
    order.splice(from, 1);
    order.splice(to, 0, sessionId);
    this.#open = order;
    this.#saveOrder();
    this.#changed();
  }

  close(sessionId: string): void {
    if (!this.#open.includes(sessionId)) return;
    this.#open = this.#open.filter((id) => id !== sessionId);
    this.#entries.delete(sessionId);
    this.#targets.delete(sessionId);
    this.#drafts.set(sessionId, EMPTY_DRAFT);
    if (this.#last?.left === sessionId) this.#remember(this.#last.right, null);
    else if (this.#last?.right === sessionId) this.#remember(this.#last.left, null);
    if (this.#preferredLinger === sessionId) {
      this.#preferredLinger = this.#fallbackLinger;
      this.#fallbackLinger = null;
    } else if (this.#fallbackLinger === sessionId) {
      this.#fallbackLinger = null;
    }
    if (this.#preferredLinger === null) this.#clearLinger();
    this.#saveOrder();
    this.#changed();
  }

  #clearLinger(): void {
    window.clearTimeout(this.#linger);
    this.#linger = undefined;
    this.#preferredLinger = null;
    this.#fallbackLinger = null;
  }

  #startLinger(preferred: string, fallback: string | null = null): void {
    this.#clearLinger();
    this.#preferredLinger = preferred;
    this.#fallbackLinger = fallback;
    this.#linger = window.setTimeout(() => {
      if (this.#preferredLinger !== null) this.#sleep(this.#preferredLinger);
      if (this.#fallbackLinger !== null) this.#sleep(this.#fallbackLinger);
      this.#clearLinger();
      this.#changed();
    }, AGENT_STREAM_WATCH_TTL_MS);
  }

  show(left: string | null, right: string | null = null, focused: string | null = null): void {
    if (this.#login === null || (left !== null && !isSessionId(left))) return;
    if (left === null || right === left || (right !== null && !isSessionId(right))) right = null;
    if (left === this.#left && right === this.#right) return;
    const previousLeft = this.#left;
    const previousRight = this.#right;
    this.#left = left;
    this.#right = right;

    const addedLeft = left !== null && this.#addOpen(left);
    const addedRight = right !== null && this.#addOpen(right);
    if (addedLeft || addedRight) this.#saveOrder();
    if (left !== null) this.#remember(left, right);

    if (window.__dispatchNoViewSleep !== true) {
      if (right !== null || (previousRight !== null && left !== null)) {
        this.#clearLinger();
      } else if (previousRight !== null && previousLeft !== null) {
        if (focused === previousRight) this.#startLinger(previousRight, previousLeft);
        else this.#startLinger(previousLeft, previousRight);
      } else if (previousLeft !== null && this.#entries.get(previousLeft)?.awake === true) {
        this.#startLinger(previousLeft);
      } else if (left !== null && this.#preferredLinger !== null) {
        if (this.#preferredLinger === left) this.#preferredLinger = this.#fallbackLinger;
        this.#fallbackLinger = null;
        if (this.#preferredLinger === null) this.#clearLinger();
      }
      for (const id of this.#mounted) {
        if (
          id !== left &&
          id !== right &&
          id !== this.#preferredLinger &&
          id !== this.#fallbackLinger
        ) {
          this.#sleep(id);
        }
      }
    }
    if (left !== null) this.#entry(left).awake = true;
    if (right !== null) this.#entry(right).awake = true;
    this.#changed();
  }

  sleepAll(): void {
    this.#left = null;
    this.#right = null;
    if (window.__dispatchNoViewSleep !== true) {
      this.#clearLinger();
      for (const id of this.#mounted) this.#sleep(id);
    }
    this.#changed();
  }

  state(sessionId: string): LiveViewState {
    if (this.#entries.get(sessionId)?.awake !== true) return "asleep";
    return sessionId === this.#left || sessionId === this.#right ? "live" : "live 30s";
  }

  draft(sessionId: string): string {
    return this.#drafts.read(sessionId).text;
  }

  setDraft(sessionId: string, text: string): void {
    const draft = this.#drafts.read(sessionId);
    if (draft.text !== text) this.#setDraft(sessionId, { ...draft, text });
  }

  pendingAttachments(sessionId: string): number {
    return this.#drafts.read(sessionId).pendingAttachments;
  }

  hasInterruptedAttachment(sessionId: string): boolean {
    return this.#drafts.read(sessionId).interruptedAttachment;
  }

  attachmentTarget(sessionId: string): AttachmentTarget {
    let target = this.#targets.get(sessionId);
    if (target === undefined) {
      target = { sessionId };
      this.#targets.set(sessionId, target);
    }
    return target;
  }

  startAttachments(sessionId: string, count: number, target?: AttachmentTarget): void {
    if (target !== undefined && target !== this.#targets.get(sessionId)) return;
    const draft = this.#drafts.read(sessionId);
    this.#setDraft(sessionId, { ...draft, pendingAttachments: draft.pendingAttachments + count });
  }

  acceptsAttachment(sessionId: string, target: AttachmentTarget): boolean {
    return (
      !this.#ended &&
      this.#open.includes(sessionId) &&
      target === this.#targets.get(sessionId) &&
      this.#drafts.read(sessionId).pendingAttachments > 0
    );
  }

  finishAttachment(
    sessionId: string,
    target: AttachmentTarget,
    append?: (text: string) => string
  ): void {
    if (!this.acceptsAttachment(sessionId, target)) return;
    const draft = this.#drafts.read(sessionId);
    this.#setDraft(sessionId, {
      ...draft,
      pendingAttachments: draft.pendingAttachments - 1,
      text: append === undefined ? draft.text : append(draft.text),
    });
  }

  dismissInterruptedAttachment(sessionId: string): void {
    const draft = this.#drafts.read(sessionId);
    if (draft.interruptedAttachment) {
      this.#setDraft(sessionId, { ...draft, interruptedAttachment: false });
    }
  }

  #setDraft(sessionId: string, draft: LiveDraft): void {
    if (this.#ended || !this.#open.includes(sessionId)) return;
    this.#drafts.set(sessionId, draft);
    const reported = window.__dispatchLiveViews?.views;
    if (reported !== undefined && Object.hasOwn(reported, sessionId)) {
      reported[sessionId] = { draftChars: draft.text.length, state: this.state(sessionId) };
    }
    this.#notify();
  }

  place(sessionId: string): LivePlace | null {
    return this.#entries.get(sessionId)?.place ?? null;
  }

  setPlace(sessionId: string, place: LivePlace | null): void {
    const entry = this.#entries.get(sessionId);
    const held = entry?.place;
    if (
      entry === undefined ||
      (held?.id === place?.id &&
        held?.top === place?.top &&
        held?.dispatchTurn === place?.dispatchTurn)
    ) {
      return;
    }
    entry.place = place;
    this.#notify();
  }

  hadActivity(sessionId: string): boolean {
    return this.#entries.get(sessionId)?.hadActivity ?? false;
  }

  rememberActivity(sessionId: string): void {
    const entry = this.#entries.get(sessionId);
    if (entry !== undefined) entry.hadActivity = true;
  }

  subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => {
      this.#listeners.delete(listener);
    };
  };

  #entry(sessionId: string): Entry {
    let entry = this.#entries.get(sessionId);
    if (entry === undefined) {
      entry = { awake: false, hadActivity: false, place: null };
      this.#entries.set(sessionId, entry);
    }
    return entry;
  }

  #sleep(sessionId: string): void {
    const entry = this.#entries.get(sessionId);
    if (entry === undefined) return;
    entry.awake = false;
  }

  #changed(): void {
    const mounted: string[] = [];
    for (const [sessionId, entry] of this.#entries) {
      if (entry.awake) mounted.push(sessionId);
    }
    if (
      mounted.length !== this.#mounted.length ||
      mounted.some((sessionId, index) => sessionId !== this.#mounted[index])
    ) {
      this.#mounted = mounted.length === 0 ? NOTHING_MOUNTED : mounted;
    }
    this.#report();
    this.#notify();
  }

  #notify(): void {
    for (const listener of this.#listeners) listener();
  }

  #report(): void {
    const views = Object.fromEntries(
      this.#open.map((sessionId) => [
        sessionId,
        { draftChars: this.draft(sessionId).length, state: this.state(sessionId) },
      ])
    );
    window.__dispatchLiveViews ??= {};
    window.__dispatchLiveViews.views = views;
  }
}

const registries = new WeakMap<QueryClient, LiveViews>();

export function liveViewsOf(client: QueryClient): LiveViews {
  let views = registries.get(client);
  if (views === undefined) {
    views = new LiveViews();
    registries.set(client, views);
  }
  return views;
}

export function liveViewsSignedIn(client: QueryClient, login: string | undefined): void {
  if (login === undefined) return;
  const previous = registries.get(client);
  if (previous?.isFor(login)) return;
  previous?.end();
  registries.set(client, new LiveViews(login));
}

export function liveViewsSignedOut(client: QueryClient, login: string): void {
  liveViewsOf(client).signOut(login);
}

export const liveDraftStore = defineDraftStore({
  id: "live",
  names: ["live"],
  signedIn: liveViewsSignedIn,
  signedOut: liveViewsSignedOut,
});

export function useLiveViews(): LiveViews {
  return liveViewsOf(useQueryClient());
}

export function useLiveViewState(sessionId: string): LiveViewState {
  const views = useLiveViews();
  return useSyncExternalStore(views.subscribe, () => views.state(sessionId));
}

export function useMountedLiveViews(): readonly string[] {
  const views = useLiveViews();
  return useSyncExternalStore(views.subscribe, views.mounted);
}
