import type { AgentsLiveBody } from "@legion/contracts";
import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import {
  hashKey,
  notifyManager,
  type Query,
  type QueryCache,
  type QueryCacheNotifyEvent,
  type QueryClient,
  type QueryKey,
  type QueryState,
  type QueryStatus,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useSyncExternalStore,
} from "react";
import { useLocation } from "react-router-dom";

import { AGENT_LIST_REFILLING, ApiError, api, isAgentListRefilling } from "../../api/client";
import {
  followNothing,
  type LiveList,
  listViewQuery,
  projectedReadQuery,
  useLiveAnswered,
  useLiveHoldAnswered,
} from "../../api/live-list-projection";
import type { Agent, AgentStateRow } from "../../api/types";
import { ORDERS } from "../delivery/lib/applyDelta";
import { partyOfAddress, sessionOfAddress } from "./party-mention";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { roleHolders } from "./role-holders";

/**
 * The agent registry as every surface reads it: the sessions the Envoy listener lists, as of
 * Dispatch's copy of its list, from the `agents` views of the page's live socket.
 * Nothing here reads on a timer: Dispatch sends each view what changed.
 *
 * Each states reader names the sessions and the roles it draws (`useAgentRegistry`,
 * `useAgentStates`, the names `useAgentText` resolves), and the page's set keeps every one of them
 * in the order it was first named while the page stays at its route, and starts again at a route
 * change (`RegistryPage`). A draft's names are held only while the draft names them
 * (`DraftNaming`, `keep: false`), so a party typed a letter at a time leaves nothing of its
 * prefixes in the set. The set is cut into chunks of at most `KNOWN_SESSIONS_MAX` values, the
 * first chunk filled first, so a new name changes only the last chunk, and a list that mounts and
 * unmounts rows as it scrolls changes none. Each chunk is one scoped view, whose query is the
 * chunk's states read (`GET /api/v1/agents/states`), projected into that chunk's read
 * (`["agent-states", <values>]`). When a chunk's values change, the view of its next set takes the
 * last one's over with a resume of the rows it holds, so Dispatch answers one delta: the rows that
 * came or changed, and the ids of the rows that left (`LiveSocket.subscribeList`'s `slot`). The
 * shell holds every chunk's view while a states reader is mounted (`AgentRegistryViews`); a reader
 * mounted where nothing holds them takes its chunks' first answers alone. A chunk's view let go
 * with nothing holding it - a route change whose readers mount after the last ones went - leaves
 * its place its cursor, and the view at that place resumes from it, again with one delta.
 *
 * A reader of every session - the Agents page, the machines' pages, the pickers, the compose
 * dialogs, the broadcast page, and a composer from its draft's first party it delivers to until
 * the draft names none (`MentionComposer.tsx`) - holds the view of every session while it reads
 * it: with `seen` where it draws a seen time, an activity time, a count of open asks or a tmux
 * place, whose maps are joined into the full rows of `GET /api/v1/agents` (`useAgentRows`), and
 * else without it, as the state rows alone (`useAgentStateRows`). An agent's conversation page
 * holds a scoped view of its session with `seen` (`useAgentSeen`).
 * While a full-list view is held, the chunks' views are let go, and each resumes with the cursor it
 * left when the full-list view closes, so Dispatch answers one delta of what changed. Once that
 * view has answered since it was held, names read its answer (`useHeldFullList`); until then the
 * rows its last hold left in its read are no answer of this one, and names read what the chunks'
 * views last said.
 *
 * A view whose access rule withheld a session of its scope says so (`complete` false), and a
 * session it does not list then reads `unknown`, never not running. So does a session the view of
 * every session does not list once that view is cut at its bound (its `total` past its rows): the
 * session may be past the cut. That word belongs to the answer (`AgentsRead`), and one rule judges
 * from it whether a session or role it does not list is absent (`absentFrom`). A view whose
 * listener did not answer keeps its rows and says why (`listener`), and its read fails as the route
 * fails then: 503 `ENVOY_REFILLING`, or the listener unavailable. A process of an older build
 * refuses the views, and each then reads its route once for each run of refusals - the states read
 * for a chunk and for a session's page, the full list for every session
 * (`api/live-list-projection.ts`).
 */

/** A session's running state, from the registry only. `running`: listed by the latest answer
 *  naming it, with the listener calling it live. `unresponsive`: listed, but past the listener's
 *  live window and inside its gone horizon - it has missed heartbeats, it has not ended, and it
 *  keeps its roles and claims. `not-running`: the latest answer naming it
 *  came from a view that withheld no session (`complete`) and does not list it. `unknown`: no
 *  answer naming it yet, the latest one failed, or the view that names it withheld a session and
 *  does not list it, which may be that one. A row from a server that names no state is `running`,
 *  which is what membership alone ever meant. */
export type AgentState = "running" | "unresponsive" | "not-running" | "unknown";

/**
 * A session as any roster read lists it, by the fields a states reader may draw: the state row
 * (`AgentStateRow`) and the full row (`Agent`) both fit, and a field only the full row carries
 * (`open_asks`, `last_activity`, `tmux_place`) is not here, so the type check refuses a states
 * reader that draws one. `last_seen` is null for a live session's state row.
 */
export type AgentRow = Pick<
  AgentStateRow,
  "capabilities" | "dir" | "host" | "machine_id" | "roles" | "session_id" | "title"
> & {
  readonly last_seen: number | null;
  readonly state: string;
};

/** A full row of `GET /api/v1/agents` as a `seen` view builds it: the state row with the four
 *  maps' entries joined in - the listener's last heartbeat whatever the state, the session's last
 *  event, its open asks, and its tmux place where it is in a pane. */
export type SeenAgentRow = AgentStateRow &
  Pick<Agent, "last_activity" | "open_asks" | "tmux_place"> & { readonly last_seen: number };

/** A roster read's answer: the rows of its view's latest body, and whether they are every session
 *  of the view's scope (`complete`) - the access rule withheld none, and the view sent every row
 *  its `total` counts (`readOf`). */
export interface AgentsRead<Row> {
  readonly rows: readonly Row[];
  readonly complete: boolean;
}

/** What a states reader draws: sessions by id, roles by token. A missing or empty one names
 *  nothing. */
export interface RegistryNames {
  readonly sessions?: readonly (string | null | undefined)[];
  readonly roles?: readonly (string | null | undefined)[];
}

/** The names delivery addresses draw: the session a `session:` address names and the role a
 *  `role:` address names (`partyOfAddress`); an address of no party draws none. */
export function addressNames(addresses: Iterable<string | null | undefined>): RegistryNames {
  const sessions: string[] = [];
  const roles: string[] = [];
  for (const address of addresses) {
    const party = address == null ? undefined : partyOfAddress(address);
    if (party?.kind === "agent-session") sessions.push(party.session);
    else if (party?.kind === "role") roles.push(party.role);
  }
  return { roles, sessions };
}

const SESSION = "session:";
const ROLE = "role:";

/** The sessions and the roles a chunk's values name, each value a party's address
 *  (`session:<id>`, `role:<token>`): `namesValues` read back. */
export function chunkNames(values: readonly string[]): {
  readonly roles: string[];
  readonly sessions: string[];
} {
  const sessions: string[] = [];
  const roles: string[] = [];
  for (const value of values) {
    const session = sessionOfAddress(value);
    if (session !== undefined) sessions.push(session);
    else roles.push(value.slice(ROLE.length));
  }
  return { roles, sessions };
}

/** The read a view's body lands as: its rows, or the listener's silence it says, which the read
 *  fails with as the route answers it (503 `ENVOY_REFILLING`, or the listener unavailable), keeping
 *  the rows of the answer before. The answer is whole where the access rule withheld no session
 *  (`complete`) and the view sent every row its `total` counts: a view of every session past its
 *  5,000-row bound holds only the first rows, and a session past the cut is unknown too. */
function readOf<Row>(body: AgentsLiveBody, rows: readonly Row[]): AgentsRead<Row> {
  if (body.listener === "refilling") {
    throw new ApiError(503, { code: "ENVOY_REFILLING", error: AGENT_LIST_REFILLING });
  }
  if (body.listener === "unreachable") {
    throw new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "Envoy listener unreachable" });
  }
  return { complete: body.complete && body.total <= body.agents.length, rows };
}

/** The route's answer after a refusal, which says nothing of who is absent (`complete` false):
 *  its rows stand in for the refused view's, but they are not current, so a session they do not
 *  list reads `unknown`, not `not-running`, until a frame of the view says it is absent. */
function routeAnswer<Row>(rows: readonly Row[]): AgentsRead<Row> {
  return { complete: false, rows };
}

/** The full rows of `GET /api/v1/agents` a `seen` view's `rows` and maps make, in that route's
 *  order: the newest heartbeat first, then by session id. A session the view sends no tmux place
 *  for is in no pane, and its row carries none, as the route leaves the field out. */
function seenRows(body: AgentsLiveBody, rows: readonly AgentStateRow[]): SeenAgentRow[] {
  return rows
    .map((row): SeenAgentRow => {
      const place = body.tmux_place[row.session_id];
      return {
        capabilities: row.capabilities,
        dir: row.dir,
        host: row.host,
        last_activity: body.last_activity[row.session_id] ?? null,
        last_seen: body.last_seen[row.session_id] ?? row.last_seen ?? 0,
        machine_id: row.machine_id,
        open_asks: body.open_asks[row.session_id] ?? 0,
        roles: row.roles,
        session_id: row.session_id,
        state: row.state,
        title: row.title,
        ...(place === undefined ? {} : { tmux_place: place }),
      };
    })
    .sort((left, right) => right.last_seen - left.last_seen || ORDERS.agents(left, right));
}

/** A row of `GET /api/v1/agents` as a `seen` view sends it, for the route's answer after a
 *  refusal: its state the listener's word, `live` for any that is not `unresponsive`. */
function seenRowOf(agent: Agent): SeenAgentRow {
  return { ...agent, state: agent.state === "unresponsive" ? "unresponsive" : "live" };
}

/** A row of `GET /api/v1/agents` as a view without `seen` sends it, for the route's answer after
 *  a refusal: the state row, with a seen time for an unresponsive session alone. */
function stateRowOf(agent: Agent): AgentStateRow {
  const unresponsive = agent.state === "unresponsive";
  return {
    capabilities: agent.capabilities,
    dir: agent.dir,
    host: agent.host,
    last_seen: unresponsive ? agent.last_seen : null,
    machine_id: agent.machine_id,
    roles: agent.roles,
    session_id: agent.session_id,
    state: unresponsive ? "unresponsive" : "live",
    title: agent.title,
  };
}

/** One chunk of the page's set as a scoped view, its values each a party's address: the states of
 *  the sessions and of the holders of the roles they name (`chunkNames`), as the states read
 *  answers them, projected into the chunk's read. `slot` is the chunk's place among the page's
 *  chunks, which the view of the place's next set takes over. */
function chunkList(
  values: readonly string[],
  slot?: string
): LiveList<"agents", AgentsRead<AgentStateRow>> {
  const { roles, sessions } = chunkNames(values);
  const query = new URLSearchParams([
    ...sessions.map((session) => ["id", session]),
    ...roles.map((role) => ["role", role]),
  ]).toString();
  return {
    view: { kind: "agents", query },
    list: "agents",
    bodyQuery: { queryKey: ["live", "agents", values] },
    readQuery: { queryKey: ["agent-states", values] },
    toRead: readOf,
    rowsOf: (read) => read.rows,
    fallback: async () => routeAnswer(await api.listAgentStates(sessions, roles)),
    ...(slot === undefined ? {} : { slot }),
  };
}

/** The read of one chunk of the page's set (`chunkList`): the states of the sessions and roles its
 *  values name. */
export const agentStatesQuery = (values: readonly string[]) =>
  projectedReadQuery(chunkList(values));

/** The view of every session with `seen`, joined into the full rows of `GET /api/v1/agents`, which
 *  it reads after a refusal. */
const seenAgentsList: LiveList<"agents", AgentsRead<SeenAgentRow>> = {
  view: { kind: "agents", all: true, seen: true },
  list: "agents",
  bodyQuery: { queryKey: ["live", "agents", "all", "seen"] },
  readQuery: { queryKey: ["agents"] },
  toRead: (body, rows) => readOf(body, seenRows(body, rows)),
  rowsOf: (read) => read.rows,
  fallback: async () => routeAnswer((await api.listAgents()).map(seenRowOf)),
};

/** The view of every session without `seen`: the state rows alone, read from `GET /api/v1/agents`
 *  after a refusal. The route orders its rows by seen time, so they are sorted into the view's
 *  order, by session id. */
const stateRowsList: LiveList<"agents", AgentsRead<AgentStateRow>> = {
  view: { kind: "agents", all: true },
  list: "agents",
  bodyQuery: { queryKey: ["live", "agents", "all"] },
  readQuery: { queryKey: ["agent-states", "all"] },
  toRead: readOf,
  rowsOf: (read) => read.rows,
  fallback: async () => routeAnswer((await api.listAgents()).map(stateRowOf).sort(ORDERS.agents)),
};

/** One session's scoped view with `seen`, for its conversation page: its full row, or after a
 *  refusal its state row from the states read. */
function seenSessionList(sessionId: string): LiveList<"agents", AgentsRead<AgentStateRow>> {
  return {
    view: { kind: "agents", query: new URLSearchParams({ id: sessionId }).toString(), seen: true },
    list: "agents",
    bodyQuery: { queryKey: ["live", "agents", "seen", sessionId] },
    readQuery: { queryKey: ["agent-states", "seen", sessionId] },
    toRead: (body, rows) => readOf(body, seenRows(body, rows)),
    rowsOf: (read) => read.rows,
    fallback: async () => routeAnswer(await api.listAgentStates([sessionId], [])),
  };
}

/** The values a chunk's read names, or undefined for a query that is no chunk's. */
function chunkValues(queryKey: readonly unknown[]): readonly string[] | undefined {
  const [kind, values] = queryKey;
  return kind === "agent-states" && Array.isArray(values) ? (values as string[]) : undefined;
}

/** Whether `queryKey` is a roster read of every session or of one session's page: the reads
 *  whose failures the registry keeps by query (`failures`). */
function isListRead(queryKey: readonly unknown[]): boolean {
  const [kind, scope] = queryKey;
  return (
    (kind === "agents" && queryKey.length === 1) ||
    (kind === "agent-states" && typeof scope === "string")
  );
}

/** The values `names` puts in the page's set, each once, sessions first. A name the states read
 *  would refuse - empty, or longer than a reference's target may be, as `GET /api/v1/agents/known`
 *  refuses too - would refuse its chunk's view, so it is never sent and its state stays unknown. */
export function namesValues(names: RegistryNames): readonly string[] {
  const values = new Set<string>();
  const add = (prefix: string, name: string | null | undefined) => {
    if (name && referenceTargetFits(name)) values.add(prefix + name);
  };
  for (const session of names.sessions ?? []) add(SESSION, session);
  for (const role of names.roles ?? []) add(ROLE, role);
  return [...values];
}

type Titled = Pick<AgentRow, "session_id" | "title">;

interface RegistryLookup<Row> {
  readonly byId: ReadonlyMap<string, Row>;
  readonly titles: ReadonlyMap<string, string>;
}

/** No rows: one array for every reader with none, so a memo that holds it stays. */
export const EMPTY_AGENTS: readonly never[] = [];
const lookups = new WeakMap<readonly Titled[], RegistryLookup<Titled>>();

/** The lookup for one answer of any roster read, built once and shared by every reader of it. */
function registryLookup<Row extends Titled>(agents: readonly Row[]): RegistryLookup<Row> {
  let lookup = lookups.get(agents);
  if (lookup === undefined) {
    lookup = {
      byId: new Map(agents.map((agent) => [agent.session_id, agent])),
      titles: new Map(agents.map((agent) => [agent.session_id, agent.title])),
    };
    lookups.set(agents, lookup);
  }
  // The map was built from `agents` itself, so each value is one of its rows.
  return lookup as RegistryLookup<Row>;
}

/** The row the answer `agents` lists under `sessionId`, through the lookup every reader of that
 *  answer shares. */
export function registeredAgent<Row extends Titled>(
  agents: readonly Row[] | undefined,
  sessionId: string
): Row | undefined {
  return agents === undefined ? undefined : registryLookup(agents).byId.get(sessionId);
}

/** The title the answer `agents` gives `sessionId`, trimmed: undefined for a session it does not
 *  list or lists with a blank title, which names nobody. */
export function registeredTitle(
  agents: readonly Titled[] | undefined,
  sessionId: string
): string | undefined {
  const title = registeredAgent(agents, sessionId)?.title.trim();
  return title === undefined || title === "" ? undefined : title;
}

/** What the shell's holder of the chunks' views reads: the page's chunks, and whether a states
 *  reader is mounted. */
interface ViewState {
  readonly chunks: readonly (readonly string[])[];
  readonly states: boolean;
}

function sameValues(left: readonly string[], right: readonly string[]): boolean {
  return left.length === right.length && left.every((value, index) => value === right[index]);
}

/** A store a `useSyncExternalStore` reader subscribes to, which tells each listener of a change
 *  (`notify`). */
class Subscribed {
  readonly #listeners = new Set<() => void>();

  readonly subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => {
      this.#listeners.delete(listener);
    };
  };

  protected notify(): void {
    for (const listener of this.#listeners) listener();
  }
}

/** No values and no chunks: what a reader that holds its reads names in the page's set, and the
 *  chunks it reads. */
const NO_VALUES: readonly string[] = [];
const NO_CHUNKS: readonly (readonly string[])[] = [];

/** Whether any full-list reader holds a view, which names read once it has answered
 *  (`useHeldFullList`), a newly seeded draft's among them before its naming debounce settles. */
class ReaderCount extends Subscribed {
  #count = 0;
  readonly any = (): boolean => this.#count > 0;

  adjust(by: number): void {
    const was = this.any();
    this.#count += by;
    if (was !== this.any()) this.notify();
  }
}

/** Takes one off `value`'s count, and the value out of `counts` at none. */
function countDown(counts: Map<string, number>, value: string): void {
  const count = (counts.get(value) ?? 1) - 1;
  if (count > 0) counts.set(value, count);
  else counts.delete(value);
}

/**
 * The page's set of names and its readers, one per query client. Every value a mounted reader
 * names is held while it is mounted. A value named to be kept stays once its last reader lets it
 * go, until the route changes, so a reader that unmounts takes nothing out of a chunk's view; a
 * value only drafts name (`keep: false`) leaves the set with its last naming, so a party typed a
 * letter at a time leaves no prefix behind. The set holds its values in the order they were first
 * named. `restart` (a route change) keeps only what a mounted reader holds, in the same order.
 *
 * A change to the set is cut into chunks at the next read of them (`chunksOf`, `viewState`), and
 * the listeners are told of it once, in a microtask, however many names one commit's readers add.
 * Each chunk is one scoped view (`listOf`), at the place it holds among the chunks.
 */
class RegistryPage extends Subscribed {
  readonly fullSeen = new ReaderCount();
  readonly fullStates = new ReaderCount();
  /** How many mounted namings hold each value, and how many of those keep it. */
  readonly #held = new Map<string, number>();
  readonly #keeping = new Map<string, number>();
  /** The values named to be kept since the route started, which stay past their last release. */
  #kept = new Set<string>();
  /** The set, in the order its values were first named, and each value's place in it. */
  #values: string[] = [];
  #at = new Map<string, number>();
  #chunks: readonly (readonly string[])[] = [];
  /** Each chunk's view, by the chunk, at the place the chunk was cut at. */
  #lists = new WeakMap<readonly string[], LiveList<"agents", AgentsRead<AgentStateRow>>>();
  /** The set changed since `#chunks` was cut from it. */
  #stale = false;
  /** The listeners are to be told of a change to the set, in a microtask queued for it. */
  #telling = false;
  /** The chunks holding a reader's values, by the places of those chunks, so a reader reads the
   *  same array until the set's chunks change (`#cut` starts the views again). */
  #views = new Map<string, readonly (readonly string[])[]>();
  #statesReaders = 0;
  #viewState: ViewState = { chunks: [], states: false };

  readonly viewState = (): ViewState => {
    this.#cut();
    return this.#viewState;
  };

  /** Holds `values` until the answer is called, adding each one the set does not hold yet;
   *  `keep`, each stays in the set after that until the route changes. */
  name(values: readonly string[], keep: boolean): () => void {
    let grew = false;
    for (const value of values) {
      this.#held.set(value, (this.#held.get(value) ?? 0) + 1);
      if (keep) {
        this.#keeping.set(value, (this.#keeping.get(value) ?? 0) + 1);
        this.#kept.add(value);
      }
      if (!this.#at.has(value)) {
        this.#at.set(value, this.#values.length);
        this.#values.push(value);
        grew = true;
      }
    }
    if (grew) this.#changed();
    let released = false;
    return () => {
      if (released) return;
      released = true;
      for (const value of values) {
        countDown(this.#held, value);
        if (keep) countDown(this.#keeping, value);
      }
      this.#hold((value) => this.#held.has(value) || this.#kept.has(value));
    };
  }

  /** A route change: the set starts again from what the mounted readers hold, and keeps past
   *  their release only what a mounted reader names to be kept. */
  restart(): void {
    this.#kept = new Set(this.#keeping.keys());
    this.#hold((value) => this.#held.has(value));
  }

  /** Counts a states reader until the answer is called. */
  count(): () => void {
    this.#adjust(1);
    let uncounted = false;
    return () => {
      if (uncounted) return;
      uncounted = true;
      this.#adjust(-1);
    };
  }

  /** Whether the set holds `value` now. */
  holds(value: string): boolean {
    return this.#at.has(value);
  }

  /** The chunks holding any of `values`, in the set's order: the same array while they stay. */
  chunksOf(values: readonly string[]): readonly (readonly string[])[] {
    this.#cut();
    const indices = new Set<number>();
    for (const value of values) {
      const at = this.#at.get(value);
      if (at !== undefined) indices.add(Math.floor(at / KNOWN_SESSIONS_MAX));
    }
    const ordered = [...indices].sort((left, right) => left - right);
    const view = ordered.join(",");
    let chunks = this.#views.get(view);
    if (chunks === undefined) {
      chunks = ordered.map((index) => this.#chunks[index] ?? []);
      this.#views.set(view, chunks);
    }
    return chunks;
  }

  /** The scoped view of `chunk`, one of the chunks the set was cut into: its slot is the chunk's
   *  place, which the view of that place's next set takes over. */
  listOf(chunk: readonly string[]): LiveList<"agents", AgentsRead<AgentStateRow>> {
    let list = this.#lists.get(chunk);
    if (list === undefined) {
      list = chunkList(chunk);
      this.#lists.set(chunk, list);
    }
    return list;
  }

  /** Keeps in the set only the values `stays` holds, in their order. */
  #hold(stays: (value: string) => boolean): void {
    const values = this.#values.filter(stays);
    if (values.length === this.#values.length) return;
    this.#values = values;
    this.#at = new Map(values.map((value, index) => [value, index]));
    this.#changed();
  }

  #adjust(by: number): void {
    this.#statesReaders += by;
    const states = this.#statesReaders > 0;
    if (states === this.#viewState.states) return;
    this.#viewState = { chunks: this.#viewState.chunks, states };
    this.notify();
  }

  #changed(): void {
    this.#stale = true;
    if (this.#telling) return;
    this.#telling = true;
    queueMicrotask(() => {
      this.#telling = false;
      this.notify();
    });
  }

  /** Cuts the set into its chunks again where it changed, keeping each chunk whose values stay;
   *  each new chunk's view takes its place's slot. */
  #cut(): void {
    if (!this.#stale) return;
    this.#stale = false;
    const chunks: (readonly string[])[] = [];
    for (let at = 0; at < this.#values.length; at += KNOWN_SESSIONS_MAX) {
      const next = this.#values.slice(at, at + KNOWN_SESSIONS_MAX);
      const previous = this.#chunks[chunks.length];
      if (previous !== undefined && sameValues(previous, next)) {
        chunks.push(previous);
      } else {
        this.#lists.set(next, chunkList(next, `agents ${chunks.length}`));
        chunks.push(next);
      }
    }
    const kept = chunks.length === this.#chunks.length;
    if (kept && chunks.every((chunk, index) => chunk === this.#chunks[index])) return;
    this.#chunks = chunks;
    this.#views = new Map();
    this.#viewState = { ...this.#viewState, chunks };
  }
}

/** What the views last settled for one value. */
interface StatesEntry {
  /** The rows of the latest answer naming the value that held any - a success, or a failed answer
   *  holding rows, as a refusal's holds the route's - kept through a later failure that holds
   *  none, so a session's title goes on naming it; undefined before the first. */
  readonly answer: AgentsRead<AgentStateRow> | undefined;
  /** The latest answer naming the value succeeded. */
  readonly current: boolean;
  /** Why the latest answer naming the value failed, kept until one naming it succeeds, whatever
   *  time passes: a view that mounts or draws again in that window names the same reason as the
   *  views around it. */
  readonly failure: Error | undefined;
}

/** The row `rows` lists for one value of the set: the session a `session:` value names, or the
 *  holder of the role a `role:` value names (`roleHolders`). */
function valueRow<Row extends AgentRow>(
  rows: readonly Row[] | undefined,
  value: string
): Row | undefined {
  if (rows === undefined) return undefined;
  const session = sessionOfAddress(value);
  return session === undefined
    ? roleHolders(rows).get(value.slice(ROLE.length))
    : registeredAgent(rows, session);
}

/** Whether `answer` says the party a value names is absent - no session it lists is that session,
 *  or holds that role - which only a complete answer says (`AgentsRead`): one whose view withheld a
 *  session, or holds fewer rows than it counts, may have left that party out. No answer says
 *  nothing. Every reader that judges an unlisted session or an unheld role reads it here. */
function absentFrom(answer: AgentsRead<AgentRow> | undefined, value: string): boolean {
  return answer?.complete === true && valueRow(answer.rows, value) === undefined;
}

/** The running state `answer` gives the session: its row's (`rowState`), `not-running` where the
 *  answer says it is absent (`absentFrom`), and else `unknown`. */
function stateIn(answer: AgentsRead<AgentRow> | undefined, sessionId: string): AgentState {
  const row = registeredAgent(answer?.rows, sessionId);
  if (row !== undefined) return rowState(row);
  return absentFrom(answer, SESSION + sessionId) ? "not-running" : "unknown";
}

/** Whether two state rows say the same of their session, field by field: a list that is null
 *  draws as an empty one. */
function sameStateRow(left: AgentStateRow | undefined, right: AgentStateRow | undefined): boolean {
  if (left === undefined || right === undefined) return left === right;
  return (
    left.session_id === right.session_id &&
    left.title === right.title &&
    left.dir === right.dir &&
    left.machine_id === right.machine_id &&
    left.host === right.host &&
    left.state === right.state &&
    left.last_seen === right.last_seen &&
    sameValues(left.roles ?? [], right.roles ?? []) &&
    sameValues(left.capabilities ?? [], right.capabilities ?? [])
  );
}

/** What the views settled for each value, as one immutable snapshot per change. */
class StatesSnapshot {
  #titles: ReadonlyMap<string, string> | undefined;

  constructor(readonly entries: ReadonlyMap<string, StatesEntry>) {}

  entry(value: string): StatesEntry | undefined {
    return this.entries.get(value);
  }

  /** The session `sessionId`'s entry. */
  session(sessionId: string): StatesEntry | undefined {
    return this.entries.get(SESSION + sessionId);
  }

  /** Every session named by id with its title, as the answer naming it last listed it. */
  titles(): ReadonlyMap<string, string> {
    if (this.#titles === undefined) {
      const titles = new Map<string, string>();
      for (const [value, entry] of this.entries) {
        const sessionId = sessionOfAddress(value);
        if (sessionId === undefined) continue;
        const row = registeredAgent(entry.answer?.rows, sessionId);
        if (row !== undefined) titles.set(sessionId, row.title);
      }
      this.#titles = titles;
    }
    return this.#titles;
  }
}

/**
 * The chunks' memory, one per query client: what each answer of a chunk's read settled - a frame
 * of its view landing, or its route's answer after a refusal - for every value it named, kept by
 * value rather than by query, so a value whose chunk changes - a new name in its chunk, a route
 * change - keeps what the last answer naming it said until the next one lands. A failure is kept
 * for each value it named until an answer naming it succeeds. A value's entry goes once the cache
 * holds no read naming it and the page's set no longer holds it (`forget`).
 */
class StatesLedger extends Subscribed {
  #snapshot = new StatesSnapshot(new Map());

  readonly snapshot = (): StatesSnapshot => this.#snapshot;

  /** An answer naming `values`. A value whose entry is current, with no failure, keeps that entry
   *  while the answer's row of it is the same field by field and the view's word on what it
   *  withheld stands: every reader of an entry reads only the value's own row (`valueRow`), so it
   *  has nothing new to draw. */
  answered(values: readonly string[], answer: AgentsRead<AgentStateRow>): void {
    this.#settle(values, (previous, value) =>
      previous?.current === true &&
      previous.failure === undefined &&
      previous.answer !== undefined &&
      previous.answer.complete === answer.complete &&
      (previous.answer.rows === answer.rows ||
        sameStateRow(valueRow(previous.answer.rows, value), valueRow(answer.rows, value)))
        ? previous
        : { answer, current: true, failure: undefined }
    );
  }

  /** A failed answer naming `values`, holding `answer` where its read holds rows: a refusal's
   *  holds the route's, read in the view's place, which the values' titles name from now on,
   *  their states `unknown`, and which make none of them absent (`routeAnswer`). A value keeps its
   *  entry while the failure, and the rows it holds, stay. */
  failed(
    values: readonly string[],
    failure: Error,
    answer: AgentsRead<AgentStateRow> | undefined
  ): void {
    this.#settle(values, (previous) => {
      const rows = answer ?? previous?.answer;
      return previous !== undefined &&
        !previous.current &&
        previous.failure === failure &&
        previous.answer === rows
        ? previous
        : { answer: rows, current: false, failure };
    });
  }

  /** Drops the entry of each of `values`. */
  forget(values: readonly string[]): void {
    let entries: Map<string, StatesEntry> | undefined;
    for (const value of values) {
      if (!this.#snapshot.entries.has(value)) continue;
      entries ??= new Map(this.#snapshot.entries);
      entries.delete(value);
    }
    if (entries === undefined) return;
    this.#snapshot = new StatesSnapshot(entries);
    this.notify();
  }

  #settle(
    values: readonly string[],
    next: (previous: StatesEntry | undefined, value: string) => StatesEntry
  ): void {
    let entries: Map<string, StatesEntry> | undefined;
    for (const value of values) {
      const previous = this.#snapshot.entry(value);
      const entry = next(previous, value);
      if (entry === previous) continue;
      entries ??= new Map(this.#snapshot.entries);
      entries.set(value, entry);
    }
    if (entries === undefined) return;
    this.#snapshot = new StatesSnapshot(entries);
    this.notify();
  }
}

/** Why each client's read of every session, or of one session's page, last failed, kept until an
 *  answer of it succeeds, whatever time passes: the query clears its own error while a later
 *  answer is out, and a view that mounts or draws again in that window must name the same reason
 *  as the views around it. Keyed by the query itself, so the reason goes with the query it
 *  explains - when its client drops it, or the client goes - and a second client, another page's
 *  or another case's, reads nothing of this one's. The chunks keep theirs by value
 *  (`StatesLedger`). */
const failures = new WeakMap<Query, Error>();

interface ClientRegistry {
  readonly ledger: StatesLedger;
  readonly page: RegistryPage;
}

const registries = new WeakMap<QueryClient, ClientRegistry>();

/** The settled answer `query` holds now, into the memory of its read. */
function settleQuery(registry: ClientRegistry, query: Query, settled: "error" | "success"): void {
  if (isListRead(query.queryKey)) {
    if (settled === "error" && query.state.error !== null) failures.set(query, query.state.error);
    else if (settled === "success") failures.delete(query);
    return;
  }
  const values = chunkValues(query.queryKey);
  if (values === undefined) return;
  const data = query.state.data as AgentsRead<AgentStateRow> | undefined;
  if (settled === "success" && data !== undefined) {
    registry.ledger.answered(values, data);
  } else if (settled === "error" && query.state.error !== null) {
    registry.ledger.failed(values, query.state.error, data);
  }
}

/** Drops from `registry`'s memory each value the chunk read `removed` named that no chunk read
 *  `cache` still holds names and that the page's set no longer holds: once the cache has let every
 *  read naming a value go, so does its memory, but a value a mounted reader names keeps what the
 *  answers last said of it until the next one lands, whichever read the cache dropped. */
function forgetUnnamed(registry: ClientRegistry, cache: QueryCache, removed: Query): void {
  const values = chunkValues(removed.queryKey);
  if (values === undefined) return;
  const named = new Set<string>();
  for (const query of cache.getAll()) {
    for (const value of chunkValues(query.queryKey) ?? []) named.add(value);
  }
  registry.ledger.forget(
    values.filter((value) => !named.has(value) && !registry.page.holds(value))
  );
}

/**
 * The registry of `client`: the page's set and the chunks' memory. Made at the first read of it,
 * with one listener on the client's query cache, never removed: the cache holds it, so it lives
 * as long as the client. Each failure and each success of a roster read, as the query takes them,
 * goes into the memory of that read, so what it keeps is the latest answer whichever views were
 * mounted when it came, until the cache removes the last read naming a value the page's set no
 * longer holds. What the cache already holds when the listener is installed is kept as well - a
 * query's answer, then its failure where it holds one, so the rows of an answer before a failed
 * one stay - so a page or a case without the shell's holder, or one that put an answer in the
 * cache itself, reads it too.
 */
function registryOf(client: QueryClient): ClientRegistry {
  const registry = registries.get(client);
  if (registry !== undefined) return registry;
  const made: ClientRegistry = { ledger: new StatesLedger(), page: new RegistryPage() };
  registries.set(client, made);
  const cache = client.getQueryCache();
  for (const query of cache.getAll()) {
    if (query.state.data !== undefined) settleQuery(made, query, "success");
    if (query.state.status === "error") settleQuery(made, query, "error");
  }
  cache.subscribe((event) => {
    if (event.type === "removed") forgetUnnamed(made, cache, event.query);
    if (event.type !== "updated") return;
    const { action, query } = event;
    if (action.type === "error" || action.type === "success") settleQuery(made, query, action.type);
  });
  return made;
}

/** Why `client`'s read `queryKey` - of every session, or of one session's page - last failed,
 *  while no answer of it has succeeded since. */
function keptFailure(client: QueryClient, queryKey: QueryKey): Error | undefined {
  registryOf(client);
  const query = client.getQueryCache().get(hashKey(queryKey));
  return query === undefined ? undefined : failures.get(query);
}

interface Settled {
  readonly current: boolean;
  readonly failure: Error | undefined;
  readonly isError: boolean;
  readonly refilling: boolean;
}

/**
 * What a read of every session, or of one session's page, last settled, for a reader of it whose
 * query holds `error`, `errorUpdateCount` and `status` now, rather than what an answer of it is
 * doing now: an answer that is out never takes the last one away. A read that has only ever failed
 * goes back to pending, with no error, while each later answer is out, and a view that read that
 * as no answer yet would drop what the failure said and say it again when the answer lands on the
 * same error.
 *
 * `current`: the latest answer succeeded. `isError`: a failure has been recorded
 * (`errorUpdateCount`) and no answer has succeeded since; the count stands through every later
 * answer. `failure`: why that failure came - the query's `error`, else, while a later answer is out
 * and the query holds none, the reason the reader's client keeps (`keptFailure`) until an answer
 * succeeds - so every view of the list names the same reason throughout. `refilling`: that reason
 * is the listener refilling its agent list (`isAgentListRefilling`), as the view's `listener` or
 * the route's 503 says, which a view says in place of an unreachable listener. The chunks settle
 * the same four by value (`statesRegistry`).
 */
function listSettled(
  client: QueryClient,
  queryKey: QueryKey,
  {
    error,
    errorUpdateCount,
    status,
  }: {
    readonly error: Error | null;
    readonly errorUpdateCount: number;
    readonly status: QueryStatus;
  }
): Settled {
  const current = status === "success";
  const isError = !current && errorUpdateCount > 0;
  const failure = error ?? keptFailure(client, queryKey);
  return { current, failure, isError, refilling: isError && isAgentListRefilling(failure) };
}

/** `names`' values, the same array while they stay the same: a host builds its names anew on
 *  each render. */
function useNamedValues(names: RegistryNames): readonly string[] {
  const values = namesValues(names);
  const kept = useRef(values);
  if (!sameValues(kept.current, values)) kept.current = values;
  return kept.current;
}

/** Holds `values` in the page's set while the caller is mounted - past that, until the route
 *  changes, where it `keep`s them - and counts the caller as a states reader while it is
 *  `counted` and names anything, so the shell holds the views of the chunks holding them.
 *  Registered after the commit, so every reader a commit mounts is in the set before the first
 *  chunk is held. */
function useRegistryNaming(
  page: RegistryPage,
  values: readonly string[],
  counted: boolean,
  keep: boolean
): void {
  useEffect(() => {
    if (values.length === 0) return;
    const release = page.name(values, keep);
    const uncount = counted ? page.count() : undefined;
    return () => {
      uncount?.();
      release();
    };
  }, [counted, keep, page, values]);
}

/** The view of every session a reader on the page holds: its read's key, and the state the cache
 *  holds for that read once the view has answered since it was held. */
interface HeldFullList {
  readonly queryKey: QueryKey;
  readonly answered: QueryState<unknown, Error> | undefined;
}

/** The one place a registry reader and the shell choose the view of every session a reader on the
 *  page holds, if any - the one with `seen` first. While one is held, the chunks' views are let go,
 *  to resume with their cursors when it closes (`LiveSocket.subscribeList`'s `slot`). Names read
 *  it once it has answered since it was held (`useLiveAnswered`): until then the rows its last hold
 *  left in its read are no answer of this one, and names read what the chunks' views last said. It
 *  reads the read's state from the cache, told only of that read's own changes, and observes no
 *  query, so a reader that names a session keeps no read alive. A reader that holds its reads
 *  (`held`, `ReferenceReadsHeld`) chooses the same way and follows none of it: as it renders, it
 *  reads which view the page holds, whether that view has answered since it was held, and its
 *  read's state, with no listener on any of them, so a view's answer reaches it at its next render
 *  (`followNothing` says what React still checks at the commit). */
function useHeldFullList(
  client: QueryClient,
  page: RegistryPage,
  held: boolean
): HeldFullList | undefined {
  const seen = useSyncExternalStore(
    held ? followNothing : page.fullSeen.subscribe,
    page.fullSeen.any,
    page.fullSeen.any
  );
  const states = useSyncExternalStore(
    held ? followNothing : page.fullStates.subscribe,
    page.fullStates.any,
    page.fullStates.any
  );
  const queryKey = (seen ? seenAgentsList : states ? stateRowsList : undefined)?.readQuery.queryKey;
  const answered = useLiveAnswered(queryKey, { subscribed: !held });
  const queryHash = answered && queryKey !== undefined ? hashKey(queryKey) : undefined;
  // A query another component builds as it renders is told to every listener of the cache:
  // only this read's own changes reach this one.
  const subscribe = useCallback(
    (onChange: () => void) =>
      queryHash === undefined
        ? () => undefined
        : client.getQueryCache().subscribe(
            notifyManager.batchCalls((event: QueryCacheNotifyEvent) => {
              if (event.query.queryHash === queryHash) onChange();
            })
          ),
    [client, queryHash]
  );
  const read = () =>
    queryHash === undefined ? undefined : client.getQueryCache().get(queryHash)?.state;
  const state = useSyncExternalStore(held ? followNothing : subscribe, read, read);
  return useMemo(
    () => (queryKey === undefined ? undefined : { answered: state, queryKey }),
    [queryKey, state]
  );
}

/** Reads the chunks holding `values` while `enabled`: each chunk's first answer, from its view,
 *  which the read subscribes where the shell does not hold it yet. What they answer is read from
 *  the client's `StatesLedger`, not from these observers, so they draw nothing themselves; a read
 *  that failed is not answered again as a reader mounts, since after a refusal its answer is the
 *  route's. A reader that holds its reads (`held`) reads no chunk and follows none of the page's
 *  changes: its one answer is no chunks, so a change of the page's chunks between its render and
 *  its commit draws it no second time. */
function useStatesReads(
  page: RegistryPage,
  values: readonly string[],
  enabled: boolean,
  held: boolean
): void {
  const chunksOf = () => (held ? NO_CHUNKS : page.chunksOf(values));
  const chunks = useSyncExternalStore(held ? followNothing : page.subscribe, chunksOf, chunksOf);
  useQueries({
    queries: chunks.map((chunk) => ({
      ...projectedReadQuery(page.listOf(chunk)),
      enabled,
      notifyOnChangeProps: [],
      retryOnMount: false,
    })),
  });
}

export interface AgentRegistry {
  /** The session's running state (`AgentState`). */
  state(sessionId: string): AgentState;
  /** The session's current registry title, when listed with a non-blank one. */
  title(sessionId: string): string | undefined;
  /** When the listener last heard the session (epoch ms), when its source gives a time: a full
   *  list with `seen` gives one for every session, state rows for an unresponsive one alone. */
  lastSeen(sessionId: string): number | undefined;
  /** Every listed session's registry title, for the contracts naming functions. */
  readonly titles: ReadonlyMap<string, string>;
  /** The reader's named sessions and role holders, or every row of an open full-list view,
   *  kept through a failed answer. Undefined until an answer naming any of them has landed. */
  readonly rows: readonly AgentRow[] | undefined;
  /** Every view the reader's names come from has answered and the latest answer succeeded: until
   *  then every state is `unknown`, so a view judging what the states decide judges nothing yet. A
   *  reader that names nothing has nothing to wait for. */
  readonly known: boolean;
  /** Every view the reader's names come from withheld no session of its scope and holds every row
   *  it counts, and no refusal's route rows stand in for it (`routeAnswer`): while one did not, a
   *  session it does not list is `unknown`, and a view says nothing of who is absent. */
  readonly complete: boolean;
  /** Whether the latest answer naming the session says it is absent (`absentFrom`): that answer's
   *  word, as `rows` are, through a later failed one. A refusal's route rows say no session is
   *  absent (`routeAnswer`). */
  absent(sessionId: string): boolean;
  /** Whether the latest answer naming the role says nobody holds it (`absentFrom`). */
  roleAbsent(role: string): boolean;
  /** The latest answer of one of the reader's names failed: its states are `unknown`, and a view
   *  that would judge an absence says it could not check instead. */
  readonly isError: boolean;
  /** Why it failed, while `isError`. */
  readonly failure: Error | undefined;
  /** The failure's reason was the listener refilling its agent list (`isAgentListRefilling`),
   *  which a view says in place of an unreachable listener. */
  readonly refilling: boolean;
}

/** A listed row's own `state` decides: the listener judged it from the session's last
 *  registration, which is the one thing a list's membership cannot say, since every view carries
 *  the unresponsive sessions beside the live ones. */
function rowState(row: AgentRow): AgentState {
  return row.state === "unresponsive" ? "unresponsive" : "running";
}

/** The registry as a held full-list view's answer says it (`useHeldFullList`), which lists every
 *  session a reader names, a draft's among them before its names settle into the page's set. */
function listRegistry(answer: AgentsRead<AgentRow> | undefined, settled: Settled): AgentRegistry {
  const lookup = registryLookup(answer?.rows ?? EMPTY_AGENTS);
  return {
    absent: (sessionId) => absentFrom(answer, SESSION + sessionId),
    complete: answer?.complete ?? true,
    failure: settled.isError ? settled.failure : undefined,
    isError: settled.isError,
    known: settled.current,
    lastSeen: (sessionId) => lookup.byId.get(sessionId)?.last_seen ?? undefined,
    refilling: settled.refilling,
    roleAbsent: (role) => absentFrom(answer, ROLE + role),
    rows: answer?.rows,
    state: (sessionId) => (settled.current ? stateIn(answer, sessionId) : "unknown"),
    title: (sessionId) => registeredTitle(answer?.rows, sessionId),
    titles: lookup.titles,
  };
}

/** The registry as the chunks' views say it, for a reader naming `values`. A live session's state
 *  row holds no `last_seen`, so `lastSeen` gives none for it. */
function statesRegistry(states: StatesSnapshot, values: readonly string[]): AgentRegistry {
  let known = true;
  let complete = true;
  let failure: Error | undefined;
  let answered = false;
  const rows: AgentRow[] = [];
  const listed = new Set<string>();
  for (const value of values) {
    const entry = states.entry(value);
    if (entry?.current !== true) known = false;
    if (entry?.answer?.complete === false) complete = false;
    failure ??= entry?.failure;
    if (entry?.answer === undefined) continue;
    answered = true;
    const row = valueRow(entry.answer.rows, value);
    if (row !== undefined && !listed.has(row.session_id)) {
      listed.add(row.session_id);
      rows.push(row);
    }
  }
  const isError = failure !== undefined;
  const absent = (value: string) => absentFrom(states.entry(value)?.answer, value);
  return {
    absent: (sessionId) => absent(SESSION + sessionId),
    complete,
    failure,
    isError,
    known,
    lastSeen: (sessionId) =>
      registeredAgent(states.session(sessionId)?.answer?.rows, sessionId)?.last_seen ?? undefined,
    refilling: isError && isAgentListRefilling(failure),
    roleAbsent: (role) => absent(ROLE + role),
    rows: answered ? rows : undefined,
    state: (sessionId) => {
      const entry = states.session(sessionId);
      return entry?.current === true ? stateIn(entry.answer, sessionId) : "unknown";
    },
    title: (sessionId) => registeredTitle(states.session(sessionId)?.answer?.rows, sessionId),
    titles: states.titles(),
  };
}

/** Whether the names drawn inside are a draft's, which its writer may still be typing: each
 *  registry reader inside holds them in the page's set only while it names them (`keep: false`),
 *  as a draft's pills draw their references (`DraftPills`). */
export const DraftNaming = createContext(false);

/** How a registry reader holds its names in the page's set: `keep: false` only while it names
 *  them, as a draft's parties are held; unset, as `DraftNaming` says, which keeps them past the
 *  reader until the route changes everywhere but inside a draft. */
export interface Naming {
  readonly keep?: boolean;
}

/**
 * Reads the registry for the sessions and roles `names` draws, from the scoped views of the chunks
 * holding them. It holds them in the page's set while mounted (`naming` says how long past that),
 * and, `enabled`, reads each chunk's first answer and counts as a states reader, for which the
 * shell holds the chunks' views; disabled, it reads only what the client already holds, so its
 * states stay `unknown` until an answer naming them lands. A held full-list view answers names
 * once it has answered (`useHeldFullList`), a draft's among them before its names settle into its
 * scoped set.
 *
 * Under a hold (`ReferenceReadsHeld`: a card far off the screen in a long list) the reader names
 * nothing in the page's set, counts as no states reader, holds no view and observes no read, and
 * follows neither the page, the views' answers nor the chunks' memory: it reads, as it renders,
 * what the client already holds for its values from the source a mount would read - a held
 * full-list view's answer once that view has answered since it was held, else the chunks' memory.
 * A session another reader named reads as that answer has it, and one no answer names stays
 * `unknown`, never absent. Once the hold ends it names, counts and follows as a mount does. Every
 * byline's `AgentName` and every `useAgentText` of a card reads the registry (`useAgentTitles`
 * holds the same way), so on the largest issue's Conversation each answer would draw every name of
 * a thousand far-off cards again, in one task.
 */
export function useAgentRegistry(
  names: RegistryNames,
  enabled = true,
  naming: Naming = {}
): AgentRegistry {
  const client = useQueryClient();
  const { ledger, page } = registryOf(client);
  const values = useNamedValues(names);
  const draft = useContext(DraftNaming);
  const held = useContext(ReferenceReadsHeld);
  // A held reader puts nothing in the page's set and reads none of its chunks: what it draws comes
  // from a held full-list view's answer, or from the chunks' memory of `values`, as they stand.
  useRegistryNaming(page, held ? NO_VALUES : values, enabled, naming.keep ?? !draft);
  const full = useHeldFullList(client, page, held);
  useStatesReads(page, values, enabled && full === undefined, held);
  const states = useSyncExternalStore(
    held ? followNothing : ledger.subscribe,
    ledger.snapshot,
    ledger.snapshot
  );
  return useMemo(
    () =>
      full?.answered === undefined
        ? statesRegistry(states, values)
        : listRegistry(
            full.answered.data as AgentsRead<AgentRow> | undefined,
            listSettled(client, full.queryKey, full.answered)
          ),
    [client, full, states, values]
  );
}

/** One of the registry's lists as a view takes it: the rows of the last answer that brought rows
 *  through a failed one that brings none, so a view need not unmount what it shows - a refusal's
 *  failed answer brings the route's rows, read in the view's place, which are not current. A
 *  failed answer neither ends a fact read from its rows nor starts one. A claim that an agent is
 *  gone (ended, offline, not matching, missing a capability, holding a lapsed claim) starts only
 *  from a `current` list - its latest answer succeeded, and its view withheld no session of its
 *  scope. `complete` is whether the answer of those rows withheld none, which stands through a
 *  failed answer as the rows do, and is false for a refusal's route rows, which say nothing of who
 *  is absent (`routeAnswer`); `absent` is the one rule that reads it (`absentFrom`): whether that
 *  answer says a session it does not list is not running. `refilling` is the failed answer's
 *  reason when the listener is refilling its list (`isAgentListRefilling`), which a view says in
 *  place of an unreachable listener. `isPending` holds only until a first answer settles, and a
 *  failure - `isError`, `error` and `refilling` - stands through every later answer until one
 *  succeeds. */
export interface AgentList<Row> {
  absent(sessionId: string): boolean;
  readonly agents: readonly Row[];
  readonly complete: boolean;
  readonly current: boolean;
  readonly error: string | undefined;
  readonly isError: boolean;
  readonly isPending: boolean;
  readonly refilling: boolean;
}

function failureText(isError: boolean, failure: Error | undefined): string | undefined {
  if (!isError) return undefined;
  return failure instanceof Error ? failure.message : "network error";
}

/** The rows of the sessions and roles `names` draws, as a list (`useAgentRegistry` says how they
 *  are read and how `naming` holds them). */
export function useAgentStates(
  names: RegistryNames,
  enabled = true,
  naming: Naming = {}
): AgentList<AgentRow> {
  const registry = useAgentRegistry(names, enabled, naming);
  return useMemo(
    () => ({
      absent: registry.absent,
      agents: registry.rows ?? EMPTY_AGENTS,
      complete: registry.complete,
      current: registry.known && registry.complete,
      error: failureText(registry.isError, registry.failure),
      isError: registry.isError,
      isPending: !registry.known && !registry.isError,
      refilling: registry.refilling,
    }),
    [registry]
  );
}

/** The rows of the sessions and roles `names` draws as the chunks' memory of `client` holds them
 *  now, where the latest answer naming each of them succeeded and withheld no session: what
 *  `useAgentStates` calls `current`, read from the chunks alone. Else undefined. For a host that
 *  starts from what the client holds before its reader of `names` has drawn (`useTabValuesStore`);
 *  the reader's own answer follows. */
export function cachedAgentStates(
  client: QueryClient,
  names: RegistryNames
): readonly AgentRow[] | undefined {
  const registry = statesRegistry(registryOf(client).ledger.snapshot(), namesValues(names));
  return registry.known && registry.complete ? (registry.rows ?? EMPTY_AGENTS) : undefined;
}

/** What a held list's reader takes from its read while the view as held now has not answered it
 *  (`useLiveHoldAnswered`): nothing settled yet. */
const UNSETTLED: Settled = { current: false, failure: undefined, isError: false, refilling: false };

/** `list`'s view, held while the caller is mounted and `enabled`, and the read it lands in, as a
 *  list. Only an answer of the view as held now settles it: until the view's first frame lands,
 *  or after a refusal of its first load the route's answer, the rows a view let go before left in
 *  the read are no answer, and the list is pending, so nothing is judged from them. A refusal
 *  after the view has answered leaves the list settled: it fails with the refusal over the rows it
 *  holds, so a reader keeps its page under the list's state line while the route read in the
 *  view's place is out, and draws that read's rows under the same line once it lands, until the
 *  view's next frame. */
function useRosterList<Row extends AgentStateRow>(
  list: LiveList<"agents", AgentsRead<Row>>,
  enabled: boolean
): AgentList<Row> {
  const client = useQueryClient();
  const { page } = registryOf(client);
  useEffect(() => {
    if (!enabled || !("all" in list.view)) return;
    const count = list.view.seen ? page.fullSeen : page.fullStates;
    count.adjust(1);
    return () => count.adjust(-1);
  }, [enabled, list, page]);
  // Only an observer holds a view, a disabled one too, so a reader that is not open observes none.
  const held = enabled ? [{ ...listViewQuery(list), notifyOnChangeProps: [] as never[] }] : [];
  useQueries({ queries: held });
  const { data, error, errorUpdateCount, status } = useQuery({
    ...projectedReadQuery(list),
    enabled,
  });
  const answered = useLiveHoldAnswered(list.readQuery.queryKey);
  const complete = data?.complete ?? true;
  // What the answers last settled, rather than what an answer is doing now (`listSettled`): a
  // view that read a list gone back to pending as no answer yet would put its loading state in
  // place of the failure it said, and say the failure again when the answer lands on it.
  const settled = listSettled(client, list.readQuery.queryKey, { error, errorUpdateCount, status });
  const { current, failure, isError, refilling } = answered ? settled : UNSETTLED;
  return useMemo(
    () => ({
      absent: (sessionId: string) => absentFrom(data, SESSION + sessionId),
      agents: data?.rows ?? EMPTY_AGENTS,
      complete,
      current: current && complete,
      error: failureText(isError, failure),
      isError,
      isPending: !current && !isError,
      refilling,
    }),
    [complete, current, data, failure, isError, refilling]
  );
}

/**
 * Every session's full row, for a reader of every session that draws a seen time, an activity
 * time, a count of open asks or a tmux place - the Agents page, the machines' pages, the pickers
 * and the compose dialog - while it is mounted and `enabled`: the view of every session with
 * `seen`, its maps joined into the rows of `GET /api/v1/agents`, in that route's order.
 */
export function useAgentRows(enabled = true): AgentList<SeenAgentRow> {
  return useRosterList(seenAgentsList, enabled);
}

/** Every session's state row, for a reader of every session that draws none of the values `seen`
 *  adds - the compose dialog's recipients, the broadcast page, and a composer while its draft
 *  names a party it delivers to, whose delivery mode those rows give - while it is mounted and
 *  `enabled`: the view of every session without `seen`. */
export function useAgentStateRows(enabled = true): AgentList<AgentStateRow> {
  return useRosterList(stateRowsList, enabled);
}

/** `sessionId`'s own row with its seen time, for its conversation page, while it is mounted: a
 *  scoped view of the session with `seen`. */
export function useAgentSeen(sessionId: string): AgentList<AgentStateRow> {
  return useRosterList(
    useMemo(() => seenSessionList(sessionId), [sessionId]),
    true
  );
}

/** The sessions a text names, held in the page's set from the commit after the render that named
 *  them until the naming hook unmounts. */
class TextNames {
  readonly #pending = new Set<string>();
  readonly #held = new Set<string>();
  #releases: (() => void)[] = [];

  readonly name = (sessionId: string): void => {
    if (!this.#held.has(sessionId)) this.#pending.add(sessionId);
  };

  /** Holds each name named since the last call, kept past its release where `keep`. */
  hold(page: RegistryPage, keep: boolean): void {
    if (this.#pending.size === 0) return;
    const sessions = [...this.#pending];
    this.#pending.clear();
    for (const session of sessions) this.#held.add(session);
    this.#releases.push(page.name(namesValues({ sessions }), keep));
  }

  /** Lets every name go, to be held again by a mount that follows (StrictMode's second one). */
  release(): void {
    for (const release of this.#releases) release();
    this.#releases = [];
    for (const session of this.#held) this.#pending.add(session);
    this.#held.clear();
  }
}

/**
 * The titles the current source lists - a held full-list view once it has answered
 * (`useHeldFullList`), else the chunks' last answers - and `name`, which puts a session a text
 * resolves into the page's set (held there as `DraftNaming` says): collected while rendering and
 * registered after the commit, so a session a page names only in text keeps its current title. It
 * reads nothing itself and is no states reader: the chunk that holds the name is held with the
 * page's other names, so a session named only in text is read only while a states reader is
 * mounted on the page (a name's `AgentName`, a claim chip, a reference), for which the shell holds
 * the chunks' views. Under a hold (`ReferenceReadsHeld`) it puts no name in the page's set and
 * follows no store, reading the same source as it renders - a held full-list view's answer once
 * that view has answered since it was held, else the chunks' memory - until the hold ends: then
 * it names what its text resolved meanwhile, and follows, as `useAgentRegistry` does.
 */
export function useAgentTitles(): {
  readonly name: (sessionId: string) => void;
  readonly registry: Pick<AgentRegistry, "title" | "titles">;
} {
  const client = useQueryClient();
  const { ledger, page } = registryOf(client);
  const named = useRef<TextNames | null>(null);
  named.current ??= new TextNames();
  const names = named.current;
  const keep = !useContext(DraftNaming);
  const held = useContext(ReferenceReadsHeld);
  useEffect(() => {
    if (!held) names.hold(page, keep);
  });
  useEffect(() => (held ? undefined : () => names.release()), [held, names, page]);
  const full = useHeldFullList(client, page, held);
  const listed = (full?.answered?.data as AgentsRead<AgentRow> | undefined)?.rows;
  const states = useSyncExternalStore(
    held ? followNothing : ledger.subscribe,
    ledger.snapshot,
    ledger.snapshot
  );
  const registry = useMemo(
    () =>
      listed === undefined
        ? {
            title: (sessionId: string) =>
              registeredTitle(states.session(sessionId)?.answer?.rows, sessionId),
            titles: states.titles(),
          }
        : {
            title: (sessionId: string) => registeredTitle(listed, sessionId),
            titles: registryLookup(listed).titles,
          },
    [listed, states]
  );
  return useMemo(() => ({ name: names.name, registry }), [names, registry]);
}

/**
 * The shell's holder of the chunks' views, mounted once in the app shell, inside the router: it
 * starts the page's set again at each route change, and holds each chunk's view, and the read it
 * lands in, while a states reader is mounted. A chunk whose values change moves its view to the
 * new set in the same commit, which the socket answers with one delta.
 */
export function AgentRegistryViews(): null {
  const client = useQueryClient();
  const { page } = registryOf(client);
  const { pathname } = useLocation();
  // biome-ignore lint/correctness/useExhaustiveDependencies: `pathname` is the trigger, not a read
  useEffect(() => {
    page.restart();
  }, [page, pathname]);
  const { chunks, states } = useSyncExternalStore(page.subscribe, page.viewState, page.viewState);
  const full = useHeldFullList(client, page, false);
  const scoped = states && full === undefined;
  // Only an observer holds a view, a disabled one too, so a page with no states reader observes
  // none, and a page where a reader holds a view of every session holds no chunk's view: the
  // socket keeps each chunk's cursor by its slot, and the view resumes from it once held again.
  useQueries({
    queries: scoped
      ? chunks.flatMap((chunk) => {
          const list = page.listOf(chunk);
          return [
            { ...listViewQuery(list), notifyOnChangeProps: [] },
            { ...projectedReadQuery(list), notifyOnChangeProps: [], retryOnMount: false },
          ];
        })
      : [],
  });
  return null;
}
