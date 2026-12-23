import { expect, type Page } from "@playwright/test";

declare global {
  interface Window {
    __failMermaidWorkers?: () => void;
    __mermaidSent?: string[];
    __mermaidWorkers?: number;
    __releaseMermaid?: () => void;
  }
}

export async function recordMermaidWorkers(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.__mermaidWorkers = 0;
    window.__mermaidSent = [];
    const RealWorker = window.Worker;
    window.Worker = class extends RealWorker {
      constructor(url: string | URL, options?: WorkerOptions) {
        super(url, options);
        window.__mermaidWorkers = (window.__mermaidWorkers ?? 0) + 1;
      }

      postMessage(message: unknown, options?: StructuredSerializeOptions | Transferable[]): void {
        if (typeof message === "object" && message !== null && "source" in message) {
          window.__mermaidSent?.push(String(message.source));
        }
        super.postMessage(message, options as StructuredSerializeOptions);
      }
    };
  });
}

export async function holdMermaidWorkers(page: Page): Promise<void> {
  await page.addInitScript(() => {
    let released = false;
    const held: (() => void)[] = [];
    window.__releaseMermaid = () => {
      released = true;
      for (const deliver of held.splice(0)) deliver();
    };
    const RealWorker = window.Worker;
    const HeldWorker = class extends RealWorker {
      addEventListener(
        type: string,
        listener: EventListenerOrEventListenerObject,
        options?: boolean | AddEventListenerOptions
      ): void {
        if (type !== "message") {
          super.addEventListener(type, listener, options);
          return;
        }
        super.addEventListener(
          type,
          (event) => {
            const deliver = () => {
              if (typeof listener === "function") listener.call(this, event);
              else listener.handleEvent(event);
            };
            if (released) deliver();
            else held.push(deliver);
          },
          options
        );
      }
    };
    const handlers = new WeakMap<Worker, ((event: MessageEvent) => unknown) | null>();
    Object.defineProperty(HeldWorker.prototype, "onmessage", {
      configurable: true,
      get(this: Worker) {
        return handlers.get(this) ?? null;
      },
      set(this: Worker, handler: ((event: MessageEvent) => unknown) | null) {
        if (!handlers.has(this)) {
          this.addEventListener("message", (event) => handlers.get(this)?.call(this, event));
        }
        handlers.set(this, handler);
      },
    });
    window.Worker = HeldWorker;
  });
}

export async function withoutScrollAnchoring(page: Page): Promise<void> {
  await page.addStyleTag({ content: "* { overflow-anchor: none !important; }" });
}

export function settledScrollTop(page: Page): Promise<number> {
  return page.evaluate(
    () =>
      new Promise<number>((resolve) => {
        let last = -1;
        let still = 0;
        const sample = () => {
          const top = document.scrollingElement?.scrollTop ?? 0;
          still = top === last ? still + 1 : 0;
          last = top;
          if (still >= 10) resolve(top);
          else requestAnimationFrame(sample);
        };
        sample();
      })
  );
}

export async function refuseWorkers(page: Page): Promise<void> {
  await page.addInitScript(() => {
    window.Worker = class {
      constructor() {
        throw new Error("This test's page has no Worker");
      }
    } as unknown as typeof Worker;
  });
}

export async function failMermaidWorkersOnCall(page: Page): Promise<void> {
  await page.addInitScript(() => {
    let failing = false;
    window.__failMermaidWorkers = () => {
      failing = true;
    };
    const RealWorker = window.Worker;
    window.Worker = class extends RealWorker {
      constructor(url: string | URL, options?: WorkerOptions) {
        if (failing) throw new Error("This test's worker chunk no longer loads");
        super(url, options);
      }

      postMessage(message: unknown, options?: StructuredSerializeOptions | Transferable[]): void {
        if (failing) {
          setTimeout(() => this.dispatchEvent(new Event("error")), 0);
          return;
        }
        super.postMessage(message, options as StructuredSerializeOptions);
      }
    };
  });
}

const workerChunk = /\/assets\/mermaid-render\.worker-[^/]+\.js$/;

const workerHeldPath = "/e2e/mermaid-worker-held";

const holdingListener = [
  'self.addEventListener("message", async (event) => {',
  "  event.stopImmediatePropagation();",
  `  await fetch("${workerHeldPath}");`,
  "  for (;;) {}",
  "});",
].join("\n");

export async function holdWorkerSource(page: Page): Promise<() => number> {
  let holds = 0;
  await page.route(workerChunk, async (route) => {
    const response = await route.fetch();
    await route.fulfill({ response, body: `${holdingListener}\n${await response.text()}` });
  });
  await page.route(
    (url) => url.pathname === workerHeldPath,
    async (route) => {
      holds += 1;
      await route.fulfill({ status: 204 });
    }
  );
  return () => holds;
}

export async function expectHeldAndResponsive(page: Page, holds: () => number): Promise<void> {
  await expect
    .poll(holds, { message: "the Mermaid worker took the diagram's source and holds it" })
    .toBeGreaterThanOrEqual(1);
  for (let sample = 0; sample < 5; sample += 1) {
    const elapsed = await page.evaluate(() => {
      const task = Promise.withResolvers<number>();
      const start = performance.now();
      const { port1, port2 } = new MessageChannel();
      port1.onmessage = () => {
        task.resolve(performance.now() - start);
        port1.close();
        port2.close();
      };
      port2.postMessage(null);
      return task.promise;
    });
    expect(elapsed).toBeLessThan(1_000);
  }
}
