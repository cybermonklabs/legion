// The Pulls interface keeps to Legion's design rules. The rules read source, as tsgo and Biome do,
// so this check is a step of its own (pulls_design in BUILD.bazel), not a row of a Bun test run:
// their type rules build a TypeScript program of the interface and all it imports, which takes
// seconds. One run checks the interface and two planted files, and passes only when it reports
// exactly the planted faults, so a pass also shows that the rules found faults in the same run.
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { designViolations, type SourceFile, themeTokens } from "@legion/design/checks";

const root = join(import.meta.dir, "..");
const folder = join(root, "web/src/surfaces/pulls");
const stylesheet = join(root, "web/src/styles.css");
const theme = themeTokens(
  readFileSync(join(root, "../design/src/theme.css"), "utf8"),
  readFileSync(stylesheet, "utf8")
);
const notInterface = /(\.test|-browser|-fixture)\.tsx?$/;
const sources: SourceFile[] = readdirSync(folder)
  .filter((name) => /\.(tsx?|css)$/.test(name) && !notInterface.test(name))
  .map((name) => ({ path: join(folder, name), text: readFileSync(join(folder, name), "utf8") }));
const planted: SourceFile[] = [
  {
    path: join(folder, "planted.tsx"),
    text: 'export const planted = <p className="mt-0.5 text-base" />;\n',
  },
  {
    path: join(folder, "planted.css"),
    text: ".pulls-planted {\n  margin: 5px;\n  font-size: 13px;\n}\n",
  },
];
const expected = [
  "planted.css:2 spacing margin: 5px",
  "planted.css:3 type font-size: 13px",
  "planted.tsx:1 spacing mt-0.5",
  "planted.tsx:1 type text-base",
];

if (!sources.some(({ path }) => path === join(folder, "index.tsx"))) {
  console.error(`${folder} holds no index.tsx, so this check reads no Pulls interface`);
  process.exit(1);
}
const found = (await designViolations([...sources, ...planted], theme, stylesheet)).map(
  ({ file, line, rule, text }) => `${file.slice(folder.length + 1)}:${line} ${rule} ${text}`
);
const unexpected = found.filter((finding) => !expected.includes(finding));
const missed = expected.filter((finding) => !found.includes(finding));
if (unexpected.length > 0 || missed.length > 0) {
  for (const finding of unexpected) console.error(`breaks a design rule: ${finding}`);
  for (const finding of missed) console.error(`the planted fault was not found: ${finding}`);
  process.exit(1);
}
console.log(
  `The Pulls interface (${sources.length} files) keeps to the design rules, and the same run found the ${expected.length} planted faults.`
);
