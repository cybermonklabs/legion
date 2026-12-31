import { spyOn } from "bun:test";

import { api } from "../api/client";

export interface HeldStream {
  readonly after: string | undefined;
  readonly path: string;
  give(frame: string): void;
  drop(): void;
}

export function holdStreams() {
  const bytes = new TextEncoder();
  const reads: HeldStream[] = [];
  const readStream = spyOn(api, "readStream").mockImplementation(async (path, _signal, after) => {
    let controller: ReadableStreamDefaultController<Uint8Array> | undefined;
    const body = new ReadableStream<Uint8Array>({
      start(given) {
        controller = given;
      },
    });
    reads.push({
      after,
      drop: () => controller?.error(new Error("the connection dropped")),
      give: (frame) => controller?.enqueue(bytes.encode(frame)),
      path,
    });
    return new Response(body);
  });
  return { readStream, reads };
}

export function draftFrame(draft: unknown): string {
  return `event: draft\ndata: ${JSON.stringify(draft)}\n\n`;
}

export const END_FRAME = "event: end\ndata: {}\n\n";
