/** `bun packages/dispatch/e2e/tools/leg-rows.ts <rows-dir> <leg>...`: whether the full-lane shard
 *  targets ran each row of their selection exactly once, read from the two lists each target's
 *  leg writes into its outputs' `rows/` directory (`<leg>.selection.jsonl` and `<leg>.ran.jsonl`,
 *  e2e/shard-reporter.ts).
 *
 * Who runs it: .github/scripts/shard-owed.sh rows, at the step "Compare the full-lane shard
 * targets' row ids" of each `shard (<entry>)` job of .github/workflows/ci.yaml that holds a
 * full-lane shard target, through `bazel run //packages/dispatch:e2e_leg_rows`. The script reads
 * the targets and the entries that hold them from the run's shard-plan, and acts only when it
 * sees every owed target's lists in its entry's uploaded artifact. It copies those lists into
 * one directory, its own entry's from the copy it downloaded for its own-items check and the
 * others' from their downloads, so two entries that act judge the same lists. It hands this tool
 * that directory and every owed leg's name, shard-1 to shard-<n>. The check itself is
 * `legRowFaults` (e2e/leg-rows.ts), which says why a row count cannot see a row no leg ran.
 *
 * It prints one `::error::` line per fault, each naming the rows and the legs, and exits 1; a leg
 * named here whose two lists are not both in the directory is a fault too, since a leg that wrote
 * nothing has shown nothing, and so is a list it cannot read (a directory in its place, a read
 * that throws), named with its leg and its file. With no fault it prints one `::notice::` line
 * with the count and exits 0. Each line's message is escaped as a workflow command's
 * (e2e/tools/workflow-command.ts), and also goes, as it is, to $GITHUB_STEP_SUMMARY where the
 * runner sets it.
 */
import { appendFileSync, existsSync, readFileSync } from "node:fs";
import { join } from "node:path";

import { type LegRows, legRowFaults, shownRow } from "../leg-rows";
import { workflowCommand } from "./workflow-command";

const usage =
  "usage: bun packages/dispatch/e2e/tools/leg-rows.ts <rows-dir> <leg>...\n" +
  "  <rows-dir>  the directory holding each leg's <leg>.selection.jsonl and <leg>.ran.jsonl\n" +
  "  <leg>       a shard leg the run owed, such as shard-1";

if (import.meta.main) {
  const [dir, ...names] = process.argv.slice(2);
  if (dir === undefined || names.length === 0) {
    console.error(usage);
    process.exit(2);
  }
  const faults: string[] = [];
  const legs: LegRows[] = [];
  for (const leg of names) {
    // A list that cannot be read is absent where nothing is at its path, and otherwise unreadable
    // (a directory in its place, any read that throws): a fault naming the leg and the file.
    const absent: string[] = [];
    const unreadable: string[] = [];
    const [selectionRows, ranRows] = [`${leg}.selection.jsonl`, `${leg}.ran.jsonl`].map((name) => {
      const path = join(dir, name);
      try {
        return readFileSync(path, "utf8")
          .split("\n")
          .filter((line) => line !== "");
      } catch (error) {
        if (!existsSync(path)) {
          absent.push(path);
        } else {
          unreadable.push(
            `${leg} could not read row list ${path}: ${error instanceof Error ? error.message : String(error)}`
          );
        }
        return undefined;
      }
    });
    if (absent.length > 0) {
      faults.push(
        `${leg} wrote no row list (${absent.join(", ")} absent), so what it ran cannot be read`
      );
    } else if (selectionRows && ranRows) {
      legs.push({ leg, ran: ranRows, selection: selectionRows });
    } else {
      faults.push(...unreadable);
    }
  }
  // A leg whose lists are absent or unreadable leaves the others unjudgeable as a whole: its rows
  // would read as run on no leg. So the cross-check runs only over a complete set.
  if (faults.length === 0) faults.push(...legRowFaults(legs, shownRow));
  const summary = process.env.GITHUB_STEP_SUMMARY;
  const say = (command: "error" | "notice", message: string) => {
    console.log(workflowCommand(command, { title: "dispatch-browser leg rows" }, message));
    if (summary) appendFileSync(summary, `${message}\n\n`);
  };
  if (faults.length > 0) {
    for (const fault of faults) say("error", fault);
    process.exit(1);
  }
  const rows = new Set(legs[0]?.selection ?? []).size;
  say(
    "notice",
    `the ${legs.length} shard legs read one selection of ${rows} rows and ran each of them on ` +
      "exactly one leg"
  );
}
