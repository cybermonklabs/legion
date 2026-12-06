/** `DISPATCH_E2E_SHAPE=<started> bun run shapes:verify --shape <expected> [--subjects <file>]`, in
 *  `packages/dispatch`: starts one stack of the browser harness on the shape `<started>` and reads
 *  each count of the shape `<expected>` of `e2e/shapes.ts` back through that stack's server
 *  (dispatch://INFRA-7740/spec R3).
 *
 *  The stack is `startStacks(1)`'s, whose server starts on a clone of the shape's template that
 *  `dispatch-seed` makes (`e2e/harness-shape.ts`), so the `shape-seed` lines of the seed and the
 *  clone are on stderr above this command's own lines, and a log of `2>&1` holds both. It reads the
 *  stack's subjects file, and copies it to `--subjects` when that is given, an output. It reads
 *  each kind (`readShape`) through the stack's server with `dispatchReader` of `shapes/read.ts`,
 *  the census's one request function, with the harness's agent bearer, by the subjects' keys. It
 *  prints one line for each kind, `shapes-verify <kind> want <n> read <n>`, and then its verdict
 *  (`compareShape`): it exits 0 when every kind is equal, 1 naming each kind that differs with both
 *  counts, and 2 with `UNKNOWN` when it read zero rows of a kind the shape holds or read nothing at
 *  all, a read that failed included. A command line it cannot read, or a `DISPATCH_E2E_SHAPE` that
 *  names no shape, prints the usage and exits 2. Whatever the outcome, a SIGTERM, SIGINT or SIGHUP
 *  it was not started ignoring included, it stops the stack. */

import { copyFileSync, readFileSync } from "node:fs";
import { parseArgs } from "node:util";

import { armsStopListener } from "../../scripts/signal-ignores";
import { startStacks, stopStacks } from "../harness-pool";
import { harnessPort, harnessVariables } from "../harness-ports";
import { shapeVariable } from "../harness-shape";
import {
  isShapeName,
  type ShapeCounts,
  type ShapeName,
  shapeNamed,
  shapeNames,
  shapeSubjectsVariable,
} from "../shapes";
import { dispatchReader, idValue, keyValue, type Query, type RequestFunction } from "./read";

/** The harness's agent bearer, which `e2e/run-server.sh` pins as its server's
 *  `DISPATCH_AGENT_TOKEN` (`e2eAgentToken` of `e2e/api.ts`). That module is not imported here: it
 *  fixes the server's address the first time it is imported, before the stack has a port. */
export const harnessAgentToken = "e2e-token";

/** A list's page (`api/decode_v2.go:115-116`), an artifact page with blocks
 *  (`includedPageMax`, `api/envelope_v2.go:67`), and an event page (`maxEventReplay`), as the
 *  census reads them (`shapes/census.ts`). */
const LIST_PAGE = 200;
const ARTIFACT_PAGE = 20;
const EVENT_PAGE = 1_000;

const ASKS = "/api/v2/asks";
const EVENTS = "/api/v2/events";
const ISSUES = "/api/v2/issues";
const PROJECTS = "/api/v2/projects";
const PROJECT_ISSUES = "/api/v2/projects/{key}/issues";
const ISSUE_ARTIFACTS = "/api/v2/issues/{key}/artifacts";
const ISSUE_ASKS = "/api/v2/issues/{key}/asks";
const ISSUE_COMMENTS = "/api/v2/issues/{key}/comments";
const ISSUE_MESSAGES = "/api/v2/issues/{key}/messages";

/** A `#` candidate as #7051's `shapeCommentBody` writes one: `#` and a question block's id
 *  (`see #q1 for the decision.`) or an issue number (`the fix landed in #6225.`). */
const CANDIDATE = /(?:^|\s)#[\w-]+/;

/** The milliseconds of a day. */
const DAY_MS = 86_400_000;

/** What verify reads of a shape's subjects file (`ShapeSubjects` of
 *  packages/envoy/cmd/dispatch-seed/shape.go): the reader, P and M, every project, A and its spec,
 *  the session ids of the roster, the INFRA-1196-shaped issue, the copies by their names, and the
 *  day of the day's events. At the `empty` shape every key is "" and every list is empty. */
export interface Subjects {
  readonly reader: string;
  readonly project: string;
  readonly marker_project: string;
  readonly projects: readonly { readonly key: string }[];
  readonly subject_issue: string;
  readonly spec_slug: string;
  readonly spec_artifact_id: string;
  readonly roster_sessions: readonly string[];
  readonly largest_issue: string;
  readonly copies: Readonly<Record<string, string>>;
  readonly events_day: string;
}

/** Each kind verify read, by its name in `compareShape`'s lines, with its count. */
export type ShapeReading = Readonly<Record<string, number>>;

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

/** The string at `read[name]`, or a throw naming the subjects file and the field. */
function stringField(read: unknown, name: string, file: string): string {
  const value = member(read, name);
  if (typeof value !== "string") {
    throw new Error(`the subjects file ${file} holds no string ${name}`);
  }
  return value;
}

/** The subjects file `file`, as `dispatch-seed`'s template step writes it. A file that is no JSON,
 *  or that lacks a field verify reads, is refused, naming the file and the field. A list the seed
 *  writes as null, a Go slice it never filled, is read as empty. */
export function readSubjects(file: string): Subjects {
  const read: unknown = JSON.parse(readFileSync(file, "utf8"));
  const list = (name: string): unknown[] => {
    const value = member(read, name) ?? [];
    if (!Array.isArray(value)) throw new Error(`the subjects file ${file} holds no list ${name}`);
    return value;
  };
  const roster = list("roster_sessions");
  if (!roster.every((id): id is string => typeof id === "string")) {
    throw new Error(`the subjects file ${file} holds a roster session that is no id`);
  }
  const copies = member(read, "copies");
  if (typeof copies !== "object" || copies === null) {
    throw new Error(`the subjects file ${file} holds no copies`);
  }
  return {
    copies: Object.fromEntries(
      Object.keys(copies).map((name) => [name, stringField(copies, name, file)])
    ),
    events_day: stringField(read, "events_day", file),
    largest_issue: stringField(read, "largest_issue", file),
    marker_project: stringField(read, "marker_project", file),
    project: stringField(read, "project", file),
    projects: list("projects").map((project) => ({ key: stringField(project, "key", file) })),
    reader: stringField(read, "reader", file),
    roster_sessions: roster,
    spec_artifact_id: stringField(read, "spec_artifact_id", file),
    spec_slug: stringField(read, "spec_slug", file),
    subject_issue: stringField(read, "subject_issue", file),
  };
}

/** The `total` of one read. */
async function totalOf(
  request: RequestFunction,
  path: string,
  query: Query,
  params: Readonly<Record<string, string>> = {}
): Promise<number> {
  return countIn(await request("GET", path, query, params), "total", path);
}

/** Every item of a paged list, read `size` at a time by `offset` until a page comes back empty or
 *  the items reach the page's `total`, with the `total` the first page answered: the census's
 *  paging (`shapes/census.ts`). */
async function pagedItems(
  request: RequestFunction,
  path: string,
  query: Query,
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

/** The reads of the row `key` names, a project or an issue: each answers what a row that holds
 *  nothing answers, with no request sent, where `key` is "", as a subject of the `empty` shape is,
 *  so zero rows are read of each of its kinds. A path that names `{key}` is filled with it. */
function rowReads(request: RequestFunction, key: string) {
  const params = (path: string) => (path.includes("{key}") ? { key } : {});
  const items = (path: string, query: Query, size: number) =>
    key === ""
      ? Promise.resolve({ items: [] as unknown[], total: 0 })
      : pagedItems(request, path, query, size, params(path));
  return {
    items,
    total: async (path: string, query: Query) =>
      key === "" ? 0 : totalOf(request, path, query, params(path)),
    /** Its documents, each with its blocks, and its files, 20 to a page. */
    artifacts: async (): Promise<unknown[]> => {
      const { items: artifacts } = await items(
        ISSUE_ARTIFACTS,
        { include: "blocks" },
        ARTIFACT_PAGE
      );
      for (const artifact of artifacts) {
        const kind = member(artifact, "kind");
        if (kind !== "doc" && kind !== "file" && kind !== "image") {
          throw new Error(`${key} holds an artifact of the kind ${JSON.stringify(kind)}`);
        }
        if (kind === "doc" && !Array.isArray(member(artifact, "blocks"))) {
          throw new Error(`a document of ${key} answered no blocks to include=blocks`);
        }
      }
      return artifacts;
    },
  };
}

/** How many blocks of each type the document holds. */
function blockTypes(document: unknown): Map<string, number> {
  const types = new Map<string, number>();
  for (const block of listIn(document, "blocks", ISSUE_ARTIFACTS)) {
    const type = String(member(block, "type"));
    types.set(type, (types.get(type) ?? 0) + 1);
  }
  return types;
}

/** Whether `actor` is a session of `roster`. */
function isRosterSession(actor: unknown, roster: ReadonlySet<string>): boolean {
  const id = member(actor, "id");
  return member(actor, "kind") === "session" && typeof id === "string" && roster.has(id);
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

/** The day's events of a shape: the events from the newest down
 *  (`GET /api/v2/events?sort=-id&limit=1000`, paged by `before`) while each is dated in the UTC day
 *  `day` and its actor is one of the sessions of `roster`, stopping at the first that is not, or at
 *  the end of the log. The seed writes the day's events last, with the newest ids, each dated in its
 *  `events_day` with a roster session as its actor, and gives no other event of the shape such an
 *  actor (dispatch://INFRA-7740/spec R3); the document service's events, dated by the database's
 *  clock, stop the count whatever day the run falls on. A `day` that is "", as the `empty` shape's
 *  is, holds no event. */
export async function countRosterDayEvents(
  request: RequestFunction,
  { day, roster }: { readonly day: string; readonly roster: readonly string[] }
): Promise<number> {
  const start = day === "" ? Number.NaN : Date.parse(`${day}T00:00:00Z`);
  const sessions = new Set(roster);
  const query: Query = { limit: EVENT_PAGE, sort: "-id" };
  let count = 0;
  for (let before: number | undefined; ; ) {
    const page = listIn(
      await request(
        "GET",
        EVENTS,
        before === undefined ? query : { ...query, before: idValue(before) }
      ),
      "items",
      EVENTS
    );
    if (page.length === 0) return count;
    for (const event of page) {
      const time = eventTime(event);
      if (!(time >= start && time < start + DAY_MS)) return count;
      if (!isRosterSession(member(event, "actor"), sessions)) return count;
      count += 1;
    }
    before = countIn(page.at(-1), "id", EVENTS);
  }
}

/** The INFRA-3862-shaped subject issue A: its comments, those whose body writes a `#` candidate,
 *  its asks that no question block opens (its asks, the asks its question blocks open among them,
 *  less those), the asks its spec's question blocks open (`GET /api/v2/asks?source=artifact:<id>`,
 *  every state), and its spec's bytes, the markdown of the one document at its slug
 *  (`include=text`). */
async function readSubjectIssue(
  request: RequestFunction,
  subjects: Subjects
): Promise<Record<string, number>> {
  const key = subjects.subject_issue;
  const reads = rowReads(request, key);
  const comments = await reads.items(ISSUE_COMMENTS, {}, LIST_PAGE);
  const asks = await reads.total(ISSUE_ASKS, { limit: 1, state: "all" });
  const blockAsks =
    subjects.spec_artifact_id === ""
      ? 0
      : await totalOf(request, ASKS, {
          limit: 1,
          source: `artifact:${subjects.spec_artifact_id}`,
        });
  const specs =
    key === ""
      ? []
      : listIn(
          await request(
            "GET",
            ISSUE_ARTIFACTS,
            { include: "text", slug: subjects.spec_slug },
            { key }
          ),
          "items",
          ISSUE_ARTIFACTS
        ).filter(
          (artifact) =>
            member(artifact, "kind") === "doc" && member(artifact, "slug") === subjects.spec_slug
        );
  if (specs.length > 1) {
    throw new Error(`${key} holds ${specs.length} documents at the slug ${subjects.spec_slug}`);
  }
  const markdown = member(specs[0], "markdown");
  return {
    comments: comments.total,
    candidates: comments.items.filter((comment) => {
      const body = member(comment, "body");
      return typeof body === "string" && CANDIDATE.test(body);
    }).length,
    asks: asks - blockAsks,
    block_asks: blockAsks,
    spec_bytes: typeof markdown === "string" ? Buffer.byteLength(markdown) : 0,
  };
}

/** Each kind of the INFRA-1196-shaped issue `key`, read as the census reads it
 *  (`readLargestIssue`, `shapes/census.ts`), and its open asks, its asks less its answered and
 *  resolved asks, since each ask is in one of the three states. */
async function readLargestIssue(
  request: RequestFunction,
  key: string
): Promise<Record<string, number>> {
  const reads = rowReads(request, key);
  const documents = (await reads.artifacts()).filter(
    (artifact) => member(artifact, "kind") === "doc"
  );
  const specs = documents.filter((document) => member(document, "primary") === true);
  if (specs.length > 1) throw new Error(`${key} holds ${specs.length} documents with primary true`);
  const plans = documents.filter((document) => member(document, "role") === "plan");
  if (plans.length > 1) throw new Error(`${key} holds ${plans.length} plans`);
  const spec = blockTypes(specs[0] ?? { blocks: [] });
  const plan = blockTypes(plans[0] ?? { blocks: [] });
  // The sections of its decisions.md, read as the Decisions view reads them, beside the spec's
  // decision blocks.
  const decisionsMd = documents.some((document) => member(document, "role") === "decisions")
    ? await reads.total("/api/v2/issues/{key}/decisions", { limit: 1 })
    : 0;
  const { items: comments } = await reads.items(ISSUE_COMMENTS, {}, LIST_PAGE);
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
  const asks = await reads.total(ISSUE_ASKS, { limit: 1, state: "all" });
  const answered = await reads.total(ISSUE_ASKS, { limit: 1, state: "answered" });
  const resolved = await reads.total(ISSUE_ASKS, { limit: 1, state: "resolved" });
  return {
    requirements: spec.get("requirement") ?? 0,
    decisions: (spec.get("decision") ?? 0) + decisionsMd,
    questions: spec.get("ask") ?? 0,
    headings: spec.get("heading") ?? 0,
    paragraphs: spec.get("paragraph") ?? 0,
    tables: spec.get("table") ?? 0,
    checks: await reads.total("/api/v2/issues/{key}/checks", { limit: 1 }),
    plan_tasks: plan.get("plan_task") ?? 0,
    children: await reads.total(ISSUES, { limit: 1, parent: keyValue(key) }),
    asks,
    answered_asks: answered,
    resolved_asks: resolved,
    posts,
    replies,
    text_comments: textComments,
    messages: await reads.total(ISSUE_MESSAGES, { limit: 1 }),
    open_asks: asks - answered - resolved,
  };
}

/** Each kind of the copy `key` as the seed wrote it: its comments, and among them the replies to
 *  its oldest comment, the first the route lists; its asks, and among them those of `waiting`, the
 *  open asks that wait on the reader; its root messages, those from a session of `roster` being its
 *  threads and the others its messages; its children; its documents, their blocks and the blocks of
 *  its largest document; and its files, its uploads of kind `file` or `image`. */
async function readCopy(
  request: RequestFunction,
  key: string,
  waiting: readonly unknown[],
  roster: ReadonlySet<string>
): Promise<Record<string, number>> {
  const reads = rowReads(request, key);
  const comments = await reads.items(ISSUE_COMMENTS, {}, LIST_PAGE);
  const oldest = member(comments.items[0], "id");
  const messages = await reads.items(ISSUE_MESSAGES, {}, LIST_PAGE);
  const threads = messages.items.filter((message) =>
    isRosterSession(member(message, "author"), roster)
  ).length;
  const artifacts = await reads.artifacts();
  const blocks = artifacts
    .filter((artifact) => member(artifact, "kind") === "doc")
    .map((document) => listIn(document, "blocks", ISSUE_ARTIFACTS).length);
  return {
    comments: comments.total,
    asks: await reads.total(ISSUE_ASKS, { limit: 1, state: "all" }),
    messages: messages.total - threads,
    documents: blocks.length,
    document_blocks: blocks.reduce((sum, count) => sum + count, 0),
    largest_document_blocks: Math.max(0, ...blocks),
    files: artifacts.filter((artifact) => member(artifact, "kind") !== "doc").length,
    children: await reads.total(ISSUES, { limit: 1, parent: keyValue(key) }),
    replies: comments.items.filter(
      (comment) => typeof oldest === "string" && member(comment, "reply_to") === oldest
    ).length,
    threads,
    waiting_asks: key === "" ? 0 : waiting.filter((ask) => member(ask, "issue_key") === key).length,
  };
}

/** Each kind of the shape the stack's subjects name, read through the server `request` reaches,
 *  by the subjects' keys:
 *
 *  - `projects`, the projects; P's issues and open issues (`project_issues`,
 *    `project_open_issues`); each other project's, in the subjects' order
 *    (`other_projects[<n>].issues`, `.open_issues`); and M's (`marker_project.issues`,
 *    `.open_issues`);
 *  - the open asks (`inbox_open_asks`), those of them on no subject issue, which are A, the
 *    INFRA-1196-shaped issue and the copies (`other_open_asks`), and those waiting on the reader
 *    (`reader_waiting_asks`, `GET /api/v2/asks?state=open&waiting_on=<reader>`);
 *  - the roster (`roster_agents`), the day's events (`day_events`, `countRosterDayEvents`) and the
 *    priorities;
 *  - each kind of the INFRA-1196-shaped issue (`largest_issue.<kind>`) and of each copy
 *    (`copies.<name>.<kind>`);
 *  - and A's comments, `#` candidates, asks, block asks and spec bytes (`subject_issue.<kind>`).
 *
 *  A subject the file names as "" holds zero rows of each of its kinds, read with no request. */
export async function readShape(
  request: RequestFunction,
  subjects: Subjects
): Promise<ShapeReading> {
  const reading: [string, number][] = [];
  const add = (prefix: string, counts: Readonly<Record<string, number>>) => {
    for (const [kind, count] of Object.entries(counts)) reading.push([`${prefix}${kind}`, count]);
  };
  const projectCounts = async (key: string) => {
    const reads = rowReads(request, key);
    return {
      issues: await reads.total(PROJECT_ISSUES, { limit: 1 }),
      open_issues: await reads.total(PROJECT_ISSUES, { limit: 1, open: true }),
    };
  };

  reading.push(["projects", await totalOf(request, PROJECTS, { limit: LIST_PAGE })]);
  const project = await projectCounts(subjects.project);
  reading.push(["project_issues", project.issues], ["project_open_issues", project.open_issues]);
  const others = subjects.projects.filter(
    ({ key }) => key !== subjects.project && key !== subjects.marker_project
  );
  for (const [index, { key }] of others.entries()) {
    add(`other_projects[${index}].`, await projectCounts(key));
  }
  add("marker_project.", await projectCounts(subjects.marker_project));

  const subjectIssues = new Set(
    [subjects.subject_issue, subjects.largest_issue, ...Object.values(subjects.copies)].filter(
      (key) => key !== ""
    )
  );
  const open = await pagedItems(request, ASKS, { state: "open" }, LIST_PAGE);
  const waiting =
    subjects.reader === ""
      ? { items: [], total: 0 }
      : await pagedItems(request, ASKS, { state: "open", waiting_on: subjects.reader }, LIST_PAGE);
  reading.push(
    ["inbox_open_asks", open.total],
    [
      "other_open_asks",
      open.items.filter((ask) => {
        const key = member(ask, "issue_key");
        return typeof key !== "string" || !subjectIssues.has(key);
      }).length,
    ],
    ["reader_waiting_asks", waiting.total],
    ["roster_agents", await totalOf(request, "/api/v2/agents", { limit: 1 })],
    [
      "day_events",
      await countRosterDayEvents(request, {
        day: subjects.events_day,
        roster: subjects.roster_sessions,
      }),
    ],
    ["priorities", await totalOf(request, "/api/v2/priorities", { limit: 1 })]
  );

  add("largest_issue.", await readLargestIssue(request, subjects.largest_issue));
  const roster = new Set(subjects.roster_sessions);
  for (const [name, key] of Object.entries(subjects.copies)) {
    add(`copies.${name}.`, await readCopy(request, key, waiting.items, roster));
  }
  add("subject_issue.", await readSubjectIssue(request, subjects));
  return Object.fromEntries(reading);
}

/** Each kind of `shape` that verify reads, by the name `readShape` gives it, with the count the
 *  shape holds, in the order `readShape` reads them: the projects, P's issues, each other
 *  project's and M's, the open asks, the roster, the day's events, the priorities, the
 *  INFRA-1196-shaped issue, the copies and A. Every shape that holds a row holds M, one open
 *  issue, beside P and the other projects (`newShapePlan`, packages/envoy/cmd/dispatch-seed); the
 *  `empty` shape holds no project. The event rate is no row and is not read: it is the day's events
 *  over 86,400 seconds. */
export function wantedKinds(shape: ShapeCounts): readonly (readonly [string, number])[] {
  const projects: [string, number][] = [
    ["project_issues", shape.project_issues],
    ["project_open_issues", shape.project_open_issues],
    ...shape.other_projects.flatMap((other, index): [string, number][] => [
      [`other_projects[${index}].issues`, other.issues],
      [`other_projects[${index}].open_issues`, other.open_issues],
    ]),
  ];
  const others: [string, number][] = [
    ["inbox_open_asks", shape.inbox_open_asks],
    ["other_open_asks", shape.other_open_asks],
    ["reader_waiting_asks", shape.reader_waiting_asks],
    ["roster_agents", shape.roster_agents],
    ["day_events", shape.day_events],
    ["priorities", shape.priorities],
    ...Object.entries(shape.largest_issue).map(([kind, count]): [string, number] => [
      `largest_issue.${kind}`,
      count,
    ]),
    ...Object.entries(shape.copies).flatMap(([name, copy]) =>
      Object.entries(copy).map(([kind, count]): [string, number] => [
        `copies.${name}.${kind}`,
        count,
      ])
    ),
    ...Object.entries(shape.subject_issue).map(([kind, count]): [string, number] => [
      `subject_issue.${kind}`,
      count,
    ]),
  ];
  const holdsRows =
    shape.other_projects.length > 0 || [...projects, ...others].some(([, count]) => count > 0);
  return [
    ["projects", holdsRows ? shape.other_projects.length + 2 : 0],
    ...projects,
    ["marker_project.issues", holdsRows ? 1 : 0],
    ["marker_project.open_issues", holdsRows ? 1 : 0],
    ...others,
  ];
}

/** What `compareShape` makes of a reading: its lines and the exit they mean. */
export interface Verdict {
  readonly lines: readonly string[];
  readonly exit: 0 | 1 | 2;
}

/** Compares each kind of `expected` (`wantedKinds`) with what `read` holds of it, and each kind
 *  `read` holds beyond them with 0: one line for each kind, `shapes-verify <kind> want <n> read
 *  <n>` (`read nothing` where `read` holds none of it), then the verdict. Exit 0 where every kind
 *  is equal. Exit 2 where a kind the shape holds read zero rows or was not read, each named in a
 *  `shapes-verify UNKNOWN <kind> want <n> read <n>` line, or where `read` holds no kind at all.
 *  Else exit 1 where a kind differs. Each kind that differs and is not UNKNOWN is named in a
 *  `shapes-verify DIFFERS <kind> want <n> read <n>` line. */
export function compareShape(expected: ShapeCounts, read: ShapeReading): Verdict {
  if (Object.keys(read).length === 0) {
    return { exit: 2, lines: ["shapes-verify: UNKNOWN: nothing was read"] };
  }
  const wanted = wantedKinds(expected);
  const named = new Set(wanted.map(([kind]) => kind));
  const kinds = [
    ...wanted,
    ...Object.keys(read)
      .filter((kind) => !named.has(kind))
      .map((kind): [string, number] => [kind, 0]),
  ];
  const lines: string[] = [];
  const unknown: string[] = [];
  const differs: string[] = [];
  for (const [kind, want] of kinds) {
    const count = read[kind];
    const shown = `${kind} want ${want} read ${count ?? "nothing"}`;
    lines.push(`shapes-verify ${shown}`);
    if (count === undefined || (want > 0 && count === 0)) unknown.push(shown);
    else if (count !== want) differs.push(shown);
  }
  lines.push(
    ...unknown.map((shown) => `shapes-verify UNKNOWN ${shown}`),
    ...differs.map((shown) => `shapes-verify DIFFERS ${shown}`)
  );
  if (unknown.length > 0) {
    lines.push(
      `shapes-verify: UNKNOWN: ${unknown.length} of ${kinds.length} kinds read zero rows of a ` +
        "kind the shape holds, or were not read"
    );
    return { exit: 2, lines };
  }
  if (differs.length > 0) {
    lines.push(`shapes-verify: ${differs.length} of ${kinds.length} kinds differ`);
    return { exit: 1, lines };
  }
  lines.push(`shapes-verify: each of the ${kinds.length} kinds is equal`);
  return { exit: 0, lines };
}

const usage =
  `usage: ${shapeVariable}=<${shapeNames.join("|")}> bun run shapes:verify ` +
  `--shape <${shapeNames.join("|")}> [--subjects <file>]`;

/** The expected shape and the `--subjects` file, or the usage and exit 2. `parseArgs` refuses an
 *  unknown flag, a flag whose value is missing and a positional argument; the stack's shape comes
 *  from `DISPATCH_E2E_SHAPE`, which must name one. */
function readArguments(): { expected: ShapeName; subjectsOut: string | undefined } {
  try {
    const { values } = parseArgs({
      options: { shape: { type: "string" }, subjects: { type: "string" } },
      strict: true,
    });
    const { shape, subjects } = values;
    const started = process.env[shapeVariable] ?? "";
    if (shape === undefined || !isShapeName(shape) || !isShapeName(started) || subjects === "") {
      throw new Error(usage);
    }
    return { expected: shape, subjectsOut: subjects };
  } catch {
    console.error(usage);
    process.exit(2);
  }
}

/** Starts the stack, reads the shape back and prints the lines, and answers the exit. */
async function main(): Promise<number> {
  const { expected, subjectsOut } = readArguments();
  let stacksUp = false;
  // A signal's default action ends this process short of the `finally` below, so each of these
  // stops the stack and then sends the signal again. While the stack is up, the harness pool
  // answers SIGTERM and SIGHUP itself (`e2e/harness-pool.ts`) and sends the signal again, which
  // then finds this listener alone. A signal this process was started with ignored gets no
  // listener, as the pool arms none (`scripts/signal-ignores.ts`): `e2e/tools/tab-work.ts`'s rule.
  const endSignals = ["SIGTERM", "SIGINT", "SIGHUP"] as const;
  let ending = false;
  const onEndSignal = (signal: (typeof endSignals)[number]): void => {
    if (ending || process.listenerCount(signal) > 1) return;
    ending = true;
    void (async () => {
      if (stacksUp) await stopStacks(false);
      for (const each of endSignals) process.off(each, onEndSignal);
      process.kill(process.pid, signal);
    })();
  };
  for (const signal of endSignals) {
    if (armsStopListener(signal)) process.on(signal, onEndSignal);
  }
  try {
    // The stack's server starts on a clone of the shape's template, which the harness makes with
    // `dispatch-seed` (e2e/harness-shape.ts); this command seeds and migrates nothing itself.
    const [stack] = await startStacks(1);
    stacksUp = true;
    if (stack === undefined) throw new Error("the harness started no stack");
    const subjectsFile = stack.env[shapeSubjectsVariable];
    if (subjectsFile === undefined) throw new Error("the stack names no subjects file");
    if (subjectsOut !== undefined) copyFileSync(subjectsFile, subjectsOut);
    const { port } = harnessPort(stack.env, harnessVariables.dispatch);
    const { request } = dispatchReader({
      baseUrl: `http://127.0.0.1:${port}`,
      token: harnessAgentToken,
    });
    const verdict = compareShape(
      shapeNamed(expected),
      await readShape(request, readSubjects(subjectsFile))
    );
    for (const line of verdict.lines) console.log(line);
    return verdict.exit;
  } catch (error) {
    console.log(
      `shapes-verify: UNKNOWN: ${error instanceof Error ? error.message : String(error)}`
    );
    return 2;
  } finally {
    if (stacksUp) await stopStacks(false);
    for (const signal of endSignals) process.off(signal, onEndSignal);
  }
}

if (import.meta.main) process.exit(await main());
