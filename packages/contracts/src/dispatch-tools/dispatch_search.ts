import { SEARCH_BROADENED_NOTICE } from "../dispatch-api-constants";
import {
  SEARCH_KINDS,
  SEARCH_OWN_WINDOW_COMMENT_WINDOWS,
  SEARCH_OWN_WINDOW_DOCUMENT_WINDOWS,
  SEARCH_QUERY_MAX,
} from "../dispatch-tools-constants";
import {
  asOfArgument,
  type DispatchToolSpec,
  projectKeyValidation,
  SEARCH_KIND_DEPTH,
  SEARCH_QUERY_HINT,
  SEARCH_TOTAL_CAP,
} from "./shared";

export const dispatch_search = {
  name: "dispatch_search",
  order: 4300,
  example: { query: "astrolabe" },
  description:
    "Search every issue, document, comment, ask, and message for a keyword or phrase and get deep links. " +
    "Use it before creating an issue or a design document, and to find where a word was written. " +
    'Websearch syntax: "quoted phrase", -excluded, OR. Only OR in capitals is an operator: an or in any other case is an ordinary word. Use two or three words: the subject and what is wrong. Try two or three wordings. OR searches alternatives, for example "reviewer threads OR review comments". ' +
    "Any word of the query may match, and BM25 ranks the matches: an item scores higher for each word it holds, " +
    "most for a rare one. A query that writes a quoted phrase, an excluded word or OR matches what " +
    "Postgres's websearch_to_tsquery matches, so its other words are then required too. Where no item meets that, " +
    "the search drops those conditions and reads the query's words as plain words, so a keyword hit may hold an excluded word or the phrase's words apart, " +
    `and says so on a line of its own: "${SEARCH_BROADENED_NOTICE}" With that line, its hits are no proof that an item holds the phrase or lacks the word. ` +
    "Keyword matches and meaning matches are fused by rank into one list across every kind, " +
    "and an issue key searched alone lists that issue first. " +
    "A live search lists an issue directly above the highest-ranked of its own documents that match, " +
    "unless it already ranks higher, and, where the server turns that on, adds an issue that does not itself match there, unless the query " +
    "writes a quoted phrase, an excluded word or OR; where one or more of those documents are on the page, " +
    "the issue shows the matched passage of the highest-ranked of them on the page instead of its title. " +
    "An ask hit says whether it is answered: an answered one shows the latest answer, who gave it, " +
    "when, the options chosen and its text; a closed one says it was closed with no answer, or " +
    "shows the last answer it had. " +
    `The answer names how many items match: those that hold a word the query ranks by and meet its conditions, or, for a query that ranks by no word (the -ferry), those that meet its conditions, counted up to ${SEARCH_TOTAL_CAP}, with the reachable hits that count leaves out added, and a + after it where the count stopped at its cap; offset pages through the best ` +
    `${SEARCH_KIND_DEPTH} of each kind, so narrow the query or name a project to reach the rest. Paging is exact only while the ` +
    "corpus holds still: content added, changed, or removed between two offsets can shift rows " +
    "across a page boundary, so one hit can come back twice and another never. " +
    `kind narrows the search to the kinds it names (${SEARCH_KINDS.join(", ")}), which are then ` +
    "the only kinds ranked, counted and paged; with no kind named every kind is searched. " +
    "Issues, asks and messages are also found by meaning; until comments and documents have " +
    "vector indexes of their own, a live search finds them by keyword only. It takes the matched " +
    "comments and documents in keyword order, each kind apart, and, while a kind's windows fit in " +
    `its window budget (${SEARCH_OWN_WINDOW_DOCUMENT_WINDOWS} document windows, ` +
    `${SEARCH_OWN_WINDOW_COMMENT_WINDOWS} comment windows), ranks each with the meaning of ` +
    "its own windows and names its best block; the first of a kind that does not fit, and every " +
    "later one of the same kind, ranks on its words alone, so an oversized document stops no " +
    "comment's ranking. A search at a past time finds comments and documents by their words alone. " +
    "At that time, those hits have no own-window meaning score and no block_id. " +
    "A historical search of only comments, documents or both takes no meaning slot and makes no embedding call. " +
    "Its keyword answer has no degraded marker, even with no configured embedder. " +
    "Historical issues, asks and messages still match by words and meaning. " +
    "A search Dispatch could not run now fails with SEARCH_BUSY (overloaded) or SEARCH_TIMEOUT " +
    "(past its time limit), sent once: run no search again and write no new wording of it, and go " +
    "on without it, since dispatch issue and dispatch ask check for related items on their own.",
  arguments: (z) => ({
    query: z
      .string({
        min: 2,
        max: SEARCH_QUERY_MAX,
        maxHint: SEARCH_QUERY_HINT,
      })
      .describe(
        `Keyword, phrase, or websearch expression; 2 to ${SEARCH_QUERY_MAX} characters. Use two or three words: the subject and what is wrong. OR in capitals searches alternatives; an or in any other case is an ordinary word.`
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
      "It searches the text that each item had at that time, by statements of its own. Its keyword legs match what Postgres's websearch_to_tsquery matches, so a keyword hit holds every plain word of the query. The answer counts every match, with no cap and no +. Comments and documents match by words alone, without own-window meaning scores or block_id. Issues, asks and messages still match by words and meaning. Dispatch refuses a time that its keyword table does not reach yet (409 AS_OF_SEARCH_NOT_FILLED), and names the time that it reaches."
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
