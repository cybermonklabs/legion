/** `bun e2e/tools/blob-rows.ts shard <lane>-shard-<n>` or `bun e2e/tools/blob-rows.ts alone <project>`,
 *  from packages/dispatch: the row-count check of one Dispatch browser target.
 *
 * Who runs it: .github/scripts/dispatch-browser-shard-suite.sh for a shard target,
 * .github/scripts/dispatch-browser-alone-suite.sh for an alone target, the layout target among
 * them, and packages/design/scripts/consumer-browser.sh for //packages/design:consumer_browser, a
 * shard target by its tags (design-consumer-shard-1), each after Playwright and after it wrote the
 * row count it printed. Each caller fails its target when Playwright failed, whatever this check
 * finds.
 *
 * It reads the files the target owes, under the names ci-ok's browser row reader gives them
 * (`owedFiles`, e2e/tools/dispatch-browser-target-rows.ts), in the target's report directory:
 * `$RUNNER_TEMP/leg-report` where RUNNER_TEMP is set (the shard wrapper always sets its own, and the
 * nightly passes it to the alone wrapper), else `$TEST_UNDECLARED_OUTPUTS_DIR`, where the alone
 * wrapper writes them on a leg of ci.yaml. It fails, naming the target, when the blob report is
 * missing, when a shard target's two row lists (e2e/shard-reporter.ts) are missing, or when the row
 * count it printed (the list reporter's `Running N tests` line) is no whole number. It then counts
 * the rows the blob report itself holds: the distinct test ids of the `onTestEnd` events in its
 * `report.jsonl`, so a skipped row counts, and a retried row counts once, as the printed count
 * counts them. The ran list and the printed count both come from Playwright's `onBegin` suite, so
 * only the blob report shows a report that lost rows. It prints both counts on one line, and fails
 * when they differ.
 *
 * It exits 0 when the counts agree, 1 on a fault and 2 on a usage error.
 */
import { spawnSync } from "node:child_process";
import { existsSync, readFileSync } from "node:fs";
import { basename, join } from "node:path";

const usage = "usage: bun e2e/tools/blob-rows.ts shard <lane>-shard-<n> | alone <project>";

class Fault extends Error {}

interface Owed {
  readonly blob: string;
  readonly count: string;
  readonly lists: readonly string[];
}

function owed(kind: "shard" | "alone", name: string): Owed {
  if (kind === "shard") {
    return {
      blob: `blob-report/report-${name}.zip`,
      count: `rows/${name}.txt`,
      lists: [`rows/${name}.selection.jsonl`, `rows/${name}.ran.jsonl`],
    };
  }
  return {
    blob: `blob-report/report-alone-${name}.zip`,
    count: `rows/alone-${name}.txt`,
    lists: [],
  };
}

function reportDirectory(): string {
  const runnerTemp = process.env.RUNNER_TEMP;
  if (runnerTemp) return join(runnerTemp, "leg-report");
  const outputs = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
  if (!outputs) {
    throw new Fault(
      "finds no report directory: neither RUNNER_TEMP nor TEST_UNDECLARED_OUTPUTS_DIR is set"
    );
  }
  return outputs;
}

/** The distinct test ids of the `onTestEnd` events in the blob report's report.jsonl. */
function blobRows(blob: string): number {
  const unzip = spawnSync("unzip", ["-p", blob, "report.jsonl"], {
    maxBuffer: 1 << 30,
    encoding: "utf8",
  });
  if (unzip.error !== undefined || unzip.status !== 0) {
    const why = unzip.error?.message ?? `exited ${unzip.status}: ${unzip.stderr.trim()}`;
    throw new Fault(`could not read report.jsonl from its blob report ${blob}: unzip -p ${why}`);
  }
  const rows = new Set<string>();
  unzip.stdout.split("\n").forEach((line, index) => {
    if (line.trim() === "") return;
    let event: unknown;
    try {
      event = JSON.parse(line);
    } catch (error) {
      throw new Fault(`line ${index + 1} of report.jsonl in ${blob} is not JSON: ${String(error)}`);
    }
    if (
      typeof event !== "object" ||
      event === null ||
      !("method" in event) ||
      event.method !== "onTestEnd"
    )
      return;
    const params = "params" in event ? event.params : undefined;
    const test =
      typeof params === "object" && params !== null && "test" in params ? params.test : undefined;
    const testId =
      typeof test === "object" && test !== null && "testId" in test ? test.testId : undefined;
    if (typeof testId !== "string" || testId === "") {
      throw new Fault(
        `line ${index + 1} of report.jsonl in ${blob} is an onTestEnd event with no test id`
      );
    }
    rows.add(testId);
  });
  return rows.size;
}

function check(kind: "shard" | "alone", name: string, target: string): void {
  const directory = reportDirectory();
  const files = owed(kind, name);
  const blob = join(directory, files.blob);
  const count = join(directory, files.count);
  if (!existsSync(blob))
    throw new Fault(`wrote no blob report in this attempt: ${blob} is missing`);
  const missing = files.lists
    .map((list) => join(directory, list))
    .filter((list) => !existsSync(list));
  if (missing.length > 0) {
    throw new Fault(
      `wrote no row lists: ${missing.join(", ")} ${missing.length === 1 ? "is" : "are"} missing`
    );
  }
  const printed = existsSync(count) ? readFileSync(count, "utf8").trim() : "";
  if (!/^[0-9]+$/.test(printed)) {
    const shown = printed === "" ? "no row count" : `the row count '${printed}'`;
    throw new Fault(`printed ${shown} in ${count}, not a whole number of rows`);
  }
  const held = blobRows(blob);
  console.log(
    `blob-rows: ${target}: printed ${Number(printed)} rows, and its blob report ${basename(blob)} holds ${held}`
  );
  if (Number(printed) !== held) {
    throw new Fault(
      `printed ${Number(printed)} rows, and its blob report ${blob} holds ${held}: the two counts differ`
    );
  }
}

if (import.meta.main) {
  const [kind, name, ...rest] = process.argv.slice(2);
  if ((kind !== "shard" && kind !== "alone") || !name || rest.length > 0) {
    console.error(`::error::${usage}; given: ${process.argv.slice(2).join(" ")}`);
    process.exit(2);
  }
  const target = process.env.TEST_TARGET ? `${process.env.TEST_TARGET} (${name})` : name;
  try {
    check(kind, name, target);
  } catch (error) {
    if (!(error instanceof Fault)) throw error;
    console.error(`::error::blob-rows: ${target} ${error.message}`);
    process.exit(1);
  }
}
