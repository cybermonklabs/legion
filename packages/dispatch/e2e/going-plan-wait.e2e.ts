/** @stack real A plan that moved under the approval on the real server: the wait before Approve
 *  takes a press begins again for the version the server draws next. */
import { claimIssue, createIssue, createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { ask, bar, needsStandIns, openBar, planRow, priorityOf } from "./going-plan-helpers";
import { expect, type Page, test } from "./test";

interface SecondWait {
  readonly disabled: string;
  readonly from: number;
  readonly live: number;
  readonly shown: number;
}

async function recordSecondWait(page: Page, marker: string): Promise<void> {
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
  }, marker);
}

test("a plan that moved under the approval makes the wait before Approve begin again", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "MAST", name: "Masts" });
  const main = (await createIssue({ project: "MAST", title: "Main mast scarf" })).key;
  const mizzen = (await createIssue({ project: "MAST", title: "Mizzen stay" })).key;
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });

  await page.goto("/projects/MAST/issues");
  await expect(page.getByRole("link", { name: /Mizzen stay/u })).toBeVisible();
  await openBar(page);
  await ask(page, `set ${main} and ${mizzen} to P1`);
  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  const approve = plan.getByRole("button", { name: "Approve 2 changes" });
  await expect(approve, "Approve once the first version of the plan can be read").toBeEnabled();

  await claimIssue(main, { login: "bob" });
  await recordSecondWait(page, "Changed since the plan");
  await approve.click();
  await expect(
    planRow(plan, main),
    "the row whose issue somebody claimed under the approval"
  ).toContainText("Changed since the plan");
  await expect(approve, "Approve once the version the server drew next can be read").toBeEnabled();

  const wait = (await page.evaluate(() => Reflect.get(window, "secondWait"))) as SecondWait;
  expect(
    wait.shown,
    "the moment the version the server drew next first showed, against the approval"
  ).toBeGreaterThan(wait.from);
  expect(wait.disabled, "Approve when the version the server drew next first shows").toBe("true");
  expect(
    wait.live - wait.shown,
    "the time between that version showing and Approve taking a press, in ms"
  ).toBeGreaterThanOrEqual(550);

  await approve.click();
  await expect(
    bar(page).getByTestId("plan-run").locator("[data-plan-foot]").last(),
    "the foot once the plan landed"
  ).toContainText("Made 2 changes");
  expect(await priorityOf(main), "the priority of the issue somebody claimed").toBe(1);
});
