/** @stack real A correction stopped on a slow network, before the real server has named its run:
 *  the card stays with its words, and Continue takes the correction up again. */
import { createIssue, createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import {
  ask,
  bar,
  box,
  latencyOf,
  needsStandIns,
  openBar,
  planRow,
  priorityOf,
} from "./going-plan-helpers";
import { expect, test } from "./test";

test("a correction stopped before the server names its run keeps its card and its words @phone", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "SLOW", name: "Slow water" });
  const buoy = (await createIssue({ project: "SLOW", title: "Buoy chain" })).key;
  const marker = (await createIssue({ project: "SLOW", title: "Marker light" })).key;
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });
  const latency = await latencyOf(page);

  await page.goto("/projects/SLOW/issues");
  await expect(page.getByRole("link", { name: /Marker light/u })).toBeVisible();
  await openBar(page);
  await ask(page, `set ${buoy} to P1`);
  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(plan.getByRole("checkbox"), "a tick for the first plan's one row").toHaveCount(1);

  await latency(1_000);
  await box(page).fill(`also set ${marker} to P1`);
  await page.keyboard.press("Enter");
  const stop = bar(page).getByRole("button", { name: "Stop" });
  await expect(stop, "the Stop of a correction the server has not named yet").toBeVisible();
  const stopped = page.waitForResponse(
    (answer) =>
      answer.request().method() === "PUT" &&
      /\/api\/v2\/going-runs\/[^/]+\/state$/u.test(new URL(answer.url()).pathname)
  );
  await stop.click();

  const card = bar(page).getByTestId("plan-run").last();
  await expect(card, "the card of a run stopped before the server named it").toBeVisible();
  await expect(card, "what the card says about a run stopped before its id").toContainText(
    "Stopped"
  );
  await expect(box(page), "the box after a stop that must not throw the words back").toHaveValue(
    ""
  );
  const carryOn = bar(page).getByRole("button", { name: "Continue" });
  await expect(carryOn, "the Continue of a run stopped before the server named it").toBeVisible();
  await stopped;
  await latency(0);
  await carryOn.click();

  const carried = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(planRow(carried, marker), "the row the correction asked for").toBeVisible();
  await expect(
    planRow(carried, buoy),
    "the row of the earlier turn, which Continue carries once the stop has answered"
  ).toBeVisible();
  await expect(
    card.getByText("Not carried", { exact: false }),
    "the line a conversation thrown away would draw"
  ).toHaveCount(0);
  const approve = carried.getByRole("button", { name: /^Approve \d+ change/u });
  await expect(approve, "Approve once the continued plan can be read").toBeEnabled();
  await approve.click();
  await expect
    .poll(() => priorityOf(marker), { message: "the priority of the issue the correction named" })
    .toBe(1);
});

test("Continue pressed straight after Stop keeps the turns of the conversation @phone", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "RUSH", name: "Rushed water" });
  const buoy = (await createIssue({ project: "RUSH", title: "Buoy chain" })).key;
  const marker = (await createIssue({ project: "RUSH", title: "Marker light" })).key;
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });
  const latency = await latencyOf(page);

  await page.goto("/projects/RUSH/issues");
  await expect(page.getByRole("link", { name: /Marker light/u })).toBeVisible();
  await openBar(page);
  await ask(page, `set ${buoy} to P1`);
  const plan = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(plan.getByRole("checkbox"), "a tick for the first plan's one row").toHaveCount(1);

  await latency(1_000);
  await box(page).fill(`also set ${marker} to P1`);
  await page.keyboard.press("Enter");
  const stop = bar(page).getByRole("button", { name: "Stop" });
  await expect(stop, "the Stop of a correction the server has not named yet").toBeVisible();
  await stop.click();
  const carryOn = bar(page).getByRole("button", { name: "Continue" });
  await expect(carryOn, "the Continue the stopped card offers at once").toBeVisible();
  await carryOn.click();
  await latency(0);

  const card = bar(page).getByTestId("plan-run").last();
  const carried = bar(page).getByRole("region", { name: "Plan" }).last();
  await expect(planRow(carried, marker), "the row the correction asked for").toBeVisible();
  await expect(
    planRow(carried, buoy),
    "the row of the earlier turn, which a Continue pressed at once still carries"
  ).toBeVisible();
  await expect(
    card.getByText("Not carried", { exact: false }),
    "the line a conversation thrown away would draw"
  ).toHaveCount(0);
  const approve = carried.getByRole("button", { name: /^Approve \d+ change/u });
  await expect(approve, "Approve once the continued plan can be read").toBeEnabled();
  await approve.click();
  await expect
    .poll(() => priorityOf(marker), { message: "the priority of the issue the correction named" })
    .toBe(1);
});
