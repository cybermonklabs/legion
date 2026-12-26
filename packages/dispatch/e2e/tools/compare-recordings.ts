import { readFileSync, realpathSync } from "node:fs";
import { join, resolve } from "node:path";

import { chromiumStubProjectNames, stubProjectNames } from "../configurations";
import { type Har, statusDrift } from "../stub/recording";
import { committedRecordings, recordingsUnder } from "../stub/recordings";

const usage =
  "usage: bun e2e/tools/compare-recordings.ts <fresh>\n" +
  "  <fresh>  the directory the re-recording wrote, which must not be the committed set";

const fresh = process.argv[2];
if (fresh === undefined) {
  console.error(usage);
  process.exit(2);
}

function directoryIdentity(path: string): string {
  const absolute = resolve(path);
  try {
    return realpathSync(absolute);
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return absolute;
    throw error;
  }
}

if (directoryIdentity(fresh) === directoryIdentity(committedRecordings)) {
  console.error(
    `${fresh} is the committed set itself, so every comparison would be a recording against ` +
      "itself. Point the re-recording at a directory of its own with " +
      "DISPATCH_E2E_STUB_RECORDINGS and pass that directory here."
  );
  process.exit(2);
}

const allCommitted = new Set(recordingsUnder(committedRecordings));
const engines = new Set(
  stubProjectNames.filter((project) => !chromiumStubProjectNames.includes(project))
);
const notRecorded = new Set<string>();
const committedFiles = [...allCommitted].filter((name) => {
  const project = name.slice(0, name.indexOf("/"));
  if (!engines.has(project)) return true;
  notRecorded.add(project);
  return false;
});
for (const project of [...notRecorded].sort()) console.log(`not re-recorded: ${project}`);
const freshFiles = recordingsUnder(fresh);
if (committedFiles.length === 0) {
  console.error(`${committedRecordings} holds no recording, so there is nothing to compare`);
  process.exit(2);
}
if (freshFiles.length === 0) {
  console.error(`${fresh} holds no recording, so the re-recording wrote nothing`);
  process.exit(2);
}

const read = (root: string, name: string): Har =>
  JSON.parse(readFileSync(join(root, name), "utf8")) as Har;

const moved: string[] = [];
const gone: string[] = [];
for (const name of committedFiles) {
  if (!freshFiles.includes(name)) {
    gone.push(name);
    continue;
  }
  for (const line of statusDrift(read(committedRecordings, name), read(fresh, name))) {
    moved.push(`  ${name}\n    ${line}`);
  }
}
const uncommitted = freshFiles.filter((name) => !allCommitted.has(name));

if (moved.length === 0 && gone.length === 0 && uncommitted.length === 0) {
  console.log(
    `every one of the ${committedFiles.length} committed recordings still answers as it holds`
  );
  process.exit(0);
}
if (moved.length > 0) {
  console.error(`${moved.length} route(s) no longer answer as their recording holds:`);
  for (const line of moved) console.error(line);
}
for (const name of gone) {
  console.error(`  ${name}: the re-recording wrote no such file, so no row writes it any more`);
}
for (const name of uncommitted) {
  console.error(`  ${name}: the re-recording wrote this, and the tree holds no committed copy`);
}
console.error(
  "\nThe re-recorded set is this run's `dispatch-browser-recordings` artifact. Replace only " +
    "the Chromium project directories under packages/dispatch/e2e/__recordings__, rather than " +
    "copying over them, and read the diff. Leave the Firefox and WebKit directories in place. " +
    "\n\nRead the recording step first, because this comparison runs even where it " +
    "failed, and a row that failed leaves one of two things. A row that threw while seeding " +
    "wrote no recording at all, so it is named above as one no row writes any more while its " +
    "committed copy is sound. A row that threw in its body wrote one all the same - record " +
    "mode writes the file after the row for every outcome but a skip - so that recording " +
    "holds whatever the row reached before it failed. In either case fix the row and record " +
    "again rather than replacing the directory, which would delete the first and commit the " +
    "second."
);
process.exit(1);
