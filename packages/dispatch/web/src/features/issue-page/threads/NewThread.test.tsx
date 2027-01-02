import { beforeAll, describe, expect, spyOn, test } from "bun:test";
import type { IssueCollaboratorAgent, Message } from "@legion/contracts";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";

import { REFUSAL } from "../../../__tests__/draft-matrix-fixture";
import { afterFrameAndTasks } from "../../../__tests__/frames";
import { heldNotDisabled } from "../../../__tests__/held-press";
import { noAnswer } from "../../../__tests__/kept-page";
import { answerRequests } from "../../../__tests__/network";
import { issueCollaborators, plannerAgent } from "../../../__tests__/search-fixture";
import { api } from "../../../api/client";
import { relativeTimeLabel } from "../../../components/list/relative-time";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { emulateChromiumFocusFixup } from "../chromium-focus-fixup";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import messageCreatedBody from "./fixtures/message-created.json";
import { answerThreads, drawThreads, KEY, stubWindow, threadsAt } from "./threads-view-fixture";

const PLANNER_ROLE = "role:planner";
const PLANNER_SESSION = "session:planner-session";
const REVIEWER_TOKEN = "legion-p-core-1-reviewer";
const STOPPED_ROLE = `role:${REVIEWER_TOKEN}`;

const REVIEWER: IssueCollaboratorAgent = {
  kind: "session",
  last_at: null,
  legion: {
    replaced_at: null,
    replaced_by: null,
    role: "reviewer",
    role_token: REVIEWER_TOKEN,
    started_at: "2026-11-26T11:00:00Z",
  },
  reasons: ["claimed"],
  session_id: "reviewer-session",
  title: "Reviewer",
};

const CREATED = messageCreatedBody as unknown as Message;

const WORDS = "A new thread to the planner.";

const panel = () => document.querySelector<HTMLElement>("[data-new-thread]") ?? undefined;
const inPanel = () => within(panel() ?? document.body);
const messageField = () =>
  inPanel().getByRole<HTMLTextAreaElement>("textbox", { name: THREADS_WORDS.message_box });
const sendButton = () =>
  within(document.querySelector<HTMLElement>('[data-thread-box="new"]') ?? document.body).getByRole(
    "button"
  );
const option = (target: string) =>
  panel()?.querySelector<HTMLElement>(`[data-thread-party="${target}"]`) ?? undefined;

function partiesOffered(): (string | null)[] {
  return inPanel()
    .queryAllByRole("option")
    .map((one) => one.getAttribute("data-thread-party"));
}

function drawWithParties() {
  const window = stubWindow(1440);
  const sent = answerThreads();
  const collaborators = { reads: 0 };
  answerRequests(
    http.get("/api/v1/issues/:key/collaborators", () => {
      collaborators.reads += 1;
      return Response.json(issueCollaborators({ agents: [REVIEWER], issue_key: KEY }));
    })
  );
  const reads: string[] = [];
  let recording = false;
  answerRequests(
    http.get("/api/v1/*", ({ request }) => {
      if (recording) reads.push(new URL(request.url).pathname);
    })
  );
  const drawn = drawThreads(threadsAt());
  const agents = spyOn(api, "listAgents").mockResolvedValue([plannerAgent()]);
  return {
    agents,
    client: drawn.client,
    collaborators,
    reads,
    sent,
    record(): void {
      recording = true;
    },
    done(): void {
      agents.mockRestore();
      drawn.done();
      window.restore();
    },
  };
}

async function openNewThread(user: UserEvent): Promise<void> {
  await waitFor(() => expect(document.querySelector("[data-thread-row]")).toBeTruthy());
  await user.click(screen.getByRole("button", { name: THREADS_WORDS.new_thread }));
  await waitFor(() => expect(partiesOffered().length).toBeGreaterThan(0));
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

describe("New thread (R10, R11, R15)", () => {
  test("New thread opened puts the caret in its box and reads only what the @ picker reads, once it opens", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    try {
      await waitFor(() => expect(document.querySelector("[data-thread-row]")).toBeTruthy());
      expect(
        at.agents,
        "the chooser read the registry before New thread opened"
      ).not.toHaveBeenCalled();
      expect(at.collaborators.reads, "the chooser read the collaborators before it opened").toBe(0);
      const before = { ...at.sent };
      at.record();
      await user.click(screen.getByRole("button", { name: THREADS_WORDS.new_thread }));
      await waitFor(() =>
        expect(messageField(), "New thread put no caret in its box").toHaveFocus()
      );
      await waitFor(() =>
        expect(partiesOffered()).toEqual([PLANNER_ROLE, PLANNER_SESSION, STOPPED_ROLE])
      );
      expect(at.agents).toHaveBeenCalledTimes(1);
      expect(at.reads, "New thread read what the @ picker does not").toEqual([
        `/api/v1/issues/${KEY}/collaborators`,
      ]);
      expect(at.sent, "New thread read a page of the list again").toEqual(before);
    } finally {
      at.done();
    }
  });

  test("the chooser names each party by its name and its detail, and its field keeps the parties whose name or detail holds the words", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      const stopped = option(STOPPED_ROLE);
      expect(stopped).toHaveAccessibleName(`${REVIEWER_TOKEN} reviewer · not running, not told`);
      const filter = inPanel().getByRole("combobox", { name: THREADS_WORDS.chooser_filter });
      const chooser = inPanel().getByRole("listbox", { name: THREADS_WORDS.chooser });
      expect(chooser.id).not.toBe("");
      expect(filter).toHaveAttribute("aria-controls", chooser.id);
      expect(filter).toHaveAttribute("placeholder", THREADS_WORDS.chooser_filter);
      await user.type(filter, "running");
      expect(partiesOffered(), "the filter kept a party whose words do not hold it").toEqual([
        STOPPED_ROLE,
      ]);
      await user.clear(filter);
      await user.type(filter, "PLANNER");
      expect(partiesOffered(), "the filter reads the words in one case only").toEqual([
        PLANNER_ROLE,
        PLANNER_SESSION,
      ]);
    } finally {
      at.done();
    }
  });

  test("Tab from the filter reaches a matching party and Enter chooses it", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      const filter = inPanel().getByRole("combobox", { name: THREADS_WORDS.chooser_filter });
      await user.type(filter, "not running");
      await user.tab();
      expect(option(STOPPED_ROLE)).toHaveFocus();
      await user.keyboard("{Enter}");
      expect(option(STOPPED_ROLE)).toHaveAttribute("aria-selected", "true");
    } finally {
      at.done();
    }
  });

  test("words and arrows mark a party, Enter chooses it, and the mark goes when the focus leaves", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      const filter = inPanel().getByRole("combobox", { name: THREADS_WORDS.chooser_filter });
      const marked = () =>
        inPanel()
          .getAllByRole("option")
          .filter((one) => one.hasAttribute("data-active"))
          .map((one) => one.getAttribute("data-thread-party"));
      expect(marked(), "a party is marked before the filter is used").toEqual([]);
      await user.type(filter, "planner");
      expect(marked()).toEqual([PLANNER_ROLE]);
      await user.keyboard("{ArrowDown}");
      expect(marked()).toEqual([PLANNER_SESSION]);
      expect(filter).toHaveAttribute("aria-activedescendant", option(PLANNER_SESSION)?.id);
      await user.keyboard("{Enter}");
      expect(option(PLANNER_SESSION)).toHaveAttribute("aria-selected", "true");
      await user.click(messageField());
      expect(marked(), "the mark stays after the focus left the filter").toEqual([]);
    } finally {
      at.done();
    }
  });

  test("each party is the shared option in the page's palette, and Down and Up in the filter move neither the focus nor the choice", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      const filter = inPanel().getByRole("combobox", { name: THREADS_WORDS.chooser_filter });
      const chosen = () =>
        inPanel()
          .getAllByRole("option", { selected: true })
          .map((one) => one.getAttribute("data-thread-party"));
      for (const one of inPanel().getAllByRole("option")) {
        const name = one.getAttribute("data-thread-party") ?? "";
        expect(one.hasAttribute("data-design-focus"), `${name} is not the shared option`).toBe(
          true
        );
        expect(one.getAttribute("data-palette"), `${name} leaves the page's palette`).toBe("page");
      }
      await user.click(option(PLANNER_SESSION) as HTMLElement);
      expect(chosen()).toEqual([PLANNER_SESSION]);
      expect(
        option(PLANNER_SESSION)?.querySelector('svg[data-icon="check"]'),
        "the chosen party draws no tick"
      ).not.toBeNull();
      expect(option(PLANNER_ROLE)?.querySelector('svg[data-icon="check"]')).toBeNull();
      await user.click(filter);
      for (const key of ["{ArrowDown}", "{ArrowDown}", "{ArrowUp}"]) {
        await user.keyboard(key);
        expect(filter, `${key} moved the focus out of the filter`).toHaveFocus();
        expect(chosen(), `${key} moved the choice`).toEqual([PLANNER_SESSION]);
      }
    } finally {
      at.done();
    }
  });

  test("the chooser shows a live party's last activity after its folder as a relative timestamp", async () => {
    const at = drawWithParties();
    const seen = new Date(Date.now() - 5 * 60_000);
    at.agents.mockResolvedValue([plannerAgent({ last_seen: seen.getTime() })]);
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      for (const target of [PLANNER_ROLE, PLANNER_SESSION]) {
        const shown = option(target)?.querySelector("time");
        expect(shown?.getAttribute("datetime"), `${target} shows no last activity`).toBe(
          seen.toISOString()
        );
        expect(shown?.textContent).toBe(relativeTimeLabel(seen, Date.now()));
        expect(shown, "the issue page carries a title").not.toHaveAttribute("title");
        expect(option(target)?.textContent).toContain(
          `/workspaces/planner · ${relativeTimeLabel(seen, Date.now())}`
        );
      }
      expect(option(STOPPED_ROLE)?.querySelector("time"), "a stopped role shows a time").toBeNull();
    } finally {
      at.done();
    }
  });

  test("a chosen role that does not run stays, with the focus and Send, when a later read of the agents gets no answer, and a later list still has its say", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const create = spyOn(api, "createMessage").mockResolvedValue(CREATED as never);
    const readAgents = () => act(() => at.client.refetchQueries({ queryKey: ["agents"] }));
    try {
      await openNewThread(user);
      await user.type(messageField(), WORDS);
      const stopped = option(STOPPED_ROLE) as HTMLElement;
      await user.click(stopped);
      expect(stopped).toHaveFocus();

      at.agents.mockRejectedValue(noAnswer());
      await readAgents();
      await afterFrameAndTasks();
      expect(at.client.getQueryState(["agents"])?.status).toBe("error");
      expect(option(STOPPED_ROLE)).toBe(stopped);
      expect(stopped).toHaveFocus();
      expect(stopped).toHaveAttribute("aria-selected", "true");
      expect(partiesOffered()).toEqual([PLANNER_ROLE, PLANNER_SESSION, STOPPED_ROLE]);
      expect(sendButton()).toBeEnabled();

      at.agents.mockResolvedValue([
        plannerAgent(),
        plannerAgent({
          dir: "/workspaces/reviewer",
          roles: [REVIEWER_TOKEN],
          session_id: REVIEWER.session_id,
          title: "Reviewer",
        }),
      ]);
      await readAgents();
      await waitFor(() => expect(option(STOPPED_ROLE)).toHaveTextContent("/workspaces/reviewer"));
      at.agents.mockRejectedValue(noAnswer());
      await readAgents();
      await afterFrameAndTasks();
      expect(partiesOffered().filter((target) => target === STOPPED_ROLE)).toHaveLength(1);
      expect(option(STOPPED_ROLE)).toHaveTextContent("/workspaces/reviewer");
      at.agents.mockResolvedValue([plannerAgent()]);
      await readAgents();
      await waitFor(() => expect(option(STOPPED_ROLE)).toHaveTextContent("not running, not told"));

      at.agents.mockRejectedValue(noAnswer());
      await readAgents();
      await user.click(sendButton());
      expect(create.mock.calls.map((call) => call.slice(0, 2)) as unknown[]).toEqual([
        [KEY, { body: WORDS, delivery: "aside", target: STOPPED_ROLE }],
      ]);
    } finally {
      stopFocusFixup();
      create.mockRestore();
      at.done();
    }
  });

  test("no agent chosen or no words: Send is not offered", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      expect(sendButton(), "Send is offered with no agent and no words").toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await user.type(messageField(), WORDS);
      expect(sendButton(), "Send is offered with no agent chosen").toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await user.click(option(PLANNER_ROLE) as HTMLElement);
      expect(option(PLANNER_ROLE)).toHaveAttribute("aria-selected", "true");
      expect(option(STOPPED_ROLE)).toHaveAttribute("aria-selected", "false");
      expect(
        sendButton(),
        "Send is not offered once an agent and words are there"
      ).not.toHaveAttribute("aria-disabled");
      await user.clear(messageField());
      expect(sendButton(), "Send is offered with no words").toHaveAttribute(
        "aria-disabled",
        "true"
      );
    } finally {
      at.done();
    }
  });

  test("a live party that advertises no delivery mode: New thread says that a send to it records a failed attempt, as a direct message's box on main says", async () => {
    const at = drawWithParties();
    at.agents.mockResolvedValue([plannerAgent({ capabilities: [] })]);
    const user = userEvent.setup();
    try {
      await openNewThread(user);
      await user.click(option(PLANNER_SESSION) as HTMLElement);
      await user.type(messageField(), WORDS);
      expect(
        (panel()?.textContent ?? "").match(/records a failed attempt/i),
        "New thread says nothing of a chosen agent that takes no message: its send records a failed attempt in silence"
      ).not.toBeNull();
    } finally {
      at.done();
    }
  });

  test("sending: a live party's message goes as its session takes a plain message, and the box holds the words with Send busy", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    const answered = Promise.withResolvers<Message>();
    const create = spyOn(api, "createMessage").mockReturnValue(answered.promise as never);
    try {
      await openNewThread(user);
      await user.click(option(PLANNER_ROLE) as HTMLElement);
      await user.type(messageField(), WORDS);
      await user.click(sendButton());
      expect(create.mock.calls.map((call) => call.slice(0, 2)) as unknown[]).toEqual([
        [KEY, { body: WORDS, delivery: "steer", target: PLANNER_ROLE }],
      ]);
      await waitFor(() => expect(heldNotDisabled(messageField(), "Message")).toBe(true));
      expect(sendButton()).toHaveTextContent(ANSWER_LINES.sending);
      expect(heldNotDisabled(sendButton() as HTMLButtonElement, "Send")).toBe(true);
      expect(messageField().value, "the send took the reader's words").toBe(WORDS);
    } finally {
      await act(async () => answered.resolve(CREATED));
      create.mockRestore();
      at.done();
    }
  });

  test("a message that opens with indented code goes with its indent, and whitespace alone offers no Send", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    const answered = Promise.withResolvers<Message>();
    const create = spyOn(api, "createMessage").mockReturnValue(answered.promise as never);
    try {
      await openNewThread(user);
      await user.click(option(PLANNER_ROLE) as HTMLElement);
      await user.click(messageField());
      await user.paste(" \n\t\n ");
      expect(sendButton(), "Send is offered for whitespace alone").toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await user.clear(messageField());
      await user.paste("\n    code\n1) b  \n");
      await user.click(sendButton());
      expect(create.mock.calls.map((call) => call.slice(0, 2)) as unknown[]).toEqual([
        [KEY, { body: "\n    code\n1) b  \n", delivery: "steer", target: PLANNER_ROLE }],
      ]);
    } finally {
      await act(async () => answered.resolve(CREATED));
      create.mockRestore();
      at.done();
    }
  });

  test("a message that opens with /btw after whitespace goes as a BTW of its words", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    const answered = Promise.withResolvers<Message>();
    const create = spyOn(api, "createMessage").mockReturnValue(answered.promise as never);
    try {
      await openNewThread(user);
      await user.click(option(PLANNER_ROLE) as HTMLElement);
      await user.click(messageField());
      await user.paste(" /btw x");
      await user.click(sendButton());
      expect(create.mock.calls.map((call) => call.slice(0, 2)) as unknown[]).toEqual([
        [KEY, { body: "x", delivery: "btw", target: PLANNER_ROLE }],
      ]);
    } finally {
      await act(async () => answered.resolve(CREATED));
      create.mockRestore();
      at.done();
    }
  });

  test("refused: the words stay and Retry sends them again, to a role no live session holds as an aside", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    const create = spyOn(api, "createMessage").mockRejectedValue(REFUSAL);
    try {
      await openNewThread(user);
      await user.click(option(STOPPED_ROLE) as HTMLElement);
      await user.type(messageField(), WORDS);
      await user.click(sendButton());
      await inPanel().findByText(REFUSAL.message);
      expect(messageField().value, "the refusal took the reader's words").toBe(WORDS);
      expect(create.mock.calls[0]?.[1]).toEqual({
        body: WORDS,
        delivery: "aside",
        target: STOPPED_ROLE,
      });
      await user.click(inPanel().getByRole("button", { name: CONTROL_LABELS.retry }));
      await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
      expect(create.mock.calls[1]?.[1]).toEqual(create.mock.calls[0]?.[1]);
    } finally {
      create.mockRestore();
      at.done();
    }
  });

  test("refused with no words of Dispatch's: the line says the message was not sent, not a reply", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    const create = spyOn(api, "createMessage").mockRejectedValue(
      new TypeError("The answer could not be read.")
    );
    try {
      await openNewThread(user);
      await user.click(option(STOPPED_ROLE) as HTMLElement);
      await user.type(messageField(), WORDS);
      await user.click(sendButton());
      expect(await inPanel().findByRole("alert")).toHaveTextContent(
        ANSWER_LINES.threads_message_not_sent
      );
      expect(inPanel().queryByText(ANSWER_LINES.threads_reply_not_sent)).toBeNull();
      expect(messageField().value, "the refusal took the reader's words").toBe(WORDS);
    } finally {
      create.mockRestore();
      at.done();
    }
  });

  test("sent: the new thread opens at its address, drawn from Dispatch's answer with no lookup", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    const create = spyOn(api, "createMessage").mockResolvedValue(CREATED as never);
    const lookups = [
      spyOn(api, "getMessageThread"),
      spyOn(api, "getMessage"),
      spyOn(api, "getComment"),
      spyOn(api, "getAsk"),
    ];
    try {
      await openNewThread(user);
      await user.click(option(STOPPED_ROLE) as HTMLElement);
      await user.type(messageField(), WORDS);
      await user.click(sendButton());
      await waitFor(() =>
        expect(document.querySelector("[data-thread-record]")).toHaveAttribute(
          "data-thread-record",
          CREATED.id
        )
      );
      expect(panel(), "New thread stays open beside its sent thread").toBeUndefined();
      const root = document.querySelector<HTMLElement>(`[data-thread-entry="${CREATED.id}"]`);
      expect(root, "the opened thread draws no message").toBeTruthy();
      expect(root?.textContent).toContain(CREATED.body);
      for (const lookup of lookups) {
        expect(lookup, "the sent thread was looked up").not.toHaveBeenCalled();
      }
    } finally {
      for (const lookup of lookups) lookup.mockRestore();
      create.mockRestore();
      at.done();
    }
  });
});
