/** @stack real GitHub bodies arrive without stored trees, attribution reasons are written by the
 *  server's read-through, a reference card draws its target's tree as the server stores it, and
 *  priority descriptions and documents draw in the real document editor. */
import { DISPATCH_READING_MATH_FORMS } from "@legion/contracts";
import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { READING_MATH_TEXT_WORDS } from "../web/src/__tests__/reading-math";
import {
  createIssue,
  createIssueArtifact,
  createMessage,
  createPriority,
  createProject,
  getIssueEvents,
  putProjectDefaultRepository,
  recordCheckResult,
} from "./api";
import { documentEditor, openSpec } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { sql } from "./psql";
import {
  CREATES_MATH,
  expectReadsMath,
  FORMULA_ERROR,
  READING_MATH_LINE,
  READING_MATH_SOURCES,
  READING_MATH_TEXT,
} from "./reading-rows";
import { conversationTurn, referenceAgent } from "./reference-surfaces";
import { sqlLiteral } from "./seed";
import { expect, type Locator, test } from "./test";

/** The corpus entry whose two blocks are a line of prose and a display formula that KaTeX draws
 *  in display mode alone (`pmdoc/testdata/corpus/math-display-environment.md`), as a writer
 *  stores it, without the final line feed the file ends with. */
const ENVIRONMENT_TEXT = fixture("math-display-environment").markdown.trimEnd();
const ENVIRONMENT_SOURCE = ENVIRONMENT_TEXT.split("\n\n")[1]?.split("\n")[1] ?? "";

async function expectMathReading(scope: Locator): Promise<void> {
  await expectReadsMath(scope, { math: DISPATCH_READING_MATH_FORMS });
  if (!CREATES_MATH) {
    await expect(scope).toContainText(READING_MATH_LINE);
    await expect(scope).toContainText("$$");
    for (const form of ["display-formula", "math-fence"] as const) {
      for (const source of READING_MATH_SOURCES[form]) {
        await expect(scope).toContainText(source);
      }
    }
  }
}

// SLOW(>=2s): seeds a GitHub body and a referring message, then reads its two-line card.
test("github-reference-card: a GitHub body's three math forms draw once in its two-line card", async ({
  page,
}) => {
  const repo = "acme/math-reference-reading";
  const url = `https://github.com/${repo}/pull/42`;
  await seedFakeGithub({
    [repo]: {
      contents: "read",
      installation_id: 7244,
      pulls: {
        "42": {
          body: READING_MATH_TEXT,
          head_sha: "1".repeat(40),
          state: "open",
          title: "GitHub math body",
        },
      },
    },
  });
  await createProject({ key: "CORE", name: "Math reading" });
  const issue = await createIssue({ project: "CORE", title: "GitHub reference host" });
  const message = await createMessage(issue.key, { body: url }, referenceAgent);
  await page.goto(`/issues/${issue.key}/conversation`);
  const cards = conversationTurn(page, "message", message.id).getByRole("region", {
    name: "References",
  });
  const card = cards.getByRole("link");
  await expect(card).toHaveCount(1);
  await expect(card).toHaveAttribute("href", url);
  await expect(card.locator("span").first()).toHaveText("GitHub math body");
  const preview = card.locator("[data-markdown-preview]");
  await expect(preview).toHaveCount(1);
  await expect(preview).toBeVisible();
  await expectMathReading(preview);
  if (!CREATES_MATH) {
    await expect(preview).toHaveText(READING_MATH_TEXT_WORDS);
    await expect(preview.locator('code[data-language="math"]')).toHaveText(
      READING_MATH_SOURCES["math-fence"].join("")
    );
  }
});

// SLOW(>=2s): writes a message and a reference to it, then reads the card the Conversation draws.
test("dispatch-reference-card: a compact card draws a display-only environment in display mode", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Math reading" });
  const issue = await createIssue({ project: "CORE", title: "Display environment host" });
  const target = await createMessage(issue.key, { body: ENVIRONMENT_TEXT }, referenceAgent);
  const referring = await createMessage(
    issue.key,
    { body: `dispatch://${issue.key}/message/${target.id}` },
    referenceAgent
  );
  await page.goto(`/issues/${issue.key}/conversation`);
  const card = conversationTurn(page, "message", referring.id)
    .getByRole("region", { name: "References" })
    .getByRole("link");
  await expect(card).toHaveCount(1);
  const preview = card.locator("[data-markdown-preview]");
  await expect(preview).toHaveCount(1);
  await expect(preview).toBeVisible();
  const formula = preview.locator("[data-math]");
  if (!CREATES_MATH) {
    await expect(preview).toHaveText(ENVIRONMENT_TEXT);
    await expect(formula).toHaveCount(0);
    return;
  }
  await expect(formula, "the display-only environment draws as one KaTeX formula").toHaveCount(1);
  await expect(formula).toHaveAttribute("data-math-state", "ready");
  await expect(preview.locator(FORMULA_ERROR)).toHaveCount(0);
  await expect(formula.locator(".katex-display")).toHaveCount(1);
  await expect(formula.locator("annotation")).toHaveText(ENVIRONMENT_SOURCE);
  await expect(preview).not.toContainText("$$");
  // The drawing stands in the card's one line beside the prose, which alone fills one line: the
  // preview is one line tall, as broadcast.e2e.ts measures a clamped preview, and the drawing is
  // one box on the prose's line, where a block would split the formula onto lines of its own.
  const layout = await preview.evaluate(async (host) => {
    await document.fonts.ready;
    const shell = host.querySelector("[data-math]");
    const prose = [...host.childNodes].find(
      (node) => node.nodeType === Node.TEXT_NODE && (node.textContent ?? "").trim() !== ""
    );
    if (shell === null || prose === undefined) return null;
    const range = document.createRange();
    range.selectNodeContents(prose);
    const words = range.getClientRects()[0];
    const drawn = [...shell.getClientRects()];
    return {
      drawnBoxes: drawn.length,
      lines: Math.round(
        host.getBoundingClientRect().height / Number.parseFloat(getComputedStyle(host).lineHeight)
      ),
      onTheProseLine:
        words !== undefined &&
        drawn.every((box) => box.top < words.bottom && box.bottom > words.top),
    };
  });
  expect(layout).toEqual({ drawnBoxes: 1, lines: 1, onTheProseLine: true });
});

// SLOW(>=2s): reads a changed pull request through a recorded result, then pins and reads its
// server-written movement on both issues in Activity and Pinned.
test("attribution-move-reason: the deciding trailer keeps its inline formula as characters in Activity and Pinned", async ({
  page,
}) => {
  const repo = "acme/math-attribution-reading";
  const head = "2".repeat(40);
  const url = `https://github.com/${repo}/pull/42`;
  await createProject({ key: "CORE", name: "Math attribution" });
  await putProjectDefaultRepository("CORE", repo);
  const departed = await createIssue({ project: "CORE", title: "Departed issue" });
  const corpus = fixture("requirements-tasks-and-checks").markdown;
  const reached = await createIssue({
    project: "CORE",
    spec: corpus.split("\n\n").slice(0, 2).join("\n\n"),
    title: "Reached issue",
  });
  const trailer = `Dispatch: ${reached.key} ${READING_MATH_LINE}`;
  const reason = `the body's trailer "${trailer}"`;
  await seedFakeGithub({
    [repo]: {
      commit_pulls: { [head]: [42] },
      contents: "read",
      installation_id: 7245,
      pull_requests: "read",
      pulls: {
        "42": {
          body: `Dispatch: ${reached.key} ${READING_MATH_TEXT}`,
          head_ref: "work/math-attribution-reading",
          head_sha: head,
          state: "open",
          title: "A changed attribution",
        },
      },
    },
  });
  // The verification document holds the corpus's two checks; its plan tasks point at each other
  // through a plan document this issue does not have, so they stay out.
  await createIssueArtifact(reached.key, {
    content: corpus
      .split("\n\n")
      .filter((block) => block.startsWith(":::check"))
      .join("\n\n")
      .replaceAll("dispatch://CORE-1/artifact/plan-md", `dispatch://${reached.key}/spec`),
    name: "verification.md",
  });
  // The harness has no GitHub event bus. Only the old head is seeded; the record route reads the
  // new head and its deciding trailer from GitHub and writes the movement's events itself.
  expect(
    await sql(`
      INSERT INTO pull_request_heads
        (repo, number, head_sha, state, issue_key, attribution_source, title, checked_at)
      VALUES (${sqlLiteral(repo)}, 42, ${sqlLiteral("1".repeat(40))}, 'open',
              ${sqlLiteral(departed.key)}, 'title_body',
              ${sqlLiteral(`${departed.key} the earlier work`)}, now())
      RETURNING issue_key
    `)
  ).toBe(departed.key);
  await recordCheckResult(reached.key, {
    check: "k1",
    commit: head,
    observed: "A failed result seeds the pull-request read-through.",
    verdict: "fail",
  });

  const payload = {
    from: departed.key,
    number: 42,
    reason,
    repo,
    source: "title_body",
    to: reached.key,
    url,
  };
  for (const issue of [departed, reached]) {
    await expect
      .poll(
        async () =>
          (await getIssueEvents(issue.key)).find(
            (event) =>
              event.type === "issue.pull_request_attribution_changed" &&
              event.payload.number === 42 &&
              event.payload.from === departed.key
          )?.payload
      )
      .toEqual(payload);
    await page.goto(`/issues/${issue.key}/activity`);
    const row = page
      .getByRole("list", { name: "Issue activity" })
      .getByRole("listitem")
      .filter({ hasText: `moved pull request ${repo}#42 ` });
    await expect(row).toHaveCount(1);
    await expect(row).toBeVisible();
    await expect(row).toContainText(reason);
    await expect(row.locator("[data-math], [data-math-error]")).toHaveCount(0);
    await row.getByRole("button", { exact: true, name: "Pin" }).click();
    await expect(row.getByRole("button", { exact: true, name: "Unpin" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );
    const margin = page.getByTestId("margin-sheet");
    await margin.getByRole("tab", { exact: true, name: "Pinned" }).click();
    const card = margin.getByRole("article").filter({ hasText: `Pull request ${repo}#42 ` });
    await expect(card).toHaveCount(1);
    await expect(card).toBeVisible();
    await expect(card).toContainText(reason);
    await expect(card.locator("[data-math], [data-math-error]")).toHaveCount(0);
  }
});

// SLOW(>=2s): writes a priority, then opens its own page and its expanded row's document editors.
test("priority-description: both description editors draw each stored math form once", async ({
  page,
}) => {
  const priority = await createPriority({
    description: READING_MATH_TEXT,
    owner: "alice",
    title: "Native math description",
  });
  await page.goto(`/priorities/${priority.id}`);
  const ownEditor = page.getByRole("textbox", { exact: true, name: "Description" });
  await expect(ownEditor).toBeVisible();
  await expectMathReading(ownEditor);
  await page.goto("/priorities");
  await page.getByRole("button", { name: "Open #1 Native math description" }).click();
  const rowEditor = page.getByRole("textbox", { exact: true, name: "Description of #1" });
  await expect(rowEditor).toBeVisible();
  await expectMathReading(rowEditor);
});

// SLOW(>=2s): writes a spec, then opens it in its editor and as its first version.
test("document-body and document-version-body: the editor and a past version draw each stored math form once", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Math documents" });
  const issue = await createIssue({
    project: "CORE",
    spec: READING_MATH_TEXT,
    title: "Math document",
  });
  await openSpec(page, issue.key, READING_MATH_LINE.slice(0, 7));
  await expectMathReading(documentEditor(page));
  await page.goto(`/issues/${issue.key}/artifact/spec?v=1`);
  const version = page.getByRole("region", { name: "Document version 1" });
  await expect(version).toBeVisible();
  await expectMathReading(version);
});
