import { afterEach, describe, expect, test } from "bun:test";
import { agentSubject, dispatchIssueSubject } from "@legion/contracts";
import {
  CATCHUP_REPLAY_HEADER,
  dispatchAgentSubject,
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITIONS_BUCKET,
  encodeEnvoyNativePosition,
  envoyNativePositionKey,
  formatNatsTimeStamp,
  sessionLiveSubject,
  sessionMailboxSubject,
  type TokenAnswer,
  tokenAnswerContextId,
} from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { settled, until } from "@legion/test-fixtures/wait";
import { jetstreamManager } from "@nats-io/jetstream";
import { Kvm } from "@nats-io/kv";
import { type ConnectionOptions, errors, type NatsConnection } from "@nats-io/nats-core";
import { predecessorProgressOf } from "../../test/native/catchup-records";
import {
  type ChainRow,
  catchupRigMissing,
  catchupService,
} from "../../test/native/catchup-service";
import {
  msgHeaders,
  type NativeSessionUser,
  nativeCluster,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { connectionGate } from "../../test/native/connection-gate";
import { retireHead } from "../../test/native/context-heads";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { catchupFrame } from "../../test/native/frame-builders";
import { mintingStart, writeGenerationKey } from "../../test/native/generation-key";
import {
  answered,
  called,
  type HostStandIn,
  hostStandIn,
  sessionRecordKey,
  shown,
} from "../../test/native/host-stand-in";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  type CopyOptions,
  clusterHooks,
  copyEnvelope,
  copyHeaders,
  fence,
  observe,
  observedEach,
  positionWhen,
  readPosition,
  replaceMailboxesSettled,
  requestsAnswered,
  requestsWaiting,
  START_MS,
  type StoredCopy,
  sessionOptions,
  startSession,
  storeCopy,
  TOKEN,
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import type { NativeCopy, NativeGapReport } from "../native/host";
import { randomId128 } from "../native/ids";
import { changeNativeScope } from "../native/scope";
import type { AgentStreamControl, NativeSession } from "../native/session";

// A change of access that always ends and loses no mail in silence, on the three-server cluster
// with the catch-up service: what the replaced context O still owes holds the change up, a message
// that waits for its agent does not, and an act that never gets its answer does for two heartbeats
// at most; and the mail O had accepted and not finished reaches the new context N when the stream no
// longer has it. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-access-change.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-access-change-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const HOUR_MS = 60 * 60 * 1000;
const periods = nativePeriods({ presenceMs: 24 * HOUR_MS });
/** The longest a write or a dead letter may hold a change up. */
const LIMIT_MS = 2 * periods.heartbeatMs;

const ALPHA = "ALPHA";
const BRAVO = "BRAVO";
const CHARLIE = "CHARLIE";
const TOPIC = dispatchIssueSubject(ALPHA, "ALPHA-7", "comment.created");
const FOLLOWED = dispatchIssueSubject(ALPHA, "*", "comment.created");
const REPOSITORY = "notifications.github.example.widgets.pull_request.opened";
const NO_JSON = new TextEncoder().encode("a message that is no JSON");

/** A context of a row's session, whose token names `projects`. */
interface Scoped {
  readonly user: NativeSessionUser;
  readonly token: TokenAnswer;
}

const users: NativeSessionUser[] = [];

function scoped(row: string, ...projects: string[]): Scoped {
  const token: TokenAnswer = { ...TOKEN, scope: "named", projects };
  const sid = `sess-access-${row}`;
  const user = { sid, ctx: tokenAnswerContextId(token, sid) };
  users.push(user);
  return { user, token };
}

/** Row `row`'s session before and after it gains CHARLIE, so N may read all that O may. */
function widened(row: string): { readonly o: Scoped; readonly n: Scoped } {
  return { o: scoped(row, ALPHA, BRAVO), n: scoped(row, ALPHA, BRAVO, CHARLIE) };
}

const WAITS = {
  "may read it": widened("waits-kept"),
  "may not read it": { o: scoped("waits-lost", ALPHA, BRAVO), n: scoped("waits-lost", ALPHA) },
} as const;
const LATE_WRITE = widened("late-write");
const OPEN_CALL = widened("open-call");
const OPEN_REPORT = widened("open-report");
const UNSAVED = widened("unsaved-report");
const LOST_WRITE = widened("lost-write");
const ENDED = widened("ended-connection");
const LOST_ANSWER = widened("lost-answer");
const LANDS_LATE = widened("lands-late");
const THROWS = {
  "handle call": widened("throws-handle"),
  "reportGap call": widened("throws-report"),
} as const;
const CRASH = widened("crash");
const CRASH_MARKER = widened("crash-marker");
const HELD = {
  "the view of the new context admits them": widened("held-admitted"),
  "the new access does not permit them": {
    o: scoped("held-refused", ALPHA, BRAVO),
    n: scoped("held-refused", BRAVO),
  },
  "the new registration names no topic of theirs": widened("held-unfollowed"),
  "the mailbox stream was replaced": widened("held-replaced"),
  "both are direct mail": widened("held-direct"),
  "both are Dispatch's copies for the session": widened("held-dispatch"),
  "the connection was lost and came back before": widened("held-reconnected"),
} as const;
const VIEW_AGAIN = scoped("held-view-again", ALPHA);
const READ_AGAIN = scoped("held-read-again", ALPHA);
const DEAD = {
  "stored late": widened("dead-late"),
  "never sent": widened("dead-lost"),
} as const;
const GITHUB = widened("held-github");
const UNCHECKED = widened("held-unchecked");
const STILL_THERE = widened("held-still-there");
const FOLLOWED_LATER = widened("held-followed-later");
/** Row `row`'s session in its first access and two others. */
function moving(row: string) {
  return {
    a: scoped(row, ALPHA),
    b: scoped(row, ALPHA, BRAVO),
    c: scoped(row, ALPHA, BRAVO, CHARLIE),
  };
}
const TWICE = {
  registered: moving("twice"),
  "never registered": moving("twice-unregistered"),
} as const;
const BACK = moving("back");
const BACK_FAILED = moving("back-failed");
const BACK_RETIRING = moving("back-retiring");
const LATE_LOSS = moving("late-loss");
const RETURNS_TWICE = moving("returns-twice");
const RETURNS_RETIRING = moving("returns-retiring");
const PREDECESSOR_HELD = widened("held-predecessor");
const ENDED_SID = "sess-access-held-predecessor-ended";
const ENDED_X: NativeSessionUser = {
  sid: ENDED_SID,
  ctx: tokenAnswerContextId({ ...TOKEN, scope: "named", projects: [ALPHA] }, ENDED_SID),
};
const ENDED_Y: NativeSessionUser = {
  sid: ENDED_SID,
  ctx: tokenAnswerContextId({ ...TOKEN, scope: "named", projects: [ALPHA, BRAVO] }, ENDED_SID),
};

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "a change of access, on the catch-up service",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, { catchup: service, sessions: users });
    const sessions: NativeSession[] = [];
    let harness: NatsConnection;
    let origin = START_MS;
    let sources = 0n;

    const open = clusterHooks(cluster, {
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

    interface Started {
      readonly clock: DrivenClock;
      readonly host: HostStandIn;
      readonly controls: AgentStreamControl[];
      readonly session: NativeSession;
      /** What the context's live subject carried since the session started. */
      readonly seen: Awaited<ReturnType<typeof observe>>;
    }

    /** `context`'s session, activated, on the clock and host of `earlier` where given. */
    async function begin(
      context: Scoped,
      options: {
        readonly connect?: (options: ConnectionOptions) => Promise<NatsConnection>;
        readonly directory?: string;
      } = {}
    ): Promise<Started> {
      const clock = drivenClock(origin);
      const host = hostStandIn({
        directory: options.directory ?? hostDirectory(),
        now: () => clock.now(),
        follows: [FOLLOWED],
      });
      host.mint(context.user.sid);
      const controls: AgentStreamControl[] = [];
      const seen = await observe(cluster, open, context.user);
      const session = await startSession({
        cluster,
        user: context.user,
        token: context.token,
        clock,
        host,
        periods,
        controls,
        ...(options.connect === undefined ? {} : { connect: options.connect }),
      });
      sessions.push(session);
      await positionWhen(harness, context.user, "the context activated", (p) => {
        return p.activated === true;
      });
      await requestsAnswered(clock, periods);
      return { clock, host, controls, session, seen };
    }

    /** The requests that waited for their answers when the row's last change began. */
    let owed = 0;

    /** A change of `on`'s session to `to`, on its clock and host, and whether it ended yet. */
    function move(
      on: Started,
      to: Scoped,
      host: Parameters<typeof sessionOptions>[0]["host"] = on.host,
      connect?: (options: ConnectionOptions) => Promise<NatsConnection>
    ) {
      owed = requestsWaiting(on.clock, periods);
      const change = changeNativeScope(
        on.session,
        sessionOptions({
          cluster,
          user: to.user,
          token: to.token,
          clock: on.clock,
          host,
          minter: on.host,
          periods,
          controls: on.controls,
          ...(connect === undefined ? {} : { connect }),
        })
      );
      const state = { ended: false };
      change.then(
        ({ context }) => {
          sessions.push(context);
          state.ended = true;
        },
        () => {
          state.ended = true;
        }
      );
      return { change, state };
    }

    /** Waits until `context` is registered, its requests answered but for those that waited when
     *  the change began, and has taken what was sent to it since. Its first tail check goes only
     *  then: a new context's first registration is answered with a challenge. */
    async function registered(context: Scoped, on: Started): Promise<void> {
      await until("the new context registered", () =>
        service.requestsOf("tail", context.user).some(({ answer }) => answer !== undefined)
      );
      await requestsAnswered(on.clock, periods, owed);
      await fence(harness, context.user.sid, on.controls);
    }

    /** Stores a copy in `context`'s mailbox, direct mail of `project` unless `extra` says else. */
    function store(
      context: Scoped,
      label: string,
      project: string,
      extra: Partial<CopyOptions> = {}
    ): Promise<StoredCopy> {
      sources += 1n;
      return storeCopy(cluster, harness, context.user, {
        label,
        originSubject: agentSubject(project, context.user.sid),
        originProject: project,
        sourceSeq: sources,
        ...extra,
      });
    }

    /** Stores a copy that `on`'s host leaves waiting for its agent. */
    async function waiting(
      on: Started,
      context: Scoped,
      project: string,
      extra: Partial<CopyOptions> = {}
    ): Promise<StoredCopy> {
      on.host.holdCalls(true);
      const copy = await store(context, "waits for its agent", project, extra);
      await until("the call", () => on.host.heldCalls().includes(copy.digest));
      on.host.waitOn(copy.digest);
      on.host.holdCalls(false);
      on.host.answerHeld(copy.digest);
      await until("the wait", () =>
        answered(on.host, context.user.sid, copy.digest).includes("wait")
      );
      return copy;
    }

    /** `on`'s host as the new context calls it: its first call, a gap report's too, ends the wait, so
     *  the old context, which works on until the new one is registered, delivers nothing more, and
     *  `calls` holds the copies the new context gave it. */
    function endsWait(on: Started) {
      const calls: string[] = [];
      const host = {
        ...on.host,
        handle: (copy: NativeCopy) => {
          calls.push(copy.publicationDigest);
          on.host.waitOn(undefined);
          return on.host.handle(copy);
        },
        reportGap: (gap: NativeGapReport) => {
          on.host.waitOn(undefined);
          return on.host.reportGap(gap);
        },
      };
      return { calls, host };
    }

    async function remove(...copies: readonly StoredCopy[]): Promise<void> {
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      for (const copy of copies) await jsm.streams.deleteMessage(ENVOY_MAILBOXES_STREAM, copy.seq);
    }

    /** Drops `connection`, and waits until it is back. */
    async function reconnect(connection: NatsConnection | undefined): Promise<void> {
      await connection?.reconnect();
      await until("the connection back", () =>
        connection?.flush().then(
          () => true,
          () => false
        )
      );
    }

    /** Waits until `on`'s first context took the live frame of each of `copies`, and everything
     *  else sent to it before now. */
    async function took(on: Started, ...copies: readonly StoredCopy[]): Promise<void> {
      await until("the live frames", () =>
        observedEach(
          on.seen,
          copies.map((copy) => copy.seq)
        )
      );
      await fence(harness, on.session.session, on.controls);
    }

    /** The host's next retry, once it is armed. */
    async function retry(on: Started): Promise<void> {
      await until("the host's retry armed", () =>
        on.clock.pending().some((timer) => timer.ms === periods.hostRetryMs)
      );
      on.clock.advance(periods.hostRetryMs);
    }

    for (const [access, { o, n }] of Object.entries(WAITS)) {
      test(`(1) a message waits for its agent when the session changes to an access that ${access}: the change ends, no position passes the message, ${access === "may read it" ? "it comes again under its digest" : "it does not come again"}, and the later mail comes`, async () => {
        const { sid } = o.user;
        const on = await begin(o);
        const watch = await watchPosition(harness, o.user);
        try {
          const waits = await waiting(on, o, BRAVO);
          const later = await store(o, "later", ALPHA);
          await took(on, later);
          const from = on.host.events().length;
          await settled("the change", move(on, n).change);
          on.host.waitOn(undefined);
          await until("the later mail", () => {
            if (on.clock.pending().some((timer) => timer.ms === periods.hostRetryMs)) {
              on.clock.advance(periods.hostRetryMs);
            }
            return shown(on.host, sid).includes(later.digest);
          });
          const kept = access === "may read it" ? [waits.digest] : [];
          expect(new Set(called(on.host, sid, from))).toEqual(new Set([...kept, later.digest]));
          expect(shown(on.host, sid)).toEqual([...kept, later.digest]);
          expect(watch.writes.every((write) => write.mailbox_seq < waits.seq)).toBe(true);
        } finally {
          watch.stop();
        }
      });
    }

    test("(2, position write) the write of a message the host answered applied is confirmed late, within two heartbeats: the new context hands over no session mail before, and the message does not come again", async () => {
      const { o, n } = LATE_WRITE;
      const gate = connectionGate();
      const on = await begin(o, { connect: gate.connect });
      gate.hold("position", { which: (body) => text(body).includes('"outcome":"handled"') });
      const finished = await store(o, "finished", ALPHA);
      await until("the held write", () => gate.held("position").length === 1);
      const later = await store(n, "later", ALPHA);
      const { change, state } = move(on, n);
      await registered(n, on);
      // The write is lost once and goes again after its retry interval.
      on.clock.advance(periods.heartbeatMs);
      await until("the write's retry armed", () =>
        on.clock.pending().some((timer) => timer.ms === periods.unavailableRetryMs)
      );
      on.clock.advance(periods.unavailableRetryMs);
      await until("the write sent again", () => gate.held("position").length === 2);
      await took(on);
      expect(state.ended).toBe(false);
      expect(service.requestsOf("catchup", n.user)).toEqual([]);
      expect(called(on.host, o.user.sid)).toEqual([finished.digest]);
      gate.release("position");
      await settled("the change", change);
      await until("the later mail", () => shown(on.host, o.user.sid).includes(later.digest));
      expect(called(on.host, o.user.sid)).toEqual([finished.digest, later.digest]);
    });

    test("(2, handle call) an open call is not cancelled, past two heartbeats: the new context hands over no session mail until the host answered it, and the answer counts in the old context", async () => {
      const { o, n } = OPEN_CALL;
      const { sid } = o.user;
      const on = await begin(o);
      on.host.holdCalls(true);
      const open = await store(o, "still with its host", ALPHA);
      await until("the call", () => on.host.heldCalls().includes(open.digest));
      on.host.holdCalls(false);
      const later = await store(n, "later", ALPHA);
      const { change, state } = move(on, n);
      await registered(n, on);
      on.clock.advance(3 * periods.heartbeatMs);
      await took(on);
      expect(state.ended).toBe(false);
      expect(called(on.host, sid)).toEqual([open.digest]);
      on.host.answerHeld(open.digest);
      await settled("the change", change);
      await until("the later mail", () => shown(on.host, sid).includes(later.digest));
      expect(shown(on.host, sid)).toEqual([open.digest, later.digest]);
      expect(answered(on.host, sid, open.digest)[0]).toBe("applied");
    });

    test("(2, reportGap call) an open report of a session gap is not cancelled: the new context hands over no session mail until the host answered it", async () => {
      const { o, n } = OPEN_REPORT;
      const { sid } = o.user;
      const on = await begin(o);
      const answer = Promise.withResolvers<void>();
      const report = on.host.reportGap;
      let open = 0;
      on.host.reportGap = async (gap) => {
        open += 1;
        await answer.promise;
        return report(gap);
      };
      await replaceMailboxesSettled(cluster, on.clock, periods);
      on.clock.advance(periods.heartbeatMs);
      await until("the report", () => open === 1);
      const later = await store(n, "later", ALPHA);
      const { change, state } = move(on, n);
      await registered(n, on);
      on.clock.advance(3 * periods.heartbeatMs);
      await took(on);
      expect(state.ended).toBe(false);
      expect(called(on.host, sid)).toEqual([]);
      answer.resolve();
      await settled("the change", change);
      await until("the later mail", () => shown(on.host, sid).includes(later.digest));
      expect(on.host.reports()[0]).toMatchObject({ mailbox: "stream", kind: "stream_replaced" });
    });

    test("(2, unsaved report) a replaced stream's report behind a waiting message, which no mailbox holds a marker of: the change ends, and the new context tells it before any mail, again while the host answers it wait, until the host saved it, with no position moved past the message", async () => {
      const { o, n } = UNSAVED;
      const { sid, ctx } = o.user;
      const on = await begin(o);
      const waits = await waiting(on, o, ALPHA);
      const old = await cluster.mailboxStreamId();
      const identity = await replaceMailboxesSettled(cluster, on.clock, periods);
      const watch = await watchPosition(harness, o.user);
      try {
        on.clock.advance(periods.heartbeatMs);
        await requestsAnswered(on.clock, periods);
        const later = await store(n, "later", ALPHA);
        on.host.answerReports(["wait", "wait"]);
        on.host.waitOn(undefined);
        const from = on.host.events().length;
        await settled("the change", move(on, n).change);
        const told = () => on.host.reports().filter((gap) => gap.mailbox === "stream");
        await until("the report", () => told().length === 1);
        await retry(on);
        await until("the report again", () => told().length === 2);
        expect(called(on.host, sid, from)).toEqual([]);
        await retry(on);
        await until("the report saved", () => told().length === 3);
        const recordKey = `stream ${sessionMailboxSubject(sid, ctx)} ${identity} stream_replaced`;
        expect(told().map((gap) => gap.recordKey)).toEqual([recordKey, recordKey, recordKey]);
        expect(on.host.record().sessions[sid]?.gaps).toHaveProperty([recordKey]);
        expect(
          watch.writes.every(
            (write) => write.mailbox_stream_id !== old || write.mailbox_seq < waits.seq
          )
        ).toBe(true);
        await until("the later mail", () => shown(on.host, sid).includes(later.digest));
      } finally {
        watch.stop();
      }
    });

    test("(3, never stored) a write that never reaches its store holds the change up for two heartbeats from its start and no longer: the message comes again, answered already-applied, and the later mail comes", async () => {
      const { o, n } = LOST_WRITE;
      const { sid } = o.user;
      const gate = connectionGate();
      const on = await begin(o, { connect: gate.connect });
      gate.hold("position");
      const finished = await store(o, "finished", ALPHA);
      await until("the held write", () => gate.held("position").length > 0);
      const later = await store(o, "later", ALPHA);
      await took(on, later);
      const { change, state } = move(on, n);
      await registered(n, on);
      on.clock.advance(LIMIT_MS - 1);
      await took(on);
      expect(state.ended).toBe(false);
      on.clock.advance(1);
      await settled("the change", change);
      await until("the later mail", () => shown(on.host, sid).includes(later.digest));
      expect(answered(on.host, sid, finished.digest)).toEqual(["applied", "already-applied"]);
      expect(called(on.host, sid)).toEqual([finished, finished, later].map((copy) => copy.digest));
    });

    test("(3, ended connection) the old connection ends for good while its write is owed: the change ends at once, and the message comes again, answered already-applied", async () => {
      const { o, n } = ENDED;
      const { sid } = o.user;
      const gate = connectionGate();
      const connections: NatsConnection[] = [];
      const on = await begin(o, {
        connect: async (options) => {
          const connection = await gate.connect(options);
          connections.push(connection);
          return connection;
        },
      });
      gate.hold("position");
      const finished = await store(o, "finished", ALPHA);
      await until("the held write", () => gate.held("position").length > 0);
      const { change, state } = move(on, n);
      await registered(n, on);
      expect(state.ended).toBe(false);
      await connections[0]?.close();
      const { retirement } = await settled("the change", change);
      expect((await settled("the retirement", retirement)).attempts).toEqual([]);
      await until("the message again", () => answered(on.host, sid, finished.digest).length === 2);
      expect(answered(on.host, sid, finished.digest)).toEqual(["applied", "already-applied"]);
    });

    test("(3, lost answer) a write that lands, its answer lost, holds the change up for two heartbeats at most, and the agent sees nothing twice", async () => {
      const { o, n } = LOST_ANSWER;
      const { sid } = o.user;
      const gate = connectionGate();
      const on = await begin(o, { connect: gate.connect });
      gate.dropAnswer("position", { count: Number.POSITIVE_INFINITY });
      const finished = await store(o, "finished", ALPHA);
      await positionWhen(harness, o.user, "the write landed", (p) => {
        return p.mailbox_seq === finished.seq;
      });
      const { change } = move(on, n);
      await registered(n, on);
      on.clock.advance(LIMIT_MS);
      await settled("the change", change);
      const later = await store(n, "later", ALPHA);
      await until("the later mail", () => shown(on.host, sid).includes(later.digest));
      expect(shown(on.host, sid)).toEqual([finished.digest, later.digest]);
    });

    test("(3, lands late) a write that lands after the change ended hides no unread message, and the agent sees nothing twice", async () => {
      const { o, n } = LANDS_LATE;
      const { sid } = o.user;
      const gate = connectionGate();
      const on = await begin(o, { connect: gate.connect });
      gate.hold("position");
      const finished = await store(o, "finished", ALPHA);
      await until("the held write", () => gate.held("position").length > 0);
      const [late] = gate.held("position");
      const unread = await store(o, "unread", ALPHA);
      await took(on, unread);
      on.host.holdCalls([unread.digest]);
      const { change } = move(on, n);
      await registered(n, on);
      on.clock.advance(LIMIT_MS);
      const { retirement } = await settled("the change", change);
      await settled("the retirement", retirement);
      late?.land(harness);
      await positionWhen(harness, o.user, "the write landed", (p) => {
        return p.mailbox_seq === finished.seq;
      });
      await until("the unread message's call", () => on.host.heldCalls().includes(unread.digest));
      on.host.answerHeld(unread.digest);
      await until("the unread message", () => shown(on.host, sid).includes(unread.digest));
      expect(shown(on.host, sid)).toEqual([finished.digest, unread.digest]);
    });

    test("(5, handle call) a call that ends in an error during the change counts as wait: the change ends, and the message comes again", async () => {
      const { o, n } = THROWS["handle call"];
      const { sid } = o.user;
      const on = await begin(o);
      const fails = Promise.withResolvers<void>();
      const { handle } = on.host;
      let calls = 0;
      on.host.handle = async (copy) => {
        calls += 1;
        if (calls > 1) return handle(copy);
        await fails.promise;
        throw new Error("the host failed");
      };
      const copy = await store(o, "its call fails", ALPHA);
      await until("the call", () => calls === 1);
      const { change } = move(on, n);
      await registered(n, on);
      fails.resolve();
      await settled("the change", change);
      await until("the message", () => shown(on.host, sid).includes(copy.digest));
      expect(await settled("the old context's end", on.session.ended)).toEqual({ reason: "ended" });
    });

    test("(5, reportGap call) a report that ends in an error during the change saves nothing: the change ends, and the new context tells the host the loss until it saved it", async () => {
      const { o, n } = THROWS["reportGap call"];
      const { sid } = o.user;
      const on = await begin(o);
      const fails = Promise.withResolvers<void>();
      const report = on.host.reportGap;
      let calls = 0;
      on.host.reportGap = async (gap) => {
        calls += 1;
        if (calls > 1) return report(gap);
        await fails.promise;
        throw new Error("the host failed");
      };
      await replaceMailboxesSettled(cluster, on.clock, periods);
      on.clock.advance(periods.heartbeatMs);
      await until("the report", () => calls === 1);
      const { change } = move(on, n);
      await registered(n, on);
      fails.resolve();
      await settled("the change", change);
      await until("the loss told again", () => on.host.reports().length === 1);
      expect(on.host.reports()).toEqual([expect.objectContaining({ mailbox: "stream" })]);
      expect(Object.keys(on.host.record().sessions[sid]?.gaps ?? {})).toHaveLength(1);
      expect(await settled("the old context's end", on.session.ended)).toEqual({ reason: "ended" });
    });

    test("(6) a crash during the change, the host's answer of one message recorded and its write not durable: the restarted session, in its new access, shows nothing twice and skips no unread message", async () => {
      const { o, n } = CRASH;
      const { sid } = o.user;
      const directory = hostDirectory();
      const gate = connectionGate();
      const on = await begin(o, { connect: gate.connect, directory });
      gate.hold("position");
      const finished = await store(o, "finished", ALPHA);
      await until("the held write", () => gate.held("position").length > 0);
      const unread = await store(o, "unread", BRAVO);
      await took(on, unread);
      const { change } = move(on, n);
      await registered(n, on);
      const stored = await readPosition(harness, o.user);
      expect(stored?.position.mailbox_seq).toBeLessThan(finished.seq);
      const failed = change.then(
        ({ context }) => context.close(),
        () => {}
      );
      await on.session.close();
      await failed;
      const host = hostStandIn({ directory, now: () => on.clock.now(), follows: [FOLLOWED] });
      const session = await startSession({
        cluster,
        user: n.user,
        token: n.token,
        clock: on.clock,
        host,
        minter: host,
        periods,
      });
      sessions.push(session);
      await until("the unread message", () => shown(host, sid).includes(unread.digest));
      expect(shown(host, sid)).toEqual([finished.digest, unread.digest]);
    });

    test("(6, marker) a crash after the new context registered, while the host has not saved the loss that a marker in the old context's mailbox names: the restarted session, in its new access, is told of that loss once more and saves it, and the unread message behind it comes", async () => {
      const { o, n } = CRASH_MARKER;
      const { sid } = o.user;
      const directory = hostDirectory();
      const on = await begin(o, { directory });
      const mailbox = sessionMailboxSubject(sid, o.user.ctx);
      on.host.answerReports(Array(8).fill("wait"));
      const marker = await storeFanoutMarker(harness, {
        kind: "retention",
        mailboxSubject: mailbox,
        gapStreamId: "0".repeat(32),
        gapFirstSeq: 1n,
      });
      await until("the report", () => on.host.reports().length === 1);
      const unread = await store(o, "unread", BRAVO);
      await took(on, unread);
      await settled("the change", move(on, n).change);
      await until("the new context's report", () => on.host.reports().length > 1);
      for (const each of sessions.splice(0)) await each.close();
      const host = hostStandIn({ directory, now: () => on.clock.now(), follows: [FOLLOWED] });
      const session = await startSession({
        cluster,
        user: n.user,
        token: n.token,
        clock: on.clock,
        host,
        minter: host,
        periods,
      });
      sessions.push(session);
      await until("the unread message", () => shown(host, sid).includes(unread.digest));
      const recordKey = sessionRecordKey(
        mailbox,
        await cluster.mailboxStreamId(),
        "retention",
        marker
      );
      expect(answered(host, sid, recordKey).filter((each) => each !== "wait")).toEqual(["applied"]);
      expect(shown(host, sid)).toEqual([unread.digest]);
    });

    for (const [what, { o, n }] of Object.entries(HELD)) {
      const given = !what.startsWith("the new ");
      test(`(7) the old context holds two copies the stream no longer has, one that waits and one queued behind it, and ${what}: the host gets ${given ? "both, once each, in stored order before the later mail" : "neither, and the later mail comes"}`, async () => {
        const { sid } = o.user;
        const connections: NatsConnection[] = [];
        const gate = connectionGate();
        const on = await begin(o, {
          connect: async (options) => {
            const connection = await gate.connect(options);
            connections.push(connection);
            return connection;
          },
        });
        const direct = what === "both are direct mail" || what.startsWith("the new access");
        const topic = direct
          ? {}
          : { originSubject: what.includes("Dispatch") ? dispatchAgentSubject(ALPHA, sid) : TOPIC };
        const waits = await waiting(on, o, ALPHA, topic);
        const queued = await store(o, "queued behind it", ALPHA, topic);
        const later = await store(o, "later", BRAVO);
        await took(on, queued, later);
        const replaced = what === "the mailbox stream was replaced";
        let after = later;
        if (replaced) {
          await replaceMailboxesSettled(cluster, on.clock, periods);
          after = await store(o, "later", BRAVO);
        } else {
          await remove(waits, queued);
        }
        if (what.startsWith("the connection")) {
          await reconnect(connections[0]);
          await requestsAnswered(on.clock, periods);
          await took(on);
        }
        if (what.startsWith("the new registration")) on.host.setFollows([]);
        const { calls, host } = endsWait(on);
        const watch = await watchPosition(harness, n.user);
        try {
          await settled("the change", move(on, n, host).change);
          await until("the later mail", () => shown(on.host, sid).includes(after.digest));
          const copies = replaced ? [waits, queued, later, after] : [waits, queued, later];
          const expected = given ? copies : [after];
          expect(calls).toEqual(expected.map((copy) => copy.digest));
          if (replaced) {
            const identity = await cluster.mailboxStreamId();
            await until("the later mail passed", () =>
              watch.writes.some(
                (write) => write.read_seq >= after.seq && write.mailbox_stream_id === identity
              )
            );
            const passed = watch.writes.filter((write) => write.outcome === "handled");
            expect(passed.map((write) => write.read_seq)).toEqual([after.seq]);
          }
        } finally {
          watch.stop();
        }
      });
    }

    test("(7, the same context) its view starts again while it holds two copies the stream no longer has: its host gets both, in stored order before the later mail", async () => {
      const { sid } = VIEW_AGAIN.user;
      const on = await begin(VIEW_AGAIN);
      // The host answers every copy wait, and saves the gap reports the registration again needs.
      const { handle } = on.host;
      let asked = 0;
      let waitsStill = true;
      on.host.handle = async (copy) => {
        asked += 1;
        return waitsStill ? "wait" : handle(copy);
      };
      const waits = await store(VIEW_AGAIN, "waits for its agent", ALPHA);
      await until("the wait", () => asked === 1);
      const queued = await store(VIEW_AGAIN, "queued behind it", ALPHA);
      const later = await store(VIEW_AGAIN, "later", ALPHA);
      await took(on, queued, later);
      await remove(waits, queued);
      await retireHead(harness, VIEW_AGAIN.user);
      const registrations = service.requestsOf("register", VIEW_AGAIN.user).length;
      on.clock.advance(periods.heartbeatMs);
      await until(
        "the context registered again",
        () => service.requestsOf("register", VIEW_AGAIN.user).length > registrations
      );
      await positionWhen(harness, VIEW_AGAIN.user, "the view's start again", (p) => {
        return p.activated !== true && p.read_seq === 0;
      });
      waitsStill = false;
      await until("the later mail", () => {
        if (on.clock.pending().some((timer) => timer.ms === periods.hostRetryMs)) {
          on.clock.advance(periods.hostRetryMs);
        }
        return shown(on.host, sid).includes(later.digest);
      });
      expect(shown(on.host, sid)).toEqual([waits, queued, later].map((copy) => copy.digest));
    });

    test("(7, a read of the same view) a heartbeat's tail check starts a read while a message waits for its agent, and the stream no longer has the copy queued behind it: the host gets both, in stored order before the later mail", async () => {
      const { sid } = READ_AGAIN.user;
      const on = await begin(READ_AGAIN);
      const waits = await waiting(on, READ_AGAIN, ALPHA);
      const queued = await store(READ_AGAIN, "queued behind it", ALPHA);
      await took(on, queued);
      await remove(queued);
      const later = await store(READ_AGAIN, "later", ALPHA);
      await took(on, later);
      const reads = () => service.requestsOf("catchup", READ_AGAIN.user);
      const before = reads().length;
      on.clock.advance(periods.heartbeatMs);
      await until("the tail check's read answered", () =>
        reads()
          .slice(before)
          .some(({ answer }) => answer !== undefined)
      );
      await requestsAnswered(on.clock, periods);
      await took(on);
      on.host.waitOn(undefined);
      await until("the later mail", () => {
        if (on.clock.pending().some((timer) => timer.ms === periods.hostRetryMs)) {
          on.clock.advance(periods.hostRetryMs);
        }
        return shown(on.host, sid).includes(later.digest);
      });
      expect(shown(on.host, sid)).toEqual([waits, queued, later].map((copy) => copy.digest));
    });

    for (const [what, { o, n }] of Object.entries(DEAD)) {
      const late = what === "stored late";
      test(`(a) the old context owes a dead letter that is ${what}: ${late ? "the new context hands over no session mail before it is stored, the message does not come again and its sender gets one notice" : "the change ends within two heartbeats, the new context meets the message again and stores the dead letter, and the later mail comes"}`, async () => {
        const { sid } = o.user;
        const gate = connectionGate();
        const on = await begin(o, { connect: gate.connect });
        gate.hold("deadletter");
        const refused = await store(o, "no envelope", ALPHA, { envelope: NO_JSON });
        await until("the owed dead letter", () => gate.held("deadletter").length === 1);
        const later = await store(o, "later", ALPHA);
        await until("the later mail shown", () => shown(on.host, sid).includes(later.digest));
        const { change, state } = move(on, n);
        await registered(n, on);
        on.clock.advance(LIMIT_MS - 1);
        await took(on);
        expect(state.ended).toBe(false);
        expect(service.requestsOf("deadletter", n.user)).toEqual([]);
        if (late) gate.release("deadletter");
        else on.clock.advance(1);
        await settled("the change", change);
        const after = await store(n, "after", ALPHA);
        await until("the mail after", () => shown(on.host, sid).includes(after.digest));
        await until("the dead letter", () => {
          const letters = service.requestsOf("deadletter", late ? o.user : n.user);
          return letters.length === 1 && letters[0]?.answer !== undefined;
        });
        expect(service.requestsOf("deadletter", o.user)).toHaveLength(late ? 1 : 0);
        expect(service.requestsOf("deadletter", n.user)).toHaveLength(late ? 0 : 1);
        expect(called(on.host, sid)).not.toContain(refused.digest);
        expect(shown(on.host, sid)).toEqual([later.digest, after.digest]);
      });
    }

    test("(b) a held copy of a GitHub repository that left the stream by age, which the new context follows but whose access under the new token the library cannot tell: the host does not get it, the new context tells a retention gap, and the later mail comes", async () => {
      const { o, n } = GITHUB;
      const { sid } = o.user;
      const on = await begin(o);
      const waits = await waiting(on, o, ALPHA);
      const github = await store(o, "a pull request", ALPHA, {
        originSubject: REPOSITORY,
        originProject: "",
      });
      on.host.setFollows([FOLLOWED, REPOSITORY]);
      await took(on, github);
      await remove(waits, github);
      const stored = await readPosition(harness, o.user);
      if (stored === undefined) throw new Error("the context stored no position");
      const aged = formatNatsTimeStamp(BigInt(Date.now() - 80 * HOUR_MS) * 1_000_000n);
      await (await new Kvm(harness).open(ENVOY_POSITIONS_BUCKET)).update(
        envoyNativePositionKey(sid, o.user.ctx),
        encodeEnvoyNativePosition({ ...stored.position, accounted_at: aged }),
        stored.revision
      );
      await settled("the change", move(on, n, endsWait(on).host).change);
      const later = await store(n, "later", ALPHA);
      await until("the later mail", () => shown(on.host, sid).includes(later.digest));
      expect(shown(on.host, sid)).toEqual([waits.digest, later.digest]);
      await until("the retention gap", () =>
        on.host.reports().some((gap) => gap.mailbox === "session" && gap.kind === "retention")
      );
    });

    test("(c) an operator's replay and a frame that waits for the check of its stream identity, of messages the stream no longer has, are not handed over", async () => {
      const { o, n } = UNCHECKED;
      const { sid, ctx } = o.user;
      const gate = connectionGate();
      const connections: NatsConnection[] = [];
      const on = await begin(o, {
        connect: async (options) => {
          const connection = await gate.connect(options);
          connections.push(connection);
          return connection;
        },
      });
      const done = await store(o, "handled before", ALPHA);
      await positionWhen(harness, o.user, "the first copy passed", (p) => {
        return p.mailbox_seq === done.seq;
      });
      const waits = await waiting(on, o, ALPHA);
      const replayed = await copyHeaders(cluster, o.user, {
        label: "replayed",
        originSubject: agentSubject(ALPHA, sid),
        originProject: ALPHA,
      });
      const frame = catchupFrame(replayed.headers, BigInt(done.seq), BigInt(done.seq - 1), {
        mailbox: sessionMailboxSubject(sid, ctx),
        identity: await cluster.mailboxStreamId(),
        requestId: randomId128(),
      });
      harness.publish(
        sessionLiveSubject(sid, ctx),
        copyEnvelope(agentSubject(ALPHA, sid), "replayed"),
        { headers: msgHeaders([...frame, [CATCHUP_REPLAY_HEADER, "operator-1"]]) }
      );
      await until("the replay", () => observedEach(on.seen, [done.seq], "catchup"));
      await fence(harness, sid, on.controls);
      gate.hold("tail");
      await reconnect(connections[0]);
      await until("the held tail check", () => gate.held("tail").length > 0);
      const unchecked = await store(o, "unchecked", ALPHA);
      await until("the unchecked frame", () => observedEach(on.seen, [unchecked.seq]));
      await fence(harness, sid, on.controls);
      await remove(done, waits, unchecked);
      const { calls, host } = endsWait(on);
      await settled("the change", move(on, n, host).change);
      const later = await store(n, "later", ALPHA);
      await until("the later mail", () => shown(on.host, sid).includes(later.digest));
      expect(calls).toEqual([waits.digest, later.digest]);
    });

    test("(d) a held copy the stream still has comes once from the new context, from its view, in stored order", async () => {
      const { o, n } = STILL_THERE;
      const { sid } = o.user;
      const on = await begin(o);
      const waits = await waiting(on, o, ALPHA);
      const queued = await store(o, "queued behind it", ALPHA);
      const later = await store(o, "later", BRAVO);
      await took(on, queued, later);
      const { calls, host } = endsWait(on);
      const watch = await watchPosition(harness, n.user);
      try {
        await settled("the change", move(on, n, host).change);
        await until("the later mail", () => shown(on.host, sid).includes(later.digest));
        expect(calls).toEqual([waits, queued, later].map((copy) => copy.digest));
        await until("the later mail passed", () =>
          watch.writes.some((write) => write.outcome === "handled" && write.read_seq >= later.seq)
        );
        expect(
          watch.writes.filter((write) => write.outcome === "handled").map((write) => write.read_seq)
        ).toEqual([waits.seq, queued.seq, later.seq]);
      } finally {
        watch.stop();
      }
    });

    /** `a`'s session with one message still with its host and a later one handled. */
    async function openCall(
      a: Scoped,
      connect?: (options: ConnectionOptions) => Promise<NatsConnection>
    ) {
      const on = await begin(a, connect === undefined ? {} : { connect });
      on.host.holdCalls(true);
      const open = await store(a, "still with its host", ALPHA);
      await until("the open call", () => on.host.heldCalls().includes(open.digest));
      on.host.holdCalls(false);
      const beside = await store(a, "handled beside it", ALPHA);
      await until("the call beside it", () => shown(on.host, a.user.sid).includes(beside.digest));
      return { on, open, beside };
    }

    for (const [when, { a, b, c }] of Object.entries(TWICE)) {
      test(`(4, twice) the session changes to B and then to C while its first context has an open call, B ${when}: C reads and hands over nothing before the call is answered, then all of it in order, the change to B rejects, and both earlier contexts are retired`, async () => {
        const { sid } = a.user;
        const { on, open, beside } = await openCall(a);
        const gate = connectionGate();
        if (when !== "registered") gate.hold("register");
        const first = move(on, b, on.host, gate.connect);
        if (when === "registered") await registered(b, on);
        else await until("B's registration held", () => gate.held("register").length === 1);
        const second = move(on, c);
        await registered(c, on);
        const later = await store(c, "later", ALPHA);
        await fence(harness, sid, on.controls);
        expect(second.state.ended).toBe(false);
        expect(called(on.host, sid)).toEqual([open.digest, beside.digest]);
        for (const { user } of [b, c]) expect(service.requestsOf("catchup", user)).toEqual([]);
        on.host.answerHeld(open.digest);
        const change = await settled("the change to C", second.change);
        const replaced = first.change.catch((error: unknown) => error);
        expect(await settled("the change to B", replaced)).toBeInstanceOf(Error);
        await until("the later mail", () => shown(on.host, sid).includes(later.digest));
        expect(shown(on.host, sid)).toEqual([beside, open, later].map((copy) => copy.digest));
        expect((await settled("the retirement", change.retirement)).retired).toBe(true);
        await until("B's retirement", () => service.requestsOf("retire", b.user).length === 1);
      });
    }

    /** A connection whose position writes are named `writer` in `log`. */
    function namesWrites(log: string[], writer: string) {
      const gate = connectionGate();
      return async (options: ConnectionOptions) => {
        const connection = await gate.connect(options);
        const publish = connection.publish.bind(connection);
        connection.publish = (subject, payload, publishOptions) => {
          if (subject.startsWith(`$KV.${ENVOY_POSITIONS_BUCKET}.`)) log.push(writer);
          publish(subject, payload, publishOptions);
        };
        return connection;
      };
    }

    test("(4, back) the session changes to B and back to its first access while its first context has an open call: that context is not retired and its mail goes on in order, its earlier run writes nothing after the later run's first write, and B is retired", async () => {
      const { a, b } = BACK;
      const { sid } = a.user;
      const writes: string[] = [];
      const { on, open, beside } = await openCall(a, namesWrites(writes, "earlier"));
      const first = move(on, b);
      await registered(b, on);
      const connect = namesWrites(writes, "later");
      let dialed = false;
      const back = move(on, a, on.host, (options) => {
        dialed = true;
        return connect(options);
      });
      // A run that did not wait for the open call dials before this round trip ends.
      await harness.flush();
      expect(dialed).toBe(false);
      on.host.answerHeld(open.digest);
      await settled("the change back", back.change);
      const replaced = first.change.catch((error: unknown) => error);
      expect(await settled("the change to B", replaced)).toBeInstanceOf(Error);
      const later = await store(a, "later", ALPHA);
      await until("the later mail", () => shown(on.host, sid).includes(later.digest));
      expect(shown(on.host, sid)).toEqual([beside, open, later].map((copy) => copy.digest));
      await positionWhen(harness, a.user, "the later run's write", (p) => {
        return p.mailbox_seq === later.seq;
      });
      await until("B's retirement", () => service.requestsOf("retire", b.user).length === 1);
      expect(await settled("the earlier run's end", on.session.ended)).toEqual({
        reason: "closed",
      });
      expect(service.requestsOf("retire", a.user)).toEqual([]);
      expect(writes).toContain("earlier");
      expect(writes.lastIndexOf("earlier")).toBeLessThan(writes.indexOf("later"));
    });

    test("(4, back, its start fails) the session changes to B and, before B registered, back to its first access, whose start fails, while its first context has an open call: B takes the mail in order, and the first context closes", async () => {
      const { a, b } = BACK_FAILED;
      const { sid } = a.user;
      const { on, open, beside } = await openCall(a);
      const gate = connectionGate();
      gate.hold("register");
      const first = move(on, b, on.host, gate.connect);
      await until("B's registration held", () => gate.held("register").length === 1);
      const back = move(on, a, on.host, () =>
        Promise.reject(new errors.AuthorizationError("Authorization Violation"))
      );
      const failure = back.change.catch((error: unknown) => error);
      on.host.answerHeld(open.digest);
      expect(await settled("the change back", failure)).toBeInstanceOf(errors.AuthorizationError);
      gate.release("register");
      await settled("the change to B", first.change);
      const later = await store(b, "later", ALPHA);
      await until("the later mail", () => shown(on.host, sid).includes(later.digest));
      expect(shown(on.host, sid)).toEqual([beside, open, later].map((copy) => copy.digest));
      expect(await settled("the first context's end", on.session.ended)).toEqual({
        reason: "closed",
      });
    });

    test("(4, back, a retirement sent) the session changes back to its first access while that context's retirement is sent and not answered: the retirement goes again under its change id, the context registers only after its answer, the host gets one context_retired report, and its mail goes on", async () => {
      const { a, b } = BACK_RETIRING;
      const { sid } = a.user;
      const gate = connectionGate();
      gate.holdAnswer("retire");
      const on = await begin(a, { connect: gate.connect });
      await settled("the change to B", move(on, b).change);
      await until("the retirement's held answer", () => gate.heldAnswers("retire") === 1);
      const again = connectionGate();
      again.holdAnswer("retire");
      const registrations = service.requestsOf("register", a.user).length;
      const back = move(on, a, on.host, again.connect);
      await until("the retirement sent again", () => again.heldAnswers("retire") === 1);
      const changes = service
        .requestsOf("retire", a.user)
        .map(({ body }) => (body as { readonly change: string }).change);
      expect(changes).toEqual([changes[0], changes[0]]);
      expect(service.requestsOf("register", a.user)).toHaveLength(registrations);
      again.releaseAnswers("retire");
      await settled("the change back", back.change);
      const later = await store(a, "later", ALPHA);
      await until("the later mail", () => shown(on.host, sid).includes(later.digest));
      const retired = on.host.reports().filter((gap) => gap.kind === "context_retired");
      expect(retired).toHaveLength(1);
      gate.releaseAnswers("retire");
      expect(await settled("the earlier run's end", on.session.ended)).toEqual({
        reason: "closed",
      });
    });

    test("(4, returns twice) the session changes back to its first access twice, the second time while the first return still confirms its position: that start ends, and writes nothing once the later run has written", async () => {
      const { a, b, c } = RETURNS_TWICE;
      const on = await begin(a);
      const elsewhere = connectionGate();
      elsewhere.hold("register");
      const replaced = [move(on, b, on.host, elsewhere.connect)];
      await until("B's registration", () => elsewhere.held("register").length === 1);
      const start = connectionGate();
      start.hold("position");
      replaced.push(move(on, a, on.host, start.connect));
      await until("the first return's confirming write", () => start.held("position").length === 1);
      replaced.push(move(on, c, on.host, elsewhere.connect));
      await until("C's registration", () => elsewhere.held("register").length === 2);
      await settled("the second return", move(on, a).change);
      const copy = await store(a, "under the later run", ALPHA);
      await positionWhen(harness, a.user, "its write", (p) => p.mailbox_seq === copy.seq);
      await requestsAnswered(on.clock, periods, owed);
      const kept = await readPosition(harness, a.user);
      start.release();
      for (const { change } of replaced) {
        const end = change.catch((error: unknown) => error);
        expect(await settled("a replaced change", end)).toBeInstanceOf(Error);
      }
      await requestsAnswered(on.clock, periods, owed);
      expect(await readPosition(harness, a.user)).toEqual(kept);
    });

    test("(4, returns twice, a retirement lost) the first access's retirement gets no answer within its wait, which ends while the first of two returns to it still confirms its position: the second return sends that retirement again under its change id, once, and its mail goes on", async () => {
      const { a, b, c } = RETURNS_RETIRING;
      const own = connectionGate();
      own.holdAnswer("retire");
      const on = await begin(a, { connect: own.connect });
      await settled("the change to B", move(on, b).change);
      await until("the retirement's held answer", () => own.heldAnswers("retire") === 1);
      const start = connectionGate();
      start.hold("position");
      const first = move(on, a, on.host, start.connect);
      await until("the first return's confirming write", () => start.held("position").length === 1);
      on.clock.advance(periods.catchupAnswerWaitMs);
      expect(await settled("the first run's end", on.session.ended)).toEqual({ reason: "closed" });
      const elsewhere = connectionGate();
      elsewhere.hold("register");
      const away = move(on, c, on.host, elsewhere.connect);
      await until("C's registration", () => elsewhere.held("register").length === 1);
      await settled("the second return", move(on, a).change);
      for (const { change } of [first, away]) {
        const end = change.catch((error: unknown) => error);
        expect(await settled("a replaced change", end)).toBeInstanceOf(Error);
      }
      const changes = service
        .requestsOf("retire", a.user)
        .map(({ body }) => (body as { readonly change: string }).change);
      expect(changes).toEqual([changes[0], changes[0]]);
      const later = await store(a, "later", ALPHA);
      await until("the later mail", () => shown(on.host, a.user.sid).includes(later.digest));
    });

    test("(4, late tail loss) a tail answer that arrives on an earlier context while a middle change is unregistered opens a stream_replaced report that a third context must wait for before reading or handing over session mail", async () => {
      const { a, b, c } = LATE_LOSS;
      const { sid } = a.user;
      const aGate = connectionGate();
      const on = await begin(a, { connect: aGate.connect });
      await replaceMailboxesSettled(cluster, on.clock, periods);
      aGate.holdAnswer("tail");
      on.clock.advance(periods.heartbeatMs);
      await until("A's tail answer held", () => aGate.heldAnswers("tail") === 1);

      const holdReport = Promise.withResolvers<void>();
      let reportOpened = false;
      const reportGap = on.host.reportGap;
      on.host.reportGap = async (gap) => {
        if (gap.mailbox === "stream") {
          reportOpened = true;
          await holdReport.promise;
        }
        return reportGap(gap);
      };

      const bGate = connectionGate();
      bGate.hold("register");
      const first = move(on, b, on.host, bGate.connect);
      await until("B's registration held", () => bGate.held("register").length === 1);

      expect(aGate.releaseAnswers("tail")).toBe(1);
      await until("A's stream_replaced report opened", () => reportOpened);

      const second = move(on, c);
      await registered(c, on);
      const later = await store(c, "later", ALPHA);
      await fence(harness, sid, on.controls);
      expect(second.state.ended).toBe(false);
      expect(called(on.host, sid)).not.toContain(later.digest);
      expect(service.requestsOf("catchup", c.user)).toEqual([]);

      holdReport.resolve();
      await settled("the change to C", second.change);
      expect(
        await settled(
          "the change to B",
          first.change.catch((error: unknown) => error)
        )
      ).toBeInstanceOf(Error);
      await until("C's copy shown", () => shown(on.host, sid).includes(later.digest));
      const events = on.host.events();
      const gapRecorded = events.findIndex(
        (event) => event.item === "gap" && event.step === "recorded"
      );
      const copyCalled = events.findIndex(
        (event) => event.item === "copy" && event.key === later.digest && event.step === "called"
      );
      expect(gapRecorded).toBeGreaterThanOrEqual(0);
      expect(copyCalled).toBeGreaterThan(gapRecorded);
    });

    test("(7, ended session mailboxes) a held direct copy from one mailbox of an ended session precedes a later copy from another mailbox of the same ended session after a change of access, and progress does not pass it first", async () => {
      const { o, n } = PREDECESSOR_HELD;
      const { sid } = o.user;
      const on = await begin(o);
      const p20 = await storeCopy(cluster, harness, ENDED_X, {
        label: "ended-x",
        originSubject: agentSubject(ALPHA, ENDED_SID),
        originProject: ALPHA,
        sourceSeq: ++sources,
      });
      const chain: ChainRow[] = [
        {
          Successor: sid,
          Predecessor: ENDED_SID,
          EffectiveEnd: new Date(Date.now() + HOUR_MS).toISOString(),
          State: "gone",
        },
      ];
      await service.chains.set(sid, chain);
      on.host.holdCalls(true);
      on.clock.advance(periods.heartbeatMs);
      await until("the ended session's first copy called", () =>
        on.host.heldCalls().includes(p20.digest)
      );
      on.host.waitOn(p20.digest);
      on.host.holdCalls(false);
      on.host.answerHeld(p20.digest);
      await until("the ended session's first copy waited", () =>
        answered(on.host, sid, p20.digest).includes("wait")
      );
      await remove(p20);
      const p30 = await storeCopy(cluster, harness, ENDED_Y, {
        label: "ended-y",
        originSubject: agentSubject(ALPHA, ENDED_SID),
        originProject: ALPHA,
        sourceSeq: ++sources,
      });
      expect(p20.seq).toBeLessThan(p30.seq);
      const { calls, host } = endsWait(on);
      let progressAtFirst: number | undefined;
      const wrapped = {
        ...host,
        handle: async (copy: NativeCopy) => {
          if (copy.publicationDigest === p20.digest) {
            progressAtFirst = (await predecessorProgressOf(harness, n.user, ENDED_SID))?.progress
              .progress;
          }
          return host.handle(copy);
        },
      };
      await settled("the change", move(on, n, wrapped).change);
      await until(
        "both ended-session copies shown",
        () => shown(on.host, sid).includes(p30.digest) && shown(on.host, sid).includes(p20.digest)
      );
      expect(calls).toEqual([p20.digest, p30.digest]);
      expect(progressAtFirst ?? 0).toBeLessThan(p20.seq);
      await requestsAnswered(on.clock, periods);
      on.clock.advance(periods.heartbeatMs);
      await until("progress advanced past both", async () => {
        const kept = await predecessorProgressOf(harness, n.user, ENDED_SID);
        return kept?.progress.progress === p30.seq;
      });
    });

    test("(7, later follow) a held non-direct copy whose topic the new registration did not accept is not admitted after a later follow commits for that topic", async () => {
      const { o, n } = FOLLOWED_LATER;
      const { sid } = o.user;
      const on = await begin(o);
      const waits = await waiting(on, o, ALPHA, { originSubject: TOPIC });
      const later = await store(o, "later", BRAVO);
      await took(on, later);
      await remove(waits);
      on.host.setFollows([]);
      const gate = connectionGate();
      gate.hold("catchup");
      const { calls, host } = endsWait(on);
      const { context: next } = await settled("the change", move(on, n, host, gate.connect).change);
      await until("the new context's merged read held", () => gate.held("catchup").length > 0);
      await settled("the later follow", next.follow([FOLLOWED]));
      gate.release("catchup");
      await until("the later mail", () => shown(on.host, sid).includes(later.digest));
      expect(calls).toEqual([later.digest]);
    });
  }
);

function text(body: Uint8Array): string {
  return new TextDecoder().decode(body);
}
