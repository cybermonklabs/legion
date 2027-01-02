import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { Ask, AskRead, DispatchEvent, InboxRow } from "@legion/contracts";
import { DISPATCH_EVENT_BODY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: one row needs a write that passes maxLength.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { pressArms } from "../../__tests__/armed-press";
import { backdropOf } from "../../__tests__/dialog-backdrop";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { heldNotDisabled, pressHeld, tabComesBackTo } from "../../__tests__/held-press";
import { answerAskDeclines } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, type DeclineAskInput, NetworkError } from "../../api/client";
import { inboxQuery } from "../../api/queries";
import { DispatchQueryClient, hearLiveEvent } from "../../api/query-client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { SEND_DEADLINE_MS } from "../../lib/send-deadline";
import { ASK_DECLINE_WORDS } from "../ask-body/ask-body-words";
import { DeclineControl } from "../ask-body/DeclineControl";
import { NoTooltips } from "../issue-page/NoTooltips";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { AskCard } from "./AskCard";
import { issueAsk } from "./inbox-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let whoAmI: Mock<typeof api.whoAmI>;
let getReferences: Mock<typeof api.getReferences>;
let getIssueSubscribers: Mock<typeof api.getIssueSubscribers>;

beforeEach(() => {
  whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "ask-1", kind: "ask" }),
  });
  getIssueSubscribers = spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
});

afterEach(() => {
  whoAmI.mockRestore();
  getReferences.mockRestore();
  getIssueSubscribers.mockRestore();
});

function openAsk(overrides: Partial<Ask> = {}): Ask {
  return {
    anchor: null,
    answer: null,
    artifact_id: null,
    asked_of: null,
    asked_of_at: null,
    asked_of_by: null,
    author: { id: "session-1", kind: "session" },
    block_id: null,
    created_at: "2026-10-08T00:00:00Z",
    edited_at: null,
    id: "ask-1",
    issue_key: "CORE-1",
    kind: "question",
    multiple: false,
    opened_event_id: 1,
    options: [{ label: "Ship" }, { label: "Hold" }],
    question: "Which release path?",
    state: "open",
    urgency: "med",
    waiting_on: "human",
    ...overrides,
  };
}

function answeredAsk(): Ask {
  return openAsk({
    answer: {
      at: "2026-10-08T01:00:00Z",
      selected: ["Ship"],
      text: "First note",
      user: "alice",
    },
    state: "answered",
  });
}

function approvalAsk(): Ask {
  return openAsk({
    approval: {
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 12,
      version: 12,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec-md" },
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md (version 12)?",
  });
}

const DISPATCH_WORDS =
  "The person chose not to answer this question. Decide the next step without an answer. " +
  "Do not ask this question again unless the facts change. Write in your work what you assumed.";

function declinedAsk(note: string): Ask {
  return openAsk({
    resolution: {
      actor: { id: "alice", kind: "user" },
      at: "2026-10-08T03:00:00Z",
      dispatch_words: DISPATCH_WORDS,
      kind: "declined",
      reason: note,
    },
    state: "resolved",
  });
}

function thread(ask: Ask): AskRead {
  return {
    answers: ask.answer === null ? [] : [ask.answer],
    ask,
    claimant: null,
    edits: [],
    followers: [],
    replies: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
  };
}

function renderCard(
  node: ReactNode,
  queryClient: QueryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  })
) {
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>{node}</KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, view };
}

async function chooseDecline(user: UserEvent, container: HTMLElement): Promise<void> {
  await user.click(await within(container).findByRole("button", { name: "More actions" }));
  await user.click(
    await within(document.body).findByRole("menuitem", { name: "Decline to answer" })
  );
}

async function menuItems(user: UserEvent, container: HTMLElement): Promise<string[]> {
  await user.click(await within(container).findByRole("button", { name: "More actions" }));
  const items = await within(document.body).findAllByRole("menuitem");
  return items.map((item) => item.firstElementChild?.textContent ?? "");
}

async function offersDecline(user: UserEvent, container: HTMLElement): Promise<boolean> {
  if (within(container).queryByRole("button", { name: "Decline to answer" }) !== null) return true;
  const more = within(container).queryByRole("button", { name: "More actions" });
  if (more === null) return false;
  const offered = (await menuItems(user, container)).includes("Decline to answer");
  await user.click(more);
  await waitFor(() =>
    expect(within(document.body).queryByRole("menu", { name: "More actions" })).toBeNull()
  );
  return offered;
}

test("an open question offers Decline to answer in its menu, whoever holds the turn, and no button of its own", async () => {
  for (const turn of ["human", "agent"]) {
    const user = userEvent.setup();
    const ask = openAsk({ waiting_on: turn });
    const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
    const card = within(view.container);
    try {
      expect(await menuItems(user, view.container)).toContain("Decline to answer");
      expect(card.queryByRole("button", { name: "Decline to answer" })).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  }
});

test("an approval request offers no decline, which the server refuses", async () => {
  const ask = approvalAsk();
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  const card = within(view.container);
  try {
    await card.findByRole("radio", { name: "Approve" });
    const user = userEvent.setup();
    expect(await menuItems(user, view.container)).not.toContain("Decline to answer");
  } finally {
    view.unmount();
  }
});

test("an answered ask offers no decline", async () => {
  const user = userEvent.setup();
  const ask = answeredAsk();
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  const card = within(view.container);
  try {
    await waitFor(() => expect(card.getByText(/Answered by/)).toBeTruthy());
    expect(await offersDecline(user, view.container)).toBe(false);
  } finally {
    view.unmount();
  }
});

test("a declined ask shows Declined and the person's note, and offers no decline", async () => {
  const user = userEvent.setup();
  const note = "Ask the release owner instead.";
  const ask = declinedAsk(note);
  const { view } = renderCard(<AskCard ask={ask} initialThread={thread(ask)} />);
  const card = within(view.container);
  try {
    const record = await card.findByTestId("ask-ask-1");
    expect(within(record).getByTestId("ask-resolution-badge").textContent).toBe("Declined");
    expect(record.textContent).toContain("alice declined to answer");
    await waitFor(() => expect(record.textContent).toContain(note));
    expect(record.textContent).not.toContain("The person chose not to answer");
    expect(await offersDecline(user, view.container)).toBe(false);
  } finally {
    view.unmount();
  }
});

test("a decline sends the person's note and closes the question", async () => {
  const user = userEvent.setup();
  const open = openAsk();
  const note = "The release owner decides this one.";
  const declined = declinedAsk(note);
  const sent: DeclineAskInput[] = [];
  answerAskDeclines().mockImplementation(async (_id, input) => {
    sent.push(input);
    return declined;
  });
  const { view } = renderCard(
    <AskCard ask={open} getAskThread={async () => thread(declined)} initialThread={thread(open)} />
  );
  const card = within(view.container);
  try {
    await chooseDecline(user, view.container);
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    await user.click(within(dialog).getByLabelText("Note (optional)"));
    await user.paste(note);
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));

    await waitFor(() => expect(sent).toEqual([{ note }]));
    const record = await card.findByTestId("ask-ask-1");
    expect(within(record).getByTestId("ask-resolution-badge").textContent).toBe("Declined");
    await waitFor(() => expect(record.textContent).toContain(note));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test.each([
  ["Decline keeps the focus while the decline runs", "button", "Decline to answer", "{Enter}"],
  [
    "a modified Enter in the note box keeps the focus in the box while the decline runs",
    "textbox",
    "Note (optional)",
    "{Meta>}{Enter}{/Meta}",
  ],
] as const)("%s", async (_title, role, name, press) => {
  const user = userEvent.setup();
  const open = openAsk();
  const note = "The release owner decides this one.";
  const declined = declinedAsk(note);
  const answer = Promise.withResolvers<Ask>();
  const sent: DeclineAskInput[] = [];
  answerAskDeclines().mockImplementation((_id, input) => {
    sent.push(input);
    return answer.promise;
  });
  const { view, queryClient } = renderCard(
    <AskCard ask={open} getAskThread={async () => thread(declined)} initialThread={thread(open)} />
  );
  try {
    await chooseDecline(user, view.container);
    const dialog = within(screen.getByRole("dialog", { name: "Decline to answer" }));
    await user.click(dialog.getByRole("textbox", { name: "Note (optional)" }));
    await user.paste(note);
    await pressHeld(user, dialog.getByRole(role, { name }), {
      name,
      press,
      sent: () => sent.length,
    });
    expect(dialog.getByRole("button", { name: "Declining…" })).toBeInTheDocument();
  } finally {
    await act(async () => answer.resolve(declined));
    view.unmount();
    queryClient.clear();
  }
});

test("a decline sends its note trimmed, even one that opens with indented code", async () => {
  const user = userEvent.setup();
  const open = openAsk();
  const declined = declinedAsk("code\n1) b");
  const sent: DeclineAskInput[] = [];
  answerAskDeclines().mockImplementation(async (_id, input) => {
    sent.push(input);
    return declined;
  });
  const { view } = renderCard(
    <AskCard ask={open} getAskThread={async () => thread(declined)} initialThread={thread(open)} />
  );
  try {
    await chooseDecline(user, view.container);
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    await user.click(within(dialog).getByLabelText("Note (optional)"));
    await user.paste("\n    code\n1) b  \n");
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));

    await waitFor(() => expect(sent).toEqual([{ note: "code\n1) b" }]));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  } finally {
    view.unmount();
  }
});

test("the decline dialog counts what is left to write, and sends no note when empty", async () => {
  const user = userEvent.setup();
  const open = openAsk();
  const declined = declinedAsk("");
  const sent: DeclineAskInput[] = [];
  answerAskDeclines().mockImplementation(async (_id, input) => {
    sent.push(input);
    return declined;
  });
  const { view } = renderCard(
    <AskCard ask={open} getAskThread={async () => thread(declined)} initialThread={thread(open)} />
  );
  const card = within(view.container);
  try {
    await chooseDecline(user, view.container);
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    const field = within(dialog).getByLabelText("Note (optional)");
    expect(field).toHaveAttribute("maxlength", String(DISPATCH_EVENT_BODY_MAX));
    expect(within(dialog).getByText(`${DISPATCH_EVENT_BODY_MAX} characters left`)).toBeTruthy();

    await user.click(field);
    await user.paste("Four");
    expect(within(dialog).getByText(`${DISPATCH_EVENT_BODY_MAX - 4} characters left`)).toBeTruthy();

    await user.clear(field);
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));

    await waitFor(() => expect(sent).toEqual([{}]));
    const record = await card.findByTestId("ask-ask-1");
    expect(record.textContent).toContain("alice declined to answer");
    expect(record.textContent).not.toContain("declined to answer -");
  } finally {
    view.unmount();
  }
});

test("a note past the bound sends by neither the button nor Ctrl+Enter", async () => {
  const user = userEvent.setup();
  const open = openAsk();
  const sent: DeclineAskInput[] = [];
  answerAskDeclines().mockImplementation(async (_id, input) => {
    sent.push(input);
    return declinedAsk("");
  });
  const { view } = renderCard(
    <AskCard
      ask={open}
      getAskThread={async () => thread(declinedAsk(""))}
      initialThread={thread(open)}
    />
  );
  try {
    await chooseDecline(user, view.container);
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    const field = within(dialog).getByLabelText("Note (optional)") as HTMLTextAreaElement;
    // user-event honours as a browser does, so there is no user-event form for this one.
    fireEvent.change(field, { target: { value: "x".repeat(DISPATCH_EVENT_BODY_MAX + 5) } });
    expect(within(dialog).getByText("-5 characters left")).toBeTruthy();

    const decline = within(dialog).getByRole("button", { name: "Decline to answer" });
    const reason = "The note is too long. It can hold at most 32,000 characters.";
    expect(decline).toBeEnabled();
    expect(decline).toHaveAttribute("aria-disabled", "true");
    expect(decline).toHaveAttribute("title", reason);
    expect(decline).toHaveAccessibleDescription(reason);
    await user.click(decline);
    expect(decline).toHaveFocus();
    expect(await tabComesBackTo(user, decline)).toBe(false);
    await user.click(field);
    await user.keyboard("{Control>}{Enter}{/Control}");
    await user.keyboard("{Meta>}{Enter}{/Meta}");

    // `sent` before it.
    fireEvent.change(field, { target: { value: "short" } });
    expect(within(dialog).getByText(`${DISPATCH_EVENT_BODY_MAX - 5} characters left`)).toBeTruthy();
    expect(await tabComesBackTo(user, decline)).toBe(true);
    await user.click(field);
    await user.keyboard("{Control>}{Enter}{/Control}");

    await waitFor(() => expect(sent).toEqual([{ note: "short" }]));
  } finally {
    view.unmount();
  }
});

test("a decline out keeps its dialog through Escape and the backdrop, and shows the refusal", async () => {
  const user = userEvent.setup();
  const open = openAsk();
  const out = Promise.withResolvers<Ask>();
  answerAskDeclines().mockImplementation(() => out.promise);
  const { view } = renderCard(
    <AskCard ask={open} getAskThread={async () => thread(open)} initialThread={thread(open)} />
  );
  try {
    await chooseDecline(user, view.container);
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
    await waitFor(() => expect(within(dialog).getByRole("button", { name: "Declining…" })));

    await user.keyboard("{Escape}");
    expect(screen.getByRole("dialog", { name: "Decline to answer" })).toBeTruthy();
    await user.click(backdropOf(dialog));
    expect(screen.getByRole("dialog", { name: "Decline to answer" })).toBeTruthy();

    out.reject(
      new ApiError(409, { code: "ASK_NOT_DECLINABLE", error: "This question is already closed." })
    );
    expect((await within(dialog).findByRole("alert")).textContent).toBe(
      "This question is already closed."
    );
    expect(screen.getByRole("dialog", { name: "Decline to answer" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("Decline to answer keeps the focus inside its dialog while the decline is out, and a press then sends nothing", async () => {
  const user = userEvent.setup();
  const open = openAsk();
  const out = Promise.withResolvers<Ask>();
  const sent: DeclineAskInput[] = [];
  answerAskDeclines().mockImplementation((_id, input) => {
    sent.push(input);
    return out.promise;
  });
  const { view } = renderCard(
    <AskCard ask={open} getAskThread={async () => thread(open)} initialThread={thread(open)} />
  );
  try {
    await chooseDecline(user, view.container);
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    const note = within(dialog).getByLabelText("Note (optional)") as HTMLTextAreaElement;
    await user.click(note);
    await user.paste("Not ours to decide.");
    const decline = within(dialog).getByRole("button", {
      name: "Decline to answer",
    }) as HTMLButtonElement;
    const armed = await pressArms(() =>
      pressHeld(user, decline, { name: "Decline to answer", sent: () => sent.length })
    );
    expect(armed).toBe(true);
    expect(sent).toEqual([{ note: "Not ours to decide." }]);
    expect(decline).toHaveAttribute("aria-busy", "true");
    const cancel = within(dialog).getByRole("button", { name: "Cancel" }) as HTMLButtonElement;
    expect(cancel).toHaveAttribute("aria-busy", "true");
    expect(heldNotDisabled(note, "the note")).toBe(true);
    expect(heldNotDisabled(cancel, "Cancel")).toBe(true);

    const where = () => {
      const active = document.activeElement;
      if (active === note) return "the note";
      if (active === decline) return "Decline to answer";
      if (active === cancel) return "Cancel";
      return `${active?.tagName ?? "nothing"}, outside the dialog`;
    };
    await user.tab();
    expect(where()).toBe("the note");
    await user.tab({ shift: true });
    expect(where()).toBe("Decline to answer");
    await user.tab({ shift: true });
    expect(where()).toBe("Cancel");
    expect(screen.getByRole("dialog", { name: "Decline to answer" })).toBe(dialog);
  } finally {
    view.unmount();
  }
});

test("on the new issue page Decline says why it is refused past the bound to a screen reader alone, and holds with Cancel while the decline is out", async () => {
  const user = userEvent.setup();
  const out = Promise.withResolvers<Ask>();
  const sent: DeclineAskInput[] = [];
  answerAskDeclines().mockImplementation((_id, input) => {
    sent.push(input);
    return out.promise;
  });
  const closed: boolean[] = [];
  const { view } = renderCard(
    <NoTooltips>
      <DeclineControl
        ask={openAsk()}
        onOpenChange={(open) => closed.push(open)}
        open
        palette="page"
      />
    </NoTooltips>
  );
  try {
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    const field = within(dialog).getByLabelText("Note (optional)") as HTMLTextAreaElement;
    const decline = within(dialog).getByRole("button", {
      name: "Decline to answer",
    }) as HTMLButtonElement;
    const cancel = within(dialog).getByRole("button", { name: "Cancel" }) as HTMLButtonElement;
    fireEvent.change(field, { target: { value: "x".repeat(DISPATCH_EVENT_BODY_MAX + 1) } });
    expect(dialog).toHaveAttribute("data-palette", "page");
    expect(decline).toBeEnabled();
    expect(decline).toHaveAttribute("aria-disabled", "true");
    expect(decline).toHaveAccessibleDescription(
      "The note is too long. It can hold at most 32,000 characters."
    );
    expect(decline).not.toHaveAttribute("title");

    fireEvent.change(field, { target: { value: "short" } });
    await pressHeld(user, decline, { name: "Decline to answer", sent: () => sent.length });
    expect(sent).toEqual([{ note: "short" }]);
    expect(heldNotDisabled(cancel, "Cancel")).toBe(true);
    await user.click(cancel);
    expect(closed).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a read of the thread asked before a decline answered does not put back the open question", async () => {
  const user = userEvent.setup();
  const open = openAsk();
  const declined = declinedAsk("");
  const reads: ReturnType<typeof Promise.withResolvers<AskRead>>[] = [];
  const getAskThread = () => {
    const read = Promise.withResolvers<AskRead>();
    reads.push(read);
    return read.promise;
  };
  answerAskDeclines().mockResolvedValue(declined);
  const { queryClient, view } = renderCard(
    <AskCard ask={open} getAskThread={getAskThread} initialThread={thread(open)} />,
    new DispatchQueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    })
  );
  const card = within(view.container);
  const badge = () => card.queryByTestId("ask-resolution-badge")?.textContent;
  try {
    await card.findByRole("button", { name: "More actions" });
    let asked = Promise.resolve();
    await act(async () => {
      asked = queryClient.refetchQueries({ queryKey: ["ask-thread", open.id] });
    });
    expect(reads).toHaveLength(1);

    await chooseDecline(user, view.container);
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
    await waitFor(() => expect(badge()).toBe("Declined"));

    await act(async () => {
      reads[0]?.resolve(thread(open));
    });
    await waitFor(() => expect(reads).toHaveLength(2));
    expect(badge()).toBe("Declined");
    expect(await offersDecline(user, view.container)).toBe(false);

    await act(async () => {
      reads[1]?.resolve(thread(declined));
      await asked;
    });
    await waitFor(() => expect(reads).toHaveLength(3));
    await act(async () => {
      reads[2]?.resolve(thread(declined));
    });
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(badge()).toBe("Declined");
    expect(await offersDecline(user, view.container)).toBe(false);
  } finally {
    view.unmount();
  }
});

function InboxRows(): ReactNode {
  const rows = useQuery(inboxQuery()).data;
  return <output data-testid="inbox-rows">{rows?.map((row) => row.id).join(" ")}</output>;
}

test("an Inbox read asked while a decline is out waits for its answer, and brings no row back", async () => {
  const user = userEvent.setup();
  const open = openAsk();
  const declined = declinedAsk("");
  const out = Promise.withResolvers<Ask>();
  const other = issueAsk({ id: "ask-2" });
  let served: InboxRow[] = [issueAsk({ id: open.id }), other];
  const after = [other, issueAsk({ id: "ask-3" })];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  answerAskDeclines().mockImplementation(() => out.promise);
  const { view } = renderCard(
    <>
      <InboxRows />
      <AskCard
        ask={open}
        getAskThread={async () => thread(declined)}
        initialThread={thread(open)}
      />
    </>,
    queryClient
  );
  const card = within(view.container);
  const listed = () => card.getByTestId("inbox-rows").textContent;
  try {
    await waitFor(() => expect(listed()).toBe("ask-1 ask-2"));
    expect(getInbox).toHaveBeenCalledTimes(1);
    await chooseDecline(user, view.container);
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
    await waitFor(() => expect(listed()).toBe("ask-2"));

    await act(async () => {
      void queryClient.invalidateQueries({ queryKey: inboxQuery().queryKey });
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(queryClient.getQueryState(inboxQuery().queryKey)?.fetchStatus).toBe("fetching");
    expect(listed()).toBe("ask-2");

    served = after;
    await act(async () => {
      out.resolve(declined);
    });
    await waitFor(() => expect(listed()).toBe("ask-2 ask-3"));
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(listed()).toBe("ask-2 ask-3");
  } finally {
    view.unmount();
    getInbox.mockRestore();
  }
});

function askEvent(type: "ask.asked_of" | "ask.resolved", id: string): DispatchEvent {
  return {
    actor: { id: "alice", kind: "user" },
    created_at: "2026-10-08T03:00:00Z",
    id: 1,
    issue_key: "CORE-1",
    notify: false,
    payload: { id },
    seq: 1,
    type,
  } as DispatchEvent;
}

test("an Inbox read held behind a decline goes on the decline's own event, and shows a question asked meanwhile before its answer", async () => {
  const user = userEvent.setup();
  const open = openAsk();
  const declined = declinedAsk("");
  const out = Promise.withResolvers<Ask>();
  const other = issueAsk({ id: "ask-2" });
  let served: InboxRow[] = [issueAsk({ id: open.id }), other];
  const getInbox = spyOn(api, "getInbox").mockImplementation(async () => served);
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  answerAskDeclines().mockImplementation(() => out.promise);
  const { view } = renderCard(
    <>
      <InboxRows />
      <AskCard
        ask={open}
        getAskThread={async () => thread(declined)}
        initialThread={thread(open)}
      />
    </>,
    queryClient
  );
  const card = within(view.container);
  const listed = () => card.getByTestId("inbox-rows").textContent;
  const readInboxAgain = () => {
    void queryClient.invalidateQueries({ queryKey: inboxQuery().queryKey });
  };
  try {
    await waitFor(() => expect(listed()).toBe("ask-1 ask-2"));
    await chooseDecline(user, view.container);
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
    await waitFor(() => expect(listed()).toBe("ask-2"));

    await act(async () => {
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);

    await act(async () => {
      hearLiveEvent(queryClient, askEvent("ask.resolved", "ask-4"), "alice");
      hearLiveEvent(queryClient, askEvent("ask.asked_of", open.id), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox).toHaveBeenCalledTimes(1);
    expect(listed()).toBe("ask-2");

    served = [other, issueAsk({ id: "ask-3" })];
    await act(async () => {
      hearLiveEvent(queryClient, askEvent("ask.resolved", open.id), "alice");
      readInboxAgain();
      await settle();
    });
    expect(getInbox.mock.calls.length).toBeGreaterThan(1);
    await waitFor(() => expect(listed()).toBe("ask-2 ask-3"));
    expect(screen.getByRole("dialog", { name: "Decline to answer" })).toBeInTheDocument();

    await act(async () => {
      out.resolve(declined);
    });
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(listed()).toBe("ask-2 ask-3");
  } finally {
    view.unmount();
    getInbox.mockRestore();
  }
});

test("a decline on its way past its deadline offers Stop trying in its dialog, and once stopped says it may have been made and lets the reader out", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const open = openAsk();
  answerAskDeclines().mockRejectedValue(
    new NetworkError("/api/v1/asks/ask-1/decline", new TypeError("Failed"))
  );
  const { queryClient, view } = renderCard(
    <AskCard ask={open} getAskThread={async () => thread(open)} initialThread={thread(open)} />
  );
  try {
    await waitFor(() => expect(queryClient.getQueryState(["whoami"])?.status).toBe("success"));
    await chooseDecline(user, view.container);
    const dialog = screen.getByRole("dialog", { name: "Decline to answer" });
    await user.click(within(dialog).getByRole("button", { name: "Decline to answer" }));
    expect(within(dialog).queryByRole("button", { name: "Stop trying" })).toBeNull();
    await tick(SEND_DEADLINE_MS + 1_000);
    expect(within(dialog).getByRole("status").textContent).toBe(ASK_DECLINE_WORDS.stopped.late);
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.getByRole("dialog", { name: "Decline to answer" })).toBe(dialog);
    await user.click(within(dialog).getByRole("button", { name: "Stop trying" }));
    await tick(60_000);
    expect(within(dialog).queryByRole("status")).toBeNull();
    expect(dialog.contains(document.activeElement)).toBe(true);
    expect(within(dialog).getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("your decline", "made", {
        method: "POST",
        stopped: new SendStoppedError(),
      })
    );
    await user.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
  } finally {
    realClock();
    view.unmount();
    queryClient.clear();
  }
});
