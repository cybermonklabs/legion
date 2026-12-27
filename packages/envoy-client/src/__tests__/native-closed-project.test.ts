import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject, decodeEnvelope, dispatchIssueSubject } from "@legion/contracts";
import {
  decodeCatchup,
  ENVOY_AUTHORITY_INDEX_SUBJECT,
  ENVOY_AUTHORITY_PASS_SUBJECT,
  ENVOY_CONTROL_PASS_SUBJECT,
  ENVOY_CONTROL_STREAM,
  encodeCatchup,
  FORGED_SOURCE_REASON,
  noticeSubject,
  sessionServiceSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { jetstream, jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { deadLettersOf, predecessorProgressOf } from "../../test/native/catchup-records";
import {
  type ChainRow,
  catchupRigMissing,
  catchupService,
} from "../../test/native/catchup-service";
import {
  type NativeSessionUser,
  NOTIFICATIONS_STREAM,
  nativeCluster,
  STREAM_ID_METADATA_KEY,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { mintingStart, writeGenerationKey } from "../../test/native/generation-key";
import { hostStandIn, shown } from "../../test/native/host-stand-in";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  envelopeBody,
  notificationsOn,
  PROJECT,
  positionWhen,
  readPosition,
  requestsAnswered,
  START_MS,
  type StoredCopy,
  serverOf,
  sessionUser,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import { randomId128 } from "../native/ids";
import type { NativeSession } from "../native/session";

// An ended session's refused copy whose project closes to the successor session before a dead
// letter is stored, on the real catch-up service. The successor holds a `public` scope token that
// lists PROJECT and does not list CLOSING_PROJECT, so turning CLOSING_PROJECT private closes it to
// the same context. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-closed-project.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-closed-project-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const HOUR_MS = 60 * 60 * 1000;
const CLOSING_PROJECT = "CLOSING";
const PUBLIC_TOKEN: TokenAnswer = { ...TOKEN, scope: "public", projects: [PROJECT] };
const periods = nativePeriods({ heartbeatMs: 10 * 60 * 1000, presenceMs: 24 * HOUR_MS });

function publicUser(sid: string): NativeSessionUser {
  return { sid, ctx: tokenAnswerContextId(PUBLIC_TOKEN, sid) };
}

const PROBE = publicUser("sess-closed-probe");
const RUN_ONE = publicUser("sess-closed-retry");
const RUN_TWO = publicUser("sess-closed-restart");
const ENDED_ONE = sessionUser("sess-closed-ended-retry");
const ENDED_TWO = sessionUser("sess-closed-ended-restart");
const SENDER_ONE = "sess-closed-sender-retry";
const SENDER_TWO = "sess-closed-sender-restart";

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "a refused predecessor copy whose project closes to the session, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      catchup: service,
      sessions: [PROBE, RUN_ONE, RUN_TWO],
    });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
    let probeConnection: NatsConnection;
    let origin = START_MS;
    let authorityIndexSeq = 0;
    let visibilityRevision = 0;

    const open = clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        origin = mintingStart(await writeGenerationKey(harness));
        // A registered public-scope context lets the file confirm when the service has applied a
        // project visibility pass without sleeping on the real clock.
        const probe = await begin(PROBE, hostDirectory());
        await probe.session.close();
        sessions.splice(sessions.indexOf(probe.session), 1);
        probeConnection = await cluster.connectSession(PROBE.sid, PROBE.ctx);
        open.push(probeConnection);
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    async function begin(user: NativeSessionUser, directory: string, gate?: ConnectionGate) {
      const clock = drivenClock(origin);
      const host = hostStandIn({ directory, now: () => clock.now() });
      host.mint(user.sid);
      const session = await startSession({
        cluster,
        user,
        token: PUBLIC_TOKEN,
        clock,
        host,
        minter: host,
        periods,
        servers: [serverOf(harness)],
        ...(gate === undefined ? {} : { connect: gate.connect }),
      });
      sessions.push(session);
      await positionWhen(harness, user, "the context activated", (p) => p.activated === true);
      await requestsAnswered(clock, periods);
      return { clock, host, session };
    }

    function heartbeat(clock: DrivenClock): void {
      const due = clock.pending().find((timer) => timer.ms === periods.heartbeatMs);
      if (due === undefined) throw new Error("no heartbeat is armed");
      clock.advance(due.dueAt - clock.now());
    }

    function gone(successor: NativeSessionUser, predecessor: NativeSessionUser): ChainRow[] {
      return [
        {
          Successor: successor.sid,
          Predecessor: predecessor.sid,
          EffectiveEnd: new Date(Date.now() + HOUR_MS).toISOString(),
          State: "gone",
        },
      ];
    }

    /** Publishes a pass that gives `project` `visibility` and keeps PROJECT public, and waits until
     *  the service judges the probe's read of `project` by it. */
    async function setProjectVisibility(
      project: string,
      visibility: "public" | "private"
    ): Promise<void> {
      const js = jetstream(harness);
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const lastOn = async (stream: string, subject: string): Promise<number> =>
        (await jsm.streams.getMessage(stream, { last_by_subj: subject }).catch(() => null))?.seq ??
        0;
      const identity = async (stream: string): Promise<string> => {
        const id = (await jsm.streams.info(stream)).config.metadata?.[STREAM_ID_METADATA_KEY];
        if (id === undefined) throw new Error(`${stream} carries no ${STREAM_ID_METADATA_KEY}`);
        return id;
      };
      if (authorityIndexSeq === 0) {
        authorityIndexSeq = (
          await js.publish(
            ENVOY_AUTHORITY_INDEX_SUBJECT,
            encodeCatchup("CatchupAuthorityIndex", { keys: [] })
          )
        ).seq;
      }
      visibilityRevision += 1;
      const { state } = await jsm.streams.info(NOTIFICATIONS_STREAM);
      const pass = {
        authority_index_seq: authorityIndexSeq,
        projects: [
          {
            project: PROJECT,
            outcome: "succeeded" as const,
            visibility: "public" as const,
            visibility_revision: visibilityRevision,
          },
          {
            project,
            outcome: "succeeded" as const,
            visibility,
            visibility_revision: visibilityRevision,
          },
        ].sort((a, b) => (a.project < b.project ? -1 : a.project > b.project ? 1 : 0)),
        control_stream_id: await identity(ENVOY_CONTROL_STREAM),
        notifications_stream_id: await identity(NOTIFICATIONS_STREAM),
        covered_seq: state.last_seq,
        covered_at: state.last_ts,
      };
      await js.publish(
        ENVOY_CONTROL_PASS_SUBJECT,
        encodeCatchup("CatchupPassRecord", {
          ...pass,
          predecessor_seq: await lastOn(ENVOY_CONTROL_STREAM, ENVOY_CONTROL_PASS_SUBJECT),
        })
      );
      await js.publish(
        ENVOY_AUTHORITY_PASS_SUBJECT,
        encodeCatchup("CatchupPassRecord", {
          ...pass,
          predecessor_seq: await lastOn(NOTIFICATIONS_STREAM, ENVOY_AUTHORITY_PASS_SUBJECT),
        })
      );
      const readSubject = sessionServiceSubject("read", PROBE.sid, PROBE.ctx);
      const notificationsId = await identity(NOTIFICATIONS_STREAM);
      await until(`the service applied ${project} ${visibility}`, async () => {
        const reply = await probeConnection.request(
          readSubject,
          encodeCatchup("CatchupStoredReadRequest", {
            request_id: randomId128(),
            subject: agentSubject(project, PROBE.sid),
            stream_id: notificationsId,
            after_seq: 0,
            wait_ms: 1,
            max: 1,
          }),
          { timeout: 5_000 }
        );
        const answer = decodeCatchup("CatchupStoredReadAnswer", reply.string());
        return visibility === "public"
          ? "result" in answer
          : "refusal" in answer && answer.refusal.code === "subject_not_visible";
      });
    }

    /** Stores a predecessor copy in CLOSING_PROJECT whose envelope names `sender` and whose
     *  source is forged on an agent subject, so the library refuses it and catch-up can notify
     *  `sender` if a dead letter is stored. */
    function storeRefused(predecessor: NativeSessionUser, sender: string): Promise<StoredCopy> {
      const originSubject = agentSubject(CLOSING_PROJECT, predecessor.sid);
      return storeCopy(cluster, harness, predecessor, {
        label: "closed-project refused",
        originProject: CLOSING_PROJECT,
        originSubject,
        envelope: envelopeBody(
          dispatchIssueSubject(CLOSING_PROJECT, `${CLOSING_PROJECT}-1`, "comment.created"),
          sender,
          { source: "dispatch", payload_summary: "forged predecessor copy" }
        ),
      });
    }

    /** Stores a valid predecessor copy in PROJECT, which stays open to the session. */
    function storeFurther(predecessor: NativeSessionUser, label: string): Promise<StoredCopy> {
      const originSubject = agentSubject(PROJECT, predecessor.sid);
      return storeCopy(cluster, harness, predecessor, {
        label,
        originProject: PROJECT,
        originSubject,
      });
    }

    test("(closed-project, retry) the first dead-letter request never reaches the service, the copy's project turns private, and the retry stores the dead letter, notifies the sender once, counts refused once, delivers the later open-project copy once, and advances progress past both without marking the refused copy handled", async () => {
      await setProjectVisibility(CLOSING_PROJECT, "public");
      const gate = connectionGate();
      gate.hold("deadletter", { count: 1 });
      const { clock, host, session } = await begin(RUN_ONE, hostDirectory(), gate);
      const refusedBefore = await service.count("envoy_messages_refused_total");
      const before = await readPosition(harness, RUN_ONE);
      const watch = await watchPosition(harness, RUN_ONE);
      try {
        const refused = await storeRefused(ENDED_ONE, SENDER_ONE);
        const further = await storeFurther(ENDED_ONE, "later open-project copy");
        await service.chains.set(RUN_ONE.sid, gone(RUN_ONE, ENDED_ONE));

        heartbeat(clock);
        await until("the first dead-letter request held before the service", () => {
          return gate.held("deadletter").length === 1;
        });
        expect(service.requestsOf("deadletter", RUN_ONE)).toEqual([]);
        expect(shown(host, RUN_ONE.sid)).toEqual([]);

        await setProjectVisibility(CLOSING_PROJECT, "private");

        clock.advance(periods.catchupAnswerWaitMs);
        await until("the later copy shown after the retry", () =>
          shown(host, RUN_ONE.sid).includes(further.digest)
        );
        await requestsAnswered(clock, periods);
        heartbeat(clock);
        await until("the progress past both copies", async () => {
          const kept = await predecessorProgressOf(harness, RUN_ONE, ENDED_ONE.sid);
          return kept?.progress.progress === further.seq;
        });

        const letters = await deadLettersOf(harness, RUN_ONE);
        expect(letters).toHaveLength(1);
        expect(letters[0]?.record).toMatchObject({
          mailbox_seq: refused.seq,
          reason: FORGED_SOURCE_REASON,
          origin_project: CLOSING_PROJECT,
        });
        const notices = (
          await notificationsOn(harness, noticeSubject(CLOSING_PROJECT, SENDER_ONE))
        ).map(({ data }) => decodeEnvelope(new TextDecoder().decode(data)).payload_summary);
        expect(notices).toEqual([
          `Session ${RUN_ONE.sid} refused your message for good: ${FORGED_SOURCE_REASON}.`,
        ]);
        expect(await service.count("envoy_messages_refused_total")).toBe(refusedBefore + 1);
        expect(session.counters().deadLetterRefusals).toEqual({
          copy_not_found: 0,
          bad_request: 0,
        });
        expect(shown(host, RUN_ONE.sid)).toEqual([further.digest]);
        expect(host.record().sessions[RUN_ONE.sid]?.copies[refused.digest]).toBeUndefined();
        expect(
          watch.writes.filter((write) => write.outcome === "handled" || write.outcome === "refused")
        ).toEqual([]);
        const after = await readPosition(harness, RUN_ONE);
        expect(after?.position.mailbox_seq).toBe(before?.position.mailbox_seq as number);
        expect(after?.position.read_seq).toBe(before?.position.read_seq as number);
        expect(await readPosition(harness, ENDED_ONE)).toBeUndefined();
      } finally {
        watch.stop();
      }
    });

    test("(closed-project, restart) the session stops while its dead-letter request never reached the service, the copy's project turns private, and after the restart the inherited read leaves the copy out, sends no dead letter, delivers the later open-project copy once, notifies no sender, and advances progress past both without marking the refused copy handled", async () => {
      await setProjectVisibility(CLOSING_PROJECT, "public");
      const directory = hostDirectory();
      const gate = connectionGate();
      gate.hold("deadletter");
      const first = await begin(RUN_TWO, directory, gate);
      const refusedBefore = await service.count("envoy_messages_refused_total");
      const before = await readPosition(harness, RUN_TWO);
      const watch = await watchPosition(harness, RUN_TWO);
      try {
        const refused = await storeRefused(ENDED_TWO, SENDER_TWO);
        const further = await storeFurther(ENDED_TWO, "later open-project copy after restart");
        await service.chains.set(RUN_TWO.sid, gone(RUN_TWO, ENDED_TWO));

        heartbeat(first.clock);
        await until("the dead-letter request held before the service", () => {
          return gate.held("deadletter").length === 1;
        });
        expect(service.requestsOf("deadletter", RUN_TWO)).toEqual([]);
        expect(shown(first.host, RUN_TWO.sid)).toEqual([]);

        sessions.splice(sessions.indexOf(first.session), 1);
        await first.session.close();

        await setProjectVisibility(CLOSING_PROJECT, "private");

        const deadLettersAtRestart = service.requestsOf("deadletter", RUN_TWO).length;
        const again = await begin(RUN_TWO, directory);
        heartbeat(again.clock);
        await until("the later copy shown after restart", () =>
          shown(again.host, RUN_TWO.sid).includes(further.digest)
        );
        await requestsAnswered(again.clock, periods);
        heartbeat(again.clock);
        await until("the progress past both copies", async () => {
          const kept = await predecessorProgressOf(harness, RUN_TWO, ENDED_TWO.sid);
          return kept?.progress.progress === further.seq;
        });
        await requestsAnswered(again.clock, periods);
        const tailsBefore = service.requestsOf("tail", RUN_TWO).length;
        heartbeat(again.clock);
        await until("one more heartbeat answered after restart", () =>
          service
            .requestsOf("tail", RUN_TWO)
            .slice(tailsBefore)
            .some((request) => request.answer !== undefined)
        );

        expect(service.requestsOf("deadletter", RUN_TWO).slice(deadLettersAtRestart)).toEqual([]);
        expect(await deadLettersOf(harness, RUN_TWO)).toEqual([]);
        expect(await service.count("envoy_messages_refused_total")).toBe(refusedBefore);
        expect(await notificationsOn(harness, noticeSubject(CLOSING_PROJECT, SENDER_TWO))).toEqual(
          []
        );
        expect(again.session.counters().deadLetterRefusals).toEqual({
          copy_not_found: 0,
          bad_request: 0,
        });
        expect(shown(again.host, RUN_TWO.sid)).toEqual([further.digest]);
        expect(again.host.record().sessions[RUN_TWO.sid]?.copies[refused.digest]).toBeUndefined();
        expect(
          watch.writes.filter((write) => write.outcome === "handled" || write.outcome === "refused")
        ).toEqual([]);
        const after = await readPosition(harness, RUN_TWO);
        expect(after?.position.mailbox_seq).toBe(before?.position.mailbox_seq as number);
        expect(after?.position.read_seq).toBe(before?.position.read_seq as number);
        expect(await readPosition(harness, ENDED_TWO)).toBeUndefined();
      } finally {
        watch.stop();
      }
    });
  }
);
