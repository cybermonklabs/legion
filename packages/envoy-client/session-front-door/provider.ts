import { randomUUID } from "node:crypto";
import { FrontDoorBlobTier, namedBlobHashes, sha256 } from "./blobs";
import {
  CHUNK_BYTES,
  type Environment,
  FrontDoorClient,
  FrontDoorError,
  FrontDoorTransportError,
} from "./client";
import {
  type ClaimingStorage,
  type Fence,
  HEADER_PREFIX_BYTES,
  holderFile,
  LEASE_TIMINGS,
  type LeaseHost,
  Leases,
  type LeaseTimings,
  sessionClaims,
} from "./leases";

type Title = { title?: string; source?: "auto" | "user"; updatedAt: string };
type TitleFields = {
  title?: string | null;
  titleSource?: string | null;
  titleUpdatedAt?: string | null;
};
type Entry = { path: string; size: number; mtimeMs: number };
type Scope = { readonly dirs: readonly string[]; readonly paths: readonly string[] };
type Window = { start: number; maxBytes: number | undefined };
type Read = { found: boolean; size: number; mtimeMs: number } & TitleFields;
type Host = LeaseHost & {
  env: Environment;
  IndexedSessionStorage: new (
    backend: FrontDoorBackend
  ) => ClaimingStorage & {
    initialize(): Promise<void>;
    drain(path?: string): Promise<void>;
  };
  SessionWriteConflictError: new (
    path: string,
    expected: number | null,
    actual: number | null
  ) => Error;
  enoent(path: string): Error;
  eexist(path: string): Error;
  localBlob(hash: string): Promise<Buffer | null>;
  logger: { warn(message: string, fields?: Record<string, unknown>): void };
  warnUser(message: string): void;
  storeUnavailable(message: string, cause?: unknown): Error;
};

type Refusal = { path?: string; existingPath?: string; fences?: readonly Fence[] };
const keepingBom = new TextDecoder("utf-8", { ignoreBOM: true });
const removingBom = new TextDecoder("utf-8");

export function appendID(path: string, expectedSize: number, content: string | Buffer): string {
  return sha256(`${path}\0${expectedSize}\0${sha256(content)}`);
}

function readTitle(row: TitleFields): Title | undefined {
  if (!row.titleUpdatedAt) return undefined;
  return {
    title: row.title ?? undefined,
    source: row.titleSource === "auto" || row.titleSource === "user" ? row.titleSource : undefined,
    updatedAt: row.titleUpdatedAt,
  };
}

function missing(error: unknown): boolean {
  return error instanceof FrontDoorError && error.status === 404 && error.code === "NOT_FOUND";
}

function conflictSize(value: unknown): value is number | null {
  return value === null || (typeof value === "number" && Number.isSafeInteger(value) && value >= 0);
}

class FrontDoorBackend {
  readonly scopeReads = "range" as const;
  readonly leases: Leases;
  readonly blobs: FrontDoorBlobTier;
  readonly #client: FrontDoorClient;
  readonly #reserved = new Set<string>();

  constructor(
    readonly host: Host,
    timing: LeaseTimings,
    ca?: string
  ) {
    this.#client = FrontDoorClient.fromEnv(host.env, ca);
    this.leases = new Leases(
      host,
      {
        call: (op, body, signal) => this.#call(op, body, {}, signal),
        head: async (path) => {
          const { head } = (await this.#optionalRead<Read & { head: string }>("slices", {
            path,
            prefixBytes: HEADER_PREFIX_BYTES,
            suffixBytes: 0,
          })) ?? { head: "" };
          return removingBom.decode(Buffer.from(head, "base64"));
        },
      },
      timing,
      holderFile(host.env)
    );
    this.blobs = new FrontDoorBlobTier({
      call: (op, body) => this.#call(op, body),
      upload: (id, offset, chunk) => this.#upload(id, offset, chunk),
      localBlob: (hash) => host.localBlob(hash),
      logger: host.logger,
      warnUser: (message) => host.warnUser(message),
      addReference: (path, hash, uploadId) =>
        this.#mutate("blob-reference", { path, hash, uploadId }, [path], { path }),
    });
  }

  async init(): Promise<void> {}

  #error(error: unknown, refusal: Refusal): unknown {
    if (
      error instanceof FrontDoorTransportError ||
      (error instanceof FrontDoorError && [502, 503, 504].includes(error.status))
    ) {
      return this.host.storeUnavailable("The session store is unavailable.", error);
    }
    if (!(error instanceof FrontDoorError)) return error;
    const { path, existingPath, fences = [] } = refusal;
    if (error.status === 409 && error.code === "LEASE_LOST") {
      const lostPath = path ?? fences[0]?.file;
      if (lostPath !== undefined) return this.leases.refusal(fences, error, lostPath);
    }
    if (path !== undefined && error.status === 409 && error.code === "SIZE_CONFLICT") {
      if (existingPath !== undefined) return this.host.eexist(existingPath);
      const { expectedSize, actualSize } = error.detail;
      if (!conflictSize(expectedSize) || !conflictSize(actualSize)) {
        return new Error("The store reported invalid conflict sizes.", { cause: error });
      }
      return new this.host.SessionWriteConflictError(path, expectedSize, actualSize);
    }
    return error;
  }

  async #call<T>(
    op: string,
    body: object,
    refusal: Refusal = {},
    signal?: AbortSignal,
    transportRetries?: { remaining: number }
  ): Promise<T> {
    for (;;) {
      try {
        return await this.#client.json<T>(op, body, signal);
      } catch (error) {
        if (
          transportRetries &&
          transportRetries.remaining > 0 &&
          error instanceof FrontDoorTransportError
        ) {
          transportRetries.remaining--;
          continue;
        }
        throw this.#error(error, refusal);
      }
    }
  }

  async #upload(uploadId: string, offset: number, chunk: Buffer): Promise<{ size: number }> {
    try {
      return await this.#client.upload(uploadId, offset, chunk);
    } catch (error) {
      throw this.#error(error, {});
    }
  }

  async #mutationContext(paths: readonly string[]) {
    const fences = this.leases.fencesOf(paths);
    await this.leases.awaitClaims(fences);
    return { fences, wire: this.leases.credentials(fences) };
  }

  async #reserve(path: string, wire: object, fences: readonly Fence[]): Promise<void> {
    if (this.#reserved.has(path)) return;
    await this.#call("reserve", { path, ...wire }, { path, fences });
    this.#reserved.add(path);
  }

  async #mutate(
    op: string,
    body: object,
    paths: readonly string[],
    refusal: Refusal
  ): Promise<void> {
    const { fences, wire } = await this.#mutationContext(paths);
    if (op === "blob-reference" && refusal.path !== undefined) {
      await this.#reserve(refusal.path, wire, fences);
    }
    try {
      await this.#call(op, { ...body, ...wire }, { ...refusal, fences });
    } catch (error) {
      if (refusal.path !== undefined && op !== "blob-reference" && missing(error))
        throw this.host.enoent(refusal.path);
      throw error;
    }
  }

  async #optionalRead<T>(op: string, body: object): Promise<T | null> {
    try {
      return await this.#call<T>(op, body);
    } catch (error) {
      if (missing(error)) return null;
      throw error;
    }
  }

  claimsPath(path: string): boolean {
    return this.leases.claimsPath(path);
  }

  async loadIndex(scope?: Scope): Promise<Entry[]> {
    return (await this.#call<{ entries: Entry[] }>("index", { scope })).entries;
  }

  async readFull(
    path: string
  ): Promise<{ text: string; title: Title | undefined; mtimeMs: number } | null> {
    const first = await this.#optionalRead<Read & { content: string }>("read", { path });
    if (!first?.found) return null;
    let text = first.content;
    let offset = Buffer.byteLength(text);
    if (offset < first.size) {
      const decoder = new TextDecoder("utf-8", { ignoreBOM: true });
      while (offset < first.size) {
        const maxBytes = Math.min(CHUNK_BYTES, first.size - offset);
        const page = await this.#from(path, offset, maxBytes, { start: offset, maxBytes });
        if (!page || page.bytes.length === 0) throw this.host.enoent(path);
        text += decoder.decode(page.bytes, { stream: true });
        offset += page.bytes.length;
      }
      text += decoder.decode();
    }
    return { text, title: readTitle(first), mtimeMs: first.mtimeMs };
  }

  async readSlices(
    path: string,
    prefixBytes: number,
    suffixBytes: number,
    keepBom = false
  ): Promise<[string, string, Title | undefined]> {
    const first = await this.#optionalRead<Read & { head: string; tail: string }>("slices", {
      path,
      prefixBytes: Math.min(prefixBytes, CHUNK_BYTES),
      suffixBytes: Math.min(suffixBytes, Math.max(0, CHUNK_BYTES - prefixBytes)),
    });
    if (!first?.found) throw this.host.enoent(path);
    const head = Buffer.from(first.head, "base64");
    const tail = Buffer.from(first.tail, "base64");
    const read = async (offset: number, length: number) => {
      const result = await this.readRange(path, offset, length);
      if (!result) throw this.host.enoent(path);
      return result;
    };
    const wantedHead = Math.min(prefixBytes, first.size);
    const wantedTail = Math.min(suffixBytes, first.size);
    return [
      (keepBom ? keepingBom : removingBom).decode(
        head.length === wantedHead ? head : await read(0, wantedHead)
      ),
      keepingBom.decode(
        tail.length === wantedTail ? tail : await read(first.size - wantedTail, wantedTail)
      ),
      readTitle(first),
    ];
  }

  async #from(path: string, offset: number, maxBytes: number | undefined, titled: Window) {
    const part = await this.#optionalRead<Read & { text: string }>("from", {
      path,
      offset,
      maxBytes,
      titled,
    });
    return part?.found
      ? { bytes: Buffer.from(part.text, "base64"), size: part.size, title: readTitle(part) }
      : null;
  }

  async readFrom(path: string, offset: number, maxBytes: number | undefined, titled: Window) {
    const first = await this.#from(path, offset, maxBytes, titled);
    if (!first) return null;
    const window = first.title ? titled : { start: offset, maxBytes };
    const start = Math.max(0, window.start);
    const end = Math.min(
      first.size,
      window.maxBytes === undefined ? first.size : window.start + window.maxBytes
    );
    const size = end - start;
    if (size <= first.bytes.length || first.bytes.length === 0) return first;
    const bytes = Buffer.allocUnsafe(size);
    let copied = first.bytes.copy(bytes);
    while (copied < size) {
      const start = Math.max(0, window.start) + copied;
      const maxBytes = Math.min(CHUNK_BYTES, size - copied);
      const page = await this.#from(path, start, maxBytes, { start, maxBytes });
      if (!page || page.bytes.length === 0) throw this.host.enoent(path);
      copied += page.bytes.copy(bytes, copied);
    }
    return { ...first, bytes };
  }

  async readRange(path: string, start: number, bytes: number): Promise<Uint8Array | null> {
    return (await this.readFrom(path, start, bytes, { start, maxBytes: bytes }))?.bytes ?? null;
  }

  async #content(
    text: string
  ): Promise<{ content: string } | { uploadId: string; length: number }> {
    const length = Buffer.byteLength(text);
    if (length <= CHUNK_BYTES) return { content: text };
    const uploadId = randomUUID();
    const encoder = new TextEncoder();
    const data = Buffer.allocUnsafe(CHUNK_BYTES);
    for (let cursor = 0, offset = 0; cursor < text.length; ) {
      let end = Math.min(cursor + CHUNK_BYTES, text.length);
      const last = text.charCodeAt(end - 1);
      const next = text.charCodeAt(end);
      if (last >= 0xd800 && last <= 0xdbff && next >= 0xdc00 && next <= 0xdfff) end--;
      const { read, written } = encoder.encodeInto(text.slice(cursor, end), data);
      const answer = await this.#upload(uploadId, offset, data.subarray(0, written));
      cursor += read;
      offset += written;
      if (answer.size !== offset) throw new Error("The store reported a different staged length.");
    }
    return { uploadId, length };
  }

  async #write(op: "write" | "append", path: string, text: string, fields: object): Promise<void> {
    const { fences, wire } = await this.#mutationContext([path]);
    await this.#reserve(path, wire, fences);
    const hashes = [...namedBlobHashes(text)];
    let linked = await this.blobs.link(path, hashes);
    const content = await this.#content(text);
    const transportRetries = op === "append" ? { remaining: 3 } : undefined;
    for (let retry = false; ; retry = true) {
      try {
        await this.#call(
          op,
          {
            path,
            ...fields,
            ...wire,
            ...content,
            requireBlobs: linked.length ? linked : undefined,
          },
          { path, fences },
          undefined,
          transportRetries
        );
        return;
      } catch (error) {
        if (
          retry ||
          !(error instanceof FrontDoorError) ||
          (error.code !== "BLOB_PROOF_REQUIRED" && error.code !== "BLOBS_GONE")
        )
          throw error;
        linked = await this.blobs.link(path, hashes);
      }
    }
  }

  writeFull(
    path: string,
    content: string,
    mtimeMs: number,
    title?: Title,
    expectedSize?: number | null
  ): Promise<void> {
    return this.#write("write", path, content, { mtimeMs, title, expectedSize });
  }

  append(path: string, line: string, mtimeMs: number, expectedSize?: number): Promise<void> {
    return this.appendBatch(path, [line], mtimeMs, expectedSize);
  }

  async appendBatch(
    path: string,
    lines: readonly string[],
    mtimeMs: number,
    expectedSize?: number
  ): Promise<void> {
    const content = lines.join("");
    const size =
      expectedSize ??
      (await this.#optionalRead<Read>("slices", { path, prefixBytes: 0, suffixBytes: 0 }))?.size ??
      0;
    await this.#write("append", path, content, {
      mtimeMs,
      expectedSize: size,
      opId: appendID(path, size, content),
    });
  }

  updateSessionTitle(path: string, title: Title, mtimeMs: number): Promise<void> {
    return this.#mutate("title", { path, title, mtimeMs }, [path], { path });
  }

  truncate(path: string, mtimeMs: number): Promise<void> {
    return this.#mutate("truncate", { path, mtimeMs }, [path], { path });
  }

  remove(paths: string[], dir?: string): Promise<void> {
    return this.#mutate("remove", { paths, dir }, paths.length || !dir ? paths : [dir], {
      path: paths[0] ?? dir,
    });
  }

  async move(src: string, dst: string, mtimeMs: number, noReplace?: boolean): Promise<void> {
    if (src === dst) {
      if (!(await this.#optionalRead("slices", { path: src, prefixBytes: 0, suffixBytes: 0 })))
        throw this.host.enoent(src);
      return;
    }
    const { wire, fences } = await this.#mutationContext([src, dst]);
    await this.#reserve(dst, wire, fences);
    try {
      await this.#call(
        "move",
        { src, dst, mtimeMs, noReplace, ...wire },
        { path: src, existingPath: noReplace ? dst : undefined, fences }
      );
    } catch (error) {
      if (missing(error)) throw this.host.enoent(src);
      throw error;
    }
    this.leases.moveLease(src, dst);
  }

  async findPathsById(id: string): Promise<Entry[]> {
    if (!id || Buffer.byteLength(id) > 255) return [];
    for (const character of id) {
      const code = character.codePointAt(0) ?? 0;
      if (code < 0x20 || code === 0x7f || (code >= 0xd800 && code <= 0xdfff)) return [];
    }
    try {
      return (await this.#call<{ entries: Entry[] }>("find-by-id", { id })).entries;
    } catch (error) {
      if (error instanceof FrontDoorError && error.code === "SESSION_FORBIDDEN") return [];
      throw error;
    }
  }
}

export default async function createStorage(
  host: Host,
  options: { lease?: LeaseTimings; ca?: string } = {}
) {
  if (typeof host.storeUnavailable !== "function" || typeof host.logger?.warn !== "function") {
    throw new Error("The Oh My Pi storage host must provide storeUnavailable and logger.warn.");
  }
  const backend = new FrontDoorBackend(host, options.lease ?? LEASE_TIMINGS, options.ca);
  const { leases, blobs } = backend;
  class FrontDoorSessionStorage extends host.IndexedSessionStorage {
    readonly blobTier = blobs;

    override async drain(path?: string): Promise<void> {
      try {
        await super.drain(path);
        await blobs.land().catch(() => undefined);
      } finally {
        await leases.releasesSettled();
      }
    }
  }
  const storage = new FrontDoorSessionStorage(backend);
  Object.assign(storage, sessionClaims(storage, leases));
  await storage.initialize();
  return storage;
}
