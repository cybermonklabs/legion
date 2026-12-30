/** @stack real the reader's snoozes and dismissals go to the server, and the Inbox reads what they leave */
import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";

import { setLiveSessions } from "./agents";
import { createAsk, createIssue, createProject, listMyReplies } from "./api";
import { dismissedPageQuery, pageIds, seedDismissedThreads } from "./dismissed-seed";
import { listTrigger, pickFromList } from "./filters";
import { nextFrames } from "./frames";
import { inboxPane, inboxRow, paneScroller, selectedRow, selectRow } from "./inbox-pane";
import { asSession, replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { expect, type Locator, type Page, test } from "./test";

const INBOX = "/?assignee=everyone&sort=oldest";
const LINES = Array.from(
  { length: 40 },
  (_, n) => `Line ${n + 1}: the mirror keeps the lease while it retries a refused write.`
).join("\n\n");

type Kind = "long thread" | "question" | "thread";

async function seedItems(kinds: readonly Kind[]): Promise<string[]> {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "HIDE", name: "Hide" });
  const rows: string[] = [];
  for (const [at, kind] of kinds.entries()) {
    const issue = await createIssue({ project: "HIDE", title: `Lease ${at + 1}` });
    if (kind === "question") {
      const question = `Keep lease ${at + 1}?`;
      rows.push((await createAsk(issue.key, { question }, asSession())).id);
      continue;
    }
    const root = kind === "thread" ? `Who holds lease ${at + 1}?` : LINES;
    rows.push(replyRowId(await seedCommentThread(issue.key, root, "The mirror holds it.")));
  }
  return rows;
}

async function openWithListHidden(page: Page, address: string, count: number): Promise<string[]> {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(address);
  await expect(page.locator("[data-inbox-row]"), "the seeded items").toHaveCount(count);
  const rows = await page
    .locator("[data-inbox-row]")
    .evaluateAll((all) => all.map((one) => one.getAttribute("data-inbox-row") ?? ""));
  await selectRow(page, rows[0] ?? "");
  await listButton(page, "Hide the list").click();
  await expectListHidden(page);
  return rows;
}

function listButton(page: Page, name: "Hide the list" | "Show the list"): Locator {
  return inboxPane(page).getByRole("button", { exact: true, name });
}

async function expectListHidden(page: Page): Promise<void> {
  await expect(listButton(page, "Show the list"), "the head offers the list back").toBeVisible();
  await expect(page.locator("[data-inbox-row]").first(), "the list is hidden").toBeHidden();
}

async function expectListShown(page: Page): Promise<void> {
  await expect(listButton(page, "Hide the list"), "the head offers to hide the list").toBeVisible();
  await expect(selectedRow(page), "the list is shown").toBeVisible();
}

async function expectFocusInPane(page: Page, what: string): Promise<void> {
  await expect
    .poll(
      () =>
        page.evaluate(() => {
          const at = document.activeElement;
          if (at === null || at === document.body) return "nothing";
          if (at.closest('[data-testid="inbox-pane"]') !== null) return "in the pane";
          return `outside the pane: ${at.outerHTML.slice(0, 120)}`;
        }),
      { message: what }
    )
    .toBe("in the pane");
}

async function readerPlace(page: Page): Promise<{ text: string; top: number }> {
  return paneScroller(page).evaluate((column) => {
    let line = column.querySelector("[data-test-place]");
    if (line === null) {
      const edge = column.getBoundingClientRect().top + 200;
      line =
        [...column.querySelectorAll("p")].find((one) => one.getBoundingClientRect().top >= edge) ??
        null;
      line?.setAttribute("data-test-place", "");
    }
    if (line === null) throw new Error("no line of the comment in the pane");
    return { text: line.textContent ?? "", top: line.getBoundingClientRect().top };
  });
}

function selectionBar(page: Page): Locator {
  return page.getByRole("toolbar", { name: "Selected rows" });
}

for (const from of ["the pane", "nothing"] as const) {
  // SLOW(>=2s): one long comment seeded, then f pressed in the middle of it with the list hidden.
  test(`f with the list hidden and the focus on ${from} shows the list and puts the focus in Search, and the reader's line stays to the pixel`, async ({
    page,
  }) => {
    await seedItems(["long thread"]);
    await openWithListHidden(page, INBOX, 1);
    await paneScroller(page).evaluate((column) => {
      column.scrollTop = Math.round((column.scrollHeight - column.clientHeight) / 2);
    });
    expect(
      await paneScroller(page).evaluate((column) => column.scrollTop),
      "the comment is read from its middle"
    ).toBeGreaterThan(50);
    if (from === "nothing") {
      await listButton(page, "Show the list").evaluate((button: HTMLElement) => button.blur());
    }
    const place = await readerPlace(page);

    await page.keyboard.press("f");

    const search = page.getByRole("searchbox", { name: "Search asks" });
    await expect(search, "f puts the focus in Search").toBeFocused();
    await expect(search, "Search is drawn").toBeVisible();
    await expectListShown(page);
    const now = await readerPlace(page);
    expect(now.text).toBe(place.text);
    expect(Math.abs(now.top - place.top), "the reader's line stays").toBeLessThan(1);
    await page.keyboard.type("f");
    await expect(search, "f types a letter in Search").toHaveValue("f");
  });
}

// SLOW(>=2s): two questions seeded, then Escape pressed in the pane with the list hidden.
test("Escape in the pane with the list hidden shows the list and puts the focus on the open item's row", async ({
  page,
}) => {
  await seedItems(["question", "question"]);
  const rows = await openWithListHidden(page, INBOX, 2);
  await page.keyboard.press("j");
  await expect(inboxRow(page, rows[1] ?? "")).toHaveAttribute("data-inbox-selected", "true");
  await expectFocusInPane(page, "j keeps the focus in the pane");

  await page.keyboard.press("Escape");

  await expectListShown(page);
  await expect(inboxRow(page, rows[1] ?? ""), "the open item's row has the focus").toBeFocused();
});

// SLOW(>=2s): three questions seeded, then marked and snoozed by key with the list hidden.
test("with the list hidden Shift+J, Escape from the bar's Snooze, Clear selection and a bulk Snooze each keep the focus in the pane", async ({
  page,
}) => {
  await seedItems(["question", "question", "question"]);
  const rows = await openWithListHidden(page, INBOX, 3);
  const bar = selectionBar(page);

  await page.keyboard.press("x");
  await page.keyboard.press("Shift+J");
  await expect(bar).toContainText("2 selected");
  await expect(inboxRow(page, rows[1] ?? "")).toHaveAttribute("data-inbox-selected", "true");
  await expectFocusInPane(page, "Shift+J keeps the focus in the pane");

  const snooze = listTrigger(bar, "Snooze selected asks");
  await page.keyboard.press("h");
  await expect(snooze, "h goes to the bar's Snooze").toBeFocused();
  await page.keyboard.press("Escape");
  await expectFocusInPane(page, "Escape from the bar's Snooze goes to the pane");
  await expect(bar, "the marks stay").toContainText("2 selected");
  await expectListHidden(page);

  await bar.getByRole("button", { name: "Clear selection" }).press("Enter");
  await expect(bar).toHaveCount(0);
  await expectFocusInPane(page, "Clear selection hands the focus to the pane");
  await expectListHidden(page);

  await page.keyboard.press("x");
  await expect(bar).toContainText("1 selected");
  await page.keyboard.press("h");
  await expect(snooze).toBeFocused();
  await pickFromList(snooze, "Tomorrow");
  await expect(bar).toHaveCount(0);
  await expect(inboxRow(page, rows[2] ?? "")).toHaveAttribute("data-inbox-selected", "true");
  await expect(inboxPane(page).locator(`[data-ask-card="${rows[2]}"]`)).toBeVisible();
  await expectFocusInPane(page, "a bulk Snooze hands the focus to the next item's pane");
  await expectListHidden(page);
});

// SLOW(>=2s): four threads seeded, then dismissed one by one with the list hidden.
test("with the list hidden e, Enter on the head's Dismiss and the bar's Dismiss each keep the focus in the next item's pane", async ({
  page,
}) => {
  await seedItems(["thread", "thread", "thread", "thread"]);
  const rows = await openWithListHidden(page, INBOX, 4);
  const expectNext = async (row: string | undefined, what: string) => {
    await expect(inboxRow(page, row ?? "")).toHaveAttribute("data-inbox-selected", "true");
    await expect(
      inboxPane(page).locator(`[data-inbox-dismiss="${row}"]`),
      `${what}: the pane shows the next item`
    ).toBeVisible();
    await expectFocusInPane(page, what);
    await expectListHidden(page);
  };

  await page.keyboard.press("e");
  await expectNext(rows[1], "e");

  await inboxPane(page).locator(`[data-inbox-dismiss="${rows[1]}"]`).press("Enter");
  await expectNext(rows[2], "Enter on Dismiss");

  await page.keyboard.press("x");
  await selectionBar(page).getByRole("button", { name: "Dismiss selected threads" }).press("Enter");
  await expect(selectionBar(page)).toHaveCount(0);
  await expectNext(rows[3], "the bar's Dismiss");
});

// SLOW(>=2s): three dismissed threads seeded, then stepped forth and back in Done with the list hidden.
test("in Done with the list hidden j and k open the next and the previous item with the focus in the pane, and Escape shows the list with the focus on the open item's row", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "HIDE", name: "Hide" });
  const issue = await createIssue({ project: "HIDE", title: "Lease drill" });
  await seedDismissedThreads({ count: 3, issueKey: issue.key, prefix: "Drill" });
  const rows = await openWithListHidden(page, "/?show=done", 3);

  await nextFrames(page);
  for (const [key, at] of [
    ["j", 1],
    ["j", 2],
    ["k", 1],
  ] as const) {
    await page.keyboard.press(key);
    await expect(
      inboxPane(page).locator(`[data-inbox-dismiss="${rows[at]}"]`),
      `${key} opens item ${at + 1}`
    ).toBeVisible();
    await expectFocusInPane(page, `${key} keeps the focus in the pane`);
    await expectListHidden(page);
  }

  await page.keyboard.press("Escape");
  await expectListShown(page);
  await expect(inboxRow(page, rows[1] ?? ""), "the open item's row has the focus").toBeFocused();
});

// SLOW(>=2s): forty dismissed threads seeded, then the list of Done hidden and shown.
test("in Done the list stands where the reader left it after it is hidden and shown", async ({
  page,
}) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "HIDE", name: "Hide" });
  const issue = await createIssue({ project: "HIDE", title: "Lease drill" });
  await seedDismissedThreads({ count: 40, issueKey: issue.key, prefix: "Drill" });
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/?show=done");
  const rows = page.locator("[data-inbox-row]");
  await expect(selectedRow(page), "the list is drawn").toBeVisible();
  await rows.nth(20).evaluate((row) => row.scrollIntoView({ block: "center" }));
  await nextFrames(page);
  const open = await rows.evaluateAll((all) =>
    all.find((row) => row.getBoundingClientRect().top > 400)?.getAttribute("data-inbox-row")
  );
  const row = inboxRow(page, open ?? "");
  await row.locator("time").first().click();
  await expect(row).toHaveAttribute("data-inbox-selected", "true");
  await nextFrames(page);
  const top = () => row.evaluate((one) => Math.round(one.getBoundingClientRect().top));
  const before = await top();

  await listButton(page, "Hide the list").click();
  await expectListHidden(page);
  await nextFrames(page);
  await listButton(page, "Show the list").click();
  await expectListShown(page);
  await nextFrames(page);
  expect(await top(), "the open row is where the reader left it").toBe(before);
});

const LONG_DONE = 260;

for (const { phone, width } of [
  { phone: false, width: 1440 },
  { phone: true, width: 390 },
]) {
  const undrawn = phone ? "an item open in the list's place" : "the list hidden";
  const tag = phone ? " @phone" : "";
  const openItem = (page: Page) => page.locator("[data-inbox-reading-row]");

  const openDone = async (page: Page, item: string) => {
    await page.setViewportSize({ height: phone ? 844 : 900, width });
    await page.goto(`/?show=done&item=${encodeURIComponent(item)}`);
    if (!phone) await listButton(page, "Hide the list").click();
    await expect(openItem(page), "the item stands without its list").toHaveAttribute(
      "data-inbox-reading-row",
      item
    );
    await expect(page.locator("[data-inbox-row]").first(), "the list is not drawn").toBeHidden();
  };

  const seedLongDone = async () => {
    await setLiveSessions([THREAD_SESSION]);
    await createProject({ key: "HIDE", name: "Hide" });
    const issue = await createIssue({ project: "HIDE", title: "Lease drill" });
    await seedDismissedThreads({ count: LONG_DONE, issueKey: issue.key, prefix: "Drill" });
    const first = await listMyReplies({ kind: INBOX_THREAD_KINDS, state: "dismissed" });
    const loaded = pageIds(first);
    expect(first.next_cursor, "Done is longer than its first page").toBeTruthy();
    expect(loaded.length).toBeLessThan(LONG_DONE);
    return loaded;
  };

  // SLOW(>=2s): 260 dismissed threads seeded, then each of them opened by one press of j.
  test(`in Done at ${width} px with ${undrawn}, j opens each of 260 items${tag}`, async ({
    page,
  }) => {
    test.setTimeout(120_000);
    const loaded = await seedLongDone();
    await openDone(page, loaded[0] ?? "");
    const opened = [loaded[0] ?? ""];
    while (opened.length < LONG_DONE) {
      await page.keyboard.press("j");
      const next = await page
        .waitForFunction(
          (was) => {
            const now = document
              .querySelector("[data-inbox-reading-row]")
              ?.getAttribute("data-inbox-reading-row");
            return now != null && now !== was ? now : null;
          },
          opened.at(-1),
          { timeout: 5_000 }
        )
        .then((found) => found.jsonValue())
        .catch(() => null);
      if (next === null) break;
      opened.push(next);
    }
    expect(new Set(opened).size, "the items j opened").toBe(LONG_DONE);
  });

  // SLOW(>=2s): 260 dismissed threads seeded, then the read of the second page refused, on the way to its end and on a press of j.
  test(`in Done at ${width} px with ${undrawn}, a failed read of the next page is told in view, and j on the last loaded item reads it again and goes on${tag}`, async ({
    page,
  }) => {
    const loaded = await seedLongDone();
    let refused = 0;
    let refuses = true;
    await page.route("**/api/v1/me/replies?**", (route) => {
      if (!refuses || dismissedPageQuery(route.request())?.has("cursor") !== true) {
        return route.fallback();
      }
      refused += 1;
      return route.fulfill({ json: { error: "the page is refused" }, status: 400 });
    });
    const last = loaded.at(-1) ?? "";
    await openDone(page, last);
    const told = page.locator("[data-done-dismissed-failed]");
    await expect(told, "the page says the read failed").toBeInViewport();
    const requests = refused;

    await page.keyboard.press("j");
    await expect
      .poll(() => refused, { message: "j reads the page again, once", timeout: 15_000 })
      .toBe(2 * requests);
    await expect(told, "the page still says so").toBeInViewport();
    await expect(openItem(page), "the item stays open").toHaveAttribute(
      "data-inbox-reading-row",
      last
    );

    refuses = false;
    await page.keyboard.press("j");
    await expect(openItem(page), "j goes on to the next page").not.toHaveAttribute(
      "data-inbox-reading-row",
      last
    );
    expect(loaded).not.toContain(await openItem(page).getAttribute("data-inbox-reading-row"));
    await expect(told, "the page says nothing failed").toHaveCount(0);
  });
}
