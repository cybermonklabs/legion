import { FrontDoorError } from "./client";

// A port of the blob tier of omp's SQL store (SqlBlobTier, sql-session-storage.ts at the release the
// sessions image pins) onto the front door's blob operations, so a session resumed on another
// machine gets back the images it cannot draw again. The tier's `sweep`, an operator act of
// `omp gc --blobs`, is not served through the front door and runs against the database; its
// `repair` rewrites nothing, since the front door never answers a row whose bytes miss their key.
// The front door takes smaller blobs than the database does; a blob it refuses for its size is left
// out of the store, as one the tier cannot land, and the session's user is told.

/** How a transcript names a blob: omp's `BLOB_PREFIX` and the blob's SHA-256 in hex. */
const BLOB_REF = /blob:sha256:([0-9a-f]{64})/g;
/** Tries of one blob write, and the wait before the second, doubled before each later one. */
const BLOB_WRITE_ATTEMPTS = 3;
const BLOB_RETRY_MS = 250;
/** Hashes one size read asks for, and bytes one read asks for (a larger blob is read alone). */
const BLOB_READ_BATCH = 100;
const BLOB_READ_BYTES = 16 * 1024 * 1024;

/** The blob hashes `text` (a transcript, or one line of it) names. */
export function namedBlobHashes(text: string): Set<string> {
  const hashes = new Set<string>();
  if (!text.includes("blob:sha256:")) return hashes;
  for (const match of text.matchAll(BLOB_REF)) hashes.add(match[1] ?? "");
  return hashes;
}

/** The SHA-256 of `data`, in hex: the key of its blob row. */
function blobSha256(data: Uint8Array): string {
  return new Bun.SHA256().update(data).digest("hex");
}

/** `items` in runs of at most `size`. */
function batches<T>(items: readonly T[], size: number): T[][] {
  const runs: T[][] = [];
  for (let start = 0; start < items.length; start += size)
    runs.push(items.slice(start, start + size));
  return runs;
}

/** The largest blob the session front door takes (its contract, section 3c); the database takes more. */
export const FRONT_DOOR_BLOB_LIMIT_BYTES = 32 * 1024 * 1024;

/**
 * Whether `error` is the front door refusing an image for its size. Asked only of an upload or a
 * read of images, where a front door from before BLOB_TOO_LARGE answers TOO_LARGE for the same.
 * Its other 413s, a session file over its limit or a listing over its bound, are no image's size.
 */
export function isBlobTooLarge(error: unknown): error is FrontDoorError {
  if (!(error instanceof FrontDoorError) || error.status !== 413) return false;
  return error.code === "BLOB_TOO_LARGE" || error.code === "TOO_LARGE";
}

/** The line a session's user is shown for a blob the front door refused for its size. */
export function tooLargeNotice(hash: string, bytes: number): string {
  return `Session image ${hash} (${bytes} bytes) is larger than the session store takes, so it is not stored there and will not be restored when this session is resumed on another machine.`;
}

/** The line a session's user is shown for a stored image the front door will not read back for its size. */
export function unservedNotice(hash: string, bytes: number): string {
  return `Session image ${hash} (${bytes} bytes) is larger than the session front door serves, so it is not restored on this machine.`;
}

/** Whether `value` is a blob's key, a SHA-256 in hex: the only name a hash the store answers may give a file. */
export function isBlobHash(value: unknown): value is string {
  return typeof value === "string" && /^[0-9a-f]{64}$/.test(value);
}

/** omp's `SessionBlobSweep`, which this tier never answers. */
interface BlobSweep {
  candidates: number;
  deleted: number;
  bytes: number;
}

/** The front door, the machine and the session's user, as the tier reaches them. */
export interface BlobCalls {
  /** One signed operation; a refusal throws {@link FrontDoorError}. */
  call<T>(op: string, body: object): Promise<T>;
  /** The machine's blob store: bytes that hash to `hash`, else null (omp's `localBlob`). */
  localBlob(hash: string): Promise<Buffer | null>;
  /** Reference `hashes` from `path` in a write of its own under the path's fence (the release's `addReferences`). */
  addReferences(path: string, hashes: readonly string[]): Promise<void>;
  /** omp's log, where the release's tier warns. */
  logger: { warn(message: string, fields?: Record<string, unknown>): void };
  /** One line the running omp mode shows its user as a warning. */
  warnUser(message: string): void;
}

/** omp's SessionBlobTier over the front door; see SqlBlobTier at the release for each rule. */
export class FrontDoorBlobTier {
  /** Hashes the store holds, each with its MIME type when known: written by this store, or found there. */
  readonly #landed = new Map<string, string | undefined>();
  readonly #queued = new Map<string, { data: Buffer; mimeType: string | undefined }>();
  /** The last error of each queued blob whose write failed. */
  readonly #failed = new Map<string, Error>();
  /** Blobs the front door refused for their size: never sent again, and their user told once. */
  readonly #tooLarge = new Set<string>();
  /** Stored images the front door would not read back for their size, whose user was told. */
  readonly #unserved = new Set<string>();
  #tail: Promise<void> = Promise.resolve();

  constructor(readonly calls: BlobCalls) {}

  store(hash: string, data: Buffer, mimeType: string | undefined): void {
    if (this.#landed.has(hash) || this.#queued.has(hash) || this.#tooLarge.has(hash)) return;
    this.#queued.set(hash, { data, mimeType });
    // Start now, ahead of the transcript write that names it; that write tries a failure again.
    this.land([hash]).catch(() => undefined);
  }

  /** Whether `hash` is a blob of this store's: landed by it, found in the store, or queued. */
  knows(hash: string): boolean {
    return this.#landed.has(hash) || this.#queued.has(hash);
  }

  /**
   * Land the queued blobs among `hashes` (every queued blob, without `hashes`), behind the ones
   * queued before them. Rejects when one of `hashes` did not land in its tries; it stays queued.
   */
  async land(hashes?: Iterable<string>): Promise<void> {
    const wanted =
      hashes === undefined
        ? [...this.#queued.keys()]
        : [...hashes].filter((hash) => this.#queued.has(hash));
    if (wanted.length === 0) return;
    const landing = this.#tail.then(() => this.#landQueued());
    this.#tail = landing;
    await landing;
    for (const hash of wanted) {
      if (!this.#queued.has(hash)) continue;
      throw this.#failed.get(hash) ?? new Error(`session image ${hash} is still queued`);
    }
  }

  /** Queue again, from the machine's blob store, each of `hashes` a delete took after it landed; answers those queued. */
  async reland(hashes: readonly string[]): Promise<string[]> {
    const queued: string[] = [];
    for (const hash of hashes) {
      const mimeType = this.#landed.get(hash);
      this.#landed.delete(hash);
      const data = await this.calls.localBlob(hash);
      if (!data) continue;
      this.store(hash, data, mimeType);
      queued.push(hash);
    }
    return queued;
  }

  /**
   * Prove this principal holds the bytes of `hashes`, which the front door asked proof of: upload
   * each from the queue or the machine's blob store. Answers those it could not prove: neither
   * holds them, or the store refused them for their size.
   */
  async prove(hashes: readonly string[]): Promise<string[]> {
    const unproven: string[] = [];
    for (const hash of hashes) {
      const queued = this.#queued.get(hash);
      const data = this.#tooLarge.has(hash)
        ? null
        : (queued?.data ?? (await this.calls.localBlob(hash)));
      if (!data || blobSha256(data) !== hash) {
        unproven.push(hash);
        continue;
      }
      if (!(await this.#upload(hash, data, queued?.mimeType ?? this.#landed.get(hash)))) {
        unproven.push(hash);
      }
    }
    return unproven;
  }

  /** One land's pass over the queued blobs, in the order they were queued. */
  async #landQueued(): Promise<void> {
    for (const [hash, blob] of [...this.#queued]) {
      if (this.#queued.get(hash) !== blob) continue;
      try {
        await this.#landOne(hash, blob.data, blob.mimeType);
        this.#failed.delete(hash);
      } catch (error) {
        const cause = error instanceof Error ? error : new Error(String(error));
        this.#failed.set(
          hash,
          new Error(
            `session image ${hash} did not reach the session store, so no transcript naming it is written yet: ${cause.message}`,
            { cause }
          )
        );
      }
    }
  }

  /** Write one blob, in at most {@link BLOB_WRITE_ATTEMPTS} tries; one refused for its size leaves the queue. */
  async #landOne(hash: string, data: Buffer, mimeType: string | undefined): Promise<void> {
    // A row is never replaced by a later write, so bytes that do not hash to their key are kept out.
    if (blobSha256(data) !== hash) {
      this.#queued.delete(hash);
      this.calls.logger.warn(
        "A session image's bytes do not hash to its reference, so the session store does not store them",
        { hash, bytes: data.byteLength }
      );
      return;
    }
    for (let attempt = 1; ; attempt++) {
      try {
        await this.#upload(hash, data, mimeType);
        this.#queued.delete(hash);
        return;
      } catch (error) {
        if (attempt >= BLOB_WRITE_ATTEMPTS) {
          this.calls.logger.warn(
            "Storing a session blob in the session store failed; the next write naming it tries again",
            {
              hash,
              bytes: data.byteLength,
              attempts: attempt,
              error: error instanceof Error ? error.message : String(error),
            }
          );
          throw error;
        }
        await Bun.sleep(BLOB_RETRY_MS * 2 ** (attempt - 1));
      }
    }
  }

  /**
   * Send one blob: `true` once the store holds it, `false` when the store refused it for its size,
   * which leaves it out of the store for good and tells the session's user, once.
   */
  async #upload(hash: string, data: Buffer, mimeType: string | undefined): Promise<boolean> {
    try {
      await this.calls.call("blob-store", {
        blobs: [{ hash, data: data.toString("base64"), mimeType }],
      });
    } catch (error) {
      if (!isBlobTooLarge(error)) throw error;
      this.#queued.delete(hash);
      if (!this.#tooLarge.has(hash)) {
        this.#tooLarge.add(hash);
        this.calls.logger.warn("The session store refused a session image for its size", {
          hash,
          bytes: data.byteLength,
        });
        this.calls.warnUser(tooLargeNotice(hash, data.byteLength));
      }
      return false;
    }
    this.#landed.set(hash, mimeType);
    return true;
  }

  /** Of `hashes`, the ones the store holds for this principal, each with its size in bytes. */
  async sizes(hashes: readonly string[]): Promise<Map<string, number>> {
    const sizes = new Map<string, number>();
    for (const batch of batches(hashes, BLOB_READ_BATCH)) {
      const answer = await this.calls.call<{ sizes: Record<string, number> }>("blob-sizes", {
        hashes: batch,
      });
      for (const [hash, size] of Object.entries(answer.sizes)) sizes.set(hash, size);
    }
    for (const hash of sizes.keys()) if (!this.#landed.has(hash)) this.#landed.set(hash, undefined);
    return sizes;
  }

  /**
   * Read the bytes of `hashes` in batches bounded by bytes, handing each blob to `visit` before the
   * next batch. A blob the store held back to keep its answer within the bound is asked for again.
   */
  async read(
    hashes: readonly string[],
    visit: (hash: string, data: Buffer) => Promise<void>
  ): Promise<void> {
    const sizes = await this.sizes(hashes);
    let batch: string[] = [];
    let bytes = 0;
    for (const [hash, size] of sizes) {
      if (batch.length > 0 && (bytes + size > BLOB_READ_BYTES || batch.length >= BLOB_READ_BATCH)) {
        await this.#readSome(batch, sizes, visit);
        batch = [];
        bytes = 0;
      }
      batch.push(hash);
      bytes += size;
    }
    if (batch.length > 0) await this.#readSome(batch, sizes, visit);
  }

  /**
   * Read `asked`, asking again for the blobs the store held back. A batch the store refuses for an
   * image's size is read one image at a time, and an image refused alone is left out of the read:
   * the database holds images larger than the front door serves. Its user is told, once.
   */
  async #readSome(
    asked: readonly string[],
    sizes: ReadonlyMap<string, number>,
    visit: (hash: string, data: Buffer) => Promise<void>
  ): Promise<void> {
    let left = asked;
    while (left.length > 0) {
      let answer: { blobs: { hash: string; data: string }[]; unread?: string[] };
      try {
        answer = await this.calls.call("blob-read", { hashes: left, maxBytes: BLOB_READ_BYTES });
      } catch (error) {
        if (!isBlobTooLarge(error)) throw error;
        const [only] = left;
        if (left.length > 1 || only === undefined) {
          for (const hash of left) await this.#readSome([hash], sizes, visit);
          return;
        }
        if (this.#unserved.has(only)) return;
        this.#unserved.add(only);
        const bytes = sizes.get(only) ?? 0;
        this.calls.logger.warn("The session store refused to read a session image for its size", {
          hash: only,
          bytes,
        });
        this.calls.warnUser(unservedNotice(only, bytes));
        return;
      }
      for (const blob of answer.blobs) await visit(blob.hash, Buffer.from(blob.data, "base64"));
      const unread = answer.unread ?? [];
      if (answer.blobs.length === 0 && unread.length > 0) {
        throw new Error(
          `the session store read none of the ${unread.length} session images it holds`
        );
      }
      left = unread;
    }
  }

  /**
   * Rewrites nothing: the front door stores no bytes it has not hashed and has no operation that
   * finds a row whose bytes miss their key. omp's restore of a resumed session calls this before it
   * reads the images the machine lacks, so it answers rather than refuses.
   */
  async repair(): Promise<number> {
    return 0;
  }

  /** Record that the session at `sessionPath` names `hashes`, once the queued ones among them land. */
  async reference(sessionPath: string, hashes: readonly string[]): Promise<void> {
    await this.land(hashes);
    await this.calls.addReferences(sessionPath, hashes);
  }

  async sweep(): Promise<BlobSweep> {
    throw new Error(
      "the session front door does not sweep blobs: an operator runs `omp gc --blobs` against the session database"
    );
  }

  /** Of `hashes`, the ones a path of this principal references. */
  async referenced(hashes: readonly string[]): Promise<Set<string>> {
    const answer = await this.calls.call<{ hashes: string[] }>("blob-referenced", { hashes });
    return new Set(answer.hashes);
  }
}
