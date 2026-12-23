import { freeze } from "./page-structure";
import * as partDashboard from "./page-words-dashboard";
import * as partJ from "./page-words-j";
import * as partL from "./page-words-l";
import * as partM from "./page-words-m";
import * as partN from "./page-words-n";
import * as partS from "./page-words-s";
import * as partT from "./page-words-t";
import * as partThreads from "./page-words-threads";
import * as partU from "./page-words-u";
import * as partW from "./page-words-w";
import * as partX from "./page-words-x";
import * as partY from "./page-words-y";
import * as partZ from "./page-words-z";

export const TABLE_NAMES = [
  "NODE_TYPE_NAMES",
  "BLOCK_TYPE_NAMES",
  "NODE_STATE_WORDS",
  "PRESET_NAMES",
  "FILTER_SIGNAL_WORDS",
  "CONTENTS_MARK_WORDS",
  "SPEC_WORDS",
  "DECISIONS_WORDS",
  "VERIFICATION_WORDS",
  "PLAN_WORDS",
  "NODE_REFERENCES_WORDS",
  "EMPTY_STATE_LINES",
  "GAP_LINES",
  "GAP_WORDS",
  "PROGRESS_NOUNS",
  "STATE_LINES",
  "ANSWER_LINES",
  "CHECK_WHEN_WORDS",
  "RESULT_STANDS_WORDS",
  "RESULT_VERDICT_WORDS",
  "DELIVERY_STATE_WORDS",
  "BLOCKED_BY_REFUSALS",
  "DUE_DATE_REFUSALS",
  "APPROVAL_STATE_WORDS",
  "CONTROL_LABELS",
  "BLOCK_ATTRIBUTE_LABELS",
  "NODE_FACT_LABELS",
  "AUTHOR_KIND_WORDS",
  "FILE_WORDS",
  "GLYPH_TOKENS",
] as const;

export type TableName = (typeof TABLE_NAMES)[number];

export const CLOSED_TABLE_NAMES = [
  "PRESET_NAMES",
  "CHECK_WHEN_WORDS",
  "RESULT_STANDS_WORDS",
  "DELIVERY_STATE_WORDS",
  "AUTHOR_KIND_WORDS",
] as const satisfies readonly TableName[];

type ClosedTableName = (typeof CLOSED_TABLE_NAMES)[number];

export interface PartWords {
  readonly add: { readonly [Name in Exclude<TableName, ClosedTableName>]?: object } & {
    readonly [Name in ClosedTableName]?: never;
  };
  readonly unasked: readonly unknown[];
  readonly answers: readonly unknown[];
}

export interface WordFile {
  readonly file: string;
  readonly module: { readonly default: PartWords };
}

export interface WordClash {
  readonly key: string;
  readonly files: readonly [string, string];
}

export const WORD_FILES = [
  { file: "page-words-j.ts", module: partJ },
  { file: "page-words-l.ts", module: partL },
  { file: "page-words-m.ts", module: partM },
  { file: "page-words-n.ts", module: partN },
  { file: "page-words-s.ts", module: partS },
  { file: "page-words-t.ts", module: partT },
  { file: "page-words-u.ts", module: partU },
  { file: "page-words-w.ts", module: partW },
  { file: "page-words-x.ts", module: partX },
  { file: "page-words-y.ts", module: partY },
  { file: "page-words-z.ts", module: partZ },
  { file: "page-words-dashboard.ts", module: partDashboard },
  { file: "page-words-threads.ts", module: partThreads },
] as const satisfies readonly WordFile[];

type AddedIn<
  File extends WordFile,
  Name extends TableName,
> = File["module"]["default"]["add"] extends { readonly [Key in Name]: infer Words }
  ? Words
  : unknown;

type AddedBy<Files extends readonly WordFile[], Name extends TableName> = Files extends readonly [
  infer First extends WordFile,
  ...infer Rest extends readonly WordFile[],
]
  ? AddedIn<First, Name> & AddedBy<Rest, Name>
  : unknown;

const TABLE_FILE = "page-words.ts";

function isTable(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function joinTables<
  Name extends TableName,
  Main extends object,
  Files extends readonly WordFile[],
>(
  name: Name,
  main: Main,
  files: Files
): { readonly table: Main & AddedBy<Files, Name>; readonly clashes: readonly WordClash[] } {
  const clashes: WordClash[] = [];
  const adders = new Map<object, Map<string, string>>();

  function merge(
    target: Record<string, unknown>,
    words: object,
    file: string,
    giver: string,
    path: string
  ): void {
    const added = adders.get(target) ?? new Map<string, string>();
    adders.set(target, added);
    for (const [key, word] of Object.entries(words)) {
      const held = target[key];
      const heldGiver = added.get(key) ?? giver;
      if (!Object.hasOwn(target, key)) {
        target[key] = structuredClone(word);
        added.set(key, file);
      } else if (isTable(held) && isTable(word)) {
        merge(held, word, file, heldGiver, `${path}.${key}`);
      } else {
        clashes.push({ key: `${path}.${key}`, files: [heldGiver, file] });
      }
    }
  }

  const table: Record<string, unknown> = {};
  merge(table, main, TABLE_FILE, TABLE_FILE, name);
  for (const { file, module } of files) {
    const words = module.default.add[name];
    if (words !== undefined) merge(table, words, file, TABLE_FILE, name);
  }
  return freeze({ table: table as Main & AddedBy<Files, Name>, clashes });
}

const joinedTables = new Map<TableName, object>();
const wordClashes: WordClash[] = [];

export const JOINED_TABLES: ReadonlyMap<TableName, object> = joinedTables;

export const WORD_CLASHES: readonly WordClash[] = wordClashes;

export function joinWords<Name extends TableName, Main extends object>(
  name: Name,
  main: Main
): Main & AddedBy<typeof WORD_FILES, Name> {
  const { table, clashes } = joinTables(name, main, WORD_FILES);
  joinedTables.set(name, table);
  wordClashes.push(...clashes);
  return table;
}

export const PART_UNASKED_SOURCES: readonly unknown[] = freeze(
  WORD_FILES.flatMap<unknown>(({ module }) => module.default.unasked)
);

export const PART_ANSWER_SOURCES: readonly unknown[] = freeze(
  WORD_FILES.flatMap<unknown>(({ module }) => module.default.answers)
);
