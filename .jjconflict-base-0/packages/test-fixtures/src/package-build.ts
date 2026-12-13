import { posix } from "node:path";

// A package's build scripts, run as a test runs them: into a directory the test owns, never the
// package's own `dist/`, so a test reads what the script writes and nothing an earlier build left.
// packages/contracts' entry-point test and the dashboard's test of the contracts subpaths it
// imports both read a build this way.

export async function buildInto(
  packageDir: string,
  script: string,
  out: string
): Promise<string[]> {
  const spawned = Bun.spawn(["bun", "run", script, "--outdir", out], {
    cwd: packageDir,
    stderr: "pipe",
    stdout: "ignore",
  });
  const [stderr, exitCode] = await Promise.all([
    new Response(spawned.stderr).text(),
    spawned.exited,
  ]);
  if (exitCode !== 0) throw new Error(`bun run ${script} exited ${exitCode}: ${stderr}`);
  return [...new Bun.Glob("**/*").scanSync({ cwd: out, onlyFiles: true })].sort();
}

export function underDist(path: string): string {
  const inside = posix.relative("dist", path);
  if (inside.startsWith("..")) throw new Error(`${path} is not under dist/`);
  return inside;
}
