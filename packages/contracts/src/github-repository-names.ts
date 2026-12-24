export interface GitHubRepository {
  readonly owner: string;
  readonly name: string;
}

export interface GitHubRepositoryNameRow {
  readonly value: string;
  readonly repository: GitHubRepository | null;
}

export const GITHUB_REPOSITORY_NAME_PATTERN =
  "[A-Za-z0-9][A-Za-z0-9_\\-]{0,38}/(?!\\.{0,2}(?:\\.[Gg][Ii][Tt]){0,2}$)(?=[A-Za-z0-9._\\-]{1,100}(?:\\.[Gg][Ii][Tt])?$)[A-Za-z0-9._\\-]+";

const WHOLE_NAME = new RegExp(`^(?:${GITHUB_REPOSITORY_NAME_PATTERN})$`, "v");

export function parseGitHubRepository(value: string): GitHubRepository | undefined {
  if (!WHOLE_NAME.test(value)) {
    return undefined;
  }
  const slash = value.indexOf("/");
  const name = value.slice(slash + 1).toLowerCase();
  return {
    owner: value.slice(0, slash).toLowerCase(),
    name: name.endsWith(".git") ? name.slice(0, -".git".length) : name,
  };
}

export const GITHUB_REPOSITORY_NAMES: readonly GitHubRepositoryNameRow[] = [
  { value: "owner/name", repository: { owner: "owner", name: "name" } },
  { value: "Owner/Repo.git", repository: { owner: "owner", name: "repo" } },
  { value: "owner/Repo.GIT", repository: { owner: "owner", name: "repo" } },
  { value: "owner/.github", repository: { owner: "owner", name: ".github" } },
  { value: `${"a".repeat(39)}/x`, repository: { owner: "a".repeat(39), name: "x" } },
  { value: `${"a".repeat(40)}/x`, repository: null },
  { value: "hello--world/x", repository: { owner: "hello--world", name: "x" } },
  { value: "ArtOfCode-/x", repository: { owner: "artofcode-", name: "x" } },
  { value: "mona-cat_octo/x", repository: { owner: "mona-cat_octo", name: "x" } },
  { value: "-owner/name", repository: null },
  { value: "_owner/x", repository: null },
  { value: "ow.ner/x", repository: null },
  { value: `owner/${"a".repeat(100)}`, repository: { owner: "owner", name: "a".repeat(100) } },
  { value: `owner/${"a".repeat(101)}`, repository: null },
  { value: `owner/${"a".repeat(100)}.git`, repository: { owner: "owner", name: "a".repeat(100) } },
  { value: `owner/${"a".repeat(101)}.git`, repository: null },
  { value: "owner/.", repository: null },
  { value: "owner/..", repository: null },
  { value: "owner/.git", repository: null },
  { value: "owner/.GIT", repository: null },
  { value: "owner/..git", repository: null },
  { value: "owner/...git", repository: null },
  { value: "owner/.git.git", repository: null },
  { value: "owner/..git.git", repository: null },
  { value: "owner/...git.git", repository: null },
  { value: "owner/x.git.git", repository: { owner: "owner", name: "x.git" } },
  { value: "owner/...", repository: { owner: "owner", name: "..." } },
  { value: "owner/-", repository: { owner: "owner", name: "-" } },
  { value: "a/b/c", repository: null },
  { value: "owner", repository: null },
  { value: "/name", repository: null },
  { value: "owner/", repository: null },
  { value: "", repository: null },
  { value: "owner/na me", repository: null },
  { value: " owner/name", repository: null },
  { value: "owner/name#1", repository: null },
  { value: "owner/né", repository: null },
];
