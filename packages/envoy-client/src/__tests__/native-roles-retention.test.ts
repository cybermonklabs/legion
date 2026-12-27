import { afterEach, describe, expect, test } from "bun:test";
import {
  agentSubject,
  type RoleClaimAnswer,
  type RoleClaimGrant,
  roleSubject,
} from "@legion/contracts";
import {
  ENVOY_MAILBOXES_STREAM,
  ENVOY_POSITIONS_BUCKET,
  encodeRoleCatchupAnswer,
  type FrameGap,
  gapDigest,
  gapRangeDigest,
  JSON_SEQUENCE_MAX,
  msgIdPublicationId,
  publicationDigest,
  ROLE_SERVICE_FRAME_MAX_BYTES,
  type RoleCatchupRequest,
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
import { type ConnectionOptions, errors, type Msg, type NatsConnection } from "@nats-io/nats-core";
import { connect as natsConnect } from "@nats-io/transport-node";
import roleClaimVectors from "../../../contracts/fixtures/role-claim.json";
import { catchupRigMissing, catchupService } from "../../test/native/catchup-service";
import {
  type NativeSessionUser,
  nativeCluster,
  STREAM_ID_METADATA_KEY,
  storeFanoutMarker,
  useNativeClusterDirectory,
} from "../../test/native/cluster";
import { type ConnectionGate, connectionGate } from "../../test/native/connection-gate";
import { type DrivenClock, drivenClock } from "../../test/native/driven-clock";
import { mintingStart, writeGenerationKey } from "../../test/native/generation-key";
import { type HostStandIn, hostStandIn } from "../../test/native/host-stand-in";
import { refuseTails } from "../../test/native/refused-tails";
import {
  catchupFrame,
  grantedRoleClaim,
  pageFrameBytes,
  type RoleReadPage,
  type RoleReadStandIn,
  type RoleReadStandInOptions,
  roleReadStandIn,
} from "../../test/native/role-read-stand-in";
import {
  type RoleCopy,
  type RoleStandIn,
  roleStandIn,
  type StoredRoleItem,
} from "../../test/native/role-stand-in";
import { takesServiceRows } from "../../test/native/row-kinds";
import {
  clusterHooks,
  copyEnvelope,
  type Minter,
  PRESENCE,
  PROJECT,
  positionWhen,
  readPosition,
  replaceMailboxesSettled,
  requestsAnswered,
  requestsWaiting,
  SOURCE_STREAM,
  START_MS,
  sessionOptions,
  sessionUser,
  storeCopy,
  TOKEN,
} from "../../test/native/session-harness";
import { rowDrivesRetries } from "../../test/native/unavailable-retries";
import { type StallProxy, startStallProxy } from "../../test/stall-proxy";
import { NATIVE_TIMER_MAX_MS, type NativePeriods, nativePeriods } from "../native/clock";
import type { LiveBufferBound, RolePageBound } from "../native/frame-acceptance";
import type {
  HandleOutcome,
  NativeCopy,
  NativeGapReport,
  NativeHost,
  RoleGapKind,
} from "../native/host";
import { randomId128 } from "../native/ids";
import type { NativePresenceMetadata } from "../native/presence";
import {
  type ClaimedRole,
  type RoleDropReason,
  type RoleEpochPair,
  samePair,
} from "../native/roles";
import { changeNativeScope } from "../native/scope";
import { type NativeSession, startNativeSession } from "../native/session";
import { endNativeSession } from "../native/session-end";

// The role-retention families use real NATS for the declared ordered read, its catch-up frames,
// lease reads and receipts, on role-service stand-ins; each session's own registration and tail
// checks go to the catch-up service (test/native/catchup-service.ts). The durable host records keep
// handled copies apart from gap identities. Labels such as 10 and 30 name stored copies, not
// literal stream sequences. Run it alone:
// `LEGION_NATS_SERVER_BIN=/usr/local/bin/nats-server LEGION_CATCHUP_RIG_BIN=<catchuprig> bun test --timeout 45000 --preload @legion/test-fixtures/row-deadline src/__tests__/native-roles-retention.test.ts`.

const clusterDirectory = useNativeClusterDirectory();
const hostDirectory = temporaryDirectories("native-roles-host");
const catchupGate = hostGate({ reason: takesServiceRows ? catchupRigMissing() : "" });

const ONE = sessionUser("sess-roles-one");
const TWO = {
  expired: sessionUser("sess-roles-two-expired"),
  lost: sessionUser("sess-roles-two-lost"),
  retention: sessionUser("sess-roles-two-retention"),
} as const satisfies Record<RoleGapKind, NativeSessionUser>;
const THREE = sessionUser("sess-roles-three");
const THREE_AT_FORTY = sessionUser("sess-roles-three-at-forty");
const FOUR = sessionUser("sess-roles-four");
const FIVE = sessionUser("sess-roles-five");
const FIRST_HOLDER = sessionUser("sess-roles-first-holder");
/** The session that takes case 5's role from FIVE; it never connects. */
const FIVE_OTHER = sessionUser("sess-roles-five-other");
/** The sessions of case 5's runs whose pair a new claim changes: the old message's receipt waits
 *  out its retry, or is on its way to the service, or the old message is still with the host. */
const FIVE_CLAIMED = {
  retry: sessionUser("sess-roles-five-claimed-retry"),
  late: sessionUser("sess-roles-five-claimed-late"),
  host: sessionUser("sess-roles-five-claimed-host"),
  unopened: sessionUser("sess-roles-five-claimed-unopened"),
} as const;
/** The sessions of a role message the agent never opened: one that keeps the role, one that loses it
 *  to the next holder, and one that holds it again at a newer pair. */
const UNOPENED = {
  kept: sessionUser("sess-roles-unopened-kept"),
  lost: sessionUser("sess-roles-unopened-lost"),
  next: sessionUser("sess-roles-unopened-next"),
  again: sessionUser("sess-roles-unopened-again"),
} as const;
/** The sessions whose last handled mail is a role's, one with session mail before it. */
const ROLE_LAST = {
  "role mail alone": sessionUser("sess-roles-last-alone"),
  "session mail and then role mail": sessionUser("sess-roles-last-both"),
} as const;
const SIX = {
  frame: sessionUser("sess-roles-six-frame"),
  read: sessionUser("sess-roles-six-read"),
} as const;
const SEVEN = sessionUser("sess-roles-seven");
const EIGHT = sessionUser("sess-roles-eight");
const EIGHT_RECONNECT = sessionUser("sess-roles-eight-reconnect");
const EIGHT_READ = sessionUser("sess-roles-eight-read");
const NINE = sessionUser("sess-roles-nine");
const NINE_ABOVE = sessionUser("sess-roles-nine-above");
const CLAIMS = sessionUser("sess-roles-claims");
/** The sessions of case 10's runs: a backlog of three pages read beside live frames, pages within
 *  the byte bound, a page of gap markers alone, the first run's backlog read by the hold's owed
 *  read, live frames past the reserve of a small page, frames the full buffer discards while no
 *  stream identity is held, and the start's refusal of a buffer too small. */
const TEN = {
  pages: sessionUser("sess-roles-ten-pages"),
  bytes: sessionUser("sess-roles-ten-bytes"),
  markers: sessionUser("sess-roles-ten-markers"),
  owed: sessionUser("sess-roles-ten-owed"),
  reserve: sessionUser("sess-roles-ten-reserve"),
  empty: sessionUser("sess-roles-ten-empty"),
  identity: sessionUser("sess-roles-ten-identity"),
  start: sessionUser("sess-roles-ten-start"),
} as const;
/** The session of case 11, whose role read follows a full live buffer. */
const ELEVEN = sessionUser("sess-roles-eleven");
/** The sessions of case 12's runs: a first hold, then holds again at the same pair, and a hold at
 *  a newer pair of a mailbox held at an older one. */
const TWELVE = {
  first: sessionUser("sess-roles-twelve-first"),
  newer: sessionUser("sess-roles-twelve-newer"),
} as const;
/** The session a role gap is told to again after a restart. */
const RETOLD = sessionUser("sess-roles-gap-retold");
/** The project cases 12 and 13 name beside PROJECT. */
const OTHER_PROJECT = "OPS";
/** The token of a change of scope's new context, which sees both projects. */
const THIRTEEN_TOKEN: TokenAnswer = { ...TOKEN, projects: [PROJECT, OTHER_PROJECT] };
/** The context `old`'s change of scope moves its session to. */
function scopedFrom(old: NativeSessionUser): NativeSessionUser {
  return { sid: old.sid, ctx: tokenAnswerContextId(THIRTEEN_TOKEN, old.sid) };
}
/** The session of case 13, and the context its change of scope moves it to. */
const THIRTEEN_OLD = sessionUser("sess-roles-thirteen");
const THIRTEEN_NEW = scopedFrom(THIRTEEN_OLD);
/** The session of case 13's change of scope whose new context cannot dial, and that context. */
const THIRTEEN_FAILED_OLD = sessionUser("sess-roles-thirteen-failed");
const THIRTEEN_FAILED_NEW = scopedFrom(THIRTEEN_FAILED_OLD);
/** The token of a second change of scope's new context, which sees one project more. */
const WIDEST_TOKEN: TokenAnswer = { ...THIRTEEN_TOKEN, projects: [PROJECT, OTHER_PROJECT, "QA"] };
/** The contexts of the session of row `row`, which gains a project at each change of access. */
interface Access {
  readonly o: NativeSessionUser;
  readonly n: NativeSessionUser;
  readonly m: NativeSessionUser;
}
const ACCESSES: Access[] = [];
function access(row: string): Access {
  const o = sessionUser(`sess-roles-access-${row}`);
  const m = { sid: o.sid, ctx: tokenAnswerContextId(WIDEST_TOKEN, o.sid) };
  const contexts = { o, n: scopedFrom(o), m };
  ACCESSES.push(contexts);
  return contexts;
}
const ACCESS = {
  waitsHeld: access("waits-held"),
  waitsLeft: access("waits-left"),
  applied: access("receipt-applied"),
  repeated: access("receipt-repeated"),
  never: access("receipt-never"),
  lateBefore: access("receipt-late-before"),
  lateAfter: access("receipt-late-after"),
  twice: access("twice-registered"),
  twiceUnregistered: access("twice-unregistered"),
  back: access("back"),
  backFailed: access("back-failed"),
  backRetiring: access("back-retiring"),
  backOwedBefore: access("back-owed-before"),
  backOwedAfter: access("back-owed-after"),
  backThenOn: access("back-then-on"),
  claimsInside: access("claims-inside"),
  claimsAfter: access("claims-after"),
  claimsNever: access("claims-never"),
  claimsFail: access("claims-fail"),
  backUnwritten: access("back-unwritten"),
  ownLoss: access("own-loss"),
  receiptRefused: access("receipt-refused"),
  withHost: access("with-host"),
  liveFrames: access("live-frames"),
  newerApplied: access("newer-applied"),
  newerUnopened: access("newer-unopened"),
  newerRetry: access("newer-retry"),
  newerElsewhere: access("newer-elsewhere"),
  newerSent: access("newer-sent"),
} as const;
/** A mailbox no session reads, whose copies only move the stream's sequence. */
const FILLER = sessionUser("sess-roles-filler");
const LANE = {
  reconnect: sessionUser("sess-roles-lane-reconnect"),
  identity: sessionUser("sess-roles-lane-identity"),
  back: sessionUser("sess-roles-lane-back"),
  expired: sessionUser("sess-roles-lane-expired"),
  lost: sessionUser("sess-roles-lane-lost"),
  late: sessionUser("sess-roles-lane-late"),
  hold: sessionUser("sess-roles-lane-hold"),
  backBacklog: sessionUser("sess-roles-lane-back-backlog"),
} as const;
const UNAVAILABLE = {
  short: sessionUser("sess-roles-unavailable-short"),
  progress: sessionUser("sess-roles-unavailable-progress"),
  long: sessionUser("sess-roles-unavailable-long"),
  stale: sessionUser("sess-roles-unavailable-stale"),
  broken: sessionUser("sess-roles-unavailable-broken"),
} as const;
const UNAVAILABLE_STAGED = sessionUser("sess-roles-unavailable-staged");

/** The epoch pair every case's lease starts at. */
const PAIR: RoleEpochPair = { holder_generation: 1n, holder_epoch: 1n };
/** The pair of the holder that a role's first lease took over: a lease's count starts at 0. */
const FIRST_LEASE: RoleEpochPair = { holder_generation: 1n, holder_epoch: 0n };
/** The `Retry-After` the stand-in answers a retried receipt with. */
const RETRY_MS = 2_000;

/** A claim answer of the contracts' shared vectors, and what its readers read: nothing where they
 *  refuse the body. */
interface ClaimVector {
  readonly name: string;
  readonly json: string;
  readonly decoded?: RoleClaimAnswer;
  readonly splice?: { readonly at: string; readonly bytes: readonly number[] };
}
/** The body of `vector`, its spliced bytes written over the text they stand for. */
function claimBody({ json, splice }: ClaimVector): string | Uint8Array {
  if (splice === undefined) return json;
  const encoder = new TextEncoder();
  const [before = "", after = ""] = json.split(splice.at);
  return Uint8Array.from([...encoder.encode(before), ...splice.bytes, ...encoder.encode(after)]);
}
const CLAIM_ANSWERS = roleClaimVectors.answers as readonly ClaimVector[];
/** The shared vectors' grants, each with what it grants. */
const GRANTS = CLAIM_ANSWERS.flatMap(({ name, json, decoded }) =>
  decoded?.outcome === "granted" ? [{ name, json, grant: decoded }] : []
);
/** The answers of the shared vectors that readers read and that grant nothing. */
const NO_GRANTS = CLAIM_ANSWERS.filter(
  ({ decoded }) => decoded !== undefined && decoded.outcome !== "granted"
);
/** The session that holds every grant of the shared vectors. */
const FOURTEEN = sessionUser("ses_infra_holder");
/** A session that no grant of the shared vectors names. */
const FOURTEEN_OTHER = sessionUser("sess-roles-fourteen-other");
/** The shared vectors' grant at PAIR, of PROJECT's mailbox alone to a holder with no client
 *  instance. */
const ONE_PROJECT = "a grant of a lease that names one project";
function oneProjectGrant(): { readonly json: string; readonly grant: RoleClaimGrant } {
  const found = GRANTS.find(({ name }) => name === ONE_PROJECT);
  if (found === undefined) throw new Error(`the shared vectors hold no answer ${ONE_PROJECT}`);
  return found;
}
/** The client instances that the shared vectors' grants name, "" for none. */
const GRANT_INSTANCES = [
  ...new Set(GRANTS.map(({ grant }) => grant.holder.client_instance_id)),
] as const;
function pairOf(grant: RoleClaimGrant): RoleEpochPair {
  return {
    holder_generation: BigInt(grant.holder_generation),
    holder_epoch: BigInt(grant.holder_epoch),
  };
}
/** The body of the grant at PAIR of PROJECT's mailbox alone, to client instance `instance`, and the
 *  handled position it names. */
function oneProjectGrantTo(instance: string): { readonly json: string; readonly position: bigint } {
  const { grant } = oneProjectGrant();
  return {
    json: JSON.stringify({ ...grant, holder: { ...grant.holder, client_instance_id: instance } }),
    position: BigInt(grant.projects[PROJECT]?.handled_position ?? 0),
  };
}
/** The answers that hold nothing for the session of the shared vectors' grants at client instance "":
 *  those that grant nothing, and the grants to another client instance of it. */
const NOT_HELD: readonly ClaimVector[] = [
  ...NO_GRANTS,
  ...GRANTS.filter(({ grant }) => grant.holder.client_instance_id !== ""),
];
const OTHER_INSTANCES = NOT_HELD.length - NO_GRANTS.length;
/** The presence of a session at client instance `instance`, "" for one that names none. */
function presenceAt(instance: string): NativePresenceMetadata {
  const { clientInstanceId: _, ...unnamed } = PRESENCE;
  return instance === "" ? unnamed : { ...unnamed, clientInstanceId: instance };
}

/** One item a host was handed and its answer: a copy by its digest, a gap by its record key and
 *  the kind it was reported under. */
interface Handed {
  readonly item: "copy" | "gap";
  readonly key: string;
  readonly kind?: string;
  readonly answer: HandleOutcome;
}

/** What an answer gate recorded before one page's answer: the page, the key of each item whose
 *  host call had started by then, and the role adapter's drops. */
interface GateRecord {
  readonly page: RoleReadPage;
  readonly handed: readonly string[];
  readonly drops: Readonly<Record<RoleDropReason, number>>;
}

/** A host that logs each item it is handed, with its answer, beside the stand-in's durable
 *  record, and the key of each item as its call starts: a copy's digest, a gap's record key. A gap
 *  of the context's own mailbox, which holds no copy in these cases, is no role item and goes to
 *  the record alone: catch-up's read under a new mailbox identity, with no watermark under it yet,
 *  carries a retention gap. A copy's handling waits for `beforeHandle` when given, and the report
 *  of any other gap for `beforeReport`. */
function recording(
  host: HostStandIn,
  beforeHandle?: (copy: Parameters<NativeHost["handle"]>[0]) => Promise<void>,
  beforeReport?: (gap: NativeGapReport) => Promise<void>
): {
  readonly host: NativeHost & Minter;
  readonly log: Handed[];
  readonly started: string[];
} {
  const log: Handed[] = [];
  const started: string[] = [];
  return {
    log,
    started,
    host: {
      handle: async (copy) => {
        started.push(copy.publicationDigest);
        await beforeHandle?.(copy);
        const answer = await host.handle(copy);
        log.push({ item: "copy", key: copy.publicationDigest, answer });
        return answer;
      },
      reportGap: async (gap) => {
        if (gap.mailbox === "session") return host.reportGap(gap);
        started.push(gap.recordKey);
        await beforeReport?.(gap);
        const answer = await host.reportGap(gap);
        log.push({ item: "gap", key: gap.recordKey, kind: gap.kind, answer });
        return answer;
      },
      claimRoles: (context) => host.claimRoles(context),
      follows: () => host.follows(),
      waitsForNewerReader: (copy) => host.waitsForNewerReader(copy),
      savedSourcePlace: (session, ctx, place) => host.savedSourcePlace(session, ctx, place),
      withheldCopies: (session, ctx, count) => host.withheldCopies(session, ctx, count),
      contextIsNew: (session, ctx, seen) => host.contextIsNew(session, ctx, seen),
      mint: (session) => host.mint(session),
    },
  };
}

/** A role copy the stand-in stored, and its publication digest. */
interface RoleCopyStored extends StoredRoleItem {
  readonly digest: string;
}

/** Each receipt the stand-in received, as a row compares them. */
function receiptLog(standIn: RoleStandIn) {
  return standIn.receipts.map((receipt) => ({
    seq: receipt.request?.receipt_seq,
    epoch: receipt.request?.holder_epoch,
    fate: receipt.fate,
    outcome: receipt.answer?.outcome,
    ...(receipt.answer?.outcome === "success" ? { position: receipt.answer.position } : {}),
  }));
}

(takesServiceRows ? catchupGate.describe : describe.skip)(
  "the native session's role retention cases",
  () => {
    const service = catchupService(clusterDirectory);
    const cluster = nativeCluster(clusterDirectory, {
      catchup: service,
      sessions: [
        ONE,
        ...Object.values(TWO),
        THREE,
        THREE_AT_FORTY,
        FOUR,
        FIVE,
        FIRST_HOLDER,
        ...Object.values(FIVE_CLAIMED),
        ...Object.values(UNOPENED),
        ...Object.values(ROLE_LAST),
        ...Object.values(SIX),
        SEVEN,
        EIGHT,
        EIGHT_RECONNECT,
        EIGHT_READ,
        NINE,
        NINE_ABOVE,
        CLAIMS,
        ...Object.values(TEN),
        ELEVEN,
        ...Object.values(TWELVE),
        RETOLD,
        THIRTEEN_OLD,
        THIRTEEN_NEW,
        THIRTEEN_FAILED_OLD,
        THIRTEEN_FAILED_NEW,
        FOURTEEN,
        FOURTEEN_OTHER,
        ...ACCESSES.flatMap(({ o, n, m }) => [o, n, m]),
        ...Object.values(LANE),
        ...Object.values(UNAVAILABLE),
        UNAVAILABLE_STAGED,
      ],
    });
    const periods = nativePeriods();
    const sessions: NativeSession[] = [];
    const standIns: RoleStandIn[] = [];
    const readStandIns: RoleReadStandIn[] = [];
    const proxies: StallProxy[] = [];
    let harness: NatsConnection;
    let roles: NatsConnection;
    /** Where each row's driven clock starts: its host mints the session id there, after the
     *  generation key, so the first registration of its new context is answered new. */
    let origin = START_MS;

    async function closeCase(): Promise<void> {
      await Promise.all(sessions.splice(0).map((session) => session.close()));
      await Promise.all(readStandIns.splice(0).map((standIn) => standIn.close()));
      await Promise.all(standIns.splice(0).map((standIn) => standIn.close()));
      await Promise.all(proxies.splice(0).map((proxy) => proxy.close()));
    }

    clusterHooks(cluster, {
      async ready(store) {
        harness = await store("harness");
        origin = mintingStart(await writeGenerationKey(harness));
        roles = await store("roles");
      },
      async close() {
        await closeCase().catch(() => {});
      },
    });

    afterEach(closeCase);

    /** A role stand-in for `project`'s mailbox of `role`, PROJECT's unless given, its lease held
     *  by `user`'s context at PAIR. */
    async function standInFor(
      user: NativeSessionUser,
      role: string,
      project = PROJECT
    ): Promise<RoleStandIn> {
      const standIn = await roleStandIn({
        connection: roles,
        project,
        role,
        lease: {
          kind: "held",
          sid: user.sid,
          ctx: user.ctx,
          generation: PAIR.holder_generation,
          epoch: PAIR.holder_epoch,
        },
      });
      standIns.push(standIn);
      return standIn;
    }

    /** The role copy labelled `label` for `standIn`'s mailbox under `publicationId`, its envelope's
     *  summary padded so the envelope is `envelopeBytes` bytes when given. */
    function roleCopyOf(
      standIn: RoleStandIn,
      label: string,
      publicationId: string,
      envelopeBytes?: number
    ): RoleCopy {
      const originSubject = roleSubject(standIn.project, standIn.role);
      const plain = copyEnvelope(originSubject, label);
      const pad = (envelopeBytes ?? plain.byteLength) - plain.byteLength;
      return {
        originSubject,
        sender: "sender-session",
        publicationId,
        originProject: standIn.project,
        envelope: new TextEncoder().encode(
          JSON.stringify({
            ...JSON.parse(new TextDecoder().decode(plain)),
            payload_summary: label.padEnd(label.length + pad, "."),
          })
        ),
      };
    }

    /** Stores a role copy labelled `label` on `standIn`'s mailbox, under `publicationId`: a fresh
     *  one unless given, as a restore stores an earlier copy again under its own. Its envelope is
     *  `envelopeBytes` bytes when given. */
    async function roleCopy(
      standIn: RoleStandIn,
      label: string,
      publicationId: string = randomId128(),
      envelopeBytes?: number
    ): Promise<RoleCopyStored> {
      const copy = roleCopyOf(standIn, label, publicationId, envelopeBytes);
      const stored = await standIn.storeCopy(copy);
      const digest = publicationDigest(
        copy.sender,
        msgIdPublicationId(publicationId),
        copy.originSubject
      );
      return { ...stored, digest };
    }

    /** The claim that `session` holds `standIn`'s mailbox, and those of `others`, projects of the
     *  same role. */
    function claimOf(
      session: string,
      standIn: RoleStandIn,
      ...others: readonly RoleStandIn[]
    ): ClaimedRole {
      const [claim, ...rest] = [standIn, ...others].map((each) =>
        grantedRoleClaim(each, session, PRESENCE.clientInstanceId ?? "")
      );
      const projects = Object.assign({}, ...rest.map((each) => each.projects));
      return {
        role: standIn.role,
        claimAnswer: JSON.stringify({ ...claim, projects: { ...claim.projects, ...projects } }),
      };
    }

    /** Starts a holder on the declared role wire, optionally through a reconnecting proxy, with
     *  the harness's live buffer and role page unless `bounds` gives others, the role-read
     *  stand-in reading `standIn` and `more`, running `beforeAnswer` before each answer, holding
     *  back `withhold`'s evidence and losing or delaying frames and answers by `frameFate`,
     *  `loseAnswer` and `unavailable` when given, and the host's handling of each copy waiting for
     *  `beforeHandle` and its report of each gap but its own mailbox's for `beforeReport` when
     *  given. */
    async function begin(
      user: NativeSessionUser,
      standIn: RoleStandIn,
      options: {
        readonly reconnects?: boolean;
        /** Whether the start options hold `standIn`'s role, by its grant to the session. */
        readonly initialRole?: boolean;
        /** The start options' roles, in place of `initialRole`'s. */
        readonly startRoles?: readonly ClaimedRole[];
        /** The row holds the first position write, which the session's first read waits for. */
        readonly unread?: boolean;
        /** PRESENCE unless given. */
        readonly presence?: NativePresenceMetadata;
        readonly bounds?: {
          readonly liveBuffer: LiveBufferBound;
          readonly rolePage: RolePageBound;
        };
        readonly more?: readonly RoleStandIn[];
        readonly beforeAnswer?: RoleReadStandInOptions["beforeAnswer"];
        readonly withhold?: RoleReadStandInOptions["withhold"];
        readonly frameFate?: RoleReadStandInOptions["frameFate"];
        readonly loseAnswer?: RoleReadStandInOptions["loseAnswer"];
        readonly unavailable?: RoleReadStandInOptions["unavailable"];
        readonly retryAfterMs?: RoleReadStandInOptions["retryAfterMs"];
        readonly retryAfterPageMs?: RoleReadStandInOptions["retryAfterPageMs"];
        readonly rawAnswer?: RoleReadStandInOptions["rawAnswer"];
        readonly periods?: NativePeriods;
        readonly connect?: Parameters<typeof startNativeSession>[0]["connect"];
        readonly beforeHandle?: (copy: Parameters<NativeHost["handle"]>[0]) => Promise<void>;
        readonly beforeReport?: (gap: NativeGapReport) => Promise<void>;
      } = {}
    ) {
      const reads = await roleReadStandIn({
        connection: roles,
        standIns: [standIn, ...(options.more ?? [])],
        ...(options.beforeAnswer === undefined ? {} : { beforeAnswer: options.beforeAnswer }),
        ...(options.withhold === undefined ? {} : { withhold: options.withhold }),
        ...(options.frameFate === undefined ? {} : { frameFate: options.frameFate }),
        ...(options.loseAnswer === undefined ? {} : { loseAnswer: options.loseAnswer }),
        ...(options.unavailable === undefined ? {} : { unavailable: options.unavailable }),
        ...(options.retryAfterMs === undefined ? {} : { retryAfterMs: options.retryAfterMs }),
        ...(options.retryAfterPageMs === undefined
          ? {}
          : { retryAfterPageMs: options.retryAfterPageMs }),
        ...(options.rawAnswer === undefined ? {} : { rawAnswer: options.rawAnswer }),
      });
      readStandIns.push(reads);
      const clock = drivenClock(origin);
      const record = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const shown = recording(record, options.beforeHandle, options.beforeReport);
      let proxy: StallProxy | undefined;
      let servers: readonly string[] | undefined;
      if (options.reconnects === true) {
        const [first, second] = cluster.urls as [string, string];
        proxy = await startStallProxy(first.replace(/^nats:\/\//, ""));
        proxies.push(proxy);
        servers = [proxy.url, second];
      }
      const session = await startNativeSession({
        ...sessionOptions({
          cluster,
          user,
          clock,
          host: shown.host,
          periods: options.periods ?? periods,
          ...(servers === undefined ? {} : { servers }),
          ...(options.connect === undefined ? {} : { connect: options.connect }),
          ...(options.presence === undefined ? {} : { presence: options.presence }),
          roles:
            options.startRoles ??
            (options.initialRole === true ? [claimOf(user.sid, standIn)] : []),
        }),
        ...options.bounds,
      });
      sessions.push(session);
      if (options.unread !== true) {
        await until(
          "the context's first read",
          () => service.requestsOf("catchup", user).length > 0
        );
      }
      /** Cuts the session's connection through the proxy, so it reconnects to server 1. */
      const cut = async () => {
        if (proxy === undefined) throw new Error("the session dialed no proxy");
        await proxy.close();
      };
      return {
        clock,
        record,
        host: shown.host,
        log: shown.log,
        started: shown.started,
        session,
        cut,
        reads,
      };
    }

    function hold(session: NativeSession, standIn: RoleStandIn, pair: RoleEpochPair = PAIR): void {
      session.holdRole(
        standIn.role,
        JSON.stringify(
          grantedRoleClaim(standIn, session.session, PRESENCE.clientInstanceId ?? "", pair)
        )
      );
    }

    function queued(session: NativeSession, standIn: RoleStandIn, seq: bigint): boolean {
      return session.roleReceiptQueue(PROJECT, standIn.role)?.queued.includes(seq) === true;
    }

    /** Waits until `session` took every message the role stand-ins' connection published so far:
     *  a message with no header block published after them comes back as one more `not_a_frame`
     *  drop, and an answer that came before it has been acted on. */
    async function taken(session: NativeSession, what: string): Promise<void> {
      const dropped = session.counters().frames.not_a_frame;
      roles.publish(sessionLiveSubject(session.session, session.context), new Uint8Array());
      await until(what, () => session.counters().frames.not_a_frame > dropped);
    }

    function heartbeat(clock: DrivenClock): void {
      const next = clock.pending().find((timer) => timer.ms === periods.heartbeatMs);
      if (next === undefined) throw new Error("no heartbeat is armed on the session's clock");
      clock.advance(next.dueAt - clock.now());
    }

    async function setMailboxesIdentity(identity: string): Promise<void> {
      const jsm = await jetstreamManager(harness, { checkAPI: false });
      const { config } = await jsm.streams.info(ENVOY_MAILBOXES_STREAM);
      await jsm.streams.update(ENVOY_MAILBOXES_STREAM, {
        metadata: { ...config.metadata, [STREAM_ID_METADATA_KEY]: identity },
      });
    }

    /**
     * Holds `standIn`'s role at `pair` and waits until the ordered read the hold owes has ended
     * and the session acted on its answer: the role-read stand-in served it one page, from the
     * claim's handled position, with no frame, since the mailbox holds nothing above that
     * position yet. Each case stores what it sends after the claim only from here, and that read's
     * request counts toward none of its pass conditions.
     */
    async function holdAndRead(
      run: { readonly session: NativeSession; readonly reads: RoleReadStandIn },
      standIn: RoleStandIn,
      pair: RoleEpochPair = PAIR
    ): Promise<void> {
      const served = run.reads.pages.length;
      const position = standIn.position;
      hold(run.session, standIn, pair);
      const page = await until("the hold's read served", () => run.reads.pages[served]);
      expect([page.request.position, page.frames]).toEqual([position, []]);
      await taken(run.session, "the session took the hold's read's answer");
    }

    /**
     * A gate the role-read stand-in runs before each answer, bound to a session once it started.
     * It runs `before`, then waits until the session took every message the stand-in's connection
     * published so far, the page's frames among them: a message with no header block published
     * after them comes back as one more `not_a_frame` drop. It then records the page, the key of
     * each item whose host call had started by then and the role adapter's drops. A page served
     * before it is bound, the read a hold owes, it lets through unrecorded.
     */
    function answerGate(before?: (page: RoleReadPage, index: number) => Promise<void>) {
      const seen: GateRecord[] = [];
      let bound:
        | { readonly session: NativeSession; readonly started: readonly string[] }
        | undefined;
      return {
        seen,
        bind(session: NativeSession, started: readonly string[]): void {
          bound = { session, started };
        },
        async beforeAnswer(page: RoleReadPage): Promise<void> {
          if (bound === undefined) return;
          const { session, started } = bound;
          await before?.(page, seen.length);
          const dropped = session.counters().frames.not_a_frame;
          roles.publish(sessionLiveSubject(page.sid, page.ctx), new Uint8Array());
          await until(
            "the session took the page's frames",
            () => session.counters().frames.not_a_frame > dropped
          );
          seen.push({ page, handed: [...started], drops: session.counters().roles });
        },
      };
    }

    /**
     * The pass of cases 1, 2, 6 and 7: the host showed one gap for 20, of `firstKind`, before copy
     * 30, and every later report of 20 answered already-applied; no handled-message record names a
     * copy but 15, 30 and 40 where the case stored them, and no receipt names 20 or the marker 25.
     */
    async function expectOneGapFor20(
      run: { readonly log: readonly Handed[]; readonly record: HostStandIn },
      standIn: RoleStandIn,
      user: NativeSessionUser,
      copies: {
        readonly c15?: RoleCopyStored;
        readonly c20: StoredRoleItem;
        readonly c30: RoleCopyStored;
        readonly c40?: RoleCopyStored;
      },
      firstKind: RoleGapKind,
      unreceipted: readonly bigint[] = []
    ): Promise<void> {
      // The host showed one gap within the stream incarnation, the one for 20.
      expect(
        run.log.filter((handed) => handed.item === "gap" && handed.answer === "applied")
      ).toHaveLength(1);
      const key = gapDigest(standIn.mailbox, await cluster.mailboxStreamId(), copies.c20.sequence);
      const reports = run.log.filter((handed) => handed.item === "gap" && handed.key === key);
      expect(reports[0]).toEqual({ item: "gap", key, kind: firstKind, answer: "applied" });
      expect(reports.slice(1).map((report) => report.answer)).toEqual(
        reports.slice(1).map(() => "already-applied")
      );
      const copy30 = run.log.findIndex(
        (handed) => handed.item === "copy" && handed.key === copies.c30.digest
      );
      expect(run.log.indexOf(reports[0] as Handed)).toBeLessThan(copy30);
      const handled = [copies.c15, copies.c30, copies.c40].flatMap((copy) =>
        copy === undefined ? [] : [copy.digest]
      );
      expect(Object.keys(run.record.record().sessions[user.sid]?.copies ?? {}).sort()).toEqual(
        handled.sort()
      );
      expect(Object.keys(run.record.record().sessions[user.sid]?.gaps ?? {})).toEqual([key]);
      const named = standIn.receipts.map((receipt) => receipt.request?.receipt_seq);
      for (const seq of [copies.c20.sequence, ...unreceipted]) expect(named).not.toContain(seq);
    }

    /** The receipts of cases 1 and 2: 30 answered retry, the same receipt again committed, then 40
     *  committed, and no receipt of 40 before 30 completed. */
    function expectRetriedThenCommitted(
      standIn: RoleStandIn,
      c30: StoredRoleItem,
      c40: StoredRoleItem
    ): void {
      expect(receiptLog(standIn)).toEqual([
        { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "retry" },
        { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c30.sequence },
        { seq: c40.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c40.sequence },
      ]);
      expect(standIn.receipts[1]?.body).toBe(standIn.receipts[0]?.body);
    }

    /** Answers receipt 30 retry, sends live frame 40 while it waits, then lets the retry interval
     *  pass so 30 and 40 commit. */
    async function retryThenForty(
      run: { readonly clock: DrivenClock; readonly session: NativeSession },
      standIn: RoleStandIn
    ): Promise<RoleCopyStored> {
      const { clock, session } = run;
      await until("receipt 30's retry", () => session.counters().receipts.retried === 1);
      const c40 = await roleCopy(standIn, "40");
      await standIn.sendFrame(c40.sequence);
      await until("receipt 40 queued behind 30", () => queued(session, standIn, c40.sequence));
      expect(standIn.receipts).toHaveLength(1);
      clock.advance(RETRY_MS);
      await until(
        "receipts 30 and 40 completed",
        () => session.counters().receipts.completed === 2
      );
      return c40;
    }

    test("canonical initial and refreshed claims bind the process and an empty project set reads no mailbox", async () => {
      const standIn = await standInFor(CLAIMS, "claims");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      const run = await begin(CLAIMS, standIn, { initialRole: true });
      // The initial claim's read from 10 ends on its first answer once the context holds the
      // stream's identity, before the copies after it are stored.
      const page = await until("the initial claim's read served", () => run.reads.pages[0]);
      expect([page.request.position, page.frames]).toEqual([c10.sequence, []]);
      await taken(run.session, "the session took the initial claim's read's answer");
      const c20 = await roleCopy(standIn, "20");
      const c30 = await roleCopy(standIn, "30");
      const claim = grantedRoleClaim(standIn, CLAIMS.sid, PRESENCE.clientInstanceId ?? "");
      for (const holder of [
        { session: "another-session", client_instance_id: PRESENCE.clientInstanceId },
        { session: CLAIMS.sid, client_instance_id: "another-process" },
      ]) {
        run.session.holdRole(standIn.role, JSON.stringify({ ...claim, holder }));
      }
      expect(run.session.counters().roles.other_holder).toBe(2);
      expect(() => run.session.holdRole(standIn.role, new Uint8Array([0xff]))).toThrow(TypeError);
      expect(() =>
        run.session.holdRole(standIn.role, JSON.stringify({ error: "refused" }))
      ).toThrow();
      await standIn.sendFrame(c20.sequence);
      await until(
        "the initial claim's receipt",
        () => run.session.counters().receipts.completed === 1
      );
      run.session.holdRole(standIn.role, JSON.stringify({ ...claim, projects: {} }));
      expect(run.session.roleReceiptQueue(PROJECT, standIn.role)).toBeUndefined();
      const dropped = run.session.counters().frames.unreadable_mailbox;
      await standIn.sendFrame(c30.sequence);
      await until(
        "the empty claim refuses the mailbox",
        () => run.session.counters().frames.unreadable_mailbox > dropped
      );
      expect(
        run.log.filter((handed) => handed.item === "copy").map((handed) => handed.key)
      ).toEqual([c20.digest]);
      // The mailbox, let go and named again, owes a read from 20, which brings 30.
      hold(run.session, standIn);
      await until(
        "the refreshed claim's receipt",
        () => run.session.counters().receipts.completed === 2
      );
      expect(run.reads.requests.at(1)?.request.position).toBe(c20.sequence);
      expect(
        run.log.filter((handed) => handed.item === "copy").map((handed) => handed.key)
      ).toEqual([c20.digest, c30.digest]);
    });

    test("(1) copy 30, whose predecessor 20 expired, waits while role catch-up answers an expired gap for 20; the gap reaches the host before 30, and receipt 30 is sent again after its retry, before receipt 40", async () => {
      const standIn = await standInFor(ONE, "case-one");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      const run = await begin(ONE, standIn);
      standIn.retryNext(RETRY_MS);
      await holdAndRead(run, standIn);
      const c20 = await roleCopy(standIn, "20");
      const c30 = await roleCopy(standIn, "30");
      await standIn.expire(c20.sequence, "expired");
      await standIn.sendFrame(c30.sequence);
      const c40 = await retryThenForty(run, standIn);
      expect(standIn.catchupReads.slice(1).map((read) => read.after)).toEqual([c10.sequence]);
      await expectOneGapFor20(run, standIn, ONE, { c20, c30, c40 }, "expired");
      expectRetriedThenCommitted(standIn, c30, c40);
    });

    test("a grant at epoch 0 of a lease's generation, the holder the role's first lease took over, holds the role: its owed read and its live copy reach the host, each receipt commits under that pair, and a claim at epoch 1 is newer", async () => {
      const standIn = await standInFor(FIRST_HOLDER, "case-first-lease");
      const lease = { kind: "held", ...FIRST_HOLDER, generation: 1n } as const;
      standIn.setLease({ ...lease, epoch: 0n });
      const c10 = await roleCopy(standIn, "10");
      const run = await begin(FIRST_HOLDER, standIn);
      hold(run.session, standIn, FIRST_LEASE);
      await until("receipt 10", () => run.session.counters().receipts.completed === 1);
      const c20 = await roleCopy(standIn, "20");
      await standIn.sendFrame(c20.sequence);
      await until("receipt 20", () => run.session.counters().receipts.completed === 2);
      expect(run.log.map((handed) => handed.key)).toEqual([c10.digest, c20.digest]);
      expect(standIn.receipts.map(({ request }) => request)).toEqual(
        [c10, c20].map(({ sequence }) =>
          expect.objectContaining({ receipt_seq: sequence, ...FIRST_LEASE })
        )
      );
      standIn.setLease({ ...lease, epoch: 1n });
      hold(run.session, standIn);
      const c30 = await roleCopy(standIn, "30");
      await standIn.sendFrame(c30.sequence);
      await until("receipt 30", () => run.session.counters().receipts.completed === 3);
      expect(standIn.receipts.at(-1)?.request).toMatchObject({
        receipt_seq: c30.sequence,
        ...PAIR,
      });
      expect(run.session.counters().roles.older_claim).toBe(0);
    });

    for (const kind of ["expired", "lost", "retention"] as const) {
      test(`(2) 20's gap sent live as ${kind} ahead of 30 reaches the host once, before 30${kind === "expired" ? ", and role catch-up's later retention gap for the same 20 answers already-applied" : ""}; receipt 30 is sent again after its retry, before receipt 40`, async () => {
        const user = TWO[kind];
        const standIn = await standInFor(user, `case-two-${kind}`);
        const c10 = await roleCopy(standIn, "10");
        standIn.setPosition(c10.sequence);
        const run = await begin(user, standIn);
        standIn.retryNext(RETRY_MS);
        await holdAndRead(run, standIn);
        const c20 = await roleCopy(standIn, "20");
        // In the expired run a stored retention marker for the same 20 stands between 20 and 30,
        // so 30 waits on it and role catch-up reports it.
        const marker =
          kind === "expired"
            ? await standIn.storeGapMarker({ kind: "retention", covered: c20.sequence })
            : undefined;
        const c30 = await roleCopy(standIn, "30");
        await standIn.expire(c20.sequence, kind);
        await standIn.sendGapFrame({
          sequence: c20.sequence,
          predecessor: c10.sequence,
          marker: kind === "lost" ? { kind } : { kind, covered: c20.sequence },
        });
        await standIn.sendFrame(c30.sequence);
        const c40 = await retryThenForty(run, standIn);
        await expectOneGapFor20(
          run,
          standIn,
          user,
          { c20, c30, c40 },
          kind,
          marker === undefined ? [] : [marker.sequence]
        );
        if (marker === undefined) {
          expect(standIn.catchupReads.slice(1)).toEqual([]);
        } else {
          // Role catch-up reported the same 20 again, as retention, and the host's record answered.
          expect(standIn.catchupReads.slice(1).map((read) => read.after)).toEqual([c20.sequence]);
          const key = gapDigest(standIn.mailbox, await cluster.mailboxStreamId(), c20.sequence);
          expect(
            run.log
              .filter((handed) => handed.item === "gap" && handed.key === key)
              .map((handed) => `${handed.kind} ${handed.answer}`)
          ).toEqual(["expired applied", "retention already-applied"]);
        }
        expectRetriedThenCommitted(standIn, c30, c40);
      });
    }

    test("a role gap told again after a restart has the record key it had: its gap digest", async () => {
      const standIn = await standInFor(RETOLD, "case-gap-retold");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      const c20 = await roleCopy(standIn, "20");
      await standIn.expire(c20.sequence, "expired");
      const told: string[] = [];
      for (const _run of ["first", "restarted"]) {
        const run = await begin(RETOLD, standIn);
        hold(run.session, standIn);
        await until("the gap told", () => run.record.reports().length > 0);
        told.push(...run.record.reports().map((gap) => gap.recordKey));
        await run.session.close();
        for (const reads of readStandIns.splice(0)) await reads.close();
      }
      const digest = gapDigest(standIn.mailbox, await cluster.mailboxStreamId(), c20.sequence);
      expect(told).toEqual([digest, digest]);
    });

    for (const atForty of [false, true]) {
      test(`(3${atForty ? ", position 40" : ""}) receipt 30 committed with its answer dropped on a live connection: the timeout reads the lease, the same receipt is sent again, and the same-pair duplicate success${atForty ? " at position 40" : ""} completes it with no lease write; receipt 40 then completes${atForty ? " through duplicate success too" : ""}`, async () => {
        const user = atForty ? THREE_AT_FORTY : THREE;
        const standIn = await standInFor(user, atForty ? "case-three-at-forty" : "case-three");
        const c10 = await roleCopy(standIn, "10");
        standIn.setPosition(c10.sequence);
        const run = await begin(user, standIn);
        const { clock, log, session } = run;
        standIn.commitAndDropNext();
        await holdAndRead(run, standIn);
        const c30 = await roleCopy(standIn, "30");
        const c40 = await roleCopy(standIn, "40");
        await standIn.sendFrame(c30.sequence);
        await until(
          "receipt 30 committed, its answer dropped",
          () => standIn.receipts.length === 1
        );
        await standIn.sendFrame(c40.sequence);
        await until("receipt 40 queued behind 30", () => queued(session, standIn, c40.sequence));
        expect(session.roleReceiptQueue(PROJECT, standIn.role)).toEqual({
          pair: PAIR,
          pending: c30.sequence,
          queued: [c40.sequence],
          ended: false,
        });
        if (atForty) standIn.setPosition(c40.sequence);
        expect(standIn.leaseReads).toHaveLength(0);
        expect(standIn.leaseWrites).toBe(1);
        // Only the receipt's own timeout, on the connection that stays up, starts the recovery.
        clock.advance(periods.requestTimeoutMs);
        await until(
          "receipts 30 and 40 completed",
          () => session.counters().receipts.completed === 2
        );
        expect(standIn.leaseReads).toHaveLength(1);
        expect(receiptLog(standIn)).toEqual([
          {
            seq: c30.sequence,
            epoch: 1n,
            fate: "dropped",
            outcome: "success",
            position: c30.sequence,
          },
          {
            seq: c30.sequence,
            epoch: 1n,
            fate: "sent",
            outcome: "success",
            position: atForty ? c40.sequence : c30.sequence,
          },
          {
            seq: c40.sequence,
            epoch: 1n,
            fate: "sent",
            outcome: "success",
            position: c40.sequence,
          },
        ]);
        expect(standIn.receipts[1]?.body).toBe(standIn.receipts[0]?.body);
        // The resent 30 wrote nothing; 40 wrote once, or not at all when the position was 40.
        expect(standIn.leaseWrites).toBe(atForty ? 1 : 2);
        expect(log.map((handed) => `${handed.item} ${handed.answer}`)).toEqual([
          "copy applied",
          "copy applied",
        ]);
      });
    }

    test("(4) the connection drops while receipt 30 is pending: after the reconnect the lease read names the same holder and pair, the same receipt is sent again and completes, and receipt 40 then commits", async () => {
      const standIn = await standInFor(FOUR, "case-four");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      const run = await begin(FOUR, standIn, { reconnects: true });
      const { session, cut } = run;
      standIn.holdNext();
      await holdAndRead(run, standIn);
      const c30 = await roleCopy(standIn, "30");
      const c40 = await roleCopy(standIn, "40");
      await standIn.sendFrame(c30.sequence);
      await until("receipt 30 held", () => standIn.receipts.length === 1);
      await standIn.sendFrame(c40.sequence);
      await until("receipt 40 queued behind 30", () => queued(session, standIn, c40.sequence));
      expect(standIn.leaseReads).toHaveLength(0);
      const tails = service.requestsOf("tail", FOUR).length;
      await cut();
      await until(
        "the reconnect's tail check",
        () => service.requestsOf("tail", FOUR).length > tails
      );
      await until(
        "receipts 30 and 40 completed",
        () => session.counters().receipts.completed === 2
      );
      expect(standIn.leaseReads.length).toBeGreaterThanOrEqual(1);
      expect(receiptLog(standIn)).toEqual([
        { seq: c30.sequence, epoch: 1n, fate: "held", outcome: undefined },
        { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c30.sequence },
        { seq: c40.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c40.sequence },
      ]);
      expect(standIn.receipts[1]?.body).toBe(standIn.receipts[0]?.body);
    });

    test("(5) a refusal for the old pair ends receipt 30 and its queue with nothing marked handled; at the newer pair the replayed copies answer already-applied, the old pair's late success changes nothing, and only the newer pair's own answer to 30 releases 40", async () => {
      const standIn = await standInFor(FIVE, "case-five");
      const c20 = await roleCopy(standIn, "20");
      standIn.setPosition(c20.sequence);
      const run = await begin(FIVE, standIn);
      const { clock, log, session } = run;
      const inboxDrops = () => session.counters().inbox.no_pending_request;
      // The old pair's first receipt of 30 stays unanswered, so an answer can still reach it late;
      // its timeout reads the lease, which names this session at the old pair, and the stand-in
      // refuses the receipt sent again: another session took the role.
      standIn.holdNext();
      standIn.refuseNext("other_holder");
      await holdAndRead(run, standIn);
      const c30 = await roleCopy(standIn, "30");
      const c40 = await roleCopy(standIn, "40");
      await standIn.sendFrame(c30.sequence);
      await standIn.sendFrame(c40.sequence);
      await until("receipt 30 held and 40 queued", () => queued(session, standIn, c40.sequence));
      expect(standIn.receipts).toHaveLength(1);
      clock.advance(periods.requestTimeoutMs);
      await until("receipt 30 and its queue ended", () => session.counters().receipts.ended === 2);
      standIn.setLease({
        kind: "held",
        sid: FIVE_OTHER.sid,
        ctx: FIVE_OTHER.ctx,
        generation: 1n,
        epoch: 2n,
      });
      expect(standIn.leaseReads).toHaveLength(1);
      expect(session.roleReceiptQueue(PROJECT, standIn.role)).toEqual({
        pair: PAIR,
        queued: [],
        ended: true,
      });
      expect(standIn.position).toBe(c20.sequence);
      expect(standIn.leaseWrites).toBe(0);
      const handledBefore = log.length;
      // This session claims the role again at a newer pair, whose committed position is still 20:
      // the read that hold owes from 20 replays 30 and 40.
      const newer: RoleEpochPair = { holder_generation: 1n, holder_epoch: 3n };
      standIn.setLease({ kind: "held", sid: FIVE.sid, ctx: FIVE.ctx, generation: 1n, epoch: 3n });
      standIn.holdNext();
      hold(session, standIn, newer);
      await until(
        "the newer pair's receipt 30 held and 40 queued",
        () => standIn.receipts.length === 3 && queued(session, standIn, c40.sequence)
      );
      expect(standIn.receipts).toHaveLength(3);
      const old = standIn.receipts[0];
      if (old === undefined) throw new Error("no receipt of the old pair");
      const drops = inboxDrops();
      standIn.answerLate(old, {
        outcome: "success",
        receipt_seq: c30.sequence,
        position: c30.sequence,
      });
      await until("the old pair's late success taken", () => inboxDrops() > drops);
      expect(session.roleReceiptQueue(PROJECT, standIn.role)).toEqual({
        pair: newer,
        pending: c30.sequence,
        queued: [c40.sequence],
        ended: false,
      });
      expect(standIn.receipts).toHaveLength(3);
      expect(standIn.position).toBe(c20.sequence);
      expect(session.counters().receipts.completed).toBe(0);
      expect(standIn.releaseHeld()).toBe(1);
      await until(
        "receipts 30 and 40 completed",
        () => session.counters().receipts.completed === 2
      );
      expect(receiptLog(standIn)).toEqual([
        { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c30.sequence },
        { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "refused" },
        { seq: c30.sequence, epoch: 3n, fate: "sent", outcome: "success", position: c30.sequence },
        { seq: c40.sequence, epoch: 3n, fate: "sent", outcome: "success", position: c40.sequence },
      ]);
      expect(log.slice(0, handledBefore).map((handed) => `${handed.key} ${handed.answer}`)).toEqual(
        [`${c30.digest} applied`, `${c40.digest} applied`]
      );
      expect(log.slice(handledBefore).map((handed) => `${handed.key} ${handed.answer}`)).toEqual([
        `${c30.digest} already-applied`,
        `${c40.digest} already-applied`,
      ]);
    });

    // The restored mailbox holds another message at the old one's number, so a receipt of the old
    // message under the new pair would pass a message no host has handled. That message waits at
    // its host while the row looks for one, so a receipt sent by then is the old message's. The
    // old message's one receipt under the old pair may still come late: it is refused.
    for (const [owed, what] of [
      ["retry", "a receipt whose retry comes due"],
      [
        "late",
        "a receipt that reaches the service only then, refused, and whose timeout comes due",
      ],
      ["host", "a copy the host answers applied"],
      ["unopened", "a copy the host answers unopened"],
    ] as const) {
      test(`(5, new claim) ${what} after a restore and a claim at a higher generation sends no receipt under the new pair: the other message the restored mailbox holds at that number reaches the host as new, and only its own receipt commits`, async () => {
        const user = FIVE_CLAIMED[owed];
        const dueMs = 10 * RETRY_MS;
        expect(dueMs).toBeGreaterThanOrEqual(periods.requestTimeoutMs);
        const calls = new Map<string, { readonly promise: Promise<void> }>();
        const holdCall = (digest: string) => {
          const call = Promise.withResolvers<void>();
          calls.set(digest, call);
          return call;
        };
        const standIn = await standInFor(user, `case-five-claimed-${owed}`);
        const run = await begin(user, standIn, {
          beforeHandle: async (copy) => calls.get(copy.publicationDigest)?.promise,
        });
        const { clock, log, session, started } = run;
        await holdAndRead(run, standIn);
        const old = await roleCopy(standIn, "old");
        const withHost = owed === "host" || owed === "unopened";
        const oldCall = withHost ? holdCall(old.digest) : undefined;
        if (owed === "unopened") run.record.endUnopened(user.sid, old.digest);
        if (owed === "retry") standIn.retryNext(dueMs);
        if (owed === "late") standIn.holdNext();
        await standIn.sendFrame(old.sequence);
        await until("the old message's call", () => started.includes(old.digest));
        const sent = withHost ? 0 : 1;
        await until("the old message's receipt", () => standIn.receipts.length === sent);
        if (owed === "retry") {
          await until("its retry", () => session.counters().receipts.retried === 1);
        }

        // A receipt the stand-in holds is the one request left.
        await replaceMailboxesSettled(cluster, clock, periods, owed === "late" ? 1 : 0);
        standIn.streamReplaced();
        for (let last = 0n; last < old.sequence - 1n; ) {
          last = BigInt((await storeCopy(cluster, harness, FILLER, { label: "restored" })).seq);
        }
        const other = await roleCopy(standIn, "other");
        expect(other.sequence).toBe(old.sequence);
        const otherCall = holdCall(other.digest);
        standIn.setLease({ kind: "held", ...user, generation: 2n, epoch: 1n });
        hold(session, standIn, { holder_generation: 2n, holder_epoch: 1n });
        oldCall?.resolve();
        await until("the other message's call", () => started.includes(other.digest));

        const settledRequests = async () => {
          await taken(session, "what the session was sent");
          await requestsAnswered(clock, periods);
        };
        clock.advance(dueMs);
        await settledRequests();
        expect(standIn.receipts).toHaveLength(sent);
        if (owed === "late") {
          expect(standIn.releaseHeld()).toBe(1);
          expect(standIn.receipts[0]).toMatchObject({
            request: { receipt_seq: old.sequence, holder_generation: PAIR.holder_generation },
            answer: { outcome: "refused" },
          });
          await settledRequests();
          expect(standIn.receipts).toHaveLength(sent);
        }
        expect(standIn.position).toBe(0n);

        otherCall.resolve();
        await until("the other receipt", () => session.counters().receipts.completed === 1);
        expect(log.filter((handed) => handed.item === "copy")).toEqual([
          { item: "copy", key: old.digest, answer: owed === "unopened" ? "unopened" : "applied" },
          { item: "copy", key: other.digest, answer: "applied" },
        ]);
        expect(standIn.receipts.slice(sent)).toMatchObject([
          {
            request: { receipt_seq: other.sequence, holder_generation: 2n },
            answer: { outcome: "success", position: other.sequence },
          },
        ]);
      });
    }

    /** Moves `run`'s clock past the host's retry once it is armed. */
    async function askAgain({ clock }: { readonly clock: DrivenClock }): Promise<void> {
      const retry = await until("the host's retry armed", () =>
        clock.pending().find((timer) => timer.ms === periods.hostRetryMs)
      );
      clock.advance(retry.dueAt - clock.now());
    }

    /** `user`'s run of `standIn`'s role, whose first copy the host answered `wait`, since it may
     *  already have run. */
    async function unresolvedRole(user: NativeSessionUser, role: string) {
      const standIn = await standInFor(user, role);
      const run = await begin(user, standIn);
      await holdAndRead(run, standIn);
      const copy = await roleCopy(standIn, "may have run");
      run.record.waitOn(copy.digest);
      await standIn.sendFrame(copy.sequence);
      await until("the wait", () => run.log.some((handed) => handed.answer === "wait"));
      return { standIn, run, copy };
    }

    test("a role message the host ends unopened gets one refusal receipt of that reason, sent again under the same pair while it gets no answer, no dead letter of catch-up and no position of the session's; the session's own mail goes on meanwhile", async () => {
      const user = UNOPENED.kept;
      const { standIn, run, copy } = await unresolvedRole(user, "case-unopened-kept");
      const own = await storeCopy(cluster, harness, user, { label: "the session's own mail" });
      run.record.endUnopened(user.sid, copy.digest);
      standIn.commitAndDropNext();
      await askAgain(run);
      await until("the refusal receipt", () => standIn.receipts.length === 1);
      await until("the session's own mail", () =>
        run.log.some((handed) => handed.key === own.digest && handed.answer === "applied")
      );
      expect(run.session.roleReceiptQueue(PROJECT, standIn.role)?.pending).toBe(copy.sequence);
      const timeout = await until("the receipt's timeout armed", () =>
        run.clock.pending().find((timer) => timer.ms === periods.requestTimeoutMs)
      );
      run.clock.advance(timeout.dueAt - run.clock.now());
      await until("the receipt completed", () => run.session.counters().receipts.completed === 1);
      const refusal = {
        receipt_seq: copy.sequence,
        holder_generation: PAIR.holder_generation,
        holder_epoch: PAIR.holder_epoch,
        refusal: { reason: UNOPENED_REASON },
      };
      expect(standIn.receipts.map((receipt) => receipt.request)).toMatchObject([refusal, refusal]);
      expect(standIn.receipts[1]?.body).toBe(standIn.receipts[0]?.body);
      expect(standIn.position).toBe(copy.sequence);
      expect(service.requestsOf("deadletter", user)).toEqual([]);
    });

    test("a role message the host ends unopened once another session holds the role: its receipt is refused, the former holder's later mail goes on, and the next holder gets the message as new", async () => {
      const { standIn, run, copy } = await unresolvedRole(UNOPENED.lost, "case-unopened-lost");
      standIn.setLease({ kind: "held", ...UNOPENED.next, generation: 2n, epoch: 1n });
      run.record.endUnopened(UNOPENED.lost.sid, copy.digest);
      const own = await storeCopy(cluster, harness, UNOPENED.lost, { label: "later mail" });
      await askAgain(run);
      await until("the receipt refused", () => run.session.counters().receipts.ended === 1);
      expect(standIn.receipts[0]?.answer).toMatchObject({ outcome: "refused" });
      await until("the former holder's later mail", () =>
        run.log.some((handed) => handed.key === own.digest && handed.answer === "applied")
      );
      expect(standIn.position).toBe(0n);

      const clock = drivenClock(origin);
      const host = hostStandIn({ directory: hostDirectory(), now: () => clock.now() });
      const next = await startNativeSession(
        sessionOptions({ cluster, user: UNOPENED.next, clock, host, periods })
      );
      sessions.push(next);
      hold(next, standIn, { holder_generation: 2n, holder_epoch: 1n });
      await until("the next holder's message", () =>
        host.events().some((event) => event.key === copy.digest && event.step === "effect")
      );
      await until("its receipt", () => next.counters().receipts.completed === 1);
      expect(standIn.position).toBe(copy.sequence);
    });

    test("a role message the host ends unopened once the session holds the role again at a newer pair: nothing is sent under the old pair, the message comes again under the new pair, and the host's answer then ends it", async () => {
      const user = UNOPENED.again;
      const { standIn, run, copy } = await unresolvedRole(user, "case-unopened-again");
      standIn.setLease({ kind: "held", ...user, generation: 2n, epoch: 1n });
      hold(run.session, standIn, { holder_generation: 2n, holder_epoch: 1n });
      run.record.endUnopened(user.sid, copy.digest);
      await askAgain(run);
      await until(
        "the receipt under the new pair",
        () => run.session.counters().receipts.completed === 1
      );
      expect(standIn.receipts.map((receipt) => receipt.request)).toMatchObject([
        { receipt_seq: copy.sequence, holder_generation: 2n, refusal: { reason: UNOPENED_REASON } },
      ]);
      expect(run.log.map((handed) => handed.answer)).toEqual(["wait", "unopened", "unopened"]);
      const own = await storeCopy(cluster, harness, user, { label: "later mail" });
      await until("the later mail", () => run.log.some((handed) => handed.key === own.digest));
    });

    for (const [handled, user] of Object.entries(ROLE_LAST)) {
      const withSessionMail = handled !== "role mail alone";
      test(`a start after ${handled} tells the host, before its first call, ${withSessionMail ? "the session message's source place" : "that there is no saved source place"}, and a role copy names none`, async () => {
        const sources: (NativeCopy["source"] | "none")[] = [];
        const beforeHandle = async (copy: NativeCopy) => {
          sources.push(copy.source ?? "none");
        };
        const standIn = await standInFor(user, `case-role-last-${withSessionMail}`);
        const first = await begin(user, standIn, { beforeHandle });
        if (withSessionMail) {
          const own = await storeCopy(cluster, harness, user, { label: "own", sourceSeq: 7n });
          await until("the session's own mail", () =>
            first.log.some((handed) => handed.key === own.digest)
          );
        }
        await holdAndRead(first, standIn);
        const copy = await roleCopy(standIn, "role mail");
        await standIn.sendFrame(copy.sequence);
        await until("its receipt", () => first.session.counters().receipts.completed === 1);
        await requestsAnswered(first.clock, periods);
        for (const session of sessions.splice(0)) await session.close();
        for (const reads of readStandIns.splice(0)) await reads.close();

        const again = await begin(user, standIn, { beforeHandle });
        await holdAndRead(again, standIn);
        const further = await roleCopy(standIn, "further");
        await standIn.sendFrame(further.sequence);
        await until("the further role mail", () => again.log.length === 1);
        const events = again.record.events();
        // The start's one report of a source place: a role copy, which names none, is no loss of it.
        expect(events.filter((event) => event.item === "source")).toHaveLength(1);
        const told = events.findIndex((event) => event.item === "source");
        expect(events[told]?.source).toBe(withSessionMail ? `${SOURCE_STREAM} 7` : undefined);
        expect(told).toBeGreaterThanOrEqual(0);
        expect(told).toBeLessThan(events.findIndex((event) => event.item === "copy"));
        expect(sources).toEqual([
          ...(withSessionMail ? [{ streamId: SOURCE_STREAM, sequence: 7n }] : []),
          "none",
          "none",
        ]);
      });
    }

    for (const via of ["frame", "read"] as const) {
      test(`(6) after a reconnect at an authoritative position of 20 that an expiry decision moved, which the reconnect's own receipt recovery brings, the gap for 20 still owed reaches the host ${via === "frame" ? "from a live gap frame" : "from role catch-up's answer at the requested position 20"}, and copy 30 then reaches it and commits`, async () => {
        const user = SIX[via];
        const standIn = await standInFor(user, `case-six-${via}`);
        const c10 = await roleCopy(standIn, "10");
        standIn.setPosition(c10.sequence);
        const reconnectAnswer = Promise.withResolvers<void>();
        let reconnecting = false;
        const run = await begin(user, standIn, {
          reconnects: true,
          beforeAnswer: async () => {
            if (reconnecting) await reconnectAnswer.promise;
          },
        });
        standIn.commitAndDropNext();
        await holdAndRead(run, standIn);
        const c15 = await roleCopy(standIn, "15");
        const c20 = await roleCopy(standIn, "20");
        const c30 = await roleCopy(standIn, "30");
        const c40 = via === "read" ? await roleCopy(standIn, "40") : undefined;
        await standIn.sendFrame(c15.sequence);
        await until(
          "receipt 15 committed, its answer dropped",
          () => standIn.receipts.length === 1
        );
        await standIn.expire(c20.sequence, "expired");
        standIn.setPosition(c20.sequence);
        rowDrivesRetries(run.clock);
        const tails = await refuseTails(service, user);
        reconnecting = true;
        try {
          await run.cut();
          await tails.refused();
          await until(
            "receipt 15 sent again after the reconnect's lease read and completed at position 20",
            () => run.session.counters().receipts.completed === 1
          );
          expect(standIn.leaseReads.length).toBeGreaterThanOrEqual(1);
          expect(await tails.release(run.clock)).toBe(1);
          const page = await until("the reconnect's role page served", () => run.reads.pages[1]);
          expect(page.request.position).toBe(c20.sequence);
          if (c40 === undefined) {
            await standIn.sendGapFrame({
              sequence: c20.sequence,
              predecessor: c15.sequence,
              marker: { kind: "expired", covered: c20.sequence },
            });
            await standIn.sendFrame(c30.sequence);
            await until(
              "receipt 30 completed before the role page's answer",
              () => run.session.counters().receipts.completed === 2
            );
            await expectOneGapFor20(run, standIn, user, { c15, c20, c30 }, "expired");
          } else {
            await standIn.sendFrame(c40.sequence);
            await taken(run.session, "live 40 waits for the role page's predecessor evidence");
            expect(run.log).toEqual(applied([c15]));
            expect(run.session.counters().receipts.completed).toBe(1);
          }
        } finally {
          reconnectAnswer.resolve();
        }
        const last = c40 ?? c30;
        await until(
          "every receipt after the reconnect completed",
          () => run.session.counters().receipts.completed === (c40 === undefined ? 2 : 3)
        );
        await until("the reconnect's closing role page served", () => run.reads.pages[2]);
        await run.reads.flush();
        await taken(run.session, "the reconnect's closing role page answered");
        expect(standIn.catchupReads.slice(1).map((read) => read.after)).toEqual([
          c20.sequence,
          last.sequence,
        ]);
        expect(
          run.reads.pages.slice(1).map(({ request, frames, answer }) => ({
            position: request.position,
            frames: [...frames],
            last: answer.last_seq,
            counted: answer.frames,
            gaps: answer.gaps,
          }))
        ).toEqual([
          {
            position: c20.sequence,
            frames: [c30.sequence, ...(c40 === undefined ? [] : [c40.sequence])],
            last: last.sequence,
            counted: c40 === undefined ? 1 : 2,
            gaps: [{ form: "scalar", kind: "expired", covered_seq: c20.sequence }],
          },
          { position: last.sequence, frames: [], last: last.sequence, counted: 0, gaps: [] },
        ]);
        await expectOneGapFor20(run, standIn, user, { c15, c20, c30, c40 }, "expired");
        expect(receiptLog(standIn)).toEqual([
          {
            seq: c15.sequence,
            epoch: 1n,
            fate: "dropped",
            outcome: "success",
            position: c15.sequence,
          },
          {
            seq: c15.sequence,
            epoch: 1n,
            fate: "sent",
            outcome: "success",
            position: c20.sequence,
          },
          {
            seq: c30.sequence,
            epoch: 1n,
            fate: "sent",
            outcome: "success",
            position: c30.sequence,
          },
          ...(c40 === undefined
            ? []
            : [
                {
                  seq: c40.sequence,
                  epoch: 1n,
                  fate: "sent" as const,
                  outcome: "success" as const,
                  position: c40.sequence,
                },
              ]),
        ]);
        expect(standIn.receipts[1]?.body).toBe(standIn.receipts[0]?.body);
      });
    }

    test("(7) a gap marker 25 for copy 20 counts as passed once the host recorded it and releases copy 30 whose predecessor is 25, with no receipt of its own", async () => {
      const standIn = await standInFor(SEVEN, "case-seven");
      const c20 = await roleCopy(standIn, "20");
      standIn.setPosition(c20.sequence);
      const run = await begin(SEVEN, standIn);
      await holdAndRead(run, standIn);
      const marker = await standIn.storeGapMarker({ kind: "expired", covered: c20.sequence });
      const c30 = await roleCopy(standIn, "30");
      expect(c30.predecessor).toBe(marker.sequence);
      await standIn.sendFrame(marker.sequence);
      await standIn.sendFrame(c30.sequence);
      await until("receipt 30 completed", () => run.session.counters().receipts.completed === 1);
      await expectOneGapFor20(run, standIn, SEVEN, { c20, c30 }, "expired", [marker.sequence]);
      expect(standIn.catchupReads.slice(1)).toEqual([]);
      expect(receiptLog(standIn)).toEqual([
        { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c30.sequence },
      ]);
    });

    /**
     * The pass of case 8: the host showed each descriptor in `shown` once under its range digest,
     * every replay of one answered already-applied, all before copy 40; nothing but 40 is a handled
     * record or a receipt, and only receipt 40 wrote the lease.
     */
    async function expectDescriptorsBeforeForty(
      run: { readonly log: readonly Handed[]; readonly record: HostStandIn },
      standIn: RoleStandIn,
      user: NativeSessionUser,
      descriptors: readonly (readonly [bigint, bigint])[],
      c40: RoleCopyStored
    ): Promise<void> {
      const identity = await cluster.mailboxStreamId();
      const keys = descriptors.map(([from, through]) =>
        gapRangeDigest(standIn.mailbox, identity, from, through)
      );
      expect(
        run.log
          .filter((handed) => handed.answer === "applied")
          .map((handed) => `${handed.item} ${handed.key}`)
      ).toEqual([...keys.map((key) => `gap ${key}`), `copy ${c40.digest}`]);
      expect(Object.keys(run.record.record().sessions[user.sid]?.copies ?? {})).toEqual([
        c40.digest,
      ]);
      expect(Object.keys(run.record.record().sessions[user.sid]?.gaps ?? {}).sort()).toEqual(
        [...keys].sort()
      );
      expect(receiptLog(standIn)).toEqual([
        { seq: c40.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c40.sequence },
      ]);
      expect(standIn.leaseWrites).toBe(1);
      // The session's own position record holds no gap of the role mailbox: its last write is its
      // registration's, or one its own mailbox's marker or watermark makes, which handles nothing,
      // so it names no source.
      const own = (await readPosition(harness, user))?.position;
      expect(["registered", "accounted"]).toContain(own?.outcome ?? "no record");
      expect(own).toMatchObject({ source_stream_id: "", source_seq: 0 });
    }

    test("(8) decided copies 20 and 30 compacted under the descriptor (10, 30] once the claim's read has ended: the descriptor reaches the host as one retention gap before copy 40, whose deleted predecessor 30 it passes, and receipt 40 commits", async () => {
      const standIn = await standInFor(EIGHT, "case-eight");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      const run = await begin(EIGHT, standIn);
      await holdAndRead(run, standIn);
      // A descriptor's frame stands at its interval's first sequence, so only the descriptor's
      // interval, not the frame's own sequence, passes predecessor 30.
      const c20 = await roleCopy(standIn, "20");
      const c30 = await roleCopy(standIn, "30");
      const c40 = await roleCopy(standIn, "40");
      expect(c40.predecessor).toBe(c30.sequence);
      await standIn.compact(c10.sequence, c30.sequence);
      await standIn.sendGapFrame({
        sequence: c20.sequence,
        predecessor: c10.sequence,
        marker: { kind: "retention", from: c10.sequence, through: c30.sequence },
      });
      await standIn.sendFrame(c40.sequence);
      await until("receipt 40 completed", () => run.session.counters().receipts.completed === 1);
      await expectDescriptorsBeforeForty(run, standIn, EIGHT, [[c10.sequence, c30.sequence]], c40);
    });

    test("(8, reconnect) a descriptor replayed after a reconnect answers already-applied, and the wider descriptor (10, 35], a new identity, reaches the host as a second gap before copy 40, which commits", async () => {
      const standIn = await standInFor(EIGHT_RECONNECT, "case-eight-reconnect");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      const run = await begin(EIGHT_RECONNECT, standIn, { reconnects: true });
      await holdAndRead(run, standIn);
      const c20 = await roleCopy(standIn, "20");
      const c30 = await roleCopy(standIn, "30");
      await standIn.compact(c10.sequence, c30.sequence);
      const narrow = {
        sequence: c20.sequence,
        predecessor: c10.sequence,
        marker: { kind: "retention", from: c10.sequence, through: c30.sequence },
      } as const;
      await standIn.sendGapFrame(narrow);
      await until("the descriptor (10, 30] shown", () => run.log.length === 1);
      // A request the cut loses waits on the row's clock, which nothing moves after it.
      await positionWhen(harness, EIGHT_RECONNECT, "the context activated", (p) => {
        return p.activated === true;
      });
      await requestsAnswered(run.clock, periods);
      const tails = service.requestsOf("tail", EIGHT_RECONNECT).length;
      await run.cut();
      await until(
        "the reconnect's tail check",
        () => service.requestsOf("tail", EIGHT_RECONNECT).length > tails
      );
      const page = await until(
        "the reconnect's empty owed role page served",
        () => run.reads.pages[1]
      );
      expect([page.request.position, page.frames, page.answer]).toEqual([
        c30.sequence,
        [],
        {
          request: page.request.request,
          mailbox_stream_id: await cluster.mailboxStreamId(),
          last_seq: c30.sequence,
          frames: 0,
          gaps: [],
        },
      ]);
      await requestsAnswered(run.clock, periods);
      await taken(run.session, "the reconnect's empty owed role page answered");
      expect(standIn.catchupReads.slice(1).map((read) => read.after)).toEqual([c30.sequence]);
      await standIn.sendGapFrame(narrow);
      await until("the replayed descriptor answered", () => run.log.length === 2);
      expect(run.log[1]?.answer).toBe("already-applied");
      const c35 = await roleCopy(standIn, "35");
      const c40 = await roleCopy(standIn, "40");
      expect(c40.predecessor).toBe(c35.sequence);
      await standIn.compact(c10.sequence, c35.sequence);
      await standIn.sendGapFrame({
        sequence: c20.sequence,
        predecessor: c10.sequence,
        marker: { kind: "retention", from: c10.sequence, through: c35.sequence },
      });
      await standIn.sendFrame(c40.sequence);
      await until("receipt 40 completed", () => run.session.counters().receipts.completed === 1);
      expect(run.log.map((handed) => `${handed.item} ${handed.answer}`)).toEqual([
        "gap applied",
        "gap already-applied",
        "gap applied",
        "copy applied",
      ]);
      await expectDescriptorsBeforeForty(
        run,
        standIn,
        EIGHT_RECONNECT,
        [
          [c10.sequence, c30.sequence],
          [c10.sequence, c35.sequence],
        ],
        c40
      );
    });

    test("(8, read) a role catch-up read while the descriptor (10, 30] and the wider (10, 35] are owed: the answer's two descriptors reach the host as two retention gaps before copy 40, whose deleted predecessor 35 the wider one passes, and receipt 40 commits", async () => {
      const standIn = await standInFor(EIGHT_READ, "case-eight-read");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      const run = await begin(EIGHT_READ, standIn);
      await holdAndRead(run, standIn);
      await roleCopy(standIn, "20");
      const c30 = await roleCopy(standIn, "30");
      const c35 = await roleCopy(standIn, "35");
      const c40 = await roleCopy(standIn, "40");
      expect(c40.predecessor).toBe(c35.sequence);
      // The stand-in compacts 20 and 30 under (10, 30], then 35 under the wider (10, 35], and
      // sends neither descriptor live.
      await standIn.compact(c10.sequence, c30.sequence);
      await standIn.compact(c10.sequence, c35.sequence);
      // Live copy 40 waits on its deleted predecessor 35, so the session reads from position 10.
      await standIn.sendFrame(c40.sequence);
      await until("receipt 40 completed", () => run.session.counters().receipts.completed === 1);
      expect(standIn.catchupReads.slice(1).map((read) => read.after)).toEqual([c10.sequence]);
      expect(run.log.map((handed) => `${handed.item} ${handed.answer}`)).toEqual([
        "gap applied",
        "gap applied",
        "copy applied",
      ]);
      await expectDescriptorsBeforeForty(
        run,
        standIn,
        EIGHT_READ,
        [
          [c10.sequence, c30.sequence],
          [c10.sequence, c35.sequence],
        ],
        c40
      );
    });

    /** Case 10's copies: `count` copies on `standIn`'s mailbox, labelled from `first`. */
    async function backlog(
      standIn: RoleStandIn,
      count: number,
      first = 1
    ): Promise<RoleCopyStored[]> {
      const copies: RoleCopyStored[] = [];
      for (let label = first; label < first + count; label += 1) {
        copies.push(await roleCopy(standIn, `${label}`));
      }
      return copies;
    }

    /** Stores a role copy labelled `label` on `standIn`'s mailbox whose catch-up frame, as a page
     *  counts it, is `frameBytes` bytes when its stored time's fraction has nine digits. */
    async function copyOfFrame(
      standIn: RoleStandIn,
      label: string,
      frameBytes: number
    ): Promise<RoleCopyStored> {
      const publicationId = randomId128();
      const next = await standIn.nextCopy(roleCopyOf(standIn, label, publicationId));
      const headers = catchupFrame(
        next.stored,
        await cluster.mailboxStreamId(),
        randomId128(),
        next.predecessor
      );
      return roleCopy(standIn, label, publicationId, frameBytes - pageFrameBytes(headers, 0));
    }

    /** Throws once the role adapter's full live buffer discarded frames, or one of `requests`
     *  repeats an earlier one's position, neither of which a read of case 10 does, so a wait on a
     *  read that overflows or loops ends there. */
    function readsInPages(session: NativeSession, requests: RoleReadStandIn["requests"]): void {
      const overflowed = session.counters().roles.buffer_full;
      if (overflowed > 0) {
        throw new Error(`the full live buffer discarded ${overflowed} role frames`);
      }
      const positions = requests.map(({ request }) => request.position);
      if (new Set(positions).size < positions.length) {
        throw new Error(`a role read asked a position again: ${positions.join(", ")}`);
      }
    }

    /** The host log's entries of `copies`, each handled once. */
    function applied(copies: readonly RoleCopyStored[]): Handed[] {
      return copies.map((copy) => ({ item: "copy", key: copy.digest, answer: "applied" }));
    }

    /** The keys among `keys` of each page whose host call had started before that page's answer. */
    function startedEarly(
      seen: readonly GateRecord[],
      keys: readonly (readonly string[])[]
    ): string[][] {
      return seen.map(({ handed }, index) =>
        handed.filter((key) => keys[index]?.includes(key) === true)
      );
    }

    /** Case 10's stated bounds: pages of 100 frames beside a reserve of 20 in a live buffer of 120,
     *  with bytes enough that the frame bound ends each page. */
    const TEN_PAGES = {
      liveBuffer: { frames: 120, bytes: 5 << 18 },
      rolePage: { frames: 100, bytes: 1 << 20, reserve: { frames: 20, bytes: 1 << 18 } },
    };

    /**
     * Case 10's backlog of three pages on `user`'s session, of role `role`: 251 copies whose 101st
     * is decided a retention gap, read in pages of 100 frames beside a reserve of 20 in a live
     * buffer of 120, the tail's live frame waiting, while one live frame of the mailbox comes during
     * each of the read's first four requests and 25 during the third. The first run stores the
     * backlog only once the hold's read has ended on its first, empty answer, and the tail's live
     * frame then starts the case's read; that read's requests and pages are the case's, the hold's
     * counting toward none of its checks. The fourth (`owed`) stores the backlog before the hold,
     * whose owed read is the case's read, the tail's live frame coming during its first request: it
     * reads the same pages, then asks once more from the head the last of them left, which brings
     * no frame, and ends.
     */
    async function tenBacklog(user: NativeSessionUser, role: string, owed: boolean): Promise<void> {
      const standIn = await standInFor(user, role);
      // The claim's handled position is the mailbox's tail, below the backlog.
      const start = standIn.position;
      let stored: RoleCopyStored[] = [];
      const store = async () => {
        stored = await backlog(standIn, 251);
        expect(stored[0]?.predecessor).toBe(start);
        await standIn.expire((stored[100] as RoleCopyStored).sequence, "retention");
      };
      const tail = () => (stored.at(-1) as RoleCopyStored).sequence;
      // During each of the first four requests, once its page's frames are out, the role service
      // stores copies above the tail and sends each live: one, and 25 during the third, when the
      // tail's live frame and the two earlier ones already hold 3 of the reserve's 20 places.
      const during: RoleCopyStored[][] = [];
      const gate = answerGate(async (_page, index) => {
        if (index > 3) return;
        if (owed && index === 0) await standIn.sendFrame(tail());
        const first = stored.length + during.flat().length + 1;
        const added = await backlog(standIn, index === 2 ? 25 : 1, first);
        during.push(added);
        for (const copy of added) await standIn.sendFrame(copy.sequence);
      });
      if (owed) await store();
      const run = await begin(user, standIn, {
        bounds: TEN_PAGES,
        beforeAnswer: gate.beforeAnswer,
      });
      if (owed) {
        gate.bind(run.session, run.started);
        hold(run.session, standIn);
      } else {
        await holdAndRead(run, standIn);
        gate.bind(run.session, run.started);
        await store();
        await standIn.sendFrame(tail());
      }
      const retained = stored[100] as RoleCopyStored;
      const copies = stored.filter((copy) => copy !== retained);
      const requests = () => run.reads.requests.slice(owed ? 0 : 1);
      await until("every copy's receipt", () => {
        readsInPages(run.session, requests());
        return (
          gate.seen.length === requests().length &&
          run.session.counters().receipts.completed === copies.length + during.flat().length
        );
      });
      if (owed) {
        await until("the owed backlog read's closing page served", () => run.reads.pages[4]);
        await requestsAnswered(run.clock, periods);
        await taken(run.session, "the owed backlog read's closing page answered");
      }
      expect(during.map((added) => added.length)).toEqual([1, 1, 25, 1]);
      const [first, second, burst, fourth] = during as [
        RoleCopyStored[],
        RoleCopyStored[],
        RoleCopyStored[],
        RoleCopyStored[],
      ];
      const kept = burst.slice(0, 17);
      const discarded = burst.slice(17);
      const last = (page: readonly RoleCopyStored[]) => (page.at(-1) as RoleCopyStored).sequence;
      // The owed read's last page, from the head that the fourth page and live copy 4 left, holds
      // no frame.
      const pages: RoleCopyStored[][] = [
        copies.slice(0, 100),
        copies.slice(100, 200),
        [...copies.slice(200), ...first, ...second],
        discarded,
        ...(owed ? [[]] : []),
      ];
      const gap: FrameGap = { form: "scalar", kind: "retention", covered_seq: retained.sequence };
      expect(
        run.reads.pages.slice(owed ? 0 : 1).map((page) => ({
          frames: [...page.frames],
          counted: page.answer.frames,
          last: page.answer.last_seq,
          gaps: page.answer.gaps,
        }))
      ).toEqual(
        pages.map((page, index) => ({
          frames: page.map((copy) => copy.sequence),
          counted: page.length,
          last: index === 4 ? last(fourth) : last(page),
          gaps: index === 1 ? [gap] : [],
        }))
      );
      // The fourth request goes from the head that the third page and the 17 live frames that
      // waited on it left, past that answer's LastSeq and below the last discarded frame. Once the
      // head has passed that frame, only an owed read asks again.
      expect(requests().map(({ request }) => request)).toEqual(
        [
          start,
          last(pages[0] ?? []),
          last(pages[1] ?? []),
          last(kept),
          ...(owed ? [last(fourth)] : []),
        ].map((position) => ({
          request: expect.any(String),
          project: PROJECT,
          role: standIn.role,
          position,
          max_frames: 100,
          max_bytes: 1 << 20,
        }))
      );
      expect(
        startedEarly(
          gate.seen,
          pages.map((page) => page.map((copy) => copy.digest))
        )
      ).toEqual(pages.map(() => []));
      expect(gate.seen.map(({ drops }) => [drops.reserve_full, drops.buffer_full])).toEqual([
        [0, 0],
        [0, 0],
        [8, 0],
        [8, 0],
        ...(owed ? [[8, 0]] : []),
      ]);
      const key = gapDigest(standIn.mailbox, await cluster.mailboxStreamId(), retained.sequence);
      expect(run.log).toEqual([
        ...applied(copies.slice(0, 100)),
        { item: "gap", key, kind: "retention", answer: "applied" },
        ...applied([...copies.slice(100), ...first, ...second, ...burst, ...fourth]),
      ]);
      expect(receiptLog(standIn)).toEqual(
        [...copies, ...during.flat()].map((copy) => ({
          seq: copy.sequence,
          epoch: 1n,
          fate: "sent",
          outcome: "success",
          position: copy.sequence,
        }))
      );
      expect(run.session.counters().roles).toMatchObject({ buffer_full: 0, reserve_full: 8 });
    }

    test("(10, run 1) a role backlog of three pages, 250 copies with a retention gap between pages one and two, is read in pages of 100 frames beside a reserve of 20 in a live buffer of 120 while one live frame of the mailbox comes during each request and 25 during the third: the first three requests go from the position and each answer's LastSeq, each page reaches the host only after its answer, the gap before the first copy above it, and the 8 live frames that found the reserve full reach the host from a fourth page, which reads on past the last of them", async () => {
      await tenBacklog(TEN.pages, "case-ten-pages", false);
    });

    test("(10, run 4) the first run's backlog, retention gap, live frames and reserve discards, with the backlog stored before the hold: the read the hold owes reads it in the first run's pages, from the released head past the last discarded live frame, then sends exactly one more request from that head, whose answer sends no frame above its position, and ends; the host gets each copy and the gap once, in stored order", async () => {
      await tenBacklog(TEN.owed, "case-ten-owed", true);
    });

    test("(10, run 2) the first run's backlog, retention gap and live frame during each request, read within a byte bound of twice the largest role service frame beside the frame bound of 100: the byte bound ends each page before 100 frames, the copy whose frame is the largest role service frame reaches the host from a page that holds it whole, each request goes from the answer's LastSeq, and each page reaches the host only after its answer", async () => {
      const largest = ROLE_SERVICE_FRAME_MAX_BYTES;
      const small = 6_100;
      const standIn = await standInFor(TEN.bytes, "case-ten-bytes");
      const bounds = {
        liveBuffer: { frames: 120, bytes: 3 * largest },
        rolePage: { frames: 100, bytes: 2 * largest, reserve: { frames: 20, bytes: largest } },
      };
      // The claim's handled position is the mailbox's tail, below the copies stored after the
      // claim's read ended.
      const start = standIn.position;
      const live: RoleCopyStored[] = [];
      const gate = answerGate(async (_page, index) => {
        const copy = await copyOfFrame(standIn, `live ${index + 1}`, small);
        live.push(copy);
        await standIn.sendFrame(copy.sequence);
      });
      const run = await begin(TEN.bytes, standIn, { bounds, beforeAnswer: gate.beforeAnswer });
      await holdAndRead(run, standIn);
      gate.bind(run.session, run.started);
      // The 34th copy is the gap between pages one and two, and the 41st the largest frame.
      const stored: RoleCopyStored[] = [];
      for (let index = 0; index < 251; index += 1) {
        const frameBytes = index === 40 ? largest : small;
        stored.push(await copyOfFrame(standIn, `${index + 1}`, frameBytes));
      }
      expect(stored[0]?.predecessor).toBe(start);
      const retained = stored[33] as RoleCopyStored;
      await standIn.expire(retained.sequence, "retention");
      const copies = stored.filter((copy) => copy !== retained);
      const last = (page: readonly RoleCopyStored[]) => (page.at(-1) as RoleCopyStored).sequence;
      await standIn.sendFrame(last(stored));
      const requests = () => run.reads.requests.slice(1);
      await until("every copy's receipt", () => {
        readsInPages(run.session, requests());
        return (
          gate.seen.length === requests().length &&
          run.session.counters().receipts.completed === copies.length + live.length
        );
      });
      // Twice the largest frame, 203,642 bytes, holds 33 frames of 6,100 bytes, or 16 beside the
      // largest. The ninth page holds the last 2 copies and the 8 live ones stored before it was
      // asked; the live one that comes during it needs no page.
      const counts = [33, 17, 33, 33, 33, 33, 33, 33, 10];
      const paged = [...copies, ...live.slice(0, 8)];
      const pages = counts.map((count) => paged.splice(0, count));
      const read = run.reads.pages.slice(1);
      const gap: FrameGap = { form: "scalar", kind: "retention", covered_seq: retained.sequence };
      expect(
        read.map((page) => ({
          frames: [...page.frames],
          last: page.answer.last_seq,
          gaps: page.answer.gaps,
        }))
      ).toEqual(
        pages.map((page, index) => ({
          frames: page.map((copy) => copy.sequence),
          last: index === 0 ? retained.sequence : last(page),
          gaps: index === 0 ? [gap] : [],
        }))
      );
      expect(requests().map(({ request }) => request)).toEqual(
        [start, ...read.slice(0, -1).map((page) => page.answer.last_seq)].map((position) => ({
          request: expect.any(String),
          project: PROJECT,
          role: standIn.role,
          position,
          max_frames: 100,
          max_bytes: 2 * largest,
        }))
      );
      // Each frame is its planned size, short only by the zeros NATS drops from the end of its
      // stored time's fraction: at most a dot and nine digits.
      const planned = (sequence: bigint) => (sequence === stored[40]?.sequence ? largest : small);
      expect(
        read
          .flatMap(({ frames, sizes }) =>
            frames.map((sequence, index) => planned(sequence) - (sizes[index] as number))
          )
          .filter((short) => short < 0 || short > 10)
      ).toEqual([]);
      // Each page holds its frames whole within the byte bound, and the first frame of the next
      // page would have passed it.
      const bytes = read.map((page) => page.bytes);
      expect(bytes).toEqual(read.map((page) => page.sizes.reduce((sum, size) => sum + size, 0)));
      expect(bytes.filter((page) => page > 2 * largest)).toEqual([]);
      expect(
        read
          .slice(1)
          .filter(
            (page, index) => (bytes[index] as number) + (page.sizes[0] as number) <= 2 * largest
          )
      ).toEqual([]);
      expect(
        startedEarly(
          gate.seen,
          pages.map((page) => page.map((copy) => copy.digest))
        )
      ).toEqual(pages.map(() => []));
      const key = gapDigest(standIn.mailbox, await cluster.mailboxStreamId(), retained.sequence);
      expect(run.log).toEqual([
        ...applied(copies.slice(0, 33)),
        { item: "gap", key, kind: "retention", answer: "applied" },
        ...applied([...copies.slice(33), ...live]),
      ]);
      expect(run.session.counters().roles).toMatchObject({ buffer_full: 0, reserve_full: 0 });
    });

    test("(10, run 3) the first run's backlog, retention gap and live frame during each request, with a second page of gap evidence alone: the page of the gap and the 100 expired markers that follow it moves no lease position, the request after it names that page's LastSeq and gets the next page, not the same one, and each page reaches the host only after its answer", async () => {
      const standIn = await standInFor(TEN.markers, "case-ten-markers");
      // The role service decided copies 1 to 100 expired and moved its position past them, and
      // stored their markers, as case 7's marker follows the copy it covers, after the 100 copies of
      // page one.
      const expired = await backlog(standIn, 100);
      const last = (page: readonly StoredRoleItem[]) => (page.at(-1) as StoredRoleItem).sequence;
      standIn.setPosition(last(expired));
      let leaseAtThird: bigint | undefined;
      const live: RoleCopyStored[] = [];
      const gate = answerGate(async (_page, index) => {
        if (index === 2) leaseAtThird = standIn.position;
        const copy = await roleCopy(standIn, `live ${index + 1}`);
        live.push(copy);
        await standIn.sendFrame(copy.sequence);
      });
      const run = await begin(TEN.markers, standIn, {
        bounds: TEN_PAGES,
        beforeAnswer: gate.beforeAnswer,
      });
      await holdAndRead(run, standIn);
      gate.bind(run.session, run.started);
      const copies = await backlog(standIn, 100, 101);
      const retained = await roleCopy(standIn, "201");
      await standIn.expire(retained.sequence, "retention");
      const markers: StoredRoleItem[] = [];
      for (const copy of expired) {
        markers.push(await standIn.storeGapMarker({ kind: "expired", covered: copy.sequence }));
      }
      const after = await backlog(standIn, 50, 202);
      await standIn.sendFrame(last(after));
      const requests = () => run.reads.requests.slice(1);
      await until("every copy's receipt", () => {
        readsInPages(run.session, requests());
        return (
          gate.seen.length === requests().length &&
          run.session.counters().receipts.completed === copies.length + after.length + live.length
        );
      });
      const pages = [copies, markers, [...after, ...live.slice(0, 2)]];
      const gap: FrameGap = { form: "scalar", kind: "retention", covered_seq: retained.sequence };
      expect(
        run.reads.pages.slice(1).map((page) => ({
          frames: [...page.frames],
          last: page.answer.last_seq,
          gaps: page.answer.gaps,
        }))
      ).toEqual(
        pages.map((page, index) => ({
          frames: page.map((item) => item.sequence),
          last: last(page),
          gaps: index === 1 ? [gap] : [],
        }))
      );
      expect(requests().map(({ request }) => request.position)).toEqual([
        last(expired),
        last(copies),
        last(markers),
      ]);
      // When the third request came, no receipt had moved the lease past page one's last copy.
      expect(leaseAtThird !== undefined && leaseAtThird <= last(copies)).toBe(true);
      const identity = await cluster.mailboxStreamId();
      const gaps = [retained, ...expired].map((copy) =>
        gapDigest(standIn.mailbox, identity, copy.sequence)
      );
      expect(
        startedEarly(gate.seen, [
          copies.map((copy) => copy.digest),
          gaps,
          after.map((copy) => copy.digest),
        ])
      ).toEqual([[], [], []]);
      expect(run.log).toEqual([
        ...applied(copies),
        ...gaps.map(
          (key, index): Handed => ({
            item: "gap",
            key,
            kind: index === 0 ? "retention" : "expired",
            answer: "applied",
          })
        ),
        ...applied([...after, ...live]),
      ]);
      expect(receiptLog(standIn)).toEqual(
        [...copies, ...after, ...live].map((copy) => ({
          seq: copy.sequence,
          epoch: 1n,
          fate: "sent",
          outcome: "success",
          position: copy.sequence,
        }))
      );
      expect(standIn.leaseWrites).toBe(copies.length + after.length + live.length);
      expect(run.session.counters().roles).toMatchObject({ buffer_full: 0, reserve_full: 0 });
    });

    test("(10, reserve) live frames that arrive while a page is in flight and find the reserve full are discarded and counted, never a frame of the page: the read is not restarted, and a later page reads them", async () => {
      const standIn = await standInFor(TEN.reserve, "case-ten-reserve");
      // The claim's handled position is the mailbox's tail, below the copies stored after the
      // claim's read ended.
      const start = standIn.position;
      let copies: RoleCopyStored[] = [];
      const copy = (label: number) => copies[label - 1] as RoleCopyStored;
      const bounds = {
        liveBuffer: { frames: 6, bytes: 1 << 20 },
        rolePage: { frames: 4, bytes: 3 << 18, reserve: { frames: 2, bytes: 1 << 18 } },
      };
      // While the first page is in flight, live frames 6, 7 and 8 come after 5, which started the
      // read: 6 takes the reserve's last place, and 7 and 8 find it full.
      const gate = answerGate(async (_page, index) => {
        if (index > 0) return;
        for (const label of [6, 7, 8]) await standIn.sendFrame(copy(label).sequence);
      });
      const run = await begin(TEN.reserve, standIn, { bounds, beforeAnswer: gate.beforeAnswer });
      await holdAndRead(run, standIn);
      gate.bind(run.session, run.started);
      copies = await backlog(standIn, 8);
      expect(copy(1).predecessor).toBe(start);
      await standIn.sendFrame(copy(5).sequence);
      await until("every copy's receipt", () => {
        readsInPages(run.session, run.reads.requests.slice(1));
        return run.session.counters().receipts.completed === copies.length;
      });
      expect(gate.seen[0]).toMatchObject({
        handed: [],
        drops: { reserve_full: 2, buffer_full: 0 },
      });
      const sequences = (labels: readonly number[]) => labels.map((label) => copy(label).sequence);
      expect(run.reads.pages.slice(1).map((page) => [...page.frames])).toEqual([
        sequences([1, 2, 3, 4]),
        sequences([7, 8]),
      ]);
      // The first page was asked once; the second goes on from the head that page and the live
      // frames 5 and 6 it released left.
      expect(run.reads.requests.slice(1).map(({ request }) => request.position)).toEqual([
        copy(1).predecessor,
        copy(6).sequence,
      ]);
      expect(
        run.log.filter((handed) => handed.item === "copy").map((handed) => handed.key)
      ).toEqual(copies.map((stored) => stored.digest));
      expect(run.session.counters().roles).toMatchObject({ reserve_full: 2, buffer_full: 0 });
    });

    test("(10, run 5) the mailbox holds nothing above the hold's position when its owed read is asked, and before the empty answer comes 25 live frames overflow the reserve of 20: the read goes on from the released head past the discarded frames, with no later message, and the host gets each copy once, in stored order", async () => {
      const standIn = await standInFor(TEN.empty, "case-ten-empty");
      const largest = ROLE_SERVICE_FRAME_MAX_BYTES;
      const bounds = {
        liveBuffer: { frames: 120, bytes: 3 * largest },
        rolePage: { frames: 100, bytes: 2 * largest, reserve: { frames: 20, bytes: largest } },
      };
      let copies: RoleCopyStored[] = [];
      // Frames 2 to 21 wait for 1 in the reserve, 22 to 25 find it full, and 1 then lets 1 to 21 go:
      // the head stands at 21, no live frame waits, and only the discarded ones are left to read.
      const gate = answerGate(async (_page, index) => {
        if (index > 0) return;
        copies = await backlog(standIn, 25);
        const [first, ...rest] = copies;
        for (const copy of [...rest, first as RoleCopyStored]) {
          await standIn.sendFrame(copy.sequence);
        }
      });
      const run = await begin(TEN.empty, standIn, { bounds, beforeAnswer: gate.beforeAnswer });
      gate.bind(run.session, run.started);
      hold(run.session, standIn);
      await until(
        "every copy's receipt",
        () => copies.length === 25 && run.session.counters().receipts.completed === copies.length
      );
      expect(gate.seen[0]).toMatchObject({ drops: { reserve_full: 4, buffer_full: 0 } });
      await until("the final empty page", () => run.reads.pages.length === 3);
      await taken(run.session, "the session took the final page's answer");
      expect(
        run.reads.pages.map(({ request, frames }) => ({
          position: request.position,
          frames: [...frames],
        }))
      ).toEqual([
        { position: 0n, frames: [] },
        {
          position: copies[20]?.sequence as bigint,
          frames: copies.slice(21).map((copy) => copy.sequence),
        },
        { position: copies[24]?.sequence as bigint, frames: [] },
      ]);
      expect(run.reads.requests).toHaveLength(3);
      expect(run.log.map((handed) => handed.key)).toEqual(copies.map((copy) => copy.digest));
    });

    test("(10, start) a live buffer smaller than the role page and its reserve, in frames or in bytes, and a byte bound below the largest role service frame each fail the session's start before it dials; a buffer that holds both exactly starts", async () => {
      const largest = ROLE_SERVICE_FRAME_MAX_BYTES;
      const rolePage: RolePageBound = {
        frames: 100,
        bytes: 2 * largest,
        reserve: { frames: 20, bytes: largest },
      };
      const fits: LiveBufferBound = { frames: 120, bytes: 3 * largest };
      const clock = drivenClock(origin);
      const { host } = recording(
        hostStandIn({ directory: hostDirectory(), now: () => clock.now() })
      );
      let dials = 0;
      const start = (liveBuffer: LiveBufferBound, page: RolePageBound) =>
        startNativeSession({
          ...sessionOptions({
            cluster,
            user: TEN.start,
            clock,
            host,
            periods,
            connect: (options) => {
              dials += 1;
              return natsConnect(options);
            },
          }),
          liveBuffer,
          rolePage: page,
        });
      const refusals: readonly (readonly [LiveBufferBound, RolePageBound, string])[] = [
        [
          { ...fits, frames: 119 },
          rolePage,
          "the live buffer holds 119 frames, fewer than the 120 that a role page of 100 and its reserve of 20 need",
        ],
        [
          { ...fits, bytes: 3 * largest - 1 },
          rolePage,
          `the live buffer holds ${3 * largest - 1} bytes, fewer than the ${3 * largest} that a role page of ${2 * largest} and its reserve of ${largest} need`,
        ],
        [
          fits,
          { ...rolePage, bytes: largest - 1 },
          `the role page's byte bound ${largest - 1} is not from the largest role service frame, ${largest}, to ${JSON_SEQUENCE_MAX}`,
        ],
      ];
      for (const [liveBuffer, page, refusal] of refusals) {
        const error = await start(liveBuffer, page).catch((failure: unknown) => failure);
        expect(error).toBeInstanceOf(RangeError);
        expect((error as RangeError).message).toBe(refusal);
      }
      expect(dials).toBe(0);
      sessions.push(await start(fits, rolePage));
      expect(dials).toBe(1);
    });

    test("(10, no stream identity) role frames that frame acceptance's full live buffer discards while the context holds no stream identity are read again: once the reconnect's tail answer gives it one, the role mailbox is read on from its head past the last of them, and copy 20 reaches the host and commits with no later live frame of its mailbox", async () => {
      const standIn = await standInFor(TEN.identity, "case-ten-identity");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      // A page of one frame beside a reserve of one: the live buffer holds two frames.
      const bounds = {
        liveBuffer: { frames: 2, bytes: 1 << 20 },
        rolePage: { frames: 1, bytes: 3 << 18, reserve: { frames: 1, bytes: 1 << 18 } },
      };
      const run = await begin(TEN.identity, standIn, { reconnects: true, bounds });
      const { reads, session } = run;
      // No read of the session's own is under way: no frame but the row's reaches the live buffer
      // while the context holds no identity.
      await requestsAnswered(run.clock, periods);
      // Handled through 10: the hold's read from 10 ends on its first answer.
      await holdAndRead(run, standIn);
      const c20 = await roleCopy(standIn, "20");
      rowDrivesRetries(run.clock);
      const tails = await refuseTails(service, TEN.identity);
      await run.cut();
      await tails.refused();
      // Until a tail answer gives the identity, frame acceptance holds every frame: the third, past
      // its two, makes it discard all three, and the role adapter gets none of them.
      for (const copy of [c10, c20, c20]) await standIn.sendFrame(copy.sequence);
      await taken(session, "the session took the frames");
      expect(session.counters().frames.buffer_full).toBe(3);
      expect(session.counters().roles.buffer_full).toBe(0);
      expect(reads.requests).toHaveLength(1);
      expect(await tails.release(run.clock)).toBe(1);
      await until("receipt 20 completed", () => session.counters().receipts.completed === 1);
      await until("the reconnect's zero-frame role page served", () => reads.pages[2]);
      await requestsAnswered(run.clock, periods);
      await taken(session, "the reconnect's zero-frame role page answered");
      expect(reads.requests.slice(1).map(({ request }) => request.position)).toEqual([
        c10.sequence,
        c20.sequence,
      ]);
      expect(
        reads.pages.slice(1).map(({ request, frames, answer }) => ({
          position: request.position,
          frames: [...frames],
          last: answer.last_seq,
          counted: answer.frames,
          gaps: answer.gaps,
        }))
      ).toEqual([
        {
          position: c10.sequence,
          frames: [c20.sequence],
          last: c20.sequence,
          counted: 1,
          gaps: [],
        },
        { position: c20.sequence, frames: [], last: c20.sequence, counted: 0, gaps: [] },
      ]);
      expect(run.log).toEqual([{ item: "copy", key: c20.digest, answer: "applied" }]);
      expect(receiptLog(standIn)).toEqual([
        { seq: c20.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c20.sequence },
      ]);
    });

    /**
     * Holds that the context's ordered role read sent `sent` requests and asks the next only once
     * the retry interval has passed: the wait is armed, and once the clock stands 1 ms short of its
     * end the wait is still armed and no request more was made. Then the clock moves the last 1 ms
     * and the next request goes out.
     */
    async function readsAgainAfterTheInterval(
      run: { readonly clock: DrivenClock; readonly reads: RoleReadStandIn },
      sent: number
    ): Promise<void> {
      const { clock, reads } = run;
      // The row times this retry itself.
      rowDrivesRetries(clock);
      const ms = periods.unavailableRetryMs;
      await until(
        "the read's retry armed on the injected clock",
        () =>
          reads.requests.length > sent ||
          clock.pending().some((timer) => timer.ms === ms && timer.dueAt === clock.now() + ms)
      );
      expect(reads.requests).toHaveLength(sent);
      clock.advance(ms - 1);
      expect(clock.pending()).toContainEqual({ dueAt: clock.now() + 1, ms });
      expect(reads.requests).toHaveLength(sent);
      clock.advance(1);
      await until("the read asked again", () => reads.requests.length > sent);
    }

    test("(11) after a full live buffer discarded its waiting frames, each page's first frame is copy 30, past the tail 20 the read started from, and its predecessor 20's gap is held back through two answers: each next request names the released head 10, below the answer's LastSeq 30, and goes out only after the retry interval; the read goes on while the head is below 30, and the gap for 20, then 30, reach the host once, after the third answer brings the gap", async () => {
      const standIn = await standInFor(ELEVEN, "case-eleven");
      // The holder handled 9 and 10, whose frames the role service sends again after a reconnect.
      const c9 = await roleCopy(standIn, "9");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      // A page of one frame beside a reserve of one: the live buffer holds two frames.
      const bounds = {
        liveBuffer: { frames: 2, bytes: 1 << 20 },
        rolePage: { frames: 1, bytes: 3 << 18, reserve: { frames: 1, bytes: 1 << 18 } },
      };
      // The first page's answer waits until the read after the full buffer is asked.
      const first = Promise.withResolvers<void>();
      const gate = answerGate(async (_page, index) => {
        if (index === 0) await first.promise;
      });
      // The copy whose predecessor's evidence is held back is 30, set once it is stored.
      const withhold = { copy: 0n, answers: 2 };
      const run = await begin(ELEVEN, standIn, {
        reconnects: true,
        bounds,
        beforeAnswer: gate.beforeAnswer,
        withhold,
      });
      const { reads, session } = run;
      await holdAndRead(run, standIn);
      gate.bind(run.session, run.started);
      const c20 = await roleCopy(standIn, "20");
      const c30 = await roleCopy(standIn, "30");
      expect(c30.predecessor).toBe(c20.sequence);
      withhold.copy = c30.sequence;
      // A claim at the same pair puts copy 20 at the expiry floor, so it waits for its gap evidence.
      session.holdRole(
        standIn.role,
        JSON.stringify(
          grantedRoleClaim(standIn, ELEVEN.sid, PRESENCE.clientInstanceId ?? "", PAIR, c20.sequence)
        )
      );
      // Live 20 waits on the floor, and the first page from 10 brings 20 alone, with no gap for it.
      // 20 expires only then, so no page before the drop sends 30.
      await standIn.sendFrame(c20.sequence);
      await until("the first page served", () => reads.pages.length === 2);
      await taken(session, "the session took the first page's frame");
      await standIn.expire(c20.sequence, "expired");
      // The drop ends the first page unanswered, and live 20 still waits. The role service sends 9
      // and 10 again while the reconnect's tail check gets no answer that gives the identity, so
      // they wait for the next one, which hands the paused role adapter both: three frames, past the
      // live buffer's two.
      // The row counts the tail checks the service answers `unavailable`.
      rowDrivesRetries(run.clock);
      const tails = await refuseTails(service, ELEVEN);
      await run.cut();
      await tails.refused();
      for (const copy of [c9, c10]) await standIn.sendFrame(copy.sequence);
      await taken(session, "the session took the frames sent again");
      expect(await tails.release(run.clock)).toBe(1);
      await until("the read after the full buffer", () => reads.requests.length === 3);
      expect(session.counters().roles).toMatchObject({ buffer_full: 3, reserve_full: 0 });
      expect(session.counters().frames.buffer_full).toBe(0);
      first.resolve();
      // No live frame waits, and each answer that holds back the gap leaves 30 waiting: the read is
      // asked again from the released head after the interval. The hold's read is the first
      // request, which no count below takes.
      for (const sent of [2, 3]) {
        await readsAgainAfterTheInterval(run, sent + 1);
        expect(reads.requests.slice(1, sent + 2).map(({ request }) => request.position)).toEqual(
          Array.from({ length: sent + 1 }, () => c10.sequence)
        );
      }
      await until("receipt 30 completed", () => session.counters().receipts.completed === 1);
      await until("the reconnect read's closing zero-frame page served", () => reads.pages[5]);
      await reads.flush();
      await taken(session, "the reconnect read's closing zero-frame page answered");
      const gap20: FrameGap = { form: "scalar", kind: "expired", covered_seq: c20.sequence };
      expect(
        reads.pages.slice(1).map((page) => ({
          frames: [...page.frames],
          counted: page.answer.frames,
          last: page.answer.last_seq,
          gaps: page.answer.gaps,
          withheld: page.withheld,
        }))
      ).toEqual([
        { frames: [c20.sequence], counted: 1, last: c20.sequence, gaps: [], withheld: [] },
        { frames: [c30.sequence], counted: 1, last: c30.sequence, gaps: [], withheld: [gap20] },
        { frames: [c30.sequence], counted: 1, last: c30.sequence, gaps: [], withheld: [gap20] },
        { frames: [c30.sequence], counted: 1, last: c30.sequence, gaps: [gap20], withheld: [] },
        { frames: [], counted: 0, last: c30.sequence, gaps: [], withheld: [] },
      ]);
      expect(reads.requests.slice(1).map(({ request }) => request.position)).toEqual([
        c10.sequence,
        c10.sequence,
        c10.sequence,
        c10.sequence,
        c30.sequence,
      ]);
      expect(gate.seen).toHaveLength(5);
      expect(gate.seen.slice(0, 4).map(({ handed }) => handed)).toEqual([[], [], [], []]);
      const key = gapDigest(standIn.mailbox, await cluster.mailboxStreamId(), c20.sequence);
      expect(run.log).toEqual([
        { item: "gap", key, kind: "expired", answer: "applied" },
        { item: "copy", key: c30.digest, answer: "applied" },
      ]);
      const record = run.record.record().sessions[ELEVEN.sid];
      expect(Object.keys(record?.copies ?? {})).toEqual([c30.digest]);
      expect(Object.keys(record?.gaps ?? {})).toEqual([key]);
      expect(receiptLog(standIn)).toEqual([
        { seq: c30.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c30.sequence },
      ]);
    });

    test("(12) a hold at a new pair reads the mailbox from the claim's handled position 10 with no host call and no live frame: copy 20, stored after 10 before the context subscribed and followed by nothing, reaches the host once and its receipt commits; a hold again at the same pair with the same projects reads nothing, and one at the same pair that names one more project reads that project's mailbox alone", async () => {
      const user = TWELVE.first;
      const standIn = await standInFor(user, "case-twelve");
      const other = await standInFor(user, "case-twelve", OTHER_PROJECT);
      const c10 = await roleCopy(standIn, "10");
      const c20 = await roleCopy(standIn, "20");
      standIn.setPosition(c10.sequence);
      const run = await begin(user, standIn, { more: [other] });
      hold(run.session, standIn);
      await until("receipt 20 completed", () => run.session.counters().receipts.completed === 1);
      await until("the read's second page served", () => run.reads.pages.length === 2);
      await taken(run.session, "the session took the second page's answer");
      // One read: its first page, from 10, brings 20, and the next, from 20, brings nothing.
      expect(
        run.reads.pages.map(({ request, frames }) => ({
          project: request.project,
          position: request.position,
          frames: [...frames],
        }))
      ).toEqual([
        { project: PROJECT, position: c10.sequence, frames: [c20.sequence] },
        { project: PROJECT, position: c20.sequence, frames: [] },
      ]);
      expect(run.log).toEqual([{ item: "copy", key: c20.digest, answer: "applied" }]);
      expect(receiptLog(standIn)).toEqual([
        { seq: c20.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c20.sequence },
      ]);
      // The session sends its requests in order, so a read the hold with the same projects asked
      // would come before the one the hold naming one more project asks.
      const before = run.reads.requests.length;
      hold(run.session, standIn);
      const claim = grantedRoleClaim(standIn, user.sid, PRESENCE.clientInstanceId ?? "");
      const added = grantedRoleClaim(other, user.sid, PRESENCE.clientInstanceId ?? "");
      run.session.holdRole(
        standIn.role,
        JSON.stringify({ ...claim, projects: { ...claim.projects, ...added.projects } })
      );
      await until("the newly named project's read served", () =>
        run.reads.pages.some(({ request }) => request.project === OTHER_PROJECT)
      );
      expect(
        run.reads.requests.slice(before).map(({ request }) => [request.project, request.position])
      ).toEqual([[OTHER_PROJECT, other.position]]);
    });

    test("(12, newer pair) a mailbox held at an older pair whose read has ended is read again at a newer pair's hold, from that claim's handled position 10: copy 20, stored after 10, pushed to no context and followed by nothing, reaches the host once, and its receipt commits at the newer pair", async () => {
      const user = TWELVE.newer;
      const standIn = await standInFor(user, "case-twelve-newer");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      const run = await begin(user, standIn);
      await holdAndRead(run, standIn);
      const newer: RoleEpochPair = { holder_generation: 1n, holder_epoch: 2n };
      standIn.setLease({ kind: "held", sid: user.sid, ctx: user.ctx, generation: 1n, epoch: 2n });
      const c20 = await roleCopy(standIn, "20");
      const before = run.reads.requests.length;
      hold(run.session, standIn, newer);
      await until("receipt 20 completed", () => run.session.counters().receipts.completed === 1);
      expect(run.reads.requests.slice(before)[0]?.request.position).toBe(c10.sequence);
      expect(run.log).toEqual([{ item: "copy", key: c20.digest, answer: "applied" }]);
      expect(receiptLog(standIn)).toEqual([
        { seq: c20.sequence, epoch: 2n, fate: "sent", outcome: "success", position: c20.sequence },
      ]);
    });

    /** The answer of a page that found nothing above the position `asked` names. */
    function nothingAbove(identity: string, asked: RoleCatchupRequest): string {
      return encodeRoleCatchupAnswer(
        {
          request: asked.request,
          mailbox_stream_id: identity,
          last_seq: asked.position,
          frames: 0,
          gaps: [],
        },
        asked
      );
    }

    /** Stores copies no session reads until ENVOY_MAILBOXES' sequence reaches `position`. */
    async function fillThrough(position: bigint): Promise<void> {
      for (let last = 0n; last < position; ) {
        last = BigInt((await storeCopy(cluster, harness, FILLER, { label: "filler" })).seq);
      }
    }

    for (const instance of GRANT_INSTANCES) {
      test(`(14, granted ${instance === "" ? "to a holder with no client instance" : "to a client instance"}) each grant of the shared vectors holds its role: each project it names is read from its handled position under its pair, and one that names none holds its pair`, async () => {
        const identity = await cluster.mailboxStreamId();
        const standIn = await standInFor(FOURTEEN, "case-fourteen-granted");
        const run = await begin(FOURTEEN, standIn, {
          presence: presenceAt(instance),
          rawAnswer: (_, asked) => nothingAbove(identity, asked),
        });
        const grants = GRANTS.filter(({ grant }) => grant.holder.client_instance_id === instance);
        for (const [index, { name, json, grant }] of grants.entries()) {
          const role = `case-fourteen-granted-${index}`;
          const pair = pairOf(grant);
          const projects = Object.entries(grant.projects);
          const older = run.session.counters().roles.older_claim;
          run.session.holdRole(role, json);
          await until(
            `the reads of ${name}`,
            () =>
              run.reads.requests.filter(({ request }) => request.role === role).length ===
              projects.length
          );
          expect(
            run.reads.requests
              .filter(({ request }) => request.role === role)
              .map(({ request }) => [request.project, request.position])
              .sort()
          ).toEqual(
            projects.map(([project, held]) => [project, BigInt(held.handled_position)]).sort()
          );
          for (const [project] of projects) {
            expect(run.session.roleReceiptQueue(project, role)?.pair).toEqual(pair);
          }
          if (projects.length > 0) continue;
          run.session.holdRole(
            role,
            JSON.stringify({ ...grant, holder_generation: 0, holder_epoch: 1 })
          );
          expect(run.session.counters().roles.older_claim).toBe(older + 1);
        }
      });
    }

    test("(14, held) no answer of the shared vectors but a grant to the holder itself changes a held role: while one of its copies is with the host and another's receipt is owed, each leaves the mailbox, its pair and its receipts as they are, reads nothing and sends no receipt, and both receipts then commit", async () => {
      const { json, grant } = oneProjectGrant();
      const position = BigInt(grant.projects[PROJECT]?.handled_position ?? 0);
      const standIn = await standInFor(FOURTEEN, "case-fourteen-held");
      await fillThrough(position);
      standIn.setPosition(position);
      const owed = await roleCopy(standIn, "its receipt owed");
      const held = await roleCopy(standIn, "with the host");
      const call = Promise.withResolvers<void>();
      const run = await begin(FOURTEEN, standIn, {
        presence: presenceAt(""),
        more: [await standInFor(FOURTEEN, "case-fourteen-next")],
        beforeHandle: async ({ publicationDigest: digest }) => {
          if (digest === held.digest) await call.promise;
        },
      });
      const { session } = run;
      standIn.retryNext(RETRY_MS);
      session.holdRole(standIn.role, json);
      await until("the first receipt's retry", () => session.counters().receipts.retried === 1);
      await until("the second copy with the host", () => run.started.includes(held.digest));
      await taken(session, "the session took the hold's read's answer");
      const queue = session.roleReceiptQueue(PROJECT, standIn.role);
      expect(queue).toMatchObject({ pair: PAIR, pending: owed.sequence, ended: false });
      const asked = run.reads.requests.length;
      for (const vector of CLAIM_ANSWERS) {
        const { name, decoded } = vector;
        const body = claimBody(vector);
        if (decoded?.outcome === "granted" && decoded.holder.client_instance_id === "") continue;
        if (decoded === undefined) {
          expect(() => session.holdRole(standIn.role, body), name).toThrow();
        } else {
          session.holdRole(standIn.role, body);
        }
        expect([name, session.roleReceiptQueue(PROJECT, standIn.role)]).toEqual([name, queue]);
      }
      expect(session.counters().roles).toMatchObject({
        not_granted: NO_GRANTS.length,
        other_holder: OTHER_INSTANCES,
      });
      // A role granted now is read next, so no answer before it asked for a read.
      session.holdRole("case-fourteen-next", json);
      await until("the next role's read", () => run.reads.requests.length > asked);
      expect(run.reads.requests.slice(asked).map(({ request }) => request.role)).toEqual([
        "case-fourteen-next",
      ]);
      expect(standIn.receipts).toHaveLength(1);
      call.resolve();
      await until("the second receipt queued", () => queued(session, standIn, held.sequence));
      run.clock.advance(RETRY_MS);
      await until("both receipts completed", () => session.counters().receipts.completed === 2);
      expect(receiptLog(standIn).map(({ seq, outcome }) => [seq, outcome])).toEqual([
        [owed.sequence, "retry"],
        [owed.sequence, "success"],
        [held.sequence, "success"],
      ]);
      expect(run.log.map(({ key, answer }) => [key, answer])).toEqual([
        [owed.digest, "applied"],
        [held.digest, "applied"],
      ]);
    });

    test("(14, start) a start whose roles include every answer of the shared vectors that grants this holder nothing starts, holds the granted role and nothing of the others", async () => {
      const { json, grant } = oneProjectGrant();
      const position = BigInt(grant.projects[PROJECT]?.handled_position ?? 0);
      const standIn = await standInFor(FOURTEEN, "case-fourteen-start");
      await fillThrough(position);
      standIn.setPosition(position);
      const copy = await roleCopy(standIn, "the granted role's");
      const others = NOT_HELD.map(({ json: claimAnswer }, index) => ({
        role: `case-fourteen-start-${index}`,
        claimAnswer,
      }));
      const [first, ...rest] = others;
      const run = await begin(FOURTEEN, standIn, {
        presence: presenceAt(""),
        startRoles: [
          first as ClaimedRole,
          { role: standIn.role, claimAnswer: new TextEncoder().encode(json) },
          ...rest,
        ],
      });
      await until(
        "the granted role's receipt",
        () => run.session.counters().receipts.completed === 1
      );
      expect(run.log).toEqual([{ item: "copy", key: copy.digest, answer: "applied" }]);
      await until("the owed read's end", () => run.reads.pages.at(-1)?.frames.length === 0);
      await taken(run.session, "the session took the owed read's last answer");
      expect(new Set(run.reads.requests.map(({ request }) => request.role))).toEqual(
        new Set([standIn.role])
      );
      for (const { role } of others) {
        expect(run.session.roleReceiptQueue(PROJECT, role)).toBeUndefined();
      }
      expect(run.session.counters().roles).toMatchObject({
        not_granted: NO_GRANTS.length,
        other_holder: OTHER_INSTANCES,
      });
    });

    for (const instance of GRANT_INSTANCES) {
      const holder = instance === "" ? "a holder with no client instance" : "a client instance";
      const to = instance === "" ? "unnamed" : "instance";
      const grants = GRANTS.filter(({ grant }) => grant.holder.client_instance_id === instance);

      test(`(14, granted again to ${holder}) each grant of the shared vectors given while the role is held with one copy with the host and another's receipt owed: at a newer pair it holds the role anew, reads each project from its handled position and ends the earlier pair's receipts; at the held pair or an older one the mailbox, its pair and its receipts stay, nothing is read, and both receipts commit`, async () => {
        const { json: heldBy, position } = oneProjectGrantTo(instance);
        const cases = [];
        for (const [index, vector] of grants.entries()) {
          const role = `case-fourteen-again-${to}-${index}`;
          const standIn = await standInFor(FOURTEEN, role);
          standIn.setPosition(position);
          const others = Object.keys(vector.grant.projects).filter((each) => each !== PROJECT);
          cases.push({
            ...vector,
            standIn,
            others: await Promise.all(others.map((each) => standInFor(FOURTEEN, role, each))),
          });
        }
        const last = await standInFor(FOURTEEN, `case-fourteen-again-${to}-last`);
        const calls = new Map<string, Promise<void>>();
        const run = await begin(FOURTEEN, last, {
          presence: presenceAt(instance),
          more: cases.flatMap(({ standIn, others }) => [standIn, ...others]),
          beforeHandle: async (copy) => calls.get(copy.publicationDigest),
        });
        await fillThrough(position);
        const { clock, session } = run;
        const readsOf = (role: string) =>
          run.reads.requests
            .filter(({ request }) => request.role === role)
            .map(({ request }) => [request.project, request.position]);
        const wanted = [];
        for (const { name, json, grant, standIn } of cases) {
          const { role } = standIn;
          const owed = await roleCopy(standIn, "its receipt owed");
          const shown = await roleCopy(standIn, "with the host");
          const call = Promise.withResolvers<void>();
          calls.set(shown.digest, call.promise);
          const { retried, completed, ended } = session.counters().receipts;
          const older = session.counters().roles.older_claim;
          standIn.retryNext(RETRY_MS);
          session.holdRole(role, heldBy);
          await until(
            "the first receipt's retry",
            () => session.counters().receipts.retried === retried + 1
          );
          await until("the second copy with the host", () => run.started.includes(shown.digest));
          await until(
            "the hold's read's last page served",
            () => run.reads.pages.filter(({ request }) => request.role === role).length === 2
          );
          await taken(session, "the session took the hold's read's last answer");
          const queue = session.roleReceiptQueue(PROJECT, role);
          expect(queue).toEqual({
            pair: PAIR,
            pending: owed.sequence,
            queued: [],
            ended: false,
          });

          session.holdRole(role, json);
          const pair = pairOf(grant);
          const order =
            pair.holder_generation - PAIR.holder_generation ||
            pair.holder_epoch - PAIR.holder_epoch;
          const anew =
            grant.projects[PROJECT] === undefined ? undefined : { pair, queued: [], ended: false };
          expect([name, session.roleReceiptQueue(PROJECT, role)]).toEqual([
            name,
            order > 0n ? anew : queue,
          ]);
          expect(session.counters().roles.older_claim).toBe(older + (order < 0n ? 1 : 0));
          // The mailboxes of a grant are read in turn after the one read last, so in no fixed order.
          const reads = [
            [PROJECT, position],
            [PROJECT, shown.sequence],
            ...(order > 0n
              ? Object.entries(grant.projects).map(([project, held]) => [
                  project,
                  BigInt(held.handled_position),
                ])
              : []),
          ];
          await until(`the reads of ${name}`, () => readsOf(role).length === reads.length);
          call.resolve();
          if (order > 0n) {
            await until(
              "both receipts of the earlier pair ended",
              () => session.counters().receipts.ended === ended + 2
            );
            clock.advance(RETRY_MS);
          } else {
            await until("the second receipt queued", () =>
              queued(session, standIn, shown.sequence)
            );
            clock.advance(RETRY_MS);
            await until(
              "both receipts committed",
              () => session.counters().receipts.completed === completed + 2
            );
          }
          const committed = [owed, shown].map(({ sequence }) => [sequence, 1n, "success" as const]);
          wanted.push({
            name,
            reads: reads.sort(),
            receipts: [[owed.sequence, 1n, "retry" as const], ...(order > 0n ? [] : committed)],
            handed: [owed, shown].map(({ digest }) => [digest, "applied"]),
          });
        }
        // The session sends its requests in order, so whatever a grant above asked or sent too much
        // comes before this read is served.
        session.holdRole(last.role, heldBy);
        await until("the last role's read", () => readsOf(last.role).length > 0);
        expect(
          cases.map(({ name, standIn }, index) => ({
            name,
            reads: readsOf(standIn.role).sort(),
            receipts: receiptLog(standIn)
              .filter(({ fate }) => fate !== undefined)
              .map(({ seq, epoch, outcome }) => [seq, epoch, outcome]),
            handed: run.log.slice(2 * index, 2 * index + 2).map(({ key, answer }) => [key, answer]),
          }))
        ).toEqual(wanted);
        expect(run.log).toHaveLength(2 * cases.length);
      });

      test(`(14, start, granted to ${holder}) a start whose roles include each grant of the shared vectors beside a granted role holds every one of them: each project is read from its handled position under its grant's pair, one that names no project holds its pair, and the role beside them gets its copy`, async () => {
        const { json: heldBy, position } = oneProjectGrantTo(instance);
        const standIn = await standInFor(FOURTEEN, `case-fourteen-start-beside-${to}`);
        await fillThrough(position);
        standIn.setPosition(position);
        const copy = await roleCopy(standIn, "the role beside them's");
        const identity = await cluster.mailboxStreamId();
        const roles = grants.map((vector, index) => ({
          ...vector,
          role: `case-fourteen-start-${to}-${index}`,
        }));
        const [first, ...rest] = roles.map(({ role, json: claimAnswer }) => ({
          role,
          claimAnswer,
        }));
        const run = await begin(FOURTEEN, standIn, {
          presence: presenceAt(instance),
          startRoles: [first as ClaimedRole, { role: standIn.role, claimAnswer: heldBy }, ...rest],
          rawAnswer: (_, asked) =>
            asked.role === standIn.role ? undefined : nothingAbove(identity, asked),
        });
        const { session } = run;
        const wanted = [
          [standIn.role, PROJECT, position],
          [standIn.role, PROJECT, copy.sequence],
          ...roles.flatMap(({ role, grant }) =>
            Object.entries(grant.projects).map(([project, held]) => [
              role,
              project,
              BigInt(held.handled_position),
            ])
          ),
        ];
        await until("the granted copy's receipt", () => standIn.position === copy.sequence);
        await until("every read asked", () => run.reads.requests.length >= wanted.length);
        await requestsAnswered(run.clock, periods);
        await taken(session, "the session took the last read's answer");
        expect(
          run.reads.requests
            .map(({ request }) => [request.role, request.project, request.position])
            .sort()
        ).toEqual(wanted.sort());
        for (const { name, role, grant } of roles) {
          const pair = pairOf(grant);
          for (const project of Object.keys(grant.projects)) {
            expect([name, session.roleReceiptQueue(project, role)]).toEqual([
              name,
              { pair, queued: [], ended: false },
            ]);
          }
          // A grant at the lowest pair there is changes nothing where the start holds a later one.
          const older = session.counters().roles.older_claim;
          const lowest = { ...grant, holder_generation: 0, holder_epoch: 1 };
          session.holdRole(role, JSON.stringify(lowest));
          expect([name, session.counters().roles.older_claim]).toEqual([
            name,
            older + (samePair(pair, pairOf(lowest)) ? 0 : 1),
          ]);
        }
        expect(run.log).toEqual(applied([copy]));
        expect(session.counters().roles).toMatchObject({ not_granted: 0, other_holder: 0 });
      });
    }

    test("(14, other session) a grant of the shared vectors holds nothing for a session it does not name, at the start or later, and keeps the session's own role from neither", async () => {
      const standIn = await standInFor(FOURTEEN_OTHER, "case-fourteen-other");
      const run = await begin(FOURTEEN_OTHER, standIn, {
        presence: presenceAt(""),
        startRoles: [
          ...GRANTS.map(({ json: claimAnswer }, index) => ({
            role: `case-fourteen-other-${index}`,
            claimAnswer,
          })),
          {
            role: standIn.role,
            claimAnswer: JSON.stringify(grantedRoleClaim(standIn, FOURTEEN_OTHER.sid, "")),
          },
        ],
      });
      await until("the own role's read", () => run.reads.pages.length === 1);
      const queue = run.session.roleReceiptQueue(PROJECT, standIn.role);
      expect(queue?.pair).toEqual(PAIR);
      for (const [index, { json }] of GRANTS.entries()) {
        run.session.holdRole(standIn.role, json);
        run.session.holdRole(`case-fourteen-other-${index}`, json);
        expect(run.session.roleReceiptQueue(PROJECT, standIn.role)).toEqual(queue);
        expect(
          run.session.roleReceiptQueue(PROJECT, `case-fourteen-other-${index}`)
        ).toBeUndefined();
      }
      await taken(run.session, "the session took the own role's read's answer");
      expect(new Set(run.reads.requests.map(({ request }) => request.role))).toEqual(
        new Set([standIn.role])
      );
      expect(run.session.counters().roles.other_holder).toBe(3 * GRANTS.length);
    });

    test("(13) a change of scope while the old context holds the role mailbox with copy 30 with its host and receipt 20 owed: the new context takes the claim of its start options at once and reads its own mailbox and the claim's other project, but sends no read and writes no receipt of the held mailbox, its clock past any retry, until receipts 20 and 30 are durable from the old context; it then reads that mailbox from the claim's handled position 10, and the old context retires only once it has handed the mailbox over", async () => {
      const standIn = await standInFor(THIRTEEN_OLD, "case-thirteen");
      // The other project's lease names the new context, whose claim alone names it.
      const other = await standInFor(THIRTEEN_NEW, "case-thirteen", OTHER_PROJECT);
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      // The host's handling of 30 waits until the row lets it go on.
      const thirty = Promise.withResolvers<void>();
      let c30: RoleCopyStored | undefined;
      const run = await begin(THIRTEEN_OLD, standIn, {
        more: [other],
        beforeHandle: async (copy) => {
          if (copy.publicationDigest === c30?.digest) await thirty.promise;
        },
      });
      await holdAndRead(run, standIn);
      const c20 = await roleCopy(standIn, "20");
      c30 = await roleCopy(standIn, "30");
      // Receipt 20 stays undecided until the row releases it.
      standIn.holdNext();
      await standIn.sendFrame(c20.sequence);
      await until("receipt 20 held", () => standIn.receipts.length === 1);
      await standIn.sendFrame(c30.sequence);
      await until("copy 30 with the host", () => run.started.includes(c30?.digest ?? ""));
      /** The new context's pages of the other project, its reads of the held mailbox, and the
       *  held mailbox's receipts, in the order they arrived. */
      const otherPages = () =>
        run.reads.pages.filter(
          ({ ctx, request }) => ctx === THIRTEEN_NEW.ctx && request.project === OTHER_PROJECT
        );
      const heldReads = () =>
        run.reads.requests.filter(
          ({ ctx, request }) => ctx === THIRTEEN_NEW.ctx && request.project === PROJECT
        );
      const receipts = () => standIn.receipts.filter(({ request }) => request?.project === PROJECT);
      // The new context runs on a clock of its own, so the row moves it alone.
      const clock = drivenClock(origin);
      const claim = grantedRoleClaim(standIn, THIRTEEN_OLD.sid, PRESENCE.clientInstanceId ?? "");
      const added = grantedRoleClaim(other, THIRTEEN_OLD.sid, PRESENCE.clientInstanceId ?? "");
      const changing = changeNativeScope(
        run.session,
        sessionOptions({
          cluster,
          user: THIRTEEN_NEW,
          token: THIRTEEN_TOKEN,
          clock,
          host: run.host,
          periods,
          roles: [
            {
              role: standIn.role,
              claimAnswer: JSON.stringify({
                ...claim,
                projects: { ...claim.projects, ...added.projects },
              }),
            },
          ],
        })
      );
      await until("the new context registered", () =>
        service.requestsOf("register", THIRTEEN_NEW).some(({ answer }) => answer !== undefined)
      );
      thirty.resolve();
      const change = await settled("the change of scope", changing);
      sessions.push(change.context);
      expect(change.context.roleReceiptQueue(PROJECT, standIn.role)).toEqual({
        pair: PAIR,
        queued: [],
        ended: false,
      });
      expect(run.session.roleReceiptQueue(PROJECT, standIn.role)).toEqual({
        pair: PAIR,
        pending: c20.sequence,
        queued: [c30.sequence],
        ended: false,
      });
      // The new context asks one page at a time, and the held mailbox's turn comes before the
      // other project's: a read of the held mailbox would have been asked, and served, before the
      // other project's read from its handled position was asked.
      await until("the other project's read served", () => otherPages().length === 1);
      expect(heldReads()).toEqual([]);
      // Once the new context's clock has passed any retry it could take, a live copy of the other
      // project that waits on its predecessor has that mailbox read again, which waits on any read
      // a retry asked.
      await requestsAnswered(clock, periods);
      clock.advance(periods.unavailableRetryMs);
      const o1 = await roleCopy(other, "o1");
      const o2 = await roleCopy(other, "o2");
      await other.sendFrame(o2.sequence);
      await until("the other project's second read served", () => otherPages().length === 2);
      expect(otherPages().map(({ frames }) => [...frames])).toEqual([
        [],
        [o1.sequence, o2.sequence],
      ]);
      expect(heldReads()).toEqual([]);
      expect(receipts().filter(({ ctx }) => ctx === THIRTEEN_NEW.ctx)).toEqual([]);
      expect(service.requestsOf("retire", THIRTEEN_OLD)).toEqual([]);
      expect(standIn.releaseHeld()).toBe(1);
      await until(
        "the new context's receipts of 20 and 30",
        () => receipts().filter(({ ctx }) => ctx === THIRTEEN_NEW.ctx).length === 2
      );
      const retirement = await settled("the old context's retirement", change.retirement);
      expect(retirement.retired).toBe(true);
      expect(heldReads()[0]?.request.position).toBe(c10.sequence);
      expect(
        receipts().map(({ ctx, request, answer }) => ({
          ctx,
          seq: request?.receipt_seq,
          outcome: answer?.outcome,
        }))
      ).toEqual([
        { ctx: THIRTEEN_OLD.ctx, seq: c20.sequence, outcome: "success" },
        { ctx: THIRTEEN_OLD.ctx, seq: c30.sequence, outcome: "success" },
        { ctx: THIRTEEN_NEW.ctx, seq: c20.sequence, outcome: "success" },
        { ctx: THIRTEEN_NEW.ctx, seq: c30.sequence, outcome: "success" },
      ]);
      expect(
        run.log
          .filter(({ key }) => key === c20.digest || key === c30.digest)
          .map(({ key, answer }) => [key, answer])
      ).toEqual([
        [c20.digest, "applied"],
        [c30.digest, "applied"],
        [c20.digest, "already-applied"],
        [c30.digest, "already-applied"],
      ]);
    });

    test("(13, failed start) a change of scope whose new context cannot dial, while the old context holds the role mailbox, leaves the old context working it: of copies 20 and 30 stored after, 30 alone comes live and waits, the read from 10 brings both to the host and their receipts commit; a change of scope again, whose new context dials, takes the mailbox over and reads it from the handled position 30, and the old context retires and closes", async () => {
      const standIn = await standInFor(THIRTEEN_FAILED_OLD, "case-thirteen-failed");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      const run = await begin(THIRTEEN_FAILED_OLD, standIn);
      await holdAndRead(run, standIn);
      /** The new context's start options, holding the role mailbox as the role service grants it
       *  now; with `dials` false, each of its dials is refused. */
      const scopeTo = (dials: boolean) =>
        sessionOptions({
          cluster,
          user: THIRTEEN_FAILED_NEW,
          token: THIRTEEN_TOKEN,
          clock: drivenClock(origin),
          host: run.host,
          periods,
          roles: [
            {
              role: standIn.role,
              claimAnswer: JSON.stringify(
                grantedRoleClaim(standIn, THIRTEEN_FAILED_OLD.sid, PRESENCE.clientInstanceId ?? "")
              ),
            },
          ],
          ...(dials
            ? {}
            : { connect: () => Promise.reject(new Error("the new context cannot dial")) }),
        });
      const failed = await changeNativeScope(run.session, scopeTo(false)).then(
        () => undefined,
        (error: unknown) => error
      );
      expect(failed).toBeInstanceOf(Error);
      const c20 = await roleCopy(standIn, "20");
      const c30 = await roleCopy(standIn, "30");
      await standIn.sendFrame(c30.sequence);
      await until("receipts 20 and 30", () => run.session.counters().receipts.completed === 2);
      expect(run.reads.requests.slice(1).map(({ request }) => request.position)).toEqual([
        c10.sequence,
      ]);
      expect(run.log).toEqual(applied([c20, c30]));
      expect(receiptLog(standIn)).toEqual(
        [c20, c30].map((copy) => ({
          seq: copy.sequence,
          epoch: 1n,
          fate: "sent",
          outcome: "success",
          position: copy.sequence,
        }))
      );
      const change = await settled(
        "the change of scope again",
        changeNativeScope(run.session, scopeTo(true))
      );
      sessions.push(change.context);
      const retirement = await settled("the old context's retirement", change.retirement);
      expect(retirement.retired).toBe(true);
      expect(await settled("the old context closed", run.session.ended)).toEqual({
        reason: "ended",
      });
      const read = await until("the new context's read served", () =>
        run.reads.pages.find(({ ctx }) => ctx === THIRTEEN_FAILED_NEW.ctx)
      );
      expect([read.request.position, read.frames]).toEqual([c30.sequence, []]);
    });

    type Run = Awaited<ReturnType<typeof begin>>;

    /** The requests that waited for their answers when the row's last change began. */
    let owed = 0;

    /** A change of the session of `from` to context `to` of `token`, on `run`'s clock and host. */
    function changeTo(
      run: Run,
      from: NativeSession,
      to: NativeSessionUser,
      options: {
        readonly token?: TokenAnswer;
        readonly roles?: readonly ClaimedRole[];
        readonly connect?: (options: ConnectionOptions) => Promise<NatsConnection>;
      } = {}
    ) {
      owed = requestsWaiting(run.clock, periods);
      return changeNativeScope(
        from,
        sessionOptions({
          cluster,
          user: to,
          token: options.token ?? THIRTEEN_TOKEN,
          clock: run.clock,
          host: run.host,
          periods,
          ...(options.roles === undefined ? {} : { roles: options.roles }),
          ...(options.connect === undefined ? {} : { connect: options.connect }),
        })
      ).then((change) => {
        sessions.push(change.context);
        return change;
      });
    }

    /** Waits until `user`'s context on `run`'s clock is registered, its requests answered but for
     *  those that waited when the change began: its first tail check goes only then, since a new
     *  context's first registration is answered with a challenge. */
    async function registered(run: Run, user: NativeSessionUser): Promise<void> {
      await until(`${user.ctx} registered`, () =>
        service.requestsOf("tail", user).some(({ answer }) => answer !== undefined)
      );
      await requestsAnswered(run.clock, periods, owed);
    }

    /** Waits until copy `digest` was given to `run`'s host and answered `answer`. */
    async function handed(run: Run, digest: string, answer: string, times = 1): Promise<void> {
      await until(`${answer} for ${digest}`, () => {
        const wait = run.clock.pending().find((timer) => timer.ms === periods.hostRetryMs);
        if (wait !== undefined && answer !== "wait") run.clock.advance(wait.ms);
        const answers = run.log.filter((each) => each.key === digest && each.answer === answer);
        return answers.length >= times;
      });
    }

    /** The reads of `standIn`'s mailbox that `user`'s context asked. */
    function readsBy(run: Run, user: NativeSessionUser, standIn: RoleStandIn) {
      return run.reads.requests.filter(
        ({ ctx, request }) => ctx === user.ctx && request.project === standIn.project
      );
    }

    /** `o`'s session holding `standIn`'s role with nothing above its handled position 10. */
    async function holding(
      o: NativeSessionUser,
      role: string,
      options: Parameters<typeof begin>[2] = {}
    ) {
      const standIn = await standInFor(o, role);
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      const run = await begin(o, standIn, options);
      await holdAndRead(run, standIn);
      return { standIn, run, c10 };
    }

    /** The role service's grant of `standIn`'s role to `sid` at the pair after PAIR. */
    function newerClaimOf(sid: string, standIn: RoleStandIn): ClaimedRole {
      const claim = grantedRoleClaim(standIn, sid, PRESENCE.clientInstanceId ?? "", {
        holder_generation: 1n,
        holder_epoch: 2n,
      });
      return { role: standIn.role, claimAnswer: JSON.stringify(claim) };
    }

    test("(13, refused) the lease moved to a newer pair that the new context, which holds the role at the old one, was not told of: the new context reads nothing of the mailbox until the role service refuses the old context's receipt 20, and then, with no wait on the clock, reads it from the claim's handled position 10; its own receipt of copy 20 is refused too, and at the newer pair's claim copy 20 comes again and commits", async () => {
      const { o, n } = ACCESS.receiptRefused;
      const { standIn, run, c10 } = await holding(o, "case-thirteen-refused");
      const c20 = await roleCopy(standIn, "20");
      standIn.holdNext();
      await standIn.sendFrame(c20.sequence);
      await until("the held receipt", () => standIn.receipts.length === 1);
      const change = await settled(
        "the change",
        changeTo(run, run.session, n, { roles: [claimOf(o.sid, standIn)] })
      );
      await registered(run, n);
      expect(readsBy(run, n, standIn)).toEqual([]);
      standIn.setLease({ kind: "held", ...n, generation: 1n, epoch: 2n });
      const refusedAt = run.clock.now();
      expect(standIn.releaseHeld()).toBe(1);
      await until("the new context's receipt ended", () => {
        const { ended } = change.context.counters().receipts;
        return ended === 1;
      });
      expect(run.clock.now()).toBe(refusedAt);
      expect(readsBy(run, n, standIn)[0]?.request.position).toBe(c10.sequence);
      const { role, claimAnswer } = newerClaimOf(o.sid, standIn);
      change.context.holdRole(role, claimAnswer);
      await until(
        "the new context's receipt answered",
        () => change.context.counters().receipts.completed === 1
      );
      expect(
        standIn.receipts.map(({ ctx, request, answer }) => [
          ctx,
          request?.holder_epoch,
          answer?.outcome,
        ])
      ).toEqual([
        [o.ctx, 1n, "refused"],
        [n.ctx, 1n, "refused"],
        [n.ctx, 2n, "success"],
      ]);
      expect(run.log.map(({ key, answer }) => [key, answer])).toEqual([
        [c20.digest, "applied"],
        [c20.digest, "already-applied"],
        [c20.digest, "already-applied"],
      ]);
      expect((await settled("the retirement", change.retirement)).retired).toBe(true);
    });

    test("(13, newer pair, on its way) the new context claims the role at a newer pair while the old context's receipt 20 is with the role service: the new context reads the mailbox at once from the claim's handled position 10, so copy 20 comes again and commits at the newer pair, and the late refusal of the old receipt changes nothing", async () => {
      const { o, n } = ACCESS.newerSent;
      const { standIn, run, c10 } = await holding(o, "case-thirteen-newer-sent");
      const c20 = await roleCopy(standIn, "20");
      standIn.holdNext();
      await standIn.sendFrame(c20.sequence);
      await until("the held receipt", () => standIn.receipts.length === 1);
      standIn.setLease({ kind: "held", ...n, generation: 1n, epoch: 2n });
      const change = await settled(
        "the change",
        changeTo(run, run.session, n, { roles: [newerClaimOf(o.sid, standIn)] })
      );
      await until(
        "the new context's receipt answered",
        () => change.context.counters().receipts.completed === 1
      );
      expect((await settled("the retirement", change.retirement)).retired).toBe(true);
      expect(readsBy(run, n, standIn)[0]?.request.position).toBe(c10.sequence);
      expect(standIn.releaseHeld()).toBe(1);
      const later = await storeCopy(cluster, harness, n, { label: "later" });
      await handed(run, later.digest, "applied");
      expect(
        standIn.receipts.map(({ ctx, request, answer }) => [
          ctx,
          request?.holder_epoch,
          answer?.outcome,
        ])
      ).toEqual([
        [o.ctx, 1n, "refused"],
        [n.ctx, 2n, "success"],
      ]);
      expect(run.log.map(({ key, answer }) => [key, answer])).toEqual([
        [c20.digest, "applied"],
        [c20.digest, "already-applied"],
        [later.digest, "applied"],
      ]);
    });

    test("(13, with the host) a change of scope while copy 20 of the role mailbox is with the old context's host and no receipt is owed: the new context reads nothing of the mailbox until the host answered and the receipt that answer owes is durable, and then reads it from the claim's handled position 10", async () => {
      const { o, n } = ACCESS.withHost;
      const call = Promise.withResolvers<void>();
      let called: string | undefined;
      const { standIn, run, c10 } = await holding(o, "case-thirteen-with-host", {
        beforeHandle: async (copy) => {
          if (copy.publicationDigest === called) await call.promise;
        },
      });
      const c20 = await roleCopy(standIn, "20");
      called = c20.digest;
      standIn.holdNext();
      await standIn.sendFrame(c20.sequence);
      await until("copy 20 with the host", () => run.started.includes(c20.digest));
      const changing = changeTo(run, run.session, n, { roles: [claimOf(o.sid, standIn)] });
      try {
        await registered(run, n);
        expect(readsBy(run, n, standIn)).toEqual([]);
        expect(standIn.receipts).toEqual([]);
      } finally {
        call.resolve();
      }
      const change = await settled("the change", changing);
      await until("the receipt the answer owes", () => standIn.receipts.length === 1);
      const later = await storeCopy(cluster, harness, n, { label: "later" });
      await handed(run, later.digest, "applied");
      expect(readsBy(run, n, standIn)).toEqual([]);
      expect(standIn.releaseHeld()).toBe(1);
      await until(
        "the new context's receipt answered",
        () => change.context.counters().receipts.completed === 1
      );
      expect(readsBy(run, n, standIn)[0]?.request.position).toBe(c10.sequence);
      expect(standIn.receipts.map(({ ctx, answer }) => [ctx, answer?.outcome])).toEqual([
        [o.ctx, "success"],
        [n.ctx, "success"],
      ]);
      expect(run.log.filter(({ key }) => key === c20.digest).map(({ answer }) => answer)).toEqual([
        "applied",
        "already-applied",
      ]);
      expect((await settled("the retirement", change.retirement)).retired).toBe(true);
    });

    for (const [answer, { o, n }] of [
      ["applied", ACCESS.newerApplied],
      ["unopened", ACCESS.newerUnopened],
    ] as const) {
      test(`(13, newer pair, ${answer}) a change of scope whose new context claims the role at a newer pair while copy 20 is with the old context's host, which then answers ${answer}: the old context sends no receipt of it, and the new context reads the mailbox from the claim's handled position 10, so copy 20 comes again and ends under the newer pair`, async () => {
        const call = Promise.withResolvers<void>();
        let called: string | undefined;
        const { standIn, run, c10 } = await holding(o, `case-thirteen-newer-${answer}`, {
          beforeHandle: async (copy) => {
            if (copy.publicationDigest === called) await call.promise;
          },
        });
        const c20 = await roleCopy(standIn, "20");
        called = c20.digest;
        if (answer === "unopened") run.record.endUnopened(o.sid, c20.digest);
        await standIn.sendFrame(c20.sequence);
        await until("copy 20 with the host", () => run.started.includes(c20.digest));
        standIn.setLease({ kind: "held", ...n, generation: 1n, epoch: 2n });
        const changing = changeTo(run, run.session, n, { roles: [newerClaimOf(o.sid, standIn)] });
        try {
          await registered(run, n);
          expect(readsBy(run, n, standIn)).toEqual([]);
        } finally {
          call.resolve();
        }
        const change = await settled("the change", changing);
        await until(
          "the new context's receipt answered",
          () => change.context.counters().receipts.completed === 1
        );
        expect((await settled("the retirement", change.retirement)).retired).toBe(true);
        expect(readsBy(run, n, standIn)[0]?.request.position).toBe(c10.sequence);
        expect(
          standIn.receipts.map(({ ctx, request, answer: reply }) => [
            ctx,
            request?.holder_epoch,
            request?.refusal?.reason,
            reply?.outcome,
          ])
        ).toEqual([[n.ctx, 2n, answer === "unopened" ? UNOPENED_REASON : undefined, "success"]]);
        expect(run.log.map(({ key, answer: reply }) => [key, reply])).toEqual([
          [c20.digest, answer],
          [c20.digest, answer === "unopened" ? "unopened" : "already-applied"],
        ]);
      });
    }

    test("(13, newer pair, another project) the new context claims the role at a newer pair that names another project alone, while the old context sends receipt 20 again after its retry: receipt 20 is not sent again, and the old context retires at once", async () => {
      const { o, n } = ACCESS.newerElsewhere;
      const role = "case-thirteen-newer-elsewhere";
      const other = await standInFor(n, role, OTHER_PROJECT);
      const { standIn, run } = await holding(o, role, { more: [other] });
      const c20 = await roleCopy(standIn, "20");
      standIn.retryNext(RETRY_MS);
      await standIn.sendFrame(c20.sequence);
      await until("its retry", () => run.session.counters().receipts.retried === 1);
      standIn.setLease({ kind: "held", ...n, generation: 1n, epoch: 2n });
      const change = await settled(
        "the change",
        changeTo(run, run.session, n, { roles: [newerClaimOf(o.sid, other)] })
      );
      expect((await settled("the retirement", change.retirement)).retired).toBe(true);
      expect(receiptLog(standIn)).toMatchObject([{ seq: c20.sequence, outcome: "retry" }]);
    });

    test("(13, newer pair, retry) the new context, which waits for a mailbox whose receipt 20 the old context sends again after its retry, claims the role at a newer pair: receipt 20 is not sent again, and the new context reads the mailbox at once, so copy 20 comes again and commits under the newer pair", async () => {
      const { o, n } = ACCESS.newerRetry;
      const { standIn, run, c10 } = await holding(o, "case-thirteen-newer-retry");
      const c20 = await roleCopy(standIn, "20");
      standIn.retryNext(RETRY_MS);
      await standIn.sendFrame(c20.sequence);
      await until("its retry", () => run.session.counters().receipts.retried === 1);
      const change = await settled(
        "the change",
        changeTo(run, run.session, n, { roles: [claimOf(o.sid, standIn)] })
      );
      await registered(run, n);
      expect(readsBy(run, n, standIn)).toEqual([]);
      standIn.setLease({ kind: "held", ...n, generation: 1n, epoch: 2n });
      const { role, claimAnswer } = newerClaimOf(o.sid, standIn);
      change.context.holdRole(role, claimAnswer);
      await until(
        "the new context's receipt answered",
        () => change.context.counters().receipts.completed === 1
      );
      expect(readsBy(run, n, standIn)[0]?.request.position).toBe(c10.sequence);
      expect((await settled("the retirement", change.retirement)).retired).toBe(true);
      run.clock.advance(RETRY_MS);
      await taken(change.context, "the retry's interval passed");
      expect(
        standIn.receipts.map(({ ctx, request, answer }) => [
          ctx,
          request?.holder_epoch,
          answer?.outcome,
        ])
      ).toEqual([
        [o.ctx, 1n, "retry"],
        [n.ctx, 2n, "success"],
      ]);
    });

    test("(13, live frames) live frames of the role mailbox that reach the new context while the old one still owes receipt 20: the new context hands its host neither copy 20 nor copy 30 and writes no receipt of the mailbox until receipt 20 is durable; copy 20 then comes again, copy 30 as new, and both commit", async () => {
      const { o, n } = ACCESS.liveFrames;
      const { standIn, run } = await holding(o, "case-thirteen-live");
      const c20 = await roleCopy(standIn, "20");
      standIn.holdNext();
      await standIn.sendFrame(c20.sequence);
      await until("the held receipt", () => standIn.receipts.length === 1);
      const change = await settled(
        "the change",
        changeTo(run, run.session, n, { roles: [claimOf(o.sid, standIn)] })
      );
      await registered(run, n);
      // From here the role service sends the mailbox's live frames to the new context.
      standIn.setLease({
        kind: "held",
        ...n,
        generation: PAIR.holder_generation,
        epoch: PAIR.holder_epoch,
      });
      const c30 = await roleCopy(standIn, "30");
      for (const copy of [c20, c30]) await standIn.sendFrame(copy.sequence);
      await taken(change.context, "the new context took the live frames");
      // The context hands its items on in the order it took them, so a role copy it handed on would
      // come before this one.
      const later = await storeCopy(cluster, harness, n, { label: "later" });
      await handed(run, later.digest, "applied");
      expect(run.log.map(({ key }) => key)).toEqual([c20.digest, later.digest]);
      expect(readsBy(run, n, standIn)).toEqual([]);
      expect(standIn.receipts.map(({ ctx }) => ctx)).toEqual([o.ctx]);
      expect(standIn.releaseHeld()).toBe(1);
      await until(
        "the new context's receipts answered",
        () => change.context.counters().receipts.completed === 2
      );
      expect(
        standIn.receipts.map(({ ctx, request, answer }) => [
          ctx,
          request?.receipt_seq,
          answer?.outcome,
        ])
      ).toEqual([
        [o.ctx, c20.sequence, "success"],
        [n.ctx, c20.sequence, "success"],
        [n.ctx, c30.sequence, "success"],
      ]);
      expect(run.log.slice(2).map(({ key, answer }) => [key, answer])).toEqual([
        [c20.digest, "already-applied"],
        [c30.digest, "applied"],
      ]);
      expect((await settled("the retirement", change.retirement)).retired).toBe(true);
    });

    for (const kept of [true, false]) {
      test(`(access 1) a role message waits for its agent when the session changes to a context that ${kept ? "holds the role" : "holds it no more"}: the change ends, no receipt of it goes out, ${kept ? "it comes again under its digest" : "it does not come again"}, and the later mail comes`, async () => {
        const { o, n } = kept ? ACCESS.waitsHeld : ACCESS.waitsLeft;
        const { standIn, run } = await holding(o, `case-access-one-${kept}`);
        const c20 = await roleCopy(standIn, "20");
        run.record.waitOn(c20.digest);
        await standIn.sendFrame(c20.sequence);
        await handed(run, c20.digest, "wait");
        const change = await settled(
          "the change",
          changeTo(run, run.session, n, { roles: kept ? [claimOf(o.sid, standIn)] : [] })
        );
        expect((await settled("the retirement", change.retirement)).retired).toBe(true);
        expect(standIn.receipts).toEqual([]);
        run.record.waitOn(undefined);
        const later = await storeCopy(cluster, harness, n, { label: "later" });
        await handed(run, later.digest, "applied");
        if (kept) {
          await handed(run, c20.digest, "applied");
          await until("its receipt", () => standIn.receipts.length === 1);
          expect(standIn.receipts[0]?.ctx).toBe(n.ctx);
        } else {
          expect(
            run.log.filter((each) => each.key === c20.digest).map((each) => each.answer)
          ).toEqual(["wait"]);
          expect(standIn.receipts).toEqual([]);
        }
      });
    }

    for (const answer of ["applied", "already-applied"] as const) {
      test(`(access 2) a role receipt owed after ${answer}: the change ends and session mail and another project's role mail go on; the new context reads none of that mailbox, and the old one keeps its connection, until the receipt is durable`, async () => {
        const { o, n } = answer === "applied" ? ACCESS.applied : ACCESS.repeated;
        const other = await standInFor(n, `case-access-two-${answer}`, OTHER_PROJECT);
        const { standIn, run, c10 } = await holding(o, `case-access-two-${answer}`, {
          more: [other],
        });
        const { role, claimAnswer } = claimOf(o.sid, standIn, other);
        run.session.holdRole(role, claimAnswer);
        await until("the second mailbox's read", () =>
          run.reads.pages.some(({ request }) => request.project === OTHER_PROJECT)
        );
        await taken(run.session, "the session took the second mailbox's answer");
        const c20 = await roleCopy(standIn, "20");
        if (answer === "already-applied") {
          await run.record.handle({
            session: o.sid,
            publicationDigest: c20.digest,
            origin: { subject: roleSubject(PROJECT, standIn.role), project: PROJECT },
            envelope: new Uint8Array(),
            mailbox: { subject: standIn.mailbox, sequence: c20.sequence, mailboxStreamId: "" },
            storedAtNs: 0n,
            replay: false,
          });
        }
        standIn.holdNext();
        await standIn.sendFrame(c20.sequence);
        await until("the held receipt", () => standIn.receipts.length === 1);
        expect(run.log.map((each) => each.answer)).toEqual([answer]);
        const change = await settled(
          "the change",
          changeTo(run, run.session, n, { roles: [claimOf(o.sid, standIn, other)] })
        );
        const later = await storeCopy(cluster, harness, n, { label: "later" });
        await handed(run, later.digest, "applied");
        const o1 = await roleCopy(other, "o1");
        await other.sendFrame(o1.sequence);
        await handed(run, o1.digest, "applied");
        expect(readsBy(run, n, standIn)).toEqual([]);
        expect(service.requestsOf("retire", o)).toEqual([]);
        expect(standIn.releaseHeld()).toBe(1);
        expect((await settled("the retirement", change.retirement)).retired).toBe(true);
        const receipts = () =>
          standIn.receipts.filter(({ request }) => request?.project === PROJECT);
        await until("the new context's receipt", () => receipts().length === 2);
        expect(readsBy(run, n, standIn)[0]?.request.position).toBe(c10.sequence);
        expect(receipts().map((receipt) => receipt.ctx)).toEqual([o.ctx, n.ctx]);
        expect(
          run.log.filter((each) => each.key === c20.digest).map((each) => each.answer)
        ).toEqual([answer, "already-applied"]);
      });
    }

    test("(access 3) a role receipt that never reaches the role service is given up two heartbeats after the change started: the new context then reads the mailbox, with the old one's retirement not answered yet, the message comes again, answered already-applied, and its receipt lands", async () => {
      const { o, n } = ACCESS.never;
      const gate = connectionGate();
      const { standIn, run, c10 } = await holding(o, "case-access-three", {
        connect: gate.connect,
      });
      gate.hold("role.receipt");
      gate.hold("retire");
      const c20 = await roleCopy(standIn, "20");
      await standIn.sendFrame(c20.sequence);
      await until("the owed receipt", () => gate.held("role.receipt").length === 1);
      const startedAt = run.clock.now();
      const change = await settled(
        "the change",
        changeTo(run, run.session, n, { roles: [claimOf(o.sid, standIn)] })
      );
      await registered(run, n);
      run.clock.advance(startedAt + 2 * periods.heartbeatMs - 1 - run.clock.now());
      await harness.flush();
      expect(readsBy(run, n, standIn)).toEqual([]);
      expect(gate.held("retire")).toEqual([]);
      run.clock.advance(1);
      await handed(run, c20.digest, "already-applied");
      await until("the new context's receipt", () => standIn.receipts.length === 1);
      expect(readsBy(run, n, standIn)[0]?.request.position).toBe(c10.sequence);
      expect(standIn.receipts[0]?.ctx).toBe(n.ctx);
      gate.release("retire");
      expect((await settled("the retirement", change.retirement)).retired).toBe(true);
    });

    for (const [when, { o, n }] of [
      ["before", ACCESS.lateBefore],
      ["after", ACCESS.lateAfter],
    ] as const) {
      // The library sends one receipt of a mailbox at a time, so the message still owed is the one
      // behind the late receipt's.
      test(`(access 3) a role receipt that lands late, ${when} the new context's read, with another message of the mailbox still owed: the position never passes that message, it comes, and the agent sees nothing twice`, async () => {
        const gate = connectionGate();
        const { standIn, run } = await holding(o, `case-access-late-${when}`, {
          connect: gate.connect,
        });
        gate.hold("role.receipt");
        const c20 = await roleCopy(standIn, "20");
        await standIn.sendFrame(c20.sequence);
        await until("the owed receipt", () => gate.held("role.receipt").length === 1);
        const [late] = gate.held("role.receipt");
        const change = await settled("the change", changeTo(run, run.session, n));
        await registered(run, n);
        run.clock.advance(2 * periods.heartbeatMs);
        await settled("the retirement", change.retirement);
        const c30 = await roleCopy(standIn, "30");
        const land = async () => {
          late?.land(roles);
          await until("the late receipt", () =>
            standIn.receipts.some((receipt) => receipt.ctx === o.ctx)
          );
        };
        if (when === "before") {
          await land();
          expect(standIn.position).toBe(c20.sequence);
        }
        hold(change.context, standIn);
        await handed(run, c30.digest, "applied");
        await until("the message's receipt", () => standIn.position === c30.sequence);
        if (when === "after") await land();
        expect(standIn.position).toBe(c30.sequence);
        const shown = run.log.filter((each) => each.answer === "applied").map((each) => each.key);
        expect(shown).toEqual([c20.digest, c30.digest]);
      });
    }

    /** `o`'s session with an open call and an owed role receipt, a copy queued behind the call, and
     *  a change of it to `n` under way, `n`'s connection through `gate`. */
    async function changing(
      { o, n }: Access,
      role: string,
      gate: ConnectionGate,
      connect?: (options: ConnectionOptions) => Promise<NatsConnection>
    ) {
      const call = Promise.withResolvers<void>();
      let openDigest: string | undefined;
      const { standIn, run } = await holding(o, role, {
        beforeHandle: async (copy) => {
          if (copy.publicationDigest === openDigest) await call.promise;
        },
        ...(connect === undefined ? {} : { connect }),
      });
      const c20 = await roleCopy(standIn, "20");
      standIn.holdNext();
      await standIn.sendFrame(c20.sequence);
      await until("the held receipt", () => standIn.receipts.length === 1);
      const publicationId = randomId128();
      openDigest = publicationDigest(
        "sender-session",
        msgIdPublicationId(publicationId),
        agentSubject(PROJECT, o.sid)
      );
      const open = await storeCopy(cluster, harness, o, { label: "open", publicationId });
      expect(open.digest).toBe(openDigest);
      await until("the open call", () => run.started.includes(open.digest));
      const queued = await storeCopy(cluster, harness, o, { label: "queued" });
      const first = changeTo(run, run.session, n, { connect: gate.connect }).then(
        () => undefined,
        (error: unknown) => error
      );
      return { standIn, run, c20, open, queued, first, answer: () => call.resolve() };
    }

    for (const wasRegistered of [true, false]) {
      test(`(access 4) the session changes to N and then to M while its first context has an open call and an owed receipt, N ${wasRegistered ? "registered" : "never registered"}: M hands over nothing before the call is answered, then all of it in order, the change to N rejects, and both earlier contexts are retired`, async () => {
        const contexts = wasRegistered ? ACCESS.twice : ACCESS.twiceUnregistered;
        const { o, n, m } = contexts;
        const gate = connectionGate();
        if (!wasRegistered) gate.hold("register");
        const on = await changing(contexts, `case-access-twice-${wasRegistered}`, gate);
        const { run, standIn, open, queued } = on;
        if (wasRegistered) await registered(run, n);
        else await until("N's registration held", () => gate.held("register").length === 1);
        const second = changeTo(run, run.session, m, { token: WIDEST_TOKEN });
        await registered(run, m);
        expect(await settled("the change to N", on.first)).toBeInstanceOf(Error);
        const later = await storeCopy(cluster, harness, m, { label: "later" });
        expect(service.requestsOf("catchup", m)).toEqual([]);
        expect(service.requestsOf("catchup", n)).toEqual([]);
        on.answer();
        const change = await settled("the change to M", second);
        await handed(run, later.digest, "applied");
        const shown = run.log.filter((each) => each.answer === "applied").map((each) => each.key);
        // The first context had `queued` out beside `open`, which its host answered last.
        expect(shown).toEqual([on.c20, queued, open, later].map((copy) => copy.digest));
        expect(service.requestsOf("retire", o)).toEqual([]);
        expect(standIn.releaseHeld()).toBe(1);
        expect((await settled("the retirement", change.retirement)).retired).toBe(true);
        await until("N's retirement", () => service.requestsOf("retire", n).length === 1);
      });
    }

    /** A connection whose position writes are named `writer` in `log`. */
    function namesWrites(log: string[], writer: string, gate: ConnectionGate) {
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

    test("(access 4) the session changes to N and back to its first access while its first context has an open call and an owed receipt: that context is not retired and its mail goes on in order, its earlier run writes nothing after the later run's first write, and N is retired", async () => {
      const contexts = ACCESS.back;
      const { o, n } = contexts;
      const writes: string[] = [];
      const on = await changing(
        contexts,
        "case-access-back",
        connectionGate(),
        namesWrites(writes, "earlier", connectionGate())
      );
      const { run, standIn, open, queued } = on;
      await registered(run, n);
      const connect = namesWrites(writes, "later", connectionGate());
      let dialed = false;
      const second = changeTo(run, run.session, o, {
        token: TOKEN,
        roles: [claimOf(o.sid, standIn)],
        connect: (options) => {
          dialed = true;
          return connect(options);
        },
      });
      // A run that did not wait for the open call dials before this round trip ends.
      await harness.flush();
      expect(dialed).toBe(false);
      on.answer();
      await settled("the change back", second);
      expect(await settled("the change to N", on.first)).toBeInstanceOf(Error);
      const later = await storeCopy(cluster, harness, o, { label: "later" });
      await handed(run, later.digest, "applied");
      const shown = run.log.filter((each) => each.answer === "applied").map((each) => each.key);
      expect(shown).toEqual([on.c20, queued, open, later].map((copy) => copy.digest));
      const heldReads = () => run.reads.requests.length;
      const before = heldReads();
      expect(standIn.releaseHeld()).toBe(1);
      await until("the later run's read of the mailbox", () => heldReads() > before);
      await until("N's retirement", () => service.requestsOf("retire", n).length === 1);
      expect(await settled("the earlier run's end", run.session.ended)).toEqual({
        reason: "closed",
      });
      expect(service.requestsOf("retire", o)).toEqual([]);
      expect(writes.lastIndexOf("earlier")).toBeLessThan(writes.indexOf("later"));
    });

    test("(access 4) the session changes to N and, before N registered, back to its first access, whose start fails, while that context owes a role receipt that gets no answer: N takes the mail, and the first context gives the receipt up two heartbeats after the change back started and closes", async () => {
      const contexts = ACCESS.backFailed;
      const { o, n } = contexts;
      const gate = connectionGate();
      gate.hold("register");
      const own = connectionGate();
      const on = await changing(contexts, "case-access-back-failed", gate, own.connect);
      own.hold("role.receipt");
      const { run, standIn, open, queued } = on;
      await until("N's registration held", () => gate.held("register").length === 1);
      const back = changeTo(run, run.session, o, {
        token: TOKEN,
        connect: () => Promise.reject(new errors.AuthorizationError("Authorization Violation")),
      });
      on.answer();
      const failure = await settled(
        "the change back",
        back.then(
          () => undefined,
          (error: unknown) => error
        )
      );
      expect(failure).toBeInstanceOf(Error);
      gate.release("register");
      expect(await settled("the change to N", on.first)).toBeUndefined();
      const later = await storeCopy(cluster, harness, n, { label: "later" });
      await handed(run, later.digest, "applied");
      const shown = run.log.filter((each) => each.answer === "applied").map((each) => each.key);
      expect(shown).toEqual([on.c20, queued, open, later].map((copy) => copy.digest));
      await registered(run, n);
      run.clock.advance(2 * periods.heartbeatMs);
      expect(await settled("the first context's end", run.session.ended)).toEqual({
        reason: "closed",
      });
      expect(standIn.receipts).toHaveLength(1);
    });

    test("(access 4) a context that started with no saved position, its first position write never durable, has one role message with its host and another queued behind it when the session changes to N and back to its first access: each run tells its saved source place before any call, both messages come from the later run, and the session ends", async () => {
      const { o, n } = ACCESS.backUnwritten;
      const gate = connectionGate();
      gate.hold("position");
      const call = Promise.withResolvers<void>();
      let called: string | undefined;
      const { standIn, run } = await holding(o, "case-access-back-unwritten", {
        connect: gate.connect,
        unread: true,
        beforeHandle: async (copy) => {
          if (copy.publicationDigest === called && run.log.length === 0) await call.promise;
        },
      });
      expect(gate.held("position").length).toBeGreaterThan(0);
      const c20 = await roleCopy(standIn, "20");
      const c30 = await roleCopy(standIn, "30");
      called = c20.digest;
      for (const copy of [c20, c30]) await standIn.sendFrame(copy.sequence);
      await until("copy 20 with the host", () => run.started.includes(c20.digest));
      expect(run.record.events().map(({ item }) => item)).toContain("source");
      await taken(run.session, "copy 30 queued behind it");
      const startedAt = run.clock.now();
      const first = changeTo(run, run.session, n).then(
        () => undefined,
        (error: unknown) => error
      );
      await registered(run, n);
      const back = changeTo(run, run.session, o, {
        token: TOKEN,
        roles: [claimOf(o.sid, standIn)],
      });
      call.resolve();
      await until("copy 20's receipt", () => standIn.position === c20.sequence);
      expect(run.log.map(({ key }) => key)).toEqual([c20.digest]);
      run.clock.advance(startedAt + 2 * periods.heartbeatMs - run.clock.now());
      const { context } = await settled("the change back", back);
      expect(await settled("the change to N", first)).toBeInstanceOf(Error);
      const later = await storeCopy(cluster, harness, o, { label: "later" });
      await handed(run, later.digest, "applied");
      await handed(run, c30.digest, "applied");
      await until("copy 30's receipt", () => standIn.position === c30.sequence);
      expect(run.log.filter(({ key }) => key === c20.digest).map(({ answer }) => answer)).toEqual([
        "applied",
        "already-applied",
      ]);
      const steps = run.record
        .events()
        .filter(({ item, step }) => item === "source" || (item === "copy" && step === "called"));
      // The host stand-in records copy 20's call once the row lets it go on.
      expect(steps.slice(0, 4).map(({ key }) => key)).toEqual([o.ctx, n.ctx, c20.digest, o.ctx]);
      const ended = await settled("the session's end", endNativeSession([context]));
      expect(ended.contexts.map(({ retired }) => retired)).toEqual([true]);
      expect(await settled("the first run's end", run.session.ended)).toEqual({ reason: "closed" });
    });

    test("a role message that is ready while the host has the report of a context_unknown marker naming the context itself reaches the host only once a tail check is answered, and its receipt then commits", async () => {
      const { o } = ACCESS.ownLoss;
      const gate = connectionGate();
      const report = Promise.withResolvers<void>();
      let reported = 0;
      const { standIn, run } = await holding(o, "case-own-loss", {
        connect: gate.connect,
        beforeReport: async (gap) => {
          if (gap.kind !== "context_unknown") return;
          reported += 1;
          await report.promise;
        },
      });
      await requestsAnswered(run.clock, periods);
      await storeFanoutMarker(harness, {
        kind: "context_unknown",
        mailboxSubject: sessionMailboxSubject(o.sid, o.ctx),
        gapContext: o.ctx,
        gapLoss: "1".repeat(64),
      });
      await until("the marker's report", () => reported === 1);
      const c20 = await roleCopy(standIn, "20");
      await standIn.sendFrame(c20.sequence);
      await taken(run.session, "the role message is ready");
      gate.hold("tail");
      report.resolve();
      await until("the tail check behind the report", () => gate.held("tail").length === 1);
      await taken(run.session, "the session acted on the host's answer");
      expect(run.started).not.toContain(c20.digest);
      expect(standIn.receipts).toEqual([]);
      gate.release("tail");
      await until("copy 20's receipt", () => standIn.position === c20.sequence);
      expect(run.log.filter(({ item }) => item === "copy")).toEqual(applied([c20]));
    });

    test("(access 4) the session changes back to its first access while that context's retirement is sent and not answered: the retirement goes again under its change id, the context registers only after its answer, the host gets one context_retired report, and its mail goes on", async () => {
      const { o, n } = ACCESS.backRetiring;
      const gate = connectionGate();
      gate.holdAnswer("retire");
      const { run } = await holding(o, "case-access-back-retiring", { connect: gate.connect });
      const change = await settled("the change to N", changeTo(run, run.session, n));
      await until("the retirement's held answer", () => gate.heldAnswers("retire") === 1);
      const again = connectionGate();
      again.holdAnswer("retire");
      const registrations = service.requestsOf("register", o).length;
      const back = changeTo(run, change.context, o, { token: TOKEN, connect: again.connect });
      await until("the retirement sent again", () => again.heldAnswers("retire") === 1);
      const changes = service
        .requestsOf("retire", o)
        .map(({ body }) => (body as { readonly change: string }).change);
      expect(changes).toHaveLength(2);
      expect(changes[1]).toBe(changes[0] as string);
      expect(service.requestsOf("register", o)).toHaveLength(registrations);
      again.releaseAnswers("retire");
      await settled("the change back", back);
      const later = await storeCopy(cluster, harness, o, { label: "later" });
      await handed(run, later.digest, "applied");
      const retired = run.record.reports().filter((gap) => gap.kind === "context_retired");
      expect(retired).toHaveLength(1);
      gate.releaseAnswers("retire");
      expect(await settled("the earlier run's end", run.session.ended)).toEqual({
        reason: "closed",
      });
    });

    for (const [when, { o, n }] of [
      ["before", ACCESS.backOwedBefore],
      ["after", ACCESS.backOwedAfter],
    ] as const) {
      test(`(access 4) the session changes to N and, within two heartbeats, back to its first access, while its first context owes a refusal receipt that gets no answer: the receipt is given up two heartbeats after the change to N started, and the later run, which holds the role again ${when} that, reads the mailbox then, so the message comes again and its refusal receipt commits`, async () => {
        const gate = connectionGate();
        const { standIn, run, c10 } = await holding(o, `case-access-back-owed-${when}`, {
          connect: gate.connect,
        });
        gate.hold("role.receipt");
        const c20 = await roleCopy(standIn, "20");
        run.record.endUnopened(o.sid, c20.digest);
        await standIn.sendFrame(c20.sequence);
        await until("the owed receipt", () => gate.held("role.receipt").length === 1);
        const startedAt = run.clock.now();
        const change = await settled("the change to N", changeTo(run, run.session, n));
        await registered(run, n);
        run.clock.advance(periods.heartbeatMs);
        await requestsAnswered(run.clock, periods, owed);
        const { context } = await settled(
          "the change back",
          changeTo(run, change.context, o, { token: TOKEN })
        );
        const later = await storeCopy(cluster, harness, o, { label: "later" });
        await handed(run, later.digest, "applied");
        await requestsAnswered(run.clock, periods, owed);
        const read = readsBy(run, o, standIn).length;
        if (when === "before") hold(context, standIn);
        run.clock.advance(startedAt + 2 * periods.heartbeatMs - 1 - run.clock.now());
        await taken(context, "the later run took what it was sent");
        expect(readsBy(run, o, standIn)).toHaveLength(read);
        expect(standIn.receipts).toEqual([]);
        run.clock.advance(1);
        if (when === "after") hold(context, standIn);
        await until("the later run's receipt", () => context.counters().receipts.completed === 1);
        expect(run.clock.now()).toBe(startedAt + 2 * periods.heartbeatMs);
        expect(readsBy(run, o, standIn)[read]?.request.position).toBe(c10.sequence);
        expect(standIn.receipts.map(({ request }) => request?.refusal?.reason)).toEqual([
          UNOPENED_REASON,
        ]);
        expect(await settled("the earlier run's end", run.session.ended)).toEqual({
          reason: "closed",
        });
        expect(service.requestsOf("retire", o)).toEqual([]);
      });
    }

    test("(access 4) the session changes to N, back to its first access and on to M, while its first context has an open call and owes a role receipt that gets no answer: M reads the mailbox two heartbeats after the change to N started, and the message comes again", async () => {
      const contexts = ACCESS.backThenOn;
      const { o, n, m } = contexts;
      const own = connectionGate();
      const on = await changing(
        contexts,
        "case-access-back-then-on",
        connectionGate(),
        own.connect
      );
      const { run, standIn, c20 } = on;
      own.hold("role.receipt");
      const began = run.clock.now();
      await registered(run, n);
      run.clock.advance(periods.heartbeatMs);
      await requestsAnswered(run.clock, periods, owed);
      const back = changeTo(run, run.session, o, { token: TOKEN }).then(
        () => undefined,
        (error: unknown) => error
      );
      const third = changeTo(run, run.session, m, {
        token: WIDEST_TOKEN,
        roles: [claimOf(o.sid, standIn)],
      });
      await registered(run, m);
      on.answer();
      const { context } = await settled("the change to M", third);
      expect(await settled("the change to N", on.first)).toBeInstanceOf(Error);
      expect(await settled("the change back", back)).toBeInstanceOf(Error);
      const later = await storeCopy(cluster, harness, m, { label: "later" });
      await handed(run, later.digest, "applied");
      await requestsAnswered(run.clock, periods, owed);
      run.clock.advance(began + 2 * periods.heartbeatMs - 1 - run.clock.now());
      await taken(context, "M took what it was sent");
      expect(readsBy(run, m, standIn)).toEqual([]);
      run.clock.advance(1);
      await until("M's receipt", () => context.counters().receipts.completed === 1);
      expect(run.clock.now()).toBe(began + 2 * periods.heartbeatMs);
      expect(run.log.filter(({ key }) => key === c20.digest).map(({ answer }) => answer)).toEqual([
        "applied",
        "already-applied",
      ]);
      // The change back dropped the first context's retirement, which was never sent.
      expect(await settled("the first context's end", run.session.ended)).toEqual({
        reason: "closed",
      });
    });

    for (const [host, contexts] of [
      ["claims inside the call", ACCESS.claimsInside],
      ["claims only after the change", ACCESS.claimsAfter],
      ["never answers the call", ACCESS.claimsNever],
      ["fails the call", ACCESS.claimsFail],
    ] as const) {
      const never = host === "never answers the call";
      test(`(access claims) a host that ${host} while the old context owes a role receipt: the session's mail does not wait for it, the new context reads the mailbox only once the receipt is durable, and the old context retires ${never ? "two heartbeats after the change started" : "after it"}`, async () => {
        const { o, n } = contexts;
        const { standIn, run, c10 } = await holding(o, `case-claims-${host.replaceAll(" ", "-")}`);
        const c20 = await roleCopy(standIn, "20");
        standIn.holdNext();
        await standIn.sendFrame(c20.sequence);
        await until("the held receipt", () => standIn.receipts.length === 1);
        const calls: string[] = [];
        run.record.onClaimRoles(async (context) => {
          calls.push(context.context);
          expect(service.requestsOf("retire", o)).toEqual([]);
          if (host === "claims inside the call") hold(context, standIn);
          if (host === "fails the call") throw new Error("the claim failed");
          if (never) await new Promise(() => {});
        });
        const startedAt = run.clock.now();
        const change = await settled("the change", changeTo(run, run.session, n));
        expect(calls).toEqual([n.ctx]);
        const later = await storeCopy(cluster, harness, n, { label: "later" });
        await handed(run, later.digest, "applied");
        if (host !== "claims inside the call") hold(change.context, standIn);
        const read = await storeCopy(cluster, harness, n, { label: "after the hold" });
        await handed(run, read.digest, "applied");
        expect(readsBy(run, n, standIn)).toEqual([]);
        expect(service.requestsOf("retire", o)).toEqual([]);
        expect(standIn.releaseHeld()).toBe(1);
        await until(
          "the new context's receipt answered",
          () => change.context.counters().receipts.completed === 1
        );
        expect(readsBy(run, n, standIn)[0]?.request.position).toBe(c10.sequence);
        if (never) {
          await registered(run, n);
          run.clock.advance(startedAt + 2 * periods.heartbeatMs - 1 - run.clock.now());
          expect(service.requestsOf("retire", o)).toEqual([]);
          run.clock.advance(1);
        }
        expect((await settled("the retirement", change.retirement)).retired).toBe(true);
        expect(standIn.receipts.map((receipt) => receipt.ctx)).toEqual([o.ctx, n.ctx]);
      });
    }

    /** What a role-lane case's mailbox holds: the copies the host gets, in stored order, and how
     *  many gap reports come before the first of them. */
    interface LaneBacklog {
      readonly copies: readonly RoleCopyStored[];
      readonly gaps: number;
    }

    /** A role-lane case: its backlog, stored while the context can read none of it, and how the
     *  role-read stand-in serves the lane's read, by the place of each of its requests from the
     *  read's first (0). `drive` runs at each look at the read, with the requests asked so far. */
    interface Lane {
      readonly store: (standIn: RoleStandIn) => Promise<LaneBacklog>;
      readonly frameFate?: (request: number, frame: number) => "send" | "drop" | "hold";
      readonly incompletePages?: number;
      readonly loseAnswer?: (request: number) => boolean;
      readonly unavailableRetryMs?: number;
      readonly drive?: (clock: DrivenClock, reads: RoleReadStandIn, requests: number) => void;
    }

    /** `count` copies on `standIn`'s mailbox decided expired, which role catch-up names as gaps
     *  with no frame, as copies at or below their project's expiry floor. */
    async function expiredCopies(standIn: RoleStandIn, count: number): Promise<RoleCopyStored[]> {
      const copies = await backlog(standIn, count, 1_000);
      for (const copy of copies) await standIn.expire(copy.sequence, "expired");
      return copies;
    }

    /** Moves `clock` past a read the role adapter delays to its retry interval, once one waits. */
    function passDelay(clock: DrivenClock): void {
      const delayed = clock.pending().find((timer) => timer.ms === periods.unavailableRetryMs);
      if (delayed !== undefined) clock.advance(delayed.dueAt - clock.now());
    }

    /**
     * A session's connection that brings it a stale answer first: when the role read watched is
     * answered `unavailable`, the session gets one that names the request before it and a shorter
     * interval, and the read's own answer only once `allow` is called.
     */
    function staleAnswerFirst() {
      const allowed = Promise.withResolvers<void>();
      let brought = 0;
      let watched:
        | { readonly requests: RoleReadStandIn["requests"]; readonly place: () => number }
        | undefined;
      function takes(message: Msg, deliver: (message: Msg) => void): boolean {
        if (watched === undefined || message.data.length === 0) return false;
        const place = watched.place();
        const pending = watched.requests[place];
        const earlier = watched.requests[place - 1];
        if (pending === undefined || earlier === undefined) return false;
        let answer: { readonly request?: string; readonly outcome?: string };
        try {
          answer = JSON.parse(new TextDecoder().decode(message.data));
        } catch {
          return false;
        }
        if (answer.outcome !== "unavailable" || answer.request !== pending.request.request) {
          return false;
        }
        const data = new TextEncoder().encode(
          JSON.stringify({
            v: 1,
            request: earlier.request.request,
            outcome: "unavailable",
            retry_after_ms: periods.unavailableRetryMs,
          })
        );
        brought += 1;
        deliver(
          new Proxy(message, {
            get: (target, key) => (key === "data" ? data : Reflect.get(target, key, target)),
          })
        );
        void allowed.promise.then(() => deliver(message));
        return true;
      }
      return {
        /** Watches the read at `place()` among `requests`. */
        watch(requests: RoleReadStandIn["requests"], place: () => number): void {
          watched = { requests, place };
        },
        /** How many stale answers the session got. */
        brought: () => brought,
        allow: () => allowed.resolve(),
        async connect(options: ConnectionOptions): Promise<NatsConnection> {
          const connection = await natsConnect(options);
          const subscribe = connection.subscribe.bind(connection);
          connection.subscribe = (subject, options) => {
            const callback = options?.callback;
            if (callback === undefined) return subscribe(subject, options);
            const subscription = subscribe(subject, {
              ...options,
              callback(error, message) {
                const deliver = (answer: Msg) => {
                  if (!subscription.isClosed()) callback(null, answer);
                };
                if (error === null && takes(message, deliver)) return;
                callback(error, message);
              },
            });
            return subscription;
          };
          return connection;
        },
      };
    }

    /**
     * Runs a role-lane case on `user`'s session of role `role`: `lane`'s backlog is stored after
     * the context's connection dropped and before the reconnect's tail answer gives it an identity
     * again (`reconnect`), under a new ENVOY_MAILBOXES identity before a heartbeat's tail answer
     * names it (`identity`), or before the hold, whose owed read reads it (`hold`). None of it is
     * sent live. The case passes when the host gets each of its gaps and then each copy once, in
     * stored order, every receipt commits, and the lane's last request is answered with frames 0
     * and a last_seq not above its position, with no role read request after it.
     */
    async function laneRead(
      user: NativeSessionUser,
      role: string,
      via: "reconnect" | "identity" | "hold",
      lane: Lane
    ): Promise<void> {
      const standIn = await standInFor(user, role);
      const start = standIn.position;
      let first = Number.POSITIVE_INFINITY;
      const gate = answerGate();
      const lanePeriods =
        lane.unavailableRetryMs === undefined
          ? periods
          : nativePeriods({
              heartbeatMs: NATIVE_TIMER_MAX_MS,
              presenceMs: NATIVE_TIMER_MAX_MS,
            });
      const stale = staleAnswerFirst();
      const run = await begin(user, standIn, {
        reconnects: via === "reconnect",
        periods: lanePeriods,
        bounds: TEN_PAGES,
        beforeAnswer: gate.beforeAnswer,
        frameFate: (request, frame) =>
          request < first ? "send" : (lane.frameFate?.(request - first, frame) ?? "send"),
        loseAnswer: (request) => request >= first && lane.loseAnswer?.(request - first) === true,
        retryAfterMs: (request) => (request === first ? lane.unavailableRetryMs : undefined),
        connect: stale.connect,
      });
      const { reads, session } = run;
      const undecodable = session.counters().inbox.undecodable_answer;
      stale.watch(reads.requests, () => first);
      await requestsAnswered(run.clock, lanePeriods);
      let stored: LaneBacklog;
      let reports: Handed[] = [];
      if (via === "hold") {
        stored = await lane.store(standIn);
        first = reads.requests.length;
        gate.bind(session, run.started);
        hold(session, standIn);
      } else {
        await holdAndRead(run, standIn);
        first = reads.requests.length;
        gate.bind(session, run.started);
        if (via === "reconnect") {
          rowDrivesRetries(run.clock);
          const tails = await refuseTails(service, user);
          await run.cut();
          await tails.refused();
          stored = await lane.store(standIn);
          expect(run.started).toEqual([]);
          await tails.release(run.clock);
        } else {
          const identity = await cluster.replaceMailboxes();
          standIn.streamReplaced();
          stored = await lane.store(standIn);
          expect(run.started).toEqual([]);
          heartbeat(run.clock);
          const subject = sessionMailboxSubject(user.sid, user.ctx);
          reports = [
            {
              item: "gap",
              key: `stream ${subject} ${identity} stream_replaced`,
              kind: "stream_replaced",
              answer: "applied",
            },
          ];
          await until("the new identity's report handled", () => run.log.length > 0);
        }
      }
      const { copies, gaps } = stored;
      await until("the lane's first role read", () => {
        passDelay(run.clock);
        return reads.requests[first];
      });
      const initialPosition = via === "identity" ? 0n : start;
      const retryMs = lane.unavailableRetryMs;
      let unavailableDeadline: number | undefined;
      const pastCeiling = retryMs !== undefined && retryMs > NATIVE_TIMER_MAX_MS;
      let tails = service.requestsOf("tail", user).length;
      if (retryMs !== undefined) {
        const { clock } = run;
        const pending = reads.requests[first];
        if (pending === undefined) throw new Error("the reconnect's role read is missing");
        unavailableDeadline = clock.now() + lanePeriods.catchupAnswerWaitMs;
        const expectUnreleased = () => {
          expect(reads.requests).toHaveLength(first + 1);
          expect(reads.pages).toHaveLength(first);
          expect(gate.seen).toEqual([]);
          expect(run.started).toEqual([]);
          expect(run.log).toEqual([]);
          expect(standIn.receipts).toEqual([]);
          expect(service.requestsOf("tail", user)).toHaveLength(tails);
        };
        try {
          expect(pending.request.position).toBe(initialPosition);
          expect(pending.request.request).not.toBe(reads.requests[first - 1]?.request.request);
          expect(retryMs).toBeGreaterThan(periods.unavailableRetryMs);
          if (!pastCeiling) expect(retryMs).toBeLessThan(lanePeriods.catchupAnswerWaitMs / 2);
          await until(
            "the earlier request's unavailable answer dropped",
            () =>
              stale.brought() === 1 &&
              session.counters().inbox.undecodable_answer === undecodable + 1
          );
          expectUnreleased();
          expect(clock.pending()).toContainEqual({
            dueAt: unavailableDeadline,
            ms: lanePeriods.catchupAnswerWaitMs,
          });
          clock.advance(periods.unavailableRetryMs);
          await taken(
            session,
            "the stale unavailable interval elapsed with the active read pending"
          );
          expectUnreleased();
          expect(clock.pending()).toContainEqual({
            dueAt: unavailableDeadline,
            ms: lanePeriods.catchupAnswerWaitMs,
          });
          expect(clock.pending().some((timer) => timer.ms === retryMs)).toBe(false);
        } finally {
          stale.allow();
        }
        const retryAt = clock.now() + retryMs;
        const arm = Math.min(retryMs, NATIVE_TIMER_MAX_MS);
        await until(
          "the matching unavailable cancelled its answer wait and armed the wire interval",
          () =>
            clock
              .pending()
              .some((timer) => timer.ms === arm && timer.dueAt === clock.now() + arm) &&
            !clock.pending().some((timer) => timer.ms === lanePeriods.catchupAnswerWaitMs)
        );
        await taken(session, "the matching unavailable answer handled without releasing a page");
        expectUnreleased();
        if (pastCeiling) {
          clock.advance(arm);
          await taken(session, "the first bounded arm ended");
          await requestsAnswered(clock, lanePeriods);
          // The arm outlasts a heartbeat, whose own tail check says nothing of the read.
          tails = service.requestsOf("tail", user).length;
          expectUnreleased();
          expect(clock.pending()).toContainEqual({ dueAt: retryAt, ms: retryMs - arm });
        }
        clock.advance(retryAt - clock.now() - 1);
        await taken(session, "the full unavailable interval has not yet elapsed");
        expectUnreleased();
        clock.advance(1);
        const retry = await until(
          "the reconnect's role read retried at the full wire deadline",
          () => reads.requests[first + 1]
        );
        expect(clock.now()).toBe(retryAt);
        if (!pastCeiling) expect(clock.now()).toBeLessThan(unavailableDeadline);
        expect(retry.request.position).toBe(initialPosition);
        expect(retry.request.request).not.toBe(pending.request.request);
        expect(service.requestsOf("tail", user)).toHaveLength(tails);
      } else {
        expect(reads.requests[first]?.request.position).toBe(initialPosition);
      }
      await until("every copy's receipt and a last page with no frame and no range past it", () => {
        lane.drive?.(run.clock, reads, reads.requests.length - first);
        passDelay(run.clock);
        if (lane.incompletePages !== undefined) {
          for (const { handed } of gate.seen.slice(0, lane.incompletePages + 1)) {
            expect(handed).toEqual([]);
          }
        }
        const last = reads.pages.at(-1);
        return (
          session.counters().receipts.completed === copies.length &&
          reads.pages.length > first &&
          last !== undefined &&
          last.answer.frames === 0 &&
          last.answer.last_seq <= last.request.position
        );
      });
      await requestsAnswered(run.clock, lanePeriods);
      await taken(session, "the session took the last page's answer");
      const asked = reads.requests.length;
      passDelay(run.clock);
      await taken(session, "the session acted on any read it delayed");
      expect(reads.requests).toHaveLength(asked);
      expect(reads.requests.at(-1)?.request).toEqual(reads.pages.at(-1)?.request);
      if (retryMs !== undefined && unavailableDeadline !== undefined) {
        expect(reads.requests).toHaveLength(first + 5);
        expect(reads.pages.slice(first).map((page) => page.answer.frames)).toEqual([
          100, 100, 50, 0,
        ]);
        expect(reads.pages.slice(first).map((page) => page.request.position)).toEqual([
          start,
          copies[99]?.sequence,
          copies[199]?.sequence,
          copies[249]?.sequence,
        ]);
        expect(reads.requests.slice(first).map(({ request }) => request.max_frames)).toEqual([
          100, 100, 100, 100, 100,
        ]);
        expect(
          startedEarly(gate.seen, [
            copies.slice(0, 100).map((copy) => copy.digest),
            copies.slice(100, 200).map((copy) => copy.digest),
            copies.slice(200).map((copy) => copy.digest),
            [],
          ])
        ).toEqual([[], [], [], []]);
        if (!pastCeiling) {
          expect(run.clock.now()).toBeLessThan(unavailableDeadline);
          run.clock.advance(unavailableDeadline - run.clock.now() + retryMs);
          await taken(
            session,
            "the completed reconnect read stayed ended past its original answer deadline"
          );
          expect(reads.requests).toHaveLength(asked);
          expect(service.requestsOf("tail", user)).toHaveLength(tails);
        }
      }
      if (lane.incompletePages !== undefined) {
        const attempts = lane.incompletePages + 1;
        const requests = reads.requests.slice(first, first + attempts);
        expect(requests.map(({ request }) => request.position)).toEqual(
          Array(attempts).fill(start)
        );
        expect(new Set(requests.map(({ request }) => request.request)).size).toBe(attempts);
        expect(gate.seen.slice(0, attempts).map(({ handed }) => handed)).toEqual(
          Array.from({ length: attempts }, () => [])
        );
      }
      expect(run.log.slice(0, reports.length)).toEqual(reports);
      const handed = run.log.slice(reports.length);
      expect(handed.slice(0, gaps).map((entry) => entry.item)).toEqual(Array(gaps).fill("gap"));
      expect(handed.slice(gaps)).toEqual(applied(copies));
      expect(receiptLog(standIn)).toEqual(
        copies.map((copy) => ({
          seq: copy.sequence,
          epoch: 1n,
          fate: "sent",
          outcome: "success",
          position: copy.sequence,
        }))
      );
      expect(session.counters().roles).toMatchObject({ buffer_full: 0, reserve_full: 0 });
    }

    test("(role lane, 10) 250 copies stored on a held role mailbox after its context's connection dropped and before the reconnect's tail answer gave it an identity again, none of them sent live, are read once that answer comes, the read's first request answered unavailable: from the released head in pages of 100 until a whole page brings no frame and no range past its position, every copy reaches the host in stored order and commits", async () => {
      await laneRead(LANE.reconnect, "lane-reconnect", "reconnect", {
        store: async (standIn) => ({ copies: await backlog(standIn, 250), gaps: 0 }),
        unavailableRetryMs: 2_000,
      });
    });

    async function unavailableRead(
      user: NativeSessionUser,
      role: string,
      retryMs: number,
      reconnects = false
    ) {
      const standIn = await standInFor(user, role);
      const start = standIn.position;
      const copies = await backlog(standIn, 2);
      const timedPeriods = nativePeriods({
        heartbeatMs: NATIVE_TIMER_MAX_MS,
        presenceMs: NATIVE_TIMER_MAX_MS,
      });
      const run = await begin(user, standIn, {
        reconnects,
        periods: timedPeriods,
        retryAfterMs: (request) => (request === 0 ? retryMs : undefined),
      });
      await requestsAnswered(run.clock, timedPeriods);
      rowDrivesRetries(run.clock);
      const tails = service.requestsOf("tail", user).length;
      const inbox = run.session.counters().inbox;
      hold(run.session, standIn);
      const first = await until("the unavailable role read sent", () => run.reads.requests[0]);
      await until("the unavailable role retry armed", () => {
        const pending = run.clock.pending();
        return (
          pending.some(
            (timer) => timer.ms === retryMs && timer.dueAt === run.clock.now() + retryMs
          ) && !pending.some((timer) => timer.ms === timedPeriods.catchupAnswerWaitMs)
        );
      });
      await taken(run.session, "the unavailable answer handled");
      expect(run.reads.requests).toHaveLength(1);
      expect(run.reads.pages).toEqual([]);
      expect(run.started).toEqual([]);
      expect(run.log).toEqual([]);
      expect(standIn.receipts).toEqual([]);
      expect(run.session.counters().inbox).toEqual(inbox);
      expect(service.requestsOf("tail", user)).toHaveLength(tails);
      expect(
        run.clock.pending().some((timer) => timer.ms === timedPeriods.catchupAnswerWaitMs)
      ).toBe(false);
      expect(first.request.position).toBe(start);
      return { ...run, standIn, start, copies, timedPeriods, first, tails };
    }

    for (const withLiveProgress of [false, true]) {
      test(`(role unavailable, ${withLiveProgress ? "live progress" : "wire"}) retries only after the full wire interval from the then-current released head under a new id, without a tail check, and drains without further live mail`, async () => {
        const user = withLiveProgress ? UNAVAILABLE.progress : UNAVAILABLE.short;
        const role = withLiveProgress ? "unavailable-progress" : "unavailable-wire";
        const retryMs = 2_000;
        expect(retryMs).toBeGreaterThan(periods.unavailableRetryMs);
        expect(retryMs).toBeLessThan(periods.catchupAnswerWaitMs / 2);
        const run = await unavailableRead(user, role, retryMs);
        const { clock, reads, session, standIn, copies } = run;
        const firstCopy = copies[0] as RoleCopyStored;
        if (withLiveProgress) {
          await standIn.sendFrame(firstCopy.sequence);
          await until(
            "the independent live copy committed during the unavailable wait",
            () => session.counters().receipts.completed === 1
          );
          expect(run.log).toEqual(applied([firstCopy]));
        }
        clock.advance(retryMs - 1);
        await taken(session, "all role traffic before the retry deadline handled");
        expect(reads.requests).toHaveLength(1);
        expect(reads.pages).toEqual([]);
        expect(run.log).toEqual(withLiveProgress ? applied([firstCopy]) : []);
        expect(service.requestsOf("tail", user)).toHaveLength(run.tails);
        clock.advance(1);
        const second = await until(
          "the role retry sent at the wire deadline",
          () => reads.requests[1]
        );
        expect(second.request.position).toBe(withLiveProgress ? firstCopy.sequence : run.start);
        expect(second.request.request).not.toBe(run.first.request.request);
        await until(
          "every stored role copy committed without another live frame",
          () => session.counters().receipts.completed === copies.length
        );
        await requestsAnswered(clock, run.timedPeriods);
        await taken(session, "the final role page answered");
        expect(run.log).toEqual(applied(copies));
        expect(reads.requests).toHaveLength(3);
        expect(service.requestsOf("tail", user)).toHaveLength(run.tails);
        const asked = reads.requests.length;
        clock.advance(run.timedPeriods.catchupAnswerWaitMs + retryMs);
        await taken(session, "the ended attempt's old answer deadline passed");
        expect(reads.requests).toHaveLength(asked);
        expect(run.log).toEqual(applied(copies));
        expect(service.requestsOf("tail", user)).toHaveLength(run.tails);
      });
    }

    test("(role unavailable, connection broken) a wait that a break and a reconnect fall into ends no sooner: the mailbox is read again only after the full wire interval, and every copy then reaches the host once", async () => {
      const user = UNAVAILABLE.broken;
      const retryMs = 7_000;
      const run = await unavailableRead(user, "unavailable-broken", retryMs, true);
      const { clock, reads, session, copies } = run;
      const retryAt = clock.now() + retryMs;
      const tails = await refuseTails(service, user);
      await run.cut();
      await tails.refused();
      await tails.release(clock);
      await requestsAnswered(clock, run.timedPeriods);
      await taken(session, "the reconnect's tail answer handled");
      clock.advance(retryAt - clock.now() - 1);
      await taken(session, "all role traffic before the retry deadline handled");
      expect(reads.requests).toHaveLength(1);
      expect(run.log).toEqual([]);
      clock.advance(1);
      const second = await until(
        "the role read sent at the wire deadline",
        () => reads.requests[1]
      );
      expect(clock.now()).toBe(retryAt);
      expect(second.request.position).toBe(run.start);
      expect(second.request.request).not.toBe(run.first.request.request);
      await until(
        "every stored role copy committed",
        () => session.counters().receipts.completed === copies.length
      );
      expect(run.log).toEqual(applied(copies));
    });

    test("(role unavailable, above timer ceiling) the reconnect's read of 250 copies, answered unavailable for longer than one timer can run after a stale unavailable answer: the first bounded arm ends with no request, the rest of the interval is armed again, and one fresh attempt then reads the backlog from the released head until a page with no frame ends it", async () => {
      await laneRead(UNAVAILABLE.long, "unavailable-long", "reconnect", {
        store: async (standIn) => ({ copies: await backlog(standIn, 250), gaps: 0 }),
        unavailableRetryMs: NATIVE_TIMER_MAX_MS + 7_000,
      });
    });

    test("(role unavailable, stale request) an unavailable answer naming another attempt preserves the pending read and its original deadline", async () => {
      const user = UNAVAILABLE.stale;
      const standIn = await standInFor(user, "unavailable-stale");
      const start = standIn.position;
      const copies = await backlog(standIn, 2);
      const timedPeriods = nativePeriods({
        heartbeatMs: NATIVE_TIMER_MAX_MS,
        presenceMs: NATIVE_TIMER_MAX_MS,
      });
      const run = await begin(user, standIn, {
        periods: timedPeriods,
        rawAnswer: (request) =>
          request === 0
            ? JSON.stringify({
                v: 1,
                request: "f".repeat(32),
                outcome: "unavailable",
                retry_after_ms: 2_000,
              })
            : undefined,
      });
      await requestsAnswered(run.clock, timedPeriods);
      rowDrivesRetries(run.clock);
      const tails = service.requestsOf("tail", user).length;
      const dropped = run.session.counters().inbox.undecodable_answer;
      hold(run.session, standIn);
      const first = await until("the stale-answer role request sent", () => run.reads.requests[0]);
      const dueAt = run.clock.now() + timedPeriods.catchupAnswerWaitMs;
      await until(
        "the stale unavailable answer dropped",
        () => run.session.counters().inbox.undecodable_answer === dropped + 1
      );
      expect(run.clock.pending()).toContainEqual({ dueAt, ms: timedPeriods.catchupAnswerWaitMs });
      run.clock.advance(2_000);
      await taken(run.session, "the stale interval passed without retrying");
      expect(run.reads.requests).toHaveLength(1);
      expect(run.log).toEqual([]);
      expect(service.requestsOf("tail", user)).toHaveLength(tails);
      expect(run.clock.pending()).toContainEqual({ dueAt, ms: timedPeriods.catchupAnswerWaitMs });
      run.clock.advance(timedPeriods.catchupAnswerWaitMs - 2_001);
      expect(run.reads.requests).toHaveLength(1);
      run.clock.advance(1);
      await until("the unanswered attempt's ordinary retry armed", () =>
        run.clock.pending().some((timer) => timer.ms === timedPeriods.unavailableRetryMs)
      );
      run.clock.advance(timedPeriods.unavailableRetryMs);
      const second = await until("the timed-out role attempt retried", () => run.reads.requests[1]);
      expect(second.request.position).toBe(start);
      expect(second.request.request).not.toBe(first.request.request);
      await until(
        "the stale-answer read eventually delivered every copy",
        () => run.session.counters().receipts.completed === copies.length
      );
      await requestsAnswered(run.clock, timedPeriods);
      await taken(run.session, "the stale-answer role read ended");
      expect(run.log).toEqual(applied(copies));
      expect(service.requestsOf("tail", user)).toHaveLength(tails);
    });

    test("(role unavailable, staged page) after a reconnect at the committed position 10, a whole page of an expired gap alone moves the released head to 20 and commits nothing; the second page's 100 frames and gap evidence wait through a stale unavailable answer, and the page's own releases none of them; the retry asks from 20 after the full interval, and the 250 copies behind the gaps reach the host once, in stored order", async () => {
      const user = UNAVAILABLE_STAGED;
      const standIn = await standInFor(user, "unavailable-staged");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      let expired25: RoleCopyStored | undefined;
      let marker: StoredRoleItem | undefined;
      let copies: RoleCopyStored[] = [];
      // What the second page reads is stored while the first is in flight, so the first ends at 20.
      const gate = answerGate(async (_page, index) => {
        if (index !== 0) return;
        expired25 = await roleCopy(standIn, "25");
        await standIn.expire(expired25.sequence, "expired");
        marker = await standIn.storeGapMarker({ kind: "expired", covered: expired25.sequence });
        copies = await backlog(standIn, 250);
      });
      const retryMs = 2_000;
      const stale = staleAnswerFirst();
      const run = await begin(user, standIn, {
        reconnects: true,
        bounds: TEN_PAGES,
        connect: stale.connect,
        beforeAnswer: gate.beforeAnswer,
        // The hold's read is request 0, the page of the gap alone 1 and the staged page 2.
        retryAfterPageMs: (request) => (request === 2 ? retryMs : undefined),
      });
      const { clock, log, reads, session } = run;
      await requestsAnswered(clock, periods);
      await holdAndRead(run, standIn);
      stale.watch(reads.requests, () => 2);
      gate.bind(session, run.started);
      rowDrivesRetries(clock);
      const refused = await refuseTails(service, user);
      await run.cut();
      await refused.refused();
      const c20 = await roleCopy(standIn, "20");
      await standIn.expire(c20.sequence, "expired");
      const dropped = session.counters().inbox.undecodable_answer;
      await refused.release(clock);
      await until("the second page's frames arrived", () => gate.seen.length === 2);
      await until("the first page's gap recorded", () => log.length >= 1);
      const tails = service.requestsOf("tail", user).length;
      if (marker === undefined || expired25 === undefined) {
        throw new Error("the second page's gap marker was not stored");
      }
      const identity = await cluster.mailboxStreamId();
      const [gap20, gap25] = [c20, expired25].map(
        ({ sequence }): Handed => ({
          item: "gap",
          key: gapDigest(standIn.mailbox, identity, sequence),
          kind: "expired",
          answer: "applied",
        })
      ) as [Handed, Handed];
      const expectUnreleased = () => {
        expect(reads.requests.slice(1).map(({ request }) => request.position)).toEqual([
          c10.sequence,
          c20.sequence,
        ]);
        expect(log).toEqual([gap20]);
        expect(standIn.position).toBe(c10.sequence);
        expect(standIn.receipts).toEqual([]);
        expect(service.requestsOf("tail", user)).toHaveLength(tails);
      };
      try {
        await until(
          "the stale unavailable answer dropped",
          () => stale.brought() === 1 && session.counters().inbox.undecodable_answer === dropped + 1
        );
        clock.advance(periods.unavailableRetryMs);
        await taken(session, "the stale interval passed with the staged page pending");
        expectUnreleased();
        expect(clock.pending().some((timer) => timer.ms === periods.catchupAnswerWaitMs)).toBe(
          true
        );
      } finally {
        stale.allow();
      }
      await until(
        "the staged page's own answer armed its interval",
        () =>
          clock.pending().some((timer) => timer.ms === retryMs) &&
          !clock.pending().some((timer) => timer.ms === periods.catchupAnswerWaitMs)
      );
      await taken(session, "the unavailable staged page ended");
      expectUnreleased();
      expect(reads.pages[1]?.answer).toMatchObject({
        frames: 0,
        last_seq: c20.sequence,
        gaps: [{ form: "scalar", kind: "expired", covered_seq: c20.sequence }],
      });
      expect(reads.pages[2]?.frames).toEqual([
        marker.sequence,
        ...copies.slice(0, 99).map((copy) => copy.sequence),
      ]);
      expect(reads.pages[2]?.answer.gaps).toMatchObject([
        { form: "scalar", kind: "expired", covered_seq: expired25.sequence },
      ]);
      clock.advance(retryMs - 1);
      await taken(session, "the staged page remained unreleased before the retry interval");
      expectUnreleased();
      clock.advance(1);
      const retry = await until(
        "the staged role page retried from the released head",
        () => reads.requests[3]
      );
      expect(retry.request.request).not.toBe(reads.requests[2]?.request.request);
      await until(
        "every copy's receipt and the page with no frame that ends the read",
        () =>
          session.counters().receipts.completed === copies.length &&
          reads.pages.at(-1)?.request.position === copies[249]?.sequence
      );
      await requestsAnswered(clock, periods);
      await taken(session, "the staged role read completed");
      expect(reads.requests.slice(1).map(({ request }) => request.position)).toEqual([
        c10.sequence,
        c20.sequence,
        c20.sequence,
        ...[98, 198, 249].map((index) => copies[index]?.sequence as bigint),
      ]);
      expect(reads.pages.at(-1)?.answer.frames).toBe(0);
      expect(log).toEqual([
        gap20,
        gap25,
        { ...gap25, answer: "already-applied" },
        ...applied(copies),
      ]);
      expect(standIn.receipts.map((receipt) => receipt.request?.receipt_seq)).toEqual(
        copies.map((copy) => copy.sequence)
      );
      expect(service.requestsOf("tail", user)).toHaveLength(tails);
    });

    test("(role lane, 13) a backlog of 100 copies decided expired, a stored expired marker and 50 copies: the read's first page holds the 100 gaps, frames 0 and a last_seq at the hundredth copy, and the read goes on, so the host gets the 100 gaps and the marker's gap and then the 50 copies, which commit", async () => {
      await laneRead(LANE.expired, "lane-expired", "reconnect", {
        store: async (standIn) => {
          const expired = await expiredCopies(standIn, 100);
          await standIn.storeGapMarker({
            kind: "expired",
            covered: (expired.at(-1) as RoleCopyStored).sequence,
          });
          return { copies: await backlog(standIn, 50), gaps: 101 };
        },
      });
    });

    test("(role lane, 14) a backlog of one expired copy and 40 copies whose first page loses its 40 frames while its answer, with the expired gap, frames 40 and a last_seq at the last copy, arrives: nothing of the page is released, it is asked again, and the host gets the gap and then the 40 copies, which commit", async () => {
      await laneRead(LANE.lost, "lane-lost", "reconnect", {
        incompletePages: 1,
        store: async (standIn) => {
          await expiredCopies(standIn, 1);
          return { copies: await backlog(standIn, 40), gaps: 1 };
        },
        frameFate: (request) => (request === 0 ? "drop" : "send"),
      });
    });

    test("(role lane, 15) the first page of 250 copies loses its answer and its hundredth frame while its ninety-ninth comes only during the second attempt, which loses its own hundredth frame: no page is released before every frame of one attempt has arrived, and every copy reaches the host in stored order and commits", async () => {
      let answerLost = false;
      let lostWaited = false;
      await laneRead(LANE.late, "lane-late", "reconnect", {
        store: async (standIn) => ({ copies: await backlog(standIn, 250), gaps: 0 }),
        incompletePages: 2,
        frameFate: (request, frame) =>
          request < 2 && frame === 99 ? "drop" : request === 0 && frame === 98 ? "hold" : "send",
        loseAnswer: (request) => {
          if (request !== 0) return false;
          answerLost = true;
          return true;
        },
        drive: (clock, reads, requests) => {
          if (
            lostWaited ||
            !answerLost ||
            requests !== 1 ||
            reads.pages.at(-1)?.request !== reads.requests.at(-1)?.request
          ) {
            return;
          }
          const wait = clock.pending().find((timer) => timer.ms === periods.catchupAnswerWaitMs);
          if (wait === undefined) return;
          lostWaited = true;
          clock.advance(wait.dueAt - clock.now());
        },
      });
    });

    test("(role lane, hold) the read a hold owes, with no live frame, whose first page holds 100 expired gaps, frames 0 and a last_seq above its requested position, goes on: the host gets the 100 gaps and then the 50 copies behind them, which commit", async () => {
      await laneRead(LANE.hold, "lane-hold", "hold", {
        store: async (standIn) => {
          await expiredCopies(standIn, 100);
          return { copies: await backlog(standIn, 50), gaps: 100 };
        },
      });
    });

    test("(9) after a restore to tail 30 under a new identity, the stream_replaced path comes first, then the lost gap of marker 31 under the new identity's scalar digest, then copy 32 as a new message, and receipt 32 commits", async () => {
      const standIn = await standInFor(NINE, "case-nine");
      const c10 = await roleCopy(standIn, "10");
      standIn.setPosition(c10.sequence);
      const run = await begin(NINE, standIn);
      await holdAndRead(run, standIn);
      const c20 = await roleCopy(standIn, "20");
      const c30 = await roleCopy(standIn, "30");
      // The descriptor reaches past the sequences the restored stream reuses above its tail 30.
      for (let i = 0; i < 4; i += 1) await storeCopy(cluster, harness, FILLER, { label: "spacer" });
      const c35 = await roleCopy(standIn, "35");
      await standIn.compact(c10.sequence, c35.sequence);
      await standIn.sendGapFrame({
        sequence: c20.sequence,
        predecessor: c10.sequence,
        marker: { kind: "retention", from: c10.sequence, through: c35.sequence },
      });
      await until("the descriptor (10, 35] recorded", () => run.log.length === 1);
      const before = await cluster.mailboxStreamId();
      // The restore: a new identity, the stream back to tail 30, which ends in the retention
      // descriptor (10, 30] the restore recovered, a lost marker 31 for the coverage above it and a
      // new copy 32 after the marker.
      const tail = c30.sequence;
      const identity = await replaceMailboxesSettled(cluster, run.clock, periods);
      standIn.streamReplaced();
      while (
        BigInt((await storeCopy(cluster, harness, FILLER, { label: "restored" })).seq) <
        tail - 1n
      ) {
        // Each filler moves the restored stream's sequence alone.
      }
      const recovered = await standIn.storeGapMarker({
        kind: "retention",
        from: c10.sequence,
        through: tail,
      });
      expect(recovered.sequence).toBe(tail);
      standIn.setPosition(tail);
      const lost = await standIn.storeGapMarker({ kind: "lost" });
      const c32 = await roleCopy(standIn, "32");
      expect([lost.sequence, c32.sequence, c32.predecessor]).toEqual([
        tail + 1n,
        tail + 2n,
        tail + 1n,
      ]);
      expect(c32.sequence).toBeLessThanOrEqual(c35.sequence);
      await standIn.sendFrame(lost.sequence);
      await standIn.sendFrame(c32.sequence);
      await until("receipt 32 completed", () => run.session.counters().receipts.completed === 1);
      const displayed = run.log.filter((handed) => handed.answer === "applied");
      // Marker 31 waits on its predecessor 30, so the read under the new identity reports the
      // recovered descriptor under that identity's digest before it.
      expect(displayed.map((handed) => `${handed.item} ${handed.key} ${handed.answer}`)).toEqual([
        `gap ${gapRangeDigest(standIn.mailbox, before, c10.sequence, c35.sequence)} applied`,
        `gap stream ${sessionMailboxSubject(NINE.sid, NINE.ctx)} ${identity} stream_replaced applied`,
        `gap ${gapRangeDigest(standIn.mailbox, identity, c10.sequence, tail)} applied`,
        `gap ${gapDigest(standIn.mailbox, identity, lost.sequence)} applied`,
        `copy ${c32.digest} applied`,
      ]);
      expect(displayed[3]?.kind).toBe("lost");
      expect(receiptLog(standIn)).toEqual([
        { seq: c32.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c32.sequence },
      ]);
    });

    test("(9, position above the tail) after a restore to tail 30 under a new identity, below the committed position and the expiry floor 35, the role mailbox is read again from its first copy: the restored copy 30 answers already-applied, the new copies 31 and 32 at sequences the old position passed reach the host, and every receipt completes", async () => {
      const standIn = await standInFor(NINE_ABOVE, "case-nine-above");
      // The claim's handled position is the mailbox's tail, copy 30's predecessor once it is
      // stored after the claim's read ended.
      const start = standIn.position;
      const run = await begin(NINE_ABOVE, standIn);
      await holdAndRead(run, standIn);
      const id30 = randomId128();
      const c30 = await roleCopy(standIn, "30", id30);
      expect(c30.predecessor).toBe(start);
      // Copy 35 stands past the sequences the restored stream reuses above its tail 30.
      for (let i = 0; i < 4; i += 1) await storeCopy(cluster, harness, FILLER, { label: "spacer" });
      const c35 = await roleCopy(standIn, "35");
      await standIn.sendFrame(c30.sequence);
      await standIn.sendFrame(c35.sequence);
      await until(
        "receipts 30 and 35 completed",
        () => run.session.counters().receipts.completed === 2
      );
      // A claim at the same pair raises the expiry floor to 35 as well.
      run.session.holdRole(
        standIn.role,
        JSON.stringify(
          grantedRoleClaim(
            standIn,
            NINE_ABOVE.sid,
            PRESENCE.clientInstanceId ?? "",
            PAIR,
            c35.sequence
          )
        )
      );
      // The restore: a new identity and the stream back to tail 30, which holds copy 30 again; the
      // role service's position goes back to that tail, and a new copy 31 follows it.
      const tail = c30.sequence;
      // Counted before the restore: the session can learn of the new identity, and report it, from
      // an answer of its own that crosses the restore, before copy 31's frame.
      const shownBefore = run.log.length;
      const identity = await replaceMailboxesSettled(cluster, run.clock, periods);
      standIn.streamReplaced();
      // Fillers move the restored stream's sequence alone, up to just below copy 30's.
      for (let last = 0n; last < tail - 1n; ) {
        last = BigInt((await storeCopy(cluster, harness, FILLER, { label: "restored" })).seq);
      }
      const restored = await roleCopy(standIn, "30", id30);
      expect([restored.sequence, restored.digest]).toEqual([tail, c30.digest]);
      standIn.setPosition(tail);
      const c31 = await roleCopy(standIn, "31");
      expect([c31.sequence, c31.predecessor]).toEqual([tail + 1n, tail]);
      expect(c31.sequence).toBeLessThan(c35.sequence);
      await standIn.sendFrame(c31.sequence);
      await until(
        "the receipts of the restored 30 and of 31 completed",
        () => run.session.counters().receipts.completed === 4
      );
      const page = await until(
        "the new identity's closing role page served",
        () => run.reads.pages[2]
      );
      expect([page.request.position, page.frames, page.answer]).toEqual([
        c31.sequence,
        [],
        {
          request: page.request.request,
          mailbox_stream_id: identity,
          last_seq: c31.sequence,
          frames: 0,
          gaps: [],
        },
      ]);
      await requestsAnswered(run.clock, periods);
      await taken(run.session, "the new identity's closing role page answered");
      // Copy 32 comes after those receipts' successes, which name positions of the new identity.
      const c32 = await roleCopy(standIn, "32");
      expect(c32.sequence).toBeLessThan(c35.sequence);
      await standIn.sendFrame(c32.sequence);
      await until("receipt 32 completed", () => run.session.counters().receipts.completed === 5);
      expect(standIn.catchupReads.slice(1).map((read) => read.after)).toEqual([0n, c31.sequence]);
      expect(
        run.log.slice(shownBefore).map((handed) => `${handed.item} ${handed.key} ${handed.answer}`)
      ).toEqual([
        `gap stream ${sessionMailboxSubject(NINE_ABOVE.sid, NINE_ABOVE.ctx)} ${identity} stream_replaced applied`,
        `copy ${c30.digest} already-applied`,
        `copy ${c31.digest} applied`,
        `copy ${c32.digest} applied`,
      ]);
      expect(receiptLog(standIn).slice(2)).toEqual([
        { seq: tail, epoch: 1n, fate: "sent", outcome: "success", position: tail },
        { seq: c31.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c31.sequence },
        { seq: c32.sequence, epoch: 1n, fate: "sent", outcome: "success", position: c32.sequence },
      ]);
    });

    test("(role lane, 11) 250 copies stored on a held role mailbox under a new ENVOY_MAILBOXES identity, none of them sent live, are read once a heartbeat's tail answer names that identity, from its first copy in pages of 100 until a whole page brings no frame and no range past its position: the stream_replaced report, then every copy, reaches the host in stored order, and each commits", async () => {
      await laneRead(LANE.identity, "lane-identity", "identity", {
        store: async (standIn) => ({ copies: await backlog(standIn, 250), gaps: 0 }),
      });
    });

    /** ENVOY_MAILBOXES names another identity, B, and then its own, A, again, each learned from a
     *  heartbeat's tail answer, while the host has not answered the report that B replaced A. */
    function thereAndBack() {
      const other = randomId128();
      const report = Promise.withResolvers<void>();
      const reported = Promise.withResolvers<void>();
      async function named(clock: DrivenClock, identity: string): Promise<void> {
        await setMailboxesIdentity(identity);
        await until(
          "no write waits for its answer",
          () => !clock.pending().some((timer) => timer.ms === periods.requestTimeoutMs)
        );
        heartbeat(clock);
      }
      return {
        async beforeReport(gap: NativeGapReport): Promise<void> {
          if (gap.kind !== "stream_replaced" || gap.mailboxStreamId !== other) return;
          reported.resolve();
          await report.promise;
        },
        /** Resolves once `user`'s context reads its own view under `identity`, A, again. */
        async go(clock: DrivenClock, user: NativeSessionUser, identity: string): Promise<void> {
          await named(clock, other);
          await settled("the host handed B's stream_replaced report", reported.promise);
          await until("every catch-up read answered", () =>
            service.requestsOf("catchup", user).every((request) => request.answer !== undefined)
          );
          const catchups = service.requestsOf("catchup", user).length;
          await named(clock, identity);
          await until("the context's view read again under A", () =>
            service
              .requestsOf("catchup", user)
              .slice(catchups)
              .some(
                (request) =>
                  (request.body as { readonly mailbox_stream_id?: unknown } | undefined)
                    ?.mailbox_stream_id === identity
              )
          );
        },
        answerReport: () => report.resolve(),
        /** The host log's entries of the two reports, in order. */
        reports(user: NativeSessionUser, identity: string): Handed[] {
          const subject = sessionMailboxSubject(user.sid, user.ctx);
          return [other, identity].map((current) => ({
            item: "gap",
            key: `stream ${subject} ${current} stream_replaced`,
            kind: "stream_replaced",
            answer: "applied",
          }));
        },
      };
    }

    test("(role lane, identity back) the read a hold owes under identity A, its page served and its answer not yet sent, then a tail answer naming identity B and a later one naming A again while the host has not answered B's stream_replaced report: the mailbox is read again under A, and its two copies reach the host after both reports and commit, with no reconnect and no live frame", async () => {
      const user = LANE.back;
      const standIn = await standInFor(user, "lane-back");
      const copies = await backlog(standIn, 2);
      const answer = Promise.withResolvers<void>();
      const change = thereAndBack();
      let answers = 0;
      const run = await begin(user, standIn, {
        beforeAnswer: async () => {
          answers += 1;
          if (answers === 1) await answer.promise;
        },
        beforeReport: change.beforeReport,
      });
      const { reads, session } = run;
      await requestsAnswered(run.clock, periods);
      const identity = await cluster.mailboxStreamId();
      hold(session, standIn);
      const read = await until("the hold's read served its page", () => reads.pages[0]);
      expect([read.request.position, [...read.frames]]).toEqual([
        0n,
        copies.map((copy) => copy.sequence),
      ]);
      await taken(session, "the session took the page's frames");
      await change.go(run.clock, user, identity);
      expect(run.log).toEqual([]);
      change.answerReport();
      answer.resolve();
      await until("the mailbox read again", () => reads.requests.length > 1);
      await until(
        "both copies' receipts",
        () => session.counters().receipts.completed === copies.length
      );
      expect(reads.requests.slice(1).map(({ request }) => request.position)).toContain(0n);
      expect(run.log).toEqual([...change.reports(user, identity), ...applied(copies)]);
      expect(receiptLog(standIn)).toEqual(
        copies.map((copy) => ({
          seq: copy.sequence,
          epoch: 1n,
          fate: "sent",
          outcome: "success",
          position: copy.sequence,
        }))
      );
    });

    test("(role lane, 12) 250 copies stored while the connection is down, read after the reconnect, whose second page is served and not yet answered when a tail answer names identity B and a later one A again, before the host answered B's stream_replaced report: the mailbox is read again under A from its first copy until a page with no frame ends the read, and the host gets each copy as new once, in stored order", async () => {
      const user = LANE.backBacklog;
      const standIn = await standInFor(user, "lane-back-backlog");
      const start = standIn.position;
      const second = Promise.withResolvers<void>();
      const change = thereAndBack();
      let copies: RoleCopyStored[] = [];
      const run = await begin(user, standIn, {
        reconnects: true,
        bounds: TEN_PAGES,
        beforeAnswer: async ({ request }) => {
          if (request.position === copies[99]?.sequence) await second.promise;
        },
        beforeReport: change.beforeReport,
      });
      const { clock, reads, session } = run;
      const identity = await cluster.mailboxStreamId();
      await requestsAnswered(clock, periods);
      await holdAndRead(run, standIn);
      rowDrivesRetries(clock);
      const tails = await refuseTails(service, user);
      await run.cut();
      await tails.refused();
      copies = await backlog(standIn, 250);
      await tails.release(clock);
      await until("the second page served", () => reads.pages.length === 3);
      await taken(session, "the session took the second page's frames");
      const firstPage = copies.slice(0, 100);
      await until(
        "the first page's receipts",
        () => session.counters().receipts.completed === firstPage.length
      );
      expect(reads.requests.slice(1).map(({ request }) => request.position)).toEqual([
        start,
        copies[99]?.sequence as bigint,
      ]);
      try {
        await change.go(clock, user, identity);
        expect(run.log).toEqual(applied(firstPage));
      } finally {
        change.answerReport();
        second.resolve();
      }
      await until(
        "every copy's receipt under A",
        () => session.counters().receipts.completed === firstPage.length + copies.length
      );
      const closing = await until("the page with no frame that ends the read", () =>
        reads.pages.find(({ request }) => request.position === copies[249]?.sequence)
      );
      await requestsAnswered(clock, periods);
      await taken(session, "the session took the last page's answer");
      const asked = reads.requests.length;
      passDelay(clock);
      await taken(session, "the session acted on any read it delayed");
      expect(reads.requests).toHaveLength(asked);
      expect(reads.requests.at(-1)?.request).toEqual(closing.request);
      expect([closing.answer.frames, closing.answer.last_seq]).toEqual([
        0,
        copies[249]?.sequence as bigint,
      ]);
      expect(reads.requests.slice(-4).map(({ request }) => request.position)).toEqual([
        0n,
        copies[99]?.sequence as bigint,
        copies[199]?.sequence as bigint,
        copies[249]?.sequence as bigint,
      ]);
      expect(run.log).toEqual([
        ...applied(firstPage),
        ...change.reports(user, identity),
        ...firstPage.map(
          (copy): Handed => ({ item: "copy", key: copy.digest, answer: "already-applied" })
        ),
        ...applied(copies.slice(100)),
      ]);
      expect(receiptLog(standIn).map(({ seq, outcome }) => [seq, outcome])).toEqual(
        [...firstPage, ...copies].map((copy) => [copy.sequence, "success"])
      );
    });
  }
);
