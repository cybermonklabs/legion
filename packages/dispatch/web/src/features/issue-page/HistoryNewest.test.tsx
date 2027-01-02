import { afterEach, beforeEach, expect, type Mock, setSystemTime, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import { nextFrame } from "../../__tests__/frames";
import { installFakeLiveSockets } from "../../__tests__/live-socket-harness";
import { ApiError, api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { liveSocketFor } from "../../api/live-socket";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import type { DispatchEvent, IssueDetails, UserState } from "../../api/types";
import { buildIssuePath } from "../refs/page-routes";
import { DetailsHistory } from "./details-more";
import { HISTORY_NEWEST, historyNewestKey } from "./HistoryNewest";
import { HISTORY_EXCLUDED_TYPES } from "./history-model";
import { DETAILS_ATTRIBUTE, type MarginDrawer, MarginSlotProvider } from "./margin-slot";
import { ANSWER_LINES, CONTROL_LABELS } from "./page-words";
import { FollowingReaderActsProvider } from "./reader-acts";

const KEY = "CORE-1";

const NOON = new Date(2026, 10, 19, 12, 0, 0, 0);

const NEWEST = '[data-testid="issue-history-newest"]';
const WHOLE = '[data-testid="issue-history"]';

const REFRESH_FAILED = "Could not refresh the activity. Showing what was last loaded.";

const REFRESH_RETRY = "Retry loading the activity";

const ISSUE = {
  artifacts: [],
  closed_at: null,
  created_at: "2026-11-18T09:00:00Z",
  key: KEY,
  last_seq: 6,
  status: "in_progress",
  title: "Review the spec",
} as unknown as IssueDetails;

const READ_THROUGH_ALL: UserState = {
  [KEY]: { dismissed: [], last_read_seq: 99999, pinned: false, seq: 0 },
} as unknown as UserState;

function claim(seq: number): DispatchEvent {
  return {
    actor: { id: "planner", kind: "session" },
    created_at: new Date(NOON.getTime() - (20 - seq) * 1000).toISOString(),
    id: seq,
    issue_key: KEY,
    notify: false,
    payload: {},
    seq,
    type: "issue.claimed",
  } as DispatchEvent;
}

interface Log {
  down?: Error;
  events: DispatchEvent[];
}

interface Reads {
  readonly bodies: Mock<typeof api.getHandoffBodies>;
  readonly comments: Mock<typeof api.listComments>;
  readonly events: Mock<typeof api.getIssueEvents>;
  readonly handoffs: Mock<typeof api.listHandoffs>;
  readonly asks: Mock<typeof api.listIssueAsks>;
  readonly steps: Mock<typeof api.listSteps>;
}

let reads: Reads;
let log: Log;

beforeEach(() => {
  setSystemTime(NOON);
  log = { events: [1, 2, 3, 4, 5].map(claim) };
  reads = {
    asks: spyOn(api, "listIssueAsks").mockResolvedValue([]),
    bodies: spyOn(api, "getHandoffBodies").mockResolvedValue({ bodies: [], left: [] }),
    comments: spyOn(api, "listComments").mockResolvedValue([]),
    events: spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) => {
      if (log.down !== undefined && options?.limit === HISTORY_NEWEST) throw log.down;
      const newestFirst = [...log.events].sort((one, other) => other.seq - one.seq);
      const before = options?.before;
      const after = options?.after;
      const kept =
        after !== undefined
          ? newestFirst.filter((event) => event.seq > after).reverse()
          : before !== undefined
            ? newestFirst.filter((event) => event.seq < before)
            : newestFirst;
      return options?.limit === undefined ? kept : kept.slice(0, options.limit);
    }),
    handoffs: spyOn(api, "listHandoffs").mockResolvedValue([]),
    steps: spyOn(api, "listSteps").mockResolvedValue({ issue: KEY, tasks: [] }),
  };
});

afterEach(() => {
  for (const read of Object.values(reads)) read.mockRestore();
  setSystemTime();
});

interface Hold {
  navigate?: NavigateFunction;
  open?: (open: boolean) => void;
}

function DetailsAside({ hold, state }: { hold: Hold; state: UserState }): ReactNode {
  const [open, setOpen] = useState(false);
  hold.open = setOpen;
  hold.navigate = useNavigate();
  const drawer: MarginDrawer = {
    closedByReader: () => false,
    open,
    setOpen,
    setPage: () => undefined,
  };
  return (
    <FollowingReaderActsProvider>
      <MarginSlotProvider drawer={drawer}>
        <aside hidden={!open} {...{ [DETAILS_ATTRIBUTE]: "" }}>
          <DetailsHistory issue={ISSUE} state={state} />
        </aside>
      </MarginSlotProvider>
    </FollowingReaderActsProvider>
  );
}

function drawDetails(path: string, state: UserState = READ_THROUGH_ALL) {
  const sockets = installFakeLiveSockets();
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["agents"], []);
  let newestMounts = 0;
  const count = (records: MutationRecord[]) => {
    for (const record of records) {
      for (const node of [...record.addedNodes, ...record.removedNodes]) {
        if (node instanceof Element && (node.matches(NEWEST) || node.querySelector(NEWEST))) {
          newestMounts += 1;
        }
      }
    }
  };
  const watch = new MutationObserver(count);
  watch.observe(document.body, { childList: true, subtree: true });
  const hold: Hold = {};
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <DetailsAside hold={hold} state={state} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    client,
    hold,
    newestMounts: () => {
      count(watch.takeRecords());
      return newestMounts;
    },
    restore: () => {
      watch.disconnect();
      view.unmount();
      liveSocketFor(client).close();
      client.clear();
      sockets.restore();
    },
  };
}

function seqsIn(selector: string): string[] {
  return [...document.querySelectorAll(`${selector} [data-event-seq]`)].map(
    (entry) => entry.getAttribute("data-event-seq") ?? ""
  );
}

async function frames(count: number): Promise<void> {
  for (let frame = 0; frame < count; frame += 1) await act(nextFrame);
}

function newestReads(): unknown[] {
  return reads.events.mock.calls.filter(([, options]) => options?.limit === HISTORY_NEWEST);
}

function newestBox(): HTMLElement {
  const box = document.querySelector<HTMLElement>(NEWEST);
  if (box === null) throw new Error("Details draws no newest history");
  return box;
}

test("Details open draws the three newest events and Show the history, from one events read of three and no other read", async () => {
  const page = drawDetails(`/issues/${KEY}`);
  try {
    await frames(2);
    expect(reads.events, "Details shut read the events").not.toHaveBeenCalled();

    act(() => page.hold.open?.(true));
    await waitFor(() => expect(seqsIn(NEWEST)).toEqual(["5", "4", "3"]));
    const newest = document.querySelector<HTMLElement>(NEWEST) as HTMLElement;
    expect(within(newest).getByRole("heading", { name: CONTROL_LABELS.history })).toBeDefined();
    expect(
      within(newest).getByRole("button", { name: CONTROL_LABELS.show_history }),
      "the newest history draws no Show the history"
    ).toBeDefined();
    expect(document.querySelector(WHOLE), "the whole history is drawn before it is asked for").toBe(
      null
    );

    await frames(4);
    expect(reads.events.mock.calls).toEqual([
      [KEY, { exclude_types: HISTORY_EXCLUDED_TYPES, limit: HISTORY_NEWEST, order: "desc" }],
    ]);
    expect(
      {
        asks: reads.asks.mock.calls.length,
        bodies: reads.bodies.mock.calls.length,
        comments: reads.comments.mock.calls.length,
        handoffs: reads.handoffs.mock.calls.length,
        steps: reads.steps.mock.calls.length,
      },
      "the newest history read more than its events"
    ).toEqual({ asks: 0, bodies: 0, comments: 0, handoffs: 0, steps: 0 });
  } finally {
    page.restore();
  }
});

test("a refused first read of the three newest says what the whole history says with Retry, which reads the three again and gives the focus to the heading", async () => {
  const answer = reads.events.getMockImplementation();
  let refused = true;
  reads.events.mockImplementation(async (key, options) => {
    if (refused) throw new ApiError(500, { code: "INTERNAL", error: "The events are not there." });
    return (answer as NonNullable<typeof answer>)(key, options);
  });
  const page = drawDetails(`/issues/${KEY}`);
  try {
    act(() => page.hold.open?.(true));
    const newest = within(
      await waitFor(() => document.querySelector<HTMLElement>(NEWEST) as HTMLElement)
    );
    expect(await newest.findByText(ANSWER_LINES.history_unreadable)).toBeDefined();
    expect(newest.queryByText(ANSWER_LINES.loading_history)).toBeNull();
    const before = newestReads().length;
    refused = false;
    await userEvent.setup().click(newest.getByRole("button", { name: CONTROL_LABELS.retry }));
    await waitFor(() => expect(seqsIn(NEWEST)).toEqual(["5", "4", "3"]));
    expect(newestReads()).toHaveLength(before + 1);
    expect(newest.queryByText(ANSWER_LINES.history_unreadable)).toBeNull();
    await waitFor(() =>
      expect(document.activeElement).toBe(
        newest.getByRole("heading", { name: CONTROL_LABELS.history })
      )
    );
  } finally {
    page.restore();
  }
});

test("the line that says what is new takes none of the three newest events' places", async () => {
  const page = drawDetails(`/issues/${KEY}`, {
    [KEY]: { dismissed: [], last_read_seq: 4, pinned: false, seq: 0 },
  } as unknown as UserState);
  try {
    act(() => page.hold.open?.(true));
    await waitFor(() =>
      expect(
        [...document.querySelectorAll(`${NEWEST} ol > li`)].map(
          (line) => line.getAttribute("data-event-seq") ?? line.getAttribute("aria-label")
        ),
        "the line that says what is new took the place of an event"
      ).toEqual(["5", CONTROL_LABELS.history_unread, "4", "3"])
    );
  } finally {
    page.restore();
  }
});

test("Show the history draws the whole history in its place, reads the rest and moves the focus to its heading", async () => {
  const page = drawDetails(`/issues/${KEY}`);
  try {
    act(() => page.hold.open?.(true));
    await waitFor(() => expect(seqsIn(NEWEST)).toEqual(["5", "4", "3"]));

    await userEvent.click(screen.getByRole("button", { name: CONTROL_LABELS.show_history }));

    await waitFor(() => expect(seqsIn(WHOLE)).toEqual(["5", "4", "3", "2", "1"]));
    expect(document.querySelector(NEWEST), "the newest history stays beside the whole one").toBe(
      null
    );
    expect(screen.queryByRole("button", { name: CONTROL_LABELS.show_history })).toBeNull();
    const heading = within(document.querySelector<HTMLElement>(WHOLE) as HTMLElement).getByRole(
      "heading",
      { name: CONTROL_LABELS.history }
    );
    await waitFor(() =>
      expect(document.activeElement, "the press left the focus off the history's heading").toBe(
        heading
      )
    );
    expect(
      reads.events.mock.calls.some(
        ([, options]) =>
          options?.limit !== HISTORY_NEWEST &&
          options?.before === undefined &&
          options?.after === undefined
      ),
      "the whole history read no page of the log"
    ).toBe(true);
    await waitFor(() =>
      expect({
        asks: reads.asks.mock.calls.length > 0,
        comments: reads.comments.mock.calls.length > 0,
        handoffs: reads.handoffs.mock.calls.length > 0,
        steps: reads.steps.mock.calls.length > 0,
      }).toEqual({ asks: true, comments: true, handoffs: true, steps: true })
    );
  } finally {
    page.restore();
  }
});

test("the activity address draws the whole history at once, and it stays drawn at the issue's plain address", async () => {
  const page = drawDetails(buildIssuePath({ key: KEY, kind: "activity" }));
  try {
    await waitFor(() => expect(seqsIn(WHOLE)).toEqual(["5", "4", "3", "2", "1"]));
    expect(page.newestMounts(), "the activity address drew the newest history first").toBe(0);
    expect(newestReads(), "the activity address read the newest three").toEqual([]);

    act(() => page.hold.navigate?.(`/issues/${KEY}`));
    await frames(4);
    expect(seqsIn(WHOLE), "the plain address took the whole history away").toEqual([
      "5",
      "4",
      "3",
      "2",
      "1",
    ]);
    expect(page.newestMounts(), "the plain address drew the newest history again").toBe(0);
    expect(screen.queryByRole("button", { name: CONTROL_LABELS.show_history })).toBeNull();
  } finally {
    page.restore();
  }
});

test("a new event on the issue draws the three newest again", async () => {
  const page = drawDetails(`/issues/${KEY}`);
  try {
    act(() => page.hold.open?.(true));
    await waitFor(() => expect(seqsIn(NEWEST)).toEqual(["5", "4", "3"]));
    expect(newestReads()).toHaveLength(1);

    const arrived = claim(6);
    log.events = [...log.events, arrived];
    await act(async () => refreshQueries(page.client, eventRefreshTargets(arrived, "alice")));

    await waitFor(() => expect(seqsIn(NEWEST)).toEqual(["6", "5", "4"]));
    expect(newestReads(), "the new event did not read the newest three again").toHaveLength(2);
    expect(document.querySelector(WHOLE)).toBe(null);
  } finally {
    page.restore();
  }
});

test("a first read of the newest history that fails says so with its Retry in the list's place, and Retry reads it again", async () => {
  log.down = new Error("the log is down");
  const page = drawDetails(`/issues/${KEY}`);
  try {
    act(() => page.hold.open?.(true));
    const failed = await waitFor(() => within(newestBox()).getByRole("alert"));
    expect(failed).toHaveTextContent(ANSWER_LINES.history_unreadable);
    expect(
      within(newestBox()).queryByText(ANSWER_LINES.loading_history),
      "the failed read still says the history is loading"
    ).toBeNull();
    expect(
      within(newestBox()).getByRole("button", { name: CONTROL_LABELS.show_history })
    ).toBeDefined();
    const retry = within(newestBox()).getByRole("button", { name: CONTROL_LABELS.retry });

    log.down = undefined;
    await userEvent.click(retry);
    await waitFor(() => expect(seqsIn(NEWEST)).toEqual(["5", "4", "3"]));
    expect(within(newestBox()).queryByRole("alert")).toBeNull();
    expect(newestReads(), "Retry did not read the newest three again").toHaveLength(2);
    const heading = within(newestBox()).getByRole("heading", { name: CONTROL_LABELS.history });
    await waitFor(() =>
      expect(document.activeElement, "the answered Retry left the focus on the page").toBe(heading)
    );
  } finally {
    page.restore();
  }
});

test("a refused read of the newest history says so with no Retry", async () => {
  log.down = new ApiError(404, { error: "no such issue" });
  const page = drawDetails(`/issues/${KEY}`);
  try {
    act(() => page.hold.open?.(true));
    const failed = await waitFor(() => within(newestBox()).getByRole("alert"));
    expect(failed).toHaveTextContent(ANSWER_LINES.history_unreadable);
    expect(
      within(newestBox()).queryByRole("button", { name: CONTROL_LABELS.retry }),
      "a refused read offers a Retry that cannot help"
    ).toBeNull();
    expect(within(newestBox()).queryByText(ANSWER_LINES.loading_history)).toBeNull();
  } finally {
    page.restore();
  }
});

test("a failed refresh of the newest history keeps its three events, says so above them, and its Retry reads again", async () => {
  const page = drawDetails(`/issues/${KEY}`);
  try {
    act(() => page.hold.open?.(true));
    await waitFor(() => expect(seqsIn(NEWEST)).toEqual(["5", "4", "3"]));

    log.down = new Error("the log is down");
    const arrived = claim(6);
    log.events = [...log.events, arrived];
    await act(async () => refreshQueries(page.client, eventRefreshTargets(arrived, "alice")));
    await waitFor(() =>
      expect(page.client.getQueryState(historyNewestKey(KEY))?.status).toBe("error")
    );
    const line = await waitFor(() => within(newestBox()).getByRole("alert"));
    expect(line, "a failed refresh did not say so").toHaveTextContent(REFRESH_FAILED);
    expect(seqsIn(NEWEST), "a failed refresh erased the newest events").toEqual(["5", "4", "3"]);
    const list = within(newestBox()).getByRole("list", { name: CONTROL_LABELS.history_list });
    expect(
      line.compareDocumentPosition(list) & Node.DOCUMENT_POSITION_FOLLOWING,
      "the line stands below the events it is about"
    ).toBeTruthy();

    log.down = undefined;
    await userEvent.click(within(newestBox()).getByRole("button", { name: REFRESH_RETRY }));
    await waitFor(() => expect(seqsIn(NEWEST)).toEqual(["6", "5", "4"]));
    expect(within(newestBox()).queryByRole("alert")).toBeNull();
  } finally {
    page.restore();
  }
});
