import type { IssueSteps, PlannedStep, StepRecord } from "@legion/contracts";
import { answeredText, setModelText } from "@legion/contracts";
import { jsonEscape } from "../runner-log";
import type { CommandContext, DispatchToolResult } from "./context";
import { oneLineJson } from "./one-line-json";

/** A field the record holds empty or null, or does not hold at all, prints `-`, so every line
 *  keeps its columns. */
export function orDash(value: string | null | undefined): string {
  return value === null || value === undefined || value === "" ? "-" : value;
}

/** The characters that show nothing: each combining mark (`\p{Mn}`, such as the variation selector
 *  U+FE0F or U+034F), each default-ignorable character (the zero-width joiner U+200D, and the
 *  Hangul fillers U+115F, U+1160, U+3164 and U+FFA0, which are letters, among them), and the blank
 *  Braille pattern U+2800. Each makes `k-ci` followed by it read as `k-ci`. `oneLineJson` may write
 *  each of them as it stands: JSON escapes none of them, and `printableJson` escapes only those
 *  that are format characters, such as U+200D, since a mark is a letter's own in the prose other
 *  commands print through it. In a check id it is no prose, so a quoted id writes each of them as
 *  its `\u` escape (`quotedCheck`). */
const BLANK = /[\p{Mn}\p{Default_Ignorable_Code_Point}\u2800]/gu;

/** A check id as one JSON string: `oneLineJson`, with each character that shows nothing (`BLANK`)
 *  written as its own `\u` escape (`jsonEscape`), so the id a reader sees is the id Dispatch holds,
 *  character for character. It reads back as the same string. */
function quotedCheck(check: string): string {
  return oneLineJson(check).replace(BLANK, jsonEscape);
}

/** What a run's line ends with after the models that answered it: ` at <start>..<end>`, the
 *  commits its task's head was at when the run started and when it ended, where the record holds
 *  either, each cut to its first ten characters, or `-` for one the record does not hold yet; then,
 *  for a fix, ` fix of <check>`, the CI check it fixes, which is the rest of the line. A check id
 *  is a Dispatch block id, which holds whatever the writer of the check wrote, so it prints as it
 *  stands only where it holds no whitespace and quoting it (`quotedCheck`) escapes nothing, and
 *  quoted otherwise. A line break in an id would otherwise print a line of a run nobody ran, a
 *  space would hide where the id begins, a format character such as a bidi override would show
 *  the line in another order, a character that shows nothing (`BLANK`) would make an id read as
 *  another, and a `##[` would start a workflow command in a runner's log. A record that holds
 *  neither field, as an older Dispatch answers one, ends at its answers. */
function commitsAndFix(record: StepRecord): string[] {
  const words: string[] = [];
  if (record.start_commit || record.end_commit) {
    const start = record.start_commit?.slice(0, 10) || "-";
    words.push("at", `${start}..${record.end_commit?.slice(0, 10) || "-"}`);
  }
  const check = record.fix_check;
  if (check) {
    const quoted = quotedCheck(check);
    words.push("fix of", /\s/u.test(check) || quoted !== `"${check}"` ? quoted : check);
  }
  return words;
}

/** What a run's line says of the role profile the launch of its agent ran, after the models that
 *  answered it: `profile <profile>` where the record names one (Legion's `legacy` or `rebuilt`),
 *  and nothing where it names none, as a record of a Legion daemon before the profile, a run that
 *  has not ended and a record an older Dispatch answers do: such a run names no profile, and the
 *  line guesses none. Dispatch holds the profile to the form of an agent's text, so it is one word
 *  and keeps the line's columns. */
function profileWords(record: StepRecord): string[] {
  const profile = record.profile ?? "";
  return profile === "" ? [] : ["profile", profile];
}

/** What a run's line says of the pull request the run worked on, after its profile:
 *  `pr <owner/name>#<number>` where the record names one, and nothing where it names none, as a
 *  record of a Legion daemon before the field and a record an older Dispatch answers do. Dispatch
 *  holds the repository to the owner/name form GitHub allows, which holds no space, so it keeps the
 *  line's columns. */
function pullRequestWords(record: StepRecord): string[] {
  const repo = record.repo ?? "";
  const number = record.pull_request ?? null;
  return repo === "" || number === null ? [] : ["pr", `${repo}#${number}`];
}

/** One run of a step: where it stands in its task, who ran it on which model, and how it ended.
 *  A run that has not ended holds no end and no result, and prints `running` for both. The model
 *  is the one that answered last. Then `set` names the model the run's role was set to, and
 *  `answered` the models that answered its agent (`setModelText`, `answeredText`); then the role
 *  profile its agent's launch ran (`profileWords`), the pull request it worked on
 *  (`pullRequestWords`), and last its commits and the check a fix fixes (`commitsAndFix`). */
function stepLine(record: StepRecord): string {
  return [
    orDash(record.task),
    record.step,
    record.kind,
    orDash(record.role),
    orDash(record.type),
    "attempt",
    record.attempt,
    orDash(record.agent),
    orDash(record.model),
    orDash(record.started_at),
    ...(record.ended_at === null
      ? ["running", "running"]
      : [record.ended_at, orDash(record.result)]),
    "set",
    orDash(setModelText(record)),
    "answered",
    answeredText(record),
    ...profileWords(record),
    ...pullRequestWords(record),
    ...commitsAndFix(record),
  ].join(" ");
}

/** A task of the plan: the tasks it needs, as a list in brackets joined by commas, `[]` for none,
 *  and `-` where its plan node recorded none, as `orDash` prints a field a record does not hold;
 *  then each step the plan gives it, at the state Dispatch answers for it from the runs of the
 *  plan's own run of the issue. A task id is lowercase letters, digits and hyphens, so neither `[]`
 *  nor `-` is one, and the list holds no space, so it stays one field of the line. */
function taskLine(
  task: string,
  needs: readonly string[] | null,
  planned: readonly PlannedStep[]
): string {
  const states = planned.map((step) => `${step.step} ${step.name} ${step.state}`);
  const needed = needs === null ? "-" : `[${needs.join(",")}]`;
  return `task ${task} needs ${needed}: ${states.join(", ")}`;
}

/** The experiment a draw put the issue in and the variant it drew there, as the records of its
 *  newest run, its highest generation, name them: `Experiment <experiment>: variant <variant>.`,
 *  or nothing where none of those records names one. A Dispatch older than the two fields answers
 *  a record without them, which names none either. */
function variantLines(records: readonly StepRecord[]): string[] {
  const newest = Math.max(...records.map((record) => record.generation));
  const named = records.find(
    (record) => record.generation === newest && record.experiment != null && record.variant != null
  );
  return named === undefined ? [] : [`Experiment ${named.experiment}: variant ${named.variant}.`];
}

/** `dispatch steps`: each task of an issue as Dispatch lists them, the tasks of its plan first,
 *  and each run of each step, task by task, with the variant of the issue above them where its
 *  records name one. A task of the plan prints the line of its needs and its planned steps
 *  (taskLine) before its runs; any other task prints its runs alone. */
export async function stepsCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { client, issue } = context;
  const read = await client.listSteps(issue());
  // The generated shape lets either list be null; Dispatch writes `[]`, and null reads the same.
  // A Dispatch older than the plan's tasks sends no `needs` or `planned`: no task line prints.
  const tasks = (read.tasks ?? []).map((task) => ({ ...task, steps: task.steps ?? [] }));
  const records: StepRecord[] = [];
  const lines: string[] = [];
  let taskCount = 0;
  function visit(task: NonNullable<IssueSteps["tasks"]>[number], indent: string) {
    taskCount++;
    const planned = task.planned ?? [];
    const child = task.issue ?? task.view;
    if (child != null) lines.push(`${indent}Task ${task.task}: ${child}`);
    if (planned.length > 0) lines.push(indent + taskLine(task.task, task.needs ?? null, planned));
    for (const record of task.steps ?? []) {
      records.push(record);
      lines.push(indent + stepLine(record));
    }
    for (const part of task.children ?? []) visit(part, `${indent}  `);
  }
  for (const task of tasks) visit(task, "");
  return {
    text: [
      `${read.issue}: ${records.length} steps in ${taskCount} tasks`,
      ...variantLines(records),
      ...lines,
    ].join("\n"),
    details: { issue: read.issue, tasks },
  };
}
