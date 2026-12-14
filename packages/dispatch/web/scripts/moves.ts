import { existsSync } from "node:fs";
import { join } from "node:path";
import { withoutGitVariables } from "./census/git";

const REGISTRY = "tools/moves/registry/";

function spawnGit(root: string, args: readonly string[]) {
  return Bun.spawnSync(["git", ...args], {
    cwd: root,
    env: withoutGitVariables(process.env),
    stdout: "pipe",
    stderr: "pipe",
  });
}

function gitOutput(args: readonly string[], result: Bun.SyncSubprocess<"pipe", "pipe">): string {
  if (result.success) return result.stdout.toString();
  throw new Error(
    `git ${args.join(" ")} exited ${result.exitCode}: ${result.stderr.toString().trim()}`
  );
}

function git(root: string, args: readonly string[]): string {
  return gitOutput(args, spawnGit(root, args));
}

function gitRef(root: string, args: readonly string[]): string | undefined {
  const result = spawnGit(root, args);
  return result.exitCode === 1 ? undefined : gitOutput(args, result).trim();
}

/** The directories that the head adds under the registry, each with a tracked path on disk. */
export function movesOf(root: string, base: string): string[] {
  const atBase = new Set(
    git(root, ["ls-tree", "-z", "-d", "--name-only", base, "--", REGISTRY]).split("\0")
  );
  const added = new Set<string>();
  for (const path of git(root, ["ls-files", "-z", "--cached", "--", REGISTRY]).split("\0")) {
    const slash = path.indexOf("/", REGISTRY.length);
    if (!path.startsWith(REGISTRY) || slash === -1) continue;
    const directory = path.slice(0, slash);
    if (!atBase.has(directory) && !added.has(directory) && existsSync(join(root, path))) {
      added.add(directory);
    }
  }
  return [...added].sort();
}

/** Resolve an explicit base, or the common ancestor with origin/main if both commits exist. */
export function resolveMoveBase(root: string, ref?: string): string | undefined {
  const commit = gitRef(root, [
    "rev-parse",
    "--verify",
    "--quiet",
    "--end-of-options",
    `${ref ?? "origin/main"}^{commit}`,
  ]);
  if (ref !== undefined || commit === undefined) return commit;
  const head = gitRef(root, ["rev-parse", "--verify", "--quiet", "HEAD^{commit}"]);
  return head === undefined ? undefined : gitRef(root, ["merge-base", head, commit]);
}
