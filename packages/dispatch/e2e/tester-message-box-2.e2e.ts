/** @stack real Dispatch stores the message; each case holds the send, then lets it land or refuses it. */
import { createComment, createIssue, createMessage, createProject } from "./api";
import { withIssuePage } from "./issue-page-option";
import { loadThreads, newThreadPanel, openedRecord, recordBox, recordEntry, seedParties, threadsList } from "./issue-page-threads";
import { expect, type Page, test } from "./test";

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement as HTMLElement | null;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} "${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 40)}"`;
  });

const watch = (page: Page) =>
  page.evaluate(() => {
    const line: string[] = [];
    const body = { ms: 0, since: 0 };
    Object.assign(window, { body, line });
    const look = () => {
      const own = document.activeElement as HTMLElement | null;
      const now = own === null || own === document.body ? "BODY" : `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().slice(0, 24)}`;
      const time = performance.now();
      if (line.some((each) => each !== "BODY") && now === "BODY") {
        if (body.since === 0) body.since = time;
        body.ms = Math.max(body.ms, time - body.since);
      } else body.since = 0;
      if (line.at(-1) !== now) line.push(now);
      requestAnimationFrame(look);
    };
    requestAnimationFrame(look);
  });


async function open(page: Page, width: number, kind: "comment" | "message" = "message") {
  test.setTimeout(90_000);
  await page.setViewportSize({ height: 844, width });
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", spec: "The plan.", title: "Hang the lanterns" });
  const { id } = kind === "message"
    ? await createMessage(key, { body: "Which hooks do we use?", delivery: "aside", target: "role:planner" })
    : await createComment(key, { body: "Which hooks do we use?" });
  await withIssuePage(page.context(), "alice");
  let land = () => {};
  const out = new Promise<void>((done) => { land = done; });
  const sends = { land, count: 0, refuse: false };
  await page.route((url) => url.pathname === `/api/v1/issues/${key}/messages`, async (route) => {
    if (route.request().method() === "GET") return route.fallback();
    sends.count += 1;
    if (sends.refuse) return route.fulfill({ json: { code: "FORBIDDEN", error: "You cannot write here" }, status: 403 });
    await out;
    return route.fallback();
  });
  await loadThreads(page, key, kind === "message" || kind === "comment" ? id : undefined);
  await expect(openedRecord(page), "STEP the thread is open").toBeVisible();
  await page.waitForTimeout(1200);
  return { id, key, sends };
}

const seen = async (page: Page) => {
  const way = await page.evaluate(() => Reflect.get(window, "line") as string[]);
  const ms = Math.round(await page.evaluate(() => (Reflect.get(window, "body") as { ms: number }).ms));
  return { ms, way };
};

const PRESSES = ["Enter on Send", "a click on Send", "a modified Enter in the box"] as const;

for (const width of [1280, 390])
  for (const where of ["under an entry", "at the foot"] as const)
    for (const by of PRESSES)
      for (const ending of ["lands", "is refused, then sent again by Retry"] as const)
        // SLOW(>=2s): a page load, and a send that is held.
        test(`own message: ${by} ${where} at ${width} px, and the send ${ending}: no more than passing frames on the page body`, async ({ page }) => {
          const { id, sends } = await open(page, width);
          if (where === "under an entry") await recordEntry(page, id).getByRole("button", { exact: true, name: "Reply" }).click();
          const box = recordBox(page, where === "at the foot" ? "foot" : id);
          const field = box.getByRole("textbox", { exact: true, name: "Reply" });
          await field.fill("The brass ones.");
          const send = box.getByRole("button", { name: /^Send/u });
          await page.waitForTimeout(1300);
          sends.refuse = ending !== "lands";
          await watch(page);
          if (by === "Enter on Send") { await send.focus(); await page.keyboard.press("Enter"); }
          else if (by === "a click on Send") await send.click();
          else { await field.focus(); await page.keyboard.press("ControlOrMeta+Enter"); }
          await expect.poll(() => sends.count, { message: "STEP the press sends" }).toBe(1);
          if (sends.refuse) {
            const retry = box.getByRole("button", { exact: true, name: "Retry" });
            await expect(retry, "STEP Retry is drawn").toBeVisible();
            expect.soft(await at(page), "the focus after the refusal").not.toBe("BODY");
            await page.waitForTimeout(1300);
            sends.refuse = false;
            await retry.focus();
            await page.keyboard.press("Enter");
            await expect.poll(() => sends.count, { message: "STEP Retry sends" }).toBe(2);
          }
          await page.waitForTimeout(300);
          const during = await at(page);
          const count = sends.count;
          await page.keyboard.press("ControlOrMeta+Enter");
          await page.waitForTimeout(300);
          expect.soft(sends.count, "a second press sends nothing").toBe(count);
          sends.land();
          await expect(openedRecord(page).getByText("The brass ones.").first(), "STEP the reply is drawn").toBeVisible();
          await page.waitForTimeout(2000);
          const { ms, way } = await seen(page);
          console.log(`MESSAGE ${by}/${where}/${width}/${ending}: body ${ms} ms | during ${during} | end ${await at(page)} | sends ${sends.count} | ${JSON.stringify(way)}`);
          expect.soft(during, "the focus while it is sent").not.toBe("BODY");
          expect.soft(await at(page), "the focus once it has landed").not.toBe("BODY");
          expect(ms, "the longest time on the page body, in ms").toBeLessThanOrEqual(100);
        });

for (const width of [1280, 390])
  for (const kind of ["comment", "message"] as const)
    // SLOW(>=2s): a page load.
    test(`own message: Escape in the reply box under an entry of a ${kind} thread at ${width} px closes the box and leaves the focus off the page body`, async ({ page }) => {
      const { id } = await open(page, width, kind);
      await recordEntry(page, id).getByRole("button", { exact: true, name: "Reply" }).click();
      const box = recordBox(page, id);
      await expect(box.getByRole("textbox").first(), "STEP the box has the caret").toBeFocused();
      await page.waitForTimeout(1300);
      await watch(page);
      await page.waitForTimeout(100);
      await page.keyboard.press("Escape");
      await expect(box, "STEP the box closes").toHaveCount(0);
      await page.waitForTimeout(700);
      const { ms, way } = await seen(page);
      console.log(`ESCAPE ${kind}/${width}: body ${ms} ms | end ${await at(page)} | ${JSON.stringify(way)}`);
      expect(await at(page), "the focus after Escape").not.toBe("BODY");
    });

for (const width of [1280, 390])
  for (const by of PRESSES)
    // SLOW(>=2s): a page load, and a send that is held.
    test(`own message: ${by} of New thread at ${width} px opens the thread and leaves the focus off the page body`, async ({ page }) => {
      const { key, sends } = await open(page, width);
      await seedParties({ key } as never);
      await loadThreads(page, key);
      await threadsList(page).getByRole("button", { exact: true, name: "New thread" }).click();
      const panel = newThreadPanel(page);
      await panel.locator('[data-thread-party="role:planner"]').click();
      const field = panel.getByRole("textbox", { exact: true, name: "Message" });
      await field.fill("Which wire do we use?");
      await page.waitForTimeout(1300);
      const send = panel.getByRole("button", { name: /^Send/u });
      await watch(page);
      if (by === "Enter on Send") { await send.focus(); await page.keyboard.press("Enter"); }
      else if (by === "a click on Send") await send.click();
      else { await field.focus(); await page.keyboard.press("ControlOrMeta+Enter"); }
      await expect.poll(() => sends.count, { message: "STEP the press sends" }).toBe(1);
      await page.waitForTimeout(300);
      const during = await at(page);
      sends.land();
      await expect(openedRecord(page), "STEP the new thread is open").toBeVisible();
      await page.waitForTimeout(2000);
      const { ms, way } = await seen(page);
      console.log(`NEW THREAD ${by}/${width}: body ${ms} ms | during ${during} | end ${await at(page)} | ${JSON.stringify(way)}`);
      expect.soft(during, "the focus while it is sent").not.toBe("BODY");
      expect.soft(await at(page), "the focus once it has landed").not.toBe("BODY");
      expect(ms, "the longest time on the page body, in ms").toBeLessThanOrEqual(100);
    });

for (const width of [1280, 390])
  for (const ending of ["lands", "is refused, then sent again by Retry"] as const)
    // SLOW(>=2s): a page load, and a send that is held.
    test(`own message: a reader who moves to the box at the foot while the message is out at ${width} px, and the send ${ending}, stays there when the reply box closes`, async ({ page }) => {
      const { id, sends } = await open(page, width);
      await recordEntry(page, id).getByRole("button", { exact: true, name: "Reply" }).click();
      const box = recordBox(page, id);
      await box.getByRole("textbox", { exact: true, name: "Reply" }).fill("The brass ones.");
      await page.waitForTimeout(1300);
      sends.refuse = ending !== "lands";
      await box.getByRole("button", { name: /^Send/u }).focus();
      await page.keyboard.press("Enter");
      await expect.poll(() => sends.count, { message: "STEP the press sends" }).toBe(1);
      if (sends.refuse) {
        const retry = box.getByRole("button", { exact: true, name: "Retry" });
        await expect(retry, "STEP Retry is drawn").toBeVisible();
        await page.waitForTimeout(1300);
        sends.refuse = false;
        await retry.focus();
        await page.keyboard.press("Enter");
        await expect.poll(() => sends.count, { message: "STEP Retry sends" }).toBe(2);
      }
      await page.waitForTimeout(300);
      const foot = recordBox(page, "foot").getByRole("textbox", { exact: true, name: "Reply" });
      await foot.click();
      await page.keyboard.type("And");
      sends.land();
      await expect(box, "STEP the box closes").toHaveCount(0);
      await page.keyboard.type(" the wire");
      await page.waitForTimeout(1500);
      console.log(`MOVED ON ${width}/${ending}: end ${await at(page)} | foot "${await foot.inputValue()}"`);
      await expect(foot, "the focus stays where the reader went").toBeFocused();
      await expect(foot, "every key reaches the box").toHaveValue("And the wire");
    });

for (const width of [1280, 390])
  for (const kind of ["comment", "message"] as const)
    // SLOW(>=2s): a page load.
    test(`own message: Escape after typed words in the reply box under an entry of a ${kind} thread at ${width} px closes the box and leaves the focus off the page body`, async ({ page }) => {
      const { id } = await open(page, width, kind);
      await recordEntry(page, id).getByRole("button", { exact: true, name: "Reply" }).click();
      const box = recordBox(page, id);
      await expect(box.getByRole("textbox").first(), "STEP the box has the caret").toBeFocused();
      await page.waitForTimeout(1300);
      await page.keyboard.type("The brass");
      await page.waitForTimeout(600);
      await watch(page);
      await page.waitForTimeout(100);
      await page.keyboard.press("Escape");
      await expect(box, "STEP the box closes").toHaveCount(0);
      await page.waitForTimeout(700);
      const { ms, way } = await seen(page);
      console.log(`ESCAPE typed ${kind}/${width}: body ${ms} ms | end ${await at(page)} | ${JSON.stringify(way)}`);
      expect(await at(page), "the focus after Escape").not.toBe("BODY");
    });
