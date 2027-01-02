import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import type {
  AskRead,
  BlockPin,
  CommentRead,
  GraphReferences,
  IssueDetails,
  IssueReferenceSummary,
} from "@legion/contracts";
import { Menu, MenuItem, MenuPopup, MenuTrigger } from "@legion/design/ui";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the hover-intent sites below need a pointer event user-event cannot send (a pointerType, a held button, a relatedTarget), and `scroll` has no user-event form at all.
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { type ReactNode, useEffect, useRef } from "react";
import { Link, MemoryRouter } from "react-router-dom";
import { commentDeliveryFields, movedMessage } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { graphNodeFields } from "../../__tests__/graph-fixture";
import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import {
  answerQuestionOf,
  NAMED_ASK,
  NAMED_DOCUMENT,
  NAMED_QUESTION,
} from "../../__tests__/question-answers";
import { statesOf } from "../../__tests__/registry-states";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { AnchoredPanel } from "../../components/AnchoredPanel";
import { NO_HOVER_PREVIEW_ATTRIBUTE } from "../../lib/ref-preview-card";
import { DefinePopover } from "../inbox/DefinePopover";
import { artifact } from "../issue-page/decisions-filter/decisions-fixtures";
import { MarkdownBody } from "./MarkdownBody";
import { loadedEngine, warmMarkdownRenderer } from "./markdown-engine";
import { closeRefPreview, RefPreviewHost } from "./RefPreview";
import { REF_PREVIEW_CLOSE_DELAY_MS, REF_PREVIEW_OPEN_DELAY_MS } from "./ref-preview-timing";
import { referenceTriggerProps } from "./reference-trigger";
import { shortForm } from "./routes";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function issue(key: string, title: string): IssueDetails {
  return {
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    holder_state: null,
    last_seen: null,
    takeable_at: null,
    advances: [],
    advances_revision: 0,
    artifacts: [],
    children: [],
    closed_at: null,
    created_at: "2026-09-09T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    design_gates: [],
    due_date: null,
    external_links: [],
    key,
    labels: ["ui"],
    last_seq: 1,
    number: 1,
    open_asks: [],
    progress: { tasks: null, children: null },
    parent: null,
    blocked_by: [],
    needs: [],
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    plan_artifact_id: "plan",
    decisions_artifact_id: "",
    primary_artifact_id: "spec",
    priority: 1,
    resolved_priority: 1,
    priority_from: null,
    project: "CORE",
    rank: "U",
    referenced_by_count: null,
    route: null,
    repo: null,
    resolved_repo: null,
    status: "in_progress",
    title,
    updated_at: "2026-09-09T00:00:00Z",
    verification_artifact_id: "verification",
  };
}

const issues: Record<string, IssueDetails> = {
  "CORE-1": issue("CORE-1", "Design decision"),
  "CORE-2": issue("CORE-2", "Second target"),
};

function Harness({ children }: { children?: ReactNode }): ReactNode {
  return (
    <MemoryRouter>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <Link to="/issues/CORE-1" {...referenceTriggerProps({ key: "CORE-1", kind: "issue" })}>
          first
        </Link>
        <Link to="/issues/CORE-2" {...referenceTriggerProps({ key: "CORE-2", kind: "issue" })}>
          second
        </Link>
        {children}
        <RefPreviewHost />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function ForeignBody(): ReactNode {
  const root = useRef<HTMLParagraphElement>(null);
  useEffect(() => {
    const element = root.current;
    if (element === null) {
      throw new Error("missing root");
    }
    element.innerHTML =
      'See <a data-dispatch-ref="dispatch://CORE-2" href="/issues/CORE-2">CORE-2</a> and' +
      ' <a data-dispatch-href="dispatch://CORE-1" href="">the proof mark</a>.';
  }, []);
  return <p ref={root} />;
}

function mockIssues() {
  return spyOn(api, "getIssue").mockImplementation((key) =>
    Promise.resolve(issues[key] as IssueDetails)
  );
}

afterEach(() => {
  jest.useRealTimers();
  closeRefPreview();
});

test("the card opens only after the hover delay, loads populated, and closes when the pointer leaves", async () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS - 1);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    expect(getIssue).toHaveBeenCalledWith("CORE-1", {
      artifacts: "documents",
      referenced_by_count: "none",
      versions: "latest",
    });

    act(() => {
      jest.advanceTimersByTime(1);
    });
    const card = screen.getByRole("tooltip");
    expect(first).toHaveAttribute("aria-describedby", card.id);
    await act(async () => {});
    expect(card).toHaveTextContent("Design decision");
    expect(card).toHaveTextContent("In progress");
    expect(card).toHaveTextContent("P1");
    expect(card).toHaveTextContent("ui");
    expect(card.querySelector("a")).toHaveAttribute("href", "/issues/CORE-1");

    // Leaving the anchor: user-event's unhover names no pointerType either.
    fireEvent.pointerOut(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(50);
    });
    // The hover bridge reads relatedTarget; user-event's pointer API cannot set it.
    fireEvent.pointerOver(card, { pointerType: "mouse", relatedTarget: document.body });
    act(() => {
      jest.advanceTimersByTime(1000);
    });
    expect(screen.getByRole("tooltip")).toBe(card);
    // The same bridge, leaving the card: relatedTarget again.
    fireEvent.pointerOut(card, { pointerType: "mouse", relatedTarget: document.body });
    act(() => {
      jest.advanceTimersByTime(1000);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    expect(first).not.toHaveAttribute("aria-describedby");
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("the card shows a status the client does not know as the server wrote it", async () => {
  const getIssue = spyOn(api, "getIssue").mockResolvedValue({
    ...issue("CORE-1", "Design decision"),
    status: "parked",
  });
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    // has no form that names the pointer kind.
    fireEvent.pointerOver(screen.getByRole("link", { name: "first" }), { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    const card = screen.getByRole("tooltip");
    await act(async () => {});
    expect(card.textContent).toContain("parked");
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("the issue preview card shows the inherited P0 and reads its source as text", async () => {
  const inherited = {
    ...issue("CORE-2", "Second target"),
    parent: "ACME-1",
    priority: null,
    resolved_priority: 0,
    priority_from: "ACME-1",
  };
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(inherited);
  const view = render(<Harness />);
  try {
    await act(async () => {
      screen.getByRole("link", { name: "second" }).focus();
    });
    const card = screen.getByRole("tooltip");
    await waitFor(() =>
      expect(card, "issue preview loaded its issue").toHaveTextContent("Second target")
    );
    expect(card, "issue preview priority").toHaveTextContent("P0 · from ACME-1");
    expect(
      card.querySelectorAll("a"),
      "issue preview holds no link inside the card's own"
    ).toHaveLength(1);
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("the issue preview draws and reads references from the excerpt, not the whole spec", async () => {
  const markdown =
    "**Opening words**, see CORE-2.\n\n" +
    "A paragraph outside the preview. ".repeat(128) +
    "\n\nOutside-only words cite CORE-9 and dispatch://CORE-10.";
  const getIssue = spyOn(api, "getIssue").mockResolvedValue({
    ...issue("CORE-1", "Design decision"),
    artifacts: [artifact("spec", "spec-md", true)],
  });
  const getText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown,
    markdown_tree: displayTree(markdown),
    token: "spec-token",
    unsettled: false,
    version: 1,
  });
  const readSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
    documents: [],
    key,
    project: "CORE",
    status: "in_progress",
    title: "A cited issue",
  }));
  const view = render(<Harness />);
  try {
    await act(async () => screen.getByRole("link", { name: "first" }).focus());
    const card = await screen.findByRole("tooltip");
    await waitFor(() => {
      expect(card.querySelector("strong")?.textContent).toBe("Opening words");
      expect(readSummary).toHaveBeenCalledWith("CORE-2");
    });
    expect(getText).toHaveBeenCalledWith("spec");
    expect(card.textContent).not.toContain("Outside-only");
    expect(readSummary.mock.calls.map(([key]) => key)).toEqual(["CORE-2"]);
  } finally {
    view.unmount();
    readSummary.mockRestore();
    getText.mockRestore();
    getIssue.mockRestore();
  }
});

test.each([
  ["a", true],
  ["no", false],
] as const)(
  "a preview with %s stored tree keeps a short link and the reference after its long URL",
  async (_tree, stored) => {
    const markdown =
      `[brief](https://example.invalid/${"a".repeat(600)}) see CORE-2.\n\n` +
      `${"padding ".repeat(128)} Only outside the excerpt: CORE-9.`;
    const getIssue = spyOn(api, "getIssue").mockResolvedValue({
      ...issue("CORE-1", "Design decision"),
      artifacts: [artifact("spec", "spec-md", true)],
    });
    const getText = spyOn(api, "getArtifactText").mockResolvedValue({
      markdown,
      ...(stored ? { markdown_tree: displayTree(markdown) } : {}),
      token: "spec-token",
      unsettled: false,
      version: 1,
    });
    const readSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
      documents: [],
      key,
      project: "CORE",
      status: "in_progress",
      title: "A cited issue",
    }));
    const view = render(<Harness />);
    try {
      await act(async () => screen.getByRole("link", { name: "first" }).focus());
      const card = await screen.findByRole("tooltip");
      await waitFor(() => expect(card.textContent).toContain("brief"));
      expect(card.textContent).not.toContain("https://example.invalid/");
      expect(card.textContent).toContain("see");
      expect(readSummary.mock.calls.map(([key]) => key)).toEqual(["CORE-2"]);
      expect(card.textContent).not.toContain("Only outside the excerpt");
    } finally {
      view.unmount();
      readSummary.mockRestore();
      getText.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test.each([
  { stored: true, clipped: true },
  { stored: false, clipped: true },
  { stored: true, clipped: false },
  { stored: false, clipped: false },
])(
  "a preview (stored=$stored, clipped=$clipped) never turns part of a key into another issue",
  async ({ stored, clipped }) => {
    const markdown = `See ${clipped ? `${"a".repeat(501)} ` : ""}**CORE-2345**.`;
    const getIssue = spyOn(api, "getIssue").mockResolvedValue({
      ...issue("CORE-1", "Design decision"),
      artifacts: [artifact("spec", "spec-md", true)],
    });
    const getText = spyOn(api, "getArtifactText").mockResolvedValue({
      markdown,
      ...(stored ? { markdown_tree: displayTree(markdown) } : {}),
      token: "spec-token",
      unsettled: false,
      version: 1,
    });
    const readSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
      documents: [],
      key,
      project: "CORE",
      status: "in_progress",
      title: "A cited issue",
    }));
    const view = render(<Harness />);
    try {
      await act(async () => screen.getByRole("link", { name: "first" }).focus());
      const card = await screen.findByRole("tooltip");
      await waitFor(() =>
        expect(card.querySelector("[data-markdown-preview]")).toHaveTextContent("See")
      );
      expect(readSummary.mock.calls.map(([key]) => key)).toEqual(clipped ? [] : ["CORE-2345"]);
      expect(card.querySelector('[data-dispatch-ref="dispatch://CORE-2"]')).toBeNull();
    } finally {
      view.unmount();
      readSummary.mockRestore();
      getText.mockRestore();
      getIssue.mockRestore();
    }
  }
);

test("a pointer moved straight from a reference onto its card keeps it open, and leaving the reference for anywhere else closes it", async () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    const card = screen.getByRole("tooltip");
    await act(async () => {});

    // The hover bridge reads relatedTarget; user-event's pointer API cannot set it.
    fireEvent.pointerOut(first, { pointerType: "mouse", relatedTarget: card });
    // The arrival's relatedTarget too: user-event cannot name where the pointer came from.
    fireEvent.pointerOver(card, { pointerType: "mouse", relatedTarget: first });
    act(() => {
      jest.advanceTimersByTime(1000);
    });
    expect(screen.getByRole("tooltip")).toBe(card);

    // The hover bridge reads relatedTarget; user-event's pointer API cannot set it.
    fireEvent.pointerOut(card, { pointerType: "mouse", relatedTarget: first });
    // The arrival's relatedTarget too: user-event cannot name where the pointer came from.
    fireEvent.pointerOver(first, { pointerType: "mouse", relatedTarget: card });
    act(() => {
      jest.advanceTimersByTime(1000);
    });
    expect(screen.getByRole("tooltip")).toBe(card);
    // Leaving for somewhere that is not the card: relatedTarget again.
    fireEvent.pointerOut(first, { pointerType: "mouse", relatedTarget: document.body });
    act(() => {
      jest.advanceTimersByTime(1000);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("a card the pointer moved straight onto still closes when the pointer leaves it for the page", async () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    const card = screen.getByRole("tooltip");
    await act(async () => {});
    // The hover bridge reads relatedTarget; user-event's pointer API cannot set it.
    fireEvent.pointerOut(first, { pointerType: "mouse", relatedTarget: card });
    // The arrival's relatedTarget too: user-event cannot name where the pointer came from.
    fireEvent.pointerOver(card, { pointerType: "mouse", relatedTarget: first });

    // Leaving the card for the page: relatedTarget again.
    fireEvent.pointerOut(card, { pointerType: "mouse", relatedTarget: document.body });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_CLOSE_DELAY_MS - 1);
    });
    expect(screen.getByRole("tooltip")).toBe(card);
    act(() => {
      jest.advanceTimersByTime(1);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    expect(first).not.toHaveAttribute("aria-describedby");
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("a hover that ends before the delay, a touch pointer, or a held button never opens a card", () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(100);
    });
    // Leaving the anchor: user-event's unhover names no pointerType either.
    fireEvent.pointerOut(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(1000);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();

    // A touch pointer: user-event's hover is a mouse, with no pointerType to make it a touch.
    fireEvent.pointerOver(first, { pointerType: "touch" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS + 100);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();

    // A held button: user-event's hover carries no `buttons`, which a drag-sweep needs.
    fireEvent.pointerOver(first, { buttons: 1, pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS + 100);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("a reference the page brings under a still pointer reads nothing and opens no card until the pointer moves on it", () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    const second = screen.getByRole("link", { name: "second" });
    const left = { clientX: 40, clientY: 60, pointerType: "mouse" };
    fireEvent.pointerMove(document.body, left);
    fireEvent.pointerOver(first, left);
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS * 2);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    expect(getIssue).not.toHaveBeenCalled();

    fireEvent.pointerOut(first, { ...left, relatedTarget: document.body });
    fireEvent.pointerMove(document.body, { ...left, clientX: 41 });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(getIssue).not.toHaveBeenCalled();

    fireEvent.pointerOver(first, { ...left, clientX: 41 });
    fireEvent.pointerMove(first, { ...left, clientX: 42 });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(first).toHaveAttribute("aria-describedby", screen.getByRole("tooltip").id);
    expect(getIssue.mock.calls.map(([key]) => key)).toEqual(["CORE-1"]);

    const onSecond = { ...left, clientY: 90 };
    fireEvent.pointerOut(first, { ...onSecond, relatedTarget: second });
    fireEvent.pointerOver(second, { ...onSecond, relatedTarget: first });
    fireEvent.pointerMove(second, onSecond);
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(second).toHaveAttribute("aria-describedby", screen.getByRole("tooltip").id);
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

const STILL_POINTER = { clientX: 40, clientY: 60, pointerType: "mouse" };

function bringUnderAStillPointer(place: HTMLElement): void {
  fireEvent.pointerMove(document.body, STILL_POINTER);
  fireEvent.pointerOver(place, STILL_POINTER);
}

test("a reference the page brings under a still pointer opens its card when the pointer moves from one part of it to another", () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(
    <Harness>
      <Link to="/issues/CORE-2" {...referenceTriggerProps({ key: "CORE-2", kind: "issue" })}>
        <span>CORE-2</span>
        <span>its title</span>
      </Link>
    </Harness>
  );
  try {
    const key = screen.getByText("CORE-2");
    const title = screen.getByText("its title");
    bringUnderAStillPointer(key);
    const onTitle = { ...STILL_POINTER, clientX: 90 };
    fireEvent.pointerOut(key, { ...onTitle, relatedTarget: title });
    fireEvent.pointerOver(title, { ...onTitle, relatedTarget: key });
    fireEvent.pointerMove(title, onTitle);
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(title.closest("a")).toHaveAttribute("aria-describedby", screen.getByRole("tooltip").id);
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("a card that keyboard focus opened stays open when the still pointer on its reference moves", () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    bringUnderAStillPointer(first);
    act(() => {
      first.focus();
    });
    const card = screen.getByRole("tooltip");
    fireEvent.pointerMove(first, { ...STILL_POINTER, clientX: 42 });
    expect(screen.getByRole("tooltip")).toBe(card);
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS + REF_PREVIEW_CLOSE_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toBe(card);
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("a touch on a reference the page brought under a still mouse opens no card", () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    bringUnderAStillPointer(first);
    fireEvent.pointerMove(first, { ...STILL_POINTER, clientX: 42, pointerType: "touch" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS * 2);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    expect(getIssue).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

const NO_HOVER_FRAME = { [NO_HOVER_PREVIEW_ATTRIBUTE]: "" };

test("a reference on the issue page opens no card on hover, its keyboard focus does, and another page's hover still does", () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(
    <Harness>
      <div {...NO_HOVER_FRAME}>
        <Link to="/issues/CORE-2" {...referenceTriggerProps({ key: "CORE-2", kind: "issue" })}>
          on the issue page
        </Link>
      </div>
    </Harness>
  );
  try {
    const inside = screen.getByRole("link", { name: "on the issue page" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(inside, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS + 100);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    // Leaving it: user-event's unhover names no pointerType either.
    fireEvent.pointerOut(inside, { pointerType: "mouse" });

    act(() => {
      inside.focus();
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-2");
    act(() => {
      inside.blur();
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();

    const elsewhere = screen.getByRole("link", { name: "first" });
    // A hover-intent pointer on a reference outside the issue page's frame.
    fireEvent.pointerOver(elsewhere, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

function EditableBody(): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const element = root.current;
    if (element === null) {
      throw new Error("missing root");
    }
    element.innerHTML =
      'See <a data-dispatch-href="dispatch://CORE-1" href="">the other issue</a> for context.';
  }, []);
  return <div contentEditable ref={root} suppressContentEditableWarning />;
}

test("on the issue page, the caret in an editor's link opens its card, and leaving the link closes it", () => {
  const getIssue = mockIssues();
  const view = render(
    <Harness>
      <div {...NO_HOVER_FRAME}>
        <EditableBody />
      </div>
    </Harness>
  );
  try {
    const link = view.container.querySelector<HTMLElement>("[data-dispatch-href]");
    if (link === null) throw new Error("the editable body drew no link mark");
    const caretAt = (node: Node, offset: number) => {
      document.getSelection()?.collapse(node, offset);
      // user-event has no form that moves the caret inside an editable root.
      fireEvent(document, new Event("selectionchange"));
    };
    act(() => {
      caretAt(link.firstChild as Node, 3);
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");
    // Escape closes it, and the caret moving on inside the same link opens it no more.
    fireEvent.keyDown(document, { key: "Escape" });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    act(() => {
      caretAt(link.firstChild as Node, 4);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    act(() => {
      caretAt(link.parentElement?.lastChild as Node, 2);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("Escape closes the open card", async () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toBeTruthy();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("Escape closes the card of a reference in the panel that holds the focus, and reaches no other key handler", async () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const heard: string[] = [];
  const view = render(
    // biome-ignore lint/a11y/noStaticElementInteractions: it stands for a page that answers keys.
    <div data-anchored-panel="" onKeyDown={(event) => heard.push(event.key)}>
      <Harness />
    </div>
  );
  try {
    act(() => screen.getByRole("link", { name: "first" }).focus());
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toBeTruthy();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    expect(heard).toEqual([]);
    await user.keyboard("{Escape}");
    expect(heard).toEqual(["Escape"]);
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("one Escape closes the card of a reference in an anchored panel, and the next one the panel", async () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const closed: string[] = [];
  function Panel(): ReactNode {
    const anchor = useRef<HTMLButtonElement>(null);
    return (
      <>
        <button ref={anchor} type="button">
          Recipients
        </button>
        <AnchoredPanel
          anchorRef={anchor}
          className=""
          label="Recipients"
          onDismiss={(how) => closed.push(how)}
          role="dialog"
        >
          <Link to="/issues/CORE-1" {...referenceTriggerProps({ key: "CORE-1", kind: "issue" })}>
            cited
          </Link>
        </AnchoredPanel>
      </>
    );
  }
  const view = render(<Harness />);
  view.rerender(
    <Harness>
      <Panel />
    </Harness>
  );
  try {
    act(() => screen.getByRole("link", { name: "cited" }).focus());
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toBeTruthy();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    expect(closed, "one Escape closed the card and the panel under it").toEqual([]);
    await user.keyboard("{Escape}");
    expect(closed).toEqual(["escape"]);
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("one Escape closes the card of a reference while the Define panel is open, and the next one the panel", async () => {
  const getIssue = mockIssues();
  const define = spyOn(api, "defineWords").mockReturnValue(new Promise(() => undefined));
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const closed: string[] = [];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const view = render(<Harness />);
  view.rerender(
    <Harness>
      <QueryClientProvider client={client}>
        <DefinePopover
          column={{ left: 0, right: 800 }}
          onClose={() => closed.push("define")}
          place={{ ask_id: "ask-1" }}
          range={document.createRange()}
          rect={new DOMRect(40, 40, 80, 20)}
          retryKey="d"
          words="lease"
        />
      </QueryClientProvider>
    </Harness>
  );
  try {
    expect(screen.getByRole("dialog", { name: "What “lease” means" })).toBeTruthy();
    act(() => screen.getByRole("link", { name: "first" }).focus());
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toBeTruthy();
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    expect(closed, "one Escape closed the card and the Define panel").toEqual([]);
    await user.keyboard("{Escape}");
    expect(closed).toEqual(["define"]);
  } finally {
    view.unmount();
    define.mockRestore();
    getIssue.mockRestore();
  }
});

test("Escape goes to an open menu, and leaves the open card open", async () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const view = render(
    <>
      <Harness />
      <Menu defaultOpen>
        <MenuTrigger>Choices</MenuTrigger>
        <MenuPopup aria-label="Choices">
          <MenuItem>Copy</MenuItem>
        </MenuPopup>
      </Menu>
    </>
  );
  try {
    const first = screen.getByRole("link", { name: "first" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toBeTruthy();
    act(() => screen.getByRole("menuitem", { name: "Copy" }).focus());
    await user.keyboard("{Escape}");
    expect(
      document.querySelector('[role="menu"]:not([data-closed])'),
      "the open menu did not take the Escape"
    ).toBeNull();
    expect(
      screen.queryByRole("tooltip"),
      "the card took an Escape the open menu had answered"
    ).toBeInTheDocument();
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("an Escape that ends an IME composition, marked or sent with keyCode 229, leaves the open card open", () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const behind: KeyboardEvent[] = [];
  const hearBehind = (event: KeyboardEvent) => behind.push(event);
  window.addEventListener("keydown", hearBehind);
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toBeTruthy();
    pressAsInputMethod(document, "Escape", {
      beforePlain: () => {
        expect(
          screen.queryByRole("tooltip"),
          "an Escape that ended a composition closed the card"
        ).toBeInTheDocument();
        expect(behind.length, "an Escape that ended a composition stopped short of the page").toBe(
          2
        );
      },
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    expect(behind.length, "the card's Escape reached the page").toBe(2);
  } finally {
    view.unmount();
    window.removeEventListener("keydown", hearBehind);
    getIssue.mockRestore();
  }
});

test("only one card is open at a time: hovering a second reference replaces the first", async () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    const second = screen.getByRole("link", { name: "second" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");

    // Leaving the first anchor: user-event's unhover names no pointerType either.
    fireEvent.pointerOut(first, { pointerType: "mouse" });
    // Arriving at the second: user-event's hover names no pointerType either.
    fireEvent.pointerOver(second, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    const cards = screen.getAllByRole("tooltip");
    expect(cards).toHaveLength(1);
    expect(cards[0]).toHaveTextContent("CORE-2");
    expect(cards[0]).not.toHaveTextContent("CORE-1");
    await act(async () => {});
    expect(cards[0]).toHaveTextContent("Second target");
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("keyboard focus opens the card at once, scrolling under it repositions rather than closes, and blur closes it", () => {
  const getIssue = mockIssues();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    act(() => {
      first.focus();
    });
    const card = screen.getByRole("tooltip");
    expect(card).toHaveTextContent("CORE-1");
    expect(first).toHaveAttribute("aria-describedby", card.id);

    // user-event has no scroll form.
    fireEvent.scroll(document);
    expect(screen.getByRole("tooltip")).toBe(card);

    act(() => {
      first.blur();
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("keyboard focus on another reference outruns the close the pointer armed", () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    const second = screen.getByRole("link", { name: "second" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");

    // The hover bridge reads relatedTarget; user-event's pointer API cannot set it.
    fireEvent.pointerOut(first, { pointerType: "mouse", relatedTarget: document.body });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_CLOSE_DELAY_MS - 50);
      second.focus();
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-2");
    act(() => {
      jest.advanceTimersByTime(1000);
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-2");
    expect(second).toHaveAttribute("aria-describedby", screen.getByRole("tooltip").id);
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("keyboard focus on the anchor the pointer just left outruns its close", () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");

    // The hover bridge reads relatedTarget; user-event's pointer API cannot set it.
    fireEvent.pointerOut(first, { pointerType: "mouse", relatedTarget: document.body });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_CLOSE_DELAY_MS - 50);
      first.focus();
    });
    act(() => {
      jest.advanceTimersByTime(1000);
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("two pointers leaving the zone within the delay leave one close timer", () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    const card = screen.getByRole("tooltip");

    // A second pointer, a pen: user-event's hover is a mouse and names no relatedTarget.
    fireEvent.pointerOver(card, { pointerType: "pen", relatedTarget: document.body });
    // The pen leaving, by relatedTarget: user-event's pointer API cannot set it.
    fireEvent.pointerOut(card, { pointerType: "pen", relatedTarget: document.body });
    act(() => {
      jest.advanceTimersByTime(50);
    });
    // The mouse leaving the anchor: relatedTarget again.
    fireEvent.pointerOut(first, { pointerType: "mouse", relatedTarget: document.body });
    act(() => {
      jest.advanceTimersByTime(50);
    });
    // The mouse coming back: user-event names neither pointerType nor relatedTarget.
    fireEvent.pointerOver(first, { pointerType: "mouse", relatedTarget: document.body });
    act(() => {
      jest.advanceTimersByTime(1000);
    });
    expect(screen.getByRole("tooltip")).toBe(card);
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("a scroll that repositions a keyboard-opened card keeps the close the pointer armed", () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    act(() => {
      first.focus();
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");

    const card = screen.getByRole("tooltip");
    // The pointer visiting the card: user-event's hover names no relatedTarget.
    fireEvent.pointerOver(card, { pointerType: "mouse", relatedTarget: document.body });
    // And leaving it: relatedTarget again.
    fireEvent.pointerOut(card, { pointerType: "mouse", relatedTarget: document.body });
    // user-event has no scroll form.
    fireEvent.scroll(document);
    expect(screen.getByRole("tooltip")).toBe(card);
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_CLOSE_DELAY_MS);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("a click anywhere closes the card", async () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toBeTruthy();

    await user.click(document.body);
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("scrolling under a hover-opened card closes it", () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(<Harness />);
  try {
    const first = screen.getByRole("link", { name: "first" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(first, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toBeTruthy();
    // the card. user-event has no wheel form.
    fireEvent.wheel(first);
    // user-event has no scroll form.
    fireEvent.scroll(document);
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("anchors React did not render are triggers too, and a card closes when its anchor leaves the DOM", async () => {
  const getIssue = mockIssues();
  jest.useFakeTimers();
  const view = render(
    <Harness>
      <ForeignBody />
    </Harness>
  );
  try {
    const markdownAnchor = screen.getByRole("link", { name: "CORE-2" });
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(markdownAnchor, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-2");
    expect(markdownAnchor).toHaveAttribute("aria-describedby", screen.getByRole("tooltip").id);
    // Leaving the anchor: user-event's unhover names no pointerType either.
    fireEvent.pointerOut(markdownAnchor, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(1000);
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();

    const proofAnchor = screen.getByText("the proof mark");
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(proofAnchor, { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1");

    await act(async () => {
      proofAnchor.remove();
    });
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("an ask's card heads with its question formatted, not its source", async () => {
  const getIssue = mockIssues();
  const askRead: AskRead = {
    ask: {
      anchor: null,
      answer: null,
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      author: { id: "alice", kind: "user" },
      block_id: null,
      created_at: "2026-09-09T00:00:00Z",
      edited_at: null,
      id: "ask-1",
      issue_key: "CORE-1",
      kind: "question",
      multiple: false,
      opened_event_id: 1,
      options: [],
      question: "**Ship** on Friday?\n\n- `main` is green\n- review is in",
      state: "open",
      urgency: "med",
    },
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  };
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(askRead);
  jest.useFakeTimers();
  const view = render(
    <Harness>
      <Link
        to="/issues/CORE-1/asks/ask-1"
        {...referenceTriggerProps({ id: "ask-1", key: "CORE-1", kind: "ask" })}
      >
        the ask
      </Link>
    </Harness>
  );
  try {
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(screen.getByRole("link", { name: "the ask" }), { pointerType: "mouse" });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    const card = screen.getByRole("tooltip");
    jest.useRealTimers();
    await waitFor(() => expect(card.querySelector("strong")?.textContent).toBe("Ship"));
    expect(card.querySelector("code")?.textContent).toBe("main");
    expect(card).toHaveTextContent("Ship on Friday?");
    expect(card).toHaveTextContent("review is in");
    expect(card).not.toHaveTextContent("**");
    expect(card).not.toHaveTextContent("- review");
    expect(card.querySelector("ul, li")).toBeNull();
  } finally {
    view.unmount();
    getAsk.mockRestore();
    getIssue.mockRestore();
  }
});

test("a document's card shows its owner, name, latest version and text from its summary and text reads", async () => {
  const getIssue = mockIssues();
  const getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary").mockResolvedValue({
    id: "doc-9",
    kind: "doc",
    latest_version: 4,
    name: "Runbook.md",
    project: "CORE",
    slug: "runbook-md",
  });
  const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
    markdown: "Restart the **pod** first.",
    token: "sha256:runbook",
    version: null,
    unsettled: true,
  });
  const getProjectArtifact = spyOn(api, "getProjectArtifact");
  jest.useFakeTimers();
  const view = render(
    <Harness>
      <Link
        to="/projects/CORE/documents/runbook-md"
        {...referenceTriggerProps({ kind: "document", project: "CORE", slug: "runbook-md" })}
      >
        the runbook
      </Link>
    </Harness>
  );
  try {
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(screen.getByRole("link", { name: "the runbook" }), {
      pointerType: "mouse",
    });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    const card = screen.getByRole("tooltip");
    jest.useRealTimers();
    await waitFor(() => expect(card.querySelector("strong")?.textContent).toBe("pod"));
    expect(card).toHaveTextContent("CORE · Runbook.md");
    expect(card).toHaveTextContent("v4");
    expect(getArtifactText).toHaveBeenCalledWith("doc-9");
    expect(getProjectArtifact).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getProjectArtifact.mockRestore();
    getArtifactText.mockRestore();
    getProjectDocumentSummary.mockRestore();
    getIssue.mockRestore();
  }
});

test("a version-pinned document preview draws the version's tree with each block's server id", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(summaryWithSpec());
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockResolvedValue({
    authors: [],
    created_at: "2026-09-09T00:00:00Z",
    markdown: "One.\n\nTwo.\n",
    markdown_tree: {
      content: [
        { attrs: { blockId: "p1" }, content: [{ text: "One.", type: "text" }], type: "paragraph" },
        { attrs: { blockId: "p2" }, content: [{ text: "Two.", type: "text" }], type: "paragraph" },
      ],
      type: "doc",
    },
    named: true,
    number: 1,
    summary: null,
  });
  const engine = loadedEngine();
  if (engine === undefined) {
    throw new Error("the Markdown engine did not load");
  }
  const drawnDocuments: ReturnType<typeof engine.draw>[] = [];
  const drawWithTheEngine = engine.draw.bind(engine);
  const draw = spyOn(engine, "draw").mockImplementation((tree) => {
    const drawn = drawWithTheEngine(tree);
    drawnDocuments.push(drawn);
    return drawn;
  });
  const view = render(
    <Harness>
      <Link
        to="/issues/CORE-1/artifacts/design-md?v=1"
        {...referenceTriggerProps({
          key: "CORE-1",
          kind: "artifact",
          slug: "design-md",
          version: 1,
        })}
      >
        the pinned version
      </Link>
    </Harness>
  );
  try {
    act(() => {
      screen.getByRole("link", { name: "the pinned version" }).focus();
    });
    const card = screen.getByRole("tooltip");
    await waitFor(() => expect(card).toHaveTextContent("One. Two."));
    expect(getArtifactVersion).toHaveBeenCalledWith("spec", 1);
    const drawnDocument = drawnDocuments.at(-1);
    if (drawnDocument === undefined) {
      throw new Error("the card drew no document from the version's tree");
    }
    expect(drawnDocument.childCount).toBe(2);
    expect(drawnDocument.child(0).textContent).toBe("One.");
    expect(drawnDocument.child(0).attrs.blockId).toBe("p1");
    expect(drawnDocument.child(1).textContent).toBe("Two.");
    expect(drawnDocument.child(1).attrs.blockId).toBe("p2");
  } finally {
    view.unmount();
    draw.mockRestore();
    getArtifactVersion.mockRestore();
    getIssueSummary.mockRestore();
  }
});

test("a document card changes its versioned text without reading its summary again", async () => {
  const getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary").mockResolvedValue({
    id: "doc-9",
    kind: "doc",
    latest_version: 4,
    name: "Runbook.md",
    project: "CORE",
    slug: "runbook-md",
  });
  const getArtifactVersion = spyOn(api, "getArtifactVersion").mockImplementation(
    async (_id, number) => ({
      authors: [],
      created_at: "2026-12-01T00:00:00Z",
      markdown: number === 2 ? "Restart the **pod** first." : "Restart the **service** first.",
      named: false,
      number,
      summary: null,
    })
  );
  const getArtifactText = spyOn(api, "getArtifactText");
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Link
          to="/projects/CORE/documents/runbook-md?version=2"
          {...referenceTriggerProps({
            kind: "document",
            project: "CORE",
            slug: "runbook-md",
            version: 2,
          })}
        >
          second version
        </Link>
        <Link
          to="/projects/CORE/documents/runbook-md?version=3"
          {...referenceTriggerProps({
            kind: "document",
            project: "CORE",
            slug: "runbook-md",
            version: 3,
          })}
        >
          third version
        </Link>
        <RefPreviewHost />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    act(() => screen.getByRole("link", { name: "second version" }).focus());
    const card = screen.getByRole("tooltip");
    await waitFor(() => expect(card.querySelector("strong")?.textContent).toBe("pod"));
    expect(card).toHaveTextContent("CORE · Runbook.md");
    expect(card).toHaveTextContent("v4");
    expect(card.querySelector("a")).toHaveAttribute(
      "href",
      "/projects/CORE/documents/runbook-md?version=2"
    );

    act(() => screen.getByRole("link", { name: "third version" }).focus());
    expect(screen.getByRole("tooltip")).toBe(card);
    await waitFor(() => expect(card.querySelector("strong")?.textContent).toBe("service"));
    expect(card).not.toHaveTextContent("Restart the pod first.");
    expect(card).toHaveTextContent("CORE · Runbook.md");
    expect(card.querySelector("a")).toHaveAttribute(
      "href",
      "/projects/CORE/documents/runbook-md?version=3"
    );
    expect(getProjectDocumentSummary).toHaveBeenCalledTimes(1);
    expect(getProjectDocumentSummary).toHaveBeenCalledWith("CORE", "runbook-md");
    expect(getArtifactVersion.mock.calls).toEqual([
      ["doc-9", 2],
      ["doc-9", 3],
    ]);
    expect(getArtifactText).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    client.clear();
    getArtifactText.mockRestore();
    getArtifactVersion.mockRestore();
    getProjectDocumentSummary.mockRestore();
  }
});

function summaryWithSpec(): IssueReferenceSummary {
  return {
    documents: [
      {
        id: "spec",
        kind: "doc",
        latest_version: 3,
        name: "Design.md",
        primary: true,
        slug: "design-md",
      },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Design decision",
  };
}

function pinnedRead(pin: Omit<BlockPin, "ref" | "version">): GraphReferences {
  return {
    edges: [],
    node: {
      ...graphNodeFields(),
      block_id: "p1",
      changed_version: pin.state === "removed" ? undefined : 3,
      document: "dispatch://CORE-1/spec",
      id: "CORE-1/spec#p1",
      issue_key: "CORE-1",
      kind: "block",
      pin: { ...pin, ref: "dispatch://CORE-1/spec#b-p1@v2", version: 2 },
      project: "CORE",
      ref: "dispatch://CORE-1/spec#b-p1",
      text: pin.state === "removed" ? undefined : "Ship it on Monday.",
    },
  };
}

test.each([
  ["changed", pinnedRead({ state: "changed", text: "Ship it on Friday." }), "Changed in version 3"],
  [
    "unchanged",
    pinnedRead({ state: "unchanged", text: "Ship it on Friday." }),
    "Unchanged since version 2",
  ],
  [
    "removed",
    pinnedRead({ removed_version: 4, state: "removed", text: "Ship it on Friday." }),
    "Removed in version 4",
  ],
] as const)(
  "a pinned block's card names its document, the version it pins, how it stands since (%s), and that version's text",
  async (_state, read, standing) => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(summaryWithSpec());
    const getIssue = spyOn(api, "getIssue");
    const getReferences = spyOn(api, "getReferences").mockResolvedValue(read);
    const route = { block: { id: "p1", pin: "2" }, key: "CORE-1", kind: "spec" as const };
    const view = render(
      <Harness>
        <Link to="/issues/CORE-1/spec" {...referenceTriggerProps(route)}>
          the block
        </Link>
      </Harness>
    );
    try {
      act(() => {
        screen.getByRole("link", { name: "the block" }).focus();
      });
      const card = screen.getByRole("tooltip");
      await waitFor(() => expect(card).toHaveTextContent("Design.md"));
      expect(getReferences).toHaveBeenCalledWith("dispatch://CORE-1/spec#b-p1@v2", {
        view: "node",
      });
      expect(card).toHaveTextContent("CORE-1 · Design.md");
      expect(card).toHaveTextContent("Version 2");
      expect(card).toHaveTextContent(standing);
      await waitFor(() => expect(card).toHaveTextContent("Ship it on Friday."));
      expect(card).not.toHaveTextContent("Monday");
      expect(getIssueSummary).toHaveBeenCalledWith("CORE-1");
      expect(getIssue).not.toHaveBeenCalled();
      expect(card.querySelector("a")).toHaveAttribute(
        "href",
        "/issues/CORE-1/artifacts/design-md?v=2#b-p1"
      );
    } finally {
      view.unmount();
      getReferences.mockRestore();
      getIssue.mockRestore();
      getIssueSummary.mockRestore();
    }
  }
);

test("an unpinned block's card shows its current text, and a block that cannot be read its short form", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(summaryWithSpec());
  const current = pinnedRead({ state: "changed", text: "unused" });
  const getReferences = spyOn(api, "getReferences").mockImplementation((reference) =>
    reference === "dispatch://CORE-1/spec#b-p1"
      ? Promise.resolve({ ...current, node: { ...current.node, pin: undefined } })
      : Promise.reject(new Error("no block"))
  );
  const view = render(
    <Harness>
      <Link to="/" {...referenceTriggerProps({ block: { id: "p1" }, key: "CORE-1", kind: "spec" })}>
        the block
      </Link>
      <Link
        to="/"
        {...referenceTriggerProps({ block: { id: "gone" }, key: "CORE-1", kind: "spec" })}
      >
        the deleted block
      </Link>
    </Harness>
  );
  try {
    act(() => {
      screen.getByRole("link", { name: "the block" }).focus();
    });
    const card = screen.getByRole("tooltip");
    await waitFor(() => expect(card).toHaveTextContent("Ship it on Monday."));
    expect(card).toHaveTextContent("CORE-1 · Design.md");
    expect(card).not.toHaveTextContent("Version");
    expect(card.querySelector("a")).toHaveAttribute("href", "/issues/CORE-1/spec#b-p1");

    act(() => {
      screen.getByRole("link", { name: "the deleted block" }).focus();
    });
    await waitFor(() =>
      expect(getReferences).toHaveBeenCalledWith("dispatch://CORE-1/spec#b-gone", { view: "node" })
    );
    await act(async () => {});
    expect(screen.getByRole("tooltip").textContent).toBe("CORE-1 spec block");
  } finally {
    view.unmount();
    getReferences.mockRestore();
    getIssueSummary.mockRestore();
  }
});

test.each([
  [
    "a comment block deleted by its author",
    {
      block: { id: "b2" },
      id: "11111111-1111-4111-8111-111111111111",
      key: "CORE-1",
      kind: "comment",
    } as const,
    new ApiError(404, { code: "NOT_FOUND", error: "no block" }),
    undefined,
  ],
  [
    "a spec block deleted by a document edit",
    { block: { id: "p1" }, key: "CORE-1", kind: "spec" } as const,
    new ApiError(404, { code: "NOT_FOUND", error: "no block" }),
    undefined,
  ],
  [
    "a spec block whose refresh failed with a 500",
    { block: { id: "p1" }, key: "CORE-1", kind: "spec" } as const,
    new ApiError(500, { code: "INTERNAL", error: "boom" }),
    ["Ship it on Friday."],
  ],
  [
    "a pinned spec block whose refresh answers it removed",
    { block: { id: "p1", pin: "2" }, key: "CORE-1", kind: "spec" } as const,
    pinnedRead({ removed_version: 4, state: "removed", text: "Ship it on Friday." }),
    ["Version 2", "Removed in version 4", "Ship it on Friday."],
  ],
] as const)(
  "an open card of %s shows what the refresh leaves it",
  async (_case, route, refresh, kept) => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(summaryWithSpec());
    const getComment = spyOn(api, "getComment").mockResolvedValue(commentRead());
    const first = pinnedRead({ state: "unchanged", text: "Ship it on Friday." });
    const getReferences = spyOn(api, "getReferences")
      .mockResolvedValueOnce({
        ...first,
        node: {
          ...first.node,
          made_by: [{ id: "alice", kind: "user" }],
          pin: "pin" in route.block ? first.node.pin : undefined,
          text: "Ship it on Friday.",
        },
      })
      .mockImplementationOnce(() =>
        refresh instanceof Error ? Promise.reject(refresh) : Promise.resolve(refresh)
      );
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <Link to="/" {...referenceTriggerProps(route)}>
            the block
          </Link>
          <RefPreviewHost />
        </QueryClientProvider>
      </MemoryRouter>
    );
    try {
      act(() => {
        screen.getByRole("link", { name: "the block" }).focus();
      });
      const card = screen.getByRole("tooltip");
      await waitFor(() => expect(card).toHaveTextContent("Ship it on Friday."));

      await act(() => queryClient.refetchQueries({ queryKey: ["references", "to"] }));
      expect(getReferences).toHaveBeenCalledTimes(2);
      const after = screen.getByRole("tooltip");
      if (kept === undefined) {
        await waitFor(() => expect(after.textContent).toBe(shortForm(route)));
      } else {
        for (const text of kept) {
          expect(after).toHaveTextContent(text);
        }
      }
    } finally {
      view.unmount();
      getReferences.mockRestore();
      getComment.mockRestore();
      getIssueSummary.mockRestore();
    }
  }
);

test("a comment or message block's card names its item and author, a comment's pin as a revision, and the block's text", async () => {
  const comment = "11111111-1111-4111-8111-111111111111";
  const message = "33333333-3333-4333-8333-333333333333";
  const getIssue = mockIssues();
  const getComment = spyOn(api, "getComment");
  const getIssueSummary = spyOn(api, "getIssueSummary");
  const getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary");
  const getReferences = spyOn(api, "getReferences").mockImplementation((reference) =>
    Promise.resolve(
      reference.includes("/comment/")
        ? {
            edges: [],
            node: {
              ...graphNodeFields(),
              block_id: "b2",
              changed_version: 2,
              id: `comment/${comment}#b2`,
              issue_key: "CORE-1",
              kind: "block",
              made_by: [{ id: "alice", kind: "user" }],
              parent: { id: comment, kind: "comment", ref: `dispatch://CORE-1/comment/${comment}` },
              pin: {
                ref: `dispatch://CORE-1/comment/${comment}#b-b2@v1`,
                state: "changed",
                text: "Beta, as first written.",
                version: 1,
              },
              project: "CORE",
              ref: `dispatch://CORE-1/comment/${comment}#b-b2`,
              text: "Beta, as edited.",
            },
          }
        : {
            edges: [],
            node: {
              ...graphNodeFields(),
              block_id: "b1",
              id: `message/${message}#b1`,
              issue_key: "CORE-1",
              kind: "block",
              made_by: [{ id: "bob", kind: "user" }],
              parent: { id: message, kind: "message", ref: `dispatch://CORE-1/message/${message}` },
              project: "CORE",
              ref: `dispatch://CORE-1/message/${message}#b-b1`,
              text: "The message's first paragraph.",
            },
          }
    )
  );
  const view = render(
    <Harness>
      <Link
        to="/"
        {...referenceTriggerProps({
          block: { id: "b2", pin: "1" },
          id: comment,
          key: "CORE-1",
          kind: "comment",
        })}
      >
        the comment block
      </Link>
      <Link
        to="/"
        {...referenceTriggerProps({
          block: { id: "b1" },
          id: message,
          key: "CORE-1",
          kind: "message",
        })}
      >
        the message block
      </Link>
      <Link
        to="/"
        {...referenceTriggerProps({
          block: { id: "b2" },
          item: { id: comment, kind: "comment" },
          kind: "document",
          project: "CORE",
          slug: "plan-md",
        })}
      >
        the document comment block
      </Link>
    </Harness>
  );
  try {
    act(() => {
      screen.getByRole("link", { name: "the comment block" }).focus();
    });
    const card = screen.getByRole("tooltip");
    await waitFor(() => expect(card).toHaveTextContent("Beta, as first written."));
    expect(getReferences).toHaveBeenCalledWith(`dispatch://CORE-1/comment/${comment}#b-b2@v1`, {
      view: "node",
    });
    expect(card).toHaveTextContent("CORE-1 · Comment · alice");
    expect(card).toHaveTextContent("Revision 1");
    expect(card).toHaveTextContent("Changed in revision 2");
    expect(card).not.toHaveTextContent("as edited");
    expect(card.querySelector("a")).toHaveAttribute(
      "href",
      `/issues/CORE-1/comments/${comment}#b-b2`
    );

    act(() => {
      screen.getByRole("link", { name: "the message block" }).focus();
    });
    await waitFor(() =>
      expect(screen.getByRole("tooltip")).toHaveTextContent("The message's first paragraph.")
    );
    const messageCard = screen.getByRole("tooltip");
    expect(messageCard).toHaveTextContent("CORE-1 · Message · bob");
    expect(messageCard).not.toHaveTextContent("Revision");
    expect(messageCard.querySelector("a")).toHaveAttribute(
      "href",
      `/issues/CORE-1/messages/${message}#b-b1`
    );

    act(() => {
      screen.getByRole("link", { name: "the document comment block" }).focus();
    });
    await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("Comment · alice"));
    expect(getReferences).toHaveBeenCalledWith(
      `dispatch://CORE/artifact/plan-md/comment/${comment}#b-b2`,
      { view: "node" }
    );
    expect(getComment).not.toHaveBeenCalled();
    expect(getIssue).not.toHaveBeenCalled();
    expect(getIssueSummary).not.toHaveBeenCalled();
    expect(getProjectDocumentSummary).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getReferences.mockRestore();
    getProjectDocumentSummary.mockRestore();
    getIssueSummary.mockRestore();
    getComment.mockRestore();
    getIssue.mockRestore();
  }
});

test("a comment block's card reads a #id in its text against the document its parent names", async () => {
  const comment = "11111111-1111-4111-8111-111111111111";
  const getIssue = mockIssues();
  const answers = answerQuestionOf("comment", comment);
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: {
      ...graphNodeFields(),
      block_id: "b2",
      id: `comment/${comment}#b2`,
      issue_key: "CORE-1",
      kind: "block",
      made_by: [{ id: "alice", kind: "user" }],
      parent: {
        id: comment,
        kind: "comment",
        question_document: NAMED_DOCUMENT,
        ref: `dispatch://CORE-1/comment/${comment}`,
      },
      project: "CORE",
      ref: `dispatch://CORE-1/comment/${comment}#b-b2`,
      text: "Decide #q2 now.",
    },
  });
  const view = render(
    <Harness>
      <Link
        to="/"
        {...referenceTriggerProps({
          block: { id: "b2" },
          id: comment,
          key: "CORE-1",
          kind: "comment",
        })}
      >
        the comment block
      </Link>
    </Harness>
  );
  try {
    act(() => {
      screen.getByRole("link", { name: "the comment block" }).focus();
    });
    const card = screen.getByRole("tooltip");
    await waitFor(() =>
      expect(card.querySelector(`[data-dispatch-ref="${NAMED_ASK}"]`)?.textContent).toBe(
        NAMED_QUESTION
      )
    );
    expect(card).toHaveTextContent(`Decide ${NAMED_QUESTION} now.`);
    expect(answers.questions.mock.calls).toEqual([["artifact", NAMED_DOCUMENT]]);
  } finally {
    view.unmount();
    getReferences.mockRestore();
    answers.restore();
    getIssue.mockRestore();
  }
});

test("an ask part's card names the ask and its author, its pin a revision, and the part's text", async () => {
  const ask = "22222222-2222-4222-8222-222222222222";
  const getIssue = mockIssues();
  const getAsk = spyOn(api, "getAsk");
  const getIssueSummary = spyOn(api, "getIssueSummary");
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: {
      ...graphNodeFields(),
      block_id: "b3",
      changed_version: 2,
      id: `ask/${ask}#b3`,
      issue_key: "CORE-1",
      kind: "block",
      made_by: [{ id: "alice", kind: "user" }],
      parent: { id: ask, kind: "ask", ref: `dispatch://CORE-1/ask/${ask}` },
      pin: {
        ref: `dispatch://CORE-1/ask/${ask}#b-b3@v1`,
        state: "changed",
        text: "Tuesday — Ship once the review lands.",
        version: 1,
      },
      project: "CORE",
      ref: `dispatch://CORE-1/ask/${ask}#b-b3`,
      text: "Tuesday — Ship once the review lands and the queue is green.",
    },
  });
  const view = render(
    <Harness>
      <Link
        to="/"
        {...referenceTriggerProps({
          block: { id: "b3", pin: "1" },
          id: ask,
          key: "CORE-1",
          kind: "ask",
        })}
      >
        the ask part
      </Link>
    </Harness>
  );
  try {
    act(() => {
      screen.getByRole("link", { name: "the ask part" }).focus();
    });
    const card = screen.getByRole("tooltip");
    await waitFor(() => expect(card).toHaveTextContent("Tuesday — Ship once the review lands."));
    expect(getReferences).toHaveBeenCalledWith(`dispatch://CORE-1/ask/${ask}#b-b3@v1`, {
      view: "node",
    });
    expect(card).toHaveTextContent("CORE-1 · Ask · alice");
    expect(card).toHaveTextContent("Revision 1");
    expect(card).toHaveTextContent("Changed in revision 2");
    expect(card.querySelector("a")).toHaveAttribute("href", `/issues/CORE-1/asks/${ask}#b-b3`);
    expect(getAsk).not.toHaveBeenCalled();
    expect(getIssue).not.toHaveBeenCalled();
    expect(getIssueSummary).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getReferences.mockRestore();
    getIssueSummary.mockRestore();
    getAsk.mockRestore();
    getIssue.mockRestore();
  }
});

test("an ask part's card links the key after the byte order mark its text opens with, and a comment block's card of the same text links nothing", async () => {
  const ask = "22222222-2222-4222-8222-222222222222";
  const comment = "11111111-1111-4111-8111-111111111111";
  const getReferences = spyOn(api, "getReferences").mockImplementation(async (reference) => {
    const [holder, id] = reference.includes("/ask/")
      ? (["ask", ask] as const)
      : (["comment", comment] as const);
    return {
      edges: [],
      node: {
        ...graphNodeFields(),
        block_id: "b1",
        id: `${holder}/${id}#b1`,
        issue_key: "CORE-1",
        kind: "block",
        made_by: [{ id: "alice", kind: "user" }],
        parent: { id, kind: holder, ref: `dispatch://CORE-1/${holder}/${id}` },
        project: "CORE",
        ref: reference,
        text: "\ufeffCORE-1 needs review",
      },
    };
  });
  const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["issue-summary", "CORE-1"], {
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Design decision",
  } satisfies IssueReferenceSummary);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Link
          to="/"
          {...referenceTriggerProps({ block: { id: "b1" }, id: ask, key: "CORE-1", kind: "ask" })}
        >
          the ask part
        </Link>
        <Link
          to="/"
          {...referenceTriggerProps({
            block: { id: "b1" },
            id: comment,
            key: "CORE-1",
            kind: "comment",
          })}
        >
          the comment block
        </Link>
        <RefPreviewHost />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    act(() => {
      screen.getByRole("link", { name: "the ask part" }).focus();
    });
    await waitFor(() =>
      expect(
        [...screen.getByRole("tooltip").querySelectorAll("[data-dispatch-ref]")].map((reference) =>
          reference.getAttribute("data-dispatch-ref")
        )
      ).toEqual(["dispatch://CORE-1"])
    );

    act(() => {
      screen.getByRole("link", { name: "the comment block" }).focus();
    });
    await waitFor(() => {
      const card = screen.getByRole("tooltip");
      expect(card).toHaveTextContent("Comment · alice");
      expect(card).toHaveTextContent("CORE-1 needs review");
    });
    expect(screen.getByRole("tooltip").querySelector("[data-dispatch-ref]")).toBeNull();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
    getReferences.mockRestore();
  }
});

test("a comment card names its agent by its current title and state, without a second link", async () => {
  const getIssue = mockIssues();
  const commentRead: CommentRead = {
    comment: {
      id: "comment-1",
      issue_key: "CORE-1",
      author: { id: "ses-hover", kind: "session", origin: { session_title: "Stamped title" } },
      body: "Looks good.",
      anchor: null,
      reply_to: null,
      ask_id: null,
      turn: null,
      resolved: false,
      resolved_by: null,
      resolved_at: null,
      edited_at: null,
      suggestion: null,
      created_at: "2026-09-09T00:00:00Z",
      ...commentDeliveryFields(),
    },
    replies: [],
  };
  const getComment = spyOn(api, "getComment").mockResolvedValue(commentRead);
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([
      {
        capabilities: [],
        dir: "/work",
        host: "m1",
        last_activity: null,
        last_seen: Date.now(),
        machine_id: "m1",
        open_asks: 0,
        roles: [],
        session_id: "ses-hover",
        state: "live",
        title: "Current title",
      },
    ])
  );
  jest.useFakeTimers();
  const view = render(
    <Harness>
      <Link
        to="/issues/CORE-1/comments/comment-1"
        {...referenceTriggerProps({ id: "comment-1", key: "CORE-1", kind: "comment" })}
      >
        the comment
      </Link>
    </Harness>
  );
  try {
    // A hover-intent pointer: user-event's hover names no pointerType, which this site needs.
    fireEvent.pointerOver(screen.getByRole("link", { name: "the comment" }), {
      pointerType: "mouse",
    });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    const card = screen.getByRole("tooltip");
    jest.useRealTimers();
    await waitFor(() =>
      expect(card.querySelector('[data-agent-name="ses-hover"]')?.textContent).toBe("Current title")
    );
    const agent = card.querySelector('[data-agent-name="ses-hover"]');
    expect(agent).toHaveAttribute("data-agent-state", "running");
    expect(agent?.querySelector('[role="img"]')).toHaveAttribute("aria-label", "Running");
    expect(card.querySelectorAll("a")).toHaveLength(1);
  } finally {
    view.unmount();
    listAgentStates.mockRestore();
    getComment.mockRestore();
    getIssue.mockRestore();
  }
});

test("a comment card of a deleted comment reads as deleted and gives no part of its body", async () => {
  const getIssue = mockIssues();
  const commentRead: CommentRead = {
    comment: {
      id: "comment-1",
      issue_key: "CORE-1",
      author: { id: "alice", kind: "user" },
      body: "",
      anchor: null,
      reply_to: null,
      ask_id: null,
      turn: null,
      resolved: false,
      resolved_by: null,
      resolved_at: null,
      edited_at: null,
      suggestion: null,
      created_at: "2026-09-09T00:00:00Z",
      ...commentDeliveryFields(),
      deleted_at: "2026-09-09T01:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
    },
    replies: [],
  };
  const getComment = spyOn(api, "getComment").mockResolvedValue(commentRead);
  jest.useFakeTimers();
  const view = render(
    <Harness>
      <Link
        to="/issues/CORE-1/comments/comment-1"
        {...referenceTriggerProps({ id: "comment-1", key: "CORE-1", kind: "comment" })}
      >
        the comment
      </Link>
    </Harness>
  );
  try {
    // The hover card opens on a pointer, and only a real pointer event starts its open delay.
    fireEvent.pointerOver(screen.getByRole("link", { name: "the comment" }), {
      pointerType: "mouse",
    });
    act(() => {
      jest.advanceTimersByTime(REF_PREVIEW_OPEN_DELAY_MS);
    });
    const card = screen.getByRole("tooltip");
    jest.useRealTimers();
    await waitFor(() => expect(card.textContent).toContain("Deleted by alice"));
  } finally {
    view.unmount();
    getComment.mockRestore();
    getIssue.mockRestore();
  }
});

function commentRead(overrides: Partial<CommentRead["comment"]> = {}): CommentRead {
  return {
    comment: {
      id: "comment-1",
      issue_key: "CORE-1",
      author: { id: "alice", kind: "user" },
      body: "Looks good.",
      anchor: null,
      reply_to: null,
      ask_id: null,
      turn: null,
      resolved: false,
      resolved_by: null,
      resolved_at: null,
      edited_at: null,
      suggestion: null,
      created_at: "2026-09-09T00:00:00Z",
      ...commentDeliveryFields(),
      ...overrides,
    },
    replies: [],
  };
}

test("a comment or message card marks an edited post after its author, and a standing one not at all", async () => {
  const message = "33333333-3333-4333-8333-333333333333";
  const getIssue = mockIssues();
  // Every message is the comment with its id, so the message's card reads the comment.
  const getComment = spyOn(api, "getComment").mockImplementation(async (id) =>
    id === message
      ? {
          comment: movedMessage({
            author: { id: "bob", kind: "user" },
            body: "Ship it.",
            broadcast_id: null,
            created_at: "2026-09-09T00:00:00Z",
            deliveries: [],
            ...messageCorrectionFields(),
            id: message,
            in_reply_to: null,
            issue_key: "CORE-1",
            reply_block: null,
            target: "session:planner-session",
          }),
          replies: [],
        }
      : commentRead({ edited_at: "2026-09-09T01:00:00Z" })
  );
  const view = render(
    <Harness>
      <Link to="/" {...referenceTriggerProps({ id: "comment-1", key: "CORE-1", kind: "comment" })}>
        the comment
      </Link>
      <Link to="/" {...referenceTriggerProps({ id: message, key: "CORE-1", kind: "message" })}>
        the message
      </Link>
    </Harness>
  );
  try {
    act(() => {
      screen.getByRole("link", { name: "the comment" }).focus();
    });
    await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("Looks good."));
    expect(screen.getByRole("tooltip")).toHaveTextContent("alice · edited");

    act(() => {
      screen.getByRole("link", { name: "the message" }).focus();
    });
    await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("Ship it."));
    expect(screen.getByRole("tooltip")).not.toHaveTextContent("edited");
  } finally {
    view.unmount();
    getComment.mockRestore();
    getIssue.mockRestore();
  }
});

test("a block card marks its post's edit, and a block of a deleted post says the post is deleted", async () => {
  const comment = "11111111-1111-4111-8111-111111111111";
  const standing = "44444444-4444-4444-8444-444444444444";
  const getIssue = mockIssues();
  const getComment = spyOn(api, "getComment").mockImplementation((id) =>
    Promise.resolve(
      id === comment
        ? commentRead({
            body: "",
            deleted_at: "2026-09-09T02:00:00Z",
            deleted_by: { id: "alice", kind: "user" },
            id,
          })
        : commentRead({ id })
    )
  );
  const blockNode = (block: string, editedAt: string | undefined): GraphReferences => ({
    edges: [],
    node: {
      ...graphNodeFields(),
      block_id: block,
      edited_at: editedAt,
      id: `comment/${comment}#${block}`,
      issue_key: "CORE-1",
      kind: "block",
      made_by: [{ id: "alice", kind: "user" } as const],
      parent: { id: comment, kind: "comment", ref: `dispatch://CORE-1/comment/${comment}` },
      project: "CORE",
      ref: `dispatch://CORE-1/comment/${comment}#b-${block}`,
      text: `Text of ${block}.`,
    },
  });
  const getReferences = spyOn(api, "getReferences").mockImplementation((reference) => {
    if (reference.endsWith("#b-b1"))
      return Promise.resolve(blockNode("b1", "2026-09-09T01:00:00Z"));
    if (reference.endsWith("#b-b2")) return Promise.resolve(blockNode("b2", undefined));
    return Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "block gone" }));
  });
  const blockLink = (item: string, block: string, name: string) => (
    <Link
      to="/"
      {...referenceTriggerProps({
        block: { id: block },
        id: item,
        key: "CORE-1",
        kind: "comment",
      })}
    >
      {name}
    </Link>
  );
  const view = render(
    <Harness>
      {blockLink(comment, "b1", "the edited block")}
      {blockLink(comment, "b2", "the standing block")}
      {blockLink(comment, "b3", "the deleted block")}
      {blockLink(standing, "b4", "the gone block")}
    </Harness>
  );
  try {
    act(() => {
      screen.getByRole("link", { name: "the edited block" }).focus();
    });
    await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("Text of b1."));
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1 · Comment · alice · edited");

    act(() => {
      screen.getByRole("link", { name: "the standing block" }).focus();
    });
    await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("Text of b2."));
    expect(screen.getByRole("tooltip")).not.toHaveTextContent("edited");
    expect(getComment).not.toHaveBeenCalled();

    act(() => {
      screen.getByRole("link", { name: "the deleted block" }).focus();
    });
    await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("Deleted by alice"));
    expect(screen.getByRole("tooltip")).toHaveTextContent("CORE-1 · Comment");
    expect(getComment).toHaveBeenCalledWith(comment);

    act(() => {
      screen.getByRole("link", { name: "the gone block" }).focus();
    });
    await waitFor(() => expect(getComment).toHaveBeenCalledWith(standing));
    await act(async () => {});
    expect(screen.getByRole("tooltip").textContent).toBe(
      shortForm({ block: { id: "b4" }, id: standing, key: "CORE-1", kind: "comment" })
    );
  } finally {
    view.unmount();
    getReferences.mockRestore();
    getComment.mockRestore();
    getIssue.mockRestore();
  }
});

function drawGoneBlock(comment: CommentRead) {
  const getIssue = mockIssues();
  const getComment = spyOn(api, "getComment").mockResolvedValue(comment);
  const getReferences = spyOn(api, "getReferences").mockRejectedValue(
    new ApiError(404, { code: "NOT_FOUND", error: "block gone" })
  );
  const view = render(
    <Harness>
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`See [the second step](dispatch://CORE-1/comment/${comment.comment.id}#b-b3) first.`}
      />
    </Harness>
  );
  return {
    getComment,
    view,
    restore() {
      view.unmount();
      getReferences.mockRestore();
      getComment.mockRestore();
      getIssue.mockRestore();
    },
  };
}

test("a reference to a block of a deleted post keeps its link and its card says the post was deleted", async () => {
  const deleted = "55555555-5555-4555-8555-555555555555";
  const drawn = drawGoneBlock(
    commentRead({
      body: "",
      deleted_at: "2026-09-09T02:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
      id: deleted,
    })
  );
  try {
    await waitFor(() => expect(drawn.getComment).toHaveBeenCalledWith(deleted));
    const link = await screen.findByRole("link", { name: "the second step" });
    act(() => {
      link.focus();
    });
    await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("Deleted by alice"));
    expect(screen.getByRole("link", { name: "the second step" })).toBe(link);
    expect(drawn.view.container.querySelector("[data-dispatch-missing]")).toBeNull();
  } finally {
    drawn.restore();
  }
});

test("a link and its hover card mark the block of a deleted document as deleted", async () => {
  const reference = "dispatch://CORE-1/artifact/notes-md#b-p1";
  const payload = {
    code: "ARTIFACT_DELETED",
    deleted_at: "2026-09-09T02:00:00Z",
    deleted_by: { id: "alice", kind: "user" as const },
    error: "artifact notes-md was deleted",
  };
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    ...summaryWithSpec(),
    documents: [],
  });
  const getReferences = spyOn(api, "getReferences").mockRejectedValue(new ApiError(410, payload));
  const view = render(
    <Harness>
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`See ${reference} first, then [the second step](${reference}).`}
      />
    </Harness>
  );
  try {
    const link = await screen.findByRole("link", { name: "Deleted by alice" });
    expect(link.querySelector("[data-post-deleted]")).not.toBeNull();
    const worded = screen.getByRole("link", { name: "Deleted by alice · the second step" });
    expect(worded.querySelector("[data-post-deleted]")).not.toBeNull();
    expect(view.container.querySelector("[data-dispatch-missing]")).toBeNull();
    act(() => {
      link.focus();
    });
    await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("Deleted by alice"));
    expect(link).toHaveAttribute("aria-describedby", screen.getByRole("tooltip").id);
  } finally {
    view.unmount();
    getReferences.mockRestore();
    getIssueSummary.mockRestore();
  }
});

test("a reference to a block a standing post never held reads as the words written, with no link", async () => {
  const standing = "66666666-6666-4666-8666-666666666666";
  const drawn = drawGoneBlock(commentRead({ id: standing }));
  try {
    await waitFor(() =>
      expect(drawn.view.container.querySelectorAll("[data-dispatch-missing]")).toHaveLength(1)
    );
    expect(screen.queryByRole("link", { name: "the second step" })).toBeNull();
    expect(drawn.view.container.textContent).toContain("See the second step first.");
  } finally {
    drawn.restore();
  }
});

test("the hover card of an issue the page holds whole draws its title at once, in that shape", async () => {
  const answered = Promise.withResolvers<IssueDetails>();
  const getIssue = spyOn(api, "getIssue").mockReturnValue(answered.promise as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const whole = issueQuery("CORE-1", true);
  client.setQueryData(whole.queryKey, issues["CORE-1"]);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Link to="/issues/CORE-1" {...referenceTriggerProps({ key: "CORE-1", kind: "issue" })}>
          first
        </Link>
        <RefPreviewHost />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await act(async () => {
      screen.getByRole("link", { name: "first" }).focus();
    });
    const card = screen.getByRole("tooltip");
    expect(card, "the card drew its title from the read the page holds").toHaveTextContent(
      "Design decision"
    );
    await waitFor(() => expect(getIssue).toHaveBeenCalledTimes(1));
    expect(client.getQueryState(whole.queryKey)?.fetchStatus).toBe("fetching");
    expect(client.getQueryState(issueQuery("CORE-1").queryKey)).toBeUndefined();
  } finally {
    view.unmount();
    answered.resolve(issues["CORE-1"] as IssueDetails);
    getIssue.mockRestore();
  }
});

test("the hover card draws the newer answer when the page's shape is the older one", async () => {
  const answered = Promise.withResolvers<IssueDetails>();
  const getIssue = spyOn(api, "getIssue").mockReturnValue(answered.promise as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const older = issues["CORE-1"] as IssueDetails;
  client.setQueryData(["issue", "CORE-1", "full"], older, { updatedAt: Date.now() - 60_000 });
  client.setQueryData(
    ["issue", "CORE-1"],
    { ...older, title: "Renamed since" },
    { updatedAt: Date.now() }
  );
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Link to="/issues/CORE-1" {...referenceTriggerProps({ key: "CORE-1", kind: "issue" })}>
          first
        </Link>
        <RefPreviewHost />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await act(async () => {
      screen.getByRole("link", { name: "first" }).focus();
    });
    const card = screen.getByRole("tooltip");
    expect(card, "the card drew the older of the two answers it holds").toHaveTextContent(
      "Renamed since"
    );
  } finally {
    answered.resolve(older);
    view.unmount();
    getIssue.mockRestore();
  }
});

test("the hover card keeps the newer answer after an act writes both cached shapes", async () => {
  const answered = Promise.withResolvers<IssueDetails>();
  const getIssue = spyOn(api, "getIssue").mockReturnValue(answered.promise as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const older = { ...(issues["CORE-1"] as IssueDetails), updated_at: "2026-09-09T00:00:00Z" };
  const newer = { ...older, title: "Renamed since", updated_at: "2026-09-09T00:05:00Z" };
  client.setQueryData(["issue", "CORE-1", "full"], older, { updatedAt: Date.now() - 60_000 });
  client.setQueryData(["issue", "CORE-1"], newer, { updatedAt: Date.now() - 30_000 });
  for (const key of [
    ["issue", "CORE-1"],
    ["issue", "CORE-1", "full"],
  ]) {
    client.setQueryData<IssueDetails>(key, (current) =>
      current === undefined ? undefined : { ...current, components: older.components }
    );
  }
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Link to="/issues/CORE-1" {...referenceTriggerProps({ key: "CORE-1", kind: "issue" })}>
          first
        </Link>
        <RefPreviewHost />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await act(async () => {
      screen.getByRole("link", { name: "first" }).focus();
    });
    expect(
      screen.getByRole("tooltip"),
      "an act that touched both entries handed the reader the older answer"
    ).toHaveTextContent("Renamed since");
  } finally {
    answered.resolve(older);
    view.unmount();
    getIssue.mockRestore();
  }
});

test("the hover card takes the later of two answers whose moments differ only in their fraction", async () => {
  const answered = Promise.withResolvers<IssueDetails>();
  const getIssue = spyOn(api, "getIssue").mockReturnValue(answered.promise as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const base = issues["CORE-1"] as IssueDetails;
  const whole = { ...base, title: "Renamed since", updated_at: "2026-09-09T00:00:00.12Z" };
  const narrow = { ...base, updated_at: "2026-09-09T00:00:00.1Z" };
  client.setQueryData(["issue", "CORE-1", "full"], whole, { updatedAt: Date.now() - 60_000 });
  client.setQueryData(["issue", "CORE-1"], narrow, { updatedAt: Date.now() });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Link to="/issues/CORE-1" {...referenceTriggerProps({ key: "CORE-1", kind: "issue" })}>
          first
        </Link>
        <RefPreviewHost />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await act(async () => {
      screen.getByRole("link", { name: "first" }).focus();
    });
    expect(
      screen.getByRole("tooltip"),
      "the card took the earlier answer, ordering the moments as text"
    ).toHaveTextContent("Renamed since");
  } finally {
    answered.resolve(narrow);
    view.unmount();
    getIssue.mockRestore();
  }
});

test("the hover card of an issue whose whole read is still in flight sends no second read", async () => {
  const answered = Promise.withResolvers<IssueDetails>();
  const getIssue = spyOn(api, "getIssue").mockReturnValue(answered.promise as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const pending = client.fetchQuery({
    queryFn: () => answered.promise,
    queryKey: ["issue", "CORE-1", "full"],
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Link to="/issues/CORE-1" {...referenceTriggerProps({ key: "CORE-1", kind: "issue" })}>
          first
        </Link>
        <RefPreviewHost />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await act(async () => {
      screen.getByRole("link", { name: "first" }).focus();
    });
    await act(async () => {});
    expect(
      getIssue.mock.calls.map(([, query]) => query),
      "the card asked for the other shape beside a read already on its way"
    ).toStrictEqual([]);
    answered.resolve(issues["CORE-1"] as IssueDetails);
    await act(async () => {
      await pending;
    });
  } finally {
    view.unmount();
    getIssue.mockRestore();
  }
});

test("the hover card draws the newer held title while joining the whole issue refresh", async () => {
  const answered = Promise.withResolvers<IssueDetails>();
  const getIssue = spyOn(api, "getIssue").mockReturnValue(answered.promise as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const whole = issueQuery("CORE-1", true);
  const older = issues["CORE-1"] as IssueDetails;
  client.setQueryData(whole.queryKey, older);
  client.setQueryData(issueQuery("CORE-1").queryKey, {
    ...older,
    title: "Renamed since",
    updated_at: "2026-09-09T00:05:00Z",
  });
  const pending = client.fetchQuery(whole);
  const newest = { ...older, title: "Newest title", updated_at: "2026-09-09T00:10:00Z" };
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Link to="/issues/CORE-1" {...referenceTriggerProps({ key: "CORE-1", kind: "issue" })}>
          first
        </Link>
        <RefPreviewHost />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(client.getQueryState(whole.queryKey)?.fetchStatus).toBe("fetching");
    expect(getIssue).toHaveBeenCalledTimes(1);
    await act(async () => {
      screen.getByRole("link", { name: "first" }).focus();
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("Renamed since");
    expect(getIssue).toHaveBeenCalledTimes(1);

    await act(async () => {
      answered.resolve(newest);
      await pending;
    });
    await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("Newest title"));
    expect(getIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    answered.resolve(newest);
    await pending;
    getIssue.mockRestore();
  }
});

test("the hover card reuses a pending narrow issue read while drawing the held title", async () => {
  const answered = Promise.withResolvers<IssueDetails>();
  const getIssue = spyOn(api, "getIssue").mockReturnValue(answered.promise as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const held = issues["CORE-1"] as IssueDetails;
  const whole = issueQuery("CORE-1", true);
  client.setQueryData(whole.queryKey, held, { updatedAt: Date.now() - 60_000 });
  const pending = client.fetchQuery(issueQuery("CORE-1"));
  const newest = { ...held, title: "Renamed in Inbox", updated_at: "2026-09-09T00:05:00Z" };
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <Link to="/issues/CORE-1" {...referenceTriggerProps({ key: "CORE-1", kind: "issue" })}>
          first
        </Link>
        <RefPreviewHost />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    expect(getIssue).toHaveBeenCalledTimes(1);
    await act(async () => {
      screen.getByRole("link", { name: "first" }).focus();
    });
    expect(screen.getByRole("tooltip")).toHaveTextContent("Design decision");
    expect(getIssue).toHaveBeenCalledTimes(1);
    expect(client.getQueryState(whole.queryKey)?.fetchStatus).toBe("idle");

    await act(async () => {
      answered.resolve(newest);
      await pending;
    });
    await waitFor(() => expect(screen.getByRole("tooltip")).toHaveTextContent("Renamed in Inbox"));
    expect(getIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    answered.resolve(newest);
    await pending;
    getIssue.mockRestore();
  }
});
