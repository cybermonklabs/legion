import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { signedInAsReader } from "../../__tests__/draft-matrix-fixture";
import { ApiError, api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { readState } from "../../api/page-error";
import { askThreadQuery, issueOpenAsksQuery, issueQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  CommentWithTrees,
  IssueAskRow,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
  MyRepliesResponse,
} from "../../api/types";
import { KEY } from "../decision-card/decision-fixture";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { DetailsFocusedNode } from "../issue-page/details-more";
import { FocusedNodeProvider, useFocusedNode } from "../issue-page/focused-node";
import { DETAILS_ATTRIBUTE } from "../issue-page/margin-slot";
import { AppProviders, stubReads } from "../issue-page/slots/stage-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { commentQuery } from "../refs/reference-target";
import DashboardTab from "./DashboardTab";
import asksOpenBody from "./fixtures/asks-open.json";
import changesBody from "./fixtures/changes.json";
import coverageBody from "./fixtures/coverage.json";
import decisionsBody from "./fixtures/decisions.json";
import issueBody from "./fixtures/issue.json";
import configuredFalse from "./fixtures/legion-issue/configured-false.json";
import myRepliesBody from "./fixtures/my-replies.json";

test.each([
  { full: true, page: "new" },
  { full: false, page: "today" },
] as const)(
  "on the $page issue page, the Dashboard view reads no issue beside the one the page holds",
  async ({ full, page }) => {
    const issue = issueDetails();
    const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
    const stubs = [
      ...stubReads(),
      getIssue,
      spyOn(api, "listHandoffs").mockResolvedValue([]),
      spyOn(api, "listMyReplies").mockResolvedValue({
        as_of: "2026-10-12T00:00:00Z",
        limit: 0,
        offset: 0,
        rows: [],
        total: 0,
      }),
    ];
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(issueQuery(KEY, full).queryKey, issue);
    client.setQueryData(legionIssueQuery(KEY).queryKey, {
      ...configuredFalse,
      issue: KEY,
      project: issue.project,
    });
    const view = render(
      <MemoryRouter>
        <AppProviders client={client}>
          <DashboardTab issueKey={KEY} page={page} />
        </AppProviders>
      </MemoryRouter>
    );
    try {
      expect((await view.findByTestId("dashboard-waiting-count")).textContent).toBe("0");
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(getIssue.mock.calls).toEqual([]);
    } finally {
      view.unmount();
      client.clear();
      for (const stub of stubs) stub.mockRestore();
    }
  }
);

const dashboardIssue = issueBody as unknown as IssueDetails;
const dashboardAsks = asksOpenBody as unknown as readonly IssueAskRow[];
const refused = new ApiError(403, { error: "Access refused" });

function FocusedAsk() {
  return (
    <>
      <output data-testid="focused-ask">{useFocusedNode()?.id}</output>
      <button {...{ [DETAILS_ATTRIBUTE]: "" }} type="button">
        Details control
      </button>
    </>
  );
}

test("a refused waiting approval clears the Dashboard card, count and focused Details source", async () => {
  const ask = dashboardAsks.find((row) => row.kind === "approval");
  if (ask === undefined) throw new Error("the Dashboard fixture has no approval request");
  const issue = { ...dashboardIssue, artifacts: [] };
  const asks = [ask];
  const stubs = stubReads();
  const listAsks = spyOn(api, "listIssueAsks").mockResolvedValue(asks);
  const getAsk = spyOn(api, "getAsk").mockRejectedValueOnce(refused);
  stubs.push(
    listAsks,
    getAsk,
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listMyReplies").mockResolvedValue({ ...myRepliesBody, rows: [] })
  );
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueQuery(issue.key, true).queryKey, issue);
  client.setQueryData(legionIssueQuery(issue.key).queryKey, {
    ...configuredFalse,
    issue: issue.key,
    project: issue.project,
  });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <FocusedNodeProvider>
          <DashboardTab issueKey={issue.key} page="new" />
          <FocusedAsk />
        </FocusedNodeProvider>
      </AppProviders>
    </MemoryRouter>
  );
  try {
    const card = await screen.findByTestId(`dashboard-item-approval-${ask.id}`);
    const control = card.querySelector("button");
    if (control === null) throw new Error("the approval card has no control");
    act(() => control.focus());
    act(() => screen.getByRole("button", { name: "Details control" }).focus());
    expect(screen.getByTestId("focused-ask").textContent).toBe(ask.id);
    expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("1");
    const listCalls = listAsks.mock.calls.length;
    const read = askThreadQuery(ask.id);
    await act(async () => {
      await expect(client.fetchQuery(read)).rejects.toBe(refused);
    });
    expect(readState(client, read.queryKey).kind).toBe("refused");
    await waitFor(() => {
      expect(card).not.toBeInTheDocument();
      expect(screen.queryByText(ask.question)).not.toBeInTheDocument();
      expect(screen.getByTestId("focused-ask").textContent).toBe("");
      expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("0");
    });
    expect(listAsks.mock.calls).toHaveLength(listCalls);
    expect(client.getQueryData<typeof asks>(issueOpenAsksQuery(issue.key).queryKey)).toEqual(asks);
  } finally {
    view.unmount();
    client.clear();
    for (const stub of stubs) stub.mockRestore();
  }
});

test.each([
  {
    name: "Dashboard keeps readable words in the approval and Details history while holding the answer",
    membership: "retained",
    question: "Approve Runbook (version 4) and Harbor Notes (version 7)? Check the rollback.",
    redacted: "Approve Runbook (version 4) and a document? Check the rollback.",
  },
  {
    name: "Dashboard Details hides a refused document removed from an approval request",
    membership: "removed",
    question: "Approve Runbook (version 4)? Check the rollback.",
    redacted: "Approve Runbook (version 4)? Check the rollback.",
  },
  {
    name: "Dashboard Details keeps readable history after an approval request adds a third document",
    membership: "extended",
    question:
      "Approve Runbook (version 4), Harbor Notes (version 7) and Field Guide (version 2)? Check the rollback.",
    redacted:
      "Approve Runbook (version 4), a document and Field Guide (version 2)? Check the rollback.",
  },
])("$name", async ({ membership, question, redacted }) => {
  await warmMarkdownRenderer();
  const captured = dashboardAsks.find((row) => row.kind === "approval");
  if (captured === undefined) throw new Error("The Dashboard fixture has no approval request.");
  const issue = { ...dashboardIssue, artifacts: [] };
  const lead = { artifact_id: "runbook", name: "Runbook", requested_version: 4, version: 4 };
  const retired = {
    id: "harbor-notes",
    issue_key: issue.key,
    name: "Harbor Notes",
    slug: "harbor-notes",
  };
  const removed = membership === "removed";
  const earlier = "Approve Runbook (version 3) and Harbor Notes (version 6)? Read the checklist.";
  const ask: IssueAskRow = {
    ...captured,
    approval: {
      ...lead,
      documents: [
        lead,
        ...(removed
          ? []
          : [
              {
                address: { issue_key: retired.issue_key, slug: retired.slug },
                artifact_id: retired.id,
                name: retired.name,
                requested_version: 7,
                version: 7,
              },
            ]),
        ...(membership === "extended"
          ? [{ artifact_id: "field-guide", name: "Field Guide", requested_version: 2, version: 2 }]
          : []),
      ],
    },
    edited_at: captured.created_at,
    question,
    question_tree: {
      type: "doc",
      content: [{ type: "paragraph", content: [{ type: "text", text: question }] }],
    },
  };
  const stubs = stubReads();
  const answer = spyOn(api, "answerAsk").mockResolvedValue({
    ...ask,
    answer: { at: captured.created_at, selected: ["Approve"], text: "", user: "alice" },
    state: "answered",
  });
  stubs.push(
    answer,
    spyOn(api, "getAsk").mockResolvedValue({
      answers: [],
      ask,
      claimant: null,
      edits: [
        {
          at: captured.created_at,
          edited_by: captured.author,
          previous: {
            multiple: false,
            options: [],
            question: earlier,
            question_tree: {
              type: "doc",
              content: [{ type: "paragraph", content: [{ type: "text", text: earlier }] }],
            },
            urgency: captured.urgency,
          },
        },
      ],
      followers: [],
      replies: [],
      route: null,
      route_holder: null,
      route_status: null,
      route_status_reason: null,
    }),
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "listIssueAsks").mockResolvedValue([ask]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listMyReplies").mockResolvedValue({ ...myRepliesBody, rows: [] })
  );
  const client = signedInAsReader(
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  client.setQueryData(issueQuery(issue.key, true).queryKey, issue);
  client.setQueryData(legionIssueQuery(issue.key).queryKey, {
    ...configuredFalse,
    issue: issue.key,
    project: issue.project,
  });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <FocusedNodeProvider>
          <DashboardTab issueKey={issue.key} page="new" />
          <aside {...{ [DETAILS_ATTRIBUTE]: "" }} aria-label="Approval Details">
            <DetailsFocusedNode issue={issue} state={undefined} />
            <button type="button">Details control</button>
          </aside>
        </FocusedNodeProvider>
      </AppProviders>
    </MemoryRouter>
  );
  const fresh = Promise.withResolvers<typeof retired>();
  const readStarted = Promise.withResolvers<void>();
  let recovery: Promise<typeof retired> | undefined;
  try {
    const user = userEvent.setup();
    const card = await screen.findByTestId(`dashboard-item-approval-${ask.id}`);
    const details = screen.getByRole("complementary", { name: "Approval Details" });
    const chooseApproval = async () => {
      const approve = within(card).getByRole("radio", { name: /^Approve/ });
      await user.click(approve);
      expect(approve).toBeChecked();
      return within(card).getByRole("button", { name: "Answer" });
    };
    const send = membership === "retained" ? await chooseApproval() : undefined;
    if (send !== undefined) expect(send).not.toHaveAttribute("aria-disabled", "true");
    const header = card.querySelector<HTMLButtonElement>(
      '[data-ask-header] button[aria-haspopup="dialog"]'
    );
    if (header === null) throw new Error("The Dashboard approval has no header control.");
    act(() => header.focus());
    expect(header).toHaveFocus();
    const detailsControl = within(details).getByRole("button", { name: "Details control" });
    await user.click(detailsControl);
    expect(detailsControl).toHaveFocus();
    await waitFor(() => expect(details.querySelector("details > summary")).toBeInTheDocument());
    const disclosure = details.querySelector("details > summary");
    if (disclosure === null) throw new Error("Details has no previous-version disclosure.");
    await user.click(disclosure);
    expect(disclosure.parentElement).toHaveAttribute("open");
    await waitFor(() => {
      expect(card).toHaveTextContent(question);
      expect(details).toHaveTextContent(earlier);
    });

    const queryKey = ["artifacts", retired.issue_key, retired.slug];
    if (removed) {
      await act(async () => {
        await client.fetchQuery({ queryKey, queryFn: () => Promise.resolve(retired) });
      });
    }
    await act(async () => {
      await expect(
        client.fetchQuery({ queryKey, queryFn: () => Promise.reject(refused) })
      ).rejects.toBe(refused);
      if (removed) client.removeQueries({ exact: true, queryKey });
    });
    await act(async () => {
      recovery = client.fetchQuery({
        queryKey,
        queryFn: () => {
          readStarted.resolve();
          return fresh.promise;
        },
      });
      await readStarted.promise;
    });

    await waitFor(() => {
      expect(card).toHaveTextContent(redacted);
      expect(details).toHaveTextContent(
        "Approve Runbook (version 3) and a document? Read the checklist."
      );
    });
    expect(card).not.toHaveTextContent(/Harbor Notes|version 7/);
    expect(details).not.toHaveTextContent(/Harbor Notes|version 6/);
    if (send !== undefined) {
      expect(send).toHaveAttribute("aria-disabled", "true");
      await user.click(send);
      expect(send).toHaveFocus();
      await user.keyboard("{Enter}");
      expect(answer).not.toHaveBeenCalled();
    }
    if (removed) {
      const currentSend = await chooseApproval();
      expect(currentSend).not.toHaveAttribute("aria-disabled", "true");
    }

    await act(async () => {
      fresh.resolve(retired);
      await recovery;
    });
    await waitFor(() => {
      expect(card).toHaveTextContent(question);
      expect(details).toHaveTextContent(earlier);
      if (send !== undefined) expect(send).not.toHaveAttribute("aria-disabled", "true");
    });
    if (send !== undefined) {
      await user.click(send);
      await waitFor(() => expect(answer).toHaveBeenCalledTimes(1));
    }
  } finally {
    fresh.resolve(retired);
    await recovery;
    view.unmount();
    client.clear();
    for (const stub of stubs) stub.mockRestore();
  }
});

test("refused Dashboard thread and decision reads drop their own cards from the waiting count", async () => {
  await warmMarkdownRenderer();
  const issue = {
    ...dashboardIssue,
    artifacts: (dashboardIssue.artifacts ?? []).map((artifact) => ({
      ...artifact,
      approval: undefined,
    })),
  };
  const replies = myRepliesBody as unknown as MyRepliesResponse;
  const row = replies.rows?.find((item) => item.kind === "comment");
  const comment = changesBody[0] as unknown as CommentWithTrees;
  if (row === undefined) throw new Error("the Dashboard fixture has no comment thread");
  const root = {
    ...comment,
    body: "Harbor inspection thread",
    body_tree: undefined,
    id: row.thread_id,
  };
  const captured = decisionsBody as unknown as IssueDecisions;
  const decisions = {
    ...captured,
    entries:
      captured.entries?.filter((entry) => entry.text.includes("Draw five items at a time")) ?? null,
  };
  const stubs = stubReads();
  const getComment = spyOn(api, "getComment").mockResolvedValue({ comment: root, replies: [] });
  const getDecisions = spyOn(api, "getIssueDecisions").mockResolvedValue(decisions);
  stubs.push(
    getComment,
    getDecisions,
    spyOn(api, "getIssueCoverage").mockResolvedValue(coverageBody as unknown as IssueCoverage),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listMyReplies").mockResolvedValue({ ...replies, rows: [row] })
  );
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueQuery(issue.key).queryKey, issue);
  client.setQueryData(legionIssueQuery(issue.key).queryKey, {
    ...configuredFalse,
    issue: issue.key,
    project: issue.project,
  });
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <DashboardTab issueKey={issue.key} page="today" />
      </AppProviders>
    </MemoryRouter>
  );
  try {
    expect(await screen.findByText(root.body)).toBeInTheDocument();
    expect(await screen.findByText("Draw five items at a time")).toBeInTheDocument();
    expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("2");

    getComment.mockRejectedValueOnce(refused);
    const { queryKey: commentKey } = commentQuery(row.thread_id);
    await act(() => client.invalidateQueries({ exact: true, queryKey: commentKey }));
    expect(readState(client, commentKey).kind).toBe("refused");
    await waitFor(() => {
      expect(screen.queryByText(root.body)).not.toBeInTheDocument();
      expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("1");
    });
    expect(screen.getByText("Draw five items at a time")).toBeInTheDocument();

    getDecisions.mockRejectedValueOnce(refused);
    const { queryKey: decisionsKey } = issueDecisionsQuery(issue.key, true);
    await act(() => client.invalidateQueries({ exact: true, queryKey: decisionsKey }));
    expect(readState(client, decisionsKey).kind).toBe("refused");
    await waitFor(() => {
      expect(screen.queryByText("Draw five items at a time")).not.toBeInTheDocument();
      expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("0");
    });

    await act(() => client.fetchQuery(commentQuery(row.thread_id)));
    expect(await screen.findByText(root.body)).toBeInTheDocument();
    expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe("1");
    expect(screen.queryByText("Draw five items at a time")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    client.clear();
    for (const stub of stubs) stub.mockRestore();
  }
});
