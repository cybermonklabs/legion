import { actorActText } from "@legion/contracts/actor-label";
import type {
  AskAnswer,
  AskResolution,
  SearchAsk,
  SearchResponse,
  SearchResult,
} from "@legion/contracts/dispatch-api";
import {
  SEARCH_BROADENED_NOTICE,
  SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE,
  SEARCH_DEGRADED_INDEXES_BUILDING,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
} from "@legion/contracts/dispatch-api-constants";
import type {
  SearchResultsPage,
  SearchResultsPageAbsentAs,
} from "@legion/contracts/dispatch-api-search";
import { snippetText } from "@legion/contracts/dispatch-snippet";
import { SEARCH_KIND_DEPTH } from "@legion/contracts/dispatch-tools";
import { actorText, deletedMark, withEditedMark } from "./actor-text";
import { dispatchWordsText } from "./ask-answer";
import { leftOutWords } from "./dispatch-commands/as-of";
import { linkFor } from "./dispatch-commands/links";
import { dispatchDocumentRef } from "./dispatch-owner";

/** The "showing a-b of N" phrasing a paged tool result builds from its offset, row count, and
 *  total; a search's total whose word count stopped at its cap is that total and a `+`, as `1034+`. */
export function pageSummaryText(offset: number, count: number, total: number | string): string {
  return `showing ${offset + 1}-${offset + count} of ${total}`;
}

/** One hit's line. A delete takes the post's windows with its body, so a deleted post is no hit
 *  once the delete commits. The mark is the backstop for a hit of one all the same, whose
 *  snippet is empty: the deleted line every read prints for one (`deletedMark`) stands where
 *  the snippet would. A hit of a post its author edited carries the mark every line prints for
 *  one (`editedMark`) after its snippet. A search at a cut (`asOf`) leaves out the link of an ask
 *  hit whose block's document changed after the cut, and the snippet of an ask hit whose wording a
 *  restore changed with no event, and the line says so in their place (`leftOutWords`). */
function searchHitLine(
  result: SearchResult,
  linkBase: string | undefined,
  asOf: string | undefined
): string {
  const link: string | undefined = result.href;
  const href = link === undefined ? `link ${leftOutWords(asOf)}` : linkFor(link, linkBase);
  const snippet: string | undefined = result.snippet;
  const renderedSnippet =
    snippet === undefined ? `snippet ${leftOutWords(asOf)}` : snippetText(snippet);
  const text =
    result.deleted_at == null
      ? withEditedMark(renderedSnippet, result.edited_at)
      : deletedMark(result.deleted_at, result.deleted_by);
  const { owner } = result;
  if (owner.kind === "document") {
    const reference = dispatchDocumentRef(owner.project ?? "", owner.slug ?? "");
    return `${reference} [document] ${owner.name} - ${result.kind}: ${text} -> ${href}`;
  }
  const artifactName = result.artifact ? ` ${result.artifact.name}` : "";
  const label = `${owner.key} [${owner.status}] ${owner.title} - ${result.kind}${artifactName}`;
  return `${label}: ${text} -> ${href}`;
}

/** Free text on a line under a hit, every later line of it indented four spaces so it stays
 *  under the hit rather than starting at column 0, where hit lines start. */
function indentedText(text: string): string {
  return text.split(/\r?\n/u).join("\n    ");
}

/** An answer's two lines under its hit: who gave it, when and the options chosen, then its text. */
function answerLines(lead: string, answer: AskAnswer): string[] {
  const chosen = answer.selected ?? [];
  const selected = chosen.length === 0 ? "none" : chosen.join(", ");
  const text = answer.text === null || answer.text === "" ? "none" : indentedText(answer.text);
  return [
    `  ${lead} by ${actorActText(answer.user, answer.act)} at ${answer.at} · options chosen: ${selected}`,
    `  Answer text: ${text}`,
  ];
}

/** Who closed an ask, when and why: the person's own reason where the record holds one, and
 *  where it holds them (a decline), the words Dispatch wrote for the asking agent, under the
 *  label (`dispatchWordsText`) that keeps nobody reading them as the person's. Both are free
 *  text and can hold line breaks. A decline the person wrote no note with holds no reason, and
 *  leaves no separator behind. */
function resolutionText(resolution: AskResolution): string {
  const closed = `${resolution.kind} by ${actorText(resolution.actor)} at ${resolution.at}`;
  const parts = [
    resolution.reason === "" ? closed : `${closed}: ${indentedText(resolution.reason)}`,
  ];
  const words = dispatchWordsText(resolution.dispatch_words, indentedText);
  if (words !== undefined) parts.push(words);
  return parts.join(" · ");
}

/** Where an ask hit stands, as the lines under its hit; `undefined` is a Dispatch that predates
 *  reporting it. */
export function askStateLines(ask: SearchAsk | undefined): string[] {
  if (ask === undefined) {
    return ["  Answer state not reported by this Dispatch; open the link to read the ask."];
  }
  const resolution = ask.resolution;
  const closed =
    resolution === undefined
      ? "closed, and this Dispatch did not say by whom"
      : resolutionText(resolution);
  switch (ask.state) {
    case "open":
      return ["  Open: no answer yet."];
    case "answered":
      return ask.answer === undefined
        ? ["  Answered; this Dispatch did not carry the answer. Open the link to read it."]
        : answerLines("Answered", ask.answer);
    case "resolved":
      return ask.answer === undefined
        ? [`  Closed with no answer: ${closed}`]
        : [`  Closed after an answer: ${closed}`, ...answerLines("Last answer", ask.answer)];
    default: {
      // A Dispatch newer than this client can answer with a state this union does not hold. The
      // state goes on the line as it came, so one unknown word costs its own line rather than
      // the whole search answer; `never` keeps the switch exhaustive, so a state added to the
      // union stops the type checker here.
      const unreportedState: never = ask.state;
      return [
        `  Answer state "${String(unreportedState)}" is newer than this client; open the link to read the ask.`,
      ];
    }
  }
}

/** One hit as text: its line, then, for an ask, where the ask stands. */
function searchResultLine(
  result: SearchResult,
  linkBase: string | undefined,
  asOf: string | undefined
): string {
  const line = searchHitLine(result, linkBase, asOf);
  return result.kind === "ask" ? [line, ...askStateLines(result.ask)].join("\n") : line;
}

/** What this client reads from `GET /api/v1/search`: the route table's answer, which always
 *  carries the four paging fields, the reading of the words and the filters the search applied,
 *  or a Dispatch older than search paging, which carries none of them — paging, `query` and
 *  `filters` all arrived after it, so the legacy arm omits all three. */
export type SearchAnswerRead =
  | SearchResponse
  | (Omit<SearchResponse, keyof SearchResultsPage | "query" | "filters"> &
      SearchResultsPageAbsentAs<undefined>);

const searchDegradationNotice = new Map<string, string>([
  [SEARCH_DEGRADED_MEANING_TIMEOUT, "Searched by keyword only: meaning search timed out."],
  [
    SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE,
    "Searched by keyword only: meaning search was unavailable for this request.",
  ],
  [
    SEARCH_DEGRADED_INDEXES_BUILDING,
    "Search indexes are still being built after a deploy: keyword results may miss or misrank items.",
  ],
]);

/**
 * The `dispatch_search` tool's text and details for one answer: refuses a later page from a
 * legacy Dispatch that predates paging and always answers its first page regardless of offset,
 * names a kind's cap when it keeps some matches unreachable, and names the next offset when more
 * remain. `offset` is the offset the caller requested (possibly undefined), used only for the
 * legacy-Dispatch refusal message; `search.offset` is the server's own answer. `asOf` is the cut
 * of a search at a past time.
 */
export function searchAnswer(
  search: SearchAnswerRead,
  query: string,
  offset: number | undefined,
  linkBase: string | undefined,
  asOf?: string
): { readonly text: string; readonly details: Record<string, unknown> } {
  const results = search.results ?? [];
  const count = results.length;
  const lines = results.map((result) => searchResultLine(result, linkBase, asOf));
  const noun = count === 1 ? "result" : "results";
  const noResults = `No results for "${query}".`;
  const degraded = searchDegradationNotice.get(search.degraded ?? "");
  // A Dispatch from before search paging answers no total and serves its first page whatever
  // the offset, so a later page from it would silently repeat the first.
  if (typeof search.total !== "number") {
    if (offset !== undefined && offset > 0) {
      throw new Error(
        `Dispatch answered without a total: it predates search paging and ignored offset ${offset}, so this would be its first page again.`
      );
    }
    return {
      text:
        count === 0
          ? [noResults, ...(degraded === undefined ? [] : [degraded])].join("\n")
          : [
              `${count} ${noun} for "${query}" (${search.took_ms} ms)`,
              ...(degraded === undefined ? [] : [degraded]),
              ...lines,
            ].join("\n"),
      details: { query, results, ...(degraded === undefined ? {} : { degraded: search.degraded }) },
    };
  }
  const { total, reachable, offset: pageOffset } = search;
  // A count whose word count stopped at its cap reads as that count and more (`1034+`).
  const counted = search.total_capped === true ? `${total}+` : `${total}`;
  const end = pageOffset + count;
  const cut =
    reachable < total || search.total_capped === true
      ? `Each kind lists only its best ${SEARCH_KIND_DEPTH} matches, so ${reachable} of the ${counted} can be paged to; narrow the query or name a project to reach the rest.`
      : undefined;
  // Where no item met the phrase, the -word or the OR the query writes, Dispatch dropped those
  // conditions and read the words as plain words (`query.broadened`): the text says so beside any
  // other note, and the details carry the flag, so no reader takes the hits for items that meet the
  // operators.
  const broadened = search.query?.broadened === true ? SEARCH_BROADENED_NOTICE : undefined;
  const notes = [
    ...(degraded === undefined ? [] : [degraded]),
    ...(broadened === undefined ? [] : [broadened]),
  ];
  const details = {
    query,
    results,
    total,
    ...(search.total_capped === undefined ? {} : { total_capped: search.total_capped }),
    reachable,
    offset: pageOffset,
    limit: search.limit,
    ...(degraded === undefined ? {} : { degraded: search.degraded }),
    ...(broadened === undefined ? {} : { broadened: true }),
  };
  if (count === 0) {
    return {
      text:
        total === 0
          ? [noResults, ...notes].join("\n")
          : [
              `No results for "${query}" at offset ${pageOffset}: it matches ${counted}, and the pages reach the first ${reachable}.`,
              ...notes,
              ...(cut === undefined ? [] : [cut]),
            ].join("\n"),
      details,
    };
  }
  const showing =
    pageOffset === 0 && count === total && search.total_capped !== true
      ? ""
      : `${pageSummaryText(pageOffset, count, counted)}, `;
  return {
    text: [
      `${count} ${noun} for "${query}" (${showing}${search.took_ms} ms)`,
      ...notes,
      ...(cut === undefined ? [] : [cut]),
      ...lines,
      ...(end < reachable ? [`Next page: offset ${end}.`] : []),
    ].join("\n"),
    details,
  };
}
