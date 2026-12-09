/** @stack real the upload's target is the server's record; upload and send against the server; the
 *  delivered mention is the assertion */
import { SEND_DEADLINE_MS } from "../web/src/features/writes/keyed-write";
import {
  agentRow,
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
  setSessionRecord,
  shownAgentRows,
} from "./agents";
import { createMessage } from "./api";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { onBody } from "./keyboard-issue";
import { frontLiveView } from "./live-views";
import { refPicker } from "./ref-picker";
import { safariPress } from "./safari-press";
import { holdPosts, navigateInApp, pasteFile, refusePosts, WRITE_REFUSED_TEXT } from "./sends";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/** How often the page of a row that ends a session under the reader reads the agent list
 *  (`pollAgentListEvery`): the page sees the session's end at its next read, rather than at the
 *  shell's 15 s one. */
const ROW_POLL_MS = 500;

/** What the Planner's live view sends in the rows that need a send of the session's in the
 *  Planner's row that the row's own composer did not make. */
const LIVE_VIEW_SEND = "Status of the release notes, please";

/** The Planner's live-view send that `lateLiveViewSend` holds out, and the sends behind it. */
interface LateLiveViewSend {
  /** Lets the live view's send through to Dispatch, which takes its next attempt, a second on. */
  readonly admit: () => void;
  /** How many of the session's other sends have reached the route, where each is held. */
  readonly held: () => number;
  /** Lets every held send through to Dispatch. */
  readonly release: () => void;
}

/**
 * Sends `LIVE_VIEW_SEND` from the Planner's live view, leaves it late, and goes back to the Agents
 * page within the app, so the send stays the page's: the Planner's row, once open, draws it as a
 * turn of its own with its own Stop trying, as it draws every message to the session that its own
 * composer did not send. Dispatch answers that send as one its database is too busy to take,
 * `503 DATABASE_BUSY` with `Retry-After: 1`, until `admit`, so the page tries it again each second
 * under its key, and it is still being tried as the page's clock jumps past `SEND_DEADLINE_MS`.
 * Every other send to the session waits behind it, and is held at the route until `release`. The
 * page's clock is installed here, before the page's first load.
 */
async function lateLiveViewSend(page: Page): Promise<LateLiveViewSend> {
  let refusing = true;
  let refused = 0;
  let held = 0;
  const { promise: released, resolve: release } = Promise.withResolvers<void>();
  await page.route(`**/api/v1/agents/${plannerSession.session_id}/messages`, async (route) => {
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
  // The focus leaves the live view's field, so the keys a row presses next reach the Agents page
  // and not a field of the live view, which the page may keep mounted behind it.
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
  // @pr: The Agents page's keyboard surface: j/k over the rows, Enter into the composer, i into the issue picker, x to select and Shift+P to pin.
  test("j/k rove the agent rows, Enter opens the composer, i the issue picker, x selects and Shift+P pins @pr", async ({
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

      // Enter expands the collapsed row and hands focus to its composer; letters then type.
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

      // Escape out of an untouched composer is one level out: back to the row it belongs to.
      await composer.fill("");
      await page.keyboard.press("Escape");
      await expect(planner).toBeFocused();

      await page.keyboard.press("x");
      await expect(
        planner.getByRole("checkbox", { name: "Select Planner for broadcast" })
      ).toBeChecked();

      // i expands a collapsed row too, and opens its issue picker.
      await page.keyboard.press("j");
      await expect(reviewer).toBeFocused();
      const reviewerPicker = reviewer.getByRole("button", { name: "Choose issue" });
      await page.keyboard.press("i");
      await expect(reviewer.getByRole("button", { exact: true, name: "Reviewer" })).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      await expect(reviewerPicker).toHaveAttribute("aria-expanded", "true");
      // `i` leaves the reader in the Issue list's text box, where the letters narrow the issues
      // and are not the page's keys - Escape is the way back to the row, closing it behind them.
      await expect(issueSearchIn(reviewer)).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(reviewerPicker).toHaveAttribute("aria-expanded", "false");
      await expect(reviewer).toBeFocused();

      // Shift+P pins the focused agent, and a pin is the viewer's own remembered preference.
      await page.keyboard.press("k");
      await expect(planner).toBeFocused();
      await page.keyboard.press("Shift+P");
      await expect(planner.getByRole("button", { name: "Unpin Planner" })).toBeVisible();
      await page.reload();
      await expect(
        shownAgentRows(page).nth(0).getByRole("button", { name: "Unpin Planner" })
      ).toBeVisible();

      // `?` lists the new scope: a scope missing from `SCOPE_ORDER` is dropped silently.
      await page.locator("body").focus();
      await page.keyboard.press("?");
      const help = page.getByRole("dialog", { name: "Keyboard shortcuts" });
      const agentsSection = help.getByRole("region", { name: "Agents" });
      await expect(agentsSection).toBeVisible();
      await expect(
        agentsSection.getByRole("listitem").filter({ hasText: "Pin or unpin the focused agent" })
      ).toBeVisible();
      // Escape out of a row's composer is real behaviour, so `?` says so: the Inbox, Board and
      // Architecture all list theirs, and a help screen that omits one is a help screen a reader
      // cannot trust.
      await expect(
        agentsSection.getByRole("listitem").filter({ hasText: "Back to the agent row" })
      ).toBeVisible();
    } finally {
      await context.close();
    }
  });

  // `i` has to leave the reader inside what it opened: the Issue list's text box is where the
  // arrows choose an issue and where Escape is the list's own way out. Left on the row, the key
  // would open something no keystroke could then use or close.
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

  // A pick is what `i` opened the picker for, so committing one hands the reader back to the
  // message it belongs to rather than dropping them on the document as the list closes.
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

      // The arrows move the active issue; Enter is the pick.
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

  // The list takes the focus only once its issues land, so the whole latency of that read is a
  // window in which the reader is somewhere else. Focus is the list's to take only if they are
  // still where the open left them.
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
      await page.route("**/api/v1/issues?*", async (route) => {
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
      // The issues have landed, which is when the list decides whether to take the focus. Its
      // text box is drawn at the open, before they land, so it cannot be what this waits on; the
      // `<select>` the list replaced was drawn only once they had, which is what this row waited
      // on.
      await expect(issueOption(rows.nth(0), "CORE-1")).toBeVisible();
      await expect(rows.nth(1)).toBeFocused();

      // And the reader's next key is still a rove, not a write on the row they left.
      await page.keyboard.press("k");
      await expect(rows.nth(0)).toBeFocused();
      await expect(rows.nth(0).getByRole("button", { name: "Choose issue" })).toContainText(
        "No issue"
      );
    } finally {
      await context.close();
    }
  });

  // The list takes the focus as its issues land only while the reader has not moved it since the
  // open, so a focus on the page's body then says only that a control went, not who took it. Here
  // the reader moves to the Reviewer's mark while the list is loading, and the Reviewer's session
  // then ends with no act of theirs: its row goes and the focus falls to the body, where the list
  // answering leaves it, scrolling nothing. A list that took any focus on the body for one the
  // open left there would pull the reader into its text box.
  // SLOW(>=2s): an Issue list read held open across a session's end, which the page sees only at
  // its next read of the agent list (`ROW_POLL_MS`), after the seed and the page's first load.
  test("an issue list that answers after a live update took away the control the reader moved to leaves the focus on the body", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    await pollAgentListEvery(context, ROW_POLL_MS);
    try {
      const page = await context.newPage();
      const { promise: held, resolve: release } = Promise.withResolvers<void>();
      await page.route("**/api/v1/issues?*", async (route) => {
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

      // While the list is loading the reader moves to the other agent's mark, and that agent's
      // session ends under it.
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
      // The issues have landed, which is when the list decides whether to take the focus.
      await expect(issueOption(planner, "CORE-1")).toBeVisible();
      await expectStillOnBody(page, offsets, before, "the Issue list answered");
      await expect(issueSearchIn(planner)).toHaveCount(1);
      await expect(issueSearchIn(planner)).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  // The Issue list's open watches the places it leaves the focus in - the row itself, the toggle
  // and the list - and not every control the row draws, which holds the session's other sends with
  // controls of their own. Here a send of the session's from its live view is out past its
  // deadline, so the Planner's row draws it with its own Stop trying, and the reader moves to that
  // Stop trying while the list is loading. The send then lands by itself and its turn leaves, which
  // drops the focus to the body, where the list answering leaves it, scrolling nothing. An open
  // that took every control of the row for its own place would pull the reader into its text box.
  // SLOW(>=2s): the live view's load and its send's refused attempts before the Agents page's, and
  // the attempt after `admit`, which the page makes a second after the last refusal
  // (`Retry-After: 1`) on its own clock, running at the wall clock's pace around the jump.
  test("an issue list that answers after another send's turn took away the control the reader moved to leaves the focus on the body", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      const sends = await lateLiveViewSend(page);
      const { promise: held, resolve: release } = Promise.withResolvers<void>();
      await page.route("**/api/v1/issues?*", async (route) => {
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

      // While the list is loading the reader moves to that Stop trying, and the live view's send
      // then lands by itself.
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
      // The issues have landed, which is when the list decides whether to take the focus.
      await expect(issueOption(planner, "CORE-1")).toBeVisible();
      await expectStillOnBody(page, offsets, before, "the Issue list answered");
      await expect(issueSearchIn(planner)).toHaveCount(1);
      await expect(issueSearchIn(planner)).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  // A typed message is the reader's work: choosing which issue it belongs to must not throw it
  // away, by either hand. The pick seeds the agent mention an issue-owned comment needs into the
  // draft the reader already has.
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

      // The picker is reached with the pointer while a draft is open - Escape out of a written
      // composer is its own discard prompt, which is not this path - and the pick itself is made
      // from the keyboard the open hands over to.
      await toggle.click();
      await expect(issueSearchIn(row)).toBeFocused();
      await page.keyboard.press("ArrowDown");
      await page.keyboard.press("Enter");
      await expect(toggle).toContainText("CORE-1");
      await expect(field).toHaveValue(`${plannerMention} please look at the migration`);
      await expect(field).toBeFocused();

      // And with the pointer all the way: back to no issue, where the mention the channel
      // seeded goes with the channel and the reader's own words stay exactly as typed.
      await toggle.click();
      await issueOption(row, "").click();
      await expect(toggle).toContainText("No issue");
      await expect(field).toHaveValue("please look at the migration");
    } finally {
      await context.close();
    }
  });

  // A file goes to the issue the message was addressed to when the upload started, and its
  // reference names that issue's artifact, even when the reader picks another issue while the
  // file is in the air.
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

  // A message on its way is the server's until it answers, and a refusal hands back exactly the
  // draft that was sent. An upload's Retry pressed in the meantime would append its reference to
  // the field for that refusal to drop, leaving the artifact on the issue with nothing pointing
  // at it, so the Retry waits for the answer, as the rest of the composer does.
  test("an upload's Retry waits while a send is out, and its reference joins the draft handed back", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      let uploads = 0;
      // The first upload is refused, so its Retry is on screen when the message goes. A 5xx would
      // be tried again under the upload's key rather than refused.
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

  // The same slow read, but the reader has gone into the composer rather than to another row:
  // the list's focus belongs to the open, and typing is not where the open left them.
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
      await page.route("**/api/v1/issues?*", async (route) => {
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
      // The issues have landed, which is when the list decides whether to take the focus; its
      // text box is drawn at the open, before they land.
      await expect(issueOption(row, "CORE-1")).toBeVisible();
      await expect(field).toBeFocused();
      await expect(field).toHaveValue("still typing");
      await expect(row.getByRole("button", { name: "Choose issue" })).toContainText("No issue");
    } finally {
      await context.close();
    }
  });

  // What `i` opens, Escape closes - including when the list never arrives. A list whose issues
  // are still out or failed takes no focus, so it stays on the row, which is exactly where the
  // key has to work.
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
      await page.route("**/api/v1/issues?*", async (route) => {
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

      // While the read is still out: the list takes no focus, which stays on the row, and Escape
      // closes what it opened.
      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      await expect(row).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(row).toBeFocused();

      // And once it has failed: the list says so, and Escape still leaves.
      release?.();
      await page.keyboard.press("i");
      await expect(toggle).toHaveAttribute("aria-expanded", "true");
      await expect(issueListOf(row).getByText(/Could not load issues/i)).toBeVisible();
      await expect(row).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(row).toBeFocused();

      // Escape on a row with nothing open is the row's own key, as before: it leaves the row.
      await page.keyboard.press("Escape");
      await expect(row).toBeFocused();
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
    } finally {
      await context.close();
    }
  });

  // Enter commits whether or not it changes the issue, and the list closes either way. A
  // commit that left the reader on the document would hand the message they picked the issue
  // for to the page's shortcuts: `j` roves to a row and `x` then ticks its broadcast box.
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

      // "No issue", the selection the picker opens on, confirmed as it stands.
      await page.keyboard.press("j");
      await page.keyboard.press("i");
      await expect(picker).toBeFocused();
      await page.keyboard.press("Enter");
      await expect(toggle).toHaveAttribute("aria-expanded", "false");
      await expect(field).toBeFocused();
      await page.keyboard.type("jx");
      await expect(field).toHaveValue("jx");
      await expect(broadcast).not.toBeChecked();

      // The control: a pick that does change the issue lands in the composer too. (The field is
      // emptied first, since Escape over a written composer is its own discard prompt.)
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

      // That issue re-confirmed: nothing changes, and the reader is still handed on.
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

  // Escape picks nothing: an arrow moves only the active issue, so the list closes with the
  // message still addressed where it was. A press on an issue is a pick, and it commits at once.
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

  // A word that matches no issue leaves nothing in the list to pick, so Enter there picks
  // nothing: the list stays open on the word, and the message keeps the address it had.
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

  // The list opens on the issue the message is addressed to, as a select does, so the arrows
  // move on from that issue rather than from the top of the list.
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
      // Main asserts the composer's own text after a pick: the pick writes the row's issue and
      // leaves the draft as the reader left it, which is the mention the row typed.
      await expect(field).toHaveValue(`${plannerMention} `);
      // The field is emptied first, since Escape over a written composer is its own discard
      // prompt.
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

  // A word typed into the list narrows it, and the arrows then move among the issues left, the
  // first of them active as the word lands.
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

  // The round trip Rev drove: the mention has to reach the wire, not just the screen, or the
  // agent is never told about the comment that names them.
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
      // The reader typed ahead of the mention, which is where the caret lands after a pick.
      await field.click();
      await page.keyboard.press("Home");
      await page.keyboard.type("now ");
      await expect(field).toHaveValue(`now ${plannerMention} hello`);

      const posted = page.waitForRequest(
        (request) => request.method() === "POST" && request.url().includes("/comments")
      );
      await page.keyboard.press("Control+Enter");
      const body = (await posted).postDataJSON();
      // A mention is a reference in the text now (R4): the write carries no mentions array,
      // and the party the agent is told about is the link the body holds.
      expect(body.mentions).toBeUndefined();
      expect(body.delivery).toBeTruthy();
      expect(body.body.split(plannerMention)).toHaveLength(2);
    } finally {
      await context.close();
    }
  });

  // A direct message already reaches the session it is addressed to, so the mention the issue
  // channel seeded goes with that channel - and a mention the reader accepted themselves does
  // not: it survives the trip and is on the wire when they come back.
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

      // The reader mentions the reviewer themselves, inside the issue channel.
      await field.click();
      await page.keyboard.press("End");
      await page.keyboard.type(" @Rev");
      await refPicker(page)
        .getByRole("option", { name: /^Reviewer\b/ })
        .first()
        .click();
      await expect(field).toHaveValue(`${plannerMention} who owns this ${reviewerMention}`);

      // Into the direct channel: the channel's own mention goes, theirs stays.
      await pick("");
      await expect(field).toHaveValue(`who owns this ${reviewerMention}`);
      const sentMessage = page.waitForRequest(
        (request) => request.method() === "POST" && request.url().includes("/messages")
      );
      await field.click();
      await page.keyboard.press("Control+Enter");
      expect((await sentMessage).postDataJSON().body).toBe(`who owns this ${reviewerMention}`);
    } finally {
      await context.close();
    }
  });

  // "Discard draft?" means the draft is gone. On this page `onClose` only moves focus, so a
  // composer that kept the text would hand it to the next channel on the next pick.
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

  // The composer calls `onClose` after a successful send as well as on the way out, and only the
  // way out is "one level up". Focus on the row after a send would turn the next letters typed
  // into agent shortcuts.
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
      // The composer clears only once the server has taken the message.
      await expect(composer).toHaveValue("");
      await expect(composer).toBeFocused();
      await page.keyboard.type("j");
      await expect(composer).toHaveValue("j");
      await expect(row).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  // Only a focus the send itself took is the composer's to take back. A reader who moved on
  // during the round trip keeps where they went.
  test("a send in flight does not steal back focus the reader has moved", async ({ browser }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const rows = shownAgentRows(page);
      const planner = rows.nth(0);
      const reviewer = rows.nth(1);

      // Hold the send open so the reader has a window to click in, as a slow server would.
      const send = await holdPosts(page, "**/api/v1/agents/*/messages");

      await page.keyboard.press("j");
      await page.keyboard.press("Enter");
      const composer = planner.getByRole("textbox", { name: "Comment" });
      await expect(composer).toBeFocused();
      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");

      // Mid-send the reader ticks the other agent's box; that focus is theirs to keep.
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

  // The send keeps the focus in the field it went from, so a focus on the page's body as it lands
  // says only that a control went, not who took it. Here the reader moves to the Reviewer's mark
  // while the send is out, and the Reviewer's session then ends with no act of theirs: its row
  // goes and the focus falls to the body, where the send landing leaves it, scrolling nothing. A
  // landing that took any focus on the body for the send's own loss would put it back in the
  // composer, pulling the reader into the box they had sent from. `@webkit` for Safari's press,
  // which the `webkit` project lists, as the row below: the landing gives the focus that press
  // walks to back to the field, and this row shows, in WebKit too, that it gives back none a live
  // update left on the body. `@phone` for the phone's layout: there the page stands at its lowest
  // scroll as the send lands, and the conversation the landing draws above the composer can move
  // the window, which no wider layout does.
  // SLOW(>=2s): a send held open across a session's end, which the page sees only at its next
  // read of the agent list (`ROW_POLL_MS`), after the seed and the page's first load.
  test("a send that lands after a live update took away the control the reader moved to leaves the focus on the body @webkit @phone", async ({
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

      // Hold the send open, as a slow server would, across the session's end.
      const send = await holdPosts(page, "**/api/v1/agents/*/messages");

      await page.keyboard.press("j");
      await expect(planner).toBeFocused();
      await page.keyboard.press("Enter");
      const composer = planner.getByRole("textbox", { name: "Comment" });
      await expect(composer).toBeFocused();
      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");
      await expect.poll(send.posts, "the send never went out").toBe(1);

      // While the send is out the reader moves to the other agent's mark, and that agent's
      // session ends under it.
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

      send.release();
      // The composer clears only once the server has taken the message.
      await expect(composer).toHaveValue("");
      await expectStillOnBody(page, offsets, before, "the send landed");
      await expect(composer).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  // The row above, with the reader's move made before the page has drawn the send out. Ctrl+Enter
  // sends at once, and the page draws the send out only in a later render, so a move of the
  // reader's can come between the two: on a busy page a key pressed right after Ctrl+Enter does.
  // Here Ctrl+Enter is dispatched to the field, and the move to the Reviewer's mark is made in the
  // same task, once the field's own handling of the key has sent; the Reviewer's session then
  // ends, its row goes and the focus falls to the body, where the send landing leaves it,
  // scrolling nothing. A send whose watch begins only once the page draws it out misses the move,
  // and its landing puts the focus back in the composer. `@webkit` as the row above: both engines
  // run the composer's send. `@phone` as the row above.
  // SLOW(>=2s): a send held open across a session's end, which the page sees only at its next
  // read of the agent list (`ROW_POLL_MS`), after the seed and the page's first load.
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

      // Hold the send open, as a slow server would, across the session's end.
      const send = await holdPosts(page, "**/api/v1/agents/*/messages");

      await page.keyboard.press("j");
      await expect(planner).toBeFocused();
      await page.keyboard.press("Enter");
      const composer = planner.getByRole("textbox", { name: "Comment" });
      await expect(composer).toBeFocused();
      await page.keyboard.type("Status please");

      // Ctrl+Enter in the field, and the reader's move to the other agent's mark in the same task,
      // after the field's own handling of the key has sent the message.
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
      // The page has drawn the send out: the Issue toggle is held for it.
      await expect(planner.getByRole("button", { name: "Choose issue" })).toBeDisabled();

      // That agent's session ends under the reader's focus.
      await setSessionRecord(reviewerSession.session_id, "absent");
      await expect(reviewer).toHaveCount(0);
      await expect
        .poll(() => onBody(page), "the Reviewer's row went and the focus did not fall to the body")
        .toBe(true);
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      send.release();
      // The composer clears only once the server has taken the message.
      await expect(composer).toHaveValue("");
      await expectStillOnBody(page, offsets, before, "the send landed");
      await expect(composer).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  // A press of Send is the reader's own act, whatever engine makes it. Safari focuses no button a
  // pointer press lands on: its press of Send walks up to the first element above it that takes a
  // mouse focus, the Planner's row (`<article tabIndex={-1}>`), and focuses that, which takes the
  // focus out of the field. The row holds the composer's form, so that focus is the send's own,
  // and the send landing gives it back to the field. The press is made as Safari makes it
  // (`safariPress`), since Playwright's WebKit on Linux focuses a pressed button; the row above is
  // the case the reader moved the focus and a live update took it away, where the body keeps it.
  // `@webkit` for Safari's press, which the `webkit` project lists: the press is the row's own, so
  // the row fails in every engine where the landing gives back only a focus on the body.
  // SLOW(>=2s): the seed and the page's first load, then a send held open while the focus Safari's
  // press left is read, and let land.
  test("a pointer press of Send, as Safari makes it, gives the focus back to the field when the send lands @webkit", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const planner = agentRow(page, plannerSession.session_id);

      // Hold the send open, as a slow server would, so the focus the press left is read while the
      // send is out.
      const send = await holdPosts(page, "**/api/v1/agents/*/messages");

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
      // The composer clears only once the server has taken the message.
      await expect(composer).toHaveValue("");
      await expect(
        composer,
        "a pointer press of Send, as Safari makes it, left the focus off the field once the send landed"
      ).toBeFocused();
    } finally {
      await context.close();
    }
  });

  // A press of Send while the composer's own send is out is still the reader's press inside the
  // composer's form. The held fieldset refuses it: its capture stops the click, so nothing more is
  // sent (`MentionComposer`). Safari's press of it still walks the focus up to the Planner's row
  // (`<article tabIndex={-1}>`), the first element above Send that takes a mouse focus, and that
  // focus is the walk of a press inside the form, which the send's watch takes for the press's own
  // (`watchFocusLeaving`): the watch, begun as Ctrl+Enter sent from the field, stays live, and the
  // send landing gives the focus back to the field. A watch that took the walk's focus on the row
  // for a move of the reader's would end there, and the landing would leave the focus on the row.
  // The press is made as Safari makes it (`safariPress`), forced, since Playwright reads a control
  // in the held fieldset as disabled. `@webkit` for Safari's press, which the `webkit` project
  // lists: the press is the row's own, so the row fails in every engine where the walk's focus on
  // the row ends the send's watch.
  // SLOW(>=2s): the seed and the page's first load, then a send held open across a refused press
  // of Send, and let land.
  test("a pointer press of Send, as Safari makes it, while a send is out keeps the field's hand-back when the send lands @webkit", async ({
    browser,
  }) => {
    await seedAgents();
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await openAgents(page);
      const planner = agentRow(page, plannerSession.session_id);

      // Hold the send open, as a slow server would, so Send is pressed while the send is out.
      const send = await holdPosts(page, "**/api/v1/agents/*/messages");

      await page.keyboard.press("j");
      await expect(planner).toBeFocused();
      await page.keyboard.press("Enter");
      const composer = planner.getByRole("textbox", { name: "Comment" });
      await expect(composer).toBeFocused();
      await page.keyboard.type("Status please");
      await page.keyboard.press("Control+Enter");
      await expect.poll(send.posts, "the send never went out").toBe(1);
      // The send's watch began at Ctrl+Enter, and the page draws the send out: the Issue toggle is
      // held for it.
      await expect(planner.getByRole("button", { name: "Choose issue" })).toBeDisabled();
      await expect(composer, "Ctrl+Enter took the focus off the field").toBeFocused();

      // Send is held while its send is out, and names that send.
      const held = planner.getByRole("button", { exact: true, name: "Sending…" });
      await expect(held).toBeDisabled();
      await safariPress(held, { force: true });
      await expect(
        planner,
        "Safari's press of the held Send left the focus off the Planner's row"
      ).toBeFocused();

      send.release();
      // The composer clears only once the server has taken the message.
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

  // A send's watch is of its own composer's form, not of the whole box the composer stands in,
  // which draws the session's other sends too, each with controls of its own. Here a send of the
  // session's from its live view is out past its deadline, so the Planner's row draws it with its
  // own Stop trying; the reader sends from the row's composer, a send that waits behind it, and
  // moves to that Stop trying. The live view's send then lands by itself and its turn leaves, which
  // drops the focus to the body, and the row's own send landing after it leaves the focus there,
  // scrolling nothing. A send that watched the whole box would put the focus back in the composer.
  // SLOW(>=2s): the live view's load and its send's refused attempts before the Agents page's, and
  // the attempt after `admit`, which the page makes a second after the last refusal
  // (`Retry-After: 1`) on its own clock, running at the wall clock's pace around the jump.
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

      // The row's send waits behind the live view's, its fieldset held, and the focus stays in the
      // field it went from.
      await page.keyboard.type("Ship it");
      await page.keyboard.press("Control+Enter");
      await expect(composer.locator("xpath=ancestor::fieldset[1]")).toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await expect(composer).toBeFocused();

      // While it waits the reader moves to the live view's send's Stop trying, and that send then
      // lands by itself, which lets the row's send go out.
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
      // The composer clears only once the server has taken the message.
      await expect(composer).toHaveValue("");
      await expectStillOnBody(page, offsets, before, "the row's send landed");
      await expect(composer).not.toBeFocused();
    } finally {
      await context.close();
    }
  });

  // `i` clicks a button that only renders while the row is not replying to a message, so it is
  // advertised only when that button is reachable - the rule this slice already applied to the
  // Inbox's own snooze.
  test("i is listed as unavailable while the row is answering a message", async ({ browser }) => {
    const issueKey = await seedAgents();
    const root = await createMessage(issueKey, {
      body: "Can this ship?",
      delivery: "btw",
      target: `session:${plannerSession.session_id}`,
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
