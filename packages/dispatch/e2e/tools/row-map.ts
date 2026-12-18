/** `bun e2e/tools/row-map.ts [--write]`: the map of what moved to the stubbed layer, what stayed
 *  on the real stack and what left the pull-request lane. The tool prints the map, and `--write`
 *  writes it to `e2e/row-map.md`, which git ignores.
 *
 *  dispatch://INFRA-1407's k2 asks, for every row the change moved, what it asserted before and
 *  what it asserts after, and for every row it did not move, the server behaviour its assertion
 *  depends on. At 994 declared rows the second half is hundreds of lines, so the map is not
 *  in the pull-request body. A reader generates it.
 *
 *  The map is generated, and git does not keep it. A map that git kept would change on each
 *  pull request that adds a row, and two such pull requests would conflict in it.
 *  `e2e/__tests__/row-map.test.ts` generates the map on each run and fails on each refusal of
 *  this tool.
 *
 *  Where each half comes from:
 *
 *  - **A row that moved** is a row of a `*.stub.e2e.ts` file. A move renames the file, lifts
 *    the shared seeding into the fixture and adds the lane tag to the title, and usually
 *    changes no line of what the row asserts, which is what makes "before and after" a
 *    mechanical claim rather than a prose one. A row where something did change says so, from
 *    `e2e/stub/moved-row-notes.ts`. The `@stack stub` text in its file says why it may be stubbed.
 *  - **A row that stayed** carries its file's `@stack real` text, which says what server
 *    behaviour its rows need.
 *  - **A row that left the pull-request lane** is a row with no `@pr` tag. Except for the
 *    manual-only view-switch timing rows, it runs on the full lane, which the merge queue and
 *    the nightly run, so it still gates `main`.
 */
import { writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { listing, projectArguments } from "../__tests__/playwright-listing";
import {
  multiprocessSpecs,
  outOfDefaultProjectNames,
  rowsOfListing,
  stubProjectNames,
  verifiedGithubSpecs,
} from "../configurations";
import { movedRowNotes, newInTheStubbedLayer, unchangedByTheMove } from "../stub/moved-row-notes";
import { stackDeclarations } from "../stub/stack-declaration";

// A listing names a file relative to the config's own directory, which is `e2e/`.
const suiteDirectory = fileURLToPath(new URL("..", import.meta.url));
const mapPath = fileURLToPath(new URL("../row-map.md", import.meta.url));

const declarations = stackDeclarations(suiteDirectory);

function table(header: readonly string[], rows: readonly (readonly string[])[]): string {
  return [
    `| ${header.join(" | ")} |`,
    `| ${header.map(() => "---").join(" | ")} |`,
    ...rows.map((row) => `| ${row.map((cell) => cell.replaceAll("|", "\\|")).join(" | ")} |`),
  ].join("\n");
}

// The two `playwright test --list` subprocesses this map is read from, started together so the
// second collects while the first does. Each runs through `e2e/__tests__/playwright-listing.ts`,
// which holds the argv, the working directory, the environment floor and what a non-zero exit
// says. Each is a bounded child, so what it cost is in the line this generation prints on its
// own stderr when that child ends (`e2e/__tests__/bounded-subprocess.ts`).
//
// The second names the clock, on-demand view timing and bus projects (`outOfDefaultProjectNames`
// in e2e/configurations.ts), in one listing. They carry `default: false`, so a listing that names
// no project holds none of their rows: no clock row, no row of `issue-page-view-ack.e2e.ts` and
// no row of `answer-parties.bus.e2e.ts`. With only the default
// listing, this tool originally refused with "the listing names no real-stack row in them:
// heavy-bodies.e2e.ts, nested-directive.e2e.ts", when those two were the whole clock set.
// Neither listing names a process count, so both run
// one Dispatch process, which is the only mode whose project list declares these projects at all.
const [defaultListing, clockListing] = await Promise.all([
  listing(import.meta.url, "e2e/playwright.config.ts", {}),
  listing(
    import.meta.url,
    "e2e/playwright.config.ts",
    {},
    projectArguments(outOfDefaultProjectNames)
  ),
]);
const rows = [...rowsOfListing(defaultListing), ...rowsOfListing(clockListing)];
const moved = rows.filter((row) => stubProjectNames.includes(row.project));
const real = rows.filter((row) => !stubProjectNames.includes(row.project));

// One entry per moved row and not one per project it runs in: `stub` runs every stubbed row but
// the layout rows, which `stub-layout` runs, and `stub-phone` runs the `@phone` ones again at a
// phone's width, so each of those rows is listed twice by the listing and once here. What the
// map says of a row - the file it lives in, what the move did to what it asserts, and why a
// builder can answer it - is true of the row rather than of the viewport it ran at.
//
// The usual sentence is that the move touched no line of what the row asserts, which is what
// k2 is read from. A row where that is false carries its own note instead
// (`e2e/stub/moved-row-notes.ts`), because a reviewer reads this map rather than the diff and
// a row the usual sentence covers is a row nobody looks at.
const noteKey = (row: { file: string; title: string }): string => `${row.file} › ${row.title}`;
const movedLines = [
  ...new Map(
    moved.map((row) => [
      noteKey(row),
      [
        `\`e2e/${row.file}\``,
        row.title,
        movedRowNotes[noteKey(row)] ?? newInTheStubbedLayer[row.file] ?? unchangedByTheMove,
        declarations[row.file].text,
      ],
    ])
  ).values(),
].sort((a, b) => a[0].localeCompare(b[0]) || a[1].localeCompare(b[1]));

// A note for a row the listing does not name reads as a current account of a row that is gone
// or renamed, which is the same fault the map itself exists to prevent. The other direction
// cannot be checked here: nothing in this checkout holds a row's assertions before the move,
// so whether a row needs a note is a person's reading.
const named = new Set(moved.map(noteKey));
const strayNotes = Object.keys(movedRowNotes).filter((key) => !named.has(key));
if (strayNotes.length > 0) {
  throw new Error(
    "e2e/stub/moved-row-notes.ts holds a note for these rows, and the listing names no moved " +
      `row of that file and title: delete each entry, or correct its key.\n  ${strayNotes.join("\n  ")}`
  );
}
const stubFiles = new Set(moved.map((row) => row.file));
const strayFiles = Object.keys(newInTheStubbedLayer).filter((file) => !stubFiles.has(file));
if (strayFiles.length > 0) {
  throw new Error(
    "e2e/stub/moved-row-notes.ts calls these files new in the stubbed layer, and the listing " +
      `names no stubbed row in them: delete each entry.\n  ${strayFiles.join("\n  ")}`
  );
}

// One entry per real-stack file, which is the granularity the declarations are written at, with
// the rows it still holds. A file with real-stack rows that does not declare the real stack would
// carry no sentence on the server behaviour those rows need.
const realFileSet = new Set(real.map((row) => row.file));
const realFiles = [...realFileSet].sort();
const missing = realFiles.filter((file) => declarations[file]?.choice !== "real");
if (missing.length > 0) {
  throw new Error(
    "These files have real-stack rows but do not declare @stack real. Check each file's " +
      `declaration and the project that lists it:\n  ${missing.join("\n  ")}`
  );
}
// And the other direction: a file that declares the real stack and whose every row moved, or that
// no listed project runs any more, tells a reader something that is no longer true. No project of
// these two listings runs the multiprocess files or the verified GitHub specs, which list only in
// their own two-process profiles and declare the real stack all the same.
const unused = Object.entries(declarations)
  .filter(
    ([file, { choice }]) =>
      choice === "real" &&
      !multiprocessSpecs.test(file) &&
      !verifiedGithubSpecs.test(`/${file}`) &&
      !realFileSet.has(file)
  )
  .map(([file]) => file);
if (unused.length > 0) {
  throw new Error(
    "These files declare @stack real, but the listing names no real-stack rows in them. " +
      `Check each file's rows and project configuration:\n  ${unused.join("\n  ")}`
  );
}
const realLines = realFiles.map((file) => [`\`e2e/${file}\``, declarations[file].text]);

const document = `# The row map of dispatch://INFRA-1407

Generated by \`bun e2e/tools/row-map.ts\` from \`playwright test --list\`, and git does not keep
it. The tool prints this map, and \`--write\` writes it to \`e2e/row-map.md\`, which git ignores.
\`e2e/__tests__/row-map.test.ts\` generates it on each run and fails on each refusal of the tool.

It carries no counts, deliberately. Every tree that works on this suite adds and removes rows,
and a map that counted them would change with each of their pull requests, for a change that
has nothing to do with what this map says. What it names instead is stable under that: the rows
this change moved, and the files whose rows stayed with the server behaviour those rows depend
on, which is what k2 is read from. The real-stack rows the pull-request lane keeps are not
listed either, for the same reason - every tree that tags or retitles one would change this
map - and each of them carries its own \`// @pr: \` reason in the source, beside the tag, which
is where a reviewer reads it. The counts a reader wants are measured rather than listed: they
are in k1's recorded result and in the pull request's body.

A row added to a file this map already names changes nothing here. Each spec file declares its
choice in its own \`@stack\` tag. Before listing rows, the generation reads these declarations with
\`e2e/stub/stack-declaration.ts\` and refuses any faulty declaration.

## The rows that moved

Each row's third column says what the move did to what it asserts. What a move changes is the
file the row lives in, the fixture it takes, the server behind it, and the \` @pr\` the title
gained for the lane axis; usually it touches no line of what the row asserts, which is what
makes "before and after" a mechanical claim rather than a prose one, and a row where something
did change says so in that column. A row of a file written in the stubbed layer from the start
never moved, and that column says so instead. The fourth column reads the file's \`@stack stub\`
text, which says why a builder can answer its rows.

${table(["file", "row", "assertion before and after", "why a builder can answer it"], movedLines)}

## The rows that stayed, and the server behaviour they depend on

One line per file, with the text of its \`@stack real\` declaration.
The rows of \`e2e/issue-page-view-ack.e2e.ts\` are manual-only: no CI job runs them.
Every other row of these files that the last table does not name runs on the full lane alone:
at the merge queue, which gates \`main\`, and on the nightly.
What such a row loses is feedback on the pull request itself.

${table(["file", "the server behaviour its rows depend on"], realLines)}
`;

if (process.argv.includes("--write")) {
  writeFileSync(mapPath, document);
  console.log(`wrote ${mapPath}`);
} else {
  process.stdout.write(document);
}
