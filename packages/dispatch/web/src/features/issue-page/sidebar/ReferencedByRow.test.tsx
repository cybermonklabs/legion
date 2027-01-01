import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { hashKey, QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { graphNode, referencedByPageAt } from "../../../__tests__/graph-fixture";
import { heldNotDisabled } from "../../../__tests__/held-press";
import { ApiError, api } from "../../../api/client";
import { accessChangeReads } from "../../../api/event-refresh";
import { owesRefresh, refreshQueries } from "../../../api/query-refresh";
import type { GraphEdge, GraphReferences } from "../../../api/types";
import { linkText } from "../../../theme/shell-classes";
import { IssueReferencedBy } from "../../refs/IssueReferencedBy";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import type { ReferencedByPage } from "../../refs/referenced-by-pages";
import { buildDispatchReference } from "../../refs/routes";
import { emulateChromiumFocusFixup } from "../chromium-focus-fixup";
import { referencedByControlName } from "../details-names";
import { settleFocus } from "../issue-fixtures";
import { type MarginDrawer, MarginSlotProvider } from "../margin-slot";
import { NoTooltips } from "../NoTooltips";
import { CONTROL_LABELS } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import { SHOW_MORE, showMoreName } from "../show-more-fixture";
import {
  appClient,
  focusPastStaleness,
  refocus,
  restoreWindowFocus,
} from "../window-focus-fixture";
import { ReferencedByRow } from "./ReferencedByRow";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const NOTHING_REFERENCES: GraphReferences = {
  edges: [],
  node: graphNode({
    id: "CORE-1",
    issue_key: "CORE-1",
    kind: "issue",
    ref: buildDispatchReference({ key: "CORE-1", kind: "issue" }),
  }),
};

const WAITER_REFERENCES: GraphReferences = {
  ...NOTHING_REFERENCES,
  edges: [
    {
      created_at: "2026-10-26T00:00:00Z",
      direction: "in",
      excerpt: { text: "Ship the release" },
      kind: "blocked_by",
      node: graphNode({
        id: "CORE-5",
        issue_key: "CORE-5",
        kind: "issue",
        ref: buildDispatchReference({ key: "CORE-5", kind: "issue" }),
      }),
      source_seq: 4,
    },
  ],
};

function answerReferencedBy(read: () => Promise<GraphReferences>) {
  const page = spyOn(api, "getReferencedByPage").mockImplementation(() =>
    read().then((answer) => referencedByPageAt(answer.node, answer.edges ?? []))
  );
  const count = spyOn(api, "getReferencedByCount").mockImplementation(() =>
    read().then((answer) => ({ count: answer.edges?.length ?? 0 }))
  );
  return {
    count,
    page,
    restore: () => {
      page.mockRestore();
      count.mockRestore();
    },
  };
}

function readFailure(): ApiError {
  return new ApiError(500, { code: "INTERNAL", error: "read failed" });
}

function rowQueryClient(): QueryClient {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  for (const key of ["CORE-1", "CORE-2", "CORE-3", "CORE-5"]) {
    queryClient.setQueryData(["issue-summary", key], {
      documents: [],
      key,
      project: "CORE",
      status: "in_progress",
      title: `${key}'s title`,
    });
  }
  return queryClient;
}

const OPEN_DRAWER: MarginDrawer = {
  closedByReader: () => false,
  open: true,
  setOpen: () => undefined,
  setPage: () => undefined,
};

function renderRow(queryClient = rowQueryClient(), beside?: ReactNode) {
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <MarginSlotProvider drawer={OPEN_DRAWER}>
          <NoTooltips>
            {beside}
            <ReferencedByRow issueKey="CORE-1" reading />
          </NoTooltips>
        </MarginSlotProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, unmount: view.unmount };
}

function queryReferencedByList(): HTMLElement | null {
  return screen.queryAllByRole("region", { name: PROPERTY_LABELS.referenced_by }).at(-1) ?? null;
}

function referencedByList(): Promise<HTMLElement> {
  return waitFor(() => {
    const list = queryReferencedByList();
    if (list === null) throw new Error("Details draws no Referenced by list");
    return list;
  });
}

// If this test fails because it is brittle, delete it.
test("Referenced by's control is in the page's palette, opens the list and reads the count", async () => {
  const user = userEvent.setup();
  const lists = answerReferencedBy(async () => NOTHING_REFERENCES);
  const { unmount } = renderRow();

  try {
    const toggle = await screen.findByRole("button", { name: referencedByControlName(undefined) });
    expect(
      toggle.closest('[data-palette="page"]'),
      "Referenced by's control is not drawn in the page's palette, whose ink it takes"
    ).not.toBeNull();
    for (const token of linkText.split(" ")) {
      expect(toggle, "Referenced by's control is in the application's link blue").not.toHaveClass(
        token
      );
    }
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    await user.click(toggle);
    expect(toggle, "Referenced by's control does not say the list is open").toHaveAttribute(
      "aria-expanded",
      "true"
    );
    const list = await referencedByList();
    expect(toggle, "Referenced by's control names no list it opens").toHaveAttribute(
      "aria-controls",
      list.id
    );
    expect(
      await screen.findByRole("button", { name: referencedByControlName(0) }),
      "Referenced by's control does not read the rows of the list it opened"
    ).toBe(toggle);
  } finally {
    unmount();
    lists.restore();
  }
});

interface HeldRead<T> {
  readonly promise: Promise<T>;
  readonly reject: (reason: unknown) => void;
  readonly resolve: (value: T) => void;
}

function citingComment(n: number): GraphEdge {
  const id = `44444444-4444-4444-8444-${String(n).padStart(12, "0")}`;
  return {
    created_at: "2026-10-26T00:00:00Z",
    direction: "in",
    excerpt: { text: `Comment ${n} cites the issue.` },
    kind: "mentions",
    node: graphNode({
      id,
      issue_key: "CORE-2",
      kind: "comment",
      project: "CORE",
      ref: `dispatch://CORE-2/comment/${id}`,
    }),
    source_seq: n,
  };
}

const CITING_COMMENTS = Array.from({ length: 45 }, (_, index) => citingComment(index + 1));

function countedReferencedBy(held?: number) {
  const user = userEvent.setup();
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const countKey = ["referenced-by-count", reference, "details"];
  const pagesKey = ["referenced-by", reference, "details"];
  const list: { rows: readonly GraphEdge[] } = { rows: CITING_COMMENTS };
  const pageAt = (offset: number) => referencedByPageAt(NOTHING_REFERENCES.node, list.rows, offset);
  const heldPages = new Map<number, HeldRead<ReferencedByPage>>();
  let heldCount: HeldRead<{ count: number }> | undefined;
  const page = spyOn(api, "getReferencedByPage").mockImplementation((query) => {
    const offset = query.offset ?? 0;
    const hold = heldPages.get(offset);
    heldPages.delete(offset);
    return hold?.promise ?? Promise.resolve(pageAt(offset));
  });
  const count = spyOn(api, "getReferencedByCount").mockImplementation(() => {
    const hold = heldCount;
    heldCount = undefined;
    return hold?.promise ?? Promise.resolve({ count: list.rows.length });
  });
  const queryClient = rowQueryClient();
  const mountRead = held === undefined ? undefined : Promise.withResolvers<{ count: number }>();
  heldCount = mountRead;
  if (held !== undefined) queryClient.setQueryData(countKey, { count: held });
  const { unmount } = renderRow(queryClient);
  const controlName = new RegExp(`^${PROPERTY_LABELS.referenced_by}`, "u");
  const control = () => screen.getByRole("button", { name: controlName });
  const region = () => queryReferencedByList();
  const drawn = () => [...(region()?.querySelectorAll("ul > li > ul > li") ?? [])];
  return {
    count,
    countKey,
    drawn,
    firstRow: () => drawn()[0]?.textContent?.match(/(Comment|Block) \S+/u)?.[0],
    holdCount: () => {
      heldCount = Promise.withResolvers<{ count: number }>();
      return heldCount;
    },
    holdPage: (offset: number) => {
      const hold = Promise.withResolvers<ReferencedByPage>();
      heldPages.set(offset, hold);
      return hold;
    },
    list,
    margin: () => control().textContent,
    mountRead,
    page,
    pageAt,
    queryClient,
    readCountAlone: () =>
      act(() => refreshQueries(queryClient, [{ exact: true, queryKey: countKey }])),
    readPagesAgain: () =>
      act(async () => void queryClient.refetchQueries({ exact: true, queryKey: pagesKey })),
    readsOut: () =>
      queryClient.isFetching({ exact: true, queryKey: pagesKey }) +
      queryClient.isFetching({ exact: true, queryKey: countKey }),
    restore: () => {
      unmount();
      page.mockRestore();
      count.mockRestore();
    },
    showMore: () => {
      const shown = region();
      return shown === null
        ? null
        : (within(shown).queryByRole("button", { name: SHOW_MORE })?.textContent ?? null);
    },
    toggle: async () => {
      await user.click(await screen.findByRole("button", { name: controlName }));
    },
  };
}

const LATE_CITATION: GraphEdge = {
  ...citingComment(0),
  excerpt: { block_id: "b0", text: "Block b0 of the notes cites the issue." },
  node: graphNode({
    block_id: "b0",
    document: "dispatch://CORE-3/artifact/notes-md",
    id: "CORE-3/notes-md#b0",
    issue_key: "CORE-3",
    kind: "block",
    project: "CORE",
    ref: "dispatch://CORE-3/artifact/notes-md#b-b0",
  }),
};

test("Referenced by's control names the count that answers before the list's first page, and Show more names the rows left once the page is drawn", async () => {
  const details = countedReferencedBy();
  try {
    const first = details.holdPage(0);
    const count = details.holdCount();
    await details.toggle();
    await waitFor(() => expect(details.count).toHaveBeenCalledTimes(1));
    expect(details.margin()).toBe(referencedByControlName(undefined));
    expect(details.showMore()).toBeNull();

    await act(async () => count.resolve({ count: 45 }));
    await waitFor(() => expect(details.margin()).toBe(referencedByControlName(45)));
    expect(details.showMore()).toBeNull();
    await act(async () => first.resolve(details.pageAt(0)));
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(25)));
    expect(details.margin()).toBe(referencedByControlName(45));
  } finally {
    details.restore();
  }
});

test("Referenced by's control and Show more name no number while the count read sent with the first page is out, then both name its answer", async () => {
  const details = countedReferencedBy();
  try {
    const count = details.holdCount();
    await details.toggle();
    await waitFor(() => expect(details.drawn()).toHaveLength(20));
    expect(details.showMore()).toBe(CONTROL_LABELS.show_more);
    expect(details.margin()).toBe(referencedByControlName(undefined));

    await act(async () => count.resolve({ count: 45 }));
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(25)));
    expect(details.margin()).toBe(referencedByControlName(45));
  } finally {
    details.restore();
  }
});

test("Referenced by's control and Show more keep their number while a refresh of the count alone is out, then name its answer, and no page is read", async () => {
  const details = countedReferencedBy();
  try {
    await details.toggle();
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(25)));
    expect(details.margin()).toBe(referencedByControlName(45));

    const count = details.holdCount();
    await details.readCountAlone();
    await waitFor(() => expect(details.count).toHaveBeenCalledTimes(2));
    expect(details.showMore()).toBe(showMoreName(25));
    expect(details.margin()).toBe(referencedByControlName(45));
    await act(async () => count.resolve({ count: 46 }));
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(26)));
    expect(details.margin()).toBe(referencedByControlName(46));
    expect(details.page).toHaveBeenCalledTimes(1);
  } finally {
    details.restore();
  }
});

test("Referenced by's control and Show more name no count read sent before the first page's read, and name the one more count read sent after it", async () => {
  const details = countedReferencedBy();
  try {
    await details.toggle();
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(25)));

    const early = details.holdCount();
    await details.readCountAlone();
    await waitFor(() => expect(details.count).toHaveBeenCalledTimes(2));
    details.list.rows = [LATE_CITATION, ...CITING_COMMENTS];
    const later = details.holdCount();
    await details.readPagesAgain();
    await waitFor(() => expect(details.firstRow()).toBe("Block b0"));
    expect(details.count).toHaveBeenCalledTimes(2);
    expect(details.showMore()).toBe(CONTROL_LABELS.show_more);
    expect(details.margin()).toBe(referencedByControlName(undefined));

    await act(async () => early.resolve({ count: 45 }));
    await waitFor(() =>
      expect(details.queryClient.getQueryData<{ count: number }>(details.countKey)?.count).toBe(45)
    );
    expect(details.showMore()).toBe(CONTROL_LABELS.show_more);
    expect(details.margin()).toBe(referencedByControlName(undefined));
    await waitFor(() => expect(details.count).toHaveBeenCalledTimes(3));

    await act(async () => later.resolve({ count: 46 }));
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(26)));
    expect(details.margin()).toBe(referencedByControlName(46));
    await waitFor(() => expect(details.readsOut()).toBe(0));
    expect(details.count).toHaveBeenCalledTimes(3);
  } finally {
    details.restore();
  }
});

test("Referenced by's control and Show more name a count that answers before the refreshed first page beside the rows held, and keep it as the new rows are drawn", async () => {
  const details = countedReferencedBy();
  try {
    await details.toggle();
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(25)));

    details.list.rows = [LATE_CITATION, ...CITING_COMMENTS];
    const first = details.holdPage(0);
    await details.readPagesAgain();
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(26)));
    expect(details.margin()).toBe(referencedByControlName(46));
    expect(details.firstRow()).toBe("Comment 1");

    await act(async () => first.resolve(details.pageAt(0)));
    await waitFor(() => expect(details.firstRow()).toBe("Block b0"));
    expect(details.showMore()).toBe(showMoreName(26));
    expect(details.margin()).toBe(referencedByControlName(46));
    expect(details.count).toHaveBeenCalledTimes(2);
  } finally {
    details.restore();
  }
});

test("Referenced by's control and Show more name no number after the first page's count read fails, and name the count of a later first page's read", async () => {
  const details = countedReferencedBy();
  try {
    details.count.mockRejectedValueOnce(readFailure());
    await details.toggle();
    await waitFor(() =>
      expect(details.queryClient.getQueryState(details.countKey)?.status).toBe("error")
    );
    await waitFor(() => expect(details.drawn()).toHaveLength(20));
    expect(details.showMore()).toBe(CONTROL_LABELS.show_more);
    expect(details.margin()).toBe(referencedByControlName(undefined));
    await waitFor(() => expect(details.readsOut()).toBe(0));
    expect(details.count).toHaveBeenCalledTimes(1);

    await details.readPagesAgain();
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(25)));
    expect(details.margin()).toBe(referencedByControlName(45));
  } finally {
    details.restore();
  }
});

test("Referenced by's control and Show more name no number beside a refreshed first page whose count read fails, until a window focus reads the count again", async () => {
  const details = countedReferencedBy();
  try {
    await details.toggle();
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(25)));

    details.list.rows = [LATE_CITATION, ...CITING_COMMENTS];
    const failing = details.holdCount();
    await details.readPagesAgain();
    await waitFor(() => expect(details.firstRow()).toBe("Block b0"));
    expect(details.showMore()).toBe(CONTROL_LABELS.show_more);
    expect(details.margin()).toBe(referencedByControlName(undefined));
    await act(async () => failing.reject(readFailure()));
    await waitFor(() =>
      expect(details.queryClient.getQueryState(details.countKey)?.status).toBe("error")
    );
    expect(details.showMore()).toBe(CONTROL_LABELS.show_more);
    expect(details.margin()).toBe(referencedByControlName(undefined));
    expect(details.count).toHaveBeenCalledTimes(2);

    await act(() => refocus(details.queryClient));
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(26)));
    expect(details.margin()).toBe(referencedByControlName(46));
    expect(details.count).toHaveBeenCalledTimes(3);
  } finally {
    restoreWindowFocus();
    details.restore();
  }
});

test("Referenced by's control names a held count beside a first page read after it only once the count read sent with that page answers", async () => {
  const details = countedReferencedBy(30);
  try {
    await waitFor(() => expect(details.count).toHaveBeenCalledTimes(1));
    expect(details.margin(), "the mount's count read is out").toBe(referencedByControlName(30));
    const count = details.holdCount();
    await details.toggle();
    await waitFor(() => expect(details.drawn()).toHaveLength(20));
    expect(details.showMore()).toBe(CONTROL_LABELS.show_more);
    expect(details.margin()).toBe(referencedByControlName(undefined));

    await act(async () => details.mountRead?.resolve({ count: 40 }));
    await waitFor(() => expect(details.count).toHaveBeenCalledTimes(2));
    expect(details.showMore(), "a count sent before the first page").toBe(CONTROL_LABELS.show_more);
    expect(details.margin()).toBe(referencedByControlName(undefined));

    await act(async () => count.resolve({ count: 45 }));
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(25)));
    expect(details.margin()).toBe(referencedByControlName(45));
    expect(details.page).toHaveBeenCalledTimes(1);
    expect(details.count).toHaveBeenCalledTimes(2);
  } finally {
    details.restore();
  }
});

test("Referenced by's control keeps the number it named while the list is closed with its pages held, and opened again the list draws them with it and reads nothing", async () => {
  const details = countedReferencedBy();
  try {
    await details.toggle();
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(25)));
    await waitFor(() => expect(details.readsOut()).toBe(0));

    await details.toggle();
    expect(details.drawn(), "closing the list left its rows drawn").toHaveLength(0);
    expect(details.margin()).toBe(referencedByControlName(45));
    await details.toggle();
    expect(details.drawn()).toHaveLength(20);
    expect(details.showMore()).toBe(showMoreName(25));
    expect(details.margin()).toBe(referencedByControlName(45));
    expect(details.page).toHaveBeenCalledTimes(1);
    expect(details.count).toHaveBeenCalledTimes(1);
  } finally {
    details.restore();
  }
});

test("a closed Referenced by drops its number when the reader's access changes and names the new one without a press, though the first read of it fails", async () => {
  const details = countedReferencedBy();
  const change = () => act(() => refreshQueries(details.queryClient, accessChangeReads));
  try {
    await details.toggle();
    await waitFor(() => expect(details.showMore()).toBe(showMoreName(25)));
    await waitFor(() => expect(details.readsOut()).toBe(0));
    await details.toggle();
    expect(details.margin()).toBe(referencedByControlName(45));

    const offline = details.holdCount();
    details.list.rows = CITING_COMMENTS.slice(0, 30);
    change();
    await waitFor(() => expect(details.margin()).toBe(referencedByControlName(undefined)));
    await waitFor(() => expect(details.count).toHaveBeenCalledTimes(2), { timeout: 5_000 });
    await act(async () => offline.reject(readFailure()));
    expect(details.margin()).toBe(referencedByControlName(undefined));

    change();
    await waitFor(() => expect(details.margin()).toBe(referencedByControlName(30)), {
      timeout: 5_000,
    });
    details.readCountAlone();
    expect(
      owesRefresh(details.queryClient, { queryHash: hashKey(details.countKey) }),
      "an event reads the count of a closed list"
    ).toBe(false);
    expect(details.count).toHaveBeenCalledTimes(3);
    expect(details.page, "the closed list read its rows").toHaveBeenCalledTimes(1);
  } finally {
    details.restore();
  }
});

test("Referenced by closed before its count answered names the number when the reader's access changes", async () => {
  const details = countedReferencedBy();
  const unanswered = details.holdCount();
  try {
    await details.toggle();
    await waitFor(() => expect(details.drawn()).toHaveLength(20));
    await details.toggle();
    expect(details.margin()).toBe(referencedByControlName(undefined));

    details.list.rows = CITING_COMMENTS.slice(0, 30);
    act(() => refreshQueries(details.queryClient, accessChangeReads));
    await waitFor(() => expect(details.margin()).toBe(referencedByControlName(30)), {
      timeout: 5_000,
    });
    await act(async () => unanswered.resolve({ count: 45 }));
    expect(details.margin()).toBe(referencedByControlName(30));
  } finally {
    details.restore();
  }
});

test("in Details, Referenced by's Retry keeps the focus while the read it sent is out, and a second press sends none", async () => {
  const user = userEvent.setup();
  const lists = answerReferencedBy(() => Promise.reject(readFailure()));
  const listReads = () => lists.page.mock.calls.length;
  const { unmount } = renderRow();
  const stopBlurring = emulateChromiumFocusFixup();

  try {
    await user.click(
      await screen.findByRole("button", { name: referencedByControlName(undefined) })
    );
    const list = await referencedByList();
    const retry = await within(list).findByRole("button", { name: "Retry" });

    lists.page.mockImplementationOnce(() => new Promise(() => undefined));
    const reads = listReads();
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    expect(listReads(), "Retry did not read the list again").toBe(reads + 1);
    await waitFor(() =>
      expect(
        retry,
        "Retry is not aria-disabled while the read it sent is out: it turned disabled, or still takes a press"
      ).toHaveAttribute("aria-disabled", "true")
    );
    expect(retry, "Retry turned disabled while the read it sent is out").toBeEnabled();
    expect(document.activeElement, "Retry lost the focus while the read it sent is out").toBe(
      retry
    );
    await user.keyboard("{Enter}");
    expect(listReads(), "a press of Retry while its read is out sent another").toBe(reads + 1);
    expect(document.activeElement, "Retry lost the focus at a second press").toBe(retry);
  } finally {
    stopBlurring();
    unmount();
    lists.restore();
  }
});

test("in Details, Referenced by's line stands without the list's loading line while its Retry's read is out", async () => {
  const details = referencedByDetails();

  try {
    const { list, retry } = await details.open();
    details.answerList(() => new Promise(() => undefined));
    act(() => retry.focus());
    await details.user.keyboard("{Enter}");
    expect(
      within(list).queryByText("Referenced by unavailable."),
      "the list holds no answer, but its failure line went as Retry's read went out"
    ).not.toBeNull();
    await waitFor(() =>
      expect(retry, "Retry takes a press while the read it sent is out").toHaveAttribute(
        "aria-disabled",
        "true"
      )
    );
    expect(
      within(list).queryByText("Loading references…"),
      "the list says it loads beside the line that says it failed"
    ).toBeNull();
  } finally {
    details.restore();
  }
});

test("in Details, Referenced by's Retry, pressed after the list's first read failed, hands its focus to Referenced by's control once the list answers with nothing", async () => {
  const details = referencedByDetails();

  try {
    const { control, list, retry } = await details.open();
    const answer = Promise.withResolvers<GraphReferences>();
    details.answerList(() => answer.promise);
    act(() => retry.focus());
    await details.user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
    expect(document.activeElement, "Retry lost the focus while the read it sent is out").toBe(
      retry
    );
    await act(async () => answer.resolve(NOTHING_REFERENCES));
    await within(list).findByText("Nothing references this yet.");
    expect(retry, "the list answered, but its Retry is still drawn").not.toBeInTheDocument();
    await settleFocus();
    expect(
      document.activeElement,
      "the read Retry sent answered with nothing to list, and the focus fell to the page's body rather than to Referenced by's control"
    ).toBe(control);
  } finally {
    details.restore();
  }
});

function referencedByDetails() {
  const user = userEvent.setup();
  const listKey = [
    "referenced-by",
    buildDispatchReference({ key: "CORE-1", kind: "issue" }),
    "details",
  ];
  let listAnswer = (): Promise<GraphReferences> => Promise.reject(readFailure());
  const lists = answerReferencedBy(() => listAnswer());
  const { queryClient, unmount } = renderRow();
  const stopBlurring = emulateChromiumFocusFixup();
  const answerList = (answer: () => Promise<GraphReferences>) => {
    listAnswer = answer;
  };
  const readListAgain = () =>
    act(() => queryClient.refetchQueries({ exact: true, queryKey: listKey }));
  return {
    answerList,
    listKey,
    open: async () => {
      const control = await screen.findByRole("button", {
        name: referencedByControlName(undefined),
      });
      await user.click(control);
      const list = await referencedByList();
      return { control, list, retry: await within(list).findByRole("button", { name: "Retry" }) };
    },
    queryClient,
    readListAgain,
    restore: () => {
      stopBlurring();
      unmount();
      lists.restore();
    },
    user,
  };
}

test("in Details, Referenced by's Retry hands its focus to the list's first link once the read it sent answers", async () => {
  const details = referencedByDetails();

  try {
    const { list, retry } = await details.open();
    const answer = Promise.withResolvers<GraphReferences>();
    details.answerList(() => answer.promise);
    act(() => retry.focus());
    await details.user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
    expect(document.activeElement, "Retry lost the focus while the read it sent is out").toBe(
      retry
    );

    await act(async () => answer.resolve(WAITER_REFERENCES));
    await waitFor(() =>
      expect(retry, "the list answered, but its Retry is still drawn").not.toBeInTheDocument()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the read Retry sent answered, and the focus fell to the page's body rather than to the list's first link"
    ).toBe(within(list).getAllByRole("link")[0]);
  } finally {
    details.restore();
  }
});

test("in Details, Referenced by's line, gone as an event's read of the list answers, leaves the focus its Retry held on the page's body", async () => {
  const details = referencedByDetails();

  try {
    const { list, retry } = await details.open();
    details.answerList(() => Promise.resolve(WAITER_REFERENCES));
    act(() => retry.focus());
    await details.readListAgain();
    await waitFor(() =>
      expect(retry, "the list answered, but its Retry is still drawn").not.toBeInTheDocument()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "an event's read of the list answered, and the focus left the page's body though the reader pressed nothing"
    ).toBe(document.body);
    expect(
      within(list).getAllByRole("link")[0],
      "the list's first link took the focus"
    ).not.toHaveFocus();
  } finally {
    details.restore();
  }
});

test("in Details, Referenced by's Retry whose read failed again hands nothing on once an event's read of the list answers", async () => {
  const details = referencedByDetails();

  try {
    const { list, retry } = await details.open();
    const answer = Promise.withResolvers<GraphReferences>();
    details.answerList(() => answer.promise);
    act(() => retry.focus());
    await details.user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
    await act(async () => answer.reject(readFailure()));
    await waitFor(() =>
      expect(retry, "Retry still refuses a press after its read failed again").not.toHaveAttribute(
        "aria-disabled"
      )
    );
    expect(document.activeElement, "Retry lost the focus as the read it sent failed again").toBe(
      retry
    );

    details.answerList(() => Promise.resolve(WAITER_REFERENCES));
    await details.readListAgain();
    await waitFor(() =>
      expect(retry, "the list answered, but its Retry is still drawn").not.toBeInTheDocument()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "an event's read of the list answered after Retry's read failed, and the focus left the page's body"
    ).toBe(document.body);
    expect(
      within(list).getAllByRole("link")[0],
      "the list's first link took the focus"
    ).not.toHaveFocus();
  } finally {
    details.restore();
  }
});

test("in Details, a refresh that fails over the list Referenced by holds keeps the list and draws no line", async () => {
  const details = referencedByDetails();

  try {
    details.answerList(() => Promise.resolve(WAITER_REFERENCES));
    await details.user.click(
      await screen.findByRole("button", { name: referencedByControlName(undefined) })
    );
    const list = await referencedByList();
    await within(list).findAllByRole("link");
    details.answerList(() => Promise.reject(readFailure()));
    await details.readListAgain();
    const read = details.queryClient.getQueryState(details.listKey);
    expect(
      [read?.status, read?.data !== undefined],
      "the list was not read again with a failure over the answer it holds"
    ).toEqual(["error", true]);
    expect(
      within(list).queryByText("Referenced by unavailable."),
      "Referenced by says a failure over the list it holds"
    ).toBeNull();
    expect(
      within(list).queryByRole("button", { name: "Retry" }),
      "Referenced by offers a Retry of a read that holds its answer"
    ).toBeNull();
    expect(list, "Referenced by took away the list a failed refresh left it").toHaveTextContent(
      "Ship the release"
    );
  } finally {
    details.restore();
  }
});

test("outside Details, Referenced by draws its line over the list it holds, and its Retry is held while the read it sent is out", async () => {
  const user = userEvent.setup();
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const lists = answerReferencedBy(async () => NOTHING_REFERENCES);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <IssueReferencedBy reference={reference} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("Nothing references this yet.");
    lists.page.mockRejectedValueOnce(readFailure());
    await act(() => queryClient.refetchQueries({ queryKey: ["referenced-by", reference] }));
    const retry = await screen.findByRole<HTMLButtonElement>("button", { name: "Retry" });
    expect(
      screen.queryByText("Nothing references this yet."),
      "outside Details, the line took away the list it is drawn over"
    ).toBeInTheDocument();
    lists.page.mockImplementationOnce(() => new Promise(() => undefined));
    await user.click(retry);
    await waitFor(() =>
      expect(
        heldNotDisabled(retry, "Retry outside Details"),
        "Retry outside Details is not held while its read is out"
      ).toBe(true)
    );
    expect(retry, "Retry outside Details is disabled while its read is out").not.toBeDisabled();
  } finally {
    view.unmount();
    queryClient.clear();
    lists.restore();
  }
});

function FocusWitness({ read }: { read: () => Promise<number> }): null {
  useQuery({ queryFn: read, queryKey: ["window-focus-witness"] });
  return null;
}

test("in Details, a window focus past 30 s does not read the open Referenced by list again", async () => {
  const user = userEvent.setup();
  const lists = answerReferencedBy(async () => NOTHING_REFERENCES);
  const listReads = () => lists.page.mock.calls.length + lists.count.mock.calls.length;
  const witness = jest.fn(async () => 1);
  const client = appClient();
  const { unmount } = renderRow(client, <FocusWitness read={witness} />);

  try {
    await user.click(
      await screen.findByRole("button", { name: referencedByControlName(undefined) })
    );
    await waitFor(() => {
      expect(listReads()).toBe(2);
      expect(witness).toHaveBeenCalledTimes(1);
      expect(client.isFetching()).toBe(0);
    });
    await focusPastStaleness(client);
    await waitFor(() =>
      expect(witness, "the window focus read no stale question again").toHaveBeenCalledTimes(2)
    );
    expect(listReads(), "a window focus read what references the issue again").toBe(2);
  } finally {
    unmount();
    lists.restore();
    restoreWindowFocus();
  }
});
