import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { IssueClaim, IssueClaimHolderState, IssueDetails, Message } from "@legion/contracts";
import type { SearchResult } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { realClock } from "../../__tests__/fake-clock";
import { keptTab } from "../../__tests__/kept-sends-harness";
import { lateEndings } from "../../__tests__/late-endings";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, agentMessageRequest, api, NetworkError } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { issueQuery, whoAmIQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { messageDeliveryFields, momentOnPage } from "../agents/delivery-fixture";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { ShellSearch } from "../shell/ShellDialogs";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { writesOf } from "../writes/write-store";
import { resetWriteStorage, writeStorage } from "../writes/write-storage";
import { SEND_TO_AGENT_OPTION_ID } from "./SendToAgentOffer";
import { searchAnswer } from "./search-fixture";
import { optionId } from "./search-model";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const words = "find out why the rota is empty and write it up";
const session = "session-one";
const issueKey = "CORE-7";

function oneHit() {
  return searchAnswer([
    {
      href: `/issues/${issueKey}`,
      id: issueKey,
      kind: "issue",
      owner: { key: issueKey, kind: "issue", status: "in_progress", title: "The rota" },
      rank: 1,
      snippet: "The <mark>rota</mark> is empty.",
    },
  ]);
}

const sessionClaim: IssueClaim = {
  actor: { id: session, kind: "session", origin: { session_title: "Implementer" } },
  at: "2026-11-07T06:00:00Z",
};

function issueDetails(
  claim: IssueClaim | null,
  holderState: IssueClaimHolderState | null
): IssueDetails {
  return {
    advances: [],
    advances_revision: 0,
    artifacts: [],
    assignee: null,
    blocked_by: [],
    needs: [],
    children: [],
    claim,
    closed_at: null,
    components: { ids: [], inherited_from: null, mode: "inherit", reason: null, unknown: [] },
    created_at: "2026-11-07T05:00:00Z",
    created_by: { id: "alice", kind: "user" },
    decisions_artifact_id: "",
    design_gates: [],
    due_date: null,
    external_links: [],
    holder_state: holderState,
    key: issueKey,
    labels: [],
    last_seen: null,
    last_seq: 1,
    number: 7,
    open_asks: [],
    parent: null,
    plan_artifact_id: "",
    primary_artifact_id: "artifact-1",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    progress: { children: null, tasks: null },
    project: "CORE",
    rank: "U",
    referenced_by_count: null,
    repo: null,
    resolved_repo: null,
    route: null,
    route_holder: null,
    route_status: null,
    route_status_reason: null,
    status: "in_progress",
    takeable_at: null,
    title: "The rota",
    updated_at: "2026-11-07T06:00:00Z",
    verification_artifact_id: "",
  };
}

const ANSWER_CARD_KEY = userPreferenceStorageKey("alice", "search.answer-card");

interface Stubs {
  readonly createAgentMessage: Mock<typeof api.createAgentMessage>;
  readonly createMessage: Mock<typeof api.createMessage>;
  readonly queryClient: QueryClient;
  readonly restore: () => void;
  readonly setOpen: (open: boolean) => void;
  readonly search: Mock<typeof api.search>;
}

interface BarOptions {
  readonly answerCard?: "off" | "on";
  readonly issueCached?: boolean;
}

function openBar(
  claim: IssueClaim | null,
  holderState: IssueClaimHolderState | null,
  { answerCard, issueCached = false }: BarOptions = {}
): Stubs {
  const search = spyOn(api, "search").mockResolvedValue(oneHit());
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issueDetails(claim, holderState));
  const listAgentStates = spyOn(api, "listAgentStates").mockRejectedValue(new Error("no registry"));
  const createAgentMessage = spyOn(api, "createAgentMessage").mockResolvedValue({
    deliveries: [{ delivery: "aside", state: "sent" }],
  } as Message);
  const createMessage = spyOn(api, "createMessage").mockResolvedValue({} as Message);
  const capability = spyOn(api, "getGoingCapability").mockResolvedValue({
    answer: { configured: false, model: "" },
    can_change: false,
    model_configured: false,
  });
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  if (answerCard !== undefined) {
    window.localStorage.setItem(ANSWER_CARD_KEY, answerCard);
    queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
    queryClient.setQueryData(whoAmIQuery().queryKey, {
      event_head: "0",
      kind: "user",
      login: "alice",
    });
  }
  if (issueCached) {
    queryClient.setQueryData(issueQuery(issueKey).queryKey, issueDetails(claim, holderState));
  }
  const palette = (open: boolean) => (
    <MemoryRouter initialEntries={[`/issues/${issueKey}`]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <ShellSearch onClose={() => {}} open={open} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(palette(true));
  return {
    createAgentMessage,
    createMessage,
    queryClient,
    restore: () => {
      for (const stub of [
        search,
        getIssue,
        listAgentStates,
        createAgentMessage,
        createMessage,
        capability,
      ]) {
        stub.mockRestore();
      }
      view.unmount();
      queryClient.clear();
      if (answerCard !== undefined) window.localStorage.removeItem(ANSWER_CARD_KEY);
    },
    setOpen: (open) => view.rerender(palette(open)),
    search,
  };
}

async function typeWords(user: UserEvent): Promise<void> {
  await user.click(screen.getByRole("combobox", { name: "Search" }));
  await user.paste(words);
  await waitFor(() => expect(screen.getAllByRole("option").length).toBeGreaterThan(0));
}

function placeCaretInBlock(text: string): { readonly chip: string; readonly remove: () => void } {
  const editable = document.createElement("div");
  editable.setAttribute("contenteditable", "true");
  const block = document.createElement("p");
  block.setAttribute(BLOCK_ID_ATTRIBUTE, "b-1");
  block.textContent = text;
  editable.append(block);
  document.body.append(editable);
  editable.focus();
  const range = document.createRange();
  range.setStart(block.firstChild ?? block, 0);
  range.collapse(true);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
  return { chip: `the block “${text}”`, remove: () => editable.remove() };
}

async function pressOnBox(user: UserEvent, key: string): Promise<void> {
  await user.click(screen.getByRole("combobox", { name: "Search" }));
  await user.keyboard(`{${key}}`);
}

const offerLabel = `Send this to the agent on ${issueKey}`;

test("offers the words to the agent holding the claim, and sends nothing until the row is pressed", async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  try {
    await typeWords(user);
    await waitFor(() => expect(screen.getByText(offerLabel)).toBeDefined());
    expect(bar.createAgentMessage).not.toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test(`${offerLabel} hands the focus on at its press`, async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  const answer = Promise.withResolvers<Message>();
  bar.createAgentMessage.mockImplementation(() => answer.promise);
  const stopFixup = emulateChromiumFocusFixup();
  try {
    await typeWords(user);
    await user.click(await screen.findByRole("option", { name: offerLabel }));
    await waitFor(() => expect(bar.createAgentMessage).toHaveBeenCalledTimes(1));
    expect(screen.queryByRole("option", { name: offerLabel })).toBeNull();
    expect(document.activeElement).toBe(screen.getByRole("combobox", { name: "Search" }));
    await act(async () => {
      answer.resolve({ deliveries: [{ delivery: "aside", state: "sent" }] } as Message);
    });
    await screen.findByTestId("search-send-to-agent-said");
  } finally {
    stopFixup();
    bar.restore();
  }
});

test("approving sends one message naming the issue and the words, and the bar says it was sent", async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  try {
    await typeWords(user);
    await user.click(await waitFor(() => screen.getByText(offerLabel)));

    await waitFor(() => expect(bar.createAgentMessage).toHaveBeenCalled());
    expect(bar.createAgentMessage.mock.calls[0]?.[0]).toBe(session);
    expect(bar.createAgentMessage.mock.calls[0]?.[1]).toEqual({
      body: `${issueKey}: ${words}`,
      delivery: "aside",
    });
    await waitFor(() =>
      expect(screen.getByTestId("search-send-to-agent-said").textContent).toContain(
        `the agent on ${issueKey}`
      )
    );
    expect(screen.queryByText(offerLabel)).toBeNull();
    expect(bar.createAgentMessage).toHaveBeenCalledTimes(1);
  } finally {
    bar.restore();
  }
});

test.each([
  ["sent", "Sent to", null],
  ["queued", "Queued:", null],
  ["failed", "Could not send it", "The session no longer accepts Aside."],
] as const)(
  "a pending send shows its %s settlement when the delivery event arrives",
  async (state, text, error) => {
    const user = userEvent.setup();
    const bar = openBar(sessionClaim, "live");
    const at = new Date().toISOString();
    const pending = {
      ...messageDeliveryFields(),
      attempt: 1,
      created_at: at,
      delivery: "aside",
      envelope_id: null,
      error: null,
      message_id: "message-one",
      reply_id: null,
      session_id: "",
      state: "pending",
    } as const;
    const message: Message = {
      ...messageCorrectionFields(),
      author: { id: "alice", kind: "user" },
      body: `${issueKey}: ${words}`,
      broadcast_id: null,
      created_at: at,
      deliveries: [pending],
      id: pending.message_id,
      in_reply_to: null,
      issue_key: null,
      reply_block: null,
      target: `session:${session}`,
    };
    const getMessage = spyOn(api, "getMessageThread").mockResolvedValue({ message, replies: [] });
    bar.createAgentMessage.mockResolvedValue(message);
    try {
      await typeWords(user);
      await user.click(await screen.findByText(offerLabel));

      const outcome = await screen.findByTestId("search-send-to-agent-said");
      expect(outcome.textContent).toContain("On its way");
      expect(screen.queryByText(offerLabel)).toBeNull();
      await waitFor(() => expect(getMessage).toHaveBeenCalledWith(message.id));
      getMessage.mockResolvedValue({
        message: {
          ...message,
          deliveries: [
            {
              ...pending,
              envelope_id: state === "failed" ? null : "envelope-one",
              error,
              ...(error === null
                ? {}
                : { first_tried_at: "2026-12-27T10:02:30Z", stopped_at: "2026-12-27T10:02:42Z" }),
              session_id: session,
              state,
            },
          ],
        },
        replies: [],
      });
      act(() => {
        refreshQueries(
          bar.queryClient,
          eventRefreshTargets(
            {
              actor: message.author,
              created_at: at,
              id: 1,
              issue_key: null,
              notify: false,
              payload: {
                attempt: 1,
                delivery: "aside",
                ...(error === null ? {} : { error }),
                message_id: message.id,
                session_id: session,
                state,
                target: message.target ?? undefined,
                title: "Implementer",
              },
              seq: 0,
              type: "message.delivery",
            },
            "alice"
          )
        );
      });
      await waitFor(() =>
        expect(screen.getByTestId("search-send-to-agent-said").textContent).toContain(text)
      );
      if (error !== null) {
        expect(screen.getByRole("alert").textContent).toEndWith(
          `: ${error} Dispatch tried at ${momentOnPage("2026-12-27T10:02:30Z")} and gave up within a minute.`
        );
      }
      expect(bar.createAgentMessage).toHaveBeenCalledTimes(1);
    } finally {
      getMessage.mockRestore();
      bar.restore();
    }
  }
);

test("a send the listener queued for a session that has stopped says so, and is not offered again", async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  bar.createAgentMessage.mockResolvedValue({
    deliveries: [{ delivery: "aside", state: "queued" }],
  } as Message);
  try {
    await typeWords(user);
    await user.click(await waitFor(() => screen.getByText(offerLabel)));

    await waitFor(() =>
      expect(screen.getByTestId("search-send-to-agent-said").textContent).toMatch(
        /^Queued: .+ is stopped; it gets the message if it runs again within 72 hours$/
      )
    );
    expect(screen.queryByText(offerLabel)).toBeNull();
    expect(bar.createAgentMessage).toHaveBeenCalledTimes(1);
  } finally {
    bar.restore();
  }
});

test("the row is absent with no claim, a person's claim, a holder that stopped, or no registry", async () => {
  const user = userEvent.setup();
  const absent: [string, IssueClaim | null, IssueClaimHolderState | null][] = [
    ["no claim at all", null, null],
    [
      "a person's claim",
      { actor: { id: "alice", kind: "user" }, at: "2026-11-07T06:00:00Z" },
      null,
    ],
    ["a holder that stopped", sessionClaim, "gone"],
    ["a holder that stopped answering", sessionClaim, "unresponsive"],
    ["a registry nothing could read", sessionClaim, null],
  ];
  for (const [what, claim, holderState] of absent) {
    const bar = openBar(claim, holderState);
    try {
      await typeWords(user);
      expect(screen.queryByText(offerLabel), what).toBeNull();
    } finally {
      bar.restore();
    }
  }
});

test("Backspace widens the chip to the project, which no agent holds, so the row goes with it", async () => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  try {
    await pressOnBox(user, "Backspace");
    await typeWords(user);

    expect(screen.getByTestId("search-scope").textContent).toContain("the project CORE");
    expect(screen.queryByText(offerLabel)).toBeNull();
    expect(bar.createAgentMessage).not.toHaveBeenCalled();
  } finally {
    bar.restore();
  }
});

test("Tab narrows the chip to the block, and the message names that block before the words", async () => {
  const block = placeCaretInBlock("The sextant sights the horizon.");
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live");
  try {
    await pressOnBox(user, "Tab");
    await typeWords(user);

    expect(screen.getByTestId("search-scope").textContent).toContain(block.chip);
    await user.click(await waitFor(() => screen.getByText(offerLabel)));

    await waitFor(() => expect(bar.createAgentMessage).toHaveBeenCalled());
    expect(bar.createAgentMessage.mock.calls[0]?.[1]).toEqual({
      body: `${issueKey}, ${block.chip}: ${words}`,
      delivery: "aside",
    });
  } finally {
    bar.restore();
    block.remove();
  }
});

test.each(lateEndings)(
  "a send %s says it may have been sent, not that it could not be",
  async (_ending, { end, stopped }) => {
    const user = userEvent.setup();
    const bar = openBar(sessionClaim, "live");
    try {
      bar.createAgentMessage.mockRejectedValue(
        new NetworkError("/api/v1/agents/session-one/messages", new TypeError("Failed to fetch"))
      );
      await typeWords(user);
      const row = await waitFor(() => screen.getByText(offerLabel));
      jest.useFakeTimers();
      await userOnFakeClock().click(row);
      await end(bar.queryClient, bar.createAgentMessage);
      expect(screen.getByTestId("search-send-to-agent-said").textContent).toBe(
        stoppedWriteNote(`your message to the agent on ${issueKey}`, "sent", {
          anew: "Pressing Send this to the agent again sends it as a new message.",
          stopped,
        })
      );
    } finally {
      realClock();
      bar.restore();
    }
  }
);

test("a Search Send refused by a retired build restores its text after reload for another press", async () => {
  const user = userEvent.setup();
  const draft = `  ${words}  `;
  const before = openBar(sessionClaim, "live", { answerCard: "off" });
  act(() => unsentDraftsOf(before.queryClient).signedIn("alice"));
  try {
    before.createAgentMessage.mockImplementationOnce(async (recipient, body, bounds) => {
      bounds?.sent?.(agentMessageRequest(recipient, body));
      throw new ApiError(410, { code: "BUILD_RETIRED", error: "Reload this page" });
    });
    await user.click(screen.getByRole("combobox", { name: "Search" }));
    await user.paste(draft);
    await user.click(await screen.findByRole("option", { name: offerLabel }));
    await screen.findByText(
      /Could not send it to the agent on CORE-7|Reload to check whether|Copy your text before reloading/
    );
  } finally {
    before.restore();
  }

  const after = openBar(sessionClaim, "live", { answerCard: "off" });
  const replay = spyOn(api, "send").mockResolvedValue(null as never);
  try {
    act(() => writesOf(after.queryClient).resume("alice"));
    act(() => unsentDraftsOf(after.queryClient).signedIn("alice"));
    expect(screen.getByRole("combobox", { name: "Search" })).toHaveValue(draft);
    expect(after.createAgentMessage).not.toHaveBeenCalled();
    expect(replay).not.toHaveBeenCalled();
    await user.click(await screen.findByRole("option", { name: offerLabel }));
    await waitFor(() =>
      expect(screen.getByTestId("search-send-to-agent-said").textContent).toMatch(/^Sent to /)
    );
    expect(after.createAgentMessage.mock.calls).toHaveLength(1);
    expect(after.createAgentMessage.mock.calls[0]?.slice(0, 2)).toEqual([
      session,
      { body: `${issueKey}: ${words}`, delivery: "aside" },
    ]);
    expect(writesOf(after.queryClient).rows()).toEqual([]);
  } finally {
    replay.mockRestore();
    writesOf(after.queryClient).clear();
    unsentDraftsOf(after.queryClient).signedOut("alice");
    after.restore();
  }
});

test.each([
  { name: "a full Search Send replays only once if every refusal save fails", retry: "none" },
  {
    name: "a Search Retry reuses the original key after a refusal before key claim",
    retry: "same",
  },
  { name: "a Search Retry waits to save a new key before it sends", retry: "new" },
  { name: "a Search Retry keeps the replacement if checking the old row fails", retry: "read" },
  { name: "a Search Retry exposes one request when both row deletions fail", retry: "delete" },
] as const)("$name", async ({ retry }) => {
  const user = userEvent.setup();
  const draft = `  ${words}  `;
  const tab = keptTab();
  const own = Object.getOwnPropertyDescriptor(window, "sessionStorage");
  resetWriteStorage();
  Object.defineProperty(window, "sessionStorage", { configurable: true, value: tab.storage });
  const keep = tab.storage.setItem;
  let full = false;
  const quota = spyOn(tab.storage, "setItem").mockImplementation((name, value) => {
    const recordsRefusal =
      retry === "delete" &&
      name.startsWith("dispatch.write:") &&
      JSON.parse(value).state?.status === "refused";
    if (full && !recordsRefusal) throw new DOMException("Storage is full", "QuotaExceededError");
    keep(name, value);
    if (name.startsWith("dispatch.write:") && JSON.parse(value).request?.body !== undefined) {
      full = true;
    }
  });
  let restoreDeletes: (() => void) | undefined;
  let stageName = "";
  try {
    const before = openBar(sessionClaim, "live", { answerCard: "off" });
    let key = "";
    try {
      act(() => unsentDraftsOf(before.queryClient).signedIn("alice"));
      before.createAgentMessage.mockImplementationOnce(async (recipient, body, bounds) => {
        key = bounds.key;
        bounds.sent?.(agentMessageRequest(recipient, body));
        if (retry === "delete") {
          throw new ApiError(422, { error: "The request was refused" });
        }
        if (retry !== "none") {
          throw new ApiError(
            403,
            { code: "RESTRICTED_MEMBER", error: "Access is restricted" },
            undefined,
            undefined,
            retry === "same"
          );
        }
        throw new ApiError(410, { code: "BUILD_RETIRED", error: "Reload this page" });
      });
      await user.click(screen.getByRole("combobox", { name: "Search" }));
      await user.paste(draft);
      await user.click(await screen.findByRole("option", { name: offerLabel }));
      if (retry !== "none") await screen.findByText(/Could not send it to the agent/);
      else await screen.findByText("Reload to check whether your message was sent.");
      expect(full).toBe(true);
      expect(writeStorage().holdsUnconfirmed()).toBe(retry !== "delete");
      expect(key).not.toBe("");
      expect(tab.kept(key)).toMatchObject({
        label: `“${draft}” to the agent on ${issueKey}`,
        request: { body: { body: `${issueKey}: ${words}` } },
      });
      if (retry !== "none") {
        const writes = writesOf(before.queryClient);
        const [refused] = writes.rows();
        expect(refused).toMatchObject({ key, status: "refused" });
        const reply = Promise.withResolvers<Message>();
        before.createAgentMessage.mockImplementationOnce((recipient, body, bounds) => {
          if (retry === "new") {
            expect(tab.kept(bounds.key)).toMatchObject({ request: { body } });
            expect(tab.kept(key)).toBeUndefined();
          }
          bounds.sent?.(agentMessageRequest(recipient, body));
          return reply.promise;
        });
        if (retry === "new") {
          await act(async () => writes.retry(refused?.id ?? 0));
          expect(before.createAgentMessage).toHaveBeenCalledTimes(1);
          expect(tab.kept(key)).toMatchObject({
            request: { body: { body: `${issueKey}: ${words}`, delivery: "aside" } },
          });
          quota.mockRestore();
        }
        if (retry === "delete") {
          quota.mockRestore();
          const remove = tab.storage.removeItem;
          const rowDeletes = new Set<string>();
          const deletes = spyOn(tab.storage, "removeItem").mockImplementation((name) => {
            if (name.startsWith("dispatch.write:") || name.startsWith("dispatch.write-retry:")) {
              rowDeletes.add(name);
              throw new DOMException("Cannot delete", "UnknownError");
            }
            remove(name);
          });
          restoreDeletes = () => deletes.mockRestore();
          await act(async () => writes.retry(refused?.id ?? 0));
          expect(before.createAgentMessage).toHaveBeenCalledTimes(1);
          expect(rowDeletes.has(`dispatch.write:${key}`)).toBe(true);
          expect(rowDeletes.size).toBe(2);
          expect(writeStorage().holdsUnconfirmed()).toBe(false);
          expect(
            JSON.parse(tab.storage.getItem(`dispatch.write-retry:${key}`) ?? "null")
          ).toBeNull();
        } else if (retry === "read") {
          quota.mockRestore();
          const get = tab.storage.getItem;
          const oldName = `dispatch.write:${key}`;
          let failed = false;
          const lookup = spyOn(tab.storage, "getItem").mockImplementation((name) => {
            const found = get(name);
            if (name === oldName && found === null && !failed) {
              failed = true;
              throw new DOMException("Storage read failed", "UnknownError");
            }
            return found;
          });
          try {
            await act(async () => writes.retry(refused?.id ?? 0));
          } finally {
            lookup.mockRestore();
          }
          expect(failed).toBe(true);
          expect(before.createAgentMessage).toHaveBeenCalledTimes(1);
          expect(tab.storage.getItem(oldName)).toBeNull();
          stageName = `dispatch.write-retry:${key}`;
          const replacement = JSON.parse(tab.storage.getItem(stageName) ?? "null");
          expect(typeof replacement.key).toBe("string");
          expect(replacement).toMatchObject({
            request: { body: { body: `${issueKey}: ${words}`, delivery: "aside" } },
          });
          key = replacement.key;
        } else {
          act(() => writes.retry(refused?.id ?? 0));
          await waitFor(() => expect(before.createAgentMessage).toHaveBeenCalledTimes(2));
          const [, body, bounds] = before.createAgentMessage.mock.calls[1] ?? [];
          expect(bounds?.key).toEqual(expect.any(String));
          if (retry === "same") expect(bounds?.key).toBe(key);
          else expect(bounds?.key).not.toBe(key);
          key = bounds?.key ?? "";
          expect(body).toEqual({ body: `${issueKey}: ${words}`, delivery: "aside" });
        }
      }
    } finally {
      before.restore();
    }

    const automaticPosts = retry === "read" || retry === "delete" ? 0 : 1;
    const pending = Promise.withResolvers<never>();
    const send = spyOn(api, "send").mockReturnValue(pending.promise);
    const after = openBar(sessionClaim, "live", { answerCard: "off" });
    try {
      const writes = writesOf(after.queryClient);
      await act(async () => writes.resume("alice"));
      await waitFor(() => expect(send).toHaveBeenCalledTimes(automaticPosts));
      if (retry === "delete") {
        expect(writesOf(after.queryClient).rows()).toEqual([
          expect.objectContaining({ key, status: "refused" }),
        ]);
      }
      if (retry === "read") {
        const [row] = writes.rows();
        expect(row).toMatchObject({ key, status: "refused" });
        const saves = spyOn(tab.storage, "setItem").mockImplementation((name, value) => {
          if (name === `dispatch.write:${key}`) {
            throw new DOMException("Cannot promote the replacement", "QuotaExceededError");
          }
          keep(name, value);
        });
        try {
          await act(async () => writes.retry(row?.id ?? 0));
          expect(saves).toHaveBeenCalledWith(`dispatch.write:${key}`, expect.any(String));
          expect(send).toHaveBeenCalledTimes(0);
          expect(tab.kept(key)).toBeUndefined();
          expect(tab.storage.getItem(stageName)).not.toBeNull();
        } finally {
          saves.mockRestore();
        }
        const remove = tab.storage.removeItem;
        const deletes = spyOn(tab.storage, "removeItem").mockImplementation((name) => {
          if (name === stageName) throw new DOMException("Cannot delete the stage", "UnknownError");
          remove(name);
        });
        restoreDeletes = () => deletes.mockRestore();
        await act(async () => writes.retry(row?.id ?? 0));
        expect(deletes).toHaveBeenCalledWith(stageName);
        expect(send).toHaveBeenCalledTimes(0);
        expect(tab.storage.getItem(stageName)).not.toBeNull();
        expect(tab.kept(key)).toMatchObject({
          request: { body: { body: `${issueKey}: ${words}`, delivery: "aside" } },
        });
      }
      if (automaticPosts > 0) {
        expect(send.mock.calls[0]?.[0].body).toEqual({
          body: `${issueKey}: ${words}`,
          delivery: "aside",
        });
        expect(send.mock.calls[0]?.[1].key).toBe(key);
      }
    } finally {
      after.restore();
    }

    const again = openBar(sessionClaim, "live", { answerCard: "off" });
    try {
      const writes = writesOf(again.queryClient);
      await act(async () => writes.resume("alice"));
      expect(send).toHaveBeenCalledTimes(automaticPosts);
      expect(writes.rows()).toHaveLength(1);
      const [row] = writes.rows();
      expect(row).toMatchObject({
        key,
        label: `“${draft}” to the agent on ${issueKey}`,
        status: "refused",
      });
      quota.mockRestore();
      restoreDeletes?.();
      send.mockResolvedValue(null as never);
      act(() => writes.retry(row?.id ?? 0));
      await waitFor(() => expect(send).toHaveBeenCalledTimes(automaticPosts + 1));
      expect(send.mock.calls[automaticPosts]?.[0].body).toEqual({
        body: `${issueKey}: ${words}`,
        delivery: "aside",
      });
      if (retry === "delete") {
        expect(send.mock.calls[automaticPosts]?.[1].key).not.toBe(key);
      } else {
        expect(send.mock.calls[automaticPosts]?.[1].key).toBe(key);
      }
      if (retry === "read") expect(tab.storage.getItem(stageName)).toBeNull();
    } finally {
      send.mockRestore();
      writesOf(again.queryClient).clear();
      again.restore();
    }
  } finally {
    quota.mockRestore();
    restoreDeletes?.();
    resetWriteStorage();
    if (own !== undefined) Object.defineProperty(window, "sessionStorage", own);
    else Reflect.deleteProperty(window, "sessionStorage");
    tab.close();
  }
});

test("a partial Save restores the exact Search text without retrying the missing request", async () => {
  const user = userEvent.setup();
  const draft = `  ${words}  `;
  const tab = keptTab();
  const own = Object.getOwnPropertyDescriptor(window, "sessionStorage");
  resetWriteStorage();
  Object.defineProperty(window, "sessionStorage", { configurable: true, value: tab.storage });
  const keep = tab.storage.setItem;
  const quota = spyOn(tab.storage, "setItem").mockImplementation((name, value) => {
    if (!name.startsWith("dispatch.write:") || JSON.parse(value).request !== null) {
      throw new DOMException("Storage is full", "QuotaExceededError");
    }
    keep(name, value);
  });
  try {
    const before = openBar(sessionClaim, "live", { answerCard: "off" });
    let key: string | undefined;
    try {
      act(() => unsentDraftsOf(before.queryClient).signedIn("alice"));
      before.createAgentMessage.mockImplementationOnce(async (recipient, body, bounds) => {
        key = bounds?.key;
        bounds?.sent?.(agentMessageRequest(recipient, body));
        throw new ApiError(410, { code: "BUILD_RETIRED", error: "Reload this page" });
      });
      await user.click(screen.getByRole("combobox", { name: "Search" }));
      await user.paste(draft);
      await user.click(await screen.findByRole("option", { name: offerLabel }));
      await screen.findByText(/Copy your text before reloading/);
      expect(tab.kept(key ?? "")).toMatchObject({
        label: `“${draft}” to the agent on ${issueKey}`,
        request: null,
      });
    } finally {
      before.restore();
      quota.mockRestore();
    }

    const after = openBar(sessionClaim, "live", { answerCard: "off" });
    try {
      act(() => writesOf(after.queryClient).resume("alice"));
      act(() => unsentDraftsOf(after.queryClient).signedIn("alice"));
      expect(screen.getByRole("combobox", { name: "Search" })).toHaveValue(draft);
      expect(after.createAgentMessage).not.toHaveBeenCalled();
      await user.click(await screen.findByRole("option", { name: offerLabel }));
      await screen.findByText(/^Sent to /);
      expect(after.createAgentMessage.mock.calls).toHaveLength(1);
      expect(tab.kept(key ?? "")).toBeUndefined();
    } finally {
      writesOf(after.queryClient).clear();
      unsentDraftsOf(after.queryClient).signedOut("alice");
      after.restore();
    }
  } finally {
    resetWriteStorage();
    if (own === undefined) Reflect.deleteProperty(window, "sessionStorage");
    else Object.defineProperty(window, "sessionStorage", own);
    tab.close();
  }
});

test("an unsaved retired Search Send keeps its leave warning after the palette closes", async () => {
  const user = userEvent.setup();
  const tab = keptTab();
  const path = `/api/v1/agents/${session}/messages`;
  const name = `dispatch.draft:unsent:search-agent-send:${issueKey}`;
  const own = Object.getOwnPropertyDescriptor(window, "sessionStorage");
  resetWriteStorage();
  Object.defineProperty(window, "sessionStorage", { configurable: true, value: tab.storage });
  const setItem = tab.storage.setItem;
  const storage = spyOn(tab.storage, "setItem").mockImplementation((entry, data) => {
    if (entry === name || entry.startsWith("dispatch.write:")) {
      throw new DOMException("Storage is full", "QuotaExceededError");
    }
    setItem(entry, data);
  });
  const bar = openBar(sessionClaim, "live", { answerCard: "off" });
  act(() => unsentDraftsOf(bar.queryClient).signedIn("alice"));
  bar.createAgentMessage.mockImplementation(async (_session, body, bounds) => {
    bounds.sent?.({ method: "POST", path, body });
    throw new ApiError(410, { code: "BUILD_RETIRED", error: "Reload this page" });
  });
  try {
    await typeWords(user);
    await user.click(await screen.findByRole("option", { name: offerLabel }));
    await screen.findByText(/Reload to check whether|This tab could not save your message/);
    act(() => bar.setOpen(false));
    const key = bar.createAgentMessage.mock.calls[0]?.[2].key;
    expect(sessionStorage.getItem(`dispatch.write:${key}`)).toBeNull();
    expect(sessionStorage.getItem(name)).toBeNull();
    expect(writeStorage().holdsUnconfirmed()).toBe(true);
    expect(window.dispatchEvent(new Event("beforeunload", { cancelable: true }))).toBe(false);
    expect(writesOf(bar.queryClient).rows()[0]?.status).toBe("refused");
    expect(writesOf(bar.queryClient).rows()[0]).toMatchObject({
      claimed: false,
      label: `“${words}” to the agent on ${issueKey}`,
    });
  } finally {
    storage.mockRestore();
    act(() => {
      writesOf(bar.queryClient).clear();
      unsentDraftsOf(bar.queryClient).signedOut("alice");
    });
    bar.restore();
    resetWriteStorage();
    if (own === undefined) Reflect.deleteProperty(window, "sessionStorage");
    else Object.defineProperty(window, "sessionStorage", own);
    tab.close();
  }
});

test.each([
  ["an ordinary refusal", new ApiError(422, { code: "MESSAGE_REFUSED", error: "Send refused" })],
  ["Stop trying", new SendStoppedError()],
] as const)("a restored Search draft survives %s with the palette closed", async (_, refusal) => {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live", { answerCard: "off" });
  const draft = `  ${words}  `;
  const name = `dispatch.draft:unsent:search-agent-send:${issueKey}`;
  const answer = Promise.withResolvers<Message>();
  const drafts = unsentDraftsOf(bar.queryClient);
  act(() => {
    drafts.signedIn("alice");
    expect(drafts.keepSearchSend(issueKey, { key: "restored-draft", text: draft })).toBe(true);
  });
  bar.createAgentMessage.mockImplementation((_session, body, bounds) => {
    bounds.sent?.({ method: "POST", path: `/api/v1/agents/${session}/messages`, body });
    return answer.promise;
  });
  try {
    expect(screen.getByRole("combobox", { name: "Search" })).toHaveValue(draft);
    await user.click(await screen.findByRole("option", { name: offerLabel }));
    await waitFor(() => expect(bar.createAgentMessage).toHaveBeenCalledTimes(1));
    const key = bar.createAgentMessage.mock.calls[0]?.[2].key;
    expect(sessionStorage.getItem(`dispatch.write:${key}`)).toContain(words);
    expect(sessionStorage.getItem(name)).toBeNull();
    act(() => bar.setOpen(false));
    await act(async () => answer.reject(refusal));
    if (refusal instanceof SendStoppedError) {
      expect(JSON.parse(sessionStorage.getItem(`dispatch.write:${key}`) ?? "null")).toMatchObject({
        request: { body: { body: `${issueKey}: ${words}` } },
        state: { refusal: { kind: "stopped" }, status: "refused" },
      });
      return;
    }
    act(() => bar.setOpen(true));
    expect(screen.getByRole("combobox", { name: "Search" })).toHaveValue(draft);
    expect(bar.createAgentMessage).toHaveBeenCalledTimes(1);
    expect(sessionStorage.getItem(`dispatch.write:${key}`)).toBeNull();
  } finally {
    act(() => {
      writesOf(bar.queryClient).clear();
      drafts.signedOut("alice");
    });
    bar.restore();
  }
});

test("a Search Send whose earlier attempt is unconfirmed waits for Retry under the original key after a 410", async () => {
  const path = `/api/v1/agents/${session}/messages`;
  const request = {
    method: "POST" as const,
    path,
    body: { body: `${issueKey}: ${words}`, delivery: "aside" },
  };
  const user = userEvent.setup();
  const before = openBar(sessionClaim, "live", { answerCard: "off" });
  let key: string | undefined;
  try {
    before.createAgentMessage
      .mockImplementationOnce(async (_session, _body, bounds) => {
        bounds?.sent?.(request);
        throw new NetworkError(path, new TypeError("The first response was lost"));
      })
      .mockImplementationOnce(async (_session, _body, bounds) => {
        bounds?.sent?.(request);
        throw new ApiError(
          410,
          { code: "BUILD_RETIRED", error: "Reload this page" },
          undefined,
          undefined,
          true
        );
      });
    await typeWords(user);
    await user.click(await screen.findByRole("option", { name: offerLabel }));
    await screen.findByText("Reload to check whether your message was sent.");
    expect(screen.queryByRole("option", { name: offerLabel })).toBeNull();
    key = before.createAgentMessage.mock.calls[0]?.[2]?.key;
    expect(key).toBeDefined();
    expect(before.createAgentMessage.mock.calls[1]?.[2]?.key).toBe(key);
    expect(JSON.parse(sessionStorage.getItem(`dispatch.write:${key}`) ?? "null")).toMatchObject({
      detail: null,
      kind: "write",
      request,
      unseen: "under-key",
    });
  } finally {
    before.restore();
  }

  const after = openBar(sessionClaim, "live", { answerCard: "off" });
  const sent = spyOn(api, "send")
    .mockRejectedValueOnce(
      new ApiError(
        410,
        { code: "BUILD_RETIRED", error: "Still retired" },
        undefined,
        undefined,
        true
      )
    )
    .mockResolvedValue({} as never);
  try {
    act(() => writesOf(after.queryClient).resume("alice"));
    expect(sent).not.toHaveBeenCalled();
    const writes = writesOf(after.queryClient);
    expect(writes.rows()[0]).toMatchObject({ key, status: "refused" });
    act(() => writes.retry(writes.rows()[0]?.id ?? 0));
    await waitFor(() => expect(sent).toHaveBeenCalledTimes(1));
    expect(sent.mock.calls[0]?.[0]).toMatchObject(request);
    expect(sent.mock.calls[0]?.[1]?.key).toBe(key);
    await waitFor(() => expect(writes.rows()[0]?.status).toBe("refused"));
    act(() => writes.retry(writes.rows()[0]?.id ?? 0));
    await waitFor(() => expect(sent).toHaveBeenCalledTimes(2));
    expect(sent.mock.calls[1]?.[0]).toMatchObject(request);
    expect(sent.mock.calls[1]?.[1]?.key).toBe(key);
    expect(screen.getByRole("combobox", { name: "Search" })).toHaveValue("");
  } finally {
    sent.mockRestore();
    writesOf(after.queryClient).clear();
    after.restore();
  }
});

test.each([
  { recovery: "full request", cramped: false, replacing: false, separate: false },
  { recovery: "compact label", cramped: true, replacing: false, separate: false },
  { recovery: "compact replacement", cramped: true, replacing: true, separate: false },
  { recovery: "separate replacement", cramped: true, replacing: true, separate: true },
])(
  "a definitive Search retirement waits for Send with only the $recovery",
  async ({ cramped, replacing, separate }) => {
    const user = userEvent.setup();
    const draft = `  ${words}  `;
    const tab = keptTab();
    const own = Object.getOwnPropertyDescriptor(window, "sessionStorage");
    resetWriteStorage();
    Object.defineProperty(window, "sessionStorage", { configurable: true, value: tab.storage });
    const keep = tab.storage.setItem;
    const draftName = `dispatch.draft:unsent:search-agent-send:${issueKey}`;
    let denyDrafts = !replacing;
    let rejectedFull = false;
    const quota = spyOn(tab.storage, "setItem").mockImplementation((name, value) => {
      if (denyDrafts && name.startsWith("dispatch.draft:")) {
        throw new DOMException("Storage is full", "QuotaExceededError");
      }
      const previous = tab.storage.getItem(name);
      if (cramped && previous !== null && name.startsWith("dispatch.write:")) {
        const next = JSON.parse(value);
        if (replacing && next.request !== null && next.state.status !== "refused") {
          throw new DOMException("The edited request cannot be saved", "QuotaExceededError");
        }
        if (
          next.state.status === "refused" &&
          value.length > previous.length &&
          (!replacing || next.request !== null)
        ) {
          rejectedFull = next.request !== null;
          throw new DOMException("The refusal made the request too large", "QuotaExceededError");
        }
      }
      keep(name, value);
    });
    try {
      const before = openBar(sessionClaim, "live", { answerCard: "off" });
      let key: string | undefined;
      try {
        const drafts = unsentDraftsOf(before.queryClient);
        act(() => {
          drafts.signedIn("alice");
          if (replacing) {
            expect(
              drafts.keepSearchSend(issueKey, {
                key: "earlier-draft",
                text: "Earlier Search draft",
              })
            ).toBe(true);
          }
        });
        denyDrafts = !separate;
        before.createAgentMessage.mockImplementationOnce(async (recipient, body, bounds) => {
          key = bounds?.key;
          bounds?.sent?.(agentMessageRequest(recipient, body));
          throw new ApiError(410, { code: "BUILD_RETIRED", error: "Reload this page" });
        });
        await user.click(screen.getByRole("combobox", { name: "Search" }));
        if (replacing) {
          expect(screen.getByRole("combobox", { name: "Search" })).toHaveValue(
            "Earlier Search draft"
          );
          await user.clear(screen.getByRole("combobox", { name: "Search" }));
        }
        await user.paste(draft);
        await user.click(await screen.findByRole("option", { name: offerLabel }));
        if (separate) {
          expect(tab.kept(key ?? "")).toBeUndefined();
          expect(tab.storage.getItem(draftName)).toContain(draft);
        } else {
          expect(tab.kept(key ?? "")).toMatchObject({
            label: `“${draft}” to the agent on ${issueKey}`,
          });
          if (!cramped) expect(tab.kept(key ?? "")).toHaveProperty("carried", null);
        }
        expect(rejectedFull).toBe(cramped && !separate);
      } finally {
        quota.mockRestore();
        before.restore();
      }

      const after = openBar(sessionClaim, "live", { answerCard: "off" });
      const replay = spyOn(api, "send").mockResolvedValue({} as never);
      try {
        act(() => writesOf(after.queryClient).resume("alice"));
        act(() => unsentDraftsOf(after.queryClient).signedIn("alice"));
        expect(replay).not.toHaveBeenCalled();
        if (cramped && !separate) {
          expect(tab.kept(key ?? "")).toMatchObject({
            request: null,
            state: { status: "refused" },
          });
        }
        expect(screen.getByRole("combobox", { name: "Search" })).toHaveValue(draft);
        await user.click(await screen.findByRole("option", { name: offerLabel }));
        await screen.findByText(/^Sent to /);
        expect(after.createAgentMessage).toHaveBeenCalledTimes(1);
        expect(tab.kept(key ?? "")).toBeUndefined();
        if (replacing) expect(tab.storage.getItem(draftName)).toBeNull();
      } finally {
        replay.mockRestore();
        act(() => {
          writesOf(after.queryClient).clear();
          unsentDraftsOf(after.queryClient).signedOut("alice");
        });
        after.restore();
      }
    } finally {
      resetWriteStorage();
      if (own === undefined) Reflect.deleteProperty(window, "sessionStorage");
      else Object.defineProperty(window, "sessionStorage", own);
      tab.close();
    }
  }
);

test.each([
  { clock: "normal", clockStep: 0 },
  { clock: "backward", clockStep: 60_000 },
])(
  "Search offers the newer refused Send after reload with a $clock clock",
  async ({ clockStep }) => {
    const user = userEvent.setup();
    const bar = openBar(sessionClaim, "live", { answerCard: "off" });
    const name = `dispatch.draft:unsent:search-agent-send:${issueKey}`;
    const path = `/api/v1/agents/${session}/messages`;
    const first = Promise.withResolvers<Message>();
    const second = Promise.withResolvers<Message>();
    const newest = `A second deliberate message${" ".repeat(65_536)}`;
    let original: string | null;
    let key: string | undefined;
    act(() => unsentDraftsOf(bar.queryClient).signedIn("alice"));
    try {
      bar.createAgentMessage.mockImplementation((_session, body, bounds) => {
        bounds?.sent?.({ method: "POST", path, body });
        return body.body.includes(words) ? first.promise : second.promise;
      });
      await typeWords(user);
      await user.click(await screen.findByRole("option", { name: offerLabel }));

      await user.clear(screen.getByRole("combobox", { name: "Search" }));
      await user.paste(newest);
      const shiftedClock =
        clockStep === 0 ? undefined : spyOn(Date, "now").mockReturnValue(Date.now() - clockStep);
      try {
        await user.click(await screen.findByRole("option", { name: offerLabel }));
      } finally {
        shiftedClock?.mockRestore();
      }
      await act(async () =>
        first.reject(new ApiError(410, { code: "BUILD_RETIRED", error: "Reload this page" }))
      );
      original = sessionStorage.getItem(name);
      expect(original).toContain(words);
      await act(async () =>
        second.reject(new ApiError(410, { code: "BUILD_RETIRED", error: "Reload this page" }))
      );
      await screen.findByText("Reload to check whether your message was sent.");
      expect(sessionStorage.getItem(name) === original).toBe(true);
      key = bar.createAgentMessage.mock.calls[1]?.[2]?.key;
      expect(key).toBeDefined();
      expect(JSON.parse(sessionStorage.getItem(`dispatch.write:${key}`) ?? "null")).toMatchObject({
        request: { method: "POST", path, body: { body: "CORE-7: A second deliberate message" } },
      });
    } finally {
      bar.restore();
    }

    const after = openBar(sessionClaim, "live", { answerCard: "off" });
    const replay = spyOn(api, "send").mockResolvedValue({} as never);
    try {
      act(() => writesOf(after.queryClient).resume("alice"));
      act(() => unsentDraftsOf(after.queryClient).signedIn("alice"));
      expect(replay).not.toHaveBeenCalled();
      expect(screen.getByRole("combobox", { name: "Search" })).toHaveValue(newest);
      await user.click(await screen.findByRole("option", { name: offerLabel }));
      await screen.findByText(/^Sent to /);
      expect(after.createAgentMessage.mock.calls[0]?.[1]?.body).toBe(
        `${issueKey}: A second deliberate message`
      );
      expect(sessionStorage.getItem(`dispatch.write:${key}`)).toBeNull();
      expect(sessionStorage.getItem(name)).toBe(original);
    } finally {
      replay.mockRestore();
      act(() => {
        writesOf(after.queryClient).clear();
        unsentDraftsOf(after.queryClient).signedOut("alice");
      });
      after.restore();
    }
  }
);

const hitOption = optionId(oneHit().items?.[0] as SearchResult);

async function pressTheLastRow(answerCard: "off" | "on") {
  const user = userEvent.setup();
  const bar = openBar(sessionClaim, "live", { answerCard, issueCached: true });
  try {
    await typeWords(user);
    await waitFor(() => {
      expect(bar.search.mock.calls.length).toBeGreaterThanOrEqual(2);
      expect(screen.getAllByRole("option").map((option) => option.id)).toContain(hitOption);
    });
    const offered = screen
      .getAllByRole("option")
      .some((option) => option.id === SEND_TO_AGENT_OPTION_ID);
    await user.keyboard("{ArrowUp}");
    const chosen = screen
      .getByRole("combobox", { name: "Search" })
      .getAttribute("aria-activedescendant");
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(screen.queryByText(`Sending to the agent on ${issueKey}…`)).toBeNull()
    );
    return {
      chosen,
      issueMessages: bar.createMessage.mock.calls.length,
      offered,
      sent: bar.createAgentMessage.mock.calls.map((call) => [call[0], call[1]]),
    };
  } finally {
    bar.restore();
  }
}

test("with the answer card preview off, the bar offers the row, and ArrowUp then Enter sends the words, as on main", async () => {
  expect(await pressTheLastRow("off")).toEqual({
    chosen: SEND_TO_AGENT_OPTION_ID,
    issueMessages: 0,
    offered: true,
    sent: [[session, { body: `${issueKey}: ${words}`, delivery: "aside" }]],
  });
});

test("with the answer card preview on, the bar offers no row that sends the words to the agent, and ArrowUp then Enter sends no message", async () => {
  expect(await pressTheLastRow("on")).toEqual({
    chosen: hitOption,
    issueMessages: 0,
    offered: false,
    sent: [],
  });
});
