/** @stack stub How tall the rows of a project's done issues are, how wide the keys of its issues, which
 *  labels a done issue shows and where in its row, which columns stay on a sideways scroll, where its
 *  tables end, with and without the bar of a selection, and the count over a closed column of the
 *  Board: what the browser draws of a fixed answer. */
import { expect, type Page } from "@playwright/test";

import type { Result } from "../web/src/api/paths";
import { getEndpoint } from "./fake/endpoint";
import { agentStates } from "./fake/endpoints/agents";
import { shellEndpoints } from "./fake/endpoints/shell";
import { agentSession, project } from "./fake/world";
import { pressedOf44 } from "./mouse-beside-touch";
import { fixtured } from "./stub/fixtures/fixtured";

type Row = NonNullable<Result<"/api/v2/issues", "get">["items"]>[number];

const AUTHOR = "0a0a0a0a-0000-4000-8000-000000000001";
const AT = "2026-12-31T12:00:00Z";
const TOUCH_TARGET = 44;
const LONG_LABELS = ["experiment:a-long-name-of-a-trial", "waiting-for-the-next-release-of-it"];

const done = (key: string, given: Partial<Row>): Row => ({
  advances: [],
  advances_revision: 0,
  assignee: null,
  blocked_by: [],
  claim: null,
  closed_at: AT,
  components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
  created_at: AT,
  created_by: { id: "alice", kind: "user" },
  due_date: null,
  eligible: false,
  key,
  labels: [],
  last_event_id: 1,
  last_seq: 1,
  needs: [],
  open_asks: 0,
  parent: null,
  primary_artifact_id: "",
  priority: null,
  priority_from: null,
  progress: { children: null, tasks: null },
  rank: "W",
  rank_revision: 0,
  repo: null,
  resolved_priority: null,
  resolved_repo: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "done",
  title: "A short title",
  unmet_blockers: [],
  updated_at: AT,
  ...given,
});

const facts: NonNullable<Row["plan_facts"]> = {
  attempts: 100,
  ended_at: AT,
  experiment: null,
  failures: 21,
  fixes: 3,
  plans: [],
  ratings: [
    {
      ended_at: null,
      rating: 4,
      reason: "The steps fit the work, but one repeated.",
      step_id: "r",
    },
  ],
  set_model_steps: { off: 0, on: 0, unknown: 0 },
  started_at: "2026-12-01T12:00:00Z",
  variant: null,
};

const rows = [
  done("WAREHOUSES-10498", {
    created_by: { id: AUTHOR, kind: "session" },
    labels: [...LONG_LABELS, "type:proof", "legion"],
    parent: "WAREHOUSES-10508",
    priority_from: "WAREHOUSES-10508",
    progress: { children: { done: 4, total: 12 }, tasks: { done: 3, total: 14 } },
    resolved_priority: 1,
    title: "Say in a hundred characters what this change does ".repeat(2).trim().padEnd(100, "."),
  }),
  done("WAREHOUSES-7", {
    labels: ["legion", ...LONG_LABELS, "type:proof"],
    parent: "WAREHOUSES-10508",
  }),
  done("WAREHOUSES-8", {
    labels: LONG_LABELS,
    progress: { children: null, tasks: { done: 3, total: 14 } },
  }),
  done("WAREHOUSES-9", {}),
];

const CLOSED_COLUMNS: Readonly<Record<string, number>> = { done: 220, icebox: 1204 };

const cut = (text: string) => ({ cut: true, inside: true, text });
const whole = (text: string) => ({ cut: false, inside: true, text });
const LABELS_DRAWN: Readonly<Record<string, readonly ReturnType<typeof cut>[]>> = {
  "WAREHOUSES-10498": [...LONG_LABELS.map(cut), whole("+2")],
  "WAREHOUSES-7": [whole("legion"), cut(LONG_LABELS[0] ?? ""), whole("+2")],
  "WAREHOUSES-8": LONG_LABELS.map(cut),
  "WAREHOUSES-9": [],
};

const BESIDE_THE_TITLE: Readonly<Record<number, Readonly<Record<string, string>>>> = {
  390: {
    "WAREHOUSES-10498": "WAREHOUSES-10508 on line 2",
    "WAREHOUSES-7": "WAREHOUSES-10508 on line 2",
    "WAREHOUSES-8": "3/14 tasks on line 2",
  },
  1440: {
    "WAREHOUSES-10498": "WAREHOUSES-10508, 3/14 tasks on line 2",
    "WAREHOUSES-7": "WAREHOUSES-10508 on line 2",
    "WAREHOUSES-8": "3/14 tasks on line 2",
  },
};

const test = fixtured(
  [
    ...shellEndpoints,
    agentStates,
    getEndpoint("/api/v1/me/state", () => ({})),
    getEndpoint("/api/v1/projects/{key}/asks/waiting-count", () => ({ count: 0 })),
    getEndpoint("/api/v1/projects/{key}/architecture-sources", () => []),
    getEndpoint(
      "/api/v2/issues",
      (_world, ask) => {
        const items = ask.query.getAll("status").includes("done") ? rows : [];
        return {
          items: items.map((row) => ({ ...row, plan_facts: facts })),
          limit: Number(ask.query.get("limit")),
          next: null,
          offset: 0,
          total: items.length,
        };
      },
      ["include", "limit", "offset", "project", "sort", "status"]
    ),
    getEndpoint(
      "/api/v2/projects/{key}/issues",
      (_world, ask) => ({
        items: [],
        limit: Number(ask.query.get("limit")),
        next: null,
        offset: 0,
        total: CLOSED_COLUMNS[ask.query.get("status") ?? ""] ?? 0,
      }),
      ["limit", "offset", "status"]
    ),
  ],
  {
    agentSessions: [
      agentSession({
        session_id: AUTHOR,
        title:
          "Builder: the store page lists each delivery by the hour it left, for every warehouse",
      }),
    ],
    projects: [project({ key: "WAREHOUSES", name: "Warehouses" })],
  }
);

const drawnRows = (page: Page) =>
  page.locator("tr[data-issue-row]").evaluateAll((drawn) =>
    drawn.map((row) => {
      const key = row.getAttribute("data-issue-row") ?? "";
      const title = row.querySelector("[data-issue-link]");
      const link = [...row.querySelectorAll("a")].find((found) => found.textContent === key);
      const cell = link?.closest("td");
      if (title === null || link === undefined || cell == null)
        throw new Error(`${key} has no key`);
      const words = document.createRange();
      words.selectNodeContents(link);
      const style = getComputedStyle(cell);
      const dot = link.nextElementSibling?.getBoundingClientRect();
      const keyBox = words.getBoundingClientRect();
      const foot = title.closest("[title]")?.getBoundingClientRect().bottom ?? 0;
      return {
        counts: [...row.querySelectorAll("[data-testid^=issue-progress-]")].map((count) => {
          const { bottom, height, top } = count.getBoundingClientRect();
          if (height === 0) return "not drawn";
          return bottom <= foot ? "whole" : top >= foot ? "left out" : "cut";
        }),
        dotBeside: dot?.width === 8 && dot.top < keyBox.bottom && dot.bottom > keyBox.top,
        edges:
          Number.parseFloat(style.paddingTop) +
          Number.parseFloat(style.paddingBottom) +
          Number.parseFloat(style.borderBottomWidth),
        height: row.getBoundingClientRect().height,
        key,
        labels: [...(row.querySelector("[data-layout-group=labels]")?.children ?? [])].map(
          (label) => {
            const { bottom, right, top } = label.getBoundingClientRect();
            const shown = label.firstElementChild ?? label;
            const written = document.createRange();
            written.selectNodeContents(shown);
            const room = label.closest("td")?.getBoundingClientRect();
            return {
              cut:
                written.getBoundingClientRect().width > shown.getBoundingClientRect().width &&
                getComputedStyle(shown).textOverflow === "ellipsis",
              inside:
                room !== undefined &&
                right <= room.right &&
                top >= room.top &&
                bottom <= room.bottom,
              text: label.textContent,
            };
          }
        ),
        keyLines: new Set([...words.getClientRects()].map(({ top }) => Math.round(top))).size,
        labelsOffMiddle: [...(row.querySelector("[data-layout-group=labels]")?.children ?? [])].map(
          (label) => {
            const drawn = label.getBoundingClientRect();
            const room = row.getBoundingClientRect();
            return Math.abs(drawn.top + drawn.bottom - room.top - room.bottom) / 2;
          }
        ),
        lineHeight: Number.parseFloat(getComputedStyle(title).lineHeight),
        presses: [...row.querySelectorAll("button[aria-haspopup=dialog]")].map((button) => {
          const pressed = button.getBoundingClientRect();
          const room = button.closest("td")?.getBoundingClientRect() ?? pressed;
          return Math.min(pressed.bottom, room.bottom) - Math.max(pressed.top, room.top);
        }),
        whole: (dot ?? keyBox).right <= cell.getBoundingClientRect().right,
      };
    })
  );

const openView = async (page: Page, view: "Done" | "Open") => {
  if (view === "Open") {
    await page.route("**/api/v1/issues?*open=true*", (route) =>
      route.fulfill({ json: rows.map((row) => ({ ...row, closed_at: null, status: "todo" })) })
    );
  }
  await page.goto(`/projects/WAREHOUSES/issues${view === "Done" ? "?view=done" : ""}`);
  await expect(page.locator(`[data-agent-name="${AUTHOR}"]`).first()).toContainText("Builder");
};

for (const view of ["Done", "Open"] as const) {
  // SLOW(>=2s): 2.0 to 3.2 s in a gVisor pod - one load of the page at each of two widths
  test(`${view === "Done" ? "in Done no key breaks, and no row is taller than two lines" : "in Open a key breaks only where Title needs its room"} @phone @webkit`, async ({
    hasTouch,
    page,
  }) => {
    const sizes = hasTouch
      ? [page.viewportSize() ?? { height: 0, width: 0 }, { height: 1180, width: 820 }]
      : [
          { height: 900, width: 1440 },
          { height: 844, width: 390 },
        ];
    for (const size of sizes) {
      await page.setViewportSize(size);
      await openView(page, view);
      const drawn = await drawnRows(page);
      expect(drawn.map(({ key }) => key)).toEqual(rows.map(({ key }) => key));
      for (const row of drawn) {
        const name = `${row.key} at ${size.width} px`;
        const keyLines =
          view === "Open" && size.width === 820 && row.key === "WAREHOUSES-10498" ? 2 : 1;
        expect.soft(row, name).toMatchObject({ dotBeside: true, keyLines, whole: true });
        if (view === "Done") {
          expect.soft(row.counts, `${name}: no count is cut`).not.toContain("cut");
          if (row.key === "WAREHOUSES-10498" && size.width === 1440)
            expect.soft(row.counts, `${name}: a count is drawn`).toContain("whole");
          expect.soft(row.labels, `${name}: two labels and a count`).toEqual(LABELS_DRAWN[row.key]);
          const target = hasTouch || size.width < 768 ? TOUCH_TARGET : 0;
          expect.soft(row.presses, `${name}: the rating can be pressed`).toHaveLength(1);
          if (hasTouch)
            expect
              .soft(Math.min(...row.presses), `${name}: a press on the rating counts on 44 px`)
              .toBeGreaterThanOrEqual(TOUCH_TARGET);
          if (target > 0)
            expect
              .soft(Math.max(...row.labelsOffMiddle), `${name}: each label is in the row's middle`)
              .toBeLessThanOrEqual(1);
          expect
            .soft(row.height, name)
            .toBeLessThanOrEqual(Math.max(2 * row.lineHeight, target) + row.edges);
        }
      }
      if (view === "Done" && size.width === 1440) {
        const labels = page
          .locator("tr[data-issue-row=WAREHOUSES-10498]")
          .locator("[data-layout-group=labels]");
        const shown = async () => (await drawnRows(page))[0]?.labels;
        await labels.getByRole("button", { name: "+2, show all 4 labels" }).click();
        await expect
          .poll(shown, "a press on the count shows every label")
          .toEqual([...LONG_LABELS.map(cut), ...["type:proof", "legion", "Show fewer"].map(whole)]);
        await labels.getByRole("button", { name: "Show fewer labels" }).click();
        await expect.poll(shown, "a second press").toEqual(LABELS_DRAWN["WAREHOUSES-10498"]);
      }
      if (view === "Done" && hasTouch) {
        const parents = page.locator('tr[data-issue-row] a[title="Part of WAREHOUSES-10508"]');
        const presses = await Promise.all((await parents.all()).map(pressedOf44));
        expect
          .soft(Math.min(...presses), `the presses of the parents' keys at ${size.width} px`)
          .toBeGreaterThanOrEqual(26);
        const aboveTheKey = await parents.first().evaluate((link) => {
          const { left, width } = link.getBoundingClientRect();
          const line = link.closest("tr")?.querySelector("[data-issue-link]")?.getClientRects()[0];
          if (line === undefined) return "no title";
          const met = document.elementFromPoint(left + width / 2, line.top + line.height / 2);
          return met?.closest("a")?.getAttribute("aria-label") ?? "another link";
        });
        expect
          .soft(aboveTheKey, `the title's first line above the key at ${size.width} px`)
          .toMatch(/^WAREHOUSES-10498 /);
        const startsIn = await parents.first().evaluate((link) => {
          const { left, top } = link.getBoundingClientRect();
          const presses = [-4, -3, -2, -1, 0, 1, 2, 3, 4, 5, 6, 7];
          return presses.find((x) => link.contains(document.elementFromPoint(left + x, top - 4)));
        });
        expect
          .soft(startsIn, `where the press area above the key starts in it at ${size.width} px`)
          .toBeGreaterThanOrEqual(1);
      }
      const room = await page
        .getByTestId("issues-table-pager")
        .evaluate(
          (pager) =>
            document.documentElement.scrollHeight -
            window.scrollY -
            pager.getBoundingClientRect().bottom
        );
      expect.soft(room, `the room under the pager at ${size.width} px`).toBeLessThan(40);
    }
  });
}

for (const [view, widths] of [
  ["Done", [860, 960]],
  ["Open", [740, 840]],
] as const) {
  // SLOW(>=2s): 1.2 to 1.8 s in Chromium and 2.8 to 3.4 s in WebKit in a gVisor pod - the page at two widths after its first load
  test(`in ${view} Title stays in its place where the longest key leaves it no room, and a key takes two lines at most @webkit`, async ({
    page,
  }) => {
    await page.setViewportSize({ height: 900, width: 1440 });
    await openView(page, view);
    const keyLines = async () => (await drawnRows(page))[0]?.keyLines;
    for (const width of widths) {
      await page.setViewportSize({ height: 900, width: 1440 });
      await expect.poll(keyLines, "the key before the table is narrowed").toBe(1);
      await page.setViewportSize({ height: 900, width });
      const title = page.locator("tr[data-issue-row] [data-issue-link]").first();
      const box = page.getByTestId("issues-table-scroll");
      const left = async () => (await title.boundingBox())?.x;
      await expect.poll(keyLines).toBe(2);
      const before = await left();
      await box.evaluate((node) => node.scrollTo({ left: 200 }));
      expect.soft(await left(), `Title's place at ${width} px`).toBe(before);
      await box.evaluate((node) => node.scrollTo({ left: 0 }));
      for (const row of await drawnRows(page)) {
        const name = `${row.key} at ${width} px`;
        expect.soft(row, name).toMatchObject({ dotBeside: true, whole: true });
        expect.soft(row.keyLines, name).toBeLessThanOrEqual(2);
        if (view === "Done")
          expect.soft(row.height, name).toBeLessThanOrEqual(2 * row.lineHeight + row.edges);
      }
    }
  });
}

for (const view of ["Done", "Open"] as const) {
  // SLOW(>=2s): 2.4 s in Chromium and 3.1 s in WebKit in a gVisor pod - one load of the page at each of two widths
  test(`in ${view} each title starts on the first line of its row, and its second line says that it goes on with nothing drawn over it @webkit`, async ({
    page,
  }) => {
    for (const width of [1440, 390]) {
      await page.setViewportSize({ height: 900, width });
      await openView(page, view);
      const titles = await page.locator("tr[data-issue-row] [data-issue-link]").evaluateAll(
        (links, view) =>
          links.map((link) => {
            const words = document.createRange();
            words.selectNodeContents(link);
            const { top } = (link.closest("[title]") ?? link).getBoundingClientRect();
            const height = Number.parseFloat(getComputedStyle(link).lineHeight);
            const lineOf = (drawn: DOMRect) => Math.floor((drawn.top - top) / height);
            const wordsDrawn = [...words.getClientRects()].filter((drawn) => lineOf(drawn) < 2);
            const lines = [...words.getClientRects()].map(lineOf);
            const parts = [
              ...(link.parentElement?.querySelectorAll(
                "a:not([data-issue-link]), [data-testid^=issue-progress-]"
              ) ?? []),
            ];
            const beside = parts.map((part) => lineOf(part.getBoundingClientRect()));
            return {
              drawnOverTheTitle: parts
                .filter((part) => {
                  const { bottom, left, right, top } = part.getBoundingClientRect();
                  return wordsDrawn.some(
                    (drawn) =>
                      drawn.left < right &&
                      drawn.right > left &&
                      drawn.top < bottom - 2 &&
                      drawn.bottom > top + 2
                  );
                })
                .map((part) => part.textContent),
              endsUnsaid: Math.max(...lines) > 1 && !lines.includes(1),
              onFirstLine: lines[0] === 0,
              parentAndCounts:
                beside.length === 0
                  ? "none"
                  : view === "Done"
                    ? `${parts
                        .filter((_, part) => beside[part] === Math.min(...beside))
                        .map((part) => part.textContent)
                        .join(", ")} on line ${Math.min(...beside) + 1}`
                    : Math.min(...beside) > Math.min(1, ...lines.slice(-1))
                      ? "under the title"
                      : "in the title",
              title: link.textContent,
            };
          }),
        view
      );
      expect(titles, `at ${width} px`).toEqual(
        rows.map(({ key, parent, progress, title }) => ({
          drawnOverTheTitle: [],
          endsUnsaid: false,
          onFirstLine: true,
          parentAndCounts:
            parent === null && progress.tasks === null
              ? "none"
              : view === "Done"
                ? BESIDE_THE_TITLE[width]?.[key]
                : "under the title",
          title,
        }))
      );
    }
  });
}

for (const width of [1440, 820]) {
  // SLOW(>=2s): 2.4 s in a gVisor pod - the bar drawn and taken away twice, each read until it settles
  test(`at ${width} px Open goes down to the foot of the page until a row is ticked, and the row ticked at its foot stays in sight above the bar @webkit`, async ({
    page,
  }) => {
    const listed = Array.from({ length: 40 }, (_, index) =>
      done(`WAREHOUSES-${index + 1}`, { closed_at: null, status: "todo" })
    );
    await page.route("**/api/v1/issues?*open=true*", (route) => route.fulfill({ json: listed }));
    await page.setViewportSize({ height: 900, width });
    await page.goto("/projects/WAREHOUSES/issues");
    const box = page.getByTestId("issues-table-scroll");
    const bar = page.getByRole("toolbar");
    await expect(box.locator("[data-issue-row]").first()).toBeVisible();
    const read = () =>
      box.evaluate((node) => {
        const { bottom } = node.getBoundingClientRect();
        const rows = [...node.querySelectorAll("[data-issue-row]")].map((row) => ({
          bottom: row.getBoundingClientRect().bottom,
          key: row.getAttribute("data-issue-row") ?? "",
        }));
        const edge = (selector: string, side: "bottom" | "top") =>
          document.querySelector(selector)?.getBoundingClientRect()[side] ?? Number.NaN;
        return {
          bar: edge("[data-control=selection-bar]", "top"),
          bottom,
          footRow: rows.filter((row) => row.bottom <= bottom).at(-1)?.key ?? "",
          pager: edge("[data-testid=issues-table-pager]", "bottom"),
          rows: Object.fromEntries(rows.map((row) => [row.key, row.bottom])),
          scrolled: node.scrollTop,
        };
      });
    const open = await read();
    expect(900 - open.pager, "the room under the pager with no row ticked").toBeLessThan(40);

    const tick = async (key: string) => {
      const mark = box.getByRole("checkbox", { exact: true, name: `Select ${key}` });
      await mark.click();
      await expect(bar).toContainText("1 selected");
      await expect.poll(async () => (await read()).bottom).toBeLessThan(open.bottom);
      const ticked = await read();
      expect(ticked.pager, `${key} ticked: the pager ends above the bar`).toBeLessThan(ticked.bar);
      expect(ticked.rows[key], `${key} ticked: its row is in sight`).toBeLessThanOrEqual(
        ticked.bottom
      );
      await bar.getByRole("button", { name: "Clear selection" }).click();
      await expect.poll(async () => (await read()).bottom).toBe(open.bottom);
      await expect(mark).toBeFocused();
      return ticked;
    };
    expect((await tick("WAREHOUSES-2")).scrolled, "a tick in the middle moves no row").toBe(0);
    const atFoot = await tick(open.footRow);
    expect(
      atFoot.scrolled,
      "a tick at the foot moves the rows by what the bar takes"
    ).toBeGreaterThan(0);
    expect(atFoot.scrolled).toBeLessThanOrEqual(open.bottom - atFoot.bottom);
  });
}

test("a closed column of the Board shows its whole count, of three digits and of four @webkit", async ({
  page,
}) => {
  await page.route("**/api/v1/issues?*open=true*", (route) => route.fulfill({ json: [] }));
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/projects/WAREHOUSES/issues");
  await page.getByRole("button", { name: "Board" }).click();
  for (const [name, count] of [
    ["Done (collapsed)", "220"],
    ["Icebox (collapsed)", "1204"],
  ] as const) {
    const words = page.getByRole("region", { name }).getByText(count, { exact: true });
    await expect(words).toBeVisible();
    const drawn = await words.evaluate((node) => {
      const chip = node.parentElement?.getBoundingClientRect();
      const rail = node.closest("[data-testid=board-column-rail]")?.getBoundingClientRect();
      if (chip === undefined || rail === undefined) throw new Error("no chip in the rail");
      return {
        cut: node.scrollWidth > node.clientWidth,
        inRail: chip.left >= rail.left && chip.right <= rail.right,
      };
    });
    expect(drawn, name).toEqual({ cut: false, inRail: true });
  }
});
