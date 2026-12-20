/** `bun packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts --expected <browser-expected.json>
 *  --records <dir>`: the browser row accounting of ci-ok, read from the graph's targets rather than
 *  from job names. Every browser target `targets` selected left exactly one record in the test
 *  legs' evidence, with the blob report and the row count it owes, and each lane's shard targets
 *  ran each row of their selection exactly once.
 *
 * What it reads.
 * - `<browser-expected.json>`, which ci.yaml's `targets` job writes from the tags the target
 *   comprehensions of packages/dispatch/BUILD.bazel give each browser target, no label parsed:
 *   `{"targets": [{"label", "lane", "shard"} | {"label", "project"}]}`, a shard target with its
 *   `e2e-lane:<lane>` and `e2e-shard:<n>`, an alone target with its `e2e-project:<project>`.
 * - `<dir>`, the test-browser legs' evidence (the `bazel-bep-test-browser-<leg>` artifacts,
 *   downloaded side by side): each artifact's `ordinary/test-results.jsonl`, the leg's run, one
 *   line a result, `{"id": {"label", ...}, "status", "execution"}`, and beside it
 *   `ordinary/testlogs/<package>/<target>/test.outputs/`, the target's undeclared outputs,
 *   unzipped. A label's results in one file are one record, however many attempts it ran. On a
 *   run that owes the daily pair, .github/scripts/ci-leg.sh's daily step reruns the leg's daily set
 *   from nothing and keeps that run's evidence beside it, in `fresh/`.
 *   The leg's verdict judges that run; it is a rerun within the same leg and no other leg's, so
 *   this reading does not read it.
 * - In a record's outputs, what its target owes (the suite scripts write it,
 *   .github/scripts/dispatch-browser-shard-suite.sh and dispatch-browser-alone-suite.sh): a shard
 *   target `blob-report/report-<lane>-shard-<n>.zip`, `rows/<lane>-shard-<n>.txt` (its row count),
 *   `rows/<lane>-shard-<n>.seconds` (the seconds its runner took, start to exit) and its two row lists,
 *   `rows/<lane>-shard-<n>.selection.jsonl` and `.ran.jsonl` (e2e/shard-reporter.ts); an alone
 *   target `blob-report/report-alone-<project>.zip` and `rows/alone-<project>.txt`.
 *
 * What fails it, each fault one sentence naming its target: an expected target with no record; a
 * target with more than one, which ran in more than one leg; a record of a target that was not
 * expected; an owed file that is missing, or a row count or seconds that are no whole number; then, over each
 * lane whose shard targets all left their lists, every fault `legRowFaults` (e2e/leg-rows.ts)
 * finds: a row of the selection that no leg ran or that two ran.
 *
 * It sends one error annotation per fault and exits 1; with no fault, one notice and exit 0.
 * Before either, one warning names each shard target whose run took more than GROUP_SECONDS:
 * its target passed, and its leg runs late. Guarded steps receive these through their command
 * sink; local runs print them on stderr. Each raw message also goes to $GITHUB_STEP_SUMMARY,
 * with CR and LF written as spaces. An argument it cannot read, an expected file that is no
 * such list, or a records directory or a results line it cannot read ends it with exit 2:
 * a reading that could not read its inputs has shown nothing.
 */
import { appendFileSync, existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { dirname, join } from "node:path";

import { type CiLogCommand, writeCiLogCommand } from "../../scripts/ci-log-command";
import { type LegRows, legRowFaults, shownRow } from "../leg-rows";

/** One browser target the run selected, with the identity its tags give it. */
export type ExpectedTarget =
  | { readonly label: string; readonly lane: string; readonly shard: number }
  | { readonly label: string; readonly project: string };

/** One target's record in a leg's evidence: the results file it is in and its outputs directory. */
export type TargetRecord = {
  readonly label: string;
  readonly source: string;
  readonly outputs: string;
};

/** An input the reading cannot read. */
class InputError extends Error {}

/** The seconds of Playwright run one spec group may take: browser-groups.bzl packs each group to
 *  about 360 s, so a leg of a group and its setup ends inside the 10 minutes a test-browser leg
 *  may take. */
export const GROUP_SECONDS = 600;

/** A label as both inputs may spell it, without the main repository's `@@` or `@`. */
function canonicalLabel(label: string): string {
  return label.replace(/^@@?(?=\/\/)/u, "");
}

/** `value`'s own field `key`, or undefined where `value` is no object or holds no such field. */
function field(value: unknown, key: string): unknown {
  if (typeof value !== "object" || value === null || !(key in value)) return undefined;
  return Object.getOwnPropertyDescriptor(value, key)?.value;
}

/** The targets of `text`, a browser-expected.json; `source` names it in a refusal. */
export function parseExpected(text: string, source = "browser-expected.json"): ExpectedTarget[] {
  let value: unknown;
  try {
    value = JSON.parse(text);
  } catch (error) {
    throw new InputError(
      `${source} is not JSON: ${error instanceof Error ? error.message : String(error)}`
    );
  }
  const targets = field(value, "targets");
  if (!Array.isArray(targets)) throw new InputError(`${source} holds no "targets" list`);
  const seen = new Set<string>();
  return targets.map((entry: unknown, index): ExpectedTarget => {
    const where = `${source}'s target ${index}`;
    if (typeof entry !== "object" || entry === null) {
      throw new InputError(`${where} is not an object`);
    }
    const label = field(entry, "label");
    const lane = field(entry, "lane");
    const shard = field(entry, "shard");
    const project = field(entry, "project");
    if (typeof label !== "string" || !canonicalLabel(label).startsWith("//")) {
      throw new InputError(`${where} has no label of the form //<package>:<target>`);
    }
    const canonical = canonicalLabel(label);
    if (seen.has(canonical)) throw new InputError(`${where} names ${canonical} a second time`);
    seen.add(canonical);
    if (project !== undefined) {
      if (lane !== undefined || shard !== undefined) {
        throw new InputError(`${where} (${canonical}) gives both a project and a lane`);
      }
      if (typeof project !== "string" || !/^[a-z][a-z0-9-]*$/u.test(project)) {
        throw new InputError(`${where} (${canonical}) gives a project that is no project name`);
      }
      return { label: canonical, project };
    }
    if (
      typeof lane !== "string" ||
      !/^[a-z][a-z0-9-]*$/u.test(lane) ||
      typeof shard !== "number" ||
      !Number.isInteger(shard) ||
      shard < 1
    ) {
      throw new InputError(
        `${where} (${canonical}) gives neither a lane with a whole shard number from 1 nor a project`
      );
    }
    return { label: canonical, lane, shard };
  });
}

/** `//<package>:<target>` as the package's path and the target's name. */
function labelParts(label: string): [string, string] {
  const body = canonicalLabel(label).replace(/^\/\//u, "");
  const colon = body.lastIndexOf(":");
  if (colon >= 0) return [body.slice(0, colon), body.slice(colon + 1)];
  return [body, body.slice(body.lastIndexOf("/") + 1)];
}

/** The records one results file holds: one a label, its attempts and runs being one record. */
function recordsOf(file: string): TargetRecord[] {
  const labels = new Set<string>();
  readFileSync(file, "utf8")
    .split("\n")
    .forEach((line, index) => {
      if (line.trim() === "") return;
      let label: unknown;
      try {
        label = field(field(JSON.parse(line), "id"), "label");
      } catch (error) {
        throw new InputError(
          `${file}:${index + 1} is not JSON: ${error instanceof Error ? error.message : String(error)}`
        );
      }
      if (typeof label !== "string" || label === "") {
        throw new InputError(`${file}:${index + 1} names no label (id.label)`);
      }
      labels.add(canonicalLabel(label));
    });
  return [...labels].sort().map((label) => {
    const [pkg, name] = labelParts(label);
    return {
      label,
      source: file,
      outputs: join(dirname(file), "testlogs", pkg, name, "test.outputs"),
    };
  });
}

/** The ordinary run's records of each leg artifact under `dir`, its
 *  `<artifact>/ordinary/test-results.jsonl`, in path order. An artifact without that file gives
 *  no record; an expected target with an ordinary record in no artifact is then named missing. */
export function readRecords(dir: string): TargetRecord[] {
  if (!existsSync(dir) || !statSync(dir).isDirectory()) {
    throw new InputError(`${dir} is not a directory of the legs' evidence`);
  }
  const legs = readdirSync(dir, { withFileTypes: true })
    .filter((entry) => entry.isDirectory())
    .map((entry) => entry.name)
    .sort((a, b) => (a < b ? -1 : a > b ? 1 : 0));
  const records: TargetRecord[] = [];
  for (const leg of legs) {
    const file = join(dir, leg, "ordinary", "test-results.jsonl");
    if (existsSync(file)) records.push(...recordsOf(file));
  }
  return records;
}

/** The files a target owes in its outputs, relative to them, and its leg's name where it is a
 *  shard target. */
function owedFiles(target: ExpectedTarget): {
  readonly blob: string;
  readonly count: string;
  readonly seconds?: string;
  readonly lists?: { readonly leg: string; readonly selection: string; readonly ran: string };
} {
  if ("project" in target) {
    return {
      blob: `blob-report/report-alone-${target.project}.zip`,
      count: `rows/alone-${target.project}.txt`,
    };
  }
  const leg = `${target.lane}-shard-${target.shard}`;
  return {
    blob: `blob-report/report-${leg}.zip`,
    count: `rows/${leg}.txt`,
    seconds: `rows/${leg}.seconds`,
    lists: { leg, selection: `rows/${leg}.selection.jsonl`, ran: `rows/${leg}.ran.jsonl` },
  };
}

/** A target as a fault names it: its label and the identity its tags gave it. */
function shown(target: ExpectedTarget): string {
  return "project" in target
    ? `${target.label} (project ${target.project})`
    : `${target.label} (lane ${target.lane}, shard ${target.shard})`;
}

/** Every fault of the records against the expected targets, each a sentence naming its target,
 *  the lanes whose rows were accounted, and a sentence for each shard target whose run took more
 *  than GROUP_SECONDS. No fault and no expected target is a pass: a run that selected no browser
 *  target owes no record. */
export function targetRowFaults(
  expected: readonly ExpectedTarget[],
  records: readonly TargetRecord[]
): { faults: string[]; lanes: string[]; slow: string[] } {
  const faults: string[] = [];
  const slow: string[] = [];
  const recordsOfLabel = new Map<string, TargetRecord[]>();
  for (const record of records) {
    recordsOfLabel.set(record.label, [...(recordsOfLabel.get(record.label) ?? []), record]);
  }
  const expectedLabels = new Set(expected.map((target) => target.label));
  for (const [label, theirs] of [...recordsOfLabel].sort(([a], [b]) => (a < b ? -1 : 1))) {
    if (!expectedLabels.has(label)) {
      faults.push(
        `${label} left a record (${theirs.map((record) => record.source).join(", ")}) but is no ` +
          "browser target this run selected, so the legs ran a target the selection did not hold"
      );
    }
  }
  // Each lane's shard targets, and the row lists of those that left all they owe.
  const lanes = new Map<string, { owed: number; legs: LegRows[] }>();
  for (const target of expected) {
    let tally: { owed: number; legs: LegRows[] } | undefined;
    if ("lane" in target) {
      tally = lanes.get(target.lane) ?? { owed: 0, legs: [] };
      tally.owed += 1;
      lanes.set(target.lane, tally);
    }
    const theirs = recordsOfLabel.get(target.label) ?? [];
    if (theirs.length === 0) {
      faults.push(`${shown(target)} left no record in any leg, so nothing shows that it ran`);
      continue;
    }
    if (theirs.length > 1) {
      faults.push(
        `${shown(target)} left ${theirs.length} records ` +
          `(${theirs.map((record) => record.source).join(", ")}), so it ran in more than one leg`
      );
      continue;
    }
    const [record] = theirs as [TargetRecord];
    const owed = owedFiles(target);
    const wanted = [owed.blob, owed.count];
    if (owed.seconds) wanted.push(owed.seconds);
    if (owed.lists) wanted.push(owed.lists.selection, owed.lists.ran);
    const absent = wanted.filter((file) => !existsSync(join(record.outputs, file)));
    if (absent.length > 0) {
      faults.push(
        `${shown(target)} owes ${absent.join(", ")} in ${record.outputs}, which ` +
          `${absent.length === 1 ? "is" : "are"} missing`
      );
      continue;
    }
    const count = readFileSync(join(record.outputs, owed.count), "utf8").trim();
    if (!/^[0-9]+$/u.test(count)) {
      faults.push(
        `${shown(target)} wrote the row count '${count}' in ${join(record.outputs, owed.count)}, ` +
          "not a whole number of rows"
      );
      continue;
    }
    if (owed.seconds) {
      const seconds = readFileSync(join(record.outputs, owed.seconds), "utf8").trim();
      if (!/^[0-9]+$/u.test(seconds)) {
        faults.push(
          `${shown(target)} wrote the seconds '${seconds}' in ${join(record.outputs, owed.seconds)}, ` +
            "not a whole number of seconds"
        );
        continue;
      }
      if (Number(seconds) > GROUP_SECONDS) {
        slow.push(
          `${shown(target)} took ${seconds} s, more than the ${GROUP_SECONDS} s a spec group ` +
            "may take: move specs from its list in packages/dispatch/browser-groups.bzl to a shorter group"
        );
      }
    }
    if (owed.lists && tally) {
      const rows = (file: string) =>
        readFileSync(join(record.outputs, file), "utf8")
          .split("\n")
          .filter((line) => line !== "");
      tally.legs.push({
        leg: owed.lists.leg,
        selection: rows(owed.lists.selection),
        ran: rows(owed.lists.ran),
      });
    }
  }
  // A lane whose legs did not all leave their lists is faulted above already, and its rows would
  // read as run on no leg, so the cross-check runs only over a lane's complete set.
  const accounted: string[] = [];
  for (const [lane, { owed, legs }] of [...lanes].sort(([a], [b]) => (a < b ? -1 : 1))) {
    if (legs.length !== owed) continue;
    accounted.push(lane);
    for (const fault of legRowFaults(legs, shownRow)) faults.push(`lane ${lane}: ${fault}`);
  }
  return { faults, lanes: accounted, slow };
}

const usage =
  "usage: bun packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts " +
  "--expected <browser-expected.json> --records <dir>\n" +
  "  --expected  the browser targets ci.yaml's targets job selected, with their identities\n" +
  "  --records   the test-browser legs' evidence: each leg artifact's ordinary/test-results.jsonl\n" +
  "              and ordinary/testlogs/";

/** The reading over `argv` (the arguments after the script): its raw annotations and exit status,
 *  0 with no fault, 1 with faults, 2 when an input cannot be read. */
export function readTargetRows(argv: readonly string[]): {
  status: 0 | 1 | 2;
  commands: CiLogCommand[];
  diagnostic?: string;
} {
  let expectedPath: string | undefined;
  let recordsDir: string | undefined;
  for (let index = 0; index < argv.length; index += 2) {
    const [flag, value] = [argv[index], argv[index + 1]];
    if (value === undefined) return { status: 2, commands: [], diagnostic: usage };
    if (flag === "--expected") expectedPath = value;
    else if (flag === "--records") recordsDir = value;
    else return { status: 2, commands: [], diagnostic: usage };
  }
  if (expectedPath === undefined || recordsDir === undefined) {
    return { status: 2, commands: [], diagnostic: usage };
  }
  let expected: ExpectedTarget[];
  let records: TargetRecord[];
  try {
    if (!existsSync(expectedPath)) throw new InputError(`${expectedPath} does not exist`);
    expected = parseExpected(readFileSync(expectedPath, "utf8"), expectedPath);
    records = readRecords(recordsDir);
  } catch (error) {
    if (!(error instanceof InputError)) throw error;
    return {
      status: 2,
      commands: [
        {
          name: "error",
          properties: { title: "dispatch-browser target rows" },
          message: error.message,
        },
      ],
    };
  }
  const { faults, lanes, slow } = targetRowFaults(expected, records);
  const warnings: CiLogCommand[] = slow.map((message) => ({
    name: "warning",
    properties: { title: "dispatch-browser group time" },
    message,
  }));
  if (faults.length > 0) {
    return {
      status: 1,
      commands: [
        ...warnings,
        ...faults.map(
          (message): CiLogCommand => ({
            name: "error",
            properties: { title: "dispatch-browser target rows" },
            message,
          })
        ),
      ],
    };
  }
  const accounted =
    lanes.length > 0
      ? `, and the shard targets of ${lanes.join(", ")} ran each row of their selection once`
      : "";
  return {
    status: 0,
    commands: [
      ...warnings,
      {
        name: "notice",
        properties: { title: "dispatch-browser target rows" },
        message:
          `the ${expected.length} browser targets each ` +
          `left one record with the blob report and row count it owes${accounted}`,
      },
    ],
  };
}

if (import.meta.main) {
  const { status, commands, diagnostic } = readTargetRows(process.argv.slice(2));
  const summary = process.env.GITHUB_STEP_SUMMARY;
  if (diagnostic !== undefined) console.error(diagnostic);
  for (const command of commands) {
    writeCiLogCommand(command);
    if (summary) {
      appendFileSync(summary, `${command.message.replace(/[\r\n]/g, " ")}\n\n`);
    }
  }
  process.exit(status);
}
