/** @stack real reads the decoration's DOM inside the live editor */
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  dashboardOrigin,
  editArtifact,
} from "./api";
import { documentEditor, indexedBlockAsk, markSpan } from "./editor";
import { settledState } from "./settled";
import { expect, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

const original = "the quick brown fox";
const replacement = "a slow red hound";

test("an open Spec suggestion decoration shows its replacement without object-valued DOM attributes", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "SUGG", name: "Suggestion decoration" });
  const issue = await createIssue({
    project: "SUGG",
    spec: original,
    title: "Render an open suggestion",
  });
  const suggestion = await createComment(issue.key, {
    anchor: { artifact: "spec", quote: original },
    body: "Use the replacement.",
    suggestion: { replace_with: replacement },
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);

    const markedOriginal = markSpan(page, suggestion.id);
    const replacementDecoration = page.locator(
      `.mark-replace-insert[data-mark-id="${suggestion.id}"]`
    );
    await expect(markedOriginal).toBeVisible();
    await expect(replacementDecoration).toBeVisible();

    const observed = await documentEditor(page).evaluate((root, markId) => {
      const nodes = Array.from(root.querySelectorAll("*"));
      const decorationNodes = nodes.filter(
        (node) =>
          node.getAttribute("data-id") === markId ||
          node.getAttribute("data-mark-id") === markId ||
          node.getAttribute("data-proof") === "suggestion"
      );
      return {
        attributeValues: nodes.flatMap((node) =>
          Array.from(node.attributes, (attribute) => attribute.value)
        ),
        dom: decorationNodes.map((node) => node.outerHTML),
        replacementText: root.querySelector(`.mark-replace-insert[data-mark-id="${markId}"]`)
          ?.textContent,
      };
    }, suggestion.id);
    await testInfo.attach("Spec suggestion decoration DOM", {
      body: JSON.stringify(observed, null, 2),
      contentType: "application/json",
    });
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath("spec-suggestion-decoration.png"),
    });

    expect(observed).toMatchObject({
      attributeValues: expect.not.arrayContaining(["[object Object]"]),
      replacementText: replacement,
    });
  } finally {
    await alice.close();
  }
});

test("Spec shares scoped Decision and ask reads without losing marks or questions", async ({
  browser,
}) => {
  await createProject({ key: "MARKS", name: "Scoped Spec reads" });
  const issue = await createIssue({
    project: "MARKS",
    title: "Spec marks and questions",
    spec: `:::requirement{#r1}
Original Spec requirement.
:::

:::ask{#ship urgency="med" multiple="false"}
Should we ship now?

- Yes: Ship it.
- No: Wait.
:::
`,
  });
  const key = issue.key;
  const { artifact: choices } = await createIssueArtifact(
    key,
    {
      name: "choices.md",
      content: `:::decision{#choice shaped="dispatch://${key}/spec#b-r1"}\nUse HTTP.\n:::\n`,
    },
    { as: "agent" }
  );
  await createIssueArtifact(
    key,
    {
      name: "unrelated.md",
      content: ":::decision{#unrelated}\nA decision on another matter.\n:::\n",
    },
    { as: "agent" }
  );
  const outside = await createAsk(key, {
    question: "An unrelated answered question?",
    options: [{ label: "Yes" }, { label: "No" }],
  });
  await answerAsk(outside.id, { expected_edited_at: null, selected: ["Yes"] });
  const open = await createAsk(key, { question: "An issue-wide open question?" });
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        { op: "replace", find: "Original Spec requirement.", with: "Revised Spec requirement." },
      ],
    },
    { as: "agent" }
  );
  await editArtifact(
    choices.id,
    { ops: [{ op: "replace", find: "Use HTTP.", with: "Use gRPC." }] },
    { as: "agent" }
  );
  await indexedBlockAsk(key, "ship");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ width: 1770, height: 900 });
    const watched = watchApiRequests(page);
    const requests: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (
        request.method() === "GET" &&
        ["/asks", "/decisions"].some((suffix) => url.pathname === `/api/v1/issues/${key}${suffix}`)
      )
        requests.push(url.pathname + url.search);
    });
    const asks = page.waitForResponse(
      (response) => new URL(response.url()).pathname === `/api/v1/issues/${key}/asks`
    );
    const decisions = page.waitForResponse(
      (response) => new URL(response.url()).pathname === `/api/v1/issues/${key}/decisions`
    );
    await page.goto(`/issues/${key}/spec`);
    await expectQueriesSettled(page, watched, async () => {
      await expect(
        documentEditor(page).getByTitle("A decision that shaped this block changed after it.")
      ).toContainText("Revised Spec requirement.");
      await expect(documentEditor(page).locator('[data-dispatch-ask-block="ship"]')).toContainText(
        "Should we ship now?"
      );
    });
    const [askAnswer, decisionAnswer] = await Promise.all([asks, decisions]);
    const askIDs = (await askAnswer.json()).map((row: { id: string }) => row.id);
    const choicesRead = await decisionAnswer.json();
    expect(askIDs).toContain(open.id);
    expect(askIDs).not.toContain(outside.id);
    expect(choicesRead.entries).toHaveLength(1);
    expect(requests).toHaveLength(2);
    expect(requests.some((request) => request.includes("view=spec-marks"))).toBe(true);
    expect(
      requests.some(
        (request) =>
          request.includes(`document=${issue.primary_artifact_id}`) &&
          request.includes("include_issue_open=1")
      )
    ).toBe(true);
  } finally {
    await alice.close();
  }
});

for (const journey of [
  { name: "reject then resolve", action: "reject", outcome: "Rejected", reopen: false },
  { name: "reject then reopen then resolve", action: "reject", outcome: "Rejected", reopen: true },
  { name: "accept then reopen then resolve", action: "accept", outcome: "Accepted", reopen: true },
] as const) {
  // SLOW(>=2s): separate signed-in browsers and persisted thread decisions.
  test(`suggestion decision stays with its actor after ${journey.name}`, async ({ browser }) => {
    await createProject({ key: "SUGG", name: "Suggestion decisions" });
    const issue = await createIssue({ project: "SUGG", title: journey.name, spec: original });
    const suggestion = await createComment(issue.key, {
      anchor: { artifact: "spec", quote: original },
      body: "Consider the other wording.",
      suggestion: { replace_with: replacement },
    });
    const conversation = `/issues/${issue.key}/conversation`;
    const alice = await asUser(browser, "alice");
    const bob = await asUser(browser, "bob");
    try {
      const alicePage = await alice.newPage();
      const bobPage = await bob.newPage();
      const turnSelector = `[data-turn="comment:${suggestion.id}"]`;
      const aliceTurn = alicePage.locator(turnSelector);
      const visible = alicePage.locator(":visible");
      const status = new RegExp(`^${journey.outcome} by bob\\b`, "i");
      const decisionCard = aliceTurn.filter({ has: alicePage.getByText(status).and(visible) });
      const resolveButton = alicePage.getByRole("button", { name: "Resolve", exact: true });
      const enabledResolve = alicePage.getByRole("button", {
        name: "Resolve",
        exact: true,
        disabled: false,
      });
      const reopenedCard = decisionCard.filter({ has: enabledResolve });
      const resolvedCard = decisionCard
        .filter({ has: alicePage.getByText(/^Resolved by alice\b/i).and(visible) })
        .filter({ hasNot: resolveButton });
      const openCard = async () => {
        await expect(aliceTurn).toContainText("Consider the other wording.");
        const expand = aliceTurn.getByRole("button", { name: "Expand thread" });
        const state = await settledState("Alice's suggestion card", [
          ["collapsed", expand],
          ["expanded", aliceTurn.getByRole("button", { name: "Collapse thread" })],
        ]);
        if (state === "collapsed") await expand.click();
      };
      await bobPage.goto(conversation);
      const [decision] = await Promise.all([
        bobPage.waitForResponse(
          (response) =>
            response.request().method() === "POST" &&
            new URL(response.url()).pathname ===
              `/api/v1/comments/${suggestion.id}/${journey.action}`
        ),
        bobPage
          .locator(turnSelector)
          .getByRole("button", {
            name: journey.action === "reject" ? "Reject suggestion" : "Accept suggestion",
          })
          .click(),
      ]);
      expect(decision.ok()).toBe(true);
      expect(await decision.json()).toMatchObject({ resolved_by: { id: "bob" } });

      await alicePage.goto(conversation);
      await openCard();
      await expect(decisionCard).toBeVisible();
      await expect(aliceTurn.getByRole("button", { name: "Resolve", exact: true })).toHaveCount(0);
      if (journey.reopen) {
        for (const reloadBeforeResolve of [false, true]) {
          const originalDocument = await alicePage.evaluate(() => performance.timeOrigin);
          const changedRead = alicePage.waitForResponse(async (response) => {
            if (
              !response.ok() ||
              response.request().method() !== "GET" ||
              new URL(response.url()).pathname !== `/api/v1/issues/${issue.key}/comments`
            ) {
              return false;
            }
            const page: { threads?: { comment: { id: string; resolved: boolean } }[] } =
              await response.json();
            return (
              page.threads?.some(
                ({ comment }) => comment.id === suggestion.id && !comment.resolved
              ) ?? false
            );
          });
          const reopened = await alice.request.post(`/api/v1/comments/${suggestion.id}/reopen`, {
            data: {},
            headers: { Origin: dashboardOrigin },
          });
          expect(reopened.ok()).toBe(true);
          expect(await reopened.json()).toMatchObject({
            resolved: false,
            resolved_by: null,
            resolved_at: null,
          });
          await changedRead;
          await expect(
            reopenedCard,
            "The reopened card must show Resolve and Bob's original decision before reload"
          ).toBeVisible();
          expect(await alicePage.evaluate(() => performance.timeOrigin)).toBe(originalDocument);

          if (reloadBeforeResolve) {
            await alicePage.reload();
            await openCard();
            await expect(
              reopenedCard,
              "The reloaded reopened card shows Resolve and Bob's original decision"
            ).toBeVisible();
            expect(await alicePage.evaluate(() => performance.timeOrigin)).not.toBe(
              originalDocument
            );
          }

          const [resolution] = await Promise.all([
            alicePage.waitForResponse(
              (response) =>
                response.request().method() === "POST" &&
                new URL(response.url()).pathname === `/api/v1/comments/${suggestion.id}/resolve`
            ),
            reopenedCard.getByRole("button", { name: "Resolve", exact: true }).click(),
          ]);
          expect(resolution.ok()).toBe(true);
          expect(await resolution.json()).toMatchObject({
            resolved: true,
            resolved_by: { id: "alice" },
          });
          await aliceTurn.getByRole("button", { name: "Expand thread" }).click();
          await expect(resolvedCard).toBeVisible();
        }
      } else {
        const resolution = await alice.request.post(`/api/v1/comments/${suggestion.id}/resolve`, {
          data: {},
          headers: { Origin: dashboardOrigin },
        });
        expect(resolution.ok()).toBe(true);
        expect(await resolution.json()).toMatchObject({ resolved_by: { id: "alice" } });
      }
      await alicePage.reload();
      await openCard();
      await expect(resolvedCard).toBeVisible();
    } finally {
      await Promise.all([alice.close(), bob.close()]);
    }
  });
}
