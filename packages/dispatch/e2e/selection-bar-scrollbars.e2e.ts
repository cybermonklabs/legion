/** @stack real the Inbox drawer's selection bar where the browser draws classic scroll bars */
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
