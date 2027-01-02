import type { CommentWithTrees } from "@legion/contracts";

/**
 * The fields of an agent's check-in report as Dispatch records them on its comment
 * (`check_in_report.fields`): the overall line, what the reader must do, what is blocked and what
 * it waits for, what the agent is doing and what it finished, and one line for each task.
 */
export type CheckInReportFields = NonNullable<
  NonNullable<CommentWithTrees["check_in_report"]>["fields"]
>;

/**
 * A part of the check-in form. The report command reads the same parts from the text of the
 * check-in prompt that an agent writes in a thread, in this order: "Overall", "Finished", "Doing",
 * "Blocked", "From you", then "Tasks" with a "<task name>: <line>" item for each task.
 */
type Heading = "blocked" | "doing" | "finished" | "from you" | "overall" | "tasks";

const HEADINGS: readonly Heading[] = [
  "overall",
  "finished",
  "doing",
  "blocked",
  "from you",
  "tasks",
];

const LIST_ITEM = /^\s*(?:[-*+•]|\d+[.)])\s+(.*)$/u;
const ATX_HEADING = /^\s{0,3}#{1,6}(?:\s+(.*?))?(?:\s+#+)?\s*$/u;
const EMPHASIS = /^\s*(\*\*|__|\*|_)(.+?)\1(?![*_])\s*(.*)$/u;
const PLAIN_LABEL = /^\s*([^:]{1,80}?)\s*:\s*(.*)$/u;
/** A line that Markdown keeps in the list item above it even after a blank line. */
const INDENTED = /^(?: {2,}|\t)/u;
/** A thing's name and what follows it, as the report command splits a blocked or task item: a
 *  link, a name in bold, or plain words before a colon. */
const LINKED_NAME = /^\[([^\]]+)\]\([^)\s]+\)\s*:\s*(.*)$/u;
const BOLD_NAME = /^\*\*([^*]+?)\s*:?\s*\*\*\s*:?\s*(.*)$/u;
const PLAIN_NAME = /^([^:[\]*]{1,80}?)\s*:\s+(.*)$/u;

/** A line that heads a part, or looks like it does. */
interface Label {
  readonly label: string;
  /** Whether Markdown marks it as a heading (`#`) or a label (bold or italic): an unknown label so
   *  marked is a heading the form does not have. A plain "Word:" is a heading only where the form
   *  has the word, so a sentence such as "Note: the build is slow" stays text. */
  readonly marked: "emphasis" | "heading" | undefined;
  readonly rest: string;
}

/** A known heading, with the name that "Blocked <thing>:" and "Task <id>:" carry. */
interface Known {
  readonly heading: Heading;
  readonly name: string | undefined;
}

/** One item of a part, as its lines are read. */
interface Entry {
  readonly listed: boolean;
  readonly name: string | undefined;
  text: string;
}

function emphasised(line: string): { label: string; rest: string } | undefined {
  const match = EMPHASIS.exec(line);
  if (match === null) return undefined;
  const inner = (match[2] ?? "").trim();
  const after = (match[3] ?? "").trim();
  if (inner.endsWith(":")) return { label: inner.slice(0, -1), rest: after };
  if (after.startsWith(":")) return { label: inner, rest: after.slice(1).trim() };
  return undefined;
}

function colonSplit(text: string): { label: string; rest: string } {
  const at = text.indexOf(":");
  return at === -1
    ? { label: text, rest: "" }
    : { label: text.slice(0, at), rest: text.slice(at + 1).trim() };
}

function labelOf(line: string): Label | undefined {
  const heading = ATX_HEADING.exec(line);
  if (heading !== null) {
    const inner = (heading[1] ?? "").trim();
    return { ...(emphasised(inner) ?? colonSplit(inner)), marked: "heading" };
  }
  const bold = emphasised(line);
  if (bold !== undefined) return { ...bold, marked: "emphasis" };
  const plain = PLAIN_LABEL.exec(line);
  return plain === null
    ? undefined
    : { label: plain[1] ?? "", marked: undefined, rest: (plain[2] ?? "").trim() };
}

/** The marks around a thing's name or a task's id that are not part of it: code, bold, quotes. */
const AROUND_NAME = /^[`*_"'()]+|[`*_"'()]+$/gu;

function knownHeading(label: string): Known | undefined {
  const words = label.replace(/\s+/gu, " ").trim();
  const low = words.toLowerCase();
  const heading = HEADINGS.find((known) => known === low);
  if (heading !== undefined) return { heading, name: undefined };
  const blocked = /^blocked (.+)$/iu.exec(words);
  if (blocked !== null)
    return { heading: "blocked", name: (blocked[1] ?? "").replace(AROUND_NAME, "") };
  // A task's id is one word; the command writes it in lower case.
  const task = /^task (\S+)/iu.exec(words);
  if (task !== null) {
    return { heading: "tasks", name: (task[1] ?? "").replace(AROUND_NAME, "").toLowerCase() };
  }
  return undefined;
}

function named(text: string): { name: string; rest: string } | undefined {
  const match = LINKED_NAME.exec(text) ?? BOLD_NAME.exec(text) ?? PLAIN_NAME.exec(text);
  return match === null
    ? undefined
    : { name: (match[1] ?? "").trim(), rest: (match[2] ?? "").trim() };
}

/** The entries that say something: words of their own, or a name from their heading line. An
 *  empty list item ("- ") says nothing. */
function said(entries: readonly Entry[]): Entry[] {
  return entries.filter((entry) => entry.text !== "" || entry.name !== undefined);
}

function blockedItem(entry: Entry): { cause: string; what: string } {
  if (entry.name !== undefined) return { cause: entry.text, what: entry.name };
  // As the report command does, only a link or a bold name names the thing; plain words before a
  // colon are part of the cause.
  const thing = /^(?:\[|\*\*)/u.test(entry.text) ? named(entry.text) : undefined;
  return thing === undefined
    ? { cause: entry.text, what: "" }
    : { cause: thing.rest, what: thing.name };
}

function taskItem(entry: Entry): { line: string; task: string } {
  if (entry.name !== undefined) return { line: entry.text, task: entry.name };
  const task = named(entry.text);
  return task === undefined ? { line: entry.text, task: "" } : { line: task.rest, task: task.name };
}

/**
 * The report fields that a comment's text holds where an agent wrote the check-in form with
 * `dispatch comment` and not with the report command, so that Dispatch recorded no fields.
 *
 * The text is in the form's shape when its headings are the form's headings, each in the form's
 * order; a heading may be absent. "Overall:", "**Overall:**", "**Overall**:" and "## Overall" are
 * each a heading, in any case, and the words after the colon are the part's first item. Each list
 * item is one item, and a line under it joins it; each other line of Finished, Doing and From you
 * is an item of its own, and the lines of Overall are one text. Lines above the first heading are
 * the overall line, as in the comment that Dispatch writes from a report's fields. No line is left
 * out, so the reader sees every word that the agent wrote.
 *
 * Anything else stays a plain comment, with no fields: a heading out of order, a heading the form
 * does not have, or no heading but Overall. A free answer that begins with "Overall:" is thus no
 * report, and it cannot hide an older report's rows.
 */
export function reportInText(body: string): CheckInReportFields | undefined {
  const parts: Record<Heading, Entry[]> = {
    blocked: [],
    doing: [],
    finished: [],
    "from you": [],
    overall: [],
    tasks: [],
  };
  let part: Heading = "overall";
  let headed = false;
  let gap = false;
  for (const line of body.split(/\r\n?|\n/u)) {
    if (line.trim() === "") {
      gap = true;
      continue;
    }
    const entries = parts[part];
    const listed = LIST_ITEM.exec(line);
    if (listed !== null) {
      entries.push({ listed: true, name: undefined, text: (listed[1] ?? "").trim() });
      gap = false;
      continue;
    }
    const label = labelOf(line);
    const known = label === undefined ? undefined : knownHeading(label.label);
    if (label !== undefined && known !== undefined) {
      if (HEADINGS.indexOf(known.heading) < HEADINGS.indexOf(part)) return undefined;
      part = known.heading;
      headed ||= part !== "overall";
      if (label.rest !== "" || known.name !== undefined) {
        parts[part].push({ listed: false, name: known.name, text: label.rest });
      }
      gap = false;
      continue;
    }
    // A blocked thing or a task may be named in bold ("**Billing data:** its cause"), so there a
    // bold label is an item; anywhere else a marked label the form does not have is a heading.
    const namesItem = label?.marked === "emphasis" && (part === "blocked" || part === "tasks");
    if (label?.marked !== undefined && !namesItem) return undefined;
    const last = entries.at(-1);
    if (last?.listed === true && (!gap || INDENTED.test(line))) {
      last.text = `${last.text} ${line.trim()}`.trim();
    } else {
      entries.push({ listed: false, name: undefined, text: line.trim() });
    }
    gap = false;
  }
  if (!headed) return undefined;
  return {
    blocked: said(parts.blocked).map(blockedItem),
    doing: said(parts.doing).map((entry) => entry.text),
    finished: said(parts.finished).map((entry) => entry.text),
    from_you: said(parts["from you"]).map((entry) => entry.text),
    overall: said(parts.overall)
      .map((entry) => entry.text)
      .join(" "),
    tasks: said(parts.tasks).map(taskItem),
  };
}
