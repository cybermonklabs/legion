/** @stack real The command bar runs a change through the real server's planner, with stand-ins for
 *  its two models: the plan's rows, an unticked row, the approval, each row's end, an Undo after
 *  somebody else changed one value, and a follow-up. */
import { createIssue, createProject, patchIssue } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import {
  bar,
  box,
  focusInBar,
  latencyOf,
  needsStandIns,
  openBar,
  planRow,
  priorityOf,
  runStart,
  untick,
} from "./going-plan-helpers";
import { expect, type Page, test } from "./test";

const LATENCY_MS = 200;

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

interface ApproveWait {
  readonly disabled: string;
  readonly live: number;
  readonly shown: number;
}

async function recordApproveWait(page: Page): Promise<void> {
  await page.evaluate(() => {
    const seen = { disabled: "", live: -1, shown: -1 };
    Reflect.set(window, "approveWait", seen);
    const note = () => {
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
  });
}

test("the bar plans a change on the real server, lands the ticked rows, keeps a value somebody else changed on Undo, and takes a follow-up @phone", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  const hull = (await createIssue({ project: "CORE", title: "Hull plating survey" })).key;
  const sextant = (await createIssue({ project: "CORE", title: "Sextant calibration" })).key;
  const rigging = (await createIssue({ project: "CORE", title: "Rigging inspection" })).key;
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });
  const latency = await latencyOf(page);

  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Rigging inspection/u })).toBeVisible();
  await openBar(page);
  const capability = (await (await page.request.get("/api/v1/going/capability")).json()) as {
    readonly can_answer?: boolean;
  };
  const words = `set ${hull}, ${sextant} and ${rigging} to P1`;
  await box(page).fill(words);
  await expect(
    bar(page).locator("#search-option-do"),
    "the Do row, drawn once the bar has read what the server can do"
  ).toBeVisible();
  await box(page).fill("who owns the hull survey");
  const askRow = bar(page).locator("#search-option-ask");
  if (capability.can_answer === true) {
    await expect(askRow, "the Ask row on a server that answers questions").toHaveAttribute(
      "aria-selected",
      "true"
    );
  } else {
    await expect(askRow, "no Ask row on a server that answers no question").toHaveCount(0);
    await expect(
      bar(page).locator("#search-option-do"),
      "no Do row for a question on a server that answers no question"
    ).toHaveCount(0);
  }

  await box(page).fill(words);
  const doRow = bar(page).getByRole("option").first();
  await expect(doRow, "the first row of the bar for a change").toHaveId("search-option-do");
  await expect(doRow).toContainText(`Do: ${words}`);
  await expect(doRow, "the Do row chosen for Enter").toHaveAttribute("aria-selected", "true");
  await recordApproveWait(page);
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
  await expect(
    planRow(plan, hull),
    "the hull row's priority now and the one the plan gives it"
  ).toContainText(/Priority\s*No priority\s*→\s*P1/u);
  await untick(plan, plan.getByRole("checkbox", { name: new RegExp(`${rigging}$`, "u") }));

  await recordPlanTexts(page);
  await latency(LATENCY_MS);
  const approveTwo = plan.getByRole("button", { name: "Approve 2 changes" });
  await expect(approveTwo, "Approve once the plan can be read").toBeEnabled();
  const wait = (await page.evaluate(() => Reflect.get(window, "approveWait"))) as ApproveWait;
  expect(wait.disabled, "Approve when the plan first shows").toBe("true");
  expect(
    wait.live - wait.shown,
    "the time between the plan showing and Approve taking a press, in ms"
  ).toBeGreaterThanOrEqual(550);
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
  expect(
    (await planTexts(page)).filter((shown) => /Made \d+ of/u.test(shown)),
    "a part count of changes shown while every ticked change landed"
  ).toEqual([]);
  expect(await priorityOf(hull), "the hull issue's priority after the approval").toBe(1);
  expect(await priorityOf(sextant), "the sextant issue's priority after the approval").toBe(1);
  expect(await priorityOf(rigging), "the unticked rigging issue's priority").toBeNull();

  await patchIssue(hull, { priority: 3 }, { login: "bob" });
  const undo = bar(page).getByRole("button", { name: "Undo" });
  await undo.click();
  await expect(foot, "the foot after Undo").toContainText("Undone 1 of 2 changes");
  await expect(spoken, "the spoken line after Undo").toHaveText(/^Undone 1 of 2 changes/u);
  await expect(undo, "the Undo button once the run is undone").toHaveCount(0);
  await expect
    .poll(() => focusInBar(page), { message: "the focus in the bar after Undo" })
    .toBe(true);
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
  const now = bar(page).locator("[data-plan-now]");
  await expect(now.getByRole("checkbox"), "a tick for the follow-up's one row").toHaveCount(1);
  await expect(planRow(now, rigging), "the follow-up's row").toBeVisible();
  await expect(
    planRow(bar(page).locator("[data-plan-earlier]"), rigging),
    "the first run's rigging row, kept above the follow-up"
  ).toHaveCount(1);
  const approveOne = now.getByRole("button", { name: "Approve 1 change" });
  await expect(approveOne, "Approve once the follow-up's plan can be read").toBeEnabled();
  await approveOne.click();
  await expect(now.locator("[data-plan-foot]"), "the foot once the follow-up landed").toContainText(
    "Made 1 change"
  );
  await expect
    .poll(() => priorityOf(rigging), {
      message: "the rigging issue's priority after the follow-up",
    })
    .toBe(2);
});
