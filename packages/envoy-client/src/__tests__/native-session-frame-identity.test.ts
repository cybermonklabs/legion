import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  buildRoleCopyHeader,
  buildServiceFrame,
  FRAME_HEADER,
  msgIdPublicationId,
  NATS_LAST_SEQUENCE_HEADER,
  publicationDigest,
  roleMailboxSubject,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  msgHeaders,
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import { type RoleStandIn, roleStandIn } from "../../test/native/role-stand-in";
import {
  copyHeaders,
  PROJECT,
  readPosition,
  republishedHeaders,
  sessionUser,
  startSession,
  storeCopy,
} from "../../test/native/session-harness";
import { NATS_START_HOOK_MS, NATS_STOP_HOOK_MS, natsHookDeadline } from "../../test/nats-server";
import { startStallProxy } from "../../test/stall-proxy";
import { type NativePeriods, nativePeriods } from "../native/clock";
import { randomId128 } from "../native/ids";
import type { NativeRoleReads, RoleCatchupRequest } from "../native/roles";
import type { AgentStreamControl, NativeSession } from "../native/session";

// libs-v-frame-identity's six cases on the three-server cluster, with the catch-up and role
// stand-ins built on the contracts' frame builder. Run it alone:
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

const CLOSE_MS = 5_000;
const START_MS = 1_800_000_000_000;

function shown(host: HostStandIn, sid: string): string[] {
  return host
    .events()
    .filter((event) => event.session === sid && event.item === "copy" && event.step === "effect")
    .map((event) => event.key);
}

describe.skipIf(!nativeClusterEnabled)("the native session's frame identity cases", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [FIRST, RECONNECT, SERVICE, MIDDLE, LAST, OTHER, ROLES, REPLACED],
  });
  const periods = nativePeriods();
  const open: NatsConnection[] = [];
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  let roles: RoleStandIn;
  const STOP_HOOK_MS = CLOSE_MS + NATS_STOP_HOOK_MS;

  beforeAll(async () => {
    const deadline = natsHookDeadline(NATS_START_HOOK_MS);
    await cluster.start(deadline);
    const store = async (user: "harness" | "catchup" | "roles") => {
      const connection = await cluster.connectStore(user, {
        timeout: Math.max(1, deadline - performance.now()),
      });
      open.push(connection);
      return connection;
    };
    harness = await store("harness");
    catchup = await catchupStandIn({ connection: await store("catchup") });
    roles = await roleStandIn({
      connection: await store("roles"),
      project: PROJECT,
      role: ROLE,
      lease: { kind: "held", sid: ROLES.sid, ctx: ROLES.ctx, generation: 1n, epoch: 1n },
    });
  }, NATS_START_HOOK_MS);

  afterEach(async () => {
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  afterAll(async () => {
    const deadline = natsHookDeadline(STOP_HOOK_MS);
    await Promise.all(sessions.splice(0).map((session) => session.close()));
    await Promise.all([catchup?.close(), roles?.close()]).catch(() => {});
    await Promise.all(open.map((connection) => connection.close().catch(() => {})));
    await cluster.stop(deadline);
  }, STOP_HOOK_MS);

  async function begin(
    user: NativeSessionUser,
    options: {
      readonly servers?: readonly string[];
      readonly controls?: AgentStreamControl[];
      readonly periods?: NativePeriods;
      readonly roleReads?: NativeRoleReads;
    } = {}
  ) {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const session = await startSession({
      cluster,
      user,
      clock,
      host,
      periods: options.periods ?? periods,
      ...(options.controls === undefined ? {} : { controls: options.controls }),
      ...(options.servers === undefined ? {} : { servers: options.servers }),
      ...(options.roleReads === undefined ? {} : { roleReads: options.roleReads }),
    });
    sessions.push(session);
    return { clock, host, session };
  }

  function requests(verb: string, user: NativeSessionUser) {
    return catchup.requests.filter(
      (record) => record.verb === verb && record.sid === user.sid && record.ctx === user.ctx
    );
  }

  /** Waits until the session has taken every message sent to it before a `watch` sent now: the
   *  control subject's message comes after them on the session's one connection. */
  async function fence(user: NativeSessionUser, controls: AgentStreamControl[]): Promise<void> {
    const before = controls.length;
    harness.publish(
      agentStreamControlSubject(user.sid),
      JSON.stringify({ v: AGENT_STREAM_PROTOCOL, type: "watch" })
    );
    await until("the fence's watch", () => controls.length > before);
  }

  /** A connection of `user`'s session account user that receives its live subject. */
  async function observe(user: NativeSessionUser): Promise<string[]> {
    const connection = await cluster.connectSession(user.sid, user.ctx);
    open.push(connection);
    const seen: string[] = [];
    connection.subscribe(sessionLiveSubject(user.sid, user.ctx), {
      callback: (error, message) => {
        if (error === null) seen.push(message.subject);
      },
    });
    await settled("the observer's subscription", connection.flush());
    return seen;
  }

  test("(1) on first connect, live frames that arrive while the tail answer is held only wait: none is discarded, taken or delivered before it", async () => {
    const controls: AgentStreamControl[] = [];
    catchup.hold("tail");
    const seen = await observe(FIRST);
    const { host, session } = await begin(FIRST, { controls });
    await until("the held tail check", () => requests("tail", FIRST).length === 1);
    const copies = [];
    for (const label of ["one", "two", "three"]) {
      copies.push(await storeCopy(cluster, harness, FIRST, { label }));
    }
    // The registration's marker, which the stand-in stored as it answered, and the three copies.
    await until("the frames on the live subject", () => seen.length === 4);
    await fence(FIRST, controls);
    expect(host.events()).toEqual([]);
    expect(requests("catchup", FIRST)).toEqual([]);
    catchup.release("tail");
    await until("the frames delivered", () => shown(host, FIRST.sid).length === 3);
    expect(shown(host, FIRST.sid)).toEqual(copies.map((copy) => copy.digest));
    // The read after the tail answer brings the same copies again; those are repeats, after it.
    expect(session.counters().frames).toMatchObject({ other_identity: 0, buffer_full: 0 });
  });

  test("(2) after a reconnect, live frames wait for a tail answer asked on the new connection; a lost one is asked again once R has passed", async () => {
    const controls: AgentStreamControl[] = [];
    const urls = cluster.urls;
    // The session dials server 0 through a proxy whose close cuts its connection, and then moves
    // to server 1: a reconnect that leaves the cluster itself untouched.
    const proxy = await startStallProxy((urls[0] as string).replace(/^nats:\/\//, ""));
    // No heartbeat within R, so only the lost answer's own wait asks the tail again.
    const answerWaitMs = periods.catchupAnswerWaitMs;
    const slow = nativePeriods({ heartbeatMs: 2 * answerWaitMs });
    const { clock, host, session } = await begin(RECONNECT, {
      controls,
      servers: [proxy.url, urls[1] as string],
      periods: slow,
    });
    const before = await storeCopy(cluster, harness, RECONNECT, { label: "before" });
    await until("the first copy delivered", () => shown(host, RECONNECT.sid).length === 1);
    await until("the first copy's position", async () => {
      const read = await readPosition(harness, RECONNECT);
      return read?.position.mailbox_seq === before.seq;
    });
    const tails = requests("tail", RECONNECT).length;
    // The tail check the reconnect asks gets no answer, as an answer lost on its way gets none.
    catchup.dropAnswer("tail");
    await proxy.close();
    await until(
      "the tail check after the reconnect",
      () => requests("tail", RECONNECT).length === tails + 1
    );
    const seen = await observe(RECONNECT);
    const after = [];
    for (const label of ["after one", "after two"]) {
      after.push(
        await until(`copy ${label} stored`, () =>
          storeCopy(cluster, harness, RECONNECT, { label }).catch(() => undefined)
        )
      );
    }
    await until("the frames on the live subject", () => seen.length === 2);
    await fence(RECONNECT, controls);
    expect(shown(host, RECONNECT.sid)).toEqual([before.digest]);
    clock.advance(answerWaitMs - 1);
    await fence(RECONNECT, controls);
    expect(shown(host, RECONNECT.sid)).toEqual([before.digest]);
    expect(requests("tail", RECONNECT)).toHaveLength(tails + 1);
    clock.advance(1);
    await until("the tail asked again", () => requests("tail", RECONNECT).length === tails + 2);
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
    const { host, session } = await begin(SERVICE, {
      roleReads: {
        catchup: async () => ({ type: "lost" }),
        committedPosition: async () => ({ type: "position", position: 4_999n }),
      },
    });
    await until("the copy delivered", () => shown(host, SERVICE.sid).length === 1);
    expect(requests("catchup", SERVICE).length).toBeGreaterThan(0);
    const mailbox = sessionMailboxSubject(SERVICE.sid, SERVICE.ctx);
    const live = sessionLiveSubject(SERVICE.sid, SERVICE.ctx);
    const identity = await cluster.mailboxStreamId();
    const forged = await copyHeaders(cluster, SERVICE, { label: "forged" });
    const catchupFrame = buildServiceFrame({
      kind: "catchup",
      stored: {
        subject: mailbox,
        sequence: BigInt(copy.seq + 1_000),
        storedAtNs: 1_800_000_000_000_000_000n,
        headers: forged.headers,
      },
      readStreamId: identity,
      requestId: randomId128(),
      lastSequence: BigInt(copy.seq),
    });
    // A role the session holds, whose frames the harness writes as the role service would.
    const auditor = "auditor";
    const roleMailbox = roleMailboxSubject(PROJECT, auditor);
    const roleOrigin = `notifications.role.${PROJECT}.${auditor}`;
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
    if (!catchupFrame.ok || !taken.ok || !unheaded.ok)
      throw new Error("the contracts refused a frame");
    session.holdRole({
      project: PROJECT,
      role: auditor,
      pair: { holder_generation: 1n, holder_epoch: 1n },
    });
    const payload = new TextEncoder().encode('{"label":"forged"}');
    harness.publish(live, payload, { headers: msgHeaders(taken.value) });
    harness.publish(live, payload, {
      headers: msgHeaders(catchupFrame.value.filter(([name]) => name !== FRAME_HEADER)),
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
    const reads = requests("catchup", MIDDLE).map((record) => record.request);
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
    const reads = requests("catchup", LAST).map((record) => record.request);
    expect(reads.length).toBeGreaterThanOrEqual(2);
    expect(new Set(reads.map((read) => read?.request_id)).size).toBe(reads.length);
    const second = reads[1] as { readonly read_seq: number };
    expect(second.read_seq).toBeLessThanOrEqual(copies[1]?.seq ?? 0);
  });

  test("(5) a frame naming an identity the session does not hold starts one tail read, is dropped and counted after its answer names the held identity, and valid frames then reach the host", async () => {
    const { host, session } = await begin(OTHER);
    const first = await storeCopy(cluster, harness, OTHER, { label: "first" });
    await until("the first copy delivered", () => shown(host, OTHER.sid).length === 1);
    const tails = requests("tail", OTHER).length;
    const forged = await copyHeaders(cluster, OTHER, { label: "other identity" });
    const otherIdentity = "y".repeat(32);
    harness.publish(
      sessionLiveSubject(OTHER.sid, OTHER.ctx),
      new TextEncoder().encode('{"label":"other identity"}'),
      {
        headers: msgHeaders(
          republishedHeaders(
            forged.headers.map(([name, value]) =>
              name === "Envoy-Mailbox-Stream-Id" ? [name, otherIdentity] : [name, value]
            ),
            {
              mailbox: sessionMailboxSubject(OTHER.sid, OTHER.ctx),
              seq: BigInt(first.seq + 1_000),
              last: BigInt(first.seq),
            }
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
    expect(requests("tail", OTHER).length).toBe(tails + 1);
  });

  test("(6) role copies 20 and 30 whose live frames come as 30 then 20 reach the host as 20 then 30", async () => {
    // The committed position is the earlier copy's predecessor; the role catch-up read the later
    // frame asks for is recorded and never answered, so only the live frames bring the copies.
    let committed = 0n;
    const roleReads: RoleCatchupRequest[] = [];
    const { host, session } = await begin(ROLES, {
      roleReads: {
        catchup: (request) => {
          roleReads.push(request);
          return new Promise(() => {});
        },
        committedPosition: async () => ({ type: "position", position: committed }),
      },
    });
    await until("the context's first read", () => requests("catchup", ROLES).length > 0);
    const origin = `notifications.role.${PROJECT}.${ROLE}`;
    const ids = [randomId128(), randomId128()] as const;
    const earlier = await roles.storeCopy({
      originSubject: origin,
      sender: "sender-session",
      publicationId: ids[0],
      originProject: PROJECT,
      envelope: new TextEncoder().encode('{"label":"20"}'),
    });
    const later = await roles.storeCopy({
      originSubject: origin,
      sender: "sender-session",
      publicationId: ids[1],
      originProject: PROJECT,
      envelope: new TextEncoder().encode('{"label":"30"}'),
    });
    expect(later.predecessor).toBe(earlier.sequence);
    committed = earlier.predecessor;
    session.holdRole({
      project: PROJECT,
      role: ROLE,
      pair: { holder_generation: 1n, holder_epoch: 1n },
    });
    await roles.sendFrame(later.sequence);
    await until("the later frame waiting on its predecessor", () => roleReads.length === 1);
    expect(roleReads).toEqual([{ project: PROJECT, role: ROLE, after: earlier.predecessor }]);
    await roles.sendFrame(earlier.sequence);
    await until("both role copies handled", () => shown(host, ROLES.sid).length === 2);
    expect(shown(host, ROLES.sid)).toEqual(
      ids.map((id) => publicationDigest("sender-session", msgIdPublicationId(id), origin))
    );
  });

  // Last: it replaces the stream every row above stores in.
  test("(3) a replaced ENVOY_MAILBOXES with no stream_replaced marker: the new identity's frame starts a tail read, the stream_replaced path comes first, and the reused-sequence copy reaches the host before the later one", async () => {
    const { host } = await begin(REPLACED);
    // The old position: a copy above the sequences the new stream reuses below.
    for (let i = 0; i < 3; i += 1) await storeCopy(cluster, harness, FILLER, { label: `old ${i}` });
    const old = await storeCopy(cluster, harness, REPLACED, { label: "old" });
    await until("the old copy delivered", () => shown(host, REPLACED.sid).length === 1);
    const tails = requests("tail", REPLACED).length;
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
    expect(requests("tail", REPLACED).length).toBeGreaterThan(tails);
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
