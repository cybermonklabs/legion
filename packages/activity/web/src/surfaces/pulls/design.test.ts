import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { type SourceFile, themeTokens, untypedDesignViolations } from "@legion/design/checks";

const folder = import.meta.dir;
const stylesheet = join(folder, "../../styles.css");
const theme = themeTokens(
  readFileSync(join(folder, "../../../../../design/src/theme.css"), "utf8"),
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

test("the Pulls interface keeps to Legion's design rules, and the same run reports planted faults", async () => {
  expect(sources.map(({ path }) => path)).toContain(join(folder, "index.tsx"));
  const found = (await untypedDesignViolations([...sources, ...planted], theme, stylesheet)).map(
    ({ file, line, rule, text }) => `${file.slice(folder.length + 1)}:${line} ${rule} ${text}`
  );
  expect(found).toEqual([
    "planted.css:2 spacing margin: 5px",
    "planted.css:3 type font-size: 13px",
    "planted.tsx:1 spacing mt-0.5",
    "planted.tsx:1 type text-base",
  ]);
});
