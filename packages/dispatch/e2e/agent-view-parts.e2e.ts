/** @stack real the parts reach the view as a session's replay and live frames through the relay,
 *  and the `!` report is drawn over the Dispatch message the server stored */
import AxeBuilder from "@axe-core/playwright";
import type {
  AgentStreamPlan,
  AgentStreamPlanStatus,
  AgentStreamSubagentState,
  AgentStreamToolStatus,
} from "@legion/contracts";

import {
  callOf,
  expectPartsDrawn,
  openPartsPane,
  PARTS_SESSIONS,
  partsView,
  seedParts,
  viewWidth,
} from "./agent-view-parts";
import {
  CLAUDE_TASK_CALL_ID,
  PARTS_CALLS,
  PARTS_PLAN,
  PARTS_SESSION_ID,
  type PartsCall,
  type PartsConversation,
  PLAN_CALL_ID,
  partsConversation,
  RUN_CALL_IDS,
  RUN_CHILDREN,
  RUN_MESSAGE_ID,
  RUN_NOTICE_ID,
  SHELL_LINE,
  SHELL_REPORT,
  TASK_CALL_ID,
} from "./agent-view-parts.frames";
import { dragPointer } from "./agent-workspace";
import { setLiveSessions } from "./agents";
import { createAgentMessage, publishAgentStreamFrame, replyToMessageDelivery } from "./api";
import { AXE_TAGS } from "./axe-tags";
import { resizeTo } from "./frames";
import { BESIDE_THE_PAGE, columnProblems } from "./page-column";
import { settledValue } from "./settled";
import { expect, type Page, test } from "./test";
import { centerOf } from "./touch";
import { asUser } from "./users";

const CALL_WORDS: Record<AgentStreamToolStatus, string> = {
  completed: "completed",
  failed: "failed",
  in_progress: "in progress",
  incomplete: "incomplete",
  pending: "pending",
};

const ENTRY_WORDS: Record<AgentStreamPlanStatus, string> = {
  abandoned: "abandoned",
  blocked: "blocked",
  completed: "done",
  in_progress: "in progress",
  pending: "pending",
};

const SUBAGENT_WORDS: Record<AgentStreamSubagentState, string> = {
  completed: "done",
  failed: "failed",
  incomplete: "incomplete",
  pending: "pending",
  running: "running",
};

function phrase(words: string): RegExp {
  return new RegExp(`(?<![\\p{L}\\p{N}])${words.split(" ").join("\\s+")}(?![\\p{L}\\p{N}])`, "iu");
}

function planCounts(plan: AgentStreamPlan) {
  const counted = plan.entries.filter((entry) => entry.status !== "abandoned");
  const done = counted.filter((entry) => entry.status === "completed").length;
  const current = plan.entries.find((entry) => entry.status === "in_progress");
  if (current === undefined) throw new Error("the plan holds no entry in progress");
  return { current: current.content, done, total: counted.length };
}

function rawLine(call: PartsCall): string {
  const line = call.argsText.split("\n")[1];
  if (line === undefined) throw new Error(`${call.id} has no member in its arguments`);
  return line.trim().replace(/,$/, "");
}

async function seedWithShell(subagents: "one" | "several"): Promise<PartsConversation> {
  await setLiveSessions([...PARTS_SESSIONS]);
  const asked = await createAgentMessage(PARTS_SESSION_ID, { body: SHELL_LINE, delivery: "steer" });
  const conversation = partsConversation(Date.now(), asked.id);
  await seedParts(conversation, subagents);
  await replyToMessageDelivery(
    asked.id,
    { attempt: 1, body: SHELL_REPORT },
    { id: PARTS_SESSION_ID, kind: "session" }
  );
  return conversation;
}

async function openParts(page: Page, conversation: PartsConversation): Promise<void> {
  await page.goto(`/agents/${PARTS_SESSION_ID}/live`);
  await expectPartsDrawn(page, conversation);
}

const HEADED_CALLS = PARTS_CALLS.filter((call) => call.kind !== "plan" && call.kind !== "subagent");

async function headersOff(
  page: Page,
  statusOf: (call: PartsCall) => AgentStreamToolStatus
): Promise<string[]> {
  const read = await partsView(page).evaluate(
    (view, ids) => {
      const live = '[aria-live], [role="status"], [role="alert"], [role="log"]';
      return ids.map((id) => {
        const call = view.querySelector(`[data-tool-call-id="${CSS.escape(id)}"]`);
        const header = call?.querySelector('[data-testid="agent-tool-header"]');
        if (header == null) return { id, live: false, text: null };
        return {
          id,
          live: header.matches(live) || header.querySelector(live) !== null,
          text: header.textContent ?? "",
        };
      });
    },
    HEADED_CALLS.map((call) => call.id)
  );
  return HEADED_CALLS.flatMap((call, index) => {
    const { live, text } = read[index] ?? { live: false, text: null };
    if (text === null) return [`${call.id}: no header`];
    const expected = CALL_WORDS[statusOf(call)];
    const others = Object.values(CALL_WORDS).filter(
      (words) => !phrase(words).test(expected) && phrase(words).test(text)
    );
    const off = [
      ...(text.includes(expected) ? [] : [`not "${expected}"`]),
      ...others.map((words) => `also "${words}"`),
      ...(live ? ["a live region"] : []),
    ];
    return off.length === 0 ? [] : [`${call.id} (${off.join(", ")}): ${JSON.stringify(text)}`];
  });
}

async function rawShown(page: Page): Promise<string[]> {
  const text = await partsView(page).evaluate((view) => (view as HTMLElement).innerText);
  return PARTS_CALLS.filter((call) => text.includes(rawLine(call))).map(
    (call) => `${call.id}: ${rawLine(call)}`
  );
}

async function openEveryCall(page: Page): Promise<void> {
  const shut = (press: boolean) =>
    partsView(page).evaluate((view, pressing) => {
      const controls = [...view.querySelectorAll('[data-testid="agent-tool-header"]')].flatMap(
        (header) =>
          header.getAttribute("aria-expanded") === "false"
            ? [header]
            : [...header.querySelectorAll('[aria-expanded="false"]')].filter(
                (control) =>
                  !/\braw\b/i.test(control.getAttribute("aria-label") ?? control.textContent ?? "")
              )
      );
      if (pressing) for (const control of controls) (control as HTMLElement).click();
      return controls.length;
    }, press);
  await shut(true);
  await expect.poll(() => shut(false), { message: "every call's header is open" }).toBe(0);
}

async function expectNoAxeFinding(page: Page, what: string): Promise<void> {
  // The colour ease would put a scan inside a transition.
  await page.addStyleTag({ content: "*, *::before, *::after { transition: none !important; }" });
  const findings: string[] = [];
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({ colorScheme });
    const results = await new AxeBuilder({ page })
      .include(`[data-testid="agent-live-view"][data-session-id="${PARTS_SESSION_ID}"]`)
      .withTags(AXE_TAGS)
      .setLegacyMode(true)
      .analyze();
    await test.info().attach(`axe ${what} ${colorScheme}.json`, {
      body: JSON.stringify(results, null, 2),
      contentType: "application/json",
    });
    for (const violation of results.violations) {
      for (const node of violation.nodes) {
        findings.push(
          `${violation.id} (${node.impact ?? violation.impact ?? "no impact"}) in ${colorScheme} at ${node.target.join(" ")}`
        );
      }
    }
  }
  expect(findings, `axe findings in the parts view, ${what}`).toEqual([]);
}

/** At the projects' 1280 px the navigation leaves the view under the pane's 768 px. */
async function widen(page: Page, width = 1_600): Promise<void> {
  const viewport = page.viewportSize();
  if (viewport === null) throw new Error("the page has no viewport to widen");
  await page.setViewportSize({ height: viewport.height, width });
}

function matrixCall(kind: PartsCall["kind"], status: AgentStreamToolStatus): PartsCall {
  const call = PARTS_CALLS.find((each) => each.kind === kind && each.running === status);
  if (call === undefined) throw new Error(`the fixture holds no ${status} ${kind} call`);
  return call;
}

function pinnedOrder(plan: AgentStreamPlan): AgentStreamPlanStatus[] {
  const rank: Record<AgentStreamPlanStatus, number> = {
    abandoned: 2,
    blocked: 1,
    completed: 2,
    in_progress: 0,
    pending: 1,
  };
  return plan.entries
    .map((entry, index) => ({ index, status: entry.status }))
    .sort((left, right) => rank[left.status] - rank[right.status] || left.index - right.index)
    .map((entry) => entry.status);
}

// SLOW(>=2s): a replay of about fifty calls drawn, every header opened, then the frames that end
// the last turn published live.
test("each call's status shows as words in its header, and no raw arguments show until a raw toggle is pressed", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openParts(page, conversation);
    await expect(
      partsView(page).getByTestId("agent-thread").locator("[data-tool-call-id]"),
      "one element for each call of the replay"
    ).toHaveCount(PARTS_CALLS.length + RUN_CALL_IDS.length);
    await expect
      .poll(() => headersOff(page, (call) => call.running), {
        message: "while the last turn runs, the calls whose headers do not read their status",
      })
      .toEqual([]);

    expect(await rawShown(page), "raw arguments shown before any call is opened").toEqual([]);
    await openEveryCall(page);
    expect(await rawShown(page), "raw arguments shown once every call is opened").toEqual([]);

    const pressed = PARTS_CALLS.find(
      (call) => call.kind === "read" && call.running === "completed"
    );
    if (pressed === undefined) throw new Error("the fixture holds no completed read");
    const raw = callOf(page, pressed.id);
    const toggle = raw
      .getByRole("button", { name: phrase("raw") })
      .or(raw.getByRole("switch", { name: phrase("raw") }));
    await toggle.click();
    await expect
      .poll(() => rawShown(page), {
        message: "the raw arguments shown once one raw toggle is pressed",
      })
      .toEqual([`${pressed.id}: ${rawLine(pressed)}`]);

    for (const frame of conversation.ending)
      await publishAgentStreamFrame(PARTS_SESSION_ID, { ...frame });
    await expect(partsView(page).locator('[data-message-id="u3"]')).toBeVisible();
    await expect
      .poll(() => headersOff(page, (call) => call.ended), {
        message: "once the last turn has ended, the calls whose headers do not read their status",
      })
      .toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a replay of about fifty calls drawn, then one run of calls opened.
test("a to-do update and a subagent's start are each a row in the transcript, never a card, and a run of subagent starts folds with the notice tied to its child", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openParts(page, conversation);
    const thread = partsView(page).getByTestId("agent-thread");

    const update = callOf(page, PLAN_CALL_ID);
    await expect(update.getByTestId("agent-plan-row")).toHaveText(
      `To-do · "Read a.txt" ${ENTRY_WORDS.completed} · "Count its letters" ${ENTRY_WORDS.in_progress}`
    );
    await expect(update.getByRole("listitem")).toHaveCount(0);
    const failed = callOf(page, matrixCall("plan", "failed").id);
    await expect(failed.getByTestId("agent-plan-row")).toContainText(phrase(CALL_WORDS.failed));
    await failed.getByRole("button", { name: "result" }).click();
    await expect(failed.getByTestId("agent-tool-result")).toContainText("todo: no task 7");

    const task = callOf(page, TASK_CALL_ID);
    await expect(task.getByTestId("agent-subagent-call")).toHaveText(/task · started 2 subagents/);
    const rows = task.getByTestId("agent-subagent-row");
    await expect
      .poll(() => rows.evaluateAll((all) => all.map((row) => row.dataset.subagentId)))
      .toEqual(["ChronicPerch", "DefiniteSparrow"]);
    for (const child of conversation.severalRunning.subagents) {
      if (child.toolCallId !== TASK_CALL_ID) continue;
      const row = rows.and(thread.locator(`[data-subagent-id="${child.id}"]`));
      await expect.soft(row, `${child.id}: its row`).toContainText(child.title);
      await expect.soft(row).toContainText(child.agent ?? "");
      await expect.soft(row).toContainText(phrase(SUBAGENT_WORDS[child.state]));
      await expect.soft(row).not.toContainText(child.activity ?? "");
      await expect.soft(row).not.toContainText(/tool calls?/);
    }
    const claude = callOf(page, CLAUDE_TASK_CALL_ID);
    await expect(claude.getByTestId("agent-subagent-row")).toHaveCount(1);
    await expect(claude.getByTestId("agent-subagent-call")).toHaveCount(0);
    for (const call of [task, claude]) {
      await expect(call).not.toHaveAttribute("data-slot", "tool-fallback-root");
      await expect(call.getByTestId("agent-tool-header")).toHaveCount(0);
    }

    const runTurn = thread.locator(`[data-message-id="${RUN_MESSAGE_ID}"]`);
    const runLine = runTurn.getByTestId("agent-tool-group-toggle");
    await expect(runLine).toHaveText(
      /Started 2 subagents · 1 notice from Oh My Pi background result/
    );
    await expect(runLine).toHaveAttribute("aria-expanded", "false");
    const notice = thread.locator(`[data-message-id="${RUN_NOTICE_ID}"]`);
    await expect(notice).toHaveCount(1);
    for (const id of RUN_CALL_IDS) await expect(callOf(page, id)).toBeHidden();
    await expect(notice.getByTestId("agent-event-source")).toBeHidden();
    await runLine.click();
    await expect(runLine).toHaveAttribute("aria-expanded", "true");
    for (const id of RUN_CALL_IDS) await expect(callOf(page, id)).toBeVisible();
    await expect(notice.getByTestId("agent-event-source")).toHaveText(
      "Oh My Pi background result:"
    );
    await expect(
      thread.locator('[data-message-id="e:hook-context-1"]').getByTestId("agent-event-source")
    ).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a replay of about fifty calls drawn in a wide view, scrolled, then the pane closed,
// the page reloaded, and the pane opened again.
test("the activity pane at the right of the transcript pins the to-do list and the subagents under both counts, stays when the transcript scrolls, and stays closed once the person closes it", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await widen(page);
    await openParts(page, conversation);
    expect(await viewWidth(page), "the view is 768 px wide or more").toBeGreaterThanOrEqual(768);
    const pane = partsView(page).getByTestId("agent-activity-pane");
    const { current, done, total } = planCounts(PARTS_PLAN);
    const running = conversation.severalRunning.subagents;
    const header = pane.getByTestId("agent-activity-header");
    await expect(header.getByRole("heading")).toHaveText("Activity");
    await expect(header).toContainText(`${done}/${total} done · ${running.length} running`);

    const entries = pane.getByTestId("agent-activity-todo").locator("[data-status]");
    await expect
      .poll(() => entries.evaluateAll((all) => all.map((entry) => entry.dataset.status)))
      .toEqual(pinnedOrder(PARTS_PLAN));
    for (const entry of PARTS_PLAN.entries) {
      const item = entries.filter({ hasText: entry.content });
      await expect.soft(item).toContainText(phrase(ENTRY_WORDS[entry.status]));
    }

    const pinned = pane.getByTestId("agent-pinned-subagent");
    await expect
      .poll(() => pinned.evaluateAll((all) => all.map((row) => row.dataset.subagentId)))
      .toEqual(running.map((child) => child.id));
    for (const child of running) {
      const row = pinned.and(pane.locator(`[data-subagent-id="${child.id}"]`));
      await expect.soft(row).toContainText(child.title);
      await expect.soft(row).toContainText(phrase(SUBAGENT_WORDS.running));
      await expect.soft(row).toContainText(child.activity ?? "");
      const tools = child.toolCount ?? 0;
      await expect.soft(row).toContainText(`${tools} ${tools === 1 ? "tool call" : "tool calls"}`);
      await expect.soft(row).toContainText(/\d+m \d{2}s/);
    }

    const update = callOf(page, PLAN_CALL_ID);
    await partsView(page)
      .getByTestId("agent-thread")
      .evaluate((thread) => thread.scrollTo(0, thread.scrollHeight));
    await expect(update).not.toBeInViewport();
    await expect(pane.getByTestId("agent-activity-header")).toBeInViewport({ ratio: 1 });

    await pane.getByRole("button", { name: "Close the activity pane" }).click();
    await expect(pane).toHaveCount(0);
    const todoPill = partsView(page).getByTestId("agent-todo-pill");
    await expect(todoPill).toHaveText(`${done}/${total} done · ${current}`);
    await expect(partsView(page).getByTestId("agent-subagents-pill")).toHaveText(
      `${running.length} subagents · ${running.length} running`
    );
    await todoPill.getByRole("button").click();
    const list = page.getByRole("dialog", { name: "To-do" });
    await expect(list).toContainText(current);
    await page.keyboard.press("Escape");
    await expect(list).toHaveCount(0);

    await page.reload();
    await expectPartsDrawn(page, conversation);
    await expect(todoPill).toBeVisible();
    await expect(pane).toHaveCount(0);
    await partsView(page).getByRole("button", { name: "Open the activity pane" }).click();
    await expect(pane).toBeVisible();
    await expect(todoPill).toHaveCount(0);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a replay of about fifty calls drawn in a wide view, then the subagents' frame
// published live.
test("once subagents finish, the pane folds them under Finished N below those still running, and their rows in the transcript say done", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await widen(page);
    await openParts(page, conversation);
    const pane = partsView(page).getByTestId("agent-activity-pane");
    await publishAgentStreamFrame(PARTS_SESSION_ID, { ...conversation.oneRunning });
    const subagents = conversation.oneRunning.subagents;
    const finished = subagents.filter((child) => child.state !== "running");
    const still = subagents.filter((child) => child.state === "running");
    await expect(pane.getByTestId("agent-activity-header")).toContainText(
      `${still.length} running`
    );
    const fold = pane.getByTestId("agent-pinned-finished-toggle");
    await expect(fold).toHaveText(`Finished ${finished.length}`);
    const pinned = pane.getByTestId("agent-pinned-subagent");
    await expect
      .poll(() =>
        pinned.evaluateAll((all) =>
          all.filter((row) => row.checkVisibility()).map((row) => row.dataset.subagentId)
        )
      )
      .toEqual(still.map((child) => child.id));
    await fold.click();
    for (const child of finished) {
      const row = pinned.and(pane.locator(`[data-subagent-id="${child.id}"]`));
      await expect.soft(row).toBeVisible();
      await expect.soft(row).toContainText(phrase(SUBAGENT_WORDS.completed));
      await expect
        .soft(callOf(page, child.toolCallId).locator(`[data-subagent-id="${child.id}"]`))
        .toContainText(phrase(SUBAGENT_WORDS.completed));
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a replay of about fifty calls drawn, a subagent's page opened twice and left.
test("a subagent's row opens its own read-only page over the transcript, and Escape or its way back returns to the row that opened it", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await widen(page);
    await openParts(page, conversation);
    const child = conversation.severalRunning.subagents.find((each) => each.id === "ChronicPerch");
    if (child === undefined) throw new Error("the fixture holds no ChronicPerch");
    const row = callOf(page, TASK_CALL_ID)
      .locator(`[data-subagent-id="${child.id}"]`)
      .getByRole("link");
    await row.click();

    const opened = partsView(page).getByTestId("agent-subagent-page");
    await expect(opened).toHaveAccessibleName(`Subagent ${child.title}`);
    await expect(opened.getByTestId("agent-subagent-crumbs")).toContainText(child.title);
    await expect(opened.getByTestId("agent-subagent-crumbs")).toContainText(child.agent ?? "");
    await expect(opened).toContainText("Report the date");
    await expect(opened.getByTestId("agent-subagent-transcript")).toContainText(
      "Thu Dec 18 08:47:01 UTC 2026"
    );
    await expect(partsView(page).getByTestId("agent-composer")).toBeHidden();
    await expect(partsView(page).getByTestId("agent-subagent-read-only")).toHaveText(
      `Read-only: ${child.title}'s own session`
    );
    await page.keyboard.press("Escape");
    await expect(opened).toHaveCount(0);
    await expect(row).toBeFocused();
    await expect(partsView(page).getByTestId("agent-composer")).toBeVisible();

    const pinned = partsView(page)
      .getByTestId("agent-activity-pane")
      .locator(`[data-subagent-id="${child.id}"]`)
      .getByRole("link");
    await pinned.click();
    await expect(opened).toBeVisible();
    await opened.getByTestId("agent-subagent-back").click();
    await expect(opened).toHaveCount(0);
    await expect(pinned).toBeFocused();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a replay of about fifty calls drawn at a phone's width, then a subagent's page.
test("on a phone a subagent page's way back cuts a long parent title to the view's width and names it whole @phone-only", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const title =
    `Parts ${"of a session titled by the first line of a long prompt ".repeat(30)}`.trim();
  await setLiveSessions(
    PARTS_SESSIONS.map((session) =>
      session.session_id === PARTS_SESSION_ID ? { ...session, title } : session
    )
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openParts(page, conversation);
    await callOf(page, TASK_CALL_ID)
      .locator('[data-subagent-id="ChronicPerch"]')
      .getByRole("link")
      .click();
    const opened = partsView(page).getByTestId("agent-subagent-page");
    await expect(opened.getByTestId("agent-subagent-back")).toHaveAccessibleName(
      `Back to ${title}`
    );
    const crumbs = opened.getByTestId("agent-subagent-crumbs");
    await expect(crumbs).toContainText(title.slice(0, 20));
    expect(
      await crumbs.evaluate((row) => row.scrollWidth - row.clientWidth),
      "the crumb row runs past its own width"
    ).toBeLessThanOrEqual(0);
  } finally {
    await context.close();
  }
});

// Playwright drives no find bar, and `window.find` fires no `beforematch` (`Editor::FindString`
// in Blink's `editor.cc`), so the row fires the event find fires at the hidden box.
// SLOW(>=2s): a replay of about fifty calls drawn, then the event find fires.
test("a folded run's member is hidden until found, and the beforematch the browser's find fires at it opens the whole run", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openParts(page, conversation);
    const runLine = partsView(page)
      .locator(`[data-message-id="${RUN_MESSAGE_ID}"]`)
      .getByTestId("agent-tool-group-toggle");
    await expect(runLine).toHaveAttribute("aria-expanded", "false");
    const [, second] = RUN_CALL_IDS;
    await expect(callOf(page, second)).toBeHidden();
    const box = partsView(page).locator(
      `[hidden="until-found"]:has([data-tool-call-id="${second}"])`
    );
    await expect(box).toHaveCount(1);
    await expect(box).toHaveCSS("content-visibility", "hidden");
    await expect(box).toContainText(RUN_CHILDREN[1].title);
    await box.dispatchEvent("beforematch");
    await expect(runLine).toHaveAttribute("aria-expanded", "true");
    for (const id of RUN_CALL_IDS) await expect(callOf(page, id)).toBeVisible();
  } finally {
    await context.close();
  }
});

async function viewAt(page: Page, width: number): Promise<void> {
  const viewport = page.viewportSize();
  if (viewport === null) throw new Error("the page has no viewport to size");
  let outer = viewport.width;
  for (let step = 0; step < 3; step += 1) {
    const drawn = await settledValue(`the view's width in a ${outer} px viewport`, () =>
      viewWidth(page)
    );
    if (drawn === width) return;
    outer = Math.round(outer + width - drawn);
    await page.setViewportSize({ height: viewport.height, width: outer });
  }
  await expect.poll(() => viewWidth(page), { message: `the view is ${width} px wide` }).toBe(width);
}

// SLOW(>=2s): a replay of about fifty calls drawn in a wide view, a long to-do list published
// live, then the viewport sized twice to set the view's width.
test("the activity pane's header stays in view while a list longer than the pane scrolls to its end, and the pane stands from a view 768 px wide, the pills one pixel under it", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await widen(page);
    await openParts(page, conversation);
    const pane = partsView(page).getByTestId("agent-activity-pane");
    const entries = Array.from({ length: 40 }, (_, index) => ({
      content: `Check part ${index + 1} of the report`,
      status: index === 0 ? ("in_progress" as const) : ("pending" as const),
    }));
    await publishAgentStreamFrame(PARTS_SESSION_ID, {
      kind: "plan",
      plan: { entries },
      seq: 10_000,
      v: 1,
    });
    const todo = pane.getByTestId("agent-activity-todo");
    const last = todo.getByText(`Check part ${entries.length} of the report`, { exact: true });
    await expect(last).toBeAttached();
    const body = pane.getByTestId("agent-activity-body");
    expect(
      await body.evaluate((box) => box.scrollHeight > box.clientHeight),
      "the to-do list runs past the pane's height"
    ).toBe(true);
    await body.evaluate((box) => box.scrollTo(0, box.scrollHeight));
    await expect.poll(() => body.evaluate((box) => box.scrollTop)).toBeGreaterThan(0);
    await expect(last).toBeInViewport();
    await expect(pane.getByTestId("agent-activity-header")).toBeInViewport({ ratio: 1 });

    await viewAt(page, 768);
    await expect(pane).toBeVisible();
    await expect(partsView(page).getByTestId("agent-activity-pills")).toHaveCount(0);
    await viewAt(page, 767);
    await expect(pane).toHaveCount(0);
    await expect(partsView(page).getByTestId("agent-todo-pill")).toBeVisible();
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the split view opened, its line dragged, and a replay of about fifty calls drawn in
// the narrow pane.
test("in a 390 px pane of a split view the pills stand in the pane's place, the to-do pill reads N/M done alone, and a pill's list opens as a sheet", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openPartsPane(page);
    await expectPartsDrawn(page, conversation);
    await expectPillsAndSheet(page);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a replay of about fifty calls drawn at a phone's width.
test("on a phone the to-do pill reads N/M done alone and a pill's list opens as a sheet @phone-only", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openParts(page, conversation);
    await expectPillsAndSheet(page);
  } finally {
    await context.close();
  }
});

async function expectPillsAndSheet(page: Page): Promise<void> {
  expect(await viewWidth(page), "the view is narrower than 768 px").toBeLessThan(768);
  const { current, done, total } = planCounts(PARTS_PLAN);
  await expect(partsView(page).getByTestId("agent-activity-pane")).toHaveCount(0);
  const pill = partsView(page).getByTestId("agent-todo-pill");
  await expect(pill).toHaveText(`${done}/${total} done`);
  const press = pill.getByRole("button");
  await press.click();
  const sheet = page.getByTestId("agent-activity-sheet");
  await expect(sheet).toHaveAccessibleName("To-do");
  await expect(sheet).toContainText(current);
  await page.keyboard.press("Escape");
  await expect(sheet).toHaveCount(0);
  await expect(press).toBeFocused();
}

const PARTS_VIEW = `[data-testid="agent-live-view"][data-session-id="${PARTS_SESSION_ID}"]`;

const BESIDE_THE_VIEW = {
  Navigation: BESIDE_THE_PAGE.Navigation,
  "Open agents": '[data-testid="open-agents-column"]',
  "the Open agents rail": '[data-testid="open-agents-rail"]',
} as const;

const NOT_ON_THE_LIVE_ROUTE = {
  Details: "aside[data-details]",
  "the margin": BESIDE_THE_PAGE["the margin"],
  "the margin's rail": BESIDE_THE_PAGE["the margin's rail"],
} as const;

const TRANSCRIPT_BESIDE_PANE_PX = 768 - 320 - 16;

async function drawnOnTheLiveRoute(page: Page, cell: string): Promise<string[]> {
  const drawn = await settledValue(`${cell}: Details and the margin`, () =>
    page.evaluate(
      (boxes) =>
        Object.entries(boxes)
          .filter(([, selector]) =>
            [...document.querySelectorAll(selector)].some((element) => {
              const box = element.getBoundingClientRect();
              return box.width >= 1 && box.height >= 1;
            })
          )
          .map(([name]) => name),
      NOT_ON_THE_LIVE_ROUTE
    )
  );
  return drawn.map((name) => `${cell}: ${name} is drawn on the live route`);
}

async function paneProblems(page: Page, cell: string, needs: readonly string[]): Promise<string[]> {
  await expect
    .poll(() => viewWidth(page), { message: `${cell}: the view is 768 px wide or more` })
    .toBeGreaterThanOrEqual(768);
  await expect(partsView(page).getByTestId("agent-activity-pane")).toBeVisible();
  const problems = await columnProblems(
    page,
    cell,
    {
      beside: {
        ...BESIDE_THE_VIEW,
        "the machine label": `${PARTS_VIEW} [data-testid="agent-footer-machine"]`,
      },
      column: "#main-content",
      float: `${PARTS_VIEW} [data-testid="agent-activity-pane"]`,
    },
    [...needs, "the machine label"]
  );
  const [pane = 0, transcript = 0] = await settledValue(
    `${cell}: the pane's and the transcript's widths`,
    () =>
      partsView(page).evaluate((view) =>
        ["agent-activity-pane", "agent-thread"].map((testId) =>
          Math.round(
            view.querySelector(`[data-testid="${testId}"]`)?.getBoundingClientRect().width ?? 0
          )
        )
      )
  );
  if (Math.abs(pane - 320) > 1) problems.push(`${cell}: the pane is ${pane}px wide, not 320px`);
  if (transcript < TRANSCRIPT_BESIDE_PANE_PX) {
    problems.push(
      `${cell}: the transcript beside the pane is ${transcript}px wide, under ${TRANSCRIPT_BESIDE_PANE_PX}px`
    );
  }
  return [...problems, ...(await drawnOnTheLiveRoute(page, cell))];
}

async function sheetProblems(page: Page, cell: string): Promise<string[]> {
  await expect
    .poll(() => viewWidth(page), { message: `${cell}: the view is narrower than 768 px` })
    .toBeLessThan(768);
  await expect(
    partsView(page).getByTestId("agent-activity-pane"),
    `${cell}: a view narrower than 768 px draws no pane`
  ).toHaveCount(0);
  await partsView(page).getByTestId("agent-todo-pill").getByRole("button").click();
  const sheet = page.getByTestId("agent-activity-sheet");
  await expect(sheet).toBeVisible();
  const placed = await sheet.evaluate((box) => {
    const drawn = box.getBoundingClientRect();
    const { clientHeight, clientWidth } = document.documentElement;
    return {
      bottom: drawn.bottom,
      left: drawn.left,
      right: drawn.right,
      window: { height: clientHeight, width: clientWidth },
    };
  });
  const acrossTheFoot =
    Math.abs(placed.left) <= 0.5 &&
    Math.abs(placed.right - placed.window.width) <= 0.5 &&
    Math.abs(placed.bottom - placed.window.height) <= 0.5;
  await page.keyboard.press("Escape");
  await expect(sheet).toHaveCount(0);
  return [
    ...(acrossTheFoot
      ? []
      : [`${cell}: the sheet stands at ${JSON.stringify(placed)}, not across the window's foot`]),
    ...(await drawnOnTheLiveRoute(page, cell)),
  ];
}

// SLOW(>=2s): a replay of about fifty calls drawn, then read in four layouts, with the pane closed
// and opened again and the Open agents column dragged, reset and collapsed.
test("the activity pane and the to-do pill's popover stand inside the page's column, clear of the Navigation and the Open agents column or its rail, and its sheet across the window's foot, at 1440 and 1280 px", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize({ height: 900, width: 1_440 });
    await openParts(page, conversation);
    const pane = partsView(page).getByTestId("agent-activity-pane");
    const openAgents = page.getByTestId("open-agents-column");
    const problems: string[] = [];

    const wide = "1440x900, Open agents at 240px";
    problems.push(...(await paneProblems(page, wide, ["Navigation", "Open agents"])));
    await pane.getByRole("button", { name: "Close the activity pane" }).click();
    await partsView(page).getByTestId("agent-todo-pill").getByRole("button").click();
    const popover = page.getByRole("dialog", { name: "To-do" });
    await expect(popover).toBeVisible();
    problems.push(
      ...(await columnProblems(
        page,
        `${wide}, pane closed`,
        {
          beside: BESIDE_THE_VIEW,
          column: "#main-content",
          float: '[role="dialog"][aria-label="To-do"]',
        },
        ["Navigation", "Open agents"]
      ))
    );
    await page.keyboard.press("Escape");
    await expect(popover).toHaveCount(0);
    await partsView(page).getByRole("button", { name: "Open the activity pane" }).click();
    await expect(pane).toBeVisible();

    const handle = openAgents.getByRole("separator", { name: "Resize open agents" });
    const start = await centerOf(handle);
    await dragPointer(page, handle, { x: start.x - 300, y: start.y });
    await expect.poll(async () => (await openAgents.boundingBox())?.width).toBe(480);
    problems.push(...(await sheetProblems(page, "1440x900, Open agents at 480px")));

    await handle.dblclick();
    await expect.poll(async () => (await openAgents.boundingBox())?.width).toBe(240);
    await resizeTo(page, { height: 900, width: 1_280 });
    problems.push(...(await sheetProblems(page, "1280x900, Open agents at 240px")));

    await openAgents.getByRole("button", { exact: true, name: "Collapse open agents" }).click();
    await expect(page.getByTestId("open-agents-rail")).toBeVisible();
    problems.push(
      ...(await paneProblems(page, "1280x900, Open agents collapsed", [
        "Navigation",
        "the Open agents rail",
      ]))
    );
    expect(problems).toEqual([]);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three axe scans of a drawn replay of about fifty calls beside the activity pane,
// with a run of calls opened: in each state of its last turn, then with a subagent's page open.
test("the parts view with its activity pane has no axe finding in light or dark, while the last turn runs, once it has ended, and on a subagent's page", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await widen(page);
    await openParts(page, conversation);
    await expect(partsView(page).getByTestId("agent-activity-pane")).toBeVisible();
    await partsView(page)
      .locator(`[data-message-id="${RUN_MESSAGE_ID}"]`)
      .getByTestId("agent-tool-group-toggle")
      .click();
    await expectNoAxeFinding(page, "while the last turn runs");
    await publishAgentStreamFrame(PARTS_SESSION_ID, { ...conversation.oneRunning });
    for (const frame of conversation.ending)
      await publishAgentStreamFrame(PARTS_SESSION_ID, { ...frame });
    await expect(partsView(page).locator('[data-message-id="u3"]')).toBeVisible();
    await expectNoAxeFinding(page, "once the last turn has ended");
    await callOf(page, TASK_CALL_ID)
      .locator('[data-subagent-id="ChronicPerch"]')
      .getByRole("link")
      .click();
    await expect(partsView(page).getByTestId("agent-subagent-transcript")).toBeVisible();
    await expectNoAxeFinding(page, "with a subagent's page open");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the split view opened, its line dragged, and four axe scans of the narrow pane.
test("the parts view in a 390 px pane of a split view has no axe finding in light or dark, with a pill's sheet shut and open", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openPartsPane(page);
    await expectPartsDrawn(page, conversation);
    await expectNoAxeFinding(page, "in a 390 px pane");
    await partsView(page).getByTestId("agent-subagents-pill").getByRole("button").click();
    await expect(page.getByTestId("agent-activity-sheet")).toBeVisible();
    await expectNoAxeFinding(page, "in a 390 px pane with the subagents' sheet open");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two axe scans of a drawn replay of about fifty calls at a phone's width.
test("the parts view on a phone has no axe finding in light or dark @phone-only", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openParts(page, conversation);
    await expectNoAxeFinding(page, "on a phone");
  } finally {
    await context.close();
  }
});
