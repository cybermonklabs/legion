import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject } from "@legion/contracts";
import {
  buildFanoutMarkerHeader,
  ENVOY_MAILBOXES_STREAM,
  formatMailboxPredecessor,
  MAILBOX_PREDECESSOR_HEADER,
  type NativeHeaders,
  sessionLiveSubject,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import {
  mailboxesState,
  msgHeaders,
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  publishFanout,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { republished } from "../../test/native/frame-builders";
import { type HostStandIn, hostStandIn, shown } from "../../test/native/host-stand-in";
import {
  clusterHooks,
  copyEnvelope,
  copyHeaders,
  fence,
  PROJECT,
  positionWhen,
  readPosition,
  START_MS,
  serverOf,
  sessionUser,
  startSession,
  storeCopy,
  storedPredecessor,
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import { randomId128 } from "../native/ids";
import type { AgentStreamControl, NativeSession } from "../native/session";

// Cases (2) and (3) of the withheld-and-term check on the three-server cluster with the real
// ENVOY_MAILBOXES republish, the catch-up service (test/native/catchup-service.ts) and a host
// stand-in that records each call: a term marker that fan-out stores, built by the contracts'
// marker builder with kind term and an Envoy-Mailbox-Predecessor naming the subject's last copy,
// and a copy after it naming the marker, are taken live by their predecessors: the host gets the
// copy once and nothing for the marker, mailbox_seq passes the marker, and no catch-up read is
// sent; a term marker under another mailbox_stream_id is dropped as a copy of another identity
// is, and moves no position; a live copy whose Envoy-Mailbox-Predecessor does not parse is
// dropped and counted before any catch-up read, reaches no host and moves no position, and a copy
// with no such header is taken. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 src/__tests__/native-term-marker.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-term-marker-host");
const catchupGate = hostGate({ reason: nativeClusterEnabled ? catchupRigMissing() : "" });

const DAY_MS = 24 * 60 * 60 * 1000;
/** No heartbeat or presence put falls due, so no tail check reads catch-up during a row. */
const periods = nativePeriods({ heartbeatMs: DAY_MS, presenceMs: DAY_MS });

const TERM = sessionUser("sess-term-live");
const OTHER = sessionUser("sess-term-other-identity");
const UNPARSED = sessionUser("sess-term-unparsed");

(nativeClusterEnabled ? catchupGate.describe : describe.skip)(
  "a session mailbox's term marker and predecessor header",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [TERM, OTHER, UNPARSED],
      catchup: service,
    });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    /** `user`'s session on a driven clock with a host of its own, dialing the harness's server
     *  alone so a fence through it follows every frame the session was sent before, once its
     *  context passed its activation point; with the catch-up reads it sent by then. */
    async function activated(user: NativeSessionUser): Promise<{
      readonly host: HostStandIn;
      readonly session: NativeSession;
      readonly controls: AgentStreamControl[];
      readonly reads: number;
    }> {
      const clock = drivenClock(START_MS);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const controls: AgentStreamControl[] = [];
      const session = await startSession({
        cluster,
        user,
        clock,
        host,
        periods,
        controls,
        servers: [serverOf(harness)],
      });
      sessions.push(session);
      await positionWhen(harness, user, "the context activated", (p) => p.read_seq > 0);
      return { host, session, controls, reads: service.requestsOf("catchup", user).length };
    }

    /** The headers fan-out writes on a term marker of `user`'s mailbox under `identity`
     *  (ENVOY_MAILBOXES' own unless given), conditional on the subject's last sequence and naming
     *  that message as its predecessor; and that sequence. */
    async function termHeaders(
      user: NativeSessionUser,
      identity?: string
    ): Promise<{ readonly headers: NativeHeaders; readonly last: number }> {
      const mailbox = sessionMailboxSubject(user.sid, user.ctx);
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const last = await jsm.streams.getMessage(ENVOY_MAILBOXES_STREAM, { last_by_subj: mailbox });
      if (last === null) throw new Error("the mailbox holds nothing to name");
      const header = buildFanoutMarkerHeader({
        kind: "term",
        mailboxSubject: mailbox,
        mailboxStreamId: identity ?? (await mailboxesState(jsm)).identity,
        fencePartition: 0n,
        fenceSeq: 0n,
        expectedSeq: BigInt(last.seq),
        nonce: randomId128(),
      });
      const predecessor = formatMailboxPredecessor(await storedPredecessor(harness, last.seq));
      return { headers: [...header, [MAILBOX_PREDECESSOR_HEADER, predecessor]], last: last.seq };
    }

    /** Stores a term marker on `user`'s mailbox (`termHeaders`) and returns its sequence. */
    async function storeTerm(user: NativeSessionUser): Promise<number> {
      const { headers } = await termHeaders(user);
      const mailbox = sessionMailboxSubject(user.sid, user.ctx);
      return (await publishFanout(harness, mailbox, new Uint8Array(), headers)).seq;
    }

    /** Stores a copy on `user`'s mailbox whose `Envoy-Mailbox-Predecessor` names `predecessor`. */
    async function storeNamed(user: NativeSessionUser, label: string, predecessor: number) {
      return storeCopy(cluster, harness, user, {
        label,
        predecessor: await storedPredecessor(harness, predecessor),
      });
    }

    test("(2) a term marker naming the subject's last copy and a copy naming the marker are taken live: the host gets the copy once and nothing for the marker, accounted moves mailbox_seq past the marker, and no catch-up read is sent", async () => {
      const run = await activated(TERM);
      const first = await storeCopy(cluster, harness, TERM, { label: "before the term" });
      await positionWhen(
        harness,
        TERM,
        "the first copy handled",
        (p) => p.mailbox_seq === first.seq
      );
      // The service challenges a new context's first registration, and the host's report of that
      // challenge is a call too: the host's calls are counted from the term marker's run on.
      const from = run.host.events().length;
      const watch = await watchPosition(harness, TERM);
      try {
        const term = await storeTerm(TERM);
        const after = await storeNamed(TERM, "after the term", term);
        const position = await positionWhen(
          harness,
          TERM,
          "the copy after the term handled",
          (p) => p.mailbox_seq === after.seq
        );
        expect(position.outcome).toBe("handled");
        expect(watch.writes.find((write) => write.mailbox_seq === term)).toMatchObject({
          outcome: "accounted",
          read_seq: term,
        });
        expect(shown(run.host, TERM.sid)).toEqual([first.digest, after.digest]);
        expect(
          run.host
            .events()
            .slice(from)
            .filter((event) => event.step === "called" && event.item !== "context")
        ).toHaveLength(1);
        expect(service.requestsOf("catchup", TERM)).toHaveLength(run.reads);
        expect(run.session.counters().frames).toMatchObject({
          invalid_header: 0,
          other_identity: 0,
        });
      } finally {
        watch.stop();
      }
    });

    test("(2) a term marker under another mailbox_stream_id than the context holds is dropped as a copy of another identity is, and moves no position", async () => {
      const run = await activated(OTHER);
      const first = await storeCopy(cluster, harness, OTHER, { label: "before the term" });
      const before = await positionWhen(
        harness,
        OTHER,
        "the first copy handled",
        (p) => p.mailbox_seq === first.seq
      );
      // Another writer's term marker, under an identity of ENVOY_MAILBOXES the context does not
      // hold, reaches its live subject at the sequence after the stream's tail.
      const { headers, last } = await termHeaders(OTHER, "f".repeat(32));
      const { tail } = await mailboxesState(await jetstreamManager(harness, { checkAPI: false }));
      const dropped = run.session.counters().frames.other_identity;
      harness.publish(sessionLiveSubject(OTHER.sid, OTHER.ctx), new Uint8Array(), {
        headers: msgHeaders(
          republished(headers, BigInt(tail + 1), BigInt(last), {
            mailbox: sessionMailboxSubject(OTHER.sid, OTHER.ctx),
          })
        ),
      });
      await until(
        "the marker dropped",
        () => run.session.counters().frames.other_identity === dropped + 1
      );
      await fence(harness, OTHER.sid, run.controls);
      expect((await readPosition(harness, OTHER))?.position).toEqual(before);
      expect(shown(run.host, OTHER.sid)).toEqual([first.digest]);
    });

    test("(3) a live copy whose Envoy-Mailbox-Predecessor does not parse is dropped and counted before any catch-up read, reaches no host and moves no position; a copy with no such header is then taken", async () => {
      const run = await activated(UNPARSED);
      const first = await storeCopy(cluster, harness, UNPARSED, { label: "first" });
      const before = await positionWhen(
        harness,
        UNPARSED,
        "the first copy handled",
        (p) => p.mailbox_seq === first.seq
      );
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const { tail } = await mailboxesState(jsm);
      const mailbox = sessionMailboxSubject(UNPARSED.sid, UNPARSED.ctx);
      const { headers } = await copyHeaders(cluster, UNPARSED, { label: "unparsed" });
      const live: NativeHeaders = republished(
        [...headers, [MAILBOX_PREDECESSOR_HEADER, `${first.seq}`]],
        BigInt(tail + 1),
        BigInt(first.seq),
        { mailbox }
      );
      const dropped = run.session.counters().frames.invalid_header;
      harness.publish(
        sessionLiveSubject(UNPARSED.sid, UNPARSED.ctx),
        copyEnvelope(agentSubject(PROJECT, UNPARSED.sid), "unparsed"),
        { headers: msgHeaders(live) }
      );
      await until(
        "the copy dropped",
        () => run.session.counters().frames.invalid_header === dropped + 1
      );
      await fence(harness, UNPARSED.sid, run.controls);
      expect(service.requestsOf("catchup", UNPARSED)).toHaveLength(run.reads);
      expect((await readPosition(harness, UNPARSED))?.position).toEqual(before);
      expect(shown(run.host, UNPARSED.sid)).toEqual([first.digest]);
      const next = await storeCopy(cluster, harness, UNPARSED, { label: "with no header" });
      await positionWhen(
        harness,
        UNPARSED,
        "the next copy handled",
        (p) => p.mailbox_seq === next.seq
      );
      expect(shown(run.host, UNPARSED.sid)).toEqual([first.digest, next.digest]);
    });
  }
);
