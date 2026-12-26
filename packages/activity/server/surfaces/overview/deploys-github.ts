import { z } from "zod";
import type { RepositoryReader } from "./deploys";

/**
 * The repository reads the production rule needs that a treeless mirror cannot answer: a merge's
 * changed paths, and the folders holding a Pulumi program at a deploy's commit.
 * The mirror is cloned with `--filter=tree:0`, so no commit of it has a tree: a local diff would
 * fetch one tree for each merge, which `GIT_NO_LAZY_FETCH=1` refuses. These reads go to GitHub
 * instead, with the same token the mirror's fetch uses, and the step keeps each answer by commit.
 */
const treeEntry = z.object({ path: z.string(), type: z.string() });
const treeAnswer = z.object({ tree: z.array(treeEntry), truncated: z.boolean().optional() });
const commitAnswer = z.object({
  files: z.array(z.object({ filename: z.string(), previous_filename: z.string().optional() })),
});

/** The file every Pulumi program's folder holds. */
const programFile = "Pulumi.yaml";
/**
 * The single-commit endpoint returns at most this many files, and gives no `Link` to more: a
 * commit that changed more than this is truncated, so a full page with no next is not trusted.
 */
const filesPerPage = 300;
/** The pages one merge's changed paths are read from; a merge with more is left not known. */
const pagesPerCommit = 20;

/** The `rel="next"` URL of a GitHub `Link` header, or null when the page is the last. */
export function nextPage(link: string | null): string | null {
  for (const part of link?.split(",") ?? []) {
    const match = /^\s*<([^>]+)>\s*;\s*rel="next"\s*$/.exec(part);
    if (match?.[1]) return match[1];
  }
  return null;
}

async function call<T>(
  url: string,
  token: () => Promise<string>,
  schema: z.ZodType<T>,
  signal: AbortSignal
): Promise<{ value: T; next: string | null }> {
  signal.throwIfAborted();
  const response = await fetch(url, {
    headers: {
      Accept: "application/vnd.github+json",
      Authorization: `Bearer ${await token()}`,
      "X-GitHub-Api-Version": "2022-11-28",
    },
    signal,
    redirect: "error",
  });
  if (!response.ok) {
    await response.body?.cancel();
    throw new Error(`GitHub answered ${response.status} for ${new URL(url).pathname}.`);
  }
  return {
    value: schema.parse(await response.json()),
    next: nextPage(response.headers.get("Link")),
  };
}

/**
 * Reads the repository through GitHub's API. `token` is read at each call, so a rotated token
 * needs no restart, as Change effect's git runner does.
 */
export function githubRepository(
  token: () => Promise<string>,
  api = "https://api.github.com"
): RepositoryReader {
  return {
    async programFolders(repository, commit, signal) {
      const answer = await call(
        `${api}/repos/${repository}/git/trees/${commit}?recursive=1`,
        token,
        treeAnswer,
        signal
      );
      if (answer.value.truncated)
        throw new Error(`The tree of ${repository} at ${commit.slice(0, 12)} is truncated.`);
      return answer.value.tree
        .filter(
          (entry) =>
            entry.type === "blob" &&
            (entry.path === programFile || entry.path.endsWith(`/${programFile}`))
        )
        .map((entry) =>
          entry.path.slice(0, Math.max(0, entry.path.length - programFile.length - 1))
        )
        .filter((folder) => folder !== "");
    },
    /**
     * Every path the merge changed. GitHub's single-commit endpoint caps its `files` at 300 and
     * offers no `Link` beyond that, so a full page with no next page may be truncated: the read
     * then returns null and the merge stays not known, rather than caching a short answer for ever.
     * When a `Link` header does offer more pages, they are followed to the last.
     */
    async changedPaths(repository, commit, signal) {
      const paths: string[] = [];
      let url = `${api}/repos/${repository}/commits/${commit}?per_page=${filesPerPage}`;
      for (let page = 1; page <= pagesPerCommit; page++) {
        const answer = await call(url, token, commitAnswer, signal);
        for (const file of answer.value.files) {
          paths.push(file.filename);
          if (file.previous_filename) paths.push(file.previous_filename);
        }
        if (answer.next !== null) {
          url = answer.next;
          continue;
        }
        // A full last page with no next may be the endpoint's 300-file cap hiding the rest.
        return answer.value.files.length >= filesPerPage ? null : paths;
      }
      // More pages than the bound: the set would be incomplete.
      return null;
    },
  };
}
