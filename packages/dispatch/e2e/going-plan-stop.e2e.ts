/** @stack real The command bar on the real server's planner, with stand-ins for its two models: a
 *  stop while Dispatch makes the approved changes, a stop whose calls fail, and a follow-up that
 *  waits for a stop while the bar closes. */
import type { Page, Request } from "@playwright/test";

import { createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { ask, bar, box, issuesOf, latencyOf, needsStandIns, openBar } from "./going-plan-helpers";
import { expect, test } from "./test";

const STARTS = /\/api\/v2\/going-runs$/u;
const STOPS = /\/api\/v2\/going-runs\/[^/]+\/state$/u;

function isStart(request: Request): boolean {
  return request.method() === "POST" && STARTS.test(new URL(request.url()).pathname);
}

async function barOn(
  page: Page,
  key: string,
  titles: readonly string[]
): Promise<readonly string[]> {
  needsStandIns();
  await createProject({ key, name: `Project ${key}` });
  const keys = await issuesOf(key, titles);
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });
  await page.goto(`/projects/${key}/issues`);
  await expect(
    page.getByRole("link", { name: new RegExp(titles.at(-1) ?? "", "u") })
  ).toBeVisible();
  await openBar(page);
  return keys;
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

test("Continue after a stop whose calls failed sends that stop again first, then continues the run", async ({
  page,
}) => {
  const [mooring, fender] = await barOn(page, "RSTP", ["Mooring line", "Fender rope"]);
  const events: string[] = [];
  page.on("response", async (response) => {
    if (!isStart(response.request())) return;
    const sent = response.request().postDataJSON() as { continues?: string };
    const made = (await response.json().catch(() => ({}))) as { id?: string };
    events.push(`start ${response.status()} ${sent.continues ?? "-"} ${made.id ?? "-"}`);
  });
  const held = Promise.withResolvers<void>();
  let holding = true;
  await page.route(STARTS, async (route) => {
    if (holding && route.request().method() === "POST") {
      holding = false;
      await held.promise;
    }
    await route.fallback();
  });
  let down = true;
  await page.route(STOPS, async (route) => {
    events.push(down ? "stop lost" : "stop sent");
    if (down) return route.abort();
    return route.fallback();
  });
  const card = bar(page).getByTestId("plan-run");
  const stop = bar(page).getByRole("button", { name: "Stop" });
  const carryOn = card.locator("[data-plan-end]").getByRole("button", { name: "Continue" });

  await box(page).fill(`set ${mooring} to P1`);
  await expect(
    bar(page).getByRole("option").first(),
    "the Do row, once the server names the line"
  ).toHaveId("search-option-do");
  await page.keyboard.press("Enter");
  await stop.click();
  await expect(
    carryOn,
    "Continue on the request stopped before Dispatch named its run"
  ).toBeVisible();
  const waiting = `also set ${fender} to P1`;
  await box(page).fill(waiting);
  await page.keyboard.press("Enter");
  await stop.click();
  await expect(carryOn, "Continue on the follow-up stopped while it waited").toBeVisible();
  held.resolve();
  await expect
    .poll(() => events.filter((one) => one === "stop lost").length, {
      message: "the calls that stop the first run, all lost",
    })
    .toBeGreaterThanOrEqual(2);
  const first = events.find((one) => one.startsWith("start 201 - "))?.split(" ")[3] ?? "";
  expect(first, "the run the first request made").not.toBe("");
  await page.waitForTimeout(500);
  down = false;
  await carryOn.click();
  await expect
    .poll(() => events.filter((one) => one.startsWith("start ")).length, {
      message: "the requests that start a run",
    })
    .toBe(2);
  expect(events.slice(-2), "what Continue sent, in order").toEqual([
    "stop sent",
    expect.stringMatching(new RegExp(`^start 201 ${first} \\S+$`, "u")),
  ]);
  await expect(card, "the card after Continue").not.toContainText("before following up");
});

test("a follow-up that waits for the run's stop is never sent when the bar closes before that stop answers", async ({
  page,
}) => {
  const [hatch, cleat] = await barOn(page, "SHTB", ["Hatch seal", "Cleat bolt"]);
  await ask(page, `set ${hatch} to P1`);
  await expect(
    bar(page).getByRole("button", { name: "Approve 1 change" }),
    "Approve once the plan shows"
  ).toBeVisible();
  const held = Promise.withResolvers<void>();
  const stops: string[] = [];
  await page.route(STOPS, async (route) => {
    stops.push(route.request().method());
    await held.promise;
    await route.fallback();
  });
  const starts: unknown[] = [];
  page.on("request", (request) => {
    if (isStart(request)) starts.push(request.postDataJSON());
  });

  const waiting = `also set ${cleat} to P1`;
  await box(page).fill(waiting);
  await page.keyboard.press("Enter");
  await expect.poll(() => stops.length, { message: "the stop the follow-up waits for" }).toBe(1);
  await page.keyboard.press("Escape");
  await expect(
    bar(page).getByTestId("plan-run"),
    "the card after Escape while the follow-up waits"
  ).toHaveCount(0);
  await expect(
    box(page),
    "the box after Escape, with the follow-up's words given back"
  ).toHaveValue(waiting);
  await page.keyboard.press("Escape");
  await expect(bar(page), "the bar after a second Escape while the follow-up waits").toBeHidden();
  held.resolve();
  await page.waitForTimeout(1_500);
  expect(starts, "the requests sent after the bar closed").toEqual([]);
  await expect(bar(page), "the bar once the stop answered").toBeHidden();
});
