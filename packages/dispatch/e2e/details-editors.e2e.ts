/**
 * @stack real rows open the editors of the new issue page's Details on Dispatch's own issues and
 * read where the browser draws their buttons, and which control takes a press at each point
 */
import { blockedByControlName } from "../web/src/features/issue-page/details-names";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { listedSession, setLiveSessions } from "./agents";
import { createIssue, createProject, patchIssue } from "./api";
import { setDefaultFont } from "./default-font";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";

const PLACES = [
  [384, 16, 1280],
  [280, 16, 1280],
  [384, 16, 1440],
  [360, 16, 360],
  [390, 16, 390],
  [384, 12, 1280],
  [280, 24, 1280],
  [384, 32, 1280],
  [280, 32, 1280],
  [360, 32, 360],
] as const;

const EDITORS = [
  { label: PROPERTY_LABELS.route, save: CONTROL_LABELS.save_route },
  { label: PROPERTY_LABELS.parent, save: CONTROL_LABELS.save_parent },
  { label: PROPERTY_LABELS.blocked_by, save: CONTROL_LABELS.save_blocked_by },
] as const;

const POINTS = [
  [0.02, 0.5],
  [0.98, 0.5],
  [0.5, 0.05],
  [0.5, 0.95],
  [0.2, 0.2],
  [0.8, 0.2],
  [0.2, 0.8],
  [0.8, 0.8],
  [0.5, 0.5],
];

async function openIt(page: Page, key: string, [details, font, width]: readonly [number, number, number]) {
  await page.setViewportSize({ height: width < 768 ? 844 : 900, width });
  await withIssuePage(page.context(), "alice");
  await page.addInitScript((stored) => {
    localStorage.setItem("dispatch.shell.margin-width:alice", String(stored));
  }, details);
  await gotoIssue(page, buildIssuePath({ key, kind: "issue" }));
  await openDetails(page);
  await setDefaultFont(page, font);
}

const round = (value: number) => Math.round(value * 10) / 10;

async function rect(control: Locator) {
  return control.evaluate((element) => {
    const { height, width, x, y } = element.getBoundingClientRect();
    const before = getComputedStyle(element, "::before");
    return { height, press: before.position === "absolute" ? `${before.width} ${before.height}` : "none", width, x, y };
  });
}

function wrongPresses(row: Locator): Promise<string[]> {
  return row.evaluate((element, points) => {
    const nameOf = (control: Element | null) =>
      control === null ? "nothing" : (control.getAttribute("aria-label") ?? control.textContent);
    const near = element.closest("[data-margin-section]") ?? element;
    const controls = [...near.querySelectorAll("a[href], button, input")];
    element.scrollIntoView({ block: "center" });
    const wrong = new Set<string>();
    for (const control of controls) {
      const box = control.getBoundingClientRect();
      for (const [across = 0, down = 0] of points) {
        const hit =
          document
            .elementFromPoint(box.left + box.width * across, box.top + box.height * down)
            ?.closest("a[href], button, input") ?? null;
        if (hit === control || hit === null) continue;
        if (!element.contains(hit) && !element.contains(control)) continue;
        wrong.add(`${nameOf(hit)} takes a press on ${nameOf(control)}`);
      }
    }
    return [...wrong];
  }, POINTS);
}

const activeName = (page: Page) =>
  page.evaluate(() => {
    const { activeElement } = document;
    return activeElement === null || activeElement === document.body
      ? "BODY"
      : `${activeElement.tagName} ${activeElement.getAttribute("aria-label") ?? activeElement.id} ${(activeElement.textContent ?? "").slice(0, 24)} tabindex=${activeElement.getAttribute("tabindex")}`;
  });

for (const hasTouch of [false, true]) {
  test.describe(hasTouch ? "touch" : "mouse", () => {
    test.use({ hasTouch, viewport: { height: 900, width: 1280 } });

    test("draw the editors", async ({ page }) => {
      test.setTimeout(240_000);
      await createProject({ key: "CORE", name: "Core" });
      const { key } = await createIssue({ project: "CORE", title: "Configure routing" });
      const drawn: string[] = [];
      for (const place of PLACES) {
        await openIt(page, key, place);
        const shell = await rect(marginShell(page));
        const sheetOf = () =>
          page.getByTestId("margin-sheet").evaluate((element) => ({
            right: element.getBoundingClientRect().left + element.clientLeft + element.clientWidth,
            scrolls: element.scrollWidth - element.clientWidth,
          }));
        drawn.push(`# details ${place[0]} font ${place[1]} window ${place[2]}: shell ${round(shell.width)}`);
        for (const { label, save } of EDITORS) {
          const row = detailsRow(page, label);
          const closed = await sheetOf();
          const opener =
            label === PROPERTY_LABELS.blocked_by
              ? row.getByRole("button", { name: blockedByControlName(key, 0) })
              : row.locator('[data-details-opener="control"]');
          await opener.press("Enter");
          const box = row.getByRole("textbox");
          await expect(box).toBeFocused();
          const sheet = await sheetOf();
          const form = await rect(row.locator("form"));
          const field = await rect(box);
          const line = [];
          for (const name of [save, CONTROL_LABELS.cancel]) {
            const face = await rect(row.getByRole("button", { exact: true, name }));
            line.push(
              `${name} x${round(face.x - field.x)} y${round(face.y - field.y - field.height)} ${round(face.width)}x${round(face.height)} press ${face.press} past ${round(face.x + face.width - sheet.right)}`
            );
          }
          drawn.push(
            `  ${label}: form ${round(form.width)}x${round(form.height)} box h${round(field.height)} scrolls ${closed.scrolls}>${sheet.scrolls} | ${line.join(" | ")} | wrong ${JSON.stringify(await wrongPresses(row))}`
          );
          await page.keyboard.press("Escape");
          await expect(box).toHaveCount(0);
        }
      }
      expect(drawn.join("\n"), "DRAWN").toBe("");
    });

    test("draw the arrow", async ({ page }) => {
      const session = "0192f3ac-1111-4222-8333-444455556666";
      await setLiveSessions([listedSession(session, "S")]);
      await createProject({ key: "CORE", name: "Core" });
      const { key } = await createIssue({ project: "CORE", title: "Configure routing" });
      await patchIssue(key, { route: `session:${session}` });
      const drawn: string[] = [];
      for (const place of [
        [384, 16, 1280],
        [280, 16, 1280],
        [280, 24, 1280],
        [280, 32, 1280],
        [360, 32, 360],
      ] as const) {
        await openIt(page, key, place);
        const row = detailsRow(page, PROPERTY_LABELS.route);
        const name = await rect(row.locator('[data-details-opener="control"]'));
        const arrow = await rect(row.getByRole("link", { name: /^Open live conversation with S/ }));
        const right = await page
          .getByTestId("margin-sheet")
          .evaluate((element) => element.getBoundingClientRect().left + element.clientLeft + element.clientWidth);
        drawn.push(
          `details ${place.join("/")}: name ${round(name.width)}x${round(name.height)} press ${name.press} arrow +${round(arrow.x - name.x)} ${round(arrow.width)}x${round(arrow.height)} past ${round(arrow.x + arrow.width - right)} wrong ${JSON.stringify(await wrongPresses(row))}`
        );
      }
      expect(drawn.join("\n"), "DRAWN").toBe("");
    });
  });
}

test("draw a close made elsewhere", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "Configure routing" });
  await openIt(page, key, [384, 16, 1280]);
  const drawn: string[] = [];
  const row = detailsRow(page, PROPERTY_LABELS.route);
  const control = row.locator('[data-details-opener="control"]');
  await control.focus();
  await patchIssue(key, { status: "done" });
  await expect
    .poll(() => control.evaluate((it) => it.matches(':disabled, [aria-disabled="true"]')))
    .toBe(true);
  await page.waitForTimeout(300);
  drawn.push(`after the close: ${await activeName(page)}`);
  await page.keyboard.press("Tab");
  drawn.push(`Tab: ${await activeName(page)}`);
  await page.keyboard.press("Shift+Tab");
  drawn.push(`Shift+Tab: ${await activeName(page)}`);
  await patchIssue(key, { status: "todo" });
  await expect
    .poll(() => control.evaluate((it) => it.matches(':disabled, [aria-disabled="true"]')))
    .toBe(false);
  await control.press("Enter");
  const box = row.getByRole("textbox");
  await expect(box).toBeFocused();
  await patchIssue(key, { status: "done" });
  await expect
    .poll(() => box.evaluate((it) => it.matches(':disabled, [aria-disabled="true"]')))
    .toBe(true);
  await page.waitForTimeout(300);
  drawn.push(`box after the close: ${await activeName(page)}`);
  await page.keyboard.press("Tab");
  drawn.push(`Tab: ${await activeName(page)}`);
  await page.keyboard.press("Shift+Tab");
  drawn.push(`Shift+Tab: ${await activeName(page)}`);
  expect(drawn.join("\n"), "DRAWN").toBe("");
});
