/** @stack stub The rows read only what the browser draws from one fixed answer of the fake. */
import { expect, type Locator, type Page } from "@playwright/test";

import { commandBarScenario } from "./fake/scenarios/command-bar";
import { askThread } from "./fake/world";
import { fixtured } from "./stub/fixtures/fixtured";

const scenario = commandBarScenario();

const MORE_ISSUES = 30;

const test = fixtured(scenario.endpoints, () => {
  const start = Date.parse(scenario.world.at);
  const author = { id: scenario.world.signedInAs.login, kind: "user" as const };
  return {
    ...scenario.world,
    threads: [
      ...scenario.world.threads,
      ...Array.from({ length: MORE_ISSUES }, (_, index) =>
        askThread({
          at: new Date(start - (200 + index) * 60_000).toISOString(),
          author,
          id: `019a2c01-0000-7000-8000-0000000002${String(index).padStart(2, "0")}`,
          issue: { key: `CORE-${20 + index}`, project: "CORE", title: `Deck log ${index + 1}` },
          options: ["Yes", "No"],
          question: `Is deck log ${index + 1} done?`,
          readThrough: 0,
          replies: [],
        })
      ),
    ],
  };
});

async function wholeTable(page: Page, isMobile: boolean): Promise<Locator> {
  await page.goto("/");
  if (isMobile) await page.getByRole("button", { name: "Open navigation" }).click();
  await page
    .getByRole("button", { name: /^search/iu })
    .first()
    .click();
  const bar = page.getByRole("dialog", { name: "Search" });
  await bar.getByRole("combobox").fill("Which issues wait on the lease handover?");
  await expect(bar.locator("#search-option-ask"), "the Ask row chosen for Enter").toHaveAttribute(
    "aria-selected",
    "true"
  );
  await page.keyboard.press("Enter");
  await page.getByTestId("going-block-show-all").click();
  const whole = page.getByRole("dialog", { name: /^Issues in this Dispatch/u });
  await expect(whole, "the whole table").toBeVisible();
  return whole;
}

function onTopAtCentre(whole: Locator): Promise<boolean> {
  return whole.evaluate((dialog) => {
    const box = dialog.getBoundingClientRect();
    const top = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
    return top !== null && dialog.contains(top);
  });
}

test("the whole table lies over the page, and its head stays on top of the rows that scroll under it @webkit @firefox", async ({
  page,
}) => {
  const whole = await wholeTable(page, false);
  expect(await onTopAtCentre(whole), "the whole table at its centre").toBe(true);
  const search = page.getByRole("button", { includeHidden: true, name: /^search/iu }).first();
  const covered = await search.evaluate((button) => {
    const box = button.getBoundingClientRect();
    const top = document.elementFromPoint(box.left + box.width / 2, box.top + box.height / 2);
    return top !== null && !button.contains(top);
  });
  expect(covered, "the page's Search button under the whole table's backdrop").toBe(true);

  const head = whole.locator("thead");
  await whole.locator("tbody tr").nth(4).hover();
  await page.mouse.wheel(0, 240);
  await expect
    .poll(
      () =>
        head.evaluate((thead) => {
          const box = thead.getBoundingClientRect();
          const rows = [...(thead.parentElement?.querySelectorAll("tbody tr") ?? [])];
          return {
            headOnTop: [0.05, 0.25, 0.5, 0.75, 0.95].map((part) => {
              const top = document.elementFromPoint(
                box.left + box.width * part,
                box.top + box.height / 2
              );
              return top !== null && thead.contains(top);
            }),
            rowUnderHead: rows.some((row) => {
              const at = row.getBoundingClientRect();
              return at.top < box.bottom && at.bottom > box.top;
            }),
          };
        }),
      { message: "the head across its width, and a row scrolled under it" }
    )
    .toEqual({ headOnTop: [true, true, true, true, true], rowUnderHead: true });
});

test("on a phone the whole table fills the screen's width and lies over the sheet @phone @phone-only", async ({
  page,
}) => {
  const whole = await wholeTable(page, true);
  expect(await onTopAtCentre(whole), "the whole table at its centre").toBe(true);
  const width = await whole.evaluate((dialog) => {
    const box = dialog.getBoundingClientRect();
    return { left: box.left, right: box.right, screen: document.documentElement.clientWidth };
  });
  expect(width, "the whole table's sides against the screen's").toEqual({
    left: 0,
    right: width.screen,
    screen: width.screen,
  });
});
