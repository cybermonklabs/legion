import { spyOn } from "bun:test";

import { api } from "../api/client";

/** One stream read the page made (`api.readStream`): its path, and the body a test feeds. */
export interface HeldStream {
  readonly path: string;
  /** Sends one frame's text. */
  give(frame: string): void;
  /** Fails the body, as a dropped connection does. */
  drop(): void;
}

/** Holds every stream read the page makes: each answers a body the test feeds (`reads`, in the
 *  order the reads were made). Restore the spy with `readStream.mockRestore()`. */
export function holdStreams() {
  const bytes = new TextEncoder();
  const reads: HeldStream[] = [];
  const readStream = spyOn(api, "readStream").mockImplementation(async (path) => {
    let controller: ReadableStreamDefaultController<Uint8Array> | undefined;
    const body = new ReadableStream<Uint8Array>({
      start(given) {
        controller = given;
      },
    });
    reads.push({
      drop: () => controller?.error(new Error("the connection dropped")),
      give: (frame) => controller?.enqueue(bytes.encode(frame)),
      path,
    });
    return new Response(body);
  });
  return { readStream, reads };
}

/** A draft stream's frame of `draft`, the whole draft so far, or null as a new try starts. */
export function draftFrame(draft: unknown): string {
  return `event: draft\ndata: ${JSON.stringify(draft)}\n\n`;
}

/** A draft stream's end frame. */
export const END_FRAME = "event: end\ndata: {}\n\n";
