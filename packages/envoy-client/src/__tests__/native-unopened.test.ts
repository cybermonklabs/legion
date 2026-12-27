import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject } from "@legion/contracts";
import {
  CATCHUP_REPLAY_HEADER,
  ENVOY_MAILBOXES_STREAM,
  FORGED_SOURCE_REASON,
  parseNatsTimeStamp,
  sessionLiveSubject,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
  UNOPENED_REASON,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import {
  deadLettersOf,
  predecessorProgressOf,
  watchPositionTimes,
} from "../../test/native/catchup-records";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import {
  msgHeaders,
  type NativeSessionUser,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { catchupFrame } from "../../test/native/frame-builders";
import { mintingStart, writeGenerationKey } from "../../test/native/generation-key";
import {
  answered,
  called,
  type HostStandIn,
  hostStandIn,
  shown,
} from "../../test/native/host-stand-in";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  copyStoredAt,
  envelopeBody,
  fence,
  notificationsOn,
  PROJECT,
  positionWhen,
  readPosition,
  replaceMailboxesSettled,
  requestsAnswered,
  START_MS,
  type StoredCopy,
  serverOf,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { type NativePeriods, nativePeriods } from "../native/clock";
import type { HandleOutcome, NativeCopy, NativeHost } from "../native/host";
import { randomId128 } from "../native/ids";
import type { AgentStreamControl, NativeSession } from "../native/session";

// The end `unopened` of a session message, on the three-server cluster with the catch-up service: a
// message that may already have run waits for the agent to open it, the host answers `wait`
// meanwhile, and once it answers `unopened` the library stores the dead letter, passes the message
// with outcome `gap` and lets the later mail go on. The library ends no wait by itself. The rows of
// a role's message are in native-roles-retention.test.ts. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 src/__tests__/native-unopened.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-unopened-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const HOUR_MS = 60 * 60 * 1000;
/** No heartbeat or presence put falls inside a row's moves of the clock unless it means one. */
const periods = nativePeriods({ heartbeatMs: 240 * HOUR_MS, presenceMs: 240 * HOUR_MS });
/** A scope under which the service judges a predecessor's copies inheritable. */
const TOKEN_OF_ALL: TokenAnswer = { ...TOKEN, scope: "person" };

function contextOf(sid: string): NativeSessionUser {
  return { sid, ctx: tokenAnswerContextId(TOKEN_OF_ALL, sid) };
}

const OWN = contextOf("sess-unopened-own");
const HELD = contextOf("sess-unopened-held");
const CRASHED = contextOf("sess-unopened-crashed");
const REFUSED = contextOf("sess-unopened-refused");
const SUCCESSOR = contextOf("sess-unopened-successor");
const ENDED = contextOf("sess-unopened-ended");
const GONE = contextOf("sess-unopened-gone");
const EARLY = contextOf("sess-unopened-early");
const PATIENT = contextOf("sess-unopened-patient");
const OTHER = contextOf("sess-unopened-other-reason");
const REPLAYED = contextOf("sess-unopened-replayed");
const REPLACED = (["gone from", "kept in"] as const).map((copy) => ({
  copy,
  user: contextOf(`sess-unopened-replaced-${copy.replace(" ", "-")}`),
}));

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the end unopened of a session message, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      catchup: service,
      sessions: [
        OWN,
        HELD,
        CRASHED,
        REFUSED,
        SUCCESSOR,
        GONE,
        EARLY,
        PATIENT,
        OTHER,
        REPLAYED,
        ...REPLACED.map(({ user }) => user),
      ],
    });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
    let origin = START_MS;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        origin = mintingStart(await writeGenerationKey(harness));
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    async function begin(
      user: NativeSessionUser,
      directory: string,
      options: {
        readonly gate?: ConnectionGate;
        readonly periods?: NativePeriods;
        readonly handed?: (host: HostStandIn) => NativeHost;
      } = {}
    ) {
      const clock = drivenClock(origin);
      const host = hostStandIn({ directory, now: () => clock.now() });
      host.mint(user.sid);
      const controls: AgentStreamControl[] = [];
      const copies: NativeCopy[] = [];
      const handed = options.handed?.(host) ?? host;
      const session = await startSession({
        cluster,
        user,
        token: TOKEN_OF_ALL,
        clock,
        controls,
        servers: [serverOf(harness)],
        host: {
          ...handed,
          handle: (copy) => {
            copies.push(copy);
            return handed.handle(copy);
          },
        },
        minter: host,
        periods: options.periods ?? periods,
        ...(options.gate === undefined ? {} : { connect: options.gate.connect }),
      });
      sessions.push(session);
      await positionWhen(harness, user, "the context activated", (p) => p.activated === true);
      await requestsAnswered(clock, options.periods ?? periods);
      return { clock, host, session, controls, copies };
    }

    /** A message to `user` of a session of its own, which a dead letter's notice answers. */
    function store(
      user: NativeSessionUser,
      label: string,
      publicationId: string = randomId128()
    ): Promise<StoredCopy> {
      const topic = agentSubject(PROJECT, user.sid);
      return storeCopy(cluster, harness, user, {
        label,
        publicationId,
        envelope: envelopeBody(topic, `${user.sid}-sender`, { payload_summary: label }),
      });
    }

    /** Stores a message to `user` whose first call `then` decides before the host answers it. */
    async function storeHeld(
      host: HostStandIn,
      user: NativeSessionUser,
      label: string,
      then: (digest: string) => void
    ): Promise<StoredCopy> {
      host.holdCalls(true);
      const copy = await store(user, label);
      await until(`the call of ${label}`, () => host.heldCalls().includes(copy.digest));
      then(copy.digest);
      host.holdCalls(false);
      host.answerHeld(copy.digest);
      return copy;
    }

    /** A message to `user` that may already have run, which the host answered `wait`. */
    async function unresolved(host: HostStandIn, user: NativeSessionUser): Promise<StoredCopy> {
      const copy = await storeHeld(host, user, "may have run", (digest) => host.waitOn(digest));
      await until("the wait", () => answered(host, user.sid, copy.digest).includes("wait"));
      return copy;
    }

    /** Moves `clock` past the host's retry once it is armed. */
    async function askAgain(clock: DrivenClock, on: NativePeriods = periods): Promise<void> {
      const retry = await until("the host's retry armed", () =>
        clock.pending().find((timer) => timer.ms === on.hostRetryMs)
      );
      clock.advance(retry.dueAt - clock.now());
    }

    /** The dead letters stored of `user`'s messages, by mailbox sequence and reason. */
    async function letters(user: NativeSessionUser) {
      return (await deadLettersOf(harness, user)).map(({ record }) => [
        record.mailbox_seq,
        record.reason,
      ]);
    }

    test("(1) the host answers wait and then unopened: the dead letter of reason unopened is stored before the position passes the message, with outcome gap and the source as it was, nothing counts it handled or refused, and the later mail comes in order; each call gives the copy's stored time", async () => {
      const { clock, host, session, copies } = await begin(OWN, hostDirectory());
      const before = (await readPosition(harness, OWN))?.position;
      const watch = await watchPositionTimes(harness, OWN);
      try {
        const first = await unresolved(host, OWN);
        const later = [await store(OWN, "later 1"), await store(OWN, "later 2")];
        host.endUnopened(OWN.sid, first.digest);
        await askAgain(clock);
        await until("the later mail", () => shown(host, OWN.sid).length === 2);
        await positionWhen(harness, OWN, "the later mail passed", (p) => {
          return p.mailbox_seq === later[1]?.seq;
        });
        expect(shown(host, OWN.sid)).toEqual(later.map((copy) => copy.digest));
        expect(answered(host, OWN.sid, first.digest)).toEqual(["wait", "unopened"]);
        const [letter, ...more] = await deadLettersOf(harness, OWN);
        expect(more).toEqual([]);
        expect(letter?.record).toMatchObject({ mailbox_seq: first.seq, reason: "unopened" });
        expect(watch.at(letter?.storedAt ?? 0n)?.mailbox_seq ?? 0).toBeLessThan(first.seq);
        const passed = watch.writes.find(({ position }) => position.mailbox_seq === first.seq);
        expect(passed?.position).toMatchObject({
          outcome: "gap",
          source_seq: before?.source_seq,
          source_stream_id: before?.source_stream_id,
        });
        const { deadLetterRefusals, envelopeRefused, forgedSource } = session.counters();
        expect([deadLetterRefusals, envelopeRefused, forgedSource]).toEqual([
          { copy_not_found: 0, bad_request: 0 },
          0,
          0,
        ]);
        const storedAt = parseNatsTimeStamp(await copyStoredAt(harness, first.seq));
        expect(
          copies.filter((copy) => copy.publicationDigest === first.digest).map((c) => c.storedAtNs)
        ).toEqual([storedAt, storedAt] as bigint[]);
      } finally {
        watch.stop();
      }
    });

    test("(2) while the dead letter's answer is held back, no later mail starts, the receipt of one whose call was out waits, and the position stays; once it is stored the later mail comes", async () => {
      const gate = connectionGate();
      const { clock, host, controls } = await begin(HELD, hostDirectory(), { gate });
      const first = await unresolved(host, HELD);
      const beside = await store(HELD, "beside it");
      host.endUnopened(HELD.sid, first.digest);
      gate.holdAnswer("deadletter");
      await askAgain(clock);
      await until("the dead letter's answer held", () => gate.heldAnswers("deadletter") === 1);
      const later = await store(HELD, "stored meanwhile");
      await fence(harness, HELD.sid, controls);
      expect(called(host, HELD.sid)).not.toContain(later.digest);
      expect((await readPosition(harness, HELD))?.position.mailbox_seq).toBeLessThan(first.seq);
      gate.releaseAnswers("deadletter");
      await positionWhen(
        harness,
        HELD,
        "the later mail passed",
        (p) => p.mailbox_seq === later.seq
      );
      expect(shown(host, HELD.sid)).toEqual([beside.digest, later.digest]);
      expect(await letters(HELD)).toEqual([[first.seq, UNOPENED_REASON]]);
    });

    test("(3) a crash after the dead letter is stored and before the position moves: the copy comes again, the host answers unopened at once, one dead letter and one notice stand, in the words of an unknown result with the time the dead letter was stored, catch-up counts it stored and never refused, and the later mail comes", async () => {
      const directory = hostDirectory();
      const gate = connectionGate();
      const refused = await service.count("envoy_messages_refused_total");
      const stored = await service.count("envoy_messages_dead_lettered_total");
      const first = await begin(CRASHED, directory, { gate });
      gate.holdAnswer("deadletter");
      const copy = await storeHeld(first.host, CRASHED, "may have run", (digest) =>
        first.host.endUnopened(CRASHED.sid, digest)
      );
      await until("the dead letter stored", async () => (await letters(CRASHED)).length === 1);
      await until("its answer held", () => gate.heldAnswers("deadletter") === 1);
      for (const session of sessions.splice(0)) await session.close();
      expect((await readPosition(harness, CRASHED))?.position.mailbox_seq).toBeLessThan(copy.seq);

      const { host } = await begin(CRASHED, directory);
      const later = await store(CRASHED, "later");
      await positionWhen(harness, CRASHED, "the later mail passed", (p) => {
        return p.mailbox_seq === later.seq;
      });
      expect(answered(host, CRASHED.sid, copy.digest)).toEqual(["unopened", "unopened"]);
      expect(shown(host, CRASHED.sid)).toEqual([later.digest]);
      const [letter, ...more] = await deadLettersOf(harness, CRASHED);
      expect(more).toEqual([]);
      const notices = (await notificationsOn(harness, letter?.record.notice_subject as string))
        .map(
          ({ data }) => JSON.parse(new TextDecoder().decode(data)) as { payload_summary: string }
        )
        .map((envelope) => envelope.payload_summary);
      const time = new Date(Number((letter?.storedAt ?? 0n) / 1_000_000_000n) * 1000)
        .toISOString()
        .replace(".000Z", "Z");
      expect(notices).toEqual([
        `The agent had your message and did not confirm it. It is not known whether the agent acted on it. By ${time} the agent had not opened it again, and it is not sent again by itself. The agent may still open it. Check what was done before you send it again.`,
      ]);
      expect(await service.count("envoy_messages_refused_total")).toBe(refused);
      expect(await service.count("envoy_messages_dead_lettered_total")).toBe(stored + 1);
    });

    test("(c) a message the library refuses for good still moves envoy_messages_refused_total by one, and its sender's notice still says that it was refused", async () => {
      const { host, session } = await begin(REFUSED, hostDirectory());
      const refused = await service.count("envoy_messages_refused_total");
      const stored = await service.count("envoy_messages_dead_lettered_total");
      const topic = agentSubject(PROJECT, REFUSED.sid);
      const copy = await storeCopy(cluster, harness, REFUSED, {
        label: "refused for good",
        envelope: envelopeBody(topic, `${REFUSED.sid}-sender`, {
          source: "github",
          payload_summary: "refused for good",
        }),
      });
      const passed = await positionWhen(
        harness,
        REFUSED,
        "the refused copy passed",
        (p) => p.mailbox_seq === copy.seq
      );
      expect(passed.outcome).toBe("refused");
      expect(called(host, REFUSED.sid)).toEqual([]);
      expect(session.counters().forgedSource).toBe(1);
      const [letter, ...more] = await deadLettersOf(harness, REFUSED);
      expect(more).toEqual([]);
      expect(letter?.record).toMatchObject({ mailbox_seq: copy.seq, reason: FORGED_SOURCE_REASON });
      const notices = (await notificationsOn(harness, letter?.record.notice_subject as string))
        .map(
          ({ data }) => JSON.parse(new TextDecoder().decode(data)) as { payload_summary: string }
        )
        .map((envelope) => envelope.payload_summary);
      expect(notices).toEqual([
        `Session ${REFUSED.sid} refused your message for good: ${FORGED_SOURCE_REASON}.`,
      ]);
      expect(await service.count("envoy_messages_refused_total")).toBe(refused + 1);
      expect(await service.count("envoy_messages_dead_lettered_total")).toBe(stored + 1);
    });

    test("(4) an ended session's message ends unopened: its successor's progress passes it only after its dead letter is stored, the successor's position stays, and the ended session's later message comes", async () => {
      const gate = connectionGate();
      const { clock, host } = await begin(SUCCESSOR, hostDirectory(), { gate });
      const copy = await store(ENDED, "may have run");
      const further = await store(ENDED, "further");
      await service.chains.set(SUCCESSOR.sid, [
        {
          Successor: SUCCESSOR.sid,
          Predecessor: ENDED.sid,
          EffectiveEnd: new Date(Date.now() + HOUR_MS).toISOString(),
          State: "gone",
        },
      ]);
      const before = (await readPosition(harness, SUCCESSOR))?.position;
      host.endUnopened(SUCCESSOR.sid, copy.digest);
      gate.hold("deadletter");
      const beat = () => {
        const due = clock.pending().find((timer) => timer.ms === periods.heartbeatMs);
        if (due === undefined) throw new Error("no heartbeat is armed");
        clock.advance(due.dueAt - clock.now());
      };
      beat();
      await until("the dead letter asked", () => gate.held("deadletter").length === 1);
      expect(called(host, SUCCESSOR.sid)).toEqual([copy.digest]);
      const kept = await predecessorProgressOf(harness, SUCCESSOR, ENDED.sid);
      expect(kept?.progress.progress ?? 0).toBeLessThan(copy.seq);
      gate.release("deadletter");
      await until("the further message", () => shown(host, SUCCESSOR.sid).includes(further.digest));
      expect(await letters(SUCCESSOR)).toEqual([[copy.seq, UNOPENED_REASON]]);
      await requestsAnswered(clock, periods);
      beat();
      await until("the progress past both", async () => {
        const progress = await predecessorProgressOf(harness, SUCCESSOR, ENDED.sid);
        return progress?.progress.progress === further.seq;
      });
      const after = (await readPosition(harness, SUCCESSOR))?.position;
      expect([after?.mailbox_seq, after?.read_seq]).toEqual([
        before?.mailbox_seq,
        before?.read_seq,
      ]);
    });

    test("(5) a message that has left the stream when the host ends it gets no dead letter and is asked for once: the position passes it at once as accounted, with no later mail, and after a restart it does not come again and the later mail does", async () => {
      const directory = hostDirectory();
      const { clock, host, session } = await begin(GONE, directory);
      const copy = await unresolved(host, GONE);
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      await jsm.streams.purge(ENVOY_MAILBOXES_STREAM, { seq: copy.seq + 1 });
      host.endUnopened(GONE.sid, copy.digest);
      const watch = await watchPosition(harness, GONE);
      try {
        await askAgain(clock);
        const passed = await until("the position past the message", () =>
          watch.writes.find((write) => write.mailbox_seq === copy.seq)
        );
        expect(passed.outcome).toBe("accounted");
      } finally {
        watch.stop();
      }
      expect(await letters(GONE)).toEqual([]);
      expect(session.counters().deadLetterRefusals).toEqual({ copy_not_found: 1, bad_request: 0 });
      for (const each of sessions.splice(0)) await each.close();

      const calls = host.events().length;
      const again = await begin(GONE, directory);
      const later = await store(GONE, "later");
      await positionWhen(harness, GONE, "the later mail passed", (p) => {
        return p.mailbox_seq === later.seq;
      });
      expect(called(again.host, GONE.sid, calls)).toEqual([later.digest]);
      expect(service.requestsOf("deadletter", GONE)).toHaveLength(1);
    });

    test("(6) two calls are out, the later one is answered unopened and then the earlier one wait: no dead letter goes out, no mail stored meanwhile starts, and both come again in order before it", async () => {
      const { clock, host, controls } = await begin(EARLY, hostDirectory());
      host.holdCalls(true);
      const earlier = await store(EARLY, "earlier");
      const later = await store(EARLY, "later");
      await until("both calls out", () => host.heldCalls().length === 2);
      host.endUnopened(EARLY.sid, later.digest);
      host.answerHeld(later.digest);
      await until("the later one answered", () =>
        answered(host, EARLY.sid, later.digest).includes("unopened")
      );
      const meanwhile = await store(EARLY, "stored meanwhile");
      await fence(harness, EARLY.sid, controls);
      expect(called(host, EARLY.sid)).not.toContain(meanwhile.digest);
      host.answerHeld(earlier.digest, "wait");
      const retry = await until("the host's retry armed", () =>
        clock.pending().find((timer) => timer.ms === periods.hostRetryMs)
      );
      expect(service.requestsOf("deadletter", EARLY)).toEqual([]);
      const from = host.events().length;
      host.holdCalls(false);
      clock.advance(retry.dueAt - clock.now());
      await positionWhen(
        harness,
        EARLY,
        "all three passed",
        (p) => p.mailbox_seq === meanwhile.seq
      );
      expect(called(host, EARLY.sid, from)).toEqual([
        earlier.digest,
        later.digest,
        meanwhile.digest,
      ]);
      expect(shown(host, EARLY.sid)).toEqual([earlier.digest, meanwhile.digest]);
      expect(await letters(EARLY)).toEqual([[later.seq, UNOPENED_REASON]]);
    });

    test("(8) the host answers wait until 73 hours after the stored time: the library ends nothing by itself, and asks again each time with that stored time", async () => {
      const hourly = nativePeriods({ ...periods, hostRetryMs: HOUR_MS });
      const { clock, host, copies } = await begin(PATIENT, hostDirectory(), { periods: hourly });
      const copy = await unresolved(host, PATIENT);
      const waits = () => answered(host, PATIENT.sid, copy.digest).length;
      await until("the first wait", () => waits() === 1);
      for (let hour = 1; hour <= 73; hour += 1) {
        await askAgain(clock, hourly);
        await until(`the wait after ${hour} hours`, () => waits() === hour + 1);
      }
      expect(answered(host, PATIENT.sid, copy.digest)).toEqual(Array(74).fill("wait"));
      const storedAt = parseNatsTimeStamp(await copyStoredAt(harness, copy.seq));
      expect(new Set(copies.map((each) => each.storedAtNs))).toEqual(new Set([storedAt as bigint]));
      expect(service.requestsOf("deadletter", PATIENT)).toEqual([]);
      expect((await readPosition(harness, PATIENT))?.position.mailbox_seq).toBeLessThan(copy.seq);
    });

    test("(8, another reason) an answer that is none of the host's four is an error: no dead letter goes out and no position passes the message", async () => {
      const { session } = await begin(OTHER, hostDirectory(), {
        handed: (host) => ({
          ...host,
          handle: () => Promise.resolve("expired" as unknown as HandleOutcome),
        }),
      });
      const copy = await store(OTHER, "may have run");
      const end = await settled("the session's end", session.ended);
      expect(end.reason).toBe("failed");
      expect(service.requestsOf("deadletter", OTHER)).toEqual([]);
      expect((await readPosition(harness, OTHER))?.position.mailbox_seq).toBeLessThan(copy.seq);
    });

    test("(a) a message an operator replays, answered unopened, gets no dead letter and moves no position", async () => {
      const { host, controls } = await begin(REPLAYED, hostDirectory());
      const copy = await store(REPLAYED, "handled before");
      await positionWhen(
        harness,
        REPLAYED,
        "the message passed",
        (p) => p.mailbox_seq === copy.seq
      );
      const before = await readPosition(harness, REPLAYED);
      const replayed = await storeHeld(host, REPLAYED, "never opened", (digest) =>
        host.endUnopened(REPLAYED.sid, digest)
      );
      await positionWhen(harness, REPLAYED, "the end", (p) => p.mailbox_seq === replayed.seq);
      const ended = await readPosition(harness, REPLAYED);
      const frames = catchupFrame(replayed.headers, BigInt(replayed.seq), 0n, {
        mailbox: sessionMailboxSubject(REPLAYED.sid, REPLAYED.ctx),
        identity: await cluster.mailboxStreamId(),
        requestId: "4".repeat(32),
      });
      harness.publish(sessionLiveSubject(REPLAYED.sid, REPLAYED.ctx), replayed.envelope, {
        headers: msgHeaders([...frames, [CATCHUP_REPLAY_HEADER, "operator"]]),
      });
      await fence(harness, REPLAYED.sid, controls);
      await until(
        "the replay answered",
        () => answered(host, REPLAYED.sid, replayed.digest).length === 2
      );
      const further = await store(REPLAYED, "further");
      await positionWhen(
        harness,
        REPLAYED,
        "the further mail",
        (p) => p.mailbox_seq === further.seq
      );
      expect(answered(host, REPLAYED.sid, replayed.digest)).toEqual(["unopened", "unopened"]);
      expect(await letters(REPLAYED)).toEqual([[replayed.seq, UNOPENED_REASON]]);
      expect(service.requestsOf("deadletter", REPLAYED)).toHaveLength(1);
      expect(before?.position.mailbox_seq).toBeLessThan(ended?.position.mailbox_seq as number);
    });

    for (const { copy: where, user } of REPLACED) {
      test(`(b) the mailbox stream is replaced while the host has the message, which is ${where} the new stream, and the host then answers unopened: the old stream's copy gets no dead letter and moves no position${where === "kept in" ? ", and it comes again, ends with its own dead letter, and then the later mail comes" : ", and the later mail comes"}`, async () => {
        const { clock, host } = await begin(user, hostDirectory());
        host.holdCalls(true);
        const publicationId = randomId128();
        const copy = await store(user, "may have run", publicationId);
        await until("the call out", () => host.heldCalls().includes(copy.digest));
        const old = await cluster.mailboxStreamId();
        const identity = await replaceMailboxesSettled(cluster, clock, periods);
        const kept =
          where === "kept in" ? await store(user, "may have run", publicationId) : undefined;
        const later = await store(user, "later");
        const due = clock.pending().find((timer) => timer.ms === periods.heartbeatMs);
        if (due === undefined) throw new Error("no heartbeat is armed");
        clock.advance(due.dueAt - clock.now());
        await positionWhen(harness, user, "the new stream held", (p) => {
          return p.mailbox_stream_id === identity;
        });
        host.endUnopened(user.sid, copy.digest);
        host.holdCalls(false);
        for (const key of host.heldCalls()) host.answerHeld(key);
        await positionWhen(harness, user, "the later mail passed", (p) => {
          return p.mailbox_seq === later.seq;
        });
        expect(old).not.toBe(identity);
        const asked = service
          .requestsOf("deadletter", user)
          .map((request) => (request.body as { mailbox_stream_id: string }).mailbox_stream_id);
        expect(asked).toEqual(kept === undefined ? [] : [identity]);
        expect(await letters(user)).toEqual(
          kept === undefined ? [] : [[kept.seq, UNOPENED_REASON]]
        );
        expect(shown(host, user.sid)).toEqual([later.digest]);
      });
    }
  }
);
