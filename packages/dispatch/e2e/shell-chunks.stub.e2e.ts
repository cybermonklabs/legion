/** @stack stub
 *  Which of the shell's lazy chunks a page's first load fetches: the margin's code only on a route
 *  where the margin draws, and the Markdown engine's only on a route whose first screen draws
 *  Markdown, where its load starts before the issue read (dispatch://INFRA-5939's page-weight
 *  report). Each reads what the browser fetches over one fixed answer, so each runs against a
 *  recording rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed
 *  layer"). */
import { expect, type Page, type Request } from "@playwright/test";

import { createAsk, createIssue, createProject } from "./api";
import { stubbed } from "./stub/stub-test";

const session = {
  actor: { id: "e2e-shell-chunks", kind: "session" as const },
  as: "agent" as const,
};

/** An issue whose spec opens with a heading, and an ask on it, which puts it in the Inbox. */
const test = stubbed(async () => {
  await createProject({ key: "SHELL", name: "Shell chunks" });
  const issue = await createIssue({
    project: "SHELL",
    spec: "# The first heading\n\nThe spec's first paragraph.",
    title: "Shell chunks issue",
  });
  await createAsk(issue.key, { question: "Does the margin draw here?" }, session);
  return { issueKey: issue.key };
});

/** The chunks of the margin's code and of the Markdown engine, by the name each file starts
 *  with. */
const MARGIN_OR_ENGINE =
  /\/assets\/(Margin|ThreadCard|lib-headless|block-ids|markdown-serializer|proof-schema)-/;
/** The Markdown engine's own chunks. */
const ENGINE = /\/assets\/(lib-headless|block-ids)-/;

/** Each request the page sends from now on, in the order the browser sends them. */
function requestsOf(page: Page): Request[] {
  const sent: Request[] = [];
  page.on("request", (request) => sent.push(request));
  return sent;
}

/** Waits until 1,500 ms pass with no request of the page in flight, or 15 s. */
async function settled(page: Page): Promise<void> {
  let inFlight = 0;
  let last = Date.now();
  const moved = () => {
    last = Date.now();
  };
  page.on("request", () => {
    inFlight++;
    moved();
  });
  const ended = () => {
    inFlight--;
    moved();
  };
  page.on("requestfinished", ended);
  page.on("requestfailed", ended);
  const start = Date.now();
  while (Date.now() - start < 15_000 && (inFlight > 0 || Date.now() - last < 1_500)) {
    await page.waitForTimeout(100);
  }
}

test("a route with no margin and no Markdown fetches neither the margin's chunks nor the Markdown engine's @pr", async ({
  page,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const sent = requestsOf(page);
  const settling = settled(page);
  await page.goto("/settings");
  await settling;
  expect(
    sent
      .map((request) => new URL(request.url()).pathname)
      .filter((path) => MARGIN_OR_ENGINE.test(path))
  ).toEqual([]);
});

test("the margin draws on an issue opened after the Inbox @pr", async ({ page, scene }) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/");
  await page.locator(`a[href^="/issues/${scene.issueKey}"]`).first().click();
  await page.getByRole("tab", { name: "Spec" }).click();
  await expect(page.getByTestId("desktop-margin-shell")).toBeVisible();
});

// The engine's load starts after the shell's first paint, not when the first body draws: a page
// that waited for its body would fetch the engine only after its own read had answered. The stub
// answers each read at once from its recording, so the order checked is of the requests' starts.
test("on a Markdown route the engine's chunk is requested before the issue read @pr", async ({
  page,
  scene,
}) => {
  await page.setViewportSize({ height: 900, width: 1440 });
  const sent = requestsOf(page);
  await page.goto(`/issues/${scene.issueKey}/spec`);
  await expect(page.getByRole("heading", { name: "The first heading" })).toBeVisible();
  const started = sent.map((request) => `${request.method()} ${new URL(request.url()).pathname}`);
  const engine = started.findIndex((line) => ENGINE.test(line));
  const issueRead = started.indexOf(`GET /api/v1/issues/${scene.issueKey}`);
  expect(engine, "the engine's chunk was requested").toBeGreaterThanOrEqual(0);
  expect(issueRead, "the issue was read").toBeGreaterThanOrEqual(0);
  expect(engine, `${started[engine]} before ${started[issueRead]}`).toBeLessThan(issueRead);
});
