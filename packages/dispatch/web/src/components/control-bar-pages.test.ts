import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { stripComments } from "../__tests__/strip-comments";

/** The surfaces named by R8, kept separate from the source file inventory below. */
const PAGES = [
  "the Inbox at /",
  "the Inbox drawer",
  "the project List",
  "the project Board",
  "the Agents page",
  "the Delivery page",
  "the search bar",
  "an issue's Artifacts tab",
  "the priorities page",
  "a priority's own page",
] as const;

type Page = (typeof PAGES)[number];

/** Each feature file that uses `ControlRow` in JSX, and the surfaces it is expected to serve.
 *  A shared file can serve several surfaces; the browser tests check what each surface mounts. */
const BAR_FILES: Readonly<Record<string, readonly Page[]>> = {
  "agents/AgentsPage.tsx": ["the Agents page"],
  "artifacts/ArtifactsTab.tsx": ["an issue's Artifacts tab"],
  "delivery/DeliveryPage.tsx": ["the Delivery page"],
  "inbox/Inbox.tsx": ["the Inbox at /", "the Inbox drawer"],
  // Threads draws the one bar (`fit`, content O22) but is no surface R8 names, so it serves
  // none of `PAGES`.
  "issue-page/threads/ThreadChoices.tsx": [],
  "priorities/priority-table-controls.tsx": ["the priorities page"],
  "project/IssueBoard.tsx": ["the project Board"],
  "project/issues-table-page.tsx": [
    "the project List",
    "the priorities page",
    "a priority's own page",
  ],
  "search/SearchPalette.tsx": ["the search bar"],
};

const FEATURES_ROOT = join(import.meta.dir, "..", "features");

/** Every non-test source file under `web/src/features/`, by its path there. */
function featureFiles(dir: string): string[] {
  return readdirSync(dir, { withFileTypes: true }).flatMap((entry) => {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) return featureFiles(path);
    const source = entry.name.endsWith(".ts") || entry.name.endsWith(".tsx");
    const test = entry.name.endsWith(".test.ts") || entry.name.endsWith(".test.tsx");
    return source && !test ? [path.slice(FEATURES_ROOT.length + 1)] : [];
  });
}

/** A JSX use of `ControlRow`, read from code with its comments stripped. A type-only import
 *  such as the phone head's `PhoneRowParts` draws nothing: `Inbox.tsx` draws that bar too. */
const DRAWS_CONTROL_ROW = /<ControlRow\b/;

test("the ControlRow source inventory matches JSX uses and accounts for all R8 surfaces", () => {
  const drawing = featureFiles(FEATURES_ROOT)
    .filter((path) => {
      const source = readFileSync(join(FEATURES_ROOT, path), "utf8");
      return (
        source.includes("<ControlRow") &&
        DRAWS_CONTROL_ROW.test(stripComments(source, `features/${path}`))
      );
    })
    .sort();
  const unnamed = drawing.filter((path) => BAR_FILES[path] === undefined);
  expect(
    unnamed,
    `${unnamed.join(", ")} uses ControlRow but is missing from the source inventory`
  ).toEqual([]);
  const represented = new Set(drawing.flatMap((path) => BAR_FILES[path] ?? []));
  const unrepresented = PAGES.filter((page) => !represented.has(page));
  expect(
    unrepresented,
    `no file in the inventory is mapped to ${unrepresented.join(", ")}`
  ).toEqual([]);
  const gone = Object.keys(BAR_FILES).filter((path) => !drawing.includes(path));
  expect(gone, `${gone.join(", ")} no longer uses ControlRow in JSX`).toEqual([]);
});
