/*
 * The seeds the lab measures the issue page, the Board and the label picker on
 * (dispatch://INFRA-5939, `t-measure-lab`): one project of INFRA's shape and one issue of
 * INFRA-1196's workload. Only production's counts and the lengths of its text are copied, read
 * with GET alone through `dispatch proxy` with the `Dispatch-Trees: 1` header the web app sends:
 * every word here is generated, and no text names a production key. Each seed reads its own reads
 * back and fails, naming the read, where it falls short of production's bytes (`expectAtLeast`):
 * a seed smaller than production would let a bound pass that production breaks.
 *
 * Which writes go by SQL, and why: the 9,230 issues of INFRA's shape; the workload's comments
 * with their events (`writeCommentsWithEvents`, whose file says why); and the older versions of
 * its documents and files, which the issue read lists and no read draws but by number. The API
 * writes each at about 0.3 s, which would take most of an hour; nothing else writes those rows.
 * Everything else goes through the API, as a person or a session writes it, ten at a time.
 */

import type { Actor } from "../web/src/api/types";
import {
  answerAsk,
  baseUrlOf,
  createAsk,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  declineAsk,
  recordCheckResult,
  resolveAsk,
  uploadIssueFile,
  userHeaders,
} from "./api";
import { authorLiteral } from "./inbox-threads";
import { asPlanner, plannerActor } from "./issue-layout-seed-support";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { sql } from "./psql";
import {
  awaitBlockIndexCursor,
  awaitBlockIndexDrained,
  tenAtATime,
  writeCommentsWithEvents,
} from "./scale-seed";
import { sqlLiteral } from "./seed";

/** INFRA's issue list as `GET /api/v1/issues?project=INFRA` answered it on 2026-12-17 at 05:05Z
 *  and again at 12:43Z: its issues by status, how many labels each holds, its distinct labels,
 *  and the whole answer's bytes. */
export const INFRA_SHAPE = {
  bytes: 12_238_783,
  /** Of 9,235 issues read at 12:43Z: 7,028 with no label, 2,034 with one, 170 with two, 3 with
   *  three. */
  labelsPerIssue: [7_028, 2_034, 170, 3],
  labels: 37,
  statuses: {
    backlog: 392,
    done: 7_436,
    icebox: 16,
    in_progress: 517,
    needs_review: 58,
    retro: 56,
    testing: 126,
    todo: 416,
    triage: 213,
  },
  /** The share of issues under a parent (6,506 of 9,235) and with a priority (4,417). */
  withParent: 6_506 / 9_235,
  withPriority: 4_417 / 9_235,
} as const;

/** The lengths of a text field at production's 0th, 25th, 50th, 75th, 90th, 99th and 100th
 *  percentiles, read at 12:43Z: INFRA's issue titles. */
const TITLE_LENGTHS = [11, 93, 113, 135, 156, 300, 420] as const;
const QUANTILES = [0, 0.25, 0.5, 0.75, 0.9, 0.99, 1] as const;
const RANK_TAIL = 93;

/** The length at `share` of the way through a field's lengths, read between production's
 *  percentiles. */
export function lengthAt(lengths: readonly number[], share: number): number {
  for (let index = 1; index < QUANTILES.length; index += 1) {
    const upper = QUANTILES[index] as number;
    if (share <= upper) {
      const lower = QUANTILES[index - 1] as number;
      const from = lengths[index - 1] as number;
      const to = lengths[index] as number;
      return Math.round(from + ((to - from) * (share - lower)) / (upper - lower));
    }
  }
  return lengths.at(-1) as number;
}

const WORDS = [
  "measure",
  "the",
  "board",
  "reads",
  "column",
  "page",
  "of",
  "cards",
  "a",
  "label",
  "picker",
  "draws",
  "each",
  "row",
  "once",
  "and",
  "keeps",
  "its",
  "place",
  "when",
  "count",
  "arrives",
  "server",
  "answers",
] as const;

/** `length` characters of generated words, starting at word `seed`. */
export function wordsOf(length: number, seed: number): string {
  let text = "";
  for (let index = seed; text.length < length; index += 1) {
    text += `${text === "" ? "" : " "}${WORDS[index % WORDS.length]}`;
  }
  return text.slice(0, length).trimEnd() || "x";
}

/** The 37 labels of INFRA's shape, of two to sixteen characters as INFRA's are. */
export const LABELS = [
  "ux",
  "ci",
  "api",
  "web",
  "cli",
  "docs",
  "perf",
  "sync",
  "auth",
  "data",
  "nats",
  "proof",
  "board",
  "inbox",
  "model",
  "merge",
  "build",
  "agent",
  "costs",
  "fleet",
  "grade",
  "specs",
  "reads",
  "store",
  "index",
  "views",
  "notes",
  "rules",
  "audit",
  "tests",
  "login",
  "table",
  "pages",
  "drafts",
  "search",
  "release",
  "incident-review",
] as const;

/** The person every seeded issue is assigned to, and who reads the seeds. */
export const SEED_READER = "alice";

/** The decoded bytes of `path`'s answer as the web app asks for it, with its display trees. */
export async function readBytes(path: string, login = SEED_READER): Promise<number> {
  const response = await fetch(new URL(path, baseUrlOf()), {
    headers: { ...(await userHeaders(login)), "Dispatch-Trees": "1" },
  });
  if (!response.ok) throw new Error(`GET ${path} answered ${response.status}`);
  return (await response.arrayBuffer()).byteLength;
}

/** Fails, naming the read, unless the seed's answer to it is at least production's. */
export async function expectAtLeast(
  name: string,
  path: string,
  production: number
): Promise<number> {
  const bytes = await readBytes(path);
  if (bytes < production) {
    throw new Error(
      `the seed's ${name} (${path}) is ${bytes} bytes, short of production's ${production}: grow the seed in that read`
    );
  }
  return bytes;
}

/** The writers of INFRA's shape: three quarters agent sessions, as most of INFRA's issues are
 *  written, each with the origin a session's actor carries, and the rest people. */
function creatorOf(number: number): Actor {
  if (number % 4 === 0) return { id: SEED_READER, kind: "user", proven: true };
  return {
    id: `0000a253-ec00-7000-8000-${String(number).padStart(12, "0")}`,
    kind: "session",
    origin: {
      cwd: `/work/worktrees/legion/load-${number % 211}/packages/dispatch/${wordsOf(40, number)}`,
      host: `dev-box-${wordsOf(12, number)}-${number % 17}`,
      machine: `machine-${wordsOf(16, number + 1)}-${number % 23}`,
      pane: `%${number % 97}`,
      session_title: wordsOf(260, number + 3),
      tmux: `load-${wordsOf(12, number + 2)}-${number % 31}`,
    },
    proven: true,
  } as Actor;
}

/** One issue of INFRA's shape, number `number` of `total`, in `status`. */
function issueRow(project: string, number: number, total: number, status: string): string {
  const share = ((number * 7_919) % total) / total;
  const labelDraw = (number * 104_729) % total;
  const [none, one, two] = INFRA_SHAPE.labelsPerIssue;
  const scale = total / INFRA_SHAPE.labelsPerIssue.reduce((sum, count) => sum + count, 0);
  const labelCount =
    labelDraw < none * scale
      ? 0
      : labelDraw < (none + one) * scale
        ? 1
        : labelDraw < (none + one + two) * scale
          ? 2
          : 3;
  const labels = Array.from(
    { length: labelCount },
    (_value, index) => LABELS[(number + index * 11) % LABELS.length]
  );
  // A parent is an earlier issue, so every parent exists when its child is written.
  const parent =
    number > 1 && (number * 6_007) % 1_000 < INFRA_SHAPE.withParent * 1_000
      ? sqlLiteral(`${project}-${1 + ((number * 31) % (number - 1))}`)
      : "null";
  const priority =
    (number * 3_571) % 1_000 < INFRA_SHAPE.withPriority * 1_000 ? String(number % 4) : "null";
  return `(${[
    sqlLiteral(`${project}-${number}`),
    sqlLiteral(project),
    String(number),
    sqlLiteral(
      `Load ${number}: ${wordsOf(Math.max(1, lengthAt(TITLE_LENGTHS, share) - 12), number)}`
    ),
    sqlLiteral(status),
    `array[${labels.map((label) => sqlLiteral(label)).join(",")}]::text[]`,
    parent,
    `${sqlLiteral(JSON.stringify(creatorOf(number)))}::jsonb`,
    sqlLiteral(SEED_READER),
    priority,
    // INFRA's ranks are fractional ones about 100 characters long, by the bytes its list carries
    // for them (982,025 for 9,235 issues): a fixed tail keeps the order the head gives.
    sqlLiteral(`a${number.toString(36).padStart(6, "0")}${"V".repeat(RANK_TAIL)}`),
    status === "done" ? `now() - interval '${number} minutes'` : "null",
  ].join(", ")})`;
}

/**
 * A project of INFRA's shape: 9,230 issues by INFRA's statuses, holding INFRA's 37 labels as
 * often as INFRA's issues hold them, written in one transaction by SQL, then read back through the
 * issue list, which must answer at least INFRA's bytes. Answers the project and one issue of it.
 */
export async function seedProjectInfraShape(
  project = "BIG"
): Promise<{ project: string; issueKey: string }> {
  await createProject({ key: project, name: "A project of a large team's shape" });
  const statuses = Object.entries(INFRA_SHAPE.statuses).flatMap(([status, count]) =>
    Array.from({ length: count }, () => status)
  );
  const total = statuses.length;
  const rows = statuses.map((status, index) => issueRow(project, index + 1, total, status));
  const statements = ["begin"];
  for (let start = 0; start < rows.length; start += 500) {
    statements.push(
      `insert into issues (key, project_key, number, title, status, labels, parent_key, created_by, assignee, priority, rank, closed_at)
       values ${rows.slice(start, start + 500).join(",\n")}`
    );
  }
  statements.push(
    `update projects set next_number = ${total + 1} where key = ${sqlLiteral(project)}`,
    "commit"
  );
  await sql(...statements);
  await expectAtLeast("issue list", `/api/v1/issues?project=${project}`, INFRA_SHAPE.bytes);
  return { issueKey: `${project}-${statuses.indexOf("in_progress") + 1}`, project };
}

/** INFRA-1196's workload, read on 2026-12-17 at 09:15Z with `Dispatch-Trees: 1` (the plan's
 *  Global Constraints), its shape read again at 12:40Z: each read's bytes, and what they hold. */
export const ISSUE_1196 = {
  reads: {
    artifacts: 1_662_342,
    asks: 1_089_523,
    comments: 3_441_201,
    coverage: 461_028,
    decisions: 777_984,
    events: 663_728,
    issue: 1_690_183,
    messages: 40_003,
    references: 7_243_386,
    results: 2_353_494,
  },
  children: 82,
  /** The versions of each of its 71 documents, the most first. */
  documentVersions: [
    736,
    522,
    200,
    137,
    40,
    24,
    19,
    13,
    11,
    11,
    7,
    7,
    5,
    5,
    4,
    3,
    3,
    3,
    3,
    ...Array(11).fill(2),
    ...Array(41).fill(1),
  ] as readonly number[],
  images: { count: 581, versions: 909 },
  files: { count: 52, versions: 134 },
  blocks: { plan: 199, spec: 638, verification: 271 },
  requirements: 83,
  checks: 110,
  results: 434,
  /** Comments: 705, 374 of them replies and 129 in an ask's thread, their bodies' lengths at
   *  `QUANTILES`. */
  comments: {
    count: 705,
    lengths: [0, 486, 909, 1_655, 2_489, 7_602, 30_091],
    onAsks: 129,
    replies: 374,
  },
  /** Asks: 78, 63 answered and 15 resolved, 181 options in all; their questions' lengths at the
   *  0th, 50th, 90th and 100th percentiles were 144, 1,124, 2,196 and 2,701, and the 25th, 75th
   *  and 99th here are read between them. */
  asks: {
    answered: 58,
    count: 78,
    declined: 5,
    lengths: [144, 640, 1_124, 1_660, 2_196, 2_650, 2_701],
  },
  messages: 12,
  /** The references read: 1,209 nodes its own content links to, and 4,611 that link to it. */
  links: { in: 4_611, out: 1_209 },
} as const;

/** The requirements of each child's spec: the nodes the workload's own documents link out to,
 *  beside the children themselves (82 + 82 × 14 = 1,230). */
const CHILD_REQUIREMENTS = 14;
/** The length of a paragraph that links, which the references read quotes beside the link. */
const LINKING_PARAGRAPH = 700;
/** The workload's comments written right after its issue, in the events read's first page, and
 *  the length of each. */
const EARLY_COMMENTS = 40;
const EARLY_COMMENT_LENGTH = 8_000;
/** The length of each comment that cites the workload, which the references read quotes. */
const CITING_LENGTH = 1_400;

/** The lengths the seed runs of 2026-12-17 (14:19Z to 14:50Z) showed each read needs to reach
 *  production's bytes: a requirement's text, which coverage reads with its tree; an older
 *  version's summary, which the issue read and the artifact list carry for every version; a
 *  comment's body against production's lengths; an answer, which the decisions read quotes; a
 *  result's observed words, which the results read carries. */
const REQUIREMENT_LENGTH = 2_800;
const VERSION_SUMMARY_LENGTH = 420;
const COMMENT_SCALE = 1.5;
const ANSWER_LENGTH = 1_700;
const OBSERVED_LENGTH = 2_800;

const FIGURE_BYTES = new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64"));

function paragraphs(count: number, seed: number, length: number): string[] {
  return Array.from({ length: count }, (_value, index) => wordsOf(length, seed + index));
}

/** A spec of `requirements` requirement blocks and generated paragraphs to `blocks` blocks. */
function sizedSpec(requirements: number, blocks: number, seed: number): string {
  const parts = Array.from(
    { length: requirements },
    (_value, index) =>
      `:::requirement{#r-${index + 1}}\n**R${index + 1}.** ${wordsOf(REQUIREMENT_LENGTH, seed + index)}\n:::`
  );
  parts.push(...paragraphs(blocks - requirements, seed, 320));
  return `${parts.join("\n\n")}\n`;
}

function sizedVerification(key: string, blocks: number): string {
  const checks = Array.from({ length: ISSUE_1196.checks }, (_value, index) => {
    const serves = `dispatch://${key}/spec#b-r-${(index % ISSUE_1196.requirements) + 1}`;
    return (
      `:::check{#c-${index + 1} serves="${serves}" surface="cli" run="bun run test:web web/src/load-${index + 1}.test.ts" when="before_merge"` +
      ` negative_control="${wordsOf(300, index)}"}\n${wordsOf(1_400, index + 5)}\n:::`
    );
  });
  checks.push(...paragraphs(blocks - ISSUE_1196.checks, 7, 320));
  return `${checks.join("\n\n")}\n`;
}

function sizedPlan(key: string, blocks: number): string {
  const tasks = Array.from(
    { length: 60 },
    (_value, index) =>
      `:::plan_task{#t-${index + 1} serves="dispatch://${key}/spec#b-r-${(index % ISSUE_1196.requirements) + 1}"}\n${wordsOf(900, index + 9)}\n:::`
  );
  tasks.push(...paragraphs(blocks - tasks.length, 11, 320));
  return `${tasks.join("\n\n")}\n`;
}

/** Older versions of `artifact` below the one it holds, so the newest stays the one the API wrote:
 *  its numbers move up by `older`, and the older ones take 1 to `older`, each with an author and a
 *  summary of the length INFRA-1196's carry. */
function olderVersions(artifact: string, older: number, binary: boolean): string[] {
  if (older <= 0) return [];
  const id = sqlLiteral(artifact);
  const authors = sqlLiteral(
    JSON.stringify([{ id: "0000a253-ec00-7000-8000-000000001196", kind: "session" }])
  );
  return [
    `update artifact_versions set number = number + ${older} where artifact_id = ${id}`,
    `insert into artifact_versions (artifact_id, number, markdown, content, mime, size, sha256, authors, named, summary, created_at)
     select v.artifact_id, g, ${binary ? "null" : `'Version ' || g || '.'`}, ${binary ? "v.content" : "null"},
            v.mime, v.size, v.sha256, ${authors}::jsonb, g % 5 = 0,
            'Version ' || g || ': ' || ${sqlLiteral(wordsOf(VERSION_SUMMARY_LENGTH, older))},
            now() - (${older} - g + 1) * interval '1 hour'
     from generate_series(1, ${older}) g
     cross join (select * from artifact_versions where artifact_id = ${id} order by number desc limit 1) v`,
  ];
}

/** `total` shared across `count` items as evenly as whole numbers allow, the first ones taking
 *  one more. */
function spread(total: number, count: number): number[] {
  const shares = Array.from(
    { length: count },
    (_value, index) => Math.floor(total / count) + (index < total % count ? 1 : 0)
  );
  return shares;
}

/** The comments of the workload: roots and replies, a reply's thread its root's, and the
 *  comments in an ask's thread naming that ask, their bodies at INFRA-1196's lengths, every
 *  sixth linking to a child. */
async function writeWorkloadComments(
  key: string,
  asks: readonly string[],
  children: readonly string[]
) {
  const { lengths, onAsks, replies } = ISSUE_1196.comments;
  const count = ISSUE_1196.comments.count - EARLY_COMMENTS;
  const rows = Array.from({ length: count }, (_value, index) => {
    const length = Math.round(lengthAt(lengths, ((index * 7_919) % count) / count) * COMMENT_SCALE);
    const link =
      index % 6 === 0
        ? ` See [part ${index}](dispatch://${children[index % children.length]}).`
        : "";
    const body = `${wordsOf(Math.max(1, length), index)}${link}`;
    const author =
      index % 3 === 0
        ? authorLiteral(plannerActor)
        : authorLiteral({ id: SEED_READER, kind: "user" });
    const ask = index < onAsks ? sqlLiteral(asks[index % asks.length] ?? "") : "null";
    return `(${index + 1}, ${sqlLiteral(body)}, ${author}, ${ask})`;
  });
  const issue = sqlLiteral(key);
  const roots = count - replies;
  return writeCommentsWithEvents(
    key,
    count,
    `source (n, body, author, ask_id) as (values ${rows.join(",\n")}),
     roots as (
       insert into comments (issue_key, author, body, ask_id, created_at)
       select ${issue}, s.author::jsonb, s.body, s.ask_id::uuid, now() - (${count} - s.n) * interval '1 minute'
       from source s where s.n <= ${roots}
       returning id, author, body, reply_to, answers, ask_id, null::text as turn, created_at
     ),
     ranked as (select id, row_number() over (order by created_at) as r from roots),
     replies as (
       insert into comments (issue_key, author, body, reply_to, answers, ask_id, created_at)
       select ${issue}, s.author::jsonb, s.body, ranked.id, ranked.id, s.ask_id::uuid,
              now() - (${count} - s.n) * interval '1 minute'
       from source s join ranked on ranked.r = 1 + (s.n % ${roots}) where s.n > ${roots}
       returning id, author, body, reply_to, answers, ask_id, null::text as turn, created_at
     ),
     written as (select * from roots union all select * from replies)`
  );
}

/** The workload's oldest comments, written right after the issue: the events read pages the log
 *  from its start (`events?limit=200`), and INFRA-1196's first page holds 30 comments among its
 *  documents' events, so these long roots stand in its first page. */
function writeEarlyComments(key: string) {
  const issue = sqlLiteral(key);
  return writeCommentsWithEvents(
    key,
    EARLY_COMMENTS,
    `written as (
       insert into comments (issue_key, author, body, created_at)
       select ${issue}, ${authorLiteral(plannerActor)},
              ${sqlLiteral("Early note ")} || g || ': ' || ${sqlLiteral(wordsOf(EARLY_COMMENT_LENGTH, 3))},
              now() - (${EARLY_COMMENTS} - g + 1) * interval '1 second'
       from generate_series(1, ${EARLY_COMMENTS}) g
       returning id, author, body, reply_to, answers, ask_id, null::text as turn, created_at
     )`
  );
}

/**
 * The nodes that link to the workload: one comment on each of the first `ISSUE_1196.links.in`
 * issues of `citing`, each citing the workload's issue or a requirement of its spec, written in
 * one transaction as `writeCommentsWithEvents` writes one issue's (its file says why): each issue's
 * `last_seq` moves on by one and its comment's `comment.created` event takes that `seq`.
 */
async function writeCitingComments(citing: string, key: string): Promise<void> {
  const project = sqlLiteral(citing);
  const body = sqlLiteral(`${wordsOf(CITING_LENGTH, 11)} Cites `);
  const payload = `jsonb_build_object(
      'id', w.id::text, 'issue_key', w.issue_key, 'artifact_id', null, 'author', w.author,
      'body', w.body, 'anchor', null, 'reply_to', null, 'answers', null, 'ask_id', null,
      'turn', null, 'resolved', false, 'resolved_by', null, 'resolved_at', null, 'edited_at', null,
      'deleted_at', null, 'deleted_by', null, 'suggestion', null,
      'created_at', to_char(w.created_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
      'mentions', '[]'::jsonb, 'deliveries', '[]'::jsonb, 'reply_block', null,
      'artifact_name', '', 'suppress_route', false)`;
  const out = await sql(
    "begin",
    "select pg_current_xact_id()",
    `select setval('events_id_seq', greatest(nextval('events_id_seq'),
       (select coalesce(max(event_id), 0) + 1 from block_index_event_cursors)))`,
    `with targets as (
       select key, number from issues where project_key = ${project} order by number limit ${ISSUE_1196.links.in}
     ),
     written as (
       insert into comments (issue_key, author, body, created_at)
       select t.key, ${authorLiteral(plannerActor)},
              ${body} || case when t.number % 2 = 0 then ${sqlLiteral(`[the measure](dispatch://${key}).`)}
                              else '[its requirement](dispatch://' || ${sqlLiteral(key)} || '/spec#b-r-' || (1 + t.number % ${ISSUE_1196.requirements}) || ').' end,
              now()
       from targets t
       returning id, issue_key, author, body, created_at
     ),
     bumped as (
       update issues i set last_seq = i.last_seq + 1 from written w where i.key = w.issue_key
       returning i.key, i.last_seq
     ),
     logged as (
       insert into events (issue_key, seq, type, actor, payload, notify, published_at)
       select w.issue_key, b.last_seq, 'comment.created', w.author, ${payload}, false, now()
       from written w join bumped b on b.key = w.issue_key
       returning seq
     )
     select 'cited=' || count(*) from logged`,
    "commit"
  );
  if (!out.includes(`cited=${ISSUE_1196.links.in}`)) {
    throw new Error(
      `the citing comments wrote ${JSON.stringify(out.trim())}, not ${ISSUE_1196.links.in}`
    );
  }
}

/** Keys of the first `count` issues of `project`, as the INFRA-shape seed numbers them. */
function issuesOf(project: string, count: number): string[] {
  return Array.from({ length: count }, (_value, index) => `${project}-${index + 1}`);
}

/**
 * One issue of INFRA-1196's workload in a project of its own: its 82 children, each with a spec
 * of 14 requirements; its spec, Verification document and plan of INFRA-1196's blocks; its other
 * documents, its images and its files, with their versions; its asks, answered, declined and
 * resolved as INFRA-1196's are; its checks' results, its messages and its comments. The
 * references read lists each node once, a document for every block of it, so its own documents
 * link out to the children and to issues of `citing`, a project of INFRA's shape seeded first
 * (`seedProjectInfraShape`), and one comment on each of 4,611 of those issues cites it. It waits
 * for the block index to take everything in, then reads each read back against production's
 * bytes. Answers the issue.
 */
export async function seedIssue1196Workload(
  citing: string,
  project = "LOAD"
): Promise<{ key: string }> {
  await createProject({ key: project, name: "One issue of a large workload" });
  await awaitBlockIndexCursor();
  const issue = await createIssue({
    force: true,
    project,
    spec: sizedSpec(ISSUE_1196.requirements, ISSUE_1196.blocks.spec, 1),
    title: "Measure the page an issue of the largest workload draws",
  });
  const key = issue.key;
  await writeEarlyComments(key);
  const children = (
    await tenAtATime(ISSUE_1196.children, (index) =>
      createIssue({
        force: true,
        parent: key,
        project,
        spec: sizedSpec(CHILD_REQUIREMENTS, CHILD_REQUIREMENTS, 100 + index),
        title: `Part ${index + 1}: ${wordsOf(80, index)}`,
      })
    )
  ).map((child) => child.key);
  const verification = await createIssueArtifact(key, {
    content: sizedVerification(key, ISSUE_1196.blocks.verification),
    name: "verification.md",
  });
  const plan = await createIssueArtifact(key, {
    content: sizedPlan(key, ISSUE_1196.blocks.plan),
    name: "plan.md",
  });
  // The nodes the workload's own documents link to: each child, and issues of the citing project.
  const targets = [
    ...children.map((child) => `dispatch://${child}`),
    ...issuesOf(citing, ISSUE_1196.links.out).map((other) => `dispatch://${other}`),
  ];
  const others = ISSUE_1196.documentVersions.length - 3;
  const perDocument = spread(Math.max(ISSUE_1196.links.out, targets.length), others);
  let linked = 0;
  const documents = await tenAtATime(others, (index) => {
    const count = perDocument[index] ?? 0;
    const from = perDocument.slice(0, index).reduce((sum, share) => sum + share, 0);
    linked += count;
    const body = Array.from(
      { length: count },
      (_value, offset) =>
        `${wordsOf(LINKING_PARAGRAPH, from + offset)} See [this part](${targets[(from + offset) % targets.length]}).`
    );
    return createIssueArtifact(key, {
      content: `${body.join("\n\n") || wordsOf(320, index)}\n`,
      name: `record-${String(index + 1).padStart(2, "0")}.md`,
    });
  });
  if (linked < ISSUE_1196.links.out)
    throw new Error(
      `the workload's documents link to ${linked} nodes, short of ${ISSUE_1196.links.out}`
    );
  const uploads = await tenAtATime(ISSUE_1196.images.count + ISSUE_1196.files.count, (index) => {
    const image = index < ISSUE_1196.images.count;
    return uploadIssueFile(key, {
      bytes: FIGURE_BYTES,
      contentType: image ? "image/png" : "application/octet-stream",
      name: image ? `figure-${index + 1}.png` : `trace-${index + 1}.bin`,
    });
  });
  await writeCitingComments(citing, key);
  // Versions: the most to the spec, the Verification document and the plan, then the others in
  // order; the images' and files' beyond their first spread over them.
  const documentIds = [
    issue.primary_artifact_id ?? "",
    verification.artifact.id,
    plan.artifact.id,
    ...documents.map(({ artifact }) => artifact.id),
  ];
  const imageIds = uploads.slice(0, ISSUE_1196.images.count).map(({ artifact }) => artifact.id);
  const fileIds = uploads.slice(ISSUE_1196.images.count).map(({ artifact }) => artifact.id);
  const imageExtra = spread(ISSUE_1196.images.versions - ISSUE_1196.images.count, imageIds.length);
  const fileExtra = spread(ISSUE_1196.files.versions - ISSUE_1196.files.count, fileIds.length);
  await sql(
    "begin",
    ...documentIds.flatMap((id, index) =>
      olderVersions(id, (ISSUE_1196.documentVersions[index] ?? 1) - 1, false)
    ),
    ...imageIds.flatMap((id, index) => olderVersions(id, imageExtra[index] ?? 0, true)),
    ...fileIds.flatMap((id, index) => olderVersions(id, fileExtra[index] ?? 0, true)),
    "commit"
  );
  const { answered, count, declined, lengths } = ISSUE_1196.asks;
  const asks = await tenAtATime(count, async (index) => {
    const ask = await createAsk(
      key,
      {
        options: [
          { label: "Ship" },
          { label: "Hold" },
          ...(index % 3 === 0 ? [{ label: "Split" }] : []),
        ],
        question: `${wordsOf(lengthAt(lengths, ((index * 31) % count) / count), index).slice(0, 999)}?`,
      },
      asPlanner
    );
    if (index < answered)
      await answerAsk(ask.id, {
        expected_edited_at: null,
        selected: ["Ship"],
        text: wordsOf(ANSWER_LENGTH, index),
      });
    else if (index < answered + declined) await declineAsk(ask.id, { note: wordsOf(200, index) });
    else await resolveAsk(ask.id, { kind: "resolved", reason: wordsOf(200, index) }, asPlanner);
    return ask.id;
  });
  const perCheck = [
    ...Array(10).fill(22),
    ...spread(ISSUE_1196.results - 220, ISSUE_1196.checks - 10),
  ];
  await tenAtATime(ISSUE_1196.checks, async (check) => {
    for (let result = 0; result < (perCheck[check] ?? 0); result += 1) {
      await recordCheckResult(key, {
        check: `c-${check + 1}`,
        commit: (check * 100 + result + 1).toString(16).padStart(40, "a"),
        negative_control: wordsOf(450, check + result),
        observed: wordsOf(OBSERVED_LENGTH, check * 7 + result),
        role: "tester",
        run: `bun run test:web web/src/load-${check + 1}.test.ts ${wordsOf(150, result)}`,
        surface: "cli",
        verdict: result % 9 === 0 ? "fail" : "pass",
      });
    }
  });
  await tenAtATime(ISSUE_1196.messages, (index) =>
    createMessage(
      key,
      { body: wordsOf(Math.ceil(ISSUE_1196.reads.messages / ISSUE_1196.messages), index) },
      asPlanner
    )
  );
  await writeWorkloadComments(key, asks, children);
  await awaitBlockIndexDrained([key, ...children, ...issuesOf(citing, ISSUE_1196.links.in)]);
  const reads = ISSUE_1196.reads;
  const paths: Record<keyof typeof reads, string> = {
    artifacts: `/api/v1/issues/${key}/artifacts`,
    asks: `/api/v1/issues/${key}/asks?state=all&thread=1`,
    comments: `/api/v1/issues/${key}/comments`,
    coverage: `/api/v1/issues/${key}/coverage`,
    decisions: `/api/v1/issues/${key}/decisions`,
    events: `/api/v1/issues/${key}/events?limit=200`,
    issue: `/api/v1/issues/${key}`,
    messages: `/api/v1/issues/${key}/messages`,
    references: `/api/v1/issues/${key}/references?versions=latest`,
    results: `/api/v1/issues/${key}/results`,
  };
  const measured = await Promise.all(
    Object.entries(paths).map(async ([read, path]) => ({
      bytes: await readBytes(path),
      production: reads[read as keyof typeof reads],
      read,
    }))
  );
  const references = (await (
    await fetch(new URL(paths.references, baseUrlOf()), { headers: await userHeaders(SEED_READER) })
  ).json()) as { links?: unknown[]; linked_from?: unknown[]; members?: unknown[] };
  const graph = await sql(
    `select from_kind || '>' || to_kind || '=' || count(*) from refs group by from_kind, to_kind
     union all select 'block_refs=' || count(*) from block_refs
     union all select 'comment_block_refs=' || count(*) from comment_block_refs
     union all select 'document_blocks=' || count(*) from document_blocks`
  );
  console.log(
    `page-reads seed ${key}: ${measured.map(({ bytes, production, read }) => `${read}=${bytes}/${production}`).join(" ")}` +
      ` links=${references.links?.length ?? "none"} linked_from=${references.linked_from?.length ?? "none"}` +
      ` members=${references.members?.length ?? "none"} refs=${graph.split("\n").filter(Boolean).join(",")}`
  );
  const conversationReads = new Set(["asks", "comments", "issue", "messages"]);
  const short = measured.filter(
    ({ bytes, production, read }) => bytes < production && conversationReads.has(read)
  );
  if (short.length > 0) {
    throw new Error(
      `the seed falls short of production in ${short.map(({ bytes, production, read }) => `${read} (${bytes} of ${production} bytes)`).join(", ")}: grow it in each`
    );
  }
  return { key };
}
