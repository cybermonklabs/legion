/** The Markdown the task-comment drawing rows seed, each a file of the repository, never a string
 *  in a spec (docs/testing/a-dispatch-browser-row.md):
 *
 *  - the four task forms, a checked and an unchecked task before a heading and before a quote, and
 *    the predicate's negative shapes, from pmdoc's corpus (`testdata/corpus/`, read through
 *    `fixture` of `web/src/__tests__/pmdoc-fixtures.ts`, with the Yjs update its generator
 *    recorded) and its near set (`testdata/task-form-near/`, whose comment-only paragraph Go's
 *    document parser refuses, read with the tree the generator recorded in
 *    `testdata/task-form-near.json`);
 *  - the search-origin sources of `api/testdata/search_task_origins/`, with the eligible ordinals
 *    the producer owes each one (`task-comments.json`) and the raw snippet and tree pinned main
 *    answered for it (`main.json`, captured by `TestCaptureSearchTaskOriginBaseline` on
 *    f6e969538d9747d457ad3cf40e39593b7e7e07c6). */

import { readFileSync } from "node:fs";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { fixture, taskFormNearFixtures } from "../../web/src/__tests__/pmdoc-fixtures";
import { FORMS, formTree } from "../../web/src/features/refs/task-form-drawing-fixture";
import { type HtmlOccurrence, htmlOccurrences } from "./trees";

/** One Markdown file the rows seed, with the tree pmdoc's generator read it into. */
export interface DrawingFixture {
  readonly name: string;
  /** The file's bytes. */
  readonly markdown: string;
  /** The tree pmdoc's generator read the file into, with its block ids. */
  readonly tree: DocumentJSON;
  /** The parsed document's whole Yjs state, recorded by the generator for either fixture set. */
  readonly yjs_update_v1_b64: string;
  /** The file's `html` nodes, each with whether the predicate takes it. */
  readonly occurrences: readonly HtmlOccurrence[];
}

/** The corpus file `name`. */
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

/** The near set `task-form-near.json` records, read once, by name. */
const nearEntries = new Map(taskFormNearFixtures().map((entry) => [entry.name, entry]));

/** The near-set entry `name`, with the Markdown and the tree `task-form-near.json` records. */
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

/** The four task forms of "Drawing surfaces and input modes": checked and unchecked, before a
 *  heading and before a quote, each holding exactly one comment the predicate takes. */
export function formFixtures(): DrawingFixture[] {
  return FORMS.map(({ name }) => corpus(name));
}

/** The shapes of "Drawing predicate cases" that keep pinned main's drawing: another value in the
 *  form's place, words before or after the comment, the comment in a later paragraph, in an
 *  ordinary item, and in a plain paragraph. No comment of any of them is the form's. */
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

/** The corpus file that holds a checked task form over a heading and then more than 500 nodes, so
 *  a block body draws it in slices (`ATTACH_BATCH`, `paintsAcrossTasks`). */
export function slicedFixture(): DrawingFixture {
  return corpus("checked-task-form-then-three-hundred-paragraphs");
}

/** The corpus file whose task form is the second item of a list under a plain item, which the
 *  move transition joins into that item. */
export function secondItemFixture(): DrawingFixture {
  return corpus("task-form-second-item");
}

/** The corpus file of a checked task form over a code block: four lines, so the Referenced by
 *  list clamps it (`CLAMP_LINES`). */
export function codeFormFixture(): DrawingFixture {
  return corpus("task-form-checked-code");
}

/** The corpus file of the checked task form before a heading whose words cite the excerpt-kept
 *  rows' target document (`dispatch://DRAW/artifact/kepttarget-md`): a mention inside the form,
 *  whose stored cut is the heading that holds it. */
export function mentionInFormFixture(): DrawingFixture {
  return corpus("graph-excerpt-mention-in-a-form-heading");
}

/** Which callout holds a mention in its `title`: one whose id is longer than any graph node's
 *  (`text.MaxBlockIDBytes`), which the block index leaves out, or one of an ordinary id, which is a
 *  block of the graph. */
export type CalloutIndexing = "unindexed" | "indexed";

/** The corpus files of a callout whose `title` cites the excerpt-kept rows' target and which holds
 *  the checked task form before a heading, its id as `indexing` says: the mention starts in the
 *  callout's opening line, outside every block the callout holds, so the block that holds it is
 *  the callout, whose first 480 runes (`BlockExcerptRunes`) end right after the task's comment.
 *  `stamped` holds the comment alone in the task's first paragraph, and `live` the same text with
 *  words after the comment, past those 480 runes. */
export function calloutMentionFixtures(indexing: CalloutIndexing): {
  readonly stamped: DrawingFixture;
  readonly live: DrawingFixture;
} {
  const name = `graph-excerpt-mention-in-an-${indexing}-callout-title`;
  return { live: corpus(`${name}-then-words`), stamped: corpus(name) };
}

/** The corpus file whose checked task has words after its comment, which keeps pinned main's
 *  drawing: a cut of it right after the comment must keep the comment too, since the text it
 *  was cut from decides it. */
export function wordsAfterFixture(): DrawingFixture {
  return corpus("inline-drawing-after-checked");
}

/** The corpus file of a paragraph and then the words-after task, whose first 240 runes, the head
 *  of an item's own text a read of the reference graph cuts (`excerptRunes`, `refs/heads.go`),
 *  end right after the task's comment. */
export function itemHeadCutFixture(): DrawingFixture {
  return corpus("inline-drawing-after-checked-at-the-item-head-cut");
}

/** The corpus file of a paragraph of 279 characters and then the words-after task, whose start
 *  as an ask hit draws an answer (`ANSWER_PREVIEW_CHARS`, 280 characters of text, of
 *  `AskHitStatus.tsx`) keeps the task's comment and leaves out the words after it. */
export function answerHeadCutFixture(): DrawingFixture {
  return corpus("inline-drawing-after-checked-at-the-answer-head-cut");
}

/** The corpus file of a checked task form whose task holds a heading on its next line, which the
 *  search-ask row answers an ask with: the start of that hit's answer must keep the task's state
 *  and that heading, which its tree names. */
export function answerFormFixture(): DrawingFixture {
  return corpus("task-form-checked-heading");
}

const originDirectory = new URL(
  "../../../envoy/internal/dispatch/api/testdata/search_task_origins/",
  import.meta.url
);

/** One named source of the search-origin case table (`cases.json`). */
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

/** An ask source: its question, options and answer, as the capture wrote them. */
export interface AskSource {
  readonly question: string;
  readonly options?: readonly { readonly label: string; readonly description?: string }[];
  readonly answer?: { readonly selected: readonly string[]; readonly text?: string };
}

/** What pinned main answered for a source: its raw snippet and snippet tree. */
export interface OriginBaseline {
  readonly name: string;
  readonly snippet: string | null;
  readonly snippet_tree: DocumentJSON | null;
  readonly raw_source: string;
}

function originJSON<T>(file: string): T {
  return JSON.parse(readFileSync(new URL(file, originDirectory), "utf8")) as T;
}

/** The case table, its oracle and pinned main's capture, read the first time a row asks for a
 *  case, so a row that draws no search hit loads without them. */
let origins:
  | {
      readonly cases: readonly OriginCase[];
      readonly ordinals: Readonly<Record<string, number[]>>;
      readonly baselines: ReadonlyMap<string, OriginBaseline>;
    }
  | undefined;

/** The named search-origin case, with the ordinals its producer owes and pinned main's answer. */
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

/** A document source's exact bytes: a JSON string where the file is JSON (`crlf-document.json`),
 *  the file's bytes otherwise. */
export function documentSource(source: OriginCase): string {
  return source.file.endsWith(".json")
    ? originJSON<string>(source.file)
    : readFileSync(new URL(source.file, originDirectory), "utf8");
}

/** An ask source: the JSON file's question, options and answer, or a Markdown file's bytes as the
 *  question alone, as the capture read it. */
export function askSource(source: OriginCase): AskSource {
  return source.file.endsWith(".json")
    ? originJSON<AskSource>(source.file)
    : { question: readFileSync(new URL(source.file, originDirectory), "utf8") };
}
