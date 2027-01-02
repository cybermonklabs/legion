/** @stack real approval currency and staleness are the server's computation over versions, with
 *  writes and reloads */
import { spawn } from "node:child_process";
import { setTimeout as sleep } from "node:timers/promises";

import type { Artifact, WriteAdvice } from "@legion/contracts";
import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools";
import { COPY_REF_SELECTOR } from "../web/src/features/refs/CopyRefButton";

import { setLiveSessions } from "./agents";
import {
  answerAsk,
  createArtifactAsk,
  createArtifactComment,
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createNamedVersion,
  createProject,
  createProjectDocument,
  editArtifact,
  getArtifact,
  getArtifactText,
  getArtifactVersion,
  getAsk,
  getIssueEvents,
  listIssueAsks,
  patchIssue,
  rejectSuggestion,
  requestApproval,
  resolveAsk,
  reviewArtifact,
  setGatedSteps,
  withOpenedAsk,
} from "./api";
import { bodyOf } from "./bodies";
import { coveredPresses } from "./design-audits";
import { documentFrame } from "./document-frames";
import { MessageType, readField, Y } from "@legion/proof-editor/sync-wire";
import { documentEditor, needsYouCards, openSpecAndAwaitHeadingIds } from "./editor";
import { drawer, peekTrigger } from "./inbox-drawer";
import { askControls, inboxPane, inboxRow, openCardMore, selectRow } from "./inbox-pane";
import {
  agentRowId,
  asSession,
  replyRowId,
  seedAgentThread,
  seedCommentThread,
  THREAD_SESSION,
} from "./inbox-threads";
import { withIssuePage } from "./issue-page-option";
import { expectView, viewPanel } from "./issue-views";
import { pressOnceTheShellListens } from "./keyboard";
import { isLiveSocketUrl } from "./live-socket-watch";
import { sql } from "./psql";
import { hasReadingPane } from "./reading-pane";
import { sqlLiteral } from "./seed";
import { navigateInApp } from "./sends";
import { expect, type Locator, type Page, test } from "./test";
import { assertPageFits, assertWhole } from "./unclipped";
import { asUser } from "./users";

async function approvalCard(page: Page, askId: string): Promise<Locator> {
  await openDrawer(page);
  return drawer(page).getByTestId(`ask-${askId}`);
}

const session = {
  actor: { kind: "session" as const, id: "e2e-session", origin: { session_title: "architect" } },
  as: "agent" as const,
};

test("a spec's approval is a human review pinned to its version: requested by the agent, answered in the Inbox, stale after an edit, changes requested from the header", async ({
  browser,
}) => {
  await createProject({ key: "GATE", name: "Gate" });
  const issue = await createIssue({ project: "GATE", spec: "The plan.", title: "Design gate" });
  const artifactID = issue.primary_artifact_id;

  const requested = withOpenedAsk(await requestApproval(artifactID, {}, session));
  expect(requested.version).toBe(1);
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const card = await askControls(page, requested.ask.id);
    const approve = card.getByRole("button", { exact: true, name: "Approve" });
    await expect(approve).toBeVisible();
    const requestChanges = card.getByRole("button", { exact: true, name: "Request changes" });
    await expect(requestChanges).toBeVisible();
    await requestChanges.click();
    await expect(card.getByRole("textbox", { name: "Reason (required)" })).toBeFocused();
    const send = card.getByRole("button", { exact: true, name: "Send request for changes" });
    await expect(send).toHaveAttribute("aria-disabled", "true");
    await card.getByRole("button", { exact: true, name: "Cancel" }).click();
    await expect(send).toHaveCount(0);
    await approve.click();
    await expect(inboxRow(page, requested.ask.id)).toHaveCount(0);
    await expect
      .poll(async () => (await getArtifact(artifactID, { login: "alice" })).approval?.state)
      .toBe("approved");

    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByRole("button", { name: "Approved v1" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Approve", exact: true })).toHaveCount(0);

    await editArtifact(
      artifactID,
      { ops: [{ op: "replace", find: "The plan.", with: "The revised plan." }] },
      session
    );
    await expect
      .poll(async () => ((await getArtifact(artifactID, { login: "alice" })).versions ?? []).length)
      .toBeGreaterThan(1);
    await createNamedVersion(artifactID, "revised", { login: "alice" });
    await page.reload();
    await expect(page.getByRole("button", { name: "Approved v1 · changed since" })).toBeVisible();

    await page.getByRole("button", { name: "Request changes" }).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog.getByRole("button", { name: "Request changes" })).toBeDisabled();
    await dialog.getByLabel("Reason").fill("Name the rollback path.");
    await dialog.getByRole("button", { name: "Request changes" }).click();
    await expect(page.getByRole("button", { name: "Changes requested" })).toBeVisible();

    await page.getByRole("button", { name: "Changes requested" }).click();
    const reviews = page.getByRole("dialog", { name: "Reviews" });
    const afterReview = await getArtifact(artifactID, { login: "alice" });
    const pinned = afterReview.approval?.version;
    expect(afterReview.approval?.state).toBe("changes_requested");
    expect(pinned).toBeGreaterThan(1);
    await expect(reviews).toContainText(`requested changes on v${pinned}`);
    await expect(reviews).toContainText("Name the rollback path.");
    await expect(reviews).toContainText("approved v1");

    const events = (await getIssueEvents(issue.key, {}, { login: "alice" })) as unknown as Array<{
      type: string;
      payload: Record<string, unknown>;
    }>;
    const approved = events.find((event) => event.type === "artifact.approved");
    const changes = events.find((event) => event.type === "artifact.changes_requested");
    expect(approved?.payload).toMatchObject({
      artifact_id: artifactID,
      version: 1,
      ask_id: requested.ask.id,
    });
    expect(changes?.payload).toMatchObject({
      artifact_id: artifactID,
      version: pinned,
      reason: "Name the rollback path.",
      ask_id: null,
    });
  } finally {
    await alice.close();
  }
});

test("a reason longer than the server takes shows the server's own refusal in the Request changes dialog", async ({
  browser,
}) => {
  await createProject({ key: "LONGREASON", name: "Long reason" });
  const issue = await createIssue({
    project: "LONGREASON",
    spec: "The plan.",
    title: "Reason past the bound",
  });
  const artifactID = issue.primary_artifact_id;
  await requestApproval(artifactID, {}, session);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("button", { exact: true, name: "Request changes" }).click();
    const dialog = page.getByRole("dialog", { name: "Request changes" });
    const field = dialog.getByLabel("Reason");
    await expect(field).toBeVisible();

    const reason = `${bodyOf(DISPATCH_EVENT_BODY_MAX)}x`;
    await field.fill(reason);
    await expect.poll(async () => (await field.inputValue()).length).toBe(reason.length);

    await dialog.getByRole("button", { exact: true, name: "Request changes" }).click();

    await expect(dialog.getByRole("alert")).toHaveText(
      `reason is 1 characters over the ${DISPATCH_EVENT_BODY_MAX}-character limit ` +
        `(${reason.length}/${DISPATCH_EVENT_BODY_MAX})`
    );
    await expect(dialog.getByText("Could not request changes. Try again.")).toHaveCount(0);

    await expect(field).toHaveValue(reason);
    expect((await getArtifact(artifactID, { login: "alice" })).approval?.state).toBe("awaiting");
  } finally {
    await alice.close();
  }
});

test("Approve in today's issue header approves the primary document at a phone's width", async ({
  browser,
}) => {
  await createProject({ key: "HEADAPPR", name: "Header approve" });
  const issue = await createIssue({
    project: "HEADAPPR",
    spec: "The plan.",
    title: "Approved from the header",
  });
  const artifactID = issue.primary_artifact_id;
  await requestApproval(artifactID, {}, session);
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 844, width: 390 });
    await page.goto(`/issues/${issue.key}`);
    const state = page.getByTestId("issue-state");
    await expect(state.getByRole("button", { exact: true, name: "Request changes" })).toBeVisible();
    await state.getByRole("button", { exact: true, name: "Approve" }).click();
    await expect
      .poll(async () => (await getArtifact(artifactID, { login: "alice" })).approval?.state)
      .toBe("approved");
    await expect(state.getByRole("button", { name: "Approved v1" })).toBeVisible();
    await expect(state.getByRole("button", { exact: true, name: "Approve" })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

interface AdvisedWrite {
  readonly advice?: WriteAdvice;
}

const waveAsk =
  ':::ask{#wave urgency="med" multiple="false"}\nHow many regions take the first wave?\n\n- Two: The two with the fewest tenants.\n- Five: Half of them.\n:::\n';

async function approveThenChange(
  spec: string,
  blocks: number
): Promise<{ key: string; id: string }> {
  await createProject({ key: "GATE", name: "Gate" });
  const issue = await createIssue({ project: "GATE", spec, title: "Design gate" });
  const id = issue.primary_artifact_id;
  await expect
    .poll(async () => (await listIssueAsks(issue.key)).filter((ask) => ask.block_artifact).length)
    .toBe(blocks);
  expect((await reviewArtifact(id, { state: "approved" }, { login: "alice" })).version).toBe(1);
  const edited = (await editArtifact(
    id,
    { ops: [{ op: "replace", find: "The plan.", with: "The revised plan." }] },
    session
  )) as AdvisedWrite;
  expect(edited.advice?.superseded_approval).toEqual({
    approved_by: "alice",
    approved_version: 1,
    carries_version: null,
    version: 2,
  });
  expect((await getArtifact(id, { login: "alice" })).approval).toMatchObject({
    latest_version: 2,
    state: "stale",
    version: 1,
  });
  return { id, key: issue.key };
}

test("the agent's undo of an accidental edit to an approved spec makes that approval current at the undo's version, so no approval request is needed", async ({
  browser,
}) => {
  const issue = await approveThenChange("The plan.", 0);

  const undone = (await editArtifact(
    issue.id,
    { ops: [{ op: "replace", find: "The revised plan.", with: "The plan." }] },
    session
  )) as AdvisedWrite;
  expect(undone.advice?.superseded_approval).toBeUndefined();
  expect((await getArtifact(issue.id, { login: "alice" })).approval).toMatchObject({
    by: { id: "alice", kind: "user" },
    latest_version: 3,
    state: "approved",
    version: 3,
  });
  expect((await getArtifactVersion(issue.id, 3, { login: "alice" })).markdown).toBe(
    (await getArtifactVersion(issue.id, 1, { login: "alice" })).markdown
  );
  const events = (await getIssueEvents(issue.key, {}, { login: "alice" })) as unknown as Array<{
    type: string;
    payload: Record<string, unknown>;
  }>;
  expect(
    events.find((event) => event.type === "artifact.approved" && event.payload.version === 3)
      ?.payload
  ).toMatchObject({
    artifact_id: issue.id,
    reason:
      "Carried forward from the approval of version 1: this version's text is that version's, unchanged.",
  });

  expect((await requestApproval(issue.id, {}, session)).ask).toBeNull();

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByRole("button", { name: "Approved v3" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Approve", exact: true })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("an undo one character away from the approved spec leaves its approval stale", async ({
  browser,
}) => {
  const issue = await approveThenChange("The plan.", 0);

  await editArtifact(
    issue.id,
    { ops: [{ op: "replace", find: "The revised plan.", with: "The plan!" }] },
    session
  );
  expect((await getArtifactVersion(issue.id, 3, { login: "alice" })).markdown).toBe(
    (await getArtifactVersion(issue.id, 1, { login: "alice" })).markdown.replace("plan.", "plan!")
  );
  expect((await getArtifact(issue.id, { login: "alice" })).approval).toMatchObject({
    latest_version: 3,
    state: "stale",
    version: 1,
  });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByRole("button", { name: "Approved v1 · changed since" })).toBeVisible();
    await expect(page.getByRole("button", { name: "Approve v3" })).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("an undo that restores the approved text around a decision block the agent reworded leaves the approval stale", async ({
  browser,
}) => {
  const issue = await approveThenChange(`The plan.\n\n${waveAsk}`, 1);

  await editArtifact(
    issue.id,
    {
      ops: [
        { op: "replace", find: "The revised plan.", with: "The plan." },
        {
          op: "replace",
          find: "How many regions take the first wave?",
          with: "How many regions go in the first wave?",
        },
      ],
    },
    session
  );
  const restored = (await getArtifactVersion(issue.id, 3, { login: "alice" })).markdown;
  expect(restored).toBe(
    (await getArtifactVersion(issue.id, 1, { login: "alice" })).markdown.replace(
      "take the first wave?",
      "go in the first wave?"
    )
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await expect
      .poll(async () => (await getArtifact(issue.id, { login: "alice" })).approval)
      .toMatchObject({
        latest_version: 3,
        state: "stale",
        version: 1,
      });
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByRole("button", { name: "Approved v1 · changed since" })).toBeVisible();
  } finally {
    await alice.close();
  }
});

test("an approval request stays in one Inbox card while its document version moves", async ({
  browser,
}) => {
  await createProject({ key: "FOLLOW", name: "Approval follow" });
  const issue = await createIssue({
    project: "FOLLOW",
    spec: "The plan.",
    title: "Follow approval",
  });
  const artifactID = issue.primary_artifact_id;
  const requested = withOpenedAsk(
    await requestApproval(artifactID, { summary: "Caps retries at three attempts." }, session)
  );
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const row = inboxRow(page, requested.ask.id);
    await expect(row).toHaveAttribute("data-inbox-section", "human");

    await editArtifact(
      artifactID,
      { ops: [{ op: "replace", find: "The plan.", with: "The revised plan." }] },
      session
    );
    let movedArtifact: Artifact | undefined;
    await expect
      .poll(async () => {
        movedArtifact = await getArtifact(artifactID, { login: "alice" });
        return (movedArtifact.versions ?? []).length;
      })
      .toBeGreaterThan(1);
    if (movedArtifact === undefined) throw new Error("the moved artifact was not read");
    const movedVersion = Math.max(
      ...(movedArtifact.versions ?? []).map((version) => version.number)
    );

    await page.reload();
    await expect(row).toHaveAttribute("data-inbox-section", "agent");
    await expect(row).toContainText(
      `Approve spec.md (version ${movedVersion})? Caps retries at three attempts.`
    );
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByTestId("issue-whose-turn")).toHaveText("Waiting on agents (1)");

    const handedBack = withOpenedAsk(
      await requestApproval(artifactID, { summary: "Adds the rollback budget." }, session)
    );
    expect(handedBack.ask.id).toBe(requested.ask.id);
    await page.goto("/");
    await expect(row).toHaveAttribute("data-inbox-section", "human");
    await expect(row).toContainText(
      `Approve spec.md (version ${movedVersion})? Adds the rollback budget.`
    );
    await (await askControls(page, requested.ask.id))
      .getByRole("button", { exact: true, name: "Approve" })
      .click();
    await expect(row).toHaveCount(0);
    await expect
      .poll(async () => (await getArtifact(artifactID, { login: "alice" })).approval)
      .toMatchObject({ state: "approved", version: movedVersion, ask_id: requested.ask.id });
  } finally {
    await alice.close();
  }
});

test("a human comment, revision, and hand-back return an approval card to Waiting on you", async ({
  browser,
}) => {
  await createProject({ key: "TURN", name: "Approval turn" });
  const issue = await createIssue({
    project: "TURN",
    spec: "The plan.",
    title: "Hand-back turn",
  });
  const requested = withOpenedAsk(
    await requestApproval(
      issue.primary_artifact_id,
      { summary: "Names the initial proposal." },
      session
    )
  );
  await createComment(
    issue.key,
    { ask_id: requested.ask.id, body: "Please clarify the rollout." },
    { login: "alice" }
  );
  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ op: "replace", find: "The plan.", with: "The revised plan." }] },
    session
  );
  await requestApproval(issue.primary_artifact_id, { summary: "Clarifies the rollout." }, session);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(inboxRow(page, requested.ask.id)).toHaveAttribute("data-inbox-section", "human");
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByTestId("issue-whose-turn")).toHaveText("Waiting on you (1)");
  } finally {
    await alice.close();
  }
});

test("an unchanged hand-back after a human comment and a progress note returns the card to Waiting on you", async ({
  browser,
}) => {
  await createProject({ key: "SAME", name: "Unchanged hand-back" });
  const issue = await createIssue({
    project: "SAME",
    spec: "The plan.",
    title: "Unchanged hand-back",
  });
  const summary = "Names the existing proposal.";
  const requested = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary }, session)
  );
  await createComment(
    issue.key,
    { ask_id: requested.ask.id, body: "Please clarify the rollout." },
    { login: "alice" }
  );
  await createComment(
    issue.key,
    { ask_id: requested.ask.id, body: "Checking the rollout.", turn: "agent" },
    session
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    const row = inboxRow(page, requested.ask.id);
    await expect(row).toHaveAttribute("data-inbox-section", "agent");

    const handedBack = withOpenedAsk(
      await requestApproval(issue.primary_artifact_id, { summary }, session)
    );
    expect(handedBack.ask.id).toBe(requested.ask.id);
    await expect(page.getByRole("button", { name: /^Blocked on you: 1 item/ })).toBeVisible();
    await page.reload();
    await expect(row).toHaveAttribute("data-inbox-section", "human");
    await expect(row).toContainText(`Approve spec.md (version 1)? ${summary}`);
    await expect(page.locator("main")).not.toContainText("Edited");
    const askEvents = (await getIssueEvents(issue.key, { limit: 200 }, { login: "alice" }))
      .filter((event) => event.type.startsWith("ask."))
      .map((event) => event.type);
    expect(askEvents).toEqual(["ask.opened", "ask.handed_back"]);
    await page.goto(`/issues/${issue.key}`);
    await expect(page.getByTestId("issue-whose-turn")).toHaveText("Waiting on you (1)");
  } finally {
    await alice.close();
  }
});

test("a hand-back is an Activity line, live and after a reload, and leaves one ask card", async ({
  browser,
}) => {
  await createProject({ key: "LINE", name: "Hand-back line" });
  const issue = await createIssue({ project: "LINE", spec: "The plan.", title: "Hand-back line" });
  const requested = withOpenedAsk(
    await requestApproval(
      issue.primary_artifact_id,
      { summary: "Names the existing proposal." },
      session
    )
  );
  await createComment(
    issue.key,
    { ask_id: requested.ask.id, body: "Please clarify the rollout." },
    { login: "alice" }
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const streaming = page.waitForEvent(
      "websocket",
      (socket) => new URL(socket.url()).pathname === "/ws/live"
    );
    await page.goto(`/issues/${issue.key}/activity`);
    await streaming;
    const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
    const handBackLine = rows.filter({
      hasText: `handed “${requested.ask.question}” back for approval`,
    });
    await expect(handBackLine).toHaveCount(0);

    const handedBack = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, session));
    expect(handedBack.ask.id).toBe(requested.ask.id);
    await expect(handBackLine).toHaveCount(1);
    await expect(rows.filter({ hasText: "edited the question" })).toHaveCount(0);

    await page.reload();
    await expect(handBackLine).toHaveCount(1);

    await page.getByRole("tab", { name: "Conversation" }).click();
    const askTurn = page.locator(`[data-turn="ask:${requested.ask.id}"]`);
    await expect(askTurn).toHaveCount(1);
    await expect(
      page
        .getByRole("list", { name: "Conversation turns" })
        .getByText("back for approval", { exact: false })
    ).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): it seeds an approval request and a comment, signs in and makes three loads across
test("an answer started before a hand-back that rewords nothing is saved, and the card gains no edit history", async ({
  browser,
}) => {
  await createProject({ key: "KEEP", name: "Kept answer" });
  const issue = await createIssue({ project: "KEEP", spec: "The plan.", title: "Kept answer" });
  const summary = "Names the existing proposal.";
  const requested = withOpenedAsk(
    await requestApproval(issue.primary_artifact_id, { summary }, session)
  );
  await createComment(
    issue.key,
    { ask_id: requested.ask.id, body: "Please clarify the rollout." },
    { login: "alice" }
  );

  const alice = await asUser(browser, "alice");
  try {
    const answering = await alice.newPage();
    await answering.routeWebSocket(isLiveSocketUrl, (route) =>
      route.close({ code: 1011, reason: "test network drop" })
    );
    await answering.goto("/agents");
    await pressOnceTheShellListens(answering, "i");
    const shown = drawer(answering)
      .locator('[data-inbox-section="agent"]')
      .getByTestId(`ask-${requested.ask.id}`);
    await expect(shown).toBeVisible();
    await shown.getByRole("radio", { name: /^Approve/ }).check();

    await requestApproval(issue.primary_artifact_id, { summary }, session);

    const watching = await alice.newPage();
    await watching.goto("/");
    await expect(inboxRow(watching, requested.ask.id)).toHaveAttribute(
      "data-inbox-section",
      "human"
    );
    await watching.goto("/agents");
    await pressOnceTheShellListens(watching, "i");
    const handedBack = drawer(watching).getByTestId(`ask-${requested.ask.id}`);
    await expect(handedBack).toBeVisible();
    await expect(handedBack).not.toContainText("Edited");

    await shown.getByRole("button", { exact: true, name: "Answer" }).click();
    await expect(
      answering.getByText("Your answer was not saved, because the question changed.")
    ).toHaveCount(0);
    await expect
      .poll(async () => (await getArtifact(issue.primary_artifact_id, { login: "alice" })).approval)
      .toMatchObject({ state: "approved", version: 1, ask_id: requested.ask.id });
  } finally {
    await alice.close();
  }
});

test("an approval ask's Inbox card shows a question carrying a long summary whole @phone", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "GATE", name: "Gate" });
  const issue = await createIssue({ project: "GATE", spec: "The plan.", title: "Design gate" });
  const options = [
    "Approve",
    "Approve this version of the document.",
    "Request changes",
    "Say what must change before it can be approved.",
  ].reduce((units, text) => units + text.length, 0);
  const room =
    DISPATCH_EVENT_BODY_MAX - "Approve spec.md (version 9999999999)?".length - options - 1;
  const opening =
    "Retries a failed push at most three times, one minute apart, and then stops and names the push that failed. ";
  const ending = "Nothing else in the retry path changes.";
  const filler = opening.repeat(Math.ceil(room / opening.length)).slice(0, room - ending.length);
  const summary = filler.slice(0, filler.lastIndexOf(" ") + 1) + ending;
  expect(summary.length).toBeGreaterThan(room - 15);
  expect(summary.length).toBeLessThanOrEqual(room);
  const { ask } = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, session));
  await sql(
    `UPDATE asks SET question = ${sqlLiteral(`Approve spec.md (version 1)? ${summary}`)} WHERE id = ${sqlLiteral(ask.id)}::uuid`
  );
  const requested = await getAsk(ask.id);
  expect(requested.ask.question).toBe(`Approve spec.md (version 1)? ${summary}`);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const card = await approvalCard(page, requested.ask.id);
    await expect(card).toBeVisible();
    const question = card.locator("p", { hasText: ending });
    await expect(question).toHaveText(requested.ask.question);
    const viewport = page.viewportSize();
    if (viewport !== null) {
      const needed = await question.evaluate((element) => {
        let height = element.scrollHeight;
        for (let node: Element | null = element; node !== null; node = node.parentElement) {
          height = Math.max(height, node.scrollHeight);
        }
        return height;
      });
      await page.setViewportSize({ height: needed + 100, width: viewport.width });
      await expect(question).toHaveText(requested.ask.question);
    }
    await assertWhole(question);
    await card.screenshot({ path: testInfo.outputPath("approval-long-question.png") });
  } finally {
    await alice.close();
  }
});

const SETTLED_MS = 1_000;

// SLOW(>=2s): Two users, two pages, and a settle window that must be outlasted to prove no
test("reading an approved spec and moving the caret through its numbered list leaves its approval current", async ({
  browser,
}) => {
  await createProject({ key: "GATE", name: "Gate" });
  const issue = await createIssue({
    project: "GATE",
    spec: "## Acceptance\n\n1. The migration ships.\n2. The error rate stays flat.\n",
    title: "Design gate",
  });
  const artifactID = issue.primary_artifact_id;
  const requested = withOpenedAsk(await requestApproval(artifactID, {}, session));
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await (await askControls(page, requested.ask.id))
      .getByRole("button", { exact: true, name: "Approve" })
      .click();
    await expect
      .poll(async () => (await getArtifact(artifactID, { login: "alice" })).approval?.state)
      .toBe("approved");

    const reader = await bob.newPage();
    const opened = await openSpecAndAwaitHeadingIds(
      reader,
      issue.key,
      artifactID,
      "The error rate stays flat."
    );
    await documentEditor(reader).getByText("The migration ships.").click();
    for (const key of ["ArrowDown", "ArrowUp", "End", "Home"]) {
      await reader.keyboard.press(key);
    }
    await expect.poll(async () => (await getArtifactText(artifactID)).token).not.toBe(opened);
    await sleep(SETTLED_MS);
    const artifact = await getArtifact(artifactID, { login: "alice" });
    expect(artifact.versions).toHaveLength(1);
    expect(artifact.approval).toMatchObject({ latest_version: 1, state: "approved", version: 1 });
  } finally {
    await bob.close();
    await alice.close();
  }
});

test("an agent's comment on part of an identifier in an approved spec leaves its approval current", async ({
  browser,
}) => {
  await createProject({ key: "GATE", name: "Gate" });
  const issue = await createIssue({
    project: "GATE",
    spec: "## Plan\n\nRename the user_id column.\n",
    title: "Design gate",
  });
  const artifactID = issue.primary_artifact_id;
  const requested = withOpenedAsk(await requestApproval(artifactID, {}, session));
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await (await askControls(page, requested.ask.id))
      .getByRole("button", { exact: true, name: "Approve" })
      .click();
    await expect
      .poll(async () => (await getArtifact(artifactID, { login: "alice" })).approval?.state)
      .toBe("approved");

    await createComment(
      issue.key,
      { anchor: { artifact: "spec", quote: "id column" }, body: "Is this indexed?" },
      session
    );
    await sleep(SETTLED_MS);
    const artifact = await getArtifact(artifactID, { login: "alice" });
    expect(artifact.versions).toHaveLength(1);
    expect(artifact.approval).toMatchObject({ latest_version: 1, state: "approved", version: 1 });
  } finally {
    await alice.close();
  }
});

test("rejecting a suggestion on part of an identifier in an approved spec leaves its approval current", async ({
  browser,
}) => {
  await createProject({ key: "GATE", name: "Gate" });
  const issue = await createIssue({
    project: "GATE",
    spec: "## Plan\n\nMigrate snake_case_name first.\n",
    title: "Design gate",
  });
  const artifactID = issue.primary_artifact_id;
  const suggestion = await createComment(
    issue.key,
    {
      anchor: { artifact: "spec", quote: "case_name" },
      body: "Name the column for what it holds.",
      suggestion: { replace_with: "case_label" },
    },
    session
  );
  const requested = withOpenedAsk(await requestApproval(artifactID, {}, session));
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await (await askControls(page, requested.ask.id))
      .getByRole("button", { exact: true, name: "Approve" })
      .click();
    await expect
      .poll(async () => (await getArtifact(artifactID, { login: "alice" })).approval?.state)
      .toBe("approved");
    const approved = (await getArtifact(artifactID, { login: "alice" })).approval;

    await rejectSuggestion(suggestion.id, { login: "bob" });
    await sleep(SETTLED_MS);
    expect((await getArtifact(artifactID, { login: "alice" })).approval).toMatchObject({
      latest_version: approved?.version,
      state: "approved",
      version: approved?.version,
    });
  } finally {
    await alice.close();
  }
});

test("an approval request for an unassigned issue's non-primary document remains actionable while the primary is draft", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "GATE", name: "Gate" });
  const created = await createIssue(
    { project: "GATE", spec: "Primary review target.", title: "Two approval targets" },
    session
  );
  const issue = await patchIssue(created.key, { assignee: null }, session);
  expect(issue.assignee).toBeNull();
  const supporting = await createIssueArtifact(
    issue.key,
    { content: "Supporting review target.", name: "supporting-design.md" },
    session
  );
  const nonPrimary = withOpenedAsk(await requestApproval(supporting.artifact.id, {}, session));
  await expect
    .poll(
      async () => (await getArtifact(issue.primary_artifact_id, { login: "alice" })).approval?.state
    )
    .toBe("draft");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await expect(inboxRow(page, nonPrimary.ask.id)).toBeVisible();
    const controls = await askControls(page, nonPrimary.ask.id);
    await expect(controls.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await expect(
      controls.getByRole("button", { exact: true, name: "Request changes" })
    ).toBeVisible();
    const inboxShot = testInfo.outputPath("approval-non-primary-inbox-1280.png");
    await page.screenshot({ path: inboxShot, fullPage: true });
    await testInfo.attach("non-primary approval in the project default's Inbox", {
      contentType: "image/png",
      path: inboxShot,
    });

    await page.goto(`/issues/${issue.key}/artifacts/${supporting.artifact.slug}`);
    const margin = needsYouCards(page);
    const nonPrimaryMarginCard = margin.getByTestId(`ask-${nonPrimary.ask.id}`);
    await expect(nonPrimaryMarginCard).toBeVisible();
    await expect(nonPrimaryMarginCard).toContainText("supporting-design.md");
    await nonPrimaryMarginCard
      .getByRole("radio", { name: "Approve Approve this version of the document." })
      .check();
    await expect(
      nonPrimaryMarginCard.getByRole("button", { exact: true, name: "Answer" })
    ).toBeVisible();
    const issueShot = testInfo.outputPath("approval-non-primary-issue-1280.png");
    await page.screenshot({ path: issueShot, fullPage: true });
    await testInfo.attach("non-primary approval in issue margin", {
      contentType: "image/png",
      path: issueShot,
    });
  } finally {
    await alice.close();
  }
});

test("an approval ask's Inbox row, drawer link and bare ask route land on the spec with the approve control in view, while an anchored ask and an unanchored question still land where they do today", async ({
  browser,
}) => {
  await createProject({ key: "GATE", name: "Gate" });
  const issue = await createIssue({ project: "GATE", spec: "The plan.", title: "Design gate" });
  const requested = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, session));
  const specPath = `/issues/${issue.key}/spec?ask=${requested.ask.id}`;
  const versionPath = `/issues/${issue.key}/artifacts/spec?v=1&ask=${requested.ask.id}`;

  const anchoredAsk = await createAsk(
    issue.key,
    { anchor: { artifact: "spec", quote: "The plan" }, question: "Which plan?" },
    session
  );
  const unanchoredAsk = await createAsk(
    issue.key,
    { options: [{ label: "Yes" }, { label: "No" }], question: "Ship it?" },
    session
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();

    await page.goto("/");
    const head = (await askControls(page, requested.ask.id)).locator("[data-inbox-owner]");
    const owner = inboxRow(page, requested.ask.id).locator("[data-inbox-owner]");
    await expect(owner).toHaveAttribute("href", (await head.getAttribute("href")) ?? "");
    await owner.click();
    await expect(page).toHaveURL(specPath);
    await expectView(page, "Spec");
    await expect(page.getByRole("button", { name: "Approve", exact: true })).toBeVisible();

    await navigateInApp(page, "/agents");
    await page.locator("body").focus();
    await page.keyboard.press("i");
    await expect(drawer(page)).toBeVisible();
    const drawerCard = drawer(page).getByTestId(`ask-${requested.ask.id}`);
    await expect(drawerCard).toBeVisible();
    const documentLink = drawerCard.getByRole("link", { name: "spec.md, version 1" });
    await expect(documentLink).toBeVisible();
    await documentLink.click();
    await expect(page).toHaveURL(versionPath);
    await expect(drawer(page)).toHaveCount(0);
    await expect(page.getByRole("button", { name: "Approve", exact: true })).toBeVisible();

    await page.goto(`/issues/${issue.key}/asks/${anchoredAsk.id}`);
    await expect(page).toHaveURL(`/issues/${issue.key}/spec?ask=${anchoredAsk.id}`);

    await page.goto(`/issues/${issue.key}/asks/${unanchoredAsk.id}`);
    await expect(page).toHaveURL(`/issues/${issue.key}/asks/${unanchoredAsk.id}`);
    await expectView(page, "Conversation");
    await expect(
      viewPanel(page, "Conversation").getByTestId(`ask-${unanchoredAsk.id}`)
    ).toContainText("Ship it?");
  } finally {
    await alice.close();
  }
});

test("an open approval ask's document link reaches the issue's Conversation, and a project document's own approval link reaches its document, while the margin omits the link on both", async ({
  browser,
}) => {
  await createProject({ key: "GATE", name: "Gate" });
  const issue = await createIssue(
    { project: "GATE", spec: "The plan.", title: "Design gate" },
    session
  );
  const requested = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, session));

  const doc = await createProjectDocument(
    "GATE",
    { content: "# Runbook\n", name: "runbook.md" },
    session
  );
  const docApproval = withOpenedAsk(await requestApproval(doc.artifact.id, {}, session));
  const docPath = `/projects/GATE/documents/${doc.artifact.slug}?ask=${docApproval.ask.id}`;

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();

    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Conversation" }).click();
    const conversationCard = viewPanel(page, "Conversation").getByTestId(`ask-${requested.ask.id}`);
    const conversationLink = conversationCard.getByRole("link", { name: "spec.md, version 1" });
    await expect(conversationLink).toBeVisible();
    await conversationLink.click();
    await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/spec?v=1&ask=${requested.ask.id}`);

    const marginCard = needsYouCards(page).getByTestId(`ask-${requested.ask.id}`);
    await expect(marginCard).toBeVisible();
    await expect(marginCard.getByRole("link", { name: /spec\.md, version/ })).toHaveCount(0);

    await page.goto("/");
    const inboxLink = inboxRow(page, docApproval.ask.id).locator("[data-inbox-owner]");
    await expect(inboxLink).toHaveAttribute("href", docPath);

    await page.goto(`/projects/GATE/documents/${doc.artifact.slug}`);
    const docMarginCard = needsYouCards(page).getByTestId(`ask-${docApproval.ask.id}`);
    await expect(docMarginCard).toBeVisible();
    await expect(docMarginCard.getByRole("link", { name: /runbook\.md, version/ })).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("with a touch screen the approval of a project's document leaves every press on the controls round it to them, in the list and in the document's header", async ({
  browser,
}) => {
  await createProject({ key: "GATE", name: "Gate" });
  const doc = await createProjectDocument(
    "GATE",
    { content: "# Runbook\n", name: "runbook.md" },
    session
  );
  await requestApproval(doc.artifact.id, {}, session);
  const places = [
    ["/projects/GATE/documents", 'main li[aria-label="runbook.md"]'],
    [`/projects/GATE/documents/${doc.artifact.slug}`, '[data-testid="artifact-header"]'],
  ] as const;

  const alice = await asUser(browser, "alice", { hasTouch: true });
  try {
    const page = await alice.newPage();
    for (const width of [390, 1024, 1280, 1440]) {
      await page.setViewportSize({ height: 900, width });
      for (const [path, root] of places) {
        await page.goto(path);
        const place = page.locator(root);
        await expect(place.getByRole("button", { name: "Awaiting approval" })).toBeVisible();
        const copy = place.locator(COPY_REF_SELECTOR);
        await expect(copy).toBeVisible();
        expect.soft(await coveredPresses(page, root), `${path} at ${width} px`).toEqual([]);
        const lost = await copy.evaluate((button) => {
          const { bottom, left, top, width: across } = button.getBoundingClientRect();
          let rows = 0;
          for (let y = Math.ceil(top); y < bottom; y += 1) {
            const hit = document.elementFromPoint(left + across / 2, y);
            if (!button.contains(hit)) rows += 1;
          }
          return rows;
        });
        expect.soft(lost, `px of Copy reference lost on ${path} at ${width} px`).toBe(0);
      }
    }
  } finally {
    await alice.close();
  }
});

test("an approval ask keeps its document link and the version it asked about once it is answered, even after the document moves further", async ({
  browser,
}) => {
  await createProject({ key: "GATE", name: "Gate" });
  const issue = await createIssue(
    { project: "GATE", spec: "The plan.", title: "Design gate" },
    session
  );
  const requested = withOpenedAsk(await requestApproval(issue.primary_artifact_id, {}, session));
  await answerAsk(
    requested.ask.id,
    { expected_edited_at: null, selected: ["Approve"] },
    { login: "alice" }
  );

  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ op: "replace", find: "The plan.", with: "The revised plan." }] },
    session
  );
  await expect
    .poll(
      async () =>
        ((await getArtifact(issue.primary_artifact_id, { login: "alice" })).versions ?? []).length
    )
    .toBeGreaterThan(1);

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    await page.getByRole("tab", { name: "Conversation" }).click();
    const conversationCard = viewPanel(page, "Conversation").getByTestId(`ask-${requested.ask.id}`);
    await expect(conversationCard).toContainText("Answered by");
    const link = conversationCard.getByRole("link", { name: "spec.md, version 1" });
    await expect(link).toBeVisible();
    await link.click();
    await expect(page).toHaveURL(`/issues/${issue.key}/artifacts/spec?v=1&ask=${requested.ask.id}`);
  } finally {
    await alice.close();
  }
});

async function openDrawer(page: Page): Promise<void> {
  await page.goto("/agents");
  await pressOnceTheShellListens(page, "i");
  await expect(drawer(page)).toBeVisible();
}

const ROW_MARK = "[data-inbox-approval]";
const CARD_MARK = "[data-inbox-approval-line] [data-inbox-approval-state]";

function markOf(scope: Page | Locator, rowId: string, mark: string = ROW_MARK): Locator {
  return scope.locator(`[data-inbox-row="${rowId}"] ${mark}`);
}

function paneCard(page: Page): Locator {
  return inboxPane(page).locator("article[data-ask-card], article[data-inbox-thread-card]").first();
}

function paneLines(page: Page): Locator {
  return paneCard(page).locator("[data-inbox-approval-line]");
}

function paneLine(page: Page, step: string): Locator {
  return paneCard(page).locator(`[data-inbox-approval-line="${step}"]`);
}

async function expectGateLines(
  page: Page,
  lines: readonly (readonly [step: string, word: string | undefined, state: string])[]
): Promise<void> {
  await expect(paneLines(page)).toHaveCount(lines.length);
  expect(
    await paneLines(page).evaluateAll((drawn) =>
      drawn.map((line) => line.getAttribute("data-inbox-approval-line"))
    )
  ).toEqual(lines.map(([step]) => step));
  for (const [step, word, state] of lines) {
    const line = paneLine(page, step);
    await expect(line.getByText(state, { exact: true }), `${step}: ${state}`).toBeVisible();
    if (word === undefined) {
      await expect(line, `${step} draws its state alone`).toHaveText(state);
    } else {
      await expect(line.locator(":scope > span").first(), `${step}'s word`).toHaveText(word);
    }
  }
}

async function editSpec(id: string): Promise<void> {
  const before = (await getArtifact(id, { login: "alice" })).approval?.latest_version ?? 0;
  await editArtifact(
    id,
    { ops: [{ op: "replace", find: "The plan.", with: "The revised plan." }] },
    session
  );
  await expect
    .poll(async () => (await getArtifact(id, { login: "alice" })).approval?.latest_version)
    .toBeGreaterThan(before);
}

async function issueWithThread(project: string, title: string, parent?: string) {
  const issue = await createIssue({
    force: true,
    project,
    spec: "The plan.",
    title,
    ...(parent === undefined ? {} : { parent }),
  });
  const thread = await seedCommentThread(issue.key, `Is "${title}" ready?`, "Read it and see.");
  return { issue, row: replyRowId(thread), spec: issue.primary_artifact_id };
}

function verificationOf(key: string) {
  return createIssueArtifact(key, {
    content: "# Verification\n\nOne check.\n",
    name: "verification.md",
  });
}

// SLOW(>=2s): eight issues seeded, each with a thread and its own approval history, then each of
test("the five approval states of an issue", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "STATES", name: "Five states" });
  await setGatedSteps("STATES", ["spec"]);
  const approve = (id: string) => reviewArtifact(id, { state: "approved" }, { login: "alice" });

  const approved = await issueWithThread("STATES", "Approved at its latest version");
  await approve(approved.spec);
  const awaiting = await issueWithThread("STATES", "Under an open request");
  const request = withOpenedAsk(await requestApproval(awaiting.spec, {}, session));
  const edited = await issueWithThread("STATES", "Approved and then edited");
  await approve(edited.spec);
  await editSpec(edited.spec);
  const sentBack = await issueWithThread("STATES", "Asked for changes");
  await reviewArtifact(
    sentBack.spec,
    { reason: "Name the rollback path.", state: "changes_requested" },
    { login: "alice" }
  );
  const never = await issueWithThread("STATES", "Never requested nor reviewed");
  const again = await issueWithThread("STATES", "Approved, edited and requested again");
  await approve(again.spec);
  await editSpec(again.spec);
  const againRequest = withOpenedAsk(await requestApproval(again.spec, {}, session));
  const shared = await issueWithThread("STATES", "An approved spec beside its checks");
  const { version: sharedVerificationVersion } = await verificationOf(shared.issue.key);
  await approve(shared.spec);
  const sharedRequest = withOpenedAsk(
    await requestApproval(shared.spec, { include_verification: true }, session)
  );
  const both = await issueWithThread("STATES", "An edited spec beside its checks");
  await verificationOf(both.issue.key);
  await editSpec(both.spec);
  withOpenedAsk(await requestApproval(both.spec, { include_verification: true }, session));

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${both.issue.key}`);
    const issueChip = page
      .locator('[data-approval-step="spec"]')
      .getByRole("button", { name: /^Awaiting approval of / });
    await expect(issueChip).toBeVisible();
    const whole = (await issueChip.innerText()).trim();

    await page.goto("/");
    const states = [
      [approved.row, "Approved v1"],
      [awaiting.row, "Awaiting approval"],
      [edited.row, "Approved v1 · changed since"],
      [sentBack.row, "Changes requested"],
      [never.row, "Not requested"],
    ] as const;
    for (const [row, state] of states) {
      await expect(markOf(page, row), row).toHaveText(state);
    }
    await expect(page.getByText(/\bDraft\b/)).toHaveCount(0);
    for (const [row, state] of states) {
      await selectRow(page, row);
      await expectGateLines(page, [["spec", "Spec", state]]);
    }

    let head = await askControls(page, request.ask.id);
    await expect(head.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await expect(head.getByRole("button", { exact: true, name: "Request changes" })).toBeVisible();
    await expect(paneLines(page)).toHaveCount(1);
    await expect(paneLine(page, "spec").locator("[data-inbox-approval-state]")).toHaveText(
      "Awaiting approval"
    );
    await expect(head.locator("[data-inbox-approval-state]")).toHaveCount(1);
    await expect(
      (await openCardMore(head)).getByRole("menuitem", { exact: true, name: "Reviews" })
    ).toHaveCount(1);
    await page.keyboard.press("Escape");

    await expect(markOf(page, again.row)).toHaveText("Awaiting approval");
    head = await askControls(page, againRequest.ask.id);
    await expect(head.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await expect(head.getByRole("button", { exact: true, name: "Request changes" })).toBeVisible();
    await expect(paneLines(page)).toHaveCount(1);
    await expect(paneLine(page, "spec").locator("[data-inbox-approval-state]")).toHaveText(
      "Awaiting approval"
    );
    await expect(head.locator("[data-inbox-approval-state]")).toHaveCount(1);
    const card = await approvalCard(page, againRequest.ask.id);
    await page.mouse.move(0, 0);
    await expect(card).toContainText("Approved at version 1");
    await expect(card.getByRole("button", { name: "Show diff" })).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(drawer(page)).toHaveCount(0);

    await page.goto("/");
    const latest = (await getArtifact(again.spec, { login: "alice" })).approval?.latest_version;
    head = await askControls(page, againRequest.ask.id);
    await head.getByRole("button", { exact: true, name: "Approve" }).click();
    await expect(markOf(page, again.row)).toHaveText(`Approved v${latest}`);
    await selectRow(page, again.row);
    await expectGateLines(page, [["spec", "Spec", `Approved v${latest}`]]);

    head = await askControls(page, sharedRequest.ask.id);
    const specLine = paneLine(page, "spec");
    await expect(specLine.getByText("Spec", { exact: true })).toBeVisible();
    await expect(specLine.locator("[data-inbox-approval-state]")).toHaveText("Approved v1");
    await expect(
      head.getByRole("list", { name: "Documents of this request" }).getByRole("listitem")
    ).toHaveText([
      "spec.md v1 · Approved",
      `verification.md v${sharedVerificationVersion.number} · Awaiting approval`,
    ]);
    const approveRequest = head.getByRole("button", { exact: true, name: "Approve" });
    await expect(approveRequest).toBeVisible();
    await expect(approveRequest).toBeEnabled();
    await expect(
      head.getByRole("button", { exact: true, name: "Request changes" }),
      "a request with one document still waiting offers Request changes"
    ).toBeVisible();

    await expect(markOf(page, both.row)).toHaveText("Awaiting approval");
    await selectRow(page, both.row);
    await expect(paneLine(page, "spec")).toContainText(whole);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): three issues seeded with a thread each, then a document written and two approvals,
test("the step that holds the gate", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "FIRSTSTEP", name: "First step" });
  await setGatedSteps("FIRSTSTEP", ["criteria", "spec"]);
  const root = await issueWithThread("FIRSTSTEP", "The gated root");
  await requestApproval(root.spec, {}, session);
  await createProject({ key: "NOSTEP", name: "No gate" });
  const ungated = await issueWithThread("NOSTEP", "An ungated issue");
  const child = await issueWithThread("FIRSTSTEP", "A child of the gated root", root.issue.key);
  await reviewArtifact(child.spec, { state: "approved" }, { login: "alice" });

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");

    await expect(markOf(page, root.row)).toHaveText("Verification · Not requested");
    await selectRow(page, root.row);
    await expectGateLines(page, [
      ["criteria", "Verification", "Not requested"],
      ["spec", "Spec", "Awaiting approval"],
    ]);

    const verification = await verificationOf(root.issue.key);
    await reviewArtifact(verification.artifact.id, { state: "approved" }, { login: "alice" });
    await expect(markOf(page, root.row)).toHaveText("Spec · Awaiting approval");
    await expectGateLines(page, [
      ["criteria", "Verification", "Approved v1"],
      ["spec", "Spec", "Awaiting approval"],
    ]);

    await reviewArtifact(root.spec, { state: "approved" }, { login: "alice" });
    await expect(markOf(page, root.row)).toHaveText("Spec · Approved v1");
    await expectGateLines(page, [
      ["criteria", "Verification", "Approved v1"],
      ["spec", "Spec", "Approved v1"],
    ]);

    for (const [row, state] of [
      [ungated.row, "Not requested"],
      [child.row, "Approved v1"],
    ] as const) {
      await expect(markOf(page, row), row).toHaveText(state);
      await selectRow(page, row);
      await expectGateLines(page, [["", undefined, state]]);
    }
  } finally {
    await alice.close();
  }
});

type MarkRenderer = "short ask row" | "short thread row" | "ask card" | "thread card";

interface PlacedMark {
  readonly id: string;
  readonly key: string;
  readonly renderer: MarkRenderer;
  readonly words: string;
}

async function textUnderMark(page: Page, rowId: string, selector: string): Promise<string[]> {
  return inboxRow(page, rowId).evaluate((row, selector) => {
    const mark = row.querySelector(selector);
    if (mark === null) return ["(the row draws no mark)"];
    const box = mark.getBoundingClientRect();
    const covered: string[] = [];
    const walker = document.createTreeWalker(row, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const text = (node.textContent ?? "").trim();
      if (text === "" || mark.contains(node)) continue;
      const range = document.createRange();
      range.selectNodeContents(node);
      for (const rect of range.getClientRects()) {
        const across = Math.min(box.right, rect.right) - Math.max(box.left, rect.left);
        const down = Math.min(box.bottom, rect.bottom) - Math.max(box.top, rect.top);
        if (across > 0.5 && down > 0.5) {
          covered.push(text);
          break;
        }
      }
    }
    return covered;
  }, selector);
}

async function expectMarksInOnePlace(page: Page, rows: readonly PlacedMark[]): Promise<void> {
  const placed: (PlacedMark & { x: number })[] = [];
  for (const row of rows) {
    const box = await markOf(page, row.id, markSelector(row.renderer)).boundingBox();
    expect(box, `${row.renderer} ${row.id}: its mark has a box`).not.toBeNull();
    placed.push({ ...row, x: box?.x ?? Number.NaN });
  }
  const report = placed
    .map((row) => `  ${row.renderer} ${row.id} "${row.words}": x = ${row.x}`)
    .join("\n");
  for (const renderer of new Set(placed.map((row) => row.renderer))) {
    const xs = placed.filter((row) => row.renderer === renderer).map((row) => row.x);
    expect(
      Math.max(...xs) - Math.min(...xs),
      `the marks of every ${renderer} start at one x, within a pixel; the marks start at:\n${report}`
    ).toBeLessThanOrEqual(1);
  }
}

interface Box {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly top: number;
}

function markSelector(renderer: MarkRenderer): string {
  return renderer === "ask card" || renderer === "thread card" ? CARD_MARK : ROW_MARK;
}

const LINE_ITEMS = {
  copy: COPY_REF_SELECTOR,
  mark: ROW_MARK,
  priority: "[data-inbox-priority]",
  urgency: "[data-inbox-urgency]",
} as const;

const CARD_LINE_ITEMS = {
  ...LINE_ITEMS,
  mark: CARD_MARK,
  priority: "[data-ask-head-priority]",
  urgency: "[data-ask-head-urgency]",
} as const;

const CARD_HEAD_PARTS: Partial<Record<MarkRenderer, readonly string[]>> = {
  "ask card": ["priority", "urgency"],
  "thread card": ["priority"],
};

function boxWords(box: Box): string {
  const at = (n: number) => Math.round(n * 10) / 10;
  return `x ${at(box.left)}..${at(box.right)}, y ${at(box.top)}..${at(box.bottom)}`;
}

async function expectLineItemsApart(page: Page, row: PlacedMark): Promise<void> {
  const read = await inboxRow(page, row.id).evaluate(
    (element, { key, selectors }) => {
      const boxOf = (part: Element): Box => {
        const { bottom, left, right, top } = part.getBoundingClientRect();
        return { bottom, left, right, top };
      };
      const keySpan = [...element.querySelectorAll("a > span, a [data-ask-issue-key]")].find(
        (span) => span.textContent?.trim() === key
      );
      const mark = element.querySelector(selectors.mark);
      if (keySpan === undefined || mark === null) return null;
      const ends = [boxOf(mark), boxOf(keySpan)];
      const top = Math.min(...ends.map((box) => box.top));
      const bottom = Math.max(...ends.map((box) => box.bottom));
      const items: { box: Box; part: string }[] = [{ box: boxOf(keySpan), part: "key" }];
      for (const [part, selector] of Object.entries(selectors)) {
        for (const item of element.querySelectorAll(selector)) {
          const box = boxOf(item);
          if (Math.min(bottom, box.bottom) - Math.max(top, box.top) > 0.5) {
            items.push({ box, part });
          }
        }
      }
      const text = element instanceof HTMLElement ? element.innerText : element.textContent;
      return { items, row: boxOf(element), text: (text ?? "").replace(/\s+/g, " ") };
    },
    {
      key: row.key,
      selectors: markSelector(row.renderer) === CARD_MARK ? CARD_LINE_ITEMS : LINE_ITEMS,
    }
  );
  expect(read, `${row.renderer} ${row.id}: the row draws its mark and its key ${row.key}`).not.toBe(
    null
  );
  if (read === null) return;
  const report = [
    `${row.renderer} ${row.id} "${row.words}" of ${row.key}: row ${boxWords(read.row)}, reading "${read.text}"`,
    ...read.items.map((item) => `  ${item.part}: ${boxWords(item.box)}`),
  ].join("\n");
  const missing = (CARD_HEAD_PARTS[row.renderer] ?? []).filter(
    (part) => !read.items.some((item) => item.part === part)
  );
  expect(
    missing,
    `${row.renderer} ${row.id}: the check reads each part of the card's head that must stand apart from the others:\n${report}`
  ).toEqual([]);
  const overlaps: string[] = [];
  for (const [index, first] of read.items.entries()) {
    for (const second of read.items.slice(index + 1)) {
      const across =
        Math.min(first.box.right, second.box.right) - Math.max(first.box.left, second.box.left);
      const down =
        Math.min(first.box.bottom, second.box.bottom) - Math.max(first.box.top, second.box.top);
      if (across > 0.5 && down > 0.5) {
        overlaps.push(`${first.part} and ${second.part}: ${across} px across, ${down} px down`);
      }
    }
  }
  expect(
    overlaps,
    `${row.renderer} ${row.id}: no two items of the mark's line and the owner's line overlap by more than half a pixel each way:\n${report}`
  ).toEqual([]);
  const outside = read.items
    .filter(
      ({ box }) =>
        box.left < read.row.left - 0.5 ||
        box.right > read.row.right + 0.5 ||
        box.top < read.row.top - 0.5 ||
        box.bottom > read.row.bottom + 0.5
    )
    .map((item) => item.part);
  expect(
    outside,
    `${row.renderer} ${row.id}: each item of the mark's line and the owner's line stands inside the row's box:\n${report}`
  ).toEqual([]);
}

async function expectOwnerBesideMarks(page: Page, row: PlacedMark): Promise<void> {
  const boxes = await inboxRow(page, row.id).evaluate((element) => {
    const boxOf = (part: Element | null | undefined): Box | null => {
      if (part === null || part === undefined) return null;
      const { bottom, left, right, top } = part.getBoundingClientRect();
      return { bottom, left, right, top };
    };
    const key = element.querySelector("[data-inbox-owner] > span");
    return {
      key: boxOf(key),
      mark: boxOf(element.querySelector("[data-inbox-approval]")),
      title: boxOf(key?.nextElementSibling),
    };
  });
  const { key, mark, title } = boxes;
  const onMarkLine = (box: Box) =>
    mark !== null && Math.min(box.bottom, mark.bottom) - Math.max(box.top, mark.top) > 0.5;
  expect(
    key !== null &&
      title !== null &&
      onMarkLine(key) &&
      onMarkLine(title) &&
      title.left >= key.right &&
      title.right - title.left > 0.5,
    `${row.renderer} ${row.id}: its key and the start of its title stand on its mark's line: ${JSON.stringify(boxes)}`
  ).toBe(true);
}

// SLOW(>=2s): four issues seeded with a thread, an ask and an approval each, then eight rows
test("the approval mark stands at one place on every row", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "MARKPLACE", name: "One place" });
  await setGatedSteps("MARKPLACE", ["spec"]);
  const seeds = [
    { changed: false, fullLine: false, priority: 1, title: "Lease window", urgency: "high" },
    {
      changed: false,
      fullLine: false,
      priority: null,
      title: "Retire the old mirror retry budget once every region reads the shared lease sets",
      urgency: "low",
    },
    { changed: true, fullLine: false, priority: null, title: "Mirror retry", urgency: "low" },
    {
      changed: true,
      fullLine: true,
      priority: 3,
      title: "Move the nightly ledger replays onto the new storage cluster before the cutover.",
      urgency: "high",
    },
  ] as const;
  const short: PlacedMark[] = [];
  const cards: PlacedMark[] = [];
  const roomy: PlacedMark[] = [];
  for (const seed of seeds) {
    const { issue, row, spec } = await issueWithThread("MARKPLACE", seed.title);
    if (seed.priority !== null) await patchIssue(issue.key, { priority: seed.priority });
    const ask = await createAsk(
      issue.key,
      {
        options: [{ label: "Ship" }, { label: "Hold" }],
        question: `Ship "${seed.title}"?`,
        urgency: seed.urgency,
      },
      session
    );
    await reviewArtifact(spec, { state: "approved" }, { login: "alice" });
    if (seed.changed) await editSpec(spec);
    const words = seed.changed ? "Approved v1 · changed since" : "Approved v1";
    const { key } = issue;
    const shortAsk: PlacedMark = { id: ask.id, key, renderer: "short ask row", words };
    short.push(shortAsk, { id: row, key, renderer: "short thread row", words });
    if (!seed.fullLine) roomy.push(shortAsk);
    cards.push(
      { id: ask.id, key, renderer: "ask card", words },
      { id: row, key, renderer: "thread card", words }
    );
  }

  const expectMarksInPlace = async (page: Page, rows: readonly PlacedMark[]) => {
    await expect(page.locator("[data-inbox-row]")).toHaveCount(rows.length);
    for (const row of rows) {
      await expect(
        markOf(page, row.id, markSelector(row.renderer)),
        `${row.renderer} ${row.id}`
      ).toHaveText(row.words);
    }
    await expectMarksInOnePlace(page, rows);
    for (const row of rows) {
      expect(
        await textUnderMark(page, row.id, markSelector(row.renderer)),
        `${row.renderer} ${row.id}: the text its mark covers`
      ).toEqual([]);
      await expectLineItemsApart(page, row);
    }
  };

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();

    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/");
    expect(hasReadingPane(page)).toBe(true);
    await expect(inboxPane(page)).toBeVisible();
    await expectMarksInPlace(page, short);
    await expect(page.locator("[data-inbox-row] [data-inbox-thread-card]")).toHaveCount(0);
    for (const row of roomy) await expectOwnerBesideMarks(page, row);

    await page.setViewportSize({ height: 768, width: 1024 });
    await openDrawer(page);
    for (const row of cards) {
      await expect(
        row.renderer === "ask card"
          ? page.getByTestId(`ask-${row.id}`)
          : inboxRow(page, row.id).locator("[data-inbox-thread-card]"),
        `${row.renderer} ${row.id}`
      ).toBeVisible();
    }
    await expectMarksInPlace(page, cards);
  } finally {
    await alice.close();
  }
});

const ROW_PARTS = { key: "[data-inbox-owner] > span", mark: ROW_MARK };
const CARD_PARTS = { key: "[data-ask-issue-key]", mark: CARD_MARK };

async function expectMarkAndKeyInCard(
  scope: Page | Locator,
  rowId: string,
  parts: { key: string; mark: string } = ROW_PARTS
): Promise<void> {
  const boxes = await scope.locator(`[data-inbox-row="${rowId}"]`).evaluate((row, parts) => {
    const across = (element: Element | null) => {
      const box = element?.getBoundingClientRect();
      return box === undefined ? null : { left: box.left, right: box.right };
    };
    return {
      card: across(row),
      key: across(row.querySelector(parts.key)),
      mark: across(row.querySelector(parts.mark)),
    };
  }, parts);
  const { card } = boxes;
  for (const part of ["mark", "key"] as const) {
    const at = boxes[part];
    expect(
      at !== null && card !== null && at.left >= card.left - 0.5 && at.right <= card.right + 0.5,
      `${rowId}: the ${part} stands inside its card: ${JSON.stringify(boxes)}`
    ).toBe(true);
  }
}

// SLOW(>=2s): two issues seeded, a Verification document approved and then edited and polled
test("the approval mark at phone width @phone @phone-only", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "PHONEMARK", name: "Phone mark" });
  const issue = await createIssue({
    project: "PHONEMARK",
    spec: "The plan.",
    title: "An approved issue",
  });
  await reviewArtifact(issue.primary_artifact_id, { state: "approved" }, { login: "alice" });
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the approved plan?" },
    session
  );
  const row = replyRowId(
    await seedCommentThread(issue.key, "Is the plan approved?", "It is, at version 1.")
  );
  await createProject({ key: "WMWMWMWMWM", name: "Wide keys" });
  await setGatedSteps("WMWMWMWMWM", ["criteria", "spec"]);
  const wide = await createIssue({
    project: "WMWMWMWMWM",
    spec: "The plan.",
    title: "A root issue whose checks moved",
  });
  const checks = await verificationOf(wide.key);
  await reviewArtifact(checks.artifact.id, { state: "approved" }, { login: "alice" });
  await editArtifact(
    checks.artifact.id,
    { ops: [{ op: "replace", find: "One check.", with: "Two checks." }] },
    session
  );
  await expect
    .poll(async () => (await getArtifact(checks.artifact.id, { login: "alice" })).approval?.state)
    .toBe("stale");
  const wideAsk = await createAsk(
    wide.key,
    { options: [{ label: "Ship" }, { label: "Hold" }], question: "Ship the checked plan?" },
    session
  );
  const longMark = "Verification · Approved v1 · changed since";

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    expect(hasReadingPane(page)).toBe(false);
    await expect(inboxRow(page, ask.id)).toBeVisible();
    await expect(page.getByTestId(`ask-${ask.id}`)).toHaveCount(0);
    await expect(markOf(page, ask.id)).toHaveText("Approved v1");
    await expect(inboxRow(page, row).locator("[data-inbox-thread-card]")).toHaveCount(0);
    await expect(markOf(page, row)).toHaveText("Approved v1");
    await expect(markOf(page, wideAsk.id)).toHaveText(longMark);
    await expectMarkAndKeyInCard(page, wideAsk.id);
    await assertPageFits(page);

    await page.goto(`/issues/${issue.key}`);
    await peekTrigger(page).click();
    await expect(drawer(page)).toBeVisible();
    await expect(drawer(page).getByTestId(`ask-${ask.id}`)).toBeVisible();
    await expect(
      drawer(page).locator(`[data-inbox-row="${row}"] [data-inbox-thread-card]`)
    ).toBeVisible();
    await expect(markOf(drawer(page), ask.id, CARD_MARK)).toHaveText("Approved v1");
    await expect(markOf(drawer(page), row, CARD_MARK)).toHaveText("Approved v1");
    await expect(
      drawer(page)
        .locator(`[data-inbox-row="${wideAsk.id}"] [data-inbox-approval-line]`)
        .filter({ hasText: "Verification" })
    ).toHaveText(/^Verification\s*Approved v1 · changed since$/);
    await expectMarkAndKeyInCard(drawer(page), wideAsk.id, CARD_PARTS);
    await assertPageFits(page);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): six rows seeded over a project document, an agent and three issues, then five rows
test("a row with no issue carries no mark", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "NOISSUE", name: "No issue" });
  const runbook = await createProjectDocument("NOISSUE", {
    content: "# Runbook\n\nRestart it.\n",
    name: "Runbook",
  });
  const docAsk = await createArtifactAsk(
    runbook.artifact.id,
    { question: "Keep the runbook in the repository?" },
    session
  );
  const docRoot = await createArtifactComment(runbook.artifact.id, {
    body: "Is the runbook current?",
  });
  await createArtifactComment(
    runbook.artifact.id,
    { body: "It is.", reply_to: docRoot.id },
    asSession()
  );
  const agent = agentRowId(
    await seedAgentThread({ body: "Check the runbook, please.", replies: ["Checked."] })
  );
  const docThread = replyRowId(docRoot.id);
  const unasked = await issueWithThread("NOISSUE", "Nobody asked about it");
  const approved = await issueWithThread("NOISSUE", "Approved");
  await reviewArtifact(approved.spec, { state: "approved" }, { login: "alice" });
  const closed = await issueWithThread("NOISSUE", "Approved and closed");
  await reviewArtifact(closed.spec, { state: "approved" }, { login: "alice" });
  await patchIssue(closed.issue.key, { status: "done" });

  const marked = [
    [unasked.row, "Not requested"],
    [approved.row, "Approved v1"],
    [closed.row, "Approved v1"],
  ] as const;
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    for (const id of [docAsk.id, docThread, agent]) {
      await expect(inboxRow(page, id), id).toBeVisible();
      await expect(markOf(page, id), id).toHaveCount(0);
    }
    for (const [id, state] of marked) {
      await expect(markOf(page, id), id).toHaveText(state);
    }

    for (const id of [docThread, agent, ...marked.map(([row]) => row)]) {
      await selectRow(page, id);
      await page.locator(`[data-inbox-dismiss="${id}"]`).first().click();
      await page.mouse.move(0, 0);
      await expect(inboxRow(page, id), id).toHaveCount(0);
    }
    await page.goto("/?show=dismissed");
    for (const id of [docThread, agent]) {
      await expect(inboxRow(page, id), id).toBeVisible();
      await expect(markOf(page, id), id).toHaveCount(0);
    }
    for (const [id, state] of marked) {
      await expect(markOf(page, id), id).toHaveText(state);
    }
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): six approval changes written while the page is open, each waited on live in two
test("a change recorded while the Inbox is open", async ({ browser }) => {
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "LIVEGATE", name: "A moving gate" });
  const issue = await createIssue({ project: "LIVEGATE", spec: "The plan.", title: "Live gate" });
  const spec = issue.primary_artifact_id;
  const ask = await createAsk(
    issue.key,
    { options: [{ label: "Start" }, { label: "Wait" }], question: "Start the work?" },
    session
  );
  const row = replyRowId(await seedCommentThread(issue.key, "Is the plan read?", "Not yet."));
  const dismissed = replyRowId(
    await seedCommentThread(issue.key, "Who reads the plan?", "Alice does.")
  );

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await selectRow(page, dismissed);
    await page.locator(`[data-inbox-dismiss="${dismissed}"]`).first().click();
    await page.mouse.move(0, 0);
    await expect(inboxRow(page, dismissed)).toHaveCount(0);
    await selectRow(page, ask.id);

    const reads = async (state: string) => {
      await expect(markOf(page, ask.id), `the ask row at ${state}`).toHaveText(state);
      await expect(markOf(page, row), `the thread row at ${state}`).toHaveText(state);
      await expect(paneLine(page, ""), `the pane's line at ${state}`).toHaveText(state);
      await expect(inboxRow(page, ask.id), `the ask stays selected at ${state}`).toHaveAttribute(
        "data-inbox-selected",
        "true"
      );
    };
    await reads("Not requested");

    await requestApproval(spec, {}, session);
    await reads("Awaiting approval");
    await reviewArtifact(spec, { state: "approved" }, { login: "alice" });
    await reads("Approved v1");
    await editArtifact(
      spec,
      { ops: [{ op: "replace", find: "The plan.", with: "The revised plan." }] },
      session
    );
    await reads("Approved v1 · changed since");
    await reviewArtifact(
      spec,
      { reason: "Name the rollback path.", state: "changes_requested" },
      { login: "alice" }
    );
    await reads("Changes requested");
    const second = withOpenedAsk(await requestApproval(spec, {}, session));
    await reads("Awaiting approval");
    await resolveAsk(second.ask.id, { kind: "retracted", reason: "Asked too early." }, session);
    await reads("Changes requested");

    await page.goto("/?show=dismissed");
    await expect(markOf(page, dismissed)).toHaveText("Changes requested");
    const latest = (await getArtifact(spec, { login: "alice" })).approval?.latest_version;
    await reviewArtifact(spec, { state: "approved" }, { login: "alice" });
    await expect(markOf(page, dismissed)).toHaveText(`Approved v${latest}`);
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): an approval is requested, and two dialogs are opened and closed.
test("a screen reader reaches only Reviews or Request changes while it is open, a press on its title keeps the focus in it, and Escape gives the focus back", async ({
  browser,
}) => {
  await createProject({ key: "GATE", name: "Gate" });
  const issue = await createIssue({ project: "GATE", spec: "The plan.", title: "Design gate" });
  await requestApproval(issue.primary_artifact_id, {}, session);
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}`);
    const chip = page.getByRole("button", { name: /^Awaiting approval/ }).first();
    for (const [name, opener] of [
      ["Reviews", chip],
      ["Request changes", page.getByRole("button", { name: /^Request changes/ }).first()],
    ] as const) {
      await opener.click();
      const dialog = page.getByRole("dialog", { exact: true, name });
      await expect(dialog.locator(":focus")).toHaveCount(1);
      await expect(chip, `${name} leaves the page to a screen reader`).toHaveCount(0);
      await dialog.getByRole("heading", { exact: true, name }).click();
      await expect(dialog).toBeFocused();
      await page.keyboard.press("Tab");
      await expect(dialog.locator(":focus")).toHaveCount(1);
      await page.keyboard.press("Escape");
      await expect(dialog).toHaveCount(0);
      await expect(opener).toBeFocused();
    }
  } finally {
    await alice.close();
  }
});

async function readThrough(
  browser: Parameters<typeof asUser>[0],
  name: string,
  wait: number,
  hold: { beforeJoin?: number; afterJoin?: number } = {},
  typed = ""
): Promise<void> {
  const began = Date.now();
  const trail: string[] = [];
  const step = (what: string) => trail.push(`${what}@${Date.now() - began}`);
  await createProject({ key: "GATE", name: "Gate" });
  const issue = await createIssue({
    project: "GATE",
    spec: "## Acceptance\n\n1. The migration ships.\n2. The error rate stays flat.\n",
    title: "Design gate",
  });
  const artifactID = issue.primary_artifact_id;
  const requested = withOpenedAsk(await requestApproval(artifactID, {}, session));
  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  let outcome = "ERROR";
  const short = (token: string | undefined) => (token ?? "none").slice(7, 13);
  const token = async () => {
    const read = (await getArtifactText(artifactID)).token;
    step(`token ${short(read)}`);
    return read;
  };
  try {
    const page = await alice.newPage();
    await page.goto("/");
    await (await askControls(page, requested.ask.id))
      .getByRole("button", { exact: true, name: "Approve" })
      .click();
    await expect
      .poll(async () => (await getArtifact(artifactID, { login: "alice" })).approval?.state)
      .toBe("approved");

    const reader = await bob.newPage();
    await reader.addInitScript((held) => Object.assign(window, { apHold: held }), hold);
    await reader.addInitScript(() => {
      const seen: unknown[] = [];
      const editors: Element[] = [];
      Object.assign(window, { apSeen: seen, __dispatchEditorHandles: new WeakMap() });
      const name = (node: EventTarget | null) => {
        const element = node instanceof Element ? node : node instanceof Node ? node.parentElement : null;
        if (element === null) return String(node);
        const editor = element.closest(".ProseMirror");
        if (editor !== null && !editors.includes(editor)) editors.push(editor);
        const inside = editor === null ? "" : ` in editor ${editors.indexOf(editor)} ${(editor as HTMLElement).isContentEditable ? "writable" : "read-only"}`;
        return `${element.tagName}${inside}`;
      };
      for (const type of ["pointerdown", "mouseup", "click", "focusin", "focusout", "keydown"]) {
        addEventListener(
          type,
          (event) =>
            seen.push([
              Math.round(performance.now()),
              type,
              event instanceof KeyboardEvent ? event.key : "",
              name(event.target),
              event.defaultPrevented,
            ]),
          true
        );
      }
      document.addEventListener("selectionchange", () => {
        const selection = getSelection();
        seen.push([Math.round(performance.now()), "selection", selection?.anchorOffset, name(selection?.anchorNode ?? null)]);
      });
    });
    reader.on("websocket", (socket) => {
      if (!new URL(socket.url()).pathname.startsWith("/ws/doc/")) return;
      step("open");
      socket.on("close", () => step("close"));
      socket.on("framesent", ({ payload }) => {
        const frame = documentFrame(payload, "page", 0, 0);
        if (frame.update === undefined || frame.sync !== "update") return;
        const keys = Y.decodeUpdate(frame.update).structs.map((struct) =>
          struct instanceof Y.Item ? (struct.parentSub ?? struct.content.constructor.name) : "gc"
        );
        step(`> ${keys.join("+")}`);
      });
      socket.on("framereceived", ({ payload }) => {
        const { status } = documentFrame(payload, "server", 0, 0);
        if (status !== undefined) step(`< ${status}`);
      });
    });
    const before = await token();
    await reader.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(reader)).toContainText("The error rate stays flat.");
    step("text");
    if (wait > 0) await sleep(wait);
    let opened = before;
    await expect
      .poll(async () => {
        opened = await token();
        return opened;
      })
      .not.toBe(before);
    step("opened");
    await documentEditor(reader).getByText("The migration ships.").click();
    step("clicked");
    for (const key of ["ArrowDown", "ArrowUp", "End", "Home"]) {
      await reader.keyboard.press(key);
    }
    step("keys");
    if (typed !== "") {
      await reader.keyboard.type(typed);
      step("typed");
      outcome = "LOST";
      await expect
        .poll(async () => (await getArtifactText(artifactID)).markdown, { timeout: 8_000 })
        .toContain(typed);
      outcome = `SAVED`;
      await token();
      return;
    }
    outcome = "STUCK";
    try {
      await expect.poll(token, { timeout: 5_000 }).not.toBe(opened);
    } catch (error) {
      const page = await documentEditor(reader).evaluate((dom) => {
        const view = window.__dispatchEditorHandles?.get(dom)?.view;
        const items: unknown[] = [];
        view?.state.doc.descendants((node) => {
          if (node.type.name === "list_item" || node.type.name === "heading") items.push(node.attrs);
        });
        return {
          active: document.activeElement?.outerHTML.slice(0, 160),
          editors: document.querySelectorAll(".ProseMirror").length,
          items,
          seen: (window as unknown as { apSeen: unknown[] }).apSeen,
          selection: view?.state.selection.toJSON(),
          shown: document.visibilityState,
          writable: view?.editable,
        };
      });
      console.log(`THLOG-PAGE ${name} ${JSON.stringify(page)}`);
      throw error;
    }
    outcome = "CHANGED";
    await sleep(SETTLED_MS);
    const artifact = await getArtifact(artifactID, { login: "alice" });
    step(`versions ${artifact.versions.length} ${artifact.approval?.state}`);
    expect(artifact.versions).toHaveLength(1);
    expect(artifact.approval).toMatchObject({ latest_version: 1, state: "approved", version: 1 });
  } finally {
    console.log(`THLOG ${name} ${outcome} ${JSON.stringify(trail)}`);
    await bob.close();
    await alice.close();
  }
}

for (let n = 0; n < 10; n++) {
  if (n < 5) {
    test(`TH case as it is ${n}`, ({ browser }) => readThrough(browser, `plain ${n}`, 0));
    test(`TH case typed before the join ${n}`, ({ browser }) =>
      readThrough(browser, `before-typed ${n}`, 0, { beforeJoin: 2_500 }, "Typed early. "));
  }
  test(`TH case held before the join ${n}`, ({ browser }) =>
    readThrough(browser, `before ${n}`, 0, { beforeJoin: 2_500 }));
  test(`TH case held after the join ${n}`, ({ browser }) =>
    readThrough(browser, `after ${n}`, 0, { afterJoin: 2_500 }));
}
