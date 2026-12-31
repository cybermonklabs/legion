import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { holdNotifications } from "../../__tests__/commits";
import { displayTree } from "../../__tests__/display-trees";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import {
  answerArtifactReviews,
  answerAskAnswers,
  answerAskHandOns,
} from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { readState } from "../../api/page-error";
import { askThreadQuery, handoffsQuery, issueOpenAsksQuery, myRepliesKey } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type {
  Comment,
  DecisionEntry,
  HandoffSummary,
  IssueAskRow,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
  LegionIssueResponse,
  MyRepliesResponse,
} from "../../api/types";
import { ASK_HAND_ON_WORDS } from "../ask-body/ask-body-words";
import { anchorQuote, decisionBlockId } from "../decision-card/change-anchor";
import { decisionHeading } from "../issue/decision-heading";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { NoTooltips } from "../issue-page/NoTooltips";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { PublishedReferenceNames } from "../refs/reference-names";
import { EVENT_FRESH } from "../refs/reference-target";
import { SEND_DEADLINE_MS } from "../writes/keyed-write";
import asksOpenBody from "./fixtures/asks-open.json";
import changesBody from "./fixtures/changes.json";
import coverageBody from "./fixtures/coverage.json";
import decisionsBody from "./fixtures/decisions.json";
import handoffsBody from "./fixtures/handoffs.json";
import issueBody from "./fixtures/issue.json";
import planningBody from "./fixtures/legion-issue/planning.json";
import myRepliesBody from "./fixtures/my-replies.json";
import { PhaseTrack } from "./PhaseTrack";
import { useDashboardNames } from "./useDashboardNames";
import { useWaitingItems, waitingItems } from "./useWaitingItems";
import { WAITING_STEP, WaitingList } from "./WaitingList";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KEY = "ACME-1";
const READER = "alice";

interface Store {
  issue: IssueDetails;
  asks: IssueAskRow[];
  decisions: IssueDecisions;
  changes: Comment[];
  coverage: IssueCoverage;
  replies: MyRepliesResponse;
}

function fixtures(): Store {
  return structuredClone({
    asks: asksOpenBody as unknown as IssueAskRow[],
    changes: changesBody as unknown as Comment[],
    coverage: coverageBody as unknown as IssueCoverage,
    decisions: decisionsBody as unknown as IssueDecisions,
    issue: issueBody as unknown as IssueDetails,
    replies: myRepliesBody as unknown as MyRepliesResponse,
  });
}

function questions(count: number): Store {
  const store = fixtures();
  const base = store.asks.find(
    (ask) =>
      ask.kind === "question" &&
      ask.waiting_on === "human" &&
      ask.waiting_on_person === READER &&
      (ask.options ?? []).length === 0
  );
  if (base === undefined) throw new Error("the asks fixture holds no question for the reader");
  store.asks = Array.from({ length: count }, (_, index) => ({
    ...base,
    asked_of_at: null,
    created_at: `2026-11-25T10:${String(index).padStart(2, "0")}:00Z`,
    edited_at: null,
    id: `q-${index}`,
    last_reply: null,
  })) as IssueAskRow[];
  store.decisions = { ...store.decisions, entries: [] };
  store.replies = { ...store.replies, rows: [] };
  store.issue = {
    ...store.issue,
    artifacts: (store.issue.artifacts ?? []).map((artifact) => ({
      ...artifact,
      approval: undefined,
    })),
  };
  return store;
}

function expected(store: Store) {
  return waitingItems({
    asks: store.asks,
    changes: store.changes,
    coverage: store.coverage,
    decisions: store.decisions,
    issue: store.issue,
    replies: store.replies,
    viewer: READER,
  });
}

const spies: { mockRestore: () => void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

function serve(store: Store): void {
  spies.push(
    spyOn(api, "whoAmI").mockImplementation(async () => ({ login: READER }) as never),
    spyOn(api, "getIssue").mockImplementation(async () => store.issue),
    spyOn(api, "listIssueAsks").mockImplementation(async () => store.asks),
    spyOn(api, "getIssueDecisions").mockImplementation(async () => store.decisions),
    spyOn(api, "listComments").mockImplementation(async () => store.changes as never),
    spyOn(api, "getIssueCoverage").mockImplementation(async () => store.coverage),
    spyOn(api, "listMyReplies").mockImplementation(async () => store.replies),
    spyOn(api, "getComment").mockImplementation(async () => {
      throw new Error("no thread read here");
    }),
    spyOn(api, "getMessage").mockImplementation(async () => {
      throw new Error("no thread read here");
    })
  );
}

function HeaderCount({ trees }: { trees: boolean }): ReactNode {
  return <output data-testid="header-count">{useWaitingItems(KEY, { trees }).items.length}</output>;
}

const mismatches: string[] = [];

function Harness({ store, page }: { store: Store; page: "new" | "today" }): ReactNode {
  const trees = page === "new";
  const { items } = useWaitingItems(KEY, { trees });
  const names = useDashboardNames(store.issue, {
    references: [],
    settled: false,
    texts: items.flatMap((item) =>
      item.kind === "decision"
        ? [decisionHeading(item.decision), item.decision.text]
        : item.kind === "question" || item.kind === "approval"
          ? [item.ask.question]
          : []
    ),
  });
  const [drawn, setDrawn] = useState(WAITING_STEP);
  const header = document.querySelector('[data-testid="header-count"]')?.textContent;
  const listed = document.querySelector('[data-testid="dashboard-waiting-count"]')?.textContent;
  if (header !== undefined && listed !== undefined && header !== listed) {
    mismatches.push(`${header} != ${listed}`);
  }
  return (
    <PublishedReferenceNames published={names.published}>
      <HeaderCount trees={trees} />
      <WaitingList
        drawn={drawn}
        issue={store.issue}
        items={items}
        names={names}
        onMore={() => setDrawn((count) => count + WAITING_STEP)}
        page={page}
        viewer={READER}
      />
    </PublishedReferenceNames>
  );
}

function draw(
  store: Store,
  page: "new" | "today" = "new",
  client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  })
) {
  serve(store);
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  spies.push(reload);
  mismatches.length = 0;
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <main>
          <button type="button">Dashboard control</button>
          {page === "new" ? (
            <NoTooltips>
              <Harness page={page} store={store} />
            </NoTooltips>
          ) : (
            <Harness page={page} store={store} />
          )}
        </main>
      </AppProviders>
    </MemoryRouter>
  );
  return { client, reload, view };
}

function drawnIds(): string[] {
  return [...document.querySelectorAll('[data-testid^="dashboard-item-"]')].map(
    (item) => item.getAttribute("data-testid") ?? ""
  );
}

async function expectCount(count: number): Promise<void> {
  await waitFor(() => {
    expect(screen.getByTestId("dashboard-waiting-count").textContent).toBe(String(count));
    expect(screen.getByTestId("header-count").textContent).toBe(String(count));
  });
}

async function refresh(client: QueryClient, queryKey: readonly unknown[]): Promise<void> {
  await act(() => client.invalidateQueries({ queryKey }));
}

test("Dashboard cached question disappears after its own read refuses access", async () => {
  const store = questions(2);
  const refusedQuestion = "Harbor gate inspection question";
  const allowedQuestion = "Dock lighting question";
  const [first, second] = store.asks;
  if (first === undefined || second === undefined) throw new Error("two waiting asks are required");
  const refused = { ...first, question: refusedQuestion, question_tree: undefined };
  store.asks = [refused, { ...second, question: allowedQuestion, question_tree: undefined }];
  const { client, view } = draw(
    store,
    "new",
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  const read = askThreadQuery(refused.id);
  const replies = spyOn(api, "getAsk");
  spies.push(replies);
  try {
    await expectCount(2);
    expect(await screen.findByText(refusedQuestion)).toBeInTheDocument();
    expect(screen.getByText(allowedQuestion)).toBeInTheDocument();

    replies.mockRejectedValueOnce(new ApiError(403, { error: "Access refused" }));
    await act(async () => {
      await expect(client.fetchQuery(read)).rejects.toBeInstanceOf(ApiError);
    });
    expect(readState(client, read.queryKey).kind).toBe("refused");
    await waitFor(() => expect(screen.queryByText(refusedQuestion)).not.toBeInTheDocument());
    expect(screen.getByText(allowedQuestion)).toBeInTheDocument();

    replies.mockResolvedValueOnce({ ask: refused, replies: [] } as never);
    await act(() => client.fetchQuery(read));
    expect(await screen.findByText(refusedQuestion)).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("Dashboard cached question survives an unanswered list refresh and disappears after a refusal", async () => {
  const store = questions(1);
  const question = "Harbor gate inspection question";
  const [first] = store.asks;
  if (first === undefined) throw new Error("a waiting ask is required");
  store.asks = [{ ...first, question, question_tree: undefined }];
  const { client, view } = draw(
    store,
    "today",
    new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } })
  );
  const read = issueOpenAsksQuery(KEY);
  const replies = spyOn(api, "listIssueAsks");
  spies.push(replies);
  try {
    expect(await screen.findByText(question)).toBeInTheDocument();
    replies.mockRejectedValueOnce(new ApiError(503, { error: "Unavailable" }));
    await refresh(client, read.queryKey);
    expect(readState(client, read.queryKey).kind).toBe("old");
    expect(screen.getByText(question)).toBeInTheDocument();

    replies.mockRejectedValueOnce(new ApiError(403, { error: "Access refused" }));
    await refresh(client, read.queryKey);
    expect(readState(client, read.queryKey).kind).toBe("refused");
    await waitFor(() => expect(screen.queryByText(question)).not.toBeInTheDocument());

    await refresh(client, read.queryKey);
    expect(await screen.findByText(question)).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("K1: a question leaves the list and the count once its answer lands and the ask event refreshes", async () => {
  const store = questions(2);
  const { client, reload, view } = draw(store);
  try {
    await expectCount(2);
    store.asks = store.asks.filter((ask) => ask.id !== "q-1");
    await refresh(client, ["asks", KEY]);
    await expectCount(1);
    expect(drawnIds()).toEqual(["dashboard-item-question-q-0"]);
    expect(reload).not.toHaveBeenCalled();
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("K2 and K3: a question stays while its answer is out, and stays with the refusal's words", async () => {
  const store = questions(1);
  const answer = Promise.withResolvers<never>();
  const answerAsk = answerAskAnswers().mockImplementation(() => answer.promise);
  const { view } = draw(store);
  try {
    await expectCount(1);
    const item = screen.getByTestId("dashboard-item-question-q-0");
    const user = userEvent.setup();
    const field = item.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
    if (field === null) throw new Error("the question draws no answer box");
    await user.type(field, "Newest first.");
    await user.click(within(item).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    await expectCount(1);
    expect(screen.getByTestId("dashboard-item-question-q-0")).toBeTruthy();
    await act(async () => {
      answer.reject(new ApiError(409, { code: "ASK_CLOSED", error: "This question is closed." }));
    });
    await expectCount(1);
    expect(screen.getByTestId("dashboard-item-question-q-0").textContent).not.toBe("");
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("K4: a kept decision leaves even where a decisions read still out answers it waiting", async () => {
  const store = fixtures();
  store.asks = [];
  store.replies = { ...store.replies, rows: [] };
  const { client, view } = draw(store);
  try {
    const before = expected(store);
    await expectCount(before.length);
    const decision = before.flatMap((one) => (one.kind === "decision" ? [one.decision] : []))[0];
    if (decision === undefined) throw new Error("the decisions fixture holds none to review");
    const blockId = decisionBlockId(decision) ?? decision.node.id;
    const kept = {
      artifact_id: store.issue.primary_artifact_id,
      block_id: blockId,
      changed_version: decision.changed_version,
      kept_at: "2026-11-25T12:00:00Z",
      kept_by: READER,
    };
    spies.push(
      spyOn(api, "keepDecision").mockImplementation(async () => {
        store.decisions = {
          ...store.decisions,
          entries: (store.decisions.entries ?? []).map((one) =>
            one.ref === decision.ref
              ? { ...one, kept, kept_by: READER, waiting_review: false }
              : one
          ),
        } as IssueDecisions;
        return kept as never;
      })
    );
    const stillWaiting = structuredClone(store.decisions);
    const read = Promise.withResolvers<IssueDecisions>();
    spies.push(
      spyOn(api, "getIssueDecisions")
        .mockImplementationOnce(() => read.promise)
        .mockImplementation(async () => store.decisions)
    );
    void client.invalidateQueries({ queryKey: ["decisions", KEY] });
    const item = screen.getByTestId(`dashboard-item-decision-${blockId}`);
    await userEvent.setup().click(within(item).getByRole("button", { name: "Keep" }));
    await act(async () => {
      read.resolve(stillWaiting);
    });
    await expectCount(before.length - 1);
    expect(screen.queryByTestId(`dashboard-item-decision-${blockId}`)).toBeNull();
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("K5: a thread leaves once the reply lands and the event refreshes the replies read", async () => {
  const store = fixtures();
  store.asks = [];
  store.decisions = { ...store.decisions, entries: [] };
  const { client, view } = draw(store);
  try {
    const rows = (store.replies.rows ?? []).filter(
      (row) => !(row.root_author?.kind === "session" && row.root_author.id === "legion-daemon:ACME")
    );
    await expectCount(rows.length + 1);
    const answered = rows[0];
    if (answered === undefined) throw new Error("the replies fixture holds no thread");
    store.replies = {
      ...store.replies,
      rows: (store.replies.rows ?? []).filter((row) => row.thread_id !== answered.thread_id),
    };
    await refresh(client, myRepliesKey);
    await expectCount(rows.length);
    expect(screen.queryByTestId(`dashboard-item-thread-${answered.thread_id}`)).toBeNull();
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("Send hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const store = questions(0);
  const row = fixtures().replies.rows?.find((entry) => entry.kind === "comment");
  const comment = store.changes[0];
  if (row === undefined || comment === undefined) throw new Error("Missing comment thread");
  store.replies = { ...store.replies, rows: [row] };
  const root = { ...comment, author: row.root_author ?? comment.author, id: row.thread_id };
  const read = Promise.withResolvers<MyRepliesResponse>();
  const save = Promise.withResolvers<void>();
  const { view } = draw(store, "today");
  spies.push(
    spyOn(api, "getComment").mockResolvedValue({ comment: root, replies: [] }),
    spyOn(api, "createComment").mockImplementation(async (_key, input) => {
      await save.promise;
      if (input.body === undefined) throw new Error("Missing reply body");
      return { ...root, body: input.body, id: "my-reply", reply_to: root.id };
    }),
    spyOn(api, "listAgents").mockResolvedValue([])
  );
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const item = await screen.findByTestId(`dashboard-item-thread-${row.thread_id}`);
    await user.type(await within(item).findByRole("textbox"), "Thanks for checking.");
    const send = within(item).getByRole("button", { name: "Send" });
    act(() => send.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(api.createComment).toHaveBeenCalledTimes(1));
    const reread = spyOn(api, "listMyReplies").mockReturnValue(read.promise);
    await afterFrameAndTasks();
    await act(async () => save.resolve());
    await waitFor(() => expect(reread).toHaveBeenCalled());
    await afterFrameAndTasks();
    expect(item).toBeInTheDocument();
    await act(async () => read.resolve({ ...store.replies, rows: [] }));
    await expectCount(0);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Dashboard control" }));
  } finally {
    save.resolve();
    read.resolve(store.replies);
    view.unmount();
    stopFixup();
  }
});

test.each([
  "an earlier read of the replies was paused at its landing",
  "its own read of the replies got no answer",
])("Send hands the focus on when %s, more than a minute later", async (reads) => {
  const user = userEvent.setup();
  const store = questions(0);
  const row = fixtures().replies.rows?.find((entry) => entry.kind === "comment");
  const comment = store.changes[0];
  if (row === undefined || comment === undefined) throw new Error("Missing comment thread");
  store.replies = { ...store.replies, rows: [row] };
  const root = { ...comment, author: row.root_author ?? comment.author, id: row.thread_id };
  const { client, view } = draw(
    store,
    "today",
    new DispatchQueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    })
  );
  spies.push(
    spyOn(api, "getComment").mockResolvedValue({ comment: root, replies: [] }),
    spyOn(api, "createComment").mockImplementation(async (_key, input) => {
      if (input.body === undefined) throw new Error("Missing reply body");
      return { ...root, body: input.body, id: "my-reply", reply_to: root.id };
    }),
    spyOn(api, "listAgents").mockResolvedValue([])
  );
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const item = await screen.findByTestId(`dashboard-item-thread-${row.thread_id}`);
    await user.type(await within(item).findByRole("textbox"), "Thanks for checking.");
    const send = within(item).getByRole("button", { name: "Send" });
    act(() => send.focus());
    const read = client.getQueryCache().findAll({ queryKey: myRepliesKey, type: "active" })[0];
    if (read === undefined) throw new Error("no replies read is drawn");
    const paused = reads.startsWith("an earlier");
    const answered = { ...store.replies, rows: [] };
    if (paused) {
      await pauseRead(client, read.queryKey);
      store.replies = answered;
    } else {
      spies.push(
        spyOn(api, "listMyReplies").mockRejectedValueOnce(new ApiError(503, { error: "down" }))
      );
    }
    jest.useFakeTimers();
    await userOnFakeClock().keyboard("{Enter}");
    await tick(90_000, 5_000);
    expect(api.createComment).toHaveBeenCalledTimes(1);
    expect(item).toBeInTheDocument();
    expect(document.activeElement).not.toBe(document.body);
    expect(client.getQueryState(read.queryKey)?.fetchStatus).toBe(paused ? "paused" : "idle");
    expect(client.getQueryState(read.queryKey)?.status).toBe(paused ? "success" : "error");

    if (paused) resumeReads();
    else {
      store.replies = answered;
      await act(async () => client.invalidateQueries({ queryKey: myRepliesKey }));
    }
    await tick(2_000);
    expect(item).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Dashboard control" }));
  } finally {
    resumeReads();
    realClock();
    view.unmount();
    client.clear();
    stopFixup();
  }
});

test("Send whose reply lands past the write deadline hands the focus on once the replies read after it takes the item away", async () => {
  const user = userEvent.setup();
  const store = questions(0);
  const row = fixtures().replies.rows?.find((entry) => entry.kind === "comment");
  const comment = store.changes[0];
  if (row === undefined || comment === undefined) throw new Error("Missing comment thread");
  store.replies = { ...store.replies, rows: [row] };
  const root = { ...comment, author: row.root_author ?? comment.author, id: row.thread_id };
  const read = Promise.withResolvers<MyRepliesResponse>();
  const save = Promise.withResolvers<void>();
  const { view } = draw(store, "today");
  spies.push(
    spyOn(api, "getComment").mockResolvedValue({ comment: root, replies: [] }),
    spyOn(api, "createComment").mockImplementation(async (_key, input) => {
      await save.promise;
      if (input.body === undefined) throw new Error("Missing reply body");
      return { ...root, body: input.body, id: "my-reply", reply_to: root.id };
    }),
    spyOn(api, "listAgents").mockResolvedValue([])
  );
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const item = await screen.findByTestId(`dashboard-item-thread-${row.thread_id}`);
    await user.type(await within(item).findByRole("textbox"), "Thanks for checking.");
    const send = within(item).getByRole("button", { name: "Send" });
    act(() => send.focus());
    jest.useFakeTimers();
    await userOnFakeClock().keyboard("{Enter}");
    await tick(SEND_DEADLINE_MS + 5_000, 5_000);
    expect(api.createComment).toHaveBeenCalledTimes(1);
    expect(within(item).getByRole("button", { name: "Stop trying" })).toBeTruthy();
    expect(within(item).getByRole("textbox")).toHaveAttribute("aria-disabled", "true");
    expect(within(item).getByRole("button", { name: "Sending…" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    const reread = spyOn(api, "listMyReplies").mockReturnValue(read.promise);
    await act(async () => save.resolve());
    await tick(2_000);
    expect(reread).toHaveBeenCalled();
    expect(item).toBeInTheDocument();
    await act(async () => read.resolve({ ...store.replies, rows: [] }));
    await tick(2_000);
    expect(item).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Dashboard control" }));
  } finally {
    save.resolve();
    read.resolve(store.replies);
    realClock();
    view.unmount();
    stopFixup();
  }
});

test("Hand this question to hands the focus on when an earlier read of the asks was paused at its landing", async () => {
  const user = userEvent.setup();
  const store = questions(1);
  const ask = store.asks[0] as IssueAskRow;
  const { client, view } = draw(
    store,
    "today",
    new DispatchQueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    })
  );
  const handOn = answerAskHandOns().mockResolvedValue(undefined as never);
  spies.push(spyOn(api, "listUsers").mockResolvedValue([{ login: "bob" }]), handOn);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const picker = await screen.findByRole("button", { name: "More actions" });
    act(() => picker.focus());
    await user.keyboard("{Enter}");
    const item = await screen.findByRole("menuitem", { name: "Hand this question to…" });
    act(() => item.focus());
    await user.keyboard("{Enter}");
    const people = await screen.findByRole("dialog", { name: ASK_HAND_ON_WORDS.hand_to });
    const bob = await within(people).findByRole("option", { name: "bob" });
    act(() => bob.focus());
    const read = client.getQueryCache().findAll({ queryKey: ["asks"], type: "active" })[0];
    if (read === undefined) throw new Error("no asks read is drawn");
    await pauseRead(client, read.queryKey);
    store.asks = [{ ...ask, waiting_on_person: "bob" }];
    await user.keyboard("{Enter}");
    await waitFor(() => expect(handOn).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(picker).toHaveFocus();

    resumeReads();
    await expectCount(0);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Dashboard control" }));
  } finally {
    resumeReads();
    view.unmount();
    client.clear();
    stopFixup();
  }
});

test("Hand this question to hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const store = questions(1);
  const ask = store.asks[0] as IssueAskRow;
  const read = Promise.withResolvers<IssueAskRow[]>();
  const save = Promise.withResolvers<void>();
  const { view } = draw(store, "today");
  const handOn = answerAskHandOns().mockImplementation(async () => {
    await save.promise;
    return undefined as never;
  });
  spies.push(spyOn(api, "listUsers").mockResolvedValue([{ login: "bob" }]), handOn);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const picker = await screen.findByRole("button", { name: "More actions" });
    await user.click(picker);
    await user.click(await screen.findByRole("menuitem", { name: "Hand this question to…" }));
    const people = await screen.findByRole("dialog", { name: ASK_HAND_ON_WORDS.hand_to });
    await user.click(await within(people).findByRole("option", { name: "bob" }));
    await waitFor(() => expect(handOn).toHaveBeenCalledTimes(1));
    const reread = spyOn(api, "listIssueAsks").mockReturnValue(read.promise);
    await afterFrameAndTasks();
    await act(async () => save.resolve());
    await waitFor(() => expect(reread).toHaveBeenCalled());
    await afterFrameAndTasks();
    expect(picker).toHaveFocus();
    const notifications = holdNotifications();
    try {
      await act(async () => read.resolve([{ ...ask, waiting_on_person: "bob" }]));
    } finally {
      notifications.tell();
    }
    await expectCount(0);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Dashboard control" }));
  } finally {
    save.resolve();
    read.resolve([]);
    view.unmount();
    stopFixup();
  }
});

test.each(["Approve v3", "Request changes"] as const)(
  "%s hands the focus on once its write lands",
  async (name) => {
    const user = userEvent.setup();
    const store = questions(0);
    const stale = (fixtures().issue.artifacts ?? []).find(
      ({ approval }) => approval?.state === "stale"
    );
    if (stale?.approval === undefined) throw new Error("Missing stale approval");
    const approval = { ...stale.approval, latest_version: 3, state: "stale" };
    store.issue = { ...store.issue, artifacts: [{ ...stale, approval }] };
    const read = Promise.withResolvers<IssueDetails>();
    const review = Promise.withResolvers<void>();
    const { view } = draw(store, "today");
    const create = answerArtifactReviews().mockImplementation(async () => {
      await review.promise;
      return {} as never;
    });
    spies.push(create);
    const stopFixup = emulateChromiumFocusFixup();
    try {
      const opener = await screen.findByRole("button", { name });
      let button = opener;
      if (name === "Request changes") {
        act(() => opener.focus());
        await user.keyboard("{Enter}");
        const dialog = await screen.findByRole("dialog", { name });
        await user.type(within(dialog).getByLabelText("Reason"), "Please fix the example.");
        button = within(dialog).getByRole("button", { name });
      }
      act(() => button.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
      const reread = spyOn(api, "getIssue").mockReturnValue(read.promise);
      await afterFrameAndTasks();
      await act(async () => review.resolve());
      await waitFor(() => expect(reread).toHaveBeenCalled());
      await afterFrameAndTasks();
      expect(opener).toHaveFocus();
      const state = name === "Approve v3" ? "approved" : "changes_requested";
      const notifications = holdNotifications();
      try {
        await act(async () =>
          read.resolve({
            ...store.issue,
            artifacts: [{ ...stale, approval: { ...approval, state, version: 3 } }],
          })
        );
      } finally {
        notifications.tell();
      }
      await expectCount(0);
      await afterFrameAndTasks();
      expect(document.activeElement).toBe(
        screen.getByRole("button", { name: "Dashboard control" })
      );
    } finally {
      review.resolve();
      read.resolve(store.issue);
      view.unmount();
      stopFixup();
    }
  }
);

test("K6: a stale approval leaves once the issue read says approved, and holds until then", async () => {
  const store = fixtures();
  store.asks = [];
  store.decisions = { ...store.decisions, entries: [] };
  store.replies = { ...store.replies, rows: [] };
  const stale = (store.issue.artifacts ?? []).find(
    (artifact) => artifact.approval?.state === "stale"
  );
  if (stale === undefined) throw new Error("the issue fixture holds no stale approval");
  spies.push(answerArtifactReviews().mockImplementation(async () => ({}) as never));
  const { client, view } = draw(store);
  try {
    await expectCount(1);
    const item = screen.getByTestId(`dashboard-item-stale-${stale.id}`);
    await userEvent.setup().click(within(item).getByRole("button", { name: /^Approve v\d+$/ }));
    await expectCount(1);
    store.issue = {
      ...store.issue,
      artifacts: (store.issue.artifacts ?? []).map((artifact) =>
        artifact.id === stale.id && artifact.approval !== undefined
          ? {
              ...artifact,
              approval: {
                ...artifact.approval,
                state: "approved",
                version: artifact.approval.latest_version,
              },
            }
          : artifact
      ),
    };
    await refresh(client, ["issue", KEY]);
    await expectCount(0);
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("K7: a decision leaves once a Change lands and the comment event refreshes the comments", async () => {
  const store = fixtures();
  store.asks = [];
  store.replies = { ...store.replies, rows: [] };
  store.issue = {
    ...store.issue,
    artifacts: (store.issue.artifacts ?? []).map((artifact) => ({
      ...artifact,
      approval: undefined,
    })),
  };
  const { client, view } = draw(store);
  try {
    const before = expected(store);
    await expectCount(before.length);
    const decision = before.flatMap((one) => (one.kind === "decision" ? [one.decision] : []))[0];
    const change = store.changes[0];
    if (decision === undefined || change === undefined) throw new Error("no decision to change");
    store.changes = [
      ...store.changes,
      {
        ...change,
        anchor: { ...change.anchor, quote: anchorQuote(decision) ?? decision.text },
        author: { id: READER, kind: "user" },
        created_at: "2026-11-26T12:00:00Z",
        id: "change-new",
      } as Comment,
    ];
    await refresh(client, ["comments", KEY]);
    await expectCount(before.length - 1);
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("P1: with seven items and five drawn, one leaving draws the sixth and says one is left", async () => {
  const store = questions(7);
  const { client, view } = draw(store);
  try {
    await expectCount(7);
    expect(drawnIds()).toHaveLength(5);
    expect(screen.getByRole("button", { name: /^Show the next five/ }).textContent).toContain("2");
    store.asks = store.asks.filter((ask) => ask.id !== "q-4");
    await refresh(client, ["asks", KEY]);
    await expectCount(6);
    expect(drawnIds()).toHaveLength(5);
    expect(drawnIds()).toContain("dashboard-item-question-q-1");
    expect(screen.getByRole("button", { name: /^Show the next five/ }).textContent).toContain("1");
  } finally {
    view.unmount();
  }
});

test("P2: with eleven items and the next five shown, one leaving draws ten and no control", async () => {
  const store = questions(11);
  const { client, view } = draw(store);
  try {
    await expectCount(11);
    await userEvent.setup().click(screen.getByRole("button", { name: /^Show the next five/ }));
    expect(drawnIds()).toHaveLength(10);
    store.asks = store.asks.filter((ask) => ask.id !== "q-10");
    await refresh(client, ["asks", KEY]);
    await expectCount(10);
    expect(drawnIds()).toHaveLength(10);
    expect(screen.queryByRole("button", { name: /^Show the next five/ })).toBeNull();
  } finally {
    view.unmount();
  }
});

test("L1: a live delta that moves the phase to testing marks Testing with no reload", async () => {
  const client = new QueryClient();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  spies.push(reload);
  const state = (phase: string): LegionIssueResponse =>
    ({ configured: true, state: { phase, roles: [] } }) as unknown as LegionIssueResponse;
  client.setQueryData(legionIssueQuery(KEY).queryKey, state("planning"));
  function Track(): ReactNode {
    const legion = useQuery({ ...legionIssueQuery(KEY), enabled: false }).data;
    return <PhaseTrack handoffs={[]} issueKey={KEY} legion={legion} />;
  }
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <Track />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  try {
    expect(document.querySelector('[aria-current="step"]')?.textContent).toBe("Planning");
    act(() => {
      client.setQueryData(legionIssueQuery(KEY).queryKey, state("testing"));
    });
    expect(reload).not.toHaveBeenCalled();
    expect(document.querySelector('[aria-current="step"]')?.textContent).toBe("Testing");
  } finally {
    view.unmount();
  }
});

test("L2: a newer handoff moves its step's link and count with no reload, and a move to testing keeps the links", async () => {
  const store: { handoffs: HandoffSummary[] } = { handoffs: structuredClone(handoffsBody) };
  spies.push(spyOn(api, "listHandoffs").mockImplementation(async () => store.handoffs));
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  spies.push(reload);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const inPlanning: LegionIssueResponse = planningBody;
  client.setQueryData(legionIssueQuery(KEY).queryKey, inPlanning);
  function Track(): ReactNode {
    const legion = useQuery({ ...legionIssueQuery(KEY), enabled: false }).data;
    const handoffs = useQuery({ ...handoffsQuery(KEY), ...EVENT_FRESH }).data;
    return <PhaseTrack handoffs={handoffs} issueKey={KEY} legion={legion} />;
  }
  const handoffPath = (id: string) => buildIssuePath({ handoffId: id, key: KEY, kind: "handoff" });
  const links = () =>
    screen.getAllByRole("link").map((link) => [link.textContent, link.getAttribute("href")]);
  const implement27 = store.handoffs.find(
    (handoff) => handoff.id === "2dda7916-dbc7-47af-8481-ff6f38e4cfeb"
  );
  if (implement27 === undefined) throw new Error("the captured list holds no implement version 27");
  expect([implement27.phase, implement27.version]).toEqual(["implement", 27]);
  const newer: HandoffSummary = {
    ...implement27,
    id: "7c0b9e5e-3f6a-4d21-9b8e-5a1f2c4d6e70",
    version: implement27.version + 1,
  };
  const drawnBefore = [
    ["Planning 2", handoffPath("ed43a395-0a8f-4775-8464-b7c699f8a813")],
    ["Implementing 3", handoffPath(implement27.id)],
    ["Testing 3", handoffPath("8a4cdddb-aeb5-4a9b-9c26-0a5812eba30f")],
    ["Reviewing 2", handoffPath("aab45e67-5596-4da8-af57-59e41e262cb7")],
  ];
  const drawnAfter = drawnBefore.map(([name, href]) =>
    name === "Implementing 3" ? ["Implementing 4", handoffPath(newer.id)] : [name, href]
  );
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>
        <NoTooltips>
          <Track />
        </NoTooltips>
      </AppProviders>
    </MemoryRouter>
  );
  try {
    await waitFor(() => expect(links()).toEqual(drawnBefore));
    store.handoffs = [newer, ...store.handoffs];
    await refresh(client, ["handoffs", KEY]);
    await waitFor(() => expect(links()).toEqual(drawnAfter));
    expect(reload).not.toHaveBeenCalled();
    const inTesting: LegionIssueResponse = {
      ...planningBody,
      state: { ...planningBody.state, phase: "testing" },
    };
    act(() => {
      client.setQueryData(legionIssueQuery(KEY).queryKey, inTesting);
    });
    expect(document.querySelector('[aria-current="step"]')?.textContent).toBe("Testing 3");
    expect(links()).toEqual(drawnAfter);
    expect(reload).not.toHaveBeenCalled();
  } finally {
    view.unmount();
  }
});

test("H1: the header's count is the list's length on every render through the events", async () => {
  const store = questions(3);
  const { client, view } = draw(store);
  try {
    await expectCount(3);
    for (const id of ["q-2", "q-1", "q-0"]) {
      store.asks = store.asks.filter((ask) => ask.id !== id);
      await refresh(client, ["asks", KEY]);
    }
    await expectCount(0);
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});

interface Written {
  readonly at: string;
  readonly block?: string;
  readonly heading: string;
  readonly version: number;
  readonly words: string;
}

function written(like: DecisionEntry, change: Written): DecisionEntry {
  const block = change.block ?? decisionBlockId(like);
  const spec = like.document;
  if (block === undefined || spec === null) throw new Error("the decision names no block");
  const text = `:::decision{#${block}}\n## ${change.heading}\n\n${change.words}\n:::\n`;
  const tree = displayTree(text);
  if (tree === undefined) throw new Error(`the engine read no tree of ${block}'s text`);
  return {
    ...like,
    changed_at: change.at,
    changed_version: change.version,
    document: { ...spec, block: `${KEY}/spec#${block}`, block_id: block },
    node: { id: `${KEY}/spec#${block}`, kind: "block" },
    ref: `dispatch://${KEY}/spec#b-${block}`,
    text,
    text_sha256: `${block}@${change.version}`,
    text_tree: tree,
  };
}

test("a decision the next decisions read answers unchanged at another place keeps its card's, heading's and body's nodes, while another draws its new words, one leaves and one comes", async () => {
  const store = fixtures();
  store.asks = [];
  store.changes = [];
  store.replies = { ...store.replies, rows: [] };
  store.issue = {
    ...store.issue,
    artifacts: (store.issue.artifacts ?? []).map((artifact) => ({
      ...artifact,
      approval: undefined,
    })),
  };
  const entries = store.decisions.entries ?? [];
  const [drawFive, countWaits] = entries.filter((entry) => entry.waiting_review);
  const others = entries.filter((entry) => !entry.waiting_review);
  if (drawFive === undefined || countWaits === undefined) {
    throw new Error("the decisions fixture holds no two decisions to review");
  }
  const gone = written(countWaits, {
    at: "2026-11-25T23:00:00Z",
    block: "d-gone",
    heading: "Count each thread once",
    version: 3,
    words: "Chosen so a thread with two unread replies is one item.",
  });
  store.decisions = structuredClone({ ...store.decisions, entries: [...entries, gone] });
  const testId = (entry: DecisionEntry) => `dashboard-item-decision-${decisionBlockId(entry)}`;
  const oldWords = "Chosen so the first screen holds the newest five.";
  const newWords = "Chosen so the first screen holds the five newest items.";
  const unchangedWords = "Chosen so the count and the list agree.";
  const { client, view } = draw(store);
  try {
    await expectCount(3);
    expect(drawnIds()).toEqual([testId(gone), testId(countWaits), testId(drawFive)]);
    const olderCard = screen.getByTestId(testId(drawFive));
    expect(await within(olderCard).findByText(oldWords, { exact: false })).toBeDefined();
    const card = screen.getByTestId(testId(countWaits));
    const heading = await within(card).findByText("Count what waits by its items");
    const body = await within(card).findByText(unchangedWords, { exact: false });

    const edited = written(drawFive, {
      at: "2026-11-26T10:00:00Z",
      heading: "Draw five items at a time",
      version: 4,
      words: `${newWords} Shapes dispatch://ACME-1/spec#b-r1 and dispatch://ACME-1/spec#b-r3.`,
    });
    const added = written(countWaits, {
      at: "2026-11-26T09:00:00Z",
      block: "d-added",
      heading: "Count a stale approval once",
      version: 4,
      words: "Chosen so a stale approval and the request that covers it are one item.",
    });
    store.decisions = structuredClone({
      ...store.decisions,
      entries: [...others, countWaits, edited, added],
    });
    await refresh(client, ["decisions", KEY]);
    await waitFor(() =>
      expect(drawnIds()).toEqual([testId(edited), testId(added), testId(countWaits)])
    );
    const editedCard = screen.getByTestId(testId(edited));
    expect(await within(editedCard).findByText(newWords, { exact: false })).toBeDefined();
    expect(within(editedCard).queryByText(oldWords, { exact: false })).toBeNull();
    expect(
      screen.getByTestId(testId(countWaits)),
      "the new answer replaced the card of a decision it answered unchanged"
    ).toBe(card);
    expect(
      within(card).getByText("Count what waits by its items"),
      "the new answer replaced the nodes of an unchanged decision's heading"
    ).toBe(heading);
    expect(
      within(card).getByText(unchangedWords, { exact: false }),
      "the new answer replaced the nodes of an unchanged decision's body"
    ).toBe(body);
    await expectCount(3);
    expect(mismatches).toEqual([]);
  } finally {
    view.unmount();
  }
});
