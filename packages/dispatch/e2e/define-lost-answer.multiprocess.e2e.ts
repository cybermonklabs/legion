/** @stack real A committed Define whose server is killed before answering is recovered by the
 *  other process on the same database, with no second model call (check df2038f1, case g). */
import { baseUrl } from "./api";
import {
  DEFINE_PROMPT,
  defineRule,
  openSurface,
  seedProject,
  seedSurface,
  selectWords,
} from "./ask-card";
import { checkDefineEnds, DEFINE_ROW_TIMEOUT_MS, routedRequests } from "./define-faults";
import { modelRequests, releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { type DispatchProcess, processPinCookie } from "./harness-processes";
import {
  deregisterKilledProcess,
  killProcess,
  restoreProcesses,
  startProcess,
} from "./process-control";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, type Request, test } from "./test";
import { asUser } from "./users";

test.describe.configure({ retries: 0 });

test("Define ends (g): another process returns the committed definition after SIGKILL", async ({
  browser,
}, testInfo) => {
  test.setTimeout(DEFINE_ROW_TIMEOUT_MS);
  await checkDefineEnds(browser, testInfo, "g");
});

const runAgedMs = 17_000;
const pageStepMs = 1_000;
const pauseAheadMs = 10_000;
const reconnectLimitMs = 25_000;

for (const stops of [1, 3]) {
  // SLOW(>=2s): the case kills live processes and waits for the popover to recover.
  test(`Define ends after ${stops} model ${stops === 1 ? "process stops" : "processes stop"}`, async ({
    browser,
  }, testInfo) => {
    test.setTimeout(DEFINE_ROW_TIMEOUT_MS);
    await seedProject();
    const seeded = await seedSurface("inbox row");
    const words = "audit";
    const meaning = "The check that compares the ledger with its mirror.";
    const reply = defineRule(words, meaning, []);
    const held = { ...reply, reply: { ...reply.reply, held: true } };
    const recovered = {
      ...reply,
      reply: { ...reply.reply, pauseAfter: reply.reply.text?.indexOf(" with its mirror") },
    };
    await setModelRules(stops === 1 ? [{ ...held, once: true }, recovered] : [held]);
    const alice = await asUser(browser, "alice");
    await alice.addCookies([{ name: processPinCookie, url: baseUrl, value: "a" }]);
    const page = await alice.newPage();
    if (stops === 3) await page.clock.install();
    const subscriptions: string[] = [];
    const completionReads = new Set<Request>();
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (!path.startsWith("/api/v1/definitions/")) return;
      if (path.endsWith("/stream")) subscriptions.push(path);
      else completionReads.add(request);
    });
    page.on("requestfinished", (request) => completionReads.delete(request));
    page.on("requestfailed", (request) => completionReads.delete(request));
    const calls = async () =>
      (await modelRequests()).filter((call) => call.text.includes(DEFINE_PROMPT));
    try {
      const hand = await openSurface(page, "inbox row", seeded);
      await hand.grab();
      await selectWords(hand.question, words);
      const post = page.waitForResponse(
        (response) =>
          response.request().method() === "POST" &&
          new URL(response.url()).pathname === "/api/v1/definitions"
      );
      const pressed = Date.now();
      await page.keyboard.press("d");
      const created = await post;
      expect(created.status()).toBe(201);
      const { id } = (await created.json()) as { id: string };
      expect(id).toEqual(expect.any(String));
      const streamPath = `/api/v1/definitions/${id}/stream`;
      const proxiedStreams = () => routedRequests("GET", streamPath);
      let advancedMs = 0;
      let owner: DispatchProcess = "a";
      let stopped: DispatchProcess | undefined;
      await expect
        .poll(async () => (await proxiedStreams()).some((read) => read.upstream === "a"), {
          message: "the popover's first draft stream reaches the process about to be killed",
        })
        .toBe(true);
      if (stops === 3) {
        await page.clock.pauseAt(Date.now() + pauseAheadMs);
        advancedMs += pauseAheadMs;
      }
      for (let attempt = 1; attempt <= stops; attempt++) {
        await expect.poll(calls, { timeout: 25_000 }).toHaveLength(attempt);
        expect(
          (await calls()).at(-1)?.answeredAt,
          "the process still waits on the model"
        ).toBeUndefined();
        expect(await sql(`select attempts from definitions where id = ${sqlLiteral(id)}`)).toBe(
          String(attempt)
        );
        if (stopped !== undefined) await startProcess(stopped);
        const forwardedBefore = stops === 3 ? (await proxiedStreams()).length : 0;
        const openedBefore = subscriptions.length;
        if (stops === 1) {
          await alice.addCookies([{ name: processPinCookie, url: baseUrl, value: "b" }]);
        }
        await expect
          .poll(() => completionReads.size, {
            message: "no completion read is out at the process about to be killed",
          })
          .toBe(0);
        await killProcess(owner);
        await deregisterKilledProcess(owner);
        stopped = owner;
        owner = owner === "a" ? "b" : "a";
        if (stops === 3) {
          // Age the dead process's pending attempt and keep its two timestamps ordered.
          // Moving started_at also dates the recovered model record before the seeded spec,
          // so model calls 2 and 3 send an empty spec.md. The one-loss case checks recovery
          // with the original record on real time.
          expect(
            await sql(`with aged as (
              update definitions
              set started_at = started_at - interval '${runAgedMs} milliseconds',
                  heartbeat_at = heartbeat_at - interval '${runAgedMs} milliseconds'
              where id = ${sqlLiteral(id)} and attempts = ${attempt}
                and finished_at is null and heartbeat_at >= started_at
              returning id
            ) select count(*) from aged`),
            "only the still-pending attempt of the dead process is aged"
          ).toBe("1");
          let steppedMs = 0;
          while (subscriptions.length === openedBefore && steppedMs < reconnectLimitMs) {
            await page.clock.runFor(pageStepMs);
            steppedMs += pageStepMs;
            await expect
              .poll(() => completionReads.size, {
                message: "the surviving process answers the popover's completion read",
              })
              .toBe(0);
          }
          advancedMs += Math.max(steppedMs, runAgedMs);
        }
        await expect
          .poll(() => subscriptions.filter((path) => path === streamPath).length, {
            timeout: 25_000,
            message: "the original popover reconnects after its serving process stops",
          })
          .toBeGreaterThanOrEqual(attempt + 1);
        if (stops === 3) {
          await expect
            .poll(
              async () =>
                (await proxiedStreams())
                  .slice(forwardedBefore)
                  .some((request) => request.upstream === owner),
              { message: "the proxy selected the surviving process for the new draft stream" }
            )
            .toBe(true);
        }
      }
      if (stops === 3) await page.clock.resume();
      const popover = page.locator("[data-define-popover]");
      if (stops === 1) {
        const draft = popover.getByRole("status").locator("[data-definition-meaning]");
        await expect(draft).toBeVisible({ timeout: 25_000 });
        expect(await draft.textContent()).not.toBe(meaning);
        await releaseModelCalls();
      }
      await expect(popover).toContainText(stops === 1 ? meaning : "the definition did not finish", {
        timeout: 30_000,
      });
      expect(Date.now() - pressed + advancedMs).toBeLessThan(145_000);
      expect(await calls()).toHaveLength(stops === 1 ? 2 : 3);
      expect(
        await sql(`select count(*) from definitions where ask_id = ${sqlLiteral(seeded.askId)}`)
      ).toBe("1");
      expect(
        await sql(
          `select count(*) from word_questions where text_key = ${sqlLiteral(`define:${id}`)}`
        )
      ).toBe("1");
      await testInfo.attach("define-recovery", {
        body: await page.screenshot(),
        contentType: "image/png",
      });
    } finally {
      await alice.close();
      await restoreProcesses();
    }
  });
}
