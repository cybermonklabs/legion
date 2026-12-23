import { afterEach, describe, expect, test } from "bun:test";
import {
  AGENT_STREAM_PROTOCOL,
  agentStreamControlSubject,
  agentSubject,
  roleSubject,
} from "@legion/contracts";
import {
  AGENT_INPUT_REFUSED,
  agentInputSubject,
  CATCHUP_REPLAY_HEADER,
  ENVOY_MAILBOXES_STREAM,
  encodeCatchup,
  FANOUT_COPY_TTL,
  NATS_TTL_HEADER,
  ORIGIN_SUBJECT_HEADER,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionReplyPrefix,
} from "@legion/contracts/envoy-native";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn, changeOf } from "../../test/native/catchup-stand-in";
import {
  msgHeaders,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  nativeClusterEnabled,
  publishFanout,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { catchupFrame, republished } from "../../test/native/frame-builders";
import { answered, type HostStandIn, hostStandIn, shown } from "../../test/native/host-stand-in";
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
  envelopeBody,
  fence,
  type Minter,
  observe,
  observedEach,
  PRESENCE,
  PROJECT,
  positionWhen,
  readPosition,
  requestsAnswered,
  START_MS,
  serverOf,
  sessionUser,
  startSession,
  storeCopy,
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import type { NativeCopy, NativeHost } from "../native/host";
import { randomId128 } from "../native/ids";
import { type AgentStreamControl, headerEntries, type NativeSession } from "../native/session";

// The native session's protocol on the three-server cluster, with the catch-up stand-in and a
// host whose durable record is a file: republished frames reach the host once each in stored
// order, the position moving after each; a frame of another stream, a forbidden header, an
// injected PubAck and an answer of another type or request id are dropped and counted, and so is
// a frame from another session's mailbox; the agent-stream controls; the heartbeat's repair of a
// lost republish; agent-input copies and copies whose body holds no envelope, refused before the
// position passes them; and the tail check answered retired or unknown and the registration
// answered transfer_pending. Run it alone:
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
const ENVELOPE = sessionUser("sess-protocol-envelope");
const ROLE_ENVELOPE = sessionUser("sess-protocol-role-envelope");
const FORMATS = sessionUser("sess-protocol-formats");
const ROLE_FORMAT = sessionUser("sess-protocol-role-format");
const REPLAY_FORMAT = sessionUser("sess-protocol-replay-format");
const ROLE_PARK = sessionUser("sess-protocol-role-park");
/** ROLE_PARK's predecessor: a mailbox of a session of the same principal, with no user of its
 *  own. */
const ROLE_PARK_PREDECESSOR = sessionUser("sess-protocol-role-park-predecessor");
const OWN_PARK = sessionUser("sess-protocol-own-park");
const RETIRED = sessionUser("sess-protocol-retired");
const UNKNOWN = sessionUser("sess-protocol-unknown");
const PENDING = sessionUser("sess-protocol-pending");
const FOREIGN = sessionUser("sess-protocol-foreign");
/** Another session, whose mailbox holds a copy that no frame to FOREIGN may carry. */
const STRANGER = sessionUser("sess-protocol-stranger");
const DUAL_ORIGIN = sessionUser("sess-protocol-dual-origin");
const ROLE = "reviewer";

/** The body of a copy of envelope format 2, which this library does not read. */
const FORMAT_TWO = new TextEncoder().encode(
  JSON.stringify({ format: 2, summary: { text: "a new shape" } })
);

/** The gaps the host showed for `sid`, by their record keys. */
function gapsShown(host: HostStandIn, sid: string): string[] {
  return host
    .events()
    .filter((event) => event.session === sid && event.item === "gap" && event.step === "effect")
    .map((event) => event.key);
}

/** A host that records each copy it is handed beside the stand-in's durable record. */
function recording(host: HostStandIn): {
  readonly host: NativeHost & Minter;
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
      waitsForNewerReader: (copy) => host.waitsForNewerReader(copy),
      withheldCopies: (session, ctx, count) => host.withheldCopies(session, ctx, count),
      refusedCopies: (session, ctx, marker) => host.refusedCopies(session, ctx, marker),
      contextIsNew: (session, ctx, seen) => host.contextIsNew(session, ctx, seen),
      mint: (session) => host.mint(session),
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
      ENVELOPE,
      ROLE_ENVELOPE,
      FORMATS,
      ROLE_FORMAT,
      REPLAY_FORMAT,
      ROLE_PARK,
      OWN_PARK,
      RETIRED,
      UNKNOWN,
      PENDING,
      FOREIGN,
      DUAL_ORIGIN,
    ],
  });
  const periods = nativePeriods();
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  let roles: RoleStandIn | undefined;
  let roleReads: RoleReadStandIn;

  const open = clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup") });
      roles = await roleStandIn({
        connection: await store("roles"),
        project: PROJECT,
        role: ROLE,
        lease: {
          kind: "held",
          sid: ROLE_INPUT.sid,
          ctx: ROLE_INPUT.ctx,
          generation: 1n,
          epoch: 1n,
        },
      });
      roleReads = await roleReadStandIn({
        connection: await store("roles"),
        standIns: [roles],
      });
    },
    async close() {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
      await roleReads.close();
      await Promise.all([catchup?.close(), roles?.close()]).catch(() => {});
    },
  });

  afterEach(async () => {
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  /** A session of `user` on a driven clock and a host of its own, which follows `follows`, closed
   *  by the teardown. With `servers` it dials those alone. */
  async function begin(
    user: NativeSessionUser,
    options: {
      readonly controls?: AgentStreamControl[];
      readonly follows?: readonly string[];
      readonly servers?: readonly string[];
    } = {}
  ) {
    const clock = drivenClock(START_MS);
    const host = hostStandIn({
      directory: hostDirectory(),
      now: () => clock.now(),
      ...(options.follows === undefined ? {} : { follows: options.follows }),
    });
    const session = await startSession({
      cluster,
      user,
      clock,
      host,
      periods,
      ...(options.controls === undefined ? {} : { controls: options.controls }),
      ...(options.servers === undefined ? {} : { servers: options.servers }),
    });
    sessions.push(session);
    return { clock, host, session };
  }

  /** Waits until the context's first read is answered and the host handled what it returned. */
  async function caughtUp(user: NativeSessionUser, host: HostStandIn, copies: number) {
    await until("the context's first read", () => catchup.requestsOf("catchup", user).length > 0);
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
    const label = (copy: NativeCopy) =>
      JSON.parse(new TextDecoder().decode(copy.envelope)).payload_summary;
    const host: NativeHost & Minter = {
      handle: async (copy) => {
        if (label(copy) === "third") {
          thirdCalled = true;
          await third.promise;
        }
        return stand.handle(copy);
      },
      reportGap: (gap) => stand.reportGap(gap),
      follows: () => stand.follows(),
      waitsForNewerReader: (copy) => stand.waitsForNewerReader(copy),
      withheldCopies: (session, ctx, count) => stand.withheldCopies(session, ctx, count),
      refusedCopies: (session, ctx, marker) => stand.refusedCopies(session, ctx, marker),
      contextIsNew: (session, ctx, seen) => stand.contextIsNew(session, ctx, seen),
      mint: (session) => stand.mint(session),
    };
    const session = await startSession({
      cluster,
      user: ORDER,
      clock: drivenClock(START_MS),
      host,
      periods,
    });
    sessions.push(session);
    await caughtUp(ORDER, stand, 1);
    const second = await storeCopy(cluster, harness, ORDER, { label: "second" });
    const thirdCopy = await storeCopy(cluster, harness, ORDER, { label: "third" });
    await until("the third copy given to the host", () => thirdCalled);
    // The second copy's write becomes durable while the third one's handling waits, and the
    // record names the second copy, not the third.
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
        republished(forged.headers, BigInt(before.seq + 1_000), BigInt(before.seq), {
          mailbox,
          stream: NOTIFICATIONS_STREAM,
        })
      ),
    });
    // The same forged copy as a catch-up frame, which may carry no Nats-TTL.
    const service = catchupFrame(forged.headers, BigInt(before.seq + 1_001), BigInt(before.seq), {
      mailbox,
      identity: await cluster.mailboxStreamId(),
      requestId: randomId128(),
    });
    harness.publish(live, new TextEncoder().encode('{"label":"forged"}'), {
      headers: msgHeaders([...service, [NATS_TTL_HEADER, FANOUT_COPY_TTL]]),
    });
    const after = await storeCopy(cluster, harness, STREAMS, { label: "after" });
    await until("the genuine republish handled", () => shown(host, STREAMS.sid).length === 2);
    expect(shown(host, STREAMS.sid)).toEqual([before.digest, after.digest]);
    expect(session.counters().frames).toMatchObject({ wrong_stream: 1, forbidden_header: 1 });
  });

  test("an otherwise valid frame from another session's mailbox on the context's live subject is dropped and counted: it reaches no host, is not dead-lettered and moves no position", async () => {
    const controls: AgentStreamControl[] = [];
    const { clock, host, session } = await begin(FOREIGN, { controls });
    await until(
      "the context's first read",
      () => catchup.requestsOf("catchup", FOREIGN).length > 0
    );
    await requestsAnswered(clock, periods);
    const position = await readPosition(harness, FOREIGN);
    const events = host.events().length;
    // A copy fan-out stored in the other session's mailbox, as NATS republishes it, sent to this
    // context's live subject.
    const copy = await storeCopy(cluster, harness, STRANGER, { label: "stranger" });
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const stored = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { seq: copy.seq });
    harness.publish(sessionLiveSubject(FOREIGN.sid, FOREIGN.ctx), copy.envelope, {
      headers: msgHeaders(
        republished(headerEntries(stored?.header), BigInt(copy.seq), BigInt(copy.previous), {
          mailbox: sessionMailboxSubject(STRANGER.sid, STRANGER.ctx),
        })
      ),
    });
    await fence(harness, FOREIGN.sid, controls);
    expect(session.counters().frames.unreadable_mailbox).toBe(1);
    expect(host.events()).toHaveLength(events);
    expect(catchup.requestsOf("deadletter", FOREIGN)).toEqual([]);
    expect(await readPosition(harness, FOREIGN)).toEqual(position);
  });

  test("headerless PubAcks aimed at the live subject, an inbox token and the agent-stream control subject are dropped and counted, as are answers of another type or request id", async () => {
    const controls: AgentStreamControl[] = [];
    const { clock, host, session } = await begin(INJECTED, { controls });
    await until(
      "the context's first read",
      () => catchup.requestsOf("catchup", INJECTED).length > 0
    );
    const registrations = catchup.requestsOf("register", INJECTED).length;
    const eventsBefore = host.events().length;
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

    // A request-owned reply avoids depending on a second subscriber's interest reaching
    // another server before the request does.
    const tails = catchup.requestsOf("tail", INJECTED).length;
    catchup.hold("tail", 2);
    clock.advance(periods.heartbeatMs);
    const pubAckReply = await until(
      "the held PubAck attempt's reply",
      () => catchup.requestsOf("tail", INJECTED)[tails]?.reply
    );
    harness.publish(pubAckReply, '{"stream":"KV_envoy_presence","seq":1}');
    await until(
      "the PubAck answer dropped",
      () => session.counters().inbox.undecodable_answer === 1
    );
    clock.advance(periods.heartbeatMs);
    const wrongIdReply = await until(
      "the held wrong-id attempt's reply",
      () => catchup.requestsOf("tail", INJECTED)[tails + 1]?.reply
    );
    const asked = await until(
      "the held wrong-id request",
      () => catchup.requestsOf("tail", INJECTED)[tails + 1]?.request
    );
    harness.publish(
      wrongIdReply,
      encodeCatchup("CatchupTailAnswer", {
        request_id: asked.request_id.replace(/^./, (c) => (c === "0" ? "1" : "0")),
        refusal: { code: "unknown" },
      })
    );
    await until("the other id dropped", () => session.counters().inbox.wrong_request_id === 1);
    catchup.release("tail");
    // Neither forged answer re-registered the context nor reached the host.
    expect(catchup.requestsOf("register", INJECTED)).toHaveLength(registrations);
    expect(host.events().slice(eventsBefore)).toEqual([]);
    expect(controls).toEqual([]);
  });

  test("a replyless watch and a replay with a reply reach the host's control callback, and a replyless replay is dropped", async () => {
    const controls: AgentStreamControl[] = [];
    // The row sends its controls as soon as the session has started, with no fence before them.
    const { session } = await begin(CONTROLS, {
      controls,
      servers: [serverOf(harness)],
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
    // The registration's marker, stored after the first copy, activates the context and moves
    // mailbox_seq past it.
    await until("the activation's position", async () => {
      const read = await readPosition(harness, REPAIR);
      return (read?.position.mailbox_seq ?? 0) > first.seq;
    });
    // The stream republishes nothing while the copy is stored: its republish is lost.
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const { republish } = (await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).config;
    await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish: undefined });
    const lost = await storeCopy(cluster, harness, REPAIR, { label: "lost" });
    await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish });
    const reads = catchup.requestsOf("catchup", REPAIR).length;
    expect(shown(host, REPAIR.sid)).toEqual([first.digest]);
    clock.advance(periods.heartbeatMs);
    await until("the lost copy handled", () => shown(host, REPAIR.sid).length === 2);
    expect(shown(host, REPAIR.sid)).toEqual([first.digest, lost.digest]);
    expect(catchup.requestsOf("catchup", REPAIR).length).toBe(reads + 1);
  });

  test("agent-input family copies: this session's reaches the host parsed, a peer message naming an instruction in its body or in its publisher's Envoy-Origin-Subject is ordinary input with the origin fan-out stored, and each planted one is refused, dead-lettered before the position passes it", async () => {
    const stand = hostStandIn({ directory: hostDirectory() });
    const recorder = recording(stand);
    const family = (session: string) => agentInputSubject("infra", session, "instruction");
    const own = await storeCopy(cluster, harness, INPUT, {
      label: "own",
      originSubject: family(INPUT.sid),
    });
    // The peer's message as its publisher sent it into ENVOY_NOTIFICATIONS names the agent-input
    // family in Envoy-Origin-Subject; fan-out's copy names the subject the message was sent to.
    const peerBody = envelopeBody(agentSubject(PROJECT, INPUT.sid), "sess-peer", {
      payload_summary: "an instruction",
      payload: JSON.stringify({ kind: "instruction", origin_subject: family(INPUT.sid) }),
    });
    const peerSource = await jetstream(harness).publish(
      agentSubject(PROJECT, INPUT.sid),
      peerBody,
      {
        headers: msgHeaders([[ORIGIN_SUBJECT_HEADER, family(INPUT.sid)]]),
      }
    );
    const peer = await storeCopy(cluster, harness, INPUT, {
      label: "peer",
      originSubject: agentSubject(PROJECT, INPUT.sid),
      sourceSeq: BigInt(peerSource.seq),
      envelope: peerBody,
    });
    const jsm = await jetstreamManager(harness, { checkAPI: false });
    const stored = await jsm.streams.getMessage(NOTIFICATIONS_STREAM, { seq: peerSource.seq });
    expect(stored?.header?.get(ORIGIN_SUBJECT_HEADER)).toBe(family(INPUT.sid));
    const planted = [
      {
        label: "other session",
        originSubject: family("sess-someone-else"),
        case: "other_session",
        // Origin is checked before the body, which is not even UTF-8.
        envelope: new Uint8Array([0xff]),
      },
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
      const firstDeadLetter = await until(
        "the first refused copy stored",
        () => catchup.deadLettersOf(INPUT)[0]
      );
      expect(firstDeadLetter.record).toMatchObject({
        mailbox_subject: sessionMailboxSubject(INPUT.sid, INPUT.ctx),
        mailbox_seq: refused[0]?.seq,
        mailbox_stream_id: await cluster.mailboxStreamId(),
        reason: AGENT_INPUT_REFUSED,
        detail: "other_session",
      });
      expect(firstDeadLetter.positionBeforeStore?.mailbox_seq).toBeLessThan(
        firstDeadLetter.record.mailbox_seq
      );
      // The last copy's call goes on beside the dead letter, but its receipt waits behind the
      // refused copies', so the position stays at the peer copy until their dead letters are stored.
      await until("the last copy answered", () =>
        answered(stand, INPUT.sid, last.digest).includes("applied")
      );
      expect(shown(stand, INPUT.sid)).toEqual([own.digest, peer.digest, last.digest]);
      const waiting = await until("the position at the peer copy", async () => {
        const read = await readPosition(harness, INPUT);
        return read?.position.mailbox_seq === peer.seq ? read.position : undefined;
      });
      expect(waiting.outcome).toBe("handled");
      expect(watch.writes.filter((write) => write.outcome === "refused")).toEqual([]);
      expect(watch.writes.filter((write) => write.mailbox_seq > peer.seq)).toEqual([]);
      catchup.release("deadletter");
      // The last copy's write follows every refused copy's, each written once its dead letter is.
      const position = await until("the last copy's write", () =>
        watch.writes.find((write) => write.mailbox_seq === last.seq)
      );
      expect(position.outcome).toBe("handled");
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
      expect(catchup.requestsOf("deadletter", INPUT).map((record) => record.request)).toEqual(
        refused.map((copy, index) => ({
          request_id: expect.any(String),
          mailbox_seq: copy.seq,
          reason: AGENT_INPUT_REFUSED,
          detail: planted[index]?.case,
        }))
      );
      const storedLetters = catchup.deadLettersOf(INPUT);
      expect(storedLetters.map(({ record }) => record)).toEqual(
        refused.map((copy, index) => ({
          recipient_session_id: INPUT.sid,
          recipient_context_id: INPUT.ctx,
          mailbox_subject: sessionMailboxSubject(INPUT.sid, INPUT.ctx),
          mailbox_seq: copy.seq,
          mailbox_stream_id: firstDeadLetter.record.mailbox_stream_id,
          publication_digest: copy.digest,
          origin_subject: planted[index]?.originSubject,
          origin_project:
            planted[index] !== undefined && "originProject" in planted[index]
              ? planted[index].originProject
              : PROJECT,
          reason: AGENT_INPUT_REFUSED,
          detail: planted[index]?.case,
        }))
      );
      for (const letter of storedLetters) {
        expect(letter.positionBeforeStore?.mailbox_seq).toBeLessThan(letter.record.mailbox_seq);
      }
      expect(session.counters().refused).toMatchObject({
        other_session: 1,
        project_mismatch: 1,
        unsupported_version_or_kind: 2,
        malformed: 1,
        role_mailbox: 0,
      });
    } finally {
      catchup.release("deadletter");
      watch.stop();
    }
  });

  // A library that read the publisher's agent-input value would hand the host this copy as an
  // instruction for the session.
  test("a copy that carries its publisher's agent-input Envoy-Origin-Subject beside the one fan-out wrote is dropped and counted as duplicate_header: it reaches no host and is not dead-lettered", async () => {
    const { host, session } = await begin(DUAL_ORIGIN);
    await until(
      "the context's first read",
      () => catchup.requestsOf("catchup", DUAL_ORIGIN).length > 0
    );
    const seen = await observe(cluster, open, DUAL_ORIGIN);
    const origin = agentSubject(PROJECT, DUAL_ORIGIN.sid);
    const { headers } = await copyHeaders(cluster, DUAL_ORIGIN, {
      label: "two origins",
      originSubject: origin,
    });
    const { seq } = await publishFanout(
      harness,
      sessionMailboxSubject(DUAL_ORIGIN.sid, DUAL_ORIGIN.ctx),
      copyEnvelope(origin, "two origins"),
      [
        [ORIGIN_SUBJECT_HEADER, agentInputSubject("infra", DUAL_ORIGIN.sid, "instruction")],
        ...headers,
      ]
    );
    await until("the copy on the live subject", () => observedEach(seen, [seq]));
    await until("the copy dropped", () => session.counters().frames.duplicate_header === 1);
    // The registration asked contextIsNew over the new context's missing head; no copy reached
    // the host.
    expect(host.events().filter((event) => event.item !== "context")).toEqual([]);
    expect(catchup.requestsOf("deadletter", DUAL_ORIGIN)).toEqual([]);
    expect(session.counters().refused).toMatchObject({ other_session: 0, malformed: 0 });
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
    });
    sessions.push(session);
    await until(
      "the context's first read",
      () => catchup.requestsOf("catchup", ROLE_INPUT).length > 0
    );
    const planted = await stand_.storeCopy({
      originSubject: agentInputSubject("infra", ROLE_INPUT.sid, "instruction"),
      sender: "sender-session",
      publicationId: randomId128(),
      originProject: PROJECT,
      // The role origin refusal wins over this malformed body.
      envelope: new TextEncoder().encode("not JSON"),
    });
    const ordinary = await stand_.storeCopy({
      originSubject: roleSubject(PROJECT, ROLE),
      sender: "sender-session",
      publicationId: randomId128(),
      originProject: PROJECT,
      envelope: copyEnvelope(roleSubject(PROJECT, ROLE), "role mail"),
    });
    stand_.setPosition(planted.predecessor);
    session.holdRole(
      ROLE,
      JSON.stringify(grantedRoleClaim(stand_, ROLE_INPUT.sid, PRESENCE.clientInstanceId ?? ""))
    );
    const lettersBefore = stand_.deadLetters.length;
    stand_.holdNext();
    try {
      await stand_.sendFrame(planted.sequence);
      await stand_.sendFrame(ordinary.sequence);
      await until(
        "the refused role copy routed",
        () =>
          stand_.receipts.length > 0 ||
          catchup.requestsOf("deadletter", ROLE_INPUT).length > 0 ||
          recorder.copies.some((copy) => copy.mailbox.sequence === planted.sequence)
      );
      expect(catchup.requestsOf("deadletter", ROLE_INPUT)).toEqual([]);
      expect(stand_.receipts[0]?.request?.refusal).toEqual({
        reason: AGENT_INPUT_REFUSED,
        detail: "role_mailbox",
      });
      expect(stand_.deadLetters.slice(lettersBefore)).toEqual([]);
      expect(stand_.position).toBe(planted.predecessor);
      expect(stand_.releaseHeld()).toBe(1);
      const storedLetters = stand_.deadLetters.slice(lettersBefore);
      expect(storedLetters).toEqual([
        {
          record: {
            form: "role",
            identity: { mailbox_subject: stand_.mailbox, mailbox_seq: Number(planted.sequence) },
            recipient: { project: PROJECT, role: ROLE },
            holder: ROLE_INPUT.sid,
            holder_generation: 1,
            holder_epoch: 1,
            mailbox_stream_id: await cluster.mailboxStreamId(),
            reason: { kind: AGENT_INPUT_REFUSED, case: "role_mailbox" },
            sender_routing: {
              session_id: "sender-session",
              subject: agentSubject(PROJECT, "sender-session"),
            },
          },
          positionBeforeStore: planted.predecessor,
        },
      ]);
      expect(storedLetters[0]?.positionBeforeStore).toBeLessThan(planted.sequence);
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
      expect(catchup.deadLettersOf(ROLE_INPUT)).toEqual([]);
      expect(session.counters().refused.role_mailbox).toBe(1);
    } finally {
      stand_.releaseHeld();
    }
  });

  // A copy of format 1, which every envelope without a `format` field is, is parsed strictly: a
  // one-line message (neither payload nor payload_ref) is its summary alone, so one whose summary
  // is only white space has no text to read, and the listener's `Envelope.Validate` refuses it.
  test("a copy whose body holds no envelope, a summary that is only white space with no payload or a body that is no JSON, reaches no host and is dead-lettered as envelope_refused before the position passes it, and a one-line copy reaches the host", async () => {
    const stand = hostStandIn({ directory: hostDirectory() });
    const recorder = recording(stand);
    const topic = agentSubject(PROJECT, ENVELOPE.sid);
    const line = await storeCopy(cluster, harness, ENVELOPE, { label: "a one-line message" });
    const refused = [
      {
        copy: await storeCopy(cluster, harness, ENVELOPE, {
          label: "blank summary",
          envelope: copyEnvelope(topic, " \t\n\u3000"),
        }),
        detail: expect.stringContaining("payload_summary"),
      },
      {
        copy: await storeCopy(cluster, harness, ENVELOPE, {
          label: "no JSON",
          envelope: new TextEncoder().encode("a message that is no JSON"),
        }),
        detail: expect.stringContaining("JSON"),
      },
    ];
    const last = await storeCopy(cluster, harness, ENVELOPE, { label: "last" });
    catchup.hold("deadletter");
    const watch = await watchPosition(harness, ENVELOPE);
    try {
      const session = await startSession({
        cluster,
        user: ENVELOPE,
        clock: drivenClock(START_MS),
        host: recorder.host,
        periods,
      });
      sessions.push(session);
      const refusedDigests = refused.map(({ copy }) => copy.digest);
      const firstDeadLetter = await until("the first refused envelope stored", () => {
        if (recorder.copies.some((copy) => refusedDigests.includes(copy.publicationDigest))) {
          throw new Error("a refused envelope reached the host");
        }
        return catchup.deadLettersOf(ENVELOPE)[0];
      });
      expect(firstDeadLetter.record).toMatchObject({
        mailbox_subject: sessionMailboxSubject(ENVELOPE.sid, ENVELOPE.ctx),
        mailbox_seq: refused[0]?.copy.seq,
        mailbox_stream_id: await cluster.mailboxStreamId(),
        reason: "envelope_refused",
        detail: expect.stringContaining("payload_summary"),
      });
      expect(firstDeadLetter.positionBeforeStore?.mailbox_seq).toBeLessThan(
        firstDeadLetter.record.mailbox_seq
      );
      // The last copy's call goes on beside the dead letter, but its receipt waits behind the
      // refused copies', so the position stays at the one-line copy until their dead letters are
      // stored.
      await until("the last copy answered", () =>
        answered(stand, ENVELOPE.sid, last.digest).includes("applied")
      );
      expect(shown(stand, ENVELOPE.sid)).toEqual([line.digest, last.digest]);
      const waiting = await until("the position at the one-line copy", async () => {
        const read = await readPosition(harness, ENVELOPE);
        return read?.position.mailbox_seq === line.seq ? read.position : undefined;
      });
      expect(waiting.outcome).toBe("handled");
      expect(watch.writes.filter((write) => write.outcome === "refused")).toEqual([]);
      expect(watch.writes.filter((write) => write.mailbox_seq > line.seq)).toEqual([]);
      catchup.release("deadletter");
      // The last copy's write follows every refused copy's, each written once its dead letter is.
      const position = await until("the last copy's write", () =>
        watch.writes.find((write) => write.mailbox_seq === last.seq)
      );
      expect(position.outcome).toBe("handled");
      expect(shown(stand, ENVELOPE.sid)).toEqual([line.digest, last.digest]);
      expect(
        recorder.copies.map(
          (copy) => JSON.parse(new TextDecoder().decode(copy.envelope)).payload_summary
        )
      ).toEqual(["a one-line message", "last"]);
      expect(catchup.requestsOf("deadletter", ENVELOPE).map((record) => record.request)).toEqual(
        refused.map(({ copy, detail }) => ({
          request_id: expect.any(String),
          mailbox_seq: copy.seq,
          reason: "envelope_refused",
          detail,
        }))
      );
      const storedLetters = catchup.deadLettersOf(ENVELOPE);
      expect(storedLetters.map(({ record }) => record)).toEqual(
        refused.map(({ copy, detail }) => ({
          recipient_session_id: ENVELOPE.sid,
          recipient_context_id: ENVELOPE.ctx,
          mailbox_subject: sessionMailboxSubject(ENVELOPE.sid, ENVELOPE.ctx),
          mailbox_seq: copy.seq,
          mailbox_stream_id: firstDeadLetter.record.mailbox_stream_id,
          publication_digest: copy.digest,
          origin_subject: topic,
          origin_project: PROJECT,
          reason: "envelope_refused",
          detail,
        }))
      );
      for (const letter of storedLetters) {
        expect(letter.positionBeforeStore?.mailbox_seq).toBeLessThan(letter.record.mailbox_seq);
      }
      expect(session.counters().envelopeRefused).toBe(2);
      expect(
        watch.writes
          .filter((write) => write.outcome === "refused")
          .map((write) => write.mailbox_seq)
      ).toEqual(refused.map(({ copy }) => copy.seq));
    } finally {
      catchup.release("deadletter");
      watch.stop();
    }
  });

  test("a held role's copy whose summary is only white space and that has no payload reaches no host callback and goes to the role service as an envelope_refused refusal receipt, never as a catch-up dead letter, ahead of the next copy's receipt", async () => {
    const stand = hostStandIn({ directory: hostDirectory() });
    const recorder = recording(stand);
    const stand_ = roles as RoleStandIn;
    stand_.setLease({
      kind: "held",
      sid: ROLE_ENVELOPE.sid,
      ctx: ROLE_ENVELOPE.ctx,
      generation: 1n,
      epoch: 1n,
    });
    const session = await startSession({
      cluster,
      user: ROLE_ENVELOPE,
      clock: drivenClock(START_MS),
      host: recorder.host,
      periods,
    });
    sessions.push(session);
    await until(
      "the context's first read",
      () => catchup.requestsOf("catchup", ROLE_ENVELOPE).length > 0
    );
    const topic = roleSubject(PROJECT, ROLE);
    const blank = await stand_.storeCopy({
      originSubject: topic,
      sender: "sender-session",
      publicationId: randomId128(),
      originProject: PROJECT,
      envelope: copyEnvelope(topic, "   "),
    });
    const ordinary = await stand_.storeCopy({
      originSubject: topic,
      sender: "sender-session",
      publicationId: randomId128(),
      originProject: PROJECT,
      envelope: copyEnvelope(topic, "role mail"),
    });
    stand_.setPosition(blank.predecessor);
    const before = stand_.receipts.length;
    session.holdRole(
      ROLE,
      JSON.stringify(grantedRoleClaim(stand_, ROLE_ENVELOPE.sid, PRESENCE.clientInstanceId ?? ""))
    );
    const lettersBefore = stand_.deadLetters.length;
    stand_.holdNext();
    try {
      await stand_.sendFrame(blank.sequence);
      await stand_.sendFrame(ordinary.sequence);
      await until(
        "the refused role copy routed",
        () =>
          stand_.receipts.length > before ||
          catchup.requestsOf("deadletter", ROLE_ENVELOPE).length > 0 ||
          recorder.copies.some((copy) => copy.mailbox.sequence === blank.sequence)
      );
      expect(catchup.requestsOf("deadletter", ROLE_ENVELOPE)).toEqual([]);
      expect(stand_.receipts[before]?.request?.refusal).toEqual({
        reason: "envelope_refused",
        detail: expect.stringContaining("payload_summary"),
      });
      expect(stand_.deadLetters.slice(lettersBefore)).toEqual([]);
      expect(stand_.position).toBe(blank.predecessor);
      expect(stand_.releaseHeld()).toBe(1);
      const storedLetters = stand_.deadLetters.slice(lettersBefore);
      expect(storedLetters).toEqual([
        {
          record: {
            form: "role",
            identity: { mailbox_subject: stand_.mailbox, mailbox_seq: Number(blank.sequence) },
            recipient: { project: PROJECT, role: ROLE },
            holder: ROLE_ENVELOPE.sid,
            holder_generation: 1,
            holder_epoch: 1,
            mailbox_stream_id: await cluster.mailboxStreamId(),
            reason: { kind: "envelope_refused" },
            sender_routing: {
              session_id: "sender-session",
              subject: agentSubject(PROJECT, "sender-session"),
            },
          },
          positionBeforeStore: blank.predecessor,
        },
      ]);
      expect(storedLetters[0]?.positionBeforeStore).toBeLessThan(blank.sequence);
      await until("the role mail handled", () => recorder.copies.length >= 1);
      expect(recorder.copies[0]?.mailbox.sequence).toBe(ordinary.sequence);
      await until("both receipts committed", () => session.counters().receipts.completed === 2);
      expect(stand_.receipts.slice(before).map((receipt) => receipt.request)).toEqual([
        {
          role: ROLE,
          project: PROJECT,
          receipt_seq: blank.sequence,
          holder_generation: 1n,
          holder_epoch: 1n,
          refusal: {
            reason: "envelope_refused",
            detail: expect.stringContaining("payload_summary"),
          },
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
      expect(catchup.deadLettersOf(ROLE_ENVELOPE)).toEqual([]);
      expect(session.counters().envelopeRefused).toBe(1);
    } finally {
      stand_.releaseHeld();
    }
  });

  test("format cases: a copy with no format field and one of format 1 reach the host, one of format 1 that does not parse is dead-lettered before the position passes it, and one of format 2 waits for a newer reader with no dead letter and no position move, counted and reported to the host once, with the copy after it waiting too", async () => {
    const stand = hostStandIn({ directory: hostDirectory() });
    const recorder = recording(stand);
    const topic = agentSubject(PROJECT, FORMATS.sid);
    const encoder = new TextEncoder();
    const formatOne = JSON.parse(new TextDecoder().decode(copyEnvelope(topic, "format one")));
    const absent = await storeCopy(cluster, harness, FORMATS, { label: "no format field" });
    const one = await storeCopy(cluster, harness, FORMATS, {
      label: "format one",
      envelope: encoder.encode(JSON.stringify({ format: 1, ...formatOne })),
    });
    const broken = await storeCopy(cluster, harness, FORMATS, {
      label: "format one broken",
      envelope: encoder.encode(JSON.stringify({ format: 1, topic, payload_summary: "no event" })),
    });
    const newer = await storeCopy(cluster, harness, FORMATS, {
      label: "format two",
      envelope: encoder.encode(JSON.stringify({ format: 2, summary: { text: "a new shape" } })),
    });
    await storeCopy(cluster, harness, FORMATS, { label: "behind the format-two copy" });
    const seen = await observe(cluster, open, FORMATS);
    const controls: AgentStreamControl[] = [];
    // The fence below goes through the server where the session confirmed its subscriptions.
    const session = await startSession({
      cluster,
      user: FORMATS,
      clock: drivenClock(START_MS),
      host: recorder.host,
      periods,
      controls,
      servers: [serverOf(harness)],
    });
    sessions.push(session);
    const waits = () => stand.events().filter((event) => event.step === "waits_for_newer_reader");
    await until("the format-two copy reported", () => waits().length > 0);
    await positionWhen(
      harness,
      FORMATS,
      "the broken copy's refused write",
      (position) => position.mailbox_seq === broken.seq
    );
    const later = await storeCopy(cluster, harness, FORMATS, { label: "later" });
    await until("the later copy on the live subject", () => observedEach(seen, [later.seq]));
    await fence(harness, FORMATS.sid, controls);
    expect(waits()).toEqual([
      expect.objectContaining({ session: FORMATS.sid, key: newer.digest, format: 2 }),
    ]);
    expect(shown(stand, FORMATS.sid)).toEqual([absent.digest, one.digest]);
    expect(recorder.copies.map((copy) => copy.publicationDigest)).not.toContain(later.digest);
    expect(catchup.requestsOf("deadletter", FORMATS).map((record) => record.request)).toEqual([
      {
        request_id: expect.any(String),
        mailbox_seq: broken.seq,
        reason: "envelope_refused",
        detail: expect.stringContaining("event_id"),
      },
    ]);
    expect(catchup.deadLettersOf(FORMATS)).toEqual([
      {
        recordSeq: expect.any(Number),
        record: {
          recipient_session_id: FORMATS.sid,
          recipient_context_id: FORMATS.ctx,
          mailbox_subject: sessionMailboxSubject(FORMATS.sid, FORMATS.ctx),
          mailbox_seq: broken.seq,
          mailbox_stream_id: await cluster.mailboxStreamId(),
          publication_digest: broken.digest,
          origin_subject: topic,
          origin_project: PROJECT,
          reason: "envelope_refused",
          detail: expect.stringContaining("event_id"),
        },
        // The copy before it may still be writing its receipt: its call and the dead letter go
        // out together, and only the broken copy's own receipt waits for the dead letter.
        positionBeforeStore: expect.anything(),
      },
    ]);
    expect(catchup.deadLettersOf(FORMATS)[0]?.positionBeforeStore?.mailbox_seq).toBeLessThan(
      broken.seq
    );
    expect(await readPosition(harness, FORMATS)).toMatchObject({
      position: { mailbox_seq: broken.seq, outcome: "refused" },
    });
    expect(session.counters()).toMatchObject({ newerFormat: 1, envelopeRefused: 1 });
  });

  test("a held role's copy of format 2 waits for a newer reader: no host callback, no receipt, no dead letter, reported to the host once, and the role copy after it waits too", async () => {
    const stand = hostStandIn({ directory: hostDirectory() });
    const recorder = recording(stand);
    const stand_ = roles as RoleStandIn;
    stand_.setLease({
      kind: "held",
      sid: ROLE_FORMAT.sid,
      ctx: ROLE_FORMAT.ctx,
      generation: 1n,
      epoch: 1n,
    });
    const controls: AgentStreamControl[] = [];
    const session = await startSession({
      cluster,
      user: ROLE_FORMAT,
      clock: drivenClock(START_MS),
      host: recorder.host,
      periods,
      controls,
      servers: [serverOf(harness)],
    });
    sessions.push(session);
    await until(
      "the context's first read",
      () => catchup.requestsOf("catchup", ROLE_FORMAT).length > 0
    );
    const topic = roleSubject(PROJECT, ROLE);
    const newer = await stand_.storeCopy({
      originSubject: topic,
      sender: "sender-session",
      publicationId: randomId128(),
      originProject: PROJECT,
      envelope: new TextEncoder().encode(JSON.stringify({ format: 2, text: "a new shape" })),
    });
    const ordinary = await stand_.storeCopy({
      originSubject: topic,
      sender: "sender-session",
      publicationId: randomId128(),
      originProject: PROJECT,
      envelope: copyEnvelope(topic, "role mail"),
    });
    stand_.setPosition(newer.predecessor);
    const before = stand_.receipts.length;
    session.holdRole(
      ROLE,
      JSON.stringify(grantedRoleClaim(stand_, ROLE_FORMAT.sid, PRESENCE.clientInstanceId ?? ""))
    );
    await stand_.sendFrame(newer.sequence);
    await stand_.sendFrame(ordinary.sequence);
    const waits = () => stand.events().filter((event) => event.step === "waits_for_newer_reader");
    await until("the format-two role copy reported", () => waits().length > 0);
    await fence(harness, ROLE_FORMAT.sid, controls);
    expect(waits()).toEqual([expect.objectContaining({ session: ROLE_FORMAT.sid, format: 2 })]);
    expect(recorder.copies).toEqual([]);
    expect(stand_.receipts.slice(before)).toEqual([]);
    expect(catchup.requestsOf("deadletter", ROLE_FORMAT)).toEqual([]);
    expect(session.counters()).toMatchObject({ newerFormat: 1, envelopeRefused: 0 });
  });

  test("a replayed copy of format 2 is told to the host once, as a replay that waits for a newer reader, and holds up nothing: it moves no position, and the copy after it reaches the host and moves the position", async () => {
    const { sid, ctx } = REPLAY_FORMAT;
    const first = await storeCopy(cluster, harness, REPLAY_FORMAT, { label: "first" });
    const { host, session } = await begin(REPLAY_FORMAT);
    await caughtUp(REPLAY_FORMAT, host, 1);
    // The registration's marker, stored after the first copy, activates the context and moves
    // mailbox_seq past it.
    const before = await positionWhen(
      harness,
      REPLAY_FORMAT,
      "the activation's write",
      (position) => position.mailbox_seq > first.seq
    );
    const replayed = await copyHeaders(cluster, REPLAY_FORMAT, { label: "replayed" });
    const frame = catchupFrame(replayed.headers, BigInt(first.seq + 1_000), BigInt(first.seq), {
      mailbox: sessionMailboxSubject(sid, ctx),
      identity: await cluster.mailboxStreamId(),
      requestId: randomId128(),
    });
    harness.publish(sessionLiveSubject(sid, ctx), FORMAT_TWO, {
      headers: msgHeaders([...frame, [CATCHUP_REPLAY_HEADER, "operator-1"]]),
    });
    const waits = () => host.events().filter((event) => event.step === "waits_for_newer_reader");
    await until("the replay told to the host", () => waits().length > 0);
    const later = await storeCopy(cluster, harness, REPLAY_FORMAT, { label: "later" });
    await until("the later copy shown", () => shown(host, sid).includes(later.digest));
    const after = await positionWhen(
      harness,
      REPLAY_FORMAT,
      "the later copy's write",
      (position) => position.mailbox_seq >= later.seq
    );
    expect(after.mailbox_seq).toBe(later.seq);
    expect(after.repeats).toBe(before.repeats);
    expect(waits()).toEqual([
      expect.objectContaining({ session: sid, key: replayed.digest, format: 2, replay: true }),
    ]);
    expect(shown(host, sid)).toEqual([first.digest, later.digest]);
    expect(session.counters()).toMatchObject({ newerFormat: 1, envelopeRefused: 0 });
  });

  test("a held role's copy of format 2 holds up its own role mailbox alone: the context's own copy after it reaches the host and moves the position, and a tail check that offers predecessor mail still sends the inherited read, whose copy reaches the host", async () => {
    const { sid } = ROLE_PARK;
    const stand_ = roles as RoleStandIn;
    stand_.setLease({ kind: "held", sid, ctx: ROLE_PARK.ctx, generation: 1n, epoch: 1n });
    const stand = hostStandIn({ directory: hostDirectory() });
    const recorder = recording(stand);
    const clock = drivenClock(START_MS);
    const session = await startSession({
      cluster,
      user: ROLE_PARK,
      clock,
      host: recorder.host,
      periods,
    });
    sessions.push(session);
    await until(
      "the context's first read",
      () => catchup.requestsOf("catchup", ROLE_PARK).length > 0
    );
    const topic = roleSubject(PROJECT, ROLE);
    const newer = await stand_.storeCopy({
      originSubject: topic,
      sender: "sender-session",
      publicationId: randomId128(),
      originProject: PROJECT,
      envelope: FORMAT_TWO,
    });
    const behind = await stand_.storeCopy({
      originSubject: topic,
      sender: "sender-session",
      publicationId: randomId128(),
      originProject: PROJECT,
      envelope: copyEnvelope(topic, "role mail behind"),
    });
    stand_.setPosition(newer.predecessor);
    const receipts = stand_.receipts.length;
    session.holdRole(
      ROLE,
      JSON.stringify(grantedRoleClaim(stand_, sid, PRESENCE.clientInstanceId ?? ""))
    );
    await stand_.sendFrame(newer.sequence);
    await stand_.sendFrame(behind.sequence);
    const waits = () => stand.events().filter((event) => event.step === "waits_for_newer_reader");
    await until("the format-two role copy told", () => waits().length > 0);

    const own = await storeCopy(cluster, harness, ROLE_PARK, { label: "own mail" });
    await until("the own copy shown", () => shown(stand, sid).includes(own.digest));
    await positionWhen(
      harness,
      ROLE_PARK,
      "the own copy's write",
      (position) => position.mailbox_seq === own.seq
    );

    catchup.predecessors(sid, [ROLE_PARK_PREDECESSOR.sid]);
    const inherited = await storeCopy(cluster, harness, ROLE_PARK_PREDECESSOR, {
      label: "predecessor mail",
    });
    await requestsAnswered(clock, periods);
    clock.advance(periods.heartbeatMs);
    await until("the predecessor's copy shown", () => shown(stand, sid).includes(inherited.digest));
    expect(catchup.requestsOf("inherited", ROLE_PARK)).toHaveLength(1);
    expect(waits()).toEqual([expect.objectContaining({ session: sid, format: 2, replay: false })]);
    expect(recorder.copies.map((copy) => copy.mailbox.subject)).not.toContain(stand_.mailbox);
    expect(stand_.receipts.slice(receipts)).toEqual([]);
    expect(session.counters()).toMatchObject({ newerFormat: 1, envelopeRefused: 0 });
  });

  test("a copy of format 2 in the context's own mailbox holds up the context's own order alone: the context's copy after it waits, and a held role's copy after it reaches the host and its receipt commits", async () => {
    const { sid } = OWN_PARK;
    const stand_ = roles as RoleStandIn;
    stand_.setLease({ kind: "held", sid, ctx: OWN_PARK.ctx, generation: 1n, epoch: 1n });
    const newer = await storeCopy(cluster, harness, OWN_PARK, {
      label: "format two",
      envelope: FORMAT_TWO,
    });
    const after = await storeCopy(cluster, harness, OWN_PARK, { label: "behind the format two" });
    const stand = hostStandIn({ directory: hostDirectory() });
    const recorder = recording(stand);
    const session = await startSession({
      cluster,
      user: OWN_PARK,
      clock: drivenClock(START_MS),
      host: recorder.host,
      periods,
    });
    sessions.push(session);
    const waits = () => stand.events().filter((event) => event.step === "waits_for_newer_reader");
    await until("the format-two copy told", () => waits().length > 0);

    const topic = roleSubject(PROJECT, ROLE);
    const role = await stand_.storeCopy({
      originSubject: topic,
      sender: "sender-session",
      publicationId: randomId128(),
      originProject: PROJECT,
      envelope: copyEnvelope(topic, "role mail"),
    });
    stand_.setPosition(role.predecessor);
    const receipts = stand_.receipts.length;
    session.holdRole(
      ROLE,
      JSON.stringify(grantedRoleClaim(stand_, sid, PRESENCE.clientInstanceId ?? ""))
    );
    await stand_.sendFrame(role.sequence);
    await until("the role copy's receipt committed", () => stand_.position === role.sequence);
    expect(recorder.copies.map((copy) => [copy.mailbox.subject, copy.mailbox.sequence])).toEqual([
      [stand_.mailbox, role.sequence],
    ]);
    expect(stand_.receipts.slice(receipts).map((receipt) => receipt.request?.receipt_seq)).toEqual([
      role.sequence,
    ]);
    expect(shown(stand, sid)).not.toContain(after.digest);
    expect(waits()).toEqual([
      expect.objectContaining({ session: sid, key: newer.digest, format: 2, replay: false }),
    ]);
    expect(session.counters()).toMatchObject({ newerFormat: 1, envelopeRefused: 0 });
  });

  test("a tail check answering a retired or an unknown challenge reports one gap of each kind, then registers the context again with the follow set its first registration took from the host and `acknowledges`, a new change under a change id of its own", async () => {
    const follows = [agentSubject(PROJECT, "sess-followed")];
    const retired = await begin(RETIRED, { follows });
    const unknown = await begin(UNKNOWN, { follows });
    for (const user of [RETIRED, UNKNOWN]) {
      await until("the context's first read", () => catchup.requestsOf("catchup", user).length > 0);
    }
    // The host's follows now are no longer what the library sends: it holds its own follow set.
    const registered = [RETIRED, UNKNOWN].map(
      (user) => catchup.requestsOf("register", user).length
    );
    retired.host.setFollows([]);
    unknown.host.setFollows([]);
    catchup.tailState(RETIRED.sid, RETIRED.ctx, { state: "retired", retirementSeq: 7 });
    catchup.tailState(UNKNOWN.sid, UNKNOWN.ctx, { state: "unknown" });
    retired.clock.advance(periods.heartbeatMs);
    unknown.clock.advance(periods.heartbeatMs);
    for (const [index, [user, host, gap]] of (
      [
        [RETIRED, retired.host, { kind: "context_retired", ctx: RETIRED.ctx, retirementSeq: 7n }],
        [UNKNOWN, unknown.host, { kind: "context_unknown", ctx: UNKNOWN.ctx }],
      ] as const
    ).entries()) {
      const before = registered[index] ?? 0;
      await until(
        "the context registered again",
        () => catchup.requestsOf("register", user).length === before + 1
      );
      const [first, again] = catchup.requestsOf("register", user).slice(before - 1);
      expect(again?.request).toMatchObject({
        topics: follows,
        acknowledges: { reason: gap.kind === "context_retired" ? "retired" : "unknown" },
      });
      // The registration again is a new change: its change id is a new draw.
      expect(changeOf(first)).toMatch(/^[0-9a-f]{32}$/);
      expect(changeOf(again)).toMatch(/^[0-9a-f]{32}$/);
      expect(changeOf(again)).not.toBe(changeOf(first));
      await until("the context gap shown", () => gapsShown(host, user.sid).length === 1);
      expect(host.reports()).toEqual([expect.objectContaining({ mailbox: "context", ...gap })]);
    }
    // A later check, of the registered context, reports nothing more.
    for (const [user, clock] of [
      [RETIRED, retired.clock],
      [UNKNOWN, unknown.clock],
    ] as const) {
      await requestsAnswered(clock, periods);
      const tails = catchup.requestsOf("tail", user).length;
      clock.advance(periods.heartbeatMs);
      await until(
        "the next heartbeat's tail check",
        () => catchup.requestsOf("tail", user).length > tails
      );
      await requestsAnswered(clock, periods);
    }
    expect(gapsShown(retired.host, RETIRED.sid)).toHaveLength(1);
    expect(gapsShown(unknown.host, UNKNOWN.sid)).toHaveLength(1);
    expect(catchup.requestsOf("register", RETIRED)).toHaveLength((registered[0] ?? 0) + 1);
    expect(catchup.requestsOf("register", UNKNOWN)).toHaveLength((registered[1] ?? 0) + 1);
  });

  test("a registration answered transfer_pending twice is sent again after each interval of the injected clock with no gap and no delivery, then meets the new context's challenge, is admitted after it and its mail delivered", async () => {
    const copy = await storeCopy(cluster, harness, PENDING, { label: "pending" });
    // No period of the session is this long, so a wait of it on the clock is the retry's.
    const retryAfterMs = 7_000;
    catchup.refuse("register", { refused: "transfer_pending", retry_after_ms: retryAfterMs }, 2);
    const { clock, host } = await begin(PENDING);
    for (const sent of [1, 2]) {
      await until(`registration ${sent}'s retry armed on the injected clock`, () =>
        clock.pending().some((timer) => timer.ms === retryAfterMs)
      );
      expect(clock.pending()).toContainEqual({
        dueAt: clock.now() + retryAfterMs,
        ms: retryAfterMs,
      });
      expect(catchup.requestsOf("register", PENDING)).toHaveLength(sent);
      expect(host.events()).toEqual([]);
      clock.advance(retryAfterMs - 1);
      expect(catchup.requestsOf("register", PENDING)).toHaveLength(sent);
      clock.advance(1);
      // The third goes on at once to the new context's challenge and the registration that
      // acknowledges it.
      await until(
        `registration ${sent + 1}`,
        () => catchup.requestsOf("register", PENDING).length >= sent + 1
      );
    }
    await until("the copy delivered", () => shown(host, PENDING.sid).length === 1);
    expect(shown(host, PENDING.sid)).toEqual([copy.digest]);
    const registrations = catchup.requestsOf("register", PENDING);
    expect(registrations).toHaveLength(4);
    // One registration, sent again as itself, the same request id and the same change id, until
    // it meets the new context's challenge; the one that acknowledges it is a new change.
    const [sent, , answered, acknowledging] = registrations;
    expect(
      new Set(registrations.slice(0, 3).map((record) => record.request?.request_id)).size
    ).toBe(1);
    expect(changeOf(sent)).toMatch(/^[0-9a-f]{32}$/);
    expect(new Set(registrations.slice(0, 3).map(changeOf)).size).toBe(1);
    expect(changeOf(acknowledging)).not.toBe(changeOf(answered));
    expect(acknowledging?.request).toMatchObject({ acknowledges: { reason: "unknown" } });
    expect(gapsShown(host, PENDING.sid)).toEqual([]);
    // Nothing reached the host before the registration's interval ran out twice.
    expect(host.events().every((event) => event.at >= START_MS + 2 * retryAfterMs)).toBe(true);
  });
});
