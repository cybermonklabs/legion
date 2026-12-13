import { afterEach, beforeEach, describe, expect, test } from "bun:test";
import {
  buildRoleCopyHeader,
  buildServiceFrame,
  FRAME_HEADER,
  MAILBOX_STREAM_ID_HEADER,
  msgIdPublicationId,
  NATS_LAST_SEQUENCE_HEADER,
  publicationDigest,
  roleMailboxSubject,
  roleSubject,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  msgHeaders,
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { catchupFrame, republished } from "../../test/native/frame-builders";
import { hostStandIn, shown } from "../../test/native/host-stand-in";
import {
  grantedRoleClaim,
  type RoleReadStandIn,
  roleReadStandIn,
} from "../../test/native/role-read-stand-in";
import { type RoleStandIn, roleStandIn } from "../../test/native/role-stand-in";
import {
  clusterHooks,
  copyEnvelope,
  copyHeaders,
  fence,
  observe,
  PRESENCE,
  PROJECT,
  readPosition,
  START_MS,
  serverOf,
  sessionUser,
  startSession,
  storeCopy,
} from "../../test/native/session-harness";
import { type StallProxy, startStallProxy } from "../../test/stall-proxy";
import { type NativePeriods, nativePeriods } from "../native/clock";
import type { NativeCopy } from "../native/host";
import { randomId128 } from "../native/ids";
import type { AgentStreamControl, NativeSession } from "../native/session";

// The identity a frame is taken under, on the three-server cluster with the catch-up and role
// stand-ins built on the contracts' frame builder: live frames wait for a tail answer asked on
// the connection they came on; a replaced ENVOY_MAILBOXES takes the stream_replaced path first; a
// catch-up or role frame missing a contract header, a broken catch-up chain and a frame of an
// identity the session does not hold are dropped and counted; and role copies reach the host in
// their stored order. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-session-frame-identity.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-host");

const FIRST = sessionUser("sess-identity-first");
const RECONNECT = sessionUser("sess-identity-reconnect");
const SERVICE = sessionUser("sess-identity-service");
const MIDDLE = sessionUser("sess-identity-middle");
const LAST = sessionUser("sess-identity-last");
const OTHER = sessionUser("sess-identity-other");
const ROLES = sessionUser("sess-identity-roles");
const REPLACED = sessionUser("sess-identity-replaced");
/** A mailbox no session reads, whose copies only move the stream's sequence. */
const FILLER = sessionUser("sess-identity-filler");
const ROLE = "reviewer";

describe.skipIf(!nativeClusterEnabled)("the native session's frame identity cases", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [FIRST, RECONNECT, SERVICE, MIDDLE, LAST, OTHER, ROLES, REPLACED],
  });
  const periods = nativePeriods();
  const sessions: NativeSession[] = [];
  const connections: NatsConnection[] = [];
  const proxies: StallProxy[] = [];
  let harness: NatsConnection;
  let catchupConnection: NatsConnection;
  let catchup: CatchupStandIn;
  let roles: RoleStandIn;
  let roleReads: RoleReadStandIn;

  const open = clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchupConnection = await store("catchup");
      roles = await roleStandIn({
        connection: await store("roles"),
        project: PROJECT,
        role: ROLE,
        lease: { kind: "held", sid: ROLES.sid, ctx: ROLES.ctx, generation: 1n, epoch: 1n },
      });
      roleReads = await roleReadStandIn({
        connection: harness,
        standIns: [roles],
        answer: false,
      });
    },
    async close() {
      await closeClients();
      await roleReads.close();
      await roles?.close().catch(() => {});
    },
  });

  beforeEach(async () => {
    catchup = await catchupStandIn({ connection: catchupConnection });
  });

  afterEach(async () => {
    try {
      await closeClients();
    } finally {
      await catchup?.close();
    }
  });

  async function closeClients() {
    await Promise.all([
      ...sessions.splice(0).map((session) => session.close()),
      ...connections.splice(0).map((connection) => connection.close()),
      ...proxies.splice(0).map((proxy) => proxy.close()),
    ]);
  }

  async function begin(
    user: NativeSessionUser,
    options: {
      readonly servers?: readonly string[];
      readonly controls?: AgentStreamControl[];
      readonly periods?: NativePeriods;
      /** Awaited after each flush of the session's connection has been answered: a row holds the
       *  session's confirmation of its subscription with it. */
      readonly afterFlush?: () => Promise<void>;
      /** Awaited before the host handles each copy: a row holds a copy's handling open with it. */
      readonly beforeHandle?: (copy: NativeCopy) => Promise<void>;
    } = {}
  ) {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const { beforeHandle } = options;
    const session = await settled(
      "the native session's start",
      startSession({
        cluster,
        user,
        clock,
        host:
          beforeHandle === undefined
            ? host
            : {
                handle: async (copy) => {
                  await beforeHandle(copy);
                  return host.handle(copy);
                },
                reportGap: (gap) => host.reportGap(gap),
                waitsForNewerReader: (copy) => host.waitsForNewerReader(copy),
                follows: () => host.follows(),
              },
        periods: options.periods ?? periods,
        connect: async (connectOptions) => {
          const connection = await connect(connectOptions);
          connections.push(connection);
          const { afterFlush } = options;
          if (afterFlush !== undefined) {
            const flush = connection.flush.bind(connection);
            connection.flush = async () => {
              await flush();
              await afterFlush();
            };
          }
          return connection;
        },
        ...(options.controls === undefined ? {} : { controls: options.controls }),
        ...(options.servers === undefined ? {} : { servers: options.servers }),
      })
    );
    sessions.push(session);
    return { clock, host, session };
  }

  test("(1) on first connect, live frames that arrive while the tail answer is held only wait: none is discarded, taken or delivered before it", async () => {
    const controls: AgentStreamControl[] = [];
    catchup.hold("tail");
    const seen = await observe(cluster, open, FIRST);
    const { host, session } = await begin(FIRST, { controls });
    await until("the held tail check", () => catchup.requestsOf("tail", FIRST).length === 1);
    const copies = [];
    for (const label of ["one", "two", "three"]) {
      copies.push(await storeCopy(cluster, harness, FIRST, { label }));
    }
    // The registration's marker, which the stand-in stored as it answered, and the three copies.
    await until("the frames on the live subject", () => seen.length === 4);
    await fence(harness, FIRST.sid, controls);
    expect(host.events()).toEqual([]);
    expect(catchup.requestsOf("catchup", FIRST)).toEqual([]);
    catchup.release("tail");
    await until("the frames delivered", () => shown(host, FIRST.sid).length === 3);
    expect(shown(host, FIRST.sid)).toEqual(copies.map((copy) => copy.digest));
    // The read after the tail answer brings the same copies again; those are repeats, after it.
    expect(session.counters().frames).toMatchObject({ other_identity: 0, buffer_full: 0 });
  });

  test("(2) after a reconnect, live frames wait for a tail answer asked on the new connection once its subscription is confirmed, not for the identity the lost one held; a lost answer is asked again once R has passed", async () => {
    const controls: AgentStreamControl[] = [];
    const urls = cluster.urls;
    // The session dials server 0 through a proxy whose close cuts its connection, and then moves
    // to server 1: a reconnect that leaves the cluster itself untouched.
    const proxy = await startStallProxy((urls[0] as string).replace(/^nats:\/\//, ""));
    proxies.push(proxy);
    // No heartbeat within R, so only the lost answer's own wait asks the tail again.
    const answerWaitMs = periods.catchupAnswerWaitMs;
    const slow = nativePeriods({ heartbeatMs: 2 * answerWaitMs });
    // From the cut on, the session's confirmation of its subscription waits for the row.
    let holding = false;
    let confirming = false;
    const confirmed = Promise.withResolvers<void>();
    const { clock, host, session } = await begin(RECONNECT, {
      controls,
      servers: [proxy.url, urls[1] as string],
      periods: slow,
      afterFlush: async () => {
        if (!holding) return;
        confirming = true;
        await confirmed.promise;
      },
    });
    const before = await storeCopy(cluster, harness, RECONNECT, { label: "before" });
    await until("the first copy delivered", () => shown(host, RECONNECT.sid).length === 1);
    await until("the first copy's position", async () => {
      const read = await readPosition(harness, RECONNECT);
      return read?.position.mailbox_seq === before.seq;
    });
    const tails = catchup.requestsOf("tail", RECONNECT).length;
    // The tail check the reconnect asks gets no answer, as an answer lost on its way gets none.
    catchup.dropAnswer("tail");
    holding = true;
    const seen = await observe(cluster, open, RECONNECT);
    const after = [];
    const publisher = await cluster.connectStore("harness", {
      servers: [urls[1] as string],
      noRandomize: true,
    });
    connections.push(publisher);
    try {
      await proxy.close();
      await until("the reconnect confirming its subscription", () => confirming);
      // Stored while the new connection's subscription is not yet confirmed: it waits, and the
      // tail check is asked only once the confirmation comes.
      after.push(
        await until("copy after one stored", () =>
          storeCopy(cluster, harness, RECONNECT, { label: "after one" }).catch(() => undefined)
        )
      );
      await until("the copy on the live subject", () => seen.length === 1);
      await fence(publisher, RECONNECT.sid, controls);
      expect(shown(host, RECONNECT.sid)).toEqual([before.digest]);
      expect(catchup.requestsOf("tail", RECONNECT)).toHaveLength(tails);
    } finally {
      confirmed.resolve();
    }
    await until(
      "the tail check after the reconnect",
      () => catchup.requestsOf("tail", RECONNECT).length === tails + 1
    );
    after.push(
      await until("copy after two stored", () =>
        storeCopy(cluster, harness, RECONNECT, { label: "after two" }).catch(() => undefined)
      )
    );
    await until("the frames on the live subject", () => seen.length === 2);
    await fence(publisher, RECONNECT.sid, controls);
    expect(shown(host, RECONNECT.sid)).toEqual([before.digest]);
    clock.advance(answerWaitMs - 1);
    await fence(publisher, RECONNECT.sid, controls);
    expect(shown(host, RECONNECT.sid)).toEqual([before.digest]);
    expect(catchup.requestsOf("tail", RECONNECT)).toHaveLength(tails + 1);
    clock.advance(1);
    await until(
      "the tail asked again",
      () => catchup.requestsOf("tail", RECONNECT).length === tails + 2
    );
    await until("the frames delivered", () => shown(host, RECONNECT.sid).length === 3);
    expect(shown(host, RECONNECT.sid)).toEqual([
      before.digest,
      ...after.map((copy) => copy.digest),
    ]);
    expect(session.counters().frames).toMatchObject({ other_identity: 0 });
  });

  test("(4a) a catch-up frame and a role frame with the contract's headers are taken, and the same two each missing one required header are dropped and counted", async () => {
    // Stored before the session subscribes, the copy reaches it in a catch-up frame alone.
    const copy = await storeCopy(cluster, harness, SERVICE, { label: "read" });
    // The role it holds next is at committed position 4999, the forged frames' predecessor.
    const { host, session } = await begin(SERVICE);
    await until("the copy delivered", () => shown(host, SERVICE.sid).length === 1);
    expect(catchup.requestsOf("catchup", SERVICE).length).toBeGreaterThan(0);
    const mailbox = sessionMailboxSubject(SERVICE.sid, SERVICE.ctx);
    const live = sessionLiveSubject(SERVICE.sid, SERVICE.ctx);
    const identity = await cluster.mailboxStreamId();
    const forged = await copyHeaders(cluster, SERVICE, { label: "forged" });
    const caughtUp = catchupFrame(forged.headers, BigInt(copy.seq + 1_000), BigInt(copy.seq), {
      mailbox,
      identity,
      requestId: randomId128(),
    });
    // A role the session holds, whose frames the harness writes as the role service would.
    const auditor = "auditor";
    const roleMailbox = roleMailboxSubject(PROJECT, auditor);
    const roleOrigin = roleSubject(PROJECT, auditor);
    const rolePublication = msgIdPublicationId(randomId128());
    const roleFrame = (sequence: bigint) =>
      buildServiceFrame({
        kind: "role",
        stored: {
          subject: roleMailbox,
          sequence,
          storedAtNs: 1_800_000_000_000_000_000n,
          headers: buildRoleCopyHeader({
            originSubject: roleOrigin,
            sender: "sender-session",
            publicationId:
              sequence === 5_000n ? rolePublication : msgIdPublicationId(randomId128()),
            originProject: PROJECT,
            mailboxSubject: roleMailbox,
            mailboxStreamId: identity,
            predecessor: sequence - 1n,
          }),
        },
        readStreamId: identity,
        holder: SERVICE.sid,
        holderGeneration: 1n,
        holderEpoch: 1n,
      });
    const taken = roleFrame(5_000n);
    const unheaded = roleFrame(5_001n);
    if (!taken.ok || !unheaded.ok) throw new Error("the contracts refused a frame");
    session.holdRole(
      auditor,
      JSON.stringify({
        protocol: 1,
        holder: { session: SERVICE.sid, client_instance_id: PRESENCE.clientInstanceId ?? "" },
        holder_generation: 1,
        holder_epoch: 1,
        projects: { [PROJECT]: { handled_position: 4_999, expiry_floor: 0 } },
      })
    );
    const payload = copyEnvelope(roleOrigin, "forged");
    harness.publish(live, payload, { headers: msgHeaders(taken.value) });
    harness.publish(live, payload, {
      headers: msgHeaders(caughtUp.filter(([name]) => name !== FRAME_HEADER)),
    });
    harness.publish(live, payload, {
      headers: msgHeaders(unheaded.value.filter(([name]) => name !== NATS_LAST_SEQUENCE_HEADER)),
    });
    const after = await storeCopy(cluster, harness, SERVICE, { label: "after" });
    await until("the copy after them delivered", () => shown(host, SERVICE.sid).length === 3);
    expect(shown(host, SERVICE.sid)).toEqual([
      copy.digest,
      publicationDigest("sender-session", rolePublication, roleOrigin),
      after.digest,
    ]);
    const frames = session.counters().frames;
    const refused =
      frames.missing_header +
      frames.forbidden_header +
      frames.invalid_header +
      frames.duplicate_header;
    expect(refused).toBe(2);
  });

  test("(4b) a catch-up chain missing its middle frame asks again from the durable cursor under a new id, and every copy reaches the host once in order", async () => {
    const copies = [];
    for (const label of ["one", "two", "three"]) {
      copies.push(await storeCopy(cluster, harness, MIDDLE, { label }));
    }
    catchup.dropFrame("middle");
    const { host, session } = await begin(MIDDLE);
    await until("every copy delivered", () => shown(host, MIDDLE.sid).length === 3);
    expect(shown(host, MIDDLE.sid)).toEqual(copies.map((copy) => copy.digest));
    const reads = catchup.requestsOf("catchup", MIDDLE).map((record) => record.request);
    expect(reads.length).toBeGreaterThanOrEqual(2);
    expect(new Set(reads.map((read) => read?.request_id)).size).toBe(reads.length);
    // A registered context reads its merged view, whose cursor is read_seq.
    const second = reads[1] as { readonly read_seq: number };
    expect(second.read_seq).toBeLessThanOrEqual(copies[0]?.seq ?? 0);
    expect(session.counters().frames.broken_chain).toBe(1);
  });

  test("(4c) a catch-up chain missing its last frame asks again from the durable cursor under a new id", async () => {
    const copies = [];
    for (const label of ["one", "two", "three"]) {
      copies.push(await storeCopy(cluster, harness, LAST, { label }));
    }
    catchup.dropFrame("last");
    const { host } = await begin(LAST);
    await until("every copy delivered", () => shown(host, LAST.sid).length === 3);
    expect(shown(host, LAST.sid)).toEqual(copies.map((copy) => copy.digest));
    const reads = catchup.requestsOf("catchup", LAST).map((record) => record.request);
    expect(reads.length).toBeGreaterThanOrEqual(2);
    expect(new Set(reads.map((read) => read?.request_id)).size).toBe(reads.length);
    const second = reads[1] as { readonly read_seq: number };
    expect(second.read_seq).toBeLessThanOrEqual(copies[1]?.seq ?? 0);
  });

  test("(5) a frame naming an identity the session does not hold starts one tail read, is dropped and counted after its answer names the held identity, and valid frames then reach the host", async () => {
    const { host, session } = await begin(OTHER);
    const first = await storeCopy(cluster, harness, OTHER, { label: "first" });
    await until("the first copy delivered", () => shown(host, OTHER.sid).length === 1);
    const tails = catchup.requestsOf("tail", OTHER).length;
    const forged = await copyHeaders(cluster, OTHER, { label: "other identity" });
    const otherIdentity = "y".repeat(32);
    harness.publish(
      sessionLiveSubject(OTHER.sid, OTHER.ctx),
      new TextEncoder().encode('{"label":"other identity"}'),
      {
        headers: msgHeaders(
          republished(
            forged.headers.map(([name, value]) =>
              name === MAILBOX_STREAM_ID_HEADER ? [name, otherIdentity] : [name, value]
            ),
            BigInt(first.seq + 1_000),
            BigInt(first.seq),
            { mailbox: sessionMailboxSubject(OTHER.sid, OTHER.ctx) }
          )
        ),
      }
    );
    await until("the wrong identity dropped", () => session.counters().frames.other_identity === 1);
    const valid = [];
    for (const label of ["valid one", "valid two"]) {
      valid.push(await storeCopy(cluster, harness, OTHER, { label }));
    }
    await until("the valid frames delivered", () => shown(host, OTHER.sid).length === 3);
    expect(shown(host, OTHER.sid)).toEqual([first.digest, ...valid.map((copy) => copy.digest)]);
    expect(catchup.requestsOf("tail", OTHER).length).toBe(tails + 1);
  });

  test("(6) role copies 20 and 30 whose live frames come as 30 then 20 reach the host as 20 then 30, and no receipt goes before the host has handled 20", async () => {
    // The committed position is the earlier copy's predecessor; the role catch-up read the later
    // frame asks for is recorded and never answered, so only the live frames bring the copies.
    const origin = roleSubject(PROJECT, ROLE);
    const ids = [randomId128(), randomId128()] as const;
    const digests = ids.map((id) =>
      publicationDigest("sender-session", msgIdPublicationId(id), origin)
    );
    // The host's handling of 20 stays open until the row lets it go on.
    const twentyCalled = Promise.withResolvers<void>();
    const twentyGoesOn = Promise.withResolvers<void>();
    const controls: AgentStreamControl[] = [];
    // The fence below goes through the server where the session confirmed its subscriptions.
    const { host, session } = await begin(ROLES, {
      controls,
      servers: [serverOf(harness)],
      beforeHandle: async (copy) => {
        if (copy.publicationDigest !== digests[0]) return;
        twentyCalled.resolve();
        await twentyGoesOn.promise;
      },
    });
    await until("the context's first read", () => catchup.requestsOf("catchup", ROLES).length > 0);
    const receiptsBefore = roles.receipts.length;
    const earlier = await roles.storeCopy({
      originSubject: origin,
      sender: "sender-session",
      publicationId: ids[0],
      originProject: PROJECT,
      envelope: copyEnvelope(origin, "20"),
    });
    const later = await roles.storeCopy({
      originSubject: origin,
      sender: "sender-session",
      publicationId: ids[1],
      originProject: PROJECT,
      envelope: copyEnvelope(origin, "30"),
    });
    expect(later.predecessor).toBe(earlier.sequence);
    roles.setPosition(earlier.predecessor);
    session.holdRole(
      ROLE,
      JSON.stringify(grantedRoleClaim(roles, ROLES.sid, PRESENCE.clientInstanceId ?? ""))
    );
    await roles.sendFrame(later.sequence);
    const requested = () => roleReads.requests.filter((request) => request.sid === ROLES.sid);
    await until("the later frame waiting on its predecessor", () => requested().length === 1);
    expect(requested().map(({ request }) => request)).toEqual([
      {
        request: expect.any(String),
        project: PROJECT,
        role: ROLE,
        position: earlier.predecessor,
      },
    ]);
    await roles.sendFrame(earlier.sequence);
    try {
      await settled("the host called for 20", twentyCalled.promise);
      await fence(harness, ROLES.sid, controls);
      expect(roles.receipts.slice(receiptsBefore)).toEqual([]);
    } finally {
      twentyGoesOn.resolve();
    }
    await until("both role copies handled", () => shown(host, ROLES.sid).length === 2);
    expect(shown(host, ROLES.sid)).toEqual(digests);
    await until("both receipts sent", () => roles.receipts.length === receiptsBefore + 2);
    expect(
      roles.receipts.slice(receiptsBefore).map((receipt) => receipt.request?.receipt_seq)
    ).toEqual([earlier.sequence, later.sequence]);
  });

  // Last: it replaces the stream every row above stores in.
  test("(3) a replaced ENVOY_MAILBOXES with no stream_replaced marker: the new identity's frame starts a tail read, the stream_replaced path comes first, and the reused-sequence copy reaches the host before the later one", async () => {
    const { host } = await begin(REPLACED);
    // The old position: a copy above the sequences the new stream reuses below.
    for (let i = 0; i < 3; i += 1) await storeCopy(cluster, harness, FILLER, { label: `old ${i}` });
    const old = await storeCopy(cluster, harness, REPLACED, { label: "old" });
    await until("the old copy delivered", () => shown(host, REPLACED.sid).length === 1);
    const tails = catchup.requestsOf("tail", REPLACED).length;
    await cluster.replaceMailboxes();
    // The new stream: a copy at sequence 1, below the old position; fillers up to it; a copy at
    // the old position's sequence; and a later copy whose Nats-Last-Sequence is that sequence.
    const reused = await storeCopy(cluster, harness, REPLACED, { label: "reused" });
    expect(reused.seq).toBeLessThan(old.seq);
    while ((await storeCopy(cluster, harness, FILLER, { label: "filler" })).seq < old.seq - 1) {
      // Each filler moves the stream's sequence alone.
    }
    const atOld = await storeCopy(cluster, harness, REPLACED, { label: "at the old position" });
    expect(atOld.seq).toBe(old.seq);
    const later = await storeCopy(cluster, harness, REPLACED, { label: "later" });
    expect(later.previous).toBe(old.seq);
    await until("the new stream's copies delivered", () => shown(host, REPLACED.sid).length === 4);
    expect(shown(host, REPLACED.sid)).toEqual([
      old.digest,
      reused.digest,
      atOld.digest,
      later.digest,
    ]);
    expect(catchup.requestsOf("tail", REPLACED).length).toBeGreaterThan(tails);
    const gaps = host
      .events()
      .filter((event) => event.item === "gap" && event.step === "effect")
      .map((event) => event.key);
    expect(gaps).toEqual([
      `stream ${sessionMailboxSubject(REPLACED.sid, REPLACED.ctx)} ${await cluster.mailboxStreamId()} stream_replaced`,
    ]);
    // The gap came before the first copy of the new stream.
    const steps = host.events().filter((event) => event.step === "effect");
    expect(steps.map((event) => event.item)).toEqual(["copy", "gap", "copy", "copy", "copy"]);
  });
});
