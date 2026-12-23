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
import { checkDefineEnds, DEFINE_ROW_TIMEOUT_MS } from "./define-faults";
import { modelRequests, setModelRules } from "./fake-model-helpers";
import { type DispatchProcess, processPinCookie } from "./harness-processes";
import {
  deregisterKilledProcess,
  killProcess,
  restoreProcesses,
  startProcess,
} from "./process-control";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { asUser } from "./users";

test.describe.configure({ retries: 0 });

// SLOW(>=2s): SIGKILL after commit and the real 60-second key lease; the send watch after the
test("Define ends (g): another process returns the committed definition after SIGKILL", async ({
  browser,
}, testInfo) => {
  test.setTimeout(DEFINE_ROW_TIMEOUT_MS);
  await checkDefineEnds(browser, testInfo, "g");
});

for (const stops of [1, 3]) {
  // SLOW(>=2s): each dead process's 15-second run heartbeat must lapse.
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
    await setModelRules(stops === 1 ? [{ ...held, once: true }, reply] : [held]);
    const alice = await asUser(browser, "alice");
    await alice.addCookies([{ name: processPinCookie, url: baseUrl, value: "a" }]);
    const page = await alice.newPage();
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
      let owner: DispatchProcess = "a";
      let stopped: DispatchProcess | undefined;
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
        await killProcess(owner);
        await deregisterKilledProcess(owner);
        stopped = owner;
        owner = owner === "a" ? "b" : "a";
        // A new subscriber reads the same draft after its prior process died.
        // The original popover still has to pick up the completed read itself.
        await page.evaluate((definition) => {
          void fetch(`/api/v1/definitions/${definition}/stream`)
            .then((response) => response.text())
            .catch(() => undefined);
        }, id);
      }
      const popover = page.locator("[data-define-popover]");
      await expect(popover).toContainText(stops === 1 ? meaning : "the definition did not finish", {
        timeout: 30_000,
      });
      expect(Date.now() - pressed).toBeLessThan(145_000);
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
