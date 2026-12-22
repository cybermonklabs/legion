import { afterEach, describe, expect, test } from "bun:test";
import { roleSubject } from "@legion/contracts";
import {
  type FrameGap,
  gapDigest,
  gapRangeDigest,
  JSON_SEQUENCE_MAX,
  msgIdPublicationId,
  publicationDigest,
  ROLE_SERVICE_FRAME_MAX_BYTES,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect as natsConnect } from "@nats-io/transport-node";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { gapKey, type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import {
  grantedRoleClaim,
  type RoleReadPage,
  type RoleReadStandIn,
  type RoleReadStandInOptions,
  roleReadStandIn,
} from "../../test/native/role-read-stand-in";
import {
  type RoleStandIn,
  roleStandIn,
  type StoredRoleItem,
} from "../../test/native/role-stand-in";
import {
  clusterHooks,
  copyEnvelope,
  PRESENCE,
  PROJECT,
  readPosition,
  requestsAnswered,
  START_MS,
  sessionOptions,
  sessionUser,
  storeCopy,
} from "../../test/native/session-harness";
import { type StallProxy, startStallProxy } from "../../test/stall-proxy";
import { nativePeriods } from "../native/clock";
import type { LiveBufferBound, RolePageBound } from "../native/frame-acceptance";
import type { HandleOutcome, NativeHost, RoleGapKind } from "../native/host";
import { randomId128 } from "../native/ids";
import type { RoleDropReason, RoleEpochPair } from "../native/roles";
import { type NativeSession, startNativeSession } from "../native/session";

// The role-retention families use real NATS for the declared ordered read, its catch-up frames,
// lease reads and receipts. The durable host records keep handled copies apart from gap
// identities. Labels such as 10 and 30 name stored copies, not literal stream sequences.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-roles-host");

const ONE = sessionUser("sess-roles-one");
const TWO = {
  expired: sessionUser("sess-roles-two-expired"),
  lost: sessionUser("sess-roles-two-lost"),
  retention: sessionUser("sess-roles-two-retention"),
} as const satisfies Record<RoleGapKind, NativeSessionUser>;
const THREE = sessionUser("sess-roles-three");
const THREE_AT_FORTY = sessionUser("sess-roles-three-at-forty");
const FOUR = sessionUser("sess-roles-four");
const FIVE = sessionUser("sess-roles-five");
/** The session that takes case 5's role from FIVE; it never connects. */
const FIVE_OTHER = sessionUser("sess-roles-five-other");
const SIX = {
  frame: sessionUser("sess-roles-six-frame"),
  read: sessionUser("sess-roles-six-read"),
} as const;
const SEVEN = sessionUser("sess-roles-seven");
const EIGHT = sessionUser("sess-roles-eight");
const EIGHT_RECONNECT = sessionUser("sess-roles-eight-reconnect");
const EIGHT_READ = sessionUser("sess-roles-eight-read");
const NINE = sessionUser("sess-roles-nine");
const NINE_ABOVE = sessionUser("sess-roles-nine-above");
const CLAIMS = sessionUser("sess-roles-claims");
/** The sessions of case 10's runs: pages within the frame bound, within the byte bound, live
 *  frames past the reserve, and the start's refusal of a buffer too small. */
const TEN = {
  frame: sessionUser("sess-roles-ten-frame"),
  byte: sessionUser("sess-roles-ten-byte"),
  reserve: sessionUser("sess-roles-ten-reserve"),
  start: sessionUser("sess-roles-ten-start"),
} as const;
/** The session of case 11, whose role read follows a full live buffer. */
const ELEVEN = sessionUser("sess-roles-eleven");
/** The session of case 12, whose role frames frame acceptance's full buffer discards while it
 *  holds no stream identity. */
const TWELVE = sessionUser("sess-roles-twelve");
/** A mailbox no session reads, whose copies only move the stream's sequence. */
const FILLER = sessionUser("sess-roles-filler");

/** The epoch pair every case's lease starts at. */
const PAIR: RoleEpochPair = { holder_generation: 1n, holder_epoch: 1n };
/** The `Retry-After` the stand-in answers a retried receipt with. */
const RETRY_MS = 2_000;

/** One item a host was handed and its answer: a copy by its digest, a gap by its record key and
 *  the kind it was reported under. */
interface Handed {
  readonly item: "copy" | "gap";
  readonly key: string;
  readonly kind?: string;
  readonly answer: HandleOutcome;
}

/** A host that logs each item it is handed, with its answer, beside the stand-in's durable
 *  record, and the digest of each copy as its call starts. */
function recording(host: HostStandIn): {
  readonly host: NativeHost;
  readonly log: Handed[];
  readonly started: string[];
} {
  const log: Handed[] = [];
  const started: string[] = [];
  return {
    log,
    started,
    host: {
      handle: async (copy) => {
        started.push(copy.publicationDigest);
        const answer = await host.handle(copy);
        log.push({ item: "copy", key: copy.publicationDigest, answer });
        return answer;
      },
      reportGap: async (gap) => {
        const answer = await host.reportGap(gap);
        log.push({ item: "gap", key: gapKey(gap), kind: gap.kind, answer });
        return answer;
      },
      follows: () => host.follows(),
      waitsForNewerReader: (copy) => host.waitsForNewerReader(copy),
      withheldCopies: (session, ctx, count) => host.withheldCopies(session, ctx, count),
      refusedCopies: (session, ctx, marker) => host.refusedCopies(session, ctx, marker),
    },
  };
}

/** A role copy the stand-in stored, and its publication digest. */
interface RoleCopyStored extends StoredRoleItem {
  readonly digest: string;
}

/** Each receipt the stand-in received, as a row compares them. */
function receiptLog(standIn: RoleStandIn) {
  return standIn.receipts.map((receipt) => ({
    seq: receipt.request?.receipt_seq,
    epoch: receipt.request?.holder_epoch,
    fate: receipt.fate,
    outcome: receipt.answer?.outcome,
    ...(receipt.answer?.outcome === "success" ? { position: receipt.answer.position } : {}),
  }));
}

describe.skipIf(!nativeClusterEnabled)("the native session's role retention cases", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [
      ONE,
      ...Object.values(TWO),
      THREE,
      THREE_AT_FORTY,
      FOUR,
      FIVE,
      ...Object.values(SIX),
      SEVEN,
      EIGHT,
      EIGHT_RECONNECT,
      EIGHT_READ,
      NINE,
      NINE_ABOVE,
      CLAIMS,
      ...Object.values(TEN),
      ELEVEN,
      TWELVE,
    ],
  });
  const periods = nativePeriods();
  const sessions: NativeSession[] = [];
  const standIns: RoleStandIn[] = [];
  const readStandIns: RoleReadStandIn[] = [];
  const proxies: StallProxy[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  let roles: NatsConnection;

  async function closeCase(): Promise<void> {
    await Promise.all(sessions.splice(0).map((session) => session.close()));
    await Promise.all(readStandIns.splice(0).map((standIn) => standIn.close()));
    await Promise.all(standIns.splice(0).map((standIn) => standIn.close()));
    await Promise.all(proxies.splice(0).map((proxy) => proxy.close()));
  }

  clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup") });
      roles = await store("roles");
    },
    async close() {
      await closeCase().catch(() => {});
      await catchup?.close().catch(() => {});
    },
  });

  afterEach(closeCase);

  /** A role stand-in for `role`, its lease held by `user`'s context at PAIR. */
  async function standInFor(user: NativeSessionUser, role: string): Promise<RoleStandIn> {
    const standIn = await roleStandIn({
      connection: roles,
      project: PROJECT,
      role,
      lease: {
        kind: "held",
        sid: user.sid,
        ctx: user.ctx,
        generation: PAIR.holder_generation,
        epoch: PAIR.holder_epoch,
      },
    });
    standIns.push(standIn);
    return standIn;
  }

  /** Stores a role copy labelled `label` on `standIn`'s mailbox, under `publicationId`: a fresh
   *  one unless given, as a restore stores an earlier copy again under its own. Its envelope's
   *  summary is padded to `summaryBytes` when given. */
  async function roleCopy(
    standIn: RoleStandIn,
    label: string,
    publicationId: string = randomId128(),
    summaryBytes = 0
  ): Promise<RoleCopyStored> {
    const originSubject = roleSubject(PROJECT, standIn.role);
    const envelope = JSON.parse(new TextDecoder().decode(copyEnvelope(originSubject, label)));
    const stored = await standIn.storeCopy({
      originSubject,
      sender: "sender-session",
      publicationId,
      originProject: PROJECT,
      envelope: new TextEncoder().encode(
        JSON.stringify({ ...envelope, payload_summary: label.padEnd(summaryBytes, ".") })
      ),
    });
    const digest = publicationDigest(
      "sender-session",
      msgIdPublicationId(publicationId),
      originSubject
    );
    return { ...stored, digest };
  }

  /** Starts a holder on the declared role wire, optionally through a reconnecting proxy, with
   *  the harness's live buffer and role page unless `bounds` gives others, and the role-read
   *  stand-in running `beforeAnswer` before each answer and holding back `withhold`'s evidence
   *  when given. */
  async function begin(
    user: NativeSessionUser,
    standIn: RoleStandIn,
    options: {
      readonly reconnects?: boolean;
      readonly initialRole?: boolean;
      readonly bounds?: { readonly liveBuffer: LiveBufferBound; readonly rolePage: RolePageBound };
      readonly beforeAnswer?: RoleReadStandInOptions["beforeAnswer"];
      readonly withhold?: RoleReadStandInOptions["withhold"];
    } = {}
  ) {
    const reads = await roleReadStandIn({
      connection: roles,
      standIns: [standIn],
      ...(options.beforeAnswer === undefined ? {} : { beforeAnswer: options.beforeAnswer }),
      ...(options.withhold === undefined ? {} : { withhold: options.withhold }),
    });
    readStandIns.push(reads);
    const clock = drivenClock(START_MS);
    const record = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const shown = recording(record);
    let proxy: StallProxy | undefined;
    let servers: readonly string[] | undefined;
    if (options.reconnects === true) {
      const [first, second] = cluster.urls as [string, string];
      proxy = await startStallProxy(first.replace(/^nats:\/\//, ""));
      proxies.push(proxy);
      servers = [proxy.url, second];
    }
    const session = await startNativeSession({
      ...sessionOptions({
        cluster,
        user,
        clock,
        host: shown.host,
        periods,
        ...(servers === undefined ? {} : { servers }),
      }),
      ...options.bounds,
      ...(options.initialRole === true
        ? {
            roles: [
              {
                role: standIn.role,
                claim: grantedRoleClaim(standIn, user.sid, PRESENCE.clientInstanceId ?? ""),
              },
            ],
          }
        : {}),
    });
    sessions.push(session);
    await until("the context's first read", () => catchup.requestsOf("catchup", user).length > 0);
    /** Cuts the session's connection through the proxy, so it reconnects to server 1. */
    const cut = async () => {
      if (proxy === undefined) throw new Error("the session dialed no proxy");
      await proxy.close();
    };
    return { clock, record, log: shown.log, started: shown.started, session, cut, reads };
  }

  function hold(session: NativeSession, standIn: RoleStandIn, pair: RoleEpochPair = PAIR): void {
    session.holdRole(
      standIn.role,
      JSON.stringify(
        grantedRoleClaim(standIn, session.session, PRESENCE.clientInstanceId ?? "", pair)
      )
    );
  }

  function queued(session: NativeSession, standIn: RoleStandIn, seq: bigint): boolean {
    return session.roleReceiptQueue(PROJECT, standIn.role)?.queued.includes(seq) === true;
  }

  /**
   * A gate the role-read stand-in runs before each answer, bound to a session once it started.
   * It runs `before`, then waits until the session took every message the stand-in's connection
   * published so far, the page's frames among them: a message with no header block published
   * after them comes back as one more `not_a_frame` drop. It then records the page, the copies
   * the host was handed by then and the role adapter's drops.
   */
  function answerGate(before?: (page: RoleReadPage, index: number) => Promise<void>) {
    const seen: {
      readonly page: RoleReadPage;
      readonly handed: readonly string[];
      readonly drops: Readonly<Record<RoleDropReason, number>>;
    }[] = [];
    let bound: { readonly session: NativeSession; readonly started: readonly string[] } | undefined;
    return {
      seen,
      bind(session: NativeSession, started: readonly string[]): void {
        bound = { session, started };
      },
      async beforeAnswer(page: RoleReadPage): Promise<void> {
        if (bound === undefined) throw new Error("the gate holds no session");
        const { session, started } = bound;
        await before?.(page, seen.length);
        const dropped = session.counters().frames.not_a_frame;
        roles.publish(sessionLiveSubject(page.sid, page.ctx), new Uint8Array());
        await until(
          "the session took the page's frames",
          () => session.counters().frames.not_a_frame > dropped
        );
        seen.push({ page, handed: [...started], drops: session.counters().roles });
      },
    };
  }

  /**
   * The pass of cases 1, 2, 6 and 7: the host showed one gap for 20, of `firstKind`, before copy
   * 30, and every later report of 20 answered already-applied; no handled-message record names a
   * copy but 15, 30 and 40 where the case stored them, and no receipt names 20 or the marker 25.
   */
  async function expectOneGapFor20(
    run: { readonly log: readonly Handed[]; readonly record: HostStandIn },
    standIn: RoleStandIn,
    user: NativeSessionUser,
    copies: {
      readonly c15?: RoleCopyStored;
      readonly c20: StoredRoleItem;
      readonly c30: RoleCopyStored;
      readonly c40?: RoleCopyStored;
    },
    firstKind: RoleGapKind,
    unreceipted: readonly bigint[] = []
  ): Promise<void> {
    // The host showed one gap within the stream incarnation, the one for 20.
    expect(
      run.log.filter((handed) => handed.item === "gap" && handed.answer === "applied")
    ).toHaveLength(1);
    const key = gapDigest(standIn.mailbox, await cluster.mailboxStreamId(), copies.c20.sequence);
    const reports = run.log.filter((handed) => handed.item === "gap" && handed.key === key);
    expect(reports[0]).toEqual({ item: "gap", key, kind: firstKind, answer: "applied" });
    expect(reports.slice(1).map((report) => report.answer)).toEqual(
      reports.slice(1).map(() => "already-applied")
    );
    const copy30 = run.log.findIndex(
      (handed) => handed.item === "copy" && handed.key === copies.c30.digest
    );
    expect(run.log.indexOf(reports[0] as Handed)).toBeLessThan(copy30);
    const handled = [copies.c15, copies.c30, copies.c40].flatMap((copy) =>
      copy === undefined ? [] : [copy.digest]
    );
    expect(Object.keys(run.record.record().sessions[user.sid]?.copies ?? {}).sort()).toEqual(
      handled.sort()
    );
    expect(Object.keys(run.record.record().sessions[user.sid]?.gaps ?? {})).toEqual([key]);
    const named = standIn.receipts.map((receipt) => receipt.request?.receipt_seq);
    for (const seq of [copies.c20.sequence, ...unreceipted]) expect(named).not.toContain(seq);
  }

  /** The receipts of cases 1 and 2: 30 answered retry, the same receipt again committed, then 40
   *  committed, and no receipt of 40 before 30 completed. */
  function expectRetriedThenCommitted(
    standIn: RoleStandIn,
    c30: StoredRoleItem,
    c40: StoredRoleItem
  ): void {
    expect(receiptLog(standIn)).toEqual([
      { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "retry" },
      { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c30.sequence },
      { seq: c40.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c40.sequence },
    ]);
    expect(standIn.receipts[1]?.body).toBe(standIn.receipts[0]?.body);
  }

  /** Answers receipt 30 retry, sends live frame 40 while it waits, then lets the retry interval
   *  pass so 30 and 40 commit. */
  async function retryThenForty(
    run: { readonly clock: DrivenClock; readonly session: NativeSession },
    standIn: RoleStandIn
  ): Promise<RoleCopyStored> {
    const { clock, session } = run;
    await until("receipt 30's retry", () => session.counters().receipts.retried === 1);
    const c40 = await roleCopy(standIn, "40");
    await standIn.sendFrame(c40.sequence);
    await until("receipt 40 queued behind 30", () => queued(session, standIn, c40.sequence));
    expect(standIn.receipts).toHaveLength(1);
    clock.advance(RETRY_MS);
    await until("receipts 30 and 40 completed", () => session.counters().receipts.completed === 2);
    return c40;
  }

  test("canonical initial and refreshed claims bind the process and an empty project set reads no mailbox", async () => {
    const standIn = await standInFor(CLAIMS, "claims");
    const c10 = await roleCopy(standIn, "10");
    const c20 = await roleCopy(standIn, "20");
    const c30 = await roleCopy(standIn, "30");
    standIn.setPosition(c10.sequence);
    const run = await begin(CLAIMS, standIn, { initialRole: true });
    const claim = grantedRoleClaim(standIn, CLAIMS.sid, PRESENCE.clientInstanceId ?? "");
    for (const holder of [
      { session: "another-session", client_instance_id: PRESENCE.clientInstanceId },
      { session: CLAIMS.sid, client_instance_id: "another-process" },
    ]) {
      expect(() =>
        run.session.holdRole(standIn.role, JSON.stringify({ ...claim, holder }))
      ).toThrow(TypeError);
    }
    expect(() => run.session.holdRole(standIn.role, new Uint8Array([0xff]))).toThrow(TypeError);
    expect(() =>
      run.session.holdRole(standIn.role, JSON.stringify({ error: "refused" }))
    ).toThrow();
    await standIn.sendFrame(c20.sequence);
    await until(
      "the initial claim's receipt",
      () => run.session.counters().receipts.completed === 1
    );
    run.session.holdRole(standIn.role, JSON.stringify({ ...claim, projects: {} }));
    expect(run.session.roleReceiptQueue(PROJECT, standIn.role)).toBeUndefined();
    const dropped = run.session.counters().frames.unreadable_mailbox;
    await standIn.sendFrame(c30.sequence);
    await until(
      "the empty claim refuses the mailbox",
      () => run.session.counters().frames.unreadable_mailbox > dropped
    );
    expect(run.log.filter((handed) => handed.item === "copy").map((handed) => handed.key)).toEqual([
      c20.digest,
    ]);
    hold(run.session, standIn);
    await standIn.sendFrame(c30.sequence);
    await until(
      "the refreshed claim's receipt",
      () => run.session.counters().receipts.completed === 2
    );
    expect(run.log.filter((handed) => handed.item === "copy").map((handed) => handed.key)).toEqual([
      c20.digest,
      c30.digest,
    ]);
  });

  test("(1) copy 30, whose predecessor 20 expired, waits while role catch-up answers an expired gap for 20; the gap reaches the host before 30, and receipt 30 is sent again after its retry, before receipt 40", async () => {
    const standIn = await standInFor(ONE, "case-one");
    const c10 = await roleCopy(standIn, "10");
    const c20 = await roleCopy(standIn, "20");
    const c30 = await roleCopy(standIn, "30");
    await standIn.expire(c20.sequence, "expired");
    standIn.setPosition(c10.sequence);
    const run = await begin(ONE, standIn);
    standIn.retryNext(RETRY_MS);
    hold(run.session, standIn);
    await standIn.sendFrame(c30.sequence);
    const c40 = await retryThenForty(run, standIn);
    expect(standIn.catchupReads.map((read) => read.after)).toEqual([c10.sequence]);
    await expectOneGapFor20(run, standIn, ONE, { c20, c30, c40 }, "expired");
    expectRetriedThenCommitted(standIn, c30, c40);
  });

  for (const kind of ["expired", "lost", "retention"] as const) {
    test(`(2) 20's gap sent live as ${kind} ahead of 30 reaches the host once, before 30${kind === "expired" ? ", and role catch-up's later retention gap for the same 20 answers already-applied" : ""}; receipt 30 is sent again after its retry, before receipt 40`, async () => {
      const user = TWO[kind];
      const standIn = await standInFor(user, `case-two-${kind}`);
      const c10 = await roleCopy(standIn, "10");
      const c20 = await roleCopy(standIn, "20");
      // In the expired run a stored retention marker for the same 20 stands between 20 and 30,
      // so 30 waits on it and role catch-up reports it.
      const marker =
        kind === "expired"
          ? await standIn.storeGapMarker({ kind: "retention", covered: c20.sequence })
          : undefined;
      const c30 = await roleCopy(standIn, "30");
      await standIn.expire(c20.sequence, kind);
      standIn.setPosition(c10.sequence);
      const run = await begin(user, standIn);
      standIn.retryNext(RETRY_MS);
      hold(run.session, standIn);
      await standIn.sendGapFrame({
        sequence: c20.sequence,
        predecessor: c10.sequence,
        marker: kind === "lost" ? { kind } : { kind, covered: c20.sequence },
      });
      await standIn.sendFrame(c30.sequence);
      const c40 = await retryThenForty(run, standIn);
      await expectOneGapFor20(
        run,
        standIn,
        user,
        { c20, c30, c40 },
        kind,
        marker === undefined ? [] : [marker.sequence]
      );
      if (marker === undefined) {
        expect(standIn.catchupReads).toEqual([]);
      } else {
        // Role catch-up reported the same 20 again, as retention, and the host's record answered.
        expect(standIn.catchupReads.map((read) => read.after)).toEqual([c20.sequence]);
        const key = gapDigest(standIn.mailbox, await cluster.mailboxStreamId(), c20.sequence);
        expect(
          run.log
            .filter((handed) => handed.item === "gap" && handed.key === key)
            .map((handed) => `${handed.kind} ${handed.answer}`)
        ).toEqual(["expired applied", "retention already-applied"]);
      }
      expectRetriedThenCommitted(standIn, c30, c40);
    });
  }

  for (const atForty of [false, true]) {
    test(`(3${atForty ? ", position 40" : ""}) receipt 30 committed with its answer dropped on a live connection: the timeout reads the lease, the same receipt is sent again, and the same-pair duplicate success${atForty ? " at position 40" : ""} completes it with no lease write; receipt 40 then completes${atForty ? " through duplicate success too" : ""}`, async () => {
      const user = atForty ? THREE_AT_FORTY : THREE;
      const standIn = await standInFor(user, atForty ? "case-three-at-forty" : "case-three");
      const c10 = await roleCopy(standIn, "10");
      const c30 = await roleCopy(standIn, "30");
      const c40 = await roleCopy(standIn, "40");
      standIn.setPosition(c10.sequence);
      const { clock, log, session } = await begin(user, standIn);
      standIn.commitAndDropNext();
      hold(session, standIn);
      await standIn.sendFrame(c30.sequence);
      await until("receipt 30 committed, its answer dropped", () => standIn.receipts.length === 1);
      await standIn.sendFrame(c40.sequence);
      await until("receipt 40 queued behind 30", () => queued(session, standIn, c40.sequence));
      expect(session.roleReceiptQueue(PROJECT, standIn.role)).toEqual({
        pair: PAIR,
        pending: c30.sequence,
        queued: [c40.sequence],
        ended: false,
      });
      if (atForty) standIn.setPosition(c40.sequence);
      expect(standIn.leaseReads).toHaveLength(0);
      expect(standIn.leaseWrites).toBe(1);
      // Only the receipt's own timeout, on the connection that stays up, starts the recovery.
      clock.advance(periods.requestTimeoutMs);
      await until(
        "receipts 30 and 40 completed",
        () => session.counters().receipts.completed === 2
      );
      expect(standIn.leaseReads).toHaveLength(1);
      expect(receiptLog(standIn)).toEqual([
        {
          seq: c30.sequence,
          epoch: 1n,
          fate: "dropped",
          outcome: "success",
          position: c30.sequence,
        },
        {
          seq: c30.sequence,
          epoch: 1n,
          fate: "sent",
          outcome: "success",
          position: atForty ? c40.sequence : c30.sequence,
        },
        { seq: c40.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c40.sequence },
      ]);
      expect(standIn.receipts[1]?.body).toBe(standIn.receipts[0]?.body);
      // The resent 30 wrote nothing; 40 wrote once, or not at all when the position was 40.
      expect(standIn.leaseWrites).toBe(atForty ? 1 : 2);
      expect(log.map((handed) => `${handed.item} ${handed.answer}`)).toEqual([
        "copy applied",
        "copy applied",
      ]);
    });
  }

  test("(4) the connection drops while receipt 30 is pending: after the reconnect the lease read names the same holder and pair, the same receipt is sent again and completes, and receipt 40 then commits", async () => {
    const standIn = await standInFor(FOUR, "case-four");
    const c10 = await roleCopy(standIn, "10");
    const c30 = await roleCopy(standIn, "30");
    const c40 = await roleCopy(standIn, "40");
    standIn.setPosition(c10.sequence);
    const { session, cut } = await begin(FOUR, standIn, { reconnects: true });
    standIn.holdNext();
    hold(session, standIn);
    await standIn.sendFrame(c30.sequence);
    await until("receipt 30 held", () => standIn.receipts.length === 1);
    await standIn.sendFrame(c40.sequence);
    await until("receipt 40 queued behind 30", () => queued(session, standIn, c40.sequence));
    expect(standIn.leaseReads).toHaveLength(0);
    const tails = catchup.requestsOf("tail", FOUR).length;
    await cut();
    await until(
      "the reconnect's tail check",
      () => catchup.requestsOf("tail", FOUR).length > tails
    );
    await until("receipts 30 and 40 completed", () => session.counters().receipts.completed === 2);
    expect(standIn.leaseReads.length).toBeGreaterThanOrEqual(1);
    expect(receiptLog(standIn)).toEqual([
      { seq: c30.sequence, epoch: 1n, fate: "held", outcome: undefined },
      { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c30.sequence },
      { seq: c40.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c40.sequence },
    ]);
    expect(standIn.receipts[1]?.body).toBe(standIn.receipts[0]?.body);
  });

  test("(5) a refusal for the old pair ends receipt 30 and its queue with nothing marked handled; at the newer pair the replayed copies answer already-applied, the old pair's late success changes nothing, and only the newer pair's own answer to 30 releases 40", async () => {
    const standIn = await standInFor(FIVE, "case-five");
    const c20 = await roleCopy(standIn, "20");
    const c30 = await roleCopy(standIn, "30");
    const c40 = await roleCopy(standIn, "40");
    standIn.setPosition(c20.sequence);
    const { clock, log, session } = await begin(FIVE, standIn);
    const inboxDrops = () => session.counters().inbox.no_pending_request;
    // The old pair's first receipt of 30 stays unanswered, so an answer can still reach it late;
    // its timeout reads the lease, which names this session at the old pair, and the stand-in
    // refuses the receipt sent again: another session took the role.
    standIn.holdNext();
    standIn.refuseNext("other_holder");
    hold(session, standIn);
    await standIn.sendFrame(c30.sequence);
    await standIn.sendFrame(c40.sequence);
    await until("receipt 30 held and 40 queued", () => queued(session, standIn, c40.sequence));
    expect(standIn.receipts).toHaveLength(1);
    clock.advance(periods.requestTimeoutMs);
    await until("receipt 30 and its queue ended", () => session.counters().receipts.ended === 2);
    standIn.setLease({
      kind: "held",
      sid: FIVE_OTHER.sid,
      ctx: FIVE_OTHER.ctx,
      generation: 1n,
      epoch: 2n,
    });
    expect(standIn.leaseReads).toHaveLength(1);
    expect(session.roleReceiptQueue(PROJECT, standIn.role)).toEqual({
      pair: PAIR,
      queued: [],
      ended: true,
    });
    expect(standIn.position).toBe(c20.sequence);
    expect(standIn.leaseWrites).toBe(0);
    const handledBefore = log.length;
    // This session claims the role again at a newer pair, whose committed position is still 20.
    const newer: RoleEpochPair = { holder_generation: 1n, holder_epoch: 3n };
    standIn.setLease({ kind: "held", sid: FIVE.sid, ctx: FIVE.ctx, generation: 1n, epoch: 3n });
    hold(session, standIn, newer);
    standIn.holdNext();
    await standIn.sendFrame(c30.sequence);
    await standIn.sendFrame(c40.sequence);
    await until("the newer pair's receipt 30 held and 40 queued", () =>
      queued(session, standIn, c40.sequence)
    );
    expect(standIn.receipts).toHaveLength(3);
    const old = standIn.receipts[0];
    if (old === undefined) throw new Error("no receipt of the old pair");
    const drops = inboxDrops();
    standIn.answerLate(old, {
      outcome: "success",
      receipt_seq: c30.sequence,
      position: c30.sequence,
    });
    await until("the old pair's late success taken", () => inboxDrops() > drops);
    expect(session.roleReceiptQueue(PROJECT, standIn.role)).toEqual({
      pair: newer,
      pending: c30.sequence,
      queued: [c40.sequence],
      ended: false,
    });
    expect(standIn.receipts).toHaveLength(3);
    expect(standIn.position).toBe(c20.sequence);
    expect(session.counters().receipts.completed).toBe(0);
    expect(standIn.releaseHeld()).toBe(1);
    await until("receipts 30 and 40 completed", () => session.counters().receipts.completed === 2);
    expect(receiptLog(standIn)).toEqual([
      { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c30.sequence },
      { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "refused" },
      { seq: c30.sequence, epoch: 3n, fate: "sent", outcome: "success", position: c30.sequence },
      { seq: c40.sequence, epoch: 3n, fate: "sent", outcome: "success", position: c40.sequence },
    ]);
    expect(log.slice(0, handledBefore).map((handed) => `${handed.key} ${handed.answer}`)).toEqual([
      `${c30.digest} applied`,
      `${c40.digest} applied`,
    ]);
    expect(log.slice(handledBefore).map((handed) => `${handed.key} ${handed.answer}`)).toEqual([
      `${c30.digest} already-applied`,
      `${c40.digest} already-applied`,
    ]);
  });

  for (const via of ["frame", "read"] as const) {
    test(`(6) after a reconnect at an authoritative position of 20 that an expiry decision moved, which the reconnect's own receipt recovery brings, the gap for 20 still owed reaches the host ${via === "frame" ? "from a live gap frame" : "from role catch-up's answer at the requested position 20"}, and copy 30 then reaches it and commits`, async () => {
      const user = SIX[via];
      const standIn = await standInFor(user, `case-six-${via}`);
      const c10 = await roleCopy(standIn, "10");
      const c15 = await roleCopy(standIn, "15");
      const c20 = await roleCopy(standIn, "20");
      const c30 = await roleCopy(standIn, "30");
      const c40 = via === "read" ? await roleCopy(standIn, "40") : undefined;
      standIn.setPosition(c10.sequence);
      const run = await begin(user, standIn, { reconnects: true });
      standIn.commitAndDropNext();
      hold(run.session, standIn);
      await standIn.sendFrame(c15.sequence);
      await until("receipt 15 committed, its answer dropped", () => standIn.receipts.length === 1);
      // An expiry decision moves the position past 20, whose gap the host was never shown. Only
      // the reconnect tells the session: receipt 15's own timeout runs on a clock no step moves.
      await standIn.expire(c20.sequence, "expired");
      standIn.setPosition(c20.sequence);
      const tails = catchup.requestsOf("tail", user).length;
      await run.cut();
      await until(
        "the reconnect's tail check",
        () => catchup.requestsOf("tail", user).length > tails
      );
      await until(
        "receipt 15 sent again after the reconnect's lease read and completed at position 20",
        () => run.session.counters().receipts.completed === 1
      );
      expect(standIn.leaseReads.length).toBeGreaterThanOrEqual(1);
      if (c40 === undefined) {
        await standIn.sendGapFrame({
          sequence: c20.sequence,
          predecessor: c15.sequence,
          marker: { kind: "expired", covered: c20.sequence },
        });
        await standIn.sendFrame(c30.sequence);
        await until("receipt 30 completed", () => run.session.counters().receipts.completed === 2);
        expect(standIn.catchupReads).toEqual([]);
      } else {
        // The stand-in sends no live frame of 30, as one lost with the connection. Live copy 40
        // waits on 30, and the read from position 20 brings the gap for 20 at that position,
        // then 30 and 40.
        await standIn.sendFrame(c40.sequence);
        await until(
          "receipts 30 and 40 completed",
          () => run.session.counters().receipts.completed === 3
        );
        expect(standIn.catchupReads.map((read) => read.after)).toEqual([c20.sequence]);
      }
      await expectOneGapFor20(run, standIn, user, { c15, c20, c30, c40 }, "expired");
      expect(receiptLog(standIn)).toEqual([
        {
          seq: c15.sequence,
          epoch: 1n,
          fate: "dropped",
          outcome: "success",
          position: c15.sequence,
        },
        { seq: c15.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c20.sequence },
        { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c30.sequence },
        ...(c40 === undefined
          ? []
          : [
              {
                seq: c40.sequence,
                epoch: 1n,
                fate: "sent" as const,
                outcome: "success" as const,
                position: c40.sequence,
              },
            ]),
      ]);
      expect(standIn.receipts[1]?.body).toBe(standIn.receipts[0]?.body);
    });
  }

  test("(7) a gap marker 25 for copy 20 counts as passed once the host recorded it and releases copy 30 whose predecessor is 25, with no receipt of its own", async () => {
    const standIn = await standInFor(SEVEN, "case-seven");
    const c20 = await roleCopy(standIn, "20");
    const marker = await standIn.storeGapMarker({ kind: "expired", covered: c20.sequence });
    const c30 = await roleCopy(standIn, "30");
    expect(c30.predecessor).toBe(marker.sequence);
    standIn.setPosition(c20.sequence);
    const run = await begin(SEVEN, standIn);
    hold(run.session, standIn);
    await standIn.sendFrame(marker.sequence);
    await standIn.sendFrame(c30.sequence);
    await until("receipt 30 completed", () => run.session.counters().receipts.completed === 1);
    await expectOneGapFor20(run, standIn, SEVEN, { c20, c30 }, "expired", [marker.sequence]);
    expect(standIn.catchupReads).toEqual([]);
    expect(receiptLog(standIn)).toEqual([
      { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c30.sequence },
    ]);
  });

  /**
   * The pass of case 8: the host showed each descriptor in `shown` once under its range digest,
   * every replay of one answered already-applied, all before copy 40; nothing but 40 is a handled
   * record or a receipt, and only receipt 40 wrote the lease.
   */
  async function expectDescriptorsBeforeForty(
    run: { readonly log: readonly Handed[]; readonly record: HostStandIn },
    standIn: RoleStandIn,
    user: NativeSessionUser,
    descriptors: readonly (readonly [bigint, bigint])[],
    c40: RoleCopyStored
  ): Promise<void> {
    const identity = await cluster.mailboxStreamId();
    const keys = descriptors.map(([from, through]) =>
      gapRangeDigest(standIn.mailbox, identity, from, through)
    );
    expect(
      run.log
        .filter((handed) => handed.answer === "applied")
        .map((handed) => `${handed.item} ${handed.key}`)
    ).toEqual([...keys.map((key) => `gap ${key}`), `copy ${c40.digest}`]);
    expect(Object.keys(run.record.record().sessions[user.sid]?.copies ?? {})).toEqual([c40.digest]);
    expect(Object.keys(run.record.record().sessions[user.sid]?.gaps ?? {}).sort()).toEqual(
      [...keys].sort()
    );
    expect(receiptLog(standIn)).toEqual([
      { seq: c40.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c40.sequence },
    ]);
    expect(standIn.leaseWrites).toBe(1);
    // The session's own position record holds no gap of the role mailbox: its last write is its
    // registration's, or one its own mailbox's marker or watermark makes, which handles nothing.
    const own = (await readPosition(harness, user))?.position;
    expect(["registered", "accounted"]).toContain(own?.outcome ?? "no record");
    expect(own).toMatchObject({ mailbox_seq: 0, source_seq: 0 });
  }

  test("(8) decided copies 20 and 30 compacted under the descriptor (10, 30] before the claim: the descriptor reaches the host as one retention gap before copy 40, whose deleted predecessor 30 it passes, and receipt 40 commits", async () => {
    const standIn = await standInFor(EIGHT, "case-eight");
    const c10 = await roleCopy(standIn, "10");
    // A descriptor's frame stands at its interval's first sequence, so only the descriptor's
    // interval, not the frame's own sequence, passes predecessor 30.
    const c20 = await roleCopy(standIn, "20");
    const c30 = await roleCopy(standIn, "30");
    const c40 = await roleCopy(standIn, "40");
    expect(c40.predecessor).toBe(c30.sequence);
    standIn.setPosition(c10.sequence);
    await standIn.compact(c10.sequence, c30.sequence);
    const run = await begin(EIGHT, standIn);
    hold(run.session, standIn);
    await standIn.sendGapFrame({
      sequence: c20.sequence,
      predecessor: c10.sequence,
      marker: { kind: "retention", from: c10.sequence, through: c30.sequence },
    });
    await standIn.sendFrame(c40.sequence);
    await until("receipt 40 completed", () => run.session.counters().receipts.completed === 1);
    await expectDescriptorsBeforeForty(run, standIn, EIGHT, [[c10.sequence, c30.sequence]], c40);
  });

  test("(8, reconnect) a descriptor replayed after a reconnect answers already-applied, and the wider descriptor (10, 35], a new identity, reaches the host as a second gap before copy 40, which commits", async () => {
    const standIn = await standInFor(EIGHT_RECONNECT, "case-eight-reconnect");
    const c10 = await roleCopy(standIn, "10");
    const c20 = await roleCopy(standIn, "20");
    const c30 = await roleCopy(standIn, "30");
    const c35 = await roleCopy(standIn, "35");
    const c40 = await roleCopy(standIn, "40");
    expect(c40.predecessor).toBe(c35.sequence);
    standIn.setPosition(c10.sequence);
    await standIn.compact(c10.sequence, c30.sequence);
    const run = await begin(EIGHT_RECONNECT, standIn, { reconnects: true });
    hold(run.session, standIn);
    const narrow = {
      sequence: c20.sequence,
      predecessor: c10.sequence,
      marker: { kind: "retention", from: c10.sequence, through: c30.sequence },
    } as const;
    await standIn.sendGapFrame(narrow);
    await until("the descriptor (10, 30] shown", () => run.log.length === 1);
    const tails = catchup.requestsOf("tail", EIGHT_RECONNECT).length;
    await run.cut();
    await until(
      "the reconnect's tail check",
      () => catchup.requestsOf("tail", EIGHT_RECONNECT).length > tails
    );
    await standIn.sendGapFrame(narrow);
    await until("the replayed descriptor answered", () => run.log.length === 2);
    expect(run.log[1]?.answer).toBe("already-applied");
    await standIn.compact(c10.sequence, c35.sequence);
    await standIn.sendGapFrame({
      sequence: c20.sequence,
      predecessor: c10.sequence,
      marker: { kind: "retention", from: c10.sequence, through: c35.sequence },
    });
    await standIn.sendFrame(c40.sequence);
    await until("receipt 40 completed", () => run.session.counters().receipts.completed === 1);
    // (10, 30], its replay, the wider (10, 35] under its own identity, then copy 40.
    expect(run.log.map((handed) => `${handed.item} ${handed.answer}`)).toEqual([
      "gap applied",
      "gap already-applied",
      "gap applied",
      "copy applied",
    ]);
    await expectDescriptorsBeforeForty(
      run,
      standIn,
      EIGHT_RECONNECT,
      [
        [c10.sequence, c30.sequence],
        [c10.sequence, c35.sequence],
      ],
      c40
    );
  });

  test("(8, read) a role catch-up read while the descriptor (10, 30] and the wider (10, 35] are owed: the answer's two descriptors reach the host as two retention gaps before copy 40, whose deleted predecessor 35 the wider one passes, and receipt 40 commits", async () => {
    const standIn = await standInFor(EIGHT_READ, "case-eight-read");
    const c10 = await roleCopy(standIn, "10");
    await roleCopy(standIn, "20");
    const c30 = await roleCopy(standIn, "30");
    const c35 = await roleCopy(standIn, "35");
    const c40 = await roleCopy(standIn, "40");
    expect(c40.predecessor).toBe(c35.sequence);
    standIn.setPosition(c10.sequence);
    // Before the claim the stand-in compacts 20 and 30 under (10, 30], then 35 under the wider
    // (10, 35], and sends neither descriptor live.
    await standIn.compact(c10.sequence, c30.sequence);
    await standIn.compact(c10.sequence, c35.sequence);
    const run = await begin(EIGHT_READ, standIn);
    hold(run.session, standIn);
    // Live copy 40 waits on its deleted predecessor 35, so the session reads from position 10.
    await standIn.sendFrame(c40.sequence);
    await until("receipt 40 completed", () => run.session.counters().receipts.completed === 1);
    expect(standIn.catchupReads.map((read) => read.after)).toEqual([c10.sequence]);
    expect(run.log.map((handed) => `${handed.item} ${handed.answer}`)).toEqual([
      "gap applied",
      "gap applied",
      "copy applied",
    ]);
    await expectDescriptorsBeforeForty(
      run,
      standIn,
      EIGHT_READ,
      [
        [c10.sequence, c30.sequence],
        [c10.sequence, c35.sequence],
      ],
      c40
    );
  });

  /** Case 10's backlog: `count` copies on `standIn`'s mailbox, labelled from 1, each envelope's
   *  summary padded to `summaryBytes`. */
  async function backlog(
    standIn: RoleStandIn,
    count: number,
    summaryBytes = 0
  ): Promise<RoleCopyStored[]> {
    const copies: RoleCopyStored[] = [];
    for (let label = 1; label <= count; label += 1) {
      copies.push(await roleCopy(standIn, `${label}`, randomId128(), summaryBytes));
    }
    return copies;
  }

  for (const bound of ["frame", "byte"] as const) {
    test(`(10, ${bound} bound) a role backlog larger than one page is read in pages ${bound === "frame" ? "of four frames" : "within twice the largest role service frame"}: each request carries the page bounds and goes from the last_seq of the answer before it, each page reaches the host in stored order only after its answer, and the read ends at the tail`, async () => {
      const user = TEN[bound];
      const standIn = await standInFor(user, `case-ten-${bound}`);
      // Four small copies fill a page of the frame run. Three copies of about 60 KB fill a page of
      // the byte run, since a fourth would pass its byte bound.
      const bounds =
        bound === "frame"
          ? {
              liveBuffer: { frames: 12, bytes: 1 << 20 },
              rolePage: { frames: 4, bytes: 3 << 18, reserve: { frames: 8, bytes: 1 << 18 } },
            }
          : {
              liveBuffer: { frames: 120, bytes: 3 * ROLE_SERVICE_FRAME_MAX_BYTES },
              rolePage: {
                frames: 100,
                bytes: 2 * ROLE_SERVICE_FRAME_MAX_BYTES,
                reserve: { frames: 20, bytes: ROLE_SERVICE_FRAME_MAX_BYTES },
              },
            };
      const perPage = bound === "frame" ? 4 : 3;
      // The last page holds the tail and the copy before it: a lone tail would reach the host
      // from its own live frame, which waits on the page before.
      const copies =
        bound === "frame" ? await backlog(standIn, 10) : await backlog(standIn, 8, 60_000);
      const start = (copies[0] as RoleCopyStored).predecessor;
      standIn.setPosition(start);
      const gate = answerGate();
      const run = await begin(user, standIn, { bounds, beforeAnswer: gate.beforeAnswer });
      gate.bind(run.session, run.started);
      hold(run.session, standIn);
      await standIn.sendFrame((copies.at(-1) as RoleCopyStored).sequence);
      await until(
        "every copy's receipt",
        () => run.session.counters().receipts.completed === copies.length
      );
      const pages: bigint[][] = [];
      for (let at = 0; at < copies.length; at += perPage) {
        pages.push(copies.slice(at, at + perPage).map((copy) => copy.sequence));
      }
      const lasts = pages.map((page) => page.at(-1) as bigint);
      expect(run.reads.pages.map((page) => [...page.frames])).toEqual(pages);
      expect(run.reads.pages.map((page) => page.answer.last_seq)).toEqual(lasts);
      expect(run.reads.requests.map(({ request }) => request)).toEqual(
        lasts.map((_, index) => ({
          request: expect.any(String),
          project: PROJECT,
          role: standIn.role,
          position: index === 0 ? start : lasts[index - 1],
          max_frames: bounds.rolePage.frames,
          max_bytes: bounds.rolePage.bytes,
        }))
      );
      const digests = new Map(copies.map((copy) => [copy.sequence, copy.digest]));
      expect(
        gate.seen.map(({ page, handed }) =>
          page.frames.filter((seq) => handed.includes(digests.get(seq) as string))
        )
      ).toEqual(pages.map(() => []));
      expect(
        run.log.filter((handed) => handed.item === "copy").map((handed) => handed.key)
      ).toEqual(copies.map((copy) => copy.digest));
      expect(run.session.counters().roles).toMatchObject({ buffer_full: 0, reserve_full: 0 });
      for (const page of run.reads.pages) {
        expect(page.bytes).toBeLessThanOrEqual(page.request.max_bytes);
      }
    });
  }

  test("(10, reserve) live frames that arrive while a page is in flight and find the reserve full are discarded and counted, never a frame of the page: the read is not restarted, and a later page reads them", async () => {
    const standIn = await standInFor(TEN.reserve, "case-ten-reserve");
    const copies = await backlog(standIn, 8);
    const copy = (label: number) => copies[label - 1] as RoleCopyStored;
    standIn.setPosition(copy(1).predecessor);
    const bounds = {
      liveBuffer: { frames: 6, bytes: 1 << 20 },
      rolePage: { frames: 4, bytes: 3 << 18, reserve: { frames: 2, bytes: 1 << 18 } },
    };
    // While the first page is in flight, live frames 6, 7 and 8 come after 5, which started the
    // read: 6 takes the reserve's last place, and 7 and 8 find it full.
    const gate = answerGate(async (_page, index) => {
      if (index > 0) return;
      for (const label of [6, 7, 8]) await standIn.sendFrame(copy(label).sequence);
    });
    const run = await begin(TEN.reserve, standIn, { bounds, beforeAnswer: gate.beforeAnswer });
    gate.bind(run.session, run.started);
    hold(run.session, standIn);
    await standIn.sendFrame(copy(5).sequence);
    await until(
      "every copy's receipt",
      () => run.session.counters().receipts.completed === copies.length
    );
    expect(gate.seen[0]).toMatchObject({ handed: [], drops: { reserve_full: 2, buffer_full: 0 } });
    const sequences = (labels: readonly number[]) => labels.map((label) => copy(label).sequence);
    expect(run.reads.pages.map((page) => [...page.frames])).toEqual([
      sequences([1, 2, 3, 4]),
      sequences([7, 8]),
    ]);
    // The first page was asked once; the second goes on from the head that page and the live
    // frames 5 and 6 it released left.
    expect(run.reads.requests.map(({ request }) => request.position)).toEqual([
      copy(1).predecessor,
      copy(6).sequence,
    ]);
    expect(run.log.filter((handed) => handed.item === "copy").map((handed) => handed.key)).toEqual(
      copies.map((stored) => stored.digest)
    );
    expect(run.session.counters().roles).toMatchObject({ reserve_full: 2, buffer_full: 0 });
  });

  test("(10, start) a live buffer smaller than the role page and its reserve, in frames or in bytes, and a byte bound below the largest role service frame each fail the session's start before it dials; a buffer that holds both exactly starts", async () => {
    const largest = ROLE_SERVICE_FRAME_MAX_BYTES;
    const rolePage: RolePageBound = {
      frames: 100,
      bytes: 2 * largest,
      reserve: { frames: 20, bytes: largest },
    };
    const fits: LiveBufferBound = { frames: 120, bytes: 3 * largest };
    const clock = drivenClock(START_MS);
    const { host } = recording(hostStandIn({ directory: hostDirectory(), now: () => clock.now() }));
    let dials = 0;
    const start = (liveBuffer: LiveBufferBound, page: RolePageBound) =>
      startNativeSession({
        ...sessionOptions({
          cluster,
          user: TEN.start,
          clock,
          host,
          periods,
          connect: (options) => {
            dials += 1;
            return natsConnect(options);
          },
        }),
        liveBuffer,
        rolePage: page,
      });
    const refusals: readonly (readonly [LiveBufferBound, RolePageBound, string])[] = [
      [
        { ...fits, frames: 119 },
        rolePage,
        "the live buffer holds 119 frames, fewer than the 120 that a role page of 100 and its reserve of 20 need",
      ],
      [
        { ...fits, bytes: 3 * largest - 1 },
        rolePage,
        `the live buffer holds ${3 * largest - 1} bytes, fewer than the ${3 * largest} that a role page of ${2 * largest} and its reserve of ${largest} need`,
      ],
      [
        fits,
        { ...rolePage, bytes: largest - 1 },
        `the role page's byte bound ${largest - 1} is not from the largest role service frame, ${largest}, to ${JSON_SEQUENCE_MAX}`,
      ],
    ];
    for (const [liveBuffer, page, refusal] of refusals) {
      const error = await start(liveBuffer, page).catch((failure: unknown) => failure);
      expect(error).toBeInstanceOf(RangeError);
      expect((error as RangeError).message).toBe(refusal);
    }
    expect(dials).toBe(0);
    sessions.push(await start(fits, rolePage));
    expect(dials).toBe(1);
  });

  /**
   * Holds that the context's ordered role read sent `sent` requests and asks the next only once
   * the retry interval has passed: the wait is armed, and once the clock stands 1 ms short of its
   * end the wait is still armed and no request more was made. Then the clock moves the last 1 ms
   * and the next request goes out.
   */
  async function readsAgainAfterTheInterval(
    run: { readonly clock: DrivenClock; readonly reads: RoleReadStandIn },
    sent: number
  ): Promise<void> {
    const { clock, reads } = run;
    const ms = periods.unavailableRetryMs;
    await until(
      "the read's retry armed on the injected clock",
      () =>
        reads.requests.length > sent ||
        clock.pending().some((timer) => timer.ms === ms && timer.dueAt === clock.now() + ms)
    );
    expect(reads.requests).toHaveLength(sent);
    clock.advance(ms - 1);
    expect(clock.pending()).toContainEqual({ dueAt: clock.now() + 1, ms });
    expect(reads.requests).toHaveLength(sent);
    clock.advance(1);
    await until("the read asked again", () => reads.requests.length > sent);
  }

  test("(11) after a full live buffer discarded its waiting frames, each page's first frame is copy 30, past the tail 20 the read started from, and its predecessor 20's gap is held back through two answers: each next request names the released head 10, below the answer's LastSeq 30, and goes out only after the retry interval; the read goes on while the head is below 30, and the gap for 20, then 30, reach the host once, after the third answer brings the gap", async () => {
    const standIn = await standInFor(ELEVEN, "case-eleven");
    // The holder handled 9 and 10, whose frames the role service sends again after a reconnect.
    // Copy 20 is at the claim's expiry floor, so it waits for its gap evidence.
    const c9 = await roleCopy(standIn, "9");
    const c10 = await roleCopy(standIn, "10");
    const c20 = await roleCopy(standIn, "20");
    const c30 = await roleCopy(standIn, "30");
    expect(c30.predecessor).toBe(c20.sequence);
    standIn.setPosition(c10.sequence);
    // A page of one frame beside a reserve of one: the live buffer holds two frames.
    const bounds = {
      liveBuffer: { frames: 2, bytes: 1 << 20 },
      rolePage: { frames: 1, bytes: 3 << 18, reserve: { frames: 1, bytes: 1 << 18 } },
    };
    // The first page's answer waits until the read after the full buffer is asked.
    const first = Promise.withResolvers<void>();
    const gate = answerGate(async (_page, index) => {
      if (index === 0) await first.promise;
    });
    const run = await begin(ELEVEN, standIn, {
      reconnects: true,
      bounds,
      beforeAnswer: gate.beforeAnswer,
      withhold: { copy: c30.sequence, answers: 2 },
    });
    gate.bind(run.session, run.started);
    const { reads, session } = run;
    /** Waits until the session took every message the role stand-ins' connection published so
     *  far: a message with no header block comes back as one more `not_a_frame` drop. */
    const taken = async (what: string) => {
      const dropped = session.counters().frames.not_a_frame;
      roles.publish(sessionLiveSubject(ELEVEN.sid, ELEVEN.ctx), new Uint8Array());
      await until(what, () => session.counters().frames.not_a_frame > dropped);
    };
    session.holdRole(
      standIn.role,
      JSON.stringify(
        grantedRoleClaim(standIn, ELEVEN.sid, PRESENCE.clientInstanceId ?? "", PAIR, c20.sequence)
      )
    );
    // Live 20 waits on the floor, and the first page from 10 brings 20 alone, with no gap for it.
    // 20 expires only then, so no page before the drop sends 30.
    await standIn.sendFrame(c20.sequence);
    await until("the first page served", () => reads.pages.length === 1);
    await taken("the session took the first page's frame");
    await standIn.expire(c20.sequence, "expired");
    // The drop ends the first page unanswered, and live 20 still waits. The role service sends 9
    // and 10 again while the reconnect's tail check is held, so they wait for its answer, which
    // hands the paused role adapter both: three frames, past the live buffer's two.
    catchup.hold("tail");
    const tails = catchup.requestsOf("tail", ELEVEN).length;
    await run.cut();
    await until(
      "the reconnect's tail check",
      () => catchup.requestsOf("tail", ELEVEN).length > tails
    );
    for (const copy of [c9, c10]) await standIn.sendFrame(copy.sequence);
    await taken("the session took the frames sent again");
    expect(catchup.release("tail")).toBe(1);
    await until("the read after the full buffer", () => reads.requests.length === 2);
    expect(session.counters().roles).toMatchObject({ buffer_full: 3, reserve_full: 0 });
    expect(session.counters().frames.buffer_full).toBe(0);
    first.resolve();
    // No live frame waits, and each answer that holds back the gap leaves 30 waiting: the read is
    // asked again from the released head after the interval.
    for (const sent of [2, 3]) {
      await readsAgainAfterTheInterval(run, sent);
      expect(reads.requests.map(({ request }) => request.position)).toEqual(
        Array.from({ length: sent + 1 }, () => c10.sequence)
      );
    }
    await until("receipt 30 completed", () => session.counters().receipts.completed === 1);
    // 20 alone before the drop; then 30, whose LastSeq is above the head 10 each next request
    // names, with the gap for 20 held back from two answers and sent in the third, which ends
    // the read.
    const gap20: FrameGap = { form: "scalar", kind: "expired", covered_seq: c20.sequence };
    expect(
      reads.pages.map((page) => ({
        frames: [...page.frames],
        last: page.answer.last_seq,
        gaps: page.answer.gaps,
        withheld: page.withheld,
      }))
    ).toEqual([
      { frames: [c20.sequence], last: c20.sequence, gaps: [], withheld: [] },
      { frames: [c30.sequence], last: c30.sequence, gaps: [], withheld: [gap20] },
      { frames: [c30.sequence], last: c30.sequence, gaps: [], withheld: [gap20] },
      { frames: [c30.sequence], last: c30.sequence, gaps: [gap20], withheld: [] },
    ]);
    expect(reads.requests).toHaveLength(4);
    // Nothing reached the host before the third answer, and then the gap and 30 once each.
    expect(gate.seen.map(({ handed }) => handed)).toEqual([[], [], [], []]);
    const key = gapDigest(standIn.mailbox, await cluster.mailboxStreamId(), c20.sequence);
    expect(run.log).toEqual([
      { item: "gap", key, kind: "expired", answer: "applied" },
      { item: "copy", key: c30.digest, answer: "applied" },
    ]);
    const record = run.record.record().sessions[ELEVEN.sid];
    expect(Object.keys(record?.copies ?? {})).toEqual([c30.digest]);
    expect(Object.keys(record?.gaps ?? {})).toEqual([key]);
    expect(receiptLog(standIn)).toEqual([
      { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c30.sequence },
    ]);
  });

  test("(12) role frames that frame acceptance's full live buffer discards while the context holds no stream identity are read again: once the reconnect's tail answer gives it one, the role mailbox is read on from its head past the last of them, and copy 20 reaches the host and commits with no later live frame of its mailbox", async () => {
    const standIn = await standInFor(TWELVE, "case-twelve");
    const c10 = await roleCopy(standIn, "10");
    const c20 = await roleCopy(standIn, "20");
    standIn.setPosition(c10.sequence);
    // A page of one frame beside a reserve of one: the live buffer holds two frames.
    const bounds = {
      liveBuffer: { frames: 2, bytes: 1 << 20 },
      rolePage: { frames: 1, bytes: 3 << 18, reserve: { frames: 1, bytes: 1 << 18 } },
    };
    const run = await begin(TWELVE, standIn, { reconnects: true, bounds });
    const { reads, session } = run;
    /** Waits until the session took every message the role stand-ins' connection published so
     *  far: a message with no header block comes back as one more `not_a_frame` drop. */
    const taken = async (what: string) => {
      const dropped = session.counters().frames.not_a_frame;
      roles.publish(sessionLiveSubject(TWELVE.sid, TWELVE.ctx), new Uint8Array());
      await until(what, () => session.counters().frames.not_a_frame > dropped);
    };
    // No read of the session's own is under way: no frame but the row's reaches the live buffer
    // while the context holds no identity.
    await requestsAnswered(run.clock, periods);
    // Handled through 10, with no frame waiting: nothing is read.
    hold(session, standIn);
    catchup.hold("tail");
    const tails = catchup.requestsOf("tail", TWELVE).length;
    await run.cut();
    await until(
      "the reconnect's tail check",
      () => catchup.requestsOf("tail", TWELVE).length > tails
    );
    // Until the tail answer, frame acceptance holds every frame: the third, past its two, makes it
    // discard all three, and the role adapter gets none of them.
    for (const copy of [c10, c20, c20]) await standIn.sendFrame(copy.sequence);
    await taken("the session took the frames");
    expect(session.counters().frames.buffer_full).toBe(3);
    expect(session.counters().roles.buffer_full).toBe(0);
    expect(reads.requests).toHaveLength(0);
    expect(catchup.release("tail")).toBe(1);
    await until("receipt 20 completed", () => session.counters().receipts.completed === 1);
    expect(reads.requests.map(({ request }) => request.position)).toEqual([c10.sequence]);
    expect(run.log).toEqual([{ item: "copy", key: c20.digest, answer: "applied" }]);
    expect(receiptLog(standIn)).toEqual([
      { seq: c20.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c20.sequence },
    ]);
  });

  // These two come last: each replaces the stream every case above stores in.
  test("(9) after a restore to tail 30 under a new identity, the stream_replaced path comes first, then the lost gap of marker 31 under the new identity's scalar digest, then copy 32 as a new message, and receipt 32 commits", async () => {
    const standIn = await standInFor(NINE, "case-nine");
    const c10 = await roleCopy(standIn, "10");
    const c20 = await roleCopy(standIn, "20");
    const c30 = await roleCopy(standIn, "30");
    // The descriptor reaches past the sequences the restored stream reuses above its tail 30.
    for (let i = 0; i < 4; i += 1) await storeCopy(cluster, harness, FILLER, { label: "spacer" });
    const c35 = await roleCopy(standIn, "35");
    standIn.setPosition(c10.sequence);
    await standIn.compact(c10.sequence, c35.sequence);
    const run = await begin(NINE, standIn);
    hold(run.session, standIn);
    await standIn.sendGapFrame({
      sequence: c20.sequence,
      predecessor: c10.sequence,
      marker: { kind: "retention", from: c10.sequence, through: c35.sequence },
    });
    await until("the descriptor (10, 35] recorded", () => run.log.length === 1);
    const before = await cluster.mailboxStreamId();
    // The restore: a new identity, the stream back to tail 30, which ends in the retention
    // descriptor (10, 30] the restore recovered, a lost marker 31 for the coverage above it and a
    // new copy 32 after the marker.
    const tail = c30.sequence;
    const identity = await cluster.replaceMailboxes();
    standIn.streamReplaced();
    while (
      BigInt((await storeCopy(cluster, harness, FILLER, { label: "restored" })).seq) <
      tail - 1n
    ) {
      // Each filler moves the restored stream's sequence alone.
    }
    const recovered = await standIn.storeGapMarker({
      kind: "retention",
      from: c10.sequence,
      through: tail,
    });
    expect(recovered.sequence).toBe(tail);
    standIn.setPosition(tail);
    const lost = await standIn.storeGapMarker({ kind: "lost" });
    const c32 = await roleCopy(standIn, "32");
    expect([lost.sequence, c32.sequence, c32.predecessor]).toEqual([
      tail + 1n,
      tail + 2n,
      tail + 1n,
    ]);
    expect(c32.sequence).toBeLessThanOrEqual(c35.sequence);
    await standIn.sendFrame(lost.sequence);
    await standIn.sendFrame(c32.sequence);
    await until("receipt 32 completed", () => run.session.counters().receipts.completed === 1);
    const displayed = run.log.filter((handed) => handed.answer === "applied");
    // Marker 31 waits on its predecessor 30, so the read under the new identity reports the
    // recovered descriptor under that identity's digest before it.
    expect(displayed.map((handed) => `${handed.item} ${handed.key} ${handed.answer}`)).toEqual([
      `gap ${gapRangeDigest(standIn.mailbox, before, c10.sequence, c35.sequence)} applied`,
      `gap stream ${sessionMailboxSubject(NINE.sid, NINE.ctx)} ${identity} stream_replaced applied`,
      `gap ${gapRangeDigest(standIn.mailbox, identity, c10.sequence, tail)} applied`,
      `gap ${gapDigest(standIn.mailbox, identity, lost.sequence)} applied`,
      `copy ${c32.digest} applied`,
    ]);
    expect(displayed[3]?.kind).toBe("lost");
    expect(receiptLog(standIn)).toEqual([
      { seq: c32.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c32.sequence },
    ]);
  });

  test("(9, position above the tail) after a restore to tail 30 under a new identity, below the committed position and the expiry floor 35, the role mailbox is read again from its first copy: the restored copy 30 answers already-applied, the new copies 31 and 32 at sequences the old position passed reach the host, and every receipt completes", async () => {
    const standIn = await standInFor(NINE_ABOVE, "case-nine-above");
    const id30 = randomId128();
    const c30 = await roleCopy(standIn, "30", id30);
    // Copy 35 stands past the sequences the restored stream reuses above its tail 30.
    for (let i = 0; i < 4; i += 1) await storeCopy(cluster, harness, FILLER, { label: "spacer" });
    const c35 = await roleCopy(standIn, "35");
    standIn.setPosition(c30.predecessor);
    const run = await begin(NINE_ABOVE, standIn);
    hold(run.session, standIn);
    await standIn.sendFrame(c30.sequence);
    await standIn.sendFrame(c35.sequence);
    await until(
      "receipts 30 and 35 completed",
      () => run.session.counters().receipts.completed === 2
    );
    // A claim at the same pair raises the expiry floor to 35 as well.
    run.session.holdRole(
      standIn.role,
      JSON.stringify(
        grantedRoleClaim(
          standIn,
          NINE_ABOVE.sid,
          PRESENCE.clientInstanceId ?? "",
          PAIR,
          c35.sequence
        )
      )
    );
    // The restore: a new identity and the stream back to tail 30, which holds copy 30 again; the
    // role service's position goes back to that tail, and a new copy 31 follows it.
    const tail = c30.sequence;
    const identity = await cluster.replaceMailboxes();
    standIn.streamReplaced();
    // Fillers move the restored stream's sequence alone, up to just below copy 30's.
    for (let last = 0n; last < tail - 1n; ) {
      last = BigInt((await storeCopy(cluster, harness, FILLER, { label: "restored" })).seq);
    }
    const restored = await roleCopy(standIn, "30", id30);
    expect([restored.sequence, restored.digest]).toEqual([tail, c30.digest]);
    standIn.setPosition(tail);
    const c31 = await roleCopy(standIn, "31");
    expect([c31.sequence, c31.predecessor]).toEqual([tail + 1n, tail]);
    expect(c31.sequence).toBeLessThan(c35.sequence);
    const shownBefore = run.log.length;
    await standIn.sendFrame(c31.sequence);
    await until(
      "the receipts of the restored 30 and of 31 completed",
      () => run.session.counters().receipts.completed === 4
    );
    // Copy 32 comes after those receipts' successes, which name positions of the new identity.
    const c32 = await roleCopy(standIn, "32");
    expect(c32.sequence).toBeLessThan(c35.sequence);
    await standIn.sendFrame(c32.sequence);
    await until("receipt 32 completed", () => run.session.counters().receipts.completed === 5);
    expect(standIn.catchupReads.map((read) => read.after)).toEqual([0n]);
    expect(
      run.log.slice(shownBefore).map((handed) => `${handed.item} ${handed.key} ${handed.answer}`)
    ).toEqual([
      `gap stream ${sessionMailboxSubject(NINE_ABOVE.sid, NINE_ABOVE.ctx)} ${identity} stream_replaced applied`,
      `copy ${c30.digest} already-applied`,
      `copy ${c31.digest} applied`,
      `copy ${c32.digest} applied`,
    ]);
    expect(receiptLog(standIn).slice(2)).toEqual([
      { seq: tail, epoch: 1n, fate: "sent", outcome: "success", position: tail },
      { seq: c31.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c31.sequence },
      { seq: c32.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c32.sequence },
    ]);
  });
});
