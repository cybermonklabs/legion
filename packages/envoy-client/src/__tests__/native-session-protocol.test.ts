import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import {
  AGENT_INPUT_REFUSED,
  AGENT_STREAM_PROTOCOL,
  agentInputSubject,
  agentStreamControlSubject,
  agentSubject,
  buildServiceFrame,
  type CatchupWireTypes,
  ENVOY_MAILBOXES_STREAM,
  encodeCatchup,
  NATS_TTL_HEADER,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionReplyPrefix,
  sessionServiceSubject,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import type { Msg, NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  msgHeaders,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import { rolePlaceholderReads } from "../../test/native/role-placeholder-reads";
import { type RoleStandIn, roleStandIn } from "../../test/native/role-stand-in";
import {
  copyHeaders,
  PROJECT,
  readPosition,
  republishedHeaders,
  requestsAnswered,
  sessionUser,
  startSession,
  storeCopy,
  watchPosition,
} from "../../test/native/session-harness";
import { NATS_START_HOOK_MS, NATS_STOP_HOOK_MS, natsHookDeadline } from "../../test/nats-server";
import { nativePeriods } from "../native/clock";
import type { NativeCopy, NativeHost } from "../native/host";
import { randomId128 } from "../native/ids";
import type { AgentStreamControl, NativeSession } from "../native/session";

// libs-v-protocol's cases that the session I/O reaches, on the three-server cluster with the
// catch-up stand-in and a host whose durable record is a file. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-session-protocol.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-host");

const ORDER = sessionUser("sess-protocol-order");
const STREAMS = sessionUser("sess-protocol-streams");
const INJECTED = sessionUser("sess-protocol-injected");
const CONTROLS = sessionUser("sess-protocol-controls");
const REPAIR = sessionUser("sess-protocol-repair");
const INPUT = sessionUser("sess-protocol-input");
const ROLE_INPUT = sessionUser("sess-protocol-role-input");
const RETIRED = sessionUser("sess-protocol-retired");
const UNKNOWN = sessionUser("sess-protocol-unknown");
const PENDING = sessionUser("sess-protocol-pending");
const ROLE = "reviewer";

/** The teardown's room for the stand-ins' drains and the connections' closes, before the stop. */
const CLOSE_MS = 5_000;
const START_MS = 1_800_000_000_000;

/** The publication digests the host showed for `sid`, in the order it showed them. */
function shown(host: HostStandIn, sid: string): string[] {
  return host
    .events()
    .filter((event) => event.session === sid && event.item === "copy" && event.step === "effect")
    .map((event) => event.key);
}

/** The gaps the host showed for `sid`, by their record keys. */
function gapsShown(host: HostStandIn, sid: string): string[] {
  return host
    .events()
    .filter((event) => event.session === sid && event.item === "gap" && event.step === "effect")
    .map((event) => event.key);
}

/** A host that records each copy it is handed beside the stand-in's durable record. */
function recording(host: HostStandIn): {
  readonly host: NativeHost;
  readonly copies: NativeCopy[];
} {
  const copies: NativeCopy[] = [];
  return {
    copies,
    host: {
      handle: (copy) => {
        copies.push(copy);
        return host.handle(copy);
      },
      reportGap: (gap) => host.reportGap(gap),
      follows: () => host.follows(),
    },
  };
}

describe.skipIf(!nativeClusterEnabled)("the native session's protocol cases", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [
      ORDER,
      STREAMS,
      INJECTED,
      CONTROLS,
      REPAIR,
      INPUT,
      ROLE_INPUT,
      RETIRED,
      UNKNOWN,
      PENDING,
    ],
  });
  const periods = nativePeriods();
  const open: NatsConnection[] = [];
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  let roles: RoleStandIn | undefined;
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
      lease: { kind: "held", sid: ROLE_INPUT.sid, ctx: ROLE_INPUT.ctx, generation: 1n, epoch: 1n },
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

  /** A session of `user` on a driven clock and a host of its own, closed by the teardown. */
  async function begin(
    user: NativeSessionUser,
    options: { readonly host?: NativeHost; readonly controls?: AgentStreamControl[] } = {}
  ) {
    const clock = drivenClock(START_MS);
    const stand = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
    const session = await startSession({
      cluster,
      user,
      clock,
      host: options.host ?? stand,
      periods,
      ...(options.controls === undefined ? {} : { controls: options.controls }),
    });
    sessions.push(session);
    return { clock, host: stand, session };
  }

  /** The requests of `verb` the stand-in received from `user`'s context. */
  function requests(verb: string, user: NativeSessionUser) {
    return catchup.requests.filter(
      (record) => record.verb === verb && record.sid === user.sid && record.ctx === user.ctx
    );
  }

  /** Waits until the context's first read is answered and the host handled what it returned. */
  async function caughtUp(user: NativeSessionUser, host: HostStandIn, copies: number) {
    await until("the context's first read", () => requests("catchup", user).length > 0);
    await until(`${copies} copies handled`, () => shown(host, user.sid).length === copies);
  }

  /** A connection as `user`'s session account user, beside the library's own. */
  async function sessionConnection(user: NativeSessionUser): Promise<NatsConnection> {
    const connection = await cluster.connectSession(user.sid, user.ctx);
    open.push(connection);
    return connection;
  }

  test("genuine republished frames reach the host once each in stored order, each carrying Nats-TTL, and the position moves only after each is handled", async () => {
    const first = await storeCopy(cluster, harness, ORDER, { label: "first" });
    const stand = hostStandIn({ directory: hostDirectory() });
    // The host's handling of the third copy waits until the test lets it go on.
    const third = Promise.withResolvers<void>();
    let thirdCalled = false;
    const label = (copy: NativeCopy) => JSON.parse(new TextDecoder().decode(copy.envelope)).label;
    const host: NativeHost = {
      handle: async (copy) => {
        if (label(copy) === "third") {
          thirdCalled = true;
          await third.promise;
        }
        return stand.handle(copy);
      },
      reportGap: (gap) => stand.reportGap(gap),
      follows: () => stand.follows(),
    };
    const { session } = await begin(ORDER, { host });
    await caughtUp(ORDER, stand, 1);
    const second = await storeCopy(cluster, harness, ORDER, { label: "second" });
    const thirdCopy = await storeCopy(cluster, harness, ORDER, { label: "third" });
    await until("the third copy given to the host", () => thirdCalled);
    // The second copy's write was durable before the third copy reached the host, and the record
    // names the second copy while the third one's handling waits.
    const waiting = await until("the position at the second copy", async () => {
      const read = await readPosition(harness, ORDER);
      return read?.position.mailbox_seq === second.seq ? read.position : undefined;
    });
    expect(waiting.outcome).toBe("handled");
    third.resolve();
    await until("the republished copies handled", () => shown(stand, ORDER.sid).length === 3);
    expect(shown(stand, ORDER.sid)).toEqual([first.digest, second.digest, thirdCopy.digest]);
    const position = await until("the position at the third copy", async () => {
      const read = await readPosition(harness, ORDER);
      return read?.position.mailbox_seq === thirdCopy.seq ? read.position : undefined;
    });
    expect(position).toMatchObject({ outcome: "handled", read_seq: thirdCopy.seq, repeats: 0 });
    // A republish keeps the stored copy's Nats-TTL; none was dropped for it.
    expect(session.counters().frames).toMatchObject({ forbidden_header: 0, wrong_stream: 0 });
  });

  test("an otherwise valid frame naming ENVOY_NOTIFICATIONS and a service frame carrying Nats-TTL are dropped and counted, and the genuine republish after them is taken", async () => {
    const before = await storeCopy(cluster, harness, STREAMS, { label: "before" });
    const { host, session } = await begin(STREAMS);
    await caughtUp(STREAMS, host, 1);
    const mailbox = sessionMailboxSubject(STREAMS.sid, STREAMS.ctx);
    const live = sessionLiveSubject(STREAMS.sid, STREAMS.ctx);
    // A copy no stream stored, after the handled one, under the source stream's name: taken, it
    // would reach the host and pass the position.
    const forged = await copyHeaders(cluster, STREAMS, { label: "forged" });
    harness.publish(live, new TextEncoder().encode('{"label":"forged"}'), {
      headers: msgHeaders(
        republishedHeaders(forged.headers, {
          mailbox,
          seq: BigInt(before.seq + 1_000),
          last: BigInt(before.seq),
          stream: NOTIFICATIONS_STREAM,
        })
      ),
    });
    // The same forged copy as a catch-up frame, which may carry no Nats-TTL.
    const service = buildServiceFrame({
      kind: "catchup",
      stored: {
        subject: mailbox,
        sequence: BigInt(before.seq + 1_001),
        storedAtNs: 1_800_000_000_000_000_000n,
        headers: forged.headers,
      },
      readStreamId: await cluster.mailboxStreamId(),
      requestId: randomId128(),
      lastSequence: BigInt(before.seq),
    });
    if (!service.ok) throw new Error(`the contracts refused the frame: ${service.refusal.reason}`);
    harness.publish(live, new TextEncoder().encode('{"label":"forged"}'), {
      headers: msgHeaders([...service.value, [NATS_TTL_HEADER, "72h"]]),
    });
    const after = await storeCopy(cluster, harness, STREAMS, { label: "after" });
    await until("the genuine republish handled", () => shown(host, STREAMS.sid).length === 2);
    expect(shown(host, STREAMS.sid)).toEqual([before.digest, after.digest]);
    expect(session.counters().frames).toMatchObject({ wrong_stream: 1, forbidden_header: 1 });
    expect(ENVOY_MAILBOXES_STREAM).not.toBe(NOTIFICATIONS_STREAM);
  });

  test("headerless PubAcks aimed at the live subject, an inbox token and the agent-stream control subject are dropped and counted, as are answers of another type or request id", async () => {
    const controls: AgentStreamControl[] = [];
    const { clock, host, session } = await begin(INJECTED, { controls });
    await until("the context's first read", () => requests("catchup", INJECTED).length > 0);
    const injector = await sessionConnection(INJECTED);
    // The library's inbox token, read from the answers the stand-in sends it.
    const replies: string[] = [];
    injector.subscribe(`${sessionReplyPrefix(INJECTED.sid, INJECTED.ctx)}.>`, {
      callback: (error, message) => {
        if (error === null) replies.push(message.subject);
      },
    });
    await settled("the injector's subscription", injector.flush());
    // A heartbeat that fired the wait of a request still out would count its late answer too.
    await requestsAnswered(clock, periods);
    clock.advance(periods.heartbeatMs);
    const seen = await until("an answer to the library's heartbeat", () => replies[0]);
    const inboxToken = seen.split(".").slice(0, -1).join(".");
    // A presence put of the session's own grant, its PubAck aimed elsewhere.
    const put = `$KV.envoy_presence.${INJECTED.sid}.injected`;
    for (const reply of [
      sessionLiveSubject(INJECTED.sid, INJECTED.ctx),
      agentStreamControlSubject(INJECTED.sid),
      `${inboxToken}.${randomId128()}`,
      seen,
    ]) {
      injector.publish(put, "{}", { reply });
    }
    await until("each PubAck counted", () => {
      const counted = session.counters();
      return (
        counted.frames.not_a_frame === 1 &&
        counted.control.replyless_not_watch === 1 &&
        counted.inbox.no_pending_request === 2
      );
    });

    // A responder ahead of the held stand-in: the export takes one answer per request, so each
    // pending tail check gets the forged answer alone.
    const forged: string[] = [];
    const responder = harness.subscribe(sessionServiceSubject("tail", INJECTED.sid, INJECTED.ctx), {
      callback: (error, message: Msg) => {
        if (error !== null || message.reply === undefined) return;
        const asked = JSON.parse(message.string()) as CatchupWireTypes["CatchupTailRequest"];
        if (forged.length === 0) {
          message.respond('{"stream":"KV_envoy_presence","seq":1}');
          forged.push("pub-ack");
        } else if (forged.length === 1) {
          const answer = encodeCatchup("CatchupTailAnswer", {
            request_id: asked.request_id.replace(/^./, (c) => (c === "0" ? "1" : "0")),
            refusal: { code: "unknown" },
          });
          message.respond(answer);
          forged.push("wrong-id");
        }
      },
    });
    await settled("the responder's subscription", harness.flush());
    catchup.hold("tail", 2);
    clock.advance(periods.heartbeatMs);
    await until(
      "the PubAck answer dropped",
      () => session.counters().inbox.undecodable_answer === 1
    );
    clock.advance(periods.heartbeatMs);
    await until("the other id dropped", () => session.counters().inbox.wrong_request_id === 1);
    responder.unsubscribe();
    catchup.release("tail");
    // Neither forged answer re-registered the context nor reached the host.
    expect(requests("register", INJECTED)).toHaveLength(1);
    expect(host.events()).toEqual([]);
    expect(controls).toEqual([]);
  });

  test("a replyless watch and a replay with a reply reach the host's control callback, and a replyless replay is dropped", async () => {
    const controls: AgentStreamControl[] = [];
    const { session } = await begin(CONTROLS, {
      controls,
    });
    const control = agentStreamControlSubject(CONTROLS.sid);
    harness.publish(control, JSON.stringify({ v: AGENT_STREAM_PROTOCOL, type: "replay" }));
    harness.publish(control, JSON.stringify({ v: AGENT_STREAM_PROTOCOL, type: "watch" }));
    await until("the watch", () => controls.length === 1);
    const replay = harness.request(
      control,
      JSON.stringify({ v: AGENT_STREAM_PROTOCOL, type: "replay" }),
      { timeout: 30_000 }
    );
    const asked = await until("the replay", () =>
      controls.length === 2 ? controls[1] : undefined
    );
    if (asked.type !== "replay") throw new Error(`the second control is a ${asked.type}`);
    asked.respond("replayed");
    expect((await settled("the replay's answer", replay)).string()).toBe("replayed");
    expect(controls.map((each) => each.type)).toEqual(["watch", "replay"]);
    expect(session.counters().control).toEqual({
      not_json: 0,
      replyless_not_watch: 1,
      request_not_decoded: 0,
    });
  });

  test("the heartbeat's tail check repairs a lost last republish", async () => {
    const first = await storeCopy(cluster, harness, REPAIR, { label: "first" });
    const { clock, host } = await begin(REPAIR);
    await caughtUp(REPAIR, host, 1);
    await until("the first copy's position", async () => {
      const read = await readPosition(harness, REPAIR);
      return read?.position.mailbox_seq === first.seq;
    });
    // The stream republishes nothing while the copy is stored: its republish is lost.
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const { republish } = (await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).config;
    await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish: undefined });
    const lost = await storeCopy(cluster, harness, REPAIR, { label: "lost" });
    await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish });
    const reads = requests("catchup", REPAIR).length;
    expect(shown(host, REPAIR.sid)).toEqual([first.digest]);
    clock.advance(periods.heartbeatMs);
    await until("the lost copy handled", () => shown(host, REPAIR.sid).length === 2);
    expect(shown(host, REPAIR.sid)).toEqual([first.digest, lost.digest]);
    expect(requests("catchup", REPAIR).length).toBe(reads + 1);
  });

  test("agent-input family copies: this session's reaches the host parsed, a peer message naming an instruction is ordinary input, and each planted one is refused, dead-lettered before the position passes it", async () => {
    const stand = hostStandIn({ directory: hostDirectory() });
    const recorder = recording(stand);
    const family = (session: string) => agentInputSubject("infra", session, "instruction");
    const own = await storeCopy(cluster, harness, INPUT, {
      label: "own",
      originSubject: family(INPUT.sid),
    });
    const peer = await storeCopy(cluster, harness, INPUT, {
      label: "peer",
      originSubject: agentSubject(PROJECT, INPUT.sid),
      envelope: new TextEncoder().encode(
        JSON.stringify({ kind: "instruction", origin_subject: family(INPUT.sid) })
      ),
    });
    const planted = [
      { label: "other session", originSubject: family("sess-someone-else"), case: "other_session" },
      {
        label: "project mismatch",
        originSubject: family(INPUT.sid),
        originProject: "OPS",
        case: "project_mismatch",
      },
      {
        label: "version 2",
        originSubject: `notifications.legion.infra.input.v2.${INPUT.sid}.instruction`,
        case: "unsupported_version_or_kind",
      },
      {
        label: "unknown kind",
        originSubject: `notifications.legion.infra.input.v1.${INPUT.sid}.bogus`,
        case: "unsupported_version_or_kind",
      },
      {
        label: "wrong token count",
        originSubject: `notifications.legion.infra.input.v1.${INPUT.sid}`,
        case: "malformed",
      },
    ] as const;
    const refused = [];
    for (const each of planted) {
      refused.push(await storeCopy(cluster, harness, INPUT, each));
    }
    const last = await storeCopy(cluster, harness, INPUT, { label: "last" });
    catchup.hold("deadletter");
    // The read's accounted writes follow the last copy's: the row reads that copy's own write.
    const watch = await watchPosition(harness, INPUT);
    try {
      const clock: DrivenClock = drivenClock(START_MS);
      const session = await startSession({
        cluster,
        user: INPUT,
        clock,
        host: recorder.host,
        periods,
      });
      sessions.push(session);
      await until("the first dead letter sent", () => requests("deadletter", INPUT).length === 1);
      expect(shown(stand, INPUT.sid)).toEqual([own.digest, peer.digest]);
      // The position waits on the dead letter: it holds the peer copy, not the refused one.
      const waiting = await until("the position at the peer copy", async () => {
        const read = await readPosition(harness, INPUT);
        return read?.position.mailbox_seq === peer.seq ? read.position : undefined;
      });
      expect(waiting.outcome).toBe("handled");
      catchup.release("deadletter");
      await until("the last copy handled", () => shown(stand, INPUT.sid).length === 3);
      expect(shown(stand, INPUT.sid)).toEqual([own.digest, peer.digest, last.digest]);
      expect(recorder.copies.map((copy) => copy.origin)).toEqual([
        {
          subject: family(INPUT.sid),
          project: PROJECT,
          agentInput: {
            token: "infra",
            project: PROJECT,
            session: INPUT.sid,
            kind: "instruction",
            version: "v1",
          },
        },
        { subject: agentSubject(PROJECT, INPUT.sid), project: PROJECT },
        { subject: agentSubject(PROJECT, INPUT.sid), project: PROJECT },
      ]);
      expect(requests("deadletter", INPUT).map((record) => record.request)).toEqual(
        refused.map((copy, index) => ({
          request_id: expect.any(String),
          mailbox_seq: copy.seq,
          reason: AGENT_INPUT_REFUSED,
          detail: planted[index]?.case,
        }))
      );
      expect(session.counters().refused).toMatchObject({
        other_session: 1,
        project_mismatch: 1,
        unsupported_version_or_kind: 2,
        malformed: 1,
        role_mailbox: 0,
      });
      const position = await until("the last copy's write", () =>
        watch.writes.find((write) => write.mailbox_seq === last.seq)
      );
      expect(position.outcome).toBe("handled");
    } finally {
      watch.stop();
    }
  });

  test("an agent-input family copy in a held role's mailbox reaches no host callback and goes to the role service as a refusal receipt, never as a catch-up dead letter, ahead of the next copy's receipt", async () => {
    const stand = hostStandIn({ directory: hostDirectory() });
    const recorder = recording(stand);
    const clock = drivenClock(START_MS);
    const stand_ = roles as RoleStandIn;
    const session = await startSession({
      cluster,
      user: ROLE_INPUT,
      clock,
      host: recorder.host,
      periods,
      roleReads: rolePlaceholderReads(ROLE_INPUT.sid, [stand_]),
    });
    sessions.push(session);
    await until("the context's first read", () => requests("catchup", ROLE_INPUT).length > 0);
    const planted = await stand_.storeCopy({
      originSubject: agentInputSubject("infra", ROLE_INPUT.sid, "instruction"),
      sender: "sender-session",
      publicationId: randomId128(),
      originProject: PROJECT,
      envelope: new TextEncoder().encode('{"label":"role family"}'),
    });
    const ordinary = await stand_.storeCopy({
      originSubject: `notifications.role.${PROJECT}.${ROLE}`,
      sender: "sender-session",
      publicationId: randomId128(),
      originProject: PROJECT,
      envelope: new TextEncoder().encode('{"label":"role mail"}'),
    });
    stand_.setPosition(planted.predecessor);
    session.holdRole({
      project: PROJECT,
      role: ROLE,
      pair: { holder_generation: 1n, holder_epoch: 1n },
    });
    await stand_.sendFrame(planted.sequence);
    await stand_.sendFrame(ordinary.sequence);
    await until("the role mail handled", () => recorder.copies.length === 1);
    expect(recorder.copies[0]?.mailbox.sequence).toBe(ordinary.sequence);
    await until("both receipts committed", () => session.counters().receipts.completed === 2);
    expect(stand_.receipts.map((receipt) => receipt.request)).toEqual([
      {
        role: ROLE,
        project: PROJECT,
        receipt_seq: planted.sequence,
        holder_generation: 1n,
        holder_epoch: 1n,
        refusal: { reason: AGENT_INPUT_REFUSED, detail: "role_mailbox" },
      },
      {
        role: ROLE,
        project: PROJECT,
        receipt_seq: ordinary.sequence,
        holder_generation: 1n,
        holder_epoch: 1n,
      },
    ]);
    expect(stand_.position).toBe(ordinary.sequence);
    expect(requests("deadletter", ROLE_INPUT)).toEqual([]);
    expect(session.counters().refused.role_mailbox).toBe(1);
  });

  test("a tail check answering retired or unknown registers the context again with the host's follows and reports one gap of each kind", async () => {
    const retired = await begin(RETIRED);
    const unknown = await begin(UNKNOWN);
    for (const user of [RETIRED, UNKNOWN]) {
      await until("the context's first read", () => requests("catchup", user).length > 0);
    }
    const follows = [agentSubject(PROJECT, "sess-followed")];
    retired.host.setFollows(follows);
    unknown.host.setFollows(follows);
    catchup.tailState(RETIRED.sid, RETIRED.ctx, { state: "retired", retirementSeq: 7 });
    catchup.tailState(UNKNOWN.sid, UNKNOWN.ctx, { state: "unknown" });
    retired.clock.advance(periods.heartbeatMs);
    unknown.clock.advance(periods.heartbeatMs);
    for (const [user, host, gap] of [
      [RETIRED, retired.host, "context context_retired 7"],
      [UNKNOWN, unknown.host, "context context_unknown"],
    ] as const) {
      await until("the context registered again", () => requests("register", user).length === 2);
      expect(requests("register", user)[1]?.request).toMatchObject({ topics: follows });
      await until("the context gap shown", () => gapsShown(host, user.sid).length === 1);
      expect(gapsShown(host, user.sid)).toEqual([gap]);
    }
    // A later check, of the registered context, reports nothing more: the start's check, the
    // retired or unknown one and the registration's own came before it.
    retired.clock.advance(periods.heartbeatMs);
    unknown.clock.advance(periods.heartbeatMs);
    for (const user of [RETIRED, UNKNOWN]) {
      await until("the next heartbeat's tail check", () => requests("tail", user).length === 4);
    }
    expect(gapsShown(retired.host, RETIRED.sid)).toHaveLength(1);
    expect(gapsShown(unknown.host, UNKNOWN.sid)).toHaveLength(1);
    expect(requests("register", RETIRED)).toHaveLength(2);
    expect(requests("register", UNKNOWN)).toHaveLength(2);
  });

  test("a registration answered transfer_pending twice is sent again after each interval with no gap and no delivery, then admitted and its mail delivered", async () => {
    const copy = await storeCopy(cluster, harness, PENDING, { label: "pending" });
    const retryAfterMs = 5_000;
    catchup.refuse("register", { code: "transfer_pending", retry_after_ms: retryAfterMs }, 2);
    const { clock, host } = await begin(PENDING);
    await until("the first registration", () => requests("register", PENDING).length === 1);
    clock.advance(retryAfterMs - 1);
    expect(requests("register", PENDING)).toHaveLength(1);
    clock.advance(1);
    await until("the second registration", () => requests("register", PENDING).length === 2);
    expect(host.events()).toEqual([]);
    clock.advance(retryAfterMs);
    await until("the copy delivered", () => shown(host, PENDING.sid).length === 1);
    expect(shown(host, PENDING.sid)).toEqual([copy.digest]);
    const registrations = requests("register", PENDING).map((record) => record.request?.request_id);
    expect(registrations).toHaveLength(3);
    // One registration, sent again as itself.
    expect(new Set(registrations).size).toBe(1);
    expect(gapsShown(host, PENDING.sid)).toEqual([]);
    // Nothing reached the host before the admitted registration.
    expect(host.events().every((event) => event.at >= START_MS + 2 * retryAfterMs)).toBe(true);
  });
});
