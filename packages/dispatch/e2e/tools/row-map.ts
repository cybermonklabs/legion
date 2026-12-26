import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import {
  type Listing,
  multiprocessSpecs,
  outOfDefaultProjectNames,
  pageCaptureSpecs,
  rowsOfListing,
  stubProjectNames,
  verifiedGithubSpecs,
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

const suiteDirectory = fileURLToPath(new URL("..", import.meta.url));
const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const mapPath = fileURLToPath(new URL("../row-map.md", import.meta.url));
const listingTimeout = 360_000;

const declarations = stackDeclarations(suiteDirectory);

function table(header: readonly string[], rows: readonly (readonly string[])[]): string {
  return [
    `| ${header.join(" | ")} |`,
    `| ${header.map(() => "---").join(" | ")} |`,
    ...rows.map((row) => `| ${row.map((cell) => cell.replaceAll("|", "\\|")).join(" | ")} |`),
  ].join("\n");
}

async function listing(extra: readonly string[]): Promise<Listing> {
  const argv = ["bunx", "playwright", "test", "--config", "e2e/playwright.config.ts", ...extra];
  const child = Bun.spawn([...argv, "--list", "--reporter=json"], {
    cwd: dispatchPackage,
    env: { HOME: process.env.HOME ?? "", PATH: process.env.PATH ?? "" },
    stderr: "pipe",
    stdout: "pipe",
    timeout: listingTimeout,
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (code !== 0) {
    const command = ["playwright test --list", ...extra].join(" ");
    throw new Error(`${command} exited ${code}:\n${stderr}\n${stdout}`);
  }
  return JSON.parse(stdout) as Listing;
}

const [defaultListing, clockListing] = await Promise.all([
  listing([]),
  listing(outOfDefaultProjectNames.map((project) => `--project=${project}`)),
]);
const rows = [...rowsOfListing(defaultListing), ...rowsOfListing(clockListing)];
const moved = rows.filter((row) => stubProjectNames.includes(row.project));
const real = rows.filter((row) => !stubProjectNames.includes(row.project));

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

const realFileSet = new Set(real.map((row) => row.file));
const realFiles = [...realFileSet].sort();
const missing = realFiles.filter((file) => declarations[file]?.choice !== "real");
if (missing.length > 0) {
  throw new Error(
    "These files have real-stack rows but do not declare @stack real. Check each file's " +
      `declaration and the project that lists it:\n  ${missing.join("\n  ")}`
  );
}
const unused = Object.entries(declarations)
  .filter(
    ([file, { choice }]) =>
      choice === "real" &&
      !multiprocessSpecs.test(file) &&
      !pageCaptureSpecs.test(file) &&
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

It carries no counts, deliberately. Every tree that works on this suite adds and removes rows,
and a map that counted them would change with each of their pull requests, for a change that
has nothing to do with what this map says. What it names instead is stable under that: the rows
this change moved, and the files whose rows stayed with the server behaviour those rows depend
on, which is what k2 is read from. The counts a reader wants are measured rather than listed:
they are in k1's recorded result and in the pull request's body.

A row added to a file this map already names changes nothing here. Each spec file declares its
choice in its own \`@stack\` tag. Before listing rows, the generation reads these declarations with
\`e2e/stub/stack-declaration.ts\` and refuses any faulty declaration.

## The rows that moved

Each row's third column says what the move did to what it asserts. What a move changes is the
file the row lives in, the fixture it takes and the server behind it; usually it touches no line
of what the row asserts, which is what makes "before and after" a mechanical claim rather than a
prose one, and a row where something did change says so in that column. A row of a file written
in the stubbed layer from the start never moved, and that column says so instead. The fourth
column reads the file's \`@stack stub\` text, which says why a recording or a builder can answer
its rows.

${table(["file", "row", "assertion before and after", "why a recording can answer it"], movedLines)}

## The rows that stayed, and the server behaviour they depend on

One line per file, with the text of its \`@stack real\` declaration.

${table(["file", "the server behaviour its rows depend on"], realLines)}
`;

if (process.argv.includes("--write")) {
  writeFileSync(mapPath, document);
  console.log(`wrote ${mapPath}`);
} else {
  process.stdout.write(document);
}

if (process.argv.includes("--search")) {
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
