import { randomUUID } from "node:crypto";
import { open } from "node:fs/promises";
import { CHUNK_BYTES, FrontDoorError, stageUpload } from "./client";

const BLOB_ROW_BYTES = 512 * 1024 * 1024;
const SIZE_BATCH = 100;
const BLOB_REF = /blob:sha256:([0-9a-f]{64})/g;

export function namedBlobHashes(text: string): Set<string> {
  const hashes = new Set<string>();
  if (text.includes("blob:sha256:")) {
    for (const match of text.matchAll(BLOB_REF)) hashes.add(match[1]);
  }
  return hashes;
}

export function isBlobHash(value: unknown): value is string {
  return typeof value === "string" && /^[0-9a-f]{64}$/.test(value);
}

export const sha256 = (data: string | Uint8Array): string =>
  new Bun.SHA256().update(data).digest("hex");

export async function publishBlob(
  send: BlobCalls["upload"],
  publish: (body: object) => Promise<unknown>,
  hash: string,
  data: Buffer,
  mimeType?: string
): Promise<string> {
  const uploadId = randomUUID();
  await stageUpload(send, uploadId, data);
  const size = data.length;
  let hashes: string[] | undefined;
  if (size > BLOB_ROW_BYTES) {
    hashes = [];
    for (let offset = 0; offset < size; offset += BLOB_ROW_BYTES) {
      const part = data.subarray(offset, offset + BLOB_ROW_BYTES);
      const hash = sha256(part);
      await publish({ hash, size: part.length, offset, totalSize: size, uploadId });
      hashes.push(hash);
    }
  }
  await publish({ hash, size, hashes, uploadId, mimeType });
  return uploadId;
}

export interface BlobCalls {
  call<T>(op: string, body: object): Promise<T>;
  upload(uploadId: string, offset: number, chunk: Buffer): Promise<{ size: number }>;
  localBlob(hash: string): Promise<Buffer | null>;
  addReference(path: string, hash: string, uploadId?: string): Promise<void>;
  logger: { warn(message: string, fields?: Record<string, unknown>): void };
  warnUser(message: string): void;
}

type Image = { data: Buffer; mimeType: string | undefined };

export class FrontDoorBlobTier {
  readonly #queued = new Map<string, Image>();
  readonly #uploads = new Map<string, string>();
  readonly #refused = new Set<string>();
  #tail = Promise.resolve();

  constructor(readonly calls: BlobCalls) {}

  store(hash: string, data: Buffer, mimeType: string | undefined): void {
    if (this.#uploads.has(hash) || this.#queued.has(hash) || this.#refused.has(hash)) return;
    if (sha256(data) !== hash) {
      this.calls.logger.warn("Image bytes do not match their session reference.", {
        hash,
        bytes: data.length,
      });
      return;
    }
    this.#queued.set(hash, { data, mimeType });
    void this.land([hash]).catch(() => {});
  }

  async #upload(hash: string, image: Image): Promise<string | undefined> {
    try {
      return await publishBlob(
        this.calls.upload,
        (body) => this.calls.call("blob-store", body),
        hash,
        image.data,
        image.mimeType
      );
    } catch (error) {
      if (!(error instanceof FrontDoorError) || error.status !== 413 || error.code !== "TOO_LARGE")
        throw error;
      if (!this.#refused.has(hash)) {
        this.#refused.add(hash);
        this.calls.warnUser(
          `The session store refused image ${hash} (${image.data.length} bytes) because of its size.`
        );
      }
      return undefined;
    }
  }

  async land(hashes: Iterable<string> = this.#queued.keys()): Promise<void> {
    const wanted = Array.from(hashes).filter((hash) => this.#queued.has(hash));
    if (!wanted.length) return;
    const landing = this.#tail.then(async () => {
      for (const hash of wanted) {
        const image = this.#queued.get(hash);
        if (!image) continue;
        const upload = await this.#upload(hash, image);
        if (upload) this.#uploads.set(hash, upload);
        this.#queued.delete(hash);
      }
    });
    this.#tail = landing.catch(() => {});
    await landing;
  }

  async reference(path: string, hashes: readonly string[]): Promise<void> {
    await this.link(path, hashes);
  }

  async link(path: string, hashes: readonly string[]): Promise<string[]> {
    await this.land(hashes);
    const linked: string[] = [];
    for (const hash of hashes) {
      if (!isBlobHash(hash) || this.#refused.has(hash)) continue;
      const staged = this.#uploads.get(hash);
      try {
        try {
          await this.calls.addReference(path, hash, staged);
        } catch (error) {
          if (!staged || !(error instanceof FrontDoorError) || error.code !== "NOT_FOUND")
            throw error;
          this.#uploads.delete(hash);
          await this.calls.addReference(path, hash);
        }
        this.#uploads.delete(hash);
        linked.push(hash);
      } catch (error) {
        if (
          !(error instanceof FrontDoorError) ||
          (error.code !== "BLOB_PROOF_REQUIRED" && error.code !== "BLOBS_GONE")
        )
          throw error;
        const data = await this.calls.localBlob(hash);
        if (!data || sha256(data) !== hash) continue;
        const upload = await this.#upload(hash, { data, mimeType: undefined });
        if (!upload) continue;
        this.#uploads.set(hash, upload);
        await this.calls.addReference(path, hash, upload);
        this.#uploads.delete(hash);
        linked.push(hash);
      }
    }
    return linked;
  }

  async sizes(hashes: readonly string[]): Promise<Map<string, number>> {
    const sizes = new Map<string, number>();
    for (let start = 0; start < hashes.length; start += SIZE_BATCH) {
      const answer = await this.calls.call<{ sizes: Record<string, number> }>("blob-sizes", {
        hashes: hashes.slice(start, start + SIZE_BATCH),
      });
      for (const [hash, size] of Object.entries(answer.sizes)) sizes.set(hash, size);
    }
    return sizes;
  }

  async #pages(
    hash: string,
    size: number,
    visit: (data: Buffer, offset: number) => void | Promise<void>
  ): Promise<void> {
    for (let offset = 0; offset < size; offset += CHUNK_BYTES) {
      const length = Math.min(CHUNK_BYTES, size - offset);
      const page = await this.calls.call<{ data: string }>("blob-read", { hash, offset, length });
      const data = Buffer.from(page.data, "base64");
      if (data.length !== length)
        throw new Error("The session store returned an incomplete image page.");
      await visit(data, offset);
    }
  }

  async readToFile(hash: string, destination: string): Promise<number> {
    const size = (await this.sizes([hash])).get(hash);
    if (size === undefined) throw new FrontDoorError(404, "NOT_FOUND", {});
    const file = await open(destination, "w", 0o600);
    try {
      await this.#pages(hash, size, (data) => file.writeFile(data));
      return size;
    } finally {
      await file.close();
    }
  }

  async read(
    hashes: readonly string[],
    visit: (hash: string, data: Buffer) => Promise<void>
  ): Promise<void> {
    // Hosts without readToFile require one complete image in their callback.
    for (const [hash, size] of await this.sizes(hashes)) {
      const data = Buffer.allocUnsafe(size);
      await this.#pages(hash, size, (page, offset) => {
        page.copy(data, offset);
      });
      await visit(hash, data);
    }
  }

  async repair(): Promise<number> {
    return 0;
  }

  async sweep(): Promise<never> {
    throw new Error("Run omp gc --blobs against the direct store.");
  }

  async referenced(hashes: readonly string[]): Promise<Set<string>> {
    const answer = await this.calls.call<{ hashes: string[] }>("blob-referenced", { hashes });
    return new Set(answer.hashes);
  }
}
