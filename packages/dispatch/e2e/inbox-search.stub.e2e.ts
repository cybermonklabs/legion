/** @stack stub
 *  The Inbox's search box (INFRA-963): one field beside the assignee filter that keeps the rows
 *  holding every word a reader types and drops the rest, matching an ask's issue key, its issue
 *  title, the name of the document it stands on where it has no issue, its question and its
 *  author, whatever the case.
 *
 *  Every row here reads what the page draws over one answer - which rows are left, what the
 *  counts say, where the focus is and what the address holds - so each runs against a recording
 *  rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 *  The one row of the family that holds a write open and lets it through stayed in
 *  `inbox-search.e2e.ts`.
 *
 *  Two seeds: the file's own eight questions, and the three the last row needs, which must have
 *  the kept question standing above both rows the text leaves.
 */
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools";
import { expect } from "@playwright/test";

import { createAsk, createIssue, createProject } from "./api";
import {
  closeAssigneeFilter,
  inboxSearchBox,
  openAssigneeFilter,
  pickAssignee,
  searchInbox,
} from "./inbox-filter";
import { inboxPane, inboxRow, paneScroller, selectedRow, selectRow } from "./inbox-pane";
import {
  AUDITOR,
  emptyState,
  INBOX,
  openInbox,
  PLANNER,
  rows,
  SILENT_SESSION,
  seedInbox,
} from "./inbox-search";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses({
  project: "stub",
  request: "GET //stub/api/v2/me/inbox",
  row: "inbox search › Clear agent filter keeps the typed text and the list it narrows",
});

const test = stubbed(seedInbox);

test.use({ abortsUnanswered });

test.describe("inbox search", () => {
  test("the header holds one Search asks box, which `f` puts the focus in", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.listed);

    const box = inboxSearchBox(page);
    await expect(box).toHaveCount(1);
    await expect(box).toHaveValue("");
    await expect(box).toHaveAttribute("placeholder", "Search");
    await expect(box).toHaveAttribute("maxlength", String(SEARCH_QUERY_MAX));
    await expect(box).toHaveAttribute("title", `At most ${SEARCH_QUERY_MAX} characters`);

    await openAssigneeFilter(page);
    await expect(page.getByRole("combobox", { name: "Search people" })).toBeVisible();
    await expect(page.getByRole("searchbox", { name: "Search asks" })).toHaveCount(1);
    await closeAssigneeFilter(page);

    await page.locator("body").focus();
    await page.keyboard.press("f");
    await expect(box).toBeFocused();
    await expect(box).toHaveValue("");

    await page.keyboard.type("drift");
    await expect(box).toHaveValue("drift");
    await expect(box).toHaveAttribute(
      "title",
      new RegExp(`At most ${SEARCH_QUERY_MAX} characters`)
    );
    await expect(box).toBeFocused();
    await expect(rows(page)).toHaveCount(2);
  });

  test("two words keep the rows holding both, matched on the key, the title, the question and the author", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.listed);

    await searchInbox(page, "ledger");
    await expect(rows(page)).toHaveCount(4);
    await searchInbox(page, "ledger lease");
    await expect(rows(page)).toHaveCount(1);
    await expect(inboxRow(page, scene.retryAskId)).toBeVisible();

    await searchInbox(page, "LEDGER Lease");
    await expect(rows(page)).toHaveCount(1);
    await expect(inboxRow(page, scene.retryAskId)).toBeVisible();

    await searchInbox(page, "drift");
    await expect(rows(page)).toHaveCount(2);
    await searchInbox(page, "clock drift");
    await expect(rows(page)).toHaveCount(1);
    await expect(inboxRow(page, scene.clockAskId)).toBeVisible();

    await searchInbox(page, "cold");
    await expect(rows(page)).toHaveCount(2);
    await searchInbox(page, "cold pass");
    await expect(rows(page)).toHaveCount(1);
    await expect(inboxRow(page, scene.replayAskId)).toBeVisible();

    await searchInbox(page, "nightly planner");
    await expect(rows(page)).toHaveCount(5);
    for (const askId of [
      scene.clockAskId,
      scene.budgetAskId,
      scene.replayAskId,
      scene.windowAskId,
      scene.runbookAskId,
    ]) {
      await expect(inboxRow(page, askId)).toBeVisible();
    }

    await searchInbox(page, "e2e-morning-auditor");
    await expect(rows(page)).toHaveCount(2);
    await expect(inboxRow(page, scene.retryAskId)).toBeVisible();
    await expect(inboxRow(page, scene.wakeAskId)).toBeVisible();

    await searchInbox(page, "lease");
    await expect(rows(page)).toHaveCount(2);
    await searchInbox(page, "bob lease");
    await expect(rows(page)).toHaveCount(1);
    await expect(inboxRow(page, scene.leaseAskId)).toBeVisible();

    const card = inboxPane(page).getByTestId(`ask-${scene.leaseAskId}`);
    await expect(card.locator("[data-ask-byline] [data-agent-name]")).toHaveAttribute(
      "data-agent-state",
      "not-running"
    );
    await expect(card.getByRole("button", { name: /^Reaches \d+$/ })).toBeVisible();
  });

  test("the row last clicked and the row under the pointer drop with the rest", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.listed);

    await selectRow(page, scene.clockAskId);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", scene.clockAskId);

    const pointed = inboxRow(page, scene.leaseAskId);
    await expect(pointed).toBeVisible();
    const box = await pointed.boundingBox();
    if (box === null) {
      throw new Error("the Inbox drew no box for the row the pointer was to rest on");
    }
    await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
    await expect(pointed).toBeVisible();

    await searchInbox(page, "cold pass");
    await expect(rows(page)).toHaveCount(1);
    await expect(inboxRow(page, scene.clockAskId)).toHaveCount(0);
    await expect(inboxRow(page, scene.leaseAskId)).toHaveCount(0);
    await expect(inboxRow(page, scene.replayAskId)).toBeVisible();
  });

  test("the text narrows inside the assignee filter, ?agent= and ?section=needs-you, and leaves the sections above the bands alone", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.listed);

    const credentials = page.getByRole("region", { name: "Credential requests" });
    const blocked = page.getByRole("button", { name: /^Blocked on you: 5 items/ });
    await expect(credentials.getByRole("link")).toHaveCount(1);
    await expect(credentials.getByRole("link")).toContainText("LEDGER_API_KEY");
    await expect(blocked).toBeVisible();

    await pickAssignee(page, "bob");
    await closeAssigneeFilter(page);
    await expect(rows(page)).toHaveCount(2);
    await searchInbox(page, "window first");
    await expect(rows(page)).toHaveCount(1);
    await expect(inboxRow(page, scene.windowAskId)).toBeVisible();
    await expect(credentials.getByRole("link")).toHaveCount(1);
    await expect(blocked).toBeVisible();

    await page.goto(`/?agent=${AUDITOR.actor.id}&assignee=everyone`);
    await expect(rows(page)).toHaveCount(2);
    await searchInbox(page, "lease");
    await expect(rows(page)).toHaveCount(1);
    await expect(inboxRow(page, scene.retryAskId)).toBeVisible();

    await page.goto("/?section=needs-you&assignee=everyone");
    await expect(rows(page)).toHaveCount(7);
    await expect(inboxRow(page, scene.replayAskId)).toHaveCount(0);
    await searchInbox(page, "cold");
    await expect(rows(page)).toHaveCount(1);
    await expect(inboxRow(page, scene.leaseAskId)).toBeVisible();
    await expect(credentials.getByRole("link")).toHaveCount(1);
  });

  test("the band counts and the row ordinals count the narrowed list", async ({ page, scene }) => {
    await openInbox(page, scene.listed);
    await page.goto("/?group=waiting-on");

    const bandCount = async (band: string): Promise<number> => {
      const heading = await page
        .getByRole("button", { name: new RegExp(`^${band} \\(\\d+\\)$`) })
        .textContent();
      return Number(/\((\d+)\)/.exec(heading ?? "")?.[1]);
    };
    const waitingOnYou = page.locator('[data-inbox-section="human"]');
    const expectHeadingCountsRows = () =>
      expect
        .poll(async () => {
          const heading = await bandCount("Waiting on you");
          const drawnRows = await waitingOnYou.count();
          return heading === drawnRows ? "agree" : `${heading} in the heading, ${drawnRows} rows`;
        })
        .toBe("agree");

    await expect(page.getByRole("checkbox", { name: /^Select LEDGER-2, ask 1 of 3:/ })).toHaveCount(
      1
    );
    for (const index of [2, 3]) {
      await expect(
        page.getByRole("checkbox", { name: new RegExp(`^Select LEDGER-2, ask ${index} of 3:`) })
      ).toHaveCount(1);
    }
    await expectHeadingCountsRows();
    const drawn = await rows(page).count();

    await searchInbox(page, "ledger auditor");
    await expect(rows(page)).toHaveCount(2);
    await expect(waitingOnYou).toHaveCount(2);
    await expect.poll(() => bandCount("Waiting on you")).toBe(2);
    for (const index of [1, 2]) {
      await expect(
        page.getByRole("checkbox", { name: new RegExp(`^Select LEDGER-2, ask ${index} of 2:`) })
      ).toHaveCount(1);
    }
    await expect(page.getByRole("checkbox", { name: /^Select LEDGER-2, ask 3 of 3:/ })).toHaveCount(
      0
    );

    await searchInbox(page, "");
    await expect(rows(page)).toHaveCount(drawn);
    await expectHeadingCountsRows();
  });

  test("a marked row the box hides leaves the bulk count and comes back marked", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.listed);

    await selectRow(page, scene.clockAskId);
    await page.keyboard.press("x");
    const bar = page.getByRole("toolbar", { name: "Selected rows" });
    await expect(bar).toContainText("1 selected");
    await expect(inboxRow(page, scene.clockAskId).getByRole("checkbox")).toBeChecked();

    await searchInbox(page, "cold pass");
    await expect(inboxRow(page, scene.clockAskId)).toHaveCount(0);
    await expect(bar).toHaveCount(0);

    await searchInbox(page, "");
    await expect(rows(page)).toHaveCount(8);
    await expect(inboxRow(page, scene.clockAskId).getByRole("checkbox")).toBeChecked();
    await expect(bar).toContainText("1 selected");
  });

  test("text matching no row says so ahead of every other empty line", async ({ page, scene }) => {
    await page.goto("/?assignee=carol");
    await expect(page.getByRole("region", { name: "Credential requests" })).toBeVisible();
    await expect(rows(page)).toHaveCount(0);
    await expect(emptyState(page)).toHaveText(/^Nothing matches these filters/);
    await expect(
      emptyState(page).getByRole("button", { exact: true, name: "Clear filters" })
    ).toBeVisible();

    await page.goto("/?assignee=carol&q=zzzq");
    await expect(rows(page)).toHaveCount(0);
    await expect(emptyState(page)).toHaveText("Nothing matches this text");
    await expect(page.getByRole("region", { name: "Credential requests" })).toBeVisible();

    await page.goto(`/?agent=${SILENT_SESSION}&assignee=everyone`);
    await expect(rows(page)).toHaveCount(0);
    await expect(emptyState(page)).toContainText("No open asks from");

    await page.goto(`/?agent=${SILENT_SESSION}&assignee=everyone&q=zzzq`);
    await expect(rows(page)).toHaveCount(0);
    await expect(emptyState(page)).toHaveText("Nothing matches this text");

    await openInbox(page, scene.listed);
    await searchInbox(page, "zzzq");
    await expect(rows(page)).toHaveCount(0);
    await expect(emptyState(page)).toHaveText("Nothing matches this text");
  });

  test("the box keeps the focus through a word that matches no row", async ({ page, scene }) => {
    await openInbox(page, scene.listed);
    const box = inboxSearchBox(page);
    await page.keyboard.press("f");
    await expect(box).toBeFocused();

    await page.keyboard.type("ledger");
    await expect(rows(page)).toHaveCount(4);

    await page.keyboard.type("z");
    await expect(rows(page)).toHaveCount(0);
    await expect(emptyState(page)).toHaveText("Nothing matches this text");
    await expect(box).toBeFocused();

    await page.keyboard.type("q");
    await expect(box).toHaveValue("ledgerzq");
    await page.keyboard.press("Backspace");
    await page.keyboard.press("Backspace");
    await expect(box).toHaveValue("ledger");
    await expect(rows(page)).toHaveCount(4);
  });

  test("a question on a project document is found by a word of the document's name", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.listed);

    await searchInbox(page, "mirror");
    await expect(rows(page)).toHaveCount(4);

    await searchInbox(page, "runbook");
    await expect(rows(page)).toHaveCount(1);
    await expect(inboxRow(page, scene.runbookAskId)).toBeVisible();

    await searchInbox(page, "mirror runbook");
    await expect(rows(page)).toHaveCount(1);
    const row = inboxRow(page, scene.runbookAskId);
    await expect(row).toBeVisible();
    await expect(row.getByRole("link", { name: "Mirror runbook" })).toBeVisible();
  });

  test("the typed text rides in the address, cut to the cap, and survives a reload and `j`", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.listed);

    await searchInbox(page, "ledger lease");
    await expect(rows(page)).toHaveCount(1);
    await expect.poll(() => new URL(page.url()).searchParams.get("q")).toBe("ledger lease");

    await inboxSearchBox(page).fill("x".repeat(SEARCH_QUERY_MAX + 1));
    await expect
      .poll(() => new URL(page.url()).searchParams.get("q")?.length)
      .toBe(SEARCH_QUERY_MAX);
    await expect(inboxSearchBox(page)).toHaveValue("x".repeat(SEARCH_QUERY_MAX));
    await expect(emptyState(page)).toHaveText("Nothing matches this text");

    await searchInbox(page, "ledger");
    await expect(rows(page)).toHaveCount(4);
    await page.reload();
    await expect(rows(page)).toHaveCount(4);
    await expect(inboxSearchBox(page)).toHaveValue("ledger");
    await expect(inboxRow(page, scene.clockAskId)).toBeVisible();

    await selectRow(page, scene.clockAskId);
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", scene.clockAskId);
    await page.keyboard.press("j");
    await expect(selectedRow(page)).not.toHaveAttribute("data-inbox-row", scene.clockAskId);
    await expect(rows(page)).toHaveCount(4);
    await expect(inboxSearchBox(page)).toHaveValue("ledger");
    expect(new URL(page.url()).searchParams.get("q")).toBe("ledger");
  });

  test("Clear agent filter keeps the typed text and the list it narrows", async ({
    page,
    scene,
  }) => {
    await page.goto(`/?agent=${AUDITOR.actor.id}&q=lease&assignee=everyone`);
    await expect(rows(page)).toHaveCount(1);
    await expect(inboxRow(page, scene.retryAskId)).toBeVisible();
    await expect(inboxSearchBox(page)).toHaveValue("lease");

    const clear = page.getByRole("button", { name: "Remove Asks from Morning auditor filter" });
    await expect(clear).toHaveText("Asks from Morning auditor×");
    const threads = page.waitForResponse((response) => {
      const url = new URL(response.url());
      return url.pathname === "/api/v2/me/inbox" && url.search === "";
    });
    await clear.click();
    expect(await (await threads).finished(), "the threads half's read is answered").toBeNull();

    await expect(
      page.getByRole("button", { name: "Remove Asks from Morning auditor filter" })
    ).toHaveCount(0);
    await expect(inboxSearchBox(page)).toHaveValue("lease");
    await expect(rows(page)).toHaveCount(2);
    await expect(inboxRow(page, scene.retryAskId)).toBeVisible();
    await expect(inboxRow(page, scene.leaseAskId)).toBeVisible();
    const address = new URL(page.url()).searchParams;
    expect(address.get("q")).toBe("lease");
    expect(address.get("agent")).toBeNull();
  });

  test("Escape leaves the box for the selected row, and clearing it restores every row", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.listed);

    await selectRow(page, scene.budgetAskId);
    await page.locator("body").focus();
    await page.keyboard.press("f");
    await expect(inboxSearchBox(page)).toBeFocused();
    await searchInbox(page, "ledger auditor");
    await expect(rows(page)).toHaveCount(2);

    await inboxSearchBox(page).focus();
    await page.keyboard.press("Escape");
    await expect(selectedRow(page)).toBeFocused();
    await expect(inboxSearchBox(page)).toHaveValue("ledger auditor");

    await searchInbox(page, "");
    await expect(rows(page)).toHaveCount(8);
    for (const askId of [scene.clockAskId, scene.leaseAskId, scene.runbookAskId]) {
      await expect(inboxRow(page, askId)).toBeVisible();
    }
  });

  test("Escape leaves a column held open over a hidden row for the row `l` was pressed on", async ({
    page,
    scene,
  }) => {
    await openInbox(page, scene.listed);

    const typed = "The ledger, once the lease settles.";
    await selectRow(page, scene.clockAskId);
    const answer = page.locator("[data-ask-answer]");
    await expect(answer).toHaveCount(1);
    await answer.fill(typed);

    await inboxSearchBox(page).focus();
    await searchInbox(page, "ledger auditor");
    await expect(rows(page)).toHaveCount(2);
    await expect(inboxRow(page, scene.clockAskId)).toHaveCount(0);
    await expect(selectedRow(page)).toHaveCount(0);
    await expect(answer).toHaveValue(typed);

    await page.keyboard.press("Escape");
    await expect(rows(page).first()).toBeFocused();
    const landedId = await rows(page).first().getAttribute("data-inbox-row");
    const landed = inboxRow(page, landedId ?? "");
    await page.keyboard.press("l");
    await expect(paneScroller(page)).toBeFocused();

    await expect(selectedRow(page)).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(landed).toBeFocused();
    await expect(answer).toHaveValue(typed);
  });
});

const stepped = stubbed(async () => {
  await createProject({ key: "STEP", name: "Step service" });
  const replayIssue = await createIssue({ project: "STEP", title: "Cold replay" });
  await createAsk(replayIssue.key, { question: "Does a cold start need a second pass?" }, PLANNER);
  const leaseIssue = await createIssue({ project: "STEP", title: "Cold lease handover" });
  await createAsk(leaseIssue.key, { question: "Who holds the cold lease?" }, PLANNER);
  const topIssue = await createIssue({ project: "STEP", title: "Ledger clock drift" });
  const top = await createAsk(
    topIssue.key,
    { question: "Which source of truth does the ledger read at startup?" },
    PLANNER
  );
  return { top: top.id };
});

stepped.describe("inbox search", () => {
  stepped(
    "a step that moves nothing inside a held column leaves Escape its way back",
    async ({ page, scene }) => {
      await page.goto(INBOX);
      await expect(rows(page)).toHaveCount(3);
      await expect(rows(page).first()).toHaveAttribute("data-inbox-row", scene.top);

      const typed = "The ledger, once the lease settles.";
      await selectRow(page, scene.top);
      const answer = page.locator("[data-ask-answer]");
      await expect(answer).toHaveCount(1);
      await answer.fill(typed);

      await searchInbox(page, "cold");
      await expect(rows(page)).toHaveCount(2);
      await expect(inboxRow(page, scene.top)).toHaveCount(0);
      await expect(selectedRow(page)).toHaveCount(0);

      await page.keyboard.press("Escape");
      await expect(rows(page).first()).toBeFocused();
      const landedId = await rows(page).first().getAttribute("data-inbox-row");
      const landed = inboxRow(page, landedId ?? "");
      await page.keyboard.press("l");
      await expect(paneScroller(page)).toBeFocused();

      await page.keyboard.press("k");
      await expect(paneScroller(page)).toBeFocused();
      await expect(selectedRow(page)).toHaveCount(0);

      await page.keyboard.press("Escape");
      await expect(landed).toBeFocused();
      await expect(answer).toHaveValue(typed);
    }
  );
});

test.describe("inbox search without a reading column", () => {
  test("the box narrows the short rows at 1022 px and at 390 px", async ({ page, scene }) => {
    for (const size of [
      { height: 900, width: PHONE_LAYOUT_WIDTH },
      { height: 844, width: 390 },
    ]) {
      await page.setViewportSize(size);
      await page.goto(INBOX);
      await expect(rows(page)).toHaveCount(8);
      await expect(page.getByTestId("inbox-pane")).toHaveCount(0);

      await searchInbox(page, "ledger lease");
      await expect(rows(page)).toHaveCount(1);
      await expect(inboxRow(page, scene.retryAskId)).toBeVisible();
      await expect(
        inboxRow(page, scene.retryAskId).getByText("How many attempts before the lease")
      ).toBeVisible();
      expect(new URL(page.url()).searchParams.get("q")).toBe("ledger lease");

      await searchInbox(page, "zzzq");
      await expect(emptyState(page)).toHaveText("Nothing matches this text");

      await searchInbox(page, "");
      await expect(rows(page)).toHaveCount(8);
    }
  });

  test("the drawer's box narrows its own list, writes no address, and leaves `l` idle", async ({
    page,
    scene,
  }) => {
    await page.goto("/agents");
    await expect(page.getByRole("heading", { name: "Agents" })).toBeVisible();
    await page.locator("body").focus();
    await page.keyboard.press("i");

    const drawer = page.getByRole("dialog", { name: "Inbox" });
    await expect(drawer).toBeVisible();
    const drawerRows = drawer.locator("[data-inbox-row]");
    await expect(drawerRows).toHaveCount(4);
    await expect(drawer.getByTestId("inbox-pane")).toHaveCount(0);
    await expect(drawer.locator("[data-inbox-selected]")).toHaveCount(0);

    const box = drawer.getByRole("searchbox", { name: "Search asks" });
    await box.fill("ledger auditor");
    await expect(drawerRows).toHaveCount(2);
    await expect(drawer.locator(`[data-inbox-row="${scene.retryAskId}"]`)).toBeVisible();
    await expect(drawer.locator(`[data-inbox-row="${scene.wakeAskId}"]`)).toBeVisible();
    await expect(page).toHaveURL(/\/agents$/);
    expect(new URL(page.url()).searchParams.get("q")).toBeNull();

    await page.keyboard.press("Escape");
    await expect(drawerRows.first()).toBeFocused();
    await page.keyboard.press("j");
    const walked = drawerRows.nth(1);
    await expect(walked).toBeFocused();
    await page.keyboard.press("l");
    await expect(walked).toBeFocused();
    await expect(drawer).toBeVisible();

    await box.focus();
    await expect(box).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(drawer).toBeVisible();
    await expect(drawerRows.first()).toBeFocused();
    await expect(box).toHaveValue("ledger auditor");

    await box.fill("");
    await expect(drawerRows).toHaveCount(4);
    await expect(page).toHaveURL(/\/agents$/);
  });
});
