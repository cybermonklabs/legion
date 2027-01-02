import { afterEach, expect, jest, test } from "bun:test";
import {
  type Message,
  type MessageDelivery,
  type MessageRead,
  NO_LIVE_SESSION,
} from "@legion/contracts";
import type { AgentStreamSettingsReported } from "@legion/contracts/agent-stream";
import { act, type RenderHookResult, renderHook } from "@testing-library/react";
import { useMemo } from "react";
import { agentRow, movedMessage } from "../../__tests__/comment-fixture";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { messageDeliveryFields } from "../agents/delivery-fixture";
import {
  type SessionSwitch,
  type SwitchRequest,
  type SwitchStatus,
  typedSwitch,
  useSessionSwitch,
} from "./use-session-switch";

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const MODEL_B: SwitchRequest = { kind: "model", value: "anthropic/model-b" };
const HIGH: SwitchRequest = { kind: "thinking", value: "high" };
const NO_ANSWER =
  "No answer came from the session within 30 seconds. The header shows the model and thinking level the session last reported.";

afterEach(() => {
  jest.useRealTimers();
});

function attempt(overrides: Partial<MessageDelivery> = {}): MessageDelivery {
  return {
    ...messageDeliveryFields(),
    attempt: 1,
    created_at: "2026-10-25T10:00:00Z",
    delivery: "steer",
    envelope_id: "envelope-1",
    error: null,
    message_id: "s1",
    reply_id: null,
    session_id: SESSION,
    state: "sent",
    ...overrides,
  };
}

function switchMessage(id: string, body: string, deliveries = [attempt()]): Message {
  return {
    author: { id: "sami", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-10-25T10:00:00Z",
    deliveries,
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: null,
    reply_block: null,
    target: `session:${SESSION}`,
  };
}

function reply(id: string, inReplyTo: string, body: string, author = SESSION): Message {
  return {
    author: author === SESSION ? { id: SESSION, kind: "session" } : { id: author, kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-10-25T10:00:01Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: inReplyTo,
    issue_key: null,
    reply_block: null,
    target: null,
  };
}

type SwitchHook = RenderHookResult<SessionSwitch, { thread: readonly MessageRead[] }>;

function renderSwitch(stored: readonly MessageRead[] = []): SwitchHook {
  return renderHook(
    ({ thread }) =>
      useSessionSwitch(
        SESSION,
        useMemo(() => thread.map(agentRow), [thread])
      ),
    { initialProps: { thread: stored } }
  );
}

async function pick(hook: SwitchHook, request: SwitchRequest, answer: Message): Promise<void> {
  await act(async () => {
    await hook.result.current.run(request, async () => movedMessage(answer));
  });
}

function words(text: string): SwitchStatus {
  return { words: text };
}

function answered(id: string, body: string): SwitchStatus {
  return {
    reply: {
      author: { id: SESSION, kind: "session" },
      body,
      id,
      questionDocument: undefined,
      tree: undefined,
    },
    words: "The session answered: ",
  };
}

test("a switch is pending until the session's reply, which it then quotes as a part of its own", async () => {
  const hook = renderSwitch();
  const sent = switchMessage("s1", "/model anthropic/model-b");
  await pick(hook, MODEL_B, sent);
  expect(hook.result.current.status).toEqual(words("Switching model to anthropic/model-b…"));
  expect(hook.result.current.pending).toBe(true);

  hook.rerender({ thread: [{ message: sent, replies: [reply("b1", "s1", "Why?", "bob")] }] });
  expect(hook.result.current.pending).toBe(true);

  const otherSession: Message = {
    ...reply("r0", "s1", "Model changed elsewhere."),
    author: { id: "other-session", kind: "session" },
  };
  hook.rerender({ thread: [{ message: sent, replies: [otherSession] }] });
  expect(hook.result.current.pending).toBe(true);

  hook.rerender({
    thread: [{ message: sent, replies: [reply("r1", "s1", "Model set to anthropic/model-b.")] }],
  });
  expect(hook.result.current.status).toEqual(answered("r1", "Model set to anthropic/model-b."));
  expect(hook.result.current.pending).toBe(false);
});

test("a change of an agent over ACP whose answer Dispatch lost points at the header alone", async () => {
  const hook = renderSwitch();
  await act(async () => {
    await hook.result.current.run({ ...HIGH, settable: true }, async () => null);
  });
  expect(hook.result.current.status).toEqual(
    words(
      "Dispatch lost the answer to the change. The header shows the model and thinking level the session last reported."
    )
  );
  expect(hook.result.current.pending).toBe(false);
});

test("a thinking level switch says which level it asked for", async () => {
  const hook = renderSwitch();
  await pick(hook, HIGH, switchMessage("s1", "/effort high"));
  expect(hook.result.current.status).toEqual(words("Switching thinking level to high…"));
});

test("a reply already in the thread when Dispatch answers the send ends the switch", async () => {
  const sent = switchMessage("s1", "/model anthropic/model-b");
  const hook = renderSwitch([
    { message: sent, replies: [reply("r1", "s1", "Model set to anthropic/model-b.")] },
  ]);
  await pick(hook, MODEL_B, sent);
  expect(hook.result.current.status).toEqual(answered("r1", "Model set to anthropic/model-b."));
  expect(hook.result.current.pending).toBe(false);
});

test("a send Dispatch answers with a failed attempt ends at once, saying no answer came", async () => {
  const hook = renderSwitch();
  const failed = switchMessage("s1", "/model anthropic/model-b", [
    attempt({ envelope_id: null, error: NO_LIVE_SESSION, state: "failed" }),
  ]);
  await pick(hook, MODEL_B, failed);
  expect(hook.result.current.status).toEqual(
    words(`No answer came from the session: ${NO_LIVE_SESSION}`)
  );
  expect(hook.result.current.pending).toBe(false);

  hook.rerender({ thread: [{ message: failed, replies: [] }] });
  expect(hook.result.current.status).toEqual(
    words(`No answer came from the session: ${NO_LIVE_SESSION}`)
  );
});

test("a delivery the session's own error reply fails is the session's answer", async () => {
  const hook = renderSwitch();
  const sent = switchMessage("s1", "/model anthropic/model-b");
  await pick(hook, MODEL_B, sent);

  const failed = switchMessage("s1", "/model anthropic/model-b", [
    attempt({
      accepted_as: "user_turn",
      envelope_id: "envelope-1",
      error: "the session refused the attempt",
      state: "failed",
    }),
  ]);
  hook.rerender({ thread: [{ message: failed, replies: [] }] });
  expect(hook.result.current.status).toEqual(
    words("The session answered: the session refused the attempt")
  );
  expect(hook.result.current.pending).toBe(false);
});

test("a stored failure on an accepted delivery ends the switch in words that name no author", async () => {
  const hook = renderSwitch();
  const sent = switchMessage("s1", "/model anthropic/model-b");
  await pick(hook, MODEL_B, sent);

  const accepted = switchMessage("s1", "/model anthropic/model-b", [
    attempt({
      accepted_as: "user_turn",
      envelope_id: null,
      error: "listener closed",
      state: "failed",
    }),
  ]);
  hook.rerender({ thread: [{ message: accepted, replies: [] }] });
  expect(hook.result.current.status).toEqual(
    words("Accepted as a turn of the live conversation. The attempt failed: listener closed")
  );
  expect(hook.result.current.pending).toBe(false);
});

test("a send Dispatch answers with an accepted attempt that failed reads out the stored failure", async () => {
  const hook = renderSwitch();
  const failed = switchMessage("s1", "/model anthropic/model-b", [
    attempt({
      accepted_as: "user_turn",
      envelope_id: null,
      error: "the host refused the turn",
      state: "failed",
    }),
  ]);
  await pick(hook, MODEL_B, failed);
  expect(hook.result.current.status).toEqual(
    words(
      "Accepted as a turn of the live conversation. The attempt failed: the host refused the turn"
    )
  );
  expect(hook.result.current.pending).toBe(false);
});

test("the session's later reply replaces a stored failure on an accepted delivery", async () => {
  const hook = renderSwitch();
  const sent = switchMessage("s1", "/model anthropic/model-b");
  await pick(hook, MODEL_B, sent);

  const accepted = switchMessage("s1", "/model anthropic/model-b", [
    attempt({
      accepted_as: "user_turn",
      envelope_id: null,
      error: "listener closed",
      state: "failed",
    }),
  ]);
  hook.rerender({ thread: [{ message: accepted, replies: [] }] });
  expect(hook.result.current.status).toEqual(
    words("Accepted as a turn of the live conversation. The attempt failed: listener closed")
  );

  const answeredLater = switchMessage("s1", "/model anthropic/model-b", [
    attempt({ accepted_as: "user_turn", envelope_id: null, reply_id: "r1", state: "sent" }),
  ]);
  hook.rerender({
    thread: [
      { message: answeredLater, replies: [reply("r1", "s1", "Model set to anthropic/model-b.")] },
    ],
  });
  expect(hook.result.current.status).toEqual(answered("r1", "Model set to anthropic/model-b."));
  expect(hook.result.current.pending).toBe(false);
});

test("a send Dispatch answers with an accepted failure still takes the session's later reply", async () => {
  const hook = renderSwitch();
  const failed = switchMessage("s1", "/model anthropic/model-b", [
    attempt({
      accepted_as: "user_turn",
      envelope_id: null,
      error: "the host refused the turn",
      state: "failed",
    }),
  ]);
  await pick(hook, MODEL_B, failed);

  const answeredLater = switchMessage("s1", "/model anthropic/model-b", [
    attempt({ accepted_as: "user_turn", envelope_id: null, reply_id: "r1", state: "sent" }),
  ]);
  hook.rerender({
    thread: [
      { message: answeredLater, replies: [reply("r1", "s1", "Model set to anthropic/model-b.")] },
    ],
  });
  expect(hook.result.current.status).toEqual(answered("r1", "Model set to anthropic/model-b."));
  expect(hook.result.current.pending).toBe(false);
});

test("a stop that withdraws an accepted delivery replaces its stored failure", async () => {
  const hook = renderSwitch();
  const sent = switchMessage("s1", "/model anthropic/model-b");
  await pick(hook, MODEL_B, sent);

  const failedFields = {
    accepted_as: "user_turn",
    envelope_id: null,
    error: "listener closed",
    state: "failed",
  } as const;
  const failed = switchMessage("s1", "/model anthropic/model-b", [attempt(failedFields)]);
  hook.rerender({ thread: [{ message: failed, replies: [] }] });
  expect(hook.result.current.status).toEqual(
    words("Accepted as a turn of the live conversation. The attempt failed: listener closed")
  );

  const withdrawn = switchMessage("s1", "/model anthropic/model-b", [
    attempt({ ...failedFields, withdrawn_at: "2026-10-25T10:00:05Z" }),
  ]);
  hook.rerender({ thread: [{ message: withdrawn, replies: [] }] });
  expect(hook.result.current.status).toEqual(
    words("This message was withdrawn. The agent does not have it.")
  );
  expect(hook.result.current.pending).toBe(false);
});

test("a send Dispatch answers with a withdrawn attempt says a stop withdrew it", async () => {
  const hook = renderSwitch();
  const withdrawn = switchMessage("s1", "/model anthropic/model-b", [
    attempt({
      accepted_as: "user_turn",
      envelope_id: null,
      error: "listener closed",
      state: "failed",
      withdrawn_at: "2026-10-25T10:00:05Z",
    }),
  ]);
  await pick(hook, MODEL_B, withdrawn);
  expect(hook.result.current.status).toEqual(
    words("This message was withdrawn. The agent does not have it.")
  );
  expect(hook.result.current.pending).toBe(false);
});

test("a delivery Dispatch later fails itself ends the switch, saying no answer came", async () => {
  const hook = renderSwitch();
  const sent = switchMessage("s1", "/model anthropic/model-b");
  await pick(hook, MODEL_B, sent);

  const failed = switchMessage("s1", "/model anthropic/model-b", [
    attempt({ envelope_id: null, error: "no receipt from the session", state: "failed" }),
  ]);
  hook.rerender({ thread: [{ message: failed, replies: [] }] });
  expect(hook.result.current.status).toEqual(
    words("No answer came from the session: no receipt from the session")
  );
  expect(hook.result.current.pending).toBe(false);
});

test("no answer in 30 seconds from the send's answer ends the switch; a late reply replaces it", async () => {
  jest.useFakeTimers();
  const hook = renderSwitch();
  const sent = switchMessage("s1", "/model anthropic/model-b");
  await pick(hook, MODEL_B, sent);

  act(() => {
    jest.advanceTimersByTime(29_999);
  });
  expect(hook.result.current.pending).toBe(true);
  act(() => {
    jest.advanceTimersByTime(1);
  });
  expect(hook.result.current.status).toEqual(words(NO_ANSWER));
  expect(hook.result.current.pending).toBe(false);

  hook.rerender({
    thread: [{ message: sent, replies: [reply("r1", "s1", "Model set to anthropic/model-b.")] }],
  });
  expect(hook.result.current.status).toEqual(answered("r1", "Model set to anthropic/model-b."));
});

test("an earlier switch's late reply leaves a newer switch's status alone", async () => {
  jest.useFakeTimers();
  const hook = renderSwitch();
  const first = switchMessage("s1", "/model anthropic/model-b");
  await pick(hook, MODEL_B, first);
  act(() => {
    jest.advanceTimersByTime(30_000);
  });
  expect(hook.result.current.status).toEqual(words(NO_ANSWER));

  const second = switchMessage("s2", "/effort high");
  await pick(hook, HIGH, second);
  hook.rerender({
    thread: [
      { message: first, replies: [reply("r1", "s1", "Model set to anthropic/model-b.")] },
      { message: second, replies: [] },
    ],
  });
  expect(hook.result.current.status).toEqual(words("Switching thinking level to high…"));
  expect(hook.result.current.pending).toBe(true);

  act(() => {
    jest.advanceTimersByTime(29_999);
  });
  expect(hook.result.current.pending).toBe(true);

  hook.rerender({
    thread: [
      { message: first, replies: [reply("r1", "s1", "Model set to anthropic/model-b.")] },
      { message: second, replies: [reply("r2", "s2", "Thinking set to high.")] },
    ],
  });
  expect(hook.result.current.status).toEqual(answered("r2", "Thinking set to high."));
  expect(hook.result.current.pending).toBe(false);
});

test("a send Dispatch refuses drops the switch and hands the refusal back", async () => {
  const hook = renderSwitch();
  let refusal: unknown;
  await act(async () => {
    await hook.result.current
      .run(MODEL_B, async () => {
        throw new Error("only a person can send this");
      })
      .catch((error: unknown) => {
        refusal = error;
      });
  });
  expect(refusal).toEqual(new Error("only a person can send this"));
  expect(hook.result.current.status).toBeUndefined();
  expect(hook.result.current.pending).toBe(false);
});

const OFFERED: AgentStreamSettingsReported = {
  kind: "settings",
  model: "opus",
  models: ["default", "opus", "haiku"],
  reported: true,
  seq: 1,
  settable: true,
  thinking: { level: "default", levels: ["default", "low", "High"] },
  v: 1,
};

const UNREPORTED = { kind: "settings", reported: false, seq: 1, v: 1 } as const;

for (const [body, kind, value] of [
  ["/model haiku", "model", "haiku"],
  ["/effort low", "thinking", "low"],
  ["  /effort\thigh\n", "thinking", "High"],
] as const) {
  test(`${JSON.stringify(body)} changes the setting to a value that the agent offers`, () => {
    expect(typedSwitch(body, OFFERED)).toEqual({ kind, settable: true, value });
  });
}

for (const body of [
  "/model",
  "/effort low now",
  "Use /effort low.",
  "/models haiku",
  "//model x",
]) {
  test(`${JSON.stringify(body)} is words for the agent`, () => {
    expect(typedSwitch(body, OFFERED)).toBeUndefined();
  });
}

test("a switch for a session whose settings the page cannot set is words", () => {
  const { settable, ...plugin } = OFFERED;
  expect(settable).toBe(true);
  for (const settings of [plugin, UNREPORTED, undefined]) {
    expect(typedSwitch("/effort low", settings)).toBeUndefined();
  }
});

test("a value that the agent does not offer names what it offers", () => {
  expect(typedSwitch("/model gpt-9", OFFERED)).toEqual({
    notOffered: "Nothing was sent. The agent has no model gpt-9. It offers default, opus, haiku.",
  });
  expect(typedSwitch("/effort low", { ...OFFERED, thinking: null })).toEqual({
    notOffered: "Nothing was sent. The agent offers no thinking level to choose.",
  });
  const models = Array.from({ length: 23 }, (_, index) => `m${index}`);
  expect(typedSwitch("/model gpt-9", { ...OFFERED, models })).toEqual({
    notOffered: `Nothing was sent. The agent has no model gpt-9. It offers ${models.slice(0, 20).join(", ")} and 3 more.`,
  });
});
