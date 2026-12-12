/** @stack real summary check marks and Change form paint canonical sheet roles and contrast */

import { expect } from "@playwright/test";
import {
  CONTROL_LABELS,
  GLYPH_TOKENS,
  NODE_STATE_WORDS,
  VERIFICATION_WORDS,
} from "../web/src/features/issue-page/page-words";
import {
  createIssue,
  createIssueArtifact,
  createProject,
  putIssueRoleHolders,
  putProjectDefaultRepository,
  recordCheckResult,
} from "./api";
import { seedFakeGithub } from "./fake-github-helpers";
import { contentsPane, gotoIssue, presetCount } from "./issue-page";
import { DESKTOP, expectOpeningLanded } from "./issue-page-g";
import { briefRow, checksDrawn } from "./issue-page-j";
import {
  canonicalRoleRgb,
  type PaletteScheme,
  readElementPaint,
  readSvgPaint,
  rgbMatches,
  SHAPE_CONTRAST_MIN,
  setScheme,
  TEXT_CONTRAST_MIN,
  wcagContrast,
} from "./palette-paint";
import { test } from "./test";
import { asUser } from "./users";

const SCHEMES: readonly PaletteScheme[] = ["light", "dark"];

const TESTER = {
  actor: { id: "session-palette-tester", kind: "session" as const },
  as: "agent" as const,
};

const ARCHITECT = {
  actor: {
    id: "session-palette-architect",
    kind: "session" as const,
    origin: { session_title: "Architect" },
  },
  as: "agent" as const,
};

const COMMIT_HEAD = "1111111111111111111111111111111111111111";
const SUMMARY_REPO = "example/summary-palette";

test("four-check summary state marks paint canonical sheet roles and contrast in light and dark", async ({
  browser,
}) => {
  await createProject({ key: "SUMM", name: "Summary palette" });
  await putProjectDefaultRepository("SUMM", SUMMARY_REPO);
  const issue = await createIssue({
    force: true,
    project: "SUMM",
    spec: [
      ':::callout{#summary title="What this issue is"}\nSummary check marks use the single sheet palette.\n:::',
      ":::requirement{#r1}\nFirst requirement.\n:::",
      ":::requirement{#r2}\nSecond requirement.\n:::",
    ].join("\n\n"),
    title: "Four-check summary palette proof",
  });
  await putIssueRoleHolders(issue.key, [{ role: "tester", session: TESTER.actor.id }]);
  await seedFakeGithub({
    [SUMMARY_REPO]: {
      commit_pulls: { [COMMIT_HEAD]: [7] },
      contents: "read",
      installation_id: 256,
      pull_requests: "read",
      pulls: { "7": { head_sha: COMMIT_HEAD, state: "open", title: `${issue.key} summary` } },
    },
  });
  const r1 = `dispatch://${issue.key}/spec#b-r1`;
  const r2 = `dispatch://${issue.key}/spec#b-r2`;
  await createIssueArtifact(issue.key, {
    content: [
      `How ${issue.key} is proved.`,
      `:::check{#c1 serves="${r1} ${r2}" surface="cli" run="bun test c1" negative_control="Break c1 and fail."}\nServed twice check.\n:::`,
      `:::check{#c2 serves="${r2}" surface="cli" run="bun test c2" negative_control="Break c2 and fail."}\nSecond passed check.\n:::`,
      `:::check{#c3 serves="${r1}" surface="cli" run="bun test c3" negative_control="Fix c3 and pass."}\nFailed check.\n:::`,
      `:::check{#c4 serves="${r2}" surface="cli" run="bun test c4" negative_control="Record c4."}\nNo-result check.\n:::`,
    ].join("\n\n"),
    name: "verification.md",
  });
  await createIssueArtifact(issue.key, {
    content: [
      "# Plan",
      ':::check{#c9 surface="cli" run="bun test stray" negative_control="Stray check."}\nStray check in plan.\n:::',
    ].join("\n\n"),
    name: "plan.md",
  });
  await recordCheckResult(
    issue.key,
    {
      check: "c1",
      commit: COMMIT_HEAD,
      negative_control: "Break c1 and fail.",
      observed: "c1 passed",
      role: "tester",
      run: "bun test c1",
      surface: "cli",
      verdict: "pass",
    },
    TESTER
  );
  await recordCheckResult(
    issue.key,
    {
      check: "c2",
      commit: COMMIT_HEAD,
      negative_control: "Break c2 and fail.",
      observed: "c2 passed",
      role: "tester",
      run: "bun test c2",
      surface: "cli",
      verdict: "pass",
    },
    TESTER
  );
  await recordCheckResult(
    issue.key,
    {
      check: "c3",
      commit: COMMIT_HEAD,
      failed: 1,
      negative_control: "Fix c3 and pass.",
      observed: "c3 failed",
      role: "tester",
      run: "bun test c3",
      surface: "cli",
      verdict: "fail",
    },
    TESTER
  );

  const expectedStates = [
    {
      count: "1",
      role: "danger" as const,
      shape: GLYPH_TOKENS.states.check.failed,
      state: "failed",
      word: NODE_STATE_WORDS.check.failed,
    },
    {
      count: "1",
      role: "text-muted" as const,
      shape: GLYPH_TOKENS.states.check["no-result"],
      state: "no-result",
      word: NODE_STATE_WORDS.check["no-result"],
    },
    {
      count: "2",
      role: "success" as const,
      shape: GLYPH_TOKENS.states.check.passed,
      state: "passed",
      word: NODE_STATE_WORDS.check.passed,
    },
  ];

  const alice = await asUser(browser, "alice");
  try {
    for (const scheme of SCHEMES) {
      const page = await alice.newPage();
      try {
        await page.setViewportSize(DESKTOP);
        await setScheme(page, scheme);
        await gotoIssue(page, `/issues/${issue.key}/conversation?issue_page=new`);
        await expectOpeningLanded(page);

        await expect(presetCount(page, "verification")).toHaveText("4");
        const row = briefRow(contentsPane(page), "verification");
        await expect(row).toBeVisible();
        const drawn = await checksDrawn(row);
        expect(drawn.total).toBe(`4 ${VERIFICATION_WORDS.check_many}`);
        expect(drawn.states).toEqual(
          expectedStates.map(({ count, shape, state, word }) => ({ count, shape, state, word }))
        );

        for (const item of expectedStates) {
          const part = row.locator(`[data-brief-state="${item.state}"]`);
          const svg = part.locator("svg");
          const expectedRgb = canonicalRoleRgb(item.role, scheme);
          const svgPaint = await readSvgPaint(svg, expectedRgb);
          expect(
            svgPaint.shapeColours.length,
            `${scheme} ${item.state}: SVG geometry has painted stroke/fill`
          ).toBeGreaterThan(0);
          expect(
            svgPaint.shapeColours.some((c) => rgbMatches(c, expectedRgb)),
            `${scheme} ${item.state}: SVG geometry matches ${item.role} ${JSON.stringify(expectedRgb)} (saw ${JSON.stringify(svgPaint.shapeColours)})`
          ).toBe(true);
          expect(
            svgPaint.matchedPixelCount,
            `${scheme} ${item.state}: rendered box contains painted ${item.role} pixels`
          ).toBeGreaterThanOrEqual(2);
          const bestShapeContrast = Math.max(
            ...svgPaint.shapeColours.map((c) => wcagContrast(c, svgPaint.background))
          );
          expect(
            bestShapeContrast,
            `${scheme} ${item.state}: SVG shape contrast >= ${SHAPE_CONTRAST_MIN}`
          ).toBeGreaterThanOrEqual(SHAPE_CONTRAST_MIN);

          const countPaint = await readElementPaint(part.locator("[data-author-text]"));
          expect(
            wcagContrast(countPaint.text, countPaint.background),
            `${scheme} ${item.state}: count text contrast >= ${TEXT_CONTRAST_MIN}`
          ).toBeGreaterThanOrEqual(TEXT_CONTRAST_MIN);

          const wordPaint = await readElementPaint(part.locator("[data-page-chrome]"));
          expect(
            wcagContrast(wordPaint.text, wordPaint.background),
            `${scheme} ${item.state}: state word contrast >= ${TEXT_CONTRAST_MIN}`
          ).toBeGreaterThanOrEqual(TEXT_CONTRAST_MIN);
        }
      } finally {
        await page.close();
      }
    }
  } finally {
    await alice.close();
  }
});

test("DecisionActions Change form and shared field paint canonical roles and contrast on 409 QUOTE_NOT_FOUND in light and dark", async ({
  browser,
}) => {
  await createProject({ key: "CHNG", name: "Change form palette" });
  const issue = await createIssue(
    {
      force: true,
      project: "CHNG",
      spec: [
        ":::requirement{#r1}\nOne tree serves every view.\n:::",
        `:::decision{#d1 shaped="dispatch://CHNG-1/spec#b-r1"}\n## One tree, five presets\n\nThe presets are queries over the one tree.\n:::`,
      ].join("\n\n"),
      title: "Change form palette proof",
    },
    ARCHITECT
  );

  const alice = await asUser(browser, "alice");
  try {
    for (const scheme of SCHEMES) {
      const page = await alice.newPage();
      try {
        await page.setViewportSize(DESKTOP);
        await setScheme(page, scheme);
        await page.route("**/comments", async (route) => {
          if (route.request().method() === "POST") {
            await route.fulfill({
              body: JSON.stringify({
                code: "QUOTE_NOT_FOUND",
                error: "the quote is not in the document",
              }),
              contentType: "application/json",
              status: 409,
            });
            return;
          }
          await route.continue();
        });

        // Context 1: New issue page Decisions view (inside NoTooltips).
        await gotoIssue(page, `/issues/${issue.key}/decisions?issue_page=new`);
        await expectOpeningLanded(page);

        const changeButton = page
          .getByRole("button", { exact: true, name: CONTROL_LABELS.change_decision })
          .first();
        await expect(changeButton).toBeVisible();
        await changeButton.click();

        const field = page.getByLabel(CONTROL_LABELS.your_change);
        await expect(field).toBeVisible();
        const label = page.locator("label", { hasText: CONTROL_LABELS.your_change }).first();
        await expect(label).toBeVisible();
        const form = field.locator("xpath=ancestor::form[1]");
        expect(await form.locator("[title]").count()).toBe(0);

        await field.fill("Keep one preset.");
        const sendButton = form.getByRole("button", {
          exact: true,
          name: CONTROL_LABELS.send_change,
        });
        const cancelButton = form.getByRole("button", {
          exact: true,
          name: CONTROL_LABELS.cancel,
        });
        await sendButton.click();

        const refusal = form.getByRole("alert");
        await expect(refusal).toContainText("Could not send the change.");
        await expect(field).toHaveValue("Keep one preset.");
        const quote = form.getByTestId("decision-quote");
        await expect(quote).toContainText("The presets are queries over the one tree.");

        // Verify all five carriers + shared field against canonical sheet roles (never class names).
        const textRgb = canonicalRoleRgb("text", scheme);
        const mutedRgb = canonicalRoleRgb("text-muted", scheme);
        const dangerRgb = canonicalRoleRgb("danger", scheme);
        const borderRgb = canonicalRoleRgb("border", scheme);
        const borderStrongRgb = canonicalRoleRgb("border-strong", scheme);
        const bgRgb = canonicalRoleRgb("bg", scheme);

        const labelPaint = await readElementPaint(label);
        expect(
          rgbMatches(labelPaint.text, mutedRgb) || rgbMatches(labelPaint.text, textRgb),
          `${scheme} label uses secondary/main text role`
        ).toBe(true);
        expect(wcagContrast(labelPaint.text, labelPaint.background)).toBeGreaterThanOrEqual(
          TEXT_CONTRAST_MIN
        );

        const quotePaint = await readElementPaint(quote);
        expect(rgbMatches(quotePaint.text, textRgb), `${scheme} quote words use text role`).toBe(
          true
        );
        expect(wcagContrast(quotePaint.text, quotePaint.background)).toBeGreaterThanOrEqual(
          TEXT_CONTRAST_MIN
        );
        // Quote left rule is a decorative separator using the border role (not a 3:1 interactive edge).
        expect(quotePaint.borderWidthLeft).toBeGreaterThan(0);
        expect(
          rgbMatches(quotePaint.borderLeft, borderRgb),
          `${scheme} quote rule uses border role`
        ).toBe(true);

        const refusalPaint = await readElementPaint(refusal);
        expect(
          rgbMatches(refusalPaint.text, dangerRgb),
          `${scheme} refusal alert uses danger role`
        ).toBe(true);
        expect(wcagContrast(refusalPaint.text, refusalPaint.background)).toBeGreaterThanOrEqual(
          TEXT_CONTRAST_MIN
        );

        for (const [name, btn] of [
          ["Send change", sendButton],
          ["Cancel", cancelButton],
        ] as const) {
          const btnPaint = await readElementPaint(btn);
          expect(
            rgbMatches(btnPaint.text, textRgb),
            `${scheme} ${name} secondary button text uses text role`
          ).toBe(true);
          expect(wcagContrast(btnPaint.text, btnPaint.background)).toBeGreaterThanOrEqual(
            TEXT_CONTRAST_MIN
          );
          expect(btnPaint.borderWidthTop).toBeGreaterThan(0);
          expect(
            rgbMatches(btnPaint.borderTop, borderStrongRgb),
            `${scheme} ${name} secondary button border uses border-strong role`
          ).toBe(true);
          expect(wcagContrast(btnPaint.borderTop, btnPaint.background)).toBeGreaterThanOrEqual(
            SHAPE_CONTRAST_MIN
          );
        }

        const fieldPaint = await readElementPaint(field);
        expect(rgbMatches(fieldPaint.text, textRgb), `${scheme} field ink uses text role`).toBe(
          true
        );
        expect(
          rgbMatches(fieldPaint.background, bgRgb),
          `${scheme} field fill uses bg role`
        ).toBe(true);
        expect(
          rgbMatches(fieldPaint.borderTop, borderStrongRgb),
          `${scheme} field border uses border-strong role`
        ).toBe(true);
        expect(wcagContrast(fieldPaint.text, fieldPaint.background)).toBeGreaterThanOrEqual(
          TEXT_CONTRAST_MIN
        );
        expect(wcagContrast(fieldPaint.borderTop, fieldPaint.background)).toBeGreaterThanOrEqual(
          SHAPE_CONTRAST_MIN
        );

        // Context 2: Today's page Decisions tab (outside NoTooltips).
        await page.goto(`/issues/${issue.key}/spec?issue_page=old`);
        const decisionsTab = page.getByRole("tab", { name: /^Decisions/ });
        await expect(decisionsTab).toBeVisible();
        await decisionsTab.click();
        const classicChange = page.getByRole("button", { name: /Change/ }).first();
        await expect(classicChange).toBeVisible();
        await classicChange.click();
        const classicField = page.getByRole("textbox").first();
        await expect(classicField).toBeVisible();
        await classicField.fill("Keep one preset.");
        const classicSend = page.getByRole("button", { name: /Send/ }).first();
        await classicSend.click();
        const classicRefusal = page.getByRole("alert").first();
        await expect(classicRefusal).toBeVisible();
        const classicRefusalPaint = await readElementPaint(classicRefusal);
        expect(
          rgbMatches(classicRefusalPaint.text, dangerRgb),
          `${scheme} classic refusal alert uses danger role`
        ).toBe(true);
        expect(
          wcagContrast(classicRefusalPaint.text, classicRefusalPaint.background)
        ).toBeGreaterThanOrEqual(TEXT_CONTRAST_MIN);
        const classicFieldPaint = await readElementPaint(classicField);
        expect(
          rgbMatches(classicFieldPaint.borderTop, borderStrongRgb),
          `${scheme} classic shared field border uses border-strong role`
        ).toBe(true);
        expect(
          wcagContrast(classicFieldPaint.text, classicFieldPaint.background)
        ).toBeGreaterThanOrEqual(TEXT_CONTRAST_MIN);
      } finally {
        await page.close();
      }
    }
  } finally {
    await alice.close();
  }
});
