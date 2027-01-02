import { afterEach, expect, test } from "bun:test";
import type { HandoffSummary } from "@legion/contracts";
import { Button } from "@legion/design/ui";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { DispatchQueryClient } from "../../api/query-client";
import { InboxAskWrites } from "../../features/inbox/InboxAskWrites";
import { inboxRowOf } from "../../features/inbox/list-row";
import {
  handoffTitle,
  type ThreadsRow,
  threadsRowId,
} from "../../features/issue-threads/handoff-rows";
import { replyRow } from "../../features/threads/replies-fixture";
import { useKeymap, useKeymapScope } from "../../hooks/keymap";
import { useAddressNavigate, useNavigationState, usePageAddress } from "../../lib/page-address";
import { KeymapProvider } from "../KeymapProvider";
import {
  type ListAddress,
  ListPane,
  type ListPaneState,
  type Placement,
  type ReadingItem,
  type RowFacts,
} from "./ListPane";
import type { SendHoldInput } from "./own-send-landing";

const NEW_THREAD = "new-thread";

const HANDOFF: HandoffSummary = {
  author: { id: "s-implementer", kind: "session", origin: { session_title: "Implementer" } },
  created_at: "2026-10-12T02:00:00Z",
  id: "h-1",
  issue_key: "CORE-1",
  phase: "test",
  version: 1,
};

const ROWS: readonly ThreadsRow[] = [
  { kind: "thread", thread: replyRow("t-1", { subject: "First thread" }) },
  { kind: "handoff", handoff: HANDOFF },
  { kind: "thread", thread: replyRow("t-2", { subject: "Second thread" }) },
];

const [FIRST, HANDED, LAST] = ROWS.map(threadsRowId) as [string, string, string];

const UNLISTED: ThreadsRow = {
  kind: "thread",
  thread: replyRow("t-9", { subject: "A thread past the loaded page" }),
};

const UNLISTED_ID = threadsRowId(UNLISTED);

const NO_FACTS: RowFacts = { answers: false, copyOpens: false, options: 0, replies: false };

const THREAD_FACTS: RowFacts = { ...NO_FACTS, replies: true };

const NO_SEND_HOLD: SendHoldInput<ThreadsRow> = {
  askWrites: [],
  composerSends: [],
  sendOf: () => undefined,
  threadOfSend: () => undefined,
};

interface EntryMarks {
  readonly automatic?: true;
  readonly overList?: true;
}

function useThreadsAddress(): ListAddress {
  const { search } = usePageAddress();
  const marks = (useNavigationState() ?? {}) as EntryMarks;
  const navigate = useAddressNavigate();
  const item = new URLSearchParams(search).get("item") ?? undefined;
  const automatic = marks.automatic === true;
  const overList = marks.overList === true;
  return {
    automatic,
    item,
    overList,
    write: (id, how) => {
      const next: EntryMarks =
        how === "push"
          ? { overList: true }
          : id === undefined
            ? {}
            : {
                ...(how === "column-default" ? { automatic: true as const } : {}),
                ...(overList ? { overList: true as const } : {}),
              };
      if (
        id === item &&
        (next.automatic === true) === automatic &&
        (next.overList === true) === overList
      ) {
        return;
      }
      navigate(id === undefined ? "/" : `/?item=${encodeURIComponent(id)}`, {
        replace: how !== "push",
        state: Object.keys(next).length === 0 ? undefined : next,
      });
    },
  };
}

function controlsOf(list: ListPaneState<ThreadsRow>): ReactNode {
  return (
    <Button
      data-control="new-thread"
      onClick={(event) => list.openWithoutRow(NEW_THREAD, event.currentTarget)}
    >
      New thread
    </Button>
  );
}

function listBody(
  list: ListPaneState<ThreadsRow>,
  placed: Placement<ThreadsRow, undefined>
): ReactNode {
  return (
    <section aria-label="Threads list" ref={list.refs.listScroller}>
      {list.viewportAnchor(
        <ul>
          {placed.drawn.map(({ row }) => {
            const id = threadsRowId(row);
            return (
              <li data-inbox-row={id} key={id} tabIndex={-1}>
                {row.kind === "handoff"
                  ? handoffTitle(row.handoff)
                  : row.kind === "thread"
                    ? row.thread.subject
                    : id}
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}

function jumpToLatestOf(list: ListPaneState<ThreadsRow>): ReactNode {
  return <Button onClick={() => list.focusRow(LAST)}>Jump to latest</Button>;
}

function paneOf(list: ListPaneState<ThreadsRow>): ReactNode {
  const id = list.paneId;
  if (id === undefined) return null;
  return (
    <div data-testid="inbox-pane-scroller" tabIndex={-1}>
      {id === NEW_THREAD ? (
        <>
          <p>Write a new thread</p>
          <Button onClick={() => list.closeWithoutRow()}>Cancel</Button>
        </>
      ) : (
        <p>{`Reading ${id}`}</p>
      )}
    </div>
  );
}

function subjectOf(list: ListPaneState<ThreadsRow>): ThreadsRow | ReadingItem | undefined {
  if (list.paneId === NEW_THREAD) {
    return { id: NEW_THREAD, kind: "item", owner: { issue: { key: "CORE-1", title: "Core" } } };
  }
  return list.paneId === UNLISTED_ID ? UNLISTED : undefined;
}

function ThreadsTabStub({
  active,
  opensUnlisted,
}: {
  active: boolean;
  opensUnlisted: boolean;
}): ReactNode {
  return (
    <ListPane<ThreadsRow>
      aboveList={jumpToLatestOf}
      active={active}
      address={useThreadsAddress()}
      answerKeysReach="list"
      backLabel="Back to the issue's threads"
      candidates={ROWS}
      composing={false}
      documentAddress={() => undefined}
      facts={(row) => (row.kind === "handoff" ? NO_FACTS : THREAD_FACTS)}
      head={controlsOf}
      idOf={threadsRowId}
      keymapScope="threads"
      label="Issue threads"
      list={listBody}
      opensUnlisted={opensUnlisted}
      pane={paneOf}
      ready
      readingHead={inboxRowOf}
      search={{ field: () => null, label: "Search threads" }}
      sendHold={NO_SEND_HOLD}
      stillListed={(id) => ROWS.some((row) => threadsRowId(row) === id)}
      subject={subjectOf}
    />
  );
}

function IssuePriorityKeys({ pressed }: { pressed: string[] }): ReactNode {
  useKeymapScope("issue");
  useKeymap("issue", [
    {
      effect: "moves nothing",
      id: "priority",
      keys: ["0", "1", "2", "3"],
      label: "Set the priority",
      run: (event) => pressed.push(event.key),
    },
  ]);
  return null;
}

function AddressProbe(): ReactNode {
  const { search } = usePageAddress();
  return <output data-testid="address">{search}</output>;
}

const viewport = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
  innerWidth: number;
};

const startWidth = viewport.innerWidth;

afterEach(() => {
  viewport.happyDOM.setViewport({ width: startWidth });
});

function renderTab({
  at = "/",
  opensUnlisted = true,
  width,
}: {
  at?: string;
  opensUnlisted?: boolean;
  width: number;
}) {
  viewport.happyDOM.setViewport({ width });
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const pressed: string[] = [];
  const tree = (active: boolean) => (
    <MemoryRouter initialEntries={[at]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <IssuePriorityKeys pressed={pressed} />
          <InboxAskWrites>
            <ThreadsTabStub active={active} opensUnlisted={opensUnlisted} />
          </InboxAskWrites>
          <AddressProbe />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(true));
  return {
    pressed,
    setActive: (active: boolean) => view.rerender(tree(active)),
    unmount: view.unmount,
  };
}

function row(id: string): HTMLElement {
  const found = document.querySelector<HTMLElement>(`[data-inbox-row="${CSS.escape(id)}"]`);
  if (found === null) throw new Error(`no row ${id}`);
  return found;
}

function reading(): string | null {
  return screen.queryByTestId("inbox-pane-scroller")?.textContent ?? null;
}

test("beside the list the tab's rows and pane draw, j and k move the open row, and a hidden tab runs no key", async () => {
  const user = userEvent.setup();
  const tab = renderTab({ width: 1440 });
  try {
    await waitFor(() => expect(reading()).toBe(`Reading ${FIRST}`));
    expect(screen.getByRole("region", { name: "Threads list" })).toBeInTheDocument();
    expect(row(HANDED)).toHaveTextContent("Test handoff, version 1");

    act(() => row(FIRST).focus());
    await user.keyboard("j");
    await waitFor(() => expect(reading()).toBe(`Reading ${HANDED}`));
    expect(row(HANDED)).toHaveFocus();
    await user.keyboard("j");
    await waitFor(() => expect(reading()).toBe(`Reading ${LAST}`));
    await user.keyboard("k");
    await waitFor(() => expect(reading()).toBe(`Reading ${HANDED}`));

    tab.setActive(false);
    await user.keyboard("j");
    await user.keyboard("2");
    expect(reading()).toBe(`Reading ${HANDED}`);
    expect(row(HANDED)).toHaveFocus();
    expect(tab.pressed).toEqual(["2"]);

    tab.setActive(true);
    await user.keyboard("j");
    await waitFor(() => expect(reading()).toBe(`Reading ${LAST}`));
  } finally {
    tab.unmount();
  }
});

test("with answerKeysReach list a digit in the list, the pane or the body sets no priority, and one on the head still does", async () => {
  const user = userEvent.setup();
  const tab = renderTab({ width: 1440 });
  try {
    await waitFor(() => expect(reading()).toBe(`Reading ${FIRST}`));
    act(() => row(FIRST).focus());
    await user.keyboard("2");
    act(() => screen.getByTestId("inbox-pane-scroller").focus());
    await user.keyboard("3");
    act(() => (document.activeElement as HTMLElement | null)?.blur());
    expect(document.activeElement).toBe(document.body);
    await user.keyboard("1");
    expect(tab.pressed).toEqual([]);

    act(() => screen.getByRole("button", { name: "New thread" }).focus());
    await user.keyboard("2");
    expect(tab.pressed).toEqual(["2"]);
  } finally {
    tab.unmount();
  }
});

test("with opensUnlisted an address naming an item the list does not hold opens that item, where without it the first row opens", async () => {
  const unlisted = renderTab({ at: `/?item=${encodeURIComponent(UNLISTED_ID)}`, width: 1440 });
  try {
    await waitFor(() => expect(reading()).toBe(`Reading ${UNLISTED_ID}`));
    await afterFrameAndTasks();
    expect(reading()).toBe(`Reading ${UNLISTED_ID}`);
    expect(screen.getByTestId("address")).toHaveTextContent(
      `?item=${encodeURIComponent(UNLISTED_ID)}`
    );
  } finally {
    unlisted.unmount();
  }

  const listedOnly = renderTab({
    at: `/?item=${encodeURIComponent(UNLISTED_ID)}`,
    opensUnlisted: false,
    width: 1440,
  });
  try {
    await waitFor(() => expect(reading()).toBe(`Reading ${FIRST}`));
  } finally {
    listedOnly.unmount();
  }
});

test("openWithoutRow opens New thread with no row, and closeWithoutRow hands the focus back to New thread", async () => {
  const user = userEvent.setup();
  const tab = renderTab({ width: 1440 });
  try {
    await waitFor(() => expect(reading()).toBe(`Reading ${FIRST}`));
    await user.click(screen.getByRole("button", { name: "New thread" }));
    await waitFor(() => expect(reading()).toContain("Write a new thread"));
    expect(screen.getByTestId("address")).toHaveTextContent(`?item=${NEW_THREAD}`);

    await user.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(reading()).toBe(`Reading ${FIRST}`));
    expect(screen.getByRole("button", { name: "New thread" })).toHaveFocus();
  } finally {
    tab.unmount();
  }
});

test("aboveList draws above the list, and its Jump to latest focuses the newest row through focusRow", async () => {
  const user = userEvent.setup();
  const tab = renderTab({ width: 1440 });
  try {
    await waitFor(() => expect(reading()).toBe(`Reading ${FIRST}`));
    await user.click(screen.getByRole("button", { name: "Jump to latest" }));
    expect(row(LAST)).toHaveFocus();
  } finally {
    tab.unmount();
  }
});

test("in one column Enter opens the focused row in the reading view, and Escape returns to that row", async () => {
  const user = userEvent.setup();
  const tab = renderTab({ width: 800 });
  try {
    await waitFor(() => expect(row(FIRST)).toBeInTheDocument());
    expect(reading()).toBeNull();
    act(() => row(FIRST).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(reading()).toBe(`Reading ${FIRST}`));
    expect(screen.getByRole("button", { name: "Back to the issue's threads" })).toBeInTheDocument();

    await user.keyboard("{Escape}");
    await waitFor(() => expect(reading()).toBeNull());
    await waitFor(() => expect(row(FIRST)).toHaveFocus());
  } finally {
    tab.unmount();
  }
});

test("in a wide window whose box cannot hold the list and the pane, the rows draw one at a time and Enter reads the focused row in the list's place", async () => {
  const user = userEvent.setup();
  const measured = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientWidth");
  Object.defineProperty(HTMLElement.prototype, "clientWidth", {
    configurable: true,
    get: () => 792,
  });
  const tab = renderTab({ width: 1440 });
  try {
    await waitFor(() => expect(row(FIRST)).toBeInTheDocument());
    await act(afterFrameAndTasks);
    expect(reading()).toBeNull();
    act(() => row(FIRST).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(reading()).toBe(`Reading ${FIRST}`));
    expect(screen.getByRole("button", { name: "Back to the issue's threads" })).toBeInTheDocument();
  } finally {
    tab.unmount();
    if (measured === undefined) Reflect.deleteProperty(HTMLElement.prototype, "clientWidth");
    else Object.defineProperty(HTMLElement.prototype, "clientWidth", measured);
  }
});
