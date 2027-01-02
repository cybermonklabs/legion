import type { SearchResult } from "@legion/contracts/dispatch-api-v2";

import { longFilesResponse, searchResponse } from "../../../web/src/__tests__/search-fixture";
import { getEndpoint, singleQuery, UnmodelledQuery } from "../endpoint";
import type { Issue, World } from "../world";

interface Held {
  readonly result: SearchResult;
  readonly words: readonly string[];
}

function wordsOf(text: string): string[] {
  return text
    .toLowerCase()
    .split(/[^\p{L}\p{N}]+/u)
    .filter(Boolean);
}

function held(
  issue: Issue,
  texts: readonly string[],
  fields: Omit<SearchResult, "owner" | "rank">
): Held {
  return {
    result: {
      ...fields,
      owner: { key: issue.key, kind: "issue", status: "triage", title: issue.title },
      rank: 0,
    },
    words: texts.flatMap(wordsOf),
  };
}

function heldTexts(world: World): Held[] {
  const issues = [...new Map(world.threads.map(({ issue }) => [issue.key, issue])).values()];
  return [
    ...issues.map((issue) =>
      held(issue, [issue.title], {
        href: `/issues/${issue.key}`,
        id: issue.key,
        kind: "issue",
        snippet: issue.title,
      })
    ),
    ...world.threads.flatMap(({ answer, id, issue, options, question, replies }) => [
      held(issue, [question, ...options], {
        ask: { state: answer === null ? "open" : "answered" },
        href: `/issues/${issue.key}/asks/${id}`,
        id,
        kind: "ask",
        snippet: question,
      }),
      ...replies.map((reply) =>
        held(issue, [reply.body], {
          href: `/issues/${issue.key}/comments/${reply.id}`,
          id: reply.id,
          kind: "comment",
          snippet: reply.body,
        })
      ),
    ]),
  ];
}

export const searchResults = getEndpoint(
  "/api/v2/search-results",
  (world, ask) => {
    const q = singleQuery(ask, "q") ?? "";
    if (!/^[\p{L}\s.,;:!?]*$/u.test(q) || /\bOR\b/u.test(q)) {
      throw new UnmodelledQuery("a search of anything but plain words is not modelled");
    }
    const typed = wordsOf(q);
    return searchResponse(
      heldTexts(world)
        .filter(({ words }) => typed.some((word) => words.includes(word)))
        .map(({ result }) => result)
    );
  },
  ["keywords_only", "number_project", "q"]
);

export const longFileSearchResults = getEndpoint(
  "/api/v2/long-file-search-results",
  () => longFilesResponse(),
  ["author", "from", "offset", "project", "q", "status"]
);
