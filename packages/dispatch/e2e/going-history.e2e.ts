/** @stack real The command bar's History on the real server: a conversation of two turns is listed
 *  for its person, reopens with both turns, and undoes the earlier one; and a plan left waiting
 *  reaches the Inbox, where it is opened and approved. */
import { createIssue, createProject, getIssue } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { TYPEFACE } from "./issue-page-typeface";
import { pressOnceTheShellListens } from "./keyboard";
import { modKey } from "./keyboard-palette";
import { expect, type Locator, type Page, type TestInfo, test } from "./test";

function bar(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" });
}

function box(page: Page): Locator {
  return bar(page).getByRole("combobox");
}

async function priorityOf(key: string): Promise<number | null | undefined> {
  return (await getIssue(key)).priority;
}

async function familyOf(what: Locator): Promise<string> {
  return what.evaluate((node) => getComputedStyle(node).fontFamily.replaceAll('"', ""));
}

async function shots(page: Page, info: TestInfo, name: string): Promise<string[]> {
  const taken: string[] = [];
  for (const scheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme: scheme });
    const path = info.outputPath(`${name}-${info.project.name}-${scheme}.png`);
    await page.screenshot({ fullPage: true, path });
    await info.attach(`${name} (${info.project.name}, ${scheme})`, {
      contentType: "image/png",
      path,
    });
    taken.push(path);
  }
  await page.emulateMedia({ colorScheme: "light" });
  return taken;
}

async function askForP1(page: Page, key: string, turn: "first" | "follow-up"): Promise<void> {
  await setDecisions({ picks: { [`priority:${key}`]: "1" }, yes: ["op:priority"] });
  await box(page).fill(`set ${key} to P1`);
  if (turn === "first") {
    await expect(bar(page).getByRole("option").first(), "the Do row for a change").toHaveId(
      "search-option-do"
    );
  }
  await page.keyboard.press("Enter");
  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(plan.getByRole("checkbox")).toHaveCount(1);
  const approve = plan.getByRole("button", { name: "Approve 1 change" });
  await expect(approve).toBeEnabled();
  await approve.click();
  await expect(bar(page).locator("[data-plan-foot]").last()).toContainText("Made 1 change");
}

test("the command bar's History lists the conversation, reopens both turns and undoes the earlier one @phone", async ({
  page,
}, info) => {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake",
    "the server makes changes only with a writing model: DISPATCH_E2E_MODELS=fake"
  );
  await createProject({ key: "CORE", name: "Core" });
  const hull = (await createIssue({ project: "CORE", title: "Hull plating survey" })).key;
  const sextant = (await createIssue({ project: "CORE", title: "Sextant calibration" })).key;

  await page.goto(`/issues/${hull}`);
  await expect(page.getByRole("heading", { name: "Hull plating survey" })).toBeVisible();
  const shellFont = await familyOf(page.getByRole("heading", { name: "Hull plating survey" }));
  expect(shellFont.split(", ")[0], "the typeface every Dispatch page draws in").toBe(TYPEFACE);
  await pressOnceTheShellListens(page, `${await modKey(page)}+k`);
  await expect(bar(page), "the bar after Ctrl+K").toBeVisible();
  await askForP1(page, hull, "first");
  await askForP1(page, sextant, "follow-up");
  expect(await priorityOf(hull), "the first turn's issue").toBe(1);
  expect(await priorityOf(sextant), "the follow-up's issue").toBe(1);

  const toHistory = bar(page).getByRole("button", { name: "History" });
  await expect(toHistory, "the History button in the bar's head").toBeVisible();
  await toHistory.click();
  await page.waitForURL(/\/command-bar$/u);
  await expect(bar(page), "the bar after History").toHaveCount(0);

  const list = page.getByTestId("command-bar-history");
  await expect(list.getByRole("heading", { name: "Command bar" })).toBeVisible();
  await expect(list).toContainText("Only you see them.");
  const row = list.locator("[data-conversation]");
  await expect(row, "one conversation for the two turns").toHaveCount(1);
  await expect(row, "the words the conversation opened with").toContainText(`set ${hull} to P1`);
  await expect(row.locator("[data-conversation-state]"), "its state").toHaveText("done");
  await expect(row, "where it was asked").toContainText(`on ${hull}`);
  expect(
    await familyOf(list.getByRole("heading", { name: "Command bar" })),
    "History draws its heading in the shell's own font, not a plain or monospace default"
  ).toBe(shellFont);
  await shots(page, info, "command-bar-history");

  await row.getByRole("link").click();
  await page.waitForURL(/\/command-bar\/[0-9a-f-]+$/u);
  const view = page.getByTestId("command-bar-conversation");
  await expect(view.getByTestId("conversation-title")).toHaveText(`set ${hull} to P1`);
  await expect(view, "both turns' requests").toContainText(`set ${hull} to P1`);
  await expect(view, "both turns' requests").toContainText(`set ${sextant} to P1`);
  await expect(view, "how many requests the conversation holds").toContainText("2 requests");
  await expect(view, "how long Dispatch keeps it").toContainText("Dispatch forgets it");
  const earlier = view.locator("[data-plan-earlier]");
  await expect(earlier, "the earlier turn drawn on its own").toHaveCount(1);
  await shots(page, info, "command-bar-conversation");

  await earlier.getByRole("button", { name: "Undo" }).click();
  await expect(earlier, "the earlier turn after Undo").toContainText("Undone");
  await expect
    .poll(() => priorityOf(hull), { message: "the first turn's issue after Undo" })
    .toBeNull();
  expect(await priorityOf(sextant), "the follow-up's issue after Undo").toBe(1);
});

test("a plan left waiting is in the Inbox, where it is opened and approved @phone", async ({
  page,
}, info) => {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake",
    "the server makes changes only with a writing model: DISPATCH_E2E_MODELS=fake"
  );
  await createProject({ key: "CORE", name: "Core" });
  const rigging = (await createIssue({ project: "CORE", title: "Rigging inspection" })).key;
  await setDecisions({ picks: { [`priority:${rigging}`]: "1" }, yes: ["op:priority"] });

  await page.goto(`/issues/${rigging}`);
  await expect(page.getByRole("heading", { name: "Rigging inspection" })).toBeVisible();
  await pressOnceTheShellListens(page, `${await modKey(page)}+k`);
  await box(page).fill(`set ${rigging} to P1`);
  await expect(bar(page).getByRole("option").first(), "the Do row for a change").toHaveId(
    "search-option-do"
  );
  await page.keyboard.press("Enter");
  await expect(bar(page).getByRole("region", { name: "Plan" }).getByRole("checkbox")).toHaveCount(
    1
  );
  await page.keyboard.press("Escape");
  await expect(bar(page), "the bar left with the plan waiting").toHaveCount(0);

  await page.goto("/");
  const card = page.locator("[data-waiting-plan]");
  await expect(card, "the waiting plan in the Inbox").toHaveCount(1);
  await expect(card).toContainText("Command bar · waits for you");
  await expect(card).toContainText(`The command bar waits for your approval: set ${rigging} to P1`);
  await expect(card, "the plan's size and place").toContainText(`1 change on 1 issue`);
  await shots(page, info, "inbox-waiting-plan");

  await card.getByRole("button", { name: "Open the plan" }).click();
  const run = card.getByTestId("plan-run");
  await expect(run.getByRole("region", { name: "Plan" })).toBeVisible();
  const approve = run.getByRole("button", { name: "Approve 1 change" });
  await expect(approve, "Approve once the plan can be read").toBeEnabled();
  await approve.click();
  await expect(card.locator("[data-plan-foot]")).toContainText("Made 1 change");
  await shots(page, info, "inbox-plan-approved");
  await expect.poll(() => priorityOf(rigging), { message: "the issue the Inbox approved" }).toBe(1);
  await expect(card, "the card after its answer").toContainText("Command bar · answered");
});
