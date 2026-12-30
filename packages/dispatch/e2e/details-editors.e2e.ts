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
import { gotoIssue, marginShell, openDetails } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const PLACES = [
  { details: 384, viewport: { height: 900, width: 1280 } },
  { details: 280, viewport: { height: 900, width: 1280 } },
  { details: 384, viewport: { height: 844, width: 360 } },
] as const;

type Place = { readonly details: number; readonly viewport: { height: number; width: number } };

const EDITORS = [
  { label: PROPERTY_LABELS.route, save: CONTROL_LABELS.save_route },
  { label: PROPERTY_LABELS.parent, save: CONTROL_LABELS.save_parent },
  { label: PROPERTY_LABELS.blocked_by, save: CONTROL_LABELS.save_blocked_by },
] as const;

const POINTERS = [
  { apart: 8, hasTouch: false, pointer: "a mouse" },
  { apart: 16, hasTouch: true, pointer: "a touch screen" },
] as const;

async function openIssueWithDetails(page: Page, key: string, details: number): Promise<void> {
  await withIssuePage(page.context(), "alice");
  await page.addInitScript((width) => {
    localStorage.setItem("dispatch.shell.margin-width:alice", String(width));
  }, details);
  await gotoIssue(page, buildIssuePath({ key, kind: "issue" }));
  await openDetails(page);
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

async function expectPointer(page: Page, hasTouch: boolean): Promise<void> {
  expect(
    await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
    "UNKNOWN: (any-pointer: coarse) does not say which pointer this page has"
  ).toBe(hasTouch);
}

function pressesOnWrongControl(row: Locator): Promise<string[]> {
  return row.evaluate((element) => {
    const nameOf = (control: Element | null) =>
      control === null ? "nothing" : (control.getAttribute("aria-label") ?? control.textContent);
    const near = element.closest("[data-margin-section]") ?? element;
    const controls = [...near.querySelectorAll("a[href], button, input")];
    element.scrollIntoView({ block: "center" });
    const wrong = new Set<string>();
    for (const control of controls) {
      const box = control.getBoundingClientRect();
      for (const across of [0.02, 0.25, 0.5, 0.75, 0.98]) {
        for (const down of [0.05, 0.5, 0.95]) {
          const hit =
            document
              .elementFromPoint(box.left + box.width * across, box.top + box.height * down)
              ?.closest("a[href], button, input") ?? null;
          if (hit === control || hit === null) continue;
          if (!element.contains(hit) && !element.contains(control)) continue;
          wrong.add(`${nameOf(hit)} takes a press on ${nameOf(control)}`);
        }
      }
    }
    return [...wrong];
  });
}

async function editorFaults(
  page: Page,
  key: string,
  hasTouch: boolean,
  places: readonly Place[],
  drawn: string[]
): Promise<string[]> {
  const faults: string[] = [];
  for (const { details, viewport } of places) {
    await page.setViewportSize(viewport);
    await openIssueWithDetails(page, key, details);
    await expectPointer(page, hasTouch);
    for (const { label, save } of EDITORS) {
      const where = `${label}, Details ${details}, window ${viewport.width}`;
      const row = await openEditor(page, key, label);
      const shell = await marginShell(page).evaluate((element) => {
        const left = element.getBoundingClientRect().left + element.clientLeft;
        const font = getComputedStyle(document.documentElement).fontSize;
        return {
          font,
          left,
          right: left + element.clientWidth,
          scrolls: element.scrollWidth - element.clientWidth,
          width: element.clientWidth,
        };
      });
      const box = await row.getByRole("textbox").boundingBox();
      drawn.push(`${where}: ${JSON.stringify(shell)} box ${JSON.stringify(box)}`);
      if (shell.scrolls > 0) faults.push(`${where}: Details scrolls ${shell.scrolls} px`);
      for (const name of [save, CONTROL_LABELS.cancel]) {
        const face = await row.getByRole("button", { exact: true, name }).boundingBox();
        const past = (face?.x ?? Number.NaN) + (face?.width ?? 0) - shell.right;
        drawn.push(`   ${name} ${JSON.stringify(face)} past ${past}`);
        if (!(past <= 0 && (face?.x ?? -1) >= shell.left)) {
          faults.push(`${where}: ${name} ends ${past} px past the edge of Details`);
        }
      }
      for (const wrong of await pressesOnWrongControl(row)) faults.push(`${where}: ${wrong}`);
      await page.keyboard.press("Escape");
      await expect(row.getByRole("textbox")).toHaveCount(0);
    }
  }
  return faults;
}

for (const { hasTouch, pointer } of POINTERS) {
  test.describe(`with ${pointer}`, () => {
    test.use({ hasTouch });

    // SLOW(>=2s): it loads the page at three widths, and opens three editors at each.
    test("each editor in Details holds its Save and Cancel whole at 384 px, at 280 px and on a phone of 360 px", async ({
      page,
    }) => {
      await createProject({ key: "CORE", name: "Core" });
      const { key } = await createIssue({ project: "CORE", title: "Configure routing" });
      const drawn: string[] = [];
      const faults = await editorFaults(page, key, hasTouch, PLACES, drawn);
      expect(faults, `DRAWN\n${drawn.join("\n")}\nEND`).toEqual(["draw"]);
    });

    test("DRAW a browser font of 32 px", async ({ baseURL, playwright }) => {
      await createProject({ key: "CORE", name: "Core" });
      const { key } = await createIssue({ project: "CORE", title: "Configure routing" });
      const large = await playwright.chromium.launch({
        args: ["--blink-settings=defaultFontSize=32"],
      });
      try {
        const context = await asUser(large, "alice", { baseURL: baseURL ?? "", hasTouch });
        const drawn: string[] = [];
        const faults = await editorFaults(
          await context.newPage(),
          key,
          hasTouch,
          [
            { details: 384, viewport: { height: 900, width: 2600 } },
            { details: 280, viewport: { height: 900, width: 2600 } },
            { details: 384, viewport: { height: 900, width: 1280 } },
            { details: 384, viewport: { height: 844, width: 360 } },
          ],
          drawn
        );
        expect(faults, `DRAWN\n${drawn.join("\n")}\nEND`).toEqual(["draw"]);
      } finally {
        await large.close();
      }
    });

    test("a press on the arrow beside a route named S opens the session, not the route's editor", async ({
      page,
    }) => {
      const session = "0192f3ac-1111-4222-8333-444455556666";
      await setLiveSessions([listedSession(session, "S")]);
      await createProject({ key: "CORE", name: "Core" });
      const { key } = await createIssue({ project: "CORE", title: "Configure routing" });
      await patchIssue(key, { route: `session:${session}` });
      await page.setViewportSize(PLACES[0].viewport);
      await openIssueWithDetails(page, key, 384);
      await expectPointer(page, hasTouch);
      const row = detailsRow(page, PROPERTY_LABELS.route);
      const name = row.locator('[data-details-opener="control"]');
      await expect(name, "the route does not draw the session's name").toHaveText("S");
      const arrow = row.getByRole("link", { name: /^Open live conversation with S/ });
      const drawn = JSON.stringify([await name.boundingBox(), await arrow.boundingBox()]);
      expect(await pressesOnWrongControl(row), `DRAWN ${drawn} END`).toEqual(["draw"]);
    });
  });
}
