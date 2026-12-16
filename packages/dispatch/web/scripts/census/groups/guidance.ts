/**
 * The census group `guidance`: it fails on prose that a change would have to edit by hand.
 *
 * It reads packages/dispatch/e2e/playwright.config.ts and has a hit for a comment share above 25%.
 * A comment line is a line whose first text after spaces and tabs is `//`, `/*` or `*`.
 */
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { CensusGroup, CensusHit } from "../census";

const CONFIG = "packages/dispatch/e2e/playwright.config.ts";

/** The most of playwright.config.ts's lines that may be comment lines. */
const MAX_COMMENT_SHARE = 0.25;

const COMMENT_LINE = /^[ \t]*(\/\/|\/\*|\*)/;

const group: CensusGroup = {
  name: "guidance",
  async run(repoRoot) {
    const lines = readFileSync(join(repoRoot, CONFIG), "utf8").split("\n");
    if (lines.at(-1) === "") lines.pop();
    const commentLines = lines.filter((line) => COMMENT_LINE.test(line)).length;
    const hits: CensusHit[] = [];
    if (commentLines > MAX_COMMENT_SHARE * lines.length) {
      const share = Math.round((100 * commentLines) / lines.length);
      hits.push({
        path: CONFIG,
        detail: `${commentLines} comment lines of ${lines.length} lines (${share}%), above 25%`,
      });
    }
    return { filesRead: 1, hits, counts: { commentLines, lines: lines.length } };
  },
};

export default group;
