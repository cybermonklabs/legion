import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { WithWriteRecipients } from "@legion/contracts";
import type { CheckInReportFields, CheckInReportFormView } from "@legion/contracts/dispatch-api-v2";
import { type CheckInReportSent, DispatchServiceError } from "../dispatch-http";
import { type CommandContext, type DispatchToolResult, optionalString } from "./context";
import { withWriteRecipients } from "./results";

const WORD_LIMIT = 150;

const LABEL =
  /^(overall|finished|doing|from you|tasks|blocked(?:\s+[^:]{0,80})?|task\s+[^:]{1,80})\s*:(.*)$/i;

const BULLET = /^(?:[-*+•]|\d+[.)])\s+/;

const BREAK = /[\s\u0085]*[\r\n\v\f\u0085\u2028\u2029][\s\u0085]*/g;

const DUE = /^#\s*Due at:\s*(\S+)\s*$/;

const FOR_ISSUE = /^#\s*Check-in for\s+([^\s:]+)\s*(?::.*)?$/i;

const TASK_LINK = /^dispatch:\/\/[^/]+\/tasks\/default\/([^/?#]+)$/;

const NAMED = [
  /^\[([^\]]+)\]\(([^)\s]+)\)\s*:\s*(.*)$/,
  /^\*\*([^*]+?)\s*:?\s*\*\*\s*:?\s*(.*)$/,
  /^([^:[\]*]{1,80}?)\s*:\s+(.*)$/,
];

export interface ParsedReportForm {
  readonly report: CheckInReportFields;
  readonly stray: readonly string[];
  readonly dueAt?: string;
  readonly issue?: string;
}

interface Part {
  readonly text: string;
  readonly bullet: boolean;
}

function stripChars(text: string, chars: string, { start = true, end = true } = {}): string {
  let from = 0;
  let to = text.length;
  while (start && from < to && chars.includes(text[from] ?? "")) from++;
  while (end && to > from && chars.includes(text[to - 1] ?? "")) to--;
  return text.slice(from, to);
}

function oneLine(text: string): string {
  return text.replace(BREAK, " ");
}

function named(line: string): { name: string; rest: string } | undefined {
  for (const form of NAMED) {
    const match = form.exec(line);
    if (!match) continue;
    if (match.length === 4) {
      const [, name = "", link = "", rest = ""] = match;
      const task = TASK_LINK.exec(link)?.[1];
      if (task !== undefined) return { name: decodeURIComponent(task), rest: rest.trim() };
      return { name: name.trim(), rest: `${rest.trim()} ([${name.trim()}](${link}))`.trim() };
    }
    return { name: (match[1] ?? "").trim(), rest: (match[2] ?? "").trim() };
  }
  return undefined;
}

function items(parts: readonly Part[]): string[] {
  return parts.map(({ text }) => text.trim()).filter((text) => text !== "");
}

function joined(parts: readonly Part[]): string {
  let text = "";
  for (const { text: part, bullet } of parts) {
    if (part === "") continue;
    text = text === "" ? part : `${text}${bullet && !/[.;:!?]$/.test(text) ? ";" : ""} ${part}`;
  }
  return text.trim();
}

// parseReportForm reads the form that reportForm prints, and the text of the check-in prompt that
// agents write in a thread: "**Overall:**", "**Finished:**", "**Doing:**", "**Blocked:**",
// "**From you:**", then "**Tasks:**" with one "<task name>: <line>" item for each task. Each line
// of Finished, Doing and From you is an item of its own; the lines of any other part are one text.
export function parseReportForm(text: string): ParsedReportForm {
  const single: Record<"overall" | "finished" | "doing" | "from you", Part[]> = {
    overall: [],
    finished: [],
    doing: [],
    "from you": [],
  };
  const blocked: [string, Part[]][] = [];
  const tasks = new Map<string, Part[]>();
  const stray: string[] = [];
  let current: Part[] | undefined;
  let section: "single" | "blocked" | "tasks" | undefined;
  let taskList = false;
  const addTask = (name: string, rest: string) => {
    current = tasks.get(name) ?? [];
    tasks.set(name, current);
    if (rest !== "") current.push({ text: rest, bullet: false });
  };
  const addBlocked = (what: string, cause: string) => {
    const entry: [string, Part[]] = [what, []];
    blocked.push(entry);
    current = entry[1];
    if (cause !== "") current.push({ text: cause, bullet: false });
  };
  let dueAt: string | undefined;
  let issue: string | undefined;
  for (const raw of text.split(/\r\n?|\n/)) {
    const line = raw.trim();
    if (line === "" || line.startsWith("#")) {
      const due = dueAt === undefined ? DUE.exec(line) : null;
      if (due) dueAt = due[1];
      const named = issue === undefined ? FOR_ISSUE.exec(line) : null;
      if (named) issue = named[1]?.toUpperCase();
      continue;
    }
    const bullet = BULLET.test(line);
    const item = line.replace(BULLET, "");
    const match = LABEL.exec(line.replace(/^[>*_\-\s]+/, ""));
    const label = match && stripChars(match[1]?.trim() ?? "", "*_", { start: false }).trim();
    const low = label?.replace(/\s+/g, " ").toLowerCase();
    if (
      match &&
      label &&
      low &&
      (low !== "task" || label.length > 4) &&
      !(section === "tasks" && bullet && low.startsWith("task "))
    ) {
      const body = stripChars((match[2] ?? "").trim(), "*_", { end: false }).trim();
      const name = label.replace(/\s+/g, " ");
      taskList = low === "tasks";
      if (low === "tasks") {
        section = "tasks";
        current = undefined;
        const first = body === "" ? undefined : named(body);
        if (first) addTask(first.name, first.rest);
        else if (body !== "") stray.push(body);
      } else if (low.startsWith("task ")) {
        section = "tasks";
        addTask(
          stripChars(name.slice(5).trim().split(/\s+/)[0] ?? "", "`*_\"'()").toLowerCase(),
          body
        );
      } else if (low.startsWith("blocked")) {
        section = "blocked";
        addBlocked(stripChars(name.slice(7).trim(), "`*_"), body);
      } else {
        section = "single";
        current = single[low as keyof typeof single];
        if (body !== "") current.push({ text: body, bullet: false });
      }
      continue;
    }
    const task = section === "tasks" && (taskList || bullet) ? named(item) : undefined;
    if (task) {
      addTask(task.name, task.rest);
    } else if (section === "blocked" && bullet) {
      const last = blocked.at(-1);
      if (last && last[0] === "" && last[1].length === 0) blocked.pop();
      const thing = /^(?:\[|\*\*)/.test(item) ? named(item) : undefined;
      addBlocked(thing?.name ?? "", thing?.rest ?? item);
    } else if (current !== undefined) {
      current.push({ text: item, bullet });
    } else {
      stray.push(line);
    }
  }
  return {
    report: {
      overall: joined(single.overall),
      finished: items(single.finished),
      doing: items(single.doing),
      blocked: blocked.map(([what, cause]) => ({ what, cause: joined(cause) })),
      from_you: items(single["from you"]),
      tasks: [...tasks].map(([task, line]) => ({ task, line: joined(line) })),
    },
    stray,
    ...(dueAt === undefined ? {} : { dueAt }),
    ...(issue === undefined ? {} : { issue }),
  };
}

function reminder(view: CheckInReportFormView, key: string, path: string): string {
  const p = view.person;
  const questions = view.questions ?? [];
  const steps = [
    `Fill in the form below after each colon. Then run: dispatch check-in --issue ${key} --form-file ${path}`,
    ...(questions.length === 0
      ? []
      : [
          `Start the overall line with an answer to each question below that ${p} asked and nobody answered, one sentence each.`,
        ]),
    "Overall: does the work meet the deadline? Say on time, late or stuck, by how much, and the main reason.",
    `Finished: each thing that ${p} can now use or see that is new since your last check-in, one line each; a review that passed is not such a thing. Doing: each thing being made now, and your own next step, one line each.`,
    "Blocked: only work that stands still until a person or a system outside your team acts. Say who, what you asked them and when. If you do not know the cause, say so, and say what you do to find it.",
    `From you: each decision or act you need from ${p} now, one line each, with your recommendation. If you need one later, write "nothing now", then what comes and when. Else "nothing". If ${p} can decide it today, ask today, also for a fallback.`,
    "Each task line: what works now, and what is left before the task is done. A state, not an order to somebody.",
    `Write for a person who has never seen the code. Not the name of a part, a test or a fix, but what ${p} can now do with it, or what goes wrong without it. No task ids, agent names, commit ids, file names or issue keys.`,
    'Before you run it, find the note behind each time, name, cause and "done". No note: take it out, or say "I expect" or "not known". A safety margin is not the limit.',
    `One or two short sentences a line; under ${WORD_LIMIT} words above the task lines.`,
  ];
  return [
    `Check-in due for ${key} in the thread ${view.thread_url}. ${p} reads it on a phone. ${p} knows the goal and this thread, and has not seen your notes, your agents or your task names.`,
    ...steps.map((step, index) => `${index + 1}. ${step}`),
    ...(questions.length === 0
      ? []
      : [
          "",
          `Questions that ${p} asked in the thread and nobody answered:`,
          ...questions.map(({ url, text }) => `- ${url}: ${oneLine(text)}`),
        ]),
  ].join("\n");
}

function stateFrom(run: NonNullable<CheckInReportFormView["tasks"]>[number]["state_from"]): string {
  if (!run) return "";
  const by = run.session_id === "" ? "" : ` by session ${run.session_id}`;
  return ` Under way by its ${run.role} run ${run.attempt}, started ${run.started_at ?? "at a time not known"}${by}.`;
}

export function reportForm(view: CheckInReportFormView, key: string): string {
  const p = oneLine(view.person);
  const tasks = view.tasks ?? [];
  return `${[
    oneLine(`# Check-in for ${key}: ${view.title}`),
    oneLine(`# Due at: ${view.due_at}`),
    "# Write after each colon. Keep the two lines above as they are: dispatch check-in refuses a form without them. Dispatch ignores the other lines that start with #.",
    ...(view.questions ?? []).map(({ url, text }) =>
      oneLine(`# ${p} asked in the thread, and nobody answered: ${url}: ${text}`)
    ),
    "Overall: ",
    "# Finished, Doing and From you: one short line for each thing. Write the first after the colon, and each other one on a line of its own under it.",
    "Finished: ",
    "Doing: ",
    '# One line for each thing that cannot go on: "Blocked <task or thing>: <what it waits for, who must act>". If nothing: "Blocked: nothing".',
    "Blocked: ",
    oneLine(
      `# Each thing ${p} must decide or do now, with your recommendation; or "nothing now" and what comes; or "nothing".`
    ),
    "From you: ",
    ...(tasks.length === 0
      ? []
      : [
          "",
          "# One line for each task under way. Dispatch shows the task's name above your line.",
          ...tasks.flatMap(({ task, name, state_from }) => [
            oneLine(`# ${task}: "${name}".${stateFrom(state_from)}`),
            `Task ${oneLine(task)}: `,
          ]),
        ]),
  ].join("\n")}\n`;
}

function reported(view: CheckInReportFormView, key: string, id: string): DispatchToolResult {
  return {
    text: [
      `Dispatch has the report of the check-in of ${key} for the due time ${view.due_at}: dispatch://${key}/comment/${id}.`,
      `A check-in takes one report for each due time. To correct it, edit that comment: dispatch edit-comment --comment ${id} --body-file <path>.`,
    ].join("\n"),
    details: { issue: key, check_in_id: view.check_in_id, due_at: view.due_at, report_id: id },
  };
}

function formFile(context: CommandContext, key: string, form: string): string {
  const directory = mkdtempSync(
    join(context.input.env?.["TMPDIR"] || tmpdir(), "dispatch-check-in-")
  );
  const path = join(directory, `${key}.txt`);
  writeFileSync(path, form);
  return path;
}

function strayAdvice(stray: readonly string[]): string[] {
  return stray.length === 0
    ? []
    : [
        `These lines stand before any label, and nobody sees them: ${stray.slice(0, 3).join(" | ")}`,
      ];
}

function nothingWritten(report: CheckInReportFields): boolean {
  return (
    report.overall.trim() === "" &&
    report.finished.length === 0 &&
    report.doing.length === 0 &&
    report.from_you.length === 0 &&
    report.blocked.every(({ what, cause }) => what.trim() === "" && cause.trim() === "") &&
    report.tasks.every(({ line }) => line.trim() === "")
  );
}

function takeTheNewForm(
  view: CheckInReportFormView,
  key: string,
  why: string,
  details: Record<string, unknown> = {}
): DispatchToolResult {
  return {
    text: [
      `${why} Dispatch posted nothing.`,
      `Run: dispatch check-in --issue ${key} for the present form, and write the report in the file it saves.`,
    ].join("\n"),
    details: { issue: key, check_in_id: view.check_in_id, ...details },
    refused: true,
  };
}

function dueMoved(
  view: CheckInReportFormView,
  key: string,
  answers: string,
  now: string | undefined
): DispatchToolResult {
  const moved = now === undefined ? `is due at another time now.` : `is now due at ${now}.`;
  return takeTheNewForm(
    view,
    key,
    `The report answers the due time ${answers}, and the check-in of ${key} ${moved}`,
    { answers_due_at: answers, ...(now === undefined ? {} : { due_at: now }) }
  );
}

export async function checkInCommand(context: CommandContext): Promise<DispatchToolResult> {
  const { args, actor, client, issue } = context;
  const key = await client.resolveIssue(issue());
  const view = await client.checkInReportForm(key);
  if (!view.issue_open) {
    return {
      text: `${key} is closed. Its check-in takes no report.`,
      details: { issue: key, check_in_id: view.check_in_id },
      refused: true,
    };
  }
  const filled = optionalString(args, "form");
  if (filled === undefined) {
    if (view.report_id !== null) return reported(view, key, view.report_id);
    const form = reportForm(view, key);
    const path = formFile(context, key, form);
    return {
      text: `${reminder(view, key, path)}\n\nThe form, also saved at ${path}:\n\n${form}`,
      details: {
        issue: key,
        check_in_id: view.check_in_id,
        due_at: view.due_at,
        form_path: path,
        tasks: view.tasks ?? [],
      },
    };
  }
  const { report, stray, dueAt, issue: formIssue } = parseReportForm(filled);
  if (dueAt === undefined) {
    return takeTheNewForm(
      view,
      key,
      "The form file names no due time, and a report answers the one reminder its form was made for."
    );
  }
  if (formIssue === undefined) {
    return takeTheNewForm(
      view,
      key,
      "The form file names no issue (its # Check-in for line), and a report answers the one reminder its form was made for."
    );
  }
  if (formIssue !== key.toUpperCase()) {
    return {
      text: [
        `The form is for the check-in of ${formIssue}, and --issue names ${key}. Dispatch posted nothing.`,
        `Send it with --issue ${formIssue}, or run: dispatch check-in --issue ${key} for the form of ${key}.`,
      ].join("\n"),
      details: { issue: key, form_issue: formIssue, check_in_id: view.check_in_id },
      refused: true,
    };
  }
  if (dueAt !== view.due_at) return dueMoved(view, key, dueAt, view.due_at);
  if (view.report_id !== null) return reported(view, key, view.report_id);
  if (nothingWritten(report)) {
    return {
      text: [
        `The form for ${key} has nothing after its colons, so Dispatch posted nothing.`,
        "Fill it in and run the same command again.",
        ...strayAdvice(stray),
      ].join("\n"),
      details: { issue: key, check_in_id: view.check_in_id, due_at: view.due_at, report, stray },
      refused: true,
    };
  }
  let sent: WithWriteRecipients<CheckInReportSent>;
  try {
    sent = await client.sendCheckInReport(key, {
      actor,
      check_in_id: view.check_in_id,
      due_at: dueAt,
      fields: report,
    });
  } catch (error) {
    if (
      error instanceof DispatchServiceError &&
      error.fromDispatch &&
      error.code === "CHECK_IN_DUE_MOVED"
    ) {
      return dueMoved(view, key, dueAt, error.dueAt);
    }
    if (
      error instanceof DispatchServiceError &&
      error.fromDispatch &&
      error.code === "INVALID_INPUT"
    ) {
      return {
        text: [
          `${error.code}: Dispatch posted nothing. ${error.message}`,
          "Fix the form and run the same command again.",
          ...strayAdvice(stray),
        ].join("\n"),
        details: { issue: key, code: error.code, report, stray },
        refused: true,
      };
    }
    throw error;
  }
  const advice = [...sent.advice, ...strayAdvice(stray)];
  const comment = `dispatch://${sent.issue_key}/comment/${sent.comment_id}`;
  return withWriteRecipients(
    {
      text: [
        `Sent the report for the due time ${view.due_at} in ${comment}. ${view.person} sees this in the check-in's thread:`,
        "",
        sent.body,
        ...(advice.length === 0
          ? []
          : [
              "",
              `Advice (${view.person} does not see this). To correct the report, edit its comment: dispatch edit-comment --comment ${sent.comment_id} --body-file <path>.`,
              ...advice.map((line) => `- ${line}`),
            ]),
      ].join("\n"),
      details: {
        issue: sent.issue_key,
        comment_id: sent.comment_id,
        check_in_id: view.check_in_id,
        due_at: view.due_at,
        advice,
        report,
      },
    },
    sent
  );
}
