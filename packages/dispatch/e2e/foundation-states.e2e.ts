/**
 * @stack real verifies foundation CardHeader / Row inventory completeness, AskCard INFRA-7472 R2/R3
 * header order, AskCard write + rewrite state-transition geometry stability (<= 1 px across 1440,
 * 1024, 390 px), DecisionCard write state stability, and merge-base header words/fields baseline
 * (`c-states`).
 */

import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { expect, type Locator, type Page } from "@playwright/test";
import { listedSession, setLiveSessions } from "./agents";
import {
  answerAsk,
  createAsk,
  createBroadcast,
  createComment,
  createIssue,
  createProject,
} from "./api";
import { askNow, badgeOf, keptRewrite, pressMenuItem, rewriteRule, rewriteText } from "./ask-card";
import { setModelRules } from "./fake-model-helpers";
import { test } from "./test";
import { asUser } from "./users";

interface CensusComponentRef {
  readonly file: string;
  readonly component: string;
}

interface DeclaredHeaderCard extends CensusComponentRef {
  readonly states?: readonly string[];
}

interface CensusJson {
  readonly headerComponents: readonly CensusComponentRef[];
}

interface BaselineEntry {
  readonly id: string;
  readonly file: string;
  readonly route: string;
  readonly rootSelector: string;
  readonly requiredPlaces: readonly string[];
  readonly expectedWords: readonly { readonly place: string; readonly words: string }[];
  readonly orderedFields: readonly {
    readonly place: string;
    readonly selectors?: readonly string[];
    readonly tokens?: readonly string[];
  }[];
}

interface HeaderBaseline {
  readonly mergeBase: string;
  readonly entries: readonly BaselineEntry[];
}

const WIDTHS = [1440, 1024, 390] as const;

/** How long the stand-in holds each rewrite, so the route's answer lands while it still runs, as
 *  `e2e/ask-card-badge.e2e.ts` holds it. */
const REWRITE_HOLD_MS = 3_000;

const WRITE_STATES = ["pending", "done", "failed"] as const;
const ASK_STATES = [...WRITE_STATES, "rewriting", "rewritten", "rewrite-failed"] as const;
const IDLE_ONLY = ["idle"] as const;

/**
 * Every entry in `designApp.headerCards` mapped to the states this suite seeds and verifies.
 * Adding an entry (or an unseeded state) to `designApp.headerCards` without covering it here
 * fails c-states naming that exact card and state (negative control 2).
 */
const SEEDED_HEADER_COVERAGE: Readonly<Record<string, readonly string[]>> = {
  "features/ask-body/AskHeader.tsx::DrawnAskHeader": ASK_STATES,
  "features/inbox/Inbox.tsx::InboxCardRow": WRITE_STATES,
  "features/inbox/Inbox.tsx::ShortRowFrame": WRITE_STATES,
  "features/inbox/ThreadRowCard.tsx::ThreadRowCard": WRITE_STATES,
  "features/inbox/ReadingPaneHead.tsx::ReadingPaneHead": WRITE_STATES,
  "features/inbox/ReadingPaneHead.tsx::ThreadPaneHead": WRITE_STATES,
  "features/inbox/ThreadBody.tsx::ThreadTurnView": IDLE_ONLY,
  "features/inbox/AskThread.tsx::AskReply": IDLE_ONLY,
  "features/issue-page/NodeRow.tsx::NodeRow": WRITE_STATES,
  "features/issue-page/threads/ThreadRow.tsx::ThreadRow": IDLE_ONLY,
  "features/issue-page/threads/ThreadRecord.tsx::OpenedRecord": IDLE_ONLY,
  "features/issue-page/threads/RecordEntry.tsx::RecordEntry": WRITE_STATES,
  "features/margin/ThreadCard.tsx::ThreadCard": WRITE_STATES,
  "features/margin/ThreadCard.tsx::CommentBody": IDLE_ONLY,
  "features/margin/PinnedTab.tsx::PinnedConversation": IDLE_ONLY,
  "features/conversation/HandoffTurn.tsx::HandoffTurn": WRITE_STATES,
  "features/conversation/ConversationCards.tsx::MessageByline": WRITE_STATES,
  "features/conversation/ReplyTurn.tsx::ReplyTurn": WRITE_STATES,
  "features/dashboard/ThreadItem.tsx::EntryView": IDLE_ONLY,
  "features/decision-card/DecisionCard.tsx::DecisionCard": WRITE_STATES,
  "features/issue-page/decisions-filter/DecisionsRow.tsx::DecisionsRow": WRITE_STATES,
  "features/agents/AgentsPage.tsx::AgentRow": WRITE_STATES,
  "features/agent-view/AgentThread.tsx::UserMessage": WRITE_STATES,
  "features/agent-view/AgentThread.tsx::AssistantMessage": IDLE_ONLY,
  "features/agents/BroadcastsPage.tsx::BroadcastsPage": IDLE_ONLY,
  "features/agents/BroadcastPage.tsx::BroadcastRecipientRow": WRITE_STATES,
  "features/project/DocumentList.tsx::DocumentRow": IDLE_ONLY,
  "features/artifacts/ArtifactsTab.tsx::ArtifactRow": WRITE_STATES,
  "features/artifacts/ArtifactHeader.tsx::ArtifactHeader": WRITE_STATES,
  "features/machines/ui/MachineList.tsx::MachineList": IDLE_ONLY,
  "features/machines/MachinePage.tsx::ServerPart": IDLE_ONLY,
  "features/people/PersonPage.tsx::PersonPage": IDLE_ONLY,
  "features/steps/StepsTab.tsx::TaskSection": IDLE_ONLY,
  "features/plan/PlanTab.tsx::Task": IDLE_ONLY,
  "features/verification/VerificationTab.tsx::Check": IDLE_ONLY,
  "features/activity/ActivityTab.tsx::ActivityTab": WRITE_STATES,
  "features/answers/AnswersPage.tsx::AnswerRow": WRITE_STATES,
  "features/project/IssueBoard.tsx::IssueCard": WRITE_STATES,
  "features/issue/ChildrenTab.tsx::ChildrenTab": IDLE_ONLY,
  "features/refs/RefPreview.tsx::IssuePreview": IDLE_ONLY,
  "features/refs/RefPreview.tsx::AskPreview": IDLE_ONLY,
  "features/refs/RefPreview.tsx::CommentPreview": IDLE_ONLY,
  "features/refs/RefPreview.tsx::MessagePreview": IDLE_ONLY,
  "features/refs/Unfurl.tsx::DispatchUnfurl": IDLE_ONLY,
  "features/refs/Unfurl.tsx::GitHubUnfurl": IDLE_ONLY,
  "features/credentials/CredentialRequestsSection.tsx::RequestSummary": IDLE_ONLY,
  "features/credentials/CredentialRequestsSection.tsx::PendingRowLine": WRITE_STATES,
  "features/credentials/CredentialRequestsSection.tsx::ExpiredRowLines": WRITE_STATES,
  "features/architecture/AttachmentLists.tsx::RowHead": IDLE_ONLY,
  "features/architecture/AttachmentLists.tsx::UnassignedRow": WRITE_STATES,
  "features/issue/RelatedItems.tsx::RelatedItemRow": IDLE_ONLY,
  "features/issue-page/IssueCollaboratorList.tsx::Row": IDLE_ONLY,
  "features/issue/CollaboratorsTab.tsx::Row": IDLE_ONLY,
  "features/issue-page/spec-filter/SpecFilterBody.tsx::GroupHeading": IDLE_ONLY,
  "features/issue-page/spec-filter/SpecFilterBody.tsx::DecisionCell": WRITE_STATES,
  "features/issue-page/spec-filter/SpecFilterBody.tsx::Statement": WRITE_STATES,
  "features/issue-page/verification-filter/VerificationFilterBody.tsx::Statement": WRITE_STATES,
  "features/issue-page/verification-filter/VerificationFilterBody.tsx::Check": WRITE_STATES,
  "features/issue-page/verification-filter/VerificationFilterBody.tsx::LatestResult": IDLE_ONLY,
  "features/issue-page/plan-filter/PlanFilterBody.tsx::BarRow": IDLE_ONLY,
  "features/issue-page/plan-filter/PlanFilterBody.tsx::CycleLine": IDLE_ONLY,
  "features/issue-page/plan-filter/PlanFilterBody.tsx::CycleRow": IDLE_ONLY,
  "features/issue-page/history-entries.tsx::Entry": WRITE_STATES,
  "features/issue-page/history-entries.tsx::HandoffParts": WRITE_STATES,
  "features/issue-page/history-entries.tsx::Turn": WRITE_STATES,
  "features/agents/AgentsPage.tsx::AgentTargetedMessage": WRITE_STATES,
  "features/architecture/ArchitecturePage.tsx::ComponentRow": IDLE_ONLY,
  "features/architecture/ComponentDetails.tsx::ComponentDetails": IDLE_ONLY,
  "features/architecture/ComponentDetails.tsx::WorkRow": IDLE_ONLY,
  "features/architecture/AttachmentLists.tsx::NotArchitecturalRow": WRITE_STATES,
  "features/architecture/AttachmentLists.tsx::RetiredRow": WRITE_STATES,
  "features/artifacts/ArtifactsTab.tsx::ReferenceLinkRow": IDLE_ONLY,
  "features/delivery/SessionGroupsEditor.tsx::GroupCard": WRITE_STATES,
  "features/agents/BroadcastPage.tsx::BroadcastPage": IDLE_ONLY,
  "features/doc/ApprovalChip.tsx::ReviewHeading": IDLE_ONLY,
  "features/issue-map/IssueMap.tsx::MapCard": IDLE_ONLY,
  "features/issue-page/spec-filter/SpecFilterBody.tsx::OtherRow": IDLE_ONLY,
  "features/issue-page/verification-filter/VerificationFilterBody.tsx::OtherRow": IDLE_ONLY,
  "features/issue/ClaimChip.tsx::ClaimChip": IDLE_ONLY,
  "features/issue/SubscribedAgents.tsx::SubscribedAgents": IDLE_ONLY,
  "features/priorities/PriorityMargin.tsx::PriorityHistory": IDLE_ONLY,
  "features/verification/VerificationTab.tsx::Result": IDLE_ONLY,
};

function normalizeSrcPath(file: string): string {
  const marker = "packages/dispatch/web/src/";
  const idx = file.indexOf(marker);
  return idx >= 0 ? file.slice(idx + marker.length) : file;
}

function readCensusHeaderComponents(): readonly CensusComponentRef[] {
  const dir = mkdtempSync(join(tmpdir(), "dispatch-states-census-"));
  const out = join(dir, "census.json");
  try {
    try {
      execFileSync("bun", ["web/scripts/census-ui.ts", "--json", out], {
        cwd: resolve(import.meta.dirname, ".."),
        stdio: "pipe",
      });
    } catch {
      // Read the report even when census exits non-zero.
    }
    const parsed = JSON.parse(readFileSync(out, "utf8")) as CensusJson;
    return parsed.headerComponents ?? [];
  } finally {
    rmSync(dir, { force: true, recursive: true });
  }
}

function readDeclaredHeaderCards(): readonly DeclaredHeaderCard[] {
  const raw = execFileSync(
    "bun",
    [
      "-e",
      'import { designApp } from "./web/scripts/design-app"; console.log(JSON.stringify(designApp.headerCards ?? []));',
    ],
    { cwd: resolve(import.meta.dirname, ".."), encoding: "utf8" }
  );
  return JSON.parse(raw) as readonly DeclaredHeaderCard[];
}

function readHeaderBaseline(): HeaderBaseline {
  const path = resolve(import.meta.dirname, "header-baseline.json");
  return JSON.parse(readFileSync(path, "utf8")) as HeaderBaseline;
}

interface BoxSnapshot {
  readonly x: number;
  readonly y: number;
  readonly width: number;
  readonly height: number;
}

async function readBox(locator: Locator, label: string): Promise<BoxSnapshot> {
  const box = await locator.boundingBox();
  expect(box, `${label}: missing bounding box`).not.toBeNull();
  return box as BoxSnapshot;
}

/** Waits for the rewrite route's answer to the press `press` makes, and holds it to a run that
 *  started and is rewriting. */
async function expectRewriteStarted(
  page: Page,
  askId: string,
  press: () => Promise<void>,
  label: string
): Promise<void> {
  const answered = page.waitForResponse(
    (response) =>
      response.request().method() === "POST" &&
      new URL(response.url()).pathname.endsWith(`/asks/${askId}/rewrites`)
  );
  await press();
  const response = await answered;
  expect(response.status(), `${label}: the rewrite route answers 202`).toBe(202);
  expect(await response.json(), `${label}: the press starts a run`).toMatchObject({
    rewrite: { state: "rewriting" },
    started: true,
  });
}

function expectStablePosition(
  before: BoxSnapshot,
  after: BoxSnapshot,
  label: string,
  tolerance = 1
): void {
  expect(
    Math.abs(after.x - before.x),
    `${label}: x shifted from ${before.x} to ${after.x}`
  ).toBeLessThanOrEqual(tolerance);
  expect(
    Math.abs(after.y - before.y),
    `${label}: y shifted from ${before.y} to ${after.y}`
  ).toBeLessThanOrEqual(tolerance);
}

function expectStableHeight(
  before: BoxSnapshot,
  after: BoxSnapshot,
  label: string,
  tolerance = 1
): void {
  expect(
    Math.abs(after.height - before.height),
    `${label}: height shifted from ${before.height} to ${after.height}`
  ).toBeLessThanOrEqual(tolerance);
}

test("foundation header inventory, AskCard write+rewrite states, DecisionCard states, and merge-base header baseline hold across 1440, 1024, and 390 px", async ({
  browser,
}) => {
  test.setTimeout(240_000);

  // 1. Inventory and seeded-state completeness (negative controls 2 and 3).
  const declared = readDeclaredHeaderCards();
  const discovered = readCensusHeaderComponents();
  expect(declared.length, "DesignApp.headerCards must be non-empty").toBeGreaterThan(0);
  expect(discovered.length, "census:ui headerComponents must be non-empty").toBeGreaterThan(0);

  const declaredKeys = new Set(
    declared.map((entry) => `${normalizeSrcPath(entry.file)}::${entry.component}`)
  );
  const undeclared = discovered
    .map((entry) => `${normalizeSrcPath(entry.file)}::${entry.component}`)
    .filter((key) => !declaredKeys.has(key));
  expect(
    undeclared,
    `Header components reported by census:ui but missing from DesignApp.headerCards: ${undeclared.join(", ")}`
  ).toEqual([]);

  const missingStates: string[] = [];
  for (const entry of declared) {
    const key = `${normalizeSrcPath(entry.file)}::${entry.component}`;
    const covered = SEEDED_HEADER_COVERAGE[key];
    const required = entry.states ?? ["idle"];
    if (covered === undefined) {
      missingStates.push(`${key} (states: ${required.join(", ")})`);
      continue;
    }
    for (const state of required) {
      if (!covered.includes(state)) {
        missingStates.push(`${key} missing seeded state "${state}"`);
      }
    }
  }
  expect(
    missingStates,
    `DesignApp.headerCards entries missing seeded state coverage: ${missingStates.join("; ")}`
  ).toEqual([]);

  // 2. Seed real Dispatch fixtures across surfaces.
  await createProject({ key: "STAT", name: "Header state stability" });
  const issue = await createIssue({
    force: true,
    project: "STAT",
    spec: [
      ":::requirement{#r1}",
      "Card headers hold their geometry across state changes.",
      ":::",
      "",
      ":::decision{#d1}",
      "## Keep header geometry stable",
      "",
      "The fixed seven-place header reserves room for state changes.",
      ":::",
      "",
      ":::decision{#d2}",
      "## Keep header geometry stable",
      "",
      "Baseline decision waiting for review.",
      ":::",
    ].join("\n"),
    title: "Header state geometry issue",
  });
  await createComment(issue.key, { body: "Conversation turn for card header check." });

  const answeredAsk = await createAsk(issue.key, {
    question: "Baseline answered ask for AnswerRow header check?",
    options: [{ label: "Confirmed" }, { label: "Deferred" }],
  });
  await answerAsk(
    answeredAsk.id,
    { expected_edited_at: null, selected: ["Confirmed"] },
    { login: "alice" }
  );
  const liveSession = {
    ...listedSession("states-live-session", "Header states live agent"),
    capabilities: ["steer", "btw", "aside"],
  };
  await setLiveSessions([liveSession]);
  await createBroadcast({
    body: "Broadcast baseline message for header words check.",
    delivery: "steer",
    session_ids: [liveSession.session_id],
  });

  const drivenCards: string[] = [];
  const alice = await asUser(browser, "alice");
  try {
    // 3. AskCard: INFRA-7472 R2/R3 order + rewrite states + write states across 1440, 1024, 390 px.
    for (const width of WIDTHS) {
      const questionText = `Does the ${width}px header hold still across pending, failed, done, and rewrite states?`;
      const options = [
        { description: "No shift past 1 px.", label: "Holds still" },
        { description: "Needs adjustment.", label: "Shifted" },
      ];
      const createdAsk = await createAsk(issue.key, {
        options,
        question: questionText,
        urgency: "high",
      });

      const page = await alice.newPage();
      try {
        await page.setViewportSize({ height: 900, width });
        await page.goto("/");

        // By the ask's id, which the card keeps when a rewrite replaces its question's words.
        const card = page.locator(`article[data-ask-card="${createdAsk.id}"]`);
        if ((await card.count()) === 0) {
          const rowTrigger = page.getByText(questionText).first();
          await expect(rowTrigger).toBeVisible();
          await rowTrigger.click();
        }
        await expect(card).toBeVisible();

        const header = card.locator(".design-card-header").first();
        const statusPlace = header.locator('[data-place="status"]').first();
        const question = card.getByText(questionText).first();
        const option = card.getByRole("radio", { name: /Holds still/ }).first();
        await expect(option).toBeVisible();
        await option.click();
        const answerButton = card.getByRole("button", { name: /^(?:Answer|Sending)/ }).first();
        await expect(answerButton).toBeVisible();

        // INFRA-7472 R2/R3 visual order check on the AskCard header (negative control 5).
        if (width === 1440) {
          const urgencyPlace = header.locator('[data-place="urgency"]').first();
          const kindPlace = header.locator('[data-place="kind"]').first();
          const recordSubplace = statusPlace.locator('[data-status-subplace="record"]').first();
          const urgencyBox = await readBox(urgencyPlace, "AskCard urgency place");
          const kindBox = await readBox(kindPlace, "AskCard kind place");
          const recordBox = await readBox(recordSubplace, "AskCard status record subplace");
          // Priority/urgency precedes record state (line 1 before line 2, or left of it), and kind sits at line 1 right end.
          expect(
            urgencyBox.y < recordBox.y ||
              (Math.abs(urgencyBox.y - recordBox.y) <= 4 && urgencyBox.x < recordBox.x),
            `AskCard header order: urgency/priority (${JSON.stringify(urgencyBox)}) must precede record state (${JSON.stringify(recordBox)})`
          ).toBe(true);
          expect(
            kindBox.x + kindBox.width >= urgencyBox.x + urgencyBox.width - 1,
            `AskCard header order: kind (${JSON.stringify(kindBox)}) must sit at first line right end`
          ).toBe(true);
        }

        const beforeHeader = await readBox(header, `AskCard ${width}px idle header`);
        const beforeStatus = await readBox(statusPlace, `AskCard ${width}px idle status place`);
        const beforeQuestion = await readBox(question, `AskCard ${width}px idle question`);
        const beforeButton = await readBox(answerButton, `AskCard ${width}px idle Answer button`);

        // Rewrite states: rewriting (held) -> rewrite-failed -> rewriting -> rewritten (negative control 4).
        const brokenRewrite = rewriteText(questionText, [
          { description: "Renamed label breaks kept contract.", label: "Wrong label" },
          options[1],
        ]);
        await setModelRules([rewriteRule(brokenRewrite, { delayMs: REWRITE_HOLD_MS })]);
        await expectRewriteStarted(
          page,
          createdAsk.id,
          () => pressMenuItem(card, "rewrite"),
          `AskCard ${width}px Rewrite`
        );
        const badge = badgeOf(card);
        await expect(badge).toHaveText("Rewriting…", { timeout: 15_000 });
        expectStableHeight(
          beforeStatus,
          await readBox(statusPlace, `AskCard ${width}px rewriting status place`),
          `AskCard ${width}px rewriting status place`
        );
        expectStableHeight(
          beforeHeader,
          await readBox(header, `AskCard ${width}px rewriting header`),
          `AskCard ${width}px rewriting header`
        );
        expectStablePosition(
          beforeQuestion,
          await readBox(question, `AskCard ${width}px rewriting question`),
          `AskCard ${width}px rewriting question`
        );
        expectStablePosition(
          beforeButton,
          await readBox(answerButton, `AskCard ${width}px rewriting Answer button`),
          `AskCard ${width}px rewriting Answer button`
        );

        await expect(badge).toHaveText("Rewrite failed", { timeout: 20_000 });
        expectStableHeight(
          beforeStatus,
          await readBox(statusPlace, `AskCard ${width}px rewrite-failed status place`),
          `AskCard ${width}px rewrite-failed status place`
        );
        expectStablePosition(
          beforeQuestion,
          await readBox(question, `AskCard ${width}px rewrite-failed question`),
          `AskCard ${width}px rewrite-failed question`
        );

        const rewrittenQuestion = `Rewritten ${width}px header stability question?`;
        const validRewrite = await keptRewrite(createdAsk.id, () => rewrittenQuestion);
        await setModelRules([rewriteRule(validRewrite, { delayMs: REWRITE_HOLD_MS })]);
        await expectRewriteStarted(
          page,
          createdAsk.id,
          () => badge.click(),
          `AskCard ${width}px Try again`
        );
        await expect
          .poll(async () => (await askNow(createdAsk.id)).rewrite?.state, {
            message: `AskCard ${width}px: Dispatch applies the retried rewrite`,
            timeout: 20_000,
          })
          .toBe("rewritten");
        await expect(badge).toHaveText("Rewritten", { timeout: 20_000 });
        expectStableHeight(
          beforeStatus,
          await readBox(statusPlace, `AskCard ${width}px rewritten status place`),
          `AskCard ${width}px rewritten status place`
        );
        expectStableHeight(
          beforeHeader,
          await readBox(header, `AskCard ${width}px rewritten header`),
          `AskCard ${width}px rewritten header`
        );

        // Write states: pending (held) -> failed (500) -> done (Retry) (negative control 1).
        const rewrittenText = card.getByText(rewrittenQuestion).first();
        await expect(rewrittenText).toBeVisible();
        const preWriteQuestion = await readBox(
          rewrittenText,
          `AskCard ${width}px pre-write question`
        );
        const preWriteButton = await readBox(
          answerButton,
          `AskCard ${width}px pre-write Answer button`
        );
        const preWriteHeader = await readBox(header, `AskCard ${width}px pre-write header`);

        let releaseWrite: () => void = () => {};
        let holdWrite: () => void = () => {};
        const writeHeld = new Promise<void>((resolve) => {
          holdWrite = resolve;
        });
        let failFirst = true;
        await page.route("**/asks/*/answer", async (route) => {
          if (!failFirst) {
            await route.continue();
            return;
          }
          failFirst = false;
          holdWrite();
          await new Promise<void>((resolveWrite) => {
            releaseWrite = resolveWrite;
          });
          await route.fulfill({
            body: JSON.stringify({ error: "forced test refusal" }),
            contentType: "application/json",
            status: 500,
          });
        });

        // The rewrite draws the options again, so the reader picks one before answering.
        await option.click();
        await expect(answerButton).not.toHaveAttribute("aria-disabled", "true");
        await answerButton.click();
        await writeHeld;
        await expect(answerButton).toHaveAttribute("aria-disabled", "true");
        expectStableHeight(
          preWriteHeader,
          await readBox(header, `AskCard ${width}px pending header`),
          `AskCard ${width}px pending header`
        );
        expectStablePosition(
          preWriteQuestion,
          await readBox(rewrittenText, `AskCard ${width}px pending question`),
          `AskCard ${width}px pending question`
        );
        expectStablePosition(
          preWriteButton,
          await readBox(answerButton, `AskCard ${width}px pending Answer button`),
          `AskCard ${width}px pending Answer button`
        );

        releaseWrite();
        await expect(card.getByRole("alert").first()).toBeVisible();
        expectStableHeight(
          preWriteHeader,
          await readBox(header, `AskCard ${width}px failed header`),
          `AskCard ${width}px failed header`
        );
        expectStablePosition(
          preWriteQuestion,
          await readBox(rewrittenText, `AskCard ${width}px failed question`),
          `AskCard ${width}px failed question`
        );

        const retryButton = card.getByRole("button", { name: /^(?:Retry|Answer)$/ }).first();
        await retryButton.click();
        await expect(card.getByText(/Answered|Holds still/).first()).toBeVisible();
        await expect(card.getByRole("alert")).toHaveCount(0);
        drivenCards.push(
          `DrawnAskHeader@${width}px(rewriting,rewrite-failed,rewritten,pending,failed,done)`
        );
      } finally {
        await page.close();
      }
    }

    // 4. DecisionCard write states (pending, failed, done) across 1440, 1024, 390 px.
    for (const width of WIDTHS) {
      const page = await alice.newPage();
      try {
        await page.setViewportSize({ height: 900, width });
        let releaseKeep: () => void = () => {};
        let failKeep = true;
        await page.route("**/artifacts/*/blocks/*/keep", async (route) => {
          if (!failKeep) {
            await route.continue();
            return;
          }
          failKeep = false;
          await new Promise<void>((resolveKeep) => {
            releaseKeep = resolveKeep;
          });
          await route.fulfill({
            body: JSON.stringify({ error: "forced decision keep refusal" }),
            contentType: "application/json",
            status: 500,
          });
        });

        await page.goto(`/issues/${issue.key}`);
        const decisionCard = page.locator("[data-decision-card]").first();
        await expect(decisionCard).toBeVisible();
        const decisionHeader = decisionCard.locator(".design-card-header").first();
        const decisionHeading = decisionCard.getByRole("heading", { level: 3 }).first();
        const keepButton = decisionCard.getByRole("button", { name: /^Keep$/ }).first();
        await expect(keepButton).toBeVisible();

        const beforeHeader = await readBox(decisionHeader, `DecisionCard ${width}px idle header`);
        const beforeHeading = await readBox(
          decisionHeading,
          `DecisionCard ${width}px idle heading`
        );
        const beforeKeep = await readBox(keepButton, `DecisionCard ${width}px idle Keep button`);
        await keepButton.click();
        await expect(keepButton).toBeDisabled();
        expectStableHeight(
          beforeHeader,
          await readBox(decisionHeader, `DecisionCard ${width}px pending header`),
          `DecisionCard ${width}px pending header`
        );
        expectStablePosition(
          beforeHeading,
          await readBox(decisionHeading, `DecisionCard ${width}px pending heading`),
          `DecisionCard ${width}px pending heading`
        );
        expectStablePosition(
          beforeKeep,
          await readBox(keepButton, `DecisionCard ${width}px pending Keep button`),
          `DecisionCard ${width}px pending Keep button`
        );

        releaseKeep();
        await expect(decisionCard.getByRole("alert").first()).toBeVisible();
        expectStableHeight(
          beforeHeader,
          await readBox(decisionHeader, `DecisionCard ${width}px failed header`),
          `DecisionCard ${width}px failed header`
        );
        expectStablePosition(
          beforeHeading,
          await readBox(decisionHeading, `DecisionCard ${width}px failed heading`),
          `DecisionCard ${width}px failed heading`
        );

        if (width === 390) {
          await keepButton.click();
          await expect(decisionCard.getByRole("alert")).toHaveCount(0);
          drivenCards.push("DecisionCard@390px(pending,failed,done)");
        } else {
          drivenCards.push(`DecisionCard@${width}px(pending,failed)`);
        }
      } finally {
        await page.close();
      }
    }

    // 5. Merge-base header words & fields baseline (negative controls 6, 7, 8).
    const baseline = readHeaderBaseline();
    expect(baseline.entries.length, "header-baseline.json must be non-empty").toBeGreaterThan(0);
    const baselinePage = await alice.newPage();
    try {
      await baselinePage.setViewportSize({ height: 900, width: 1440 });
      const checkedBaseline: string[] = [];
      for (const entry of baseline.entries) {
        const route = entry.route.replaceAll("{issueKey}", issue.key);
        const rootSelector = entry.rootSelector.replaceAll("{issueKey}", issue.key);
        await baselinePage.goto(route);
        const root = baselinePage.locator(rootSelector).first();
        await expect(
          root,
          `Baseline ${entry.id}: seeded root (${rootSelector}) missing on ${route}`
        ).toBeVisible();

        for (const place of entry.requiredPlaces) {
          const placeEl = root.locator(`[data-place="${place}"]`).first();
          await expect(
            placeEl,
            `Baseline ${entry.id}: missing required place "${place}"`
          ).toBeVisible();
          const placeText = ((await placeEl.textContent()) ?? "").trim();
          expect(
            placeText.length,
            `Baseline ${entry.id}: required place "${place}" is empty`
          ).toBeGreaterThan(0);
        }

        for (const item of entry.expectedWords) {
          const expected = item.words.replaceAll("{issueKey}", issue.key);
          const scope =
            item.place === "root" ? root : root.locator(`[data-place="${item.place}"]`).first();
          await expect(
            scope,
            `Baseline ${entry.id} (${item.place}): missing expected words "${expected}"`
          ).toContainText(expected);
        }

        for (const order of entry.orderedFields) {
          const scope =
            order.place === "root" ? root : root.locator(`[data-place="${order.place}"]`).first();
          if (order.selectors !== undefined) {
            for (const selector of order.selectors) {
              await expect(
                scope.locator(selector).first(),
                `Baseline ${entry.id} (${order.place}): missing field selector "${selector}"`
              ).toBeVisible();
            }
          }
          if (order.tokens !== undefined && order.tokens.length >= 2) {
            const text = ((await scope.textContent()) ?? "").replace(/\s+/gu, " ");
            let prev = -1;
            for (const rawToken of order.tokens) {
              const token = rawToken.replaceAll("{issueKey}", issue.key);
              const idx = text.indexOf(token, prev + 1);
              expect(
                idx,
                `Baseline ${entry.id} (${order.place}): field "${token}" missing or out of order in "${text}"`
              ).toBeGreaterThan(prev);
              prev = idx;
            }
          }
        }
        checkedBaseline.push(entry.id);
      }

      console.log(
        `c-states declared=${declared.length} driven=[${drivenCards.join("; ")}] baseline=[${checkedBaseline.join(", ")}]`
      );
    } finally {
      await baselinePage.close();
    }
  } finally {
    await alice.close();
  }
});
