import {
  canonicalRole,
  claimProject,
  NO_LIVE_SESSION,
  parseRoleToken,
  ROLE_TOPIC_PREFIX,
  roleClaimKey,
  topicForms,
} from "@legion/contracts";
import { type KV, Kvm } from "@nats-io/kv";
import type { NatsConnection } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import {
  dispatchPostRefusal,
  keptAnswer,
  noSourceSessionRefusal,
  type PublishedMessage,
  roleHolderRefusal,
} from "./fake-envoy-publish";
import {
  answerDispatch,
  type HeldSession as FakeSession,
  type SendOutcome,
  type SentMessage,
  type SessionFacts,
  type SessionRow,
} from "./fake-envoy-sessions";
import { harnessPorts } from "./harness-ports";
import { subjectMatches } from "./subject-matches";

interface BusFrame {
  readonly subject: string;
  readonly session: string;
  readonly envelope: unknown;
}

interface FakeInterest {
  session_id: string;
  topics: string[];
  updated_at?: number;
  last_seen?: number;
}

type SessionRecord = "present" | "absent" | "unreadable";

type SessionState = "live" | "unresponsive";

const SESSION_STATES: readonly SessionState[] = ["live", "unresponsive"];

type SendStatus = 200 | 404 | 503;

const SEND_STATUSES: readonly SendStatus[] = [200, 404, 503];

type ConnectionState = "connected" | "stopped";

const STOPPED_LAST_SEEN = 1762000000000;

type ListsState = "ok" | "refilling" | "down";

const LISTS_STATES: readonly ListsState[] = ["ok", "refilling", "down"];

const LISTENER_REFILLING_RETRY_AFTER_SECONDS = 5;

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

interface FakeEnvoyState {
  readonly sessions: FakeSession[];
  readonly liveSessions: Set<string>;
  readonly records: Map<string, SessionRecord>;
  readonly states: Map<string, SessionState>;
  readonly stoppedSessions: Set<string>;
  readonly sendStates: Map<string, ConnectionState>;
  readonly sendStatuses: Map<string, SendStatus>;
  readonly sendDelays: Map<string, number>;
  interests: FakeInterest[];
  legionAnswering: boolean;
  readonly legionAgents: Set<string>;
  readonly sentMessages: SentMessage[];
  readonly publishes: PublishedMessage[];
  readonly publishedKeys: Set<string>;
  readonly unsubscribeCalls: unknown[];
  lists: ListsState;
  listsRetryAfterSeconds: number;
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

function asSeen(session: FakeSession, now: number): FakeSession {
  return { last_seen: now, ...session, host: session.host ?? session.machine_id };
}

function asAnswered(session: FakeSession, now: number): FakeSession & { state: SessionState } {
  return { ...asSeen(session, now), state: stateOf(session.session_id) };
}

function stateOf(sessionID: string): SessionState {
  return state.states.get(sessionID) ?? "live";
}

function isLive(sessionID: string): boolean {
  return (
    state.liveSessions.has(sessionID) &&
    state.records.get(sessionID) !== "absent" &&
    !state.stoppedSessions.has(sessionID)
  );
}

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

function sendConnection(sessionID: string): ConnectionState {
  if (state.stoppedSessions.has(sessionID)) return "stopped";
  return state.sendStates.get(sessionID) ?? "connected";
}

function handsOff(sessionID: string): boolean {
  return (
    state.legionAnswering &&
    state.legionAgents.has(sessionID) &&
    (state.records.get(sessionID) === "absent" || state.stoppedSessions.has(sessionID))
  );
}

function streamDuplicate(message: SentMessage): boolean {
  const streamKey = `${message.idempotency_key}@${message.target_session}`;
  const duplicate = state.publishedKeys.has(streamKey);
  state.publishedKeys.add(streamKey);
  return duplicate;
}

function includes(url: URL, asked: "unresponsive" | "stopped"): boolean {
  return (url.searchParams.get("include") ?? "").split(",").includes(asked);
}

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

function matchingTopics(topics: readonly string[], subject: string): string[] {
  return topics.filter((topic) => topicForms(topic).some((form) => subjectMatches(form, subject)));
}

function liveHolder(role: string): FakeSession | undefined {
  return state.sessions.find(
    (session) => state.liveSessions.has(session.session_id) && session.roles?.includes(role)
  );
}

function roleOfTopic(topic: string): string | Error {
  const { project, name, legacy } = canonicalRole(topic.slice(ROLE_TOPIC_PREFIX.length));
  const claimed = claimProject(name, legacy ? undefined : project);
  return claimed instanceof Error ? claimed : roleClaimKey(claimed, name);
}

function isLegionRoleToken(role: string): boolean {
  const project = /^legion-([a-z0-9]+)-/.exec(role)?.[1];
  const parsed = project === undefined ? undefined : parseRoleToken(project, role);
  return parsed !== undefined && "issue" in parsed;
}

async function takeSend(message: SentMessage): Promise<SendOutcome> {
  state.sentMessages.push(message);
  const { connected_only, target_session } = message;
  const delay = state.sendDelays.get(target_session) ?? 0;
  if (delay > 0) await Bun.sleep(delay);
  const sendStatus = state.sendStatuses.get(target_session);
  if (sendStatus === 503) return "unavailable";
  if (sendStatus === 404) return "unknown";
  if (connected_only !== true && handsOff(target_session)) return "handed_off";
  const seeded = state.sessions.some((session) => session.session_id === target_session);
  if (!seeded || (!state.stoppedSessions.has(target_session) && !isLive(target_session))) {
    return "unknown";
  }
  return sendConnection(target_session);
}

function sessionRow(session: FakeSession): SessionRow {
  const { session_id } = session;
  const record = state.records.get(session_id) ?? "present";
  let held: SessionRow["state"] = stateOf(session_id);
  if (state.stoppedSessions.has(session_id)) held = "stopped";
  if (record === "absent") held = "unknown";
  return {
    handoff: handsOff(session_id),
    present: isLive(session_id),
    session: held === "stopped" ? { last_seen: STOPPED_LAST_SEEN, ...session } : session,
    state: held,
    unreadable: record === "unreadable",
  };
}

function unfollow(sessionID: string, topics: readonly string[]): void {
  state.unsubscribeCalls.push({ session_id: sessionID, topics });
  const interest = state.interests.find((item) => item.session_id === sessionID);
  if (interest !== undefined) {
    interest.topics = interest.topics.filter((topic) => !topics.includes(topic));
  }
}

function follows(subject: string): FakeInterest[] {
  return state.interests.flatMap((interest) => {
    const topics = matchingTopics(interest.topics, subject);
    return topics.length === 0 ? [] : [{ ...interest, topics }];
  });
}

const sessionFacts: SessionFacts = {
  follows,
  listsAway: () => {
    if (state.lists === "ok") return undefined;
    return state.lists === "refilling" ? state.listsRetryAfterSeconds : 0;
  },
  heard: (sessionID) => state.liveSessions.add(sessionID),
  rows: () => state.sessions.map(sessionRow),
  send: takeSend,
  store: (publicationID) => {
    const duplicate = state.publishedKeys.has(publicationID);
    state.publishedKeys.add(publicationID);
    return duplicate;
  },
  unfollow,
};

const busServers = (process.env.DISPATCH_E2E_NATS_URLS ?? "")
  .split(",")
  .map((server) => server.trim())
  .filter((server) => server !== "");

function noBus(): Response {
  return Response.json(
    { error: "this listener has no bus: DISPATCH_E2E_NATS_URLS is unset" },
    { status: 409 }
  );
}

let busConnection: Promise<NatsConnection> | undefined;

function connectedBus(): Promise<NatsConnection> {
  busConnection ??= connect({ servers: busServers });
  return busConnection;
}

let busBuckets: Promise<{ roles: KV; sessions: KV }> | undefined;

function roleBuckets(): Promise<{ roles: KV; sessions: KV }> {
  busBuckets ??= (async () => {
    const kvm = new Kvm(await connectedBus());
    return {
      roles: await kvm.create("envoy_roles"),
      sessions: await kvm.create("envoy_sessions"),
    };
  })();
  return busBuckets;
}

async function claimedHolder(roles: KV, role: string): Promise<string> {
  const entry = await roles.get(role);
  if (entry === null || entry.operation !== "PUT") return "";
  const claim: unknown = entry.json();
  return typeof claim === "object" &&
    claim !== null &&
    "holder_session_id" in claim &&
    typeof claim.holder_session_id === "string"
    ? claim.holder_session_id
    : "";
}

async function readBusFrames(): Promise<void> {
  const connection = await connectedBus();
  connection.subscribe("notifications.agent.>", {
    callback: (error, message) => {
      if (error !== null) {
        console.error(`fake envoy: the read of the bus's agent subjects ended: ${error.message}`);
        return;
      }
      const text = message.string();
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

const server = Bun.serve({
  hostname: "127.0.0.1",
  port: harnessPorts().fakeEnvoy.port,
  async fetch(request) {
    const url = new URL(request.url);
    if (request.method === "POST" && url.pathname.startsWith("/__envoy/")) {
      const question = url.pathname.slice("/__envoy/".length);
      return answerDispatch(question, await request.json(), sessionFacts);
    }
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
      const answering = state.legionAnswering && isLegionRoleToken(role);
      if (holder === undefined) return roleHolderRefusal(role, undefined, { answering });
      const holderState = stateOf(holder.session_id);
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
      const outcome = await takeSend(message);
      if (outcome === "unavailable") {
        return Response.json({ error: "service starting" }, { status: 503 });
      }
      const seeded = state.sessions.find(
        (session) => session.session_id === message.target_session
      );
      const event_id = `envelope-${state.sentMessages.length}`;
      if (outcome === "handed_off") {
        return Response.json({
          event_id,
          recipient: message.target_session,
          recipient_state: "gone",
          ...(streamDuplicate(message) ? { duplicate: true } : {}),
        });
      }
      if (outcome === "unknown" || seeded === undefined) {
        return Response.json(
          { error: `${NO_LIVE_SESSION} ${message.target_session}` },
          { status: 404 }
        );
      }
      if (outcome === "stopped" && message.connected_only === true) {
        return Response.json({ error: "the session is stopped" }, { status: 409 });
      }
      const known = state.stoppedSessions.has(message.target_session);
      const duplicate = streamDuplicate(message);
      return Response.json({
        event_id,
        recipient: message.target_session,
        recipient_state: known ? "gone" : stateOf(message.target_session),
        state: outcome,
        ...(duplicate ? { duplicate: true } : {}),
        ...(outcome === "stopped"
          ? {
              last_seen: known
                ? (seeded.last_seen ?? STOPPED_LAST_SEEN)
                : asSeen(seeded, Date.now()).last_seen,
            }
          : {}),
      });
    }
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
      const role = roleOfTopic(published.topic);
      if (role instanceof Error) {
        return Response.json({ error: role.message, expected: ["topic"] }, { status: 400 });
      }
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
    if (request.method === "GET" && url.pathname === "/__fixture/bus-frames") {
      if (busServers.length === 0) return noBus();
      const session = url.searchParams.get("session");
      return Response.json(
        session === null
          ? state.busFrames
          : state.busFrames.filter((frame) => frame.session === session)
      );
    }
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
        JSON.stringify({
          capabilities: holder.capabilities ?? [],
          dir: holder.dir ?? "",
          host: holder.host ?? holder.machine_id,
          machine_id: holder.machine_id ?? "",
          port: 0,
          title: holder.title,
          updated_at: now,
        })
      );
      await roles.put(
        role,
        JSON.stringify({
          claimed_at: now,
          holder_session_id: holder.session_id,
          previous_session_id: previous,
          renewed_at: now,
        })
      );
      return Response.json({ holder: holder.session_id, previous, role });
    }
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
        if (body.record === "absent") state.liveSessions.delete(sessionID);
      }
      if (body.stopped !== undefined) {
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
    if (request.method === "GET" && url.pathname === "/v1/interests/") {
      if (state.lists !== "ok") return listRefusal(state.lists, state.listsRetryAfterSeconds);
      const subject = url.searchParams.get("subject");
      if (subject === null || subject === "") return Response.json(state.interests);
      return Response.json(follows(subject));
    }
    if (request.method === "PUT" && url.pathname === "/__fixture/interests") {
      const interests = (await request.json()) as FakeInterest[];
      state.interests = interests;
      return Response.json({ ok: true });
    }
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
      unfollow(body.session_id, body.topics);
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
