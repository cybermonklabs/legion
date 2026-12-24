import { onTestFinished } from "bun:test";

import type { DocumentJSON } from "@legion/proof-editor/document-json";
import { createHeadlessProof, type HeadlessProofEditor } from "@legion/proof-editor/headless";

import { compiledBlockSchema } from "../doc/schema";
import { setParseWorkerFactory, warmMarkdownRenderer } from "./markdown-engine";
import type { ParseReply, ParseRequest } from "./markdown-parse.worker";

type Listener = (event: unknown) => void;

let headless: Promise<HeadlessProofEditor> | undefined;

const unfinished = new Set<{ giveUp: () => void }>();

function tick(): Promise<void> {
  return new Promise<void>((resolve) => {
    setTimeout(resolve, 0);
  });
}

export class FakeParseWorker {
  terminated = false;
  onerror: Listener | null = null;
  onmessage: Listener | null = null;
  private readonly listeners: Record<string, Listener[]> = { error: [], message: [] };
  private readonly took: (request: ParseRequest, worker: FakeParseWorker) => void;

  constructor(took: (request: ParseRequest, worker: FakeParseWorker) => void) {
    this.took = took;
    setTimeout(() => {
      this.emit("message", { data: { ready: true } });
    }, 0);
  }

  addEventListener(type: string, listener: Listener): void {
    this.listeners[type]?.push(listener);
  }

  removeEventListener(type: string, listener: Listener): void {
    const listeners = this.listeners[type];
    const at = listeners?.indexOf(listener) ?? -1;
    if (listeners !== undefined && at !== -1) {
      listeners.splice(at, 1);
    }
  }

  postMessage(request: ParseRequest): void {
    this.took(request, this);
  }

  terminate(): void {
    this.terminated = true;
  }

  emit(type: "error" | "message", event: unknown): void {
    if (this.terminated) {
      return;
    }
    const own = type === "message" ? this.onmessage : this.onerror;
    own?.(event);
    for (const listener of [...(this.listeners[type] ?? [])]) {
      listener(event);
    }
  }
}

export interface InstalledParseWorker {
  readonly created: number;
  readonly requests: readonly ParseRequest[];
  readonly workers: readonly FakeParseWorker[];
  answer(index: number): Promise<void>;
  crash(index: number): Promise<void>;
  waitForRequests(count: number): Promise<void>;
}

export function installFakeParseWorker({
  refuseToCreate = false,
}: {
  refuseToCreate?: boolean;
} = {}): InstalledParseWorker {
  const workers: FakeParseWorker[] = [];
  const taken: { request: ParseRequest; worker: FakeParseWorker }[] = [];
  const waits: { count: number; bodyCame: () => void; giveUp: () => void }[] = [];
  let asked = 0;

  setParseWorkerFactory(() => {
    asked += 1;
    if (refuseToCreate) {
      throw new Error("This page cannot create a parse worker.");
    }
    const worker = new FakeParseWorker((request, from) => {
      taken.push({ request, worker: from });
      for (const wait of waits.filter(({ count }) => count <= taken.length)) {
        waits.splice(waits.indexOf(wait), 1);
        wait.bodyCame();
      }
    });
    workers.push(worker);
    return worker as unknown as Worker;
  });

  function waitForRequests(count: number): Promise<void> {
    if (taken.length >= count) {
      return Promise.resolve();
    }
    const { promise, resolve, reject } = Promise.withResolvers<void>();
    const failure = (when: string) =>
      new Error(
        `The parse worker had ${taken.length} ${taken.length === 1 ? "body" : "bodies"} ${when}, ` +
          `and the row waited for ${count}: a body longer than markdownWorkerThreshold is still ` +
          "parsed on the page's own thread, or the Markdown engine never loaded."
      );
    let ended: "came" | "load failed" | "no body" | "row ended" | undefined;
    const wait = {
      count,
      bodyCame: () => {
        ended ??= "came";
        unfinished.delete(wait);
        resolve();
      },
      giveUp: () => {
        ended ??= "row ended";
        unfinished.delete(wait);
        reject(failure("when the row ended"));
      },
    };
    waits.push(wait);
    unfinished.add(wait);
    if (taken.length === 0) {
      void (async () => {
        let loadFailure: { error: unknown } | undefined;
        try {
          await warmMarkdownRenderer();
        } catch (error) {
          loadFailure = { error };
        }
        if (loadFailure === undefined) {
          await flushTasks();
        }
        if (taken.length > 0 || !unfinished.has(wait)) {
          return;
        }
        unfinished.delete(wait);
        waits.splice(waits.indexOf(wait), 1);
        if (loadFailure !== undefined) {
          ended ??= "load failed";
          reject(loadFailure.error);
        } else {
          ended ??= "no body";
          reject(failure("once the Markdown engine had loaded"));
        }
      })();
    }
    onTestFinished(() => {
      if (ended === undefined || ended === "row ended") {
        throw failure("when the row ended");
      }
    });
    return promise;
  }

  async function sent(index: number): Promise<{ request: ParseRequest; worker: FakeParseWorker }> {
    await waitForRequests(index + 1);
    return taken[index];
  }

  return {
    get created() {
      return asked;
    },
    get requests() {
      return taken.map(({ request }) => request);
    },
    get workers() {
      return workers;
    },
    async answer(index) {
      const { request, worker } = await sent(index);
      headless ??= createHeadlessProof({ blockSchema: compiledBlockSchema, readOnly: true });
      const engine = await headless;
      let doc: DocumentJSON | undefined;
      try {
        doc = engine
          .parseMarkdown(request.markdown, request.softBreaks, request.rawHtml)
          .toJSON() as DocumentJSON;
      } catch {
        doc = undefined;
      }
      const reply: ParseReply = { doc, id: request.id };
      await tick();
      worker.emit("message", { data: reply });
    },
    async crash(index) {
      const { worker } = await sent(index);
      await tick();
      worker.emit("error", new Event("error"));
    },
    waitForRequests,
  };
}

export function restoreParseWorker(): void {
  for (const wait of [...unfinished]) {
    wait.giveUp();
  }
  setParseWorkerFactory(undefined);
}

export async function flushTasks(): Promise<void> {
  for (let tries = 0; tries < 5; tries += 1) {
    await tick();
  }
}
