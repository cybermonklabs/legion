/** @stack real writes a priority and a pin, then reloads; the server's refusal; asserts what was
 *  written */
import { createAsk, createIssue, createProject, getIssue } from "./api";
import { barAction, selectEditorText } from "./editor";
import { listTrigger, pickFromList } from "./filters";
import { nextFrames } from "./frames";
import { focusThePage } from "./issue-page-g";
import { onBody, openIssue } from "./keyboard-issue";
import { expect, type Request, test } from "./test";
import { asUser } from "./users";

/**
 * The issue and project keyboard, in the rows whose claim reaches the server: a priority or a
 * pin written and read back, a refusal, and the digits that must write nothing. The roving,
 * the bands and what `?` greys where - everything the page draws over one fixed answer - is in
 * `keyboard-issue.stub.e2e.ts`.
 */

const session = {
  actor: { kind: "session" as const, id: "e2e-keyboard-inbox" },
  as: "agent" as const,
};

/** Whether a request is a pin or unpin write. The Conversation tab marks the issue read through
 *  the same `PUT /me/issues/<key>/state` (`{ last_read_seq }`), and that write can land at any
 *  moment after the page opens, so a row counting pins counts only the bodies that set `pinned`. */
function isPinWrite(request: Request): boolean {
  return request.method() === "PUT" && "pinned" in (request.postDataJSON() ?? {});
}

test("the issue scope reaches the header controls and the tab chords, and ? lists them under Issue", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Keyboard issue" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1280, height: 900 });
    await openIssue(page, issue.key, "Keyboard issue");
    const header = page.getByTestId("issue-header");
    const priority = listTrigger(page, `Priority of ${issue.key}`);
    const status = listTrigger(header, "Status");

    // p and s reach their own control: two assertions, so a p that focused Status fails.
    await page.keyboard.press("p");
    await expect(priority).toBeFocused();
    await focusThePage(page);
    await page.keyboard.press("s");
    await expect(status).toBeFocused();
    await focusThePage(page);

    // A digit sets P0–P3 through the same write the picker uses, and Shift+P pins through the
    // header's own control. Both are optimistic, so each write is waited for rather than raced,
    // and one reload below carries both: a second one would prove nothing the first does not.
    const patch = page.waitForRequest(
      (request) =>
        request.method() === "PATCH" &&
        new URL(request.url()).pathname === `/api/v1/issues/${issue.key}`
    );
    await page.keyboard.press("2");
    expect((await patch).postDataJSON()).toEqual({ priority: 2 });
    await expect(priority).toHaveAccessibleName(`Priority of ${issue.key} P2`);
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: 2 });
    await focusThePage(page);

    const pinned = page.waitForResponse(
      (response) =>
        response.request().method() === "PUT" &&
        new URL(response.url()).pathname === `/api/v1/me/issues/${issue.key}/state`
    );
    await page.keyboard.press("Shift+P");
    await expect(header.getByRole("button", { name: "Unpin issue" })).toBeVisible();
    expect((await pinned).ok()).toBe(true);
    await focusThePage(page);

    await page.reload();
    await expect(priority).toHaveAccessibleName(`Priority of ${issue.key} P2`);
    await expect(header.getByRole("button", { name: "Unpin issue" })).toBeVisible();
    await focusThePage(page);

    // l opens the labels popover, not just its trigger: its search box takes the focus. CORE holds
    // no label yet, so the popover's listbox holds no option and is empty, and the box names the
    // popover's message, which stands above that listbox, as its description.
    await page.keyboard.press("l");
    const labelSearch = page.getByRole("combobox", { name: "Search or create label" });
    await expect(labelSearch).toBeFocused();
    await expect(labelSearch).toHaveAccessibleDescription("No labels yet.");
    // The listbox is on the page, empty and so with no box, until Escape takes it away.
    await expect(page.getByRole("listbox", { name: "Labels options" })).toBeAttached();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("listbox", { name: "Labels options" })).toHaveCount(0);
    await focusThePage(page);

    // e edits the title, where every single key is text again: typing "sp0" neither focused
    // Status or the priority nor set P0, and Escape discards the edit.
    await page.keyboard.press("e");
    const titleInput = page.getByLabel("Issue title");
    await expect(titleInput).toBeFocused();
    await page.keyboard.type("sp0");
    await expect(titleInput).toBeFocused();
    await expect(titleInput).toHaveValue(/sp0/);
    await page.keyboard.press("Escape");
    await expect(
      page.getByTestId("issue-header").getByRole("heading", { level: 1, name: "Keyboard issue" })
    ).toBeVisible();
    await expect
      .poll(() => getIssue(issue.key))
      .toMatchObject({
        priority: 2,
        title: "Keyboard issue",
      });
    await focusThePage(page);

    // t is a chord: the indicator shows it waiting, then the second key picks that tab. c is a
    // global shortcut on its own (the create dialog), and completing the chord is not it. The
    // chord's second key must follow within the keymap's 1000 ms window, so nothing slow sits
    // between the two keys: the screenshot is taken once the tab is reached.
    await page.keyboard.press("t");
    const indicator = page.getByTestId("chord-indicator");
    await expect(indicator).toHaveText(/t/);
    await page.keyboard.press("c");
    await expect(indicator).toHaveCount(0);
    await expect(page.getByRole("dialog", { name: "Create issue" })).toHaveCount(0);
    await expect(page.getByRole("tab", { name: "Conversation" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/conversation$`));
    await page.screenshot({
      path: testInfo.outputPath(`issue-tab-conversation-${testInfo.project.name}.png`),
    });

    for (const [key, tab] of [
      ["k", "Verification"],
      ["p", "Plan"],
      ["e", "Steps"],
      ["h", "Children"],
      ["a", "Artifacts"],
      ["v", "Activity"],
      ["o", "Collaborators"],
      ["s", "Spec"],
    ] as const) {
      await page.keyboard.press("t");
      await page.keyboard.press(key);
      await expect(page.getByRole("tab", { name: tab })).toHaveAttribute("aria-selected", "true");
    }

    // ? lists the scope as "Issue"; the digits collapse to one 0 – 3 row.
    await page.keyboard.press("?");
    const dialog = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(dialog).toBeVisible();
    const issueSection = dialog.getByRole("region", { name: "Issue", exact: true });
    await expect(issueSection).toContainText("Set priority P0–P3");
    await expect(issueSection).toContainText("Focus the status");
    await expect(
      issueSection.getByRole("listitem").filter({ hasText: "Set priority P0–P3" }).locator("kbd")
    ).toHaveText(["0", "3"]);
    await expect(
      issueSection.getByRole("listitem").filter({ hasText: "Conversation tab" }).locator("kbd")
    ).toHaveText(["t", "c"]);
    // `t v` is Activity and `t c` the Conversation, so Verification takes its checks' `k`.
    await expect(
      issueSection.getByRole("listitem").filter({ hasText: "Verification tab" }).locator("kbd")
    ).toHaveText(["t", "k"]);
    await expect(
      issueSection.getByRole("listitem").filter({ hasText: "Plan tab" }).locator("kbd")
    ).toHaveText(["t", "p"]);
    await expect(
      issueSection.getByRole("listitem").filter({ hasText: "Steps tab" }).locator("kbd")
    ).toHaveText(["t", "e"]);
    // Collaborators is the last tab and takes `t o`; Activity takes `t v`, since `t a` is
    // Artifacts and `l` the labels.
    await expect(issueSection).toContainText("Activity tab");
    await expect(
      issueSection.getByRole("listitem").filter({ hasText: "Activity tab" }).locator("kbd")
    ).toHaveText(["t", "v"]);
    await expect(
      issueSection.getByRole("listitem").filter({ hasText: "Collaborators tab" }).locator("kbd")
    ).toHaveText(["t", "o"]);
    await page.screenshot({
      path: testInfo.outputPath(`issue-shortcut-help-${testInfo.project.name}.png`),
    });
  } finally {
    await context.close();
  }
});

test("a priority the server refuses shows the header's own failure, whether the digit key or the picker sent it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Refused priority" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1280, height: 900 });
    // Routed before the load: a route first added to a page already loaded can miss the PATCH the
    // digit key sends straight after it (docs/testing/a-dispatch-browser-row.md).
    await page.route(`**/api/v1/issues/${issue.key}`, async (route) => {
      if (route.request().method() !== "PATCH") {
        await route.continue();
        return;
      }
      // Dispatch's verdict: a 5xx would be tried again under the write's key, not refused.
      await route.fulfill({
        body: JSON.stringify({ code: "ISSUE_INPUT", error: "Dispatch refused the priority" }),
        contentType: "application/json",
        status: 400,
      });
    });
    await openIssue(page, issue.key, "Refused priority");
    const header = page.getByTestId("issue-header");

    // The digit key and the picker are one write, so a refusal of either is reported once, by
    // the control the reader is looking at, and the badge rolls back.
    await page.keyboard.press("2");
    const failure = header
      .getByRole("alert")
      .filter({ hasText: `Could not update the priority of ${issue.key}.` });
    await expect(failure).toBeVisible();
    await expect(failure).toHaveCount(1);
    await expect(failure.getByRole("button", { name: "Retry" })).toBeVisible();
    const priority = listTrigger(header, `Priority of ${issue.key}`);
    await expect(priority).toHaveAccessibleName(`Priority of ${issue.key} Priority`);
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: null });

    // The picker goes through that same write, so its refusal lands in the one failure the
    // digit key already showed instead of raising a second beside it.
    await pickFromList(priority, "P3");
    await expect(failure).toHaveCount(1);
    await expect(failure.getByRole("button", { name: "Retry" })).toBeVisible();
    await expect(priority).toHaveAccessibleName(`Priority of ${issue.key} Priority`);
    await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: null });
  } finally {
    await context.close();
  }
});

test("Escape leaves a focused header list's trigger, so the next chord is a chord and opens no list", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Type-ahead" });
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ width: 1280, height: 900 });
    await openIssue(page, issue.key, "Type-ahead");
    // Every PATCH this page sends, so a status a list picked is caught even though the pill would
    // show it for only as long as the reader stayed.
    const patched: string[] = [];
    page.on("request", (request) => {
      if (request.method() === "PATCH") {
        patched.push(new URL(request.url()).pathname);
      }
    });

    // Three of the status labels begin with `t` (Triage, Todo, Testing), and a `t` on the status's
    // or the priority's list trigger would open that list with `t` in its text box, instead of
    // starting the tab chord.
    for (const [key, control] of [
      ["s", listTrigger(page.getByTestId("issue-header"), "Status")],
      ["p", listTrigger(page, `Priority of ${issue.key}`)],
    ] as const) {
      await page.keyboard.press(key);
      await expect(control).toBeFocused();
      await page.keyboard.press("Escape");
      await expect.poll(() => onBody(page)).toBe(true);
      await page.keyboard.press("t");
      await expect(page.getByTestId("chord-indicator")).toHaveText(/t/);
      await page.keyboard.press("c");
      await expect(page.getByRole("tab", { name: "Conversation" })).toHaveAttribute(
        "aria-selected",
        "true"
      );
      await page.getByRole("tab", { name: "Spec" }).click();
      await focusThePage(page);
    }

    expect(patched).toEqual([]);
    await expect
      .poll(() => getIssue(issue.key))
      .toMatchObject({
        priority: null,
        status: "triage",
      });
  } finally {
    await context.close();
  }
});
// The issue page's `0`-`3` write the issue's priority, and an ask card on that page carries option
// radios. A radio takes no typed text, so this slice's editable policy lets a digit through to the
// page - which must not turn "pick option 2" into "this issue is P2". The second half of this row
// is what makes the first mean anything: the same key, off the card, still writes.
test.describe("issue page", () => {
  test("a digit on an ask's option writes no priority, while the same digit on the page does", async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Priority and options" });
    await createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Which way?" },
      session
    );
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize({ width: 1280, height: 900 });
      await page.goto(`/issues/${issue.key}`);
      await expect(
        page
          .getByTestId("issue-header")
          .getByRole("heading", { level: 1, name: "Priority and options" })
      ).toBeVisible();

      let patched = 0;
      await page.route(`**/api/v1/issues/${issue.key}`, (route) => {
        if (route.request().method() === "PATCH") patched += 1;
        return route.fallback();
      });

      // Focus an option radio, as a reader answering the ask would, and press a digit.
      const hold = page.getByRole("radio", { name: "Hold" });
      await hold.click();
      await expect(hold).toBeFocused();
      await page.keyboard.press("2");
      // The handler is synchronous, so a write it let through had left before a request the page
      // issues next could be answered: that answer is the barrier, not a wall-clock wait.
      await page.evaluate(() => fetch("/api/v1/auth/whoami").then(({ status }) => status));
      expect(patched).toBe(0);
      await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: null });

      // Off the card, the same key is the header's own: this is what proves the guard is a guard
      // and not a key that stopped working.
      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
      const patch = page.waitForRequest(
        (request) =>
          request.method() === "PATCH" &&
          new URL(request.url()).pathname === `/api/v1/issues/${issue.key}`
      );
      await page.keyboard.press("2");
      expect((await patch).postDataJSON()).toEqual({ priority: 2 });
      await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: 2 });

      // `Shift+P` writes without focusing anything either, so it needs the same guard, and the
      // same two halves prove it: nothing from the card, the pin itself from the page.
      let pinned = 0;
      await page.route(`**/api/v1/me/issues/${issue.key}/state`, (route) => {
        if (isPinWrite(route.request())) pinned += 1;
        return route.fallback();
      });
      await hold.click();
      await expect(hold).toBeFocused();
      await page.keyboard.press("Shift+P");
      await page.evaluate(() => fetch("/api/v1/auth/whoami").then(({ status }) => status));
      expect(pinned).toBe(0);
      await expect(page.getByRole("button", { name: "Pin issue" })).toBeVisible();

      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
      await page.keyboard.press("Shift+P");
      await expect(page.getByRole("button", { name: "Unpin issue" })).toBeVisible();
      // The header shows the pin optimistically, before its `PUT` leaves the page, so the write
      // is waited for rather than read the moment the button flips.
      await expect.poll(() => pinned).toBe(1);
    } finally {
      await context.close();
    }
  });

  // The ask card is not the only control a reader's hand rests on. The margin ask composer's
  // `Allow multiple` is an ordinary page checkbox, outside every ask card, and a digit or
  // `Shift+P` straight after ticking it must not write the issue's priority or its pin either -
  // the rule is that these two keys write only from the page itself, not from a control.
  test("a digit on a page checkbox writes no priority, and neither does Shift+P", async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: "The quick brown fox",
      title: "Composer and priority",
    });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize({ width: 1280, height: 900 });
      await page.goto(`/issues/${issue.key}/spec`);
      await selectEditorText(page, "brown");
      await barAction(page, "Ask");
      const multiple = page
        .getByRole("form", { name: "Comment composer" })
        .getByLabel("Allow multiple");
      await expect(multiple).toBeVisible();

      let patched = 0;
      await page.route(`**/api/v1/issues/${issue.key}`, (route) => {
        if (route.request().method() === "PATCH") patched += 1;
        return route.fallback();
      });
      let pinned = 0;
      await page.route(`**/api/v1/me/issues/${issue.key}/state`, (route) => {
        if (isPinWrite(route.request())) pinned += 1;
        return route.fallback();
      });

      await multiple.focus();
      await expect(multiple).toBeFocused();
      await page.keyboard.press("1");
      await page.keyboard.press("Shift+P");
      // The server's own answers are the wait: the issue carries no priority and the page still
      // offers Pin, each read over a round trip of its own. A write either key had made would
      // have left the page before those answers came back - it goes out in the task of the
      // keypress that made it - so the counters are read after them rather than after a window.
      await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: null });
      await expect(page.getByRole("button", { name: "Pin issue" })).toBeVisible();
      expect({ patched, pinned }).toEqual({ patched: 0, pinned: 0 });

      // From the page itself both keys still write, which is what makes the first half a guard.
      await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
      await page.keyboard.press("1");
      await expect.poll(() => getIssue(issue.key)).toMatchObject({ priority: 1 });
      await page.keyboard.press("Shift+P");
      await expect(page.getByRole("button", { name: "Unpin issue" })).toBeVisible();
    } finally {
      await context.close();
    }
  });

  // A dialog that closes gives the focus back to the control it was opened from, and the page
  // does not scroll to it (`useDialog`, `preventScroll`): a reader who scrolled while the dialog
  // was up stays where they scrolled to.
  test("a create dialog closed after the reader scrolled leaves the page where they scrolled it", async ({
    browser,
  }) => {
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({ project: "CORE", title: "Scrolled under the dialog" });
    const context = await asUser(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize({ width: 1280, height: 400 });
      await openIssue(page, issue.key, "Scrolled under the dialog");
      const opener = page.getByTestId("issue-header").getByRole("button", { name: "Pin issue" });
      await opener.focus();

      await page.keyboard.press("c");
      const dialog = page.getByRole("dialog", { name: "Create issue" });
      await expect(dialog.getByRole("textbox", { name: "Title" })).toBeFocused();
      // What makes a focus on the opener scroll the page: a scroll took it out of view. The page
      // can still be growing to its full height as the dialog opens, so each read scrolls to the
      // foot it has then.
      await expect
        .poll(
          () =>
            opener.evaluate((element) => {
              window.scrollTo(0, document.documentElement.scrollHeight);
              return element.getBoundingClientRect().bottom;
            }),
          { message: "the page did not scroll the opener out of view" }
        )
        .toBeLessThan(0);
      const from = await page.evaluate(() => window.scrollY);

      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      await expect(opener).toBeFocused();
      // Two frames on, so a scroll the close's focus started is read.
      await nextFrames(page);
      expect(await page.evaluate(() => window.scrollY), "the close scrolled the page").toBe(from);
    } finally {
      await context.close();
    }
  });
});
