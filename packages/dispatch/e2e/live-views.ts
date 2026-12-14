// What a browser check can read about the page's live views (INFRA-812, D15). Two owners report
// on one `window` handle, `window.__dispatchLiveViews`: the registry writes a snapshot of each
// opened view (`web/src/features/agent-view/live-views.ts`) and the live socket writes how many
// agent subscriptions it holds (`web/src/api/live-socket.ts`). The snapshot is a word and two
// numbers per session; it holds nothing anyone wrote and changes no behaviour. The switch below
// is the other half: set before the page loads, it turns the sleep rule off, which is the
// negative control of the check that counts what an open view costs. It also holds what a row
// needs to scroll a view's thread back: a replay long enough to scroll (`longReplay`), and a
// reader's scroll of the thread (`scrollThreadTo`).
import type { Locator, Page } from "@playwright/test";

import type { LiveViewSnapshot } from "../web/src/features/agent-view/live-views";

/** The live view a mutation observer is waiting to see restored, and the four stamps it takes:
 *  the press, the subscribe frame that watches the session again, the session's replay read off
 *  the socket, and the commit the view came back in. */
declare global {
  interface Window {
    __dispatchViewRestore?: {
      pressedAt: number | null;
      replayAt: number | null;
      restoredAt: number | null;
      subscribedAt: number | null;
    };
  }
}

/** Everything the page reports about its live views now. */
export interface LiveViewsReading {
  /** How many agent subscriptions the page's one live socket holds. A page with no live socket
   *  yet reports none, which is no subscriptions. */
  agentSubscriptions: number;
  /** Each session whose view the registry still holds an entry for, by session id. A session
   *  that is not here has no entry at all: it was never opened, or it slept holding nothing. */
  views: Record<string, LiveViewSnapshot>;
}

export function readLiveViews(page: Page): Promise<LiveViewsReading> {
  return page.evaluate(() => {
    const reported = window.__dispatchLiveViews;
    return {
      agentSubscriptions: reported?.agentSubscriptions ?? 0,
      views: reported?.views ?? {},
    };
  });
}

/** How many agent subscriptions the page's one live socket holds now: one per mounted live
 *  view, and none for a view that sleeps - which is also what lets the relay's watch for that
 *  session lapse, since nothing re-arms it. */
export async function openAgentSubscriptions(page: Page): Promise<number> {
  return (await readLiveViews(page)).agentSubscriptions;
}

/** The live views the shell has mounted: one element per conversation drawn, whether it is the
 *  one in front or the one lingering behind it (`MountedLiveViews.tsx`). The lingering view is
 *  invisible and `aria-hidden`, so this is a CSS locator rather than a role query: what it
 *  counts is what the page is drawing, not what a reader sees. */
export function drawnLiveViews(page: Page): Locator {
  return page.locator('[data-testid="agent-live-view"]');
}

/** The live view the address names, which is the one the reader is looking at. */
export const FRONT_LIVE_VIEW = '[data-testid="agent-live-view"][data-front="true"]';

/** The one live view the reader is looking at. Two views can be in the DOM at once - the one in
 *  front and the one lingering behind it - and the lingering one keeps its own transcript, its
 *  own composer and its own `Jump to latest`, so a page-wide locator for anything inside a live
 *  view can match it too. Everything a row reads about the view a reader is on goes through
 *  this, or through `FRONT_LIVE_VIEW` where the read is a `page.evaluate` of its own. */
export function frontLiveView(page: Page): Locator {
  return page.locator(FRONT_LIVE_VIEW);
}

/** A replay long enough that the thread must scroll at any viewport: forty turns of prose. */
export function longReplay(sessionID: string): Record<string, unknown> {
  const frames = Array.from({ length: 40 }, (_, index) => ({
    kind: "message",
    message: {
      at: 1_000 + index * 1_000,
      id: `m${index}`,
      parts: [
        {
          text: `Turn ${index}: ${"the relay carries this turn to the viewer. ".repeat(4)}`,
          type: "text",
        },
      ],
      role: index % 2 === 0 ? "user" : "assistant",
      streaming: false,
    },
    seq: index + 1,
    v: 1,
  }));
  return { frames, session_id: sessionID, v: 1 };
}

/** Scrolls the thread the way a reader does, and waits for the scroll event to be delivered
 *  before going on. The thread follows its bottom only once that event has told it the reader is
 *  there, and WebKit delivers scroll events a frame later than Chromium: a keyboard raised before
 *  delivery raced the event and left the newest turn behind in about half of WebKit's runs. */
export async function scrollThreadTo(page: Page, top: number | "bottom"): Promise<void> {
  await frontLiveView(page)
    .getByTestId("agent-thread")
    .evaluate(
      (thread, target) =>
        new Promise<void>((resolve) => {
          const to = target === "bottom" ? thread.scrollHeight - thread.clientHeight : target;
          if (Math.abs(thread.scrollTop - to) < 1) {
            resolve();
            return;
          }
          thread.addEventListener("scroll", () => resolve(), { once: true });
          thread.scrollTo(0, to);
        }),
      top
    );
}

/**
 * The page's JavaScript heap, in bytes, where the browser gives it. Only Chromium reports
 * `performance.memory`, so a check reads `null` as "this browser does not say" rather than as
 * zero, and only a Chromium launched with `--enable-precise-memory-info` reports a number that
 * moves: without the switch it quantises `usedJSHeapSize` so heavily that reads either side of
 * a hundred megabytes of transcript come back identical (measured: a constant 131,000,000, where
 * the same page with the switch read 13.5 MB before any view and 213.6 MB with eight open). A
 * row whose claim is the heap asks for it itself:
 * `test.use({ launchOptions: { args: ["--enable-precise-memory-info"] } })`.
 */
export function heapBytes(page: Page): Promise<number | null> {
  return page.evaluate(() => {
    const reported = (performance as Performance & { memory?: { usedJSHeapSize: number } }).memory;
    return reported?.usedJSHeapSize ?? null;
  });
}

/** What a live view's coming back cost, in the page's own milliseconds, and where that time
 *  went. The parts are `null` where the page's socket did not say: a row asserts on `totalMs`,
 *  which is the whole of it, and reports the rest. */
export interface ViewRestore {
  /** The press to the conversation drawn: what k11 bounds. */
  totalMs: number;
  /** The press to the subscribe frame for this session leaving the socket: the re-subscribe. */
  resubscribeMs: number | null;
  /** That subscribe to the session's replay being read off the socket: the frames arriving. */
  replayMs: number | null;
  /** The replay in hand to the first turn of it in the DOM: the view's own render. */
  renderMs: number | null;
}

/**
 * Times a live view coming back in the browser's clock. Install this before opening the view.
 * The first stamp is the first `pointerdown` the page sees after this is installed, taken in the
 * capture phase before any handler of the press. The last is the first mutation in which
 * `sessionID`'s view is in front and the requested turn is drawn (any turn if omitted).
 * The reader throws while either stamp is missing.
 *
 * Between them it stamps the two moments that divide that wait into its three parts, by what
 * the page's one live socket sends and reads: the subscribe frame naming this session going
 * out (`WebSocket.prototype.send`), and the session's replay for that subscription being read
 * off a message (`MessageEvent.prototype.data`, which is where the socket's own handler takes
 * the frame). Each patch takes itself off again once it has stamped, so neither is on the page's
 * path for the rest of the row, and a stamp the page never reached is reported as missing
 * rather than guessed at.
 */
export async function watchViewRestore(
  page: Page,
  sessionID: string,
  messageId?: string
): Promise<() => Promise<ViewRestore>> {
  await page.evaluate(
    ({ id, messageId }) => {
      const stamps: NonNullable<Window["__dispatchViewRestore"]> = {
        pressedAt: null,
        replayAt: null,
        restoredAt: null,
        subscribedAt: null,
      };
      window.__dispatchViewRestore = stamps;
      window.addEventListener(
        "pointerdown",
        () => {
          stamps.pressedAt = performance.now();
        },
        { capture: true, once: true }
      );

      // The replay of the subscription the subscribe below names, read where the socket's handler
      // reads it. Installed only once that subscribe has gone out, so nothing else is on this
      // path, and taken off again by the frame it waited for.
      let watchForReplay: (sub: string) => void = () => {};
      const message = Object.getOwnPropertyDescriptor(MessageEvent.prototype, "data");
      const readData = message?.get;
      if (message !== undefined && readData !== undefined) {
        watchForReplay = (sub) => {
          Object.defineProperty(MessageEvent.prototype, "data", {
            ...message,
            get(this: MessageEvent) {
              const payload: unknown = readData.call(this);
              if (
                typeof payload === "string" &&
                payload.includes(`"sub":"${sub}"`) &&
                payload.includes('"event":"replay"')
              ) {
                stamps.replayAt = performance.now();
                Object.defineProperty(MessageEvent.prototype, "data", message);
              }
              return payload;
            },
          });
        };
      }

      // The subscribe frame that watches this session again (`api/live-socket.ts`'s
      // `subscribeFrame`), which is the whole of the re-subscribe the page does.
      const send = WebSocket.prototype.send;
      WebSocket.prototype.send = function (
        this: WebSocket,
        payload: Parameters<WebSocket["send"]>[0]
      ) {
        if (
          typeof payload === "string" &&
          payload.includes('"kind":"agent"') &&
          payload.includes(`"session_id":"${id}"`)
        ) {
          stamps.subscribedAt = performance.now();
          WebSocket.prototype.send = send;
          const sent: unknown = JSON.parse(payload);
          const sub =
            typeof sent === "object" && sent !== null && "sub" in sent ? sent.sub : undefined;
          if (typeof sub === "string") watchForReplay(sub);
        }
        send.call(this, payload);
      };

      // AgentThread gives each drawn turn its own `data-message-id`.
      const restored =
        `[data-testid="agent-live-view"][data-session-id="${id}"][data-front="true"] ` +
        (messageId === undefined
          ? "[data-message-id]"
          : `[data-message-id="${CSS.escape(messageId)}"]`);
      const observer = new MutationObserver(() => {
        if (stamps.restoredAt !== null || document.querySelector(restored) === null) return;
        stamps.restoredAt = performance.now();
        observer.disconnect();
      });
      observer.observe(document, { attributes: true, childList: true, subtree: true });
    },
    { id: sessionID, messageId }
  );
  return () =>
    page.evaluate(() => {
      const stamps = window.__dispatchViewRestore;
      if (stamps === undefined) throw new Error("no restore was watched");
      const { pressedAt, replayAt, restoredAt, subscribedAt } = stamps;
      if (pressedAt === null) throw new Error("nothing was pressed");
      if (restoredAt === null) throw new Error("the view was not restored");
      return {
        renderMs: replayAt === null ? null : restoredAt - replayAt,
        replayMs: replayAt === null || subscribedAt === null ? null : replayAt - subscribedAt,
        resubscribeMs: subscribedAt === null ? null : subscribedAt - pressedAt,
        totalMs: restoredAt - pressedAt,
      };
    });
}

/** Turns the sleep rule off before the page loads: every view the reader opens stays mounted,
 *  holding its subscription and its drawn conversation (`live-views.ts` reads the switch at
 *  every move). This is the negative control of the check that counts what an open view costs -
 *  with it set, the counts that check holds to must fail. */
export async function keepEveryViewAwake(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.__dispatchNoViewSleep = true;
  });
}
