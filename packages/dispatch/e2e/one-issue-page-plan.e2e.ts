/** @stack real the Plan tab orders the plan's blocks and needs the server stored, charts them
 *  from the step records Legion's daemon persists, and lists each task's runs from the steps read */
import type { Locator, Page } from "@playwright/test";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { PLAN_WORDS } from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import {
  changeIssueStatus,
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifact,
  patchIssue,
  putStep,
} from "./api";
import { readsBlocks } from "./document-reads";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { type PlanOrderSeed, seedPlanOrder } from "./issue-layout-seed";
import { PLAN_ORDER_TASKS, specBlockRef } from "./issue-layout-seed-text";
import { gotoIssue, iconRail, openDetails, phase } from "./issue-page";
import { DESKTOP, nodeRow } from "./issue-page-g";
import { liveUpdateTakesTheParentLink } from "./issue-page-h";
import { focusedNodeId } from "./issue-page-i";
import { planBody, planView, seedPlanMarks } from "./issue-page-k";
import { putPlan, putStepExperiment, watchStepsReads } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { viewportAt } from "./issue-page-p";
import { expect, test } from "./test";
import { expectNothingLater, watchLoad } from "./traffic";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

const PHONE_K = { height: 664, width: 390 } as const;

const RUNS = "Steps and runs";

function planPath(key: string, rest = ""): string {
  return `${presetPath(key, "plan")}${rest}`;
}

function seedSizedPlanOrder(): Promise<PlanOrderSeed> {
  const T = PLAN_ORDER_TASKS;
  return seedPlanOrder({ sized: [T.first, T.second, T.third, T.loose] });
}

async function planOrderPlaces(seeded: PlanOrderSeed) {
  const planSlug = (await getArtifact(seeded.planArtifactId)).slug;
  const step = (blockId: string) => blockNodeId(planSlug, blockId);
  const T = PLAN_ORDER_TASKS;
  return {
    bars: [step(T.third), step(T.second), step(T.first), step(T.loose)],
    charted: [step(T.third), step(T.second), step(T.first), "cycle", step(T.loose)],
    planSlug,
    step,
    stepped: [T.third, T.second, T.first, T.knotA, T.knotB, T.loose],
  };
}

function stepsList(page: Page): Locator {
  return planBody(page).locator("[data-plan-steps]");
}

function stepRows(page: Page): Locator {
  return stepsList(page).locator(":scope > li");
}

function stepIds(page: Page): Promise<string[]> {
  return stepRows(page).evaluateAll((rows) =>
    rows.map(
      (row) =>
        row.getAttribute("data-plan-task") ??
        `run:${row.getAttribute("data-plan-run-task") ?? "<none>"}`
    )
  );
}

function taskRow(page: Page, id: string): Locator {
  return stepsList(page).locator(`:scope > li[data-plan-task="${id}"]`);
}

function runTaskRow(page: Page, task: string): Locator {
  return stepsList(page).locator(`:scope > li[data-plan-run-task="${task}"]`);
}

function runsOf(row: Locator): Locator {
  return row.locator("[data-plan-runs]").getByRole("button", { exact: true, name: RUNS }).first();
}

async function openRuns(row: Locator, what: string): Promise<void> {
  const runs = runsOf(row);
  await expect(row.locator("[data-plan-runs]"), `${what} holds no "${RUNS}"`).toHaveCount(1);
  await expect(runs, `${what}'s "${RUNS}" is open before a press`).toHaveAttribute(
    "aria-expanded",
    "false"
  );
  await runs.click();
  await expect(runs, `a press on ${what}'s "${RUNS}" does not open it`).toHaveAttribute(
    "aria-expanded",
    "true"
  );
}

function runsTable(page: Page, task: string): Locator {
  return planBody(page).getByRole("table", { exact: true, name: `Steps of task ${task}` });
}

function stepTask(page: Page, task: string): Locator {
  return planBody(page).locator(`section[data-step-task="${task}"]`);
}

async function showSteps(page: Page): Promise<void> {
  await planView(page, "steps").click();
  await expect(planView(page, "steps")).toHaveAttribute("aria-pressed", "true");
  await expect(stepsList(page), '"Tasks" draws no list of the steps').toHaveCount(1);
}

async function boxOf(
  locator: Locator,
  what: string
): Promise<{ height: number; width: number; x: number; y: number }> {
  const box = await locator.boundingBox();
  expect(box, `${what} draws no box`).not.toBeNull();
  return box ?? { height: 0, width: 0, x: 0, y: 0 };
}

// SLOW(>=2s): a seeded plan read in both views at two widths.
test("the Plan tab names a needed task by its words, with no mark of their source @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedPlanMarks, async (page, seeded) => {
    const planSlug = (await getArtifact(seeded.planArtifactId)).slug;
    const first = blockNodeId(planSlug, "t1");
    const second = blockNodeId(planSlug, "t2");
    const expectPlainWords = (words: string, what: string) => {
      expect(
        ["*", "\\", ":::", "dispatch://"].filter((mark) => words.includes(mark)),
        `${what} draws a mark of its source`
      ).toEqual([]);
    };
    const expectPlainNeed = (words: string) => {
      expectPlainWords(words, "a need");
      expect(words, "a need drops the number its task's words start with").toMatch(/^1\./);
      expect(words, "a need is not named by the words of the task it needs").toContain("Stand");
    };
    for (const size of [DESKTOP, PHONE_K]) {
      await page.setViewportSize(size);
      await gotoIssue(page, planPath(seeded.key));
      await expect(
        planView(page, "chart"),
        `Plan does not open on the chart at ${size.width} px`
      ).toHaveAttribute("aria-pressed", "true");
      const need = nodeRow(page, second).first().locator("[data-plan-need]");
      await expect(need.first(), `t2's need draws no words at ${size.width} px`).toHaveText(/\S/);
      for (const [id, words] of [
        [first, "Stand"],
        [second, "Read"],
      ] as const) {
        await expect(
          nodeRow(page, id).first().locator("[data-node-words]"),
          "a chart row names its step by its number alone"
        ).toContainText(words);
      }
      await expect(need, `t2 does not name the task it needs at ${size.width} px`).toHaveCount(1);
      await expect(need).toHaveAttribute("data-plan-need", first);
      expectPlainNeed(await need.innerText());
      const serves = nodeRow(page, second).first().locator("[data-plan-serve]");
      await expect(serves, "t2 does not name both statements it serves").toHaveCount(2);
      expect(
        (await serves.allInnerTexts()).filter((words) =>
          ["*", "\\"].some((mark) => words.includes(mark))
        ),
        "a statement chip draws a mark of its source"
      ).toEqual([]);

      await showSteps(page);
      const row = taskRow(page, "t2");
      const stepNeed = row.locator("[data-plan-need]");
      await expect(
        stepNeed,
        `t2's step does not name the task it needs at ${size.width} px`
      ).toHaveCount(1);
      await expect(stepNeed).toHaveAttribute("data-plan-need", first);
      await expect(stepNeed).toHaveText(/\S/);
      expectPlainNeed(await stepNeed.innerText());
      for (const [id, words] of [
        ["t1", "Stand"],
        ["t2", "Read"],
      ] as const) {
        const link = taskRow(page, id).locator("[data-node-words]");
        await expect(link, `the step of ${id} is not named by its words`).toContainText(words);
        expectPlainWords(await link.innerText(), `the step of ${id}`);
      }
      await expect(row.locator("[data-plan-serve]")).toHaveCount(2);
      expect(
        (await row.locator("[data-plan-serve]").allInnerTexts()).filter((words) =>
          ["*", "\\"].some((mark) => words.includes(mark))
        ),
        "a statement of a step draws a mark of its source"
      ).toEqual([]);
    }
  });
});

// SLOW(>=2s): it seeds the ordered plan, loads the chart at a step's address, and goes back.
test("the Plan tab's chart drawn again after the shell's fallback lands the address's step", async ({
  browser,
}) => {
  await phase(browser, seedSizedPlanOrder, async (page, seeded) => {
    const { step } = await planOrderPlaces(seeded);
    const T = PLAN_ORDER_TASKS;
    const inboxCode = Promise.withResolvers<void>();
    let asked = 0;
    await page.route(
      (url) => /\/assets\/inbox-surface-[^/]*\.js$/.test(url.pathname),
      async (route) => {
        asked += 1;
        await inboxCode.promise;
        await route.continue();
      }
    );
    try {
      await gotoIssue(page, planPath(seeded.key, `#b-${T.first}`));
      await expect
        .poll(() => focusedNodeId(page), { message: `#b-${T.first} does not focus its row` })
        .toBe(step(T.first));

      await iconRail(page).getByRole("link", { exact: true, name: "Dispatch" }).click();
      await expect
        .poll(() => asked, { message: "the press on Dispatch asked for no Inbox code" })
        .toBeGreaterThan(0);

      await page.goBack();
      await expect(page).toHaveURL(new RegExp(`${planPath(seeded.key)}#b-${T.first}$`));
      await expect
        .poll(() => focusedNodeId(page), {
          message: "the chart drawn again leaves the focus on no step of its own",
        })
        .toBe(step(T.first));
    } finally {
      inboxCode.resolve();
    }
  });
});

// SLOW(>=2s): seeds two tasks, holds the plan's blocks, and waits for a live parent removal.
test("a late Plan tab address after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  await createProject({ key: "VLP", name: "View landings" });
  const parent = await createIssue({ project: "VLP", title: "Parent" });
  const issue = await createIssue({
    force: true,
    parent: parent.key,
    project: "VLP",
    spec: ":::requirement{#r1}\nThe chart draws every task of the plan.\n:::\n",
    title: "A late plan task",
  });
  const serves = specBlockRef(issue.key, "r1");
  const plan = await createIssueArtifact(issue.key, {
    content: `The plan.\n\n:::plan_task{#t1 serves="${serves}"}\nStand the harness up.\n:::\n\n:::plan_task{#t2 serves="${serves}"}\nRead the chart back.\n:::\n`,
    name: "plan.md",
  });
  const task = blockNodeId((await getArtifact(plan.artifact.id)).slug, "t2");
  const reader = await asUser(browser, "alice");
  try {
    await withIssuePage(reader, "alice");
    const page = await reader.newPage();
    await page.setViewportSize(DESKTOP);
    const blocks = Promise.withResolvers<void>();
    let held = 0;
    await page.route(
      (url) => readsBlocks(url, plan.artifact.id),
      async (route) => {
        held += 1;
        await blocks.promise;
        await route.continue();
      }
    );
    const traffic = await watchLoad(page);
    await gotoIssue(page, `${presetPath(issue.key, "plan")}#b-t2`);
    await expect.poll(() => held).toBeGreaterThan(0);
    await expect(planBody(page)).toBeVisible();
    await expect(planBody(page).locator("[data-node-row]")).toHaveCount(0);
    await openDetails(page);
    await liveUpdateTakesTheParentLink(page, issue.key, parent.key);
    const row = planBody(page).locator(`[data-node-row][data-node-id="${task}"]`);
    await expect(row).toHaveCount(0);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    blocks.resolve();
    await expectNothingLater(page, traffic, () => expect(row).toHaveCount(1));
    await expectStillOnBody(page, offsets, before, "the addressed task's chart row was drawn");
  } finally {
    await reader.close();
  }
});

interface SeededRun {
  readonly cells: {
    readonly agent: string;
    readonly attempt: string;
    readonly model: string;
    readonly result: string;
    readonly role: string;
    readonly step: string;
    readonly type: string;
  };
  readonly ended: string | null;
  readonly id: string;
  readonly input: Parameters<typeof putStep>[2];
  readonly started: string | null;
  readonly task: string;
}

const NO_CELL = "—";

const stepAt = (time: string) => `2026-11-16T${time}:00Z`;

async function seedSteps(): Promise<{ key: string; runs: readonly SeededRun[] }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Runs of two tasks" });
  const agent = (role: string) => `legion-core-${issue.key.toLowerCase()}-${role}`;
  const run = (input: SeededRun["input"], cells: SeededRun["cells"]): SeededRun => ({
    cells,
    ended: input.ended_at ?? null,
    id: crypto.randomUUID(),
    input,
    started: input.started_at ?? null,
    task: input.task ?? "",
  });
  const implementer = { agent: agent("implementer"), role: "implementer", type: "implementation" };
  const runs = [
    run(
      {
        ...implementer,
        ended_at: stepAt("08:30"),
        generation: 1,
        kind: "step",
        model: "anthropic/claude-opus-5",
        result: "passed",
        started_at: stepAt("08:00"),
        step: 1,
        task: "docs",
        type: "documentation",
      },
      {
        agent: agent("implementer"),
        attempt: "1",
        model: "anthropic/claude-opus-5",
        result: "passed",
        role: "implementer",
        step: "1",
        type: "documentation",
      }
    ),
    run(
      {
        ...implementer,
        ended_at: stepAt("09:40"),
        generation: 1,
        kind: "step",
        model: "anthropic/claude-opus-5",
        result: "passed",
        started_at: stepAt("09:00"),
        step: 2,
        task: "default",
      },
      {
        agent: agent("implementer"),
        attempt: "1",
        model: "anthropic/claude-opus-5",
        result: "passed",
        role: "implementer",
        step: "2",
        type: "implementation",
      }
    ),
    run(
      {
        agent: agent("reviewer"),
        ended_at: stepAt("10:30"),
        generation: 1,
        kind: "step",
        model: "openai/gpt-6.1-sol",
        result: "failed",
        returned_to: 2,
        role: "reviewer",
        started_at: stepAt("10:00"),
        step: 4,
        task: "default",
        type: "review",
      },
      {
        agent: agent("reviewer"),
        attempt: "1",
        model: "openai/gpt-6.1-sol",
        result: "failed, returned to step 2",
        role: "reviewer",
        step: "4",
        type: "review",
      }
    ),
    run(
      {
        ...implementer,
        generation: 1,
        kind: "step",
        started_at: stepAt("10:31"),
        step: 2,
        task: "default",
      },
      {
        agent: agent("implementer"),
        attempt: "2",
        model: NO_CELL,
        result: "running",
        role: "implementer",
        step: "2",
        type: "implementation",
      }
    ),
    run(
      {
        ended_at: stepAt("11:00"),
        generation: 1,
        kind: "merge",
        result: "passed",
        role: "merger",
        step: 0,
        task: "default",
      },
      {
        agent: NO_CELL,
        attempt: "1",
        model: NO_CELL,
        result: "passed",
        role: "merger",
        step: "Merge",
        type: NO_CELL,
      }
    ),
  ];
  for (const seeded of runs) await putStep(issue.key, seeded.id, seeded.input);
  return { key: issue.key, runs };
}

function runRow(page: Page, run: SeededRun): Locator {
  const at = run.started ?? run.ended ?? "";
  return runsTable(page, run.task)
    .locator("tbody tr")
    .filter({ has: page.locator(`time[datetime="${at}"]`) });
}

async function expectRunDrawn(page: Page, run: SeededRun, what: string): Promise<void> {
  const row = runRow(page, run);
  await expect(row, `${what}: the steps draw no row of run ${run.id}`).toHaveCount(1);
  const cells = row.getByRole("cell");
  const places = {
    agent: 3,
    attempt: 5,
    model: 4,
    result: 8,
    role: 1,
    step: 0,
    type: 2,
  } as const;
  for (const [field, place] of Object.entries(places) as [keyof SeededRun["cells"], number][]) {
    await expect(cells.nth(place), `${what}: the ${field} of run ${run.id}`).toHaveText(
      run.cells[field]
    );
  }
  for (const [field, place, at] of [
    ["started", 6, run.started],
    ["ended", 7, run.ended],
  ] as const) {
    const cell = cells.nth(place);
    if (at === null) {
      await expect(cell, `${what}: run ${run.id} draws a time it has no ${field} for`).toHaveText(
        NO_CELL
      );
      continue;
    }
    await expect
      .poll(async () => Date.parse((await cell.locator("time").getAttribute("datetime")) ?? ""), {
        message: `${what}: the ${field} of run ${run.id} names another instant`,
      })
      .toBe(Date.parse(at));
  }
}

function cutValues(page: Page): Promise<string[]> {
  return planBody(page).evaluate((body) => {
    const found: string[] = [];
    for (const cell of body.querySelectorAll<HTMLElement>("[data-plan-steps] td")) {
      const what = `"${(cell.textContent ?? "").trim()}"`;
      if (cell.scrollWidth > cell.clientWidth + 1) {
        found.push(`${what} is ${cell.scrollWidth} px in ${cell.clientWidth} px`);
      }
      for (const part of [cell, ...cell.querySelectorAll<HTMLElement>("*")]) {
        const style = getComputedStyle(part);
        if (style.textOverflow === "ellipsis" || style.webkitLineClamp !== "none") {
          found.push(`${what} is cut by ${part.tagName}'s ellipsis or line clamp`);
        }
      }
    }
    return found;
  });
}

// SLOW(>=2s): five step records written, and the Plan tab's steps opened at two widths.
test("each task's row in the Plan tab's steps opens its runs, each as its record holds it, whole at every width @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedSteps, async (page, seeded) => {
    const desktopProject = test.info().project.name !== "iphone";
    for (const width of desktopProject ? [1440, 390] : [390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, planPath(seeded.key));
      await showSteps(page);
      for (const task of ["docs", "default"]) {
        await expect(runsTable(page, task), `${task}'s runs are drawn before a press`).toHaveCount(
          0
        );
        await openRuns(runTaskRow(page, task), `the row of ${task}`);
      }
      for (const run of seeded.runs) await expectRunDrawn(page, run, `at ${width} px`);
      await expect(
        runsTable(page, "default").locator("tbody tr"),
        `default's runs are not its four records at ${width} px`
      ).toHaveCount(4);
      expect(await cutValues(page), `a value of a run is not whole at ${width} px`).toEqual([]);
      await assertPageFits(page);
    }
  });
});

// SLOW(>=2s): writes five step records and waits for a real event, its read and catch-up.
test("a task's opened runs draw a run whose record reaches the server after its event's refresh has read", async ({
  browser,
}) => {
  await phase(browser, seedSteps, async (page, seeded) => {
    const reads = watchStepsReads(page, seeded.key);
    await gotoIssue(page, planPath(seeded.key));
    await showSteps(page);
    await openRuns(runTaskRow(page, "default"), "the row of default");
    await expect(runsTable(page, "default").locator("tbody tr")).toHaveCount(4);
    await expect
      .poll(() => reads.sent() > 0 && reads.quietFor(0), {
        message: "the opening read of the steps did not answer",
      })
      .toBe(true);

    const eventRead = reads.sent();
    await patchIssue(seeded.key, { status: "in_progress" });
    await expect
      .poll(() => reads.answered(eventRead), {
        message: "no read of the steps after the status moved has answered",
      })
      .toBe(true);

    const late = crypto.randomUUID();
    const started = new Date().toISOString();
    await putStep(seeded.key, late, {
      agent: `legion-core-${seeded.key.toLowerCase()}-reviewer`,
      generation: 1,
      kind: "step",
      model: "openai/gpt-6.1-sol",
      role: "reviewer",
      started_at: started,
      step: 4,
      task: "default",
      type: "review",
    });
    await expect(
      runsTable(page, "default").locator("tbody tr"),
      "the run written after its event's read was never drawn"
    ).toHaveCount(5, { timeout: 10_000 });
  });
});

async function seedExperiment(): Promise<{ named: string; unnamed: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const named = await createIssue({ project: "CORE", title: "Runs of an experiment" });
  const unnamed = await createIssue({ project: "CORE", title: "Runs of a newest run with none" });
  const write = async (
    key: string,
    generation: number,
    task: string,
    drawn?: Parameters<typeof putStepExperiment>[2]
  ) => {
    const id = crypto.randomUUID();
    await putStep(key, id, {
      agent: `legion-core-${key.toLowerCase()}-implementer`,
      ended_at: stepAt(`${9 + generation}:30`),
      generation,
      kind: "step",
      model: "anthropic/claude-opus-5",
      result: "passed",
      role: "implementer",
      started_at: stepAt(`${9 + generation}:00`),
      step: 2,
      task,
      type: "implementation",
    });
    if (drawn !== undefined) await putStepExperiment(key, id, drawn);
  };
  const first = { experiment: "planning", variant: "a" };
  const newest = { experiment: "planning", variant: "b" };
  await write(named.key, 1, "default", first);
  await write(named.key, 2, "default", newest);
  await write(named.key, 2, "docs", newest);
  await write(unnamed.key, 1, "default", first);
  await write(unnamed.key, 2, "default");
  return { named: named.key, unnamed: unnamed.key };
}

// SLOW(>=2s): nine step and experiment records written, and two issues loaded at two widths.
test("the Plan tab's steps name the experiment and the variant of the newest run once above the rows, and none where none is named", async ({
  browser,
}) => {
  await phase(browser, seedExperiment, async (page, seeded) => {
    for (const width of [1440, 390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, planPath(seeded.named));
      await showSteps(page);
      await expect(
        stepRows(page),
        `the steps of ${seeded.named} do not draw its two tasks at ${width} px`
      ).toHaveCount(2);
      const line = planBody(page).locator("[data-step-variant]");
      await expect(
        line,
        `the steps draw no experiment line for the newest run of ${seeded.named} at ${width} px`
      ).toHaveCount(1);
      await expect(line, `the experiment line at ${width} px`).toHaveText(
        "Experiment planning: variant b"
      );
      await expect(
        planBody(page).getByText(/^Experiment /u),
        `the steps draw more than one experiment line at ${width} px`
      ).toHaveCount(1);
      const lineBox = await boxOf(line, "the experiment line");
      expect(
        lineBox.y + lineBox.height,
        `the experiment line is not above the rows at ${width} px`
      ).toBeLessThanOrEqual((await boxOf(stepRows(page).first(), "the first row")).y + 1);

      await gotoIssue(page, planPath(seeded.unnamed));
      await showSteps(page);
      await expect(stepRows(page)).toHaveCount(1);
      await expect(
        planBody(page).getByText(/^Experiment /u),
        `the steps of ${seeded.unnamed} draw an experiment its newest run does not name at ${width} px`
      ).toHaveCount(0);
      await expect(planBody(page).locator("[data-step-variant]")).toHaveCount(0);
    }
  });
});

async function seedPlannedSteps(): Promise<{ planned: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const planned = await createIssue({ project: "CORE", title: "Runs of a plan" });
  await putPlan(planned.key, [
    { id: "docs", needs: [], steps: ["implementer"] },
    { id: "default", needs: [], steps: ["implementer", "reviewer"] },
    { id: "release", needs: ["docs", "default"], steps: ["tester"] },
    { id: "cleanup", steps: ["reviewer"] },
  ]);
  const run = (task: string, step: number, role: string, from: string, to?: string) => {
    const input: Parameters<typeof putStep>[2] = {
      agent: `legion-core-${planned.key.toLowerCase()}-${role}`,
      generation: 1,
      kind: "step",
      model: "anthropic/claude-opus-5",
      role,
      started_at: stepAt(from),
      step,
      task,
      type: role === "reviewer" ? "review" : "implementation",
    };
    return putStep(
      planned.key,
      crypto.randomUUID(),
      to === undefined ? input : { ...input, ended_at: stepAt(to), result: "passed" }
    );
  };
  await run("earlier", 1, "implementer", "07:00", "07:30");
  await run("docs", 1, "implementer", "08:00", "08:30");
  await run("default", 1, "implementer", "09:00", "09:40");
  await run("default", 2, "reviewer", "10:00");
  return { planned: planned.key };
}

async function seedPlannedAndUnrunSteps(): Promise<{ planned: string; unrun: string }> {
  const seeded = await seedPlannedSteps();
  const unrun = await createIssue({ project: "CORE", title: "A plan none of whose steps ran" });
  await putPlan(unrun.key, [
    { id: "default", needs: [], steps: ["implementer", "reviewer"] },
    { id: "docs", needs: ["default"], steps: ["implementer"] },
  ]);
  return { ...seeded, unrun: unrun.key };
}

const PLANNED_TASKS = ["docs", "default", "release", "cleanup", "earlier"] as const;

async function openEveryTasksRuns(
  page: Page,
  key: string,
  tasks: readonly string[]
): Promise<void> {
  await gotoIssue(page, planPath(key));
  await showSteps(page);
  for (const task of tasks) await openRuns(runTaskRow(page, task), `the row of ${task}`);
}

function needsLine(page: Page, task: string): Locator {
  return stepTask(page, task)
    .locator(":scope > p")
    .filter({ hasText: /^Needs / });
}

// SLOW(>=2s): a plan and four step records written, and each task's runs opened.
test("a task's opened runs name the tasks of the plan it needs, and say where its plan recorded none", async ({
  browser,
}) => {
  await phase(browser, seedPlannedSteps, async (page, seeded) => {
    await openEveryTasksRuns(page, seeded.planned, PLANNED_TASKS);
    await expect(
      planBody(page).locator("tbody tr"),
      `the steps of ${seeded.planned} do not draw its four runs`
    ).toHaveCount(4);
    await expect(
      needsLine(page, "release"),
      "the steps do not name the two tasks of the plan release needs"
    ).toHaveText("Needs docs, default");
    await expect(
      stepTask(page, "release").locator(":scope > p + ol"),
      "release's line of needs is not directly above its planned steps"
    ).toHaveCount(1);
    await expect(
      needsLine(page, "cleanup"),
      "the steps do not say that cleanup's plan node recorded no needs"
    ).toHaveText("Needs not recorded");
    await expect(
      runsTable(page, "earlier").locator("tbody tr"),
      "earlier draws no run"
    ).toHaveCount(1);
    for (const task of ["docs", "default", "earlier"]) {
      await expect(
        needsLine(page, task),
        `${task}, which needs no task or which the plan does not hold, draws a line of needs`
      ).toHaveCount(0);
    }
  });
});

// SLOW(>=2s): a plan and four step records written, and each task's runs opened.
test("a task's opened runs list the steps the plan gives it, each with its place, name and state, above its runs", async ({
  browser,
}) => {
  await phase(browser, seedPlannedSteps, async (page, seeded) => {
    await openEveryTasksRuns(page, seeded.planned, PLANNED_TASKS);
    for (const [task, steps] of [
      ["docs", ["1 implementer passed"]],
      ["default", ["1 implementer passed", "2 reviewer running"]],
      ["release", ["1 tester not started"]],
      ["cleanup", ["1 reviewer not started"]],
    ] as const) {
      const planned = stepTask(page, task).getByRole("list", {
        exact: true,
        name: `Planned steps of task ${task}`,
      });
      await expect(planned, `the steps list no planned steps of ${task}`).toHaveCount(1);
      await expect(
        planned.getByRole("listitem"),
        `the planned steps of ${task} do not each read their place, their name and their state`
      ).toHaveText([...steps]);
    }
    const above = await boxOf(
      stepTask(page, "default").getByRole("list", { name: "Planned steps of task default" }),
      "default's planned steps"
    );
    expect(
      above.y + above.height,
      "default's planned steps are not above its runs"
    ).toBeLessThanOrEqual((await boxOf(runsTable(page, "default"), "default's runs")).y + 1);
    await expect(runsTable(page, "default").locator("tbody tr")).toHaveCount(2);
    await expect(
      runsTable(page, "earlier").locator("tbody tr"),
      "earlier draws no run"
    ).toHaveCount(1);
    await expect(
      stepTask(page, "earlier").locator("ol"),
      "earlier, which the plan does not hold, lists planned steps"
    ).toHaveCount(0);
  });
});

// SLOW(>=2s): two plans and four step records written, and two issues' runs opened.
test("a task's opened runs say that a task of the plan has no run yet, and a plan none of whose steps ran reads no None", async ({
  browser,
}) => {
  await phase(browser, seedPlannedAndUnrunSteps, async (page, seeded) => {
    await openEveryTasksRuns(page, seeded.planned, PLANNED_TASKS);
    for (const task of ["release", "cleanup"]) {
      await expect(
        stepTask(page, task).locator(":scope > ol + p"),
        `the steps do not say, under its planned steps, that none of ${task}'s steps has run`
      ).toHaveText(`No step of task ${task} has run yet.`);
      await expect(runsTable(page, task)).toHaveCount(0);
    }
    for (const task of ["docs", "default", "earlier"]) {
      await expect(
        stepTask(page, task).getByText(`No step of task ${task} has run yet.`),
        `${task}, which ran, says that none of its steps has run`
      ).toHaveCount(0);
    }

    await openEveryTasksRuns(page, seeded.unrun, ["default", "docs"]);
    await expect(
      planBody(page).getByText(/^No step of task /u),
      `the steps of ${seeded.unrun} do not draw its plan's tasks, each saying none of its steps has run`
    ).toHaveText(["No step of task default has run yet.", "No step of task docs has run yet."]);
    await expect(planBody(page).locator("tbody tr"), `${seeded.unrun} draws a run`).toHaveCount(0);
    await expect(
      planBody(page).getByText("None", { exact: true }),
      `the steps of ${seeded.unrun}, whose plan holds two tasks, read None`
    ).toHaveCount(0);
  });
});

async function seedSavedLinks(): Promise<{ key: string; slug: string }> {
  await createProject({ key: "LEG", name: "Legion" });
  const issue = await createIssue({ project: "LEG", title: "Records its steps" });
  const { artifact } = await createIssueArtifact(issue.key, {
    content:
      ":::plan_task{#t1}\nRead the issue's open asks.\n:::\n\n" +
      `:::plan_task{#t2 needs="dispatch://${issue.key}/artifact/plan-md#b-t1"}\nSort the drawn asks by urgency.\n:::\n`,
    name: "plan.md",
  });
  await putPlan(
    issue.key,
    [
      { id: "t1", needs: [], steps: ["implementer"] },
      { id: "t2", needs: ["t1"], steps: ["implementer", "reviewer"] },
    ],
    artifact.id
  );
  const run = (task: string, step: number, role: string, from: string, to: string) =>
    putStep(issue.key, crypto.randomUUID(), {
      agent: `legion-leg-${issue.key.toLowerCase()}-${role}`,
      ended_at: stepAt(to),
      generation: 1,
      kind: "step",
      model: "anthropic/claude-opus-5",
      result: "passed",
      role,
      started_at: stepAt(from),
      step,
      task,
      type: role === "reviewer" ? "review" : "implementation",
    });
  await run("old-task", 1, "implementer", "07:00", "07:30");
  await run("t2", 1, "implementer", "09:00", "09:40");
  await run("t2", 2, "reviewer", "10:00", "10:30");
  return { key: issue.key, slug: (await getArtifact(artifact.id)).slug };
}

async function openedRuns(page: Page): Promise<string[]> {
  return stepsList(page)
    .locator(':scope > li:has(> [data-plan-runs] [aria-expanded="true"])')
    .evaluateAll((rows) =>
      rows.map(
        (row) => row.getAttribute("data-plan-task") ?? row.getAttribute("data-plan-run-task") ?? ""
      )
    );
}

// SLOW(>=2s): a plan, three runs and a later one written, and the Plan tab read at six addresses.
test("?task=, /steps and a saved Steps link open the addressed task's runs in its row of the steps @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedSavedLinks, async (page, seeded) => {
    await gotoIssue(page, planPath(seeded.key));
    await expect(
      planView(page, "chart"),
      "a bare /plan does not open on the chart"
    ).toHaveAttribute("aria-pressed", "true");
    await showSteps(page);
    expect(await openedRuns(page), "a bare /plan opens a task's runs").toEqual([]);
    await expect(
      taskRow(page, "t2").locator("[data-node-words]"),
      "t2's step is not a link to its block in the plan document"
    ).toHaveAttribute("href", `/issues/${seeded.key}/artifacts/${seeded.slug}#b-t2`);
    await expect(
      runTaskRow(page, "old-task"),
      "a task the plan does not hold has no row"
    ).toHaveCount(1);
    await expect
      .poll(() => stepIds(page), {
        message: "a task the plan does not hold does not come after the plan's tasks",
      })
      .toEqual(["t1", "t2", "run:old-task"]);

    await gotoIssue(page, planPath(seeded.key, "?task=t2"));
    await expect(planView(page, "steps"), "?task= does not open the steps").toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expect
      .poll(() => openedRuns(page), { message: "?task=t2 does not open t2's runs alone" })
      .toEqual(["t2"]);
    await expect(runsTable(page, "t2").locator("tbody tr")).toHaveCount(2);
    await expect(runsTable(page, "t2").getByRole("cell").first()).toBeInViewport();

    await gotoIssue(page, `/issues/${seeded.key}/steps`);
    await expect(planView(page, "steps"), "/steps does not open the steps").toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expect
      .poll(() => openedRuns(page), { message: "/steps does not open the newest run's task" })
      .toEqual(["t2"]);

    await gotoIssue(page, `/issues/${seeded.key}/steps?task=old-task`);
    await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/plan\\?task=old-task$`));
    await expect
      .poll(() => openedRuns(page), {
        message: "/steps?task=old-task does not open the runs of the task the plan does not hold",
      })
      .toEqual(["old-task"]);
    await expect(runsTable(page, "old-task").locator("tbody tr")).toHaveCount(1);
    await expect(runsTable(page, "old-task").getByRole("cell").first()).toBeInViewport();

    await putStep(seeded.key, crypto.randomUUID(), {
      agent: `legion-leg-${seeded.key.toLowerCase()}-implementer`,
      ended_at: stepAt("11:30"),
      generation: 1,
      kind: "step",
      model: "anthropic/claude-opus-5",
      result: "passed",
      role: "implementer",
      started_at: stepAt("11:00"),
      step: 1,
      task: "t1",
      type: "implementation",
    });
    await gotoIssue(page, `/issues/${seeded.key}/steps`);
    await expect
      .poll(() => openedRuns(page), { message: "/steps does not follow the newest run to t1" })
      .toEqual(["t1"]);

    await gotoIssue(page, planPath(seeded.key, "?task=t1"));
    await runsOf(taskRow(page, "t1")).click();
    await expect(
      runsOf(taskRow(page, "t1")),
      "a press does not close an addressed task's runs"
    ).toHaveAttribute("aria-expanded", "false");
    await openRuns(taskRow(page, "t2"), "the row of t2");
    await assertPageFits(page);
  });
});

async function seedChildren(): Promise<{ child: string; parent: string }> {
  await createProject({ key: "PORD", name: "Plan order" });
  const parent = (await createIssue({ project: "PORD", title: "Ship the ordered plan" })).key;
  const child = (await createIssue({ parent, project: "PORD", title: "Build the child's part" }))
    .key;
  const planText = (
    key: string,
    tasks: readonly (readonly [string, string, string[], number?])[]
  ) =>
    tasks
      .map(([id, label, needs, size]) => {
        const refs = needs.map((need) => `dispatch://${key}/artifact/plan-md#b-${need}`).join(" ");
        return `:::plan_task{#${id}${refs === "" ? "" : ` needs="${refs}"`}${size === undefined ? "" : ` size="${size}"`}}\n${label}\n:::\n`;
      })
      .join("\n");
  await createIssueArtifact(parent, {
    content: planText(parent, [
      ["t1", "Lay the base.", ["t6"], 30],
      ["t2", "Finish on the child's work.", [], 60],
      ["t3", "Agree the wording.", ["t4"], 15],
      ["t4", "Word the agreement.", ["t3"], 15],
      ["t5", "Write the notes.", []],
      ["t6", "Clear the ground.", [], 90],
    ]),
    name: "plan.md",
  });
  await createIssueArtifact(child, {
    content: planText(child, [
      ["c1", "Read the child's input.", [], 20],
      ["c2", "Check the child's output.", ["c1"], 40],
    ]),
    name: "plan.md",
  });
  await changeIssueStatus(
    child,
    { status: "in_progress" },
    { idempotencyKey: `pord-moves-${child}` }
  );
  return { child, parent };
}

// SLOW(>=2s): seeds a parent and a child with two plans, and reads the parent's Plan tab twice.
test("a parent's steps hold its children's tasks in the same order, each marked with its issue's key @phone", async ({
  browser,
}) => {
  await phase(browser, seedChildren, async (page, { child, parent }) => {
    await gotoIssue(page, planPath(parent));
    await showSteps(page);
    await expect
      .poll(() => stepIds(page))
      .toEqual(["t6", "t1", "t2", "t3", "t4", "t5", `${child}/c1`, `${child}/c2`]);
    for (const key of [`${child}/c1`, `${child}/c2`]) {
      const named = taskRow(page, key).getByTestId("plan-task-child");
      await expect(named, `${key} is not marked with its issue's key`).toHaveText(child);
      await expect(named).toHaveAttribute("href", `/issues/${child}/plan`);
      await expect(runsOf(taskRow(page, key)), `${key}, a child's task, holds runs`).toHaveCount(0);
    }
    await expect(stepsList(page).getByTestId("plan-task-child")).toHaveCount(2);
    await expect(
      taskRow(page, `${child}/c2`).locator("[data-plan-need]"),
      "the child's c2 does not name the child's task it needs"
    ).toHaveText("Read the child's input.");
    await expect(
      taskRow(page, `${child}/c1`).locator("[data-node-words]"),
      "the child's c1 is not a link to its block in the child's plan document"
    ).toHaveAttribute("href", new RegExp(`^/issues/${child}/artifacts/[^/#]+#b-c1$`));
    const cycle = planBody(page).locator("[data-plan-cycle]");
    await expect(cycle).toHaveCount(1);
    await expect(cycle.getByRole("link")).toHaveText(["Agree the wording.", "Word the agreement."]);
    await expect(taskRow(page, "t6").locator("[data-plan-facts]")).toContainText("1h30m");
    await expect(taskRow(page, "t5").locator("[data-plan-facts]")).toContainText(
      PLAN_WORDS.no_estimate
    );
    await assertPageFits(page);

    await gotoIssue(page, planPath(parent, "?q=CHILD"));
    await showSteps(page);
    await expect.poll(() => stepIds(page)).toEqual(["t2", `${child}/c1`, `${child}/c2`]);
  });
});
