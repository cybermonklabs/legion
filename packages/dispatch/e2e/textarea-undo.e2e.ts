/** @stack real a run of typing in a Dispatch box comes back in one step of the browser's own
 *  undo, as in a plain textarea in the same browser, also while a list beside the box changes,
 *  closes or opens again: the reference and slash lists it types through, and who its mentions
 *  name. A picked reference, slash command, focused attachment append or Quote reply is a step
 *  of its own, and undo updates the saved draft. An attachment that arrives without focus leaves
 *  focus and native history alone. */
import { CLEARANCE_PROPERTY, MARK_ATTRIBUTE } from "../web/src/hooks/useFootInset";
import {
  answerAsk,
  createComment,
  createMessage,
  publishAgentStreamFrame,
  requestApproval,
} from "./api";
import { selectWords } from "./ask-card";
import { routeFloats, seedRefusedMove, updateBanner } from "./foot-floats";
import { askCard, inboxPane } from "./inbox-pane";
import { seedAskThread } from "./inbox-threads";
import { composerField } from "./issue-page-l";
import { withIssuePage } from "./issue-page-option";
import { pickerRows, refPicker } from "./ref-picker";
import { holdPosts, pasteFile, pastePicture } from "./sends";
import { type Browser, expect, type Locator, type Page, test } from "./test";
import {
  DOOR_ROWS,
  OFF_ISSUE_PERSON,
  QUERY,
  SESSION,
  SESSION_MENTION,
  seedWritingBoxes,
} from "./writing-boxes";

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

/** One step of a row that types through a list: its edit, then what the row waits for the page
 *  to show before the next step. */
interface ListStep {
  /** How the step makes its edit: `keys` typed a key at a time (the default), pressed as one key
   *  (`press`), or written over the whole box as one edit (`fill`). */
  readonly by?: "fill" | "press";
  readonly keys: string;
  readonly until?: () => Promise<void>;
}

/** Makes `step`'s edit in `field`, as both boxes of a row make it. */
async function makeStep(field: Locator, { by, keys }: ListStep): Promise<void> {
  if (by === "press") await field.press(keys);
  else if (by === "fill") await field.fill(keys);
  else await field.pressSequentially(keys);
}

/** Opens `box` on its page in the shared world, empty. */
async function listBox(page: Page, box: "comment" | "agent live composer"): Promise<Locator> {
  const world = await seedWritingBoxes();
  await page.goto(
    box === "comment" ? `/issues/${world.host}/conversation` : `/agents/${SESSION.session_id}/live`
  );
  const field = box === "comment" ? commentBox(page) : liveComposer(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  return field;
}

/** Types `steps` into `field`, each step's keys then its wait, and undoes once: the box read after
 *  the typing and after the undo, and how long each step's wait took. */
async function typeThroughList(
  field: Locator,
  steps: readonly ListStep[]
): Promise<{ readonly pauses: readonly number[]; readonly readings: readonly Reading[] }> {
  await field.focus();
  const pauses: number[] = [];
  for (const step of steps) {
    await makeStep(field, step);
    const started = Date.now();
    await step.until?.();
    pauses.push(Date.now() - started);
  }
  const typed = await reading(field);
  await field.press("ControlOrMeta+z");
  return { pauses, readings: [typed, await reading(field)] };
}

/** The same steps in a plain textarea, on a page no script touches, in the same browser: each
 *  step's keys, then the pause its wait took in Dispatch, then one undo, the box read after the
 *  typing and after the undo. */
async function plainThroughList(
  browser: Browser,
  steps: readonly ListStep[],
  pauses: readonly number[]
): Promise<Reading[]> {
  const context = await browser.newContext();
  try {
    const page = await context.newPage();
    await page.setContent('<!doctype html><textarea id="plain"></textarea>');
    const field = page.locator("#plain");
    await field.focus();
    for (const [index, step] of steps.entries()) {
      await makeStep(field, step);
      // The plain box waits as long as Dispatch's list took to change after the same keys, so the
      // two boxes get the same keys and the same pauses, whatever an engine makes of a pause.
      await page.waitForTimeout(pauses[index] ?? 0);
    }
    const typed = await reading(field);
    await field.press("ControlOrMeta+z");
    return [typed, await reading(field)];
  } finally {
    await context.close();
  }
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
  for (const door of ["[[", "@", "#"] as const) {
    // A key that filtered the list's last row out took the row off the page and drew the note in
    // its place, and Chromium ended the run of typing at that key.
    // SLOW(>=2s): opens the box's page, types until its list empties, and undoes once.
    test(`${box}: a typed run through a ${door} list that empties is one undo step @webkit @firefox`, async ({
      browser,
      page,
    }) => {
      const field = await listBox(page, box);
      const list = refPicker(page);
      const steps: ListStep[] = [
        {
          keys: `${door}${QUERY}`,
          until: () => expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS[door]),
        },
        { by: "press", keys: "End" },
        {
          keys: "Z",
          until: async () => {
            await expect(list.getByRole("option")).toHaveCount(0);
            await expect(list.getByTestId("ref-picker-empty")).toBeVisible();
          },
        },
        { keys: "e" },
      ];
      const run = await typeThroughList(field, steps);
      expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
    });
  }

  // A list that closed took its rows and notes off the page, and Chromium ended the run of typing
  // at the key that closed it.
  // SLOW(>=2s): opens the box's page, types until its list closes and opens, and undoes once.
  test(`${box}: a typed run through a list that closes and opens again is one undo step @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const field = await listBox(page, box);
    const list = refPicker(page);
    const steps: ListStep[] = [
      {
        keys: `@${QUERY}`,
        until: () => expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["@"]),
      },
      { by: "press", keys: "End" },
      // `@` keeps a space in its query, and the list shuts once nothing it lists matches it.
      { keys: " q", until: () => expect(list).toHaveCount(0) },
      {
        keys: ` #${QUERY}`,
        until: () => expect.poll(() => pickerRows(list)).toEqual(DOOR_ROWS["#"]),
      },
    ];
    const run = await typeThroughList(field, steps);
    expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
  });
}

// A key that narrowed the `/` list took a command's row off the page, and the key that closed it
// took the list, and Chromium ended the run of typing at each.
// SLOW(>=2s): opens the live view with two commands, types until its list closes, and undoes.
test("agent live composer: a typed run through the / list as it narrows and closes is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  await seedWritingBoxes();
  await publishAgentStreamFrame(
    SESSION.session_id,
    {
      frames: [
        {
          commands: [
            { description: "Compact the context", name: "compact", source: "builtin" },
            { description: "Commit the staged changes", name: "commit", source: "builtin" },
          ],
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
  await expect(field).toHaveValue("");
  const list = page.getByRole("listbox", { name: "Slash commands" });
  const steps: ListStep[] = [
    {
      keys: "/com",
      until: () => expect(list.getByRole("option")).toHaveText([/^\/compact/, /^\/commit/]),
    },
    { by: "press", keys: "End" },
    { keys: "p", until: () => expect(list.getByRole("option")).toHaveText([/^\/compact/]) },
    { keys: "Q", until: () => expect(list).toHaveCount(0) },
    { keys: "e" },
  ];
  const run = await typeThroughList(field, steps);
  expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
});

// Removing the last written mention took its target list off the page and split the native
// replacement group between the deletion and the next typed key.
// SLOW(>=2s): opens the issue's Conversation, replaces a written mention and undoes once.
test("comment: a typed run that replaces a written mention is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const field = await listBox(page, "comment");
  const targets = page
    .getByRole("form", { name: "Comment composer" })
    .getByRole("list", { name: "Mention targets" });
  const steps: ListStep[] = [
    {
      by: "fill",
      keys: `Ask ${SESSION_MENTION}`,
      until: () => expect(targets.getByRole("listitem")).toHaveCount(1),
    },
    { by: "press", keys: "ControlOrMeta+a" },
    { by: "press", keys: "Backspace", until: () => expect(targets).toHaveCount(0) },
    { keys: "x" },
  ];
  const run = await typeThroughList(field, steps);
  expect(run.readings).toEqual(await plainThroughList(browser, steps, run.pauses));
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

/** What a quote row types before it quotes: words, then the white space the quote writes over. */
const BEFORE_QUOTE = "Ship it.  ";

/** A box Quote reply writes into, as a row reaches it. The quote is of `words`, the first text
 *  under `source` that holds them, and makes `edit` of BEFORE_QUOTE (`quoteEdit`): a blank line
 *  over the white space the typed words end with, then the quote and a blank line. */
interface QuoteBox {
  readonly edit: { readonly end: number; readonly start: number; readonly text: string };
  /** Draws the box on its page, after a reload too. */
  readonly open: () => Promise<Locator>;
  readonly source: Locator;
  /** The control that puts the box away with its draft kept, and opens it, where one does. */
  readonly toggle?: Locator;
  readonly words: string;
}

/** Seeds the world `box` is drawn in, and says how a row reaches the box and what it quotes. */
async function quoteBox(
  page: Page,
  box: "comment reply" | "ask reply" | "message reply" | "ask answer"
): Promise<QuoteBox> {
  const world = await seedWritingBoxes();
  // A box that holds a draft makes the page ask before it is left, and each row reloads it.
  page.on("dialog", (dialog) => void dialog.accept());
  const conversation = `/issues/${world.host}/conversation`;
  let reached: Omit<QuoteBox, "edit">;
  if (box === "comment reply") {
    const turn = page.locator(`[data-turn="comment:${world.comment}"]`);
    reached = {
      open: async () => {
        await page.goto(conversation);
        await turn.getByRole("button", { exact: true, name: "Expand thread" }).click();
        return turn.getByRole("textbox", { exact: true, name: "Reply" });
      },
      source: turn,
      words: "A thread to answer.",
    };
  } else if (box === "ask reply") {
    const words = "Hold it a day.";
    const ask = await seedAskThread(world.host, "Which build ships first?", words);
    const turn = page.locator(`[data-turn="ask:${ask}"]`);
    const toggle = turn.getByRole("button", { exact: true, name: "Write a reply" });
    reached = {
      open: async () => {
        await page.goto(conversation);
        await toggle.click();
        return turn.getByRole("textbox", { exact: true, name: "Reply" });
      },
      source: turn.locator("[data-ask-thread]"),
      toggle,
      words,
    };
  } else if (box === "message reply") {
    await withIssuePage(page.context(), "alice");
    const record = page.locator(`[data-thread-record="${world.message}"]`);
    reached = {
      open: async () => {
        await page.goto(`/issues/${world.host}/threads/${world.message}`);
        return record.locator('[data-thread-box="foot"] textarea');
      },
      source: record,
      words: "The session answers it.",
    };
  } else {
    reached = {
      open: async () => {
        await page.goto("/");
        return (await askCard(page, world.ask)).locator("[data-ask-answer]");
      },
      source: inboxPane(page).getByTestId(`ask-${world.ask}`).locator("[data-ask-question]"),
      words: "Which way does it go?",
    };
  }
  const start = BEFORE_QUOTE.trimEnd().length;
  const text = `\n\n> ${reached.words}\n\n`;
  return { ...reached, edit: { end: BEFORE_QUOTE.length, start, text } };
}

/** Quotes `words`, the first text under `source` that holds them, with `q`, the focus off every
 *  field as a reader's selection leaves it, and reads `field` once it holds `value` and the
 *  focus. */
async function quoteWords(
  page: Page,
  { source, words }: { readonly source: Locator; readonly words: string },
  field: Locator,
  value: string
): Promise<Reading> {
  await page.evaluate(() => {
    const active = document.activeElement;
    if (active instanceof HTMLElement) active.blur();
  });
  await selectWords(source, words);
  await expect(page.locator("[data-selection-bar]")).toBeVisible();
  await page.keyboard.press("q");
  await expect(field).toHaveValue(value);
  await expect(field).toBeFocused();
  return reading(field);
}

for (const box of ["comment reply", "ask reply", "message reply", "ask answer"] as const) {
  // Native insertText, historyUndo and React's recognition of that undo differ by engine.
  // SLOW(>=2s): quotes twice into a real box, compares native undo, then loads its saved draft.
  test(`${box}: a quote after typed words is an undo step of its own @webkit @firefox`, async ({
    browser,
    page,
  }) => {
    const target = await quoteBox(page, box);
    const plain = await plainEdit(browser, BEFORE_QUOTE, target.edit);
    const quoted = BEFORE_QUOTE.trimEnd() + target.edit.text;
    const field = await target.open();
    await expect(field).toBeVisible();
    await expect(field).toHaveValue("");
    await field.pressSequentially(BEFORE_QUOTE);
    const edited = await quoteWords(page, target, field, quoted);
    // A key typed after the quote is a step of its own.
    await field.pressSequentially("Z");
    await field.press("ControlOrMeta+z");
    await expect(field).toHaveValue(quoted);
    await field.press("ControlOrMeta+z");
    expect([edited, await reading(field)]).toEqual(plain);
    // The words typed before the quote are still in the box's history.
    await field.press("ControlOrMeta+z");
    const earlier = await field.inputValue();
    expect(earlier.length).toBeLessThan(BEFORE_QUOTE.length);
    expect(BEFORE_QUOTE.slice(0, earlier.length)).toBe(earlier);
    // An undo that follows the quote straight away reaches the saved draft, not the box alone.
    await field.fill("");
    await field.pressSequentially(BEFORE_QUOTE);
    const again = await quoteWords(page, target, field, quoted);
    await field.press("ControlOrMeta+z");
    expect([again, await reading(field)]).toEqual(plain);
    await expect(await target.open()).toHaveValue(BEFORE_QUOTE);
  });
}

// Native insertText, historyUndo and React's recognition of that undo differ by engine.
// SLOW(>=2s): puts a typed reply away, opens its box with a quote, undoes, then loads the draft.
test("ask reply: a quote that opens the box is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const target = await quoteBox(page, "ask reply");
  const plain = await plainEdit(browser, BEFORE_QUOTE, target.edit);
  const field = await target.open();
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  await field.pressSequentially(BEFORE_QUOTE);
  await target.toggle?.click();
  await expect(field).toHaveCount(0);
  const edited = await quoteWords(page, target, field, BEFORE_QUOTE.trimEnd() + target.edit.text);
  await field.press("ControlOrMeta+z");
  expect([edited, await reading(field)]).toEqual(plain);
  await expect(await target.open()).toHaveValue(BEFORE_QUOTE);
});

// Native insertText, historyUndo and React's recognition of that undo differ by engine.
// SLOW(>=2s): replies to a session's comment on the Conversation tab, quotes it, then undoes.
test("comment: a quote after a reply's prefilled mention is one undo step @webkit @firefox", async ({
  browser,
  page,
}) => {
  const world = await seedWritingBoxes();
  const agent = {
    actor: { id: SESSION.session_id, kind: "session" as const },
    as: "agent" as const,
  };
  const words = "Ready to ship.";
  await createComment(world.host, { body: words }, agent);
  // The reply's mention names the session by its live title, which the agents list brings after
  // the turns render, and a collapsed comment card shows no author. The session's message heads
  // its turn with that title from the same render the Reply button reads, so the press waits.
  await createMessage(world.host, { body: "Build is green." }, agent);
  await page.goto(`/issues/${world.host}/conversation`);
  const field = commentBox(page);
  await expect(field).toBeVisible();
  await expect(field).toHaveValue("");
  const turns = page.getByRole("list", { name: "Conversation turns" }).locator(":scope > li");
  const message = turns.filter({ has: page.getByText("Build is green.", { exact: true }) });
  await expect(message).toContainText(SESSION.title);
  const source = turns.filter({ has: page.getByText(words, { exact: true }) });
  // Reply on a session's comment starts the docked composer's reply with the session's mention
  // (`replyPrefill`), and opens the card, whose own reply box stands down for that composer: a
  // quote of the comment's words then goes to the docked composer, after the mention.
  await source.getByRole("button", { name: "Reply" }).click();
  const prefill = `${SESSION_MENTION} `;
  await expect(field).toHaveValue(prefill);
  await expect(source.getByRole("button", { exact: true, name: "Collapse thread" })).toBeVisible();
  const text = `\n\n> ${words}\n\n`;
  const edited = await quoteWords(page, { source, words }, field, SESSION_MENTION + text);
  await field.press("ControlOrMeta+z");
  const undone = await reading(field);
  const plain = await plainEdit(browser, prefill, {
    end: prefill.length,
    start: SESSION_MENTION.length,
    text,
  });
  expect([edited, undone]).toEqual(plain);
});
