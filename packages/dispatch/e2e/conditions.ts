import type { BrowserContext, Page, Response, Route } from "@playwright/test";

import type { Message, MessageRead } from "../web/src/api/types";
import {
  type SessionResolutionHold,
  sessionResolutionHold,
  setSessionResolutionHeld,
} from "./agents";
import { untilRoutesSeeRequests } from "./held-press";
import { holdReads, readsOf } from "./single-reads";

function note(name: string, event: string, facts: object = {}, at = Date.now()): void {
  console.log(`CONDITION ${new Date(at).toISOString()} ${name} ${event} ${JSON.stringify(facts)}`);
}

export const RELAY_DELAY_MS = 120000;

interface RelayHold {
  close(): Promise<void>;
}

export function relayContext(context: BrowserContext) {
  let hold: RelayHold | undefined;
  return {
    newPage: () => context.newPage(),
    hold: async (page: Page, sessionID: string): Promise<void> => {
      hold = await holdRelay(page, sessionID);
    },
    close: async (): Promise<void> => {
      try {
        await hold?.close();
      } finally {
        await context.close();
      }
    },
  };
}

async function holdRelay(page: Page, sessionID: string): Promise<RelayHold> {
  const sent = Promise.withResolvers<Message | undefined>();
  const observations = new Set<Promise<void>>();
  let postAt: number | undefined;
  let timer: NodeJS.Timeout | undefined;
  let released: Promise<void> | undefined;
  let pageReads = 0;
  let relayReleased = false;
  const release = (why: string): Promise<void> => {
    clearTimeout(timer);
    released ??= (async () => {
      let hold: SessionResolutionHold | undefined;
      try {
        hold = await sessionResolutionHold(sessionID);
      } finally {
        await setSessionResolutionHeld(sessionID, false);
        relayReleased = true;
        note("inbox-relay", "released", {
          afterPostMs: postAt === undefined ? null : Date.now() - postAt,
          before: hold,
          delayMs: RELAY_DELAY_MS,
          sessionID,
          why,
        });
      }
    })();
    return released;
  };
  const observe = async (response: Response): Promise<void> => {
    const at = Date.now();
    const heldNow = !relayReleased;
    const path = new URL(response.url()).pathname;
    const method = response.request().method();
    if (method === "POST" && path === `/api/v1/agents/${sessionID}/messages`) {
      if (postAt !== undefined) return;
      postAt = at;
      timer = setTimeout(() => {
        void release("POST answer delay elapsed").catch((error: unknown) =>
          note("inbox-relay", "release failed", { error: String(error), sessionID })
        );
      }, RELAY_DELAY_MS);
      let message: Message | undefined;
      try {
        message = (await response.json()) as Message;
      } finally {
        sent.resolve(message);
      }
      note(
        "inbox-relay",
        "POST answered",
        {
          delayMs: RELAY_DELAY_MS,
          id: message.id,
          sessionID,
          state: message.deliveries?.at(-1)?.state,
          status: response.status(),
        },
        at
      );
      return;
    }
    if (method !== "GET" || !/^\/api\/v1\/messages\/[^/]+$/.test(path)) return;
    const message = await sent.promise;
    if (message === undefined || path !== `/api/v1/messages/${message.id}`) return;
    const read = (await response.json()) as MessageRead;
    pageReads += 1;
    note(
      "inbox-relay",
      "page GET answered",
      {
        afterPostMs: postAt === undefined ? null : at - postAt,
        held: heldNow,
        id: message.id,
        pageRead: pageReads,
        path,
        state: read.message.deliveries?.at(-1)?.state,
        status: response.status(),
      },
      at
    );
  };
  const onResponse = (response: Response): void => {
    const observation = observe(response).catch((error: unknown) =>
      note("inbox-relay", "response not read", { error: String(error), url: response.url() })
    );
    observations.add(observation);
    void observation.finally(() => observations.delete(observation));
  };
  const messageRead = /\/api\/v1\/messages\/[^/]+$/;
  const onRoute = async (route: Route): Promise<void> => {
    if (route.request().method() !== "GET") return route.fallback();
    const message = await sent.promise;
    const path = new URL(route.request().url()).pathname;
    if (message === undefined || path !== `/api/v1/messages/${message.id}`) {
      return route.fallback();
    }
    note("inbox-relay", "page GET started", {
      afterPostMs: postAt === undefined ? null : Date.now() - postAt,
      held: !relayReleased,
      id: message.id,
      path,
    });
    const fetch = route.fetch.bind(route);
    let reads = 0;
    route.fetch = async (options) => {
      const response = await fetch(options);
      const at = Date.now();
      const heldNow = !relayReleased;
      let read: MessageRead | undefined;
      if (response.ok()) {
        read = (await response.json().catch(() => undefined)) as MessageRead | undefined;
      }
      reads += 1;
      note(
        "inbox-relay",
        "route fetch answered",
        {
          afterPostMs: postAt === undefined ? null : at - postAt,
          held: heldNow,
          id: read?.message.id ?? message.id,
          path,
          routeRead: reads,
          state: read?.message.deliveries?.at(-1)?.state ?? null,
          status: response.status(),
        },
        at
      );
      return response;
    };
    await route.fallback();
  };
  page.on("response", onResponse);
  try {
    await page.route(messageRead, onRoute);
    await untilRoutesSeeRequests(page);
    await setSessionResolutionHeld(sessionID, true);
    note("inbox-relay", "held", { delayMs: RELAY_DELAY_MS, sessionID });
  } catch (error) {
    page.off("response", onResponse);
    sent.resolve(undefined);
    await page.unroute(messageRead, onRoute).catch(() => {});
    await release("setup failed").catch(() => {});
    throw error;
  }
  return {
    close: async (): Promise<void> => {
      page.off("response", onResponse);
      sent.resolve(undefined);
      try {
        await release("test cleanup");
      } finally {
        await page.unroute(messageRead, onRoute).catch(() => {});
        await Promise.allSettled(observations);
      }
    },
  };
}

export async function holdOpening(page: Page, key: string): Promise<void> {
  const conversation = `/issues/${key}/conversation`;
  const path = `/api/v1/issues/${key}/results`;
  const matches = (read: URL) =>
    read.pathname === path && read.search === "" && new URL(page.url()).pathname === conversation;
  const held = await holdReads(page, matches);
  let released = false;
  let timer: NodeJS.Timeout | undefined;
  const release = (why: string): void => {
    if (released) return;
    released = true;
    clearTimeout(timer);
    note("issue-opening", "released", { path, why });
    held.release();
  };
  void held.requested.then(() => {
    note("issue-opening", "held", { capMs: 2_000, path });
    if (!released) timer = setTimeout(() => release("2 second cap"), 2_000);
  });
  page.once("close", () => release("page closed"));
  page.on("response", (response) => {
    if (response.request().method() !== "GET" || !readsOf(new URL(response.url())).some(matches)) {
      return;
    }
    note("issue-opening", "results read answered", { path, status: response.status() });
  });
  page.on("console", (message) => {
    if (message.text().startsWith("CONDITION ")) console.log(message.text());
  });
  await page.exposeFunction("__conditionBlur", () => release("blur called"));
  await page.addInitScript(
    ({ conversation, frameMs }) => {
      if (location.pathname !== conversation) return;
      const log = (event: string, facts: object = {}): void => {
        console.log(
          `CONDITION ${new Date().toISOString()} issue-opening ${event} ${JSON.stringify(facts)}`
        );
      };
      let blurredAt: number | undefined;
      const blurred = (element: Element): void => {
        if (blurredAt === undefined) {
          requestAnimationFrame(() =>
            requestAnimationFrame(() =>
              log("two frames after blur", {
                afterBlurMs: performance.now() - (blurredAt ?? 0),
                node:
                  document.activeElement
                    ?.closest("[data-node-row]")
                    ?.getAttribute("data-node-id") ?? null,
              })
            )
          );
        }
        blurredAt ??= performance.now();
        log("blur called", {
          node: element.closest("[data-node-row]")?.getAttribute("data-node-id") ?? null,
        });
        const signal: () => Promise<void> = Reflect.get(window, "__conditionBlur");
        void signal();
      };
      const htmlBlur = HTMLElement.prototype.blur;
      HTMLElement.prototype.blur = function () {
        htmlBlur.call(this);
        blurred(this);
      };
      const svgBlur = SVGElement.prototype.blur;
      SVGElement.prototype.blur = function () {
        svgBlur.call(this);
        blurred(this);
      };
      window.requestAnimationFrame = (callback) =>
        window.setTimeout(() => callback(performance.now()), frameMs);
      window.cancelAnimationFrame = (handle) => window.clearTimeout(handle);
      window.addEventListener(
        "focusin",
        (event) => {
          if (!(event.target instanceof Element)) return;
          const row = event.target.closest("[data-node-row]");
          if (row === null) return;
          log("row focused", {
            afterBlurMs: blurredAt === undefined ? null : performance.now() - blurredAt,
            node: row.getAttribute("data-node-id"),
          });
        },
        { capture: true }
      );
      log("slow frames installed", { frameMs });
    },
    { conversation, frameMs: 300 }
  );
}
