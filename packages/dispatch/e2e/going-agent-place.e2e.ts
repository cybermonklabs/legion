/** @stack real The bar, the panel at the side and the server's runs are the real Dispatch; the
 *  answer card and the run's writer are the stand-in model, and the server's router decides with
 *  the stand-in decision model. */
import { createIssue, createProject } from "./api";
import { setDecisions } from "./fake-decider-helpers";
import { modelRequests, setModelRules } from "./fake-model-helpers";
import { bar, box, needsStandIns, openBar } from "./going-plan-helpers";
import { modKey } from "./keyboard-palette";
import { searchable } from "./search";
import { expect, type Locator, type Page, test } from "./test";

const CARD_ASKED = "You answer one question from the items";

const WRITER_ASKED = "You answer a person's question about the work in Dispatch";

interface RunBody {
  readonly context?: { readonly issue?: string; readonly path?: string; readonly project?: string };
  readonly line?: string;
  readonly words?: string;
}

function panel(page: Page): Locator {
  return page.getByTestId("going-side-panel");
}

function startedRuns(page: Page): RunBody[] {
  const bodies: RunBody[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === "/api/v2/going-runs") {
      bodies.push(request.postDataJSON() as RunBody);
    }
  });
  return bodies;
}

async function writerCalls(words: string): Promise<string[]> {
  return (await modelRequests())
    .filter(
      (request) =>
        request.text.includes(WRITER_ASKED) && request.text.includes(`Question: ${words}\n`)
    )
    .map((request) => request.text);
}

test("Open in panel on the card hands its question to the panel beside the usable page, and a link in the answer is the next question's item", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  const quasar = (await createIssue({ project: "CORE", title: "Quasar sightings log" })).key;
  const asked = "quasar sightings";
  const next = "what does it need next";
  await searchable(asked, "issue", quasar);
  await setDecisions({ picks: {}, yes: ["asks"] });
  await setModelRules([
    {
      contains: CARD_ASKED,
      reply: {
        text: JSON.stringify({ answer: "The log holds the sightings.", block: { kind: "none" } }),
      },
    },
    { contains: `Question: ${asked}\n`, reply: { text: `[${quasar}](1) holds the sightings.` } },
    { contains: `Question: ${next}\n`, reply: { text: "It needs a telescope." } },
  ]);
  const started = startedRuns(page);
  await page.goto("/projects/CORE/issues");
  const listed = page.getByRole("main").getByRole("link", { name: /Quasar sightings log/u });
  await expect(listed, "the issue list under the bar").toBeVisible();

  await openBar(page);
  await page.keyboard.press("Escape");
  await expect(bar(page), "the bar after Esc").toBeHidden();

  await openBar(page);
  await box(page).fill(asked);
  const card = bar(page).getByTestId("going-answer");
  await expect(card, "the card's answer").toHaveAttribute("data-state", "ended", {
    timeout: 8000,
  });
  await expect(panel(page), "the panel before the person acts").toHaveCount(0);
  expect(started, "the runs the card started on its own").toEqual([]);

  await card.getByRole("button", { name: "Open in panel" }).click();
  await expect(bar(page), "the bar after Open in panel").toBeHidden();
  await expect(panel(page), "the conversation at the side").toBeVisible();
  const run = panel(page).getByTestId("plan-run");
  await expect(run, "the run's answer in the panel").toContainText("holds the sightings.");
  expect(started, "the one run Open in panel started").toHaveLength(1);
  expect(started[0], "the card's words, line and page").toMatchObject({
    context: { path: "/projects/CORE/issues", project: "CORE" },
    line: "ask",
    words: asked,
  });
  await listed.click({ trial: true });

  await panel(page).getByRole("button", { name: "Widen to the whole page" }).click();
  await expect(panel(page), "the panel after Widen").toHaveAttribute("data-width", "wide");
  await expect(run, "the same run, wide").toContainText("holds the sightings.");
  await panel(page).getByRole("button", { name: "Dock at the side" }).click();
  await expect(panel(page), "the panel after Dock").toHaveAttribute("data-width", "side");
  await expect(run, "the same run, at the side").toContainText("holds the sightings.");
  expect(started, "the runs after Widen and Dock").toHaveLength(1);

  const link = run.getByRole("link", { name: new RegExp(quasar, "u") }).first();
  await expect(link, "the answer's link to the item it used").toBeVisible();
  await link.click();
  await expect(page, "the page the answer's link opened").toHaveURL(
    new RegExp(`/issues/${quasar}`, "u")
  );
  await expect(
    page.getByRole("main").getByRole("heading", { name: "Quasar sightings log" }),
    "the item open in the page"
  ).toBeVisible();
  await expect(panel(page), "the conversation after the page moved").toBeVisible();

  const followUp = panel(page).getByRole("textbox", { name: "Ask the command bar" });
  await followUp.fill(next);
  await followUp.press("Enter");
  await expect.poll(() => started.length, { message: "the runs after the follow-up" }).toBe(2);
  expect(started[1], "the follow-up names the item open in the page").toMatchObject({
    context: { issue: quasar, path: `/issues/${quasar}` },
    words: next,
  });
  await expect
    .poll(async () => (await writerCalls(next)).length, {
      message: "the writer's calls for the follow-up",
    })
    .toBe(1);
  expect((await writerCalls(next))[0], "what the writer was given of the page").toContain(
    `Asked on the page /issues/${quasar}, of issue ${quasar}.`
  );
  await expect(panel(page), "the follow-up's answer").toContainText("It needs a telescope.");
});

test("Ctrl-Shift-K keeps the bar's open plan at the right, and starts no second run", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  const rigging = (await createIssue({ project: "CORE", title: "Rigging inspection" })).key;
  await setDecisions({ picks: { [`priority:${rigging}`]: "1" }, yes: ["op:priority"] });
  const started = startedRuns(page);
  await page.goto(`/issues/${rigging}`);
  await expect(page.getByRole("heading", { name: "Rigging inspection" })).toBeVisible();

  await openBar(page);
  await box(page).fill(`set ${rigging} to P1`);
  await expect(bar(page).getByRole("option").first(), "the Do row for a change").toHaveId(
    "search-option-do"
  );
  await page.keyboard.press("Enter");
  await expect(
    bar(page).getByRole("region", { name: "Plan" }).getByRole("checkbox"),
    "the plan in the bar"
  ).toHaveCount(1);
  await page.keyboard.press(`${await modKey(page)}+Shift+KeyK`);
  await expect(bar(page), "the bar after the key").toBeHidden();
  await expect(
    panel(page).getByRole("region", { name: "Plan" }).getByRole("checkbox"),
    "the plan the key kept at the side"
  ).toHaveCount(1);
  expect(started, "the one run the bar started").toHaveLength(1);
});
