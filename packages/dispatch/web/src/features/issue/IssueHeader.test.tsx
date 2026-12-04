import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { hashKey, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { realClock, settle, tick } from "../../__tests__/fake-clock";
import {
  COMPOSING,
  KEY_CODE_229,
  pressAsInputMethod,
  pressInputMethodKey,
} from "../../__tests__/input-method-keys";
import { ALICE_DETAILS_KEY, openIssueDetails } from "../../__tests__/issue-details";
import { keptWrites } from "../../__tests__/kept-sends-harness";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { userStateQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { IssueDetails, UserIssueState, UserState } from "../../api/types";
import { patchAnswer } from "../issue-page/issue-fixtures";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import { writesOf } from "../writes/write-store";
import { dueDateControlName } from "./DueDateControl";
import { IssueHeader } from "./IssueHeader";
import { issuePriority } from "./issue-priority";
import { stateForIssue } from "./pins";
import type { IssuePriorityWrite } from "./useIssuePriority";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The issue the header draws: unclaimed, at the root of its project, with no document. */
const issue: IssueDetails = {
  advances: [],
  advances_revision: 0,
  artifacts: [],
  assignee: "alice",
  blocked_by: [],
  children: [],
  claim: null,
  closed_at: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  created_at: "2026-09-24T05:00:00Z",
  created_by: { id: "alice", kind: "user" },
  decisions_artifact_id: "",
  design_gates: [],
  due_date: null,
  external_links: [],
  holder_state: null,
  key: "CORE-1",
  labels: [],
  last_seen: null,
  last_seq: 1,
  number: 1,
  open_asks: [],
  parent: null,
  plan_artifact_id: "",
  primary_artifact_id: "",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  progress: { tasks: null, children: null },
  project: "CORE",
  rank: "U",
  referenced_by_count: 0,
  repo: null,
  resolved_repo: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "in_progress",
  takeable_at: null,
  title: "Pin the issue from its header",
  updated_at: "2026-09-24T06:00:00Z",
  verification_artifact_id: "",
};

/** These rows are about the pin: the header's priority write never runs, and `issue` has none. */
const idlePriorityWrite: IssuePriorityWrite = {
  failed: false,
  pending: false,
  retry: () => undefined,
  shown: issuePriority({ priority: null }),
  stopped: undefined,
  submit: () => undefined,
};

/** The viewer's state of `issue` before the pin: unpinned. */
const unpinnedState = stateForIssue(undefined, issue.key);

/** The viewer's state as Dispatch holds it before the pin. */
const unpinned: UserState = { [issue.key]: unpinnedState };

/** The pin's PUT's answer: Dispatch's state of the issue once it took the pin. */
const pinnedState: UserIssueState = { ...unpinnedState, pinned: true, seq: 1 };

/** The header given the viewer's state of `issue`. */
function Header({ state }: { state: UserIssueState }): ReactNode {
  return (
    <IssueHeader
      documentArtifact={undefined}
      isClosed={false}
      issue={issue}
      priorityWrite={idlePriorityWrite}
      state={state}
    />
  );
}

/** The header as the issue page draws it: given the viewer's state of the issue from the page's
 *  one read of that state (`useIssueDetail`). */
function PageHeader(): ReactNode {
  const userState = useQuery(userStateQuery());
  return <Header state={stateForIssue(userState.data, issue.key)} />;
}

/** `ui` on `client`, signed in as alice, with every read of the viewer's state (`getMyState`) and
 *  the pin's PUT (`pinSave`) held until the test answers it. The header's other reads find no
 *  project default repository, architecture source or subscriber. */
function renderHeader(client: QueryClient, ui: ReactNode) {
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const projects = spyOn(api, "listProjects").mockResolvedValue([]);
  const architectureSources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]);
  const subscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue([]);
  const reads: ReturnType<typeof Promise.withResolvers<UserState>>[] = [];
  const getMyState = spyOn(api, "getMyState").mockImplementation(() => {
    const read = Promise.withResolvers<UserState>();
    reads.push(read);
    return read.promise;
  });
  const pinSave = Promise.withResolvers<UserIssueState>();
  const putIssueState = spyOn(api, "putIssueState").mockReturnValue(pinSave.promise);
  const view = render(ui, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <MarginProvider>{children}</MarginProvider>
        </QueryClientProvider>
      </MemoryRouter>
    ),
  });
  return {
    getMyState,
    pinSave,
    putIssueState,
    q: within(view.container),
    reads,
    unmount: () => {
      view.unmount();
      architectureSources.mockRestore();
      getMyState.mockRestore();
      projects.mockRestore();
      putIssueState.mockRestore();
      subscribers.mockRestore();
    },
    user: userEvent.setup(),
  };
}

// The pin's answer went into the cache under a read of the viewer's state asked while the PUT was
// out, and that read's answer, of the state from before Dispatch took the pin, landed over it: the
// issue read as unpinned again wherever the state was next drawn. Nothing reads the state here,
// as when the reader has left the page, so the pin's settling does not read it again over that.
test("a read of the state asked while the header's pin is out does not put back the unpinned state its answer replaced", async () => {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = renderHeader(client, <Header state={unpinnedState} />);
  try {
    const first = client.fetchQuery(userStateQuery());
    await act(async () => {
      view.reads[0]?.resolve(unpinned);
      await first;
    });
    await view.user.click(view.q.getByRole("button", { name: "Pin issue" }));
    await waitFor(() => expect(view.putIssueState).toHaveBeenCalledTimes(1));
    // While the PUT is out the state is read again; Dispatch has not taken the pin yet.
    act(() => {
      void client.refetchQueries({ queryKey: userStateQuery().queryKey });
    });
    await waitFor(() => expect(view.getMyState).toHaveBeenCalledTimes(2));

    await act(async () => {
      view.pinSave.resolve(pinnedState);
    });
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await act(async () => {
      view.reads[1]?.resolve(unpinned);
      await settle();
    });
    expect(client.getQueryData<UserState>(userStateQuery().queryKey)?.[issue.key]).toEqual(
      pinnedState
    );
  } finally {
    view.unmount();
  }
});

// A refresh of the viewer's state asked while the header's pin was out could reach Dispatch
// before the pin did, and its answer turned the pin back off under the reader's press. The read
// waits for the pin's answer and is asked once it is in, so the header shows what Dispatch holds
// after the pin.
test("a read of the state asked while the header's pin is out waits for its answer, and the header shows what it reads then", async () => {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  // Each read of the state, listed as it calls its function: a read the pin holds is listed
  // before it waits, and one that is not held has asked by then.
  const asked: string[] = [];
  const stopListening = client.onAttempt((queryHash) => {
    if (queryHash === hashKey(userStateQuery().queryKey)) asked.push(queryHash);
  });
  const view = renderHeader(client, <PageHeader />);
  // Dispatch's state once it took the pin, with a read the reader made elsewhere since.
  const after: UserIssueState = { ...pinnedState, last_read_seq: 7 };
  try {
    await waitFor(() => expect(view.getMyState).toHaveBeenCalledTimes(1));
    await act(async () => {
      view.reads[0]?.resolve(unpinned);
    });
    const pin = await view.q.findByRole("button", { name: "Pin issue" });
    expect(pin).toHaveAttribute("aria-pressed", "false");

    await view.user.click(pin);
    await waitFor(() => expect(view.putIssueState).toHaveBeenCalledTimes(1));
    expect(view.q.getByRole("button", { name: "Unpin issue" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );

    await act(async () => {
      void client.invalidateQueries({ queryKey: userStateQuery().queryKey });
    });
    // The refresh is asked, and waits: the state is read once, before the pin.
    await waitFor(() => expect(asked).toHaveLength(2));
    expect(view.getMyState).toHaveBeenCalledTimes(1);
    expect(view.q.getByRole("button", { name: "Unpin issue" })).toHaveAttribute(
      "aria-pressed",
      "true"
    );

    await act(async () => {
      view.pinSave.resolve(pinnedState);
    });
    await waitFor(() => expect(view.getMyState).toHaveBeenCalledTimes(2));
    view.getMyState.mockResolvedValue({ [issue.key]: after });
    await act(async () => {
      view.reads[1]?.resolve({ [issue.key]: after });
    });
    await waitFor(() =>
      expect(client.getQueryData<UserState>(userStateQuery().queryKey)?.[issue.key]).toEqual(after)
    );
    await waitFor(() => expect(client.isMutating()).toBe(0));
    const shown = view.q.getByRole("button", { name: "Unpin issue" });
    expect(shown).toHaveAttribute("aria-pressed", "true");
    expect(shown).toBeEnabled();
  } finally {
    view.unmount();
    stopListening();
  }
});

// A reader typing Chinese, Japanese or Korean drops a candidate with Escape: that Escape is the
// input method's, marked `isComposing`, or sent unmarked with keyCode 229 after the composition's
// end, as Safari sends it (WebKit bug 165004). In the route's and the parent's boxes, which
// Details holds (`HeaderDetails`), it drops nothing and closes nothing; a plain Escape after it
// drops the draft and closes the box. The title's box takes the same keys in the rows below.
test("an input method's Escape in the route's or the parent's box keeps the edit, and a plain Escape ends it", async () => {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = renderHeader(client, <Header state={unpinnedState} />);
  try {
    await openIssueDetails(view.user);
    for (const [opener, name] of [
      [
        () => view.q.getAllByRole("button", { name: "Messages default to no route" })[0],
        "Message route",
      ],
      [() => view.q.getByRole("button", { name: "None, set parent issue" }), "Parent"],
    ] as const) {
      const control = opener();
      if (control === undefined) throw new Error(`the header draws no control that opens ${name}`);
      await view.user.click(control);
      const box = view.q.getByRole("textbox", { name }) as HTMLInputElement;
      await view.user.type(box, "x");
      const draft = box.value;
      pressAsInputMethod(box, "Escape", {
        beforePlain: () => {
          expect(view.q.queryByRole("textbox", { name }), `${name} closed`).toBe(box);
          expect(box.value, `${name} dropped its draft`).toBe(draft);
        },
      });
      expect(view.q.queryByRole("textbox", { name }), `${name} stayed open`).toBeNull();
    }
  } finally {
    view.unmount();
    window.localStorage.removeItem(ALICE_DETAILS_KEY);
  }
});

// The Enter that ends an input method's composition - of Japanese, Chinese or Korean - takes the
// word being composed, and the Escape that cancels one drops it: each is the input method's key
// and no key of the reader's, so the title's editor stays open with its draft and writes nothing.
// Chromium and Firefox mark such a key `isComposing`; Safari sends it after the composition's end,
// unmarked, with keyCode 229 (`inputMethodKey`). A plain key after it still ends the edit: Escape
// puts the issue's title back and writes nothing, and Enter writes the title, once.
test.each([
  ["Enter", "isComposing"],
  ["Enter", "keyCode 229"],
  ["Escape", "isComposing"],
  ["Escape", "keyCode 229"],
] as const)(
  "an %s that ends a composition in the title's editor, marked by %s, leaves the editor open with its draft and writes nothing, and a plain one ends the edit",
  async (key, mark) => {
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
      patchAnswer(issue, input)
    );
    const view = renderHeader(client, <Header state={unpinnedState} />);
    try {
      await view.user.click(view.q.getByRole("heading", { level: 1, name: issue.title }));
      const title = view.q.getByRole("textbox", { name: "Issue title" });
      await view.user.clear(title);
      await view.user.paste("Pin it from the header");
      pressInputMethodKey(title, key, mark === "isComposing" ? COMPOSING : KEY_CODE_229);
      expect(title).toBeInTheDocument();
      expect(title).toHaveValue("Pin it from the header");
      expect(title).toHaveFocus();
      expect(patchIssue).not.toHaveBeenCalled();

      await view.user.keyboard(`{${key}}`);
      expect(view.q.queryByRole("textbox", { name: "Issue title" })).toBeNull();
      if (key === "Escape") {
        expect(view.q.getByRole("heading", { level: 1, name: issue.title })).toBeInTheDocument();
        expect(patchIssue).not.toHaveBeenCalled();
      } else {
        await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
        expect(patchIssue).toHaveBeenCalledWith(
          "CORE-1",
          { title: "Pin it from the header" },
          keyedAttempt
        );
      }
    } finally {
      view.unmount();
      patchIssue.mockRestore();
    }
  }
);

// Details holds the issue's due date beside its repository, its box holding the day the issue is
// due. Dispatch refuses the due date of a closed issue as it refuses its repository
// (`ISSUE_CLOSED`), so a closed issue's box and clear control are disabled.
test("Details holds Due date directly after Repository, and a closed issue's is disabled", async () => {
  for (const isClosed of [false, true]) {
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    const dated: IssueDetails = {
      ...issue,
      due_date: "2026-12-03",
      ...(isClosed ? { closed_at: "2026-11-30T00:00:00Z", status: "done" as const } : {}),
    };
    const view = renderHeader(
      client,
      <IssueHeader
        documentArtifact={undefined}
        isClosed={isClosed}
        issue={dated}
        priorityWrite={idlePriorityWrite}
        state={unpinnedState}
      />
    );
    try {
      const rows = [
        ...view.q.getByTestId("issue-details").querySelectorAll("dl > [data-testid]"),
      ].map((row) => row.getAttribute("data-testid"));
      expect(rows).toContain("issue-details-repository");
      expect(rows.indexOf("issue-details-due-date")).toBe(
        rows.indexOf("issue-details-repository") + 1
      );
      const row = view.q.getByTestId("issue-details-due-date");
      expect(row.querySelector("dt")?.textContent).toBe("Due date");
      const box = within(row).getByLabelText(dueDateControlName(issue.key));
      expect(box).toHaveValue("2026-12-03");
      const clear = within(row).getByRole("button", {
        hidden: true,
        name: `Clear the due date of ${issue.key}`,
      });
      if (isClosed) {
        expect(box, "a closed issue's due date box takes a day").toBeDisabled();
        expect(clear, "a closed issue's due date can be cleared").toBeDisabled();
      } else {
        expect(box).toBeEnabled();
        expect(clear).toBeEnabled();
      }
    } finally {
      view.unmount();
    }
  }
});

test.each([
  ["the issue Status picker, which leaves it to Pending changes while still mounted", "status"],
  [
    "the labels save, which gives no inline and leaves it to Pending changes while its popover is mounted",
    "labels",
  ],
] as const)("a stopped write stays kept for %s", async (_name, field) => {
  jest.useFakeTimers();
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  const view = renderHeader(client, <Header state={unpinnedState} />);
  const user = userOnFakeClock();
  const writes = writesOf(client);
  try {
    if (field === "status") {
      await user.selectOptions(view.q.getByRole("combobox", { name: "Status" }), "todo");
    } else {
      await user.click(view.q.getByRole("button", { name: "Edit labels" }));
      const search = screen.getByRole("combobox", { name: "Search or create label" });
      await user.type(search, "reviewed");
      await user.click(screen.getByRole("option", { name: 'Create "reviewed"' }));
      await user.keyboard("{Escape}");
    }
    await stopTheLateWrite(client);
    const [row] = writes.rows();
    expect(row).toMatchObject({
      claimed: false,
      status: "refused",
    });
    expect(row?.status === "refused" && row.refusal).toBeInstanceOf(SendStoppedError);
    expect(keptWrites()).toEqual([`dispatch.write:${row?.key}`]);
    expect(patchIssue.mock.calls[0]?.[1]).toEqual(
      field === "status" ? { status: "todo" } : { labels: ["reviewed"] }
    );
    if (field === "status") {
      expect(view.q.getByRole("combobox", { name: "Status" })).toHaveValue(issue.status);
    } else {
      // Closing the popover submitted the save; the same control can open it again after the stop.
      await user.click(view.q.getByRole("button", { name: "Edit labels" }));
      expect(screen.getByRole("combobox", { name: "Search or create label" })).toBeInTheDocument();
    }
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    const refused = new ApiError(422, { code: "ISSUE_INPUT", error: "refused" });
    patchIssue.mockRejectedValue(refused);
    const attempts = patchIssue.mock.calls.length;
    act(() => writes.retry(row?.id ?? 0));
    await tick(0);
    expect(patchIssue).toHaveBeenCalledTimes(attempts + 1);
    expect(patchIssue.mock.calls.at(-1)?.[2].key).toBe(row?.key);
    const [retried] = writes.rows();
    expect(retried?.status === "refused" && retried.refusal).toBe(refused);
    act(() => expect(writes.discard(retried?.id ?? 0)).toBe(true));
    expect(keptWrites()).toEqual([]);
  } finally {
    view.unmount();
    listIssues.mockRestore();
    patchIssue.mockRestore();
    realClock();
  }
});
