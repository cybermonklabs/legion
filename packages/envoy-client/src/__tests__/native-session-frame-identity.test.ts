import { afterEach, describe, expect, test } from "bun:test";
import { roleSubject } from "@legion/contracts";
import {
  buildRoleCopyHeader,
  buildServiceFrame,
  FRAME_HEADER,
  MAILBOX_STREAM_ID_HEADER,
  msgIdPublicationId,
  NATS_LAST_SEQUENCE_HEADER,
  type NativeHeaders,
  publicationDigest,
  roleMailboxSubject,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import {
  msgHeaders,
  type NativeSessionUser,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { drivenClock } from "../../test/native/driven-clock";
import { catchupFrame, republished } from "../../test/native/frame-builders";
import { mintingStart, writeGenerationKey } from "../../test/native/generation-key";
import { hostStandIn, shown } from "../../test/native/host-stand-in";
import {
  grantedRoleClaim,
  type RoleReadStandIn,
  roleReadStandIn,
} from "../../test/native/role-read-stand-in";
import { type RoleStandIn, roleStandIn } from "../../test/native/role-stand-in";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  copyEnvelope,
  copyHeaders,
  fence,
  observe,
  observedEach,
  PRESENCE,
  PROJECT,
  positionWhen,
  ROLE_PAGE,
  readPosition,
  requestsAnswered,
  START_MS,
  type StoredCopy,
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

// The identity a frame is taken under, on the three-server cluster with the catch-up service
// (test/native/catchup-service.ts) and the role stand-in built on the contracts' frame builder:
// live frames wait for a tail answer asked on the connection they came on; a replaced
// ENVOY_MAILBOXES takes the stream_replaced path first; a catch-up or role frame missing a contract
// header and a broken catch-up chain are dropped and counted; a frame of an identity the session
// does not hold is dropped and counted; and role copies reach the host in their stored order. The
// service answers every request itself; a row that needs an answer or a frame held or lost on its
// way holds or loses it on the session's connection (test/native/connection-gate.ts). Run it
// alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-session-frame-identity.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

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

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the native session's frame identity cases, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [FIRST, RECONNECT, SERVICE, MIDDLE, LAST, OTHER, ROLES, REPLACED],
      catchup: service,
    });
    const periods = nativePeriods();
    const sessions: NativeSession[] = [];
    const connections: NatsConnection[] = [];
    const proxies: StallProxy[] = [];
    let harness: NatsConnection;
    let roles: RoleStandIn;
    let roleReads: RoleReadStandIn;
    /** Where each row's driven clock starts, so the host that mints the row's session id answers a
     *  new context's challenge `new`. */
    let start: number;

    const open = clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        start = mintingStart(await writeGenerationKey(harness));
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

    afterEach(async () => {
      await closeClients();
    });

    async function closeClients() {
      await Promise.all([
        ...sessions.splice(0).map((session) => session.close()),
        ...connections.splice(0).map((connection) => connection.close()),
      ]);
      await Promise.all(proxies.splice(0).map((proxy) => proxy.close()));
    }

    /** The sequence of the registration marker the rig stored in `user`'s mailbox, once stored. */
    function markerOf(user: NativeSessionUser): Promise<number> {
      return until("the registration's marker", () => service.markersOf(user)[0]);
    }

    async function begin(
      user: NativeSessionUser,
      options: {
        readonly servers?: readonly string[];
        /** The gate on the session's connection, where one is given. */
        readonly gate?: ConnectionGate;
        readonly controls?: AgentStreamControl[];
        readonly periods?: NativePeriods;
        /** Awaited after each flush of the session's connection has been answered: a row holds the
         *  session's confirmation of its subscription with it. */
        readonly afterFlush?: () => Promise<void>;
        /** Awaited before the host handles each copy: a row holds a copy's handling open with it. */
        readonly beforeHandle?: (copy: NativeCopy) => Promise<void>;
      } = {}
    ) {
      const clock = drivenClock(start);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const { beforeHandle } = options;
      const session = await settled(
        "the native session's start",
        startSession({
          cluster,
          user,
          clock,
          minter: host,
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
                  claimRoles: (context) => host.claimRoles(context),
                  savedSourcePlace: (session, ctx, place) =>
                    host.savedSourcePlace(session, ctx, place),
                  withheldCopies: (session, ctx, count) => host.withheldCopies(session, ctx, count),
                  contextIsNew: (session, ctx, seen) => host.contextIsNew(session, ctx, seen),
                  follows: () => host.follows(),
                },
          periods: options.periods ?? periods,
          connect: async (connectOptions) => {
            const connection = await (options.gate?.connect ?? connect)(connectOptions);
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
      // The fence below goes through the server the session dials.
      const gate = connectionGate();
      gate.holdAnswer("tail");
      const seen = await observe(cluster, open, FIRST);
      const { host, session } = await begin(FIRST, {
        controls,
        servers: [serverOf(harness)],
        gate,
      });
      await until("the held tail answer", () => gate.heldAnswers("tail") === 1);
      // The registration's marker, which the rig stores once the service commits the registration,
      // is the first copy's predecessor on the mailbox.
      const marker = await markerOf(FIRST);
      const copies: StoredCopy[] = [];
      for (const label of ["one", "two", "three"]) {
        copies.push(await storeCopy(cluster, harness, FIRST, { label }));
      }
      expect(copies[0]?.previous).toBe(marker);
      await until("the frames on the live subject", () =>
        observedEach(seen, [marker, ...copies.map((copy) => copy.seq)])
      );
      await fence(harness, FIRST.sid, controls);
      // The registration asked the host contextIsNew over the new context's missing head; no copy
      // or gap reached it, and no frame was dropped.
      expect(host.events().filter((event) => ["copy", "gap"].includes(event.item))).toEqual([]);
      expect(Object.entries(session.counters().frames).filter(([, count]) => count > 0)).toEqual(
        []
      );
      expect(service.requestsOf("catchup", FIRST)).toEqual([]);
      gate.releaseAnswers("tail");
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
      const gate = connectionGate();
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
        gate,
        periods: slow,
        afterFlush: async () => {
          if (!holding) return;
          confirming = true;
          await confirmed.promise;
        },
      });
      // The first read goes once the registration is answered, and the copy is stored above the
      // registration's marker.
      await markerOf(RECONNECT);
      await until("the first read", () => service.requestsOf("catchup", RECONNECT).length > 0);
      const before = await storeCopy(cluster, harness, RECONNECT, { label: "before" });
      await until("the first copy delivered", () => shown(host, RECONNECT.sid).length === 1);
      await until("the first copy's position", async () => {
        const read = await readPosition(harness, RECONNECT);
        return read?.position.mailbox_seq === before.seq;
      });
      const tails = service.requestsOf("tail", RECONNECT).length;
      // The tail check the reconnect asks gets no answer, as an answer lost on its way gets none.
      gate.dropAnswer("tail");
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
        const afterOne = await until("copy after one stored", () =>
          storeCopy(cluster, harness, RECONNECT, { label: "after one" }).catch(() => undefined)
        );
        after.push(afterOne);
        await until("the copy on the live subject", () => observedEach(seen, [afterOne.seq]));
        await fence(publisher, RECONNECT.sid, controls);
        expect(shown(host, RECONNECT.sid)).toEqual([before.digest]);
        expect(service.requestsOf("tail", RECONNECT)).toHaveLength(tails);
      } finally {
        confirmed.resolve();
      }
      await until(
        "the tail check after the reconnect",
        () => service.requestsOf("tail", RECONNECT).length === tails + 1
      );
      await until("its answer lost", () => gate.droppedAnswers("tail") === 1);
      const afterTwo = await until("copy after two stored", () =>
        storeCopy(cluster, harness, RECONNECT, { label: "after two" }).catch(() => undefined)
      );
      after.push(afterTwo);
      await until("the second copy on the live subject", () => observedEach(seen, [afterTwo.seq]));
      await fence(publisher, RECONNECT.sid, controls);
      expect(shown(host, RECONNECT.sid)).toEqual([before.digest]);
      clock.advance(answerWaitMs - 1);
      await fence(publisher, RECONNECT.sid, controls);
      expect(shown(host, RECONNECT.sid)).toEqual([before.digest]);
      expect(service.requestsOf("tail", RECONNECT)).toHaveLength(tails + 1);
      clock.advance(1);
      await until(
        "the tail asked again",
        () => service.requestsOf("tail", RECONNECT).length === tails + 2
      );
      await until("the frames delivered", () => shown(host, RECONNECT.sid).length === 3);
      expect(shown(host, RECONNECT.sid)).toEqual([
        before.digest,
        ...after.map((copy) => copy.digest),
      ]);
      expect(session.counters().frames).toMatchObject({ other_identity: 0 });
    });

    test("(4a) a catch-up frame of the pending read and a role frame of a held role, each sent without Envoy-Frame and without Nats-Last-Sequence, are dropped and counted for that header; the same frames with every contract header are taken", async () => {
      const controls: AgentStreamControl[] = [];
      const live = sessionLiveSubject(SERVICE.sid, SERVICE.ctx);
      // Stored before the session subscribes, the copy reaches it in the service's catch-up frame.
      const copy = await storeCopy(cluster, harness, SERVICE, { label: "read" });
      // The context's first read finds the registration's marker and a copy after it: the gate holds
      // the tail answer until both are stored. It loses that read's frame of the later copy and holds
      // the read's answer, so the read stays pending with its chain at the marker, and the row sends
      // that frame itself. The fences below go through the server the session dials.
      const gate = connectionGate();
      gate.holdAnswer("tail");
      gate.holdAnswer("catchup");
      const { host, session } = await begin(SERVICE, {
        controls,
        servers: [serverOf(harness)],
        gate,
      });
      const marker = await markerOf(SERVICE);
      const withheld = await storeCopy(cluster, harness, SERVICE, { label: "withheld" });
      expect(withheld.previous).toBe(marker);
      gate.dropFrame(withheld.seq);
      await until("the held tail answer", () => gate.heldAnswers("tail") === 1);
      gate.releaseAnswers("tail");
      await until("the copy delivered", () => shown(host, SERVICE.sid).length === 1);
      await until("the read's answer held", () => gate.heldAnswers("catchup") === 1);
      expect(gate.droppedFrames).toEqual([withheld.seq]);
      await positionWhen(harness, SERVICE, "the marker passed", (p) => p.read_seq === marker);
      const requestId = await until(
        "the pending read's request id",
        () => service.requestsOf("catchup", SERVICE)[0]?.requestId
      );
      const caughtUp = catchupFrame(withheld.headers, BigInt(withheld.seq), BigInt(marker), {
        mailbox: sessionMailboxSubject(SERVICE.sid, SERVICE.ctx),
        identity: await cluster.mailboxStreamId(),
        requestId,
      });

      /** The drop counters that moved, and by how much, once the session took `headers`. */
      const dropsOf = async (headers: NativeHeaders, payload: Uint8Array) => {
        const before = new Map(Object.entries(session.counters().frames));
        harness.publish(live, payload, { headers: msgHeaders(headers) });
        await fence(harness, SERVICE.sid, controls);
        return Object.fromEntries(
          Object.entries(session.counters().frames).flatMap(([reason, count]) => {
            const moved = count - (before.get(reason) ?? 0);
            return moved === 0 ? [] : [[reason, moved]];
          })
        );
      };
      const without = (headers: NativeHeaders, name: string) =>
        headers.filter(([each]) => each !== name);
      // Without Envoy-Frame a frame reads as republished, which carries no Envoy-Frame-Request.
      expect(await dropsOf(without(caughtUp, FRAME_HEADER), withheld.envelope)).toEqual({
        forbidden_header: 1,
      });
      expect(
        await dropsOf(without(caughtUp, NATS_LAST_SEQUENCE_HEADER), withheld.envelope)
      ).toEqual({
        missing_header: 1,
      });
      expect(await dropsOf(caughtUp, withheld.envelope)).toEqual({});
      await until(
        "the pending read's frame delivered",
        () => shown(host, SERVICE.sid).length === 2
      );

      // A role the session holds at committed position 4999, whose frames the harness writes as the
      // role service would.
      const auditor = "auditor";
      const roleMailbox = roleMailboxSubject(PROJECT, auditor);
      const roleOrigin = roleSubject(PROJECT, auditor);
      const identity = await cluster.mailboxStreamId();
      const roleCopy = (sequence: bigint) => {
        const publicationId = msgIdPublicationId(randomId128());
        const frame = buildServiceFrame({
          kind: "role",
          stored: {
            subject: roleMailbox,
            sequence,
            storedAtNs: 1_800_000_000_000_000_000n,
            headers: buildRoleCopyHeader({
              originSubject: roleOrigin,
              sender: "sender-session",
              publicationId,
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
        if (!frame.ok) throw new Error("the contracts refused a role frame");
        return {
          frame: frame.value,
          digest: publicationDigest("sender-session", publicationId, roleOrigin),
        };
      };
      const taken = roleCopy(5_000n);
      const next = roleCopy(5_001n);
      session.holdRole(
        auditor,
        JSON.stringify({
          protocol: 1,
          outcome: "granted",
          holder: { session: SERVICE.sid, client_instance_id: PRESENCE.clientInstanceId ?? "" },
          holder_generation: 1,
          holder_epoch: 1,
          projects: { [PROJECT]: { handled_position: 4_999, expiry_floor: 0 } },
        })
      );
      const payload = copyEnvelope(roleOrigin, "forged");
      expect(await dropsOf(taken.frame, payload)).toEqual({});
      expect(await dropsOf(without(next.frame, FRAME_HEADER), payload)).toEqual({
        forbidden_header: 1,
      });
      expect(await dropsOf(without(next.frame, NATS_LAST_SEQUENCE_HEADER), payload)).toEqual({
        missing_header: 1,
      });
      expect(await dropsOf(next.frame, payload)).toEqual({});
      const after = await storeCopy(cluster, harness, SERVICE, { label: "after" });
      await until("the copy after them delivered", () => shown(host, SERVICE.sid).length === 5);
      expect(shown(host, SERVICE.sid)).toEqual([
        copy.digest,
        withheld.digest,
        taken.digest,
        next.digest,
        after.digest,
      ]);
      // No frame broke the pending read's chain, which would have asked again.
      expect(service.requestsOf("catchup", SERVICE)).toHaveLength(1);
    });

    test("(4b) a catch-up chain missing its middle frame asks again from the durable cursor under a new id, and every copy reaches the host once in order", async () => {
      const copies = [];
      for (const label of ["one", "two", "three"]) {
        copies.push(await storeCopy(cluster, harness, MIDDLE, { label }));
      }
      // The first read's frame of the middle copy is lost on its way.
      const gate = connectionGate();
      gate.dropFrame(copies[1]?.seq ?? 0);
      const { host, session } = await begin(MIDDLE, {
        servers: [serverOf(harness)],
        gate,
      });
      await until("every copy delivered", () => shown(host, MIDDLE.sid).length === 3);
      expect(shown(host, MIDDLE.sid)).toEqual(copies.map((copy) => copy.digest));
      expect(gate.droppedFrames).toEqual([copies[1]?.seq]);
      const reads = service.requestsOf("catchup", MIDDLE);
      expect(reads.length).toBeGreaterThanOrEqual(2);
      expect(new Set(reads.map((read) => read.requestId)).size).toBe(reads.length);
      // A registered context reads its merged view, whose cursor is read_seq.
      const second = reads[1]?.body as { readonly read_seq: number };
      expect(second.read_seq).toBeLessThanOrEqual(copies[0]?.seq ?? 0);
      expect(session.counters().frames.broken_chain).toBe(1);
    });

    test("(4c) a catch-up chain missing its last frame asks again from the durable cursor under a new id", async () => {
      const copies: StoredCopy[] = [];
      for (const label of ["one", "two", "three"]) {
        copies.push(await storeCopy(cluster, harness, LAST, { label }));
      }
      // The first read's last frame is the registration's marker, after the copies: the gate holds
      // the tail answer until the marker is stored, and loses that read's frame of it on its way.
      const gate = connectionGate();
      gate.holdAnswer("tail");
      // The host holds copy three's handling until the read is asked again: the durable cursor then
      // stands below the last frame the session took, however many handle calls it has out, and the
      // second read's start tells the two apart.
      const third = Promise.withResolvers<void>();
      const { host } = await begin(LAST, {
        servers: [serverOf(harness)],
        gate,
        beforeHandle: async (copy) => {
          if (copy.publicationDigest === copies[2]?.digest) await third.promise;
        },
      });
      const marker = await markerOf(LAST);
      gate.dropFrame(marker);
      await until("the held tail answer", () => gate.heldAnswers("tail") === 1);
      gate.releaseAnswers("tail");
      const reads = await until("the read asked again", () => {
        const requests = service.requestsOf("catchup", LAST);
        return requests.length >= 2 && requests;
      });
      third.resolve();
      await until("every copy delivered", () => shown(host, LAST.sid).length === 3);
      expect(shown(host, LAST.sid)).toEqual(copies.map((copy) => copy.digest));
      expect(gate.droppedFrames).toEqual([marker]);
      expect(new Set(reads.map((read) => read.requestId)).size).toBe(reads.length);
      const second = reads[1]?.body as { readonly read_seq: number };
      expect(second.read_seq).toBeLessThanOrEqual(copies[1]?.seq ?? 0);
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
      await until(
        "the context's first read",
        () => service.requestsOf("catchup", ROLES).length > 0
      );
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
          max_frames: ROLE_PAGE.frames,
          max_bytes: ROLE_PAGE.bytes,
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

    test("(5) a frame naming an identity the session does not hold starts one tail read, is dropped and counted after its answer names the held identity, and valid frames then reach the host", async () => {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const session = await settled(
        "the native session's start",
        startSession({ cluster, user: OTHER, clock, host })
      );
      sessions.push(session);
      // The rig stores the registration's marker as fan-out does, after the service commits it, so
      // the first copy is stored above it.
      await until("the registration's marker", () => service.markersOf(OTHER).length > 0);
      const first = await storeCopy(cluster, harness, OTHER, { label: "first" });
      await until("the first copy delivered", () => shown(host, OTHER.sid).length === 1);
      const tails = service.requestsOf("tail", OTHER).length;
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
      await until(
        "the wrong identity dropped",
        () => session.counters().frames.other_identity === 1
      );
      const valid = [];
      for (const label of ["valid one", "valid two"]) {
        valid.push(await storeCopy(cluster, harness, OTHER, { label }));
      }
      await until("the valid frames delivered", () => shown(host, OTHER.sid).length === 3);
      expect(shown(host, OTHER.sid)).toEqual([first.digest, ...valid.map((copy) => copy.digest)]);
      expect(service.requestsOf("tail", OTHER).length).toBe(tails + 1);
    });

    // Last: it replaces the stream every row above stores in.
    test("(3) a replaced ENVOY_MAILBOXES with no stream_replaced marker: the new identity's frame starts a tail read, the stream_replaced path comes first, and the reused-sequence copy reaches the host before the later one", async () => {
      // The session's reads wait on its connection from the replace until the new stream holds
      // every copy: a read of the new stream that comes before its copies are stored can run on
      // the service until its read bound, holding the context's subject of the queue all that
      // while.
      const gate = connectionGate();
      const { clock, host } = await begin(REPLACED, { gate });
      // The old position: a copy above the sequences the new stream reuses below.
      for (let i = 0; i < 3; i += 1)
        await storeCopy(cluster, harness, FILLER, { label: `old ${i}` });
      const old = await storeCopy(cluster, harness, REPLACED, { label: "old" });
      await until("the old copy delivered", () => shown(host, REPLACED.sid).length === 1);
      await requestsAnswered(clock, periods);
      const tails = service.requestsOf("tail", REPLACED).length;
      gate.hold("catchup");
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
      gate.release("catchup");
      await until(
        "the new stream's copies delivered",
        () => shown(host, REPLACED.sid).length === 4
      );
      expect(shown(host, REPLACED.sid)).toEqual([
        old.digest,
        reused.digest,
        atOld.digest,
        later.digest,
      ]);
      expect(service.requestsOf("tail", REPLACED).length).toBeGreaterThan(tails);
      const gaps = host
        .events()
        .filter((event) => event.item === "gap" && event.step === "effect")
        .map((event) => event.key);
      const mailbox = sessionMailboxSubject(REPLACED.sid, REPLACED.ctx);
      const identity = await cluster.mailboxStreamId();
      expect(gaps).toEqual([
        `stream ${mailbox} ${identity} stream_replaced`,
        // The position accounts for nothing of the new stream, so the service's read of it carries
        // a retention gap from its first sequence on the frame of its first copy.
        `session ${mailbox} ${identity} retention 1`,
      ]);
      // The gaps came before the first copy of the new stream.
      const steps = host.events().filter((event) => event.step === "effect");
      expect(steps.map((event) => event.item)).toEqual([
        "copy",
        "gap",
        "gap",
        "copy",
        "copy",
        "copy",
      ]);
    });
  }
);
