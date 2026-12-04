/**
 * The census group `guidance` (dispatch://INFRA-7735/spec#b-guidance-census, R3): it fails on
 * prose that a change would have to edit by hand.
 *
 * It reads packages/dispatch/README.md, packages/dispatch/AGENTS.md,
 * packages/dispatch/e2e/playwright.config.ts and each tracked file that names
 * packages/dispatch/README.md (`git grep -l -F` at the repository root). It has a hit for:
 *
 * 1. Each heading of README.md (`#` to `######`, outside a code fence) whose text is the name of
 *    a section that moved out of README.md (R1).
 * 2. A comment share of playwright.config.ts above 25% (R2). A comment line is a line whose first
 *    text after spaces and tabs is `//`, `/*` or `*`.
 * 3. Each citation of a section that README.md does not hold. A citation is each occurrence of
 *    `packages/dispatch/README.md` in a citing file. Where `#` follows it at once it is a link,
 *    and its section is the anchor after the `#`. Else the text after it is joined with the next
 *    two lines of the file, each with its leading spaces and its comment mark (`//`, `#`, `/*`,
 *    `*`) taken off, and each run of spaces made one space. Where the joined text starts with
 *    backticks or quotes, then an optional `)`, `,` and `(`, and an opening double quote, the
 *    section is the text up to the closing double quote; else the citation is bare and gives no
 *    hit. A section must be the text of a heading of README.md, and an anchor the anchor GitHub
 *    gives a heading.
 * 4. Each line of AGENTS.md that names one of the shared lists or `api/client.ts`.
 */
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { CensusGroup, CensusHit } from "../census";

const README = "packages/dispatch/README.md";
const AGENTS = "packages/dispatch/AGENTS.md";
const CONFIG = "packages/dispatch/e2e/playwright.config.ts";

/** The sections that moved out of README.md (R1). */
const MOVED_SECTIONS = [
  "End-to-end tests",
  "What a spec costs the browser lane",
  "Acceptance drivers",
  "The stubbed layer",
  "Projects",
];

/** The names a line of AGENTS.md may not hold: the shared lists, and the client (R3). */
const LIST_NAMES = [
  "SCOPE_ORDER",
  "SCOPE_LABELS",
  "review-routes.ts",
  "hand-written-shapes.md",
  "eventRefreshTargets",
  "api/client.ts",
];

/** The most of playwright.config.ts's lines that may be comment lines (R2). */
const MAX_COMMENT_SHARE = 0.25;

const HEADING = /^ {0,3}#{1,6}[ \t]+(.+?)(?:[ \t]+#+)?[ \t]*$/;
const FENCE = /^ {0,3}(`{3,}|~{3,})/;
const COMMENT_LINE = /^[ \t]*(\/\/|\/\*|\*)/;
const COMMENT_MARK = /^[ \t]*(\/\/|#|\/\*|\*)?/;
/** A link's anchor: the letters, digits, `-` and `_` after the `#`. */
const ANCHOR = /^#([\p{L}\p{N}_-]*)/u;
/** A quoted section: backticks and quotes (taken whole, never given back), an optional `)`, `,`
 *  and `(`, each perhaps after one space, and the section in straight or curly double quotes. */
const QUOTED_SECTION = /^(?=([`'"]*))\1 ?\)? ?,? ?\(? ?["“]([^"”]*)["”]/;

type Heading = { line: number; text: string };
type Citation = { file: string; line: number; section: string | null; link: boolean };

function linesOf(text: string): string[] {
  const lines = text.split("\n");
  if (lines.at(-1) === "") lines.pop();
  return lines;
}

/** Each Markdown heading of a file that is outside a code fence. */
function headingsOf(text: string): Heading[] {
  const headings: Heading[] = [];
  let fence: string | null = null;
  linesOf(text).forEach((line, index) => {
    const marker = FENCE.exec(line)?.[1];
    if (marker !== undefined) {
      if (fence === null) fence = marker;
      else if (marker[0] === fence[0] && marker.length >= fence.length) fence = null;
      return;
    }
    const heading = fence === null ? HEADING.exec(line) : null;
    if (heading) headings.push({ line: index + 1, text: heading[1] });
  });
  return headings;
}

/** GitHub's anchor of a heading. */
function anchorOf(heading: string): string {
  return heading
    .toLowerCase()
    .replace(/ /g, "-")
    .replace(/[^\p{L}\p{N}_-]/gu, "");
}

/** Each occurrence of README.md's path in a file, with the section it cites. */
function citationsOf(file: string, text: string): Citation[] {
  const lines = linesOf(text);
  const citations: Citation[] = [];
  lines.forEach((line, index) => {
    for (let at = line.indexOf(README); at >= 0; at = line.indexOf(README, at + 1)) {
      const after = line.slice(at + README.length);
      const anchor = ANCHOR.exec(after);
      if (anchor) {
        citations.push({ file, line: index + 1, section: anchor[1], link: true });
        continue;
      }
      const next = lines
        .slice(index + 1, index + 3)
        .map((later) => later.replace(COMMENT_MARK, ""));
      const joined = [after, ...next].join(" ").replace(/\s+/g, " ");
      const section = QUOTED_SECTION.exec(joined)?.[2].trim() ?? null;
      citations.push({ file, line: index + 1, section, link: false });
    }
  });
  return citations;
}

/** The tracked files that name README.md's path. */
function citingFiles(repoRoot: string): string[] {
  const grep = Bun.spawnSync(["git", "grep", "-l", "-F", README], { cwd: repoRoot });
  if (grep.exitCode !== 0 && grep.exitCode !== 1) {
    throw new Error(`git grep failed: ${grep.stderr.toString()}`);
  }
  return grep.stdout.toString().split("\n").filter(Boolean);
}

const group: CensusGroup = {
  name: "guidance",
  async run(repoRoot) {
    const texts = new Map<string, string>();
    const read = (path: string): string => {
      const text = texts.get(path) ?? readFileSync(join(repoRoot, path), "utf8");
      texts.set(path, text);
      return text;
    };
    const hits: CensusHit[] = [];

    const headings = headingsOf(read(README));
    const moved = headings.filter((heading) => MOVED_SECTIONS.includes(heading.text));
    for (const heading of moved) {
      hits.push({
        path: `${README}:${heading.line}`,
        detail: `heading "${heading.text}": that section moved out of README.md`,
      });
    }

    const configLines = linesOf(read(CONFIG));
    const commentLines = configLines.filter((line) => COMMENT_LINE.test(line)).length;
    if (commentLines > MAX_COMMENT_SHARE * configLines.length) {
      const share = Math.round((100 * commentLines) / configLines.length);
      hits.push({
        path: CONFIG,
        detail: `${commentLines} comment lines of ${configLines.length} lines (${share}%), above 25%`,
      });
    }

    const sections = new Set(headings.map((heading) => heading.text));
    const anchors = new Set(headings.map((heading) => anchorOf(heading.text)));
    const citations = citingFiles(repoRoot).flatMap((file) => citationsOf(file, read(file)));
    const cited = new Map<string, { count: number; files: Set<string> }>();
    let stale = 0;
    for (const citation of citations) {
      if (citation.section === null) continue;
      const key = citation.link ? `#${citation.section}` : `"${citation.section}"`;
      const entry = cited.get(key) ?? { count: 0, files: new Set<string>() };
      entry.count++;
      entry.files.add(citation.file);
      cited.set(key, entry);
      if (citation.link ? anchors.has(citation.section) : sections.has(citation.section)) continue;
      stale++;
      hits.push({
        path: `${citation.file}:${citation.line}`,
        detail: `cites ${key} of ${README}, which has no such ${citation.link ? "anchor" : "heading"}`,
      });
    }
    const bare = citations.filter((citation) => citation.section === null).length;
    const links = citations.filter((citation) => citation.link).length;
    console.log(`citations with a section: ${citations.length - bare}, of which links: ${links}`);
    for (const [key, entry] of [...cited].sort((a, b) => b[1].count - a[1].count)) {
      console.log(`  ${key}: ${entry.count} in ${entry.files.size} files`);
    }

    const listLines = linesOf(read(AGENTS)).flatMap((line, index) => {
      const named = LIST_NAMES.filter((name) => line.includes(name));
      return named.length > 0 ? [{ line: index + 1, named, text: line.trim() }] : [];
    });
    for (const list of listLines) {
      hits.push({
        path: `${AGENTS}:${list.line}`,
        detail: `names ${list.named.join(", ")}: ${list.text}`,
      });
    }

    return {
      filesRead: texts.size,
      hits,
      counts: {
        headings: moved.length,
        commentLines,
        lines: configLines.length,
        citations: citations.length,
        bareCitations: bare,
        staleCitations: stale,
        listLines: listLines.length,
      },
    };
  },
};

export default group;
