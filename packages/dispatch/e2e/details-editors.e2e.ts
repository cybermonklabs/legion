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

test("DRAW what is wide in Details at 32 px", async ({ page }) => {
  const key = await seedIssue();
  const drawn: string[] = [];
  for (const { details, font, viewport } of PLACES.filter((place) => place.font === 32)) {
    await page.setViewportSize(viewport);
    await openIssueWithDetails(page, key, { details, hasTouch: false });
    await setDefaultFont(page, font);
    drawn.push(
      `== ${details} ${viewport.width}`,
      ...(await page.getByTestId("margin-sheet").evaluate((sheet) => {
        const edge = sheet.getBoundingClientRect().left + sheet.clientLeft + sheet.clientWidth;
        const lines = [`scrolls ${sheet.scrollWidth - sheet.clientWidth}`];
        for (const element of sheet.querySelectorAll("*")) {
          const { right, width } = element.getBoundingClientRect();
          if (right <= edge) continue;
          const row = element.closest("[data-details-property]")?.getAttribute("data-details-property");
          lines.push(
            `${Math.round(right - edge)} past, ${Math.round(width)} wide, row ${row}: ${element.tagName} "${(element.getAttribute("aria-label") ?? element.textContent ?? "").slice(0, 50)}" ${element.className}`.slice(0, 330)
          );
        }
        return lines;
      }))
    );
  }
  expect(drawn, `DRAWN\n${drawn.join("\n")}\nEND`).toEqual(["draw"]);
});
