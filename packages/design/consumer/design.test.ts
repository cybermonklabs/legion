import { expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";

import { designViolations, type SourceFile, themeTokens } from "../checks";

// The consumer page is held to the package's design rules as any app that imports the package
// is: its source files, its tests left out, their classes compiled against its own stylesheet,
// with the tokens of the package's theme and of the proposed theme it draws. No pending entry
// covers it, so every finding fails. The rules do not read the page's HTML, so it holds no class
// or style attribute.

const ROOT = import.meta.dir;
const STYLESHEET = join(ROOT, "consumer.css");
const HTML = join(ROOT, "index.html");
const SOURCE = /\.([cm]?[jt]sx?|css)$/;
const TEST_NAME = /\.(test|e2e)\.[cm]?[jt]sx?$/;

const theme = themeTokens(
  readFileSync(join(ROOT, "../src/theme.css"), "utf8"),
  readFileSync(join(ROOT, "../src/proposed-theme.css"), "utf8"),
  readFileSync(STYLESHEET, "utf8")
);

/** The consumer's source files under `directory`, by their path from the consumer's root. */
function sources(directory = ROOT): SourceFile[] {
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const path = join(directory, entry.name);
    if (entry.isDirectory()) return sources(path);
    if (!SOURCE.test(entry.name) || TEST_NAME.test(entry.name)) return [];
    return [{ path: relative(ROOT, path), text: readFileSync(path, "utf8") }];
  });
}

const findings = async (files: readonly SourceFile[]) =>
  (await designViolations(files, theme, STYLESHEET)).map(
    ({ file, line, rule, text }) => `${file}:${line}: ${rule}: ${text}`
  );

/** Each class or style attribute of the page's HTML, by its line. */
const attributes = (text: string) =>
  [...text.matchAll(/\s((?:class|style)\s*=)/gi)].map(
    (match) => `index.html:${text.slice(0, match.index).split("\n").length}: ${match[1]}`
  );

test("the consumer page's sources have no finding of the design rules", async () => {
  const files = sources();
  expect(files.map(({ path }) => path)).toEqual(
    expect.arrayContaining(["consumer.css", "main.tsx", "pages/theme.tsx"])
  );
  expect(await findings(files)).toEqual([]);
});

test("control: a page's off-scale padding and the stylesheet's numeric layer are findings", async () => {
  const files = sources().map((file) =>
    file.path === "consumer.css"
      ? { ...file, text: `${file.text}\n.planted { z-index: 50; }\n` }
      : file
  );
  const planted = {
    path: "pages/planted.tsx",
    text: 'export const Page = () => <p className="p-[13px]" />;\n',
  };
  expect(await findings([...files, planted])).toEqual([
    expect.stringMatching(/^consumer\.css:\d+: layer: /),
    expect.stringMatching(/^pages\/planted\.tsx:1: spacing: /),
  ]);
});

test("the page's HTML holds no class or style attribute", () => {
  expect(attributes(readFileSync(HTML, "utf8"))).toEqual([]);
});

test("control: a class on the page's body is a finding", () => {
  const text = readFileSync(HTML, "utf8");
  const planted = text.replace("<body>", '<body class="p-[13px]">');
  expect(planted).not.toBe(text);
  expect(attributes(planted)).toEqual([expect.stringMatching(/^index\.html:\d+: class=$/)]);
});
