const REQUEST = "dispatch: request";
const FLEET = "dispatch: every live server process serves one build; announced it";
export const LISTENER_SEND = "listener send";

export const DAY = 86_400_000;
export const ACCEPT_WINDOW = 60_000;
export const NAMED_PRESS_NAMES = [
  "dispatch.inbox.open",
  "dispatch.issue.answer",
  "dispatch.issue.comment",
  "dispatch.agent-live.send",
] as const;
export type NamedPressName = (typeof NAMED_PRESS_NAMES)[number];
export const PRESS_LIMIT_MS = 15_000;
// A RUM action and the handler exit are stamped by different wall clocks.
export const PRESS_CLOCK_SKEW_MS = 5_000;

export const RUM_MARKS = [
  "dispatch.first-screen",
  ...NAMED_PRESS_NAMES,
  "dispatch.send",
  "dispatch.display",
  "dispatch.display-missing",
] as const;
export const ROUTES = {
  inbox: "/api/v1/inbox",
  replies: "/api/v1/me/replies",
  issue: "/api/v1/issues/{key}",
  ask: "/api/v1/asks/{id}",
  askAnswer: "/api/v1/asks/{id}/answer",
  issueComments: "/api/v1/issues/{key}/comments",
  issueMessages: "/api/v1/issues/{key}/messages",
  artifactComments: "/api/v1/artifacts/{id}/comments",
  live: "/api/v1/agents/{session_id}/messages",
  sendV2: "/api/v2/agents/{session_id}/messages",
  accept: "/api/v1/messages/{id}/deliveries/{attempt}/accept",
  acceptV2: "/api/v2/messages/{id}/deliveries/{attempt}/state",
} as const;

export const INBOX_PRESS_ROUTES = [
  ROUTES.ask,
  ROUTES.issueComments,
  ROUTES.issueMessages,
  ROUTES.artifactComments,
  ROUTES.live,
] as const;

export function isInboxPressRoute(route: unknown): route is (typeof INBOX_PRESS_ROUTES)[number] {
  return INBOX_PRESS_ROUTES.some((allowed) => route === allowed);
}

export const PRESS_WRITES = {
  "dispatch.issue.answer": ROUTES.askAnswer,
  "dispatch.issue.comment": ROUTES.issueComments,
  "dispatch.agent-live.send": ROUTES.live,
} as const;

export interface Window {
  from: number;
  to: number;
}

export function namedPressLogWindow({ from, to }: Window): Window {
  return { from: from - PRESS_LIMIT_MS - PRESS_CLOCK_SKEW_MS, to: to + PRESS_CLOCK_SKEW_MS };
}

/** Only these errors may reach the terminal. They never include raw source responses. */
export class TimingError extends Error {}

export function stamp(ms: number): string {
  return new Date(ms).toISOString();
}

export function inWindow(at: number, { from, to }: Window): boolean {
  return at >= from && at < to;
}

export function record(value: unknown): Record<string, unknown> | undefined {
  if (typeof value === "object" && value !== null && !Array.isArray(value)) {
    return value as Record<string, unknown>;
  }
}

export function parseJSON(text: string, source: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    throw new TimingError(`${source} returned invalid JSON.`);
  }
}

export function timestamp(value: unknown): number | undefined {
  if (typeof value !== "string" || !/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(value)) {
    return;
  }
  const ms = Date.parse(value);
  if (Number.isFinite(ms) && stamp(ms).slice(0, 19) === value.slice(0, 19)) return ms;
}

// Native listener logs can have a local offset. Shift the calendar time, but keep the
// original fraction for logElapsed rather than formatting it at millisecond precision.
function listenerTime(value: string): string | undefined {
  const zone = /([+-])([01]\d|2[0-3]):([0-5]\d)$/.exec(value);
  const local = zone === null ? value : `${value.slice(0, -6)}Z`;
  const at = timestamp(local);
  if (at === undefined) return;
  if (zone === null) return local;
  const minutes = 60 * Number(zone[2]) + Number(zone[3]);
  const utc = stamp(at + (zone[1] === "+" ? -minutes : minutes) * 60_000);
  if (utc.length === 24) return utc.slice(0, 19) + local.slice(19);
}

// Use validated log timestamps. Subtract whole seconds before adding the fraction so
// Unix milliseconds do not lose the precision in the stream's nanosecond stamp.
export function logElapsed(later: string, earlier: string): number {
  const second = (at: string) => Date.parse(`${at.slice(0, 19)}Z`);
  const nanos = (at: string) => Number(at.slice(20, -1).padEnd(9, "0"));
  return second(later) - second(earlier) + (nanos(later) - nanos(earlier)) / 1_000_000;
}

function number(value: unknown): number | undefined {
  if (typeof value === "number" && Number.isFinite(value) && value >= 0) return value;
}

function integer(value: unknown): number | undefined {
  const n = number(typeof value === "string" && /^\d+$/.test(value) ? Number(value) : value);
  if (n !== undefined && Number.isSafeInteger(n)) return n;
}

export function text(value: unknown, pattern: RegExp): string | undefined {
  if (typeof value === "string" && pattern.test(value)) return value;
}

export const loginPattern = /^[A-Za-z0-9][A-Za-z0-9._+@-]{0,254}$/;
const buildPattern = /^(?:\/assets\/index-[A-Za-z0-9_.-]+\.js|[0-9]{10,16})$/;
export const assetPattern = /^\/assets\/index-[A-Za-z0-9_.-]+\.js$/;
export const commitPattern = /^[0-9a-f]{40}$/;
export const issuePattern = /^[A-Z][A-Z0-9]*-[1-9][0-9]*$/;
export const uuidPattern = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const timingIdPattern = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/;
const sessionPattern = /^[A-Za-z0-9][A-Za-z0-9_.:-]{0,255}$/;
const envelopePattern = /^[0-9a-f]{32}$/;
const sourceIdPattern = /^[A-Za-z0-9_.:+/=-]{1,512}$/;

export function addIssueAskAttribution(
  response: unknown,
  issue: string,
  askIssues: Map<string, string>
): void {
  if (!Array.isArray(response)) throw new TimingError("Dispatch did not return an issue ask list.");
  for (const raw of response) {
    const row = record(raw);
    const id = text(row?.id, uuidPattern)?.toLowerCase();
    if (id === undefined || row?.issue_key !== issue) {
      throw new TimingError("A Dispatch issue ask list has invalid ID or issue evidence.");
    }
    const previous = askIssues.get(id);
    if (previous !== undefined && previous !== issue) {
      throw new TimingError("The Dispatch issue ask lists disagree on which issue owns an ask.");
    }
    askIssues.set(id, issue);
  }
}

// Tokenize a whole slog field, including a quoted value. Never search for a field inside a value.
function slogFields(line: string): Record<string, unknown> {
  const fields: Record<string, unknown> = {};
  const token = /(?:^|\s)([a-zA-Z][\w.-]*)=("(?:[^"\\]|\\.)*"|[^\s"]*)/gy;
  for (let start = 0; start < line.length; ) {
    token.lastIndex = start;
    const match = token.exec(line);
    if (match === null) break;
    start = token.lastIndex;
    const [, key, raw] = match;
    if (key === undefined || raw === undefined || !Object.hasOwn(LOG_FIELDS, key)) continue;
    try {
      if (raw.startsWith('"')) fields[key] = JSON.parse(raw);
      else if (
        key === "plugin_receipt_to_accept_ms" &&
        /^-?\d+(?:\.\d+)?(?:e[+-]?\d+)?$/i.test(raw)
      )
        fields[key] = Number(raw);
      else fields[key] = raw;
    } catch {
      // Go can escape bytes that JSON cannot. Keep the presence of malformed timing fields.
      if (key === "envoy_stored_at" || key === "plugin_receipt_to_accept_ms") fields[key] = null;
    }
  }
  return fields;
}

const LOG_FIELDS = {
  msg: true,
  time: true,
  method: true,
  route: true,
  path: true,
  caller_kind: true,
  caller: true,
  status: true,
  elapsed_ms: true,
  db_ms: true,
  db_calls: true,
  db_wait_ms: true,
  roster_wait_ms: true,
  web_build: true,
  aborted: true,
  message_id: true,
  request_id: true,
  envoy_envelope_id: true,
  envoy_stored_at: true,
  plugin_receipt_to_accept_ms: true,
  event_id: true,
  target_session: true,
  source: true,
  outcome: true,
  commit: true,
};

interface LogFields {
  fields: Record<string, unknown> | undefined;
  entry: Record<string, unknown> | undefined;
}

function unwrapLog(raw: unknown): LogFields {
  const entry = record(raw);
  const line = typeof raw === "string" ? raw : entry?.textPayload;
  const fields =
    typeof line === "string" ? slogFields(line.trim()) : (record(entry?.jsonPayload) ?? entry);
  return { fields, entry };
}

type AcceptTiming = "missing" | "malformed" | { storedAt: string; receiptToAccept: number };

function projectAcceptTiming(fields: Record<string, unknown>): AcceptTiming {
  const { envoy_stored_at: storedAt, plugin_receipt_to_accept_ms: rawMs } = fields;
  if (storedAt === undefined && rawMs === undefined) return "missing";
  const ms = number(rawMs);
  if (
    typeof storedAt !== "string" ||
    timestamp(storedAt) === undefined ||
    ms === undefined ||
    ms > ACCEPT_WINDOW
  )
    return "malformed";
  return { storedAt, receiptToAccept: ms };
}

export interface RequestRow {
  at: number;
  handlerTime: string;
  loggedAt: string | undefined;
  insertId: string | undefined;
  route: string;
  method: "GET" | "POST" | "PUT";
  issue: string | undefined;
  askId: string | undefined;
  requestId: string | undefined;
  caller: string;
  build: string | undefined;
  elapsed: number;
  db: number | undefined;
  dbCalls: number | undefined;
  dbWait: number | undefined;
  rosterWait: number | undefined;
  kind: "read" | "write" | "send" | "accept";
  session: string | undefined;
  message: string | undefined;
  envelope: string | undefined;
  committed: boolean;
  acceptTiming: AcceptTiming | undefined;
}

export function projectRequest(raw: unknown): RequestRow | undefined {
  return requestLog(unwrapLog(raw));
}

function requestSession(segment: string | undefined): string | undefined {
  // The dashboard percent-encodes a colon in a path parameter.
  return text(segment?.replaceAll(/%3a/gi, ":"), sessionPattern);
}

function requestLog({ fields, entry }: LogFields): RequestRow | undefined {
  if (fields?.msg !== REQUEST || fields.aborted === true || fields.aborted === "true") return;
  const { route, path, method } = fields;
  const status = integer(fields.status);
  if (typeof route !== "string" || typeof path !== "string") return;
  if (method !== "GET" && method !== "POST" && method !== "PUT") return;
  let kind: RequestRow["kind"];
  let issue: string | undefined;
  let askId: string | undefined;
  let session: string | undefined;
  let message: string | undefined;
  if (method === "GET" && status === 200 && fields.caller_kind === "user") {
    switch (route) {
      case ROUTES.inbox:
      case ROUTES.replies:
        if (path !== route) return;
        break;
      case ROUTES.issue:
      case ROUTES.issueComments:
      case ROUTES.issueMessages: {
        const prefix = "/api/v1/issues/";
        const suffix = route.slice(`${prefix}{key}`.length);
        if (!path.startsWith(prefix) || !path.endsWith(suffix)) return;
        issue = text(
          path.slice(prefix.length, path.length - suffix.length).toUpperCase(),
          issuePattern
        );
        if (issue === undefined) return;
        break;
      }
      case ROUTES.live:
        if (!requestSession(/^\/api\/v1\/agents\/([^/]+)\/messages$/.exec(path)?.[1])) return;
        break;
      case ROUTES.ask:
        if (!text(/^\/api\/v1\/asks\/([^/]+)$/.exec(path)?.[1], uuidPattern)) return;
        break;
      case ROUTES.artifactComments:
        if (!text(/^\/api\/v1\/artifacts\/([^/]+)\/comments$/.exec(path)?.[1], uuidPattern)) return;
        break;
      default:
        return;
    }
    kind = "read";
  } else if (method === "POST" && fields.caller_kind === "user") {
    if (route === ROUTES.askAnswer && status === 200) {
      askId = text(
        /^\/api\/v1\/asks\/([^/]+)\/answer$/.exec(path)?.[1],
        uuidPattern
      )?.toLowerCase();
      if (askId === undefined) return;
      kind = "write";
    } else if (route === ROUTES.issueComments && status === 201) {
      issue = text(
        /^\/api\/v1\/issues\/([^/]+)\/comments$/.exec(path)?.[1]?.toUpperCase(),
        issuePattern
      );
      if (issue === undefined) return;
      kind = "write";
    } else if ((route === ROUTES.live || route === ROUTES.sendV2) && status === 201) {
      const version = route === ROUTES.live ? "v1" : "v2";
      const match = /^\/api\/(v[12])\/agents\/([^/]+)\/messages$/.exec(path);
      const target = requestSession(match?.[2]);
      message = text(fields.message_id, uuidPattern);
      if (match?.[1] !== version || target === undefined) return;
      if (message === undefined && (route !== ROUTES.live || fields.message_id !== undefined))
        return;
      session = message === undefined ? undefined : target;
      kind = "send";
    } else return;
  } else if (
    status === 200 &&
    fields.caller_kind === "session" &&
    ((method === "POST" && route === ROUTES.accept) ||
      (method === "PUT" && route === ROUTES.acceptV2))
  ) {
    const match = /^\/api\/(v[12])\/messages\/([^/]+)\/deliveries\/1\/(accept|state)$/.exec(path);
    message = text(match?.[2], uuidPattern);
    session = text(fields.caller, sessionPattern);
    if (
      message === undefined ||
      session === undefined ||
      (fields.message_id !== undefined && fields.message_id !== message) ||
      (method === "POST"
        ? match?.[1] !== "v1" || match[3] !== "accept"
        : match?.[1] !== "v2" || match[3] !== "state")
    )
      return;
    kind = "accept";
  } else return;
  const caller = text(fields.caller, kind === "accept" ? sessionPattern : loginPattern);
  const handlerTime =
    typeof fields.time === "string" && timestamp(fields.time) !== undefined
      ? fields.time
      : typeof entry?.timestamp === "string"
        ? entry.timestamp
        : "";
  const at = timestamp(handlerTime);
  const elapsed = integer(fields.elapsed_ms);
  if (at === undefined || elapsed === undefined || caller === undefined) {
    throw new TimingError(
      "A supported Dispatch request lacks its time, elapsed milliseconds or caller."
    );
  }
  return {
    at,
    handlerTime,
    caller,
    elapsed,
    kind,
    method,
    issue,
    askId,
    requestId:
      (kind === "read" && isInboxPressRoute(route)) ||
      kind === "write" ||
      (kind === "send" && route === ROUTES.live)
        ? text(fields.request_id, timingIdPattern)
        : undefined,
    route,
    session,
    message: message?.toLowerCase(),
    envelope: kind === "send" ? text(fields.envoy_envelope_id, envelopePattern) : undefined,
    committed: kind === "accept" && fields.message_id !== undefined,
    acceptTiming: kind === "accept" ? projectAcceptTiming(fields) : undefined,
    build: text(fields.web_build, buildPattern),
    loggedAt: timestamp(entry?.timestamp) === undefined ? undefined : String(entry?.timestamp),
    insertId: text(entry?.insertId, sourceIdPattern),
    db: integer(fields.db_ms),
    dbCalls: integer(fields.db_calls),
    dbWait: integer(fields.db_wait_ms),
    rosterWait: integer(fields.roster_wait_ms),
  };
}

export interface ListenerRow {
  completedAt: string;
  loggedAt: string | undefined;
  insertId: string | undefined;
  envelope: string;
  session: string;
}

export function projectListener(raw: unknown): ListenerRow | undefined {
  return listenerLog(unwrapLog(raw));
}

function listenerLog({ fields, entry }: LogFields): ListenerRow | undefined {
  if (
    fields?.msg !== LISTENER_SEND ||
    fields.source !== "dispatch" ||
    fields.outcome !== "accepted" ||
    integer(fields.status) !== 200
  )
    return;
  const envelope = text(fields.event_id, envelopePattern);
  const session = text(fields.target_session, sessionPattern);
  const loggedAt = timestamp(entry?.timestamp) === undefined ? undefined : String(entry?.timestamp);
  const completedAt = typeof fields.time === "string" ? listenerTime(fields.time) : loggedAt;
  if (envelope === undefined || session === undefined || completedAt === undefined) return;
  return {
    completedAt,
    loggedAt,
    insertId: text(entry?.insertId, sourceIdPattern),
    envelope,
    session,
  };
}

export function projectFleet(raw: unknown): { commit: string; at: number } | undefined {
  const { entry, fields } = unwrapLog(raw);
  if (fields?.msg !== FLEET) return;
  const commit = text(fields.commit, commitPattern);
  const at = timestamp(fields.time) ?? timestamp(entry?.timestamp);
  if (commit && at !== undefined) return { commit, at };
}

export function logsFromFile(input: string): { requests: RequestRow[]; listeners: ListenerRow[] } {
  const requests: RequestRow[] = [];
  const listeners: ListenerRow[] = [];
  function project(entry: unknown): void {
    const log = unwrapLog(entry);
    if (log.fields?.msg === REQUEST) {
      const row = requestLog(log);
      if (row !== undefined) requests.push(row);
    } else if (log.fields?.msg === LISTENER_SEND) {
      const row = listenerLog(log);
      if (row !== undefined) listeners.push(row);
    }
  }
  const value = input.trim();
  if (value.startsWith("[")) {
    const entries = parseJSON(value, "The log file");
    if (!Array.isArray(entries)) throw new TimingError("Expected a log array.");
    for (const entry of entries) project(entry);
  } else {
    for (const line of value.split(/\r?\n/)) {
      const source = line.trimStart();
      project(source.startsWith("{") ? parseJSON(source, "The log file") : source);
    }
  }
  return { requests, listeners };
}

export type JournalEvent = { id: number; at: number; message: string; session: string } & (
  | { kind: "send"; login: string }
  | { kind: "receipt"; attempt: number; mode: "steer" | "aside" | "btw" | undefined }
  | { kind: "accept"; attempt: number }
);

export function journalPosition(raw: unknown): { id: number; at: number } {
  const event = record(raw);
  const id = integer(event?.id);
  const at = timestamp(event?.created_at);
  if (id === undefined || id < 1 || at === undefined) {
    throw new TimingError("A Dispatch event lacks a supported ID or creation time.");
  }
  return { id, at };
}

export function projectJournal(
  raw: unknown,
  position = journalPosition(raw)
): JournalEvent | undefined {
  const event = record(raw);
  const payload = record(event?.payload);
  const actor = record(event?.actor);
  const target = typeof payload?.target === "string" ? payload.target : "";
  const session = target.startsWith("session:") ? text(target.slice(8), sessionPattern) : undefined;
  if (
    event?.issue_key != null ||
    payload?.issue_key != null ||
    payload?.broadcast_id != null ||
    !session
  )
    return;
  const kind = event?.type;
  if (kind === "message.created" || kind === "message.answered") {
    const login = text(actor?.id, loginPattern);
    const message = text(payload?.id, uuidPattern)?.toLowerCase();
    if (actor?.kind === "user" && actor.act == null && login && message) {
      return { ...position, kind: "send", message, session, login };
    }
  } else if (kind === "message.delivery" || kind === "message.accepted") {
    const message = text(payload?.message_id, uuidPattern)?.toLowerCase();
    const attempt = integer(payload?.attempt);
    if (!message || attempt === undefined || attempt < 1 || payload?.session_id !== session) return;
    const base = { ...position, message, session, attempt };
    if (kind === "message.delivery") {
      const mode = payload.delivery;
      return {
        ...base,
        kind: "receipt",
        mode: mode === "steer" || mode === "aside" || mode === "btw" ? mode : undefined,
      };
    }
    if (payload.accepted_as === "user_turn" && actor?.kind === "session" && actor.id === session) {
      return { ...base, kind: "accept" };
    }
  }
}

export interface Turn {
  session: string;
  host: string;
  seq: number;
  at: number;
}

export function projectTurn(raw: unknown): Turn {
  const row = record(raw);
  const session = text(row?.session_id, sessionPattern);
  const host = text(row?.host, sessionPattern);
  const seq = integer(row?.seq);
  const at = integer(row?.ts_ms);
  if (
    !session ||
    !host ||
    seq === undefined ||
    at === undefined ||
    at > 8.64e15 ||
    row?.role !== "user" ||
    row.kind !== "user"
  ) {
    throw new TimingError("The transcript query returned an invalid user-turn row.");
  }
  return { session, host, seq, at };
}

export function projectLoad(raw: unknown): { host: string; at: number } {
  const row = record(raw);
  const host = text(row?.host, sessionPattern);
  const at = integer(row?.loaded_ms);
  if (host === undefined || at === undefined || at > 8.64e15) {
    throw new TimingError("The transcript freshness query returned an invalid host or load time.");
  }
  return { host, at };
}

export interface RumScope {
  application: string;
  environment: string;
  build: string;
  site: string;
}

export const LIVE_RUM_VIEW = "/agents/:sessionId/live";
export const ISSUE_RUM_VIEW = "/issues/:key/*";

export function isInboxRumView(view: unknown): view is "/" | "/credentials/*" {
  return view === "/" || view === "/credentials/*";
}

type MarkName = (typeof RUM_MARKS)[number];
export interface Mark {
  id: string;
  action: string | undefined;
  at: number;
  name: MarkName;
  view: string;
  login: string;
  build: string;
  issue: string | undefined;
  requestId: string | undefined;
  requestRoute: string | undefined;
  requestMs: number | undefined;
  // Missing on older builds. Null means the new evidence was present but unusable.
  pressToMark: number | null | undefined;
  render: "element" | "frame_bound" | undefined;
  renderBound: number | undefined;
  elapsed: number | undefined;
  inputDelay: number | undefined;
  processing: number | undefined;
  presentation: number | undefined;
  eventDuration: number | undefined;
  message: string | undefined;
  requestAttempts: number | undefined;
  published: number | undefined;
  publishMissing: boolean;
  relayed: number | undefined;
  roundTrip: number | undefined;
  arrivalToDraw: number | undefined;
  missing:
    | "missing_publish"
    | "missing_stamp"
    | "missing_relay"
    | "missing_rtt"
    | "invalid_timing"
    | undefined;
}

export function projectMark(raw: unknown, scope: RumScope): Mark | undefined {
  const data = record(raw);
  const outer = record(data?.attributes);
  const event = record(outer?.attributes);
  const context = record(event?.context);
  const action = record(event?.action);
  const named = record(action?.target)?.name;
  const name = RUM_MARKS.find((mark) => mark === named);
  // The response can arrive in a different SDK view from the one where the press happened.
  const sdkView = record(event?.view)?.name;
  const pressView = NAMED_PRESS_NAMES.some((press) => press === name)
    ? context?.press_view
    : undefined;
  const view =
    name === "dispatch.send"
      ? context?.send_view
      : pressView === undefined
        ? sdkView
        : pressView;
  if (
    data?.type !== "rum" ||
    event?.type !== "action" ||
    action?.type !== "custom" ||
    record(event.application)?.id !== scope.application ||
    !Array.isArray(outer?.tags) ||
    !outer.tags.includes(`env:${scope.environment}`) ||
    !outer.tags.includes(`version:${scope.build.toLowerCase()}`) ||
    context?.web_build !== scope.build ||
    name === undefined ||
    typeof view !== "string" ||
    (name === "dispatch.send"
      ? view !== LIVE_RUM_VIEW
      : !isInboxRumView(view) && view !== ISSUE_RUM_VIEW && view !== LIVE_RUM_VIEW)
  )
    return;
  const id = text(data.id, sourceIdPattern);
  const at = timestamp(outer.timestamp);
  const login = text(record(event.usr)?.id, loginPattern);
  if (id === undefined || at === undefined || login === undefined) {
    throw new TimingError(
      "A matching Dispatch RUM action lacks its ID, UTC time or signed-in login."
    );
  }
  const render = context.render_source;
  const reason = context.reason;
  const requestRoute = context.request_route;
  const emissionSpan = context.press_to_mark_ms;
  const namedRequest =
    name === "dispatch.inbox.open"
      ? isInboxRumView(view) && isInboxPressRoute(requestRoute)
      : name === "dispatch.agent-live.send"
        ? view === LIVE_RUM_VIEW && requestRoute === PRESS_WRITES[name]
        : (name === "dispatch.issue.answer" || name === "dispatch.issue.comment") &&
          view === ISSUE_RUM_VIEW &&
          requestRoute === PRESS_WRITES[name];
  return {
    id,
    at,
    view,
    login,
    name,
    build: scope.build,
    action: text(action?.id, uuidPattern),
    issue: text(context.issue_key, issuePattern),
    requestId: namedRequest ? text(context.request_id, timingIdPattern) : undefined,
    requestRoute: namedRequest && typeof requestRoute === "string" ? requestRoute : undefined,
    requestMs: namedRequest ? number(context.request_ms) : undefined,
    pressToMark:
      emissionSpan === undefined && pressView === undefined
        ? undefined
        : (number(emissionSpan) ?? null),
    render: render === "element" || render === "frame_bound" ? render : undefined,
    renderBound: render === "frame_bound" ? number(context.render_bound_ms) : undefined,
    elapsed: number(context.duration_ms),
    inputDelay: number(context.input_delay_ms),
    processing: number(context.processing_ms),
    presentation: number(context.presentation_ms),
    eventDuration: number(context.event_duration_ms),
    message: text(context.message_id, uuidPattern)?.toLowerCase(),
    requestAttempts: name === "dispatch.send" ? integer(context.request_attempts) : undefined,
    published:
      typeof context.published_at_ms === "number" ? integer(context.published_at_ms) : undefined,
    publishMissing: context.published_at_ms === undefined,
    relayed: typeof context.relayed_at_ms === "number" ? integer(context.relayed_at_ms) : undefined,
    roundTrip: number(context.round_trip_ms),
    arrivalToDraw: number(context.arrival_to_draw_ms),
    missing:
      context.count === 1 &&
      (reason === "missing_publish" ||
        reason === "missing_stamp" ||
        reason === "missing_relay" ||
        reason === "missing_rtt" ||
        reason === "invalid_timing")
        ? reason
        : undefined,
  };
}

export function transcriptQuery(sessions: readonly string[], window: Window): string {
  if (sessions.length === 0 || sessions.some((id) => !sessionPattern.test(id))) {
    throw new TimingError("The transcript query needs valid session IDs.");
  }
  const dates = `ts >= fromUnixTimestamp64Milli(${window.from}, 'UTC') AND ts < fromUnixTimestamp64Milli(${window.to}, 'UTC')`;
  return `SELECT session_id, host, seq, toUnixTimestamp64Milli(ts) AS ts_ms, role, kind FROM messages WHERE ${dates} AND session_id IN (${sessions.map((id) => `'${id}'`).join(", ")}) AND role = 'user' AND kind = 'user' ORDER BY session_id, ts, seq`;
}

export function transcriptLoadsQuery(hosts: readonly string[]): string {
  if (hosts.length === 0 || hosts.some((host) => !sessionPattern.test(host))) {
    throw new TimingError("The transcript freshness query needs valid host IDs.");
  }
  return `SELECT host, toUnixTimestamp64Milli(max(loaded_at)) AS loaded_ms FROM loads WHERE host IN (${hosts.map((host) => `'${host}'`).join(", ")}) GROUP BY host ORDER BY host`;
}
