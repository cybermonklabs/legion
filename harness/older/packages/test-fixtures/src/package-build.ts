import { posix } from "node:path";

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
