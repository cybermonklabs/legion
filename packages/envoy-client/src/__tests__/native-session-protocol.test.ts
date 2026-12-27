import { afterEach, describe, expect, spyOn, test } from "bun:test";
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
  decodeCatchup,
  ENVOY_MAILBOXES_STREAM,
  encodeCatchup,
  FANOUT_COPY_TTL,
  NATS_TTL_HEADER,
  ORIGIN_SUBJECT_HEADER,
  sessionLiveSubject,
  sessionMailboxSubject,
  sessionReplyPrefix,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { deadLettersOf, watchPositionTimes } from "../../test/native/catchup-records";
import {
  catchupRigMissing,
  catchupService,
  type ServedRequest,
} from "../../test/native/catchup-service";
import {
  answerUnlisted,
  type CatchupStandIn,
  catchupStandIn,
  changeOf,
} from "../../test/native/catchup-stand-in";
import {
  msgHeaders,
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  publishFanout,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { connectionGate } from "../../test/native/connection-gate";
import { loseHead, readHead } from "../../test/native/context-heads";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { firstRegistrationReports } from "../../test/native/first-registration-reports";
import { catchupFrame, republished } from "../../test/native/frame-builders";
import { writeGenerationKey } from "../../test/native/generation-key";
import { answered, type HostStandIn, hostStandIn, shown } from "../../test/native/host-stand-in";
import {
  grantedRoleClaim,
  type RoleReadStandIn,
  roleReadStandIn,
} from "../../test/native/role-read-stand-in";
import { type RoleStandIn, roleStandIn } from "../../test/native/role-stand-in";
import { takesServiceRows, takesStandInRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  copyEnvelope,
  copyHeaders,
  copyStoredAt,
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
  type SessionStart,
  START_MS,
  serverOf,
  sessionUser,
  startSession,
  storeCopy,
  storeCopyToTheNanosecond,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { unavailableRefusal } from "../../test/native/unavailable-retries";
import { nativePeriods } from "../native/clock";
import type { NativeCopy, NativeHost } from "../native/host";
import { randomId128 } from "../native/ids";
import { type AgentStreamControl, headerEntries, type NativeSession } from "../native/session";
import { endNativeSession } from "../native/session-end";

// The service answers immediately, so lost or delayed requests are held on the session's wire.
// Only the transfer_pending case uses a catch-up stand-in.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-session-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const ORDER = sessionUser("sess-protocol-order");
const STREAMS = sessionUser("sess-protocol-streams");
const INJECTED = sessionUser("sess-protocol-injected");
const CONTROLS = sessionUser("sess-protocol-controls");
const REPAIR = sessionUser("sess-protocol-repair");
/** The agent-input row's token names OPS beside PROJECT, so that catch-up's scope predicate lets
 *  through the planted copy of OPS whose family subject names PROJECT, for the library to refuse
 *  `project_mismatch`. */
const INPUT_TOKEN: TokenAnswer = { ...TOKEN, projects: [PROJECT, "OPS"] };
const INPUT: NativeSessionUser = {
  sid: "sess-protocol-input",
  ctx: tokenAnswerContextId(INPUT_TOKEN, "sess-protocol-input"),
};
const ROLE_INPUT = sessionUser("sess-protocol-role-input");
const ENVELOPE = sessionUser("sess-protocol-envelope");
const ROLE_ENVELOPE = sessionUser("sess-protocol-role-envelope");
const FORMATS = sessionUser("sess-protocol-formats");
const ROLE_FORMAT = sessionUser("sess-protocol-role-format");
const REPLAY_FORMAT = sessionUser("sess-protocol-replay-format");
/** A token whose scope lets the service judge a predecessor's copies inheritable: the contracts'
 *  scope predicate permits a project the token names only under a person, consented, named or
 *  public scope. */
const PREDECESSOR_TOKEN: TokenAnswer = { ...TOKEN, scope: "person" };
const ROLE_PARK: NativeSessionUser = {
  sid: "sess-protocol-role-park",
  ctx: tokenAnswerContextId(PREDECESSOR_TOKEN, "sess-protocol-role-park"),
};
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
const DEAD_GONE = sessionUser("sess-protocol-dead-gone");
const DEAD_BAD = sessionUser("sess-protocol-dead-bad");
const DEAD_BAD_RESTART = sessionUser("sess-protocol-dead-bad-restart");
/** The refusals of a dead letter that end nothing and name no retry, and what ends the copy later:
 *  a stored dead letter, or a final refusal. */
const DEAD_HELD = [
  { code: "not_native", later: "bad_request" },
  { code: "restricted_lane", later: undefined },
  { code: "subject_not_visible", later: undefined },
  { code: "other_project", later: undefined },
] as const;
const deadHeldUser = (code: string) => sessionUser(`sess-protocol-dead-held-${code}`);
const DEAD_UNLISTED = sessionUser("sess-protocol-dead-unlisted");
const DEAD_RETRIED = sessionUser("sess-protocol-dead-retried");
const DEAD_RESTORED = sessionUser("sess-protocol-dead-restored");
const DEAD_RETIRED = sessionUser("sess-protocol-dead-retired");
const DEAD_UNKNOWN = sessionUser("sess-protocol-dead-unknown");
/** Another session, whose copies raise the restored stream's sequences in DEAD_RESTORED's row. */
const DEAD_FILLER = sessionUser("sess-protocol-dead-filler");
const ROLE = "reviewer";

/** The body of a copy of envelope format 2, which this library does not read. */
const FORMAT_TWO = new TextEncoder().encode(
  JSON.stringify({ format: 2, summary: { text: "a new shape" } })
);

/** The body of a copy the library refuses for good (`envelope_refused`): no JSON. */
const NO_JSON = new TextEncoder().encode("a message that is no JSON");

/** The gaps the host showed for `sid`, by their record keys. */
function gapsShown(host: HostStandIn, sid: string): string[] {
  return host
    .events()
    .filter((event) => event.session === sid && event.item === "gap" && event.step === "effect")
    .map((event) => event.key);
}

/** The context gaps the host showed for `sid`, by their record keys. */
function contextGapsShown(host: HostStandIn, sid: string): string[] {
  return gapsShown(host, sid).filter((key) => key.startsWith("context "));
}

/** The change id a request the catch-up service was sent names. */
function changeIn(record: ServedRequest | undefined): string | undefined {
  const body = record?.body;
  return typeof body === "object" && body !== null && "change" in body
    ? String(body.change)
    : undefined;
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
      claimRoles: (context) => host.claimRoles(context),
      savedSourcePlace: (session, ctx, place) => host.savedSourcePlace(session, ctx, place),
      withheldCopies: (session, ctx, count) => host.withheldCopies(session, ctx, count),
      contextIsNew: (session, ctx, seen) => host.contextIsNew(session, ctx, seen),
      mint: (session) => host.mint(session),
    },
  };
}

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the native session's protocol cases, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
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
        FOREIGN,
        DUAL_ORIGIN,
      ],
      catchup: service,
    });
    const periods = nativePeriods();
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
    let roles: RoleStandIn | undefined;
    let roleReads: RoleReadStandIn;

    const open = clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        await writeGenerationKey(harness);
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
        await roles?.close().catch(() => {});
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    /** A session of `user` on a driven clock and a host of its own, which follows `follows`, closed
     *  by the teardown. With `servers` it dials those alone, and with `connect` it opens its
     *  connection so. `leftOut` counts the reports of its first registration's challenges. */
    async function begin(
      user: NativeSessionUser,
      options: {
        readonly controls?: AgentStreamControl[];
        readonly follows?: readonly string[];
        readonly servers?: readonly string[];
        readonly connect?: SessionStart["connect"];
      } = {}
    ) {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({
        directory: hostDirectory(),
        now: () => clock.now(),
        ...(options.follows === undefined ? {} : { follows: options.follows }),
      });
      const reports = firstRegistrationReports(service, user, host);
      const session = await startSession({
        cluster,
        user,
        clock,
        host: reports.host,
        periods,
        ...(options.controls === undefined ? {} : { controls: options.controls }),
        ...(options.servers === undefined ? {} : { servers: options.servers }),
        ...(options.connect === undefined ? {} : { connect: options.connect }),
      });
      sessions.push(session);
      return { clock, host, session, leftOut: reports.leftOut };
    }

    /** Waits until the context's first read is answered and the host handled what it returned. */
    async function caughtUp(user: NativeSessionUser, host: HostStandIn, copies: number) {
      await until("the context's first read", () => service.requestsOf("catchup", user).length > 0);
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
        claimRoles: (context) => stand.claimRoles(context),
        savedSourcePlace: (session, ctx, place) => stand.savedSourcePlace(session, ctx, place),
        withheldCopies: (session, ctx, count) => stand.withheldCopies(session, ctx, count),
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
      const watch = await watchPosition(harness, ORDER);
      const second = await storeCopy(cluster, harness, ORDER, { label: "second" });
      const thirdCopy = await storeCopy(cluster, harness, ORDER, { label: "third" });
      await until("the third copy given to the host", () => thirdCalled);
      // The second copy's write becomes durable while the third one's handling waits, and the
      // record names the second copy, not the third.
      // A watermark's write can follow a copy's at once, so the copy's own is the first there.
      const waiting = await until("the position at the second copy", () =>
        watch.writes.find((write) => write.mailbox_seq === second.seq)
      );
      expect(waiting.outcome).toBe("handled");
      third.resolve();
      await until("the republished copies handled", () => shown(stand, ORDER.sid).length === 3);
      expect(shown(stand, ORDER.sid)).toEqual([first.digest, second.digest, thirdCopy.digest]);
      const position = await until("the position at the third copy", () =>
        watch.writes.find((write) => write.mailbox_seq === thirdCopy.seq)
      );
      watch.stop();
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
      const frame = catchupFrame(forged.headers, BigInt(before.seq + 1_001), BigInt(before.seq), {
        mailbox,
        identity: await cluster.mailboxStreamId(),
        requestId: randomId128(),
      });
      harness.publish(live, new TextEncoder().encode('{"label":"forged"}'), {
        headers: msgHeaders([...frame, [NATS_TTL_HEADER, FANOUT_COPY_TTL]]),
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
        () => service.requestsOf("catchup", FOREIGN).length > 0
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
      expect(service.requestsOf("deadletter", FOREIGN)).toEqual([]);
      expect(await deadLettersOf(harness, FOREIGN)).toEqual([]);
      expect(await readPosition(harness, FOREIGN)).toEqual(position);
    });

    test("headerless PubAcks aimed at the live subject, an inbox token and the agent-stream control subject are dropped and counted, as are answers of another type or request id", async () => {
      const controls: AgentStreamControl[] = [];
      const gate = connectionGate();
      const { clock, host, session } = await begin(INJECTED, { controls, connect: gate.connect });
      await until(
        "the context's first read",
        () => service.requestsOf("catchup", INJECTED).length > 0
      );
      const registrations = service.requestsOf("register", INJECTED).length;
      const eventsBefore = host.events().length;
      const injector = await sessionConnection(INJECTED);
      // The library's inbox token, read from the answers the service sends it.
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

      // Two heartbeats' tail checks are held on the session's connection, so each is out while
      // the service never saw it. A request of the session's own grant aimed at each one's reply
      // brings it a genuine answer of another request: JetStream's headerless PubAck of a presence
      // put, then the service's own answer to a tail check of another request id.
      gate.hold("tail", { count: 2 });
      clock.advance(periods.heartbeatMs);
      const pubAckReply = await until(
        "the held PubAck attempt's reply",
        () => gate.held("tail")[0]?.reply
      );
      injector.publish(put, "{}", { reply: pubAckReply });
      await until(
        "the PubAck answer dropped",
        () => session.counters().inbox.undecodable_answer === 1
      );
      clock.advance(periods.heartbeatMs);
      const wrongId = await until("the held wrong-id attempt", () => gate.held("tail")[1]);
      const asked = decodeCatchup("CatchupTailRequest", wrongId.data);
      injector.publish(
        wrongId.subject,
        encodeCatchup("CatchupTailRequest", {
          request_id: asked.request_id.replace(/^./, (c) => (c === "0" ? "1" : "0")),
        }),
        { reply: wrongId.reply }
      );
      await until("the other id dropped", () => session.counters().inbox.wrong_request_id === 1);
      expect(gate.release("tail")).toBe(2);
      // Neither answer of another request re-registered the context nor reached the host.
      expect(service.requestsOf("register", INJECTED)).toHaveLength(registrations);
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
      const reads = service.requestsOf("catchup", REPAIR).length;
      expect(shown(host, REPAIR.sid)).toEqual([first.digest]);
      clock.advance(periods.heartbeatMs);
      await until("the lost copy handled", () => shown(host, REPAIR.sid).length === 2);
      expect(shown(host, REPAIR.sid)).toEqual([first.digest, lost.digest]);
      expect(service.requestsOf("catchup", REPAIR).length).toBe(reads + 1);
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
      const gate = connectionGate();
      gate.hold("deadletter");
      // The read's accounted writes follow the last copy's: the row reads that copy's own write.
      const watch = await watchPositionTimes(harness, INPUT);
      try {
        const clock: DrivenClock = drivenClock(START_MS);
        const session = await startSession({
          cluster,
          user: INPUT,
          clock,
          host: recorder.host,
          periods,
          token: INPUT_TOKEN,
          connect: gate.connect,
        });
        sessions.push(session);
        const firstDeadLetter = await until(
          "the first refused copy's dead letter sent",
          () => gate.held("deadletter")[0]
        );
        expect(decodeCatchup("CatchupDeadLetterRequest", firstDeadLetter.data)).toMatchObject({
          mailbox_seq: refused[0]?.seq,
          reason: AGENT_INPUT_REFUSED,
          detail: "other_session",
        });
        // The last copy's call goes on beside the dead letters, but its receipt waits behind the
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
        expect(watch.writes.filter((write) => write.position.outcome === "refused")).toEqual([]);
        expect(watch.writes.filter((write) => write.position.mailbox_seq > peer.seq)).toEqual([]);
        expect(gate.release("deadletter")).toBe(refused.length);
        // The last copy's write follows every refused copy's, each written once its dead letter is.
        const position = await until("the last copy's write", () =>
          watch.writes.find((write) => write.position.mailbox_seq === last.seq)
        );
        expect(position.position.outcome).toBe("handled");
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
        const mailboxStreamId = await cluster.mailboxStreamId();
        const storedAts = await Promise.all(refused.map((copy) => copyStoredAt(harness, copy.seq)));
        expect(service.requestsOf("deadletter", INPUT).map((record) => record.body)).toEqual(
          refused.map((copy, index) => ({
            request_id: expect.any(String),
            mailbox_seq: copy.seq,
            mailbox_stream_id: mailboxStreamId,
            stored_at: storedAts[index],
            reason: AGENT_INPUT_REFUSED,
            detail: planted[index]?.case,
          }))
        );
        // The service stores the dead letters it is sent together in the order it gets to each.
        const storedLetters = (await deadLettersOf(harness, INPUT)).sort(
          (a, b) => a.record.mailbox_seq - b.record.mailbox_seq
        );
        expect(storedLetters.map(({ record }) => record)).toEqual(
          refused.map((copy, index) => ({
            recipient_session_id: INPUT.sid,
            recipient_context_id: INPUT.ctx,
            mailbox_subject: sessionMailboxSubject(INPUT.sid, INPUT.ctx),
            mailbox_seq: copy.seq,
            mailbox_stream_id: mailboxStreamId,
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
          expect(watch.at(letter.storedAt)?.mailbox_seq).toBeLessThan(letter.record.mailbox_seq);
        }
        expect(session.counters().refused).toMatchObject({
          other_session: 1,
          project_mismatch: 1,
          unsupported_version_or_kind: 2,
          malformed: 1,
          role_mailbox: 0,
        });
      } finally {
        gate.release("deadletter");
        watch.stop();
      }
    });

    // A library that read the publisher's agent-input value would hand the host this copy as an
    // instruction for the session.
    test("a copy that carries its publisher's agent-input Envoy-Origin-Subject beside the one fan-out wrote is dropped and counted as duplicate_header: it reaches no host and is not dead-lettered", async () => {
      const { host, session, leftOut } = await begin(DUAL_ORIGIN);
      await until(
        "the context's first read",
        () => service.requestsOf("catchup", DUAL_ORIGIN).length > 0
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
      // the host. The case leaves out the reports of the first registration's challenges, each
      // asked for before it committed.
      expect(host.events().filter((event) => event.item === "copy")).toEqual([]);
      expect(host.reports()).toHaveLength(leftOut());
      expect(service.requestsOf("deadletter", DUAL_ORIGIN)).toEqual([]);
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
        () => service.requestsOf("catchup", ROLE_INPUT).length > 0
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
            service.requestsOf("deadletter", ROLE_INPUT).length > 0 ||
            recorder.copies.some((copy) => copy.mailbox.sequence === planted.sequence)
        );
        expect(service.requestsOf("deadletter", ROLE_INPUT)).toEqual([]);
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
        expect(await deadLettersOf(harness, ROLE_INPUT)).toEqual([]);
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
      const gate = connectionGate();
      gate.hold("deadletter");
      const watch = await watchPositionTimes(harness, ENVELOPE);
      try {
        const session = await startSession({
          cluster,
          user: ENVELOPE,
          clock: drivenClock(START_MS),
          host: recorder.host,
          periods,
          connect: gate.connect,
        });
        sessions.push(session);
        const refusedDigests = refused.map(({ copy }) => copy.digest);
        const firstDeadLetter = await until("the first refused envelope's dead letter sent", () => {
          if (recorder.copies.some((copy) => refusedDigests.includes(copy.publicationDigest))) {
            throw new Error("a refused envelope reached the host");
          }
          return gate.held("deadletter")[0];
        });
        expect(decodeCatchup("CatchupDeadLetterRequest", firstDeadLetter.data)).toMatchObject({
          mailbox_seq: refused[0]?.copy.seq,
          reason: "envelope_refused",
          detail: expect.stringContaining("payload_summary"),
        });
        // The last copy's call goes on beside the dead letters, but its receipt waits behind the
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
        expect(watch.writes.filter((write) => write.position.outcome === "refused")).toEqual([]);
        expect(watch.writes.filter((write) => write.position.mailbox_seq > line.seq)).toEqual([]);
        expect(gate.release("deadletter")).toBe(refused.length);
        // The last copy's write follows every refused copy's, each written once its dead letter is.
        const position = await until("the last copy's write", () =>
          watch.writes.find((write) => write.position.mailbox_seq === last.seq)
        );
        expect(position.position.outcome).toBe("handled");
        expect(shown(stand, ENVELOPE.sid)).toEqual([line.digest, last.digest]);
        expect(
          recorder.copies.map(
            (copy) => JSON.parse(new TextDecoder().decode(copy.envelope)).payload_summary
          )
        ).toEqual(["a one-line message", "last"]);
        const mailboxStreamId = await cluster.mailboxStreamId();
        const storedAts = await Promise.all(
          refused.map(({ copy }) => copyStoredAt(harness, copy.seq))
        );
        expect(service.requestsOf("deadletter", ENVELOPE).map((record) => record.body)).toEqual(
          refused.map(({ copy, detail }, index) => ({
            request_id: expect.any(String),
            mailbox_seq: copy.seq,
            mailbox_stream_id: mailboxStreamId,
            stored_at: storedAts[index],
            reason: "envelope_refused",
            detail,
          }))
        );
        // The service stores the dead letters it is sent together in the order it gets to each.
        const storedLetters = (await deadLettersOf(harness, ENVELOPE)).sort(
          (a, b) => a.record.mailbox_seq - b.record.mailbox_seq
        );
        expect(storedLetters.map(({ record }) => record)).toEqual(
          refused.map(({ copy, detail }) => ({
            recipient_session_id: ENVELOPE.sid,
            recipient_context_id: ENVELOPE.ctx,
            mailbox_subject: sessionMailboxSubject(ENVELOPE.sid, ENVELOPE.ctx),
            mailbox_seq: copy.seq,
            mailbox_stream_id: mailboxStreamId,
            publication_digest: copy.digest,
            origin_subject: topic,
            origin_project: PROJECT,
            reason: "envelope_refused",
            detail,
          }))
        );
        for (const letter of storedLetters) {
          expect(watch.at(letter.storedAt)?.mailbox_seq).toBeLessThan(letter.record.mailbox_seq);
        }
        expect(session.counters().envelopeRefused).toBe(2);
        expect(
          watch.writes
            .filter((write) => write.position.outcome === "refused")
            .map((write) => write.position.mailbox_seq)
        ).toEqual(refused.map(({ copy }) => copy.seq));
      } finally {
        gate.release("deadletter");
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
        () => service.requestsOf("catchup", ROLE_ENVELOPE).length > 0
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
            service.requestsOf("deadletter", ROLE_ENVELOPE).length > 0 ||
            recorder.copies.some((copy) => copy.mailbox.sequence === blank.sequence)
        );
        expect(service.requestsOf("deadletter", ROLE_ENVELOPE)).toEqual([]);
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
        expect(await deadLettersOf(harness, ROLE_ENVELOPE)).toEqual([]);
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
      const watch = await watchPositionTimes(harness, FORMATS);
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
      expect(service.requestsOf("deadletter", FORMATS).map((record) => record.body)).toEqual([
        {
          request_id: expect.any(String),
          mailbox_seq: broken.seq,
          mailbox_stream_id: await cluster.mailboxStreamId(),
          stored_at: await copyStoredAt(harness, broken.seq),
          reason: "envelope_refused",
          detail: expect.stringContaining("event_id"),
        },
      ]);
      const letters = await deadLettersOf(harness, FORMATS);
      expect(letters).toEqual([
        {
          recordSeq: expect.any(Number),
          storedAt: expect.any(BigInt),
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
        },
      ]);
      // The copy before it may still be writing its receipt: its call and the dead letter go out
      // together, and only the broken copy's own receipt waits for the dead letter.
      const beforeStore = watch.at(letters[0]?.storedAt ?? 0n);
      watch.stop();
      expect(beforeStore).toEqual(expect.anything());
      expect(beforeStore?.mailbox_seq).toBeLessThan(broken.seq);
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
        () => service.requestsOf("catchup", ROLE_FORMAT).length > 0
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
      expect(service.requestsOf("deadletter", ROLE_FORMAT)).toEqual([]);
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
        token: PREDECESSOR_TOKEN,
      });
      sessions.push(session);
      await until(
        "the context's first read",
        () => service.requestsOf("catchup", ROLE_PARK).length > 0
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

      // The predecessor gone, as the role service's chain answers it and the service's own live
      // tests set it: its copies stored before its end, an hour on, are the successor's.
      await service.chains.set(sid, [
        {
          Successor: sid,
          Predecessor: ROLE_PARK_PREDECESSOR.sid,
          EffectiveEnd: new Date(Date.now() + 60 * 60 * 1000).toISOString(),
          State: "gone",
        },
      ]);
      const inherited = await storeCopy(cluster, harness, ROLE_PARK_PREDECESSOR, {
        label: "predecessor mail",
      });
      await requestsAnswered(clock, periods);
      clock.advance(periods.heartbeatMs);
      await until("the predecessor's copy shown", () =>
        shown(stand, sid).includes(inherited.digest)
      );
      // An inherited read the service answered `unavailable` goes again under a new request id.
      const served = service
        .requestsOf("inherited", ROLE_PARK)
        .filter(
          (read) =>
            read.answer === undefined || unavailableRefusal("inherited", read.answer) === undefined
        );
      expect(served).toHaveLength(1);
      expect(waits()).toEqual([
        expect.objectContaining({ session: sid, format: 2, replay: false }),
      ]);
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
      expect(
        stand_.receipts.slice(receipts).map((receipt) => receipt.request?.receipt_seq)
      ).toEqual([role.sequence]);
      expect(shown(stand, sid)).not.toContain(after.digest);
      expect(waits()).toEqual([
        expect.objectContaining({ session: sid, key: newer.digest, format: 2, replay: false }),
      ]);
      expect(session.counters()).toMatchObject({ newerFormat: 1, envelopeRefused: 0 });
    });

    /**
     * Retires `user`'s context as another instance of its session does: a second session of the
     * context, whose host follows `follows` as the first one's registration did, so its
     * registration is the one in force again, ends, and its end retires the context. Returns the
     * retirement's sequence in ENVOY_NOTIFICATIONS.
     */
    async function retireByAnotherInstance(
      user: NativeSessionUser,
      follows: readonly string[]
    ): Promise<number> {
      const reads = service.requestsOf("catchup", user).length;
      const other = await begin(user, { follows });
      await until(
        "the other instance's first read",
        () => service.requestsOf("catchup", user).length > reads
      );
      const report = await settled("the other instance's end", endNativeSession([other.session]));
      const [retirement] = report.contexts;
      const last = retirement?.attempts.at(-1);
      if (!retirement?.retired || last?.type !== "answer" || !("result" in last.reply)) {
        throw new Error(`the other instance's end retired nothing: ${JSON.stringify(report)}`);
      }
      return last.reply.result.seq;
    }

    test("a tail check answering a retired or an unknown challenge reports one gap of each kind, then registers the context again with the follow set its first registration took from the host and `acknowledges`, a new change under a change id of its own", async () => {
      const follows = [`notifications.issue.${PROJECT}.${PROJECT}-9`];
      const retired = await begin(RETIRED, { follows });
      const unknown = await begin(UNKNOWN, { follows });
      for (const user of [RETIRED, UNKNOWN]) {
        await until(
          "the context's first read",
          () => service.requestsOf("catchup", user).length > 0
        );
      }
      await requestsAnswered(retired.clock, periods);
      await requestsAnswered(unknown.clock, periods);
      // The cases leave out the reports of each first registration's challenges, each asked for
      // before it committed.
      const leftOut = [retired.leftOut(), unknown.leftOut()];
      // Emptied, the host's follows are not what the library sends: it holds its own follow set.
      retired.host.setFollows([]);
      unknown.host.setFollows([]);
      // Another instance retires RETIRED's context, and a restore of the context records leaves
      // UNKNOWN's head marked lost.
      const retirementSeq = await retireByAnotherInstance(RETIRED, follows);
      await loseHead(harness, UNKNOWN, "kept");
      const registered = [RETIRED, UNKNOWN].map(
        (user) => service.requestsOf("register", user).length
      );
      const heads = await Promise.all([RETIRED, UNKNOWN].map((user) => readHead(harness, user)));
      retired.host.authorityUnavailable(true);
      unknown.host.authorityUnavailable(true);
      retired.clock.advance(periods.heartbeatMs);
      unknown.clock.advance(periods.heartbeatMs);
      for (const [index, [user, host, clock, gap]] of (
        [
          [
            RETIRED,
            retired.host,
            retired.clock,
            { kind: "context_retired", ctx: RETIRED.ctx, retirementSeq: BigInt(retirementSeq) },
          ],
          [UNKNOWN, unknown.host, unknown.clock, { kind: "context_unknown", ctx: UNKNOWN.ctx }],
        ] as const
      ).entries()) {
        const before = registered[index] ?? 0;
        try {
          await until(
            "the report's retry armed, or a registration sent before the report succeeded",
            () =>
              clock.pending().some((timer) => timer.ms === periods.hostRetryMs) ||
              service.requestsOf("register", user).length > before
          );
          await requestsAnswered(clock, periods);
          expect(service.requestsOf("register", user)).toHaveLength(before);
          expect(await readHead(harness, user)).toEqual(heads[index]);
          expect(contextGapsShown(host, user.sid)).toHaveLength(leftOut[index] ?? 0);
          expect(host.reports().at(-1)).toMatchObject({ mailbox: "context", ...gap });
        } finally {
          host.authorityUnavailable(false);
        }
        clock.advance(periods.hostRetryMs);
        await until(
          "the context registered again",
          () => service.requestsOf("register", user).length === before + 1
        );
        const [first, again] = service.requestsOf("register", user).slice(before - 1);
        expect(again?.body).toMatchObject({
          topics: follows,
          acknowledges: { reason: gap.kind === "context_retired" ? "retired" : "unknown" },
        });
        // The registration again is a new change: its change id is a new draw.
        expect(changeIn(first)).toMatch(/^[0-9a-f]{32}$/);
        expect(changeIn(again)).toMatch(/^[0-9a-f]{32}$/);
        expect(changeIn(again)).not.toBe(changeIn(first));
        // Only the context's own gaps count here: a registration answered with no accounted_at
        // has its first read report a retention gap as well.
        const firstReports = leftOut[index] ?? 0;
        await until(
          "the context gap shown",
          () => contextGapsShown(host, user.sid).length === firstReports + 1
        );
        expect(
          host
            .reports()
            .filter((report) => report.mailbox === "context")
            .slice(firstReports)
        ).toEqual([
          expect.objectContaining({ mailbox: "context", ...gap }),
          expect.objectContaining({ mailbox: "context", ...gap }),
        ]);
      }
      // A later check, of the registered context, reports nothing more.
      for (const [user, clock] of [
        [RETIRED, retired.clock],
        [UNKNOWN, unknown.clock],
      ] as const) {
        await requestsAnswered(clock, periods);
        const tails = service.requestsOf("tail", user).length;
        clock.advance(periods.heartbeatMs);
        await until(
          "the next heartbeat's tail check",
          () => service.requestsOf("tail", user).length > tails
        );
        await requestsAnswered(clock, periods);
      }
      expect(contextGapsShown(retired.host, RETIRED.sid)).toHaveLength((leftOut[0] ?? 0) + 1);
      expect(contextGapsShown(unknown.host, UNKNOWN.sid)).toHaveLength((leftOut[1] ?? 0) + 1);
      expect(service.requestsOf("register", RETIRED)).toHaveLength((registered[0] ?? 0) + 1);
      expect(service.requestsOf("register", UNKNOWN)).toHaveLength((registered[1] ?? 0) + 1);
    });
  }
);

// The protocol check names a catch-up stand-in for the transfer_pending case, so this row keeps
// it.
describe.skipIf(!takesStandInRows)(
  "the native session's protocol case of transfer_pending, on the catch-up stand-in",
  () => {
    const cluster = nativeCluster(clusterDirectory, { sessions: [PENDING] });
    const periods = nativePeriods();
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
    let catchup: CatchupStandIn;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        catchup = await catchupStandIn({ connection: await store("catchup") });
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
        await catchup?.close().catch(() => {});
      },
    });

    test("a registration answered transfer_pending twice is sent again after each interval of the injected clock with no gap and no delivery, then meets the new context's challenge, is admitted after it and its mail delivered", async () => {
      const copy = await storeCopy(cluster, harness, PENDING, { label: "pending" });
      // No period of the session is this long, so a wait of it on the clock is the retry's.
      const retryAfterMs = 7_000;
      catchup.refuse("register", { refused: "transfer_pending", retry_after_ms: retryAfterMs }, 2);
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      sessions.push(await startSession({ cluster, user: PENDING, clock, host, periods }));
      for (const sent of [1, 2]) {
        await until(`registration ${sent}'s retry armed on the injected clock`, () =>
          clock.pending().some((timer) => timer.ms === retryAfterMs)
        );
        expect(clock.pending()).toContainEqual({
          dueAt: clock.now() + retryAfterMs,
          ms: retryAfterMs,
        });
        expect(catchup.requestsOf("register", PENDING)).toHaveLength(sent);
        expect(host.events().filter((event) => event.item !== "source")).toEqual([]);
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
      // Nothing but the start's saved source place reached the host before the registration's
      // interval ran out twice.
      const after = host.events().filter((event) => event.item !== "source");
      expect(after.every((event) => event.at >= START_MS + 2 * retryAfterMs)).toBe(true);
    });
  }
);

// The dead-letter check's cases d1 to d4 name a catch-up stand-in, which refuses, defers and
// loses a dead letter's answer and answers by the request's stream identity.
describe.skipIf(!takesStandInRows)(
  "the native session's dead-letter cases d1 to d4, on the catch-up stand-in",
  () => {
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [
        DEAD_GONE,
        DEAD_BAD,
        DEAD_BAD_RESTART,
        ...DEAD_HELD.map(({ code }) => deadHeldUser(code)),
        DEAD_UNLISTED,
        DEAD_RETIRED,
        DEAD_UNKNOWN,
        DEAD_RETRIED,
        DEAD_RESTORED,
        DEAD_FILLER,
      ],
    });
    const periods = nativePeriods();
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
    let catchup: CatchupStandIn;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        catchup = await catchupStandIn({ connection: await store("catchup") });
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
        await catchup?.close().catch(() => {});
      },
    });

    afterEach(async () => {
      catchup.release();
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    /** `user`'s session on a driven clock and a host of its own, closed by the teardown. */
    async function begin(user: NativeSessionUser) {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const session = await startSession({ cluster, user, clock, host, periods });
      sessions.push(session);
      return { clock, host, session };
    }

    /** Stores, in `user`'s mailbox, a copy the library refuses for good, at a time whose ninth
     *  fractional digit is not zero, and a further copy. */
    async function refusedThenFurther(user: NativeSessionUser) {
      const { copy: refused, storedAt } = await storeCopyToTheNanosecond(cluster, harness, user, {
        label: "refused",
        envelope: NO_JSON,
      });
      const further = await storeCopy(cluster, harness, user, { label: "further" });
      return { refused, storedAt, further };
    }

    /** What a spy on `console.error` holds: the arguments of each call. */
    interface ErrorSpy {
      readonly mock: { readonly calls: readonly (readonly unknown[])[] };
    }

    /** The ERROR lines the library logged of the dead letter of the copy at `seq`. */
    function errorLines(errors: ErrorSpy, seq: number): string[] {
      return errors.mock.calls
        .map((call) => String(call[0]))
        .filter((line) => line.startsWith("ERROR ") && line.includes(` mailbox_seq ${seq} `));
    }

    /** The refusals that end a dead letter with no record. */
    type Ending = "copy_not_found" | "bad_request";

    /** The counts of the refusals that ended a dead letter: `code` once where one is given, and
     *  no other. */
    function endedBy(code?: Ending): Record<Ending, number> {
      return {
        copy_not_found: code === "copy_not_found" ? 1 : 0,
        bad_request: code === "bad_request" ? 1 : 0,
      };
    }

    /** d1 and d2's pass: the dead letter of `refused` was asked once, under the frame's stream
     *  identity, and its refusal `code` ended it: counted once, one ERROR line, no record and no
     *  refused write, and the position passed the further copy, which the host got. */
    async function endedOnce(
      user: NativeSessionUser,
      started: Awaited<ReturnType<typeof begin>>,
      copies: Awaited<ReturnType<typeof refusedThenFurther>>,
      code: Ending,
      watch: Awaited<ReturnType<typeof watchPosition>>,
      errors: ErrorSpy
    ) {
      const { refused, storedAt, further } = copies;
      await positionWhen(harness, user, "the position past the further copy", (p) => {
        return p.mailbox_seq >= further.seq;
      });
      expect(shown(started.host, user.sid)).toEqual([further.digest]);
      expect(catchup.requestsOf("deadletter", user).map((record) => record.request)).toEqual([
        {
          request_id: expect.any(String),
          mailbox_seq: refused.seq,
          mailbox_stream_id: await cluster.mailboxStreamId(),
          stored_at: storedAt,
          reason: "envelope_refused",
          detail: expect.any(String),
        },
      ]);
      expect(catchup.deadLettersOf(user)).toEqual([]);
      expect(started.session.counters().deadLetterRefusals).toEqual(endedBy(code));
      const lines = errorLines(errors, refused.seq);
      expect(lines).toHaveLength(1);
      expect(lines[0]).toContain(code);
      expect(lines[0]).toContain("envelope_refused");
      expect(lines[0]).toContain(refused.digest);
      expect(watch.writes.filter((write) => write.outcome === "refused")).toEqual([]);
      expect(
        watch.writes.filter(
          (write) =>
            (write.mailbox_seq === refused.seq || write.read_seq === refused.seq) &&
            write.outcome === "handled"
        )
      ).toEqual([]);
      expect(started.host.record().sessions[user.sid]?.copies[refused.digest]).toBeUndefined();
    }

    test("(d1) a dead letter answered copy_not_found, its copy gone from the mailbox by its time limit when the request arrives, is asked once and ends: counted by its code, one ERROR line, no refused write, and the host gets the further copy", async () => {
      const copies = await refusedThenFurther(DEAD_GONE);
      catchup.defer("deadletter");
      const errors = spyOn(console, "error").mockImplementation(() => {});
      const watch = await watchPosition(harness, DEAD_GONE);
      try {
        const started = await begin(DEAD_GONE);
        await until(
          "the dead letter asked",
          () => catchup.requestsOf("deadletter", DEAD_GONE).length > 0
        );
        const jsm = await jetstreamManager(harness, { checkAPI: false });
        await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, copies.refused.seq);
        expect(catchup.release("deadletter")).toBe(1);
        await endedOnce(DEAD_GONE, started, copies, "copy_not_found", watch, errors);
      } finally {
        watch.stop();
        errors.mockRestore();
      }
    });

    test("(d2) a dead letter answered bad_request is asked once and ends: counted by its code, one ERROR line, no refused write, and the host gets the further copy", async () => {
      const copies = await refusedThenFurther(DEAD_BAD);
      catchup.refuse("deadletter", { code: "bad_request" });
      const errors = spyOn(console, "error").mockImplementation(() => {});
      const watch = await watchPosition(harness, DEAD_BAD);
      try {
        const started = await begin(DEAD_BAD);
        await endedOnce(DEAD_BAD, started, copies, "bad_request", watch, errors);
      } finally {
        watch.stop();
        errors.mockRestore();
      }
    });

    /** `user`'s session once its context is activated, so a copy stored after comes live and no
     *  read's end moves the position past it. */
    async function activated(user: NativeSessionUser) {
      const started = await begin(user);
      await positionWhen(harness, user, "the context activated", (p) => p.activated === true);
      await requestsAnswered(started.clock, periods);
      return started;
    }

    async function stopAll(): Promise<void> {
      for (const session of sessions.splice(0)) await session.close();
    }

    test("(d2, restart) a dead letter answered bad_request moves the position past its copy at once, as accounted, so a start before any other mail does not meet the copy again: one request, one count and one ERROR line", async () => {
      const user = DEAD_BAD_RESTART;
      const errors = spyOn(console, "error").mockImplementation(() => {});
      const first = await activated(user);
      const watch = await watchPosition(harness, user);
      try {
        catchup.refuse("deadletter", { code: "bad_request" });
        const refused = await storeCopy(cluster, harness, user, {
          label: "refused",
          envelope: NO_JSON,
        });
        await positionWhen(harness, user, "the position past the copy", (p) => {
          return p.mailbox_seq === refused.seq;
        });
        await until("its write watched", () => watch.writes.at(-1)?.mailbox_seq === refused.seq);
        expect(watch.writes.at(-1)).toMatchObject({
          outcome: "accounted",
          activated: true,
          read_seq: refused.seq,
        });
        expect(first.session.counters().deadLetterRefusals).toEqual(endedBy("bad_request"));
        await stopAll();
        const again = await activated(user);
        const further = await storeCopy(cluster, harness, user, { label: "further" });
        await until("the further copy", () => shown(again.host, user.sid).includes(further.digest));
        expect(catchup.requestsOf("deadletter", user)).toHaveLength(1);
        expect(again.session.counters().deadLetterRefusals).toEqual(endedBy());
        expect(errorLines(errors, refused.seq)).toHaveLength(1);
      } finally {
        watch.stop();
        errors.mockRestore();
      }
    });

    for (const { code, later } of DEAD_HELD) {
      test(`(e, ${code}) a dead letter answered ${code}, which ends nothing and names no retry, holds its copy: the session runs on, no position passes the copy through the next heartbeat's tail check, each answer is counted and one ERROR line logged, after a restart the copy comes again, and once ${later === undefined ? "an answer stores the dead letter the position passes it, with no further line," : `${later} ends the dead letter, with a line of its own, the position passes it as accounted`} and the later mail's receipt follows`, async () => {
        const user = deadHeldUser(code);
        const errors = spyOn(console, "error").mockImplementation(() => {});
        const asked = () => catchup.requestsOf("deadletter", user).length;
        const first = await activated(user);
        const watch = await watchPosition(harness, user);
        try {
          catchup.refuse("deadletter", { code }, 3);
          const refused = await storeCopy(cluster, harness, user, {
            label: "refused",
            envelope: NO_JSON,
          });
          const further = await storeCopy(cluster, harness, user, { label: "further" });
          const pause = async (clock: DrivenClock, times: number) => {
            await until(`answer ${times}`, () => asked() === times);
            const armed = await until("the pause armed", () =>
              clock.pending().find((timer) => timer.ms === periods.unavailableRetryMs)
            );
            clock.advance(armed.dueAt - clock.now());
          };
          await pause(first.clock, 1);
          await until("the second answer", () => asked() === 2);
          const tails = catchup.requestsOf("tail", user).length;
          const beat = await until("the heartbeat armed", () =>
            first.clock.pending().find((timer) => timer.ms === periods.heartbeatMs)
          );
          // The heartbeat is past the pause, so the third request goes before it.
          first.clock.advance(beat.dueAt - first.clock.now());
          await until("the heartbeat's tail check", () => {
            return catchup.requestsOf("tail", user).length > tails;
          });
          await until(
            "the third answer",
            () => first.session.counters().deadLetterHolds[code] === 3
          );
          expect(watch.writes.filter((write) => write.mailbox_seq >= refused.seq)).toEqual([]);
          expect(first.session.counters().deadLetterHolds).toEqual({
            not_native: 0,
            restricted_lane: 0,
            subject_not_visible: 0,
            other_project: 0,
            [code]: 3,
          });
          expect(first.session.counters().deadLetterRefusals).toEqual(endedBy());
          const lines = errorLines(errors, refused.seq);
          expect(lines).toHaveLength(1);
          expect(lines[0]).toContain(code);
          await stopAll();

          if (later !== undefined) catchup.refuse("deadletter", { code: later });
          const again = await begin(user);
          await until("the later mail passed", () =>
            watch.writes.some((write) => write.mailbox_seq === further.seq)
          );
          expect(asked()).toBe(4);
          expect(catchup.deadLettersOf(user)).toHaveLength(later === undefined ? 1 : 0);
          expect(shown(again.host, user.sid)).toContain(further.digest);
          const passed = watch.writes.find((write) => write.read_seq >= refused.seq);
          expect(passed?.outcome).toBe(later === undefined ? "refused" : "accounted");
          expect(errorLines(errors, refused.seq)).toHaveLength(later === undefined ? 1 : 2);
        } finally {
          watch.stop();
          errors.mockRestore();
        }
      });
    }

    test("(e, unlisted) a dead letter answered a code outside the contracts' list is not answered: the answer is dropped and counted as malformed, nothing passes the copy, and the same request goes again after the answer wait and stores the dead letter", async () => {
      const user = DEAD_UNLISTED;
      const errors = spyOn(console, "error").mockImplementation(() => {});
      const { refused, further } = await refusedThenFurther(user);
      const watch = await watchPosition(harness, user);
      try {
        catchup.defer("deadletter");
        const { clock, session } = await begin(user);
        const asked = await until(
          "the dead letter",
          () => catchup.requestsOf("deadletter", user)[0]
        );
        answerUnlisted(harness, asked);
        await until("the dropped answer", () => session.counters().inbox.undecodable_answer === 1);
        expect(Object.values(session.counters().deadLetterHolds)).toEqual([0, 0, 0, 0]);
        expect(session.counters().deadLetterRefusals).toEqual(endedBy());
        expect(watch.writes.filter((write) => write.mailbox_seq >= refused.seq)).toEqual([]);
        clock.advance(periods.catchupAnswerWaitMs);
        await positionWhen(harness, user, "the position past the further copy", (p) => {
          return p.mailbox_seq >= further.seq;
        });
        const requests = catchup.requestsOf("deadletter", user).map((record) => record.request);
        expect(requests).toEqual([asked.request, asked.request]);
        expect(catchup.deadLettersOf(user)).toHaveLength(1);
        const passed = watch.writes.filter((write) => write.mailbox_seq === refused.seq);
        expect(passed.map((write) => write.outcome)).toEqual(["refused"]);
        expect(errorLines(errors, refused.seq)).toEqual([]);
      } finally {
        watch.stop();
        errors.mockRestore();
      }
    });

    test("(d3) a dead letter answered unavailable once and given no answer once is asked again, the same request, until it is stored: the position passes the refused copy, and the further copy's receipt is written, only then, with the outcome refused", async () => {
      const { refused, storedAt, further } = await refusedThenFurther(DEAD_RETRIED);
      // No period of the session is this long, so a wait of it on the clock is the retry's.
      const retryAfterMs = 7_000;
      catchup.refuse("deadletter", { code: "unavailable", retry_after_ms: retryAfterMs });
      const watch = await watchPosition(harness, DEAD_RETRIED);
      try {
        const { clock, host, session } = await begin(DEAD_RETRIED);
        await until(
          "the unavailable answer's retry armed",
          () =>
            catchup.requestsOf("deadletter", DEAD_RETRIED).length === 1 &&
            clock.pending().some((timer) => timer.ms === retryAfterMs)
        );
        catchup.defer("deadletter");
        clock.advance(retryAfterMs);
        await until(
          "the dead letter asked again, with no answer",
          () =>
            catchup.requestsOf("deadletter", DEAD_RETRIED).length === 2 &&
            clock.pending().some((timer) => timer.ms === periods.catchupAnswerWaitMs)
        );
        expect(catchup.deadLettersOf(DEAD_RETRIED)).toEqual([]);
        expect(watch.writes.filter((write) => write.mailbox_seq >= refused.seq)).toEqual([]);
        clock.advance(periods.catchupAnswerWaitMs);
        await positionWhen(harness, DEAD_RETRIED, "the position past the further copy", (p) => {
          return p.mailbox_seq >= further.seq;
        });
        const requests = catchup.requestsOf("deadletter", DEAD_RETRIED);
        expect(requests).toHaveLength(3);
        expect(new Set(requests.map((record) => JSON.stringify(record.request))).size).toBe(1);
        expect(requests[0]?.request).toEqual({
          request_id: expect.any(String),
          mailbox_seq: refused.seq,
          mailbox_stream_id: await cluster.mailboxStreamId(),
          stored_at: storedAt,
          reason: "envelope_refused",
          detail: expect.any(String),
        });
        const [letter, ...more] = catchup.deadLettersOf(DEAD_RETRIED);
        expect(more).toEqual([]);
        expect(letter?.record.mailbox_seq).toBe(refused.seq);
        expect(letter?.positionBeforeStore?.mailbox_seq ?? 0).toBeLessThan(refused.seq);
        // The first write at each copy's sequence, in order: a later write that keeps the
        // position, as a watermark's, repeats its outcome.
        const firstWrites = new Map<number, string | undefined>();
        for (const write of watch.writes) {
          if (![refused.seq, further.seq].includes(write.mailbox_seq)) continue;
          if (!firstWrites.has(write.mailbox_seq))
            firstWrites.set(write.mailbox_seq, write.outcome);
        }
        expect([...firstWrites]).toEqual([
          [refused.seq, "refused"],
          [further.seq, "handled"],
        ]);
        expect(shown(host, DEAD_RETRIED.sid)).toEqual([further.digest]);
        expect(session.counters().deadLetterRefusals).toEqual(endedBy());
      } finally {
        watch.stop();
      }
    });

    // A refusal `retired` names the retirement record in force, which the contracts require.
    for (const [user, refusal] of [
      [DEAD_RETIRED, { code: "retired", retirement_seq: 1 }],
      [DEAD_UNKNOWN, { code: "unknown" }],
    ] as const) {
      const { code } = refusal;
      test(`(d7, ${code}) a dead letter answered ${code} passes no copy: the context registers again, meets the copy again and dead-letters it, and only then does the position pass it`, async () => {
        const { refused, storedAt, further } = await refusedThenFurther(user);
        catchup.refuse("deadletter", refusal);
        const watch = await watchPosition(harness, user);
        try {
          const { host, session } = await begin(user);
          await until("the dead letter stored", () => catchup.deadLettersOf(user).length > 0);
          await positionWhen(harness, user, "the position past the further copy", (p) => {
            return p.mailbox_seq >= further.seq;
          });
          expect(catchup.requestsOf("register", user).length).toBeGreaterThan(1);
          const requests = catchup.requestsOf("deadletter", user);
          expect(requests).toHaveLength(2);
          for (const { request } of requests) {
            expect(request).toMatchObject({
              mailbox_seq: refused.seq,
              mailbox_stream_id: await cluster.mailboxStreamId(),
              stored_at: storedAt,
              reason: "envelope_refused",
            });
          }
          const [letter, ...more] = catchup.deadLettersOf(user);
          expect(more).toEqual([]);
          expect(letter?.record.mailbox_seq).toBe(refused.seq);
          expect(letter?.positionBeforeStore?.mailbox_seq ?? 0).toBeLessThan(refused.seq);
          // The first write at each copy's sequence: the further copy's call may have gone before
          // the context registered again, and the host then answers it already-applied.
          const firstWrites = new Map<number, string | undefined>();
          for (const write of watch.writes) {
            if (![refused.seq, further.seq].includes(write.mailbox_seq)) continue;
            if (!firstWrites.has(write.mailbox_seq)) {
              firstWrites.set(write.mailbox_seq, write.outcome);
            }
          }
          expect([...firstWrites.keys()]).toEqual([refused.seq, further.seq]);
          expect(firstWrites.get(refused.seq)).toBe("refused");
          expect(firstWrites.get(further.seq)).toMatch(/^(handled|repeat)$/);
          expect(shown(host, user.sid)).toEqual([further.digest]);
          expect(session.counters().deadLetterRefusals).toEqual(endedBy());
        } finally {
          watch.stop();
        }
      });
    }

    test("(d4) a dead letter answered unavailable, with ENVOY_MAILBOXES then restored under a new identity that holds another copy of the session at its sequence, ends with no outcome once the library holds the new identity: no request names the earlier identity after that, the copy_not_found that comes late for the request out before changes nothing, the host gets the other copy, no dead letter is stored for it, and the copy the rebuild stores again is refused again, with a dead letter under the new identity", async () => {
      const retryAfterMs = 7_000;
      const oldIdentity = await cluster.mailboxStreamId();
      // Catch-up keeps no record of a stream it no longer serves, and answers each dead letter of
      // it unavailable, so a library that asks again under that identity asks without end.
      catchup.refuseDeadLettersOf(oldIdentity, {
        code: "unavailable",
        retry_after_ms: retryAfterMs,
      });
      const stored = await storeCopyToTheNanosecond(cluster, harness, DEAD_RESTORED, {
        label: "refused",
        envelope: NO_JSON,
      });
      const refused = stored.copy;
      const { clock, host, session } = await begin(DEAD_RESTORED);
      await until(
        "the unavailable answer's retry armed",
        () =>
          catchup.requestsOf("deadletter", DEAD_RESTORED).length === 1 &&
          clock.pending().some((timer) => timer.ms === retryAfterMs)
      );
      // The request asked again after the interval stays unanswered while the stream is replaced.
      catchup.defer("deadletter");
      clock.advance(retryAfterMs);
      await until(
        "the dead letter asked again",
        () => catchup.requestsOf("deadletter", DEAD_RESTORED).length === 2
      );
      const watch = await watchPosition(harness, DEAD_RESTORED);
      try {
        const newIdentity = await cluster.replaceMailboxes();
        for (let seq = 1; seq < refused.seq; seq += 1) {
          await storeCopy(cluster, harness, DEAD_FILLER, { label: `filler ${seq}` });
        }
        const other = await storeCopy(cluster, harness, DEAD_RESTORED, { label: "other" });
        expect(other.seq).toBe(refused.seq);
        await until("the library holds the new identity", () =>
          watch.writes.some((write) => write.mailbox_stream_id === newIdentity)
        );
        // The request out since before is answered now, as catch-up answers it under the new
        // identity: copy_not_found, since it names another.
        catchup.refuseDeadLettersOf(oldIdentity);
        expect(catchup.release("deadletter")).toBe(1);
        await until("the other copy shown", () =>
          shown(host, DEAD_RESTORED.sid).includes(other.digest)
        );
        catchup.refuseDeadLettersOf(oldIdentity, {
          code: "unavailable",
          retry_after_ms: retryAfterMs,
        });
        const restored = await storeCopyToTheNanosecond(
          cluster,
          harness,
          DEAD_RESTORED,
          stored.options
        );
        const again = restored.copy;
        expect(again.digest).toBe(refused.digest);
        // The copy stored again was not republished, so the heartbeat's tail check finds it.
        clock.advance(periods.heartbeatMs);
        await until(
          "the dead letter of the copy stored again",
          () => catchup.deadLettersOf(DEAD_RESTORED).length > 0
        );
        const asked = (seq: number, identity: string, storedAt: string) => ({
          request_id: expect.any(String),
          mailbox_seq: seq,
          mailbox_stream_id: identity,
          stored_at: storedAt,
          reason: "envelope_refused",
          detail: expect.any(String),
        });
        expect(
          catchup.requestsOf("deadletter", DEAD_RESTORED).map((record) => record.request)
        ).toEqual([
          asked(refused.seq, oldIdentity, stored.storedAt),
          asked(refused.seq, oldIdentity, stored.storedAt),
          asked(again.seq, newIdentity, restored.storedAt),
        ]);
        expect(catchup.deadLettersOf(DEAD_RESTORED).map(({ record }) => record)).toEqual([
          expect.objectContaining({
            mailbox_seq: again.seq,
            mailbox_stream_id: newIdentity,
            publication_digest: refused.digest,
          }),
        ]);
        expect(shown(host, DEAD_RESTORED.sid)).toEqual([other.digest]);
        expect(session.counters().deadLetterRefusals).toEqual(endedBy());
        await positionWhen(harness, DEAD_RESTORED, "the refused copy stored again passed", (p) => {
          return p.mailbox_stream_id === newIdentity && p.mailbox_seq >= again.seq;
        });
        // The ended dead letter writes nothing: the only refused write is the copy stored again's.
        expect(
          watch.writes
            .filter((write) => write.outcome === "refused")
            .map((write) => [write.mailbox_stream_id, write.mailbox_seq])
        ).toEqual([[newIdentity, again.seq]]);
      } finally {
        watch.stop();
      }
    });
  }
);
