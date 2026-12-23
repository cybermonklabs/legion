/** @stack real A question and a reply read from Dispatch, and navigation through actual Inbox rows. */
import { setLiveSessions } from "./agents";
import {
  createArtifactAsk,
  createAsk,
  createIssue,
  createProject,
  createProjectDocument,
} from "./api";
import { nextFrames } from "./frames";
import {
  backToList,
  inboxList,
  inboxPane,
  inboxRow,
  paneScroller,
  readingView,
  selectedRow,
  selectRow,
} from "./inbox-pane";
import { asSession, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { drawnIds } from "./inbox-view";
import { openInbox, seedInbox } from "./keyboard-inbox";
import { expect, type Page, test } from "./test";

async function expectCompactRows(page: Page, width: number, height: number): Promise<void> {
  const ids =
    await test.step("set up an ungrouped list with one question and one reply", async () => {
      await setLiveSessions([THREAD_SESSION]);
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Mirror retries" });
      const ask = await createAsk(
        issue.key,
        {
          question:
            "The mirror has drifted from the ledger twice this month. A replay would cost the eastern region a whole day of its writes. Do we replay it now, or wait for the next freeze?",
        },
        asSession()
      );
      const audit = await createIssue({ project: "CORE", title: "Audit clock" });
      const reply = await seedCommentThread(
        audit.key,
        "Please fix the flaky clock test before the freeze.",
        "Done: the clock test is green, and it now waits for the mirror's clock before it reads."
      );
      const expected = [ask.id, replyRowId(reply)].sort();

      await page.setViewportSize({ width, height });
      await page.goto("/?group=none");
      await expect.poll(async () => (await drawnIds(inboxList(page))).sort()).toEqual(expected);
      for (const id of expected) await expect(inboxRow(page, id)).toBeVisible();
      if (width === 1440) await expect(inboxPane(page)).toBeVisible();
      else await expect(readingView(page)).toHaveCount(0);
      return expected;
    });

  await nextFrames(page);
  const boxes = await inboxList(page)
    .locator("[data-inbox-row]")
    .evaluateAll((rows) =>
      rows.map((row) => {
        const { top, bottom, height } = row.getBoundingClientRect();
        return { id: row.getAttribute("data-inbox-row"), top, bottom, height };
      })
    );
  expect(boxes.map(({ id }) => id).sort()).toEqual(ids);
  for (const box of boxes) {
    expect.soft(box.height, `${width} px: rendered height of row ${box.id}`).toBe(56);
  }
  const [first, second] = boxes;
  if (first === undefined || second === undefined) throw new Error("Expected two measured rows");
  expect(
    Math.abs(second.top - first.bottom),
    `${width} px: gap between the rows`
  ).toBeLessThanOrEqual(0.5);
}

// SLOW(>=2s): seed a question and a reply, then measure the real list beside its reading pane.
test("Inbox rows are 56 px tall at 1440 px", async ({ page }) => {
  await expectCompactRows(page, 1440, 900);
});

// SLOW(>=2s): seed a question and a reply, then measure the real phone list.
test("Inbox rows are 56 px tall at 390 px @phone @phone-only", async ({ page }) => {
  await expectCompactRows(page, 390, 844);
});

// SLOW(>=2s): seed a document question and read the actual text box in the phone Inbox.
test("a long document reference ellipsizes inside its phone Inbox row @phone @phone-only", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const name = "Runbook for restoring the delayed regional ledger";
  const question = "Keep the runbook in the repository?";
  const asker = asSession();
  const runbook = await createProjectDocument("CORE", { content: "# Runbook\n", name }, asker);
  const ask = await createArtifactAsk(runbook.artifact.id, { question }, asker);

  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/?group=none");
  await page.evaluate(() => document.fonts.ready.then(() => {}));
  expect(await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches)).toBe(true);
  const label = `CORE · ${name}`;
  const reference = inboxRow(page, ask.id).getByRole("link", { name: label, exact: true });
  const text = reference.getByText(label, { exact: true });
  await expect(text).toBeVisible();

  const geometry = await text.evaluate((node) => {
    const link = node.closest("a");
    const slot = node.closest('[data-row-part="key"]');
    if (link === null || slot === null) throw new Error("missing document reference or row slot");
    const css = getComputedStyle(node);
    return {
      linkRight: link.getBoundingClientRect().right,
      slotRight: slot.getBoundingClientRect().right,
      textRight: node.getBoundingClientRect().right,
      clientWidth: node.clientWidth,
      scrollWidth: node.scrollWidth,
      textOverflow: css.textOverflow,
      overflow: css.overflowX,
      whiteSpace: css.whiteSpace,
    };
  });
  expect(
    geometry.linkRight,
    "the phone document link stays within its ellipsis slot"
  ).toBeLessThanOrEqual(geometry.slotRight + 0.5);
  expect(geometry.textRight).toBeLessThanOrEqual(geometry.slotRight + 0.5);
  expect(geometry.clientWidth).toBeGreaterThan(0);
  expect(geometry.scrollWidth, "the seeded link needs to ellipsize").toBeGreaterThan(
    geometry.clientWidth
  );
  expect(geometry).toMatchObject({
    textOverflow: "ellipsis",
    overflow: "hidden",
    whiteSpace: "nowrap",
  });
});

// SLOW(>=2s): seed a blocking question, then measure the rendered row at seven widths.
test("the compact Inbox fits its whole Blocking badge and timestamp without overlap", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror retries" });
  const ask = await createAsk(
    issue.key,
    { question: "Should the freeze block the mirror?", urgency: "blocking" },
    asSession()
  );
  await page.goto("/?group=none");
  await page.evaluate(() => document.fonts.ready.then(() => {}));
  const row = inboxRow(page, ask.id);
  const badge = row.getByText("Blocking", { exact: true }).and(row.locator("[data-inbox-urgency]"));
  const time = row.locator("time");
  await expect(badge).toBeVisible();
  await expect(time).toBeVisible();

  for (const width of [390, 768, 1023, 1024, 1279, 1280, 1440]) {
    await page.setViewportSize({ width, height: 900 });
    await nextFrames(page);
    const [pill, stamp, slot, frame] = await Promise.all([
      badge.boundingBox(),
      time.boundingBox(),
      row.locator('[data-row-part="urgency"]').boundingBox(),
      row.boundingBox(),
    ]);
    if (!pill || !stamp || !slot || !frame) throw new Error(`${width} px: missing compact row box`);
    const fits = (inner: typeof pill, outer: typeof frame) =>
      inner.x >= outer.x &&
      inner.x + inner.width <= outer.x + outer.width &&
      inner.y >= outer.y &&
      inner.y + inner.height <= outer.y + outer.height;
    const overlaps =
      pill.x < stamp.x + stamp.width &&
      stamp.x < pill.x + pill.width &&
      pill.y < stamp.y + stamp.height &&
      stamp.y < pill.y + pill.height;
    expect.soft(fits(pill, slot), `${width} px: Blocking fits its slot`).toBe(true);
    expect.soft(fits(pill, frame), `${width} px: Blocking stays inside the row`).toBe(true);
    expect.soft(fits(stamp, frame), `${width} px: time stays inside the row`).toBe(true);
    expect.soft(overlaps, `${width} px: Blocking overlaps the time`).toBe(false);
  }
});

async function expectItemAddress(page: Page, id: string | null): Promise<void> {
  await expect.poll(() => new URL(page.url()).searchParams.get("item")).toBe(id);
}

// SLOW(>=2s): seed three questions, open and step through them, then resize across both layouts.
test("Inbox row focus and the open item survive keyboard steps and resizing", async ({ page }) => {
  await seedInbox();
  await page.setViewportSize({ width: 390, height: 844 });
  await openInbox(page);
  const [first, second, third] = await drawnIds(inboxList(page));
  if (!first || !second || !third) throw new Error("Expected three seeded questions");
  const firstRow = inboxRow(page, first);
  const secondRow = inboxRow(page, second);

  await firstRow.focus();
  const phoneScroll = await page.evaluate(() => window.scrollY);
  await expect(firstRow).toBeFocused();
  await page.keyboard.press("j");
  await expect(secondRow).toBeFocused();
  await page.keyboard.press("k");
  await expect(firstRow).toBeFocused();
  await expect(readingView(page)).toHaveCount(0);
  await expectItemAddress(page, null);
  expect(await page.evaluate(() => window.scrollY)).toBe(phoneScroll);

  await selectRow(page, second);
  await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", second);
  await expectItemAddress(page, second);
  await paneScroller(page).focus();
  await expect(paneScroller(page)).toBeFocused();
  await page.keyboard.press("j");
  await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", third);
  await expectItemAddress(page, third);
  await page.keyboard.press("k");
  await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", second);
  await expectItemAddress(page, second);

  await page.setViewportSize({ width: 1440, height: 900 });
  await expect(inboxPane(page)).toBeVisible();
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", second);
  await expect(selectedRow(page)).toBeVisible();
  await expectItemAddress(page, second);
  await secondRow.focus();
  const listScroll = await inboxList(page).evaluate((list) => list.scrollTop);
  await page.keyboard.press("j");
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", third);
  await expect(selectedRow(page)).toBeFocused();
  await expectItemAddress(page, third);
  await page.keyboard.press("k");
  await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", second);
  await expect(selectedRow(page)).toBeFocused();
  await expectItemAddress(page, second);
  expect(await inboxList(page).evaluate((list) => list.scrollTop)).toBe(listScroll);

  await page.setViewportSize({ width: 390, height: 844 });
  await expect(readingView(page)).toHaveAttribute("data-inbox-reading-row", second);
  await expectItemAddress(page, second);
  await backToList(page);
  await expect(secondRow).toBeVisible();
});
