import type { Actor, CommentWithTrees } from "@legion/contracts";

import { linkMarkOf, type MarkdownEngine } from "../../refs/markdown-engine";
import { referenceRouteFromHref } from "../../refs/routes";
import { readTextReferences } from "../../refs/text-references";
import { type CheckInReportFields, reportInText } from "./comment-report";

export type { CheckInReportFields } from "./comment-report";

/**
 * What heads a check-in's pane: the agent's newest message, which leads with its time and its
 * sentence (`checkInSentence`), and the newest report's fields under it. A person's message changes
 * neither.
 */
export interface CheckInReport {
  readonly at: string;
  readonly author: Actor;
  readonly commentId: string;
  /** The newest report's fields; none where the agent answered only in free text. */
  readonly fields: CheckInReportFields | undefined;
  /** The sentence of the agent's newest message. */
  readonly headline: string;
  /** The comment of the report whose fields these are and when it was written; none without
   *  fields. It is the leading message, or an older one where a free answer came after it. */
  readonly report: { readonly at: string; readonly commentId: string } | undefined;
}

/** An agent's message as a check-in's list row or pane holds it. */
export interface AgentMessage {
  /** Its first line, as Markdown. */
  readonly firstLine: string;
  /** Its report's overall line, where it is a report. */
  readonly overall: string | undefined;
}

/** The words that say nothing once their marks and spaces are gone, as the server reads them
 *  (`emptyWords` in checkinreport.go). */
const EMPTY_WORDS: ReadonlySet<string> = new Set([
  "",
  "-",
  "--",
  "?",
  "??",
  "...",
  "tbd",
  "todo",
  "n/a",
  "na",
  "none",
  "nothing",
  "unknown",
  "unclear",
  "x",
  "same",
  "tba",
]);
/** The marks that the server's `bare` reads as a gap between words. */
const BARE_GAP = /[\s.!*_`"']/u;
/** "Overall:" as a label, in bold or not: the colon makes it one, so a sentence that begins with
 *  the word keeps it. */
const OVERALL_LABEL = /^\s*(?:\*\*|__)?\s*overall\s*(?::\s*(?:\*\*|__)?|(?:\*\*|__)\s*:)\s*/iu;

/**
 * The questions a report's text links, each once: the links the Markdown parser finds and the
 * Dispatch addresses written bare, which the text draws as links. A code span holds no link. A
 * question's link has either form, `dispatch://KEY/ask/ID` or the page's `/issues/KEY/asks/ID`.
 */
export function linkedAsks(engine: MarkdownEngine, text: string): readonly string[] {
  const ids: string[] = [];
  engine.parse(text)?.descendants((node) => {
    const href = linkMarkOf(node)?.attrs.href;
    const route = typeof href === "string" ? referenceRouteFromHref(href) : undefined;
    if (route?.kind === "ask") ids.push(route.id);
    return true;
  });
  for (const found of readTextReferences(text, {}).references) {
    if (!found.inCode && found.route?.kind === "ask") ids.push(found.route.id);
  }
  return [...new Set(ids)];
}

/** A text as the server's `bare` reads it: its words in lower case, each run of spaces and of the
 *  marks . ! * _ ` " ' one space between them, none at either end. */
function bare(text: string): string {
  let words = "";
  let gap = false;
  for (const character of text) {
    if (BARE_GAP.test(character)) {
      gap = true;
      continue;
    }
    if (gap && words !== "") words += " ";
    gap = false;
    words += character;
  }
  return words.toLowerCase();
}

/** A text as the server's `Field` makes it: no byte order mark, each control character and run of
 *  spaces one space, none at either end, and a lone "-" empty. */
function field(text: string): string {
  const words = text
    .replaceAll("\ufeff", "")
    .replace(/[\p{Cc}\s\u2028\u2029]+/gu, " ")
    .trim();
  return words === "-" ? "" : words;
}

/** Whether a report's text says nothing, by the server's rule (`Empty` in checkinreport.go): only
 *  spaces, marks and words such as "none" or "tbd". Such a row is not drawn. */
export function saysNothing(text: string): boolean {
  return EMPTY_WORDS.has(bare(text));
}

/**
 * Whether a From you item asks the reader to act now, by the server's rule (`NeedsReader` in
 * checkinreport.go): it says something, and its first part, up to the first . ! ? ; or :, is not
 * "Nothing now". The server's examples (testdata/from-you-needs-reader.json) hold both sides to it.
 */
export function needsReader(item: string): boolean {
  const first = field(item);
  const end = first.search(/[.!?;:]/u);
  return !saysNothing(item) && bare(end < 0 ? first : first.slice(0, end)) !== "nothing now";
}

function firstLine(text: string): string {
  return text.trim().split("\n")[0] ?? "";
}

function firstSentence(line: string): string {
  const end = /[.!?](?=\s|$)/u.exec(line);
  return end === null ? line : line.slice(0, end.index + 1);
}

/**
 * The sentence that stands for an agent's message, in a check-in's list row and at the head of its
 * pane alike: a report's overall line; else the rest of a first line that begins with the label
 * "Overall:"; else the first sentence, as written.
 */
export function checkInSentence(message: AgentMessage): string {
  if (message.overall !== undefined) return message.overall.trim();
  const line = message.firstLine.trim();
  const label = OVERALL_LABEL.exec(line);
  return label === null ? firstSentence(line) : line.slice(label[0].length).trim();
}

/**
 * A comment's report fields: the ones Dispatch recorded, else, for an agent's comment, the ones its
 * text holds in the form's shape. An agent that answers with `dispatch comment` and not with the
 * report command writes the same form, and its reader must see the same rows. Dispatch's fields win
 * where both exist, and a person's comment is never a report.
 */
function fieldsOf(comment: CommentWithTrees): CheckInReportFields | undefined {
  const recorded = comment.check_in_report?.fields;
  if (recorded != null) return recorded;
  return comment.author.kind === "user" ? undefined : reportInText(comment.body);
}

/**
 * What heads a check-in's pane, from its thread's comments in their order: the agent's newest
 * message, with the fields of the newest report, which is that message or an older one. None
 * where no agent has answered.
 */
export function checkInReport(comments: readonly CommentWithTrees[]): CheckInReport | undefined {
  const drawn = comments.filter((comment) => comment.deleted_at === null).reverse();
  const lead = drawn.find((comment) => comment.author.kind !== "user");
  if (lead === undefined) return undefined;
  let report: CommentWithTrees | undefined;
  let fields: CheckInReportFields | undefined;
  for (const comment of drawn) {
    fields = fieldsOf(comment);
    if (fields !== undefined) {
      report = comment;
      break;
    }
  }
  // A report read from a comment's text may have no overall line; its first sentence heads it then.
  const overall = lead === report ? fields?.overall : fieldsOf(lead)?.overall;
  const headline = checkInSentence({
    firstLine: firstLine(lead.body),
    overall: overall === "" ? undefined : overall,
  });
  return headline === "" && fields === undefined
    ? undefined
    : {
        at: lead.created_at,
        author: lead.author,
        commentId: lead.id,
        fields,
        headline,
        report:
          report === undefined || fields === undefined
            ? undefined
            : { at: report.created_at, commentId: report.id },
      };
}
