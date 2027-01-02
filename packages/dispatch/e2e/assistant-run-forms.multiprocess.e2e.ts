/** @stack real A browser reads one question of the assistant as JSON and as an event stream, at one
 *  address and from two Dispatch processes, with its own HTTP cache between it and them. */
import { createHash, randomUUID } from "node:crypto";

import { dashboardOrigin } from "./api";
import {
  type DispatchProcess,
  processPinHeader,
  responseAttributionHeader,
  servesThisTree,
} from "./harness-processes";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";

test.skip(!servesThisTree("b"), "requires both Dispatch processes to serve this tree");

const json = "application/json";
const eventStream = "text/event-stream";
const lastFrame = /^event: (?:end|error)$/mu;

// Each answer varies by Cookie, and the app writes a cookie as it starts. So the page that reads is a
// file of this origin: with another cookie a browser asks a server again for what it keeps.
// Under force-cache a browser gives what it keeps for a request, however old, and asks a server only
// where it keeps nothing that fits. The process in the answer is the one that first gave it.
async function read(page: Page, address: string, accept: string, process: DispatchProcess) {
  const answer = await page.evaluate(
    async ({ address, attribution, headers }) => {
      const response = await fetch(address, { cache: "force-cache", headers });
      return {
        attribution: response.headers.get(attribution) ?? "{}",
        body: await response.text(),
        cacheControl: response.headers.get("Cache-Control"),
        status: response.status,
        type: response.headers.get("Content-Type"),
        vary: response.headers.get("Vary") ?? "",
      };
    },
    {
      address,
      attribution: responseAttributionHeader,
      headers: { Accept: accept, [processPinHeader]: process },
    }
  );
  expect(answer.status, answer.body).toBe(200);
  expect(answer.type, `the form that answers Accept: ${accept}`).toContain(accept);
  expect(answer.vary.split(/\s*,\s*/u), `the Vary of the form ${accept}`).toContain("Accept");
  const { process: from } = JSON.parse(answer.attribution) as { process?: DispatchProcess };
  return { body: answer.body, cacheControl: answer.cacheControl, from, vary: answer.vary };
}

test("a browser that keeps a question as JSON is given its stream when it asks for that, and keeps no stream", async ({
  browser,
}) => {
  const cookies = async (page: Page) =>
    (await page.context().cookies())
      .map(({ name, value }) => `${name}=${createHash("sha256").update(value).digest("hex").slice(0, 6)}`)
      .sort()
      .join(" ");
  for (const start of ["/", "/favicon.svg"]) {
    await withAlice(browser, async (page) => {
      await page.goto(start);
      const created = await page.request.post("/api/v2/assistant-runs", {
        data: { kind: "question", words: "quasar sightings" },
        headers: { "Idempotency-Key": randomUUID(), Origin: dashboardOrigin },
      });
      const { id } = (await created.json()) as { id: string };
      const address = `/api/v2/assistant-runs/${id}`;
      for (const [index, process] of (["a", "b", "a", "b", "a"] as const).entries()) {
        if (index === 2) await page.waitForTimeout(4000);
        if (index === 4) {
          await page.context().addCookies([{ name: "probe", value: "1", url: dashboardOrigin }]);
        }
        const before = await cookies(page);
        const answer = await read(page, address, json, process);
        console.log(
          `PROBE ${start} read ${index} pinned to ${process} came from ${answer.from}; cookies before: ${before}; after: ${await cookies(page)}; Cache-Control: ${answer.cacheControl}; Vary: ${answer.vary}`
        );
      }
    });
  }
  await withAlice(browser, async (page) => {
    await page.goto("/favicon.svg");
    const created = await page.request.post("/api/v2/assistant-runs", {
      data: { kind: "question", words: "quasar sightings" },
      headers: { "Idempotency-Key": randomUUID(), Origin: dashboardOrigin },
    });
    expect(created.status(), await created.text()).toBe(201);
    const { id } = (await created.json()) as { id: string };
    const address = `/api/v2/assistant-runs/${id}`;

    const first = await read(page, address, json, "a");
    expect(first.from).toBe("a");
    expect(JSON.parse(first.body)).toMatchObject({ id, kind: "question" });
    expect((await read(page, address, json, "b")).from, "the browser keeps the JSON").toBe("a");

    const streamed = await read(page, address, eventStream, "b");
    expect(streamed.from, "the kept JSON does not answer for the stream").toBe("b");
    expect(streamed.cacheControl).toBe("no-store");
    expect(streamed.body).toMatch(lastFrame);

    const streamedAgain = await read(page, address, eventStream, "a");
    expect(streamedAgain.from, "the browser keeps no stream").toBe("a");
    expect(streamedAgain.body).toMatch(lastFrame);

    const last = await read(page, address, json, "b");
    expect(JSON.parse(last.body)).toMatchObject({ id, kind: "question" });
  });
});
