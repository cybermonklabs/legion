/** @stack real The command bar on the real server's planner, with stand-ins for its two models: a
 *  stop while Dispatch makes the approved changes. */
import { createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { ask, bar, box, issuesOf, latencyOf, needsStandIns, openBar } from "./going-plan-helpers";
import { expect, test } from "./test";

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
