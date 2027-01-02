import type { SearchResult } from "@legion/contracts/dispatch-api-v2";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";

import { searchResponse } from "../../../web/src/__tests__/search-fixture";
import { answers, type Endpoint, refusal, singleQuery, UnmodelledQuery } from "../endpoint";
import { stateOf } from "../issue-state";
import { type Issue, issuesOf, type World } from "../world";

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
  fields: Omit<SearchResult, "owner" | "rank">,
  status: Issue["status"] = "triage"
): Held {
  return {
    result: {
      ...fields,
      owner: { key: issue.key, kind: "issue", status, title: issue.title },
      rank: 0,
    },
    words: texts.flatMap(wordsOf),
  };
}

function issueHit(issue: Issue, status?: Issue["status"]): Held {
  return held(
    issue,
    [issue.title],
    { href: `/issues/${issue.key}`, id: issue.key, kind: "issue", snippet: issue.title },
    status
  );
}

function exactIssueKey(query: string): string | undefined {
  const match = /^([A-Za-z0-9]+)[- \t\n\f\r]+([0-9]{1,9})$/u.exec(query.trim());
  const project = match?.[1]?.toUpperCase();
  const number = Number(match?.[2]);
  if (project !== undefined && PROJECT_KEY_PATTERN.test(project) && number > 0) {
    return `${project}-${number}`;
  }
  return undefined;
}

function heldTexts(world: World): Held[] {
  const issues = [...new Map(world.threads.map(({ issue }) => [issue.key, issue])).values()];
  return [
    ...issues.map((issue) => issueHit(issue)),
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

export const searchResults: Endpoint = {
  answer: (world, ask) => {
    const q = singleQuery(ask, "q") ?? "";
    const key = exactIssueKey(q);
    if (key !== undefined) {
      const keywords = singleQuery(ask, "keywords_only");
      const numberProject = singleQuery(ask, "number_project")?.trim();
      if (keywords !== undefined && keywords !== "true" && keywords !== "false") {
        throw new UnmodelledQuery("keywords_only must be true or false");
      }
      if (numberProject && !PROJECT_KEY_PATTERN.test(numberProject)) {
        return refusal("INVALID_NUMBER_PROJECT", "number_project must name a project key", 400);
      }
      const issue = issuesOf(world).find((known) => known.key === key);
      const items =
        issue === undefined ? [] : [issueHit(issue, stateOf(world, issue).status).result];
      return answers(searchResponse(items));
    }
    if (!/^[\p{L}\s.,;:!?]*$/u.test(q) || /\bOR\b/u.test(q)) {
      throw new UnmodelledQuery("a search of anything but plain words is not modelled");
    }
    const typed = wordsOf(q);
    const items = heldTexts(world)
      .filter(({ words }) => typed.some((word) => words.includes(word)))
      .map(({ result }) => result);
    return answers(searchResponse(items));
  },
  method: "GET",
  path: "/api/v2/search-results",
  queries: ["keywords_only", "number_project", "q"],
};
