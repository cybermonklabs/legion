import { renderMermaidMarkup } from "@legion/proof-editor/mermaid-render";

import type { WorkerReply } from "./worker-queue";

export interface MermaidRequest {
  id: number;
  source: string;
}

export type DrawnSource = { markup: string } | { error: string | null };

export type MermaidReply = WorkerReply<DrawnSource>;

export function answerMermaidRequest({ id, source }: MermaidRequest): MermaidReply {
  try {
    return { id, markup: renderMermaidMarkup(source) };
  } catch (error) {
    return { id, error: error instanceof Error ? error.message : null };
  }
}

interface WorkerScope {
  addEventListener(type: "message", listener: (event: MessageEvent<MermaidRequest>) => void): void;
  postMessage(message: MermaidReply): void;
}

if ("WorkerGlobalScope" in globalThis) {
  const scope = globalThis as unknown as WorkerScope;
  const ownPrototype: object = Object.getPrototypeOf(globalThis);
  const hiddenSelf: PropertyDescriptor = {
    configurable: true,
    get: () => undefined,
    set: () => {},
  };
  scope.addEventListener("message", (event) => {
    Object.defineProperty(ownPrototype, "self", hiddenSelf);
    let reply: MermaidReply;
    try {
      reply = answerMermaidRequest(event.data);
    } finally {
      Reflect.deleteProperty(ownPrototype, "self");
    }
    scope.postMessage(reply);
  });
  scope.postMessage({ ready: true });
}
