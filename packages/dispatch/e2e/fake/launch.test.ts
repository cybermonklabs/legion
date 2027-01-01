import { afterEach, expect, test } from "bun:test";
import { spawn } from "node:child_process";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createServer } from "vite";

import { shellEndpoints } from "./endpoints/shell";
import { answersWithToken, awaitToken, FAKE_TOKEN_HEADER, withoutExitHandlers } from "./launch";
import { type Fake, startFake } from "./server";
import { person, world } from "./world";

const stops: (() => Promise<void> | void)[] = [];

afterEach(async () => {
  await Promise.all(stops.splice(0).map((stop) => stop()));
});

function fake(token: string | undefined): Fake {
  const running = startFake({
    endpoints: shellEndpoints,
    log: () => {},
    token,
    world: world({ signedInAs: person("alice") }),
  });
  stops.push(() => running.stop());
  return running;
}

function other(answer: (request: Request) => Response | Promise<Response>): string {
  const server = Bun.serve({ fetch: answer, hostname: "127.0.0.1", port: 0 });
  stops.push(() => server.stop(true));
  return `http://127.0.0.1:${server.port}/__fake/report`;
}

test("the fake this launch started answers with its token", async () => {
  const running = fake("launch-a");

  expect(await answersWithToken(`${running.url}/__fake/report`, "launch-a", 2000)).toBe(true);
});

test("another fake, or one with no token, is not the one this launch started", async () => {
  const earlier = fake("launch-b");
  const bare = fake(undefined);

  expect(await answersWithToken(`${earlier.url}/__fake/report`, "launch-a", 2000)).toBe(false);
  expect(await answersWithToken(`${bare.url}/__fake/report`, "launch-a", 2000)).toBe(false);
});

test("another program that answers with the report's shape is not the fake", async () => {
  const url = other(() => Response.json({ checked: 0, offContract: [], unanswered: [] }));

  expect(await answersWithToken(url, "launch-a", 2000)).toBe(false);
});

test("a program that sends the token and never finishes its body is a no within the attempt's limit", async () => {
  const url = other(
    () =>
      new Response(
        new ReadableStream({
          start(controller) {
            controller.enqueue(new TextEncoder().encode("{"));
          },
        }),
        { headers: { [FAKE_TOKEN_HEADER]: "launch-a" } }
      )
  );
  const started = performance.now();

  const answered = await answersWithToken(url, "launch-a", 500);

  expect(answered).toBe(false);
  expect(performance.now() - started).toBeLessThan(1500);
});

test("a port nobody listens on is a no, and the wait ends at its limit", async () => {
  const running = fake("launch-a");
  const url = `${running.url}/__fake/report`;
  await running.stop();
  const started = performance.now();

  expect(await answersWithToken(url, "launch-a", 500)).toBe(false);
  expect(await awaitToken(url, "launch-a", { attemptMs: 200, withinMs: 600 })).toBe(false);
  expect(performance.now() - started).toBeLessThan(2500);
});

test("Vite's own exit handlers are taken off, and every other handler stays", async () => {
  const root = mkdtempSync(join(tmpdir(), "launch-"));
  stops.push(() => rmSync(root, { force: true, recursive: true }));
  const mine = () => undefined;
  process.on("SIGTERM", mine);
  stops.push(() => void process.off("SIGTERM", mine));
  const start = () =>
    createServer({
      configFile: false,
      logLevel: "silent",
      root,
      server: { hmr: false, watch: null },
    });
  const before = process.listeners("SIGTERM").length;

  const plain = await start();
  const addedByVite = process.listeners("SIGTERM").length - before;
  await plain.close();
  const owned = await withoutExitHandlers(start);
  stops.push(() => owned.close());

  expect(addedByVite).toBe(1);
  expect(process.listeners("SIGTERM")).toHaveLength(before);
  expect(process.listeners("SIGTERM")).toContain(mine);
});

function child(tie: boolean) {
  const launch = join(import.meta.dir, "launch.ts");
  const script = `${tie ? `import { exitWhenStdinCloses } from ${JSON.stringify(launch)}; exitWhenStdinCloses(0);` : ""} setInterval(() => {}, 1000);`;
  const started = spawn(process.execPath, ["-e", script], { stdio: ["pipe", "ignore", "ignore"] });
  stops.push(() => void started.kill("SIGKILL"));
  const ended = new Promise<number | null>((resolve) => started.once("exit", resolve));
  return { ended, started };
}

test("a process tied to its standard input ends when the pipe closes, and an untied one does not", async () => {
  const tied = child(true);
  const untied = child(false);
  await Bun.sleep(500);

  tied.started.stdin?.end();
  untied.started.stdin?.end();
  const outcome = await Promise.race([tied.ended, Bun.sleep(3000).then(() => "running")]);
  const control = await Promise.race([untied.ended, Bun.sleep(1500).then(() => "running")]);

  expect(outcome).toBe(0);
  expect(control).toBe("running");
});
