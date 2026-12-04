/**
 * The measure's own live subscription: the observer page. Playwright runs under Node, and `ws` is
 * no dependency of this package, so the observer is a browser context of its own, signed in as
 * `observer`, whose page loads a server path that is not the app (`/auth/whoami`, so it draws no
 * app and subscribes nothing of its own) and opens `new WebSocket("/ws/live")` inside
 * `page.evaluate`, subscribing to the events view and passing each frame out through a function
 * the page is given (`page.exposeFunction`; `e2e/pick-writes.ts` passes its values out the same
 * way, through `page.exposeBinding`).
 *
 * It is no measured tab: no count holds its traffic, and its context has no clock of the
 * measure's, so the measure's steps never move it. The events view sends every committed event
 * to every socket in id order (`packages/envoy/internal/dispatch/api/live_events.go`), so the
 * observer sees every event of the instance, the class event and the marker among them.
 */

import type { Browser, BrowserContext } from "@playwright/test";

import { devSignInPath } from "../api";
import { AUTH_PREFIX } from "./reads";
import { type EventReading, serverFrame } from "./window";

/** The name the observer page's frames come out under. */
const FRAME_BINDING = "__tabWorkObserverFrame";
/** The name the observer page says its socket failed or closed under. */
const END_BINDING = "__tabWorkObserverEnd";
/** The `sub` the observer subscribes the events view under. */
const OBSERVER_SUB = "observer";

/** The observer: every frame it received and every event among them, in order. */
export interface Observer {
  readonly frames: readonly string[];
  readonly events: readonly EventReading[];
  /** Settles once the events view was sent its `events_start`; fails, naming why, where the server
   *  refused the subscribe or the socket failed or closed before it. */
  readonly started: Promise<void>;
  close(): Promise<void>;
}

/** Opens the observer on the server at `baseUrl`, in a context of `browser` of its own. */
export async function openObserver(browser: Browser, baseUrl: string): Promise<Observer> {
  const context: BrowserContext = await browser.newContext({ baseURL: baseUrl });
  const frames: string[] = [];
  const events: EventReading[] = [];
  const started = Promise.withResolvers<void>();
  // A failure before anyone awaits `started` is no unhandled rejection: its awaiter reads it.
  started.promise.catch(() => {});
  // Once started, a refusal or a close settles nothing more.
  const fail = (why: string) =>
    started.reject(new Error(`the observer's events view did not start: ${why}`));
  try {
    const signIn = await context.request.get(devSignInPath("observer"), { maxRedirects: 0 });
    if (signIn.status() !== 302) {
      throw new Error(`the observer's sign-in answered ${signIn.status()}`);
    }
    const page = await context.newPage();
    await page.exposeFunction(FRAME_BINDING, (text: string) => {
      frames.push(text);
      const frame = serverFrame(text);
      if (frame.type === "events_start") started.resolve();
      if (frame.type === "error" && frame.sub === OBSERVER_SUB) {
        fail(`the server refused its subscribe with ${frame.code}`);
      }
      if (frame.type === "event") events.push(frame.event);
    });
    await page.exposeFunction(END_BINDING, fail);
    await page.goto(`${AUTH_PREFIX}whoami`);
    await page.evaluate(
      ({ end, pass, sub }) => {
        const call = (name: string, value: string) => {
          const binding = Reflect.get(window, name);
          if (typeof binding === "function") binding(value);
        };
        const socket = new WebSocket(`${location.origin.replace(/^http/u, "ws")}/ws/live`);
        socket.addEventListener("open", () => {
          socket.send(JSON.stringify({ sub, type: "subscribe", view: { kind: "events" } }));
        });
        socket.addEventListener("message", (message) => call(pass, String(message.data)));
        socket.addEventListener("error", () => call(end, "its socket failed"));
        socket.addEventListener("close", (closed) =>
          call(end, `its socket closed with ${closed.code}`)
        );
      },
      { end: END_BINDING, pass: FRAME_BINDING, sub: OBSERVER_SUB }
    );
  } catch (error) {
    await context.close();
    throw error;
  }
  return {
    close: () => context.close(),
    events,
    frames,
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
