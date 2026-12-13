/**
 * The measure's own live subscription: the observer page. Playwright runs under Node, and `ws` is
 * no dependency of this package, so the observer is a browser context of its own, signed in as
 * `observer`, whose page loads a server path that is not the app (`/auth/whoami`, so it draws no
 * app and subscribes nothing of its own) and opens its socket inside `page.evaluate`, subscribing
 * to the events view and passing each frame out through a function the page is given
 * (`page.exposeFunction`; `e2e/pick-writes.ts` passes its values out the same way, through
 * `page.exposeBinding`).
 *
 * The page opens that socket at the address the app's own builder gives (`liveSocketAddress`,
 * `web/src/api/live-socket-url.ts`), naming in `web_build` the entry chunk that the server's
 * `index.html` loads, which the observer reads from the server before the page opens the socket:
 * Dispatch refuses a signed-in live socket that names no build
 * (`packages/envoy/internal/dispatch/api/live_socket.go`), and a page on `/auth/whoami` loads no
 * entry chunk of its own to name.
 *
 * It is no measured tab: no count holds its traffic, and its context has no clock of the
 * measure's, so the measure's steps never move it. The events view sends every committed event
 * to every socket in id order (`packages/envoy/internal/dispatch/api/live_events.go`), so the
 * observer sees every event of the instance, the class event and the marker among them.
 *
 * A run outlives its socket. Dispatch closes every `/ws/live` socket once it reaches its age, 4001
 * (`packages/envoy/internal/dispatch/api/live_socket.go`), and a restart (1012), a page that fell
 * behind (1013) or a dropped connection (1006) closes one too; it ends an events subscription
 * with an `ended` frame where its feed fell behind. So once the events view has started, the
 * observer resumes it as the app's own socket does (`web/src/api/live-socket.ts`): it opens a new
 * socket, or subscribes again on the open one, resuming after the newest event it holds, at once
 * after a rotation or an `ended` and after a short backoff otherwise. Dispatch replays every
 * event after that id, and the observer records each id once, so `events` holds each event once
 * and in order however often the socket rotated. Where Dispatch could not replay them all
 * (`replay_complete` false on a resumed start), the events it skipped are missing from `events`,
 * and the observer records that gap (`gaps`): the measure makes a window whose span a gap fell in
 * UNKNOWN (`e2e/tab-work.e2e.ts`), and a gap that skipped a window's marker leaves the measure's
 * wait for the marker to time out.
 *
 * What the observer does on each frame and each end of a socket is `stepObserver`'s, which
 * `e2e/__tests__/tab-work-observer.test.ts` holds case by case; the page only carries it out.
 */

import { LIVE_SOCKET_MAX_AGE_CLOSE, type LiveSubscribe } from "@legion/contracts";
import type { Browser, BrowserContext } from "@playwright/test";

import { liveSocketAddress } from "../../web/src/api/live-socket-url";
import { devSignInPath } from "../api";
import { entryChunkIn } from "../harness-processes";
import { AUTH_PREFIX } from "./reads";
import { type EventReading, type ServerFrameReading, serverFrame } from "./window";

/** The name the observer page's frames come out under. */
const FRAME_BINDING = "__tabWorkObserverFrame";
/** The name the observer page says its socket failed or closed under. */
const END_BINDING = "__tabWorkObserverEnd";
/** The `sub` the observer subscribes the events view under. */
const OBSERVER_SUB = "observer";

/** The wait before each try to resume the events view, by how many tries in a row came to no
 *  start: the last is the wait before every later try. A rotation or an `ended` after a start
 *  resumes at once, as the app's socket does. */
export const RESUME_BACKOFF_MS = [50, 100, 250, 500, 1000] as const;

/** A resume Dispatch answered with no replay: the events after `resumedAfter`, through
 *  `startedAfter`, may be missing from the observer's `events`. */
export interface ObserverGap {
  /** The id the observer resumed after: the newest event it held. */
  readonly resumedAfter: string;
  /** The id the resumed events view started after (its `events_start`'s `since`). */
  readonly startedAfter: string;
}

/** The observer, as `openObserver` gives it to the measure. */
export interface Observer {
  /** Every frame it received, on every socket it opened, in order. */
  readonly frames: readonly string[];
  /** Every event among them, each once, in order. */
  readonly events: readonly EventReading[];
  /** Every resume Dispatch answered with no replay, in order. */
  readonly gaps: readonly ObserverGap[];
  /** Settles once the events view was sent its `events_start`; fails, naming why, where the server
   *  refused or ended the subscribe or the socket failed or closed before it. */
  readonly started: Promise<void>;
  /** Stops every resume and closes the observer's context. */
  close(): Promise<void>;
}

/** Where the observer's events view stands: its first subscribe sent (`starting`), started,
 *  waiting for the start of a resume (`resuming`), failed before its first start, or closed by
 *  the measure. */
export type ObserverPhase = "starting" | "started" | "resuming" | "failed" | "closed";

/** The observer's events view, which `stepObserver` moves: its phase, the newest event id it
 *  holds (or the id its first start began after, before any event), how many tries to resume came
 *  to no start in a row, and every event and gap it recorded. */
export interface ObserverFeed {
  readonly sub: string;
  phase: ObserverPhase;
  cursor: string | null;
  attempt: number;
  readonly events: EventReading[];
  readonly gaps: ObserverGap[];
  /** The id of every event in `events`, so an event sent again is recorded once. */
  readonly recorded: Set<string>;
}

/** The events view of `sub` before its first subscribe is sent. */
export function observerFeed(sub: string): ObserverFeed {
  return {
    attempt: 0,
    cursor: null,
    events: [],
    gaps: [],
    phase: "starting",
    recorded: new Set(),
    sub,
  };
}

/** What happened to the observer's socket: a frame came, it closed with `code`, it failed with no
 *  close code, or the measure closed the observer. */
export type ObserverInput =
  | { readonly input: "frame"; readonly frame: ServerFrameReading }
  | { readonly input: "closed"; readonly code: number }
  | { readonly input: "failed" }
  | { readonly input: "stopped" };

/** What the observer does next: nothing, settle `started` or fail it, or send `subscribe` after
 *  `delayMs`, on a new socket (`reconnect`) or on the open one (`resubscribe`). */
export type ObserverAction =
  | { readonly action: "none" }
  | { readonly action: "started" }
  | { readonly action: "fail"; readonly why: string }
  | {
      readonly action: "reconnect" | "resubscribe";
      readonly delayMs: number;
      readonly subscribe: LiveSubscribe;
    };

const NONE: ObserverAction = { action: "none" };

/** The subscribe of the events view of `sub`, resuming after `since` where it is not null. */
export function subscribeFrame(sub: string, since: string | null): LiveSubscribe {
  return since === null
    ? { sub, type: "subscribe", view: { kind: "events" } }
    : { resume: { since }, sub, type: "subscribe", view: { kind: "events" } };
}

function failed(feed: ObserverFeed, why: string): ObserverAction {
  feed.phase = "failed";
  return { action: "fail", why };
}

/** Subscribes again after the newest event the feed holds, at once or after the backoff its tries
 *  in a row have reached. */
function resume(
  feed: ObserverFeed,
  action: "reconnect" | "resubscribe",
  atOnce: boolean
): ObserverAction {
  const delayMs = atOnce
    ? 0
    : RESUME_BACKOFF_MS[Math.min(feed.attempt, RESUME_BACKOFF_MS.length - 1)];
  if (!atOnce) feed.attempt += 1;
  feed.phase = "resuming";
  return { action, delayMs, subscribe: subscribeFrame(feed.sub, feed.cursor) };
}

function takeFrame(feed: ObserverFeed, frame: ServerFrameReading): ObserverAction {
  switch (frame.type) {
    case "event":
      if (frame.sub !== feed.sub || feed.recorded.has(frame.event.eventId)) return NONE;
      feed.recorded.add(frame.event.eventId);
      feed.events.push(frame.event);
      feed.cursor = frame.event.eventId;
      return NONE;
    case "events_start": {
      if (frame.sub !== feed.sub) return NONE;
      const first = feed.phase === "starting";
      // No event of a subscription comes before its start, so a resume's feed still holds the
      // cursor its subscribe resumed after.
      if (feed.phase === "resuming" && feed.cursor !== null && !frame.replayComplete) {
        feed.gaps.push({ resumedAfter: feed.cursor, startedAfter: frame.since });
      }
      feed.cursor ??= frame.since;
      feed.phase = "started";
      feed.attempt = 0;
      return first ? { action: "started" } : NONE;
    }
    case "ended":
      if (frame.sub !== feed.sub) return NONE;
      if (feed.phase === "starting") {
        return failed(feed, `the server ended its subscribe (${frame.reason}) before it started`);
      }
      return resume(feed, "resubscribe", feed.phase === "started");
    case "error":
      if (frame.sub !== feed.sub) return NONE;
      if (feed.phase === "starting") {
        return failed(feed, `the server refused its subscribe with ${frame.code}`);
      }
      return resume(feed, "resubscribe", false);
    default:
      return NONE;
  }
}

/** Moves `feed` on `input` and answers what the observer does next. It changes `feed` in place,
 *  since `events` grows by every event of the run and a copy at each would cost the square of
 *  their number. Before the first start, a refusal, an `ended`, a failure or a close of the
 *  socket fails the observer and nothing is tried again; after it, each resumes the events view;
 *  once the measure closed the observer, or it failed, nothing moves it. */
export function stepObserver(feed: ObserverFeed, input: ObserverInput): ObserverAction {
  if (feed.phase === "failed" || feed.phase === "closed") return NONE;
  switch (input.input) {
    case "stopped":
      feed.phase = "closed";
      return NONE;
    case "frame":
      return takeFrame(feed, input.frame);
    case "closed":
    case "failed": {
      if (feed.phase === "starting") {
        return failed(
          feed,
          input.input === "closed" ? `its socket closed with ${input.code}` : "its socket failed"
        );
      }
      const rotated =
        feed.phase === "started" &&
        input.input === "closed" &&
        input.code === LIVE_SOCKET_MAX_AGE_CLOSE;
      return resume(feed, "reconnect", rotated);
    }
  }
}

/** What the observer page does next on the socket that sent a frame or ended: send `frame` after
 *  `delayMs`, on a new socket (`open`) or on that one. */
interface PageCommand {
  readonly delayMs: number;
  readonly frame: string;
  readonly open: boolean;
}

/** The address the observer page opens its socket at, on the server at `baseUrl` whose `/`
 *  answered `indexHtml`: the app's own live route (`liveSocketAddress`), naming as its build the
 *  entry chunk that page loads, as a page of the app names its own. A page that names no entry
 *  chunk is refused with its address: a socket that named no build would be refused as well. */
export function observerSocketAddress(baseUrl: string, indexHtml: string): string {
  const base = new URL(baseUrl);
  return liveSocketAddress(base, entryChunkIn(indexHtml, new URL("/", base).href));
}

/** The observer's socket address for the build the server at `baseUrl` serves now: its `/` names
 *  that build (`observerSocketAddress`). A `/` that does not answer 200 is refused. */
export async function servedSocketAddress(baseUrl: string): Promise<string> {
  const served = new URL("/", baseUrl);
  const index = await fetch(served);
  if (!index.ok) throw new Error(`the read of ${served.href} answered ${index.status}`);
  return observerSocketAddress(baseUrl, await index.text());
}

/** Opens the observer on the server at `baseUrl`, in a context of `browser` of its own. */
export async function openObserver(browser: Browser, baseUrl: string): Promise<Observer> {
  const context: BrowserContext = await browser.newContext({ baseURL: baseUrl });
  const frames: string[] = [];
  const feed = observerFeed(OBSERVER_SUB);
  const started = Promise.withResolvers<void>();
  // A failure before anyone awaits `started` is no unhandled rejection: its awaiter reads it.
  started.promise.catch(() => {});
  /** Moves the feed on `input`, settles `started` where it asks, and answers the page's next
   *  command. */
  const take = (input: ObserverInput): PageCommand | null => {
    const action = stepObserver(feed, input);
    switch (action.action) {
      case "none":
        return null;
      case "started":
        started.resolve();
        return null;
      case "fail":
        started.reject(new Error(`the observer's events view did not start: ${action.why}`));
        return null;
      case "reconnect":
      case "resubscribe":
        return {
          delayMs: action.delayMs,
          frame: JSON.stringify(action.subscribe),
          open: action.action === "reconnect",
        };
    }
  };
  try {
    const signIn = await context.request.get(devSignInPath("observer"), { maxRedirects: 0 });
    if (signIn.status() !== 302) {
      throw new Error(`the observer's sign-in answered ${signIn.status()}`);
    }
    const address = await servedSocketAddress(baseUrl);
    const page = await context.newPage();
    await page.exposeFunction(FRAME_BINDING, (text: string) => {
      frames.push(text);
      return take({ frame: serverFrame(text), input: "frame" });
    });
    await page.exposeFunction(END_BINDING, (code: number | null) =>
      take(code === null ? { input: "failed" } : { code, input: "closed" })
    );
    await page.goto(`${AUTH_PREFIX}whoami`);
    await page.evaluate(
      ({ address, end, pass, subscribe }) => {
        // The socket the observer uses now: a command for one it has replaced is dropped.
        let current: WebSocket | null = null;
        const open = (first: string) => {
          const socket = new WebSocket(address);
          current = socket;
          // Each socket reports one end, its error or its close, whichever comes first.
          let ended = false;
          const carry = (command: PageCommand | null) => {
            if (command === null || current !== socket) return;
            // The backoff the observer asked for, on the page's own clock, which no measured
            // step moves.
            setTimeout(() => {
              if (current !== socket) return;
              if (command.open) open(command.frame);
              else socket.send(command.frame);
            }, command.delayMs);
          };
          const call = (name: string, value: string | number | null) => {
            const binding = Reflect.get(window, name);
            if (typeof binding === "function") void Promise.resolve(binding(value)).then(carry);
          };
          const lost = (code: number | null) => {
            if (ended) return;
            ended = true;
            call(end, code);
          };
          socket.addEventListener("open", () => socket.send(first));
          socket.addEventListener("message", (message) => {
            if (!ended) call(pass, String(message.data));
          });
          socket.addEventListener("error", () => lost(null));
          socket.addEventListener("close", (closed) => lost(closed.code));
        };
        open(subscribe);
      },
      {
        address,
        end: END_BINDING,
        pass: FRAME_BINDING,
        subscribe: JSON.stringify(subscribeFrame(OBSERVER_SUB, null)),
      }
    );
  } catch (error) {
    await context.close();
    throw error;
  }
  return {
    close: () => {
      stepObserver(feed, { input: "stopped" });
      return context.close();
    },
    events: feed.events,
    frames,
    gaps: feed.gaps,
    started: started.promise,
  };
}

/** The events the observer received after the first `from` and before the event `markerId`, or
 *  undefined while the marker has not come. */
export function eventsBefore(
  observer: Pick<Observer, "events">,
  from: number,
  markerId: string
): readonly EventReading[] | undefined {
  const after = observer.events.slice(from);
  const marker = after.findIndex((event) => event.eventId === markerId);
  return marker < 0 ? undefined : after.slice(0, marker);
}
