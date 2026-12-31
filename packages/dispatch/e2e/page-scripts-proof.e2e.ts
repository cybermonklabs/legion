/** @stack real Measure the built scripts and the server's indexed questions in a fresh browser. */
import { createIssue, createProject } from "./api";
import { documentEditor, indexedBlockAsk } from "./editor";
import { askCard, backToList, inboxPane, inboxRow } from "./inbox-pane";
import { compactInboxLink, sidebarInbox } from "./inbox-threads";
import { expect, type Page, test } from "./test";
import {
  type ApiRequests,
  expectLoadSettled,
  expectQueriesSettled,
  issueAskReads,
  watchApiRequests,
} from "./traffic";

const title = "Release decision";
const question = "Which way?";
const pageScript = /\/assets\/IssuePage-[^/]+\.js$/u;
const pathOf = (url: string) => new URL(url).pathname;
const scriptName = (url: string) => pathOf(url).split("/").at(-1) ?? url;
const log = (message: string) => console.log(`PROOF ${test.info().project.name} ${message}`);

async function seed(): Promise<Seed> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: 'Intro.\n\n:::ask{#decide urgency="high" multiple="false" state="open"}\nWhich way?\n\n- Left\n- Right\n:::\n',
    title,
  });
  const ask = await indexedBlockAsk(issue.key, "decide");
  expect(ask.state).toBe("open");
  expect(issue.primary_artifact_id).toBeTruthy();
  return { issue, ask, path: `/issues/${issue.key}` };
}

interface Seed {
  ask: { id: string };
  issue: { key: string; primary_artifact_id?: string | null };
  path: string;
}

function hosted(page: Page, data: Seed) {
  return documentEditor(page)
    .locator('[data-dispatch-ask-block="decide"]')
    .getByTestId(`ask-${data.ask.id}`);
}

async function observe(page: Page): Promise<Watch> {
  const traffic = watchApiRequests(page);
  const scripts: string[] = [];
  const errors: string[] = [];
  page.on("request", (request) => {
    if (request.resourceType() === "script" || /\.m?js$/u.test(pathOf(request.url())))
      scripts.push(request.url());
  });
  page.on("console", (message) => {
    if (message.type() === "error") errors.push(`${message.text()} ${message.location().url}`);
  });
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("requestfailed", (request) =>
    log(`failed ${pathOf(request.url())} ${request.failure()?.errorText}`)
  );
  await page.evaluate(() => console.error("probe-control"));
  await expect.poll(() => errors[0]).toContain("probe-control");
  errors.shift();
  await page.addInitScript(() => {
    performance.setResourceTimingBufferSize(2000);
    const get = document.getElementById.bind(document);
    document.getElementById = (id) => {
      if (id === "root" || id === "dispatch-rum-config") performance.mark(`lookup-${id}`);
      return get(id);
    };
    document.addEventListener(
      "load",
      (event) => {
        const script = event.target;
        if (script instanceof HTMLScriptElement && script.type === "module" && script.src)
          performance.mark("entry-loaded");
      },
      true
    );
  });
  return { traffic, scripts, errors };
}

interface Watch {
  traffic: ApiRequests;
  scripts: string[];
  errors: string[];
}

async function report(page: Page, label: string, watch: Watch, chunk: string, markdown: boolean) {
  const { traffic, scripts, errors } = watch;
  await expectLoadSettled(traffic);
  const { root, last, end, resources } = await page.evaluate(() => {
    const time = (name: string) => performance.getEntriesByName(name, "mark")[0]?.startTime ?? -1;
    return {
      root: time("lookup-root"),
      last: time("lookup-dispatch-rum-config"),
      end: time("entry-loaded"),
      resources: (performance.getEntriesByType("resource") as PerformanceResourceTiming[]).map(
        (r) => ({
          url: r.name,
          start: r.startTime,
          sent: r.requestStart,
          end: r.responseEnd,
          status: r.responseStatus,
        })
      ),
    };
  });
  const names = scripts.map(scriptName);
  const duplicates = names.filter((name, i) => names.indexOf(name) !== i);
  log(
    `${label} scripts=${scripts.length} duplicates=${JSON.stringify(duplicates)} errors=${JSON.stringify(errors)}`
  );
  log(`${label} assets=${names.sort().join(",")}`);
  const matching = (name: string) => (url: string) => scriptName(url).startsWith(`${name}-`);
  const target = resources.filter((r) => matching(chunk)(r.url));
  const selected = [chunk, "lib-headless", "markdown-serializer"];
  const counts = selected.map((name) => scripts.filter(matching(name)).length);
  log(
    `${label} ${selected.join("/")}=${counts.join("/")} start=${target[0]?.start.toFixed(2)} sent=${target[0]?.sent.toFixed(2)} root=${root.toFixed(2)} last=${last.toFixed(2)} entryLoad=${end.toFixed(2)}ms`
  );
  expect.soft(duplicates).toEqual([]);
  expect.soft(counts).toEqual([1, Number(markdown), Number(markdown)]);
  expect.soft(target).toHaveLength(1);
  expect.soft(root).toBeGreaterThan(0);
  expect.soft(last).toBeGreaterThanOrEqual(root);
  expect.soft(end).toBeGreaterThanOrEqual(last);
  expect.soft(target[0]?.start).toBeLessThan(last);
  expect.soft(target[0]?.status).toBe(200);
  return resources;
}

async function checkQuestions(page: Page, data: Seed, watch: Watch, label: string) {
  const { issue } = data;
  const card = hosted(page, data);
  await expectQueriesSettled(page, watch.traffic, async () => {
    await expect(card).toBeVisible();
    await expect(documentEditor(page).locator('[data-dispatch-ask-block="decide"]')).toContainText(
      question
    );
    await expect(card.getByRole("radio", { name: "Left" })).toBeVisible();
  });
  const visible = await page.evaluate(() => performance.now());
  const resources = await report(page, label, watch, "IssuePage", true);
  const match = issueAskReads(issue.key).document(issue.primary_artifact_id);
  const reads = watch.traffic.requests.filter(
    (r) => r.method === "GET" && match(new URL(r.path, page.url()))
  );
  const issues = resources.filter((r) => pathOf(r.url) === `/api/v1/issues/${issue.key}`);
  const questions = resources.filter((r) => match(new URL(r.url)));
  const answer = issues[0];
  const asks = questions[0];
  log(
    `${label} ${reads[0]?.path} count=${reads.length} resourceCount=${questions.length} issueEnd=${answer?.end.toFixed(2)} questionStart=${asks?.start.toFixed(2)} delta=${((asks?.start ?? NaN) - (answer?.end ?? NaN)).toFixed(2)}ms status=${answer?.status}/${asks?.status} card=${data.ask.id} visibleBy=${visible.toFixed(2)}ms text=${question}`
  );
  expect.soft(reads).toHaveLength(1);
  expect.soft(questions).toHaveLength(1);
  expect.soft(answer?.status).toBe(200);
  expect.soft(asks?.status).toBe(200);
  expect.soft(asks?.start).toBeGreaterThanOrEqual(answer?.end ?? Infinity);
}

test("control detects duplicate document and asset reads @phone", async ({ page }) => {
  const data = await seed();
  const watch = await observe(page);
  await page.goto(data.path);
  await expectQueriesSettled(page, watch.traffic, () => expect(hosted(page, data)).toBeVisible());
  const match = issueAskReads(data.issue.key).document(data.issue.primary_artifact_id);
  const count = () => watch.traffic.requests.filter((r) => match(new URL(r.path, page.url())));
  const asset = watch.scripts.find((url) => pageScript.test(url));
  const request = count()[0];
  if (!request || !asset) throw new Error("No real document or page script request to repeat");
  const before = [count().length, watch.scripts.filter((url) => url === asset).length];
  await page.evaluate(
    async (urls) => {
      for (const url of urls) await (await fetch(url, { cache: "no-store" })).arrayBuffer();
    },
    [request.path, asset]
  );
  const after = [count().length, watch.scripts.filter((url) => url === asset).length];
  log(`control console=caught question/script before=${before} after=${after}`);
  expect(after).toEqual(before.map((value) => value + 1));
});

test("spec loads the indexed question @phone", async ({ page }) => {
  const data = await seed();
  const watch = await observe(page);
  await page.goto(data.path);
  await checkQuestions(page, data, watch, "issue");
});

test("spec questions while issue and margin scripts are in flight @phone", async ({ page }) => {
  const data = await seed();
  const watch = await observe(page);
  const gate = Promise.withResolvers<void>();
  const held: string[] = [];
  await page.route(/\/assets\/(?:IssuePage|Margin)-[^/]+\.js$/u, async (route) => {
    held.push(scriptName(route.request().url()));
    await gate.promise;
    await route.continue();
  });
  const match = issueAskReads(data.issue.key).document(data.issue.primary_artifact_id);
  const beforeRelease = page
    .waitForRequest((r) => match(new URL(r.url())), { timeout: 1800 })
    .then(
      () => true,
      () => false
    );
  try {
    await page.goto(data.path, { waitUntil: "commit" });
    const early = await beforeRelease;
    log(`held=${held.join(",")} questionsBeforeRelease=${early}`);
    expect.soft(held.some((name) => name.startsWith("IssuePage-"))).toBe(true);
  } finally {
    gate.resolve();
  }
  await checkQuestions(page, data, watch, "held");
});

for (const route of ["Inbox", "Agents"] as const) {
  test(`${route} opens directly @phone`, async ({ page }) => {
    const data = await seed();
    const watch = await observe(page);
    await page.goto(route === "Inbox" ? "/" : "/agents");
    await expectQueriesSettled(page, watch.traffic, async () => {
      await expect(page.getByRole("heading", { name: route, level: 1 })).toBeVisible();
      if (route === "Inbox") await expect(inboxRow(page, data.ask.id)).toBeVisible();
    });
    await report(
      page,
      route,
      watch,
      route === "Inbox" ? "inbox-surface" : "AgentsPage",
      route === "Inbox"
    );
  });
}

test.describe("signed out", () => {
  test.use({ signedIn: false });
  test("sign-in scripts @phone", async ({ page }) => {
    const watch = await observe(page);
    const who = page.waitForResponse((r) => pathOf(r.url()) === "/auth/whoami");
    const shared = page.waitForResponse((r) =>
      /\/(?:useSessionSends|PendingSendTurn)-[^/]+\.js$/u.test(r.url())
    );
    await page.goto("/");
    await expect(page.getByRole("link", { name: "Sign in with Google" })).toBeVisible();
    log(`signIn link=visible whoami=${(await who).status()}`);
    await report(page, "signIn", watch, "inbox-surface", true);
    const response = await shared;
    const script = await response.text();
    log(
      `signIn shared=${scriptName(response.url())} bytes=${Buffer.byteLength(script)} template=${script.includes("agent-send-held")} send=${script.includes("sendKey")} retry=${script.includes("Retry")} stop=${script.includes("onStop")}`
    );
    log(`sharedBody=${script.trim()}`);
  });
});

for (const always of [false, true]) {
  test(`failed page script ${always ? "persistent" : "once"} @phone`, async ({ page }) => {
    const data = await seed();
    const watch = await observe(page);
    let documents = 0;
    let attempts = 0;
    page.on("request", (r) => {
      if (r.isNavigationRequest() && r.frame() === page.mainFrame()) documents++;
    });
    await page.route(pageScript, (route) =>
      ++attempts === 1 || always ? route.abort() : route.continue()
    );
    await page.goto(data.path, { waitUntil: "commit" });
    const box = page.getByTestId("error-boundary");
    if (always) await expect(box.getByRole("button", { name: "Reload Dispatch" })).toBeVisible();
    else await expect(hosted(page, data)).toBeVisible();
    await expectLoadSettled(watch.traffic);
    log(
      `failure=${always ? "persistent" : "once"} documents=${documents} attempts=${attempts} result=${always ? (await box.innerText()).slice(0, 175).replace(/\s+/gu, " ") : "card visible"}`
    );
    expect(documents).toBe(always ? 4 : 2);
    expect(attempts).toBe(documents);
  });
}

// SLOW(>=2s): Open each issue panel, return to the editor, and read the same question in the Inbox.
test("click all issue tabs and open an Inbox question @phone", async ({ page }, info) => {
  const data = await seed();
  const watch = await observe(page);
  const visited: string[] = [];
  try {
    await page.goto(data.path);
    await expect(hosted(page, data)).toBeVisible();
    const tabs = page.getByRole("tablist", { name: "Issue detail" }).getByRole("tab");
    await expect(tabs.first()).toHaveAccessibleName("Dashboard");
    const panels = await tabs.evaluateAll((nodes) =>
      nodes.map((n) => n.getAttribute("aria-controls"))
    );
    expect(panels).toContain("issue-spec-panel");
    expect(panels).toContain("issue-conversation-panel");
    for (const id of [
      ...panels.filter((name) => name !== "issue-spec-panel"),
      "issue-spec-panel",
    ]) {
      const tab = page.locator(`[role=tab][aria-controls="${id}"]`);
      await tab.click();
      await expect(tab).toHaveAttribute("aria-selected", "true");
      const panel = page.locator(`#${id}`);
      await expectQueriesSettled(page, watch.traffic, () => expect(panel).toBeVisible());
      await expect(panel).not.toBeEmpty();
      await expect(page.getByTestId("error-boundary")).toHaveCount(0);
      visited.push(id?.replace(/^issue-|-panel$/gu, "") ?? "missing");
    }
    await expect(hosted(page, data)).toBeVisible();
    await (info.project.name === "iphone" ? compactInboxLink(page) : sidebarInbox(page)).click();
    await expect(inboxRow(page, data.ask.id)).toBeVisible();
    const card = await askCard(page, data.ask.id);
    await expect(inboxPane(page).locator('[data-dispatch-ask-block="decide"]')).toContainText(
      question
    );
    await expect(card).toBeVisible();
    visited.push("Inbox", "question");
    await backToList(page);
    await expectLoadSettled(watch.traffic);
    await expect(page.getByTestId("error-boundary")).toHaveCount(0);
  } finally {
    log(
      `clicks=${visited.join(",")} url=${new URL(page.url()).pathname} errors=${JSON.stringify(watch.errors)}`
    );
  }
});
