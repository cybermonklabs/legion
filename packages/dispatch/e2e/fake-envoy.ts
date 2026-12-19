import {
  type ExpectsReply,
  NO_LIVE_SESSION,
  parseRoleToken,
  ROLE_TOPIC_PREFIX,
  topicForms,
} from "@legion/contracts";
import { connect, type KV, type NatsConnection, StringCodec } from "nats";
import type { TmuxPlace } from "../web/src/api/types";
import {
  dispatchPostRefusal,
  keptAnswer,
  noSourceSessionRefusal,
  type PublishedMessage,
  roleHolderRefusal,
} from "./fake-envoy-publish";
import { harnessPorts } from "./harness-ports";

interface FakeSession {
  readonly session_id: string;
  readonly title: string;
  readonly dir?: string;
  readonly machine_id?: string;
  // The session's real machine, as its own Envoy plugin reports it; the real listener falls
  // back to machine_id when this is absent (an older plugin), which this fixture mirrors below.
  readonly host?: string;
  /** The pane this session sits in, as its own plugin reported it with its registration; the
   *  listener answers it unchanged, which `asSeen` mirrors by spreading the seeded session
   *  whole. Absent for a session in no pane. */
  readonly tmux_place?: TmuxPlace;
  readonly roles?: readonly string[];
  readonly capabilities?: readonly string[];
  readonly last_seen?: number;
}

interface SentMessage {
  readonly target_session: string;
  readonly source: string;
  readonly message: string;
  readonly payload: string;
  readonly idempotency_key: string;
  readonly urgency: string;
  readonly expects_reply: ExpectsReply;
  /** The sender asked for a session that is running now: a stopped target is refused rather
   *  than stored for. Dispatch leaves it out of every send but the live view's model and thinking
   *  switch. */
  readonly connected_only?: boolean;
}

/** One message the outbox published on a session's agent subject, as this listener read it off
 *  the bus (`busFrames` below): the subject it came on, the session that subject names - its last
 *  token - and the envelope it carried, the message's JSON (contracts.Envelope), or its text
 *  where it is not JSON. */
interface BusFrame {
  readonly subject: string;
  readonly session: string;
  readonly envelope: unknown;
}

/** A persisted interest row, served as seeded. `updated_at` is the row's own last write;
 *  `last_seen` is the session's last heartbeat as the listener still knows it, which a listener
 *  that restarted since the session ended sends no value for. */
interface FakeInterest {
  session_id: string;
  topics: string[];
  updated_at?: number;
  last_seen?: number;
}

/** What this fixture's session store holds under an id, which is a separate question from
 *  whether the listener's in-memory list currently names it. The real listener answers
 *  `GET /v1/sessions` out of that list alone and `GET /v1/registry/<id>` by reading the session
 *  bucket through, so the two disagree while the cache refills: `present` with the id dropped
 *  from the live set is exactly that window, and only `absent` is a session that has really
 *  ended. `unreadable` is the bucket read that did not answer at all. */
type SessionRecord = "present" | "absent" | "unreadable";

/** The state the listener's own record puts a session in, which it judges from that record's
 *  last registration and carries on every row and per-session answer: `live` within the live
 *  window, `unresponsive` past it and inside the gone horizon. A `gone` session is one no
 *  answer names at all, which this fixture models with `setSessionRecord(id, "absent")`, so it
 *  is not a state a seeded session can be put in. */
type SessionState = "live" | "unresponsive";

const SESSION_STATES: readonly SessionState[] = ["live", "unresponsive"];

/** How the listener answers a send to a session. `200` takes it. `404` is its "no live session"
 *  refusal: Dispatch then publishes a targeted message on the session's agent subject itself and
 *  records the attempt queued, while a mention's attempt fails. `503` is the listener behind its
 *  starting gate (`service starting`, packages/envoy/cmd/listener/starting_gate.go startingGate):
 *  Dispatch tries it again through its take-over window and then records the attempt failed, which
 *  is the failure a row stages to read a failed card and its Retry. */
type SendStatus = 200 | 404 | 503;

const SEND_STATUSES: readonly SendStatus[] = [200, 404, 503];

/** What a send's answer says of its target's connection, in the `state` it carries beside
 *  `recipient_state` (packages/envoy/cmd/listener/api.go, sendHandler): `connected` is a session
 *  whose plugin holds its relay subject, `stopped` one the listener knows and that is not
 *  running - an entry whose probe found no plugin, or no entry and a known-session record. A
 *  message sent to a stopped session is stored for its own consumer, not refused. It is never a
 *  `SessionState`: what the record's age says and whether a plugin is running are two questions.
 *  A per-session read that asks for `stopped` answers a session known only by its record with
 *  `state: "stopped"` too. */
type ConnectionState = "connected" | "stopped";

/** The last heartbeat a stopped session's known-session record carries when its seed sets none.
 *  Fixed, because nothing about a stopped session is live: the record is what the listener kept
 *  after it ended. */
const STOPPED_LAST_SEEN = 1762000000000;

/** How the listener answers its two list reads, `GET /v1/sessions` and `GET /v1/interests/`.
 *  `ok` answers them from the fixture. `refilling` is the real listener's answer while its copy
 *  of a bucket cannot be served (packages/envoy/cmd/listener writeListRefilling): 503,
 *  `Retry-After: 5` and code `refilling`, which Dispatch reports as ENVOY_REFILLING. `down` is a
 *  listener that could not answer the read at all: a 503 that carries no code, which Dispatch
 *  reports as ENVOY_UNAVAILABLE - a plain status without the code is never the refilling answer.
 *  Every other route answers as it does in `ok`. */
type ListsState = "ok" | "refilling" | "down";

const LISTS_STATES: readonly ListsState[] = ["ok", "refilling", "down"];

/** The `Retry-After` the real listener's refilling answer carries, in seconds, which this one
 *  answers with unless a test set its own (`/__fixture/lists`'s `retry_after_seconds`): a row that
 *  waits through several refilling reads waits each one's retries, and only the row that pins
 *  what Dispatch passes on needs the listener's own figure. */
const LISTENER_REFILLING_RETRY_AFTER_SECONDS = 5;

/** The listener's list answer for a state other than `ok`. */
function listRefusal(lists: Exclude<ListsState, "ok">, retryAfterSeconds: number): Response {
  if (lists === "refilling") {
    return Response.json(
      { code: "refilling", error: "envoy: the agent list is refilling; try again in a moment" },
      { headers: { "Retry-After": String(retryAfterSeconds) }, status: 503 }
    );
  }
  return Response.json(
    { error: "envoy: the message bus did not answer: nats: no responders available" },
    { status: 503 }
  );
}

/** Every piece of fixture state this listener holds. `PUT /__fixture/reset` replaces it whole, so
 *  a field added here is cleared with the rest without being listed anywhere else; the session
 *  reseed replaces it whole too, so a field that is to outlive a reseed - the persisted interests
 *  are one - is carried over by name in that handler. A handler reads its request body before it
 *  touches `state`: a write through a `state` read before that await lands in an object a reseed
 *  may already have dropped. */
interface FakeEnvoyState {
  readonly sessions: FakeSession[];
  readonly liveSessions: Set<string>;
  /** What the session store holds per id; an id named by no entry here is `present`, the state
   *  a seeded session starts in. */
  readonly records: Map<string, SessionRecord>;
  /** The state the listener's record puts each session in; an id named by no entry here is
   *  `live`, the state a seeded session starts in. */
  readonly states: Map<string, SessionState>;
  /** The ids the listener knows only by a known-session record: it holds no registry entry for
   *  any of them, so a per-session read with `stopped` in its `include=` list answers the record,
   *  every other read answers the 404, and a send is stored for it and answered `stopped`. */
  readonly stoppedSessions: Set<string>;
  /** What a send to a session with a registry entry answers of its connection, for the one case
   *  a registry read cannot show: an entry still in place when Dispatch resolved it whose process
   *  had gone by the send, which the listener's probe finds. An id named by no entry here is
   *  `connected`. */
  readonly sendStates: Map<string, ConnectionState>;
  readonly sendStatuses: Map<string, SendStatus>;
  /** How long a send to a session is held before it is answered, in milliseconds, as a listener
   *  slow to take it would; an id named by no entry here is answered at once. */
  readonly sendDelays: Map<string, number>;
  interests: FakeInterest[];
  /** The answering flag every Legion project last stated (`project.<legion_project>`); false, as
   *  for a project that stated none, until a test sets it. While it is set, the role lookup's 404
   *  of a Legion role token carries `answering: true` and a Legion agent that has gone is handed
   *  to its daemon (`handsOff`). A session reseed keeps it. */
  legionAnswering: boolean;
  /** The seeded sessions that are Legion agents, of a project whose flag is `legionAnswering`:
   *  the listener's own record of them, which no route of this listener answers. Cleared with the
   *  session seed. */
  readonly legionAgents: Set<string>;
  readonly sentMessages: SentMessage[];
  /** Every publish the publish route took, in order, a refused one included. */
  readonly publishes: PublishedMessage[];
  /** (idempotency key, recipient) pairs this stand-in has already published, the stream's own
   *  duplicate window for the life of the fixture. Cleared with the session seed. */
  readonly publishedKeys: Set<string>;
  readonly unsubscribeCalls: unknown[];
  lists: ListsState;
  /** The `Retry-After` of a refilling answer, `LISTENER_REFILLING_RETRY_AFTER_SECONDS` unless a
   *  test set its own with the list state. */
  listsRetryAfterSeconds: number;
  /** What the outbox published on the agent subjects since the last reset, oldest first, read
   *  off the bus (`readBusFrames`). Empty in a listener started with no bus, whose read of them
   *  is refused. A session reseed keeps them: they are the bus's, and a row that reseeds while it
   *  waits for a frame would otherwise lose it. */
  readonly busFrames: BusFrame[];
}

function emptyState(): FakeEnvoyState {
  return {
    busFrames: [],
    interests: [],
    legionAgents: new Set(),
    legionAnswering: false,
    lists: "ok",
    listsRetryAfterSeconds: LISTENER_REFILLING_RETRY_AFTER_SECONDS,
    liveSessions: new Set(),
    publishedKeys: new Set(),
    publishes: [],
    records: new Map(),
    sendDelays: new Map(),
    sendStates: new Map(),
    sendStatuses: new Map(),
    sentMessages: [],
    sessions: [],
    states: new Map(),
    stoppedSessions: new Set(),
    unsubscribeCalls: [],
  };
}

let state = emptyState();

/** A row in the real registry always carries a recent `last_seen` (the heartbeat). A seed that
 *  omits it means "live now", so it is stamped on every read rather than once at seeding: a
 *  session seeded into a long-lived harness (one started by hand and reused with
 *  `DISPATCH_E2E_REUSE_SERVERS=1`) would otherwise fall under `Quiet` ten minutes later. Only a
 *  seed that sets `last_seen` can be stale. One read stamps every row with the same `now`, so
 *  sessions seeded together tie, as the server's sorts by `last_seen` expect of one read. */
function asSeen(session: FakeSession, now: number): FakeSession {
  return { last_seen: now, ...session, host: session.host ?? session.machine_id };
}

/** A session as an answer carries it: seen, and with the state the listener judged it to be in,
 *  which every row and every per-session answer of the real listener names. */
function asAnswered(session: FakeSession, now: number): FakeSession & { state: SessionState } {
  return { ...asSeen(session, now), state: stateOf(session.session_id) };
}

function stateOf(sessionID: string): SessionState {
  return state.states.get(sessionID) ?? "live";
}

/** Whether this listener names a session as running. The live set is the listener's in-memory
 *  cache, which a test drops a session from to model that cache refilling; a session whose record
 *  is `absent` has really ended, and one the test stopped is known only by its known-session
 *  record, and then no answer may name it as running however the live set stands. An
 *  unresponsive session is named too: it has missed its heartbeats, it has not ended, and the
 *  listener still holds its record (dispatch://INFRA-392). */
function isLive(sessionID: string): boolean {
  return (
    state.liveSessions.has(sessionID) &&
    state.records.get(sessionID) !== "absent" &&
    !state.stoppedSessions.has(sessionID)
  );
}

/** What `GET /v1/registry/<id>?include=unresponsive,stopped` answers for a session the listener
 *  knows only by its known-session record: that record's own fields and nothing it does not hold.
 *  It carries no port and no host, not even empty ones, because a session that is not running has
 *  no address to be reached at. */
function stoppedBody(session: FakeSession): object {
  return {
    capabilities: session.capabilities ?? [],
    last_seen: session.last_seen ?? STOPPED_LAST_SEEN,
    session_id: session.session_id,
    state: "stopped",
    title: session.title,
    topics: [],
  };
}

/** What a send to this session answers of its connection: `stopped` for a session known only by
 *  its record, else what the test said of its entry, else `connected`. */
function sendConnection(sessionID: string): ConnectionState {
  if (state.stoppedSessions.has(sessionID)) return "stopped";
  return state.sendStates.get(sessionID) ?? "connected";
}

/** Whether the listener hands a send to `sessionID` to the session's Legion daemon rather than
 *  refusing or storing it (handOffToLegion in packages/envoy/cmd/listener/legion_handoff.go): the
 *  session is a Legion agent's (`legionAgents`), the Legion projects answer (`legionAnswering`),
 *  and it is gone, with no registry entry - its record is absent, or the listener knows it only by
 *  its known-session record. An unresponsive session is not gone: it keeps its stored messages.
 *  The per-session read's 404 says so by the same test (`handoff`, legionHandoff.handsOffSession).
 */
function handsOff(sessionID: string): boolean {
  return (
    state.legionAnswering &&
    state.legionAgents.has(sessionID) &&
    (state.records.get(sessionID) === "absent" || state.stoppedSessions.has(sessionID))
  );
}

/** Whether the stream already holds this send. The real listener publishes under a JetStream
 *  MsgId built from the idempotency key and the recipient, so a repeat of a key the stream already
 *  holds is suppressed and answered `duplicate`; modelling that here is what lets an e2e see the
 *  duplicate wording. Records the send's key either way. */
function streamDuplicate(message: SentMessage): boolean {
  const streamKey = `${message.idempotency_key}@${message.target_session}`;
  const duplicate = state.publishedKeys.has(streamKey);
  state.publishedKeys.add(streamKey);
  return duplicate;
}

/** Whether the `include` selector asks for `asked`, as the real listener reads it
 *  (`cmd/listener/api.go` includeUnresponsive): a comma-separated list, and an unknown value is
 *  ignored rather than refused. Both session routes and the role lookup take `unresponsive`, and
 *  without it an unresponsive session is answered for by none of them, as a caller that never
 *  heard of the state would expect. Only the per-session route takes `stopped`, and without it a
 *  session known only by its record is the 404 it always was: Dispatch asks for it on a
 *  delivery's read alone. */
function includes(url: URL, asked: "unresponsive" | "stopped"): boolean {
  return (url.searchParams.get("include") ?? "").split(",").includes(asked);
}

/** The ids a session list read names in its `ids` selector, or undefined for a read that names
 *  none and so lists every session: the real listener's reading (`cmd/listener/api.go`
 *  sessionQueryIDs), a comma-separated list, each trimmed, blanks left out, where naming none
 *  selects none. */
function askedIds(url: URL): Set<string> | undefined {
  const selector = url.searchParams.get("ids");
  if (selector === null) return undefined;
  return new Set(
    selector
      .split(",")
      .map((id) => id.trim())
      .filter((id) => id !== "")
  );
}

/** Whether the NATS subject pattern `pattern` matches `subject`, as the listener's routing.Match
 *  reads it: `*` is one token, `>` the rest, one token or more. */
function subjectMatches(pattern: string, subject: string): boolean {
  const tokens = subject.split(".");
  const parts = pattern.split(".");
  for (const [index, part] of parts.entries()) {
    if (part === ">") return tokens.length > index;
    if (index >= tokens.length || (part !== "*" && part !== tokens[index])) return false;
  }
  return parts.length === tokens.length;
}

/** The topics of `topics` that deliver a message published on `subject`, in their order: the real
 *  listener's narrowing of an interest read by `subject` (store.MatchingTopics), a form of the
 *  topic as a pattern against the subject. */
function matchingTopics(topics: readonly string[], subject: string): string[] {
  return topics.filter((topic) => topicForms(topic).some((form) => subjectMatches(form, subject)));
}

/** The live holder of `role`, as this listener's role lookup names it: the first seeded session
 *  that is running and lists the role. */
function liveHolder(role: string): FakeSession | undefined {
  return state.sessions.find(
    (session) => state.liveSessions.has(session.session_id) && session.roles?.includes(role)
  );
}

/** Whether `role` is the role token of a Legion agent of an issue,
 *  `legion-<legion_project>-<issue>-<role>`, the only role whose project's flag the listener's
 *  role lookup reads (legionHandoff.roleAnswers, legionclaim.CutClaimToken). */
function isLegionRoleToken(role: string): boolean {
  const project = /^legion-([a-z0-9]+)-/.exec(role)?.[1];
  const parsed = project === undefined ? undefined : parseRoleToken(project, role);
  return parsed !== undefined && "issue" in parsed;
}

/** The bus the harness's Dispatch server publishes through: DISPATCH_E2E_NATS_URLS, which
 *  e2e/run-server.sh hands that server as its NATS_URLS, and which this listener inherits from the
 *  harness that starts both. Empty for a run with no bus. */
const busServers = (process.env.DISPATCH_E2E_NATS_URLS ?? "")
  .split(",")
  .map((server) => server.trim())
  .filter((server) => server !== "");

/** The answer of each fixture route that needs the bus, on a listener started with none. */
function noBus(): Response {
  return Response.json(
    { error: "this listener has no bus: DISPATCH_E2E_NATS_URLS is unset" },
    { status: 409 }
  );
}

/** This listener's one connection to the bus, which the role buckets and the read of the frames
 *  (`readBusFrames`) share. Opened at boot where there is a bus, before the listening line the
 *  harness waits for. */
let busConnection: Promise<NatsConnection> | undefined;

function connectedBus(): Promise<NatsConnection> {
  busConnection ??= connect({ servers: busServers });
  return busConnection;
}

/** The two buckets of the real listener's that Dispatch's outbox reads itself rather than asking
 *  this listener (packages/envoy/internal/roles, Buckets): the role claims, keyed by role, and the
 *  session registrations, keyed by session id (packages/envoy/internal/bus, RoleClaimBucket and
 *  SessionBucket). The outbox resolves a role route's holder from them, never from
 *  `GET /v1/roles/{role}`, so a role this listener names a holder for is still read unclaimed
 *  there until its claim is written on the bus too. Opened, and created where the bus holds
 *  neither, on the first claim a test asks for. */
let busBuckets: Promise<{ roles: KV; sessions: KV }> | undefined;

function roleBuckets(): Promise<{ roles: KV; sessions: KV }> {
  busBuckets ??= (async () => {
    const js = (await connectedBus()).jetstream();
    return {
      roles: await js.views.kv("envoy_roles"),
      sessions: await js.views.kv("envoy_sessions"),
    };
  })();
  return busBuckets;
}

const codec = StringCodec();

/** The session a role's claim on the bus names, "" for a role the bus holds no claim of or a
 *  claim that names no holder. */
async function claimedHolder(roles: KV, role: string): Promise<string> {
  const entry = await roles.get(role);
  if (entry === null || entry.operation !== "PUT") return "";
  const claim: unknown = JSON.parse(codec.decode(entry.value));
  return typeof claim === "object" &&
    claim !== null &&
    "holder_session_id" in claim &&
    typeof claim.holder_session_id === "string"
    ? claim.holder_session_id
    : "";
}

/** The read of what the outbox publishes for each session: one core subscription on every agent
 *  subject (`notifications.agent.>`, contracts.LegacyAgentSubject), on the connection the role
 *  buckets use, each message recorded in `state.busFrames` as it arrives, its session the
 *  subject's last token. It never replies: a stored publish and a role forward are each a
 *  request the stream answers with its acknowledgement (outbox/role.go, roleForward), and a
 *  subscriber that answered first would hand the outbox a reply that acknowledges nothing. A
 *  core subscription sees every publish, a repeat the stream drops by its MsgId included, which
 *  is the side to be wrong on for a row that counts copies. It is flushed before this listener
 *  says it is listening, so the bus holds it before the Dispatch server, which the harness starts
 *  after this listener, can publish anything. */
async function readBusFrames(): Promise<void> {
  const connection = await connectedBus();
  connection.subscribe("notifications.agent.>", {
    callback: (error, message) => {
      if (error !== null) {
        console.error(`fake envoy: the read of the bus's agent subjects ended: ${error.message}`);
        return;
      }
      const text = codec.decode(message.data);
      let envelope: unknown;
      try {
        envelope = JSON.parse(text);
      } catch {
        envelope = text;
      }
      const { subject } = message;
      state.busFrames.push({
        envelope,
        session: subject.slice(subject.lastIndexOf(".") + 1),
        subject,
      });
    },
  });
  await connection.flush();
}

if (busServers.length > 0) await readBusFrames();

// FAKE_ENVOY_PORT, or with it unset port 0, so the OS chooses; the line at the end reports the
// port bound, which e2e/harness-start.ts reads.
const server = Bun.serve({
  hostname: "127.0.0.1",
  port: harnessPorts().fakeEnvoy.port,
  async fetch(request) {
    const url = new URL(request.url);
    if (request.method === "GET" && url.pathname === "/v1/sessions") {
      if (state.lists !== "ok") return listRefusal(state.lists, state.listsRetryAfterSeconds);
      const now = Date.now();
      const unresponsive = includes(url, "unresponsive");
      const asked = askedIds(url);
      return Response.json(
        state.sessions
          .filter(
            (session) =>
              (asked === undefined || asked.has(session.session_id)) &&
              isLive(session.session_id) &&
              (unresponsive || stateOf(session.session_id) === "live")
          )
          .map((session) => asAnswered(session, now))
      );
    }
    if (request.method === "GET" && url.pathname.startsWith("/v1/roles/")) {
      const role = decodeURIComponent(url.pathname.slice("/v1/roles/".length));
      const holder = liveHolder(role);
      // The lookup's 404 of a role no live session holds says whether a Legion daemon takes a
      // send for it (listenerwire.RoleRefusal.Answering, legionHandoff.roleAnswers): true for a
      // Legion role token while the Legion projects answer, whether or not a session of the role
      // has run, and left out where it is false. The publish route's 404 never carries it.
      const answering = state.legionAnswering && isLegionRoleToken(role);
      // No holder is the real listener's unclaimed refusal, reason and claim revision included:
      // Dispatch reads a role lookup's 404 as no holder only where its body names a reason.
      if (holder === undefined) return roleHolderRefusal(role, undefined, { answering });
      const holderState = stateOf(holder.session_id);
      // An unresponsive holder keeps the role: the lookup refuses to answer with it unless the
      // caller asked for that state, and it releases nothing either way, as the real listener's
      // holder_lapsed refusal says (packages/envoy/cmd/listener/api.go).
      if (holderState === "unresponsive" && !includes(url, "unresponsive")) {
        return Response.json(
          {
            ...(answering ? { answering: true } : {}),
            claim_released: false,
            code: "holder_lapsed",
            error: `role ${role} is held by a session that is not live`,
            holder: holder.session_id,
            holder_state: holderState,
            last_seen: asSeen(holder, Date.now()).last_seen,
          },
          { status: 404 }
        );
      }
      return Response.json({
        ...asAnswered(holder, Date.now()),
        capabilities: holder.capabilities ?? [],
        holder: holder.session_id,
        holder_state: holderState,
        role,
        roles: holder.roles ?? [],
      });
    }
    // The real listener's per-session read goes through to the session bucket rather than to the
    // cache behind `GET /v1/sessions` (packages/envoy/cmd/listener/api.go, sessionEntryHandler),
    // so a session the cache has dropped is still answered here - and answering it warms the
    // cache, which is why a hit adds the id back to the live set: the send that follows the read
    // then finds it, as it does against the real listener. A session known only by its
    // known-session record is the one hit that does not: it is answered only to a read with
    // `stopped` in its `include=` list, it is not running, and nothing a read does starts it.
    if (request.method === "GET" && url.pathname.startsWith("/v1/registry/")) {
      const sessionID = decodeURIComponent(url.pathname.slice("/v1/registry/".length));
      const record = state.records.get(sessionID) ?? "present";
      if (record === "unreadable") {
        return Response.json(
          { error: "envoy: the message bus did not answer: nats: no responders available" },
          { headers: { "Retry-After": "1" }, status: 503 }
        );
      }
      const session = state.sessions.find((item) => item.session_id === sessionID);
      const stopped = state.stoppedSessions.has(sessionID);
      // A session the registry holds no entry for says whether a send to it would now go to its
      // Legion daemon, by the send's own test (`handsOff`), and leaves `handoff` out where it
      // would not (listenerwire.NoLiveSessionRefusal.Handoff).
      if (record === "absent" || session === undefined || (stopped && !includes(url, "stopped"))) {
        return Response.json(
          {
            error: `${NO_LIVE_SESSION} ${sessionID}`,
            ...(handsOff(sessionID) ? { handoff: true } : {}),
          },
          { status: 404 }
        );
      }
      if (stopped) return Response.json(stoppedBody(session));
      const answered = asAnswered(session, Date.now());
      // A session past the live window is the 404 it always was unless the caller asked for it
      // with include=unresponsive, and that refusal keeps the "no live session <id>" prefix
      // (NO_LIVE_SESSION) Dispatch classifies on, with the state and the heartbeat added beside it.
      if (answered.state === "unresponsive" && !includes(url, "unresponsive")) {
        return Response.json(
          {
            error: `${NO_LIVE_SESSION} ${sessionID}`,
            last_seen: answered.last_seen,
            state: answered.state,
          },
          { status: 404 }
        );
      }
      state.liveSessions.add(sessionID);
      return Response.json(answered);
    }
    if (request.method === "POST" && url.pathname === "/v1/messages/send") {
      const message = (await request.json()) as SentMessage;
      state.sentMessages.push(message);
      const delay = state.sendDelays.get(message.target_session) ?? 0;
      if (delay > 0) await Bun.sleep(delay);
      const sendStatus = state.sendStatuses.get(message.target_session);
      // A listener behind its starting gate answers every send so, whatever the session.
      if (sendStatus === 503) {
        return Response.json({ error: "service starting" }, { status: 503 });
      }
      // A send to a Legion agent its daemon answers for, once the agent has gone (`handsOff`), is
      // handed to that daemon ahead of the 404 and of the store for a stopped session, unless it
      // asked for a running session (sendHandler): answered 200 with the agent's session as
      // recipient, `recipient_state: "gone"` and no `state` or `last_seen`, since no session took
      // it and none was probed (handedOffSendResponse).
      if (
        sendStatus !== 404 &&
        message.connected_only !== true &&
        handsOff(message.target_session)
      ) {
        return Response.json({
          event_id: `envelope-${state.sentMessages.length}`,
          recipient: message.target_session,
          recipient_state: "gone",
          ...(streamDuplicate(message) ? { duplicate: true } : {}),
        });
      }
      const seeded = state.sessions.find(
        (session) => session.session_id === message.target_session
      );
      const known = state.stoppedSessions.has(message.target_session);
      if (
        sendStatus === 404 ||
        seeded === undefined ||
        (!known && !isLive(message.target_session))
      ) {
        return Response.json(
          { error: `${NO_LIVE_SESSION} ${message.target_session}` },
          { status: 404 }
        );
      }
      const connection = sendConnection(message.target_session);
      // A send that asked for a running session is refused rather than stored, which is what
      // the live view's model and thinking switch asks for: a line that applied at an unknown
      // later time is worse than none.
      if (connection === "stopped" && message.connected_only === true) {
        return Response.json({ error: "the session is stopped" }, { status: 409 });
      }
      const duplicate = streamDuplicate(message);
      // recipient_state is what the recipient's record said when the send was accepted: a
      // session that has missed its heartbeats is still sent to, and its message waits. One known
      // only by its known-session record has no registry entry, so it reads `gone`. `state` is its
      // connection beside that: a stopped session's message is stored for it and handed over when
      // it runs again, which Dispatch records as a queued attempt, and `last_seen` is then the
      // heartbeat of whichever the answer came from, the record or the entry.
      return Response.json({
        event_id: `envelope-${state.sentMessages.length}`,
        recipient: message.target_session,
        recipient_state: known ? "gone" : stateOf(message.target_session),
        state: connection,
        ...(duplicate ? { duplicate: true } : {}),
        ...(connection === "stopped"
          ? {
              last_seen: known
                ? (seeded.last_seen ?? STOPPED_LAST_SEEN)
                : asSeen(seeded, Date.now()).last_seen,
            }
          : {}),
      });
    }
    // The publish route (packages/envoy/cmd/listener/api.go publishHandler, confirmed.go
    // roleSend) for the one kind of topic Dispatch publishes to, a role's: a live holder of the
    // role takes the message, answered 200 naming it; a role no live session holds - nobody claims
    // it, or its holder is unresponsive - keeps it on the role's kept lane for the role's next
    // holder, answered 202 `kept` with the end of the copy's hour, unless the publish asked
    // `keep: false`, which keeps nothing and is answered with the role lookup's 404 - unclaimed,
    // or holder_lapsed naming the holder whose claim stands (roleHolderRefusal; roleSend.noHolder,
    // roleSend.kept). A publish that names no source session keeps nothing either unless it
    // delivers a Dispatch post (`dispatch_post`), since no dead letter could report its copy's
    // end: it is the same 404, its error saying why (noSourceSessionRefusal). A post the route
    // does not take is refused 400 before anything else is read (dispatchPostRefusal). Every
    // publish is recorded, a refused one included; a topic other than a role's is refused, since
    // nothing here publishes to one. This listener hands no role publish to a Legion daemon, as
    // the real route does, ahead of the keep and the 404, for a role whose newest Legion agent has
    // gone while its project answers (roleSend.noHolder): its answers are the real route's for a
    // role publish for which no handoff succeeds.
    if (request.method === "POST" && url.pathname === "/v1/messages/publish") {
      const published = (await request.json()) as PublishedMessage;
      state.publishes.push(published);
      const postRefusal = dispatchPostRefusal(published);
      if (postRefusal !== undefined) return postRefusal;
      if (!published.topic.startsWith(ROLE_TOPIC_PREFIX)) {
        return Response.json(
          { error: `this fake listener publishes to role topics alone, not ${published.topic}` },
          { status: 400 }
        );
      }
      const role = published.topic.slice(ROLE_TOPIC_PREFIX.length);
      const eventID = `publish-${state.publishes.length}`;
      const holder = liveHolder(role);
      const holderState = holder === undefined ? undefined : stateOf(holder.session_id);
      if (holder !== undefined && holderState === "live") {
        return Response.json({
          event_id: eventID,
          holder: holder.session_id,
          holder_state: holderState,
          topic: published.topic,
        });
      }
      const answered = holder === undefined ? undefined : asAnswered(holder, Date.now());
      if (published.keep === false) {
        return roleHolderRefusal(role, answered);
      }
      if (!published.source_session && published.dispatch_post === undefined) {
        return noSourceSessionRefusal(role, answered);
      }
      return keptAnswer(published, eventID, answered);
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/reset") {
      state = emptyState();
      return Response.json({ ok: true });
    }
    // What the outbox published on each session's agent subject since the last reset, which this
    // listener read off the bus (`readBusFrames`), `?session=<id>` narrowing it to one session. A
    // listener started with no bus has read nothing and never will, which is 409, as the role
    // claims' routes answer: a row that reads it is a row whose stack has no bus, which is a
    // failure of that row and never a skip.
    if (request.method === "GET" && url.pathname === "/__fixture/bus-frames") {
      if (busServers.length === 0) return noBus();
      const session = url.searchParams.get("session");
      return Response.json(
        session === null
          ? state.busFrames
          : state.busFrames.filter((frame) => frame.session === session)
      );
    }
    // A reseed starts the sessions over (their live set, send statuses, sends, publishes and
    // duplicate window) and keeps the persisted subscriptions, the list answer and what the Legion
    // projects last stated, which a test sets on their own.
    if (request.method === "PUT" && url.pathname === "/__fixture/sessions") {
      const sessions = (await request.json()) as FakeSession[];
      const ids = sessions.map((session) => session.session_id);
      state = {
        ...emptyState(),
        busFrames: state.busFrames,
        interests: state.interests,
        legionAnswering: state.legionAnswering,
        lists: state.lists,
        listsRetryAfterSeconds: state.listsRetryAfterSeconds,
        liveSessions: new Set(ids),
        sendStatuses: new Map(ids.map((id) => [id, 200] as const)),
        sessions,
        unsubscribeCalls: state.unsubscribeCalls,
      };
      return Response.json({ ok: true });
    }
    // The claim of a role on the bus, as the real listener writes it when a session claims the
    // role (packages/envoy/internal/store, RoleClaim): the holder is the live holder this
    // listener's own lookup names, whose registration is written beside it, live from now, so
    // Dispatch's outbox forwards a role route to that session and records it as the role's
    // holder. A second claim of the same role, once a test has moved the lookup to another
    // holder, names the first as previous_session_id. A role with no live holder is 404, and a
    // listener started with no bus (DISPATCH_E2E_NATS_URLS unset) is 409, writing nothing.
    if (request.method === "PUT" && url.pathname.startsWith("/__fixture/role-claims/")) {
      const role = decodeURIComponent(url.pathname.slice("/__fixture/role-claims/".length));
      const holder = liveHolder(role);
      if (holder === undefined) {
        return Response.json({ error: `no live holder for role ${role}` }, { status: 404 });
      }
      if (busServers.length === 0) return noBus();
      const { roles, sessions } = await roleBuckets();
      const previous = await claimedHolder(roles, role);
      const now = Date.now();
      await sessions.put(
        holder.session_id,
        codec.encode(
          JSON.stringify({
            capabilities: holder.capabilities ?? [],
            dir: holder.dir ?? "",
            host: holder.host ?? holder.machine_id,
            machine_id: holder.machine_id ?? "",
            port: 0,
            title: holder.title,
            updated_at: now,
          })
        )
      );
      await roles.put(
        role,
        codec.encode(
          JSON.stringify({
            claimed_at: now,
            holder_session_id: holder.session_id,
            previous_session_id: previous,
            renewed_at: now,
          })
        )
      );
      return Response.json({ holder: holder.session_id, previous, role });
    }
    // The release of a role's claim on the bus and of the registration of the session it named,
    // which a test that claimed a role makes before it ends: the claims are the bus's and outlive
    // this listener's fixture, so neither a reseed nor a reset removes them.
    if (request.method === "DELETE" && url.pathname.startsWith("/__fixture/role-claims/")) {
      const role = decodeURIComponent(url.pathname.slice("/__fixture/role-claims/".length));
      if (busServers.length === 0) return noBus();
      const { roles, sessions } = await roleBuckets();
      const released = await claimedHolder(roles, role);
      if (released !== "") {
        await roles.delete(role);
        await sessions.delete(released);
      }
      return Response.json({ released, role });
    }
    // The answering flag the Legion projects last stated.
    if (request.method === "PUT" && url.pathname === "/__fixture/legion-answering") {
      const body = (await request.json()) as { answering?: unknown };
      if (typeof body.answering !== "boolean") {
        return Response.json({ error: "answering must be true or false" }, { status: 400 });
      }
      state.legionAnswering = body.answering;
      return Response.json({ answering: state.legionAnswering });
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/lists") {
      const body = (await request.json()) as { retry_after_seconds?: number; state?: ListsState };
      if (body.state === undefined || !LISTS_STATES.includes(body.state)) {
        return Response.json({ error: "state must be ok, refilling or down" }, { status: 400 });
      }
      const retryAfter = body.retry_after_seconds ?? LISTENER_REFILLING_RETRY_AFTER_SECONDS;
      if (!Number.isInteger(retryAfter) || retryAfter < 1) {
        return Response.json(
          { error: "retry_after_seconds must be a whole number of seconds, 1 or more" },
          { status: 400 }
        );
      }
      state.lists = body.state;
      state.listsRetryAfterSeconds = retryAfter;
      return Response.json({ retry_after_seconds: retryAfter, state: state.lists });
    }
    if (request.method === "PATCH" && url.pathname.startsWith("/__fixture/sessions/")) {
      const sessionID = decodeURIComponent(url.pathname.slice("/__fixture/sessions/".length));
      const body = (await request.json()) as {
        legion_agent?: boolean;
        live?: boolean;
        record?: SessionRecord;
        send_delay_ms?: number;
        send_state?: ConnectionState;
        send_status?: SendStatus;
        state?: SessionState;
        stopped?: boolean;
        last_seen?: number;
      };
      if (!state.sessions.some((session) => session.session_id === sessionID)) {
        return Response.json({ error: `unknown fixture session ${sessionID}` }, { status: 404 });
      }
      if (body.legion_agent !== undefined) {
        // A Legion agent's session is one the listener hands a send to its daemon for once it has
        // gone, while the Legion projects answer (`handsOff`).
        if (body.legion_agent) state.legionAgents.add(sessionID);
        else state.legionAgents.delete(sessionID);
      }
      if (body.live !== undefined) {
        if (body.live) state.liveSessions.add(sessionID);
        else state.liveSessions.delete(sessionID);
      }
      if (body.send_status !== undefined) {
        if (!SEND_STATUSES.includes(body.send_status)) {
          return Response.json({ error: "send_status must be 200, 404 or 503" }, { status: 400 });
        }
        state.sendStatuses.set(sessionID, body.send_status);
      }
      if (body.send_delay_ms !== undefined) {
        if (!Number.isInteger(body.send_delay_ms) || body.send_delay_ms < 0) {
          return Response.json(
            { error: "send_delay_ms must be a whole number of milliseconds, 0 or more" },
            { status: 400 }
          );
        }
        state.sendDelays.set(sessionID, body.send_delay_ms);
      }
      if (body.record !== undefined) {
        if (!["absent", "present", "unreadable"].includes(body.record)) {
          return Response.json(
            { error: "record must be present, absent or unreadable" },
            { status: 400 }
          );
        }
        state.records.set(sessionID, body.record);
        // An ended session is gone from the cache as well as from the store, so a test that
        // asks for the genuine absence gets both at once rather than having to say it twice.
        if (body.record === "absent") state.liveSessions.delete(sessionID);
      }
      if (body.stopped !== undefined) {
        // A session that is not running is out of the listener's in-memory list as well as
        // out of its registry, so a test that stops one gets both at once.
        if (body.stopped) {
          state.stoppedSessions.add(sessionID);
          state.liveSessions.delete(sessionID);
        } else {
          state.stoppedSessions.delete(sessionID);
          state.liveSessions.add(sessionID);
        }
      }
      if (body.send_state !== undefined) {
        if (body.send_state !== "connected" && body.send_state !== "stopped") {
          return Response.json(
            { error: "send_state must be connected or stopped" },
            { status: 400 }
          );
        }
        state.sendStates.set(sessionID, body.send_state);
      }
      if (body.state !== undefined) {
        if (!SESSION_STATES.includes(body.state)) {
          return Response.json({ error: "state must be live or unresponsive" }, { status: 400 });
        }
        state.states.set(sessionID, body.state);
      }
      if (body.last_seen !== undefined) {
        // The heartbeat an answer reports, which is what a reader of an unresponsive session
        // dates its silence by and what Dispatch adds its claim grace to. Writing it on the
        // seeded row keeps `asSeen` from stamping the read's own time over it.
        if (!Number.isInteger(body.last_seen) || body.last_seen <= 0) {
          return Response.json(
            { error: "last_seen must be a positive whole number of epoch milliseconds" },
            { status: 400 }
          );
        }
        const index = state.sessions.findIndex((session) => session.session_id === sessionID);
        const seeded = state.sessions[index];
        if (seeded !== undefined) {
          state.sessions[index] = { ...seeded, last_seen: body.last_seen };
        }
      }
      return Response.json({
        last_seen: state.sessions.find((session) => session.session_id === sessionID)?.last_seen,
        legion_agent: state.legionAgents.has(sessionID),
        live: state.liveSessions.has(sessionID),
        record: state.records.get(sessionID) ?? "present",
        send_delay_ms: state.sendDelays.get(sessionID) ?? 0,
        send_state: sendConnection(sessionID),
        send_status: state.sendStatuses.get(sessionID) ?? 200,
        session_id: sessionID,
        state: stateOf(sessionID),
        stopped: state.stoppedSessions.has(sessionID),
      });
    }
    if (request.method === "GET" && url.pathname === "/__fixture/sends") {
      return Response.json(state.sentMessages);
    }
    if (request.method === "GET" && url.pathname === "/__fixture/publishes") {
      return Response.json(state.publishes);
    }
    // A read by `subject` answers the rows with a topic that delivers it, each narrowed to those
    // topics, as the real listener does.
    if (request.method === "GET" && url.pathname === "/v1/interests/") {
      if (state.lists !== "ok") return listRefusal(state.lists, state.listsRetryAfterSeconds);
      const subject = url.searchParams.get("subject");
      if (subject === null || subject === "") return Response.json(state.interests);
      return Response.json(
        state.interests.flatMap((interest) => {
          const topics = matchingTopics(interest.topics, subject);
          return topics.length === 0 ? [] : [{ ...interest, topics }];
        })
      );
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/interests") {
      const interests = (await request.json()) as FakeInterest[];
      state.interests = interests;
      return Response.json({ ok: true });
    }
    // The real Dispatch server (packages/envoy/internal/dispatch/envoy/client.go's
    // Interest method) looks up one session's persisted topics before unsubscribing
    // it, so this must resolve even though only the bare list is seeded directly. A read by
    // `subject` answers the row with only the topics that deliver it, none where none does.
    if (request.method === "GET" && url.pathname.startsWith("/v1/interests/")) {
      const sessionId = decodeURIComponent(url.pathname.slice("/v1/interests/".length));
      const interest = state.interests.find((item) => item.session_id === sessionId);
      if (interest === undefined) {
        return new Response("not found", { status: 404 });
      }
      const subject = url.searchParams.get("subject");
      if (subject === null || subject === "") return Response.json(interest);
      return Response.json({ ...interest, topics: matchingTopics(interest.topics, subject) });
    }
    if (request.method === "POST" && url.pathname === "/v1/interests/unsubscribe") {
      const body = (await request.json()) as { session_id: string; topics: string[] };
      state.unsubscribeCalls.push(body);
      const interest = state.interests.find((item) => item.session_id === body.session_id);
      if (interest !== undefined) {
        interest.topics = interest.topics.filter((topic) => !body.topics.includes(topic));
      }
      return Response.json({ removed: body.topics });
    }
    if (request.method === "GET" && url.pathname === "/__fixture/unsubscribe-calls") {
      return Response.json(state.unsubscribeCalls);
    }
    if (url.pathname === "/healthz") return Response.json({ ok: true });
    return new Response("not found", { status: 404 });
  },
});

console.log(`fake envoy listener on 127.0.0.1:${server.port}`);
