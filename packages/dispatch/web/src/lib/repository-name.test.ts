import { expect, test } from "bun:test";
import {
  GITHUB_REPOSITORY_NAMES,
  parseGitHubRepository,
} from "@legion/contracts/github-repository-names";
import { repoParams, storedRepoParams } from "../api/paths";

const notOwnerRepo = "repository must be formatted as owner/repo";

function pathReadOf(
  params: (repo: string) => { owner: string; repo: string },
  value: string
): string | null {
  try {
    const { owner, repo } = params(value);
    const read = parseGitHubRepository(`${owner}/${repo}`);
    return read === undefined ? null : `${read.owner}/${read.name}`;
  } catch (error) {
    return error instanceof Error ? error.message : String(error);
  }
}

test("the path repoParams builds for each accepted row reads back as its repository, and each refused row throws", () => {
  expect(
    Object.fromEntries(
      GITHUB_REPOSITORY_NAMES.map(({ value }) => [value, pathReadOf(repoParams, value)])
    )
  ).toEqual(
    Object.fromEntries(
      GITHUB_REPOSITORY_NAMES.map(({ repository, value }) => [
        value,
        repository === null ? notOwnerRepo : `${repository.owner}/${repository.name}`,
      ])
    )
  );
});

test("the path storedRepoParams builds for each accepted row's stored name reads back as that name, and a value that is no stored name throws", () => {
  const stored = GITHUB_REPOSITORY_NAMES.flatMap(({ repository }) =>
    repository === null ? [] : [`${repository.owner}/${repository.name}`]
  );
  expect(
    Object.fromEntries(stored.map((name) => [name, pathReadOf(storedRepoParams, name)]))
  ).toEqual(Object.fromEntries(stored.map((name) => [name, name])));
  const notStored = ["owner/X", "Owner/x", "a/b/c", "owner", "", "owner/.git"];
  expect(
    Object.fromEntries(notStored.map((value) => [value, pathReadOf(storedRepoParams, value)]))
  ).toEqual(Object.fromEntries(notStored.map((value) => [value, notOwnerRepo])));
});
