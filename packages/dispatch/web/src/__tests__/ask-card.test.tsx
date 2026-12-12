import { afterAll, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { RenderResult } from "@testing-library/react";
// biome-ignore lint/style/noRestrictedImports: a paste and a drop of files, a form's own submit, the same-task pair of presses, a press on a control the send holds disabled, and a key that must not press the button it reaches
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../api/client";
import type {
  AnswerAskInput,
  Artifact,
  ArtifactApproval,
  Ask,
  AskEdit,
  AskRead,
  Comment,
  CreateCommentInput,
  InboxRow,
} from "../api/types";
import { ApprovalChip } from "../features/doc/ApprovalChip";
import { setFormRefusal } from "../features/doc/form-refusals";
import { AskCard } from "../features/inbox/AskCard";
import { AskReplyComposer } from "../features/inbox/AskThread";
import type { OwnedAsk } from "../features/inbox/ask-name";
import { Inbox } from "../features/inbox/Inbox";
import {
  AskAnswerWritesContext,
  useOutstandingAnswerWrites,
} from "../features/inbox/outstanding-answers";
import { emulateChromiumFocusFixup } from "../features/issue-page/chromium-focus-fixup";
import { NoTooltips } from "../features/issue-page/NoTooltips";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { KeymapProvider } from "../features/shell/KeymapProvider";
import { commentDeliveryFields } from "./comment-fixture";
import { realClock, tick } from "./fake-clock";
import { graphNode } from "./graph-fixture";
import { pressHeld } from "./held-press";
import { keyedAttempt } from "./keyed-attempt";
import { architectureTree, issueCollaborators } from "./search-fixture";
import {
  answerArtifactComments,
  answerArtifactReviews,
  answerAskAnswers,
  answerIssueComments,
} from "./send-answers";
import { specFormRefusal, specFormRefusalBody } from "./spec-form-fixture";
import { splitControl } from "./split-action";
import { userOnFakeClock } from "./user";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

const getReferences = spyOn(api, "getReferences").mockResolvedValue({
  edges: [],
  node: graphNode({ id: "ask-1", kind: "ask" }),
});

afterAll(() => {
  getReferences.mockRestore();
});

function ask(overrides: Partial<OwnedAsk> = {}): OwnedAsk {
  return {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { kind: "session", id: "session-1" },
    block_id: null,
    created_at: "2026-09-09T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: "CORE-1",
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [],
    question: "Which option should ship?",
    state: "open",
    waiting_on: "human",
    urgency: "med",
    ...overrides,
  };
}

/** `input` answered. `selected` is the answer as the route table carries it, so a submission
 *  this card made is passed straight in: a submission that picked nothing reads as no options. */
function answered(
  input: OwnedAsk,
  selected: string[] | null | undefined,
  text: string | null = null
): OwnedAsk {
  return {
    ...input,
    answer: { at: "2026-09-09T00:05:00Z", selected: selected ?? null, text, user: "alice" },
    state: "answered",
  };
}

function reply(
  overrides: Partial<Omit<Comment, "resolved_by" | "resolved_at" | "edited_at">> = {}
): Comment {
  return {
    anchor: null,
    ask_id: "ask-1",
    turn: "agent",
    author: { kind: "user", id: "alice" },
    body: "A reply",
    created_at: "2026-09-09T00:01:00Z",
    id: "comment-1",
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_by: null,
    resolved_at: null,
    edited_at: null,
    suggestion: null,
    ...commentDeliveryFields(),
    ...overrides,
  };
}

// Every test provides an explicit (usually empty) thread so mounting AskCard
// never falls through to the default getAskThread, which would issue a real
// fetch in this test environment.
function emptyThread(input: Ask): () => Promise<AskRead> {
  return async () => ({
    ask: input,
    answers: [],
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  });
}

function renderCard(node: ReactNode) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  // The asker is an `AgentName`, whose live link needs a router.
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>{node}</QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, view };
}

/** The Inbox's answer writes (`useOutstandingAnswerWrites`), which a card drawn under an Inbox
 *  answers through: its form reads whether its answer is out from them, not from a write of its
 *  own. */
function AnswerWrites({ children }: { children: ReactNode }): ReactNode {
  const writes = useOutstandingAnswerWrites();
  return <AskAnswerWritesContext value={writes}>{children}</AskAnswerWritesContext>;
}

/** One document of CORE-1 as a header reads it, with the approval the row gives it: its slug and
 *  its reference key come from its name, and `spec.md` is the issue's primary document. The rows
 *  below differ in the approval alone, so the rest of a document stands here once. */
function reviewedDocument(document: {
  id: string;
  name: string;
  approval: ArtifactApproval;
}): Artifact {
  const slug = document.name.replaceAll(".", "-");
  return {
    approval: document.approval,
    created_at: "2026-09-09T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: document.id,
    issue_key: "CORE-1",
    kind: "doc",
    name: document.name,
    primary: document.name === "spec.md",
    project: "CORE",
    ref_key: `CORE-1/${slug}`,
    session_id: null,
    slug,
    versions: [],
  };
}

/** The card's Ask back, from its split button's menu, which sends what the answer box holds as a
 *  question back in one press (offered wherever the action reads Answer). `view` reads the whole
 *  page, the portalled menu with it. */
async function chooseAskBack(user: UserEvent, view: RenderResult): Promise<void> {
  await user.click(view.getByRole("button", { name: "More actions" }));
  await user.click(await view.findByRole("menuitem", { name: "Ask back" }));
}

/** The element a forward Tab reaches from `from`: the next enabled, unhidden focusable element in
 *  document order (nothing these cards render sets a positive tabindex). */
function nextTabStop(from: Element): HTMLElement | undefined {
  const stops = Array.from(
    document.querySelectorAll<HTMLElement>("a[href], button, input, select, textarea, [tabindex]")
  ).filter(
    (element) =>
      element.tabIndex >= 0 && !element.matches(":disabled") && element.closest("[hidden]") === null
  );
  return stops[stops.indexOf(from as HTMLElement) + 1];
}

/** The element a control names in `aria-controls`. */
function controlledBy(control: HTMLElement): HTMLElement | null {
  const id = control.getAttribute("aria-controls");
  return id === null ? null : document.getElementById(id);
}

/** The reply bodies a thread shows, in the order it shows them. */
function shownReplyBodies(container: HTMLElement): (string | null | undefined)[] {
  return Array.from(
    container.querySelectorAll("li"),
    (item) => item.querySelector(".dispatch-markdown")?.textContent
  );
}

test("AskCard links a non-primary block ask to its owning artifact", async () => {
  const input = ask({
    block_artifact: { id: "artifact-design", primary: false, slug: "design-notes" },
    block_id: "decision-1",
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  // The card reads the block's document for the question's marks; this one holds no such block,
  // so the card shows the ask's own question.
  const documentRead = spyOn(api, "getArtifactTextWithBlocks").mockResolvedValue({
    blocks: [],
    markdown: "",
  } as never);
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskCard ask={input} getAskThread={emptyThread(input)} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const link = await view.findByRole("link", { name: "Open in document" });
    expect(link).toHaveAttribute("href", "/issues/CORE-1/artifacts/design-notes#b-decision-1");
  } finally {
    view.unmount();
    documentRead.mockRestore();
  }
});

test("AskCard shows a quote anchor's document and quote", async () => {
  const input = {
    ...ask({
      anchor: {
        artifact_id: "artifact-design",
        block_id: "section-1",
        mark_id: "mark-1",
        orphaned: false,
        quote: "The chosen passage.",
        version: 1,
      },
    }),
    anchor_artifact: {
      name: "Design notes",
      primary: false,
      project: "CORE",
      slug: "design-notes",
    },
  };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskCard ask={input} getAskThread={emptyThread(input)} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const card = view.getByTestId(`ask-${input.id}`);
    const link = await within(card).findByRole("link", { name: "Design notes" });
    expect(link).toHaveAttribute("href", "/issues/CORE-1/artifacts/design-notes#b-section-1");
    expect(within(card).getByText("The chosen passage.", { exact: true })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("AskCard keeps a deleted anchor document's quote", () => {
  const input = ask({
    anchor: {
      artifact_id: "deleted-artifact",
      block_id: "section-1",
      mark_id: "mark-1",
      orphaned: false,
      quote: "The surviving passage.",
      version: 1,
    },
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    expect(view.getByText("The surviving passage.", { exact: true })).toBeTruthy();
    // The deleted document's quote links nowhere; the only link left is the asker's live link.
    expect(view.getAllByRole("link").map((link) => link.getAttribute("href"))).toEqual([
      "/agents/session-1/live",
    ]);
  } finally {
    view.unmount();
  }
});

test("AskCard routes an unlinked quote anchor to its project document", async () => {
  const input = {
    ...ask({
      anchor: {
        artifact_id: "artifact-design",
        block_id: "section-1",
        mark_id: "mark-1",
        orphaned: false,
        quote: "The chosen passage.",
        version: 1,
      },
      issue_key: null,
    }),
    anchor_artifact: {
      name: "Design notes",
      primary: false,
      project: "CORE",
      slug: "design-notes",
    },
  };
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskCard ask={input} getAskThread={emptyThread(input)} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const link = await view.findByRole("link", { name: "Design notes" });
    expect(link).toHaveAttribute("href", "/projects/CORE/documents/design-notes#b-section-1");
  } finally {
    view.unmount();
  }
});

test("AskCard omits a fragment for a legacy quote anchor without a block ID", async () => {
  const input = {
    ...ask(),
    anchor: {
      artifact_id: "artifact-design",
      mark_id: "mark-1",
      orphaned: false,
      quote: "The chosen passage.",
      version: 1,
    },
    anchor_artifact: {
      name: "Design notes",
      primary: true,
      project: "CORE",
      slug: "spec",
    },
  } as unknown as Ask;
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskCard ask={input} getAskThread={emptyThread(input)} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const link = await view.findByRole("link", { name: "Design notes" });
    expect(link).toHaveAttribute("href", "/issues/CORE-1/spec");
  } finally {
    view.unmount();
  }
});

test("AskCard keeps an anchored document link after an answer", async () => {
  const input = answered(
    {
      ...ask({
        anchor: {
          artifact_id: "artifact-design",
          block_id: null,
          mark_id: "mark-1",
          orphaned: false,
          quote: "The chosen passage.",
          version: 1,
        },
      }),
      anchor_artifact: {
        name: "Design notes",
        primary: true,
        project: "CORE",
        slug: "spec",
      },
    },
    ["Ship"]
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskCard ask={input} getAskThread={emptyThread(input)} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    const card = view.getByTestId(`ask-${input.id}`);
    const link = await within(card).findByRole("link", { name: "Design notes" });
    expect(link).toHaveAttribute("href", "/issues/CORE-1/spec");
  } finally {
    view.unmount();
  }
});

test("AskCard exposes medium urgency to screen readers without an inline label", () => {
  const input = ask({ urgency: "med" });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    expect(view.getByRole("article", { name: "Urgency: Medium" })).toBeTruthy();
    // The head names the urgency in one word (`UrgencyWord`'s `card` place; the design's
    // Part 2, 9.2 row 1), and the body says it nowhere.
    expect(view.getByTestId("ask-ask-1").querySelector("[data-ask-urgency]")?.textContent).toBe(
      "Medium"
    );
    expect(view.queryByText("Medium", { exact: true })?.closest("[data-ask-body]")).toBeFalsy();
  } finally {
    view.unmount();
  }
});

test("AskCard names a blocking urgency in its head", () => {
  const input = ask({ urgency: "blocking" });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const card = view.getByRole("article", { name: "Urgency: Blocking" });
    expect(within(card).getByText("Blocking", { exact: true })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

// An untitled session is named by its short form, which sessions started in the same minute
// share; the asker's tooltip, the innermost title a browser shows, carries its full id.
test("an untitled session asker's tooltip carries its full id", () => {
  const input = ask({ author: { id: "0123456789abcdef-untitled", kind: "session" } });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    // The card names a session with no title "An agent", with its whole id as that name's
    // tooltip (`AskBody`'s `unnamedAs`; the design's Part 2, 9.2 row 4). The "⋯" menu's copy
    // handles name the id too, so the name is read by the word the card draws.
    expect(view.getByTitle("0123456789abcdef-untitled")).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("AskCard copies its tmux target and confirms success", async () => {
  const user = userEvent.setup();
  const originalClipboard = navigator.clipboard;
  const writeText = spyOn({ writeText: async () => undefined }, "writeText");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const input = ask({
    author: { id: "session-1", kind: "session", origin: { tmux: "dev:4.7" } },
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    // The session's own handles stand in the card's "⋯" menu now (`AskFrameHead`); open it first.
    await user.click(view.getByRole("button", { name: /^More for / }));
    await user.click(view.getByRole("button", { name: "Copy tmux target dev:4.7" }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith("dev:4.7"));
    expect(await view.findByText("Copied", { exact: true })).toBeTruthy();
  } finally {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    view.unmount();
  }
});

test("AskCard confirms tmux target copy through the legacy clipboard fallback", async () => {
  const user = userEvent.setup();
  const originalClipboard = navigator.clipboard;
  const originalExecCommand = document.execCommand;
  const execCommand = spyOn({ execCommand: (_command: string) => true }, "execCommand");
  Object.defineProperty(document, "execCommand", { configurable: true, value: execCommand });
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
  expect(navigator.clipboard).toBeUndefined();
  const input = ask({
    author: { id: "session-1", kind: "session", origin: { tmux: "dev:4.7" } },
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    // The session's own handles stand in the card's "⋯" menu now (`AskFrameHead`); open it first.
    await user.click(view.getByRole("button", { name: /^More for / }));
    await user.click(view.getByRole("button", { name: "Copy tmux target dev:4.7" }));
    expect(await view.findByText("Copied", { exact: true })).toBeTruthy();
  } finally {
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: originalExecCommand,
    });
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    view.unmount();
  }
});

test("AskCard shows an inline failure when neither clipboard path can copy", async () => {
  const user = userEvent.setup();
  const originalClipboard = navigator.clipboard;
  const originalExecCommand = document.execCommand;
  const execCommand = spyOn({ execCommand: (_command: string) => false }, "execCommand");
  Object.defineProperty(document, "execCommand", { configurable: true, value: execCommand });
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: undefined });
  expect(navigator.clipboard).toBeUndefined();
  const input = ask({
    author: { id: "session-1", kind: "session", origin: { tmux: "dev:4.7" } },
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    // The session's own handles stand in the card's "⋯" menu now (`AskFrameHead`); open it first.
    await user.click(view.getByRole("button", { name: /^More for / }));
    await user.click(view.getByRole("button", { name: "Copy tmux target dev:4.7" }));
    expect(await view.findByText("Copy failed - select the text", { exact: true })).toBeTruthy();
    expect(view.getByText("dev:4.7", { exact: true })).toBeTruthy();
  } finally {
    Object.defineProperty(document, "execCommand", {
      configurable: true,
      value: originalExecCommand,
    });
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    view.unmount();
  }
});

test("AskCard copies its dispatch:// reference under its issue, else under the owning document", async () => {
  const user = userEvent.setup();
  const originalClipboard = navigator.clipboard;
  const writeText = spyOn({ writeText: async () => undefined }, "writeText");
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const issueAsk = ask();
  const documentAsk = ask({ issue_key: null });
  const { view } = renderCard(
    <>
      <AskCard ask={issueAsk} getAskThread={emptyThread(issueAsk)} />
      <AskCard
        ask={documentAsk}
        getAskThread={emptyThread(documentAsk)}
        owner={{ project: "CORE", slug: "design-notes" }}
        variant="compact"
      />
    </>
  );

  try {
    // The copy handles stand in each card's "⋯" menu now, which is drawn closed (`AskFrameHead`;
    // the design's Part 2, 9.2 row 2): open the card's own menu before reading them.
    const menus = view.getAllByRole("button", { name: /^More for / });
    await user.click(menus[0] as HTMLElement);
    await user.click(
      view.getByRole("button", { name: "Copy reference dispatch://CORE-1/ask/ask-1" })
    );
    await waitFor(() => expect(writeText).toHaveBeenCalledWith("dispatch://CORE-1/ask/ask-1"));
    await user.click(menus[1] as HTMLElement);
    await user.click(
      view.getByRole("button", {
        name: "Copy reference dispatch://CORE/artifact/design-notes/ask/ask-1",
      })
    );
    await waitFor(() =>
      expect(writeText).toHaveBeenCalledWith("dispatch://CORE/artifact/design-notes/ask/ask-1")
    );
  } finally {
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: originalClipboard });
    view.unmount();
  }
});

// The same open anchored ask renders in more than one place at once (the issue board and
// the margin both show it) - each mounted AskCard's own answer field must stay independently
// labeled, not collide on an ask.id-derived id shared by every instance.
test("AskCard shows every previous version of an edited question, oldest first", async () => {
  const user = userEvent.setup();
  const editedAt = new Date().toISOString();
  const input = ask({
    edited_at: editedAt,
    options: [{ label: "SSE" }],
    question: "Should we use SSE?",
  });
  const edits: AskEdit[] = [
    {
      at: "2026-09-10T00:00:00Z",
      edited_by: { id: "session-1", kind: "session" },
      previous: {
        multiple: false,
        options: [{ label: "Email" }],
        question: "Should we use email?",
        urgency: "med",
      },
    },
    {
      at: "2026-09-10T01:00:00Z",
      edited_by: { id: "session-1", kind: "session" },
      previous: {
        multiple: false,
        options: [{ label: "Polling" }],
        question: "Should we use polling?",
        urgency: "med",
      },
    },
  ];
  const { view } = renderCard(
    <AskCard
      ask={input}
      getAskThread={async () => ({
        ask: input,
        answers: [],
        claimant: null,
        edits,
        followers: [],
        replies: [],
        route: null,
        route_status: null,
        route_holder: null,
        route_status_reason: null,
      })}
    />
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    await waitFor(() => expect(card).toHaveTextContent("Edited just now"));
    const summary = await view.findByText("Show 2 previous versions");
    const disclosure = summary.closest("details");
    if (!(disclosure instanceof HTMLDetailsElement)) {
      throw new Error("previous question disclosure is missing");
    }
    expect(disclosure.open).toBe(false);
    await user.click(summary);
    expect(disclosure.open).toBe(true);
    expect(await within(disclosure).findByText("Should we use email?")).toBeTruthy();
    expect(within(disclosure).getByText("Should we use polling?")).toBeTruthy();
    expect(within(disclosure).getAllByRole("list", { name: "Options" })[0]?.textContent).toContain(
      "Email"
    );
  } finally {
    view.unmount();
  }
});

test("two AskCard instances for the same ask keep independently labeled answer fields", () => {
  const input = ask();
  const { view } = renderCard(
    <>
      <AskCard ask={input} getAskThread={emptyThread(input)} />
      <AskCard ask={input} getAskThread={emptyThread(input)} />
    </>
  );

  try {
    const fields = view.getAllByLabelText("Your answer");
    expect(fields).toHaveLength(2);
    expect(fields[0]).not.toBe(fields[1]);
    // Each box is named by the label it stands inside (`MentionField`), not by an id another
    // card could hold too, so no label on this page reaches the other card's box.
    expect(fields[0]?.closest("label")).not.toBe(fields[1]?.closest("label"));
    expect(fields.every((field) => field.closest("label") !== null)).toBe(true);
  } finally {
    view.unmount();
  }
});

test("AskCard renders Markdown in the question, including bold text and a list", async () => {
  const input = ask({ question: "Ship **bold** or `code`?\n\n- item one\n- item two" });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const card = view.getByTestId("ask-ask-1");
    expect(await within(card).findByText("bold", { selector: "strong" })).toBeTruthy();
    expect(
      within(card)
        .getAllByRole("listitem")
        .map((item) => item.textContent)
    ).toEqual(["item one", "item two"]);
  } finally {
    view.unmount();
  }
});

test("AskCard keeps the backlink control its count earned after an answer", async () => {
  const user = userEvent.setup();
  const input = ask({ referenced_by_count: 2 });
  // The answer response is the one ask shape carrying no backlink count: it comes straight
  // back from the write, which never reads the graph. Answering moves no count either way.
  const { referenced_by_count: _dropped, ...withoutCount } = input;
  answerAskAnswers().mockResolvedValue(answered(withoutCount, [], "Ship it."));
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    expect(view.getByRole("button", { name: "Referenced by (2)" })).toBeTruthy();
    await user.click(view.getByLabelText("Your answer"));
    await user.paste("Ship it.");
    await user.click(view.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(view.getByText("Ship it.")).toBeTruthy());
    expect(view.getByRole("button", { name: "Referenced by (2)" })).toBeTruthy();

    // Opened, the panel carries no heading of its own: the control above it already reads
    // "Referenced by (2)", and a card that says it twice is a stutter.
    await user.click(view.getByRole("button", { name: "Referenced by (2)" }));
    const panel = await view.findByRole("region", { name: "Referenced by" });
    expect(within(panel).queryByRole("heading")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("AskCard submits the selected single option with the revision the human reviewed", async () => {
  const user = userEvent.setup();
  const submitted: Array<{ id: string; input: AnswerAskInput }> = [];
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  answerAskAnswers().mockImplementation(async (id, submission) => {
    submitted.push({ id, input: submission });
    return answered(input, submission.selected);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const answer = view.getByLabelText("Ask a question back");
    // With no option picked the box holds a question back, and the action is Ask back.
    expect(answer).toHaveAttribute("placeholder", "Ask a question back");
    const askBack = view.getByRole("button", { name: "Ask back" });
    // A refused action stays in the tab order and says why (`RefusableButton`), so it is
    // `aria-disabled` rather than `disabled`.
    expect(askBack.getAttribute("aria-disabled")).toBe("true");
    expect(askBack.getAttribute("title")).toBe("Write something first.");

    await user.click(await view.findByRole("radio", { name: "Ship" }));
    expect(answer).toHaveAttribute("placeholder", "Add a note (optional)");
    const submit = view.getByRole("button", { name: "Answer" });
    expect(submit).not.toHaveAttribute("aria-disabled");
    await user.click(submit);

    await waitFor(() =>
      expect(submitted).toEqual([
        { id: "ask-1", input: { selected: ["Ship"], expected_edited_at: null } },
      ])
    );
  } finally {
    view.unmount();
  }
});

/** A PNG as a clipboard or a drop hands it over. */
function png(name: string): File {
  return new File([new Uint8Array([137, 80, 78, 71])], name, { type: "image/png" });
}

// A picture pasted into an answer is part of the answer: the field takes the picture syntax once
// the upload lands, and Answer waits for it, since an answer sent before would go without it.
test("AskCard writes a picture pasted into its answer as an inline picture, and waits for it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const submitted: AnswerAskInput[] = [];
  const answerHeld = Promise.withResolvers<void>();
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(async () => {
    await landed;
    return { artifact: { name: "shot.png", slug: "shot-png" }, version: { number: 1 } } as never;
  });
  const input = ask();
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    await answerHeld.promise;
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { queryClient, view } = renderCard(
    <AskCard ask={input} getAskThread={emptyThread(input)} />
  );

  try {
    // The who-am-I read (a 401, as `network.ts` answers it) settles here, before the first press,
    // rather than during a press, where its answer would update the card outside `act`.
    await waitFor(() => expect(queryClient.getQueryState(["whoami"])?.status).toBe("error"));
    const answer = view.getByLabelText("Your answer") as HTMLTextAreaElement;
    await user.click(answer);
    await user.paste("This one");
    // user-event's paste carries text, never the file this row uploads.
    fireEvent.paste(answer, { clipboardData: { files: [png("shot.png")] } });
    await view.findByText("Uploading file…");
    // Answer is held by the upload (`RefusableButton`'s `busy`): `aria-disabled`, the focus kept,
    // and a press of it sends nothing.
    const held = view.getByRole("button", { name: "Answer" });
    expect(held.getAttribute("aria-disabled")).toBe("true");
    expect(held.hasAttribute("disabled")).toBe(false);
    act(() => held.focus());
    await user.click(held);
    expect(held).toHaveFocus();
    // Ctrl+Enter is Answer's other way in, and the form's submit does not itself wait for uploads.
    await user.click(answer);
    await user.keyboard("{Control>}{Enter}{/Control}");
    await tick(20);
    expect(submitted).toEqual([]);
    expect(uploadArtifact.mock.calls[0]?.[0]).toEqual({ issue: "CORE-1" });

    land();
    await waitFor(() =>
      expect(answer.value).toBe("This one ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)")
    );
    await user.click(view.getByRole("button", { name: "Answer" }));
    await act(async () => {
      answerHeld.resolve();
    });
    await waitFor(() =>
      expect(submitted).toEqual([
        {
          expected_edited_at: null,
          selected: [],
          text: "This one ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)",
        },
      ])
    );
  } finally {
    realClock();
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

// A document's ask belongs to no issue: a picture in its reply is the document's project's.
test("AskCard uploads a picture dropped into a document ask's reply to the document's project", async () => {
  const uploadArtifact = spyOn(api, "uploadArtifact").mockResolvedValue({
    artifact: { name: "shot.png", slug: "shot-png" },
    version: { number: 2 },
  } as never);
  const input = answered(ask({ artifact_id: "artifact-design", issue_key: null }), [], "Yes");
  const { view } = renderCard(
    <AskCard
      ask={input}
      getAskThread={emptyThread(input)}
      owner={{ project: "CORE", slug: "design-notes" }}
    />
  );

  try {
    const reply = (await view.findByLabelText("Reply")) as HTMLTextAreaElement;
    // user-event's drop carries no files, and the upload is what this row is about.
    fireEvent.drop(reply, { dataTransfer: { files: [png("shot.png")] } });
    await waitFor(() =>
      expect(reply.value).toBe("![shot.png](dispatch://CORE/artifact/shot-png@v2)")
    );
    expect(uploadArtifact.mock.calls[0]?.[0]).toEqual({ project: "CORE" });
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("AskCard submits every checked multiple option", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask({ multiple: true, options: [{ label: "Docs" }, { label: "Tests" }] });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await user.click(await view.findByRole("checkbox", { name: "Docs" }));
    await user.click(view.getByRole("checkbox", { name: "Tests" }));
    await user.click(view.getByRole("button", { name: "Answer" }));

    await waitFor(() =>
      expect(submitted).toEqual([{ selected: ["Docs", "Tests"], expected_edited_at: null }])
    );
  } finally {
    view.unmount();
  }
});

test("AskCard submits free-text without inventing a selected option", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask();
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await user.click(view.getByLabelText("Your answer"));
    await user.paste("Take the third path");
    await user.click(view.getByRole("button", { name: "Answer" }));

    await waitFor(() =>
      expect(submitted).toEqual([
        { selected: [], text: "Take the third path", expected_edited_at: null },
      ])
    );
  } finally {
    view.unmount();
  }
});

test("AskCard submits on Ctrl+Enter but not on plain Enter", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask();
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const field = view.getByLabelText("Your answer");
    await user.click(field);
    await user.paste("Take the third path");
    await user.keyboard("{Enter}");
    expect(submitted).toEqual([]);
    await user.keyboard("{Control>}{Enter}{/Control}");

    await waitFor(() =>
      expect(submitted).toEqual([
        { selected: [], text: "Take the third path", expected_edited_at: null },
      ])
    );
  } finally {
    view.unmount();
  }
});

test("AskCard submits a selected Other option with free text", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const other = await view.findByRole("radio", { name: "Other" });
    await user.click(other);
    const submit = view.getByRole("button", { name: "Answer" });
    expect(submit).toHaveAttribute("aria-disabled", "true");
    await user.click(view.getByLabelText("Your answer"));
    await user.paste("Try a hybrid");
    expect(submit).not.toHaveAttribute("aria-disabled");
    await user.click(submit);

    await waitFor(() =>
      expect(submitted).toEqual([{ selected: [], text: "Try a hybrid", expected_edited_at: null }])
    );
  } finally {
    view.unmount();
  }
});

// On an ask that offers options, an answer is an option or Other with the reader's own words, so
// the box's text while no option is picked is a question back: the action reads Ask back, and one
// press of it posts the text on the ask, which stays open. No step asks whether the text was an
// answer.
test("AskCard asks back in one press on an ask with options, without closing the ask", async () => {
  const user = userEvent.setup();
  const answerCalls: AnswerAskInput[] = [];
  const replyCalls: Array<{ issueKey: string; input: CreateCommentInput }> = [];
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    answerCalls.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  answerIssueComments().mockImplementation(async (issueKey, replyInput) => {
    replyCalls.push({ issueKey, input: replyInput });
    return reply({ ask_id: replyInput.ask_id, body: replyInput.body });
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await view.findByRole("radio", { name: "Ship" });
    await user.click(view.getByLabelText("Ask a question back"));
    await user.paste("How does this fit our release plan?");
    expect(view.queryByRole("button", { name: "Answer" })).not.toBeInTheDocument();
    await user.click(view.getByRole("button", { name: "Ask back" }));

    await waitFor(() =>
      expect(replyCalls).toEqual([
        {
          issueKey: "CORE-1",
          input: { ask_id: "ask-1", body: "How does this fit our release plan?" },
        },
      ])
    );
    expect(answerCalls).toEqual([]);
    expect(
      view.queryByRole("group", { name: "Your answer reads as a question" })
    ).not.toBeInTheDocument();
    // The ask is still open, its options there to answer it with.
    expect(view.getByTestId("ask-ask-1")).toBeTruthy();
    expect(view.getByRole("radio", { name: "Ship" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

// The answer box's modified Enter sends what the action reads: the question back while no option
// is picked, the answer once one is.
test("AskCard's modified Enter sends a question back with no option picked, and the answer once one is", async () => {
  const user = userEvent.setup();
  const answerCalls: AnswerAskInput[] = [];
  const replyCalls: CreateCommentInput[] = [];
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    answerCalls.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  answerIssueComments().mockImplementation(async (_issueKey, replyInput) => {
    replyCalls.push(replyInput);
    return reply({ ask_id: replyInput.ask_id, body: replyInput.body });
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await view.findByRole("radio", { name: "Ship" });
    const field = view.getByLabelText("Ask a question back");
    await user.click(field);
    await user.paste("Why wait?");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(replyCalls).toEqual([{ ask_id: "ask-1", body: "Why wait?" }]));
    await waitFor(() => expect(field).toHaveProperty("value", ""));
    expect(answerCalls).toEqual([]);

    await user.click(view.getByRole("radio", { name: "Ship" }));
    expect(view.getByRole("button", { name: "Answer" })).toBeTruthy();
    await user.click(field);
    await user.paste("After the freeze.");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() =>
      expect(answerCalls).toEqual([
        { selected: ["Ship"], text: "After the freeze.", expected_edited_at: null },
      ])
    );
    expect(replyCalls).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

// An approval request is answered by the card's own Approve and Request changes, buttons beside
// one note box, so its split button draws no action and none asks back: the reader's question
// about the request goes from the menu's Ask back, as one question back on the request, and
// approves nothing.
test("AskCard's approval request asks back from its menu, beside its Approve and Request changes buttons", async () => {
  const user = userEvent.setup();
  const replyCalls: CreateCommentInput[] = [];
  const answerCalls: AnswerAskInput[] = [];
  const input = ask({
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve this document?",
  });
  answerIssueComments().mockImplementation(async (_issueKey, replyInput) => {
    replyCalls.push(replyInput);
    return reply({ ask_id: replyInput.ask_id, body: replyInput.body });
  });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    answerCalls.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await view.findByRole("button", { name: "Approve" });
    expect(view.getByRole("button", { name: "Request changes" })).toBeTruthy();
    expect(view.queryByRole("radio", { name: "Approve" })).not.toBeInTheDocument();
    expect(splitControl(view.container).querySelector("[data-ask-action]")).toBeNull();
    await user.click(view.getByLabelText("Note (optional)"));
    await user.paste("Which version should I read?");
    await user.click(view.getByRole("button", { name: "More actions" }));
    await user.click(await view.findByRole("menuitem", { name: "Ask back" }));
    await waitFor(() =>
      expect(replyCalls).toEqual([{ ask_id: "ask-1", body: "Which version should I read?" }])
    );
    expect(answerCalls).toEqual([]);
  } finally {
    view.unmount();
  }
});

// INFRA-3135's review round 1, R10: Ask back instead takes the focus once, as it appears. The
// reader who moves on to Answer with it anyway keeps the focus there through any later render of
// the card - a refetch, a parent's own render - rather than being pulled back to Ask back
// instead at each one.
test("AskCard gives Ask back instead the focus once, and a later render leaves the focus where the reader moved it", async () => {
  const user = userEvent.setup();
  const input = ask();
  const getAskThread = emptyThread(input);
  // A new element each time, so the second render is a render of the card itself.
  const card = () => <AskCard ask={input} getAskThread={getAskThread} />;
  const { queryClient, view } = renderCard(card());

  try {
    await user.click(view.getByLabelText("Your answer"));
    await user.paste("Why wait?");
    await user.click(view.getByRole("button", { name: "Answer" }));
    const instead = await view.findByRole("button", { name: "Ask back instead" });
    expect(instead).toHaveFocus();
    // The reader moves on to Answer with it anyway. The card's own controls stand between the
    // two since the merge of #3729 - the hand-on among them, which reads the people as the
    // focus reaches it - so the focus is put there rather than walked there by Tab: what this
    // row reads is what a later render does to the focus the reader moved, not the key's path.
    const anyway = view.getByRole("button", { name: "Answer with it anyway" });
    act(() => anyway.focus());
    expect(anyway).toHaveFocus();

    view.rerender(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>{card()}</QueryClientProvider>
      </MemoryRouter>
    );
    expect(view.getByRole("button", { name: "Ask back instead" })).toBe(instead);
    expect(anyway).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("AskCard lets a human explicitly answer with a question-shaped response", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask();
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await user.click(view.getByLabelText("Your answer"));
    await user.paste("Why wait?");
    await user.click(view.getByRole("button", { name: "Answer" }));
    await user.click(await view.findByRole("button", { name: "Answer with it anyway" }));

    await waitFor(() =>
      expect(submitted).toEqual([{ selected: [], text: "Why wait?", expected_edited_at: null }])
    );
  } finally {
    view.unmount();
  }
});

test("AskCard dismisses the question-shaped guard when the response becomes an answer", async () => {
  const user = userEvent.setup();
  const input = ask();
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const field = view.getByLabelText("Your answer");
    await user.click(field);
    await user.paste("Why wait?");
    await user.click(view.getByRole("button", { name: "Answer" }));
    await view.findByRole("button", { name: "Ask back instead" });

    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Ship it.");
    expect(view.queryByRole("button", { name: "Ask back instead" })).not.toBeInTheDocument();
    expect(view.getByRole("button", { name: "Answer" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

// The pair a question-shaped answer offers - Ask back instead, Answer with it anyway - is two
// more sends of this card, and a picture pasted while that pair stands is not in the draft yet:
// both wait for it, as Answer and Ask back do. The upload landing is an edit of the draft, so
// the card is back to its own buttons by then, and the answer it sends carries the picture.
test("the question-shaped pair waits for a picture still uploading", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const replyCalls: CreateCommentInput[] = [];
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(async () => {
    await landed;
    return { artifact: { name: "shot.png", slug: "shot-png" }, version: { number: 1 } } as never;
  });
  const input = ask();
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  answerIssueComments().mockImplementation(async (_issueKey, replyInput) => {
    replyCalls.push(replyInput);
    return reply({ ask_id: replyInput.ask_id, body: replyInput.body });
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const field = view.getByLabelText("Your answer") as HTMLTextAreaElement;
    await user.click(field);
    await user.paste("How does this fit the release?");
    await user.click(view.getByRole("button", { name: "Answer" }));
    const choice = await view.findByRole("group", { name: "Your answer reads as a question" });
    expect(submitted).toEqual([]);

    // user-event's paste carries text, never the file this row uploads.
    fireEvent.paste(field, { clipboardData: { files: [png("shot.png")] } });
    await view.findByText("Uploading file…");
    const anyway = within(choice).getByRole("button", { name: "Answer with it anyway" });
    const askBack = within(choice).getByRole("button", { name: "Ask back instead" });
    // Answer with it anyway is held by its `busy` (`RefusableButton`): `aria-disabled`, the focus
    // kept, and a press of it sends nothing. Ask back instead is the body's own button, which the
    // upload disables.
    expect(anyway.getAttribute("aria-disabled")).toBe("true");
    expect(anyway.hasAttribute("disabled")).toBe(false);
    expect(askBack.hasAttribute("disabled")).toBe(true);
    act(() => anyway.focus());
    await user.click(anyway);
    expect(anyway).toHaveFocus();
    await user.click(askBack);
    await Bun.sleep(20);
    expect(submitted).toEqual([]);
    expect(replyCalls).toEqual([]);

    land();
    const text =
      "How does this fit the release? ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";
    await waitFor(() => expect(field.value).toBe(text));
    // The landed text is an edit of the draft, so the card is answering again rather than
    // offering the pair; the words are still a question, so Answer offers it once more - this
    // time with nothing holding it, and the answer it sends is the one the picture is in.
    expect(view.queryByRole("button", { name: "Answer with it anyway" })).not.toBeInTheDocument();
    await user.click(view.getByRole("button", { name: "Answer" }));
    const choiceAgain = await view.findByRole("group", { name: "Your answer reads as a question" });
    const anywayAgain = within(choiceAgain).getByRole("button", { name: "Answer with it anyway" });
    expect(anywayAgain).not.toHaveAttribute("aria-disabled");
    expect(
      within(choiceAgain).getByRole("button", { name: "Ask back instead" }).hasAttribute("disabled")
    ).toBe(false);
    await user.click(anywayAgain);
    await waitFor(() =>
      expect(submitted).toEqual([{ expected_edited_at: null, selected: [], text }])
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("an approval-kind ask names its kind in the card's head and has one reason field", async () => {
  const input = ask({
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve this document?",
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const card = view.getByTestId("ask-ask-1");
    // The card's head names the kind once, where the body's first line said "Approval
    // requested" (the design's Part 2, 9.2 row 1, and c-fixes row 13).
    expect(within(card).getByText("Approval request")).toBeTruthy();
    expect(within(card).queryByText("Approval requested")).not.toBeInTheDocument();
    // The card answers an approval with its own two controls and no option rows (the design's
    // Part 2, 9.2 row 10d).
    await view.findByRole("button", { name: "Approve" });
    expect(within(card).getByRole("button", { name: "Request changes" })).toBeTruthy();
    expect(within(card).queryByRole("radio", { name: "Other" })).not.toBeInTheDocument();
    expect(within(card).queryByRole("radio", { name: "Approve" })).not.toBeInTheDocument();
    // The card's one box takes the note Approve sends: it is a reason only once Request changes
    // asks for one.
    expect(within(card).getAllByRole("textbox")).toHaveLength(1);
    expect(view.queryByLabelText(/^Reason/)).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("an approval-kind ask submits Approve with an optional note", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask({
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
  });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    // The card answers an approval with its own Approve, so the box holds the optional note
    // Approve sends, and its name says so as its placeholder does.
    const note = view.getByLabelText("Note (optional)");
    expect(note).toHaveAttribute("placeholder", "Note (optional)");
    expect(view.queryByLabelText(/^Reason/)).not.toBeInTheDocument();
    expect(view.queryByLabelText("Your answer")).not.toBeInTheDocument();
    await user.click(note);
    await user.paste("Ready to ship.");
    await user.click(await view.findByRole("button", { name: "Approve" }));

    await waitFor(() =>
      expect(submitted).toEqual([
        { selected: ["Approve"], text: "Ready to ship.", expected_edited_at: null },
      ])
    );
  } finally {
    view.unmount();
  }
});

test("a question that offers options names its box for the question back until an option is picked, and for the answer after", async () => {
  const user = userEvent.setup();
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const ship = await view.findByRole("radio", { name: "Ship" });
    const box = view.getByLabelText("Ask a question back");
    expect(box).toHaveAttribute("placeholder", "Ask a question back");
    expect(view.queryByLabelText("Your answer")).not.toBeInTheDocument();
    await user.click(ship);
    expect(view.getByLabelText("Your answer")).toBe(box);
    expect(view.queryByLabelText("Ask a question back")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

// A refusal of what the answer says, or of the ask it answers, is refused again however often it
// is sent, so the card says why and offers no Retry; anything else may pass on a retry. A
// CAP_EXCEEDED answer means even its server state would leave the document past what the server
// can decode, and the card shows the server's reason.
for (const refusal of [
  {
    code: "ASK_CLOSED",
    error: "ask is already answered",
    message: "This ask was already answered",
    status: 409,
  },
  {
    code: "ASK_RESOLVED",
    error: "ask is already resolved",
    message: "This ask was closed",
    status: 409,
  },
  { code: "ASK_EDITED", error: "question changed", message: "the question changed", status: 409 },
  {
    code: "CAP_EXCEEDED",
    error:
      "document too large to store: this change would leave the document's live state past the 1048576 items ygo decodes in one update; shorten the change, or split the document",
    message: "past the 1048576 items ygo decodes",
    status: 413,
  },
]) {
  test(`an answer refused with ${refusal.code} says so and offers no Retry`, async () => {
    const user = userEvent.setup();
    let calls = 0;
    const input = ask({ options: [{ label: "Ship" }] });
    answerAskAnswers().mockImplementation(async () => {
      calls++;
      throw new ApiError(refusal.status, { code: refusal.code, error: refusal.error });
    });
    const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

    try {
      await user.click(await view.findByRole("radio", { name: "Ship" }));
      await user.click(view.getByRole("button", { name: "Answer" }));

      const alert = await view.findByRole("alert");
      expect(alert).toHaveTextContent(refusal.message);
      expect(within(alert).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      expect(calls).toBe(1);
    } finally {
      view.unmount();
    }
  });
}

test("an answer that failed for another reason offers a Retry that sends it again", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask({ options: [{ label: "Ship" }] });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    if (submitted.length === 1) {
      throw new Error("offline");
    }
    return answered(input, submission.selected);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    await user.click(view.getByRole("button", { name: "Answer" }));

    const alert = await view.findByRole("alert");
    expect(alert).toHaveTextContent("Could not save your answer.");
    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(submitted).toHaveLength(2));
    expect(submitted[1]).toEqual(submitted[0]);
  } finally {
    view.unmount();
  }
});

test("an approval-kind ask names the reason Request changes needs, focuses its field, and says why Answer is dead", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask({
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
  });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const hint = "Add a reason to send the request for changes";
    expect(view.queryByText(hint)).not.toBeInTheDocument();
    // Request changes turns the box into the reason the request carries, with the press that
    // sends it in its place (the design's Part 2, 9.2 row 10d).
    await user.click(await view.findByRole("button", { name: "Request changes" }));
    const reasonField = view.getByLabelText("Reason (required)");
    expect(reasonField).toHaveFocus();
    const submit = view.getByRole("button", { name: "Send request for changes" });
    expect(submit).toHaveAttribute("aria-disabled", "true");
    expect(submit).toHaveAttribute("title", hint);
    expect(view.getByText(hint)).toBeTruthy();

    await user.click(reasonField);
    await user.paste("Needs another pass");
    expect(submit).not.toHaveAttribute("aria-disabled");
    expect(submit).not.toHaveAttribute("title");
    expect(view.queryByText(hint)).not.toBeInTheDocument();
    await user.click(submit);

    await waitFor(() =>
      expect(submitted).toEqual([
        { selected: ["Request changes"], text: "Needs another pass", expected_edited_at: null },
      ])
    );
  } finally {
    view.unmount();
  }
});

// Dispatch refuses the approval of a document that breaks the form of The Spec, and the refusal
// names the person's next step: the card says it, offers no Retry, picks Request changes and fills
// its reason with what Dispatch wrote for the author, so one more press sends the findings. The
// card has picked Request changes itself, so its last line names the press that is left, Send
// request for changes, where the header's names Request changes.
const cardRefusal = specFormRefusalBody.error.replace(
  "To send these findings to the author, choose Request changes.",
  "To send these findings to the author, choose Send request for changes."
);
for (const variant of ["full", "compact"] as const) {
  test(`a ${variant} approval card refused for the form picks Request changes with Dispatch's reason`, async () => {
    const user = userEvent.setup();
    const submitted: AnswerAskInput[] = [];
    const input = ask({
      kind: "approval",
      options: [{ label: "Approve" }, { label: "Request changes" }],
    });
    answerAskAnswers().mockImplementation(async (_id, submission) => {
      submitted.push(submission);
      if (submitted.length === 1) throw specFormRefusal();
      return answered(input, submission.selected, submission.text ?? null);
    });
    const { view } = renderCard(
      <AskCard ask={input} getAskThread={emptyThread(input)} variant={variant} />
    );

    try {
      const card = view.getByTestId("ask-ask-1");
      await user.click(await within(card).findByRole("button", { name: "Approve" }));

      const alert = await within(card).findByRole("alert");
      expect(alert.textContent).toBe(cardRefusal);
      expect(alert.textContent).not.toContain("choose Request changes");
      expect(within(alert).queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
      expect(
        within(card).getByRole("button", { name: "Send request for changes" })
      ).toBeInTheDocument();
      expect((within(card).getByLabelText("Reason (required)") as HTMLTextAreaElement).value).toBe(
        specFormRefusalBody.changes_reason
      );

      await user.click(within(card).getByRole("button", { name: "Send request for changes" }));
      await waitFor(() => expect(submitted).toHaveLength(2));
      expect(submitted[1]).toEqual({
        expected_edited_at: null,
        selected: ["Request changes"],
        text: specFormRefusalBody.changes_reason,
      });
    } finally {
      view.unmount();
    }
  });
}

// The card reads Dispatch's refusal and the next step from the members that hold them apart, never
// from a place in the whole message: when Dispatch's message holds one more line after its next
// step, the card still shows the refusal and its own next step, and none of Dispatch's last lines.
for (const row of [
  {
    name: "shows Dispatch's refusal with its own next step, whatever line ends Dispatch's message",
    body: {
      ...specFormRefusalBody,
      error: `${specFormRefusalBody.error}\nDispatch keeps each refusal for one day.`,
    },
    shown: cardRefusal,
  },
]) {
  test(`an approval card refused for the form ${row.name}`, async () => {
    const user = userEvent.setup();
    const input = ask({
      kind: "approval",
      options: [{ label: "Approve" }, { label: "Request changes" }],
    });
    answerAskAnswers().mockRejectedValue(new ApiError(409, row.body));
    const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

    try {
      const card = view.getByTestId("ask-ask-1");
      await user.click(await within(card).findByRole("button", { name: "Approve" }));
      expect((await within(card).findByRole("alert")).textContent).toBe(row.shown);
    } finally {
      view.unmount();
    }
  });
}

// The press that Dispatch refused for the form is answered, not lost: Approve is held while the
// answer is out (`aria-disabled`, never `disabled`) and keeps the focus, and the refusal gives it
// to the reason box, which the refusal filled with Dispatch's findings - the reader's next step
// is to read that reason and add to it, so the box takes the focus rather than the press that
// sends it (the design's Part 2, 9.2 row 10d; `useAnswerFormFocus`'s `reasonRequired`). The
// control: an answer that lands leaves the focus on the row, as every answered card does.
for (const variant of ["full", "compact"] as const) {
  test(`a ${variant} approval card refused for the form gives the focus to the reason, and an answered one leaves it on the row`, async () => {
    const user = userEvent.setup();
    const submitted: AnswerAskInput[] = [];
    const input = ask({
      kind: "approval",
      options: [{ label: "Approve" }, { label: "Request changes" }],
    });
    answerAskAnswers().mockImplementation(async (_id, submission) => {
      submitted.push(submission);
      if (submitted.length === 1) throw specFormRefusal();
      return answered(input, submission.selected, submission.text ?? null);
    });
    const { view } = renderCard(
      <div data-testid="row" tabIndex={-1}>
        <AskCard ask={input} getAskThread={emptyThread(input)} variant={variant} />
      </div>
    );

    try {
      const card = view.getByTestId("ask-ask-1");
      await user.click(await within(card).findByRole("button", { name: "Approve" }));
      await within(card).findByRole("alert");
      const send = within(card).getByRole("button", { name: "Send request for changes" });
      await waitFor(() => expect(within(card).getByLabelText("Reason (required)")).toHaveFocus());

      await user.click(send);
      await waitFor(() => expect(submitted).toHaveLength(2));
      await view.findByRole("img", { name: "Selected" });
      expect(view.getByTestId("row")).toHaveFocus();
    } finally {
      view.unmount();
    }
  });
}

// The same refusal of a card drawn under an Inbox, whose form reads whether its answer is out from
// the Inbox's writes (`useOutstandingAnswerWrites`). Those writes keep the refusal and mark the
// answer refused in the same turn (`useAskWrites`), so the first commit that draws the refusal
// draws the form no longer held, with Approve still standing and holding the focus. The refusal's
// pick of Request changes lands in that commit's layout effect, and only the next commit stands
// Send request for changes in Approve's place. The focus the press owes waits for that commit
// (`useAnswerFormFocus`): given on the first, it stays on Approve and falls to the body as Approve
// leaves the page. Outside an Inbox the card's own write is still out in that first commit, and
// the focus waits for the next one anyway.
test("an approval card under an Inbox refused for the form gives the focus to the reason once Approve has left", async () => {
  const user = userEvent.setup();
  const input = ask({
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
  });
  answerAskAnswers().mockRejectedValue(specFormRefusal());
  const { view } = renderCard(
    <AnswerWrites>
      <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
    </AnswerWrites>
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    const approve = await within(card).findByRole("button", { name: "Approve" });
    await user.click(approve);
    expect((await within(card).findByRole("alert")).textContent).toBe(cardRefusal);
    expect(
      within(card).getByRole("button", { name: "Send request for changes" })
    ).toBeInTheDocument();
    expect(approve).not.toBeInTheDocument();
    await waitFor(() => expect(within(card).getByLabelText("Reason (required)")).toHaveFocus());
  } finally {
    view.unmount();
  }
});

// A press whose refusal comes after the reader moved the focus out of the card, to a control a
// live update then takes away: the focus fell to the body for no act of the press's, and the
// refusal leaves it there rather than move it into the card. On both surfaces Approve is held
// while the answer is out (`AskBody`'s `approvalActions`: `aria-disabled`, never `disabled`), so
// it keeps the focus, and the reader moves on from Approve. The refusal makes the reason
// required, so the card stands Send request for changes in Approve's place, and the focus stays
// on the body.
for (const surface of ["inside", "outside"] as const) {
  test(`a form refusal of a card ${surface} NoTooltips that comes after a live update took away the control the reader moved to leaves the focus on the body`, async () => {
    const user = userEvent.setup();
    const refused = Promise.withResolvers<Ask>();
    const input = ask({
      kind: "approval",
      options: [{ label: "Approve" }, { label: "Request changes" }],
    });
    answerAskAnswers().mockReturnValue(refused.promise);
    const card = (
      <div data-testid="row" tabIndex={-1}>
        <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
      </div>
    );
    const page = (elsewhere: boolean) => (
      <>
        {surface === "inside" ? <NoTooltips>{card}</NoTooltips> : card}
        {elsewhere ? <button type="button">Elsewhere</button> : null}
      </>
    );
    const { queryClient, view } = renderCard(page(true));

    try {
      const shown = view.getByTestId("ask-ask-1");
      const answer = await within(shown).findByRole("button", { name: "Approve" });
      await user.click(answer);
      await waitFor(() => expect(answer.getAttribute("aria-disabled")).toBeTruthy());
      expect(document.activeElement).toBe(answer);

      await user.click(view.getByRole("button", { name: "Elsewhere" }));
      view.rerender(
        <MemoryRouter>
          <QueryClientProvider client={queryClient}>{page(false)}</QueryClientProvider>
        </MemoryRouter>
      );
      expect(document.activeElement).toBe(document.body);

      await act(async () => refused.reject(specFormRefusal()));
      expect((await within(shown).findByRole("alert")).textContent).toBe(cardRefusal);
      await waitFor(() =>
        expect(
          within(shown).getByRole("button", { name: "Send request for changes" })
        ).not.toHaveAttribute("aria-disabled")
      );
      expect(answer).not.toBeInTheDocument();
      await act(async () => {});
      expect(document.activeElement).toBe(document.body);
    } finally {
      view.unmount();
    }
  });
}

test("a form refusal keeps focus on the answer box when the reader moves there while Answer is pending", async () => {
  const user = userEvent.setup();
  const input = ask({
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
  });
  const refusal = Promise.withResolvers<Ask>();
  const answerAsk = answerAskAnswers().mockImplementation(() => refusal.promise);
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const card = within(view.getByTestId("ask-ask-1"));
    // The card answers an approval with its own two controls and no option rows, so Approve is
    // the press that sends it (the design's Part 2, 9.2 row 10d) and the box beside it takes a
    // note until a refusal makes it the reason.
    const approve = await card.findByRole("button", { name: "Approve" });
    const reason = card.getByRole("textbox", { name: "Note (optional)" });
    await user.click(approve);
    await waitFor(() => expect(answerAsk).toHaveBeenCalledTimes(1));
    expect(approve).toHaveAttribute("aria-disabled", "true");
    expect(approve).toHaveFocus();
    await user.click(reason);
    expect(reason).toHaveFocus();

    await act(async () => {
      refusal.reject(specFormRefusal());
    });

    expect((await card.findByRole("alert")).textContent).toBe(cardRefusal);
    await card.findByRole("button", { name: "Send request for changes" });
    expect(reason).toHaveFocus();
  } finally {
    view.unmount();
  }
});

// One page can show one approval request in two cards, as the issue page's Conversation tab and
// its Needs you card do. Dispatch's refusal of Approve belongs to the request, so both cards show
// it and pick Request changes with the reason. The focus stays in the card that the person
// pressed, in the reason the refusal filled there (the design's Part 2, 9.2 row 10d): the other
// card takes no focus. One row presses the first card of the page, and the other row presses the
// second.
for (const pressed of ["first", "second"] as const) {
  test(`a form refusal of Approve shows in both cards of one request, and the focus stays on the reason in the ${pressed} card, which the person pressed`, async () => {
    const user = userEvent.setup();
    const input = ask({
      kind: "approval",
      options: [{ label: "Approve" }, { label: "Request changes" }],
    });
    answerAskAnswers().mockRejectedValue(specFormRefusal());
    const { view } = renderCard(
      (["first", "second"] as const).map((place) => (
        <div data-testid={place} key={place} tabIndex={-1}>
          <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
        </div>
      ))
    );

    try {
      const card = within(view.getByTestId(pressed)).getByTestId("ask-ask-1");
      const otherPlace = pressed === "first" ? "second" : "first";
      const other = within(view.getByTestId(otherPlace)).getByTestId("ask-ask-1");
      await user.click(await within(card).findByRole("button", { name: "Approve" }));

      for (const each of [card, other]) {
        expect((await within(each).findByRole("alert")).textContent).toBe(cardRefusal);
        expect(
          within(each).getByRole("button", { name: "Send request for changes" })
        ).toBeInTheDocument();
      }
      await waitFor(() => expect(within(card).getByLabelText("Reason (required)")).toHaveFocus());
      expect(other.contains(document.activeElement)).toBe(false);
    } finally {
      view.unmount();
    }
  });
}

// The same rule with no race in it: a card of the request that the person did not press, and that
// was on the page before the press, shows the refusal and picks Request changes with the reason,
// and the focus stays where the person has it. The press is of a surface that is not on the page
// and comes after every draw, so no card here stands in for it.
test("a card of the request that the person did not press shows Dispatch's form refusal and leaves the focus where it is", async () => {
  const input = ask({
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
  });
  const { view } = renderCard(
    <>
      <input aria-label="Elsewhere" />
      <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
    </>
  );

  try {
    const elsewhere = view.getByLabelText("Elsewhere");
    elsewhere.focus();
    const card = view.getByTestId("ask-ask-1");
    act(() =>
      setFormRefusal("ask:ask-1", {
        error: specFormRefusal(),
        press: {
          at: Number.MAX_SAFE_INTEGER,
          byReader: true,
          surface: { id: 0, kind: "card" },
          versions: undefined,
        },
      })
    );

    expect((await within(card).findByRole("alert")).textContent).toBe(cardRefusal);
    // The controls are drawn through the Markdown engine, a module loaded on first use, so the
    // refusal can show before them in a run that reaches this row first.
    expect(
      await within(card).findByRole("button", { name: "Send request for changes" })
    ).toBeInTheDocument();
    expect(elsewhere).toHaveFocus();
  } finally {
    view.unmount();
  }
});

// One request has one refusal. The document's header (`ApprovalChip`) and a card of the request
// share it, so a refused Approve in one shows in the other, which picks Request changes with the
// reason. The focus stays where the person pressed: on the header's own Approve, or in the card's
// reason, which the refusal filled and the reader adds to (the design's Part 2, 9.2 row 10d). One
// row presses the header, and the other presses the card.
for (const pressed of ["header", "card"] as const) {
  test(`a form refusal of Approve in the ${pressed} shows in the other place of the same request, and the focus stays in the ${pressed}`, async () => {
    const user = userEvent.setup();
    const createArtifactReview = answerArtifactReviews().mockRejectedValue(specFormRefusal());
    const input = ask({
      approval: {
        artifact_id: "artifact-1",
        documents: null,
        name: "spec.md",
        requested_version: 12,
        version: 12,
      },
      kind: "approval",
      options: [{ label: "Approve" }, { label: "Request changes" }],
    });
    const document = reviewedDocument({
      approval: {
        ask_id: "ask-1",
        carries_version: null,
        latest_version: 12,
        state: "awaiting",
      } as ArtifactApproval,
      id: "artifact-1",
      name: "spec.md",
    });
    answerAskAnswers().mockRejectedValue(specFormRefusal());
    const { view } = renderCard(
      <>
        <div data-testid="header">
          <ApprovalChip artifact={document} variant="header" />
        </div>
        <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
      </>
    );

    try {
      const header = view.getByTestId("header");
      const card = view.getByTestId("ask-ask-1");
      const approve = within(header).getByRole("button", { name: "Approve" });
      if (pressed === "header") {
        await user.click(approve);
      } else {
        await user.click(await within(card).findByRole("button", { name: "Approve" }));
      }

      expect((await within(header).findByRole("alert")).textContent).toBe(
        specFormRefusalBody.error
      );
      expect((await within(card).findByRole("alert")).textContent).toBe(cardRefusal);
      expect(
        within(card).getByRole("button", { name: "Send request for changes" })
      ).toBeInTheDocument();
      await waitFor(() =>
        expect(
          (within(card).getByLabelText("Reason (required)") as HTMLTextAreaElement).value
        ).toBe(specFormRefusalBody.changes_reason)
      );
      const focused =
        pressed === "header" ? approve : within(card).getByLabelText("Reason (required)");
      await waitFor(() => expect(focused).toHaveFocus());
    } finally {
      createArtifactReview.mockRestore();
      view.unmount();
    }
  });
}

// When a host removes the pressed place while Approve is out, a later place of the other kind
// must not take the focus its press owes. Draw that other place alone before the refusal, then
// bring the pressed kind back: both show the findings, but only the replacement of the pressed
// kind focuses.
for (const pressed of ["card", "header"] as const) {
  const other = pressed === "card" ? "header" : "card";
  test(`a form refusal of a removed ${pressed} keeps the focus its press owes past a later ${other} for its replacement ${pressed}`, async () => {
    const user = userEvent.setup();
    const refused = Promise.withResolvers<never>();
    const createArtifactReview = answerArtifactReviews().mockReturnValue(refused.promise);
    const answerAsk = answerAskAnswers().mockReturnValue(refused.promise);
    const { input, document: target } = twoDocumentRequest(4);
    const places = (header: boolean, card: boolean) => (
      <>
        {header ? (
          <div data-testid="header">
            <ApprovalChip artifact={target} variant="header" />
          </div>
        ) : null}
        {card ? <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" /> : null}
      </>
    );
    const { queryClient, view } = renderCard(places(pressed === "header", pressed === "card"));

    try {
      const original = view.getByTestId(pressed === "header" ? "header" : "ask-ask-1");
      await user.click(await within(original).findByRole("button", { name: "Approve" }));
      await waitFor(() =>
        expect(pressed === "header" ? createArtifactReview : answerAsk).toHaveBeenCalledTimes(1)
      );

      view.rerender(
        <MemoryRouter>
          <QueryClientProvider client={queryClient}>
            {places(other === "header", other === "card")}
          </QueryClientProvider>
        </MemoryRouter>
      );
      expect(original.isConnected).toBe(false);
      expect(document.activeElement).toBe(document.body);
      const competing = view.getByTestId(other === "header" ? "header" : "ask-ask-1");
      expect(within(competing).queryByRole("alert")).toBeNull();

      await act(async () => {
        refused.reject(specFormRefusal());
      });
      expect((await within(competing).findByRole("alert")).textContent).toBe(
        other === "header" ? specFormRefusalBody.error : cardRefusal
      );
      if (other === "card") {
        await within(competing).findByRole("button", { name: "Send request for changes" });
      }
      expect(document.activeElement).toBe(document.body);

      view.rerender(
        <MemoryRouter>
          <QueryClientProvider client={queryClient}>{places(true, true)}</QueryClientProvider>
        </MemoryRouter>
      );
      const replacement = view.getByTestId(pressed === "header" ? "header" : "ask-ask-1");
      expect((await within(replacement).findByRole("alert")).textContent).toBe(
        pressed === "header" ? specFormRefusalBody.error : cardRefusal
      );
      const focused =
        pressed === "header"
          ? within(replacement).getByRole("button", { name: "Approve" })
          : await within(replacement).findByLabelText("Reason (required)");
      await waitFor(() => expect(focused).toHaveFocus());
      expect(competing.contains(document.activeElement)).toBe(false);
      expect(createArtifactReview).toHaveBeenCalledTimes(pressed === "header" ? 1 : 0);
      expect(answerAsk).toHaveBeenCalledTimes(pressed === "card" ? 1 : 0);
    } finally {
      createArtifactReview.mockRestore();
      answerAsk.mockRestore();
      view.unmount();
    }
  });
}

/** A request of two documents, the spec at version 12 and the Verification document at
 *  `verification`, as Legion's architect requests them (`--include-verification`), and the
 *  Verification document's page that reads that request. */
function twoDocumentRequest(verification: number): { input: OwnedAsk; document: Artifact } {
  const documents = [
    { artifact_id: "artifact-1", name: "spec.md", requested_version: 12, version: 12 },
    {
      artifact_id: "artifact-2",
      name: "verification.md",
      requested_version: 4,
      version: verification,
    },
  ];
  return {
    input: ask({
      approval: {
        artifact_id: "artifact-1",
        documents,
        name: "spec.md",
        requested_version: 12,
        version: 12,
      },
      kind: "approval",
      options: [{ label: "Approve" }, { label: "Request changes" }],
    }),
    document: reviewedDocument({
      approval: {
        ask_id: "ask-1",
        carries_version: null,
        documents,
        latest_version: verification,
        state: "awaiting",
      } as ArtifactApproval,
      id: "artifact-2",
      name: "verification.md",
    }),
  };
}

// The gate judges every document a request names, so a refusal belongs to the request: a refused
// Approve on the card of a request of the spec and the Verification document shows in the
// Verification document's header too.
test("a form refusal of a request of two documents shows in the header of its second document", async () => {
  const user = userEvent.setup();
  const { input, document } = twoDocumentRequest(4);
  answerAskAnswers().mockRejectedValue(specFormRefusal());
  const { view } = renderCard(
    <>
      <div data-testid="header">
        <ApprovalChip artifact={document} variant="header" />
      </div>
      <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
    </>
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    await user.click(await within(card).findByRole("button", { name: "Approve" }));

    expect((await within(card).findByRole("alert")).textContent).toBe(cardRefusal);
    expect((await within(view.getByTestId("header")).findByRole("alert")).textContent).toBe(
      specFormRefusalBody.error
    );
  } finally {
    view.unmount();
  }
});

// The findings are of the texts the request's versions hold, so a new version of any document of
// the request hides its refusal, the second document's as much as the first's.
test("a new version of the second document of a request hides the request's form refusal", async () => {
  const user = userEvent.setup();
  const before = twoDocumentRequest(4);
  answerAskAnswers().mockRejectedValue(specFormRefusal());
  const { queryClient, view } = renderCard(
    <AskCard ask={before.input} getAskThread={emptyThread(before.input)} variant="compact" />
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    await user.click(await within(card).findByRole("button", { name: "Approve" }));
    expect((await within(card).findByRole("alert")).textContent).toBe(cardRefusal);

    const after = twoDocumentRequest(5);
    view.rerender(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <AskCard ask={after.input} getAskThread={emptyThread(after.input)} variant="compact" />
        </QueryClientProvider>
      </MemoryRouter>
    );
    await waitFor(() => expect(within(card).queryByRole("alert")).toBeNull());
  } finally {
    view.unmount();
  }
});

// Another request of the same document at the same version, such as one that the author opens
// again after a request for changes with no new version, is not the request that Dispatch refused,
// so its card shows no refusal.
test("a card of another request of the same document and version shows no form refusal", async () => {
  const user = userEvent.setup();
  const approval = {
    artifact_id: "artifact-1",
    documents: null,
    name: "spec.md",
    requested_version: 12,
    version: 12,
  };
  const open = ask({
    approval,
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
  });
  const other = ask({
    approval,
    id: "ask-0",
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
  });
  answerAskAnswers().mockRejectedValue(specFormRefusal());
  const { view } = renderCard(
    <>
      <AskCard ask={open} getAskThread={emptyThread(open)} variant="compact" />
      <AskCard ask={other} getAskThread={emptyThread(other)} variant="compact" />
    </>
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    await user.click(await within(card).findByRole("button", { name: "Approve" }));
    expect((await within(card).findByRole("alert")).textContent).toBe(cardRefusal);
    expect(within(view.getByTestId("ask-ask-0")).queryByRole("alert")).toBeNull();
  } finally {
    view.unmount();
  }
});

// With no request open, the document's approval names the ask of its latest review, here a request
// that the person answered with Request changes. A refusal of the header's Approve then is the
// document's own and not that answered request's, so the request's completed card, at the same
// version, shows no refusal and keeps no reason in its draft.
test("a form refusal of the header's Approve with no request open does not reach the card of a request answered before", async () => {
  const user = userEvent.setup();
  const createArtifactReview = answerArtifactReviews().mockRejectedValue(specFormRefusal());
  const input = answered(
    ask({
      approval: {
        artifact_id: "artifact-1",
        documents: null,
        name: "spec.md",
        requested_version: 12,
        version: 12,
      },
      kind: "approval",
      options: [{ label: "Approve" }, { label: "Request changes" }],
    }),
    ["Request changes"],
    "Name each term."
  );
  const document = reviewedDocument({
    approval: {
      ask_id: "ask-1",
      carries_version: null,
      latest_version: 12,
      state: "changes_requested",
      version: 12,
    } as ArtifactApproval,
    id: "artifact-1",
    name: "spec.md",
  });
  const { view } = renderCard(
    <>
      <div data-testid="header">
        <ApprovalChip artifact={document} variant="header" />
      </div>
      {/* The completed card draws its refusal and its unsent draft beside its record, not inside
          it, so the row reads the whole card through a box of its own. */}
      <div data-testid="card">
        <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
      </div>
    </>
  );

  try {
    const header = view.getByTestId("header");
    const card = view.getByTestId("card");
    const approve = within(header).getByRole("button", { name: "Approve" });
    await user.click(approve);

    expect((await within(header).findByRole("alert")).textContent).toBe(specFormRefusalBody.error);
    // The press's focus comes back to Approve in an effect of the same draw as the card's effect
    // that would put the reason in the request's draft, so both have run once it is there.
    await waitFor(() => expect(approve).toHaveFocus());
    expect(within(card).queryByRole("alert")).toBeNull();
    expect(within(card).queryByTestId("ask-unsent-answer")).toBeNull();
  } finally {
    createArtifactReview.mockRestore();
    view.unmount();
  }
});

// Nothing that the person typed is lost (plan decision 14): after a refused Approve the field holds
// Dispatch's reason, then one empty line, then the person's note as it was. The draft belongs to
// the request, so each card of the request shows the same text: the note is typed in the first
// card and the second card is pressed.
test("a form refusal of Approve puts Dispatch's reason before the note that the person typed, in each card of the request", async () => {
  const user = userEvent.setup();
  const input = ask({
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
  });
  const note = "I read each statement, and I approve them.";
  answerAskAnswers().mockRejectedValue(specFormRefusal());
  const { view } = renderCard(
    (["first", "second"] as const).map((place) => (
      <div data-testid={place} key={place}>
        <AskCard ask={input} getAskThread={emptyThread(input)} variant="full" />
      </div>
    ))
  );

  try {
    const first = within(view.getByTestId("first")).getByTestId("ask-ask-1");
    const second = within(view.getByTestId("second")).getByTestId("ask-ask-1");
    // The note goes in the box first: the card's Approve picks the option and sends it in one
    // press (the design's Part 2, 9.2 row 10d), so there is no second press to type between.
    await within(first).findByRole("button", { name: "Approve" });
    await user.click(within(first).getByLabelText("Note (optional)"));
    await user.paste(note);
    await user.click(within(second).getByRole("button", { name: "Approve" }));

    for (const card of [first, second]) {
      await within(card).findByRole("alert");
      await waitFor(() =>
        expect(
          (within(card).getByLabelText("Reason (required)") as HTMLTextAreaElement).value
        ).toBe(`${specFormRefusalBody.changes_reason}\n\n${note}`)
      );
    }
  } finally {
    view.unmount();
  }
});

// A refusal of Approve is the request's that the person pressed on, whichever ask the card shows by
// the time it lands: each press carries its ask, and a host may draw the card for the next request
// while the answer is out. The refusal is kept for the first request, and its reason goes into the
// first ask's draft, so the card drawn for the next request keeps its own field and shows no
// refusal, and the card drawn for the first request again shows the refusal and the reason.
test("a form refusal of Approve that lands after the card moves to another request stays with the request it was pressed on", async () => {
  const user = userEvent.setup();
  const first = ask({
    approval: {
      artifact_id: "artifact-1",
      documents: null,
      name: "first.md",
      requested_version: 12,
      version: 12,
    },
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve the first spec?",
  });
  const next: OwnedAsk = {
    ...first,
    approval: {
      artifact_id: "artifact-2",
      documents: null,
      name: "second.md",
      requested_version: 3,
      version: 3,
    },
    id: "ask-2",
    question: "Approve the second spec?",
  };
  const answered: string[] = [];
  const refusal = Promise.withResolvers<Ask>();
  answerAskAnswers().mockImplementation((id) => {
    answered.push(id);
    return refusal.promise;
  });
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const draw = (input: OwnedAsk) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <AskCard ask={input} getAskThread={emptyThread(input)} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw(first));

  try {
    // The card answers an approval with its own Approve, which picks the option and sends it in
    // one press (the design's Part 2, 9.2 row 10d).
    await user.click(
      await within(view.getByTestId("ask-ask-1")).findByRole("button", { name: "Approve" })
    );
    await waitFor(() => expect(answered).toEqual(["ask-1"]));

    view.rerender(draw(next));
    const shown = await view.findByTestId("ask-ask-2");
    await act(async () => {
      refusal.reject(specFormRefusal());
    });

    expect(within(shown).queryByRole("alert")).not.toBeInTheDocument();
    expect(within(shown).queryByLabelText("Reason (required)")).not.toBeInTheDocument();
    expect((shown.querySelector("textarea[data-ask-answer]") as HTMLTextAreaElement).value).toBe(
      ""
    );

    view.rerender(draw(first));
    const again = await view.findByTestId("ask-ask-1");
    expect((await within(again).findByRole("alert")).textContent).toBe(cardRefusal);
    expect(within(again).getByLabelText("Reason (required)")).toBeTruthy();
    expect((within(again).getByLabelText("Reason (required)") as HTMLTextAreaElement).value).toBe(
      specFormRefusalBody.changes_reason
    );
  } finally {
    view.unmount();
  }
});

test("a Done / Can't question is an ordinary question: Other stays, Can't needs no reason", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask({
    options: [{ label: "Done" }, { label: "Can't" }],
    question: "Confirm the deployment.",
  });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const card = view.getByTestId("ask-ask-1");
    expect(within(card).queryByText("Action", { exact: true })).not.toBeInTheDocument();
    await user.click(await within(card).findByRole("radio", { name: "Can't" }));
    expect(within(card).getByRole("radio", { name: "Other" })).toBeTruthy();
    expect(within(card).queryByLabelText("Reason (required)")).not.toBeInTheDocument();
    const answer = within(card).getByRole("button", { name: "Answer" });
    expect(answer).not.toHaveAttribute("aria-disabled");
    expect(answer).not.toHaveAttribute("title");
    await user.click(answer);
    await waitFor(() =>
      expect(submitted).toEqual([{ selected: ["Can't"], expected_edited_at: null }])
    );
  } finally {
    view.unmount();
  }
});

test("the compact card focuses the reason field when Request changes is picked, again when it is picked again", async () => {
  const user = userEvent.setup();
  const input = ask({
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
  });
  const { view } = renderCard(
    <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    // The card answers an approval with its own two controls and no option rows, so the box
    // takes a note until the request for changes is picked (the design's Part 2, 9.2 row 10d).
    // Approve is the press that sends it, and stands ready.
    await view.findByRole("button", { name: "Approve" });
    expect(within(card).getByLabelText("Note (optional)")).not.toHaveFocus();
    const sendable = within(card).getByRole("button", { name: "Approve" });
    expect(sendable).not.toHaveAttribute("aria-disabled");
    expect(sendable).not.toHaveAttribute("disabled");

    await user.click(within(card).getByRole("button", { name: "Request changes" }));
    const reason = within(card).getByLabelText("Reason (required)");
    expect(reason).toHaveFocus();
    const send = within(card).getByRole("button", { name: "Send request for changes" });
    expect(send.getAttribute("aria-disabled")).toBe("true");
    expect(within(card).getByText("Add a reason to send the request for changes")).toBeTruthy();
    await user.click(reason);
    await user.paste("Needs another pass.");
    expect(send).not.toHaveAttribute("aria-disabled");

    // Cancel puts the choice away: the field is a note again, and a second press of the request
    // for changes makes it the reason, which must take the focus again.
    await user.click(within(card).getByRole("button", { name: "Cancel" }));
    expect(within(card).queryByLabelText("Reason (required)")).not.toBeInTheDocument();
    await user.click(within(card).getByRole("button", { name: "Request changes" }));
    expect(within(card).getByLabelText("Reason (required)")).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("AskCard submits selected options alongside a typed note", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask({ multiple: true, options: [{ label: "Docs" }, { label: "Tests" }] });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await user.click(await view.findByRole("checkbox", { name: "Docs" }));
    await user.click(view.getByLabelText("Your answer"));
    await user.paste("Also update the wiki");
    await user.click(view.getByRole("button", { name: "Answer" }));

    await waitFor(() =>
      expect(submitted).toEqual([
        { selected: ["Docs"], text: "Also update the wiki", expected_edited_at: null },
      ])
    );
  } finally {
    view.unmount();
  }
});

test("AskCard requires text when Other is selected with real multiple options", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask({ multiple: true, options: [{ label: "Docs" }, { label: "Tests" }] });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await user.click(await view.findByRole("checkbox", { name: "Docs" }));
    await user.click(view.getByRole("checkbox", { name: "Other" }));
    const answer = view.getByRole("button", { name: "Answer" });
    expect(answer).toHaveAttribute("aria-disabled", "true");
    await user.click(view.getByLabelText("Your answer"));
    await user.paste("Also update the guide.");
    expect(answer).not.toHaveAttribute("aria-disabled");
    await user.click(answer);

    await waitFor(() =>
      expect(submitted).toEqual([
        {
          selected: ["Docs"],
          text: "Also update the guide.",
          expected_edited_at: null,
        },
      ])
    );
  } finally {
    view.unmount();
  }
});

test("AskCard submits a selected single option with added context", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    await user.click(view.getByLabelText("Your answer"));
    await user.paste("After review.");
    await user.click(view.getByRole("button", { name: "Answer" }));

    await waitFor(() =>
      expect(submitted).toEqual([
        { selected: ["Ship"], text: "After review.", expected_edited_at: null },
      ])
    );
  } finally {
    view.unmount();
  }
});

test("AskCard restores its inbox entry if an optimistic answer fails", async () => {
  const user = userEvent.setup();
  let rejectAnswer: (reason?: unknown) => void = () => {};
  const pendingAnswer = new Promise<Ask>((_resolve, reject) => {
    rejectAnswer = reject;
  });
  const input = ask({ options: [{ label: "Ship" }] });
  answerAskAnswers().mockImplementation(() => pendingAnswer);
  const { queryClient, view } = renderCard(
    <AskCard ask={input} getAskThread={emptyThread(input)} />
  );
  const inboxInput: InboxRow = {
    ...input,
    last_reply: null,
    priority: null,
    priority_from: null,
    resolved_priority: null,
    snoozed_until: null,
    thread: {
      answers: [],
      claimant: null,
      edits: [],
      followers: [],
      replies: [],
      route: null,
      route_status: null,
      route_holder: null,
      route_status_reason: null,
    },
  };
  queryClient.setQueryData<InboxRow[]>(["inbox"], [inboxInput]);

  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    await user.click(view.getByRole("button", { name: "Answer" }));

    await waitFor(() => expect(queryClient.getQueryData<InboxRow[]>(["inbox"])).toEqual([]));
    rejectAnswer(new Error("offline"));
    await waitFor(() =>
      expect(queryClient.getQueryData<InboxRow[]>(["inbox"])).toEqual([inboxInput])
    );
  } finally {
    view.unmount();
  }
});

test("AskCard reloads a changed question, requires the human to reconfirm, and answers the new wording", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const input = ask({ options: [{ label: "Ship" }] });
  const current = ask({
    edited_at: "2026-09-12T12:00:00Z",
    options: [{ label: "Hold" }],
    question: "Should we hold this release?",
  });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    if (submitted.length === 1) {
      throw new ApiError(409, { code: "ASK_EDITED", error: "question changed" });
    }
    return answered(current, submission.selected);
  });
  const { view } = renderCard(
    <AskCard
      ask={input}
      getAskThread={async () => ({
        ask: current,
        answers: [],
        edits: [],
        claimant: null,
        followers: [],
        route: null,
        route_status: null,
        route_holder: null,
        route_status_reason: null,
        replies: [],
      })}
    />
  );

  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    await user.click(view.getByRole("button", { name: "Answer" }));

    await view.findByText(/This question changed while you were answering/);
    expect(view.getByText("Should we hold this release?")).toBeTruthy();
    expect(view.getByRole("radio", { name: "Hold" })).not.toHaveAttribute("checked");
    // The pick is cleared, so the action asks back again, and the empty box refuses it.
    expect(view.getByRole("button", { name: "Ask back" })).toHaveAttribute("aria-disabled", "true");
    expect(
      within(view.getByRole("alert")).queryByRole("button", { name: "Retry" })
    ).not.toBeInTheDocument();

    await user.click(view.getByRole("radio", { name: "Hold" }));
    await user.click(view.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(submitted).toHaveLength(2));
    expect(submitted[1]).toMatchObject({
      selected: ["Hold"],
      expected_edited_at: "2026-09-12T12:00:00Z",
    });
  } finally {
    view.unmount();
  }
});

test("an answered ask lists every option, marks the selection, and shows when it was asked and answered", async () => {
  const input = ask({
    created_at: "2026-09-10T09:00:00Z",
    options: [{ label: "Ship" }, { description: "Wait for QA", label: "Hold" }],
  });
  const { view } = renderCard(
    <AskCard ask={answered(input, ["Ship"])} getAskThread={emptyThread(input)} />
  );

  try {
    const options = within(view.getByRole("list", { name: "Options" })).getAllByRole("listitem");
    expect(options.map((option) => option.dataset.selected)).toEqual(["true", "false"]);
    expect(within(options[0] as HTMLElement).getByLabelText("Selected")).toBeTruthy();
    await waitFor(() => expect(options[1]?.textContent).toContain("Wait for QA"));

    const card = view.getByTestId("ask-ask-1");
    expect(card.textContent).toMatch(/Asked .*\s·\sAnswered by alice/);
    // Three times in the card: the source line's "asked ‹age›", which the card draws over the
    // record (the design's Part 2, 9.2 row 4), and the record's own two.
    expect(card.querySelectorAll("time")).toHaveLength(3);
    expect(card).toHaveTextContent("An agent");
  } finally {
    view.unmount();
  }
});

test("AskCard shows submitted free text in its answered card", async () => {
  const user = userEvent.setup();
  const input = ask({
    options: [
      { description: "Ship immediately", label: "Ship" },
      { description: "Wait for review", label: "Hold" },
    ],
  });
  answerAskAnswers().mockResolvedValue(answered(input, ["Ship"], "Proceed."));
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await user.click(await view.findByRole("radio", { name: /^Ship/ }));
    await user.click(view.getByLabelText("Your answer"));
    await user.paste("Proceed.");
    await user.click(view.getByRole("button", { name: "Answer" }));

    await waitFor(() => expect(view.getByText(/Answered by/)).toBeTruthy());
    const card = view.getByTestId("ask-ask-1");
    expect(card.textContent).toMatch(/Asked .*\s·\sAnswered by alice/);
    expect(card.querySelectorAll("time")).toHaveLength(3);
    expect(within(card).getAllByRole("listitem")[0]?.dataset.selected).toBe("true");
    expect(view.getByText("Proceed.")).toBeTruthy();
    expect(view.queryByRole("button", { name: "Answer" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("an answered ask records a chosen Other answer under an Other label, not as an addendum", async () => {
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const { view } = renderCard(
    <AskCard
      ask={answered(input, [], "Neither, let's wait a week")}
      getAskThread={emptyThread(input)}
    />
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    expect(await within(card).findByText("Other")).toBeTruthy();
    // The answer is Markdown (`MarkdownBody`), empty until the lazy Markdown engine loads.
    expect(await within(card).findByText("Neither, let's wait a week")).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("AskCard retries a failed answer without losing its form", async () => {
  const user = userEvent.setup();
  let attempts = 0;
  const input = ask({ options: [{ label: "Ship" }] });
  answerAskAnswers().mockImplementation(async () => {
    attempts += 1;
    if (attempts === 1) {
      throw new Error("offline");
    }
    return answered(input, ["Ship"]);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    await user.click(view.getByRole("button", { name: "Answer" }));
    await view.findByRole("alert");
    await user.click(view.getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(view.getByText(/Answered by/)).toBeTruthy());
    expect(attempts).toBe(2);
  } finally {
    view.unmount();
  }
});

test("AskCard ignores a same-task duplicate answer submit", async () => {
  const user = userEvent.setup();
  let attempts = 0;
  const input = ask({ options: [{ label: "Ship" }] });
  answerAskAnswers().mockImplementation(async () => {
    attempts += 1;
    return answered(input, ["Ship"]);
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    const submit = view.getByRole("button", { name: "Answer" });
    // Both presses land in one task, before the render that disables Answer under them: that is
    // the duplicate this row ignores, and user-event renders between its own interactions.
    fireEvent.click(submit);
    fireEvent.click(submit);

    await waitFor(() => expect(view.getByText(/Answered by/)).toBeTruthy());
    expect(attempts).toBe(1);
  } finally {
    view.unmount();
  }
});

test("AskCard renders replies under the question without an open-ask thread composer", async () => {
  const input = ask();
  const { view } = renderCard(
    <AskCard
      ask={input}
      getAskThread={async () => ({
        ask: input,
        answers: [],
        edits: [],
        claimant: null,
        followers: [],
        route: null,
        route_status: null,
        route_holder: null,
        route_status_reason: null,
        replies: [reply({ id: "comment-1", body: "Any update?" })],
      })}
    />
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    await waitFor(() => expect(card).toHaveTextContent("Any update?"));
    expect(
      within(view.getByTestId("thread-ask-1")).getByText("alice", { exact: false })
    ).toBeTruthy();
    expect(view.queryByLabelText("Reply")).not.toBeInTheDocument();
    expect(view.queryByText("Replying does not answer the question.")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("AskCard keeps the thread and reply composer visible after the ask is answered", async () => {
  const user = userEvent.setup();
  const input = ask({ options: [{ label: "Ship" }] });
  answerAskAnswers().mockResolvedValue(answered(input, ["Ship"]));
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    await user.click(view.getByRole("button", { name: "Answer" }));

    await waitFor(() => expect(view.getByText(/Answered by/)).toBeTruthy());
    // Answering is a distinct event, not the end of the conversation: the
    // thread section (and its composer) stays mounted below the answer.
    expect(view.getByRole("button", { name: "Reply" })).toBeTruthy();
    expect(view.getByLabelText("Reply")).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("the thread composer appears only once an ask is no longer open", async () => {
  const openAsk = ask();
  const { view: openView } = renderCard(
    <AskCard ask={openAsk} getAskThread={emptyThread(openAsk)} />
  );
  const answeredInput = ask({ options: [{ label: "Ship" }] });
  const answeredAsk = answered(answeredInput, ["Ship"]);
  const { view: answeredView } = renderCard(
    <AskCard ask={answeredAsk} getAskThread={emptyThread(answeredAsk)} />
  );
  const resolvedAsk: OwnedAsk = {
    ...ask({ id: "ask-resolved" }),
    resolution: {
      actor: { id: "session-1", kind: "session" },
      at: "2026-09-09T00:05:00Z",
      kind: "retracted",
      reason: "Superseded.",
    },
    state: "resolved",
  };
  const { view: resolvedView } = renderCard(
    <AskCard ask={resolvedAsk} getAskThread={emptyThread(resolvedAsk)} />
  );

  try {
    const openScope = within(openView.container);
    const answeredScope = within(answeredView.container);
    const resolvedScope = within(resolvedView.container);
    expect(await openScope.findByLabelText("Your answer")).toBeTruthy();
    expect(openScope.queryByLabelText("Reply")).not.toBeInTheDocument();

    expect(await answeredScope.findByLabelText("Reply")).toBeTruthy();
    expect(answeredScope.getByRole("button", { name: "Reply" })).toBeTruthy();
    expect(
      answeredScope.queryByText("Replying does not answer the question.")
    ).not.toBeInTheDocument();

    // A resolved ask is not open either, however it was resolved.
    expect(await resolvedScope.findByLabelText("Reply")).toBeTruthy();
    expect(resolvedScope.getByRole("button", { name: "Reply" })).toBeTruthy();
  } finally {
    openView.unmount();
    answeredView.unmount();
    resolvedView.unmount();
  }
});

// `b` asks back over a picked option, which on an ask with options is the one way to: with no
// option picked the action already asks back.
test("AskCard asks back from its answer field and clears the text without clearing the selection", async () => {
  const user = userEvent.setup();
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const posted: Array<{
    issueKey: string;
    body: string | undefined;
    askId: string | null | undefined;
  }> = [];
  answerIssueComments().mockImplementation(async (issueKey, body) => {
    posted.push({ issueKey, body: body.body, askId: body.ask_id });
    return reply({ body: body.body });
  });
  const { view } = renderCard(
    <KeymapProvider>
      <AskCard ask={input} getAskThread={emptyThread(input)} />
    </KeymapProvider>
  );

  try {
    const ship = await view.findByRole("radio", { name: "Ship" });
    await user.click(ship);
    const field = view.getByLabelText("Your answer");
    await user.click(field);
    await user.paste("Any update on this?");
    expect(view.getByRole("button", { name: "Answer" })).toBeTruthy();
    // `b` sends the box as a question back in one press; the pick stays.
    act(() => ship.focus());
    await user.keyboard("b");

    await waitFor(() =>
      expect(posted).toEqual([{ issueKey: "CORE-1", body: "Any update on this?", askId: "ask-1" }])
    );
    await waitFor(() => expect(field).toHaveProperty("value", ""));
    expect((ship as HTMLInputElement).checked).toBe(true);
  } finally {
    view.unmount();
  }
});

test("AskCard surfaces a retryable error when asking back fails", async () => {
  const user = userEvent.setup();
  let attempts = 0;
  const input = ask();
  answerIssueComments().mockImplementation(async (_issueKey, body) => {
    attempts += 1;
    if (attempts === 1) {
      throw new Error("offline");
    }
    return reply({ body: body.body });
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    await user.click(view.getByLabelText("Your answer"));
    await user.paste("Retry me");
    // The menu's Ask back sends the box as a question back in one press.
    await chooseAskBack(user, view);
    const alert = await view.findByRole("alert");
    expect(alert).toHaveTextContent("Could not send your clarification.");
    await user.click(view.getByRole("button", { name: "Retry" }));

    await waitFor(() => expect(attempts).toBe(2));
  } finally {
    view.unmount();
  }
});

test("a resolved ask keeps its question and options, names how it closed once in its head with no badge, and still takes a reply", async () => {
  const input = {
    ...ask({
      options: [{ label: "Ship" }, { label: "Hold" }],
    }),
    resolution: {
      actor: { id: "session-1", kind: "session" },
      at: "2026-09-10T09:30:00Z",
      kind: "retracted",
      reason: "Superseded.",
    },
    state: "resolved",
  } as unknown as Ask;
  // The resolution names its actor with a link to that agent's live conversation; `renderCard`
  // renders inside a router, as the app always does.
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    expect(await view.findByText(input.question)).toBeTruthy();
    expect(view.getByRole("list", { name: "Options" }).children).toHaveLength(2);
    // The state stands once, in the card's head; the record under it draws no badge.
    expect(view.container.querySelector("[data-ask-state]")?.textContent).toBe("Retracted");
    expect(view.queryByTestId("ask-resolution-badge")).toBeNull();
    const resolution = input.resolution;
    if (resolution === undefined) {
      throw new Error("resolved Ask fixture is missing its resolution");
    }
    await waitFor(() => expect(view.getAllByText(resolution.reason)).toHaveLength(1));
    // The conversation under a settled question goes on: the thread keeps its reply composer.
    expect(view.getByRole("textbox", { name: "Reply" })).toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("AskCard shows the newest two replies, expands the earlier ones, and puts a fresh reply last", async () => {
  const user = userEvent.setup();
  const input = answered(ask(), ["Ship"]);
  let replies = [
    reply({ body: "Oldest reply", created_at: "2026-09-09T00:01:00Z", id: "comment-1" }),
    reply({ body: "Older reply", created_at: "2026-09-09T00:02:00Z", id: "comment-2" }),
    reply({ body: "Middle reply", created_at: "2026-09-09T00:03:00Z", id: "comment-3" }),
    reply({ body: "Newer reply", created_at: "2026-09-09T00:04:00Z", id: "comment-4" }),
    reply({ body: "Newest reply", created_at: "2026-09-09T00:05:00Z", id: "comment-5" }),
  ];
  const thread = async () => ({
    ask: input,
    answers: [],
    claimant: null,
    edits: [],
    followers: [],
    replies,
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  });
  answerIssueComments().mockImplementation(async () => {
    const fresh = reply({
      body: "Fresh reply",
      created_at: "2026-09-09T00:06:00Z",
      id: "comment-6",
    });
    replies = [...replies, fresh];
    return fresh;
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={thread} thread="collapsed" />);

  try {
    const threadElement = await view.findByTestId("thread-ask-1");
    await waitFor(() =>
      expect(shownReplyBodies(threadElement)).toEqual(["Newer reply", "Newest reply"])
    );
    expect(view.queryByText("Middle reply")).not.toBeInTheDocument();

    const showMore = view.getByRole("button", { name: "Show 3 earlier replies" });
    expect(showMore).toHaveAttribute("aria-expanded", "false");
    expect(showMore.getAttribute("aria-controls")).not.toBeNull();
    showMore.focus();
    await user.click(showMore);
    await waitFor(() =>
      expect(shownReplyBodies(threadElement)).toEqual([
        "Oldest reply",
        "Older reply",
        "Middle reply",
        "Newer reply",
        "Newest reply",
      ])
    );
    const showFewer = view.getByRole("button", { name: "Show fewer replies" });
    expect(showFewer).toHaveFocus();
    expect(showFewer).toHaveAttribute("aria-expanded", "true");
    expect(controlledBy(showFewer)?.textContent).toContain("Middle reply");
    await user.click(showFewer);
    await waitFor(() =>
      expect(shownReplyBodies(threadElement)).toEqual(["Newer reply", "Newest reply"])
    );

    await user.click(view.getByRole("button", { name: "Write a reply" }));
    const replyField = view.getByLabelText("Reply");
    await user.click(replyField);
    await user.paste("Fresh reply");
    // The form's own submit, which user-event has no form for.
    fireEvent.submit(replyField.closest("form") as HTMLFormElement);
    await waitFor(() =>
      expect(shownReplyBodies(threadElement)).toEqual(["Newest reply", "Fresh reply"])
    );
  } finally {
    view.unmount();
  }
});

test("a compact answered ask's Write a reply reveals its composer as the next keyboard stop", async () => {
  const user = userEvent.setup();
  const input = answered(ask(), ["Ship"]);
  const { view } = renderCard(
    <AskCard
      ask={input}
      getAskThread={async () => ({
        ask: input,
        answers: [],
        edits: [],
        claimant: null,
        followers: [],
        route: null,
        route_status: null,
        route_holder: null,
        route_status_reason: null,
        replies: [reply({ body: "Earlier reply" })],
      })}
      thread="collapsed"
    />
  );

  try {
    await view.findByText("Earlier reply");
    const replyToggle = view.getByRole("button", { name: "Write a reply" });
    // Enter or Space on a native button activates it as a click; focus stays on the button.
    replyToggle.focus();
    await user.click(replyToggle);
    expect(replyToggle).toHaveAttribute("aria-expanded", "true");
    expect(replyToggle).toHaveFocus();

    const field = view.getByLabelText("Reply");
    act(() => {
      nextTabStop(replyToggle)?.focus();
    });
    expect(field).toHaveFocus();
    expect(controlledBy(replyToggle)?.contains(field)).toBe(true);
    // The toggle and the form's submit button have distinct names.
    expect(view.getAllByRole("button", { name: "Reply" })).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test("a reply arriving while the earlier replies are shown lands last and keeps them shown", async () => {
  const user = userEvent.setup();
  const input = answered(ask(), ["Ship"]);
  let replies = [
    reply({ body: "Oldest reply", created_at: "2026-09-09T00:01:00Z", id: "comment-1" }),
    reply({ body: "Middle reply", created_at: "2026-09-09T00:02:00Z", id: "comment-2" }),
    reply({ body: "Newest reply", created_at: "2026-09-09T00:03:00Z", id: "comment-3" }),
  ];
  const { queryClient, view } = renderCard(
    <AskCard
      ask={input}
      getAskThread={async () => ({
        ask: input,
        answers: [],
        claimant: null,
        edits: [],
        followers: [],
        replies,
        route: null,
        route_status: null,
        route_holder: null,
        route_status_reason: null,
      })}
      thread="collapsed"
    />
  );

  try {
    const threadElement = await view.findByTestId("thread-ask-1");
    await user.click(await view.findByRole("button", { name: "Show 1 earlier reply" }));
    await waitFor(() =>
      expect(shownReplyBodies(threadElement)).toEqual([
        "Oldest reply",
        "Middle reply",
        "Newest reply",
      ])
    );

    // A comment event invalidates the ask's thread, as the live stream does.
    replies = [
      ...replies,
      reply({ body: "Arriving reply", created_at: "2026-09-09T00:04:00Z", id: "comment-4" }),
    ];
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["ask-thread", input.id] });
    });

    await waitFor(() =>
      expect(shownReplyBodies(threadElement)).toEqual([
        "Oldest reply",
        "Middle reply",
        "Newest reply",
        "Arriving reply",
      ])
    );
    const showFewer = view.getByRole("button", { name: "Show fewer replies" });
    expect(showFewer).toHaveAttribute("aria-expanded", "true");
  } finally {
    view.unmount();
  }
});

test("a link to a folded reply opens the fold and still lets the reader collapse it", async () => {
  const user = userEvent.setup();
  const input = answered(ask(), ["Ship"]);
  const replies = [
    reply({ body: "Oldest reply", created_at: "2026-09-09T00:01:00Z", id: "comment-1" }),
    reply({ body: "Middle reply", created_at: "2026-09-09T00:02:00Z", id: "comment-2" }),
    reply({ body: "Newest reply", created_at: "2026-09-09T00:03:00Z", id: "comment-3" }),
  ];
  const { view } = renderCard(
    <AskCard
      ask={input}
      currentReplyId="comment-1"
      getAskThread={async () => ({
        ask: input,
        answers: [],
        claimant: null,
        edits: [],
        followers: [],
        replies,
        route: null,
        route_status: null,
        route_holder: null,
        route_status_reason: null,
      })}
      thread="collapsed"
    />
  );

  try {
    const threadElement = await view.findByTestId("thread-ask-1");
    // The link names a reply behind the fold, so the card lands with the fold open.
    await waitFor(() =>
      expect(shownReplyBodies(threadElement)).toEqual([
        "Oldest reply",
        "Middle reply",
        "Newest reply",
      ])
    );

    // The reader stays on that URL, so the link must not pin the fold open.
    await user.click(view.getByRole("button", { name: "Show fewer replies" }));
    await waitFor(() =>
      expect(shownReplyBodies(threadElement)).toEqual(["Middle reply", "Newest reply"])
    );
    const showMore = view.getByRole("button", { name: "Show 1 earlier reply" });
    expect(showMore).toHaveAttribute("aria-expanded", "false");

    await user.click(showMore);
    await waitFor(() =>
      expect(view.getByRole("button", { name: "Show fewer replies" })).toBeTruthy()
    );
  } finally {
    view.unmount();
  }
});

test("AskCard with no replies offers Write a reply only once the ask is not open, and retries a failed thread fetch", async () => {
  const user = userEvent.setup();
  const openInput = ask();
  const { view: open } = renderCard(
    <AskCard ask={openInput} getAskThread={emptyThread(openInput)} thread="collapsed" />
  );
  const answeredInput = ask({
    id: "ask-answered",
    state: "answered",
    answer: { at: "2026-09-09T00:05:00Z", selected: ["Yes"], text: null, user: "alice" },
  });
  const { view: answered } = renderCard(
    <AskCard ask={answeredInput} getAskThread={emptyThread(answeredInput)} thread="collapsed" />
  );
  const resolvedInput: OwnedAsk = {
    ...ask({ id: "ask-resolved" }),
    resolution: {
      actor: { id: "session-1", kind: "session" },
      at: "2026-09-09T00:05:00Z",
      kind: "declined",
      reason: "Not mine to say.",
    },
    state: "resolved",
  };
  const { view: resolved } = renderCard(
    <AskCard ask={resolvedInput} getAskThread={emptyThread(resolvedInput)} thread="collapsed" />
  );
  let attempts = 0;
  const failedInput = ask({ id: "ask-2" });
  const { view: failed } = renderCard(
    <AskCard
      ask={failedInput}
      getAskThread={async () => {
        attempts += 1;
        if (attempts === 1) throw new Error("boom");
        return {
          ask: failedInput,
          answers: [],
          claimant: null,
          edits: [],
          followers: [],
          replies: [],
          route: null,
          route_status: null,
          route_holder: null,
          route_status_reason: null,
        };
      }}
      thread="collapsed"
    />
  );

  try {
    const openCard = within(open.container);
    const answeredCard = within(answered.container);
    const resolvedCard = within(resolved.container);
    const failedCard = within(failed.container);
    await answeredCard.findByRole("button", { name: "Write a reply" });
    // A resolved ask is not open either, however it was resolved.
    await resolvedCard.findByRole("button", { name: "Write a reply" });
    // The open ask's only composer is the card's own answer box under its split button.
    await openCard.findByRole("button", { name: "More actions" });
    expect(openCard.queryByRole("button", { name: "Write a reply" })).not.toBeInTheDocument();
    const retry = await failedCard.findByRole("button", { name: "Replies unavailable — retry" });
    expect(retry).toHaveAttribute("title", "boom");

    await user.click(retry);
    await waitFor(() =>
      expect(
        failedCard.queryByRole("button", { name: "Replies unavailable — retry" })
      ).not.toBeInTheDocument()
    );
    expect(failedCard.queryByRole("button", { name: "Write a reply" })).not.toBeInTheDocument();
  } finally {
    open.unmount();
    answered.unmount();
    resolved.unmount();
    failed.unmount();
  }
});

test("a reply composer remounted while its send is out shows the draft held and posts once", async () => {
  const user = userEvent.setup();
  const input = answered(ask(), []);
  const sent = Promise.withResolvers<Comment>();
  const bodies: (string | undefined)[] = [];
  answerIssueComments().mockImplementation(async (_issueKey, body) => {
    bodies.push(body.body);
    return sent.promise;
  });
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const composer = () => (
    <QueryClientProvider client={queryClient}>
      <AskReplyComposer ask={input} />
    </QueryClientProvider>
  );
  const first = render(composer());
  await user.click(first.getByRole("textbox", { name: "Reply" }));
  await user.paste("hello");
  await user.click(first.getByRole("button", { name: "Reply" }));
  await waitFor(() => expect(bodies).toEqual(["hello"]));
  first.unmount();

  // Write a reply closed and reopened, or a margin tab switch, mid-send.
  const second = render(composer());
  try {
    const field = second.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    expect(field.value).toBe("hello");
    // The box is held while the send is out (`heldField`): read-only, never `disabled`.
    expect(field.readOnly).toBe(true);
    expect(field.disabled).toBe(false);
    const send = second.getByRole("button", { name: /^Repl/ }) as HTMLButtonElement;
    // The send holds Reply by its `busy` (`RefusableButton`): `aria-disabled`, the focus kept,
    // and a press of it posts nothing a second time.
    expect(send.getAttribute("aria-disabled")).toBe("true");
    expect(send.disabled).toBe(false);
    act(() => send.focus());
    fireEvent.click(send);
    expect(send).toHaveFocus();
    await user.click(send);

    await act(async () => sent.resolve(reply({ body: "hello" })));
    await waitFor(() => expect(field.value).toBe(""));
    await waitFor(() => expect(field.readOnly).toBe(false));
    expect(field.disabled).toBe(false);
    expect(bodies).toEqual(["hello"]);
  } finally {
    second.unmount();
  }
});

test("two reply composers for one ask share its draft and its send", async () => {
  const user = userEvent.setup();
  const input = answered(ask(), []);
  const sent = Promise.withResolvers<Comment>();
  const bodies: (string | undefined)[] = [];
  answerIssueComments().mockImplementation(async (_issueKey, body) => {
    bodies.push(body.body);
    return sent.promise;
  });
  // The margin's inline composer and a Conversation or decision-block composer, on one page.
  const { view } = renderCard(
    <>
      <AskReplyComposer ask={input} />
      <AskReplyComposer ask={input} />
    </>
  );
  try {
    const [margin, block] = view.getAllByRole("textbox", {
      name: "Reply",
    }) as HTMLTextAreaElement[];
    await user.click(margin);
    await user.paste("One draft");
    expect(block.value).toBe("One draft");

    await user.click(view.getAllByRole("button", { name: "Reply" })[1] as HTMLElement);
    await waitFor(() => expect(bodies).toEqual(["One draft"]));
    expect(margin.readOnly).toBe(true);
    expect(block.readOnly).toBe(true);

    await act(async () => sent.resolve(reply({ body: "One draft" })));
    await waitFor(() => expect(margin.value).toBe(""));
    expect(block.value).toBe("");
    expect(bodies).toEqual(["One draft"]);
  } finally {
    view.unmount();
  }
});

// Ctrl+Enter in the reply box sends the reply, and the box is held while it is out: read-only and
// `aria-disabled`, never `disabled`, which drops the focus to the body in a browser (emulated
// here, as happy-dom keeps it). So the focus stays in the box through the hold, typing changes
// nothing then, and the box is the reader's again, empty, once the reply lands.
test("Ctrl+Enter in the reply box keeps the focus in the box through the reply's hold", async () => {
  const user = userEvent.setup();
  const unemulate = emulateChromiumFocusFixup();
  const input = answered(ask(), []);
  const sent = Promise.withResolvers<Comment>();
  const bodies: (string | undefined)[] = [];
  answerIssueComments().mockImplementation(async (_issueKey, body) => {
    bodies.push(body.body);
    return sent.promise;
  });
  const { view } = renderCard(<AskReplyComposer ask={input} />);
  try {
    const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    await user.click(field);
    await user.paste("Shipping it");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(bodies).toEqual(["Shipping it"]));
    await waitFor(() => expect(field).toHaveAttribute("aria-disabled", "true"));
    expect(field.readOnly).toBe(true);
    expect(field).toHaveFocus();
    await user.keyboard("x");
    expect(field.value).toBe("Shipping it");

    await act(async () => sent.resolve(reply({ body: "Shipping it" })));
    await waitFor(() => expect(field.value).toBe(""));
    await waitFor(() => expect(field).not.toHaveAttribute("aria-disabled"));
    expect(field.readOnly).toBe(false);
    expect(field).toHaveFocus();
    expect(bodies).toEqual(["Shipping it"]);
  } finally {
    view.unmount();
    unemulate();
  }
});

// Reply pressed sends the reply, and the landing clears the draft: Reply then has nothing to send.
// It is held by `aria-disabled` for that, as while the reply is out, never `disabled`, which drops
// the focus to the body in a browser (emulated here, as happy-dom keeps it). So the focus stays on
// Reply, and a press of it then sends nothing.
test("Reply pressed keeps the focus when the reply lands and clears the draft, and a press then sends nothing", async () => {
  const user = userEvent.setup();
  const unemulate = emulateChromiumFocusFixup();
  const input = answered(ask(), []);
  const sent = Promise.withResolvers<Comment>();
  const bodies: (string | undefined)[] = [];
  answerIssueComments().mockImplementation(async (_issueKey, body) => {
    bodies.push(body.body);
    return sent.promise;
  });
  const { view } = renderCard(<AskReplyComposer ask={input} />);
  try {
    const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    await user.click(field);
    await user.paste("Shipping it");
    const send = view.getByRole("button", { name: "Reply" });
    await user.click(send);
    await waitFor(() => expect(bodies).toEqual(["Shipping it"]));
    expect(send).toHaveFocus();

    await act(async () => sent.resolve(reply({ body: "Shipping it" })));
    await waitFor(() => expect(field.value).toBe(""));
    await waitFor(() => expect(send.textContent).toBe("Reply"));
    // Still the reader's focus, held for its empty draft.
    expect(send).toHaveFocus();
    expect(send).toHaveAttribute("aria-disabled", "true");
    expect(send).not.toBeDisabled();
    await user.click(send);
    expect(bodies).toEqual(["Shipping it"]);
  } finally {
    view.unmount();
    unemulate();
  }
});

// The reply under an ask takes a picture as the answer does: it uploads to the ask's issue, Reply
// waits for it, and its text joins the ask's shared draft as it stands when the upload lands.
test("a picture pasted into a reply composer joins its draft and holds the send until it lands", async () => {
  const user = userEvent.setup();
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(async () => {
    await landed;
    return { artifact: { name: "shot.png", slug: "shot-png" }, version: { number: 1 } } as never;
  });
  const input = answered(ask(), []);
  const bodies: (string | undefined)[] = [];
  answerIssueComments().mockImplementation(async (_issueKey, body) => {
    bodies.push(body.body);
    return reply({ body: body.body });
  });
  const { view } = renderCard(<AskReplyComposer ask={input} uploadOwner={{ issue: "CORE-1" }} />);
  try {
    const field = view.getByRole("textbox", { name: "Reply" }) as HTMLTextAreaElement;
    await user.click(field);
    await user.paste("Looks right");
    // user-event's paste carries text, never the file this row uploads.
    fireEvent.paste(field, { clipboardData: { files: [png("shot.png")] } });
    await view.findByText("Uploading file…");
    // Reply is held by the upload (`RefusableButton`'s `busy`): `aria-disabled`, the focus kept,
    // and a press of it sends nothing.
    const held = view.getByRole("button", { name: "Reply" }) as HTMLButtonElement;
    expect(held.getAttribute("aria-disabled")).toBe("true");
    expect(held.disabled).toBe(false);
    act(() => held.focus());
    await user.click(held);
    expect(held).toHaveFocus();
    expect(bodies).toEqual([]);
    expect(uploadArtifact.mock.calls[0]?.[0]).toEqual({ issue: "CORE-1" });
    // Typed while the upload is out: the picture lands after it, not over it. The draft is
    // replaced in one edit, since a clear would be an edit of its own for the upload to land on.
    await user.click(field);
    await user.keyboard("{Control>}a{/Control}");
    await user.paste("Looks right to me");

    land();
    await waitFor(() =>
      expect(field.value).toBe(
        "Looks right to me ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)"
      )
    );
    await user.click(view.getByRole("button", { name: "Reply" }));
    await waitFor(() =>
      expect(bodies).toEqual([
        "Looks right to me ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)",
      ])
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});

test("a document ask links its project and document page", async () => {
  const input = ask({
    artifact_id: "artifact-1",
    document: { name: "Design notes", project: "CORE", slug: "design-notes" },
    issue_key: null,
  });
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([
    {
      ...input,
      last_reply: null,
      priority: null,
      priority_from: null,
      resolved_priority: null,
      snoozed_until: null,
      thread: {
        answers: [],
        claimant: null,
        edits: [],
        followers: [],
        replies: [],
        route: null,
        route_status: null,
        route_holder: null,
        route_status_reason: null,
      },
    },
  ]);
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  // The card the Inbox opens reads its document's subscribers, which this document has none of.
  const getArtifactSubscribers = spyOn(api, "getArtifactSubscribers").mockResolvedValue([]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  // A document has no assignee, so the Inbox lists its question under the Unassigned filter
  // rather than in the reader's own default list.
  const view = render(
    <MemoryRouter initialEntries={["/?assignee=unassigned"]}>
      <QueryClientProvider client={queryClient}>
        <Inbox />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    // The row's own owner link, the document's name in the key's place (spec R9, R15), which the
    // open question's head in the column beside it names with its project.
    const row = await waitFor(() => {
      const found = document.querySelector<HTMLElement>('[data-inbox-row="ask-1"]');
      if (found === null) throw new Error("the document ask's row is not drawn");
      return found;
    });
    expect(within(row).getByRole("link", { name: "Design notes" })).toHaveAttribute(
      "href",
      "/projects/CORE/documents/design-notes?ask=ask-1"
    );
  } finally {
    view.unmount();
    getInbox.mockRestore();
    whoAmI.mockRestore();
    getArtifactSubscribers.mockRestore();
  }
});

// The same copy-link target everywhere. In the Inbox and the reading pane, where the host passes
// no owner, the answered card names its reference from the row's own document, as the open card
// does: the ask read the answer leaves behind carries no document of its own.
test("an answered project-document ask keeps its copy-link control", async () => {
  const user = userEvent.setup();
  const input = ask({
    artifact_id: "artifact-1",
    document: { name: "Design notes", project: "CORE", slug: "design-notes" },
    issue_key: null,
    options: [{ label: "Ship" }],
  });
  answerAskAnswers().mockImplementation(async (_id, submission) =>
    answered(input, submission.selected)
  );
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const reference = "dispatch://CORE/artifact/design-notes/ask/ask-1";
    // The card keeps the ask's reference in its head's "⋯" menu, open and settled alike
    // (`inbox/AskFrameHead.tsx`'s `MoreMenu`), where the line of copy handles under the body
    // stood.
    const more = () => view.getByRole("button", { name: /^More for / });
    await user.click(more());
    expect(view.getByRole("button", { name: `Copy reference ${reference}` })).toBeTruthy();
    await user.click(more());
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    await user.click(view.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(view.getByText(/Answered by/)).toBeTruthy());

    await user.click(more());
    expect(view.getByRole("button", { name: `Copy reference ${reference}` })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

// The answer box makes two writes that treat a role nobody runs apart: Answer keeps its copy for a
// session that claims the role within three hours (`maxRoleKeeps` in the Go outbox), and Ask
// back, a comment, does not tell it (`resolveDeliveryTarget`). So the picker's `not told`, true of
// a comment's mention, is false here: the role's row says what each write does
// (`REF_PICKER_ASK_ANSWER_WORDS`).
test("the ask's @ picker says an answer waits for a Not running role and Ask back does not tell it", async () => {
  const user = userEvent.setup();
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([]);
  const architecture = spyOn(api, "getArchitecture").mockResolvedValue(architectureTree());
  const collaborators = spyOn(api, "getIssueCollaborators").mockResolvedValue(
    issueCollaborators({
      agents: [
        {
          kind: "session",
          last_at: null,
          legion: {
            replaced_at: null,
            replaced_by: null,
            role: "reviewer",
            role_token: "legion-p-core-1-reviewer",
            started_at: "2026-10-26T02:00:00Z",
          },
          reasons: [],
          session_id: "new-reviewer",
          title: "New reviewer",
        },
      ],
    })
  );
  const input = ask();
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const field = await view.findByLabelText("Your answer");
    await user.click(field);
    await user.paste("@");
    const listbox = await screen.findByRole("listbox", { name: "References" });
    const reviewer = await within(listbox).findByRole("option", {
      name: /legion-p-core-1-reviewer/,
    });
    expect(collaborators).toHaveBeenCalledWith("CORE-1");
    expect(within(reviewer).getByLabelText("Not running")).toBeDefined();
    expect(reviewer.textContent).toMatch(/answer waits.*Ask back does not tell/);
  } finally {
    view.unmount();
    architecture.mockRestore();
    collaborators.mockRestore();
    listAgents.mockRestore();
    listUsers.mockRestore();
  }
});

test("answering a document ask invalidates the document and projects, not an issue", async () => {
  const user = userEvent.setup();
  const input = ask({
    artifact_id: "artifact-1",
    document: { name: "Design notes", project: "CORE", slug: "design-notes" },
    issue_key: null,
    options: [{ label: "Ship" }],
  });
  answerAskAnswers().mockImplementation(async (_id, submission) =>
    answered(input, submission.selected)
  );
  const { queryClient, view } = renderCard(
    <AskCard ask={input} getAskThread={emptyThread(input)} />
  );
  const invalidate = spyOn(queryClient, "invalidateQueries");

  try {
    await user.click(await view.findByRole("radio", { name: "Ship" }));
    await user.click(view.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(view.getByText(/Answered by/)).toBeTruthy());
    const invalidated = invalidate.mock.calls.map((call) => call[0]?.queryKey);
    expect(invalidated).toContainEqual(["artifact", "artifact-1"]);
    expect(invalidated).toContainEqual(["projects"]);
    expect(invalidated).not.toContainEqual(["issue", null]);
    expect(invalidated).not.toContainEqual(["issues"]);
  } finally {
    invalidate.mockRestore();
    view.unmount();
  }
});

test("asking back from a document ask posts an artifact comment and keeps the selection", async () => {
  const user = userEvent.setup();
  const input = ask({
    artifact_id: "artifact-1",
    document: { name: "Design notes", project: "CORE", slug: "design-notes" },
    issue_key: null,
    options: [{ label: "Ship" }, { label: "Hold" }],
  });
  const createArtifactComment = answerArtifactComments().mockResolvedValue(reply());
  const { view } = renderCard(
    <KeymapProvider>
      <AskCard ask={input} getAskThread={emptyThread(input)} />
    </KeymapProvider>
  );

  try {
    const ship = await view.findByRole("radio", { name: "Ship" });
    await user.click(ship);
    const field = view.getByLabelText("Your answer");
    await user.click(field);
    await user.paste("Does this include the rollback?");
    // Over a picked option, `b` sends the box as a question back in one press.
    act(() => ship.focus());
    await user.keyboard("b");

    await waitFor(() =>
      expect(createArtifactComment).toHaveBeenCalledWith(
        "artifact-1",
        {
          ask_id: "ask-1",
          body: "Does this include the rollback?",
        },
        keyedAttempt
      )
    );
    await waitFor(() => expect(field).toHaveProperty("value", ""));
    expect((ship as HTMLInputElement).checked).toBe(true);
  } finally {
    view.unmount();
    createArtifactComment.mockRestore();
  }
});

test("AskCard compact variant keeps its answer box in place after selecting an option", async () => {
  const user = userEvent.setup();
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const { view } = renderCard(
    <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    const ship = await within(card).findByRole("radio", { name: "Ship" });
    await user.click(ship);
    expect((ship as HTMLInputElement).checked).toBe(true);
    expect((within(card).getByRole("radio", { name: "Hold" }) as HTMLInputElement).checked).toBe(
      false
    );
    expect(within(card).getByLabelText("Your answer")).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("the compact card's answer box stands in place, and picking an option leaves the reader on it", async () => {
  const user = userEvent.setup();
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const { view } = renderCard(
    <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    // The box stands in place with nothing pressed, and takes no focus of its own.
    const answer = await within(card).findByLabelText("Ask a question back");
    expect(answer).not.toHaveFocus();

    // Picking an option that needs no words takes the reader off neither the option they just
    // picked nor the box.
    // "Ship" is a Markdown label (`MarkdownBody`), unnamed until the lazy Markdown engine loads.
    const ship = await within(card).findByRole("radio", { name: "Ship" });
    await user.click(ship);
    expect(within(card).getByLabelText("Your answer")).toBeInTheDocument();
    expect(ship).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("AskCard compact variant renders long options as the same wrapping choice rows as the full card", async () => {
  const user = userEvent.setup();
  const label =
    "one table per model: a row per published result, a column per selected scorer, cells the score with its confidence interval";
  const description =
    "Wrong grain: a publish is per engagement and a scorer setting is per engagement, so a per-model table repeats the same selection on every row and hides which engagement chose it.";
  const input = ask({
    options: [
      { description, label },
      { description: "Cheapest; every new engagement needs an engineer.", label: "**no** UI" },
    ],
  });
  const { view } = renderCard(
    <div style={{ width: 320 }}>
      <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
    </div>
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    const options = within(card).getByRole("group", { name: "Answer options" });
    const first = await within(options).findByRole("radio", { name: `${label} ${description}` });
    expect(within(options).getByRole("radio", { name: "Other" })).toBeTruthy();
    // Markdown in a label renders to its text, and the text is the radio's accessible name.
    expect(await within(options).findByRole("radio", { name: /^no UI/ })).toBeTruthy();
    expect(within(options).queryAllByRole("button")).toHaveLength(0);
    // The answer box and the action stand in place. With no option picked the action asks back,
    // and refuses the empty box with its reason: it stays focusable and says why.
    const refused = within(card).getByRole("button", { name: "Ask back" });
    expect(refused).toHaveAttribute("aria-disabled", "true");
    expect(refused).not.toHaveAttribute("disabled");
    expect(refused).toHaveAccessibleDescription("Write something first.");

    await user.click(first);
    expect((first as HTMLInputElement).checked).toBe(true);
    expect(within(card).getByRole("button", { name: "Answer" })).not.toHaveAttribute(
      "aria-disabled"
    );
    expect(within(card).getByRole("button", { name: "Answer" })).not.toHaveAttribute("disabled");
    expect(within(card).getByLabelText("Your answer")).toBeInTheDocument();

    await user.click(within(options).getByRole("radio", { name: "Other" }));
    expect(await within(card).findByLabelText("Your answer")).toBeTruthy();
    expect(within(card).getByRole("button", { name: "Answer" }).getAttribute("aria-disabled")).toBe(
      "true"
    );
  } finally {
    view.unmount();
  }
});

test("AskCard compact variant keeps an open note visible when a real option is picked after typing", async () => {
  const user = userEvent.setup();
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  const sent: AnswerAskInput[] = [];
  answerAskAnswers().mockImplementation(async (_id, answerInput) => {
    sent.push(answerInput);
    return answered(input, answerInput.selected ?? [], answerInput.text ?? null);
  });
  const { view } = renderCard(
    <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    await user.click(await within(card).findByRole("radio", { name: "Other" }));
    const field = await within(card).findByLabelText("Your answer");
    await user.click(field);
    await user.paste("Ship, but only after the freeze.");

    await user.click(within(card).getByRole("radio", { name: "Ship" }));
    // The note is still on screen - nothing typed is sent without being visible.
    const note = within(card).getByLabelText("Your answer");
    expect((note as HTMLTextAreaElement).value).toBe("Ship, but only after the freeze.");
    await user.click(within(card).getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({
      selected: ["Ship"],
      text: "Ship, but only after the freeze.",
    });
  } finally {
    view.unmount();
  }
});

// While its answer is out Answer is held (`aria-disabled`), never disabled: the browser takes the
// focus off a button that turns disabled, which would drop the keyboard reader who pressed it onto
// the page. Held, it keeps the focus, and a second press sends nothing. Once the answer lands its
// record takes the form's place, and the card hands the focus the form held to the row. The hold
// on Answer while its answer is out is `RefusableButton`'s `busy` rule (`held-press.ts`).
test("AskCard compact variant keeps the focus on Answer while its answer is out, and hands it to the row when the answer lands", async () => {
  const user = userEvent.setup();
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  let release: (value: Ask) => void = () => {};
  let calls = 0;
  answerAskAnswers().mockImplementation(() => {
    calls += 1;
    const held = Promise.withResolvers<Ask>();
    release = held.resolve;
    return held.promise;
  });
  const { view } = renderCard(
    <div data-testid="row" tabIndex={-1}>
      <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
    </div>
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    await user.click(await within(card).findByRole("radio", { name: "Ship" }));
    const answer = within(card).getByRole("button", { name: "Answer" });
    await pressHeld(user, answer, { name: "Answer", sent: () => calls });
    answer.focus();
    expect(answer).toHaveFocus();
    await user.click(answer);
    await waitFor(() => expect(answer.getAttribute("aria-disabled")).toBe("true"));
    expect(answer.hasAttribute("disabled")).toBe(false);
    expect(answer).toHaveFocus();
    await user.click(answer);
    expect(answer).toHaveFocus();
    expect(calls).toBe(1);
    release(answered(input, ["Ship"]));
    await view.findByRole("img", { name: "Selected" });
    expect(view.getByTestId("row")).toHaveFocus();
  } finally {
    view.unmount();
  }
});

// Outside `NoTooltips` a write of the form holds every send of it, not only the one pressed:
// while Ask back's question is out Answer is held, and while the answer is out the menu's Ask
// back is, each `aria-disabled` with its label kept, never `disabled`, and a press of it sends
// nothing. An ask with no options holds both sends at once: Ask back in its menu, and Answer.
test("while one of the card's writes is out, its other sends are held and send nothing", async () => {
  const user = userEvent.setup();
  const input = ask();
  const answers: AnswerAskInput[] = [];
  const questions: string[] = [];
  const answerOut = Promise.withResolvers<Ask>();
  const questionOut = Promise.withResolvers<Comment>();
  answerAskAnswers().mockImplementation((_id, submission) => {
    answers.push(submission);
    return answerOut.promise;
  });
  answerIssueComments().mockImplementation((_issueKey, body) => {
    questions.push(body.body ?? "");
    return questionOut.promise;
  });
  const { view } = renderCard(<AskCard ask={input} getAskThread={emptyThread(input)} />);

  try {
    const field = view.getByLabelText("Your answer");
    await user.click(field);
    await user.paste("Which release?");
    await chooseAskBack(user, view);
    await waitFor(() => expect(questions).toEqual(["Which release?"]));
    const answer = view.getByRole("button", { name: "Answer" });
    expect(answer.getAttribute("aria-disabled")).toBe("true");
    expect(answer.hasAttribute("disabled")).toBe(false);
    await user.click(answer);
    expect(answers).toEqual([]);
    questionOut.resolve(reply({ body: "Which release?" }));
    await waitFor(() => expect(field).toHaveProperty("value", ""));

    await user.click(field);
    await user.paste("Ship it on Friday.");
    await user.click(view.getByRole("button", { name: "Answer" }));
    await waitFor(() => expect(answers).toHaveLength(1));
    await user.click(view.getByRole("button", { name: "More actions" }));
    const askBack = await view.findByRole("menuitem", { name: "Ask back" });
    expect(askBack.getAttribute("aria-disabled")).toBe("true");
    await user.click(askBack);
    await user.keyboard("{Escape}");
    expect(questions).toEqual(["Which release?"]);
    answerOut.resolve(answered(input, [], "Ship it on Friday."));
    await view.findByText(/Answered by/);
  } finally {
    view.unmount();
  }
});

// The Answer a compact card draws under its box, which stands in place,
// is held by the picture that box is still taking: the upload is the ask's form's own, so a pick
// made while the picture is out cannot leave that send ungated, and the card draws exactly one
// Answer. The picture's link, once it lands, is words Answer sends, and Answer carries it.
test("the compact card's Answer waits for a picture its box is still taking, with exactly one Answer", async () => {
  const user = userEvent.setup();
  const submitted: AnswerAskInput[] = [];
  const { promise: landed, resolve: land } = Promise.withResolvers<void>();
  const uploadArtifact = spyOn(api, "uploadArtifact").mockImplementation(async () => {
    await landed;
    return { artifact: { name: "shot.png", slug: "shot-png" }, version: { number: 1 } } as never;
  });
  const input = ask({ options: [{ label: "Ship" }, { label: "Hold" }] });
  answerAskAnswers().mockImplementation(async (_id, submission) => {
    submitted.push(submission);
    return answered(input, submission.selected, submission.text ?? null);
  });
  const { view } = renderCard(
    <AskCard ask={input} getAskThread={emptyThread(input)} variant="compact" />
  );

  try {
    const card = view.getByTestId("ask-ask-1");
    const note = await within(card).findByLabelText("Ask a question back");
    // user-event's paste carries text, never the file this row uploads.
    fireEvent.paste(note, { clipboardData: { files: [png("shot.png")] } });
    await within(card).findByText("Uploading file…");

    // The box stands in place through the pick.
    await user.click(within(card).getByRole("radio", { name: "Ship" }));
    expect(within(card).getByLabelText("Your answer")).toBe(note);
    expect(within(card).getAllByRole("button", { name: "Answer" })).toHaveLength(1);
    const answer = within(card).getByRole("button", { name: "Answer" });
    // Held by `RefusableButton`'s `busy`: `aria-disabled`, and a press of it does nothing.
    expect(answer.getAttribute("aria-disabled")).toBe("true");
    // What holds it is on screen, under the box it was pasted into.
    expect(within(card).getByText("Uploading file…")).toBeTruthy();
    await user.click(answer);
    await Bun.sleep(20);
    expect(submitted).toEqual([]);

    land();
    const shown = (await within(card).findByLabelText("Your answer")) as HTMLTextAreaElement;
    expect(shown.value).toBe("![shot.png](dispatch://CORE-1/artifact/shot-png@v1)");
    const send = within(card).getByRole("button", { name: "Answer" });
    await waitFor(() => expect(send).not.toHaveAttribute("aria-disabled"));
    await user.click(send);
    await waitFor(() =>
      expect(submitted).toEqual([
        {
          expected_edited_at: null,
          selected: ["Ship"],
          text: "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)",
        },
      ])
    );
  } finally {
    view.unmount();
    uploadArtifact.mockRestore();
  }
});
