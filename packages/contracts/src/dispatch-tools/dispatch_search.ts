import { LONG_FILES_HEADING, SEARCH_BROADENED_NOTICE } from "../dispatch-api-constants";
import { SEARCH_KINDS, SEARCH_QUERY_MAX } from "../dispatch-tools-constants";
import {
  asOfArgument,
  type DispatchToolSpec,
  projectKeyValidation,
  SEARCH_QUERY_HINT,
  SEARCH_RANKED_WORDS_MAX,
  SEARCH_TOTAL_CAP,
} from "./shared";

export function dispatch_search() {
  return {
    name: "dispatch_search",
    order: 4300,
    example: { query: "astrolabe" },
    description:
      "Search issues, documents, uploaded text files, comments, asks and messages before filing work or to find where something was written. Results link to each match. " +
      "An issue key alone puts that issue first. " +
      "Where a live query is only a key with its hyphen, such as CORE-12, Dispatch searches no text: " +
      `after the issue it lists the items outside it that reference it or one of its asks, comments or documents, newest reference first, at most ${SEARCH_TOTAL_CAP}. ` +
      "To search text for the key, quote it or add a word. A search of the kind issue alone lists only that issue. " +
      "If the server has a reranker, it reorders the top 50 results of a full live search, not keywords_only, that asks for it, and of every such search when the server is set to rerank every search, but a named issue stays first, and a search whose every word is a key such as SAIL-1 of a project you can read, or that is a bare run ID, one number of 10 or more digits with no kind named, keeps its order. " +
      "Each page makes its own reranker call, so when one call fails or orders the results otherwise, a result can appear on two pages or on none. " +
      "If the reranker fails or times out, Dispatch keeps the original order.\n\n" +
      "A live query of plain words can match any query word, or match by meaning alone. " +
      `Live keyword search uses at most ${SEARCH_RANKED_WORDS_MAX} different words, and the answer says how many it left out. ` +
      "A phrase, exclusion or OR filters both kinds of match. " +
      "Each OR alternative has its own conditions. In `alpha OR beta gamma`, `alpha` alone can match. " +
      `If no item matches the conditions and a search by the positive words finds hits, Dispatch can drop the conditions and print: "${SEARCH_BROADENED_NOTICE}" ` +
      "Open a result to check that it meets the original conditions.\n\n" +
      "Live search finds comments and documents by keyword, and their meaning can change their rank. " +
      "On a server whose meaning vector arms are on, it also finds them by meaning alone. " +
      "If the meaning index of a large project is not ready there, its comments and documents must match by keyword, and the answer says degraded: meaning_partial. " +
      "A search at a past time finds comments and documents by keyword only. " +
      "A document result can link to a block. A comment result opens the comment itself. " +
      "Live search puts an issue immediately above its highest-ranked matching document unless the issue already ranks higher. " +
      "If the server enables it, live search can also add the issue when the issue itself does not match and the query has no quoted phrase, exclusion or OR. " +
      "If any of the issue's matching documents are on the page, the issue shows the matched passage of the highest-ranked one on that page instead of its title. " +
      "Ask matches show their state and any answer, with its author, time, options and text. A closed ask can show its last answer.\n\n" +
      `Dispatch caps the live keyword count at ${SEARCH_TOTAL_CAP} and adds results the keyword count misses. A + marks a count that stopped there or ran out of time. ` +
      "Continue with the offset in `Next page:` until that line is absent. Narrow the query or name a project to reach other matches. " +
      "Changes between pages can repeat or skip a match.\n\n" +
      `Below the results, "${LONG_FILES_HEADING}" lists the first 5 uploaded text files that match by what comes after their first 64 KiB, and says how many more match. ` +
      "A search with an offset above 0, at a past time, or of kinds without document leaves this list out.\n\n" +
      "On SEARCH_BUSY or SEARCH_TIMEOUT, continue without a search result. Do not retry or reword that search. " +
      "dispatch issue and dispatch ask run their own related-item checks.",
    arguments: (z) => ({
      query: z
        .string({
          min: 2,
          max: SEARCH_QUERY_MAX,
          maxHint: SEARCH_QUERY_HINT,
        })
        .describe(
          `Enter 2 to ${SEARCH_QUERY_MAX} characters. Start with the subject and problem. Quote a "phrase", write -excluded to exclude a word, or join alternatives with uppercase OR. Other spellings of or are ordinary words.`
        ),
      project: z.string().describe("Optional project key to search within.").optional(),
      kind: z
        .array(z.enum(SEARCH_KINDS), { min: 1, max: SEARCH_KINDS.length })
        .describe(`Kinds to search, any of ${SEARCH_KINDS.join(", ")}; every kind when absent.`)
        .optional(),
      limit: z
        .number({ int: true, min: 1, max: 50 })
        .describe("Maximum results, 1-50; default 20.")
        .optional(),
      offset: z
        .number({ int: true, min: 0 })
        .describe("Results to skip before the page; nonnegative integer; default 0.")
        .optional(),
      as_of: asOfArgument(
        z,
        "Search text as it stood then. Without OR, a keyword match must include all plain words. The count has no cap. Comments and documents match by keyword alone and have no block link from meaning search. Issues and asks can still match by meaning. AS_OF_SEARCH_NOT_FILLED gives no result for that time. Try again later, or use the earlier time Dispatch names if it answers your question."
      ),
    }),
    validation: {
      check: (value) => {
        const { project } = value as { readonly project?: unknown };
        return project === "" || projectKeyValidation.check(value);
      },
      message: projectKeyValidation.message,
    },
  } as const satisfies DispatchToolSpec;
}
