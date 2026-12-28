import { expect, test } from "bun:test";
import { mkdtemp, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";

// c-prototype as a command, apart from perf/c-prototype.test.ts, whose page DOM takes the place of
// Bun's fetch, Request and Response that the stand-in server here needs.

/**
 * Runs c-prototype against a stand-in preview of its own that notes each request it gets. Its page
 * links no stylesheet, and it answers no DevTools address, so a run that reaches its browser stops
 * there. The child's environment has no ACTIVITY_EXPERIMENT but the one `env` gives.
 */
async function cPrototype(args: readonly string[], env: { ACTIVITY_EXPERIMENT?: string } = {}) {
  const requests: string[] = [];
  const preview = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch(request) {
      const { pathname } = new URL(request.url);
      requests.push(pathname);
      if (pathname === "/experiment") return new Response("<!doctype html><title>Stand-in</title>");
      return new Response("not here", { status: 404 });
    },
  });
  const out = await mkdtemp(join(tmpdir(), "c-prototype-cli-"));
  try {
    const { ACTIVITY_EXPERIMENT: _inherited, ...inherited } = process.env;
    const origin = `http://127.0.0.1:${preview.port}`;
    const child = Bun.spawn(
      [
        process.execPath,
        join(import.meta.dir, "c-prototype.ts"),
        origin,
        ...args.map((arg) => arg.replace("<out>", out).replace("<origin>", origin)),
      ],
      { stdout: "pipe", stderr: "pipe", env: { ...inherited, ...env } }
    );
    const [exitCode, stderr] = await Promise.all([child.exited, new Response(child.stderr).text()]);
    return { exitCode, stderr, requests };
  } finally {
    preview.stop(true);
    await rm(out, { recursive: true, force: true });
  }
}

// Each run starts a bun process that loads Vite, which on a loaded machine takes seconds.
const runTimeoutMs = 30_000;

// The controls: the stylesheet check alone needs no experiment, and the pictures with one reach the
// browser. So a run with no request was stopped before it read the page.
test.concurrent.each([
  { name: "the stylesheet check, which needs none", args: [], env: {}, reached: ["/experiment"] },
  {
    name: "pictures of the experiment ACTIVITY_EXPERIMENT names",
    args: ["--pictures", "<out>", "--cdp", "<origin>"],
    env: { ACTIVITY_EXPERIMENT: "made-up-env-experiment" },
    reached: ["/experiment", "/json/version"],
  },
  {
    name: "pictures of the experiment --experiment names",
    args: ["--pictures", "<out>", "--cdp", "<origin>", "--experiment", "made-up-flag-experiment"],
    env: {},
    reached: ["/experiment", "/json/version"],
  },
])(
  "c-prototype runs $name",
  async ({ args, env, reached }) => {
    const run = await cPrototype(args, env);
    expect(run.requests).toEqual([...reached]);
    // The stand-in page links no stylesheet, so no run passes.
    expect(run.exitCode).not.toBe(0);
  },
  runTimeoutMs
);

test(
  "c-prototype --pictures with no experiment stops before it sends a request, and names both ways to give one",
  async () => {
    const run = await cPrototype(["--pictures", "<out>", "--cdp", "<origin>"]);
    expect(run.requests).toEqual([]);
    expect(run.exitCode).not.toBe(0);
    expect(run.stderr).toContain("--experiment");
    expect(run.stderr).toContain("ACTIVITY_EXPERIMENT");
  },
  runTimeoutMs
);
