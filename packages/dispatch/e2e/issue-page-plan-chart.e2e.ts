/** @stack real the chart is drawn from the plan blocks the real server stores, each task's size
 *  among their attributes, and from the step records Legion's daemon persists through the steps
 *  route, which the server's steps read answers task by task in its own order */
import type { Locator } from "@playwright/test";
import { ANSWER_LINES, PLAN_WORDS } from "../web/src/features/issue-page/page-words";
import { setDefaultFont } from "./default-font";
import { watchLiveGap } from "./inbox-pane-scroll";
import { issuePage } from "./issue-page";
import { DESKTOP, PHONE } from "./issue-page-g";
import { planChart, stepLayouts } from "./issue-page-k";
import {
  type ArrowMarks,
  axisFaults,
  chartArrows,
  coveredTicks,
  DEFAULT_TASK,
  DUE_AT,
  forcedPaint,
  fromRuns,
  headAxis,
  inTheReadersZone,
  marksByKey,
  onPlanDay,
  openPlan,
  PLAN_NOW,
  type RowMarks,
  SHOT_WIDTHS,
  type Span,
  screenshot,
  seedLegionRuns,
  seedTimedPlan,
  shapesOutsideTheirTracks,
  type TimedPlanSeed,
  ticksAt1440,
  WIDE,
  warningColours,
} from "./issue-page-plan-chart";
import { expect, type Page, test } from "./test";
import { assertPageFits, assertWhole } from "./unclipped";

/** What v-plan's chart draws of each row of `seedTimedPlan` at `PLAN_NOW`, at every width: A's
 *  actual bar from its first record's start to its merge's end, and its planned bar from that
 *  start, an hour long; B's planned bar from A's actual end, two hours long, and its actual bar
 *  from its record's start to now; D's planned bar from B's planned end, 45 minutes long, and no
 *  actual bar; C, with no estimate, no bar, saying so in its facts and its track. Each track's now
 *  line stands at now and its due mark at the end of the due day, and no row runs past its
 *  planned end. */
function timedPlanRows({ tasks }: TimedPlanSeed): Record<string, RowMarks> {
  const span = (from: string, to: string): Span => ({ from: onPlanDay(from), to: onPlanDay(to) });
  const shapes = { due: [DUE_AT], now: [PLAN_NOW], overrun: null } as const;
  return {
    [tasks.a]: {
      ...shapes,
      actual: span("17:00", "18:10"),
      end: onPlanDay("18:10"),
      estimate: "1h",
      planned: span("17:00", "18:00"),
      reason: null,
      says: "",
      words: "Lay the track.",
    },
    [tasks.b]: {
      ...shapes,
      actual: span("18:10", "19:00"),
      end: onPlanDay("20:10"),
      estimate: "2h",
      planned: span("18:10", "20:10"),
      reason: null,
      says: "",
      words: "Run the first train.",
    },
    [tasks.c]: {
      ...shapes,
      actual: null,
      end: null,
      estimate: PLAN_WORDS.no_estimate,
      planned: null,
      reason: "no-estimate",
      says: PLAN_WORDS.no_estimate,
      words: "Paint the stations.",
    },
    [tasks.d]: {
      ...shapes,
      actual: null,
      end: onPlanDay("20:55"),
      estimate: "45m",
      planned: span("20:10", "20:55"),
      reason: null,
      says: "",
      words: "Open the line.",
    },
  };
}

// v-plan, its first row: the chart of a plan whose first task ran and merged and whose second
// runs, at now 2026-11-24T19:00Z, 11:00 in Los Angeles, on an issue due on 25 November. Each task
// draws its estimate as a planned bar and its records as an actual bar at the times
// `timedPlanRows` names, at 1440, 1241, 1024 and 761 px and on the phone, and each track draws
// the now line at now and the due mark at 2026-11-26T08:00Z, the end of 25 November in Los
// Angeles; the arrows run from A to B at 18:10Z and from B to D at 20:10Z, and neither is in the
// warning colour; and the head row names "Now" at now and "Due Nov 25" at
// the due mark. At each width from 761 px the head row's axis column holds no more ticks than one
// for each 48 px of it and than 12, and no two ticks' words overlap (R4); at 1440 px the ticks
// stand 6 hours apart and their words hold "Nov 25" and "12:00"; and the page does not scroll
// sideways (R7). A screenshot is taken at 1440, 1024 and 761 px and on the phone.
// SLOW(>=2s): one seeded plan read at four widths and on the phone, a screenshot at four of them.
test("the Plan view's chart draws each task's estimate as its planned bar and its step records as its actual bar, with the arrows, the now line, the due mark and the axis in the reader's zone @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seeded = await seedTimedPlan();
  const { a, b, d } = seeded.tasks;
  const drawn = timedPlanRows(seeded);
  const arrows: ArrowMarks[] = [
    {
      from: onPlanDay("18:10"),
      link: `${a} ${b}`,
      to: onPlanDay("18:10"),
      warning: false,
    },
    {
      from: onPlanDay("20:10"),
      link: `${b} ${d}`,
      to: onPlanDay("20:10"),
      warning: false,
    },
  ].sort((one, other) => one.link.localeCompare(other.link));
  const project = test.info().project.name;
  await inTheReadersZone(browser, Date.parse(PLAN_NOW), DESKTOP, async (page) => {
    await openPlan(page, seeded.key, Date.parse(PLAN_NOW));
    for (const width of WIDE) {
      const where = `at ${width} px`;
      await page.setViewportSize({ height: DESKTOP.height, width });
      await expect
        .poll(() => marksByKey(page), {
          message: `${where} the chart does not draw each task's bars, end, reason, now line and due mark at v-plan's times`,
        })
        .toEqual(drawn);
      await expect
        .poll(() => chartArrows(page), {
          message: `${where} the chart does not draw one blocked-by arrow from A to B and one from B to D, neither a warning`,
        })
        .toEqual(arrows);
      await expect
        .poll(async () => axisFaults(await headAxis(page)), {
          message: `${where} the axis draws no tick, more ticks than its column allows, or ticks whose words overlap`,
        })
        .toEqual([]);
      if (width === 1440) {
        await expect
          .poll(async () => ticksAt1440(await headAxis(page)), {
            message: `${where} the ticks do not stand 6 hours apart, or their words do not hold the date Nov 25 and the hour 12:00`,
          })
          .toEqual({ apart: [6], hold: ["Nov 25", "12:00"] });
      }
      const axis = await headAxis(page);
      // The axis, printed so what the chart drew is on the record when the row passes too.
      console.log(
        `PLAN-CHART [${project}] ${where} the axis column is ${axis.width.toFixed(1)} px wide and ` +
          `draws ${axis.ticks.length} ticks: ${axis.ticks.map((tick) => `${tick.words} (${tick.at})`).join(", ")}`
      );
      expect(axis.now, `${where} the head row does not name now at 19:00Z`).toEqual({
        at: PLAN_NOW,
        words: PLAN_WORDS.now,
      });
      expect(
        axis.due,
        `${where} the head row does not name the due date Nov 25 at the end of that day in Los Angeles`
      ).toEqual({ at: DUE_AT, words: `${PLAN_WORDS.due} Nov 25` });
      await assertPageFits(page);
      if (SHOT_WIDTHS.includes(width))
        await screenshot(page, `plan-chart-${width}x${DESKTOP.height}`);
    }
    await page.setViewportSize(PHONE);
    await expect(
      planChart(page).locator("[data-plan-head]"),
      "the chart draws its head row on the phone"
    ).toBeHidden();
    await expect
      .poll(() => marksByKey(page), {
        message:
          "on the phone the chart does not draw each task's bars, now line and due mark at the wide chart's times",
      })
      .toEqual(drawn);
    await assertPageFits(page);
    await screenshot(page, "plan-chart-phone");
  });
});

// SLOW(>=2s): one seeded plan loaded, then read at two widths in three font sizes.
test("in a browser font of 16, 20 and 32 px the chart's head row draws Due, Now and the ticks each on a line of its own, and no tick on the next one", async ({
  browser,
}) => {
  const seeded = await seedTimedPlan();
  await inTheReadersZone(browser, Date.parse(PLAN_NOW), DESKTOP, async (page) => {
    await openPlan(page, seeded.key, Date.parse(PLAN_NOW));
    const head = planChart(page).locator("[data-plan-head]");
    const edges = async (mark: string) => {
      const words = head.locator(`[${mark}]`);
      await expect(words.first(), `the head row draws no ${mark}`).toBeVisible();
      return words.evaluateAll((drawn) => {
        const boxes = drawn.map((one) => one.getBoundingClientRect());
        return {
          bottom: Math.max(...boxes.map((box) => box.bottom)),
          top: Math.min(...boxes.map((box) => box.top)),
        };
      });
    };
    for (const width of [DESKTOP.width, 900]) {
      await page.setViewportSize({ height: DESKTOP.height, width });
      for (const font of [16, 20, 32]) {
        await setDefaultFont(page, font);
        const at = `at ${width} px in a font of ${font} px`;
        await expect.poll(() => coveredTicks(page), { message: `the ticks ${at}` }).toEqual([]);
        const due = await edges("data-plan-due");
        const now = await edges("data-plan-now");
        const ticks = await edges("data-plan-tick");
        expect(due.bottom, `Due runs into Now ${at}`).toBeLessThanOrEqual(now.top);
        expect(now.bottom, `Now runs into the ticks ${at}`).toBeLessThanOrEqual(ticks.top);
      }
    }
  });
});

// SLOW(>=2s): one seeded plan loaded in two languages, each read at nine widths.
test("where the reader's language writes long dates, no date of the chart's head row covers the hour before it", async ({
  browser,
}) => {
  const seeded = await seedTimedPlan();
  for (const [locale, date] of [
    ["pt-BR", "25 de nov."],
    ["de-DE", "25. Nov."],
  ] as const) {
    await inTheReadersZone(
      browser,
      Date.parse(PLAN_NOW),
      DESKTOP,
      async (page) => {
        await openPlan(page, seeded.key, Date.parse(PLAN_NOW));
        await expect(
          planChart(page).locator("[data-plan-head] [data-plan-tick]").getByText(date),
          `in ${locale} the head row writes other dates`
        ).toBeVisible();
        for (let width = 940; width >= 780; width -= 20) {
          await page.setViewportSize({ height: DESKTOP.height, width });
          const axis = await headAxis(page);
          const at = `in ${locale} at ${width} px, on a column of ${Math.round(axis.width)} px`;
          await expect.poll(() => coveredTicks(page), { message: `the ticks ${at}` }).toEqual([]);
        }
      },
      locale
    );
  }
});

// v-plan's second row, the root's check k6, at now `PLAN_NOW`, `RUNS_AT` less 30 minutes. On the
// issue that runs the default plan, which draws its four tasks and the row "Legion's run" and no
// other row, "Legion's run" runs from its first record's start to now; A, which Legion runs as
// part of that run, plans from its start, and its known end is now, since it is open and past its
// planned end; B plans from A's end, which is now, and D from B's planned end; C says "No
// estimate"; and each track draws the due mark at the end of the due day. On the issue that runs
// an owner's plan, T's actual bar runs from its step record's start to its merge record's end,
// beside its planned bar, and no other row stands for its Legion task. On the third issue, whose
// `default` stopped and whose owner's task started an hour later, "Legion's run" ends at the end
// of its stopped record, and T2's actual bar runs from its record's start to now; it draws those
// two rows alone. Each of these three issues is read at 1440x900 and then on the phone, which
// draws the same rows in the same order with the same marks, and a screenshot is taken of each at
// both sizes. On the fourth issue, at 1440x900, P runs past its planned end, so it draws an
// overrun to now, and Q started while P was open, so the arrow from P to Q warns; both are drawn
// in the page's waiting colour, as the browser computes it, and the arrow is dashed. Under forced
// colours, P's actual bar and the now line take the system's text colour, and P's overrun and the
// arrow its highlight, so none paints like the page under it.
// SLOW(>=2s): four issues seeded with their plans and records, and four Plan views read, three of
// them at two sizes with a screenshot at each.
test("the Plan view's chart plans the default plan's tasks from Legion's run, draws an owner's task from its records, ends a stopped run a later task replaced, and draws an overrun and a warning arrow in the page's waiting colour @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seeded = await seedLegionRuns();
  const now = Date.parse(PLAN_NOW);
  const span = (from: number, to: number): Span => ({ from: fromRuns(from), to: fromRuns(to) });
  const keysOf = async (page: Page) => Object.keys(await marksByKey(page)).sort();
  await inTheReadersZone(browser, now, DESKTOP, async (page) => {
    // Opens `key`'s Plan view at 1440x900, where `wide` reads what k6 names of it, and takes a
    // screenshot; then reads that the phone draws the same rows in the same order with the same
    // marks, and takes a screenshot there.
    const atBothSizes = async (key: string, name: string, wide: () => Promise<void>) => {
      await page.setViewportSize(DESKTOP);
      await openPlan(page, key, now);
      await wide();
      const drawn = Object.entries(await marksByKey(page));
      await assertPageFits(page);
      await screenshot(page, `plan-chart-k6-${name}-${DESKTOP.width}x${DESKTOP.height}`);
      await page.setViewportSize(PHONE);
      await expect(
        planChart(page).locator("[data-plan-head]"),
        `on the phone the ${name} issue's chart draws its head row`
      ).toBeHidden();
      await expect
        .poll(async () => Object.entries(await marksByKey(page)), {
          message: `on the phone the ${name} issue's chart does not draw the rows it draws at 1440 px, in the same order, with the same marks`,
        })
        .toEqual(drawn);
      await assertPageFits(page);
      await screenshot(page, `plan-chart-k6-${name}-phone`);
    };

    const { ta, tb, tc, td } = seeded.defaultPlan.tasks;
    const due = [DUE_AT];
    await atBothSizes(seeded.defaultPlan.key, "default-plan", async () => {
      await expect
        .poll(() => keysOf(page), {
          message:
            "the issue that runs the default plan does not draw its four tasks and Legion's run, and no other row",
        })
        .toEqual([DEFAULT_TASK, ta ?? "", tb ?? "", tc ?? "", td ?? ""].sort());
      await expect
        .poll(() => marksByKey(page), {
          message:
            "Legion's run does not run from its first record to now, A does not plan from its start " +
            "and end now, B does not plan from A's end, D from B's end, C does not say no estimate, " +
            "or a track draws no due mark at the end of the due day",
        })
        .toMatchObject({
          [DEFAULT_TASK]: { actual: span(-180, -30), due, words: PLAN_WORDS.legion_run },
          [ta ?? ""]: {
            due,
            end: fromRuns(-30),
            planned: span(-180, -150),
            words: "Survey the route.",
          },
          [tb ?? ""]: {
            due,
            end: fromRuns(-15),
            planned: span(-30, -15),
            words: "Stake the route out.",
          },
          [tc ?? ""]: {
            due,
            estimate: PLAN_WORDS.no_estimate,
            planned: null,
            reason: "no-estimate",
            says: PLAN_WORDS.no_estimate,
            words: "Name the stops.",
          },
          [td ?? ""]: { due, end: fromRuns(30), planned: span(-15, 30), words: "Open the route." },
        });
    });

    const { t } = seeded.ownersPlan.tasks;
    await atBothSizes(seeded.ownersPlan.key, "owners-plan", async () => {
      await expect
        .poll(() => marksByKey(page), {
          message:
            "T's actual bar does not run from its step record's start to its merge's end, beside its planned bar",
        })
        .toMatchObject({
          [t ?? ""]: {
            actual: span(-240, -170),
            planned: span(-240, -180),
            words: "Lay the siding.",
          },
        });
      expect(await keysOf(page), "a row other than T's stands for T's Legion task").toEqual([t]);
    });

    const { t2 } = seeded.replaced.tasks;
    await atBothSizes(seeded.replaced.key, "replaced-run", async () => {
      await expect
        .poll(() => marksByKey(page), {
          message:
            "Legion's run, which stopped before T2 started, does not end at its stopped record's end, " +
            "or T2's actual bar does not run from its record's start to now",
        })
        .toMatchObject({
          [DEFAULT_TASK]: {
            actual: span(-300, -240),
            end: fromRuns(-240),
            words: PLAN_WORDS.legion_run,
          },
          [t2 ?? ""]: { actual: span(-180, -30), words: "Relay the siding." },
        });
      expect(
        await keysOf(page),
        "the third issue draws a row other than T2's and Legion's run"
      ).toEqual([DEFAULT_TASK, t2 ?? ""].sort());
    });

    const { tp, tq } = seeded.warned.tasks;
    const link = `${tp ?? ""} ${tq ?? ""}`;
    await page.setViewportSize(DESKTOP);
    await openPlan(page, seeded.warned.key, now);
    await expect
      .poll(() => marksByKey(page), {
        message:
          "P does not draw its overrun from its planned end to now, or Q does not draw its actual bar from its start to now",
      })
      .toMatchObject({
        [tp ?? ""]: {
          actual: span(-150, -30),
          overrun: span(-120, -30),
          planned: span(-150, -120),
        },
        [tq ?? ""]: { actual: span(-90, -30), reason: "no-estimate" },
      });
    expect(
      (await chartArrows(page)).map((arrow) => [arrow.link, arrow.warning]),
      "the arrow from P to Q, which started while P was open, does not warn"
    ).toEqual([[link, true]]);
    const colours = await warningColours(page, tp ?? "", link);
    expect(
      { arrow: colours.arrow, overrun: colours.overrun },
      "P's overrun or the arrow from P to Q is not in the page's waiting colour"
    ).toEqual({ arrow: colours.waiting, overrun: colours.waiting });
    await expect(
      planChart(page).locator(`svg[data-plan-links] path[data-plan-link="${link}"]`),
      "the arrow from P to Q, which warns, is not dashed"
    ).not.toHaveCSS("stroke-dasharray", "none");

    await page.emulateMedia({ forcedColors: "active" });
    const forced = await forcedPaint(page, tp ?? "", link);
    expect(forced.forced, "the page does not read forced colours").toBe(true);
    expect(
      [forced.canvasText, forced.highlight],
      "the system's text colour or its highlight is the colour of the page under the chart"
    ).not.toContain(forced.canvas);
    expect(
      { actual: forced.actual, arrow: forced.arrow, now: forced.now, overrun: forced.overrun },
      "under forced colours P's actual bar or the now line is not in the system's text colour, or P's overrun or the arrow from P to Q is not in its highlight"
    ).toEqual({
      actual: forced.canvasText,
      arrow: forced.highlight,
      now: forced.canvasText,
      overrun: forced.highlight,
    });
    await page.emulateMedia({ forcedColors: "none" });
  });
});

// v7: the chart of v-plan's first row, its seed and its clock, on the phone and at 320 px. Each
// row is a card with its 4 px left edge, and the chart draws no head row and no arrow; each card's
// track draws its row's bars, the now line and the due mark at the wide chart's times
// (`timedPlanRows`), each inside the track, with visible Due and date words beside the due mark;
// C's card says "No estimate" and each other card names its estimate; and the page does not
// scroll sideways at either width (R7).
// SLOW(>=2s): one seeded plan read as cards at two phone widths.
test("on a phone the Plan view's chart draws each task as a card whose track holds its bars, the now line and the due mark at the wide chart's times @phone @phone-only", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seeded = await seedTimedPlan();
  const drawn = timedPlanRows(seeded);
  await inTheReadersZone(browser, Date.parse(PLAN_NOW), PHONE, async (page) => {
    await openPlan(page, seeded.key, Date.parse(PLAN_NOW));
    for (const width of [PHONE.width, 320]) {
      const where = `at ${width} px`;
      await page.setViewportSize({ height: PHONE.height, width });
      await expect
        .poll(() => marksByKey(page), {
          message: `${where} a card's track does not draw its row's bars, the now line and the due mark at the wide chart's times`,
        })
        .toEqual(drawn);
      await expect(
        planChart(page).locator("[data-plan-head]"),
        `${where} the chart draws its head row`
      ).toBeHidden();
      await expect(
        planChart(page).locator("svg[data-plan-links] path:visible"),
        `${where} the chart draws an arrow`
      ).toHaveCount(0);
      for (const key of Object.keys(drawn)) {
        const label = planChart(page).locator(`[data-plan-bar-row="${key}"] [data-plan-due-label]`);
        await expect(label, `${where} ${key}'s due label is not visible`).toBeVisible();
        await expect(label).toHaveText(`${PLAN_WORDS.due} Nov 25`);
        await expect(label).toHaveAttribute("data-at", DUE_AT);
        await assertWhole(label);
        expect(
          await label.evaluate((element) => {
            const mark = element.closest("[data-plan-track]")?.querySelector("[data-plan-due]");
            if (mark === null || mark === undefined) return null;
            const line = mark.getBoundingClientRect();
            const words = element.getBoundingClientRect();
            return Math.min(Math.abs(words.left - line.left), Math.abs(words.right - line.left));
          }),
          `${where} ${key}'s due words do not meet their mark`
        ).toBeLessThanOrEqual(1.5);
      }
      expect(
        (await stepLayouts(page)).map((card) => [card.id, card.row.borderLeftWidth]).sort(),
        `${where} a row is no card with its 4 px left edge`
      ).toEqual(
        Object.keys(drawn)
          .map((id) => [id, "4px"])
          .sort()
      );
      expect(
        await shapesOutsideTheirTracks(page),
        `${where} a card's track does not hold its bars, its now line, its due mark and its due label`
      ).toEqual([]);
      await assertPageFits(page);
    }
  });
});

// SLOW(>=2s): a seeded plan read at two sizes, with a gap and a held read of the runs at each.
test("while Legion's runs are read again after a gap, the Plan view's rows stay where they stood, and the line that says so stands below them @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seeded = await seedTimedPlan();
  const now = Date.parse(PLAN_NOW);
  await inTheReadersZone(browser, now, DESKTOP, async (page) => {
    const gap = await watchLiveGap(page);
    let held: Promise<void> | undefined;
    await page.route(
      (url) => url.pathname === `/api/v1/issues/${seeded.key}/steps`,
      async (route) => {
        await held;
        await route.continue();
      }
    );
    await openPlan(page, seeded.key, now);
    await page.clock.setSystemTime(now);
    const row = planChart(page).locator(`[data-plan-bar-row][data-node-id="${seeded.tasks.a}"]`);
    const loading = issuePage(page).getByText(ANSWER_LINES.steps_loading);
    const top = (where: Locator) => where.evaluate((one) => one.getBoundingClientRect().top);
    for (const [where, size] of [
      ["at 1440 px", { height: DESKTOP.height, width: 1440 }],
      ["on the phone", PHONE],
    ] as const) {
      await page.setViewportSize(size);
      await expect(row, `${where} the chart does not draw task A's row`).toBeVisible();
      await expect(loading).toBeHidden();
      const before = await top(row);
      let release = () => {};
      held = new Promise<void>((resolve) => {
        release = resolve;
      });
      await page.clock.fastForward(5_000);
      await gap.open();
      await expect(loading, `${where} no line says that Legion's runs load`).toBeVisible();
      const during = await top(row);
      const line = await top(loading);
      await page.clock.fastForward(5_000);
      held = undefined;
      release();
      await expect(loading, `${where} the runs are not read again`).toBeHidden({ timeout: 15_000 });
      const after = await top(row);
      expect(
        { after, during },
        `${where} task A's row moved while the runs were read again, or after`
      ).toEqual({ after: before, during: before });
      expect(
        line,
        `${where} the line that says the runs load stands above the rows`
      ).toBeGreaterThan(before);
    }
  });
});
