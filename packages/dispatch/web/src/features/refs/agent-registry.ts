import type { AgentsLiveBody } from "@legion/contracts";
import { KNOWN_SESSIONS_MAX } from "@legion/contracts/dispatch-api-constants";
import { referenceTargetFits } from "@legion/contracts/dispatch-text-rules";
import {
  hashKey,
  type Query,
  type QueryCache,
  type QueryClient,
  type QueryKey,
  type QueryStatus,
  useQueries,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { createContext, useContext, useEffect, useMemo, useRef, useSyncExternalStore } from "react";
import { useLocation } from "react-router-dom";

import { AGENT_LIST_REFILLING, ApiError, api, isAgentListRefilling } from "../../api/client";
import { type LiveList, listViewQuery, projectedReadQuery } from "../../api/live-list-projection";
import type { Agent, AgentStateRow } from "../../api/types";
import { ORDERS } from "../delivery/lib/applyDelta";
import { partyOfAddress, sessionOfAddress } from "./party-mention";
import { roleHolders } from "./role-holders";

/**
 * The agent registry as every surface reads it: the sessions the Envoy listener lists, as of
 * Dispatch's copy of its list, from the `agents` views of the page's live socket (INFRA-7334).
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
 * While a full-list view is open, names use its answer immediately, as before the cutover, so a
 * seeded draft can choose its delivery mode before its naming debounce settles; the chunks' views
 * are let go meanwhile, and each resumes with the cursor it left when the full-list view closes,
 * so Dispatch answers one delta of what changed (dispatch://INFRA-7334/comment/6bd2e6bd-fe08-4960-a2e1-4b0708c3d75c).
 *
 * A view whose access rule withheld a session of its scope says so (`complete` false), and a
 * session it does not list then reads `unknown`, never not running. So does a session the view of
 * every session does not list once that view is cut at its bound (its `total` past its rows): the
 * session may be past the cut. A view whose listener did not answer keeps its rows and says why
 * (`listener`), and its read fails as the route fails then: 503 `ENVOY_REFILLING`, or the listener
 * unavailable. A process of an older build refuses the views, and each then reads its route once
 * for each run of refusals - the states read for a chunk and for a session's page, the full list
 * for every session (`api/live-list-projection.ts`).
 */

/** A session's running state, from the registry only. `running`: listed by the latest answer
 *  naming it, with the listener calling it live. `unresponsive`: listed, but past the listener's
 *  live window and inside its gone horizon - it has missed heartbeats, it has not ended, and it
 *  keeps its roles and claims (dispatch://INFRA-392). `not-running`: the latest answer naming it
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

/** Roster reads keep their route's array shape. Completeness belongs to that answer, not to a
 *  row: a missing session is unknown when the answer withheld any session, or held fewer rows than
 *  its view counts (`readOf`). */
type AgentsRead<Row> = readonly Row[];
const completeness = new WeakMap<readonly unknown[], boolean>();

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
function readOf<Row>(body: AgentsLiveBody, agents: readonly Row[]): AgentsRead<Row> {
  if (body.listener === "refilling") {
    throw new ApiError(503, { code: "ENVOY_REFILLING", error: AGENT_LIST_REFILLING });
  }
  if (body.listener === "unreachable") {
    throw new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "Envoy listener unreachable" });
  }
  const whole = body.complete && body.total <= body.agents.length;
  const complete = completeness.get(agents);
  const answer = complete === undefined || complete === whole ? agents : [...agents];
  completeness.set(answer, whole);
  return answer;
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
    rowsOf: (read) => read,
    fallback: () => api.listAgentStates(sessions, roles),
    structuralSharing: false,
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
  rowsOf: (read) => read,
  fallback: async () => (await api.listAgents()).map(seenRowOf),
  structuralSharing: false,
};

/** The read of every session's full row (`useAgentRows`). */
export const agentsQuery = () => projectedReadQuery(seenAgentsList);

/** The view of every session without `seen`: the state rows alone, read from `GET /api/v1/agents`
 *  after a refusal. The route orders its rows by seen time, so they are sorted into the view's
 *  order, by session id. */
const stateRowsList: LiveList<"agents", AgentsRead<AgentStateRow>> = {
  view: { kind: "agents", all: true },
  list: "agents",
  bodyQuery: { queryKey: ["live", "agents", "all"] },
  readQuery: { queryKey: ["agent-states", "all"] },
  toRead: readOf,
  rowsOf: (read) => read,
  fallback: async () => (await api.listAgents()).map(stateRowOf).sort(ORDERS.agents),
  structuralSharing: false,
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
    rowsOf: (read) => read,
    fallback: () => api.listAgentStates([sessionId], []),
    structuralSharing: false,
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

/** Whether `data` is a roster read's answer (`AgentsRead`). */
function isAgentsRead(data: unknown): data is AgentsRead<AgentStateRow> {
  return Array.isArray(data);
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

/** Whether any full-list reader holds a view. Names already in that view can use its rows
 *  immediately, including a newly seeded draft before its naming debounce settles. */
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
  /** The rows of the latest answer naming the value, kept through a later failure, so a session's
   *  title goes on naming it. */
  readonly rows: readonly AgentStateRow[] | undefined;
  /** Whether the view of those rows withheld no session of its scope (`complete`). */
  readonly complete: boolean;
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
        const row = registeredAgent(entry.rows, sessionId);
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

  /** An answer naming `values` listed `read`. A value whose entry is current, with no failure,
   *  keeps that entry while the answer's row of it is the same field by field and the view's
   *  word on what it withheld stands: every reader of an entry reads only the value's own row
   *  (`valueRow`), so it has nothing new to draw. */
  answered(values: readonly string[], read: AgentsRead<AgentStateRow>): void {
    const rows = read;
    const complete = completeness.get(rows) !== false;
    this.#settle(values, (previous, value) =>
      previous?.current === true &&
      previous.failure === undefined &&
      previous.complete === complete &&
      (previous.rows === rows ||
        sameStateRow(valueRow(previous.rows, value), valueRow(rows, value)))
        ? previous
        : { complete, current: true, failure: undefined, rows }
    );
  }

  failed(values: readonly string[], failure: Error): void {
    this.#settle(values, (previous) =>
      previous !== undefined && !previous.current && previous.failure === failure
        ? previous
        : {
            complete: previous?.complete ?? true,
            current: false,
            failure,
            rows: previous?.rows,
          }
    );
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
  if (settled === "success" && isAgentsRead(query.state.data)) {
    registry.ledger.answered(values, query.state.data);
  } else if (settled === "error" && query.state.error !== null) {
    registry.ledger.failed(values, query.state.error);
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
    if (isAgentsRead(query.state.data)) settleQuery(made, query, "success");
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

/** Which view of every session a reader on the page holds open, if any - the one with `seen`
 *  first. While one is, names read from it, and the chunks' views are let go, to resume with
 *  their cursors when it closes (`LiveSocket.subscribeList`'s `slot`). */
function useOpenFullList(page: RegistryPage): "seen" | "states" | undefined {
  const seen = useSyncExternalStore(page.fullSeen.subscribe, page.fullSeen.any, page.fullSeen.any);
  const states = useSyncExternalStore(
    page.fullStates.subscribe,
    page.fullStates.any,
    page.fullStates.any
  );
  return seen ? "seen" : states ? "states" : undefined;
}

/** Reads the chunks holding `values` while `enabled`: each chunk's first answer, from its view,
 *  which the read subscribes where the shell does not hold it yet. What they answer is read from
 *  the client's `StatesLedger`, not from these observers, so they draw nothing themselves; a read
 *  that failed is not answered again as a reader mounts, since after a refusal its answer is the
 *  route's. */
function useStatesReads(page: RegistryPage, values: readonly string[], enabled: boolean): void {
  const chunksOf = () => page.chunksOf(values);
  const chunks = useSyncExternalStore(page.subscribe, chunksOf, chunksOf);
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
   *  it counts: while one did not, a session it does not list is `unknown`, and a view says
   *  nothing of who is absent. */
  readonly complete: boolean;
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

/** An open full-list view already answers every named session. Keep that source available to
 *  drafts immediately; their debounced names still join the scoped set for when it closes. */
function listRegistry(agents: readonly AgentRow[] | undefined, settled: Settled): AgentRegistry {
  const rows = agents ?? EMPTY_AGENTS;
  const complete = completeness.get(rows) !== false;
  const lookup = registryLookup(rows);
  return {
    complete,
    failure: settled.isError ? settled.failure : undefined,
    isError: settled.isError,
    known: settled.current,
    lastSeen: (sessionId) => lookup.byId.get(sessionId)?.last_seen ?? undefined,
    refilling: settled.refilling,
    rows: agents,
    state: (sessionId) => {
      if (!settled.current) return "unknown";
      const row = lookup.byId.get(sessionId);
      return row === undefined ? (complete ? "not-running" : "unknown") : rowState(row);
    },
    title: (sessionId) => registeredTitle(agents, sessionId),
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
    if (entry?.complete === false) complete = false;
    failure ??= entry?.failure;
    if (entry?.rows === undefined) continue;
    answered = true;
    const row = valueRow(entry.rows, value);
    if (row !== undefined && !listed.has(row.session_id)) {
      listed.add(row.session_id);
      rows.push(row);
    }
  }
  const isError = failure !== undefined;
  return {
    complete,
    failure,
    isError,
    known,
    lastSeen: (sessionId) =>
      registeredAgent(states.session(sessionId)?.rows, sessionId)?.last_seen ?? undefined,
    refilling: isError && isAgentListRefilling(failure),
    rows: answered ? rows : undefined,
    state: (sessionId) => {
      const entry = states.session(sessionId);
      if (entry?.current !== true) return "unknown";
      const row = registeredAgent(entry.rows, sessionId);
      if (row !== undefined) return rowState(row);
      return entry.complete ? "not-running" : "unknown";
    },
    title: (sessionId) => registeredTitle(states.session(sessionId)?.rows, sessionId),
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
 * states stay `unknown` until an answer naming them lands. An open full-list view can answer
 * names immediately, including a draft whose names have not settled into its scoped set yet.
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
  useRegistryNaming(page, values, enabled, naming.keep ?? !draft);
  const full = useOpenFullList(page);
  useStatesReads(page, values, enabled && full === undefined);
  const states = useSyncExternalStore(ledger.subscribe, ledger.snapshot, ledger.snapshot);
  const seen = useQuery({ ...agentsQuery(), enabled: false });
  const all = useQuery({ ...projectedReadQuery(stateRowsList), enabled: false });
  const source = full === "seen" ? seen : full === "states" ? all : undefined;
  const data = source?.data;
  const { current, failure, isError, refilling } = listSettled(
    client,
    full === "seen" ? seenAgentsList.readQuery.queryKey : stateRowsList.readQuery.queryKey,
    {
      error: source?.error ?? null,
      errorUpdateCount: source?.errorUpdateCount ?? 0,
      status: source?.status ?? "pending",
    }
  );
  const fromList = source !== undefined && (data !== undefined || isError);
  return useMemo(
    () =>
      fromList
        ? listRegistry(data, { current, failure, isError, refilling })
        : statesRegistry(states, values),
    [current, data, failure, fromList, isError, refilling, states, values]
  );
}

/** One of the registry's lists as a view takes it: the rows of the last successful answer through
 *  a failed one, so a view need not unmount what it shows. Those rows are that answer's word: a
 *  failed answer brings no list, so it neither ends a fact read from them nor starts one. A claim
 *  that an agent is gone (ended, offline, not matching, missing a capability, holding a lapsed
 *  claim) starts only from a `current` list - its latest answer succeeded, and its view withheld
 *  no session of its scope. `complete` is that last word alone, whether the answer of those rows
 *  withheld none, which stands through a failed answer as the rows do. `refilling` is the failed
 *  answer's reason when the listener is refilling its list (`isAgentListRefilling`), which a view
 *  says in place of an unreachable listener. `isPending` holds only until a first answer settles,
 *  and a failure - `isError`, `error` and `refilling` - stands through every later answer until
 *  one succeeds. */
export interface AgentList<Row> {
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

/** `list`'s view, held while the caller is mounted and `enabled`, and the read it lands in, as a
 *  list. */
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
  const agents: readonly Row[] = data ?? EMPTY_AGENTS;
  const complete = completeness.get(agents) !== false;
  // What the answers last settled, rather than what an answer is doing now (`listSettled`): a
  // view that read a list gone back to pending as no answer yet would put its loading state in
  // place of the failure it said, and say the failure again when the answer lands on it.
  const { current, failure, isError, refilling } = listSettled(client, list.readQuery.queryKey, {
    error,
    errorUpdateCount,
    status,
  });
  return useMemo(
    () => ({
      agents,
      complete,
      current: current && complete,
      error: failureText(isError, failure),
      isError,
      isPending: !current && !isError,
      refilling,
    }),
    [agents, complete, current, failure, isError, refilling]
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
 * The titles the current source lists - an open full-list view, else the chunks' last answers -
 * and `name`, which puts a
 * session a text resolves into the page's set (held there as `DraftNaming` says): collected while
 * rendering and registered after the commit, so a session a page names only in text keeps its
 * current title. It reads nothing itself and is no states reader: the chunk that holds the name
 * is held with the page's other names, so a session named only in text is read only while a states
 * reader is mounted on the page (a name's `AgentName`, a claim chip, a reference), for which the
 * shell holds the chunks' views.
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
  useEffect(() => {
    names.hold(page, keep);
  });
  useEffect(() => () => names.release(), [names, page]);
  const full = useOpenFullList(page);
  const seen = useQuery({ ...agentsQuery(), enabled: false }).data;
  const all = useQuery({ ...projectedReadQuery(stateRowsList), enabled: false }).data;
  const listed = full === "seen" ? seen : full === "states" ? all : undefined;
  const states = useSyncExternalStore(ledger.subscribe, ledger.snapshot, ledger.snapshot);
  const registry = useMemo(
    () =>
      listed === undefined
        ? {
            title: (sessionId: string) =>
              registeredTitle(states.session(sessionId)?.rows, sessionId),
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
  const full = useOpenFullList(page);
  const scoped = states && full === undefined;
  // Only an observer holds a view, a disabled one too, so a page with no states reader observes
  // none, and a page whose names an open view of every session answers holds no chunk's view:
  // the socket keeps each chunk's cursor by its slot, and the view resumes from it once held again.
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
