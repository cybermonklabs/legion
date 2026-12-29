/** @stack real A plan corrected while it waits on the real server: the wait before Approve takes a
 *  press begins again for the new version of the plan. */
import { createIssue, createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { ask, bar, needsStandIns, openBar, planRow, priorityOf } from "./going-plan-helpers";
import { expect, type Page, test } from "./test";

interface SecondWait {
  readonly disabled: string;
  readonly from: number;
  readonly live: number;
  readonly shown: number;
}

async function recordSecondWait(page: Page, key: string): Promise<void> {
  await page.evaluate((named) => {
    const seen = { disabled: "", from: performance.now(), live: -1, shown: -1 };
    Reflect.set(window, "secondWait", seen);
    const note = () => {
      const rows = [...document.querySelectorAll("[data-plan-row]")];
      if (!rows.some((row) => (row.textContent ?? "").includes(named))) return;
      const approve = [
        ...document.querySelectorAll<HTMLButtonElement>('[data-testid="plan-run"] button'),
      ].find((button) => /^Approve/u.test(button.textContent ?? ""));
      if (approve === undefined) return;
      const now = performance.now();
      if (seen.shown < 0) {
        seen.shown = now;
        seen.disabled = approve.getAttribute("aria-disabled") ?? "false";
      }
      if (seen.live < 0 && approve.getAttribute("aria-disabled") !== "true" && !approve.disabled) {
        seen.live = now;
      }
    };
    new MutationObserver(note).observe(document.body, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
    note();
  }, key);
}

test("a correction makes the wait before Approve begin again for the plan it draws", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "MAST", name: "Masts" });
  const main = (await createIssue({ project: "MAST", title: "Main mast scarf" })).key;
  const mizzen = (await createIssue({ project: "MAST", title: "Mizzen stay" })).key;
  const fore = (await createIssue({ project: "MAST", title: "Fore topmast" })).key;
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });

  await page.goto("/projects/MAST/issues");
  await expect(page.getByRole("link", { name: /Fore topmast/u })).toBeVisible();
  await openBar(page);
  await ask(page, `set ${main} and ${mizzen} to P1`);
  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(
    plan.getByRole("button", { name: "Approve 2 changes" }),
    "Approve once the first plan can be read"
  ).toBeEnabled();

  await recordSecondWait(page, fore);
  await ask(page, `also set ${fore} to P1`);
  await expect(planRow(plan, fore), "the row the correction added").toBeVisible();
  const approveThree = plan.getByRole("button", { name: "Approve 3 changes" });
  await expect(approveThree, "Approve once the corrected plan can be read").toBeEnabled();

  const wait = (await page.evaluate(() => Reflect.get(window, "secondWait"))) as SecondWait;
  expect(
    wait.shown,
    "the moment the corrected plan first drew, against the correction"
  ).toBeGreaterThan(wait.from);
  expect(wait.disabled, "Approve when the corrected plan first shows").toBe("true");
  expect(
    wait.live - wait.shown,
    "the time between the corrected plan showing and Approve taking a press, in ms"
  ).toBeGreaterThanOrEqual(550);

  await approveThree.click();
  await expect(
    bar(page).getByTestId("plan-run").locator("[data-plan-foot]").last(),
    "the foot once the corrected plan landed"
  ).toContainText("Made 3 changes");
  expect(await priorityOf(fore), "the priority of the issue the correction added").toBe(1);
});
