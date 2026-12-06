/** Shared inventory, state, row and fixture types for `e2e/stub/answers/` (plan D4, D5, D6).
 *
 *  Every harness import here is `import type` only, so this module (and `answers/index.ts`) pulls
 *  in neither Playwright nor any harness code at runtime. */
import type { LiveSubscribe } from "@legion/contracts";

import type * as AgentsHelpers from "../../agents";
import type * as ApiHelpers from "../../api";
import type * as DecisionBodyHelpers from "../../decision-bodies";
import type * as FakeBrokerHelpers from "../../fake-broker-helpers";
import type * as FakeEmbedderHelpers from "../../fake-embedder-helpers";
import type * as FakeGithubHelpers from "../../fake-github-helpers";
import type * as InboxThreadHelpers from "../../inbox-threads";
import type * as LayoutSeedHelpers from "../../layout-seed";
import type * as ReviewSeedHelpers from "../../review-seed";
import type * as SeedHelpers from "../../seed";
import type { StubDocAnswer, StubHttpAnswer, StubLiveAnswer } from "./answer";
import type { AnswerRoute, HttpMethod } from "./contract";

/** Harness helper namespaces passed into each state's `make` by `values.ts`. */
export interface StateHarness {
  readonly api: typeof ApiHelpers;
  readonly seed: typeof SeedHelpers;
  readonly agents: typeof AgentsHelpers;
  readonly decisionBodies: typeof DecisionBodyHelpers;
  readonly reviewSeed: typeof ReviewSeedHelpers;
  readonly layoutSeed: typeof LayoutSeedHelpers;
  readonly inboxThreads: typeof InboxThreadHelpers;
  readonly fakeGithub: typeof FakeGithubHelpers;
  readonly fakeBroker: typeof FakeBrokerHelpers;
  readonly fakeEmbedder: typeof FakeEmbedderHelpers;
}

/** Named ids of one state (issue keys, artifact UUIDs, block ids, logins, ...). */
export type IdMap = Readonly<Record<string, string>>;

/** Relations a state's seed creates that `writes.ts` lines bind through (D5, D7). */
export interface StateRelations {
  /** For each child issue key in the state, its ancestor issue keys from direct parent up to
   *  root, whose `children[].active_at` rolls up its subtree. */
  readonly ancestors?: Readonly<Record<string, readonly string[]>>;
}

export interface StateDefinition<Ids extends IdMap = IdMap, Scene = unknown> {
  readonly id: string;
  /** Deterministic ids served to the browser so every row's scene needs no recording. */
  readonly fixed: Ids;
  // `relations` and `scene` are methods, whose parameter TypeScript compares both ways, so a
  // state typed by its own ids is still a `RegisteredState` that `states.ts` and the cores take.
  /** Relations built from an id map (fixed ids in the browser, real ids in the value test). */
  relations(ids: Ids): StateRelations;
  /** The `scene` handed to spec rows, derived from an id map. */
  scene(ids: Ids): Scene;
  /** Builds this state on the real server and returns its server-minted id map. */
  readonly make: (harness: StateHarness) => Promise<Ids>;
}

/** Helper for defining a typed state whose `relations` defaults to `{}` when omitted. `Ids` is not
 *  `const`: a state's `make` answers the ids the real server minted, which are strings, not the
 *  literals of `fixed`. */
export function defineState<Ids extends IdMap, Scene>(def: {
  readonly id: string;
  readonly fixed: Ids;
  readonly relations?: (ids: Ids) => StateRelations;
  readonly scene: (ids: Ids) => Scene;
  readonly make: (harness: StateHarness) => Promise<Ids>;
}): StateDefinition<Ids, Scene> {
  return {
    id: def.id,
    fixed: def.fixed,
    relations: def.relations ?? (() => ({})),
    scene: def.scene,
    make: def.make,
  };
}

/** Comparison kinds for JSON bodies and socket frames (D4). */
export type JsonCompareKind = "value" | "length" | "present" | "type";

/** One comparison carried on an inventory entry (D4). */
export type AnswerComparison =
  | { readonly kind: JsonCompareKind; readonly pointer: string }
  | { readonly kind: "bytes" }
  | { readonly kind: "empty" };

/** Caller identity used by the value test when replaying an entry's request on the real server. */
export type RequestPrincipal =
  | { readonly kind: "user"; readonly login: string }
  | { readonly kind: "loggedOutUser"; readonly login: string }
  | { readonly kind: "agent"; readonly session?: string }
  | { readonly kind: "anonymous" };

export interface HttpEntryRequest {
  readonly method: HttpMethod;
  /** Concrete path with path parameters filled in, e.g. `/api/v1/issues/CORE-1`. */
  readonly path: string;
  /** Optional query parameters sent with the request. */
  readonly query?: Readonly<Record<string, string | readonly string[]>>;
  /** Optional JSON request body for non-GET writes. */
  readonly body?: unknown;
  /** Who sends the request on the real server. */
  readonly principal: RequestPrincipal;
  /** Extra headers beyond the dashboard defaults (`Dispatch-Trees: 1` and dashboard `Origin`). */
  readonly headers?: Readonly<Record<string, string>>;
}

export interface LiveEntryRequest {
  readonly subscribe: LiveSubscribe;
  readonly principal: RequestPrincipal;
}

export interface DocEntryRequest {
  readonly artifactId: string;
  readonly principal: RequestPrincipal;
}

interface InventoryEntryBase {
  readonly id: string;
  readonly compare: readonly [AnswerComparison, ...AnswerComparison[]];
  readonly minted: readonly string[];
  readonly state: string;
}

export interface HttpInventoryEntry<
  Ids extends IdMap = IdMap,
  A extends StubHttpAnswer = StubHttpAnswer,
> extends InventoryEntryBase {
  readonly kind: "http";
  /** Fields answered anew on each request, with no stored state (a read's own timing).
   *  The row check and table proof do not count changes under these JSON pointers. */
  readonly varies?: readonly string[];
  readonly answer: (ids: Ids) => A;
  readonly request: (ids: Ids) => HttpEntryRequest;
}

export interface LiveInventoryEntry<Ids extends IdMap = IdMap> extends InventoryEntryBase {
  readonly kind: "live";
  readonly answer: (ids: Ids) => StubLiveAnswer;
  readonly request: (ids: Ids) => LiveEntryRequest;
}

export interface DocInventoryEntry<Ids extends IdMap = IdMap> extends InventoryEntryBase {
  readonly kind: "doc";
  readonly answer: (ids: Ids) => StubDocAnswer;
  readonly request: (ids: Ids) => DocEntryRequest;
}

export type InventoryEntry<Ids extends IdMap = IdMap> =
  | HttpInventoryEntry<Ids>
  | LiveInventoryEntry<Ids>
  | DocInventoryEntry<Ids>;

/** Defines an `http` inventory entry bound to `state` with full typing on `ids`, widened cleanly
 *  for storage in `inventory.ts`. */
export function defineHttpEntry<Ids extends IdMap, Scene, A extends StubHttpAnswer>(
  state: StateDefinition<Ids, Scene>,
  def: {
    readonly id: string;
    readonly answer: (ids: Ids) => A;
    readonly compare: readonly [AnswerComparison, ...AnswerComparison[]];
    readonly minted: readonly string[];
    readonly varies?: readonly string[];
    readonly request: (ids: Ids) => HttpEntryRequest;
  }
): HttpInventoryEntry<IdMap, A> {
  return {
    id: def.id,
    kind: "http",
    state: state.id,
    compare: def.compare,
    minted: def.minted,
    varies: def.varies,
    answer: (ids) => def.answer(ids as Ids),
    request: (ids) => def.request(ids as Ids),
  };
}

/** Defines a `live` inventory entry bound to `state`. */
export function defineLiveEntry<Ids extends IdMap, Scene>(
  state: StateDefinition<Ids, Scene>,
  def: {
    readonly id: string;
    readonly answer: (ids: Ids) => StubLiveAnswer;
    readonly compare: readonly [AnswerComparison, ...AnswerComparison[]];
    readonly minted: readonly string[];
    readonly request: (ids: Ids) => LiveEntryRequest;
  }
): LiveInventoryEntry<IdMap> {
  return {
    id: def.id,
    kind: "live",
    state: state.id,
    compare: def.compare,
    minted: def.minted,
    answer: (ids) => def.answer(ids as Ids),
    request: (ids) => def.request(ids as Ids),
  };
}

/** Defines a `doc` inventory entry bound to `state`. */
export function defineDocEntry<Ids extends IdMap, Scene>(
  state: StateDefinition<Ids, Scene>,
  def: {
    readonly id: string;
    readonly answer: (ids: Ids) => StubDocAnswer;
    readonly compare: readonly [AnswerComparison, ...AnswerComparison[]];
    readonly minted: readonly string[];
    readonly request: (ids: Ids) => DocEntryRequest;
  }
): DocInventoryEntry<IdMap> {
  return {
    id: def.id,
    kind: "doc",
    state: state.id,
    compare: def.compare,
    minted: def.minted,
    answer: (ids) => def.answer(ids as Ids),
    request: (ids) => def.request(ids as Ids),
  };
}

/** `items` by `keyOf`, refusing two items of one key with `Duplicate <what>: <key>`, so the
 *  inventory's, the rows' and the states' indexes keep no item in place of another. */
export function uniqueIndex<T>(
  items: readonly T[],
  keyOf: (item: T) => string,
  what: string
): ReadonlyMap<string, T> {
  const index = new Map<string, T>();
  for (const item of items) {
    const key = keyOf(item);
    if (index.has(key)) throw new Error(`Duplicate ${what}: ${key}`);
    index.set(key, item);
  }
  return index;
}

/** One item in a row's entry list (`rows/<family>.ts`): a single entry id, an ordered sequence of
 *  entry ids for one request (the last repeats), or a held HTTP entry id the row releases explicitly. */
export type RowEntryItem =
  | string
  | { readonly sequence: readonly [string, ...string[]] }
  | { readonly hold: string };

/** A `<METHOD> <route>` pair a row deliberately leaves unanswered (D6). */
export type UnansweredRoute = `${HttpMethod} ${AnswerRoute}`;

/** Data description of one stubbed row's answers in `rows/<family>.ts` (D4). */
export interface RowSpec {
  /** Spec file basename under `e2e/`, e.g. `"smoke.stub.e2e.ts"`. */
  readonly file: string;
  /** Exact Playwright test title, tags included. */
  readonly title: string;
  /** State id whose `scene(state.fixed)` is supplied to the row. */
  readonly state: string;
  /** Inventory entries served to this row. */
  readonly entries: readonly RowEntryItem[];
  /** Requests this row leaves unanswered on purpose. */
  readonly unanswered?: readonly UnansweredRoute[];
}

/** One resolved item accepted by the stub fixture: an inventory entry (whose `answer` returns a
 *  branded `StubAnswer`), an ordered sequence of entries, or a held HTTP entry. */
export type FixtureServeItem =
  | InventoryEntry
  | { readonly sequence: readonly [InventoryEntry, ...InventoryEntry[]] }
  | { readonly hold: HttpInventoryEntry };

/** What the stub fixture takes for what a row is served (D4, D6). */
export interface FixtureRowAnswers {
  readonly entries: readonly FixtureServeItem[];
  readonly unanswered?: readonly UnansweredRoute[];
}
