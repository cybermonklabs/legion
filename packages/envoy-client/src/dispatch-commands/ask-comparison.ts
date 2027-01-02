import {
  ASK_COMPARISON_WAIT_MS,
  type AskComparisonMatch,
  type AskComparisonReason,
  AskVerdictSchema,
  actorActText,
  type ComparedAsk,
  type CreateAskInput,
  type Sleep,
} from "@legion/contracts";
import { outage } from "@legion/contracts/http-status";
import {
  AirlockTunnelRefusedError,
  type AskOwner,
  answeredByOlderBuild,
  type DispatchClient,
  DispatchServiceError,
  type PlannedAskUpload,
  queryKeyUnknown,
} from "../dispatch-http";
import { printable } from "../runner-log";
import type { DispatchToolResult } from "./context";

export interface RepeatedAsk {
  readonly kind: "repeat";
  readonly id: string;
  readonly wouldGoTo?: string | undefined;
  readonly matches: readonly AskComparisonMatch[];
}

export type SaidOfComparison = Pick<CreateAskInput, "comparison" | "force" | "unread">;

// Of a comparison the command did not read, `unheard` holds the error. `older` marks a server that
// takes no dry run of a create.
export type AskComparison =
  | RepeatedAsk
  | {
      readonly kind: "ask";
      readonly input: SaidOfComparison;
      readonly notMade?: string | undefined;
      readonly older?: true;
      readonly unheard?: { readonly error: unknown };
    };

// Every 4xx answer to the create's dry run is a refusal that the create would meet too, whoever
// gave it: Dispatch, a proxy or gateway on the way, or the airlock proxy that refuses the
// connection itself, and 401 as well. 408 and 429 say to try again later, so they count, as a 5xx
// or no answer does, as a comparison the command did not read.
function createDryRunRefused(error: unknown): boolean {
  const status =
    error instanceof DispatchServiceError || (error instanceof AirlockTunnelRefusedError && false)
      ? (error as DispatchServiceError).status
      : 0;
  return status >= 400 && status < 500 && !outage(status);
}

// The dry run of a create checks the ask, and the uploads it plans, as the create and the uploads
// would, then compares the question with answered ones. Its refusal (createDryRunRefused) is the
// create's own, so it ends the command before anything is uploaded or written; compareAsk throws
// nothing else.
export async function compareAsk(
  client: DispatchClient,
  target: AskOwner,
  input: CreateAskInput & { readonly uploads?: readonly PlannedAskUpload[] },
  sleep: Sleep
): Promise<AskComparison> {
  const comparison = crypto.randomUUID();
  const limit = new AbortController();
  const ended = new AbortController();
  sleep(ASK_COMPARISON_WAIT_MS, ended.signal).then(
    () => limit.abort(),
    () => {}
  );
  try {
    const verdict = AskVerdictSchema.parse(
      await client.compareAsk(target, { ...input, comparison }, limit.signal)
    );
    if (verdict.outcome !== "refused") {
      const notMade = verdict.outcome === "not_made" ? verdict.reason : undefined;
      return { kind: "ask", input: { comparison }, notMade };
    }
    const { id, would_go_to: wouldGoTo, matches } = verdict;
    return { kind: "repeat", id, wouldGoTo, matches };
  } catch (error) {
    if (answeredByOlderBuild(error) || queryKeyUnknown(error, "dry_run")) {
      return { kind: "ask", input: {}, older: true };
    }
    if (createDryRunRefused(error)) throw error;
    return {
      kind: "ask",
      input: { comparison, unread: true },
      notMade: "unread",
      unheard: { error },
    };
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
  private: "the project is private",
  off: "the comparison is switched off on this Dispatch server",
  unrecorded: "the server could not keep a record of the comparison",
} satisfies Record<AskComparisonReason, string>;

export function notComparedLines(
  { comparison }: ComparedAsk,
  said: SaidOfComparison,
  heard: string | undefined
): string[] {
  const olderServer = said.comparison === undefined && said.force !== true;
  const created = comparison?.outcome === "not_made" ? comparison.reason : undefined;
  const reason = comparison === undefined ? heard : created;
  const words = olderServer
    ? "this Dispatch server does not compare questions yet"
    : ((reason && NOT_MADE_WORDS[reason]) ?? reason);
  return words === undefined ? [] : [`Not compared with earlier answers: ${words}.`];
}
