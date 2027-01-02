import type { HighlightReply, HighlightRequest } from "../features/refs/code-highlighting.worker";

export class FakeHighlightWorker {
  static created: FakeHighlightWorker[] = [];
  sent: HighlightRequest[] = [];
  terminated = false;
  private listeners: Record<string, ((event: unknown) => void)[]> = { message: [], error: [] };

  constructor() {
    FakeHighlightWorker.created.push(this);
  }

  addEventListener(type: string, listener: (event: unknown) => void): void {
    this.listeners[type]?.push(listener);
  }

  postMessage(request: HighlightRequest): void {
    this.sent.push(request);
  }

  reply(reply: HighlightReply): void {
    if (this.terminated) return;
    for (const listener of this.listeners.message) listener({ data: reply });
  }

  fail(): void {
    for (const listener of this.listeners.error) listener(new Event("error"));
  }

  terminate(): void {
    this.terminated = true;
  }
}
