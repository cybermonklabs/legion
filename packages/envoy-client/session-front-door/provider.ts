import type { BrokerEnvironment } from "@legion/cipher-client/environment";
import { FrontDoorBlobTier, isBlobHash, namedBlobHashes } from "./blobs";
import { FrontDoorClient, FrontDoorError, FrontDoorTransportError, fileTooLarge } from "./client";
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
  /** The machine's blob store: bytes that hash to `hash`, else null (omp's `localBlob`). */
  localBlob(hash: string): Promise<Buffer | null>;
  /** omp's log (pi-utils `logger`), where the release's stores warn. */
  logger: { warn(message: string, fields?: Record<string, unknown>): void };
  /** One line the running omp mode shows its user as a warning. */
  warnUser(message: string): void;
  /** omp's store outage: an error whose code omp's session manager counts as one (`ERR_SESSION_STORE_UNAVAILABLE`). */
  storeUnavailable(message: string, cause?: unknown): Error;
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

/** The hashes a BLOBS_GONE or BLOB_PROOF_REQUIRED refusal names, or none when it names anything else. */
function refusedHashes(error: FrontDoorError): string[] | undefined {
  const { hashes } = error.detail;
  return Array.isArray(hashes) && hashes.every(isBlobHash) ? hashes : undefined;
}

/** Answers of a front door whose store, or whose way to it, is down for now. */
const OUTAGE_STATUSES = new Set([502, 503, 504]);

class FrontDoorBackend {
  readonly scopeReads = "range" as const;
  readonly leases: Leases;
  readonly blobs: FrontDoorBlobTier;
  readonly #client: FrontDoorClient;

  constructor(
    readonly host: Host,
    lease: LeaseTimings
  ) {
    this.#client = new FrontDoorClient(host.env.OMP_SESSION_FRONT_DOOR_URL ?? "", host.env);
    this.leases = new Leases(
      host,
      {
        call: (op, body, signal) => this.#request(op, body, signal),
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
    this.blobs = new FrontDoorBlobTier({
      call: (op, body) => this.#request(op, body),
      localBlob: (hash) => host.localBlob(hash),
      logger: host.logger,
      warnUser: (message) => host.warnUser(message),
      addReferences: (path, hashes) =>
        this.#write("blob-reference", { path, hashes }, [path], { path }, new Set(hashes)),
    });
  }

  async init(): Promise<void> {}

  /**
   * One call. A front door that cannot be reached, or that answers its store is down, is omp's
   * store outage, as the SQL store's connection errors are: omp then keeps a session's entries
   * until a later write lands, rather than losing them.
   */
  async #request<T>(op: string, body: object, signal?: AbortSignal): Promise<T> {
    try {
      return await this.#client.json<T>(op, body, signal);
    } catch (error) {
      const down =
        error instanceof FrontDoorTransportError ||
        (error instanceof FrontDoorError &&
          (OUTAGE_STATUSES.has(error.status) || error.code === "STORE_UNAVAILABLE"));
      if (down)
        throw this.host.storeUnavailable(
          `the session store is unavailable: ${error.message}`,
          error
        );
      throw error;
    }
  }

  async #call<T>(op: string, body: object, refusal: Refusal = {}): Promise<T> {
    try {
      return await this.#request<T>(op, body);
    } catch (error) {
      if (!(error instanceof FrontDoorError)) throw error;
      const tooLarge = fileTooLarge(error, refusal.path);
      if (tooLarge) throw tooLarge;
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

  /**
   * A write of `paths`, fenced as the release fences it (behind each claim, under each path's
   * lease), after the blobs it names land. It requires the named blobs this store landed or queued;
   * when the front door finds one of them gone it lands it again from this machine and writes once
   * more requiring none, and when it asks proof of holding a blob it uploads those this store or
   * this machine holds and writes once more naming the rest unproven, as section 3c of the
   * front door's contract has it.
   */
  async #write(
    op: string,
    body: object,
    paths: readonly string[],
    refusal: Refusal,
    named: ReadonlySet<string> = new Set()
  ): Promise<void> {
    await this.blobs.land(named);
    const fences = this.leases.fencesOf(paths);
    await this.leases.awaitClaims(fences);
    const known = [...named].filter((hash) => this.blobs.knows(hash));
    let requireBlobs = known.length > 0 ? known : undefined;
    let allowUnproven: string[] | undefined;
    for (let relanded = false, proved = false; ; ) {
      const sent = { ...body, fence: this.leases.fenceBody(fences), requireBlobs, allowUnproven };
      try {
        await this.#call(op, sent, { ...refusal, fences });
        return;
      } catch (error) {
        const hashes = error instanceof FrontDoorError ? refusedHashes(error) : undefined;
        if (!(error instanceof FrontDoorError) || error.status !== 409 || !hashes) throw error;
        if (error.code === "BLOBS_GONE" && !relanded) {
          relanded = true;
          const relanding = await this.blobs.reland(hashes);
          const gone = hashes.filter((hash) => !relanding.includes(hash));
          if (gone.length > 0) {
            this.host.logger.warn(
              "Session images this transcript names are gone from the session store and from this machine",
              { path: refusal.path ?? paths[0], hashes: gone }
            );
          }
          await this.blobs.land(relanding);
          requireBlobs = undefined;
        } else if (error.code === "BLOB_PROOF_REQUIRED" && !proved) {
          proved = true;
          const unproven = await this.blobs.prove(hashes);
          allowUnproven = unproven;
          // A required blob neither this store nor this machine can prove is written past, as the
          // release writes past a blob that is gone; the store keeps no reference to it.
          const still = requireBlobs?.filter((hash) => !unproven.includes(hash));
          requireBlobs = still?.length ? still : undefined;
        } else {
          throw error;
        }
      }
    }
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
    await this.#write(
      "write",
      { path, content, mtimeMs, title, expectedSize },
      [path],
      { path },
      namedBlobHashes(content)
    );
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
    const named = new Set<string>();
    for (const line of lines) for (const hash of namedBlobHashes(line)) named.add(hash);
    await this.#write("append", { path, lines, mtimeMs, expectedSize }, [path], { path }, named);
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
 * The members of omp's host this module uses that `host` lacks, by name. Each is read through the
 * `Host` type, so a member renamed there fails to compile here; the names are only for the message.
 */
function missingHostMembers(host: Partial<Host>): string[] {
  const functions: Record<string, unknown> = {
    IndexedSessionStorage: host.IndexedSessionStorage,
    SessionWriteConflictError: host.SessionWriteConflictError,
    SessionLeaseLostError: host.SessionLeaseLostError,
    enoent: host.enoent,
    eexist: host.eexist,
    sessionLeaseId: host.sessionLeaseId,
    sessionHeaderIdInPrefix: host.sessionHeaderIdInPrefix,
    localBlob: host.localBlob,
    warnUser: host.warnUser,
    storeUnavailable: host.storeUnavailable,
    "logger.warn": host.logger?.warn,
    "postmortem.register": host.postmortem?.register,
  };
  const missing = Object.entries(functions)
    .filter(([, member]) => typeof member !== "function")
    .map(([name]) => name);
  if (typeof host.env !== "object" || host.env === null) missing.unshift("env");
  return missing;
}

/**
 * omp's storage module: an IndexedSessionStorage over the front door, which claims the sessions it
 * writes and keeps their blobs as the release's SQL store does. `options.lease` sets the lease
 * timings, as the SQL store's own option does; omp passes none.
 */
export default async function createStorage(host: Host, options: { lease?: LeaseTimings } = {}) {
  // Checked before anything runs, so an omp whose loading hands over less fails at start, naming
  // what it lacks, rather than with a TypeError at the first outage.
  const missing = missingHostMembers(host);
  if (missing.length > 0) {
    throw new Error(
      `omp's session storage host lacks ${missing.join(", ")}, which the session front door's storage uses; run an omp whose module loading hands ${missing.length === 1 ? "it" : "them"} over`
    );
  }
  const backend = new FrontDoorBackend(host, options.lease ?? LEASE_TIMINGS);
  const { leases, blobs } = backend;
  class FrontDoorSessionStorage extends host.IndexedSessionStorage {
    readonly blobTier = blobs;

    /**
     * The indexed storage's drain, then the blob writes queued so far, then the claim releases in
     * flight, so a closed session's lease is gone. A blob that still cannot land stays queued, and
     * the drain does not reject for it.
     */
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
