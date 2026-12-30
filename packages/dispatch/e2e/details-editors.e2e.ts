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
import { gotoIssue, openDetails } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";

const DESKTOP = { height: 900, width: 1280 };
const PHONE = { height: 844, width: 360 };

const PLACES = [
  { details: 384, font: 16, viewport: DESKTOP },
  { details: 280, font: 16, viewport: DESKTOP },
  { details: 384, font: 16, viewport: PHONE },
  { details: 280, font: 32, viewport: DESKTOP },
  { details: 384, font: 32, viewport: PHONE },
];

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
  { details, hasTouch }: { readonly details: number; readonly hasTouch: boolean }
): Promise<void> {
  await withIssuePage(page.context(), "alice");
  await page.addInitScript((width) => {
    localStorage.setItem("dispatch.shell.margin-width:alice", String(width));
  }, details);
  await gotoIssue(page, buildIssuePath({ key, kind: "issue" }));
  await openDetails(page);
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

    // SLOW(>=2s): it loads the page in five places, and opens three editors in each.
    test("each editor in Details holds its Save and Cancel whole at 384 px, at 280 px, on a phone of 360 px, and with a browser font of 32 px", async ({
      page,
    }) => {
      const key = await seedIssue();
      const faults: string[] = [];
      const drawn: string[] = [];
      for (const { details, font, viewport } of PLACES) {
        await page.setViewportSize(viewport);
        await openIssueWithDetails(page, key, { details, hasTouch });
        await setDefaultFont(page, font);
        for (const { label, save } of EDITORS) {
          const where = `${label}, Details ${details}, window ${viewport.width}, font ${font}`;
          const row = await openEditor(page, key, label);
          const sheet = await page.getByTestId("margin-sheet").evaluate((element) => {
            const left = element.getBoundingClientRect().left + element.clientLeft;
            return {
              left,
              right: left + element.clientWidth,
              scrolls: element.scrollWidth - element.clientWidth,
            };
          });
          drawn.push(`${where}: ${JSON.stringify({ font: `${font}px`, ...sheet })} box ${JSON.stringify(await boxOf(row.getByRole("textbox")))}`);
          if (sheet.scrolls > 0) faults.push(`${where}: Details scrolls ${sheet.scrolls} px`);
          for (const name of [save, CONTROL_LABELS.cancel]) {
            const face = await boxOf(row.getByRole("button", { exact: true, name }));
            const past = face.x + face.width - sheet.right;
            drawn.push(`   ${name} ${JSON.stringify(face)} past ${past}`);
            if (past > 0 || face.x < sheet.left) {
              faults.push(`${where}: ${name} ends ${past} px past the edge of Details`);
            }
          }
          for (const wrong of await pressesOnWrongControl(row)) faults.push(`${where}: ${wrong}`);
          await page.keyboard.press("Escape");
          await expect(row.getByRole("textbox")).toHaveCount(0);
        }
      }
      expect(faults, `DRAWN\n${drawn.join("\n")}\nEND`).toEqual(["draw"]);
    });

    test(`the route editor's Save and Cancel stand ${apart} px apart`, async ({ page }) => {
      const key = await seedIssue();
      await openIssueWithDetails(page, key, { details: 384, hasTouch });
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
      await openIssueWithDetails(page, key, { details: 384, hasTouch });
      const row = detailsRow(page, PROPERTY_LABELS.route);
      await expect(
        row.locator('[data-details-opener="control"]'),
        "the route does not draw the session's name"
      ).toHaveText("S");
      await expect(row.getByRole("link", { name: /^Open live conversation with S/ })).toBeVisible();
      const drawn = JSON.stringify([
        await boxOf(row.locator('[data-details-opener="control"]')),
        await boxOf(row.getByRole("link", { name: /^Open live conversation with S/ })),
      ]);
      expect(await pressesOnWrongControl(row), `DRAWN ${drawn} END`).toEqual(["draw"]);
    });
  });
}
