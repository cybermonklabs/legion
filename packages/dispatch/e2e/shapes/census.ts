/** `bun run shapes:census --out <file>`, in `packages/dispatch`: the census of production that
 *  `e2e/shapes/census.json` holds (dispatch://INFRA-7740/spec R1), read with GET requests alone,
 *  each through the one request function of `shapes/read.ts`.
 *
 *  It reads the server from `DISPATCH_URL` and an agent's bearer from the file
 *  `DISPATCH_TOKEN_FILE` names. Where either is unset, or the file holds no token, it sends no
 *  request, prints `UNKNOWN <kind>` for each kind and a line naming the variable, writes no file
 *  and exits 2. A command line it cannot read prints the usage and exits 2. Otherwise it reads
 *  every kind, writes the census to `<file>`, every field in one fixed order, and prints each
 *  count; a census `validateCensus` refuses is never written, and a read that fails exits 1.
 *
 *  Each count is an entry of #7051's format, `{count, date, source}`, the date being the census
 *  time, or the day for the day's events. The census reads each kind it holds but the subject
 *  issue's five entries of 2026-11-29 (INFRA-7690's spec), which it keeps from the committed file.
 *  `census` holds the census time, the commit the `dispatch` program's deploy serves, and each
 *  distinct read with how many requests made it. `e2e/shapes.ts` refuses a file `validateCensus`
 *  refuses as it loads it. */

import { readFileSync, writeFileSync } from "node:fs";
import { parseArgs } from "node:util";

import {
  type DispatchReader,
  dispatchReader,
  idValue,
  keyValue,
  type Read,
  type RequestFunction,
} from "./read";

/** The repository whose deploys name the release the census reads. */
const REPOSITORY = "cybermonklabs/legion";

/** The subject issue's entries, kept from the committed file. */
const SUBJECT_ISSUE_KINDS = ["comments", "candidates", "asks", "block_asks", "spec_bytes"] as const;

/** The kinds of the INFRA-1196-shaped issue: `LARGEST_SHAPE` of #4259's
 *  `e2e/issue-page-t-scale.ts`, with each state of its asks and each kind of its comments. */
const LARGEST_ISSUE_KINDS = [
  "requirements",
  "decisions",
  "questions",
  "headings",
  "paragraphs",
  "tables",
  "checks",
  "plan_tasks",
  "children",
  "asks",
  "answered_asks",
  "resolved_asks",
  "posts",
  "replies",
  "text_comments",
  "messages",
] as const;

/** The kinds of each copy: `COPIES` of `e2e/scale-seed.ts`. */
const COPY_KINDS = [
  "comments",
  "asks",
  "messages",
  "documents",
  "document_blocks",
  "largest_document_blocks",
  "files",
] as const;

/** The issue whose shape `LARGEST_SHAPE` holds. */
const LARGEST_ISSUE = "INFRA-1196";

/** The three copies, by the label `COPIES` of `e2e/scale-seed.ts` gives each, since a copy's text
 *  never names its key. */
const COPIES = {
  most_comments: "INFRA-663",
  most_parts: "INFRA-3149",
  p99_parts: "INFRA-1098",
} as const;

type LargestIssueKind = (typeof LARGEST_ISSUE_KINDS)[number];
type CopyKind = (typeof COPY_KINDS)[number];
type CopyName = keyof typeof COPIES;

/** Every count of the file by its path, a list's entries written `[]`, in the file's order. */
const CENSUS_KINDS: readonly string[] = [
  ...SUBJECT_ISSUE_KINDS.map((kind) => `subject_issue.${kind}`),
  "project_issues",
  "project_open_issues",
  "projects[].issues",
  "projects[].open_issues",
  "roster_agents",
  "other_open_asks",
  "reader_waiting_asks",
  "day_events",
  "priorities",
  ...LARGEST_ISSUE_KINDS.map((kind) => `largest_issue.${kind}`),
  ...Object.keys(COPIES).flatMap((copy) => COPY_KINDS.map((kind) => `copies.${copy}.${kind}`)),
];

/** INFRA-7103's floors (dispatch://INFRA-7103/spec R5), which the roster and the largest project
 *  take where the census reads less. */
const ROSTER_FLOOR = 1_616;
const PROJECT_FLOOR = 6_369;

/** The subject issue's open asks, its `asks` and `block_asks`, R1's 60, which the other open asks
 *  leave out. */
const SUBJECT_OPEN_ASKS = 60;

/** The census's bound on a transaction, Δ: the day's count is exact for every transaction that
 *  lasts at most this long (see `countDayEvents`). */
const TRANSACTION_BOUND_MS = 86_400_000;

/** A list's page (`api/decode_v2.go:115-116`), an artifact page with blocks
 *  (`includedPageMax`, `api/envelope_v2.go:67`), and an event page (`maxEventReplay`). */
const LIST_PAGE = 200;
const ARTIFACT_PAGE = 20;
const EVENT_PAGE = 1_000;

const EVENTS = "/api/v2/events";
const ARTIFACTS = "/api/v2/issues/{key}/artifacts";
const ASKS = "/api/v2/issues/{key}/asks";
const COMMENTS = "/api/v2/issues/{key}/comments";
const MESSAGES = "/api/v2/issues/{key}/messages";

/** A UTC time to the second, as `taken_at` is written. */
const UTC_SECOND = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/;

/** A day (`2026-11-29`) or a UTC time to the second, as each entry is dated. */
const ENTRY_DATE = /^\d{4}-\d{2}-\d{2}(T\d{2}:\d{2}:\d{2}Z)?$/;

/** A commit: 40 lower-case hex characters. */
const COMMIT = /^[0-9a-f]{40}$/;

/** One count, as #7051's file holds each. */
export interface Entry {
  readonly count: number;
  readonly date: string;
  readonly source: string;
}

/** One distinct read of the census, with how many requests made it. */
export interface CensusRead extends Read {
  readonly times: number;
}

/** The census file, every field in the order it is written. */
export interface Census {
  readonly census: {
    readonly taken_at: string;
    readonly release_commit: string;
    readonly reads: readonly CensusRead[];
  };
  readonly subject_issue: { readonly [kind in (typeof SUBJECT_ISSUE_KINDS)[number]]: Entry };
  readonly project_issues: Entry;
  readonly project_open_issues: Entry;
  readonly projects: readonly { readonly issues: Entry; readonly open_issues: Entry }[];
  readonly roster_agents: Entry;
  readonly other_open_asks: Entry;
  readonly reader_waiting_asks: Entry;
  readonly day_events: Entry;
  readonly priorities: Entry;
  readonly largest_issue: { readonly [kind in LargestIssueKind]: Entry };
  readonly copies: { readonly [copy in CopyName]: { readonly [kind in CopyKind]: Entry } };
}

/** `value[name]` where `value` is an object, else undefined. */
function member(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, name) : undefined;
}

/** The whole number of 0 or more at `value[name]`, or a throw naming `what` answered it. */
function countIn(value: unknown, name: string, what: string): number {
  const count = member(value, name);
  if (typeof count !== "number" || !Number.isSafeInteger(count) || count < 0) {
    throw new Error(`${what} answered ${JSON.stringify(count)} as its ${name}, not a count`);
  }
  return count;
}

/** The list at `value[name]`, or a throw naming `what` answered it. */
function listIn(value: unknown, name: string, what: string): unknown[] {
  const list = member(value, name);
  if (!Array.isArray(list)) throw new Error(`${what} answered no list as its ${name}`);
  return list;
}

/** The `total` of one read. */
async function totalOf(
  request: RequestFunction,
  path: string,
  query: Parameters<RequestFunction>[2],
  params: Readonly<Record<string, string>> = {}
): Promise<number> {
  return countIn(await request("GET", path, query, params), "total", path);
}

/** Every item of a paged list, read `size` at a time by `offset` until a page comes back empty or
 *  the items reach the page's `total`, with the `total` the first page answered. */
async function pagedItems(
  request: RequestFunction,
  path: string,
  query: Parameters<RequestFunction>[2],
  size: number,
  params: Readonly<Record<string, string>> = {}
): Promise<{ items: unknown[]; total: number }> {
  const items: unknown[] = [];
  let total: number | undefined;
  for (;;) {
    const paged = { ...query, limit: size };
    const page = await request(
      "GET",
      path,
      items.length > 0 ? { ...paged, offset: items.length } : paged,
      params
    );
    const pageItems = listIn(page, "items", path);
    const pageTotal = countIn(page, "total", path);
    total ??= pageTotal;
    items.push(...pageItems);
    if (pageItems.length === 0 || items.length >= pageTotal) return { items, total };
  }
}

/** The commit of the `dispatch` program's current deploy: the one `dispatch` row of
 *  `GET /api/v2/deploys`, which answers one row for each program (`select distinct on (program)`,
 *  `delivery/deploys.go:33-35`). Any other number of `dispatch` rows is refused by its number. */
async function readReleaseCommit(request: RequestFunction): Promise<string> {
  const path = "/api/v2/deploys";
  const answer = await request("GET", path, { repo: REPOSITORY });
  const rows = listIn(answer, "items", path);
  const total = countIn(answer, "total", path);
  if (rows.length !== total)
    throw new Error(`${path} answered ${rows.length} of its ${total} rows`);
  const dispatch = rows.filter((row) => member(row, "program") === "dispatch");
  if (dispatch.length !== 1) {
    throw new Error(
      `the deploys of ${REPOSITORY} hold ${dispatch.length} rows of the program dispatch, where ` +
        "the route answers one row for each program"
    );
  }
  const commit = member(dispatch[0], "commit");
  if (typeof commit !== "string" || !COMMIT.test(commit)) {
    throw new Error(`the dispatch deploy's commit is ${JSON.stringify(commit)}, not 40 hex digits`);
  }
  return commit;
}

/** Each project's issues and open issues, the largest first. */
async function readProjects(request: RequestFunction): Promise<{ issues: number; open: number }[]> {
  const { items } = await pagedItems(request, "/api/v2/projects", {}, LIST_PAGE);
  if (items.length === 0) throw new Error("GET /api/v2/projects answered no project");
  const projects: { issues: number; open: number }[] = [];
  for (const project of items) {
    const key = member(project, "key");
    if (typeof key !== "string")
      throw new Error("GET /api/v2/projects answered a project with no key");
    const path = "/api/v2/projects/{key}/issues";
    projects.push({
      issues: await totalOf(request, path, { limit: 1 }, { key }),
      open: await totalOf(request, path, { limit: 1, open: true }, { key }),
    });
  }
  return projects.sort((one, other) => other.issues - one.issues || other.open - one.open);
}

/** The open asks, and the largest Inbox: the most open asks with one `waiting_on_person`, the
 *  person whose answer an ask waits for (`api/ask_rows.go:118`). An ask's `waiting_on` names
 *  whose turn it is, `human` or `agent`, and no person. */
async function readOpenAsks(request: RequestFunction): Promise<{ total: number; inbox: number }> {
  const { items, total } = await pagedItems(request, "/api/v2/asks", { state: "open" }, LIST_PAGE);
  const waiting = new Map<string, number>();
  for (const ask of items) {
    const person = member(ask, "waiting_on_person");
    if (typeof person === "string") waiting.set(person, (waiting.get(person) ?? 0) + 1);
  }
  return { inbox: Math.max(0, ...waiting.values()), total };
}

/** An event's `created_at` in milliseconds. Its fraction is cut to the millisecond, never rounded,
 *  so an event of a day's last microseconds stays in that day. */
function eventTime(event: unknown): number {
  const createdAt = member(event, "created_at");
  const time =
    typeof createdAt === "string"
      ? Date.parse(createdAt.replace(/(\.\d{3})\d+/, "$1"))
      : Number.NaN;
  if (Number.isNaN(time)) {
    throw new Error(`${EVENTS} answered an event with no time: ${JSON.stringify(createdAt)}`);
  }
  return time;
}

/** The events dated at or after `start` and before `end`, in milliseconds.
 *
 *  `GET /api/v2/events` pages by event id alone, takes no time filter and answers `total` as null
 *  (`api/v2_logs.go:73-82, 247-270`). An event's `created_at` is `now()`, the start of its
 *  transaction, and its id is drawn from `events_id_seq` (cache 1) at the insert, later in that
 *  transaction (`store/migrations/0001_init.up.sql:56-59`, `events/broker.go:251`): each id was
 *  drawn at or after its event's `created_at`, and ids follow the time they were drawn. With
 *  `boundMs` the longest transaction, Δ:
 *
 *  - Start: a bisection over ids with `after={id}&limit=1` finds an event g dated before
 *    `start` less Δ. Every lower id was drawn before g's, so before g's `created_at` plus Δ,
 *    before `start`, and its event is before the day. Where no probe finds one, the scan starts
 *    at the log's beginning.
 *  - Read: `after={id}&limit=1000` from g, counting each event by its date, wherever its id is.
 *  - Stop: at the first event dated at or after `end` plus Δ, since each later id was drawn after
 *    that event's `created_at` and its own `created_at` is at most Δ earlier; or at an empty
 *    page, the end of the log. */
export async function countDayEvents(
  request: RequestFunction,
  {
    start,
    end,
    boundMs,
  }: { readonly start: number; readonly end: number; readonly boundMs: number }
): Promise<number> {
  const [newest] = listIn(await request("GET", EVENTS, { limit: 1, sort: "-id" }), "items", EVENTS);
  if (newest === undefined) return 0;
  let low = 0;
  let high = countIn(newest, "id", EVENTS);
  let from = 0;
  while (high - low > 1) {
    const middle = Math.floor((low + high) / 2);
    const answer = await request("GET", EVENTS, { after: idValue(middle), limit: 1 });
    const [event] = listIn(answer, "items", EVENTS);
    if (event === undefined || eventTime(event) >= start - boundMs) {
      high = middle;
    } else {
      from = countIn(event, "id", EVENTS);
      low = from;
    }
  }
  let count = 0;
  for (let after = from; ; ) {
    const answer = await request("GET", EVENTS, { after: idValue(after), limit: EVENT_PAGE });
    const page = listIn(answer, "items", EVENTS);
    if (page.length === 0) return count;
    for (const event of page) {
      const time = eventTime(event);
      if (time >= end + boundMs) return count;
      if (time >= start && time < end) count += 1;
    }
    after = countIn(page.at(-1), "id", EVENTS);
  }
}

/** The artifacts of the issue `key`, each document with its blocks, 20 to a page. */
async function artifactsOf(request: RequestFunction, key: string): Promise<unknown[]> {
  const query = { include: "blocks" };
  const { items } = await pagedItems(request, ARTIFACTS, query, ARTIFACT_PAGE, { key });
  for (const artifact of items) {
    const kind = member(artifact, "kind");
    if (kind !== "doc" && kind !== "file" && kind !== "image") {
      throw new Error(`${key} holds an artifact of the kind ${JSON.stringify(kind)}`);
    }
    if (kind === "doc" && !Array.isArray(member(artifact, "blocks"))) {
      throw new Error(`a document of ${key} answered no blocks to include=blocks`);
    }
  }
  return items;
}

/** How many blocks of each type the document holds. */
function blockTypes(document: unknown): Map<string, number> {
  const types = new Map<string, number>();
  for (const block of listIn(document, "blocks", ARTIFACTS)) {
    const type = String(member(block, "type"));
    types.set(type, (types.get(type) ?? 0) + 1);
  }
  return types;
}

/** Each kind of the INFRA-1196-shaped issue `key`. */
async function readLargestIssue(
  request: RequestFunction,
  key: string
): Promise<Record<LargestIssueKind, number>> {
  const documents = (await artifactsOf(request, key)).filter(
    (artifact) => member(artifact, "kind") === "doc"
  );
  const specs = documents.filter((document) => member(document, "primary") === true);
  if (specs.length !== 1) {
    throw new Error(
      `${key} holds ${specs.length} documents with primary true, where its spec is one`
    );
  }
  const plans = documents.filter((document) => member(document, "role") === "plan");
  if (plans.length > 1) throw new Error(`${key} holds ${plans.length} plans`);
  const spec = blockTypes(specs[0]);
  const plan = blockTypes(plans[0] ?? { blocks: [] });
  // The sections of its decisions.md, where it holds one, are decisions beside the spec's
  // decision blocks: every section the route lists, a replaced one included.
  const decisionsMd = documents.some((document) => member(document, "role") === "decisions")
    ? await totalOf(request, "/api/v2/issues/{key}/decisions", { limit: 1 }, { key })
    : 0;
  const { items: comments } = await pagedItems(request, COMMENTS, {}, LIST_PAGE, { key });
  let posts = 0;
  let replies = 0;
  let textComments = 0;
  for (const comment of comments) {
    const replyTo = member(comment, "reply_to");
    const anchor = member(comment, "anchor");
    if (replyTo !== null && replyTo !== undefined) replies += 1;
    else if (anchor !== null && anchor !== undefined) textComments += 1;
    else posts += 1;
  }
  return {
    requirements: spec.get("requirement") ?? 0,
    decisions: (spec.get("decision") ?? 0) + decisionsMd,
    questions: spec.get("ask") ?? 0,
    headings: spec.get("heading") ?? 0,
    paragraphs: spec.get("paragraph") ?? 0,
    tables: spec.get("table") ?? 0,
    checks: await totalOf(request, "/api/v2/issues/{key}/checks", { limit: 1 }, { key }),
    plan_tasks: plan.get("plan_task") ?? 0,
    children: await totalOf(request, "/api/v2/issues", { limit: 1, parent: keyValue(key) }),
    asks: await totalOf(request, ASKS, { limit: 1, state: "all" }, { key }),
    answered_asks: await totalOf(request, ASKS, { limit: 1, state: "answered" }, { key }),
    resolved_asks: await totalOf(request, ASKS, { limit: 1, state: "resolved" }, { key }),
    posts,
    replies,
    text_comments: textComments,
    messages: await totalOf(request, MESSAGES, { limit: 1 }, { key }),
  };
}

/** Each kind of the copy of the issue `key`. Its documents are every document it holds, its role
 *  documents among them, and its files are its artifacts of kind `file` or `image`, both uploads
 *  (`object_node_removable_test.go:120`). */
async function readCopy(request: RequestFunction, key: string): Promise<Record<CopyKind, number>> {
  const comments = await totalOf(request, COMMENTS, { limit: 1 }, { key });
  const asks = await totalOf(request, ASKS, { limit: 1, state: "all" }, { key });
  const messages = await totalOf(request, MESSAGES, { limit: 1 }, { key });
  const artifacts = await artifactsOf(request, key);
  const blocks = artifacts
    .filter((artifact) => member(artifact, "kind") === "doc")
    .map((document) => listIn(document, "blocks", ARTIFACTS).length);
  return {
    comments,
    asks,
    messages,
    documents: blocks.length,
    document_blocks: blocks.reduce((sum, count) => sum + count, 0),
    largest_document_blocks: Math.max(0, ...blocks),
    files: artifacts.filter((artifact) => member(artifact, "kind") !== "doc").length,
  };
}

/** The subject issue's five entries of the committed file, which the census does not read again. */
function keptSubjectIssue(): Census["subject_issue"] {
  const committed: unknown = JSON.parse(
    readFileSync(new URL("./census.json", import.meta.url), "utf8")
  );
  const subject = member(committed, "subject_issue");
  const kept = Object.fromEntries(
    SUBJECT_ISSUE_KINDS.map((kind) => {
      const entry = member(subject, kind);
      const faults = entryFaults(entry, `subject_issue.${kind}`);
      if (faults.length > 0) throw new Error(`the committed census.json: ${faults.join("; ")}`);
      return [kind, entry as Entry];
    })
  );
  return kept as Census["subject_issue"];
}

/** Each distinct read with how many requests made it, in the order each was first made. */
function tallied(reads: readonly Read[]): CensusRead[] {
  const tally = new Map<string, CensusRead>();
  for (const { method, path, query, status } of reads) {
    const key = JSON.stringify([method, path, query, status]);
    tally.set(key, { method, path, query, status, times: (tally.get(key)?.times ?? 0) + 1 });
  }
  return [...tally.values()];
}

/** The census of the Dispatch `reader` reads, begun at `takenAt`. */
export async function takeCensus(reader: DispatchReader, takenAt: Date): Promise<Census> {
  const { request } = reader;
  const at = `${takenAt.toISOString().slice(0, 19)}Z`;
  const subjectIssue = keptSubjectIssue();
  const release = await readReleaseCommit(request);
  const served = `read at ${at} with Dispatch serving ${release}, the commit of the program dispatch in GET /api/v2/deploys?repo=${REPOSITORY}`;
  const entry = (count: number, source: string): Entry => ({ count, date: at, source });

  const projects = await readProjects(request);
  const [largest, ...others] = projects;
  const largestIssues = largest?.issues ?? 0;
  const projectsRead = `GET /api/v2/projects/{key}/issues?limit=1, total ${largestIssues}, the issues of the largest of the ${projects.length} projects of GET /api/v2/projects?limit=200`;
  const projectIssues =
    largestIssues < PROJECT_FLOOR
      ? entry(
          PROJECT_FLOOR,
          `${projectsRead}, below the project of 6,369 issues of dispatch://INFRA-7103/spec R5, so this count is that floor; ${served}.`
        )
      : entry(largestIssues, `${projectsRead}; ${served}.`);
  const projectOpenIssues = entry(
    largest?.open ?? 0,
    `GET /api/v2/projects/{key}/issues?limit=1&open=true, total ${largest?.open ?? 0}, the open issues of the largest project; ${served}.`
  );
  const otherProjects = others.map((project) => ({
    issues: entry(
      project.issues,
      `GET /api/v2/projects/{key}/issues?limit=1, total ${project.issues}, of a project other than the largest, the list largest first; ${served}.`
    ),
    open_issues: entry(
      project.open,
      `GET /api/v2/projects/{key}/issues?limit=1&open=true, total ${project.open}, of the same project; ${served}.`
    ),
  }));

  const agents = await totalOf(request, "/api/v2/agents", { limit: 1 });
  const agentsRead = `GET /api/v2/agents?limit=1, total ${agents}, the sessions of the roster`;
  const rosterAgents =
    agents < ROSTER_FLOOR
      ? entry(
          ROSTER_FLOOR,
          `${agentsRead}, below the roster of 1,616 agents of dispatch://INFRA-7103/spec R5, so this count is that floor; ${served}.`
        )
      : entry(agents, `${agentsRead}; ${served}.`);

  const asks = await readOpenAsks(request);
  if (asks.total < SUBJECT_OPEN_ASKS) {
    throw new Error(
      `production holds ${asks.total} open asks, fewer than the subject issue's ${SUBJECT_OPEN_ASKS}`
    );
  }
  const asksRead = `GET /api/v2/asks?state=open&limit=200, paged by offset`;
  const otherOpenAsks = entry(
    asks.total - SUBJECT_OPEN_ASKS,
    `${asksRead}: total ${asks.total}, the open asks, less the subject issue's ${SUBJECT_OPEN_ASKS} open asks (its asks and block_asks), so the Inbox read of the production shape answers ${asks.total} rows; ${served}.`
  );
  const readerWaitingAsks = entry(
    asks.inbox,
    `${asksRead}: of the ${asks.total} open asks, the most that wait on one person (waiting_on_person) is ${asks.inbox}, the largest Inbox; ${served}.`
  );

  const end = Date.UTC(takenAt.getUTCFullYear(), takenAt.getUTCMonth(), takenAt.getUTCDate());
  const start = end - 86_400_000;
  const day = new Date(start).toISOString().slice(0, 10);
  const dayEvents = await countDayEvents(request, { boundMs: TRANSACTION_BOUND_MS, end, start });

  const priorities = await totalOf(request, "/api/v2/priorities", { limit: 1 });

  const largestIssue = await readLargestIssue(request, LARGEST_ISSUE);
  const copies: Record<string, Record<CopyKind, number>> = {};
  for (const [name, key] of Object.entries(COPIES)) copies[name] = await readCopy(request, key);

  const largestSources: Record<LargestIssueKind, string> = {
    requirements: "the requirement blocks of its spec, the document with primary true",
    decisions:
      "the decision blocks of its spec, and the sections of GET /api/v2/issues/{key}/decisions?limit=1 (total) where it holds a decisions.md",
    questions: "the ask blocks of its spec",
    headings: "the heading blocks of its spec",
    paragraphs: "the paragraph blocks of its spec",
    tables: "the table blocks of its spec",
    checks: "GET /api/v2/issues/{key}/checks?limit=1, total",
    plan_tasks: "the plan_task blocks of its plan, the document of role plan",
    children: "GET /api/v2/issues?parent={key}&limit=1, total",
    asks: "GET /api/v2/issues/{key}/asks?state=all&limit=1, total",
    answered_asks: "GET /api/v2/issues/{key}/asks?state=answered&limit=1, total",
    resolved_asks: "GET /api/v2/issues/{key}/asks?state=resolved&limit=1, total",
    posts:
      "its comments with no reply_to and no anchor, of GET /api/v2/issues/{key}/comments?limit=200, paged",
    replies: "its comments with a reply_to, of GET /api/v2/issues/{key}/comments?limit=200, paged",
    text_comments:
      "its comments with an anchor and no reply_to, of GET /api/v2/issues/{key}/comments?limit=200, paged",
    messages: "GET /api/v2/issues/{key}/messages?limit=1, total",
  };
  const blocksRead = "GET /api/v2/issues/{key}/artifacts?include=blocks&limit=20, paged";
  const copySources: Record<CopyKind, string> = {
    comments: "GET /api/v2/issues/{key}/comments?limit=1, total",
    asks: "GET /api/v2/issues/{key}/asks?state=all&limit=1, total",
    messages: "GET /api/v2/issues/{key}/messages?limit=1, total",
    documents: `its artifacts of kind doc, its role documents among them, of ${blocksRead}`,
    document_blocks: `the blocks of all its documents together, of ${blocksRead}`,
    largest_document_blocks: `the blocks of its largest document, of ${blocksRead}`,
    files: `its artifacts of kind file or image, of ${blocksRead}`,
  };
  const copyLabels: Record<CopyName, string> = {
    most_comments: "the issue with the most comments",
    most_parts: "the issue with the most parts",
    p99_parts: "the issue at the 99th percentile",
  };

  return {
    census: { taken_at: at, release_commit: release, reads: tallied(reader.reads) },
    subject_issue: subjectIssue,
    project_issues: projectIssues,
    project_open_issues: projectOpenIssues,
    projects: otherProjects,
    roster_agents: rosterAgents,
    other_open_asks: otherOpenAsks,
    reader_waiting_asks: readerWaitingAsks,
    day_events: {
      count: dayEvents,
      date: day,
      source: `GET /api/v2/events, paged by after={id}&limit=1000 from an event that a bisection with after={id}&limit=1 found dated before the day's start less 24 hours: the events whose created_at is in the UTC day ${day}, the last whole day before the census, each counted by its date wherever its id is. The log pages by id, and an event's id is drawn after its created_at, in the same transaction, so the count is exact for every transaction of at most 24 hours, the bound the census states (Δ); ${served}.`,
    },
    priorities: entry(
      priorities,
      `GET /api/v2/priorities?limit=1, total ${priorities}, the live priorities; ${served}.`
    ),
    largest_issue: Object.fromEntries(
      LARGEST_ISSUE_KINDS.map((kind) => [
        kind,
        entry(largestIssue[kind], `Of ${LARGEST_ISSUE}: ${largestSources[kind]}; ${served}.`),
      ])
    ) as Census["largest_issue"],
    copies: Object.fromEntries(
      (Object.keys(COPIES) as CopyName[]).map((name) => [
        name,
        Object.fromEntries(
          COPY_KINDS.map((kind) => [
            kind,
            entry(
              copies[name]?.[kind] ?? 0,
              `Of ${COPIES[name]}, ${copyLabels[name]}: ${copySources[kind]}; ${served}.`
            ),
          ])
        ),
      ])
    ) as Census["copies"],
  };
}

/** The faults of one entry at `path`: missing, or with no count of 0 or more, no date or no
 *  source. */
function entryFaults(entry: unknown, path: string): string[] {
  if (typeof entry !== "object" || entry === null) return [`${path} is missing`];
  const faults: string[] = [];
  const count = member(entry, "count");
  if (typeof count !== "number" || !Number.isSafeInteger(count) || count < 0) {
    faults.push(`${path} holds the count ${JSON.stringify(count)}, not a count of 0 or more`);
  }
  const date = member(entry, "date");
  if (typeof date !== "string" || !ENTRY_DATE.test(date) || Number.isNaN(Date.parse(date))) {
    faults.push(`${path} holds the date ${JSON.stringify(date)}`);
  }
  const source = member(entry, "source");
  if (typeof source !== "string" || source.trim() === "") {
    faults.push(`${path} holds the source ${JSON.stringify(source)}`);
  }
  return faults;
}

/** Throws, naming each fault, unless `census` is a census file R1 allows: a census time, a
 *  release commit, at least one read and only GET reads, each answered 200, and every kind of
 *  `CENSUS_KINDS` with a count of 0 or more, a date and a source. */
export function validateCensus(census: unknown): void {
  const faults: string[] = [];
  const meta = member(census, "census");
  const takenAt = member(meta, "taken_at");
  if (
    typeof takenAt !== "string" ||
    !UTC_SECOND.test(takenAt) ||
    Number.isNaN(Date.parse(takenAt))
  ) {
    faults.push(`census.taken_at is ${JSON.stringify(takenAt)}, not a UTC time to the second`);
  }
  const commit = member(meta, "release_commit");
  if (typeof commit !== "string" || !COMMIT.test(commit)) {
    faults.push(`census.release_commit is ${JSON.stringify(commit)}, not a commit`);
  }
  const reads = member(meta, "reads");
  if (!Array.isArray(reads) || reads.length === 0) faults.push("census.reads holds no read");
  for (const [index, read] of (Array.isArray(reads) ? reads : []).entries()) {
    const method = member(read, "method");
    const path = member(read, "path");
    const query = member(read, "query");
    const status = member(read, "status");
    const times = member(read, "times");
    const shown = `${String(method)} ${String(path)}${typeof query === "string" && query !== "" ? `?${query}` : ""}`;
    if (method !== "GET") faults.push(`census.reads.${index} is ${shown}, not a GET`);
    if (typeof path !== "string" || !path.startsWith("/api/") || typeof query !== "string") {
      faults.push(`census.reads.${index}, ${shown}, names no route and query`);
    }
    if (status !== 200) faults.push(`census.reads.${index}, ${shown}, answered ${String(status)}`);
    if (typeof times !== "number" || !Number.isSafeInteger(times) || times < 1) {
      faults.push(`census.reads.${index}, ${shown}, ran ${String(times)} times`);
    }
  }
  for (const kind of CENSUS_KINDS) {
    const [list = "", part] = kind.split("[].");
    if (part === undefined) {
      faults.push(
        ...entryFaults(
          kind.split(".").reduce<unknown>((node, name) => member(node, name), census),
          kind
        )
      );
      continue;
    }
    const entries = member(census, list);
    if (!Array.isArray(entries)) faults.push(`${list} is no list`);
    for (const [index, entry] of (Array.isArray(entries) ? entries : []).entries()) {
      faults.push(...entryFaults(member(entry, part), `${list}.${index}.${part}`));
    }
  }
  if (faults.length > 0) {
    throw new Error(`the census is refused:\n${faults.map((fault) => `- ${fault}`).join("\n")}`);
  }
}

/** Each count of `census` by its path, a list's entries by their index. */
function countsOf(node: unknown, path = ""): [string, number][] {
  if (Array.isArray(node)) {
    return node.flatMap((element, index) => countsOf(element, `${path}.${index}`));
  }
  if (typeof node !== "object" || node === null) return [];
  const count = member(node, "count");
  if (typeof count === "number") return [[path, count]];
  return Object.entries(node)
    .filter(([name]) => path !== "" || name !== "census")
    .flatMap(([name, child]) => countsOf(child, path === "" ? name : `${path}.${name}`));
}

const usage = "usage: bun run shapes:census --out <file>";

/** The `--out` file, or the usage and exit 2. `parseArgs` refuses an unknown flag, a flag whose
 *  value is missing and a positional argument. */
function readArguments(): string {
  try {
    const { values } = parseArgs({ options: { out: { type: "string" } }, strict: true });
    if (values.out === undefined || values.out === "") throw new Error(usage);
    return values.out;
  } catch {
    console.error(usage);
    process.exit(2);
  }
}

/** The bearer the file `file` holds, or "" where it holds none or cannot be read. The token is
 *  never printed. */
function readToken(file: string): string {
  try {
    return readFileSync(file, "utf8").trim();
  } catch {
    return "";
  }
}

async function main(): Promise<void> {
  const out = readArguments();
  const baseUrl = process.env.DISPATCH_URL ?? "";
  const tokenFile = process.env.DISPATCH_TOKEN_FILE ?? "";
  const token = tokenFile === "" ? "" : readToken(tokenFile);
  const missing = [
    ...(baseUrl === "" ? ["DISPATCH_URL is unset"] : []),
    ...(tokenFile === ""
      ? ["DISPATCH_TOKEN_FILE is unset"]
      : token === ""
        ? ["DISPATCH_TOKEN_FILE names a file that holds no token"]
        : []),
  ];
  if (missing.length > 0) {
    for (const kind of CENSUS_KINDS) console.log(`UNKNOWN ${kind}`);
    for (const line of missing)
      console.error(`${line}: the census sent no request and wrote no file`);
    process.exit(2);
  }
  const census = await takeCensus(dispatchReader({ baseUrl, token }), new Date());
  validateCensus(census);
  writeFileSync(out, `${JSON.stringify(census, null, 2)}\n`);
  for (const [kind, count] of countsOf(census)) console.log(`${kind} ${count}`);
}

if (import.meta.main) {
  main().catch((error: unknown) => {
    console.error(error instanceof Error ? error.message : String(error));
    process.exit(1);
  });
}
