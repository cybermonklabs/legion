/** The fixture's matcher: which entry served to one stubbed row answers one API request, or that
 *  none does, or that the row leaves it unanswered on purpose; and `createRowServer`, the fixture's
 *  whole decision for a request, which puts the matcher and the read-back guard (`readback.ts`)
 *  together.
 *
 *  Pure: it reads no file, opens no socket and imports neither Playwright nor any harness module,
 *  so the fixture in `e2e/stub/stub-test.ts` does only Playwright's part (fulfil, abort, hold,
 *  fail at teardown) and the unit test runs every rule here without a browser. */
import type { StubHttpAnswer } from "./answer";
import { inventoryById } from "./inventory";
import type { GuardRequest, ReadbackGuard } from "./readback";
import { READS_ROUTE, readsBatchedAnotherWay, requestedReads, sameReads } from "./reference-reads";
import { rowEntryIds, rowKey, rowsByKey } from "./rows";
import { type RegisteredState, statesById } from "./states";
import type {
  FixtureRowAnswers,
  FixtureServeItem,
  HttpInventoryEntry,
  InventoryEntry,
  RowSpec,
  StateRelations,
  UnansweredRoute,
} from "./types";

/** The origin a path with no origin of its own is read against. Only its path and query are
 *  ever read, so the origin a request was sent to (the stub server's, or `layout-settle.test`)
 *  never decides a match. */
const PLACEHOLDER_ORIGIN = "http://stub.invalid";

/** Parses a URL that may or may not carry an origin. */
export function requestUrl(url: string): URL {
  return new URL(url, PLACEHOLDER_ORIGIN);
}

/** A trailing slash makes a route a path prefix; the other paths are exact matches. */
export const API_REQUEST_PREFIXES: readonly string[] = ["/auth/whoami", "/api/v1/", "/api/github/"];

/** Whether a request's path, on any origin, matches an entry of `API_REQUEST_PREFIXES`. */
export function isApiRequest(url: string): boolean {
  const { pathname } = requestUrl(url);
  return API_REQUEST_PREFIXES.some((prefix) =>
    prefix.endsWith("/") ? pathname.startsWith(prefix) : pathname === prefix
  );
}

function decodeSegment(segment: string): string {
  try {
    return decodeURIComponent(segment);
  } catch {
    return segment;
  }
}

/** Matches a path (no query) against a `{param}` route template: the decoded path parameters
 *  when every literal segment agrees, else `undefined`. */
export function matchRouteTemplate(
  template: string,
  path: string
): Readonly<Record<string, string>> | undefined {
  const templateSegments = template.split("/");
  const pathSegments = path.split("/");
  if (templateSegments.length !== pathSegments.length) return undefined;
  const params: Record<string, string> = {};
  for (const [index, templateSegment] of templateSegments.entries()) {
    const pathSegment = decodeSegment(pathSegments[index] ?? "");
    if (templateSegment.startsWith("{") && templateSegment.endsWith("}")) {
      if (pathSegment === "") return undefined;
      params[templateSegment.slice(1, -1)] = pathSegment;
    } else if (templateSegment !== pathSegment) {
      return undefined;
    }
  }
  return params;
}

/** How many literal segments a template has: of two templates that match one path, the one with
 *  more is the route a router picks. */
export function literalSegments(template: string): number {
  return template.split("/").filter((segment) => !segment.startsWith("{")).length;
}

/** Whether two sets of path parameters name the same resource. */
export function sameParams(
  a: Readonly<Record<string, string>>,
  b: Readonly<Record<string, string>>
): boolean {
  const keys = Object.keys(a);
  return keys.length === Object.keys(b).length && keys.every((key) => a[key] === b[key]);
}

/** A query as one comparable string: its decoded name and value pairs, in sorted order, so
 *  `?a=1&b=2` and `?b=2&a=1` are one query. */
function canonicalQuery(pairs: Iterable<readonly [string, string]>): string {
  return JSON.stringify(
    [...pairs]
      .map(([name, value]) => [name, value] as const)
      .sort(([n1, v1], [n2, v2]) => (n1 === n2 ? v1.localeCompare(v2) : n1.localeCompare(n2)))
  );
}

function entryQuery(
  query: Readonly<Record<string, string | readonly string[]>>
): Array<readonly [string, string]> {
  const pairs: Array<readonly [string, string]> = [];
  for (const [name, value] of Object.entries(query)) {
    if (typeof value === "string") {
      pairs.push([name, value]);
    } else {
      for (const item of value) pairs.push([name, item]);
    }
  }
  return pairs;
}

/** A request the page sent, as the fixture hands it over: the method, the URL as sent (on any
 *  origin), and for a write its parsed JSON body. */
export type StubRequest = GuardRequest;

/** An entry that answers, with what the read-back guard needs of it. */
export interface AnsweredMatch {
  readonly kind: "answer";
  readonly entry: HttpInventoryEntry;
  readonly answer: StubHttpAnswer;
  /** The relations the entry's state declares for its fixed ids, which a line of the table of
   *  writes may bind a read through. */
  readonly relations: StateRelations;
}

export type MatchOutcome =
  | AnsweredMatch
  /** A held entry answers it, once the row releases that entry; the ticket names the request. */
  | { readonly kind: "held"; readonly entry: HttpInventoryEntry; readonly ticket: number }
  /** The row leaves this request unanswered on purpose: abort it and fail nothing. */
  | { readonly kind: "unanswered"; readonly declared: UnansweredRoute }
  /** No entry answers it: abort it, and fail the row at its teardown with `failure`. */
  | { readonly kind: "none"; readonly failure: string }
  /** An entry the row may not be served would answer it, or the row has no list. */
  | { readonly kind: "refused"; readonly failure: string };

export interface HeldRelease extends AnsweredMatch {
  readonly ticket: number;
}

export interface RowMatcher {
  /** `<file> › <title>`, as `rows.ts` keys a row. */
  readonly row: string;
  /** The row's resolved items, shared with its socket answerers. Resolution failures are
   *  reported by `failures()` and never leave a partial sequence. */
  readonly served: readonly FixtureServeItem[];
  match(request: StubRequest): MatchOutcome;
  /** Releases a held entry: it answers every request it held, in order (returned here), and
   *  every later one at once. Throws when the row is served no held entry of that id. */
  release(entryId: string): readonly HeldRelease[];
  /** Leaves a request unanswered on purpose, as the row's `unanswered` list does. */
  unanswered(route: UnansweredRoute): void;
  /** What fails the row at its teardown, each message once, in the order it was found. */
  failures(): readonly string[];
}

export interface RowMatcherInput {
  /** The spec file's basename under `e2e/`, as `test.info()` gives it. */
  readonly file: string;
  /** The row's exact title, tags included. */
  readonly title: string;
  /** What the row is served; by default, the entries its list names. */
  readonly served?: FixtureRowAnswers;
  readonly rows?: ReadonlyMap<string, RowSpec>;
  readonly inventory?: ReadonlyMap<string, InventoryEntry>;
  readonly states?: ReadonlyMap<string, RegisteredState>;
}

/** One served HTTP entry, resolved with its state's fixed ids. */
interface ServedHttp {
  readonly match: AnsweredMatch;
  readonly method: string;
  readonly template: string;
  readonly params: Readonly<Record<string, string>>;
  /** The canonical query, where the entry names one; a request with any query fits otherwise. */
  readonly query: string | undefined;
  /** Why the row may not be served this entry; a request it answers is refused. */
  readonly refusal: string | undefined;
}

interface Slot {
  readonly kind: "one" | "sequence" | "hold";
  readonly entries: readonly [ServedHttp, ...ServedHttp[]];
  /** Why the whole slot is refused (a list whose entries answer different requests). */
  readonly refusal: string | undefined;
  next: number;
  released: boolean;
  /** The requests a held entry holds, in order, each with the answer it gets on release. */
  waiting: { readonly ticket: number; readonly match: AnsweredMatch }[];
}

/** What `served` answers a request of `method` to `url`, or undefined where it answers none: the
 *  request must name its route and path parameters, and its query where the entry names one. An
 *  entry of the read of several records answers any batch of the reads it names, in any order,
 *  regrouped from its members (`readsBatchedAnotherWay` in `reference-reads.ts`). */
function answerFor(served: ServedHttp, method: string, url: URL): AnsweredMatch | undefined {
  if (served.method !== method.toUpperCase()) return undefined;
  const params = matchRouteTemplate(served.template, url.pathname);
  if (params === undefined || !sameParams(params, served.params)) return undefined;
  if (served.template === READS_ROUTE) {
    const reads = requestedReads(url);
    const answer =
      reads === undefined ? undefined : readsBatchedAnotherWay(served.match.answer, reads);
    return answer === undefined ? undefined : { ...served.match, answer };
  }
  if (served.query !== undefined && served.query !== canonicalQuery(url.searchParams)) {
    return undefined;
  }
  return served.match;
}

function sameRequest(a: ServedHttp, b: ServedHttp): boolean {
  return (
    a.method === b.method &&
    a.template === b.template &&
    sameParams(a.params, b.params) &&
    (a.template === READS_ROUTE ? sameReads(a.match.answer, b.match.answer) : a.query === b.query)
  );
}

export function servedItemEntries(item: FixtureServeItem): {
  readonly kind: Slot["kind"];
  readonly entries: readonly InventoryEntry[];
} {
  if ("sequence" in item) return { kind: "sequence", entries: item.sequence };
  if ("hold" in item) return { kind: "hold", entries: [item.hold] };
  return { kind: "one", entries: [item] };
}

/** The matcher of one row: the first entry served for a request's method, route template and path
 *  parameters answers it, and its query too where the entry names one; an entry of the read of
 *  several records answers any batch of the reads it names (`answerFor`); the entries of a list
 *  answer one request in order and the last repeats; a held entry answers once the row releases
 *  it. Built once per row; it never throws while matching, and what it refuses it records for the
 *  row's teardown. */
export function createRowMatcher(input: RowMatcherInput): RowMatcher {
  const rows = input.rows ?? rowsByKey;
  const inventory = input.inventory ?? inventoryById;
  const states = input.states ?? statesById;
  const key = rowKey(input.file, input.title);
  const row = rows.get(key);
  const found: string[] = [];
  const seen = new Set<string>();
  const fail = (failure: string): string => {
    if (!seen.has(failure)) {
      seen.add(failure);
      found.push(failure);
    }
    return failure;
  };

  const noList =
    row === undefined
      ? fail(
          `row ${key} has no list in e2e/stub/answers/rows/, so it is served nothing: a stubbed row is served only the entries its list names.`
        )
      : undefined;

  const listed = new Set(row === undefined ? [] : rowEntryIds(row.entries));
  const servedItems: FixtureServeItem[] = [];
  if (input.served !== undefined) {
    servedItems.push(...input.served.entries);
  } else if (row !== undefined) {
    for (const item of row.entries) {
      const ids = rowEntryIds([item]);
      const entries = ids.map((id) => {
        const entry = inventory.get(id);
        if (entry === undefined) {
          fail(
            `row ${key}: its list names ${id}, which e2e/stub/answers/inventory.ts does not hold.`
          );
        }
        return entry;
      });
      const [first, ...rest] = entries;
      if (first === undefined || entries.some((entry) => entry === undefined)) continue;
      if (typeof item === "string") servedItems.push(first);
      else if ("sequence" in item) {
        servedItems.push({ sequence: [first, ...(rest as InventoryEntry[])] });
      } else if (first.kind === "http") {
        servedItems.push({ hold: first });
      } else {
        fail(
          `row ${key}: cannot hold ${first.kind} entry ${first.id}; only HTTP entries can be held.`
        );
      }
    }
  }
  for (let i = servedItems.length - 1; i >= 0; i -= 1) {
    const item = servedItems[i];
    if (item === undefined || !("hold" in item)) continue;
    const held = servedItemEntries(item).entries[0];
    if (held !== undefined && held.kind !== "http") {
      fail(`row ${key}: cannot hold ${held.kind} entry ${held.id}; only HTTP entries can be held.`);
      servedItems.splice(i, 1);
    }
  }

  const refusalOf = (entry: InventoryEntry): string | undefined => {
    const held = inventory.get(entry.id);
    if (held === undefined) {
      return `row ${key} is served ${entry.id}, which e2e/stub/answers/inventory.ts does not hold.`;
    }
    if (held !== entry) {
      return `row ${key} is served an entry named ${entry.id} that is not the entry e2e/stub/answers/inventory.ts holds under that name.`;
    }
    if (row !== undefined && !listed.has(entry.id)) {
      return `row ${key} is served ${entry.id}, which its list in e2e/stub/answers/rows/ does not name.`;
    }
    return undefined;
  };

  const resolve = (entry: InventoryEntry): ServedHttp | undefined => {
    const refusal = refusalOf(entry);
    if (refusal !== undefined) fail(refusal);
    // Live and document entries answer sockets, not requests.
    if (entry.kind !== "http") return undefined;
    const state = states.get(entry.state);
    if (state === undefined) {
      fail(
        `row ${key} is served ${entry.id}, whose state ${entry.state} e2e/stub/answers/states.ts does not hold.`
      );
      return undefined;
    }
    const answer = entry.answer(state.fixed);
    const request = entry.request(state.fixed);
    const params = matchRouteTemplate(answer.route, request.path);
    if (params === undefined || request.method !== answer.method) {
      fail(
        `row ${key} is served ${entry.id}, whose request ${request.method} ${request.path} is not a request of its answer's route ${answer.method} ${answer.route}.`
      );
      return undefined;
    }
    return {
      match: { kind: "answer", entry, answer, relations: state.relations(state.fixed) },
      method: answer.method,
      template: answer.route,
      params,
      query: request.query === undefined ? undefined : canonicalQuery(entryQuery(request.query)),
      refusal,
    };
  };

  const slots: Slot[] = [];
  for (const item of servedItems) {
    const { kind, entries } = servedItemEntries(item);
    const resolved = entries.map(resolve);
    const [first, ...rest] = resolved;
    if (first === undefined || resolved.some((served) => served === undefined)) continue;
    const http = [first, ...(rest as ServedHttp[])] as const;
    const differs = http.find((served) => !sameRequest(served, first));
    const refusal =
      differs === undefined
        ? undefined
        : fail(
            `row ${key} is served the list [${entries.map((entry) => entry.id).join(", ")}] for one request, but ${differs.match.entry.id} answers another request than ${first.match.entry.id}.`
          );
    slots.push({ kind, entries: http, refusal, next: 0, released: false, waiting: [] });
  }

  const unanswered: UnansweredRoute[] = [
    ...(row?.unanswered ?? []),
    ...(input.served?.unanswered ?? []),
  ];
  let tickets = 0;

  return {
    row: key,
    served: servedItems,
    match(request) {
      if (noList !== undefined) return { kind: "refused", failure: noList };
      const url = requestUrl(request.url);
      for (const slot of slots) {
        if (answerFor(slot.entries[0], request.method, url) === undefined) continue;
        if (slot.refusal !== undefined) return { kind: "refused", failure: slot.refusal };
        const index = Math.min(slot.next, slot.entries.length - 1);
        const served = slot.entries[index] ?? slot.entries[0];
        if (served.refusal !== undefined) return { kind: "refused", failure: served.refusal };
        const match = answerFor(served, request.method, url);
        if (match === undefined) continue;
        if (slot.kind === "sequence") slot.next += 1;
        if (slot.kind === "hold" && !slot.released) {
          tickets += 1;
          slot.waiting.push({ ticket: tickets, match });
          return { kind: "held", entry: served.match.entry, ticket: tickets };
        }
        return match;
      }
      for (const declared of unanswered) {
        const space = declared.indexOf(" ");
        const method = declared.slice(0, space);
        const template = declared.slice(space + 1);
        if (
          method === request.method.toUpperCase() &&
          matchRouteTemplate(template, url.pathname) !== undefined
        ) {
          return { kind: "unanswered", declared };
        }
      }
      return {
        kind: "none",
        failure: fail(
          `row ${key}: ${request.method} ${request.url} has no answer: no entry the row is served answers it, and the row leaves no such request unanswered.`
        ),
      };
    },
    release(entryId) {
      const held = slots.filter(
        (slot) => slot.kind === "hold" && slot.entries[0].match.entry.id === entryId
      );
      if (held.length === 0) {
        throw new Error(`row ${key} releases ${entryId}, which it is not served held.`);
      }
      const released: HeldRelease[] = [];
      for (const slot of held) {
        slot.released = true;
        for (const { ticket, match } of slot.waiting) released.push({ ...match, ticket });
        slot.waiting = [];
      }
      return released;
    },
    unanswered(route) {
      unanswered.push(route);
    },
    failures() {
      return [...found];
    },
  };
}

/** What the fixture does with one request. */
export type RowAction =
  | { readonly action: "fulfil"; readonly answer: StubHttpAnswer }
  | { readonly action: "hold"; readonly ticket: number }
  | { readonly action: "abort" };

export interface RowServer {
  readonly row: string;
  serve(request: StubRequest): RowAction;
  /** Releases a held entry: the requests it held, each to fulfil with its answer. A request the
   *  guard refused when it came is not among them: it was aborted. */
  release(entryId: string): readonly { readonly ticket: number; readonly answer: StubHttpAnswer }[];
  unanswered(route: UnansweredRoute): void;
  /** The matcher's and the guard's failures, for the row's teardown. */
  failures(): readonly string[];
}

/** The fixture's decision for each API request of one row: the matcher picks the answer; a request
 *  no entry answers, one the row may not be served, and one the row leaves unanswered are aborted
 *  (the last failing nothing); the guard then judges a request an entry answers, and a read-back
 *  or a write the table does not name is aborted; a write is recorded for the guard when it is
 *  answered, so an aborted or unanswered write records nothing. */
export function createRowServer(matcher: RowMatcher, guard: ReadbackGuard): RowServer {
  const heldRequests = new Map<number, StubRequest>();
  return {
    row: matcher.row,
    serve(request) {
      const outcome = matcher.match(request);
      if (outcome.kind !== "answer" && outcome.kind !== "held") return { action: "abort" };
      if (guard.judge(request).kind === "refuse") return { action: "abort" };
      if (outcome.kind === "held") {
        heldRequests.set(outcome.ticket, request);
        return { action: "hold", ticket: outcome.ticket };
      }
      guard.answered(request, outcome.answer, outcome.relations);
      return { action: "fulfil", answer: outcome.answer };
    },
    release(entryId) {
      const fulfilled: { ticket: number; answer: StubHttpAnswer }[] = [];
      for (const held of matcher.release(entryId)) {
        const request = heldRequests.get(held.ticket);
        if (request === undefined) continue;
        heldRequests.delete(held.ticket);
        guard.answered(request, held.answer, held.relations);
        fulfilled.push({ ticket: held.ticket, answer: held.answer });
      }
      return fulfilled;
    },
    unanswered(route) {
      matcher.unanswered(route);
    },
    failures() {
      return [...matcher.failures(), ...guard.failures()];
    },
  };
}
