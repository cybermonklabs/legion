/** @stack real The command bar's runs on the real server's agent, with stand-ins for its two models:
 *  Stop and Esc end a run at the server, and a run closed in the panel or the bar goes on. */
import { createIssue, createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { modelRequests, releaseModelCalls, setModelRules } from "./fake-model-helpers";
import { CARD_ASKED, cardReply, panel, WRITER_ASKED } from "./going-agent-helpers";
import { bar, box, needsStandIns, openBar, priorityOf, runStart } from "./going-plan-helpers";
import { sql } from "./psql";
import { searchable } from "./search";
import { expect, type Page, test } from "./test";

const WORDS = "quasar sightings";
const STEP = `Searched Dispatch for “${WORDS}”`;

async function seedAsk(answer: string): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const quasar = (await createIssue({ project: "CORE", title: "Quasar sightings log" })).key;
  await searchable(WORDS, "issue", quasar);
  await setDecisions({ picks: {}, yes: ["asks"] });
  await setModelRules([
    { contains: CARD_ASKED, reply: { text: cardReply("The log holds the sightings.") } },
    { contains: `Question: ${WORDS}\n`, reply: { held: true, text: answer } },
  ]);
}

async function writerCallTimes(): Promise<number[]> {
  return (await modelRequests())
    .filter(
      (request) =>
        request.text.includes(WRITER_ASKED) && request.text.includes(`Question: ${WORDS}\n`)
    )
    .map((request) => request.receivedAt);
}

async function toPanelWorking(page: Page): Promise<string> {
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Quasar sightings log/u })).toBeVisible();
  await openBar(page);
  await box(page).fill(WORDS);
  const card = bar(page).getByTestId("going-answer");
  await expect(card, "the card's answer").toHaveAttribute("data-state", "ended", { timeout: 8000 });
  const started = runStart(page);
  await card.getByRole("button", { name: "Open in panel" }).click();
  const id = (await started) ?? "";
  expect(id, "the run the panel started").not.toBe("");
  await expect(panel(page), "the conversation at the side").toBeVisible();
  await expect(
    panel(page).getByTestId("plan-run"),
    "a step of the run while it works"
  ).toContainText(STEP);
  await expect
    .poll(async () => (await writerCallTimes()).length, {
      message: "the writer's call the run holds open",
    })
    .toBe(1);
  return id;
}

async function serverStoppedAt(id: string): Promise<number> {
  let finished = "";
  await expect
    .poll(
      async () => {
        finished = await sql(
          `select (extract(epoch from finished_at) * 1000)::bigint from going_runs
            where id = '${id}' and state = 'stopped'`
        );
        return finished;
      },
      { message: "the server's own time for the stop of the run" }
    )
    .not.toBe("");
  return Number(finished);
}

async function callsLaterThanOneSecondAfter(page: Page, stoppedAt: number): Promise<number[]> {
  await page.waitForTimeout(1_200);
  await releaseModelCalls();
  await page.waitForTimeout(2_000);
  return (await modelRequests())
    .map((request) => request.receivedAt)
    .filter((at) => at > stoppedAt + 1_000);
}

test("Stop beside the panel's box ends the run at the server: no model call comes later than 1 s after it, and the steps stay", async ({
  page,
}) => {
  needsStandIns();
  await seedAsk("The log holds 9 sightings.");
  const id = await toPanelWorking(page);

  await panel(page).getByRole("button", { name: "Stop" }).click();
  const pressedAt = Date.now();
  expect(
    await callsLaterThanOneSecondAfter(page, pressedAt),
    "the model calls later than 1 s after Stop"
  ).toEqual([]);
  const stoppedAt = await serverStoppedAt(id);
  expect(
    (await modelRequests())
      .map((request) => request.receivedAt)
      .filter((at) => at > stoppedAt + 1_000),
    "the model calls later than 1 s after the server stopped the run"
  ).toEqual([]);
  expect(
    await sql(
      `select count(*) from going_run_steps where run_id = '${id}' and kind = 'model'
         and created_at > to_timestamp(${stoppedAt + 1_000} / 1000.0)`
    ),
    "the model steps the server saved later than 1 s after it stopped the run"
  ).toBe("0");
  const steps = panel(page).getByTestId("plan-run").locator("[data-plan-steps]");
  const fold = steps.getByRole("button", {
    name: /\b(?:read \d+ items?|searched (?:once|twice|\d+ times))\b/u,
  });
  await expect(fold, "the folded steps after Stop").toHaveAttribute("aria-expanded", "false");
  await fold.click();
  await expect(fold, "the steps after Stop, opened").toHaveAttribute("aria-expanded", "true");
  await expect(steps, "the steps after Stop").toContainText(STEP);
});

test("Esc in the panel's empty box ends a working run at the server too", async ({ page }) => {
  needsStandIns();
  await seedAsk("The log holds 9 sightings.");
  await toPanelWorking(page);

  const box = panel(page).getByRole("textbox", { name: "Ask the command bar" });
  await expect(box, "the panel's box, empty while the run works").toHaveValue("");
  await box.focus();
  await page.keyboard.press("Escape");
  const stoppedAt = Date.now();
  expect(
    await callsLaterThanOneSecondAfter(page, stoppedAt),
    "the model calls later than 1 s after Esc"
  ).toEqual([]);
});

test("Close leaves the run going, and the page's chip reads Working, then Done with Open", async ({
  page,
}) => {
  needsStandIns();
  await seedAsk("The log holds the sightings.");
  await toPanelWorking(page);

  await panel(page).getByRole("button", { name: "Close the panel" }).click();
  await expect(panel(page), "the panel after Close").toBeHidden();
  const chip = page.getByTestId("going-chip");
  await expect(chip, "the chip while the run works").toHaveAttribute("data-state", "working");
  await expect(chip, "the chip's words while the run works").toContainText("Working");
  expect(await releaseModelCalls(), "the writer's calls let go after Close").toBe(1);
  await expect(chip, "the chip once the run ended").toHaveAttribute("data-state", "done");
  await expect(chip, "the chip's words once the run ended").toContainText("Done");
  await page.getByTestId("going-chip-open").click();
  await expect(bar(page).getByTestId("plan-run"), "the run the chip opened").toContainText(
    "The log holds the sightings."
  );
});

test("a plan closed at once ends with a chip that says it waits, and Approve in the Inbox runs it", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  const rigging = (await createIssue({ project: "CORE", title: "Rigging inspection" })).key;
  await setDecisions({ picks: { [`priority:${rigging}`]: "1" }, yes: ["op:priority"] });
  await page.goto("/agents");
  await expect(page.getByRole("heading", { level: 1 })).toContainText("Agents");

  await openBar(page);
  await box(page).fill(`set ${rigging} to P1`);
  await expect(bar(page).getByRole("option").first(), "the Do row for a change").toHaveId(
    "search-option-do"
  );
  const started = runStart(page);
  await page.keyboard.press("Enter");
  expect(await started, "the run the bar started").toEqual(expect.any(String));
  await bar(page).getByRole("button", { name: "Close", exact: true }).click();
  await expect(bar(page), "the bar after Close").toBeHidden();
  const chip = page.getByTestId("going-chip");
  await expect(chip, "the chip once the plan waits").toHaveAttribute("data-state", "approval");
  await expect(chip, "the chip's words once the plan waits").toContainText("Needs you");
  expect(await priorityOf(rigging), "the priority before the approval").toBeNull();

  await page.goto("/");
  const card = page.locator("[data-waiting-plan]");
  await expect(card, "the waiting plan in the Inbox").toHaveCount(1);
  await card.getByRole("button", { name: "Open the plan" }).click();
  const approve = card.getByTestId("plan-run").getByRole("button", { name: "Approve 1 change" });
  await expect(approve, "Approve once the plan can be read").toBeEnabled();
  await approve.click();
  await expect(card.locator("[data-plan-foot]"), "the foot once the plan landed").toContainText(
    "Made 1 change"
  );
  await expect
    .poll(() => priorityOf(rigging), { message: "the priority the Inbox approved" })
    .toBe(1);
});
