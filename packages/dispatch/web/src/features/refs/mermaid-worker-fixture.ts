import { answerMermaidRequest, type MermaidRequest } from "./mermaid-render.worker";

/**
 * The page's diagram worker, faked in process: it says it is ready, then answers each request it
 * is posted with the real worker's own answer (`answerMermaidRequest`), each on a microtask, so a
 * drawn document's diagrams draw without a worker thread. `requests` holds what it was posted, in
 * order; `restore` puts back the `Worker` the page had. `mermaid-diagrams.test.tsx` keeps a worker
 * of its own that answers through timers.
 */
export function installFakeMermaidWorker(): {
  readonly requests: readonly MermaidRequest[];
  restore(): void;
} {
  const original = globalThis.Worker;
  const requests: MermaidRequest[] = [];
  globalThis.Worker = class extends EventTarget {
    constructor() {
      super();
      queueMicrotask(() =>
        this.dispatchEvent(new MessageEvent("message", { data: { ready: true } }))
      );
    }
    postMessage(request: MermaidRequest) {
      requests.push(request);
      queueMicrotask(() =>
        this.dispatchEvent(new MessageEvent("message", { data: answerMermaidRequest(request) }))
      );
    }
    terminate() {}
  } as unknown as typeof Worker;
  return {
    requests,
    restore() {
      globalThis.Worker = original;
    },
  };
}
