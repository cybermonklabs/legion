/** @stack real reads the decoration's DOM inside the live editor */
import {
  answerAsk,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
} from "./api";
import { documentEditor, markSpan } from "./editor";
import {
  assertChangedScopedData,
  assertInitialScopedData,
  assertScopedRequests,
  carriesEvent,
  installReplayControl,
  installScopedAnswerPhases,
  observeScopedReads,
  type ScopedObservation,
  scopedSnapshot,
  seedScopedReads,
  traceScopedPage,
  untilScopedAnswers,
} from "./scoped-read-diagnostic";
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
}, testInfo) => {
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

  const alice = await asUser(browser, "alice");
  let diagnostic: ScopedObservation | undefined;
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ width: 1770, height: 900 });
    diagnostic = observeScopedReads(page, testInfo, key);
    await traceScopedPage(page);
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
    try {
      await diagnostic?.finish();
    } finally {
      await alice.close();
    }
  }
});

// SLOW(>=2s): waits for indexed seed versions, then observes the real editor and margin reads.
test("scoped diagnostic: final indexed seed preserves the original two reads and content", async ({
  browser,
}, testInfo) => {
  const seed = await seedScopedReads(false);
  const alice = await asUser(browser, "alice");
  const page = await alice.newPage();
  const diagnostic = observeScopedReads(page, testInfo, seed.key);
  diagnostic.record("seed-ready-before-watcher-and-navigation", seed);
  try {
    await traceScopedPage(page);
    await page.setViewportSize({ width: 1770, height: 900 });
    const watched = watchApiRequests(page);
    const asks = page.waitForResponse(
      (response) => new URL(response.url()).pathname === `/api/v1/issues/${seed.key}/asks`
    );
    const decisions = page.waitForResponse(
      (response) => new URL(response.url()).pathname === `/api/v1/issues/${seed.key}/decisions`
    );
    await page.goto(`/issues/${seed.key}/spec`);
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
    expect(askIDs).toContain(seed.open);
    expect(askIDs).not.toContain(seed.outside);
    expect(choicesRead.entries).toHaveLength(1);
    expect(diagnostic.requests).toHaveLength(2);
    expect(diagnostic.requests.some((request) => request.includes("view=spec-marks"))).toBe(true);
    expect(
      diagnostic.requests.some(
        (request) =>
          request.includes(`document=${seed.document}`) && request.includes("include_issue_open=1")
      )
    ).toBe(true);
    assertScopedRequests(diagnostic.requests, seed, 1);
  } finally {
    try {
      await diagnostic.finish();
    } finally {
      await alice.close();
    }
  }
});

for (const eventFresh of [false, true]) {
  // SLOW(>=2s): uses real HTTP answers and events while stepping the unmodified refresh timers.
  test(`scoped diagnostic: no-event sharing and unrelated events, eventFresh=${eventFresh}`, async ({
    browser,
  }, testInfo) => {
    const seed = await seedScopedReads(true);
    const unrelated = await createIssue({
      project: "MARKS",
      title: "Unrelated issue",
      spec: "Other document.",
    });
    const unrelatedAsk = await createAsk(unrelated.key, {
      question: "Unrelated live question?",
      options: [{ label: "Yes" }],
    });
    const alice = await asUser(browser, "alice");
    const page = await alice.newPage();
    const diagnostic = observeScopedReads(page, testInfo, seed.key);
    try {
      await traceScopedPage(page);
      await page.clock.install();
      await page.goto(`/issues/${seed.key}/spec?i7396-scoped-observers=1`);
      await expect(page.getByTestId("i7396-scoped-data")).toBeVisible();
      await expect
        .poll(() =>
          diagnostic.frames.some(
            ({ frame }) => frame.type === "events_start" && frame.replay_complete === true
          )
        )
        .toBe(true);
      await page.clock.pauseAt((await page.evaluate(() => Date.now())) + 1_000);
      await page.evaluate(
        ({ key, document, eventFresh }) =>
          window.__i7396Scoped?.mount({ issue: key, document, eventFresh }),
        { key: seed.key, document: seed.document, eventFresh }
      );
      await untilScopedAnswers(page);
      assertInitialScopedData(await scopedSnapshot(page), seed);
      await page.clock.runFor(198);
      await page.evaluate(() => window.__i7396Scoped?.enableMargin());
      await page.clock.runFor(2_000);
      await untilScopedAnswers(page);
      assertScopedRequests(diagnostic.requests, seed, 1);
      diagnostic.record("no-event-once-per-projection", await scopedSnapshot(page));
      await answerAsk(unrelatedAsk.id, { expected_edited_at: null, selected: ["Yes"] });
      await editArtifact(
        unrelated.primary_artifact_id,
        { ops: [{ op: "replace", find: "Other document.", with: "Other document changed." }] },
        { as: "agent" }
      );
      await expect
        .poll(() =>
          diagnostic.frames.some(({ frame }) => carriesEvent(frame, "ask.answered", unrelated.key))
        )
        .toBe(true);
      await expect
        .poll(() =>
          diagnostic.frames.some(({ frame }) =>
            carriesEvent(frame, "artifact.version", unrelated.primary_artifact_id)
          )
        )
        .toBe(true);
      await page.clock.runFor(2_000);
      await untilScopedAnswers(page);
      assertScopedRequests(diagnostic.requests, seed, 1);
      diagnostic.record("unrelated-events-did-not-reread-pair", await scopedSnapshot(page));
    } finally {
      try {
        await diagnostic.finish();
      } finally {
        await alice.close();
      }
    }
  });

  // SLOW(>=2s): holds the real dependent version event until the answer-only refresh has drained.
  test(`scoped diagnostic: answer refresh with margin enabled between invalidation and timer, eventFresh=${eventFresh}`, async ({
    browser,
  }, testInfo) => {
    const seed = await seedScopedReads(true);
    const alice = await asUser(browser, "alice");
    const page = await alice.newPage();
    const diagnostic = observeScopedReads(page, testInfo, seed.key);
    const phases = await installScopedAnswerPhases(page, seed, diagnostic);
    try {
      await traceScopedPage(page);
      await page.clock.install();
      await page.goto(`/issues/${seed.key}/spec?i7396-scoped-observers=1`);
      await expect(page.getByTestId("i7396-scoped-data")).toBeVisible();
      await phases.untilReplayHandled();
      await page.clock.pauseAt((await page.evaluate(() => Date.now())) + 1_000);
      await page.evaluate(
        ({ key, document, eventFresh }) =>
          window.__i7396Scoped?.mount({ issue: key, document, eventFresh }),
        { key: seed.key, document: seed.document, eventFresh }
      );
      await untilScopedAnswers(page);
      assertInitialScopedData(await scopedSnapshot(page), seed);
      assertScopedRequests(diagnostic.requests, seed, 1);
      diagnostic.record("first-responses-before-answer", await scopedSnapshot(page));
      await page.evaluate(() => window.__i7396Scoped?.enableMarginAsks());
      await page.evaluate(() => window.__i7396Scoped?.enableMarginAfterInvalidation());
      await phases.answer();
      await page.clock.runFor(100);
      expect((await scopedSnapshot(page))?.queries.map((query) => query.isInvalidated)).toEqual([
        true,
        true,
      ]);
      assertScopedRequests(diagnostic.requests, seed, 1);
      await page.clock.runFor(99);
      await untilScopedAnswers(page);
      expect(diagnostic.requests).toEqual([
        `/api/v1/issues/${seed.key}/asks?state=all&document=${seed.document}&include_issue_open=1`,
        `/api/v1/issues/${seed.key}/decisions?view=spec-marks`,
        `/api/v1/issues/${seed.key}/decisions?view=spec-marks`,
      ]);
      diagnostic.record(
        "decision-observer-refresh-before-one-second-timer",
        await scopedSnapshot(page)
      );
      await page.clock.runFor(1_802);
      await untilScopedAnswers(page);
      assertScopedRequests(diagnostic.requests, seed, 2);
      await assertChangedScopedData(page, seed);
      expect(diagnostic.requests).toEqual([
        `/api/v1/issues/${seed.key}/asks?state=all&document=${seed.document}&include_issue_open=1`,
        `/api/v1/issues/${seed.key}/decisions?view=spec-marks`,
        `/api/v1/issues/${seed.key}/decisions?view=spec-marks`,
        `/api/v1/issues/${seed.key}/asks?state=all&document=${seed.document}&include_issue_open=1`,
      ]);
      await phases.finishAskPhase();
      await phases.releaseVersionPhase();
      await assertChangedScopedData(page, seed);
      await phases.finishVersionPhase();
    } finally {
      try {
        await phases.cleanup();
      } finally {
        try {
          await diagnostic.finish();
        } finally {
          await alice.close();
        }
      }
    }
  });
}

for (const replayComplete of [true, false]) {
  // SLOW(>=2s): reconnects the real event feed and separates a complete replay from an explicit gap.
  test(`scoped diagnostic: replay completeness=${replayComplete}`, async ({
    browser,
  }, testInfo) => {
    const seed = await seedScopedReads(true);
    const alice = await asUser(browser, "alice");
    const page = await alice.newPage();
    const diagnostic = observeScopedReads(page, testInfo, seed.key);
    try {
      await traceScopedPage(page);
      await page.clock.install();
      const replay = await installReplayControl(page, replayComplete);
      await page.goto(`/issues/${seed.key}/spec?i7396-scoped-observers=1`);
      await expect(page.getByTestId("i7396-scoped-data")).toBeVisible();
      await expect
        .poll(() =>
          diagnostic.frames.some(
            ({ frame }) => frame.type === "events_start" && frame.replay_complete === true
          )
        )
        .toBe(true);
      await page.clock.pauseAt((await page.evaluate(() => Date.now())) + 1_000);
      await page.evaluate(
        ({ key, document }) =>
          window.__i7396Scoped?.mount({ issue: key, document, eventFresh: false }),
        { key: seed.key, document: seed.document }
      );
      await untilScopedAnswers(page);
      await page.evaluate(() => window.__i7396Scoped?.enableMargin());
      assertInitialScopedData(await scopedSnapshot(page), seed);
      assertScopedRequests(diagnostic.requests, seed, 1);
      await replay.rotate();
      diagnostic.record("replay-original-and-delivered-frames", replay.frames);
      await page.clock.runFor(2_000);
      await untilScopedAnswers(page);
      assertScopedRequests(diagnostic.requests, seed, replayComplete ? 1 : 2);
      assertInitialScopedData(await scopedSnapshot(page), seed);
    } finally {
      try {
        await diagnostic.finish();
      } finally {
        await alice.close();
      }
    }
  });
}
