import { expect, test } from "bun:test";
import { join } from "node:path";

/**
 * Runs c-speed against a stand-in preview of its own that notes each request it gets: c-speed
 * must refuse a bad argument before it sends any. The stand-in lists two experiments, and answers
 * no DevTools address, so a run that reaches its browser stops there. The child's environment has
 * no ACTIVITY_EXPERIMENT but the one `env` gives.
 */
async function cSpeed(args: readonly string[], env: { ACTIVITY_EXPERIMENT?: string } = {}) {
  const requests: string[] = [];
  const preview = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch(request) {
      const { pathname } = new URL(request.url);
      requests.push(pathname);
      if (pathname === "/api/experiment/list")
        return Response.json({
          experiments: [
            { id: "made-up-flag-experiment", sessions: 11 },
            { id: "made-up-env-experiment", sessions: 7 },
          ],
        });
      if (pathname === "/api/preview") return Response.json({ revision: "served-revision" });
      return new Response("not here", { status: 404 });
    },
  });
  try {
    const { ACTIVITY_EXPERIMENT: _inherited, ...inherited } = process.env;
    const child = Bun.spawn(
      [
        process.execPath,
        join(import.meta.dir, "c-speed.ts"),
        `http://127.0.0.1:${preview.port}`,
        "--cdp",
        `http://127.0.0.1:${preview.port}`,
        ...args,
      ],
      { stdout: "pipe", stderr: "pipe", env: { ...inherited, ...env } }
    );
    const [exitCode, stdout, stderr] = await Promise.all([
      child.exited,
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
    ]);
    return { exitCode, stdout, stderr, requests };
  } finally {
    preview.stop(true);
  }
}

// Each run starts a bun process, which on a loaded machine takes seconds: each test may take 30 s.
const runTimeoutMs = 30_000;

// The control: arguments it accepts reach the preview, whose revision then stops the run before
// it starts a browser. So a run that sends nothing was stopped by its arguments.
test(
  "c-speed sends its first request with good arguments",
  async () => {
    const run = await cSpeed([
      "--experiment",
      "made-up-flag-experiment",
      "--pages",
      "timeline",
      "--revision",
      "another-revision",
    ]);
    expect(run.requests).toEqual(["/api/preview"]);
    expect(run.exitCode).not.toBe(0);
  },
  runTimeoutMs
);

// The experiment's sessions in the stand-in's list show which experiment the run asked for. The
// stand-in has no DevTools address, so each run stops when it asks for the browser.
test.concurrent.each([
  {
    name: "--experiment",
    args: ["--experiment", "made-up-flag-experiment"],
    env: {},
    sessions: 11,
  },
  {
    name: "ACTIVITY_EXPERIMENT",
    args: [],
    env: { ACTIVITY_EXPERIMENT: "made-up-env-experiment" },
    sessions: 7,
  },
  {
    name: "--experiment over ACTIVITY_EXPERIMENT",
    args: ["--experiment", "made-up-flag-experiment"],
    env: { ACTIVITY_EXPERIMENT: "made-up-env-experiment" },
    sessions: 11,
  },
])(
  "c-speed measures the experiment that $name names",
  async ({ args, env, sessions }) => {
    const run = await cSpeed([...args, "--hours", "24"], env);
    expect(run.requests).toEqual(["/api/preview", "/api/experiment/list", "/json/version"]);
    const asked = run.stdout
      .split("\n")
      .filter((line) => line.startsWith('{"experiment"'))
      .map((line) => JSON.parse(line).sessions);
    expect(asked).toEqual([[{ hours: 24, sessions }]]);
    expect(run.exitCode).not.toBe(0);
  },
  runTimeoutMs
);

test(
  "c-speed with no experiment stops before it sends a request, and names both ways to give one",
  async () => {
    const run = await cSpeed(["--pages", "timeline"]);
    expect(run.requests).toEqual([]);
    expect(run.exitCode).not.toBe(0);
    expect(run.stderr).toContain("--experiment");
    expect(run.stderr).toContain("ACTIVITY_EXPERIMENT");
  },
  runTimeoutMs
);

test.concurrent.each([
  {
    name: "a page name that only an object's prototype has",
    args: ["--pages", "constructor"],
    bad: "constructor",
  },
  { name: "the prototype's own name as a page", args: ["--pages", "__proto__"], bad: "__proto__" },
  {
    name: "an unknown page beside a known one",
    args: ["--pages", "experiment,graph"],
    bad: "graph",
  },
  {
    name: "a network that only an object's prototype has",
    args: ["--network", "toString"],
    bad: "toString",
  },
  {
    name: "the prototype's own name as a network",
    args: ["--network", "__proto__"],
    bad: "__proto__",
  },
  { name: "a window the window control does not offer", args: ["--hours", "24,72"], bad: "72" },
  { name: "a window that is no number", args: ["--hours", "day"], bad: "day" },
  { name: "a size with no height", args: ["--sizes", "1280"], bad: "1280" },
  { name: "no samples", args: ["--samples", "0"], bad: "0" },
  { name: "samples that are no whole number", args: ["--samples", "2.5"], bad: "2.5" },
  { name: "a delay that is no number", args: ["--delay-ms", "slow"], bad: "slow" },
])(
  "c-speed refuses $name before it sends a request",
  async ({ args, bad }) => {
    const run = await cSpeed(["--experiment", "made-up-flag-experiment", ...args]);
    expect(run.requests).toEqual([]);
    expect(run.exitCode).not.toBe(0);
    expect(run.stderr).toContain(bad);
  },
  runTimeoutMs
);
