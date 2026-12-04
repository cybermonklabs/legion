import { expect, test } from "bun:test";

import {
  GITHUB_REPOSITORY_NAME_PATTERN,
  GITHUB_REPOSITORY_NAMES,
  parseGitHubRepository,
} from "./github-repository-names";

test("the Go reader's repository name table is the same table", async () => {
  // `packages/envoy/internal/dispatch/refs` cannot import TypeScript, so its
  // TestSharedRepositoryNameTable reads a JSON copy. Regenerate it from here rather than editing
  // it, with the command `github-repository-names.ts` gives.
  const path = new URL(
    "../../envoy/internal/dispatch/refs/testdata/github-repository-names.json",
    import.meta.url
  );
  expect(JSON.parse(await Bun.file(path).text())).toEqual([...GITHUB_REPOSITORY_NAMES]);
});

// A table with no row on one side proves nothing about that side of the rule: every check below
// would pass over it, so it is reported as unknown rather than as a pass.
test("the table holds a value the rule takes and a value it refuses", () => {
  const accepted = GITHUB_REPOSITORY_NAMES.filter((row) => row.repository !== null).length;
  const refused = GITHUB_REPOSITORY_NAMES.length - accepted;
  expect(accepted, "UNKNOWN: the table holds no value the rule takes").toBeGreaterThan(0);
  expect(refused, "UNKNOWN: the table holds no value the rule refuses").toBeGreaterThan(0);
});

test("the table holds each value the rule was written for, with its answer", () => {
  const answers = new Map(GITHUB_REPOSITORY_NAMES.map((row) => [row.value, row.repository]));
  expect(
    ["-owner/name", "owner/.", "owner/..", "Owner/Repo.git", "a/b/c"].map((value) => [
      value,
      answers.get(value),
    ])
  ).toEqual([
    ["-owner/name", null],
    ["owner/.", null],
    ["owner/..", null],
    ["Owner/Repo.git", { owner: "owner", name: "repo" }],
    ["a/b/c", null],
  ]);
  // One row a value: a second would leave a reader not knowing which answer holds.
  expect(answers.size).toBe(GITHUB_REPOSITORY_NAMES.length);
});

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
