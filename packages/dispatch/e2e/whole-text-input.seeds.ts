/**
 * `e2e/whole-text-input.e2e.ts`'s one seeded state, and what it is made of: every issue a row of
 * that file reads, each by its spec and title. The run seeds it once, before the first row, in one
 * stack, and puts a copy of it in each other stack's Postgres (`runSeeds`, e2e/run-block-states.ts);
 * each row then reads a fresh copy of it (`blockState`, e2e/test.ts). It is a module of its own,
 * apart from the spec, because the run seeds it in a process of its own, which loads no spec.
 */

import type { BlockSeed } from "./reset";

/** The word shapes, in the order of the document's copies. */
export const SHAPES = [
  "Zed",
  " Zed",
  "Zed ",
  "Zed\nMore",
  "\nZed",
  "- Zed",
  "1. Zed",
  "**Zed**",
  "*Zed",
] as const;

/** Where the words go: the block each copy holds, and where its caret goes. In the outer item of
 *  `- - Bravo` the caret goes in the outer item's empty paragraph, before the inner item. */
export const PLACES = {
  cell: {
    block: "| Head |\n| --- |\n| Alpha |",
    caret: "after Alpha",
    name: "at the end of a table cell's words",
  },
  code: {
    block: "```\nAlpha\n```",
    caret: "after Alpha",
    name: "at the end of a code block's text",
  },
  heading: { block: "# Alpha", caret: "after Alpha", name: "at the end of a heading" },
  middle: { block: "# AlphaBravo", caret: "before Bravo", name: "in the middle of a heading" },
  item: { block: "- Bravo", caret: "before Bravo", name: "at the start of a list item" },
  opened: {
    block: "Alpha x \\*\\*ZeBravo",
    caret: "before Bravo",
    name: "after an opened x **Ze in a paragraph",
  },
  outer: { block: "- - Bravo", caret: "outer item", name: "in the outer item of - - Bravo" },
  paragraph: {
    block: "Alpha Bravo",
    caret: "before Bravo",
    name: "inside a paragraph, after Alpha",
  },
} as const;

export type Place = keyof typeof PLACES;

/** The spec `expectSaved` reads: one copy of `place`'s block for each of `count` shapes. */
export function savedSpec(place: Place, count: number): string {
  const { block } = PLACES[place];
  return Array.from({ length: count }, (_, index) => `Case ${index + 1}.\n\n${block}\n`).join("\n");
}

/** Blocks whose empty last line Enter ends: the list of a list item, or a quote. */
export const BLOCK_ENDS = [
  { name: "at the end of a list item", spec: "- Alpha\n\nOther\n" },
  { name: "at the end of a quote", spec: "> Alpha\n\nOther\n" },
] as const;

/** The specs of the rows that put words in over a selection (`expectSelectionInput`): one of the
 *  paragraphs `Alpha` and `Bravo`, which a selection runs across, and one of `Alpha` alone. */
export const SELECTION_SEEDS = { across: "Alpha\n\nBravo\n", insideAlpha: "Alpha\n" } as const;

/** The issue `expectSelectionInput` reads `how` over a selection of the spec `place.seed` in. */
export function selectionIssue(
  place: { readonly seed: string },
  how: "insert" | "keys" | readonly string[]
): { readonly spec: string; readonly title: string } {
  return {
    spec: place.seed,
    title: how === "keys" ? "Typed reference" : "Text put in over a selection",
  };
}

/** Every issue a row of this file reads (`seededIssues`), which the file's one seed makes: the
 *  issue each helper names, for every place and selection its rows put words in. A row whose issue
 *  is missing here fails, naming it. */
function fileIssues(): readonly WantedIssue[] {
  const shapeCounts = [1, SHAPES.filter((shape) => !shape.includes("\n")).length, SHAPES.length];
  const both = (spec: string, title: string): WantedIssue[] => [
    { spec, title },
    { spec, title: "Words put in whole" },
  ];
  const issues: WantedIssue[] = [
    // expectSaved, at each place and each count of shapes its rows put in.
    ...(Object.keys(PLACES) as Place[]).flatMap((place) =>
      shapeCounts.map((count) => ({ spec: savedSpec(place, count), title: "Words put in whole" }))
    ),
    // expectSavedOver, and the whole inputs over a shared selected prefix and suffix.
    { spec: "Alpha\n\nBravo\n", title: "Words put in over a selection" },
    { spec: "Alpha x OldBravo\n", title: "Whole input over a shared prefix" },
    { spec: "Alpha x OldyBravo\n", title: "Whole input over a shared prefix and suffix" },
    // expectComposedOver, expectWhatEnterGives, expectDelimitersBeforeEnter.
    { spec: "Alpha\n\nBravo\n", title: "Zed composed over a selection" },
    ...both("Alpha\n\nOther\n", "Zed and Enter"),
    { spec: "Alpha\n\nOther\n", title: "Delimiters before a line break" },
    // expectWhatTheKeysGive, at each block end and in the outer item.
    ...[...BLOCK_ENDS.map(({ spec }) => spec), "- - Bravo\n\nOther\n"].flatMap((spec) =>
      both(spec, "The keys")
    ),
    // expectKeysThenDeletionAndUndo.
    { spec: "Alpha Bravo\n", title: "Keys typed, then another editor's deletion" },
    // expectSelectionInput, inserted and typed, at each place of a selection.
    ...[SELECTION_SEEDS.across, SELECTION_SEEDS.insideAlpha].flatMap((seed) =>
      (["insert", "keys"] as const).map((how) => selectionIssue({ seed }, how))
    ),
  ];
  const keys = new Set<string>();
  return issues.filter((issue) => {
    const key = JSON.stringify([issue.spec, issue.title]);
    if (keys.has(key)) return false;
    keys.add(key);
    return true;
  });
}

/** An issue a row reads, as its seed made it: its key, its spec's id and the Markdown the server
 *  saved for the spec. */
export interface SeededIssue {
  readonly title: string;
  readonly key: string;
  readonly primary_artifact_id: string;
  readonly markdown: string;
}

/** An issue a row reads: the Markdown of its spec, and its title. */
export interface WantedIssue {
  readonly spec: string;
  readonly title: string;
}

/** How many of the seed's issues go in at once (`issuesSeed`). */
const SEED_LANES = 8;

/** The issues of every row of this file, each of its spec and title, in the project CORE: one
 *  seeded state, which each row reads a fresh copy of (`blockState`, e2e/test.ts). */
function issuesSeed(
  issues: readonly WantedIssue[]
): BlockSeed<{ readonly issues: readonly SeededIssue[] }> {
  return {
    name: "whole-text-input issues",
    params: { issues },
    run: async (api) => {
      await api.createProject({ key: "CORE", name: "Core" });
      // The issues go in side by side, `SEED_LANES` at a time: one after another they took 3.5 s of
      // the seed in each worker. A row finds its issue by its spec and title, never by its key.
      const made: SeededIssue[] = [];
      let taken = 0;
      const lane = async (): Promise<void> => {
        for (let index = taken++; index < issues.length; index = taken++) {
          const { spec, title } = issues[index];
          // Several issues share a title, which an unforced create refuses as a possible duplicate.
          const issue = await api.createIssue({ force: true, project: "CORE", spec, title });
          const { markdown } = await api.getArtifactText(issue.primary_artifact_id);
          made[index] = {
            key: issue.key,
            markdown,
            primary_artifact_id: issue.primary_artifact_id,
            title,
          };
        }
      };
      await Promise.all(Array.from({ length: SEED_LANES }, lane));
      return { issues: made };
    },
  };
}

/** The file's one seed: every issue a row reads (`fileIssues`). */
export const fileSeed = issuesSeed(fileIssues());

/** The run's seeds of this spec (e2e/run-block-states.ts): the one state every row reads. */
export const runSeeds: readonly BlockSeed[] = [fileSeed];
