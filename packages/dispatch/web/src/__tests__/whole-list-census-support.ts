/**
 * What the two whole-list censuses share: the client's (`web/src/__tests__/client.test.ts`,
 * `WHOLE_LIST_CENSUS`) and the browser-test driver's (`e2e/__tests__/driver-whole-lists.test.ts`,
 * `DRIVER_WHOLE_LIST_CENSUS`). Each census keeps its own table - the reads it names and why each
 * is read as it is - and its own way of calling a read; the Dispatch they put a read to, the
 * scripts of pages it answers, what each class of read must send for each script, and what a
 * census entry must say of its read are here, so that the two judge a read alike.
 *
 * The census's Dispatch answers each GET of a list route of the `/api/v2` document (read from the
 * contracts package's committed copy, so a route the document gains or loses is in the census as
 * it stands) with a page of one row, as a script says (`censusAnswer`), and every other request
 * `{}`. A read is held to what its class sends of `offset`, `as_of` and `after` page by page
 * (`expectedSent`).
 */
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import type { InstantRead, WholeListHow } from "../api/whole-list";

/** How a whole-list read keeps its rows (`WholeListHow` in `api/whole-list.ts`). */
type CensusHow = WholeListHow<unknown>["how"];

/** What a census says of one read of a whole list: whether its list can change while its pages
 *  are read, and why - the route's order and filters, from its OpenAPI description or handler -
 *  and how the read meets that (`how`). */
export interface CensusEntry {
  readonly changes: boolean;
  readonly how: CensusHow;
  readonly why: string;
}

/** The members of `dispatch-openapi-v2.json` that a census reads of each route's GET: its query
 *  parameters, and the schema of its `200` answer, a `$ref` into `components.schemas` or the
 *  schema itself. */
interface OpenApiSchema {
  $ref?: string;
  anyOf?: OpenApiSchema[];
  items?: OpenApiSchema;
  properties?: Record<string, OpenApiSchema>;
}

interface OpenApiDocument {
  components: { schemas: Record<string, OpenApiSchema> };
  paths: Record<
    string,
    {
      get?: {
        description?: string;
        parameters?: { name: string }[];
        responses?: Record<string, { content?: Record<string, { schema?: OpenApiSchema }> }>;
      };
    }
  >;
}

/** One GET route of the `/api/v2` document: its path pattern, split into its segments, whether it
 *  is a list route, an operation whose `200` answer holds `items` and `limit` - the page `/api/v2`
 *  answers a list with - whether its query declares `as_of`, the cut it answers a read at, the
 *  members its description says a cut can leave out, each as the JSON Pointer the answer names it
 *  by in `Dispatch-As-Of-Absent`, and whether a row of its list holds a member, named by its path
 *  from the row (`holdsMember`). */
export interface ReadRoute {
  asOf: boolean;
  holdsMember: (path: string) => boolean;
  leftOut: string[];
  list: boolean;
  route: string;
  segments: string[];
}

/** The members a route's description says its answer can leave out at a cut, as the JSON Pointers
 *  the answer names them by: the list after "can leave out these members, because the records at
 *  the cut do not give them:", none for a route whose description holds no such sentence. */
function leftOutAtACut(description: string): string[] {
  const sentence =
    /can leave out these members, because the records at the cut do not give them: (.*?)\. The answer names each member/u.exec(
      description.replace(/\s+/gu, " ")
    );
  return sentence === null ? [] : (sentence[1] ?? "").split(", ");
}

let routesOfTheDocument: readonly ReadRoute[] | undefined;

/** Every GET route of the `/api/v2` document, read once for the file that asks: the document is
 *  1.5 MB, and a census reads the routes in each of its tests. */
export function v2ReadRoutes(): readonly ReadRoute[] {
  routesOfTheDocument ??= readRoutes();
  return routesOfTheDocument;
}

function readRoutes(): ReadRoute[] {
  const document = JSON.parse(
    readFileSync(
      fileURLToPath(
        new URL("../../../../contracts/schemas/dispatch-openapi-v2.json", import.meta.url)
      ),
      "utf8"
    )
  ) as OpenApiDocument;
  const resolved = (schema: OpenApiSchema | undefined): OpenApiSchema | undefined =>
    schema?.$ref === undefined
      ? schema
      : resolved(document.components.schemas[schema.$ref.replace("#/components/schemas/", "")]);
  return Object.entries(document.paths).flatMap(([route, operations]) => {
    if (operations.get === undefined) return [];
    const answer = operations.get.responses?.["200"]?.content?.["application/json"]?.schema;
    const properties = resolved(answer)?.properties ?? {};
    const list = "items" in properties && "limit" in properties;
    const row = resolved(resolved(properties.items)?.items);
    return [
      {
        asOf: (operations.get.parameters ?? []).some(({ name }) => name === "as_of"),
        holdsMember: (path) =>
          path.split("/").reduce<OpenApiSchema | undefined>((schema, segment) => {
            const shapes = [resolved(schema), ...(resolved(schema)?.anyOf ?? []).map(resolved)];
            for (const shape of shapes) {
              const member = segment === "*" ? shape?.items : shape?.properties?.[segment];
              if (member !== undefined) return resolved(member);
            }
            return undefined;
          }, row) !== undefined,
        leftOut: leftOutAtACut(operations.get.description ?? ""),
        list,
        route,
        segments: route.split("/"),
      },
    ];
  });
}

/** The route of `routes` that `pathname` is an instance of, a `{name}` segment taking any one
 *  segment, or undefined where none is. Where two match, the one with more literal segments wins,
 *  so a path is read as the more specific route's. */
export function routeOf(routes: readonly ReadRoute[], pathname: string): ReadRoute | undefined {
  const wanted = pathname.split("/");
  let best: ReadRoute | undefined;
  let bestLiterals = -1;
  for (const held of routes) {
    if (held.segments.length !== wanted.length) continue;
    let literals = 0;
    const matches = held.segments.every((segment, index) => {
      if (segment.startsWith("{") && segment.endsWith("}")) return true;
      literals += 1;
      return segment === wanted[index];
    });
    if (matches && literals > bestLiterals) {
      best = held;
      bestLiterals = literals;
    }
  }
  return best;
}

/** How many rows the census's Dispatch holds on every list route: it answers them a page of one
 *  row at a time, so a read that holds every row has asked for two pages. */
export const WHOLE_LIST_TOTAL = 2;

/** The rows an answer holds, as a census counts them: an array's length, or the length of the
 *  `items` array of an object that holds one. Anything else - one row picked out of a list, rows
 *  keyed by id, nothing at all - holds no rows a census can count: undefined. */
function rowsIn(answer: unknown): number | undefined {
  if (Array.isArray(answer)) return answer.length;
  const items = typeof answer === "object" && answer !== null ? Reflect.get(answer, "items") : null;
  return Array.isArray(items) ? items.length : undefined;
}

/** What a call of a read settled with: its value, what it threw, or (for a census that gives a call
 *  a time to settle in) that it was still out. */
export type Settled = { value: unknown } | { error: unknown } | { out: true };

/**
 * What a call that sent `reads` (its GET requests) and settled with `settled` says of whether it
 * read every row of the lists it read, as each census asks of the whole of its reads: no GET to an
 * `/api/v1` path, and, for a read of a list route that is not one a caller pages by design
 * (`pagedByDesign`), an answer that holds every row the census's Dispatch holds (`rowsIn`). A
 * call that threw, that was still out, or whose answer holds no rows `rowsIn` can count is judged
 * by the requests it made instead: it read the whole of each list it read when it asked that
 * list's path for its page at `offset` 1 too.
 */
export function everyRowProblems(
  name: string,
  reads: readonly URL[],
  routes: readonly ReadRoute[],
  settled: Settled,
  pagedByDesign: boolean
): string[] {
  const problems: string[] = [];
  /** The list route `pathname` reads, or undefined where it reads none. */
  const listOf = (pathname: string) => {
    const read = routeOf(routes, pathname);
    return read?.list === true ? read.route : undefined;
  };
  for (const { pathname } of reads) {
    if (/^\/api\/v1(\/|$)/u.test(pathname)) {
      problems.push(`${name}: GET ${pathname} reads /api/v1`);
    }
  }
  const lists = reads.filter(({ pathname }) => listOf(pathname) !== undefined);
  if (lists.length === 0 || pagedByDesign) return problems;
  const read = [...new Set(lists.map(({ pathname }) => listOf(pathname)))].join(", ");
  const rows = "value" in settled ? rowsIn(settled.value) : undefined;
  if (rows !== undefined) {
    if (rows < WHOLE_LIST_TOTAL) {
      problems.push(`${name}: answered ${rows} of the ${WHOLE_LIST_TOTAL} rows of ${read}`);
    }
    return problems;
  }
  const firstPageOnly = lists.some(
    ({ pathname }) =>
      !lists.some((page) => page.pathname === pathname && page.searchParams.get("offset") === "1")
  );
  if (firstPageOnly) {
    const outcome =
      "error" in settled
        ? `threw ${String(settled.error)}`
        : "out" in settled
          ? "had not settled in time"
          : "answered no rows to count";
    problems.push(`${name}: read the first page of ${read} alone, and ${outcome}`);
  }
  return problems;
}

/** What the census's Dispatch answers of one page of a list route: the rows it holds (a number
 *  `n` is `censusRow(n)`, any other value is the row itself), the `limit` and the `total` it
 *  states and, on a route that takes `as_of`, the instant it names in `Dispatch-As-Of` (`named`:
 *  the cut a read at one names, else `INSTANT`, and `null` for an answer that names none) and the
 *  members it names in `Dispatch-As-Of-Absent` (`absent`). A page the route refuses carries the
 *  code of its `400` and, for `QUERY_KEY_UNKNOWN`, the query key it names (`refusedKey`, the `key`
 *  member of that answer's body). */
export interface ScriptedPage {
  readonly absent?: readonly string[];
  readonly limit: number;
  readonly named?: string | null;
  readonly refusal?: string;
  readonly refusedKey?: string;
  readonly rows: readonly (number | object)[];
  readonly total: number | null;
}

/** One request for a page of a list route, as the census's Dispatch reads it: which read of the
 *  list it is (`pass`: how many first pages of that path it has answered, an `after` page not a
 *  first), and the `offset`, `as_of` and `after` the request sent. */
export interface ScriptedRequest {
  readonly after: string | null;
  readonly asOf: string | null;
  readonly offset: number;
  readonly pass: number;
}

export type PageScript = (request: ScriptedRequest) => ScriptedPage;

/** The instant the census's Dispatch names in `Dispatch-As-Of` on each answer at the present of a
 *  route that takes `as_of`. */
const INSTANT = "2026-12-01T05:00:00.123456Z";

/** The origin a census resolves the paths its reads send against. */
export const CENSUS_ORIGIN = "http://dispatch.invalid";

/** One row of the census's Dispatch, number `n`: every member a read goes by to key a row, each
 *  holding the row's own name, so a method's key finds its member whichever list it reads, and
 *  `last_seen` `n`, which the agents list is sorted by. */
function censusRow(n: number) {
  const name = `row-${n}`;
  return {
    actor: { id: name, kind: "person" },
    asserted: true,
    at: name,
    block_id: name,
    created_at: name,
    credential_id: name,
    direction: "from",
    field: "title",
    grant_id: name,
    id: name,
    issue: "CORE-1",
    key: name,
    kind: "issue",
    last_seen: n,
    login: name,
    node: { id: name, kind: "issue" },
    record_id: name,
    ref: name,
    repo: name,
    session_id: name,
    signin_id: name,
    source_seq: n,
    task: name,
    thread_id: name,
    value: name,
  };
}

/** The census's Dispatch: the response to one request, `method` to `url`. A GET of a list route
 *  of the `/api/v2` document is answered as `script` says, on a route that takes `as_of` with the
 *  instant the answer names; every other request is answered `{}`. */
export function censusAnswer(
  routes: readonly ReadRoute[],
  script: PageScript
): (method: string, url: URL) => Response {
  const passes = new Map<string, number>();
  return (method, url) => {
    const route = routeOf(routes, url.pathname);
    if (method !== "GET" || route?.list !== true) return Response.json({});
    const offset = Number(url.searchParams.get("offset") ?? "0");
    const after = url.searchParams.get("after");
    const cut = url.searchParams.get("as_of");
    if (offset === 0 && after === null) {
      passes.set(url.pathname, (passes.get(url.pathname) ?? 0) + 1);
    }
    const page = script({ after, asOf: cut, offset, pass: passes.get(url.pathname) ?? 1 });
    if (page.refusal !== undefined) {
      // `QUERY_KEY_UNKNOWN` is written as the server writes it (`queryKeyUnknownBody`,
      // decode_v2.go): the key it names beside a message that lists the keys the route declares,
      // `after` and `as_of` among them, so no read can tell the key from the message's words.
      const body =
        page.refusedKey === undefined
          ? { code: page.refusal, error: "the route does not answer this as_of" }
          : {
              code: page.refusal,
              declared: ["after", "as_of", "limit", "offset"],
              error: `this route does not declare the query key "${page.refusedKey}"; it declares after, as_of, limit, offset`,
              key: page.refusedKey,
            };
      return Response.json(body, { status: 400 });
    }
    const headers = new Headers();
    if (route.asOf) {
      const named = page.named === undefined ? (cut ?? INSTANT) : page.named;
      if (named !== null) headers.set("Dispatch-As-Of", named);
      if (page.absent !== undefined && page.absent.length > 0) {
        headers.set("Dispatch-As-Of-Absent", page.absent.join(","));
      }
    }
    return Response.json(
      {
        items: page.rows.map((row) => (typeof row === "number" ? censusRow(row) : row)),
        limit: page.limit,
        offset,
        total: page.total,
      },
      { headers }
    );
  };
}

/** The list as it stands: two rows, a page of one row each. A page that starts after `row-n`
 *  (`after`) starts at the row `n` rows in, as one at `offset` n does. Every other script below
 *  is this one but for what it names. */
export const STEADY: PageScript = ({ after, offset }) => {
  const place = after === null ? offset : Number(after.slice("row-".length));
  return {
    limit: 1,
    rows: place < WHOLE_LIST_TOTAL ? [place + 1] : [],
    total: WHOLE_LIST_TOTAL,
  };
};

/** What a read of a list that changes under it meets, each the first read's alone unless it
 *  says it is every read's. */
const CHANGES: Record<string, PageScript> = {
  // The page at offset 1 holds row 1 again: it moved down a place after the first page.
  repeats: (request) =>
    request.pass === 1 && request.offset === 1
      ? { limit: 1, rows: [1], total: WHOLE_LIST_TOTAL }
      : STEADY(request),
  // The pages count three rows and hold two: one left, and the total is read before the rows.
  miscounts: (request) => (request.pass === 1 ? { ...STEADY(request), total: 3 } : STEADY(request)),
  // a, b, c, d and e at limit 2, and b leaves after the first page: the page at offset 2 holds d
  // and e and counts four, so a, b, d and e are four rows, the last page's total, and no row
  // repeats; the first page counted five.
  leaves: ({ offset, pass }) =>
    pass === 1 && offset === 0
      ? { limit: 2, rows: [1, 2], total: 5 }
      : { limit: 2, rows: offset === 0 ? [1, 3] : offset === 2 ? [4, 5] : [], total: 4 },
  // Every read meets a repeated row.
  "never settles": (request) =>
    request.offset === 1 ? { limit: 1, rows: [1], total: WHOLE_LIST_TOTAL } : STEADY(request),
};

/** A page at an instant that names `pointers` in `Dispatch-As-Of-Absent`. A page read at the
 *  present is the steady list. */
const leavesOut =
  (pointers: readonly string[]): PageScript =>
  (request) =>
    request.asOf === null ? STEADY(request) : { ...STEADY(request), absent: pointers };

/** The scripts of a later page at a cut that a release before this change refuses `400
 *  QUERY_KEY_UNKNOWN`, named by the key the refusal names; the second is also one whose every
 *  later read at the present meets a repeated row. */
const REFUSED_UNKNOWN_AS_OF = "is refused QUERY_KEY_UNKNOWN naming as_of";
const REFUSED_UNKNOWN_AS_OF_AND_CHANGING =
  "is refused QUERY_KEY_UNKNOWN naming as_of, and the list never settles";
const REFUSED_UNKNOWN_OTHER = "is refused QUERY_KEY_UNKNOWN naming another key";

/** What a read of a list at an instant meets on a page after the first that no member it leaves
 *  out changes: the route refuses its `as_of`, or a release before the header names no instant. Each
 *  is the read at the instant's alone: a page read at the present is the steady list. A release
 *  before this change declares no `as_of` on a list route, so a later page at a cut that reaches
 *  one is refused `400 QUERY_KEY_UNKNOWN`, which names the key it refuses (`key`). */
const CUTS: Record<string, PageScript> = {
  "is refused AS_OF_NOT_SERVED": (request) =>
    request.asOf === null ? STEADY(request) : { ...STEADY(request), refusal: "AS_OF_NOT_SERVED" },
  "is refused INVALID_AS_OF": (request) =>
    request.asOf === null ? STEADY(request) : { ...STEADY(request), refusal: "INVALID_AS_OF" },
  [REFUSED_UNKNOWN_AS_OF]: (request) =>
    request.asOf === null
      ? STEADY(request)
      : { ...STEADY(request), refusal: "QUERY_KEY_UNKNOWN", refusedKey: "as_of" },
  // The read that follows the refusal counts toward the three: every read at the present then
  // meets a repeated row.
  [REFUSED_UNKNOWN_AS_OF_AND_CHANGING]: (request) => {
    if (request.asOf !== null) {
      return { ...STEADY(request), refusal: "QUERY_KEY_UNKNOWN", refusedKey: "as_of" };
    }
    return request.offset === 1
      ? { limit: 1, rows: [1], total: WHOLE_LIST_TOTAL }
      : STEADY(request);
  },
  // A refusal that names another key is no refusal of the cut: it is the error it is.
  [REFUSED_UNKNOWN_OTHER]: (request) =>
    request.asOf === null
      ? STEADY(request)
      : { ...STEADY(request), refusal: "QUERY_KEY_UNKNOWN", refusedKey: "state" },
  // A release before the header: the first answer names no instant.
  "names no instant": (request) => ({ ...STEADY(request), named: null }),
};

/** The scripts of a read that names a member a cut leaves out, named by what they leave out. A
 *  read not at an instant never meets one, whatever the route leaves out. */
const NAMES_A_MEMBER = "names a member left out";
/** A later page that leaves out a member a reader of the read draws (`drawn` of its entry): a view
 *  of the client, a caller of the driver. */
const LEAVES_OUT_DRAWN = "leaves out a member a reader draws:";
/** A later page that leaves out a member of the page itself, as `/total`. */
const LEAVES_OUT_PAGE = "leaves out a member of the page:";
/** A later page that leaves out only members no reader of the read draws. */
const LEAVES_OUT_UNDRAWN = "leaves out only members no reader draws";

/** The scripts a read at an instant meets that leave out members, from its census entry: each
 *  member a reader draws alone, a member of the page, and every other member of a row the route
 *  leaves out, all in one page. */
function memberScripts(read: InstantRead, route: ReadRoute): [string, PageScript][] {
  const drawn = read.drawn.map((member) => `/items/*/${member}`);
  const undrawn = route.leftOut.filter(
    (pointer) => !drawn.includes(pointer) && pointer.startsWith("/items/*/")
  );
  return [
    ...drawn.map((pointer): [string, PageScript] => [
      `${LEAVES_OUT_DRAWN} ${pointer}`,
      leavesOut([pointer]),
    ]),
    [`${LEAVES_OUT_PAGE} /total`, leavesOut(["/total"])],
    ...(undrawn.length === 0
      ? []
      : [[LEAVES_OUT_UNDRAWN, leavesOut(undrawn)] as [string, PageScript]]),
  ];
}

/** The scripts one whole-list read of a census meets: the steady list, each change, each cut,
 *  and the pages that leave out members. A read at an instant meets the pages that leave out each
 *  member a reader draws, and the one that leaves out every other member the route leaves out
 *  (`instant`: its census entry and route); any other read meets a page that names the member
 *  `namesAMember` (a pointer) and never asks for a cut. */
export function censusScripts(
  instant: { read: InstantRead; route: ReadRoute } | undefined,
  namesAMember: string
): [string, PageScript][] {
  return [
    ["steady", STEADY],
    ...Object.entries(CHANGES),
    ...Object.entries(CUTS),
    ...(instant === undefined
      ? [[NAMES_A_MEMBER, leavesOut([namesAMember])] as [string, PageScript]]
      : memberScripts(instant.read, instant.route)),
  ];
}

/** What a request of the census's reads sent beyond the route's own query, as one line:
 *  `offset`, `as_of` and `after`, `-` for each it left out. */
export function sentOf(url: URL): string {
  const sent = (name: string) => url.searchParams.get(name) ?? "-";
  return `offset=${sent("offset")} as_of=${sent("as_of")} after=${sent("after")}`;
}

/** The request of a first page, which sends none of them. */
export const FIRST = sentOf(new URL("http://x/"));

/** The request of the page at `offset`, at `instant` where the read is at one. */
export const at = (offset: number, instant = "-") => `offset=${offset} as_of=${instant} after=-`;

/** What each class sends for each script, page by page, and whether the read rejects with the
 *  list-changed error. Under `fixed` a list that changes is read as it came, and under `by key`
 *  and `instant` it is read again from its first page: three reads again at most, and the fourth
 *  read to find it changed rejects. */
function expectedSent(how: Exclude<CensusHow, "after">, script: string): string[] {
  const cut = how === "instant" ? INSTANT : "-";
  const steady = [FIRST, at(1, cut)];
  const readAtThePresent = [FIRST, at(1)];
  if (script.startsWith(LEAVES_OUT_DRAWN) || script.startsWith(LEAVES_OUT_PAGE)) {
    return [...steady, ...readAtThePresent];
  }
  switch (script) {
    case "steady":
    case LEAVES_OUT_UNDRAWN:
      return steady;
    case "repeats":
      return how === "fixed" ? steady : [...steady, ...steady];
    case "miscounts":
      return how === "fixed" ? [...steady, at(2)] : [FIRST, at(1, cut), at(2, cut), ...steady];
    case "leaves":
      return how === "fixed" ? [FIRST, at(2)] : [FIRST, at(2, cut), FIRST, at(2, cut)];
    case "never settles":
      return how === "fixed" ? steady : Array.from({ length: 4 }, () => steady).flat();
    case "is refused AS_OF_NOT_SERVED":
    case "is refused INVALID_AS_OF":
    case REFUSED_UNKNOWN_AS_OF:
      return how === "instant" ? [...steady, ...readAtThePresent] : readAtThePresent;
    // The read that follows the refusal is the first of the three that a list that never settles
    // allows, so it and two more meet the repeated row, and the third finds the list changed.
    case REFUSED_UNKNOWN_AS_OF_AND_CHANGING:
      if (how === "instant") {
        return [...steady, ...Array.from({ length: 3 }, () => readAtThePresent).flat()];
      }
      return how === "fixed" ? steady : Array.from({ length: 4 }, () => steady).flat();
    // A refusal that names another key is the error it is, at the page that met it.
    case REFUSED_UNKNOWN_OTHER:
      return steady;
    case NAMES_A_MEMBER:
    case "names no instant":
      return readAtThePresent;
    default:
      throw new Error(`no expectation for the script ${script}`);
  }
}

/**
 * What one read of a census found wrong under one script, each line naming the read; none when it
 * sent what its class sends for that script (`expectedSent`), rejected with the list-changed error
 * exactly where its class must (`rejected`: a list that never settles, for each class but
 * `fixed`), and failed with the query-key refusal exactly where it must (`refused`: a refusal
 * that names a key other than `as_of` is no refusal of the cut, so a read at an instant that
 * meets it fails with that refusal, whatever words the message holds). `sent` is each request's
 * line (`sentOf`).
 */
export function scriptProblems(found: {
  how: Exclude<CensusHow, "after">;
  name: string;
  refused: boolean;
  rejected: boolean;
  script: string;
  sent: readonly string[];
}): string[] {
  const { how, name, refused, rejected, script, sent } = found;
  const problems: string[] = [];
  const wanted = expectedSent(how, script);
  if (sent.join("\n") !== wanted.join("\n")) {
    problems.push(
      `${name} (${how}), the list ${script}: sent ${sent.join(" | ")}; wanted ${wanted.join(" | ")}`
    );
  }
  const mustReject =
    (script === "never settles" || script === REFUSED_UNKNOWN_AS_OF_AND_CHANGING) &&
    how !== "fixed";
  if (rejected !== mustReject) {
    problems.push(
      `${name} (${how}), the list ${script}: ${rejected ? "rejected" : "did not reject"} with ListChangedError`
    );
  }
  const mustRefuse = script === REFUSED_UNKNOWN_OTHER && how === "instant";
  if (refused !== mustRefuse) {
    problems.push(
      `${name} (${how}), the list ${script}: ${refused ? "failed" : "did not fail"} with the refusal`
    );
  }
  return problems;
}

/** A census of the reads at an instant: the label that names it in a problem (`INSTANT_READS`) and
 *  its entries, by the name of the read. */
export interface InstantCensus {
  readonly entries: Readonly<Record<string, InstantRead>>;
  readonly label: string;
}

/**
 * What a census found wrong with the entry of one read it found reading a whole list: `lists`, the
 * GETs of list routes the read made, and `route`, the list route of the first. The entry holds
 * where the read says it does: one list; a read at an instant on a route that takes `as_of`,
 * named in the census of reads at an instant (`census`, whose entry is `instant`) with the route
 * it reads, and no other read named there; each member that census says a reader draws a member
 * of a row of the route (`membersFromDescription`: or one that only its description names, as an
 * event's payload, which the document types `unknown`); `after` only on `/api/v2/agents`, the one
 * log on its key; a list that changes read by key, at an instant or by position, and one that does
 * not read `fixed`; a read by key that says why no cut serves it; and a reason of some length.
 */
export function entryProblems(read: {
  census: InstantCensus;
  entry: CensusEntry;
  instant: InstantRead | undefined;
  lists: readonly URL[];
  membersFromDescription: boolean;
  name: string;
  route: ReadRoute | undefined;
}): string[] {
  const { census, entry, instant, lists, membersFromDescription, name, route } = read;
  const problems: string[] = [];
  if (new Set(lists.map(({ pathname }) => pathname)).size !== 1) {
    problems.push(`${name}: reads more than one list; the census names one read`);
  }
  if (entry.how === "instant" && route?.asOf !== true) {
    problems.push(`${name}: is read at an instant, and ${route?.route} takes no as_of`);
  }
  if (entry.how === "instant" && instant === undefined) {
    problems.push(`${name}: is read at an instant and has no entry in ${census.label}`);
  }
  if (entry.how !== "instant" && Object.hasOwn(census.entries, name)) {
    problems.push(`${name}: is read ${entry.how} and has an entry in ${census.label}`);
  }
  if (instant !== undefined && route !== undefined) {
    if (instant.route !== route.route) {
      problems.push(
        `${name}: reads ${route.route}, and its ${census.label} entry says ${instant.route}`
      );
    }
    for (const member of instant.drawn) {
      const named = membersFromDescription && route.leftOut.includes(`/items/*/${member}`);
      if (!route.holdsMember(member) && !named) {
        problems.push(`${name}: draws ${member}, which a row of ${route.route} does not hold`);
      }
    }
    if (new Set(instant.drawn).size !== instant.drawn.length) {
      problems.push(`${name}: names a drawn member twice`);
    }
  }
  if (entry.how === "after" && route?.route !== "/api/v2/agents") {
    problems.push(`${name}: is read by after, and only /api/v2/agents is a log on its key`);
  }
  if (entry.changes === (entry.how === "fixed")) {
    problems.push(
      `${name}: says its list ${entry.changes ? "changes" : "does not change"}, and is read ${entry.how}`
    );
  }
  if (entry.how === "by key") {
    const noCut = route?.asOf === true ? /at a cut/u : /takes no `as_of`/u;
    if (!noCut.test(entry.why)) {
      problems.push(
        `${name}: is read by key, and does not say why ${route?.asOf ? "no cut serves it" : "its route takes no `as_of`"}`
      );
    }
  }
  if (entry.why.length < 60) problems.push(`${name}: names no reason`);
  return problems;
}

/** The agents as a pod of the release before this change answers them: `order` is its sessions,
 *  newest heartbeat first, a page of `limit` of them at the `offset` a request sends. It declares
 *  no `after`, so a request that sends one is refused `400 QUERY_KEY_UNKNOWN` naming `refuses`. */
export const podBeforeAfter =
  (order: readonly number[], limit: number, refuses = "after"): PageScript =>
  ({ after, offset }) =>
    after === null
      ? { limit, rows: order.slice(offset, offset + limit), total: order.length }
      : { limit, refusal: "QUERY_KEY_UNKNOWN", refusedKey: refuses, rows: [], total: 0 };

/** `script`, but a read at the present after the first read of the list (`pass` 2 on) meets
 *  `row-2` again where its page at `offset` 2 should begin: the list changed under each read. */
export const changingAfterTheFirstRead =
  (script: PageScript): PageScript =>
  (request) =>
    request.pass > 1 && request.offset === 2 && request.after === null
      ? { limit: 2, rows: [2], total: 3 }
      : script(request);
