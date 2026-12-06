/** What drives the machine pages in a browser and measures their drawings, and the seeding of the
 *  real-stack rows.
 *
 *  Two spec files share this: `machines.e2e.ts`, whose rows read a drawing against the clock,
 *  and `machines.stub.e2e.ts`, whose rows read only what the page draws from a fixed answer
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The layout strings, the cells
 *  they name and the sessions placed in them are in `machine-sessions.ts`, which loads no
 *  Playwright, so the stubbed rows' states (`e2e/stub/answers/states/machines.ts`) make their
 *  sessions with the functions the seed here calls, and every row measures its drawing against
 *  the cells of the layouts it seeded.
 */
import { expect, type Locator, type Page } from "@playwright/test";

import { setLiveSessions } from "./agents";
import {
  type Cell,
  drawnMachineSessions,
  type WindowSize,
  widthMachineSessions,
} from "./machine-sessions";

export async function openMachine(page: Page, host: string): Promise<void> {
  await page.goto(`/machines/${encodeURIComponent(host)}`);
  await expect(page.getByRole("heading", { level: 1, name: host })).toBeVisible();
}

/**
 * Every drawn pane box of `drawing` (one `window-drawing` section), as a share of that
 * drawing's own box, against the share the seeded layout gives it - the check's "within one
 * percent", read as one percent of the expected share. Each pane sits at the layout's own
 * percentages with no border, padding or margin on the measured box, so what is compared is the
 * geometry and nothing else. The boxes are asserted to be in the layout's own order first, so a
 * drawing that holds the right rectangles in the wrong order fails here rather than passing.
 */
export async function assertPaneProportions(
  drawing: Locator,
  cells: readonly Cell[],
  size: WindowSize
): Promise<void> {
  const layout = drawing.locator('[data-testid="window-layout"]');
  await expect(layout).toBeVisible();
  // The wait above drew the layout, and a drawn element has a box, so the box is there.
  const whole = await layout.boundingBox();
  if (whole === null) throw new Error("the drawing has no box");
  const boxes = drawing.locator('[data-testid="window-pane"]');
  expect(await boxes.evaluateAll((panes) => panes.map((pane) => pane.dataset.pane))).toEqual(
    cells.map((cell) => cell.paneId)
  );
  for (const cell of cells) {
    const pane = drawing.locator(`[data-testid="window-pane"][data-pane="${cell.paneId}"]`);
    await expect(pane).toBeVisible();
    // The wait above drew the pane, and a drawn element has a box, so the box is there.
    const box = await pane.boundingBox();
    if (box === null) throw new Error(`pane ${cell.paneId} has no box`);
    const widthShare = cell.width / size.columns;
    const heightShare = cell.height / size.rows;
    expect(box.width / whole.width, `pane ${cell.paneId} width share`).toBeGreaterThanOrEqual(
      widthShare * 0.99
    );
    expect(box.width / whole.width, `pane ${cell.paneId} width share`).toBeLessThanOrEqual(
      widthShare * 1.01
    );
    expect(box.height / whole.height, `pane ${cell.paneId} height share`).toBeGreaterThanOrEqual(
      heightShare * 0.99
    );
    expect(box.height / whole.height, `pane ${cell.paneId} height share`).toBeLessThanOrEqual(
      heightShare * 1.01
    );
  }
}

// ---------------------------------------------------------------------------------------------
// k5: the machine page draws each tmux server's windows and panes.
// ---------------------------------------------------------------------------------------------

/** That machine and nothing else. */
export async function seedDrawnMachine(now: number): Promise<void> {
  await setLiveSessions(drawnMachineSessions(now));
}

// ---------------------------------------------------------------------------------------------
// k9: the drawing holds its proportions at a laptop width and a phone width.
// ---------------------------------------------------------------------------------------------

/** That machine and nothing else. */
export async function seedWidthMachine(now: number): Promise<void> {
  await setLiveSessions(widthMachineSessions(now));
}

/** The window strip, and whether it scrolls sideways inside itself. */
export async function stripScrolls(page: Page): Promise<boolean> {
  return await page
    .locator('[data-testid="window-strip"]')
    .evaluate((strip) => strip.scrollWidth > strip.clientWidth + 0.5);
}

/** The picks of the strip all sit on one line. */
export async function stripIsOneRow(page: Page): Promise<boolean> {
  return await page
    .locator('[data-testid="window-pick"]')
    .evaluateAll((picks) =>
      picks.every(
        (pick) =>
          Math.abs(pick.getBoundingClientRect().top - picks[0].getBoundingClientRect().top) < 1
      )
    );
}

/** Every pick of the strip sits whole inside the strip's own box, so none is cut at its edge. */
export async function stripPicksInside(page: Page): Promise<boolean> {
  return await page.locator('[data-testid="window-strip"]').evaluate((strip) => {
    const box = strip.getBoundingClientRect();
    const picks = [...strip.querySelectorAll('[data-testid="window-pick"]')];
    return (
      picks.length > 0 &&
      picks.every((pick) => {
        const edge = pick.getBoundingClientRect();
        return edge.left >= box.left - 0.5 && edge.right <= box.right + 0.5;
      })
    );
  });
}
