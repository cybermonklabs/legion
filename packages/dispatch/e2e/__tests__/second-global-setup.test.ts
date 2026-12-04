/** A second `globalSetup` in one process must read the environment the first one found, not
 *  what the first one wrote.
 *
 *  Playwright's UI mode is that process: a re-run calls `runGlobalTeardown()` and then the setup
 *  tasks again without leaving the runner (node_modules/.bun/playwright@1.64.1/node_modules/
 *  playwright/lib/runner/index.js:6896-6915). The hook used to leave stack 0's variables in
 *  `process.env` under their plain names, so the second start read the STOPPED stack's
 *  `DATABASE_URL` as though the caller had named it, took the "a run of one stack against the
 *  database the caller named starts no Postgres" branch (`e2e/harness-pool.ts`), and handed the
 *  server a database that was gone. The hook now writes the manifest and nothing else, and
 *  `e2e/global-teardown.ts` takes even that back out.
 *
 *  WHY A CHILD AND NOT A CALL FROM THIS RUNNER. The hook can be driven from a test - it takes a
 *  config object and reads `process.argv` and `process.env` - but the thing to prove is what it
 *  leaves in ONE process's environment across two runs, so the process has to be a fresh one
 *  whose environment this file controls, and it must be gone again afterwards. The child below
 *  is that process, and the reading is the one the finding is about: the second start's own
 *  Postgres, represented by a fresh socket URL. Only the process starters are replaced.
 *  The real setup, teardown, and pool run in the child, including the browser check and
 *  the preflight HTTP requests.
 */
import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import type { FakeSession } from "../agents";
import { stacksVariable } from "../harness-ports";
import { runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const scratch = temporaryDirectories("second-global-setup");

const script = `
  import { mkdirSync, writeFileSync } from "node:fs";
  import { dirname } from "node:path";
  import { chromium } from "@playwright/test";
  import setup from "./e2e/global-setup.ts";
  import teardown from "./e2e/global-teardown.ts";
  import { stacksVariable } from "./e2e/harness-ports.ts";
  import { startedUrls, stoppedUrls } from "./e2e/harness-postgres.ts";

  const executable = chromium.executablePath();
  mkdirSync(dirname(executable), { recursive: true });
  writeFileSync(executable, "", { mode: 0o755 });
  const config = { filteredProjects: [{ name: "chromium" }], workers: 1 };
  const urls = () => JSON.parse(process.env[stacksVariable]).map((s) => s.DATABASE_URL);
  await setup(config);
  const first = urls();
  const plainAfterSetup = process.env.DATABASE_URL ?? null;
  await teardown();
  const manifestAfterTeardown = process.env[stacksVariable] ?? null;
  await setup(config);
  const second = urls();
  await teardown();
  console.log(JSON.stringify({
    first, second, plainAfterSetup, manifestAfterTeardown, startedUrls, stoppedUrls,
  }));
`;

test("a second globalSetup starts a Postgres of its own rather than reading the first's", async () => {
  const directory = scratch();
  const preload = join(directory, "preload.ts");
  writeFileSync(
    preload,
    `import { plugin } from "bun";
import { readFileSync } from "node:fs";
import { join } from "node:path";

const fixtures = ${JSON.stringify(join(import.meta.dir, "fixtures"))};
plugin({
  name: "global setup process stand-ins",
  setup(build) {
    build.onLoad({ filter: /\\/e2e\\/harness-(start|postgres)\\.ts$/ }, ({ path }) => ({
      contents: readFileSync(join(fixtures, path.split("/").at(-1).replace(/\\.ts$/, ".stand-in.ts")), "utf8"),
      loader: "ts",
    }));
  },
});
`
  );
  let sessions: FakeSession[] = [];
  const fakeEnvoy = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const path = new URL(request.url).pathname;
      if (request.method !== "PUT") return new Response(null, { status: 405 });
      if (path === "/__fixture/sessions") sessions = (await request.json()) as FakeSession[];
      else if (path === "/__fixture/reset") sessions = [];
      else return new Response(null, { status: 404 });
      return new Response(null, { status: 204 });
    },
  });
  const dispatch = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      if (request.method === "GET" && new URL(request.url).pathname === "/api/v1/agents") {
        return Response.json(sessions);
      }
      return new Response(null, { status: 404 });
    },
  });
  try {
    const { code, named, stderr, stdout } = await runBounded({
      argv: [process.execPath, "--preload", preload, "--eval", script],
      bound: "harnessChild",
      cwd: dispatchPackage,
      env: {
        PATH: process.env.PATH ?? "",
        HOME: process.env.HOME ?? "",
        TMPDIR: directory,
        PLAYWRIGHT_BROWSERS_PATH: join(directory, "browsers"),
        PREFLIGHT_DISPATCH_PORT: String(dispatch.port),
        PREFLIGHT_FAKE_ENVOY_PORT: String(fakeEnvoy.port),
      },
      from: import.meta.url,
    });
    expect(code, `${named} exited ${code}:\n${stderr}`).toBe(0);
    const read = JSON.parse(stdout) as {
      first: string[];
      second: string[];
      plainAfterSetup: string | null;
      manifestAfterTeardown: string | null;
      startedUrls: string[];
      stoppedUrls: string[];
    };
    expect(read.first).toEqual([expect.stringMatching(/^postgres:\/\//)]);
    expect(read.second).toEqual([expect.stringMatching(/^postgres:\/\//)]);
    expect(read.second).not.toEqual(read.first);
    const expected = [...read.first, ...read.second];
    expect(read.startedUrls).toEqual(expected);
    expect(read.stoppedUrls).toEqual(expected);
    expect(read.plainAfterSetup).toBeNull();
    expect(read.manifestAfterTeardown, `${stacksVariable} outlived the teardown`).toBeNull();
  } finally {
    await Promise.all([dispatch.stop(true), fakeEnvoy.stop(true)]);
  }
});
