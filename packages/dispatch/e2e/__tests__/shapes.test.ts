/** The named data shapes of `e2e/shapes.ts`, which every measure of the web app reads: `ci`,
 *  `production`, `production-10x` and `empty`.
 *
 *  `production` is the dated census of `e2e/shapes/census.json` with the copies' floors,
 *  `production-10x` ten times each of its counts except a copy's capped largest document, `ci`
 *  the question-map load row's former `ci` counts for the subject issue and one hundredth of each
 *  other count, at least 1, with the raises a seed needs, and `empty` no row at all.
 *  `bun run shapes:counts` writes a shape's
 *  resolved counts as JSON, and `dispatch-seed --counts` reads that file in Go: the rule that
 *  derives a shape is written once, here in TypeScript, and the seed's testdata holds the bytes
 *  this module writes. The module is the only table of shape counts under `e2e/`.
 */

import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import {
  ci,
  copyDocumentBlockCap,
  empty,
  eventRateOf,
  production,
  type ShapeCounts,
  shapeNamed,
  shapeNames,
  shapesFromCensus,
  "production-10x" as tenTimes,
} from "../shapes";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const e2eDirectory = fileURLToPath(new URL("..", import.meta.url));

/** The five counts of the INFRA-3862-shaped subject issue. */
const SUBJECT_ISSUE_KINDS = ["comments", "candidates", "asks", "block_asks", "spec_bytes"] as const;

/** The kinds of the INFRA-1196-shaped issue the census reads. */
const LARGEST_CENSUS_KINDS = [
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

/** The three copies, as the census names them. */
const COPY_NAMES = ["most_comments", "most_parts", "p99_parts"] as const;

/** The kinds of each copy the census reads. */
const COPY_CENSUS_KINDS = [
  "comments",
  "asks",
  "messages",
  "documents",
  "document_blocks",
  "largest_document_blocks",
  "files",
] as const;

/** The copies' floors, as R2 names them from `FLOORS` of `e2e/scale-seed.ts`: 25 children, 60
 *  replies to one comment, 25 threads and 6 asks waiting on the reader. */
const COPY_FLOORS = { children: 25, replies: 60, threads: 25, waiting_asks: 6 } as const;

/** Every count a resolved shape holds, by its path, in the order `shapes:counts` writes them; an
 *  element of a list is written `[]`. `event_rate` is a rate, not a count, and is read apart. */
const COUNT_PATHS: readonly string[] = [
  ...SUBJECT_ISSUE_KINDS.map((kind) => `subject_issue.${kind}`),
  "project_issues",
  "roster_agents",
  "other_open_asks",
  "reader_waiting_asks",
  "inbox_open_asks",
  "project_open_issues",
  "other_projects[].issues",
  "other_projects[].open_issues",
  "day_events",
  "priorities",
  ...[...LARGEST_CENSUS_KINDS, "open_asks"].map((kind) => `largest_issue.${kind}`),
  ...COPY_NAMES.flatMap((copy) =>
    [...COPY_CENSUS_KINDS, ...Object.keys(COPY_FLOORS)].map((kind) => `copies.${copy}.${kind}`)
  ),
];

/** Every count path of `census.json`, a list's entries written `[]`, as `CENSUS_KINDS` of
 *  `shapes-census.test.ts` lists them. */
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
  ...LARGEST_CENSUS_KINDS.map((kind) => `largest_issue.${kind}`),
  ...COPY_NAMES.flatMap((copy) => COPY_CENSUS_KINDS.map((kind) => `copies.${copy}.${kind}`)),
];

/** `value[name]` where `value` is an object, else undefined. */
function member(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, name) : undefined;
}

/** Each count of `shape` by its path (`subject_issue.comments`, `other_projects.3.issues`), in the
 *  shape's own order, `event_rate` apart. A value that is neither a count nor a group of counts
 *  throws, naming its path. */
function countsOf(node: unknown, path = ""): [string, number][] {
  if (typeof node === "number") return path === "event_rate" ? [] : [[path, node]];
  const at = (name: string) => (path === "" ? name : `${path}.${name}`);
  if (Array.isArray(node))
    return node.flatMap((element, index) => countsOf(element, at(`${index}`)));
  if (typeof node === "object" && node !== null) {
    return Object.entries(node).flatMap(([name, child]) => countsOf(child, at(name)));
  }
  throw new Error(`the shape holds ${JSON.stringify(node)} at ${path}, which is no count`);
}

/** The kind of a count's path: a list's index written `[]` (`other_projects[].issues`). */
function kindOf(path: string): string {
  return path.replace(/\.\d+\./g, "[].");
}

/** The committed census, read afresh by each row that reads it. */
function committedCensus(): unknown {
  return JSON.parse(readFileSync(new URL("../shapes/census.json", import.meta.url), "utf8"));
}

/** The count of the census entry at `path` (`copies.most_parts.asks`, `projects.0.issues`). */
function censusCount(census: unknown, path: string): number {
  const count = member(
    path.split(".").reduce<unknown>((node, name) => member(node, name), census),
    "count"
  );
  if (typeof count !== "number") throw new Error(`census.json holds no count at ${path}`);
  return count;
}

/** A copy of `census` whose entry at `path` holds `count`. */
function withCount(census: unknown, path: string, count: number): unknown {
  const copy: unknown = structuredClone(census);
  const entry = path.split(".").reduce<unknown>((node, name) => member(node, name), copy);
  if (typeof entry !== "object" || entry === null) throw new Error(`census.json holds no ${path}`);
  Reflect.set(entry, "count", count);
  return copy;
}

/** One entry of the census and where it stands in the file. */
interface CensusEntry {
  readonly path: string;
  readonly entry: Readonly<Record<string, unknown>>;
}

/** Every entry of the census, an object that holds a `count`, by its path, a list's entries by
 *  their index; every other object is a group of entries, a list is read entry by entry, and
 *  anything else is neither and throws. The metadata object `census` is read apart. */
function censusEntries(node: unknown, path: readonly string[] = []): CensusEntry[] {
  if (Array.isArray(node)) {
    return node.flatMap((element, index) => censusEntries(element, [...path, String(index)]));
  }
  if (typeof node !== "object" || node === null) {
    throw new Error(
      `census.json holds ${JSON.stringify(node)} at ${path.join(".") || "its root"}, which is ` +
        "neither an entry nor a group of entries"
    );
  }
  if ("count" in node) return [{ entry: node as Record<string, unknown>, path: path.join(".") }];
  return Object.entries(node)
    .filter(([name]) => path.length > 0 || name !== "census")
    .flatMap(([name, child]) => censusEntries(child, [...path, name]));
}

/** The asks of a shape's three copies that wait on the reader. */
function copiesWaiting(shape: ShapeCounts): number {
  return COPY_NAMES.reduce((total, copy) => total + shape.copies[copy].waiting_asks, 0);
}

/** The open asks a shape's Inbox read answers: the subject issue's asks and block asks, the
 *  other open asks, the copies' waiting asks and the INFRA-1196-shaped issue's open asks. */
function inboxOf(shape: ShapeCounts): number {
  return (
    shape.subject_issue.asks +
    shape.subject_issue.block_asks +
    shape.other_open_asks +
    copiesWaiting(shape) +
    shape.largest_issue.open_asks
  );
}

/** A day (`2026-11-29`) or a UTC time to the second (`2026-12-04T04:07:05Z`). */
const CENSUS_DATE = /^\d{4}-\d{2}-\d{2}(T\d{2}:\d{2}:\d{2}Z)?$/;

/** Whether `text` holds a table of shape counts: a `SHAPES` binding, or an object keyed by a
 *  shape's name whose value sets one of a shape's counts, as `question-map-load.e2e.ts` held at
 *  the base (`ci: { asks: 4, candidates: 12, ... }`). */
function holdsShapeTable(text: string): boolean {
  return (
    /\b(?:const|let|var)\s+SHAPES\b/.test(text) ||
    /(?:\b(?:ci|production|empty)|["']production-10x["'])\s*:\s*\{[^{}]*?\b(?:comments|candidates|asks|block_asks|blockAsks|specBytes|spec_bytes|project_issues|roster_agents|other_open_asks|reader_waiting_asks|inbox_open_asks)\s*:/.test(
      text
    )
  );
}

test("every count path of a shape is listed", () => {
  const walked = [...new Set(countsOf(shapeNamed("production")).map(([path]) => kindOf(path)))];
  const lacked = walked
    .filter((kind) => !COUNT_PATHS.includes(kind))
    .map((kind) => `production holds ${kind}, which COUNT_PATHS lacks`);
  const excess = COUNT_PATHS.filter((kind) => !walked.includes(kind)).map(
    (kind) => `COUNT_PATHS holds ${kind}, which production does not`
  );
  expect([...lacked, ...excess]).toEqual([]);
  expect(walked, "production holds its counts in the order COUNT_PATHS lists them").toEqual([
    ...COUNT_PATHS,
  ]);
});

test("production-10x is ten times each production count, except a copy's capped largest document", () => {
  expect(shapeNamed("production-10x"), "shapeNamed and the named export are one shape").toBe(
    tenTimes
  );
  const tenfold = new Map(countsOf(tenTimes));
  const wrong: string[] = [];
  for (const [path, count] of countsOf(production)) {
    const found = tenfold.get(path);
    const capped = path.startsWith("copies.") && path.endsWith(".largest_document_blocks");
    const wanted = capped ? Math.min(count * 10, copyDocumentBlockCap) : count * 10;
    if (found !== wanted) {
      const rule = capped
        ? `the lesser of ten times production's ${count} and the cap ${copyDocumentBlockCap}`
        : `ten times production's ${count}`;
      wrong.push(`${path}: production-10x holds ${found}, not ${wanted}, ${rule}`);
    }
    tenfold.delete(path);
  }
  for (const [path, count] of tenfold) {
    wrong.push(`${path}: production-10x holds ${count}, and production holds no such count`);
  }
  // A rate is no whole number: ten times production's, to the float's last digits.
  const rate = production.event_rate * 10;
  if (!(Math.abs(tenTimes.event_rate - rate) <= rate * 1e-12)) {
    wrong.push(
      `event_rate: production-10x holds ${tenTimes.event_rate}, not ten times ${rate / 10}`
    );
  }
  expect(wrong).toEqual([]);
  expect(tenTimes.other_projects, "production-10x keeps the census's projects").toHaveLength(
    production.other_projects.length
  );
  expect({
    block_asks: tenTimes.subject_issue.block_asks,
    inbox_open_asks: tenTimes.inbox_open_asks,
    spec_bytes: tenTimes.subject_issue.spec_bytes,
  }).toEqual({ block_asks: 30, inbox_open_asks: 1_340, spec_bytes: 457_930 });
});

test("the copy with the most parts holds ten times its production parts at production-10x", () => {
  const census = committedCensus();
  // Its parts are its blocks, its comments and its asks, as R2 counts them; a floor raises its
  // comments to its replies plus one and its asks to its waiting asks, never its blocks.
  const floors = {
    asks: COPY_FLOORS.waiting_asks,
    comments: COPY_FLOORS.replies + 1,
    document_blocks: 0,
  } as const;
  const parts = ["document_blocks", "comments", "asks"] as const;
  const raised: string[] = [];
  for (const kind of parts) {
    const counted = censusCount(census, `copies.most_parts.${kind}`);
    if (counted < floors[kind]) {
      raised.push(`${kind} ${counted} raised to its floor ${floors[kind]}`);
    }
    expect(
      production.copies.most_parts[kind],
      `production's ${kind} of the copy with the most parts is its census entry or its floor`
    ).toBe(Math.max(counted, floors[kind]));
  }
  const sum = (shape: ShapeCounts) =>
    parts.reduce((total, kind) => total + shape.copies.most_parts[kind], 0);
  expect(
    sum(tenTimes),
    `ten times its ${sum(production)} parts at production, ` +
      (raised.length > 0 ? `where ${raised.join(" and ")}` : "where no floor raised a part")
  ).toBe(sum(production) * 10);
});

test("the copies take their floors", () => {
  for (const copy of COPY_NAMES) {
    const { asks, children, comments, replies, threads, waiting_asks } = production.copies[copy];
    expect({ children, replies, threads, waiting_asks }, `production's ${copy}`).toEqual(
      COPY_FLOORS
    );
    expect(asks, `production's ${copy} asks`).toBeGreaterThanOrEqual(COPY_FLOORS.waiting_asks);
    expect(comments, `production's ${copy} comments`).toBeGreaterThanOrEqual(
      COPY_FLOORS.replies + 1
    );
  }
  // `empty` holds no copy: every count of it is 0, which `empty holds no count` holds.
  const wrong: string[] = [];
  for (const name of shapeNames.filter((shape) => shape !== "empty")) {
    for (const copy of COPY_NAMES) {
      const { asks, comments, replies, waiting_asks } = shapeNamed(name).copies[copy];
      if (comments <= replies)
        wrong.push(`${name}'s ${copy}: ${comments} comments, ${replies} replies`);
      if (asks < waiting_asks)
        wrong.push(`${name}'s ${copy}: ${asks} asks, ${waiting_asks} waiting`);
    }
  }
  expect(wrong).toEqual([]);
});

test("ci holds the subject issue's fixed counts and one hundredth of every other count, at least 1", () => {
  expect(shapeNamed("ci")).toBe(ci);
  // The subject issue at the counts `SHAPES.ci` of `question-map-load.e2e.ts` held, and the three
  // asks the question blocks of its spec open.
  expect(ci.subject_issue).toEqual({
    asks: 4,
    block_asks: 3,
    candidates: 12,
    comments: 24,
    spec_bytes: 4_096,
  });
  const hundredth = (count: number) => Math.max(1, Math.floor(count / 100));
  // Each count `ci` raises or derives, by its path, with its own rule.
  const ruled = new Map<string, number>([
    // The copies' waiting asks wait on the reader.
    ["reader_waiting_asks", Math.max(hundredth(production.reader_waiting_asks), copiesWaiting(ci))],
    ["inbox_open_asks", inboxOf(ci)],
    [
      "largest_issue.asks",
      ci.largest_issue.answered_asks + ci.largest_issue.resolved_asks + ci.largest_issue.open_asks,
    ],
    // The paragraphs its requirements and question blocks hold, one each (the standing rule for
    // `ci`, dispatch://INFRA-7740/comment/da6b0674-eea9-4ba6-9130-bcc9f3c41d60).
    [
      "largest_issue.paragraphs",
      Math.max(
        hundredth(production.largest_issue.paragraphs),
        ci.largest_issue.requirements + ci.largest_issue.questions
      ),
    ],
    ...COPY_NAMES.flatMap((copy): [string, number][] => {
      const { comments, documents } = production.copies[copy];
      const { document_blocks, largest_document_blocks, replies } = ci.copies[copy];
      return [
        // The replies answer one of its comments.
        [`copies.${copy}.comments`, Math.max(hundredth(comments), replies + 1)],
        // Its documents hold its blocks, none above its largest document
        // (dispatch://INFRA-7740/comment/e606a1d5-f91b-45ec-966c-da14b02c1e26).
        [
          `copies.${copy}.documents`,
          Math.max(hundredth(documents), Math.ceil(document_blocks / largest_document_blocks)),
        ],
      ];
    }),
  ]);
  const found = new Map(countsOf(ci));
  const wrong: string[] = [];
  for (const [path, count] of countsOf(production)) {
    if (path.startsWith("subject_issue.")) continue;
    const wanted = ruled.get(path) ?? hundredth(count);
    if (found.get(path) !== wanted) {
      wrong.push(`${path}: ci holds ${found.get(path)}, its rule ${wanted} (production ${count})`);
    }
  }
  expect(wrong).toEqual([]);
  expect(ci.other_projects, "ci keeps the census's projects").toHaveLength(
    production.other_projects.length
  );
  expect(ci.event_rate).toBe(0);
});

test("empty holds no count", () => {
  expect(shapeNamed("empty")).toBe(empty);
  expect(empty.other_projects, "empty holds no project").toEqual([]);
  expect(empty.event_rate).toBe(0);
  expect(countsOf(empty)).toEqual(
    COUNT_PATHS.filter((path) => !path.includes("[]")).map((path): [string, number] => [path, 0])
  );
});

test("each shape's event rate is its day's events over 86,400", () => {
  expect({
    production: production.event_rate,
    "production-10x": tenTimes.event_rate,
  }).toEqual({
    production: production.day_events / 86_400,
    "production-10x": tenTimes.day_events / 86_400,
  });
  expect(production.event_rate).toBeGreaterThan(0);
  // R2: `ci` and `empty` hold 0, whatever `ci`'s day holds.
  expect(ci.day_events).toBeGreaterThan(0);
  expect({ ci: ci.event_rate, empty: empty.event_rate }).toEqual({ ci: 0, empty: 0 });
  for (const name of shapeNames) {
    expect(eventRateOf(name), `eventRateOf("${name}")`).toBe(shapeNamed(name).event_rate);
  }
  expect(() => eventRateOf("staging")).toThrow('"staging" names no shape');
});

test("the Inbox counts add up", () => {
  const wrong: string[] = [];
  for (const name of shapeNames) {
    const shape = shapeNamed(name);
    const waiting = copiesWaiting(shape);
    if (shape.inbox_open_asks !== inboxOf(shape)) {
      wrong.push(
        `${name}'s inbox_open_asks is ${shape.inbox_open_asks}, its parts ${inboxOf(shape)}`
      );
    }
    if (shape.reader_waiting_asks < waiting) {
      wrong.push(`${name}'s reader waits on ${shape.reader_waiting_asks}, its copies' ${waiting}`);
    }
    if (shape.reader_waiting_asks - waiting > shape.other_open_asks) {
      wrong.push(
        `${name}'s reader waits on ${shape.reader_waiting_asks - waiting} asks on no copy, more ` +
          `than its ${shape.other_open_asks} other open asks`
      );
    }
  }
  expect(wrong).toEqual([]);
  // At `production` the Inbox read answers the census's open asks, the subject issue's 60 and its
  // other open asks, and the reader waits on the census's largest Inbox.
  const census = committedCensus();
  const subjectAsks =
    censusCount(census, "subject_issue.asks") + censusCount(census, "subject_issue.block_asks");
  expect(subjectAsks).toBe(60);
  expect(production.inbox_open_asks).toBe(censusCount(census, "other_open_asks") + subjectAsks);
  const stated = /\btotal (\d+)\b/u.exec(
    String(member(member(census, "other_open_asks"), "source"))
  );
  expect(stated?.[1], "the source of other_open_asks states the open asks' total").toBeDefined();
  expect(production.inbox_open_asks).toBe(Number(stated?.[1]));
  expect(production.reader_waiting_asks).toBe(censusCount(census, "reader_waiting_asks"));

  // The refusals, each on a copy of the committed census with one count changed.
  const waiting = copiesWaiting(production);
  expect(waiting).toBe(18);
  expect(() => shapesFromCensus(withCount(census, "reader_waiting_asks", waiting - 1))).toThrow(
    `reader_waiting_asks is ${waiting - 1}, below the copies' ${waiting} waiting_asks`
  );
  const otherEntry = censusCount(census, "other_open_asks");
  const openAsks = production.largest_issue.open_asks;
  expect(() =>
    shapesFromCensus(withCount(census, "other_open_asks", waiting + openAsks - 1))
  ).toThrow("other_open_asks would be -1, below 0");
  const onNoCopy = production.reader_waiting_asks - waiting;
  expect(onNoCopy).toBeGreaterThan(0);
  expect(() =>
    shapesFromCensus(
      withCount(census, "other_open_asks", otherEntry - production.other_open_asks + onNoCopy - 1)
    )
  ).toThrow(
    `other_open_asks would be ${onNoCopy - 1}, below the ${onNoCopy} asks that wait on the ` +
      "reader on no copy"
  );
});

test("the INFRA-1196-shaped issue's questions are among its answered asks", () => {
  const wrong = shapeNames
    .map((name) => ({ name, ...shapeNamed(name).largest_issue }))
    .filter(({ answered_asks, questions }) => questions > answered_asks)
    .map(({ answered_asks, name, questions }) => `${name}: ${questions} > ${answered_asks}`);
  expect(wrong).toEqual([]);
  const census = committedCensus();
  const answered = censusCount(census, "largest_issue.answered_asks");
  expect(() =>
    shapesFromCensus(withCount(census, "largest_issue.questions", answered + 1))
  ).toThrow(
    `largest_issue holds ${answered + 1} questions and ${answered} answered_asks: its ` +
      "questions are among its answered asks"
  );
});

test("the INFRA-1196-shaped issue's paragraphs hold its requirements and questions", () => {
  // Each requirement block holds its words as a paragraph (its content is `paragraph+`) and each
  // question block its question, each a paragraph block of the spec.
  const wrong = shapeNames
    .map((name) => ({ name, ...shapeNamed(name).largest_issue }))
    .filter(({ paragraphs, questions, requirements }) => paragraphs < requirements + questions)
    .map(
      ({ name, paragraphs, questions, requirements }) =>
        `${name}: ${paragraphs} paragraphs < ${requirements} requirements + ${questions} questions`
    );
  expect(wrong).toEqual([]);
  const census = committedCensus();
  const requirements = censusCount(census, "largest_issue.requirements");
  const questions = censusCount(census, "largest_issue.questions");
  const paragraphs = requirements + questions - 1;
  expect(() => shapesFromCensus(withCount(census, "largest_issue.paragraphs", paragraphs))).toThrow(
    `largest_issue holds ${paragraphs} paragraphs, ${requirements} requirements and ` +
      `${questions} questions`
  );
});

test("every copy keeps its documents' rule", () => {
  const wrong: string[] = [];
  for (const name of shapeNames) {
    for (const copy of COPY_NAMES) {
      const { document_blocks, documents, largest_document_blocks } = shapeNamed(name).copies[copy];
      if (
        largest_document_blocks > document_blocks ||
        document_blocks > documents * largest_document_blocks ||
        (document_blocks > 0 && documents < 1) ||
        largest_document_blocks > copyDocumentBlockCap
      ) {
        wrong.push(
          `${name}'s ${copy}: ${documents} documents, ${document_blocks} document_blocks, ` +
            `${largest_document_blocks} largest_document_blocks`
        );
      }
    }
  }
  expect(wrong).toEqual([]);
  const census = committedCensus();
  const blocks = censusCount(census, "copies.most_parts.document_blocks");
  const largest = censusCount(census, "copies.most_parts.largest_document_blocks");
  const documents = censusCount(census, "copies.most_parts.documents");
  expect(() =>
    shapesFromCensus(withCount(census, "copies.most_parts.largest_document_blocks", blocks + 1))
  ).toThrow(
    `copies.most_parts holds ${documents} documents, ${blocks} document_blocks and ` +
      `${blocks + 1} largest_document_blocks`
  );
  expect(() => shapesFromCensus(withCount(census, "copies.most_parts.documents", 1))).toThrow(
    `copies.most_parts holds 1 documents, ${blocks} document_blocks and ${largest} ` +
      "largest_document_blocks"
  );
});

test("each census entry carries its date and its source, and production is the census", () => {
  const census = committedCensus();
  expect(Object.keys(member(census, "census") ?? {}).sort(), "the census's metadata").toEqual([
    "reads",
    "release_commit",
    "taken_at",
  ]);
  const entries = censusEntries(census);
  expect([...new Set(entries.map(({ path }) => kindOf(path)))].sort()).toEqual(
    [...CENSUS_KINDS].sort()
  );
  // The counts W2 derives from the census entries, each by its rule: the other open asks leave
  // out the other subject issues' open asks, the INFRA-1196-shaped issue's asks are its three
  // states, and a copy's comments and asks take their floors.
  const count = (path: string) => censusCount(census, path);
  const largestOpen = Math.max(
    0,
    count("largest_issue.asks") -
      count("largest_issue.answered_asks") -
      count("largest_issue.resolved_asks")
  );
  const derived = new Map<string, number>([
    [
      "other_open_asks",
      count("other_open_asks") - COPY_NAMES.length * COPY_FLOORS.waiting_asks - largestOpen,
    ],
    [
      "largest_issue.asks",
      count("largest_issue.answered_asks") + count("largest_issue.resolved_asks") + largestOpen,
    ],
    ...COPY_NAMES.flatMap((copy): [string, number][] => [
      [
        `copies.${copy}.comments`,
        Math.max(count(`copies.${copy}.comments`), COPY_FLOORS.replies + 1),
      ],
      [`copies.${copy}.asks`, Math.max(count(`copies.${copy}.asks`), COPY_FLOORS.waiting_asks)],
    ]),
  ]);
  const productionCounts = new Map(countsOf(production));
  const wrong: string[] = [];
  for (const { entry, path } of entries) {
    const { count: counted, date, source } = entry;
    const keys = Object.keys(entry).sort().join(", ");
    if (keys !== "count, date, source") wrong.push(`${path} holds ${keys}`);
    if (typeof date !== "string" || !CENSUS_DATE.test(date) || Number.isNaN(Date.parse(date))) {
      wrong.push(`${path}'s date is ${JSON.stringify(date)}`);
    }
    if (typeof source !== "string" || source.trim() === "") {
      wrong.push(`${path}'s source is ${JSON.stringify(source)}`);
    }
    // A count that is no whole number of 0 or more fails at the import: `shapes.ts` refuses it.
    const shapePath = path.replace(/^projects\./, "other_projects.");
    const wanted = derived.get(path) ?? counted;
    if (productionCounts.get(shapePath) !== wanted) {
      wrong.push(
        `production holds ${productionCounts.get(shapePath)} at ${shapePath}, the census ` +
          `${counted}${derived.has(path) ? `, derived ${wanted}` : ""}`
      );
    }
  }
  for (const name of shapeNames) {
    const shape = shapeNamed(name);
    for (const [path, value] of countsOf(shape)) {
      if (!Number.isSafeInteger(value) || value < 0)
        wrong.push(`${name} holds ${value} at ${path}`);
    }
    // The rate is no count: a number of 0 or more.
    if (!Number.isFinite(shape.event_rate) || shape.event_rate < 0) {
      wrong.push(`${name} holds the event rate ${shape.event_rate}`);
    }
  }
  expect(wrong).toEqual([]);
  expect([...shapeNames].sort()).toEqual(["ci", "empty", "production", "production-10x"]);
});

test(
  "shapes:counts writes the resolved shape, and dispatch-seed's testdata holds the same bytes",
  async () => {
    const runs = await Promise.all(
      shapeNames.map(async (name) => {
        const run = await runBounded({
          argv: ["bun", "e2e/shapes/counts.ts", "--shape", name],
          bound: "short",
          cwd: dispatchPackage,
          env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
          from: import.meta.url,
        });
        const testdata = readFileSync(
          new URL(`../../../envoy/cmd/dispatch-seed/testdata/counts-${name}.json`, import.meta.url),
          "utf8"
        );
        return { name, run, testdata };
      })
    );
    for (const { name, run, testdata } of runs) {
      expect(run.code, `${run.named} exited ${run.code}:\n${run.stderr}`).toBe(0);
      expect(JSON.parse(run.stdout), `${name}'s printed counts`).toEqual(shapeNamed(name));
      expect(run.stdout, `testdata/counts-${name}.json against ${run.named}`).toBe(testdata);
    }
  },
  rowLimit({ atOnce: ["short", "short", "short", "short"] })
);

test("no other file under e2e holds a table of shape counts", () => {
  expect(
    holdsShapeTable(
      "const SHAPES: Readonly<Record<string, Shape>> = {\n" +
        "  ci: { asks: 4, candidates: 12, comments: 24, repeats: 2, specBytes: 4_096 },\n"
    ),
    "the scan finds the table question-map-load.e2e.ts held at the base"
  ).toBe(true);
  const scanned = [...new Bun.Glob("**/*.ts").scanSync({ cwd: e2eDirectory })]
    .filter(
      (path) =>
        !path.startsWith("__tests__/") && path !== "shapes.ts" && !path.startsWith("shapes/")
    )
    .sort();
  expect(scanned).toContain("question-map-load.e2e.ts");
  expect(
    scanned.filter((path) => holdsShapeTable(readFileSync(`${e2eDirectory}/${path}`, "utf8")))
  ).toEqual([]);
});
