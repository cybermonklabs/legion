/** @stack real The command bar's kept plans on the real server's planner, with stand-ins for its two
 *  models: two waiting plans reopened on a slow network, and a kept plan opened on another page. */
import { createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import {
  ask,
  bar,
  closeBar,
  issuesOf,
  latencyOf,
  needsStandIns,
  openBar,
  openSearchOverRun,
  planRow,
  priorityOf,
  untick,
} from "./going-plan-helpers";
import { expect, test } from "./test";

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

  await openSearchOverRun(page);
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
  await openSearchOverRun(page);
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
  await expect(
    bar(page).getByTestId("plan-run"),
    "the waiting plan, which Ctrl+K opens on the other page"
  ).toContainText(words);
  await ask(page, "make it P0 instead");
  await expect(
    bar(page).getByRole("region", { name: "Plan" }).getByRole("checkbox"),
    "the follow-up's plan"
  ).toHaveCount(1);
  expect(sent, "the page each request was made on").toHaveLength(2);
  expect(sent[1], "the follow-up's page, which is the page the plan was made on").toEqual(sent[0]);
  await expect(
    planRow(bar(page).getByRole("region", { name: "Plan" }).last(), bollard),
    "the follow-up's row, on the issue the plan was made for"
  ).toBeVisible();
  expect(await priorityOf(fender), "the issue whose page the plan was reopened on").toBeNull();
});
