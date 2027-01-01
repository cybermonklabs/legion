import type {
  MergeBotActor,
  MergeBotRemovedSends,
  MergeBotStopPage,
  MergeBotStopRecord,
  MergeBotStopsQuery,
} from "../dispatch-http";
import { printable } from "../runner-log";
import { shellQuote } from "../shell-quote";
import { printsJson } from "./as-of";
import {
  type DispatchToolResult,
  optionalNumber,
  optionalString,
  type SessionContext,
} from "./context";
import { refusalWithCode } from "./failures";

const HEADER = [
  "STOPPED",
  "REPOSITORY",
  "BY",
  "STARTED AGAIN",
  "BY",
  "SENDS REMOVED",
  "WHY STOPPED",
  "WHY STARTED AGAIN",
] as const;

const REMOVED_SENDS_CHECK =
  "A stop removed the record of each send under SENDS REMOVED before that send settled, so GitHub may have taken it: check the repository's pull requests on GitHub.";

function who(actor: MergeBotActor | null): string {
  return actor === null ? "-" : printable(actor.id);
}

export function removedSendsText(removed: MergeBotRemovedSends | null): string {
  return removed === null
    ? "-"
    : `${removed.unanswered} unanswered, ${removed.gone} gone, last at ${printable(removed.last_removed_at)}`;
}

function cells(stop: MergeBotStopRecord): readonly string[] {
  return [
    printable(stop.stopped_at),
    printable(stop.repo),
    who(stop.stopped_by),
    stop.cleared_at === null ? "stands" : printable(stop.cleared_at),
    who(stop.cleared_by),
    removedSendsText(stop.removed_sends),
    printable(stop.reason),
    stop.cleared_reason === null ? "-" : printable(stop.cleared_reason),
  ];
}

function table(rows: readonly (readonly string[])[]): string[] {
  const widths = HEADER.map((_, column) =>
    Math.max(...rows.map((row) => row[column]?.length ?? 0))
  );
  return rows.map((row) =>
    row
      .map((cell, column) => (column === row.length - 1 ? cell : cell.padEnd(widths[column] ?? 0)))
      .join("  ")
  );
}

function nextPageToken(next: string | null): string | null {
  if (next === null) return null;
  return new URL(next, "http://dispatch.invalid").searchParams.get("page_token");
}

function stopsText(query: MergeBotStopsQuery, answer: MergeBotStopPage): string {
  const where = query.repo === undefined ? "" : ` in ${printable(query.repo)}`;
  const token = nextPageToken(answer.next);
  const stops = answer.total === 1 ? "stop" : "stops";
  const lines =
    answer.total === 0
      ? [`No stop of the merge bot's landings${where} is on record.`]
      : answer.items.length === 0
        ? [`${answer.total} ${stops}${where} on record.`]
        : [
            ...table([HEADER, ...answer.items.map(cells)]),
            `${answer.items.length} of ${answer.total} ${stops}${where}, newest first.`,
            ...(answer.items.some((stop) => stop.removed_sends !== null)
              ? [REMOVED_SENDS_CHECK]
              : []),
          ];
  if (answer.next !== null) {
    lines.push(
      token === null
        ? `More stops follow at ${printable(answer.next)}.`
        : [
            "Next page: dispatch merge-bot-stops",
            ...(query.repo === undefined ? [] : [`--repo ${shellQuote(query.repo)}`]),
            ...(query.limit === undefined ? [] : [`--limit ${query.limit}`]),
            `--page ${shellQuote(token)}`,
          ].join(" ")
    );
  }
  return lines.join("\n");
}

export async function mergeBotStopsCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args, newClient } = context;
  const query: MergeBotStopsQuery = {
    repo: optionalString(args, "repo"),
    limit: optionalNumber(args, "limit"),
    page_token: optionalString(args, "page"),
  };
  let answer: MergeBotStopPage;
  try {
    answer = await newClient().mergeBotStops(query);
  } catch (error) {
    throw refusalWithCode(error);
  }
  return {
    text: printsJson(args) ? JSON.stringify(answer, null, 2) : stopsText(query, answer),
    details: {
      stops: answer.items.map(({ id, repo }) => ({ id, repo })),
      total: answer.total,
      next_page: nextPageToken(answer.next),
    },
  };
}
