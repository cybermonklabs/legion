/** @stack stub
 *  The Inbox's thread rows: the Reply and Agent rows that stand in the one list
 *  beside the reader's open asks and approvals, and what the Type filter makes of them.
 *
 *  Each row reads what the page draws over one fixed list - the asks, the thread rows and the
 *  counts, each a builder's answer - so each runs against typed answers from the builders in
 *  `e2e/stub/answers/` rather than against a harness (packages/dispatch/e2e/stub/README.md,
 *  "The stubbed layer"). Two rows of this family stayed in `inbox-threads.e2e.ts`, each with
 *  its reason written there.
 *
 *  Three states (`states/inbox-threads.ts`), because the first row counts a whole Inbox of its
 *  own and the last reads one thread whose root its author deleted.
 *
 *  Everything here is made up: this repository is public, so nothing names a real person, host or
 *  project.
 */
import { expect } from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
import { control } from "./filters";
import { agentRowId, compactInboxLink, expectSidebarInboxCount, replyRowId } from "./inbox-threads";
import { openField } from "./inbox-view";
import { measureLayout } from "./layout-measure";
import {
  type InboxThreadsDeletedRootScene,
  type InboxThreadsRepliesScene,
  type InboxThreadsTwelveScene,
  LONG_LOGIN,
} from "./stub/answers/states/inbox-threads";
import { stubbed } from "./stub/stub-test";

// ---------------------------------------------------------------------------
// A1: the old Replies link, and the one Inbox count.
// ---------------------------------------------------------------------------

/** Two open asks waiting on the reader, one credential request, and three unread threads: the
 *  Inbox count is the sum of exactly those (`states/inbox-threads.ts`). */
const repliesList = stubbed<InboxThreadsRepliesScene>();

repliesList(
  "the old Replies address opens the Inbox on its Reply rows, under one Inbox count @pr",
  async ({ page, scene }) => {
    // The reading pane picks a Reply row and draws its thread, whose newest reply a second on
    // screen marks read (`useMarkThreadRead`), which would take one of the three unread threads
    // out of the count this row reads. The row's list leaves that mark unanswered
    // (`e2e/stub/answers/rows/inbox-threads.ts`), so a slow run counts what a fast one does; the
    // marks are the subject of `inbox-read-state.e2e.ts`.
    await page.goto("/replies");

    // The address is the Inbox narrowed to Comment and Message, and the filter says so in a token
    // for each. It is read parameter by parameter rather than whole: the reading pane writes its own
    // selection into the same address the moment it picks a row (`?item=reply:<thread id>`, which
    // A7 requires it to hold), so an assertion anchored at the end of the query string is a race
    // between the redirect and the pane.
    await expect(page).toHaveURL(
      (url) => url.pathname === "/" && url.searchParams.get("type") === "comment,message"
    );
    for (const type of ["Comment", "Message"]) {
      await expect(
        control(page, CONTROL.chip).and(
          page.getByRole("button", { name: `Remove Type: ${type} filter` })
        )
      ).toHaveCount(1);
    }
    const rows = page.locator("[data-inbox-row]");
    await expect(rows).toHaveCount(2);
    await expect(page.locator(`[data-inbox-row="${replyRowId(scene.comment)}"]`)).toBeVisible();
    await expect(page.locator(`[data-inbox-row="${replyRowId(scene.message)}"]`)).toBeVisible();

    // The sidebar has no Replies entry at all, and its Inbox entry carries the one count: two
    // asks, one credential request and three unread threads.
    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await expect(navigation.getByRole("link", { name: /Replies/ })).toHaveCount(0);
    await expectSidebarInboxCount(page, scene.counted);

    // Below 1280 px the same number is the compact header's one Inbox link - on a page that is
    // not the Inbox, where the header draws the count as a link to it rather than as plain text.
    await page.setViewportSize({ height: 900, width: 1024 });
    await page.goto("/agents");
    await expect(page.getByRole("heading", { name: "Agents" })).toBeVisible();
    await expect(compactInboxLink(page)).toHaveCount(1);
    await expect(compactInboxLink(page)).toHaveText(`Inbox ${scene.counted}`);
  }
);

// ---------------------------------------------------------------------------
// A2: one list of twelve rows, and the Type filter over it.
// ---------------------------------------------------------------------------

/** Twelve rows of every kind (`inbox-threads.ts#seedTwelve`, `states/inbox-threads.ts`). */
const test = stubbed<InboxThreadsTwelveScene>();

test("the Type filter counts and narrows the one list of asks, approvals, replies and agent messages @pr", async ({
  page,
  scene,
}) => {
  await page.goto("/");
  const rows = page.locator("[data-inbox-row]");
  await expect(rows).toHaveCount(12);

  // Every thread row is unread: a bold title and a dot of its own.
  const unread = page.locator("[data-inbox-row] [aria-label='Unread']");
  await expect(unread).toHaveCount(7);
  const threadTitle = page
    .locator(`[data-inbox-row="${replyRowId(scene.askThread)}"] a[data-inbox-owner]`)
    .first();
  await expect(threadTitle).toHaveClass(/font-semibold/);

  // The Send the session took as a turn of its live conversation is no row of the Inbox.
  await expect(page.locator(`[data-inbox-row="${agentRowId(scene.accepted)}"]`)).toHaveCount(0);

  // The Type field counts every type under the other four filters: the two question shapes add
  // to the three asks and the answered question's thread, and the other threads are counted as
  // the item each starts from.
  const options = await openField(page, "type");
  const counted = async (name: string): Promise<number> => {
    const label = await options
      .getByRole("option", { name: new RegExp(`^${name}, `) })
      .getAttribute("aria-label");
    return Number((label ?? "").replace(`${name}, `, "").replace(" rows", ""));
  };
  expect((await counted("Question")) + (await counted("Decision"))).toBe(4);
  expect(await counted("Approval")).toBe(2);
  expect(await counted("Comment")).toBe(2);
  expect(await counted("Message")).toBe(1);
  expect(await counted("Agent message")).toBe(3);

  // The search box narrows the values the popover lists.
  const search = page.getByRole("combobox", { name: "Search type" });
  await search.fill("comm");
  await expect(options.getByRole("option")).toHaveCount(1);
  await expect(options.getByRole("option").first()).toHaveAttribute(
    "aria-label",
    "Comment, 2 rows"
  );
  await search.fill("");

  // Each value alone lists only its own rows.
  for (const [value, name, count] of [
    ["approval", "Approval", 2],
    ["comment", "Comment", 2],
    ["message", "Message", 1],
    ["agent", "Agent message", 3],
  ] as const) {
    await options.getByRole("option", { name: new RegExp(`^${name}, `) }).click();
    await expect(rows).toHaveCount(count);
    await expect(page.locator(`[data-inbox-row] [data-inbox-kind="${value}"]`)).toHaveCount(count);
    await options.getByRole("option", { name: new RegExp(`^${name}, `) }).click();
    await expect(rows).toHaveCount(scene.listed);
  }

  // Two values together are the union, and a reload keeps what the reader chose.
  await options.getByRole("option", { name: /^Approval, / }).click();
  await options.getByRole("option", { name: /^Comment, / }).click();
  await expect(rows).toHaveCount(4);
  await expect(page).toHaveURL(/type=approval%2Ccomment/);
  await page.reload();
  await expect(rows).toHaveCount(4);
  await expect(page.getByRole("button", { name: "Remove Type: Approval filter" })).toHaveCount(1);
  await expect(page.getByRole("button", { name: "Remove Type: Comment filter" })).toHaveCount(1);
});

// ---------------------------------------------------------------------------
// A deleted root, deleted by a person whose name alone is wider than a phone.
// ---------------------------------------------------------------------------

/** A thread the reader wrote in, rooted on the note of a person whose login has no cap a phone's
 *  row can hold, which they then deleted. The deleted line names the deleting actor by its label,
 *  which for a person is the login itself, whole (`states/inbox-threads.ts`). */
const deletedRoot = stubbed<InboxThreadsDeletedRootScene>();

deletedRoot(
  "below 1280 px a deleted root's line ends in an ellipsis inside the row's title, however long the deleting name @phone @pr",
  async ({ page, scene }) => {
    // Below 1280 px with touch on, the title's link is an `inline-flex` touch target, so the
    // deleted line is a flex item of it, which the link's own ellipsis does not reach: the line
    // cuts itself. With a mouse the link keeps the display its own classes give it, and its own
    // ellipsis cuts the line, drawn inline as its text.
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto("/");
    const line = page.locator(`[data-inbox-row="${replyRowId(scene.root)}"] a [data-post-deleted]`);
    await expect(line).toContainText(LONG_LOGIN);
    const cut = await line.evaluate((element) => {
      const link = element.closest("a");
      if (link === null) throw new Error("the deleted line stands in no link");
      // The floor's `inline-flex`, which the row's flex line blockifies to `flex`.
      const flex = /^(inline-)?flex$/.test(getComputedStyle(link).display);
      const cutter = flex ? element : link;
      return {
        coarse: matchMedia("(any-pointer: coarse)").matches,
        ellipsis: getComputedStyle(cutter).textOverflow === "ellipsis",
        flex,
        overflows: cutter.scrollWidth > cutter.clientWidth,
        text: element.textContent,
        title: cutter.getAttribute("title"),
      };
    });
    expect(cut.flex, "the title's link is a flex box exactly where a pointer is coarse").toBe(
      cut.coarse
    );
    // The name is long enough to be cut, and it is cut inside the title, with its whole text as
    // the title of what cuts it.
    expect(cut.overflows, "the deleted line runs past its box").toBe(true);
    expect(cut.ellipsis, "the deleted line ends in an ellipsis").toBe(true);
    expect(cut.title).toBe(cut.text);
    // And the layout rule's own instrument finds nothing of it cut bare. A breach names its
    // element's text cut to 80 characters, so it is found by the line's opening words.
    const reading = await page.evaluate(measureLayout, { column: false });
    expect(
      reading.breaches.filter(
        (breach) => breach.kind === "clipped" && breach.text.includes("Deleted by")
      )
    ).toEqual([]);
  }
);
