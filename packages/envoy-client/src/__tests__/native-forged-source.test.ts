import { afterAll, afterEach, beforeAll, describe, expect, mock, test } from "bun:test";
import {
  agentSubject,
  dispatchIssueSubject,
  type Envelope,
  githubSubject,
  legacyAgentSubject,
  roleSubject,
} from "@legion/contracts";
import * as native from "@legion/contracts/envoy-native";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import {
  deadLettersOf,
  predecessorProgressOf,
  watchPositionTimes,
} from "../../test/native/catchup-records";
import {
  type ChainRow,
  catchupRigMissing,
  catchupService,
} from "../../test/native/catchup-service";
import {
  type NativeSessionUser,
  nativeCluster,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { connectionGate } from "../../test/native/connection-gate";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { writeGenerationKey } from "../../test/native/generation-key";
import { storeRepositoryAuthority } from "../../test/native/github-authority";
import { type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import { requestLog } from "../../test/native/request-log";
import {
  grantedRoleClaim,
  type RoleReadStandIn,
  roleReadStandIn,
} from "../../test/native/role-read-stand-in";
import { type RoleStandIn, roleStandIn } from "../../test/native/role-stand-in";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  copyStoredAt,
  envelopeBody,
  type Minter,
  PRESENCE,
  PROJECT,
  positionWhen,
  readPosition,
  requestsAnswered,
  START_MS,
  sessionUser,
  startSession,
  storeCopy,
  TOKEN,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import type { NativeCopy, NativeHost } from "../native/host";
import { randomId128 } from "../native/ids";
import type { NativeSession } from "../native/session";

// R1's source rule on the three-server cluster, with the catch-up service
// (test/native/catchup-service.ts), the role stand-in and a host that records each copy it is
// handed: before the host handles a copy of a session mailbox or of a held role's mailbox, live, in
// a catch-up answer or, from a listed predecessor's mailbox, through the service's inherited read,
// the library asks the contracts' `publisherSourceAllowed` whether the envelope's source may come
// from the copy's Envoy-Origin-Subject, and refuses a copy it refuses as it refuses an unreadable
// envelope, with the reason forged_source: a dead letter before the position, or the
// predecessor's progress, passes a session copy, the role refusal receipt for a role copy, and a
// count. The harness and the role stand-in store each copy without the writers' own source check.
// The service answers a dead letter once it is durable, so a run keeps its dead letters out by
// holding them on the session's connection (`connectionGate`). The last three rows put a mutant of
// the contracts' table in the module the library imports, so an outcome that does not follow it
// comes from a lane list of the library's own. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 src/__tests__/native-forged-source.test.ts`.

// The real exports, taken before the mutant rows put a stand-in for the table in their place.
const REAL_NATIVE = { ...native };

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-forged-source-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const LIVE = sessionUser("sess-forged-live");
const CAUGHT_UP = sessionUser("sess-forged-catchup");
const SWAP_LIVE = sessionUser("sess-forged-swap-live");
const SWAP_CAUGHT_UP = sessionUser("sess-forged-swap-catchup");
/** Another session of the project: the sender of every copy, and the session whose agent subject
 *  and role send endpoint some copies come from. It never connects. */
const PEER = sessionUser("sess-forged-peer");

/** The token of the inherited-read runs, whose scope lets the service judge a predecessor's copies
 *  inheritable: the contracts' scope predicate permits a project the token names only under a
 *  person, consented, named or public scope. */
const PREDECESSOR_TOKEN: native.TokenAnswer = { ...TOKEN, scope: "person" };
const INHERITED: NativeSessionUser = {
  sid: "sess-forged-inherited",
  ctx: native.tokenAnswerContextId(PREDECESSOR_TOKEN, "sess-forged-inherited"),
};
const SWAP_INHERITED: NativeSessionUser = {
  sid: "sess-forged-swap-inherited",
  ctx: native.tokenAnswerContextId(PREDECESSOR_TOKEN, "sess-forged-swap-inherited"),
};
const DISPATCH_FORM_INHERITED: NativeSessionUser = {
  sid: "sess-forged-dispatch-form-inherited",
  ctx: native.tokenAnswerContextId(PREDECESSOR_TOKEN, "sess-forged-dispatch-form-inherited"),
};
/** The predecessors the inherited-read runs' sessions follow: mailboxes of sessions of the same
 *  principal, which hold no user of their own. */
const PREDECESSOR = sessionUser("sess-forged-predecessor");
const SWAP_PREDECESSOR = sessionUser("sess-forged-swap-predecessor");
const DISPATCH_FORM_PREDECESSOR = sessionUser("sess-forged-dispatch-form-predecessor");

const PULL_REQUEST_OWNER = "acme";
const PULL_REQUEST_REPO = "widgets";
const PULL_REQUEST = githubSubject(PULL_REQUEST_OWNER, PULL_REQUEST_REPO, "pr.42");
const WORKFLOW_RUN = "notifications.ci.acme.widgets.workflow_run";
const ISSUE_COMMENT = dispatchIssueSubject(PROJECT, "INFRA-12", "comment.created");
/** The role service's send endpoints, `envoy.roles.v1.send.<kind>.<caller>`. */
const DISPATCH_SEND = "envoy.roles.v1.send.dispatch.caller";
const SESSION_SEND = `envoy.roles.v1.send.session.${PEER.sid}.${PEER.ctx}`;

type Mode = "live" | "catch-up";

/** One copy of the check's cases: the mailbox it is stored in, its envelope's source and topic,
 *  the Envoy-Origin-Subject it is stored with, and the payload that names a GitHub event's
 *  repository, from which catch-up decides whether a context may get the event. */
interface Case {
  readonly name: string;
  readonly mailbox: "session" | "role";
  readonly source: Envelope["source"];
  readonly origin: string;
  readonly topic: string;
  readonly payload?: string;
}

/** The check's cases for `user`'s context, which holds `role`. A refused case's topic is one the
 *  table allows for its source, and a passed dispatch or github case's one it refuses. */
function casesFor(user: NativeSessionUser, role: string): readonly Case[] {
  const own = agentSubject(PROJECT, user.sid);
  const peer = agentSubject(PROJECT, PEER.sid);
  const dispatchAgent = `notifications.dispatch.agent.${PROJECT}.${user.sid}`;
  const roleTopic = roleSubject(PROJECT, role);
  return [
    { name: "1", mailbox: "session", source: "dispatch", origin: peer, topic: dispatchAgent },
    { name: "2", mailbox: "session", source: "github", origin: roleTopic, topic: PULL_REQUEST },
    { name: "3", mailbox: "session", source: "agent", origin: peer, topic: own },
    { name: "4", mailbox: "session", source: "dispatch", origin: dispatchAgent, topic: own },
    {
      name: "5 github",
      mailbox: "session",
      source: "github",
      origin: PULL_REQUEST,
      topic: roleTopic,
      payload: JSON.stringify({ repo: `${PULL_REQUEST_OWNER}/${PULL_REQUEST_REPO}` }),
    },
    { name: "5 ci", mailbox: "session", source: "github", origin: WORKFLOW_RUN, topic: roleTopic },
    {
      name: "9",
      mailbox: "session",
      source: "dispatch",
      origin: legacyAgentSubject(PEER.sid),
      topic: ISSUE_COMMENT,
    },
    { name: "6", mailbox: "role", source: "dispatch", origin: DISPATCH_SEND, topic: roleTopic },
    { name: "7", mailbox: "role", source: "agent", origin: SESSION_SEND, topic: roleTopic },
    {
      name: "8 dispatch",
      mailbox: "role",
      source: "dispatch",
      origin: SESSION_SEND,
      topic: ISSUE_COMMENT,
    },
    {
      name: "8 github",
      mailbox: "role",
      source: "github",
      origin: SESSION_SEND,
      topic: PULL_REQUEST,
    },
  ];
}

/** The check's predecessor copies of `predecessor`'s mailbox. */
function predecessorCases(predecessor: NativeSessionUser): readonly Case[] {
  const direct = agentSubject(PROJECT, predecessor.sid);
  return [
    { name: "10", mailbox: "session", source: "dispatch", origin: direct, topic: ISSUE_COMMENT },
    { name: "11", mailbox: "session", source: "agent", origin: direct, topic: direct },
    {
      name: "12",
      mailbox: "session",
      source: "dispatch",
      origin: `notifications.dispatch.agent.${PROJECT}.${predecessor.sid}`,
      topic: direct,
    },
  ];
}

const EVERY_CASE = [
  "1",
  "2",
  "3",
  "4",
  "5 github",
  "5 ci",
  "9",
  "6",
  "7",
  "8 dispatch",
  "8 github",
] as const;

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

/** What a run came to, each copy by its case's name: the copies each mailbox handed the host, in
 *  the order of the calls; the session copies dead-lettered, and the role copies given a refusal
 *  receipt, each in stored order; and the session's count of forged_source. */
interface Outcome {
  readonly handed: { readonly session: readonly string[]; readonly role: readonly string[] };
  readonly deadLettered: readonly string[];
  readonly roleRefused: readonly string[];
  readonly forgedSource: number;
}

/** What an inherited-read run came to, each copy by its case's name: the copies handed to the
 *  host, in the order of the calls; the copies dead-lettered, in stored order; and the session's
 *  count of forged_source. */
interface InheritedOutcome {
  readonly handed: readonly string[];
  readonly deadLettered: readonly string[];
  readonly forgedSource: number;
}

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the source rule of a copy's envelope",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      sessions: [
        LIVE,
        CAUGHT_UP,
        SWAP_LIVE,
        SWAP_CAUGHT_UP,
        INHERITED,
        SWAP_INHERITED,
        DISPATCH_FORM_INHERITED,
      ],
      catchup: service,
    });
    const periods = nativePeriods();
    const sessions: NativeSession[] = [];
    const standIns: RoleStandIn[] = [];
    const readStandIns: RoleReadStandIn[] = [];
    let harness: NatsConnection;
    let roles: NatsConnection;

    async function closeRun(): Promise<void> {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
      await Promise.all(readStandIns.splice(0).map((standIn) => standIn.close()));
      await Promise.all(standIns.splice(0).map((standIn) => standIn.close()));
    }

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        await writeGenerationKey(harness);
        roles = await store("roles");
      },
      async close() {
        await closeRun().catch(() => {});
      },
    });

    afterEach(closeRun);

    /**
     * Stores each of `names`' copies for `user`'s context, which holds `role`, and has the session
     * read them in `mode`: live, each session copy republished after the context activated and each
     * role copy sent as a live role frame; or in catch-up answers, the session copies stored before
     * the session started and read through its first merged read, and the role copies read in a page
     * of the ordered role read once the claim is held. The session's dead letters are held on its
     * connection until the position is read below the first one's copy. It checks what every run
     * must hold: each dead letter and refusal receipt names forged_source and no detail, each dead
     * letter is stored before the position passes its copy, and the position is written `refused`
     * at each of them alone.
     */
    async function run(
      user: NativeSessionUser,
      role: string,
      mode: Mode,
      names: readonly string[]
    ): Promise<Outcome> {
      const picked = casesFor(user, role).filter((kase) => names.includes(kase.name));
      const sessionCases = picked.filter((kase) => kase.mailbox === "session");
      const roleCases = picked.filter((kase) => kase.mailbox === "role");
      const standIn = await roleStandIn({
        connection: roles,
        project: PROJECT,
        role,
        lease: { kind: "held", sid: user.sid, ctx: user.ctx, generation: 1n, epoch: 1n },
      });
      standIns.push(standIn);
      const reads = await roleReadStandIn({ connection: roles, standIns: [standIn] });
      readStandIns.push(reads);
      const clock = drivenClock(START_MS);
      const recorder = recording(
        hostStandIn({ directory: hostDirectory(), now: () => clock.now() })
      );
      const gate = connectionGate();
      const byDigest = new Map<string, string>();
      const sessionSeqs = new Map<number, string>();
      const roleSeqs = new Map<bigint, string>();
      const claim = JSON.stringify(
        grantedRoleClaim(standIn, user.sid, PRESENCE.clientInstanceId ?? "")
      );

      async function storeSessionCopies(): Promise<void> {
        for (const kase of sessionCases) {
          const copy = await storeCopy(cluster, harness, user, {
            label: kase.name,
            originSubject: kase.origin,
            envelope: envelopeBody(kase.topic, PEER.sid, {
              source: kase.source,
              payload_summary: kase.name,
              ...(kase.payload === undefined ? {} : { payload: kase.payload }),
            }),
          });
          byDigest.set(copy.digest, kase.name);
          sessionSeqs.set(copy.seq, kase.name);
        }
      }

      async function storeRoleCopies(): Promise<bigint[]> {
        const stored: bigint[] = [];
        for (const kase of roleCases) {
          const publicationId = randomId128();
          const { sequence } = await standIn.storeCopy({
            originSubject: kase.origin,
            sender: PEER.sid,
            publicationId,
            originProject: PROJECT,
            envelope: envelopeBody(kase.topic, PEER.sid, {
              source: kase.source,
              payload_summary: kase.name,
            }),
          });
          const id = native.msgIdPublicationId(publicationId);
          byDigest.set(native.publicationDigest(PEER.sid, id, kase.origin), kase.name);
          roleSeqs.set(sequence, kase.name);
          stored.push(sequence);
        }
        return stored;
      }

      /** Waits until each session copy was handed to the host or its dead letter sent and held, and
       *  reads the position below the first held dead letter's copy; then sends the dead letters
       *  and waits until the position passed the last session copy. */
      async function decideSessionCopies(): Promise<void> {
        const mailbox = native.sessionMailboxSubject(user.sid, user.ctx);
        await until(
          "each session copy handed or its dead letter held",
          () =>
            recorder.copies.filter((copy) => copy.mailbox.subject === mailbox).length +
              gate.held("deadletter").length >=
            sessionCases.length
        );
        const first = gate.held("deadletter")[0];
        if (first !== undefined) {
          const held = await readPosition(harness, user);
          const { mailbox_seq } = native.decodeCatchup("CatchupDeadLetterRequest", first.data);
          expect(held?.position.mailbox_seq ?? 0).toBeLessThan(mailbox_seq);
        }
        gate.release("deadletter");
        const last = Math.max(...sessionSeqs.keys());
        await positionWhen(
          harness,
          user,
          "every session copy decided",
          (p) => p.mailbox_seq >= last
        );
      }

      const watch = await watchPositionTimes(harness, user);
      try {
        if (mode === "catch-up") {
          await storeSessionCopies();
          await storeRepositoryAuthority(harness, PULL_REQUEST_OWNER, PULL_REQUEST_REPO, [PROJECT]);
          gate.hold("deadletter");
        }
        const session = await startSession({
          cluster,
          user,
          clock,
          host: recorder.host,
          periods,
          connect: gate.connect,
        });
        sessions.push(session);
        let readsBefore = 0;
        if (mode === "live") {
          await positionWhen(harness, user, "the context activated", (p) => p.mailbox_seq > 0);
          await requestsAnswered(clock, periods);
          readsBefore = service.requestsOf("catchup", user).length;
          session.holdRole(role, claim);
          // The hold's read ends on its one answer before any role copy is stored, so each comes
          // live alone.
          await until("the hold's read served", () => reads.pages[0]);
          gate.hold("deadletter");
          await storeSessionCopies();
          for (const sequence of await storeRoleCopies()) await standIn.sendFrame(sequence);
          await decideSessionCopies();
        } else {
          await decideSessionCopies();
          const stored = await storeRoleCopies();
          session.holdRole(role, claim);
          await standIn.sendFrame(stored.at(-1) as bigint);
        }
        await until(
          "a receipt of every role copy",
          () => session.counters().receipts.completed === roleCases.length
        );

        if (mode === "live") {
          expect(service.requestsOf("catchup", user)).toHaveLength(readsBefore);
          expect(
            reads.pages
              .filter((page) => page.sid === user.sid)
              .map((page) => [page.request.position, page.frames])
          ).toEqual([[0n, []]]);
          expect(reads.requests.filter((request) => request.sid === user.sid)).toHaveLength(1);
        } else {
          expect(reads.pages.flatMap((page) => [...page.frames])).toEqual([...roleSeqs.keys()]);
        }

        // The service stores the dead letters it is sent together in the order it gets to each.
        const deadLetters = (await deadLettersOf(harness, user)).sort(
          (a, b) => a.record.mailbox_seq - b.record.mailbox_seq
        );
        const mailboxStreamId = await cluster.mailboxStreamId();
        const storedAts = await Promise.all(
          deadLetters.map(({ record }) => copyStoredAt(harness, record.mailbox_seq))
        );
        expect(service.requestsOf("deadletter", user).map((record) => record.body)).toEqual(
          deadLetters.map(({ record }, index) => ({
            request_id: expect.any(String),
            mailbox_seq: record.mailbox_seq,
            mailbox_stream_id: mailboxStreamId,
            stored_at: storedAts[index],
            reason: "forged_source",
          }))
        );
        for (const { record, storedAt } of deadLetters) {
          expect(record).toMatchObject({ origin_project: PROJECT, reason: "forged_source" });
          expect(record.detail).toBeUndefined();
          expect(watch.at(storedAt)?.mailbox_seq ?? 0).toBeLessThan(record.mailbox_seq);
        }
        expect(
          watch.writes
            .filter((write) => write.position.outcome === "refused")
            .map((write) => write.position.mailbox_seq)
        ).toEqual(deadLetters.map(({ record }) => record.mailbox_seq));
        const refusals = standIn.receipts.filter(
          (receipt) => receipt.request?.refusal !== undefined
        );
        for (const receipt of refusals) {
          expect(receipt.request?.refusal).toEqual({ reason: "forged_source" });
        }
        expect(standIn.deadLetters.map(({ record }) => record.reason)).toEqual(
          refusals.map(() => ({ kind: "forged_source" }))
        );
        expect(session.counters()).toMatchObject({
          envelopeRefused: 0,
          refused: {
            other_session: 0,
            project_mismatch: 0,
            unsupported_version_or_kind: 0,
            malformed: 0,
            role_mailbox: 0,
          },
        });

        const handed = { session: [] as string[], role: [] as string[] };
        for (const copy of recorder.copies) {
          const name = byDigest.get(copy.publicationDigest) ?? copy.publicationDigest;
          (copy.mailbox.subject === standIn.mailbox ? handed.role : handed.session).push(name);
        }
        return {
          handed,
          deadLettered: deadLetters.map(
            ({ record }) => sessionSeqs.get(record.mailbox_seq) ?? `${record.mailbox_seq}`
          ),
          roleRefused: refusals.map(
            (receipt) =>
              roleSeqs.get(receipt.request?.receipt_seq ?? 0n) ?? `${receipt.request?.receipt_seq}`
          ),
          forgedSource: session.counters().forgedSource,
        };
      } finally {
        watch.stop();
      }
    }

    /** Moves `clock` to the next heartbeat and no further. */
    function heartbeat(clock: DrivenClock): void {
      const due = clock.pending().find((timer) => timer.ms === periods.heartbeatMs);
      if (due === undefined) throw new Error("no heartbeat is armed");
      clock.advance(due.dueAt - clock.now());
    }

    /**
     * Stores each of `names`' copies in `predecessor`'s session mailbox once `user`'s context
     * activated, names `predecessor` gone in the session's chain, so each is the successor's to
     * inherit, and has the session read them through the service's inherited read at its next
     * heartbeat. The session's first dead letter is held on its connection, and the next
     * heartbeat's progress report is read below its copy; then it goes, and once each copy the read
     * sent was handed to the host or dead-lettered, the progress passes the last of them. It checks
     * what every such run must hold: each dead letter names the predecessor's mailbox,
     * forged_source and no detail.
     */
    async function inheritedRun(
      user: NativeSessionUser,
      predecessor: NativeSessionUser,
      names: readonly string[]
    ): Promise<InheritedOutcome> {
      const picked = predecessorCases(predecessor).filter((kase) => names.includes(kase.name));
      const clock = drivenClock(START_MS);
      const recorder = recording(
        hostStandIn({ directory: hostDirectory(), now: () => clock.now() })
      );
      const gate = connectionGate();
      const log = await requestLog(cluster, harness, user);
      try {
        const session = await startSession({
          cluster,
          user,
          clock,
          host: recorder.host,
          periods,
          token: PREDECESSOR_TOKEN,
          connect: gate.connect,
        });
        sessions.push(session);
        // The service judges predecessor mail only for a registered context.
        await positionWhen(harness, user, "the context activated", (p) => p.read_seq > 0);
        await requestsAnswered(clock, periods);

        const byDigest = new Map<string, string>();
        const bySeq = new Map<number, string>();
        for (const kase of picked) {
          const copy = await storeCopy(cluster, harness, predecessor, {
            label: kase.name,
            originSubject: kase.origin,
            envelope: envelopeBody(kase.topic, PEER.sid, {
              source: kase.source,
              payload_summary: kase.name,
            }),
          });
          byDigest.set(copy.digest, kase.name);
          bySeq.set(copy.seq, kase.name);
        }
        gate.hold("deadletter");
        const chain: ChainRow[] = [
          {
            Successor: user.sid,
            Predecessor: predecessor.sid,
            EffectiveEnd: new Date(Date.now() + 60 * 60 * 1000).toISOString(),
            State: "gone",
          },
        ];
        await service.chains.set(user.sid, chain);
        heartbeat(clock);
        const { last } = await until("the inherited read answered", () => {
          for (const request of service.requestsOf("inherited", user)) {
            if (request.answer === undefined) continue;
            const answer = native.decodeCatchup("CatchupInheritedAnswer", request.answer);
            if (!("result" in answer)) continue;
            const covered = answer.result.covered.find(
              ({ session }) => session === predecessor.sid
            );
            return { last: Number(covered?.last_seq ?? 0n) };
          }
          return undefined;
        });
        const sent = [...bySeq.keys()].filter((seq) => seq <= last);
        // The read's copies go to the host one at a time, so a held dead letter holds every copy
        // after it.
        await until(
          "a dead letter held, or each copy the inherited read sent handed",
          () => gate.held("deadletter").length > 0 || recorder.copies.length >= sent.length
        );
        const held = gate
          .held("deadletter")
          .map(
            (request) => native.decodeCatchup("CatchupDeadLetterRequest", request.data).mailbox_seq
          );

        // The held dead letters wait for their answers far longer than a heartbeat.
        const logged = log.requests.length;
        const tails = service.requestsOf("tail", user).length;
        await until(
          "every write on the clock answered",
          () => !clock.pending().some((timer) => timer.ms === periods.requestTimeoutMs)
        );
        heartbeat(clock);
        await until(
          "the next tail check answered",
          () =>
            log.requests.slice(logged).some(({ verb }) => verb === "tail") &&
            service
              .requestsOf("tail", user)
              .slice(tails)
              .some((request) => request.answer !== undefined)
        );
        const reported = log.requests
          .slice(logged)
          .flatMap(({ verb, data }) =>
            verb === "tail" ? (native.decodeCatchup("CatchupTailRequest", data).progress ?? []) : []
          )
          .filter(({ session }) => session === predecessor.sid);
        for (const { last_seq } of reported) {
          expect(Number(last_seq)).toBeLessThan(Math.min(...held));
        }
        expect(gate.release("deadletter")).toBe(held.length);
        await until(
          "each copy the inherited read sent handed or dead-lettered",
          async () =>
            recorder.copies.length + (await deadLettersOf(harness, user)).length >= sent.length
        );
        await requestsAnswered(clock, periods);
        heartbeat(clock);
        await until(
          "the progress passes the last copy the inherited read sent",
          async () =>
            (await predecessorProgressOf(harness, user, predecessor.sid))?.progress.progress ===
            last
        );

        const deadLetters = (await deadLettersOf(harness, user)).sort(
          (a, b) => a.record.mailbox_seq - b.record.mailbox_seq
        );
        for (const { record } of deadLetters) {
          expect(record).toMatchObject({
            recipient_session_id: user.sid,
            recipient_context_id: user.ctx,
            mailbox_subject: native.sessionMailboxSubject(predecessor.sid, predecessor.ctx),
            reason: "forged_source",
          });
          expect(record.detail).toBeUndefined();
        }
        return {
          handed: recorder.copies.map(
            (copy) => byDigest.get(copy.publicationDigest) ?? copy.publicationDigest
          ),
          deadLettered: deadLetters.map(
            ({ record }) => bySeq.get(record.mailbox_seq) ?? `${record.mailbox_seq}`
          ),
          forgedSource: session.counters().forgedSource,
        };
      } finally {
        log.stop();
      }
    }

    for (const [user, mode] of [
      [LIVE, "live"],
      [CAUGHT_UP, "catch-up"],
    ] as const) {
      test(`(1) to (9), each copy read ${mode === "live" ? "live" : "in a catch-up answer"}: (1), (2) and (9) reach no host and are dead-lettered forged_source before the position passes them, both copies of (8) reach no host and get the role refusal receipt forged_source, five are counted, and (3), (4), both copies of (5), (6) and (7) reach the host once each`, async () => {
        const outcome = await run(user, `forged-${mode}`, mode, EVERY_CASE);
        expect(outcome).toEqual({
          handed: { session: ["3", "4", "5 github", "5 ci"], role: ["6", "7"] },
          deadLettered: ["1", "2", "9"],
          roleRefused: ["8 dispatch", "8 github"],
          forgedSource: 5,
        });
      });
    }

    test("(10) and (11), read through the catch-up service's inherited read from a listed predecessor's mailbox: (10) reaches no host and is dead-lettered forged_source before the progress passes it, and (11) reaches the host once", async () => {
      const outcome = await inheritedRun(INHERITED, PREDECESSOR, ["10", "11"]);
      expect(outcome).toEqual({ handed: ["11"], deadLettered: ["10"], forgedSource: 1 });
    });

    // The catch-up service this branch runs sends a predecessor's direct mail alone through its
    // inherited read, never a copy on Dispatch's session form, so (12) never reaches the library.
    test.todo("(12) waits for a #9133 head whose inherited read sends a predecessor's copies on Dispatch's session form: read through the inherited read beside (10) and (11), (12) reaches the host once", async () => {
      const outcome = await inheritedRun(DISPATCH_FORM_INHERITED, DISPATCH_FORM_PREDECESSOR, [
        "10",
        "11",
        "12",
      ]);
      expect(outcome).toEqual({ handed: ["11", "12"], deadLettered: ["10"], forgedSource: 1 });
    });

    describe("under a mutant of the contracts' table that answers the reverse of each row", () => {
      // Bun keeps a module mock for the rest of the process, so the mutant goes in only while these
      // rows run, and the real exports go back after them.
      beforeAll(() => {
        mock.module("@legion/contracts/envoy-native", () => ({
          ...REAL_NATIVE,
          publisherSourceAllowed: (source: string, originSubject: string) =>
            !REAL_NATIVE.publisherSourceAllowed(source, originSubject),
        }));
      });
      afterAll(() => {
        mock.module("@legion/contracts/envoy-native", () => REAL_NATIVE);
      });

      for (const [user, mode] of [
        [SWAP_LIVE, "live"],
        [SWAP_CAUGHT_UP, "catch-up"],
      ] as const) {
        test(`each copy read ${mode === "live" ? "live" : "in a catch-up answer"}: (1) and the github copy of (8) reach the host once, (3) is dead-lettered and (7) gets the role refusal receipt, each forged_source`, async () => {
          const outcome = await run(user, `forged-swap-${mode}`, mode, ["1", "3", "7", "8 github"]);
          expect(outcome).toEqual({
            handed: { session: ["1"], role: ["8 github"] },
            deadLettered: ["3"],
            roleRefused: ["7"],
            forgedSource: 2,
          });
        });
      }

      test("through the inherited read: (10) reaches the host once and (11) is dead-lettered forged_source", async () => {
        const outcome = await inheritedRun(SWAP_INHERITED, SWAP_PREDECESSOR, ["10", "11"]);
        expect(outcome).toEqual({ handed: ["10"], deadLettered: ["11"], forgedSource: 1 });
      });
    });
  }
);
