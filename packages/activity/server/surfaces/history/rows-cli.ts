/**
 * Writes one issue's chart rows to a file: `bun rows-cli.ts <KEY> <out.json> [--cache DIR]
 * [--saved] [--origin URL] [--milestones ISSUE:SLUG] [--dispatch CMD] [--gh CMD]
 * [--current-plan FILE] [--projects A,B] [--repositories owner/name,...]`. `--saved` takes every
 * pull request record in the cache as read and asks GitHub only for the rest; without `--cache`,
 * each run keeps its records in a new directory of its own under TMPDIR and removes it at its end.
 * `--save FILE` also writes every record read to FILE; `--from FILE` builds the rows from such a
 * file and reads nothing.
 * `--current-plan FILE` takes the plan's current tasks from that copy of its newest version, for a
 * saved file whose tasks do not say which are current. `--projects` and `--repositories` leave out
 * what a reader who sees only those projects or repositories may not see, as the route does;
 * without them, the rows hold every project and repository the logins read, and are for readers
 * who may see all of them. Agent rows open the session in Activity's timeline of the issue the
 * session wrote on most, relative to Activity's own address.
 */
import { mkdtempSync, rmSync } from "node:fs";
import { readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { issueRowsSchema } from "../../../shared/issue-rows";
import { dispatchCli, githubCli, githubRestCli } from "./collect";
import { noteSource } from "./notes";
import { planTasks } from "./plan";
import { readRecords, type SavedRecords, shownRows } from "./read";

const args = process.argv.slice(2);
const flag = (name: string) => {
  const at = args.indexOf(`--${name}`);
  if (at < 0) return undefined;
  const value = args[at + 1];
  args.splice(at, 2);
  return value;
};
const list = (value: string | undefined) =>
  value === undefined ? null : new Set(value.split(",").filter((item) => item !== ""));
const saved = args.includes("--saved");
if (saved) args.splice(args.indexOf("--saved"), 1);
const cache = flag("cache");
const origin = flag("origin");
const milestoneFile = flag("milestones");
const saveTo = flag("save");
const from = flag("from");
const currentPlan = flag("current-plan");
const projects = list(flag("projects")?.toUpperCase());
const repositories = list(flag("repositories")?.toLowerCase());
const dispatch = dispatchCli(flag("dispatch") ?? "dispatch");
const gh = flag("gh") ?? "gh";
const [root, out] = args;
if (!root || !out) {
  console.error(
    "usage: bun rows-cli.ts <KEY> <out.json> [--cache DIR] [--saved] [--origin URL] [--projects A,B] [--repositories owner/name,...]\n" +
      "Without --projects and --repositories, the file holds every project and repository the logins read."
  );
  process.exit(2);
}
const say = (words: string) => console.error(`${new Date().toISOString()} ${words}`);

const read = async (key: string) => {
  const own = cache
    ? null
    : mkdtempSync(join(process.env.TMPDIR ?? tmpdir(), "activity-issue-rows-"));
  try {
    return await readRecords(key, {
      dispatch,
      github: githubCli(gh),
      rest: githubRestCli(gh),
      cacheDir: cache ?? (own as string),
      origin,
      savedPulls: saved,
      milestones: noteSource(milestoneFile),
      onProgress: say,
    });
  } finally {
    if (own) rmSync(own, { recursive: true, force: true });
  }
};

const inputs: SavedRecords = from ? JSON.parse(await readFile(from, "utf8")) : await read(root);
if (saveTo) await writeFile(saveTo, JSON.stringify(inputs));
if (currentPlan) {
  const current = new Set(
    planTasks(await readFile(currentPlan, "utf8"), null).map((task) => task.key)
  );
  inputs.tasks = inputs.tasks.map((task) => ({ ...task, current: current.has(task.key) }));
  say(`${current.size} tasks in the current plan, ${currentPlan}`);
}
if (projects === null && repositories === null)
  say("No --projects or --repositories: the rows hold every project and repository read.");
const rows = shownRows(inputs, { projects, repositories });
await writeFile(out, `${JSON.stringify(issueRowsSchema.parse(rows), null, 1)}\n`);
const count = (kind: string) => rows.rows.filter((row) => row.kind === kind).length;
const { attribution } = rows;
say(
  `Wrote ${out}: ${count("agent")} agent, ${count("ci")} ci, ${count("document")} document, ${count("deploy")} deploy rows; ${attribution.unattributed_sessions} of ${attribution.agent_sessions} sessions and ${attribution.unattributed_record_spans} of ${attribution.record_spans} record spans with no parent`
);
