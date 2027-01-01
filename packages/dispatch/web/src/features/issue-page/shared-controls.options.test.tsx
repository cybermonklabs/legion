import { afterEach, beforeAll, beforeEach, expect, type Mock, mock, spyOn, test } from "bun:test";
import type {
  Actor,
  AnswerAskInput,
  ArchitectureSource,
  Artifact,
  ArtifactRebuildReport,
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
} from "@legion/contracts";
import { type QueryKey, queryOptions, useQuery } from "@tanstack/react-query";
import {
  act,
  type BoundFunctions,
  // biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for a blur while the window has no focus, which user-event has no form for
  fireEvent,
  type queries,
  type RenderResult,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { afterFrameAndTasks } from "../../__tests__/frames";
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
import { CopyButton } from "../../components/CopyButton";
import { ClaimChip } from "../../components/list/holder";
import { PriorityEditor } from "../../components/list/priority";
import { withoutEllipsis } from "../../components/tooltips";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import { ASK_FORM_WORDS } from "../ask-body/ask-body-words";
import { ApprovalChip } from "../doc/ApprovalChip";
import { liveTextQueryOptions } from "../doc/live-text";
import { AskCard } from "../inbox/AskCard";
import { ApprovalSteps } from "../issue/ApprovalSteps";
import { AssigneeControl } from "../issue/AssigneeControl";
import type { StepEntry } from "../issue/gated-steps";
import { IssueComponentsLine } from "../issue/IssueComponentsLine";
import { IssueLabels } from "../issue/IssueLabels";
import { issuePriority } from "../issue/issue-priority";
import { RepoControl } from "../issue/RepoControl";
import { UnreachableRouteMarker, UnresponsiveRouteMarker } from "../issue/RouteReach";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import { issue as marginIssue } from "../margin/margin-fixture";
import { IssuePriorityLine } from "../priorities/IssuePriorityLine";
import { AgentName, useAgentText } from "../refs/AgentName";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { mentionOptions } from "../refs/party-options";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useDialog } from "../shell/useDialog";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import { FormActions, type IssueField, IssueFieldForms } from "./IssueFieldForms";
import { AUTHOR_TEXT_ATTRIBUTE, HELP_LINES, PAGE_CHROME_ATTRIBUTE } from "./page-structure";
import { ANSWER_LINES, AUTHOR_KIND_WORDS, CONTROL_LABELS, STATE_LINES } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import {
  architecture,
  CLAIMED_AT,
  classOf,
  doc,
  draw,
  GONE_SESSION,
  heldRead,
  holdsItsLine,
  idlePriorityWrite,
  LIVE_SESSION,
  listed,
  minutesFromNow,
  openAsk,
  priorities,
  proofDocument,
  SPEC_ID,
  STALLED_SESSION,
  type Surface,
  settleReads,
  specRequest,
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
  readonly getArtifact: Mock<typeof api.getArtifactWithVersions>;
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
    getArtifact: spyOn(api, "getArtifactWithVersions").mockResolvedValue(specDocument),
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
        expect(wrapper.querySelector("[data-person-avatar]")).toBeNull();
      } else {
        expect(shown?.textContent).toBe(`A${assignee}`);
        const badge = wrapper.querySelector("[data-person-avatar]");
        expect(badge?.textContent).toBe("A");
        expect(badge?.getAttribute("aria-hidden")).toBe("true");
      }
      expectHeaderWrapper(wrapper);
    } finally {
      undraw(header);
      undraw(badge);
    }
  }
});

test("inRow draws no label and the words of Details", async () => {
  const waiting = waitingLiveness();
  const lastSeen = minutesFromNow(-90);
  const free: ClaimHolderLiveness = {
    holder_state: "unresponsive",
    last_seen: lastSeen,
    takeable_at: minutesFromNow(-30),
  };
  stubs.listAgentStates.mockImplementation(
    statesOf([
      listed(LIVE_SESSION, "Implementer"),
      {
        ...listed(STALLED_SESSION, "Reviewer", "unresponsive"),
        last_seen: Date.parse(lastSeen),
      },
    ])
  );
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
    expect(classOf(parentOf(none))).toEqual(expect.arrayContaining(tokens(pageQuietText)));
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

const DETAILS_CHIP =
  "min-h-5 rounded-md border px-1 text-xs font-medium border-page-hair bg-page-pane text-page-muted";

test("the Details chip shape replaces the chip's class and lets labels wrap", async () => {
  const mainChip =
    "inline-flex min-h-11 max-w-full items-center rounded-full px-3 py-1 text-xs font-medium [overflow-wrap:anywhere] sm:min-h-7 sm:px-2 bg-surface-muted-strong text-ink-secondary";
  const mainRail = "relative flex min-w-0 flex-wrap items-center gap-1";
  const labels = (chip: "details" | undefined) => (
    <IssueLabels
      chip={chip}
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
    const view = draw(labels("details"), surface);
    try {
      const rail = within(view.container).getByTestId("issue-labels");
      expect(classOf(rail)).toContain("flex-wrap");
      expect(classOf(rail)).not.toContain("flex-nowrap");
      for (const label of ["api", "frontend"]) {
        const chip = within(rail).getByText(label);
        expect(chip.getAttribute("class")).toBe(
          surface === "outside"
            ? `inline-flex shrink-0 items-center whitespace-nowrap ${DETAILS_CHIP}`
            : `inline-flex max-w-full items-center [overflow-wrap:anywhere] ${DETAILS_CHIP}`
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
  const dialog = await within(view.baseElement).findByRole("dialog", { name: "Unsubscribe" });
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
      `Unsubscribe ${CONTROL_LABELS.unnamed_author} from CORE-1? The agent's program ends the subscription when it gets your request`,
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
      "Unsubscribe session:01234567… from CORE-1? The agent's program ends the subscription when it gets your request",
      ". session:01234567… has missed its heartbeats without ending",
      ". session:01234567… is not running right now",
    ]);
  } finally {
    undraw(outside);
  }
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
    expect(classOf(parentOf(text()))).toEqual(expect.arrayContaining(tokens(pageInkText)));
    expect(text()).toHaveAccessibleDescription(LONG_REPOSITORY);
    const described = text().getAttribute("aria-describedby");
    expect(document.querySelectorAll(`[id="${described}"]`)).toHaveLength(1);
    expect(scope.queryByRole("combobox")).toBeNull();
    expect(classOf(text())).toContain("min-w-0");
    expect(classOf(parentOf(scope.getByText(LONG_REPOSITORY, { selector: "button *" })))).toEqual(
      expect.arrayContaining(["min-w-0", "wrap-anywhere"])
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
    const place = parentOf(scope.getByRole("button", { name: "Clear the repository of CORE-1" }));
    expect(place.contains(box())).toBe(true);
    expect(classOf(place)).toContain("w-full");
    expect(classOf(place)).not.toContain("w-[200px]");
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
    expect(classOf(parentOf(text))).toEqual(expect.arrayContaining(tokens(pageQuietText)));
    expect(classOf(parentOf(text))).not.toContain(pageInkText);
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
  return queryOptions({
    queryFn: () => api.getArtifactWithVersions(id),
    queryKey: ["artifact", id],
  });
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
  land: () => void,
  rereads = 1
): Promise<(answer: Answer) => void> {
  const made = read.mock.calls.length;
  const reread = Promise.withResolvers<Answer>();
  read.mockImplementation(() => heldRead(queryKey, reread.promise));
  land();
  await waitFor(() => expect(read.mock.calls.length).toBeGreaterThanOrEqual(made + rereads));
  await settleReads();
  expect(read).toHaveBeenCalledTimes(made + rereads);
  return reread.resolve;
}

function expectRefusedHoldingFocus(control: HTMLElement): void {
  expect(document.activeElement).toBe(control);
  expect(control.getAttribute("aria-disabled")).toBe("true");
  expect(control.hasAttribute("disabled")).toBe(false);
}

test("Approve pressed by Enter keeps the focus until the approval is read, then hands it on", async () => {
  const user = userEvent.setup();
  const approved = doc(SPEC_ID, "spec.md", { latest_version: 2, state: "approved", version: 2 });
  for (const surface of ["inside", "outside"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    stubs.getArtifact.mockResolvedValue(awaitingSpec());
    const written = Promise.withResolvers<ArtifactReview>();
    const createArtifactReview = answerArtifactReviews().mockImplementation(() => written.promise);
    const header = <ReadApprovalChip id={SPEC_ID} />;
    const view = draw(surface === "outside" ? <main>{header}</main> : header, surface);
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
      await user.keyboard("{Enter}");
      await settleReads();
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
      expectRefusedHoldingFocus(approve);

      answerReread(approved);
      const chip = await scope.findByRole("button", { name: "Approved v2" });
      await settleReads();
      expect(approve.isConnected).toBe(false);
      expect(document.activeElement).toBe(
        surface === "inside" ? chip : scope.getByRole("button", { name: "Request changes" })
      );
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
      const dialog = within(await screen.findByRole("dialog", { name: "Request changes" }));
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

      expect(box).toHaveAttribute("aria-disabled", "true");
      expect(box.hasAttribute("disabled")).toBe(false);
      expect(box.hasAttribute("readonly")).toBe(true);
      expect(requestChanges.getAttribute("aria-disabled")).toBe("true");
      expect(requestChanges.hasAttribute("disabled")).toBe(false);
      expectRefusedHoldingFocus(submit);
      if (surface === "outside") {
        for (const [control, name] of [
          [box, "the reason box"],
          [submit, "the dialog's Request changes"],
          [cancel, "Cancel"],
          [requestChanges, "the header's Request changes"],
        ] as const) {
          expect(heldNotDisabled(control as HTMLButtonElement, name)).toBe(true);
        }
        await user.keyboard("{Enter}");
        await settleReads();
        expect(createArtifactReview).toHaveBeenCalledTimes(1);
        expectRefusedHoldingFocus(submit);
        await user.keyboard("{Escape}");
        await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
        expectRefusedHoldingFocus(requestChanges);
        continue;
      }
      const close = dialog.getByRole("button", { name: "Close" });
      expect(close).toBe(cancel);
      expect(close.hasAttribute("aria-disabled")).toBe(false);
      expect(close.hasAttribute("disabled")).toBe(false);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
      expectRefusedHoldingFocus(submit);
      expect(requestChanges.getAttribute("aria-disabled")).toBe("true");
      expect(screen.queryByRole("dialog")).not.toBeNull();

      submit.focus();
      const answerReread = await landHeld(stubs.getArtifact, artifactRead(SPEC_ID).queryKey, () =>
        written.resolve(specReview("changes_requested", reason))
      );
      expect(screen.queryByRole("dialog")).not.toBeNull();
      await user.keyboard("{Enter}");
      await settleReads();
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
      expect(submit.textContent).toBe("Submitting…");
      expectRefusedHoldingFocus(submit);

      answerReread(changesRequested);
      await scope.findByRole("button", { name: "Changes requested" });
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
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
  const dialog = within(await screen.findByRole("dialog", { name: "Request changes" }));
  await user.type(dialog.getByRole("textbox", { name: "Reason" }), reason);
  act(() => {
    dialog.getByRole("button", { name: "Request changes" }).focus();
  });
  await user.keyboard("{Enter}");
  await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(1));
  await settleReads();
  return { approve, requestChanges };
}

const REVIEW_REFUSALS = [
  {
    code: "FORBIDDEN",
    inDialog: "Could not request changes. Try again.",
    keepsReason: false,
    status: 403,
  },
  {
    code: "REVIEW_VERSION_MOVED",
    inDialog:
      "Nothing was recorded, because a newer version of spec.md was saved. Close this dialog and read it, then request changes again. Your reason is kept.",
    keepsReason: true,
    status: 409,
  },
] as const;

function reviewRefused({ code, status }: (typeof REVIEW_REFUSALS)[number]): ApiError {
  return new ApiError(status, { code, error: "refused" });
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
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      await settleReads();

      expectRefusedHoldingFocus(requestChanges);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(screen.queryByRole("dialog")).toBeNull();
      expectRefusedHoldingFocus(requestChanges);
      approve.focus();
      expectRefusedHoldingFocus(approve);
      await user.keyboard("{Enter}");
      await settleReads();
      expectRefusedHoldingFocus(approve);
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
      if (surface === "outside") continue;

      requestChanges.focus();
      const answerReread = await landHeld(stubs.getArtifact, artifactRead(SPEC_ID).queryKey, () =>
        written.resolve(specReview("changes_requested", reason))
      );
      await user.keyboard("{Enter}");
      await settleReads();
      expect(screen.queryByRole("dialog")).toBeNull();
      expectRefusedHoldingFocus(requestChanges);
      expect(approve.getAttribute("aria-disabled")).toBe("true");

      answerReread(changesRequested);
      await scope.findByRole("button", { name: "Changes requested" });
      await waitFor(() => expect(requestChanges.hasAttribute("aria-disabled")).toBe(false));
      await settleReads();
      expect(document.activeElement).toBe(requestChanges);
      expect(approve.hasAttribute("aria-disabled")).toBe(false);
      expect(screen.queryByRole("dialog")).toBeNull();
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
      const dialog = within(screen.getByRole("dialog", { name: "Request changes" }));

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
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      await settleReads();

      expectRefusedHoldingFocus(requestChanges);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(screen.queryByRole("dialog")).toBeNull();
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
      expect(screen.queryByRole("dialog")).toBeNull();
      expectRefusedHoldingFocus(requestChanges);
      expect(approve.getAttribute("aria-disabled")).toBe("true");

      answerReread(changesRequested);
      await scope.findByRole("button", { name: "Changes requested" });
      await waitFor(() => expect(requestChanges.hasAttribute("aria-disabled")).toBe(false));
      await settleReads();
      expect(document.activeElement).toBe(requestChanges);
      expect(approve.hasAttribute("aria-disabled")).toBe(false);
      expect(screen.queryByRole("dialog")).toBeNull();
      expect(createArtifactReview).toHaveBeenCalledTimes(1);

      await user.keyboard("{Enter}");
      const next = within(await screen.findByRole("dialog", { name: "Request changes" }));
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

test.each([...REVIEW_REFUSALS])(
  "inside NoTooltips a refused change request keeps its dialog, its error and its focus ($code)",
  async (refusal) => {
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
        const { requestChanges } = await sendChangeRequest(
          user,
          view,
          createArtifactReview,
          reason
        );
        const box = screen.getByRole("dialog", { name: "Request changes" });
        const dialog = within(box);
        const submit = dialog.getByRole("button", { name: "Submitting…" });
        for (const sent of [1, 2]) {
          if (sent === 2) {
            await user.keyboard("{Enter}");
            await waitFor(() => expect(createArtifactReview).toHaveBeenCalledTimes(2));
            await settleReads();
          }
          expect(dialog.queryByRole("alert")).toBeNull();
          refuse.at(-1)?.(reviewRefused(refusal));
          const alert = await dialog.findByRole("alert");
          await settleReads();
          expect(alert.textContent).toBe(refusal.inDialog);
          expect(screen.getByRole("dialog", { name: "Request changes" })).toBe(box);
          expect(dialog.getByRole("textbox", { name: "Reason" })).toHaveValue(reason);
          expect(submit.hasAttribute("disabled")).toBe(false);
          expect(submit.hasAttribute("aria-disabled")).toBe(false);
          expect(document.activeElement).toBe(submit);
        }

        await user.keyboard("{Escape}");
        await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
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
  }
);

test.each([...REVIEW_REFUSALS])(
  "inside NoTooltips a change request refused after its dialog closed lets the dialog open again ($code)",
  async (refusal) => {
    const user = userEvent.setup();
    const reason = "The plan names no owner";
    for (const surface of ["inside", "outside"] as const) {
      const unemulate = emulateChromiumFocusFixup();
      stubs.getArtifact.mockResolvedValue(awaitingSpec());
      const written = Promise.withResolvers<ArtifactReview>();
      const createArtifactReview = answerArtifactReviews().mockImplementation(
        () => written.promise
      );
      const view = draw(
        <KeymapProvider>
          <ReadApprovalChip id={SPEC_ID} />
        </KeymapProvider>,
        surface
      );
      try {
        const { approve, requestChanges } = await sendChangeRequest(
          user,
          view,
          createArtifactReview,
          reason
        );
        await user.keyboard("{Escape}");
        await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
        await settleReads();
        written.reject(reviewRefused(refusal));
        await waitFor(() => expect(requestChanges.hasAttribute("aria-disabled")).toBe(false));
        await settleReads();
        expect(document.activeElement).toBe(requestChanges);
        for (const control of [approve, requestChanges]) {
          expect(control?.hasAttribute("disabled")).toBe(false);
          expect(control?.hasAttribute("aria-disabled")).toBe(false);
        }

        await user.keyboard("{Enter}");
        const dialog = within(await screen.findByRole("dialog", { name: "Request changes" }));
        await settleReads();
        expect(dialog.getByRole("textbox", { name: "Reason" })).toHaveValue(
          refusal.keepsReason ? reason : ""
        );
        expect(dialog.queryByRole("alert")?.textContent).toBe(
          surface === "inside" && !refusal.keepsReason ? refusal.inDialog : undefined
        );
        await user.keyboard("{Escape}");
        await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
        await settleReads();
        expect(document.activeElement).toBe(requestChanges);
        expect(createArtifactReview).toHaveBeenCalledTimes(1);
      } finally {
        createArtifactReview.mockRestore();
        undraw(view);
        unemulate();
      }
    }
  }
);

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
      requestChanges.focus();
      expectRefusedHoldingFocus(requestChanges);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(screen.queryByRole("dialog")).toBeNull();
      expectRefusedHoldingFocus(requestChanges);
      if (surface === "outside") continue;

      const answerReread = await landHeld(stubs.getArtifact, artifactRead(SPEC_ID).queryKey, () =>
        written.resolve(specReview("approved"))
      );
      expect(document.activeElement).toBe(requestChanges);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(screen.queryByRole("dialog")).toBeNull();
      expectRefusedHoldingFocus(requestChanges);

      answerReread(approved);
      await scope.findByRole("button", { name: "Approved v2" });
      await settleReads();
      expect(requestChanges.hasAttribute("aria-disabled")).toBe(false);
      expect(document.activeElement).toBe(requestChanges);
      expect(screen.queryByRole("dialog")).toBeNull();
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

test("a change request whose read removes Request changes hands the focus to the chip", async () => {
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
      const dialog = within(await screen.findByRole("dialog", { name: "Request changes" }));
      await user.type(dialog.getByRole("textbox", { name: "Reason" }), "The plan names no owner");
      act(() => {
        dialog.getByRole("button", { name: "Request changes" }).focus();
      });
      await user.keyboard("{Enter}");
      const chip = await scope.findByRole("button", { name: "Changes requested" });
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
      await settleReads();
      expect(createArtifactReview).toHaveBeenCalledTimes(1);
      expect(scope.queryByRole("button", { name: "Request changes" })).toBeNull();
      expect(document.activeElement).toBe(chip);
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
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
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
  source: "stored_updates",
  source_version: 1,
  validation_error: "decode live document: unexpected end of input",
};

test("Rebuild keeps its focus until the rebuilt document is read and hands it on", async () => {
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
          <main>
            <button type="button">Elsewhere</button>
            <button type="button">Version history</button>
            {proofDocument()}
          </main>,
          surface
        );
        try {
          const scope = within(view.container);
          const rebuild = await scope.findByRole("button", {
            name: "Rebuild this document",
          });
          rebuild.focus();
          await user.keyboard("{Enter}");
          await waitFor(() => expect(rebuildArtifact).toHaveBeenCalledTimes(1));
          await waitFor(() => expect(rebuild.textContent).toBe("Rebuilding…"));
          await settleReads();
          expectRefusedHoldingFocus(rebuild);
          await user.keyboard("{Enter}");
          await settleReads();
          expectRefusedHoldingFocus(rebuild);
          expect(confirm).toHaveBeenCalledTimes(1);
          expect(rebuildArtifact).toHaveBeenCalledTimes(1);
          const elsewhere = scope.getByRole("button", { name: "Elsewhere" });
          const versionHistory = scope.getByRole("button", { name: "Version history" });
          if (reader === "moves on") elsewhere.focus();

          const answerReread = await landHeld(
            stubs.getArtifactText,
            liveTextQueryOptions(specDocument.id).queryKey,
            () => rebuilt.resolve(rebuiltReport)
          );
          expect(rebuild.isConnected).toBe(true);
          if (reader === "waits") {
            await user.keyboard("{Enter}");
            await settleReads();
            expect(confirm).toHaveBeenCalledTimes(1);
            expect(rebuildArtifact).toHaveBeenCalledTimes(1);
            expectRefusedHoldingFocus(rebuild);
          } else {
            expect(document.activeElement).toBe(elsewhere);
            expect(rebuild).toHaveAttribute("aria-disabled", "true");
          }
          expect(rebuild.textContent).toBe("Rebuilding…");

          answerReread({
            markdown: "The live document",
            token: "sha256:spec-text",
            version: null,
            unsettled: true,
          });
          await waitFor(() => expect(rebuild.isConnected).toBe(false));
          await settleReads();
          expect(document.activeElement).toBe(reader === "waits" ? versionHistory : elsewhere);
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

const closedFieldIssue: IssueDetails = {
  ...fieldIssue,
  closed_at: "2026-10-26T01:00:00Z",
  last_seq: 251,
  status: "done",
};

const fieldState: UserIssueState = { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 };

const FIELD_EDITORS = [
  ["route", PROPERTY_LABELS.route, CONTROL_LABELS.save_route],
  ["parent", PROPERTY_LABELS.parent, CONTROL_LABELS.save_parent],
] as const;

function OpenFieldForm({
  field,
  isClosed = false,
  onClose,
}: {
  field: IssueField;
  isClosed?: boolean;
  onClose: () => void;
}): ReactNode {
  const issue = isClosed ? closedFieldIssue : fieldIssue;
  const writes = useIssueHeaderWrites(issue, fieldState);
  const [open, setOpen] = useState<IssueField | null>(field);
  return (
    <IssueFieldForms
      field={open}
      isClosed={issue.closed_at !== null}
      issue={issue}
      onClose={() => {
        onClose();
        setOpen(null);
      }}
      writes={writes}
    />
  );
}

test("a field editor's Save is refused with its reason, and says it is busy only while it saves", async () => {
  const user = userEvent.setup();
  for (const [field, label, saveLabel] of [
    ["route", PROPERTY_LABELS.route, CONTROL_LABELS.save_route],
    ["parent", PROPERTY_LABELS.parent, CONTROL_LABELS.save_parent],
  ] as const) {
    const closed: string[] = [];
    const view = draw(
      <OpenFieldForm field={field} isClosed onClose={() => closed.push("box")} />,
      "inside"
    );
    try {
      const save = within(view.container).getByRole("button", { name: saveLabel });
      expect(save, `${field}: a closed issue's Save says it is busy`).not.toHaveAttribute(
        "aria-busy"
      );
      expect(save).toHaveAttribute("aria-disabled", "true");
      expect(save).toHaveAccessibleDescription(STATE_LINES.closed);
      await user.click(save);
      expect(closed, `${field}: a refused Save closed the editor`).toEqual([]);
    } finally {
      undraw(view);
    }

    const open = draw(<OpenFieldForm field={field} onClose={() => closed.push("box")} />, "inside");
    try {
      const box = within(open.container).getByRole("textbox", { name: label });
      await waitFor(() => expect(document.activeElement).toBe(box));
      const save = within(open.container).getByRole("button", { name: saveLabel });
      expect(save, `${field}: an open editor refuses its Save`).not.toHaveAttribute(
        "aria-disabled"
      );
      expect(save).not.toHaveAccessibleDescription();
    } finally {
      undraw(open);
    }
  }
});

test("a half-written route refuses Save, and names the line that says the shape", async () => {
  const user = userEvent.setup();
  const closed: string[] = [];
  const view = draw(<OpenFieldForm field="route" onClose={() => closed.push("box")} />, "inside");
  try {
    const box = within(view.container).getByRole("textbox", { name: PROPERTY_LABELS.route });
    await waitFor(() => expect(document.activeElement).toBe(box));
    await user.type(box, "not-an-address");
    const save = within(view.container).getByRole("button", { name: CONTROL_LABELS.save_route });
    expect(save).toHaveAttribute("aria-disabled", "true");
    expect(save).not.toHaveAttribute("aria-busy");
    expect(save).toHaveAccessibleDescription(HELP_LINES.route_shape);
    await user.click(save);
    expect(closed, "a refused Save closed the editor").toEqual([]);
    await user.clear(box);
    await user.type(box, "role:reviewer");
    expect(save).not.toHaveAttribute("aria-disabled");
  } finally {
    undraw(view);
  }
});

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

function drawClosableForm(
  field: IssueField,
  onClose: () => void
): { setClosed: (isClosed: boolean) => void; view: ReturnType<typeof draw> } {
  let setIssueClosed: (isClosed: boolean) => void = () => {};
  const ClosableForm = (): ReactNode => {
    const [isClosed, setClosed] = useState(false);
    setIssueClosed = setClosed;
    return (
      <>
        <button type="button">Before the form</button>
        <OpenFieldForm field={field} isClosed={isClosed} onClose={onClose} />
      </>
    );
  };
  const view = draw(<ClosableForm />, "inside");
  return { setClosed: (isClosed) => act(() => setIssueClosed(isClosed)), view };
}

test.each(["route", "parent"] as const)(
  "an issue closed elsewhere holds the open %s box read-only and leaves the focus in it",
  async (field) => {
    const user = userEvent.setup();
    const patchIssue = answerIssuePatches();
    const closed: string[] = [];
    const { setClosed, view } = drawClosableForm(field, () => closed.push("box"));
    try {
      const box = within(view.container).getByRole<HTMLInputElement>("textbox", {
        name: PROPERTY_LABELS[field],
      });
      await waitFor(() => expect(document.activeElement).toBe(box));
      const typed = field === "route" ? "role:reviewer" : "CORE-12";
      await user.clear(box);
      await user.keyboard(typed);
      setClosed(true);
      expect(document.activeElement).toBe(box);
      expect(box).toHaveAttribute("aria-disabled", "true");
      expect(box).toHaveAttribute("tabindex", "-1");
      await user.keyboard("9{Enter}");
      expect(box).toHaveValue(typed);
      expect(patchIssue).not.toHaveBeenCalled();
      expect(closed).toEqual([]);
      await user.keyboard("{Escape}");
      expect(closed).toEqual(["box"]);
    } finally {
      undraw(view);
      patchIssue.mockRestore();
    }
  }
);

test.each(FIELD_EDITORS)(
  "Enter in the open %s box sends its draft once the issue is open again, and nothing while it is closed",
  async (field, label) => {
    const user = userEvent.setup();
    const patchIssue = answerIssuePatches();
    const closed: string[] = [];
    const { setClosed, view } = drawClosableForm(field, () => closed.push("box"));
    try {
      const box = within(view.container).getByRole("textbox", { name: label });
      await waitFor(() => expect(document.activeElement).toBe(box));
      const typed = field === "route" ? "role:reviewer" : "CORE-12";
      await user.keyboard(typed);
      setClosed(true);
      await user.keyboard("{Enter}");
      expect(patchIssue).not.toHaveBeenCalled();
      expect(closed).toEqual([]);

      setClosed(false);
      await user.keyboard("{Enter}");
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      expect(patchIssue.mock.calls[0]?.slice(0, 2)).toEqual(["CORE-1", { [field]: typed }]);
      expect(closed).toEqual(["box"]);
    } finally {
      undraw(view);
      patchIssue.mockRestore();
    }
  }
);

test.each(FIELD_EDITORS)(
  "Tab passes the open %s box while the issue is closed, and stops at it once the issue is open again",
  async (field, label, saveLabel) => {
    const user = userEvent.setup();
    const { setClosed, view } = drawClosableForm(field, () => {});
    try {
      const scope = within(view.container);
      const box = scope.getByRole("textbox", { name: label });
      const before = scope.getByRole("button", { name: "Before the form" });
      const save = scope.getByRole("button", { name: saveLabel });
      await waitFor(() => expect(document.activeElement).toBe(box));

      setClosed(true);
      act(() => before.focus());
      await user.tab();
      expect(document.activeElement).toBe(save);
      await user.tab({ shift: true });
      expect(document.activeElement).toBe(before);

      setClosed(false);
      await user.tab();
      expect(document.activeElement).toBe(box);
    } finally {
      undraw(view);
    }
  }
);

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
    expect(cancel).toHaveAttribute("aria-busy", "true");
    expect(cancel).toHaveAccessibleDescription(ANSWER_LINES.saving_field);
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

function ClosingFieldForm({
  closes,
  field,
  shut,
}: {
  closes: { run?: () => void };
  field: IssueField;
  shut: () => void;
}): ReactNode {
  const [closed, setClosed] = useState(false);
  closes.run = () => setClosed(true);
  return <OpenFieldForm field={field} isClosed={closed} onClose={shut} />;
}

test.each(FIELD_EDITORS)(
  "a close made elsewhere leaves the caret in the %s box, which then takes no typing",
  async (field, label) => {
    const user = userEvent.setup();
    const closes: { run?: () => void } = {};
    let shuts = 0;
    const unemulate = emulateChromiumFocusFixup();
    const view = draw(
      <ClosingFieldForm
        closes={closes}
        field={field}
        shut={() => {
          shuts += 1;
        }}
      />,
      "inside"
    );
    try {
      const box = within(view.container).getByRole("textbox", { name: label });
      await waitFor(() => expect(document.activeElement).toBe(box));
      const typed = field === "route" ? "role:reviewer" : "CORE-2";
      const help = document.getElementById(`issue-${field}-help`)?.textContent;
      expect(box).toHaveAccessibleDescription(help);
      await user.clear(box);
      await user.type(box, typed);
      expect(box).toHaveValue(typed);
      await act(async () => closes.run?.());
      await afterFrameAndTasks();
      expect(
        box,
        `the held ${field} box does not say why it takes no typing`
      ).toHaveAccessibleDescription(`${help} ${STATE_LINES.closed}`);
      expect(box, `the ${field} box was taken out of reach`).not.toBeDisabled();
      expect(box).toHaveAttribute("aria-disabled", "true");
      expect(box.tabIndex, `the close left the ${field} box in the Tab order`).toBe(-1);
      expect(document.activeElement, `the close moved the caret out of the ${field} box`).toBe(box);
      await user.type(box, "9");
      expect(box).toHaveValue(typed);
      await user.keyboard("{Enter}");
      await afterFrameAndTasks();
      expect(shuts, `Enter in the held ${field} box sent the form`).toBe(0);
      expect(document.activeElement).toBe(box);
    } finally {
      undraw(view);
      unemulate();
    }
  }
);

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
    name: "Reply or answer",
  }) as HTMLTextAreaElement;
}

async function radioOf(scope: CardScope, name: string): Promise<HTMLInputElement> {
  return (await scope.findByRole("radio", { name })) as HTMLInputElement;
}

function replyOf(scope: CardScope): HTMLElement {
  return scope.getByRole("button", { name: "Reply" });
}

async function offerReplyInstead(
  scope: CardScope,
  user: UserEvent
): Promise<{ anyway: HTMLElement; instead: HTMLElement }> {
  await user.type(answerBoxOf(scope), "Which path is safer?");
  await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
  const instead = await scope.findByRole("button", { name: "Reply instead" });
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
      await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
      expect(document.activeElement).toBe(control);
    },
    ask: { options: [] },
    name: "answer box, with Ctrl+Shift+Enter,",
    press: async (scope, user) => {
      const box = answerBoxOf(scope);
      await user.type(box, "Ship it after the freeze");
      await user.keyboard("{Control>}{Shift>}{Enter}{/Shift}{/Control}");
      return box;
    },
    write: "answer",
  },
  {
    again: async (scope, user, control) => {
      await user.keyboard("more");
      expect(answerBoxOf(scope).value).toBe("Stage it before the release");
      await user.keyboard("{Control>}{Enter}{/Control}");
      expect(document.activeElement).toBe(control);
    },
    keepsFocusOnLanding: true,
    name: "answer box, with Ctrl+Enter,",
    press: async (scope, user) => {
      const box = answerBoxOf(scope);
      await user.type(box, "Stage it before the release");
      await user.keyboard("{Control>}{Enter}{/Control}");
      return box;
    },
    write: "clarification",
  },
  {
    again: pressEnter,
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
    keepsFocusOnLanding: true,
    name: "Reply",
    press: async (scope, user) => {
      await user.type(answerBoxOf(scope), "Stage it before the release");
      const reply = replyOf(scope);
      act(() => {
        reply.focus();
      });
      await user.keyboard("{Enter}");
      return reply;
    },
    write: "clarification",
  },
  {
    again: pressEnter,
    ask: { options: [] },
    name: "Reply instead",
    press: async (scope, user) => {
      const { instead } = await offerReplyInstead(scope, user);
      await user.keyboard("{Enter}");
      return instead;
    },
    write: "clarification",
  },
  {
    again: pressEnter,
    ask: { options: [] },
    name: "Answer with it anyway",
    press: async (scope, user) => {
      const { anyway } = await offerReplyInstead(scope, user);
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
  expectRefusedHoldingFocus(control);
  if (control instanceof HTMLTextAreaElement) expect(control).toHaveAttribute("readonly");
  if (control instanceof HTMLInputElement) {
    expect(control.closest("fieldset")).toHaveAttribute("aria-disabled", "true");
  }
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
      const answerReread = await landHeld(
        reads.read,
        ["ask-thread", ask.id],
        () => answered.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "made" })),
        2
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

test("inside NoTooltips Reply keeps the focus until the ask is read again", async () => {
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
      const reply = replyOf(scope);
      act(() => {
        reply.focus();
      });
      await user.keyboard("{Enter}");
      await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
      await settleReads();
      expectRefusedHoldingFocus(reply);
      await user.keyboard("{Enter}");
      await settleReads();
      expect(createComment).toHaveBeenCalledTimes(1);
      expectRefusedHoldingFocus(reply);

      focus.start();
      const answerReread = await landHeld(reads.read, ["ask-thread", ask.id], () =>
        said.resolve({} as Comment)
      );
      expect(answerBoxOf(scope).value).toBe("");
      if (surface === "inside") {
        expectRefusedHoldingFocus(reply);
        await user.keyboard("{Enter}");
        await settleReads();
        expect(createComment).toHaveBeenCalledTimes(1);
        expectRefusedHoldingFocus(reply);
        expectAnswerBoxReadOnly(scope);
        expect(focus.moved).toHaveLength(0);
      } else {
        expectRefusedHoldingFocus(reply);
        expect(reply.hasAttribute("readonly")).toBe(false);
        expect(reply.closest("fieldset")?.hasAttribute("aria-disabled") ?? false).toBe(false);
        expect(focus.moved).toHaveLength(0);
      }

      answerReread(threadOf(ask));
      await waitFor(() => expect(reply.getAttribute("aria-describedby")).not.toBeNull());
      await settleReads();
      expectRefusedHoldingFocus(reply);
      expect(
        document.getElementById(reply.getAttribute("aria-describedby") ?? "")?.textContent
      ).toBe(ASK_FORM_WORDS.refused.empty);
      expect(document.activeElement).toBe(reply);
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

test("inside NoTooltips Reply instead keeps the focus until the ask is read again", async () => {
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
      const { anyway, instead } = await offerReplyInstead(scope, user);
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
        expectOneMoveToRow(focus, row);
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

test("inside NoTooltips `b` on Answer with it anyway hands the focus on once the ask is read again", async () => {
  const user = userEvent.setup();
  for (const attempt of ["first", "after a refused reply"] as const) {
    const unemulate = emulateChromiumFocusFixup();
    const ask = openAsk({ id: `ask-b-${attempt === "first" ? "first" : "retry"}`, options: [] });
    const reads = askReads(ask);
    const said = Promise.withResolvers<Comment>();
    const createComment = answerIssueComments();
    if (attempt === "first") createComment.mockImplementation(() => said.promise);
    else {
      createComment.mockRejectedValueOnce(
        new ApiError(400, { error: "Dispatch refused this comment." })
      );
    }
    const view = draw(
      <KeymapProvider>
        <main>
          <AskRow ask={ask} getAskThread={reads.read} />
        </main>
      </KeymapProvider>,
      "inside"
    );
    try {
      const scope = within(view.container);
      await settleReads();
      const { anyway } = await offerReplyInstead(scope, user);
      await user.tab();
      expect(document.activeElement).toBe(anyway);
      if (attempt !== "first") {
        await user.keyboard("b");
        await waitFor(() => expect(createComment).toHaveBeenCalledTimes(1));
        await scope.findByRole("alert");
        await settleReads();
        expect(anyway.getAttribute("aria-disabled")).toBe("true");
        await user.click(answerBoxOf(scope));
        act(() => anyway.focus());
        createComment.mockImplementation(() => said.promise);
      }
      const sent = createComment.mock.calls.length;
      await user.keyboard("b");
      await waitFor(() => expect(createComment).toHaveBeenCalledTimes(sent + 1));
      await settleReads();

      const answerReread = await landHeld(reads.read, ["ask-thread", ask.id], () =>
        said.resolve({} as Comment)
      );
      expect(anyway.isConnected).toBe(true);
      expect(document.activeElement).toBe(anyway);

      answerReread(threadOf(ask));
      await waitFor(() => expect(anyway.isConnected).toBe(false));
      await settleReads();
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(replyOf(scope));
    } finally {
      createComment.mockRestore();
      undraw(view);
      unemulate();
    }
  }
});

test("outside NoTooltips AskCard sends an answer pressed while the ask is read again after a reply", async () => {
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
