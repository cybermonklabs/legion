/** @stack real
 *  Another session withdraws the ask through the server, and the live feed removes its answer
 *  form from Dashboard. */
import { createAsk, createIssue, createProject, resolveAsk } from "./api";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import { expect, test } from "./test";
import { asUser } from "./users";

const asker = {
  actor: { id: "tester-dashboard-asker", kind: "session" as const },
  as: "agent" as const,
};

// SLOW(>=2s): read Dashboard, then wait for another session's withdrawal to remove its answer form.
test("tester probe withdrawing a focused Dashboard answer leaves focus on the body and scrolls nothing", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "DHOF", name: "Dashboard handoff probe" });
  const issue = await createIssue({
    assignee: "alice",
    project: "DHOF",
    title: "A Dashboard answer removed elsewhere",
  });
  const spare = await createAsk(issue.key, { question: "The other question stays open." }, asker);
  const target = await createAsk(issue.key, { question: "Describe the lease format." }, asker);
  expect(target).toMatchObject({ state: "open", waiting_on_person: "alice" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto(`/issues/${issue.key}/dashboard`);
    const dashboard = page.getByRole("tabpanel", { name: "Dashboard", exact: true });
    await expect(dashboard).toBeVisible();
    const item = dashboard.getByTestId(`dashboard-item-question-${target.id}`);
    const other = dashboard.getByTestId(`dashboard-item-question-${spare.id}`);
    await expect(item).toContainText("Describe the lease format.");
    await expect(other).toBeVisible();
    const answer = item.locator("[data-ask-answer]");
    await expect(answer).toBeVisible();
    await answer.fill("The reader has not sent this draft.");
    await expect(answer).toBeFocused();
    await expect(answer).toHaveValue("The reader has not sent this draft.");
    const destination = await answer.evaluate((field) => {
      const form = field.closest("form");
      if (form === null) throw new Error("the answer field has no form");
      // The hand-off looks past the ask body, which takes the card-in-hand focus itself.
      const card = form.closest("[data-ask-card]") ?? form.closest("[data-ask-body]") ?? form;
      const stop = card.parentElement?.closest("[tabindex]");
      return { tag: stop?.tagName, id: stop?.id };
    });
    expect(destination, "the probe did not reach Dashboard's main-element handoff").toEqual({
      tag: "MAIN",
      id: "main-content",
    });
    await nextFrames(page);
    await expect(answer).toBeFocused();
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    await page.evaluate(() => {
      const moves: string[] = [];
      Object.assign(window, { __testerDashboardHandoffMoves: moves });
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

    const withdrawn = await resolveAsk(
      target.id,
      {
        kind: "retracted",
        reason: "The asker withdrew this question in another session.",
      },
      asker
    );
    expect(withdrawn).toMatchObject({ state: "resolved", resolution: { kind: "retracted" } });
    await expect(item, "the live withdrawal did not remove the Dashboard item").toHaveCount(0);
    await expect(answer).toHaveCount(0);
    await expect(other).toBeVisible();
    await nextFrames(page);
    const observed = await page.evaluate(() => {
      if (
        !("__testerDashboardHandoffMoves" in window) ||
        !Array.isArray(window.__testerDashboardHandoffMoves)
      ) {
        throw new Error("the probe did not install its focus recorder");
      }
      return {
        focused: `${document.activeElement?.tagName}#${document.activeElement?.id}`,
        moves: window.__testerDashboardHandoffMoves,
        window: [window.scrollX, window.scrollY],
      };
    });
    console.log(
      "TESTER-DASHBOARD-HANDOFF " + testInfo.project.name + " " + JSON.stringify(observed)
    );
    await expectStillOnBody(page, offsets, before, "another session withdrew the Dashboard answer");
  } finally {
    await alice.close();
  }
});
