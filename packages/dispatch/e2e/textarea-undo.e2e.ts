/** @stack real a run of typing in a Dispatch box comes back in one step of the browser's own
 *  undo, as in a plain textarea in the same browser. A picked reference, slash command or focused
 *  attachment append is a step of its own, and undo updates the saved draft. An attachment that
 *  arrives without focus leaves focus and native history alone. */
import { CLEARANCE_PROPERTY, MARK_ATTRIBUTE } from "../web/src/hooks/useFootInset";
import { answerAsk, publishAgentStreamFrame, requestApproval } from "./api";
import { routeFloats, seedRefusedMove, updateBanner } from "./foot-floats";
import { askCard } from "./inbox-pane";
import { composerField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { refPicker } from "./ref-picker";
import { holdPosts, pasteFile, pastePicture } from "./sends";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import { OFF_ISSUE_PERSON, SESSION, seedWritingBoxes } from "./writing-boxes";

/** Where a box stands: its text and its selection. */
interface Reading {
  readonly end: number;
  readonly start: number;
  readonly value: string;
}

function reading(field: Locator): Promise<Reading> {
  return field.evaluate((node) => {
    if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
    return { end: node.selectionEnd, start: node.selectionStart, value: node.value };
  });
}

/** The keys of every row: `abc` a key at a time, End, which ends that run of typing, `Ze` a key
 *  at a time, then two undos, the box read after the typing and after each undo. */
async function typeAndUndo(field: Locator): Promise<Reading[]> {
  await field.focus();
  await field.pressSequentially("abc");
  await field.press("End");
  await field.pressSequentially("Ze");
  const typed = await reading(field);
  await field.press("ControlOrMeta+z");
  const once = await reading(field);
  await field.press("ControlOrMeta+z");
  return [typed, once, await reading(field)];
}

/** The same keys in a plain textarea, on a page no script touches, in the same browser. Chromium
 *  and WebKit end the run at End, so one undo takes back `Ze` and the second `abc`; Firefox keeps
 *  one run, so the first undo takes back all of it. Either way the second leaves the box empty. */
async function inPlainTextarea(browser: Browser): Promise<Reading[]> {
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    await page.setContent('<!doctype html><textarea id="plain"></textarea>');
    const readings = await typeAndUndo(page.locator("#plain"));
    expect([readings[0]?.value, readings[2]?.value]).toEqual(["abcZe", ""]);
    return readings;
  } finally {
    await context.close();
  }
}

async function expectPlainUndo(browser: Browser, field: Locator): Promise<void> {
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const plain = await inPlainTextarea(browser);
  expect(await typeAndUndo(field)).toEqual(plain);
}

/** The edit a pick makes, made in a plain textarea on a blank page with no script of its own, in
 *  the same browser: `typed` a key at a time, then the browser's own `insertText` of `text` over
 *  `[start, end)`, then one undo, the box read after the edit and after the undo. */
async function plainEdit(
  browser: Browser,
  typed: string,
  edit: { readonly end: number; readonly start: number; readonly text: string }
): Promise<Reading[]> {
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    await page.setContent('<!doctype html><textarea id="plain"></textarea>');
    const field = page.locator("#plain");
    await field.pressSequentially(typed);
    await field.evaluate((node, { end, start, text }) => {
      if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
      node.setSelectionRange(start, end);
      if (!node.ownerDocument.execCommand("insertText", false, text)) {
        throw new Error("The browser made no insertText edit");
      }
    }, edit);
    const edited = await reading(field);
    await field.press("ControlOrMeta+z");
    const undone = await reading(field);
    expect(undone.value).toBe(typed);
    return [edited, undone];
  } finally {
    await context.close();
  }
}

function commentBox(page: Page): Locator {
  return page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("textbox", { exact: true, name: "Comment" });
}

function liveComposer(page: Page): Locator {
  return page.getByTestId("agent-composer").locator("textarea");
}

// React wrote a controlled textarea's defaultValue on every change, which replaced its text node.
// SLOW(>=2s): opens the issue's Conversation, then types and undoes in it and in a plain textarea.
test("comment: a typed run is one undo step, as in a plain textarea", async ({ browser, page }) => {
  const world = await seedWritingBoxes();
  await page.goto(`/issues/${world.host}/conversation`);
  await expectPlainUndo(browser, commentBox(page));
});

for (const pass of ["takes room", "releases room", "resizes with room"] as const) {
  // Firefox drops descendant textarea history when an ancestor's ::after appears or goes.
  // A resize unmarks and marks the column again; its spacer must remain present in that pass too.
  // SLOW(>=2s): opens the frame, types beside a real update banner, and compares native undo.
  test(`issue page composer: a typed run survives when its column ${pass} @firefox`, async ({
    browser,
    browserName,
    page,
  }) => {
    // Chromium ends a typed run whenever a node leaves the page, which the banner does when it
    // goes, whatever the clearance does; the clearance's own cause is Firefox's alone.
    test.skip(
      browserName !== "firefox",
      "Only Firefox drops the history with an ancestor's ::after"
    );
    const issue = await seedRefusedMove();
    const plain = (await inPlainTextarea(browser)).slice(0, 2);
    await withIssuePage(page.context(), "alice");
    await routeFloats(page, issue.key);
    await page.setViewportSize({ height: 720, width: 1280 });
    await page.goto(`/issues/${issue.key}/conversation`);
    const field = composerField(page);
    const column = page.getByTestId("issue-column");
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    await expect(updateBanner(page)).toHaveCount(0);
    await expect(column).not.toHaveAttribute(MARK_ATTRIBUTE);
    if (pass !== "takes room") {
      // The same build check as reloadWithBanner, without a navigation that would lose the box.
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      await expect(updateBanner(page)).toBeVisible();
      // A document column only takes `after` through footHeldAbove, above its sticky composer.
      await expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after");
    }
    // The reader is outside any room that a disappearing float would otherwise leave held.
    await page.evaluate(() => window.scrollTo(0, 0));
    await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0);
    await field.focus();
    await field.pressSequentially("abc");
    await field.press("End");
    await field.pressSequentially("Z");
    const content = await column.evaluate((box) => getComputedStyle(box, "::after").content);
    if (pass === "takes room") {
      await page.evaluate(() => window.dispatchEvent(new Event("focus")));
      await expect(updateBanner(page)).toBeVisible();
      await expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after");
    } else if (pass === "releases room") {
      // Dispatch the notice's own dismissal without a focus change splitting the typed run.
      await updateBanner(page)
        .getByRole("button", { name: "Dismiss update notice" })
        .dispatchEvent("click");
      await expect(updateBanner(page)).toHaveCount(0);
      await expect(column).not.toHaveAttribute(MARK_ATTRIBUTE);
    } else {
      const resize = await column.evaluateHandle((box, mark) => {
        const changes: (string | null)[] = [];
        const observer = new MutationObserver((records) => {
          changes.push(...records.map((record) => record.oldValue));
        });
        observer.observe(box, { attributeFilter: [mark], attributeOldValue: true });
        return { changes, observer };
      }, MARK_ATTRIBUTE);
      try {
        await page.setViewportSize({ height: 640, width: 1280 });
        // Both halves of the resize pass ran, even when the room's final height is unchanged.
        await expect
          .poll(() =>
            resize.evaluate(({ changes }) => changes.includes("after") && changes.includes(null))
          )
          .toBe(true);
        await expect(column).toHaveAttribute(MARK_ATTRIBUTE, "after");
      } finally {
        await resize.evaluate(({ observer }) => observer.disconnect());
        await resize.dispose();
      }
    }
    expect(await column.evaluate((box) => getComputedStyle(box, "::after").content)).toBe(content);
    if (pass !== "releases room") {
      await expect
        .poll(() =>
          column.evaluate(
            (box, property) => Number.parseFloat(box.style.getPropertyValue(property)) || 0,
            CLEARANCE_PROPERTY
          )
        )
        .toBeGreaterThan(0);
    }
    await expect(field).toBeFocused();
    await field.pressSequentially("e");
    const typed = await reading(field);
    await field.press("ControlOrMeta+z");
    expect([typed, await reading(field)]).toEqual(plain);
  });
}

// Send's own reason line, "Type a message first.", left the page at the first key.
// SLOW(>=2s): opens the Agents page's broadcast, then types and undoes in it and in a plain textarea.
test("broadcast: a typed run is one undo step, as in a plain textarea", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  await page.goto("/agents");
  await page.getByRole("checkbox", { name: `Select ${SESSION.title} for broadcast` }).check();
  const region = page.getByRole("region", { name: "Broadcast" });
  await expectPlainUndo(browser, region.getByRole("textbox", { name: "Broadcast message" }));
});

// The dialog's refusal line, "Say what needs to change.", left the page at the first key.
// SLOW(>=2s): opens Request changes on an approval request, then types and undoes in its reason.
test("approval reason: a typed run is one undo step, as in a plain textarea", async ({
  browser,
  page,
}) => {
  const world = await seedWritingBoxes();
  await requestApproval(
    world.spec,
    {},
    { actor: { id: SESSION.session_id, kind: "session" }, as: "agent" }
  );
  await page.goto(`/issues/${world.host}`);
  await page.getByRole("button", { name: "Request changes" }).click();
  const dialog = page.getByRole("dialog", { name: "Request changes" });
  await expectPlainUndo(browser, dialog.getByRole("textbox", { name: "Reason" }));
});

// `react-textarea-autosize` wrote a hidden textarea's value on every change to measure the box.
// SLOW(>=2s): opens the session's live view, then types and undoes in its composer.
test("agent live composer: a typed run is one undo step, as in a plain textarea", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  await page.goto(`/agents/${SESSION.session_id}/live`);
  await expectPlainUndo(browser, liveComposer(page));
});

// After a refused Send, the line under the box lost its reason's text node at the first key.
// SLOW(>=2s): opens the session's live view and presses Send with nothing typed before typing.
test("agent live composer: a typed run after a refused Send is one undo step", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const composer = page.getByTestId("agent-composer");
  await composer.getByRole("button", { exact: true, name: "Send" }).click({ force: true });
  await expect(composer.getByTestId("agent-composer-hint")).toHaveText("Type a message first.");
  await expectPlainUndo(browser, liveComposer(page));
});

for (const box of ["comment", "agent live composer"] as const) {
  // A pick was a write of the box's value, which the browser's undo cannot take back.
  // SLOW(>=2s): opens the box's page, types a trigger, picks a person and undoes the pick.
  test(`${box}: a picked person is an undo step of its own`, async ({ page }) => {
    const world = await seedWritingBoxes();
    let field: Locator;
    if (box === "comment") {
      await page.goto(`/issues/${world.host}/conversation`);
      field = commentBox(page);
    } else {
      await page.goto(`/agents/${SESSION.session_id}/live`);
      field = liveComposer(page);
    }
    await expect(field).toBeVisible();
    const typed = `@${OFF_ISSUE_PERSON}`;
    await field.pressSequentially(typed);
    const row = refPicker(page)
      .locator('[data-ref-kind="person"]')
      .filter({ hasText: OFF_ISSUE_PERSON })
      .first();
    await row.click();
    await expect(field).toHaveValue(new RegExp(`dispatch://person/${OFF_ISSUE_PERSON}\\)`));
    const picked = await field.inputValue();
    await field.pressSequentially("next");
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(picked);
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(typed);
  });
}

// A pick wrote the composer's text from script, which the browser's undo cannot take back.
// SLOW(>=2s): opens the session's live view, types a command's start, picks it and undoes the pick.
test("agent live composer: a picked command is an undo step of its own", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  await publishAgentStreamFrame(
    SESSION.session_id,
    {
      frames: [
        {
          commands: [{ description: "Compact the context", name: "compact", source: "builtin" }],
          kind: "commands",
          seq: 1,
          v: 1,
        },
      ],
      session_id: SESSION.session_id,
      v: 1,
    },
    "replay"
  );
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const field = liveComposer(page);
  await expect(field).toBeVisible();
  await field.pressSequentially("/com");
  const list = page.getByRole("listbox", { name: "Slash commands" });
  await list.getByRole("option", { name: /^\/compact/ }).click();
  await expect(field).toHaveValue("/compact ");
  const edited = await reading(field);
  await field.press("ControlOrMeta+z");
  const plain = await plainEdit(browser, "/com", { end: 4, start: 0, text: "/compact " });
  expect([edited, await reading(field)]).toEqual(plain);
});

// A mode pick dropped the typed `/name` from script, which the browser's undo cannot take back.
// SLOW(>=2s): opens the session's live view, types a mode's start, picks it with Enter and undoes.
test("agent live composer: a picked delivery mode is an undo step of its own", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  await page.goto(`/agents/${SESSION.session_id}/live`);
  const field = liveComposer(page);
  await expect(field).toBeVisible();
  const mode = page.getByRole("combobox", { name: "Delivery mode" });
  await expect(mode).toHaveValue("steer");
  await field.pressSequentially("/bt");
  const list = page.getByRole("listbox", { name: "Slash commands" });
  await expect(list.getByRole("option")).toHaveText([/^BTW/]);
  await field.press("Enter");
  await expect(mode).toHaveValue("btw");
  await expect(field).toHaveValue("");
  const edited = await reading(field);
  await field.press("ControlOrMeta+z");
  const plain = await plainEdit(browser, "/bt", { end: 3, start: 0, text: "" });
  expect([edited, await reading(field)]).toEqual(plain);
});

for (const box of ["comment", "agent live composer", "ask answer", "ask reply"] as const) {
  // Native insertText, historyUndo and React's recognition of that undo differ by engine.
  // SLOW(>=2s): uploads to a real draft, compares native undo, then loads the saved draft again.
  test(`${box}: focused attachment undo survives reload @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const world = await seedWritingBoxes();
    if (box === "ask reply") {
      await answerAsk(world.ask, { expected_edited_at: null, selected: ["Ship"] });
    }
    const open = async () => {
      if (box === "agent live composer") {
        await page.goto(`/agents/${SESSION.session_id}/live`);
        return liveComposer(page);
      }
      if (box === "ask answer") {
        await page.goto("/");
        return (await askCard(page, world.ask)).locator("[data-ask-answer]");
      }
      await page.goto(`/issues/${world.host}/conversation`);
      if (box === "comment") return commentBox(page);
      const turn = page.locator(`[data-turn="ask:${world.ask}"]`);
      await turn.getByRole("button", { exact: true, name: "Write a reply" }).click();
      return turn.getByRole("textbox", { exact: true, name: "Reply" });
    };
    const field = await open();
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    const typed = "See these notes.";
    await field.pressSequentially(typed);
    const path =
      box === "agent live composer"
        ? `/api/v1/agents/${SESSION.session_id}/artifacts`
        : `/api/v1/issues/${world.host}/artifacts`;
    const held = await holdPosts(page, `**${path}`);
    // An agent's conversation refuses a Markdown document (`agentOwnsFilesOnly`) and takes a
    // picture, so the live composer uploads one, as the comment box does.
    const picture = box === "comment" || box === "agent live composer";
    const name = picture ? "undo-shot.png" : "undo-notes.md";
    const owner = box === "agent live composer" ? `agent/${SESSION.session_id}` : world.host;
    const reference = `dispatch://${owner}/artifact/${picture ? "undo-shot-png" : "undo-notes-md"}`;
    const added = picture ? `![${name}](${reference}@v1)` : reference;
    // The held upload lays a float over the Inbox's reading pane, so its scroller takes room and
    // gives it back; in Firefox an `::after` that came or went with that room dropped the undo.
    const pane = box === "ask answer" ? page.getByTestId("inbox-pane-scroller") : undefined;
    const spacer = () =>
      pane?.evaluate((scroller) => getComputedStyle(scroller, "::after").content) ?? "";
    const before = await spacer();
    try {
      if (picture) await pastePicture(field, name);
      else await pasteFile(field, name, "Notes for the review.\n");
      await expect.poll(held.posts).toBe(1);
      await expect(field).toBeFocused();
      if (pane !== undefined) {
        await expect(pane).toHaveAttribute(MARK_ATTRIBUTE);
        expect(await spacer()).toBe(before);
      }
      // A native append undoes to its insertion point, not this earlier caret.
      await field.evaluate((node) => {
        if (!(node instanceof HTMLTextAreaElement)) throw new Error("Not a textarea");
        node.setSelectionRange(2, 2);
      });
      held.release();
      await expect(field).toHaveValue(`${typed} ${added}`);
      if (pane !== undefined) {
        // Undo runs only after the pane gave its room back, the pass that dropped it at `main`.
        await expect(pane).not.toHaveAttribute(MARK_ATTRIBUTE);
        expect(await spacer()).toBe(before);
      }
      const edited = await reading(field);
      await field.press("ControlOrMeta+z");
      const undone = await reading(field);
      expect(undone.value).toBe(typed);
      const plain = await plainEdit(browser, typed, {
        end: typed.length,
        start: typed.length,
        text: ` ${added}`,
      });
      expect([edited, undone]).toEqual(plain);
      // This loads the actual saved draft, not a textarea whose DOM alone undid the append.
      await expect(await open()).toHaveValue(typed);
    } finally {
      held.release();
    }
  });
}

for (const focus of ["another control", "none"] as const) {
  // A background append must not enter another control's native history in any engine.
  // SLOW(>=2s): holds a real upload while focus leaves its box, then reloads its saved draft.
  test(`attachment: ${focus} keeps focus and undo @webkit @firefox`, async ({ page }) => {
    await seedWritingBoxes();
    await page.goto(`/agents/${SESSION.session_id}/live`);
    const field = liveComposer(page);
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    const held = await holdPosts(page, `**/api/v1/agents/${SESSION.session_id}/artifacts`);
    try {
      await field.focus();
      // A picture, since an agent's conversation refuses a Markdown document.
      await pastePicture(field, "background.png");
      await expect.poll(held.posts).toBe(1);
      const mode = page.getByRole("combobox", { name: "Delivery mode" });
      const modeBefore = await mode.inputValue();
      if (focus === "another control") await mode.focus();
      else await field.blur();
      const before = await page.evaluateHandle(() => {
        const snapshot = { active: document.activeElement, events: [] as string[] };
        const record = (event: Event) => snapshot.events.push(event.type);
        document.addEventListener("focusin", record);
        document.addEventListener("focusout", record);
        return snapshot;
      });
      held.release();
      const stored = `dispatch://agent/${SESSION.session_id}/artifact/background-png@v1`;
      const reference = `![background.png](${stored})`;
      await expect(field).toHaveValue(reference);
      expect(
        await before.evaluate((snapshot) => ({
          events: snapshot.events,
          sameFocus: snapshot.active === document.activeElement,
        }))
      ).toEqual({ events: [], sameFocus: true });
      await expect(mode).toHaveValue(modeBefore);
      await before.dispose();
      await field.focus();
      await field.press("ControlOrMeta+z");
      // With no typed run before the background append, main's state write is no undo step.
      await expect(field).toHaveValue(reference);
      await page.reload();
      await expect(field).toHaveValue(reference);
    } finally {
      held.release();
    }
  });
}
