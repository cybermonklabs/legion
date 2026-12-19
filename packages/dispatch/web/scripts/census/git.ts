/** How the census runner, the tracked-file lists, the move registry and `ratchets` run git: with
 *  none of this process's `GIT_*` variables, reading each pipe to its end. */

/** `environment` without a `GIT_*` name. A pod hands every process its own (`GIT_CONFIG_*`), and
 *  a `GIT_DIR` or `GIT_LITERAL_PATHSPECS` would outrank the working directory or the pathspecs,
 *  so without them git reads the repository it stands in and lists what the pathspecs say. */
export function withoutGitVariables(environment: NodeJS.ProcessEnv): Record<string, string> {
  return Object.fromEntries(
    Object.entries(environment).filter(
      (entry): entry is [string, string] => !entry[0].startsWith("GIT_") && entry[1] !== undefined
    )
  );
}

/** Runs `git <args>` in `cwd` and answers its stdout, or throws with its exit status and stderr
 *  where it exits with a status `accepted` does not hold. Both pipes are read as they fill, so an
 *  output of any size comes back whole: the whole repository's `git ls-files -z` overflows the
 *  default `maxBuffer` of `execFileSync`. */
export async function git(
  args: readonly string[],
  cwd: string,
  accepted: readonly number[] = [0]
): Promise<string> {
  const child = Bun.spawn(["git", ...args], {
    cwd,
    env: withoutGitVariables(process.env),
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  if (!accepted.includes(code)) {
    throw new Error(`git ${args.join(" ")} exited ${code}: ${stderr.trim()}`);
  }
  return stdout;
}
