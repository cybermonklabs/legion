import { beforeAll, describe, expect, jest, mock, spyOn, test } from "bun:test";
import type { IssueCollaboratorAgent, Message } from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { newQueryClient, REFUSAL, signedInAsReader } from "../../__tests__/draft-matrix-fixture";
import { realClock, tick } from "../../__tests__/fake-clock";
import { heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { lateEndings, lostThenRefused } from "../../__tests__/late-endings";
import { answerRequests } from "../../__tests__/network";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { issueCollaborators, plannerAgent } from "../../__tests__/search-fixture";
import { userOnFakeClock } from "../../__tests__/user";
import { api } from "../../api/client";
import { relativeTimeLabel } from "../../components/list/relative-time";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { leftOpenBy, stoppedWriteNote } from "../writes/keyed-write";
import { SEND_KIND_WORDS } from "../writes/write-words";
import messageCreatedBody from "./fixtures/message-created.json";
import { MESSAGE_WORDS } from "./message-words";
import { NewMessageThread } from "./NewMessageThread";

const KEY = "CORE-1";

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
  inPanel().getByRole<HTMLTextAreaElement>("textbox", { name: MESSAGE_WORDS.box });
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

function drawWithParties(agent = plannerAgent()) {
  const collaborators = { reads: 0 };
  const reads: string[] = [];
  answerRequests(
    http.get("/api/v1/*", ({ request }) => {
      reads.push(new URL(request.url).pathname);
    }),
    http.get("/api/v1/issues/:key/collaborators", () => {
      collaborators.reads += 1;
      return Response.json(issueCollaborators({ agents: [REVIEWER], issue_key: KEY }));
    })
  );
  const agents = spyOn(api, "listAgents").mockResolvedValue([agent]);
  const onSent = mock((_message: Message) => undefined);
  const view = render(
    <QueryClientProvider client={signedInAsReader(newQueryClient())}>
      <MemoryRouter>
        <NewMessageThread issueKey={KEY} onSent={onSent} />
      </MemoryRouter>
    </QueryClientProvider>
  );
  return {
    agents,
    collaborators,
    onSent,
    reads,
    done(): void {
      view.unmount();
      agents.mockRestore();
    },
  };
}

async function partiesDrawn(): Promise<void> {
  await waitFor(() => expect(partiesOffered().length).toBeGreaterThan(0));
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const doubtOf = (stopped: Error) =>
  `${stoppedWriteNote(SEND_KIND_WORDS.message.what, SEND_KIND_WORDS.message.made, { method: "POST", stopped })}${MESSAGE_WORDS.retry}`;

describe("New thread to an agent", () => {
  test.each(lateEndings)(
    "a message %s says that it may be delivered and what its Retry does",
    async (_ending, { stopped }) => {
      const at = drawWithParties();
      const create = spyOn(api, "createMessage").mockRejectedValue(stopped);
      const user = userEvent.setup();
      try {
        await partiesDrawn();
        await user.click(option(PLANNER_SESSION) as HTMLElement);
        await user.type(messageField(), WORDS);
        await user.click(sendButton());
        expect((await inPanel().findByRole("alert")).textContent).toBe(doubtOf(stopped));
      } finally {
        create.mockRestore();
        at.done();
      }
    }
  );

  test("Send of the same words keeps the doubt of a message that may be delivered, and other words start without it", async () => {
    const at = drawWithParties();
    const create = spyOn(api, "createMessage").mockImplementation(
      lostThenRefused(`/api/v1/issues/${KEY}/messages`)
    );
    try {
      await partiesDrawn();
      await userEvent.setup().click(option(PLANNER_SESSION) as HTMLElement);
      const field = messageField();
      jest.useFakeTimers();
      const user = userOnFakeClock();
      const pressSend = async () => {
        await user.click(inPanel().getByRole("button", { name: MESSAGE_WORDS.send }));
        await tick(2_000);
        return inPanel().getByRole("alert").textContent;
      };
      const doubt = doubtOf(leftOpenBy(refusedBeforeKey(), "under-key"));
      await user.type(field, WORDS);
      expect(await pressSend()).toBe(doubt);
      expect(create).toHaveBeenCalledTimes(2);
      expect(await pressSend()).toBe(doubt);
      expect(create).toHaveBeenCalledTimes(3);
      await user.type(field, " And more.");
      expect(await pressSend()).toBe(`${refusedBeforeKey().message}${MESSAGE_WORDS.retry}`);
      expect(create).toHaveBeenCalledTimes(4);
    } finally {
      realClock();
      create.mockRestore();
      at.done();
    }
  });

  test("the caret starts in the message box, and only what the @ picker reads is read", async () => {
    const at = drawWithParties();
    try {
      await waitFor(() => expect(messageField(), "no caret in the message box").toHaveFocus());
      await waitFor(() =>
        expect(partiesOffered()).toEqual([PLANNER_ROLE, PLANNER_SESSION, STOPPED_ROLE])
      );
      expect(at.agents).toHaveBeenCalledTimes(1);
      expect(at.reads, "New thread read what the @ picker does not").toEqual([
        `/api/v1/issues/${KEY}/collaborators`,
      ]);
    } finally {
      at.done();
    }
  });

  test("the chooser names each party by its name and its detail, and its field keeps the parties whose name or detail holds the words", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    try {
      await partiesDrawn();
      const stopped = option(STOPPED_ROLE);
      expect(stopped).toHaveAccessibleName(`${REVIEWER_TOKEN} reviewer · not running, not told`);
      const filter = inPanel().getByRole("combobox", { name: MESSAGE_WORDS.agent_filter });
      const chooser = inPanel().getByRole("listbox", { name: MESSAGE_WORDS.agent });
      expect(chooser.id).not.toBe("");
      expect(filter).toHaveAttribute("aria-controls", chooser.id);
      expect(filter).toHaveAttribute("placeholder", MESSAGE_WORDS.agent_filter);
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
      await partiesDrawn();
      const filter = inPanel().getByRole("combobox", { name: MESSAGE_WORDS.agent_filter });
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
      await partiesDrawn();
      const filter = inPanel().getByRole("combobox", { name: MESSAGE_WORDS.agent_filter });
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
      await partiesDrawn();
      const filter = inPanel().getByRole("combobox", { name: MESSAGE_WORDS.agent_filter });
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
    const seen = new Date(Date.now() - 5 * 60_000);
    const at = drawWithParties(plannerAgent({ last_seen: seen.getTime() }));
    try {
      await partiesDrawn();
      for (const target of [PLANNER_ROLE, PLANNER_SESSION]) {
        const shown = option(target)?.querySelector("time");
        expect(shown?.getAttribute("datetime"), `${target} shows no last activity`).toBe(
          seen.toISOString()
        );
        expect(shown?.textContent).toBe(relativeTimeLabel(seen, Date.now()));
        expect(option(target)?.textContent).toContain(
          `/workspaces/planner · ${relativeTimeLabel(seen, Date.now())}`
        );
      }
      expect(option(STOPPED_ROLE)?.querySelector("time"), "a stopped role shows a time").toBeNull();
    } finally {
      at.done();
    }
  });

  test("no agent chosen or no words: Send is not offered", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    try {
      await partiesDrawn();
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
    const at = drawWithParties(plannerAgent({ capabilities: [] }));
    const user = userEvent.setup();
    try {
      await partiesDrawn();
      await user.click(option(PLANNER_SESSION) as HTMLElement);
      await user.type(messageField(), WORDS);
      expect(
        panel()?.textContent,
        "New thread says nothing of a chosen agent that takes no message: its send records a failed attempt in silence"
      ).toContain(MESSAGE_WORDS.no_delivery);
    } finally {
      at.done();
    }
  });

  test("a party known by its record alone, with no capabilities: New thread warns of nothing", async () => {
    const at = drawWithParties(
      plannerAgent({ capabilities: [], from_record: true, state: "unresponsive" })
    );
    const user = userEvent.setup();
    try {
      await partiesDrawn();
      await user.click(option(PLANNER_SESSION) as HTMLElement);
      await user.type(messageField(), WORDS);
      expect(panel()?.textContent).not.toContain(MESSAGE_WORDS.no_delivery);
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
      await partiesDrawn();
      await user.click(option(PLANNER_ROLE) as HTMLElement);
      await user.type(messageField(), WORDS);
      expect(panel()?.textContent, "an agent that takes messages is warned of").not.toContain(
        MESSAGE_WORDS.no_delivery
      );
      await user.click(sendButton());
      expect(create.mock.calls.map((call) => call.slice(0, 2)) as unknown[]).toEqual([
        [KEY, { body: WORDS, delivery: "steer", target: PLANNER_ROLE }],
      ]);
      await waitFor(() => expect(heldNotDisabled(messageField(), "Message")).toBe(true));
      expect(sendButton()).toHaveTextContent(MESSAGE_WORDS.sending);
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
      await partiesDrawn();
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
      await partiesDrawn();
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
      await partiesDrawn();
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
      await user.click(inPanel().getByRole("button", { name: MESSAGE_WORDS.retry }));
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
      await partiesDrawn();
      await user.click(option(STOPPED_ROLE) as HTMLElement);
      await user.type(messageField(), WORDS);
      await user.click(sendButton());
      expect(await inPanel().findByRole("alert")).toHaveTextContent(MESSAGE_WORDS.message_not_sent);
      expect(messageField().value, "the refusal took the reader's words").toBe(WORDS);
    } finally {
      create.mockRestore();
      at.done();
    }
  });

  test("sent: the stored message is handed on once, and the box is empty", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    const create = spyOn(api, "createMessage").mockResolvedValue(CREATED as never);
    try {
      await partiesDrawn();
      await user.click(option(STOPPED_ROLE) as HTMLElement);
      await user.type(messageField(), WORDS);
      await user.click(sendButton());
      await waitFor(() => expect(at.onSent.mock.calls).toEqual([[CREATED]]));
      expect(messageField()).toHaveValue("");
    } finally {
      create.mockRestore();
      at.done();
    }
  });

  test.each([
    ["Send", "button", MESSAGE_WORDS.send, "{Enter}"],
    ["the message box", "textbox", MESSAGE_WORDS.box, "{Meta>}{Enter}{/Meta}"],
  ] as const)(
    "a press on %s keeps the focus there while the message is sent",
    async (_where, role, name, press) => {
      const at = drawWithParties();
      const user = userEvent.setup();
      const answered = Promise.withResolvers<Message>();
      const create = spyOn(api, "createMessage").mockReturnValue(answered.promise);
      try {
        await partiesDrawn();
        await user.click(option(PLANNER_ROLE) as HTMLElement);
        await user.type(messageField(), WORDS);
        await pressHeld(user, inPanel().getByRole(role, { name }), {
          name,
          press,
          sent: () => create.mock.calls.length,
        });
        expect(sendButton()).toHaveTextContent(MESSAGE_WORDS.sending);
      } finally {
        await act(async () => answered.resolve(CREATED));
        create.mockRestore();
        at.done();
      }
    }
  );

  test("Escape in the message box goes no further while its send is held, and goes on once it is answered", async () => {
    const at = drawWithParties();
    const user = userEvent.setup();
    const answered = Promise.withResolvers<Message>();
    const create = spyOn(api, "createMessage").mockReturnValue(answered.promise);
    const heard = mock((_event: KeyboardEvent) => undefined);
    const listen = (event: KeyboardEvent) => {
      if (event.key === "Escape") heard(event);
    };
    document.body.addEventListener("keydown", listen);
    try {
      await partiesDrawn();
      await user.click(option(PLANNER_ROLE) as HTMLElement);
      await user.type(messageField(), WORDS);
      await user.keyboard("{Meta>}{Enter}{/Meta}");
      await waitFor(() => expect(sendButton()).toHaveTextContent(MESSAGE_WORDS.sending));
      await user.keyboard("{Escape}");
      expect(heard).not.toHaveBeenCalled();
      expect(messageField()).toHaveFocus();
      await act(async () => answered.resolve(CREATED));
      await waitFor(() => expect(sendButton()).toHaveTextContent(MESSAGE_WORDS.send));
      await user.keyboard("{Escape}");
      expect(heard).toHaveBeenCalledTimes(1);
    } finally {
      document.body.removeEventListener("keydown", listen);
      answered.resolve(CREATED);
      create.mockRestore();
      at.done();
    }
  });
});
