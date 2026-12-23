import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { hostTool, requireHostTools } from "@legion/test-fixtures/host-tools";

const replay = join(import.meta.dir, "../acceptance/page-reads-replay.sh");
/** jq itself, linked first on the replay's PATH: the replay runs with no HOME, where a version
 *  manager's shim of jq finds no version and exits before jq runs. */
const realJq = hostTool("jq");

/** A stand-in Dispatch: the issue read, a 3,000,015-byte read, a 20-byte read and a 404, each
 *  path it was asked for kept in `asked`. */
const asked: string[] = [];
let server: ReturnType<typeof Bun.serve>;
let scratch: string;

beforeAll(() => {
  server = Bun.serve({
    fetch(request) {
      const { pathname } = new URL(request.url);
      asked.push(pathname);
      if (pathname === "/api/v1/issues/CORE-1") return Response.json({ artifacts: [] });
      if (pathname === "/api/big") return new Response("x".repeat(3_000_015));
      if (pathname === "/api/small") return new Response("x".repeat(20));
      return new Response("missing", { status: 404 });
    },
    hostname: "127.0.0.1",
    port: 0,
  });
  scratch = mkdtempSync(join(tmpdir(), "page-reads-replay-"));
  writeFileSync(join(scratch, "token"), "replay-test-bearer");
  mkdirSync(join(scratch, "bin"));
  if (realJq !== null) symlinkSync(realJq, join(scratch, "bin", "jq"));
});

afterAll(() => {
  server.stop(true);
  rmSync(scratch, { force: true, recursive: true });
});

/** Runs the replay over `lists` (view name to the list file's text) and answers its exit code and
 *  output. */
async function run(lists: Record<string, string>): Promise<{ code: number; output: string }> {
  requireHostTools("jq");
  const reads = mkdtempSync(join(scratch, "reads-"));
  for (const [view, text] of Object.entries(lists))
    writeFileSync(join(reads, `${view}.json`), text);
  asked.length = 0;
  const child = Bun.spawn(["bash", replay], {
    env: {
      DISPATCH_TOKEN_FILE: join(scratch, "token"),
      DISPATCH_URL: `http://127.0.0.1:${server.port}`,
      ISSUE: "CORE-1",
      PATH: `${join(scratch, "bin")}:${process.env.PATH ?? ""}`,
      PROJECT: "CORE",
      READS_DIR: reads,
    },
    stderr: "pipe",
    stdout: "pipe",
  });
  const [output, errors, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, output: output + errors };
}

const read = (path: string) => JSON.stringify([{ method: "GET", path }]);

test("a view over the bound fails though it could not read everything, and an unreadable or empty list is UNKNOWN", async () => {
  const { code, output } = await run({
    broken: '[{"me',
    empty: "[]",
    "over-and-unknown": JSON.stringify([
      { method: "GET", path: "/api/big" },
      { method: "GET", path: "/api/missing" },
    ]),
    small: read("/api/small"),
  });
  expect(output).toContain("page-reads-replay view=broken total=0 verdict=UNKNOWN");
  expect(output).toContain("page-reads-replay view=empty total=0 verdict=UNKNOWN");
  expect(output).toContain("page-reads-replay view=over-and-unknown total=3000015 verdict=FAIL");
  expect(output).toContain("page-reads-replay view=small total=20 verdict=PASS");
  expect(code).toBe(1);
});

test("a view it could not read makes the run UNKNOWN, exit 3, never a pass", async () => {
  const { code, output } = await run({ empty: "[]", small: read("/api/small") });
  expect(output).toContain("page-reads-replay view=empty total=0 verdict=UNKNOWN");
  expect(code).toBe(3);
  expect((await run({ small: read("/api/small") })).code).toBe(0);
});

test("a path outside /api/ and /auth/ is refused before any request goes out", async () => {
  // Joined to DISPATCH_URL, this path names another host: here the stand-in itself, so a request
  // that went out would show in `asked`.
  const moved = `@127.0.0.1:${server.port}/api/small`;
  const { code, output } = await run({ moved: read(moved) });
  expect(output).toContain(`UNKNOWN ${moved} refused`);
  expect(asked).toEqual(["/api/v1/issues/CORE-1"]);
  expect(code).toBe(2);
});

test("a path that still names a seed's id, or climbs out with .., reads nothing and makes its view UNKNOWN", async () => {
  const seeded = "/api/v1/artifacts/0b6f4a1e-1c2d-4e5f-8a9b-0c1d2e3f4a5b/versions";
  const climbing = "/api/../../etc/passwd";
  const { code, output } = await run({
    climbing: read(climbing),
    seeded: read(seeded),
    small: read("/api/small"),
  });
  expect(output).toContain("page-reads-replay view=seeded total=0 verdict=UNKNOWN");
  expect(output).toContain(`UNKNOWN ${climbing} refused`);
  expect(asked).toEqual(["/api/v1/issues/CORE-1", "/api/small"]);
  expect(code).toBe(3);
});
