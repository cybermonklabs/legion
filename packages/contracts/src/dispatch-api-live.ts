import type { AgentStreamResponder } from "./agent-stream";
import type {
  AgentStateRow,
  CredentialPendingRow,
  DeliveryMeasuresResponse,
  DeliveryPipelineResponse,
  DeliveryTimelineWithMeasures,
  InboxRow,
  LegionBoardResponse,
  LegionIssueResponse,
  TmuxPlace,
} from "./dispatch-api.generated";
import type { DispatchEvent } from "./dispatch-api-events";

/**
 * The live socket (`/ws/live`): the views a page subscribes to, the resume each kind takes, and
 * every frame Dispatch sends back.
 */

/** A window by preset, whose end stays at the present, or by the exact `from`/`to` of a custom range. */
export type DeliveryLiveWindow =
  | { readonly preset: 7 | 14 | 28 | 84 }
  | { readonly from: string; readonly to: string };

/** One view a page shows. `query` is the query string the page would send to the matching GET route
 *  without `from`/`to` (search and every facet), so the live answer and the GET answer are one. A
 *  legion view names the project whose board it shows and nothing else: the board has no window,
 *  and `project` is all `GET /api/v1/projects/{key}/legion/board` reads. Its snapshot and deltas
 *  carry a `LegionBoardResponse`. A legion_issue view names one issue and nothing else, which is
 *  all `GET /api/v1/issues/{key}/legion` reads, and its snapshot and deltas carry a
 *  `LegionIssueResponse`. It is never refused for a project that names no daemon: its body says
 *  `configured` false. Its one refusal is `NOT_FOUND`, for a key Dispatch holds no issue of. */
export type DeliveryLiveView =
  | { readonly kind: "timeline"; readonly window: DeliveryLiveWindow; readonly query: string }
  | { readonly kind: "measures"; readonly window: DeliveryLiveWindow; readonly query: string }
  | { readonly kind: "pipeline"; readonly at?: string }
  | { readonly kind: "legion"; readonly project: string }
  | { readonly kind: "legion_issue"; readonly issue: string };
/** The state rows of the sessions a page draws or of every session, as
 *  `GET /api/v1/agents/states` answers them to the socket's reader; the agents reads need no person
 *  scope, and neither does this view. A scoped view names the states read's query (`id` and `role`,
 *  each repeated, 1 to 100 values in all), and a view of every session `all`; a view that names
 *  both or neither, or any other member, is refused `INVALID_FRAME`, and a query the states read
 *  refuses is refused as it refuses it, with its code and message (`INVALID_QUERY`,
 *  `INVALID_LIMIT`, `INVALID_OFFSET` or `QUERY_KEY_UNKNOWN`, naming the parameter). Either may name
 *  `seen`, the seen maps of its rows. It is answered in a delivery view's frames, whose body is an
 *  `AgentsLiveBody`, and resumed with a `DeliveryLiveResume`; a page that moves a scoped view to a
 *  new set subscribes a new `sub` with a resume of what it holds, and gets one delta. */
export type AgentsLiveView =
  | { readonly kind: "agents"; readonly query: string; readonly seen?: boolean }
  | { readonly kind: "agents"; readonly all: true; readonly seen?: boolean };
/** The reader's own credential requests, as `GET /api/v1/credential-requests` answers them. The
 *  view names its kind and nothing else: the reader is the socket's. It is answered in a delivery
 *  view's frames, whose body is a `CredentialRequestsLiveBody`, and resumed with a
 *  `DeliveryLiveResume`. */
export interface CredentialRequestsLiveView {
  readonly kind: "credential_requests";
}
/** The Inbox, as `GET /api/v1/inbox` answers it to the socket's reader. The view names its kind and
 *  nothing else. It is answered in a delivery view's frames, whose body is an `InboxLiveBody`, and
 *  resumed with a `DeliveryLiveResume`. */
export interface InboxLiveView {
  readonly kind: "inbox";
}

/** An `agents` view's body: the state row of each session of its scope that the reader may see
 *  (`SessionClause`), ordered by `session_id` as the states read orders them, the page its query
 *  names for a scoped view, and the first 5,000 for a view of every session; `total`, the count of
 *  them all; `complete`, false when the access rule withheld a session of the view's scope, so a
 *  page reads a session the view does not list as unknown, never as not running; and `listener`,
 *  what the listener's last answer was: `answered`, or `refilling` or `unreachable`, when the rows
 *  are the last answer's that held one. The four maps, by session id, hold for a view that names
 *  `seen`, and for the sessions of its rows alone, what a full row of `GET /api/v1/agents` adds to
 *  a state row: `last_seen` (epoch ms, every session), `last_activity` (a session that wrote an
 *  event), `open_asks` (every session) and `tmux_place` (a session in a pane). A view without
 *  `seen` holds each map empty. */
export interface AgentsLiveBody {
  readonly agents: AgentStateRow[];
  readonly total: number;
  readonly complete: boolean;
  readonly listener: "answered" | "refilling" | "unreachable";
  readonly last_seen: Readonly<Record<string, number>>;
  readonly last_activity: Readonly<Record<string, string>>;
  readonly open_asks: Readonly<Record<string, number>>;
  readonly tmux_place: Readonly<Record<string, TmuxPlace>>;
}
/** A `credential_requests` view's body: the reader's own requests as
 *  `GET /api/v1/credential-requests` answers them, pending rows (a row with no `state` is one)
 *  before expired ones, each newest first, then by `record_id`; `total`, the count of every row,
 *  those past the view's bound included; and `broker`, what the broker answered: `answered`,
 *  `unavailable` when its last read failed and `pending` holds the rows of the read before, or
 *  `none` for a Dispatch with no broker, whose `pending` is null. */
export interface CredentialRequestsLiveBody {
  readonly pending: CredentialPendingRow[] | null;
  readonly total: number;
  readonly broker: "answered" | "unavailable" | "none";
}
/** An `inbox` view's body: the Inbox's first rows, as `GET /api/v1/inbox` answers them and in its
 *  order, up to the view's bound, and `total`, the count of every row, those past the bound
 *  included. */
export interface InboxLiveBody {
  readonly asks: InboxRow[];
  readonly total: number;
}

/** The body field each list is sent out of, by the list's name: the timeline's three lists, an
 *  `agents` view's `agents`, a `credential_requests` view's `pending` and an `inbox` view's
 *  `asks`. */
interface DeliveryLiveListFields {
  readonly prs: DeliveryTimelineWithMeasures["prs"];
  readonly runs: DeliveryTimelineWithMeasures["runs"];
  readonly session_groups: DeliveryTimelineWithMeasures["session_groups"];
  readonly agents: AgentsLiveBody["agents"];
  readonly pending: CredentialRequestsLiveBody["pending"];
  readonly asks: InboxLiveBody["asks"];
}
/** The lists sent item by item, each item by its id field: `agents` by `session_id`, `pending` by
 *  `record_id`, and every other list by `id`. */
export type DeliveryLiveList = keyof DeliveryLiveListFields;
/** The body field each map is sent out of, by the map's name: the timeline's four maps, a Legion
 *  board's `issues`, the stored facts of each issue it carries, and an `agents` view's four seen
 *  maps. */
interface DeliveryLiveMapFields {
  readonly issue_titles: DeliveryTimelineWithMeasures["issue_titles"];
  readonly session_titles: DeliveryTimelineWithMeasures["session_titles"];
  readonly session_pr_counts: DeliveryTimelineWithMeasures["session_pr_counts"];
  readonly components: DeliveryTimelineWithMeasures["components"];
  readonly issues: LegionBoardResponse["issues"];
  readonly last_seen: AgentsLiveBody["last_seen"];
  readonly last_activity: AgentsLiveBody["last_activity"];
  readonly open_asks: AgentsLiveBody["open_asks"];
  readonly tmux_place: AgentsLiveBody["tmux_place"];
}
/** The maps sent entry by entry, by key: the timeline's, a `legion` view's `issues`, and an
 *  `agents` view's `last_seen`, `last_activity`, `open_asks` and `tmux_place`, so a heartbeat sends
 *  one `last_seen` entry and no row. */
export type DeliveryLiveMap = keyof DeliveryLiveMapFields;
/** The timeline's two-level count maps, sent count by count: `{facet: {value: count}}`. */
export type DeliveryLiveCounts = "facet_counts" | "color_counts";

/** What a page holds, as revisions (16 hex digits each) in the frame's own sections. */
export interface DeliveryLiveRevs {
  readonly items: Readonly<Partial<Record<DeliveryLiveList, Readonly<Record<string, string>>>>>;
  readonly maps: Readonly<Partial<Record<DeliveryLiveMap, Readonly<Record<string, string>>>>>;
  readonly counts: Readonly<
    Partial<Record<DeliveryLiveCounts, Readonly<Record<string, Readonly<Record<string, string>>>>>>
  >;
  /** Every field sent whole, by its name. */
  readonly fields: Readonly<Record<string, string>>;
}
/** A delta's revision changes, in DeliveryLiveRevs' shape; null for a key that left. */
export interface DeliveryLiveRevChanges {
  readonly items?: Readonly<
    Partial<Record<DeliveryLiveList, Readonly<Record<string, string | null>>>>
  >;
  readonly maps?: Readonly<
    Partial<Record<DeliveryLiveMap, Readonly<Record<string, string | null>>>>
  >;
  readonly counts?: Readonly<
    Partial<
      Record<DeliveryLiveCounts, Readonly<Record<string, Readonly<Record<string, string | null>>>>>
    >
  >;
  readonly fields?: Readonly<Record<string, string>>;
}

/** A delivery or list view's resume: the page's last applied change and what it holds; Dispatch
 *  answers the delta. */
export interface DeliveryLiveResume {
  readonly seq: string;
  readonly revs: DeliveryLiveRevs;
}

/** The Dispatch event feed, event by event in id order. */
export interface EventsLiveView {
  readonly kind: "events";
}
/** One session's agent stream: whether it is responding, its replay, and each frame it publishes. */
export interface AgentLiveView {
  readonly kind: "agent";
  /** The session's id, a UUID. */
  readonly session_id: string;
}
export type LiveView =
  | DeliveryLiveView
  | AgentsLiveView
  | CredentialRequestsLiveView
  | InboxLiveView
  | EventsLiveView
  | AgentLiveView;

/** An events view's resume: the decimal id of the last event the page applied. */
export interface EventsLiveResume {
  readonly since: string;
}

interface LiveSubscribeTo<V extends LiveView, R> {
  readonly type: "subscribe";
  /** The page's own id for this subscription, echoed on every frame for it. */
  readonly sub: string;
  readonly view: V;
  /** A reconnecting page's resume point, of its view's kind. */
  readonly resume?: R;
}
/** Starts the subscription `sub` names. Its resume is its view's kind's: a `DeliveryLiveResume`
 *  for a delivery or list view, an `EventsLiveResume` for the events view, and none for an agent
 *  view, which starts from the session's replay. A delivery or events view's resume of another
 *  shape, or one carrying a member its resume does not declare, is refused with an `INVALID_FRAME`
 *  error frame. A list view's resume is never refused: a member it does not declare is ignored,
 *  and one Dispatch cannot use (a `seq` that is no decimal of at least 1, or revisions that are not
 *  each 16 lowercase hex digits) is answered with a snapshot of that view. The type admits only
 *  each kind's own resume. */
export type LiveSubscribe =
  | LiveSubscribeTo<DeliveryLiveView, DeliveryLiveResume>
  | LiveSubscribeTo<AgentsLiveView | CredentialRequestsLiveView | InboxLiveView, DeliveryLiveResume>
  | LiveSubscribeTo<EventsLiveView, EventsLiveResume>
  | LiveSubscribeTo<AgentLiveView, never>;
export interface LiveUnsubscribe {
  readonly type: "unsubscribe";
  readonly sub: string;
}
export type LiveClientFrame = LiveSubscribe | LiveUnsubscribe;

/** The body a delivery-hub snapshot or delta carries, by the view's kind: the matching GET
 *  route's body, byte for byte; or a list view's body. */
export type DeliveryLiveBody =
  | DeliveryTimelineWithMeasures
  | DeliveryMeasuresResponse
  | DeliveryPipelineResponse
  | LegionBoardResponse
  | LegionIssueResponse
  | AgentsLiveBody
  | CredentialRequestsLiveBody
  | InboxLiveBody;

export interface DeliveryLiveSnapshot {
  readonly type: "snapshot";
  readonly sub: string;
  /** The change log position this answer reflects, a decimal string, since it is a bigint; for a
   *  list view, the count of its subscription's frames, 1 at a snapshot. */
  readonly seq: string;
  /** When the newest change it reflects was recorded; null when the log is empty, and for a list
   *  view, which reads no change log. */
  readonly changed_at: string | null;
  /** Exactly the matching GET route's body for the resolved window. */
  readonly body: DeliveryLiveBody;
  readonly revs: DeliveryLiveRevs;
}
/** One list's changes: its items that are new or changed, whole, and the ids of those that left. */
export interface DeliveryLiveItemChanges<L extends DeliveryLiveList> {
  readonly upsert: NonNullable<DeliveryLiveListFields[L]>;
  readonly remove: readonly string[];
}
export interface DeliveryLiveDelta {
  readonly type: "delta";
  readonly sub: string;
  readonly seq: string;
  readonly changed_at: string | null;
  /** Fields replaced whole. `window` is here whenever it moved, and never alone. */
  readonly set: Readonly<Record<string, unknown>>;
  readonly items: { readonly [L in DeliveryLiveList]?: DeliveryLiveItemChanges<L> };
  /** A key's new value, or null when it left. */
  readonly maps: {
    readonly [M in DeliveryLiveMap]?: Readonly<
      Record<string, NonNullable<DeliveryLiveMapFields[M]>[string] | null>
    >;
  };
  /** A count's new value, or null when it left. */
  readonly counts: Readonly<
    Partial<
      Record<DeliveryLiveCounts, Readonly<Record<string, Readonly<Record<string, number | null>>>>>
    >
  >;
  readonly revs: DeliveryLiveRevChanges;
}
/** Sent to every subscriber when the freshness row's verdict changes, and to a subscription right
 *  after its first answer, so a page that was not subscribed at a change still learns it; never
 *  otherwise. */
export interface DeliveryLiveFreshness {
  readonly type: "freshness";
  readonly freshness: DeliveryTimelineWithMeasures["freshness"];
  /** The sources past their threshold: "prs", "runs", "ci", "events". */
  readonly stale: readonly string[];
}
/** Sent once at the start of every events subscription, before any `event`: the id it starts
 *  after, which is the page's `since` clamped to the feed's head, or the head when the page sent
 *  none. A page holding no cursor adopts it, so a page that has applied no event still resumes
 *  without a gap. */
export interface LiveEventsStart {
  readonly type: "events_start";
  readonly sub: string;
  /** A decimal event id. */
  readonly since: string;
  /** True when the page resumed from an id at or below the feed's head: the subscription replays
   *  every event after it before it goes live, so the page missed nothing and owes no refresh for
   *  the gap. False with no resume, and for a resume above the head (an id of a log since
   *  replaced), which start at the head and replay nothing the page missed. */
  readonly replay_complete: boolean;
}
export interface LiveEventFrame {
  readonly type: "event";
  readonly sub: string;
  /** The event's decimal id, which an `EventsLiveResume` names as `since`. */
  readonly id: string;
  readonly event: DispatchEvent;
}
interface LiveAgentEvent<E extends string, D> {
  readonly type: "agent";
  readonly sub: string;
  readonly event: E;
  readonly data: D;
}
/** One message of a session's agent stream; `event` names what `data` is. The responder verdict
 *  is Dispatch's own. Replay and live output data come from the session. Dispatch adds timing
 *  only to stamped live output; the page checks the `unknown` data as `AgentStreamReplay` or
 *  `AgentStreamFrame` before rendering it. */
export type LiveAgentFrame =
  | LiveAgentEvent<"responder", AgentStreamResponder>
  | LiveAgentEvent<"replay", unknown>
  | LiveAgentEvent<"frame", unknown>;
/** Dispatch ended this subscription. `behind` means it fell behind or lost session frames.
 *  An agent view loses frames when Dispatch's NATS connection drops while the view is open,
 *  or its session stops answering while the view holds frames for replay.
 *  `dropped` means the relay dropped the viewer, a connection to the page was lost, a relay call
 *  failed, or `moveViewers` could not re-read a list viewer after an access or mark-feed change.
 *  The page subscribes again at once. An agent view rebuilds from the session's replay or
 *  reports that no responder is available. */
export interface LiveEnded {
  readonly type: "ended";
  readonly sub: string;
  readonly reason: "behind" | "dropped";
}
/** A refusal: of the subscription `sub` names, or, without `sub`, of a frame Dispatch could not
 *  read. */
export interface LiveError {
  readonly type: "error";
  readonly sub?: string;
  readonly code: string;
  readonly message: string;
}
/** Sent beside the socket's control ping, which the browser does not expose to the page. */
export interface LiveHeartbeat {
  readonly type: "heartbeat";
  /** The latest measured round trip in milliseconds; absent before a measurement. */
  readonly round_trip_ms?: number;
}
export type LiveServerFrame =
  | DeliveryLiveSnapshot
  | DeliveryLiveDelta
  | DeliveryLiveFreshness
  | LiveEventsStart
  | LiveEventFrame
  | LiveAgentFrame
  | LiveEnded
  | LiveError
  | LiveHeartbeat;
