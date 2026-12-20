import type { BrokerEnvironment } from "@legion/cipher-client/environment";
import { FrontDoorClient, FrontDoorError } from "./client";
import {
  type ClaimingStorage,
  type Fence,
  HEADER_PREFIX_BYTES,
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
type Host = LeaseHost & {
  env: BrokerEnvironment;
  IndexedSessionStorage: new (
    backend: FrontDoorBackend
  ) => ClaimingStorage & { initialize(): Promise<void>; drain(path?: string): Promise<void> };
  SessionWriteConflictError: new (
    path: string,
    expectedSize: number | null,
    actualSize: number | null
  ) => Error;
  enoent(path: string): Error;
  eexist(path: string): Error;
};
/** How a refusal maps to omp's errors: the path it names, a move's destination, and the leases the write was fenced under. */
type Refusal = { path?: string; existingPath?: string; fences?: readonly Fence[] };

function readTitle(row: TitleFields): Title | undefined {
  if (!row.titleUpdatedAt) return undefined;
  return {
    title: row.title ?? undefined,
    source: row.titleSource === "auto" || row.titleSource === "user" ? row.titleSource : undefined,
    updatedAt: row.titleUpdatedAt,
  };
}

const keepingBom = new TextDecoder("utf-8", { ignoreBOM: true });
const removingBom = new TextDecoder("utf-8");
const canonicalId = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const idTemplate = "00000000-0000-0000-0000-000000000000";

function isConflictSize(value: unknown): value is number | null {
  return value === null || (typeof value === "number" && Number.isSafeInteger(value) && value >= 0);
}

class FrontDoorBackend {
  readonly scopeReads = "range" as const;
  readonly leases: Leases;
  readonly #client: FrontDoorClient;

  constructor(
    readonly host: Host,
    lease: LeaseTimings
  ) {
    this.#client = new FrontDoorClient(host.env.OMP_SESSION_FRONT_DOOR_URL ?? "", host.env);
    this.leases = new Leases(
      host,
      {
        call: (op, body, signal) => this.#client.json(op, body, signal),
        head: async (path) => {
          const { found, head } = await this.#call<{ found: boolean; head: string }>("slices", {
            path,
            prefixBytes: HEADER_PREFIX_BYTES,
            suffixBytes: 0,
          }).catch((error: unknown) => {
            // A path that holds no row (or no row of this principal's) has no header.
            if (error instanceof FrontDoorError && error.status === 404)
              return { found: false, head: "" };
            throw error;
          });
          return found ? removingBom.decode(Buffer.from(head, "base64")) : "";
        },
      },
      lease
    );
  }

  async init(): Promise<void> {}

  async #call<T>(op: string, body: object, refusal: Refusal = {}): Promise<T> {
    try {
      return await this.#client.json<T>(op, body);
    } catch (error) {
      if (!(error instanceof FrontDoorError)) throw error;
      const { path, existingPath = path, fences = [] } = refusal;
      if (error.status === 409 && error.code === "LEASE_LOST") {
        const lostPath = path ?? fences[0]?.file;
        if (lostPath !== undefined) throw this.leases.refusal(fences, error, lostPath);
      }
      if (path !== undefined) {
        if (error.status === 404 && error.code === "ENOENT") throw this.host.enoent(path);
        if (error.status === 409 && error.code === "EEXIST")
          throw this.host.eexist(existingPath ?? path);
        if (error.status === 409 && error.code === "CONFLICT") {
          const { expectedSize, actualSize } = error.detail;
          if (!isConflictSize(expectedSize) || !isConflictSize(actualSize)) {
            throw new Error("CONFLICT response has invalid expectedSize or actualSize", {
              cause: error,
            });
          }
          throw new this.host.SessionWriteConflictError(path, expectedSize, actualSize);
        }
      }
      throw error;
    }
  }

  /** A write of `paths`, fenced as the release fences it: behind each claim, and under each path's lease. */
  async #write(
    op: string,
    body: object,
    paths: readonly string[],
    refusal: Refusal
  ): Promise<void> {
    const fences = this.leases.fencesOf(paths);
    await this.leases.awaitClaims(fences);
    await this.#call(op, { ...body, fence: this.leases.fenceBody(fences) }, { ...refusal, fences });
  }

  claimsPath(path: string): boolean {
    return this.leases.claimsPath(path);
  }

  async loadIndex(scope?: Scope): Promise<Entry[]> {
    const result = await this.#call<{ entries: Entry[] }>("index", { scope });
    return result.entries;
  }

  async readFull(
    path: string
  ): Promise<{ text: string; title: Title | undefined; mtimeMs?: number } | null> {
    const result = await this.#call<
      { found: boolean; content: string; mtimeMs: number } & TitleFields
    >("read", { path }, { path });
    return result.found
      ? { text: result.content, title: readTitle(result), mtimeMs: result.mtimeMs }
      : null;
  }

  async readSlices(
    path: string,
    prefixBytes: number,
    suffixBytes: number,
    keepBom = false
  ): Promise<[string, string, Title | undefined]> {
    const result = await this.#call<{ found: boolean; head: string; tail: string } & TitleFields>(
      "slices",
      { path, prefixBytes, suffixBytes },
      { path }
    );
    if (!result.found) throw this.host.enoent(path);
    return [
      (keepBom ? keepingBom : removingBom).decode(Buffer.from(result.head, "base64")),
      keepingBom.decode(Buffer.from(result.tail, "base64")),
      readTitle(result),
    ];
  }

  async readFrom(
    path: string,
    offset: number,
    maxBytes: number | undefined,
    titled: Window
  ): Promise<{ bytes: Uint8Array; size: number; title: Title | undefined } | null> {
    const result = await this.#call<{ found: boolean; size: number; text: string } & TitleFields>(
      "from",
      { path, offset, maxBytes, titled },
      { path }
    );
    return result.found
      ? { bytes: Buffer.from(result.text, "base64"), size: result.size, title: readTitle(result) }
      : null;
  }

  async readRange(path: string, start: number, bytes: number): Promise<Uint8Array | null> {
    return (await this.readFrom(path, start, bytes, { start, maxBytes: bytes }))?.bytes ?? null;
  }

  async writeFull(
    path: string,
    content: string,
    mtimeMs: number,
    title?: Title,
    expectedSize?: number | null
  ): Promise<void> {
    await this.#write("write", { path, content, mtimeMs, title, expectedSize }, [path], { path });
  }

  async append(path: string, line: string, mtimeMs: number, expectedSize?: number): Promise<void> {
    await this.appendBatch(path, [line], mtimeMs, expectedSize);
  }

  async appendBatch(
    path: string,
    lines: readonly string[],
    mtimeMs: number,
    expectedSize?: number
  ): Promise<void> {
    await this.#write("append", { path, lines, mtimeMs, expectedSize }, [path], { path });
  }

  async updateSessionTitle(path: string, title: Title, mtimeMs: number): Promise<void> {
    await this.#write("title", { path, title, mtimeMs }, [path], { path });
  }

  async truncate(path: string, mtimeMs: number): Promise<void> {
    await this.#write("truncate", { path, mtimeMs }, [path], { path });
  }

  async remove(paths: string[], dir?: string): Promise<void> {
    await this.#write("remove", { paths, dir }, paths, {});
  }

  async move(src: string, dst: string, mtimeMs: number, noReplace?: boolean): Promise<void> {
    // As the release: a move onto itself only checks that the path is there, under no fence.
    if (src === dst) {
      const { found } = await this.#call<{ found: boolean }>(
        "slices",
        { path: src, prefixBytes: 0, suffixBytes: 0 },
        { path: src }
      );
      if (!found) throw this.host.enoent(src);
      return;
    }
    await this.#write("move", { src, dst, mtimeMs, noReplace }, [src, dst], {
      path: src,
      existingPath: dst,
    });
    this.leases.moveLease(src, dst);
  }

  async findPathsById(id: string): Promise<Entry[]> {
    if (
      !id ||
      id.length > 255 ||
      id.includes("\0") ||
      /[\uD800-\uDBFF](?![\uDC00-\uDFFF])|(?<![\uD800-\uDBFF])[\uDC00-\uDFFF]/u.test(id)
    )
      return [];
    const key = id.replace(/[A-Z]+/g, (letters) => letters.toLowerCase());
    return (await this.#call<{ entries: Entry[] }>("find-by-id", { id: key })).entries;
  }

  async findPathsByIdPrefix(prefix: string): Promise<Entry[] | undefined> {
    if (
      !prefix ||
      prefix.length > idTemplate.length ||
      !canonicalId.test(prefix + idTemplate.slice(prefix.length))
    )
      return undefined;
    return (await this.#call<{ entries: Entry[] }>("find-by-id-prefix", { prefix })).entries;
  }
}

/**
 * omp's storage module: an IndexedSessionStorage over the front door, which claims the sessions it
 * writes as the release's SQL store does. `options.lease` sets the lease timings, as the SQL store's
 * own option does; omp passes none.
 */
export default async function createStorage(host: Host, options: { lease?: LeaseTimings } = {}) {
  const backend = new FrontDoorBackend(host, options.lease ?? LEASE_TIMINGS);
  const { leases } = backend;
  class FrontDoorSessionStorage extends host.IndexedSessionStorage {
    /** The indexed storage's drain, then the claim releases in flight, so a closed session's lease is gone. */
    override async drain(path?: string): Promise<void> {
      try {
        await super.drain(path);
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
