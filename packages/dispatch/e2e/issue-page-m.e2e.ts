/** @stack real
 *  the history reads the issue's event log and its live stream, the people rows read the fake
 *  listener's subscriptions and the issue's role holders, and every row signs in for real with
 *  the new page turned on, by that login's stored preference or by the issue's own address */

import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { HANDOFF_BODIES_MAX_IDS, type LegionRole } from "@legion/contracts";

import type { DispatchEvent, IssueAskThreadRow } from "../web/src/api/types";
import { conversationItemId, pinnedItemMarker } from "../web/src/features/issue/pins";
import { KEY_REPORTS } from "../web/src/features/issue-page/page-structure";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  DELIVERY_STATE_WORDS,
  NODE_REFERENCES_WORDS,
  NODE_TYPE_NAMES,
  PHASE_WORDS,
  sentenceCase,
} from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { PAGE_SIZE, showMoreName } from "../web/src/features/issue-page/show-more-fixture";
import { ENTRY_CONTROLS } from "../web/src/features/shell/roving";
import {
  agentRow,
  collaboratorRowNameSelector,
  expectCollaboratorsWhileListenerDown,
  getUnsubscribeCalls,
  liveTester,
  newReviewer,
  oldImplementer,
  oldReviewer,
  plannerSession,
  seedCollaboratorsFixture,
  setInterests,
  setListsState,
  setLiveSessions,
  setSessionSendStatus,
} from "./agents";
import {
  answerAsk,
  claimIssue,
  createArtifactAsk,
  createAsk,
  createComment,
  createHandoff,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  createProjectDocument,
  deleteMessage,
  editArtifact,
  editAsk,
  editComment,
  followAsk,
  getAsk,
  getIssue,
  getIssueCoverage,
  getIssueEvents,
  getMyState,
  handAskOn,
  listComments,
  patchIssue,
  putArchitectureSource,
  putIssueRoleHolders,
  putIssueState,
  putStep,
  renameArtifact,
  requestApproval,
  resolveAsk,
  resolveComment,
  reviewArtifact,
  setGatedSteps,
  syncArchitectureSource,
  unfollowAsk,
  uploadIssueFile,
  withOpenedAsk,
} from "./api";
import { coveredPresses, pressFaults, wordsUnder } from "./design-audits";
import { runDispatch } from "./dispatch-cli";
import { documentEditor, holdFirstRequest, indexedBlockAsk, needsYouCards } from "./editor";
import { seedFakeGithub } from "./fake-github-helpers";
import { tabWalk } from "./focus";
import {
  expectStillOnBody,
  expectViewStillOnBody,
  nextFrames,
  scrollOffsets,
  viewPlaces,
} from "./frames";
import { handTo as handCardTo, handOnPerson } from "./hand-on";
import { holdRequests } from "./held-press";
import {
  historyScrollRange,
  historyScrollTop,
  historyViewport,
  scrollHistoryBy,
  scrollHistoryTo,
} from "./history-scroll";
import { backToList, inboxList, inboxPane, inboxRow, selectRow } from "./inbox-pane";
import { focusAfterStaleness } from "./inbox-pane-scroll";
import { COMPACT_VIEWPORT_WIDTH, replyRowId } from "./inbox-threads";
import { seedConversationState } from "./issue-layout-seed";
import { asPlanner, PROJECT } from "./issue-layout-seed-support";
import { requirementText } from "./issue-layout-seed-text";
import {
  closeDetails,
  detailsControl,
  gotoIssue,
  iconRail,
  issuePage,
  issueRead,
  marginShell,
  openDetails,
  phase,
  presetToggle,
} from "./issue-page";
import {
  blockNode,
  DESKTOP,
  expectIssuePageDrawn,
  expectOpeningLanded,
  focusRow,
  focusThePage,
  nodeRow,
  PHONE,
  parentOfRow,
  rowWords,
  tree,
  unfoldEveryBranch,
} from "./issue-page-g";
import {
  countControl,
  detailsRow,
  filesList,
  footReferences,
  liveUpdateTakesTheParentLink,
  openAgentsFollowing,
  openFilesList,
  pinsList,
  propertyGroupHeading,
} from "./issue-page-h";
import { focusedNodeId, focusInside, openEveryDeeperBranch } from "./issue-page-i";
import {
  clearOfBox,
  composer,
  composerTarget,
  seedHistoryTurns,
  sendFromComposer,
} from "./issue-page-l";
import {
  askFacts,
  bandPlaces,
  daemonOf,
  detailsScrollTop,
  detailsViewport,
  drawnInstant,
  expectDashboardDrawn,
  expectHandoffLanded,
  expectShowMoreCounts,
  fieldsPastTheirEntry,
  focusedNodeFacts,
  focusedRowFacts,
  handoffFieldsOf,
  handoffFoldControl,
  handoffLineOf,
  historyDayOf,
  historyDaysNotOpen,
  historyEntries,
  historyHeading,
  historyItem,
  historyNextPage,
  historyPanel,
  historyRuns,
  historyShowMore,
  historyShowMoreState,
  holdBodiesReads,
  isOlderPageRead,
  isReadMarkRead,
  newestHistoryEntry,
  olderPageAnswered,
  primarySpec,
  putPlan,
  putStepExperiment,
  referencesTo,
  rowFacts,
  runValuesUnread,
  seededHistoryEntry,
  showWholeHistory,
  stepRun,
  stepTask,
  taskRuns,
  watchStepsReads,
  whollyInHistoryView,
} from "./issue-page-m";
import { withDetailsShut, withIssuePage } from "./issue-page-option";
import { actionsControl, actionsMenu, approvalChip, viewportAt } from "./issue-page-p";
import { openedRecord, recordEntry, threadsView } from "./issue-page-threads";
import { viewTab } from "./issue-views";
import { answerTo } from "./keyed-writes";
import { seedLegionState } from "./legion-state-seed";
import { commentWithBody } from "./margin-helpers";
import { withoutScrollAnchoring } from "./mermaid-helpers";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { sql } from "./psql";
import { PHONE_LAYOUT_WIDTH } from "./reading-pane";
import { expectIssueReference } from "./reference-surfaces";
import { safariPress } from "./safari-press";
import { setCreatedAt, setEventCreatedAt, sqlLiteral } from "./seed";
import { navigateInApp } from "./sends";
import {
  type Browser,
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Response,
  test,
} from "./test";
import { expectNothingLater, expectQueriesSettled, watchApiRequests, watchLoad } from "./traffic";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

async function reader(browser: Browser, login: string): Promise<BrowserContext> {
  const context = await asUser(browser, login);
  await withIssuePage(context, login);
  return context;
}

async function allEvents(key: string): Promise<DispatchEvent[]> {
  const all: DispatchEvent[] = [];
  let before: number | undefined;
  for (;;) {
    const page = await getIssueEvents(
      key,
      before === undefined ? { limit: 200, order: "desc" } : { before, limit: 200 }
    );
    all.push(...page);
    if (page.length < 200) return all;
    before = page.at(-1)?.seq;
  }
}

async function readHistoryDown(
  page: Page,
  key: string,
  events: number,
  press: (control: Locator) => Promise<void>,
  end: "gone" | "reads"
): Promise<void> {
  const most = Math.ceil(events / PAGE_SIZE) + Math.ceil(events / 200) + 1;
  for (let presses = 0; ; presses += 1) {
    const state = await historyShowMoreState(page);
    if (state === end || state === "gone") return;
    expectShowMoreCounts(state, {
      stopped: `the history drew every entry it read and stopped with an older page of the log unread: ${CONTROL_LABELS.show_more} says 0+`,
      uncounted: `${CONTROL_LABELS.show_more} says no number while entries of the log may be left`,
    });
    if (state === "reading") {
      await expect(
        historyPanel(page).locator('button[aria-busy="true"]'),
        "the log's next page is read for ever"
      ).toHaveCount(0);
      continue;
    }
    expect(presses, `${CONTROL_LABELS.show_more} is still offered past the log's end`).toBeLessThan(
      most
    );
    const drawn = await historyEntries(page).count();
    const answered = state === "reads" ? olderPageAnswered(page, key) : undefined;
    await press(historyShowMore(page));
    await page.mouse.move(0, 0);
    await answered;
    await expect
      .poll(() => historyEntries(page).count(), {
        message: `${CONTROL_LABELS.show_more} drew no entry`,
      })
      .toBeGreaterThan(drawn);
  }
}

const asDaemon = daemonOf("CORE");

const asReviewerAgent = {
  actor: { id: "e2e-history-reviewer", kind: "session" as const },
  as: "agent" as const,
};

const PERSON_IN_DAEMON_THREAD = "A person answers the daemon in its thread.";

async function seedHistoryThreads() {
  const seeded = await seedConversationState();
  const root = await createMessage(
    seeded.key,
    { body: "The daemon moved the planner's claim to its new session." },
    daemonOf(PROJECT)
  );
  const reply = await createMessage(
    seeded.key,
    { body: "The new planner session holds the claim now.", in_reply_to: root.id },
    asPlanner
  );
  const note = await createMessage(
    seeded.key,
    { body: "A note to the issue's people: the plan waits on its review." },
    asPlanner
  );
  const toReviewer = await createMessage(
    seeded.key,
    {
      body: "Reviewer, the plan's second task waits on you.",
      delivery: "btw",
      target: "role:reviewer",
    },
    asPlanner
  );
  const answer = await createMessage(
    seeded.key,
    { body: "Read it: the second task stands.", in_reply_to: toReviewer.id },
    asReviewerAgent
  );
  return {
    ...seeded,
    betweenAgents: { reply: answer.id, root: toReviewer.id },
    daemonThread: { reply: reply.id, root: root.id },
    note: note.id,
  };
}

test("the conversation is the outline and the history is in the panel", async ({ browser }) => {
  test.setTimeout(240_000);
  await phase(browser, seedHistoryThreads, async (page, seeded) => {
    const settling = await watchLoad(page);
    await expectNothingLater(page, settling, async () => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectIssuePageDrawn(page);
    });
    await unfoldEveryBranch(page);
    await openEveryDeeperBranch(page);
    const turns = [
      ...seeded.comments.threads,
      ...seeded.comments.replies,
      seeded.messages.root,
      seeded.messages.reply,
      seeded.messages.replyToReply,
      seeded.daemonMessage,
      seeded.note,
      seeded.betweenAgents.root,
      seeded.betweenAgents.reply,
    ];
    const threadsOnly = [
      seeded.daemonMessage,
      seeded.note,
      seeded.betweenAgents.root,
      seeded.betweenAgents.reply,
    ];
    for (const id of turns.filter((turn) => !threadsOnly.includes(turn))) {
      await expect(nodeRow(page, id), `${id} is not one node of the outline`).toHaveCount(1);
    }
    for (const id of threadsOnly) {
      await expect(
        nodeRow(page, id),
        `${id} is a node of the outline, though Threads draws it`
      ).toHaveCount(0);
    }
    const daemonTurns = [seeded.daemonThread.root, seeded.daemonThread.reply];
    for (const id of daemonTurns) {
      await expect(nodeRow(page, id), `${id} of the daemon's thread is in the outline`).toHaveCount(
        0
      );
    }
    await expect(page.locator("[data-conversation-state], [data-turn]")).toHaveCount(0);
    for (const name of ["Words", "Questions", "Pinned", "Everything"]) {
      await expect(page.getByRole("tab", { exact: true, name })).toHaveCount(0);
      await expect(page.getByRole("radio", { exact: true, name })).toHaveCount(0);
    }
    await openDetails(page);
    await showWholeHistory(page);
    await newestHistoryEntry(page);
    await expect(
      historyPanel(page).locator(`[data-history-entry="thread:${seeded.daemonThread.root}"]`),
      "Details does not draw the daemon's thread in the history"
    ).toHaveCount(1);
    await expect(
      marginShell(page).getByText("Thread 1 opens here.", { exact: false }),
      "Details draws a comment a person took part in, which is the outline's"
    ).toHaveCount(0);

    await editArtifact(seeded.specArtifactId, {
      ops: [{ find: requirementText(1), op: "replace", with: `${requirementText(1)} Saved.` }],
    });
    const asked = await createAsk(
      seeded.key,
      { question: "Is a resolved question left out of the history?" },
      asPlanner
    );
    await resolveAsk(asked.id, { kind: "resolved", reason: "It is." }, asPlanner);

    await gotoIssue(page, `/issues/${seeded.key}/activity`);
    await expect(
      historyPanel(page),
      "/activity does not open the panel at its history"
    ).toBeVisible();
    await newestHistoryEntry(page);
    const events = await allEvents(seeded.key);
    await readHistoryDown(page, seeded.key, events.length, (control) => control.click(), "gone");
    for (const id of turns) {
      await expect(historyItem(page, id), `${id} is drawn in the history too`).toHaveCount(0);
    }

    const seqs = (
      await historyEntries(page).evaluateAll((items) =>
        items.map((item) => Number(item.getAttribute("data-event-seq")))
      )
    ).filter((seq) => seq > 0);
    expect(seqs, "the history is not newest first").toEqual([...seqs].sort((a, b) => b - a));
    const drawn = new Set(seqs);
    const outlined = new Set(turns);
    const newestAnswers = new Map<string, number>();
    for (const event of events) {
      if (event.type === "ask.answered" && event.payload.kind === "question") {
        newestAnswers.set(
          event.payload.id,
          Math.max(newestAnswers.get(event.payload.id) ?? 0, event.seq)
        );
      }
    }
    const ofNodes = events.filter(
      (event) =>
        (event.type === "ask.opened" && event.payload.kind === "question") ||
        (event.type === "ask.answered" &&
          event.payload.kind === "question" &&
          newestAnswers.get(event.payload.id) === event.seq) ||
        ((event.type === "comment.created" || event.type === "message.created") &&
          outlined.has(event.payload.id))
    );
    expect(
      ofNodes.some((event) => event.type === "ask.opened"),
      "the seed recorded no question asked"
    ).toBe(true);
    expect(
      ofNodes.filter((event) => drawn.has(event.seq)).map((event) => event.type),
      "the history draws a question asked, its newest answer or a post of the outline"
    ).toEqual([]);
    for (const type of ["ask.resolved", "result.recorded", "artifact.version"]) {
      const listed = events.filter(
        (event) =>
          event.type === type &&
          (event.type !== "artifact.version" || event.payload.artifact_id === seeded.specArtifactId)
      );
      expect(listed.length, `the seed recorded no ${type}`).toBeGreaterThan(0);
      expect(
        listed.filter((event) => !drawn.has(event.seq)).map((event) => event.seq),
        `the history does not list each ${type}, as Activity does`
      ).toEqual([]);
    }

    const once = async (seq: number | undefined, what: string) => {
      expect(seq, `the seed recorded no ${what}`).toBeDefined();
      await expect(historyPanel(page).locator(`[data-event-seq="${seq}"]`), what).toHaveCount(1);
    };
    const status = events.filter(
      (event) => event.type === "issue.updated" && event.payload.status === "in_progress"
    );
    await once(status.at(-1)?.seq, "the status change");
    await once(events.find((event) => event.type === "issue.claimed")?.seq, "the claim");
    const handoffs = events.filter((event) => event.type === "handoff.recorded");
    expect(handoffs, "the seed recorded both handoffs").toHaveLength(2);
    for (const handoff of handoffs) await once(handoff.seq, `handoff ${handoff.seq}`);
    for (const [id, words] of [
      [seeded.daemonThread.root, "The daemon moved the planner's claim"],
      [seeded.daemonThread.reply, "The new planner session holds the claim"],
      [seeded.statusNote, "Status: the plan is drafted"],
      [seeded.agentComments.root, "the plan's third task needs a second look"],
      [seeded.agentComments.reply, "the third task stands as written"],
    ] as const) {
      await expect(historyItem(page, id), `${words} is not drawn once`).toHaveCount(1);
      await expect(historyItem(page, id)).toContainText(words);
      await expect(historyPanel(page).locator(`[data-history-reply="${id}"]`)).toHaveCount(1);
    }
    const daemonThread = historyPanel(page).locator(
      `[data-history-entry="thread:${seeded.daemonThread.root}"]`
    );
    await expect(
      daemonThread.locator(`[data-history-item="${seeded.daemonThread.reply}"]`),
      "the agent's reply is not a turn of the daemon's thread"
    ).toHaveCount(1);
    const uploads = historyPanel(page).locator('[data-history-uploads="3"]');
    await expect(uploads, "the three uploads are not one entry").toHaveCount(1);
    for (const name of seeded.uploads) {
      await expect(uploads.getByRole("link", { exact: true, name })).toHaveCount(1);
    }

    const messagesRead = page.waitForResponse(
      async (response) =>
        new URL(response.url()).pathname === `/api/v1/issues/${seeded.key}/messages` &&
        (await response.text()).includes(PERSON_IN_DAEMON_THREAD)
    );
    const person = await createMessage(
      seeded.key,
      { body: PERSON_IN_DAEMON_THREAD, in_reply_to: seeded.daemonThread.root },
      { login: "alice" }
    );
    await messagesRead;
    await nextFrames(page);
    await expect(
      historyItem(page, seeded.daemonThread.root),
      "the daemon thread left the history when a person replied"
    ).toHaveCount(1);
    await expect(
      daemonThread.locator(`[data-history-item="${person.id}"]`),
      "the person's reply is not among the daemon thread's turns"
    ).toContainText(PERSON_IN_DAEMON_THREAD);
    await expect(
      daemonThread.locator(`[data-history-item="${seeded.daemonThread.reply}"]`)
    ).toHaveCount(1);
    for (const id of [...daemonTurns, person.id]) {
      await expect(
        nodeRow(page, id),
        `${id} of the daemon's thread is in the outline once a person replied`
      ).toHaveCount(0);
    }

    await historyPanel(page).locator(`[data-history-reply="${seeded.agentComments.root}"]`).click();
    await createComment(
      seeded.key,
      { body: "A person joins the agents' thread.", reply_to: seeded.agentComments.root },
      { login: "alice" }
    );
    await expect(
      historyItem(page, seeded.agentComments.root),
      "the agents' thread stayed in the history once a person wrote in it"
    ).toHaveCount(0);
    await expect(
      nodeRow(page, seeded.agentComments.root),
      "the agents' thread a person wrote in is not drawn in the outline"
    ).toHaveCount(1);
    await expect(historyItem(page, seeded.daemonThread.root)).toHaveCount(1);
  });
});

const activityAgent = {
  actor: { id: "e2e-activity-agent", kind: "session" as const },
  as: "agent" as const,
};

test("the history lists the events and the agents' threads the outline does not draw", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Review this specification.",
    title: "One card per conversation",
  });
  const answered = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }], question: "Ship it?" },
    activityAgent
  );
  await answerAsk(answered.id, { expected_edited_at: null, selected: ["Ship"] }, { login: "bob" });
  const retracted = await createAsk(issue.key, { question: "Withdrawn question?" }, activityAgent);
  await resolveAsk(retracted.id, { kind: "retracted", reason: "Superseded." }, activityAgent);
  const resolved = await createComment(issue.key, { body: "A resolved thread." }, activityAgent);
  await resolveComment(resolved.id);
  const open = await createComment(issue.key, { body: "An open thread." }, activityAgent);
  const message = await createMessage(issue.key, { body: "A message thread." }, asDaemon);
  await patchIssue(issue.key, { status: "in_progress" });
  await claimIssue(issue.key, activityAgent);
  await createIssueArtifact(issue.key, { content: "# Note\n", name: "note.md" });

  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    const settling = await watchLoad(page);
    const history = historyPanel(page);
    await expectNothingLater(page, settling, async () => {
      await gotoIssue(page, `/issues/${issue.key}/activity`);
      await expect(history).toBeVisible();
    });
    const rows = historyEntries(page);
    const events = await getIssueEvents(issue.key, { limit: 100 });
    const lines: [string, (event: DispatchEvent) => boolean][] = [
      ["updated the issue", (event) => event.type === "issue.updated"],
      ["claimed the issue", (event) => event.type === "issue.claimed"],
      [
        "added note.md",
        (event) => event.type === "artifact.created" && event.payload.artifact.name === "note.md",
      ],
    ];
    for (const [description, drawn] of lines) {
      const event = events.find(drawn);
      if (event === undefined) throw new Error(`the seed recorded no event of "${description}"`);
      await seededHistoryEntry(
        page,
        history.locator(`[data-event-seq="${event.seq}"]`),
        event.created_at
      );
      await expect(rows.filter({ hasText: description })).toHaveCount(1);
    }
    for (const thread of [resolved, open, message]) {
      await seededHistoryEntry(page, historyItem(page, thread.id), thread.created_at);
      await expect(historyItem(page, thread.id)).toHaveCount(1);
      await expect(history.locator(`[data-history-reply="${thread.id}"]`)).toHaveCount(1);
      await expect(nodeRow(page, thread.id)).toHaveCount(0);
    }
    await expect(historyItem(page, open.id)).toContainText("An open thread.");
    await unfoldEveryBranch(page);
    for (const ask of [answered, retracted]) await expect(nodeRow(page, ask.id)).not.toHaveCount(0);
    await expect(history).not.toContainText("Ship it?");
    await expect(history).not.toContainText("Withdrawn question?");
    await expect(tree(page)).not.toContainText("An open thread.");
    await expect(page.getByRole("list", { name: "Conversation turns" })).toHaveCount(0);
    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`activity-rows-${testInfo.project.name}.png`),
    });
  } finally {
    await alice.close();
  }
});

test("the history lists a child added, a follower removed and a question handed on, each with its person and time @phone", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Every event in the history" });
  const child = await createIssue({ project: "CORE", title: "A child of the issue" });
  await patchIssue(child.key, { parent: issue.key });
  const question = await createAsk(issue.key, { question: "Who reviews the plan?" }, activityAgent);
  await followAsk(question.id, activityAgent.actor.id, activityAgent.actor);
  await unfollowAsk(question.id, activityAgent.actor.id);
  await handAskOn(question.id, "bob");
  const events = await getIssueEvents(issue.key, { limit: 100 });
  const seeded = (
    [
      ["child.added", `added child ${child.key}`],
      ["ask.follower_removed", "from an ask's followers"],
      ["ask.asked_of", "Who reviews the plan?” to bob"],
    ] as const
  ).map(([type, words]) => {
    const event = events.find((one) => one.type === type);
    if (event === undefined) throw new Error(`the seed recorded no ${type}`);
    return { event, words };
  });

  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    const desktopProject = testInfo.project.name !== "iphone";
    for (const width of desktopProject ? [1440, 390] : [390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${issue.key}/activity`);
      await expect(historyPanel(page)).toBeVisible();
      for (const { event, words } of seeded) {
        const entry = await seededHistoryEntry(
          page,
          historyPanel(page).locator(`[data-event-seq="${event.seq}"]`),
          event.created_at
        );
        await expect(entry, `the ${event.type} line at ${width} px`).toContainText(words);
        await expect(
          entry.locator(`time[datetime="${event.created_at}"]`),
          `the ${event.type} line has no time at ${width} px`
        ).toHaveCount(1);
        await expect(
          entry.locator("time + span"),
          `the ${event.type} line names no person at ${width} px`
        ).toHaveText(event.actor.id);
      }
      await page.screenshot({
        fullPage: true,
        path: testInfo.outputPath(`history-every-event-${testInfo.project.name}-${width}.png`),
      });
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): four status moves, three of them back-dated a day and the read watermark set,
test("the history draws every day open and marks where the reader stopped", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Dividers" });
  await patchIssue(issue.key, { status: "in_progress" });
  await patchIssue(issue.key, { status: "testing" });
  await patchIssue(issue.key, { status: "needs_review" });
  await patchIssue(issue.key, { status: "in_progress" });

  const events = await getIssueEvents(issue.key, { limit: 100 });
  const created = events.find((event) => event.type === "issue.created");
  const updates = events
    .filter((event) => event.type === "issue.updated")
    .sort((one, other) => one.seq - other.seq);
  const [first, second, third, fourth] = updates;
  if (
    created === undefined ||
    first === undefined ||
    second === undefined ||
    third === undefined ||
    fourth === undefined
  ) {
    throw new Error("seeded divider events were not recorded");
  }
  const yesterday = new Date(Date.now() - 24 * 60 * 60 * 1_000).toISOString();
  await Promise.all([
    setEventCreatedAt(created.id, yesterday),
    setEventCreatedAt(first.id, yesterday),
    setEventCreatedAt(second.id, yesterday),
  ]);
  await putIssueState(issue.key, { last_read_seq: second.seq }, { login: "alice" });
  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    await gotoIssue(page, `/issues/${issue.key}/activity`);

    const newest = await historyDayOf(page, fourth.created_at);
    const oldestUnread = await historyDayOf(page, third.created_at);
    const backDated = await historyDayOf(page, yesterday);
    const days = historyPanel(page).locator("[data-history-day]");
    await expect(days).toHaveCount(new Set([newest.date, oldestUnread.date, backDated.date]).size);
    await expect(days.first()).toHaveAttribute("data-history-day", newest.date);
    await expect(days.last()).toHaveAttribute("data-history-day", backDated.date);
    for (const move of [second, first, created]) {
      await expect(
        days.last().locator(`[data-event-seq="${move.seq}"]`),
        "Yesterday's entries are not drawn"
      ).toBeVisible();
    }
    await expect(days.first().locator(":scope > p")).toHaveText(newest.label);
    await expect(days.last().locator(":scope > p"), "a day's line carries a count").toHaveText(
      backDated.label
    );
    await expect(
      historyPanel(page).locator("[data-history-day] > button"),
      "a day's line is a control"
    ).toHaveCount(0);
    const order = () =>
      historyPanel(page)
        .locator("[data-event-seq], li[aria-label]")
        .evaluateAll((items) =>
          items.map(
            (item) => item.getAttribute("data-event-seq") ?? item.getAttribute("aria-label")
          )
        );
    const marked = [
      String(fourth.seq),
      String(third.seq),
      CONTROL_LABELS.history_unread,
      String(second.seq),
      String(first.seq),
      String(created.seq),
    ];
    await expect
      .poll(order, "the line that says what is new is not where the reader stopped")
      .toEqual(marked);
    await expect(
      historyPanel(page).locator(`[data-history-day="${oldestUnread.date}"] > ol > li`).last(),
      "the line that says what is new is not at the end of today's list"
    ).toHaveAttribute("aria-label", CONTROL_LABELS.history_unread);

    await putIssueState(issue.key, { last_read_seq: fourth.seq }, { login: "alice" });
    const reread = page.waitForResponse(
      (response) =>
        response.request().method() === "GET" &&
        new URL(response.url()).pathname === "/api/v1/me/state"
    );
    await focusAfterStaleness(page);
    await reread;
    await nextFrames(page);
    expect(await order(), "a later move of the read mark moved the line").toEqual(marked);

    await closeDetails(page);
    await openDetails(page);
    await nextFrames(page);
    expect(await order(), "closing and opening Details moved the line").toEqual(marked);
  } finally {
    await alice.close();
  }
});

test("a history line pins its event, the pin outlives a reload, and the line unpins it", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Pin an event" });
  await patchIssue(issue.key, { status: "in_progress" });
  const updated = (await getIssueEvents(issue.key, { limit: 100 })).find(
    (event) => event.type === "issue.updated"
  );
  if (updated === undefined) throw new Error(`${issue.key} recorded no issue.updated`);

  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    const line = historyPanel(page).locator(`[data-event-seq="${updated.seq}"]`);
    await gotoIssue(page, `/issues/${issue.key}/activity`);
    await seededHistoryEntry(page, line, updated.created_at);
    const row = historyEntries(page).filter({ hasText: "updated the issue" });
    await expect(row).toHaveCount(1);
    await row.getByRole("button", { exact: true, name: CONTROL_LABELS.pin }).click();
    await expect(
      row.getByRole("button", { exact: true, name: CONTROL_LABELS.unpin })
    ).toBeVisible();
    await expect(page.getByRole("region", { name: "Pending changes" })).toHaveCount(0);

    await page.reload();
    await seededHistoryEntry(page, line, updated.created_at);
    const again = historyEntries(page).filter({ hasText: "updated the issue" });
    await expect(
      again.getByRole("button", { exact: true, name: CONTROL_LABELS.unpin })
    ).toBeVisible();
    await again.getByRole("button", { exact: true, name: CONTROL_LABELS.unpin }).click();
    await expect(
      again.getByRole("button", { exact: true, name: CONTROL_LABELS.pin })
    ).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("a mention that could not be delivered reads as not delivered in the focused row's facts", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mention of a missing session" });
  const comment = await createComment(
    issue.key,
    { body: "Look at this, @session:ghost.", mentions: [{ target: "session:ghost" }] },
    { login: "alice" }
  );
  await expect
    .poll(async () =>
      (await getIssueEvents(issue.key, { limit: 100 })).flatMap((event) =>
        event.type === "comment.delivery" ? [event.payload.state] : []
      )
    )
    .toEqual(["failed"]);
  const created = (await getIssueEvents(issue.key, { limit: 100 })).find(
    (event) => event.type === "issue.created"
  );
  if (created === undefined) throw new Error(`${issue.key} recorded no issue.created`);

  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    const facts = await rowFacts(page, issue.key, comment.id);
    const deliveries = facts.locator("[data-deliveries] li");
    await expect(deliveries).toHaveCount(1);
    await expect(deliveries).toContainText(DELIVERY_STATE_WORDS.failed);
    await expect(deliveries).not.toContainText(DELIVERY_STATE_WORDS.sent);
    await showWholeHistory(page);
    await seededHistoryEntry(
      page,
      historyPanel(page).locator(`[data-event-seq="${created.seq}"]`),
      created.created_at
    );
    await expect(historyEntries(page).filter({ hasText: "created the issue" })).toHaveCount(1);
    const mention = historyEntries(page).filter({ hasText: "a comment mention to" });
    await expect(mention, "the history does not list the mention as Activity does").toHaveCount(1);
    await expect(mention).toContainText("could not deliver a comment mention to");
  } finally {
    await alice.close();
  }
});

const suggestionReader = {
  ...plannerSession,
  capabilities: ["steer"],
  session_id: "e2e-suggestion-reader",
  title: "Suggestion reader",
};

async function drawFramesBeforeTimers(page: Page): Promise<void> {
  await page.evaluate(() => {
    const browserWindow: Window = window;
    const schedule = browserWindow.setTimeout.bind(browserWindow);
    const afterFrames = (frames: number, run: () => void): void => {
      if (frames === 0) run();
      else browserWindow.requestAnimationFrame(() => afterFrames(frames - 1, run));
    };
    browserWindow.setTimeout = (handler: TimerHandler, delay = 0, ...args: unknown[]) =>
      typeof handler === "function" && delay === 0
        ? schedule(() => afterFrames(3, () => handler(...args)))
        : schedule(handler, delay, ...args);
  });
}

for (const [name, write] of [
  ["Accept", "accept"],
  ["Reject", "reject"],
  ["Retry", "deliveries"],
] as const) {
  test(`${name} pressed by keyboard in the focused row's facts leaves the focus in Details once the button is gone`, async ({
    browser,
  }) => {
    await setLiveSessions([suggestionReader]);
    await setSessionSendStatus(suggestionReader.session_id, 404);
    await createProject({ key: "CORE", name: "Core" });
    const issue = await createIssue({
      project: "CORE",
      spec: "The quick brown fox",
      title: "A suggestion its author decides",
    });
    const comment = await createComment(
      issue.key,
      {
        anchor: { artifact: "spec", quote: "brown" },
        body: "Suggested replacement.",
        delivery: "steer",
        mentions: [{ target: `session:${suggestionReader.session_id}` }],
        suggestion: { replace_with: "red" },
      },
      { login: "alice" }
    );
    await expect
      .poll(async () =>
        (await listComments(issue.key)).flatMap((one) =>
          (one.deliveries ?? []).map((sent) => sent.state)
        )
      )
      .toEqual(["failed"]);
    await setSessionSendStatus(suggestionReader.session_id, 200);

    const alice = await reader(browser, "alice");
    try {
      const page = await alice.newPage();
      const traffic = watchApiRequests(page);
      const facts = await rowFacts(page, issue.key, comment.id);
      const pressed = facts.getByRole("button", { exact: true, name });
      await expectQueriesSettled(page, traffic, () => expect(pressed).toHaveCount(1));
      const answer = await holdRequests(
        page,
        "POST",
        new RegExp(`/api/v1/comments/${comment.id}/${write}$`, "u")
      );
      await drawFramesBeforeTimers(page);
      try {
        await pressed.focus();
        await page.keyboard.press("Enter");
        await expect.poll(answer.count, `${name} sent no write`).toBe(1);
        await expect(pressed, `${name} does not wait for its answer`).toHaveAttribute(
          "aria-busy",
          "true"
        );
        await expect(pressed, `${name} lost the focus while it waits`).toBeFocused();
      } finally {
        await answer.release();
      }
      await expect(pressed, `${name} stayed once it had worked`).toHaveCount(0);
      await expect
        .poll(
          () => marginShell(page).evaluate((details) => details.contains(document.activeElement)),
          `${name} took the focus out of Details with it`
        )
        .toBe(true);
    } finally {
      await alice.close();
    }
  });
}

test("the history draws an agent's comment longer than one event whole, linked to its address", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A comment longer than one event" });
  const first = "A".repeat(20_000);
  const second = "B".repeat(20_000);
  const comment = await createComment(issue.key, { body: `${first}\n\n${second}` }, activityAgent);
  const lines = Array.from({ length: 40 }, (_, index) => `Line ${index + 1} of the agents' turn.`);
  const tall = await createComment(issue.key, { body: lines.join("\n\n") }, activityAgent);

  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    await gotoIssue(page, `/issues/${issue.key}/activity`);
    const tallTurn = historyItem(page, tall.id);
    await seededHistoryEntry(page, tallTurn, tall.created_at);
    await expect(tallTurn.getByText(lines.at(-1) ?? "", { exact: true })).toBeAttached();
    await nextFrames(page);
    await expect(tallTurn.locator("[data-node-more]"), "the history cut a turn").toHaveCount(0);
    const height = (await tallTurn.boundingBox())?.height ?? 0;
    expect(height, "the history cut a turn").toBeGreaterThan(lines.length * 20);

    const item = historyItem(page, comment.id);
    await seededHistoryEntry(page, item, comment.created_at);
    await expect(item).toHaveCount(1);
    await expect(item).toContainText(first);
    await expect(item).toContainText(second);

    await item.locator(`a[href$="/comments/${comment.id}"]`).click();
    await expect(page).toHaveURL(
      new RegExp(`/issues/${issue.key}/comments/${comment.id}(\\?|#|$)`)
    );
    await expect(historyItem(page, comment.id)).toHaveAttribute("aria-current", "true");
  } finally {
    await alice.close();
  }
});

const implementer = {
  id: "e2e-handoff-implementer",
  kind: "session" as const,
  origin: { session_title: "Implementer (e2e)" },
};

async function seedHandoffs(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Handoffs on the issue" });
  await createHandoff(
    issue.key,
    "implement",
    {
      schemaVersion: 1,
      phase: "implement",
      issue: issue.key,
      verified: true,
      summary: "First pass",
      proof: [
        { claim: "unit tests pass", command: "bun run test" },
        { claim: "types check", command: "bun run typecheck" },
      ],
    },
    implementer
  );
  await createHandoff(
    issue.key,
    "implement",
    {
      schemaVersion: 1,
      phase: "implement",
      issue: issue.key,
      verified: true,
      summary: "Second pass, review addressed",
      files: ["web/src/a.ts", "web/src/b.ts"],
      proof: [
        { claim: "browser suite green", command: "bun run e2e" },
        { claim: "lint clean", command: "bunx biome check" },
      ],
    },
    implementer
  );
  return issue.key;
}

function handoffLine(page: Page, version: number): Locator {
  return historyEntries(page).filter({
    hasText: `recorded the implement handoff, version ${version}`,
  });
}

async function handoffLinesDrawn(page: Page, key: string): Promise<void> {
  const recorded = (await getIssueEvents(key, { limit: 100 })).filter(
    (event) => event.type === "handoff.recorded"
  );
  expect(recorded, "the seed recorded both handoffs").toHaveLength(2);
  for (const event of recorded) {
    await seededHistoryEntry(
      page,
      historyPanel(page).locator(`[data-event-seq="${event.seq}"]`),
      event.created_at
    );
  }
}

test("the history lists each handoff version, and opening one shows its fields and every proof entry", async ({
  browser,
}, testInfo) => {
  const key = await seedHandoffs();

  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    await gotoIssue(page, `/issues/${key}/activity`);
    await expect(historyPanel(page)).toBeVisible();
    await handoffLinesDrawn(page, key);

    const lines = historyEntries(page).filter({ hasText: "recorded the implement handoff" });
    await expect(lines).toHaveCount(2);
    await expect(lines.first()).toContainText("version 2");
    await expect(lines.last()).toContainText("version 1");

    const v1 = handoffLine(page, 1);
    const v2 = handoffLine(page, 2);
    await expect(v2).toContainText("Implementer (e2e)");
    await expect(v1).toContainText("Implementer (e2e)");

    await v2.getByRole("button", { name: CONTROL_LABELS.hide_fields }).click();
    const toggle = v2.getByRole("button", { name: CONTROL_LABELS.show_fields });
    await expect(toggle).toHaveAttribute("aria-expanded", "false");
    await expect(v2.locator("[data-handoff-field]")).toHaveCount(0);
    await toggle.click();
    await expect(v2.getByRole("button", { name: CONTROL_LABELS.hide_fields })).toHaveAttribute(
      "aria-expanded",
      "true"
    );

    const field = (name: string) => v2.locator(`[data-handoff-field="${name}"]`);
    await expect(field("schemaVersion")).toContainText("1");
    await expect(field("phase")).toContainText("implement");
    await expect(field("issue")).toContainText(key);
    await expect(field("verified")).toContainText("true");
    await expect(field("summary")).toContainText("Second pass, review addressed");
    await expect(field("files").locator("ol > li")).toHaveText(["web/src/a.ts", "web/src/b.ts"]);
    await expect(field("files").locator("pre")).toHaveCount(0);
    const proof = field("proof");
    await expect(proof).toHaveCount(2);
    await expect(proof.nth(0)).toContainText(`${CONTROL_LABELS.handoff_fields.proof} 1`);
    await expect(proof.nth(0)).toContainText("browser suite green");
    await expect(proof.nth(1)).toContainText(`${CONTROL_LABELS.handoff_fields.proof} 2`);
    await expect(proof.nth(1)).toContainText("lint clean");
    await expect(v1.locator('[data-handoff-field="summary"]')).toHaveText(/First pass$/u);
    await expect(v1.locator('[data-handoff-field="proof"]')).toHaveCount(2);
    await expect(v1.locator('[data-handoff-field="files"]')).toHaveCount(0);

    await page.screenshot({
      fullPage: true,
      path: testInfo.outputPath(`handoff-history-${testInfo.project.name}.png`),
    });
  } finally {
    await alice.close();
  }
});

test("a handoff written while the history is open arrives without a reload", async ({
  browser,
}) => {
  const key = await seedHandoffs();

  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    await gotoIssue(page, `/issues/${key}/activity`);
    await handoffLinesDrawn(page, key);
    const cards = historyEntries(page).filter({ hasText: "recorded the implement handoff" });
    await expect(cards).toHaveCount(2);
    await page.evaluate(() => document.documentElement.setAttribute("data-loaded-once", "yes"));

    await createHandoff(
      key,
      "implement",
      {
        schemaVersion: 1,
        phase: "implement",
        issue: key,
        verified: true,
        summary: "Third pass, written while the history was open",
        proof: [
          { claim: "browser suite green", command: "bun run e2e" },
          { claim: "lint clean", command: "bunx biome check" },
        ],
      },
      implementer
    );

    await expect(cards).toHaveCount(3);
    await expect(cards.first()).toContainText("version 3");
    await expect(handoffLine(page, 3)).toContainText("Implementer (e2e)");
    await expect(page.locator("html")).toHaveAttribute("data-loaded-once", "yes");
  } finally {
    await alice.close();
  }
});

test("the history has one line per recorded handoff version", async ({ browser }) => {
  const key = await seedHandoffs();

  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    await gotoIssue(page, `/issues/${key}/activity`);
    await expect(historyPanel(page)).toBeVisible();
    await handoffLinesDrawn(page, key);
    const rows = historyEntries(page);
    await expect(rows.filter({ hasText: "recorded the implement handoff" })).toHaveCount(2);
    for (const version of [1, 2]) {
      await expect(handoffLine(page, version)).toHaveCount(1);
    }
    await expect(page.locator("[data-handoff-line]")).toHaveCount(2);
    await expect(historyPanel(page).locator('[data-history-entry^="event:"]')).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a sign-in on a touch screen, two handoffs and a comment written, and one load of
// the issue page, which the press squares are read from
test("on a touch screen the history's Reply and Hide fields are the shared button, and their press squares keep off the controls around them", async ({
  browser,
}) => {
  const key = await seedHandoffs();
  for (const body of [
    "A note of the reviewer's, for an answer.",
    "A second note, so that a turn stands right under the first.",
  ]) {
    await createComment(key, { body }, asReviewerAgent);
  }

  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });
  await withIssuePage(alice, "alice");
  try {
    const page = await alice.newPage();
    await gotoIssue(page, `/issues/${key}/activity`);
    await expect(historyPanel(page)).toBeVisible();
    await handoffLinesDrawn(page, key);
    const replies = historyPanel(page).locator("[data-history-reply]");
    await expect(replies, "the two notes draw no Reply each").toHaveCount(2);
    expect(
      await page.evaluate(() => matchMedia("(any-pointer: coarse)").matches),
      "UNKNOWN: the window has no coarse pointer, so no press square stands"
    ).toBe(true);

    const controls = [
      ["Reply", replies.first()],
      [
        CONTROL_LABELS.hide_fields,
        handoffLine(page, 2).getByRole("button", { name: CONTROL_LABELS.hide_fields }),
      ],
    ] as const;
    for (const [name, control] of controls) {
      await expect(control, `${name} is not one control`).toHaveCount(1);
      await expect(control, `${name} is not the shared button`).toHaveAttribute(
        "data-design-focus",
        ""
      );
      await expect(control, `${name} does not draw in the page's palette`).toHaveAttribute(
        "data-palette",
        "page"
      );
      expect(await pressFaults(control, `${HISTORY} :is(a, button)`), name).toEqual([]);
    }
  } finally {
    await alice.close();
  }
});

const attentionSession = {
  actor: { id: "e2e-attention", kind: "session" as const },
  as: "agent" as const,
};

const HISTORY = '[data-testid="issue-history"]';

async function readingAnchor(page: Page, clip: { bottom: number; top: number }): Promise<string> {
  const value = await page.evaluate(
    ({ clipBox, rootSelector }) => {
      const list = document.querySelector<HTMLElement>(rootSelector);
      if (list === null) {
        return null;
      }
      const rect = list.getBoundingClientRect();
      const x = rect.left + rect.width / 2;
      const y = (Math.max(rect.top, clipBox.top) + Math.min(rect.bottom, clipBox.bottom)) / 2;
      for (const offset of [0, 8, 16, 24, 32, 40, -8, -16, -24, -32, -40]) {
        const row = document
          .elementFromPoint(x, y + offset)
          ?.closest<HTMLElement>("[data-history-entry]");
        const found = row?.getAttribute("data-history-entry");
        if (found !== null && found !== undefined && found !== "") {
          return found;
        }
      }
      return null;
    },
    { clipBox: clip, rootSelector: HISTORY }
  );
  expect(value).not.toBeNull();
  return value ?? "";
}

async function openHistory(
  page: Page,
  issueKey: string,
  newest: { readonly created_at: string; readonly id: string }
): Promise<void> {
  await gotoIssue(page, `/issues/${issueKey}/activity`);
  await seededHistoryEntry(page, historyItem(page, newest.id), newest.created_at);
}

async function seedMessages(title: string, count: number, words = "Existing message") {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title });
  let newest = await createMessage(issue.key, { body: `${words} 0` }, asDaemon);
  for (let index = 1; index < count; index += 1) {
    newest = await createMessage(issue.key, { body: `${words} ${index}` }, asDaemon);
  }
  return { issue, newest };
}

async function writeStatusMoves(key: string, count: number): Promise<void> {
  let status = (await getIssue(key)).status;
  for (let index = 0; index < count; index += 1) {
    status = status === "in_progress" ? "testing" : "in_progress";
    await patchIssue(key, { status });
  }
}

async function seedStatusMoves(title: string, count: number) {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title });
  await writeStatusMoves(issue.key, count);
  return issue;
}

test("a reader scrolled down the history keeps their place when a new entry arrives", async ({
  browser,
}) => {
  const { issue, newest } = await seedMessages("Attention test", 30);

  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    await openHistory(page, issue.key, newest);
    await withoutScrollAnchoring(page);
    const clip = await historyViewport(page);
    await scrollHistoryBy(
      page,
      await page.evaluate((clipBox) => {
        const entries = [
          ...document.querySelectorAll('[data-testid="issue-history"] [data-history-entry]'),
        ];
        const middle = entries[Math.floor(entries.length / 2)]?.getBoundingClientRect();
        if (middle === undefined) return 0;
        return middle.top + middle.height / 2 - (clipBox.top + clipBox.bottom) / 2;
      }, clip)
    );

    const entry = await readingAnchor(page, clip);
    const anchor = historyPanel(page).locator(`[data-history-entry="${entry}"]`);
    const before = (await anchor.boundingBox())?.y;
    expect(before, `the entry the reader is on, ${entry}, has no box`).toBeDefined();

    await createMessage(issue.key, { body: "Arrived while reading" }, asDaemon);

    await expect(historyPanel(page).getByText("Arrived while reading")).toBeAttached();
    await expect
      .poll(
        async () => (await anchor.boundingBox())?.y,
        "the entry the reader is on moved when an entry arrived above it"
      )
      .toBe(before);
  } finally {
    await context.close();
  }
});

test("a reader at the top of Details finds a new entry at the history's head", async ({
  browser,
}) => {
  const { issue, newest } = await seedMessages("Attention test", 30);

  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    await openHistory(page, issue.key, newest);
    await scrollHistoryTo(page, 0);

    await createMessage(issue.key, { body: "Arrived at the top" }, asDaemon);

    await expect(historyEntries(page).first()).toContainText("Arrived at the top");
    expect(await historyScrollTop(page), "an arrival moved Details under a reader at its top").toBe(
      0
    );
  } finally {
    await context.close();
  }
});

test("a new entry arriving while the reader is on a filter leaves Details where they left it", async ({
  browser,
}) => {
  const { issue, newest } = await seedMessages("Away from the history", 30);

  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize(DESKTOP);
    await openHistory(page, issue.key, newest);
    await scrollHistoryTo(page, 0);

    const spec = presetToggle(page, "spec");
    await spec.click();
    await expect(spec).toHaveAttribute("aria-pressed", "true");
    expect(await historyScrollTop(page)).toBe(0);

    await createMessage(issue.key, { body: "Arrived while away" }, asDaemon);

    await expect(historyPanel(page).getByText("Arrived while away")).toBeAttached();
    expect(
      await historyScrollTop(page),
      "an entry arriving while the reader was on a filter moved Details"
    ).toBe(0);

    await page.goBack();
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/activity$`, "u"));
    await expect(historyPanel(page).getByText("Arrived while away")).toBeAttached();
    expect(
      await historyScrollTop(page),
      "coming back to the history did not leave the reader where they left it"
    ).toBe(0);
  } finally {
    await context.close();
  }
});

test("entries made before the reader's midnight are found in the day the history draws them in after it", async ({
  browser,
}) => {
  const { issue, newest } = await seedMessages("Seeded before midnight", 3);

  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    await page.clock.install();
    await gotoIssue(page, `/issues/${issue.key}/conversation`);
    await expectIssuePageDrawn(page);
    const toMidnight = await page.evaluate(() => {
      const now = new Date();
      const midnight = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1);
      return midnight.getTime() - now.getTime();
    });
    await page.clock.fastForward(toMidnight + 5_000);
    const seeded = await historyDayOf(page, newest.created_at);
    expect(seeded.today, "the page's clock did not pass the reader's midnight").toBe(false);

    await openHistory(page, issue.key, newest);
    const day = historyPanel(page).locator(`[data-history-day="${seeded.date}"]`);
    await expect(
      day.locator(":scope > p"),
      "the seeds' day is not the day the page names before its today"
    ).toHaveText(seeded.label);
    for (let index = 0; index < 3; index += 1) {
      await expect(day.getByText(`Existing message ${index}`, { exact: true })).toBeVisible();
    }
    await expect(
      historyPanel(page).locator("[data-history-day]"),
      "the history drew a day the seeds are not in"
    ).toHaveCount(1);
  } finally {
    await context.close();
  }
});

test("loading older history entries keeps the reader anchor", async ({ browser }) => {
  test.setTimeout(120_000);
  const issue = await seedStatusMoves("Older events", 205);
  const events = await allEvents(issue.key);
  const created = events.find((event) => event.type === "issue.created");
  if (created === undefined) throw new Error(`${issue.key} recorded no issue.created`);
  const newest = events[0];
  if (newest === undefined) throw new Error(`${issue.key} recorded no event`);

  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${issue.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(page.getByRole("button", { name: CONTROL_LABELS.show_more })).toHaveCount(0);

    await gotoIssue(page, `/issues/${issue.key}/activity`);
    await withoutScrollAnchoring(page);
    await seededHistoryEntry(
      page,
      historyPanel(page).locator(`[data-event-seq="${newest.seq}"]`),
      newest.created_at
    );
    await expect(
      historyShowMore(page),
      "Show more does not say that an older page of the log is unread"
    ).toHaveText(new RegExp(`\\(\\d+\\+ ${CONTROL_LABELS.show_more_left}\\)$`, "u"));
    await readHistoryDown(page, issue.key, events.length, (control) => control.click(), "reads");
    const showMore = historyNextPage(page);
    await expect(showMore).toBeVisible();
    await showMore.scrollIntoViewIfNeeded();
    await nextFrames(page);
    const clip = await historyViewport(page);
    const showMoreBox = await showMore.boundingBox();
    expect(showMoreBox).not.toBeNull();
    expect(showMoreBox?.y ?? -1).toBeGreaterThanOrEqual(clip.top);
    expect((showMoreBox?.y ?? 0) + (showMoreBox?.height ?? 0)).toBeLessThanOrEqual(clip.bottom);

    const entry = await readingAnchor(page, clip);
    const anchor = historyPanel(page).locator(`[data-history-entry="${entry}"]`);
    const before = (await anchor.boundingBox())?.y;
    expect(before, `the entry the reader is on, ${entry}, has no box`).toBeDefined();
    const drawn = await historyEntries(page).count();
    const answered = olderPageAnswered(page, issue.key);
    await showMore.click();
    await page.mouse.move(0, 0);

    await answered;
    await expect
      .poll(() => historyEntries(page).count(), {
        message: `${CONTROL_LABELS.show_more} drew no entry once the older page landed`,
      })
      .toBeGreaterThan(drawn);
    await expect(
      historyShowMore(page),
      "Show more says an older page is unread once the log's last page has landed"
    ).toHaveText(new RegExp(`\\(\\d+ ${CONTROL_LABELS.show_more_left}\\)$`, "u"));
    await expect
      .poll(
        async () => (await anchor.boundingBox())?.y,
        "loading older entries moved the entry the reader is on"
      )
      .toBe(before);

    await readHistoryDown(page, issue.key, events.length, (control) => control.click(), "gone");
    await seededHistoryEntry(
      page,
      historyPanel(page).locator(`[data-event-seq="${created.seq}"]`),
      created.created_at
    );
    await expect(historyEntries(page).filter({ hasText: "created the issue" })).toHaveCount(1);
    await expect(
      historyShowMore(page),
      `${CONTROL_LABELS.show_more} is still offered once the whole log is read`
    ).toHaveCount(0);
  } finally {
    await context.close();
  }
});

const UNDER_COMMENTS = 30;

const OVER_ENTRIES = 205;

// SLOW(>=2s): 30 messages and 205 comments written, a sign-in, one load of the history and its
test("the history leaves the comments of people out of its read of the log, so its first view is one read that draws 20 entries and Show more says how many are left", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const { issue, newest } = await seedMessages(
    "A history under comments",
    UNDER_COMMENTS,
    "Older message"
  );
  for (let index = 0; index < OVER_ENTRIES; index += 1) {
    await createComment(issue.key, { body: `A person's comment ${index}` });
  }
  const events = await allEvents(issue.key);
  const created = events.find((event) => event.type === "issue.created");
  if (created === undefined) throw new Error(`${issue.key} recorded no issue.created`);
  expect(
    events.length,
    "the seed wrote events the row does not count, so its count of entries proves nothing"
  ).toBe(1 + UNDER_COMMENTS + OVER_ENTRIES);
  expect(
    events.slice(0, 200).filter((event) => event.type !== "comment.created"),
    "the log's first page holds events other than the person's comments, so the row proves nothing"
  ).toEqual([]);
  const total = UNDER_COMMENTS + 1;

  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    const logReads: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (
        url.pathname === `/api/v1/issues/${issue.key}/events` &&
        !url.searchParams.has("after") &&
        !isReadMarkRead(url, issue.key)
      ) {
        logReads.push(url.search);
      }
    });
    await gotoIssue(page, `/issues/${issue.key}/activity`);
    const firstView = await historyShowMoreState(page);
    expect(
      firstView,
      "the history's first view drew a Show more that says no number, the older page unread"
    ).not.toBe("uncounted");
    await seededHistoryEntry(page, historyItem(page, newest.id), newest.created_at);
    await expect(
      historyEntries(page),
      "the history's first view did not draw 20 entries"
    ).toHaveCount(PAGE_SIZE);
    await expect(historyShowMore(page)).toHaveText(showMoreName(total - PAGE_SIZE));
    expect(logReads, "the first view sent more than one read of the log").toHaveLength(1);

    await readHistoryDown(page, issue.key, events.length, (control) => control.click(), "gone");
    await seededHistoryEntry(
      page,
      historyPanel(page).locator(`[data-event-seq="${created.seq}"]`),
      created.created_at
    );
    await expect(historyEntries(page)).toHaveCount(total);
    expect(logReads, "reading down read the log again").toHaveLength(1);
  } finally {
    await context.close();
  }
});

async function seedRunAcrossPage(
  title: string,
  between: 19 | 20
): Promise<{
  between: DispatchEvent;
  events: DispatchEvent[];
  key: string;
  newestUpload: DispatchEvent;
}> {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title });
  const upload = (index: number) =>
    uploadIssueFile(key, {
      bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
      contentType: "image/png",
      name: `shot-${index}.png`,
    });
  for (let index = 0; index < 8; index += 1) await upload(index);
  await writeStatusMoves(key, between);
  const [newestBetween] = await getIssueEvents(key, { limit: 1, order: "desc" });
  if (newestBetween === undefined)
    throw new Error(`${key} holds no status move between the uploads`);
  for (let index = 8; index < 10; index += 1) await upload(index);
  await writeStatusMoves(key, 200 - 2 - between);
  const events = await allEvents(key);
  const newestUpload = events.find(
    (one) => one.type === "artifact.created" && one.payload.artifact.name === "shot-9.png"
  );
  if (newestUpload === undefined) throw new Error(`${key} recorded no upload of shot-9.png`);
  return { between: newestBetween, events, key, newestUpload };
}

test("loading older keeps the reader's place on an upload run the older page extends, and the focus in view", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const {
    events: log,
    key,
    newestUpload: upload,
  } = await seedRunAcrossPage("Uploads across a page", 19);
  const newest = "shot-9.png";
  const events = log.length;

  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    const putFileAtCentre = async (): Promise<void> => {
      await page.evaluate((name) => {
        const link = [
          ...document.querySelectorAll<HTMLElement>(
            '[data-testid="issue-history"] [data-history-uploads] a'
          ),
        ].find((one) => one.textContent === name);
        let box = link?.parentElement ?? null;
        while (box !== null && !/(auto|scroll)/.test(getComputedStyle(box).overflowY)) {
          box = box.parentElement;
        }
        if (link === undefined || box === null) throw new Error(`${name} is drawn nowhere`);
        const view = box.getBoundingClientRect();
        box.scrollTop += link.getBoundingClientRect().top - (view.top + view.height / 2);
      }, newest);
      await nextFrames(page);
    };
    const file = historyPanel(page)
      .locator("[data-history-uploads]")
      .getByRole("link", { exact: true, name: newest });
    const showMore = historyNextPage(page);
    const dispatched = (control: Locator) => control.dispatchEvent("click");

    await gotoIssue(page, `/issues/${key}/activity`);
    await withoutScrollAnchoring(page);
    await newestHistoryEntry(page);
    await readHistoryDown(page, key, events, dispatched, "reads");
    await seededHistoryEntry(page, file, upload.created_at);
    await expect(file).toHaveCount(1);
    await expect(showMore).toBeVisible();
    const run = historyPanel(page).locator("[data-history-uploads]");
    const firstPage = Number(await run.getAttribute("data-history-uploads"));
    expect(
      firstPage > 0 && firstPage < 10,
      `the log's first page holds ${firstPage} of the run's 10 uploads, so the run does not straddle the page and the row proves nothing`
    ).toBe(true);
    await expect(
      historyEntries(page).last(),
      "the run is not the last entry drawn above Show more, so the row proves nothing"
    ).toHaveAttribute("data-history-uploads", String(firstPage));
    await putFileAtCentre();
    const before = (await file.boundingBox())?.y;
    expect(before, `${newest} has no box`).toBeDefined();
    await showMore.dispatchEvent("click");
    await expect(
      historyPanel(page).locator("[data-history-uploads]"),
      "the older page did not extend the run"
    ).toHaveAttribute("data-history-uploads", "10");
    await nextFrames(page);
    await expect
      .poll(
        async () => (await file.boundingBox())?.y,
        "loading older entries moved the upload the reader is on"
      )
      .toBe(before);

    await gotoIssue(page, `/issues/${key}/activity`);
    await newestHistoryEntry(page);
    await readHistoryDown(page, key, events, dispatched, "reads");
    await seededHistoryEntry(page, file, upload.created_at);
    await expect(file).toHaveCount(1);
    await putFileAtCentre();
    await showMore.focus();
    await page.keyboard.press("Enter");
    await expect(historyPanel(page).locator("[data-history-uploads]")).toHaveAttribute(
      "data-history-uploads",
      "10"
    );
    await nextFrames(page);
    const clip = await historyViewport(page);
    const focused = await page.evaluate(() => {
      const box = document.activeElement?.getBoundingClientRect();
      return box === undefined ? null : { bottom: box.bottom, top: box.top };
    });
    expect(focused, "Show more left the focus nowhere").not.toBeNull();
    expect(
      (focused?.top ?? -1) >= clip.top - 1 && (focused?.bottom ?? 0) <= clip.bottom + 1,
      `Show more handed the focus to a control out of Details' view (${Math.round(focused?.top ?? 0)} px, the view ${Math.round(clip.top)} to ${Math.round(clip.bottom)})`
    ).toBe(true);
  } finally {
    await context.close();
  }
});

async function expectShowMoreKeepsTheFocusInView(
  page: Page,
  { between, events, key, newestUpload }: Awaited<ReturnType<typeof seedRunAcrossPage>>
): Promise<void> {
  const created = events.find((event) => event.type === "issue.created");
  if (created === undefined) throw new Error(`${key} recorded no issue.created`);
  await newestHistoryEntry(page);
  await readHistoryDown(
    page,
    key,
    events.length,
    (control) => control.dispatchEvent("click"),
    "reads"
  );
  const run = historyPanel(page).locator("[data-history-uploads]");
  await seededHistoryEntry(page, run, newestUpload.created_at);
  await expect(run).toHaveCount(1);
  const firstPage = Number(await run.getAttribute("data-history-uploads"));
  expect(
    firstPage > 0 && firstPage < 10,
    `the log's first page holds ${firstPage} of the run's 10 uploads, so the run does not straddle the page and the row proves nothing`
  ).toBe(true);
  const betweenLine = historyPanel(page).locator(`[data-event-seq="${between.seq}"]`);
  await seededHistoryEntry(page, betweenLine, between.created_at);
  await expect(
    betweenLine,
    "the status move between the uploads is not drawn on the first page"
  ).toHaveCount(1);
  const lastBefore = await historyEntries(page).last().getAttribute("data-event-seq");
  const showMore = historyNextPage(page);
  await showMore.focus();
  await nextFrames(page);
  await page.keyboard.press("Enter");
  await expect(run, "the older page did not extend the run").toHaveAttribute(
    "data-history-uploads",
    "10"
  );
  await seededHistoryEntry(
    page,
    historyPanel(page).locator(`[data-event-seq="${created.seq}"]`),
    created.created_at
  );
  await expect(historyEntries(page).filter({ hasText: "created the issue" })).toHaveCount(1);
  await nextFrames(page);
  await expect(
    historyPanel(page).locator(`[data-event-seq="${lastBefore}"] + [data-event-seq] :focus`),
    "Show more did not hand the focus to the first entry it added"
  ).toHaveCount(1);
  const clip = await historyViewport(page);
  const focused = await page.evaluate(() => {
    const box = document.activeElement?.getBoundingClientRect();
    return box === undefined ? null : { bottom: box.bottom, top: box.top };
  });
  expect(focused, "Show more left the focus nowhere").not.toBeNull();
  expect(
    (focused?.top ?? -1) >= clip.top - 1 && (focused?.bottom ?? 0) <= clip.bottom + 1,
    `Show more handed the focus to a control out of Details' view (${Math.round(focused?.top ?? 0)} px, the view ${Math.round(clip.top)} to ${Math.round(clip.bottom)})`
  ).toBe(true);
}

test("Show more by keyboard keeps the focus in view when the older page it reads extends a run above the entries under it", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const seeded = await seedRunAcrossPage("A run above a message", 20);
  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${seeded.key}/activity`);
    await expectShowMoreKeepsTheFocusInView(page, seeded);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): writes 200 events and reads the history down to its older page.
test("Show more by keyboard keeps the focus in view on an issue the reader comes back to", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const seeded = await seedRunAcrossPage("A run read before", 20);
  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${seeded.key}/activity`);
    await newestHistoryEntry(page);
    await closeDetails(page);
    await iconRail(page)
      .getByRole("link", { name: /^Inbox/u })
      .click();
    await expect(historyPanel(page)).toHaveCount(0);
    await page.goBack();
    await expect(historyEntries(page).first()).toBeAttached();
    await openDetails(page);
    await expectShowMoreKeepsTheFocusInView(page, seeded);
  } finally {
    await context.close();
  }
});

test("a control of Details that another session takes away under the focus leaves the focus on the page's body, and Details does not scroll", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "An agents' thread a person joins" });
  const root = await createComment(
    issue.key,
    { body: "The plan's third task needs a second look." },
    activityAgent
  );
  await createComment(
    issue.key,
    { body: "The third task stands as written.", reply_to: root.id },
    activityAgent
  );

  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${issue.key}`);
    await openDetails(page);
    await showWholeHistory(page);
    const thread = await seededHistoryEntry(page, historyItem(page, root.id), root.created_at);
    await thread.locator("[data-history-time]").focus();
    await nextFrames(page);
    const before = await historyScrollRange(page);
    await createComment(
      issue.key,
      { body: "A person joins the agents' thread.", reply_to: root.id },
      { login: "bob" }
    );
    await expect(
      historyItem(page, root.id),
      "the thread stayed in the history once a person wrote in it"
    ).toHaveCount(0, { timeout: 30_000 });
    await nextFrames(page);
    const focus = await page.evaluate(() => {
      const active = document.activeElement;
      return {
        name: `${active?.tagName} "${(active?.getAttribute("aria-label") ?? active?.textContent ?? "").trim().slice(0, 40)}"`,
        onBody: active === document.body,
      };
    });
    expect(
      focus.onBody,
      `another session's write took the focused control away, and the focus went to ${focus.name} rather than staying on the page's body`
    ).toBe(true);
    const after = await historyScrollRange(page);
    expect(
      after.top,
      `Details scrolled from ${before.top} px to ${after.top} px as another session's write took the focused control away, though the write took its end only to ${after.end} px`
    ).toBe(Math.min(before.top, after.end));
  } finally {
    await context.close();
  }
});

const TURN_PARAGRAPH = "the agents read the history and wrote what they found ".repeat(6);

test("Show more pressed as the focus reaches it hands the focus to the first long turn it draws, in view", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Long turns under Show more" });
  for (let index = 0; index < PAGE_SIZE + 5; index += 1) {
    await createMessage(
      issue.key,
      {
        body: Array.from(
          { length: 10 },
          (_, part) => `Turn ${index}, part ${part}: ${TURN_PARAGRAPH}`
        ).join("\n\n"),
      },
      asDaemon
    );
  }

  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${issue.key}/activity`);
    await newestHistoryEntry(page);
    const more = historyShowMore(page);
    await expect(more, "the history drew every turn at once").toBeVisible();
    await more.focus();
    await page.keyboard.press("Enter");
    await expect(historyEntries(page)).toHaveCount(PAGE_SIZE + 6);
    await expect(more, "Show more stayed with every entry drawn").toHaveCount(0);
    await nextFrames(page);
    const clip = await historyViewport(page);
    const focused = await page.evaluate(() => {
      const active = document.activeElement;
      const box =
        active === null || active === document.body ? undefined : active.getBoundingClientRect();
      return box === undefined ? null : { bottom: box.bottom, top: box.top };
    });
    expect(focused, "Show more left the focus on the page").not.toBeNull();
    expect(
      (focused?.top ?? -1) >= clip.top - 1 && (focused?.bottom ?? 0) <= clip.bottom + 1,
      `Show more handed the focus to a control out of Details' view (${Math.round(focused?.top ?? 0)} px, the view ${Math.round(clip.top)} to ${Math.round(clip.bottom)})`
    ).toBe(true);
    expect(
      await historyEntries(page)
        .nth(PAGE_SIZE)
        .evaluate((entry) => entry.contains(document.activeElement)),
      "Show more did not hand the focus to the first entry it drew"
    ).toBe(true);
  } finally {
    await context.close();
  }
});

const EARLIER_DAY_ENTRIES = 14;

async function seedEarlierDayUnderLastPage(): Promise<{ earlierAt: string; key: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "An earlier day under Show more" });
  const notes: { readonly created_at: string; readonly id: string }[] = [];
  for (let index = 0; index < 2 * PAGE_SIZE + EARLIER_DAY_ENTRIES - 1; index += 1) {
    notes.push(await createMessage(issue.key, { body: `The daemon's note ${index}.` }, asDaemon));
  }
  const earlier = new Set(notes.slice(0, EARLIER_DAY_ENTRIES - 1).map((note) => note.id));
  const oldestLater = notes[EARLIER_DAY_ENTRIES - 1];
  if (oldestLater === undefined) throw new Error(`${issue.key} holds no later note`);
  const earlierAt = new Date(
    new Date(oldestLater.created_at).getTime() - 24 * 60 * 60 * 1_000
  ).toISOString();
  const events = (await getIssueEvents(issue.key, { limit: 200 })).filter(
    (event) =>
      event.type === "issue.created" ||
      (event.type === "message.created" && earlier.has(event.payload.id))
  );
  if (events.length !== EARLIER_DAY_ENTRIES) {
    throw new Error(
      `${issue.key} recorded ${events.length} events of its earlier entries, not ${EARLIER_DAY_ENTRIES}`
    );
  }
  await Promise.all([
    ...[...earlier].map((id) => setCreatedAt("messages", id, earlierAt)),
    ...events.map((event) => setEventCreatedAt(event.id, earlierAt)),
  ]);
  return { earlierAt, key: issue.key };
}

async function showMoreAtViewFoot(
  page: Page,
  more: Locator,
  size: { readonly width: number }
): Promise<void> {
  const view = await historyViewport(page);
  const reached = await boxOf(more, CONTROL_LABELS.show_more);
  await scrollHistoryBy(page, reached.y + reached.height - view.bottom);
  await detailsStandStill(page, "the reader's scroll");
  await expect(more, "the reader's scroll took the focus off Show more").toBeFocused();
  const pressedAt = await boxOf(more, CONTROL_LABELS.show_more);
  expect(
    Math.abs(pressedAt.y + pressedAt.height - view.bottom) <= 1,
    `at ${size.width} px Show more stands at ${Math.round(pressedAt.y)} to ${Math.round(pressedAt.y + pressedAt.height)} px, not at the foot of Details' view at ${Math.round(view.bottom)}, so the row proves nothing`
  ).toBe(true);
}

// SLOW(>=2s): 53 notes written and 14 entries dated a day back, and at each of two widths one load
test("a keyboard press of the history's last Show more leaves the focus in view", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const { earlierAt, key } = await seedEarlierDayUnderLastPage();
  const total = 2 * PAGE_SIZE + EARLIER_DAY_ENTRIES;
  const tabs = 5 * PAGE_SIZE;
  const failures: string[] = [];
  for (const size of [DESKTOP, PHONE]) {
    const context = await reader(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize(size);
      await gotoIssue(page, `/issues/${key}/activity`);
      await expect(marginShell(page), "/activity did not open Details").toBeVisible();
      await newestHistoryEntry(page);
      await historyHeading(page).focus();
      await expect(historyHeading(page), "the history's heading took no focus").toBeFocused();
      const more = historyShowMore(page);
      const entries = historyEntries(page);

      await tabWalk(page, tabs)(
        historyShowMore(page),
        `Tab did not bring the focus to ${CONTROL_LABELS.show_more} before the first press`
      );
      await expect(more).toHaveText(showMoreName(total - PAGE_SIZE));
      await page.keyboard.press("Enter");
      await expect(entries).toHaveCount(2 * PAGE_SIZE);
      await expect
        .poll(
          () => focusInside(entries.nth(PAGE_SIZE)),
          "the first press did not hand the focus to the first entry it drew"
        )
        .toBe(true);

      await tabWalk(page, tabs)(
        historyShowMore(page),
        `Tab did not bring the focus to ${CONTROL_LABELS.show_more} before the last press`
      );
      await expect(more, "the next press does not draw the earlier day's entries").toHaveText(
        showMoreName(EARLIER_DAY_ENTRIES)
      );
      await showMoreAtViewFoot(page, more, size);
      const daysBefore = await historyPanel(page)
        .locator("[data-history-day]")
        .evaluateAll((days) => days.map((day) => day.getAttribute("data-history-day")));
      const pageBefore = await page.evaluate(() => ({ x: window.scrollX, y: window.scrollY }));
      await page.keyboard.press("Enter");
      await expect(entries, "the last press did not draw the earlier day's entries").toHaveCount(
        total
      );
      await expect(more, "Show more stayed with every entry drawn").toHaveCount(0);
      await detailsStandStill(page, `the last ${CONTROL_LABELS.show_more}`);

      const earlierDay = await historyDayOf(page, earlierAt);
      expect(
        daysBefore,
        "the history drew the earlier day before its last press, so the row proves nothing"
      ).not.toContain(earlierDay.date);
      const first = entries.nth(2 * PAGE_SIZE);
      const day = first.locator("xpath=ancestor::li[@data-history-day][1]");
      await expect(
        day,
        "the first entry the last press drew is not of the earlier day"
      ).toHaveAttribute("data-history-day", earlierDay.date);
      await expect(day.locator(":scope > p"), "no line names the earlier day").toHaveText(
        earlierDay.label
      );
      await expect(
        first.locator("xpath=preceding-sibling::*"),
        "the first entry the last press drew is not the first under its day's line"
      ).toHaveCount(0);

      const landed = await first.evaluate((entry) => {
        const active = document.activeElement;
        const box =
          active === null || active === document.body ? null : active.getBoundingClientRect();
        return {
          focus: box === null ? null : { bottom: box.bottom, top: box.top },
          onEntry: entry.contains(active),
          page: { x: window.scrollX, y: window.scrollY },
        };
      });
      const shown = await historyViewport(page);
      const pressed = `at ${size.width} px the last ${CONTROL_LABELS.show_more}`;
      if (!landed.onEntry) {
        failures.push(`${pressed} did not hand the focus to the first entry it drew`);
      }
      if (landed.focus === null) {
        failures.push(`${pressed} left the focus on the page`);
      } else if (landed.focus.top < shown.top - 1 || landed.focus.bottom > shown.bottom + 1) {
        failures.push(
          `${pressed} left the focus at ${Math.round(landed.focus.top)} to ${Math.round(landed.focus.bottom)} px, ${landed.focus.bottom > shown.bottom + 1 ? "below" : "above"} Details' view (${Math.round(shown.top)} to ${Math.round(shown.bottom)})`
        );
      }
      if (landed.page.x !== pageBefore.x || landed.page.y !== pageBefore.y) {
        failures.push(
          `${pressed} scrolled the page from ${pageBefore.x}, ${pageBefore.y} px to ${landed.page.x}, ${landed.page.y}`
        );
      }
    } finally {
      await context.close();
    }
  }
  expect(failures, failures.join("; ")).toEqual([]);
});

const CITED_TITLE = "Cited:";

async function approvalCiting(
  issue: { readonly key: string; readonly primary_artifact_id: string },
  cited: string,
  actor: Parameters<typeof requestApproval>[2]
): Promise<DispatchEvent> {
  const requested = withOpenedAsk(
    await requestApproval(
      issue.primary_artifact_id,
      { summary: `Follows dispatch://${cited} closely.` },
      actor
    )
  );
  const opened = (await getIssueEvents(issue.key, { limit: 100 })).find(
    (event) => event.type === "ask.opened" && event.payload.id === requested.ask.id
  );
  if (opened === undefined) throw new Error(`the seed recorded no ask.opened for ${issue.key}`);
  return opened;
}

async function approvalBeneathNotes(
  issue: { readonly key: string; readonly primary_artifact_id: string },
  cited: string
): Promise<DispatchEvent> {
  const opened = await approvalCiting(issue, cited, { login: "bob" });
  for (let index = 0; index < PAGE_SIZE; index += 1) {
    await createMessage(issue.key, { body: `The daemon's note ${index}.` }, asDaemon);
  }
  return opened;
}

async function seedApprovalUnderFirstPage(): Promise<{
  cited: string;
  key: string;
  seq: number;
  slug: string;
}> {
  await createProject({ key: "CORE", name: "Core" });
  const cited = await createIssue({ project: "CORE", title: "The cited document's issue" });
  const { artifact: notes } = await createIssueArtifact(cited.key, {
    content: "# Notes\n\nWhat the plan follows.\n",
    name: "notes.md",
  });
  await renameArtifact(notes.id, {
    name: `${CITED_TITLE} ${"a name long enough to wrap over several lines of Details ".repeat(3)}`,
  });
  const issue = await createIssue({
    project: "CORE",
    spec: "The plan.",
    title: "An approval request under Show more",
  });
  const opened = await approvalBeneathNotes(issue, `${cited.key}/artifact/${notes.slug}`);
  return { cited: cited.key, key: issue.key, seq: opened.seq, slug: notes.slug };
}

// SLOW(>=2s): two issues, a document written and renamed, an approval request and 20 notes
test("a keyboard press of the history's Show more keeps the reference link it focused wholly in Details' view as the link's target's long name lands and wraps it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const seeded = await seedApprovalUnderFirstPage();
  for (const size of [DESKTOP, PHONE]) {
    const context = await reader(browser, "alice");
    const names = Promise.withResolvers<void>();
    try {
      const page = await context.newPage();
      await page.setViewportSize(size);
      for (const read of [
        "**/api/v1/reference-targets?**",
        `**/api/v1/issues/${seeded.cited}/summary`,
      ]) {
        await page.route(read, async (route) => {
          await names.promise;
          await route.continue();
        });
      }
      await gotoIssue(page, `/issues/${seeded.key}/activity`);
      await expect(marginShell(page), "/activity did not open Details").toBeVisible();
      await newestHistoryEntry(page);
      const more = historyShowMore(page);
      await more.focus();
      await showMoreAtViewFoot(page, more, size);

      await page.keyboard.press("Enter");
      const first = historyEntries(page).nth(PAGE_SIZE);
      await expect(
        first,
        "the press did not draw the approval request's line first, so the row proves nothing"
      ).toHaveAttribute("data-event-seq", String(seeded.seq));
      const link = first.locator(
        `.dispatch-markdown a[href="/issues/${seeded.cited}/artifacts/${seeded.slug}"]`
      );
      await expect(
        link,
        `at ${size.width} px the press did not hand the focus to the reference in the line it drew first`
      ).toBeFocused();
      await detailsStandStill(page, `the press of ${CONTROL_LABELS.show_more}`);
      await expect(
        link,
        "the cited document's name landed before the press, so the row proves nothing"
      ).not.toContainText(CITED_TITLE);
      const handed = (await boxOf(link, "the focused link")).y;

      names.resolve();
      await expect(link, "the cited document's name never landed").toContainText(CITED_TITLE);
      await detailsStandStill(page, "the cited document's name landing");
      const landed = await link.evaluate((element) => {
        const at = element.getBoundingClientRect();
        return {
          bottom: at.bottom,
          focused: element === document.activeElement,
          height: at.height,
          top: at.top,
        };
      });
      const shown = await historyViewport(page);
      expect(
        handed + landed.height > shown.bottom + 1,
        `at ${size.width} px the link, ${Math.round(landed.height)} px tall once its target's name landed, fits under the top the hand-on left it at (${Math.round(handed)} px, the view ending at ${Math.round(shown.bottom)}), so the row proves nothing`
      ).toBe(true);
      expect(landed.focused, `at ${size.width} px the focus left the link`).toBe(true);
      expect(
        landed.top >= shown.top - 1 && landed.bottom <= shown.bottom + 1,
        `at ${size.width} px once the cited document's name landed, the focused link stood at ${Math.round(landed.top)} to ${Math.round(landed.bottom)} px, out of Details' view (${Math.round(shown.top)} to ${Math.round(shown.bottom)})`
      ).toBe(true);
    } finally {
      names.resolve();
      await context.close();
    }
  }
});

// SLOW(>=2s): one issue, an approval request and 20 notes written, then a sign-in and history load.
test("the first new history entry keeps focus when its focused reference turns out to be missing", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "The plan.",
    title: "An approval request citing a missing question",
  });
  const missing = crypto.randomUUID();
  const opened = await approvalBeneathNotes(issue, `${issue.key}/ask/${missing}`);
  const context = await reader(browser, "alice");
  const target = Promise.withResolvers<void>();
  try {
    const page = await context.newPage();
    await page.setViewportSize(DESKTOP);
    for (const read of ["**/api/v1/reference-targets?**", `**/api/v1/asks/${missing}`]) {
      await page.route(read, async (route) => {
        await target.promise;
        await route.continue();
      });
    }
    await gotoIssue(page, `/issues/${issue.key}/activity`);
    await newestHistoryEntry(page);
    await historyShowMore(page).press("Enter");

    const first = historyEntries(page).nth(PAGE_SIZE);
    await expect(first, "the request is not the first new entry").toHaveAttribute(
      "data-event-seq",
      String(opened.seq)
    );
    const link = first.locator(`.dispatch-markdown a[href="/issues/${issue.key}/asks/${missing}"]`);
    await expect(link, "Show more did not focus the unresolved reference").toBeFocused();
    target.resolve();
    await expect(link, "the missing reference is still a link").toHaveCount(0);
    await expect
      .poll(() => first.evaluate((entry) => entry.contains(document.activeElement)), {
        message: "the first new history entry lost focus when the reference disappeared",
      })
      .toBe(true);
  } finally {
    target.resolve();
    await context.close();
  }
});

// SLOW(>=2s): 205 status moves written, one load of the history read down to its last page, and
test("Show more whose page lands after a live update took away the control the reader moved to leaves the focus on the body @webkit", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" });
  const parent = await createIssue({ project: "CORE", title: "The parent the reader moves to" });
  const issue = await createIssue({
    parent: parent.key,
    project: "CORE",
    title: "Show more under a live update",
  });
  await writeStatusMoves(issue.key, 205);
  const events = await allEvents(issue.key);

  const context = await reader(browser, "alice");
  const pageGoes = Promise.withResolvers<void>();
  try {
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${issue.key}/activity`);
    await expect(marginShell(page), "/activity did not open Details").toBeVisible();
    await newestHistoryEntry(page);
    await readHistoryDown(
      page,
      issue.key,
      events.length,
      (control) => control.dispatchEvent("click"),
      "reads"
    );
    let pageReads = 0;
    await page.route(
      (url) => isOlderPageRead(url, issue.key),
      async (route) => {
        pageReads += 1;
        await pageGoes.promise;
        await route.fallback().catch(() => undefined);
      }
    );
    const showMore = historyNextPage(page);
    await showMore.focus();
    const pressed = await showMore.elementHandle();
    if (pressed === null) throw new Error("the history draws no Show more that reads a page");
    await page.keyboard.press("Enter");
    await expect
      .poll(() => pageReads, { message: "Show more read no next page" })
      .toBeGreaterThan(0);
    expect(
      await pressed.evaluate((control) => control === document.activeElement),
      "Show more lost the focus while its page was read"
    ).toBe(true);

    await liveUpdateTakesTheParentLink(page, issue.key, parent.key);
    await detailsStandStill(page, "the live update");
    const places = await viewPlaces(page, "[data-history-entry]", "data-history-entry");
    const before = await places();

    const drawnSeqs = () =>
      historyEntries(page).evaluateAll((items) =>
        items.map((item) => Number(item.getAttribute("data-event-seq"))).filter((seq) => seq > 0)
      );
    const oldestDrawn = Math.min(...(await drawnSeqs()));
    pageGoes.resolve();
    await expect
      .poll(async () => Math.min(...(await drawnSeqs())), {
        message: `${CONTROL_LABELS.show_more} drew no older entry once its page landed`,
      })
      .toBeLessThan(oldestDrawn);
    await expectViewStillOnBody(page, places, before, "Show more's page landed");
  } finally {
    pageGoes.resolve();
    await context.close();
  }
});

// SLOW(>=2s): 205 status moves written, one load of the history read down to its last page, and
test("a pointer press of Show more, as Safari makes it, while its page is read keeps the hand-on to the first entry the page draws @webkit", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const issue = await seedStatusMoves("Show more pressed twice", 205);
  const events = await allEvents(issue.key);

  const context = await reader(browser, "alice");
  const pageGoes = Promise.withResolvers<void>();
  try {
    const page = await context.newPage();
    await gotoIssue(page, `/issues/${issue.key}/activity`);
    await expect(marginShell(page), "/activity did not open Details").toBeVisible();
    await newestHistoryEntry(page);
    await readHistoryDown(
      page,
      issue.key,
      events.length,
      (control) => control.dispatchEvent("click"),
      "reads"
    );
    let pageReads = 0;
    await page.route(
      (url) => isOlderPageRead(url, issue.key),
      async (route) => {
        pageReads += 1;
        await pageGoes.promise;
        await route.fallback().catch(() => undefined);
      }
    );
    const drawn = await historyEntries(page).count();
    await historyNextPage(page).focus();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => pageReads, { message: "Show more read no next page" })
      .toBeGreaterThan(0);
    const reading = historyPanel(page).locator('button[aria-busy="true"]');
    await expect(reading, "Show more lost the focus while its page was read").toBeFocused();

    await safariPress(reading, { force: true });
    await expect(
      historyPanel(page),
      "Safari's press of Show more left the focus off the history's box"
    ).toBeFocused();

    pageGoes.resolve();
    await expect
      .poll(() => historyEntries(page).count(), {
        message: `${CONTROL_LABELS.show_more} drew no entry once its page landed`,
      })
      .toBeGreaterThan(drawn);
    await expect
      .poll(
        () =>
          historyEntries(page)
            .nth(drawn)
            .evaluate(
              (entry, controls) =>
                (entry.querySelector(controls) ?? entry) === document.activeElement,
              ENTRY_CONTROLS
            ),
        {
          message:
            "a pointer press of Show more, as Safari makes it, while its page was read left the focus off the first control of the first entry the page drew",
        }
      )
      .toBe(true);
  } finally {
    pageGoes.resolve();
    await context.close();
  }
});

const FILED_LATER = "LATE-1";

const CITED_BY_REQUEST = "Cited by the approval request";

// SLOW(>=2s): three issues, an approval request and 20 notes written, a sign-in, one load of the
test("a link Show more focused that a live update draws again with its words keeps the focus on the link's new copy and scrolls nothing", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "LATE", name: "Late" });
  const cited = await createIssue({ project: "CORE", title: CITED_BY_REQUEST });
  const issue = await createIssue({
    project: "CORE",
    spec: "The plan.",
    title: "A question drawn again under Show more",
  });
  const requested = withOpenedAsk(
    await requestApproval(
      issue.primary_artifact_id,
      { summary: `Follows dispatch://${cited.key} closely, and ${FILED_LATER} once it is filed.` },
      { login: "bob" }
    )
  );
  const opened = (await getIssueEvents(issue.key, { limit: 100 })).find(
    (event) => event.type === "ask.opened" && event.payload.id === requested.ask.id
  );
  if (opened === undefined) throw new Error(`the seed recorded no ask.opened for ${issue.key}`);
  for (let index = 0; index < PAGE_SIZE; index += 1) {
    await createMessage(issue.key, { body: `The daemon's note ${index}.` }, asDaemon);
  }

  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize(DESKTOP);
    const unfiledRead = page.waitForResponse(
      (response) => new URL(response.url()).pathname === `/api/v1/issues/${FILED_LATER}/summary`
    );
    await gotoIssue(page, `/issues/${issue.key}/activity`);
    await expect(marginShell(page), "/activity did not open Details").toBeVisible();
    await newestHistoryEntry(page);
    await historyShowMore(page).press("Enter");

    const first = historyEntries(page).nth(PAGE_SIZE);
    await expect(first, "the request is not the first new entry").toHaveAttribute(
      "data-event-seq",
      String(opened.seq)
    );
    const link = first.locator(`.dispatch-markdown a[href="/issues/${cited.key}"]`);
    await expect(link, "Show more did not focus the reference to the cited issue").toBeFocused();
    const filedLink = first.locator(`a[href="/issues/${FILED_LATER}"]`);
    expect(
      (await unfiledRead).status(),
      `${FILED_LATER} was filed before the row filed it, so the row proves nothing`
    ).toBe(404);
    await expect(filedLink, `${FILED_LATER} is a link before it is filed`).toHaveCount(0);
    await expectIssueReference(link, cited);
    await detailsStandStill(page, `the press of ${CONTROL_LABELS.show_more}`);
    await expect(link, "the focus left the link before the live update").toBeFocused();
    const focused = await link.elementHandle();
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    const filed = await createIssue({ project: "LATE", title: "Filed later" });
    expect(filed.key, "the issue filed took a key the question does not name").toBe(FILED_LATER);
    await expect(
      filedLink,
      `the question's words were not drawn again with ${FILED_LATER} as a link`
    ).toHaveCount(1);
    expect(
      await focused?.evaluate((element) => element.isConnected),
      "the focused link stayed in the page as the words were drawn again, so the row proves nothing"
    ).toBe(false);
    await expect(first, "the request's entry left the history").toHaveAttribute(
      "data-event-seq",
      String(opened.seq)
    );
    await expect(
      link,
      "the focus did not stay on the cited issue's link as the words were drawn again"
    ).toBeFocused();
    await nextFrames(page);
    await expect(
      link,
      "the focus left the cited issue's link a frame after the words were drawn again"
    ).toBeFocused();
    expect(
      await offsets(),
      "the page or a box in it scrolled as the words were drawn again"
    ).toEqual(before);
  } finally {
    await context.close();
  }
});

function longTurnBody(parts: number): string {
  return Array.from({ length: parts }, (_, part) => `Part ${part}: ${TURN_PARAGRAPH}`).join("\n\n");
}

async function verifyGapDetection(
  browser: Browser,
  viewport?: { height: number; width: number }
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Attention test" });
  const comments: { readonly created_at: string; readonly id: string }[] = [];
  for (let index = 0; index < 20; index += 1) {
    comments.push(
      await createComment(issue.key, { body: `Gap comment ${index}` }, attentionSession)
    );
  }
  const newest = comments.at(-1);
  if (newest === undefined) throw new Error("the seed made no comment");
  const events = await getIssueEvents(issue.key, { limit: 200 });
  const dayOld = comments.slice(0, 10);
  const yesterdayMs = Date.now() - 24 * 60 * 60 * 1_000;
  const yesterday = new Date(yesterdayMs).toISOString();
  const backDatedAt = new Map(
    dayOld.map((comment, index) => [
      comment.id,
      new Date(yesterdayMs + (index + 1) * 1_000).toISOString(),
    ])
  );
  await Promise.all([
    ...[...backDatedAt].map(([id, at]) => setCreatedAt("comments", id, at)),
    ...events
      .filter((event) => event.type === "issue.created")
      .map((event) => setEventCreatedAt(event.id, yesterday)),
    ...events.flatMap((event) => {
      if (event.type !== "comment.created") return [];
      const at = backDatedAt.get(event.payload.id);
      return at === undefined ? [] : [setEventCreatedAt(event.id, at)];
    }),
  ]);
  await putIssueState(issue.key, { last_read_seq: 10_000 }, { login: "alice" });
  const twelfth = events.find(
    (event) => event.type === "comment.created" && event.payload.id === comments[11]?.id
  )?.seq;
  if (twelfth === undefined) throw new Error("the seed recorded no twelfth comment");

  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    if (viewport !== undefined) {
      await page.setViewportSize(viewport);
    }
    await openHistory(page, issue.key, newest);
    const divider = historyPanel(page).getByRole("listitem", {
      name: CONTROL_LABELS.history_unread,
    });
    await expect(divider).toHaveCount(0);
    const backDated = await historyDayOf(page, yesterday);
    await expect(
      historyPanel(page)
        .locator(`[data-history-day="${backDated.date}"]`)
        .getByText("Gap comment 0", { exact: true })
    ).toBeVisible();
    await handsOff(page);

    const clip = await historyViewport(page);
    const gap = await page.evaluate((clipBox) => {
      const entries = [
        ...document.querySelectorAll<HTMLElement>(
          '[data-testid="issue-history"] [data-history-entry]'
        ),
      ];
      const gaps = [];
      for (let index = 0; index < entries.length - 1; index += 1) {
        const upper = entries[index]?.getBoundingClientRect();
        const lower = entries[index + 1]?.getBoundingClientRect();
        if (upper !== undefined && lower !== undefined && lower.top > upper.bottom) {
          gaps.push({
            fromCenter: (upper.bottom + lower.top) / 2 - (clipBox.top + clipBox.bottom) / 2,
            index,
            lowerEntry: entries[index + 1]?.getAttribute("data-history-entry"),
          });
        }
      }
      if (gaps.length === 0) {
        return null;
      }
      const middle = entries.length / 2;
      gaps.sort((left, right) => Math.abs(left.index - middle) - Math.abs(right.index - middle));
      return gaps[0];
    }, clip);
    if (
      gap === null ||
      gap === undefined ||
      gap.lowerEntry === undefined ||
      gap.lowerEntry === null
    ) {
      throw new Error("no gap found between adjacent history entries");
    }

    await scrollHistoryBy(page, gap.fromCenter);
    const centre = await page.evaluate(
      ({ clipBox, root }) => {
        const history = document.querySelector(root);
        if (history === null) {
          return null;
        }
        const rect = history.getBoundingClientRect();
        const x = rect.left + rect.width / 2;
        const visibleTop = Math.max(rect.top, clipBox.top);
        const visibleBottom = Math.min(rect.bottom, clipBox.bottom);
        return { x, y: (visibleTop + visibleBottom) / 2 };
      },
      { clipBox: await historyViewport(page), root: HISTORY }
    );
    if (centre === null) {
      throw new Error("could not locate the history");
    }
    const centreHitsEntry = await page.evaluate((point) => {
      const element = document.elementFromPoint(point.x, point.y);
      return element !== null && element.closest("[data-history-entry]") !== null;
    }, centre);
    expect(centreHitsEntry).toBe(false);

    const lowerEntry = historyPanel(page).locator(`[data-history-entry="${gap.lowerEntry}"]`);
    const before = (await lowerEntry.boundingBox())?.y;
    expect(before, `the entry below the gap, ${gap.lowerEntry}, has no box`).toBeDefined();
    await putIssueState(issue.key, { last_read_seq: twelfth }, { login: "alice" });
    await focusAfterStaleness(page);

    await expect(divider).toHaveCount(1);
    await expect.poll(async () => (await lowerEntry.boundingBox())?.y).toBe(before);
  } finally {
    await context.close();
  }
}

test("a read mark moving under a reader parked in a history gap keeps the lower entry fixed", async ({
  browser,
}) => {
  await verifyGapDetection(browser);
});

test("a read mark moving in a narrow history keeps the lower entry fixed", async ({ browser }) => {
  await verifyGapDetection(browser, { height: 1024, width: 768 });
});

// SLOW(>=2s): two handoff versions written, a sign-in and one load of the history.
test("each handoff in the history is drawn open, and the reader folds it", async ({ browser }) => {
  const key = await seedHandoffs();

  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    await gotoIssue(page, `/issues/${key}/activity`);
    await handoffLinesDrawn(page, key);
    for (const [version, summary] of [
      [2, "Second pass, review addressed"],
      [1, "First pass"],
    ] as const) {
      const line = handoffLine(page, version);
      await expect(
        line.locator('[data-handoff-field="summary"]'),
        "the handoff is not drawn open"
      ).toBeVisible();
      await expect(line.locator('[data-handoff-field="summary"]')).toHaveText(
        new RegExp(`${summary}$`, "u")
      );
      const proof = line.locator('[data-handoff-field="proof"]');
      await expect(proof, `version ${version}'s proof entries are not drawn`).toHaveCount(2);
      await expect(proof.last()).toBeVisible();
      await expect(line.getByRole("button", { name: CONTROL_LABELS.hide_fields })).toHaveAttribute(
        "aria-expanded",
        "true"
      );
    }

    const v2 = handoffLine(page, 2);
    await v2.getByRole("button", { name: CONTROL_LABELS.hide_fields }).click();
    await expect(
      v2.locator("[data-handoff-field]"),
      "a press on the handoff's fold control did not fold it"
    ).toHaveCount(0);
    await expect(v2.getByRole("button", { name: CONTROL_LABELS.show_fields })).toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await expect(
      handoffLine(page, 1).locator('[data-handoff-field="summary"]'),
      "folding one handoff folded another"
    ).toBeVisible();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): 44 messages written, a sign-in and one load of the history.
test("the history draws 20 entries at a time and its control says how many are left", async ({
  browser,
}) => {
  const { issue, newest } = await seedMessages("Twenty at a time", 44);
  const created = (await allEvents(issue.key)).find((event) => event.type === "issue.created");
  if (created === undefined) throw new Error(`${issue.key} recorded no issue.created`);

  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    await openHistory(page, issue.key, newest);
    const entries = historyEntries(page);
    await expect(entries, "the history drew 45 entries, not 20").toHaveCount(PAGE_SIZE);
    const more = historyShowMore(page);
    await expect(more, "Show more does not say that 25 entries are left").toHaveText(
      showMoreName(25)
    );

    await more.click();
    await page.mouse.move(0, 0);
    await expect(entries, "a press of Show more did not draw the next 20").toHaveCount(40);
    await expect(
      entries.first(),
      "a press of Show more took the first entries away"
    ).toHaveAttribute("data-history-entry", `thread:${newest.id}`);
    await expect(more, "Show more does not say that 5 entries are left").toHaveText(
      showMoreName(5)
    );

    await more.click();
    await expect(entries, "a second press of Show more did not draw the last 5").toHaveCount(45);
    await expect(
      entries.last(),
      "the issue's creation is not the last entry drawn"
    ).toHaveAttribute("data-event-seq", String(created.seq));
    await expect(more, "Show more stayed with every entry drawn").toHaveCount(0);
  } finally {
    await context.close();
  }
});

const asCorrector = {
  actor: {
    id: "e2e-history-corrector",
    kind: "session" as const,
    origin: { session_title: "Corrections agent" },
  },
  as: "agent" as const,
};

// SLOW(>=2s): a post written and edited, a thread written and its reply deleted, a sign-in and
test("a history turn carries the marks of a post its author corrected", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Corrected turns" });
  const post = await createComment(issue.key, { body: "The build runs at noon." }, asCorrector);
  await editComment(post.id, { body: "Corrected: the build runs at midnight." }, asCorrector);
  const root = await createMessage(
    issue.key,
    { body: "The daemon handed the build to its agent." },
    asDaemon
  );
  const reply = await createMessage(
    issue.key,
    { body: "Words the agent takes back.", in_reply_to: root.id },
    asCorrector
  );
  await deleteMessage(reply.id, asCorrector);

  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    await gotoIssue(page, `/issues/${issue.key}/activity`);
    const head = (turn: Locator) => turn.locator("p", { has: page.locator("[data-history-time]") });

    const edited = historyItem(page, post.id);
    await seededHistoryEntry(page, edited, post.created_at);
    await expect(edited).toContainText("Corrected: the build runs at midnight.");
    await expect(head(edited), "the edited turn carries no edited mark").toHaveText(
      new RegExp(` · ${CONTROL_LABELS.post_edited}$`, "u")
    );

    const deleted = historyItem(page, reply.id);
    await seededHistoryEntry(page, deleted, root.created_at);
    await expect(
      deleted.locator("[data-post-deleted]"),
      "the deleted turn does not read its deleted line"
    ).toHaveText(new RegExp(`^${CONTROL_LABELS.post_deleted_by} Corrections agent · \\S`, "u"));
    await expect(historyPanel(page).getByText("Words the agent takes back.")).toHaveCount(0);
    await expect(
      historyPanel(page).locator(`[data-history-reply="${reply.id}"]`),
      "the deleted turn offers Reply"
    ).toHaveCount(0);
    await expect(historyItem(page, root.id)).toContainText("The daemon handed the build");
    await expect(head(historyItem(page, root.id))).not.toContainText(
      ` · ${CONTROL_LABELS.post_edited}`
    );
    await expect(historyPanel(page).locator("[data-post-deleted]")).toHaveCount(1);
  } finally {
    await alice.close();
  }
});

test("the panel lists an issue's people and its Legion agents, running or not", async ({
  browser,
}) => {
  const { issueKey } = await seedCollaboratorsFixture();
  const alice = await reader(browser, "alice");

  try {
    const page = await alice.newPage();
    await gotoIssue(page, `/issues/${issueKey}/collaborators`);
    const collaborators = marginShell(page).getByRole("region", {
      exact: true,
      name: PROPERTY_LABELS.collaborators,
    });
    await expect(countControl(page, "collaborators")).toHaveAttribute("aria-expanded", "true");

    const people = collaborators.getByRole("region", { name: "People" });
    await expect(people.getByRole("listitem").filter({ hasText: "alice" })).toContainText(
      CONTROL_LABELS.collaborator_reasons.assignee
    );
    await expect(people.getByRole("listitem").filter({ hasText: "bob" })).toContainText(
      CONTROL_LABELS.collaborator_reasons.posted
    );

    const legion = collaborators.getByRole("region", { name: "Legion agents" });
    await expect(legion.getByRole("heading", { level: 3 })).toHaveText([
      "implementer",
      "tester",
      "reviewer",
    ]);
    const reviewers = legion.getByRole("region", { name: "reviewer" });
    const reviewerNames = reviewers.locator("[data-collaborator] [data-agent-name]");
    await expect(reviewerNames).toHaveCount(2);
    expect(
      await reviewerNames.evaluateAll((nodes) =>
        nodes.map((node) => node.getAttribute("data-agent-name"))
      )
    ).toEqual([newReviewer, oldReviewer]);
    const rowOf = (sessionId: string) =>
      reviewers
        .getByRole("listitem")
        .filter({ has: page.locator(collaboratorRowNameSelector(sessionId)) });
    await expect(rowOf(oldReviewer).locator(`[data-replaced-by="${newReviewer}"]`)).toContainText(
      `replaced by Legion reviewer · ${issueKey}`
    );
    await expect(rowOf(newReviewer).locator("[data-replaced-by]")).toHaveCount(0);

    const agentRowName = (sessionId: string) =>
      legion.locator(collaboratorRowNameSelector(sessionId));
    await expect(agentRowName(liveTester)).toHaveAttribute("data-agent-state", "running");
    await expect(agentRowName(liveTester).getByRole("img", { name: "Running" })).toBeVisible();
    for (const stopped of [oldReviewer, newReviewer, oldImplementer]) {
      await expect(agentRowName(stopped)).toHaveAttribute("data-agent-state", "not-running");
      await expect(agentRowName(stopped).getByRole("img", { name: "Not running" })).toBeVisible();
    }

    await assertPageFits(page);
    await page.setViewportSize({ height: page.viewportSize()?.height ?? 800, width: 390 });
    await expect(agentRowName(oldReviewer)).toBeVisible();
    await assertPageFits(page);

    await agentRowName(oldReviewer).getByRole("link").click();
    await expect(page).toHaveURL(`/agents/${oldReviewer}/live`);
    await expect(
      page.getByRole("heading", { level: 1 }).locator(`[data-agent-name="${oldReviewer}"]`)
    ).toBeVisible();
    await page.goBack();
    await page.mouse.move(0, 0);
    await agentRowName(oldImplementer).getByRole("link").click();
    await expect(page).toHaveURL(`/agents/${oldImplementer}/live`);
    await expect(
      page.getByRole("heading", { level: 1 }).locator(`[data-agent-name="${oldImplementer}"]`)
    ).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("the panel lists the issue's Legion agents while the Envoy listener is unreachable", async ({
  browser,
}) => {
  const { issueKey } = await seedCollaboratorsFixture();
  await setListsState("down");
  const alice = await reader(browser, "alice");

  try {
    const page = await alice.newPage();
    const collaborators = answerTo(page, "GET", `/api/v1/issues/${issueKey}/collaborators`);
    await gotoIssue(page, `/issues/${issueKey}/collaborators`);
    const panel = marginShell(page).getByRole("region", {
      exact: true,
      name: PROPERTY_LABELS.collaborators,
    });
    await expectCollaboratorsWhileListenerDown(collaborators, issueKey, panel);

    const people = panel.getByRole("region", { name: "People" });
    await expect(people.getByRole("listitem").filter({ hasText: "alice" })).toContainText(
      CONTROL_LABELS.collaborator_reasons.assignee
    );
    await expect(people.getByRole("listitem").filter({ hasText: "bob" })).toContainText(
      CONTROL_LABELS.collaborator_reasons.posted
    );
  } finally {
    await alice.close();
  }
});

const asker = {
  actor: {
    id: "e2e-asked-of-asker",
    kind: "session" as const,
    origin: { session_title: "Planner" },
  },
  as: "agent" as const,
};

function handOnControl(scope: Locator | Page, askId: string): Locator {
  return scope
    .locator(`[data-ask-hand-on="${askId}"]`)
    .getByRole("button", { name: "Hand this question to" });
}

function cardHandOn(card: Locator): Locator {
  return card.locator("[data-ask-menu-button]");
}

async function handTo(control: Locator, login: string): Promise<void> {
  await control.click();
  const person = handOnPerson(
    control.page().getByRole("listbox", { name: "Hand this question to options" }),
    login
  );
  await expect(person).toHaveCount(1);
  await expect(person).toHaveAttribute("aria-selected", "false");
  await person.click();
}

function bandHeadings(page: Page): Locator {
  return inboxList(page).locator("h2 button");
}

async function handsOff(page: Page): Promise<void> {
  await page.evaluate(() => {
    if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
  });
  await page.mouse.move(2, 2);
}

// SLOW(>=2s): one hand-on read on nine surfaces at once - two Inboxes, two Agents pages, two
test("a person hands an ask to another person and it moves between the two Inboxes", async ({
  browser,
}, testInfo) => {
  test.setTimeout(240_000);
  await setLiveSessions([{ session_id: asker.actor.id, title: "Planner" }]);
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });

  const hers = await createIssue({ project: "CORE", title: "Alice's rollout" }, { login: "alice" });
  expect(hers.assignee).toBe("alice");
  const moved = await createAsk(hers.key, { question: "Which rollout flag?" }, asker);
  const stays = await createAsk(hers.key, { question: "Which region goes first?" }, asker);
  const his = await createIssue({ project: "CORE", title: "Bob's migration" }, { login: "bob" });
  expect(his.assignee).toBe("bob");
  await createAsk(his.key, { question: "Drop the legacy column?" }, asker);

  const runbook = await createProjectDocument(
    "CORE",
    { content: "# Runbook\n\nRestart, reseed, reopen.\n", name: "Runbook" },
    asker
  );
  const docAsk = await createArtifactAsk(
    runbook.artifact.id,
    { question: "Keep the runbook in the repository?" },
    asker
  );
  const blocked = await createIssue(
    {
      project: "CORE",
      spec: ':::ask{#rollout-decision urgency="med" multiple="false"}\nShip on Friday?\n\n- Ship\n- Hold\n:::\n',
      title: "Blocked decision",
    },
    asker
  );
  expect(blocked.assignee).toBe("carol");
  const blockAsk = await indexedBlockAsk(blocked.key, "rollout-decision");

  let alice: BrowserContext | undefined;
  let bob: BrowserContext | undefined;
  let aliceNew: BrowserContext | undefined;
  let bobNew: BrowserContext | undefined;
  try {
    alice = await asUser(browser, "alice");
    bob = await asUser(browser, "bob");
    aliceNew = await reader(browser, "alice");
    bobNew = await reader(browser, "bob");
    const alicePage = await alice.newPage();
    await alicePage.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });
    const bobPage = await bob.newPage();
    await bobPage.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });
    const aliceIssue = await aliceNew.newPage();
    await aliceIssue.setViewportSize(DESKTOP);
    const aliceAgents = await alice.newPage();
    const bobAgents = await bob.newPage();

    await alicePage.goto("/?group=waiting-on");
    await bobPage.goto("/?group=waiting-on");
    const aliceCard = await askFacts(aliceIssue, hers.key, moved.id);
    await aliceAgents.goto("/agents");
    await bobAgents.goto("/agents");

    await expect(inboxRow(alicePage, moved.id)).toBeVisible();
    await expect(alicePage.locator("[data-inbox-row]")).toHaveCount(2);
    await expect(bandHeadings(alicePage)).toHaveText(["Waiting on you (2)"]);
    await expect(alicePage.getByRole("button", { name: /^Blocked on you: 2 items/ })).toBeVisible();
    await expect(
      agentRow(aliceAgents, asker.actor.id).getByRole("link", { name: "Needs you 2" })
    ).toBeVisible();

    await expect(inboxRow(bobPage, moved.id)).toHaveCount(0);
    await expect(bobPage.locator("[data-inbox-row]")).toHaveCount(1);
    await expect(bandHeadings(bobPage)).toHaveText(["Waiting on you (1)"]);
    await expect(bobPage.getByRole("button", { name: /^Blocked on you: 1 item/ })).toBeVisible();
    await expect(
      agentRow(bobAgents, asker.actor.id).getByRole("link", { name: "Needs you 1" })
    ).toBeVisible();

    await alicePage.setViewportSize({ height: 900, width: PHONE_LAYOUT_WIDTH });
    await selectRow(alicePage, moved.id);
    const rowCard = inboxPane(alicePage).getByTestId(`ask-${moved.id}`);
    await expect(cardHandOn(rowCard)).toHaveCount(1);
    await expect(rowCard.getByTestId(`turn-${moved.id}`)).toHaveCount(0);
    await handCardTo(rowCard, "bob");
    await expect(alicePage.locator(`[data-inbox-reading-row="${stays.id}"]`)).toBeVisible();
    await backToList(alicePage);
    await handsOff(alicePage);
    await alicePage.setViewportSize({ height: 900, width: COMPACT_VIEWPORT_WIDTH });

    await expect(inboxRow(alicePage, moved.id)).toHaveCount(0);
    await expect(alicePage.locator("[data-inbox-row]")).toHaveCount(1);
    await expect(bandHeadings(alicePage)).toHaveText(["Waiting on you (1)"]);
    await expect(alicePage.getByRole("button", { name: /^Blocked on you: 1 item/ })).toBeVisible();
    await expect(
      agentRow(aliceAgents, asker.actor.id).getByRole("link", { name: "Needs you 1" })
    ).toBeVisible();

    await expect(inboxRow(bobPage, moved.id)).toBeVisible();
    await expect(bobPage.locator("[data-inbox-row]")).toHaveCount(2);
    await expect(bandHeadings(bobPage)).toHaveText(["Waiting on you (2)"]);
    await expect(bobPage.getByRole("button", { name: /^Blocked on you: 2 items/ })).toBeVisible();
    await expect(
      agentRow(bobAgents, asker.actor.id).getByRole("link", { name: "Needs you 2" })
    ).toBeVisible();

    for (const [who, page] of [
      ["alice", alicePage],
      ["bob", bobPage],
    ] as const) {
      const shot = testInfo.outputPath(`asked-of-inbox-${who}-${testInfo.project.name}.png`);
      await page.screenshot({ path: shot, fullPage: true });
      await testInfo.attach(`${who}'s Inbox after the hand-on (${testInfo.project.name})`, {
        contentType: "image/png",
        path: shot,
      });
    }

    const handedOn = (await getAsk(moved.id, { login: "alice" })).ask;
    expect(handedOn.asked_of).toBe("bob");
    expect(handedOn.asked_of_by).toBe("alice");
    expect(handedOn.waiting_on_person).toBe("bob");
    await expect(aliceCard).toBeVisible();
    await expect(aliceCard).toContainText("Asked of bob");
    await expect(aliceCard).toContainText("handed on by alice");
    await expect(aliceCard.locator(`time[datetime="${handedOn.asked_of_at}"]`)).toHaveCount(1);

    const bobIssue = await bobNew.newPage();
    await bobIssue.setViewportSize(DESKTOP);
    const bobIssueCard = await askFacts(bobIssue, hers.key, moved.id);
    await expect(bobIssueCard).toBeVisible();
    await expect(bobIssueCard).toContainText("Asked of bob");
    await expect(handOnControl(bobIssueCard, moved.id)).toHaveCount(1);
    await bobIssue.close();

    await selectRow(bobPage, moved.id);
    const paneCard = inboxPane(bobPage).getByTestId(`ask-${moved.id}`);
    await expect(cardHandOn(paneCard)).toHaveCount(1);
    await expect(paneCard.getByTestId(`turn-${moved.id}`)).toHaveCount(0);
    await expect(handOnControl(aliceCard, moved.id)).toHaveCount(1);

    const docPage = await alice.newPage();
    await docPage.goto(`/projects/CORE/documents/${runbook.artifact.slug}`);
    const marginCard = needsYouCards(docPage).getByTestId(`ask-${docAsk.id}`);
    await expect(marginCard).toBeVisible();
    await expect(cardHandOn(marginCard)).toHaveCount(1);
    await docPage.goto(`/issues/${blocked.key}`);
    const block = documentEditor(docPage).locator('[data-dispatch-ask-block="rollout-decision"]');
    const blockCard = block.locator(`article[data-testid="ask-${blockAsk.id}"]`);
    await expect(blockCard).toBeVisible();
    await expect(cardHandOn(blockCard)).toHaveCount(1);
    await docPage.close();

    await createComment(hers.key, { ask_id: moved.id, body: "Which flag do you mean?" });
    await createComment(hers.key, { ask_id: moved.id, body: "The rollout one." }, asker);
    await createComment(
      hers.key,
      { ask_id: moved.id, body: "I will take this one." },
      { login: "bob" }
    );
    await createComment(hers.key, { ask_id: moved.id, body: "Over to you, then." }, asker);

    const aliceReplies = await alice.newPage();
    const bobReplies = await bob.newPage();
    await aliceReplies.goto("/?type=question");
    await bobReplies.goto("/?type=question");
    await expect(inboxRow(aliceReplies, replyRowId(moved.id))).toBeVisible();
    await expect(inboxRow(bobReplies, replyRowId(moved.id))).toHaveCount(0);

    await handCardTo(paneCard, "alice");
    await handsOff(bobPage);
    await expect
      .poll(async () => (await getAsk(moved.id, { login: "alice" })).ask.asked_of ?? null)
      .toBeNull();
    expect((await getAsk(moved.id, { login: "alice" })).ask.waiting_on_person).toBe("alice");
    await expect(inboxRow(bobPage, moved.id)).toHaveCount(0);
    await expect(inboxRow(alicePage, moved.id)).toBeVisible();
    await expect(inboxRow(bobReplies, replyRowId(moved.id))).toBeVisible();
    await expect(inboxRow(aliceReplies, replyRowId(moved.id))).toHaveCount(0);
    await aliceReplies.close();
    await bobReplies.close();

    const issueControl = handOnControl(aliceCard, moved.id);
    await handTo(issueControl, "bob");
    await expect(inboxRow(bobPage, moved.id)).toBeVisible();
    await expect(inboxRow(alicePage, moved.id)).toHaveCount(0);
    await handTo(issueControl, "alice");
    await expect
      .poll(async () => (await getAsk(moved.id, { login: "alice" })).ask.asked_of ?? null)
      .toBeNull();
    await expect(inboxRow(alicePage, moved.id)).toBeVisible();
    await expect(inboxRow(bobPage, moved.id)).toHaveCount(0);

    await handTo(issueControl, "bob");
    await expect(inboxRow(bobPage, moved.id)).toBeVisible();
    await selectRow(bobPage, moved.id);
    const bobCard = inboxPane(bobPage).getByTestId(`ask-${moved.id}`);
    await bobCard.getByLabel("Your answer").fill("Read DISPATCH_ROLLOUT_FLAG.");
    await bobCard.getByRole("button", { name: "Answer", exact: true }).click();
    await handsOff(bobPage);
    await expect
      .poll(async () => (await getAsk(moved.id, { login: "bob" })).ask.state)
      .toBe("answered");
    await expect(aliceCard).toHaveAttribute("data-focused-node", moved.id);
    await expect(
      handOnControl(aliceCard, moved.id),
      "the hand-on control stayed on an answered question"
    ).toHaveCount(0);
    await expect
      .poll(async () => {
        await unfoldEveryBranch(aliceIssue);
        return (await nodeRow(aliceIssue, moved.id).first().textContent()) ?? "";
      }, "the ask's row never drew its answer with its branch open")
      .toContain("Read DISPATCH_ROLLOUT_FLAG.");
    await expect(nodeRow(aliceIssue, moved.id).first()).toContainText("bob");
    await expect(inboxRow(bobPage, moved.id)).toHaveCount(0);
    await expect(inboxRow(alicePage, moved.id)).toHaveCount(0);
  } finally {
    await alice?.close();
    await bob?.close();
    await aliceNew?.close();
    await bobNew?.close();
  }
});

function printedRows(stdout: string): string[] {
  return stdout.split("\n").filter((line) => line.startsWith("- "));
}

function rowFor(stdout: string, askId: string): string {
  const rows = printedRows(stdout);
  const row = rows.find((line) => (line.split(" · ").at(-1) ?? "").includes(askId));
  expect(row, `no open-asks row names ${askId}: ${rows.join(" | ")}`).toBeDefined();
  return row ?? "";
}

function printedCounts(stdout: string): { agent: number; human: number; total: number } {
  const number = (pattern: RegExp): number => {
    const found = pattern.exec(stdout);
    expect(found, `${pattern.source} is not in: ${stdout}`).not.toBeNull();
    return Number(found?.[1] ?? -1);
  };
  return {
    agent: number(/^Waiting on agent \((\d+)\):$/m),
    human: number(/^Waiting on human \((\d+)\):$/m),
    total: number(/^(\d+) unanswered asks? (?:you authored|on the [A-Z][A-Z0-9]* project's)/m),
  };
}

function askedId(stdout: string): string {
  const id = /^Asked ([0-9a-f-]{36}) on /m.exec(stdout)?.[1];
  expect(id, `dispatch ask printed no ask id: ${stdout}`).toBeDefined();
  return id ?? "";
}

// SLOW(>=2s): five cold `bun` starts of the real `dispatch` command, each its own process,
test("open-asks names the person each ask waits on, before and after a hand-on", async ({
  browser,
}, testInfo) => {
  test.skip(testInfo.project.name !== "chromium", "the command runs outside the browser");
  test.setTimeout(240_000);
  await createProject({ key: "CORE", name: "Core" }, { login: "carol" });
  const issue = await createIssue(
    { project: "CORE", title: "Ship the rollout flag" },
    { login: "alice" }
  );
  expect(issue.assignee).toBe("alice");
  const runbook = await createProjectDocument("CORE", {
    content: "# Runbook\n\nRestart, reseed, reopen.\n",
    name: "Runbook",
  });

  const home = mkdtempSync(join(tmpdir(), "dispatch-asked-of-open-asks-"));
  const bob = await reader(browser, "bob");
  try {
    const opened = await runDispatch(
      [
        "ask",
        "--issue",
        issue.key,
        "--question",
        "The rollout reads one flag name and the runbook names another. Which one ships?",
      ],
      home
    );
    expect(opened.code, `${opened.stdout}${opened.stderr}`).toBe(0);
    const issueAsk = askedId(opened.stdout);

    const onDocument = await runDispatch(
      [
        "ask",
        "--project",
        "CORE",
        "--artifact",
        runbook.artifact.slug,
        "--question",
        "The runbook is the only copy of the restart steps. Keep it in the repository?",
      ],
      home
    );
    expect(onDocument.code, `${onDocument.stdout}${onDocument.stderr}`).toBe(0);
    const documentAsk = askedId(onDocument.stdout);

    const own = await runDispatch(["open-asks"], home);
    expect(own.code, `${own.stdout}${own.stderr}`).toBe(0);
    expect(rowFor(own.stdout, issueAsk)).toContain(" · asked of alice · ");
    expect(rowFor(own.stdout, documentAsk)).toContain(" · asked of carol · ");
    expect(printedCounts(own.stdout)).toEqual({ agent: 0, human: 2, total: 2 });

    const project = await runDispatch(["open-asks", "--project", "CORE"], home);
    expect(project.code, `${project.stdout}${project.stderr}`).toBe(0);
    expect(rowFor(project.stdout, issueAsk)).toContain(" · asked of alice · ");
    expect(rowFor(project.stdout, documentAsk)).toContain(" · asked of carol · ");
    expect(printedCounts(project.stdout)).toEqual({ agent: 0, human: 2, total: 2 });

    const page = await bob.newPage();
    await page.setViewportSize(DESKTOP);
    const card = await askFacts(page, issue.key, issueAsk);
    await expect(card, "the focused question's facts name nobody it is asked of").toContainText(
      "Asked of alice"
    );
    await handTo(handOnControl(card, issueAsk), "bob");
    await expect(card).toContainText("Asked of bob");
    await expect
      .poll(async () => (await getAsk(issueAsk, { login: "bob" })).ask.asked_of)
      .toBe("bob");

    const after = await runDispatch(["open-asks"], home);
    expect(after.code, `${after.stdout}${after.stderr}`).toBe(0);
    expect(rowFor(after.stdout, issueAsk)).toContain(" · asked of bob · ");
    expect(rowFor(after.stdout, documentAsk)).toContain(" · asked of carol · ");
    expect(printedCounts(after.stdout)).toEqual({ agent: 0, human: 2, total: 2 });
  } finally {
    await bob.close();
    rmSync(home, { force: true, recursive: true });
  }
});

const SUBSCRIBER = "e2e-details-subscriber";

test("Agents following counts the subscribed agents and requests the unsubscribe of one after Confirm", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Subscribers in Details" });
      await setLiveSessions([{ session_id: SUBSCRIBER, title: "Worker (e2e)" }]);
      await setInterests([
        {
          session_id: SUBSCRIBER,
          topics: [
            `notifications.dispatch.issue.${issue.key}`,
            `notifications.dispatch.issue.${issue.key}.>`,
          ],
        },
      ]);
      return issue.key;
    },
    async (page, key) => {
      await gotoIssue(page, `/issues/${key}`);
      const listed = await openAgentsFollowing(page);
      await expect(listed.getByText("Worker (e2e)", { exact: true })).toBeVisible();
      const following = actionsMenu(page)
        .getByRole("menuitem")
        .filter({ hasText: CONTROL_LABELS.agents_following });
      await actionsControl(page).click();
      await expect(
        following,
        "Agents following does not count the one subscribed agent"
      ).toHaveText(`${CONTROL_LABELS.agents_following} (1)`);
      await page.keyboard.press("Escape");

      await listed.getByRole("button", { name: "Unsubscribe" }).click();
      const dialog = page.getByRole("dialog", { name: "Unsubscribe" });
      await expect(dialog, "Unsubscribe asked for no Confirm").toBeVisible();
      await expect(dialog).toContainText(
        `Unsubscribe Worker (e2e) from ${key}? The agent's program ends the subscription when it gets your request, and tells the agent.`
      );
      expect(
        (await getUnsubscribeCalls()).some((call) => call.session_id === SUBSCRIBER),
        "the session was told before Confirm"
      ).toBe(false);
      await dialog.getByRole("button", { name: "Confirm" }).click();

      await expect(listed.getByText("Unsubscribe requested", { exact: true })).toBeVisible();
      await expect(listed.getByRole("button", { name: "Unsubscribe" })).toHaveCount(0);
      await expect(listed).toContainText("the agent's program has not confirmed it yet");
      await actionsControl(page).click();
      await expect(
        following,
        "Agents following stopped counting the agent before its program confirmed"
      ).toHaveText(`${CONTROL_LABELS.agents_following} (1)`);
      await page.keyboard.press("Escape");
      await expect
        .poll(async () =>
          (await getUnsubscribeCalls()).some((call) => call.session_id === SUBSCRIBER)
        )
        .toBe(true);
    }
  );
});

const UNSUBSCRIBED = { session_id: "e2e-details-unsubscribed", title: "Leaving (e2e)" };
const STAYING = { session_id: "e2e-details-staying", title: "Staying (e2e)" };

// SLOW(>=2s): two issues and two subscribed sessions written, one load of the issue, and an
test("an Unsubscribe whose write lands after a live update took away the control the reader moved to leaves the focus on the body", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const parent = await createIssue({
        project: "CORE",
        title: "The parent the reader moves to",
      });
      const issue = await createIssue({
        parent: parent.key,
        project: "CORE",
        title: "Subscribers under a live update",
      });
      await setLiveSessions([UNSUBSCRIBED, STAYING]);
      await setInterests(
        [UNSUBSCRIBED, STAYING].map(({ session_id }) => ({
          session_id,
          topics: [
            `notifications.dispatch.issue.${issue.key}`,
            `notifications.dispatch.issue.${issue.key}.>`,
          ],
        }))
      );
      return { key: issue.key, parent: parent.key };
    },
    async (page, { key, parent }) => {
      await gotoIssue(page, `/issues/${key}`);
      await openDetails(page);
      const listed = await openAgentsFollowing(page);
      const unsubscribeOf = (title: string) =>
        listed
          .getByRole("listitem")
          .filter({ hasText: title })
          .getByRole("button", { name: /^(?:Unsubscribe|Requesting…)$/ });
      const leaving = unsubscribeOf(UNSUBSCRIBED.title);
      const staying = unsubscribeOf(STAYING.title);
      await expect(leaving).toBeVisible();
      await expect(staying).toBeVisible();

      const write = await holdFirstRequest(
        page,
        new RegExp(`/api/v2/issues/${key}/subscribers/${UNSUBSCRIBED.session_id}(\\?|$)`),
        { method: "DELETE" }
      );
      await leaving.focus();
      await page.keyboard.press("Enter");
      const dialog = page.getByRole("dialog", { name: "Unsubscribe" });
      await dialog.getByRole("button", { name: "Confirm" }).click();
      const held = await write.held;
      await expect(dialog).toHaveCount(0);
      await expect(
        leaving,
        "the Confirm dialog did not give the focus back to the Unsubscribe it opened from"
      ).toBeFocused();

      await liveUpdateTakesTheParentLink(page, key, parent);
      await nextFrames(page);
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      await held.continue();
      await expect(leaving, "the unsubscribed agent's Unsubscribe stayed").toHaveCount(0);
      await expect(staying).toBeVisible();
      await expectStillOnBody(page, offsets, before, "the Unsubscribe went");
    }
  );
});

function drawnFacts(facts: Locator): Promise<[string, string][]> {
  return facts
    .locator("dl > div")
    .evaluateAll((all) =>
      all.map((fact): [string, string] => [
        fact.querySelector("dt")?.textContent ?? "",
        fact.querySelector("dd")?.textContent ?? "",
      ])
    );
}

test("the focused node's facts follow the focus, and Details reads nothing more until it opens", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "Facts that follow the focus" });
      const first = await createComment(
        issue.key,
        { body: "The first row's words." },
        { login: "bob" }
      );
      const second = await createComment(
        issue.key,
        { body: "The second row's words." },
        { login: "bob" }
      );
      return { first: first.id, key: issue.key, second: second.id };
    },
    async (page, seeded) => {
      const read: string[] = [];
      page.on("request", (request) => {
        const url = new URL(request.url());
        if (!isReadMarkRead(url, seeded.key)) read.push(url.pathname);
      });
      const settling = await watchLoad(page);
      await expectNothingLater(page, settling, async () => {
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expect(tree(page)).toBeVisible();
      });
      await unfoldEveryBranch(page);
      await focusRow(page, seeded.first);
      await expectNothingLater(page, settling, () => expect(marginShell(page)).toBeHidden());
      for (const path of [
        `/api/v1/issues/${seeded.key}/events`,
        `/api/v1/issues/${seeded.key}/collaborators`,
        "/api/v1/references",
        "/api/v2/reference-rows",
        "/api/v2/reference-row-count",
      ]) {
        expect(read, `the page read ${path} with Details shut`).not.toContain(path);
      }

      await openDetails(page);
      const facts = focusedNodeFacts(page);
      await expect(
        page.getByRole("heading", { exact: true, name: PROPERTY_LABELS.focused_node })
      ).toHaveCount(1);
      await expect(
        marginShell(page).getByRole("heading", { exact: true, name: PROPERTY_LABELS.focused_node })
      ).toHaveCount(1);
      await expect(page.getByTestId("issue-history-newest")).toHaveCount(1);
      await expect(marginShell(page).getByTestId("issue-history-newest")).toHaveCount(1);
      await expect(
        marginShell(page).getByRole("heading", { exact: true, name: CONTROL_LABELS.history })
      ).toHaveCount(1);
      await expect(facts, "the facts are not the row the reader is on").toHaveAttribute(
        "data-focused-node",
        seeded.first
      );
      const kind = [`${CONTROL_LABELS.node_kind}:`, sentenceCase(NODE_TYPE_NAMES.comment)];
      const author = [`${CONTROL_LABELS.written_by}:`, "bob"];
      await expect
        .poll(() => drawnFacts(facts), "the facts do not name the row's kind and who wrote it")
        .toEqual(expect.arrayContaining([kind, author]));
      await expect(facts, "the facts drew the row's first line").not.toContainText(
        "The first row's words."
      );
      const collaboratorsRead = `/api/v1/issues/${seeded.key}/collaborators`;
      await expect(countControl(page, "collaborators")).toHaveAttribute("aria-expanded", "false");
      await expect
        .poll(
          () => read.includes(`/api/v1/issues/${seeded.key}/events`),
          "Details drew the history and read no log"
        )
        .toBe(true);
      expect(read, "opening Details read the collaborators with their list shut").not.toContain(
        collaboratorsRead
      );

      await focusRow(page, seeded.first);
      await page.keyboard.press("j");
      await expect.poll(() => focusedNodeId(page)).toBe(seeded.second);
      await expect(facts, "the facts did not follow the focus to the next node").toHaveAttribute(
        "data-focused-node",
        seeded.second
      );
      await expect
        .poll(() => drawnFacts(facts), "the facts of the next node do not name its kind and author")
        .toEqual(expect.arrayContaining([kind, author]));
      await expect(facts, "the facts drew the next row's first line").not.toContainText(
        "The second row's words."
      );

      await closeDetails(page);
      await openDetails(page);
      await expect(facts).toHaveAttribute("data-focused-node", seeded.second);
      expect(read, "Details read the collaborators with their list shut").not.toContain(
        collaboratorsRead
      );
    },
    { details: "shut" }
  );
});

async function seedAgentsThread(): Promise<{
  key: string;
  message: string;
  messageAt: string;
  newest: { readonly created_at: string; readonly id: string };
}> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The history's addresses" });
  await createComment(issue.key, { body: "A person's comment, a row of the outline." });
  for (let index = 0; index < 12; index += 1) {
    await createMessage(issue.key, { body: `An agent's earlier note ${index}.` }, asDaemon);
  }
  const message = await createMessage(
    issue.key,
    { body: "The agents' turn an address names." },
    asDaemon
  );
  let newest = await createMessage(issue.key, { body: "An agent's later note 0." }, asDaemon);
  for (let index = 1; index < 12; index += 1) {
    newest = await createMessage(issue.key, { body: `An agent's later note ${index}.` }, asDaemon);
  }
  const created = (await getIssueEvents(issue.key, { limit: 200 })).find(
    (event) => event.type === "message.created" && event.payload.id === message.id
  );
  if (created === undefined) throw new Error(`${issue.key} recorded no event of ${message.id}`);
  const yesterday = new Date(Date.now() - 24 * 60 * 60 * 1_000).toISOString();
  await Promise.all([
    setCreatedAt("messages", message.id, yesterday),
    setEventCreatedAt(created.id, yesterday),
  ]);
  return { key: issue.key, message: message.id, messageAt: yesterday, newest };
}

test("t v and t o open Details at the history and at the collaborators, and an agents' turn's address marks it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(
    browser,
    seedAgentsThread,
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expect(tree(page)).toBeVisible();
      await expect(marginShell(page)).toBeHidden();
      await expectOpeningLanded(page);

      await focusThePage(page);
      await page.keyboard.press("t");
      await page.keyboard.press("v");
      await expect(page, "t v did not open the history").toHaveURL(
        new RegExp(`/issues/${seeded.key}/activity$`)
      );
      await expect(marginShell(page)).toBeVisible();
      await expect
        .poll(() => focusInside(historyPanel(page)), "t v did not put the focus in the history")
        .toBe(true);
      await expect(
        historyHeading(page),
        "t v left the history's heading out of view"
      ).toBeInViewport();
      await closeDetails(page);
      await nextFrames(page);
      await expect(
        marginShell(page),
        "Details opened again at /activity after its Close"
      ).toBeHidden();

      const people = propertyGroupHeading(page, "people");
      const collaborators = countControl(page, "collaborators");
      await openDetails(page);
      await expect(people).toHaveAttribute("aria-expanded", "true");
      await people.click();
      await expect(people).toHaveAttribute("aria-expanded", "false");
      await page.reload();
      await issueRead(page);
      await openDetails(page);
      await expect(people, "a reload opened People the reader closed").toHaveAttribute(
        "aria-expanded",
        "false"
      );

      await gotoIssue(page, `/issues/${seeded.key}/collaborators`);
      await expect(people, "/collaborators left People closed").toHaveAttribute(
        "aria-expanded",
        "true"
      );
      await expect(collaborators).toHaveAttribute("aria-expanded", "true");
      await expect(
        collaborators,
        "/collaborators did not focus the Collaborators control"
      ).toBeFocused();

      await people.click();
      await expect(people).toHaveAttribute("aria-expanded", "false");
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await closeDetails(page);
      await expect(marginShell(page)).toBeHidden();
      await expect(
        detailsControl(page),
        "closing Details left the focus off the control that opens it"
      ).toBeFocused();
      await focusThePage(page);
      await page.keyboard.press("t");
      await page.keyboard.press("o");
      await expect(page, "t o did not open the collaborators").toHaveURL(
        new RegExp(`/issues/${seeded.key}/collaborators$`)
      );
      await expect(people, "t o left People closed").toHaveAttribute("aria-expanded", "true");
      await expect(collaborators).toHaveAttribute("aria-expanded", "true");
      await expect(collaborators, "t o did not focus the Collaborators control").toBeFocused();

      await focusThePage(page);
      await page.keyboard.press("?");
      const keys = page.getByRole("dialog", { name: "Keyboard shortcuts" });
      await expect(keys).toBeVisible();
      await expect(keys).toContainText(CONTROL_LABELS.open_history);
      await expect(keys).toContainText(CONTROL_LABELS.open_collaborators);
      await page.keyboard.press("Escape");
      await expect(keys).toBeHidden();

      const dismissed = (await getMyState("alice"))[seeded.key]?.dismissed ?? [];
      await putIssueState(seeded.key, {
        dismissed: [...dismissed, pinnedItemMarker(conversationItemId("message", seeded.message))],
      });

      await gotoIssue(page, `/issues/${seeded.key}/messages/${seeded.message}`);
      await expect(marginShell(page), "the turn's address did not open Details").toBeVisible();
      const turn = historyItem(page, seeded.message);
      await expect(turn, "the turn's address did not mark it").toHaveAttribute(
        "aria-current",
        "true"
      );
      await expect(turn, "the turn's address left it off screen").toBeInViewport();
      await seededHistoryEntry(page, turn, seeded.messageAt);
      const place = await historyEntries(page).evaluateAll(
        (entries, id) =>
          entries.findIndex((entry) => entry.querySelector(`[data-history-item="${id}"]`) !== null),
        seeded.message
      );
      expect(
        place,
        `the turn is entry ${place} of the history, among its first ${PAGE_SIZE}, so the row proves nothing`
      ).toBeGreaterThanOrEqual(PAGE_SIZE);

      const pinned = pinsList(page)
        .locator(`[data-pin="message:${seeded.message}"]`)
        .getByRole("link");
      await expect(pinned, "Pinned does not link the turn's address").toHaveAttribute(
        "href",
        `/issues/${seeded.key}/messages/${seeded.message}`
      );
      await pinned.scrollIntoViewIfNeeded();
      await detailsStandStill(page, "the scroll to Pinned");
      await expect(
        turn,
        "the scroll to Pinned left the turn on screen, so the row proves nothing"
      ).not.toBeInViewport();
      await pinned.click();
      await expect(
        turn,
        "Pinned's link to the turn did not bring it on screen again"
      ).toBeInViewport();
      await expect(turn).toHaveAttribute("aria-current", "true");
      await expect(marginShell(page)).toBeVisible();
      await closeDetails(page);
      await nextFrames(page);
      await expect(
        marginShell(page),
        "Details opened again after the reader closed it"
      ).toBeHidden();

      const personReply = await createMessage(
        seeded.key,
        { body: "A person answers in the daemon's thread.", in_reply_to: seeded.message },
        { login: "bob" }
      );
      await gotoIssue(page, `/issues/${seeded.key}/messages/${personReply.id}`);
      await expect(
        marginShell(page),
        "the address of a person's reply in the daemon's thread did not open Details"
      ).toBeVisible();
      const reply = historyItem(page, personReply.id);
      await expect(reply, "the person's reply's address did not mark it").toHaveAttribute(
        "aria-current",
        "true"
      );
      await expect(reply).toBeInViewport();
      await closeDetails(page);
      await nextFrames(page);
      await expect(
        marginShell(page),
        "Details opened again at the person's reply after the reader closed it"
      ).toBeHidden();

      const note = await createMessage(
        seeded.key,
        { body: "A note to the issue's people from an agent." },
        attentionSession
      );
      const betweenAgents = await createMessage(
        seeded.key,
        {
          body: "Reviewer, the second task waits on you.",
          delivery: "btw",
          target: "role:reviewer",
        },
        attentionSession
      );
      for (const [id, what] of [
        [note.id, "an agent's note to the issue's people"],
        [betweenAgents.id, "a message between agents"],
      ] as const) {
        await gotoIssue(page, `/issues/${seeded.key}/messages/${id}`);
        await expect(
          threadsView(page),
          `the address of ${what} did not open Threads`
        ).toBeVisible();
        await expect(
          openedRecord(page),
          `the address of ${what} opened another record`
        ).toHaveAttribute("data-thread-record", id);
        await expect
          .poll(() => focusInside(recordEntry(page, id)), {
            message: `the address of ${what} does not focus its message`,
          })
          .toBe(true);
        await nextFrames(page);
        await expect(marginShell(page), `the address of ${what} opened Details`).toBeHidden();
      }

      await gotoIssue(page, `/issues/${seeded.key}/activity`);
      await seededHistoryEntry(page, historyItem(page, seeded.newest.id), seeded.newest.created_at);
      await expect(historyPanel(page).getByText("An agent's later note 11.")).toBeVisible();
      await closeDetails(page);
      await page.evaluate(() => document.documentElement.setAttribute("data-loaded-once", "yes"));
      const arrived = await createMessage(
        seeded.key,
        { body: "A turn that arrived while the log was held." },
        asDaemon
      );
      const citing = await createComment(
        seeded.key,
        { body: `Read dispatch://${seeded.key}/message/${arrived.id} first.` },
        { login: "bob" }
      );
      const link = nodeRow(page, citing.id).locator(`a[href$="/messages/${arrived.id}"]`);
      await expect(link).toBeVisible();
      const address = new URL((await link.getAttribute("href")) ?? "", page.url()).pathname;
      await navigateInApp(page, address);
      await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/messages/${arrived.id}$`));
      const arrival = historyItem(page, arrived.id);
      await expect(arrival, "the arrived turn's address did not mark it").toHaveAttribute(
        "aria-current",
        "true"
      );
      await expect(arrival).toBeInViewport();
      await expect(page.locator("html"), "reaching the address reloaded the page").toHaveAttribute(
        "data-loaded-once",
        "yes"
      );

      await closeDetails(page);
      await link.click();
      await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/messages/${arrived.id}$`));
      await expect(marginShell(page), "the comment's link did not open Details").toBeVisible();
      await expect(arrival).toHaveAttribute("aria-current", "true");
      await expect(arrival).toBeInViewport();
    },
    { details: "shut" }
  );
});

async function seedPinnedAgentsTurn(): Promise<{
  comment: string;
  key: string;
  message: string;
}> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "An agents' turn a pin names" });
  const comment = await createComment(issue.key, {
    body: "A person's comment, the outline's one row.",
  });
  const message = await createMessage(
    issue.key,
    { body: "The agents' turn the reader pinned." },
    asDaemon
  );
  return { comment: comment.id, key: issue.key, message: message.id };
}

test("a pin's link to an agents' turn lands the outline on its nearest drawn ancestor with the note and opens Details at the turn marked", async ({
  browser,
}) => {
  await phase(browser, seedPinnedAgentsTurn, async (page, seeded) => {
    const tabs = await asUser(browser, "alice");
    try {
      const today = await tabs.newPage();
      await today.goto(`/issues/${seeded.key}/conversation`);
      const card = today.locator(`[data-turn="message:${seeded.message}"]`);
      const stored = today.waitForResponse(
        (response) =>
          response.request().method() === "PUT" &&
          new URL(response.url()).pathname === `/api/v1/me/issues/${seeded.key}/state`
      );
      await card.getByRole("button", { exact: true, name: "Pin" }).click();
      expect((await stored).ok(), "today's page did not store the pin").toBe(true);
      await expect(card.getByRole("button", { exact: true, name: "Unpin" })).toBeVisible();
    } finally {
      await tabs.close();
    }

    const address = `/issues/${seeded.key}/messages/${seeded.message}`;
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expect(tree(page)).toBeVisible();
    await openDetails(page);
    const link = pinsList(page).locator(`[data-pin="message:${seeded.message}"]`).getByRole("link");
    await expect(link, "Pinned does not link the agents' turn's address").toHaveAttribute(
      "href",
      address
    );
    await link.click();
    await expect(page).toHaveURL(new RegExp(`${address}$`));

    await expect
      .poll(() => focusedNodeId(page), "the pin's link landed the outline on no row")
      .toBe(seeded.comment);
    await expect(
      nodeRow(page, seeded.comment).first().locator("[data-row-report]"),
      "the outline's landing did not say at its row that the thread is in the history"
    ).toHaveText(KEY_REPORTS.agents_thread);
    await expect(nodeRow(page, seeded.message), "the outline drew the agents' turn").toHaveCount(0);

    await expect(marginShell(page), "the pin's link closed Details").toBeVisible();
    const turn = historyItem(page, seeded.message);
    await expect(turn, "the pin's link did not mark the agents' turn").toHaveAttribute(
      "aria-current",
      "true"
    );
    await expect(turn).toBeInViewport();
  });
});

// SLOW(>=2s): it seeds six issues, signs in with the new page on and makes two loads, opening
test("t o and a load of /collaborators keep the focused Collaborators control in Details' view when a row above it grows", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "An issue that waits on five others" });
  const blockers: string[] = [];
  for (let index = 0; index < 5; index += 1) {
    const blocker = await createIssue({
      force: true,
      project: "CORE",
      title: `Blocker ${index}: ${"a title long enough to wrap over several lines of Details ".repeat(3)}`,
    });
    blockers.push(blocker.key);
  }
  await patchIssue(issue.key, { blocked_by: blockers });
  const context = await reader(browser, "alice");
  await withDetailsShut(context, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize(DESKTOP);
    const collaborators = countControl(page, "collaborators");
    const route = detailsRow(page, PROPERTY_LABELS.route);
    const focusedPlace = async (how: string) => {
      await expect(collaborators, `${how} did not focus the Collaborators control`).toBeFocused();
      await padGrows(page, route, PROPERTY_LABELS.route, 900);
      const place = await collaborators.evaluate((control) => {
        let box = control.parentElement;
        while (
          box !== null &&
          !(
            /(auto|scroll)/.test(getComputedStyle(box).overflowY) &&
            box.scrollHeight > box.clientHeight
          )
        ) {
          box = box.parentElement;
        }
        const view = box === null ? { bottom: innerHeight, top: 0 } : box.getBoundingClientRect();
        const at = control.getBoundingClientRect();
        return {
          bottom: at.bottom,
          focused: control === document.activeElement,
          top: at.top,
          viewBottom: view.bottom,
          viewTop: view.top,
        };
      });
      expect(place.focused, `${how}: the focus left the Collaborators control`).toBe(true);
      expect(
        place.top >= place.viewTop - 1 && place.bottom <= place.viewBottom + 1,
        `${how}: once ${PROPERTY_LABELS.route} grew, the focused Collaborators control stood at ${Math.round(place.top)} px, out of Details' view (${Math.round(place.viewTop)} to ${Math.round(place.viewBottom)})`
      ).toBe(true);
    };

    await gotoIssue(page, `/issues/${issue.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(marginShell(page)).toBeHidden();
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("o");
    await expect(page).toHaveURL(new RegExp(`/issues/${issue.key}/collaborators$`));
    await focusedPlace("t o");

    await gotoIssue(page, `/issues/${issue.key}/collaborators`);
    await focusedPlace("a load of /collaborators");
  } finally {
    await context.close();
  }
});

const TABLET = { height: 1024, width: 768 } as const;

async function seedHeldRows({ waiting }: { waiting: boolean }): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "An issue that waits on five others" });
  const wrapped = "a title long enough to wrap over several lines of Details ".repeat(3);
  const blockers: string[] = [];
  for (let index = 0; index < 5; index += 1) {
    const blocker = await createIssue({
      force: true,
      project: "CORE",
      title: `Blocker ${index}: ${wrapped}`,
    });
    blockers.push(blocker.key);
  }
  await patchIssue(issue.key, { blocked_by: blockers });
  for (let index = 0; waiting && index < 5; index += 1) {
    const waiter = await createIssue({
      force: true,
      project: "CORE",
      title: `Waiter ${index}: ${wrapped}`,
    });
    await patchIssue(waiter.key, { blocked_by: [issue.key] });
  }
  return issue.key;
}


const SDB_PROBE = `(() => {
  if (window.top !== window) return;
  const log = [];
  const marks = [];
  window.__probeLog = log;
  window.__probeMarks = marks;
  window.__probeMark = (name) => marks.push({ t: Math.round(performance.now()), name });
  const origFetch = window.fetch;
  window.fetch = function (input, init) {
    const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
    if (/reference-targets|references\\?|\\/events|waiting|asks/.test(url)) {
      const short = url.slice(url.indexOf("/api"), url.indexOf("/api") + 90);
      marks.push({ t: Math.round(performance.now()), name: "fetch-start " + short });
      const p = origFetch.apply(this, arguments);
      p.then(
        (r) => marks.push({ t: Math.round(performance.now()), name: "fetch-end " + r.status + " " + short }),
        () => marks.push({ t: Math.round(performance.now()), name: "fetch-fail " + short })
      );
      return p;
    }
    return origFetch.apply(this, arguments);
  };
  window.addEventListener("keydown", (e) => marks.push({ t: Math.round(performance.now()), name: "keydown " + e.key }), true);
  let last = "";
  const r = (el) => {
    if (!el) return null;
    const b = el.getBoundingClientRect();
    return [Math.round(b.top), Math.round(b.height)];
  };
  const frame = () => {
    try {
      const history = document.querySelector('[data-testid="issue-history"]');
      let box = history ? history.parentElement : null;
      while (box && !/^(auto|scroll)$/.test(getComputedStyle(box).overflowY)) box = box.parentElement;
      const groups = {};
      for (const s of document.querySelectorAll('section[id^="issue-property-group-"]')) {
        groups[s.id.replace("issue-property-group-", "")] = r(s);
      }
      const rows = {};
      for (const row of document.querySelectorAll('[data-testid="issue-property-groups"] section > dl > div')) {
        const name = (row.textContent || "").trim().slice(0, 12);
        if (/^(Blocks|Approval|Blocked)/.test(name)) rows[name] = r(row);
      }
      const root = document.querySelector('[data-testid="issue-property-groups"]');
      const rec = {
        st: box ? Math.round(box.scrollTop) : null,
        vt: box ? Math.round(box.getBoundingClientRect().top) : null,
        vh: box ? Math.round(box.clientHeight) : null,
        sh: box ? box.scrollHeight : null,
        g: groups,
        rows,
        rv: r(document.querySelector('[data-testid="issue-review"]')),
        h: r(history),
        hh: r(history ? history.querySelector("h2") : null),
        e0: r(document.querySelector("[data-history-entry]")),
        ts: root ? root.getAttribute("data-probe-titles-settled") : null,
        rd: root ? root.getAttribute("data-probe-reading") : null,
        url: location.pathname,
      };
      const s = JSON.stringify(rec);
      if (s !== last) {
        last = s;
        log.push({ t: Math.round(performance.now()), ...rec });
        if (log.length > 6000) log.splice(0, 1000);
      }
    } catch (err) {
      marks.push({ t: Math.round(performance.now()), name: "probe-error " + String(err) });
    }
    requestAnimationFrame(frame);
  };
  requestAnimationFrame(frame);
})();`;

async function sdbMark(page: Page, name: string): Promise<void> {
  await page.evaluate((n) => (window as unknown as { __probeMark: (n: string) => void }).__probeMark(n), name);
}

async function sdbDump(page: Page, name: string): Promise<void> {
  const data = await page.evaluate(() => ({
    log: (window as unknown as { __probeLog: unknown[] }).__probeLog,
    marks: (window as unknown as { __probeMarks: unknown[] }).__probeMarks,
  }));
  const dir = process.env.SDB_PROBE_DIR ?? "/tmp";
  const { mkdirSync, writeFileSync } = await import("node:fs");
  mkdirSync(dir, { recursive: true });
  const file = join(dir, `${name.replace(/[^a-zA-Z0-9]+/g, "_").slice(0, 120)}.json`);
  writeFileSync(file, JSON.stringify(data));
  console.log(`SDB-PROBE wrote ${file} frames=${data.log.length} marks=${data.marks.length}`);
}

interface HeldReads {
  readonly log?: Promise<void>;
  readonly titles: Promise<void>;
  readonly waiting?: Promise<void>;
}

async function afterTo(
  browser: Browser,
  key: string,
  size: { readonly height: number; readonly width: number },
  held: HeldReads,
  history: "newest" | "whole" = "newest"
): Promise<{ context: BrowserContext; page: Page }> {
  const context = await reader(browser, "alice");
  await context.addInitScript(SDB_PROBE);
  if (history === "newest") await withDetailsShut(context, "alice");
  const page = await context.newPage();
  await page.setViewportSize(size);
  await page.route(new RegExp(`/api/v1/issues/${key}/events`), async (route) => {
    await held.log;
    await route.continue();
  });
  await page.route("**/api/v1/references?**", async (route) => {
    if (new URL(route.request().url()).searchParams.get("kind") === "blocked_by") {
      await held.waiting;
    }
    await route.continue();
  });
  const blockers = new Set(
    ((await getIssue(key)).blocked_by ?? []).map((blocker) => `dispatch://${blocker}`)
  );
  await page.route("**/api/v1/reference-targets?**", async (route) => {
    const refs = new URL(route.request().url()).searchParams.getAll("ref");
    await (refs.some((ref) => blockers.has(ref)) ? held.titles : (held.waiting ?? held.titles));
    await route.continue();
  });
  await gotoIssue(page, `/issues/${key}/conversation`);
  await expectIssuePageDrawn(page);
  if (history === "whole") {
    await openDetails(page);
    await showWholeHistory(page);
  } else {
    await expect(marginShell(page)).toBeHidden();
  }
  await focusThePage(page);
  await page.keyboard.press("t");
  await page.keyboard.press("o");
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/collaborators$`));
  await expect(
    collaboratorsControl(page),
    "t o did not focus the Collaborators control"
  ).toBeFocused();
  return { context, page };
}

function collaboratorsRow(page: Page): Locator {
  return marginShell(page).locator('[data-details-row="collaborators"]');
}

function collaboratorsControl(page: Page): Locator {
  return countControl(page, "collaborators");
}

async function boxOf(locator: Locator, what: string) {
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${what} has no box`);
  return box;
}

function wholly(
  box: { readonly height: number; readonly y: number },
  view: { readonly bottom: number; readonly top: number }
): boolean {
  return box.y >= view.top && box.y + box.height <= view.bottom;
}

async function wheelOverDetails(page: Page, by: number): Promise<void> {
  const view = await detailsViewport(page);
  const shell = await boxOf(marginShell(page), "Details");
  const from = await detailsScrollTop(page);
  await page.mouse.move(shell.x + shell.width / 2, (view.top + view.bottom) / 2);
  await page.mouse.wheel(0, by);
  await expect
    .poll(() => detailsScrollTop(page), { message: "the wheel did not scroll Details" })
    .not.toBe(from);
  await detailsStandStill(page, "the wheel");
}

async function grows(
  page: Page,
  row: Locator,
  what: string,
  release: () => void,
  drawn: string
): Promise<number> {
  const before = (await boxOf(row, what)).height;
  release();
  await expect(row, `${what} never drew what it read`).toContainText(drawn);
  await detailsStandStill(page, `${what} drawing what it read`);
  const grew = (await boxOf(row, what)).height - before;
  expect(
    grew > 100,
    `${what} grew ${Math.round(grew)} px once its read landed, so the row proves nothing`
  ).toBe(true);
  return grew;
}

async function padGrows(page: Page, row: Locator, what: string, by: number): Promise<number> {
  const before = (await boxOf(row, what)).height;
  await row.evaluate((element, more) => {
    const box = element as HTMLElement;
    box.style.paddingTop = `${Number.parseFloat(getComputedStyle(box).paddingTop) + more}px`;
  }, by);
  await detailsStandStill(page, `${what} growing`);
  const grew = (await boxOf(row, what)).height - before;
  expect(
    grew > 100,
    `${what} grew ${Math.round(grew)} px once the row padded it, so the row proves nothing`
  ).toBe(true);
  return grew;
}

// SLOW(>=2s): it seeds six issues, then at each of two widths signs in with the new page on, loads
test("t o, then a wheel that leaves Messages go to partly in view above the focused control: the control stays where the wheel left it as Messages go to grows", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const key = await seedHeldRows({ waiting: false });
  const moved: string[] = [];
  for (const size of [DESKTOP, TABLET]) {
    const titles = Promise.withResolvers<void>();
    const { context, page } = await afterTo(browser, key, size, { titles: titles.promise });
    try {
      const route = detailsRow(page, PROPERTY_LABELS.route);
      const view = await detailsViewport(page);
      const routeAt = await boxOf(route, PROPERTY_LABELS.route);
      await wheelOverDetails(page, Math.round(routeAt.y + routeAt.height / 2 - view.top));
      const left = await boxOf(route, PROPERTY_LABELS.route);
      expect(
        left.y < view.top && left.y + left.height > view.top,
        `at ${size.width} px the wheel left ${PROPERTY_LABELS.route} at ${Math.round(left.y)} to ${Math.round(left.y + left.height)} px, not across the view's top at ${Math.round(view.top)}`
      ).toBe(true);
      const before = await boxOf(collaboratorsControl(page), "the Collaborators control");
      expect(
        wholly(before, view),
        `at ${size.width} px the wheel took the Collaborators control out of Details' view`
      ).toBe(true);

      const grew = await padGrows(page, route, PROPERTY_LABELS.route, 300);
      const after = await boxOf(collaboratorsControl(page), "the Collaborators control");
      await expect(collaboratorsControl(page)).toBeFocused();
      if (Math.abs(after.y - before.y) > 1) {
        moved.push(
          `at ${size.width} px, after the wheel, ${PROPERTY_LABELS.route} grew ${Math.round(grew)} px and moved the focused Collaborators control from ${Math.round(before.y)} px to ${Math.round(after.y)} px`
        );
      }
    } finally {
      titles.resolve();
      await context.close();
    }
  }
  expect(moved, moved.join("; ")).toEqual([]);
});

// SLOW(>=2s): it seeds six issues, then at each of three widths signs in with the new page on,
test("t o, then Shift: the focused Collaborators control stays where it landed as Messages go to grows above it", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const key = await seedHeldRows({ waiting: false });
  const moved: string[] = [];
  for (const size of [DESKTOP, TABLET, PHONE]) {
    const titles = Promise.withResolvers<void>();
    const { context, page } = await afterTo(browser, key, size, { titles: titles.promise });
    try {
      await page.keyboard.press("Shift");
      await nextFrames(page);
      const before = await boxOf(collaboratorsControl(page), "the Collaborators control");
      const route = detailsRow(page, PROPERTY_LABELS.route);
      const grew = await padGrows(page, route, PROPERTY_LABELS.route, 300);
      const after = await boxOf(collaboratorsControl(page), "the Collaborators control");
      await expect(collaboratorsControl(page)).toBeFocused();
      if (Math.abs(after.y - before.y) > 1) {
        moved.push(
          `at ${size.width} px, after Shift, ${PROPERTY_LABELS.route} grew ${Math.round(grew)} px and moved the focused Collaborators control from ${Math.round(before.y)} px to ${Math.round(after.y)} px`
        );
      }
    } finally {
      titles.resolve();
      await context.close();
    }
  }
  expect(moved, moved.join("; ")).toEqual([]);
});

test("t o, then a wheel at 390 px that takes Messages go to wholly above Details' view: no row in view moves as Messages go to grows", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const key = await seedHeldRows({ waiting: false });
  const titles = Promise.withResolvers<void>();
  const { context, page } = await afterTo(browser, key, PHONE, { titles: titles.promise });
  try {
    const route = detailsRow(page, PROPERTY_LABELS.route);
    const view = await detailsViewport(page);
    const routeAt = await boxOf(route, PROPERTY_LABELS.route);
    await wheelOverDetails(page, Math.ceil(routeAt.y + routeAt.height - view.top) + 8);
    const left = await boxOf(route, PROPERTY_LABELS.route);
    expect(
      left.y + left.height <= view.top,
      `the wheel left ${PROPERTY_LABELS.route}'s foot at ${Math.round(left.y + left.height)} px, in the view from ${Math.round(view.top)}`
    ).toBe(true);
    const shell = await boxOf(marginShell(page), "Details");
    const middle = await page.evaluateHandle(({ x, y }) => document.elementFromPoint(x, y), {
      x: shell.x + shell.width / 2,
      y: (view.top + view.bottom) / 2,
    });
    const middleTop = () => middle.evaluate((element) => element?.getBoundingClientRect().top);
    const before = await middleTop();
    expect(before, "nothing is drawn at the middle of Details' view").toBeDefined();

    const grew = await padGrows(page, route, PROPERTY_LABELS.route, 300);
    const after = await middleTop();
    expect(
      Math.abs((after ?? Number.POSITIVE_INFINITY) - (before ?? 0)) <= 1,
      `${PROPERTY_LABELS.route} grew ${Math.round(grew)} px above Details' view and moved the row at its middle from ${Math.round(before ?? 0)} px to ${Math.round(after ?? 0)} px`
    ).toBe(true);
  } finally {
    titles.resolve();
    await context.close();
  }
});

// SLOW(>=2s): it seeds six issues, signs in with the new page on, loads the issue and presses
test("t o, then a wheel that takes the focused control out of Details' view: the hold yields as Messages go to grows, and keeps the control again once a wheel brings it back", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const key = await seedHeldRows({ waiting: false });
  const titles = Promise.withResolvers<void>();
  const { context, page } = await afterTo(
    browser,
    key,
    { height: 700, width: 1440 },
    { titles: titles.promise }
  );
  try {
    const route = detailsRow(page, PROPERTY_LABELS.route);
    const view = await detailsViewport(page);
    await padGrows(
      page,
      detailsRow(page, PROPERTY_LABELS.assignee),
      PROPERTY_LABELS.assignee,
      Math.ceil(view.bottom - view.top)
    );
    const landed = await boxOf(collaboratorsControl(page), "the Collaborators control");
    expect(
      wholly(landed, view),
      `${PROPERTY_LABELS.assignee} grew above the focused Collaborators control and left it at ${Math.round(landed.y)} px, out of Details' view, so the row proves nothing`
    ).toBe(true);
    await wheelOverDetails(page, -Math.ceil(view.bottom - landed.y + 16));
    const below = await boxOf(collaboratorsControl(page), "the Collaborators control");
    expect(
      below.y >= view.bottom,
      `the wheel left the Collaborators control at ${Math.round(below.y)} px, not below Details' view, which ends at ${Math.round(view.bottom)}`
    ).toBe(true);
    const routeTop = (await boxOf(route, PROPERTY_LABELS.route)).y;
    expect(
      routeTop >= view.top && routeTop < view.bottom,
      `${PROPERTY_LABELS.route}'s top stood at ${Math.round(routeTop)} px, out of Details' view`
    ).toBe(true);

    const grew = await padGrows(page, route, PROPERTY_LABELS.route, 300);
    const routeAfter = (await boxOf(route, PROPERTY_LABELS.route)).y;
    expect(
      Math.abs(routeAfter - routeTop) <= 1,
      `with the focused control out of view, ${PROPERTY_LABELS.route} grew ${Math.round(grew)} px and its top went from ${Math.round(routeTop)} px to ${Math.round(routeAfter)} px`
    ).toBe(true);

    const away = await boxOf(collaboratorsControl(page), "the Collaborators control");
    await wheelOverDetails(page, Math.ceil(away.y + away.height + 16 - view.bottom));
    const before = await boxOf(collaboratorsControl(page), "the Collaborators control");
    expect(
      wholly(before, view),
      `the wheel back left the Collaborators control at ${Math.round(before.y)} px, out of Details' view`
    ).toBe(true);
    const routeAt = await boxOf(route, PROPERTY_LABELS.route);
    expect(
      routeAt.y >= view.top,
      `${PROPERTY_LABELS.route} stood at ${Math.round(routeAt.y)} px, above Details' view, where the browser's own anchoring keeps the control`
    ).toBe(true);
    const routeGrew = await padGrows(page, route, PROPERTY_LABELS.route, 300);
    const after = await boxOf(collaboratorsControl(page), "the Collaborators control");
    await expect(collaboratorsControl(page)).toBeFocused();
    expect(
      Math.abs(after.y - before.y) <= 1,
      `back in view, ${PROPERTY_LABELS.route} grew ${Math.round(routeGrew)} px above the focused Collaborators control and moved it from ${Math.round(before.y)} px to ${Math.round(after.y)} px`
    ).toBe(true);
  } finally {
    titles.resolve();
    await context.close();
  }
});

// SLOW(>=2s): it seeds six issues, signs in with the new page on, loads the issue and presses
test("a growth above Details' view once the t o hold has ended leaves the rows in view where they stood, though the hold scrolled while the history kept the pointer's entry", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const key = await seedHeldRows({ waiting: false });
  const log = Promise.withResolvers<void>();
  const titles = Promise.withResolvers<void>();
  const { context, page } = await afterTo(
    browser,
    key,
    { height: 1800, width: 1440 },
    { log: log.promise, titles: titles.promise },
    "whole"
  );
  try {
    await historyPanel(page).evaluate((history, room) => {
      (history as HTMLElement).style.marginBottom = `${room}px`;
    }, 1600);
    await nextFrames(page);
    await nextFrames(page);
    log.resolve();
    const entry = await newestHistoryEntry(page);
    await expect(entry, "the history drew no entry").toBeAttached();
    await nextFrames(page);

    const entryAt = await boxOf(entry, "the history's first entry");
    const shown = await detailsViewport(page);
    expect(
      wholly(entryAt, shown),
      `the history's first entry stood out of Details' view (${Math.round(entryAt.y)} px)`
    ).toBe(true);
    const pointer = { x: entryAt.x + entryAt.width / 2, y: entryAt.y + entryAt.height / 2 };
    await page.mouse.move(pointer.x, pointer.y);
    await nextFrames(page);

    await padGrows(page, detailsRow(page, PROPERTY_LABELS.route), PROPERTY_LABELS.route, 300);

    await page.keyboard.press("Shift+Tab");
    await expect(collaboratorsControl(page)).not.toBeFocused();
    await nextFrames(page);
    const view = await detailsViewport(page);
    const assignee = detailsRow(page, PROPERTY_LABELS.assignee);
    const assigneeAt = await boxOf(assignee, PROPERTY_LABELS.assignee);
    expect(
      assigneeAt.y + assigneeAt.height <= view.top,
      `${PROPERTY_LABELS.assignee} still reached into Details' view (its foot at ${Math.round(assigneeAt.y + assigneeAt.height)} px, the view from ${Math.round(view.top)}), so its growth is not above the view`
    ).toBe(true);
    const onEntry = await page.evaluate(
      ({ x, y }) => document.elementFromPoint(x, y)?.closest("[data-history-entry]") !== null,
      pointer
    );
    expect(onEntry, "the pointer no longer rests on an entry of the history").toBe(true);
    const before = await boxOf(collaboratorsControl(page), "the Collaborators control");
    expect(
      wholly(before, view),
      `the Collaborators control stood out of Details' view (${Math.round(before.y)} px, the view ${Math.round(view.top)} to ${Math.round(view.bottom)})`
    ).toBe(true);

    const grew = await padGrows(page, assignee, PROPERTY_LABELS.assignee, 300);
    const after = await boxOf(collaboratorsControl(page), "the Collaborators control");
    expect(
      Math.abs(after.y - before.y) <= 1,
      `after the hold ended, ${PROPERTY_LABELS.assignee} grew ${Math.round(grew)} px above Details' view and moved the Collaborators control in it from ${Math.round(before.y)} px to ${Math.round(after.y)} px`
    ).toBe(true);
  } finally {
    log.resolve();
    titles.resolve();
    await context.close();
  }
});

async function detailsStandStill(page: Page, after: string): Promise<void> {
  await expect
    .poll(
      async () => {
        const at = await detailsScrollTop(page);
        await nextFrames(page);
        return (await detailsScrollTop(page)) - at;
      },
      { message: `Details' box kept scrolling after ${after}` }
    )
    .toBe(0);
}

async function readDownByShowMore(page: Page, key: string, events: number): Promise<number> {
  await expect(
    historyShowMore(page),
    "the history offers no Show more to read down by"
  ).toBeVisible();
  await readHistoryDown(
    page,
    key,
    events,
    async (control) => {
      await control.focus();
      await nextFrames(page);
      await page.keyboard.press("Enter");
    },
    "gone"
  );
  await detailsStandStill(page, `the last ${CONTROL_LABELS.show_more}`);
  return historyScrollTop(page);
}

const MANY_AGENTS = 16;

const LONG_HISTORY_NOTES = 61;

async function seedCollaboratorsOverLongHistory(): Promise<{ events: number; key: string }> {
  const { issue } = await seedMessages(
    "Collaborators over a long history",
    LONG_HISTORY_NOTES,
    "Older message"
  );
  const roles: readonly LegionRole[] = ["implementer", "tester", "reviewer", "planner"];
  for (let round = 0; round < MANY_AGENTS / roles.length; round += 1) {
    await putIssueRoleHolders(
      issue.key,
      roles.map((role, place) => ({ role, session: `e2e-agent-${round * roles.length + place}` }))
    );
  }
  return { events: (await allEvents(issue.key)).length, key: issue.key };
}

async function readyForPageKey(page: Page, size: { readonly width: number }): Promise<void> {
  if (size.width >= 768) return;
  await page.keyboard.press("Escape");
  await expect(marginShell(page), "Escape did not close Details").toBeHidden();
}

async function keyAfterReadingDown(
  page: Page,
  key: string,
  events: number,
  size: { readonly width: number },
  opener: "t o" | "t v",
  landing: Locator,
  what: string
) {
  const scrolled = await readDownByShowMore(page, key, events);
  const view = await historyViewport(page);
  const away = await boxOf(landing, what);
  expect(
    away.y + away.height <= view.top,
    `at ${size.width} px reading down left ${what} at ${Math.round(away.y)} px, in Details' view from ${Math.round(view.top)}, so the row proves nothing`
  ).toBe(true);

  await readyForPageKey(page, size);

  await page.keyboard.press("t");
  await page.keyboard.press(opener === "t o" ? "o" : "v");
  const [focused, focusedWhat] =
    opener === "t o"
      ? [collaboratorsControl(page), "the Collaborators control"]
      : [historyPanel(page), "the history"];
  await expect(focused, `at ${size.width} px ${opener} did not focus ${focusedWhat}`).toBeFocused();
  await detailsStandStill(page, opener);
  const shown = await detailsViewport(page);
  const landed = await boxOf(landing, what);
  return { landed, scrolled, shown };
}

test("t o after the history is read down by Show more leaves the focused Collaborators control wholly in Details' view, though its open list makes its row taller than the view", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const { events, key } = await seedCollaboratorsOverLongHistory();
  const outOfView: string[] = [];
  for (const size of [DESKTOP, PHONE]) {
    const context = await reader(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize(size);
      await gotoIssue(page, `/issues/${key}/collaborators`);
      await expect(
        collaboratorsControl(page),
        "a load of /collaborators did not focus the Collaborators control"
      ).toBeFocused();
      const row = collaboratorsRow(page);
      await expect
        .poll(() => row.locator("[data-collaborator] [data-agent-name]").count(), {
          message: "the collaborators' list never drew the issue's Legion agents",
        })
        .toBeGreaterThanOrEqual(MANY_AGENTS);
      await nextFrames(page);
      const view = await detailsViewport(page);
      const rowAt = await boxOf(row, "the collaborators' row");
      expect(
        rowAt.height > view.bottom - view.top,
        `at ${size.width} px the collaborators' row is ${Math.round(rowAt.height)} px tall, no taller than Details' view of ${Math.round(view.bottom - view.top)} px, so the row proves nothing`
      ).toBe(true);
      await showWholeHistory(page);

      const { landed, scrolled, shown } = await keyAfterReadingDown(
        page,
        key,
        events,
        size,
        "t o",
        collaboratorsControl(page),
        "the Collaborators control"
      );
      if (!wholly(landed, { bottom: shown.bottom + 1, top: shown.top - 1 })) {
        outOfView.push(
          `at ${size.width} px, with Details read down to ${Math.round(scrolled)} px, t o left the focused Collaborators control at ${Math.round(landed.y)} to ${Math.round(landed.y + landed.height)} px, out of Details' view (${Math.round(shown.top)} to ${Math.round(shown.bottom)})`
        );
      }
    } finally {
      await context.close();
    }
  }
  expect(outOfView, outOfView.join("; ")).toEqual([]);
});

async function seedTallHistory(): Promise<{ key: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "History after a pending read" });
  await createComment(key, { body: "The issue has a row in Conversation." });
  await createMessage(
    key,
    {
      body: Array.from({ length: 24 }, (_, index) => `History note, paragraph ${index + 1}.`).join(
        "\n\n"
      ),
    },
    asDaemon
  );
  return { key };
}

async function holdInitialHistoryLog(page: Page, key: string) {
  const gate = Promise.withResolvers<void>();
  let requested = false;
  await page.route(
    (url) =>
      url.pathname === `/api/v1/issues/${key}/events` &&
      url.searchParams.has("exclude_types") &&
      !url.searchParams.has("before"),
    async (route) => {
      requested = true;
      await gate.promise;
      await route.fallback().catch(() => undefined);
    }
  );
  return {
    async waitForPendingState() {
      await expect.poll(() => requested, { message: "History never asked for its log" }).toBe(true);
      await expect(historyHeading(page)).toBeAttached();
      await expect(historyPanel(page).getByText(ANSWER_LINES.loading_history)).toBeVisible();
      await expect(historyEntries(page)).toHaveCount(0);
    },
    release: () => gate.resolve(),
  };
}

test("/activity read cold opens Details with the history's heading at the top of its view", async ({
  browser,
}) => {
  await phase(browser, seedTallHistory, async (page, seeded) => {
    await page.setViewportSize({ height: 520, width: 1280 });
    const log = await holdInitialHistoryLog(page, seeded.key);
    await gotoIssue(page, `/issues/${seeded.key}/activity`);
    await expect(marginShell(page), "/activity did not open Details").toBeVisible();
    const heading = historyHeading(page);
    try {
      await log.waitForPendingState();
    } finally {
      log.release();
    }
    await newestHistoryEntry(page);
    await expect(historyEntries(page).first(), "the history drew no entry").toBeAttached();
    await nextFrames(page);
    await expect
      .poll(
        async () => {
          const view = await historyViewport(page);
          const box = await heading.boundingBox();
          return box === null ? Number.POSITIVE_INFINITY : Math.round(box.y - view.top);
        },
        { message: "/activity left the history's heading below the top of Details' view" }
      )
      .toBeLessThanOrEqual(24);
  });
});

test("t v from a load with Details shut opens Details with the history's heading at the top of its view", async ({
  browser,
}) => {
  await phase(
    browser,
    seedTallHistory,
    async (page, seeded) => {
      await page.setViewportSize({ height: 520, width: 1280 });
      const log = await holdInitialHistoryLog(page, seeded.key);
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expect(tree(page)).toBeVisible();
      await expect(marginShell(page)).toBeHidden();
      await expectOpeningLanded(page);
      await focusThePage(page);
      await page.keyboard.press("t");
      await page.keyboard.press("v");
      await expect(page, "t v did not open the history").toHaveURL(
        new RegExp(`/issues/${seeded.key}/activity$`)
      );
      await expect(marginShell(page), "t v did not open Details").toBeVisible();
      const heading = historyHeading(page);
      try {
        await log.waitForPendingState();
      } finally {
        log.release();
      }
      await newestHistoryEntry(page);
      await expect(historyEntries(page).first(), "the history drew no entry").toBeAttached();
      await nextFrames(page);
      await expect
        .poll(
          async () => {
            const view = await historyViewport(page);
            const box = await heading.boundingBox();
            return box === null ? Number.POSITIVE_INFINITY : Math.round(box.y - view.top);
          },
          { message: "t v left the history's heading below the top of Details' view" }
        )
        .toBeLessThanOrEqual(24);
      await nextFrames(page);
      const view = await historyViewport(page);
      const after = Math.round(
        ((await heading.boundingBox())?.y ?? Number.POSITIVE_INFINITY) - view.top
      );
      expect(
        after,
        "t v's heading went back down Details' view after the list drew"
      ).toBeLessThanOrEqual(24);
    },
    { details: "shut" }
  );
});

test("t v after the history is read down by Show more brings the history's heading to the top of Details' view", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const { issue } = await seedMessages(
    "A long history read down",
    LONG_HISTORY_NOTES,
    "Older message"
  );
  const events = (await allEvents(issue.key)).length;
  const outOfPlace: string[] = [];
  for (const size of [DESKTOP, PHONE]) {
    const context = await reader(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize(size);
      await gotoIssue(page, `/issues/${issue.key}/activity`);
      await expect(marginShell(page), "/activity did not open Details").toBeVisible();
      await newestHistoryEntry(page);
      const { landed, scrolled, shown } = await keyAfterReadingDown(
        page,
        issue.key,
        events,
        size,
        "t v",
        historyHeading(page),
        "the history's heading"
      );
      if (Math.abs(landed.y - shown.top) > 2) {
        outOfPlace.push(
          `at ${size.width} px, with Details read down to ${Math.round(scrolled)} px, t v left the history's heading at ${Math.round(landed.y)} px, not at the top of Details' view at ${Math.round(shown.top)}`
        );
      }
    } finally {
      await context.close();
    }
  }
  expect(outOfPlace, outOfPlace.join("; ")).toEqual([]);
});

// SLOW(>=2s): 30 messages written, a sign-in, the history read, Details closed and opened again.
test("t v at 390 px with the history's log read leaves its heading at the top of Details' view when a row above it shrinks as the key lands", async ({
  browser,
}) => {
  const { issue, newest } = await seedMessages("A heading after a key", 30);
  const context = await reader(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize(PHONE);
    await openHistory(page, issue.key, newest);
    await withoutScrollAnchoring(page);
    await readyForPageKey(page, PHONE);
    await page.evaluate(() => {
      document.addEventListener(
        "history-heading-landed",
        () => {
          let at = document.querySelector('[data-testid="issue-history"]');
          while (at !== null && at.previousElementSibling === null) at = at.parentElement;
          const row = at?.previousElementSibling;
          if (!(row instanceof HTMLElement)) return;
          row.style.marginBottom = "-18px";
          document.documentElement.dataset.rowAboveShrank = "";
        },
        { once: true }
      );
    });

    await page.keyboard.press("t");
    await page.keyboard.press("v");
    await expect(historyPanel(page), "t v did not focus the history").toBeFocused();
    await expect(
      page.locator("html"),
      "the row above the history did not shrink, so the row proves nothing"
    ).toHaveAttribute("data-row-above-shrank", "");
    await detailsStandStill(page, "t v");
    const view = await historyViewport(page);
    const heading = await boxOf(historyHeading(page), "the history's heading");
    expect(
      Math.abs(heading.y - view.top) <= 1,
      `t v left the History heading ${Math.round(heading.y - view.top)} px from the top of Details' view`
    ).toBe(true);
  } finally {
    await context.close();
  }
});

test("the address of a long agents' turn lands on its head", async ({ browser }) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "A long agents' turn" });
      await createComment(issue.key, { body: "A person's comment, a row of the outline." });
      const body = Array.from(
        { length: 60 },
        (_, index) => `Paragraph ${index + 1} of the agent's long turn.`
      ).join("\n\n");
      const message = await createMessage(issue.key, { body }, asDaemon);
      return { key: issue.key, message: message.id };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}/messages/${seeded.message}`);
      await expect(marginShell(page), "the turn's address did not open Details").toBeVisible();
      const turn = historyItem(page, seeded.message);
      await expect(turn).toHaveAttribute("aria-current", "true");
      await nextFrames(page);
      const view = await historyViewport(page);
      const box = await turn.boundingBox();
      expect(box, "the marked turn has no box").not.toBeNull();
      expect(
        (box?.height ?? 0) > view.bottom - view.top,
        "the seeded turn is no taller than Details' view, so it proves nothing"
      ).toBe(true);
      expect(
        Math.round((box?.y ?? 0) - view.top),
        "the address of a long turn cut its head above Details' view"
      ).toBeGreaterThanOrEqual(-1);
      expect(
        Math.round((box?.y ?? 0) - view.top),
        "the address of a long turn left its head below Details' view"
      ).toBeLessThanOrEqual(view.bottom - view.top - 40);
    }
  );
});

test("the address of a short reply under a long agents' turn keeps the reply in Details' view, the turn above it drawn whole", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A reply under a long turn" });
  await createComment(issue.key, { body: "A person's comment, a row of the outline." });
  for (let index = 0; index < 60; index += 1) {
    await createMessage(issue.key, { body: `Older note ${index}` }, asDaemon);
  }
  const root = await createComment(issue.key, { body: longTurnBody(15) }, attentionSession);
  const reply = await createComment(
    issue.key,
    { body: "A short reply under the long turn.", reply_to: root.id },
    attentionSession
  );
  const outOfView: string[] = [];
  for (const size of [DESKTOP, PHONE]) {
    const context = await reader(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize(size);
      await gotoIssue(page, `/issues/${issue.key}/comments/${reply.id}`);
      await expect(marginShell(page), "the reply's address did not open Details").toBeVisible();
      const marked = historyItem(page, reply.id);
      await expect(marked, "the reply's address did not mark it").toHaveAttribute(
        "aria-current",
        "true"
      );
      const long = historyItem(page, root.id);
      await expect(long).toContainText("Part 14:");
      await expect(long.locator("[data-node-more]"), "the history cut a turn").toHaveCount(0);
      const view = await historyViewport(page);
      expect(
        ((await long.boundingBox())?.height ?? 0) > view.bottom - view.top,
        `at ${size.width} px the long turn above the reply is no taller than Details' view, so the row proves nothing`
      ).toBe(true);
      await expect
        .poll(
          async () => {
            const top = (await marked.boundingBox())?.y;
            await nextFrames(page);
            return (await marked.boundingBox())?.y === top;
          },
          { message: `at ${size.width} px the reply kept moving after its address landed it` }
        )
        .toBe(true);
      const at = await marked.boundingBox();
      if (at === null) {
        outOfView.push(`at ${size.width} px the reply drew no box`);
      } else if (!wholly(at, { bottom: view.bottom + 1, top: view.top - 1 })) {
        outOfView.push(
          `at ${size.width} px the reply stood from ${Math.round(at.y)} to ${Math.round(at.y + at.height)} px, out of Details' view (${Math.round(view.top)} to ${Math.round(view.bottom)})`
        );
      }
    } finally {
      await context.close();
    }
  }
  expect(outOfView, outOfView.join("; ")).toEqual([]);
});

test("a wide table or a long line of code in a history turn scrolls inside itself, and Details never scrolls sideways", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A turn with a wide table" });
  await createComment(issue.key, { body: "A person's comment, a row of the outline." });
  const columns = Array.from({ length: 8 }, (_, index) => `Column${index}heading`);
  const body = [
    "The agents' findings, one row each:",
    "",
    `| ${columns.join(" | ")} |`,
    `| ${columns.map(() => "---").join(" | ")} |`,
    `| ${columns.map((_, index) => `finding${index}withoutanybreak`).join(" | ")} |`,
    "",
    "```",
    `const reading = ${"x".repeat(120)};`,
    "```",
  ].join("\n");
  const turn = await createComment(issue.key, { body }, attentionSession);
  const readings: { client: number; scroll: number; width: number }[] = [];
  for (const size of [DESKTOP, PHONE]) {
    const context = await reader(browser, "alice");
    try {
      const page = await context.newPage();
      await page.setViewportSize(size);
      await gotoIssue(page, `/issues/${issue.key}/activity`);
      await expect(marginShell(page), "the history's address did not open Details").toBeVisible();
      const drawn = historyItem(page, turn.id);
      await expect(drawn.locator("table"), "the turn's table is not drawn").toHaveCount(1);
      await expect(drawn.locator("pre"), "the turn's code is not drawn").toHaveCount(1);
      await nextFrames(page);
      const readWidths = () =>
        drawn.evaluate((item) => {
          let box = item.parentElement;
          while (box !== null && !/(auto|scroll)/.test(getComputedStyle(box).overflowY)) {
            box = box.parentElement;
          }
          const table = item.querySelector("table");
          return {
            client: box?.clientWidth ?? 0,
            scroll: box?.scrollWidth ?? 0,
            table: table?.scrollWidth ?? 0,
          };
        });
      let widths = { client: 0, scroll: 0, table: 0 };
      await expect
        .poll(async () => {
          widths = await readWidths();
          return widths.table - widths.client;
        }, `at ${size.width} px the table is no wider than Details, so the row proves nothing`)
        .toBeGreaterThan(0);
      expect(
        widths.client,
        `at ${size.width} px the history has no box it scrolls in`
      ).toBeGreaterThan(0);
      readings.push({ client: widths.client, scroll: widths.scroll, width: size.width });
    } finally {
      await context.close();
    }
  }
  const sideways = readings
    .filter((reading) => reading.scroll > reading.client + 1)
    .map(
      (reading) =>
        `at ${reading.width} px Details scrolls sideways: its content is ${reading.scroll} px wide in a box of ${reading.client} px`
    );
  expect(sideways, sideways.join("; ")).toEqual([]);
});

test("on a phone a link of the history and Reply close Details", async ({ browser }) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "The history on a phone" });
      const message = await createMessage(
        issue.key,
        { body: "An agents' note with a Reply." },
        asDaemon
      );
      await uploadIssueFile(issue.key, {
        bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
        contentType: "image/png",
        name: "phone-shot.png",
      });
      return { key: issue.key, message: message.id, messageAt: message.created_at };
    },
    async (page, seeded) => {
      await page.setViewportSize(PHONE);
      await gotoIssue(page, `/issues/${seeded.key}/activity`);
      await expect(marginShell(page)).toBeVisible();
      await seededHistoryEntry(page, historyItem(page, seeded.message), seeded.messageAt);

      await page.evaluate(() => {
        const aside = document.querySelector<HTMLElement>('[data-testid="desktop-margin-shell"]');
        if (aside === null) throw new Error("the page draws no Details");
        const record: string[] = [];
        const held = window as unknown as { detailsAside?: HTMLElement; detailsHidden?: string[] };
        held.detailsAside = aside;
        held.detailsHidden = record;
        new MutationObserver((changes) => {
          changes.forEach((change, index) => {
            const name = change.attributeName ?? "";
            const next = changes.slice(index + 1).find((later) => later.attributeName === name);
            const value = next === undefined ? aside.getAttribute(name) : next.oldValue;
            const hidden =
              name === "hidden" ? value !== null : (value ?? "").split(/\s+/u).includes("hidden");
            if (hidden) record.push(`${name}="${value ?? ""}"`);
          });
        }).observe(aside, { attributeFilter: ["hidden", "class"], attributeOldValue: true });
      });
      await historyItem(page, seeded.message).locator("[data-history-time]").click();
      await page.mouse.move(0, 0);
      await expect(page).toHaveURL(new RegExp(`/messages/${seeded.message}$`));
      await expect(marginShell(page), "a turn's time closed Details").toBeVisible();
      await nextFrames(page);
      const pressed = await page.evaluate(() => {
        const held = window as unknown as { detailsAside?: HTMLElement; detailsHidden?: string[] };
        return {
          hidden: held.detailsHidden ?? null,
          same:
            held.detailsAside !== undefined &&
            held.detailsAside === document.querySelector('[data-testid="desktop-margin-shell"]'),
        };
      });
      expect(pressed.same, "the press on a turn's time drew Details anew").toBe(true);
      expect(
        pressed.hidden,
        "Details was hidden for a moment of the press on a turn's time"
      ).toEqual([]);

      const file = historyPanel(page).getByRole("link", { exact: true, name: "phone-shot.png" });
      await file.click();
      await page.mouse.move(0, 0);
      await expect(marginShell(page), "the history's link left Details over the page").toBeHidden();

      await gotoIssue(page, `/issues/${seeded.key}/activity`);
      await expect(marginShell(page)).toBeVisible();
      await seededHistoryEntry(page, historyItem(page, seeded.message), seeded.messageAt);
      await historyPanel(page).locator(`[data-history-reply="${seeded.message}"]`).click();
      await expect(marginShell(page), "Reply left Details over the page").toBeHidden();
    }
  );
});

// SLOW(>=2s): an issue with three entries written, a sign-in, one load of the issue at 390 px,
test("on a phone, a reply sent from a turn of the daemon's thread in the history reopens Details on the history and lands on the reply, focused @phone @phone-only", async ({
  browser,
}) => {
  await phase(browser, seedHistoryTurns, async (page, seeded) => {
    await page.setViewportSize(PHONE);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await openDetails(page);
    const turn = historyItem(page, seeded.daemon.id);
    await expect(turn, "the panel's history draws no turn of the daemon's thread").toHaveCount(1);
    await turn.locator(`[data-history-reply="${seeded.daemon.id}"]`).click();
    await expect(marginShell(page), "Reply left Details over the box at the foot").toBeHidden();
    await expect(composerTarget(page), "the history's Reply draws no target line").toBeVisible();
    const words = "A reply to the daemon's turn, sent from the box on a phone.";
    await sendFromComposer(page, words);
    await expect(
      marginShell(page),
      "the reply sent with Details shut did not open Details again"
    ).toBeVisible();
    const reply = historyPanel(page)
      .locator(`[data-history-entry="thread:${seeded.daemon.id}"] [data-history-item]`)
      .filter({ hasText: words });
    await expect(
      reply,
      "the reply is not drawn in the panel's history under the daemon's turn"
    ).toHaveCount(1);
    await expect
      .poll(() => focusInside(reply), { message: "the focus is not on the reply in the history" })
      .toBe(true);
    await expect
      .poll(
        async () => {
          const drawn = await reply.boundingBox();
          return drawn !== null && wholly(drawn, await historyViewport(page));
        },
        { message: "the reply in the history is not wholly in Details' view" }
      )
      .toBe(true);
  });
});

function longCitingLines(reference: string): string[] {
  return Array.from({ length: 8 }, (_, index) =>
    index === 0
      ? `Bob's long note cites ${reference} first.`
      : `Line ${index + 1} of Bob's long note on the statement, which runs on past five lines.`
  );
}

interface DrawnWords {
  readonly clamp: string;
  readonly hidden: number;
  readonly lines: number;
  readonly text: string;
}

function measureWords(words: Locator): Promise<DrawnWords[]> {
  return words.evaluateAll((elements) =>
    elements.map((element) => {
      const style = getComputedStyle(element);
      return {
        clamp: style.webkitLineClamp,
        hidden: element.scrollHeight - element.clientHeight,
        lines: element.getBoundingClientRect().height / Number.parseFloat(style.lineHeight),
        text: (element.textContent ?? "").replace(/\s+/gu, " ").trim(),
      };
    })
  );
}

function expectWordsWhole(drawn: DrawnWords | undefined, what: string): void {
  if (drawn === undefined) throw new Error(`${what} draws no words`);
  expect(drawn.lines, `${what} is drawn in five lines or fewer`).toBeGreaterThan(5);
  expect(drawn.clamp, `${what} is clamped`).toBe("none");
  expect(drawn.hidden, `${what} hides some of its words`).toBeLessThanOrEqual(1);
}

// SLOW(>=2s): a statement cited by two comments, one load of the issue and the list opened, read
test("what references the focused row opens from its facts, and each row leads to the citing node", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({
        project: "CORE",
        spec: ":::requirement{#r-cited}\nThe history is drawn in Details.\n:::\n",
        title: "What references a statement",
      });
      const reference = `dispatch://${issue.key}/spec#b-r-cited`;
      const comment = await createComment(
        issue.key,
        { body: `Bob checks ${reference} against the page.` },
        { login: "bob" }
      );
      await createComment(
        issue.key,
        { body: longCitingLines(reference).join("\n\n") },
        { login: "bob" }
      );
      const spec = await primarySpec(issue.key);
      return {
        comment: comment.id,
        key: issue.key,
        reference,
        specSlug: spec.slug,
        statement: blockNode(spec.slug, "r-cited"),
      };
    },
    async (page, seeded) => {
      const references: string[] = [];
      page.on("request", (request) => {
        const url = new URL(request.url());
        if (
          url.pathname === "/api/v1/references" &&
          url.searchParams.get("to") === seeded.reference
        ) {
          references.push(request.url());
        }
      });

      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expect(tree(page)).toBeVisible();
      await expectOpeningLanded(page);
      await focusThePage(page);
      await openDetails(page);
      await expect(focusedNodeFacts(page)).toHaveAttribute("data-focused-node", seeded.key);
      const control = focusedNodeFacts(page).getByRole("button", {
        exact: true,
        name: NODE_REFERENCES_WORDS.what_references,
      });
      await expect(control, "the issue draws a control of its own").toHaveCount(0);
      await closeDetails(page);

      const facts = await focusedRowFacts(page, seeded.statement);
      await expect(control).toHaveAttribute("aria-expanded", "false");
      expect(references, "the references were read before the reader asked").toEqual([]);
      await control.click();
      await page.mouse.move(0, 0);
      await expect(control).toHaveAttribute("aria-expanded", "true");
      const rows = facts.locator("[data-node-references] li");
      await expect(rows).toHaveCount(2);
      expect(references, "the references were not read once").toHaveLength(1);
      const short = rows.filter({ hasText: "Bob checks" });
      await expect(short).toContainText(NODE_REFERENCES_WORDS.kinds.comment);
      await expect(short).toContainText(
        "Bob checks The history is drawn in Details. against the page."
      );
      const long = rows.filter({ hasText: "Bob's long note" });
      await expect(long).toContainText(NODE_REFERENCES_WORDS.kinds.comment);
      await expect(long, "the long comment's row does not draw its words whole").toContainText(
        longCitingLines("The history is drawn in Details.").join(" ")
      );
      const [drawn] = await measureWords(long.getByRole("link"));
      expectWordsWhole(drawn, "the long comment's row");
      await expect(rows.getByRole("button"), "a row draws a control that cuts it").toHaveCount(0);
      for (const text of await rows.allTextContents()) {
        for (const name of ["dispatch://", seeded.specSlug, "spec block", "#b-"]) {
          expect(
            text,
            `a row of what references the statement names it by "${name}"`
          ).not.toContain(name);
        }
      }

      await focusRow(page, seeded.statement);
      await page.keyboard.press("j");
      await expect.poll(() => focusedNodeId(page)).not.toBe(seeded.statement);
      await page.keyboard.press("k");
      await expect.poll(() => focusedNodeId(page)).toBe(seeded.statement);
      await expect(control, "the list stayed open when the focus moved").toHaveAttribute(
        "aria-expanded",
        "false"
      );

      await control.click();
      await short.getByRole("link").click();
      await page.mouse.move(0, 0);
      await expect.poll(() => focusedNodeId(page)).toBe(seeded.comment);

      await page.route("**/api/v1/references?**", (route) =>
        new URL(route.request().url()).searchParams.get("to") === seeded.reference
          ? route.fulfill({
              body: JSON.stringify({ code: "INTERNAL", error: "refused" }),
              contentType: "application/json",
              status: 500,
            })
          : route.fallback()
      );
      references.length = 0;
      const again = await rowFacts(page, seeded.key, seeded.statement);
      await again
        .getByRole("button", { exact: true, name: NODE_REFERENCES_WORDS.what_references })
        .click();
      await expect(again).toContainText(ANSWER_LINES.references_unreadable);
      await expect(
        again.getByRole("button", { exact: true, name: CONTROL_LABELS.retry })
      ).toBeVisible();
      expect(
        references.length,
        "a failed read was asked more than three times"
      ).toBeLessThanOrEqual(3);
    }
  );
});

// SLOW(>=2s): a statement cited by a comment, one load of the issue with Details open, and a walk
test("at 1440 px Tab from a row passes through the box at the foot into its facts in Details, and reaches What references this row", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({
        project: "CORE",
        spec: ":::requirement{#r-tabbed}\nThe history is drawn in Details.\n:::\n",
        title: "Tab to what references a statement",
      });
      await createComment(
        issue.key,
        { body: `Bob checks dispatch://${issue.key}/spec#b-r-tabbed against the page.` },
        { login: "bob" }
      );
      const spec = await primarySpec(issue.key);
      return { key: issue.key, statement: blockNode(spec.slug, "r-tabbed") };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expect(tree(page)).toBeVisible();
      await expectOpeningLanded(page);
      const facts = await focusedRowFacts(page, seeded.statement);
      await focusRow(page, seeded.statement);
      await expect(facts, "the facts are not the statement's on its row").toHaveAttribute(
        "data-focused-node",
        seeded.statement
      );
      const control = facts.getByRole("button", {
        exact: true,
        name: NODE_REFERENCES_WORDS.what_references,
      });
      const walk = tabWalk(page, 60);

      await walk(
        composer(page).locator("*"),
        "Tab from the statement's row did not reach the box at the page's foot"
      );
      await expect(
        facts,
        "the facts in Details went back to the issue's as the focus went into the box at the page's foot"
      ).toHaveAttribute("data-focused-node", seeded.statement);
      await walk(
        control,
        `Tab from the box at the page's foot did not reach ${NODE_REFERENCES_WORDS.what_references} in the statement's facts in Details`
      );
      await expect(
        facts,
        "the facts in Details are not the statement's once Tab reached them"
      ).toHaveAttribute("data-focused-node", seeded.statement);
      await expect(control).toHaveAttribute("aria-expanded", "false");
      await page.keyboard.press("Enter");
      await expect(
        control,
        `Enter on ${NODE_REFERENCES_WORDS.what_references} did not open its list`
      ).toHaveAttribute("aria-expanded", "true");
      await expect(
        facts.locator("[data-node-references] li"),
        "the list does not hold the comment that cites the statement"
      ).toHaveCount(1);
    }
  );
});

// SLOW(>=2s): an issue with three entries written, a sign-in, one load of the issue and one reply.
test("a reply sent by keyboard from the box to an agent's comment in the history lands in the outline under it, focused and on screen", async ({
  browser,
}) => {
  await phase(browser, seedHistoryTurns, async (page, seeded) => {
    await page.setViewportSize(DESKTOP);
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(
      nodeRow(page, seeded.agent.id),
      "the outline draws the agent's comment before a person wrote in its thread"
    ).toHaveCount(0);
    await openDetails(page);
    await showWholeHistory(page);
    const turn = historyItem(page, seeded.agent.id);
    await expect(turn, "the panel's history draws no agent's comment").toHaveCount(1);
    await turn.locator(`[data-history-reply="${seeded.agent.id}"]`).focus();
    await page.keyboard.press("Enter");
    await expect(composerTarget(page), "the history's Reply draws no target line").toBeVisible();
    const words = "A reply by keyboard to the agent's comment, from the history.";
    await sendFromComposer(page, words);
    const reply = (await commentWithBody(seeded.key, undefined, words)).id;
    await expect
      .poll(() => parentOfRow(page, reply), {
        message: "the reply is not drawn in the outline under the agent's comment",
      })
      .toBe(seeded.agent.id);
    await expect
      .poll(() => focusedNodeId(page), { message: "the focus is not on the reply's row" })
      .toBe(reply);
    await expect
      .poll(() => clearOfBox(nodeRow(page, reply)), { message: "the reply's row is off screen" })
      .toBe(true);
    await expect(
      historyPanel(page).locator(`[data-history-entry="thread:${seeded.agent.id}"]`),
      "the history still draws the thread a person wrote in"
    ).toHaveCount(0);
    expect(
      await page.evaluate(() => document.activeElement === document.body),
      "the focus fell to the page's body after the reply was sent"
    ).toBe(false);
  });
});

const SERVING_TASK_LINES = [
  "Draw the history in Details.",
  "Read the history from the event log.",
] as const;

// SLOW(>=2s): a statement and a plan of two tasks written, the plan's index waited for, and one
test("what references the focused row names each task that serves it by the task's first line", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({
        project: "CORE",
        spec: ":::requirement{#r-served}\nThe history is drawn in Details.\n:::\n",
        title: "Two tasks serve a statement",
      });
      const statement = `dispatch://${issue.key}/spec#b-r-served`;
      const plan = await createIssueArtifact(issue.key, {
        content:
          `How ${issue.key} is built.\n\n` +
          `:::plan_task{#t-draw serves="${statement}"}\n` +
          `${SERVING_TASK_LINES[0]} Each entry keeps its day.\n:::\n\n` +
          `:::plan_task{#t-read serves="${statement}"}\n` +
          `${SERVING_TASK_LINES[1]} It pages two hundred at a time.\n:::\n`,
        name: "plan.md",
      });
      await expect
        .poll(
          async () =>
            (await getIssueCoverage(issue.key)).requirements?.find(
              (row) => row.block_id === "r-served"
            )?.plan_tasks,
          `the plan's two tasks never came to serve ${statement}`
        )
        .toBe(2);
      const spec = await primarySpec(issue.key);
      return {
        key: issue.key,
        planSlug: plan.artifact.slug,
        specSlug: spec.slug,
        statement: blockNode(spec.slug, "r-served"),
      };
    },
    async (page, seeded) => {
      const facts = await rowFacts(page, seeded.key, seeded.statement);
      const references = facts.locator("[data-node-references]");
      await references
        .getByRole("button", { exact: true, name: NODE_REFERENCES_WORDS.what_references })
        .click();
      const rows = references.locator("li");
      await expect(rows, "the list does not draw one row per serving task").toHaveCount(2);
      for (const line of SERVING_TASK_LINES) {
        await expect(
          rows.getByRole("link", { exact: true, name: line }),
          `no row names its task by the task's first line "${line}"`
        ).toHaveCount(1);
      }
      for (const text of await rows.allTextContents()) {
        expect(text, "a task's row does not say what the task does for the statement").toContain(
          NODE_REFERENCES_WORDS.edges.serves
        );
        for (const name of [
          "dispatch://",
          seeded.planSlug,
          seeded.specSlug,
          "#b-",
          "t-draw",
          "t-read",
          ":::",
          "Each entry keeps its day.",
          "It pages two hundred at a time.",
        ]) {
          expect(
            text,
            `a row of what references the statement names its task by "${name}"`
          ).not.toContain(name);
        }
      }
    }
  );
});

const LONG_OPENER_TASK_LINES = [
  "Draw the history in Details.",
  "Read the history from the event log one page of two hundred events at a time, newest first.",
] as const;

// SLOW(>=2s): a spec of 41 statements and a plan of two tasks written, the plan's index waited for,
test("what references the focused row names a task whose block opens with long attributes by the task's first line", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const pads = Array.from({ length: 40 }, (_, index) => `r-p${String(index).padStart(2, "0")}`);
      const issue = await createIssue({
        project: "CORE",
        spec: [
          ":::requirement{#r-served}\nThe history is drawn in Details.\n:::\n",
          ...pads.map((id) => `:::requirement{#${id}}\nStatement ${id}.\n:::\n`),
        ].join("\n"),
        title: "Two tasks with long openings serve a statement",
      });
      const address = (id: string) => `dispatch://${issue.key}/spec#b-${id}`;
      const opener = (task: string, atLeast: number): string => {
        const serves = [address("r-served")];
        const line = () => `:::plan_task{#${task} serves="${serves.join(" ")}"}`;
        for (const id of pads) {
          if (line().length >= atLeast) break;
          serves.push(address(id));
        }
        return line();
      };
      const long = opener("t-long", 520);
      const cut = opener("t-cut", 420);
      expect(
        long.length,
        "the first task's opening line is no longer than the excerpt"
      ).toBeGreaterThan(480);
      expect(
        cut.length,
        "the second task's opening line leaves its first sentence uncut"
      ).toBeLessThan(480 - 20);
      expect(
        cut.length + 1 + LONG_OPENER_TASK_LINES[1].length,
        "the excerpt's cut does not fall inside the second task's first sentence"
      ).toBeGreaterThan(480);
      const statement = address("r-served");
      await createIssueArtifact(issue.key, {
        content:
          `How ${issue.key} is built.\n\n` +
          `${long}\n${LONG_OPENER_TASK_LINES[0]} Each entry keeps its day.\n:::\n\n` +
          `${cut}\n${LONG_OPENER_TASK_LINES[1]} The read mark stays.\n:::\n`,
        name: "plan.md",
      });
      await expect
        .poll(
          async () =>
            (await getIssueCoverage(issue.key)).requirements?.find(
              (row) => row.block_id === "r-served"
            )?.plan_tasks,
          `the plan's two tasks never came to serve ${statement}`
        )
        .toBe(2);
      const spec = await primarySpec(issue.key);
      return { key: issue.key, statement: blockNode(spec.slug, "r-served") };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expect(tree(page)).toBeVisible();
      await expectOpeningLanded(page);
      const facts = await focusedRowFacts(page, seeded.statement);
      const references = facts.locator("[data-node-references]");
      await references
        .getByRole("button", { exact: true, name: NODE_REFERENCES_WORDS.what_references })
        .click();
      const rows = references.locator("li");
      await expect(rows, "the list does not draw one row per serving task").toHaveCount(2);
      for (const line of LONG_OPENER_TASK_LINES) {
        await expect(
          rows.getByRole("link", { exact: true, name: line }),
          `no row names its task by the task's first line "${line}"`
        ).toHaveCount(1);
      }
      for (const text of await rows.allTextContents()) {
        for (const markup of [":::", "{#", "serves=", "dispatch://"]) {
          expect(text, `a row of what references the statement draws "${markup}"`).not.toContain(
            markup
          );
        }
      }
    }
  );
});

const QUOTING_CODE_NEXT_LINE = "read the log one page at a time";

// SLOW(>=2s): a statement, a plan of one task and a note whose code quotes it written, the note's
test("what references the focused row names a code block that quotes it by the first line of its code, as code", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({
        project: "CORE",
        spec: ":::requirement{#r-served}\nThe history is drawn in Details.\n:::\n",
        title: "A note's code quotes a task",
      });
      const statement = `dispatch://${issue.key}/spec#b-r-served`;
      const plan = await createIssueArtifact(issue.key, {
        content:
          `How ${issue.key} is built.\n\n` +
          `:::plan_task{#t-draw serves="${statement}"}\n` +
          `${SERVING_TASK_LINES[0]} Run \`make history\` first.\n:::\n`,
        name: "plan.md",
      });
      const task = `dispatch://${issue.key}/artifact/${plan.artifact.slug}#b-t-draw`;
      const notes = await createIssueArtifact(issue.key, {
        content: `How the history is read.\n\n\`\`\`\nopen ${task}\n${QUOTING_CODE_NEXT_LINE}\n\`\`\`\n`,
        name: "notes.md",
      });
      const document = `dispatch://${issue.key}/artifact/${notes.artifact.slug}`;
      await expect
        .poll(
          async () =>
            ((await referencesTo(task)).edges ?? []).some(
              (edge) =>
                edge.kind === "mentions" &&
                edge.node.kind === "block" &&
                edge.node.document === document
            ),
          `the note's code block never came to reference ${task}`
        )
        .toBe(true);
      return {
        key: issue.key,
        line: `open ${task}`,
        task: blockNode(plan.artifact.slug, "t-draw"),
      };
    },
    async (page, seeded) => {
      const facts = await rowFacts(page, seeded.key, seeded.task);
      const references = facts.locator("[data-node-references]");
      await references
        .getByRole("button", { exact: true, name: NODE_REFERENCES_WORDS.what_references })
        .click();
      const quoting = references.locator("li").filter({ has: page.locator("code") });
      await expect(quoting, "no row draws the code block's line as code").toHaveCount(1);
      const code = quoting.locator("code");
      await expect(
        code,
        "the code block's row does not draw its code's first line as typed"
      ).toHaveText(seeded.line);
      await expect(
        quoting.getByRole("link", { exact: true, name: seeded.line }),
        "the code block's row is no link named by its code's first line"
      ).toHaveCount(1);
      await expect(code.locator("a"), "an address in the code is drawn as a link").toHaveCount(0);
      const spanned = rowWords(nodeRow(page, seeded.task)).locator("code").first();
      await expect(spanned, "the task's row draws no code span of its words").toHaveCount(1);
      const link = quoting.getByRole("link", { exact: true, name: seeded.line });
      const [drawn, span, ink] = await Promise.all(
        [code, spanned, link].map((element) =>
          element.evaluate((node) => {
            const style = getComputedStyle(node);
            return { color: style.color, family: style.fontFamily, weight: style.fontWeight };
          })
        )
      );
      expect(
        { family: drawn.family, weight: drawn.weight },
        "the code block's line is not drawn in the font of a code span"
      ).toEqual({ family: span.family, weight: span.weight });
      expect(drawn.color, "the code block's line is not drawn in its link's ink").toBe(ink.color);
      const text = ((await quoting.textContent()) ?? "").replace(/\s+/gu, " ");
      expect(text, "the code block's row does not say it is a document's").toContain(
        NODE_REFERENCES_WORDS.kinds.block
      );
      expect(text, "the code block's row names the task its code quotes").not.toContain(
        SERVING_TASK_LINES[0]
      );
      expect(text, "the code block's row draws its code's next line").not.toContain(
        QUOTING_CODE_NEXT_LINE
      );
      await expect(quoting.locator("[data-reference-time]"), "the row draws no day").toHaveCount(1);
    }
  );
});

const factsAsker = {
  actor: {
    id: "e2e-facts-asker",
    kind: "session" as const,
    origin: { session_title: "Facts asker (e2e)", tmux: "facts:2.1" },
  },
  as: "agent" as const,
};

const factsFollower = { id: "e2e-facts-follower", kind: "session" as const };

// SLOW(>=2s): a question written, reworded and followed, and one load of the issue.
test("the facts of a focused ask hold its edit history, its recipients and its copy handles", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "A question reworded once" });
      const ask = await createAsk(
        issue.key,
        { question: "Which store holds the drafts?" },
        factsAsker
      );
      await editAsk(ask.id, { question: "Which store holds a reply's drafts?" }, factsAsker);
      await followAsk(ask.id, factsFollower.id, factsFollower);
      await setLiveSessions([
        { session_id: factsAsker.actor.id, title: factsAsker.actor.origin.session_title },
        { session_id: factsFollower.id, title: "Facts follower (e2e)" },
      ]);
      return { ask: ask.id, key: issue.key };
    },
    async (page, seeded) => {
      const askReads: string[] = [];
      page.on("request", (request) => {
        const url = new URL(request.url());
        if (request.method() === "GET" && url.pathname === `/api/v1/asks/${seeded.ask}`) {
          askReads.push(url.pathname);
        }
      });
      const threadReads: Promise<boolean>[] = [];
      const threadRead = (response: Response) => {
        const url = new URL(response.url());
        if (
          response.request().method() === "GET" &&
          url.pathname === `/api/v1/issues/${seeded.key}/asks` &&
          url.searchParams.get("thread") === "1"
        ) {
          threadReads.push(
            response
              .json()
              .then((rows: IssueAskThreadRow[]) =>
                rows.some((row) => row.id === seeded.ask && row.thread != null)
              )
          );
        }
      };
      page.on("response", threadRead);

      const shut = await watchLoad(page);
      await expectNothingLater(page, shut, async () => {
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expect(tree(page)).toBeVisible();
      });
      const row = nodeRow(page, seeded.ask).first();
      await expect(row, "the question is not a row of the outline").toBeVisible();
      await row.focus();
      await expect(row, "the question's row did not take the focus").toBeFocused();
      await expect.poll(() => focusedNodeId(page)).toBe(seeded.ask);
      await expectNothingLater(page, shut, () => expect(marginShell(page)).toBeHidden());
      expect(askReads, "the facts read the question with Details shut").toEqual([]);
      page.off("response", threadRead);
      const threadsBeforeOpen = threadReads.length;
      const threadHeld = (await Promise.all(threadReads)).some((holds) => holds);

      const opened = await watchLoad(page);
      await openDetails(page);
      const facts = focusedNodeFacts(page);
      await expect(
        facts.getByRole("heading", { exact: true, name: PROPERTY_LABELS.focused_node }),
        "Details draws no facts of the row the reader is on"
      ).toBeVisible();
      await expect(facts.getByText(/^Edited /), "the ask's edit is not in its facts").toBeVisible();
      await facts.getByText("Show 1 previous version", { exact: true }).click();
      await expect(facts.getByText("Which store holds the drafts?", { exact: true })).toBeVisible();
      await expect(facts.getByText(/^Reworded by /)).toBeVisible();

      const recipients = facts.getByRole("region", { name: "Recipients" });
      await expect(
        recipients.getByRole("heading", { name: "Reaches 2" }),
        "the question's recipients are not in its facts"
      ).toBeVisible();
      const followers = recipients.getByRole("list", { name: "Followers" });
      await expect(followers).toContainText(factsAsker.actor.origin.session_title);
      await expect(followers).toContainText("Facts follower (e2e)");

      await expect(facts.getByText(`${CONTROL_LABELS.written_by}:`, { exact: true })).toBeVisible();
      const { session_title: askerTitle, tmux: askerTmux } = factsAsker.actor.origin;
      const handles = [
        `Copy session ID ${factsAsker.actor.id}`,
        `Copy session title ${askerTitle}`,
        `Copy tmux target ${askerTmux}`,
      ];
      for (const name of handles) {
        await expect(facts.getByRole("button", { exact: true, name })).toHaveCount(0);
      }
      const askerName = (expanded: boolean) =>
        facts.getByRole("button", { exact: true, expanded, name: askerTitle });
      await askerName(false).click();
      await expect(askerName(true), "the asker's name did not open its handles").toBeVisible();
      for (const name of handles) {
        await expect(
          facts.getByRole("button", { exact: true, name }),
          `the asker's handles hold no "${name}"`
        ).toBeVisible();
      }
      const copyId = facts.getByRole("button", { exact: true, name: handles[0] });
      await copyId.focus();
      await page.keyboard.press("Enter");
      await expect(
        facts.getByRole("status").filter({ hasText: "Copied" }),
        "a copy from the asker's handles says nothing"
      ).toBeVisible();
      await expect(copyId, "a copy from the asker's handles took the focus").toBeFocused();

      await expectNothingLater(page, opened, () => expect(askerName(true)).toBeVisible());
      const most = threadHeld ? 0 : 1;
      expect(
        askReads.length,
        `Details read the question ${askReads.length} times, where ${threadsBeforeOpen} reads of the questions' threads before it opened ${threadHeld ? "held" : "did not hold"} its thread`
      ).toBeLessThanOrEqual(most);
    },
    { details: "shut" }
  );
});

// SLOW(>=2s): a question written, and one load of the issue and six copies at each of four sizes.
test("the note of a copy from a question's asker covers no words, with a mouse, on a phone, on a wide touch screen and with a 32 px font at 280 px", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A question and its asker" });
  const asker = {
    ...factsAsker,
    actor: {
      ...factsAsker.actor,
      origin: {
        ...factsAsker.actor.origin,
        tmux: "legion-workspace-for-the-nightly-release-pipeline:12.3",
      },
    },
  };
  const ask = await createAsk(issue.key, { question: "Which store holds the drafts?" }, asker);
  for (const [hasTouch, width, font] of [
    [false, DESKTOP.width, 16],
    [true, 390, 16],
    [true, DESKTOP.width, 16],
    [true, 280, 32],
  ] as const) {
    const alice = await asUser(browser, "alice", { hasTouch });
    try {
      await withIssuePage(alice, "alice");
      const page = await alice.newPage();
      await page.addInitScript(() => {
        navigator.clipboard.writeText = () =>
          document.documentElement.hasAttribute("data-refuse-copies")
            ? Promise.reject(new Error("refused"))
            : Promise.resolve();
        document.execCommand = () => false;
      });
      await page.setViewportSize({ height: DESKTOP.height, width });
      await gotoIssue(page, `/issues/${issue.key}/conversation`);
      await nodeRow(page, ask.id).first().focus();
      await openDetails(page);
      const facts = focusedNodeFacts(page);
      await facts
        .getByRole("button", { expanded: false, name: factsAsker.actor.origin.session_title })
        .click();
      await page.evaluate((size) => {
        document.documentElement.style.fontSize = `${size}px`;
      }, font);
      for (const says of ["Copied", "Copy failed"]) {
        await page.evaluate(
          (refuse) => document.documentElement.toggleAttribute("data-refuse-copies", refuse),
          says === "Copy failed"
        );
        for (const copy of ["Copy session ID ", "Copy session title ", "Copy tmux target "]) {
          const button = facts.getByRole("button", { name: new RegExp(`^${copy}`) });
          const part = button.locator("..");
          await button.click();
          const note = part.getByRole("status");
          await expect(note).toHaveText(says);
          const said = `at ${width} px ${hasTouch ? "by touch" : "with a mouse"} with a font of ${font} px, "${says}" of "${copy.trim()}"`;
          expect.soft(await wordsUnder(note), said).toEqual([]);
          if (says === "Copied") continue;
          expect.soft(await wordsUnder(part.locator("code")), `${said}, its text`).toEqual([]);
        }
      }
    } finally {
      await alice.close();
    }
  }
});

// SLOW(>=2s): a question written, and one load of the issue on a wide touch screen.
test("on a wide touch screen the press areas of a question's copy handles cover no other control", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A question asked by touch" });
  const asker = {
    ...factsAsker,
    actor: {
      ...factsAsker.actor,
      origin: { ...factsAsker.actor.origin, tmux: "nightly-release-pipeline-on-the-shared:2.1" },
    },
  };
  const ask = await createAsk(issue.key, { question: "Which store holds the drafts?" }, asker);
  const alice = await asUser(browser, "alice", { hasTouch: true });
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: DESKTOP.height, width: DESKTOP.width });
    await gotoIssue(page, `/issues/${issue.key}/conversation`);
    await nodeRow(page, ask.id).first().focus();
    await openDetails(page);
    const facts = focusedNodeFacts(page);
    await facts
      .getByRole("button", { expanded: false, name: factsAsker.actor.origin.session_title })
      .tap();
    const tmux = facts.getByRole("button", { name: /^Copy tmux target / });
    await expect(tmux).toBeInViewport({ ratio: 1 });
    const [first, last] = await Promise.all([
      facts.getByRole("button", { name: /^Copy session ID / }).boundingBox(),
      tmux.boundingBox(),
    ]);
    expect(last?.y, "the tmux target is not on a line of its own").toBeGreaterThan(first?.y ?? 0);
    expect(await coveredPresses(page, "dd:has([aria-label^='Copy session ID'])")).toEqual([]);
  } finally {
    await alice.close();
  }
});

const LISTS_ARCHITECTURE = "acme/lists-architecture";

const LONG_LIST = PAGE_SIZE + 5;

const MANY_COMPONENTS = Array.from(
  { length: LONG_LIST },
  (_, index) => `part-${String(index + 1).padStart(2, "0")}`
);

function citingNoteLines(key: string, number: number): string[] {
  const note = String(number).padStart(2, "0");
  return [
    `Note ${note} of the other issue cites dispatch://${key} in its first line.`,
    ...Array.from({ length: 6 }, (_, line) => `Line ${line + 2} of note ${note}.`),
  ];
}

async function seedLongLists() {
  await Promise.all([
    createProject({ key: "CORE", name: "Core" }),
    seedFakeGithub({
      [LISTS_ARCHITECTURE]: {
        contents: "read",
        files: Object.fromEntries(
          MANY_COMPONENTS.map((id) => [`${id}.md`, `---\ntitle: Component ${id}\n---\nA part.\n`])
        ),
        installation_id: 421,
      },
    }),
  ]);
  await putArchitectureSource("CORE", { branch: "main", repo: LISTS_ARCHITECTURE });
  const source = await syncArchitectureSource("CORE", LISTS_ARCHITECTURE);
  if (source.last_error !== null) {
    throw new Error(`the component model did not import: ${source.last_error}`);
  }
  const issue = await createIssue({
    components: { ids: MANY_COMPONENTS, mode: "explicit" },
    project: "CORE",
    spec: ":::requirement{#r-cited}\nEvery list draws 20 entries at a time.\n:::\n",
    title: "An issue whose lists run past 20",
  });
  await Promise.all(
    Array.from({ length: LONG_LIST - 1 }, (_, index) =>
      createIssueArtifact(issue.key, {
        content: `Notes ${index + 1}.\n`,
        name: `notes-${String(index + 1).padStart(2, "0")}.md`,
      })
    )
  );
  await Promise.all(
    Array.from({ length: LONG_LIST }, (_, index) =>
      createIssue({
        blocked_by: [issue.key],
        force: true,
        project: "CORE",
        title: `Waits on the issue (${index + 1})`,
      })
    )
  );
  await Promise.all(
    Array.from({ length: LONG_LIST }, (_, index) =>
      createComment(
        issue.key,
        { body: `Citing comment ${index + 1} reads dispatch://${issue.key}/spec#b-r-cited.` },
        { login: "bob" }
      )
    )
  );
  const other = await createIssue({
    force: true,
    project: "CORE",
    title: "Another issue, whose comments cite the first",
  });
  await Promise.all(
    Array.from({ length: LONG_LIST }, (_, index) =>
      createComment(
        other.key,
        { body: citingNoteLines(issue.key, index + 1).join("\\\n") },
        { login: "bob" }
      )
    )
  );
  const spec = await primarySpec(issue.key);
  return { key: issue.key, statement: blockNode(spec.slug, "r-cited") };
}

async function showEveryEntry(
  entries: Locator,
  more: Locator,
  total: number,
  what: string,
  focused: (index: number) => Promise<boolean> = (index) => focusInside(entries.nth(index))
): Promise<void> {
  for (let drawn = PAGE_SIZE; drawn < total; drawn += PAGE_SIZE) {
    await expect(entries, `${what} drew another count than ${drawn}`).toHaveCount(drawn);
    await expect(more, `${what}'s Show more does not say ${total - drawn} are left`).toHaveText(
      showMoreName(total - drawn)
    );
    await more.click();
    await more.page().mouse.move(0, 0);
    await expect(entries, `${what}'s Show more did not draw the next entries`).toHaveCount(
      Math.min(drawn + PAGE_SIZE, total)
    );
    await expect
      .poll(() => focused(drawn), `${what}'s Show more left the focus off the first entry it drew`)
      .toBe(true);
  }
  await expect(more, `${what}'s Show more stayed with every entry drawn`).toHaveCount(0);
}

// SLOW(>=2s): an architecture model, 25 issues, 24 documents and 50 comments written, and one
test("each list of Details shows 20 entries and a control for the next 20", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedLongLists, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await openDetails(page);

    const blocks = detailsRow(page, PROPERTY_LABELS.blocks);
    const blocking = blocks.getByRole("link");
    await expect(blocking, "Blocks drew 10 entries, not 20").toHaveCount(PAGE_SIZE);
    await showEveryEntry(
      blocking,
      blocks.getByRole("button", { name: CONTROL_LABELS.show_more }),
      LONG_LIST,
      "Blocks"
    );

    const components = detailsRow(page, PROPERTY_LABELS.components);
    await expect(components).toContainText(`Component ${MANY_COMPONENTS[0]}`);
    const chips = components
      .locator('[data-testid="issue-components"] > *')
      .filter({ hasText: /^Component part-\d+$/ })
      .filter({ visible: true });
    await showEveryEntry(
      chips,
      components.getByRole("button", { name: CONTROL_LABELS.show_more }),
      LONG_LIST,
      "Components"
    );

    await openFilesList(page);
    const documents = filesList(page).getByRole("link");
    await showEveryEntry(
      documents,
      filesList(page).locator("xpath=..").getByRole("button", { name: CONTROL_LABELS.show_more }),
      LONG_LIST,
      "Files and documents"
    );

    const { control: referencedBy, panel } = await openReferencedBy(page);
    const referenceRows = panel.locator("[data-reference-rows]");
    const counted = new RegExp(`^${PROPERTY_LABELS.referenced_by} \\((\\d+)\\)$`, "u");
    await expect(referencedBy).toHaveText(counted);
    const listed = Number(counted.exec((await referencedBy.textContent()) ?? "")?.[1]);
    expect(
      listed,
      "Referenced by does not count the issues the issue blocks and the comments that cite it"
    ).toBeGreaterThanOrEqual(LONG_LIST * 2);
    await showEveryEntry(
      referenceRows,
      panel.getByRole("button", { name: new RegExp(`^${CONTROL_LABELS.show_more} \\(`, "u") }),
      listed,
      "Referenced by",
      (index) =>
        referenceRows.nth(index).evaluate((row) => {
          const card =
            row.parentElement?.firstElementChild === row ? row.parentElement?.parentElement : row;
          return card?.contains(document.activeElement) === true;
        })
    );
    const excerpts = await measureWords(referenceRows.locator(":scope > div > .dispatch-markdown"));
    for (let number = 1; number <= LONG_LIST; number += 1) {
      const lines = citingNoteLines(seeded.key, number);
      const drawn = excerpts.filter((excerpt) => excerpt.text.includes(lines[1] ?? ""));
      expect(drawn, `Referenced by draws no citing comment ${number}`).toHaveLength(1);
      for (const excerpt of drawn) {
        for (const line of [...(lines[0] ?? "").split(/ dispatch:\S+ /u), ...lines.slice(1)]) {
          expect(excerpt.text, `Referenced by cut citing comment ${number}`).toContain(line);
        }
        expectWordsWhole(excerpt, `citing comment ${number}`);
      }
    }
    await expect(
      panel
        .locator("[data-reference-card]")
        .filter({ hasText: /Line 2 of note \d{2}\./u })
        .getByRole("button", { name: /^Show (?:more|less)$/u }),
      "Referenced by draws a control that cuts a citing comment"
    ).toHaveCount(0);

    const facts = await focusedRowFacts(page, seeded.statement);
    const references = facts.locator("[data-node-references]");
    await references
      .getByRole("button", { exact: true, name: NODE_REFERENCES_WORDS.what_references })
      .click();
    const rows = references.locator("li");
    await showEveryEntry(
      rows,
      references.getByRole("button", { name: CONTROL_LABELS.show_more }),
      LONG_LIST,
      "What references the statement"
    );
  });
});

async function seedHeldHistory(): Promise<string> {
  const key = await seedHeldRows({ waiting: false });
  for (let index = 0; index < 30; index += 1) {
    await createMessage(key, { body: `A note of the daemon's ${index}.` }, asDaemon);
  }
  return key;
}

function rowsInDetailsView(page: Page): Promise<Record<string, number>> {
  return page.evaluate(() => {
    const history = document.querySelector('[data-testid="issue-history"]');
    let box = history?.parentElement ?? null;
    while (box !== null && !/^(auto|scroll)$/.test(getComputedStyle(box).overflowY)) {
      box = box.parentElement;
    }
    const view = box?.getBoundingClientRect() ?? { bottom: window.innerHeight, top: 0 };
    const named: [string, Element][] = [];
    const heading = history?.querySelector("h2");
    if (heading) named.push(["the history's heading", heading]);
    for (const entry of document.querySelectorAll("[data-history-entry]")) {
      named.push([`entry ${entry.getAttribute("data-history-entry")}`, entry]);
    }
    for (const row of document.querySelectorAll(
      '[data-testid="issue-property-groups"] section > dl > div'
    )) {
      named.push([`the row "${row.textContent?.trim().slice(0, 24)}"`, row]);
    }
    const seen: Record<string, number> = {};
    for (const [name, element] of named) {
      const { bottom, top } = element.getBoundingClientRect();
      if (bottom > view.top && top < view.bottom) seen[name] = Math.round(top);
    }
    return seen;
  });
}

async function settledRows(page: Page): Promise<Record<string, number>> {
  let settled: Record<string, number> = {};
  await expect
    .poll(
      async () => {
        const first = await rowsInDetailsView(page);
        await nextFrames(page);
        settled = await rowsInDetailsView(page);
        return JSON.stringify(settled) === JSON.stringify(first);
      },
      { message: "Details' rows kept moving" }
    )
    .toBe(true);
  return settled;
}

function movedRows(before: Record<string, number>, after: Record<string, number>): string[] {
  return Object.entries(before).flatMap(([name, top]) => {
    const now = after[name];
    if (now !== undefined && Math.abs(now - top) <= 1) return [];
    return [`${name} from ${top} px to ${now === undefined ? "out of the view" : `${now} px`}`];
  });
}

async function restThePointer(page: Page, point: { x: number; y: number }): Promise<void> {
  await page.mouse.move(point.x, point.y);
  await page.mouse.move(point.x + 3, point.y + 1);
  await nextFrames(page);
}

async function afterOpener(
  browser: Browser,
  key: string,
  opener: "t o" | "t v",
  titles: Promise<void>
): Promise<{ context: BrowserContext; page: Page }> {
  if (opener === "t o") return afterTo(browser, key, DESKTOP, { titles }, "whole");
  const context = await reader(browser, "alice");
  await context.addInitScript(SDB_PROBE);
  await withDetailsShut(context, "alice");
  const page = await context.newPage();
  await page.setViewportSize(DESKTOP);
  await page.route("**/api/v1/reference-targets?**", async (route) => {
    await titles;
    await route.continue();
  });
  await gotoIssue(page, `/issues/${key}/conversation`);
  await expectIssuePageDrawn(page);
  await expect(marginShell(page)).toBeHidden();
  await focusThePage(page);
  await page.keyboard.press("t");
  await page.keyboard.press("v");
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/activity$`));
  await expect(historyPanel(page), "t v did not focus the history").toBeFocused();
  return { context, page };
}

test("t o, a wheel to the history and the pointer coming to rest on its newest entry: Blocked by growing wholly above Details' view moves no row in the view", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const key = await seedHeldHistory();
  const titles = Promise.withResolvers<void>();
  const { context, page } = await afterTo(
    browser,
    key,
    DESKTOP,
    { titles: titles.promise },
    "whole"
  );
  try {
    const entry = await newestHistoryEntry(page);
    await expect(entry, "the history drew no entry").toBeAttached();
    await nextFrames(page);
    const landed = await boxOf(entry, "the history's newest entry");
    await wheelOverDetails(page, Math.round(landed.y - 500));
    const view = await historyViewport(page);
    const blockedBy = detailsRow(page, PROPERTY_LABELS.blocked_by);
    const blocked = await boxOf(blockedBy, "Blocked by");
    expect(
      blocked.y + blocked.height <= view.top,
      `the wheel left Blocked by's foot at ${Math.round(blocked.y + blocked.height)} px, in the view from ${Math.round(view.top)}`
    ).toBe(true);
    const resting = await boxOf(entry, "the history's newest entry");
    expect(
      wholly(resting, view),
      `the wheel left the newest entry at ${Math.round(resting.y)} px, out of Details' view`
    ).toBe(true);
    await restThePointer(page, { x: resting.x + 60, y: resting.y + 12 });
    const before = await rowsInDetailsView(page);

    const grew = await grows(page, blockedBy, "Blocked by", titles.resolve, "Blocker 4:");
    const moved = movedRows(before, await settledRows(page));
    expect(
      moved,
      `Blocked by grew ${Math.round(grew)} px above Details' view and moved ${moved.join(", ")}`
    ).toEqual([]);
  } finally {
    titles.resolve();
    await context.close();
  }
});

interface ReaderPlace {
  readonly act: "nothing" | "Shift" | "Tab";
  readonly focus: "Details" | "page";
  readonly historyTop: number;
  readonly opener: "t o" | "t v";
}

const READER_PLACES: readonly ReaderPlace[] = (["t o", "t v"] as const).flatMap((opener, o) =>
  [0.45, 0.1, 0.75].flatMap((historyTop, t) =>
    (["Details", "page"] as const).map((focus, f) => ({
      act: (["nothing", "Shift", "Tab"] as const)[(o + t * 2 + f) % 3] ?? "nothing",
      focus,
      historyTop,
      opener,
    }))
  )
);

const RESTED_ENTRIES = 6;

async function sweepPlace(browser: Browser, key: string, place: ReaderPlace): Promise<string[]> {
  const focused = place.focus === "Details" ? "left in Details" : "moved to the page";
  const named = `${place.opener}, the focus ${focused}, then ${place.act}, then the wheel to the history's top at ${place.historyTop * 100} % of the view`;
  const moved: string[] = [];
  const titles = Promise.withResolvers<void>();
  const { context, page } = await afterOpener(browser, key, place.opener, titles.promise);
  try {
    const history = historyPanel(page);
    await newestHistoryEntry(page);
    await expect(historyEntries(page).first(), "the history drew no entry").toBeAttached();
    await nextFrames(page);
    if (place.focus === "page") await focusThePage(page);
    if (place.act !== "nothing") {
      await page.keyboard.press(place.act);
      await detailsStandStill(page, place.act);
    }
    const view = await historyViewport(page);
    const landed = await boxOf(history, "the history");
    const target = view.top + place.historyTop * (view.bottom - view.top);
    await sdbMark(page, "wheel-start");
    await wheelOverDetails(page, Math.round(landed.y - target));
    await sdbMark(page, "wheel-still");
    const blockedBy = detailsRow(page, PROPERTY_LABELS.blocked_by);
    const blocked = await boxOf(blockedBy, "Blocked by");
    expect(
      blocked.y + blocked.height <= view.top,
      `${named}: Blocked by's foot stood at ${Math.round(blocked.y + blocked.height)} px, in the view from ${Math.round(view.top)}`
    ).toBe(true);
    const entries = await historyEntries(page).evaluateAll(
      (all, shown) =>
        all
          .map((entry) => ({
            box: entry.getBoundingClientRect(),
            id: entry.getAttribute("data-history-entry") ?? "",
          }))
          .filter(({ box }) => box.top >= shown.top && box.bottom <= shown.bottom)
          .map(({ id }) => id),
      view
    );
    expect(entries.length, `${named}: no entry lies wholly in Details' view`).toBeGreaterThan(0);
    let growths = 0;
    for (const id of entries.slice(0, RESTED_ENTRIES)) {
      for (const part of ["upper", "lower"] as const) {
        const entry = history.locator(`[data-history-entry="${id}"]`);
        const at = await boxOf(entry, `entry ${id}`);
        await restThePointer(page, {
          x: at.x + 60,
          y: part === "upper" ? at.y + 8 : at.y + at.height - 8,
        });
        const before = await rowsInDetailsView(page);
        if (growths === 0) await sdbMark(page, "before-snapshot " + JSON.stringify(before));
        let grew = 300;
        if (growths === 0) {
          await sdbMark(page, "release");
          grew = await grows(page, blockedBy, "Blocked by", titles.resolve, "Blocker 4:");
          await sdbMark(page, "grows-returned " + Math.round(grew));
        } else {
          await blockedBy.evaluate((row, padding) => {
            (row as HTMLElement).style.paddingBottom = `${padding}px`;
          }, growths * 300);
        }
        growths += 1;
        const shifted = movedRows(before, await settledRows(page));
        if (growths === 1) {
          await sdbMark(page, "settled-check " + JSON.stringify(shifted));
          await sdbDump(page, named);
        }
        if (shifted.length > 0) {
          moved.push(
            `${named}, the pointer on entry ${entries.indexOf(id)}'s ${part} part: Blocked by grew ${Math.round(grew)} px above the view and moved ${shifted.join(", ")}`
          );
        }
      }
    }
  } finally {
    titles.resolve();
    await context.close();
  }
  return moved;
}

const READER_PLACE_GROUPS = new Map<string, ReaderPlace[]>();
for (const place of READER_PLACES) {
  const group = `${place.opener}, the history's top at ${place.historyTop * 100} % of the view`;
  READER_PLACE_GROUPS.set(group, [...(READER_PLACE_GROUPS.get(group) ?? []), place]);
}

for (const [group, places] of READER_PLACE_GROUPS) {
  test(`wherever the reader is in Details and wherever their pointer rests on the history, Blocked by growing above the view moves no row in it (${group})`, async ({
    browser,
  }) => {
    test.setTimeout(60_000 + places.length * 35_000);
    const key = await seedHeldHistory();
    const moved: string[] = [];
    for (const place of places) moved.push(...(await sweepPlace(browser, key, place)));
    expect(moved, moved.join("\n")).toEqual([]);
  });
}

interface SeededRun {
  readonly ended: string | null;
  readonly fields: Readonly<Record<string, string>>;
  readonly id: string;
  readonly input: Parameters<typeof putStep>[2];
  readonly started: string | null;
}

const stepAt = (time: string) => `2026-11-16T${time}:00Z`;

async function seedSteps(): Promise<{ key: string; runs: readonly SeededRun[] }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Runs of two tasks" });
  const agent = (role: string) => `legion-core-${issue.key.toLowerCase()}-${role}`;
  const { none, step_results: results } = CONTROL_LABELS;
  const run = (input: SeededRun["input"], fields: SeededRun["fields"]): SeededRun => ({
    ended: input.ended_at ?? null,
    fields: { ...fields, task: input.task ?? "" },
    id: crypto.randomUUID(),
    input,
    started: input.started_at ?? null,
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
        result: results.passed,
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
        result: results.passed,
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
        result: results.failed,
        returned_to: "step 2",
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
        model: none,
        result: results.running,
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
        agent: none,
        attempt: "1",
        model: none,
        result: results.passed,
        role: "merger",
        step: "Merge",
        type: none,
      }
    ),
  ];
  for (const seeded of runs) await putStep(issue.key, seeded.id, seeded.input);
  return { key: issue.key, runs };
}

function newestFirst(runs: readonly SeededRun[]): string[] {
  const placeOf = (run: SeededRun) => run.started ?? run.ended ?? "";
  return [...runs]
    .sort((one, other) => placeOf(other).localeCompare(placeOf(one)))
    .map((run) => run.id);
}

// SLOW(>=2s): five step records written, and the issue loaded and Details opened at two widths.
test("the history draws each run of each task as its record holds it, whole at every width @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedSteps, async (page, seeded) => {
    const desktopProject = test.info().project.name !== "iphone";
    for (const width of desktopProject ? [1440, 390] : [390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${seeded.key}`);
      await openDetails(page);
      await showWholeHistory(page);
      for (const run of seeded.runs) await expectRunDrawn(page, run, `at ${width} px`);
      for (const run of seeded.runs) {
        const times = stepRun(page, run.id).locator("time");
        await expect(times).toHaveCount(
          [run.started, run.ended].filter((at) => at !== null).length
        );
      }
      expect(
        await historyRuns(page),
        `the runs are not newest first, each at its start, at ${width} px`
      ).toEqual(newestFirst(seeded.runs));
      await expect(historyPanel(page).getByRole("table")).toHaveCount(0);
      await expect(marginShell(page).getByTestId("issue-steps")).toHaveCount(0);
      expect(await runValuesUnread(page), `a value of a run is not whole at ${width} px`).toEqual(
        []
      );
      expect(
        await fieldsPastTheirEntry(page),
        `a field does not fit its entry at ${width} px`
      ).toEqual([]);
      await assertPageFits(page);
    }
  });
});

const STEPS_QUIET_MS = 3_500;

// SLOW(>=2s): writes five step records and waits for a real event, its first read and catch-up.
test("the history draws a run whose record reaches the server after its event's refresh has read", async ({
  browser,
}) => {
  await phase(browser, seedSteps, async (page, seeded) => {
    const reads = watchStepsReads(page, seeded.key);
    await page.clock.install();
    await gotoIssue(page, `/issues/${seeded.key}`);
    const beforeOpening = await page.evaluate(() => Date.now());
    await openDetails(page);
    await showWholeHistory(page);
    for (const run of seeded.runs) await expect(stepRun(page, run.id)).toHaveCount(1);
    await expect
      .poll(
        async () => {
          if (reads.answered(2)) return true;
          if (reads.sent() < 3 && reads.quietFor(0)) await page.clock.runFor(500);
          return false;
        },
        {
          intervals: [50],
          message: "the opening catch-up did not answer its first three steps reads",
          timeout: 30_000,
        }
      )
      .toBe(true);
    await page.clock.runFor(STEPS_QUIET_MS);
    expect(reads.sent(), "the opening catch-up read during the quiet interval").toBe(3);
    expect(reads.quietFor(0), "a steps read is still out before the status change").toBe(true);
    await page.clock.resume();

    const eventRead = reads.sent();
    await patchIssue(seeded.key, { status: "in_progress" });
    await expect
      .poll(() => reads.answered(eventRead), {
        message: "no read of the steps after the status moved has answered",
      })
      .toBe(true);
    const eventAnswerAt = await page.evaluate(() => Date.now());
    expect(
      eventAnswerAt - beforeOpening,
      "the status refresh did not answer before the opening's next scheduled read"
    ).toBeLessThan(15_000);

    const late = crypto.randomUUID();
    await putStep(seeded.key, late, {
      agent: `legion-core-${seeded.key.toLowerCase()}-reviewer`,
      generation: 1,
      kind: "step",
      model: "openai/gpt-6.1-sol",
      role: "reviewer",
      started_at: new Date().toISOString(),
      step: 4,
      task: "default",
      type: "review",
    });
    await expect(
      stepRun(page, late),
      "the run written after its event's read was never drawn"
    ).toHaveCount(1, { timeout: 10_000 });
    expect(await historyRuns(page)).toHaveLength(seeded.runs.length + 1);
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
test("the history names the experiment and the variant of the newest run once under its heading, and none where none is named", async ({
  browser,
}) => {
  await phase(browser, seedExperiment, async (page, seeded) => {
    for (const width of [1440, 390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${seeded.named}`);
      await openDetails(page);
      await showWholeHistory(page);
      const history = historyPanel(page);
      await expect(
        history.locator("[data-step-run]"),
        `the history of ${seeded.named} does not draw its three runs at ${width} px`
      ).toHaveCount(3);
      const line = history.locator("[data-step-variant]");
      await expect(
        line,
        `the history draws no experiment line for the newest run of ${seeded.named} at ${width} px`
      ).toHaveCount(1);
      await expect(line, `the experiment line at ${width} px`).toHaveText(
        "Experiment planning: variant b"
      );
      await expect(
        history.getByText(/^Experiment /u),
        `the history draws more than one experiment line at ${width} px`
      ).toHaveCount(1);
      await expect(
        history.locator("h2 + [data-step-variant]"),
        `the experiment line is not directly under the heading at ${width} px`
      ).toHaveCount(1);
      const lineTop = (await line.boundingBox())?.y ?? Number.POSITIVE_INFINITY;
      const firstRun = (await history.locator("[data-step-run]").first().boundingBox())?.y ?? 0;
      expect(lineTop, `the experiment line is not above the runs at ${width} px`).toBeLessThan(
        firstRun
      );

      await gotoIssue(page, `/issues/${seeded.unnamed}`);
      await openDetails(page);
      await showWholeHistory(page);
      await expect(history.locator("[data-step-run]")).toHaveCount(2);
      await expect(
        history.getByText(/^Experiment /u),
        `the history of ${seeded.unnamed} draws an experiment its newest run does not name at ${width} px`
      ).toHaveCount(0);
      await expect(history.locator("[data-step-variant]")).toHaveCount(0);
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

// SLOW(>=2s): a plan and four step records written, and the issue loaded and Details opened.
test("the history names the tasks of the plan each task needs, and says where its plan recorded none", async ({
  browser,
}) => {
  await phase(browser, seedPlannedSteps, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.planned}`);
    await openDetails(page);
    await showWholeHistory(page);
    await expect(
      historyPanel(page).locator("[data-step-run]"),
      `the history of ${seeded.planned} does not draw its four runs`
    ).toHaveCount(4);
    await expect(
      stepTask(page, "release").locator("[data-step-needs]"),
      "the history does not name the two tasks of the plan release needs"
    ).toHaveText("Needs docs, default");
    await expect(
      stepTask(page, "release").locator("h3 + [data-step-needs] + [data-step-planned]"),
      "release's line of needs is not directly under its heading and above its planned steps"
    ).toHaveCount(1);
    await expect(
      stepTask(page, "cleanup").locator("[data-step-needs]"),
      "the history does not say that cleanup's plan node recorded no needs"
    ).toHaveText("Needs not recorded");
    for (const task of ["docs", "default"]) {
      await expect(stepTask(page, task), `the history draws no group of ${task}`).toHaveCount(1);
    }
    await expect(taskRuns(page, "earlier"), "the history draws no run of earlier").toHaveCount(1);
    for (const task of ["docs", "default", "earlier"]) {
      await expect(
        stepTask(page, task).locator("[data-step-needs]"),
        `${task}, which needs no task or which the plan does not hold, draws a line of needs`
      ).toHaveCount(0);
    }
  });
});

// SLOW(>=2s): a plan and four step records written, and the issue loaded and Details opened.
test("the history lists the steps the plan gives each task, each with its place, name and state, above its runs", async ({
  browser,
}) => {
  await phase(browser, seedPlannedSteps, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.planned}`);
    await openDetails(page);
    await showWholeHistory(page);
    const { step_not_started: notStarted, step_results: results } = CONTROL_LABELS;
    for (const [task, steps] of [
      ["docs", [`1 implementer ${results.passed}`]],
      ["default", [`1 implementer ${results.passed}`, `2 reviewer ${results.running}`]],
      ["release", [`1 tester ${notStarted}`]],
      ["cleanup", [`1 reviewer ${notStarted}`]],
    ] as const) {
      const planned = stepTask(page, task).getByRole("list", {
        exact: true,
        name: `Planned steps of task ${task}`,
      });
      await expect(planned, `the history lists no planned steps of ${task}`).toHaveCount(1);
      await expect(
        planned.getByRole("listitem"),
        `the planned steps of ${task} do not each read their place, their name and their state`
      ).toHaveText([...steps]);
    }
    await expect(
      taskRuns(page, "default").and(
        historyPanel(page).locator(
          '[data-step-task="default"]:has(> [data-step-planned]) ~ * [data-step-run]'
        )
      ),
      "default's planned steps are not above its two runs"
    ).toHaveCount(2);
    await expect(taskRuns(page, "earlier"), "the history draws no run of earlier").toHaveCount(1);
    await expect(
      stepTask(page, "earlier").locator("[data-step-planned]"),
      "earlier, which the plan does not hold, lists planned steps"
    ).toHaveCount(0);
  });
});

// SLOW(>=2s): two plans and four step records written, and two issues loaded and Details opened.
test("the history says a task of the plan has no run yet in place of its runs, and draws a plan none of whose steps ran rather than None", async ({
  browser,
}) => {
  await phase(browser, seedPlannedAndUnrunSteps, async (page, seeded) => {
    await gotoIssue(page, `/issues/${seeded.planned}`);
    await openDetails(page);
    await showWholeHistory(page);
    for (const task of ["release", "cleanup"]) {
      await expect(
        stepTask(page, task).locator("[data-step-no-run]"),
        `the history does not say that none of ${task}'s steps has run`
      ).toHaveText(`No step of task ${task} has run yet.`);
      await expect(
        stepTask(page, task).locator("[data-step-planned] + [data-step-no-run]"),
        `${task}'s line is not directly under its planned steps`
      ).toHaveCount(1);
      await expect(taskRuns(page, task)).toHaveCount(0);
    }
    for (const task of ["docs", "default"]) {
      await expect(stepTask(page, task), `the history draws no group of ${task}`).toHaveCount(1);
    }
    await expect(taskRuns(page, "earlier"), "the history draws no run of earlier").toHaveCount(1);
    for (const task of ["docs", "default", "earlier"]) {
      await expect(
        stepTask(page, task).locator("[data-step-no-run]"),
        `${task}, which ran, says that none of its steps has run`
      ).toHaveCount(0);
    }

    await gotoIssue(page, `/issues/${seeded.unrun}`);
    await openDetails(page);
    await showWholeHistory(page);
    const history = historyPanel(page);
    await expect(
      history.locator("[data-step-no-run]"),
      `the history does not draw the tasks of ${seeded.unrun}'s plan, each saying none of its steps has run`
    ).toHaveText(["No step of task default has run yet.", "No step of task docs has run yet."]);
    await expect(
      history.locator("[data-step-run]"),
      `the history of ${seeded.unrun} draws a run`
    ).toHaveCount(0);
    await expect(
      history.getByText(CONTROL_LABELS.none, { exact: true }),
      `the history of ${seeded.unrun}, whose plan holds two tasks, reads None`
    ).toHaveCount(0);
  });
});

interface TimelineSeed {
  readonly earlier: SeededRun;
  readonly handoffs: {
    readonly implement: string;
    readonly plan: string;
    readonly review: string;
    readonly unreported: string;
  };
  readonly key: string;
  readonly runs: readonly SeededRun[];
}

const LONG_SHA = "3f9c2a7e1b4d6f8091a2b3c4d5e6f708192a3b4c";
const LONG_PATH = `packages/dispatch/${"nested-directory/".repeat(6)}handoff-body-load.ts`;
const LONG_URL = `https://example.com/${"segment-".repeat(22)}page`;

async function seedTimeline(): Promise<TimelineSeed> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "One timeline of runs" });
  const threeDaysAgo = Date.now() - 3 * 24 * 3_600_000;
  for (let index = 0; index < 22; index += 1) {
    const note = await createMessage(
      issue.key,
      { body: `An older note of the daemon's, ${index}.` },
      asDaemon
    );
    await setCreatedAt("messages", note.id, new Date(threeDaysAgo + index * 60_000).toISOString());
  }
  const write = async (phase: string, body: object) =>
    (await createHandoff(issue.key, phase, { phase, issue: issue.key, ...body }, implementer)).id;
  const handoffs = {
    plan: await write("plan", { summary: "The plan of the timeline." }),
    implement: await write("implement", {
      summary:
        "The first pass of the timeline: the history draws each run as one entry with the handoff it reported.",
      filesChanged: ["web/src/a.ts", "web/src/b.ts"],
      implementerProof: { verdict: "verified", how: "Each check passed." },
      head: LONG_SHA,
      commits: [LONG_PATH, LONG_SHA],
      links: { pullRequest: LONG_URL },
    }),
    review: await write("review", {
      decision: "changes_requested",
      keyFindings: [{ severity: "minor", file: "web/src/a.ts" }],
    }),
    unreported: await write("test", { summary: "A test pass no run reports." }),
  };
  const agent = (role: string) => `legion-core-${issue.key.toLowerCase()}-${role}`;
  const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
  const { none, step_results: results } = CONTROL_LABELS;
  const run = (input: SeededRun["input"], fields: SeededRun["fields"]): SeededRun => ({
    ended: input.ended_at ?? null,
    fields: { ...fields, task: input.task ?? "" },
    id: crypto.randomUUID(),
    input,
    started: input.started_at ?? null,
  });
  const earlier = run(
    {
      agent: agent("planner"),
      ended_at: ago(25 * 60),
      generation: 1,
      kind: "step",
      model: "anthropic/claude-opus-5",
      report: handoffs.plan,
      result: "passed",
      role: "planner",
      started_at: ago(26 * 60),
      step: 1,
      task: "default",
      type: "planning",
    },
    { agent: agent("planner"), attempt: "1", result: results.passed, role: "planner", step: "1" }
  );
  const runs = [
    run(
      {
        agent: agent("implementer"),
        generation: 1,
        kind: "step",
        role: "implementer",
        started_at: ago(2),
        step: 2,
        task: "default",
        type: "implementation",
      },
      {
        agent: agent("implementer"),
        attempt: "2",
        model: none,
        result: results.running,
        role: "implementer",
        step: "2",
        type: "implementation",
      }
    ),
    run(
      {
        agent: agent("reviewer"),
        ended_at: ago(2),
        generation: 1,
        kind: "step",
        model: "openai/gpt-6.1-sol",
        report: handoffs.review,
        result: "failed",
        returned_to: 2,
        role: "reviewer",
        started_at: ago(3),
        step: 4,
        task: "default",
        type: "review",
      },
      {
        agent: agent("reviewer"),
        attempt: "1",
        model: "openai/gpt-6.1-sol",
        result: results.failed,
        returned_to: "step 2",
        role: "reviewer",
        step: "4",
        type: "review",
      }
    ),
    run(
      {
        agent: agent("implementer"),
        ended_at: ago(3),
        generation: 1,
        kind: "step",
        model: "anthropic/claude-opus-5",
        report: handoffs.implement,
        result: "passed",
        role: "implementer",
        started_at: ago(4),
        step: 2,
        task: "default",
        type: "implementation",
      },
      {
        agent: agent("implementer"),
        attempt: "1",
        model: "anthropic/claude-opus-5",
        result: results.passed,
        role: "implementer",
        step: "2",
        type: "implementation",
      }
    ),
  ];
  for (const seeded of [earlier, ...[...runs].reverse()]) {
    await putStep(issue.key, seeded.id, seeded.input);
  }
  return { earlier, handoffs, key: issue.key, runs };
}

async function expectRunDrawn(page: Page, run: SeededRun, what: string): Promise<void> {
  const drawn = stepRun(page, run.id);
  await expect(drawn, `${what}: the history draws no entry of run ${run.id}`).toHaveCount(1);
  for (const [field, value] of Object.entries(run.fields)) {
    await expect(
      drawn.locator(`[data-step-field="${field}"] > dd`),
      `${what}: the ${field} of run ${run.id}`
    ).toHaveText(value);
  }
  await expect(
    drawn.locator('[data-step-field="returned_to"]'),
    `${what}: run ${run.id} names a step it went back to that its record does not`
  ).toHaveCount(run.fields.returned_to === undefined ? 0 : 1);
  for (const [field, at] of [
    ["started", run.started],
    ["ended", run.ended],
  ] as const) {
    const value = drawn.locator(`[data-step-field="${field}"] > dd`);
    await expect(value, `${what}: the ${field} of run ${run.id}`).toHaveText(
      at === null ? CONTROL_LABELS.none : await drawnInstant(page, at)
    );
    if (at !== null) {
      await expect
        .poll(
          async () => Date.parse((await value.locator("time").getAttribute("datetime")) ?? ""),
          { message: `${what}: the ${field} of run ${run.id} names another instant` }
        )
        .toBe(Date.parse(at));
    }
  }
}

// SLOW(>=2s): 22 messages, four handoffs and four runs written, and the history read live.
test("the history is the one timeline: each run holds the handoff it reported @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  const seeded = await seedTimeline();
  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    const handoffReads: string[] = [];
    const bodiesReads: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (/^\/api\/v1\/handoffs\/[0-9a-f-]{36}$/u.test(path)) handoffReads.push(path);
      if (path === `/api/v1/issues/${seeded.key}/handoffs/bodies`) bodiesReads.push(path);
    });
    await gotoIssue(page, `/issues/${seeded.key}/activity`);
    const history = historyPanel(page);
    await expect(history).toBeVisible();
    const { earlier, handoffs, runs } = seeded;

    const earlierRun = stepRun(page, earlier.id);
    await expect(earlierRun, "the run of an earlier day is not drawn").toHaveCount(1);
    await earlierRun.scrollIntoViewIfNeeded();
    await expect(
      earlierRun.locator(
        `[data-handoff-line="${handoffs.plan}"] ~ span [data-handoff-field="summary"]`
      ),
      "the handoff of an earlier day is not drawn open"
    ).toHaveText(/The plan of the timeline\.$/u);
    const { date } = await historyDayOf(page, earlier.started ?? "");
    await expect(earlierRun.locator("xpath=ancestor::li[@data-history-day][1]")).toHaveAttribute(
      "data-history-day",
      date
    );

    for (const run of runs) await expectRunDrawn(page, run, "today's runs");
    await expectRunDrawn(page, earlier, "the run of an earlier day");
    expect(await historyRuns(page), "the runs are not one entry each, newest first").toEqual([
      ...runs.map((run) => run.id),
      earlier.id,
    ]);

    const [running, reviewRun, implementRun] = runs;
    if (running === undefined || reviewRun === undefined || implementRun === undefined) {
      throw new Error("the seed wrote three runs today");
    }
    for (const [run, handoff] of [
      [implementRun, handoffs.implement],
      [reviewRun, handoffs.review],
      [earlier, handoffs.plan],
    ] as const) {
      await expect(
        stepRun(page, run.id).locator(`[data-handoff-line="${handoff}"]`),
        `run ${run.id} does not hold the handoff it reports`
      ).toHaveCount(1);
      await expect(page.locator(`[data-handoff-line="${handoff}"]`)).toHaveCount(1);
      await expect(handoffFoldControl(page, handoff)).toHaveAttribute("aria-expanded", "true");
    }
    await expect(stepRun(page, running.id).locator("[data-handoff-line]")).toHaveCount(0);
    const implementFields = handoffFieldsOf(page, handoffs.implement);
    await expect(
      implementFields.filter({ hasText: "The first pass of the timeline:" }),
      "the implementation's handoff is not drawn open"
    ).toHaveCount(1);
    await expect(
      history.locator(
        `[data-handoff-line="${handoffs.implement}"] ~ span [data-handoff-field="filesChanged"] ol > li`
      ),
      "a list is not drawn as numbered entries"
    ).toHaveText(["web/src/a.ts", "web/src/b.ts"]);
    await expect(
      history.locator(
        `[data-handoff-line="${handoffs.implement}"] ~ span [data-handoff-field="implementerProof"] [data-handoff-key="verdict"] > dd`
      ),
      "an object is not drawn as its keys with their values"
    ).toHaveText("verified");
    await expect(
      history.locator(
        `[data-handoff-line="${handoffs.review}"] ~ span [data-handoff-field="keyFindings"] ol > li [data-handoff-key="severity"] > dd`
      )
    ).toHaveText(["minor"]);

    const unreported = history.locator(`[data-history-entry="handoff:${handoffs.unreported}"]`);
    await expect(unreported).toHaveCount(1);
    await expect(unreported.locator("[data-step-run]")).toHaveCount(0);
    await expect(unreported.locator('[data-handoff-field="summary"]')).toHaveText(
      /A test pass no run reports\.$/u
    );

    await expect(page.getByTestId("issue-steps")).toHaveCount(0);
    await expect(page.locator("[data-step-run]")).toHaveCount(
      await history.locator("[data-step-run]").count()
    );
    await expect(page.locator("[data-handoff-line]")).toHaveCount(
      await history.locator("[data-handoff-line]").count()
    );

    if (test.info().project.name === "iphone") {
      expect(await fieldsPastTheirEntry(page), "a field does not fit its entry's box").toEqual([]);
    }

    const fold = handoffFoldControl(page, handoffs.unreported);
    const unreportedFields = handoffFieldsOf(page, handoffs.unreported);
    await fold.click();
    await expect(fold).toHaveAttribute("aria-expanded", "false");
    await expect(unreportedFields).toHaveCount(0);
    await fold.click();
    await expect(fold).toHaveAttribute("aria-expanded", "true");
    await expect(unreportedFields.first()).toBeVisible();
    await fold.click();
    await page.mouse.move(0, 0);
    await expect(fold).toHaveAttribute("aria-expanded", "false");

    const live = crypto.randomUUID();
    await putStep(seeded.key, live, {
      agent: `legion-core-${seeded.key.toLowerCase()}-tester`,
      generation: 1,
      kind: "step",
      report: handoffs.unreported,
      role: "tester",
      started_at: new Date().toISOString(),
      step: 3,
      task: "default",
      type: "test",
    });
    await expect(
      stepRun(page, live).locator(`[data-handoff-line="${handoffs.unreported}"]`),
      "the run written live, with the handoff it reports, is not drawn"
    ).toHaveCount(1, { timeout: 20_000 });
    await expect(fold, "a live update opened the folded handoff").toHaveAttribute(
      "aria-expanded",
      "false"
    );

    await navigateInApp(page, `/issues/${seeded.key}`);
    await closeDetails(page);
    await expect(history).toHaveCount(0);
    await openDetails(page);
    await expect(stepRun(page, live)).toHaveCount(1);
    await expect(fold, "Details opened again drew the folded handoff open").toHaveAttribute(
      "aria-expanded",
      "false"
    );

    const entries = await historyEntries(page).count();
    await historyShowMore(page).click();
    await expect.poll(() => historyEntries(page).count()).toBeGreaterThan(entries);
    await expect(fold, "the next page drew the folded handoff open").toHaveAttribute(
      "aria-expanded",
      "false"
    );

    if (test.info().project.name !== "iphone") {
      expect(
        handoffReads,
        "the page read a handoff's body by a read of that handoff alone"
      ).toEqual([]);
      expect(bodiesReads.length, "the page read no bodies in one request").toBeGreaterThan(0);
    }

    await navigateInApp(page, `/issues/${seeded.key}/handoffs/${handoffs.unreported}`);
    await expect(fold, "the handoff's page address did not open it").toHaveAttribute(
      "aria-expanded",
      "true"
    );
  } finally {
    await alice.close();
  }
});

function shortStrings(label: string, count: number): string[] {
  return Array.from({ length: count }, (_, index) => `${label}, entry ${index}`.padEnd(40, "."));
}

function handoffSentAs(label: string, size: number): { items: string[] } {
  const sent = (items: readonly string[]) => JSON.stringify(JSON.stringify({ items })).length;
  const items = shortStrings(label, Math.floor((size - sent([])) / 45));
  const last = items.length - 1;
  items[last] = `${items[last]}${".".repeat(size - sent(items))}`;
  if (sent(items) !== size) {
    throw new Error(`the body of ${label} is sent as ${sent(items)} bytes, not ${size}`);
  }
  return { items };
}

interface BandIssue {
  readonly handoffs: readonly string[];
  readonly key: string;
}

async function seedBand(): Promise<{ readonly large: BandIssue; readonly runs: BandIssue }> {
  await createProject({ key: "CORE", name: "Core" });
  const runs = await createIssue({
    project: "CORE",
    title: "Twenty runs, each with a large handoff",
  });
  const reported: string[] = [];
  for (let run = 1; run <= 20; run += 1) {
    const handoff = await createHandoff(
      runs.key,
      "implement",
      {
        phase: "implement",
        summary: `The handoff of run ${run}.`,
        notes: shortStrings(`Run ${run}`, 440),
      },
      implementer
    );
    const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
    await putStep(runs.key, crypto.randomUUID(), {
      agent: `legion-core-${runs.key.toLowerCase()}-implementer`,
      ended_at: ago(60 - 2 * run),
      generation: 1,
      kind: "step",
      model: "anthropic/claude-opus-5",
      report: handoff.id,
      result: "passed",
      role: "implementer",
      started_at: ago(61 - 2 * run),
      step: 2,
      task: "default",
      type: "implementation",
    });
    reported.unshift(handoff.id);
  }
  const large = await createIssue({ project: "CORE", title: "Six handoffs of 250,000 bytes" });
  const written: string[] = [];
  for (let index = 1; index <= 6; index += 1) {
    const body = handoffSentAs(`Handoff ${index}`, 250_000);
    written.unshift((await createHandoff(large.key, "review", body, implementer)).id);
  }
  return {
    large: { handoffs: written, key: large.key },
    runs: { handoffs: reported, key: runs.key },
  };
}

function entryAtPoint(page: Page, x: number, y: number): Promise<{ id: string; top: number }> {
  return page.evaluate(
    ([atX, atY]) => {
      const entry = document.elementFromPoint(atX, atY)?.closest("[data-history-entry]");
      const id = entry?.getAttribute("data-history-entry");
      if (entry == null || id == null) throw new Error(`no entry of the history at ${atX}, ${atY}`);
      return { id, top: entry.getBoundingClientRect().top };
    },
    [x, y] as const
  );
}

function readerPoint(page: Page, x: number, y: number, bottom: number): Promise<number> {
  return page.evaluate(
    ([atX, fromY, toY]) => {
      for (let atY = fromY; atY < toY; atY += 1) {
        const box = document
          .elementFromPoint(atX, atY)
          ?.closest("[data-history-entry]")
          ?.getBoundingClientRect();
        if (box !== undefined) {
          return atY === fromY ? fromY : (box.top + Math.min(box.bottom, toY)) / 2;
        }
      }
      throw new Error(`no entry of the history at or below ${atX}, ${fromY} in the view`);
    },
    [x, y, bottom] as const
  );
}

async function entryTop(page: Page, id: string): Promise<number> {
  const box = await historyPanel(page).locator(`[data-history-entry="${id}"]`).boundingBox();
  if (box === null) throw new Error(`the history draws no entry ${id}`);
  return box.y;
}

async function readTheBand(page: Page, runs: BandIssue): Promise<void> {
  const held = await holdBodiesReads(page, runs.key);
  await gotoIssue(page, `/issues/${runs.key}/activity`);
  await expect(historyPanel(page)).toBeVisible();
  await expect.poll(() => held.reads.length, { message: "the history read no body" }).toBe(1);
  const first = held.reads[0];
  if (first === undefined) throw new Error("the history read no body");
  const places = await bandPlaces(page, runs.handoffs);
  const near = runs.handoffs.filter((id) => places[id]?.near === true);
  const edge = runs.handoffs.filter((id) => places[id]?.edge === true);
  expect(
    runs.handoffs.length - near.length,
    "every handoff stands within one screen of the view, so the seed proves nothing"
  ).toBeGreaterThan(0);
  expect(first.ids.length).toBeLessThanOrEqual(HANDOFF_BODIES_MAX_IDS);
  expect(
    first.ids.filter((id) => !near.includes(id) && !edge.includes(id)),
    "the first read asks for a handoff beyond one screen of the view"
  ).toEqual([]);
  expect(
    near.filter((id) => !first.ids.includes(id) && !edge.includes(id)),
    "the first read leaves out a handoff within one screen of the view"
  ).toEqual([]);
  expect(first.ids, "the first read does not ask in the order drawn").toEqual(
    runs.handoffs.filter((id) => first.ids.includes(id))
  );
  for (const id of first.ids) {
    const version = runs.handoffs.length - runs.handoffs.indexOf(id);
    const line = handoffLineOf(page, id);
    await expect(
      line,
      `the pending handoff ${id} does not name its phase and version`
    ).toContainText(`recorded the implement handoff, version ${version}`);
    await expect(line, `the pending handoff ${id} does not name its author`).toContainText(
      implementer.origin.session_title
    );
    await expect(line.locator("time"), `the pending handoff ${id} does not say when`).toHaveCount(
      1
    );
    await expect(
      historyPanel(page).locator(`[data-handoff-line="${id}"] ~ span [role="status"]`),
      `the pending handoff ${id} does not say its body is being read`
    ).toHaveText(ANSWER_LINES.loading_handoff);
  }
  await first.release();
  for (const id of first.ids) {
    await expect(handoffFieldsOf(page, id).filter({ hasText: "The handoff of run" })).toHaveCount(
      1
    );
  }

  const unread = runs.handoffs.find((id) => !first.ids.includes(id));
  if (unread === undefined) throw new Error("the first read asked for every handoff");
  const view = await historyViewport(page);
  const panel = await historyPanel(page).boundingBox();
  if (panel === null) throw new Error("the history has no box");
  const x = panel.x + panel.width / 2;
  const y = (view.top + view.bottom) / 2;
  const unreadTop = await historyPanel(page)
    .locator(`[data-handoff-line="${unread}"] ~ span`)
    .boundingBox();
  if (unreadTop === null) throw new Error(`the history draws no handoff ${unread}`);
  await page.mouse.move(x, y);
  await page.mouse.wheel(0, unreadTop.y - view.top + (view.bottom - view.top) / 2);
  let last = Number.NaN;
  await expect
    .poll(
      async () => {
        const now = await historyScrollTop(page);
        const still = now === last;
        last = now;
        return still;
      },
      { intervals: [200], message: "the wheel's scroll of Details never came to rest" }
    )
    .toBe(true);
  await page.mouse.move(x, y + 1);
  await expect.poll(() => held.reads.length, { message: "the scroll read no body" }).toBe(2);
  const second = held.reads[1];
  expect(second?.ids, "the scroll's read does not ask for the handoff it brought near").toContain(
    unread
  );
  expect(
    (await bandPlaces(page, [unread]))[unread]?.above,
    "the handoff the scroll brought near stands in the view, not above it"
  ).toBe(true);
  const at = await readerPoint(page, x, y + 1, view.bottom);
  await page.mouse.move(x, at);
  const reading = await entryAtPoint(page, x, at);
  held.passAll();
  for (const id of second?.ids ?? []) {
    await expect(handoffFieldsOf(page, id).filter({ hasText: "The handoff of run" })).toHaveCount(
      1
    );
  }
  await expect
    .poll(async () => Math.abs((await entryTop(page, reading.id)) - reading.top), {
      message: `the entry under the reader's pointer (${reading.id}) moved as bodies above it arrived`,
    })
    .toBeLessThanOrEqual(1);
}

async function readTheLeftIds(page: Page, large: BandIssue, every: boolean): Promise<number> {
  const held = await holdBodiesReads(page, large.key);
  await gotoIssue(page, `/issues/${large.key}/activity`);
  await expect.poll(() => held.reads.length, { message: "the history read no body" }).toBe(1);
  const first = held.reads[0];
  if (first === undefined) throw new Error("the history read no body");
  expect(first.ids, "the first read does not ask for the six handoffs, newest first").toEqual(
    large.handoffs
  );
  await first.release();
  const answered = first.answeredAt() ?? Date.now();
  const left = large.handoffs.slice(4);
  expect(first.left(), "the answer does not leave the two oldest handoffs").toEqual(left);
  for (const id of large.handoffs.slice(0, 4)) {
    await expect(handoffFieldsOf(page, id)).toHaveCount(1);
  }
  const windowEnd = Date.now() + 3_500;
  const later = await held.sentBy(1, windowEnd);
  const places = await bandPlaces(page, left);
  const near = left.filter((id) => places[id]?.near === true);
  if (later !== undefined) {
    expect(
      later.sentAt - answered,
      "the left handoffs were asked for sooner than 2 s after the answer"
    ).toBeGreaterThanOrEqual(1_900);
  }
  expect(
    left.filter((id) => places[id]?.edge === true),
    "a left handoff stands at an edge of the band, where the row cannot tell which side"
  ).toEqual([]);
  expect(near, "the viewport does not hold the six handoffs within one screen").toEqual(
    every ? left : near
  );
  expect(
    later === undefined ? [] : [later.ids],
    "the reads after the first do not ask for the left handoffs within one screen alone"
  ).toEqual([near].filter((ids) => ids.length > 0));
  held.passAll();
  for (const id of near) await expect(handoffFieldsOf(page, id)).toHaveCount(1);
  if (later !== undefined) {
    expect(
      await held.sentBy(2, windowEnd),
      "the reads after the first do not ask for the left handoffs within one screen alone"
    ).toBeUndefined();
  }
  const lastEntry = await historyPanel(page)
    .locator(`[data-history-entry="handoff:${large.handoffs.at(-1)}"]`)
    .boundingBox();
  const view = await historyViewport(page);
  const size = page.viewportSize();
  if (lastEntry === null || size === null) throw new Error("the history has no box");
  return size.height + Math.max(0, Math.ceil(lastEntry.y + lastEntry.height - view.bottom)) + 120;
}

// SLOW(>=2s): 26 handoffs and 20 runs written, three loads, and two waits of 2 s to 3.5 s.
test("the history reads the bodies of the entries near the view and keeps the reader in place @phone", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  const seeded = await seedBand();
  const alice = await reader(browser, "alice");
  try {
    await readTheBand(await alice.newPage(), seeded.runs);
    const height = await readTheLeftIds(await alice.newPage(), seeded.large, false);
    const tall = await alice.newPage();
    const size = tall.viewportSize();
    if (size === null) throw new Error("the page has no viewport");
    await tall.setViewportSize({ height, width: size.width });
    await readTheLeftIds(tall, seeded.large, true);
  } finally {
    await alice.close();
  }
});

interface AddressSeed {
  readonly earlier: string;
  readonly earlierAt: string;
  readonly key: string;
  readonly large: readonly string[];
  readonly paged: { readonly key: string; readonly older: string };
  readonly today: string;
  readonly yesterdayAt: string;
}

async function dateHandoff(key: string, id: string, at: string): Promise<void> {
  await sql(
    `UPDATE handoffs SET created_at = ${sqlLiteral(at)}::timestamptz WHERE id = ${sqlLiteral(id)}::uuid`
  );
  const recorded = (await allEvents(key)).find(
    (event) => event.type === "handoff.recorded" && event.payload.handoff_id === id
  );
  if (recorded === undefined) throw new Error(`${key} recorded no event of handoff ${id}`);
  await setEventCreatedAt(recorded.id, at);
}

async function seedAddresses(): Promise<AddressSeed> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Handoff addresses" });
  const ago = (minutes: number) => new Date(Date.now() - minutes * 60_000).toISOString();
  const agent = (role: string) => `legion-core-${issue.key.toLowerCase()}-${role}`;
  const write = async (key: string, phase: string, body: object) =>
    (await createHandoff(key, phase, { phase, issue: key, ...body }, implementer)).id;
  const earlierAt = ago(3 * 24 * 60);
  const earlier = await write(issue.key, "plan", { summary: "The plan of three days ago." });
  await dateHandoff(issue.key, earlier, earlierAt);
  const yesterdayAt = ago(26 * 60);
  await putStep(issue.key, crypto.randomUUID(), {
    agent: agent("planner"),
    ended_at: ago(25 * 60),
    generation: 1,
    kind: "step",
    model: "anthropic/claude-opus-5",
    result: "passed",
    role: "planner",
    started_at: yesterdayAt,
    step: 1,
    task: "default",
    type: "planning",
  });
  await putStep(issue.key, crypto.randomUUID(), {
    agent: agent("implementer"),
    generation: 1,
    kind: "step",
    role: "implementer",
    started_at: ago(30),
    step: 2,
    task: "default",
    type: "implementation",
  });
  await writeStatusMoves(issue.key, 25);
  const today = await write(issue.key, "implement", {
    summary: "The implementation the address names.",
  });
  const large: string[] = [];
  for (let index = 1; index <= 4; index += 1) {
    const body = handoffSentAs(`Review ${index}`, 200_000);
    large.unshift((await createHandoff(issue.key, "review", body, implementer)).id);
  }
  for (let index = 0; index < 12; index += 1) {
    await createMessage(
      issue.key,
      { body: `A note of the daemon's after the handoffs, ${index}.` },
      asDaemon
    );
  }
  const paged = await createIssue({ project: "CORE", title: "A handoff under 205 status moves" });
  const older = await write(paged.key, "test", { summary: "The test pass under the first page." });
  await writeStatusMoves(paged.key, 205);
  return {
    earlier,
    earlierAt,
    key: issue.key,
    large,
    paged: { key: paged.key, older },
    today,
    yesterdayAt,
  };
}

// SLOW(>=2s): two issues of 236 writes, four handoffs of 200,000 bytes read, and six loads.
test("a handoff page address opens its entry in the history @phone", async ({ browser }) => {
  test.setTimeout(240_000);
  const seeded = await seedAddresses();
  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();

    await gotoIssue(page, `/issues/${seeded.key}/handoffs/${seeded.today}`);
    await expect(
      historyPanel(page).locator(`[data-history-entry="handoff:${seeded.today}"]`),
      "the address of a handoff of today opened no entry"
    ).toHaveAttribute("aria-current", "true");
    for (const id of seeded.large) {
      await expect(
        handoffFieldsOf(page, id).first(),
        `the body of the handoff of 200,000 bytes ${id} above the marked one is not drawn`
      ).toBeVisible();
    }
    await expectHandoffLanded(
      page,
      `handoff:${seeded.today}`,
      seeded.today,
      "a handoff of today under four handoffs of 200,000 bytes"
    );

    await gotoIssue(page, `/issues/${seeded.key}/handoffs/${seeded.earlier}`);
    for (const at of [seeded.yesterdayAt, seeded.earlierAt]) {
      const { date } = await historyDayOf(page, at);
      await expect(
        historyPanel(page).locator(`[data-history-day="${date}"]`),
        `the history at a handoff of an earlier day draws no day ${date}`
      ).toHaveCount(1);
    }
    expect(
      await historyDaysNotOpen(page),
      "the history at a handoff of an earlier day folds another day"
    ).toEqual([]);
    await expectHandoffLanded(
      page,
      `handoff:${seeded.earlier}`,
      seeded.earlier,
      "a handoff of an earlier day"
    );

    const olderReads: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (isOlderPageRead(url, seeded.paged.key)) olderReads.push(url.search);
    });
    await gotoIssue(page, `/issues/${seeded.paged.key}/handoffs/${seeded.paged.older}`);
    await expectHandoffLanded(
      page,
      `handoff:${seeded.paged.older}`,
      seeded.paged.older,
      "a handoff older than the history's first page"
    );
    expect(olderReads, "the history read an older page of the log for the handoff").toEqual([]);

    await gotoIssue(page, `/issues/${seeded.key}/handoffs/${crypto.randomUUID()}`);
    await expect(marginShell(page), "an address of no handoff did not open Details").toBeVisible();
    await expect(
      historyPanel(page).locator("[data-handoff-missing]"),
      "an address of no handoff of the issue does not say that no such handoff exists"
    ).toHaveText(ANSWER_LINES.handoff_missing);
    await expect(historyPanel(page).locator('[aria-current="true"]')).toHaveCount(0);

    const query = "?issue_page=new#runs";
    await gotoIssue(page, `/issues/${seeded.key}/steps${query}`);
    await expect(page).toHaveURL(`/issues/${seeded.key}/plan${query}`);
    const history = issuePage(page)
      .locator("[data-plan-body]")
      .locator("details[open]", {
        has: page.getByText("Other task runs", { exact: true }),
      });
    const newest = history
      .getByRole("table", { name: "Steps of task default" })
      .getByRole("row")
      .filter({ has: page.getByRole("cell", { exact: true, name: "implementer" }) });
    await expect(newest.getByRole("cell").first()).toBeInViewport({ ratio: 1 });
  } finally {
    await alice.close();
  }

  const bob = await asUser(browser, "bob");
  try {
    const page = await bob.newPage();
    await page.goto(`/issues/${seeded.key}/handoffs/${seeded.today}`);
    await expect(page.getByRole("tab", { name: "Conversation" })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    const card = page.locator(`li[data-turn="${conversationItemId("handoff", seeded.today)}"]`);
    await expect(card, "the address did not mark the handoff's card").toHaveAttribute(
      "aria-current",
      "true"
    );
    await expect(
      card.getByRole("button", { name: "Hide fields" }),
      "the address left the handoff's card shut"
    ).toHaveAttribute("aria-expanded", "true");
    await expect(card.locator('[data-handoff-field="summary"]')).toContainText(
      "The implementation the address names."
    );
    expect(
      await card.evaluate((turn) => {
        let box: HTMLElement | null = turn.parentElement;
        while (box !== null && !["auto", "scroll"].includes(getComputedStyle(box).overflowY)) {
          box = box.parentElement;
        }
        const port = box ?? document.scrollingElement ?? document.documentElement;
        const top = box === null ? 0 : box.getBoundingClientRect().top;
        return turn.getBoundingClientRect().top - top + port.scrollTop > port.clientHeight;
      }),
      "the handoff's card stands within the tab's first screen, so the row proves nothing"
    ).toBe(true);
    await expect(card, "the address did not bring the handoff's card into view").toBeInViewport();
  } finally {
    await bob.close();
  }
});

// SLOW(>=2s): an issue and a handoff written, then two loads of the page.
test("a handoff page address whose id is not a UUID opens Details and says no such handoff exists", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "An address that names no handoff" });
  await createHandoff(issue.key, "plan", { summary: "The one handoff of the issue." }, implementer);
  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    for (const id of ["not-a-handoff", "0195f3a4"]) {
      await gotoIssue(page, `/issues/${issue.key}/handoffs/${id}`);
      await expect(marginShell(page), `the address of ${id} did not open Details`).toBeVisible();
      await expect(
        historyPanel(page).locator("[data-handoff-missing]"),
        `the address of ${id} does not say that no such handoff exists`
      ).toHaveText(ANSWER_LINES.handoff_missing);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an issue and a handoff written, a sign-in and one load of the page.
test("a handoff nested 10,000 deep, the most the server takes, draws its first 8 levels as lists and the rest as text, and the page throws nothing", async ({
  browser,
}) => {
  const depth = 9_999;
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    title: "A handoff nested to the server's most",
  });
  const handoff = await createHandoff(
    issue.key,
    "implement",
    `{"f":${"[".repeat(depth)}1${"]".repeat(depth)}}`,
    implementer
  );
  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(`${error.name}: ${error.message}`));
    page.on("console", (message) => {
      if (message.type() === "error") errors.push(message.text());
    });
    await gotoIssue(page, `/issues/${issue.key}/handoffs/${handoff.id}`);
    const fields = handoffFieldsOf(page, handoff.id);
    await expect
      .poll(async () => errors.length > 0 || (await fields.count()) > 0, {
        message: "the handoff's field is not drawn, and the page reported no error",
      })
      .toBe(true);
    expect(errors, `the page reported an error: ${errors[0]}`).toEqual([]);
    await expect(
      historyPanel(page).locator(`[data-history-entry="handoff:${handoff.id}"]`),
      "the handoff's address opened no entry"
    ).toHaveAttribute("aria-current", "true");
    await expect(fields).toHaveCount(1);
    await expect(fields).toHaveAttribute("data-handoff-field", "f");
    await expect(fields.locator("[data-handoff-list]")).toHaveCount(8);
    const texts = fields.locator("pre");
    await expect(texts, "the levels past 8 are not drawn as one JSON text").toHaveCount(1);
    const rest = depth - 8;
    const drawn = (await texts.textContent()) ?? "";
    expect(drawn.length).toBe(2 * rest + 1);
    expect(
      drawn === `${"[".repeat(rest)}1${"]".repeat(rest)}`,
      "the levels past 8 are not drawn as their JSON text"
    ).toBe(true);
    await expect(historyPanel(page).locator("[data-handoff-missing]")).toHaveCount(0);
    expect(errors, `the page reported an error: ${errors[0]}`).toEqual([]);
  } finally {
    await alice.close();
  }
});

function fifteenSecondRead(readAt: readonly number[]): number | undefined {
  for (let index = 1; index < readAt.length; index += 1) {
    if ((readAt[index] ?? 0) - (readAt[index - 1] ?? 0) >= 9_000) return index;
  }
  return undefined;
}

// SLOW(>=2s): the stored state, a run and its end written, each waited for in the page, around
test("the Legion block and the history follow a change with no reload", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "The block and the history live" });
  await seedLegionState(issue.key, { claims: { planner: "working" }, phase: "planning", slot: 0 });
  const alice = await reader(browser, "alice");
  try {
    const page = await alice.newPage();
    const reads = watchStepsReads(page, issue.key);
    await page.clock.install();
    await gotoIssue(page, `/issues/${issue.key}/activity`);
    const phaseLine = marginShell(page)
      .getByRole("region", { name: CONTROL_LABELS.legion.heading })
      .locator('[data-legion-line="phase"]');
    await expect(phaseLine).toContainText(PHASE_WORDS.steps.planning);
    await page.evaluate(() => document.documentElement.setAttribute("data-loaded-once", "yes"));

    await seedLegionState(issue.key, {
      claims: { implementer: "working" },
      phase: "implementing",
      slot: 0,
    });
    await expect(
      phaseLine,
      "the block did not show the stored phase within 5 seconds"
    ).toContainText(PHASE_WORDS.steps.implementing, { timeout: 5_000 });

    const readAt: number[] = [];
    await expect
      .poll(
        async () => {
          const now = await page.evaluate(() => Date.now());
          while (readAt.length < reads.sent()) readAt.push(now);
          const read = fifteenSecondRead(readAt);
          if (read !== undefined) return reads.answered(read);
          await page.clock.runFor(1_000);
          return false;
        },
        {
          intervals: [50],
          message: "the history's catch-up never read the runs 15 seconds on",
          timeout: 30_000,
        }
      )
      .toBe(true);
    await page.clock.runFor(6_000);
    await page.clock.resume();
    const sentBefore = reads.sent();

    const run = crypto.randomUUID();
    await putStep(issue.key, run, {
      agent: `legion-core-${issue.key.toLowerCase()}-implementer`,
      generation: 1,
      kind: "step",
      role: "implementer",
      started_at: new Date().toISOString(),
      step: 2,
      task: "default",
      type: "implementation",
    });
    await expect(
      stepRun(page, run),
      "the history did not show the run within 5 seconds"
    ).toHaveCount(1, { timeout: 5_000 });
    expect(reads.sent(), "the run reached the history with no read of the runs").toBeGreaterThan(
      sentBefore
    );

    const handoff = await createHandoff(
      issue.key,
      "implement",
      { phase: "implement", issue: issue.key, summary: "Written as the run ends." },
      implementer
    );
    await putStep(issue.key, run, {
      ended_at: new Date().toISOString(),
      report: handoff.id,
      result: "passed",
    });
    await expect(
      stepRun(page, run).locator(`[data-handoff-line="${handoff.id}"]`),
      "the run's handoff was not in its entry within 5 seconds"
    ).toHaveCount(1, { timeout: 5_000 });
    await expect(page.locator("html")).toHaveAttribute("data-loaded-once", "yes");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an issue and a comment written, a sign-in, and one load of the issue waited out
test("a row's chip whose target is gone wraps inside the page at 390 px", async ({ browser }) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const issue = await createIssue({ project: "CORE", title: "A chip whose target is gone" });
      const block = "4f4f7706-5e2f-4f98-ba08-ba9afa843985";
      const address = `dispatch://${issue.key}/artifact/release-notes-md#b-${block}`;
      const comment = await createComment(
        issue.key,
        { body: `Bob reads ${address} before the release.` },
        { login: "bob" }
      );
      return { address, comment: comment.id, key: issue.key };
    },
    async (page, seeded) => {
      await page.setViewportSize(PHONE);
      const settling = await watchLoad(page);
      await expectNothingLater(page, settling, async () => {
        await gotoIssue(page, `/issues/${seeded.key}/conversation`);
        await expectIssuePageDrawn(page);
      });
      const chip = rowWords(nodeRow(page, seeded.comment)).locator("a[data-row-chip]");
      await expect(chip, "the comment's row draws no chip in its words").toHaveCount(1);
      await expect(chip, "the chip does not draw its target's whole address").toHaveText(
        seeded.address
      );
      await assertPageFits(page);
    }
  );
});

async function openReferencedBy(page: Page): Promise<{ control: Locator; panel: Locator }> {
  const control = footReferences(page).getByRole("button", {
    name: new RegExp(`^${PROPERTY_LABELS.referenced_by}`, "u"),
  });
  await control.click();
  await expect(control).toHaveAttribute("aria-expanded", "true");
  return { control, panel: page.locator(`[id="${await control.getAttribute("aria-controls")}"]`) };
}

async function seedCitedIssue(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Cited by another issue" });
  const other = await createIssue({ project: "CORE", title: "Citing issue" });
  await createComment(
    other.key,
    { body: `This comment cites dispatch://${issue.key} in its excerpt.` },
    { login: "bob" }
  );
  return issue.key;
}

function excerptLinkTo(panel: Locator, key: string): Locator {
  return panel.locator(`[data-reference-rows] .dispatch-markdown a[href="/issues/${key}"]`);
}

declare global {
  interface Window {
    __stayed?: true;
  }
}

async function pressLinkToItself(
  browser: Browser,
  width: number,
  part: "key" | "link"
): Promise<void> {
  const key = await seedCitedIssue();
  const opened = `/issues/${key}?issue_page=new`;
  const pressed = part === "key" ? "the press on the key" : "the press";
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(viewportAt(width));
    await gotoIssue(page, opened);
    const { panel } = await openReferencedBy(page);
    const link = excerptLinkTo(panel, key);
    await expect(link, "Referenced by draws no link to the issue in its excerpt").toHaveCount(1);
    let target = link;
    if (part === "key") {
      target = link.locator("span").filter({ hasText: key });
      await expect(target, "the link draws no key of its own").toHaveCount(1);
    }
    await page.evaluate(() => {
      window.__stayed = true;
    });
    await target.click();
    await expect(page, `${pressed} loaded the issue's address without the parameter`).toHaveURL(
      opened
    );
    await expectDashboardDrawn(page, pressed);
    expect(
      await page.evaluate(() => window.__stayed === true),
      `${pressed} loaded the document again`
    ).toBe(true);
  } finally {
    await alice.close();
  }
}

test("at 390 px a press on the key of a link in Details' Referenced by to the issue itself keeps ?issue_page=new and loads no document", async ({
  browser,
}) => {
  await pressLinkToItself(browser, 390, "key");
});

test("a reference in an approval question is linked in the history and when pinned", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const cited = await createIssue({ project: "CORE", title: "Referenced issue" });
      const issue = await createIssue({
        project: "CORE",
        spec: "The plan.",
        title: "Approval quoting a reference",
      });
      const opened = await approvalCiting(issue, cited.key, activityAgent);
      return { at: opened.created_at, cited: cited.key, key: issue.key, seq: opened.seq };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}/activity`);
      const line = await seededHistoryEntry(
        page,
        historyPanel(page).locator(`[data-event-seq="${seeded.seq}"]`),
        seeded.at
      );
      await expect(
        line.locator(`.dispatch-markdown a[href="/issues/${seeded.cited}"]`)
      ).toHaveCount(1);
      await line.getByRole("button", { exact: true, name: CONTROL_LABELS.pin }).click();
      await expect(
        pinsList(page).locator(`.dispatch-markdown a[href="/issues/${seeded.cited}"]`)
      ).toHaveCount(1);
    }
  );
});

test("a reference in the reason for no components in Details is linked", async ({ browser }) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      const cited = await createIssue({ project: "CORE", title: "The staffing plan" });
      const issue = await createIssue({ project: "CORE", title: "Hire someone" });
      await patchIssue(issue.key, {
        components: { mode: "none", reason: `See dispatch://${cited.key}` },
      });
      return { cited: cited.key, key: issue.key };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}`);
      await openDetails(page);
      await expect(
        detailsRow(page, PROPERTY_LABELS.components).locator(
          `[data-testid="issue-components"] .dispatch-markdown a[href="/issues/${seeded.cited}"]`
        )
      ).toHaveCount(1);
    }
  );
});

test("a reference in a reviewer's reason for changes requested in Details is linked", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CORE", name: "Core" });
      await setGatedSteps("CORE", ["spec"]);
      const cited = await createIssue({ project: "CORE", title: "The rollback plan" });
      const issue = await createIssue({
        project: "CORE",
        spec: "The plan.",
        title: "A spec sent back",
      });
      await reviewArtifact(
        issue.primary_artifact_id,
        {
          reason: `Name the rollback path: see dispatch://${cited.key}`,
          state: "changes_requested",
        },
        { login: "bob" }
      );
      return { cited: cited.key, key: issue.key };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}`);
      await openDetails(page);
      await expect(
        detailsRow(page, PROPERTY_LABELS.approval).locator(
          `[data-approval-step-reason="spec"] .dispatch-markdown a[href="/issues/${seeded.cited}"]`
        )
      ).toHaveCount(1);
    }
  );
});

// SLOW(>=2s): an issue written, a sign-in, two loads of the issue, a reload, a move back and a load
test("an issue address with ?issue_page=new opens the new page with the setting off, keeps it through a view, a reload and Back, and stores nothing", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Opened by its address" });
  const opened = `/issues/${issue.key}?issue_page=new`;
  const view = `/issues/${issue.key}/spec?issue_page=new`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(DESKTOP);
    await page.goto(opened);
    await expectDashboardDrawn(page, opened);
    await expect(iconRail(page), "the new page's frame draws no icon rail").toHaveCount(1);
    await issueRead(page);

    await presetToggle(page, "spec").click();
    await expect(page).toHaveURL(view);
    await expect(presetToggle(page, "spec")).toHaveAttribute("aria-pressed", "true");
    await expect(issuePage(page), "the view's address drew today's page").toHaveCount(1);
    await expect(iconRail(page)).toHaveCount(1);

    await page.reload();
    await expect(page).toHaveURL(view);
    await expect(issuePage(page), "a reload of the view's address drew today's page").toHaveCount(
      1
    );
    await expect(presetToggle(page, "spec")).toHaveAttribute("aria-pressed", "true");
    await expect(iconRail(page)).toHaveCount(1);

    await page.goBack();
    await expect(page).toHaveURL(opened);
    await expectDashboardDrawn(page, "Back from the view");
    await expect(iconRail(page)).toHaveCount(1);

    await page.goto(`/issues/${issue.key}`);
    await expect(
      viewTab(page, "Spec"),
      "the address without the parameter drew no view of today's page"
    ).toBeVisible();
    await expect(
      issuePage(page),
      "the address without the parameter drew the new page"
    ).toHaveCount(0);
    await expect(iconRail(page)).toHaveCount(0);

    await page.goto("/settings");
    await expect(
      page
        .getByRole("region", { name: "Preview" })
        .getByRole("checkbox", { exact: true, name: "New issue page" })
    ).not.toBeChecked();
    expect(
      await page.evaluate(() => window.localStorage.getItem("dispatch.issue.page:alice")),
      "the address stored a choice"
    ).toBeNull();
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): two issues and a citing comment written, a sign-in, one load of the issue with
test("a link in Details' Referenced by to the issue itself, pressed at ?issue_page=new with the setting off, keeps the new page and loads no document", async ({
  browser,
}) => {
  await pressLinkToItself(browser, 1440, "link");
});

// SLOW(>=2s): an issue, the project's gated steps and a review written, a sign-in, one load of the
test("a link in the Reviews dialog, pressed at ?issue_page=new with the setting off, loads the issue's address with the parameter and leaves no dialog over the new page", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await setGatedSteps("CORE", ["spec"]);
  const issue = await createIssue({
    project: "CORE",
    spec: "The plan.",
    title: "A spec sent back",
  });
  await reviewArtifact(
    issue.primary_artifact_id,
    { reason: `Name the rollback path: see dispatch://${issue.key}`, state: "changes_requested" },
    { login: "bob" }
  );
  const opened = `/issues/${issue.key}?issue_page=new`;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(DESKTOP);
    await gotoIssue(page, opened);
    await approvalChip(page, issue.primary_artifact_id).click();
    const reviews = page.getByRole("dialog", { name: "Reviews" });
    const link = reviews.locator(`.dispatch-markdown a[href="/issues/${issue.key}"]`);
    await expect(link, "the Reviews dialog draws no link to the issue in its reason").toHaveCount(
      1
    );
    await page.evaluate(() => {
      window.__stayed = true;
    });
    await link.click();
    await expect(page, "the press lost the parameter").toHaveURL(opened);
    await expectDashboardDrawn(page, "the press");
    await expect(reviews, "the Reviews dialog stayed over the page").toHaveCount(0);
    expect(
      await page.evaluate(() => window.__stayed === true),
      "the press loaded no document"
    ).toBe(false);
  } finally {
    await alice.close();
  }
});

for (const address of ["collaborators", "activity"] as const) {
  // SLOW(>=2s): sign in at phone width and hold the issue read across a real reader key act.
  test(`a phone /${address} address answered after the reader acts keeps Details inactive and preserves the shell focus @webkit`, async ({
    browser,
  }) => {
    await phase(
      browser,
      async () => {
        await createProject({ key: "PHAD", name: "Phone address focus" });
        return createIssue({
          project: "PHAD",
          title: `A late phone ${address} address cannot own the focus`,
        });
      },
      async (page, issue) => {
        await page.setViewportSize(PHONE);
        const readPath = `/api/v1/issues/${issue.key}`;
        const { held: outlineIssueRead } = await holdFirstRequest(
          page,
          new RegExp(`${readPath}(?:\\?.*)?$`),
          { method: "GET" }
        );
        await page.goto(`/issues/${issue.key}/${address}`);
        await expect(issuePage(page)).toHaveCount(1);
        const held = await outlineIssueRead;
        expect(new URL(held.request().url()).pathname, "the held read names another issue").toBe(
          readPath
        );
        expect(held.request().method()).toBe("GET");
        await expect(
          page.getByTestId("issue-column"),
          "the held issue read already drew its pane"
        ).toHaveCount(0);
        const details = marginShell(page);
        await expect(details).toHaveCount(1);
        await expect(details, "the row is not driving the phone dialog host").toHaveAttribute(
          "role",
          "dialog"
        );
        await expect(details).toBeHidden();
        const reader = page
          .getByTestId("app-shell")
          .getByRole("link", { exact: true, name: "Skip to content" });
        await expect(reader).toHaveCount(1);
        await expect(reader).toHaveAttribute("href", "#main-content");
        await reader.focus();
        await expect(reader).toBeFocused();
        await expect(reader).toBeVisible();
        await page.keyboard.press("ArrowRight");
        await expect(reader, "the reader's key left their persistent shell control").toBeFocused();
        await nextFrames(page);

        const activation = await details.evaluateHandle((drawer) => {
          const state = { activated: false };
          const observer = new MutationObserver((changes) => {
            if (
              drawer.getAttribute("aria-modal") === "true" ||
              changes.some(
                (change) => change.attributeName === "aria-modal" && change.oldValue === "true"
              )
            ) {
              state.activated = true;
            }
          });
          observer.observe(drawer, {
            attributeFilter: ["aria-modal"],
            attributeOldValue: true,
            attributes: true,
          });
          return { disconnect: () => observer.disconnect(), state };
        });
        try {
          const offsets = await scrollOffsets(page);
          const before = await offsets();
          const answered = page.waitForResponse(
            (response) => response.request() === held.request()
          );
          await held.continue();
          const response = await answered;
          expect(response.ok(), `the held issue read answered ${response.status()}`).toBe(true);
          await issueRead(page);
          await nextFrames(page);
          expect(
            await activation.evaluate((watch) => watch.state.activated),
            "the expired address activated the phone Details modal"
          ).toBe(false);
          await expect(details, "the expired address opened the phone drawer").toBeHidden();
          await expect(details).not.toHaveAttribute("aria-modal", "true");
          await expect(reader, "the late address took the reader's shell focus").toBeFocused();
          await nextFrames(page);
          await expect(details, "the late address opened its modal a frame later").toBeHidden();
          await expect(reader, "the late address took focus a frame later").toBeFocused();
          expect(await offsets(), "the late phone address scrolled the page").toEqual(before);
          expect(
            await activation.evaluate((watch) => watch.state.activated),
            "the late address briefly activated its modal"
          ).toBe(false);
        } finally {
          await activation.evaluate((watch) => watch.disconnect());
          await activation.dispose();
        }
      }
    );
  });
}

// SLOW(>=2s): cache an issue, then follow real in-app links away and back to its collaborators.
test("a cached Collaborators address followed back through real in-app links keeps its own focus and position @webkit", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "CBC", name: "Cached collaborators" });
      const other = await createIssue({ project: "CBC", title: "The other issue" });
      const target = await createIssue({
        parent: other.key,
        project: "CBC",
        title: "The cached collaborators issue",
      });
      const back = await createComment(other.key, {
        body: `[Return to cached collaborators](/issues/${target.key}/collaborators)`,
      });
      return { back: back.id, key: target.key, other: other.key };
    },
    async (page, seeded) => {
      await page.setViewportSize(DESKTOP);
      await gotoIssue(page, `/issues/${seeded.key}/collaborators`);
      const collaborators = countControl(page, "collaborators");
      await expect(collaborators, "the first visit did not reach Collaborators").toBeFocused();
      await nextFrames(page);
      await page.evaluate(() => {
        window.__stayed = true;
      });
      const parent = detailsRow(page, PROPERTY_LABELS.parent).getByRole("link", {
        exact: true,
        name: seeded.other,
      });
      await expect(parent).toHaveCount(1);
      await parent.click();
      await expect(page).toHaveURL(`/issues/${seeded.other}`);
      await expect(page.locator("[data-dashboard]")).toBeVisible();
      await presetToggle(page, "conversation").click();
      await expect(page).toHaveURL(`/issues/${seeded.other}/conversation`);
      await expectIssuePageDrawn(page);
      const back = nodeRow(page, seeded.back).locator(
        `a[href$="/issues/${seeded.key}/collaborators"]`
      );
      await expect(back, "the API-seeded return link was not drawn").toHaveCount(1);
      await expect(back).toBeVisible();
      expect(
        await page.evaluate(() => window.__stayed === true),
        "leaving B reloaded the page"
      ).toBe(true);
      await back.click();
      await expect(page).toHaveURL(`/issues/${seeded.key}/collaborators`);
      expect(
        await page.evaluate(() => window.__stayed === true),
        "returning to B lost its cache"
      ).toBe(true);
      await nextFrames(page);
      await expect(
        collaborators,
        "the cached in-app collaborators address lost its own focus"
      ).toBeFocused();
      await expect
        .poll(() => whollyInHistoryView(collaborators), {
          message: "the cached collaborators control was not wholly in Details' view",
        })
        .toBe(true);
    }
  );
});
