import { afterEach, expect, test } from "bun:test";

import { shellEndpoints } from "./endpoints/shell";
import { answersWithToken, awaitToken, FAKE_TOKEN_HEADER } from "./ready";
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
