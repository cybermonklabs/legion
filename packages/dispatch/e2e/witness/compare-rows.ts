/** bun e2e/witness/compare-rows.ts <row pairs>
 *  Judges the rows a run of every witness row (`--rows all` of
 *  scripts/e2e/structural-witness-job.sh) pairs where the merge base's run classes its row
 *  `recorded only`: a row whose class holds the merge base to no result of its own
 *  (`resultFailures` in expectations.ts), so that its pass there says only that its run met no
 *  error. Such a row is judged by what the two witness records hold instead.
 *
 *  The head's row is a regression, whatever either row's status, where its record holds anything
 *  the merge base's does not:
 *  - an entry of its judgement's `lost`, `duplicated` or `extra` (judge.ts), each entry named by its
 *    surface, its kind and what it lost (a loss) or its text (a duplicate, an extra), its detail and
 *    the token it stands within left out;
 *  - an entry of the record's `errors`, which a run records after its judgement too (`collectLogs`
 *    in run.ts, `writeWitnessRecord` in record.ts), so that such an error changes no list;
 *    an error is named by its text with the run-specific values below taken out (`runValues`);
 *  - an order: a surface both records hold a text of whose words of the case stand in another order
 *    at the head, over the words each of the two texts holds once as a word of its own.
 *  Entries are counted, as a fixture can hold a word twice and a surface lose it once or twice; a
 *  word a text holds twice is a duplicate, which `duplicated` names, and a word one text lacks is a
 *  loss, which `lost` names, so neither changes an order. The words of the case are the fixture's,
 *  those a step deletes among them, and those the judgement expects, which add those a step types.
 *  The surfaces are the merged tree and each one `recordedSurfaces` (rows.ts) reads, its Markdown
 *  parsed by the headless engine, with a rollback's read as `witnessRow` reads them; a text block
 *  is read as the judge reads it (`textBlockOf`). Where the head's record holds no judgement, its
 *  row is a regression only where it failed. A merge-base row whose record holds no judgement, or
 *  that has no one record, and a head row that passed with no judgement, are unjudged.
 *
 *  A record's errors come from eight places: in record.ts, a drag whose held tree names no
 *  table-shape change, a field the record holds no value of, and the `<n> credential value(s)`
 *  removed; in run.ts, no source commit, an observer that failed (room-probe.ts's `failure`, with
 *  Chromium's socket error after it), a malformed frame (`a malformed frame at <ms>: <reason>`,
 *  the reason doc-wire.ts's `decodeFrame` gives), a page or reader whose read failed (Playwright's
 *  error), and whatever the run threw: the harness's own errors, Playwright's errors and their
 *  call logs, an expect message, and an HTTP answer or psql output a thrown error quotes, whose
 *  text can be the server's. Each value is taken out only in its own form:
 *  - a time in milliseconds since the epoch, 13 digits: the malformed frame's time, and the time
 *    of an admission a thrown error quotes as JSON (run.ts's writer `not admitted writable`);
 *  - a duration, `<n> ms`, `<n>ms` or `<n>s`: surfaces.ts's Markdown read that did not end within
 *    `<n> ms`, Playwright's `Timeout <n>ms exceeded` and its call log's waits, and a Go duration of
 *    the server's (`timed out after 30s`) that an answer quotes;
 *  - a host and port after a scheme (`http://127.0.0.1:<port>`), or as `localhost:`, `127.0.0.1:`
 *    or `[::1]:` and a port: Playwright's call logs (`navigating to "<url>"`), and the refused
 *    connection of surfaces.ts's own HTTP calls (`connect ECONNREFUSED 127.0.0.1:<port>`);
 *  - a UUID in canonical form: an artifact or block id a thrown error names (gestures.ts,
 *    shadow.ts, the path of surfaces.ts's call that timed out) or an answer quotes;
 *  - a Yjs client id as `client <n>` or as `<n>:<clock>`: the server's texts an answer quotes
 *    (`client <n> reads back at clock`, `item <n>:<clock> inserts`);
 *  - both byte counts of doc-wire.ts's `<n> byte(s) after the message, of <n>` (or `short`), a
 *    malformed frame's reason, as a frame's length follows the varints of its client ids and clocks.
 *  Every other number stays: a count, size or tree an expect message or a thrown error quotes,
 *  the clocks, the status of an answer, and the credential values' count, so that another count
 *  reads as another error. A temporary path a text holds stays too, so such an error reads as new.
 *
 *  The row pairs are a JSON array of `RowPair`. Prints one `RowVerdict` a line, as JSON, and exits
 *  0; 2 on a usage error. */
import { readFileSync } from "node:fs";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import {
  type Duplicate,
  type Extra,
  isTextBlock,
  type Judgement,
  type Loss,
  type SurfaceRead,
  textBlockOf,
} from "./judge";
import type { WitnessRecord } from "./record";
import { recordFiles } from "./report";
import { recordedSurfaces } from "./rows";

/** One side's row: its title, Playwright's status, and the directory its witness record was kept
 *  in, null where its last result attaches none. */
export interface RowSide {
  readonly title: string;
  readonly status: string;
  readonly records: string | null;
}

/** A merge-base row of class `recorded only` and the head's row of its title, which `title` is,
 *  without the merge base's class. */
export interface RowPair {
  readonly processes: 1 | 2;
  readonly title: string;
  readonly head: RowSide;
  readonly base: RowSide;
}

export type LossName = Pick<Loss, "surface" | "kind" | "what">;
export type TextName =
  | Pick<Duplicate, "surface" | "kind" | "text">
  | Pick<Extra, "surface" | "kind" | "text">;

/** A surface whose words stand in another order at the head: each side's words that its text
 *  holds once. */
export interface OrderChange {
  readonly surface: string;
  readonly head: readonly string[];
  readonly base: readonly string[];
}

/** What the head's record holds beyond the merge base's: each part that differs, and only those. */
export interface Differences {
  readonly lost?: readonly LossName[];
  readonly duplicated?: readonly TextName[];
  readonly extra?: readonly TextName[];
  readonly errors?: readonly string[];
  readonly order?: readonly OrderChange[];
}

interface Judged {
  readonly processes: 1 | 2;
  readonly title: string;
}

/** A row pair's verdict. A regression names the head's status and what differs, or, where the
 *  head's record holds no judgement, why; an unjudged row names the side whose record falls short,
 *  that side's title and status, and why. Each but no regression carries the line to print. */
export type RowVerdict =
  | (Judged & { readonly kind: "no regression" })
  | (Judged & {
      readonly kind: "regression";
      readonly head: string;
      readonly class: "recorded only";
      readonly line: string;
    } & (Differences | { readonly judgement: null; readonly why: string }))
  | (Judged & { readonly kind: "unjudged"; readonly why: string; readonly line: string } & (
        | { readonly base: string }
        | { readonly head: string }
      ));

/** How long the reads of a pair's Markdown may take, each Markdown read once. */
const PAIR_BUDGET_MS = 60_000;

/** The one witness record kept in `directory`, or why there is none to judge, as a clause that
 *  follows the row it names. */
function readRecord(directory: string | null): WitnessRecord | string {
  if (directory === null) return "whose result attaches no witness record";
  let files: string[];
  try {
    files = recordFiles(directory);
  } catch (error) {
    return `whose output directory cannot be read (${String(error)})`;
  }
  const [file, ...more] = files;
  if (file === undefined || more.length > 0) {
    return `whose output directory holds ${files.length} witness records, not one`;
  }
  try {
    return JSON.parse(readFileSync(file, "utf8")) as WitnessRecord;
  } catch (error) {
    return `whose witness record cannot be read (${String(error)})`;
  }
}

/** The run-specific values an error text can hold, each matched in its own form only, with what
 *  stands for it. A host's port goes before a client id, whose `<n>:<clock>` would read
 *  `127.0.0.1:<port>` as one. */
const runValues: readonly (readonly [RegExp, string])[] = [
  [/\b[\da-f]{8}-[\da-f]{4}-[\da-f]{4}-[\da-f]{4}-[\da-f]{12}\b/giu, "<uuid>"],
  [/\b([a-z][\da-z+.-]*:\/\/)(?:\[[\d.:a-f]+\]|[^\s/:?#@[\]]+):\d+(?!\d)/giu, "$1<host:port>"],
  [/(?<![\w.:[-])(?:localhost|127\.0\.0\.1|\[::1\]):\d+(?!\d)/gu, "<host:port>"],
  [/(?<![\w.])\d{13}(?![\w.])/gu, "<epoch ms>"],
  [/(?<![\w.])\d+(?:\.\d+)?(?: ?ms|s)(?!\w)/gu, "<duration>"],
  [/(?<![\w.])\d+ byte\(s\) (after the message|short), of \d+(?!\w)/gu, "<n> byte(s) $1, of <n>"],
  [/\bclient \d+(?!\w)/gu, "client <client id>"],
  [/(?<![\w.:])\d+(?=:\d+(?![\w.:]))/gu, "<client id>"],
];

/** An error by its text, the run-specific values it holds taken out. */
function errorName(text: string): string {
  return runValues.reduce((left, [value, stands]) => left.replace(value, stands), text);
}

/** The entries of `head` beyond those of `base`: each entry, by its name, as many times more as
 *  `head` holds it than `base` does. */
function beyond<T>(
  head: readonly T[],
  base: readonly T[],
  name: (entry: T) => string = (entry) => JSON.stringify(entry)
): T[] {
  const left = new Map<string, number>();
  for (const entry of base) {
    const key = name(entry);
    left.set(key, (left.get(key) ?? 0) + 1);
  }
  return head.filter((entry) => {
    const key = name(entry);
    const count = left.get(key) ?? 0;
    left.set(key, count - 1);
    return count <= 0;
  });
}

/** A judgement's lists by what names each entry; a not-producible judgement holds none. */
function listsOf(judgement: Judgement): {
  lost: LossName[];
  duplicated: TextName[];
  extra: TextName[];
} {
  if (judgement.verdict === "not producible") return { duplicated: [], extra: [], lost: [] };
  return {
    duplicated: judgement.duplicated.map(({ kind, surface, text }) => ({ surface, kind, text })),
    extra: judgement.extra.map(({ kind, surface, text }) => ({ surface, kind, text })),
    lost: judgement.lost.map(({ kind, surface, what }) => ({ surface, kind, what })),
  };
}

/** The words of `tree`'s text blocks, in document order. */
function treeWords(tree: DocumentJSON): string[] {
  if (isTextBlock(tree)) return textBlockOf(tree).text.split(/\s+/u).filter(Boolean);
  return (tree.content ?? []).flatMap(treeWords);
}

/** The words of each surface `record` holds a text of, by the surface's name. */
async function surfaceWords(
  record: WitnessRecord,
  deadline: number
): Promise<Map<string, string[]>> {
  const surfaces: SurfaceRead[] = [];
  if (record.merged.tree !== null) surfaces.push({ name: "merged", tree: record.merged.tree });
  surfaces.push(...(await recordedSurfaces(record, deadline)));
  const rollback = record.rollback;
  if (rollback !== undefined) {
    const reads = await recordedSurfaces(
      {
        ...record,
        live: { pages: {} },
        markdown: { b: rollback.markdown },
        reloaded: { pages: {}, readers: {} },
        stored: { ...record.stored, final: rollback.stored },
      },
      deadline
    );
    surfaces.push(...reads.map((read) => ({ ...read, name: `rollback:${read.name}` })));
  }
  return new Map(
    surfaces.flatMap(({ name, tree }) => (tree === undefined ? [] : [[name, treeWords(tree)]]))
  );
}

/** The words of `words` that `text` holds once as words of their own, in the order they stand. */
function heldOnce(text: readonly string[], words: ReadonlySet<string>): string[] {
  const counts = new Map<string, number>();
  for (const word of text) if (words.has(word)) counts.set(word, (counts.get(word) ?? 0) + 1);
  return text.filter((word) => counts.get(word) === 1);
}

/** The words of the case `record` holds. */
function caseWords(record: WitnessRecord): string[] {
  const judgement = record.judgement;
  const expected =
    judgement === null || judgement.verdict === "not producible" ? [] : judgement.expected.words;
  return [...record.fixture.words, ...expected];
}

/** Each surface both sides hold a text of whose words of `words` stand in another order at the
 *  head, over the words each of the two texts holds once. */
function orderChanges(
  head: ReadonlyMap<string, string[]>,
  base: ReadonlyMap<string, string[]>,
  words: ReadonlySet<string>
): OrderChange[] {
  return [...head].flatMap(([surface, text]) => {
    const there = base.get(surface);
    if (there === undefined) return [];
    const at = heldOnce(text, words);
    const was = heldOnce(there, words);
    const both = (order: readonly string[], other: readonly string[]) =>
      order.filter((word) => other.includes(word)).join(" ");
    return both(at, was) === both(was, at) ? [] : [{ surface, head: at, base: was }];
  });
}

/** What `head`'s record holds beyond `base`'s, each with its judgement. */
async function differences(
  head: WitnessRecord,
  headJudgement: Judgement,
  base: WitnessRecord,
  baseJudgement: Judgement
): Promise<Differences> {
  const at = listsOf(headJudgement);
  const was = listsOf(baseJudgement);
  const deadline = Date.now() + PAIR_BUDGET_MS;
  const words = new Set([...caseWords(head), ...caseWords(base)]);
  const lost = beyond(at.lost, was.lost);
  const duplicated = beyond(at.duplicated, was.duplicated);
  const extra = beyond(at.extra, was.extra);
  const errors = beyond(head.errors, base.errors, errorName);
  const order = orderChanges(
    await surfaceWords(head, deadline),
    await surfaceWords(base, deadline),
    words
  );
  return {
    ...(lost.length > 0 ? { lost } : {}),
    ...(duplicated.length > 0 ? { duplicated } : {}),
    ...(extra.length > 0 ? { extra } : {}),
    ...(errors.length > 0 ? { errors } : {}),
    ...(order.length > 0 ? { order } : {}),
  };
}

/** The part of a regression's line that says what differs. */
function differenceText(differs: Differences): string {
  const names = (entries: readonly (LossName | TextName)[]) =>
    entries
      .map(
        (entry) => `${entry.surface}: ${entry.kind} ${"what" in entry ? entry.what : entry.text}`
      )
      .join(", ");
  return [
    differs.lost === undefined ? [] : [`it loses ${names(differs.lost)}`],
    differs.duplicated === undefined ? [] : [`it doubles ${names(differs.duplicated)}`],
    differs.extra === undefined ? [] : [`it keeps ${names(differs.extra)}`],
    differs.errors === undefined ? [] : [`it meets ${differs.errors.join(", ")}`],
    differs.order === undefined
      ? []
      : [
          `it orders ${differs.order
            .map(
              ({ base, head, surface }) => `${surface} as ${head.join(" ")}, not ${base.join(" ")}`
            )
            .join(", ")}`,
        ],
  ]
    .flat()
    .join("; ");
}

/** The verdict of `pair`. */
export async function judgeRowPair(pair: RowPair): Promise<RowVerdict> {
  const { processes, title } = pair;
  const counted = `${processes} process(es)`;
  const unjudged = (side: "head" | "base", why: string): RowVerdict => {
    const row = pair[side];
    const where =
      side === "base"
        ? `at the merge base, ${why}`
        : `at the head, ${why}, and recorded only at the merge base`;
    return {
      kind: "unjudged",
      line: `unjudged row: ${counted}: ${row.title} is ${row.status} ${where}`,
      processes,
      title: row.title,
      why,
      ...(side === "base" ? { base: row.status } : { head: row.status }),
    };
  };
  const regressed = `regression: ${counted}: ${title} is recorded only at the merge base and ${pair.head.status} at the head`;
  const noJudgement = "whose record holds no judgement";
  const base = readRecord(pair.base.records);
  if (typeof base === "string") return unjudged("base", base);
  if (base.judgement === null) return unjudged("base", noJudgement);
  const head = readRecord(pair.head.records);
  if (typeof head === "string" || head.judgement === null) {
    const why = typeof head === "string" ? head : noJudgement;
    if (pair.head.status === "expected") return unjudged("head", why);
    return {
      class: "recorded only",
      head: pair.head.status,
      judgement: null,
      kind: "regression",
      line: `${regressed}, ${why}`,
      processes,
      title,
      why,
    };
  }
  let differs: Differences;
  try {
    differs = await differences(head, head.judgement, base, base.judgement);
  } catch (error) {
    return unjudged(
      "head",
      `whose surfaces, or the merge base's, cannot be read (${String(error)})`
    );
  }
  if (Object.keys(differs).length === 0) return { kind: "no regression", processes, title };
  return {
    class: "recorded only",
    head: pair.head.status,
    kind: "regression",
    line: `${regressed}, unlike the record of the merge base: ${differenceText(differs)}`,
    processes,
    title,
    ...differs,
  };
}

if (import.meta.main) {
  const [pairs, ...rest] = process.argv.slice(2);
  if (pairs === undefined || rest.length > 0) {
    console.error("usage: bun e2e/witness/compare-rows.ts <row pairs>");
    process.exit(2);
  }
  const verdicts: string[] = [];
  for (const pair of JSON.parse(readFileSync(pairs, "utf8")) as RowPair[]) {
    verdicts.push(`${JSON.stringify(await judgeRowPair(pair))}\n`);
  }
  await Bun.write(Bun.stdout, verdicts.join(""));
  process.exit(0);
}
