/** The shell's live-view registry owns the open order, drafts, reading places and mount budget. */
import { AGENT_STREAM_WATCH_TTL_MS } from "@legion/contracts/agent-stream";
import { isSessionId } from "@legion/contracts/dispatch-text-rules";
import { type QueryClient, useQueryClient } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";

/** Where a reader was in a view's transcript: the turn they were reading, by the key it carries
 *  in `data-message-id`, and where that turn sat on their screen. `use-live-follow.ts` measures
 *  it and hands it back here, and takes it from here when the view wakes. */
export interface LivePlace {
  readonly id: string;
  /** Its top edge in pixels below the viewport's own top edge; negative once scrolled past. */
  readonly top: number;
}

/** The state word the workspace displays for each open session. */
export type LiveViewState = "live" | "live 30s" | "asleep";

/** One opened session's view, as this store holds it. */
interface Entry {
  awake: boolean;
  draft: string;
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

/** One registry per query client. A pane assignment comes from the address, never storage. */
export class LiveViews {
  readonly #entries = new Map<string, Entry>();
  readonly #listeners = new Set<() => void>();
  #left: string | null = null;
  #right: string | null = null;
  #linger: number | undefined;
  #mounted: readonly string[] = NOTHING_MOUNTED;
  #open: readonly string[] = NOTHING_MOUNTED;
  // Undefined is a standalone store. Null is an authenticated workspace after sign-out.
  #login: string | null | undefined;

  /** Restore only the order. Each stored row starts asleep until the address asks for its view. */
  restore(login: string): void {
    if (login === this.#login) return;
    this.#reset();
    this.#login = login;
    try {
      const stored: unknown = JSON.parse(
        window.sessionStorage.getItem(openStorageKey(login)) ?? "[]"
      );
      if (Array.isArray(stored)) {
        this.#open = [
          ...new Set(
            stored.filter((id): id is string => typeof id === "string" && isSessionId(id))
          ),
        ];
      }
    } catch {
      // A blocked store or an old value does not stop the address from opening a view.
    }
    this.#changed();
  }

  signOut(login: string): void {
    if (login !== this.#login) return;
    this.#reset();
    this.#login = null;
    this.#changed();
  }

  #reset(): void {
    window.clearTimeout(this.#linger);
    this.#linger = undefined;
    this.#entries.clear();
    this.#open = NOTHING_MOUNTED;
    this.#left = null;
    this.#right = null;
  }

  opened = (): readonly string[] => this.#open;
  mounted = (): readonly string[] => this.#mounted;

  /** Keep the row of a session named by a link even if there isn't room to show it. */
  keepOpen(sessionId: string): void {
    if (this.#addOpen(sessionId)) {
      this.#saveOrder();
      this.#changed();
    }
  }

  #addOpen(sessionId: string): boolean {
    if (this.#open.includes(sessionId)) return false;
    this.#open = [...this.#open, sessionId];
    return true;
  }

  #saveOrder(): void {
    if (typeof this.#login !== "string") return;
    try {
      window.sessionStorage.setItem(openStorageKey(this.#login), JSON.stringify(this.#open));
    } catch {
      // The order still works in memory when storage is unavailable.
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

  /** Explicit Close ends the view and drops its draft and place. Pins are not view entries. */
  close(sessionId: string): void {
    if (!this.#open.includes(sessionId)) return;
    this.#open = this.#open.filter((id) => id !== sessionId);
    this.#entries.delete(sessionId);
    this.#saveOrder();
    this.#changed();
  }

  /** One visible view may keep the previous one for 30s. A split spends the entire budget,
   *  including the transition into or out of it. */
  show(left: string | null, right: string | null = null): void {
    if (right === left) right = null;
    if (left === this.#left && right === this.#right) return;
    const previous = this.#left;
    const lingering =
      this.#right === null &&
      right === null &&
      previous !== left &&
      previous !== null &&
      this.#entries.get(previous)?.awake === true
        ? previous
        : null;
    this.#left = left;
    this.#right = right;
    window.clearTimeout(this.#linger);
    this.#linger = undefined;

    const addedLeft = left !== null && this.#addOpen(left);
    const addedRight = right !== null && this.#addOpen(right);
    if (addedLeft || addedRight) this.#saveOrder();

    // The browser's negative control leaves every opened view mounted until explicitly closed.
    if (window.__dispatchNoViewSleep !== true) {
      for (const id of this.#mounted) {
        if (id !== left && id !== right && id !== lingering) this.#sleep(id);
      }
      if (lingering !== null) {
        this.#linger = window.setTimeout(() => {
          this.#linger = undefined;
          this.#sleep(lingering);
          this.#changed();
        }, AGENT_STREAM_WATCH_TTL_MS);
      }
    }
    if (left !== null) this.#entry(left).awake = true;
    if (right !== null) this.#entry(right).awake = true;
    this.#changed();
  }

  state(sessionId: string): LiveViewState {
    if (this.#entries.get(sessionId)?.awake !== true) return "asleep";
    return sessionId === this.#left || sessionId === this.#right ? "live" : "live 30s";
  }

  /** What the person has written to `sessionId` and not sent. */
  draft(sessionId: string): string {
    return this.#entries.get(sessionId)?.draft ?? "";
  }

  /** Writes the unsent text without putting the session in the open list. */
  setDraft(sessionId: string, text: string): void {
    // A composer saves once more as it unmounts. That must not recreate a closed entry.
    const entry =
      this.#login === undefined && text !== ""
        ? this.#entry(sessionId)
        : this.#entries.get(sessionId);
    if (entry === undefined || entry.draft === text) return;
    entry.draft = text;
    const reported = window.__dispatchLiveViews?.views;
    if (reported !== undefined && Object.hasOwn(reported, sessionId)) {
      reported[sessionId] = { draftChars: text.length, state: this.state(sessionId) };
    }
    this.#notify();
  }

  /** Where the reader was in `sessionId`'s transcript, or `null` when they were following its
   *  live end. */
  place(sessionId: string): LivePlace | null {
    return this.#entries.get(sessionId)?.place ?? null;
  }

  setPlace(sessionId: string, place: LivePlace | null): void {
    const entry =
      this.#login === undefined && place !== null
        ? this.#entry(sessionId)
        : this.#entries.get(sessionId);
    const held = entry?.place;
    // The same turn at the same offset is where the reader already was, which tells nobody
    // anything: the hook reports the place on every scroll event it answers.
    if (entry === undefined || (held?.id === place?.id && held?.top === place?.top)) return;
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
      entry = { awake: false, draft: "", place: null };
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

/** The live views that live with `client`: one store per app, as there is one client. */
export function liveViewsOf(client: QueryClient): LiveViews {
  let views = registries.get(client);
  if (views === undefined) {
    views = new LiveViews();
    registries.set(client, views);
  }
  return views;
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
