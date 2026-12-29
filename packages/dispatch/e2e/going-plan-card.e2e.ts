/** @stack real The command bar runs a change through the real server's planner, with stand-ins for
 *  its two models: the plan's rows, an unticked row, the approval, each row's end, an Undo after
 *  somebody else changed one value, and a follow-up. */
import { createIssue, createProject, getIssue, patchIssue } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { pressOnceTheShellListens } from "./keyboard";
import { modKey } from "./keyboard-palette";
import { expect, type Locator, type Page, test } from "./test";

const LATENCY_MS = 200;

function bar(page: Page): Locator {
  return page.getByRole("dialog", { name: "Search" });
}

function box(page: Page): Locator {
  return bar(page).getByRole("combobox");
}

function planRow(plan: Locator, key: string): Locator {
  return plan.locator("[data-plan-row]").filter({ hasText: key });
}

async function priorityOf(key: string): Promise<number | null | undefined> {
  return (await getIssue(key)).priority;
}

function runStart(page: Page): Promise<string | undefined> {
  return page
    .waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === "/api/v2/going-runs"
    )
    .then(async (response) => {
      const body = (await response.json()) as { id?: string };
      return body.id;
    });
}

async function recordPlanTexts(page: Page): Promise<void> {
  await page.evaluate(() => {
    const seen: string[] = [];
    Reflect.set(window, "planTexts", seen);
    const note = () => {
      const run = document.querySelector('[data-testid="plan-run"]');
      for (const shown of [
        run?.querySelector('[role="status"]')?.textContent,
        run?.querySelector("[data-plan-foot]")?.textContent,
      ]) {
        if (shown && !seen.includes(shown)) seen.push(shown);
      }
    };
    note();
    new MutationObserver(note).observe(document.body, {
      characterData: true,
      childList: true,
      subtree: true,
    });
  });
}

async function planTexts(page: Page): Promise<string[]> {
  return page.evaluate(() => Reflect.get(window, "planTexts") as string[]);
}

test("the bar plans a change on the real server, lands the ticked rows, keeps a value somebody else changed on Undo, and takes a follow-up @phone", async ({
  page,
}) => {
  test.skip(
    process.env.DISPATCH_E2E_MODELS !== "fake",
    "the server makes changes only with a writing model: DISPATCH_E2E_MODELS=fake"
  );
  await createProject({ key: "CORE", name: "Core" });
  const hull = (await createIssue({ project: "CORE", title: "Hull plating survey" })).key;
  const sextant = (await createIssue({ project: "CORE", title: "Sextant calibration" })).key;
  const rigging = (await createIssue({ project: "CORE", title: "Rigging inspection" })).key;
  await setDecisions({
    picks: {
      [`priority:${hull}`]: "1",
      [`priority:${rigging}`]: "1",
      [`priority:${sextant}`]: "1",
    },
    yes: ["op:priority"],
  });
  const network = await page.context().newCDPSession(page);
  const latency = (ms: number) =>
    network.send("Network.emulateNetworkConditions", {
      downloadThroughput: -1,
      latency: ms,
      offline: false,
      uploadThroughput: -1,
    });

  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Rigging inspection/u })).toBeVisible();
  await pressOnceTheShellListens(page, `${await modKey(page)}+k`);
  await expect(bar(page), "the bar after Ctrl+K").toBeVisible();
  const words = `set ${hull}, ${sextant} and ${rigging} to P1`;
  await box(page).fill(words);
  const doRow = bar(page).getByRole("option").first();
  await expect(doRow, "the first row of the bar for a change").toHaveId("search-option-do");
  await expect(doRow).toContainText(`Do: ${words}`);
  await expect(doRow, "the Do row chosen for Enter").toHaveAttribute("aria-selected", "true");
  const firstStart = runStart(page);
  await page.keyboard.press("Enter");
  const firstRun = await firstStart;
  expect(firstRun, "the id of the run the bar started").toEqual(expect.any(String));

  const plan = bar(page).getByRole("region", { name: "Plan" });
  const ticks = plan.getByRole("checkbox");
  await expect(ticks, "a tick for each row of the plan").toHaveCount(3);
  await expect(plan).toContainText("3 changes on 3 issues");
  for (const [key, title] of [
    [hull, "Hull plating survey"],
    [sextant, "Sextant calibration"],
    [rigging, "Rigging inspection"],
  ] as const) {
    await expect(
      plan.getByRole("checkbox", { name: `Set the priority of “${title}” ${key}` }),
      `the row that sets the priority of ${key}`
    ).toBeChecked();
  }
  const riggingTick = plan.getByRole("checkbox", { name: new RegExp(`${rigging}$`, "u") });
  const riggingTickId = await riggingTick.getAttribute("id");
  await plan.locator(`label[for="${riggingTickId}"]`).click();
  await expect(riggingTick, "the rigging row after its tick is pressed").not.toBeChecked();

  await recordPlanTexts(page);
  await latency(LATENCY_MS);
  const approveTwo = plan.getByRole("button", { name: "Approve 2 changes" });
  await expect(approveTwo, "Approve once the plan can be read").toBeEnabled();
  await approveTwo.click();
  const run = bar(page).getByTestId("plan-run");
  const spoken = run.getByRole("status");
  const foot = run.locator("[data-plan-foot]");
  await expect(foot, "the foot once the run is read after it ends").toContainText("Made 2 changes");
  await latency(0);
  await expect(planRow(plan, hull), "the hull row's end").toContainText("Done");
  await expect(planRow(plan, sextant), "the sextant row's end").toContainText("Done");
  await expect(planRow(plan, rigging), "the unticked rigging row's end").toContainText("Skipped");
  await expect(spoken, "the spoken line once the rows landed").toHaveText("Made 2 changes");
  expect
    .soft(
      (await planTexts(page)).filter((shown) => /Made 0 of/u.test(shown)),
      "a count of changes shown before the run was read after its end"
    )
    .toEqual([]);
  expect(await priorityOf(hull), "the hull issue's priority after the approval").toBe(1);
  expect(await priorityOf(sextant), "the sextant issue's priority after the approval").toBe(1);
  expect(await priorityOf(rigging), "the unticked rigging issue's priority").toBeNull();

  await patchIssue(hull, { priority: 3 }, { login: "bob" });
  await bar(page).getByRole("button", { name: "Undo" }).click();
  await expect(foot, "the foot after Undo").toContainText("Undone 1 of 2 changes");
  await expect.soft(spoken, "the spoken line after Undo").toHaveText(/^Undone 1 of 2 changes/u);
  await expect(planRow(plan, hull), "the hull row whose value bob changed").toContainText(
    "it changed after this run"
  );
  await expect(planRow(plan, sextant), "the sextant row after Undo").toContainText("Undone");
  await expect
    .poll(() => priorityOf(sextant), { message: "the sextant issue's priority after Undo" })
    .toBeNull();
  expect(await priorityOf(hull), "the priority bob gave the hull issue").toBe(3);

  await setDecisions({ picks: { [`priority:${rigging}`]: "2" }, yes: ["op:priority"] });
  const started = page.waitForRequest(
    (request) =>
      request.method() === "POST" && new URL(request.url()).pathname === "/api/v2/going-runs"
  );
  await box(page).fill(`set ${rigging} to P2`);
  await page.keyboard.press("Enter");
  const followUp = (await started).postDataJSON() as { continues?: string; words?: string };
  expect(followUp.words, "the follow-up's words").toBe(`set ${rigging} to P2`);
  expect(followUp.continues, "the follow-up names the run it follows").toBe(firstRun);
  await expect(ticks, "a tick for the follow-up's one row").toHaveCount(1);
  await expect(planRow(plan, rigging), "the follow-up's row").toBeVisible();
  const approveOne = plan.getByRole("button", { name: "Approve 1 change" });
  await expect(approveOne, "Approve once the follow-up's plan can be read").toBeEnabled();
  await approveOne.click();
  await expect(foot, "the foot once the follow-up landed").toContainText("Made 1 change");
  await expect
    .poll(() => priorityOf(rigging), {
      message: "the rigging issue's priority after the follow-up",
    })
    .toBe(2);
});
