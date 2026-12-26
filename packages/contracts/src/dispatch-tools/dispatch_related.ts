import { ISSUE_TITLE_MAX } from "../dispatch-api-constants";
import {
  SEARCH_OWN_WINDOW_COMMENT_WINDOWS,
  SEARCH_OWN_WINDOW_DOCUMENT_WINDOWS,
} from "../dispatch-tools-constants";
import { type DispatchToolSpec, projectKeyValidation } from "./shared";

export const dispatch_related = {
  name: "dispatch_related",
  order: 4400,
  example: { project: "CORE", title: "Retry failed webhook deliveries" },
  description:
    "Run the related-item check that dispatch issue, dispatch ask and a new ask block in " +
    "dispatch doc-edit run on their own write, and write nothing: it lists the three items of " +
    "one project most like a title and a text (at most one per issue or document, open ones " +
    "first), each ask with whether it is answered. Use it to check a draft before filing it. " +
    "It calls the POST form of the related route, which is the form that also lists the " +
    "answered asks of other projects: at most two answered questions of another project, " +
    "each with its state, a link to the ask and its project, ranked by meaning alone " +
    "and claiming nothing about whether they answer your question. The GET form of that " +
    "route, which the dashboard's new-issue dialog calls, lists none of them. " +
    "It searches by meaning and by the text's rarest words, and says how it searched; until " +
    "comments and documents have vector indexes of their own it finds them by their words only. " +
    "It takes the matched comments and documents in keyword order, each kind apart, and, while a " +
    `kind's windows fit in its window budget (${SEARCH_OWN_WINDOW_DOCUMENT_WINDOWS} document ` +
    `windows, ${SEARCH_OWN_WINDOW_COMMENT_WINDOWS} comment windows), ranks each ` +
    "with the meaning of its own windows; the first of a kind that does not fit, and every later one " +
    "of the same kind, ranks on its words alone, so an oversized document stops no comment's ranking. " +
    "When meaning search cannot run it searches by keywords only and says why. When it could not " +
    "search at all it says why and names the dispatch search to run instead. exclude_issues " +
    "leaves each named issue's own items out of the results, at most 50 of them, so a draft " +
    "under a parent can leave out that parent and its children without changing how rare the " +
    "text's words are; keywords_only skips meaning search.",
  arguments: (z) => ({
    project: z.string().describe("Project key to search within, such as CORE."),
    title: z
      .string({ max: ISSUE_TITLE_MAX })
      .describe("Optional title to check, as an issue title; at most 1,000 characters.")
      .optional(),
    text: z
      .string()
      .describe("Optional text to check, such as a draft spec or a question.")
      .optional(),
    exclude_issues: z
      .array(z.string())
      .describe(
        "Optional issue keys in the project whose own items are left out of the results; at most 50."
      )
      .optional(),
    keywords_only: z
      .boolean()
      .describe("Search by keywords only, skipping meaning search.")
      .optional(),
  }),
  validation: projectKeyValidation,
} as const satisfies DispatchToolSpec;
