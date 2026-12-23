import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { MAX_ISSUE_ADVANCES } from "@legion/contracts";
import { type RenderResult, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { graphNode } from "../../__tests__/graph-fixture";
import { artifact as specDocument } from "../../__tests__/proof-document";
import { statesOf } from "../../__tests__/registry-states";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import type { Actor, Artifact, ArtifactReview, Ask, Priorities, Subscriber } from "../../api/types";
import { Chip } from "../../components/Chip";
import { CopyButton } from "../../components/CopyButton";
import { MultiSelect } from "../../components/MultiSelect";
import { LabelPill, Pill, StatusPill } from "../../components/Pill";
import { PinButton } from "../../components/PinButton";
import { RefusableButton } from "../../components/RefusableButton";
import { SearchBox } from "../../components/SearchBox";
import { withoutEllipsis } from "../../components/tooltips";
import * as classes from "../../theme/classes";
import * as shellClasses from "../../theme/shell-classes";
import { ComponentPicker } from "../architecture/ComponentPicker";
import { ApprovalChip } from "../doc/ApprovalChip";
import { ConnectionDot } from "../doc/ConnectionDot";
import { AskCard } from "../inbox/AskCard";
import { ApprovalSteps } from "../issue/ApprovalSteps";
import { AssigneeControl } from "../issue/AssigneeControl";
import { ClaimChip } from "../issue/ClaimChip";
import { GitHubLink } from "../issue/GitHubLink";
import type { StepEntry } from "../issue/gated-steps";
import { componentsControlName, IssueComponentsLine } from "../issue/IssueComponentsLine";
import { IssueLabels } from "../issue/IssueLabels";
import { issuePriority } from "../issue/issue-priority";
import { PriorityControl, PriorityEditor } from "../issue/PriorityControl";
import { RepoControl } from "../issue/RepoControl";
import {
  RouteReachUnknownMarker,
  UnreachableRouteMarker,
  UnresponsiveRouteMarker,
} from "../issue/RouteReach";
import { SubscribedAgents } from "../issue/SubscribedAgents";
import { IssuePriorityLine } from "../priorities/IssuePriorityLine";
import { AgentName, AgentUnresponsiveNote } from "../refs/AgentName";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { relativeTimeLabel } from "../refs/relative-time";
import { Timestamp } from "../refs/Timestamp";
import { AUTHOR_TEXT_ATTRIBUTE, PAGE_CHROME_ATTRIBUTE } from "./page-structure";
import { ANSWER_LINES, AUTHOR_KIND_WORDS, CONTROL_LABELS, STATE_LINES } from "./page-words";
import { PROPERTY_LABELS } from "./property-labels";
import {
  architecture,
  CLAIMED_AT,
  classOf,
  definePopover,
  definitionOf,
  doc,
  draw,
  GONE_SESSION,
  HandOnPickerOpen,
  heldRead,
  idlePriorityWrite,
  LIVE_SESSION,
  listed,
  minutesFromNow,
  openAsk,
  priorities,
  proofDocument,
  REWRITE_FAILED_REASON,
  rewriteBadges,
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

interface Mount {
  readonly name: string;
  readonly node: () => ReactNode;
  readonly settle?: (view: RenderResult, user: UserEvent) => Promise<void>;
  readonly outside?: (root: HTMLElement) => readonly Element[];
}

interface Drawn {
  readonly elements: readonly Element[];
  readonly view: RenderResult;
}

async function drawMount(mount: Mount, surface: Surface): Promise<Drawn> {
  answerDefaults();
  const user = userEvent.setup();
  const view = draw(mount.node(), surface);
  await (mount.settle ?? settleReads)(view, user);
  const skipped = mount.outside?.(view.baseElement) ?? [];
  const elements = [...view.baseElement.querySelectorAll("*")].filter(
    (element) => !skipped.some((root) => root.contains(element))
  );
  return { elements, view };
}

const reviews: ArtifactReview[] = [
  {
    actor: { id: "alice", kind: "user" },
    artifact_id: "artifact-notes",
    ask_id: null,
    carries_version: null,
    content_sha256: null,
    content_sha256_source: null,
    created_at: "2026-09-10T00:00:00Z",
    id: "review-1",
    kind: "person",
    reason: null,
    state: "approved",
    version: 2,
  },
  {
    actor: { id: "bob", kind: "user" },
    artifact_id: "artifact-notes",
    ask_id: null,
    carries_version: null,
    content_sha256: null,
    content_sha256_source: null,
    created_at: "2026-09-11T00:00:00Z",
    id: "review-2",
    kind: "person",
    reason: "Please tighten the intro.",
    state: "changes_requested",
    version: 3,
  },
];

function githubAnswer(body: unknown): Response {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

interface Stubs {
  readonly defineWords: Mock<typeof api.defineWords>;
  readonly getArchitecture: Mock<typeof api.getArchitecture>;
  readonly getArtifact: Mock<typeof api.getArtifact>;
  readonly getArtifactBlocks: Mock<typeof api.getArtifactBlocks>;
  readonly getArtifactText: Mock<typeof api.getArtifactText>;
  readonly getDocumentRead: Mock<typeof api.getDocumentRead>;
  readonly getIssueDecisions: Mock<typeof api.getIssueDecisions>;
  readonly getIssueSubscribers: Mock<typeof api.getIssueSubscribers>;
  readonly getReferences: Mock<typeof api.getReferences>;
  readonly githubRest: Mock<typeof api.githubRest>;
  readonly listAgents: Mock<typeof api.listAgents>;
  readonly listAgentStates: Mock<typeof api.listAgentStates>;
  readonly listArtifactReviews: Mock<typeof api.listArtifactReviews>;
  readonly listIssueAsks: Mock<typeof api.listIssueAsks>;
  readonly listIssues: Mock<typeof api.listIssues>;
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
  stubs = {
    defineWords: spyOn(api, "defineWords"),
    getArchitecture: spyOn(api, "getArchitecture"),
    getArtifact: spyOn(api, "getArtifact"),
    getArtifactBlocks: spyOn(api, "getArtifactBlocks"),
    getArtifactText: spyOn(api, "getArtifactText"),
    getDocumentRead: spyOn(api, "getDocumentRead"),
    getIssueDecisions: spyOn(api, "getIssueDecisions"),
    getIssueSubscribers: spyOn(api, "getIssueSubscribers"),
    getReferences: spyOn(api, "getReferences"),
    githubRest: spyOn(api, "githubRest"),
    listAgents: spyOn(api, "listAgents"),
    listAgentStates: spyOn(api, "listAgentStates"),
    listArtifactReviews: spyOn(api, "listArtifactReviews"),
    listIssueAsks: spyOn(api, "listIssueAsks"),
    listIssues: spyOn(api, "listIssues"),
    listPriorities: spyOn(api, "listPriorities"),
    listProjectArchitectureSources: spyOn(api, "listProjectArchitectureSources"),
    listProjects: spyOn(api, "listProjects"),
    listUsers: spyOn(api, "listUsers"),
    putDocumentRead: spyOn(api, "putDocumentRead"),
    whoAmI: spyOn(api, "whoAmI"),
  };
  answerDefaults();
});

afterEach(() => {
  for (const stub of Object.values(stubs)) stub.mockRestore();
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
});

const originalClipboard = navigator.clipboard;

function answerDefaults(): void {
  stubs.defineWords.mockImplementation(async (input) => definitionOf(input.words?.[0] ?? ""));
  stubs.getArchitecture.mockResolvedValue(architecture);
  stubs.getArtifact.mockImplementation(async (id) =>
    id === specDocument.id ? specDocument : notes
  );
  stubs.getArtifactBlocks.mockResolvedValue([
    {
      from: 0,
      id: "block-1",
      references: { asks: 1, comments: 1 },
      to: 17,
      token: "sha256:block-1",
      type: "paragraph",
    },
  ]);
  stubs.getArtifactText.mockResolvedValue({
    markdown: "The live document",
    token: "sha256:spec-text",
    version: null,
    unsettled: true,
  });
  stubs.getDocumentRead.mockImplementation(async (id) => ({
    artifact_id: id,
    read_at: null,
    version: null,
  }));
  stubs.getIssueDecisions.mockResolvedValue({
    decisions: [],
    document: null,
    entries: [],
    open_questions: [],
  });
  stubs.getIssueSubscribers.mockResolvedValue([]);
  stubs.getReferences.mockResolvedValue({
    edges: [],
    node: graphNode({ id: "ask-1", kind: "ask" }),
  });
  stubs.githubRest.mockImplementation(async (path) => {
    if (path === "repos/owner/repository/pulls/7") {
      return githubAnswer({
        head: { sha: "abcdef" },
        merged: false,
        state: "open",
        title: "Ship it",
      });
    }
    if (path.startsWith("repos/owner/repository/commits/abcdef/check-runs")) {
      return githubAnswer({
        check_runs: [
          { check_suite: { id: 1 }, conclusion: "success", id: 1, name: "ci", status: "completed" },
        ],
      });
    }
    if (path.startsWith("repos/owner/repository/actions/runs")) {
      return githubAnswer({ workflow_runs: [{ check_suite_id: 1, event: "pull_request", id: 1 }] });
    }
    throw new Error(`no GitHub answer for ${path}`);
  });
  const registry = [
    listed(LIVE_SESSION, "Implementer"),
    listed(STALLED_SESSION, "Reviewer", "unresponsive"),
  ];
  stubs.listAgents.mockResolvedValue(registry);
  stubs.listAgentStates.mockImplementation(statesOf(registry));
  stubs.listArtifactReviews.mockResolvedValue(reviews);
  stubs.listIssueAsks.mockResolvedValue([]);
  stubs.listIssues.mockResolvedValue([]);
  stubs.listPriorities.mockResolvedValue(priorities);
  stubs.listProjectArchitectureSources.mockResolvedValue([]);
  stubs.listProjects.mockResolvedValue([]);
  stubs.listUsers.mockResolvedValue([]);
  stubs.putDocumentRead.mockImplementation(async (id, version) => ({
    artifact_id: id,
    read_at: "2026-09-09T00:00:00Z",
    version,
  }));
  stubs.whoAmI.mockResolvedValue({ event_head: "0", kind: "user", login: "alice" });
}

const notes = doc("artifact-notes", "notes.md");

function notesWith(approval: UncarriedApproval): Artifact {
  return { ...notes, approval: { ...approval, carries_version: null } };
}

function stepEntries(
  verification: "not requested" | "sent back",
  values = {
    reason: "The checks name no command.",
    spec: "spec.md",
    verification: "verification.md",
  }
): StepEntry[] {
  return [
    {
      document: doc(SPEC_ID, values.spec, {
        latest_version: 2,
        state: "awaiting",
        waiting_on: "human",
      }),
      label: "Spec",
      step: "spec",
    },
    verification === "sent back"
      ? {
          document: doc(VERIFICATION_ID, values.verification, {
            by: { id: "bob", kind: "user" },
            latest_version: 3,
            reason: values.reason,
            state: "changes_requested",
            version: 3,
          }),
          label: "Verification",
          step: "criteria",
        }
      : { document: undefined, label: "Verification", step: "criteria" },
  ];
}

function openApprovalAsk(): Ask {
  return openAsk({
    approval: {
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 12,
      version: 12,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec-md" },
    id: "ask-2",
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md (version 12)?",
    urgency: "high",
  });
}

function blockAsk(id: string, blockId: string, question: string): Ask {
  return openAsk({
    author: { id: LIVE_SESSION, kind: "session", origin: { session_title: "Architect" } },
    block_artifact: { id: specDocument.id, primary: true, slug: "spec" },
    block_id: blockId,
    id,
    options: [{ label: "Ship" }, { label: "Hold" }],
    question,
    urgency: "high",
  });
}

function subscriber(sessionId: string, title: string, removable: boolean): Subscriber {
  return {
    last_seen: Date.now(),
    live: true,
    removable,
    session_id: sessionId,
    title,
    topics: [removable ? "notifications.dispatch.issue.CORE-1.>" : "notifications.dispatch.>"],
    via: removable ? "notifications.dispatch.issue.CORE-1.>" : "notifications.dispatch.>",
  };
}

function pressing(name: string | RegExp) {
  return async (view: RenderResult, user: UserEvent) => {
    await settleReads();
    await user.click(await within(view.container).findByRole("button", { name }));
    await settleReads();
  };
}

function askCardChildren(root: HTMLElement): Element[] {
  return [
    ...root.querySelectorAll(
      "form fieldset > label, section[aria-label='Recipients'], section[aria-label='Replies'], .dispatch-markdown"
    ),
  ];
}

function documentEditor(root: HTMLElement): Element[] {
  return [...root.querySelectorAll("article[aria-label='Document'] > div:first-child")];
}

function markdownBodies(root: HTMLElement): Element[] {
  return [...root.querySelectorAll(".dispatch-markdown")];
}

const DEFINED = "The way a change reaches production after review.";
const AGENT_DEFINED = "The path that ships on Thursday, after the freeze.";
const DEFINE_FAILURE = "The model gave no meaning for these words.";
const DEFINE_REFUSAL = "These words are not in the question.";

const ASSIGNEE = "bob@example.com";
const ASKED_OF = "alice@example.com";

const MOUNTS: readonly Mount[] = [
  {
    name: "CopyButton, copied and refused",
    node: () => (
      <>
        <CopyButton value="session-1" what="session ID">
          ID
        </CopyButton>
        <CopyButton value="CORE-1" what="issue key" />
      </>
    ),
    settle: async (view, user) => {
      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value: { writeText: async () => undefined },
      });
      await user.click(
        within(view.container).getByRole("button", { name: "Copy session ID session-1" })
      );
      Object.defineProperty(navigator, "clipboard", {
        configurable: true,
        value: { writeText: async () => Promise.reject(new Error("denied")) },
      });
      await user.click(
        within(view.container).getByRole("button", { name: "Copy issue key CORE-1" })
      );
      await within(view.container).findByText("Copied");
      await within(view.container).findByText(/Copy failed/);
    },
  },
  {
    name: "MultiSelect, open with a pick, details and a refusal",
    node: () => (
      <MultiSelect
        emptyMessage="No labels yet."
        error="Labels must be 1–40 characters."
        label="Labels"
        onChange={() => undefined}
        onOpenChange={() => undefined}
        open
        optionDetail={(value) => (value === "api" ? "3" : undefined)}
        options={["api", "docs"]}
        searchLabel="Search labels"
        selected={["docs"]}
      />
    ),
  },
  {
    name: "MultiSelect, open with nothing to pick",
    node: () => (
      <MultiSelect
        emptyMessage="No labels yet."
        label="Labels"
        onChange={() => undefined}
        onOpenChange={() => undefined}
        open
        options={[]}
        searchLabel="Search labels"
        selected={[]}
      />
    ),
  },
  {
    name: "Pill, LabelPill and StatusPill",
    node: () => (
      <>
        <Pill>3</Pill>
        <LabelPill>api</LabelPill>
        <LabelPill selected>2 unread replies</LabelPill>
        <StatusPill>In progress</StatusPill>
      </>
    ),
  },
  {
    name: "PinButton, pinned, unpinned and quiet",
    node: () => (
      <>
        <PinButton label="Unpin CORE-1" onClick={() => undefined} pinned />
        <PinButton label="Pin CORE-1" onClick={() => undefined} pinned={false} />
        <PinButton label="Pin this turn" onClick={() => undefined} pinned={false} quiet />
      </>
    ),
  },
  {
    name: "RefusableButton, primary refused and compact secondary",
    node: () => (
      <>
        <RefusableButton refusal="Write a reason first.">Send</RefusableButton>
        <RefusableButton look="secondary-compact" refusal={null}>
          Attach
        </RefusableButton>
      </>
    ),
  },
  {
    name: "ApprovalChip, each state, and the Request changes dialog",
    node: () => (
      <>
        <ApprovalChip
          artifact={notesWith({ latest_version: 3, state: "awaiting" })}
          variant="header"
        />
        <ApprovalChip
          artifact={notesWith({ latest_version: 5, state: "stale", version: 3 })}
          size="compact"
          variant="header"
        />
        <ApprovalChip artifact={notesWith({ latest_version: 3, state: "approved", version: 3 })} />
      </>
    ),
    settle: async (view, user) => {
      const [requestChanges] = within(view.container).getAllByRole("button", {
        name: "Request changes",
      });
      if (requestChanges === undefined) throw new Error("no Request changes");
      await user.click(requestChanges);
      await within(view.container).findByRole("dialog", { name: "Request changes" });
    },
  },
  {
    name: "ApprovalChip, the Reviews dialog",
    node: () => (
      <ApprovalChip
        artifact={notesWith({ latest_version: 3, state: "changes_requested", version: 3 })}
      />
    ),
    outside: markdownBodies,
    settle: async (view, user) => {
      await user.click(within(view.container).getByRole("button", { name: "Changes requested" }));
      const dialog = await within(view.container).findByRole("dialog", { name: "Reviews" });
      await within(dialog).findByText("Please tighten the intro.");
      await settleReads();
    },
  },
  {
    name: "ConnectionDot, each state and a pending notice",
    node: () => (
      <>
        <ConnectionDot artifactId="artifact-1" connection="connected" pending={undefined} />
        <ConnectionDot artifactId="artifact-1" connection="connecting" pending={undefined} />
        <ConnectionDot artifactId="artifact-1" connection="failed" pending={undefined} />
        <ConnectionDot
          artifactId="artifact-1"
          connection="offline"
          pending={{ count: 2, kept: 0, readOnly: false, stored: true }}
        />
      </>
    ),
  },
  {
    name: "ProofDocument, two open decisions and a block's references",
    node: () => {
      stubs.listIssueAsks.mockResolvedValue([
        { ...blockAsk("ask-b1", "b-1", "Should we ship?"), last_reply: null },
        { ...blockAsk("ask-b2", "b-2", "Which region?"), last_reply: null },
      ]);
      return proofDocument();
    },
    outside: documentEditor,
    settle: async (view) => {
      await within(view.container).findByRole("navigation", { name: "Open decisions" });
      await within(view.container).findByRole("button", { name: "2 references on block" });
    },
  },
  {
    name: "ProofDocument, a history that cannot load",
    node: () => {
      stubs.getArtifactText.mockRejectedValue(
        new ApiError(409, { code: "DOCUMENT_UNLOADABLE", error: "The stored history cannot load." })
      );
      return proofDocument();
    },
    outside: documentEditor,
    settle: async (view) => {
      await within(view.container).findByRole("button", {
        name: "Rebuild from the latest version",
      });
    },
  },
  {
    name: "AskCard, an open blocking question with its session's handles open",
    node: () => {
      const ask = openAsk();
      return (
        <AskCard ask={ask} getAskThread={async () => threadOf(ask)} initialThread={threadOf(ask)} />
      );
    },
    outside: askCardChildren,
    settle: async (view, user) => {
      await settleReads();
      await user.click(
        within(view.container).getByRole("button", { expanded: false, name: /Implementer/ })
      );
      await within(view.baseElement).findByRole("button", { name: /Copy session ID/ });
    },
  },
  {
    name: "AskCard, an open approval request, compact",
    node: () => {
      const ask = openApprovalAsk();
      return (
        <AskCard
          ask={ask}
          getAskThread={async () => threadOf(ask)}
          initialThread={threadOf(ask)}
          variant="compact"
        />
      );
    },
    outside: askCardChildren,
  },
  {
    name: "RewriteBadge, rewriting, rewritten, the original shown and failed",
    node: rewriteBadges,
  },
  {
    name: "AskHandOnPicker, the assignee first and the person asked now ticked",
    node: () => {
      stubs.listUsers.mockResolvedValue([{ login: ASKED_OF }, { login: ASSIGNEE }]);
      return <HandOnPickerOpen assignee={ASSIGNEE} waitingOn={ASKED_OF} />;
    },
  },
  {
    name: "DefinePopover, a meaning with its links and the asking agent's answer",
    node: () => {
      stubs.defineWords.mockImplementation(async () =>
        definitionOf("release path", {
          agent: { answer: AGENT_DEFINED, session: LIVE_SESSION, state: "answered" },
          definitions: [
            {
              links: ["dispatch://CORE-1/spec", "https://example.com/notes"],
              meaning: DEFINED,
              words: "release path",
            },
          ],
        })
      );
      return definePopover("release path");
    },
  },
  {
    name: "DefinePopover, words Dispatch gave no meaning for, and words it refused to define",
    node: () => {
      stubs.defineWords.mockImplementation(async (input) => {
        if (input.words?.[0] === "stage") {
          return definitionOf("stage", { definitions: [], failure: DEFINE_FAILURE });
        }
        throw new ApiError(422, { code: "DEFINITION_INPUT", error: DEFINE_REFUSAL });
      });
      return (
        <>
          {definePopover("stage")}
          {definePopover("freeze")}
        </>
      );
    },
  },
  {
    name: "IssuePriorityLine, its own priority and an inherited one",
    node: () => (
      <IssuePriorityLine
        disabled={false}
        issue={{
          advances: [
            { id: "rocq-lean", inherited: false },
            { id: "evals-now", inherited: true },
          ],
          advances_revision: 1,
          key: "CORE-1",
        }}
      />
    ),
    settle: async (view) => {
      await within(view.container).findByRole("link", { name: /Rocq and Lean/ });
    },
  },
  {
    name: "IssuePriorityLine, adding a priority",
    node: () => (
      <IssuePriorityLine
        disabled={false}
        issue={{ advances: [], advances_revision: 1, key: "CORE-1" }}
      />
    ),
    settle: pressing(CONTROL_LABELS.edit_priorities),
  },
  {
    name: "IssuePriorityLine, in a row of Details",
    node: () => (
      <>
        <IssuePriorityLine
          disabled={false}
          inRow
          issue={{
            advances: [{ id: "rocq-lean", inherited: false }],
            advances_revision: 1,
            key: "CORE-1",
          }}
        />
        <IssuePriorityLine
          disabled={false}
          inRow
          issue={{ advances: [], advances_revision: 1, key: "CORE-2" }}
        />
      </>
    ),
  },
  {
    name: "AgentName, each state the registry reads and each shape",
    node: () => (
      <>
        <AgentName actor={{ id: LIVE_SESSION, kind: "session" }} />
        <AgentName actor={{ id: STALLED_SESSION, kind: "session" }} inline />
        <AgentName sessionId={GONE_SESSION} storedTitle="Old planner" />
        <AgentName
          actor={{ id: LIVE_SESSION, kind: "session" }}
          control={(name) => <button type="button">{name}</button>}
          kind="control"
        />
        <AgentName actor={{ id: "alice", kind: "user" }} />
        <AgentUnresponsiveNote lastSeen={Date.now() - 10 * 60_000} state="unresponsive" />
      </>
    ),
    settle: async (view) => {
      await waitFor(() =>
        expect(view.container.querySelector(`[data-agent-state="unresponsive"]`)).not.toBeNull()
      );
    },
  },
  {
    name: "AgentName and ClaimChip, with no registry read",
    node: () => {
      stubs.listAgentStates.mockRejectedValue(new Error("Envoy listener unreachable"));
      return (
        <>
          <AgentName actor={{ id: LIVE_SESSION, kind: "session" }} />
          <ClaimChip claim={{ actor: { id: LIVE_SESSION, kind: "session" }, at: CLAIMED_AT }} />
        </>
      );
    },
    settle: async (view) => {
      await waitFor(() =>
        expect(view.container.querySelector(`[data-agent-state="unknown"]`)).not.toBeNull()
      );
      await settleReads();
    },
  },
  {
    name: "Timestamp, exact",
    node: () => <Timestamp at={CLAIMED_AT} exact />,
  },
  {
    name: "ApprovalSteps, Details' size with versions and reasons",
    node: () => (
      <ApprovalSteps
        entries={stepEntries("sent back")}
        primaryArtifactId={SPEC_ID}
        versions={{ asks: [specRequest], issueKey: "CORE-1" }}
      />
    ),
  },
  {
    name: "ApprovalSteps, Details' size with versions and a step not requested",
    node: () => (
      <ApprovalSteps
        entries={stepEntries("not requested")}
        primaryArtifactId={SPEC_ID}
        versions={{ asks: [specRequest], issueKey: "CORE-1" }}
      />
    ),
  },
  {
    name: "ApprovalSteps, the header's compact size",
    node: () => (
      <ApprovalSteps
        entries={stepEntries("not requested")}
        primaryArtifactId={SPEC_ID}
        reasons={false}
        size="compact"
      />
    ),
  },
  {
    name: "ApprovalSteps, the header's compact size with a step sent back",
    node: () => (
      <ApprovalSteps
        entries={stepEntries("sent back")}
        primaryArtifactId={SPEC_ID}
        reasons={false}
        size="compact"
      />
    ),
  },
  {
    name: "AssigneeControl, both variants, assigned and not",
    node: () => (
      <>
        <AssigneeControl assignee="alice@example.com" issueKey="CORE-1" />
        <AssigneeControl assignee={null} issueKey="CORE-2" />
        <AssigneeControl assignee="alice@example.com" issueKey="CORE-3" variant="header" />
        <AssigneeControl assignee={null} issueKey="CORE-4" variant="header" />
      </>
    ),
  },
  {
    name: "PriorityControl and PriorityEditor, both variants, set and not",
    node: () => (
      <>
        <PriorityControl issueKey="CORE-1" priority={issuePriority({ priority: 0 })} />
        <PriorityControl issueKey="CORE-2" priority={issuePriority({ priority: null })} />
        <PriorityEditor
          issueKey="CORE-3"
          variant="header"
          write={{ ...idlePriorityWrite, shown: issuePriority({ priority: 1 }) }}
        />
        <PriorityEditor issueKey="CORE-4" variant="header" write={idlePriorityWrite} />
      </>
    ),
  },
  {
    name: "ClaimChip, held, lapsed, unresponsive and in a row of Details",
    node: () => (
      <>
        <ClaimChip claim={{ actor: { id: LIVE_SESSION, kind: "session" }, at: CLAIMED_AT }} />
        <ClaimChip claim={{ actor: { id: GONE_SESSION, kind: "session" }, at: CLAIMED_AT }} />
        <ClaimChip
          claim={{ actor: { id: STALLED_SESSION, kind: "session" }, at: CLAIMED_AT }}
          liveness={{
            holder_state: "unresponsive",
            last_seen: minutesFromNow(-10),
            takeable_at: minutesFromNow(20),
          }}
        />
        <ClaimChip
          claim={{ actor: { id: STALLED_SESSION, kind: "session" }, at: CLAIMED_AT }}
          liveness={{
            holder_state: "unresponsive",
            last_seen: minutesFromNow(-90),
            takeable_at: minutesFromNow(-30),
          }}
        />
        <ClaimChip claim={{ actor: { id: LIVE_SESSION, kind: "session" }, at: CLAIMED_AT }} inRow />
      </>
    ),
    settle: async (view) => {
      await within(view.container).findByTestId("issue-claim-lapsed");
      await settleReads();
    },
  },
  {
    name: "GitHubLink, a pull request, a plain link and an unsafe one",
    node: () => (
      <>
        <GitHubLink link={{ url: "https://github.com/owner/repository/pull/7" }} />
        <GitHubLink link={{ url: "https://example.com/notes" }} />
        <GitHubLink link={{ url: "javascript:alert(1)" }} />
      </>
    ),
    settle: async (view) => {
      await within(view.container).findByText(/checks/);
    },
  },
  {
    name: "IssueComponentsLine, an explicit set, inherited, none and not attached",
    node: () => (
      <>
        <IssueComponentsLine
          issue={{
            components: {
              ids: ["dispatch-server"],
              inherited_from: "CORE-9",
              mode: "explicit",
              reason: null,
              unknown: ["old-queue"],
            },
            key: "CORE-1",
            project: "CORE",
            status: "todo",
            title: "Ship",
          }}
        />
        <IssueComponentsLine
          issue={{
            components: {
              ids: [],
              inherited_from: null,
              mode: "none",
              reason: "A process change",
              unknown: [],
            },
            key: "CORE-2",
            project: "CORE",
            status: "todo",
            title: "Ship",
          }}
        />
        <IssueComponentsLine
          issue={{
            components: {
              ids: [],
              inherited_from: null,
              mode: "inherit",
              reason: null,
              unknown: [],
            },
            key: "CORE-3",
            project: "CORE",
            status: "todo",
            title: "Ship",
          }}
        />
        <IssueComponentsLine
          inRow
          issue={{
            components: {
              ids: ["dispatch-server"],
              inherited_from: null,
              mode: "explicit",
              reason: null,
              unknown: [],
            },
            key: "CORE-4",
            project: "CORE",
            status: "todo",
            title: "Ship",
          }}
        />
      </>
    ),
  },
  {
    name: "IssueLabels, its chips and its picker open",
    node: () => (
      <IssueLabels
        disabled={false}
        externalLinks={[]}
        issueKey="CORE-1"
        labels={["api", "frontend"]}
        onSave={async () => undefined}
        project="CORE"
        saving={false}
      />
    ),
    settle: pressing("Edit labels"),
  },
  {
    name: "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one",
    node: () => (
      <>
        <RepoControl issueKey="CORE-1" project="CORE" repo="acme/api" resolvedRepo="acme/api" />
        <RepoControl issueKey="CORE-2" project="CORE" repo={null} resolvedRepo="acme/web" />
        <RepoControl inRow issueKey="CORE-3" project="CORE" repo={null} resolvedRepo={null} />
        <RepoControl
          inRow
          issueKey="CORE-4"
          project="CORE"
          repo="acme/app"
          resolvedRepo="acme/app"
        />
        <RepoControl inRow issueKey="CORE-5" project="CORE" repo={null} resolvedRepo="acme/site" />
      </>
    ),
  },
  {
    name: "RouteReach, each marker",
    node: () => routeMarkers(),
  },
  {
    name: "SubscribedAgents, one removable and one subscribed more widely",
    node: () => (
      <SubscribedAgents
        onUnsubscribe={() => undefined}
        ownerLabel="CORE-1"
        subscribers={[
          subscriber(LIVE_SESSION, "Implementer", true),
          subscriber(STALLED_SESSION, "Reviewer", false),
        ]}
      />
    ),
  },
];

function routeMarkers(nobody = "role:architect", unresponsive = "role:reviewer"): ReactNode {
  return (
    <>
      <RouteReachUnknownMarker testId="route-unknown" />
      <UnreachableRouteMarker
        issue={{
          route: nobody,
          route_holder: null,
          route_status: "no_holder",
          route_status_reason: null,
        }}
        showRoute
        testId="route-nobody"
      />
      <UnreachableRouteMarker
        issue={{
          route: `session:${GONE_SESSION}`,
          route_holder: null,
          route_status: "no_holder",
          route_status_reason: null,
        }}
        showRoute
        testId="route-not-running"
      />
      <UnresponsiveRouteMarker
        issue={{
          route: unresponsive,
          route_holder: STALLED_SESSION,
          route_status: "holder_unresponsive",
          route_status_reason: null,
        }}
        showRoute
      />
    </>
  );
}

const HEARD_AT = "2026-09-24T05:50:00Z";
const FREED_AT = "2026-09-24T06:20:00Z";
const FREE_FROM = "2099-09-24T06:00:00Z";

function localTime(iso: string): string {
  return new Date(iso).toLocaleString();
}

function shortTime(iso: string): string {
  return new Date(iso).toLocaleString(undefined, { dateStyle: "short", timeStyle: "short" });
}

const UNNAMED_SESSION = "session:session-…";

const THROUGH_AGENT: Actor = { act: { session: LIVE_SESSION }, id: "alice", kind: "user" };

const pinWithTitle: Mount = {
  name: "PinButton, with a tooltip shorter than its name",
  node: () => (
    <PinButton
      label="Pin CORE-1, Ship the new issue page"
      onClick={() => undefined}
      pinned={false}
      title="Pin CORE-1"
    />
  ),
};

const personAsksForApproval: Mount = {
  name: "AskCard, an approval a person asked for, with Request changes picked",
  node: () => {
    const ask: Ask = { ...openApprovalAsk(), author: { id: "alice", kind: "user" } };
    return (
      <AskCard ask={ask} getAskThread={async () => threadOf(ask)} initialThread={threadOf(ask)} />
    );
  },
  outside: askCardChildren,
  settle: async (view, user) => {
    await settleReads();
    await user.click(within(view.container).getByRole("radio", { name: "Request changes" }));
    await settleReads();
  },
};

const agentsAtHeartbeat: Mount = {
  name: "AgentName, each state, a session nothing names, and an unresponsive note at a fixed heartbeat",
  node: () => (
    <>
      <AgentName actor={{ id: LIVE_SESSION, kind: "session" }} />
      <AgentName actor={{ id: STALLED_SESSION, kind: "session" }} inline />
      <AgentName sessionId={GONE_SESSION} storedTitle="Old planner" />
      <AgentName sessionId={GONE_SESSION} storedTitle={undefined} />
      <AgentName
        actor={{ id: LIVE_SESSION, kind: "session" }}
        control={(name) => <button type="button">{name}</button>}
        kind="control"
      />
      <AgentUnresponsiveNote lastSeen={Date.parse(HEARD_AT)} state="unresponsive" />
    </>
  ),
  settle: async (view) => {
    await waitFor(() =>
      expect(view.container.querySelector(`[data-agent-state="unresponsive"]`)).not.toBeNull()
    );
  },
};

const agentsAsAuthors: Mount = {
  name: "AgentName as an author: a person, a person acting through an agent, an agent nothing names",
  node: () => (
    <>
      <AgentName actor={{ id: "alice", kind: "user" }} />
      <AgentName actor={THROUGH_AGENT} author />
      <AgentName actor={{ id: GONE_SESSION, kind: "session" }} author />
    </>
  ),
  settle: async (view) => {
    await waitFor(() =>
      expect(view.container.querySelector(`[data-agent-state="not-running"]`)).not.toBeNull()
    );
  },
};

const claimsAtFixedInstants: Mount = {
  name: "ClaimChip, held, lapsed, unresponsive and free to take, at fixed instants",
  node: () => (
    <>
      <ClaimChip claim={{ actor: { id: LIVE_SESSION, kind: "session" }, at: CLAIMED_AT }} />
      <ClaimChip claim={{ actor: { id: GONE_SESSION, kind: "session" }, at: CLAIMED_AT }} />
      <ClaimChip
        claim={{ actor: { id: STALLED_SESSION, kind: "session" }, at: CLAIMED_AT }}
        liveness={{ holder_state: "unresponsive", last_seen: HEARD_AT, takeable_at: FREE_FROM }}
      />
      <ClaimChip
        claim={{ actor: { id: STALLED_SESSION, kind: "session" }, at: CLAIMED_AT }}
        liveness={{ holder_state: "unresponsive", last_seen: HEARD_AT, takeable_at: FREED_AT }}
      />
    </>
  ),
  settle: async (view) => {
    await within(view.container).findByTestId("issue-claim-lapsed");
    await settleReads();
  },
};

const githubUnread: Mount = {
  name: "GitHubLink, an issue whose read is still out and a pull request Dispatch holds no token for",
  node: () => {
    const unread = "https://github.com/owner/repository/issues/8";
    stubs.githubRest.mockImplementation((path) => {
      if (path === "repos/owner/repository/issues/8") {
        return heldRead(["github-link", unread], new Promise<Response>(() => undefined));
      }
      if (path === "repos/acme/private/pulls/9") {
        return Promise.reject(
          new ApiError(404, { code: "GITHUB_APP_NOT_INSTALLED", error: "no installation" })
        );
      }
      return Promise.reject(new Error(`no GitHub answer for ${path}`));
    });
    return (
      <>
        <GitHubLink link={{ url: unread }} />
        <GitHubLink link={{ url: "https://github.com/acme/private/pull/9" }} />
      </>
    );
  },
};

const PRIORITIES_AT_CAP = Array.from(
  { length: MAX_ISSUE_ADVANCES },
  (_, index) => `priority-${index + 1}`
);

const priorityLineAtCap: Mount = {
  name: "IssuePriorityLine, at the cap, with its priorities unread",
  node: () => {
    stubs.listPriorities.mockRejectedValue(new Error("the priorities read failed"));
    return (
      <IssuePriorityLine
        disabled={false}
        issue={{
          advances: PRIORITIES_AT_CAP.map((id) => ({ id, inherited: false })),
          advances_revision: 1,
          key: "CORE-1",
        }}
      />
    );
  },
  settle: async (view, user) => {
    await within(view.container).findByRole("alert");
    const more = within(view.container).queryByRole("button", { name: /^\+10, show all/ });
    if (more !== null) await user.click(more);
  },
};

const priorityLineLoading: Mount = {
  name: "IssuePriorityLine, adding while its priorities are still read",
  node: () => {
    stubs.listPriorities.mockReturnValue(new Promise<Priorities>(() => undefined));
    return (
      <IssuePriorityLine
        disabled={false}
        issue={{ advances: [], advances_revision: 1, key: "CORE-1" }}
      />
    );
  },
  settle: async (view, user) => {
    await user.click(
      within(view.container).getByRole("button", { name: CONTROL_LABELS.edit_priorities })
    );
    await within(view.baseElement).findByText(ANSWER_LINES.loading_priorities);
  },
};

const repoNothingResolved: Mount = {
  name: "RepoControl, nothing resolved in a project with a default repository",
  node: () => {
    stubs.listProjects.mockResolvedValue([
      {
        created_at: "2026-10-01T00:00:00Z",
        default_repo: "acme/api",
        gated_steps: [],
        key: "CORE",
        name: "Core",
        open_asks: 0,
        proven_sessions: false,
      },
    ]);
    return <RepoControl issueKey="CORE-5" project="CORE" repo={null} resolvedRepo={null} />;
  },
  settle: async (view) => {
    await within(view.container).findByLabelText("Repository of CORE-5");
  },
};

const labelsEmptyAndSaving: Mount = {
  name: "IssueLabels, with no labels, and saving",
  node: () => (
    <>
      <IssueLabels
        disabled={false}
        externalLinks={[]}
        issueKey="CORE-1"
        labels={[]}
        onSave={async () => undefined}
        project="CORE"
        saving={false}
      />
      <IssueLabels
        disabled={false}
        externalLinks={[]}
        labels={["api"]}
        onSave={async () => undefined}
        project="CORE"
        saving
      />
    </>
  ),
};

const componentsWithPicker: Mount = {
  name: "IssueComponentsLine, with its picker, on an explicit set and on none attached",
  node: () => {
    stubs.listProjectArchitectureSources.mockResolvedValue([
      {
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
      },
    ]);
    return (
      <>
        <IssueComponentsLine
          issue={{
            components: {
              ids: ["dispatch-server"],
              inherited_from: null,
              mode: "explicit",
              reason: null,
              unknown: [],
            },
            key: "CORE-1",
            project: "CORE",
            status: "todo",
            title: "Ship",
          }}
        />
        <IssueComponentsLine
          issue={{
            components: {
              ids: [],
              inherited_from: null,
              mode: "inherit",
              reason: null,
              unknown: [],
            },
            key: "CORE-2",
            project: "CORE",
            status: "todo",
            title: "Ship",
          }}
        />
      </>
    );
  },
  settle: async (view) => {
    const names = [
      "Edit components of CORE-2",
      `${CONTROL_LABELS.components_set} ${CONTROL_LABELS.control_name_of} CORE-2`,
    ];
    await within(view.container).findByRole("button", { name: (name) => names.includes(name) });
  },
};

const componentPickerSaving: Mount = {
  name: "ComponentPicker, saving",
  node: () => {
    const components = architecture.components;
    if (components === null) throw new Error("the fixture has no components to offer");
    return (
      <ComponentPicker
        components={components}
        onSave={() => undefined}
        saving
        selected={[]}
        triggerAriaLabel={componentsControlName("CORE-1", {
          components: { inherited_from: null, mode: "inherit" },
          saving: true,
          words: { ANSWER_LINES, CONTROL_LABELS },
        })}
      >
        Set components
      </ComponentPicker>
    );
  },
};

const subscribersAtHeartbeat: Mount = {
  name: "SubscribedAgents, one removable and one subscribed more widely, seen at a fixed heartbeat",
  node: () => (
    <SubscribedAgents
      onUnsubscribe={() => undefined}
      ownerLabel="CORE-1"
      subscribers={[
        { ...subscriber(LIVE_SESSION, "Implementer", true), last_seen: Date.parse(HEARD_AT) },
        { ...subscriber(STALLED_SESSION, "Reviewer", false), last_seen: Date.parse(HEARD_AT) },
      ]}
    />
  ),
};

const EVERY_MOUNT: readonly Mount[] = [
  ...MOUNTS,
  pinWithTitle,
  personAsksForApproval,
  agentsAtHeartbeat,
  agentsAsAuthors,
  claimsAtFixedInstants,
  githubUnread,
  priorityLineAtCap,
  priorityLineLoading,
  repoNothingResolved,
  componentsWithPicker,
  componentPickerSaving,
  labelsEmptyAndSaving,
  subscribersAtHeartbeat,
];

const searchBoxes: Mount = {
  name: "SearchBox, empty and holding a query",
  node: () => (
    <>
      <SearchBox label="Empty search" onChange={() => undefined} value="" />
      <SearchBox label="Search holding a query" onChange={() => undefined} value="drift" />
    </>
  ),
};

const chips: Mount = {
  name: "Chip, at rest and selected",
  node: () => (
    <>
      <Chip onClick={() => undefined} selected={false} title="Mine">
        Mine
      </Chip>
      <Chip onClick={() => undefined} selected title="All">
        All
      </Chip>
    </>
  ),
  settle: () => Promise.resolve(),
};

const INSIDE_READS: readonly Mount[] = [...EVERY_MOUNT, searchBoxes, chips];

function mountNamed(name: string): Mount {
  const mount = MOUNTS.find((candidate) => candidate.name === name);
  if (mount === undefined) throw new Error(`no mount named ${name}`);
  return mount;
}

function titlesOf(elements: readonly Element[]): string[] {
  return elements.flatMap((element) => {
    const title = element.getAttribute("title");
    return title === null ? [] : [title];
  });
}

const RUNNING_READING = "Running";
const UNRESPONSIVE_READING =
  "Unresponsive · seen 3 minutes ago · it has missed its heartbeats without ending: it keeps its roles and claims, and messages are stored for it";
const CLAIM_EXPLAINS =
  "A claim marks who is implementing this issue, so two agents never take the same work.";
const VACANCY =
  ", so this issue's messages reach nobody at the moment. A session that is restarting or moving between boxes drops out of the listener for minutes and comes back under the same id, so this is a vacancy only when it is still true on a read ten minutes later; then staff the role, re-route it to a live holder, or clear the route and assign it.";

const MAIN_TITLES: ReadonlyMap<Mount, readonly string[]> = new Map([
  [
    mountNamed("CopyButton, copied and refused"),
    ["Copy session ID session-1", "Copy issue key CORE-1"],
  ],
  [mountNamed("MultiSelect, open with a pick, details and a refusal"), ["api", "docs"]],
  [mountNamed("MultiSelect, open with nothing to pick"), []],
  [mountNamed("Pill, LabelPill and StatusPill"), []],
  [
    mountNamed("PinButton, pinned, unpinned and quiet"),
    ["Unpin CORE-1", "Pin CORE-1", "Pin this turn"],
  ],
  [pinWithTitle, ["Pin CORE-1"]],
  [mountNamed("RefusableButton, primary refused and compact secondary"), ["Write a reason first."]],
  [
    mountNamed("ApprovalChip, each state, and the Request changes dialog"),
    ["Say what needs to change.", "Approved at version 3; the latest version is 5"],
  ],
  [
    mountNamed("ApprovalChip, the Reviews dialog"),
    [localTime("2026-09-10T00:00:00Z"), localTime("2026-09-11T00:00:00Z")],
  ],
  [
    mountNamed("ConnectionDot, each state and a pending notice"),
    [
      "connected",
      "Connecting to the document…",
      "The document could not load",
      "offline · 2 edits saved in this browser, not confirmed by Dispatch yet.",
    ],
  ],
  [mountNamed("ProofDocument, two open decisions and a block's references"), ["Should we ship?"]],
  [mountNamed("ProofDocument, a history that cannot load"), []],
  [
    mountNamed("AskCard, an open blocking question with its session's handles open"),
    [
      RUNNING_READING,
      "Implementer · session-live-0001",
      "Open live conversation with Implementer",
      localTime("2026-10-08T00:00:00Z"),
      "Copy reference dispatch://CORE-1/ask/ask-1",
      "Write something first.",
      "More actions",
      "Copy session ID session-live-0001",
      "Copy session title Implementer",
      "Copy tmux target legion:3",
    ],
  ],
  [
    mountNamed("AskCard, an open approval request, compact"),
    [
      RUNNING_READING,
      "Implementer · session-live-0001",
      "Open live conversation with Implementer",
      localTime("2026-10-08T00:00:00Z"),
      "Copy reference dispatch://CORE-1/ask/ask-2",
      "Write something first.",
      "More actions",
    ],
  ],
  [
    personAsksForApproval,
    [
      "alice",
      localTime("2026-10-08T00:00:00Z"),
      "Copy reference dispatch://CORE-1/ask/ask-2",
      "Add a reason to send Request changes",
      "More actions",
    ],
  ],
  [
    mountNamed("RewriteBadge, rewriting, rewritten, the original shown and failed"),
    [
      "Show the original wording (w)",
      "Show the rewrite (w)",
      `${REWRITE_FAILED_REASON} Try again (r)`,
    ],
  ],
  [mountNamed("AskHandOnPicker, the assignee first and the person asked now ticked"), []],
  [mountNamed("DefinePopover, a meaning with its links and the asking agent's answer"), []],
  [
    mountNamed("DefinePopover, words Dispatch gave no meaning for, and words it refused to define"),
    [],
  ],
  [
    mountNamed("IssuePriorityLine, its own priority and an inherited one"),
    [
      "Rocq and Lean speed work restarted",
      "Evals collecting data now, inherited from an issue above",
    ],
  ],
  [
    mountNamed("IssuePriorityLine, adding a priority"),
    ["#1 Evals collecting data now", "#2 Rocq and Lean speed work restarted"],
  ],
  [mountNamed("IssuePriorityLine, in a row of Details"), ["Rocq and Lean speed work restarted"]],
  [priorityLineAtCap, PRIORITIES_AT_CAP],
  [priorityLineLoading, []],
  [
    agentsAtHeartbeat,
    [
      RUNNING_READING,
      UNRESPONSIVE_READING,
      "Not running",
      GONE_SESSION,
      "Not running",
      RUNNING_READING,
      "Open live conversation with Implementer",
      `This session has missed its heartbeats since ${localTime(HEARD_AT)}. It has not ended: it keeps its roles and claims, and messages sent to it are stored until it answers.`,
      localTime(HEARD_AT),
    ],
  ],
  [agentsAsAuthors, [GONE_SESSION, "Not running"]],
  [
    mountNamed("AgentName and ClaimChip, with no registry read"),
    [
      LIVE_SESSION,
      "Running state unknown",
      `Claimed by ${UNNAMED_SESSION} · since ${localTime(CLAIMED_AT)}. ${CLAIM_EXPLAINS} Couldn't check whether that session is still running: Envoy listener unreachable.`,
      LIVE_SESSION,
      "Running state unknown",
      localTime(CLAIMED_AT),
    ],
  ],
  [mountNamed("Timestamp, exact"), [localTime(CLAIMED_AT)]],
  [mountNamed("ApprovalSteps, Details' size with versions and reasons"), []],
  [mountNamed("ApprovalSteps, Details' size with versions and a step not requested"), []],
  [mountNamed("ApprovalSteps, the header's compact size"), []],
  [mountNamed("ApprovalSteps, the header's compact size with a step sent back"), []],
  [mountNamed("AssigneeControl, both variants, assigned and not"), []],
  [mountNamed("PriorityControl and PriorityEditor, both variants, set and not"), []],
  [
    claimsAtFixedInstants,
    [
      `Claimed by Implementer · since ${localTime(CLAIMED_AT)}. ${CLAIM_EXPLAINS}`,
      RUNNING_READING,
      localTime(CLAIMED_AT),
      `Claimed by ${UNNAMED_SESSION} · since ${localTime(CLAIMED_AT)}. ${CLAIM_EXPLAINS} That session is no longer running, so anyone may claim it.`,
      GONE_SESSION,
      "Not running",
      localTime(CLAIMED_AT),
      `Claimed by Reviewer · since ${localTime(CLAIMED_AT)}. ${CLAIM_EXPLAINS} That session has missed its heartbeats without ending, last seen ${localTime(HEARD_AT)}. It keeps this issue until ${localTime(FREE_FROM)}, when another agent may take it.`,
      UNRESPONSIVE_READING,
      localTime(CLAIMED_AT),
      localTime(HEARD_AT),
      localTime(FREE_FROM),
      `Claimed by Reviewer · since ${localTime(CLAIMED_AT)}. ${CLAIM_EXPLAINS} That session has missed its heartbeats without ending, last seen ${localTime(HEARD_AT)}. It kept this issue until ${localTime(FREED_AT)}, so another agent may take it now. It has not ended, and may yet answer.`,
      UNRESPONSIVE_READING,
      localTime(CLAIMED_AT),
      localTime(HEARD_AT),
    ],
  ],
  [
    mountNamed("GitHubLink, a pull request, a plain link and an unsafe one"),
    [
      "owner/repository#7: Ship it",
      "https://example.com/notes",
      "Unsafe external link, not opened: javascript:alert(1)",
    ],
  ],
  [
    githubUnread,
    [
      "https://github.com/owner/repository/issues/8",
      "GitHub details are unavailable for this repository.",
    ],
  ],
  [
    mountNamed("IssueComponentsLine, an explicit set, inherited, none and not attached"),
    ["old-queue is no longer in the project's architecture model"],
  ],
  [mountNamed("IssueLabels, its chips and its picker open"), ["api", "frontend"]],
  [labelsEmptyAndSaving, []],
  [
    mountNamed(
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one"
    ),
    [
      "acme/api",
      "acme/api",
      "Inherited or the project's default",
      "acme/web, inherited or the project's default",
      "",
      "acme/app",
      "acme/app",
      "Inherited or the project's default",
      "acme/site, inherited or the project's default",
    ],
  ],
  [repoNothingResolved, [""]],
  [componentsWithPicker, []],
  [componentPickerSaving, []],
  [
    mountNamed("RouteReach, each marker"),
    [
      "The Envoy listener did not answer, so Dispatch cannot tell whether anyone receives this route.",
      `No running session holds role:architect right now${VACANCY}`,
      `${UNNAMED_SESSION} is not running right now${VACANCY}`,
      GONE_SESSION,
      "Not running",
      "Reviewer has missed its heartbeats without ending, so it still holds this route: what is sent to this issue is stored for it and waits until it answers. Nothing has to be done about it unless it stays this way - a session past the listener's gone horizon leaves the role unheld, and the route then reads as reaching nobody.",
    ],
  ],
  [
    subscribersAtHeartbeat,
    [
      LIVE_SESSION,
      RUNNING_READING,
      localTime(HEARD_AT),
      STALLED_SESSION,
      UNRESPONSIVE_READING,
      localTime(HEARD_AT),
      "Subscribed only via notifications.dispatch.>, which also covers other issues and documents — cannot unsubscribe just this one",
    ],
  ],
  [chips, ["Mine", "All"]],
]);

const MOVING_INSTANTS: readonly Mount[] = [
  mountNamed("AgentName, each state the registry reads and each shape"),
  mountNamed("ClaimChip, held, lapsed, unresponsive and in a row of Details"),
  mountNamed("SubscribedAgents, one removable and one subscribed more widely"),
];

async function readDrawn(
  mount: Mount,
  surface: Surface,
  read: (view: RenderResult, elements: readonly Element[]) => void
): Promise<void> {
  const { elements, view } = await drawMount(mount, surface);
  try {
    read(view, elements);
  } finally {
    undraw(view);
  }
}

function linkTo(root: HTMLElement, href: string): HTMLAnchorElement {
  const link = root.querySelector<HTMLAnchorElement>(`a[href="${href}"]`);
  if (link === null) throw new Error(`no link to ${href}`);
  return link;
}

function childTexts(element: Element): (string | null)[] {
  return [...element.children].map((child) => child.textContent);
}

function ageOf(iso: string): string | undefined {
  return relativeTimeLabel(new Date(iso), Date.now());
}

type Mark = "author-text" | "both" | "none" | "page-chrome";

function markOf(element: Element): Mark {
  const marked = element.closest(`[${PAGE_CHROME_ATTRIBUTE}], [${AUTHOR_TEXT_ATTRIBUTE}]`);
  if (marked === null) return "none";
  const chrome = marked.hasAttribute(PAGE_CHROME_ATTRIBUTE);
  const author = marked.hasAttribute(AUTHOR_TEXT_ATTRIBUTE);
  return chrome && author ? "both" : chrome ? "page-chrome" : "author-text";
}

function expectMarks(root: HTMLElement, words: readonly (readonly [string, Mark])[]): void {
  const marksOf = (text: string) => [
    ...new Set(within(root).queryAllByText(text, { ignore: "script, style, option" }).map(markOf)),
  ];
  expect(words.map(([text]) => [text, marksOf(text)])).toEqual(
    words.map(([text, mark]) => [text, [mark]])
  );
}

test("outside NoTooltips each shared control sets the title that main sets", async () => {
  for (const mount of [...EVERY_MOUNT, chips]) {
    if (MOVING_INSTANTS.includes(mount)) continue;
    const titles = MAIN_TITLES.get(mount);
    if (titles === undefined) throw new Error(`no titles of main recorded for ${mount.name}`);
    await readDrawn(mount, "outside", (_view, elements) => {
      expect({ mount: mount.name, titles: titlesOf(elements) }).toEqual({
        mount: mount.name,
        titles: [...titles],
      });
    });
  }
});

test("inside NoTooltips no shared control sets a title", async () => {
  const scope = (view: RenderResult) => within(view.baseElement);
  const named = new Map<Mount, (view: RenderResult) => readonly Element[]>([
    [
      mountNamed("ApprovalChip, each state, and the Request changes dialog"),
      (view) => [...view.container.querySelectorAll("button[aria-haspopup='dialog']")].slice(1, 2),
    ],
    [agentsAtHeartbeat, (view) => [scope(view).getByTestId("agent-unresponsive")]],
    [
      mountNamed("MultiSelect, open with a pick, details and a refusal"),
      (view) => scope(view).getAllByRole("option"),
    ],
    [
      mountNamed("AskCard, an open blocking question with its session's handles open"),
      (view) => [
        scope(view).getByRole("button", { expanded: true, name: /Implementer/ }),
        scope(view).getByRole("button", { name: "Ask back" }),
      ],
    ],
    [
      personAsksForApproval,
      (view) => [
        scope(view).getByText("alice"),
        scope(view).getByRole("button", { name: "Answer" }),
      ],
    ],
    [
      mountNamed(
        "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one"
      ),
      (view) => [
        scope(view).getByRole("button", { name: `${CONTROL_LABELS.none}, Repository of CORE-3` }),
        scope(view).getByRole("button", { name: "acme/app, Repository of CORE-4" }),
        scope(view).getByRole("button", { name: "acme/site, Repository of CORE-5" }),
      ],
    ],
    [
      searchBoxes,
      (view) => [
        scope(view).getByRole("searchbox", { name: "Empty search" }),
        scope(view).getByRole("searchbox", { name: "Search holding a query" }),
      ],
    ],
    [
      chips,
      (view) => [
        scope(view).getByRole("button", { name: "Mine", pressed: false }),
        scope(view).getByRole("button", { name: "All", pressed: true }),
      ],
    ],
  ]);
  const titled: string[] = [];
  const unread: string[] = [];
  for (const mount of INSIDE_READS) {
    await readDrawn(mount, "inside", (view, elements) => {
      for (const element of elements) {
        const title = element.getAttribute("title");
        if (title !== null) {
          titled.push(`${mount.name}: <${element.tagName.toLowerCase()}> title="${title}"`);
        }
      }
      const read = named.get(mount)?.(view);
      if (read?.length === 0) unread.push(`${mount.name}: nothing drawn`);
      for (const element of read ?? []) {
        if (!elements.includes(element)) unread.push(`${mount.name}: ${element.outerHTML}`);
      }
    });
  }
  expect(titled).toEqual([]);
  expect(unread).toEqual([]);
});

test("inside NoTooltips every shared control keeps an accessible name", async () => {
  const roles = ["button", "link", "img", "status"] as const;
  const unnamed: string[] = [];
  const read = new Map<string, number>(roles.map((role) => [role, 0]));
  for (const mount of EVERY_MOUNT) {
    await readDrawn(mount, "inside", (view, elements) => {
      const drawn = new Set(elements);
      const scope = within(view.baseElement);
      for (const role of roles) {
        const named = new Set(scope.queryAllByRole(role, { name: (name) => name.trim() !== "" }));
        for (const element of scope.queryAllByRole(role)) {
          if (!drawn.has(element)) continue;
          read.set(role, (read.get(role) ?? 0) + 1);
          if (!named.has(element)) unnamed.push(`${mount.name}: ${role} ${element.outerHTML}`);
        }
      }
    });
  }
  expect(unnamed).toEqual([]);
  expect([...read].filter(([, count]) => count === 0)).toEqual([]);
});

test("inside NoTooltips a fact that only a title held is drawn", async () => {
  const claimed = `${ageOf(CLAIMED_AT)} (${shortTime(CLAIMED_AT)})`;
  const heard = `${ageOf(HEARD_AT)} (${shortTime(HEARD_AT)})`;

  const timestamps: Mount = {
    name: "Timestamp, exact and not",
    node: () => (
      <>
        <Timestamp at={CLAIMED_AT} exact />
        <Timestamp at={CLAIMED_AT} />
      </>
    ),
  };
  await readDrawn(timestamps, "inside", (view) => {
    const age = ageOf(CLAIMED_AT);
    if (age === undefined) throw new Error(`Timestamp says no age for ${CLAIMED_AT}`);
    expect([...view.container.querySelectorAll("time")].map((time) => time.textContent)).toEqual([
      claimed,
      age,
    ]);
  });

  await readDrawn(agentsAtHeartbeat, "inside", (view) => {
    const scope = within(view.container);
    expect(scope.getAllByRole("img").map((mark) => mark.getAttribute("aria-label"))).toEqual([
      RUNNING_READING,
      UNRESPONSIVE_READING,
      "Not running",
      "Not running",
      RUNNING_READING,
    ]);
    expect(scope.getAllByRole("img", { name: RUNNING_READING })).toHaveLength(2);
  });

  await readDrawn(
    mountNamed("ConnectionDot, each state and a pending notice"),
    "inside",
    (view) => {
      expect(
        within(view.container)
          .getAllByRole("status")
          .map((dot) => dot.getAttribute("aria-label"))
      ).toEqual([
        "connected",
        "Connecting to the document…",
        "The document could not load",
        "offline · 2 edits saved in this browser, not confirmed by Dispatch yet.",
      ]);
    }
  );

  await readDrawn(claimsAtFixedInstants, "inside", (view) => {
    const scope = within(view.container);
    const [held, lapsed, unresponsive, free] = scope.getAllByTestId("issue-claim");
    const times = (chip: HTMLElement | undefined) =>
      [...(chip?.querySelectorAll("time") ?? [])].map((time) => time.textContent);
    expect(times(held)).toEqual([claimed]);
    expect(times(lapsed)).toEqual([claimed]);
    expect(times(unresponsive)).toEqual([claimed, heard, shortTime(FREE_FROM)]);
    expect(times(free)).toEqual([claimed, heard]);
    expect(unresponsive?.querySelector("[data-testid='issue-claim-takeable']")?.textContent).toBe(
      `, ${CONTROL_LABELS.takeable} ${shortTime(FREE_FROM)}`
    );
    expect(free?.querySelector("[data-testid='issue-claim-takeable']")?.textContent).toBe(
      `, ${CONTROL_LABELS.takeable_now}`
    );
    expect(scope.queryAllByTestId("issue-claim-unchecked")).toHaveLength(0);
  });
  await readDrawn(
    mountNamed("AgentName and ClaimChip, with no registry read"),
    "inside",
    (view) => {
      const unchecked = within(view.container).getByTestId("issue-claim-unchecked");
      expect([unchecked.previousElementSibling?.textContent, unchecked.textContent]).toEqual([
        "·",
        CONTROL_LABELS.unchecked,
      ]);
    }
  );

  await readDrawn(
    mountNamed("GitHubLink, a pull request, a plain link and an unsafe one"),
    "inside",
    (view) => {
      const root = view.container;
      const pullRequest = linkTo(root, "https://github.com/owner/repository/pull/7");
      expect(childTexts(pullRequest)).toEqual([
        "owner/repository#7",
        "Ship it",
        "open",
        `${CONTROL_LABELS.github_checks}: success`,
      ]);
      const title = classOf(within(pullRequest).getByText("Ship it"));
      expect(title).toContain("[overflow-wrap:anywhere]");
      expect(title).not.toContain("truncate");
      expect(title).not.toContain("max-w-[18ch]");
      const plain = linkTo(root, "https://example.com/notes");
      expect(plain.textContent).toBe("https://example.com/notes");
      const unsafeAddress = within(root).getByText("javascript:alert(1)");
      const unsafe = unsafeAddress.parentElement;
      expect(unsafe === null ? [] : childTexts(unsafe)).toEqual([
        "javascript:alert(1)",
        `(${CONTROL_LABELS.external_link_unsafe})`,
      ]);
      const wrapsWhole = (address: Element, box: Element) => {
        expect(classOf(address)).toContain("[overflow-wrap:anywhere]");
        const cut = [box, ...box.querySelectorAll("*")].filter((element) =>
          classOf(element).some((token) => token === "truncate" || token === "max-w-[18ch]")
        );
        expect(cut.map((element) => element.outerHTML)).toEqual([]);
      };
      wrapsWhole(plain, plain);
      wrapsWhole(unsafeAddress, unsafe ?? unsafeAddress);
    }
  );
  await readDrawn(githubUnread, "inside", (view) => {
    const root = view.container;
    expect(linkTo(root, "https://github.com/owner/repository/issues/8").textContent).toBe(
      "https://github.com/owner/repository/issues/8"
    );
    expect(childTexts(linkTo(root, "https://github.com/acme/private/pull/9"))).toEqual([
      "acme/private#9",
      STATE_LINES.github_unreadable,
    ]);
  });

  await readDrawn(
    mountNamed(
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one"
    ),
    "inside",
    (view) => {
      const scope = within(view.container);
      const drawn = scope.getAllByText(CONTROL_LABELS.repository_inherited);
      expect(drawn).toHaveLength(2);
      expect(
        drawn[0]?.parentElement?.contains(
          scope.getByRole("combobox", { name: "Repository of CORE-2" })
        )
      ).toBe(true);
      expect(
        drawn[1]?.parentElement?.contains(
          scope.getByRole("button", { name: "acme/site, Repository of CORE-5" })
        )
      ).toBe(true);
    }
  );

  await readDrawn(subscribersAtHeartbeat, "inside", (view) => {
    const scope = within(view.container);
    const [removable, wider] = scope.getAllByRole("listitem");
    expect(removable?.textContent).not.toContain(STATE_LINES.subscription_wider);
    expect(wider?.textContent).toContain(STATE_LINES.subscription_wider);
    expect(scope.queryAllByText(/\bvia\b|notifications\.dispatch/)).toHaveLength(0);
  });

  await readDrawn(
    mountNamed("RewriteBadge, rewriting, rewritten, the original shown and failed"),
    "inside",
    (view) => {
      const scope = within(view.container);
      for (const [name, description] of [
        ["Rewritten", "Show the original wording (w)"],
        ["Original", "Show the rewrite (w)"],
        ["Rewrite failed", `${REWRITE_FAILED_REASON} Try again (r)`],
      ] as const) {
        expect(scope.getByRole("button", { description, name })).toBeTruthy();
      }
    }
  );

  await readDrawn(
    mountNamed("DefinePopover, words Dispatch gave no meaning for, and words it refused to define"),
    "inside",
    (view) => {
      const scope = within(view.baseElement);
      for (const [words, reason] of [
        ["stage", DEFINE_FAILURE],
        ["freeze", DEFINE_REFUSAL],
      ] as const) {
        const popover = scope.getByRole("dialog", { name: `What “${words}” means` });
        expect(within(popover).getByText(reason)).toBeTruthy();
      }
    }
  );
});

test("inside NoTooltips the repository's clear control is described by what its title said, and a refusal is the page's failed red", async () => {
  const user = userEvent.setup();
  const clearExplains = "Clear it, and the issue inherits a repository again";
  const view = draw(
    <>
      <RepoControl issueKey="CORE-1" project="CORE" repo="acme/api" resolvedRepo="acme/api" />
      <RepoControl issueKey="CORE-2" project="CORE" repo={null} resolvedRepo="acme/web" />
    </>,
    "inside"
  );
  try {
    const scope = within(view.container);
    const clear = scope.getByRole("button", { name: "Clear the repository of CORE-1" });
    const description = document.getElementById(clear.getAttribute("aria-describedby") ?? "");
    expect(clear.getAttribute("title")).toBeNull();
    expect(
      scope.getByRole("button", {
        description: clearExplains,
        name: "Clear the repository of CORE-1",
      })
    ).toBe(clear);
    expect(description?.hasAttribute(PAGE_CHROME_ATTRIBUTE)).toBe(true);

    await user.type(scope.getByRole("combobox", { name: "Repository of CORE-2" }), "nope{Enter}");
    const refusal = scope.getByRole("alert");
    expect(refusal.textContent).toBe("Write the repository as owner/name.");
    expect(classOf(refusal)).toEqual(expect.arrayContaining(tokens(classes.pageFailedText)));
    expect(
      classOf(refusal).filter((token) => tokens(shellClasses.dangerText).includes(token))
    ).toEqual([]);
    expect(refusal.hasAttribute(PAGE_CHROME_ATTRIBUTE)).toBe(true);
  } finally {
    undraw(view);
  }
});

test("inside NoTooltips the words come from the page's word list and carry their marks", async () => {
  await readDrawn(
    mountNamed("ApprovalChip, each state, and the Request changes dialog"),
    "inside",
    (view) => {
      const chips = [...view.container.querySelectorAll("button[aria-haspopup='dialog']")];
      expect(chips.map((chip) => chip.getAttribute("data-approval-artifact"))).toEqual([
        notes.id,
        notes.id,
        notes.id,
      ]);
      expect(chips[1]?.textContent).toBe(`Approved v3 · ${CONTROL_LABELS.approval_latest} v5`);
    }
  );

  await readDrawn(
    mountNamed("ApprovalSteps, Details' size with versions and reasons"),
    "inside",
    (view) => {
      const root = view.container;
      expect(
        [...root.querySelectorAll("[data-approval-artifact]")].map((chip) =>
          chip.getAttribute("data-approval-artifact")
        )
      ).toEqual([SPEC_ID, VERIFICATION_ID]);
      expectMarks(root, [
        ["Verification: requested changes on v3 ·", "page-chrome"],
        ["bob", "author-text"],
        ["The checks name no command.", "author-text"],
      ]);
      expect(
        root
          .querySelector("[data-approval-step-reason='criteria']")
          ?.hasAttribute(PAGE_CHROME_ATTRIBUTE)
      ).toBe(true);
      expectMarks(within(root).getByRole("link", { name: "spec.md, version 1" }), [
        ["spec.md,", "author-text"],
        [CONTROL_LABELS.version.toLowerCase(), "page-chrome"],
        ["1", "author-text"],
      ]);
    }
  );
  await readDrawn(
    mountNamed("ApprovalSteps, Details' size with versions and a step not requested"),
    "inside",
    (view) => {
      expectMarks(view.container, [[CONTROL_LABELS.not_requested, "page-chrome"]]);
    }
  );
  await readDrawn(mountNamed("ApprovalSteps, the header's compact size"), "inside", (view) => {
    expectMarks(view.container, [[CONTROL_LABELS.not_requested, "page-chrome"]]);
  });

  await readDrawn(agentsAsAuthors, "inside", (view) => {
    const root = view.container;
    expectMarks(root, [
      ["alice", "author-text"],
      [`, acting through ${AUTHOR_KIND_WORDS.agent}`, "page-chrome"],
      [CONTROL_LABELS.unnamed_author, "page-chrome"],
    ]);
    expect(
      within(root).getByText(CONTROL_LABELS.unnamed_author).closest(`[${AUTHOR_TEXT_ATTRIBUTE}]`)
    ).toBeNull();
  });
  await readDrawn(agentsAtHeartbeat, "inside", (view) => {
    expectMarks(view.container, [
      ["Implementer", "author-text"],
      ["Reviewer", "author-text"],
      ["Old planner", "author-text"],
      [CONTROL_LABELS.unnamed_author, "page-chrome"],
    ]);
  });

  await readDrawn(claimsAtFixedInstants, "inside", (view) => {
    expectMarks(view.container, [
      [PROPERTY_LABELS.claim, "page-chrome"],
      ["·", "page-chrome"],
      [CONTROL_LABELS.not_running, "page-chrome"],
      [CONTROL_LABELS.unresponsive, "page-chrome"],
      [CONTROL_LABELS.unresponsive_since, "page-chrome"],
      [`, ${CONTROL_LABELS.takeable}`, "page-chrome"],
      [`, ${CONTROL_LABELS.takeable_now}`, "page-chrome"],
      [shortTime(FREE_FROM), "author-text"],
      [`${ageOf(CLAIMED_AT)} (${shortTime(CLAIMED_AT)})`, "author-text"],
      ["Implementer", "author-text"],
      ["Reviewer", "author-text"],
    ]);
  });
  await readDrawn(
    mountNamed("AgentName and ClaimChip, with no registry read"),
    "inside",
    (view) => {
      expectMarks(view.container, [[CONTROL_LABELS.unchecked, "page-chrome"]]);
    }
  );

  await readDrawn(
    mountNamed("GitHubLink, a pull request, a plain link and an unsafe one"),
    "inside",
    (view) => {
      expectMarks(view.container, [
        ["owner/repository#7", "author-text"],
        ["Ship it", "author-text"],
        ["open", "author-text"],
        [`${CONTROL_LABELS.github_checks}:`, "page-chrome"],
        ["success", "author-text"],
        ["https://example.com/notes", "author-text"],
        ["javascript:alert(1)", "author-text"],
        [`(${CONTROL_LABELS.external_link_unsafe})`, "page-chrome"],
      ]);
    }
  );
  await readDrawn(githubUnread, "inside", (view) => {
    expectMarks(view.container, [
      ["https://github.com/owner/repository/issues/8", "author-text"],
      ["acme/private#9", "author-text"],
      [STATE_LINES.github_unreadable, "page-chrome"],
    ]);
  });

  await readDrawn(
    mountNamed("IssueComponentsLine, an explicit set, inherited, none and not attached"),
    "inside",
    (view) => {
      expectMarks(view.container, [
        [`${PROPERTY_LABELS.components}:`, "page-chrome"],
        [CONTROL_LABELS.components_inherited_from, "page-chrome"],
        ["CORE-9", "author-text"],
        ["dispatch-server", "author-text"],
        ["Dispatch server", "author-text"],
        [`${CONTROL_LABELS.components_retired}:`, "page-chrome"],
        ["old-queue", "author-text"],
        [`${CONTROL_LABELS.components_none} —`, "page-chrome"],
        ["A process change", "author-text"],
        [CONTROL_LABELS.components_not_attached, "page-chrome"],
      ]);
    }
  );
  await readDrawn(componentsWithPicker, "inside", (view) => {
    expectMarks(view.container, [
      ["+", "page-chrome"],
      [CONTROL_LABELS.components_set, "page-chrome"],
    ]);
  });
  await readDrawn(componentPickerSaving, "inside", (view) => {
    expectMarks(view.container, [[ANSWER_LINES.saving_components, "page-chrome"]]);
    expect(within(view.container).getByRole("button").textContent).toBe(
      ANSWER_LINES.saving_components
    );
  });

  await readDrawn(mountNamed("IssueLabels, its chips and its picker open"), "inside", (view) => {
    expectMarks(within(view.container).getByTestId("issue-labels"), [
      ["api", "author-text"],
      ["frontend", "author-text"],
      ["+", "page-chrome"],
    ]);
  });
  await readDrawn(labelsEmptyAndSaving, "inside", (view) => {
    expectMarks(view.container, [
      [CONTROL_LABELS.add_label, "page-chrome"],
      [ANSWER_LINES.saving_labels, "page-chrome"],
      ["api", "author-text"],
    ]);
    const named = [
      `${CONTROL_LABELS.add_label} ${CONTROL_LABELS.control_name_to} CORE-1`,
      withoutEllipsis(ANSWER_LINES.saving_labels),
    ].map((name) => within(view.container).getByRole("button", { name }));
    expect(named.map((control) => control.textContent)).toEqual([
      CONTROL_LABELS.add_label,
      ANSWER_LINES.saving_labels,
    ]);
    for (const control of named) {
      const drawn = withoutEllipsis((control.textContent ?? "").trim());
      expect({
        drawn,
        nameBeginsWithWords: control.getAttribute("aria-label")?.startsWith(drawn),
      }).toEqual({ drawn, nameBeginsWithWords: true });
    }
  });

  await readDrawn(
    mountNamed("IssuePriorityLine, its own priority and an inherited one"),
    "inside",
    (view) => {
      expectMarks(view.container, [
        [PROPERTY_LABELS.advances, "page-chrome"],
        ["#2 Rocq and Lean speed work restarted", "author-text"],
        ["#1 Evals collecting data now", "author-text"],
        [CONTROL_LABELS.advances_inherited, "page-chrome"],
        ["+", "page-chrome"],
      ]);
    }
  );
  await readDrawn(mountNamed("IssuePriorityLine, in a row of Details"), "inside", (view) => {
    expectMarks(view.container, [
      [CONTROL_LABELS.add_priority, "page-chrome"],
      ["#2 Rocq and Lean speed work restarted", "author-text"],
    ]);
    expect(within(view.container).queryAllByText(PROPERTY_LABELS.advances)).toHaveLength(0);
    const add = within(view.container).getByRole("button", {
      name: `${CONTROL_LABELS.add_priority} ${CONTROL_LABELS.control_name_to} CORE-2`,
    });
    expect(add.textContent).toBe(CONTROL_LABELS.add_priority);
  });
  await readDrawn(mountNamed("IssuePriorityLine, adding a priority"), "inside", (view) => {
    expectMarks(view.container, [["+", "page-chrome"]]);
    expect(
      within(view.baseElement).getByRole("combobox", { name: CONTROL_LABELS.priority_to_advance })
    ).toBeTruthy();
  });
  await readDrawn(priorityLineLoading, "inside", (view) => {
    expect(within(view.baseElement).getByText(ANSWER_LINES.loading_priorities)).toBeTruthy();
  });
  await readDrawn(priorityLineAtCap, "inside", (view) => {
    expectMarks(view.container, [
      [ANSWER_LINES.priorities_unreadable, "page-chrome"],
      ["priority-1", "author-text"],
    ]);
  });
  const notSaved: Mount = {
    name: "IssuePriorityLine, a save that failed with no answer of the server's",
    node: () => {
      answerIssuePatches().mockRejectedValue(new Error("the connection dropped"));
      return (
        <IssuePriorityLine
          disabled={false}
          issue={{
            advances: [{ id: "rocq-lean", inherited: false }],
            advances_revision: 1,
            key: "CORE-1",
          }}
        />
      );
    },
    settle: async (view, user) => {
      await within(view.container).findByRole("link", { name: /Rocq and Lean/ });
      await user.click(
        within(view.container).getByRole("button", { name: CONTROL_LABELS.edit_priorities })
      );
      await user.click(
        await within(view.baseElement).findByRole("option", { name: /Rocq and Lean/ })
      );
      await user.keyboard("{Escape}");
      await within(view.container).findByRole("alert");
    },
  };
  await readDrawn(notSaved, "inside", (view) => {
    const line = within(view.container).getByRole("alert");
    expect(line.textContent).toBe(ANSWER_LINES.priorities_not_saved);
    expect({
      authorText: line.hasAttribute(AUTHOR_TEXT_ATTRIBUTE),
      pageChrome: line.hasAttribute(PAGE_CHROME_ATTRIBUTE),
    }).toEqual({ authorText: false, pageChrome: true });
  });

  await readDrawn(
    mountNamed("AssigneeControl, both variants, assigned and not"),
    "inside",
    (view) => {
      expectMarks(view.container, [
        [CONTROL_LABELS.unassigned, "page-chrome"],
        ["alice@example.com", "author-text"],
      ]);
    }
  );
  await readDrawn(
    mountNamed("PriorityControl and PriorityEditor, both variants, set and not"),
    "inside",
    (view) => {
      expectMarks(view.container, [
        ["P0", "author-text"],
        ["P1", "author-text"],
        [PROPERTY_LABELS.priority, "page-chrome"],
      ]);
    }
  );

  await readDrawn(
    mountNamed(
      "RepoControl, its own repository and an inherited one, out of a row of Details and in one, and none in one"
    ),
    "inside",
    (view) => {
      expectMarks(view.container, [
        [`${PROPERTY_LABELS.repository}:`, "page-chrome"],
        ["acme/api", "author-text"],
        ["acme/web", "author-text"],
        ["acme/app", "author-text"],
        ["acme/site", "author-text"],
        [CONTROL_LABELS.repository_inherited, "page-chrome"],
        [`, ${CONTROL_LABELS.repository_inherited}`, "page-chrome"],
        [CONTROL_LABELS.none, "page-chrome"],
      ]);
    }
  );
  await readDrawn(repoNothingResolved, "inside", (view) => {
    expectMarks(view.container, [[CONTROL_LABELS.no_repository, "page-chrome"]]);
  });

  await readDrawn(subscribersAtHeartbeat, "inside", (view) => {
    expectMarks(view.container, [
      [STATE_LINES.subscription_wider, "page-chrome"],
      ["Implementer", "author-text"],
      ["Reviewer", "author-text"],
    ]);
  });

  await readDrawn(mountNamed("Timestamp, exact"), "inside", (view) => {
    expect(view.container.querySelector("time")?.hasAttribute(AUTHOR_TEXT_ATTRIBUTE)).toBe(true);
  });
  await readDrawn(
    mountNamed("ConnectionDot, each state and a pending notice"),
    "inside",
    (view) => {
      expectMarks(view.container, [
        ["connected", "author-text"],
        ["The document could not load", "author-text"],
        ["2 edits saved in this browser, not confirmed by Dispatch yet.", "author-text"],
      ]);
    }
  );
});

test("inside NoTooltips a stale chip draws its latest version", async () => {
  const stale: Mount = {
    name: "ApprovalChip, stale, in a list and in the header",
    node: () => (
      <>
        <ApprovalChip artifact={notesWith({ latest_version: 5, state: "stale", version: 3 })} />
        <ApprovalChip
          artifact={notesWith({ latest_version: 5, state: "stale", version: 3 })}
          size="compact"
          variant="header"
        />
      </>
    ),
  };
  const chips = (view: RenderResult) => [
    ...view.container.querySelectorAll("button[aria-haspopup='dialog']"),
  ];

  await readDrawn(stale, "inside", (view, elements) => {
    expect(chips(view).map((chip) => chip.textContent)).toEqual([
      "Approved v3 · latest v5",
      "Approved v3 · latest v5",
    ]);
    expect(titlesOf(elements)).toEqual([]);
  });

  await readDrawn(stale, "outside", (view) => {
    expect(chips(view).map((chip) => [chip.textContent, chip.getAttribute("title")])).toEqual([
      ["Approved v3 · changed since", "Approved at version 3; the latest version is 5"],
      ["Approved v3 · changed since", "Approved at version 3; the latest version is 5"],
    ]);
    expect(within(view.container).queryAllByText(/latest v5/)).toHaveLength(0);
  });
});

test("inside NoTooltips a session nothing names reads as An agent, never by its short id", async () => {
  const nameless = "0123456789abcdef";
  const actor: Actor = { id: nameless, kind: "session" };
  const control = (name: ReactNode) => <button type="button">{name}</button>;
  const forms: readonly (readonly [string, () => ReactNode])[] = [
    ["link, actor", () => <AgentName actor={actor} />],
    ["link, id", () => <AgentName sessionId={nameless} storedTitle={undefined} />],
    ["inline, actor", () => <AgentName actor={actor} inline />],
    ["inline, id", () => <AgentName inline sessionId={nameless} storedTitle={undefined} />],
    ["static, actor", () => <AgentName actor={actor} kind="static" />],
    ["static, id", () => <AgentName kind="static" sessionId={nameless} storedTitle={undefined} />],
    ["control, actor", () => <AgentName actor={actor} control={control} kind="control" />],
    [
      "control, id",
      () => (
        <AgentName control={control} kind="control" sessionId={nameless} storedTitle={undefined} />
      ),
    ],
  ];
  const eachForm: Mount = {
    name: "AgentName, a session nothing names, in each form",
    node: () =>
      forms.map(([name, form]) => (
        <div data-case={name} key={name}>
          {form()}
        </div>
      )),
    settle: async (view) => {
      await waitFor(() =>
        expect(view.container.querySelectorAll(`[data-agent-state="not-running"]`)).toHaveLength(
          forms.length
        )
      );
    },
  };
  const drawnNames = (root: HTMLElement) =>
    [...root.querySelectorAll("[data-case]")].map((drawn) => {
      const agent = drawn.querySelector("[data-agent-name]");
      return {
        form: drawn.getAttribute("data-case"),
        id: agent?.getAttribute("data-agent-name"),
        name: (drawn.querySelector("button") ?? drawn).textContent,
        title: agent?.getAttribute("title") ?? null,
      };
    });

  await readDrawn(eachForm, "inside", (view) => {
    const root = view.container;
    const word = CONTROL_LABELS.unnamed_author;
    expect(drawnNames(root)).toEqual(
      forms.map(([form]) => ({ form, id: nameless, name: word, title: null }))
    );
    expectMarks(root, [[word, "page-chrome"]]);
    expect(
      within(root)
        .getAllByText(word)
        .map((name) => name.closest(`[${AUTHOR_TEXT_ATTRIBUTE}]`) === null)
    ).toEqual(forms.map(() => true));
    expect(
      within(root).getAllByRole("link", { name: `Open live conversation with ${word}` })
    ).toHaveLength(2);
    expect(view.baseElement.innerHTML).not.toContain("session:");
  });

  await readDrawn(eachForm, "outside", (view) => {
    expect(drawnNames(view.container)).toEqual(
      forms.map(([form]) => ({ form, id: nameless, name: "session:01234567…", title: nameless }))
    );
  });

  const askedByNameless: Mount = {
    name: "AskCard, asked by a session nothing names, with its handles open",
    node: () => {
      const ask = openAsk({ author: actor });
      return (
        <AskCard ask={ask} getAskThread={async () => threadOf(ask)} initialThread={threadOf(ask)} />
      );
    },
    settle: async (view, user) => {
      await settleReads();
      await user.click(
        within(view.container).getByRole("button", {
          expanded: false,
          name: CONTROL_LABELS.unnamed_author,
        })
      );
      await within(view.baseElement).findByRole("button", { name: /Copy session ID/ });
    },
  };
  await readDrawn(askedByNameless, "inside", (view) => {
    const asker = view.container.querySelector(`[data-agent-name="${nameless}"]`);
    expect(asker?.querySelector("button")?.textContent).toBe(CONTROL_LABELS.unnamed_author);
    expect(
      within(view.baseElement).getByRole("button", { name: `Copy session ID ${nameless}` })
    ).toBeTruthy();
    expect(view.baseElement.innerHTML).not.toContain("session:");
  });
});
