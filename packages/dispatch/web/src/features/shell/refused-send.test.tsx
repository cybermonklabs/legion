import {
  afterEach,
  beforeAll,
  beforeEach,
  expect,
  type Mock,
  mock,
  onTestFinished,
  spyOn,
  test,
} from "bun:test";
import type { AgentStateRow, Ask } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { statesOf } from "../../__tests__/registry-states";
import {
  architectureTree,
  issueCollaborators,
  plannerAgent,
  searchResponse,
} from "../../__tests__/search-fixture";
import { answerAskAnswers, answerIssueComments } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { KeymapProvider } from "../../components/KeymapProvider";
import { MentionComposer } from "../conversation/MentionComposer";
import { type PreparedSend, useComposerSend } from "../conversation/useComposerSend";
import { AskCard } from "../inbox/AskCard";
import { answeredAsk, installAskCardApiMocks, openAsk, thread } from "../inbox/ask-card-fixture";
import { comment } from "../margin/margin-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { DOCUMENT_PLACE, holdKeysOfALostText } from "./typing-hold";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

let stop: () => void;
let getAsk: Mock<typeof api.getAsk>;
beforeEach(() => {
  stop = holdKeysOfALostText();
  getAsk = spyOn(api, "getAsk").mockResolvedValue(thread(answeredAsk({ options: null })));
});
afterEach(() => {
  stop();
  getAsk.mockRestore();
  document.body.replaceChildren();
  window.localStorage.clear();
});

const REFUSED = new ApiError(400, { code: "INVALID_ARGUMENT", error: "The write was refused." });

function inADocument(form: ReactNode) {
  const place = document.body.appendChild(document.createElement("section"));
  place.setAttribute(DOCUMENT_PLACE, "artifact-1");
  const text = place.appendChild(document.createElement("div"));
  text.className = "ProseMirror";
  text.contentEditable = "true";
  const container = text.appendChild(document.createElement("div"));
  container.contentEditable = "false";
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>{form}</KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>,
    { container }
  );
  return { goes: () => act(() => text.remove()) };
}

async function settledTasks(): Promise<void> {
  for (let task = 0; task < 5; task += 1) await new Promise((resolve) => setTimeout(resolve, 0));
}

function nextKeyIsHeld(): boolean {
  const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "2" });
  (document.activeElement ?? document.body).dispatchEvent(event);
  return event.defaultPrevented;
}

interface Form {
  readonly name: string;
  readonly draw: () => ReactNode;
  readonly field: () => Promise<HTMLElement>;
  readonly answers: () => { mockReturnValue(answer: Promise<never>): unknown };
  readonly lands: unknown;
  readonly send: string;
}

const MOD_ENTER = "{Control>}{Enter}{/Control}";

const settled = answeredAsk({ options: null });

const card = (ask: Ask) => (
  <AskCard ask={ask} frame="block" initialThread={thread(ask)} thread="collapsed" />
);

const THREAD_REPLY: Form = {
  answers: answerIssueComments as unknown as Form["answers"],
  draw: () => (
    <MentionComposer
      box="inbox-thread-reply"
      inline
      kind="comment"
      mutationKey={["reply", "comment-1"]}
      onClose={() => {}}
      onSent={() => {}}
      owner={{ issueKey: "CORE-1", kind: "issue" }}
      replyTo={{
        actor: { id: "bob", kind: "user" },
        excerpt: "",
        id: "comment-1",
        parentKind: "comment",
      }}
      standing
    />
  ),
  field: () => screen.findByRole("textbox", { name: "Reply" }),
  lands: comment,
  name: "a reply in a thread",
  send: MOD_ENTER,
};

const FORMS: readonly Form[] = [
  {
    answers: answerAskAnswers as unknown as Form["answers"],
    draw: () => card(openAsk({ options: null })),
    field: () => screen.findByRole("textbox", { name: "Reply or answer" }),
    lands: settled,
    name: "an answer",
    send: "{Control>}{Shift>}{Enter}{/Shift}{/Control}",
  },
  {
    answers: answerIssueComments as unknown as Form["answers"],
    draw: () => card(openAsk({ options: null })),
    field: () => screen.findByRole("textbox", { name: "Reply or answer" }),
    lands: comment,
    name: "a reply on an open question",
    send: MOD_ENTER,
  },
  {
    answers: answerIssueComments as unknown as Form["answers"],
    draw: () => card(settled),
    field: async () => {
      await userEvent.click(await screen.findByRole("button", { name: "Write a reply" }));
      return screen.findByRole("textbox", { name: "Reply" });
    },
    lands: comment,
    name: "a reply to a question",
    send: MOD_ENTER,
  },
  THREAD_REPLY,
];

for (const { answers, draw, field, lands, name, send: keys } of FORMS) {
  const typeIn = async (text: string) => {
    const user = userEvent.setup();
    const drawn = inADocument(draw());
    const box = await field();
    await user.click(box);
    if (text !== "") await user.keyboard(text);
    expect(document.activeElement).toBe(box);
    return { ...drawn, box, send: () => user.keyboard(keys) };
  };

  test(`${name} that its form refuses holds the keys once the document goes`, async () => {
    const { goes, send } = await typeIn("");
    await send();
    goes();
    expect(nextKeyIsHeld()).toBe(true);
  });

  for (const first of ["the refusal", "the document"] as const) {
    test(`${name} that Dispatch refuses holds the keys once the document has gone, where ${first} goes first`, async () => {
      const sent = Promise.withResolvers<never>();
      const calls = answers();
      calls.mockReturnValue(sent.promise);
      const { box, goes, send } = await typeIn("Both of them");
      await send();
      await waitFor(() => expect(calls).toHaveBeenCalledTimes(1));
      if (first === "the document") goes();
      await act(async () => sent.reject(REFUSED));
      if (first === "the refusal") {
        await waitFor(() => expect(box).not.toHaveAttribute("readonly"));
        goes();
      }
      expect(nextKeyIsHeld()).toBe(true);
    });
  }

  test(`the first key after ${name} that Dispatch took acts on the page`, async () => {
    const sent = Promise.withResolvers<never>();
    const calls = answers();
    calls.mockReturnValue(sent.promise);
    const { goes, send } = await typeIn("Both of them");
    await send();
    await waitFor(() => expect(calls).toHaveBeenCalledTimes(1));
    await act(async () => sent.resolve(lands as never));
    goes();
    expect(nextKeyIsHeld()).toBe(false);
  });
}

test("a name that is picked with Enter in a reply is no send", async () => {
  const mocks = [
    spyOn(api, "listUsers").mockResolvedValue([]),
    spyOn(api, "listAgents").mockResolvedValue([plannerAgent()]),
    spyOn(api, "search").mockResolvedValue(searchResponse([])),
    spyOn(api, "getArchitecture").mockResolvedValue(architectureTree()),
    spyOn(api, "getIssueCollaborators").mockResolvedValue(issueCollaborators()),
  ];
  onTestFinished(() => {
    for (const mock of mocks) mock.mockRestore();
  });
  const user = userEvent.setup();
  const { goes } = inADocument(THREAD_REPLY.draw());
  const box = await THREAD_REPLY.field();
  await user.click(box);
  await user.keyboard("@pla");
  await screen.findAllByRole("option");
  await user.keyboard("{Enter}");
  await waitFor(() => expect(screen.queryAllByRole("option")).toEqual([]));
  expect(document.activeElement, "the person writes on").toBe(box);
  goes();
  expect(nextKeyIsHeld()).toBe(true);
});

for (const { ends, held, name } of [
  { ends: "refuses", held: true, name: "holds the keys once that read is refused" },
  { ends: "answers", held: false, name: "lets the first key act once it is sent" },
] as const) {
  test(`a reply whose write waits for the state of the agent that it names ${name}`, async () => {
    const state = Promise.withResolvers<AgentStateRow[]>();
    const states = spyOn(api, "listAgentStates").mockReturnValue(state.promise);
    onTestFinished(() => states.mockRestore());
    const writes = answerIssueComments();
    writes.mockResolvedValue(comment);
    const user = userEvent.setup();
    const { goes } = inADocument(THREAD_REPLY.draw());
    await user.click(await THREAD_REPLY.field());
    await user.paste("[@Planner](dispatch://agent/A) please look.");
    await user.keyboard("{Control>}{Enter}{/Control}");
    await waitFor(() => expect(states).toHaveBeenCalled());
    goes();
    await act(async () => {
      if (ends === "refuses") {
        state.reject(new ApiError(503, { code: "ENVOY_UNAVAILABLE", error: "Unavailable." }));
      } else {
        state.resolve(await statesOf([plannerAgent({ session_id: "A" })])(["A"], []));
      }
    });
    if (ends === "answers") await waitFor(() => expect(writes).toHaveBeenCalledTimes(1));
    await act(settledTasks);
    expect(nextKeyIsHeld()).toBe(held);
  });
}

test("a reply whose form finds nothing to send after its reads holds the keys once the document has gone", async () => {
  const prepared = Promise.withResolvers<PreparedSend | undefined>();
  const prepare = mock(() => prepared.promise);
  function Reply(): ReactNode {
    const outgoing = useComposerSend(["reply", "comment-1"], {
      landed: () => {},
      refused: () => {},
    });
    return (
      <textarea
        aria-label="Reply"
        onKeyDown={({ key }) => {
          if (key === "Enter") outgoing.send(() => prepare);
        }}
      />
    );
  }
  const user = userEvent.setup();
  const { goes } = inADocument(<Reply />);
  await user.click(screen.getByRole("textbox", { name: "Reply" }));
  await user.keyboard("{Control>}{Enter}{/Control}");
  await waitFor(() => expect(prepare).toHaveBeenCalledTimes(1));
  goes();
  await act(async () => prepared.resolve(undefined));
  await act(settledTasks);
  expect(nextKeyIsHeld()).toBe(true);
});
