/** @stack real the timeline reads the runs, plans, pull requests and documents the server stored,
 *  and hides from a reader the pull requests of issues that reader does not see */

import AxeBuilder from "@axe-core/playwright";
import type { PlanRecordInput } from "@legion/contracts";
import type { Browser, BrowserContext, Locator, Page } from "@playwright/test";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import type { IssueTimeline } from "../web/src/api/types";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  EMPTY_STATE_LINES,
  issueStatusWord,
  PLAN_WORDS,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { TIMELINE_WORDS } from "../web/src/features/issue-page/timeline/timeline-words";
import { pageGanttNow, pageTimelinePullOpen } from "../web/src/theme/classes";
import {
  baseUrl,
  changeIssueStatus,
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  e2eAgentToken,
  editArtifact,
  patchIssue,
  putStep,
} from "./api";
import { whileStagedElementsAreCreated } from "./block-schema";
import { expectRootFont, setDefaultFont } from "./default-font";
import { nextFrames, settledScrollTop } from "./frames";
import { gotoIssue, iconRail, marginShell, openDetails } from "./issue-page";
import { DESKTOP, focusThePage, PHONE } from "./issue-page-g";
import { onScreen } from "./issue-page-i";
import { planView } from "./issue-page-k";
import { composerField } from "./issue-page-l";
import {
  daemonOf,
  focusedNodeFacts,
  historyPanel,
  putPlan,
  showWholeHistory,
} from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { pressChord } from "./keyboard";
import { planFixture } from "./plan-fixture";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

const HOUR = 3_600_000;
const AXE_TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];
const TIMELINE_ROW = '[role="treeitem"]';

function spacedWords(words: string): RegExp {
  return new RegExp(
    words
      .trim()
      .split(/\s+/)
      .map((word) => word.replace(/[.*+?^${}()|[\]\\]/g, "\\$&"))
      .join("\\s*")
  );
}
const RUN_DAY = new Date(Date.now() + 86_400_000).toISOString().slice(0, 10);
const NOW = Date.parse(`${RUN_DAY}T12:00:00Z`);
const REPO = "acme/widgets";
const STEPS = ["planner", "implementer", "tester", "reviewer"] as const;
const ROLES = {
  implement: { role: "implementer", step: 2, type: "implementation" },
  plan: { role: "planner", step: 1, type: "planning" },
  review: { role: "reviewer", step: 4, type: "review" },
  test: { role: "tester", step: 3, type: "testing" },
} as const;
const DAY = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short", timeZone: "UTC" });
const CLOCK = new Intl.DateTimeFormat("en-GB", {
  hour: "2-digit",
  hourCycle: "h23",
  minute: "2-digit",
  timeZone: "UTC",
});

function at(hours: number): string {
  return new Date(NOW + hours * HOUR).toISOString();
}

function day(hours: number): string {
  return DAY.format(NOW + hours * HOUR);
}

function when(hours: number): string {
  return `${day(hours)} ${CLOCK.format(NOW + hours * HOUR)}`;
}

function ran(name: string, from: number, to: number, result = "passed"): string {
  return `${name}, started ${when(from)}, ended ${when(to)}, ${result}`;
}

async function seedPlan(key: string, corpus: string): Promise<{ id: string; slug: string }> {
  const { markdown: content, tasks } = planFixture(corpus, key);
  const { artifact } = await createIssueArtifact(key, { content, name: "plan.md" });
  await putPlan(
    key,
    tasks.map(({ id, needs }) => ({ id, needs: [...needs], steps: [...STEPS] })),
    artifact.id
  );
  return artifact;
}

async function putPlanAgain(
  key: string,
  tasks: readonly string[],
  artifactId: string
): Promise<void> {
  const response = await fetch(
    new URL(`/api/v1/issues/${key}/plans/${crypto.randomUUID()}`, baseUrl),
    {
      body: JSON.stringify({
        actor: daemonOf(key.split("-")[0] ?? key).actor,
        artifact_id: artifactId,
        generation: 2,
        source: "owner",
        tasks: tasks.map((id) => ({ id, needs: [], steps: [...STEPS] })),
        version: 2,
      } satisfies PlanRecordInput),
      headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
      method: "PUT",
    }
  );
  if (!response.ok) throw new Error(`the second plan of ${key}: ${await response.text()}`);
}

async function run(
  key: string,
  task: string,
  phase: keyof typeof ROLES,
  from: number,
  to: number | null,
  {
    pull,
    result = "passed",
    session,
  }: { pull?: number; result?: "failed" | "passed"; session: string }
): Promise<void> {
  const { role, step, type } = ROLES[phase];
  await putStep(key, crypto.randomUUID(), {
    agent: `legion-${role}`,
    generation: 1,
    kind: "step",
    role,
    session,
    started_at: at(from),
    step,
    task,
    type,
    ...(to === null ? {} : { ended_at: at(to), result }),
    ...(result === "failed" ? { returned_to: ROLES.implement.step } : {}),
    ...(pull === undefined ? {} : { pull_request: pull, repo: REPO }),
  });
}

async function merged(key: string, task: string, hours: number): Promise<void> {
  await putStep(key, crypto.randomUUID(), {
    ended_at: at(hours),
    generation: 1,
    kind: "merge",
    result: "passed",
    role: "merger",
    step: 0,
    task,
  });
}

async function pullRequest(row: {
  readonly issue: string;
  readonly merged?: number;
  readonly number: number;
  readonly opened: number;
  readonly reviewed?: number;
  readonly title: string;
}): Promise<void> {
  const sha = String(row.number).padStart(40, "0");
  const mergedAt = row.merged === undefined ? "NULL" : `'${at(row.merged)}'`;
  await sql(
    `INSERT INTO pull_request_heads (repo, number, head_sha, state, issue_key, attribution_source, title, url, opened_at, merged_at, event_at, checked_at)
     VALUES ('${REPO}', ${row.number}, '${sha}', '${row.merged === undefined ? "open" : "merged"}', ${sqlLiteral(row.issue)}, 'title_body', ${sqlLiteral(row.title)}, 'https://github.com/${REPO}/pull/${row.number}', '${at(row.opened)}', ${mergedAt}, now(), now())`
  );
  if (row.reviewed !== undefined) {
    await sql(
      `INSERT INTO pull_request_window_facts (repo, number, head_sha, first_review_at)
       VALUES ('${REPO}', ${row.number}, '${sha}', '${at(row.reviewed)}')`
    );
  }
}

async function documentAt(
  key: string,
  name: string,
  hours: number,
  session?: string
): Promise<void> {
  const { artifact } = await createIssueArtifact(key, {
    content: fixture("paragraphs").markdown,
    name,
  });
  const authors =
    session === undefined
      ? "authors"
      : `jsonb_build_array(jsonb_build_object('kind', 'session', 'id', ${sqlLiteral(session)}))`;
  await sql(
    `update artifact_versions set created_at = '${at(hours)}', authors = ${authors} where artifact_id = '${artifact.id}'`
  );
}

async function overtake(key: string, slug: string, task: string): Promise<void> {
  const node = encodeURIComponent(`dispatch://${key}/artifact/${slug}#b-${task}`);
  const response = await fetch(new URL(`/api/v2/issues/${key}/nodes/${node}/state`, baseUrl), {
    body: JSON.stringify({ actor: { id: "o-planner", kind: "session" }, state: "overtaken" }),
    headers: { Authorization: `Bearer ${e2eAgentToken}`, "Content-Type": "application/json" },
    method: "PUT",
  });
  if (!response.ok)
    throw new Error(`overtake ${task} of ${key}: ${response.status} ${await response.text()}`);
}

function isTimelineRead(url: URL, key?: string): boolean {
  const include = url.searchParams.getAll("include").flatMap((value) => value.split(","));
  const issue =
    key === undefined
      ? /^\/api\/v2\/issues\/[^/]+$/.test(url.pathname)
      : url.pathname === `/api/v2/issues/${key}`;
  return issue && include.includes("timeline");
}

async function readerOn(
  browser: Browser,
  login: string,
  size: { height: number; width: number } = DESKTOP,
  clock: "fixed" | "running" = "fixed",
  { locale = "en-GB", timezoneId = "UTC" }: { locale?: string; timezoneId?: string } = {}
): Promise<{ context: BrowserContext; page: Page }> {
  const context = await asUser(browser, login, { locale, timezoneId });
  await withIssuePage(context, login);
  await context.route(
    (url) => isTimelineRead(url),
    async (route) => {
      const response = await route.fetch();
      const read = (await response.json()) as { timeline: IssueTimeline };
      await route.fulfill({
        json: { ...read, timeline: { ...read.timeline, as_of: at(0) } },
        response,
      });
    }
  );
  const page = await context.newPage();
  if (clock === "fixed") await page.clock.setFixedTime(NOW);
  await page.setViewportSize(size);
  return { context, page };
}

async function openTimeline(page: Page, key: string, rest = ""): Promise<IssueTimeline> {
  const answer = page.waitForResponse((response) => isTimelineRead(new URL(response.url()), key));
  await gotoIssue(page, `${presetPath(key, "plan")}${rest}`);
  const { timeline: read } = (await (await answer).json()) as { timeline: IssueTimeline };
  await expect(timeline(page)).toBeVisible();
  return read;
}

function timeline(page: Page): Locator {
  return page.locator("section[data-timeline]");
}

function phoneDetails(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: "Details" });
}

function row(page: Page, key: string): Locator {
  return timeline(page).locator(`[data-timeline-task="${key}"]`);
}

function taskRows(page: Page): Locator {
  return timeline(page).locator("[data-timeline-task]:not([data-timeline-outputs])");
}

function expectedOf(page: Page, key: string): Locator {
  return row(page, key).locator("[data-timeline-track] > span.sr-only");
}

function headMark(page: Page, mark: "due" | "finish" | "now"): Locator {
  return timeline(page).locator(`[data-plan-head] span[data-plan-${mark}]`);
}

function lookOf(target: Locator): Promise<{ background: string; outline: string; shadow: string }> {
  return target.evaluate((element) => {
    const style = getComputedStyle(element);
    return {
      background: style.backgroundColor,
      outline: style.outlineStyle,
      shadow: style.boxShadow,
    };
  });
}

function stateOf(page: Page, key: string): Locator {
  return row(page, key).locator(
    ".sr-only[data-page-chrome]:not([data-timeline-detail]):not([data-timeline-track] > span)"
  );
}

function marks(page: Page, key: string): Promise<(string | null)[]> {
  return row(page, key)
    .locator("[data-timeline-track] [role=img]")
    .evaluateAll((all) => all.map((one) => one.getAttribute("aria-label")));
}

function facts(page: Page, key: string): Locator {
  return row(page, key).locator("[data-timeline-facts]");
}

function hours(page: Page, key: string): Locator {
  return row(page, key).locator("[data-timeline-hours]");
}

function links(locator: Locator): Promise<(string | null)[]> {
  return locator.locator("a[href]").evaluateAll((all) => all.map((one) => one.textContent));
}

function outputsOf(read: IssueTimeline, key: string): (number | string)[] {
  return (read.tasks.find((task) => task.key === key)?.outputs ?? []).map((output) =>
    output.kind === "pull_request" ? output.number : output.name
  );
}

test.use({ timezoneId: "UTC" });

// SLOW(>=2s): seeds four tasks, eleven runs, two pull requests and two documents; reads as two readers.
test("the timeline draws each task's runs, sent-back sign, done ring, pull requests and documents, and a second reader sees no hidden pull request", async ({
  browser,
}) => {
  await createProject({ key: "TLA", name: "Timeline" });
  await createProject({ key: "TLH", name: "Hidden work" });
  const hidden = await createIssue({ project: "TLH", title: "A change nobody else sees" });
  await sql("update projects set owner = 'alice', visibility = 'private' where key = 'TLH'");
  const { key } = await createIssue({ project: "TLA", title: "Ship the widget" });
  await seedPlan(key, "plan-tasks-a-sized-chain-of-three-then-one-unsized");
  await run(key, "t1", "implement", -30, -27, { session: "a-implementer" });
  await run(key, "t1", "test", -27, -26, { result: "failed", session: "a-tester" });
  await run(key, "t1", "implement", -26, -24, { session: "a-implementer" });
  await run(key, "t1", "test", -24, -23, { session: "a-tester" });
  await run(key, "t1", "review", -23, -22, { session: "a-reviewer" });
  await merged(key, "t1", -21);
  await run(key, "t2", "implement", -6, -4, { pull: 41, session: "b-implementer" });
  await run(key, "t2", "test", -5, -4, { session: "b-tester" });
  await run(key, "t2", "implement", -2, null, { pull: 42, session: "b-implementer" });
  await pullRequest({ issue: key, merged: -3, number: 41, opened: -5, title: "Parse the rows" });
  await pullRequest({ issue: hidden.key, number: 42, opened: -1, title: "Wire the hidden rows" });
  await documentAt(key, "parser-notes.md", -25, "a-implementer");
  await documentAt(key, "handbook.md", -8);

  const alice = await readerOn(browser, "alice");
  try {
    const { page } = alice;
    const read = await openTimeline(page, key);
    expect(outputsOf(read, "t2")).toEqual([41, 42]);
    expect(await marks(page, "t1")).toEqual([
      ran("Implement 3h", -30, -27),
      ran("Test 1h", -27, -26, "sent back"),
      ran("Implement 2h", -26, -24),
      ran("Test 1h", -24, -23),
      ran("Review 1h", -23, -22),
    ]);
    await expect(
      row(page, "t1").getByRole("img", { name: ran("Test 1h", -27, -26, "sent back") })
    ).toHaveClass(/border-page-failed/);
    await expect(stateOf(page, "t1")).toHaveText(`${TIMELINE_WORDS.states.done}: `);
    await expect(facts(page, "t1")).toHaveText(`${day(-21)} · took 8h, 8h expected`);
    await expect(hours(page, "t1")).toHaveText("took 8h, 8h expected");
    await expect(row(page, "t1").locator("[data-timeline-detail]")).toContainText(
      TIMELINE_WORDS.agent_count(3)
    );
    await expect(row(page, "t1").locator("[data-timeline-sign]")).toHaveText(
      TIMELINE_WORDS.sent_back(1)
    );
    expect(await links(row(page, "t1"))).toEqual([`Document parser-notes.md, ${day(-25)}`]);

    await expect(stateOf(page, "t2")).toHaveText(`${TIMELINE_WORDS.states.under_way}: `);
    expect((await marks(page, "t2")).slice(-1)).toEqual([
      `Implement 2h, started ${when(-2)}, still running`,
    ]);
    await expect(expectedOf(page, "t2")).toHaveText("Still expected, 2h");
    expect(await links(row(page, "t2"))).toEqual([
      `#41 Parse the rows, ${TIMELINE_WORDS.pull_request.merged(day(-3))}`,
      `#42 Wire the hidden rows, ${TIMELINE_WORDS.pull_request.open}`,
    ]);
    await expect(stateOf(page, "t4")).toHaveText(`${TIMELINE_WORDS.states.not_started}: `);
    expect(await marks(page, "t4")).toEqual([]);
    await expect(
      timeline(page).locator('svg [data-plan-link="t2 t3"]'),
      "no arrow joins t2 to t3, which waits for it"
    ).toHaveAttribute("d", /^M[\d.]+ [\d.]+H[\d.]+V[\d.]+/);
    await expect(timeline(page).locator("[data-timeline-agents]")).toContainText(
      TIMELINE_WORDS.agents_now(1, 2)
    );
    const outputs = timeline(page).locator("[data-timeline-outputs]");
    expect(await links(outputs)).toContain(`Document handbook.md, ${day(-8)}`);
    expect(await links(outputs)).not.toContain(`Document parser-notes.md, ${day(-25)}`);
  } finally {
    await alice.context.close();
  }

  const bob = await readerOn(browser, "bob");
  try {
    const { page } = bob;
    const answer = page.waitForResponse((response) => isTimelineRead(new URL(response.url()), key));
    await gotoIssue(page, presetPath(key, "plan"));
    const body = await (await answer).text();
    const { timeline: read } = JSON.parse(body) as { timeline: IssueTimeline };
    expect(outputsOf(read, "t2")).toEqual([41]);
    expect(body).not.toContain("Wire the hidden rows");
    expect(body).not.toContain("/pull/42");
    expect(body).not.toContain(hidden.key);
    await expect(timeline(page)).toBeVisible();
    expect(await links(row(page, "t2"))).toEqual([
      `#41 Parse the rows, ${TIMELINE_WORDS.pull_request.merged(day(-3))}`,
    ]);
  } finally {
    await bob.context.close();
  }
});

// SLOW(>=2s): seeds five tasks with five runs and a due date, and reads the timeline once.
test("the timeline reads hours against estimates, forecasts what is still expected, and flags the due day", async ({
  browser,
}) => {
  await createProject({ key: "TLB", name: "Timeline hours" });
  const { key } = await createIssue({ project: "TLB", title: "Plan the hours" });
  await seedPlan(key, "plan-tasks-a-sized-pair-a-lone-task-and-a-task-needing-an-unsized-one");
  await run(key, "t1", "plan", -8, -6, { session: "c-planner" });
  await run(key, "t1", "implement", -6, -3, { session: "c-implementer" });
  await run(key, "t1", "test", -5, -4, { session: "c-tester" });
  await run(key, "t3", "implement", -10, -5, { session: "c-tidier" });
  await patchIssue(key, { due_date: RUN_DAY });

  const { context, page } = await readerOn(browser, "alice");
  try {
    await openTimeline(page, key);
    await expect(hours(page, "t1")).toHaveText("3h of 8h expected");
    await expect(expectedOf(page, "t1")).toHaveText("Still expected, 5h");
    await expect(facts(page, "t1")).toHaveText(`${TIMELINE_WORDS.by(day(5))} · 3h of 8h expected`);
    await expect(row(page, "t1").locator("[data-timeline-detail]")).toContainText(
      TIMELINE_WORDS.agent_count(3)
    );
    await expect(hours(page, "t2")).toHaveText(TIMELINE_WORDS.expected("4h"));
    await expect(expectedOf(page, "t2")).toHaveText("Still expected, 4h");
    await expect(facts(page, "t2")).toHaveText(
      `${TIMELINE_WORDS.by(day(9))} · ${TIMELINE_WORDS.expected("4h")}`
    );
    await expect(row(page, "t2").locator("[data-timeline-waits]")).toHaveText(
      TIMELINE_WORDS.waits_for("Draw the chart", 0)
    );
    await expect(row(page, "t1").locator("[data-timeline-waits]")).toHaveCount(0);
    await expect(hours(page, "t3")).toHaveText("5h of 2h expected");
    await expect(hours(page, "t3").locator("b.text-page-failed")).toHaveText("5h");
    await expect(row(page, "t3").locator("[aria-hidden=true] .bg-page-failed")).toHaveCount(1);
    await expect(hours(page, "t4")).toHaveText(PLAN_WORDS.no_estimate);
    await expect(row(page, "t4")).not.toContainText("by ");
    await expect(row(page, "t5").locator("[data-timeline-undated]")).toHaveText(
      TIMELINE_WORDS.no_date_estimate("Write the notes")
    );
    await expect(expectedOf(page, "t5")).toHaveCount(0);
    await expect(headMark(page, "due")).toHaveText(TIMELINE_WORDS.due(day(11)));
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds two tasks, a run, a pull request and a missed due date; reads under forced colours.
test("under forced colours runs, the now line, arrows and the focused row's ring are in the system's text colour, the bars that make the issue late in its highlight, and a pull request in its link colour", async ({
  browser,
}) => {
  await createProject({ key: "TLK", name: "Timeline forced colours" });
  const { key } = await createIssue({ project: "TLK", title: "Draw in system colours" });
  await seedPlan(key, "plan-tasks-two-of-ten-hours-one-needing-the-other");
  await run(key, "t1", "implement", -2, null, { pull: 43, session: "g-implementer" });
  await pullRequest({ issue: key, number: 43, opened: -1, title: "Lay the rails" });
  await patchIssue(key, { due_date: RUN_DAY });

  const { context, page } = await readerOn(browser, "alice");
  try {
    await openTimeline(page, key);
    const late = TIMELINE_WORDS.makes_late("10h");
    await expect(expectedOf(page, "t2")).toHaveText(late);
    await page.emulateMedia({ forcedColors: "active" });
    const paint = await timeline(page).evaluate(
      (section, { now, pull }) => {
        const system = (colour: string) => {
          const probe = document.createElement("span");
          probe.style.color = colour;
          document.body.append(probe);
          const painted = getComputedStyle(probe).color;
          probe.remove();
          return painted;
        };
        const background = (selector: string) => {
          const shape = section.querySelector(selector);
          return shape === null ? null : getComputedStyle(shape).backgroundColor;
        };
        const arrow = section.querySelector("svg [data-plan-link]");
        return {
          arrow: arrow === null ? null : getComputedStyle(arrow).stroke,
          canvas: system("Canvas"),
          canvasText: system("CanvasText"),
          forced: matchMedia("(forced-colors: active)").matches,
          highlight: system("Highlight"),
          late: background('[data-timeline-task="t2"] [data-plan-bar][data-plan-late]'),
          linkText: system("LinkText"),
          now: background(`[data-timeline-task="t1"] [data-plan-track] i.${now}`),
          pull: background(`[data-timeline-task="t1"] i.${pull}`),
          run: background('[data-timeline-task="t1"] [data-timeline-run]'),
        };
      },
      {
        now: pageGanttNow.split(" ")[0] ?? "",
        pull: pageTimelinePullOpen.split(" ")[0] ?? "",
      }
    );
    expect(paint.forced, "the page does not read forced colours").toBe(true);
    expect(
      [paint.canvasText, paint.highlight, paint.linkText],
      "a system colour the timeline draws with is the colour of the page under it"
    ).not.toContain(paint.canvas);
    expect(
      {
        arrow: paint.arrow,
        late: paint.late,
        now: paint.now,
        pull: paint.pull,
        run: paint.run,
      },
      "under forced colours a run, the now line or an arrow is not in the system's text colour, the bar that makes the issue late is not in its highlight, or a pull request is not in its link colour"
    ).toEqual({
      arrow: paint.canvasText,
      late: paint.highlight,
      now: paint.canvasText,
      pull: paint.linkText,
      run: paint.canvasText,
    });
    await row(page, "t1").focus();
    const rings = await timeline(page).evaluate((section) =>
      ["t1", "t2"].map((key) => {
        const shape = section.querySelector(`[data-timeline-task="${key}"]`);
        if (shape === null) return null;
        const { outlineColor, outlineStyle } = getComputedStyle(shape);
        return { outlineColor, outlineStyle };
      })
    );
    expect(
      rings,
      "under forced colours the focused row draws no ring in the system's text colour, or a row without the focus draws one"
    ).toEqual([
      { outlineColor: paint.canvasText, outlineStyle: "solid" },
      { outlineColor: expect.any(String), outlineStyle: "none" },
    ]);
    await page.emulateMedia({ forcedColors: "none" });
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds two tasks with two runs, closes the issue, and reads the timeline once.
test("a closed issue's timeline ends at its close and forecasts nothing", async ({ browser }) => {
  await createProject({ key: "TLC", name: "Timeline closed" });
  const { key } = await createIssue({ project: "TLC", title: "Finish the widget" });
  await seedPlan(key, "plan-tasks-two-sized-one-needing-the-other");
  await run(key, "t1", "implement", -5, -4, { session: "d-implementer" });
  await run(key, "t1", "test", -3, null, { session: "d-tester" });
  await patchIssue(key, { status: "done" });
  await sql(`update issues set closed_at = '${at(-1)}' where key = ${sqlLiteral(key)}`);

  const { context, page } = await readerOn(browser, "alice");
  try {
    const read = await openTimeline(page, key);
    expect(read.closed_at === null ? null : Date.parse(read.closed_at)).toBe(NOW - HOUR);
    await expect(headMark(page, "now")).toHaveText(TIMELINE_WORDS.closed);
    expect(await marks(page, "t1")).toEqual([
      TIMELINE_WORDS.no_step,
      ran("Implement 1h", -5, -4),
      `Test 2h, started ${when(-3)}`,
    ]);
    await expect(timeline(page).locator("[data-timeline-track] > span.sr-only")).toHaveCount(0);
    await expect(timeline(page).locator("[role=tree]")).not.toContainText("by ");
    await expect(timeline(page)).not.toContainText("no date");
    await expect(timeline(page).locator("[data-timeline-agents]")).toContainText(
      TIMELINE_WORDS.agents_most(1)
    );
    await expect(timeline(page).locator("[data-timeline-agents]")).not.toContainText(" now,");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds two tasks with two runs, closes the issue, opens it again, and reads once.
test("a reopened issue's timeline runs on to now, forecasts its open tasks again and keeps the runs before the close", async ({
  browser,
}) => {
  await createProject({ key: "TLR", name: "Timeline reopened" });
  const { key } = await createIssue({ project: "TLR", title: "Finish the widget again" });
  await seedPlan(key, "plan-tasks-two-sized-one-needing-the-other");
  await run(key, "t1", "implement", -5, -4, { session: "r-implementer" });
  await run(key, "t1", "test", -3, null, { session: "r-tester" });
  await patchIssue(key, { status: "done" });
  await sql(`update issues set closed_at = '${at(-1)}' where key = ${sqlLiteral(key)}`);
  await patchIssue(key, { status: "in_progress" });

  const { context, page } = await readerOn(browser, "alice");
  try {
    const read = await openTimeline(page, key);
    expect(read.closed_at, "the reopened issue's timeline still ends at its close").toBeNull();
    await expect(headMark(page, "now")).toHaveText(TIMELINE_WORDS.now);
    await expect
      .poll(() => marks(page, "t1"), { message: "the runs before the close do not show" })
      .toEqual([
        TIMELINE_WORDS.no_step,
        ran("Implement 1h", -5, -4),
        `Test 3h, started ${when(-3)}, still running`,
      ]);
    await expect(expectedOf(page, "t2"), "t2 is not forecast again from now").toHaveText(
      /^Still expected, 1h\b/
    );
    await expect(facts(page, "t2")).toContainText(TIMELINE_WORDS.by(day(1)));
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds three tasks and a run, marks two of the plan's tasks overtaken, and reads once.
test("a task of the plan marked overtaken keeps a row out of the plan when it ran, and has none when it did not", async ({
  browser,
}) => {
  await createProject({ key: "TLO", name: "Timeline overtaken" });
  const { key } = await createIssue({ project: "TLO", title: "Walk past the old plan" });
  const { slug } = await seedPlan(key, "plan-tasks-a-sized-chain-of-three");
  await run(key, "t1", "implement", -3, -2, { session: "o-harness" });
  for (const task of ["t1", "t3"]) await overtake(key, slug, task);

  const { context, page } = await readerOn(browser, "alice");
  try {
    const read = await openTimeline(page, key);
    expect(read.tasks.map(({ in_plan, key: id, label }) => [id, label, in_plan])).toEqual([
      ["t2", "Read the rows back", true],
      ["t1", "Stand the harness up", false],
    ]);
    const rows = taskRows(page);
    await expect(rows, "the timeline does not draw the two tasks left").toHaveCount(2);
    expect(
      await rows.evaluateAll((all) => all.map((one) => one.getAttribute("data-timeline-task"))),
      "a task no longer in the plan does not stand after the plan's tasks"
    ).toEqual(["t2", "t1"]);
    await expect(row(page, "t1").locator("[data-author-text]")).toHaveText("Stand the harness up");
    await expect(hours(page, "t1")).toHaveText(`1h · ${TIMELINE_WORDS.not_in_plan}`);
    await expect(
      row(page, "t1").getByRole("img", { name: ran("Implement 1h", -3, -2) }),
      "the overtaken task's run does not show"
    ).toHaveCount(1);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds two tasks, two pull requests and a merge, writes a second plan, reads once.
test("a pull request with no known review is open, one with a review is reviewed, and a pass before a new plan keeps its task done", async ({
  browser,
}) => {
  await createProject({ key: "TLD", name: "Timeline reviews" });
  const { key } = await createIssue({ project: "TLD", title: "Review the widget" });
  const plan = await seedPlan(key, "plan-tasks-two-sized-apart");
  await run(key, "t1", "implement", -6, -5, { pull: 71, session: "e-parser" });
  await merged(key, "t1", -4);
  await run(key, "t2", "implement", -3, -2, { pull: 72, session: "e-reader" });
  await pullRequest({ issue: key, number: 71, opened: -5.5, title: "Parse the input" });
  await pullRequest({
    issue: key,
    number: 72,
    opened: -2.5,
    reviewed: -1.5,
    title: "Read the output",
  });
  await editArtifact(
    plan.id,
    {
      ops: [
        {
          after: "end",
          markdown: fixture("plan-task-sized-alone").markdown,
          op: "insert",
        },
      ],
    },
    { as: "agent" }
  );
  await putPlanAgain(key, ["t1", "t2", "t3"], plan.id);

  const { context, page } = await readerOn(browser, "alice");
  try {
    const read = await openTimeline(page, key);
    expect(read.tasks.map((task) => task.key)).toEqual(["t1", "t2", "t3"]);
    expect(await links(row(page, "t1"))).toEqual([
      `#71 Parse the input, ${TIMELINE_WORDS.pull_request.open}`,
    ]);
    expect(await links(row(page, "t2"))).toEqual([
      `#72 Read the output, ${TIMELINE_WORDS.pull_request.reviewed}`,
    ]);
    const waits = (task: string) => row(page, task).locator("i.border-page-decision");
    const open = (task: string) => row(page, task).locator("i.bg-page-decision");
    await expect(waits("t1"), "t1's pull request waits for a review of no known time").toHaveCount(
      0
    );
    await expect(open("t1"), "t1's pull request is not open").toHaveCount(1);
    await expect(waits("t2"), "t2's pull request does not wait up to its first review").toHaveCount(
      1
    );
    await expect(open("t2"), "t2's pull request is not open after its first review").toHaveCount(1);
    await expect(stateOf(page, "t1")).toHaveText(`${TIMELINE_WORDS.states.done}: `);
    await expect(facts(page, "t1")).toHaveText(
      `${day(-4)} · ${await hours(page, "t1").innerText()}`
    );
    await expect(row(page, "t1").locator("[data-timeline-detail]")).toContainText(
      TIMELINE_WORDS.agent_count(1)
    );
    await expect(stateOf(page, "t3")).toHaveText(`${TIMELINE_WORDS.states.not_started}: `);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds one task that Legion made with one run, and reads the timeline once.
test("a single task Legion made is in the plan, named by the issue's title", async ({
  browser,
}) => {
  await createProject({ key: "TLE", name: "Timeline single task" });
  const title = "Tidy the release notes";
  const { key } = await createIssue({ project: "TLE", title });
  await putPlan(key, [{ id: "tidy", needs: [], steps: [...STEPS] }]);
  await run(key, "tidy", "implement", -2, -1, { session: "f-tidier" });

  const { context, page } = await readerOn(browser, "alice");
  try {
    const read = await openTimeline(page, key);
    expect(read.tasks.map(({ in_plan, key: id, label }) => [id, label, in_plan])).toEqual([
      ["tidy", title, true],
    ]);
    await expect(row(page, "tidy").locator("[data-author-text]")).toHaveText(title);
    await expect(hours(page, "tidy")).toHaveText(`1h · ${PLAN_WORDS.no_estimate}`);
    await expect(
      page.locator("[data-plan-body]").getByText(EMPTY_STATE_LINES.plan),
      "the Plan view says the issue has no plan tasks over the task Legion made"
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

async function seedWalk(): Promise<{ key: string; slug: string }> {
  await createProject({ key: "TLF", name: "Timeline keys" });
  const { key } = await createIssue({ project: "TLF", title: "Walk the timeline" });
  const { slug } = await seedPlan(key, "plan-tasks-a-sized-chain-of-three");
  await run(key, "t1", "implement", -3, -2, { pull: 61, session: "g-harness" });
  await pullRequest({ issue: key, number: 61, opened: -2.5, title: "Stand the harness up" });
  await documentAt(key, "handbook.md", -5);
  return { key, slug };
}

// SLOW(>=2s): seeds three tasks, lands on one, and walks the rows and links by the keyboard.
test("an addressed task is landed, the keys move through the rows and the links of work not tied to a task, focus fills Details, a key move opens a row's details and Enter shuts and opens them, and their link opens the task @phone", async ({
  browser,
}, testInfo) => {
  const phone = testInfo.project.name === "iphone";
  const { key, slug } = await seedWalk();
  const { context, page } = await readerOn(browser, "alice", phone ? PHONE : DESKTOP);
  try {
    await openTimeline(page, key, "#b-t2");
    await expect(row(page, "t2"), "#b-t2 does not land on its row").toBeFocused();
    await expect.poll(() => onScreen(row(page, "t2")), "#b-t2 lands off screen").toBe(true);
    const fills = async (task: string) => {
      if (phone) {
        await page.evaluate(() => {
          const w = window as unknown as { __on?: true; __probe: string[]; __tl: Element | null };
          w.__probe = [];
          w.__tl = document.querySelector("section[data-timeline]");
          if (w.__on) return;
          w.__on = true;
          const name = (n: EventTarget | null) =>
            n instanceof Element
              ? `${n.tagName}[${n.getAttribute("data-timeline-task") ?? n.getAttribute("aria-label") ?? ""}]`
              : String(n);
          for (const type of ["focusin", "focusout", "keydown"]) {
            document.addEventListener(
              type,
              (e) => {
                const k = e instanceof KeyboardEvent ? e.key : "";
                const r = e instanceof FocusEvent ? name(e.relatedTarget) : "";
                w.__probe.push(
                  `${Math.round(performance.now())} ${type} ${k} ${name(e.target)} rel=${r} tlSame=${document.querySelector("section[data-timeline]") === w.__tl} open=${[...document.querySelectorAll("[data-timeline-open]")].map((d) => d.closest("[data-timeline-task]")?.getAttribute("data-timeline-task")).join(",")}`
                );
              },
              true
            );
          }
        });
        await page.keyboard.press("Shift+M");
        await expect(phoneDetails(page), "Shift+M does not open the phone's Details").toBeVisible();
        console.log(
          "PROBE-OPEN",
          task,
          await page.evaluate(() => {
            const a = document.activeElement;
            return `${a?.tagName} ${a?.getAttribute("aria-label") ?? ""} ${a?.textContent?.slice(0, 30) ?? ""} dialog=${a?.closest('[role="dialog"]') !== null} open=${[...document.querySelectorAll("[data-timeline-open]")].map((d) => d.closest("[data-timeline-task]")?.getAttribute("data-timeline-task")).join(",")}`;
          })
        );
      }
      await expect(focusedNodeFacts(page)).toHaveAttribute(
        "data-focused-node",
        blockNodeId(slug, task)
      );
      if (phone) {
        await page.keyboard.press("Shift+M");
        await expect(phoneDetails(page), "Shift+M does not close the phone's Details").toBeHidden();
        await expect(row(page, task), `closing Details leaves ${task}`).toBeFocused();
        console.log(
          "PROBE-CLOSED",
          task,
          await page.evaluate(() =>
            [...document.querySelectorAll("[data-timeline-open]")]
              .map((d) => d.closest("[data-timeline-task]")?.getAttribute("data-timeline-task"))
              .join(",")
          )
        );
        console.log(
          "PROBE-EVENTS",
          task,
          await page.evaluate(() => {
            const w = window as unknown as { __probe: string[]; __tl: Element | null };
            return `tlSame=${document.querySelector("section[data-timeline]") === w.__tl}\n${w.__probe.join("\n")}`;
          })
        );
      }
    };
    if (!phone) await openDetails(page);
    await row(page, "t2").click({ position: { x: 40, y: 10 } });
    await expect(row(page, "t2")).toBeFocused();
    await fills("t2");
    const reach = async (press: string, task: string) => {
      await page.keyboard.press(press);
      await expect(row(page, task), `${press} does not reach ${task}`).toBeFocused();
      await expect
        .poll(() => onScreen(row(page, task)), `${press} leaves ${task} off screen`)
        .toBe(true);
      if (!phone) await fills(task);
    };
    await reach("j", "t3");
    await reach("k", "t2");
    await reach("Home", "t1");
    const outputsRow = timeline(page).locator("[data-timeline-task][data-timeline-outputs]");
    await page.keyboard.press("End");
    await expect(outputsRow, "End does not reach the row of work not tied to a task").toBeFocused();
    await reach("k", "t3");
    await reach("Home", "t1");
    const firstDetails = row(page, "t1").locator("[data-timeline-detail]");
    if (phone) {
      await fills("t1");
      await expect(
        firstDetails,
        "t1's details stay open after the focus went to the phone's Details"
      ).toHaveClass(/\bsr-only\b/);
    } else {
      await expect(firstDetails, "Home does not open t1's details").not.toHaveClass(/\bsr-only\b/);
      await page.keyboard.press("f");
      await expect(
        firstDetails.getByRole("link", { name: TIMELINE_WORDS.open_in_plan }),
        "f does not reach the link in t1's open details first"
      ).toBeFocused();
    }
    await page.keyboard.press("f");
    await expect(
      row(page, "t1").getByRole("img", { name: ran("Implement 1h", -3, -2) }),
      "f does not reach t1's run"
    ).toBeFocused();
    await page.keyboard.press("f");
    const pullLink = row(page, "t1").getByRole("link", {
      name: `#61 Stand the harness up, ${TIMELINE_WORDS.pull_request.open}`,
    });
    await expect(pullLink).toBeFocused();
    if (!phone) {
      await page.setViewportSize({ height: DESKTOP.height, width: 1024 });
      await expect(
        marginShell(page),
        "Details that opened on arrival stayed open at 1024 px"
      ).toBeHidden();
      await openDetails(page);
      await expect(
        marginShell(page),
        "Details still docks beside the body at 1024 px"
      ).not.toHaveAttribute("data-docked");
      await pullLink.focus();
      await expect(pullLink).toBeFocused();
      await page.keyboard.press("Escape");
      await expect(marginShell(page), "Details is not drawn once").toHaveCount(1);
      await expect(marginShell(page), "Escape does not close Details first").toBeHidden();
      await expect(pullLink).toBeFocused();
      await page.setViewportSize(DESKTOP);
    }
    await page.keyboard.press("Escape");
    await expect(row(page, "t1")).toBeFocused();
    const outputs = outputsRow.locator("a[href]");
    await expect(
      outputs,
      "the work not tied to a task is not the issue's three documents"
    ).toHaveText([
      /^Document spec\.md, /,
      /^Document plan\.md, /,
      `Document handbook.md, ${day(-5)}`,
    ]);
    await page.keyboard.press("End");
    await expect(outputsRow).toBeFocused();
    for (const index of [0, 1, 2]) {
      await page.keyboard.press("f");
      await expect(
        outputs.nth(index),
        `f ${index + 1} on the row of work not tied to a task does not reach its document`
      ).toBeFocused();
    }
    await page.keyboard.press("Escape");
    await expect(outputsRow).toBeFocused();
    await page.keyboard.press("k");
    await expect(row(page, "t3")).toBeFocused();
    const details = row(page, "t3").locator("[data-timeline-detail]");
    await expect(details, "k does not open t3's details").not.toHaveClass(/\bsr-only\b/);
    await page.keyboard.press("Enter");
    await expect(details, "Enter on t3 does not shut its details").toHaveClass(/\bsr-only\b/);
    await page.keyboard.press("Enter");
    await expect(details, "Enter on t3 does not open its details again").not.toHaveClass(
      /\bsr-only\b/
    );
    await details.getByRole("link", { name: TIMELINE_WORDS.open_in_plan }).click();
    await expect(page, "the link in t3's details does not open it in the plan document").toHaveURL(
      new RegExp(`^[^#]*/issues/${key}/[^#]*${slug}#b-t3$`)
    );
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds three tasks, lands on one, and makes one trip away and back.
test("the timeline drawn again after the shell's fallback lands the address's task again", async ({
  browser,
}) => {
  const { key } = await seedWalk();
  const { context, page } = await readerOn(browser, "alice");
  const inboxCode = Promise.withResolvers<void>();
  try {
    let asked = 0;
    await page.route(
      (url) => /\/assets\/inbox-surface-[^/]*\.js$/.test(url.pathname),
      async (route) => {
        asked += 1;
        await inboxCode.promise;
        await route.continue();
      }
    );
    await openTimeline(page, key, "#b-t2");
    await expect(row(page, "t2")).toBeFocused();
    await iconRail(page).getByRole("link", { exact: true, name: "Dispatch" }).click();
    await expect
      .poll(() => asked, { message: "the press on Dispatch asked for no Inbox code" })
      .toBeGreaterThan(0);
    await page.goBack();
    await expect(page).toHaveURL(new RegExp(`${presetPath(key, "plan")}#b-t2$`));
    await expect(row(page, "t2"), "the timeline drawn again lands on no row").toBeFocused();
  } finally {
    inboxCode.resolve();
    await context.close();
  }
});

// SLOW(>=2s): seeds three tasks and a comment, lands on two, writes a draft and goes Back twice.
test("Back from the Inbox keeps the second address's two-line reply draft with the focus in it, and Back again lands the first address's task @phone", async ({
  browser,
}, testInfo) => {
  const phone = testInfo.project.name === "iphone";
  const { key } = await seedWalk();
  const comment = await createComment(
    key,
    { body: "The rows read back in order." },
    { actor: { id: "g-reader", kind: "session" }, as: "agent" }
  );
  const draft = "Unsent reply.\nKeep this second line through Back.";
  const { context, page } = await readerOn(browser, "alice", phone ? PHONE : DESKTOP);
  const inboxCode = Promise.withResolvers<void>();
  try {
    let asked = 0;
    await page.route(
      (url) => /\/assets\/inbox-surface-[^/]*\.js$/.test(url.pathname),
      async (route) => {
        asked += 1;
        await inboxCode.promise;
        await route.continue();
      }
    );
    const lands = async (task: string, how: string) => {
      await expect(page).toHaveURL(new RegExp(`${presetPath(key, "plan")}#b-${task}$`));
      await expect
        .poll(() => onScreen(row(page, task)), `${how} leaves ${task} off screen`)
        .toBe(true);
      await expect(row(page, task), `${how} does not land on ${task}`).toBeFocused();
    };
    await openTimeline(page, key, "#b-t1");
    await lands("t1", "#b-t1");
    await page.goto(`${presetPath(key, "plan")}#b-t3`);
    await lands("t3", "#b-t3");
    if (!phone) {
      await expect(marginShell(page), "Details is not open on arrival at 1440 px").toBeVisible();
      await page.keyboard.press("Shift+M");
      await expect(marginShell(page), "Shift+M does not close Details").toBeHidden();
    }
    await page.keyboard.press("Shift+M");
    await expect(
      phone ? phoneDetails(page) : marginShell(page),
      "Shift+M does not open Details"
    ).toBeVisible();
    await showWholeHistory(page);
    await historyPanel(page).locator(`[data-history-reply="${comment.id}"]`).click();
    await composerField(page).fill(draft);
    const inboxLoaded = page.waitForResponse((response) =>
      /\/assets\/inbox-surface-[^/]*\.js$/.test(new URL(response.url()).pathname)
    );
    if (phone) {
      await page.getByRole("button", { exact: true, name: "Open navigation" }).click();
      await page
        .getByRole("navigation", { name: "Navigation" })
        .getByRole("link", { name: /^Inbox/ })
        .click();
    } else {
      await iconRail(page)
        .getByRole("link", { name: /^Inbox/ })
        .click();
    }
    await expect
      .poll(() => asked, { message: "the press on Inbox asked for no Inbox code" })
      .toBeGreaterThan(0);
    await page.goBack();
    await expect(page).toHaveURL(new RegExp(`${presetPath(key, "plan")}#b-t3$`));
    await expect(composerField(page), "the first Back drops the draft's lines").toHaveValue(draft);
    await expect(composerField(page), "the first Back takes the focus off the draft").toBeFocused();
    inboxCode.resolve();
    await inboxLoaded;
    await expect(
      composerField(page),
      "the Inbox's code takes the focus off the draft"
    ).toBeFocused();
    await page.goBack();
    await lands("t1", "the second Back");
  } finally {
    inboxCode.resolve();
    await context.close();
  }
});

// SLOW(>=2s): seeds three tasks and reads the timeline at 390 px.
test("on a phone each name stands above its bar and the page does not scroll sideways @phone", async ({
  browser,
}) => {
  const { key } = await seedWalk();
  const { context, page } = await readerOn(browser, "alice", PHONE);
  try {
    await openTimeline(page, key);
    const parts = timeline(page).locator("[data-timeline-task], [data-plan-strip]");
    await expect(
      parts,
      "the timeline does not draw three rows, its agents and its outputs"
    ).toHaveCount(5);
    const places = await parts.evaluateAll((all) =>
      all.map((one) => {
        const [name, track] = one.hasAttribute("data-plan-strip")
          ? [...one.children].map((part) => part.getBoundingClientRect())
          : ["[data-node-words]", "[data-plan-track]"].map((part) =>
              one.querySelector(part)?.getBoundingClientRect()
            );
        return {
          name: (name?.height ?? 0) > 0 && (name?.bottom ?? 0) <= (track?.top ?? 0) + 1,
          width: track?.width,
        };
      })
    );
    for (const place of places) expect(place).toEqual({ name: true, width: expect.any(Number) });
    const arrows = timeline(page).locator("[data-plan-links]");
    await expect(arrows, "the timeline draws no layer of arrows").toHaveCount(1);
    await expect(arrows).toBeHidden();
    await assertPageFits(page);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds three tasks and a run near now, and focuses each run at 390 and 320 px.
test("on a phone at 390 and 320 px a run's name on focus stays whole inside its track @phone", async ({
  browser,
}) => {
  const { key } = await seedWalk();
  await run(key, "t2", "implement", -0.5, null, { session: "g-phone" });
  const { context, page } = await readerOn(browser, "alice", PHONE);
  try {
    await openTimeline(page, key);
    for (const width of [390, 320]) {
      await page.setViewportSize({ height: PHONE.height, width });
      const runs = timeline(page).locator("[data-timeline-run]");
      await expect(runs, "the timeline does not draw the two runs").toHaveCount(2);
      for (let index = 0; index < 2; index += 1) {
        await runs.nth(index).focus();
        const place = await runs.nth(index).evaluate((mark) => {
          const name = mark.parentElement?.querySelector<HTMLElement>("[data-timeline-run-name]");
          const track = mark.closest("[data-timeline-track]");
          if (name === null || name === undefined || track === null) return null;
          mark.scrollIntoView({ block: "center" });
          const [own, box] = [name.getBoundingClientRect(), track.getBoundingClientRect()];
          name.style.pointerEvents = "auto";
          const corners = [
            [own.left + 1, own.top + 1],
            [own.right - 1, own.top + 1],
            [own.left + 1, own.bottom - 1],
            [own.right - 1, own.bottom - 1],
          ].filter(([x, y]) => name.contains(document.elementFromPoint(x ?? 0, y ?? 0))).length;
          name.style.pointerEvents = "";
          return {
            corners,
            inside: own.width > 0 && own.left >= box.left - 0.5 && own.right <= box.right + 0.5,
            said: name.textContent === mark.getAttribute("aria-label"),
          };
        });
        expect(place, `run ${index + 1} at ${width} px`).toEqual({
          corners: 4,
          inside: true,
          said: true,
        });
      }
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds six unsized tasks with runs weeks apart and a due date, and reads the rows at many phone widths.
test("on a phone each row of time choices stands on one line after its label, no head of dates is drawn, and the issue's due date stands once, whole inside the track at the top @phone", async ({
  browser,
}) => {
  await createProject({ key: "TLA", name: "Timeline axis" });
  const { key } = await createIssue({ project: "TLA", title: "Read the axis" });
  await seedPlan(key, "plan-tasks-six-unsized");
  await run(key, "t1", "implement", -1200, -1190, { session: "a-first" });
  await run(key, "t2", "implement", -400, -390, { session: "a-second" });
  await patchIssue(key, { due_date: RUN_DAY });
  const { context, page } = await readerOn(browser, "alice", PHONE);
  try {
    await openTimeline(page, key);
    const choices = timeline(page).locator("fieldset");
    await expect(choices).toHaveCount(2);
    const choiceRows = () =>
      choices.evaluateAll((all) =>
        all.map((set) => {
          const label = set.parentElement;
          const words = label?.firstChild;
          const range = document.createRange();
          if (words !== null && words !== undefined) range.selectNodeContents(words);
          const [text, box] = [range.getBoundingClientRect(), set.getBoundingClientRect()];
          return {
            label: words?.textContent ?? null,
            oneLine: text.right <= box.left && text.top >= box.top && text.bottom <= box.bottom,
            parts: [...set.querySelectorAll("button")].map((part) => part.textContent),
          };
        })
      );
    expect(await choiceRows(), "the time choices at 390 px").toEqual([
      { label: "Time shown", oneLine: true, parts: ["All", "2 weeks", "4 days"] },
      { label: "Changed in the last", oneLine: true, parts: ["All", "day", "3 days", "week"] },
    ]);
    await page.setViewportSize({ height: PHONE.height, width: 320 });
    await expect
      .poll(async () => (await choiceRows()).map((row) => row.label), { message: "at 320 px" })
      .toEqual(["Time shown", "Changed"]);
    const rowKeys = () =>
      taskRows(page).evaluateAll((all) => all.map((one) => one.getAttribute("data-timeline-task")));
    const dueLabels = () =>
      timeline(page)
        .locator("[data-plan-strip], [data-timeline-task]")
        .evaluateAll((all) =>
          all.flatMap((one, index) => {
            const label = one.querySelector("[data-plan-due-label]");
            if (label === null) return [];
            const track = (
              one.hasAttribute("data-plan-strip")
                ? one.children[1]
                : one.querySelector("[data-plan-track]")
            )?.getBoundingClientRect();
            const words = label.getBoundingClientRect();
            return [
              {
                index,
                whole:
                  track !== undefined &&
                  words.width > 0 &&
                  words.height > 0 &&
                  words.left >= track.left &&
                  words.right <= track.right &&
                  words.top >= track.top &&
                  words.bottom <= track.bottom,
                words: label.textContent,
              },
            ];
          })
        );
    const broken: { label: string | null; width: number }[] = [];
    const outside: {
      labels: { index: number; whole: boolean; words: string | null }[];
      width: number;
    }[] = [];
    const counted = new Set<string>();
    for (let width = 320; width <= 430; width += 2) {
      await page.setViewportSize({ height: PHONE.height, width });
      await expect.poll(() => page.evaluate(() => window.innerWidth)).toBe(width);
      await nextFrames(page);
      await expect(timeline(page).locator("[data-plan-head]")).toBeHidden();
      for (const row of await choiceRows()) {
        if (!row.oneLine) broken.push({ label: row.label, width });
      }
      counted.add((await rowKeys()).join(" "));
      const labels = await dueLabels();
      const [only] = labels;
      if (
        labels.length !== 1 ||
        only?.index !== 0 ||
        !only.whole ||
        only.words !== TIMELINE_WORDS.due(day(11))
      ) {
        outside.push({ labels, width });
      }
    }
    expect([...counted], "the rows read at each width").toEqual(["t1 t2 t3 t4 t5 t6"]);
    expect(broken, "a row of time choices leaves its label's line").toEqual([]);
    expect(outside, "the issue's due date is not drawn once, whole, at the top").toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds three tasks and a bare issue, and presses t p on each from its conversation.
test("t p lands on the first task row, and on an issue with no plan keeps the focus in the page and says it has no plan tasks", async ({
  browser,
}) => {
  const { key } = await seedWalk();
  await createProject({ key: "TLG", name: "Timeline bare" });
  const bare = await createIssue({ project: "TLG", title: "Nothing planned" });
  const { context, page } = await readerOn(browser, "alice");
  try {
    await gotoIssue(page, presetPath(key, "conversation"));
    await expect(page.locator("#issue-conversation-panel")).toBeVisible();
    await focusThePage(page);
    await pressChord(page, "t", "p");
    await expect(page).toHaveURL(new RegExp(`${presetPath(key, "plan")}$`));
    await expect(row(page, "t1"), "t p lands on no task row").toBeFocused();
    await expect(page.locator("[data-plan-body]").getByText(EMPTY_STATE_LINES.plan)).toHaveCount(0);

    await gotoIssue(page, presetPath(bare.key, "conversation"));
    await focusThePage(page);
    await pressChord(page, "t", "p");
    await expect(page).toHaveURL(new RegExp(`${presetPath(bare.key, "plan")}$`));
    const body = page.locator("[data-plan-body]");
    await expect(body.getByText(EMPTY_STATE_LINES.plan)).toBeVisible();
    const line = body.getByText(EMPTY_STATE_LINES.plan);
    await expect(
      line,
      "t p on an issue with no plan leaves the focus off its empty line"
    ).toBeFocused();
    await page.keyboard.press("Tab");
    await expect(line, "Tab does not leave the empty line").not.toBeFocused();
    expect(
      await page.evaluate(() => document.activeElement?.tagName),
      "Tab from the empty tree drops the focus"
    ).not.toBe("BODY");
    await pressChord(page, "t", "s");
    await expect(page).toHaveURL(new RegExp(`${presetPath(bare.key, "spec")}$`));
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds three tasks, opens the timeline, and starts a run while it is open.
test("a run that starts while the timeline is open shows on its row without a reload", async ({
  browser,
}) => {
  const { key } = await seedWalk();
  const { context, page } = await readerOn(browser, "alice", DESKTOP, "running");
  try {
    await openTimeline(page, key);
    await expect(row(page, "t2").locator("[data-timeline-run]")).toHaveCount(0);
    await page.evaluate(() => {
      (window as unknown as { stayed?: boolean }).stayed = true;
    });
    await run(key, "t2", "implement", -1, null, { session: "g-reader" });
    await expect(
      row(page, "t2").getByRole("img", {
        name: `Implement 1h, started ${when(-1)}, still running`,
      }),
      "the run that started does not show on its row"
    ).toBeVisible();
    expect(
      await page.evaluate(() => (window as unknown as { stayed?: boolean }).stayed),
      "the page reloaded to show the run"
    ).toBe(true);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds a task that waits for a task of its child issue, and reads the timeline once.
test("a moving child issue is a row with its title, its time in its status and a bar, its tasks show in its detail, the children not started fold, a press on the title opens the child, and on a phone the row stands whole", async ({
  browser,
}) => {
  await createProject({ key: "TLJ", name: "Timeline children" });
  const parent = await createIssue({ project: "TLJ", title: "Build the assembly" });
  const child = await createIssue({ parent: parent.key, project: "TLJ", title: "Build a part" });
  const waiting = await createIssue({
    parent: parent.key,
    project: "TLJ",
    title: "Paint the frame",
  });
  await createIssueArtifact(child.key, {
    content: fixture("plan-tasks-one-sized-one-unsized").markdown,
    name: "plan.md",
  });
  await whileStagedElementsAreCreated(() =>
    createIssueArtifact(parent.key, {
      content: planFixture("plan-task-needing-a-task-of-another-issue", parent.key, child.key)
        .markdown,
      name: "plan.md",
    })
  );
  await changeIssueStatus(
    child.key,
    { status: "in_progress" },
    { idempotencyKey: `tlj-moves-${child.key}` }
  );

  const { context, page } = await readerOn(browser, "alice");
  try {
    const read = await openTimeline(page, parent.key);
    expect(read.tasks.map((task) => [task.issue_key ?? null, task.key])).toEqual([
      [null, "t1"],
      [child.key, "c1"],
      [child.key, "c2"],
    ]);
    const children = read.child_issues ?? [];
    expect(children.map((one) => [one.key, one.status, one.tasks])).toEqual([
      [child.key, "in_progress", 2],
      [waiting.key, "triage", 0],
    ]);
    expect(children[0]?.spans?.map((span) => [span.status, span.ended_at])).toEqual([
      ["in_progress", null],
    ]);
    expect(children[1]?.spans).toEqual([]);
    expect(children[0]?.runs, "the started child's runs were read and it has none").toEqual([]);
    const moving = row(page, `#${child.key}`);
    await expect(moving).toHaveAttribute("data-timeline-child", child.key);
    await expect(moving.locator("a[data-timeline-issue]")).toHaveText("Build a part");
    await expect(moving.locator("[data-timeline-status]")).toHaveText(
      new RegExp(
        `^${issueStatusWord("in_progress")} for [^·]+ · ${child.key} · ${TIMELINE_WORDS.child_tasks(2)}$`
      )
    );
    await expect(moving.getByRole("img", { name: TIMELINE_WORDS.no_step })).toBeVisible();
    await expect(row(page, "+#not_started")).toHaveText(TIMELINE_WORDS.children_not_started(1));
    await expect(timeline(page).locator(`[data-timeline-task="${child.key}/c1"]`)).toHaveCount(0);
    await expect(row(page, "t1").locator("[data-timeline-undated]")).toHaveText(
      TIMELINE_WORDS.no_date_child("Cut the bracket", child.key)
    );
    await expect(timeline(page).locator("[data-timeline-counts]")).toHaveText(
      `${TIMELINE_WORDS.tasks}: ${TIMELINE_WORDS.counts(0, 0, 1)} ${TIMELINE_WORDS.children_counts(0, 1, 1)}`
    );
    await moving.locator("[data-timeline-status]").click();
    await expect(moving).toBeFocused();
    await expect(moving.locator("[data-timeline-detail] li")).toHaveText([
      `Cut the bracket · ${TIMELINE_WORDS.size("1.5h")}`,
      "Drill the holes",
    ]);
    await expect(moving.locator("[data-timeline-detail]")).not.toHaveClass(/\bsr-only\b/);
    await moving.locator("a[data-timeline-issue]").click();
    await expect(page).toHaveURL(new RegExp(`/${child.key}(?:[/?#]|$)`));
  } finally {
    await context.close();
  }
  const phone = await readerOn(browser, "alice", PHONE);
  try {
    await openTimeline(phone.page, parent.key);
    const moving = row(phone.page, `#${child.key}`);
    await expect(moving.getByRole("img", { name: TIMELINE_WORDS.no_step })).toBeVisible();
    const place = await moving.evaluate((one) => {
      const [name, track] = ["[data-node-words]", "[data-plan-track]"].map((part) =>
        one.querySelector(part)?.getBoundingClientRect()
      );
      const facts = one.querySelector("[data-timeline-status]");
      return {
        above: (name?.bottom ?? 0) <= (track?.top ?? 0) + 1,
        whole: facts !== null && facts.scrollWidth <= facts.clientWidth,
      };
    });
    expect(place).toEqual({ above: true, whole: true });
    await expect(row(phone.page, "+#not_started")).toBeVisible();
    await assertPageFits(phone.page);
  } finally {
    await phone.context.close();
  }
});

// SLOW(>=2s): seeds a child and a grandchild, opens the parent's timeline, and moves each by the API.
test("a grandchild or a child that moves shows its new status on the open parent's timeline without a reload", async ({
  browser,
}) => {
  await createProject({ key: "TLM", name: "Timeline moves" });
  const parent = await createIssue({ project: "TLM", title: "Ship the kit" });
  const child = await createIssue({ parent: parent.key, project: "TLM", title: "Pack the kit" });
  const grandchild = await createIssue({
    parent: child.key,
    project: "TLM",
    title: "Fold the box",
  });
  const { context, page } = await readerOn(browser, "alice", DESKTOP, "running");
  try {
    const read = await openTimeline(page, parent.key);
    expect((read.child_issues ?? []).map((one) => one.key).sort()).toEqual(
      [child.key, grandchild.key].sort()
    );
    await page.evaluate(() => {
      (window as unknown as { stayed?: boolean }).stayed = true;
    });
    const standing = (key: string) => row(page, `#${key}`).locator("[data-timeline-status]");
    await changeIssueStatus(
      grandchild.key,
      { status: "in_progress" },
      { idempotencyKey: `tlm-moves-${grandchild.key}` }
    );
    await expect(standing(grandchild.key)).toHaveText(
      new RegExp(`^${issueStatusWord("in_progress")}\\b`)
    );
    await changeIssueStatus(
      child.key,
      { status: "testing" },
      { idempotencyKey: `tlm-moves-${child.key}` }
    );
    await expect(standing(child.key)).toHaveText(new RegExp(`^${issueStatusWord("testing")}\\b`));
    expect(
      await page.evaluate(() => (window as unknown as { stayed?: boolean }).stayed),
      "the page reloaded to show the moves"
    ).toBe(true);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds a plan of two tasks with sizes and loads its timeline on desktop and phone.
test("a direct load lands on a row whose details stay shut and that draws the page's focused-row highlight and no outline, and a key or a press on a row opens its details, but a drag or another button does not, on desktop and phone", async ({
  browser,
}) => {
  await createProject({ key: "TLL", name: "Timeline landing" });
  const issue = await createIssue({ project: "TLL", title: "Seal the crate" });
  await createIssueArtifact(issue.key, {
    content:
      ':::plan_task{#t1 size="90"}\nLine the crate\n:::\n\n:::plan_task{#t2 size="60"}\nNail the lid\n:::\n',
    name: "plan.md",
  });
  for (const size of [DESKTOP, PHONE]) {
    const { context, page } = await readerOn(browser, "alice", size);
    try {
      await openTimeline(page, issue.key);
      const [first, second] = [row(page, "t1"), row(page, "t2")];
      await expect(first, "the landing puts the focus on the first row").toBeFocused();
      const beside = await lookOf(second);
      await expect
        .poll(
          async () => (await lookOf(first)).shadow,
          "the focused row has the mark of the row beside it"
        )
        .not.toBe(beside.shadow);
      const held = await lookOf(first);
      expect(held.outline, "the focused row draws the browser's outline").toBe("none");
      expect(held.background, "the focused row has the background of the row beside it").not.toBe(
        beside.background
      );
      await expect(first.locator("[data-timeline-detail]")).toHaveCount(1);
      await expect(first.locator("[data-timeline-detail]")).toHaveClass(/\bsr-only\b/);
      await page.keyboard.press("ArrowDown");
      await expect(second).toBeFocused();
      await expect
        .poll(() => lookOf(second), "the highlight does not follow the focus to the next row")
        .toEqual(held);
      expect(await lookOf(first), "the row the focus left keeps the highlight").toEqual(beside);
      await expect(second.locator("[data-timeline-detail]")).not.toHaveClass(/\bsr-only\b/);
      await page.keyboard.press("ArrowUp");
      await expect(first).toBeFocused();
      await expect(first.locator("[data-timeline-detail]")).not.toHaveClass(/\bsr-only\b/);
      await expect(second.locator("[data-timeline-detail]")).toHaveClass(/\bsr-only\b/);
      await second.locator("[data-timeline-track]").click();
      await expect(second.locator("[data-timeline-detail]")).not.toHaveClass(/\bsr-only\b/);
      const box = await first.locator("[data-timeline-track]").boundingBox();
      if (box === null) throw new Error("the first row draws no track");
      const [x, y] = [box.x + box.width / 2, box.y + box.height / 2];
      await page.mouse.move(x, y);
      await page.mouse.down();
      await page.mouse.move(x, 5, { steps: 4 });
      await page.mouse.up();
      await expect(
        first.locator("[data-timeline-detail]"),
        "a press dragged off the row opens no details"
      ).toHaveClass(/\bsr-only\b/);
      await page.mouse.click(x, y, { button: "right" });
      await expect(
        first.locator("[data-timeline-detail]"),
        "a press of another button opens no details"
      ).toHaveClass(/\bsr-only\b/);
      await page.mouse.move(x, y);
      await page.mouse.down();
      await page.mouse.move(x + 2, y, { steps: 2 });
      await page.mouse.up();
      await expect(
        first.locator("[data-timeline-detail]"),
        "a press that moves a little opens the details"
      ).not.toHaveClass(/\bsr-only\b/);
    } finally {
      await context.close();
    }
  }
});

// SLOW(>=2s): seeds six tasks, and opens and closes their fold by a press, Enter and Space at two sizes.
test("a fold opens its rows below its own row and closes again by a press, Enter or Space, on desktop and phone", async ({
  browser,
}) => {
  await createProject({ key: "TLF", name: "Timeline folds" });
  const issue = await createIssue({ project: "TLF", title: "Sort the parts" });
  await createIssueArtifact(issue.key, {
    content: fixture("plan-tasks-six-unsized").markdown,
    name: "plan.md",
  });
  for (const size of [DESKTOP, PHONE]) {
    const { context, page } = await readerOn(browser, "alice", size);
    try {
      await openTimeline(page, issue.key);
      const fold = row(page, "+t1");
      const rows = taskRows(page);
      await expect(fold).toHaveText(TIMELINE_WORDS.folded(6));
      await expect(fold).toHaveAttribute("aria-expanded", "false");
      await expect(rows).toHaveCount(1);
      await fold.click();
      await expect(rows).toHaveCount(7);
      await expect(fold).toHaveAttribute("aria-expanded", "true");
      await expect(rows.first()).toHaveAttribute("data-timeline-task", "+t1");
      await fold.click();
      await expect(rows).toHaveCount(1);
      await expect(fold).toHaveAttribute("aria-expanded", "false");
      await fold.focus();
      await page.keyboard.press("Enter");
      await expect(rows).toHaveCount(7);
      await fold.focus();
      await page.keyboard.press("Enter");
      await expect(rows).toHaveCount(1);
      await expect(fold).toBeFocused();
      await page.keyboard.press(" ");
      await expect(rows).toHaveCount(7);
      await fold.focus();
      await page.keyboard.press(" ");
      await expect(rows).toHaveCount(1);
      if (size === PHONE) await assertPageFits(page);
    } finally {
      await context.close();
    }
  }
});

// SLOW(>=2s): seeds runs, a child issue and a due date, and scans the timeline at two sizes in light and dark.
test("the timeline has no axe violation on desktop and phone, light and dark, with a row open", async ({
  browser,
}) => {
  await createProject({ key: "TLX", name: "Timeline axe" });
  const parent = await createIssue({ project: "TLX", title: "Scan the timeline" });
  const child = await createIssue({ parent: parent.key, project: "TLX", title: "A part" });
  await seedPlan(parent.key, "plan-tasks-a-sized-chain-of-three-then-one-unsized");
  await run(parent.key, "t1", "implement", -30, -27, { session: "x-first" });
  await run(parent.key, "t1", "test", -27, -26, { result: "failed", session: "x-tester" });
  await run(parent.key, "t1", "implement", -26, -24, { session: "x-second" });
  await run(parent.key, "t2", "implement", -3, null, { session: "x-third" });
  await changeIssueStatus(
    child.key,
    { status: "in_progress" },
    { idempotencyKey: `tlx-moves-${child.key}` }
  );
  await patchIssue(parent.key, { due_date: RUN_DAY });
  const found: string[] = [];
  for (const size of [DESKTOP, PHONE]) {
    const { context, page } = await readerOn(browser, "alice", size);
    try {
      await openTimeline(page, parent.key);
      await row(page, "t2").focus();
      await page.keyboard.press("Enter");
      await expect(row(page, "t2").locator("[data-timeline-detail]")).not.toHaveClass(
        /\bsr-only\b/
      );
      await expect(row(page, `#${child.key}`)).toBeVisible();
      const rows = timeline(page).locator(TIMELINE_ROW);
      expect(await rows.count(), `no timeline row at ${size.width} px`).toBeGreaterThan(1);
      for (const one of await rows.all()) {
        for (const part of ["[data-node-words]", "[data-plan-facts]"]) {
          const words = await one.locator(part).first().innerText();
          if (words.trim() === "") continue;
          await expect(
            one,
            "label-content-name-mismatch is off for timeline rows because a row's name holds its visible title, state, hours and date, and the rule also counts the details and marks inside the row"
          ).toHaveAccessibleName(spacedWords(words));
        }
      }
      for (const colorScheme of ["light", "dark"] as const) {
        await page.emulateMedia({ colorScheme });
        await page.evaluate(() =>
          Promise.all(
            document
              .getAnimations()
              .filter((running) => running instanceof CSSTransition)
              .map((running) => running.finished)
          )
        );
        const { passes, violations } = await new AxeBuilder({ page })
          .withTags(AXE_TAGS)
          .include("section[data-timeline]")
          .analyze();
        expect(
          passes.length,
          `axe checked nothing at ${size.width} px, ${colorScheme}`
        ).toBeGreaterThan(0);
        for (const violation of violations) {
          for (const node of violation.nodes) {
            const target = node.target.join(" ");
            const excused =
              violation.id === "label-content-name-mismatch" &&
              (await page.evaluate(
                ([selector, row]) => document.querySelector(selector)?.matches(row) === true,
                [target, TIMELINE_ROW] as const
              ));
            if (!excused) found.push(`${size.width} ${colorScheme} ${violation.id} ${target}`);
          }
        }
      }
    } finally {
      await context.close();
    }
  }
  expect(found).toEqual([]);
});

interface HeadWords {
  readonly at: string;
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
  readonly words: string;
}

interface HeadRow {
  readonly due: HeadWords | null;
  readonly now: HeadWords | null;
  readonly ticks: readonly HeadWords[];
}

async function seedHeadRow(project: string): Promise<string> {
  await createProject({ key: project, name: "Timeline head row" });
  const { key } = await createIssue({ project, title: "Read the head row" });
  await seedPlan(key, "plan-tasks-a-sized-chain-of-three");
  await run(key, "t1", "implement", -10, -7, { session: `${project.toLowerCase()}-first` });
  await patchIssue(key, { due_date: RUN_DAY });
  return key;
}

function headRow(page: Page): Promise<HeadRow> {
  return timeline(page)
    .locator("[data-plan-head]")
    .evaluate((head) => {
      const wordsOf = (element: Element) => {
        const range = document.createRange();
        range.selectNodeContents(element);
        const { bottom, left, right, top } = range.getBoundingClientRect();
        return {
          at: element.getAttribute("data-at") ?? "",
          bottom,
          left,
          right,
          top,
          words: element.textContent ?? "",
        };
      };
      const mark = (name: string) => {
        const element = head.querySelector(`span[${name}]`);
        return element === null || !element.checkVisibility() ? null : wordsOf(element);
      };
      return {
        due: mark("data-plan-due"),
        now: mark("data-plan-now"),
        ticks: [...head.querySelectorAll("[data-plan-tick]")]
          .filter((tick) => tick.checkVisibility() && tick.getBoundingClientRect().width > 0)
          .map(wordsOf)
          .sort((one, other) => one.left - other.left),
      };
    });
}

function covers(one: HeadWords, other: HeadWords): boolean {
  return (
    Math.min(one.right, other.right) - Math.max(one.left, other.left) > 0 &&
    Math.min(one.bottom, other.bottom) - Math.max(one.top, other.top) > 0
  );
}

function headFaults({ due, now, ticks }: HeadRow): string[] {
  return [
    ...(ticks.length >= 2 ? [] : [`the head row shows ${ticks.length} dates`]),
    ...(due === null ? ["the head row draws no Due"] : []),
    ...(now === null ? ["the head row draws no Now"] : []),
    ...ticks.flatMap((tick, index) => [
      ...ticks
        .slice(index + 1)
        .filter((other) => covers(tick, other))
        .map((other) => `"${other.words}" covers "${tick.words}"`),
      ...[due, now].flatMap((mark) =>
        mark !== null && covers(tick, mark) ? [`"${tick.words}" covers "${mark.words}"`] : []
      ),
    ]),
  ];
}

function touchingTicks(ticks: readonly HeadWords[]): string[] {
  return ticks.slice(1).flatMap((tick, index) => {
    const before = ticks[index];
    return before === undefined || tick.left > before.right
      ? []
      : [`"${tick.words}" touches "${before.words}"`];
  });
}

function lineFaults({ due, now, ticks }: HeadRow): string[] {
  if (due === null || now === null || ticks.length < 2) return headFaults({ due, now, ticks });
  const dates = Math.min(...ticks.map((tick) => tick.top));
  return [
    ...(due.bottom <= now.top ? [] : ["Due runs into Now"]),
    ...(now.bottom <= dates ? [] : ["Now runs into the dates"]),
    ...touchingTicks(ticks),
  ];
}

// SLOW(>=2s): seeds three tasks, a run and a due date, and reads the head row at two widths in two zones.
test("at 1440 and 1024 px the head row shows two dates or more, none on another or on the Due and Now words, and the page fits, in UTC and in Los Angeles, where each date names its time on the reader's clock", async ({
  browser,
}) => {
  const key = await seedHeadRow("TLN");
  for (const timezoneId of ["UTC", "America/Los_Angeles"]) {
    const { context, page } = await readerOn(browser, "alice", DESKTOP, "fixed", { timezoneId });
    try {
      await openTimeline(page, key);
      expect(
        await page.evaluate(() => Intl.DateTimeFormat().resolvedOptions().timeZone),
        "the page does not read its clock in the reader's zone"
      ).toBe(timezoneId);
      for (const width of [1440, 1024]) {
        await page.setViewportSize({ height: DESKTOP.height, width });
        await expect
          .poll(async () => headFaults(await headRow(page)), {
            message: `the head row at ${width} px in ${timezoneId}`,
          })
          .toEqual([]);
        await assertPageFits(page);
      }
      const date = new Intl.DateTimeFormat("en-GB", {
        day: "numeric",
        month: "short",
        timeZone: timezoneId,
      });
      const clock = new Intl.DateTimeFormat("en-GB", {
        hour: "2-digit",
        hourCycle: "h23",
        minute: "2-digit",
        timeZone: timezoneId,
      });
      const read = (await headRow(page)).ticks.map(({ at }) => {
        const hour = clock.format(Date.parse(at));
        return { at, words: hour === "00:00" ? date.format(Date.parse(at)) : hour };
      });
      expect(
        (await headRow(page)).ticks.map(({ at, words }) => ({ at, words })),
        `a date of the head row does not name its time in ${timezoneId}`
      ).toEqual(read);
      expect(
        read.filter(({ at }) => clock.format(Date.parse(at)) === "00:00"),
        `no date of the head row stands at a midnight in ${timezoneId}`
      ).not.toEqual([]);
    } finally {
      await context.close();
    }
  }
});

// SLOW(>=2s): seeds three tasks, a run and a due date, and reads the head row in three fonts at two widths.
test("in a browser font of 16, 20 and 32 px the head row draws Due, Now and the dates each on a line of its own, and no date touches the next", async ({
  browser,
}) => {
  const key = await seedHeadRow("TLQ");
  const { context, page } = await readerOn(browser, "alice");
  try {
    for (const font of [16, 20, 32]) {
      await setDefaultFont(page, font);
      await page.setViewportSize(DESKTOP);
      await openTimeline(page, key);
      await expectRootFont(page, font);
      for (const width of [DESKTOP.width, 900]) {
        await page.setViewportSize({ height: DESKTOP.height, width });
        await expect
          .poll(async () => lineFaults(await headRow(page)), {
            message: `the head row in a font of ${font} px at ${width} px`,
          })
          .toEqual([]);
      }
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds three tasks, a run and a due date, and reads the head row in two languages at nine widths.
test("in Portuguese and German, which write long dates, no date of the head row covers another or the hour before it at 780 to 940 px", async ({
  browser,
}) => {
  const key = await seedHeadRow("TLS");
  for (const locale of ["pt-BR", "de-DE"]) {
    const { context, page } = await readerOn(browser, "alice", DESKTOP, "fixed", { locale });
    try {
      await openTimeline(page, key);
      const date = new Intl.DateTimeFormat(locale, {
        day: "numeric",
        month: "short",
        timeZone: "UTC",
      });
      for (let width = 940; width >= 780; width -= 20) {
        await page.setViewportSize({ height: DESKTOP.height, width });
        await expect
          .poll(
            async () => {
              const { ticks } = await headRow(page);
              return [
                ...(ticks.some(({ at, words }) => words === date.format(Date.parse(at)))
                  ? []
                  : [
                      `no date written in ${locale}: ${ticks.map(({ words }) => words).join(", ")}`,
                    ]),
                ...(ticks.length >= 2 ? [] : [`the head row shows ${ticks.length} dates`]),
                ...touchingTicks(ticks),
              ];
            },
            { message: `the head row in ${locale} at ${width} px` }
          )
          .toEqual([]);
      }
    } finally {
      await context.close();
    }
  }
});

function cardFaults(page: Page): Promise<string[]> {
  return timeline(page).evaluate((section) => {
    const inside = (box: DOMRect, held: DOMRect) =>
      box.height > 0 &&
      box.left >= held.left - 0.5 &&
      box.right <= held.right + 0.5 &&
      box.top >= held.top - 0.5 &&
      box.bottom <= held.bottom + 0.5;
    return [...section.querySelectorAll("[data-plan-bar-row]")].flatMap((card) => {
      const key = card.getAttribute("data-timeline-task");
      const track = card.querySelector("[data-plan-track]");
      const facts = card.querySelector("[data-plan-facts]");
      if (track === null || facts === null) return [`${key} draws no track or no facts`];
      const { borderLeftColor, borderLeftWidth, borderTopColor, borderTopWidth } =
        getComputedStyle(card);
      const held = track.getBoundingClientRect();
      const shapes = card.hasAttribute("data-timeline-outputs")
        ? ["data-plan-now", "data-plan-due"]
        : ["data-plan-bar", "data-plan-now", "data-plan-due"];
      return [
        ...(borderLeftWidth === borderTopWidth && borderLeftColor === borderTopColor
          ? []
          : [
              `${key}'s left edge is ${borderLeftWidth} ${borderLeftColor}, not its top edge's ${borderTopWidth} ${borderTopColor}`,
            ]),
        ...(held.height >= 28 ? [] : [`${key}'s track is ${held.height} px high`]),
        ...shapes.flatMap((mark) => {
          const shape = track.querySelector(`[${mark}]`);
          return shape !== null && inside(shape.getBoundingClientRect(), held)
            ? []
            : [`${key}'s track does not hold its ${mark}`];
        }),
        ...(facts.getBoundingClientRect().top >= held.bottom
          ? []
          : [`${key}'s facts stand above the foot of its track`]),
      ];
    });
  });
}

// SLOW(>=2s): seeds three sized tasks and a due date, and reads the cards at 390 and 320 px.
test("on a phone at 390 and 320 px each row is a card whose left edge is drawn like its top edge, with a track of 28 px or more that holds its forecast bar, the now line and the due mark, with its facts below the track, and the page fits @phone", async ({
  browser,
}) => {
  await createProject({ key: "TLT", name: "Timeline cards" });
  const { key } = await createIssue({ project: "TLT", title: "Stack the cards" });
  await seedPlan(key, "plan-tasks-a-sized-chain-of-three");
  await patchIssue(key, { due_date: RUN_DAY });
  const { context, page } = await readerOn(browser, "alice", PHONE);
  try {
    await openTimeline(page, key);
    await expect(taskRows(page), "the timeline does not draw the three tasks").toHaveCount(3);
    for (const width of [390, 320]) {
      await page.setViewportSize({ height: PHONE.height, width });
      await expect.poll(() => page.evaluate(() => window.innerWidth)).toBe(width);
      await nextFrames(page);
      await expect
        .poll(() => cardFaults(page), { message: `the cards at ${width} px` })
        .toEqual([]);
      await assertPageFits(page);
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds eight sized tasks, scrolls their cards away at 390 px, and brings them back by the keyboard.
test("on a phone End on the focused last card and ArrowUp on the focused first card bring that card back on screen after the page was scrolled away, and Tab from the Timeline and Tasks switch passes the timeline's own controls to the rows' one tab stop @phone", async ({
  browser,
}) => {
  await createProject({ key: "TLU", name: "Timeline phone keys" });
  const { key } = await createIssue({ project: "TLU", title: "Walk the cards" });
  await createIssueArtifact(key, {
    content: Array.from(
      { length: 8 },
      (_, index) => `:::plan_task{#t${index + 1} size="60"}\nStep ${index + 1}\n:::\n`
    ).join("\n"),
    name: "plan.md",
  });
  const { context, page } = await readerOn(browser, "alice", PHONE);
  try {
    await openTimeline(page, key);
    const cards = timeline(page).locator("[data-plan-bar-row]");
    const [first, last] = [row(page, "t1"), cards.last()];
    await expect(first, "the landing puts the focus on the first card").toBeFocused();
    const backOnScreen = async (press: string, card: Locator, end: "bottom" | "top") => {
      await expect(card, `${press} is not pressed on its card`).toBeFocused();
      await settledScrollTop(page);
      await page.evaluate(
        (bottom) =>
          window.scrollTo({
            behavior: "instant",
            top: bottom ? document.documentElement.scrollHeight : 0,
          }),
        end === "bottom"
      );
      await settledScrollTop(page);
      expect(await onScreen(card), `the card is on screen before ${press}`).toBe(false);
      await page.keyboard.press(press);
      await expect(card, `${press} moves the focus off its card`).toBeFocused();
      await expect
        .poll(() => onScreen(card), { message: `${press} leaves its focused card off screen` })
        .toBe(true);
    };
    await page.keyboard.press("End");
    await backOnScreen("End", last, "top");
    await page.keyboard.press("Home");
    await backOnScreen("ArrowUp", first, "bottom");
    const stop = timeline(page).locator('[data-plan-bar-row][tabindex="0"]');
    await expect(stop, "the timeline does not hold one tab stop").toHaveCount(1);
    await planView(page, "chart").focus();
    await page.keyboard.press("Tab");
    await expect(planView(page, "steps"), "Tab from Timeline does not reach Tasks").toBeFocused();
    const tabbed: string[] = [];
    for (let press = 0; press < 15 && tabbed.at(-1) !== "the rows' tab stop"; press += 1) {
      await page.keyboard.press("Tab");
      tabbed.push(
        await page.evaluate(() => {
          const active = document.activeElement;
          const card = active?.closest("[data-plan-bar-row]");
          if (card !== null && card !== undefined)
            return card === active && card.getAttribute("tabindex") === "0"
              ? "the rows' tab stop"
              : `inside ${card.getAttribute("data-timeline-task")}`;
          if (active?.closest("section[data-timeline]") === null) return "outside the timeline";
          return (
            active?.closest("fieldset")?.getAttribute("aria-label") ??
            active?.getAttributeNames().find((name) => name.startsWith("data-timeline-")) ??
            `an unmarked ${active?.tagName}`
          );
        })
      );
    }
    expect(
      tabbed.filter((place, index) => place !== tabbed[index - 1]),
      "Tab from Tasks does not pass the timeline's own controls to the rows' one tab stop"
    ).toEqual([
      "Time shown",
      "Only what changed in the last",
      "data-timeline-finish-button",
      "data-timeline-key-button",
      "the rows' tab stop",
    ]);
    await expect(stop).toBeFocused();
    await expect(stop).toHaveAttribute("data-timeline-task", "t1");
    await page.keyboard.press("Tab");
    await expect(
      timeline(page).locator("[data-plan-bar-row]:focus-within"),
      "a second Tab stops on another row"
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

function milestoneRead(fields: Record<string, unknown>): Record<string, unknown> {
  return {
    ask_details: [],
    done_at: null,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    expected_at: null,
    expected_first_at: null,
    expected_set_at: null,
    expected_set_by: null,
    id: "one",
    issue_details: [],
    issues: [],
    missing_tasks: [],
    name: "First part",
    omitted_issues: 0,
    order: 0,
    tasks: [],
    updated_at: at(-48),
    updated_by: { id: "architect", kind: "session" },
    waits_for: { asks: [], issues: [], milestones: [], omitted_asks: 0, omitted_issues: 0 },
    ...fields,
  };
}

async function withMilestones(
  context: BrowserContext,
  key: string,
  milestones: readonly Record<string, unknown>[]
): Promise<void> {
  await context.route(
    (url) => url.pathname === `/api/v2/issues/${key}` && url.search.includes("milestones"),
    async (route) => {
      const response = await route.fetch();
      const read = (await response.json()) as Record<string, unknown>;
      await route.fulfill({ json: { ...read, milestones }, response });
    }
  );
}

// SLOW(>=2s): seeds three tasks, draws one milestone over them, and walks its row by Tab.
test("in the focused milestone row Tab walks the due-day box, Clear, the question and the issue, Shift+Tab walks back, and Escape gives the row back", async ({
  browser,
}) => {
  await createProject({ key: "TMS", name: "Timeline milestones" });
  const { key } = await createIssue({ project: "TMS", title: "Walk the milestone" });
  await seedPlan(key, "plan-tasks-a-sized-chain-of-three");
  const { context, page } = await readerOn(browser, "alice");
  try {
    await withMilestones(context, key, [
      milestoneRead({
        ask_details: [
          {
            id: "q1",
            issue_key: key,
            recipient: "bob@example.test",
            state: "open",
            title: "Pick the host",
          },
        ],
        due_date: RUN_DAY,
        issue_details: [
          {
            closed_at: null,
            due_date: null,
            key: "TMS-9",
            status: "in_progress",
            title: "Sign the build",
          },
        ],
        issues: ["TMS-9"],
        tasks: ["t1"],
        waits_for: { asks: ["q1"], issues: [], milestones: [], omitted_asks: 0, omitted_issues: 0 },
      }),
    ]);
    await openTimeline(page, key);
    const group = row(page, "milestone:one");
    await group.locator("[data-timeline-milestone-name] button").click();
    await expect(group).toHaveAttribute("aria-expanded", "true");
    await group.focus();
    const stops = [
      group.getByLabel("Due day of First part", { exact: true }),
      group.getByRole("button", { name: "Clear the due day of First part" }),
      group.getByRole("link", { name: "Pick the host" }),
      group.getByRole("link", { name: "TMS-9" }),
    ];
    const reach = async (stop: Locator, press: string, name: string) => {
      for (let pressed = 0; pressed < 4; pressed += 1) {
        await page.keyboard.press(press);
        if (await stop.evaluate((element) => element === document.activeElement)) return;
      }
      await expect(stop, `${press} does not reach ${name}`).toBeFocused();
    };
    const names = ["the due-day box", "Clear", "the question", "the issue"];
    for (const [index, stop] of stops.entries()) {
      await reach(stop, "Tab", names[index] ?? "");
    }
    for (const index of [2, 1, 0]) {
      await reach(stops[index] ?? group, "Shift+Tab", names[index] ?? "");
    }
    await page.keyboard.press("Escape");
    await expect(group, "Escape in the due-day box does not give the row back").toBeFocused();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): seeds three tasks and draws one late milestone at two phone widths.
test("a milestone row with all three red phrases breaks between them and keeps the page as wide as the phone at 390 and 320 px", async ({
  browser,
}) => {
  await createProject({ key: "TLW", name: "Timeline widths" });
  const { key } = await createIssue({ project: "TLW", title: "Fit the milestone" });
  await seedPlan(key, "plan-tasks-a-sized-chain-of-three");
  const { context, page } = await readerOn(browser, "alice", { height: 844, width: 390 });
  try {
    await withMilestones(context, key, [
      milestoneRead({
        due_date: new Date(NOW - 366 * 24 * HOUR).toISOString().slice(0, 10),
        expected_at: new Date(NOW - 365 * 24 * HOUR).toISOString(),
        tasks: ["t1", "t2", "t3"],
      }),
    ]);
    await openTimeline(page, key);
    const facts = row(page, "milestone:one").locator("[data-timeline-milestone-facts]");
    await expect(facts).toHaveText(
      /^Late: due [^.]+\. Expected [^.]+, not done\. Its tasks point to [^.]+\.$/u
    );
    await expect(facts.locator(".text-page-failed")).toHaveCount(3);
    await assertPageFits(page);
    await page.setViewportSize({ height: 844, width: 320 });
    await assertPageFits(page);
  } finally {
    await context.close();
  }
});
