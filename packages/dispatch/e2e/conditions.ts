import type { Page, Response } from "@playwright/test";

import type { Message, MessageRead } from "../web/src/api/types";
import {
  type SessionResolutionHold,
  sessionResolutionHold,
  setSessionResolutionHeld,
} from "./agents";
import { holdReads, readsOf } from "./single-reads";

function note(name: string, event: string, facts: object = {}, at = Date.now()): void {
  console.log(`CONDITION ${new Date(at).toISOString()} ${name} ${event} ${JSON.stringify(facts)}`);
}

export interface RelayHold {
  readonly answered: Promise<void>;
  close(): Promise<void>;
}

export async function holdRelay(page: Page, sessionID: string): Promise<RelayHold> {
  const sent = Promise.withResolvers<Message>();
  const answered = Promise.withResolvers<void>();
  void answered.promise.catch(() => {});
  let first = true;
  let released: Promise<void> | undefined;
  const release = (why: string): Promise<void> => {
    released ??= (async () => {
      let hold: SessionResolutionHold | undefined;
      try {
        hold = await sessionResolutionHold(sessionID);
      } finally {
        await setSessionResolutionHeld(sessionID, false);
        note("inbox-relay", "released", { before: hold, sessionID, why });
      }
    })();
    return released;
  };
  const observe = async (response: Response): Promise<void> => {
    const path = new URL(response.url()).pathname;
    const method = response.request().method();
    if (method === "POST" && path === `/api/v1/agents/${sessionID}/messages`) {
      sent.resolve((await response.json()) as Message);
      return;
    }
    if (method !== "GET" || !/^\/api\/v1\/messages\/[^/]+$/.test(path)) return;
    const message = await sent.promise;
    if (path !== `/api/v1/messages/${message.id}`) return;
    const at = Date.now();
    const isFirst = first;
    first = false;
    const read = (await response.json()) as MessageRead;
    note(
      "inbox-relay",
      isFirst ? "first read answered" : "message read answered",
      {
        id: message.id,
        path,
        state: read.message.deliveries?.at(-1)?.state,
        status: response.status(),
      },
      at
    );
    if (!isFirst) return;
    await release("first page GET answered");
    answered.resolve();
  };
  const onResponse = (response: Response): void => {
    void observe(response).catch((error: unknown) => answered.reject(error));
  };
  page.on("response", onResponse);
  try {
    await setSessionResolutionHeld(sessionID, true);
    note("inbox-relay", "held", { sessionID });
  } catch (error) {
    page.off("response", onResponse);
    await release("setup failed").catch(() => {});
    throw error;
  }
  return {
    answered: answered.promise,
    close: async (): Promise<void> => {
      page.off("response", onResponse);
      await release("test cleanup before the first read answered");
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
