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
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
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
// longer has it. The role mailboxes' part, and two changes in a row, are in
// native-roles-retention.test.ts. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-access-change.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-access-change-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const HOUR_MS = 60 * 60 * 1000;
const periods = nativePeriods({ presenceMs: 24 * HOUR_MS });
/** The longest a write, a dead letter or a receipt may hold a change up. */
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
      host: Parameters<typeof sessionOptions>[0]["host"] = on.host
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
  }
);

function text(body: Uint8Array): string {
  return new TextDecoder().decode(body);
}
