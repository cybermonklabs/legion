import { expect, test } from "bun:test";

import {
  GITHUB_REPOSITORY_NAME_PATTERN,
  GITHUB_REPOSITORY_NAMES,
  parseGitHubRepository,
} from "./github-repository-names";

test("the Go reader's repository name table is the same table", async () => {
  const path = new URL(
    "../../envoy/internal/dispatch/refs/testdata/github-repository-names.json",
    import.meta.url
  );
  expect(JSON.parse(await Bun.file(path).text())).toEqual([...GITHUB_REPOSITORY_NAMES]);
});

test("parseGitHubRepository answers each row's repository, and refuses each refused row", () => {
  expect(
    GITHUB_REPOSITORY_NAMES.map(({ value }) => ({
      value,
      repository: parseGitHubRepository(value) ?? null,
    }))
  ).toEqual([...GITHUB_REPOSITORY_NAMES]);
});

test("the pattern, as a browser compiles it, takes exactly the rows the rule takes", () => {
  const compiled = new RegExp(`^(?:${GITHUB_REPOSITORY_NAME_PATTERN})$`, "v");
  expect(
    GITHUB_REPOSITORY_NAMES.map(({ value }) => ({ value, takes: compiled.test(value) }))
  ).toEqual(
    GITHUB_REPOSITORY_NAMES.map(({ repository, value }) => ({ value, takes: repository !== null }))
  );
});
