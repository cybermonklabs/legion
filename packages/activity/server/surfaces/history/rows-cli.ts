/**
 * Writes one issue's chart rows to a file: `bun rows-cli.ts <KEY> <out.json> [--cache DIR]
 * [--saved] [--origin URL] [--milestones ISSUE:SLUG] [--dispatch CMD] [--gh CMD]
 * [--current-plan FILE]`. `--saved` takes every pull request record in the cache as read and asks
 * GitHub only for the rest. `--save FILE` also writes every record read to FILE; `--from FILE`
 * builds the rows from such a file and reads nothing. `--current-plan FILE` takes the plan's
 * current tasks from that copy of its newest version, for a saved file whose tasks do not say
 * which are current. Agent rows open the session in Activity's timeline of the issue the session
 * wrote on most, relative to Activity's own address.
 */
import { readFile, writeFile } from "node:fs/promises";
import { issueRowsSchema } from "../../../shared/issue-rows";
import { dispatchCli, githubCli, githubRestCli } from "./collect";
import { noteSource } from "./notes";
import { planTasks } from "./plan";
import { readRecords, type SavedRecords } from "./read";
import { issueRows } from "./rows";

const args = process.argv.slice(2);
const flag = (name: string) => {
  const at = args.indexOf(`--${name}`);
  if (at < 0) return undefined;
  const value = args[at + 1];
  args.splice(at, 2);
  return value;
};
const saved = args.includes("--saved");
if (saved) args.splice(args.indexOf("--saved"), 1);
const cacheDir = flag("cache") ?? `${process.env.TMPDIR ?? "/tmp"}/activity-history-cache`;
const origin = flag("origin");
const milestoneFile = flag("milestones");
const saveTo = flag("save");
const from = flag("from");
const currentPlan = flag("current-plan");
const dispatch = dispatchCli(flag("dispatch") ?? "dispatch");
const gh = flag("gh") ?? "gh";
const [root, out] = args;
if (!root || !out) {
  console.error("usage: bun rows-cli.ts <KEY> <out.json> [--cache DIR] [--saved] [--origin URL]");
  process.exit(2);
}
const say = (words: string) => console.error(`${new Date().toISOString()} ${words}`);

/** Every record the rows are built from, as `--save` writes it and `--from` reads it. */
type Inputs = SavedRecords;

const read = (key: string) =>
  readRecords(key, {
    dispatch,
    github: githubCli(gh),
    rest: githubRestCli(gh),
    cacheDir,
    origin,
    savedPulls: saved,
    milestones: noteSource(milestoneFile),
    onProgress: say,
  });

const inputs: Inputs = from ? JSON.parse(await readFile(from, "utf8")) : await read(root);
if (saveTo) await writeFile(saveTo, JSON.stringify(inputs));
if (currentPlan) {
  const current = new Set(
    planTasks(await readFile(currentPlan, "utf8"), null).map((task) => task.key)
  );
  inputs.tasks = inputs.tasks.map((task) => ({ ...task, current: current.has(task.key) }));
  say(`${current.size} tasks in the current plan, ${currentPlan}`);
}
const rows = issueRows({
  ...inputs,
  issues: new Map(inputs.issues),
  pulls: new Map(inputs.pulls),
  sessionLink: ({ id, host, issue, from, to }) =>
    `/timeline?${new URLSearchParams({ root: inputs.root, from, to, issue, ...(host ? { host } : {}), session: id })}`,
});
await writeFile(out, `${JSON.stringify(issueRowsSchema.parse(rows), null, 1)}\n`);
const count = (kind: string) => rows.rows.filter((row) => row.kind === kind).length;
const { attribution } = rows;
say(
  `Wrote ${out}: ${count("agent")} agent, ${count("ci")} ci, ${count("document")} document, ${count("deploy")} deploy rows; ${attribution.unattributed_sessions} of ${attribution.agent_sessions} sessions and ${attribution.unattributed_record_spans} of ${attribution.record_spans} record spans with no parent`
);
