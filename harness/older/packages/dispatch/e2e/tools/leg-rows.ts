import { appendFileSync, existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { type LegRows, legRowFaults, shownRow } from "../leg-rows";

const usage =
  "usage: bun packages/dispatch/e2e/tools/leg-rows.ts <rows-dir> <leg>...\n" +
  "  <rows-dir>  the directory holding each leg's <leg>.selection.jsonl and <leg>.ran.jsonl\n" +
  "  <leg>       a group the run's shard legs owed, such as full-shard-11";

if (import.meta.main) {
  const [dir, ...names] = process.argv.slice(2);
  if (dir === undefined || names.length === 0) {
    console.error(usage);
    process.exit(2);
  }
  const lines = (path: string) =>
    readFileSync(path, "utf8")
      .split("\n")
      .filter((line) => line !== "");
  const faults: string[] = [];
  const legs: LegRows[] = [];
  for (const leg of names) {
    const selection = join(dir, `${leg}.selection.jsonl`);
    const ran = join(dir, `${leg}.ran.jsonl`);
    const absent = [selection, ran].filter((path) => !existsSync(path));
    if (absent.length > 0) {
      faults.push(
        `${leg} wrote no row list (${absent.join(", ")} absent), so what it ran cannot be read`
      );
      continue;
    }
    legs.push({ leg, ran: lines(ran), selection: lines(selection) });
  }
  if (faults.length === 0) faults.push(...legRowFaults(legs, shownRow));
  const summary = process.env.GITHUB_STEP_SUMMARY;
  const say = (line: string) => {
    console.log(line);
    if (summary) appendFileSync(summary, `${line.replace(/^::[^:]*::/, "")}\n\n`);
  };
  if (faults.length > 0) {
    for (const fault of faults) say(`::error title=dispatch-browser leg rows::${fault}`);
    process.exit(1);
  }
  const rows = new Set(legs.flatMap((leg) => leg.selection)).size;
  say(
    `::notice title=dispatch-browser leg rows::the ${legs.length} shard legs selected ${rows} rows ` +
      "between them and ran each on exactly one leg of those that selected it"
  );
}
