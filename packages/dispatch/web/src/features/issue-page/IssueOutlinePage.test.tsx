import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { hashKey, onlineManager, type Query } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useEffect } from "react";
import { MemoryRouter } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { changedLines, drawnIn, drawnOutside } from "../../__tests__/drawn-outside";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { focusedName, heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { PICK_WAYS, pickBy, signedInHolding } from "../../__tests__/issue-picks";
import { expectKept, noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { pickNamed } from "../../__tests__/list-picks";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { prioritiesAnswer } from "../../__tests__/priorities-answer";
import {
  answerArtifactReviews,
  answerAskAnswers,
  answerAskDeclines,
  answerIssueComments,
  answerIssuePatches,
} from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { issueQuery, prioritiesQuery } from "../../api/queries";
import { trackQueryFetches } from "../../api/query-refresh";
import type {
  ArchitectureComponentRead,
  ArchitectureSource,
  ArtifactBlock,
  Ask,
  Comment,
  CommentRead,
  DispatchEvent,
  HandoffSummary,
  IssueDetails,
  MessageRead,
  PriorityRow,
  UserState,
} from "../../api/types";
import { pressOfSave, pressSaveStarts } from "../../components/focus-place";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import asksOpenBody from "../dashboard/fixtures/asks-open.json";
import planning from "../dashboard/fixtures/legion-issue/planning.json";
import { decision } from "../decision-card/decision-fixture";
import { conversationItemId, eventItemId, pinnedItemMarker } from "../issue/pins";
import { Margin } from "../margin/Margin";
import { DESKTOP_WIDTH } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stepRecord } from "../steps/step-record-fixture";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import {
  artifact,
  decisionsRead,
  issueDetails,
  SPEC_DOCUMENT,
  shaped,
  specRef,
} from "./decisions-filter/decisions-fixtures";
import { blockedByControlName } from "./details-names";
import { IssueOutlinePage } from "./IssueOutlinePage";
import { MarginSlotProvider, useMarginDrawerState } from "./margin-slot";
import { TWO_THREADS } from "./outline-fixtures";
import { ANSWER_LINES, DASHBOARD_WORDS, NODE_STATE_WORDS, STATE_LINES } from "./page-words";
import { AppProviders, stubReads, stubViewRowReads } from "./slots/stage-fixtures";
import { coverageRead } from "./spec-filter/spec-fixtures";
import { askThreadsQuery, commentThreadsQuery, messageThreadsQuery } from "./threads/thread-reads";
import { stubWindow } from "./threads/threads-view-fixture";
import { check, VERIFICATION_SLUG } from "./verification-filter/verification-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const issue: IssueDetails = { ...issueDetails(), artifacts: [], title: "Hang the lanterns" };

function BesideDetails({ children }: { readonly children: ReactNode }): ReactNode {
  const drawer = useMarginDrawerState("CORE-1");
  const { setOpen } = drawer;
  useEffect(() => setOpen(true, "reader"), [setOpen]);
  return (
    <MarginSlotProvider drawer={drawer} drawsSlot>
      {children}
      <Margin />
    </MarginSlotProvider>
  );
}

function openOutlinePage({
  answers = () => [],
  at = "/issues/CORE-1",
  details = false,
  of = issue,
  pinned = {},
  firstRead = () => Promise.resolve(of),
}: {
  answers?: () => { mockRestore(): void }[];
  at?: string;
  details?: boolean;
  firstRead?: () => Promise<IssueDetails>;
  of?: IssueDetails;
  pinned?: UserState;
} = {}) {
  const getIssue = spyOn(api, "getIssue").mockImplementation(firstRead);
  const restoreReads = stubViewRowReads([
    ...stubReads(),
    getIssue,
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue(pinned),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: issue.key,
      legion_registry: "ok",
      people: [],
    }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: "CORE-1", kind: "issue" }),
    }),
    ...answers(),
  ]);
  const outlineViewport = stubWindow(DESKTOP_WIDTH);
  const queryClient = signedInHolding();
  const page = (
    <main>
      <IssueOutlinePage />
    </main>
  );
  const view = render(
    <MemoryRouter initialEntries={[at]}>
      <AppProviders client={queryClient}>
        {details ? <BesideDetails>{page}</BesideDetails> : page}
      </AppProviders>
    </MemoryRouter>
  );
  return {
    getIssue,
    queryClient,
    restore: () => {
      view.unmount();
      queryClient.clear();
      outlineViewport.restore();
      restoreReads();
    },
  };
}

async function fillAnswer(card: HTMLElement, user: UserEvent, words: string): Promise<void> {
  await user.click(within(card).getByRole("textbox"));
  await user.paste(words);
}

async function pressIn(card: HTMLElement, user: UserEvent, name: string): Promise<void> {
  const button = await within(card).findByRole("button", { name });
  act(() => button.focus());
  await user.keyboard("{Enter}");
}

test.each(["Retry", "a live event of the issue"])(
  "a question answered as an outage begins leaves the Dashboard once %s brings the page back",
  async (by) => {
    const user = userEvent.setup();
    const page = openOutlinePage();
    const [ask] = asksOpenBody.filter(
      ({ waiting_on, waiting_on_person }) => waiting_on === "human" && waiting_on_person === "alice"
    );
    if (ask === undefined) throw new Error("the fixture holds no question for alice");
    let asks = async () => [{ ...ask, issue_key: "CORE-1", options: [] }];
    const reads = [
      spyOn(api, "listIssueAsks").mockImplementation(async () => (await asks()) as never),
      spyOn(api, "getAsk").mockImplementation(() => new Promise(() => undefined)),
    ];
    answerAskAnswers().mockImplementation(async () => {
      asks = () => Promise.reject(noAnswer());
      page.getIssue.mockRejectedValue(noAnswer());
      return { ...ask, state: "answered" } as unknown as Ask;
    });
    try {
      await act(() => page.queryClient.invalidateQueries({ queryKey: ["asks"] }));
      const item = `dashboard-item-question-${ask.id}`;
      await ENDS_OF_A_QUESTION.Answer?.(await screen.findByTestId(item), user);
      await act(() => page.queryClient.invalidateQueries({ queryKey: ["issue"] }));
      const line = await screen.findByText(
        "Could not refresh this issue. Showing what was last loaded."
      );
      expect(screen.getByTestId(item)).toBeInTheDocument();

      asks = async () => [];
      page.getIssue.mockResolvedValue(issue);
      if (by === "Retry") {
        const alert = line.closest<HTMLElement>('[role="alert"]');
        if (alert === null) throw new Error("the line stands in no alert");
        await user.click(within(alert).getByRole("button", { name: "Retry" }));
      } else await act(() => page.queryClient.invalidateQueries({ queryKey: ["issue"] }));
      await waitFor(() => expect(screen.queryByTestId(item)).toBeNull());
      expect(line).not.toBeInTheDocument();
    } finally {
      for (const read of reads) read.mockRestore();
      page.restore();
    }
  }
);

test.each([
  ["gets no answer", noAnswer, "Could not refresh this issue. Showing what was last loaded."],
  ["is refused", refusal, "Couldn't load this issue."],
] as const)(
  "Approve of a stale document on the Dashboard sends nothing once a read of the issue %s, and is free again once a later read has answered",
  async (_how, failure, words) => {
    const user = userEvent.setup();
    const [document] = issueDetails().artifacts ?? [];
    if (document === undefined) throw new Error("the fixture's issue has no document");
    const approval = {
      at: "2026-11-25T10:00:00Z",
      by: { id: "alice", kind: "user" as const },
      carries_version: null,
      latest_version: 2,
      state: "stale" as const,
      version: 1,
    };
    const of = {
      ...issue,
      artifacts: [{ ...document, approval }],
      primary_artifact_id: document.id,
    };
    const review = answerArtifactReviews();
    const page = openOutlinePage({ of });
    try {
      const item = `dashboard-item-stale-${document.id}`;
      const card = () => screen.getByTestId(item);
      await screen.findByTestId(item);
      const approve = () => within(card()).getByRole("button", { name: "Approve v2" });
      expect(approve()).not.toHaveAttribute("aria-disabled");

      page.getIssue.mockRejectedValue(failure());
      await act(() => page.queryClient.invalidateQueries({ queryKey: ["issue"] }));
      const line = await screen.findByText(words);
      if (failure === noAnswer) {
        expect(approve()).toHaveAttribute("aria-disabled", "true");
        await user.click(approve());
        expect(review).not.toHaveBeenCalled();
      } else expect(screen.queryByTestId(item)).toBeNull();

      page.getIssue.mockResolvedValue(of);
      const alert = line.closest<HTMLElement>('[role="alert"]');
      if (alert === null) throw new Error("the line stands in no alert");
      if (failure === noAnswer) {
        await user.click(within(alert).getByRole("button", { name: "Retry" }));
      } else {
        expect(within(alert).queryByRole("button", { name: "Retry" })).toBeNull();
        await act(() => page.queryClient.invalidateQueries({ queryKey: ["issue"] }));
      }
      await waitFor(() => expect(line).not.toBeInTheDocument());
      await screen.findByTestId(item);
      expect(approve()).not.toHaveAttribute("aria-disabled");
      await user.click(approve());
      await waitFor(() => expect(review).toHaveBeenCalledTimes(1));
    } finally {
      page.restore();
      review.mockRestore();
    }
  }
);

const CHOICES = [{ label: "Newest first" }, { label: "Oldest first" }];

const ENDS_OF_A_QUESTION: Record<string, (card: HTMLElement, user: UserEvent) => Promise<void>> = {
  Answer: async (card, user) => {
    await fillAnswer(card, user, "Newest first");
    await pressIn(card, user, "Answer");
  },
  "Answer with it anyway": async (card, user) => {
    await fillAnswer(card, user, "Is it newest first?");
    await pressIn(card, user, "Answer");
    await pressIn(card, user, "Answer with it anyway");
  },
  "Ask back": async (card, user) => {
    await fillAnswer(card, user, "Which list?");
    await pressIn(card, user, "Ask back");
  },
  "Ask back instead": async (card, user) => {
    await fillAnswer(card, user, "Which list?");
    await pressIn(card, user, "Answer");
    await pressIn(card, user, "Ask back instead");
  },
  "Ctrl+Enter in the answer": async (card, user) => {
    await fillAnswer(card, user, "Newest first");
    await user.keyboard("{Control>}{Enter}{/Control}");
  },
  "Decline to answer": async (card, user) => {
    await pressIn(card, user, "More actions");
    await user.click(await screen.findByRole("menuitem", { name: "Decline to answer" }));
    await pressIn(
      await screen.findByRole("dialog", { name: "Decline to answer" }),
      user,
      "Decline to answer"
    );
  },
};

const ACTS_BEFORE_THE_READS: Record<string, (user: UserEvent, card: HTMLElement) => Promise<void>> =
  {
    "a click on plain text before the reads after it": (user) =>
      user.click(screen.getByText("What does the line say when nothing waits?")),
    "a Tab before the reads after it": async (user, card) => {
      do await user.tab();
      while (card.contains(document.activeElement));
    },
    "the space bar on the page before the reads after it": (user) => user.keyboard(" "),
  };

test.each([
  ...Object.keys(ENDS_OF_A_QUESTION).flatMap((way) => [
    [way, "with another question below it", "a control of the next question", 2] as const,
    [way, "as the last question", "Dashboard", 1] as const,
    [way, "a Tab before the reads after it", "no other control", 2] as const,
  ]),
  ["Answer", "a click on plain text before the reads after it", "no other control", 2] as const,
  ["Answer", "the space bar on the page before the reads after it", "no other control", 2] as const,
])(
  "%s on the Dashboard, %s, hands the focus to %s once its card goes",
  async (way, where, lands, count) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = openOutlinePage();
    let asks = asksOpenBody
      .filter((ask) => ask.waiting_on === "human" && ask.waiting_on_person === "alice")
      .slice(0, count)
      .map((ask) => ({ ...ask, issue_key: "CORE-1", options: way === "Ask back" ? CHOICES : [] }));
    const readAgain = Promise.withResolvers<void>();
    let ended = false;
    const end = async (id: string, state: string) => {
      const ask = asks.find((each) => each.id === id);
      asks = asks.filter((each) => each !== ask);
      ended = true;
      return { ...ask, state } as unknown as Ask;
    };
    const reads = [
      spyOn(api, "listIssueAsks").mockImplementation(async () => {
        if (ended) await readAgain.promise;
        return asks as never;
      }),
      spyOn(api, "getAsk").mockImplementation(() => new Promise(() => undefined)),
    ];
    answerAskAnswers().mockImplementation((id) => end(id, "answered"));
    answerAskDeclines().mockImplementation((id) => end(id, "declined"));
    answerIssueComments().mockImplementation(async (_key, { ask_id }) => {
      await end(ask_id ?? "", "open");
      return { ...commentDeliveryFields(), id: "reply-1" } as unknown as Comment;
    });
    await act(() => page.queryClient.invalidateQueries({ queryKey: ["asks"] }));
    const main = document.querySelector("main");
    main?.setAttribute("tabindex", "-1");
    try {
      const cards = (await screen.findAllByRole("button", { name: "More actions" })).map((more) =>
        more.closest("li")
      );
      const [card, below] = cards;
      if (card == null) throw new Error("the Dashboard draws no question");
      await ENDS_OF_A_QUESTION[way]?.(card, user);
      await waitFor(() => expect(ended).toBe(true));
      await afterFrameAndTasks();
      if (lands === "no other control") await ACTS_BEFORE_THE_READS[where]?.(user, card);
      const went = document.activeElement;
      await act(async () => readAgain.resolve());
      await waitFor(() => expect(card).not.toBeInTheDocument());
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      const focused = document.activeElement;
      if (lands === "no other control") {
        expect(focused).toBe(went);
        return;
      }
      expect(focused).not.toBe(main);
      if (below == null) expect(focused).toHaveAccessibleName(lands);
      else expect(below).toContainElement(focused as HTMLElement);
    } finally {
      for (const read of reads) read.mockRestore();
      page.restore();
      stopFocusFixup();
    }
  }
);

test("Priority keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const answer = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockReturnValue(answer.promise);
  const page = openOutlinePage();
  try {
    const priority = await screen.findByRole("button", { name: pickNamed("Priority of CORE-1") });
    page.getIssue.mockRejectedValue(noAnswer());
    act(() => priority.focus());
    await user.keyboard("{Enter}");
    await user.keyboard("P1");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { priority: 1 }, keyedAttempt)
    );
    await act(async () => answer.resolve({ ...issue, priority: 1, resolved_priority: 1 }));
    await screen.findByText("Could not refresh this issue. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("this issue", priority, "Priority");
    expect(priority).toHaveAccessibleName("Priority of CORE-1 P1");
  } finally {
    page.restore();
    stopFocusFixup();
    patchIssue.mockRestore();
  }
});

test.each([404, 403])(
  "Priority hands the focus to the error's Back to inbox when Dispatch answers the read after it with %i",
  async (status) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = openOutlinePage();
    const patchIssue = answerIssuePatches().mockImplementation(async () => {
      await frameAndTasks();
      await frameAndTasks();
      page.getIssue.mockRejectedValue(new ApiError(status, { error: "not yours" }));
      return { ...issue, priority: 1, resolved_priority: 1 };
    });
    try {
      const priority = await screen.findByRole("button", { name: pickNamed("Priority of CORE-1") });
      act(() => priority.focus());
      await user.keyboard("{Enter}");
      await user.keyboard("P1");
      const landing = await screen.findByRole("link", { name: "Back to inbox" });
      await afterFrameAndTasks();
      expect(priority).not.toBeInTheDocument();
      expect(focusedName(landing, "Back to inbox")).toBe("Back to inbox");
    } finally {
      page.restore();
      stopFocusFixup();
      patchIssue.mockRestore();
    }
  }
);

const savedBefore = new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });
const ANSWERED_FROM_THE_REPLY: ReadonlySet<string> = new Set([
  "Issue title",
  "Messages go to",
  "Parent",
  "Issues CORE-1 waits on",
]);
const DATED = "2027-03-04";
const CLEAR_DATE = "Clear the due date of CORE-1";
const CLEAR_REPOSITORY = "Clear the repository of CORE-1";

test.each([
  ["Issue title", "Edit title", "Hang more lanterns", 404, {}],
  ["Issues CORE-1 waits on", blockedByControlName("CORE-1", 0), "CORE-9", 403, {}],
  ["Messages go to", "Messages default to no route", "role:reviewer", 404, {}],
  ["Parent", "Set parent issue", "CORE-9", 403, {}],
  ["Due date of CORE-1", "None, Due date of CORE-1", DATED, 403, {}],
  ["Repository of CORE-1", "None, Repository of CORE-1", "acme/gadgets", 404, {}],
  ["Due date of CORE-1", `${DATED}, Due date of CORE-1`, CLEAR_DATE, 404, { due_date: DATED }],
  [
    "Repository of CORE-1",
    "acme/gadgets, Repository of CORE-1",
    CLEAR_REPOSITORY,
    403,
    { repo: "acme/gadgets", resolved_repo: "acme/gadgets" },
  ],
] as const)(
  "%s, opened from %s, then %s, hands the focus to the error's Back to inbox when Dispatch answers the read after it with %i",
  async (field, opener, pressed, status, stored) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = openOutlinePage({ details: true, of: { ...issue, ...stored } });
    const patchIssue = answerIssuePatches().mockImplementation(async () => {
      await frameAndTasks();
      await frameAndTasks();
      page.getIssue.mockRejectedValue(new ApiError(status, { error: "not yours" }));
      if (ANSWERED_FROM_THE_REPLY.has(field)) throw savedBefore;
      return issue;
    });
    try {
      const text = await screen.findByRole("button", { name: opener });
      act(() => text.focus());
      await user.keyboard("{Enter}");
      const box = screen.getByLabelText(field);
      expect(focusedName(box, field)).toBe(field);
      if (pressed.startsWith("Clear")) {
        act(() => screen.getByRole("button", { name: pressed }).focus());
        await user.keyboard("{Enter}");
      } else {
        await user.keyboard(`${pressed}{Enter}`);
      }
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      const landing = await screen.findByRole("link", { name: "Back to inbox" });
      await afterFrameAndTasks();
      expect(focusedName(landing, "Back to inbox")).toBe("Back to inbox");
    } finally {
      page.restore();
      stopFocusFixup();
      patchIssue.mockRestore();
    }
  }
);

const EVALS: PriorityRow = {
  description: "",
  id: "evals-now",
  made_at: "2026-11-01T00:00:00Z",
  made_by: { id: "alice", kind: "user" },
  owner: "INFRA controller",
  rank: "a",
  state: "live",
  title: "Evals collecting data now",
  work: {
    by_status: {},
    claimed: 0,
    closed_last_7_days: 0,
    newest_event_at: null,
    open_asks: 0,
  },
};
const LIBRARY: ArchitectureSource = {
  branch: "main",
  components: 1,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  enabled: true,
  last_commit: "3be61df5be90",
  last_error: null,
  last_sync_at: "2026-09-17T00:00:00Z",
  project: "CORE",
  repo: "acme/widgets",
};
const SERVER: ArchitectureComponentRead = {
  dependencies: [],
  depends_on: [],
  done: 0,
  external: false,
  id: "server",
  issues: [],
  own_done: 0,
  own_total: 0,
  parent: null,
  paths: [],
  prose: "",
  source: LIBRARY.repo,
  title: "Server",
  total: 0,
};

test.each([
  ["Add a priority to CORE-1", "Evals", 403, false],
  ["Set components of CORE-1", "Server", 404, false],
  ["Add a label to CORE-1", "urgent", 403, true],
] as const)(
  "%s, saved as its list closes, hands the focus to the error's Back to inbox when Dispatch refuses the read after it",
  async (name, typed, status, committed) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = openOutlinePage({ details: true });
    const reads = [
      spyOn(api, "listPriorities").mockResolvedValue(prioritiesAnswer([EVALS])),
      spyOn(api, "listProjectArchitectureSources").mockResolvedValue([LIBRARY]),
      spyOn(api, "getArchitecture").mockResolvedValue({
        components: [SERVER],
        not_architectural: [],
        retired_links: [],
        sources: [],
        totals: {
          components_without_work: 1,
          issues_done: 0,
          issues_total: 0,
          not_architectural: 0,
          retired_links: 0,
          unassigned: 0,
        },
        unassigned: [],
      }),
      spyOn(api, "getProjectLabels").mockResolvedValue({ labels: ["urgent"] }),
    ];
    const patchIssue = answerIssuePatches().mockImplementation(async () => {
      await frameAndTasks();
      await frameAndTasks();
      page.getIssue.mockRejectedValue(new ApiError(status, { error: "not yours" }));
      if (committed) throw savedBefore;
      return issue;
    });
    try {
      const trigger = await screen.findByRole("button", { name });
      act(() => trigger.focus());
      await user.keyboard("{Enter}");
      await screen.findByRole("option", { name: new RegExp(typed) });
      await user.keyboard(`${typed}{Enter}`);
      expect(patchIssue).not.toHaveBeenCalled();
      await user.keyboard("{Escape}");
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      const landing = await screen.findByRole("link", { name: "Back to inbox" });
      await afterFrameAndTasks();
      expect(focusedName(landing, "Back to inbox")).toBe("Back to inbox");
    } finally {
      page.restore();
      stopFocusFixup();
      patchIssue.mockRestore();
      for (const read of reads) read.mockRestore();
    }
  }
);

test.each(PICK_WAYS)(
  "a picked Status hands the focus to the error's Back to inbox when Dispatch refuses the read after it, picked %s",
  async (how) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = openOutlinePage({ of: { ...issue, status: "todo" } });
    const patchIssue = answerIssuePatches().mockImplementation(async () => {
      await frameAndTasks();
      await frameAndTasks();
      page.getIssue.mockRejectedValue(new ApiError(403, { error: "not yours" }));
      throw savedBefore;
    });
    try {
      const status = await screen.findByRole("combobox", { name: "Status Todo" });
      await pickBy(how, user, status, "In progress");
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      const landing = await screen.findByRole("link", { name: "Back to inbox" });
      await afterFrameAndTasks();
      expect(focusedName(landing, "Back to inbox")).toBe("Back to inbox");
    } finally {
      page.restore();
      stopFocusFixup();
      patchIssue.mockRestore();
    }
  }
);

const HEADER_SAVES = {
  "Close issue": { from: { ...issue, status: "todo" }, by: "Close issue", to: { status: "done" } },
  Release: {
    from: {
      ...issue,
      claim: { actor: { id: "session-one", kind: "session" }, at: "2026-10-02T09:00:00Z" },
      status: "in_progress",
    },
    by: "Release the claim on CORE-1",
    to: { claim: null },
  },
  "Reopen into Backlog": {
    from: { ...issue, closed_at: "2026-10-02T09:00:00Z", status: "done" },
    by: "Reopen into Backlog",
    to: { closed_at: null, status: "backlog" },
  },
  "The key 2 for a priority": {
    from: { ...issue, status: "todo" },
    by: "2",
    to: { priority: 2, resolved_priority: 2 },
  },
} as const satisfies Record<string, { from: IssueDetails; by: string; to: Partial<IssueDetails> }>;

async function saveFromHeader(name: keyof typeof HEADER_SAVES, user: UserEvent) {
  const { by, from, to } = HEADER_SAVES[name];
  const page = openOutlinePage({ details: name === "Release", of: from });
  const answer = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockReturnValue(answer.promise);
  const release = spyOn(api, "releaseIssueClaim").mockReturnValue(answer.promise);
  const control = await screen.findByRole("button", {
    name: by === "2" ? "Issue actions" : by,
  });
  act(() => control.focus());
  await user.keyboard(by === "2" ? "2" : "{Enter}");
  await waitFor(() => expect(patchIssue.mock.calls.length + release.mock.calls.length).toBe(1));
  const opener = document.activeElement;
  return {
    land: () => act(async () => answer.resolve({ ...from, ...to })),
    opener,
    page,
    readAgain: async (failure: ApiError) => {
      page.getIssue.mockRejectedValue(failure);
      await act(() =>
        page.queryClient.invalidateQueries({ queryKey: issueQuery("CORE-1", true).queryKey })
      );
      await afterFrameAndTasks();
    },
    restore: () => {
      page.restore();
      patchIssue.mockRestore();
      release.mockRestore();
    },
  };
}

const headerSaves = Object.keys(HEADER_SAVES) as (keyof typeof HEADER_SAVES)[];

test.each(
  headerSaves.flatMap((name) => [
    [name, "after its save"] as const,
    [name, "before its save has an answer"] as const,
  ])
)(
  "%s hands the focus to the error's Back to inbox when Dispatch refuses the live event's read %s",
  async (name, when) => {
    const stopFocusFixup = emulateChromiumFocusFixup();
    const save = await saveFromHeader(name, userEvent.setup());
    try {
      if (when === "after its save") {
        await save.land();
        await afterFrameAndTasks();
        await afterFrameAndTasks();
        expect(document.activeElement).not.toBe(document.body);
      }
      await save.readAgain(new ApiError(403, { error: "not yours" }));
      const landing = await screen.findByRole("link", { name: "Back to inbox" });
      expect(focusedName(landing, "Back to inbox")).toBe("Back to inbox");
      await save.land();
      await afterFrameAndTasks();
      expect(focusedName(landing, "Back to inbox")).toBe("Back to inbox");
    } finally {
      save.restore();
      stopFocusFixup();
    }
  }
);

test.each(headerSaves)(
  "%s keeps the page, and the focus on a control of it, when the live event's read gets no answer",
  async (name) => {
    const stopFocusFixup = emulateChromiumFocusFixup();
    const save = await saveFromHeader(name, userEvent.setup());
    try {
      await save.land();
      await afterFrameAndTasks();
      const kept = document.activeElement;
      expect(kept).not.toBe(document.body);
      await save.readAgain(noAnswer());
      await screen.findByText("Could not refresh this issue. Showing what was last loaded.");
      expect(document.activeElement).toBe(kept);
    } finally {
      save.restore();
      stopFocusFixup();
    }
  }
);

test("a reader who has gone on by Tab while Close issue is out gets the error's Back to inbox when Dispatch refuses the read after it", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const save = await saveFromHeader("Close issue", user);
  try {
    await user.tab();
    expect(document.activeElement).not.toBe(save.opener);
    await save.land();
    await afterFrameAndTasks();
    await save.readAgain(new ApiError(403, { error: "not yours" }));
    expect(await screen.findByRole("link", { name: "Back to inbox" })).toHaveFocus();
  } finally {
    save.restore();
    stopFocusFixup();
  }
});

test("a refused read takes the issue's name off the tab until a read succeeds, and a read with no answer keeps it", async () => {
  const page = openOutlinePage();
  const readAgain = () =>
    act(() => page.queryClient.refetchQueries({ queryKey: issueQuery("CORE-1", true).queryKey }));
  try {
    await waitFor(() => expect(document.title).toBe("CORE-1 · Hang the lanterns · Dispatch"));

    page.getIssue.mockRejectedValue(new ApiError(403, { error: "not yours" }));
    await readAgain();
    expect(document.title).toBe("Dispatch");

    page.getIssue.mockRejectedValue(noAnswer());
    await readAgain();
    expect(document.title).toBe("Dispatch");

    page.getIssue.mockResolvedValue(issue);
    await readAgain();
    expect(document.title).toBe("CORE-1 · Hang the lanterns · Dispatch");

    page.getIssue.mockRejectedValue(noAnswer());
    await readAgain();
    expect(document.title).toBe("CORE-1 · Hang the lanterns · Dispatch");
  } finally {
    page.restore();
  }
});

test("the page goes when Dispatch refuses the issue's short read after its own got no answer, and comes back when its own succeeds", async () => {
  const page = openOutlinePage();
  const { queryClient } = page;
  const drawn = () => screen.queryByRole("heading", { name: "Hang the lanterns" }) !== null;
  const readOwn = () =>
    act(() => queryClient.refetchQueries({ queryKey: issueQuery("CORE-1", true).queryKey }));
  try {
    await waitFor(() => expect(drawn()).toBe(true));
    await act(() => queryClient.fetchQuery({ ...issueQuery("CORE-1"), staleTime: 0 }));

    page.getIssue.mockRejectedValue(noAnswer());
    await readOwn();
    expect(drawn()).toBe(true);
    page.getIssue.mockRejectedValue(new ApiError(404, { error: "Issue not found" }));
    await act(() =>
      queryClient.fetchQuery({ ...issueQuery("CORE-1"), staleTime: 0 }).catch(() => undefined)
    );
    await waitFor(() => expect(drawn()).toBe(false));

    page.getIssue.mockRejectedValue(noAnswer());
    await readOwn();
    expect(drawn()).toBe(false);
    page.getIssue.mockImplementation(async (_key, query) => {
      if (query?.versions !== undefined) throw noAnswer();
      return issue;
    });
    await readOwn();
    expect(drawn()).toBe(true);
    await act(() =>
      queryClient.fetchQuery({ ...issueQuery("CORE-1"), staleTime: 0 }).catch(() => undefined)
    );
    await act(afterFrameAndTasks);
    expect(drawn()).toBe(true);
  } finally {
    page.restore();
  }
});

const COMMENT_ID = "4c9f3e12-1111-4222-8333-444444444444";
const readComment: CommentRead = {
  comment: {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "bob", kind: "user" },
    body: "Hang them higher.",
    created_at: "2026-11-05T00:00:00Z",
    edited_at: null,
    id: COMMENT_ID,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  },
  replies: [],
};

function focusedWords(): string | null | undefined {
  const { activeElement } = document;
  if (activeElement?.matches("body, main") === true) return activeElement.tagName;
  return activeElement?.getAttribute("aria-label") ?? activeElement?.textContent;
}

async function pressRetryWithNoNetwork(retry: HTMLElement, reads: () => number): Promise<void> {
  const user = userEvent.setup();
  const before = reads();
  act(() => onlineManager.setOnline(false));
  act(() => retry.focus());
  for (const _press of [1, 2]) {
    await user.keyboard("{Enter}");
    await afterFrameAndTasks();
    expect(focusedName(retry, "Retry")).toBe("Retry");
    expect(heldNotDisabled(retry as HTMLButtonElement, "Retry")).toBe(true);
    expect(retry).toHaveTextContent("Retrying…");
  }
  expect(reads()).toBe(before);
  await act(async () => onlineManager.setOnline(true));
  await waitFor(() => expect(reads()).toBe(before + 1));
}

test.each([
  ["answers", async () => issue, "a control of the page"],
  ["is refused with a 403", () => Promise.reject(refusal()), "Back to inbox"],
  [
    "is refused with a 404",
    () => Promise.reject(new ApiError(404, { error: "Issue not found" })),
    "Back to inbox",
  ],
] as const)(
  "Retry of an issue that could not be loaded is held with no network, reads once when it is back, and leaves the focus on a control when that read %s",
  async (_ending, answer, landing) => {
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = openOutlinePage({ firstRead: () => Promise.reject(noAnswer()) });
    try {
      const retry = await screen.findByRole("button", { name: "Retry" });
      page.getIssue.mockImplementation(answer);
      await pressRetryWithNoNetwork(retry, () => page.getIssue.mock.calls.length);
      await waitFor(() => expect(screen.queryByText("Retrying…")).toBeNull());
      await afterFrameAndTasks();
      if (landing === "a control of the page") {
        expect(document.activeElement?.matches("main a[href], main button")).toBe(true);
      } else expect(focusedWords()).toBe(landing);
    } finally {
      onlineManager.setOnline(true);
      page.restore();
      stopFocusFixup();
    }
  }
);

for (const network of [true, false]) {
  test.each([
    ["answers", undefined, "Issue tree"],
    ["says that there is no such comment", 404, "Comment not found"],
    ["gives no answer again", 503, "Retry"],
  ] as const)(
    `at a comment's address, Retry of a read with no answer stays, held, ${network ? "while it reads again" : "with no network"}, and leaves the focus on a named place once Dispatch %s`,
    async (_ending, status, landing) => {
      const stopFocusFixup = emulateChromiumFocusFixup();
      const getComment = spyOn(api, "getComment").mockRejectedValue(noAnswer());
      const page = openOutlinePage({ at: `/issues/CORE-1/comments/${COMMENT_ID}` });
      try {
        const retry = await screen.findByRole("button", { name: "Retry" });
        const again = Promise.withResolvers<CommentRead>();
        getComment.mockReturnValue(again.promise);
        const before = getComment.mock.calls.length;
        if (network) {
          await pressHeld(userEvent.setup(), retry, {
            name: "Retry",
            sent: () => getComment.mock.calls.length - before,
          });
          expect(retry).toHaveTextContent("Retrying…");
        } else await pressRetryWithNoNetwork(retry, () => getComment.mock.calls.length);

        await act(async () => {
          if (status === undefined) again.resolve(readComment);
          else again.reject(new ApiError(status, { error: "no such comment" }));
        });
        await waitFor(() => expect(screen.queryByText("Retrying…")).toBeNull());
        await afterFrameAndTasks();
        expect(focusedWords()).toBe(landing);
      } finally {
        onlineManager.setOnline(true);
        page.restore();
        stopFocusFixup();
        getComment.mockRestore();
      }
    }
  );
}

const PLAN = artifact("artifact-plan", "plan-md");
const VERIFICATION = artifact("artifact-verification", VERIFICATION_SLUG);
const WITH_DOCUMENTS: IssueDetails = {
  ...issue,
  artifacts: [SPEC_DOCUMENT, PLAN, VERIFICATION],
  plan_artifact_id: PLAN.id,
  verification_artifact_id: VERIFICATION.id,
};

const ofIssue = <Row extends object>(rows: readonly Row[]) =>
  rows.map((row) => ({ ...row, issue_key: "CORE-1" }));

const planTask: ArtifactBlock = {
  attributes: [],
  from: 0,
  id: "t-lanterns",
  references: { asks: 0, comments: 0 },
  to: 1,
  token: "t-lanterns",
  type: "plan_task",
};

const noThreads = { before: null, remaining: 0, threads: [] };

const REQUESTED_CHANGE: Comment = {
  ...(TWO_THREADS[0] as Comment),
  anchor: {
    artifact_id: SPEC_DOCUMENT.id,
    block_id: null,
    mark_id: "mark-tile",
    orphaned: false,
    quote: "The decision tile.",
    version: 1,
  },
  author: { id: "alice", kind: "user" },
  body: "Name the glaze.",
  created_at: "2026-12-01T09:00:00Z",
  id: "change-tile",
};

const RENAMED = {
  actor: { id: "alice", kind: "user" },
  created_at: "2026-12-02T09:00:00Z",
  id: 7,
  issue_key: "CORE-1",
  notify: false,
  payload: { changed: ["title"], title: "Lanterns on the quay" },
  seq: 7,
  type: "issue.updated",
} as unknown as DispatchEvent;

const ROW_ANSWERS: Partial<Record<keyof typeof api, (id: string) => unknown>> = {
  getArtifactBlocks: (id) => (id === PLAN.id ? [planTask] : []),
  getAsk: (id) => ofIssue(asksOpenBody).find((ask) => ask.id === id),
  getIssueCoverage: () => coverageRead(["lanterns"]),
  getIssueEvents: () => [RENAMED],
  getIssueDecisions: () =>
    decisionsRead([decision("tile", { links: [shaped(specRef("lanterns"))] })]),
  getIssueResults: () => ({
    checks: [check({ block_id: "c-hung" })],
    issue: "CORE-1",
    verification_artifact_id: VERIFICATION.id,
  }),
  listAskThreads: () => noThreads,
  listCommentThreads: () => ({
    ...noThreads,
    threads: TWO_THREADS.slice(0, 1).map((comment) => ({
      comment,
      last_activity_at: comment.created_at,
      replies: [],
    })),
  }),
  listComments: () => ofIssue([...TWO_THREADS, REQUESTED_CHANGE]),
  listHandoffs: () => [
    {
      author: { id: "planner", kind: "session" },
      created_at: "2026-11-25T10:00:00Z",
      id: "handoff-plan",
      issue_key: "CORE-1",
      phase: "plan",
      version: 1,
    } satisfies HandoffSummary,
  ],
  listIssueAsks: () => ofIssue(asksOpenBody),
  listIssueMessages: () => [
    {
      message: {
        author: { id: "alice", kind: "user" },
        body: "The words of message-a.",
        broadcast_id: null,
        created_at: "2026-11-25T10:00:00Z",
        deliveries: [],
        ...messageCorrectionFields(),
        id: "message-a",
        in_reply_to: null,
        issue_key: "CORE-1",
        reply_block: null,
        target: null,
      },
      replies: [],
    } satisfies MessageRead,
  ],
  listMessageThreads: () => noThreads,
  listPriorities: () => prioritiesAnswer([EVALS]),
  listSteps: () => ({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [stepRecord({ id: "run-1" })],
        task: "default",
      },
    ],
  }),
};

const PINNED: UserState = {
  "CORE-1": {
    dismissed: [
      conversationItemId("comment", "head-a"),
      conversationItemId("message", "message-a"),
      conversationItemId("ask", asksOpenBody[1]?.id ?? ""),
      eventItemId(RENAMED),
    ].map(pinnedItemMarker),
    last_read_seq: 0,
    pinned: false,
    seq: 0,
  },
};

const ASKS_APPROVAL: IssueDetails = {
  ...WITH_DOCUMENTS,
  advances: [{ id: EVALS.id, inherited: false }],
  artifacts: [
    {
      ...SPEC_DOCUMENT,
      approval: {
        carries_version: null,
        latest_version: 2,
        state: "awaiting",
      },
    },
    PLAN,
    VERIFICATION,
  ],
};

const PAGE_LINE = "Could not refresh this issue. Showing what was last loaded.";
const DECISIONS_LINE = "Could not refresh the decisions. Showing what was last loaded.";

type MethodName = keyof typeof ROW_ANSWERS;

interface RowRead {
  readonly at: string;
  readonly line?: string;
  readonly method: MethodName;
  readonly part?: string;
  readonly queryKey: readonly unknown[];
  readonly unread: string;
  readonly words: string;
}

const ROWS: RowRead[] = [
  {
    at: "conversation",
    method: "listComments",
    queryKey: ["comments", "CORE-1"],
    unread: STATE_LINES.comments_unreadable,
    words: "The words of head-a.",
  },
  {
    at: "conversation",
    method: "listIssueMessages",
    queryKey: ["issue-messages", "CORE-1"],
    unread: STATE_LINES.messages_unreadable,
    words: "The words of message-a.",
  },
  {
    at: "conversation",
    method: "listIssueAsks",
    queryKey: ["asks", "CORE-1"],
    unread: STATE_LINES.asks_unreadable,
    words: "Who reviews the tile words?",
  },
  {
    at: "spec",
    method: "getIssueCoverage",
    queryKey: ["issue", "CORE-1", "coverage"],
    unread: STATE_LINES.statements_unreadable,
    words: "draws lanterns",
  },
  {
    at: "plan",
    method: "getArtifactBlocks",
    queryKey: ["artifact", PLAN.id, "blocks"],
    unread: STATE_LINES.plan_unreadable,
    words: "No estimate",
  },
  {
    at: "plan",
    method: "listSteps",
    queryKey: ["issue", "CORE-1", "steps"],
    unread: STATE_LINES.steps_unreadable,
    words: "Started Nov 16",
  },
  {
    at: "verification",
    method: "getIssueResults",
    queryKey: ["issue", "CORE-1", "results"],
    unread: STATE_LINES.results_unreadable,
    words: "draws c-hung",
  },
  {
    at: "dashboard",
    method: "listIssueAsks",
    part: DASHBOARD_WORDS.parts.waiting,
    queryKey: ["asks", "CORE-1", "open"],
    unread: DASHBOARD_WORDS.waiting_unreadable,
    words: "Does a reply from here mark the thread read?",
  },
  {
    at: "dashboard",
    method: "listHandoffs",
    part: DASHBOARD_WORDS.parts.phase,
    queryKey: ["handoffs", "CORE-1"],
    unread: ANSWER_LINES.handoffs_unreadable,
    words: "Planning 1",
  },
  {
    at: "decisions",
    line: DECISIONS_LINE,
    method: "getIssueDecisions",
    queryKey: ["decisions", "CORE-1"],
    unread: STATE_LINES.issue_decisions_unreadable,
    words: "The decision tile.",
  },
  {
    at: "decisions",
    line: DECISIONS_LINE,
    method: "listIssueAsks",
    queryKey: ["asks", "CORE-1"],
    unread: STATE_LINES.asks_unreadable,
    words: "Who reviews the tile words?",
  },
  {
    at: "threads",
    method: "listCommentThreads",
    queryKey: commentThreadsQuery("CORE-1").queryKey,
    unread: ANSWER_LINES.threads_unreadable,
    words: "The words of head-a.",
  },
];

const readOf = (method: MethodName) =>
  api[method] as unknown as Mock<(id: string) => Promise<unknown>>;

const answerAgain = (method: MethodName) =>
  readOf(method).mockImplementation(async (id) => ROW_ANSWERS[method]?.(id));

const PAGE_CHOICE = userPreferenceStorageKey("alice", "issue.page");

function openWithRows(view: string, details = false, of = WITH_DOCUMENTS) {
  window.localStorage.setItem(PAGE_CHOICE, "outline");
  const page = openOutlinePage({
    answers: () =>
      (Object.keys(ROW_ANSWERS) as MethodName[]).map((method) => {
        const read = spyOn(api, method);
        answerAgain(method);
        return read;
      }),
    at: `/issues/CORE-1/${view}`,
    details,
    of,
    ...(details ? { pinned: PINNED } : {}),
  });
  trackQueryFetches(page.queryClient);
  act(() =>
    page.queryClient.setQueryData(legionIssueQuery("CORE-1").queryKey, {
      ...planning,
      issue: "CORE-1",
      project: "CORE",
    })
  );
  return {
    ...page,
    restore: () => {
      page.restore();
      window.localStorage.removeItem(PAGE_CHOICE);
    },
    readAgain: (...queryKeys: (readonly unknown[])[]) =>
      act(async () => {
        const cache = page.queryClient.getQueryCache();
        await Promise.allSettled(
          queryKeys.map((queryKey) => cache.find({ exact: true, queryKey })?.fetch())
        );
      }),
  };
}

const shown = () => screen.getByRole("main").textContent ?? "";
const said = () => screen.queryAllByRole("alert").map((alert) => alert.textContent);

test.each(ROWS)(
  "$at keeps its rows under one line while a later $method gets no answer, and gives them up at a refusal until a read answers",
  async ({ at, line = PAGE_LINE, method, queryKey, unread, words }) => {
    const user = userEvent.setup();
    const page = openWithRows(at);
    try {
      await waitFor(() => expect(shown()).toContain(words));
      expect(said()).toEqual([]);

      readOf(method).mockRejectedValue(noAnswer());
      await page.readAgain(queryKey);
      expect(said()).toEqual([`${line}Retry`]);
      expect(shown()).toContain(words);

      answerAgain(method);
      await user.click(screen.getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(said()).toEqual([]));
      expect(shown()).toContain(words);

      for (const ending of [refusal(), noAnswer()]) {
        readOf(method).mockRejectedValue(ending);
        await page.readAgain(queryKey);
        expect(said().map((words) => words?.replace(/Retry$/, ""))).toEqual([unread]);
        expect(shown()).not.toContain(words);
      }

      answerAgain(method);
      await page.readAgain(queryKey);
      expect(said()).toEqual([]);
      expect(shown()).toContain(words);
    } finally {
      page.restore();
    }
  }
);

const ISSUE = ["issue", "CORE-1"] as const;
const COMMENTS = ["comments", "CORE-1"] as const;
const DECISIONS = ["decisions", "CORE-1"] as const;
const QUESTIONS = ["asks", "CORE-1"] as const;
const COVERAGE = [...ISSUE, "coverage"] as const;
const RESULTS = [...ISSUE, "results"] as const;
const STEPS = [...ISSUE, "steps"] as const;
const blocksOf = ({ id }: { readonly id: string }) => ["artifact", id, "blocks"] as const;

type OwnView =
  | "conversation"
  | "dashboard"
  | "decisions"
  | "plan"
  | "spec"
  | "threads"
  | "verification";

const ROWS_OF: Record<"activity" | OwnView, readonly (readonly unknown[])[]> = {
  activity: [
    COMMENTS,
    QUESTIONS,
    ["events", "CORE-1", "history"],
    ["handoffs", "CORE-1"],
    ["issue-messages", "CORE-1"],
    STEPS,
  ],
  conversation: [
    COMMENTS,
    QUESTIONS,
    ["issue-messages", "CORE-1"],
    DECISIONS,
    COVERAGE,
    RESULTS,
    blocksOf(SPEC_DOCUMENT),
    blocksOf(PLAN),
    blocksOf(VERIFICATION),
  ],
  dashboard: [
    [...QUESTIONS, "open"],
    DECISIONS,
    COVERAGE,
    ["me", "replies", "dashboard", "CORE-1"],
    ["handoffs", "CORE-1"],
    [...COMMENTS, { artifact: SPEC_DOCUMENT.id }],
    [...RESULTS, "standing", false],
  ],
  decisions: [QUESTIONS, DECISIONS],
  plan: [blocksOf(SPEC_DOCUMENT), blocksOf(PLAN), STEPS],
  spec: [QUESTIONS, DECISIONS, COVERAGE, RESULTS, blocksOf(SPEC_DOCUMENT), blocksOf(VERIFICATION)],
  threads: [
    commentThreadsQuery("CORE-1").queryKey,
    messageThreadsQuery("CORE-1", "in").queryKey,
    askThreadsQuery("CORE-1").queryKey,
  ],
  verification: [COVERAGE, RESULTS, blocksOf(VERIFICATION)],
};

const OWN_VIEWS = Object.keys(ROWS_OF).filter((part) => part !== "activity") as OwnView[];

const PAGE_READS: ReadonlySet<unknown> = new Set([
  "artifact",
  "asks",
  "comments",
  "decisions",
  "events",
  "handoffs",
  "issue",
  "issue-messages",
  "me",
  "priorities",
  "projects",
]);

const readAlone = (query: Query, queryFn: Query["options"]["queryFn"]) =>
  act(async () => {
    await query.fetch({ ...query.options, queryFn }).catch(() => undefined);
    await afterFrameAndTasks();
  });

// SLOW(>=2s): refuses each read of the whole page alone, and answers it again.
test.each(OWN_VIEWS)(
  "on %s, one refused read takes rows only from the view and the history that it makes, and nothing else from the page",
  async (at) => {
    const page = openWithRows(at, true, ASKS_APPROVAL);
    try {
      const view = () => screen.getByTestId("issue-column").firstElementChild;
      const history = () => screen.getByTestId("issue-history");
      const parts = {
        activity: () => drawnIn(history()),
        elsewhere: () => drawnOutside(view(), history()),
        view: () => drawnIn(view()),
      };
      const words = ROWS.filter((row) => row.at === at).map((row) => row.words);
      await waitFor(() => {
        for (const word of words) expect(shown()).toContain(word);
      });
      await act(afterFrameAndTasks);
      const [before, drawn] = [
        parts.elsewhere(),
        { activity: parts.activity(), view: parts.view() },
      ];
      for (const words of ["Approve", "Request changes", "Waiting on you"])
        expect(before).toContain(words);
      const reads = page.queryClient.getQueryCache().findAll({
        predicate: ({ observers, queryKey: [list, , part], state }) =>
          PAGE_READS.has(list) &&
          part !== "full" &&
          observers.length > 0 &&
          state.data !== undefined,
      });
      const lost: Record<"activity" | "view", string[]> = { activity: [], view: [] };
      const changed: Record<string, readonly string[]> = {};
      for (const read of reads) {
        const { queryFn } = read.options;
        await readAlone(read, () => Promise.reject(refusal()));
        for (const part of ["activity", "view"] as const)
          if (changedLines(drawn[part], parts[part]()).length > 0) lost[part].push(read.queryHash);
        const lines = changedLines(before, parts.elsewhere());
        if (lines.length > 0) changed[read.queryHash] = lines;
        await readAlone(read, () => Promise.reject(noAnswer()));
        if (changedLines(before, parts.elsewhere()).length !== lines.length)
          changed[`${read.queryHash} then with no answer`] = parts.elsewhere();
        await readAlone(read, queryFn);
        const left = changedLines(before, parts.elsewhere());
        if (left.length > 0) changed[`${read.queryHash} answered`] = left;
      }
      expect(changed).toEqual({
        [hashKey(prioritiesQuery().queryKey)]: ["new: Could not load the priorities."],
      });
      for (const part of Object.values(lost)) part.sort();
      expect(lost).toEqual({
        activity: ROWS_OF.activity.map(hashKey).sort(),
        view: ROWS_OF[at].map(hashKey).sort(),
      });
    } finally {
      page.restore();
    }
  }
);

const CHANGE_REQUESTED = NODE_STATE_WORDS.decision.change_requested;

test.each([
  { method: "listComments", queryKey: ["comments", "CORE-1"] },
  { method: "getArtifactBlocks", queryKey: ["artifact", SPEC_DOCUMENT.id, "blocks"] },
] as const)(
  "decisions keeps a requested change and shows no line while the $method that places it is refused",
  async ({ method, queryKey }) => {
    const page = openWithRows("decisions");
    try {
      await waitFor(() => expect(shown()).toContain(CHANGE_REQUESTED));
      readOf(method).mockRejectedValue(refusal());
      await page.readAgain(queryKey);
      expect(said()).toEqual([]);
      expect(shown()).toContain(CHANGE_REQUESTED);
    } finally {
      page.restore();
    }
  }
);

const rowWith = (words: string) => {
  const text = [...screen.getByRole("main").querySelectorAll<HTMLElement>("*")]
    .filter((element) => element.textContent?.includes(words) === true)
    .at(-1);
  const row = text?.closest<HTMLElement>("[data-node-row], a[href], button, [tabindex]");
  if (row === undefined || row === null) throw new Error(`no row says "${words}"`);
  return row;
};

const landedOn = () => {
  const { activeElement } = document;
  if (activeElement === document.body) return "the page body";
  const line = activeElement?.closest<HTMLElement>("[data-failed-read]");
  if (line == null) return activeElement?.getAttribute("aria-label") ?? activeElement?.textContent;
  return `${activeElement?.textContent} of ${within(line).getByRole("alert").textContent}`;
};

function aSaveLands(): void {
  const lands = pressSaveStarts(pressOfSave());
  lands(true);
}

const errorOf = ({ part, unread }: RowRead) => part ?? `Retry of ${unread}`;

test.each(ROWS)(
  "$at hands the focus of a row to the error that takes its place when its $method is refused after a save, and moves no focus with none",
  async (row) => {
    const { at, method, part, queryKey, words } = row;
    const page = openWithRows(at);
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      for (const saves of [false, true]) {
        await waitFor(() => expect(shown()).toContain(words));
        act(() => screen.getByRole("main").querySelector<HTMLElement>("button")?.focus());
        if (saves) act(aSaveLands);
        act(() => rowWith(words).focus());
        await act(afterFrameAndTasks);

        readOf(method).mockRejectedValue(refusal());
        await page.readAgain(queryKey);
        await act(afterFrameAndTasks);
        expect(shown()).not.toContain(words);
        const unsaved = method === "listHandoffs" ? part : "the page body";
        expect(landedOn()).toBe(saves ? errorOf(row) : unsaved);

        answerAgain(method);
        await page.readAgain(queryKey);
      }
    } finally {
      stopFocusFixup();
      page.restore();
    }
  }
);

const VIEWS_OF_TWO_READS = [...new Set(ROWS.map(({ at }) => at))]
  .map((at) => [at, ROWS.filter((row) => row.at === at)] as const)
  .filter(([, reads]) => reads.length > 1);

test.each(VIEWS_OF_TWO_READS)(
  "%s keeps the focus off the page body when its reads are refused together after a save",
  async (at, reads) => {
    const page = openWithRows(at);
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      for (const { words } of reads) await waitFor(() => expect(shown()).toContain(words));
      act(aSaveLands);
      act(() => rowWith(reads[0]?.words ?? "").focus());
      await act(afterFrameAndTasks);

      for (const { method } of reads) readOf(method).mockRejectedValue(refusal());
      await page.readAgain(...reads.map(({ queryKey }) => queryKey));
      await act(afterFrameAndTasks);
      expect(reads.map(errorOf)).toContain(landedOn() ?? "");
    } finally {
      stopFocusFixup();
      page.restore();
    }
  }
);

test.each(
  ROWS.filter(({ queryKey: [list] }) => ["asks", "comments", "issue-messages"].includes(`${list}`))
)(
  "$at gives the rows of its $method up at a refusal beside the facts of the chosen row",
  async ({ at, method, queryKey, unread, words }) => {
    const user = userEvent.setup();
    const page = openWithRows(at, true);
    try {
      await waitFor(() => expect(shown()).toContain(words));
      await user.click(within(screen.getByRole("main")).getByText(words));
      readOf(method).mockRejectedValue(refusal());
      await page.readAgain(queryKey);
      const alerts = within(screen.getByRole("main")).queryAllByRole("alert");
      expect(alerts.map((alert) => alert.textContent)).toEqual([unread]);
      expect(shown()).not.toContain(words);
    } finally {
      page.restore();
    }
  }
);

const contentsEntry = (words: string) =>
  [...document.querySelectorAll<HTMLElement>("[data-contents-entry]")].find(
    (entry) => entry.textContent?.includes(words) === true
  );

test.each([
  {
    lands: "Outline",
    opens: (user: UserEvent) => user.click(screen.getByRole("button", { name: "Outline" })),
    press: "a question in the contents list",
    queryKey: QUESTIONS,
    target: () => contentsEntry("Which reads does the first load send?"),
  },
  {
    lands: "Waiting on you · 4",
    opens: async () => undefined,
    press: "Waiting on you",
    queryKey: [...QUESTIONS, "open"],
    target: () => screen.getByRole("button", { name: /^Waiting on you/ }),
  },
])(
  "$press, pressed while Dispatch refuses the questions, leaves the focus on a control",
  async ({ lands, opens, queryKey, target }) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = openWithRows("conversation", true);
    try {
      await waitFor(() => expect(shown()).toContain("Which reads does the first load send?"));
      readOf("listIssueAsks").mockRejectedValue(refusal());
      await page.readAgain(queryKey);
      await opens(user);
      const control = target();
      if (control === undefined) throw new Error("there is nothing to press");
      await user.click(control);
      await act(afterFrameAndTasks);
      expect(landedOn()).toBe(lands);
    } finally {
      stopFocusFixup();
      page.restore();
    }
  }
);

test("a comment sent while Dispatch refuses the comments brings none of them back", async () => {
  const user = userEvent.setup();
  const page = openWithRows("conversation");
  const sent = answerIssueComments().mockResolvedValue({
    ...(TWO_THREADS[0] as Comment),
    body: "Hang them higher.",
    id: "sent-now",
    issue_key: "CORE-1",
  });
  try {
    await waitFor(() => expect(shown()).toContain("The words of head-a."));
    readOf("listComments").mockRejectedValue(refusal());
    await page.readAgain(COMMENTS);
    await user.click(screen.getByRole("textbox", { name: "Comment" }));
    await user.paste("Hang them higher.");
    await user.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
    await act(afterFrameAndTasks);
    expect(said()).toEqual([STATE_LINES.comments_unreadable]);
    expect(shown()).not.toContain("The words of head-a.");
  } finally {
    page.restore();
  }
});

test("two lost reads of Decisions make one line, whose Retry keeps the focus while it reads and hands it to the error of the read that is refused", async () => {
  const user = userEvent.setup();
  const page = openWithRows("decisions");
  try {
    await waitFor(() => expect(shown()).toContain("The decision tile."));
    await waitFor(() => expect(document.activeElement).toHaveAttribute("data-node-row"));
    const row = document.activeElement;
    const reads = [
      { method: "getIssueDecisions", queryKey: ["decisions", "CORE-1"] },
      { method: "listIssueAsks", queryKey: ["asks", "CORE-1"] },
    ] as const;
    for (const { method, queryKey } of reads) {
      readOf(method).mockRejectedValue(noAnswer());
      await page.readAgain(queryKey);
    }
    expect(said()).toEqual([`${DECISIONS_LINE}Retry`]);
    expect(row).toHaveFocus();

    const again = Promise.withResolvers<unknown>();
    for (const { method } of reads) readOf(method).mockReset().mockReturnValue(again.promise);
    const retry = screen.getByRole<HTMLButtonElement>("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    expect(heldNotDisabled(retry, "Retry")).toBe(true);
    expect(retry).toHaveTextContent("Retrying…");
    await user.keyboard("{Enter}");
    expect(reads.map(({ method }) => readOf(method).mock.calls.length)).toEqual([1, 1]);
    expect(retry).toHaveFocus();

    await act(async () => again.reject(refusal()));
    await waitFor(() =>
      expect(said()).toEqual([STATE_LINES.issue_decisions_unreadable, STATE_LINES.asks_unreadable])
    );
    expect(shown()).not.toContain("The decision tile.");
    expect(screen.getAllByRole("button", { name: "Retry" })).toContain(
      document.activeElement as HTMLElement
    );
  } finally {
    page.restore();
  }
});
