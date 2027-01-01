/**
 * @stack real rows open the editors of the new issue page's Details on Dispatch's own issues and
 * read where the browser draws their buttons, and which control takes a press at each point
 */
import { blockedByControlName } from "../web/src/features/issue-page/details-names";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { listedSession, setLiveSessions } from "./agents";
import { claimIssue, createIssue, createProject, patchIssue } from "./api";
import { setDefaultFont } from "./default-font";
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";

const DESKTOP = { height: 900, width: 1280 };
const PHONE = { height: 844, width: 360 };

interface Place {
  readonly details: number;
  readonly font: number;
  readonly viewport: { readonly height: number; readonly width: number };
}

const PLACES: readonly Place[] = [
  { details: 384, font: 16, viewport: DESKTOP },
  { details: 280, font: 16, viewport: DESKTOP },
  { details: 360, font: 16, viewport: PHONE },
  { details: 384, font: 12, viewport: DESKTOP },
  { details: 384, font: 32, viewport: DESKTOP },
  { details: 280, font: 32, viewport: DESKTOP },
  { details: 360, font: 32, viewport: PHONE },
];

const USUAL = { details: 384, font: 16, viewport: DESKTOP } as const;

const EDITORS = [
  { label: PROPERTY_LABELS.route, save: CONTROL_LABELS.save_route },
  { label: PROPERTY_LABELS.parent, save: CONTROL_LABELS.save_parent },
  { label: PROPERTY_LABELS.blocked_by, save: CONTROL_LABELS.save_blocked_by },
] as const;

const POINTERS = [
  { apart: 8, hasTouch: false, pointer: "a mouse" },
  { apart: 16, hasTouch: true, pointer: "a touch screen" },
] as const;

const FACE_POINTS = [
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

async function seedIssue(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  return (await createIssue({ project: "CORE", title: "Configure routing" })).key;
}

async function openIssueWithDetails(
  page: Page,
  key: string,
  { details, font, viewport }: Place,
  hasTouch: boolean
): Promise<void> {
  await page.setViewportSize(viewport);
  await withIssuePage(page.context(), "alice");
  await page.addInitScript((width) => {
    localStorage.setItem("dispatch.shell.margin-width:alice", String(width));
  }, details);
  await gotoIssue(page, buildIssuePath({ key, kind: "issue" }));
  await openDetails(page);
  await setDefaultFont(page, font);
  expect((await boxOf(marginShell(page))).width, "the width of Details").toBe(details);
  expect(
    await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
    "UNKNOWN: (any-pointer: coarse) does not say which pointer this page has"
  ).toBe(hasTouch);
}

async function openEditor(page: Page, key: string, label: string): Promise<Locator> {
  const row = detailsRow(page, label);
  const opener =
    label === PROPERTY_LABELS.blocked_by
      ? row.getByRole("button", { name: blockedByControlName(key, 0) })
      : row.locator('[data-details-opener="control"]');
  await opener.press("Enter");
  await expect(row.getByRole("textbox"), `the ${label} editor did not open`).toBeFocused();
  return row;
}

function detailsSheet(page: Page): Promise<{ left: number; right: number; scrolls: number }> {
  return page.getByTestId("margin-sheet").evaluate((element) => {
    const left = element.getBoundingClientRect().left + element.clientLeft;
    return {
      left,
      right: left + element.clientWidth,
      scrolls: element.scrollWidth - element.clientWidth,
    };
  });
}

async function boxOf(control: Locator) {
  const box = await control.boundingBox();
  if (box === null) throw new Error(`No visible box for ${control}`);
  return box;
}

function pressesOnWrongControl(row: Locator): Promise<string[]> {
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
        if (hit === null && element.contains(control)) {
          wrong.add(`UNKNOWN: a point of ${nameOf(control)} is under no control`);
        }
        if (hit === control || hit === null) continue;
        if (!element.contains(hit) && !element.contains(control)) continue;
        wrong.add(`${nameOf(hit)} takes a press on ${nameOf(control)}`);
      }
    }
    return [...wrong];
  }, FACE_POINTS);
}

for (const { apart, hasTouch, pointer } of POINTERS) {
  test.describe(`with ${pointer}`, () => {
    test.use({ hasTouch, viewport: DESKTOP });

    // SLOW(>=2s): it loads the page in seven places, and opens three editors in each.
    test("each editor in Details holds its Save and Cancel whole at 384 px, at 280 px, on a phone of 360 px, and with a browser font of 12 px and of 32 px", async ({
      page,
    }) => {
      const key = await seedIssue();
      const faults: string[] = [];
      for (const place of PLACES) {
        const { details, font, viewport } = place;
        await openIssueWithDetails(page, key, place, hasTouch);
        for (const { label, save } of EDITORS) {
          const where = `${label}, Details ${details}, window ${viewport.width}, font ${font}`;
          const closed = await detailsSheet(page);
          const row = await openEditor(page, key, label);
          const sheet = await detailsSheet(page);
          if (sheet.scrolls > (font > 16 ? closed.scrolls : 0)) {
            faults.push(`${where}: Details scrolls ${sheet.scrolls} px sideways`);
          }
          for (const name of [save, CONTROL_LABELS.cancel]) {
            const face = await boxOf(row.getByRole("button", { exact: true, name }));
            const past = face.x + face.width - sheet.right;
            if (past > 0 || face.x < sheet.left) {
              faults.push(`${where}: ${name} ends ${past} px past the edge of Details`);
            }
          }
          for (const wrong of await pressesOnWrongControl(row)) faults.push(`${where}: ${wrong}`);
          await page.keyboard.press("Escape");
          await expect(row.getByRole("textbox")).toHaveCount(0);
        }
      }
      expect(faults).toEqual([]);
    });

    test(`the route editor's Save and Cancel stand ${apart} px apart`, async ({ page }) => {
      const key = await seedIssue();
      await openIssueWithDetails(page, key, USUAL, hasTouch);
      const row = await openEditor(page, key, PROPERTY_LABELS.route);
      const [save, cancel] = await Promise.all(
        [CONTROL_LABELS.save_route, CONTROL_LABELS.cancel].map((name) =>
          boxOf(row.getByRole("button", { exact: true, name }))
        )
      );
      expect(Math.round((cancel?.x ?? 0) - (save?.x ?? 0) - (save?.width ?? 0))).toBe(apart);
    });

    test("a press on the arrow beside a route named S opens the session, not the route's editor", async ({
      page,
    }) => {
      const session = "0192f3ac-1111-4222-8333-444455556666";
      await setLiveSessions([listedSession(session, "S")]);
      const key = await seedIssue();
      await patchIssue(key, { route: `session:${session}` });
      const row = detailsRow(page, PROPERTY_LABELS.route);
      for (const place of [USUAL, { details: 280, font: 24, viewport: DESKTOP }]) {
        const where = `Details ${place.details}, font ${place.font}`;
        await openIssueWithDetails(page, key, place, hasTouch);
        await expect(
          row.locator('[data-details-opener="control"]'),
          "the route does not draw the session's name"
        ).toHaveText("S");
        const arrow = await boxOf(
          row.getByRole("link", { name: /^Open live conversation with S/ })
        );
        const { right } = await detailsSheet(page);
        expect(arrow.x + arrow.width, `${where}: the arrow's right edge`).toBeLessThanOrEqual(
          right
        );
        expect(await pressesOnWrongControl(row), where).toEqual([]);
      }
    });
  });
}

// SLOW(>=2s): it loads the page in two places with a large font.
test("with a browser font of 32 px the buttons of Parent, Blocked by and Claimed by end inside Details", async ({
  page,
}) => {
  const key = await seedIssue();
  const parent = await createIssue({ project: "CORE", title: "Move every mirror" });
  const blocker = await createIssue({ project: "CORE", title: "Agree on the store" });
  await patchIssue(key, { blocked_by: [blocker.key], parent: parent.key });
  await claimIssue(key);
  const faults: string[] = [];
  for (const place of [
    { details: 280, font: 32, viewport: DESKTOP },
    { details: 360, font: 32, viewport: PHONE },
  ]) {
    await openIssueWithDetails(page, key, place, false);
    const details = marginShell(page);
    const { right } = await detailsSheet(page);
    for (const name of [
      CONTROL_LABELS.edit_parent,
      blockedByControlName(key, 1),
      `Release the claim on ${key}`,
    ]) {
      const face = await boxOf(details.getByRole("button", { exact: true, name }));
      const past = face.x + face.width - right;
      if (past > 0) faults.push(`Details ${place.details}: ${name} ends ${past} px past the edge`);
    }
  }
  expect(faults).toEqual([]);
});
