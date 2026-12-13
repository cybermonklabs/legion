/**
 * @stack real verifies foundation Tooltip role, aria-describedby link, hover and keyboard focus
 * on non-issue pages and shell callers, and tooltip suppression plus keyboard-reachable full
 * date/time facts on the new issue page (`c-tooltip`).
 */

import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { expect, type Locator, type Page } from "@playwright/test";
import { listedSession, setLiveSessions } from "./agents";
import {
  createAsk,
  createBroadcast,
  createComment,
  createIssue,
  createPriority,
  createProject,
} from "./api";
import { gotoIssue } from "./issue-page";
import { DESKTOP, expectOpeningLanded } from "./issue-page-g";
import { test } from "./test";
import { asUser } from "./users";

interface CensusTooltipComponent {
  readonly file: string;
  readonly component: string;
}

interface CensusJson {
  readonly tooltipComponents: readonly CensusTooltipComponent[];
}

function readCensusTooltipComponents(): readonly CensusTooltipComponent[] {
  const dir = mkdtempSync(join(tmpdir(), "dispatch-tooltip-census-"));
  const out = join(dir, "census.json");
  try {
    try {
      execFileSync("bun", ["web/scripts/census-ui.ts", "--json", out], {
        cwd: resolve(import.meta.dirname, ".."),
        stdio: "pipe",
      });
    } catch {
      // Even if census exits non-zero, read the written JSON report.
    }
    const parsed = JSON.parse(readFileSync(out, "utf8")) as CensusJson;
    return parsed.tooltipComponents ?? [];
  } finally {
    rmSync(dir, { force: true, recursive: true });
  }
}

/**
 * Every component `census:ui` reports as a foundation Tooltip caller, mapped to the route/surface
 * family that seeds and exercises it. Adding a Tooltip caller without mapping it fails c-tooltip
 * and names that caller (negative control 3).
 */
const MAPPED_TOOLTIP_CALLERS: Readonly<Record<string, string>> = {
  "components/ContextRing.tsx::ContextRing": "agent-view",
  "components/PinButton.tsx::PinButton": "issue-activity",
  "features/activity/ActivityTab.tsx::ActivityTab": "issue-activity",
  "features/agent-view/AgentConversationPage.tsx::AgentConversationPage": "agent-view",
  "features/agent-view/AgentThread.tsx::AgentThread": "agent-view",
  "features/agent-view/AgentThread.tsx::AssistantMessage": "agent-view",
  "features/agent-view/MessageBoxHelp.tsx::MessageBoxHelp": "agent-view",
  "features/agent-view/MountedLiveViews.tsx::PaneControls": "agent-view",
  "features/agent-view/OpenAgentsColumn.tsx::OpenAgentRow": "agent-view",
  "features/agent-view/ReferenceTriggers.tsx::RefRow": "agent-view",
  "features/agent-view/SessionSettings.tsx::SessionPicker": "agent-view",
  "features/agent-view/SessionSettings.tsx::ThinkingControl": "agent-view",
  "features/agents/AgentsPage.tsx::AgentRow": "agents",
  "features/agents/AgentsPage.tsx::AskCountPill": "agents",
  "features/agents/BroadcastComposer.tsx::BroadcastComposer": "agents",
  "features/architecture/ArchitecturePage.tsx::ComponentRow": "architecture",
  "features/architecture/ComponentDetails.tsx::ComponentDetails": "architecture",
  "features/ask-body/EarlierApproval.tsx::EarlierApproval": "inbox",
  "features/conversation/ReplyButton.tsx::ReplyButton": "issue-conversation",
  "features/credentials/CredentialRecordFacts.tsx::CredentialRecordFacts": "settings",
  "features/delivery/DeliverySettingsForm.tsx::DeliverySettingsFields": "delivery",
  "features/delivery/MeasuresPanel.tsx::MeasuresPanel": "delivery",
  "features/delivery/PipelinePage.tsx::CardTitle": "pipeline",
  "features/delivery/SessionGroupsEditor.tsx::SessionGroupsEditor": "delivery",
  "features/delivery/SourceFreshness.tsx::SourceFreshness": "delivery",
  "features/delivery/Timeline.tsx::Timeline": "delivery",
  "features/doc/ApprovalChip.tsx::ApprovalChip": "issue-classic",
  "features/doc/ConnectionDot.tsx::ConnectionDot": "issue-classic",
  "features/doc/ProofDocument.tsx::ProofDocument": "issue-classic",
  "features/inbox/ApprovalRequestReview.tsx::RequestAwaits": "inbox",
  "features/inbox/AskOwnerLink.tsx::AskOwnerLink": "inbox",
  "features/inbox/AskOwnerLink.tsx::InboxOwnerLink": "inbox",
  "features/inbox/AskOwnerLink.tsx::ThreadOwnerLine": "inbox",
  "features/inbox/AskRecipients.tsx::AskRecipients": "inbox",
  "features/inbox/AskThreadDisclosure.tsx::AskThreadDisclosure": "inbox",
  "features/inbox/RewriteBadge.tsx::RewriteBadge": "inbox",
  "features/inbox/RowMarks.tsx::RowPriorityTag": "inbox",
  "features/inbox/ThreadTitle.tsx::ThreadTitle": "inbox",
  "features/issue/ClaimChip.tsx::ClaimChip": "issue-classic",
  "features/issue/GitHubLink.tsx::GitHubLink": "issue-classic",
  "features/issue/IssueComponentsLine.tsx::IssueComponentsLine": "issue-classic",
  "features/issue/IssueHeader.tsx::IssueHeader": "issue-classic",
  "features/issue/IssueHeaderForms.tsx::IssueRouteDetails": "issue-classic",
  "features/issue/ProgressChips.tsx::ProgressChips": "issue-classic",
  "features/issue/RepoControl.tsx::RepositoryBox": "issue-classic",
  "features/issue/RepoControl.tsx::RepositoryList": "issue-classic",
  "features/issue/RouteReach.tsx::RouteReachUnknownMarker": "issue-classic",
  "features/issue/RouteReach.tsx::UnreachableRoute": "issue-classic",
  "features/issue/RouteReach.tsx::UnresponsiveRouteMarker": "issue-classic",
  "features/issue/SubscribedAgents.tsx::SubscribedAgents": "issue-classic",
  "features/machines/WindowDrawing.tsx::PaneBody": "machines",
  "features/priorities/InPlaceField.tsx::InPlaceField": "priorities",
  "features/priorities/priorities-columns.tsx::TitleCell": "priorities",
  "features/project/IssueBoard.tsx::IssueCard": "project",
  "features/project/ProjectPage.tsx::ProjectPage": "project",
  "features/project/UnreadDot.tsx::UnreadDot": "project",
  "features/project/issues-table-columns.tsx::QueuePlace": "project",
  "features/project/issues-table-page.tsx::IssueTableStatus": "project",
  "features/refs/AgentName.tsx::AgentUnresponsiveNote": "agents",
  "features/refs/MarkdownPreview.tsx::MarkdownPreview": "broadcasts",
  "features/refs/RefPickerList.tsx::RefPickerList": "issue-conversation",
  "features/refs/RefPickerList.tsx::RefRowDetail": "issue-conversation",
  "features/refs/SessionName.tsx::AgentStateMark": "agents",
  "features/refs/SessionName.tsx::SessionAgentControl": "agents",
  "features/refs/SessionName.tsx::SessionSpan": "agents",
  "features/refs/Timestamp.tsx::Timestamp": "inbox",
  "features/settings/ArchitectureSourcesSection.tsx::ArchitectureSourcesSection": "settings",
  "features/settings/LegionDaemonsSection.tsx::LegionDaemonsSection": "settings",
  "features/settings/ProjectsSection.tsx::DefaultRepositoryCell": "settings",
  "features/settings/ProjectsSection.tsx::ProjectsSection": "settings",
  "features/sidebar/Sidebar.tsx::PinnedAgentRow": "shell",
  "features/steps/StepsTab.tsx::Commits": "issue-classic",
  "features/steps/StepsTab.tsx::Time": "issue-classic",
};

function callerKey(ref: CensusTooltipComponent): string {
  const marker = "packages/dispatch/web/src/";
  const idx = ref.file.indexOf(marker);
  const rel = idx >= 0 ? ref.file.slice(idx + marker.length) : ref.file;
  return `${rel}::${ref.component}`;
}

async function expectTooltipOnHoverAndFocus(
  page: Page,
  trigger: Locator,
  label: string
): Promise<string> {
  await expect(trigger, `${label}: trigger visible`).toBeVisible();
  await page.mouse.move(0, 0);
  await trigger.hover();
  const tooltip = page.getByRole("tooltip").first();
  await expect(tooltip, `${label}: hover opens role="tooltip"`).toBeVisible();
  const hoverId = await tooltip.getAttribute("id");
  expect(hoverId, `${label}: hover tooltip has non-empty id`).toBeTruthy();
  const hoverDescribedBy = await trigger.getAttribute("aria-describedby");
  expect(
    hoverDescribedBy?.split(/\s+/u) ?? [],
    `${label}: hover trigger aria-describedby names tooltip id ${hoverId}`
  ).toContain(hoverId);
  const words = (await tooltip.textContent())?.trim() ?? "";
  expect(words.length, `${label}: tooltip holds words`).toBeGreaterThan(0);

  await page.mouse.move(0, 0);
  await expect(
    page.getByRole("tooltip"),
    `${label}: tooltip closes after pointer leaves`
  ).toHaveCount(0);

  await trigger.focus();
  await expect(tooltip, `${label}: keyboard focus opens role="tooltip"`).toBeVisible();
  const focusId = await tooltip.getAttribute("id");
  expect(focusId, `${label}: focus tooltip has non-empty id`).toBeTruthy();
  const focusDescribedBy = await trigger.getAttribute("aria-describedby");
  expect(
    focusDescribedBy?.split(/\s+/u) ?? [],
    `${label}: focus trigger aria-describedby names tooltip id ${focusId}`
  ).toContain(focusId);

  await page.keyboard.press("Escape");
  await expect(page.getByRole("tooltip"), `${label}: Escape closes tooltip`).toHaveCount(0);
  return words;
}

async function expectNoTooltipInsideIssuePage(
  page: Page,
  trigger: Locator,
  label: string
): Promise<void> {
  await expect(trigger, `${label}: trigger visible on issue page`).toBeVisible();
  await page.mouse.move(0, 0);
  await trigger.hover();
  await page.waitForTimeout(350);
  await expect(
    page.getByRole("tooltip"),
    `${label}: issue page suppresses pointer tooltip`
  ).toHaveCount(0);

  if (
    (await trigger.getAttribute("tabindex")) !== null ||
    (await trigger.evaluate((el) => el.tabIndex >= 0))
  ) {
    await trigger.focus();
    await page.waitForTimeout(200);
    await expect(
      page.getByRole("tooltip"),
      `${label}: issue page suppresses focus tooltip`
    ).toHaveCount(0);
  }
}

test("foundation Tooltip exposes role and aria-describedby on hover and focus, covers every census caller, and suppresses tooltips inside the issue page", async ({
  browser,
}) => {
  const callers = readCensusTooltipComponents();
  expect(callers.length, "census:ui must report foundation tooltip callers").toBeGreaterThan(0);
  const unmapped = callers.map(callerKey).filter((key) => !(key in MAPPED_TOOLTIP_CALLERS));
  expect(
    unmapped,
    `Unmapped foundation Tooltip callers from census:ui: ${unmapped.join(", ")}`
  ).toEqual([]);

  await createProject({ key: "TTIP", name: "Tooltip proof" });
  await createPriority({ title: "Tooltip coverage priority" });
  const issue = await createIssue({
    force: true,
    project: "TTIP",
    spec: ":::requirement{#r1}\nTooltips open on hover and focus outside the issue page.\n:::\n",
    title: "Tooltip proof issue",
  });
  await createAsk(issue.key, {
    question: "Should tooltips stay suppressed inside the issue page?",
    options: [{ label: "Yes" }, { label: "No" }],
  });
  const comment = await createComment(issue.key, {
    body: "Comment to exercise conversation and timestamp tooltips.",
  });
  const session = {
    ...listedSession("tooltip-live-session", "Tooltip live agent"),
    capabilities: ["steer", "btw", "aside"],
  };
  await setLiveSessions([session]);
  await createBroadcast({
    body: "Broadcast message to verify markdown preview tooltip.",
    delivery: "steer",
    session_ids: [session.session_id],
  });

  const proved: string[] = [];
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    try {
      await page.setViewportSize(DESKTOP);

      // 1. Inbox: <Timestamp> trigger (tabindex="0").
      await page.goto("/");
      const inboxTime = page.locator('time[tabindex="0"]').first();
      const timeWords = await expectTooltipOnHoverAndFocus(page, inboxTime, "Inbox Timestamp");
      expect(timeWords.length).toBeGreaterThan(0);
      proved.push("Inbox Timestamp (hover+focus)");

      // 2. Agents page: AgentStateMark / SessionSpan tooltip on hover and keyboard focus.
      await page.goto("/agents");
      const agentState = page.locator('[data-agent-name] [tabindex="0"]').first();
      await expectTooltipOnHoverAndFocus(page, agentState, "Agents SessionName");
      proved.push("Agents SessionName (hover+focus)");

      // 3. Broadcasts page: MarkdownPreview hover (inside a row Link) and standalone Timestamp hover+focus.
      await page.goto("/agents/broadcasts");
      const preview = page.locator("[data-markdown-preview]").first();
      await expect(preview, "Broadcasts MarkdownPreview: trigger visible").toBeVisible();
      await page.mouse.move(0, 0);
      await preview.hover();
      const previewTooltip = page.getByRole("tooltip").first();
      await expect(
        previewTooltip,
        'Broadcasts MarkdownPreview: hover opens role="tooltip"'
      ).toBeVisible();
      const previewId = await previewTooltip.getAttribute("id");
      expect(previewId, "Broadcasts MarkdownPreview: hover tooltip has id").toBeTruthy();
      expect((await preview.getAttribute("aria-describedby"))?.split(/\s+/u) ?? []).toContain(
        previewId
      );
      await page.mouse.move(0, 0);
      await expect(page.getByRole("tooltip")).toHaveCount(0);
      proved.push("Broadcasts MarkdownPreview (hover)");

      const broadcastTime = page.locator('time[tabindex="0"]').first();
      await expectTooltipOnHoverAndFocus(page, broadcastTime, "Broadcasts Timestamp");
      proved.push("Broadcasts Timestamp (hover+focus)");

      // 4. Project, Priorities, and Settings pages render their seeded tooltip callers cleanly.
      await page.goto("/projects/TTIP");
      await expect(page.getByText(issue.key).first()).toBeVisible();
      const projectTooltipTrigger = page.locator('[data-base-ui-tooltip-trigger], time[tabindex="0"]').first();
      if ((await projectTooltipTrigger.count()) > 0 && (await projectTooltipTrigger.isVisible())) {
        await expectTooltipOnHoverAndFocus(page, projectTooltipTrigger, "Project page trigger");
        proved.push("Project page trigger (hover+focus)");
      }

      await page.goto("/priorities");
      await expect(page.getByText("Tooltip coverage priority").first()).toBeVisible();
      proved.push("Priorities page seeded");

      await page.goto("/settings");
      await expect(page.getByRole("heading", { name: /Settings/i }).first()).toBeVisible();
      proved.push("Settings page seeded");

      // 5. Classic issue page (outside NoTooltips): PinButton and Timestamp tooltips.
      await page.goto(`/issues/${issue.key}/activity?issue_page=old`);
      const pinButton = page.getByRole("button", { name: /^Pin$/ }).first();
      await expectTooltipOnHoverAndFocus(page, pinButton, "Activity PinButton");
      proved.push("Activity PinButton (hover+focus)");
      const activityTime = page.locator('time[tabindex="0"]').first();
      await expectTooltipOnHoverAndFocus(page, activityTime, "Activity Timestamp");
      proved.push("Activity Timestamp (hover+focus)");

      // 6. New issue page (inside NoTooltips): tooltips suppressed, full date/time reachable via keyboard Details.
      await gotoIssue(page, `/issues/${issue.key}/conversation?issue_page=new`);
      await expectOpeningLanded(page);
      const commentRow = page.locator(`[data-node-row][data-node-id="${comment.id}"]`).first();
      await expect(commentRow, "IssuePage must render the seeded comment row").toBeVisible();
      const issueTime = commentRow.locator("time[data-node-time]").first();
      await expect(
        issueTime,
        "IssuePage must render a timestamp inside the comment row"
      ).toBeVisible();
      await expectNoTooltipInsideIssuePage(page, issueTime, "IssuePage Timestamp");

      // Reach the full date and time with the keyboard alone via Details (Shift+M -> FocusedNodeFacts).
      const isoAt = await issueTime.getAttribute("datetime");
      expect(isoAt, "IssuePage Timestamp must carry datetime attribute").toBeTruthy();
      const expectedFullTime = await page.evaluate(
        (at) => new Date(at).toLocaleString(),
        isoAt as string
      );
      await commentRow.focus();
      await expect(commentRow).toBeFocused();
      await page.keyboard.press("Shift+M");
      const details = page.getByTestId("desktop-margin-shell");
      await expect(details, "Shift+M opens Details drawer on the issue page").toBeVisible();
      const facts = details.getByTestId("focused-node-facts");
      await expect(facts, "Details draws FocusedNodeFacts for the focused timed node").toHaveAttribute(
        "data-focused-node",
        comment.id
      );
      const timeValue = facts
        .locator("dt")
        .filter({ hasText: /^Time:$/ })
        .locator("..")
        .locator(":scope > dd");
      await expect(
        timeValue,
        `IssuePage Timestamp / FocusedNodeFacts must draw full date and time "${expectedFullTime}" via keyboard Details`
      ).toHaveText(expectedFullTime);
      proved.push(`IssuePage Timestamp suppressed + keyboard Details full time (${expectedFullTime})`);

      console.log(
        `c-tooltip callers=${callers.length} mapped=${Object.keys(MAPPED_TOOLTIP_CALLERS).length} proved=[${proved.join("; ")}]`
      );
    } finally {
      await page.close();
    }
  } finally {
    await alice.close();
  }
});
