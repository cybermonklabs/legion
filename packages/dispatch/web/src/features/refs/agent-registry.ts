import type { AgentsLiveBody } from "@legion/contracts";
import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import {
  hashKey,
  notifyManager,
  onlineManager,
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
  useLayoutEffect,
  useMemo,
  useRef,
  useSyncExternalStore,
} from "react";
import { useLocation } from "react-router-dom";

import {
  AGENT_LIST_REFILLING,
  ApiError,
  isAgentListRefilling,
  NetworkError,
} from "../../api/client";
import {
  followNothing,
  type LiveList,
  listViewQuery,
  liveAnswered,
  projectedReadQuery,
  refusedAnswer,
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
    fallback: async (reader) => routeAnswer(await reader.listAgentStates(sessions, roles)),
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
  fallback: async (reader) => routeAnswer((await reader.listAgents()).map(seenRowOf)),
};

/** The read the view of every session with `seen` lands in (`useAgentRows`), as `agentStatesQuery`
 *  is a chunk's: what a person's opening of a reader of every session asks for by its key
 *  (`requestQueryRead`), so its route read after a refusal, where one is out, goes as theirs. */
export const agentRowsQuery = () => projectedReadQuery(seenAgentsList);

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
  fallback: async (reader) =>
    routeAnswer((await reader.listAgents()).map(stateRowOf).sort(ORDERS.agents)),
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
    fallback: async (reader) => routeAnswer(await reader.listAgentStates([sessionId], [])),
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
  return agents === undefined ? undefined : titleIn(registryLookup(agents).titles, sessionId);
}

/** The title `titles` gives `sessionId`, by `registeredTitle`'s rule. */
function titleIn(titles: ReadonlyMap<string, string>, sessionId: string): string | undefined {
  const title = titles.get(sessionId)?.trim();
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
  #chunkOf = new Map<string, number>();
  /** Each chunk's view, by the chunk, at the place the chunk was cut at. */
  #lists = new WeakMap<readonly string[], LiveList<"agents", AgentsRead<AgentStateRow>>>();
  /** The set changed since `#chunks` was cut from it. */
  #stale = false;
  /** The listeners are to be told of a change to the set, in a microtask queued for it. */
  #telling = false;
  #awaiting = 0;
  readonly #restarting = new Set<() => void>();
  /** The chunks holding a reader's values, by the places of those chunks, so a reader reads the
   *  same array until the set's chunks change (`#cut` starts the views again). */
  #views = new Map<string, readonly (readonly string[])[]>();
  /** The views the cut before this one answered (`chunksOf`). */
  #earlierViews = new Map<string, readonly (readonly string[])[]>();
  #statesReaders = 0;
  #viewState: ViewState = { chunks: [], states: false };

  readonly viewState = (): ViewState => {
    this.#cut();
    return this.#viewState;
  };

  onRestart(listener: () => void): () => void {
    this.#restarting.add(listener);
    return () => {
      this.#restarting.delete(listener);
    };
  }

  awaitHold(): () => void {
    this.#awaiting += 1;
    let done = false;
    return () => {
      if (done) return;
      done = true;
      this.#awaiting -= 1;
      if (this.#awaiting === 0 && this.#stale) this.#tell();
    };
  }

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
    for (const restart of this.#restarting) restart();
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
      const index = this.#chunkOf.get(value);
      if (index !== undefined) indices.add(index);
    }
    const ordered = [...indices].sort((left, right) => left - right);
    const view = ordered.join(",");
    let chunks = this.#views.get(view);
    if (chunks === undefined) {
      const next = ordered.map((index) => this.#chunks[index] ?? []);
      // A cut that left this reader's chunks as they were answers the array it answered before,
      // so a name joining another chunk draws no reader of this one again.
      const earlier = this.#earlierViews.get(view);
      chunks =
        earlier?.length === next.length && earlier.every((chunk, index) => chunk === next[index])
          ? earlier
          : next;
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
    this.#tell();
  }

  #tell(): void {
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
    if (!this.#stale || this.#awaiting > 0) return;
    this.#stale = false;
    const chunks: (readonly string[])[] = [];
    for (let at = 0; at < this.#values.length; at += KNOWN_SESSIONS_MAX) {
      // Sort within each chunk so its membership and resume slot stay fixed while its key and
      // query are independent of the order in which readers named its values.
      const next = this.#values.slice(at, at + KNOWN_SESSIONS_MAX).sort();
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
    this.#chunkOf = new Map(chunks.flatMap((chunk, index) => chunk.map((value) => [value, index])));
    this.#earlierViews = this.#views;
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
  /** The titles a snapshot before this one gave, which this one gives again while its own are
   *  the same, until it has given its own. */
  #earlier: ReadonlyMap<string, string> | undefined;

  constructor(
    readonly entries: ReadonlyMap<string, StatesEntry>,
    earlier?: ReadonlyMap<string, string>
  ) {
    this.#earlier = earlier;
  }

  entry(value: string): StatesEntry | undefined {
    return this.entries.get(value);
  }

  /** The session `sessionId`'s entry. */
  session(sessionId: string): StatesEntry | undefined {
    return this.entries.get(SESSION + sessionId);
  }

  /** Every session named by id with its title, as the answer naming it last listed it: the same
   *  map as the snapshot before gave while they are the same, so a reader of titles alone is
   *  drawn again only when a title changes, never when a state does. */
  titles(): ReadonlyMap<string, string> {
    if (this.#titles === undefined) {
      const titles = new Map<string, string>();
      for (const [value, entry] of this.entries) {
        const sessionId = sessionOfAddress(value);
        if (sessionId === undefined) continue;
        const row = registeredAgent(entry.answer?.rows, sessionId);
        if (row !== undefined) titles.set(sessionId, row.title);
      }
      const earlier = this.#earlier;
      this.#titles = earlier !== undefined && sameTitles(earlier, titles) ? earlier : titles;
      this.#earlier = undefined;
    }
    return this.#titles;
  }

  /** The titles this snapshot gave, else the ones it holds from before: what the next snapshot
   *  gives again while its own are the same. */
  lastTitles(): ReadonlyMap<string, string> | undefined {
    return this.#titles ?? this.#earlier;
  }
}

function sameTitles(
  left: ReadonlyMap<string, string>,
  right: ReadonlyMap<string, string>
): boolean {
  if (left.size !== right.size) return false;
  for (const [sessionId, title] of left) {
    if (right.get(sessionId) !== title) return false;
  }
  return true;
}

/**
 * Keep answers by value when chunk membership or routes change. The newest subscription that
 * settled a value owns it: a late answer or failure from an older subscription cannot hide or
 * undo that state. Frames of the same subscription settle in arrival order. A failure stands
 * until a current subscription answers, and values leave only after page and cache release them.
 */
class StatesLedger extends Subscribed {
  #snapshot = new StatesSnapshot(new Map());
  // A newer subscription can return the same row without changing its entry's identity.
  readonly #subscriptions = new Map<string, number>();

  readonly snapshot = (): StatesSnapshot => this.#snapshot;

  /** The titles of the current snapshot (`StatesSnapshot.titles`). */
  readonly titles = (): ReadonlyMap<string, string> => this.#snapshot.titles();

  /** An answer naming `values`. A value whose entry is current, with no failure, keeps that entry
   *  while the answer's row of it is the same field by field and the view's word on what it
   *  withheld stands: every reader of an entry reads only the value's own row (`valueRow`), so it
   *  has nothing new to draw. */
  answered(
    values: readonly string[],
    answer: AgentsRead<AgentStateRow>,
    subscription: number
  ): void {
    this.#settle(values, subscription, (previous, value) =>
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
    answer: AgentsRead<AgentStateRow> | undefined,
    subscription: number
  ): void {
    this.#settle(values, subscription, (previous) => {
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
      this.#subscriptions.delete(value);
      entries ??= new Map(this.#snapshot.entries);
      entries.delete(value);
    }
    if (entries === undefined) return;
    this.#snapshot = new StatesSnapshot(entries, this.#snapshot.lastTitles());
    this.notify();
  }

  #settle(
    values: readonly string[],
    subscription: number,
    next: (previous: StatesEntry | undefined, value: string) => StatesEntry
  ): void {
    let entries: Map<string, StatesEntry> | undefined;
    for (const value of values) {
      if ((this.#subscriptions.get(value) ?? 0) > subscription) continue;
      this.#subscriptions.set(value, subscription);
      const previous = this.#snapshot.entry(value);
      const entry = next(previous, value);
      if (entry === previous) continue;
      entries ??= new Map(this.#snapshot.entries);
      entries.set(value, entry);
    }
    if (entries === undefined) return;
    this.#snapshot = new StatesSnapshot(entries, this.#snapshot.lastTitles());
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

const subscriptions = new WeakMap<Query, number>();
let subscriptionNumber = 0;

function nextSubscription(): number {
  subscriptionNumber += 1;
  return subscriptionNumber;
}

/** The scoped view of the chunk whose view's body `queryKey` keys (`chunkList`), or undefined for
 *  a query that is no chunk's view. */
function chunkOfBody(
  queryKey: QueryKey
): LiveList<"agents", AgentsRead<AgentStateRow>> | undefined {
  // Every fetch of every query comes here: only an agents view's key is worth a chunk to compare.
  if (queryKey[0] !== "live" || queryKey[1] !== "agents") return undefined;
  const values = queryKey.find(Array.isArray);
  if (values === undefined || !values.every((value) => typeof value === "string")) {
    return undefined;
  }
  const chunk = chunkList(values);
  return hashKey(chunk.bodyQuery.queryKey) === hashKey(queryKey) ? chunk : undefined;
}

interface ClientRegistry {
  readonly ledger: StatesLedger;
  readonly page: RegistryPage;
}

const registries = new WeakMap<QueryClient, ClientRegistry>();

/** The settled answer `query` holds now, into the memory of its read. */
function settleQuery(
  registry: ClientRegistry,
  query: Query,
  settled: "error" | "success",
  subscription: number
): void {
  if (isListRead(query.queryKey)) {
    if (settled === "error" && query.state.error !== null) failures.set(query, query.state.error);
    else if (settled === "success") failures.delete(query);
    return;
  }
  const values = chunkValues(query.queryKey);
  if (values === undefined) return;
  const data = query.state.data as AgentsRead<AgentStateRow> | undefined;
  if (settled === "success" && data !== undefined) {
    registry.ledger.answered(values, data, subscription);
  } else if (settled === "error" && query.state.error !== null) {
    registry.ledger.failed(values, query.state.error, data, subscription);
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
export function registryOf(client: QueryClient): ClientRegistry {
  const registry = registries.get(client);
  if (registry !== undefined) return registry;
  const made: ClientRegistry = { ledger: new StatesLedger(), page: new RegistryPage() };
  registries.set(client, made);
  const cache = client.getQueryCache();
  for (const query of cache.getAll()) {
    if (query.state.data !== undefined) settleQuery(made, query, "success", 0);
    if (query.state.status === "error") settleQuery(made, query, "error", 0);
  }
  cache.subscribe((event) => {
    if (event.type === "removed") forgetUnnamed(made, cache, event.query);
    if (event.type === "added") {
      const values = chunkValues(event.query.queryKey);
      const body =
        values === undefined
          ? undefined
          : cache.find({ exact: true, queryKey: chunkList(values).bodyQuery.queryKey });
      const subscription = body === undefined ? undefined : subscriptions.get(body);
      if (subscription !== undefined) subscriptions.set(event.query, subscription);
    }
    if (event.type !== "updated") return;
    const { action, query } = event;
    if (action.type === "fetch") {
      const chunk = chunkOfBody(query.queryKey);
      if (chunk !== undefined) {
        const subscription = nextSubscription();
        subscriptions.set(query, subscription);
        const read = cache.find({ exact: true, queryKey: chunk.readQuery.queryKey });
        if (read !== undefined) subscriptions.set(read, subscription);
      }
    }
    if (action.type !== "error" && action.type !== "success") return;
    // A hand-written chunk answer belongs to its current subscription, so that view's later
    // frames can still replace it.
    settleQuery(made, query, action.type, subscriptions.get(query) ?? 0);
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

/** The view of every session a reader on the page holds, if any, the one with `seen` first, from
 *  whether a reader holds each (`RegistryPage.fullSeen`, `fullStates`): the one choice of the
 *  registry's readers and the shell (`useHeldFullList`), a tab's seed (`cachedAgentStates`) and a
 *  press (`readAgentStates`), so each reads the source a mounted reader reads. */
function heldFullList(seen: boolean, states: boolean) {
  return seen ? seenAgentsList : states ? stateRowsList : undefined;
}

/** The view of every session a reader on the page holds (`heldFullList`), as a registry reader and
 *  the shell read it. While one is held, the chunks' views are let go, to resume with their
 *  cursors when it closes (`LiveSocket.subscribeList`'s `slot`). Names read it once it has
 *  answered since it was held (`useLiveAnswered`): until then the rows its last hold left in its
 *  read are no answer of this one, and names read what the chunks' views last said. It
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
  const queryKey = heldFullList(seen, states)?.readQuery.queryKey;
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
    subscribed: !held,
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

/** Changing a draft's naming generation recollects memoized text and releases removed names. */
export const DraftNaming = createContext<string | undefined>(undefined);

/** Cache-only text keeps its names available without holding their views open. */
export const CachedNaming = createContext(false);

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
  const held = useContext(ReferenceReadsHeld);
  const values = useNamedValues(names);
  const draft = useContext(DraftNaming);
  useRegistryNaming(page, held ? NO_VALUES : values, enabled, naming.keep ?? draft === undefined);
  const full = useHeldFullList(client, page, held);
  useStatesReads(page, values, enabled && full === undefined, held);
  const statesOf = useMemo(() => readerStates(ledger, values), [ledger, values]);
  const states = useSyncExternalStore(held ? followNothing : ledger.subscribe, statesOf, statesOf);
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

/**
 * The ledger's snapshots as a reader of `values` follows them: the snapshot it gave last, while
 * the entries of `values` stay as they were in it. A reader draws its own sessions' and roles'
 * states, rows and titles, each read from those entries, so a frame that changes another
 * session's entry, or names a session for the first time, draws it again no more than it draws a
 * name that names none of them. Its `state`, `title` and `lastSeen` of a session it does not name
 * answer from that snapshot: a reader names every session it draws.
 */
function readerStates(ledger: StatesLedger, values: readonly string[]): () => StatesSnapshot {
  let kept: StatesSnapshot | undefined;
  return () => {
    const next = ledger.snapshot();
    if (kept === undefined || values.some((value) => kept?.entry(value) !== next.entry(value))) {
      kept = next;
    }
    return kept;
  };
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
  /** The view as held now has answered and `agents` holds an answer's rows, however few - a
   *  refusal's route rows among them: false while it has not, and after a failed answer that left
   *  no rows to hold. A refusal whose route read failed leaves it true on the rows an earlier
   *  answer left, an earlier hold's among them. */
  readonly landed: boolean;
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
      landed: registry.rows !== undefined,
      refilling: registry.refilling,
    }),
    [registry]
  );
}

/** Seed a tab from the same current source its mounted reader uses: an answered held full-list
 *  view, otherwise the scoped chunks. A previous hold's cache is not this hold's answer. */
export function cachedAgentStates(
  client: QueryClient,
  names: RegistryNames
): readonly AgentRow[] | undefined {
  const { ledger, page } = registryOf(client);
  const full = heldFullList(page.fullSeen.any(), page.fullStates.any());
  if (full !== undefined && liveAnswered(client, full.readQuery.queryKey)) {
    const read = client.getQueryState<AgentsRead<AgentRow>>(full.readQuery.queryKey);
    if (read !== undefined) {
      const settled = listSettled(client, full.readQuery.queryKey, read);
      if (read.data !== undefined || settled.isError) {
        return settled.current && read.data?.complete ? read.data.rows : undefined;
      }
    }
  }
  const registry = statesRegistry(ledger.snapshot(), namesValues(names));
  return registry.known && registry.complete ? (registry.rows ?? EMPTY_AGENTS) : undefined;
}

/** A press reads the source already held by the page, or the scoped views for its transient
 *  names. It must not interpret an unanswered view as an empty roster. */
export async function readAgentStates(
  client: QueryClient,
  names: RegistryNames
): Promise<readonly AgentRow[]> {
  const { ledger, page } = registryOf(client);
  const full = heldFullList(page.fullSeen.any(), page.fullStates.any());
  if (full === seenAgentsList) return pressRows(client, seenAgentsList);
  if (full === stateRowsList) return pressRows(client, stateRowsList);
  const values = namesValues(names);
  const registry = statesRegistry(ledger.snapshot(), values);
  if (registry.known && registry.complete) return registry.rows ?? EMPTY_AGENTS;
  if (!onlineManager.isOnline()) {
    throw new NetworkError("/ws/live", new TypeError("Network unavailable"));
  }
  const release = page.name(values, false);
  try {
    const chunks = [...page.chunksOf(values)];
    const chunked = new Set(chunks.flat());
    const outside = values.filter((value) => !chunked.has(value));
    for (let at = 0; at < outside.length; at += KNOWN_SESSIONS_MAX) {
      chunks.push(outside.slice(at, at + KNOWN_SESSIONS_MAX).sort());
    }
    const answers = await Promise.all(chunks.map((chunk) => pressRows(client, page.listOf(chunk))));
    const rows = new Map<string, AgentRow>();
    for (const answer of answers) {
      for (const row of answer) rows.set(row.session_id, row);
    }
    return [...rows.values()];
  } finally {
    release();
  }
}

/** The rows a press reads from `list`'s read: the answer of its view as held now where the read
 *  holds one - a success's, or while a refusal of the view stands the rows its one route read
 *  brought (`refusedAnswer`), which still advertise the modes an older build takes - else the
 *  read's next answer, through its own path, which makes the route read a refusal is due. A next
 *  answer that ends in the refusal gives the rows that route read left; any other failure, and a
 *  refusal with no route rows, rejects. */
async function pressRows<Row extends AgentRow>(
  client: QueryClient,
  list: LiveList<"agents", AgentsRead<Row>>
): Promise<readonly Row[]> {
  const { queryKey } = list.readQuery;
  const read = client.getQueryState<AgentsRead<Row>>(queryKey);
  if (liveAnswered(client, queryKey) && read?.status === "success" && read.data !== undefined) {
    return read.data.rows;
  }
  const refused = refusedAnswer(client, list);
  if (refused !== undefined) return refused.rows;
  if (!onlineManager.isOnline()) {
    throw new NetworkError("/ws/live", new TypeError("Network unavailable"));
  }
  try {
    return (await client.fetchQuery({ ...projectedReadQuery(list), staleTime: 0 })).rows;
  } catch (error) {
    const routed = refusedAnswer(client, list);
    if (routed === undefined) throw error;
    return routed.rows;
  }
}

/** What a held list's reader takes from its read while the view as held now has not answered it
 *  (`useLiveHoldAnswered`): nothing settled yet. */
const UNSETTLED: Settled = { current: false, failure: undefined, isError: false, refilling: false };

/** `list`'s view, held while the caller is mounted and `enabled`, and the read it lands in, as a
 *  list. Only an answer of the view as held now settles it: until the view's first frame lands,
 *  or after a refusal of its first load the route's answer, the rows a view let go before left in
 *  the read are no answer, and the list is pending, so nothing is judged from them. Once answered,
 *  the list stays settled through a refusal (`useLiveHoldAnswered`). */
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
  const landed = answered && data !== undefined;
  return useMemo(
    () => ({
      absent: (sessionId: string) => absentFrom(data, SESSION + sessionId),
      agents: data?.rows ?? EMPTY_AGENTS,
      complete,
      current: current && complete,
      error: failureText(isError, failure),
      isError,
      isPending: !current && !isError,
      landed,
      refilling,
    }),
    [complete, current, data, failure, isError, landed, refilling]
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

// Restart generations only for changed sources or routes, so memoized text recollects names once.
class TextNames extends Subscribed {
  readonly #page: RegistryPage;
  // Outside a draft, its names stay in the page's set past the reader until the route changes
  // (`DraftNaming`).
  readonly #keep: boolean;
  readonly #pending = new Set<string>();
  readonly #held = new Set<string>();
  #releases: (() => void)[] = [];
  // The names of the generation before a route restart, held (not kept) until the reader's next
  // hold has named what it draws at the new route, and the page's cut that waits on that hold.
  #retired: (() => void)[] = [];
  #awaited: (() => void) | undefined;
  #uncount: (() => void) | undefined;
  // How the host's hold of this generation counted its names, once it has run (`#holdLater`).
  #counted: boolean | undefined;
  #holdQueued = false;
  #name = this.#makeName();

  constructor(page: RegistryPage, keep: boolean) {
    super();
    this.#page = page;
    this.#keep = keep;
  }

  readonly snapshot = (): ((sessionId: string) => void) => this.#name;

  #makeName(): (sessionId: string) => void {
    const name = (sessionId: string) => {
      if (this.#held.has(sessionId)) return;
      this.#pending.add(sessionId);
      if (name === this.#name) this.#holdLater();
    };
    return name;
  }

  /** A component under the host can render without it, as a list that folds by its own state
   *  does, and no effect of the host follows: what a render of this generation names after the
   *  host's hold of it is held on a microtask, kept and counted as that hold was. Before that
   *  hold, and from a render of a generation before, the host's next hold takes the names. */
  #holdLater(): void {
    if (this.#counted === undefined || this.#holdQueued) return;
    this.#holdQueued = true;
    queueMicrotask(() => {
      this.#holdQueued = false;
      if (this.#counted !== undefined) this.hold(this.#name, this.#counted);
    });
  }

  /** Holds the names collected since the last hold in the page's set. */
  #take(): void {
    if (this.#pending.size === 0) return;
    const sessions = [...this.#pending];
    this.#pending.clear();
    for (const session of sessions) this.#held.add(session);
    const values = namesValues({ sessions });
    if (values.length > 0) this.#releases.push(this.#page.name(values, this.#keep));
  }

  /** A route change: the names held so far stay in the page's set, no longer kept, and the page
   *  cuts no new set until the reader's next hold names what it draws now. A name it still draws
   *  so never leaves the set, which would send a read of the smaller set and then one of the whole
   *  set again; a name it no longer draws leaves at that hold, before any read can name it. */
  readonly restart = (): void => {
    this.#awaited ??= this.#page.awaitHold();
    const values = namesValues({ sessions: [...this.#held] });
    if (values.length > 0) this.#retired.push(this.#page.name(values, false));
    for (const release of this.#releases) release();
    this.#releases = [];
    this.#held.clear();
    this.#pending.clear();
    this.#counted = undefined;
    this.#name = this.#makeName();
    this.notify();
  };

  /** Holds what the render that used `name` collected. A render before the latest restart used the
   *  name of the generation before: its hold leaves the count and that restart's wait as they are,
   *  for the render with the new name to settle. The hold of this generation says how a name
   *  collected after it is held (`#holdLater`). */
  hold(name: (sessionId: string) => void, counted: boolean): void {
    this.#take();
    if (name !== this.#name) return;
    this.#counted = counted;
    if (counted && this.#releases.length > 0) this.#uncount ??= this.#page.count();
    else {
      this.#uncount?.();
      this.#uncount = undefined;
    }
    this.#settle();
  }

  /** Ends the wait of a restart: the names before it go, and the page may cut again. */
  #settle(): void {
    for (const release of this.#retired) release();
    this.#retired = [];
    this.#awaited?.();
    this.#awaited = undefined;
  }

  /** Lets every name and the count go, to be held and counted again by a mount that follows
   *  (StrictMode's second one). */
  release(): void {
    this.#uncount?.();
    this.#uncount = undefined;
    for (const release of this.#releases) release();
    this.#releases = [];
    this.#counted = undefined;
    this.#settle();
    for (const session of this.#held) this.#pending.add(session);
    this.#held.clear();
  }
}

/**
 * The titles the page's source holds: the full list while a full-list reader is open and it has
 * answered, else what the states reads last listed for each session named by id. It reads nothing
 * and holds no name, so a title it gives stays current only while another reader holds that
 * session in the page's set. Under a hold (`ReferenceReadsHeld`) it reads that source as it
 * renders and follows none of its changes until the hold ends.
 *
 * From the states reads, a reader is drawn again only when a title it looked up changes, or any
 * title once it went through all of them (`TitlesFollow`): every body on a page reads titles, so
 * renaming one agent, or the first answer for agents the page names now, draws only the bodies
 * that name them. From the full list it is drawn again at each answer of the list.
 */
export function useRegistryTitles(): Pick<AgentRegistry, "title" | "titles"> {
  const client = useQueryClient();
  const { ledger, page } = registryOf(client);
  const held = useContext(ReferenceReadsHeld);
  const full = useHeldFullList(client, page, held);
  const listed = (full?.answered?.data as AgentsRead<AgentRow> | undefined)?.rows;
  const follow = useMemo(() => new TitlesFollow(ledger.titles), [ledger]);
  const version = useSyncExternalStore(
    held ? followNothing : ledger.subscribe,
    follow.version,
    follow.version
  );
  const fromStates = follow.viewAt(version);
  return useMemo(
    () => (listed === undefined ? fromStates : sourceTitles(registryLookup(listed).titles)),
    [fromStates, listed]
  );
}

/**
 * What one reader of titles has drawn from the states reads, and so what it follows: each session
 * whose title it looked up, and every title once it went through them all (`size`, `keys`, a
 * walk), as a reader that shows every agent does. Each lookup reads the titles as the ledger holds
 * them then, so a render for any reason draws current titles; `version` moves only when a title
 * the reader looked up changed, which is when React draws it again.
 */
class TitlesFollow {
  readonly #source: () => ReadonlyMap<string, string>;
  readonly #looked = new Set<string>();
  #every = false;
  #seen: ReadonlyMap<string, string> | undefined;
  #version = 0;
  #view:
    | { readonly at: number; readonly titles: Pick<AgentRegistry, "title" | "titles"> }
    | undefined;

  constructor(source: () => ReadonlyMap<string, string>) {
    this.#source = source;
  }

  readonly version = (): number => {
    const now = this.#source();
    const seen = this.#seen;
    if (seen === now) return this.#version;
    if (
      seen !== undefined &&
      (this.#every ||
        [...this.#looked].some((sessionId) => seen.get(sessionId) !== now.get(sessionId)))
    ) {
      this.#version += 1;
    }
    this.#seen = now;
    return this.#version;
  };

  /** The titles as the reader takes them at `version`: one object per version, so what a reader
   *  builds from them is built again exactly when it is drawn again. */
  viewAt(version: number): Pick<AgentRegistry, "title" | "titles"> {
    if (this.#view?.at === version) return this.#view.titles;
    const looked = (sessionId: string): string | undefined => {
      this.#looked.add(sessionId);
      return this.#source().get(sessionId);
    };
    const every = (): ReadonlyMap<string, string> => {
      this.#every = true;
      return this.#source();
    };
    const titles: ReadonlyMap<string, string> = {
      entries: () => every().entries(),
      forEach: (each, thisArg) => every().forEach(each, thisArg),
      get: looked,
      has: (sessionId) => looked(sessionId) !== undefined,
      keys: () => every().keys(),
      get size() {
        return every().size;
      },
      values: () => every().values(),
      [Symbol.iterator]: () => every()[Symbol.iterator](),
    };
    const view = sourceTitles(titles);
    this.#view = { at: version, titles: view };
    return view;
  }
}

/** The registry's titles over `titles`, the title of a session by `registeredTitle`'s rule. */
function sourceTitles(
  titles: ReadonlyMap<string, string>
): Pick<AgentRegistry, "title" | "titles"> {
  return { title: (sessionId: string) => titleIn(titles, sessionId), titles };
}

/** The titles `useRegistryTitles` gives, as the client holds them at the call: for a caller that
 *  names a session once, as a press is made, and draws no name. It follows none of their changes,
 *  so a title that changes draws nothing of its caller again. */
export function registryTitlesNow(client: QueryClient): Pick<AgentRegistry, "title" | "titles"> {
  const { ledger, page } = registryOf(client);
  const full = heldFullList(page.fullSeen.any(), page.fullStates.any());
  const listed =
    full !== undefined && liveAnswered(client, full.readQuery.queryKey)
      ? client.getQueryData<AgentsRead<AgentRow>>(full.readQuery.queryKey)?.rows
      : undefined;
  return sourceTitles(listed === undefined ? ledger.titles() : registryLookup(listed).titles);
}

/**
 * The page's titles (`useRegistryTitles`) and `name`, which puts a session a text resolves into
 * the page's set (held there as `DraftNaming` says): collected while rendering and registered
 * after the commit, or, where a component under the host renders without it (a list that folds by
 * its own state), on a microtask after that render, so a session a page names only in text keeps
 * its current title whichever component draws it. It reads nothing itself; outside
 * `CachedNaming`, while it holds a name it counts as a states reader (`TextNames`), so the shell
 * holds the chunk's view even where nothing else draws a state. A full-list reader replaces the
 * chunks' views. `CachedNaming` keeps explicit cache-only consumers passive. `name` is a new
 * function at
 * each naming generation: a change of `sources` or of `DraftNaming`, and a route change.
 *
 * Under a hold (`ReferenceReadsHeld`) it holds no name or view, and no route
 * change waits for it (`TextNames.restart`): what a render resolves is collected and held once the
 * hold ends, as a mount holds it, and the titles meanwhile are those the client already holds.
 */
export function useAgentTitles(...sources: readonly [unknown, ...unknown[]]): {
  readonly name: (sessionId: string) => void;
  readonly registry: Pick<AgentRegistry, "title" | "titles">;
} {
  const client = useQueryClient();
  const { page } = registryOf(client);
  const held = useContext(ReferenceReadsHeld);
  const draft = useContext(DraftNaming);
  const names = useMemo(() => new TextNames(page, draft === undefined), [draft, page, ...sources]);
  const name = useSyncExternalStore(names.subscribe, names.snapshot, names.snapshot);
  const counted = !useContext(CachedNaming);
  useEffect(() => {
    if (!held) names.hold(name, counted);
  });
  useEffect(() => {
    if (held) return;
    const unsubscribe = page.onRestart(names.restart);
    return () => {
      unsubscribe();
      names.release();
    };
  }, [held, names, page]);
  const registry = useRegistryTitles();
  return useMemo(() => ({ name, registry }), [name, registry]);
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
  // The restart waits for the passive effects, where the route before's readers let their names
  // go. A render at the new route names with the generation before it, and where the route
  // changed at default priority those effects run a task after the commit, behind the hold that
  // render queued (`TextNames`): so the page cuts no set from the commit to the restart, and no
  // read names the route before's set beside the new route's names.
  const restarting = useRef<(() => void) | undefined>(undefined);
  useLayoutEffect(() => {
    const release = page.awaitHold();
    restarting.current = release;
    return release;
  }, [page, pathname]);
  useEffect(() => {
    page.restart();
    restarting.current?.();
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
