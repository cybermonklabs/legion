import { expect, test } from "bun:test";

import {
  GITHUB_REPOSITORY_NAME_PATTERN,
  GITHUB_REPOSITORY_NAMES,
  parseGitHubRepository,
} from "./github-repository-names";

test("parseGitHubRepository answers each row's repository, and refuses each refused row", () => {
  expect(
    GITHUB_REPOSITORY_NAMES.map(({ value }) => ({
      value,
      repository: parseGitHubRepository(value) ?? null,
    }))
  ).toEqual([...GITHUB_REPOSITORY_NAMES]);
});

// A browser compiles a box's `pattern` as `^(?:…)$` with the `v` flag, and ignores one it cannot
// compile, so the pattern is compiled here as a browser compiles it.
test("the pattern, as a browser compiles it, takes exactly the rows the rule takes", () => {
  const compiled = new RegExp(`^(?:${GITHUB_REPOSITORY_NAME_PATTERN})$`, "v");
  expect(
    GITHUB_REPOSITORY_NAMES.map(({ value }) => ({ value, takes: compiled.test(value) }))
  ).toEqual(
    GITHUB_REPOSITORY_NAMES.map(({ repository, value }) => ({ value, takes: repository !== null }))
  );
});
