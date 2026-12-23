export function withoutGitVariables(environment: NodeJS.ProcessEnv): Record<string, string> {
  return Object.fromEntries(
    Object.entries(environment).filter(
      (entry): entry is [string, string] => !entry[0].startsWith("GIT_") && entry[1] !== undefined
    )
  );
}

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
