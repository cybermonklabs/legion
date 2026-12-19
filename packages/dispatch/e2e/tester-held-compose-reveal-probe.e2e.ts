/** @stack real
 *  The server refuses a suggestion on a closed issue, a reload restores the refused compose, and
 *  another session reopens the issue through the live feed. */
import { createIssue, createProject, patchIssue } from "./api";
import {
  barAction,
  composer,
  connectedDot,
  documentEditor,
  openSpec,
  selectEditorText,
} from "./editor";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { issueLandingWithout } from "./landing";
import { holdPosts } from "./sends";
import { expect, test } from "./test";
import { asUser } from "./users";

const SPEC = "The quick brown fox";
const REASON = "Keep this suggestion for the next review.";

// SLOW(>=2s): create a real refused margin send, reload it with its comments read held, then apply a live focus loss.
test("tester probe revealing a held margin compose after an unrelated live focus loss leaves focus on the body and scrolls nothing", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "HCRV", name: "Held compose reveal probe" });
  const issue = await createIssue({
    project: "HCRV",
    spec: SPEC,
    title: "A held compose whose arrival is late",
  });
  const alice = await asUser(browser, "alice");
  const releaseComments = Promise.withResolvers<void>();
  let releaseSend: (() => void) | undefined;
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ width: 1440, height: 900 });
    await openSpec(page, issue.key, SPEC);
    await expect(documentEditor(page)).toContainText(SPEC);
    const send = await holdPosts(page, `**/api/v1/issues/${issue.key}/comments`);
    releaseSend = send.release;
    await selectEditorText(page, "brown");
    await barAction(page, "Suggest");
    const original = composer(page);
    await expect(original).toBeVisible();
    await expect(original.locator("blockquote")).toHaveText("brown");
    await original.getByLabel("Replacement", { exact: true }).fill("red");
    await original.getByLabel("Reason", { exact: true }).fill(REASON);
    await expect(original.getByLabel("Reason", { exact: true })).toBeFocused();
    await original.getByRole("button", { name: "Send", exact: true }).click();
    await expect(original.getByLabel("Replacement", { exact: true })).toBeDisabled();
    await expect.poll(send.posts, { message: "no suggestion POST was held" }).toBeGreaterThan(0);

    // A real server refusal, not a synthetic write response: a closed issue refuses suggestions.
    await patchIssue(issue.key, { status: "done" }, { login: "bob" });
    const header = page.getByTestId("issue-header");
    await expect(header.getByRole("button", { name: "Reopen issue", exact: true })).toBeVisible();
    const refused = page.waitForResponse(
      (response) =>
        response.request().method() === "POST" &&
        new URL(response.url()).pathname === `/api/v1/issues/${issue.key}/comments` &&
        response.status() === 409
    );
    send.release();
    expect((await refused).status()).toBe(409);
    await send.settled();
    await expect(
      original.getByText("Couldn't send — issue is closed", { exact: true })
    ).toBeVisible();
    await expect(original.getByLabel("Replacement", { exact: true })).toHaveValue("red");
    await expect(original.getByLabel("Reason", { exact: true })).toHaveValue(REASON);
    await expect(original.getByLabel("Reason", { exact: true })).toBeEnabled();

    // On a cold load below the column width, the kept composer mounts out of sight. Arrival
    // waits for this read before revealCompose opens its sheet and makes autoFocus true.
    await page.setViewportSize({ width: 1100, height: 900 });
    // The restored compose waits for the comments route held below, not a landing seed.
    await issueLandingWithout(page, "comments");
    let heldReads = 0;
    let continuedReads = 0;
    let commentsReleased = false;
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${issue.key}/comments`,
      async (route) => {
        if (route.request().method() !== "GET") return route.fallback();
        heldReads += 1;
        await releaseComments.promise;
        await route.continue();
        continuedReads += 1;
      }
    );
    await page.reload();
    await expect
      .poll(() => heldReads, { message: "the reload issued no held comments read" })
      .toBeGreaterThan(0);
    expect(continuedReads, "the comments read escaped its hold").toBe(0);
    expect(commentsReleased).toBe(false);
    await expect(connectedDot(page)).toHaveText("connected");
    const sheet = page.getByTestId("margin-sheet");
    await expect(sheet).toHaveAttribute("data-expanded", "false");
    const restored = sheet.locator('form[aria-label="Comment composer"]');
    await expect(restored, "the refused compose was not restored after reload").toHaveCount(1);
    await expect(restored).toBeHidden();
    await expect(restored.getByLabel("Replacement", { exact: true })).toHaveValue("red");
    await expect(restored.getByLabel("Reason", { exact: true })).toHaveValue(REASON);
    const items = sheet.locator('section[aria-label="Margin review items"]');
    await expect(items).toHaveCount(1);
    await expect(items).toHaveAttribute("aria-busy", "true");

    // The reader's first act is outside the held compose. Another session then removes the
    // focused Reopen control by reopening the issue; no press of this reader causes that loss.
    const reopen = header.getByRole("button", { name: "Reopen issue", exact: true });
    await expect(reopen).toBeVisible();
    await reopen.focus();
    await expect(reopen).toBeFocused();
    await page.keyboard.press("Tab");
    await page.keyboard.press("Shift+Tab");
    await expect(reopen, "the reader's Tab sequence did not return to Reopen").toBeFocused();
    await page.evaluate(() => {
      const moves: string[] = [];
      Object.assign(window, { __testerHeldComposeRevealMoves: moves });
      document.addEventListener(
        "focusin",
        (event) => {
          const at = event.target;
          if (at instanceof HTMLElement) {
            moves.push(`${at.tagName}#${at.id} ${at.getAttribute("aria-label") ?? ""}`);
          }
        },
        { capture: true }
      );
    });
    await patchIssue(issue.key, { status: "backlog" }, { login: "bob" });
    await expect(reopen, "the live reopen did not remove the reader's control").toHaveCount(0);
    await expect(header.getByRole("button", { name: "Edit title", exact: true })).toBeVisible();
    await expect
      .poll(() => page.evaluate(() => document.activeElement === document.body), {
        message: "the unrelated live removal did not leave focus on the body",
      })
      .toBe(true);
    await nextFrames(page);
    expect(await page.evaluate(() => document.activeElement === document.body)).toBe(true);
    await expect(sheet).toHaveAttribute("data-expanded", "false");
    await expect(items).toHaveAttribute("aria-busy", "true");
    expect(heldReads).toBeGreaterThan(0);
    expect(continuedReads, "the read finished before the focus loss").toBe(0);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    const comments = page.waitForResponse(
      (response) =>
        response.request().method() === "GET" &&
        new URL(response.url()).pathname === `/api/v1/issues/${issue.key}/comments` &&
        response.ok()
    );
    commentsReleased = true;
    releaseComments.resolve();
    expect((await comments).ok(), "the held comments read did not succeed").toBe(true);
    await expect.poll(() => continuedReads).toBeGreaterThan(0);
    await expect(items, "the margin did not finish its held arrival").not.toHaveAttribute(
      "aria-busy",
      "true"
    );
    await expect(restored).toHaveCount(1);
    await expect(restored.getByLabel("Reason", { exact: true })).toHaveValue(REASON);
    await nextFrames(page);
    const observed = await page.evaluate(() => {
      if (
        !("__testerHeldComposeRevealMoves" in window) ||
        !Array.isArray(window.__testerHeldComposeRevealMoves)
      ) {
        throw new Error("the probe did not install its focus recorder");
      }
      return {
        focused: `${document.activeElement?.tagName}#${document.activeElement?.id} ${document.activeElement?.getAttribute("aria-label") ?? ""}`,
        moves: window.__testerHeldComposeRevealMoves,
        expanded: document
          .querySelector('[data-testid="margin-sheet"]')
          ?.getAttribute("data-expanded"),
        window: [window.scrollX, window.scrollY],
      };
    });
    console.log(
      "TESTER-HELD-COMPOSE-REVEAL " +
        testInfo.project.name +
        " " +
        JSON.stringify({ ...observed, heldReads, continuedReads })
    );
    await expectStillOnBody(
      page,
      offsets,
      before,
      "the held compose's comments arrived after an unrelated live loss"
    );
  } finally {
    releaseSend?.();
    releaseComments.resolve();
    await alice.close();
  }
});
