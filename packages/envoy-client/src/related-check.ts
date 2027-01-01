import {
  relatedCheckFormOf,
  relatedCheckSearchWords,
  type Suggestions,
  type WriteAdvice,
  type WriteSuggestion,
} from "@legion/contracts";
import { linkFor } from "./dispatch-commands/links";
import { messageFor } from "./errors";

export const DECISION_SUPPORT_LINE =
  "Before asking a person, run skill://dispatch-decision-support; post none of its list, nor a summary, in an ask, reply, comment, message or document.";

export interface RelatedCheckContext {
  readonly project: string;
  readonly text: string;
  readonly linkBase: string | undefined;
  readonly answers?: ReadonlyMap<string, readonly string[]>;
}

export function relatedCheckLines(
  suggestions: Suggestions | null | undefined,
  context: RelatedCheckContext
): string[] {
  if (suggestions === null || suggestions === undefined) {
    return [notMadeLine("the server sent no check result", context)];
  }
  let lines: string[];
  try {
    lines = relatedCheckForm(suggestions, context);
  } catch (error) {
    lines = [
      notMadeLine(`this client could not read the check result (${messageFor(error)})`, context),
    ];
  }
  try {
    lines.push(...otherProjectLines(suggestions, context));
  } catch (error) {
    lines.push(`The answers of other projects could not be shown: ${messageFor(error)}`);
  }
  try {
    const likely = suggestions.likely_duplicate;
    if (likely !== undefined && likely !== null) {
      lines.push(
        `Likely duplicate: ${likely.key} [${likely.status}] ${likely.title} → ${linkFor(likely.href, context.linkBase)}`
      );
      lines.push(
        "Read it. If it is the same work, fold this issue into it by the duplicate rule of skill://using-dispatch."
      );
    }
    if (suggestions.near_copy_check !== undefined && suggestions.near_copy_check !== "") {
      lines.push(`No near-copy check was made: ${suggestions.near_copy_check}.`);
    }
    for (const match of suggestions.title_matches ?? []) {
      lines.push(
        `Near copy you forced past: ${match.key} [${match.status}] ${match.title} → ${linkFor(match.href, context.linkBase)}`
      );
    }
  } catch (error) {
    lines.push(`The check's near copies could not be shown: ${messageFor(error)}`);
  }
  return lines;
}

export function decisionBlockLines(
  advice: WriteAdvice | undefined,
  context: RelatedCheckContext
): string[] {
  try {
    const checks = advice?.decision_block_checks;
    if (checks === undefined || checks === null) {
      const added = advice?.decision_blocks_added ?? 0;
      if (added === 0) return [];
      return [
        `${added} new ask ${added === 1 ? "block" : "blocks"}:`,
        notMadeLine("the server sent no check result", context),
      ];
    }
    return checks.flatMap((check) => [
      `Ask block ${check.block_id}:`,
      ...relatedCheckLines(check.suggestions, { ...context, text: check.question ?? "" }),
    ]);
  } catch (error) {
    return [
      notMadeLine(
        `this client could not read the ask blocks' checks (${messageFor(error)})`,
        context
      ),
    ];
  }
}

export function declinedAskLines(
  advice: WriteAdvice | undefined,
  issueKey: string,
  linkBase: string | undefined
): string[] {
  try {
    const declined = advice?.declined_asks;
    if (declined === undefined || declined === null || declined.length === 0) return [];
    const count = declined.length;
    const lines = [
      count === 1
        ? "This issue holds a question a person declined to answer. Ask it again only if the facts have changed:"
        : `This issue holds ${count} questions a person declined to answer. Ask one again only if the facts have changed:`,
    ];
    for (const ask of declined) {
      const href = linkFor(
        `/issues/${encodeURIComponent(issueKey)}/asks/${encodeURIComponent(ask.id)}`,
        linkBase
      );
      lines.push(`- Declined: ${ask.question} → ${href}`);
      if (ask.note !== "") lines.push(`  Their note: ${ask.note}`);
    }
    return lines;
  } catch (error) {
    return [`The issue's declined asks could not be shown: ${messageFor(error)}`];
  }
}

function relatedCheckForm(suggestions: Suggestions, context: RelatedCheckContext): string[] {
  const form = relatedCheckFormOf(suggestions);
  if (form.form === "not_made") {
    return [notMadeLine(form.reason, context, form.searchQuery)];
  }
  if (form.form === "items") {
    const header =
      form.mode === undefined ? "Related items:" : `Related items (searched by ${form.mode}):`;
    return [header, ...form.related.flatMap((item) => relatedItemLines(item, context))];
  }
  return [
    form.mode === undefined
      ? "Related-item check searched and found nothing."
      : `Related-item check searched (${form.mode}) and found nothing.`,
  ];
}

function otherProjectLines(suggestions: Suggestions, context: RelatedCheckContext): string[] {
  const items = suggestions.other_projects ?? [];
  if (items.length === 0) return [];
  return [
    "Answered questions in other projects:",
    ...items.flatMap((item) => relatedItemLines(item, context, true)),
  ];
}

function relatedItemLines(
  item: WriteSuggestion,
  context: RelatedCheckContext,
  namesProject = false
): string[] {
  try {
    const label = suggestionLabel(item);
    const project = item.owner.project;
    const named =
      namesProject && item.owner.kind === "issue" && project !== undefined && project !== ""
        ? `${project}: ${label}`
        : label;
    const lines = [`- ${named} → ${linkFor(item.href, context.linkBase)}`];
    if (item.kind === "ask") {
      lines.push(...(context.answers?.get(item.id) ?? askLines(item.ask)));
    }
    return lines;
  } catch (error) {
    const href = (item as { readonly href?: unknown } | null)?.href;
    return [`- ${String(href)} (this client could not show it: ${messageFor(error)})`];
  }
}

function askLines(ask: WriteSuggestion["ask"]): string[] {
  switch (ask?.state) {
    case "open":
      return ["  Open: no answer yet."];
    case "answered":
      return ["  Answered. Open the link to read the answer."];
    case "resolved":
      return ["  Closed. Open the link to read the ask."];
    default:
      return ["  Answer state not reported. Open the link to read the ask."];
  }
}

function suggestionLabel(item: WriteSuggestion): string {
  if (item.owner.kind === "issue") {
    return `${item.owner.key} [${item.owner.status}] ${item.owner.title}`;
  }
  return `${item.owner.name} (${item.owner.project}/${item.owner.slug})`;
}

function notMadeLine(reason: string, context: RelatedCheckContext, searchQuery?: string): string {
  const words = searchQuery?.trim() || relatedCheckSearchWords(context.text);
  const query =
    words === ""
      ? " with two or three of its words as --query"
      : ` --query '${words.replaceAll("'", "'\\''")}'`;
  return `No related-item check was made: ${reason}. Search before you rely on this being new: dispatch search --project ${context.project}${query}`;
}
