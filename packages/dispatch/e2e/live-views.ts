import type { Locator, Page } from "@playwright/test";

import type { LiveViewSnapshot } from "../web/src/features/agent-view/live-views";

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

export interface LiveViewsReading {
  agentSubscriptions: number;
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

export function drawnLiveViews(page: Page): Locator {
  return page.locator('[data-testid="agent-live-view"]');
}

export const FRONT_LIVE_VIEW = '[data-testid="agent-live-view"][data-front="true"]';

export function frontLiveView(page: Page): Locator {
  return page.locator(FRONT_LIVE_VIEW);
}

/**
 * The bytes the page's JavaScript heap holds once its garbage is collected, by Chromium's own
 * count over CDP (`HeapProfiler.collectGarbage`, then `Runtime.getHeapUsage`), so one read is the
 * heap the page keeps rather than what no collection has reached yet. It needs no launch switch.
 */
export async function liveHeapBytes(page: Page): Promise<number> {
  const cdp = await page.context().newCDPSession(page);
  try {
    await cdp.send("HeapProfiler.collectGarbage");
    const { usedSize } = await cdp.send("Runtime.getHeapUsage");
    return usedSize;
  } finally {
    await cdp.detach();
  }
}
export interface ViewRestore {
  totalMs: number;
  resubscribeMs: number | null;
  replayMs: number | null;
  renderMs: number | null;
}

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

export async function keepEveryViewAwake(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.__dispatchNoViewSleep = true;
  });
}
