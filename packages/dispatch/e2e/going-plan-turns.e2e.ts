/** @stack real The command bar's later turns on the real server's planner, with stand-ins for its two
 *  models: a claim taken after the plan showed, a correction of new issues, kept plans reopened on
 *  a slow network, and a follow-up under a long result. */
import { claimIssue, createIssue, createProject, listIssues } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { setModelRules } from "./fake-model-helpers";
import {
  bar,
  box,
  closeBar,
  latencyOf,
  needsStandIns,
  openBar,
  planReviews,
  planRow,
  priorityOf,
  runStart,
  TITLES_ASKED,
  titlesReply,
  untick,
} from "./going-plan-helpers";
import { expect, type Locator, type Page, test } from "./test";

async function issuesOf(project: string, titles: readonly string[]): Promise<string[]> {
  const keys: string[] = [];
  for (const title of titles) keys.push((await createIssue({ project, title })).key);
  return keys;
}

async function ask(page: Page, words: string): Promise<string> {
  await box(page).fill(words);
  const started = runStart(page);
  await page.keyboard.press("Enter");
  const id = await started;
  expect(id, `the run the bar started for “${words}”`).toEqual(expect.any(String));
  return id ?? "";
}

async function newIssueRow(plan: Locator, title: string): Promise<Locator> {
  const rows = plan.locator("[data-plan-row]");
  const count = await rows.count();
  for (let at = 0; at < count; at += 1) {
    const row = rows.nth(at);
    if ((await row.getByRole("textbox").inputValue()) === title) return row;
  }
  throw new Error(`no row of the plan files a new issue titled “${title}”`);
}

test("a claim taken after the plan showed marks its row as changed, and the plan waits for a second approval", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "KEEL", name: "Keel" });
  const [keel, rudder] = await issuesOf("KEEL", ["Keel bolt check", "Rudder bearing"]);
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });
  await page.goto("/projects/KEEL/issues");
  await expect(page.getByRole("link", { name: /Rudder bearing/u })).toBeVisible();
  await openBar(page);
  await ask(page, `set ${keel} and ${rudder} to P1`);
  const plan = bar(page).getByRole("region", { name: "Plan" });
  const approve = plan.getByRole("button", { name: "Approve 2 changes" });
  await expect(approve, "Approve once the plan can be read").toBeEnabled();

  await claimIssue(keel, { login: "bob" });
  await approve.click();
  await expect(planRow(plan, keel), "the row whose issue bob claimed").toContainText(
    "Changed since the plan"
  );
  await expect(planRow(plan, rudder), "the row nobody touched").not.toContainText(
    "Changed since the plan"
  );
  await expect(
    bar(page).getByTestId("plan-run").getByRole("status"),
    "the spoken line when Approve met a changed plan"
  ).toHaveText(/^The plan changed before your approval, and nothing was approved\./u);
  expect(await priorityOf(keel), "the keel issue's priority before a second approval").toBeNull();
  await expect(approve, "Approve again, for the plan as it is now").toBeEnabled();
  await approve.click();
  await expect(
    bar(page).getByTestId("plan-run").locator("[data-plan-foot]"),
    "the foot once the plan landed"
  ).toContainText("Made 2 changes");
  expect(await priorityOf(keel), "the keel issue's priority").toBe(1);
});

test("a correction that leaves out one of three new issues keeps another one unticked and an edited title, and files only the ticked one", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "TOOL", name: "Tooling" });
  await setDecisions({ picks: { "project:*": "TOOL" }, yes: ["op:create"] });
  await setModelRules([
    {
      contains: TITLES_ASKED,
      reply: { text: titlesReply("Parser module", "Writer module", "Test suite") },
    },
  ]);
  await page.goto("/projects/TOOL/issues");
  await expect(page.getByRole("heading", { level: 1 }).first()).toBeVisible();
  await openBar(page);
  await ask(page, "file three issues: parser module, writer module and test suite");
  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(plan.getByRole("checkbox"), "a tick for each new issue").toHaveCount(3);
  await untick(plan, (await newIssueRow(plan, "Writer module")).getByRole("checkbox"));
  await (await newIssueRow(plan, "Test suite")).getByRole("textbox").fill("Test suite v2");

  await setModelRules([
    { contains: TITLES_ASKED, reply: { text: titlesReply("Writer module", "Test suite") } },
  ]);
  await ask(page, "leave the parser out");
  const corrected = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(corrected.getByRole("checkbox"), "a tick for each new issue left").toHaveCount(2);
  await expect(
    (await newIssueRow(corrected, "Writer module")).getByRole("checkbox"),
    "the writer issue, which the person unticked"
  ).not.toBeChecked();
  await expect(
    (await newIssueRow(corrected, "Test suite v2")).getByRole("checkbox"),
    "the test suite issue, which the person kept ticked and renamed"
  ).toBeChecked();
  const approve = corrected.getByRole("button", { name: "Approve 1 change" });
  await expect(approve, "Approve once the corrected plan can be read").toBeEnabled();
  await approve.click();
  await expect(
    bar(page).getByTestId("plan-run").locator("[data-plan-foot]").last(),
    "the foot once the corrected plan landed"
  ).toContainText("Made 1 change");
  expect(
    (await listIssues("TOOL")).map((issue) => issue.title),
    "the issues filed in the project"
  ).toEqual(["Test suite v2"]);
});

test("two waiting plans are both kept, and a plan with an untick reopened at 400 ms and approved at once leaves the unticked row", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "HOLD", name: "Hold" });
  const [cask, crate, drum, barrel] = await issuesOf("HOLD", [
    "Cask lashing",
    "Crate inventory",
    "Drum seals",
    "Barrel hoops",
  ]);
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });
  const latency = await latencyOf(page);
  await page.goto("/projects/HOLD/issues");
  await expect(page.getByRole("link", { name: /Barrel hoops/u })).toBeVisible();

  await openBar(page);
  const unticked = `set ${cask}, ${crate} and ${drum} to P1`;
  const held = await ask(page, unticked);
  const plan = bar(page).getByRole("region", { name: "Plan" });
  await expect(plan.getByRole("checkbox"), "a tick for each row").toHaveCount(3);
  await untick(plan, plan.getByRole("checkbox", { name: new RegExp(`${crate}$`, "u") }));
  await closeBar(page);

  await openBar(page);
  await ask(page, `set ${barrel} to P1`);
  await expect(
    bar(page).getByRole("region", { name: "Plan" }).getByRole("checkbox"),
    "the second plan's one row"
  ).toHaveCount(1);
  await closeBar(page);

  await latency(400);
  const keptRead = page.waitForResponse(
    (response) =>
      response.request().method() === "GET" &&
      new URL(response.url()).pathname === `/api/v2/going-runs/${held}`
  );
  await openBar(page);
  const kept = bar(page).getByTestId("kept-run");
  await expect(kept, "a line for each waiting plan").toHaveCount(2);
  expect([200, 304], "the kept line's read of the waiting plan").toContain(
    (await keptRead).status()
  );
  await page.evaluate(() => {
    const pressed: string[][] = [];
    Reflect.set(window, "pressedWith", pressed);
    const observer = new MutationObserver(() => {
      const run = document.querySelector('[data-testid="plan-run"]');
      const approve = [...(run?.querySelectorAll<HTMLButtonElement>("button") ?? [])].find(
        (button) => /^Approve/u.test(button.textContent ?? "")
      );
      if (approve === undefined || approve.disabled) return;
      if (approve.getAttribute("aria-disabled") === "true") return;
      observer.disconnect();
      pressed.push(
        [...(run?.querySelectorAll('[role="checkbox"]') ?? [])].map(
          (tick) => `${tick.getAttribute("aria-label")}: ${tick.getAttribute("aria-checked")}`
        )
      );
      approve.click();
    });
    observer.observe(document.body, { attributes: true, childList: true, subtree: true });
  });
  await kept.filter({ hasText: unticked }).getByRole("button", { name: "Open" }).click();
  await expect(
    bar(page).getByTestId("plan-run").locator("[data-plan-foot]"),
    "the foot once the plan, approved the moment Approve went live, landed"
  ).toContainText(/Made \d+ change/u);
  await latency(0);
  const ticksAtPress = (await page.evaluate(() =>
    Reflect.get(window, "pressedWith")
  )) as string[][];
  expect(ticksAtPress, "the ticks when Approve went live and was pressed").toHaveLength(1);
  expect(
    await priorityOf(crate),
    `the unticked crate issue's priority; the ticks at the press: ${JSON.stringify(ticksAtPress)}`
  ).toBeNull();
  expect(await priorityOf(cask), "the cask issue's priority").toBe(1);
  expect(await priorityOf(drum), "the drum issue's priority").toBe(1);
});

test("a follow-up under a long result shows its plan in view and keeps the earlier Undo, and two Enters on that Undo approve nothing @phone", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "DECK", name: "Deck" });
  const hatches = await issuesOf(
    "DECK",
    Array.from({ length: 12 }, (_, at) => `Hatch cover ${at + 1}`)
  );
  const [mast] = await issuesOf("DECK", ["Mast survey"]);
  await setDecisions({
    picks: { "priority:*": "1", [`priority:${mast}`]: "2" },
    yes: ["op:priority"],
  });
  const reviews = planReviews(page);
  await page.goto("/projects/DECK/issues");
  await expect(page.getByRole("link", { name: /Mast survey/u })).toBeVisible();
  await openBar(page);
  await ask(page, `set ${hatches.join(", ")} to P1`);
  const approveAll = bar(page).getByRole("button", { name: "Approve 12 changes" });
  await expect(approveAll, "Approve once the long plan can be read").toBeEnabled();
  await approveAll.click();
  const feet = bar(page).getByTestId("plan-run").locator("[data-plan-foot]");
  await expect(feet.first(), "the foot once the long plan landed").toContainText("Made 12 changes");

  await ask(page, `set ${mast} to P2`);
  const plans = bar(page).getByRole("region", { name: "Plan" });
  await expect(plans, "the earlier plan above the follow-up's plan").toHaveCount(2);
  const newest = plans.last();
  const approveOne = newest.getByRole("button", { name: "Approve 1 change" });
  await expect(approveOne, "Approve once the follow-up's plan can be read").toBeEnabled();
  await expect
    .soft(planRow(newest, mast), "the follow-up's row, in view in the bar")
    .toBeInViewport();
  await expect.soft(approveOne, "the follow-up's Approve, in view in the bar").toBeInViewport();
  const undo = bar(page).getByRole("button", { name: "Undo" });
  await expect(undo, "the earlier result's Undo above the follow-up's plan").toHaveCount(1);

  await undo.focus();
  await page.keyboard.press("Enter");
  await expect(feet.first(), "the earlier result after its Undo").toContainText("Undone");
  await page.keyboard.press("Enter");
  await expect(approveOne, "the follow-up's plan, still waiting after two Enters").toBeEnabled();
  await approveOne.click();
  await expect(feet.last(), "the foot once the follow-up landed").toContainText("Made 1 change");
  expect(
    reviews.length,
    "approvals sent: one for the long plan and one for the press on the follow-up's Approve"
  ).toBe(2);
  expect(await priorityOf(mast), "the mast issue's priority").toBe(2);
  await expect
    .poll(() => priorityOf(hatches[0] ?? ""), {
      message: "the first hatch's priority after the earlier Undo",
    })
    .toBeNull();
});
