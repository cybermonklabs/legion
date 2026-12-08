/** @stack real
 *  Another session closes and reopens the issue through the server, and the live feed draws the
 *  ask's answer form again. */
import { createAsk, createIssue, createProject, patchIssue } from "./api";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { expect, test } from "./test";
import { asUser } from "./users";

const QUESTION_DRAFT = "Can we try the smaller batch first?";

// SLOW(>=2s): keep a question-shaped choice across another session's close and reopen of its issue.
test("tester probe reopening an ask after an unrelated live focus loss leaves focus on the body and scrolls nothing", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "QRMT", name: "Ask back remount probe" });
  const issue = await createIssue({
    assignee: "alice",
    project: "QRMT",
    title: "The question choice survives an external close",
  });
  const ask = await createAsk(
    issue.key,
    { question: "Describe the batch size." },
    {
      actor: { id: "tester-question-choice-asker", kind: "session" },
      as: "agent",
    }
  );
  expect(ask).toMatchObject({ state: "open", waiting_on_person: "alice" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`/issues/${issue.key}/conversation`);
    const conversation = page.getByRole("tabpanel", { name: "Conversation", exact: true });
    await expect(conversation).toBeVisible();
    const turn = conversation.locator(`[data-turn="ask:${ask.id}"]`);
    await expect(turn).toContainText("Describe the batch size.");
    const answer = turn.locator("[data-ask-answer]");
    await expect(answer).toBeVisible();
    await answer.fill(QUESTION_DRAFT);
    await expect(answer).toBeFocused();
    await expect(answer).toHaveValue(QUESTION_DRAFT);
    await page.keyboard.press("ControlOrMeta+Enter");
    const askBack = turn.getByRole("button", { name: "Ask back instead", exact: true });
    await expect(
      turn.getByRole("group", { name: "Your answer reads as a question", exact: true })
    ).toBeVisible();
    await expect(askBack).toBeVisible();
    await expect(askBack).toBeFocused();

    // The reader has left the ask before the close. That close removes this unrelated control.
    const editTitle = page
      .getByTestId("issue-header")
      .getByRole("button", { name: "Edit title", exact: true });
    await expect(editTitle).toBeVisible();
    await editTitle.focus();
    await expect(editTitle).toBeFocused();
    await page.keyboard.press("Tab");
    await page.keyboard.press("Shift+Tab");
    await expect(
      editTitle,
      "the reader's Tab sequence did not return to the title control"
    ).toBeFocused();
    await nextFrames(page);
    await page.evaluate(() => {
      const moves: string[] = [];
      Object.assign(window, { __testerAskBackRemountMoves: moves });
      document.addEventListener(
        "focusin",
        (event) => {
          const at = event.target;
          if (at instanceof HTMLElement) {
            moves.push(
              `${at.tagName}#${at.id} ${at.getAttribute("aria-label") ?? at.textContent?.trim().slice(0, 80) ?? ""}`
            );
          }
        },
        { capture: true }
      );
    });
    await patchIssue(issue.key, { status: "done" }, { login: "bob" });
    await expect(
      page.getByTestId("issue-header").getByRole("button", { name: "Reopen issue", exact: true })
    ).toBeVisible();
    await expect(editTitle, "the close did not remove the reader's title control").toHaveCount(0);
    await expect(turn.getByTestId("ask-resolution-badge")).toHaveText("Withdrawn");
    await expect(answer).toHaveCount(0);
    await expect
      .poll(() => page.evaluate(() => document.activeElement === document.body), {
        message: "the unrelated control's live removal did not leave focus on the body",
      })
      .toBe(true);
    await nextFrames(page);
    expect(await page.evaluate(() => document.activeElement === document.body)).toBe(true);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    // No reader press follows the loss. The same AskCard's form state survives its record.
    await patchIssue(issue.key, { status: "backlog" }, { login: "bob" });
    await expect(editTitle, "the live reopen did not reach the page").toBeVisible();
    await expect(turn.getByTestId("ask-resolution-badge")).toHaveCount(0);
    await expect(answer).toBeVisible();
    await expect(answer).toHaveValue(QUESTION_DRAFT);
    await nextFrames(page);
    const observed = await page.evaluate(() => {
      if (
        !("__testerAskBackRemountMoves" in window) ||
        !Array.isArray(window.__testerAskBackRemountMoves)
      ) {
        throw new Error("the probe did not install its focus recorder");
      }
      return {
        focused: `${document.activeElement?.tagName}#${document.activeElement?.id} ${document.activeElement?.textContent?.trim().slice(0, 80) ?? ""}`,
        moves: window.__testerAskBackRemountMoves,
        window: [window.scrollX, window.scrollY],
      };
    });
    console.log("TESTER-ASKBACK-REMOUNT " + testInfo.project.name + " " + JSON.stringify(observed));
    await expectStillOnBody(
      page,
      offsets,
      before,
      "another session reopened the ask after the reader's unrelated loss"
    );
  } finally {
    await alice.close();
  }
});
