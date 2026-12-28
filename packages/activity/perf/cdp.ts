// A small client for the Chrome DevTools Protocol over the browser's WebSocket, with one flat
// session per page. perf/c-speed.ts uses it to open each sample in a new browser context, which
// agent-browser does not offer, and to read the page's own clock.
import { rmSync } from "node:fs";
import { mkdtemp, rm } from "node:fs/promises";
import { constants, tmpdir } from "node:os";
import { join } from "node:path";

type Pending = {
  resolve: (value: unknown) => void;
  reject: (error: Error) => void;
  method: string;
};
type Event = { method: string; params: Record<string, unknown>; sessionId?: string };

export class Cdp {
  #next = 0;
  readonly #pending = new Map<number, Pending>();
  readonly #listeners = new Set<(event: Event) => void>();

  private constructor(readonly socket: WebSocket) {
    socket.addEventListener("message", (message) => {
      const data = JSON.parse(String(message.data));
      if (typeof data.id === "number") {
        const waiting = this.#pending.get(data.id);
        this.#pending.delete(data.id);
        if (!waiting) return;
        if (data.error) {
          waiting.reject(new Error(`${waiting.method}: ${data.error.message}`));
        } else waiting.resolve(data.result);
      } else for (const listener of this.#listeners) listener(data);
    });
    socket.addEventListener("close", () => {
      for (const waiting of this.#pending.values()) {
        waiting.reject(new Error(`${waiting.method}: the browser closed the connection`));
      }
      this.#pending.clear();
    });
  }

  static async connect(url: string): Promise<Cdp> {
    const socket = new WebSocket(url);
    const opened = Promise.withResolvers<void>();
    socket.addEventListener("open", () => opened.resolve(), { once: true });
    socket.addEventListener(
      "error",
      () => opened.reject(new Error(`No CDP connection to ${url}`)),
      { once: true }
    );
    await opened.promise;
    return new Cdp(socket);
  }

  send<T = Record<string, unknown>>(
    method: string,
    params: Record<string, unknown> = {},
    sessionId?: string
  ): Promise<T> {
    const id = ++this.#next;
    const answer = Promise.withResolvers<T>();
    this.#pending.set(id, {
      resolve: answer.resolve as (value: unknown) => void,
      reject: answer.reject,
      method,
    });
    this.socket.send(JSON.stringify({ id, method, params, sessionId }));
    return answer.promise;
  }

  /**
   * Resolves with the first event of `method` in `sessionId` that `match` accepts; `T` names the
   * part of the event's parameters the caller reads.
   */
  once<T = Record<string, unknown>>(
    method: string,
    sessionId: string | undefined,
    timeoutMs: number,
    match: (params: Record<string, unknown>) => boolean = () => true
  ): Promise<T> {
    const seen = Promise.withResolvers<T>();
    const timer = setTimeout(() => {
      this.#listeners.delete(listener);
      seen.reject(new Error(`No ${method} within ${timeoutMs} ms`));
    }, timeoutMs);
    const listener = (event: Event) => {
      if (event.method !== method || event.sessionId !== sessionId || !match(event.params)) return;
      clearTimeout(timer);
      this.#listeners.delete(listener);
      seen.resolve(event.params as T);
    };
    this.#listeners.add(listener);
    return seen.promise;
  }

  close() {
    this.socket.close();
  }
}

export interface Browser {
  cdp: Cdp;
  /** What runs the pages: a browser this script started, or one it attached to. */
  kind: "launched" | "attached";
  version: string;
  stop(): Promise<void>;
}

/** Starts a headless Chromium with its own empty profile, or attaches to `cdpUrl`. */
export async function openBrowser(options: { chrome?: string; cdpUrl?: string }): Promise<Browser> {
  if (options.cdpUrl) {
    const version = (await (await fetch(new URL("/json/version", options.cdpUrl))).json()) as {
      Browser: string;
      webSocketDebuggerUrl: string;
    };
    const cdp = await Cdp.connect(version.webSocketDebuggerUrl);
    return { cdp, kind: "attached", version: version.Browser, stop: async () => cdp.close() };
  }
  const profile = await mkdtemp(join(tmpdir(), "activity-speed-profile-"));
  const child = Bun.spawn(
    [
      options.chrome ?? "chromium",
      "--headless=new",
      "--remote-debugging-port=0",
      `--user-data-dir=${profile}`,
      "--no-first-run",
      "--no-default-browser-check",
      "--disable-background-networking",
      "--disable-component-update",
      "--disable-sync",
      "about:blank",
    ],
    { stdout: "ignore", stderr: "pipe" }
  );
  // A run that is stopped (Ctrl C, kill) or ends without `stop` takes its browser and profile
  // with it, so no headless browser outlives the script; from the spawn on, as a stop can come
  // while the browser starts.
  const cleanUp = () => {
    child.kill();
    rmSync(profile, { recursive: true, force: true });
  };
  process.once("exit", cleanUp);
  for (const signal of ["SIGINT", "SIGTERM", "SIGHUP"] as const) {
    process.once(signal, () => {
      cleanUp();
      process.exit(128 + constants.signals[signal]);
    });
  }
  const reader = child.stderr.getReader();
  let text = "";
  const deadline = Date.now() + 30_000;
  let endpoint: string | undefined;
  while (!endpoint && Date.now() < deadline) {
    const { value, done } = await reader.read();
    if (done) break;
    text += new TextDecoder().decode(value);
    endpoint = /DevTools listening on (ws:\/\/\S+)/.exec(text)?.[1];
  }
  if (!endpoint) {
    cleanUp();
    throw new Error(`Chromium did not report its DevTools address:\n${text}`);
  }
  // Keep reading so the browser never blocks on a full stderr pipe.
  void (async () => {
    while (!(await reader.read()).done);
  })().catch(() => {});
  const cdp = await Cdp.connect(endpoint);
  const { product } = await cdp.send<{ product: string }>("Browser.getVersion");
  return {
    cdp,
    kind: "launched",
    version: product,
    stop: async () => {
      cdp.close();
      child.kill();
      await child.exited;
      await rm(profile, { recursive: true, force: true });
    },
  };
}

export interface Tab {
  sessionId: string;
  close(): Promise<void>;
}

/** The browser would not make a new context for a tab, as a browser someone attached may refuse. */
export class ContextRefused extends Error {}

/**
 * Opens a blank tab, attaches to it, and runs `prepare` with a `send` in the tab's session, so
 * that the caller gets the tab only once it is set up. With `fresh`, the tab gets a new browser
 * context of its own (no cache, no cookies, no open connection), which `close` disposes; otherwise
 * it opens in the browser's default context, which keeps an attached browser's sign-ins. A browser
 * that refuses a new context throws `ContextRefused`. When a later step fails, the tab and its
 * context are closed and that step's error is thrown.
 */
export async function openTab(
  cdp: Pick<Cdp, "send">,
  fresh: boolean,
  prepare?: (
    send: (method: string, params?: Record<string, unknown>) => Promise<unknown>
  ) => Promise<void>
): Promise<Tab> {
  let browserContextId: string | undefined;
  if (fresh) {
    try {
      ({ browserContextId } = await cdp.send<{ browserContextId: string }>(
        "Target.createBrowserContext",
        {}
      ));
    } catch (error) {
      throw new ContextRefused(
        `The browser refused a new context: ${error instanceof Error ? error.message : error}`,
        { cause: error }
      );
    }
  }
  let targetId: string | undefined;
  const close = async () => {
    if (targetId) await cdp.send("Target.closeTarget", { targetId }).catch(() => {});
    if (browserContextId) await cdp.send("Target.disposeBrowserContext", { browserContextId });
  };
  try {
    ({ targetId } = await cdp.send<{ targetId: string }>("Target.createTarget", {
      url: "about:blank",
      ...(browserContextId ? { browserContextId } : {}),
    }));
    const { sessionId } = await cdp.send<{ sessionId: string }>("Target.attachToTarget", {
      targetId,
      flatten: true,
    });
    await prepare?.((method, params = {}) => cdp.send(method, params, sessionId));
    return { sessionId, close };
  } catch (error) {
    // The step that failed is the one to report: a failure while closing would hide it.
    await close().catch(() => {});
    throw error;
  }
}
