/** the row reads each task's size and the tasks of the issue under an issue as the server's Plan
 *  read answers them from the plan documents a person uploads, with the needs and the statements
 *  its names read gives their words, and two tasks of two issues under one that share a block id
 *  as two tasks */

import type { Page } from "@playwright/test";

import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  BLOCK_ATTRIBUTE_LABELS,
  nodeFactLabel,
  PLAN_WORDS,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/tree-drafts";
import { treeIdOfNode } from "../web/src/features/issue-page/tree-read/tree-nodes";
import { buildIssuePath } from "../web/src/features/refs/routes";
import { getArtifact } from "./api";
import { gotoIssue, phase } from "./issue-page";
import { DESKTOP, PHONE } from "./issue-page-g";
import { planBody, planView } from "./issue-page-k";
import {
  CHILD_TASKS,
  OWN_TASKS,
  PLAN_SIZES,
  PLAN_SIZES_WORDS,
  seedPlanSizes,
} from "./issue-page-t-plan";
import { awaitIndexedCoverage, ROW_MS } from "./issue-page-t-rows";
import { heldAnswer, owedUnless, treeReadGate, viewAnswerOf } from "./issue-page-t-tree";
import { expect, test } from "./test";

/**
 * The Plan view's row of sizes and of the tasks of the issues under an issue: on the seeded
 * issue's `/plan` (`seedPlanSizes`), each step draws its size in words, a step of the issue's
 * own that holds a size draws its planned bar as long as its size on the chart's one time axis,
 * a task with no size draws no planned bar and says "No estimate", and the plan holds the tasks
 * of the issue under it after the issue's own, each in the order the Plan view's read answers
 * (`plan.position`), which the page draws (`plan-filter/plan-order.ts`), marked with that
 * issue's key, a link to it, and drawing no planned bar, since the page does not know when
 * another issue's task starts: its track names its issue (dispatch://INFRA-5519 R6).
 * On the issue under it, its own `/plan` draws its tasks in the same order and with no mark. On
 * the second seeded issue's `/plan`, the tasks `t1` of the two issues under it, which share that
 * block id, are two rows, each with its own issue's words and marked with that issue's key. The
 * chart and the steps are read through the marks `plan-filter/GanttChart.tsx` and
 * `plan-filter/PlanFilterBody.tsx` carry, as `e2e/issue-page-k.ts` names them.
 */

/** A link to an issue's page a row draws, by the key it reads and the address it goes to. */
interface KeyLink {
  readonly href: string;
  readonly key: string;
}

/** The one key link a task of issue `key` is marked with: its key, linking that issue's page. */
function keyLinkOf(key: string): readonly KeyLink[] {
  return [{ href: buildIssuePath({ key, kind: "issue" }), key }];
}

/** One step of the chart as the row reads it: its planned bar's left edge and width and the
 *  instants it runs between (`data-from`, `data-to`), or null where it draws none; why it draws
 *  none (`data-plan-reason`) and what its track says then; the issue keys its facts link and the
 *  ones its track links; the tasks it names after "needs" by their words; the statements it
 *  serves; and its estimate in words. */
interface ChartStep {
  readonly bar: {
    readonly from: number;
    readonly left: number;
    readonly to: number;
    readonly width: number;
  } | null;
  readonly id: string;
  readonly keys: readonly KeyLink[];
  readonly needs: readonly { readonly id: string; readonly words: string }[];
  readonly reason: string | null;
  readonly says: string;
  readonly serves: readonly string[];
  readonly size: string;
  readonly trackKeys: readonly KeyLink[];
}

/** Every step of the chart, in the order it is drawn. */
function chartSteps(page: Page): Promise<ChartStep[]> {
  return page.evaluate((selector) => {
    const text = (element: Element | null) =>
      (element?.textContent ?? "").replace(/\s+/g, " ").trim();
    const links = (within: Element | null) =>
      [...(within?.querySelectorAll("a[data-child-key]") ?? [])].map((link) => ({
        href: link.getAttribute("href") ?? "",
        key: text(link),
      }));
    return [...document.querySelectorAll(selector)].map((row) => {
      const bar = row.querySelector("[data-plan-bar]");
      const box = bar?.getBoundingClientRect();
      const facts = row.querySelector("[data-plan-facts]");
      const track = row.querySelector("[data-plan-track]");
      // The estimate's words are the first part of the facts that is no issue's key and no
      // separator: a task of another issue names its issue before them.
      const estimate = [...(facts?.children ?? [])].find(
        (part) => !part.matches("a[data-child-key]") && text(part) !== "·"
      );
      return {
        bar:
          bar === null || box === undefined
            ? null
            : {
                from: Date.parse(bar.getAttribute("data-from") ?? ""),
                left: box.left,
                to: Date.parse(bar.getAttribute("data-to") ?? ""),
                width: box.width,
              },
        id: row.getAttribute("data-node-id") ?? "",
        keys: links(facts),
        needs: [...row.querySelectorAll("[data-plan-need]")].map((need) => ({
          id: need.getAttribute("data-plan-need") ?? "",
          words: text(need),
        })),
        reason: row.getAttribute("data-plan-reason"),
        says: text(track),
        serves: [...row.querySelectorAll("[data-plan-serve]")].map(text),
        size: text(estimate ?? null),
        trackKeys: links(track),
      };
    });
  }, CHART_ROWS);
}

/** One step under Steps as the row reads it: the facts its body draws whose label is one of the
 *  labels asked, each as its label and its value, the issue keys it links, the names of its
 *  `needs` chips, and how many times its words say "No estimate". */
interface StepRow {
  readonly facts: readonly (readonly string[])[];
  readonly id: string;
  readonly keys: readonly KeyLink[];
  readonly needs: readonly string[];
  readonly noEstimate: number;
}

/** The fact labels a step's size and its issue are drawn under. */
const STEP_FACT_LABELS = { issue: nodeFactLabel("issue"), size: nodeFactLabel("size") } as const;

/** Every step under Steps, in the order it is drawn. */
function stepRows(page: Page): Promise<StepRow[]> {
  return page.evaluate(
    ({ labels, needsLabel, noEstimate, selector }) => {
      const text = (element: Element | null) =>
        (element?.textContent ?? "").replace(/\s+/g, " ").trim();
      return [...document.querySelectorAll(selector)].map((row) => ({
        facts: [...row.querySelectorAll("[data-node-body] dt")]
          .map((label) => [text(label), text(label.nextElementSibling)])
          .filter(([label]) => labels.includes(label ?? "")),
        id: row.getAttribute("data-node-id") ?? "",
        keys: [...row.querySelectorAll("a[data-child-key]")].map((link) => ({
          href: link.getAttribute("href") ?? "",
          key: text(link),
        })),
        needs: [...row.querySelectorAll("[data-node-chip]")].flatMap((chip) =>
          text(chip.querySelector("[data-page-chrome]")) === needsLabel
            ? [text(chip.querySelector("[data-chip-name]"))]
            : []
        ),
        noEstimate: (row.textContent ?? "").split(noEstimate).length - 1,
      }));
    },
    {
      labels: [STEP_FACT_LABELS.issue, STEP_FACT_LABELS.size],
      needsLabel: BLOCK_ATTRIBUTE_LABELS.needs,
      noEstimate: PLAN_WORDS.no_estimate,
      selector: STEP_ROWS,
    }
  );
}

/** The task rows of the chart, and those of Steps. */
const CHART_ROWS = "[data-issue-page] [data-plan-chart] [data-plan-bar-row]";
const STEP_ROWS = '[data-issue-page] [data-plan-body] [data-node-row][data-node-type="plan_task"]';

/** One task row, of the chart or of Steps, as the row reads it: its node's id, the issue keys it
 *  links and its words. A chart row's track also names the issue of a task of another issue,
 *  whose start is not known (`data-plan-reason="start-unknown"`); that is no key the row is
 *  marked with, so the keys are read outside the track. */
interface TaskRow {
  readonly id: string;
  readonly keys: readonly KeyLink[];
  readonly words: string;
}

/** Every task row `rows` selects (`CHART_ROWS`, `STEP_ROWS`), in the order it is drawn. */
function taskRows(page: Page, rows: string): Promise<TaskRow[]> {
  return page.evaluate((selector) => {
    const text = (element: Element | null) =>
      (element?.textContent ?? "").replace(/\s+/g, " ").trim();
    return [...document.querySelectorAll(selector)].map((row) => ({
      id: row.getAttribute("data-node-id") ?? "",
      keys: [...row.querySelectorAll("a[data-child-key]")]
        .filter((link) => link.closest("[data-plan-track]") === null)
        .map((link) => ({
          href: link.getAttribute("href") ?? "",
          key: text(link),
        })),
      words: text(row.querySelector("[data-node-words], [data-node-first-line]")),
    }));
  }, rows);
}

/** The rows of `rows` that link an issue's key, the tasks of another issue, each by its words
 *  and its keys, ordered by their words. */
function linkedByWords(rows: readonly Omit<TaskRow, "id">[]): Omit<TaskRow, "id">[] {
  return rows
    .filter((row) => row.keys.length > 0)
    .map(({ keys, words }) => ({ keys, words }))
    .sort((one, other) => one.words.localeCompare(other.words));
}

/** The words each sized task's size is drawn in. */
const SIZE_WORDS = {
  a: "45 min",
  b: "1 h 30 min",
  childFirst: "2 h",
  childSecond: "30 min",
} as const;

/** How far apart, in px, two edges that stand at one place may be drawn. */
const PX = 2;

// SLOW(>=2s): five issues and their plans seeded, three issues' Plan views each loaded at two
// widths and read under both drawings, with the names read waited out on each.
test("Plan draws each task's size, and a parent's plan holds the steps of the issue under it in the order its read answers @phone", async ({
  browser,
}) => {
  test.setTimeout(ROW_MS);
  await phase(browser, seedPlanSizes, async (page, seeded) => {
    owedUnless(await treeReadGate(page, seeded.key));
    for (const key of [
      seeded.key,
      seeded.child,
      seeded.twins.key,
      seeded.twins.first,
      seeded.twins.second,
    ]) {
      await awaitIndexedCoverage(key);
    }
    const W = PLAN_SIZES_WORDS;
    const project = test.info().project.name;
    const planSlug = (await getArtifact(seeded.planArtifactId)).slug;
    const childSlug = (await getArtifact(seeded.childPlanArtifactId)).slug;
    const [a, b, c] = [OWN_TASKS.a, OWN_TASKS.b, OWN_TASKS.c].map((id) =>
      blockNodeId(planSlug, id)
    );
    const childKey = keyLinkOf(seeded.child);
    // The rows of the second issue's plan that are tasks of the two issues under it, each by its
    // words and its key (`linkedByWords`).
    const twinRows = linkedByWords(
      (
        [
          [seeded.twins.first, W.twinFirst],
          [seeded.twins.second, W.twinSecond],
        ] as const
      ).map(([key, words]) => ({ keys: keyLinkOf(key), words }))
    );
    for (const size of [DESKTOP, PHONE]) {
      const where = `at ${size.width} px`;
      await page.setViewportSize(size);
      const planRead = viewAnswerOf(page, "plan");
      await gotoIssue(page, presetPath(seeded.key, "plan"));

      // The chart, which the view opens on: the steps in the order the Plan read answers, b before
      // a since the read keeps the chain a, c together, then the child's two in its plan's order.
      await expect(
        planView(page, "chart"),
        `Plan does not open on the chart ${where}`
      ).toHaveAttribute("aria-pressed", "true");
      const answer = await heldAnswer(planRead, `${seeded.key}'s Plan read ${where}`);
      // The parent's plan draws a task of the issue under it by the id the tree draws every node
      // of another issue by (`tree-read/tree-nodes.ts`' `treeIdOfNode`), read off the node the
      // Plan read answers for it.
      const childTask = (blockId: string): string => {
        const read = (answer.nodes ?? []).find(
          (node) =>
            node.supertag === "plan_task" &&
            node.issue === seeded.child &&
            node.block_id === blockId
        );
        return read === undefined
          ? `no ${blockId} of ${seeded.child} in the read`
          : treeIdOfNode(read, seeded.key);
      };
      const [xa, xb] = [childTask(CHILD_TASKS.first), childTask(CHILD_TASKS.second)];
      console.log(
        `PLAN-SIZES [${project}] the child's tasks are drawn as ${xa} and ${xb} ${where}`
      );
      const order = [b, a, c, xa, xb];
      await expect
        .poll(async () => (await chartSteps(page)).map((step) => step.id), {
          message: `the chart ${where} does not draw b, a, c and then the child's two in order`,
        })
        .toEqual(order);
      const readBack = [
        ...new Set(
          (answer.nodes ?? [])
            .filter((node) => node.supertag === "plan_task")
            .map((node) => {
              const issue =
                node.issue === undefined || node.issue === seeded.key ? "own" : node.issue;
              return `${issue} ${node.block_id ?? node.id} ${node.plan?.size || "none"}`;
            })
        ),
      ].sort();
      // The read, printed so what the server answered is on the record when the row passes too.
      console.log(
        `PLAN-SIZES [${project}] the Plan read of ${seeded.key} ${where}: ${readBack.join("; ")}`
      );
      expect(readBack, `the Plan read ${where} does not answer each task's size and issue`).toEqual(
        [
          `own ${OWN_TASKS.a} ${PLAN_SIZES.a.minutes}`,
          `own ${OWN_TASKS.b} ${PLAN_SIZES.b.minutes}`,
          `own ${OWN_TASKS.c} none`,
          `${seeded.child} ${CHILD_TASKS.first} ${PLAN_SIZES.childFirst.minutes}`,
          `${seeded.child} ${CHILD_TASKS.second} ${PLAN_SIZES.childSecond.minutes}`,
        ].sort()
      );

      // A need and a statement are named by the words the batched names read gives, which lands
      // after the blocks are read: the chart is read once c names a and the child's xb names xa,
      // each by the needed task's first line, and a, b and c each name the one statement they
      // serve, by its words.
      await expect
        .poll(async () => (await chartSteps(page)).find((step) => step.id === c)?.needs, {
          message: `c does not name a, which it needs, by a's first line ${where}`,
        })
        .toEqual([{ id: a, words: W.a }]);
      await expect
        .poll(async () => (await chartSteps(page)).find((step) => step.id === xb)?.needs, {
          message: `the child's xb does not name xa, which it needs, by xa's first line ${where}`,
        })
        .toEqual([{ id: xa, words: W.childFirst }]);
      await expect
        .poll(
          async () =>
            (await chartSteps(page))
              .filter((step) => [a, b, c].includes(step.id))
              .map((step) => step.serves),
          { message: `a step of the issue's own does not name its statement by its words ${where}` }
        )
        .toEqual([[W.statements[1]], [W.statements[0]], [W.statements[2]]]);
      const chart = await chartSteps(page);
      const step = (id: string) => chart.find((one) => one.id === id);
      // a and b, the issue's own steps that hold a size and need nothing, each plan from now, as
      // long as its size; c holds no size, and the child's two are another issue's tasks, whose
      // start the page does not know, so neither draws a planned bar (dispatch://INFRA-5519 R2).
      const sized = [
        { id: a, minutes: PLAN_SIZES.a.minutes },
        { id: b, minutes: PLAN_SIZES.b.minutes },
      ].map((one) => ({ ...one, bar: step(one.id)?.bar ?? null }));
      const widths = sized
        .map(({ bar, id, minutes }) => `${id} ${minutes} min ${bar?.width.toFixed(1) ?? "no"} px`)
        .join(", ");
      console.log(`PLAN-SIZES [${project}] the planned bars ${where}: ${widths}`);
      expect(
        sized.map(({ bar }) => (bar === null ? null : (bar.to - bar.from) / 60_000)),
        `the planned bars of a and b ${where} do not run as many minutes as their sizes: ${widths}`
      ).toEqual([PLAN_SIZES.a.minutes, PLAN_SIZES.b.minutes]);
      const perMinute =
        sized.reduce((sum, one) => sum + (one.bar?.width ?? 0), 0) /
        sized.reduce((sum, one) => sum + one.minutes, 0);
      expect(
        sized
          .filter(({ bar, minutes }) => Math.abs((bar?.width ?? 0) - minutes * perMinute) > PX)
          .map(({ id }) => id),
        `the planned bars ${where} are not as long as their sizes on one scale, 45 : 90: ${widths}`
      ).toEqual([]);
      expect(
        PLAN_SIZES.a.minutes * perMinute,
        `the shorter planned bar ${where} draws no box: ${widths}`
      ).toBeGreaterThan(10);
      expect(
        order.map((id) => step(id)?.size),
        `a step ${where} does not draw its size in words, or "No estimate" where it holds none`
      ).toEqual([
        SIZE_WORDS.b,
        SIZE_WORDS.a,
        PLAN_WORDS.no_estimate,
        SIZE_WORDS.childFirst,
        SIZE_WORDS.childSecond,
      ]);
      expect(
        order.map((id) => (step(id)?.bar ?? null) !== null),
        `${where} a step other than a and b draws a planned bar, or one of them draws none`
      ).toEqual([true, true, false, false, false]);
      // A step that draws no planned bar says why in its track: c holds no size, and each of the
      // child's two names its issue, a link to it (Reading 9 of INFRA-5519's plan).
      expect(
        order.map((id) => step(id)?.reason ?? null),
        `${where} c does not say it holds no estimate, or a task of the child that its start is not known`
      ).toEqual([null, null, "no-estimate", "start-unknown", "start-unknown"]);
      expect(
        order.map((id) => step(id)?.says),
        `${where} c's track does not say "No estimate", or a track of the child's two does not name the child`
      ).toEqual(["", "", PLAN_WORDS.no_estimate, seeded.child, seeded.child]);
      expect(
        order.map((id) => step(id)?.trackKeys),
        `${where} the track of a task of the child does not link the child's key`
      ).toEqual([[], [], [], childKey, childKey]);
      // Two steps that need nothing both plan from now, so their planned bars start together.
      expect(
        step(a)?.bar?.from ?? Number.NaN,
        `a's planned bar ${where} does not start where b's, which needs nothing either, starts`
      ).toBe(step(b)?.bar?.from ?? Number.NaN);
      expect(
        Math.abs((step(a)?.bar?.left ?? Number.NaN) - (step(b)?.bar?.left ?? 0)),
        `a's planned bar ${where} is not drawn where b's starts`
      ).toBeLessThanOrEqual(PX);
      expect(
        order.map((id) => step(id)?.keys),
        `the chart ${where} does not mark each of the child's rows, and none of the issue's own, with the child's key`
      ).toEqual([[], [], [], childKey, childKey]);

      // The steps: the same order, each with its size as a fact, the child's with its key.
      await planView(page, "steps").click();
      await expect(
        planView(page, "steps"),
        `Steps does not take the switch ${where}`
      ).toHaveAttribute("aria-pressed", "true");
      await expect
        .poll(async () => (await stepRows(page)).map((row) => row.id), {
          message: `the steps ${where} do not stand b, a, c and then the child's two in order`,
        })
        .toEqual(order);
      await expect
        .poll(async () => (await stepRows(page)).find((row) => row.id === c)?.needs, {
          message: `c's needs chip ${where} does not name a by a's first line`,
        })
        .toEqual([W.a]);
      await expect
        .poll(async () => (await stepRows(page)).find((row) => row.id === xb)?.needs, {
          message: `the child's xb's needs chip ${where} does not name xa by xa's first line`,
        })
        .toEqual([W.childFirst]);
      const steps = await stepRows(page);
      const { issue: issueLabel, size: sizeLabel } = STEP_FACT_LABELS;
      expect(
        steps.map((row) => row.facts),
        `a step ${where} does not draw its size, and the child's its issue, as facts`
      ).toEqual([
        [[sizeLabel, SIZE_WORDS.b]],
        [[sizeLabel, SIZE_WORDS.a]],
        [[sizeLabel, PLAN_WORDS.no_estimate]],
        [
          [issueLabel, seeded.child],
          [sizeLabel, SIZE_WORDS.childFirst],
        ],
        [
          [issueLabel, seeded.child],
          [sizeLabel, SIZE_WORDS.childSecond],
        ],
      ]);
      expect(
        steps.slice(0, 3).reduce((sum, row) => sum + row.noEstimate, 0),
        `"No estimate" is not drawn once among the issue's own steps ${where}`
      ).toBe(1);
      expect(
        steps.map((row) => row.keys),
        `the steps ${where} do not link the child's key on each of its steps, and on none of the issue's own`
      ).toEqual([[], [], [], childKey, childKey]);

      // The child's own plan: its two tasks in the same order, xb naming xa as it needs it, with
      // no key mark.
      const childOrder = [CHILD_TASKS.first, CHILD_TASKS.second].map((id) =>
        blockNodeId(childSlug, id)
      );
      const [ownXa, ownXb] = childOrder;
      await gotoIssue(page, presetPath(seeded.child, "plan"));
      await expect
        .poll(async () => (await chartSteps(page)).map((one) => one.id), {
          message: `the child's chart ${where} does not draw its two tasks in their order`,
        })
        .toEqual(childOrder);
      await expect
        .poll(async () => (await chartSteps(page)).find((one) => one.id === ownXb)?.needs, {
          message: `on the child's own chart ${where} xb does not name xa by xa's first line`,
        })
        .toEqual([{ id: ownXa, words: W.childFirst }]);
      const childChart = await chartSteps(page);
      expect(
        childChart.map((one) => one.size),
        `the child's chart ${where} does not draw its sizes`
      ).toEqual([SIZE_WORDS.childFirst, SIZE_WORDS.childSecond]);
      expect(
        childChart.map((one) => one.keys),
        `the child's own chart ${where} marks a task with a key`
      ).toEqual([[], []]);
      await planView(page, "steps").click();
      await expect
        .poll(async () => (await stepRows(page)).map((row) => row.id), {
          message: `the child's steps ${where} do not stand in the order of its parent's plan`,
        })
        .toEqual(childOrder);
      await expect
        .poll(async () => (await stepRows(page)).find((row) => row.id === ownXb)?.needs, {
          message: `on the child's own steps ${where} xb's needs chip does not name xa by xa's first line`,
        })
        .toEqual([W.childFirst]);
      const childSteps = await stepRows(page);
      expect(
        childSteps.map((row) => row.facts),
        `the child's own steps ${where} draw an issue fact, or no size`
      ).toEqual([[[sizeLabel, SIZE_WORDS.childFirst]], [[sizeLabel, SIZE_WORDS.childSecond]]]);
      await expect(
        planBody(page).locator("a[data-child-key]"),
        `the child's own steps ${where} link an issue key`
      ).toHaveCount(0);

      // The second issue's plan: its own `t1` and the `t1` of each of the two issues under it
      // (R19 (2)). Each of the two of another issue is a row of its own, which draws its own
      // issue's words and is marked with that issue's key, on the chart and under Steps.
      await gotoIssue(page, presetPath(seeded.twins.key, "plan"));
      await expect(
        planView(page, "chart"),
        `the second issue's Plan does not open on the chart ${where}`
      ).toHaveAttribute("aria-pressed", "true");
      for (const [drawing, rows] of [
        ["chart", CHART_ROWS],
        ["steps", STEP_ROWS],
      ] as const) {
        if (drawing === "steps") await planView(page, "steps").click();
        await expect
          .poll(async () => linkedByWords(await taskRows(page, rows)), {
            message:
              `the second issue's ${drawing} ${where} does not draw each issue's t1 as a row of its ` +
              "own, with that issue's words and its key",
          })
          .toEqual(twinRows);
        const ids = (await taskRows(page, rows)).map((row) => row.id);
        expect(
          new Set(ids).size,
          `the second issue's ${drawing} ${where} draws two rows by one id: ${ids.join(", ")}`
        ).toBe(ids.length);
      }
    }
  });
});
