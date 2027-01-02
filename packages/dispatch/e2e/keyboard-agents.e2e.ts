/** @stack real the upload's target is the server's record; upload and send against the server; the
 *  delivered mention is the assertion */
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import {
  agentRow,
  boxSession,
  issueListOf,
  issueOption,
  issueSearchIn,
  openAgents,
  plannerMention,
  plannerSession,
  pollAgentListEvery,
  reviewerMention,
  reviewerSession,
  seedAgents,
  setLiveSessions,
  setSessionRecord,
  shownAgentRows,
} from "./agents";
import { createComment } from "./api";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { onBody } from "./keyboard-issue";
import { frontLiveView } from "./live-views";
import { refPicker } from "./ref-picker";
import { safariPress } from "./safari-press";
import { holdPosts, navigateInApp, pasteFile, refusePosts, WRITE_REFUSED_TEXT } from "./sends";
import { sessionIds } from "./session-ids";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const ROW_POLL_MS = 500;

const LIVE_VIEW_SEND = "Status of the release notes, please";

interface LateLiveViewSend {
  readonly admit: () => void;
  readonly held: () => number;
  readonly release: () => void;
}

async function lateLiveViewSend(page: Page): Promise<LateLiveViewSend> {
  let refusing = true;
  let refused = 0;
  let held = 0;
  const { promise: released, resolve: release } = Promise.withResolvers<void>();
  await page.route(`**/api/v2/agents/${plannerSession.session_id}/comments`, async (route) => {
    const request = route.request();
    if (request.method() !== "POST") return route.fallback();
    if (request.postDataJSON()?.body !== LIVE_VIEW_SEND) {
      held += 1;
      await released;
      return route.fallback();
    }
    if (!refusing) return route.fallback();
    refused += 1;
    return route.fulfill({
      headers: { "Retry-After": "1" },
      json: { code: "DATABASE_BUSY", error: "the database is too busy to take this request" },
      status: 503,
    });
  });
  await page.clock.install();
  await page.goto(`/agents/${plannerSession.session_id}/live`);
  const view = frontLiveView(page);
  const field = view.getByTestId("agent-composer").locator("textarea");
  await field.fill(LIVE_VIEW_SEND);
  await field.press("Enter");
  await expect
    .poll(() => refused, "the live view's send never reached the route")
    .toBeGreaterThan(0);
  await page.clock.fastForward(SEND_DEADLINE_MS + 1);
  await expect(
    view.getByTestId("agent-send-held").getByRole("button", { exact: true, name: "Stop trying" }),
    "the live view's send is not late past its deadline"
  ).toBeVisible();
  await field.blur();
  await navigateInApp(page, "/agents");
  await expect(page.getByRole("heading", { level: 1, name: "Agents" })).toBeVisible();
  return {
    admit: () => {
      refusing = false;
    },
    held: () => held,
    release,
  };
}

test.describe("agents page", () => {
  test("j/k rove the agent rows, Enter opens the composer, i the issue picker, x selects and Shift+P pins", async ({
    browser,
  }, testInfo) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const rows = shownAgentRows(page);
      await expect(rows).toHaveCount(2);
      const planner = rows.nth(0);
      const reviewer = rows.nth(1);
      const plannerToggle = planner.getByRole("button", { exact: true, name: "Planner" });

      await page.keyboard.press("j");
      await expect(planner).toBeFocused();
      await page.keyboard.press("j");
      await expect(reviewer).toBeFocused();
      await page.keyboard.press("k");
      await expect(planner).toBeFocused();
      await expect(plannerToggle).toHaveAttribute("aria-expanded", "false");

      await page.keyboard.press("Enter");
      const composer = planner.getByRole("textbox", { name: "Comment" });
      await expect(plannerToggle).toHaveAttribute("aria-expanded", "true");
      await expect(composer).toBeFocused();
      await page.keyboard.type("j");
      await expect(composer).toHaveValue("j");
      await expect(reviewer).not.toBeFocused();
      const agentsShot = testInfo.outputPath(`agents-keyboard-${testInfo.project.name}.png`);
      await page.screenshot({ fullPage: true, path: agentsShot });
      await testInfo.attach(`agents keyboard (${testInfo.project.name})`, {
        contentType: "image/png",
        path: agentsShot,
      });

      await composer.fill("");
      await page.keyboard.press("Escape");
      await expect(planner).toBeFocused();

      await page.keyboard.press("x");
      await expect(
        planner.getByRole("checkbox", { name: "Select Planner for broadcast" })
      ).toBeChecked();

      await page.keyboard.press("j");
      await expect(reviewer).toBeFocused();
      const reviewerPicker = reviewer.getByRole("button", { name: "Choose issue" });
      await page.keyboard.press("i");
      await expect(reviewer.getByRole("button", { exact: true, name: "Reviewer" })).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      await expect(reviewerPicker).toHaveAttribute("aria-expanded", "true");
      await expect(issueSearchIn(reviewer)).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(reviewerPicker).toHaveAttribute("aria-expanded", "false");
      await expect(reviewer).toBeFocused();

      await page.keyboard.press("k");
      await expect(planner).toBeFocused();
      await page.keyboard.press("Shift+P");
      await expect(planner.getByRole("button", { name: "Unpin Planner" })).toBeVisible();
      await page.reload();
      await expect(
        shownAgentRows(page).nth(0).getByRole("button", { name: "Unpin Planner" })
      ).toBeVisible();

      await page.locator("body").focus();
      await page.keyboard.press("?");
      const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
      const agentsSection = help.getByRole("region", { name: "Agents" });
      await expect(agentsSection).toBeVisible();
      await expect(
        agentsSection.getByRole("listitem").filter({ hasText: "Pin or unpin the focused agent" })
      ).toBeVisible();
      await expect(
        agentsSection.getByRole("listitem").filter({ hasText: "Back to the agent row" })
      ).toBeVisible();
    } finally {
      await context.close();
    }
  });

  test("i lands in the issue picker, and Escape there closes it and returns to the row", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      await page.keyboard.press("j");
      await page.keyboard.press("i");
      const toggle = row.getByRole("button", { name: "Choose issue" });
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      const picker = issueSearchIn(row);
      await expect(picker).toBeFocused();

      await page.keyboard.press("Escape");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(picker).toHaveCount(0);
      await expect(row).toBeFocused();
    } finally {
      await context.close();
    }
  });

  test("choosing an issue closes the picker and leaves focus in the composer", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      await page.keyboard.press("j");
      await page.keyboard.press("i");
      const toggle = row.getByRole("button", { name: "Choose issue" });
      await expect(issueSearchIn(row)).toBeFocused();

      await page.keyboard.press("ArrowDown");
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      await page.keyboard.press("Enter");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(toggle).toContainText("CORE-1");
      await expect(row.getByRole("textbox", { name: "Comment" })).toBeFocused();
    } finally {
      await context.close();
    }
  });

  test("a slow issue list never pulls the reader off the row they moved to", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      let release: (() => void) | undefined;
      const held = new Promise<void>((resolve) => {
        release = resolve;
      });
      await page.route("**/api/v2/issues?*", async (route) => {
        await held;
        return route.fallback();
      });
      await openAgents(page);
      const rows = shownAgentRows(page);

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await page.keyboard.press("j");
      await expect(rows.nth(1)).toBeFocused();

      release?.();
      await expect(issueOption(rows.nth(0), "CORE-1")).toBeVisible();
      await expect(rows.nth(1)).toBeFocused();

      await page.keyboard.press("k");
      await expect(rows.nth(0)).toBeFocused();
      await expect(rows.nth(0).getByRole("button", { name: "Choose issue" })).toContainText(
        "No issue"
      );
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): an Issue list read held open across a session's end, which the page sees only at
  test("an issue list that answers after a live update took away the control the reader moved to leaves the focus on the body", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    await pollAgentListEvery(context, ROW_POLL_MS);
    try {
      const page = await context.newPage();
      const { promise: held, resolve: release } = Promise.withResolvers<void>();
      await page.route("**/api/v2/issues?*", async (route) => {
        await held;
        return route.fallback();
      });
      await openAgents(page);
      const planner = agentRow(page, plannerSession.session_id);
      const reviewer = agentRow(page, reviewerSession.session_id);

      await page.keyboard.press("j");
      await expect(planner).toBeFocused();
      await page.keyboard.press("i");
      await expect(planner.getByRole("button", { name: "Choose issue" })).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      await expect(planner).toBeFocused();

      const reviewerBox = reviewer.getByRole("checkbox", { name: "Select Reviewer for broadcast" });
      await reviewerBox.focus();
      await expect(reviewerBox).toBeFocused();
      await setSessionRecord(reviewerSession.session_id, "absent");
      await expect(reviewer).toHaveCount(0);
      await expect
        .poll(() => onBody(page), "the Reviewer's row went and the focus did not fall to the body")
        .toBe(true);
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      release();
      await expect(issueOption(planner, "CORE-1")).toBeVisible();
      await expectStillOnBody(page, offsets, before, "the Issue list answered");
      await expect(issueSearchIn(planner)).toHaveCount(1);
      await expect(issueSearchIn(planner)).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): the live view's load and its send's refused attempts before the Agents page's, and
  test("an issue list that answers after another send's turn took away the control the reader moved to leaves the focus on the body", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const sends = await lateLiveViewSend(page);
      const { promise: held, resolve: release } = Promise.withResolvers<void>();
      await page.route("**/api/v2/issues?*", async (route) => {
        await held;
        return route.fallback();
      });
      const planner = agentRow(page, plannerSession.session_id);
      await expect(planner).toBeVisible();

      await page.keyboard.press("j");
      await expect(planner).toBeFocused();
      await page.keyboard.press("i");
      await expect(planner.getByRole("button", { name: "Choose issue" })).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      await expect(planner).toBeFocused();
      const other = planner.getByTestId("agent-send-held");
      const stop = other.getByRole("button", { exact: true, name: "Stop trying" });
      await expect(stop, "the row draws no Stop trying for the live view's send").toBeVisible();

      await stop.focus();
      await expect(stop).toBeFocused();
      sends.admit();
      await expect(other, "the live view's send did not land and leave the row").toHaveCount(0);
      await expect
        .poll(() => onBody(page), "the send's turn went and the focus did not fall to the body")
        .toBe(true);
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      release();
      await expect(issueOption(planner, "CORE-1")).toBeVisible();
      await expectStillOnBody(page, offsets, before, "the Issue list answered");
      await expect(issueSearchIn(planner)).toHaveCount(1);
      await expect(issueSearchIn(planner)).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  test("a draft survives the issue pick, by keyboard and by pointer", async ({ browser }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const field = row.getByRole("textbox", { name: "Comment" });
      const toggle = row.getByRole("button", { name: "Choose issue" });

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await page.keyboard.type("please look at the migration");

      await toggle.click();
      await expect(issueSearchIn(row)).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Enter");
      await expect(toggle).toContainText("CORE-1");
      await expect(field).toHaveValue(`${plannerMention} please look at the migration`);
      await expect(field).toBeFocused();

      await toggle.click();
      await issueOption(row, "").click();
      await expect(toggle).toContainText("No issue");
      await expect(field).toHaveValue("please look at the migration");
    } finally {
      await context.close();
    }
  });

  test("an upload's reference names the issue it went to, not one picked while it was out", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const upload = await holdPosts(page, "**/api/v1/issues/*/artifacts");
      const row = agentRow(page, plannerSession.session_id);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const field = row.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await toggle.click();
      await issueOption(row, "CORE-1").click();
      await expect(field).toHaveValue(`${plannerMention} `);
      await pasteFile(field, "notes.md", "# Notes\n");
      await expect(row.getByRole("button", { name: "Uploading file…" })).toBeDisabled();
      await toggle.click();
      await issueOption(row, "CORE-2").click();
      await expect(toggle).toContainText("CORE-2");
      upload.release();

      await expect(field).toHaveValue(`${plannerMention} dispatch://CORE-1/artifact/notes-md`);
      expect(upload.posts()).toBe(1);
    } finally {
      await context.close();
    }
  });

  test("an upload's Retry waits while a send is out, and its reference joins the draft handed back", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      let uploads = 0;
      await page.route("**/api/v1/issues/*/artifacts", (route) => {
        if (route.request().method() !== "POST") return route.fallback();
        uploads += 1;
        if (uploads > 1) return route.fallback();
        return route.fulfill({
          body: JSON.stringify({ code: "ARTIFACT_INPUT", error: "Dispatch refused the upload" }),
          contentType: "application/json",
          status: 400,
        });
      });
      const refuse = await refusePosts(page, "**/api/v1/issues/*/comments");
      const row = agentRow(page, plannerSession.session_id);
      const field = row.getByRole("textbox", { name: "Comment" });
      const uploadRetry = row
        .getByRole("alert")
        .filter({ hasText: "Dispatch refused the upload" })
        .getByRole("button", { name: "Retry" });

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await row.getByRole("button", { name: "Choose issue" }).click();
      await issueOption(row, "CORE-1").click();
      await expect(field).toHaveValue(`${plannerMention} `);
      await field.press("End");
      await page.keyboard.type("see attached");
      await pasteFile(field, "notes.md", "# Notes\n");
      await expect(uploadRetry).toBeVisible();

      await field.press("Control+Enter");
      await expect(field).toBeDisabled();
      await expect(uploadRetry).toBeDisabled();
      refuse();

      await expect(row.getByText(WRITE_REFUSED_TEXT)).toBeVisible();
      await expect(field).toHaveValue(`${plannerMention} see attached`);
      await uploadRetry.click();
      await expect(field).toHaveValue(
        `${plannerMention} see attached dispatch://CORE-1/artifact/notes-md`
      );
      expect(uploads).toBe(2);
    } finally {
      await context.close();
    }
  });

  test("a slow issue list never takes focus out of the message being typed", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      let release: (() => void) | undefined;
      const held = new Promise<void>((resolve) => {
        release = resolve;
      });
      await page.route("**/api/v2/issues?*", async (route) => {
        await held;
        return route.fallback();
      });
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const field = row.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await page.keyboard.type("still typing");

      release?.();
      await expect(issueOption(row, "CORE-1")).toBeVisible();
      await expect(field).toBeFocused();
      await expect(field).toHaveValue("still typing");
      await expect(row.getByRole("button", { name: "Choose issue" })).toContainText("No issue");
    } finally {
      await context.close();
    }
  });

  test("Escape closes the issue picker from the row when the list fails or is still out", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      let release: (() => void) | undefined;
      const held = new Promise<void>((resolve) => {
        release = resolve;
      });
      await page.route("**/api/v2/issues?*", async (route) => {
        await held;
        return route.fulfill({
          body: JSON.stringify({ code: "INTERNAL", error: "issue store unavailable" }),
          contentType: "application/json",
          status: 500,
        });
      });
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const toggle = row.getByRole("button", { name: "Choose issue" });

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      await expect(row).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(row).toBeFocused();

      release?.();
      await page.keyboard.press("i");
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      await expect(issueListOf(row).getByText(/Could not load issues/i)).toBeVisible();
      await expect(row).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(row).toBeFocused();

      await page.keyboard.press("Escape");
      await expect(row).toBeFocused();
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
    } finally {
      await context.close();
    }
  });

  test("Enter on the selection already showing still hands the reader to the composer", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const picker = issueSearchIn(row);
      const field = row.getByRole("textbox", { name: "Comment" });
      const broadcast = row.getByRole("checkbox", { name: "Select Planner for broadcast" });

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(field).toBeFocused();
      await page.keyboard.type("jx");
      await expect(field).toHaveValue("jx");
      await expect(broadcast).not.toBeChecked();

      await field.fill("");
      await page.keyboard.press("Escape");
      await expect(row).toBeFocused();
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Enter");
      await expect(toggle).toContainText("CORE-1");
      await expect(field).toBeFocused();
      await expect(field).toHaveValue(`${plannerMention} `);

      await field.fill("");
      await page.keyboard.press("Escape");
      await expect(row).toBeFocused();
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(toggle).toContainText("CORE-1");
      await expect(field).toBeFocused();
      await page.keyboard.type("jx");
      await expect(field).toHaveValue("jx");
      await expect(broadcast).not.toBeChecked();
    } finally {
      await context.close();
    }
  });

  test("an arrow and Escape pick nothing, and a press on an issue then picks it at once", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const picker = issueSearchIn(row);
      const field = row.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Escape");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(toggle).toContainText("No issue");
      await expect(row).toBeFocused();

      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await issueOption(row, "CORE-2").click();
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(toggle).toContainText("CORE-2");
      await expect(field).toBeFocused();
      await expect(field).toHaveValue(`${plannerMention} `);
    } finally {
      await context.close();
    }
  });

  test("a word that matches no issue leaves nothing to pick, and Enter picks nothing", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const list = issueListOf(row);
      const picker = issueSearchIn(row);
      const field = row.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.type("zzz");
      await expect(list.getByRole("option")).toHaveCount(0);
      await expect(list.getByText("No issue matches that.")).toBeVisible();
      await page.keyboard.press("Enter");
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      await expect(picker).toBeFocused();
      await expect(toggle).toContainText("No issue");
      await expect(field).toHaveValue("");
    } finally {
      await context.close();
    }
  });

  test("the list opens on the issue picked, and ArrowUp from it moves to the one above", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const picker = issueSearchIn(row);
      const field = row.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Enter");
      await expect(toggle).toContainText("CORE-2");
      await expect(field).toHaveValue(`${plannerMention} `);
      await field.fill("");
      await page.keyboard.press("Escape");
      await expect(row).toBeFocused();

      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.press("ArrowUp");
      await page.keyboard.press("Enter");
      await expect(toggle).toContainText("CORE-1");
      await expect(field).toBeFocused();
    } finally {
      await context.close();
    }
  });

  test("a typed word narrows the issues, and the arrows move among those left", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const picker = issueSearchIn(row);
      const field = row.getByRole("textbox", { name: "Comment" });

      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.type("core");
      await expect(issueOption(row, "")).toHaveCount(0);
      await expect(issueListOf(row).getByRole("option")).toHaveCount(2);
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Enter");
      await expect(toggle).toContainText("CORE-2");
      await expect(field).toBeFocused();
      await expect(field).toHaveValue(`${plannerMention} `);
    } finally {
      await context.close();
    }
  });

  test("a comment sent after a round trip through the picker still mentions the agent", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const field = row.getByRole("textbox", { name: "Comment" });
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const pick = async (value: string) => {
        await toggle.click();
        await issueOption(row, value).click();
      };

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await page.keyboard.type("hello");

      await pick("CORE-1");
      await pick("");
      await pick("CORE-1");
      await field.click();
      await page.keyboard.press("Home");
      await page.keyboard.type("now ");
      await expect(field).toHaveValue(`now ${plannerMention} hello`);

      const posted = page.waitForRequest(
        (request) => request.method() === "POST" && request.url().includes("/comments")
      );
      await page.keyboard.press("Control+Enter");
      const body = (await posted).postDataJSON();
      expect(body.mentions).toBeUndefined();
      expect(body.delivery).toBeTruthy();
      expect(body.body.split(plannerMention)).toHaveLength(2);
    } finally {
      await context.close();
    }
  });

  test("the channel's own mention leaves with it, and the reader's own survives", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const field = row.getByRole("textbox", { name: "Comment" });
      const toggle = row.getByRole("button", { name: "Choose issue" });
      const pick = async (value: string) => {
        await toggle.click();
        await issueOption(row, value).click();
      };

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await page.keyboard.type("who owns this");
      await pick("CORE-1");
      await expect(field).toHaveValue(`${plannerMention} who owns this`);

      await field.click();
      await page.keyboard.press("End");
      await page.keyboard.type(" @Rev");
      await refPicker(page)
        .getByRole("option", { name: /^Reviewer\b/ })
        .first()
        .click();
      await expect(field).toHaveValue(`${plannerMention} who owns this ${reviewerMention}`);

      await pick("");
      await expect(field).toHaveValue(`who owns this ${reviewerMention}`);
      const sentMessage = page.waitForRequest(
        (request) =>
          request.method() === "POST" &&
          /^\/api\/v2\/agents\/[^/]+\/comments$/.test(new URL(request.url()).pathname)
      );
      await field.click();
      await page.keyboard.press("Control+Enter");
      expect((await sentMessage).postDataJSON().body).toBe(`who owns this ${reviewerMention}`);
    } finally {
      await context.close();
    }
  });

  test("Discard clears the draft, and no pick brings it back", async ({ browser }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      const field = row.getByRole("textbox", { name: "Comment" });
      const toggle = row.getByRole("button", { name: "Choose issue" });

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(field).toBeFocused();
      await page.keyboard.type("discard me");
      await page.keyboard.press("Escape");
      await row.getByRole("button", { name: "Discard" }).click();
      await expect(field).toHaveValue("");

      await toggle.click();
      await issueOption(row, "CORE-1").click();
      await expect(toggle).toContainText("CORE-1");
      await expect(field).toHaveValue(`${plannerMention} `);
    } finally {
      await context.close();
    }
  });

  test("a sent message leaves focus in the composer, not on the row", async ({ browser }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      await page.keyboard.press("j");
      await expect(row).toBeFocused();
      await page.keyboard.press("Enter");
      const composer = row.getByRole("textbox", { name: "Comment" });
      await expect(composer).toBeFocused();

      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");
      await expect(composer).toHaveValue("");
      await expect(composer).toBeFocused();
      await page.keyboard.type("j");
      await expect(composer).toHaveValue("j");
      await expect(row).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  test("a send in flight does not steal back focus the reader has moved", async ({ browser }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const rows = shownAgentRows(page);
      const planner = rows.nth(0);
      const reviewer = rows.nth(1);

      const send = await holdPosts(page, "**/api/v2/agents/*/comments");

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      const composer = planner.getByRole("textbox", { name: "Comment" });
      await expect(composer).toBeFocused();
      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");

      const reviewerBox = reviewer.getByRole("checkbox", { name: "Select Reviewer for broadcast" });
      await reviewerBox.focus();
      await expect(reviewerBox).toBeFocused();
      send.release();
      await expect(composer).toHaveValue("");
      await expect(reviewerBox).toBeFocused();
      await expect(composer).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): a send held open across a session's end, which the page sees only at its next
  test("a send that lands after a live update took away the control the reader moved to leaves the focus on the body @webkit @phone", async ({
    browser,
  }) => {
    await seedAgents();
    const observerSession = boxSession(sessionIds.observer, "Observer");
    const workers = Array.from({ length: 12 }, (_, index) =>
      boxSession(`01a0e812-0c12-7000-8000-${String(index).padStart(12, "0")}`, `Worker ${index}`)
    );
    await setLiveSessions([plannerSession, reviewerSession, observerSession, ...workers]);
    const context = await asUser(browser, "alice");
    await pollAgentListEvery(context, ROW_POLL_MS);
    try {
      const page = await context.newPage();
      await openAgents(page);
      const planner = agentRow(page, plannerSession.session_id);
      const reviewer = agentRow(page, reviewerSession.session_id);
      const observer = agentRow(page, observerSession.session_id);

      const send = await holdPosts(page, "**/api/v2/agents/*/comments");

      await page.keyboard.press("j");
      await expect(planner).toBeFocused();
      await page.keyboard.press("Enter");
      const composer = planner.getByRole("textbox", { name: "Comment" });
      await expect(composer).toBeFocused();
      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");
      await expect.poll(send.posts, "the send never went out").toBe(1);

      const reviewerBox = reviewer.getByRole("checkbox", { name: "Select Reviewer for broadcast" });
      await reviewerBox.focus();
      await expect(reviewerBox).toBeFocused();
      await setSessionRecord(reviewerSession.session_id, "absent");
      await expect(reviewer).toHaveCount(0);
      await expect
        .poll(() => onBody(page), "the Reviewer's row went and the focus did not fall to the body")
        .toBe(true);
      const observerToggle = observer.getByRole("button", { exact: true, name: "Observer" });
      await observerToggle.hover();
      expect(await onBody(page)).toBe(true);
      const observerTop = () =>
        observer.evaluate((row) => row.getBoundingClientRect().top + window.scrollY);
      const beforeGrowth = await observerTop();
      expect(beforeGrowth).toBeGreaterThan(
        await planner.evaluate((row) => row.getBoundingClientRect().bottom + window.scrollY)
      );
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      send.release();
      await expect(composer).toHaveValue("");
      await expect(planner.getByText("Status please", { exact: true })).toBeVisible();
      await expect
        .poll(observerTop, "the conversation grew above Observer")
        .toBeGreaterThan(beforeGrowth);
      await expectStillOnBody(page, offsets, before, "the send landed");
      await expect(composer).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): a send held open across a session's end, which the page sees only at its next
  test("a send that lands after a live update took away the control the reader moved to before the page drew the send out leaves the focus on the body @webkit @phone", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    await pollAgentListEvery(context, ROW_POLL_MS);
    try {
      const page = await context.newPage();
      await openAgents(page);
      const planner = agentRow(page, plannerSession.session_id);
      const reviewer = agentRow(page, reviewerSession.session_id);

      const send = await holdPosts(page, "**/api/v2/agents/*/comments");

      await page.keyboard.press("j");
      await expect(planner).toBeFocused();
      await page.keyboard.press("Enter");
      const composer = planner.getByRole("textbox", { name: "Comment" });
      await expect(composer).toBeFocused();
      await page.keyboard.type("Status please");

      const reviewerMark = "Select Reviewer for broadcast";
      await composer.evaluate((field, mark) => {
        field.dispatchEvent(
          new KeyboardEvent("keydown", {
            bubbles: true,
            cancelable: true,
            code: "Enter",
            ctrlKey: true,
            key: "Enter",
          })
        );
        document.querySelector<HTMLElement>(`[aria-label="${mark}"]`)?.focus();
      }, reviewerMark);
      await expect.poll(send.posts, "the send never went out").toBe(1);
      const reviewerBox = reviewer.getByRole("checkbox", { name: reviewerMark });
      await expect(
        reviewerBox,
        "the reader's move to the Reviewer's mark did not land"
      ).toBeFocused();
      await expect(planner.getByRole("button", { name: "Choose issue" })).toBeDisabled();

      await setSessionRecord(reviewerSession.session_id, "absent");
      await expect(reviewer).toHaveCount(0);
      await expect
        .poll(() => onBody(page), "the Reviewer's row went and the focus did not fall to the body")
        .toBe(true);
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      send.release();
      await expect(composer).toHaveValue("");
      await expectStillOnBody(page, offsets, before, "the send landed");
      await expect(composer).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): the seed and the page's first load, then a send held open while the focus Safari's
  test("a pointer press of Send, as Safari makes it, gives the focus back to the field when the send lands @webkit", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const planner = agentRow(page, plannerSession.session_id);

      const send = await holdPosts(page, "**/api/v2/agents/*/comments");

      await page.keyboard.press("j");
      await expect(planner).toBeFocused();
      await page.keyboard.press("Enter");
      const composer = planner.getByRole("textbox", { name: "Comment" });
      await expect(composer).toBeFocused();
      await page.keyboard.type("Status please");
      await safariPress(planner.getByRole("button", { exact: true, name: "Send" }));
      await expect.poll(send.posts, "the send never went out").toBe(1);
      await expect(
        planner,
        "Safari's press of Send left the focus off the Planner's row"
      ).toBeFocused();

      send.release();
      await expect(composer).toHaveValue("");
      await expect(
        composer,
        "a pointer press of Send, as Safari makes it, left the focus off the field once the send landed"
      ).toBeFocused();
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): the seed and the page's first load, then a send held open across a refused press
  test("a pointer press of Send, as Safari makes it, while a send is out keeps the field's hand-back when the send lands @webkit", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const planner = agentRow(page, plannerSession.session_id);

      const send = await holdPosts(page, "**/api/v2/agents/*/comments");

      await page.keyboard.press("j");
      await expect(planner).toBeFocused();
      await page.keyboard.press("Enter");
      const composer = planner.getByRole("textbox", { name: "Comment" });
      await expect(composer).toBeFocused();
      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");
      await expect.poll(send.posts, "the send never went out").toBe(1);
      await expect(planner.getByRole("button", { name: "Choose issue" })).toBeDisabled();
      await expect(composer, "Ctrl+Enter took the focus off the field").toBeFocused();

      const held = planner.getByRole("button", { exact: true, name: "Sending…" });
      await expect(held).toBeDisabled();
      await safariPress(held, { force: true });
      await expect(
        planner,
        "Safari's press of the held Send left the focus off the Planner's row"
      ).toBeFocused();

      send.release();
      await expect(composer).toHaveValue("");
      await expect(
        composer,
        "a pointer press of Send, as Safari makes it, while the send was out left the focus off the field once the send landed"
      ).toBeFocused();
      await send.settled();
      expect(send.posts(), "the held fieldset let the press of Send send the message again").toBe(
        1
      );
    } finally {
      await context.close();
    }
  });

  // SLOW(>=2s): the live view's load and its send's refused attempts before the Agents page's, and
  test("a send that lands after another send's turn took away the control the reader moved to leaves the focus on the body", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const sends = await lateLiveViewSend(page);
      const planner = agentRow(page, plannerSession.session_id);
      await expect(planner).toBeVisible();

      await page.keyboard.press("j");
      await expect(planner).toBeFocused();
      await page.keyboard.press("Enter");
      const composer = planner.getByRole("textbox", { name: "Comment" });
      await expect(composer).toBeFocused();
      const other = planner.getByTestId("agent-send-held");
      const stop = other.getByRole("button", { exact: true, name: "Stop trying" });
      await expect(stop, "the row draws no Stop trying for the live view's send").toBeVisible();

      await page.keyboard.type("Ship it");
      await page.keyboard.press("Control+Enter");
      await expect(composer.locator("xpath=ancestor::fieldset[1]")).toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await expect(composer).toBeFocused();

      await stop.focus();
      await expect(stop).toBeFocused();
      sends.admit();
      await expect(other, "the live view's send did not land and leave the row").toHaveCount(0);
      await expect
        .poll(() => onBody(page), "the send's turn went and the focus did not fall to the body")
        .toBe(true);
      await expect.poll(sends.held, "the row's send did not go out behind the live view's").toBe(1);
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      sends.release();
      await expect(composer).toHaveValue("");
      await expectStillOnBody(page, offsets, before, "the row's send landed");
      await expect(composer).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  test("i is listed as unavailable while the row is answering a message", async ({ browser }) => {
    const issueKey = await seedAgents();
    const root = await createComment(issueKey, {
      body: "Can this ship?",
      delivery: "btw",
      mentions: [{ target: `session:${plannerSession.session_id}` }],
    });
    expect(root.id).toBeTruthy();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const row = shownAgentRows(page).nth(0);
      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      await expect(row.getByRole("textbox", { name: "Comment" })).toBeFocused();
      await expect(row.getByRole("button", { name: "Choose issue" })).toBeVisible();

      await row.getByRole("button", { name: "Reply" }).first().click();
      await expect(row.getByRole("button", { name: "Choose issue" })).toHaveCount(0);
      await row.focus();

      await page.keyboard.press("?");
      const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
      await expect(
        help.getByRole("listitem").filter({ hasText: "Pick an issue for the message" })
      ).toHaveAttribute("data-enabled", "false");
    } finally {
      await context.close();
    }
  });
});
