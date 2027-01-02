import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

import { serveShotFixture, TOKEN } from "./shot-fixture";
import { publishLauncher, readServer, serverFile } from "./ui-state";

const PACKAGE = fileURLToPath(new URL("../..", import.meta.url));
const fixture = serveShotFixture();

interface Ran {
  readonly code: number;
  readonly stderr: string;
  readonly stdout: string;
}

async function command(
  args: readonly string[],
  env: Record<string, string | undefined>
): Promise<Ran> {
  const child = Bun.spawn([process.execPath, join(PACKAGE, "e2e/fake/shot.ts"), ...args], {
    cwd: PACKAGE,
    env,
    stderr: "pipe",
    stdout: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stderr, stdout };
}

function shortDir(): string {
  return mkdtempSync(join(existsSync("/tmp") ? "/tmp" : tmpdir(), "uis-"));
}

test("the command exits 1 naming each size for a blank page, starts one browser for two runs at once, and reuses it", async () => {
  const dir = shortDir();
  const port = Number(new URL(fixture.target.pageUrl).port);
  publishLauncher(
    { fakeUrl: fixture.fake.url, pageUrl: fixture.target.pageUrl, pid: process.pid, token: TOKEN },
    dir
  );
  const env = { ...process.env, XDG_RUNTIME_DIR: dir };
  try {
    const [blank, ok] = await Promise.all([
      command(["/blank.html", "--out", fixture.out], env),
      command(["/ok.html", "--expect", "Projects ready", "--out", fixture.out], env),
    ]);
    const warm = await command(
      ["/ok.html", "--expect", "Projects ready", "--out", fixture.out],
      env
    );

    expect(blank.code).toBe(1);
    for (const size of ["desktop", "phone"]) {
      expect(blank.stderr).toContain(
        `ui:shot: FAIL ${size}: the screenshot is blank: every pixel is`
      );
    }
    expect(ok.code).toBe(0);
    expect(ok.stdout).toContain("ui:shot: pass in");
    expect(
      [blank.stdout, ok.stdout]
        .map((printed) => printed.match(/browser (started|started by another ui:shot) in/u)?.[1])
        .sort()
    ).toEqual(["started", "started by another ui:shot"]);
    expect(warm.code).toBe(0);
    expect(warm.stdout).toContain("browser warm in");
  } finally {
    const server = readServer(serverFile(port, dir));
    if (server !== undefined) process.kill(server.pid, "SIGTERM");
    rmSync(dir, { force: true, recursive: true });
  }
}, 60_000);
