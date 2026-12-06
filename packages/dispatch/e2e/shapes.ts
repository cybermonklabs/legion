/**
 * The named data shapes every measure of Dispatch's web app runs on, and the one table of shape
 * counts under `e2e/` (dispatch://INFRA-7740/spec R2; `__tests__/shapes.test.ts` holds that no
 * other file keeps one):
 *
 * - `production`: each count of the dated census of production, `shapes/census.json`, each entry
 *   of which carries its count, its date and its source, with the copies' floors (`COPY_FLOORS`).
 * - `production-10x`: ten times each count of `production`, the floors and the subject issues'
 *   parts included, with the census's number of projects, each project's issues ten times.
 *   A copy's largest document is capped at what the document service can seed; total blocks stay tenfold.
 * - `ci`: the counts the browser lane runs: the subject issue at the counts `SHAPES.ci` of
 *   `question-map-load.e2e.ts` held before this module, and one hundredth of each other count of
 *   `production`, the floors included, at least 1, with the census's number of projects. A
 *   copy's comments are then raised to its replies plus one, its documents to the fewest that hold
 *   its blocks with none above its largest document, the reader's waiting asks to the copies', and
 *   the INFRA-1196-shaped issue's paragraphs to its requirements and questions together, which
 *   each hold one.
 * - `empty`: the harness's people, `alice` and `bob`, and no issue, so a measure that reads nothing
 *   prints UNKNOWN rather than passing.
 *
 * The resolved counts of a shape are what `bun run shapes:counts` (`shapes/counts.ts`) writes as
 * JSON and what `dispatch-seed --counts` decodes in Go, by these field names. The subject issue
 * is the issue of the shape of dispatch://INFRA-3862: its comments, those of them that write a
 * `#` candidate, its asks that no question block opens, the asks the question blocks of its spec
 * open, and its spec's bytes. `project_issues` and `project_open_issues` are the largest
 * project's issues and open issues, and `other_projects` each other project's, largest first.
 * `roster_agents` is the agents of the roster, `day_events` the events of the census's day and
 * `event_rate` those over the day's 86,400 seconds (0 in `ci` and `empty`), `priorities` the
 * live priorities. `largest_issue` is the INFRA-1196-shaped issue, each kind of #4259's
 * `LARGEST_SHAPE` with its asks by state, and `copies` the copies of INFRA-663 (`most_comments`),
 * INFRA-3149 (`most_parts`) and INFRA-1098 (`p99_parts`) of `scale-seed.ts`.
 *
 * The Inbox: `reader_waiting_asks` is every open ask that waits on the reader, the census's
 * largest Inbox, the copies' `waiting_asks` among them. `other_open_asks` is the open asks on no
 * subject issue: the census's open asks less the subject issue's, the copies' waiting asks and
 * the INFRA-1196-shaped issue's open asks; the reader's waiting asks on no copy are among them.
 * `inbox_open_asks` is the rows a seeded Inbox read answers: the subject issue's asks and block
 * asks, the other open asks, the copies' waiting asks and the INFRA-1196-shaped issue's open
 * asks, at `production` the census's open asks.
 */

import { readFileSync } from "node:fs";
import { MARKDOWN_DOCUMENT_MAX_ELEMENTS } from "@legion/contracts";

import { stackValue } from "./harness-ports";
import {
  COPY_KINDS as COPY_CENSUS_KINDS,
  COPY_NAMES,
  type CopyName,
  LARGEST_ISSUE_KINDS as LARGEST_CENSUS_KINDS,
  SUBJECT_ISSUE_KINDS,
  validateCensus,
} from "./shapes/census";

/** The kinds of the INFRA-1196-shaped issue a shape holds: the census's, and its open asks. */
const LARGEST_ISSUE_KINDS = [...LARGEST_CENSUS_KINDS, "open_asks"] as const;

/** The parts of a copy the census does not count, each at its floor in every copy of
 *  `production`: `FLOORS` of `e2e/scale-seed.ts:94-103` (`waiting` there). They are the copy's
 *  children, the replies to its oldest comment, the root messages its threads are, each from a
 *  session, beside its census `messages`, and its asks that wait on the reader, among its
 *  `asks`. */
const COPY_FLOORS = { children: 25, replies: 60, threads: 25, waiting_asks: 6 } as const;

/** The kinds of each copy a shape holds: the census's, then the floors'. */
const COPY_KINDS = [
  ...COPY_CENSUS_KINDS,
  ...(Object.keys(COPY_FLOORS) as (keyof typeof COPY_FLOORS)[]),
];

/** The seconds of the census's day. */
const DAY_SECONDS = 86_400;

/** Each paragraph `copyDocumentMarkdown` in packages/envoy/cmd/dispatch-seed/shape.go writes
 *  weighs five elements: its paragraph weighs three and its two text nodes one each. */
const COPY_DOCUMENT_BLOCK_ELEMENTS = 5;

/** The most blocks the document service can seed in a new copy document. The document node
 *  weighs zero beyond its blocks (`pmdoc.elementWeight`), leaving the whole budget for them. */
export const copyDocumentBlockCap = Math.floor(
  MARKDOWN_DOCUMENT_MAX_ELEMENTS / COPY_DOCUMENT_BLOCK_ELEMENTS
);

type SubjectIssueKind = (typeof SUBJECT_ISSUE_KINDS)[number];
type LargestCensusKind = (typeof LARGEST_CENSUS_KINDS)[number];
type LargestIssueKind = (typeof LARGEST_ISSUE_KINDS)[number];
type CopyKind = (typeof COPY_KINDS)[number];

/** One project beside the largest: its issues, and how many of them are open. */
interface ProjectCounts {
  readonly issues: number;
  readonly open_issues: number;
}

type CopyCounts = Readonly<Record<CopyKind, number>>;

/** The resolved counts of one shape. */
export interface ShapeCounts {
  readonly subject_issue: Readonly<Record<SubjectIssueKind, number>>;
  readonly project_issues: number;
  readonly roster_agents: number;
  readonly other_open_asks: number;
  readonly reader_waiting_asks: number;
  readonly inbox_open_asks: number;
  readonly project_open_issues: number;
  readonly other_projects: readonly ProjectCounts[];
  readonly day_events: number;
  readonly event_rate: number;
  readonly priorities: number;
  readonly largest_issue: Readonly<Record<LargestIssueKind, number>>;
  readonly copies: Readonly<Record<CopyName, CopyCounts>>;
}

/** The counts a shape is made of; `resolved` adds the counts they settle: the Inbox read's rows,
 *  the event rate, and the INFRA-1196-shaped issue's asks, its answered, resolved and open asks
 *  together. */
type ShapeParts = Omit<ShapeCounts, "inbox_open_asks" | "event_rate" | "largest_issue"> & {
  readonly largest_issue: Readonly<Record<Exclude<LargestIssueKind, "asks">, number>>;
};

/** Every shape's name, in the order the module lists them. */
export const shapeNames = ["ci", "production", "production-10x", "empty"] as const;

export type ShapeName = (typeof shapeNames)[number];

/** A record of `kinds`, in their order, each with the count `countOf` gives it. */
function inOrder<Kind extends string>(
  kinds: readonly Kind[],
  countOf: (kind: Kind) => number
): Record<Kind, number> {
  return Object.fromEntries(kinds.map((kind) => [kind, countOf(kind)])) as Record<Kind, number>;
}

/** The three copies, in their order, each as `copyOf` makes it. */
function copiesBy(copyOf: (copy: CopyName) => CopyCounts): Record<CopyName, CopyCounts> {
  return {
    most_comments: copyOf("most_comments"),
    most_parts: copyOf("most_parts"),
    p99_parts: copyOf("p99_parts"),
  };
}

/** The asks of the three copies that wait on the reader. */
function copiesWaiting(copies: ShapeParts["copies"]): number {
  return COPY_NAMES.reduce((total, copy) => total + copies[copy].waiting_asks, 0);
}

/** The count of the census entry at `path` (`subject_issue.comments`, `projects.0.issues`),
 *  refused unless it is a whole number of 0 or more. `__tests__/shapes.test.ts` holds each
 *  entry's date and source. */
function censusCount(census: unknown, path: string): number {
  let entry = census;
  for (const key of path.split(".")) {
    entry = typeof entry === "object" && entry !== null ? Reflect.get(entry, key) : undefined;
  }
  const count: unknown =
    typeof entry === "object" && entry !== null ? Reflect.get(entry, "count") : undefined;
  if (typeof count !== "number" || !Number.isSafeInteger(count) || count < 0) {
    throw new Error(
      `shapes/census.json holds ${JSON.stringify(entry)} at ${path}, not a count of 0 or more`
    );
  }
  return count;
}

/** The copy `copy` of `production`: its census kinds, the parts the census does not count at
 *  their floors, its asks at least its waiting asks, and its comments at least its replies plus
 *  one, since the replies answer one of its comments. A census whose copy's documents cannot hold
 *  its blocks is refused, naming the copy and the three counts. */
function productionCopy(census: unknown, copy: CopyName): CopyCounts {
  const counted = inOrder(COPY_CENSUS_KINDS, (kind) =>
    censusCount(census, `copies.${copy}.${kind}`)
  );
  const { document_blocks, documents, largest_document_blocks } = counted;
  if (
    largest_document_blocks > document_blocks ||
    document_blocks > documents * largest_document_blocks
  ) {
    throw new Error(
      `shapes/census.json's copies.${copy} holds ${documents} documents, ${document_blocks} ` +
        `document_blocks and ${largest_document_blocks} largest_document_blocks: a copy holds ` +
        "largest_document_blocks <= document_blocks <= documents x largest_document_blocks"
    );
  }
  return {
    ...counted,
    asks: Math.max(counted.asks, COPY_FLOORS.waiting_asks),
    comments: Math.max(counted.comments, COPY_FLOORS.replies + 1),
    ...COPY_FLOORS,
  };
}

/** The INFRA-1196-shaped issue of `production` but its asks: each census kind, and its open asks,
 *  its asks less its answered and resolved asks, at least 0. A census whose questions are more
 *  than its answered asks is refused, naming both: its questions are among its answered asks, as
 *  #4259 counts them. So is one whose paragraphs are fewer than its requirements and questions
 *  together, naming the three: a requirement block holds its words as a paragraph and a question
 *  block its question, each a paragraph block the census counts. */
function productionLargestIssue(census: unknown): ShapeParts["largest_issue"] {
  const counted = inOrder(
    LARGEST_CENSUS_KINDS.filter(
      (kind): kind is Exclude<LargestCensusKind, "asks"> => kind !== "asks"
    ),
    (kind) => censusCount(census, `largest_issue.${kind}`)
  );
  if (counted.questions > counted.answered_asks) {
    throw new Error(
      `shapes/census.json's largest_issue holds ${counted.questions} questions and ` +
        `${counted.answered_asks} answered_asks: its questions are among its answered asks`
    );
  }
  if (counted.paragraphs < counted.requirements + counted.questions) {
    throw new Error(
      `shapes/census.json's largest_issue holds ${counted.paragraphs} paragraphs, ` +
        `${counted.requirements} requirements and ${counted.questions} questions: each ` +
        "requirement and each question block holds a paragraph of its spec"
    );
  }
  const asks = censusCount(census, "largest_issue.asks");
  return {
    ...counted,
    open_asks: Math.max(0, asks - counted.answered_asks - counted.resolved_asks),
  };
}

/** The parts of `production`, from the census. A census whose Inbox the shape cannot hold is
 *  refused, naming the kind: a largest Inbox below the copies' waiting asks, which wait on the
 *  reader, or other open asks below 0 or below the reader's waiting asks on no copy. */
function productionParts(census: unknown): ShapeParts {
  const count = (path: string) => censusCount(census, path);
  const copies = copiesBy((copy) => productionCopy(census, copy));
  const largestIssue = productionLargestIssue(census);
  const waiting = copiesWaiting(copies);
  const readerWaiting = count("reader_waiting_asks");
  if (readerWaiting < waiting) {
    throw new Error(
      `shapes/census.json's reader_waiting_asks is ${readerWaiting}, below the copies' ` +
        `${waiting} waiting_asks, which wait on the reader`
    );
  }
  // The census's other open asks are its open asks less the subject issue's; the other subject
  // issues' open asks leave them too.
  const otherOpen = count("other_open_asks") - waiting - largestIssue.open_asks;
  const derivation =
    `the census's ${count("other_open_asks")} less the copies' ${waiting} waiting_asks and ` +
    `largest_issue's ${largestIssue.open_asks} open_asks`;
  if (otherOpen < 0) {
    throw new Error(
      `shapes/census.json's other_open_asks would be ${otherOpen}, below 0: ${derivation}`
    );
  }
  if (otherOpen < readerWaiting - waiting) {
    throw new Error(
      `shapes/census.json's other_open_asks would be ${otherOpen}, below the ` +
        `${readerWaiting - waiting} asks that wait on the reader on no copy: ${derivation}`
    );
  }
  // `validateCensus` holds that `projects` is a list of entries.
  const projects: unknown =
    typeof census === "object" && census !== null ? Reflect.get(census, "projects") : undefined;
  return {
    subject_issue: inOrder(SUBJECT_ISSUE_KINDS, (kind) => count(`subject_issue.${kind}`)),
    project_issues: count("project_issues"),
    roster_agents: count("roster_agents"),
    other_open_asks: otherOpen,
    reader_waiting_asks: readerWaiting,
    project_open_issues: count("project_open_issues"),
    other_projects: (Array.isArray(projects) ? projects : []).map((_, index) => ({
      issues: count(`projects.${index}.issues`),
      open_issues: count(`projects.${index}.open_issues`),
    })),
    day_events: count("day_events"),
    priorities: count("priorities"),
    largest_issue: largestIssue,
    copies,
  };
}

/** `parts` with each count, the subject issues' and the projects' included, put through
 *  `scale`. */
function scaled(parts: ShapeParts, scale: (count: number) => number): ShapeParts {
  const each = <Kind extends string>(counts: Readonly<Record<Kind, number>>) =>
    inOrder(Object.keys(counts) as Kind[], (kind) => scale(counts[kind]));
  return {
    subject_issue: each(parts.subject_issue),
    project_issues: scale(parts.project_issues),
    roster_agents: scale(parts.roster_agents),
    other_open_asks: scale(parts.other_open_asks),
    reader_waiting_asks: scale(parts.reader_waiting_asks),
    project_open_issues: scale(parts.project_open_issues),
    other_projects: parts.other_projects.map(each),
    day_events: scale(parts.day_events),
    priorities: scale(parts.priorities),
    largest_issue: each(parts.largest_issue),
    copies: copiesBy((copy) => each(parts.copies[copy])),
  };
}

/** `parts` with the counts they settle, every field in the order `shapes:counts` writes it,
 *  whatever order `parts` holds them in: the Inbox read's rows, the event rate, 0 in a shape that
 *  holds no rate, and the INFRA-1196-shaped issue's asks. */
function resolved(parts: ShapeParts, holdsRate: boolean): ShapeCounts {
  const { asks, block_asks } = parts.subject_issue;
  const { answered_asks, open_asks, resolved_asks } = parts.largest_issue;
  return {
    subject_issue: inOrder(SUBJECT_ISSUE_KINDS, (kind) => parts.subject_issue[kind]),
    project_issues: parts.project_issues,
    roster_agents: parts.roster_agents,
    other_open_asks: parts.other_open_asks,
    reader_waiting_asks: parts.reader_waiting_asks,
    inbox_open_asks:
      asks + block_asks + parts.other_open_asks + copiesWaiting(parts.copies) + open_asks,
    project_open_issues: parts.project_open_issues,
    other_projects: parts.other_projects.map(({ issues, open_issues }) => ({
      issues,
      open_issues,
    })),
    day_events: parts.day_events,
    event_rate: holdsRate ? parts.day_events / DAY_SECONDS : 0,
    priorities: parts.priorities,
    largest_issue: inOrder(LARGEST_ISSUE_KINDS, (kind) =>
      kind === "asks" ? answered_asks + resolved_asks + open_asks : parts.largest_issue[kind]
    ),
    copies: copiesBy((copy) => inOrder(COPY_KINDS, (kind) => parts.copies[copy][kind])),
  };
}

/** The four shapes of `census`, a file `validateCensus` allows. A census a shape cannot be
 *  written from is refused, naming the counts. */
export function shapesFromCensus(census: unknown): Readonly<Record<ShapeName, ShapeCounts>> {
  validateCensus(census);
  const parts = productionParts(census);
  const hundredth = scaled(parts, (count) => Math.max(1, Math.floor(count / 100)));
  const tenfold = scaled(parts, (count) => count * 10);
  const ci = resolved(
    {
      ...hundredth,
      // The subject issue at the counts `SHAPES.ci` of `question-map-load.e2e.ts` held at
      // 6fe28d84, and the three asks the question blocks of its spec open.
      subject_issue: { comments: 24, candidates: 12, asks: 4, block_asks: 3, spec_bytes: 4_096 },
      // The copies' waiting asks wait on the reader.
      reader_waiting_asks: Math.max(hundredth.reader_waiting_asks, copiesWaiting(hundredth.copies)),
      // The paragraphs its requirements and question blocks hold: a requirement block holds its
      // words as a paragraph (its content is `paragraph+`) and a question block its question, so
      // no spec holds fewer paragraphs than both together. The standing rule for `ci`, ruled on
      // dispatch://INFRA-7740/comment/da6b0674-eea9-4ba6-9130-bcc9f3c41d60.
      largest_issue: {
        ...hundredth.largest_issue,
        paragraphs: Math.max(
          hundredth.largest_issue.paragraphs,
          hundredth.largest_issue.requirements + hundredth.largest_issue.questions
        ),
      },
      copies: copiesBy((copy) => {
        const counts = hundredth.copies[copy];
        return {
          ...counts,
          comments: Math.max(counts.comments, counts.replies + 1),
          // The fewest documents that hold its blocks with none above its largest document,
          // which holds at least 1 block in `ci`: the ruling on fault 1 of the plan's version 20,
          // dispatch://INFRA-7740/comment/e606a1d5-f91b-45ec-966c-da14b02c1e26.
          documents: Math.max(
            counts.documents,
            Math.ceil(counts.document_blocks / counts.largest_document_blocks)
          ),
        };
      }),
    },
    false
  );
  return {
    ci,
    production: resolved(parts, true),
    "production-10x": resolved(
      {
        ...tenfold,
        copies: copiesBy((copy) => ({
          ...tenfold.copies[copy],
          largest_document_blocks: Math.min(
            tenfold.copies[copy].largest_document_blocks,
            copyDocumentBlockCap
          ),
        })),
      },
      true
    ),
    empty: resolved({ ...scaled(parts, () => 0), other_projects: [] }, false),
  };
}

const BY_NAME = shapesFromCensus(
  JSON.parse(readFileSync(new URL("./shapes/census.json", import.meta.url), "utf8"))
);

export const ci: ShapeCounts = BY_NAME.ci;

export const production: ShapeCounts = BY_NAME.production;

const production10x: ShapeCounts = BY_NAME["production-10x"];

export { production10x as "production-10x" };

export const empty: ShapeCounts = BY_NAME.empty;

/** Whether `name` names a shape. */
export function isShapeName(name: string): name is ShapeName {
  return (shapeNames as readonly string[]).includes(name);
}

/** The resolved counts of the shape `name`; a name that is no shape's throws, naming them all. */
export function shapeNamed(name: string): ShapeCounts {
  if (!isShapeName(name)) {
    throw new Error(
      `${JSON.stringify(name)} names no shape: the shapes are ${shapeNames.join(", ")}`
    );
  }
  return BY_NAME[name];
}

/** The resolved counts of the shape `name` as `bun run shapes:counts` writes them: JSON indented
 *  by two spaces, then a line feed. The template step of `dispatch-seed` names the shape's template
 *  by these bytes (`e2e/harness-shape.ts`). A name that is no shape's throws, naming them all. */
export function shapeCountsJson(name: string): string {
  return `${JSON.stringify(shapeNamed(name), null, 2)}\n`;
}

/** The events a second of the shape `name` holds, the rate at which a measure publishes events of
 *  its own: its day's events over 86,400, and 0 in `ci` and `empty`. A name that is no shape's
 *  throws. */
export function eventRateOf(name: string): number {
  return shapeNamed(name).event_rate;
}

/** The variable that names the subjects file of the shape a stack runs on, which the pool sets
 *  beside `DISPATCH_E2E_SHAPE` (e2e/harness-shape.ts). */
export const shapeSubjectsVariable = "DISPATCH_E2E_SHAPE_SUBJECTS";

/** What the harness and the restore rows read of a shape's subjects file, which `dispatch-seed`'s
 *  template step writes from the counts (`ShapeSubjects` of
 *  packages/envoy/cmd/dispatch-seed/shape.go): A, the INFRA-3862-shaped subject issue, and the
 *  session ids of the roster. At `empty` A is "" and the roster holds none. */
export interface ShapeSubjects {
  readonly subject_issue: string;
  readonly roster_sessions: readonly string[];
}

/** The subjects of the shape `env`'s stack runs on, read from the file its
 *  `DISPATCH_E2E_SHAPE_SUBJECTS` names: a Playwright worker's from its stack's record, a process
 *  that started the stack from the stack's own variables. A stack that names no such file, and a
 *  file that holds no subject issue or roster as the seed writes them, are refused. */
export function shapeSubjects(env: NodeJS.ProcessEnv = process.env): ShapeSubjects {
  const file = stackValue(env, shapeSubjectsVariable) ?? "";
  if (file === "") {
    throw new Error(
      `${shapeSubjectsVariable} names no subjects file: a stack carries it only when it runs on a ` +
        "shape (DISPATCH_E2E_SHAPE, e2e/harness-shape.ts)"
    );
  }
  const read: unknown = JSON.parse(readFileSync(file, "utf8"));
  if (
    typeof read !== "object" ||
    read === null ||
    !("subject_issue" in read) ||
    !("roster_sessions" in read)
  ) {
    throw new Error(`the subjects file ${file} holds no subject_issue and roster_sessions`);
  }
  const { roster_sessions: roster, subject_issue: issue } = read;
  if (
    typeof issue !== "string" ||
    !Array.isArray(roster) ||
    !roster.every((id): id is string => typeof id === "string")
  ) {
    throw new Error(
      `the subjects file ${file} holds a subject_issue that is no key or roster_sessions that ` +
        "are no list of session ids"
    );
  }
  return { roster_sessions: roster, subject_issue: issue };
}
