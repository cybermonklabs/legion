/**
 * Each table that draws a column that moves or resizes shows the Columns menu (WCAG 2.2, success
 * criterion 2.5.7): one row that opens every table the application draws (Delivery's pull
 * request list, the priorities table, and the issue tables of the project List, the priorities
 * page's two fault tabs and a priority's own page) and reads, from what each table draws, a Move
 * pair in its Columns menu for each column whose header drags and a width pair for each column
 * whose edge is drawn.
 *
 * @stack real the tables read the server's rows: the pull requests the Delivery read stores, the
 * priorities and their counts, the project's issues and the two fault lists the server computes
 */
import { CONTROL } from "../web/src/components/control-names";

import { seedDeliveryFixture, TIMELINE_FIXTURE_QUERY } from "./delivery-seed";
import { expectInEntry, pressTarget } from "./drag-guard";
import { control } from "./filters";
import { seedPriorities } from "./priorities-seed";
import { settledValue } from "./settled";
import { expect, type Locator, test } from "./test";
import { asUser } from "./users";

/** The desktop width R2 reads each surface at. */
const WIDE = { height: 900, width: 1440 } as const;

/** The name the Columns menu gives a column whose header draws no words: Delivery's colour
 *  column (`features/delivery/PRList.tsx`, `header: ""`), which the menu calls Colour. */
const NAMELESS: Readonly<Record<string, string>> = { color: "Colour" };

/** One column a table draws, as its header shows it: its id, the words its header draws, whether
 *  its header drags (its sort button is `draggable="true"`, the drag source rule of
 *  `components/DataTable.tsx`: drawn, unpinned and sortable) and whether its edge is drawn (a
 *  `span.cursor-col-resize`, drawn where the column resizes). */
interface DrawnColumn {
  readonly id: string;
  readonly words: string;
  readonly drags: boolean;
  readonly resizes: boolean;
}

/** The columns `table` draws, in its header's order. */
function drawnColumns(table: Locator): Promise<DrawnColumn[]> {
  return table.locator("thead th[data-column]").evaluateAll((cells) =>
    cells.map((cell) => {
      const sort = cell.querySelector('button[title^="Sort"]');
      // A sortable header's words are its sort button's, beside its arrow; another header's are
      // the text of its first box, outside any control drawn beside them.
      const words =
        sort === null
          ? [...(cell.firstElementChild?.childNodes ?? [])]
              .filter((node) => node.nodeType === Node.TEXT_NODE)
              .map((node) => node.textContent ?? "")
              .join("")
          : (sort.textContent ?? "");
      return {
        drags: cell.querySelector('button[draggable="true"]') !== null,
        id: cell.getAttribute("data-column") ?? "",
        resizes: cell.querySelector("span.cursor-col-resize") !== null,
        words: words.replace(/[▲▼]/g, "").trim(),
      };
    })
  );
}

/** What `panel` lists of the items `moves` and `widths` call for: each item that is not there
 *  exactly once, by its accessible name, and how many items of each of the four kinds it holds,
 *  each kind's names holding a column name that is not empty. */
async function panelListing(
  panel: Locator,
  moves: readonly string[],
  widths: readonly string[]
): Promise<{ counts: Record<string, number>; missing: string[] }> {
  const named = [
    ...moves.flatMap((name) => [`Move ${name} left`, `Move ${name} right`]),
    ...widths.flatMap((name) => [`Make ${name} narrower`, `Make ${name} wider`]),
  ];
  const missing: string[] = [];
  for (const name of named) {
    // One instant's count is safe: the caller reads the listing through `settledValue`, which
    // reads it again until two listings a poll apart agree.
    if ((await panel.getByRole("button", { exact: true, name }).count()) !== 1) missing.push(name);
  }
  const counts: Record<string, number> = {};
  for (const [kind, pattern] of [
    ["left", /^Move .+ left$/],
    ["right", /^Move .+ right$/],
    ["narrower", /^Make .+ narrower$/],
    ["wider", /^Make .+ wider$/],
  ] as const) {
    counts[kind] = await panel.getByRole("button", { name: pattern }).count();
  }
  return { counts, missing };
}

// SLOW(>=2s): the priorities corpus and the Delivery fixture, then six pages, each with its
// Columns menu opened and read.
test("every table whose columns move or resize draws a Columns menu with a Move pair for each column whose header drags and a width pair for each column whose edge is drawn", async ({
  browser,
}) => {
  const seed = await seedPriorities();
  await seedDeliveryFixture();
  // Each production caller of `DataTable` (`PRList.tsx`, `PrioritiesTable.tsx`,
  // `IssuesTable.tsx`), on each page that draws it: the table's name, and the control that says
  // the page is the one meant.
  const surfaces = [
    {
      colour: true,
      name: "Delivery's pull request list",
      path: `/delivery?${TIMELINE_FIXTURE_QUERY}&mode=list`,
      table: "Merged pull requests",
    },
    { name: "the priorities table", path: "/priorities", table: "Priorities table" },
    {
      name: "the project List",
      path: "/projects/CORE/issues",
      table: "Project issues table",
      view: "List",
    },
    {
      name: "the priorities page's none tab",
      path: "/priorities?tab=none",
      tab: /^Active under no priority \d+$/,
      table: "Active under no priority table",
    },
    {
      name: "the priorities page's backlog tab",
      path: "/priorities?tab=backlog",
      tab: /^Priority work in backlog or icebox \d+$/,
      table: "Priority work in backlog or icebox table",
    },
    {
      name: "a priority's work table",
      path: `/priorities/${seed.ids[0]}`,
      table: "Priority issues table",
    },
  ] as const;

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize(WIDE);
    const main = page.getByTestId("main-content");
    const trigger = control(main, CONTROL.columnsMenu);
    const panel = page.getByRole("dialog", { exact: true, name: "Columns" });

    for (const surface of surfaces) {
      await page.goto(surface.path);
      if ("view" in surface) {
        await expect(page.getByRole("button", { exact: true, name: surface.view })).toHaveAttribute(
          "aria-pressed",
          "true"
        );
      }
      if ("tab" in surface) {
        await expect(page.getByRole("tab", { name: surface.tab })).toHaveAttribute(
          "aria-selected",
          "true"
        );
      }
      const table = main.getByRole("table", { exact: true, name: surface.table });
      // The table draws the server's rows, so its columns are the ones a reader meets. A row by
      // its role: the virtual rows' spacers are `tr`s hidden from it.
      await expect(table.locator("tbody").getByRole("row").first()).toBeVisible();
      const drawn = (
        await settledValue(`the columns of ${surface.name}`, () => drawnColumns(table))
      ).map((column) => ({ ...column, name: column.words || (NAMELESS[column.id] ?? "") }));
      const moves = drawn.filter((column) => column.drags).map((column) => column.name);
      const widths = drawn.filter((column) => column.resizes).map((column) => column.name);
      expect
        .soft(moves.length, `${surface.name} draws a column whose header drags`)
        .toBeGreaterThan(0);
      expect
        .soft(widths.length, `${surface.name} draws a column whose edge is drawn`)
        .toBeGreaterThan(0);
      expect
        .soft(
          drawn
            .filter((column) => (column.drags || column.resizes) && column.name === "")
            .map((column) => column.id),
          `each column of ${surface.name} that drags or resizes has a name`
        )
        .toEqual([]);

      const failures = test.info().errors.length;
      await expect.soft(trigger, `${surface.name} draws one Columns trigger`).toHaveCount(1);
      if (test.info().errors.length > failures) continue;
      await pressTarget(trigger, [trigger]);
      await expect(panel).toBeVisible();
      const listing = await settledValue(`the Columns panel of ${surface.name}`, () =>
        panelListing(
          panel,
          moves.filter((name) => name !== ""),
          widths.filter((name) => name !== "")
        )
      );
      expect
        .soft(
          listing,
          `the Columns panel of ${surface.name}: a Move pair for each of ${JSON.stringify(moves)} and a width pair for each of ${JSON.stringify(widths)}`
        )
        .toEqual({
          counts: {
            left: moves.length,
            narrower: widths.length,
            right: moves.length,
            wider: widths.length,
          },
          missing: [],
        });
      if ("colour" in surface) {
        // The colour column's header draws no words: the menu names it, beside its tick box.
        await expectInEntry(panel, "Colour", [
          panel.getByRole("button", { exact: true, name: "Make Colour narrower" }),
          panel.getByRole("button", { exact: true, name: "Make Colour wider" }),
          panel.getByRole("button", { exact: true, name: "Colour default width" }),
        ]);
      }
    }
  } finally {
    await context.close();
  }
});
