import { afterEach, expect, setSystemTime, test } from "bun:test";
import {
  GITHUB_SNIPPET_REPOSITORY_ID_HEADER,
  GITHUB_SNIPPET_VALIDITY_MS_HEADER,
  readGitHubSnippetMetadata,
} from "@legion/contracts/dispatch-api-limits";

import { createApiClient } from "./client";

afterEach(() => setSystemTime());

test("snippet authority expires from request start rather than response arrival", async () => {
  const startedAt = 1_800_000_000_000;
  setSystemTime(startedAt);
  const headers = new Headers({
    [GITHUB_SNIPPET_REPOSITORY_ID_HEADER]: "3130",
    [GITHUB_SNIPPET_VALIDITY_MS_HEADER]: "1000",
  });
  const snippet = { commit: "a".repeat(40), path: "main.go", lines: ["package main"] };
  const asked: string[] = [];
  const api = createApiClient(async (input) => {
    asked.push(input.toString());
    setSystemTime(startedAt + 900);
    return Response.json({ snippet }, { headers });
  });
  const answer = await api.getGitHubSnippet({
    blob: "main/main.go",
    from: 1,
    repo: "acme/widgets",
  });
  expect(asked).toEqual(["/api/v2/snippets?blob=main%2Fmain.go&from=1&repo=acme%2Fwidgets"]);
  expect(answer).toEqual({
    snippet,
    metadata: { repositoryId: "3130", deadline: startedAt + 1000 },
  });
  expect(readGitHubSnippetMetadata(headers, startedAt, startedAt + 999)).not.toBeNull();
  expect(readGitHubSnippetMetadata(headers, startedAt, startedAt + 1000)).toBeNull();
  expect(readGitHubSnippetMetadata(headers, startedAt, startedAt + 1001)).toBeNull();
  setSystemTime(startedAt);
  const late = createApiClient(async () => {
    setSystemTime(startedAt + 1001);
    return Response.json({ snippet }, { headers });
  });
  expect(
    (
      await late.getGitHubSnippet({
        blob: "main/main.go",
        from: 1,
        repo: "acme/widgets",
      })
    ).metadata
  ).toBeNull();
});

test("missing, non-decimal, unsafe and spent snippet headers grant no reusable authority", () => {
  const valid = {
    [GITHUB_SNIPPET_REPOSITORY_ID_HEADER]: "3130",
    [GITHUB_SNIPPET_VALIDITY_MS_HEADER]: "1000",
  };
  for (const value of [null, "", "-1", "+1", "1.5", "1e3", "0", "9007199254740992"]) {
    const headers = new Headers(valid);
    if (value === null) headers.delete(GITHUB_SNIPPET_VALIDITY_MS_HEADER);
    else headers.set(GITHUB_SNIPPET_VALIDITY_MS_HEADER, value);
    expect(readGitHubSnippetMetadata(headers, 1000, 1001)).toBeNull();
  }
  for (const value of [null, "", "0", "-1", "1.5", "abc"]) {
    const headers = new Headers(valid);
    if (value === null) headers.delete(GITHUB_SNIPPET_REPOSITORY_ID_HEADER);
    else headers.set(GITHUB_SNIPPET_REPOSITORY_ID_HEADER, value);
    expect(readGitHubSnippetMetadata(headers, 1000, 1001)).toBeNull();
  }
});
