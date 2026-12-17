/*
 * The seeds the lab measures the issue page, the Board and the label picker on
 * (dispatch://INFRA-5939, `t-measure-lab`): one project of INFRA's shape and one issue of
 * INFRA-1196's workload. Only production's counts and the lengths of its text are copied, read
 * with GET alone through `dispatch proxy` with the `Dispatch-Trees: 1` header the web app sends:
 * every word here is generated, and no text names a production key. Each seed reads its own reads
 * back and fails, naming the read, where it falls short of production's bytes (`expectAtLeast`):
 * a seed smaller than production would let a bound pass that production breaks.
 *
 * Which writes go by SQL, and why: the 9,230 issues of INFRA's shape, and the comments of the
 * workload with their events (`writeCommentsWithEvents`, whose file says why). The API writes
 * them at about 0.3 s each, which would take most of an hour; nothing else writes those rows.
 */

import type { Actor } from "../web/src/api/types";
import { baseUrlOf, createProject, userHeaders } from "./api";
import { sql } from "./psql";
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
      cwd: `/work/worktrees/load/${wordsOf(14, number)}`,
      host: `box-${number % 17}`,
      machine: `machine-${number % 23}`,
      pane: `%${number % 97}`,
      session_title: wordsOf(40, number + 3),
      tmux: `load-${number % 31}`,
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
    sqlLiteral(`a${number.toString(36).padStart(6, "0")}`),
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
