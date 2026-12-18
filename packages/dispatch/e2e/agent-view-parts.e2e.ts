/** The live view's parts page: one session's conversation that holds a call of each kind in each
 *  status, the to-do list in each entry status, the subagents a call starts, and every other part
 *  a session draws (`e2e/agent-view-parts.frames.ts`), streamed to the session's live view and
 *  read as DOM and accessibility facts, through the hooks `e2e/agent-view-parts.ts` names.
 *
 *  No assertion reads prose but the words this file names: the status words below, and the pinned
 *  bar's "Current: X · N left", "N of M done" and "N subagents running". The visual half of the
 *  page is the parts rows of `e2e/visual.e2e.ts`.
 *
 *  The last row is the older viewer's: a replay that carries a `plan` frame, a kind such a viewer
 *  does not read, leaves no line that says turns may be missing. It guards against a regression
 *  and is no control: today's viewer already draws no such line, since a frame it cannot read only
 *  hides the host order of the records around it (`recordCoverage` in
 *  `web/src/features/agent-view/agent-history.ts`), and each line a replay opens closes on the
 *  turns the next read overlaps. The rule that keeps those frames from such a viewer is the
 *  publishers': a replay carries `plan` and `subagents` only when its request names them.
 *
 *  @stack real the parts reach the view as a session's replay and live frames through the relay,
 *  and the `!` report is drawn over the Dispatch message the server stored */
import AxeBuilder from "@axe-core/playwright";
import type {
  AgentStreamFrame,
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
  replayOf,
  seedParts,
  viewWidth,
} from "./agent-view-parts";
import {
  CLAUDE_TASK_CALL_ID,
  MESSAGE_IDS,
  OLDER_VIEWER_SESSION_ID,
  PARTS_CALLS,
  PARTS_PLAN,
  PARTS_SESSION_ID,
  type PartsCall,
  type PartsConversation,
  PLAN_CALL_ID,
  partsConversation,
  SHELL_LINE,
  SHELL_REPORT,
  TASK_CALL_ID,
} from "./agent-view-parts.frames";
import { setLiveSessions } from "./agents";
import {
  createAgentMessage,
  publishAgentStreamFrame,
  rebuildThroughResubscribe,
  replyToMessageDelivery,
} from "./api";
import { AXE_TAGS } from "./axe-tags";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

/** The words a call's header shows for each status. */
const CALL_WORDS: Record<AgentStreamToolStatus, string> = {
  completed: "completed",
  failed: "failed",
  in_progress: "in progress",
  incomplete: "incomplete",
  pending: "pending",
};

/** The words the to-do list shows for each entry status. */
const ENTRY_WORDS: Record<AgentStreamPlanStatus, string> = {
  abandoned: "abandoned",
  blocked: "blocked",
  completed: "completed",
  in_progress: "in progress",
  pending: "pending",
};

/** The words a subagent's task card and the bar show for each state. */
const SUBAGENT_WORDS: Record<AgentStreamSubagentState, string> = {
  completed: "completed",
  failed: "failed",
  incomplete: "incomplete",
  pending: "pending",
  running: "running",
};

/** `words` as a whole phrase in any case and spacing: "completed" does not match "incomplete". */
function phrase(words: string): RegExp {
  return new RegExp(`(?<![\\p{L}\\p{N}])${words.split(" ").join("\\s+")}(?![\\p{L}\\p{N}])`, "iu");
}

/** What the pinned plan counts: the entries left out of the count are the abandoned ones, and
 *  the entries left are those counted and not completed. */
function planCounts(plan: AgentStreamPlan) {
  const counted = plan.entries.filter((entry) => entry.status !== "abandoned");
  const done = counted.filter((entry) => entry.status === "completed").length;
  const current = plan.entries.find((entry) => entry.status === "in_progress");
  if (current === undefined) throw new Error("the plan holds no entry in progress");
  return { current: current.content, done, left: counted.length - done, total: counted.length };
}

/** A line of a call's arguments that only their raw JSON holds: its first member, as the
 *  publisher's pretty JSON writes it. */
function rawLine(call: PartsCall): string {
  const line = call.argsText.split("\n")[1];
  if (line === undefined) throw new Error(`${call.id} has no member in its arguments`);
  return line.trim().replace(/,$/, "");
}

/** Seeds the parts session as `seedParts` does, with the person's `!` message stored on Dispatch
 *  and answered by the session's report, as a session answers every message it is sent
 *  (`e2e/agent-shell-command.e2e.ts`), so the view can draw the report as the person's command. */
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

/** Each call whose header does not show `statusOf(call)` in its words, shows another status's
 *  words, or holds a live region, named with what its header reads. */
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
    PARTS_CALLS.map((call) => call.id)
  );
  return PARTS_CALLS.flatMap((call, index) => {
    const { live, text } = read[index] ?? { live: false, text: null };
    if (text === null) return [`${call.id}: no header`];
    const status = statusOf(call);
    const others = (Object.keys(CALL_WORDS) as AgentStreamToolStatus[]).filter(
      (other) => other !== status && phrase(CALL_WORDS[other]).test(text)
    );
    const off = [
      ...(phrase(CALL_WORDS[status]).test(text) ? [] : [`not "${CALL_WORDS[status]}"`]),
      ...others.map((other) => `also "${CALL_WORDS[other]}"`),
      ...(live ? ["a live region"] : []),
    ];
    return off.length === 0 ? [] : [`${call.id} (${off.join(", ")}): ${JSON.stringify(text)}`];
  });
}

/** The raw argument lines the parts view shows now, each with its call. */
async function rawShown(page: Page): Promise<string[]> {
  const text = await partsView(page).evaluate((view) => (view as HTMLElement).innerText);
  return PARTS_CALLS.filter((call) => text.includes(rawLine(call))).map(
    (call) => `${call.id}: ${rawLine(call)}`
  );
}

/** Opens every call's header that is shut, as a reader does, but never a call's raw toggle: the
 *  header where it is the disclosure itself, or else each shut disclosure inside it that is not
 *  named raw. */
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

/** No serious or other axe finding, at WCAG 2.0 and 2.1 A and AA, in the parts session's view,
 *  in light and in dark. */
async function expectNoAxeFinding(page: Page, what: string): Promise<void> {
  // As `e2e/accessibility.e2e.ts` says: the colour ease would put a scan inside a transition.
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
    ).toHaveCount(PARTS_CALLS.length);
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

    // The person's later message, and the turn frame that says no turn runs: each call of the
    // last turn that has no result is now incomplete.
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

// SLOW(>=2s): a replay of about fifty calls drawn, read at the top of its thread and at its foot.
test("the to-do list draws as a card in its turn, and the current plan stays pinned as Current: X · N left when that turn scrolls away", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    // At the projects' 1280 px the page's navigation leaves the view under 768 px, where the bar
    // reads "N of M done"; the wide form needs a wider window.
    const viewport = page.viewportSize();
    if (viewport === null) throw new Error("the page has no viewport to widen");
    await page.setViewportSize({ height: viewport.height, width: 1_600 });
    await openParts(page, conversation);
    const card = partsView(page)
      .locator(`[data-message-id="${MESSAGE_IDS.completed}"]`)
      .locator(`[data-tool-call-id="${PLAN_CALL_ID}"]`);
    await expect(card).toHaveCount(1);
    for (const entry of PARTS_PLAN.entries) {
      // The innermost item that holds the entry's words, so a phase's item around its entries is
      // never read as one of them.
      const item = card.getByRole("listitem").filter({ hasText: entry.content }).last();
      await expect.soft(item, `the to-do card's item for "${entry.content}"`).toHaveCount(1);
      await expect.soft(item).toContainText(phrase(ENTRY_WORDS[entry.status]));
      if (entry.blocker !== undefined) await expect.soft(item).toContainText(entry.blocker);
    }
    const plan = PARTS_CALLS.find((call) => call.id === PLAN_CALL_ID);
    if (plan === undefined) throw new Error("the fixture holds no plan call");
    await expect(card).not.toContainText(rawLine(plan));

    expect(await viewWidth(page), "the view is 768 px wide or more").toBeGreaterThanOrEqual(768);
    const { current, left } = planCounts(PARTS_PLAN);
    const pinned = partsView(page).getByTestId("agent-pinned-plan");
    await expect(pinned).toContainText(`Current: ${current} · ${left} left`);
    await partsView(page)
      .getByTestId("agent-thread")
      .evaluate((thread) => thread.scrollTo(0, thread.scrollHeight));
    await expect(card).not.toBeInViewport();
    await expect(pinned).toBeInViewport({ ratio: 1 });
    await expect(pinned).toContainText(`Current: ${current} · ${left} left`);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the split view opened, its line dragged, and a replay of about fifty calls drawn in
// the narrow pane.
test("in a 390 px pane of a split view the pinned plan reads N of M done", async ({ browser }) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openPartsPane(page);
    await expectPartsDrawn(page, conversation);
    const { current, done, total } = planCounts(PARTS_PLAN);
    const pinned = partsView(page).getByTestId("agent-pinned-plan");
    await expect(pinned).toContainText(`${done} of ${total} done`);
    await expect(pinned).not.toContainText("Current:");
    await expect(pinned).not.toContainText(current);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a replay of about fifty calls drawn at a phone's width.
test("on a phone the pinned plan reads N of M done @phone-only", async ({ browser }) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openParts(page, conversation);
    expect(await viewWidth(page), "the view is narrower than 768 px").toBeLessThan(768);
    const { current, done, total } = planCounts(PARTS_PLAN);
    const pinned = partsView(page).getByTestId("agent-pinned-plan");
    await expect(pinned).toContainText(`${done} of ${total} done`);
    await expect(pinned).not.toContainText("Current:");
    await expect(pinned).not.toContainText(current);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): a replay of about fifty calls drawn, then the subagents' frame published live.
test("the bar shows several running subagents as N subagents running and one by its title, state and activity, and each subagent has its own task card under the call that started it", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openParts(page, conversation);
    const bar = partsView(page).getByTestId("agent-pinned-subagents");
    const running = conversation.severalRunning.subagents.filter(
      (child) => child.state === "running"
    );
    await expect(bar).toContainText(`${running.length} subagents running`);

    await publishAgentStreamFrame(PARTS_SESSION_ID, { ...conversation.oneRunning });
    const [only, ...more] = conversation.oneRunning.subagents.filter(
      (child) => child.state === "running"
    );
    if (only === undefined || more.length > 0) {
      throw new Error("the fixture's frame of one running subagent runs other than one");
    }
    await expect(bar).toContainText(only.title);
    await expect(bar).toContainText(phrase(SUBAGENT_WORDS.running));
    await expect(bar).toContainText(only.activity ?? "");
    await expect(bar).not.toContainText(/\d+ subagents running/);

    await expect(callOf(page, TASK_CALL_ID)).toHaveCount(1);
    await expect(callOf(page, CLAUDE_TASK_CALL_ID)).toHaveCount(1);
    const thread = partsView(page).getByTestId("agent-thread");
    for (const child of conversation.oneRunning.subagents) {
      const card = callOf(page, child.toolCallId).locator(`[data-subagent-id="${child.id}"]`);
      await expect.soft(card, `${child.id}: its task card under its call`).toHaveCount(1);
      await expect
        .soft(thread.locator(`[data-subagent-id="${child.id}"]`), `${child.id}: one card`)
        .toHaveCount(1);
      await expect.soft(card).toContainText(child.title);
      await expect.soft(card).toContainText(phrase(SUBAGENT_WORDS[child.state]));
    }
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): two axe scans of a drawn replay of about fifty calls, in each state of its last turn.
test("the parts view has no axe finding in light or dark, while the last turn runs and once it has ended", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openParts(page, conversation);
    await expectNoAxeFinding(page, "while the last turn runs");
    await publishAgentStreamFrame(PARTS_SESSION_ID, { ...conversation.oneRunning });
    for (const frame of conversation.ending)
      await publishAgentStreamFrame(PARTS_SESSION_ID, { ...frame });
    await expect(partsView(page).locator('[data-message-id="u3"]')).toBeVisible();
    await expectNoAxeFinding(page, "once the last turn has ended");
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): the split view opened, its line dragged, and two axe scans of the narrow pane.
test("the parts view in a 390 px pane of a split view has no axe finding in light or dark", async ({
  browser,
}) => {
  const conversation = await seedWithShell("several");
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await openPartsPane(page);
    await expectPartsDrawn(page, conversation);
    await expectNoAxeFinding(page, "in a 390 px pane");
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

/** A turn of the older viewer's session. */
function olderTurn(index: number): AgentStreamFrame {
  return {
    kind: "message",
    message: {
      at: 1_000 + index * 100,
      id: `older-${index}`,
      parts: [{ text: `Turn ${index} of the session.`, type: "text" }],
      role: index % 2 === 0 ? "user" : "assistant",
      streaming: false,
    },
    seq: index + 2,
    v: 1,
  };
}

// SLOW(>=2s): a replay drawn, then a second replay through a dropped and renewed subscription.
test("a replay that carries a plan frame leaves no line that says turns may be missing", async ({
  browser,
}) => {
  await setLiveSessions([{ session_id: OLDER_VIEWER_SESSION_ID, title: "Older viewer" }]);
  const conversation = partsConversation(Date.now());
  // The state frames' tail a publisher writes after the cut, with the session's to-do list in it.
  const tail = (seq: number): AgentStreamFrame[] => [
    { kind: "turn", running: true, seq, stoppable: true, turnId: "older-turn", v: 1 },
    { ...conversation.plan, seq: seq + 1 },
  ];
  const turns = (from: number, to: number) =>
    Array.from({ length: to - from }, (_, offset) => olderTurn(from + offset));
  await publishAgentStreamFrame(
    OLDER_VIEWER_SESSION_ID,
    { ...replayOf(OLDER_VIEWER_SESSION_ID, [...turns(0, 5), ...tail(100)]), earlier: null },
    "replay"
  );
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.goto(`/agents/${OLDER_VIEWER_SESSION_ID}/live`);
    const thread = page
      .locator(`[data-testid="agent-live-view"][data-session-id="${OLDER_VIEWER_SESSION_ID}"]`)
      .getByTestId("agent-thread");
    const rows = thread.locator("[data-message-id]");
    const ids = () =>
      rows.evaluateAll((elements) => elements.map((row) => row.getAttribute("data-message-id")));
    const idsOf = (from: number, to: number) =>
      Array.from({ length: to - from }, (_, offset) => `older-${from + offset}`);
    await expect.poll(ids).toEqual(idsOf(0, 5));
    await publishAgentStreamFrame(OLDER_VIEWER_SESSION_ID, { ...olderTurn(5) });
    await publishAgentStreamFrame(OLDER_VIEWER_SESSION_ID, { ...olderTurn(6) });
    await expect.poll(ids).toEqual(idsOf(0, 7));

    // The session's replay now keeps its newest five turns, after a cursor before them.
    await rebuildThroughResubscribe(OLDER_VIEWER_SESSION_ID, {
      ...replayOf(OLDER_VIEWER_SESSION_ID, [...turns(3, 8), ...tail(200)]),
      earlier: "before older-3",
    });
    await expect(thread.getByText("Turn 7 of the session.", { exact: true })).toBeVisible();
    await expect.poll(ids).toEqual(idsOf(0, 8));
    await expect(thread.getByTestId("agent-history-gap")).toHaveCount(0);
  } finally {
    await context.close();
  }
});
