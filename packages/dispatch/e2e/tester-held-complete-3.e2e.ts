/** @stack real each row seeds its own page; the case holds the write of one press and then refuses it, which the server does not do on demand. */
import { blockedByControlName } from "../web/src/features/issue-page/details-names";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { setLiveSessions } from "./agents";
import {
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  putArchitectureSource,
  requestApproval,
  syncArchitectureSource,
} from "./api";
import { turnOnCheckIn } from "./check-ins";
import { seedFakeGithub } from "./fake-github-helpers";
import { afterPress, untilRoutesSeeRequests } from "./held-press";
import { inboxPane, selectRow } from "./inbox-pane";
import { replyRowId, seedCommentThread, THREAD_SESSION } from "./inbox-threads";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, openDetails } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { issueHeader } from "./issue-page-p";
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
    return route.fulfill({ json: { code: "FORBIDDEN", error: "Not now." }, status: 403 });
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

for (const [place, open] of Object.entries(PLACES)) {
  // SLOW(>=2s): one page whose review is held for a moment and then refused.
  test(`held complete: Approve on ${place} says that it approves while its review is out, and Approve again once it is refused`, async ({
    browser,
  }) => {
    test.setTimeout(60_000);
    await createProject({ key: "CORE", name: "Core" });
    await withAlice(
      browser,
      async (page) => {
        const surface = await open(page);
        const approve = await nodeOf(button(surface, /^Approve\b/u), "Approve");
        const beside = await nodeOf(button(surface, /^Request changes\b/u), "Request changes");
        const { gate, sent } = await holdWrites(page, /\/reviews$/u);
        const idle = await approve();
        const besideIdle = await beside();
        await button(surface, /^Approve\b/u).focus();
        await page.keyboard.press("Enter");
        await expect.poll(() => sent.length, { message: "STEP one review goes out" }).toBe(1);
        await afterPress(page);
        const busy = await approve();
        const besideBusy = await beside();
        await page.keyboard.press("Enter");
        await afterPress(page);
        const writes = sent.length;
        gate.resolve();
        await page.waitForTimeout(1_500);
        const after = await approve();
        const end = await at(page);
        console.log(
          `SAID held approve, ${place}: idle "${idle.text}" [${idle.label}] | busy "${busy.text}" [${busy.label}] held ${busy.held} focused ${busy.focused} | beside "${besideBusy.text}" [${besideBusy.label}] held ${besideBusy.held} | sent ${writes} ${sent[0]} | after "${after.text}" [${after.label}] stands ${after.stands} focus ${end}`
        );
        expect.soft(busy.text, "its own words say that it runs").toMatch(/^Approving\b.*…/u);
        if (busy.label !== null)
          expect.soft(busy.label, "its name says so too").toMatch(/^Approving\b/u);
        expect.soft(busy.focused, "the focus stays on it").toBe(true);
        expect.soft([busy.held, busy.native], "it is held, not disabled").toEqual(["true", false]);
        expect
          .soft([besideBusy.text, besideBusy.label], "Request changes keeps its words")
          .toEqual([besideIdle.text, besideIdle.label]);
        expect.soft(writes, "a second press sends nothing").toBe(1);
        if (after.stands)
          expect
            .soft([after.text, after.label], "its idle words come back")
            .toEqual([idle.text, idle.label]);
        expect(end).not.toBe("BODY");
      },
      SIZE
    );
  });

  // SLOW(>=2s): one page whose change request is held for a moment and then refused.
  test(`held complete: Request changes on ${place} says that it runs while its review is out, in its dialog and once the dialog is shut, and Approve keeps its words`, async ({
    browser,
  }) => {
    test.setTimeout(60_000);
    await createProject({ key: "CORE", name: "Core" });
    await withAlice(
      browser,
      async (page) => {
        const surface = await open(page);
        const approve = await nodeOf(button(surface, /^Approve\b/u), "Approve");
        const opener = await nodeOf(button(surface, /^Request changes\b/u), "Request changes");
        const approveIdle = await approve();
        const openerIdle = await opener();
        const { gate, sent } = await holdWrites(page, /\/reviews$/u);
        await button(surface, /^Request changes\b/u).press("Enter");
        const dialog = page.getByRole("dialog", { name: "Request changes" });
        await dialog.getByRole("textbox").first().fill("Name the rollback step.");
        const submit = await nodeOf(button(dialog, /^Request changes\b/u), "the dialog's button");
        const submitIdle = await submit();
        await button(dialog, /^Request changes\b/u).focus();
        await page.keyboard.press("Enter");
        await expect.poll(() => sent.length, { message: "STEP one review goes out" }).toBe(1);
        await afterPress(page);
        const busy = await submit();
        const approveBusy = await approve();
        const openerBehind = await opener();
        await page.keyboard.press("Enter");
        await afterPress(page);
        await page.keyboard.press("Escape");
        await page.waitForTimeout(600);
        const shut = (await dialog.count()) === 0;
        const openerBusy = await opener();
        const where = await at(page);
        let openedAgain = 0;
        if (shut) {
          await page.keyboard.press("Enter");
          await page.waitForTimeout(600);
          openedAgain = await dialog.count();
        }
        const writes = sent.length;
        gate.resolve();
        await page.waitForTimeout(1_500);
        const openerAfter = await opener();
        const end = await at(page);
        console.log(
          `SAID held changes, ${place}: dialog idle "${submitIdle.text}" busy "${busy.text}" focused ${busy.focused} | behind: opener "${openerBehind.text}" [${openerBehind.label}] approve "${approveBusy.text}" | Escape shuts ${shut}: opener "${openerBusy.text}" [${openerBusy.label}] held ${openerBusy.held} focus ${where} opened again ${openedAgain} | sent ${writes} | after "${openerAfter.text}" [${openerAfter.label}] focus ${end}`
        );
        expect.soft(busy.text, "the dialog's button says that it runs").toMatch(/ing\b.*…/u);
        expect.soft(busy.focused, "the focus stays on it").toBe(true);
        expect
          .soft([approveBusy.text, approveBusy.label], "Approve keeps its words")
          .toEqual([approveIdle.text, approveIdle.label]);
        expect.soft(openerBusy.text, "the opener says that it runs").toMatch(/ing\b.*…/u);
        if (openerBusy.label !== null)
          expect.soft(openerBusy.label, "and in its name").toMatch(/ing\b/u);
        expect.soft(openedAgain, "the held opener opens nothing").toBe(0);
        expect.soft(writes, "a second press sends nothing").toBe(1);
        if (shut)
          expect
            .soft([openerAfter.text, openerAfter.label], "its idle words come back")
            .toEqual([openerIdle.text, openerIdle.label]);
        expect.soft(where, "after Escape").not.toBe("BODY");
        expect(end).not.toBe("BODY");
      },
      SIZE
    );
  });
}

// SLOW(>=2s): one page whose write is held while its dialog is shut and its menu opened again.
test('held complete: "Get a check-in…" in More says that it runs while the write of its dialog is out, and opens nothing at a press', async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Calendar export" });
  const { id } = await createComment(issue.key, { body: "Which fields are exported?" });
  await createComment(issue.key, { body: "All of them.", reply_to: id }, { login: "bob" });
  await withAlice(
    browser,
    async (page) => {
      await page.goto("/");
      await selectRow(page, replyRowId(id));
      const pane = inboxPane(page);
      const more = pane.locator("[data-ask-more]").first();
      const menu = pane.locator("[data-ask-more-menu]").first();
      await more.press("Enter");
      await menu.getByRole("menuitem", { name: "Get a check-in…" }).press("Enter");
      const dialog = page.getByRole("dialog", { name: "The agent for this check-in" });
      const { gate, sent } = await holdWrites(page, /\/api\/v2\/issues\/[^/]+$/u);
      await button(dialog, "Get a check-in").press("Enter");
      await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
      await page.keyboard.press("Escape");
      await expect(dialog, "STEP Escape shuts the dialog").toHaveCount(0);
      const shut = await at(page);
      if (await menu.isHidden()) await more.press("Enter");
      await expect(menu, "STEP More is open").toBeVisible();
      const item = menu.getByRole("menuitem", { name: /^Get(?:ting)? a check-in/u });
      const row = await nodeOf(item, "the row");
      const busy = await row();
      await item.focus();
      await page.keyboard.press("Enter");
      await page.waitForTimeout(600);
      const opened = await dialog.count();
      const during = await at(page);
      gate.resolve();
      await page.waitForTimeout(1_500);
      const end = await at(page);
      console.log(
        `SAID held new check-in: after Escape ${shut} | row "${busy.text}" held ${busy.held} | pressed: dialogs ${opened} focus ${during} | sent ${sent.length} | end ${end}`
      );
      expect.soft(busy.text, "the row says that it runs").toMatch(/^Getting a check-in…$/u);
      expect.soft(busy.held, "the row is held").toBe("true");
      expect.soft(opened, "a press on it opens nothing").toBe(0);
      expect.soft(shut, "after Escape").not.toBe("BODY");
      expect.soft(during, "after the press").not.toBe("BODY");
      expect(end).not.toBe("BODY");
    },
    SIZE
  );
});

// SLOW(>=2s): one page whose write is held for a moment.
for (const by of ["the mouse", "Enter", "ArrowDown"] as const)
  test(`held complete: the check-in's menu, pressed with ${by} while its write runs, does not open`, async ({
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
        const trigger = inboxPane(page)
          .locator("[data-check-in-foot-line]")
          .getByRole("button")
          .first();
        const menu = page.getByRole("menu", { exact: true, name: "Check-in" });
        await trigger.press("Enter");
        const { gate, sent } = await holdWrites(page, /\/api\/v2\/issues\/[^/]+$/u);
        await menu.getByRole("menuitem", { exact: true, name: "Pause" }).press("Enter");
        await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
        await expect(menu, "STEP the menu is shut").toBeHidden();
        const held = await trigger.getAttribute("aria-disabled");
        if (by === "the mouse") await trigger.click({ force: true });
        else await trigger.press(by);
        await page.waitForTimeout(700);
        const opened = await menu.isVisible();
        const expanded = await trigger.getAttribute("aria-expanded");
        const during = await at(page);
        gate.resolve();
        await page.waitForTimeout(1_200);
        const end = await at(page);
        console.log(
          `SAID held menu by ${by}: held ${held} | opened ${opened} expanded ${expanded} focus ${during} | sent ${sent.length} | end ${end}`
        );
        expect.soft(opened, "the menu stays shut").toBe(false);
        expect.soft(expanded, "and says so").not.toBe("true");
        expect.soft(sent.length, "nothing more is sent").toBe(1);
        expect.soft(during, "while the write runs").not.toBe("BODY");
        expect(end).not.toBe("BODY");
      },
      SIZE
    );
  });

// SLOW(>=2s): one page whose write is held for a moment and then refused.
test("held complete: Enter twice in the box of Blocked by sends one write, and the focus stays in the box", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  await createProject({ key: "CORE", name: "Core" });
  const other = await createIssue({ project: "CORE", title: "The other" });
  const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
  await withAlice(
    browser,
    async (page) => {
      await withIssuePage(page.context(), "alice");
      await gotoIssue(page, `/issues/${issue.key}`);
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
      await button(row, blockedByControlName(issue.key, 0)).press("Enter");
      const box = row.getByLabel(`Issues ${issue.key} waits on`, { exact: true });
      await box.fill(other.key);
      const save = await nodeOf(button(row, CONTROL_LABELS.save_blocked_by), "Save");
      const { gate, sent } = await holdWrites(page, /\/issues\/[^/]+(?:\/blockers?.*)?$/u);
      await box.press("Enter");
      await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
      await afterPress(page);
      await page.keyboard.press("Enter");
      await page.waitForTimeout(700);
      const busy = await save();
      const during = await at(page);
      const boxHeld = await box.evaluate(
        (each: HTMLInputElement) => each.readOnly || each.getAttribute("aria-disabled") === "true"
      );
      const boxNative = await box.evaluate((each) => each.matches(":disabled"));
      await page.keyboard.type("x");
      const typed = await box.inputValue();
      gate.resolve();
      await page.waitForTimeout(1_500);
      const after = await save();
      const end = await at(page);
      console.log(
        `SAID held blocked by: sent ${sent.length} ${sent.join(", ")} | Save "${busy.text}" held ${busy.held} focus ${during} box held ${boxHeld} disabled ${boxNative} typed "${typed}" | after "${after.text}" focus ${end}`
      );
      expect.soft(sent.length, "one write for two presses").toBe(1);
      expect.soft(busy.text, "Save says that it runs").toMatch(/^Saving\b.*…/u);
      expect.soft(during, "the focus stays in the box").toMatch(/^(?:INPUT|TEXTAREA)/u);
      expect.soft([boxHeld, boxNative], "the box is held, not disabled").toEqual([true, false]);
      expect.soft(typed, "it takes no words while its write runs").toBe(other.key);
      if (after.stands)
        expect.soft(after.text, "its idle words come back").toBe(CONTROL_LABELS.save_blocked_by);
      expect(end).not.toBe("BODY");
    },
    SIZE
  );
});

// SLOW(>=2s): one page whose write is held for a moment and then refused.
for (const field of ["Labels", "Components"] as const)
  test(`held complete: the button of ${field} on the old issue page says in its name that it saves while its write runs, and has its own name again once it is refused`, async ({
    browser,
  }) => {
    test.setTimeout(90_000);
    await createProject({ key: "CORE", name: "Core" });
    await seedFakeGithub({
      "legion/arch": {
        contents: "read",
        files: { "web.md": "---\ntitle: Web\n---\nThe SPA.\n" },
        installation_id: 101,
      },
    });
    await putArchitectureSource("CORE", { branch: "main", repo: "legion/arch" });
    await syncArchitectureSource("CORE", "legion/arch");
    await createIssue({ labels: ["bug"], project: "CORE", title: "The other" });
    const issue = await createIssue({ project: "CORE", title: "Hang the lanterns" });
    await withAlice(
      browser,
      async (page) => {
        await page.goto(`/issues/${issue.key}`);
        await openIssueDetails(page);
        const control =
          field === "Labels"
            ? button(page, "Edit labels")
            : page
                .getByTestId("issue-components")
                .getByRole("button", { name: `Edit components of ${issue.key}` });
        const read = await nodeOf(control, field);
        const idle = await read();
        const { gate, sent } = await holdWrites(page, /\/issues\/[^/]+(?:\/components)?$/u);
        await control.press("Enter");
        const option =
          field === "Labels"
            ? page.getByRole("option", { exact: true, name: "bug" })
            : page.getByRole("option", { name: /Web/u });
        await option.click();
        await page.keyboard.press("Escape");
        await expect.poll(() => sent.length, { message: "STEP one write goes out" }).toBe(1);
        await afterPress(page);
        const busy = await read();
        await page.keyboard.press("Enter");
        await afterPress(page);
        const opened = await page.getByRole("option").count();
        gate.resolve();
        await page.waitForTimeout(1_500);
        const after = await read();
        const end = await at(page);
        console.log(
          `SAID held ${field}: idle "${idle.text}" [${idle.label}] | busy "${busy.text}" [${busy.label}] held ${busy.held} focused ${busy.focused} options ${opened} | sent ${sent.length} ${sent[0]} | after "${after.text}" [${after.label}] focus ${end}`
        );
        expect.soft(busy.text, "its words say that it saves").toMatch(/^Saving\b.*…/u);
        expect.soft(busy.label ?? busy.text, "its name says so").toMatch(/^Saving\b/u);
        expect.soft(busy.focused, "the focus stays on it").toBe(true);
        expect.soft([sent.length, opened], "a second press does nothing").toEqual([1, 0]);
        expect
          .soft([after.text, after.label], "its idle words come back")
          .toEqual([idle.text, idle.label]);
        expect(end).not.toBe("BODY");
      },
      SIZE
    );
  });
