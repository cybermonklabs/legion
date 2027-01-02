import { beforeAll, expect, jest, test } from "bun:test";
import { hashKey, useQuery } from "@tanstack/react-query";
import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { referencedByPageAt } from "../../__tests__/graph-fixture";
import { accessChangeReads } from "../../api/event-refresh";
import { owesRefresh, refreshQueries } from "../../api/query-refresh";
import { showMoreName } from "../issue-page/show-more-fixture";
import {
  appClient,
  focusPastStaleness,
  refocus,
  restoreWindowFocus,
} from "../issue-page/window-focus-fixture";
import { footControl, footList, footPart, PAGES, renderFoot } from "./foot-references-fixture";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  COUNT_KEY,
  comments,
  controlOf,
  countKey,
  DETAILS,
  ISSUE,
  LIST,
  newClient,
  notesBlock,
  pagesKey,
  rows,
  rowWords,
  stubReads,
} from "./referenced-by-list-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

test.each(PAGES.flatMap(([name, form]) => [21, 0].map((count) => [name, count, form] as const)))(
  "the foot of %s reads nothing and names no number until it is pressed, and then counts %i",
  async (_name, count, form) => {
    const user = userEvent.setup();
    const reads = stubReads(comments(1, count));
    const first = reads.hold(0);
    const counted = reads.holdCount();
    const { unmount } = renderFoot(form);

    try {
      const control = footControl();
      expect(control.textContent).toBe("Referenced by");
      expect(control).toHaveAttribute("aria-expanded", "false");
      expect(footList()).toBeNull();
      expect(reads.page, "the closed list was read").not.toHaveBeenCalled();
      expect(reads.count, "the closed list was counted").not.toHaveBeenCalled();

      await user.click(control);
      const list = footList();
      expect(list, "the press opened no list").not.toBeNull();
      expect(control).toHaveAttribute("aria-expanded", "true");
      expect(control).toHaveAttribute("aria-controls", list?.id ?? "");
      expect(control.textContent, "the list still loads").toBe("Referenced by");

      await act(async () => first.resolve(referencedByPageAt(ISSUE, reads.rows, 0)));
      await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(1));
      expect(reads.page.mock.calls[0]?.[0].surface).toBe(form.surface);
      expect(reads.count.mock.calls[0]?.[0].surface).toBe(form.surface);
      if (count > 20) await user.click(controlOf(form));
      await waitFor(() => expect(rows()).toHaveLength(count));
      expect(control.textContent, "the count read is out").toBe("Referenced by");

      await act(async () => counted.resolve({ count }));
      await waitFor(() => expect(control).toHaveAccessibleName(`Referenced by (${count})`));
    } finally {
      unmount();
      reads.restore();
    }
  }
);

test("the new page's foot draws its control in the page's palette", () => {
  const reads = stubReads();
  const { unmount } = renderFoot(DETAILS);
  try {
    expect(footControl()).toHaveAttribute("data-palette", "page");
    expect(footControl()).toHaveAttribute("data-page-chrome");
  } finally {
    unmount();
    reads.restore();
  }
});

test("the foot names a held count beside a first page read after it only once the count read sent with that page answers", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const client = newClient();
  client.setQueryData(COUNT_KEY, { count: 30 });
  const mountRead = reads.holdCount();
  const { unmount } = renderFoot(DETAILS, client);

  try {
    await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(1));
    expect(footControl().textContent, "the mount's count read is out").toBe("Referenced by (30)");
    const count = reads.holdCount();
    await user.click(footControl());
    await waitFor(() => expect(rows()).toHaveLength(20));
    expect(controlOf(DETAILS).textContent).toBe("Show more");
    expect(footControl().textContent).toBe("Referenced by");

    await act(async () => mountRead.resolve({ count: 40 }));
    await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(2));
    expect(controlOf(DETAILS).textContent, "a count sent before the first page").toBe("Show more");
    expect(footControl().textContent).toBe("Referenced by");

    await act(async () => count.resolve({ count: 45 }));
    await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
    expect(footControl().textContent).toBe("Referenced by (45)");
    expect(reads.offsets()).toEqual([0]);
    expect(reads.count).toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    reads.restore();
  }
});

test.each(PAGES)(
  "the foot of %s takes its open list, and its read, off the page in Threads, and draws both again with what they held in another view",
  async (_name, form) => {
    const user = userEvent.setup();
    const reads = stubReads();
    const { client, onThreads, unmount } = renderFoot(form);
    const readers = () =>
      (
        client.getQueryCache().find({ exact: true, queryKey: pagesKey(form) })?.observers ?? []
      ).filter((observer) => observer.options.enabled !== false).length;

    try {
      await user.click(footControl());
      await waitFor(() => expect(footControl().textContent).toBe("Referenced by (45)"));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      expect(readers(), "the open list does not read what references the issue").toBe(1);
      const control = footControl();

      onThreads(true);
      expect(control).not.toBeInTheDocument();
      expect(readers(), "Threads still reads what references the issue").toBe(0);

      onThreads(false);
      expect(footControl().textContent).toBe("Referenced by (45)");
      expect(rows()).toHaveLength(20);

      await user.click(footControl());
      expect(footList()).toBeNull();
      expect(footControl().textContent).toBe("Referenced by (45)");
      await user.click(footControl());
      expect(rows()).toHaveLength(20);
      expect(reads.offsets(), "the list opened again read a page again").toEqual([0]);
      expect(reads.count).toHaveBeenCalledTimes(1);
    } finally {
      unmount();
      reads.restore();
    }
  }
);

test.each(PAGES)(
  "the closed foot of %s drops its number when the reader's access changes and names the new one without a press, though the first read of it fails",
  async (_name, form) => {
    const user = userEvent.setup();
    const reads = stubReads();
    const { client, unmount } = renderFoot(form);
    const change = () => act(() => refreshQueries(client, accessChangeReads));

    try {
      await user.click(footControl());
      await waitFor(() => expect(footControl().textContent).toBe("Referenced by (45)"));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await user.click(footControl());
      expect(footControl().textContent).toBe("Referenced by (45)");

      const offline = reads.holdCount();
      reads.rows = comments(1, 30);
      change();
      await waitFor(() => expect(footControl().textContent).toBe("Referenced by"));
      await waitFor(() => expect(reads.count).toHaveBeenCalledTimes(2), { timeout: 5_000 });
      await act(async () => offline.reject(new Error("the count read failed")));
      expect(footControl().textContent).toBe("Referenced by");

      change();
      await waitFor(() => expect(footControl().textContent).toBe("Referenced by (30)"), {
        timeout: 5_000,
      });
      act(() => refreshQueries(client, [{ exact: true, queryKey: countKey(form) }]));
      expect(
        owesRefresh(client, { queryHash: hashKey(countKey(form)) }),
        "an event reads the count of a closed list"
      ).toBe(false);
      expect(reads.count).toHaveBeenCalledTimes(3);
      expect(reads.page, "the closed list read its rows").toHaveBeenCalledTimes(1);
    } finally {
      unmount();
      reads.restore();
    }
  }
);

test.each(PAGES)(
  "the foot of %s closed before its count answered names the number when the reader's access changes",
  async (_name, form) => {
    const user = userEvent.setup();
    const reads = stubReads();
    const unanswered = reads.holdCount();
    const { client, unmount } = renderFoot(form);

    try {
      await user.click(footControl());
      await waitFor(() => expect(rows()).toHaveLength(20));
      await user.click(footControl());
      expect(footControl().textContent).toBe("Referenced by");

      reads.rows = comments(1, 30);
      act(() => refreshQueries(client, accessChangeReads));
      await waitFor(() => expect(footControl().textContent).toBe("Referenced by (30)"), {
        timeout: 5_000,
      });
      await act(async () => unanswered.resolve({ count: 45 }));
      expect(footControl().textContent).toBe("Referenced by (30)");
    } finally {
      unmount();
      reads.restore();
    }
  }
);

test.each(PAGES)(
  "the open foot of %s drops its rows when the reader's access changes and draws those it then reads, with the focus on the same row",
  async (_name, form) => {
    const user = userEvent.setup();
    const reads = stubReads();
    const { client, unmount } = renderFoot(form);
    const linkAt = (index: number) =>
      rows()[index]?.closest("[data-reference-card]")?.querySelector<HTMLElement>("a[href]");

    try {
      await user.click(footControl());
      await waitFor(() => expect(rows()).toHaveLength(20));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      const href = linkAt(12)?.getAttribute("href") ?? "";
      act(() => linkAt(12)?.focus());
      expect(document.activeElement).toHaveAttribute("href", href);

      const first = reads.hold(0);
      reads.rows = comments(6, 45);
      act(() => refreshQueries(client, accessChangeReads));
      await waitFor(() => expect(rows()).toHaveLength(0));
      expect(footPart().contains(document.activeElement), "the focus left the foot").toBe(true);

      await act(async () => first.resolve(referencedByPageAt(ISSUE, reads.rows, 0)));
      await waitFor(() => expect(rows()).toHaveLength(20));
      expect(rowWords()[0]).toContain("Comment 6");
      expect(linkAt(7)).toHaveFocus();
      expect(document.activeElement).toHaveAttribute("href", href);
    } finally {
      unmount();
      reads.restore();
    }
  }
);

test.each(
  PAGES.flatMap(([name, form]) =>
    (["control", "first link"] as const).map((at) => [name, at, form] as const)
  )
)(
  "the foot of %s hands the focus on its %s to the Threads control when Threads takes it off the page",
  async (_name, at, form) => {
    const user = userEvent.setup();
    const reads = stubReads();
    const { client, onThreads, unmount } = renderFoot(form);

    try {
      await user.click(footControl());
      await waitFor(() => expect(rows()).toHaveLength(20));
      await waitFor(() => expect(client.isFetching()).toBe(0));
      const link = footList()?.querySelector<HTMLElement>("a[href]");
      act(() => (at === "control" ? footControl() : link)?.focus());
      expect(footPart().contains(document.activeElement)).toBe(true);

      onThreads(true);
      expect(screen.getByRole("button", { name: "Threads" })).toHaveFocus();
      onThreads(false);
      expect(
        screen.getByRole("button", { name: "Threads" }),
        "the foot took the focus"
      ).toHaveFocus();
    } finally {
      unmount();
      reads.restore();
    }
  }
);

test("the new page's foot and its Show more name no number beside a refreshed first page whose count read fails, until a window focus reads the count again", async () => {
  const user = userEvent.setup();
  const reads = stubReads();
  const client = appClient();
  const { unmount } = renderFoot(DETAILS, client);

  try {
    await user.click(footControl());
    await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(25)));
    await waitFor(() => expect(client.isFetching()).toBe(0));

    reads.rows = [notesBlock("b0"), ...LIST];
    const failing = reads.holdCount();
    await act(async () => void client.refetchQueries({ exact: true, queryKey: pagesKey(DETAILS) }));
    await waitFor(() => expect(rowWords()[0]).toBe("Block b0"));
    expect(controlOf(DETAILS).textContent).toBe("Show more");
    expect(footControl().textContent).toBe("Referenced by");
    await act(async () => failing.reject(new Error("the count read failed")));
    await waitFor(() => expect(client.getQueryState(COUNT_KEY)?.status).toBe("error"));
    expect(controlOf(DETAILS).textContent).toBe("Show more");
    expect(footControl().textContent).toBe("Referenced by");
    expect(reads.count).toHaveBeenCalledTimes(2);

    await act(() => refocus(client));
    await waitFor(() => expect(controlOf(DETAILS).textContent).toBe(showMoreName(26)));
    expect(footControl().textContent).toBe("Referenced by (46)");
    expect(reads.count).toHaveBeenCalledTimes(3);
  } finally {
    unmount();
    reads.restore();
    restoreWindowFocus();
  }
});

function FocusWitness({ read }: { read: () => Promise<number> }): null {
  useQuery({ queryFn: read, queryKey: ["window-focus-witness"] });
  return null;
}

test("a window focus past 30 s does not read the open list of the new page's foot again", async () => {
  const user = userEvent.setup();
  const reads = stubReads([]);
  const witness = jest.fn(async () => 1);
  const client = appClient();
  const { unmount } = renderFoot(DETAILS, client, <FocusWitness read={witness} />);

  try {
    await user.click(footControl());
    await waitFor(() => {
      expect(reads.page).toHaveBeenCalledTimes(1);
      expect(reads.count).toHaveBeenCalledTimes(1);
      expect(witness).toHaveBeenCalledTimes(1);
      expect(client.isFetching()).toBe(0);
    });
    await focusPastStaleness(client);
    await waitFor(() =>
      expect(witness, "the window focus read no stale question again").toHaveBeenCalledTimes(2)
    );
    expect(reads.page).toHaveBeenCalledTimes(1);
    expect(reads.count).toHaveBeenCalledTimes(1);
  } finally {
    unmount();
    reads.restore();
    restoreWindowFocus();
  }
});
