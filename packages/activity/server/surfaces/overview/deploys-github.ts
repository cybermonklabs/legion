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
/** The files one commit answer carries; a merge with more needs its next page. */
const filesPerPage = 300;
/** The pages one merge's changed paths are read from; more than this leaves them not known. */
const pagesPerCommit = 4;

async function call<T>(
  url: string,
  token: () => Promise<string>,
  schema: z.ZodType<T>,
  signal: AbortSignal
): Promise<T> {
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
  return schema.parse(await response.json());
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
      if (answer.truncated)
        throw new Error(`The tree of ${repository} at ${commit.slice(0, 12)} is truncated.`);
      return answer.tree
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
    async changedPaths(repository, commit, signal) {
      const paths: string[] = [];
      for (let page = 1; page <= pagesPerCommit; page++) {
        const answer = await call(
          `${api}/repos/${repository}/commits/${commit}?per_page=${filesPerPage}&page=${page}`,
          token,
          commitAnswer,
          signal
        );
        for (const file of answer.files) {
          paths.push(file.filename);
          if (file.previous_filename) paths.push(file.previous_filename);
        }
        if (answer.files.length < filesPerPage) return paths;
      }
      // A merge with more files than these pages hold would give an incomplete set of programs.
      return null;
    },
  };
}
