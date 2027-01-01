import { onReachable } from "./reachability";

const LARGE_UPLOAD_BYTES = 1024 * 1024;
const UPLOAD_BYTES_PER_SECOND = 8 * 1024;
export const LARGE_UPLOAD_STILL_MS = 10 * 60_000;

export class UploadStoodStillError extends Error {
  readonly stillMs: number;

  constructor(stillMs: number) {
    super(`the upload stood still for ${stillMs / 1_000} seconds`);
    this.name = "UploadStoodStillError";
    this.stillMs = stillMs;
  }
}

export class UploadRestartError extends Error {
  constructor() {
    super("the upload stood still when the browser was online again");
    this.name = "UploadRestartError";
  }
}

export interface RequestWatch {
  readonly signal: AbortSignal;
  readonly moved: (handedOver?: number) => void;
  readonly quiet: () => void;
}

interface OpenUpload {
  readonly bytes: number;
  readonly cut: AbortController;
  readonly startedAt: number;
  readonly stillMs: number;
  handedOver: number;
  movedAt: number;
  sharedBytes: number;
  restartAt: number;
}

function slowestMs(bytes: number): number {
  return Math.ceil(bytes / UPLOAD_BYTES_PER_SECOND) * 1_000;
}

export class OpenUploads {
  readonly #open = new Set<OpenUpload>();
  #movedAt = Number.NEGATIVE_INFINITY;
  #stopListening = () => {};
  #timer: ReturnType<typeof setTimeout> | undefined;

  open(bytes: number, stillMs: number): RequestWatch {
    const now = performance.now();
    const upload: OpenUpload = {
      bytes,
      cut: new AbortController(),
      handedOver: 0,
      movedAt: now,
      sharedBytes: 0,
      restartAt: Number.POSITIVE_INFINITY,
      startedAt: now,
      stillMs,
    };
    if (this.#open.size === 0) {
      this.#stopListening = onReachable((how) => {
        if (how === "online") this.#online();
      });
    }
    this.#open.add(upload);
    const sharedBytes = this.#bytes();
    for (const open of this.#open) open.sharedBytes = Math.max(open.sharedBytes, sharedBytes);
    this.#cutStill();
    return {
      moved: (handedOver) => this.#moved(upload, handedOver),
      quiet: () => this.#close(upload),
      signal: upload.cut.signal,
    };
  }

  #moved(upload: OpenUpload, handedOver = upload.handedOver): void {
    if (!this.#open.has(upload)) return;
    upload.handedOver = handedOver;
    upload.movedAt = performance.now();
    upload.sharedBytes = this.#bytes();
    this.#movedAt = upload.movedAt;
    if (upload.restartAt !== Number.POSITIVE_INFINITY) {
      for (const open of this.#open) open.restartAt = Number.POSITIVE_INFINITY;
    }
    this.#cutStill();
  }

  #close(upload: OpenUpload): void {
    const wasLarge = this.#bytes() >= LARGE_UPLOAD_BYTES;
    if (!this.#open.delete(upload)) return;
    if (this.#open.size === 0) this.#stopListening();
    const bytes = this.#bytes();
    if (wasLarge && bytes < LARGE_UPLOAD_BYTES) {
      const now = performance.now();
      for (const left of this.#open) {
        left.movedAt = now;
        left.sharedBytes = bytes;
      }
    }
    this.#cutStill();
  }

  #online(): void {
    let handedOver = 0;
    for (const upload of this.#open) handedOver += upload.handedOver;
    for (const upload of this.#open) {
      upload.restartAt = this.#stillSince(upload) + upload.stillMs + slowestMs(handedOver);
    }
    this.#cutStill();
  }

  #bytes(): number {
    let bytes = 0;
    for (const upload of this.#open) bytes += upload.bytes;
    return bytes;
  }

  #stillSince(upload: OpenUpload): number {
    return Math.max(upload.startedAt, this.#movedAt);
  }

  #cutStill(): void {
    clearTimeout(this.#timer);
    const now = performance.now();
    const large = this.#bytes() >= LARGE_UPLOAD_BYTES;
    let next = Number.POSITIVE_INFINITY;
    for (const upload of this.#open) {
      if (upload.cut.signal.aborted) continue;
      const stillMs = large
        ? LARGE_UPLOAD_STILL_MS
        : upload.stillMs + slowestMs(upload.sharedBytes);
      const cutAt = (large ? this.#stillSince(upload) : upload.movedAt) + stillMs;
      if (cutAt <= now) upload.cut.abort(new UploadStoodStillError(stillMs));
      else if (upload.restartAt <= now) upload.cut.abort(new UploadRestartError());
      else next = Math.min(next, cutAt, upload.restartAt);
    }
    if (next !== Number.POSITIVE_INFINITY) {
      this.#timer = setTimeout(() => this.#cutStill(), Math.ceil(next - now));
    }
  }
}
