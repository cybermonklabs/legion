/** @stack stub
 *  How the Inbox bands its rows by priority and by whose turn it is, and that the bands leave one
 *  flat keyboard list: what the page arranges out of one fixed answer, the Inbox's rows, which a
 *  builder states, so it runs against typed answers from the builders in `e2e/stub/answers/`
 *  rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 */
import { expect, type Page } from "@playwright/test";

import { inboxList, selectedRow } from "./inbox-pane";
import type { InboxGroupingScene } from "./stub/answers/states/inbox-grouping";
import { stubbed } from "./stub/stub-test";

/**
 * How the Inbox bands its one list (INFRA-450). The owner groups that once sat inside the turn
 * bands, and the jump a grouped header offered across them, are gone: the bands are a choice of
 * **Group by**, priority by default and the turn bands under **Waiting on**, and whichever is
 * chosen the rows stay one flat list the keyboard walks top to bottom.
 *
 * The row reads the bands and the walk the page draws over one list, so it runs against typed
 * answers rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed
 * layer").
 */

/**
 * Rows across three priority bands and both turn bands: a P0 issue's ask, three on a P2 issue
 * of which one has been handed back to its session, and a document's ask, which has no issue
 * and so no priority at all (`states/inbox-grouping.ts`).
 */
const test = stubbed<InboxGroupingScene>();

/** Every band heading the list is drawing, top to bottom, with its count. */
async function bandHeadings(page: Page): Promise<string[]> {
  return inboxList(page)
    .locator("h2 button")
    .evaluateAll((nodes) => nodes.map((node) => (node.textContent ?? "").trim()));
}

/** The ids the list is drawing, top to bottom, bands and all. */
async function inboxRows(page: Page): Promise<string[]> {
  return page
    .locator("[data-inbox-row]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-inbox-row") ?? ""));
}

test("the list bands by priority and by whose turn it is, and its rows stay one flat keyboard list @pr", async ({
  page,
  scene,
}) => {
  // The cleared filter, so the document's ask - which nobody holds - is listed beside the
  // issues' and every band is read over every row the server returned.
  await page.goto("/?assignee=everyone");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(scene.rows.length);

  // The default banding is the priority one: one band per priority the rows hold, highest
  // first, with the rows that have none last under their own heading.
  expect(await bandHeadings(page)).toEqual(["P0 (1)", "P2 (3)", "No priority (1)"]);

  // The turn bands are a choice of their own now, not the default, and they band the same
  // rows: the one handed back to its session stands apart from the four waiting on a person.
  await page.goto("/?assignee=everyone&group=waiting-on");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(scene.rows.length);
  expect(await bandHeadings(page)).toEqual(["Waiting on a person (4)", "Waiting on agents (1)"]);
  await expect(page.locator(`[data-inbox-row="${scene.handed}"]`)).toHaveAttribute(
    "data-inbox-section",
    "agent"
  );
  await expect(page.locator(`[data-inbox-row="${scene.unbanded}"]`)).toHaveAttribute(
    "data-inbox-section",
    "human"
  );

  // Whatever the banding, the rows are one list: the Inbox selects its first row, `j` walks
  // down it and `k` walks back up, across every band heading on the way. The count above
  // waited for every row of the scene, so the list read here is the whole of it.
  const forward = await inboxRows(page);
  await page.locator("body").focus();
  for (const [index, id] of forward.entries()) {
    if (index > 0) await page.keyboard.press("j");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", id);
  }
  for (const [index, id] of [...forward].reverse().entries()) {
    if (index > 0) await page.keyboard.press("k");
    await expect(selectedRow(page)).toHaveAttribute("data-inbox-row", id);
  }
});
