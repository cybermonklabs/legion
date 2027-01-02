/** @stack real each row seeds its own page; the case holds the write of one press, reloads where it says so, and then refuses it. */
import { setLiveSessions } from "./agents";
import {
  baseUrl,
  createIssue,
  createProject,
  createProjectDocument,
  e2eAgentToken,
  requestApproval,
  userHeaders,
} from "./api";
import { turnOnCheckIn } from "./check-ins";
import { handOnPerson } from "./hand-on";
import { afterPress, untilRoutesSeeRequests } from "./held-press";
import { inboxPane, selectRow } from "./inbox-pane";
import { replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { gotoIssue } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import { issueHeader } from "./issue-page-p";
import { sessionIds } from "./session-ids";
import { expect, type Locator, type Page, test } from "./test";
import { withAlice } from "./users";

const SIZE = { viewport: { height: 900, width: 1440 } };
const AGENT = {
  actor: { id: "e2e-session", kind: "session" as const, origin: { session_title: "architect" } },
  as: "agent" as const,
};

const at = (page: Page) =>
  page.evaluate(() => {
    const own = document.activeElement;
    if (own === null || own === document.body) return "BODY";
    return `${own.tagName} ${(own.getAttribute("aria-label") ?? own.textContent ?? "").trim().replace(/\s+/gu, " ").slice(0, 60)}`;
  });

const button = (surface: Locator | Page, name: string | RegExp) =>
  surface.getByRole("button", { exact: true, name });

async function nodeOf(control: Locator, what: string) {
  await expect(control, `STEP ${what} is drawn`).toBeVisible({ timeout: 15_000 });
  const node = await control.elementHandle();
  if (node === null) throw new Error(`STEP no ${what}`);
  return () =>
    node.evaluate((each) => ({
      busy: each.getAttribute("aria-busy"),
      focused: each === document.activeElement,
      held: each.getAttribute("aria-disabled"),
      label: each.getAttribute("aria-label"),
      native: each.matches(":disabled"),
      stands: each.isConnected,
      text: (each.textContent ?? "").replace(/\s+/gu, " ").trim(),
    }));
}

async function holdWrites(page: Page, url: RegExp) {
  const gate = Promise.withResolvers<void>();
  const sent: string[] = [];
  await page.route(url, async (route) => {
    if (route.request().method() === "GET") return route.fallback();
    sent.push(`${route.request().method()} ${new URL(route.request().url()).pathname}`);
    await gate.promise;
    return route
      .fulfill({ json: { code: "FORBIDDEN", error: "Not now." }, status: 403 })
      .catch(() => undefined);
  });
  await untilRoutesSeeRequests(page);
  return { gate, sent };
}

const PLACES: Record<string, (page: Page) => Promise<Locator>> = {
  "a project document's page": async (page) => {
    const doc = await createProjectDocument(
      "CORE",
      { content: "# Runbook\n", name: "runbook.md" },
      AGENT
    );
    await requestApproval(doc.artifact.id, {}, AGENT);
    await page.goto(`/projects/CORE/documents/${doc.artifact.slug}`);
    return page.getByTestId("artifact-header");
  },
  "the new issue page": async (page) => {
    const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
    await requestApproval(issue.primary_artifact_id, {}, AGENT);
    await withIssuePage(page.context(), "alice");
    await gotoIssue(page, `/issues/${issue.key}`);
    return issueHeader(page);
  },
  "the old issue page": async (page) => {
    const issue = await createIssue({ project: "CORE", spec: "The plan.", title: "Design gate" });
    await requestApproval(issue.primary_artifact_id, {}, AGENT);
    await page.goto(`/issues/${issue.key}`);
    return page.getByTestId("issue-state");
  },
};

async function postUnder(key: string, kind: "asks" | "comments", body: object, headers: object) {
  const response = await fetch(new URL(`/api/v2/issues/${key}/${kind}`, baseUrl), {
    body: JSON.stringify({ ...body, under: `dispatch://${key}` }),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `STEP a seeded row: ${await response.clone().text()}`).toBe(true);
}

// SLOW(>=2s): one page whose hand-on is held for a moment and then refused.
test("held complete 4: a question of the outline handed on from its menu says so in its row while the write is out, and the focus stays off the page body", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  const question = "Which entries does the log keep?";
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
  await postUnder(issue.key, "comments", { body: "By the gate." }, await userHeaders("bob"));
  await postUnder(
    issue.key,
    "asks",
    {
      actor: { id: sessionIds.planner, kind: "session" },
      options: [{ label: "All" }, { label: "Some" }],
      question,
    },
    { Authorization: `Bearer ${e2eAgentToken}` }
  );
  await withAlice(
    browser,
    async (page) => {
      await page.goto(`/issues/${issue.key}/conversation?conversation=tree`);
      const row = page.locator("[data-tree-row]").filter({ hasText: question }).first();
      await expect(row, "STEP the question is drawn").toBeVisible({ timeout: 15_000 });
      const idle = (await row.innerText()).replace(/\s+/gu, " ");
      const more = row.locator("[data-ask-menu-button]");
      const item = page.locator('[data-ask-menu] [data-ask-menu-item="hand-on"]');
      await more.press("Enter");
      await page.waitForTimeout(700);
      const byEnter = [
        await item.count(),
        await item.first().isVisible(),
        await more.getAttribute("aria-expanded"),
        await more.getAttribute("aria-label"),
        await at(page),
      ].join(" | ");
      console.log(`SAID kept hand on, Enter on the menu's button: ${byEnter}`);
      if (!(await item.first().isVisible())) await more.click();
      await expect(item, "STEP the menu is open").toBeVisible();
      const { gate, sent } = await holdWrites(page, /\/asks\/[^/]+(?:\/.*)?$/u);
      await item.press("Enter");
      const people = page.getByRole("dialog", { name: "Hand this question to" });
      await handOnPerson(people, "bob").click();
      await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
      await afterPress(page);
      const busy = (await row.innerText()).replace(/\s+/gu, " ");
      const during = await at(page);
      gate.resolve();
      await page.waitForTimeout(1_500);
      const after = (await row.innerText()).replace(/\s+/gu, " ");
      const end = await at(page);
      console.log(
        `SAID kept hand on: sent ${sent.join(", ")} | idle "${idle.slice(0, 90)}" | busy "${busy.slice(0, 120)}" focus ${during} | after "${after.slice(0, 140)}" focus ${end}`
      );
      expect.soft(busy, "the row says that it is handed on").toContain("Handing on…");
      expect.soft(after, "and no more once it is refused").not.toContain("Handing on…");
      expect.soft(after, "the failure stands in the row").toMatch(/Not now\.|Could not hand/u);
      expect.soft(sent.length, "one write").toBe(1);
      expect.soft(during, "while the write runs").not.toBe("BODY");
      expect(end).not.toBe("BODY");
    },
    SIZE
  );
});

// SLOW(>=2s): one page loaded two times, whose review is held over the load and then refused.
for (const place of ["the old issue page", "the new issue page"] as const)
  for (const verdict of ["Approve", "Request changes"] as const)
    test(`held complete 4: ${verdict} on ${place}, kept over a reload, says that it runs there, and the other button keeps its words`, async ({
      browser,
    }) => {
      test.setTimeout(60_000);
      await createProject({ key: "CORE", name: "Core" });
      await withAlice(
        browser,
        async (page) => {
          const open = PLACES[place];
          if (open === undefined) throw new Error(`STEP no ${place}`);
          const surface = await open(page);
          const { gate, sent } = await holdWrites(page, /\/reviews$/u);
          await button(surface, verdict).press("Enter");
          if (verdict === "Request changes") {
            const dialog = page.getByRole("dialog", { name: "Request changes" });
            await dialog.getByRole("textbox").first().fill("Name the rollback step.");
            await button(dialog, "Request changes").press("Enter");
          }
          await expect.poll(() => sent.length, { message: "STEP one review goes out" }).toBe(1);
          await page.reload();
          await expect.poll(() => sent.length, { message: "STEP it goes out again" }).toBe(2);
          const approve = await nodeOf(button(surface, /^Approv(?:e|ing)\b/u), "Approve");
          const changes = await nodeOf(
            surface.getByRole("button", { name: /^(?:Request changes|Submitting|Requesting)\b/u }),
            "Request changes"
          );
          await page.waitForTimeout(600);
          const approveBusy = await approve();
          const changesBusy = await changes();
          gate.resolve();
          await page.waitForTimeout(1_500);
          const approveAfter = await approve();
          const changesAfter = await changes();
          console.log(
            `SAID kept ${verdict}, ${place}: approve "${approveBusy.text}" [${approveBusy.label}] held ${approveBusy.held} | changes "${changesBusy.text}" [${changesBusy.label}] held ${changesBusy.held} | sent ${sent.length} | after "${approveAfter.text}" ${approveAfter.held} "${changesAfter.text}" ${changesAfter.held} stands ${approveAfter.stands} ${changesAfter.stands}`
          );
          const own = verdict === "Approve" ? approveBusy : changesBusy;
          const other = verdict === "Approve" ? changesBusy : approveBusy;
          expect.soft(own.text, "the sent one says that it runs").toMatch(/ing\b.*…/u);
          expect
            .soft(other.text, "the other keeps its words")
            .toBe(verdict === "Approve" ? "Request changes" : "Approve");
          expect
            .soft([approveBusy.held, changesBusy.held], "both are held")
            .toEqual(["true", "true"]);
          if (approveAfter.stands) expect.soft(approveAfter.text, "idle again").toBe("Approve");
          if (changesAfter.stands) expect(changesAfter.text, "idle again").toBe("Request changes");
        },
        SIZE
      );
    });

// SLOW(>=2s): one page loaded two times, whose write is held over the load and then refused.
test("held complete 4: the check-in's menu stays shut at the mouse's press and says Saving… while a write kept over a reload is out", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Calendar release" });
  const thread = await seedCommentThread(issue.key, "What is ready?", "The checks are running.");
  await turnOnCheckIn("alice", issue.key, thread, THREAD_SESSION.session_id);
  await withAlice(
    browser,
    async (page) => {
      await page.goto("/");
      await selectRow(page, replyRowId(thread));
      const foot = inboxPane(page).locator("[data-check-in-foot-line]");
      const trigger = foot.getByRole("button").first();
      const menu = page.getByRole("menu", { exact: true, name: "Check-in" });
      await trigger.press("Enter");
      const { gate, sent } = await holdWrites(page, /\/api\/v2\/issues\/[^/]+$/u);
      await menu.getByRole("menuitem", { exact: true, name: "Pause" }).press("Enter");
      await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
      await page.reload();
      await expect.poll(() => sent.length, { message: "STEP it goes out again" }).toBe(2);
      if ((await trigger.count()) === 0) await selectRow(page, replyRowId(thread));
      await expect(trigger, "STEP the line is drawn").toBeVisible();
      await page.waitForTimeout(600);
      const held = await trigger.getAttribute("aria-disabled");
      const pane = (await inboxPane(page).innerText()).replace(/\s+/gu, " ");
      const says = pane.match(/.{0,40}Saving….{0,20}/u)?.[0] ?? "nothing";
      await trigger.click({ force: true });
      await page.waitForTimeout(700);
      const opened = await menu.isVisible();
      const during = await at(page);
      gate.resolve();
      await page.waitForTimeout(1_200);
      const after = await trigger.getAttribute("aria-disabled");
      console.log(
        `SAID kept menu: held ${held} says "${says}" | opened ${opened} focus ${during} | sent ${sent.length} | after held ${after} focus ${await at(page)}`
      );
      expect.soft(held, "the button is held").toBe("true");
      expect.soft(says, "the line says that it saves").toContain("Saving…");
      expect.soft(opened, "the menu stays shut").toBe(false);
      expect.soft(sent.length, "nothing more is sent").toBe(2);
      expect(after, "free again once it is refused").not.toBe("true");
    },
    SIZE
  );
});
