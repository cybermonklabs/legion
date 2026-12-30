/** @stack real scratch: press areas of the small buttons at the places of review points 1 to 5 */
import type { Locator, Page } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import { CONTROL_LABELS, NODE_REFERENCES_WORDS } from "../web/src/features/issue-page/page-words";
import {
  createAsk,
  createComment,
  createIssue,
  createProject,
  patchIssue,
  requestApproval,
} from "./api";
import { loadThreads, openRow } from "./issue-page-threads";
import { expiredCredentialRequest, setPendingCredentialRequests } from "./fake-broker-helpers";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { composer, composerField } from "./issue-page-l";
import { expectIssuePageDrawn } from "./issue-page-g";
import { seedDetailsIssue } from "./issue-page-h";
import { primarySpec, putPlan, rowFacts } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { runClockUntil } from "./keyed-writes";
import { readPresses } from "./press-areas";
import { expect, test } from "./test";
import { asUser } from "./users";

const WIDTHS = [1280, 390] as const;

async function small(within: Locator): Promise<Locator> {
  await within.page().evaluate(() => {
    for (const old of document.querySelectorAll("[data-sb-read]")) old.removeAttribute("data-sb-read");
  });
  await within.locator("button").evaluateAll((all) => {
    for (const one of all) {
      const drawn = getComputedStyle(one, "::before");
      if (drawn.position !== "absolute" || drawn.content === "none") continue;
      one.setAttribute("data-sb-read", "");
    }
  });
  return within.locator("[data-sb-read]");
}

async function read(where: string, within: Locator): Promise<void> {
  const all = await readPresses(await small(within));
  console.log(`READ ${where}: ${all.length} small buttons`);
  for (const one of all) {
    const boxes = `face ${one.face.width}x${one.face.height} press ${one.press.width}x${one.press.height}`;
    console.log(`READ ${where} | ${one.name} | ${boxes} | ${one.faults.join("; ") || "clear"}`);
  }
}

async function tops(where: string, controls: Locator): Promise<void> {
  const all = await controls.evaluateAll((nodes) =>
    nodes.map((node) => {
      const box = node.getBoundingClientRect();
      const name = (node.textContent ?? "").trim().slice(0, 30);
      return `${name} x${Math.round(box.left)}-${Math.round(box.right)} y${box.top.toFixed(1)}-${box.bottom.toFixed(1)}`;
    })
  );
  console.log(`READ ${where} boxes: ${all.join(" || ") || "NONE FOUND"}`);
}

async function attempt(what: string, run: () => Promise<void>): Promise<void> {
  try {
    await run();
  } catch (error) {
    console.log(`READ ${what} FAILED: ${String(error).split("\n").slice(0, 3).join(" / ")}`);
  }
}

async function touchPage(
  browser: Parameters<typeof asUser>[0],
  width: number,
  body: (page: Page) => Promise<void>
): Promise<void> {
  const context = await asUser(browser, "alice", { hasTouch: true, viewport: { height: 900, width } });
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    page.setDefaultTimeout(30_000);
    await body(page);
  } finally {
    await context.close();
  }
}

test("scratch 1: failed reads", async ({ browser }) => {
  test.setTimeout(600_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: ":::requirement{#r-one}\nThe page draws it.\n:::\n",
    title: "Reads that fail",
  });
  await createComment(issue.key, { body: "A comment." }, { login: "bob" });
  await putPlan(issue.key, [
    { acceptance: ["It is drawn."], description: "Draw it.", id: "t1", title: "Draw it" } as never,
  ]).catch((error: unknown) => console.log(`READ plan not written: ${String(error).slice(0, 200)}`));
  for (const width of WIDTHS) {
    for (const preset of ["conversation", "spec", "plan", "threads", "verification", "decisions"] as const) {
      await attempt(`${width} ${preset}`, () =>
        touchPage(browser, width, async (page) => {
          await page.route(
            (url) =>
              url.pathname.startsWith("/api/v1/") &&
              url.pathname !== `/api/v1/issues/${issue.key}` &&
              /\/(comments|messages|asks|blocks|coverage|results|decisions|events|steps|plans?|handoffs|legion|references|threads|collaborators|ask-threads|subscribers|artifacts\/)/.test(
                url.pathname
              ),
            (route) =>
              route.request().method() === "GET"
                ? route.fulfill({ json: { code: "INTERNAL", error: "boom" }, status: 500 })
                : route.fallback()
          );
          await gotoIssue(page, presetPath(issue.key, preset));
          if (preset !== "threads") await expectIssuePageDrawn(page);
          await expect(page.getByRole("button", { exact: true, name: "Retry" }).first()).toBeVisible();
          await page.waitForTimeout(6_000);
          await read(`1 ${width} ${preset}`, page.locator("[data-issue-page]"));
          if (preset === "conversation") {
            await openDetails(page);
            await page.waitForTimeout(4_000);
            await read(`1 ${width} details`, marginShell(page));
          }
        })
      );
    }
  }
});

test("scratch 2: a comment's facts", async ({ browser }) => {
  test.setTimeout(400_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A comment that is cited" });
  const cited = await createComment(issue.key, { body: "The cited comment." }, { login: "bob" });
  await createComment(
    issue.key,
    { body: `See dispatch://${issue.key}/comment/${cited.id} for it.` },
    { login: "bob" }
  );
  const own = await createComment(issue.key, { body: "Alice's own words." }, { login: "alice" });
  for (const width of WIDTHS) {
    await attempt(`2 ${width}`, () =>
      touchPage(browser, width, async (page) => {
        for (const id of [cited.id, own.id]) {
          const facts = await rowFacts(page, issue.key, id);
          const open = facts.getByRole("button", {
            exact: true,
            name: NODE_REFERENCES_WORDS.what_references,
          });
          await expect(open).toBeVisible();
          await read(`2 ${width} closed`, facts);
          await open.click();
          await page.waitForTimeout(2_000);
          await read(`2 ${width} open`, facts);
          await tops(`2 ${width}`, facts.locator("button, a"));
        }
      })
    );
  }
});

test("scratch 3: Details", async ({ browser }) => {
  test.setTimeout(600_000);
  const seeded = await seedDetailsIssue();
  await createProject({ key: "WMWMWMWMWM", name: "Wide" });
  const wide = await createIssue({ force: true, project: "WMWMWMWMWM", title: "A parent with a wide key" });
  const short = await createIssue({ force: true, project: "DET", title: "Short" });
  const shorter = await createIssue({ force: true, project: "DET", title: "Two" });
  const under = await createIssue({ force: true, parent: wide.key, project: "WMWMWMWMWM", title: "Under it" });
  await patchIssue(under.key, { blocked_by: [short.key, shorter.key], route: "role:architect" });
  for (const width of [1280, 1000, 390]) {
    await attempt(`3 wide ${width}`, () =>
      touchPage(browser, width, async (page) => {
        await gotoIssue(page, `/issues/${under.key}/conversation`);
        await openDetails(page);
        const details = marginShell(page);
        await expect(details.getByRole("button", { name: CONTROL_LABELS.edit_parent })).toBeVisible();
        await page.waitForTimeout(1_500);
        for (const row of ["Parent", "Blocked by", "Default route"]) {
          await tops(`3 wide ${width} ${row}`, details.locator(`[data-details-property="${row}"] :is(a, button)`));
        }
        await read(`3 wide ${width}`, details);
      })
    );
    await attempt(`3 refused ${width}`, () =>
      touchPage(browser, width, async (page) => {
        await page.route(
          (url) =>
            url.pathname.startsWith("/api/v1/") &&
            !["/api/v1/me", `/api/v1/issues/${seeded.keys.one}`].includes(url.pathname) &&
            /\/(issues|references|subscribers|priorities|github|comments|messages|asks|events|legion|collaborators|components|architecture)/.test(url.pathname),
          (route) =>
            route.request().method() === "GET"
              ? route.fulfill({ json: { code: "FORBIDDEN", error: "refused" }, status: 403 })
              : route.fallback()
        );
        await gotoIssue(page, `/issues/${seeded.keys.one}/conversation`);
        await openDetails(page);
        const details = marginShell(page);
        await expect(details.getByRole("button", { name: CONTROL_LABELS.edit_parent })).toBeVisible();
        await page.waitForTimeout(4_000);
        await read(`3 refused ${width}`, details);
      })
    );
  }
  for (const width of [1280, 1024, 390]) {
    await attempt(`3 ${width}`, () =>
      touchPage(browser, width, async (page) => {
        await gotoIssue(page, `/issues/${seeded.keys.one}/conversation`);
        await openDetails(page);
        const details = marginShell(page);
        await expect(details.getByRole("button", { name: CONTROL_LABELS.edit_parent })).toBeVisible();
        await page.waitForTimeout(1_500);
        const across = await details.evaluate((node) => Math.round(node.getBoundingClientRect().width));
        console.log(`READ 3 ${width}: Details is ${across} px wide`);
        for (const row of ["Parent", "Blocked by", "Claim"]) {
          await tops(`3 ${width} ${row}`, details.locator(`[data-details-property="${row}"] :is(a, button)`));
        }
        await read(`3 ${width}`, details);
      })
    );
  }
});

test("scratch 4: a late write under a box", async ({ browser }) => {
  test.setTimeout(900_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "The spec.", title: "Late writes" });
  const ask = await createAsk(issue.key, {
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Ship it?",
  });
  const asked = await requestApproval(issue.primary_artifact_id ?? "", { summary: "Read it." });
  const approval = asked.ask?.id ?? "";
  const down = (page: Page) =>
    page.route("**/api/v1/**", (route) =>
      route.request().method() === "GET" || route.request().url().includes("/me/")
        ? route.fallback()
        : route.fulfill({ json: { code: "UNAVAILABLE", error: "Dispatch is down." }, status: 503 })
    );
  const late = async (page: Page, within: Locator) => {
    const stop = within.getByRole("button", { exact: true, name: "Stop trying" }).first();
    await runClockUntil(page, expect(stop).toBeVisible({ timeout: 90_000 }));
  };
  for (const width of [1280, 1000, 390] as const) {
    await attempt(`4 ${width} composer`, () =>
      touchPage(browser, width, async (page) => {
        await down(page);
        await page.clock.install();
        await gotoIssue(page, `/issues/${issue.key}/conversation`);
        await expectIssuePageDrawn(page);
        await composerField(page).fill("A comment Dispatch never takes.");
        await composerField(page).press("Control+Enter");
        if (!(await composer(page).getByRole("status").first().isVisible())) {
          await composerField(page).press("Enter");
        }
        await late(page, composer(page));
        await tops(`4 ${width} composer`, composer(page).locator("button, textarea"));
        await read(`4 ${width} composer`, composer(page));
      })
    );
    await attempt(`4 ${width} answer in the Inbox`, () =>
      touchPage(browser, width, async (page) => {
        await down(page);
        await page.clock.install();
        await page.goto(`/?item=${ask.id}&assignee=everyone`);
        const card = page.getByTestId(`ask-${ask.id}`).first();
        await card.getByRole("radio", { name: "Ship" }).check();
        await card.getByRole("button", { exact: true, name: "Answer" }).click();
        await late(page, card);
        await tops(`4 ${width} answer`, card.locator("button, textarea"));
        await read(`4 ${width} answer`, card);
      })
    );
    await attempt(`4 ${width} answer on the issue page`, () =>
      touchPage(browser, width, async (page) => {
        await down(page);
        await page.clock.install();
        await loadThreads(page, issue.key);
        await openRow(page, issue.key, ask.id);
        const body = page.locator("[data-issue-page]");
        await body.locator("[data-ask-answer]").first().fill("Ship it.");
        await body.getByRole("button", { exact: true, name: "Answer" }).first().click();
        await late(page, body);
        await tops(`4 ${width} page answer`, body.locator("[data-acts-at-once], [data-acts-at-once] ~ *"));
        await read(`4 ${width} page answer`, body);
      })
    );
    await attempt(`4 ${width} approval in the Inbox`, () =>
      touchPage(browser, width, async (page) => {
        await down(page);
        await page.clock.install();
        await page.goto(`/?item=${approval}&assignee=everyone`);
        const main = page.locator("main");
        await main.getByRole("button", { name: /^Approve/ }).first().click();
        await late(page, main);
        await read(`4 ${width} approval`, main);
      })
    );
    await attempt(`4 ${width} approval on the document`, () =>
      touchPage(browser, width, async (page) => {
        await down(page);
        await page.clock.install();
        await page.goto(`/issues/${issue.key}/artifacts/${(await primarySpec(issue.key)).slug}`);
        const body = page.locator("main");
        await body.getByRole("button", { name: /^Approve/ }).first().click();
        await late(page, body);
        await read(`4 ${width} document approval`, body);
      })
    );
  }
});

test("scratch 6: a late reason in the dialog", async ({ browser }) => {
  test.setTimeout(400_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "The spec.", title: "Late reasons" });
  await requestApproval(issue.primary_artifact_id ?? "", { summary: "Read it." });
  const slug = (await primarySpec(issue.key)).slug;
  for (const width of WIDTHS) {
    await attempt(`6 ${width}`, () =>
      touchPage(browser, width, async (page) => {
        await page.route("**/api/v1/**", (route) =>
          route.request().method() === "GET" || route.request().url().includes("/me/")
            ? route.fallback()
            : route.fulfill({ json: { code: "UNAVAILABLE", error: "Down." }, status: 503 })
        );
        await page.clock.install();
        await page.goto(`/issues/${issue.key}/artifacts/${slug}`);
        await page.getByRole("button", { exact: true, name: "Request changes" }).first().click();
        const dialog = page.getByRole("dialog", { name: "Request changes" });
        await dialog.locator("textarea").fill("Say why.");
        await dialog.getByRole("button", { name: "Request changes" }).click();
        const stop = dialog.getByRole("button", { exact: true, name: "Stop trying" });
        await runClockUntil(page, expect(stop).toBeVisible({ timeout: 90_000 }));
        await tops(`6 ${width}`, dialog.locator("button, textarea, p"));
        await read(`6 ${width}`, dialog);
      })
    );
  }
});

test("scratch 5: an expired credential request", async ({ browser }) => {
  test.setTimeout(300_000);
  const at = (hours: number) => new Date(Date.now() - hours * 3_600_000).toISOString();
  const expired = (id: string, ...identifiers: string[]) =>
    expiredCredentialRequest(
      {
        approve_url: `https://secrets.internal.example/approve/${id}`,
        approver: "alice",
        dispatch_scopes: null,
        identifiers,
        kind: "agent_secret",
        reason: "",
        record_id: id,
        requested_at: at(2),
        session: { enrollment: null, request: null },
      },
      at(1)
    );
  await setPendingCredentialRequests([
    expired("record-a", "RETIRED_API_KEY"),
    expired("record-b", "A_MUCH_LONGER_NAME_OF_A_RETIRED_API_KEY_THAT_TAKES_ITS_OWN_LINE"),
    expired("record-c", ...Array.from({ length: 6 }, (_, at) => `RETIRED_API_KEY_NUMBER_${at}`)),
    expired("record-d", ...Array.from({ length: 9 }, (_, at) => `RETIRED_API_KEY_NUMBER_${at}`)),
  ]);
  for (const width of WIDTHS) {
    await attempt(`5 ${width}`, () =>
      touchPage(browser, width, async (page) => {
        await page.goto("/");
        const requests = page.getByRole("region", { name: "Credential requests" });
        await expect(requests.getByRole("button", { name: /^Dismiss/ }).first()).toBeVisible();
        await tops(`5 ${width}`, requests.locator("button, p"));
        await read(`5 ${width}`, requests);
      })
    );
  }
});
