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
import { seedWholeIssue } from "./issue-layout-seed";
import { contentsPane, gotoIssue, presetCount } from "./issue-page";
import { DESKTOP, expectOpeningLanded, readBoxPixels } from "./issue-page-g";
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
          expect(
            svgPaint.shapeColours.every(
              (colour) => wcagContrast(colour, svgPaint.background) >= SHAPE_CONTRAST_MIN
            ),
            `${scheme} ${item.state}: every SVG stroke/fill contrast >= ${SHAPE_CONTRAST_MIN}`
          ).toBe(true);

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

        for (const context of ["new", "old"] as const) {
          const at = `${scheme} ${context === "new" ? "inside" : "outside"} NoTooltips`;
          if (context === "new") {
            await gotoIssue(page, `/issues/${issue.key}/decisions?issue_page=new`);
            await expectOpeningLanded(page);
          } else {
            await page.goto(`/issues/${issue.key}/spec?issue_page=old`);
            const decisionsTab = page.getByRole("tab", { name: /^Decisions/ });
            await expect(decisionsTab).toBeVisible();
            await decisionsTab.click();
          }
          const changeButton = page.getByRole("button", {
            exact: true,
            name: CONTROL_LABELS.change_decision,
          });
          await expect(changeButton).toHaveCount(1);
          await changeButton.click();
          const field = page.getByRole("textbox", {
            exact: true,
            name: CONTROL_LABELS.your_change,
          });
          await expect(field).toBeVisible();
          const form = field.locator("xpath=ancestor::form[1]");
          const label = form.locator("label", { hasText: CONTROL_LABELS.your_change });
          await expect(label).toHaveCount(1);
          await expect(label).toBeVisible();
          if (context === "new") expect(await form.locator("[title]").count()).toBe(0);
          const sendButton = form.getByRole("button", {
            exact: true,
            name: CONTROL_LABELS.send_change,
          });
          const cancelButton = form.getByRole("button", {
            exact: true,
            name: CONTROL_LABELS.cancel,
          });
          await field.fill("Keep one preset.");
          await sendButton.click();
          await page.mouse.move(0, 0);
          const refusal = form.getByRole("alert");
          await expect(refusal).toHaveText(
            context === "new" ? "Could not send the change." : "the quote is not in the document"
          );
          await expect(field).toHaveValue("Keep one preset.");
          const quote = form.getByTestId("decision-quote");
          await expect(quote).toContainText("The presets are queries over the one tree.");

          for (const [name, carrier, role] of [
            ["Your change", label, context === "new" ? "text-muted" : "text"],
            ["quote words", quote, context === "new" ? "text" : "text-muted"],
            ["refusal", refusal, "danger"],
          ] as const) {
            await carrier.scrollIntoViewIfNeeded();
            const paint = await readElementPaint(carrier);
            expect(
              rgbMatches(paint.text, canonicalRoleRgb(role, scheme)),
              `${at}: ${name} uses ${role}`
            ).toBe(true);
            expect(
              wcagContrast(paint.text, paint.background),
              `${at}: ${name} text contrast`
            ).toBeGreaterThanOrEqual(TEXT_CONTRAST_MIN);
            if (name === "quote words") {
              expect(paint.borderWidthLeft, `${at}: decorative quote rule exists`).toBeGreaterThan(
                0
              );
              expect(
                rgbMatches(paint.borderLeft, canonicalRoleRgb("border", scheme)),
                `${at}: decorative quote rule uses border`
              ).toBe(true);
            }
          }

          for (const [name, button, primary] of [
            ["Cancel", cancelButton, false],
            ["Send change", sendButton, context === "old"],
          ] as const) {
            await button.scrollIntoViewIfNeeded();
            const paint = await readElementPaint(button);
            const fill = canonicalRoleRgb(primary ? "primary" : "surface", scheme);
            expect(rgbMatches(paint.background, fill), `${at}: ${name} fill`).toBe(true);
            expect(
              rgbMatches(paint.text, canonicalRoleRgb(primary ? "on-primary" : "text", scheme)),
              `${at}: ${name} ink`
            ).toBe(true);
            expect(
              wcagContrast(paint.text, paint.background),
              `${at}: ${name} text contrast`
            ).toBeGreaterThanOrEqual(TEXT_CONTRAST_MIN);
            expect(paint.borderWidthTop, `${at}: ${name} border exists`).toBeGreaterThan(0);
            expect(
              rgbMatches(
                paint.borderTop,
                canonicalRoleRgb(primary ? "primary" : "border-strong", scheme)
              ),
              `${at}: ${name} border`
            ).toBe(true);
            const boundaryGround = primary
              ? (await readElementPaint(button.locator(".."))).background
              : paint.background;
            expect(
              wcagContrast(primary ? paint.background : paint.borderTop, boundaryGround),
              `${at}: ${name} boundary contrast`
            ).toBeGreaterThanOrEqual(SHAPE_CONTRAST_MIN);
          }

          await field.scrollIntoViewIfNeeded();
          const fieldPaint = await readElementPaint(field);
          expect(
            rgbMatches(fieldPaint.background, canonicalRoleRgb("bg", scheme)),
            `${at}: shared field fill uses bg`
          ).toBe(true);
          expect(
            rgbMatches(fieldPaint.text, canonicalRoleRgb("text", scheme)),
            `${at}: shared field ink uses text`
          ).toBe(true);
          expect(fieldPaint.borderWidthTop, `${at}: shared field border exists`).toBeGreaterThan(0);
          expect(
            rgbMatches(fieldPaint.borderTop, canonicalRoleRgb("border-strong", scheme)),
            `${at}: shared field border uses border-strong`
          ).toBe(true);
          expect(
            wcagContrast(fieldPaint.text, fieldPaint.background),
            `${at}: shared field text contrast`
          ).toBeGreaterThanOrEqual(TEXT_CONTRAST_MIN);
          expect(
            wcagContrast(fieldPaint.borderTop, fieldPaint.background),
            `${at}: shared field boundary contrast`
          ).toBeGreaterThanOrEqual(SHAPE_CONTRAST_MIN);

          await field.click();
          await page.keyboard.press("Tab");
          await expect(sendButton).toBeFocused();
          await page.keyboard.press("Shift+Tab");
          await expect(field).toBeFocused();
          expect(await field.evaluate((element) => element.matches(":focus-visible"))).toBe(true);
          const focusedPaint = await readElementPaint(field);
          const fieldGround = await readElementPaint(field.locator(".."));
          expect(focusedPaint.outlineStyle, `${at}: keyboard focus outline is drawn`).toBe("solid");
          expect(
            focusedPaint.outlineWidth,
            `${at}: keyboard focus outline width`
          ).toBeGreaterThanOrEqual(2);
          expect(
            rgbMatches(focusedPaint.outline, canonicalRoleRgb("accent", scheme)),
            `${at}: keyboard focus outline uses accent`
          ).toBe(true);
          expect(
            wcagContrast(focusedPaint.outline, fieldGround.background),
            `${at}: keyboard focus outline contrast`
          ).toBeGreaterThanOrEqual(SHAPE_CONTRAST_MIN);
        }
      } finally {
        await page.close();
      }
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a real issue is scrolled across each sticky threshold and width, with paired edge pixels.
test("the sticky identity header paints its lower edge and soft shadow at the exact scroll and width transitions", async ({
  browser,
}) => {
  const seeded = await seedWholeIssue();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(DESKTOP);
    await setScheme(page, "light");
    await gotoIssue(page, `/issues/${seeded.key}/conversation?issue_page=new`);
    await expectOpeningLanded(page);
    const header = page.locator("[data-issue-header]");
    const band = header.locator("[data-identity-block]");
    await expect(band).toHaveCount(1);
    const root = page.locator("[data-issue-page]");
    for (const width of [1440, 761, 760, 390]) {
      await page.setViewportSize({ width, height: 900 });
      for (const y of [0, 1, 20, 40, 41, 320]) {
        const sticky = width > 760;
        const edged = sticky && y > 0;
        const condensed = sticky && y > 40;
        const at = `${width} px wide, ${y} px scrolled`;
        await page.evaluate((top) => window.scrollTo({ top, behavior: "instant" }), y);
        await expect.poll(() => page.evaluate(() => scrollY), { message: at }).toBe(y);
        await expect(header, at).toHaveAttribute("data-condensed", String(condensed));
        await expect
          .poll(
            () =>
              band.evaluate((element) => {
                const style = getComputedStyle(element);
                const canvas = document.createElement("canvas");
                canvas.width = 1;
                canvas.height = 1;
                const parser = canvas.getContext("2d", { willReadFrequently: true });
                if (parser === null) throw new Error("the shadow sample has no colour parser");
                const shadows = (
                  style.boxShadow === "none" ? [] : style.boxShadow.split(/,(?![^(]*\))/u)
                ).flatMap((shadow) => {
                  const colour = shadow.match(
                    /(?:rgba?\([^)]*\)|color\([^)]*\)|oklch\([^)]*\))/u
                  )?.[0];
                  if (colour === undefined || !CSS.supports("color", colour)) {
                    throw new Error(`unsupported shadow colour: ${shadow}`);
                  }
                  parser.clearRect(0, 0, 1, 1);
                  parser.fillStyle = colour;
                  parser.fillRect(0, 0, 1, 1);
                  if (parser.getImageData(0, 0, 1, 1).data[3] === 0) return [];
                  return [
                    [...shadow.matchAll(/(-?\d+(?:\.\d+)?)px/gu)].map((part) => Number(part[1])),
                  ];
                });
                return {
                  sticky: style.position === "sticky",
                  shadows,
                  hasBackgroundImage: style.backgroundImage !== "none",
                  hasMaskImage: style.maskImage !== "none" && style.maskImage !== "",
                };
              }),
            { message: `${at}: actual lower-edge and shadow geometry` }
          )
          .toEqual({
            sticky,
            hasBackgroundImage: false,
            hasMaskImage: false,
            shadows: condensed
              ? [
                  [0, 1, 0, 0],
                  [0, 8, 24, 0],
                ]
              : edged
                ? [[0, 1, 0, 0]]
                : [],
          });
        const box = await band.boundingBox();
        expect(box, `${at}: identity band has a rendered box`).not.toBeNull();
        if (box === null) throw new Error(`${at}: no identity band`);
        if (sticky) expect(box.y, `${at}: band stays at the screen's top`).toBe(0);
        else expect(box.y, `${at}: band scrolls away`).toBe(y === 0 ? 0 : -y);
        const bottom = Math.ceil(box.y + box.height);
        if (bottom < 0) {
          expect(sticky, `${at}: only a nonsticky band can leave the screen`).toBe(false);
          continue;
        }
        const clip = {
          x: Math.floor(box.x + box.width - 48),
          y: bottom,
          width: 32,
          height: 12,
        };
        const painted = await readBoxPixels(root, clip);
        const originalStyle = await band.getAttribute("style");
        let unshadowed: readonly number[];
        try {
          await band.evaluate((element) =>
            (element as HTMLElement).style.setProperty("box-shadow", "none", "important")
          );
          unshadowed = (await readBoxPixels(root, clip)).pixels;
        } finally {
          await band.evaluate((element, original) => {
            if (original === null) element.removeAttribute("style");
            else element.setAttribute("style", original);
          }, originalStyle);
        }
        const changedRows = Array.from({ length: clip.height }, () => 0);
        let borderPixels = 0;
        for (let pixel = 0; pixel < clip.width * clip.height; pixel += 1) {
          const offset = pixel * 4;
          const rgb = painted.pixels.slice(offset, offset + 3);
          const row = Math.floor(pixel / clip.width);
          if (row === 0 && rgbMatches(rgb, canonicalRoleRgb("border", "light"))) borderPixels += 1;
          if (rgb.some((channel, index) => channel !== unshadowed[offset + index])) {
            changedRows[row] = (changedRows[row] ?? 0) + 1;
          }
        }
        if (edged) {
          expect(
            borderPixels,
            `${at}: canonical border pixels draw the lower edge`
          ).toBeGreaterThanOrEqual(clip.width / 2);
          expect(changedRows[0], `${at}: the lower edge changes actual pixels`).toBeGreaterThan(0);
        } else {
          expect(changedRows, `${at}: no painted sticky edge`).toEqual(
            Array.from({ length: clip.height }, () => 0)
          );
        }
        const belowEdge = changedRows.slice(2).reduce((sum, count) => sum + count, 0);
        if (condensed) {
          expect(
            belowEdge,
            `${at}: the soft shadow paints below the one-pixel edge`
          ).toBeGreaterThan(0);
        } else {
          expect(belowEdge, `${at}: no soft shadow below the edge`).toBe(0);
        }
      }
    }
  } finally {
    await alice.close();
  }
});
