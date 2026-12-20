/**
 * The shell's live-view registry owns pane state, drafts, reading places and the mount budget.
 * Its drafts are the `live` draft store's, which keeps each one in the tab for a reload by the
 * same login (`draft-store.ts`). Each login has a registry of its own (`liveViewsSignedIn`).
 */
import { AGENT_STREAM_WATCH_TTL_MS } from "@legion/contracts/agent-stream";
import { isSessionId } from "@legion/contracts/dispatch-text-rules";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

import { type DraftKind, draftStore } from "../inbox/draft-store";
import { pageStorage, readEntry, shape } from "../writes/tab-storage";
import { DEFAULT_PANE_SHARE } from "./workspace-width";

/** Where a reader was in a view's transcript: the turn they were reading, by the key it carries
 *  in `data-message-id`, and where that turn sat on their screen. `use-live-follow.ts` measures
 *  it and hands it back here, and takes it from here when the view wakes. */
export interface LivePlace {
  readonly id: string;
  /** The same turn's stored key once known, for a waking view that has no local Send alias. */
  readonly dispatchTurn?: string;
  /** Its top edge in pixels below the viewport's own top edge; negative once scrolled past. */
  readonly top: number;
}

/** The state word the workspace displays for each open session. */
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
  // A resumed write can store the file, but it cannot add the reference to the draft.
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

/** What an upload press made in a session's view carries to its finish: one opening of that
 *  view. A person's Close ends it, so an upload pressed before the Close adds nothing to the
 *  draft of a later opening (`finishAttachment`). */
export interface AttachmentTarget {
  readonly sessionId: string;
}

/** One opened session's view, as this store holds it. */
interface Entry {
  awake: boolean;
  place: LivePlace | null;
}

/** One view in the window snapshot below: a word and a number, nothing of what was written.
 *  Exported for the browser check's own reader (`e2e/live-views.ts`). */
export interface LiveViewSnapshot {
  readonly draftChars: number;
  readonly state: LiveViewState;
}

/**
 * What the page reports about its live views on `window`, for a browser check to read (D15).
 * The registry writes `views` and leaves every other key alone, so another owner - the live
 * socket, reporting how many agent subscriptions it holds - reports on the same handle.
 */
export interface DispatchLiveViews {
  views?: Record<string, LiveViewSnapshot>;
  /** How many agent subscriptions the page's one live socket holds now
   *  (`api/live-socket.ts`), which is the live socket's key here, not the registry's. */
  agentSubscriptions?: number;
  [key: string]: unknown;
}

declare global {
  interface Window {
    /** Each opened view's state and draft length (D15). */
    __dispatchLiveViews?: DispatchLiveViews;
    /** Set before the page loads, it turns the sleep rule off: every opened view stays mounted,
     *  which is the negative control of the check that counts what a sleeping view holds. */
    __dispatchNoViewSleep?: boolean;
  }
}

/** One array for every store with nothing mounted, so a host reading `mounted()` re-renders only
 *  when the set itself changes. */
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

/** One registry per login. The last assignment is a fallback for the workspace link. */
export class LiveViews {
  readonly #entries = new Map<string, Entry>();
  readonly #drafts = draftStore("live", LIVE_DRAFTS);
  readonly #listeners = new Set<() => void>();
  /** The upload target of each open session's view, which a person's Close replaces. */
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
  /** Set once its person signs out or another login replaces it (`end`). Old composer and
   *  upload callbacks still hold this registry, and it takes no write from them. */
  #ended = false;

  /** A registry made for a login restores that login's workspace and drafts at once, so the
   *  workspace's own `restore` finds it restored. */
  constructor(login?: string) {
    if (login === undefined) this.#drafts.signedIn(undefined);
    else this.restore(login);
  }

  /** Restore the tab's workspace and drafts for this login. Every stored row starts asleep. */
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

  /** Whether this is the open registry of `login`. */
  isFor(login: string): boolean {
    return !this.#ended && this.#login === login;
  }

  /** `login` signed out. Its own registry ends; for another person, the tab drops the live
   *  drafts it kept for them. */
  signOut(login: string): void {
    if (this.isFor(login)) this.end();
    else this.#drafts.signedOut(login);
  }

  /** Ends this registry: its person signed out, or another login replaced it. It drops that
   *  person's drafts and pending uploads, in the page and in the tab, and the open list, pane
   *  assignment and pane share it holds in the page; the tab keeps those three under the login's
   *  key. It takes no write after this. */
  end(): void {
    if (this.#ended) return;
    this.#ended = true;
    if (this.#login !== null) this.#drafts.signedOut(this.#login);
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

  /** Keep the row of a session named by a link even if there isn't room to show it. */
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
    } catch {
      // The workspace still works in memory when storage is unavailable.
    }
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

  /** A person's Close ends the view: it drops the view's draft and pending uploads, in the page
   *  and in the tab, and its place. An upload pressed before the Close still stores its file,
   *  and adds no reference to any draft. Pins are not view entries. */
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

  /** Only a departure starts a watch window. A return can spend its remaining capacity without
   *  renewing the deadline. A visible split spends the entire budget. */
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

    // The browser's negative control leaves every opened view mounted until explicitly closed.
    if (window.__dispatchNoViewSleep !== true) {
      if (right !== null || (previousRight !== null && left !== null)) {
        this.#clearLinger();
      } else if (previousRight !== null && previousLeft !== null) {
        if (focused === previousRight) this.#startLinger(previousRight, previousLeft);
        else this.#startLinger(previousLeft, previousRight);
      } else if (previousLeft !== null && this.#entries.get(previousLeft)?.awake === true) {
        this.#startLinger(previousLeft);
      } else if (left !== null && this.#preferredLinger !== null) {
        // Returning to one pane leaves room for the preferred watch, or its fallback when
        // the preferred pane is already visible. Neither gets a new deadline.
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

  /** An invalid address shows no registered view and does not change the saved workspace. */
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

  /** What the person has written to `sessionId` and not sent. */
  draft(sessionId: string): string {
    return this.#drafts.read(sessionId).text;
  }

  /** Writes the view's unsent text without changing its attachment status or putting the
   *  session in the open list. A composer saves once more as it unmounts, which must not
   *  recreate a closed view's draft. */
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

  /** The target an upload press made in `sessionId`'s view now carries (`AttachmentTarget`). */
  attachmentTarget(sessionId: string): AttachmentTarget {
    let target = this.#targets.get(sessionId);
    if (target === undefined) {
      target = { sessionId };
      this.#targets.set(sessionId, target);
    }
    return target;
  }

  /** Counts `count` uploads out for `sessionId`'s draft. A press made for an opening of the view
   *  that a Close has ended counts for no draft. */
  startAttachments(sessionId: string, count: number, target?: AttachmentTarget): void {
    if (target !== undefined && target !== this.#targets.get(sessionId)) return;
    const draft = this.#drafts.read(sessionId);
    this.#setDraft(sessionId, { ...draft, pendingAttachments: draft.pendingAttachments + count });
  }

  /** Whether this upload still belongs to an open view with a count to finish. A stale
   *  settlement must run neither a native append nor the draft writer's append callback. */
  acceptsAttachment(sessionId: string, target: AttachmentTarget): boolean {
    return (
      !this.#ended &&
      this.#open.includes(sessionId) &&
      target === this.#targets.get(sessionId) &&
      this.#drafts.read(sessionId).pendingAttachments > 0
    );
  }

  /** Clears one pending attachment in the same write that appends its reference, if any. An
   *  upload pressed for an opening of the view that a Close has ended changes no draft. */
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

  /** Writes the draft of an open session, here and in the tab; an ended registry, or a session
   *  a Close has taken out of the open list, takes no draft. */
  #setDraft(sessionId: string, draft: LiveDraft): void {
    if (this.#ended || !this.#open.includes(sessionId)) return;
    this.#drafts.set(sessionId, draft);
    const reported = window.__dispatchLiveViews?.views;
    if (reported !== undefined && Object.hasOwn(reported, sessionId)) {
      reported[sessionId] = { draftChars: draft.text.length, state: this.state(sessionId) };
    }
    this.#notify();
  }

  /** Where the reader was in `sessionId`'s transcript, or `null` when they were following its
   *  live end. */
  place(sessionId: string): LivePlace | null {
    return this.#entries.get(sessionId)?.place ?? null;
  }

  setPlace(sessionId: string, place: LivePlace | null): void {
    const entry = this.#entries.get(sessionId);
    const held = entry?.place;
    // The same turn at the same offset is where the reader already was, which tells nobody
    // anything: the hook reports the place on every scroll event it answers.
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

  subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => {
      this.#listeners.delete(listener);
    };
  };

  #entry(sessionId: string): Entry {
    let entry = this.#entries.get(sessionId);
    if (entry === undefined) {
      entry = { awake: false, place: null };
      this.#entries.set(sessionId, entry);
    }
    return entry;
  }

  /** A sleeping view keeps its entry but holds no live conversation. */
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

  /** The snapshot a browser check reads: a word and a number per opened session. */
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

/** The live views of this app. AuthGate sets the login before the authenticated shell mounts. */
export function liveViewsOf(client: QueryClient): LiveViews {
  let views = registries.get(client);
  if (views === undefined) {
    views = new LiveViews();
    registries.set(client, views);
  }
  return views;
}

/** Reuses an open registry for the same login. A different login replaces it. */
export function liveViewsSignedIn(client: QueryClient, login: string | undefined): void {
  // A lapse leaves the registry and its drafts alone.
  if (login === undefined) return;
  const previous = registries.get(client);
  if (previous?.isFor(login)) return;
  previous?.end();
  registries.set(client, new LiveViews(login));
}

/** Clears the signed-out person's live drafts from the page and the tab, and their workspace
 *  from the page. */
export function liveViewsSignedOut(client: QueryClient, login: string): void {
  liveViewsOf(client).signOut(login);
}

export function useLiveViews(): LiveViews {
  return liveViewsOf(useQueryClient());
}

/** The state word for a row in the workspace. */
export function useLiveViewState(sessionId: string): LiveViewState {
  const views = useLiveViews();
  return useSyncExternalStore(views.subscribe, () => views.state(sessionId));
}

/** The sessions whose views the shell mounts now, re-rendering only when that set changes. */
export function useMountedLiveViews(): readonly string[] {
  const views = useLiveViews();
  return useSyncExternalStore(views.subscribe, views.mounted);
}
