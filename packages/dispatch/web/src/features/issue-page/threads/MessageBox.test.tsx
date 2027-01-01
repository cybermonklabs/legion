import {
  afterEach,
  beforeAll,
  beforeEach,
  describe,
  expect,
  jest,
  type Mock,
  spyOn,
  test,
} from "bun:test";
import type { MessageThreadPage } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { newQueryClient, signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { realClock, tick } from "../../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../../__tests__/frames";
import { pressHeld } from "../../../__tests__/held-press";
import { pressAsInputMethod } from "../../../__tests__/input-method-keys";
import { lateEndings, lostThenRefused } from "../../../__tests__/late-endings";
import { refusedBeforeKey } from "../../../__tests__/refused-before-key";
import { seedChunk, statesOf } from "../../../__tests__/registry-states";
import { plannerAgent } from "../../../__tests__/search-fixture";
import { userOnFakeClock } from "../../../__tests__/user";
import { ApiError, api } from "../../../api/client";
import type { Agent, Message } from "../../../api/types";
import { agentStatesQuery } from "../../refs/agent-registry";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { leftOpenBy, stoppedWriteNote } from "../../writes/keyed-write";
import { emulateChromiumFocusFixup } from "../chromium-focus-fixup";
import { CONTROL_LABELS } from "../page-words";
import messageCreatedBody from "./fixtures/message-created.json";
import messagesInBody from "./fixtures/messages-in.json";
import { answerThreads, drawThreads, KEY, stubWindow, threadsAt } from "./threads-view-fixture";

const MESSAGES = (messagesInBody as unknown as MessageThreadPage).threads ?? [];

function messageRoot(words: string) {
  const found = MESSAGES.find((row) => row.message.body.startsWith(words));
  if (found === undefined) throw new Error(`No message page of the fixtures holds "${words}".`);
  return found.message;
}

const ROOT = messageRoot("Can the list show");

const CREATED = messageCreatedBody as unknown as Message;

const WORDS = "Under the root.";

const FAILED_ATTEMPT = /records a failed attempt/i;

const box = (which: string) =>
  document.querySelector<HTMLElement>(`[data-thread-box="${which}"]`) ?? undefined;

async function openBoxes(user: UserEvent): Promise<void> {
  await waitFor(() => expect(box("foot")).toBeDefined());
  await user.click(
    within(
      document.querySelector<HTMLElement>(`[data-thread-entry="${ROOT.id}"]`) ?? document.body
    ).getByRole("button", { name: CONTROL_LABELS.reply })
  );
  await waitFor(() => expect(box(ROOT.id)).toBeDefined());
}

let states: Mock<typeof api.listAgentStates>;
beforeEach(() => {
  states = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
});
afterEach(() => {
  states.mockRestore();
});

function seedTarget(client: QueryClient, agents: Agent[]): void {
  seedChunk(client, [ROOT.target ?? ""], agents);
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

describe("the message boxes of an opened record (R10, R15)", () => {
  test("a live party that advertises no delivery mode: each message box of an opened record says that a send to it records a failed attempt, and the send goes as before", async () => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const answered = Promise.withResolvers<Message>();
    const create = spyOn(api, "createMessage").mockReturnValue(answered.promise as never);
    const client = signedInAsReader(newQueryClient());
    seedTarget(client, [plannerAgent({ capabilities: [] })]);
    const drawn = drawThreads(threadsAt(ROOT.id), { client });
    try {
      await openBoxes(user);
      for (const [where, which] of [
        ["at the foot", "foot"],
        ["under the root", ROOT.id],
      ] as const) {
        expect(
          box(which)?.textContent ?? "",
          `the box ${where} says nothing of a party that takes no message`
        ).toMatch(FAILED_ATTEMPT);
      }
      await user.type(
        within(box(ROOT.id) as HTMLElement).getByRole("textbox", { name: CONTROL_LABELS.reply }),
        WORDS
      );
      await user.click(
        within(box(ROOT.id) as HTMLElement).getByRole("button", { name: CONTROL_LABELS.send })
      );
      expect(create.mock.calls.map((call) => call.slice(0, 2)) as unknown[]).toEqual([
        [
          KEY,
          {
            body: WORDS,
            delivery: ROOT.deliveries?.[0]?.delivery,
            in_reply_to: ROOT.id,
            target: ROOT.target,
          },
        ],
      ]);
      expect(api.listAgents, "opening the record read the registry").not.toHaveBeenCalled();
      expect(states, "opening the record read the registry").not.toHaveBeenCalled();
      await act(async () => answered.resolve(CREATED));
      await waitFor(() => expect(box(ROOT.id), "the box stays once sent").toBeUndefined());
    } finally {
      answered.resolve(CREATED);
      create.mockRestore();
      drawn.done();
      window.restore();
    }
  });

  const SILENT: readonly (readonly [string, (client: QueryClient) => Promise<void> | void])[] = [
    [
      "the session that holds the thread's role advertises Send",
      (client) => seedTarget(client, [plannerAgent()]),
    ],
    [
      "the session that holds the thread's role is known by its record alone and lists no capabilities",
      (client) =>
        seedTarget(client, [
          plannerAgent({ capabilities: [], from_record: true, state: "unresponsive" }),
        ]),
    ],
    [
      "no listed session holds the thread's role, beside a listed session that takes no message",
      (client) => seedTarget(client, [plannerAgent({ capabilities: [], roles: [] })]),
    ],
    ["the registry was never read", () => undefined],
    [
      "the registry's last read failed, and the client keeps the rows of the read before, whose holder of the role takes no message",
      async (client) => {
        seedTarget(client, [plannerAgent({ capabilities: [] })]);
        states.mockRejectedValueOnce(new Error("The listener did not answer."));
        await client.prefetchQuery({ ...agentStatesQuery([ROOT.target ?? ""]), staleTime: 0 });
        states.mockClear();
      },
    ],
  ];
  for (const [registry, seed] of SILENT) {
    test(`no message box of an opened record warns where ${registry}`, async () => {
      const window = stubWindow(1440);
      answerThreads();
      const user = userEvent.setup();
      const client = signedInAsReader(newQueryClient());
      await seed(client);
      const drawn = drawThreads(threadsAt(ROOT.id), { client });
      try {
        await openBoxes(user);
        expect(
          document.querySelector("[data-thread-record]")?.textContent ?? "",
          "a box warned of a party that nothing shows takes no message"
        ).not.toMatch(FAILED_ATTEMPT);
        expect(api.listAgents, "opening the record read the registry").not.toHaveBeenCalled();
        expect(states, "opening the record read the registry").not.toHaveBeenCalled();
      } finally {
        drawn.done();
        window.restore();
      }
    });
  }
});

test.each([
  ["Send keeps the focus while the message is sent", "button", CONTROL_LABELS.send, "{Enter}"],
  [
    "a modified Enter in the message box keeps the focus in the box while the message is sent",
    "textbox",
    CONTROL_LABELS.reply,
    "{Meta>}{Enter}{/Meta}",
  ],
] as const)("%s", async (_title, role, name, press) => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const answer = Promise.withResolvers<Message>();
  const create = spyOn(api, "createMessage").mockReturnValue(answer.promise);
  const client = signedInAsReader(newQueryClient());
  const drawn = drawThreads(threadsAt(ROOT.id), { client });
  const stopFixup = emulateChromiumFocusFixup();
  try {
    await openBoxes(user);
    const composer = within(box(ROOT.id) as HTMLElement);
    await user.type(composer.getByRole("textbox", { name: CONTROL_LABELS.reply }), WORDS);
    await pressHeld(user, composer.getByRole(role, { name }), {
      name,
      press,
      sent: () => create.mock.calls.length,
    });
    expect(composer.getByRole("button", { name: "Sending…" })).toBeInTheDocument();
    await act(async () => answer.resolve(CREATED));
    await waitFor(() => expect(box(ROOT.id)).toBeUndefined());
    await afterFrameAndTasks();
    const replies = screen.getAllByRole("button", { name: CONTROL_LABELS.reply });
    expect<(Element | null)[]>(replies).toContain(document.activeElement);
  } finally {
    await act(async () => answer.resolve(CREATED));
    stopFixup();
    drawn.done();
    create.mockRestore();
    window.restore();
  }
});

test.each(
  (
    [
      ["reply under the root", ROOT.id, "your reply", "posted"],
      ["reply at the foot of the thread", "foot", "your reply", "posted"],
    ] as const
  ).flatMap(([sent, which, what, made]) =>
    lateEndings.map(([ending, { stopped }]) => [sent, ending, which, what, made, stopped] as const)
  )
)(
  "a %s %s says that it may be there and what its Retry does",
  async (_sent, _ending, which, what, made, stopped) => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const create = spyOn(api, "createMessage").mockRejectedValue(stopped);
    const drawn = drawThreads(threadsAt(ROOT.id), { client: signedInAsReader(newQueryClient()) });
    try {
      await openBoxes(user);
      const composer = within(box(which) as HTMLElement);
      await user.type(composer.getByRole("textbox"), WORDS);
      await user.keyboard("{Meta>}{Enter}{/Meta}");
      expect((await composer.findByRole("alert")).textContent).toBe(
        `${stoppedWriteNote(what, made, { method: "POST", stopped })}${CONTROL_LABELS.retry}`
      );
    } finally {
      drawn.done();
      create.mockRestore();
      window.restore();
    }
  }
);

test("Send of the same words keeps the doubt of a reply that may be there, and other words start without it", async () => {
  const window = stubWindow(1440);
  answerThreads();
  const create = spyOn(api, "createMessage").mockImplementation(
    lostThenRefused(`/api/v1/issues/${KEY}/messages`)
  );
  const drawn = drawThreads(threadsAt(ROOT.id), { client: signedInAsReader(newQueryClient()) });
  try {
    await openBoxes(userEvent.setup());
    const composer = within(box("foot") as HTMLElement);
    const field = composer.getByRole("textbox");
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const pressSend = async () => {
      await user.click(composer.getByRole("button", { name: CONTROL_LABELS.send }));
      await tick(2_000);
      return composer.getByRole("alert").textContent;
    };
    const doubt = `${stoppedWriteNote("your reply", "posted", {
      method: "POST",
      stopped: leftOpenBy(refusedBeforeKey(), "under-key"),
    })}${CONTROL_LABELS.retry}`;
    await user.type(field, WORDS);
    expect(await pressSend()).toBe(doubt);
    expect(create).toHaveBeenCalledTimes(2);

    expect(await pressSend()).toBe(doubt);
    expect(create).toHaveBeenCalledTimes(3);

    await user.type(field, " And more.");
    expect(await pressSend()).toBe(`${refusedBeforeKey().message}${CONTROL_LABELS.retry}`);
    expect(create).toHaveBeenCalledTimes(4);
  } finally {
    realClock();
    drawn.done();
    create.mockRestore();
    window.restore();
  }
});

test("Retry hands the focus on at its press", async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const answer = Promise.withResolvers<Message>();
  const create = spyOn(api, "createMessage")
    .mockRejectedValueOnce(new ApiError(403, { error: "Send refused." }))
    .mockReturnValue(answer.promise);
  const client = signedInAsReader(newQueryClient());
  const drawn = drawThreads(threadsAt(ROOT.id), { client });
  const stopFixup = emulateChromiumFocusFixup();
  try {
    await openBoxes(user);
    const composer = within(box(ROOT.id) as HTMLElement);
    await user.type(composer.getByRole("textbox", { name: CONTROL_LABELS.reply }), WORDS);
    await user.keyboard("{Meta>}{Enter}{/Meta}");
    const retry = await composer.findByRole("button", { name: CONTROL_LABELS.retry });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(create).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    expect(retry).not.toBeInTheDocument();
    const replies = screen.getAllByRole("button", { name: CONTROL_LABELS.reply });
    expect<(Element | null)[]>(replies).toContain(document.activeElement);

    act(() => composer.getByRole("button", { name: "Sending…" }).focus());
    await act(async () => answer.resolve(CREATED));
    await waitFor(() => expect(box(ROOT.id)).toBeUndefined());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(
      document.querySelector(`[data-entry-reply="${ROOT.id}"]`) ?? null
    );
  } finally {
    await act(async () => answer.resolve(CREATED));
    stopFixup();
    drawn.done();
    create.mockRestore();
    window.restore();
  }
});

test.each([
  ["under the root", ROOT.id],
  ["at the foot", "foot"],
] as const)(
  "Escape keeps focus in the message box %s while its send is held",
  async (_where, which) => {
    const window = stubWindow(1440);
    answerThreads();
    const user = userEvent.setup();
    const answer = Promise.withResolvers<Message>();
    const create = spyOn(api, "createMessage").mockReturnValue(answer.promise);
    const client = signedInAsReader(newQueryClient());
    const drawn = drawThreads(threadsAt(ROOT.id), { client });
    try {
      await openBoxes(user);
      const composer = within(box(which) as HTMLElement);
      const field = composer.getByRole("textbox");
      await user.type(field, WORDS);
      await user.keyboard("{Meta>}{Enter}{/Meta}");
      await waitFor(() =>
        expect(composer.getByRole("button", { name: "Sending…" })).toBeInTheDocument()
      );
      expect(create).toHaveBeenCalledTimes(1);
      expect(field).toHaveFocus();

      await user.keyboard("{Escape}");

      expect(field).toHaveFocus();
    } finally {
      await act(async () => answer.resolve(CREATED));
      drawn.done();
      create.mockRestore();
      window.restore();
    }
  }
);

test("an input method's Escape in the box under an entry leaves the box open, and a plain Escape leaves it", async () => {
  const window = stubWindow(1440);
  answerThreads();
  const user = userEvent.setup();
  const drawn = drawThreads(threadsAt(ROOT.id));
  try {
    await openBoxes(user);
    const field = within(box(ROOT.id) as HTMLElement).getByRole("textbox", {
      name: CONTROL_LABELS.reply,
    });
    expect(field, "the box under the root takes no caret").toHaveFocus();
    expect(
      pressAsInputMethod(field, "Escape", {
        beforePlain: () => {
          expect(box(ROOT.id), "an input method's Escape closed the box").toBeDefined();
          expect(field, "an input method's Escape took the caret out of the box").toHaveFocus();
        },
      })
    ).toEqual({ composing: true, plain: false, safari: true });
    expect(box(ROOT.id), "a plain Escape left the box open").toBeUndefined();
    expect(document.activeElement).toBe(
      document.querySelector(`[data-entry-reply="${ROOT.id}"]`) ?? null
    );
  } finally {
    drawn.done();
    window.restore();
  }
});
