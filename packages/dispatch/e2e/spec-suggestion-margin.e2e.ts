/** @stack real Spec margin, signed-in actions and persisted suggestion decisions */
import {
  acceptSuggestion,
  createComment,
  createIssue,
  createProject,
  dashboardOrigin,
  rejectSuggestion,
} from "./api";
import { settledState } from "./settled";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

async function openResolvedMarginCard(page: Page, commentId: string) {
  const resolved = { name: "Resolved (1)", exact: true };
  const collapsedGroup = page.getByRole("button", { ...resolved, expanded: false });
  const group = await settledState("the Spec margin's resolved group", [
    ["collapsed", collapsedGroup],
    ["expanded", page.getByRole("button", { ...resolved, expanded: true })],
  ]);
  if (group === "collapsed") await collapsedGroup.click();

  const card = page
    .getByRole("region", { name: "Resolved", exact: true })
    .getByTestId(`margin-comment-${commentId}`);
  const expand = card.getByRole("button", { expanded: false });
  const state = await settledState("the exact resolved suggestion card", [
    ["collapsed", expand],
    ["expanded", card.and(page.locator('[aria-expanded="true"]'))],
  ]);
  if (state === "collapsed") await expand.click();
  return card;
}

for (const { decide, outcome } of [
  { decide: rejectSuggestion, outcome: "Rejected" },
  { decide: acceptSuggestion, outcome: "Accepted" },
] as const) {
  // SLOW(>=2s): two persisted Reopen and Resolve round trips with full document reloads.
  test(`the Spec margin can resolve a reopened ${outcome.toLowerCase()} suggestion`, async ({
    browser,
  }) => {
    await createProject({ key: "SUGGMT", name: "Margin suggestion decisions" });
    const original = "The quick brown fox";
    const issue = await createIssue({
      project: "SUGGMT",
      spec: original,
      title: `${outcome} wording`,
    });
    const suggestion = await createComment(issue.key, {
      anchor: { artifact: "spec", quote: "brown" },
      body: "Consider the other wording.",
      suggestion: { replace_with: "red" },
    });
    expect(await decide(suggestion.id, { login: "bob" })).toMatchObject({
      resolved: true,
      resolved_by: { id: "bob" },
    });

    const alice = await asUser(browser, "alice");
    try {
      const page = await alice.newPage();
      await page.setViewportSize({ width: 1770, height: 900 });
      await page.goto(`/issues/${issue.key}/spec`);
      const card = await openResolvedMarginCard(page, suggestion.id);
      const visible = page.locator(":visible");
      const decision = page.getByText(new RegExp(`^${outcome} by bob\\b`, "i")).and(visible);
      const resolve = page.getByRole("button", { name: "Resolve", exact: true });
      const decidedCard = card.filter({ has: decision });
      const reopenedCard = decidedCard.filter({
        has: page.getByRole("button", { name: "Resolve", exact: true, disabled: false }),
      });
      const resolvedCard = decidedCard
        .filter({ has: page.getByText(/^Resolved by alice\b/i).and(visible) })
        .filter({ hasNot: resolve });
      await expect(decidedCard).toBeVisible();
      await expect(card.getByRole("button", { name: "Resolve", exact: true })).toHaveCount(0);

      for (const reloadBeforeResolve of [false, true]) {
        const timeOrigin = await page.evaluate(() => performance.timeOrigin);
        const changedRead = page.waitForResponse(async (response) => {
          const url = new URL(response.url());
          if (
            !response.ok() ||
            response.request().method() !== "GET" ||
            url.pathname !== `/api/v1/issues/${issue.key}/comments` ||
            url.searchParams.get("artifact") !== issue.primary_artifact_id
          ) {
            return false;
          }
          const list: { threads?: { comment: { id: string; resolved: boolean } }[] } =
            await response.json();
          return (
            list.threads?.some(
              ({ comment }) => comment.id === suggestion.id && !comment.resolved
            ) ?? false
          );
        });
        const reopened = await alice.request.put(`/api/v2/comments/${suggestion.id}/state`, {
          data: { state: "open" },
          headers: { Origin: dashboardOrigin },
        });
        expect(reopened.ok()).toBe(true);
        expect(await reopened.json()).toMatchObject({ resolved: false, resolved_by: null });
        await changedRead;
        await expect(
          reopenedCard,
          "The reopened Spec margin card must show Resolve and Bob's decision"
        ).toBeVisible();
        expect(await page.evaluate(() => performance.timeOrigin)).toBe(timeOrigin);

        if (reloadBeforeResolve) {
          await page.reload();
          await openResolvedMarginCard(page, suggestion.id);
          await expect(
            reopenedCard,
            "The reloaded Spec margin card must show Resolve and Bob's decision"
          ).toBeVisible();
          expect(await page.evaluate(() => performance.timeOrigin)).not.toBe(timeOrigin);
        }

        const [resolution] = await Promise.all([
          page.waitForResponse(
            (response) =>
              response.request().method() === "PUT" &&
              new URL(response.url()).pathname === `/api/v2/comments/${suggestion.id}/state`
          ),
          reopenedCard.getByRole("button", { name: "Resolve", exact: true }).click(),
        ]);
        expect(resolution.ok()).toBe(true);
        expect(await resolution.json()).toMatchObject({
          resolved: true,
          resolved_by: { id: "alice" },
        });
        await openResolvedMarginCard(page, suggestion.id);
        await expect(resolvedCard).toBeVisible();
      }
      await page.reload();
      await openResolvedMarginCard(page, suggestion.id);
      await expect(resolvedCard).toBeVisible();
    } finally {
      await alice.close();
    }
  });
}
