import {
  type AskAnswer,
  type AskResolution,
  actorActText,
  LONG_FILES_FAILED_NOTICE,
  LONG_FILES_FILLING_NOTICE,
  LONG_FILES_HEADING,
  longFilesOnlyNotice,
  longFilesTimedOutNotice,
  SEARCH_BROADENED_NOTICE,
  SEARCH_DEGRADED_EMBEDDER_UNAVAILABLE,
  SEARCH_DEGRADED_INDEXES_BUILDING,
  SEARCH_DEGRADED_MEANING_PARTIAL,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
  SEARCH_TOTAL_CAP,
  type SearchAsk,
  type SearchResponse,
  type SearchResult,
  type SearchResultsPage,
  type SearchResultsPageAbsentAs,
  searchedFileBytes,
  searchedFileHitNotice,
  searchedFilesNotice,
  searchWordsLeftOutNotice,
  snippetText,
} from "@legion/contracts";
import type { LongFileSearchResults } from "@legion/contracts/dispatch-api-v2";
import { actorText, deletedMark, withEditedMark } from "./actor-text";
import { dispatchWordsText } from "./ask-answer";
import { leftOutWords } from "./dispatch-commands/as-of";
import { linkFor } from "./dispatch-commands/links";
import { dispatchDocumentRef } from "./dispatch-owner";

export function pageSummaryText(offset: number, count: number, total: number | string): string {
  return `showing ${offset + 1}-${offset + count} of ${total}`;
}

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

function indentedText(text: string): string {
  return text.split(/\r?\n/u).join("\n    ");
}

function answerLines(lead: string, answer: AskAnswer): string[] {
  const chosen = answer.selected ?? [];
  const selected = chosen.length === 0 ? "none" : chosen.join(", ");
  const text = answer.text === null || answer.text === "" ? "none" : indentedText(answer.text);
  return [
    `  ${lead} by ${actorActText(answer.user, answer.act)} at ${answer.at} · options chosen: ${selected}`,
    `  Answer text: ${text}`,
  ];
}

function resolutionText(resolution: AskResolution): string {
  const closed = `${resolution.kind} by ${actorText(resolution.actor)} at ${resolution.at}`;
  const parts = [
    resolution.reason === "" ? closed : `${closed}: ${indentedText(resolution.reason)}`,
  ];
  const words = dispatchWordsText(resolution.dispatch_words, indentedText);
  if (words !== undefined) parts.push(words);
  return parts.join(" · ");
}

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
      const unreportedState: never = ask.state;
      return [
        `  Answer state "${String(unreportedState)}" is newer than this client; open the link to read the ask.`,
      ];
    }
  }
}

function searchResultLine(
  result: SearchResult,
  linkBase: string | undefined,
  asOf: string | undefined,
  listRead: boolean
): string {
  const fileBytes = searchedFileBytes(result, listRead);
  return [
    searchHitLine(result, linkBase, asOf),
    ...(fileBytes === undefined ? [] : [`  ${searchedFileHitNotice(fileBytes)}`]),
    ...(result.kind === "ask" ? askStateLines(result.ask) : []),
  ].join("\n");
}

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
  [
    SEARCH_DEGRADED_MEANING_PARTIAL,
    "Part of the meaning search did not run: some results were found by keyword only.",
  ],
]);

export type LongFilesRead = LongFileSearchResults | "failed";

interface SearchAnswerText {
  readonly text: string;
  readonly details: Record<string, unknown>;
}

function longFilesLeftLines(
  { state, total, total_capped }: LongFileSearchResults,
  shown: number
): string[] {
  const left = total - shown;
  const reach = "narrow the query or name a project to reach them.";
  if (left > 0) {
    const counted = `${total_capped === true ? "At least " : ""}${left} more long`;
    return [`${counted} ${left === 1 ? "file matches" : "files match"}; ${reach}`];
  }
  return total_capped === true && state === "read" ? [`More long files can match; ${reach}`] : [];
}

function longFilesLines(longFiles: LongFilesRead, linkBase: string | undefined): string[] {
  if (longFiles === "failed") return [LONG_FILES_FAILED_NOTICE];
  const { filling, state } = longFiles;
  const items = longFiles.items ?? [];
  const notes = [
    ...(state === "timed_out" ? [longFilesTimedOutNotice(items.length)] : []),
    ...(filling ? [LONG_FILES_FILLING_NOTICE] : []),
  ];
  if (items.length === 0) return notes.length === 0 ? [] : [LONG_FILES_HEADING, ...notes];
  return [
    LONG_FILES_HEADING,
    ...notes,
    ...items.map((item) => searchResultLine(item, linkBase, undefined, true)),
    ...longFilesLeftLines(longFiles, items.length),
  ];
}

export function searchAnswer(
  search: SearchAnswerRead,
  query: string,
  offset: number | undefined,
  linkBase: string | undefined,
  asOf?: string,
  longFiles?: LongFilesRead
): SearchAnswerText {
  const noResults =
    typeof longFiles === "object" && (longFiles.items ?? []).length > 0
      ? longFilesOnlyNotice(query)
      : `No results for "${query}".`;
  const answer = resultsAnswer(search, query, offset, linkBase, asOf, noResults, longFiles);
  if (longFiles === undefined) return answer;
  return {
    text: [answer.text, ...longFilesLines(longFiles, linkBase)].join("\n"),
    details: {
      ...answer.details,
      long_files: longFiles === "failed" ? { state: longFiles } : longFiles,
    },
  };
}

function resultsAnswer(
  search: SearchAnswerRead,
  query: string,
  offset: number | undefined,
  linkBase: string | undefined,
  asOf: string | undefined,
  noResults: string,
  longFiles: LongFilesRead | undefined
): SearchAnswerText {
  const list = typeof longFiles === "object" && longFiles.state === "read" ? longFiles : undefined;
  const results = search.results ?? [];
  const count = results.length;
  const lines = results.map((result) =>
    searchResultLine(result, linkBase, asOf, list !== undefined)
  );
  const noun = count === 1 ? "result" : "results";
  const degraded = searchDegradationNotice.get(search.degraded ?? "");
  const rerankFallback = search.rerank_fallback;
  const rerankNotice =
    rerankFallback === "timed_out"
      ? "Kept the original result order: reranking timed out."
      : rerankFallback === "failed"
        ? "Kept the original result order: reranking failed."
        : undefined;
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
  const matched = Math.max(total, reachable);
  const counted = search.total_capped === true ? `${matched}+` : `${matched}`;
  const end = pageOffset + count;
  const cut =
    search.total_capped === true && total === reachable
      ? total === SEARCH_TOTAL_CAP
        ? `The pages reach the first ${reachable} of the ${counted}; narrow the search to reach the rest.`
        : `The search ran out of time before it counted every match, so there may be more than the ${reachable} that the pages reach; narrow the query or name a project to find them.`
      : reachable < total || search.total_capped === true
        ? `The pages reach only the best matches, ${reachable} of the ${counted}; narrow the query or name a project to reach the rest.`
        : undefined;
  const broadened = search.query?.broadened === true ? SEARCH_BROADENED_NOTICE : undefined;
  const wordsLeftOut = search.query?.words_left_out ?? 0;
  const fileBytes = search.file_bytes_searched;
  const notes = [
    ...(degraded === undefined ? [] : [degraded]),
    ...(rerankNotice === undefined ? [] : [rerankNotice]),
    ...(broadened === undefined ? [] : [broadened]),
    ...(wordsLeftOut === 0 ? [] : [searchWordsLeftOutNotice(wordsLeftOut)]),
    ...(fileBytes === undefined
      ? []
      : [searchedFilesNotice(list?.file_bytes_searched ?? fileBytes)]),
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
    ...(rerankNotice === undefined ? {} : { rerank_fallback: rerankFallback }),
    ...(broadened === undefined ? {} : { broadened: true }),
    ...(wordsLeftOut === 0 ? {} : { words_left_out: wordsLeftOut }),
    ...(fileBytes === undefined ? {} : { file_bytes_searched: fileBytes }),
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
    pageOffset === 0 && count === matched && search.total_capped !== true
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
