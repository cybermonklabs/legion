import { afterEach, beforeAll, beforeEach, expect, type Mock, mock, spyOn, test } from "bun:test";
import type { ArtifactRebuildReport } from "@legion/contracts";
import { type QueryKey, queryOptions, useQuery } from "@tanstack/react-query";
import {
  act,
  type BoundFunctions,
  // biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for a blur while the window has no focus, which user-event has no form for
  fireEvent,
  type queries,
  type RenderResult,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { graphNode } from "../../__tests__/graph-fixture";
import { heldNotDisabled } from "../../__tests__/held-press";
import { COMPOSING, pressInputMethodKey } from "../../__tests__/input-method-keys";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { panelOf, pickNamed, valuedRows } from "../../__tests__/list-picks";
import { artifact as specDocument } from "../../__tests__/proof-document";
import { statesOf } from "../../__tests__/registry-states";
import {
  answerArtifactReviews,
  answerAskAnswers,
  answerIssueComments,
  answerIssuePatches,
} from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import type {
  Actor,
  AnswerAskInput,
  ArchitectureSource,
  Artifact,
  ArtifactReview,
  Ask,
  AskRead,
  ClaimHolderLiveness,
  Comment,
  Issue,
  IssueClaim,
  IssueComponents,
  IssueDetails,
  UserIssueState,
} from "../../api/types";
import { CopyButton } from "../../components/CopyButton";
import { withoutEllipsis } from "../../components/tooltips";
import {
  pageFailedText,
  pageHairBorder,
  pageHeaderControl,
  pagePaperBg,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  borderDefault,
  focusVisibleRing,
  inputClasses,
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
} from "../../theme/shell-classes";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { ApprovalChip } from "../doc/ApprovalChip";
import { liveTextQueryOptions } from "../doc/ProofDocument";
import { AskCard } from "../inbox/AskCard";
import { UnsentReply } from "../inbox/AskThread";
import { ApprovalSteps } from "../issue/ApprovalSteps";
import { AssigneeControl } from "../issue/AssigneeControl";
import { ClaimChip } from "../issue/ClaimChip";
import type { StepEntry } from "../issue/gated-steps";
import { IssueComponentsLine } from "../issue/IssueComponentsLine";
import { IssueLabels } from "../issue/IssueLabels";
import { issuePriority } from "../issue/issue-priority";
import { PriorityEditor } from "../issue/PriorityControl";
import { RepoControl } from "../issue/RepoControl";
import { UnreachableRouteMarker, UnresponsiveRouteMarker } from "../issue/RouteReach";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import { issue as marginIssue } from "../margin/margin-fixture";
import { IssuePriorityLine } from "../priorities/IssuePriorityLine";
import { AgentName, useAgentText } from "../refs/AgentName";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { mentionOptions } from "../refs/party-options";
import { Timestamp } from "../refs/Timestamp";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useDialog } from "../shell/useDialog";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import { FormActions, type IssueField, IssueFieldForms } from "./IssueFieldForms";
import { AUTHOR_TEXT_ATTRIBUTE, PAGE_CHROME_ATTRIBUTE } from "./page-structure";
import { ANSWER_LINES, AUTHOR_KIND_WORDS, CONTROL_LABELS } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import {
  architecture,
  CLAIMED_AT,
  classOf,
  doc,
  draw,
  FOCUS_VARIANTS,
  GONE_SESSION,
  heldRead,
  holdsItsLine,
  idlePriorityWrite,
  LIVE_SESSION,
  listed,
  minutesFromNow,
  offPageColours,
  openAsk,
  priorities,
  proofDocument,
  SPEC_ID,
  STALLED_SESSION,
  type Surface,
  settleReads,
  specRequest,
  splitToken,
  threadOf,
  tokens,
  type UncarriedApproval,
  undraw,
  VERIFICATION_ID,
} from "./shared-controls-fixture";
import { useIssueHeaderWrites } from "./useIssueHeaderWrites";

beforeAll(warmMarkdownRenderer);

function specEntry(approval?: UncarriedApproval): StepEntry {
  return { document: doc(SPEC_ID, "spec.md", approval), label: "Spec", step: "spec" };
}

function verificationEntry(approval?: UncarriedApproval): StepEntry {
  return {
    document: doc(VERIFICATION_ID, "verification.md", approval),
    label: "Verification",
    step: "criteria",
  };
}

const NAMELESS_SESSION = "0123456789abcdef";

const source: ArchitectureSource = {
  branch: "main",
  components: 1,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  enabled: true,
  last_commit: "3be61df5be90",
  last_error: null,
  last_sync_at: "2026-09-17T00:00:00Z",
  project: "CORE",
  repo: "legion/legion",
};

interface Stubs {
  readonly getArchitecture: Mock<typeof api.getArchitecture>;
  readonly getArtifact: Mock<typeof api.getArtifact>;
  readonly getArtifactBlocks: Mock<typeof api.getArtifactBlocks>;
  readonly getArtifactText: Mock<typeof api.getArtifactText>;
  readonly getArtifactTextWithBlocks: Mock<typeof api.getArtifactTextWithBlocks>;
  readonly getDocumentRead: Mock<typeof api.getDocumentRead>;
  readonly getIssueDecisions: Mock<typeof api.getIssueDecisions>;
  readonly getIssueSubscribers: Mock<typeof api.getIssueSubscribers>;
  readonly getReferences: Mock<typeof api.getReferences>;
  readonly listAgents: Mock<typeof api.listAgents>;
  readonly listAgentStates: Mock<typeof api.listAgentStates>;
  readonly listIssueAsks: Mock<typeof api.listIssueAsks>;
  readonly listPriorities: Mock<typeof api.listPriorities>;
  readonly listProjectArchitectureSources: Mock<typeof api.listProjectArchitectureSources>;
  readonly listProjects: Mock<typeof api.listProjects>;
  readonly listUsers: Mock<typeof api.listUsers>;
  readonly putDocumentRead: Mock<typeof api.putDocumentRead>;
  readonly whoAmI: Mock<typeof api.whoAmI>;
}

let stubs: Stubs;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  const registry = [
    listed(LIVE_SESSION, "Implementer"),
    listed(STALLED_SESSION, "Reviewer", "unresponsive"),
  ];
  stubs = {
    getArchitecture: spyOn(api, "getArchitecture").mockResolvedValue(architecture),
    getArtifact: spyOn(api, "getArtifact").mockResolvedValue(specDocument),
    getArtifactBlocks: spyOn(api, "getArtifactBlocks").mockResolvedValue([
      {
        from: 0,
        id: "block-1",
        references: { asks: 1, comments: 1 },
        to: 17,
        token: "sha256:block-1",
        type: "paragraph",
      },
    ]),
    getArtifactText: spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "The live document",
      token: "sha256:spec-text",
      version: null,
      unsettled: true,
    }),
    getArtifactTextWithBlocks: spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue({
      blocks: [],
      markdown: "The live document",
      token: "sha256:spec-text",
      version: null,
    } as never),
    getDocumentRead: spyOn(api, "getDocumentRead").mockImplementation(async (id) => ({
      artifact_id: id,
      read_at: null,
      version: null,
    })),
    getIssueDecisions: spyOn(api, "getIssueDecisions").mockResolvedValue({
      decisions: [],
      document: null,
      entries: [],
      open_questions: [],
    }),
    getIssueSubscribers: spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    getReferences: spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: "ask-1", kind: "ask" }),
    }),
    listAgents: spyOn(api, "listAgents").mockResolvedValue(registry),
    listAgentStates: spyOn(api, "listAgentStates").mockImplementation(statesOf(registry)),
    listIssueAsks: spyOn(api, "listIssueAsks").mockResolvedValue([]),
    listPriorities: spyOn(api, "listPriorities").mockResolvedValue(priorities),
    listProjectArchitectureSources: spyOn(api, "listProjectArchitectureSources").mockResolvedValue([
      source,
    ]),
    listProjects: spyOn(api, "listProjects").mockResolvedValue([]),
    listUsers: spyOn(api, "listUsers").mockResolvedValue([
      { login: "alice@example.com" },
      { login: "bob@example.com" },
    ]),
    putDocumentRead: spyOn(api, "putDocumentRead").mockImplementation(async (id, version) => ({
      artifact_id: id,
      read_at: "2026-09-09T00:00:00Z",
      version,
    })),
    whoAmI: spyOn(api, "whoAmI").mockResolvedValue({
      event_head: "0",
      kind: "user",
      login: "alice",
    }),
  };
});

afterEach(() => {
  for (const stub of Object.values(stubs)) stub.mockRestore();
});

async function markupOf(node: ReactNode, surface: Surface): Promise<string> {
  const view = draw(node, surface);
  try {
    await settleReads();
    return view.container.innerHTML.replace(/_r_[0-9a-v]+_/g, "_r_id_");
  } finally {
    undraw(view);
  }
}

function caseOf(view: RenderResult, name: string): HTMLElement {
  const found = view.container.querySelector<HTMLElement>(`[data-case="${name}"]`);
  if (found === null) throw new Error(`no case ${name}`);
  return found;
}

function parentOf(element: Element): HTMLElement {
  const parent = element.parentElement;
  if (parent === null) throw new Error("the element has no parent");
  return parent;
}

function sessionClaim(sessionId: string): IssueClaim {
  return { actor: { id: sessionId, kind: "session" }, at: CLAIMED_AT };
}

function waitingLiveness(): ClaimHolderLiveness {
  return {
    holder_state: "unresponsive",
    last_seen: minutesFromNow(-10),
    takeable_at: minutesFromNow(20),
  };
}

function explicitComponents(ids: string[]): IssueComponents {
  return { ids, inherited_from: null, mode: "explicit", reason: null, unknown: [] };
}

function componentsIssue(components: IssueComponents, key = "CORE-1") {
  return { components, key, project: "CORE", status: "todo", title: "Ship" };
}

test("an approval entry links its document at the version the request asks about", () => {
  const entries = [
    specEntry({ latest_version: 2, state: "awaiting", waiting_on: "human" }),
    verificationEntry({
      by: { id: "bob", kind: "user" },
      latest_version: 4,
      reason: "The checks name no command.",
      state: "changes_requested",
      version: 4,
    }),
  ];
  const details = draw(
    <ApprovalSteps
      entries={entries}
      primaryArtifactId={SPEC_ID}
      versions={{ asks: [specRequest], issueKey: "CORE-1" }}
    />,
    "inside"
  );
  try {
    const scope = within(details.container);
    expect(scope.getByRole("link", { name: "spec.md, version 1" }).getAttribute("href")).toBe(
      "/issues/CORE-1/artifacts/spec-md?v=1"
    );
    expect(
      scope.getByRole("link", { name: "verification.md, version 4" }).getAttribute("href")
    ).toBe("/issues/CORE-1/artifacts/verification-md?v=4");
    expect(scope.getByRole("list", { name: "Approvals" }).dataset.testid).toBe(
      "issue-approval-steps"
    );
    const [spec] = within(scope.getByRole("list", { name: "Approvals" })).getAllByRole("listitem");
    expect(spec.dataset.approvalStep).toBe("spec");
    expect(within(spec).getByRole("button", { name: "Approve" })).toBeInTheDocument();
    expect(within(spec).getByRole("button", { name: "Request changes" })).toBeInTheDocument();
    expect(
      details.container.querySelector('[data-approval-step-reason="criteria"]')?.textContent
    ).toContain("The checks name no command.");
  } finally {
    undraw(details);
  }

  const header = draw(
    <ApprovalSteps
      actions={false}
      entries={entries}
      primaryArtifactId={SPEC_ID}
      reasons={false}
      size="compact"
      testId="issue-header-approval-steps"
    />,
    "inside"
  );
  try {
    const scope = within(header.container);
    expect(scope.getByRole("list", { name: "Approvals" }).dataset.testid).toBe(
      "issue-header-approval-steps"
    );
    expect(scope.queryByTestId("issue-approval-steps")).toBeNull();
    expect(scope.getByRole("button", { name: "Awaiting approval" })).toBeInTheDocument();
    expect(scope.getByRole("button", { name: "Changes requested" })).toBeInTheDocument();
    expect(scope.queryAllByRole("link")).toHaveLength(0);
    expect(scope.queryByRole("button", { name: /^Approve( v\d+)?$/ })).toBeNull();
    expect(scope.queryByRole("button", { name: "Request changes" })).toBeNull();
    expect(header.container.querySelector("[data-approval-step-reason]")).toBeNull();
  } finally {
    undraw(header);
  }
});

test("an approval entry links a stale document at the version the review approved", () => {
  const entries = [
    specEntry({ latest_version: 2, state: "awaiting", waiting_on: "human" }),
    verificationEntry({ latest_version: 3, state: "stale", version: 2 }),
  ];
  const details = draw(
    <ApprovalSteps
      entries={entries}
      primaryArtifactId={SPEC_ID}
      versions={{ asks: [specRequest], issueKey: "CORE-1" }}
    />,
    "inside"
  );
  try {
    expect(
      within(details.container)
        .getByRole("link", { name: "verification.md, version 2" })
        .getAttribute("href")
    ).toBe("/issues/CORE-1/artifacts/verification-md?v=2");
  } finally {
    undraw(details);
  }

  const header = draw(
    <ApprovalSteps
      actions={false}
      entries={entries}
      primaryArtifactId={SPEC_ID}
      reasons={false}
      size="compact"
      testId="issue-header-approval-steps"
    />,
    "inside"
  );
  try {
    const scope = within(header.container);
    expect(
      scope.getByRole("button", { name: `Approved v2 · ${CONTROL_LABELS.approval_latest} v3` })
    ).toBeInTheDocument();
    expect(scope.queryAllByRole("link")).toHaveLength(0);
  } finally {
    undraw(header);
  }
});

test("outside NoTooltips inRow, author, versions and exact change nothing", async () => {
  const waiting = waitingLiveness();
  const throughAgent: Actor = { act: { session: LIVE_SESSION }, id: "alice", kind: "user" };
  const steps = () => [specEntry({ latest_version: 2, state: "awaiting", waiting_on: "human" })];
  const pairs: readonly (readonly [string, () => ReactNode, () => ReactNode])[] = [
    [
      "ClaimChip inRow",
      () => <ClaimChip claim={sessionClaim(LIVE_SESSION)} />,
      () => <ClaimChip claim={sessionClaim(LIVE_SESSION)} inRow />,
    ],
    [
      "ClaimChip author, a session nothing names",
      () => <ClaimChip claim={sessionClaim(NAMELESS_SESSION)} />,
      () => <ClaimChip author claim={sessionClaim(NAMELESS_SESSION)} />,
    ],
    [
      "ClaimChip author, an act made through an agent",
      () => <ClaimChip claim={{ actor: throughAgent, at: CLAIMED_AT }} />,
      () => <ClaimChip author claim={{ actor: throughAgent, at: CLAIMED_AT }} />,
    ],
    [
      "ClaimChip inRow and author, waiting to come free",
      () => <ClaimChip claim={sessionClaim(STALLED_SESSION)} liveness={waiting} />,
      () => <ClaimChip author claim={sessionClaim(STALLED_SESSION)} inRow liveness={waiting} />,
    ],
    [
      "RepoControl inRow, no repository",
      () => <RepoControl issueKey="CORE-1" project="CORE" repo={null} resolvedRepo={null} />,
      () => <RepoControl inRow issueKey="CORE-1" project="CORE" repo={null} resolvedRepo={null} />,
    ],
    [
      "RepoControl inRow, an inherited repository",
      () => <RepoControl issueKey="CORE-1" project="CORE" repo={null} resolvedRepo="acme/web" />,
      () => (
        <RepoControl inRow issueKey="CORE-1" project="CORE" repo={null} resolvedRepo="acme/web" />
      ),
    ],
    [
      "IssueComponentsLine inRow",
      () => (
        <IssueComponentsLine issue={componentsIssue(explicitComponents(["dispatch-server"]))} />
      ),
      () => (
        <IssueComponentsLine
          inRow
          issue={componentsIssue(explicitComponents(["dispatch-server"]))}
        />
      ),
    ],
    [
      "IssuePriorityLine inRow, advancing none",
      () => (
        <IssuePriorityLine
          disabled={false}
          issue={{ advances: [], advances_revision: 1, key: "CORE-1" }}
        />
      ),
      () => (
        <IssuePriorityLine
          disabled={false}
          inRow
          issue={{ advances: [], advances_revision: 1, key: "CORE-1" }}
        />
      ),
    ],
    [
      "IssuePriorityLine inRow, advancing one",
      () => (
        <IssuePriorityLine
          disabled={false}
          issue={{
            advances: [{ id: "rocq-lean", inherited: false }],
            advances_revision: 1,
            key: "CORE-1",
          }}
        />
      ),
      () => (
        <IssuePriorityLine
          disabled={false}
          inRow
          issue={{
            advances: [{ id: "rocq-lean", inherited: false }],
            advances_revision: 1,
            key: "CORE-1",
          }}
        />
      ),
    ],
    [
      "AgentName author, a session's actor",
      () => <AgentName actor={{ id: NAMELESS_SESSION, kind: "session" }} />,
      () => <AgentName actor={{ id: NAMELESS_SESSION, kind: "session" }} author />,
    ],
    [
      "AgentName author, a session's id",
      () => <AgentName sessionId={NAMELESS_SESSION} storedTitle={undefined} />,
      () => <AgentName author sessionId={NAMELESS_SESSION} storedTitle={undefined} />,
    ],
    [
      "AgentName author, an act made through an agent",
      () => <AgentName actor={throughAgent} />,
      () => <AgentName actor={throughAgent} author />,
    ],
    [
      "ApprovalSteps versions",
      () => <ApprovalSteps entries={steps()} primaryArtifactId={SPEC_ID} />,
      () => (
        <ApprovalSteps
          entries={steps()}
          primaryArtifactId={SPEC_ID}
          versions={{ asks: [specRequest], issueKey: "CORE-1" }}
        />
      ),
    ],
    [
      "Timestamp exact",
      () => <Timestamp at={CLAIMED_AT} />,
      () => <Timestamp at={CLAIMED_AT} exact />,
    ],
  ];

  const changedOutside: { name: string; plain: string; given: string }[] = [];
  const sameInside: string[] = [];
  for (const [name, plain, given] of pairs) {
    const plainOutside = await markupOf(plain(), "outside");
    const givenOutside = await markupOf(given(), "outside");
    if (givenOutside !== plainOutside) {
      changedOutside.push({ given: givenOutside, name, plain: plainOutside });
    }
    if ((await markupOf(given(), "inside")) === (await markupOf(plain(), "inside"))) {
      sameInside.push(name);
    }
  }
  expect(changedOutside).toEqual([]);
  expect(sameInside).toEqual([
    "ClaimChip author, a session nothing names",
    "AgentName author, a session's actor",
    "AgentName author, a session's id",
  ]);
});

test("the header variant draws the person and the priority bars on the trigger of the same list", async () => {
  const expectHeaderWrapper = (wrapper: HTMLElement) => {
    expect(classOf(wrapper)).toContain("min-h-6");
    expect(classOf(wrapper).filter((token) => token.startsWith("md:min-h-"))).toEqual([]);
  };
  const user = userEvent.setup();
  const offered = async (trigger: HTMLElement, count: number) => {
    await user.click(trigger);
    const list = within(panelOf(trigger)).getByRole("listbox");
    await waitFor(() => expect(within(list).getAllByRole("option")).toHaveLength(count));
    const offers = valuedRows(list);
    await user.keyboard("{Escape}");
    return offers;
  };

  for (const level of [0, 1, 2, 3, null] as const) {
    const header = draw(
      <PriorityEditor
        issueKey="CORE-1"
        variant="header"
        write={{ ...idlePriorityWrite, shown: issuePriority({ priority: level }) }}
      />,
      "inside"
    );
    const badge = draw(
      <PriorityEditor
        issueKey="CORE-1"
        write={{ ...idlePriorityWrite, shown: issuePriority({ priority: level }) }}
      />,
      "inside"
    );
    try {
      const trigger = within(header.container).getByRole("button", {
        name: pickNamed("Priority of CORE-1"),
      });
      const wrapper = parentOf(trigger);
      expect(wrapper.querySelectorAll("rect")).toHaveLength(3);
      expect(wrapper.querySelectorAll("rect[class~='fill-page-ink']")).toHaveLength(
        level === null ? 0 : 3 - level
      );
      const label = level === null ? PROPERTY_LABELS.priority : `P${level}`;
      expect(trigger.querySelector(":scope > span > span")?.textContent).toBe(label);
      const badgeTrigger = within(badge.container).getByRole("button", {
        name: pickNamed("Priority of CORE-1"),
      });
      expect(trigger).toHaveAccessibleName(`Priority of CORE-1 ${label}`);
      expect(badgeTrigger).toHaveAccessibleName(`Priority of CORE-1 ${label}`);
      expect(await offered(trigger, 5)).toEqual(await offered(badgeTrigger, 5));
      expectHeaderWrapper(wrapper);
    } finally {
      undraw(header);
      undraw(badge);
    }
  }

  for (const assignee of ["alice@example.com", null]) {
    const header = draw(
      <AssigneeControl assignee={assignee} issueKey="CORE-1" variant="header" />,
      "inside"
    );
    const badge = draw(<AssigneeControl assignee={assignee} issueKey="CORE-1" />, "inside");
    try {
      const select = within(header.container).getByRole("button", {
        name: pickNamed("Assignee of CORE-1"),
      });
      const badgeSelect = within(badge.container).getByRole("button", {
        name: pickNamed("Assignee of CORE-1"),
      });
      expect(await offered(select, 3)).toEqual(await offered(badgeSelect, 3));
      const wrapper = parentOf(select);
      const shown = select.querySelector(":scope > span > span");
      if (assignee === null) {
        expect(shown?.textContent).toBe(CONTROL_LABELS.unassigned);
        expect(wrapper.querySelector("[data-initial]")).toBeNull();
      } else {
        expect(shown?.textContent).toBe(assignee);
        expect(wrapper.querySelector("[data-initial]")?.getAttribute("data-initial")).toBe("A");
      }
      expectHeaderWrapper(wrapper);
    } finally {
      undraw(header);
      undraw(badge);
    }
  }
});

test("the compact size draws the chip and both actions at the header's size, with Approve in the ink", () => {
  for (const surface of ["inside", "outside"] as const) {
    const view = draw(
      <ApprovalSteps
        entries={[specEntry({ latest_version: 1, state: "awaiting", waiting_on: "human" })]}
        primaryArtifactId={SPEC_ID}
        reasons={false}
        size="compact"
      />,
      surface
    );
    try {
      const scope = within(view.container);
      const approve = classOf(scope.getByRole("button", { name: "Approve" }));
      expect(approve).toContain("min-h-6");
      expect(approve).toContain("bg-page-ink");
      expect(approve).not.toContain("bg-primary");
      expect(scope.getByRole("button", { name: "Request changes" }).getAttribute("class")).toBe(
        pageHeaderControl
      );
      const chip = classOf(scope.getByRole("button", { name: "Awaiting approval" }));
      expect(chip).toContain("min-h-6");
      expect(chip).toContain("leading-[18px]");
    } finally {
      undraw(view);
    }
  }
});

type LayoutVerification = "not requested" | "sent back";

const LAYOUT_VERIFICATIONS: readonly LayoutVerification[] = ["sent back", "not requested"];

function layoutEntries(verification: LayoutVerification): StepEntry[] {
  return [
    specEntry({ latest_version: 1, state: "awaiting", waiting_on: "human" }),
    verification === "sent back"
      ? verificationEntry({
          by: { id: "bob", kind: "user" },
          latest_version: 4,
          reason: "The checks name no command.",
          state: "changes_requested",
          version: 4,
        })
      : verificationEntry(),
  ];
}

function boxedBelow(line: Element, items: readonly Element[]): string[] {
  return items.flatMap((item) => {
    const boxed: string[] = [];
    for (let at = parentOf(item); at !== line; at = parentOf(at)) {
      const box = at.getAttribute("class") ?? "";
      if (box !== "contents") boxed.push(`${item.textContent}: ${box}`);
    }
    return boxed;
  });
}

test("ApprovalSteps at its default layout draws main's list", async () => {
  const changed: string[] = [];
  for (const verification of LAYOUT_VERIFICATIONS) {
    const pairs: readonly (readonly [string, () => ReactNode, () => ReactNode])[] = [
      [
        "main's options",
        () => <ApprovalSteps entries={layoutEntries(verification)} primaryArtifactId={SPEC_ID} />,
        () => (
          <ApprovalSteps
            entries={layoutEntries(verification)}
            layout="block"
            primaryArtifactId={SPEC_ID}
          />
        ),
      ],
      [
        "the header's options",
        () => (
          <ApprovalSteps
            actionsOn={[SPEC_ID, VERIFICATION_ID]}
            entries={layoutEntries(verification)}
            primaryArtifactId={SPEC_ID}
            reasons={false}
            size="compact"
            testId="issue-header-approval-steps"
          />
        ),
        () => (
          <ApprovalSteps
            actionsOn={[SPEC_ID, VERIFICATION_ID]}
            entries={layoutEntries(verification)}
            layout="block"
            primaryArtifactId={SPEC_ID}
            reasons={false}
            size="compact"
            testId="issue-header-approval-steps"
          />
        ),
      ],
    ];
    for (const surface of ["outside", "inside"] as const) {
      for (const [name, plain, given] of pairs) {
        if ((await markupOf(given(), surface)) !== (await markupOf(plain(), surface))) {
          changed.push(`${name}, the verification ${verification}, ${surface}`);
        }
      }
    }
  }
  expect(changed).toEqual([]);

  const view = draw(
    <ApprovalSteps entries={layoutEntries("sent back")} primaryArtifactId={SPEC_ID} />,
    "outside"
  );
  try {
    const list = within(view.container).getByRole("list", { name: "Approvals" });
    expect(list.dataset.testid).toBe("issue-approval-steps");
    expect(list.getAttribute("class")).toBe(
      "flex w-full min-w-0 flex-wrap items-center gap-x-4 gap-y-2"
    );
    expect(parentOf(list).getAttribute("class")).toBe("flex w-full min-w-0 flex-col gap-2");
    const entries = within(list).getAllByRole("listitem");
    expect(entries.map((entry) => entry.getAttribute("class"))).toEqual([
      "flex min-w-0 flex-wrap items-center gap-2",
      "flex min-w-0 flex-wrap items-center gap-2",
    ]);
    const [spec] = entries;
    if (spec === undefined) throw new Error("no entry for the spec");
    const chipBox = parentOf(within(spec).getByRole("button", { name: "Awaiting approval" }));
    expect(chipBox.getAttribute("class")).toBe("contents");
    expect(parentOf(chipBox)).toBe(spec);
    expect(parentOf(within(spec).getByRole("button", { name: "Approve" }))).toBe(chipBox);
    expect(parentOf(within(spec).getByRole("button", { name: "Request changes" }))).toBe(chipBox);
    expect(view.container.querySelector("[class~='flex-nowrap']")).toBeNull();
    expect(
      view.container.querySelector('[data-approval-step-reason="criteria"]')?.parentElement
    ).toBe(parentOf(list));
  } finally {
    undraw(view);
  }
});

test("ApprovalChip at its defaults draws its two actions with no box around them", async () => {
  const awaiting = doc(SPEC_ID, "spec.md", {
    latest_version: 1,
    state: "awaiting",
    waiting_on: "human",
  });
  const changed: string[] = [];
  for (const surface of ["outside", "inside"] as const) {
    const given = await markupOf(
      <ApprovalChip artifact={awaiting} keepActionsTogether={false} variant="header" />,
      surface
    );
    const plain = await markupOf(<ApprovalChip artifact={awaiting} variant="header" />, surface);
    if (given !== plain) changed.push(surface);
  }
  expect(changed).toEqual([]);

  const view = draw(
    <div data-case="host">
      <ApprovalChip artifact={awaiting} variant="header" />
    </div>,
    "outside"
  );
  try {
    const host = caseOf(view, "host");
    const chipBox = parentOf(within(host).getByRole("button", { name: /^Awaiting approval/ }));
    expect(parentOf(within(host).getByRole("button", { name: "Approve" }))).toBe(chipBox);
    expect(parentOf(within(host).getByRole("button", { name: "Request changes" }))).toBe(chipBox);
    expect(host.querySelector("[class~='flex-nowrap']")).toBeNull();
  } finally {
    undraw(view);
  }
});

test("ApprovalSteps with layout contents adds no box of its own and keeps each entry's actions together", () => {
  for (const surface of ["inside", "outside"] as const) {
    const view = draw(
      <div className="flex flex-wrap" data-case="line">
        <ApprovalSteps
          actionsOn={[SPEC_ID, VERIFICATION_ID]}
          entries={layoutEntries("sent back")}
          layout="contents"
          primaryArtifactId={SPEC_ID}
          size="compact"
          testId="issue-header-approval-steps"
        />
      </div>,
      surface
    );
    try {
      const line = caseOf(view, "line");
      const list = within(line).getByRole("list", { name: "Approvals" });
      expect(list.dataset.testid).toBe("issue-header-approval-steps");
      const entries = within(list).getAllByRole("listitem");
      expect(entries.map((entry) => entry.dataset.approvalStep)).toEqual(["spec", "criteria"]);
      const [spec, verification] = entries;
      if (spec === undefined || verification === undefined) {
        throw new Error("an entry is missing");
      }

      const groups = [spec, verification].map((entry) => {
        const approve = within(entry).getByRole("button", { name: /^Approve\b/u });
        const group = parentOf(approve);
        expect(parentOf(within(entry).getByRole("button", { name: /^Request changes\b/u }))).toBe(
          group
        );
        expect(group.children).toHaveLength(2);
        expect(classOf(group)).toEqual(
          expect.arrayContaining(["flex-nowrap", "whitespace-nowrap"])
        );
        expect(classOf(group)).not.toContain("contents");
        return group;
      });
      const reason = line.querySelector('[data-approval-step-reason="criteria"]');
      if (reason === null) throw new Error("the verification's reason is not drawn");
      expect(reason.textContent).toContain("The checks name no command.");
      const names = entries.map((entry) => {
        const name = entry.firstElementChild;
        if (name === null) throw new Error(`the ${entry.dataset.approvalStep} entry draws nothing`);
        return name;
      });
      expect(names.map((name) => name.textContent)).toEqual(["Spec", "Verification"]);
      const items: Element[] = [
        ...names,
        within(spec).getByRole("button", { name: "Awaiting approval" }),
        within(verification).getByRole("button", { name: "Changes requested" }),
        ...groups,
        reason,
      ];
      expect(boxedBelow(line, items)).toEqual([]);
    } finally {
      undraw(view);
    }
  }
});

test("ApprovalSteps with layout contents draws a step with no request as an item of the line", () => {
  for (const surface of ["inside", "outside"] as const) {
    const view = draw(
      <div className="flex flex-wrap" data-case="line">
        <ApprovalSteps
          actionsOn={[SPEC_ID, VERIFICATION_ID]}
          entries={layoutEntries("not requested")}
          layout="contents"
          primaryArtifactId={SPEC_ID}
          size="compact"
          testId="issue-header-approval-steps"
        />
      </div>,
      surface
    );
    try {
      const line = caseOf(view, "line");
      const list = within(line).getByRole("list", { name: "Approvals" });
      const entries = within(list).getAllByRole("listitem");
      expect(entries.map((entry) => entry.dataset.approvalStep)).toEqual(["spec", "criteria"]);
      const [, verification] = entries;
      if (verification === undefined) throw new Error("the verification's entry is missing");
      const pill = within(verification).getByText(
        surface === "inside" ? CONTROL_LABELS.not_requested : "Not requested"
      );
      expect(boxedBelow(line, [pill])).toEqual([]);
    } finally {
      undraw(view);
    }
  }
});

test("inRow draws no label and the words of Details", async () => {
  const waiting = waitingLiveness();
  const free: ClaimHolderLiveness = {
    holder_state: "unresponsive",
    last_seen: minutesFromNow(-90),
    takeable_at: minutesFromNow(-30),
  };
  const view = draw(
    <>
      <div data-case="held">
        <ClaimChip claim={sessionClaim(LIVE_SESSION)} inRow />
      </div>
      <div data-case="waiting">
        <ClaimChip claim={sessionClaim(STALLED_SESSION)} inRow liveness={waiting} />
      </div>
      <div data-case="free">
        <ClaimChip claim={sessionClaim(STALLED_SESSION)} inRow liveness={free} />
      </div>
      <div data-case="no repository">
        <RepoControl inRow issueKey="CORE-1" project="CORE" repo={null} resolvedRepo={null} />
      </div>
      <div data-case="repository">
        <RepoControl
          inRow
          issueKey="CORE-2"
          project="CORE"
          repo="acme/api"
          resolvedRepo="acme/api"
        />
      </div>
      <div data-case="components">
        <IssueComponentsLine
          inRow
          issue={componentsIssue(explicitComponents(["dispatch-server"]), "CORE-3")}
        />
      </div>
      <div data-case="no priority">
        <IssuePriorityLine
          disabled={false}
          inRow
          issue={{ advances: [], advances_revision: 1, key: "CORE-4" }}
        />
      </div>
      <div data-case="priority">
        <IssuePriorityLine
          disabled={false}
          inRow
          issue={{
            advances: [{ id: "rocq-lean", inherited: false }],
            advances_revision: 1,
            key: "CORE-5",
          }}
        />
      </div>
    </>,
    "inside"
  );
  try {
    await settleReads();
    const scope = within(view.container);
    await scope.findByText("Dispatch server");
    await scope.findByRole("link", { name: /Rocq and Lean/ });

    const text = view.container.textContent ?? "";
    for (const label of [
      PROPERTY_LABELS.claim,
      `${PROPERTY_LABELS.repository}:`,
      `${PROPERTY_LABELS.components}:`,
      PROPERTY_LABELS.advances,
    ]) {
      expect(text).not.toContain(label);
    }

    for (const name of ["held", "waiting", "free"]) {
      const chip = within(caseOf(view, name)).getByTestId("issue-claim");
      expect(classOf(chip)).toEqual(expect.arrayContaining(tokens(pageInkText)));
      expect(classOf(chip)).not.toContain("rounded-full");
      expect(classOf(chip)).not.toContain("whitespace-nowrap");
      const words = [...chip.querySelectorAll("span, time")].filter(
        (element) => element.closest("[data-agent-name]") === null
      );
      expect(words.length).toBeGreaterThan(0);
      expect(words.filter((element) => classOf(element).includes("shrink-0"))).toEqual([]);
    }
    const takeableAt = waiting.takeable_at ?? "";
    const comesFree = within(caseOf(view, "waiting")).getByTestId("issue-claim-takeable");
    expect(comesFree.textContent?.startsWith(`, ${CONTROL_LABELS.takeable} `)).toBe(true);
    const instant = comesFree.querySelector("time");
    expect(instant?.getAttribute("dateTime")).toBe(takeableAt);
    expect(instant?.textContent).toContain(
      new Date(takeableAt).toLocaleDateString(undefined, { dateStyle: "short" })
    );
    expect(instant?.textContent).toContain(
      new Date(takeableAt).toLocaleTimeString(undefined, { timeStyle: "short" })
    );
    expect(within(caseOf(view, "free")).getByTestId("issue-claim-takeable").textContent).toBe(
      `, ${CONTROL_LABELS.takeable_now}`
    );

    const noRepository = within(caseOf(view, "no repository"));
    const none = noRepository.getByRole("button", {
      name: `${CONTROL_LABELS.none}, Repository of CORE-1`,
    });
    expect(none.textContent).toBe(CONTROL_LABELS.none);
    expect(none.hasAttribute(PAGE_CHROME_ATTRIBUTE)).toBe(true);
    expect(classOf(none)).toEqual(expect.arrayContaining(tokens(pageQuietText)));
    expect(noRepository.queryByRole("combobox")).toBeNull();
    const repository = within(caseOf(view, "repository"));
    expect(
      repository.getByRole("button", { name: "acme/api, Repository of CORE-2" }).textContent
    ).toBe("acme/api");
    expect(repository.queryByRole("combobox")).toBeNull();

    const components = within(caseOf(view, "components")).getByTestId("issue-components");
    expect(within(components).getByText("Dispatch server")).toBeInTheDocument();
    expect(within(components).queryByText("dispatch-server")).toBeNull();

    expect(
      within(caseOf(view, "no priority")).getByRole("button", { name: "Add a priority to CORE-4" })
        .textContent
    ).toBe(CONTROL_LABELS.add_priority);
    expect(view.container.querySelector('[data-testid="issue-advances"]')).toBeNull();
  } finally {
    undraw(view);
  }
});

const CLAIM_HEARD_AT = "2026-09-24T05:50:00Z";
const CLAIM_FREE_FROM = "2099-09-24T06:00:00Z";
const CLAIM_FREED_AT = "2026-09-24T06:20:00Z";

const CLAIM_STATES = ["held", "lapsed", "waiting", "free", "unchecked"] as const;
type ClaimState = (typeof CLAIM_STATES)[number];

function claimIn(state: ClaimState, inRow: boolean): ReactNode {
  if (state === "lapsed") return <ClaimChip claim={sessionClaim(GONE_SESSION)} inRow={inRow} />;
  if (state === "waiting" || state === "free") {
    return (
      <ClaimChip
        claim={sessionClaim(STALLED_SESSION)}
        inRow={inRow}
        liveness={{
          holder_state: "unresponsive",
          last_seen: CLAIM_HEARD_AT,
          takeable_at: state === "waiting" ? CLAIM_FREE_FROM : CLAIM_FREED_AT,
        }}
      />
    );
  }
  return <ClaimChip claim={sessionClaim(LIVE_SESSION)} inRow={inRow} />;
}

async function readClaim<T>(
  state: ClaimState,
  surface: Surface,
  inRow: boolean,
  read: (chip: HTMLElement) => T
): Promise<T> {
  if (state === "unchecked") {
    stubs.listAgentStates.mockRejectedValueOnce(new Error("Envoy listener unreachable"));
  }
  const view = draw(claimIn(state, inRow), surface);
  try {
    await waitFor(() => expect(stubs.listAgentStates).toHaveBeenCalled());
    await settleReads();
    return read(within(view.container).getByTestId("issue-claim"));
  } finally {
    undraw(view);
  }
}

function claimShape(chip: Element): string[] {
  const shape: string[] = [];
  const walk = (node: Node) => {
    if (node.nodeType === node.TEXT_NODE) {
      shape.push(JSON.stringify(node.textContent));
      return;
    }
    if (!(node instanceof Element)) return;
    shape.push(`<${node.tagName.toLowerCase()} class="${node.getAttribute("class") ?? ""}">`);
    if (node.hasAttribute("data-agent-name") || node.tagName === "TIME") return;
    for (const child of node.childNodes) walk(child);
  };
  walk(chip);
  return shape;
}

function textNode(words: string): string {
  return JSON.stringify(words);
}

const RECORDED_CLAIMS: Readonly<Record<Surface, Readonly<Record<ClaimState, readonly string[]>>>> =
  {
    inside: {
      free: [
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center rounded-full px-2 py-1 text-xs font-medium [overflow-wrap:anywhere] border-page-hair bg-page-pane text-page-muted min-w-0 max-w-full gap-1">',
        '<span class="shrink-0">',
        textNode(PROPERTY_LABELS.claim),
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<time class="min-w-0 [overflow-wrap:anywhere] max-w-full [overflow-wrap:anywhere]">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        textNode(CONTROL_LABELS.unresponsive),
        '<span class="">',
        textNode(` ${CONTROL_LABELS.unresponsive_since} `),
        '<time class="max-w-full [overflow-wrap:anywhere]">',
        '<span class="">',
        textNode(`, ${CONTROL_LABELS.takeable_now}`),
      ],
      held: [
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center rounded-full px-2 py-1 text-xs font-medium [overflow-wrap:anywhere] bg-page-mark text-page-ink min-w-0 max-w-full gap-1">',
        '<span class="shrink-0">',
        textNode(PROPERTY_LABELS.claim),
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<time class="min-w-0 [overflow-wrap:anywhere] max-w-full [overflow-wrap:anywhere]">',
      ],
      lapsed: [
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center rounded-full px-2 py-1 text-xs font-medium [overflow-wrap:anywhere] border-page-hair bg-page-pane text-page-muted min-w-0 max-w-full gap-1">',
        '<span class="shrink-0">',
        textNode(PROPERTY_LABELS.claim),
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<time class="min-w-0 [overflow-wrap:anywhere] max-w-full [overflow-wrap:anywhere]">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        textNode(CONTROL_LABELS.not_running),
      ],
      unchecked: [
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center rounded-full px-2 py-1 text-xs font-medium [overflow-wrap:anywhere] bg-page-mark text-page-ink min-w-0 max-w-full gap-1">',
        '<span class="shrink-0">',
        textNode(PROPERTY_LABELS.claim),
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<time class="min-w-0 [overflow-wrap:anywhere] max-w-full [overflow-wrap:anywhere]">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        textNode(CONTROL_LABELS.unchecked),
      ],
      waiting: [
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center rounded-full px-2 py-1 text-xs font-medium [overflow-wrap:anywhere] bg-page-mark text-page-ink min-w-0 max-w-full gap-1">',
        '<span class="shrink-0">',
        textNode(PROPERTY_LABELS.claim),
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<time class="min-w-0 [overflow-wrap:anywhere] max-w-full [overflow-wrap:anywhere]">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        textNode(CONTROL_LABELS.unresponsive),
        '<span class="">',
        textNode(` ${CONTROL_LABELS.unresponsive_since} `),
        '<time class="max-w-full [overflow-wrap:anywhere]">',
        '<span class="">',
        textNode(`, ${CONTROL_LABELS.takeable} `),
        '<time class="min-w-0 [overflow-wrap:anywhere]">',
      ],
    },
    outside: {
      free: [
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center rounded-full px-2 py-1 text-xs font-medium [overflow-wrap:anywhere] bg-surface-muted text-ink-muted-strong min-w-0 max-w-full gap-1">',
        '<span class="inline-flex min-w-0 max-w-full items-center gap-1 whitespace-nowrap">',
        '<span class="shrink-0">',
        '"Claimed by"',
        '<span class="truncate ">',
        '<span class="min-w-0 [overflow-wrap:anywhere] min-w-0 truncate">',
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center gap-1">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<time class="min-w-0 [overflow-wrap:anywhere]">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"unresponsive"',
        '<span class="">',
        '" since "',
        '<time class="">',
        '<span class="">',
        '", takeable now"',
      ],
      held: [
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center rounded-full px-2 py-1 text-xs font-medium [overflow-wrap:anywhere] bg-surface-muted-strong text-ink-secondary min-w-0 max-w-full gap-1">',
        '<span class="inline-flex min-w-0 max-w-full items-center gap-1 whitespace-nowrap">',
        '<span class="shrink-0">',
        '"Claimed by"',
        '<span class="truncate ">',
        '<span class="min-w-0 [overflow-wrap:anywhere] min-w-0 truncate">',
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center gap-1">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<time class="min-w-0 [overflow-wrap:anywhere]">',
      ],
      lapsed: [
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center rounded-full px-2 py-1 text-xs font-medium [overflow-wrap:anywhere] bg-surface-muted text-ink-muted-strong min-w-0 max-w-full gap-1">',
        '<span class="inline-flex min-w-0 max-w-full items-center gap-1 whitespace-nowrap">',
        '<span class="shrink-0">',
        '"Claimed by"',
        '<span class="truncate ">',
        '<span class="min-w-0 [overflow-wrap:anywhere] min-w-0 truncate">',
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center gap-1">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<time class="min-w-0 [overflow-wrap:anywhere]">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"not running"',
      ],
      unchecked: [
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center rounded-full px-2 py-1 text-xs font-medium [overflow-wrap:anywhere] bg-surface-muted-strong text-ink-secondary min-w-0 max-w-full gap-1">',
        '<span class="inline-flex min-w-0 max-w-full items-center gap-1 whitespace-nowrap">',
        '<span class="shrink-0">',
        '"Claimed by"',
        '<span class="truncate ">',
        '<span class="min-w-0 [overflow-wrap:anywhere] min-w-0 truncate">',
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center gap-1">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<time class="min-w-0 [overflow-wrap:anywhere]">',
      ],
      waiting: [
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center rounded-full px-2 py-1 text-xs font-medium [overflow-wrap:anywhere] bg-surface-muted-strong text-ink-secondary min-w-0 max-w-full gap-1">',
        '<span class="inline-flex min-w-0 max-w-full items-center gap-1 whitespace-nowrap">',
        '<span class="shrink-0">',
        '"Claimed by"',
        '<span class="truncate ">',
        '<span class="min-w-0 [overflow-wrap:anywhere] min-w-0 truncate">',
        '<span class="inline-flex min-w-0 max-w-full flex-wrap items-center gap-1">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<time class="min-w-0 [overflow-wrap:anywhere]">',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"·"',
        '<span class="min-w-0 [overflow-wrap:anywhere]">',
        '"unresponsive"',
        '<span class="">',
        '" since "',
        '<time class="">',
        '<span class="">',
        '", takeable "',
        '<time class="">',
      ],
    },
  };

const BOX_DISPLAYS = ["flex", "inline-flex", "grid", "inline-grid"];

test("inRow draws the claim as a sentence that wraps between words", async () => {
  for (const state of CLAIM_STATES) {
    const read = await readClaim(state, "inside", true, (chip) => {
      const timeAt = (selector: string) => chip.querySelector(selector)?.textContent ?? "";
      const claimed = timeAt(":scope > time");
      const unresponsive = `${CONTROL_LABELS.unresponsive} ${CONTROL_LABELS.unresponsive_since} ${timeAt(
        "[data-testid='issue-claim-unresponsive-since'] > time"
      )},`;
      const pieces: Record<ClaimState, string[]> = {
        free: ["Reviewer", "·", claimed, "·", unresponsive, CONTROL_LABELS.takeable_now],
        held: ["Implementer", "·", claimed],
        lapsed: [CONTROL_LABELS.unnamed_author, "·", claimed, "·", CONTROL_LABELS.not_running],
        unchecked: [CONTROL_LABELS.unnamed_author, "·", claimed, "·", CONTROL_LABELS.unchecked],
        waiting: [
          "Reviewer",
          "·",
          claimed,
          "·",
          unresponsive,
          CONTROL_LABELS.takeable,
          new Date(CLAIM_FREE_FROM).toLocaleString(undefined, {
            dateStyle: "short",
            timeStyle: "short",
          }),
        ],
      };
      return {
        claimed,
        className: classOf(chip),
        sentence: pieces[state].join(" "),
        text: chip.textContent,
      };
    });
    expect(read.claimed).not.toBe("");
    expect(read.className.filter((token) => BOX_DISPLAYS.includes(token))).toEqual([]);
    expect(read.className).toEqual(
      expect.arrayContaining(["max-w-full", "[overflow-wrap:anywhere]"])
    );
    expect(read.text).toBe(read.sentence);
  }

  const drawn: Record<string, readonly string[]> = {};
  const want: Record<string, readonly string[]> = {};
  for (const state of CLAIM_STATES) {
    drawn[`outside ${state}`] = await readClaim(state, "outside", false, claimShape);
    drawn[`outside inRow ${state}`] = await readClaim(state, "outside", true, claimShape);
    drawn[`inside ${state}`] = await readClaim(state, "inside", false, claimShape);
    want[`outside ${state}`] = RECORDED_CLAIMS.outside[state];
    want[`outside inRow ${state}`] = RECORDED_CLAIMS.outside[state];
    want[`inside ${state}`] = RECORDED_CLAIMS.inside[state];
  }
  expect(drawn).toEqual(want);
});

test("in Details' row every word of the claim wraps, and none is held whole against the row", async () => {
  const read = await readClaim("waiting", "inside", true, (chip) => ({
    held: [chip, ...chip.querySelectorAll("*")]
      .filter(
        (element) =>
          element.getAttribute("aria-hidden") !== "true" &&
          !element.matches("[data-agent-name] > [role='img']")
      )
      .flatMap((element) =>
        holdsItsLine(element).map(
          (token) =>
            `<${element.tagName.toLowerCase()} class="${element.getAttribute("class") ?? ""}">${element.textContent}: ${token}`
        )
      ),
    times: chip.querySelectorAll("time").length,
    unresponsive: chip.querySelector("[data-testid='issue-claim-unresponsive']") !== null,
  }));
  expect({ times: read.times, unresponsive: read.unresponsive }).toEqual({
    times: 3,
    unresponsive: true,
  });
  expect(read.held).toEqual([]);
});

test("the priorities' trigger has the height of its siblings in Details", async () => {
  const user = userEvent.setup();
  const repository = draw(
    <RepoControl inRow issueKey="CORE-1" project="CORE" repo="acme/api" resolvedRepo="acme/api" />,
    "inside"
  );
  const siblings = await (async () => {
    try {
      const scope = within(repository.container);
      const text = scope.getByRole("button", { name: "acme/api, Repository of CORE-1" });
      const textHeight = classOf(text).filter((token) => token.startsWith("md:min-h-"));
      await user.click(text);
      const boxHeight = classOf(
        scope.getByRole("combobox", { name: "Repository of CORE-1" })
      ).filter((token) => token.startsWith("md:min-h-"));
      expect(textHeight).toEqual(boxHeight);
      return boxHeight;
    } finally {
      undraw(repository);
    }
  })();
  expect(siblings).toEqual(["md:min-h-7"]);
  for (const surface of ["inside", "outside"] as const) {
    const view = draw(addablePriorityLine(surface), surface);
    try {
      await settleReads();
      const trigger = triggerOf(view, surface);
      if (surface === "inside") {
        expect(classOf(trigger).filter((token) => token.startsWith("md:min-h-"))).toEqual(siblings);
        expect(classOf(trigger)).toEqual(expect.arrayContaining(["min-h-11", "py-2", "md:py-1"]));
      } else {
        expect(trigger.getAttribute("class")).toBe(
          "group inline-flex min-h-11 min-w-11 shrink-0 items-center justify-center rounded-lg outline-none focus-visible:ring-2 max-md:relative max-md:[[data-layout-group=advances]:has(>a:last-child)+&]:-ml-3 max-md:[[data-layout-group=advances]:has(>a:last-child)+&]:justify-start max-md:[[data-layout-group=advances]:has(>a:last-child)+&]:pl-2 md:min-h-8 md:min-w-8 focus-visible:ring-focus"
        );
      }
    } finally {
      undraw(view);
    }
  }
});

test("chipClassName replaces the chip's class and lets labels wrap", async () => {
  const given = "rounded-[5px] border px-1.5 leading-5";
  const mainChip =
    "inline-flex min-h-11 max-w-full items-center rounded-full px-3 py-1 text-xs font-medium [overflow-wrap:anywhere] sm:min-h-7 sm:px-2 bg-surface-muted-strong text-ink-secondary";
  const mainRail = "relative flex min-w-0 flex-wrap items-center gap-1";
  const labels = (chipClassName: string | undefined) => (
    <IssueLabels
      chipClassName={chipClassName}
      disabled={false}
      externalLinks={[]}
      labels={["api", "frontend"]}
      onSave={async () => undefined}
      project="CORE"
      saving={false}
      variant="rail"
    />
  );

  for (const surface of ["outside", "inside"] as const) {
    const view = draw(labels(given), surface);
    try {
      const rail = within(view.container).getByTestId("issue-labels");
      expect(classOf(rail)).toContain("flex-wrap");
      expect(classOf(rail)).not.toContain("flex-nowrap");
      for (const label of ["api", "frontend"]) {
        const chip = within(rail).getByText(label);
        expect(chip.getAttribute("class")).toBe(
          surface === "outside"
            ? `inline-flex shrink-0 items-center whitespace-nowrap ${given}`
            : `inline-flex max-w-full items-center [overflow-wrap:anywhere] ${given}`
        );
      }
    } finally {
      undraw(view);
    }
  }

  const plain = draw(labels(undefined), "outside");
  try {
    const rail = within(plain.container).getByTestId("issue-labels");
    expect(rail.getAttribute("class")).toBe(mainRail);
    for (const label of ["api", "frontend"]) {
      expect(within(rail).getByText(label).getAttribute("class")).toBe(mainChip);
    }
  } finally {
    undraw(plain);
  }
});

test("inside NoTooltips a label chip wraps a long label and is never cut", () => {
  const given = "rounded-[5px] border px-1.5 leading-5";
  const long = "dispatchissuepagedetailslabelwithnospace";
  expect(long).toHaveLength(40);
  expect(long).not.toMatch(/\s/u);
  const mainChip =
    "inline-flex min-h-11 max-w-full items-center rounded-full px-3 py-1 text-xs font-medium [overflow-wrap:anywhere] sm:min-h-7 sm:px-2 bg-surface-muted-strong text-ink-secondary";
  const wraps = ["[overflow-wrap:anywhere]", "max-w-full"];

  for (const chipClassName of [undefined, given]) {
    for (const variant of ["default", "rail"] as const) {
      for (const surface of ["inside", "outside"] as const) {
        const view = draw(
          <IssueLabels
            chipClassName={chipClassName}
            disabled={false}
            externalLinks={[]}
            labels={[long]}
            onSave={async () => undefined}
            project="CORE"
            saving={false}
            variant={variant}
          />,
          surface
        );
        try {
          const chip = within(view.container).getByText(long);
          const drawn = classOf(chip);
          const which = { chipClassName, surface, variant };
          if (surface === "inside") {
            expect({
              ...which,
              cuts: holdsItsLine(chip),
              wraps: drawn.filter((token) => wraps.includes(token)).sort(),
            }).toEqual({ ...which, cuts: [], wraps });
          } else {
            expect({ ...which, class: chip.getAttribute("class") }).toEqual({
              ...which,
              class:
                chipClassName === undefined
                  ? mainChip
                  : `inline-flex shrink-0 items-center whitespace-nowrap ${given}`,
            });
          }
        } finally {
          undraw(view);
        }
      }
    }
  }
});

test("inside NoTooltips the empty labels control says Add a label", () => {
  for (const variant of ["default", "rail"] as const) {
    for (const surface of ["inside", "outside"] as const) {
      for (const issueKey of ["CORE-1", undefined]) {
        const view = draw(
          <IssueLabels
            disabled={false}
            externalLinks={[]}
            issueKey={issueKey}
            labels={[]}
            onSave={async () => undefined}
            project="CORE"
            saving={false}
            variant={variant}
          />,
          surface
        );
        try {
          const name =
            surface === "outside"
              ? "Edit labels"
              : issueKey === undefined
                ? CONTROL_LABELS.add_label
                : `${CONTROL_LABELS.add_label} ${CONTROL_LABELS.control_name_to} ${issueKey}`;
          const control = within(view.container).getByRole("button", { name });
          const which = { issueKey, surface, variant };
          expect({ ...which, word: control.textContent }).toEqual({
            ...which,
            word: surface === "inside" ? CONTROL_LABELS.add_label : "Labels",
          });
          if (surface === "inside") {
            const drawn = withoutEllipsis((control.textContent ?? "").trim());
            expect({
              ...which,
              nameBeginsWithWord: control.getAttribute("aria-label")?.startsWith(drawn),
            }).toEqual({ ...which, nameBeginsWithWord: true });
            expect({ ...which, control: control.outerHTML.includes("Labels") }).toEqual({
              ...which,
              control: false,
            });
          }
        } finally {
          undraw(view);
        }
      }
    }
  }
});

test("inside NoTooltips the saving labels control is named by its visible words", () => {
  const saving = withoutEllipsis(ANSWER_LINES.saving_labels);
  for (const labels of [[], ["api"]]) {
    for (const surface of ["inside", "outside"] as const) {
      for (const issueKey of ["CORE-1", undefined]) {
        const view = draw(
          <IssueLabels
            disabled={false}
            externalLinks={[]}
            issueKey={issueKey}
            labels={labels}
            onSave={async () => undefined}
            project="CORE"
            saving
          />,
          surface
        );
        try {
          const name =
            surface === "outside"
              ? "Edit labels"
              : issueKey === undefined
                ? saving
                : `${saving} ${CONTROL_LABELS.control_name_of} ${issueKey}`;
          const control = within(view.container).getByRole("button", { name });
          const which = { issueKey, labels, surface };
          expect({
            ...which,
            busy: control.getAttribute("aria-disabled"),
            word: control.textContent,
          }).toEqual({
            ...which,
            busy: "true",
            word: surface === "inside" ? ANSWER_LINES.saving_labels : "Saving labels…",
          });
          if (surface === "inside") {
            const drawn = withoutEllipsis((control.textContent ?? "").trim());
            expect({
              ...which,
              nameBeginsWithWords: control.getAttribute("aria-label")?.startsWith(drawn),
            }).toEqual({ ...which, nameBeginsWithWords: true });
          }
        } finally {
          undraw(view);
        }
      }
    }
  }
});

function AuthorProbe({
  actors,
}: {
  actors: readonly (readonly [string, Actor | undefined])[];
}): ReactNode {
  const text = useAgentText(actors);
  return (
    <ul>
      {actors.map(([name, actor]) => (
        <li data-case={`author: ${name}`} key={name}>
          <span data-author="">{text.author(actor)}</span>
          <span data-label="">{actor === undefined ? "" : text.label(actor)}</span>
        </li>
      ))}
    </ul>
  );
}

function SpelledProbe(): ReactNode {
  const text = useAgentText(NAMELESS_SESSION);
  const option = mentionOptions([listed(NAMELESS_SESSION, "")], text.cached).find(
    (each) => each.target === `session:${NAMELESS_SESSION}`
  );
  return (
    <div data-case="spelled, nameless">
      <span data-session-text="">{text.sessionText(NAMELESS_SESSION, undefined)}</span>
      <span data-mention-title="">{option?.title}</span>
    </div>
  );
}

function spelledNames(view: RenderResult): Record<string, string | null | undefined> {
  const spelled = caseOf(view, "spelled, nameless");
  return {
    label: caseOf(view, "author: nameless").querySelector("[data-label]")?.textContent,
    mentionTitle: spelled.querySelector("[data-mention-title]")?.textContent,
    sessionText: spelled.querySelector("[data-session-text]")?.textContent,
  };
}

async function namelessSentences(view: RenderResult): Promise<(string | undefined)[]> {
  const subscribed = within(caseOf(view, "subscribed, nameless"));
  await userEvent.setup().click(subscribed.getByRole("button", { name: "Unsubscribe" }));
  const dialog = await subscribed.findByRole("dialog", { name: "Unsubscribe" });
  return [
    dialog.querySelector("p"),
    ...caseOf(view, "routes, nameless").querySelectorAll(".sr-only"),
  ].map((element) => element?.textContent?.split(",")[0]);
}

test("author names a session by its title and never by its short id", async () => {
  expect([
    CONTROL_LABELS.unnamed_author,
    CONTROL_LABELS.unknown_author,
    `, acting through ${AUTHOR_KIND_WORDS.agent}`,
  ]).toEqual(["An agent", "Author unknown", ", acting through an agent"]);
  const throughAgent: Actor = { act: { session: LIVE_SESSION }, id: "alice", kind: "user" };
  const actors: readonly (readonly [string, Actor | undefined])[] = [
    ["listed", { id: LIVE_SESSION, kind: "session" }],
    ["stamped", { id: GONE_SESSION, kind: "session", origin: { session_title: "Old planner" } }],
    ["nameless", { id: NAMELESS_SESSION, kind: "session" }],
    ["through an agent", throughAgent],
    ["no actor", undefined],
  ];
  const node = (
    <>
      <div data-case="actor, listed">
        <AgentName actor={{ id: LIVE_SESSION, kind: "session" }} author />
      </div>
      <div data-case="id, listed">
        <AgentName author sessionId={LIVE_SESSION} storedTitle={undefined} />
      </div>
      <div data-case="actor, stamped">
        <AgentName
          actor={{ id: GONE_SESSION, kind: "session", origin: { session_title: "Old planner" } }}
          author
        />
      </div>
      <div data-case="id, stamped">
        <AgentName author sessionId={GONE_SESSION} storedTitle="Old planner" />
      </div>
      <div data-case="actor, nameless">
        <AgentName actor={{ id: NAMELESS_SESSION, kind: "session" }} author />
      </div>
      <div data-case="id, nameless">
        <AgentName author sessionId={NAMELESS_SESSION} storedTitle={undefined} />
      </div>
      <div data-case="through an agent">
        <AgentName actor={throughAgent} author />
      </div>
      <div data-case="nameless, not an author">
        <AgentName actor={{ id: NAMELESS_SESSION, kind: "session" }} />
      </div>
      <div data-case="subscribed, nameless">
        <SubscribedAgents
          onUnsubscribe={() => undefined}
          ownerLabel="CORE-1"
          subscribers={[
            {
              last_seen: Date.now(),
              live: true,
              removable: true,
              session_id: NAMELESS_SESSION,
              title: "",
              topics: ["notifications.dispatch.issue.CORE-1.>"],
              via: "notifications.dispatch.issue.CORE-1.>",
            },
          ]}
        />
      </div>
      <div data-case="routes, nameless">
        <UnresponsiveRouteMarker
          issue={{
            route: "role:reviewer",
            route_holder: NAMELESS_SESSION,
            route_status: "holder_unresponsive",
            route_status_reason: null,
          }}
        />
        <UnreachableRouteMarker
          issue={{
            route: `session:${NAMELESS_SESSION}`,
            route_holder: null,
            route_status: "no_holder",
            route_status_reason: null,
          }}
        />
      </div>
      <AuthorProbe actors={actors} />
      <SpelledProbe />
    </>
  );

  const inside = draw(node, "inside");
  try {
    await waitFor(() =>
      expect(inside.container.querySelector(`[data-agent-state="running"]`)).not.toBeNull()
    );
    await settleReads();
    const named = (name: string) => caseOf(inside, name).textContent;
    const authored = (name: string) =>
      caseOf(inside, `author: ${name}`).querySelector("[data-author]")?.textContent;
    expect(named("actor, listed")).toBe("Implementer");
    expect(named("id, listed")).toBe("Implementer");
    expect(named("actor, stamped")).toBe("Old planner");
    expect(named("id, stamped")).toBe("Old planner");
    expect(named("actor, nameless")).toBe(CONTROL_LABELS.unnamed_author);
    expect(named("id, nameless")).toBe(CONTROL_LABELS.unnamed_author);
    expect(named("through an agent")).toBe(`alice, acting through ${AUTHOR_KIND_WORDS.agent}`);
    expect(named("nameless, not an author")).toBe(CONTROL_LABELS.unnamed_author);

    expect(authored("listed")).toBe("Implementer");
    expect(authored("stamped")).toBe("Old planner");
    expect(authored("nameless")).toBe(CONTROL_LABELS.unnamed_author);
    expect(authored("through an agent")).toBe(`alice, acting through ${AUTHOR_KIND_WORDS.agent}`);
    expect(authored("no actor")).toBe(CONTROL_LABELS.unknown_author);
    expect(await namelessSentences(inside)).toEqual([
      `Unsubscribe ${CONTROL_LABELS.unnamed_author} from CORE-1? They will be told.`,
      `. ${CONTROL_LABELS.unnamed_author} has missed its heartbeats without ending`,
      `. ${CONTROL_LABELS.unnamed_author} is not running right now`,
    ]);
    for (const name of ["subscribed, nameless", "routes, nameless"]) {
      expect(caseOf(inside, name).textContent).not.toContain("session:");
    }
    expect(spelledNames(inside)).toEqual({
      label: "session:01234567…",
      mentionTitle: "session:01234567…",
      sessionText: "session:01234567…",
    });
  } finally {
    undraw(inside);
  }

  const outside = draw(node, "outside");
  try {
    await waitFor(() =>
      expect(outside.container.querySelector(`[data-agent-state="running"]`)).not.toBeNull()
    );
    await settleReads();
    for (const [name, actor] of actors) {
      const row = caseOf(outside, `author: ${name}`);
      const author = row.querySelector("[data-author]")?.textContent;
      if (actor === undefined) {
        expect(author).toBe("");
      } else {
        expect(author).toBe(row.querySelector("[data-label]")?.textContent ?? "");
        expect(author).not.toBe("");
      }
    }
    expect(spelledNames(outside)).toEqual({
      label: "session:01234567…",
      mentionTitle: "session:01234567…",
      sessionText: "session:01234567…",
    });
    expect(await namelessSentences(outside)).toEqual([
      "Unsubscribe session:01234567… from CORE-1? They will be told.",
      ". session:01234567… has missed its heartbeats without ending",
      ". session:01234567… is not running right now",
    ]);
  } finally {
    undraw(outside);
  }
});

test("outside NoTooltips an explicit component set makes no architecture read", async () => {
  const reads = async (inRow: boolean, surface: Surface) => {
    stubs.getArchitecture.mockClear();
    const view = draw(
      <IssueComponentsLine
        inRow={inRow}
        issue={componentsIssue(explicitComponents(["dispatch-server"]))}
      />,
      surface
    );
    try {
      await settleReads();
      expect(within(view.container).getByTestId("issue-components")).toBeInTheDocument();
      return stubs.getArchitecture.mock.calls.length;
    } finally {
      undraw(view);
    }
  };

  expect(await reads(false, "outside")).toBe(0);
  expect(await reads(true, "outside")).toBe(0);
  expect(await reads(false, "inside")).toBe(0);
  expect(await reads(true, "inside")).toBe(1);
});

function EscapeSheet({
  children,
  onClose,
}: {
  children: ReactNode;
  onClose: () => void;
}): ReactNode {
  const { containerRef } = useDialog<HTMLDivElement>({ onClose, open: true });
  return <div ref={containerRef}>{children}</div>;
}

function recordEscapes(): { readonly presses: KeyboardEvent[]; readonly stop: () => void } {
  const presses: KeyboardEvent[] = [];
  const record = (event: KeyboardEvent) => {
    if (event.key === "Escape") presses.push(event);
  };
  document.addEventListener("keydown", record, true);
  return { presses, stop: () => document.removeEventListener("keydown", record, true) };
}

function addablePriorityLine(surface: Surface): ReactNode {
  return (
    <IssuePriorityLine
      disabled={false}
      inRow={surface === "inside"}
      issue={{ advances: [], advances_revision: 1, key: "CORE-1" }}
    />
  );
}

function triggerName(surface: Surface): string {
  return surface === "inside"
    ? `${CONTROL_LABELS.add_priority} ${CONTROL_LABELS.control_name_to} CORE-1`
    : CONTROL_LABELS.edit_priorities;
}

function triggerOf(view: RenderResult, surface: Surface): HTMLElement {
  const trigger = within(view.container).getByRole("button", { name: triggerName(surface) });
  expect(trigger.textContent).toBe(surface === "inside" ? CONTROL_LABELS.add_priority : "+");
  return trigger;
}

function pickerOf(view: RenderResult): Promise<HTMLElement> {
  return within(view.baseElement).findByRole("combobox", {
    name: CONTROL_LABELS.priority_to_advance,
  });
}

function pickerShown(view: RenderResult): boolean {
  return (
    within(view.baseElement).queryByRole("combobox", {
      name: CONTROL_LABELS.priority_to_advance,
    }) !== null
  );
}

test("the priorities' trigger puts the focus in its picker", async () => {
  const user = userEvent.setup();
  for (const surface of ["outside", "inside"] as const) {
    const view = draw(addablePriorityLine(surface), surface);
    try {
      triggerOf(view, surface).focus();
      await user.keyboard("{Enter}");
      expect(document.activeElement).toBe(await pickerOf(view));
    } finally {
      undraw(view);
    }
  }
});

test("Escape in the priorities' picker closes the picker alone and returns the focus to its trigger", async () => {
  const user = userEvent.setup();
  for (const surface of ["outside", "inside"] as const) {
    const reached: string[] = [];
    const onDocument = (event: KeyboardEvent) => {
      if (event.key === "Escape") reached.push("document");
    };
    document.addEventListener("keydown", onDocument);
    const escapes = recordEscapes();
    const view = draw(
      <KeymapProvider>
        <EscapeSheet onClose={() => reached.push("sheet")}>
          {addablePriorityLine(surface)}
        </EscapeSheet>
      </KeymapProvider>,
      surface
    );
    try {
      await waitFor(() => expect(document.activeElement).toBe(triggerOf(view, surface)));
      await user.click(triggerOf(view, surface));
      expect(document.activeElement).toBe(await pickerOf(view));

      await user.keyboard("{Escape}");
      expect(pickerShown(view)).toBe(false);
      const trigger = triggerOf(view, surface);
      expect(document.activeElement).toBe(trigger);
      expect(reached).toEqual([]);
      expect(escapes.presses.map((event) => event.defaultPrevented)).toEqual([true]);

      await user.keyboard("{Escape}");
      expect(reached).toEqual(["document", "sheet"]);
    } finally {
      escapes.stop();
      document.removeEventListener("keydown", onDocument);
      undraw(view);
    }
  }
});

test("inside NoTooltips the repository row with no repository reads None and opens the box", async () => {
  const user = userEvent.setup();
  const noneName = `${CONTROL_LABELS.none}, Repository of CORE-1`;
  const written = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => written.promise);
  const view = draw(
    <>
      <RepoControl inRow issueKey="CORE-1" project="CORE" repo={null} resolvedRepo={null} />
      <button type="button">Elsewhere</button>
    </>,
    "inside"
  );
  try {
    await settleReads();
    const scope = within(view.container);
    const box = () => scope.getByRole("combobox", { name: "Repository of CORE-1" });
    const none = () => scope.getByRole("button", { name: noneName });

    expect(none().textContent).toBe(CONTROL_LABELS.none);
    expect(none().getAttribute("title")).toBeNull();
    expect(scope.queryByRole("combobox")).toBeNull();

    await user.click(none());
    expect(document.activeElement).toBe(box());
    expect(box()).toHaveAccessibleDescription(CONTROL_LABELS.no_repository);
    expect(box().getAttribute("placeholder")).toBe("owner/name");
    expect(scope.queryByRole("button", { name: noneName })).toBeNull();

    await user.keyboard("{Escape}");
    expect(scope.queryByRole("combobox")).toBeNull();
    expect(document.activeElement).toBe(none());

    await user.keyboard("{Enter}");
    expect(document.activeElement).toBe(box());
    await user.click(scope.getByRole("button", { name: "Elsewhere" }));
    expect(scope.queryByRole("combobox")).toBeNull();
    expect(document.activeElement).toBe(scope.getByRole("button", { name: "Elsewhere" }));

    await user.tab({ shift: true });
    expect(document.activeElement).toBe(none());
    await user.keyboard(" ");
    expect(document.activeElement).toBe(box());
    await user.keyboard("nope{Enter}");
    expect(scope.getByRole("alert").textContent).toBe("Write the repository as owner/name.");
    expect(document.activeElement).toBe(box());
    await user.keyboard("{Escape}");
    expect(scope.queryByRole("alert")).toBeNull();
    expect(document.activeElement).toBe(none());

    await user.keyboard("{Enter}");
    await user.keyboard("acme/api{Enter}");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/api" }, keyedAttempt)
    );
    expect(document.activeElement).toBe(box());
    written.resolve({} as Issue);
    await settleReads();
    expect(scope.queryByRole("combobox")).toBeNull();
    expect(document.activeElement).toBe(none());
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    written.resolve({} as Issue);
    patchIssue.mockRestore();
    undraw(view);
  }
});

test("outside NoTooltips the empty Repository describes the badge and hints the format in its list", async () => {
  const user = userEvent.setup();
  const noneName = `${CONTROL_LABELS.none}, Repository of CORE-1`;
  const view = draw(
    <RepoControl inRow issueKey="CORE-1" project="CORE" repo={null} resolvedRepo={null} />,
    "outside"
  );
  try {
    await settleReads();
    const scope = within(view.container);
    expect(scope.queryByRole("button", { name: noneName })).toBeNull();
    expect(scope.queryByText(CONTROL_LABELS.none)).toBeNull();
    const trigger = scope.getByRole("button", {
      name: "Repository of CORE-1 No repository",
    });
    expect(trigger).toHaveAccessibleDescription(CONTROL_LABELS.no_repository);
    await user.click(trigger);
    const search = within(panelOf(trigger)).getByRole("combobox", { name: "Search repositories" });
    expect(search).toHaveAttribute("placeholder", "owner/name");
  } finally {
    undraw(view);
  }
});

const LONG_REPOSITORY = "acme/a-repository-name-of-exactly-forty-chars";

const CORE_ISSUE_KEY = ["issue", "CORE-1"] as const;

function ReadRepositoryRow({
  read,
}: {
  read: () => Promise<Pick<Issue, "key" | "repo" | "resolved_repo">>;
}): ReactNode {
  const issue = useQuery({ queryFn: read, queryKey: CORE_ISSUE_KEY });
  return issue.data === undefined ? null : (
    <RepoControl
      inRow
      issueKey={issue.data.key}
      project="CORE"
      repo={issue.data.repo}
      resolvedRepo={issue.data.resolved_repo}
    />
  );
}

test("inside NoTooltips a repository row draws a long repository as text that wraps and opens the box at the row's width", async () => {
  const user = userEvent.setup();
  const textName = `${LONG_REPOSITORY}, Repository of CORE-1`;
  const stored = { repo: LONG_REPOSITORY };
  const read = mock(async () => ({
    key: "CORE-1",
    repo: stored.repo,
    resolved_repo: stored.repo,
  }));
  const written = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => written.promise);
  const view = draw(
    <>
      <div data-case="row" style={{ width: "390px" }}>
        <ReadRepositoryRow read={read} />
      </div>
      <button type="button">Elsewhere</button>
    </>,
    "inside"
  );
  try {
    const scope = within(view.container);
    const box = () =>
      scope.getByRole("combobox", { name: "Repository of CORE-1" }) as HTMLInputElement;
    const text = () => scope.getByRole("button", { name: textName });
    await scope.findByRole("button", { name: textName });
    await settleReads();

    expect(text().textContent).toBe(LONG_REPOSITORY);
    expect(text().getAttribute("title")).toBeNull();
    expect(text().hasAttribute(AUTHOR_TEXT_ATTRIBUTE)).toBe(true);
    expect(classOf(text())).toEqual(expect.arrayContaining(tokens(pageInkText)));
    expect(text()).toHaveAccessibleDescription(LONG_REPOSITORY);
    const described = text().getAttribute("aria-describedby");
    expect(document.querySelectorAll(`[id="${described}"]`)).toHaveLength(1);
    expect(scope.queryByRole("combobox")).toBeNull();
    expect(classOf(text())).toEqual(
      expect.arrayContaining(["[overflow-wrap:anywhere]", "min-w-0", "max-w-full"])
    );
    const row = caseOf(view, "row");
    const holding: string[] = [];
    for (let outer = text().parentElement; outer !== null && outer !== row; ) {
      holding.push(...holdsItsLine(outer));
      expect(classOf(outer)).not.toContain("w-[200px]");
      outer = outer.parentElement;
    }
    expect(holding).toEqual([]);

    await user.click(text());
    expect(document.activeElement).toBe(box());
    expect(box().value).toBe(LONG_REPOSITORY);
    expect(classOf(parentOf(box()))).toContain("w-full");
    expect(classOf(parentOf(box()))).not.toContain("w-[200px]");
    expect(box().getAttribute("aria-describedby")).toBe(described);
    expect(document.querySelectorAll(`[id="${described}"]`)).toHaveLength(1);
    expect(scope.queryByRole("button", { name: textName })).toBeNull();

    await user.keyboard("{Escape}");
    expect(scope.queryByRole("combobox")).toBeNull();
    expect(document.activeElement).toBe(text());

    await user.keyboard("{Enter}");
    expect(document.activeElement).toBe(box());
    await user.click(scope.getByRole("button", { name: "Elsewhere" }));
    expect(scope.queryByRole("combobox")).toBeNull();
    expect(document.activeElement).toBe(scope.getByRole("button", { name: "Elsewhere" }));

    await user.tab({ shift: true });
    expect(document.activeElement).toBe(text());
    await user.keyboard(" ");
    expect(document.activeElement).toBe(box());
    await user.clear(box());
    await user.keyboard("acme/api{Enter}");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/api" }, keyedAttempt)
    );
    expect(document.activeElement).toBe(box());
    stored.repo = "acme/api";
    written.resolve({} as Issue);
    await settleReads();
    expect(scope.queryByRole("combobox")).toBeNull();
    const landed = scope.getByRole("button", { name: "acme/api, Repository of CORE-1" });
    expect(landed.textContent).toBe("acme/api");
    expect(document.activeElement).toBe(landed);
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    written.resolve({} as Issue);
    patchIssue.mockRestore();
    undraw(view);
  }

  const inherited = draw(
    <RepoControl inRow issueKey="CORE-2" project="CORE" repo={null} resolvedRepo="acme/web" />,
    "inside"
  );
  try {
    const scope = within(inherited.container);
    const text = scope.getByRole("button", { name: "acme/web, Repository of CORE-2" });
    expect(text.textContent).toBe("acme/web");
    expect(classOf(text)).toEqual(expect.arrayContaining(tokens(pageQuietText)));
    expect(classOf(text)).not.toContain(pageInkText);
    expect(document.getElementById(text.getAttribute("aria-describedby") ?? "")?.textContent).toBe(
      `acme/web, ${CONTROL_LABELS.repository_inherited}`
    );
    const words = scope.getByText(CONTROL_LABELS.repository_inherited);
    expect(words.getAttribute("aria-hidden")).toBe("true");
    expect(words.hasAttribute(PAGE_CHROME_ATTRIBUTE)).toBe(true);
    expect(parentOf(words).contains(text)).toBe(true);
    expect(scope.queryByRole("combobox")).toBeNull();
  } finally {
    undraw(inherited);
  }
});

test("inside NoTooltips the repository box fills its row's value and keeps no room a name needs", async () => {
  const user = userEvent.setup();
  const noArrow = "[&::-webkit-calendar-picker-indicator]:hidden";
  const view = draw(
    <div className="flex min-w-0 flex-wrap items-center" data-case="value">
      <RepoControl
        inRow
        issueKey="CORE-1"
        project="CORE"
        repo="cybermonklabs/legion"
        resolvedRepo="cybermonklabs/legion"
      />
    </div>,
    "inside"
  );
  try {
    const scope = within(view.container);
    const value = caseOf(view, "value");
    const line = value.firstElementChild;
    if (line === null) throw new Error("the value holds no control");
    const box = () => scope.getByRole("combobox", { name: "Repository of CORE-1" });
    await user.click(
      scope.getByRole("button", { name: "cybermonklabs/legion, Repository of CORE-1" })
    );
    expect(document.activeElement).toBe(box());
    expect(classOf(line)).toContain("w-full");
    const narrower: string[] = [];
    const held: string[] = [];
    for (let outer: Element | null = box(); outer !== null && outer !== value; ) {
      if (!classOf(outer).includes("w-full")) narrower.push(outer.tagName);
      held.push(...holdsItsLine(outer));
      expect(classOf(outer)).not.toContain("w-[200px]");
      outer = outer.parentElement;
    }
    expect(narrower).toEqual([]);
    expect(held).toEqual([]);
    expect(classOf(box())).toEqual(expect.arrayContaining([noArrow, "min-w-0", "pr-1.5"]));
    expect(classOf(box())).not.toContain("pr-8");
    const place = box().parentElement;
    if (place === null) throw new Error("the box has no place");
    const clear = scope.getByRole("button", { name: "Clear the repository of CORE-1" });
    const following: Element[] = [];
    for (let next = box().nextElementSibling; next !== null; next = next.nextElementSibling) {
      following.push(next);
    }
    expect(following).toContain(clear);
    expect(classOf(clear)).not.toContain("absolute");
    expect(classOf(place)).toEqual(expect.arrayContaining(["relative", "flex-wrap"]));
  } finally {
    undraw(view);
  }
});

const ROW_TEXTS = [
  [`${CONTROL_LABELS.none}, Repository of CORE-1`, null],
  ["acme/api, Repository of CORE-1", "acme/api"],
] as const;

test("inside NoTooltips Escape in the repository box closes the box and not the sheet around it", async () => {
  const user = userEvent.setup();
  for (const surface of ["inside", "outside"] as const) {
    for (const [name, repo] of ROW_TEXTS) {
      const closed: string[] = [];
      const escapes = recordEscapes();
      const view = draw(
        <KeymapProvider>
          <EscapeSheet onClose={() => closed.push("sheet")}>
            <RepoControl inRow issueKey="CORE-1" project="CORE" repo={repo} resolvedRepo={repo} />
          </EscapeSheet>
        </KeymapProvider>,
        surface
      );
      try {
        const scope = within(view.container);
        const box = () =>
          scope.getByRole("combobox", { name: "Repository of CORE-1" }) as HTMLInputElement;
        if (surface === "outside") {
          const trigger = () =>
            scope.getByRole("button", { name: pickNamed("Repository of CORE-1") });
          const listBox = () =>
            within(document.body).queryByRole("combobox", { name: "Search repositories" });
          await waitFor(() => expect(document.activeElement).toBe(trigger()));
          await settleReads();
          await user.keyboard("{Enter}");
          await user.keyboard("x");
          expect((listBox() as HTMLInputElement).value).not.toBe(repo ?? "");

          await user.keyboard("{Escape}");
          expect(listBox()).toBeNull();
          expect(document.activeElement).toBe(trigger());
          expect(closed).toEqual([]);
          expect(escapes.presses.map((event) => event.defaultPrevented)).toEqual([true]);

          await user.keyboard("{Escape}");
          expect(closed).toEqual(["sheet"]);
          continue;
        }
        const text = () => scope.getByRole("button", { name });
        await waitFor(() => expect(document.activeElement).toBe(text()));
        await settleReads();
        await user.keyboard("{Enter}");
        expect(document.activeElement).toBe(box());

        await user.keyboard("{Escape}");
        expect(scope.queryByRole("combobox")).toBeNull();
        expect(document.activeElement).toBe(text());
        expect(closed).toEqual([]);
        expect(escapes.presses.map((event) => event.defaultPrevented)).toEqual([true]);

        await user.keyboard("{Escape}");
        expect(closed).toEqual(["sheet"]);
      } finally {
        escapes.stop();
        undraw(view);
      }
    }
  }
});

test("inside NoTooltips Escape on the repository box's clear control closes the box and not the sheet around it", async () => {
  const user = userEvent.setup();
  const unemulate = emulateChromiumFocusFixup();
  const patchIssue = answerIssuePatches();
  const closed: string[] = [];
  const escapes = recordEscapes();
  const view = draw(
    <KeymapProvider>
      <EscapeSheet onClose={() => closed.push("sheet")}>
        <ReadRepositoryRow
          read={async () => ({ key: "CORE-1", repo: "acme/api", resolved_repo: "acme/api" })}
        />
      </EscapeSheet>
    </KeymapProvider>,
    "inside"
  );
  try {
    const scope = within(view.container);
    const box = () => scope.getByRole("combobox", { name: "Repository of CORE-1" });
    const clearName = "Clear the repository of CORE-1";
    const clear = () => scope.getByRole("button", { name: clearName });
    const textName = "acme/api, Repository of CORE-1";
    const text = () => scope.getByRole("button", { name: textName });
    await scope.findByRole("button", { name: textName });
    await settleReads();
    await act(async () => text().focus());
    await user.keyboard("{Enter}");
    expect(document.activeElement).toBe(box());
    await user.tab();
    expect(document.activeElement).toBe(clear());

    await user.keyboard("{Escape}");
    expect(closed).toEqual([]);
    expect(escapes.presses.map((event) => event.defaultPrevented)).toEqual([true]);
    expect(scope.queryByRole("combobox")).toBeNull();
    expect(scope.queryByRole("button", { name: clearName })).toBeNull();
    expect(document.activeElement).toBe(text());
    expect(patchIssue).not.toHaveBeenCalled();

    await user.keyboard("{Escape}");
    expect(closed).toEqual(["sheet"]);
  } finally {
    escapes.stop();
    patchIssue.mockRestore();
    unemulate();
    undraw(view);
  }
});

test("inside NoTooltips the repository box's clear control is reached by Tab in a row of Details", async () => {
  const user = userEvent.setup();
  const unemulate = emulateChromiumFocusFixup();
  const stored: Pick<Issue, "repo" | "resolved_repo"> = {
    repo: "acme/api",
    resolved_repo: "acme/api",
  };
  const read = mock(async () => ({ key: "CORE-1", ...stored }));
  const written = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => written.promise);
  const view = draw(
    <>
      <ReadRepositoryRow read={read} />
      <button type="button">After the row</button>
    </>,
    "inside"
  );
  try {
    const scope = within(view.container);
    const textName = "acme/api, Repository of CORE-1";
    const text = () => scope.getByRole("button", { name: textName });
    const box = () => scope.getByRole("combobox", { name: "Repository of CORE-1" });
    const clear = () => scope.getByRole("button", { name: "Clear the repository of CORE-1" });
    const after = scope.getByRole("button", { name: "After the row" });
    await scope.findByRole("button", { name: textName });
    await settleReads();

    await user.click(text());
    expect(document.activeElement).toBe(box());
    await user.tab();
    expect(document.activeElement).toBe(clear());
    expect(box()).toBeInTheDocument();
    expect(patchIssue).not.toHaveBeenCalled();

    await user.tab({ shift: true });
    expect(document.activeElement).toBe(box());
    expect(clear()).toBeInTheDocument();

    await user.tab();
    expect(document.activeElement).toBe(clear());
    await user.tab();
    expect(document.activeElement).toBe(after);
    expect(scope.queryByRole("combobox")).toBeNull();
    expect(text()).toBeInTheDocument();
    expect(patchIssue).not.toHaveBeenCalled();

    await user.click(text());
    expect(document.activeElement).toBe(box());
    await user.tab();
    expect(document.activeElement).toBe(clear());
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: null }, keyedAttempt)
    );
    expect(scope.queryByRole("button", { name: "Clear the repository of CORE-1" })).toBeNull();
    expect(document.activeElement).not.toBe(document.body);
    expect(document.activeElement).toBe(box());
    stored.repo = null;
    stored.resolved_repo = "acme/web";
    written.resolve({} as Issue);
    await settleReads();
    expect(scope.queryByRole("combobox")).toBeNull();
    const landed = scope.getByRole("button", { name: "acme/web, Repository of CORE-1" });
    expect(document.activeElement).not.toBe(document.body);
    expect(document.activeElement).toBe(landed);
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    written.resolve({} as Issue);
    patchIssue.mockRestore();
    unemulate();
    undraw(view);
  }
});

test("inside NoTooltips a focus moved elsewhere as a repository row opens its box stays there", async () => {
  for (const [name, repo] of ROW_TEXTS) {
    const view = draw(
      <>
        <RepoControl inRow issueKey="CORE-1" project="CORE" repo={repo} resolvedRepo={repo} />
        <button type="button">Elsewhere</button>
      </>,
      "inside"
    );
    try {
      await settleReads();
      const scope = within(view.container);
      const pressed = scope.getByRole("button", { name });
      const elsewhere = scope.getByRole("button", { name: "Elsewhere" });
      await act(async () => {
        pressed.click();
        elsewhere.focus();
      });
      expect(scope.getByRole("combobox", { name: "Repository of CORE-1" })).toBeInTheDocument();
      expect(document.activeElement).toBe(elsewhere);
    } finally {
      undraw(view);
    }
  }
});

test("inside NoTooltips a repository row keeps the box and its refused draft when the box is left", async () => {
  const user = userEvent.setup();
  for (const [name, repo] of ROW_TEXTS) {
    const view = draw(
      <>
        <RepoControl inRow issueKey="CORE-1" project="CORE" repo={repo} resolvedRepo={repo} />
        <button type="button">Elsewhere</button>
      </>,
      "inside"
    );
    try {
      await settleReads();
      const scope = within(view.container);
      await user.click(scope.getByRole("button", { name }));
      const box = scope.getByRole("combobox", { name: "Repository of CORE-1" }) as HTMLInputElement;
      expect(document.activeElement).toBe(box);
      await user.clear(box);
      await user.keyboard("nope");
      await user.click(scope.getByRole("button", { name: "Elsewhere" }));
      await settleReads();
      expect(scope.getByRole("combobox", { name: "Repository of CORE-1" })).toBe(box);
      expect(box.value).toBe("nope");
      expect(scope.getByRole("alert").textContent).toBe("Write the repository as owner/name.");
      expect(scope.queryByRole("button", { name })).toBeNull();
      expect(document.activeElement).toBe(scope.getByRole("button", { name: "Elsewhere" }));
    } finally {
      undraw(view);
    }
  }
});

/** Blurs `holder` as a switch to another tab or window blurs the control that holds the focus:
 *  the document has no focus then, no control takes it, and the document keeps it on `holder`. */
async function blurWithTheWindow(holder: HTMLElement): Promise<void> {
  const hasFocus = spyOn(document, "hasFocus").mockReturnValue(false);
  try {
    fireEvent.blur(holder);
  } finally {
    hasFocus.mockRestore();
  }
  await settleReads();
}

test("inside NoTooltips a repository box keeps itself and its focus when the window loses the focus", async () => {
  const user = userEvent.setup();
  const clearName = "Clear the repository of CORE-1";
  for (const [name, repo] of ROW_TEXTS) {
    const view = draw(
      <RepoControl inRow issueKey="CORE-1" project="CORE" repo={repo} resolvedRepo={repo} />,
      "inside"
    );
    try {
      await settleReads();
      const scope = within(view.container);
      await user.click(scope.getByRole("button", { name }));
      const box = scope.getByRole("combobox", { name: "Repository of CORE-1" });
      expect(document.activeElement).toBe(box);

      await blurWithTheWindow(box);
      expect(scope.queryByRole("combobox", { name: "Repository of CORE-1" })).toBe(box);
      expect(scope.queryByRole("button", { name })).toBeNull();
      expect(document.activeElement).toBe(box);
      if (repo === null) continue;

      await user.tab();
      const clear = scope.getByRole("button", { name: clearName });
      expect(document.activeElement).toBe(clear);
      await blurWithTheWindow(clear);
      expect(scope.queryByRole("combobox", { name: "Repository of CORE-1" })).toBe(box);
      expect(scope.queryByRole("button", { name: clearName })).toBe(clear);
      expect(scope.queryByRole("button", { name })).toBeNull();
      expect(document.activeElement).toBe(clear);
    } finally {
      undraw(view);
    }
  }
});

test("inside NoTooltips a close of the priorities' picker keeps the focus on its trigger until the issue is read", async () => {
  const user = userEvent.setup();
  for (const surface of ["inside", "outside"] as const) {
    for (const reader of ["waits", "moves on"] as const) {
      for (const write of ["lands", "fails"] as const) {
        const unemulate = emulateChromiumFocusFixup();
        const reads = issueReads([]);
        const written = Promise.withResolvers<Issue>();
        const patchIssue = answerIssuePatches().mockImplementation(() => written.promise);
        const view = draw(
          <>
            <button type="button">Elsewhere</button>
            <ReadPriorityLine inRow={surface === "inside"} read={reads.read} />
          </>,
          surface
        );
        try {
          const scope = within(view.container);
          await scope.findByRole("button", { name: triggerName(surface) });
          const trigger = triggerOf(view, surface);
          trigger.focus();
          await user.keyboard("{Enter}");
          await pickerOf(view);
          const listbox = within(view.baseElement).getByRole("listbox", {
            name: "Priorities options",
          });
          await waitFor(() => expect(within(listbox).getAllByRole("option")).toHaveLength(2));
          await user.keyboard("{Enter}");
          await user.keyboard("{Escape}");
          await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
          expect(patchIssue.mock.calls[0]?.[1].advances).toEqual(["evals-now"]);
          await settleReads();
          expect(pickerShown(view)).toBe(false);
          expectRefusedHoldingFocus(trigger);
          await user.keyboard("{Enter}");
          await settleReads();
          expect(pickerShown(view)).toBe(false);
          expectRefusedHoldingFocus(trigger);
          const elsewhere = scope.getByRole("button", { name: "Elsewhere" });
          if (reader === "moves on") elsewhere.focus();

          const answerReread = await landHeld(reads.read, CORE_ISSUE_KEY, () => {
            if (write === "fails") {
              written.reject(new Error("the connection dropped"));
              return;
            }
            reads.advances = ["evals-now"];
            written.resolve({} as Issue);
          });
          expect(trigger.isConnected).toBe(true);
          if (surface === "inside" && reader === "waits") {
            await user.keyboard("{Enter}");
            await settleReads();
            expect(pickerShown(view)).toBe(false);
            expectRefusedHoldingFocus(trigger);
          } else if (surface === "outside") {
            expect(trigger.hasAttribute("aria-disabled")).toBe(false);
            expect(document.activeElement).toBe(reader === "waits" ? trigger : elsewhere);
          }

          answerReread(reads.answer());
          if (write === "lands") {
            await scope.findByRole("link", { name: "#1 Evals collecting data now" });
          } else {
            await scope.findByRole("alert");
          }
          await settleReads();
          expect(trigger.isConnected).toBe(true);
          expect(trigger.hasAttribute("aria-disabled")).toBe(false);
          expect(trigger.hasAttribute("disabled")).toBe(false);
          expect(document.activeElement).toBe(reader === "waits" ? trigger : elsewhere);
          expect(patchIssue).toHaveBeenCalledTimes(1);
        } finally {
          written.resolve({} as Issue);
          patchIssue.mockRestore();
          undraw(view);
          unemulate();
        }
      }
    }
  }
});

test("inside NoTooltips the trigger of a disabled priority line is disabled and opens no picker", async () => {
  const user = userEvent.setup();
  for (const surface of ["inside", "outside"] as const) {
    const view = draw(
      <IssuePriorityLine
        disabled
        inRow={surface === "inside"}
        issue={{ advances: [], advances_revision: 1, key: "CORE-1" }}
      />,
      surface
    );
    try {
      const trigger = triggerOf(view, surface);
      expect(trigger).toBeDisabled();
      expect(trigger.hasAttribute("aria-disabled")).toBe(false);
      await user.click(trigger);
      await settleReads();
      expect(pickerShown(view)).toBe(false);
    } finally {
      undraw(view);
    }
  }
});

function artifactRead(id: string) {
  return queryOptions({ queryFn: () => api.getArtifact(id), queryKey: ["artifact", id] });
}

function ReadApprovalChip({ id }: { id: string }): ReactNode {
  const read = useQuery(artifactRead(id));
  return read.data === undefined ? null : <ApprovalChip artifact={read.data} variant="header" />;
}

function awaitingSpec(): Artifact {
  return doc(SPEC_ID, "spec.md", { latest_version: 2, state: "awaiting", waiting_on: "human" });
}

function specReview(state: ArtifactReview["state"], reason: string | null = null): ArtifactReview {
  return {
    actor: { id: "alice", kind: "user" },
    artifact_id: SPEC_ID,
    ask_id: null,
    carries_version: null,
    content_sha256: null,
    content_sha256_source: null,
    created_at: "2026-09-11T00:00:00Z",
    id: "review-1",
    kind: "person",
    reason,
    state,
    version: 2,
  };
}

interface ReadStub<Answer> {
  readonly mock: { readonly calls: readonly unknown[] };
  mockImplementation(read: () => Promise<Answer>): unknown;
}

async function landHeld<Answer>(
  read: ReadStub<Answer>,
  queryKey: QueryKey,
  land: () => void
): Promise<(answer: Answer) => void> {
  const made = read.mock.calls.length;
  const reread = Promise.withResolvers<Answer>();
  read.mockImplementation(() => heldRead(queryKey, reread.promise));
  land();
  await waitFor(() => expect(read).toHaveBeenCalledTimes(made + 1));
  await settleReads();
  return reread.resolve;
}

function expectRefusedHoldingFocus(control: HTMLElement): void {
  expect(document.activeElement).toBe(control);
  expect(control.getAttribute("aria-disabled")).toBe("true");
  expect(control.hasAttribute("disabled")).toBe(false);
}

function expectDisabledAsOnMain(control: HTMLElement): void {
  expect(control.hasAttribute("disabled")).toBe(true);
  expect(control.hasAttribute("aria-disabled")).toBe(false);
}

test("inside NoTooltips Approve pressed by Enter keeps the focus until the approval is read, then hands it to the chip", async () => {
  const user = userEvent.setup();
  const approved = doc(SPEC_ID, "spec.md", { latest_version: 2, state: "approved", version: 2 });
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    stubs.getArtifact.mockResolvedValue(awaitingSpec());
    const written = Promise.withResolvers<ArtifactReview>();
    const createArtifactReview = answerArtifactReviews().mockImplementation(() => written.promise);
    const view = draw(<ReadApprovalChip id={SPEC_ID} />, surface);
    try {
      const scope = within(view.container);
      const approve = (await scope.findByRole("button", {
        name: "Approve",
      })) as HTMLButtonElement;
      approve.focus();
      await user.keyboard("{Enter}");
      await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
      await settleReads();
      expectRefusedHoldingFocus(approve);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(createArtifactReview).toHaveBeenCalledTimes(1);

      const answerReread = await landHeld(stubs.getArtifact, artifactRead(SPEC_ID).queryKey, () =>
        written.resolve(specReview("approved"))
      );
      expect(approve.isConnected).toBe(true);
      if (surface === "inside") {
        await user.keyboard("{Enter}");
        await settleReads();
        expect(createArtifactReview).toHaveBeenCalledTimes(1);
        expectRefusedHoldingFocus(approve);
      } else {
        expect(approve.hasAttribute("aria-disabled")).toBe(false);
        expect(approve.hasAttribute("disabled")).toBe(false);
        expect(document.activeElement).toBe(approve);
      }

      answerReread(approved);
      const chip = await scope.findByRole("button", { name: "Approved v2" });
      await settleReads();
      expect(approve.isConnected).toBe(false);
      expect(document.activeElement).toBe(surface === "inside" ? chip : document.body);
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
    } finally {
      written.reject(new Error("the connection dropped"));
      createArtifactReview.mockRestore();
      undraw(view);
      unemulate();
    }
  }
});

test("inside NoTooltips Approve keeps the focus when its write fails and takes the next press", async () => {
  const user = userEvent.setup();
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    stubs.getArtifact.mockResolvedValue(awaitingSpec());
    const written = Promise.withResolvers<ArtifactReview>();
    const createArtifactReview = answerArtifactReviews().mockImplementation(() => written.promise);
    const view = draw(<ReadApprovalChip id={SPEC_ID} />, surface);
    try {
      const scope = within(view.container);
      const approve = (await scope.findByRole("button", {
        name: "Approve",
      })) as HTMLButtonElement;
      approve.focus();
      await user.keyboard("{Enter}");
      await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
      await settleReads();
      expectRefusedHoldingFocus(approve);

      written.reject(new Error("the connection dropped"));
      await waitFor(() => expect(approve.hasAttribute("aria-disabled")).toBe(false));
      await settleReads();
      expect(approve.isConnected).toBe(true);
      expect(approve.hasAttribute("aria-disabled")).toBe(false);
      expect(approve.hasAttribute("disabled")).toBe(false);
      expect(document.activeElement).toBe(approve);

      await user.keyboard("{Enter}");
      await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
    } finally {
      createArtifactReview.mockRestore();
      undraw(view);
      unemulate();
    }
  }
});

test("inside NoTooltips Approve leaves a focus the reader moved elsewhere where it is", async () => {
  const user = userEvent.setup();
  const approved = doc(SPEC_ID, "spec.md", { latest_version: 2, state: "approved", version: 2 });
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    stubs.getArtifact.mockResolvedValue(awaitingSpec());
    const written = Promise.withResolvers<ArtifactReview>();
    const createArtifactReview = answerArtifactReviews().mockImplementation(() => written.promise);
    const view = draw(
      <>
        <ReadApprovalChip id={SPEC_ID} />
        <button type="button">Elsewhere</button>
      </>,
      surface
    );
    try {
      const scope = within(view.container);
      const approve = await scope.findByRole("button", { name: "Approve" });
      approve.focus();
      await user.keyboard("{Enter}");
      await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
      const elsewhere = scope.getByRole("button", { name: "Elsewhere" });
      elsewhere.focus();

      const answerReread = await landHeld(stubs.getArtifact, artifactRead(SPEC_ID).queryKey, () =>
        written.resolve(specReview("approved"))
      );
      expect(document.activeElement).toBe(elsewhere);
      answerReread(approved);
      await scope.findByRole("button", { name: "Approved v2" });
      await settleReads();
      expect(approve.isConnected).toBe(false);
      expect(document.activeElement).toBe(elsewhere);
    } finally {
      written.reject(new Error("the connection dropped"));
      createArtifactReview.mockRestore();
      undraw(view);
      unemulate();
    }
  }
});

test("inside NoTooltips the Request changes dialog keeps its focus until the change request is read", async () => {
  const user = userEvent.setup();
  const reason = "The plan names no owner";
  const changesRequested = doc(SPEC_ID, "spec.md", {
    latest_version: 2,
    state: "changes_requested",
    version: 2,
  });
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    stubs.getArtifact.mockResolvedValue(awaitingSpec());
    const written = Promise.withResolvers<ArtifactReview>();
    const createArtifactReview = answerArtifactReviews().mockImplementation(() => written.promise);
    const view = draw(
      <KeymapProvider>
        <ReadApprovalChip id={SPEC_ID} />
      </KeymapProvider>,
      surface
    );
    try {
      const scope = within(view.container);
      const requestChanges = await scope.findByRole("button", { name: "Request changes" });
      requestChanges.focus();
      await user.keyboard("{Enter}");
      const dialog = within(await scope.findByRole("dialog", { name: "Request changes" }));
      const box = dialog.getByRole("textbox", { name: "Reason" });
      await user.type(box, reason);
      const submit = dialog.getByRole("button", { name: "Request changes" });
      const cancel = dialog.getByRole("button", { name: "Cancel" });
      act(() => {
        submit.focus();
      });
      await user.keyboard("{Enter}");
      await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
      await waitFor(() => expect(submit.textContent).toBe("Submitting…"));
      await settleReads();

      if (surface === "outside") {
        for (const [control, name] of [
          [box, "the reason box"],
          [submit, "the dialog's Request changes"],
          [cancel, "Cancel"],
          [requestChanges, "the header's Request changes"],
        ] as const) {
          expect(heldNotDisabled(control as HTMLButtonElement, name)).toBe(true);
        }
        expect(box.hasAttribute("readonly")).toBe(true);
        expect(document.activeElement).toBe(submit);
        expectRefusedHoldingFocus(submit);
        await user.keyboard("{Enter}");
        await settleReads();
        expect(createArtifactReview).toHaveBeenCalledTimes(1);
        expectRefusedHoldingFocus(submit);
        await user.keyboard("{Escape}");
        await waitFor(() => expect(scope.queryByRole("dialog")).toBeNull());
        continue;
      }

      expect(box.hasAttribute("disabled")).toBe(false);
      expect(box.hasAttribute("readonly")).toBe(true);
      expect(dialog.queryByRole("button", { name: "Cancel" })).toBeNull();
      const close = dialog.getByRole("button", { name: "Close" });
      expect(close).toBe(cancel);
      expect(close.hasAttribute("aria-disabled")).toBe(false);
      expect(close.hasAttribute("disabled")).toBe(false);
      expect(requestChanges.getAttribute("aria-disabled")).toBe("true");
      expect(requestChanges.hasAttribute("disabled")).toBe(false);
      expectRefusedHoldingFocus(submit);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
      expectRefusedHoldingFocus(submit);
      expect(requestChanges.getAttribute("aria-disabled")).toBe("true");
      expect(scope.queryByRole("dialog")).not.toBeNull();

      submit.focus();
      const answerReread = await landHeld(stubs.getArtifact, artifactRead(SPEC_ID).queryKey, () =>
        written.resolve(specReview("changes_requested", reason))
      );
      expect(scope.queryByRole("dialog")).not.toBeNull();
      await user.keyboard("{Enter}");
      await settleReads();
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
      expect(submit.textContent).toBe("Submitting…");
      expectRefusedHoldingFocus(submit);

      answerReread(changesRequested);
      await scope.findByRole("button", { name: "Changes requested" });
      await waitFor(() => expect(scope.queryByRole("dialog")).toBeNull());
      await settleReads();
      expect(document.activeElement).toBe(requestChanges);
      expect(requestChanges.hasAttribute("aria-disabled")).toBe(false);
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
    } finally {
      written.reject(new Error("the connection dropped"));
      createArtifactReview.mockRestore();
      undraw(view);
      unemulate();
    }
  }
});

async function sendChangeRequest(
  user: UserEvent,
  view: RenderResult,
  createArtifactReview: Mock<typeof api.createArtifactReview>,
  reason: string
): Promise<{ approve: HTMLElement | null; requestChanges: HTMLElement }> {
  const scope = within(view.container);
  const requestChanges = await scope.findByRole("button", { name: "Request changes" });
  const approve = scope.queryByRole("button", { name: "Approve" });
  requestChanges.focus();
  await user.keyboard("{Enter}");
  const dialog = within(await scope.findByRole("dialog", { name: "Request changes" }));
  await user.type(dialog.getByRole("textbox", { name: "Reason" }), reason);
  act(() => {
    dialog.getByRole("button", { name: "Request changes" }).focus();
  });
  await user.keyboard("{Enter}");
  await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
  await settleReads();
  return { approve, requestChanges };
}

function reviewVersionMoved(): ApiError {
  return new ApiError(409, {
    code: "REVIEW_VERSION_MOVED",
    error: "The review would record version 3; read it first.",
  });
}

test("inside NoTooltips Escape closes the Request changes dialog while its change request is out and leaves the write going", async () => {
  const user = userEvent.setup();
  const reason = "The plan names no owner";
  const changesRequested = doc(SPEC_ID, "spec.md", {
    latest_version: 2,
    state: "changes_requested",
    version: 2,
  });
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    stubs.getArtifact.mockResolvedValue(awaitingSpec());
    const written = Promise.withResolvers<ArtifactReview>();
    const createArtifactReview = answerArtifactReviews().mockImplementation(() => written.promise);
    const view = draw(
      <KeymapProvider>
        <ReadApprovalChip id={SPEC_ID} />
      </KeymapProvider>,
      surface
    );
    try {
      const scope = within(view.container);
      const { approve, requestChanges } = await sendChangeRequest(
        user,
        view,
        createArtifactReview,
        reason
      );
      if (approve === null) throw new Error("the chip draws no Approve");
      await user.keyboard("{Escape}");
      await waitFor(() => expect(scope.queryByRole("dialog")).toBeNull());
      await settleReads();

      if (surface === "outside") {
        for (const control of [approve, requestChanges]) {
          expect(control.hasAttribute("disabled")).toBe(false);
          expect(control.hasAttribute("aria-disabled")).toBe(false);
        }
        continue;
      }

      expectRefusedHoldingFocus(requestChanges);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(scope.queryByRole("dialog")).toBeNull();
      expectRefusedHoldingFocus(requestChanges);
      approve.focus();
      expectRefusedHoldingFocus(approve);
      await user.keyboard("{Enter}");
      await settleReads();
      expectRefusedHoldingFocus(approve);
      expect(createArtifactReview).toHaveBeenCalledTimes(1);

      requestChanges.focus();
      const answerReread = await landHeld(stubs.getArtifact, artifactRead(SPEC_ID).queryKey, () =>
        written.resolve(specReview("changes_requested", reason))
      );
      await user.keyboard("{Enter}");
      await settleReads();
      expect(scope.queryByRole("dialog")).toBeNull();
      expectRefusedHoldingFocus(requestChanges);
      expect(approve.getAttribute("aria-disabled")).toBe("true");

      answerReread(changesRequested);
      await scope.findByRole("button", { name: "Changes requested" });
      await waitFor(() => expect(requestChanges.hasAttribute("aria-disabled")).toBe(false));
      await settleReads();
      expect(document.activeElement).toBe(requestChanges);
      expect(approve.hasAttribute("aria-disabled")).toBe(false);
      expect(scope.queryByRole("dialog")).toBeNull();
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
    } finally {
      written.reject(new Error("the connection dropped"));
      createArtifactReview.mockRestore();
      undraw(view);
      unemulate();
    }
  }
});

test("inside NoTooltips the Request changes dialog's Close closes it while its change request is out and leaves the write going", async () => {
  const user = userEvent.setup();
  const reason = "The plan names no owner";
  const changesRequested = doc(SPEC_ID, "spec.md", {
    latest_version: 2,
    state: "changes_requested",
    version: 2,
  });
  for (const press of ["Enter", "click", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    stubs.getArtifact.mockResolvedValue(awaitingSpec());
    const written = Promise.withResolvers<ArtifactReview>();
    const createArtifactReview = answerArtifactReviews().mockImplementation(() => written.promise);
    const view = draw(
      <KeymapProvider>
        <ReadApprovalChip id={SPEC_ID} />
      </KeymapProvider>,
      press === "outside" ? "outside" : "inside"
    );
    try {
      const scope = within(view.container);
      const { approve, requestChanges } = await sendChangeRequest(
        user,
        view,
        createArtifactReview,
        reason
      );
      if (approve === null) throw new Error("the chip draws no Approve");
      const dialog = within(scope.getByRole("dialog", { name: "Request changes" }));

      if (press === "outside") {
        expect(dialog.queryByRole("button", { name: "Close" })).toBeNull();
        const cancel = dialog.getByRole("button", { name: "Cancel" }) as HTMLButtonElement;
        expect(heldNotDisabled(cancel, "Cancel")).toBe(true);
        continue;
      }

      expect(dialog.queryByRole("button", { name: "Cancel" })).toBeNull();
      const close = dialog.getByRole("button", { name: "Close" });
      expect(close.hasAttribute("aria-disabled")).toBe(false);
      expect(close.hasAttribute("disabled")).toBe(false);
      if (press === "Enter") {
        close.focus();
        await user.keyboard("{Enter}");
      } else {
        await user.click(close);
      }
      await waitFor(() => expect(scope.queryByRole("dialog")).toBeNull());
      await settleReads();

      expectRefusedHoldingFocus(requestChanges);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(scope.queryByRole("dialog")).toBeNull();
      expectRefusedHoldingFocus(requestChanges);
      approve.focus();
      expectRefusedHoldingFocus(approve);
      await user.keyboard("{Enter}");
      await settleReads();
      expectRefusedHoldingFocus(approve);
      expect(createArtifactReview).toHaveBeenCalledTimes(1);

      requestChanges.focus();
      const answerReread = await landHeld(stubs.getArtifact, artifactRead(SPEC_ID).queryKey, () =>
        written.resolve(specReview("changes_requested", reason))
      );
      await user.keyboard("{Enter}");
      await settleReads();
      expect(scope.queryByRole("dialog")).toBeNull();
      expectRefusedHoldingFocus(requestChanges);
      expect(approve.getAttribute("aria-disabled")).toBe("true");

      answerReread(changesRequested);
      await scope.findByRole("button", { name: "Changes requested" });
      await waitFor(() => expect(requestChanges.hasAttribute("aria-disabled")).toBe(false));
      await settleReads();
      expect(document.activeElement).toBe(requestChanges);
      expect(approve.hasAttribute("aria-disabled")).toBe(false);
      expect(scope.queryByRole("dialog")).toBeNull();
      expect(createArtifactReview).toHaveBeenCalledTimes(1);

      await user.keyboard("{Enter}");
      const next = within(await scope.findByRole("dialog", { name: "Request changes" }));
      await settleReads();
      expect(next.getByRole("button", { name: "Cancel" }).hasAttribute("aria-disabled")).toBe(
        false
      );
      expect(next.queryByRole("button", { name: "Close" })).toBeNull();
    } finally {
      written.reject(new Error("the connection dropped"));
      createArtifactReview.mockRestore();
      undraw(view);
      unemulate();
    }
  }
});

test("inside NoTooltips a refused change request keeps its dialog, its error and its focus", async () => {
  const user = userEvent.setup();
  const reason = "The plan names no owner";
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    stubs.getArtifact.mockResolvedValue(awaitingSpec());
    const refuse: ((error: Error) => void)[] = [];
    const createArtifactReview = answerArtifactReviews().mockImplementation(() => {
      const written = Promise.withResolvers<ArtifactReview>();
      refuse.push(written.reject);
      return written.promise;
    });
    const view = draw(
      <KeymapProvider>
        <ReadApprovalChip id={SPEC_ID} />
      </KeymapProvider>,
      surface
    );
    try {
      const scope = within(view.container);
      const { requestChanges } = await sendChangeRequest(user, view, createArtifactReview, reason);
      const box = scope.getByRole("dialog", { name: "Request changes" });
      const dialog = within(box);
      const submit = dialog.getByRole("button", { name: "Submitting…" });
      for (const sent of [1, 2]) {
        if (sent === 2) {
          await user.keyboard("{Enter}");
          await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
          await settleReads();
        }
        expect(dialog.queryByRole("alert")).toBeNull();
        refuse.at(-1)?.(reviewVersionMoved());
        const alert = await dialog.findByRole("alert");
        await settleReads();
        expect(alert.textContent).toBe("Could not request changes. Try again.");
        expect(scope.getByRole("dialog", { name: "Request changes" })).toBe(box);
        expect(dialog.getByRole("textbox", { name: "Reason" })).toHaveValue(reason);
        expect(submit.hasAttribute("disabled")).toBe(false);
        expect(submit.hasAttribute("aria-disabled")).toBe(false);
        expect(document.activeElement).toBe(submit);
      }

      await user.keyboard("{Escape}");
      await waitFor(() => expect(scope.queryByRole("dialog")).toBeNull());
      await settleReads();
      expect(document.activeElement).toBe(requestChanges);
      expect(requestChanges.hasAttribute("disabled")).toBe(false);
      expect(requestChanges.hasAttribute("aria-disabled")).toBe(false);
      expect(createArtifactReview).toHaveBeenCalledTimes(2);
    } finally {
      createArtifactReview.mockRestore();
      undraw(view);
      unemulate();
    }
  }
});

test("inside NoTooltips a change request refused after its dialog closed lets the dialog open again", async () => {
  const user = userEvent.setup();
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    stubs.getArtifact.mockResolvedValue(awaitingSpec());
    const written = Promise.withResolvers<ArtifactReview>();
    const createArtifactReview = answerArtifactReviews().mockImplementation(() => written.promise);
    const view = draw(
      <KeymapProvider>
        <ReadApprovalChip id={SPEC_ID} />
      </KeymapProvider>,
      surface
    );
    try {
      const scope = within(view.container);
      const { approve, requestChanges } = await sendChangeRequest(
        user,
        view,
        createArtifactReview,
        "The plan names no owner"
      );
      await user.keyboard("{Escape}");
      await waitFor(() => expect(scope.queryByRole("dialog")).toBeNull());
      await settleReads();
      written.reject(reviewVersionMoved());
      await waitFor(() => expect(requestChanges.hasAttribute("aria-disabled")).toBe(false));
      await settleReads();
      expect(document.activeElement).toBe(requestChanges);
      for (const control of [approve, requestChanges]) {
        expect(control?.hasAttribute("disabled")).toBe(false);
        expect(control?.hasAttribute("aria-disabled")).toBe(false);
      }

      await user.keyboard("{Enter}");
      const dialog = within(await scope.findByRole("dialog", { name: "Request changes" }));
      await settleReads();
      expect(dialog.getByRole("textbox", { name: "Reason" })).toHaveValue("");
      expect(dialog.queryByRole("alert")?.textContent).toBe(
        surface === "inside" ? "Could not request changes. Try again." : undefined
      );
      await user.keyboard("{Escape}");
      await waitFor(() => expect(scope.queryByRole("dialog")).toBeNull());
      await settleReads();
      expect(document.activeElement).toBe(requestChanges);
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
    } finally {
      createArtifactReview.mockRestore();
      undraw(view);
      unemulate();
    }
  }
});

test("inside NoTooltips Request changes opens no dialog while Approve's write is out", async () => {
  const user = userEvent.setup();
  const approved = doc(SPEC_ID, "spec.md", { latest_version: 2, state: "approved", version: 2 });
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    stubs.getArtifact.mockResolvedValue(awaitingSpec());
    const written = Promise.withResolvers<ArtifactReview>();
    const createArtifactReview = answerArtifactReviews().mockImplementation(() => written.promise);
    const view = draw(<ReadApprovalChip id={SPEC_ID} />, surface);
    try {
      const scope = within(view.container);
      const approve = await scope.findByRole("button", { name: "Approve" });
      approve.focus();
      await user.keyboard("{Enter}");
      await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
      await settleReads();
      const requestChanges = scope.getByRole("button", { name: "Request changes" });
      if (surface === "outside") {
        expect(heldNotDisabled(requestChanges as HTMLButtonElement, "Request changes")).toBe(true);
        continue;
      }

      requestChanges.focus();
      expectRefusedHoldingFocus(requestChanges);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(scope.queryByRole("dialog")).toBeNull();
      expectRefusedHoldingFocus(requestChanges);

      const answerReread = await landHeld(stubs.getArtifact, artifactRead(SPEC_ID).queryKey, () =>
        written.resolve(specReview("approved"))
      );
      expect(document.activeElement).toBe(requestChanges);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(scope.queryByRole("dialog")).toBeNull();
      expectRefusedHoldingFocus(requestChanges);

      answerReread(approved);
      await scope.findByRole("button", { name: "Approved v2" });
      await settleReads();
      expect(requestChanges.hasAttribute("aria-disabled")).toBe(false);
      expect(document.activeElement).toBe(requestChanges);
      expect(scope.queryByRole("dialog")).toBeNull();
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
    } finally {
      written.reject(new Error("the connection dropped"));
      createArtifactReview.mockRestore();
      undraw(view);
      unemulate();
    }
  }
});

function ReadWaitingApprovalChip({ id }: { id: string }): ReactNode {
  const read = useQuery(artifactRead(id));
  return read.data === undefined ? null : (
    <ApprovalChip
      artifact={read.data}
      showActions={read.data.approval?.state === "awaiting"}
      variant="header"
    />
  );
}

test("inside NoTooltips a change request whose read removes Request changes hands the focus to the chip", async () => {
  const user = userEvent.setup();
  const changesRequested = doc(SPEC_ID, "spec.md", {
    latest_version: 2,
    state: "changes_requested",
    version: 2,
  });
  for (const surface of ["inside", "outside"] as const) {
    let read = awaitingSpec();
    stubs.getArtifact.mockImplementation(async () => read);
    const createArtifactReview = answerArtifactReviews().mockImplementation(async () => {
      read = changesRequested;
      return specReview("changes_requested", "The plan names no owner");
    });
    const view = draw(<ReadWaitingApprovalChip id={SPEC_ID} />, surface);
    try {
      const scope = within(view.container);
      const requestChanges = await scope.findByRole("button", { name: "Request changes" });
      requestChanges.focus();
      await user.keyboard("{Enter}");
      const dialog = within(await scope.findByRole("dialog", { name: "Request changes" }));
      await user.type(dialog.getByRole("textbox", { name: "Reason" }), "The plan names no owner");
      act(() => {
        dialog.getByRole("button", { name: "Request changes" }).focus();
      });
      await user.keyboard("{Enter}");
      const chip = await scope.findByRole("button", { name: "Changes requested" });
      await waitFor(() => expect(scope.queryByRole("dialog")).toBeNull());
      await settleReads();
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
      expect(scope.queryByRole("button", { name: "Request changes" })).toBeNull();
      expect(document.activeElement).toBe(surface === "inside" ? chip : document.body);
    } finally {
      createArtifactReview.mockRestore();
      undraw(view);
    }
  }
});

test("inside NoTooltips a change request whose dialog was closed hands the focus to the chip once its read removes Request changes", async () => {
  const user = userEvent.setup();
  const reason = "The plan names no owner";
  const changesRequested = doc(SPEC_ID, "spec.md", {
    latest_version: 2,
    state: "changes_requested",
    version: 2,
  });
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    stubs.getArtifact.mockResolvedValue(awaitingSpec());
    const written = Promise.withResolvers<ArtifactReview>();
    const createArtifactReview = answerArtifactReviews().mockImplementation(() => written.promise);
    const view = draw(
      <KeymapProvider>
        <ReadWaitingApprovalChip id={SPEC_ID} />
      </KeymapProvider>,
      surface
    );
    try {
      const scope = within(view.container);
      const { requestChanges } = await sendChangeRequest(user, view, createArtifactReview, reason);
      await user.keyboard("{Escape}");
      await waitFor(() => expect(scope.queryByRole("dialog")).toBeNull());
      await settleReads();
      expect(document.activeElement).toBe(requestChanges);

      const answerReread = await landHeld(stubs.getArtifact, artifactRead(SPEC_ID).queryKey, () =>
        written.resolve(specReview("changes_requested", reason))
      );
      answerReread(changesRequested);
      const chip = await scope.findByRole("button", { name: "Changes requested" });
      await waitFor(() => expect(requestChanges.isConnected).toBe(false));
      await settleReads();
      expect(document.activeElement).toBe(surface === "inside" ? chip : document.body);
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
    } finally {
      written.reject(new Error("the connection dropped"));
      createArtifactReview.mockRestore();
      undraw(view);
      unemulate();
    }
  }
});

async function withCopyFallback(run: (copied: string[]) => Promise<void>): Promise<void> {
  const originalClipboard = navigator.clipboard;
  const originalExecCommand = document.execCommand;
  const copied: string[] = [];
  Object.defineProperty(document, "execCommand", {
    configurable: true,
    value: (command: string) => {
      copied.push(command);
      return true;
    },
  });
  const select = spyOn(HTMLTextAreaElement.prototype, "select").mockImplementation(function (
    this: HTMLTextAreaElement
  ) {
    this.focus();
  });
  try {
    await run(copied);
  } finally {
    select.mockRestore();
    setClipboard(originalClipboard);
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: originalExecCommand,
    });
  }
}

function setClipboard(clipboard: Pick<Clipboard, "writeText"> | undefined): void {
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: clipboard });
}

test("a copy pressed by Enter keeps the focus on its button", async () => {
  const user = userEvent.setup();
  await withCopyFallback(async (copied) => {
    for (const surface of ["inside", "outside"] as const) {
      for (const clipboard of ["missing", "refusing"] as const) {
        setClipboard(
          clipboard === "missing"
            ? undefined
            : { writeText: async () => Promise.reject(new Error("denied")) }
        );
        copied.length = 0;
        const view = draw(<CopyButton value="CORE-1" what="issue key" />, surface);
        try {
          const scope = within(view.container);
          const button = scope.getByRole("button", { name: "Copy issue key CORE-1" });
          for (let press = 0; press < 2; press += 1) {
            if (press > 0) expect(scope.queryByText("Copied")).not.toBeNull();
            button.focus();
            await user.keyboard("{Enter}");
            await scope.findByText("Copied");
            await settleReads();
            expect(copied).toHaveLength(press + 1);
            const focus =
              document.activeElement === button
                ? "the copy button"
                : document.activeElement === document.body
                  ? "the body"
                  : document.activeElement?.outerHTML;
            expect({ clipboard, focus, press, surface }).toEqual({
              clipboard,
              focus: "the copy button",
              press,
              surface,
            });
          }
        } finally {
          undraw(view);
        }
      }
    }
  });
});

test("a copy leaves a focus the reader moved elsewhere where it is", async () => {
  const user = userEvent.setup();
  await withCopyFallback(async (copied) => {
    for (const surface of ["inside", "outside"] as const) {
      const refused = Promise.withResolvers<void>();
      setClipboard({ writeText: () => refused.promise });
      copied.length = 0;
      const view = draw(
        <>
          <CopyButton value="CORE-1" what="issue key" />
          <button type="button">Elsewhere</button>
        </>,
        surface
      );
      try {
        const scope = within(view.container);
        const button = scope.getByRole("button", { name: "Copy issue key CORE-1" });
        const elsewhere = scope.getByRole("button", { name: "Elsewhere" });
        button.focus();
        await user.keyboard("{Enter}");
        await settleReads();
        expect(copied).toEqual([]);
        expect(document.activeElement).toBe(button);

        elsewhere.focus();
        refused.reject(new Error("denied"));
        await scope.findByText("Copied");
        await settleReads();
        expect(copied).toEqual(["copy"]);
        expect(document.activeElement, surface).toBe(elsewhere);
      } finally {
        undraw(view);
      }
    }
  });
});

test("inside NoTooltips a copy pressed again by Enter while its write is out makes no second write", async () => {
  const user = userEvent.setup();
  const originalClipboard = navigator.clipboard;
  const writes: { resolve: () => void }[] = [];
  setClipboard({
    writeText: () => {
      const write = Promise.withResolvers<void>();
      writes.push(write);
      return write.promise;
    },
  });
  try {
    for (const surface of ["inside", "outside"] as const) {
      writes.length = 0;
      const view = draw(<CopyButton value="CORE-1" what="issue key" />, surface);
      try {
        const scope = within(view.container);
        const button = scope.getByRole("button", { name: "Copy issue key CORE-1" });
        button.focus();
        await user.keyboard("{Enter}");
        await waitFor(() => expect(writes).toHaveLength(1));
        await user.keyboard("{Enter}");
        await settleReads();
        expect(writes).toHaveLength(surface === "inside" ? 1 : 2);
        if (surface === "inside") {
          expect(scope.queryByText("Copied")).toBeNull();
          expect(document.activeElement).toBe(button);
          expect(button.getAttribute("aria-disabled")).toBe("true");
        } else {
          expect(button.hasAttribute("aria-disabled")).toBe(false);
        }
        for (const write of writes) write.resolve();
        await scope.findByText("Copied");
        await waitFor(() => expect(button.hasAttribute("aria-disabled")).toBe(false));
        if (surface === "inside") {
          await user.keyboard("{Enter}");
          await waitFor(() => expect(writes).toHaveLength(2));
          expect(document.activeElement).toBe(button);
          expect(button.getAttribute("aria-disabled")).toBe("true");
        }
      } finally {
        for (const write of writes) write.resolve();
        undraw(view);
      }
    }
  } finally {
    setClipboard(originalClipboard);
  }
});

function ReadPriorityLine({
  inRow = false,
  read,
}: {
  inRow?: boolean;
  read: () => Promise<Pick<Issue, "advances" | "advances_revision" | "key">>;
}): ReactNode {
  const issue = useQuery({ queryFn: read, queryKey: CORE_ISSUE_KEY });
  return issue.data === undefined ? null : (
    <IssuePriorityLine disabled={false} inRow={inRow} issue={issue.data} />
  );
}

interface IssueReads {
  advances: readonly string[];
  readonly answer: () => Pick<Issue, "advances" | "advances_revision" | "key">;
  readonly read: Mock<() => Promise<Pick<Issue, "advances" | "advances_revision" | "key">>>;
}

function issueReads(advances: readonly string[]): IssueReads {
  const reads: IssueReads = {
    advances,
    answer: () => ({
      advances: reads.advances.map((id) => ({ id, inherited: false })),
      advances_revision: 1,
      key: "CORE-1",
    }),
    read: mock(async () => reads.answer()),
  };
  return reads;
}

const rebuiltReport: ArtifactRebuildReport = {
  head: 1,
  removed_checkpoints: 0,
  removed_snapshots: 0,
  removed_updates: 3,
  source_version: 1,
  validation_error: "decode live document: unexpected end of input",
};

test("inside NoTooltips Rebuild keeps its focus until the rebuilt document is read", async () => {
  const user = userEvent.setup();
  const confirm = spyOn(window, "confirm").mockReturnValue(true);
  try {
    for (const surface of ["inside", "outside"] as const) {
      for (const reader of ["waits", "moves on"] as const) {
        confirm.mockClear();
        const unemulate = emulateChromiumFocusFixup();
        stubs.getArtifactText.mockRejectedValue(
          new ApiError(409, {
            code: "DOCUMENT_UNLOADABLE",
            error: "The stored history cannot load.",
          })
        );
        const rebuilt = Promise.withResolvers<ArtifactRebuildReport>();
        const rebuildArtifact = spyOn(api, "rebuildArtifact").mockImplementation(
          () => rebuilt.promise
        );
        const view = draw(
          <>
            <button type="button">Elsewhere</button>
            {proofDocument()}
          </>,
          surface
        );
        try {
          const scope = within(view.container);
          const rebuild = await scope.findByRole("button", {
            name: "Rebuild from the latest version",
          });
          rebuild.focus();
          await user.keyboard("{Enter}");
          await waitFor(() => expect(rebuildArtifact).toHaveBeenCalledTimes(1));
          await waitFor(() => expect(rebuild.textContent).toBe("Rebuilding…"));
          await settleReads();
          if (surface === "inside") {
            expectRefusedHoldingFocus(rebuild);
            await user.keyboard("{Enter}");
            await settleReads();
            expectRefusedHoldingFocus(rebuild);
          } else {
            expectDisabledAsOnMain(rebuild);
            expect(document.activeElement).toBe(document.body);
          }
          expect(confirm).toHaveBeenCalledTimes(1);
          expect(rebuildArtifact).toHaveBeenCalledTimes(1);
          const elsewhere = scope.getByRole("button", { name: "Elsewhere" });
          if (reader === "moves on") elsewhere.focus();

          const answerReread = await landHeld(
            stubs.getArtifactText,
            liveTextQueryOptions(specDocument.id).queryKey,
            () => rebuilt.resolve(rebuiltReport)
          );
          expect(rebuild.isConnected).toBe(true);
          if (surface === "inside" && reader === "waits") {
            await user.keyboard("{Enter}");
            await settleReads();
            expect(confirm).toHaveBeenCalledTimes(1);
            expect(rebuildArtifact).toHaveBeenCalledTimes(1);
            expectRefusedHoldingFocus(rebuild);
          }
          if (surface === "inside") {
            expect(rebuild.textContent).toBe("Rebuilding…");
          } else {
            expect(rebuild.hasAttribute("disabled")).toBe(false);
            expect(rebuild.textContent).toBe("Rebuild from the latest version");
          }

          answerReread({
            markdown: "The live document",
            token: "sha256:spec-text",
            version: null,
            unsettled: true,
          });
          await waitFor(() => expect(rebuild.isConnected).toBe(false));
          await settleReads();
          expect(document.activeElement).toBe(reader === "waits" ? document.body : elsewhere);
          expect(confirm).toHaveBeenCalledTimes(1);
          expect(rebuildArtifact).toHaveBeenCalledTimes(1);
        } finally {
          rebuilt.reject(
            new ApiError(422, {
              code: "REBUILD_REFUSED",
              error: "The history cannot be rebuilt now.",
            })
          );
          undraw(view);
          rebuildArtifact.mockRestore();
          unemulate();
        }
      }
    }
  } finally {
    confirm.mockRestore();
  }
});

const fieldIssue: IssueDetails = {
  ...marginIssue,
  artifacts: [],
  last_seq: 250,
  primary_artifact_id: "",
  status: "todo",
};

const fieldState: UserIssueState = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };

function OpenFieldForm({ field, onClose }: { field: IssueField; onClose: () => void }): ReactNode {
  const writes = useIssueHeaderWrites(fieldIssue, fieldState);
  const [open, setOpen] = useState<IssueField | null>(field);
  return (
    <IssueFieldForms
      field={open}
      isClosed={false}
      issue={fieldIssue}
      onClose={() => {
        onClose();
        setOpen(null);
      }}
      writes={writes}
    />
  );
}

async function escapeInFieldBox(field: IssueField, label: string): Promise<void> {
  const user = userEvent.setup();
  const closed: string[] = [];
  const escapes = recordEscapes();
  const view = draw(
    <KeymapProvider>
      <EscapeSheet onClose={() => closed.push("sheet")}>
        <OpenFieldForm field={field} onClose={() => closed.push("box")} />
      </EscapeSheet>
    </KeymapProvider>,
    "inside"
  );
  try {
    const box = within(view.container).getByRole("textbox", { name: label });
    await waitFor(() => expect(document.activeElement).toBe(box));

    await user.keyboard("{Escape}");
    expect(within(view.container).queryByRole("textbox", { name: label })).toBeNull();
    expect(closed).toEqual(["box"]);
    expect(escapes.presses.map((event) => event.defaultPrevented)).toEqual([true]);

    await user.keyboard("{Escape}");
    expect(closed).toEqual(["box", "sheet"]);
  } finally {
    escapes.stop();
    undraw(view);
  }
}

test("Escape in the route box closes the box and leaves Details open", async () => {
  await escapeInFieldBox("route", PROPERTY_LABELS.route);
});

test("Escape in the parent box closes the box and leaves Details open", async () => {
  await escapeInFieldBox("parent", PROPERTY_LABELS.parent);
});

function HeldSaveForm({
  onCancel,
  onSubmit,
  saved,
}: {
  onCancel: () => void;
  onSubmit: () => void;
  saved: Promise<void>;
}): ReactNode {
  const [out, setOut] = useState(false);
  return (
    <form
      onSubmit={(event) => {
        event.preventDefault();
        onSubmit();
        setOut(true);
        void saved.then(() => setOut(false));
      }}
    >
      <input aria-label={PROPERTY_LABELS.route} />
      <FormActions
        cancel={onCancel}
        saveLabel={CONTROL_LABELS.save_route}
        saving={out}
        waiting={out}
      />
    </form>
  );
}

test("inside NoTooltips an editor's Save and Cancel keep the focus while its save is out", async () => {
  const user = userEvent.setup();
  const unemulate = emulateChromiumFocusFixup();
  const saved = Promise.withResolvers<void>();
  let submits = 0;
  let cancels = 0;
  const view = draw(
    <HeldSaveForm
      onCancel={() => {
        cancels += 1;
      }}
      onSubmit={() => {
        submits += 1;
      }}
      saved={saved.promise}
    />,
    "inside"
  );
  try {
    const scope = within(view.container);
    const save = scope.getByRole("button", { name: CONTROL_LABELS.save_route });
    const cancel = scope.getByRole("button", { name: CONTROL_LABELS.cancel });
    const box = scope.getByRole("textbox", { name: PROPERTY_LABELS.route });
    save.focus();
    await user.keyboard("{Enter}");
    await settleReads();
    expect(submits).toBe(1);
    expectRefusedHoldingFocus(save);
    await user.keyboard("{Enter}");
    await settleReads();
    expect(submits).toBe(1);
    expectRefusedHoldingFocus(save);

    box.focus();
    await user.keyboard("{Enter}");
    await settleReads();
    expect(submits).toBe(1);
    expect(document.activeElement).toBe(box);

    cancel.focus();
    expectRefusedHoldingFocus(cancel);
    await user.keyboard("{Enter}");
    await settleReads();
    expect(cancels).toBe(0);
    expectRefusedHoldingFocus(cancel);

    saved.resolve();
    await waitFor(() => expect(cancel.hasAttribute("aria-disabled")).toBe(false));
    expect(save.hasAttribute("aria-disabled")).toBe(false);
    await user.keyboard("{Enter}");
    expect(cancels).toBe(1);
  } finally {
    saved.resolve();
    undraw(view);
    unemulate();
  }
});

const FIELD_EDITORS = [
  ["route", PROPERTY_LABELS.route, CONTROL_LABELS.save_route],
  ["parent", PROPERTY_LABELS.parent, CONTROL_LABELS.save_parent],
] as const;

test("inside NoTooltips Escape on an editor's Save or Cancel closes the editor and not the sheet around it", async () => {
  const user = userEvent.setup();
  for (const [field, label, saveLabel] of FIELD_EDITORS) {
    for (const pressed of [saveLabel, CONTROL_LABELS.cancel]) {
      const closed: string[] = [];
      const escapes = recordEscapes();
      const view = draw(
        <KeymapProvider>
          <EscapeSheet onClose={() => closed.push("sheet")}>
            <OpenFieldForm field={field} onClose={() => closed.push("editor")} />
          </EscapeSheet>
        </KeymapProvider>,
        "inside"
      );
      try {
        const scope = within(view.container);
        const box = scope.getByRole("textbox", { name: label });
        await waitFor(() => expect(document.activeElement).toBe(box));
        const button = scope.getByRole("button", { name: pressed });
        await act(async () => button.focus());
        expect(document.activeElement).toBe(button);

        await user.keyboard("{Escape}");
        expect(closed).toEqual(["editor"]);
        expect(escapes.presses.map((event) => event.defaultPrevented)).toEqual([true]);
        expect(scope.queryByRole("textbox", { name: label })).toBeNull();

        await user.keyboard("{Escape}");
        expect(closed).toEqual(["editor", "sheet"]);
      } finally {
        escapes.stop();
        undraw(view);
      }
    }
  }
});

interface DraftControl {
  readonly surface: Surface;
  readonly node: ReactNode;
  readonly draft: string;
  readonly open: (view: RenderResult, user: UserEvent, draft: string) => Promise<HTMLInputElement>;
  readonly fieldOf: (view: RenderResult) => HTMLElement | null;
}

const DRAFT_CONTROLS: readonly DraftControl[] = [
  ...FIELD_EDITORS.map(
    ([field, label]): DraftControl => ({
      draft: field === "route" ? "role:reviewer" : "CORE-12",
      fieldOf: (view) => within(view.container).queryByRole("textbox", { name: label }),
      node: <OpenFieldForm field={field} onClose={() => undefined} />,
      open: async (view, user, draft) => {
        const box = within(view.container).getByRole("textbox", {
          name: label,
        }) as HTMLInputElement;
        await waitFor(() => expect(document.activeElement).toBe(box));
        await user.clear(box);
        await user.keyboard(draft);
        return box;
      },
      surface: "inside",
    })
  ),
  {
    draft: "acme/web",
    fieldOf: (view) =>
      within(view.baseElement).queryByRole("combobox", { name: "Search repositories" }),
    node: <RepoControl issueKey="CORE-1" project="CORE" repo={null} resolvedRepo={null} />,
    open: async (view, user, draft) => {
      const trigger = within(view.container).getByRole("button", {
        name: pickNamed("Repository of CORE-1"),
      });
      await waitFor(() => expect(document.activeElement).toBe(trigger));
      await settleReads();
      await user.keyboard("{Enter}");
      const box = within(panelOf(trigger)).getByRole<HTMLInputElement>("combobox", {
        name: "Search repositories",
      });
      expect(document.activeElement).toBe(box);
      await user.keyboard(draft);
      return box;
    },
    surface: "outside",
  },
];

test("an Escape that ends an IME composition leaves each open control and its draft", async () => {
  const user = userEvent.setup();
  for (const control of DRAFT_CONTROLS) {
    const closed: string[] = [];
    const reached: KeyboardEvent[] = [];
    const onDocument = (event: KeyboardEvent) => {
      if (event.key === "Escape") reached.push(event);
    };
    document.addEventListener("keydown", onDocument);
    const escapes = recordEscapes();
    const view = draw(
      <KeymapProvider>
        <EscapeSheet onClose={() => closed.push("sheet")}>{control.node}</EscapeSheet>
      </KeymapProvider>,
      control.surface
    );
    try {
      const field = await control.open(view, user, control.draft);
      expect(field.value).toBe(control.draft);
      expect(document.activeElement).toBe(field);

      pressInputMethodKey(field, "Escape", COMPOSING);
      await settleReads();
      expect(control.fieldOf(view)).toBe(field);
      expect(field.value).toBe(control.draft);
      expect(document.activeElement).toBe(field);
      expect(escapes.presses.map((event) => event.defaultPrevented)).toEqual([false]);
      expect(reached).toHaveLength(1);
      expect(closed).toEqual([]);

      await user.keyboard("{Escape}");
      expect(control.fieldOf(view)).toBeNull();
      expect(escapes.presses.map((event) => event.defaultPrevented)).toEqual([false, true]);
      expect(reached).toHaveLength(1);
      expect(closed).toEqual([]);
    } finally {
      escapes.stop();
      document.removeEventListener("keydown", onDocument);
      undraw(view);
    }
  }
});

function formOf(box: HTMLElement): HTMLFormElement {
  const form = box.closest("form");
  if (form === null) throw new Error("the box is in no form");
  return form;
}

test("the route and parent editors draw the page's field, with a border and a focus ring", async () => {
  const user = userEvent.setup();
  const mainField = tokens(inputClasses(true)).filter(
    (token) => !splitToken(token).variants.some((variant) => FOCUS_VARIANTS.includes(variant))
  );
  for (const [field, label, saveLabel] of FIELD_EDITORS) {
    const view = draw(<OpenFieldForm field={field} onClose={() => undefined} />, "inside");
    try {
      const scope = within(view.container);
      const box = scope.getByRole("textbox", { name: label });
      await waitFor(() => expect(document.activeElement).toBe(box));
      expect(classOf(box)).toEqual(
        expect.arrayContaining([
          "border",
          "focus-visible:ring-2",
          ...tokens(pageHairBorder),
          ...tokens(pagePaperBg),
          ...tokens(pageInkText),
          ...tokens(focusVisibleRing),
        ])
      );
      expect(classOf(box).filter((token) => mainField.includes(token))).toEqual([]);
      expect(classOf(scope.getByRole("button", { name: saveLabel }))).toEqual(
        expect.arrayContaining([
          "border",
          ...tokens(pageLineBorder),
          ...tokens(pagePaperBg),
          ...tokens(pageMutedText),
          "not-refused:hover:text-page-ink",
          "focus-visible:ring-2",
          ...tokens(focusVisibleRing),
        ])
      );
      expect(classOf(scope.getByRole("button", { name: CONTROL_LABELS.cancel }))).toEqual(
        expect.arrayContaining([
          ...tokens(pageQuietText),
          "not-refused:hover:text-page-muted",
          "focus-visible:ring-2",
          ...tokens(focusVisibleRing),
        ])
      );
      if (field === "route") {
        await user.clear(box);
        await user.type(box, "nobody");
        const refusal = document.getElementById(box.getAttribute("aria-describedby") ?? "");
        if (refusal === null) throw new Error("the route box names no description");
        expect(classOf(refusal)).toEqual(expect.arrayContaining(tokens(pageFailedText)));
      }
      const form = formOf(box);
      const read = offPageColours(`the ${field} editor`, [form, ...form.querySelectorAll("*")]);
      expect(read.offenders).toEqual([]);
      expect(read.colours).toBeGreaterThan(0);
    } finally {
      undraw(view);
    }
  }
});

function seenWords(root: Element): string[] {
  const seen: string[] = [];
  const walk = (node: Node) => {
    if (node.nodeType === node.TEXT_NODE) {
      const words = node.textContent?.trim() ?? "";
      if (words !== "") seen.push(words);
    } else if (!(node instanceof Element && classOf(node).includes("sr-only"))) {
      for (const child of node.childNodes) walk(child);
    }
  };
  walk(root);
  return seen;
}

test("the route and parent editors name their box without drawing the row's label again", async () => {
  for (const [field, label, saveLabel] of FIELD_EDITORS) {
    const view = draw(<OpenFieldForm field={field} onClose={() => undefined} />, "inside");
    try {
      const box = within(view.container).getByRole("textbox", { name: label });
      await waitFor(() => expect(document.activeElement).toBe(box));
      const labels = [...view.container.querySelectorAll(`label[for="${box.id}"]`)];
      expect(labels.map((element) => element.textContent)).toEqual([label]);
      expect(labels.map((element) => classOf(element).includes("sr-only"))).toEqual([true]);
      const seen = seenWords(formOf(box));
      expect(seen).not.toContain(label);
      expect(seen).toEqual(expect.arrayContaining([saveLabel, CONTROL_LABELS.cancel]));
    } finally {
      undraw(view);
    }
  }
});

type CardScope = BoundFunctions<typeof queries>;

function answeredWith(ask: Ask, sent: AnswerAskInput | undefined): Ask {
  return {
    ...ask,
    answer: {
      at: "2026-10-08T02:00:00Z",
      selected: sent?.selected ?? null,
      text: sent?.text ?? null,
      user: "alice",
    },
    state: "answered",
  };
}

const RECORDED_ANSWER: Partial<Ask> = {
  answer: { at: "2026-10-08T01:00:00Z", selected: ["Ship"], text: "First note", user: "alice" },
  state: "answered",
};

interface AskCardControl {
  readonly name: string;
  readonly ask?: Partial<Ask>;
  readonly changing?: boolean;
  readonly write: "answer" | "clarification";
  readonly keepsFocusOnLanding?: boolean;
  readonly heldOutside?: (scope: CardScope, pressed: HTMLElement) => HTMLElement;
  readonly press: (scope: CardScope, user: UserEvent) => Promise<HTMLElement>;
  readonly again: (scope: CardScope, user: UserEvent, control: HTMLElement) => Promise<void>;
}

function answerBoxOf(scope: CardScope): HTMLTextAreaElement {
  return scope.getByRole("textbox", {
    name: /^(Your answer|Ask a question back)$/,
  }) as HTMLTextAreaElement;
}

async function radioOf(scope: CardScope, name: string): Promise<HTMLInputElement> {
  return (await scope.findByRole("radio", { name })) as HTMLInputElement;
}

function askBackOf(scope: CardScope): HTMLElement {
  return scope.getByRole("button", { name: "Ask back" });
}

async function offerToAskBack(
  scope: CardScope,
  user: UserEvent
): Promise<{ anyway: HTMLElement; instead: HTMLElement }> {
  await user.type(answerBoxOf(scope), "Which path is safer?");
  await user.keyboard("{Control>}{Enter}{/Control}");
  const instead = await scope.findByRole("button", { name: "Ask back instead" });
  expect(document.activeElement).toBe(instead);
  return { anyway: scope.getByRole("button", { name: "Answer with it anyway" }), instead };
}

async function pressEnter(_scope: CardScope, user: UserEvent): Promise<void> {
  await user.keyboard("{Enter}");
}

async function pressOptionAgain(
  scope: CardScope,
  user: UserEvent,
  control: HTMLElement,
  other: string
): Promise<void> {
  await user.keyboard("{Enter}");
  const picked = control as HTMLInputElement;
  (await radioOf(scope, other)).click();
  await settleReads();
  expect(picked.checked).toBe(true);
  expect((await radioOf(scope, other)).checked).toBe(false);
}

const ASK_CARD_CONTROLS: readonly AskCardControl[] = [
  {
    again: async (scope, user, control) => {
      await user.keyboard("more");
      expect(answerBoxOf(scope).value).toBe("Ship it after the freeze");
      await user.keyboard("{Control>}{Enter}{/Control}");
      expect(document.activeElement).toBe(control);
    },
    ask: { options: [] },
    name: "answer box",
    press: async (scope, user) => {
      const box = answerBoxOf(scope);
      await user.type(box, "Ship it after the freeze");
      await user.keyboard("{Control>}{Enter}{/Control}");
      return box;
    },
    write: "answer",
  },
  {
    again: pressEnter,
    heldOutside: (_scope, pressed) => pressed,
    name: "Answer",
    press: async (scope, user) => {
      await user.click(await radioOf(scope, "Ship"));
      const answer = scope.getByRole("button", { name: "Answer" });
      answer.focus();
      await user.keyboard("{Enter}");
      return answer;
    },
    write: "answer",
  },
  {
    again: pressEnter,
    ask: RECORDED_ANSWER,
    changing: true,
    heldOutside: (_scope, pressed) => pressed,
    name: "Save answer",
    press: async (scope, user) => {
      const save = await scope.findByRole("button", { name: "Save answer" });
      save.focus();
      await user.keyboard("{Enter}");
      return save;
    },
    write: "answer",
  },
  {
    again: pressEnter,
    ask: RECORDED_ANSWER,
    changing: true,
    heldOutside: (scope) => scope.getByRole("button", { name: "Saving…" }),
    name: "Cancel of a change",
    press: async (scope, user) => {
      const save = await scope.findByRole("button", { name: "Save answer" });
      const cancel = scope.getByRole("button", { name: "Cancel" });
      save.focus();
      await user.keyboard("{Enter}");
      cancel.focus();
      return cancel;
    },
    write: "answer",
  },
  {
    again: pressEnter,
    heldOutside: (_scope, pressed) => pressed,
    keepsFocusOnLanding: true,
    name: "Ask back",
    press: async (scope, user) => {
      await user.type(answerBoxOf(scope), "Stage it before the release");
      const askBack = askBackOf(scope);
      act(() => {
        askBack.focus();
      });
      await user.keyboard("{Enter}");
      return askBack;
    },
    write: "clarification",
  },
  {
    again: pressEnter,
    ask: { options: [] },
    name: "Ask back instead",
    press: async (scope, user) => {
      const { instead } = await offerToAskBack(scope, user);
      await user.keyboard("{Enter}");
      return instead;
    },
    write: "clarification",
  },
  {
    again: pressEnter,
    ask: { options: [] },
    heldOutside: (_scope, pressed) => pressed,
    name: "Answer with it anyway",
    press: async (scope, user) => {
      const { anyway } = await offerToAskBack(scope, user);
      anyway.focus();
      await user.keyboard("{Enter}");
      return anyway;
    },
    write: "answer",
  },
  {
    again: (scope, user, control) => pressOptionAgain(scope, user, control, "Hold"),
    name: "option",
    press: async (scope, user) => {
      const ship = await radioOf(scope, "Ship");
      await user.click(ship);
      await user.keyboard("{Enter}");
      return ship;
    },
    write: "answer",
  },
  {
    again: (scope, user, control) => pressOptionAgain(scope, user, control, "Ship"),
    name: "Other",
    press: async (scope, user) => {
      const other = await radioOf(scope, "Other");
      await user.click(other);
      await user.type(answerBoxOf(scope), "Stage it first");
      act(() => {
        other.focus();
      });
      await user.keyboard("{Enter}");
      return other;
    },
    write: "answer",
  },
];

function expectAskControlRefusedHoldingFocus(control: HTMLElement): void {
  if (control instanceof HTMLTextAreaElement) {
    expect(document.activeElement).toBe(control);
    expect(control.hasAttribute("readonly")).toBe(true);
    expect(control.hasAttribute("disabled")).toBe(false);
    return;
  }
  if (control instanceof HTMLInputElement) {
    expect(document.activeElement).toBe(control);
    expect(control.closest("fieldset")?.getAttribute("aria-disabled")).toBe("true");
    expect(control.hasAttribute("disabled")).toBe(false);
    return;
  }
  expectRefusedHoldingFocus(control);
}

function expectAskControlFree(control: HTMLElement): void {
  expect(control.isConnected).toBe(true);
  expect(control.hasAttribute("disabled")).toBe(false);
  expect(control.hasAttribute("aria-disabled")).toBe(false);
  expect(control.hasAttribute("readonly")).toBe(false);
  expect(control.closest("fieldset")?.hasAttribute("aria-disabled") ?? false).toBe(false);
}

function AskRow({
  ask,
  changing = false,
  getAskThread = async () => threadOf(ask),
}: {
  ask: Ask;
  changing?: boolean;
  getAskThread?: (id: string) => Promise<AskRead>;
}): ReactNode {
  return (
    <div data-testid="ask-row" tabIndex={-1}>
      <AskCard
        ask={ask}
        getAskThread={getAskThread}
        initialThread={threadOf(ask)}
        mode={changing ? "change" : "answer"}
      />
    </div>
  );
}

for (const control of ASK_CARD_CONTROLS) {
  test(`AskCard's ${control.name} keeps the focus while its write is out, then the card hands it to the row unless the control stays drawn`, async () => {
    const user = userEvent.setup();
    for (const surface of ["inside", "outside"] as const) {
      for (const write of ["lands", "fails"] as const) {
        const unemulate = emulateChromiumFocusFixup();
        const ask = openAsk({ ...control.ask, id: `ask-${surface}-${write}` });
        const answered = Promise.withResolvers<Ask>();
        const answerAsk = answerAskAnswers().mockImplementation(() => answered.promise);
        const said = Promise.withResolvers<Comment>();
        const createComment = answerIssueComments().mockImplementation(() => said.promise);
        const sent = control.write === "answer" ? answerAsk : createComment;
        const view = draw(<AskRow ask={ask} changing={control.changing} />, surface);
        try {
          const scope = within(view.container);
          const row = scope.getByTestId("ask-row");
          await settleReads();
          const pressed = await control.press(scope, user);
          await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
          await settleReads();
          expectAskControlRefusedHoldingFocus(pressed);
          await control.again(scope, user, pressed);
          await settleReads();
          expect(sent).toHaveBeenCalledTimes(1);
          expectAskControlRefusedHoldingFocus(pressed);
          const held = surface === "outside" ? control.heldOutside?.(scope, pressed) : undefined;
          if (held !== undefined) {
            expect(heldNotDisabled(held as HTMLButtonElement, control.name)).toBe(true);
          }

          if (write === "fails") {
            const failure = new Error("the connection dropped");
            if (control.write === "answer") answered.reject(failure);
            else said.reject(failure);
            await scope.findByRole("alert");
            await settleReads();
            expectAskControlFree(pressed);
            expect(document.activeElement).toBe(pressed);
            continue;
          }
          if (control.write === "answer") {
            answered.resolve(answeredWith(ask, answerAsk.mock.calls[0]?.[1]));
            await waitFor(() =>
              expect(view.container.querySelector("[data-ask-answer]")).toBeNull()
            );
          } else {
            said.resolve({} as Comment);
            await waitFor(() => expect(answerBoxOf(scope).value).toBe(""));
          }
          await settleReads();
          expect(document.activeElement).toBe(control.keepsFocusOnLanding === true ? pressed : row);
          expect(sent).toHaveBeenCalledTimes(1);
        } finally {
          answerAsk.mockRestore();
          createComment.mockRestore();
          undraw(view);
          unemulate();
        }
      }
    }
  });
}

test("inside NoTooltips AskCard's Answer leaves a focus the reader moved elsewhere where it is", async () => {
  const user = userEvent.setup();
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    const ask = openAsk({ id: `ask-${surface}` });
    const answered = Promise.withResolvers<Ask>();
    const answerAsk = answerAskAnswers().mockImplementation(() => answered.promise);
    const view = draw(
      <>
        <AskRow ask={ask} />
        <button type="button">Elsewhere</button>
      </>,
      surface
    );
    try {
      const scope = within(view.container);
      await settleReads();
      await user.click(await radioOf(scope, "Ship"));
      const answer = scope.getByRole("button", { name: "Answer" });
      answer.focus();
      await user.keyboard("{Enter}");
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      const elsewhere = scope.getByRole("button", { name: "Elsewhere" });
      elsewhere.focus();

      answered.resolve(answeredWith(ask, answerAsk.mock.calls[0]?.[1]));
      await waitFor(() => expect(view.container.querySelector("[data-ask-answer]")).toBeNull());
      await settleReads();
      expect(answer.isConnected).toBe(false);
      expect(document.activeElement).toBe(elsewhere);
      expect(answerAsk).toHaveBeenCalledTimes(1);
    } finally {
      answerAsk.mockRestore();
      undraw(view);
      unemulate();
    }
  }
});

interface AskReads {
  readonly read: Mock<() => Promise<AskRead>>;
}

function askReads(ask: Ask): AskReads {
  return { read: mock(async () => threadOf(ask)) };
}

interface FocusMoves {
  readonly moved: EventTarget[];
  readonly start: () => void;
  readonly stop: () => void;
}

function recordFocusMoves(): FocusMoves {
  const moved: EventTarget[] = [];
  const record = (event: FocusEvent) => {
    if (event.target !== null) moved.push(event.target);
  };
  return {
    moved,
    start: () => document.addEventListener("focusin", record),
    stop: () => document.removeEventListener("focusin", record),
  };
}

function expectOneMoveToRow(focus: FocusMoves, row: HTMLElement): void {
  expect(document.activeElement).toBe(row);
  expect(focus.moved).toHaveLength(1);
  expect(focus.moved[0]).toBe(row);
}

function expectAnswerBoxReadOnly(scope: CardScope): void {
  const box = answerBoxOf(scope);
  expect(box.hasAttribute("readonly")).toBe(true);
  expect(box.hasAttribute("disabled")).toBe(false);
}

test("inside NoTooltips an answer that lands with no answer body keeps the ask card refused until the ask is read again", async () => {
  const user = userEvent.setup();
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    const focus = recordFocusMoves();
    const ask = openAsk({ id: `ask-${surface}` });
    const reads = askReads(ask);
    const answered = Promise.withResolvers<Ask>();
    const answerAsk = answerAskAnswers().mockImplementation(() => answered.promise);
    const view = draw(<AskRow ask={ask} getAskThread={reads.read} />, surface);
    try {
      const scope = within(view.container);
      const row = scope.getByTestId("ask-row");
      await settleReads();
      await user.click(await radioOf(scope, "Ship"));
      const answer = scope.getByRole("button", { name: "Answer" });
      answer.focus();
      await user.keyboard("{Enter}");
      await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      await settleReads();
      expectRefusedHoldingFocus(answer);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(answerAsk).toHaveBeenCalledTimes(1);
      expectRefusedHoldingFocus(answer);

      focus.start();
      const answerReread = await landHeld(reads.read, ["ask-thread", ask.id], () =>
        answered.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "made" }))
      );
      expect(answer.isConnected).toBe(true);
      expect((await radioOf(scope, "Ship")).checked).toBe(true);
      if (surface === "inside") {
        await user.keyboard("{Enter}");
        await settleReads();
        expect(answerAsk).toHaveBeenCalledTimes(1);
        expectRefusedHoldingFocus(answer);
        expectAnswerBoxReadOnly(scope);
      } else {
        expect(answer.hasAttribute("disabled")).toBe(false);
        expect(answer.hasAttribute("aria-disabled")).toBe(false);
        expect(document.activeElement).toBe(answer);
      }
      expect(focus.moved).toHaveLength(0);

      answerReread(threadOf(answeredWith(ask, answerAsk.mock.calls[0]?.[1])));
      await scope.findByText(/Answered by/);
      await settleReads();
      expect(answer.isConnected).toBe(false);
      expectOneMoveToRow(focus, row);
      expect(answerAsk).toHaveBeenCalledTimes(1);
    } finally {
      answerAsk.mockRestore();
      focus.stop();
      undraw(view);
      unemulate();
    }
  }
});

test("inside NoTooltips Ask back keeps the focus until the ask is read again", async () => {
  const user = userEvent.setup();
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    const focus = recordFocusMoves();
    const ask = openAsk({ id: `ask-${surface}` });
    const reads = askReads(ask);
    const said = Promise.withResolvers<Comment>();
    const createComment = answerIssueComments().mockImplementation(() => said.promise);
    const view = draw(<AskRow ask={ask} getAskThread={reads.read} />, surface);
    try {
      const scope = within(view.container);
      await settleReads();
      await user.type(answerBoxOf(scope), "Stage it before the release");
      const askBack = askBackOf(scope);
      act(() => {
        askBack.focus();
      });
      await user.keyboard("{Enter}");
      await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
      await settleReads();
      expectRefusedHoldingFocus(askBack);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(createComment).toHaveBeenCalledTimes(1);
      expectRefusedHoldingFocus(askBack);

      focus.start();
      const answerReread = await landHeld(reads.read, ["ask-thread", ask.id], () =>
        said.resolve({} as Comment)
      );
      expect(answerBoxOf(scope).value).toBe("");
      if (surface === "inside") {
        expectRefusedHoldingFocus(askBack);
        await user.keyboard("{Enter}");
        await settleReads();
        expect(createComment).toHaveBeenCalledTimes(1);
        expectRefusedHoldingFocus(askBack);
        expectAnswerBoxReadOnly(scope);
        expect(focus.moved).toHaveLength(0);
      } else {
        expect(askBack.hasAttribute("disabled")).toBe(false);
        expect(askBack.getAttribute("aria-disabled")).toBe("true");
        expect(askBack.hasAttribute("readonly")).toBe(false);
        expect(askBack.closest("fieldset")?.hasAttribute("aria-disabled") ?? false).toBe(false);
        expect(document.activeElement).toBe(askBack);
      }

      answerReread(threadOf(ask));
      await waitFor(() => expect(askBack.getAttribute("aria-describedby")).not.toBeNull());
      await settleReads();
      expect(askBack.hasAttribute("disabled")).toBe(false);
      expect(askBack.getAttribute("aria-disabled")).toBe("true");
      expect(
        document.getElementById(askBack.getAttribute("aria-describedby") ?? "")?.textContent
      ).toBe(ASK_FORM_WORDS.refused.empty);
      expect(document.activeElement).toBe(askBack);
      expect(focus.moved).toHaveLength(0);
      expect(createComment).toHaveBeenCalledTimes(1);
    } finally {
      createComment.mockRestore();
      focus.stop();
      undraw(view);
      unemulate();
    }
  }
});

test("inside NoTooltips Ask back instead keeps the focus until the ask is read again", async () => {
  const user = userEvent.setup();
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    const focus = recordFocusMoves();
    const ask = openAsk({ id: `ask-${surface}`, options: [] });
    const reads = askReads(ask);
    const said = Promise.withResolvers<Comment>();
    const createComment = answerIssueComments().mockImplementation(() => said.promise);
    const view = draw(<AskRow ask={ask} getAskThread={reads.read} />, surface);
    try {
      const scope = within(view.container);
      const row = scope.getByTestId("ask-row");
      await settleReads();
      const { anyway, instead } = await offerToAskBack(scope, user);
      await user.keyboard("{Enter}");
      await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
      await settleReads();
      expectRefusedHoldingFocus(instead);

      focus.start();
      const answerReread = await landHeld(reads.read, ["ask-thread", ask.id], () =>
        said.resolve({} as Comment)
      );
      expect(answerBoxOf(scope).value).toBe("");
      if (surface === "inside") {
        expect(anyway.isConnected).toBe(true);
        expect(anyway.getAttribute("aria-disabled")).toBe("true");
        expect(anyway.hasAttribute("disabled")).toBe(false);
        expectRefusedHoldingFocus(instead);
        await user.keyboard("{Enter}");
        await settleReads();
        expect(createComment).toHaveBeenCalledTimes(1);
        expectRefusedHoldingFocus(instead);
        expectAnswerBoxReadOnly(scope);
        expect(focus.moved).toHaveLength(0);
      } else {
        expect(instead.isConnected).toBe(false);
        expect(document.activeElement).toBe(row);
        expect(focus.moved).toHaveLength(1);
      }

      answerReread(threadOf(ask));
      await waitFor(() => expect(instead.isConnected).toBe(false));
      await settleReads();
      expect(anyway.isConnected).toBe(false);
      expectOneMoveToRow(focus, row);
      expect(createComment).toHaveBeenCalledTimes(1);
    } finally {
      createComment.mockRestore();
      focus.stop();
      undraw(view);
      unemulate();
    }
  }
});

test("outside NoTooltips AskCard sends an answer pressed while the ask is read again after a question back", async () => {
  const user = userEvent.setup();
  for (const surface of ["inside", "outside"] as const) {
    const ask = openAsk({ id: `ask-${surface}` });
    const reads = askReads(ask);
    const said = Promise.withResolvers<Comment>();
    const createComment = answerIssueComments().mockImplementation(() => said.promise);
    const answered = Promise.withResolvers<Ask>();
    const answerAsk = answerAskAnswers().mockImplementation(() => answered.promise);
    const view = draw(
      <KeymapProvider>
        <AskRow ask={ask} getAskThread={reads.read} />
      </KeymapProvider>,
      surface
    );
    try {
      const scope = within(view.container);
      await settleReads();
      const ship = await radioOf(scope, "Ship");
      await user.click(ship);
      await user.type(answerBoxOf(scope), "Stage it before the release");
      act(() => ship.focus());
      await user.keyboard("b");
      await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
      await settleReads();

      const answerReread = await landHeld(reads.read, ["ask-thread", ask.id], () =>
        said.resolve({} as Comment)
      );
      expect(answerBoxOf(scope).value).toBe("");
      expect((await radioOf(scope, "Ship")).checked).toBe(true);
      const answer = scope.getByRole("button", { name: "Answer" });
      if (surface === "inside") {
        await user.click(answer);
        await settleReads();
        expect(answerAsk).not.toHaveBeenCalled();
        expect(answer.getAttribute("aria-disabled")).toBe("true");
        answerReread(threadOf(ask));
        await waitFor(() => expect(answer.hasAttribute("aria-disabled")).toBe(false));
        await settleReads();
        await user.click(answer);
        await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
      } else {
        expect(answer.hasAttribute("disabled")).toBe(false);
        expect(answer.hasAttribute("aria-disabled")).toBe(false);
        expect(answerBoxOf(scope).hasAttribute("readonly")).toBe(false);
        await user.click(answer);
        await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
        answerReread(threadOf(ask));
        await settleReads();
      }
      expect(answerAsk.mock.calls[0]?.[1]).toMatchObject({ selected: ["Ship"] });

      answered.resolve(answeredWith(ask, answerAsk.mock.calls[0]?.[1]));
      await scope.findByText(/Answered by/);
      await settleReads();
      expect(answerAsk).toHaveBeenCalledTimes(1);
      expect(createComment).toHaveBeenCalledTimes(1);
    } finally {
      answerAsk.mockRestore();
      createComment.mockRestore();
      undraw(view);
    }
  }
});

test("inside NoTooltips an unsent reply draws in the page's colours, and its words break anywhere", () => {
  const typed = "x".repeat(200);
  const view = draw(<UnsentReply text={typed} />, "inside");
  try {
    const box = within(view.container).getByTestId("ask-unsent-reply");
    expect(classOf(box)).toEqual(expect.arrayContaining(tokens(pageLineBorder)));
    expect(classOf(box).filter((token) => tokens(borderDefault).includes(token))).toEqual([]);
    const note = classOf(within(box).getByText(/^This question opened again before you sent/));
    expect(note).toEqual(expect.arrayContaining(tokens(pageQuietText)));
    expect(note.filter((token) => tokens(textMutedOnSurface).includes(token))).toEqual([]);
    const words = classOf(within(box).getByText(typed));
    expect(words).toEqual(
      expect.arrayContaining([...tokens(pageInkText), "max-w-full", "[overflow-wrap:anywhere]"])
    );
    expect(words.filter((token) => tokens(textPrimaryOnSurface).includes(token))).toEqual([]);
  } finally {
    undraw(view);
  }
});

test("inside NoTooltips an unsent answer draws in the page's colours, and its words break anywhere", async () => {
  const user = userEvent.setup();
  const typed = "y".repeat(200);
  const open = openAsk({ id: "ask-unsent-inside" });
  const openCard = draw(
    <AskCard ask={open} getAskThread={async () => threadOf(open)} initialThread={threadOf(open)} />,
    "inside"
  );
  try {
    await settleReads();
    await user.click(
      within(openCard.container).getByRole("textbox", { name: "Ask a question back" })
    );
    await user.paste(typed);
  } finally {
    undraw(openCard);
  }
  const closed = openAsk({
    id: "ask-unsent-inside",
    resolution: {
      actor: { id: "alice", kind: "user" },
      at: "2026-10-08T03:00:00Z",
      kind: "retracted",
      reason: "A newer question supersedes this one.",
    },
    state: "resolved",
  });
  const closedCard = draw(
    <AskCard
      ask={closed}
      getAskThread={async () => threadOf(closed)}
      initialThread={threadOf(closed)}
    />,
    "inside"
  );
  try {
    await settleReads();
    const box = within(closedCard.container).getByTestId("ask-unsent-answer");
    expect(classOf(box)).toEqual(expect.arrayContaining(tokens(pageLineBorder)));
    expect(classOf(box).filter((token) => tokens(borderDefault).includes(token))).toEqual([]);
    const note = classOf(within(box).getByText(/^This question closed before you sent/));
    expect(note).toEqual(expect.arrayContaining(tokens(pageQuietText)));
    expect(note.filter((token) => tokens(textMutedOnSurface).includes(token))).toEqual([]);
    const words = classOf(within(box).getByText(typed));
    expect(words).toEqual(
      expect.arrayContaining([...tokens(pageInkText), "max-w-full", "[overflow-wrap:anywhere]"])
    );
    expect(words.filter((token) => tokens(textPrimaryOnSurface).includes(token))).toEqual([]);
  } finally {
    undraw(closedCard);
  }
});
