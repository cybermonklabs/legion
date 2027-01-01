/** @stack real The bar's first line comes from the real server: Do for a change, Ask for a
 *  question, File as a new issue, and the first hit when the words only name a thing to find. */
import { createIssue, createProject } from "./api";
import { deciderRequests, setDecisions } from "./fake-decider-helpers";
import { modelRequests, setModelRules } from "./fake-model-helpers";
import { bar, box, needsStandIns, openBar } from "./going-plan-helpers";
import { searchable } from "./search";
import { expect, type Locator, type Page, test } from "./test";

const LINES = "/api/v2/going-lines";

function linesAsked(page: Page): string[] {
  const asked: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === LINES) {
      const body: unknown = request.postDataJSON();
      asked.push(
        body !== null && typeof body === "object" && "words" in body ? String(body.words) : ""
      );
    }
  });
  return asked;
}

/** lineFor's bound on each of its waits, well inside the 60 s the target may run, so a page that
 *  never asks and a server that never answers each fail in lineFor, in words of their own. */
const LINE_WAIT_MS = 15_000;

/** The bound on a poll for the page's line request: the page asks after a short pause in typing. */
const LINE_ASKED_MS = 5_000;

function inTime<T>(waiting: Promise<T>, failure: string): Promise<T> {
  return waiting.catch((error: unknown) => {
    if (error instanceof Error && error.name === "TimeoutError") {
      throw new Error(`${failure} within ${LINE_WAIT_MS / 1_000} s`);
    }
    throw error;
  });
}

async function lineFor(page: Page, words: string): Promise<string> {
  const sent = inTime(
    page.waitForRequest(
      (request) => request.method() === "POST" && new URL(request.url()).pathname === LINES,
      { timeout: LINE_WAIT_MS }
    ),
    `the page sent no POST ${LINES} for “${words}”`
  );
  const answered = inTime(
    page.waitForResponse(
      (response) =>
        response.request().method() === "POST" && new URL(response.url()).pathname === LINES,
      { timeout: LINE_WAIT_MS }
    ),
    `the server gave no answer to the POST ${LINES} for “${words}”`
  );
  // When the page sends nothing, the wait for the answer fails too; the failure to report is then the first.
  answered.catch(() => undefined);
  await box(page).fill(words);
  await sent;
  const response = await answered;
  expect(response.status(), `the server's line for “${words}”`).toBe(200);
  const body = (await response.json()) as { readonly line?: string };
  return body.line ?? "";
}

function lead(page: Page) {
  return bar(page).getByRole("option").first();
}

test("the line on top follows the server's answer for the words: Ask, Do, File as a new issue in the project, or the first hit", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "Hull plating survey" });
  const astrolabe = (await createIssue({ project: "CORE", title: "Astrolabe history" })).key;
  const asked = linesAsked(page);
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Astrolabe history/u })).toBeVisible();
  const capability = (await (await page.request.get("/api/v1/going/capability")).json()) as {
    readonly can_answer?: boolean;
  };
  await openBar(page);

  const rowOf = async (line: string, words: string, hit: string): Promise<void> => {
    const chosen = bar(page).getByRole("option", { selected: true });
    if (line === "do") {
      await expect(
        lead(page),
        `the row on top for “${words}”, which the server calls a change`
      ).toHaveId("search-option-do");
      return;
    }
    if (line === "ask") {
      await expect(
        lead(page),
        `the row on top for “${words}”, which the server calls a question`
      ).toHaveId("search-option-ask");
      return;
    }
    if (line === "file") {
      await expect(
        lead(page),
        `the row on top for “${words}”, which the server calls a new issue`
      ).toHaveId("search-option-new-issue");
      await expect(lead(page)).toContainText("CORE");
      return;
    }
    await expect(
      chosen,
      `the row chosen for Enter for “${words}”, which the server calls a search`
    ).toHaveId(hit);
  };

  const warmUp = "warm the decision model before the clock matters";
  await lineFor(page, warmUp);

  await setDecisions({ picks: {}, yes: ["op:priority"] });
  const change = "bump the hull survey to P1";
  const changeLine = await lineFor(page, change);
  expect(changeLine, `the line the server named for “${change}”`).toBe("do");
  await rowOf(changeLine, change, "");

  await setDecisions({ picks: {}, yes: ["asks"] });
  const question = "who owns the hull survey";
  const questionLine = await lineFor(page, question);
  expect(questionLine, `the line the server named for “${question}”`).toBe("ask");
  if (capability.can_answer === true) {
    await rowOf(questionLine, question, "");
  } else {
    await expect(
      bar(page).locator("#search-option-ask"),
      "no Ask row on a server that answers no question"
    ).toHaveCount(0);
  }

  await setDecisions({ picks: {}, yes: ["op:create"] });
  const filed = "pdf export times out on boards";
  const filedLine = await lineFor(page, filed);
  expect(filedLine, `the line the server named for “${filed}”`).toBe("file");
  await rowOf(filedLine, filed, "");

  await setDecisions({ picks: {}, yes: [] });
  const found = "astrolabe";
  const foundLine = await lineFor(page, found);
  expect(foundLine, `the line the server named for “${found}”`).toBe("search");
  await rowOf(foundLine, found, `search-option-issue-${astrolabe}`);

  expect(asked, "the words the bar asked the server about, once each").toEqual([
    warmUp,
    change,
    question,
    filed,
    found,
  ]);
});

test("the hits show while the server names the line, and the line follows when it answers", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  const hull = await createIssue({ project: "CORE", title: "Hull plating survey" });
  await searchable("hull survey", "issue", hull.key);
  await setDecisions({ picks: {}, yes: ["asks"] });
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Hull plating survey/u })).toBeVisible();
  let asked = false;
  const held = Promise.withResolvers<void>();
  await page.route(`**${LINES}`, async (route) => {
    asked = true;
    await held.promise;
    await route.continue();
  });
  await openBar(page);
  await box(page).fill("hull survey");
  await expect
    .poll(() => asked, {
      message: "the page asks the server to name the line for the words",
      timeout: LINE_ASKED_MS,
    })
    .toBe(true);
  await expect(
    bar(page).getByRole("option", { name: /Hull plating survey/u }),
    "the hit, drawn while the server is still naming the line"
  ).toBeVisible();
  held.resolve();
  const capability = (await (await page.request.get("/api/v1/going/capability")).json()) as {
    readonly can_answer?: boolean;
  };
  if (capability.can_answer === true) {
    await expect(lead(page), "the row on top once the server answered").toHaveId(
      "search-option-ask"
    );
  }
});

function panel(page: Page): Locator {
  return page.getByTestId("going-side-panel");
}

async function enterBeforeTheLine(page: Page, words: string): Promise<void> {
  await openBar(page);
  await box(page).fill(words);
  await expect(lead(page), `the row on top for “${words}” before the server names it`).toHaveId(
    "search-option-ask"
  );
  await expect(
    lead(page).locator("[data-line-deciding]"),
    "the dot on Ask while the line is not named"
  ).toHaveCount(1);
  await page.keyboard.press("Enter");
  await expect(bar(page), "the bar after Enter on Ask").toBeHidden();
}

async function pageBeforeTheLine(page: Page): Promise<string> {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  const hull = await createIssue({ project: "CORE", title: "Hull plating survey" });
  const capability = (await (await page.request.get("/api/v1/going/capability")).json()) as {
    readonly can_answer?: boolean;
  };
  test.skip(capability.can_answer !== true, "the Ask row needs a server that answers questions");
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Hull plating survey/u })).toBeVisible();
  await page.route(`**${LINES}`, () => undefined);
  return hull.key;
}

test("a change entered before the server names the line goes as an Ask that the run settles into a plan", async ({
  page,
}) => {
  const hull = await pageBeforeTheLine(page);
  await setDecisions({ picks: { "priority:*": "1" }, yes: ["op:priority"] });
  await enterBeforeTheLine(page, `set ${hull} to P1`);
  await expect(
    panel(page).getByRole("region", { name: "Plan" }),
    "the plan of the change, which the run read itself"
  ).toBeVisible();
});

test("a question entered before the server names the line goes as an Ask that the run answers", async ({
  page,
}) => {
  await pageBeforeTheLine(page);
  const question = "who owns the hull survey";
  await setDecisions({ picks: {}, yes: ["asks"] });
  await setModelRules([
    { contains: `Question: ${question}\n`, reply: { text: "Ana owns the hull survey." } },
  ]);
  await enterBeforeTheLine(page, question);
  const run = panel(page).getByTestId("plan-run");
  await expect(run.locator("[data-plan-answer]"), "the answer to the question").toBeVisible();
  await expect(run.getByRole("region", { name: "Plan" }), "no plan for a question").toHaveCount(0);
});

test("words that name an issue, entered after the hits show and before the server names the line, start one run and open no issue", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  const board = await createIssue({ project: "CORE", title: "Board contrast" });
  const words = `Comment on ${board.key}: contrast looks fine now.`;
  await searchable(words, "issue", board.key);
  const capability = (await (await page.request.get("/api/v1/going/capability")).json()) as {
    readonly can_answer?: boolean;
  };
  test.skip(capability.can_answer !== true, "the Ask row needs a server that answers questions");
  await setDecisions({ picks: { wants: "do" }, yes: ["beyond"] });
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Board contrast/u })).toBeVisible();
  const runs: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "POST" && new URL(request.url()).pathname === "/api/v2/going-runs") {
      runs.push(request.url());
    }
  });
  let asked = false;
  const held = Promise.withResolvers<void>();
  await page.route(`**${LINES}`, async (route) => {
    asked = true;
    await held.promise;
    await route.continue();
  });
  await openBar(page);
  await box(page).fill(words);
  const hit = bar(page).locator(`[id^="search-option-issue-${board.key}"]`);
  await expect(hit, "the hit, drawn before the server names the line").toBeVisible();
  await expect
    .poll(() => asked, {
      message: "the page asks the server to name the line for the words",
      timeout: LINE_ASKED_MS,
    })
    .toBe(true);
  await expect(hit, "the hit, not chosen while the line is not named").toHaveAttribute(
    "aria-selected",
    "false"
  );
  await page.keyboard.press("Enter");
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" && new URL(response.url()).pathname === LINES
  );
  held.resolve();
  await answered;
  await expect.poll(() => runs.length, { message: "the runs that Enter started" }).toBe(1);
  await page.waitForTimeout(PAUSE_AND_LINE_MS);
  expect(runs, "the runs that Enter started, once the line is named").toHaveLength(1);
  await expect(page, "the page after Enter, which opened no issue").toHaveURL(
    /\/projects\/CORE\/issues$/u
  );
});

const PAUSE_AND_LINE_MS = 1_500;

const SERVER_LINE_BOUND_MS = 900;

test("with the decision model 5 s late the hits show at once, the server's line is Ask within its own time, and a key asks no model", async ({
  page,
}) => {
  needsStandIns();
  await createProject({ key: "CORE", name: "Core" });
  const hull = await createIssue({ project: "CORE", title: "Hull plating survey" });
  await searchable("hull survey", "issue", hull.key);
  await setDecisions({ lateMs: 5_000, picks: {}, yes: ["asks"] });
  const asked = linesAsked(page);
  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Hull plating survey/u })).toBeVisible();
  await openBar(page);
  const hit = bar(page).locator(`[id^="search-option-issue-${hull.key}"]`);

  const decided = await deciderRequests();
  const written = (await modelRequests()).length;
  await box(page).fill(hull.key);
  await expect(hit, "the key's hit").toBeVisible();
  await page.waitForTimeout(PAUSE_AND_LINE_MS);
  expect(asked, "the lines the page asked for a key").toEqual([]);
  expect(await deciderRequests(), "the decision model's calls for a key").toBe(decided);
  expect((await modelRequests()).length, "the chat model's calls for a key").toBe(written);

  await box(page).fill("");
  await expect(hit, "the hit once the box is empty").toHaveCount(0);
  await page.evaluate((id) => {
    new MutationObserver((_, observer) => {
      if (document.querySelector(`[id^="search-option-issue-${id}"]`) !== null) {
        document.documentElement.dataset.hitAt = String(performance.now());
        observer.disconnect();
      }
    }).observe(document.body, { childList: true, subtree: true });
  }, hull.key);
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" && new URL(response.url()).pathname === LINES,
    { timeout: 4_000 }
  );
  await box(page).fill("hull survey");
  const response = await answered;
  expect(await response.json(), "the server's line while the decision model is late").toEqual({
    decided: false,
    file_second: false,
    line: "ask",
  });
  await expect(lead(page), "the row on top once the server answered").toHaveId("search-option-ask");
  await expect(hit, "the words' hit").toBeVisible();
  const order = await page.evaluate(() => {
    const line = performance
      .getEntriesByType("resource")
      .filter(
        (entry): entry is PerformanceResourceTiming =>
          entry instanceof PerformanceResourceTiming && entry.name.includes("/api/v2/going-lines")
      )
      .at(-1);
    return {
      hit: Number(document.documentElement.dataset.hitAt),
      lineAsked: line?.startTime,
      lineAnswered: line?.responseEnd,
    };
  });
  expect(order.lineAnswered, "when the line answered").toEqual(expect.any(Number));
  expect(
    (order.lineAnswered ?? Number.POSITIVE_INFINITY) - (order.lineAsked ?? 0),
    "the server's own time for the line, which does not wait for the late decision model"
  ).toBeLessThan(SERVER_LINE_BOUND_MS);
  expect(order.hit, "the hit, drawn before the server named the line").toBeLessThan(
    order.lineAnswered ?? 0
  );
  expect(asked, "the lines the page asked").toEqual(["hull survey"]);
});
