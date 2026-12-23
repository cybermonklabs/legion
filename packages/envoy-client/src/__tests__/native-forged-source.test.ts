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
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { NatsConnection } from "@nats-io/nats-core";
import { type CatchupStandIn, catchupStandIn } from "../../test/native/catchup-stand-in";
import {
  type NativeSessionUser,
  nativeCluster,
  nativeClusterEnabled,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { drivenClock } from "../../test/native/driven-clock";
import { type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import {
  grantedRoleClaim,
  type RoleReadStandIn,
  roleReadStandIn,
} from "../../test/native/role-read-stand-in";
import { type RoleStandIn, roleStandIn } from "../../test/native/role-stand-in";
import {
  clusterHooks,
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
  watchPosition,
} from "../../test/native/session-harness";
import { nativePeriods } from "../native/clock";
import type { NativeCopy, NativeHost } from "../native/host";
import { randomId128 } from "../native/ids";
import type { NativeSession } from "../native/session";

// R1's source rule on the three-server cluster, with the catch-up stand-in, the role stand-in and
// a host that records each copy it is handed: before the host handles a copy of a session mailbox
// or of a held role's mailbox, live or in a catch-up answer, the library asks the contracts'
// `publisherSourceAllowed` whether the envelope's source may come from the copy's
// Envoy-Origin-Subject, and refuses a copy it refuses as it refuses an unreadable envelope, with
// the reason forged_source: a dead letter before the position passes a session copy, the role
// refusal receipt for a role copy, and a count. The harness and the role stand-in store each copy
// without the writers' own source check. The last two rows put a mutant of the contracts' table
// in the module the library imports, so an outcome that does not follow it comes from a lane list
// of the library's own. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server bun test --timeout 45000 src/__tests__/native-forged-source.test.ts`.

// The real exports, taken before the mutant rows put a stand-in for the table in their place.
const REAL_NATIVE = { ...native };

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-forged-source-host");

const LIVE = sessionUser("sess-forged-live");
const CAUGHT_UP = sessionUser("sess-forged-catchup");
const SWAP_LIVE = sessionUser("sess-forged-swap-live");
const SWAP_CAUGHT_UP = sessionUser("sess-forged-swap-catchup");
/** Another session of the project: the sender of every copy, and the session whose agent subject
 *  and role send endpoint some copies come from. It never connects. */
const PEER = sessionUser("sess-forged-peer");

const PULL_REQUEST = githubSubject("acme", "widgets", "pr.42");
const WORKFLOW_RUN = "notifications.ci.acme.widgets.workflow_run";
const ISSUE_COMMENT = dispatchIssueSubject(PROJECT, "INFRA-12", "comment.created");
/** The role service's send endpoints, `envoy.roles.v1.send.<kind>.<caller>`. */
const DISPATCH_SEND = "envoy.roles.v1.send.dispatch.caller";
const SESSION_SEND = `envoy.roles.v1.send.session.${PEER.sid}.${PEER.ctx}`;

type Mode = "live" | "catch-up";

/** One copy of the check's cases: the mailbox it is stored in, its envelope's source and topic,
 *  and the Envoy-Origin-Subject it is stored with. */
interface Case {
  readonly name: string;
  readonly mailbox: "session" | "role";
  readonly source: Envelope["source"];
  readonly origin: string;
  readonly topic: string;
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
      withheldCopies: (session, ctx, count) => host.withheldCopies(session, ctx, count),
      refusedCopies: (session, ctx, marker) => host.refusedCopies(session, ctx, marker),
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

describe.skipIf(!nativeClusterEnabled)("the source rule of a copy's envelope", () => {
  const cluster = nativeCluster(clusterDirectory, {
    sessions: [LIVE, CAUGHT_UP, SWAP_LIVE, SWAP_CAUGHT_UP],
  });
  const periods = nativePeriods();
  const sessions: NativeSession[] = [];
  const standIns: RoleStandIn[] = [];
  const readStandIns: RoleReadStandIn[] = [];
  let harness: NatsConnection;
  let catchup: CatchupStandIn;
  let roles: NatsConnection;

  async function closeRun(): Promise<void> {
    catchup?.release();
    await Promise.all(sessions.splice(0).map((session) => session.close()));
    await Promise.all(readStandIns.splice(0).map((standIn) => standIn.close()));
    await Promise.all(standIns.splice(0).map((standIn) => standIn.close()));
  }

  clusterHooks(cluster, {
    async ready(store) {
      harness = await store("harness");
      catchup = await catchupStandIn({ connection: await store("catchup") });
      roles = await store("roles");
    },
    async close() {
      await closeRun().catch(() => {});
      await catchup?.close().catch(() => {});
    },
  });

  afterEach(closeRun);

  /**
   * Stores each of `names`' copies for `user`'s context, which holds `role`, and has the session
   * read them in `mode`: live, each session copy republished after the context activated and each
   * role copy sent as a live role frame; or in catch-up answers, the session copies stored before
   * the session started and read through its first merged read, and the role copies read in a page
   * of the ordered role read once the claim is held. The first dead letter's answer is held until
   * the position is read below its copy. It checks what every run must hold: each dead letter and
   * refusal receipt names forged_source and no detail, each dead letter is stored before the
   * position passes its copy, and the position is written `refused` at each of them alone.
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
    const recorder = recording(hostStandIn({ directory: hostDirectory(), now: () => clock.now() }));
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

    /** Waits until each session copy was handed to the host or kept as a dead letter, the first
     *  dead letter's answer held, and reads the position below that dead letter's copy; then lets
     *  its answer go and waits until the position passed the last session copy. A dead letter is
     *  kept just before its answer is held, so the release finds it held. */
    async function decideSessionCopies(): Promise<void> {
      const mailbox = native.sessionMailboxSubject(user.sid, user.ctx);
      await until(
        "each session copy handed or kept as a dead letter",
        () =>
          recorder.copies.filter((copy) => copy.mailbox.subject === mailbox).length +
            catchup.deadLettersOf(user).length >=
          sessionCases.length
      );
      const first = catchup.deadLettersOf(user)[0];
      if (first !== undefined) {
        const held = await readPosition(harness, user);
        expect(held?.position.mailbox_seq ?? 0).toBeLessThan(first.record.mailbox_seq);
      }
      catchup.release("deadletter");
      const last = Math.max(...sessionSeqs.keys());
      await positionWhen(harness, user, "every session copy decided", (p) => p.mailbox_seq >= last);
    }

    const watch = await watchPosition(harness, user);
    try {
      if (mode === "catch-up") {
        await storeSessionCopies();
        catchup.hold("deadletter");
      }
      const session = await startSession({ cluster, user, clock, host: recorder.host, periods });
      sessions.push(session);
      let readsBefore = 0;
      if (mode === "live") {
        await positionWhen(harness, user, "the context activated", (p) => p.mailbox_seq > 0);
        await requestsAnswered(clock, periods);
        readsBefore = catchup.requestsOf("catchup", user).length;
        session.holdRole(role, claim);
        catchup.hold("deadletter");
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
        expect(catchup.requestsOf("catchup", user)).toHaveLength(readsBefore);
        expect(reads.requests.filter((request) => request.sid === user.sid)).toEqual([]);
      } else {
        expect(reads.pages.flatMap((page) => [...page.frames])).toEqual([...roleSeqs.keys()]);
      }

      const deadLetters = catchup.deadLettersOf(user);
      expect(catchup.requestsOf("deadletter", user).map((record) => record.request)).toEqual(
        deadLetters.map(({ record }) => ({
          request_id: expect.any(String),
          mailbox_seq: record.mailbox_seq,
          reason: "forged_source",
        }))
      );
      for (const { record, positionBeforeStore } of deadLetters) {
        expect(record).toMatchObject({ origin_project: PROJECT, reason: "forged_source" });
        expect(record.detail).toBeUndefined();
        expect(positionBeforeStore?.mailbox_seq ?? 0).toBeLessThan(record.mailbox_seq);
      }
      expect(
        watch.writes.filter((write) => write.outcome === "refused").map((w) => w.mailbox_seq)
      ).toEqual(deadLetters.map(({ record }) => record.mailbox_seq));
      const refusals = standIn.receipts.filter((receipt) => receipt.request?.refusal !== undefined);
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
  });
});
