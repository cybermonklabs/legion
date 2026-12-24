import { readFileSync } from "node:fs";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture, taskFormNearFixtures } from "../../web/src/__tests__/pmdoc-fixtures";
import { FORMS, formTree } from "../../web/src/features/refs/task-form-drawing-fixture";
import { type HtmlOccurrence, htmlOccurrences } from "./trees";

export interface DrawingFixture {
  readonly name: string;
  readonly markdown: string;
  readonly tree: DocumentJSON;
  readonly yjs_update_v1_b64: string;
  readonly occurrences: readonly HtmlOccurrence[];
}

function corpus(name: string): DrawingFixture {
  const entry = fixture(name);
  return {
    markdown: entry.markdown,
    name,
    occurrences: htmlOccurrences(entry.pm_json),
    tree: entry.pm_json,
    yjs_update_v1_b64: entry.yjs_update_v1_b64,
  };
}

const nearEntries = new Map(taskFormNearFixtures().map((entry) => [entry.name, entry]));

function near(name: string): DrawingFixture {
  const entry = nearEntries.get(name);
  if (entry === undefined) throw new Error(`task-form-near.json names no entry ${name}`);
  const tree = formTree(name) as DocumentJSON;
  return {
    markdown: entry.markdown,
    name,
    occurrences: htmlOccurrences(tree),
    tree,
    yjs_update_v1_b64: entry.yjs_update_v1_b64,
  };
}

export function formFixtures(): DrawingFixture[] {
  return FORMS.map(({ name }) => corpus(name));
}

export function negativeFixtures(): DrawingFixture[] {
  return [
    ...["other", "before", "after"].flatMap((place) =>
      ["checked", "unchecked"].map((state) => corpus(`inline-drawing-${place}-${state}`))
    ),
    near("inline-drawing-later-checked"),
    near("inline-drawing-later-unchecked"),
    near("inline-drawing-plain-item"),
    near("inline-drawing-plain-paragraph"),
  ];
}

export function slicedFixture(): DrawingFixture {
  return corpus("checked-task-form-then-three-hundred-paragraphs");
}

export function secondItemFixture(): DrawingFixture {
  return corpus("task-form-second-item");
}

export function codeFormFixture(): DrawingFixture {
  return corpus("task-form-checked-code");
}

export function mentionInFormFixture(): DrawingFixture {
  return corpus("graph-excerpt-mention-in-a-form-heading");
}

export type CalloutIndexing = "unindexed" | "indexed";

export function calloutMentionFixtures(indexing: CalloutIndexing): {
  readonly stamped: DrawingFixture;
  readonly live: DrawingFixture;
} {
  const name = `graph-excerpt-mention-in-an-${indexing}-callout-title`;
  return { live: corpus(`${name}-then-words`), stamped: corpus(name) };
}

export function wordsAfterFixture(): DrawingFixture {
  return corpus("inline-drawing-after-checked");
}

export function itemHeadCutFixture(): DrawingFixture {
  return corpus("inline-drawing-after-checked-at-the-item-head-cut");
}

export function answerHeadCutFixture(): DrawingFixture {
  return corpus("inline-drawing-after-checked-at-the-answer-head-cut");
}

export function answerFormFixture(): DrawingFixture {
  return corpus("task-form-checked-heading");
}

const originDirectory = new URL(
  "../../../envoy/internal/dispatch/api/testdata/search_task_origins/",
  import.meta.url
);

export interface OriginCase {
  readonly name: string;
  readonly kind: "document" | "ask" | "comment" | "message";
  readonly file: string;
  readonly query: string;
  readonly rows: readonly string[];
  readonly partial?: boolean;
  readonly cut_contains?: string;
  readonly cut_lacks?: string;
  readonly window_starts_with?: string;
}

export interface AskSource {
  readonly question: string;
  readonly options?: readonly { readonly label: string; readonly description?: string }[];
  readonly answer?: { readonly selected: readonly string[]; readonly text?: string };
}

export interface OriginBaseline {
  readonly name: string;
  readonly snippet: string | null;
  readonly snippet_tree: DocumentJSON | null;
  readonly raw_source: string;
}

function originJSON<T>(file: string): T {
  return JSON.parse(readFileSync(new URL(file, originDirectory), "utf8")) as T;
}

let origins:
  | {
      readonly cases: readonly OriginCase[];
      readonly ordinals: Readonly<Record<string, number[]>>;
      readonly baselines: ReadonlyMap<string, OriginBaseline>;
    }
  | undefined;

export function originCase(name: string): {
  readonly source: OriginCase;
  readonly eligible: readonly number[];
  readonly baseline: OriginBaseline;
} {
  origins ??= {
    baselines: new Map(
      originJSON<{ records: OriginBaseline[] }>("main.json").records.map((record) => [
        record.name,
        record,
      ])
    ),
    cases: originJSON<OriginCase[]>("cases.json"),
    ordinals: originJSON<Record<string, number[]>>("task-comments.json"),
  };
  const source = origins.cases.find((candidate) => candidate.name === name);
  const eligible = origins.ordinals[name];
  const baseline = origins.baselines.get(name);
  if (source === undefined || eligible === undefined || baseline === undefined) {
    throw new Error(
      `search_task_origins names no case ${name} in cases.json, task-comments.json and main.json`
    );
  }
  return { baseline, eligible, source };
}

export function documentSource(source: OriginCase): string {
  return source.file.endsWith(".json")
    ? originJSON<string>(source.file)
    : readFileSync(new URL(source.file, originDirectory), "utf8");
}

export function askSource(source: OriginCase): AskSource {
  return source.file.endsWith(".json")
    ? originJSON<AskSource>(source.file)
    : { question: readFileSync(new URL(source.file, originDirectory), "utf8") };
}
