import type { SearchResult } from "@legion/contracts/dispatch-api-v2";

import { searchResponse } from "../../../web/src/__tests__/search-fixture";
import { getEndpoint, singleQuery, UnmodelledQuery } from "../endpoint";
import type { Issue, World } from "../world";
import { repliesOf } from "./threads";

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
    ...world.threads.flatMap((thread) => [
      held(thread.issue, [thread.question, ...thread.options], {
        ask: { state: thread.answer === null ? "open" : "answered" },
        href: `/issues/${thread.issue.key}/asks/${thread.id}`,
        id: thread.id,
        kind: "ask",
        snippet: thread.question,
      }),
      ...repliesOf(world, thread).map((reply) =>
        held(thread.issue, [reply.body], {
          href: `/issues/${thread.issue.key}/comments/${reply.id}`,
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
    const found = heldTexts(world)
      .filter(({ words }) => typed.some((word) => words.includes(word)))
      .map(({ result }) => result);
    const answer = searchResponse(
      found,
      singleQuery(ask, "count") === "none" ? { reachable: null, total: null } : {}
    );
    return { ...answer, items: found.slice(0, answer.limit) };
  },
  ["count", "keywords_only", "number_project", "q"]
);
