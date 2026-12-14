import { afterEach, beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { graphNode } from "../../__tests__/graph-fixture";
import { details } from "../../__tests__/issue-picks";
import { pickNamed } from "../../__tests__/list-picks";
import {
  keptBeforeReload,
  keptWriteOf,
  reloadWith,
  signedInClient,
} from "../../__tests__/reloaded-write";
import {
  answerArtifactReviews,
  answerRoute,
  answerThreadReads,
} from "../../__tests__/send-answers";
import {
  ApiError,
  answerAskRequest,
  api,
  askHandOnRequest,
  askSnoozeRequest,
  createCommentRequest,
  inboxDismissRequest,
  type WriteRequest,
} from "../../api/client";
import { myRepliesOwnerQuery } from "../../api/queries";
import type {
  ArchitectureSource,
  Artifact,
  DecisionEntry,
  IssueDecisions,
  IssueSummary,
} from "../../api/types";
import { AskHandOn } from "../ask-body/AskHandOn";
import { Body, openAsk } from "../ask-body/ask-body-fixture";
import { ASK_ANSWER_FAILURE_WORDS } from "../ask-body/ask-body-words";
import { changeCommentInput } from "../decision-card/change-anchor";
import { ApprovalChip } from "../doc/ApprovalChip";
import { REQUEST_CHANGES_FAILED } from "../doc/doc-words";
import { DocumentRuntime } from "../doc/runtime";
import { DocumentPage } from "../document/DocumentPage";
import { AskRecipients } from "../inbox/AskRecipients";
import { AskThread, type AskThreadQuery } from "../inbox/AskThread";
import { answerAskInput } from "../inbox/answer-ask";
import { followers, subscriber } from "../inbox/ask-recipients-fixture";
import { SnoozeWrites } from "../inbox/ask-snooze-fixture";
import { seedInbox } from "../inbox/dismiss-fixture";
import { installInboxApiMocks, mockAskReads } from "../inbox/inbox-fixture";
import {
  inboxIssue,
  mockIssueReads,
  renderInbox,
  selectedIds,
  shortRow,
  widenToReadingPane,
} from "../inbox/inbox-page-fixture";
import { UNFOLLOW_FAILED } from "../inbox/inbox-words";
import { SnoozeControl } from "../inbox/SnoozeControl";
import { ThreadRowCard } from "../inbox/ThreadRowCard";
import { idlePriorityWrite, mockHeaderReads } from "../issue/header-fixture";
import { IssueHeader } from "../issue/IssueHeader";
import { stateForIssue } from "../issue/pins";
import { DecisionActions } from "../issue-page/DecisionActions";
import { IssueHeader as PageIssueHeader } from "../issue-page/IssueHeader";
import { useIssueHeaderWrites } from "../issue-page/useIssueHeaderWrites";
import { DecisionCard } from "../margin/DecisionCard";
import { MarginProvider } from "../margin/margin-context";
import { IssuesTable } from "../project/IssuesTable";
import { issuePageOf } from "../project/issue-page-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ArchitectureSourcesSection } from "../settings/ArchitectureSourcesSection";
import { KeymapProvider } from "../shell/KeymapProvider";
import { replyRow } from "../threads/replies-fixture";
import { PendingWritesIndicator } from "./PendingWritesIndicator";
import { plainWrite, writesOf } from "./write-store";

beforeAll(warmMarkdownRenderer);
installInboxApiMocks();

const restores: (() => void)[] = [];
const clients = new Set<QueryClient>();
afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
  for (const client of clients) {
    writesOf(client).clear();
    client.clear();
  }
  clients.clear();
});

const REASON = "Dispatch refused this change";
const refusal = () => new ApiError(422, { code: "CHANGE_INVALID", error: REASON });
const neverAnswers = (): Promise<never> => new Promise(() => {});

function client(): QueryClient {
  const queryClient = signedInClient();
  queryClient.setDefaultOptions({
    mutations: { retry: false },
    queries: { retry: false, staleTime: Infinity },
  });
  clients.add(queryClient);
  return queryClient;
}

function stub<K extends keyof typeof api>(name: K, value: Awaited<ReturnType<(typeof api)[K]>>) {
  const mock = spyOn(api, name).mockResolvedValue(value as never);
  restores.push(() => mock.mockRestore());
  return mock;
}

function mount(surface: ReactNode, queryClient = client(), address = "/") {
  render(
    <MemoryRouter initialEntries={[address]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <PendingWritesIndicator />
          <div data-testid="refusing-surface">{surface}</div>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return screen.getByTestId("refusing-surface");
}

interface RefusedSurface {
  surface: HTMLElement;
  message: string | RegExp;
  pending?: string | RegExp;
  inline?: true;
}
interface Member {
  member: string;
  refuse: () => Promise<RefusedSurface>;
}

async function takenUp(request: WriteRequest, subject: string, label: string, unsent = false) {
  const route = answerRoute<(...args: unknown[]) => Promise<never>>(
    request.method,
    request.path
  ).mockImplementation(neverAnswers);
  let record: { key: string; kept: Record<string, unknown> };
  if (unsent) {
    const before = client();
    const writes = writesOf(before);
    writes.holdFor("alice");
    void writes
      .run({ detail: null, kind: plainWrite, label, presentation: "indicator", request, subject })
      .catch(() => {});
    await waitFor(() => expect(writes.rows()).toHaveLength(1));
    const key = writes.rows()[0]?.key ?? "";
    record = { key, kept: keptWriteOf(key) };
    expect(record.kept.carried).toBeNull();
    writes.clear();
  } else {
    record = await keptBeforeReload({ label, request, subject });
  }
  const resumed = reloadWith(record.key, record.kept);
  resumed.client.setDefaultOptions({
    mutations: { retry: false },
    queries: { retry: false, staleTime: Infinity },
  });
  clients.add(resumed.client);
  expect(resumed.writes.rows()).toHaveLength(1);
  expect(resumed.writes.rows()[0]?.status).toBe("refused");
  return { ...resumed, route };
}

async function retry(
  surface: HTMLElement,
  route: Mock<(...args: unknown[]) => Promise<never>>
): Promise<void> {
  const button = await within(surface).findByRole("button", { name: "Retry" });
  route.mockRejectedValue(refusal());
  await userEvent.setup().click(button);
}

const document: Artifact = {
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: null,
  kind: "doc",
  name: "Design notes",
  primary: false,
  project: "CORE",
  ref_key: "CORE/design-notes",
  session_id: null,
  slug: "design-notes",
  versions: [
    {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-10T00:00:00Z",
      named: false,
      number: 1,
      summary: null,
    },
  ],
};
const decisionWords =
  ":::decision{#d-1}\nStore notices in a table.\n\nA table keeps them through a restart.\n:::\n";
const decision: DecisionEntry = {
  answer: null,
  answer_state: null,
  answered_at: null,
  answered_by: null,
  changed_at: "2026-10-02T00:00:00Z",
  changed_version: 2,
  decided_by: { id: "session-1", kind: "session" },
  declined: false,
  declined_note: null,
  document: {
    artifact_id: "artifact-1",
    block: "CORE-1/spec#d-1",
    block_id: "d-1",
    ref: "dispatch://CORE-1/spec",
  },
  from_ask: [],
  kept: null,
  kept_by: null,
  kept_text_sum: null,
  kind: "agent",
  multiple: null,
  node: { id: "CORE-1/spec#d-1", kind: "block" },
  options: null,
  question: null,
  readings: [],
  ref: "dispatch://CORE-1/spec#b-d-1",
  replaced: false,
  resolution: null,
  selected: null,
  shaped: [],
  text: decisionWords,
  text_tree: displayTree(decisionWords),
  text_sha256: "sum-d-1",
  uncertainty: null,
  uncertainty_reason: null,
  urgency: null,
  waiting_review: true,
};

function PageHeader(): ReactNode {
  const state = stateForIssue(undefined, details.key);
  const writes = useIssueHeaderWrites(details, state);
  return (
    <PageIssueHeader
      documentArtifact={undefined}
      isClosed={false}
      issue={details}
      onOpenField={() => {}}
      onOpenLabels={() => {}}
      priorityWrite={idlePriorityWrite}
      state={state}
      writes={writes}
    />
  );
}

function headerReads() {
  restores.push(mockHeaderReads());
  stub("listProjects", []);
  stub("getMyState", {});
  stub("getIssue", details);
  stub("listIssueAsks", []);
  for (const name of ["getIssueDecisions", "getIssueCoverage"] as const) {
    const read = spyOn(api, name).mockImplementation(neverAnswers);
    restores.push(() => read.mockRestore());
  }
}

function tableIssue(key: string, extra: Partial<IssueSummary> = {}): IssueSummary {
  return { ...details, key, title: `Work ${key}`, open_asks: 0, rank: key, ...extra };
}

async function inboxKept(kind: "answer" | "approval" | "hand-on") {
  restores.push(widenToReadingPane());
  const approval = kind === "approval";
  const ask = inboxIssue(
    "ask-a",
    "CORE-1",
    approval ? "Approve spec.md (version 4)?" : "Which approach?",
    approval
      ? {
          approval: {
            artifact_id: "artifact-1",
            documents: null,
            name: "spec.md",
            requested_version: 4,
            version: 4,
          },
          approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec" },
          kind: "approval",
        }
      : { options: [{ label: "Ship" }, { label: "Hold" }] }
  );
  const other = inboxIssue("ask-b", "CORE-2", "Which format?");
  const rows = [ask, other];
  stub("getInbox", rows);
  const askReads = mockAskReads(rows);
  restores.push(() => askReads.mockRestore());
  const issueReads = mockIssueReads();
  restores.push(() => issueReads.mockRestore());
  if (approval) {
    stub("getArtifact", {
      ...document,
      issue_key: "CORE-1",
      name: "spec.md",
      primary: true,
      slug: "spec",
      ref_key: "CORE-1/spec",
      approval: { carries_version: null, latest_version: 4, state: "awaiting" },
    });
    const version = spyOn(api, "getArtifactVersion").mockImplementation(neverAnswers);
    restores.push(() => version.mockRestore());
  }
  const kept = {
    answer: {
      label: "Answer to “Which approach?”",
      request: answerAskRequest(ask.id, answerAskInput(ask, ["Ship"], "")),
    },
    approval: {
      label: "Approval of spec.md",
      request: answerAskRequest(ask.id, answerAskInput(ask, ["Approve"], "")),
    },
    "hand-on": { label: "Ask handed to bob", request: askHandOnRequest(ask.id, "bob") },
  }[kind];
  const { client: queryClient, route } = await takenUp(
    kept.request,
    `${kind}:${ask.id}`,
    kept.label
  );
  renderInbox(`/?group=none&item=${ask.id}`, {
    beside: <PendingWritesIndicator />,
    client: queryClient,
  });
  await waitFor(() => expect(selectedIds()).toEqual([ask.id]));
  const pane = screen.getByTestId("inbox-pane");
  return { ask, other, rows, queryClient, route, pane };
}

const members: Member[] = [
  {
    member: "inbox-recipients",
    refuse: async () => {
      stub("listAgentStates", []);
      const remove = answerRoute<(...args: unknown[]) => Promise<never>>(
        "DELETE",
        "/api/v1/asks/*/followers/*"
      ).mockRejectedValue(refusal());
      const surface = mount(
        <AskRecipients
          askId="ask-1"
          claimant={null}
          followers={followers}
          owner={{ artifact_id: null, issue_key: "CORE-1" }}
          removeFollower={(ask, session, bounds) => api.removeAskFollower(ask, session, bounds)}
          route={null}
          routeHolder={null}
          routeStatus={null}
        />
      );
      const user = userEvent.setup();
      await user.click(
        (await within(surface).findAllByRole("button", { name: "Unfollow" }))[0] as HTMLElement
      );
      await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Confirm" }));
      expect(remove.mock.calls.length).toBe(1);
      return { surface, message: UNFOLLOW_FAILED };
    },
  },
  {
    member: "inbox-thread-read",
    refuse: async () => {
      const marked = answerThreadReads().mockRejectedValue(refusal());
      const queryClient = client();
      const row = replyRow("comment-1");
      queryClient.setQueryData(myRepliesOwnerQuery({ issue: "CORE-1" }).queryKey, {
        as_of: "2026-10-12T00:00:00Z",
        limit: 0,
        offset: 0,
        rows: [],
        total: 0,
      });
      stub("getIssue", details);
      stub("listComments", [
        {
          ...commentDeliveryFields(),
          anchor: null,
          ask_id: null,
          author: { id: "alice", kind: "user" },
          body: "Root",
          created_at: "2026-10-11T00:00:00Z",
          edited_at: null,
          id: "comment-1",
          issue_key: "CORE-1",
          reply_to: null,
          resolved: false,
          resolved_at: null,
          resolved_by: null,
          suggestion: null,
          turn: null,
        },
      ]);
      const surface = mount(<ThreadRowCard thread={row} />, queryClient);
      await userEvent.setup().click(within(surface).getByRole("button", { name: "Mark read" }));
      await waitFor(() => expect(marked).toHaveBeenCalledTimes(1));
      return { surface, message: REASON, pending: `Not saved: Thread marked read — ${REASON}` };
    },
  },
  {
    member: "spec-request-changes",
    refuse: async () => {
      const reviewed = answerArtifactReviews().mockRejectedValue(refusal());
      mount(
        <ApprovalChip
          artifact={{
            ...document,
            issue_key: "CORE-1",
            approval: { carries_version: null, latest_version: 3, state: "awaiting" },
          }}
          variant="header"
        />
      );
      const user = userEvent.setup();
      await user.click(screen.getByRole("button", { name: "Request changes" }));
      const surface = screen.getByRole("dialog", { name: "Request changes" });
      await user.click(within(surface).getByLabelText("Reason"));
      await user.paste("Needs another pass");
      await user.click(within(surface).getByRole("button", { name: "Request changes" }));
      await waitFor(() => expect(reviewed).toHaveBeenCalledTimes(1));
      return { surface, message: REQUEST_CHANGES_FAILED, inline: true };
    },
  },
  {
    member: "document-unsubscribe",
    refuse: async () => {
      stub("getProjectArtifact", document);
      stub("getArtifact", document);
      stub("getArtifactText", {
        markdown: "# Design notes",
        token: "sha256:design-notes",
        unsettled: false,
        version: 1,
      });
      stub("getArtifactBlocks", []);
      stub("listArtifactAsks", []);
      stub("getReferences", { edges: [], node: graphNode({ id: document.id, kind: "artifact" }) });
      stub("getArtifactSubscribers", [subscriber("0123456789abcdef", "Planner")]);
      stub("listAgents", []);
      const removed = spyOn(api, "unsubscribeArtifactSession").mockRejectedValue(refusal());
      restores.push(() => removed.mockRestore());
      const runtime = fakeDocumentRuntime({ text: "# Design notes" });
      const surface = mount(
        <DocumentRuntime.Provider value={runtime.runtime}>
          <MarginProvider>
            <DocumentPage />
          </MarginProvider>
        </DocumentRuntime.Provider>,
        client(),
        "/projects/CORE/documents/design-notes"
      );
      const user = userEvent.setup();
      const subscribers = await within(surface).findByRole("region", { name: "Subscribed agents" });
      await user.click(await within(subscribers).findByRole("button", { name: "Unsubscribe" }));
      await user.click(
        within(await screen.findByRole("dialog")).getByRole("button", { name: "Confirm" })
      );
      return { surface, message: "Could not unsubscribe this agent." };
    },
  },
  ...([false, true] as const).map(
    (page): Member => ({
      member: page ? "issue-page-pin" : "issue-pin",
      refuse: async () => {
        headerReads();
        const pin = spyOn(api, "putIssueState").mockRejectedValue(refusal());
        restores.push(() => pin.mockRestore());
        const surface = mount(
          <MarginProvider>
            {page ? (
              <PageHeader />
            ) : (
              <IssueHeader
                documentArtifact={undefined}
                isClosed={false}
                issue={details}
                priorityWrite={idlePriorityWrite}
                state={stateForIssue(undefined, details.key)}
              />
            )}
          </MarginProvider>
        );
        const user = userEvent.setup();
        if (page) await user.click(within(surface).getByRole("button", { name: "Issue actions" }));
        await user.click(screen.getByRole("button", { name: "Pin issue" }));
        return { surface, message: "Could not save pin status." };
      },
    })
  ),
  {
    member: "architecture-sources",
    refuse: async () => {
      const source: ArchitectureSource = {
        branch: "main",
        components: 0,
        created_at: "2026-09-10T00:00:00Z",
        created_by: { id: "alice", kind: "user" },
        enabled: true,
        last_commit: null,
        last_error: null,
        last_sync_at: null,
        project: "CORE",
        repo: "legion/arch",
      };
      stub("listArchitectureSources", [source]);
      stub("listProjects", []);
      const refresh = spyOn(api, "syncArchitectureSource").mockRejectedValue(refusal());
      restores.push(() => refresh.mockRestore());
      const surface = mount(<ArchitectureSourcesSection />);
      await userEvent.setup().click(
        await within(surface).findByRole("button", {
          name: "Refresh architecture source legion/arch for CORE",
        })
      );
      return { surface, message: /^Couldn't refresh .*Dispatch refused this change/ };
    },
  },
  {
    member: "issues-table",
    refuse: async () => {
      const rows = [
        tableIssue("CORE-1", { labels: ["epic"], title: "Source" }),
        tableIssue("CORE-2", { labels: ["epic"], title: "Target" }),
        tableIssue("CORE-3", { parent: "CORE-1" }),
      ];
      stub("listIssues", rows);
      const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) =>
        issuePageOf(rows, options)
      );
      restores.push(() => pages.mockRestore());
      stub("getMyState", {});
      stub("listAgentStates", []);
      const send = answerRoute<(...args: unknown[]) => Promise<never>>(
        "PATCH",
        "/api/v1/issues/*"
      ).mockRejectedValue(refusal());
      const height = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
      Object.defineProperty(HTMLElement.prototype, "clientHeight", {
        configurable: true,
        get() {
          return this.dataset.testid === "issues-table-scroll"
            ? 600
            : (height?.get?.call(this) ?? 0);
        },
      });
      restores.push(() => {
        if (height) Object.defineProperty(HTMLElement.prototype, "clientHeight", height);
        else Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
      });
      const surface = mount(
        <IssuesTable listing={{ project: "CORE" }} />,
        client(),
        "/projects/CORE/issues?group=epic"
      );
      const user = userEvent.setup();
      const source = (
        await within(surface).findByRole("link", { name: "CORE-1 · Source" })
      ).closest("tr");
      if (source === null) throw new Error("Source epic has no row");
      await user.click(within(source).getByRole("button", { name: "Epic actions ▾" }));
      await user.click(screen.getByRole("button", { name: pickNamed("Merge into another epic") }));
      await user.click(screen.getByRole("option", { name: "Target" }));
      await user.click(screen.getByRole("button", { name: "Merge…" }));
      await user.click(
        within(await screen.findByRole("dialog", { name: "Merge this epic?" })).getByRole(
          "button",
          { name: /^Merge$/ }
        )
      );
      await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
      return {
        surface,
        message: /CORE-3.*Dispatch refused this change/,
        pending: `Not saved: Update CORE-3 from the issues table — ${REASON}`,
      };
    },
  },
  {
    member: "inbox-reply-kept",
    refuse: async () => {
      const ask = openAsk({
        state: "answered",
        answer: { at: "2026-09-09T01:00:00Z", selected: [], text: "Done.", user: "alice" },
      });
      const { client: queryClient, route } = await takenUp(
        createCommentRequest("CORE-1", { ask_id: ask.id, body: "Thanks, shipping it." }),
        `reply:${ask.id}`,
        "Reply on “Which release path?”"
      );
      const thread = {
        data: {
          ask,
          answers: [],
          claimant: null,
          edits: [],
          followers: [],
          replies: [],
          route: null,
          route_holder: null,
          route_status: null,
          route_status_reason: null,
        },
      } as unknown as AskThreadQuery;
      const surface = mount(<AskThread ask={ask} order="oldest" thread={thread} />, queryClient);
      await retry(surface, route);
      return { surface, message: REASON };
    },
  },
  {
    member: "inbox-snooze-kept",
    refuse: async () => {
      const { client: queryClient, route } = await takenUp(
        askSnoozeRequest("ask-1", "2026-11-20T09:00:00Z"),
        "snooze:ask-1",
        "Ask snoozed"
      );
      const surface = mount(
        <SnoozeWrites>
          <SnoozeControl askId="ask-1" label="CORE-1" snoozedUntil={null} />
        </SnoozeWrites>,
        queryClient
      );
      await retry(surface, route);
      return { surface, message: REASON };
    },
  },
  {
    member: "inbox-dismiss-kept",
    refuse: async () => {
      const { client: queryClient, route } = await takenUp(
        inboxDismissRequest({
          seen_replies: { "reply:c1": { version: replyRow("c1").version } },
          threads: ["reply:c1"],
        }),
        "dismiss:inbox",
        "Threads dismissed"
      );
      const mocks: { mockRestore: () => void }[] = [];
      seedInbox(queryClient, [replyRow("c1"), replyRow("c9")], [], mocks);
      restores.push(() => {
        for (const mock of mocks) mock.mockRestore();
      });
      stub("getInbox", []);
      renderInbox("/", { beside: <PendingWritesIndicator />, client: queryClient });
      const surface = await waitFor(() => {
        const note = window.document.querySelector<HTMLElement>("[data-inbox-dismiss-kept]");
        if (note === null) throw new Error("Inbox has no kept dismissal note");
        return note;
      });
      await retry(surface, route);
      const refused = await waitFor(() => {
        const note = window.document.querySelector<HTMLElement>("[data-inbox-dismiss-kept]");
        expect(note).toHaveTextContent(REASON);
        return note as HTMLElement;
      });
      return { surface: refused, message: REASON };
    },
  },
  {
    member: "inbox-row-held",
    refuse: async () => {
      const { ask, other, rows, queryClient, route, pane } = await inboxKept("hand-on");
      const button = await within(pane).findByRole("button", { name: "Retry" });
      const response = Promise.withResolvers<never>();
      route.mockImplementation(() => response.promise);
      await userEvent.setup().click(button);
      await waitFor(() => expect(route).toHaveBeenCalledTimes(2));
      rows[0] = {
        ...ask,
        state: "answered",
        answer: { at: "2026-10-08T02:00:00Z", selected: ["Ship"], text: null, user: "bob" },
      };
      await act(async () => {
        await queryClient.invalidateQueries({ queryKey: ["ask-thread", ask.id] });
      });
      await waitFor(() => expect(within(pane).queryByRole("radio", { name: "Ship" })).toBeNull());
      await act(async () => response.reject(refusal()));
      await userEvent.setup().click(shortRow(other.id));
      await waitFor(() => expect(selectedIds()).toEqual([other.id]));
      return { surface: shortRow(ask.id), message: REASON };
    },
  },
  {
    member: "inbox-approve-kept",
    refuse: async () => {
      const { route, pane } = await inboxKept("approval");
      await retry(pane, route);
      return { surface: pane, message: REASON };
    },
  },
  {
    member: "ask-answer-kept (the answer under the Inbox's hold)",
    refuse: async () => {
      const { route, pane } = await inboxKept("answer");
      await retry(pane, route);
      return { surface: pane, message: ASK_ANSWER_FAILURE_WORDS.failed };
    },
  },
  {
    member: "ask-hand-on-kept",
    refuse: async () => {
      const ask = openAsk();
      const { client: queryClient, route } = await takenUp(
        askHandOnRequest(ask.id, "bob"),
        `hand-on:${ask.id}`,
        "Ask handed to bob"
      );
      stub("listUsers", [{ login: "alice" }, { login: "bob" }]);
      const surface = mount(<AskHandOn ask={ask} assignee={null} />, queryClient);
      await retry(surface, route);
      return { surface, message: REASON };
    },
  },
  {
    member: "ask-answer-kept",
    refuse: async () => {
      const ask = openAsk();
      const { client: queryClient, route } = await takenUp(
        createCommentRequest("CORE-1", { ask_id: ask.id, body: "Ship what, exactly?" }),
        `clarification:${ask.id}`,
        "Question back on “Which release path?”"
      );
      const surface = mount(<Body ask={ask} />, queryClient);
      await retry(surface, route);
      return { surface, message: REASON };
    },
  },
  ...([false, true] as const).map(
    (actions): Member => ({
      member: actions ? "decision-actions-kept" : "decision-change-kept",
      refuse: async () => {
        const request = createCommentRequest(
          "CORE-1",
          changeCommentInput("artifact-1", {
            anchor: { quote: "Store notices in a table." },
            body: "Keep one table.",
          })
        );
        const { client: queryClient, route } = await takenUp(
          request,
          `change:${decision.ref}`,
          "Change to Store notices in a table.",
          true
        );
        const read = { entries: [decision], decisions: [], links: [] } as unknown as IssueDecisions;
        queryClient.setQueryData(["decisions", "CORE-1"], read);
        stub("getIssueDecisions", read);
        const surface = mount(
          actions ? (
            <DecisionActions
              document={{ ...document, issue_key: "CORE-1", primary: true, slug: "spec" }}
              isClosed={false}
              nodeReference={decision.ref}
            />
          ) : (
            <DecisionCard
              isClosed={false}
              issueKey="CORE-1"
              item={{
                blockId: "p-plan",
                decision,
                documentId: "artifact-1",
                id: "decision:d-1",
                kind: "decision",
              }}
              onSelect={() => {}}
              selected={false}
              statementExcerpt={() => ({})}
            />
          ),
          queryClient
        );
        await retry(surface, route);
        return { surface, message: REASON };
      },
    })
  ),
];

test.each(members)(
  "$member: a refused write that Pending changes shows is spoken once, as its alert",
  async ({ refuse }: Member) => {
    try {
      const { surface, message, pending, inline } = await refuse();
      await within(surface).findByText(message);
      if (inline) {
        expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
        expect(screen.getAllByRole("alert")).toHaveLength(1);
        expect(surface).toContainElement(screen.getByRole("alert"));
        return;
      }
      const corner = await screen.findByTestId("pending-writes");
      const line = await within(corner).findByText(
        pending ?? new RegExp(`^Not saved: .* — ${REASON}$`)
      );
      expect(screen.getAllByRole("alert")).toHaveLength(1);
      expect(line).toHaveAttribute("role", "alert");
      expect(line).toHaveAttribute("data-sr", "sr-shell-pending-refused");
      expect(within(surface).queryByRole("alert")).toBeNull();
    } finally {
      cleanup();
    }
  }
);
