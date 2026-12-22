/** @stack real the Inbox drawer's selection bar where the browser draws classic scroll bars */
// A drawer that scrolls draws its own scroll bar where the browser draws classic ones, as desktop
// Chrome does on Windows and Linux; headless Chromium hides them unless told not to, so this file
// launches its browser without `--hide-scrollbars`, a launch option that takes a worker of its
// own. The drawer's column is its content box less that scroll bar
// (`web/src/hooks/useColumnEdges.ts`), so its selection bar stands centred between the drawer's
// padding and the scroll bar, and covers none of the scroll bar. The row fails unless the drawer
// draws a scroll bar, so it never passes on a drawer it read no scroll bar in.
import { CONTROL } from "../web/src/components/control-names";
import { resizeTo } from "./frames";
import { type ColumnAsk, columnProblems, SCROLL_BAR } from "./page-column";
import { openSurface, seedSurfaces } from "./table-controls";
import { expect, test } from "./test";

test.use({ launchOptions: { ignoreDefaultArgs: ["--hide-scrollbars"] } });

// SLOW(>=2s): six issues with asks seeded, and the Inbox drawer read at three widths.
test("the Inbox drawer's selection bar stands centred on the drawer less its own scroll bar", async ({
  page,
}) => {
  const scene = await seedSurfaces();
  await resizeTo(page, { height: 600, width: 1440 });
  const inDrawer = await openSurface(page, "Inbox drawer", scene);
  await inDrawer.select?.();
  const drawerBar: ColumnAsk = {
    centred: true,
    column: '[data-testid="inbox-drawer"]',
    float: `[data-testid="inbox-drawer"] [data-control="${CONTROL.selectionBar}"]`,
  };
  const problems: string[] = [];
  for (const width of [1024, 1440, 1920]) {
    await resizeTo(page, { height: 600, width });
    problems.push(
      ...(await columnProblems(page, `Inbox drawer ${width}x600`, drawerBar, [SCROLL_BAR]))
    );
  }
  expect(problems).toEqual([]);
});
