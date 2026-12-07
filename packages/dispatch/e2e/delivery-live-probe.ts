/** `bun e2e/delivery-live-probe.ts`: an agent's client for `GET /ws/live`, the websocket the
 * Delivery and Pipeline pages keep themselves current over, and the one a page holds its reader's
 * agents roster, credential requests and Inbox on (the list views, `agents`, `credential_requests`
 * and `inbox`). It subscribes one view under a bearer token and writes one JSON line per frame
 * Dispatch sends, applying each to the body it holds with the page's own `applyDelta` and
 * `applyRevs`. A list view's `seq` counts its subscription's frames, so the probe fails a delta of
 * one whose `seq` is not one more than the frame's before it. It reconnects as the page does, and
 * each new connection resumes from the last change it applied. What bounds each wait of the probe:
 *
 *  - Before the first open, `--open-within` seconds from the first dial; without that flag, the
 *    page's silence rule, `LIVE_SOCKET_SILENT_MS` (45 s, three heartbeats). A first dial that
 *    has not opened by then fails the watch, and a first connection that is refused or closed
 *    fails it at once. A later connection that is refused or never opens is dialled again.
 *  - After the first open, `--minutes` counted from that open, which ends the watch cleanly and
 *    writes an `end` line. The first `open` line and the `end` line read one clock, so the `end`
 *    line's `at` less the first `open` line's `at` is the watch's length and never less than
 *    `--minutes`. A reconnect's open does not count it again.
 *  - Between reconnects, the wait `reconnectWaitMs` computes: none after Dispatch's rotation
 *    (4001), which the probe answers at once. Any other close waits on the page's backoff, which
 *    Dispatch's restart close (1012) and every frame received start over: the first attempt
 *    draws from its spread, up to `RECONNECT_SPREAD_MS` (2 s) or what `--reconnect-spread-ms`
 *    sets, and each later attempt backs off, up to 30 s. `--minutes` ends the watch during that
 *    wait as well. Each close line carries that wait as `wait_ms`, and null on a close the probe
 *    answers with no timer: the rotation, a silent socket's replacement, and a refused first
 *    connection, which ends the watch.
 *  - A silent socket, after the first open: one that has carried no frame for more than
 *    `LIVE_SOCKET_SILENT_MS`, a reconnect's dial that never opens included, is replaced by a new
 *    dial at the next check, which runs each second, and `--minutes` still ends the watch.
 *  - Each `--compare` read, while Dispatch sends nothing: `--read-within` seconds; without that
 *    flag, the page's own deadline on a GET's silence, `REQUEST_DEADLINE_MS` (30 s). The time
 *    starts at the request and starts over as the headers arrive and as each piece of the body
 *    does, so a read that keeps sending goes on however slowly, and one that sends nothing for
 *    that long fails the probe. The reads run one after another, two for a timeline view and one
 *    for any other.
 *
 *  No flag takes a time longer than the longest delay a timer keeps, 2^31-1 ms (about 24.9 days).
 *  Reading `--token-file` and writing `--body-file` wait as long as the named file makes them, as
 *  a FIFO with no writer or no reader does; whoever named the file ends that wait. The probe takes
 *  such a file, since `--token-file <(...)` and `/dev/stdin` are uses it serves.
 *
 *  Ctrl-C or SIGTERM ends the watch at any time. Then `--body-file` writes the body it holds, and
 *  `--compare` reads the matching GET routes for the last window it applied and writes, for each,
 *  whether the pull request ids, run ids and every measure are equal (for a legion view, the
 *  board's every field but `computed_at` and `header.facts_cursor_age_seconds`, each `issues`
 *  entry of both bodies grown to one moment first, `legionIssuesAt`, and its values compared to
 *  0.001 hour; for a list view, its rows and its total against the route's, each row by its key,
 *  the credential requests as `?approver=me` reads them and the Inbox as the browser reads it,
 *  with `Dispatch-Trees: 1`). Dispatch refusing the view ends the watch at once and the probe
 *  exits 1 with neither: no body is written and no route is read.
 *
 *  An agents view is compared while it goes on: once `--minutes` has passed, the socket stays open
 *  and each frame goes on applying to the body while the probe reads the route (`GET
 *  /api/v1/agents` for a view of every session, the states read of its query for a scoped view)
 *  every 2 s for up to 60 s, and judges each item (`AgentsComparison`): a session id's presence,
 *  or a field of a session both hold (title, roles and state, and with `seen` open_asks,
 *  last_seen and last_activity, two moments agreeing within 15 s; a scoped view's state rows,
 *  their last_seen too). An item passes once body and route agree on it, and fails once the
 *  route's answer for it has stood 15 s while the body differs; one whose route never stood 15 s,
 *  or an id the route holds that a body whose `complete` is false lacks, is UNKNOWN, which a
 *  line on stderr names and which fails nothing. A comparison that judged no item at all, passed
 *  or failed, compared nothing: a line on stderr names it UNKNOWN, and it fails. A view of every
 *  session holds at most its bound of rows, the first by session id (`agentsInView`), so a route
 *  row past that bound is no item. A Ctrl-C ends the comparison too.
 *
 *    bun e2e/delivery-live-probe.ts --url <dispatch> --token-file <file> \
 *      --view '{"kind":"timeline","window":{"preset":28},"query":""}' --minutes 10 --compare
 *
 *    bun e2e/delivery-live-probe.ts --url <dispatch> --token-file <file> \
 *      --view '{"kind":"legion","project":"INFRA"}' --minutes 10 --compare
 *
 *    bun e2e/delivery-live-probe.ts --url <dispatch> --token-file <file> \
 *      --view '{"kind":"inbox"}' --minutes 10 --compare
 *
 *    bun e2e/delivery-live-probe.ts --url <dispatch> --token-file <file> \
 *      --view '{"kind":"agents","all":true,"seen":true}' --minutes 10 --compare
 *
 *  It exits 0 when every comparison is equal, no agents item failed, or none was asked for; 1 when
 *  one is not, an agents comparison judged no item, a read fails or receives nothing for
 *  `--read-within`, `--compare` was asked for and no snapshot arrived to compare or the watch ended
 *  before an agents view was compared, the first connection is refused or does not open within
 *  `--open-within`, Dispatch refuses the view, or a frame breaks the contract; 2 on a usage error. */
import { writeFileSync } from "node:fs";
import { parseArgs } from "node:util";
import {
  type AgentsLiveBody,
  type AgentsLiveView,
  type CredentialRequestsLiveBody,
  type CredentialRequestsLiveView,
  type InboxLiveBody,
  type InboxLiveView,
  type LegionBoardFacts,
  type LegionBoardResponse,
  LIVE_SOCKET_MAX_AGE_CLOSE,
} from "@legion/contracts";

import { REQUEST_DEADLINE_MS } from "../web/src/api/client";
import {
  LIVE_SOCKET_SILENT_MS,
  RECONNECT_SPREAD_MS,
  reconnectDelayMs,
} from "../web/src/api/live-socket";
import type {
  CredentialPendingResponse,
  DeliveryLiveBody,
  DeliveryLiveCounts,
  DeliveryLiveDelta,
  DeliveryLiveList,
  DeliveryLiveMap,
  DeliveryLiveRevs,
  DeliveryLiveView,
  DeliveryMeasuresResponse,
  DeliveryPipelineResponse,
  DeliveryTimelineWithMeasures,
  InboxRow,
  LiveServerFrame,
  LiveSubscribe,
} from "../web/src/api/types";
import { applyDelta, applyRevs, KEYS, ORDERS } from "../web/src/features/delivery/lib/applyDelta";
import { readUntilSilent } from "./silence-read";

/** The frames `GET /ws/live` sends: a delivery view's own, the freshness verdict, a refusal and
 * the heartbeat. */
type DeliveryServerFrame = Extract<
  LiveServerFrame,
  { readonly type: "snapshot" | "delta" | "freshness" | "error" | "heartbeat" }
>;

/** A delta's changes to one list: the keys of the rows it upserts, whole, and of those that left,
 *  each row by its list's key (`KEYS`): a session's state row by its `session_id`, a credential
 *  request by its `record_id`, any other row by its `id`, a run's in decimal. */
export interface ProbeListChanges {
  readonly upsert: readonly string[];
  readonly remove: readonly string[];
}

/** One frame Dispatch sent: when it arrived, its size on the wire in UTF-8 bytes, and its `seq`.
 *  A snapshot counts what it holds: its lists' rows, each map's keys, and each count map's values
 *  by facet. A delta names what it changes: each list's upserted and removed rows by key, each
 *  map's keys, each count map's values by facet, and the fields `set` replaces whole. A timeline
 *  carries `prs`, `runs` and `session_groups`, an agents view `agents` and its seen maps, a
 *  credential_requests view `pending`, and an inbox view `asks`. A section the frame does not carry
 *  is null; an error frame adds its code and message, a freshness frame the verdict. */
export interface ProbeFrameLine {
  readonly at: string;
  readonly type: DeliveryServerFrame["type"];
  readonly bytes: number;
  readonly seq: string | null;
  readonly changed_at: string | null;
  readonly prs: number | ProbeListChanges | null;
  readonly runs: number | ProbeListChanges | null;
  readonly session_groups: number | ProbeListChanges | null;
  readonly agents: number | ProbeListChanges | null;
  readonly pending: number | ProbeListChanges | null;
  readonly asks: number | ProbeListChanges | null;
  readonly maps: Readonly<Record<string, number | readonly string[]>> | null;
  readonly counts: Readonly<
    Record<string, Readonly<Record<string, number | readonly string[]>>>
  > | null;
  readonly set: readonly string[] | null;
  readonly code?: string;
  readonly message?: string;
  readonly freshness?: DeliveryTimelineWithMeasures["freshness"];
  readonly stale?: readonly string[];
}

/** A connection opening, and the change it resumes from (null on the first subscribe). */
export interface ProbeOpenLine {
  readonly at: string;
  readonly type: "open";
  readonly resume: string | null;
}

/** A connection closing, by Dispatch or by the probe replacing a silent socket. `wait_ms` is the
 *  wait the probe computed before it reopens, null on a close it answers with no timer: the
 *  rotation it reopens at once after, a silent socket's replacement, and the refused first
 *  connection, which ends the watch. */
export interface ProbeCloseLine {
  readonly at: string;
  readonly type: "close";
  readonly code: number;
  readonly reason: string;
  readonly wait_ms: number | null;
}

/** The watch's end once `--minutes` has passed since the first open, by the clock that open's
 *  line reads. No other end of the watch writes it. */
export interface ProbeEndLine {
  readonly at: string;
  readonly type: "end";
}

/** The ids a GET answer holds that the probe's body lacks (`missing`), and the reverse (`extra`). */
export interface ProbeIdsComparison {
  readonly equal: boolean;
  readonly missing: readonly string[];
  readonly extra: readonly string[];
}

/** A list view's rows against the rows its route answers, each by its key (`KEYS`): the keys only
 *  the route holds (`missing`) and only the body (`extra`), and the JSON paths that differ
 *  (`differ`): `total` where the body's total is not the route's count, the list's name where the
 *  rows both hold stand in another order, and each value of a row both hold that differs, such as
 *  `asks[<id>].question`. */
export interface ProbeRowsComparison extends ProbeIdsComparison {
  readonly differ: readonly string[];
}

/** One GET route read for the last window the probe applied, against the body it holds. `prs`
 *  and `runs` are null for a route that answers neither; `measures` lists the JSON path of every
 *  measure (every card, for the pipeline) whose value differs, null for a list view's route;
 *  `rows` is a list view's rows, null for every other route; and `agents` an agents view's items
 *  over the route reads of its comparison, null for every other view. A refused read carries its
 *  error. */
export interface ProbeCompareLine {
  readonly at: string;
  readonly type: "compare";
  readonly route: string;
  readonly status: number;
  readonly equal: boolean;
  readonly prs: ProbeIdsComparison | null;
  readonly runs: ProbeIdsComparison | null;
  readonly measures: { readonly equal: boolean; readonly differ: readonly string[] } | null;
  readonly rows: ProbeRowsComparison | null;
  readonly agents: ProbeAgentsComparison | null;
  readonly error?: { readonly code: string; readonly message: string };
}

/** An agents view's comparison (`AgentsComparison`): how many route reads it made, how many items
 *  passed, and the name of each item that failed or is UNKNOWN: a session id for its presence, or
 *  `<session id>.<field>`. */
export interface ProbeAgentsComparison {
  readonly reads: number;
  readonly passed: number;
  readonly failed: readonly string[];
  readonly unknown: readonly string[];
}

export type ProbeLine =
  | ProbeFrameLine
  | ProbeOpenLine
  | ProbeCloseLine
  | ProbeEndLine
  | ProbeCompareLine;

/** What `--body-file` holds: the last change the probe applied, the body and its revisions. */
export interface ProbeHeld {
  readonly seq: string;
  readonly changed_at: string | null;
  readonly body: DeliveryLiveBody;
  readonly revs: DeliveryLiveRevs;
}

const USAGE =
  "usage: bun e2e/delivery-live-probe.ts --url <dispatch> --token-file <file> --view <json> --minutes <n> [--open-within <seconds>] [--read-within <seconds>] [--compare] [--body-file <file>] [--reconnect-spread-ms <n>]";

/** The probe's one subscription. */
const SUB = "probe";
/** The largest delay `setTimeout` keeps, 2^31-1 ms: a longer one does not fit its 32-bit signed
 *  field, and Bun sets it to 1 ms instead. So the probe refuses a duration flag (`--minutes`,
 *  `--open-within`, `--read-within`) longer than this, whose wait would then end at once, and a
 *  `--reconnect-spread-ms` above it, whose draws could pass it and make the probe reopen at once:
 *  the option honoured as its own opposite. */
export const MAX_TIMER_DELAY_MS = 2_147_483_647;
/** Dispatch closes every socket with this code when it shuts down; the page reconnects within the
 *  first attempt's spread (`reconnectDelayMs(0)`). */
const SERVICE_RESTART = 1012;
/** The code the page closes a silent socket with before it opens another (api/live-socket.ts). */
const REPLACED = 4000;
/** The error codes that refuse what the probe sent: its view or its frame. Waiting cannot change
 *  any of these answers, so the watch ends; any other code (DELIVERY_NOT_CONFIGURED) is answered
 *  again once Dispatch can, and the watch goes on. A scoped agents view's query is refused with
 *  the states read's own code (INVALID_QUERY, INVALID_LIMIT, INVALID_OFFSET or
 *  QUERY_KEY_UNKNOWN), and a `credential_requests` or `inbox` view under a credential without the
 *  person scope with OAUTH_SCOPE_REQUIRED. */
const REFUSALS: Readonly<Record<string, true>> = {
  INVALID_FRAME: true,
  INVALID_LIMIT: true,
  INVALID_OFFSET: true,
  INVALID_QUERY: true,
  OAUTH_SCOPE_REQUIRED: true,
  QUERY_KEY_UNKNOWN: true,
};

/** How many rows a list view's body holds at most, by list: Dispatch's `credentialRequestsBound`
 *  (200), its default `listInboxBound` (500) and its `listAgentsBound` (5,000, a view of every
 *  session). The body holds the first rows up to the bound, and `total` counts every row. A
 *  server whose Inbox bound the browser suite's list settings hook moved is compared against the
 *  default. */
const LIST_BOUNDS = {
  agents: 5_000,
  asks: 500,
  pending: 200,
} as const satisfies Readonly<Record<"agents" | "asks" | "pending", number>>;

/** A list view: one reader's list, the agents states, its credential requests or its Inbox. */
type ListView = AgentsLiveView | CredentialRequestsLiveView | InboxLiveView;
/** A view the probe watches: a delivery view or a list view. */
type ProbeView = DeliveryLiveView | ListView;
/** The list view kinds, whose `seq` counts the frames of their subscription: 1 at a snapshot, the
 *  resume's plus 1 at the delta that answers a resume, and 1 more at each later delta. A delivery
 *  view's `seq` is a position in the change log, which a delta moves by as many changes as it
 *  reflects. */
const LIST_KINDS: Readonly<Record<ListView["kind"], true>> = {
  agents: true,
  credential_requests: true,
  inbox: true,
};
const isListView = (view: ProbeView): view is ListView => Object.hasOwn(LIST_KINDS, view.kind);

const MAPS = [
  "issue_titles",
  "session_titles",
  "session_pr_counts",
  "components",
] as const satisfies readonly DeliveryLiveMap[];
/** An agents view's seen maps. */
const AGENTS_MAPS = [
  "last_seen",
  "last_activity",
  "open_asks",
  "tmux_place",
] as const satisfies readonly DeliveryLiveMap[];
const COUNTS = ["facet_counts", "color_counts"] as const satisfies readonly DeliveryLiveCounts[];

type MeasureField = Exclude<keyof DeliveryMeasuresResponse, "window" | "computed_at" | "freshness">;
type PipelineField = Exclude<keyof DeliveryPipelineResponse, "computed_at" | "freshness">;

/** The measures every comparison holds equal: each field but the window, computed_at and
 *  freshness, which a live body keeps as they were last sent. A record, so a field the response
 *  gains fails the type check until it is named here. */
const MEASURE_FIELDS: Readonly<Record<MeasureField, true>> = {
  flags_source: true,
  measures: true,
  status: true,
  targets: true,
  unowned_p0: true,
};
/** The pipeline's days and cards, every field but computed_at and freshness. */
const PIPELINE_FIELDS: Readonly<Record<PipelineField, true>> = {
  days: true,
  merge_to_production: true,
  opened_to_merge: true,
  pr_checks: true,
  production_apply: true,
  staging_apply: true,
  staging_e2e: true,
  targets: true,
};

/** The hours a legion view's `issues` entries may differ by once both are grown to one moment
 *  (0.001 hour, 3.6 s): the server rounds each grown value as its computation rounds, and the
 *  probe grows each value again from the rounded one. */
export const LEGION_HOURS_TOLERANCE = 0.001;

const SERVER_FRAME_TYPES: Readonly<Record<DeliveryServerFrame["type"], true>> = {
  delta: true,
  error: true,
  freshness: true,
  heartbeat: true,
  snapshot: true,
};

// Bun's WebSocket client accepts request headers; the repository's DOM WebSocket type does not.
const BunWebSocket = WebSocket as unknown as new (
  url: string,
  options: { readonly headers: Record<string, string> }
) => WebSocket;

class UsageError extends Error {}

interface Options {
  readonly url: URL;
  readonly tokenFile: string;
  readonly view: ProbeView;
  /** How long the watch runs from its first open, in milliseconds. */
  readonly minutesMs: number;
  /** How long the first dial has to open, in milliseconds. */
  readonly openWithinMs: number;
  /** How long each `--compare` read may receive nothing, in milliseconds. */
  readonly readWithinMs: number;
  readonly compare: boolean;
  readonly bodyFile: string | undefined;
  /** The window the first reconnect attempt's wait is drawn from, the page's own by default. */
  readonly reconnectSpreadMs: number;
}

type Sections = Pick<
  ProbeFrameLine,
  "prs" | "runs" | "session_groups" | "agents" | "pending" | "asks" | "maps" | "counts" | "set"
>;

const now = () => new Date().toISOString();
const write = (line: ProbeLine) => console.log(JSON.stringify(line));
const message = (error: unknown) => (error instanceof Error ? error.message : String(error));

function isServerFrame(value: unknown): value is DeliveryServerFrame {
  return (
    typeof value === "object" &&
    value !== null &&
    "type" in value &&
    typeof value.type === "string" &&
    Object.hasOwn(SERVER_FRAME_TYPES, value.type)
  );
}

const isTimeline = (body: DeliveryLiveBody): body is DeliveryTimelineWithMeasures => "prs" in body;
const isMeasures = (body: DeliveryLiveBody): body is DeliveryMeasuresResponse =>
  "flags_source" in body;
const isPipeline = (body: DeliveryLiveBody): body is DeliveryPipelineResponse => "days" in body;
const isLegionBoard = (body: DeliveryLiveBody): body is LegionBoardResponse =>
  "columns" in body && "header" in body;
const isCredentialRequests = (body: DeliveryLiveBody): body is CredentialRequestsLiveBody =>
  "broker" in body && "pending" in body;
const isInbox = (body: DeliveryLiveBody): body is InboxLiveBody => "asks" in body;
const isAgents = (body: DeliveryLiveBody): body is AgentsLiveBody =>
  "agents" in body && "listener" in body;

function mapValues<V, W>(
  record: Readonly<Record<string, V>>,
  fn: (value: V) => W
): Record<string, W> {
  return Object.fromEntries(Object.entries(record).map(([key, value]) => [key, fn(value)]));
}

/** The wait before reconnect attempt `attempt`, with the first attempt's spread set to
 *  `spreadMs`: `reconnectDelayMs` draws that attempt's wait as `random() × RECONNECT_SPREAD_MS`,
 *  so dividing the draw by that window makes the first attempt's spread `spreadMs` without this
 *  file restating the backoff's arithmetic. It is the first attempt's spread alone, as
 *  `--reconnect-spread-ms` says: a later attempt takes the function's own source, so its backoff
 *  and jitter stay the page's whatever the option is set to.
 *
 *  It enforces no bound of its own. `parseOptions` is what refuses a `spreadMs` above
 *  `MAX_TIMER_DELAY_MS`, because a `setTimeout` delay above that is clamped to 1 ms and the probe
 *  would reopen at once, the option honoured as its opposite; a caller that reaches this function
 *  another way gets that defect back with nothing between it and the timer. */
export function reconnectWaitMs(
  attempt: number,
  spreadMs: number,
  random: () => number = Math.random
): number {
  if (attempt !== 0) return reconnectDelayMs(attempt, random);
  return reconnectDelayMs(0, () => random() * (spreadMs / RECONNECT_SPREAD_MS));
}

function readArgs(argv: readonly string[]) {
  try {
    return parseArgs({
      args: [...argv],
      allowPositionals: false,
      options: {
        "body-file": { type: "string" },
        compare: { type: "boolean" },
        minutes: { type: "string" },
        "open-within": { type: "string" },
        "read-within": { type: "string" },
        "reconnect-spread-ms": { type: "string" },
        "token-file": { type: "string" },
        url: { type: "string" },
        view: { type: "string" },
      },
      strict: true,
    }).values;
  } catch (error) {
    throw new UsageError(message(error));
  }
}

function required(value: string | undefined, flag: string): string {
  if (value === undefined || value === "") throw new UsageError(`${flag} is required`);
  return value;
}

/** `raw`, a number of `unit`, in milliseconds: above 0 and no longer than `MAX_TIMER_DELAY_MS`. */
function duration(flag: string, raw: string, unit: "minutes" | "seconds"): number {
  const unitMs = unit === "minutes" ? 60_000 : 1_000;
  const ms = Number(raw) * unitMs;
  if (!Number.isFinite(ms) || ms <= 0) {
    throw new UsageError(`${flag} is a number of ${unit} above 0, not ${raw}`);
  }
  if (ms > MAX_TIMER_DELAY_MS) {
    // Rounded down to six decimals, so the value named is one the flag takes.
    const largest = Math.floor((MAX_TIMER_DELAY_MS / unitMs) * 1e6) / 1e6;
    throw new UsageError(
      `${flag} is at most ${largest} ${unit}, the longest delay a timer keeps, not ${raw}`
    );
  }
  return ms;
}

/** The view `--view` names. The probe checks what it reads itself (the kind, a timeline or
 *  measures view's window and query, a pipeline view's `at`, a legion view's project, an agents
 *  view's query, which its comparison reads the states read with); Dispatch judges the rest, a
 *  list view's naming its kind and nothing else among it and an agents view's naming its query or
 *  all, and answers a view it refuses with an error frame. */
function parseView(text: string): ProbeView {
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch (error) {
    throw new UsageError(`--view is not JSON: ${message(error)}`);
  }
  if (typeof value !== "object" || value === null || Array.isArray(value)) {
    throw new UsageError("--view is a JSON object");
  }
  const kind = "kind" in value ? value.kind : undefined;
  if (kind === "timeline" || kind === "measures") {
    const window = "window" in value ? value.window : undefined;
    if (typeof window !== "object" || window === null) {
      throw new UsageError(
        `a ${kind} view's "window" is {"preset": 7 | 14 | 28 | 84} or {"from": ..., "to": ...}`
      );
    }
    if (!("query" in value) || typeof value.query !== "string") {
      throw new UsageError(
        `a ${kind} view's "query" is the GET route's query string without from and to ("" for none)`
      );
    }
  } else if (kind === "pipeline") {
    if ("at" in value && typeof value.at !== "string") {
      throw new UsageError(`a pipeline view's "at" is an RFC 3339 time`);
    }
  } else if (kind === "legion") {
    if (!("project" in value) || typeof value.project !== "string" || value.project === "") {
      throw new UsageError(
        `a legion view's "project" is the key of the project whose board it shows`
      );
    }
  } else if (kind === "agents") {
    if ("query" in value && typeof value.query !== "string") {
      throw new UsageError(
        `an agents view's "query" is the query string of GET /api/v1/agents/states (id and role, each repeated)`
      );
    }
  } else if (typeof kind !== "string" || !Object.hasOwn(LIST_KINDS, kind)) {
    throw new UsageError(
      `--view's "kind" is timeline, measures, pipeline, legion, agents, credential_requests or inbox, not ${String(kind)}`
    );
  }
  // Checked above as far as the probe reads it; Dispatch refuses the rest of a malformed view.
  const view = value as ProbeView;
  return view;
}

function parseOptions(argv: readonly string[]): Options {
  const values = readArgs(argv);
  const rawUrl = required(values.url, "--url");
  let url: URL;
  try {
    url = new URL(rawUrl);
  } catch {
    throw new UsageError(`--url is not a URL: ${rawUrl}`);
  }
  if (url.protocol !== "http:" && url.protocol !== "https:") {
    throw new UsageError(`--url is Dispatch's http or https address, not ${rawUrl}`);
  }
  const rawOpenWithin = values["open-within"];
  const rawReadWithin = values["read-within"];
  const rawSpread = values["reconnect-spread-ms"];
  const reconnectSpreadMs = rawSpread === undefined ? RECONNECT_SPREAD_MS : Number(rawSpread);
  if (
    rawSpread?.trim() === "" ||
    !Number.isFinite(reconnectSpreadMs) ||
    reconnectSpreadMs < 0 ||
    reconnectSpreadMs > MAX_TIMER_DELAY_MS
  ) {
    throw new UsageError(
      "--reconnect-spread-ms is a number of milliseconds from 0 to " +
        `${MAX_TIMER_DELAY_MS}, not ${rawSpread}`
    );
  }
  return {
    bodyFile: values["body-file"],
    compare: values.compare === true,
    minutesMs: duration("--minutes", required(values.minutes, "--minutes"), "minutes"),
    openWithinMs:
      rawOpenWithin === undefined
        ? LIVE_SOCKET_SILENT_MS
        : duration("--open-within", rawOpenWithin, "seconds"),
    readWithinMs:
      rawReadWithin === undefined
        ? REQUEST_DEADLINE_MS
        : duration("--read-within", rawReadWithin, "seconds"),
    reconnectSpreadMs,
    tokenFile: required(values["token-file"], "--token-file"),
    url,
    view: parseView(required(values.view, "--view")),
  };
}

async function readToken(file: string): Promise<string> {
  let token: string;
  try {
    token = (await Bun.file(file).text()).trim();
  } catch (error) {
    throw new UsageError(`cannot read --token-file ${file}: ${message(error)}`);
  }
  if (token === "") throw new UsageError(`--token-file ${file} holds no token`);
  return token;
}

/** A delta's changes to `list`, each row by the list's key (`KEYS`), the key its removes name;
 *  null when the delta leaves the list as it was. */
function listChanges(delta: DeliveryLiveDelta, list: DeliveryLiveList): ProbeListChanges | null {
  const changed = delta.items[list];
  if (changed === undefined) return null;
  // The delta's rows of `list` are the rows its key reads, as applyDelta keys them.
  const key = KEYS[list] as (row: object) => string;
  return { remove: [...changed.remove], upsert: (changed.upsert as readonly object[]).map(key) };
}

/** Every section of a frame line, as a frame that carries none of them has it. */
const NO_SECTIONS: Sections = {
  agents: null,
  asks: null,
  counts: null,
  maps: null,
  pending: null,
  prs: null,
  runs: null,
  session_groups: null,
  set: null,
};

/** What a snapshot's body holds, counted. A timeline body has lists, maps and counts, a Legion
 *  board one map, its `issues`, an agents view its rows and its four seen maps, and any other list
 *  view's body its one list (a credential_requests view with no broker holds no rows); no other
 *  body has any. */
function holds(body: DeliveryLiveBody): Sections {
  if (isLegionBoard(body))
    return { ...NO_SECTIONS, maps: { issues: Object.keys(body.issues ?? {}).length } };
  if (isAgents(body)) {
    return {
      ...NO_SECTIONS,
      agents: body.agents.length,
      maps: Object.fromEntries(AGENTS_MAPS.map((name) => [name, Object.keys(body[name]).length])),
    };
  }
  if (isCredentialRequests(body)) return { ...NO_SECTIONS, pending: (body.pending ?? []).length };
  if (isInbox(body)) return { ...NO_SECTIONS, asks: body.asks.length };
  if (!isTimeline(body)) return NO_SECTIONS;
  return {
    ...NO_SECTIONS,
    counts: Object.fromEntries(
      COUNTS.map((name) => [
        name,
        mapValues(body[name] ?? {}, (values) => Object.keys(values).length),
      ])
    ),
    maps: Object.fromEntries(MAPS.map((name) => [name, Object.keys(body[name] ?? {}).length])),
    prs: (body.prs ?? []).length,
    runs: (body.runs ?? []).length,
    session_groups: (body.session_groups ?? []).length,
  };
}

/** What a delta changes, by key. */
function changes(delta: DeliveryLiveDelta): Sections {
  return {
    agents: listChanges(delta, "agents"),
    asks: listChanges(delta, "asks"),
    counts: mapValues(delta.counts, (facets) =>
      mapValues(facets ?? {}, (values) => Object.keys(values))
    ),
    maps: mapValues(delta.maps, (entries) => Object.keys(entries ?? {})),
    pending: listChanges(delta, "pending"),
    prs: listChanges(delta, "prs"),
    runs: listChanges(delta, "runs"),
    session_groups: listChanges(delta, "session_groups"),
    set: Object.keys(delta.set),
  };
}

function frameLine(frame: DeliveryServerFrame, bytes: number): ProbeFrameLine {
  const line: ProbeFrameLine = {
    ...NO_SECTIONS,
    at: now(),
    bytes,
    changed_at: null,
    seq: null,
    type: frame.type,
  };
  switch (frame.type) {
    case "snapshot":
      return { ...line, ...holds(frame.body), changed_at: frame.changed_at, seq: frame.seq };
    case "delta":
      return { ...line, ...changes(frame), changed_at: frame.changed_at, seq: frame.seq };
    case "error":
      return { ...line, code: frame.code, message: frame.message };
    case "freshness":
      return { ...line, freshness: frame.freshness, stale: frame.stale };
    case "heartbeat":
      return line;
  }
}

/** A comparison the watch runs once `--minutes` has passed, while its socket stays open and each
 *  frame goes on applying: it reads the body the probe holds at each moment through `held`, stops
 *  early once `going` answers false (a frame broke the contract, or a signal came), and resolves
 *  whether every item it judged passed. */
type During = (held: () => ProbeHeld | null, going: () => boolean) => Promise<boolean>;

/** Watches `options.view` until `--minutes` pass from its socket's first open, or a Ctrl-C or
 *  SIGTERM, then runs `during` where it is given and a snapshot arrived, and resolves with the body
 *  the probe holds then, or null when no snapshot arrived, and `during`'s answer, null where it ran
 *  none. Rejects when the first connection is refused or does not open within `--open-within`,
 *  Dispatch refuses the view, or a frame breaks the contract, `during`'s time included. */
async function watch(
  options: Options,
  token: string,
  during?: During
): Promise<{ readonly held: ProbeHeld | null; readonly equal: boolean | null }> {
  const liveUrl = new URL("/ws/live", options.url);
  liveUrl.protocol = options.url.protocol === "https:" ? "wss:" : "ws:";
  let held: ProbeHeld | null = null;
  let socket: WebSocket | null = null;
  let attempt = 0;
  let lastFrameAt = 0;
  let cancelReconnect: (() => void) | undefined;
  // Armed at the first dial for `--open-within`, which fails the watch; the first open arms it
  // again for `--minutes` from then, which ends the watch cleanly.
  let timer: Timer | undefined;
  // Whether the first open has come; the time `--minutes` counts from goes to `timeUp` as its
  // argument.
  let opened = false;
  // Settles once, with why the watch ended early, or with nothing once its time is up or a signal
  // came. broken is the first failure, one while `during` runs included, and interrupted whether
  // a signal came.
  const ended = Promise.withResolvers<Error | undefined>();
  let broken: Error | undefined;
  let interrupted = false;
  const fail = (reason: string) => {
    broken ??= new Error(reason);
    ended.resolve(broken);
  };
  const stop = () => {
    interrupted = true;
    ended.resolve(undefined);
  };
  // `--minutes` is up only once that much of this clock has passed since the first open, at
  // `from`; a timer that fires early is armed again for what is left.
  const timeUp = (from: number) => {
    const at = Date.now();
    const left = from + options.minutesMs - at;
    if (left > 0) {
      timer = setTimeout(timeUp, left, from);
      return;
    }
    write({ at: new Date(at).toISOString(), type: "end" });
    ended.resolve(undefined);
  };

  // The contract pairs each view kind with its resume, so the frame is one kind's or the other's:
  // a delivery view and a list view each resume from the seq and revisions the probe holds.
  const subscribeFrame = (): LiveSubscribe => {
    const { view } = options;
    const frame = {
      sub: SUB,
      type: "subscribe",
      ...(held !== null && { resume: { revs: held.revs, seq: held.seq } }),
    } as const;
    return isListView(view) ? { ...frame, view } : { ...frame, view };
  };

  const apply = (frame: DeliveryServerFrame) => {
    if (frame.type === "error") {
      if (frame.sub === SUB && Object.hasOwn(REFUSALS, frame.code)) {
        fail(`Dispatch refused the view: ${frame.code}: ${frame.message}`);
      }
      return;
    }
    if (frame.type !== "snapshot" && frame.type !== "delta") return;
    if (frame.sub !== SUB) {
      fail(`a ${frame.type} for subscription ${frame.sub}, which the probe never made`);
      return;
    }
    if (frame.type === "snapshot") {
      held = { body: frame.body, changed_at: frame.changed_at, revs: frame.revs, seq: frame.seq };
      return;
    }
    if (held === null) {
      fail("a delta arrived before its subscription's snapshot");
      return;
    }
    // A list view's seq counts its subscription's frames, so its delta comes at one more than the
    // frame the probe holds, the delta that answers a resume included.
    if (isListView(options.view) && Number(frame.seq) !== Number(held.seq) + 1) {
      fail(
        `a delta at seq ${frame.seq} after the frame at seq ${held.seq}: ` +
          "a list view's delta comes at one more than the frame before it"
      );
      return;
    }
    held = {
      body: applyDelta(held.body, frame),
      changed_at: frame.changed_at,
      revs: applyRevs(held.revs, frame.revs),
      seq: frame.seq,
    };
  };

  const receive = (data: unknown) => {
    if (typeof data !== "string") {
      fail("Dispatch sent a binary frame; the live route sends text");
      return;
    }
    lastFrameAt = Date.now();
    attempt = 0;
    let frame: unknown;
    try {
      frame = JSON.parse(data);
    } catch (error) {
      fail(`a frame that is not JSON (${message(error)})`);
      return;
    }
    if (!isServerFrame(frame)) {
      fail(`a frame of no type the contract names: ${data.slice(0, 200)}`);
      return;
    }
    write(frameLine(frame, Buffer.byteLength(data)));
    apply(frame);
  };

  const open = () => {
    cancelReconnect = undefined;
    lastFrameAt = Date.now();
    const next = new BunWebSocket(liveUrl.href, { headers: { Authorization: `Bearer ${token}` } });
    socket = next;
    // Each listener ignores a socket the probe has already let go, whose events still arrive.
    next.addEventListener("open", () => {
      if (socket !== next) return;
      const at = Date.now();
      if (!opened) {
        clearTimeout(timer);
        opened = true;
        timer = setTimeout(timeUp, options.minutesMs, at);
      }
      lastFrameAt = at;
      write({ at: new Date(at).toISOString(), resume: held?.seq ?? null, type: "open" });
      next.send(JSON.stringify(subscribeFrame()));
    });
    next.addEventListener("message", (event) => {
      if (socket === next) receive(event.data);
    });
    next.addEventListener("close", (event) => {
      if (socket === next) lost(event.code, event.reason);
    });
  };

  const lost = (code: number, reason: string) => {
    socket = null;
    // The close line carries the wait the probe computed before it would open again, so a reader
    // sees what `--reconnect-spread-ms` and the backoff came to; a close answered with no timer
    // reports none.
    const closed = (waitMs: number | null) =>
      write({ at: now(), code, reason, type: "close", wait_ms: waitMs });
    if (!opened) {
      closed(null);
      fail(`Dispatch refused the connection to ${liveUrl.href}: ${reason || `close ${code}`}`);
      return;
    }
    if (code === LIVE_SOCKET_MAX_AGE_CLOSE) {
      closed(null);
      open();
      return;
    }
    // As the page does: Dispatch's restart close starts the backoff over, so the next attempt
    // waits within the first attempt's spread, which `--reconnect-spread-ms` sets.
    if (code === SERVICE_RESTART) attempt = 0;
    const delayMs = reconnectWaitMs(attempt, options.reconnectSpreadMs);
    closed(delayMs);
    const handle = setTimeout(open, delayMs);
    attempt += 1;
    cancelReconnect = () => clearTimeout(handle);
  };

  // After the first open, a socket that carried no frame for three heartbeats is dead without
  // knowing it: replace it. Before the first open, `--open-within` judges the dial.
  const silence = setInterval(() => {
    if (!opened || socket === null || Date.now() - lastFrameAt <= LIVE_SOCKET_SILENT_MS) {
      return;
    }
    const silent = socket;
    socket = null;
    const reason = `no frame for ${LIVE_SOCKET_SILENT_MS / 1000} s`;
    write({ at: now(), code: REPLACED, reason, type: "close", wait_ms: null });
    silent.close(REPLACED, reason);
    open();
  }, 1_000);
  process.once("SIGINT", stop);
  process.once("SIGTERM", stop);
  const shutDown = () => {
    clearTimeout(timer);
    clearInterval(silence);
    cancelReconnect?.();
    process.off("SIGINT", stop);
    process.off("SIGTERM", stop);
    const closing = socket;
    socket = null;
    closing?.close(1000);
  };

  timer = setTimeout(
    () =>
      fail(
        `the socket to ${liveUrl.href} did not open within ${options.openWithinMs / 1000} s (--open-within)`
      ),
    options.openWithinMs
  );
  open();
  const failure = await ended.promise;
  let equal: boolean | null = null;
  if (failure === undefined && !interrupted && during !== undefined && held !== null) {
    equal = await during(
      () => held,
      () => broken === undefined && !interrupted
    );
  }
  shutDown();
  if (broken !== undefined) throw broken;
  return { equal, held };
}

/** The comparison of one route's answer with the body the probe holds. */
type Checked = Pick<ProbeCompareLine, "prs" | "runs" | "measures" | "rows">;

interface Read {
  readonly route: string;
  readonly check: (answer: unknown) => Checked;
  /** The headers the read sends beside the bearer: those the page sends that shape the answer. */
  readonly headers: Readonly<Record<string, string>>;
}

function read<A>(
  route: string,
  check: (answer: A) => Checked,
  headers: Readonly<Record<string, string>> = {}
): Read {
  // The route answers its own body, as its contract types it; the check reads the fields it names.
  return { check: (answer) => check(answer as A), headers, route };
}

function compareIds(
  held: readonly (string | number)[],
  answer: readonly (string | number)[]
): ProbeIdsComparison {
  const mine = new Set(held.map(String));
  const theirs = new Set(answer.map(String));
  const missing = [...theirs].filter((id) => !mine.has(id)).sort();
  const extra = [...mine].filter((id) => !theirs.has(id)).sort();
  return { equal: missing.length === 0 && extra.length === 0, extra, missing };
}

/** The JSON paths at or below `path` where `a` and `b` differ; an array whose length differs is
 *  one difference, at its own path, and two numbers within `tolerance` of each other are the
 *  same. At the default tolerance of 0 two numbers are the same only where they are `===`, so NaN
 *  differs from NaN, 0 and -0 are the same, and an infinity is the same as itself alone. */
function differences(a: unknown, b: unknown, path: string, tolerance = 0): string[] {
  if (a === b) return [];
  if (typeof a === "number" && typeof b === "number") {
    return Math.abs(a - b) <= tolerance ? [] : [path];
  }
  if (Array.isArray(a) && Array.isArray(b)) {
    if (a.length !== b.length) return [path];
    return a.flatMap((item, index) => differences(item, b[index], `${path}[${index}]`, tolerance));
  }
  if (
    typeof a === "object" &&
    a !== null &&
    !Array.isArray(a) &&
    typeof b === "object" &&
    b !== null &&
    !Array.isArray(b)
  ) {
    const left = new Map<string, unknown>(Object.entries(a));
    const right = new Map<string, unknown>(Object.entries(b));
    const keys = [...new Set([...left.keys(), ...right.keys()])].sort();
    return keys.flatMap((key) =>
      differences(left.get(key), right.get(key), `${path}.${key}`, tolerance)
    );
  }
  return [path];
}

function compareFields<F extends string>(
  held: Readonly<Record<F, unknown>>,
  answer: Readonly<Record<F, unknown>>,
  fields: Readonly<Record<F, true>>
): NonNullable<Checked["measures"]> {
  // Object.keys of a literal record holds exactly the keys its type names.
  const names = Object.keys(fields) as F[];
  const differ = names.flatMap((field) => differences(held[field], answer[field], field));
  return { differ, equal: differ.length === 0 };
}

/** A list view's rows against the rows its route answers for the same reader, `answer` in the
 *  view's order, each row by the list's key (`KEYS`), as `ProbeRowsComparison` says. The route
 *  answers every row and the view its first rows up to the kind's bound (`LIST_BOUNDS`), so the
 *  route's first rows up to that bound are compared, whatever the body holds: a body that holds
 *  fewer misses the rest. Its total is compared with the route's count. */
function compareRows<R extends object>(
  list: "pending" | "asks",
  held: readonly R[],
  total: number,
  answer: readonly R[]
): ProbeRowsComparison {
  // The rows of `list` are the rows its key reads, as applyDelta keys them.
  const key = KEYS[list] as (row: object) => string;
  const shown = answer.slice(0, LIST_BOUNDS[list]);
  const { equal, extra, missing } = compareIds(held.map(key), shown.map(key));
  const theirs = new Map(shown.map((row) => [key(row), row]));
  const mine = new Set(held.map(key));
  const heldOrder = held.map(key).filter((id) => theirs.has(id));
  const shownOrder = shown.map(key).filter((id) => mine.has(id));
  const differ = [
    ...(total === answer.length ? [] : ["total"]),
    ...(heldOrder.every((id, index) => id === shownOrder[index]) ? [] : [list]),
    ...held.flatMap((row) => {
      const other = theirs.get(key(row));
      return other === undefined ? [] : differences(row, other, `${list}[${key(row)}]`);
    }),
  ];
  return { differ, equal: equal && differ.length === 0, extra, missing };
}

/** A Legion board's `issues` entry grown to `moment`, the rule the server's read closes a row by
 *  (`legionfacts.Row.At`): each value its `growth` names plus its rate times the hours from its
 *  `as_of`, and `as_of` moved to `moment`. An entry whose values stand (no `as_of`), and a moment
 *  at or before its `as_of`, is the entry as it stands. For comparison alone, `work_last_at` is
 *  answered as hours since the epoch, so one tolerance in hours holds every value, and an hours
 *  column that grows to nothing is left out, as the server leaves it. */
export function legionEntryAt(entry: LegionBoardFacts, moment: number): Record<string, unknown> {
  const asOf = entry.as_of === null ? null : Date.parse(entry.as_of);
  const hours = asOf === null || moment <= asOf ? 0 : (moment - asOf) / 3_600_000;
  const growth = entry.growth;
  const phases: Record<string, number> = { ...(entry.hours_by_phase ?? {}) };
  for (const [column, rate] of Object.entries(growth?.hours_by_phase ?? {})) {
    phases[column] = (phases[column] ?? 0) + rate * hours;
  }
  for (const [column, value] of Object.entries(phases)) {
    if (Math.abs(value) < LEGION_HOURS_TOLERANCE / 2) delete phases[column];
  }
  const lastAt = entry.work_last_at === null ? null : Date.parse(entry.work_last_at) / 3_600_000;
  return {
    ...entry,
    as_of: null,
    growth:
      growth === null ? null : { ...growth, hours_by_phase: { ...(growth.hours_by_phase ?? {}) } },
    hours_by_phase: phases,
    slot_hours: entry.slot_hours + (growth?.slot_hours ?? 0) * hours,
    work_hours: entry.work_hours + (growth?.work_hours ?? 0) * hours,
    work_last_at: lastAt === null ? null : lastAt + (growth?.work_last_at ?? 0) * hours,
  };
}

/** Every `issues` entry of a board grown to `moment` (`legionEntryAt`). */
export function legionIssuesAt(
  issues: LegionBoardResponse["issues"],
  moment: number
): Record<string, Record<string, unknown>> {
  return mapValues(issues ?? {}, (entry) => legionEntryAt(entry, moment));
}

/** A Legion board held from the live view against the board the GET answers: every field but
 *  `computed_at`, which moves on every compute, and `header.facts_cursor_age_seconds`, which the
 *  read measures at its own moment; each `issues` entry of both grown to the GET's `computed_at`
 *  first, so a push and a read made at two moments compare as one, and its values held to
 *  `LEGION_HOURS_TOLERANCE`. */
export function compareLegionBoards(
  held: LegionBoardResponse,
  answer: LegionBoardResponse
): NonNullable<Checked["measures"]> {
  const moment = Date.parse(answer.computed_at);
  const without = (board: LegionBoardResponse) => {
    const { computed_at: _computed, issues: _issues, header, ...rest } = board;
    const { facts_cursor_age_seconds: _age, ...kept } = header;
    return { ...rest, header: kept };
  };
  const differ = [
    ...differences(without(held), without(answer), "board"),
    ...differences(
      legionIssuesAt(held.issues, moment),
      legionIssuesAt(answer.issues, moment),
      "issues",
      LEGION_HOURS_TOLERANCE
    ),
  ];
  return { differ, equal: differ.length === 0 };
}

/** The GET routes that answer the figures `body` holds, for the window it last applied, or the
 *  rows a list view holds, for the same reader. */
function readsFor(view: ProbeView, body: DeliveryLiveBody): Read[] {
  const query = (base: string, window: DeliveryTimelineWithMeasures["window"]) => {
    const params = new URLSearchParams(base);
    params.set("from", window.from);
    params.set("to", window.to);
    return params.toString();
  };
  switch (view.kind) {
    case "timeline": {
      if (!isTimeline(body)) throw new Error("the timeline view's snapshot is not a timeline body");
      const params = query(view.query, body.window);
      return [
        read<DeliveryTimelineWithMeasures>(`/api/v1/delivery/timeline?${params}`, (answer) => ({
          measures: compareFields(body.measures, answer.measures, MEASURE_FIELDS),
          prs: compareIds(
            (body.prs ?? []).map((pr) => pr.id),
            (answer.prs ?? []).map((pr) => pr.id)
          ),
          rows: null,
          runs: compareIds(
            (body.runs ?? []).map((run) => run.id),
            (answer.runs ?? []).map((run) => run.id)
          ),
        })),
        read<DeliveryMeasuresResponse>(`/api/v1/delivery/measures?${params}`, (answer) => ({
          measures: compareFields(body.measures, answer, MEASURE_FIELDS),
          prs: null,
          rows: null,
          runs: null,
        })),
      ];
    }
    case "measures": {
      if (!isMeasures(body)) throw new Error("the measures view's snapshot is not a measures body");
      return [
        read<DeliveryMeasuresResponse>(
          `/api/v1/delivery/measures?${query(view.query, body.window)}`,
          (answer) => ({
            measures: compareFields(body, answer, MEASURE_FIELDS),
            prs: null,
            rows: null,
            runs: null,
          })
        ),
      ];
    }
    case "pipeline": {
      if (!isPipeline(body)) throw new Error("the pipeline view's snapshot is not a pipeline body");
      const route =
        view.at === undefined
          ? "/api/v1/delivery/pipeline"
          : `/api/v1/delivery/pipeline?${new URLSearchParams({ at: view.at })}`;
      return [
        read<DeliveryPipelineResponse>(route, (answer) => ({
          measures: compareFields(body, answer, PIPELINE_FIELDS),
          prs: null,
          rows: null,
          runs: null,
        })),
      ];
    }
    case "legion": {
      if (!isLegionBoard(body)) throw new Error("the legion view's snapshot is not a Legion board");
      return [
        read<LegionBoardResponse>(
          `/api/v1/projects/${encodeURIComponent(view.project)}/legion/board`,
          (answer) => ({
            measures: compareLegionBoards(body, answer),
            prs: null,
            rows: null,
            runs: null,
          })
        ),
      ];
    }
    case "credential_requests": {
      if (!isCredentialRequests(body)) {
        throw new Error(
          "the credential_requests view's snapshot is not a credential_requests body"
        );
      }
      return [
        // The reader's own requests, which the route answers in the broker's order and with null
        // for a Dispatch with no broker: sorted here as the view sorts them (ORDERS.pending).
        read<CredentialPendingResponse | null>(
          "/api/v1/credential-requests?approver=me",
          (answer) => ({
            measures: null,
            prs: null,
            rows: compareRows(
              "pending",
              body.pending ?? [],
              body.total,
              [...(answer?.pending ?? [])].sort(ORDERS.pending)
            ),
            runs: null,
          })
        ),
      ];
    }
    case "inbox": {
      if (!isInbox(body)) throw new Error("the inbox view's snapshot is not an inbox body");
      return [
        // The browser's own header, so the route answers each row's display trees, as the view's
        // rows carry them.
        read<InboxRow[]>(
          "/api/v1/inbox",
          (answer) => ({
            measures: null,
            prs: null,
            rows: compareRows("asks", body.asks, body.total, answer),
            runs: null,
          }),
          { "Dispatch-Trees": "1" }
        ),
      ];
    }
    default:
      // The probe drives the timeline, measures, pipeline, legion, credential_requests and inbox
      // views; the `/ws/live` `legion_issue` view is read by no probe row.
      throw new Error(`the delivery-live probe drives no ${view.kind} view`);
  }
}

/** One route read and compared. Dispatch has `withinMs` to send something, as the page gives a
 *  GET: `readUntilSilent` starts the time over as the headers arrive and as each piece of the body
 *  does, so a body that keeps coming is read however slowly, and one that stops fails the read. */
async function compareRead(
  base: URL,
  token: string,
  route: Read,
  withinMs: number
): Promise<ProbeCompareLine> {
  const { response, text } = await readUntilSilent(
    route.route,
    (signal) =>
      fetch(new URL(route.route, base), {
        headers: { ...route.headers, Authorization: `Bearer ${token}` },
        signal,
      }),
    withinMs
  );
  const refused = (code: string, reason: string): ProbeCompareLine => ({
    agents: null,
    at: now(),
    equal: false,
    error: { code, message: reason },
    measures: null,
    prs: null,
    route: route.route,
    rows: null,
    runs: null,
    status: response.status,
    type: "compare",
  });
  let answer: unknown;
  try {
    answer = JSON.parse(text);
  } catch {
    return refused(response.ok ? "NOT_JSON" : `HTTP_${response.status}`, text.slice(0, 200));
  }
  if (!response.ok) {
    if (typeof answer !== "object" || answer === null) {
      return refused(`HTTP_${response.status}`, text.slice(0, 200));
    }
    return refused(
      "code" in answer && typeof answer.code === "string" ? answer.code : `HTTP_${response.status}`,
      "error" in answer && typeof answer.error === "string" ? answer.error : text.slice(0, 200)
    );
  }
  const checked = route.check(answer);
  const equal = [checked.prs, checked.runs, checked.measures, checked.rows].every(
    (part) => part === null || part.equal
  );
  return {
    agents: null,
    at: now(),
    equal,
    ...checked,
    route: route.route,
    status: response.status,
    type: "compare",
  };
}

/** Reads each GET route for `held`'s window and writes its comparison; true when all are equal. */
async function compare(options: Options, token: string, held: ProbeHeld): Promise<boolean> {
  let equal = true;
  for (const route of readsFor(options.view, held.body)) {
    const line = await compareRead(options.url, token, route, options.readWithinMs);
    write(line);
    equal &&= line.equal;
  }
  return equal;
}

/** How often an agents view's comparison reads the route, and for how long at most. */
export const AGENTS_COMPARE_EVERY_MS = 2_000;
export const AGENTS_COMPARE_FOR_MS = 60_000;
/** How long the route's answer for an item stands, the body still differing, before the item
 *  fails. */
export const AGENTS_ROUTE_STOOD_MS = 15_000;
/** How far apart two moments of one session (its last_seen, its last_activity) may be and agree:
 *  a heartbeat and an event move them between two reads. */
export const AGENTS_MOMENTS_WITHIN_MS = 15_000;
/** The fields that hold a moment, which agree within `AGENTS_MOMENTS_WITHIN_MS`. */
const AGENTS_MOMENTS: Readonly<Record<string, true>> = { last_activity: true, last_seen: true };

/** A session's row, by its fields' names: a state row, or a full row of `GET /api/v1/agents`. */
export type AgentsRow = Readonly<Record<string, unknown>>;

/** The rows of an agents view's body, by session id: its state rows, or with `full` the full rows a
 *  page builds of a view with `seen`, each state row with its seen entries in place of its
 *  last_seen (`agentsLiveBody`'s maps). */
export function agentsRowsOf(body: AgentsLiveBody, full: boolean): Map<string, AgentsRow> {
  return new Map(
    body.agents.map((row) => [
      row.session_id,
      full
        ? {
            ...row,
            last_activity: body.last_activity[row.session_id] ?? null,
            last_seen: body.last_seen[row.session_id] ?? null,
            open_asks: body.open_asks[row.session_id] ?? 0,
          }
        : row,
    ])
  );
}

/** The rows of `GET /api/v1/agents`, or of a scoped view's states read, that the view can hold,
 *  by session id. A scoped view can hold every row its query's read answers. A view of every
 *  session holds, of the sessions its reader may see, the first `LIST_BOUNDS.agents` in session
 *  id order, as Dispatch orders them (by the id's bytes, Go's `strings.Compare`), while the route
 *  answers every session, newest heartbeat first. Where the body is complete the access rule
 *  withheld no session, so those are the route's first `LIST_BOUNDS.agents` by session id. Where it
 *  is not, which sessions it withheld is not known: a body holding the whole bound holds the first
 *  rows up to its last session id, so a route row past that id is no row of the view, and a row
 *  up to it that the body lacks stays withheld (UNKNOWN in `AgentsComparison`); a body under the
 *  bound is cut nowhere. */
export function agentsInView(
  rows: readonly AgentsRow[],
  body: AgentsLiveBody,
  scoped: boolean
): Map<string, AgentsRow> {
  const route = new Map(rows.map((row) => [String(row.session_id), row]));
  if (scoped || (!body.complete && body.agents.length < LIST_BOUNDS.agents)) return route;
  const ordered = [...route.keys()]
    .map((id) => ({ bytes: Buffer.from(id), id }))
    .sort((a, b) => Buffer.compare(a.bytes, b.bytes));
  let kept = ordered.slice(0, LIST_BOUNDS.agents);
  if (!body.complete) {
    const last = body.agents
      .map((row) => Buffer.from(row.session_id))
      .reduce((a, b) => (Buffer.compare(a, b) >= 0 ? a : b));
    kept = ordered.filter(({ bytes }) => Buffer.compare(bytes, last) <= 0);
  }
  return new Map(kept.map(({ id }) => [id, route.get(id) as AgentsRow]));
}

/** Whether two moments agree: both none, or each a time, in epoch milliseconds or RFC 3339, no
 *  further apart than `AGENTS_MOMENTS_WITHIN_MS`. */
function momentsAgree(theirs: unknown, mine: unknown): boolean {
  if (theirs === null || mine === null) return theirs === mine;
  const at = (moment: unknown) =>
    typeof moment === "number" ? moment : Date.parse(String(moment));
  return Math.abs(at(theirs) - at(mine)) <= AGENTS_MOMENTS_WITHIN_MS;
}

/** One item of an agents comparison: the route's answer for it, as JSON, since when the route has
 *  answered it so, and its verdict once it has one. */
interface AgentsItem {
  route: string;
  since: number;
  verdict: "pass" | "fail" | undefined;
}

/** An agents view against its route. Each item is a session id's presence, or a field of
 *  `fields` of a session both hold (`<session id>.<field>`). Each observation, at a moment of the
 *  caller's clock, judges every item the route or the body names: an item passes once body and
 *  route agree on it, and fails once the route's answer for it has stood `AGENTS_ROUTE_STOOD_MS`
 *  while the body differs; a verdict stands. An id the route holds that the body lacks while its
 *  `complete` is false never fails, since the access rule may have withheld it. What has no
 *  verdict at the end is UNKNOWN. */
export class AgentsComparison {
  readonly #fields: readonly string[];
  readonly #items = new Map<string, AgentsItem>();

  constructor(fields: readonly string[]) {
    this.#fields = fields;
  }

  /** Judges every item at `at`: the body's rows and whether it is complete, against the route's
   *  rows, each by session id. */
  observe(
    at: number,
    body: { readonly rows: ReadonlyMap<string, AgentsRow>; readonly complete: boolean },
    route: ReadonlyMap<string, AgentsRow>
  ): void {
    for (const id of new Set([...route.keys(), ...body.rows.keys()])) {
      const theirs = route.get(id);
      const mine = body.rows.get(id);
      const withheld = theirs !== undefined && mine === undefined && !body.complete;
      this.#judge(id, at, theirs !== undefined, mine !== undefined, withheld, false);
      if (theirs === undefined || mine === undefined) continue;
      for (const field of this.#fields) {
        const moment = AGENTS_MOMENTS[field] === true;
        this.#judge(
          `${id}.${field}`,
          at,
          theirs[field] ?? null,
          mine[field] ?? null,
          false,
          moment
        );
      }
    }
  }

  #judge(
    name: string,
    at: number,
    theirs: unknown,
    mine: unknown,
    withheld: boolean,
    moment: boolean
  ) {
    const route = JSON.stringify(theirs);
    let item = this.#items.get(name);
    if (item === undefined) {
      item = { route, since: at, verdict: undefined };
      this.#items.set(name, item);
    } else if (item.route !== route) {
      item.route = route;
      item.since = at;
    }
    if (item.verdict !== undefined) return;
    if (moment ? momentsAgree(theirs, mine) : route === JSON.stringify(mine)) {
      item.verdict = "pass";
    } else if (!withheld && at - item.since >= AGENTS_ROUTE_STOOD_MS) {
      item.verdict = "fail";
    }
  }

  /** Whether every item has its verdict, so no later read can change the comparison. */
  decided(): boolean {
    return [...this.#items.values()].every((item) => item.verdict !== undefined);
  }

  /** The comparison over `reads` route reads: the items passed, failed and UNKNOWN. */
  result(reads: number): ProbeAgentsComparison {
    const named = (verdict: AgentsItem["verdict"]) =>
      [...this.#items].filter(([, item]) => item.verdict === verdict).map(([name]) => name);
    return {
      failed: named("fail").sort(),
      passed: named("pass").length,
      reads,
      unknown: named(undefined).sort(),
    };
  }
}

/** Compares an agents view with its route while the watch goes on (`During`): it reads `GET
 *  /api/v1/agents` for a view of every session, or the states read of a scoped view's query, every
 *  `AGENTS_COMPARE_EVERY_MS` for up to `AGENTS_COMPARE_FOR_MS`, until every item has its verdict,
 *  and judges the body the probe holds at each read (`AgentsComparison`). A view of every session
 *  with `seen` is compared as the full rows it builds; any other as its state rows. It writes the
 *  comparison's line, names each UNKNOWN item on stderr, and answers whether no item failed and at
 *  least one was judged, since a comparison that judged none compared nothing; a refused read
 *  writes that read's line and answers false. */
async function compareAgents(
  options: Options,
  token: string,
  held: () => ProbeHeld | null,
  going: () => boolean
): Promise<boolean> {
  const view = options.view as AgentsLiveView;
  const scoped = "query" in view;
  const full = !scoped && view.seen === true;
  const fields = scoped
    ? ["title", "roles", "state", "last_seen"]
    : ["title", "roles", "state", ...(full ? ["open_asks", "last_seen", "last_activity"] : [])];
  const comparison = new AgentsComparison(fields);
  const route = "query" in view ? `/api/v1/agents/states?${view.query}` : "/api/v1/agents";
  let answered: readonly AgentsRow[] = [];
  // The read keeps the route's rows: the agents list answers them whole, the states read in a page.
  const reading = read<{ readonly items: readonly AgentsRow[] | null } | readonly AgentsRow[]>(
    route,
    (answer) => {
      answered = "items" in answer ? (answer.items ?? []) : answer;
      return { measures: null, prs: null, rows: null, runs: null };
    }
  );
  const started = Date.now();
  let reads = 0;
  let status = 0;
  for (;;) {
    const line = await compareRead(options.url, token, reading, options.readWithinMs);
    if (line.error !== undefined) {
      write(line);
      return false;
    }
    reads += 1;
    status = line.status;
    const body = held()?.body;
    if (body === undefined || !isAgents(body)) {
      throw new Error("the agents view's snapshot is not an agents body");
    }
    const at = Date.now();
    comparison.observe(
      at,
      { complete: body.complete, rows: agentsRowsOf(body, full) },
      agentsInView(answered, body, scoped)
    );
    if (comparison.decided() || at - started >= AGENTS_COMPARE_FOR_MS || !going()) break;
    await Bun.sleep(AGENTS_COMPARE_EVERY_MS);
  }
  const agents = comparison.result(reads);
  const judged = agents.passed + agents.failed.length;
  const equal = judged > 0 && agents.failed.length === 0;
  write({
    agents,
    at: now(),
    equal,
    measures: null,
    prs: null,
    route,
    rows: null,
    runs: null,
    status,
    type: "compare",
  });
  for (const item of agents.unknown) {
    console.error(
      `delivery-live-probe: UNKNOWN ${item}: the route's answer for it never stood ` +
        `${AGENTS_ROUTE_STOOD_MS / 1000} s, or the body is not complete and lacks it`
    );
  }
  if (judged === 0) {
    console.error(
      `delivery-live-probe: UNKNOWN: the agents comparison judged no item over ${reads} ` +
        `read${reads === 1 ? "" : "s"} of ${route}, so it compared nothing`
    );
  }
  return equal;
}

async function main(argv: readonly string[]): Promise<number> {
  let options: Options;
  let token: string;
  try {
    options = parseOptions(argv);
    token = await readToken(options.tokenFile);
  } catch (error) {
    if (!(error instanceof UsageError)) throw error;
    console.error(`${error.message}\n${USAGE}`);
    return 2;
  }
  try {
    // An agents view is compared while its socket stays open (compareAgents); every other view
    // once its watch has ended.
    const agents = options.compare && options.view.kind === "agents";
    const { held, equal } = await watch(
      options,
      token,
      agents ? (current, going) => compareAgents(options, token, current, going) : undefined
    );
    if (options.bodyFile !== undefined) {
      writeFileSync(options.bodyFile, `${JSON.stringify(held)}\n`);
    }
    if (!options.compare) return 0;
    if (held === null) {
      console.error("delivery-live-probe: nothing to compare: no snapshot arrived");
      return 1;
    }
    if (agents) {
      if (equal === null) {
        console.error("delivery-live-probe: the watch ended before the agents view was compared");
        return 1;
      }
      return equal ? 0 : 1;
    }
    return (await compare(options, token, held)) ? 0 : 1;
  } catch (error) {
    console.error(`delivery-live-probe: ${message(error)}`);
    return 1;
  }
}

// The test imports `reconnectWaitMs`, `MAX_TIMER_DELAY_MS` and the agents comparison from this
// file: the command line runs only when bun runs the probe itself.
if (import.meta.main) {
  process.exit(await main(Bun.argv.slice(2)));
}
