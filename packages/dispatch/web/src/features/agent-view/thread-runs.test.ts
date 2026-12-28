import { expect, spyOn, test } from "bun:test";
import type { AgentStreamFrame } from "@legion/contracts";

import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "./conversation";
import { callMember, RunsStore, threadRuns } from "./thread-runs";

function readingTurns(calls: number): AgentStreamFrame[] {
  return Array.from({ length: calls }, (_, index) => ({
    kind: "message",
    message: {
      at: index + 1,
      id: `a${index}`,
      parts: [
        {
          argsText: "{}",
          kind: "read",
          toolCallId: `r${index}`,
          toolName: "read",
          type: "tool-call",
        },
      ],
      role: "assistant",
      streaming: false,
    },
    seq: index + 1,
    v: 1,
  }));
}

test("the members of a run read whether it is open from one reading of the run, however many they are", () => {
  const calls = 400;
  const messages = toThreadMessages(applyFrames(EMPTY_CONVERSATION, readingTurns(calls)));
  const store = new RunsStore();
  store.take(threadRuns(messages), messages);
  const has = spyOn(Set.prototype, "has");
  try {
    const views = Array.from({ length: calls }, (_, index) =>
      store.view(callMember(`a${index}`, `r${index}`))
    );
    expect(views.filter((view) => view?.open === false)).toHaveLength(calls);
    expect(has.mock.calls.length).toBeLessThanOrEqual(calls);
  } finally {
    has.mockRestore();
  }
});
