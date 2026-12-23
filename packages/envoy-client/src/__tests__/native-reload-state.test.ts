import { afterEach, describe, expect, test } from "bun:test";
import { type IssueReloadHint, roleSubject } from "@legion/contracts";
import {
  type CatchupRegisterRequest,
  type EnvoyContextBinding,
  gapChallengeRecordKey,
  gapDigest,
  sessionMailboxSubject,
} from "@legion/contracts/envoy-native";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import type { NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  mailboxesState,
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { type HostStandIn, hostStandIn, shown } from "../../test/native/host-stand-in";
import {
  grantedRoleClaim,
  type RoleReadStandIn,
  roleReadStandIn,
} from "../../test/native/role-read-stand-in";
import { type RoleStandIn, roleStandIn } from "../../test/native/role-stand-in";
import {
  clusterHooks,
  copyEnvelope,
  PRESENCE,
  PROJECT,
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

// The reload-state case of the restore checks on the three-server cluster, with the catch-up
// stand-in, a role-service stand-in and a host whose durable record is a file: each gap report
// keeps its kind and range and names, as its reload list, the Dispatch issue state that the
// context's applied follows name through the contracts' `issueReloadHints`. Direct mail, role mail,
// a follow of another family and a follow change still pending name nothing, and a role mailbox's
// gap names nothing at all. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-reload-state.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-reload-state-host");

const STATE = sessionUser("sess-reload-state");
const QA_EVENTS = sessionUser("sess-reload-qa-events");
const OLD_WILDCARD = sessionUser("sess-reload-old-wildcard");
const EVERY_DISPATCH = sessionUser("sess-reload-every-dispatch");
const AGAIN = sessionUser("sess-reload-again");
/** A mailbox no session reads, whose copies only move the stream's tail. */
const FILLER = sessionUser("sess-reload-filler");
const ROLE = "reload-reviewer";

/** An event-type filter of the issues of project QA. */
const QA_EVENT_FILTER = "notifications.dispatch.issue.QA.*.comment.created";
/** A follow the context sends while a row keeps it from being applied. */
const PENDING_FOLLOW = "notifications.dispatch.issue.HOLD.HOLD-3.>";

/** A host that keeps each gap report it is handed beside the stand-in's durable record. */
function recording(host: HostStandIn): {
  readonly host: NativeHost;
  readonly gaps: NativeGapReport[];
} {
  const gaps: NativeGapReport[] = [];
  return {
    gaps,
    host: {
      handle: (copy) => host.handle(copy),
      reportGap: (gap) => {
        gaps.push(gap);
        return host.reportGap(gap);
      },
      follows: () => host.follows(),
      waitsForNewerReader: (copy) => host.waitsForNewerReader(copy),
      withheldCopies: (session, ctx, count) => host.withheldCopies(session, ctx, count),
      refusedCopies: (session, ctx, marker) => host.refusedCopies(session, ctx, marker),
      contextIsNew: (session, ctx, seen) => host.contextIsNew(session, ctx, seen),
    },
  };
}

describe.skipIf(!nativeClusterEnabled)("the reload list of a native session's gap reports", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [STATE, QA_EVENTS, OLD_WILDCARD, EVERY_DISPATCH, AGAIN],
  });
  const periods = nativePeriods();
  const sessions: NativeSession[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  let roles: RoleStandIn;
  let roleReads: RoleReadStandIn;

  clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup") });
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
      await Promise.all([catchup?.close(), roles?.close()]).catch(() => {});
    },
  });

  afterEach(async () => {
    catchup.release();
    await Promise.all(sessions.splice(0).map((session) => session.close()));
  });

  /** `user`'s session, whose host follows `follows`, once its first read is answered and no request
   *  of it waits for an answer. */
  async function begin(user: NativeSessionUser, follows: readonly string[]) {
    const clock = drivenClock(START_MS);
    const record = hostStandIn({ directory: hostDirectory(), now: () => clock.now(), follows });
    const { host, gaps } = recording(record);
    const session = await startSession({ cluster, user, clock, host, minter: record, periods });
    sessions.push(session);
    await until("the context's first read", () => catchup.requestsOf("catchup", user).length > 0);
    await requestsAnswered(clock, periods);
    return { clock, record, gaps, session };
  }

  /** Has the context's read at the next heartbeat answer a retention gap from the stream's tail on,
   *  as a read that returned no copy above the context's watermark: the gap's first sequence. */
  async function retentionGap(user: NativeSessionUser, clock: DrivenClock): Promise<bigint> {
    await storeCopy(cluster, harness, FILLER, { label: `the tail past ${user.sid}` });
    const { tail } = await mailboxesState(await jetstreamManager(harness, { checkAPI: false }));
    const firstSeq = BigInt(tail + 1);
    catchup.answerGap({ kind: "retention", first_seq: firstSeq });
    clock.advance(periods.heartbeatMs);
    return firstSeq;
  }

  /** The report of `user`'s session mailbox's retention gap from `firstSeq`, with `reload`. */
  async function retentionReport(
    user: NativeSessionUser,
    firstSeq: bigint,
    reload: readonly IssueReloadHint[]
  ): Promise<Extract<NativeGapReport, { readonly mailbox: "session" }>> {
    return {
      session: user.sid,
      mailbox: "session",
      subject: sessionMailboxSubject(user.sid, user.ctx),
      mailboxStreamId: await cluster.mailboxStreamId(),
      kind: "retention",
      firstSeq,
      reload,
    };
  }

  test("a context whose applied follows are an issue in its new form, a second issue in the old form, one project's issues, every project's issues, a document and a GitHub repository, with direct mail in its mailbox and a follow pending, names exactly the three issue entries and the scope-wide entry for its own mailbox's retention gap, and nothing for the gap of a role mailbox it holds", async () => {
    const { sid, ctx } = STATE;
    const follows = [
      "notifications.dispatch.issue.INFRA.INFRA-12.>",
      "notifications.dispatch.issue.QA-7.>",
      "notifications.dispatch.issue.OPS.>",
      "notifications.dispatch.issue.*.>",
      "notifications.dispatch.document.INFRA.>",
      "notifications.github.acme.widgets.>",
    ];
    const direct = await storeCopy(cluster, harness, STATE, { label: "direct mail" });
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
    const { clock, record, gaps, session } = await begin(STATE, follows);
    await until("the direct mail shown", () => shown(record, sid).includes(direct.digest));

    catchup.defer("follow");
    const pending = session.follow([PENDING_FOLLOW]);
    await until("the follow sent", () => catchup.requestsOf("follow", STATE).length === 1);
    session.holdRole(
      ROLE,
      JSON.stringify(grantedRoleClaim(roles, sid, PRESENCE.clientInstanceId ?? ""))
    );
    await roles.sendFrame(marker.sequence);
    const firstSeq = await retentionGap(STATE, clock);
    await until("both gaps reported", () => gaps.length === 2);

    const identity = await cluster.mailboxStreamId();
    expect(gaps.find((gap) => gap.mailbox === "session")).toEqual(
      await retentionReport(STATE, firstSeq, [
        { kind: "scope" },
        { kind: "issue", project: "INFRA", key: "INFRA-12" },
        { kind: "project", project: "OPS" },
        { kind: "issue", project: "QA", key: "QA-7" },
      ])
    );
    expect(gaps.find((gap) => gap.mailbox === "role")).toEqual({
      session: sid,
      mailbox: "role",
      subject: roles.mailbox,
      mailboxStreamId: identity,
      kind: "expired",
      identity: {
        form: "scalar",
        digest: gapDigest(roles.mailbox, identity, covered.sequence),
        coveredSeq: covered.sequence,
      },
      reload: [],
    });
    expect(catchup.applied(sid, ctx)).toEqual([]);

    catchup.release("follow");
    await settled("the pending follow applied", pending);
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
    catchup.tailState(sid, ctx, { state: "retired", retirementSeq: 7 });
    await settled("the follow", session.follow([PENDING_FOLLOW]));
    const again = catchup.requestsOf("register", AGAIN).at(-1)?.request;
    expect(again).toMatchObject({ topics: [QA_EVENT_FILTER] });
    const binding = (again as CatchupRegisterRequest).acknowledges as EnvoyContextBinding;
    expect(gaps).toEqual([
      {
        session: sid,
        mailbox: "context",
        kind: "context_retired",
        ctx,
        recordKey: gapChallengeRecordKey(binding),
        retirementSeq: 7n,
        retirementStream: binding.retirement?.stream as string,
        reload: [{ kind: "project", project: "QA" }],
      },
    ]);
  });
});
