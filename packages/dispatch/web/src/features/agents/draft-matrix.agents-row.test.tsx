import { beforeAll, expect, type Mock, spyOn, test } from "bun:test";
import { type MutationKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import {
  BODY,
  endAsAReload,
  goneIn,
  goneLead,
  HELD,
  type Held,
  inTheTab,
  keptLineNaming,
  movedNote,
  noteIn,
  planner,
  REFUSAL,
  REFUSED_NOTE,
} from "../../__tests__/draft-matrix-fixture";
import { panelOf, pickNamed } from "../../__tests__/list-picks";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerAgentStates } from "../../__tests__/send-answers";
import { sentRequest, stopSend } from "../../__tests__/stop-late-write";
import { api } from "../../api/client";
import type { IssueSummary, Message } from "../../api/types";
import { AuthGate } from "../../app";
import type { ReplyTarget } from "../conversation/composer-model";
import type { SentRequest } from "../conversation/send-request";
import { warmMarkdownRenderer } from "../refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const HOST = "Agents row";

const ROW_KEY: MutationKey = ["agent-composer", "planner-session"];

const MOVED_REPLY_NOTE = movedNote("message", "as a reply");
const MOVED_MESSAGE_NOTE = movedNote("message", "as a direct message");

const WRITTEN_AS_REPLY =
  "This message was written as a reply. Reply to that message again to send it, or discard it.";
const WRITTEN_AS_MESSAGE =
  "This message was written as a direct message. Go back to it to send it, or discard it.";
const WRITTEN_FOR_A_GONE_MESSAGE =
  "This message was written as a reply to a message that is no longer listed. Discard it to write here.";

type Note = Held | "moved reply" | "moved message" | "none";

const coreIssue: IssueSummary = {
  advances: [],
  advances_revision: 0,
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  key: "CORE-1",
  labels: [],
  last_seq: 0,
  open_asks: 0,
  progress: { tasks: null, children: null },
  parent: null,
  blocked_by: [],
  needs: [],
  primary_artifact_id: "artifact-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  rank: "U",
  route: null,
  repo: null,
  resolved_repo: null,
  due_date: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "todo",
  title: "Core work",
  updated_at: "2026-09-14T00:00:00Z",
  closed_at: null,
  created_by: null,
  created_at: "2026-09-14T00:00:00Z",
};

function message(id: string, body: string, createdAt: string, author: string): Message {
  return {
    author: { id: author, kind: "user" },
    body,
    broadcast_id: null,
    created_at: createdAt,
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: "session:planner-session",
  };
}

const messageA = message("message-1", "Status A?", "2026-09-14T00:00:00Z", "alice");
const messageB = message("message-2", "Status B?", "2026-09-14T00:05:00Z", "bob");

const replyToA: ReplyTarget = {
  actor: { id: "alice", kind: "user" },
  excerpt: messageA.body,
  id: messageA.id,
  parentKind: "message",
  thread: { delivery: "aside", target: "session:planner-session" },
};

function request(replyTo: ReplyTarget | null): SentRequest {
  return sentRequest(BODY, replyTo, {
    owner: { kind: "session", sessionId: "planner-session" },
    plainDelivery: "aside",
  });
}

interface Page {
  readonly createAgentMessage: Mock<typeof api.createAgentMessage>;
  readonly dropMessageA: () => Promise<void>;
  readonly mount: () => void;
  readonly queryClient: QueryClient;
  readonly reload: () => void;
  readonly restore: () => void;
  readonly unmount: () => void;
  readonly user: UserEvent;
}

async function openAgents(): Promise<Page> {
  const user = userEvent.setup();
  const newClient = () => new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let queryClient = newClient();
  const messages = spyOn(api, "listAgentMessages").mockResolvedValue([
    { message: messageB, replies: [] },
    { message: messageA, replies: [] },
  ]);
  const reads = [
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "listAgents").mockResolvedValue([planner]),
    spyOn(api, "listAgentPods").mockResolvedValue([]),
    messages,
    spyOn(api, "listIssues").mockResolvedValue([coreIssue]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({}),
  ];
  answerAgentStates().mockImplementation(async () => ({ unread_replies: 0 }));
  const createAgentMessage = spyOn(api, "createAgentMessage").mockRejectedValue(REFUSAL);
  const createComment = spyOn(api, "createComment").mockRejectedValue(REFUSAL);
  let unmount = () => {};
  const mount = () => {
    const view = render(
      <MemoryRouter initialEntries={["/agents"]}>
        <QueryClientProvider client={queryClient}>
          <AuthGate />
        </QueryClientProvider>
      </MemoryRouter>
    );
    unmount = () => view.unmount();
  };
  mount();
  await openRow(user);
  return {
    createAgentMessage,
    dropMessageA: async () => {
      messages.mockResolvedValue([{ message: messageB, replies: [] }]);
      await act(() =>
        queryClient.invalidateQueries({ queryKey: ["agents", "planner-session", "messages"] })
      );
      await waitFor(() =>
        expect(row().querySelector('[data-turn="message:message-1"]')).toBe(null)
      );
    },
    mount,
    get queryClient() {
      return queryClient;
    },
    reload: () => {
      endAsAReload(unmount);
      unmount = () => {};
      queryClient = newClient();
      mount();
    },
    restore: () => {
      unmount();
      createAgentMessage.mockRestore();
      createComment.mockRestore();
      for (const read of reads) read.mockRestore();
    },
    unmount: () => unmount(),
    user,
  };
}

async function stopHere(page: Page, sent: SentRequest): Promise<void> {
  await stopSend(page.queryClient, ROW_KEY, sent, [page.createAgentMessage]);
  page.createAgentMessage.mockRejectedValue(REFUSAL);
  await waitFor(() => expect(note()).toBe("stopped"));
}

function row(): HTMLElement {
  const region = screen.getByRole("region", { name: "Agents" });
  const found = within(region).getByRole("heading", { name: "Planner" }).closest("article");
  if (found === null) throw new Error("Planner's row missing");
  return found;
}

async function openRow(user: UserEvent): Promise<void> {
  const region = await screen.findByRole("region", { name: "Agents" });
  await within(region).findByRole("heading", { name: "Planner" });
  await user.click(within(row()).getByRole("button", { name: "Planner" }));
  await user.click(await within(row()).findByRole("button", { name: "Show 1 older" }));
  await waitFor(() =>
    expect(row().querySelector('[data-turn="message:message-1"]')).not.toBe(null)
  );
}

const composer = () => within(row()).getByRole("form", { name: "Comment composer" });
const field = () =>
  within(composer()).getByRole<HTMLTextAreaElement>("textbox", { name: "Comment" });

async function reply(user: UserEvent, id: string): Promise<void> {
  const turn = row().querySelector<HTMLElement>(`[data-turn="message:${id}"]`);
  if (turn === null) throw new Error(`expected ${id}'s turn`);
  await user.click(within(turn).getAllByRole("button", { name: "Reply" })[0] as HTMLElement);
}

async function write(user: UserEvent, body: string): Promise<void> {
  await user.click(field());
  await user.keyboard("{Control>}a{/Control}");
  await user.paste(body);
}

async function sendRefused(user: UserEvent): Promise<void> {
  await user.click(within(composer()).getByRole("button", { name: "Send" }));
  await within(composer()).findByText(REFUSED_NOTE);
}

function quoted(): "A" | "B" | "none" {
  const shown = within(composer());
  if (shown.queryByText(/Status A\?/) !== null) return "A";
  return shown.queryByText(/Status B\?/) === null ? "none" : "B";
}

function note(): Note {
  const held = noteIn(composer());
  if (held !== "none") return held;
  const shown = within(composer());
  if (shown.queryByText(MOVED_REPLY_NOTE) !== null) return "moved reply";
  return shown.queryByText(MOVED_MESSAGE_NOTE) === null ? "none" : "moved message";
}

function retryOffered(): boolean {
  return within(composer()).queryByRole("button", { name: "Retry" }) !== null;
}

async function holdAtReplyA(page: Page, held: Held): Promise<void> {
  await reply(page.user, messageA.id);
  if (held === "stopped") {
    await stopHere(page, request(replyToA));
    return;
  }
  await write(page.user, BODY);
  if (held === "refused") await sendRefused(page.user);
}

async function holdAtSession(page: Page, held: Held): Promise<void> {
  if (held === "stopped") {
    await stopHere(page, request(null));
    return;
  }
  await write(page.user, BODY);
  if (held === "refused") await sendRefused(page.user);
}

test(`${HOST} · Reply on another message, then back · typed`, async () => {
  const page = await openAgents();
  try {
    await holdAtReplyA(page, "typed");
    await reply(page.user, messageB.id);
    const away = { kept: keptLineNaming("alice", messageA.body), quoted: quoted() };
    await reply(page.user, messageA.id);
    expect({ away, back: { quoted: quoted(), text: field().value } }).toEqual({
      away: { kept: true, quoted: "B" },
      back: { quoted: "A", text: BODY },
    });
  } finally {
    page.restore();
  }
});

for (const held of ["refused", "stopped"] as const) {
  test(`${HOST} · Reply on another message, then back · ${held}`, async () => {
    const page = await openAgents();
    try {
      await holdAtReplyA(page, held);
      await reply(page.user, messageB.id);
      const away = {
        elsewhere: within(composer()).queryByText(WRITTEN_AS_REPLY) !== null,
        quoted: quoted(),
        retry: retryOffered(),
        text: field().value,
      };
      await reply(page.user, messageA.id);
      const back = { note: note(), quoted: quoted(), retry: retryOffered(), text: field().value };
      expect({ away, back }).toEqual({
        away: { elsewhere: true, quoted: "B", retry: false, text: BODY },
        back: { note: held, quoted: "A", retry: true, text: BODY },
      });
    } finally {
      page.restore();
    }
  });
}

for (const held of ["refused", "stopped"] as const) {
  test(`${HOST} · host moves it over a refusal (elsewhere), then back · ${held}`, async () => {
    const page = await openAgents();
    try {
      await holdAtSession(page, held);
      await reply(page.user, messageB.id);
      const away = {
        elsewhere: within(composer()).queryByText(WRITTEN_AS_MESSAGE) !== null,
        quoted: quoted(),
        retry: retryOffered(),
        text: field().value,
      };
      await page.user.click(within(composer()).getByRole("button", { name: "Cancel reply" }));
      const back = { note: note(), quoted: quoted(), retry: retryOffered(), text: field().value };
      expect({ away, back }).toEqual({
        away: { elsewhere: true, quoted: "B", retry: false, text: BODY },
        back: { note: held, quoted: "none", retry: true, text: BODY },
      });
    } finally {
      page.restore();
    }
  });
}

test(`${HOST} · typed while a refusal is held elsewhere, then the composer unmounts · refused`, async () => {
  const page = await openAgents();
  const typed = "Reply meant for Status B";
  try {
    await holdAtSession(page, "refused");
    await reply(page.user, messageB.id);
    await write(page.user, typed);
    page.unmount();
    page.mount();
    await openRow(page.user);
    await reply(page.user, messageB.id);
    const back = screen
      .getAllByRole<HTMLTextAreaElement>("textbox")
      .some((box) => box.value.includes(typed));
    expect({ back, refusal: note() }).toEqual({ back: true, refusal: "refused" });
  } finally {
    page.restore();
  }
});

for (const held of HELD) {
  test(`${HOST} · row collapsed by the host, then opened · ${held}`, async () => {
    const page = await openAgents();
    try {
      await holdAtSession(page, held);
      await page.user.click(within(row()).getByRole("button", { name: "Planner" }));
      const folded = within(row()).queryAllByRole("textbox", { name: "Comment" }).length;
      await page.user.click(within(row()).getByRole("button", { name: "Planner" }));
      expect({ back: { note: note(), text: field().value }, folded }).toEqual({
        back: { note: held === "typed" ? "none" : held, text: BODY },
        folded: 0,
      });
    } finally {
      page.restore();
    }
  });
}

async function leaveTheAgentsPageAndComeBack(user: UserEvent): Promise<void> {
  await user.click(screen.getByRole("link", { name: "Inbox" }));
  // The Agents page is left once the Inbox is on screen, which is what the reader waits for. Its
  // own region leaves the accessibility tree before that: React hides a suspended page with
  // `display: none` while the next page loads, keeping it mounted and its rows open, so a page
  // still waiting here is a page the reader never left.
  await screen.findByRole("region", { name: "Inbox" });
  await user.click(screen.getByRole("button", { name: "Open navigation" }));
  await user.click(await screen.findByRole("link", { name: /^Agents/ }));
}

for (const held of HELD) {
  test(`${HOST} · the Agents page left, then back · ${held}`, async () => {
    const page = await openAgents();
    try {
      await holdAtSession(page, held);
      await leaveTheAgentsPageAndComeBack(page.user);
      await openRow(page.user);
      expect({ note: note(), quoted: quoted(), text: field().value }).toEqual({
        note: held === "typed" ? "none" : held,
        quoted: "none",
        text: BODY,
      });
    } finally {
      page.restore();
    }
  });
}

const ownMoveOffReply: Record<Held, { note: Note; retry: boolean }> = {
  refused: { note: "refused", retry: true },
  stopped: { note: "moved reply", retry: true },
  typed: { note: "none", retry: false },
};

for (const held of HELD) {
  test(`${HOST} · Cancel reply · ${held}`, async () => {
    const page = await openAgents();
    try {
      await holdAtReplyA(page, held);
      await page.user.click(within(composer()).getByRole("button", { name: "Cancel reply" }));
      expect({
        note: note(),
        quoted: quoted(),
        retry: retryOffered(),
        text: field().value,
      }).toEqual({ ...ownMoveOffReply[held], quoted: "none", text: BODY });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · Escape over a reply · ${held}`, async () => {
    const page = await openAgents();
    try {
      await holdAtReplyA(page, held);
      await page.user.click(field());
      await page.user.keyboard("{Escape}");
      expect({
        note: note(),
        quoted: quoted(),
        retry: retryOffered(),
        text: field().value,
      }).toEqual({ ...ownMoveOffReply[held], quoted: "none", text: BODY });
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · Escape over a message, then Discard · ${held}`, async () => {
    const page = await openAgents();
    try {
      await holdAtSession(page, held);
      await page.user.click(field());
      await page.user.keyboard("{Escape}");
      const asked = {
        prompt: within(composer()).queryByText("Discard draft?") !== null,
        text: field().value,
      };
      await page.user.click(within(composer()).getByRole("button", { name: "Discard" }));
      expect({ after: { note: note(), text: field().value }, asked }).toEqual({
        after: { note: "none", text: "" },
        asked: { prompt: true, text: BODY },
      });
    } finally {
      page.restore();
    }
  });
}

const ownMoveToIssue: Record<Held, { note: Note; retry: boolean }> = {
  refused: { note: "refused", retry: true },
  stopped: { note: "moved message", retry: true },
  typed: { note: "none", retry: false },
};

for (const held of HELD) {
  test(`${HOST} · Agents pick · ${held}`, async () => {
    const page = await openAgents();
    try {
      await holdAtSession(page, held);
      const trigger = within(row()).getByRole("button", { name: pickNamed("Choose issue") });
      await page.user.click(trigger);
      const option = `${coreIssue.key} · ${coreIssue.title}`;
      await page.user.click(await within(panelOf(trigger)).findByRole("option", { name: option }));
      await waitFor(() =>
        expect(field().value).toBe(`[@Planner](dispatch://agent/planner-session) ${BODY}`)
      );
      expect({ note: note(), retry: retryOffered() }).toEqual(ownMoveToIssue[held]);
    } finally {
      page.restore();
    }
  });
}

for (const held of HELD) {
  test(`${HOST} · the page reloaded, then back · ${held}`, async () => {
    const page = await openAgents();
    try {
      await holdAtSession(page, held);
      page.reload();
      await openRow(page.user);
      expect({ note: note(), quoted: quoted(), text: field().value }).toEqual({
        note: held === "typed" ? "none" : held,
        quoted: "none",
        text: BODY,
      });
    } finally {
      page.restore();
    }
  });
}

test(`${HOST} · the message replied to leaves the list · typed`, async () => {
  const page = await openAgents();
  try {
    await holdAtReplyA(page, "typed");
    await reply(page.user, messageB.id);
    const prefill = field().value;
    await page.dropMessageA();
    expect({ ...goneIn(composer()), kept: inTheTab(BODY), quoted: quoted() }).toEqual({
      discard: true,
      kept: true,
      line: `${goneLead("message")}${BODY}`,
      pressReply: false,
      quoted: "B",
      use: false,
    });
    await page.user.click(within(composer()).getByRole("button", { name: "Discard my draft" }));
    const after = { ...goneIn(composer()), kept: inTheTab(BODY), quoted: quoted() };
    expect({ ...after, text: field().value }).toEqual({
      discard: false,
      kept: false,
      line: undefined,
      pressReply: false,
      quoted: "B",
      text: prefill,
      use: false,
    });
  } finally {
    page.restore();
  }
});

for (const held of ["refused", "stopped"] as const) {
  test(`${HOST} · the message replied to leaves the list · ${held}`, async () => {
    const page = await openAgents();
    try {
      await holdAtReplyA(page, held);
      await reply(page.user, messageB.id);
      await page.dropMessageA();
      const shown = within(composer());
      expect({
        discard: shown.queryByRole("button", { name: "Discard draft" }) !== null,
        gone: shown.queryByText(WRITTEN_FOR_A_GONE_MESSAGE) !== null,
        named: shown.queryByText(WRITTEN_AS_REPLY) !== null,
        note: note(),
        retry: retryOffered(),
        text: field().value,
      }).toEqual({ discard: true, gone: true, named: false, note: held, retry: false, text: BODY });
      await page.user.click(shown.getByRole("button", { name: "Discard draft" }));
      expect({ kept: inTheTab(BODY), note: note(), text: field().value }).toEqual({
        kept: false,
        note: "none",
        text: "",
      });
    } finally {
      page.restore();
    }
  });
}

test(`${HOST} · the message replied to leaves the list, then Cancel reply · typed`, async () => {
  const page = await openAgents();
  try {
    await holdAtReplyA(page, "typed");
    await reply(page.user, messageB.id);
    await page.dropMessageA();
    await page.user.click(within(composer()).getByRole("button", { name: "Cancel reply" }));
    expect({ ...goneIn(composer()), quoted: quoted(), text: field().value }).toEqual({
      discard: true,
      line: `${goneLead("message")}${BODY}`,
      pressReply: false,
      quoted: "none",
      text: "",
      use: true,
    });
    await page.user.click(within(composer()).getByRole("button", { name: "Use it here" }));
    const after = { ...goneIn(composer()), kept: inTheTab(BODY), quoted: quoted() };
    expect({ ...after, text: field().value }).toEqual({
      discard: false,
      kept: false,
      line: undefined,
      pressReply: false,
      quoted: "none",
      text: BODY,
      use: false,
    });
  } finally {
    page.restore();
  }
});
