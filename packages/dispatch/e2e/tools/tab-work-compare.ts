/**
 * `bun run measure:tab-work:compare -- <run>/verdict.json [--against <other run>/verdict.json]`:
 * prints a compact summary of one tab-work run, or a breach-by-breach difference against another.
 *
 * Exits 0 when it printed; exits 2 with `UNKNOWN: …` on a usage error, a missing file, a file
 * `readVerdict` refuses, or a verdict with no page line.
 */

import { existsSync, readFileSync } from "node:fs";

import {
  COMPARE_USAGE,
  compareRunsLines,
  parseCompareArgs,
  parseVerdictPages,
  singleRunLines,
} from "../tab-work/compare";
import { readVerdict, type TabWorkVerdict } from "../tab-work/report";

const UNKNOWN_EXIT = 2;

function fail(message: string): never {
  console.error(`UNKNOWN: ${message}`);
  process.exit(UNKNOWN_EXIT);
}

function loadVerdict(path: string): TabWorkVerdict {
  if (!existsSync(path)) {
    fail(`${path} does not exist`);
  }
  try {
    const verdict = readVerdict(readFileSync(path, "utf8"));
    parseVerdictPages(verdict);
    return verdict;
  } catch (error) {
    fail(`${path}: ${error instanceof Error ? error.message : String(error)}`);
  }
}

const parsed = parseCompareArgs(process.argv.slice(2));
if (!parsed.parsed) {
  console.error(`UNKNOWN: ${parsed.why}\n${COMPARE_USAGE}`);
  process.exit(UNKNOWN_EXIT);
}

const { args } = parsed;
const first = loadVerdict(args.file);
try {
  const lines =
    args.against === null
      ? singleRunLines(args.file, first)
      : compareRunsLines(args.file, first, args.against, loadVerdict(args.against));
  for (const line of lines) console.log(line);
} catch (error) {
  fail(error instanceof Error ? error.message : String(error));
}
