/** @stack real The command bar's later turns on the real server's planner, with stand-ins for its two
 *  models: a claim taken after the plan showed, a correction of new issues, a stop while the
 *  changes land, and a kept plan opened on another page. */
import { claimIssue, createProject, listIssues } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { setModelRules } from "./fake-model-helpers";
import {
  ask,
  bar,
  box,
  closeBar,
  issuesOf,
  latencyOf,
  needsStandIns,
  openBar,
  planRow,
  priorityOf,
  TITLES_ASKED,
  titlesReply,
  untick,
} from "./going-plan-helpers";
import { expect, type Locator, test } from "./test";

async function newIssueRow(plan: Locator, title: string): Promise<Locator> {
  const rows = plan.locator("[data-plan-row]");
  const count = await rows.count();
  for (let at = 0; at < count; at += 1) {
    const row = rows.nth(at);
    if ((await row.getByRole("textbox").inputValue()) === title) return row;
  }
  throw new Error(`no row of the plan files a new issue titled “${title}”`);
}

test("Escape while the changes land stops the run, and its Undo is still one press away", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "STOW", name: "Stowage" });
  const stowed = await issuesOf(
    "STOW",
    Array.from({ length: 12 }, (_, at) => `Stowage check ${at + 1}`)
  );
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });
  const latency = await latencyOf(page);
  await page.goto("/projects/STOW/issues");
  await expect(page.getByRole("link", { name: /Stowage check 12/u })).toBeVisible();
  await openBar(page);
  const words = `set ${stowed.join(", ")} to P1`;
  const id = await ask(page, words);
  const approve = bar(page).getByRole("button", { name: "Approve 12 changes" });
  await expect(approve, "Approve once the plan can be read").toBeEnabled();
  await latency(1_000);
  const stopped = page.waitForRequest(
    (request) =>
      request.method() === "PUT" &&
      new URL(request.url()).pathname === `/api/v2/going-runs/${id}/state`
  );
  await approve.click();
  await expect(
    bar(page).getByTestId("plan-run"),
    "the card while Dispatch makes the changes"
  ).toContainText("Making the changes");
  await box(page).focus();
  await page.keyboard.press("Escape");
  expect((await stopped).postDataJSON(), "what Escape sent while the changes landed").toEqual(
    expect.objectContaining({ state: "stopped" })
  );
  await expect(box(page), "the box after Escape, with the words given back").toHaveValue(words);
  await latency(0);

  const kept = bar(page).getByTestId("kept-run").filter({ hasText: words });
  await expect(kept, "the kept line of the stopped run").toHaveCount(1);
  await kept.getByRole("button", { name: "Open" }).click();
  await expect(
    bar(page).getByTestId("plan-run").locator("[data-plan-foot]"),
    "the foot of the run the person stopped"
  ).toContainText(/Stopped|Made \d+/u);
  await expect(
    bar(page).getByRole("button", { name: "Undo" }),
    "the Undo of the run the person stopped"
  ).toBeVisible();
});

test("a kept plan opened on another page plans its follow-up for the page it was made on", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "PIER", name: "Pier" });
  const [bollard, fender] = await issuesOf("PIER", ["Bollard check", "Fender wear"]);
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });
  const sent: unknown[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === "/api/v2/going-runs") {
      const body: unknown = request.postDataJSON();
      sent.push(
        body !== null && typeof body === "object" && "context" in body ? body.context : null
      );
    }
  });
  await page.goto(`/issues/${bollard}`);
  await expect(page.getByRole("heading", { name: /Bollard check/u })).toBeVisible();
  await openBar(page);
  const words = "set this one to P1";
  await ask(page, words);
  await expect(
    bar(page).getByRole("region", { name: "Plan" }).getByRole("checkbox"),
    "the plan made on the first issue's page"
  ).toHaveCount(1);
  await closeBar(page);

  await page
    .getByRole("complementary", { name: "Navigation" })
    .getByRole("link", { name: /Pier/u })
    .click();
  await page.getByRole("link", { name: /Fender wear/u }).click();
  await expect(
    page.getByRole("heading", { name: /Fender wear/u }),
    "the other issue's page, opened without a fresh page load"
  ).toBeVisible();
  await openBar(page);
  await bar(page)
    .getByTestId("kept-run")
    .filter({ hasText: words })
    .getByRole("button", { name: "Open" })
    .click();
  await ask(page, "make it P0 instead");
  await expect(
    bar(page).getByRole("region", { name: "Plan" }).getByRole("checkbox"),
    "the follow-up's plan"
  ).toHaveCount(1);
  expect(sent, "the page each request was made on").toHaveLength(2);
  expect(sent[1], "the follow-up's page, which is the page the plan was made on").toEqual(sent[0]);
  await expect(
    planRow(bar(page).getByRole("region", { name: "Plan" }), bollard),
    "the follow-up's row, on the issue the plan was made for"
  ).toBeVisible();
  expect(await priorityOf(fender), "the issue whose page the plan was reopened on").toBeNull();
});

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
