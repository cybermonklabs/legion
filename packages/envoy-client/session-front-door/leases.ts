import { randomBytes } from "node:crypto";
import { open, rename, rm } from "node:fs/promises";
import { hostname } from "node:os";
import { type Environment, FrontDoorConfigError, FrontDoorError, type LeaseAnswer } from "./client";

export const HOLDER_FILE = "OMP_SESSION_HOLDER_FILE";

export function holderFile(env: Environment): string {
  const file = env[HOLDER_FILE];
  if (!file) throw new FrontDoorConfigError(`Set ${HOLDER_FILE}.`);
  return file;
}

export function newHolder(): string {
  return randomBytes(16).toString("hex");
}

export async function publishHolder(file: string, holder: string): Promise<void> {
  const temporary = `${file}.${holder}.new`;
  const opened = await open(temporary, "wx", 0o600);
  try {
    try {
      await opened.chmod(0o600);
      await opened.writeFile(`${holder}\n`);
    } finally {
      await opened.close();
    }
    await rename(temporary, file);
  } catch (error) {
    await rm(temporary, { force: true });
    throw error;
  }
}

/** The release's lease timings: 30 s expiry and 10 s heartbeat (`SESSION_LEASE_EXPIRY_MS`, `SESSION_LEASE_HEARTBEAT_MS`). */
export interface LeaseTimings {
  readonly expiryMs: number;
  readonly heartbeatMs: number;
}

export const LEASE_TIMINGS: LeaseTimings = { expiryMs: 30_000, heartbeatMs: 10_000 };

/** How long a release waits for the store to delete its lease: the release's 2 s bound and its 250 ms grace. */
const RELEASE_BOUND_MS = 2250;
/** How often a claim waiting for another holder's lease reads that lease again. */
const WAIT_POLL_MS = 1000;
/** How often a write waiting for its claim's heartbeat to be confirmed again looks. */
const LAPSE_POLL_MS = 50;
/** Bytes of a session's head a claim reads to check that the path still holds that session. */
export const HEADER_PREFIX_BYTES = 64 * 1024;

export interface ClaimHolder {
  host: string;
  pid: number;
}

export interface ClaimOptions {
  writer?: boolean;
  handover?: boolean;
  onLost?: () => void;
}

export interface AcquireOptions extends ClaimOptions {
  waitMs?: number;
  onWait?: (holder: ClaimHolder) => void;
}

interface CleanupOptions {
  exitOnly: boolean;
  afterOthers: boolean;
  deadlineMs: number;
}

/** What omp's seam hands a storage module for its claims. */
export interface LeaseHost {
  SessionLeaseLostError: new (path: string, sessionId: string) => Error;
  sessionLeaseId(file: string): string | undefined;
  sessionHeaderIdInPrefix(prefix: string): string | undefined;
  postmortem: {
    register(id: string, callback: () => Promise<void>, options: CleanupOptions): () => void;
  };
}

/** The front door, as the leases reach it. */
export interface LeaseCalls {
  /** One signed operation; a refusal throws {@link FrontDoorError}, and `signal` ends the call. */
  call<T>(op: string, body: object, signal?: AbortSignal): Promise<T>;
  /** The first {@link HEADER_PREFIX_BYTES} of `path` as text, "" when no row is there. */
  head(path: string): Promise<string>;
}

/** One claim of a session by this store; see the release's `LeaseClaim`. */
interface Claim {
  readonly sessionId: string;
  /** The paths written under the claim, each with the number of claims made at it. */
  readonly paths: Map<string, number>;
  /** The session id each claimed path's header must name: its own transcript's, which a subagent's differs from the lease's. */
  readonly headers: Map<string, string>;
  refs: number;
  state: "pending" | "held" | "lost";
  foreign: boolean;
  attempt: Promise<boolean> | undefined;
  /** Heartbeat round current when the claim answered: only a later round can find the lease gone. */
  heldRound: number;
  /** `performance.now()` until which the last answered heartbeat proves the claim; past it the claim is lapsed, not lost. */
  validUntil: number;
  /** The release of this session's previous claim, in flight when this one was made. */
  readonly after: Promise<void> | undefined;
  readonly listeners: Set<() => void>;
}

/** One lease a write is fenced under: this store's claim on the session, or none. */
export interface Fence {
  readonly claim: Claim | undefined;
  readonly sessionId: string;
  readonly file: string;
}

type Settle = (paths: readonly string[]) => Promise<void>;

/** `work`'s outcome, or `"timeout"` once `ms` passed without one; `work` runs on. The timer keeps no process alive. */
function withinBound(work: Promise<unknown>, ms: number): Promise<"done" | "timeout"> {
  const { promise, resolve, reject } = Promise.withResolvers<"done" | "timeout">();
  const timer = setTimeout(() => resolve("timeout"), ms);
  timer.unref();
  work.then(
    () => {
      clearTimeout(timer);
      resolve("done");
    },
    (error: unknown) => {
      clearTimeout(timer);
      reject(error);
    }
  );
  return promise;
}

export class Leases {
  /** This store's lease holder token: 128 random bits, made once per store, never the host or the pid. */
  readonly holder = newHolder();
  #holderPublished: Promise<void> | undefined;
  /** The sessions this store claimed, by lease id. */
  readonly #leases = new Map<string, Claim>();
  /** The claim each claimed path is written under. */
  readonly #leasedPaths = new Map<string, Claim>();
  /** Claim releases in flight, by lease id; a new claim of the id waits for its release. */
  readonly #releases = new Map<string, Promise<void>>();
  #cancelExitRelease: (() => void) | undefined;
  #exitSettle: Settle | undefined;
  #pathUnclaimed: ((file: string) => void) | undefined;
  #heartbeat: ReturnType<typeof setInterval> | undefined;
  #heartbeatRound = 0;
  #beating = false;

  constructor(
    readonly host: LeaseHost,
    readonly calls: LeaseCalls,
    readonly timings: LeaseTimings,
    readonly holderPath: string
  ) {
    if (!(timings.heartbeatMs > 0 && timings.expiryMs > timings.heartbeatMs)) {
      throw new Error(
        `lease.expiryMs must exceed lease.heartbeatMs, which must be positive (got ${JSON.stringify(timings)})`
      );
    }
  }

  /** Register a claim of `sessionId` at `file` and start its claim unless this store already claimed the session. */
  claim(sessionId: string, file: string, onLost: (() => void) | undefined): Claim {
    const leaseId = this.host.sessionLeaseId(file) ?? sessionId;
    let claim = this.#leases.get(leaseId);
    if (!claim) {
      claim = {
        sessionId: leaseId,
        paths: new Map(),
        headers: new Map(),
        refs: 0,
        state: "pending",
        foreign: false,
        attempt: undefined,
        heldRound: 0,
        validUntil: Number.POSITIVE_INFINITY,
        after: this.#releases.get(leaseId),
        listeners: new Set(),
      };
      this.#leases.set(leaseId, claim);
      this.#startHeartbeat();
      this.#armExitRelease();
      // The first write under the claim runs it again and reports its failure.
      void this.#ensureClaimed(claim).catch(() => {});
    }
    claim.paths.set(file, (claim.paths.get(file) ?? 0) + 1);
    claim.headers.set(file, sessionId);
    this.#leasedPaths.set(file, claim);
    claim.refs++;
    if (onLost) {
      claim.listeners.add(onLost);
      if (claim.state === "lost") queueMicrotask(onLost);
    }
    return claim;
  }

  /**
   * Claim `sessionId` at `file` and wait for the answer: the claim when it is held, `null` when
   * `file` holds another session or another holder has the session. With `waitMs`, a holder's lease
   * is read again every second until it is gone or expired, `onWait` hearing the holder once. A
   * claim the store could not answer counts as held: the first write under it claims again.
   */
  async acquire(
    sessionId: string,
    file: string,
    options: AcquireOptions,
    settle: Settle
  ): Promise<Claim | null> {
    const deadline = performance.now() + (options.waitMs ?? 0);
    let waiting = false;
    for (;;) {
      const claim = this.claim(sessionId, file, options.onLost);
      try {
        if (await this.#ensureClaimed(claim)) return claim;
      } catch {
        return claim;
      }
      // Refused: drop this registration; a claim another caller of this store still shares stays lost.
      const shared = claim.refs > 1;
      this.release(claim, file, options.onLost, settle);
      await this.#releases.get(claim.sessionId);
      if (shared || claim.foreign || options.waitMs === undefined) return null;
      let lease: LeaseAnswer;
      try {
        lease = await this.calls.call<LeaseAnswer>("lease", this.#query(claim.sessionId));
      } catch {
        return null;
      }
      const remaining = deadline - performance.now();
      if (remaining <= 0) return null;
      if (!lease.held) continue;
      if (!waiting) {
        waiting = true;
        options.onWait?.({ host: lease.host, pid: lease.pid });
      }
      await Bun.sleep(Math.min(WAIT_POLL_MS, remaining));
    }
  }

  /**
   * Drop one reference to `claim`, made at `file`. The last reference waits until `settle` reports
   * this store's queued writes under the claim settled, then gives the lease back, unless a new
   * claim revived it meanwhile. The callback itself never waits.
   */
  release(claim: Claim, file: string, onLost: (() => void) | undefined, settle: Settle): void {
    if (onLost) claim.listeners.delete(onLost);
    const count = (claim.paths.get(file) ?? 1) - 1;
    if (count > 0) claim.paths.set(file, count);
    else {
      claim.paths.delete(file);
      claim.headers.delete(file);
    }
    if (--claim.refs > 0) {
      if (count <= 0 && this.#leasedPaths.get(file) === claim) {
        this.#leasedPaths.delete(file);
        this.#pathUnclaimed?.(file);
      }
      return;
    }
    const { sessionId } = claim;
    const previous = this.#releases.get(sessionId) ?? Promise.resolve();
    const released = previous
      .then(async () => {
        // The claim's paths stay fenced while their queued writes settle.
        await settle([...new Set([file, ...claim.paths.keys()])]);
        if (claim.refs > 0 || this.#leases.get(sessionId) !== claim) return;
        this.#leases.delete(sessionId);
        for (const [leased, owner] of this.#leasedPaths) {
          if (owner !== claim) continue;
          this.#leasedPaths.delete(leased);
          this.#pathUnclaimed?.(leased);
        }
        this.#stopHeartbeatIfIdle();
        const held = await (claim.attempt ?? Promise.resolve(false)).catch(() => false);
        if (!held || claim.state === "lost") return;
        // Ended at the bound, request and all, rather than left running: a delete the front door
        // made after this store claimed the session again would take the new lease, which names the
        // same holder. The next claim of the session waits for this one (`after`).
        await this.calls.call(
          "release",
          { sessionId, holder: this.holder },
          AbortSignal.timeout(RELEASE_BOUND_MS)
        );
      })
      // A lease whose release failed expires once its heartbeat stops, as the release's does.
      .catch(() => {});
    this.#releases.set(sessionId, released);
    void released.finally(() => {
      if (this.#releases.get(sessionId) === released) this.#releases.delete(sessionId);
      if (this.#leases.size === 0 && this.#releases.size === 0) {
        this.#cancelExitRelease?.();
        this.#cancelExitRelease = undefined;
      }
    });
  }

  /** Whether a claim of this store still holds `file`. */
  claimsPath(file: string): boolean {
    return this.#leasedPaths.has(file);
  }

  /** Notify the indexed view when the last claim on a path ends. */
  onPathUnclaimed(notify: (file: string) => void): void {
    this.#pathUnclaimed = notify;
  }

  /** How the store waits for its queued writes under a claim, for the exit release. */
  bindExitSettle(settle: Settle): void {
    this.#exitSettle = settle;
  }

  /** Release every claim this store still holds, however many references its holders keep. */
  async releaseHeld(): Promise<void> {
    const settle = this.#exitSettle ?? (async () => {});
    for (const claim of this.#leases.values()) {
      // A claim whose last reference is gone is releasing already.
      if (claim.refs <= 0) continue;
      const [file] = claim.paths.keys();
      if (file === undefined) continue;
      claim.listeners.clear();
      claim.refs = 1;
      this.release(claim, file, undefined, settle);
    }
    await this.releasesSettled();
  }

  /** Resolve once every claim release in flight has finished. */
  async releasesSettled(): Promise<void> {
    while (this.#releases.size > 0) await Promise.allSettled(this.#releases.values());
  }

  /** {@link releaseHeld} within the release's bound, for a caller about to end the process. */
  async releaseHeldWithinBound(): Promise<void> {
    await withinBound(this.releaseHeld(), RELEASE_BOUND_MS);
  }

  /** Whether this store's claim on the lease `leaseId` is lost to another holder. */
  claimLost(leaseId: string): boolean {
    return this.#leases.get(leaseId)?.state === "lost";
  }

  /** The process that holds `sessionId`'s lease now, as its row names it. */
  async claimHolder(sessionId: string): Promise<ClaimHolder | undefined> {
    try {
      const lease = await this.calls.call<LeaseAnswer>("lease", this.#query(sessionId));
      return lease.held ? { host: lease.host, pid: lease.pid } : undefined;
    } catch {
      return undefined;
    }
  }

  /**
   * The lease each of `files` is written under, once each: this store's claim on the path, else
   * the session the path belongs to by its name, which this store may hold no claim on.
   */
  fencesOf(files: readonly string[]): Fence[] {
    const fences: Fence[] = [];
    for (const file of files) {
      const claim = this.#leasedPaths.get(file);
      const sessionId = claim?.sessionId ?? this.host.sessionLeaseId(file);
      if (sessionId === undefined || fences.some((fence) => fence.sessionId === sessionId))
        continue;
      fences.push({ claim: claim ?? this.#leases.get(sessionId), sessionId, file });
    }
    return fences;
  }

  credentials(fences: readonly Fence[]): { sessionId?: string; holder: string } {
    return { sessionId: fences[0]?.sessionId, holder: this.holder };
  }

  #query(sessionId: string) {
    return { sessionId, holder: this.holder, clientTimeMs: Date.now() };
  }

  /**
   * Before a write: wait for each claim's answer, refusing a claim another holder has; then, while a
   * claim is lapsed, wait for the next answered heartbeat, at most one expiry. Past it the write
   * goes, and the lease row the front door checks decides.
   */
  async awaitClaims(fences: readonly Fence[]): Promise<void> {
    for (const { claim, file } of fences) {
      if (!claim) continue;
      if (!(await this.#ensureClaimed(claim))) {
        throw new this.host.SessionLeaseLostError(file, claim.sessionId);
      }
      const until = performance.now() + this.timings.expiryMs;
      while (
        claim.state === "held" &&
        performance.now() > claim.validUntil &&
        performance.now() < until
      ) {
        await Bun.sleep(LAPSE_POLL_MS);
      }
      if (claim.state === "lost") throw new this.host.SessionLeaseLostError(file, claim.sessionId);
    }
  }

  /** The front door's `LEASE_LOST` refusal of a write fenced by `fences`: the refused claim, if held here, is lost. */
  refusal(fences: readonly Fence[], error: FrontDoorError, path: string): Error {
    const sessionId =
      typeof error.detail.sessionId === "string" ? error.detail.sessionId : fences[0]?.sessionId;
    if (!sessionId) return error;
    const fence = fences.find((candidate) => candidate.sessionId === sessionId);
    if (fence?.claim) this.#markLost(fence.claim);
    return new this.host.SessionLeaseLostError(fence?.file ?? path, sessionId);
  }

  /** After a move: the claim that holds `src` now covers `dst`. */
  moveLease(src: string, dst: string): void {
    const claim = this.#leasedPaths.get(src);
    if (!claim) return;
    this.#leasedPaths.delete(src);
    this.#pathUnclaimed?.(src);
    const count = claim.paths.get(src);
    if (count === undefined) return;
    const header = claim.headers.get(src);
    claim.paths.delete(src);
    claim.headers.delete(src);
    claim.paths.set(dst, (claim.paths.get(dst) ?? 0) + count);
    if (header !== undefined) claim.headers.set(dst, header);
    this.#leasedPaths.set(dst, claim);
  }

  /** Whether `claim` holds its session, running its claim first when it has not answered. */
  #ensureClaimed(claim: Claim): Promise<boolean> {
    if (claim.state !== "pending") return Promise.resolve(claim.state === "held");
    claim.attempt ??= this.#runClaim(claim).then(
      (held) => {
        if (claim.state === "pending") {
          claim.heldRound = this.#heartbeatRound;
          if (held) claim.state = "held";
          else this.#markLost(claim);
        }
        return claim.state === "held";
      },
      (error: unknown) => {
        claim.attempt = undefined;
        throw error;
      }
    );
    return claim.attempt;
  }

  /**
   * `false` when one of the claim's paths holds another session (marked `foreign`), or the session
   * is another principal's; else take the lease, or find another holder has it live.
   */
  async #runClaim(claim: Claim): Promise<boolean> {
    await claim.after;
    for (const file of claim.paths.keys()) {
      let head: string;
      try {
        head = await this.calls.head(file);
      } catch (error) {
        if (!(error instanceof FrontDoorError) || error.code !== "PATH_FORBIDDEN") throw error;
        claim.foreign = true;
        return false;
      }
      const id = this.host.sessionHeaderIdInPrefix(head);
      if (id !== undefined && id !== (claim.headers.get(file) ?? claim.sessionId)) {
        claim.foreign = true;
        return false;
      }
    }
    this.#holderPublished ??= publishHolder(this.holderPath, this.holder).catch(
      (error: unknown) => {
        this.#holderPublished = undefined;
        throw error;
      }
    );
    await this.#holderPublished;
    const sentAt = performance.now();
    try {
      await this.calls.call("claim", {
        ...this.#query(claim.sessionId),
        host: hostname(),
        pid: process.pid,
      });
    } catch (error) {
      if (!(error instanceof FrontDoorError)) throw error;
      if (error.status === 409 && error.code === "LEASE_HELD") return false;
      if (error.status === 403 && error.code === "SESSION_FORBIDDEN") {
        claim.foreign = true;
        return false;
      }
      throw error;
    }
    claim.validUntil = sentAt + this.timings.expiryMs - this.timings.heartbeatMs;
    return true;
  }

  /** Mark `claim` lost, once, and tell every caller under it. */
  #markLost(claim: Claim): void {
    if (claim.state === "lost") return;
    claim.state = "lost";
    for (const listener of claim.listeners) queueMicrotask(listener);
  }

  #startHeartbeat(): void {
    if (this.#heartbeat) return;
    this.#heartbeat = setInterval(() => void this.#beat(), this.timings.heartbeatMs);
    this.#heartbeat.unref();
  }

  #stopHeartbeatIfIdle(): void {
    if (this.#leases.size > 0 || !this.#heartbeat) return;
    clearInterval(this.#heartbeat);
    this.#heartbeat = undefined;
  }

  /**
   * Refresh the lease of every claim this store holds. A heartbeat the front door answers
   * `LEASE_LOST` marks its claim lost; one that fails otherwise leaves the claim as it is until
   * another answer proves it held or lost.
   */
  async #beat(): Promise<void> {
    if (this.#beating) return;
    const live = [...this.#leases.values()].filter((claim) => claim.state === "held");
    if (live.length === 0) return;
    this.#beating = true;
    const round = ++this.#heartbeatRound;
    const sentAt = performance.now();
    try {
      const answers = await Promise.all(
        live.map((claim) =>
          // A beat unanswered within its interval fails as any other, so the next one is sent.
          this.calls
            .call(
              "heartbeat",
              this.#query(claim.sessionId),
              AbortSignal.timeout(this.timings.heartbeatMs)
            )
            .then(
              () => "held" as const,
              (error: unknown) =>
                error instanceof FrontDoorError &&
                error.status === 409 &&
                error.code === "LEASE_LOST"
                  ? ("lost" as const)
                  : ("unknown" as const)
            )
        )
      );
      const validUntil = sentAt + this.timings.expiryMs - this.timings.heartbeatMs;
      for (const [index, claim] of live.entries()) {
        if (claim.state !== "held" || claim.heldRound >= round) continue;
        if (answers[index] === "held") claim.validUntil = Math.max(claim.validUntil, validUntil);
        else if (answers[index] === "lost") this.#markLost(claim);
      }
    } finally {
      this.#beating = false;
    }
  }

  /** Register, once while this store holds a lease, the release an exit runs after every other cleanup. */
  #armExitRelease(): void {
    if (this.#cancelExitRelease) return;
    this.#cancelExitRelease = this.host.postmortem.register(
      "front-door-session-leases",
      () => this.releaseHeld(),
      { exitOnly: true, afterOthers: true, deadlineMs: RELEASE_BOUND_MS }
    );
  }
}

/** The storage the claims are set on: omp's IndexedSessionStorage. */
export interface ClaimingStorage {
  confirmWrites(path: string): Promise<void>;
  _evictReleasedPath(path: string): void;
}

/** omp's optional SessionStorage claim methods, as the release's SqlSessionStorage sets them. */
export interface SessionClaims {
  claimSession(sessionId: string, file: string, options?: ClaimOptions): (() => void) | null;
  acquireSessionClaim(
    sessionId: string,
    file: string,
    options?: AcquireOptions
  ): Promise<(() => void) | null>;
  sessionClaimLost(sessionId: string): boolean;
  sessionClaimHolder(sessionId: string): Promise<ClaimHolder | undefined>;
  retargetWriterClaim(sessionId: string, file: string): void;
  releaseHeldClaims(): Promise<void>;
}

/**
 * The writer slot of each session the store writes, by the transcript's own session id: one journal
 * has one writer per store. A claim without `writer` takes no slot and shares the lease.
 */
type WriterSlots = Map<string, { count: number; path: string }>;

/** Take `sessionId`'s writer slot at `file`, returning its give-back; `null` while another writer of this store holds it. */
function takeWriterSlot(
  writers: WriterSlots,
  sessionId: string,
  file: string,
  options: ClaimOptions | undefined
): (() => void) | null {
  if (options?.writer !== true) return () => {};
  const held = writers.get(sessionId);
  if (held && held.count > 0 && !(options.handover === true && held.path === file)) return null;
  const slot = held ?? { count: 0, path: file };
  slot.count++;
  slot.path = file;
  writers.set(sessionId, slot);
  let freed = false;
  return () => {
    if (freed) return;
    freed = true;
    if (--slot.count === 0 && writers.get(sessionId) === slot) writers.delete(sessionId);
  };
}

/** The claim methods of `storage`, over `leases`. */
export function sessionClaims(storage: ClaimingStorage, leases: Leases): SessionClaims {
  leases.onPathUnclaimed((file) => storage._evictReleasedPath(file));
  // The last release of a claim waits for this store's queued writes under it.
  const settle: Settle = async (paths) => {
    await Promise.all(paths.map((file) => storage.confirmWrites(file).catch(() => undefined)));
  };
  leases.bindExitSettle(settle);
  const writers: WriterSlots = new Map();
  const releaser = (claim: Claim, file: string, free: () => void, onLost?: () => void) => {
    let released = false;
    return () => {
      if (released) return;
      released = true;
      leases.release(claim, file, onLost, settle);
      free();
    };
  };
  return {
    claimSession(sessionId, file, options) {
      const free = takeWriterSlot(writers, sessionId, file, options);
      if (!free) return null;
      return releaser(leases.claim(sessionId, file, options?.onLost), file, free, options?.onLost);
    },
    async acquireSessionClaim(sessionId, file, options) {
      const free = takeWriterSlot(writers, sessionId, file, options);
      if (!free) return null;
      const claim = await leases
        .acquire(sessionId, file, options ?? {}, settle)
        .catch((error: unknown) => {
          free();
          throw error;
        });
      if (!claim) {
        free();
        return null;
      }
      return releaser(claim, file, free, options?.onLost);
    },
    sessionClaimLost: (sessionId) => leases.claimLost(sessionId),
    sessionClaimHolder: (sessionId) => leases.claimHolder(sessionId),
    retargetWriterClaim(sessionId, file) {
      const slot = writers.get(sessionId);
      if (slot && slot.count > 0) slot.path = file;
    },
    releaseHeldClaims: () => leases.releaseHeldWithinBound(),
  };
}
