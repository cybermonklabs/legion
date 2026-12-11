/** `bun e2e/tools/row-map.ts [--write]`: the map of what moved to the stubbed layer, what stayed
 *  on the real stack and what left the pull-request lane. The tool prints the map, and `--write`
 *  writes it to `e2e/row-map.md`, which git ignores.
 *
 *  dispatch://INFRA-1407's k2 asks, for every row the change moved, what it asserted before and
 *  what it asserts after, and for every row it did not move, the server behaviour its assertion
 *  depends on. At 994 declared rows the second half is hundreds of lines, and past about 48,000
 *  characters a pull-request body links its evidence rather than inlining it
 *  (`skills/legion-worker/references/pr-body.md`), so the map is not in the body. A reader
 *  generates it.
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
 *  - **A row that left the pull-request lane** is a row with no `@pr` tag. It runs on the full
 *    lane, which the merge queue and the nightly run, so it still gates `main`.
 *
 *  `--search` also reads each moved row's recording for the literals its assertions name and
 *  prints the hits, which is k2's negative control made mechanical: a row whose asserted text is
 *  in its own recording is reading back something the server wrote rather than something the
 *  page computed, and a reviewer reads that short list rather than hundreds of lines of prose.
 */
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { listing, projectArguments } from "../__tests__/playwright-listing";
import {
  detailsAckProjectNames,
  multiprocessSpecs,
  outOfDefaultProjectNames,
  rowsOfListing,
  stubProjectNames,
} from "../configurations";
import { movedRowNotes, newInTheStubbedLayer, unchangedByTheMove } from "../stub/moved-row-notes";
import {
  committedRecordings,
  familyOf,
  recordingFamily,
  recordingFor,
  recordingsUnder,
} from "../stub/recordings";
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
// The second names every project out of the default selection (`outOfDefaultProjectNames`,
// e2e/configurations.ts), in one listing: the wall-clock projects, the Details press timing
// project and the bus project. They carry `default: false`, the three wall-clock ones since
// dispatch://INFRA-1280, so a listing that names no project holds none of the 53 clock rows in
// five files, including `inbox-dismissed-timing.e2e.ts`, no row of
// `issue-page-details-ack.e2e.ts` and no row of `answer-parties.bus.e2e.ts`. With only the default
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

// One entry per moved row and not one per project it runs in: `stub` runs every stubbed row
// and `stub-phone` runs the `@phone` ones again at a phone's width, so each of those rows is
// listed twice by the listing and once here. What the map says of a row - the file it lives
// in, what the move did to what it asserts, and why a recording can answer it - is true of the
// row rather than of the viewport it ran at.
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

// Every committed recording belongs to a row the listing still names and expects to run.
// Nothing else on a pull request checks this: record mode writes the path of the row it is
// running and deletes nothing, so a row that is renamed or removed leaves its `.har` and
// `.scene.json` behind, the contract test goes on reading them because they are still valid
// bodies, and the pull request merges green. The first nightly on `main` then re-records,
// finds a committed file no row wrote, and fails - with the full lane in that same run red
// beside it. This is the one-way half of that comparison, and it needs no harness: the
// listing names the rows, and `recordingFor` is the same rule the fixture writes by.
//
// A row the listing marks `skipped` owns nothing, because it will not run: that is a row
// skipped where it is declared - `test.fixme`, which is how a flaky row is parked,
// `test.skip(title, fn)`, a `describe.skip`, or a describe-level `test.skip(true)` or
// `test.fixme()`. Each is decided when the file is read, so the row runs no fixture at all,
// and the replay's own guard cannot see it; this is where it is caught instead.
//
// What is left to the replay is the row the listing cannot read: one that skips itself inside
// its body, and one that has stopped taking `scene`. Both are listed and expected to run, so
// they own their file here, and only the run knows otherwise (`deadRecordingGuard`,
// `e2e/stub/stub-test.ts`). A describe-level modifier whose condition is a function of a
// worker fixture is seen by neither: the listing marks its rows `passed`, and Playwright runs
// it before any test-scoped fixture. `packages/dispatch/e2e/stub/README.md`, "The stubbed layer",
// says so, and every stubbed row skips inside its own body.
const owned = new Set(
  moved.filter((row) => row.expectedStatus !== "skipped").map((row) => recordingFor(row, ".har"))
);
const unowned = recordingsUnder(committedRecordings).filter((path) => !owned.has(path));
if (unowned.length > 0) {
  throw new Error(
    "These committed recordings belong to no row that the listing names and expects to run, " +
      "so the next re-record run would report each of them as written by no row any more. " +
      "Delete each, with the `.scene.json` beside it, or restore the row that wrote it - a " +
      "row the listing marks skipped, `test.fixme` among them, writes nothing while it stays " +
      `so:\n  ${unowned.join("\n  ")}`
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
// these two listings runs the multiprocess files, which declare the real stack all the same.
const unused = Object.entries(declarations)
  .filter(
    ([file, { choice }]) =>
      choice === "real" && !multiprocessSpecs.test(file) && !realFileSet.has(file)
  )
  .map(([file]) => file);
if (unused.length > 0) {
  throw new Error(
    "These files declare @stack real, but the listing names no real-stack rows in them. " +
      `Check each file's rows and project configuration:\n  ${unused.join("\n  ")}`
  );
}
const handRunFiles = new Set(realFiles);
for (const row of real) {
  if (!detailsAckProjectNames.includes(row.project)) handRunFiles.delete(row.file);
}
const realLines = realFiles.map((file) => [
  `\`e2e/${file}\``,
  handRunFiles.has(file)
    ? `Hand-run measurement; not run in CI. ${declarations[file].text}`
    : declarations[file].text,
]);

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
text, which says why a recording or a builder can answer its rows.

${table(["file", "row", "assertion before and after", "why a recording can answer it"], movedLines)}

## The rows that stayed, and the server behaviour they depend on

One line per file, with the text of its \`@stack real\` declaration. The Details press timing
measurement is marked hand-run in its line and does not run in CI. Every other row of these files
that the last table does not name runs on the full lane alone: at the merge queue, which gates
\`main\`, and on the nightly. What such a row loses is feedback on the pull request itself.

${table(["file", "the server behaviour its rows depend on"], realLines)}
`;

if (process.argv.includes("--write")) {
  writeFileSync(mapPath, document);
  console.log(`wrote ${mapPath}`);
} else {
  process.stdout.write(document);
}

if (process.argv.includes("--search")) {
  // k2's negative control, made mechanical. For each stub spec file, the literals its rows
  // assert that its own recordings also hold.
  //
  // What a hit means, and what it does not. Most hits are the file's own seeding read back: a
  // row that seeds "Review this tablet issue." and asserts the page shows it will find that
  // text in its recording, and that is the layer working. A hit is worth a look when the
  // literal is something **the server wrote rather than the row** - a key it minted, a count it
  // computed, a message it chose - because then the recording answers the claim and the
  // server's own rule is no longer exercised. The tool cannot tell the two apart, so it prints
  // the list and a reviewer reads it; that is the division k2 asks for.
  const literal = /(?:toHaveText|toContainText|getByText|toHaveValue)\(\s*"([^"]{4,})"/g;
  const files = [...new Set(moved.map((row) => row.file))].sort();
  const committed = recordingsUnder(committedRecordings);
  if (committed.length === 0) {
    throw new Error(
      `There are no recordings under ${committedRecordings}, so this search would read nothing and ` +
        "report nothing. Record them with `bun run e2e:stub:record` in packages/dispatch."
    );
  }
  console.error(
    "Literals a stubbed row asserts that its own recording also holds. Most are the row's own " +
      "seeding; read each for a value the server chose rather than the row.\n"
  );
  for (const file of files) {
    const source = readFileSync(`${suiteDirectory}${file}`, "utf8");
    const family = familyOf(file);
    // A row that runs in both stubbed projects has a recording under each, so a family's
    // recordings are every committed path the layout reads that family out of.
    const recorded = new Map<string, string>();
    for (const name of committed.filter((path) => recordingFamily(path) === family)) {
      recorded.set(name, readFileSync(join(committedRecordings, name), "utf8"));
    }
    const hits = new Set<string>();
    for (const match of source.matchAll(literal)) {
      for (const [name, text] of recorded) {
        if (text.includes(match[1])) {
          hits.add(`${JSON.stringify(match[1])} in ${name}`);
          break;
        }
      }
    }
    if (hits.size > 0) {
      console.error(`e2e/${file}`);
      for (const hit of [...hits].sort()) console.error(`  ${hit}`);
    }
  }
}
