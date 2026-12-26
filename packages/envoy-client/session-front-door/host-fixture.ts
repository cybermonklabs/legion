import path from "node:path";

type Title = { title?: string; source?: "auto" | "user"; updatedAt: string };
type Entry = { path: string; size: number; mtimeMs: number };
type Window = { start: number; maxBytes: number | undefined };
type FullRead = { text: string; title: Title | undefined; mtimeMs?: number };
type WindowRead = { bytes: Uint8Array; size: number; title: Title | undefined };
type Scope = { dirs: readonly string[]; paths: readonly string[] };

/** The backend boundary omp's IndexedSessionStorage calls, as the provider must implement it. */
export interface Backend {
  readonly scopeReads?: "range" | "scan";
  init(): Promise<void>;
  loadIndex(scope?: Scope): Promise<Iterable<Entry>>;
  readFull(path: string): Promise<FullRead | null>;
  readSlices(
    path: string,
    prefixBytes: number,
    suffixBytes: number,
    keepBom?: boolean
  ): Promise<[string, string, Title | undefined]>;
  readFrom?(
    path: string,
    offset: number,
    maxBytes: number | undefined,
    titled: Window
  ): Promise<WindowRead | null>;
  readRange?(path: string, start: number, bytes: number): Promise<Uint8Array | null>;
  writeFull(
    path: string,
    content: string,
    mtimeMs: number,
    title?: Title,
    expectedSize?: number | null
  ): Promise<void>;
  append(path: string, line: string, mtimeMs: number, expectedSize?: number): Promise<void>;
  appendBatch?(
    path: string,
    lines: readonly string[],
    mtimeMs: number,
    expectedSize?: number
  ): Promise<void>;
  updateSessionTitle(path: string, title: Title, mtimeMs: number): Promise<void>;
  truncate(path: string, mtimeMs: number): Promise<void>;
  remove(paths: string[], dir?: string): Promise<void>;
  move(src: string, dst: string, mtimeMs: number, noReplace?: boolean): Promise<void>;
  findPathsById?(id: string): Promise<Entry[] | undefined>;
  claimsPath?(path: string): boolean;
}

type ClaimHolder = { host: string; pid: number };
type ClaimOptions = { writer?: boolean; handover?: boolean; onLost?: () => void };
type AcquireOptions = ClaimOptions & { waitMs?: number; onWait?: (holder: ClaimHolder) => void };

/** omp's SessionBlobTier, as a session manager reaches it through `storage.blobTier`. */
export interface BlobTier {
  store(hash: string, data: Buffer, mimeType: string | undefined): void;
  sizes(hashes: readonly string[]): Promise<Map<string, number>>;
  readToFile(hash: string, destination: string): Promise<number>;
  read(
    hashes: readonly string[],
    visit: (hash: string, data: Buffer) => Promise<void>
  ): Promise<void>;
  repair(
    hashes: readonly string[],
    local: (hash: string) => Promise<Buffer | null>
  ): Promise<number>;
  reference(sessionPath: string, hashes: readonly string[]): Promise<void>;
  sweep(referenced: ReadonlySet<string>, beforeMs: number, apply: boolean): Promise<unknown>;
  referencesComplete?(): Promise<boolean>;
  markReferencesComplete?(): Promise<void>;
  backfillReferences?(sessionPath: string, hashes: readonly string[]): Promise<void>;
  referenced?(hashes: readonly string[]): Promise<Set<string>>;
}

/**
 * omp's IndexedSessionStorage, reduced to delegation: each operation goes to the backend, so a test
 * sees exactly what the provider's backend does. The claim methods are the provider's to set.
 */
export class FakeIndexedSessionStorage {
  initialized = false;
  readonly evicted: string[] = [];
  readonly confirmed: string[] = [];
  declare claimSession?: (
    sessionId: string,
    sessionPath: string,
    options?: ClaimOptions
  ) => (() => void) | null;
  declare acquireSessionClaim?: (
    sessionId: string,
    sessionPath: string,
    options?: AcquireOptions
  ) => Promise<(() => void) | null>;
  declare sessionClaimLost?: (sessionId: string) => boolean;
  declare sessionClaimHolder?: (sessionId: string) => Promise<ClaimHolder | undefined>;
  declare retargetWriterClaim?: (sessionId: string, sessionPath: string) => void;
  declare releaseHeldClaims?: () => Promise<void>;
  declare readonly blobTier?: BlobTier;

  constructor(readonly backend: Backend) {}
  async initialize() {
    await this.backend.init();
    if (this.backend.scopeReads === undefined) await this.backend.loadIndex();
    this.initialized = true;
  }
  /** While set, each confirmation waits for it, as one waits for writes still queued at its path. */
  writesQueued: Promise<void> | undefined;
  async confirmWrites(path: string) {
    this.confirmed.push(path);
    await this.writesQueued;
  }
  /** Nothing is queued in the fake itself; the provider adds what its storage waits for. */
  async drain(_path?: string) {}
  _evictReleasedPath(path: string) {
    this.evicted.push(path);
  }
  writeFull(
    path: string,
    content: string,
    mtimeMs: number,
    title?: Title,
    expectedSize?: number | null
  ) {
    return this.backend.writeFull(path, content, mtimeMs, title, expectedSize);
  }
  readFull(path: string) {
    return this.backend.readFull(path);
  }
  loadIndex(scope?: Scope) {
    return this.backend.loadIndex(scope);
  }
  readSlices(path: string, prefix: number, suffix: number, keepBom?: boolean) {
    return this.backend.readSlices(path, prefix, suffix, keepBom);
  }
  readFrom(path: string, offset: number, maxBytes: number | undefined, titled: Window) {
    if (!this.backend.readFrom) throw new Error("backend has no readFrom");
    return this.backend.readFrom(path, offset, maxBytes, titled);
  }
  readRange(path: string, start: number, bytes: number) {
    if (!this.backend.readRange) throw new Error("backend has no readRange");
    return this.backend.readRange(path, start, bytes);
  }
  append(path: string, line: string, mtimeMs: number, expectedSize?: number) {
    return this.backend.append(path, line, mtimeMs, expectedSize);
  }
  appendBatch(path: string, lines: readonly string[], mtimeMs: number, expectedSize?: number) {
    if (!this.backend.appendBatch) throw new Error("backend has no appendBatch");
    return this.backend.appendBatch(path, lines, mtimeMs, expectedSize);
  }
  updateSessionTitle(path: string, title: Title, mtimeMs: number) {
    return this.backend.updateSessionTitle(path, title, mtimeMs);
  }
  truncate(path: string, mtimeMs: number) {
    return this.backend.truncate(path, mtimeMs);
  }
  remove(paths: string[], dir?: string) {
    return this.backend.remove(paths, dir);
  }
  move(src: string, dst: string, mtimeMs: number, noReplace?: boolean) {
    return this.backend.move(src, dst, mtimeMs, noReplace);
  }
  findPathsById(id: string) {
    if (!this.backend.findPathsById) throw new Error("backend has no id lookup");
    return this.backend.findPathsById(id);
  }
}

export class SessionWriteConflictError extends Error {
  constructor(
    readonly path: string,
    readonly expectedSize: number | null,
    readonly actualSize: number | null
  ) {
    super(`write conflict: ${path}`);
  }
}

export class SessionLeaseLostError extends Error {
  constructor(
    readonly path: string,
    readonly sessionId: string
  ) {
    super(`lease lost: ${sessionId} at ${path}`);
  }
}

export function enoent(path: string) {
  return Object.assign(new Error(`missing: ${path}`), { code: "ENOENT", path, fromHost: true });
}

export function eexist(path: string) {
  return Object.assign(new Error(`exists: ${path}`), { code: "EEXIST", path, fromHost: true });
}

const SESSION_STEM = /^\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-\d{3}Z_([^./\\]+)(\.[^/\\]*)?$/;

/** omp's sessionLeaseId: the id of the outermost path part that is a session file's stem. */
export function sessionLeaseId(file: string): string | undefined {
  for (const part of path.resolve(file).split(path.sep)) {
    const id = SESSION_STEM.exec(part)?.[1];
    if (id) return id;
  }
  return undefined;
}

/** omp's sessionHeaderIdInPrefix, for content that carries no title slot. */
export function sessionHeaderIdInPrefix(prefix: string): string | undefined {
  const end = prefix.indexOf("\n");
  if (end === -1) return undefined;
  try {
    const entry = JSON.parse(prefix.slice(0, end));
    return entry?.type === "session" && typeof entry.id === "string" ? entry.id : undefined;
  } catch {
    return undefined;
  }
}

type Cleanup = () => void | Promise<void>;
type CleanupOptions = { exitOnly?: boolean; afterOthers?: boolean; deadlineMs?: number };
export type Registration = {
  id: string;
  callback: Cleanup;
  options: CleanupOptions;
  cancelled: boolean;
};

/** omp's postmortem registry, recording each registration so a test can run its callback as exit would. */
export interface FakePostmortem {
  readonly registrations: Registration[];
  register(id: string, callback: Cleanup, options?: CleanupOptions): () => void;
}

export function fakePostmortem(): FakePostmortem {
  const registrations: Registration[] = [];
  return {
    registrations,
    register(id, callback, options = {}) {
      const registration: Registration = { id, callback, options, cancelled: false };
      registrations.push(registration);
      return () => {
        registration.cancelled = true;
      };
    },
  };
}

/** The host omp's seam hands a storage module, built from these stand-ins. */
export interface TestHost {
  env: Record<string, string>;
  IndexedSessionStorage: typeof FakeIndexedSessionStorage;
  SessionWriteConflictError: typeof SessionWriteConflictError;
  SessionLeaseLostError: typeof SessionLeaseLostError;
  enoent: typeof enoent;
  eexist: typeof eexist;
  sessionLeaseId: typeof sessionLeaseId;
  sessionHeaderIdInPrefix: typeof sessionHeaderIdInPrefix;
  postmortem: FakePostmortem;
  localBlob(hash: string): Promise<Buffer | null>;
  /** omp's store outage: an error whose code omp's session manager counts as one. */
  storeUnavailable(message: string, cause?: unknown): Error;
  logger: { warn(message: string, fields?: Record<string, unknown>): void };
  warnUser(message: string): void;
  /** What the provider wrote to omp's log, and the lines it showed the session's user, in order. */
  readonly logged: { message: string; fields?: Record<string, unknown> }[];
  readonly warned: string[];
}

/** `localBlobs` stands for the machine's blob store, which omp's `localBlob` reads. */
export function testHost(
  env: Record<string, string>,
  postmortem = fakePostmortem(),
  localBlobs: ReadonlyMap<string, Buffer> = new Map()
): TestHost {
  const logged: TestHost["logged"] = [];
  const warned: string[] = [];
  return {
    env,
    IndexedSessionStorage: FakeIndexedSessionStorage,
    SessionWriteConflictError,
    SessionLeaseLostError,
    enoent,
    eexist,
    sessionLeaseId,
    sessionHeaderIdInPrefix,
    postmortem,
    localBlob: async (hash) => localBlobs.get(hash) ?? null,
    storeUnavailable: (message, cause) =>
      Object.assign(new Error(message, { cause }), { code: "ERR_SESSION_STORE_UNAVAILABLE" }),
    logger: { warn: (message, fields) => logged.push({ message, fields }) },
    warnUser: (message) => warned.push(message),
    logged,
    warned,
  };
}

type Provider = (
  host: TestHost,
  options?: { lease?: { expiryMs: number; heartbeatMs: number }; ca?: string }
) => Promise<FakeIndexedSessionStorage>;

/** The provider's default export, from source or from the packed bundle the packed test names. */
export async function loadProvider(): Promise<Provider> {
  // Chosen at run time so the same suite exercises the source and the packed bundle omp loads.
  const module = await import(process.env.LEGION_TEST_SESSION_PROVIDER ?? "./provider");
  return module.default as Provider;
}
