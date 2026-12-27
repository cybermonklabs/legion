import { afterEach, describe, expect, test } from "bun:test";
import { type IssueReloadHint, issueReloadHints, roleSubject } from "@legion/contracts";
import {
  decodeCatchup,
  decodeEnvoyContextCommitAnswer,
  ENVOY_CONTEXT_RECORDS_BUCKET,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITIONS_BUCKET,
  encodeEnvoyNativePosition,
  envoyContextHeadKey,
  envoyNativePositionKey,
  formatNatsTimeStamp,
  gapChallengeRecordKey,
  gapDigest,
  parseNatsTimeStamp,
  sessionMailboxSubject,
  sessionServiceSubject,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import type {
  ConnectionOptions,
  NatsConnection,
  Payload,
  PublishOptions,
} from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import {
  mailboxesState,
  type NativeSessionUser,
  nativeCluster,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import {
  contextRecordKey,
  type HostStandIn,
  hostStandIn,
  sessionRecordKey,
  shown,
} from "../../test/native/host-stand-in";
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
  PRESENCE,
  PROJECT,
  readPosition,
  requestsAnswered,
  START_MS,
  sessionUser,
  startSession,
  storeCopy,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import type { NativeGapReport, NativeHost } from "../native/host";
import { randomId128 } from "../native/ids";
import type { NativeSession } from "../native/session";
import { endNativeSession } from "../native/session-end";

// The reload-state case of the restore checks on the three-server cluster, with the catch-up
// service, a role-service stand-in and a host whose durable record is a file: each gap report
// keeps its kind and range and names, as its reload list, the Dispatch issue state that the
// context's applied follows name through the contracts' `issueReloadHints`. Direct mail, role mail,
// a follow of another family and a follow change still pending name nothing, and a role mailbox's
// gap names nothing at all. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-reload-state.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-reload-state-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const STATE = sessionUser("sess-reload-state");
const QA_EVENTS = sessionUser("sess-reload-qa-events");
const OLD_WILDCARD = sessionUser("sess-reload-old-wildcard");
const EVERY_DISPATCH = sessionUser("sess-reload-every-dispatch");
const AGAIN = sessionUser("sess-reload-again");
/** The second run's context, whose follows name no Dispatch issue state. */
const NO_ISSUES = sessionUser("sess-reload-no-issues");
const ROLE = "reload-reviewer";

/** An event-type filter of the issues of project QA. */
const QA_EVENT_FILTER = "notifications.dispatch.issue.QA.*.comment.created";
/** A follow the context sends while a row keeps it from being applied. */
const PENDING_FOLLOW = "notifications.dispatch.issue.HOLD.HOLD-3.>";

/** How far back a watermark is written for its context's next read to be due a retention gap: past
 *  the 72 hours a session copy is kept, as catch-up's own retention tests write one. */
const EXPIRED_NS = 73n * 60n * 60n * 1_000_000_000n;

/** A host that keeps each gap report it is handed beside the stand-in's durable record, and for
 *  each, whether `committed` held when it was handed. */
function recording(
  host: HostStandIn,
  committed: () => Promise<boolean>
): {
  readonly host: NativeHost;
  readonly gaps: NativeGapReport[];
  readonly committedAt: boolean[];
} {
  const gaps: NativeGapReport[] = [];
  const committedAt: boolean[] = [];
  return {
    gaps,
    committedAt,
    host: {
      handle: (copy) => host.handle(copy),
      reportGap: async (gap) => {
        const index = gaps.push(gap) - 1;
        committedAt[index] = await committed();
        return host.reportGap(gap);
      },
      follows: () => host.follows(),
      waitsForNewerReader: (copy) => host.waitsForNewerReader(copy),
      claimRoles: (context) => host.claimRoles(context),
      savedSourcePlace: (session, ctx, place) => host.savedSourcePlace(session, ctx, place),
      withheldCopies: (session, ctx, count) => host.withheldCopies(session, ctx, count),
      contextIsNew: (session, ctx, seen) => host.contextIsNew(session, ctx, seen),
    },
  };
}

/**
 * nats.js's connection as a session dials it, except that each request the session publishes on
 * `user`'s follow subject while the hold is on waits until `release`: a follow that reaches catch-up
 * late, so it stays pending meanwhile.
 */
function followHold(user: NativeSessionUser) {
  const subject = sessionServiceSubject("follow", user.sid, user.ctx);
  const held: (() => void)[] = [];
  let holding = false;
  return {
    async connect(options: ConnectionOptions): Promise<NatsConnection> {
      const connection = await connect(options);
      return new Proxy(connection, {
        get(target, key) {
          if (key === "publish") {
            return (to: string, payload?: Payload, sent?: PublishOptions) => {
              if (holding && to === subject) held.push(() => target.publish(to, payload, sent));
              else target.publish(to, payload, sent);
            };
          }
          const value = Reflect.get(target, key, target);
          return typeof value === "function" ? value.bind(target) : value;
        },
      });
    },
    hold() {
      holding = true;
    },
    held: () => held.length,
    release() {
      holding = false;
      for (const send of held.splice(0)) send();
    },
  };
}

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the reload list of a native session's gap reports",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [STATE, QA_EVENTS, OLD_WILDCARD, EVERY_DISPATCH, AGAIN, NO_ISSUES],
      catchup: service,
    });
    const periods = nativePeriods();
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
    let roles: RoleStandIn;
    let roleReads: RoleReadStandIn;

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        roles = await roleStandIn({
          connection: await store("roles"),
          project: PROJECT,
          role: ROLE,
          lease: { kind: "held", sid: STATE.sid, ctx: STATE.ctx, generation: 1n, epoch: 1n },
        });
        roleReads = await roleReadStandIn({ connection: await store("roles"), standIns: [roles] });
      },
      async close() {
        await Promise.all(sessions.splice(0).map((session) => session.close()));
        await roleReads?.close().catch(() => {});
        await roles?.close().catch(() => {});
      },
    });

    afterEach(async () => {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
    });

    /** `user`'s session, whose host follows `follows`, once its first read is answered and no request
     *  of it waits for an answer; dialed through `dial` where given. */
    async function begin(
      user: NativeSessionUser,
      follows: readonly string[],
      dial?: (options: ConnectionOptions) => Promise<NatsConnection>
    ) {
      const clock = drivenClock(START_MS);
      const record = hostStandIn({ directory: hostDirectory(), now: () => clock.now(), follows });
      const records = await new Kvm(harness).open(ENVOY_CONTEXT_RECORDS_BUCKET);
      const head = envoyContextHeadKey(user.sid, user.ctx);
      const headHeld = async () => (await records.get(head))?.operation === "PUT";
      const { host, gaps, committedAt } = recording(record, headHeld);
      const session = await startSession({
        cluster,
        user,
        clock,
        host,
        minter: record,
        periods,
        ...(dial === undefined ? {} : { connect: dial }),
      });
      sessions.push(session);
      await until("the context's first read", () =>
        service.requestsOf("catchup", user).some((read) => read.answer !== undefined)
      );
      await requestsAnswered(clock, periods);
      // The service's challenge of a context it never saw names no generation_seen, so the host
      // answers contextIsNew `known` and the first registration reports context_unknown. A pass
      // may leave that report out only where it came before the registration committed: the
      // context's head key held nothing when the host was handed it, and holds the registration
      // now. Each row reads the reports that come after the start.
      expect(gaps.splice(0)).toMatchObject([
        {
          mailbox: "context",
          kind: "context_unknown",
          ctx: user.ctx,
          reload: issueReloadHints(follows),
        },
      ]);
      expect(committedAt.splice(0)).toEqual([false]);
      expect(await headHeld()).toBe(true);
      return { clock, record, gaps, session };
    }

    async function retentionGap(
      user: NativeSessionUser,
      clock: DrivenClock,
      pendingFollows = 0
    ): Promise<bigint> {
      const waits = new Set([periods.requestTimeoutMs, periods.catchupAnswerWaitMs]);
      await until(
        "only the deliberately held follows await an answer",
        () => clock.pending().filter((timer) => waits.has(timer.ms)).length === pendingFollows
      );
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const { republish } = (await jsm.streams.info(ENVOY_MAILBOXES_STREAM)).config;
      let marker: number;
      await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish: undefined });
      try {
        marker = await storeFanoutMarker(harness, {
          kind: "rebuild_complete",
          mailboxSubject: sessionMailboxSubject(user.sid, user.ctx),
          recoveryId: `recovery-${randomId128()}`,
        });
      } finally {
        await jsm.streams.update(ENVOY_MAILBOXES_STREAM, { republish });
      }
      const { position, revision } = await until("the context's activated watermark", async () => {
        const read = await readPosition(harness, user);
        return (
          read?.position.activated === true && read.position.accounted_at !== undefined && read
        );
      });
      expect(position.mailbox_seq).toBeLessThan(marker);
      const at = parseNatsTimeStamp(position.accounted_at ?? "");
      if (at === undefined)
        throw new Error(`the watermark's time ${position.accounted_at} reads as none`);
      const { tail } = await mailboxesState(jsm);
      expect(tail).toBe(marker);
      const firstSeq = BigInt(tail + 1);
      const reads = service.requestsOf("catchup", user).length;
      const aged = {
        ...position,
        accounted_at: formatNatsTimeStamp(at - EXPIRED_NS),
      };
      const kv = await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET);
      const agedRevision = await kv.update(
        envoyNativePositionKey(user.sid, user.ctx),
        encodeEnvoyNativePosition(aged),
        revision
      );
      expect(await readPosition(harness, user)).toEqual({
        position: aged,
        revision: agedRevision,
      });
      clock.advance(periods.heartbeatMs);
      const read = await until("the own-mailbox retention read answered", () => {
        const request = service.requestsOf("catchup", user)[reads];
        return request?.answer !== undefined && request;
      });
      expect(read.body).toEqual({
        request_id: read.requestId,
        mailbox_seq: position.mailbox_seq,
      });
      const answer = decodeCatchup("CatchupCatchupAnswer", read.answer ?? "");
      if (!("result" in answer)) throw new Error("the retention read returned no result");
      expect(answer.result).toMatchObject({
        mailbox_stream_id: position.mailbox_stream_id,
        tail_seq: marker,
        last_frame_seq: marker,
        bound_ended: false,
        gap: { kind: "retention", first_seq: firstSeq },
      });
      return firstSeq;
    }

    /** The report of `user`'s session mailbox's retention gap from `firstSeq`, with `reload`. */
    async function retentionReport(
      user: NativeSessionUser,
      firstSeq: bigint,
      reload: readonly IssueReloadHint[]
    ): Promise<Extract<NativeGapReport, { readonly mailbox: "session" }>> {
      const subject = sessionMailboxSubject(user.sid, user.ctx);
      const mailboxStreamId = await cluster.mailboxStreamId();
      return {
        session: user.sid,
        mailbox: "session",
        subject,
        mailboxStreamId,
        kind: "retention",
        firstSeq,
        recordKey: sessionRecordKey(subject, mailboxStreamId, "retention", firstSeq),
        reload,
      };
    }

    /** The report of session `sid`'s gap of the held role's mailbox, expired at `covered`, whose
     *  reload list is empty. */
    async function roleGapReport(
      sid: string,
      covered: bigint
    ): Promise<Extract<NativeGapReport, { readonly mailbox: "role" }>> {
      const identity = await cluster.mailboxStreamId();
      const digest = gapDigest(roles.mailbox, identity, covered);
      return {
        session: sid,
        mailbox: "role",
        subject: roles.mailbox,
        mailboxStreamId: identity,
        kind: "expired",
        identity: { form: "scalar", digest, coveredSeq: covered },
        recordKey: digest,
        reload: [],
      };
    }

    /** Stores a role copy in the held role's mailbox, then a marker of its expiry, and puts the
     *  role's handled position at the copy: the claim's reader gets the marker as an expired gap. */
    async function roleMailExpired() {
      const topic = roleSubject(PROJECT, ROLE);
      const covered = await roles.storeCopy({
        originSubject: topic,
        sender: "sender-session",
        publicationId: randomId128(),
        originProject: PROJECT,
        envelope: copyEnvelope(topic, "role mail"),
      });
      const marker = await roles.storeGapMarker({ kind: "expired", covered: covered.sequence });
      roles.setPosition(covered.sequence);
      return { covered: covered.sequence, marker: marker.sequence };
    }

    test("a context whose applied follows are an issue in its new form, a second issue in the old form, one project's issues, every project's issues, a document and a GitHub repository, with direct mail in its mailbox and a follow pending, names exactly the three issue entries and the scope-wide entry for its own mailbox's retention gap, and nothing for the gap of a role mailbox it holds", async () => {
      const { sid } = STATE;
      const follows = [
        "notifications.dispatch.issue.INFRA.INFRA-12.>",
        "notifications.dispatch.issue.QA-7.>",
        "notifications.dispatch.issue.OPS.>",
        "notifications.dispatch.issue.*.>",
        "notifications.dispatch.document.INFRA.>",
        "notifications.github.acme.widgets.>",
      ];
      const direct = await storeCopy(cluster, harness, STATE, { label: "direct mail" });
      const role = await roleMailExpired();
      const follow = followHold(STATE);
      const { clock, record, gaps, session } = await begin(STATE, follows, follow.connect);
      await until("the direct mail shown", () => shown(record, sid).includes(direct.digest));

      follow.hold();
      const pending = session.follow([PENDING_FOLLOW]);
      await until("the follow sent", () => follow.held() === 1);
      // The read the claim owes from the handled position brings the marker.
      session.holdRole(
        ROLE,
        JSON.stringify(grantedRoleClaim(roles, sid, PRESENCE.clientInstanceId ?? ""))
      );
      await until("the role gap reported", () => gaps.some((gap) => gap.mailbox === "role"));
      const firstSeq = await retentionGap(STATE, clock, 1);
      await until("both gaps reported", () => gaps.length === 2);

      expect(gaps.find((gap) => gap.mailbox === "session")).toEqual(
        await retentionReport(STATE, firstSeq, [
          { kind: "scope" },
          { kind: "issue", project: "INFRA", key: "INFRA-12" },
          { kind: "project", project: "OPS" },
          { kind: "issue", project: "QA", key: "QA-7" },
        ])
      );
      expect(gaps.find((gap) => gap.mailbox === "role")).toEqual(
        await roleGapReport(sid, role.covered)
      );
      expect(service.requestsOf("follow", STATE)).toEqual([]);

      follow.release();
      await settled("the pending follow applied", pending);
    });

    // The first run's other follows give the entries a library that read the document or the
    // GitHub follow as issue state would add; here nothing else gives one.
    test("a context whose only follows are a GitHub repository and a Dispatch document of a project no other follow of it names, with direct mail and a held role's mail, names nothing as reloadable for its own mailbox's retention gap, and nothing for the gap of the role mailbox", async () => {
      const { sid, ctx } = NO_ISSUES;
      const follows = [
        "notifications.github.acme.widgets.>",
        "notifications.dispatch.document.DOCS.>",
      ];
      roles.setLease({ kind: "held", sid, ctx, generation: 1n, epoch: 1n });
      try {
        const direct = await storeCopy(cluster, harness, NO_ISSUES, { label: "direct mail" });
        const role = await roleMailExpired();
        const { clock, record, gaps, session } = await begin(NO_ISSUES, follows);
        await until("the direct mail shown", () => shown(record, sid).includes(direct.digest));
        // The read the claim owes from the handled position brings the marker.
        session.holdRole(
          ROLE,
          JSON.stringify(grantedRoleClaim(roles, sid, PRESENCE.clientInstanceId ?? ""))
        );
        await until("the role gap reported", () => gaps.some((gap) => gap.mailbox === "role"));
        const firstSeq = await retentionGap(NO_ISSUES, clock);
        await until("both gaps reported", () => gaps.length === 2);
        expect(gaps.find((gap) => gap.mailbox === "session")).toEqual(
          await retentionReport(NO_ISSUES, firstSeq, [])
        );
        expect(gaps.find((gap) => gap.mailbox === "role")).toEqual(
          await roleGapReport(sid, role.covered)
        );
      } finally {
        roles.setLease({ kind: "held", sid: STATE.sid, ctx: STATE.ctx, generation: 1n, epoch: 1n });
      }
    });

    for (const [name, user, follow, reload] of [
      [
        "an event-type filter of the issues of project QA names exactly QA's issues",
        QA_EVENTS,
        QA_EVENT_FILTER,
        [{ kind: "project", project: "QA" }],
      ],
      [
        "the old wildcard filter names exactly the issues the context's scope permits",
        OLD_WILDCARD,
        "notifications.dispatch.issue.*.comment.created",
        [{ kind: "scope" }],
      ],
      [
        "every Dispatch subject names exactly the issues the context's scope permits",
        EVERY_DISPATCH,
        "notifications.dispatch.>",
        [{ kind: "scope" }],
      ],
    ] as const) {
      test(`a context whose one applied follow is ${name} for its own mailbox's retention gap`, async () => {
        const { clock, gaps } = await begin(user, [follow]);
        const firstSeq = await retentionGap(user, clock);
        await until("the gap reported", () => gaps.length === 1);
        expect(gaps).toEqual([await retentionReport(user, firstSeq, reload)]);
      });
    }

    test("a challenge's report before the registration again that a refused follow leads to names the follows that registration carries, never the follow still pending, with the context and the binding's record key", async () => {
      const { sid, ctx } = AGAIN;
      const { gaps, session } = await begin(AGAIN, [QA_EVENT_FILTER]);
      // Another instance of the session ends, and its end retires the context.
      const otherClock = drivenClock(START_MS);
      const other = await startSession({
        cluster,
        user: AGAIN,
        clock: otherClock,
        host: hostStandIn({ directory: hostDirectory(), now: () => otherClock.now() }),
        periods,
      });
      sessions.push(other);
      const ended = await settled("the other instance's end", endNativeSession([other]));
      expect(ended.contexts).toMatchObject([{ retired: true }]);
      const retirement = await until("the retirement's answer", () => {
        const answer = service.requestsOf("retire", AGAIN)[0]?.answer;
        return answer !== undefined && decodeEnvoyContextCommitAnswer(answer);
      });
      await settled("the follow", session.follow([PENDING_FOLLOW]));
      const register = service.requestsOf("register", AGAIN).at(-1);
      const again = decodeCatchup("CatchupRegisterRequest", JSON.stringify(register?.body));
      expect(again).toMatchObject({ topics: [QA_EVENT_FILTER] });
      const binding = again.acknowledges;
      const retired = binding?.retirement;
      if (binding === undefined || retired === undefined) {
        throw new Error("the registration again acknowledges no retirement");
      }
      expect(gaps).toEqual([
        {
          session: sid,
          mailbox: "context",
          kind: "context_retired",
          ctx,
          recordKey: contextRecordKey(ctx, gapChallengeRecordKey(binding)),
          retirementSeq: BigInt(retirement.seq),
          retirementStream: retired.stream,
          reload: [{ kind: "project", project: "QA" }],
        },
      ]);
    });
  }
);
