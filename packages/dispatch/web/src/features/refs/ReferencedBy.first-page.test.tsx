import { afterEach, beforeAll, expect, test } from "bun:test";
import type { GraphEdge } from "@legion/contracts";
import { onlineManager } from "@tanstack/react-query";
import { act, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode, referencedByPageAt } from "../../__tests__/graph-fixture";
import { ApiError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  COUNT_KEY,
  CREATED_AT,
  closeList,
  comment,
  comments,
  control,
  controlOf,
  FORMS,
  ISSUE,
  LIST,
  notesBlock,
  openList,
  panel,
  REFERENCE,
  rows,
  rowWords,
  stubReads,
} from "./referenced-by-list-fixture";
import type { ReferencedByCount as Count } from "./referenced-by-pages";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(closeList);

const EDGE_KINDS = [
  "affects",
  "anchored_to",
  "answers",
  "attached_to",
  "attests",
  "authored_by",
  "blocked_by",
  "changed_by_run",
  "child_of",
  "constrained_by",
  "depends_on",
  "followed_by",
  "has_kind",
  "mentions",
  "needs",
  "owned_by",
  "parent",
  "part_of",
  "prevented_by",
  "replies_to",
  "serves",
  "shaped",
  "triggered_by",
];

const NODE_KINDS = [
  "artifact",
  "ask",
  "ask_block",
  "block",
  "comment",
  "comment_block",
  "component",
  "constraint",
  "interaction",
  "issue",
  "lens",
  "lens_block",
  "lens_kind",
  "message",
  "message_block",
  "page",
  "person",
  "result",
  "risk",
  "role",
  "session",
];

function ownComment(): GraphEdge {
  const id = "55555555-5555-4555-8555-000000000001";
  return {
    created_at: CREATED_AT,
    direction: "in",
    excerpt: { text: "Comment own cites the issue." },
    kind: "mentions",
    node: graphNode({
      id,
      issue_key: "CORE-1",
      kind: "comment",
      project: "CORE",
      ref: `dispatch://CORE-1/comment/${id}`,
    }),
    source_seq: 200,
  };
}

for (const form of FORMS) {
  test(`${form.name}: opened, it reads the first page, draws the loading line while that page is out, and then the page's rows`, async () => {
    const reads = stubReads();
    const first = reads.hold(0);
    const { client } = openList(form, reads);

    await waitFor(() => expect(reads.page).toHaveBeenCalledTimes(1));
    expect(within(panel()).getByText("Loading references…")).toBeInTheDocument();
    expect(rows()).toHaveLength(0);
    expect(control(form)).toBeNull();
    expect(reads.page.mock.calls).toEqual([
      [
        {
          kind: EDGE_KINDS,
          limit: 20,
          node_kind: NODE_KINDS,
          offset: 0,
          surface: form.surface,
          to: REFERENCE,
        },
        { signal: expect.any(AbortSignal) },
      ],
    ]);
    expect(reads.count.mock.calls).toEqual([
      [{ kind: EDGE_KINDS, node_kind: NODE_KINDS, surface: form.surface, to: REFERENCE }],
    ]);

    await act(async () => first.resolve(referencedByPageAt(ISSUE, LIST, 0)));
    await waitFor(() => expect(rows()).toHaveLength(20));
    expect(within(panel()).queryByText("Loading references…")).toBeNull();
    expect(rowWords().slice(0, 2)).toEqual(["Comment 1", "Comment 2"]);
    expect(reads.offsets()).toEqual([0]);
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(reads.count).toHaveBeenCalledTimes(1);
  });
}

for (const form of FORMS) {
  test(`${form.name}: a first page whose read failed draws today's failure line and Retry, which reads it again`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    reads.page.mockRejectedValueOnce(new Error("the references are down"));
    openList(form, reads);

    const retry = await within(panel()).findByRole("button", { name: "Retry" });
    expect(within(panel()).getByText("Referenced by unavailable.")).toBeInTheDocument();
    expect(rows()).toHaveLength(0);
    expect(control(form)).toBeNull();
    const again = reads.hold(0);
    await user.click(retry);
    await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
    await act(async () => again.resolve(referencedByPageAt(ISSUE, LIST, 0)));
    await waitFor(() => expect(rows()).toHaveLength(20));
    expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
    expect(reads.offsets()).toEqual([0, 0]);
  });
}

for (const form of FORMS) {
  test(`${form.name}: Retry of a first page, pressed with no network, keeps the focus, says that it is busy and takes no second press until the page is read`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    reads.page.mockRejectedValueOnce(new Error("the references are down"));
    openList(form, reads);
    const retry = await within(panel()).findByRole("button", { name: "Retry" });
    try {
      act(() => onlineManager.setOnline(false));
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry.textContent).toBe("Retrying…"));
      expect(retry).toHaveAttribute("aria-disabled", "true");
      expect(retry).toHaveFocus();
      await user.keyboard("{Enter}");
      expect(reads.offsets()).toEqual([0]);

      act(() => onlineManager.setOnline(true));
      await waitFor(() => expect(rows()).toHaveLength(20));
      expect(reads.offsets()).toEqual([0, 0]);
      expect(within(panel()).queryByRole("button", { name: /^Retry/u })).toBeNull();
    } finally {
      act(() => onlineManager.setOnline(true));
    }
  });
}

for (const form of FORMS) {
  test(`${form.name}: Retry of a first page, pressed with a key, leaves the focus on the page once Dispatch refuses the read`, async () => {
    const user = userEvent.setup();
    const reads = stubReads();
    reads.page.mockRejectedValueOnce(new ApiError(503, { code: "TEST", error: "no" }));
    openList(
      form,
      reads,
      new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
      { main: true }
    );
    const retry = await within(panel()).findByRole("button", { name: "Retry" });
    reads.page.mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "no" }));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retry).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(within(panel()).getByText("Referenced by unavailable.")).toBeInTheDocument();
    expect(panel()).toContainElement(document.activeElement as HTMLElement);
  });
}

for (const form of FORMS) {
  test(`${form.name}: a first page that Dispatch refuses draws the failure line with no Retry`, async () => {
    const reads = stubReads();
    reads.page.mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "no" }));
    openList(form, reads);

    expect(await within(panel()).findByText("Referenced by unavailable.")).toBeInTheDocument();
    expect(within(panel()).queryByRole("button", { name: "Retry" })).toBeNull();
  });
}

for (const form of FORMS) {
  test(`${form.name}: a source cut by the page's end links itself and its rows by its node count, and the header labels its rows by its row count`, async () => {
    const user = userEvent.setup();
    const reads = stubReads([
      ...comments(1, 19),
      notesBlock("b1"),
      notesBlock("b2"),
      notesBlock("b3"),
      ...comments(20, 36),
      comment(37),
      { ...comment(37), kind: "anchored_to" },
      ...comments(38, 42),
    ]);
    openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(20));

    const notes = rows()[19]?.closest<HTMLElement>("[data-reference-card]");
    if (notes === null || notes === undefined) throw new Error("the list drew no notes card");
    expect(within(notes).getByRole("link", { name: "Artifact · CORE-3" })).toHaveAttribute(
      "href",
      "/issues/CORE-3/artifacts/notes-md"
    );
    const cut = rows()[19] as HTMLElement;
    expect(within(cut).getByRole("link").getAttribute("href")).toBe(
      "/issues/CORE-3/artifacts/notes-md#b-b1"
    );
    if (form.page) expect(cut.textContent).not.toContain("Artifact");
    else expect(cut.textContent).toStartWith("Artifact·");

    await user.click(controlOf(form));
    await waitFor(() => expect(rows()).toHaveLength(40));
    const drawn = [...notes.querySelectorAll<HTMLElement>("[data-reference-rows]")];
    expect(drawn.map((row) => within(row).getAllByRole("link")[0]?.getAttribute("href"))).toEqual(
      ["b1", "b2", "b3"].map((block) => `/issues/CORE-3/artifacts/notes-md#b-${block}`)
    );
    expect(drawn.every((row) => row.textContent?.startsWith("Artifact·"))).toBe(true);

    const linkedTwice = rows()[39] as HTMLElement;
    expect(rowWords()[39]).toBe("Comment 37");
    if (form.page) expect(linkedTwice.textContent).not.toStartWith("Comment·");
    else expect(linkedTwice.textContent).toStartWith("Comment·");
  });
}

for (const form of FORMS) {
  test(`${form.name}: it draws every row its pages hold, those a whole read would leave out among them`, async () => {
    const reads = stubReads([
      ownComment(),
      { ...comment(1), kind: "widget_of" },
      ...comments(2, 19),
    ]);
    const { client } = openList(form, reads);

    await waitFor(() => expect(rows()).toHaveLength(20));
    expect(rowWords().slice(0, 2)).toEqual(["Comment own", "Comment 1"]);
    if (form.page) {
      await waitFor(() => expect(client.getQueryData<Count>(COUNT_KEY)?.count).toBe(20));
    }
    expect(control(form)).toBeNull();
  });
}

for (const form of FORMS) {
  test(`${form.name}: the last page draws no control under its rows`, async () => {
    const reads = stubReads(comments(1, 15));
    const { client } = openList(form, reads);
    await waitFor(() => expect(rows()).toHaveLength(15));
    if (form.page) {
      await waitFor(() => expect(client.getQueryData<Count>(COUNT_KEY)?.count).toBe(15));
    }
    expect(control(form)).toBeNull();
    expect(reads.offsets()).toEqual([0]);
  });
}
