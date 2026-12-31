import {
  ASK_COMPARISON_LIMIT_MS,
  type AskComparisonMatch,
  AskComparisonReadSchema,
  type AskComparisonReason,
  AskComparisonStartedSchema,
  actorActText,
  type ComparedAsk,
  type CreateAskInput,
  type Sleep,
} from "@legion/contracts";
import { type AskOwner, answeredByOlderBuild, type DispatchClient } from "../dispatch-http";
import { printable } from "../runner-log";
import type { DispatchToolResult } from "./context";

export interface Clock {
  readonly sleep: Sleep;
}

export interface RepeatedAsk {
  readonly kind: "repeat";
  readonly id: string;
  readonly wouldGoTo?: string | undefined;
  readonly matches: readonly AskComparisonMatch[];
}

export type AskComparison =
  | RepeatedAsk
  | { readonly kind: "ask"; readonly comparison?: string; readonly unread?: undefined }
  | { readonly kind: "ask"; readonly comparison: string; readonly unread: true };

const READ_EVERY_MS = 500;

export async function compareAsk(
  client: DispatchClient,
  owner: AskOwner,
  input: CreateAskInput,
  clock: Clock
): Promise<AskComparison> {
  const target: AskOwner =
    owner.kind === "issue"
      ? { kind: "issue", issue: await client.resolveIssue(owner.issue) }
      : owner;
  const id = crypto.randomUUID();
  const session = input.actor?.kind === "session" ? input.actor.id : undefined;
  const limit = new AbortController();
  const ended = new AbortController();
  clock.sleep(ASK_COMPARISON_LIMIT_MS, ended.signal).then(
    () => limit.abort(),
    () => {}
  );
  try {
    try {
      const started = AskComparisonStartedSchema.parse(
        await client.startAskComparison(target, { ...input, id }, limit.signal)
      );
      if (started.state === "not_made") return { kind: "ask", comparison: id };
    } catch (error) {
      return answeredByOlderBuild(error) ? { kind: "ask" } : { kind: "ask", comparison: id };
    }
    for (;;) {
      await clock.sleep(READ_EVERY_MS, limit.signal);
      const read = AskComparisonReadSchema.parse(
        await client.readAskComparison(id, session, limit.signal)
      );
      if (read.state === "running") continue;
      if (read.state !== "repeat") return { kind: "ask", comparison: id };
      return { kind: "repeat", id, wouldGoTo: read.would_go_to, matches: read.matches };
    }
  } catch {
    return limit.signal.aborted
      ? { kind: "ask", comparison: id }
      : { kind: "ask", comparison: id, unread: true };
  } finally {
    ended.abort();
  }
}

const LINE_BREAK = /\r\n|[\n\r\v\f\u0085\u2028\u2029]/u;

const CONTINUED = "\n   | ";

function onOneLine(text: string): string {
  return text.split("\t").map(printable).join("\t");
}

function quoted(text: string): string {
  return text.split(LINE_BREAK).map(onOneLine).join(CONTINUED);
}

function matchLines(
  match: AskComparisonMatch,
  index: number,
  wouldGoTo: string | undefined
): string[] {
  const { user, act } = match.answered_by;
  const answered = `answered by ${actorActText(user, act)} on ${match.answered_at.slice(0, 10)}.`;
  const goesTo =
    match.other_person && wouldGoTo !== undefined ? ` Your question would go to ${wouldGoTo}.` : "";
  return [
    onOneLine(`${index + 1}. ${match.issue_key ?? "A project document"}, ${answered}${goesTo}`),
    `   Question: ${quoted(match.question)}`,
    ...(match.chosen.length === 0 ? [] : [`   Chosen: ${quoted(match.chosen.join(", "))}`]),
    ...(!match.written ? [] : [`   Answer: ${quoted(match.written)}`]),
    onOneLine(`   ${match.href}`),
    "",
  ];
}

export function repeatedAskResult({ id, wouldGoTo, matches }: RepeatedAsk): DispatchToolResult {
  const closing = [
    "If an answer above settles your question, act on it. It allows only what it names.",
    "Ask again if it is about another thing, if your case needs an approval of its own, or",
    "if something newer changes it. Say in the question what is different, and run the same",
    `command with --force --refusal ${id.slice(0, 8)}`,
  ].join("\n");
  return {
    text: [
      "Not asked: a person may already have answered this. No question was created and nobody was notified.",
      "",
      ...matches.flatMap((match, index) => matchLines(match, index, wouldGoTo)),
      closing,
    ].join("\n"),
    closing,
    details: { not_asked: true, comparison: id, matches: matches.map(({ ask }) => ask) },
    refused: true,
  };
}

const NOT_MADE_WORDS: Readonly<Record<string, string>> = {
  time: "the comparison had no result in time",
  unread: "the command could not read the result of the comparison",
  search: "the search for earlier questions failed",
  model: "the model that compares the questions failed",
  start: "the comparison did not start",
  private: "the project is private",
  off: "the comparison is switched off on this Dispatch server",
} satisfies Record<AskComparisonReason, string>;

export function notComparedLines({ comparison }: ComparedAsk): string[] {
  if (comparison?.outcome !== "not_made") return [];
  const words = NOT_MADE_WORDS[comparison.reason] ?? comparison.reason;
  return [`Not compared with earlier answers: ${words}.`];
}
