import { expect, test } from "bun:test";

import type { SearchOwner, SearchResult } from "@legion/contracts/dispatch-api-v2";
import {
  firstHighlightTerm,
  groupResults,
  kindLabel,
  optionId,
  searchResultProse,
  stepActive,
} from "./search-model";

type IssueOwner = SearchOwner & { kind: "issue" };

function result(
  id: string,
  owner: IssueOwner,
  kind: SearchResult["kind"] = "document"
): SearchResult {
  return {
    href: `/issues/${owner.key}`,
    id,
    kind,
    owner,
    rank: 1,
    snippet: "result",
  };
}

test("groups results by their first ranked owner while preserving server result order", () => {
  const legionTwo: IssueOwner = {
    key: "LEGION-2",
    kind: "issue",
    status: "done",
    title: "First issue",
  };
  const legionThree: IssueOwner = {
    key: "LEGION-3",
    kind: "issue",
    status: "todo",
    title: "Second issue",
  };
  const results = [
    result("document-2", legionTwo),
    result("comment-3", legionThree, "comment"),
    result("comment-2", legionTwo, "comment"),
  ];
  expect(groupResults(results)).toEqual([
    { owner: legionTwo, results: [results[0], results[2]] },
    { owner: legionThree, results: [results[1]] },
  ]);
});

test("uses the first positive websearch term for document highlighting", () => {
  expect(firstHighlightTerm('"merge queue" -daemon')).toBe("merge");
  expect(firstHighlightTerm("-daemon OR astrolabe")).toBe("astrolabe");
  expect(firstHighlightTerm("-only")).toBeUndefined();
});

test("wraps active result navigation at either end of the result list", () => {
  expect(stepActive(0, -1, 3)).toBe(2);
  expect(stepActive(2, 1, 3)).toBe(0);
  expect(stepActive(0, 1, 0)).toBe(0);
});

test("labels result kinds and creates stable option IDs", () => {
  const document = result("document-2", {
    key: "LEGION-2",
    kind: "issue",
    status: "todo",
    title: "Issue",
  });

  expect(kindLabel("document")).toBe("doc");
  expect(kindLabel("comment")).toBe("comment");
  expect(kindLabel("handoff")).toBe("handoff");
  expect(optionId(document)).toBe("search-option-document-document-2");
});

test("a hit's prose names the record its text comes from", () => {
  const owner: IssueOwner = { key: "LEGION-2", kind: "issue", status: "todo", title: "Issue" };
  const message: SearchResult = {
    ...result("message-1", owner, "message"),
    author: { id: "session-1", kind: "session" },
    snippet: "the <mark>astrolabe</mark>",
  };
  expect(searchResultProse(message)).toMatchObject({
    markdown: "the astrolabe",
    source: { authorKind: "session", id: "message-1", issue: "LEGION-2", kind: "message" },
  });
  const documentComment: SearchResult = {
    href: "/projects/LEGION/artifacts/plan",
    id: "comment-1",
    kind: "comment",
    owner: { artifact_id: "artifact-1", kind: "document", name: "plan.md" },
    question_document: "document-1",
    rank: 1,
    snippet: "result",
  };
  expect(searchResultProse(documentComment).source).toEqual({
    document: "document-1",
    id: "comment-1",
    issue: undefined,
    kind: "comment",
  });
  expect(searchResultProse(result("document-1", owner)).source).toBeUndefined();
});
