import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { realClock, tick } from "../../__tests__/fake-clock";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { answerAskAnswers, answerAskStates } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import type { Result } from "../../api/paths";
import type { Ask } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SECOND_PRESS_MS } from "../writes/second-press";
import { AskCard } from "./AskCard";
import {
  answeredAsk,
  firstAnswer,
  installAskCardApiMocks,
  renderCard,
  thread,
} from "./ask-card-fixture";

pressEachControlAtItsOwnPlace();

beforeAll(async () => {
  await warmMarkdownRenderer();
});

installAskCardApiMocks();

function reopenedWrite(ask: Ask): Result<"/api/v2/asks/{id}/state", "put"> {
  return {
    ...ask,
    document: null,
    issue: { assignee: "alice", key: "CORE-1", title: "Release planning" },
    kind: "question",
    last_reply: null,
    opened_event_id: ask.opened_event_id ?? 1,
    priority: null,
    ref: "dispatch://CORE-1/ask/ask-1",
    state: "open",
    urgency: "med",
    waiting_on: "human",
  };
}

test("the Change answer form offers Take back answer, which opens the ask again with the words kept", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const sent: { body: unknown; id: string }[] = [];
  answerAskStates().mockImplementation(async (id, body) => {
    sent.push({ body, id });
    return reopenedWrite(reopened);
  });
  const reads = spyOn(api, "getAsk").mockResolvedValue(
    thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
  );
  let ended = 0;
  const { view } = renderCard(
    <AskCard
      ask={before}
      initialThread={thread(before)}
      mode="change"
      onChangeEnd={() => {
        ended += 1;
      }}
    />
  );
  try {
    await view.findByRole("button", { name: "Save answer" });
    await user.click(view.getByRole("button", { name: "Take back answer" }));

    await waitFor(() =>
      expect(sent).toEqual([
        { body: { expected_answer_at: firstAnswer.at, state: "open" }, id: "ask-1" },
      ])
    );
    await waitFor(() => expect(ended).toBe(1));
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});

test("the Change answer form holds Take back answer busy for the second after a refused Save answer settles, a press in it takes nothing back, and a press as the second ends takes the answer back", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const refusal = Promise.withResolvers<Ask>();
  const answers = answerAskAnswers().mockReturnValue(refusal.promise);
  const states = answerAskStates().mockResolvedValue(reopenedWrite(reopened));
  const reads = spyOn(api, "getAsk").mockResolvedValue(thread(before));
  const { view } = renderCard(
    <AskCard ask={before} initialThread={thread(before)} mode="change" />
  );
  const takeBack = () => view.getByRole("button", { name: "Take back answer" });
  try {
    await tick(50);
    await user.click(view.getByRole("radio", { name: "Hold" }));
    await user.click(view.getByRole("button", { name: "Save answer" }));
    await tick(0);
    expect(answers).toHaveBeenCalledTimes(1);
    await act(async () =>
      refusal.reject(new ApiError(409, { error: "Dispatch refused this answer." }))
    );
    const heldFrom = performance.now();
    await tick(0);
    expect(view.getByRole("button", { name: "Save answer" })).toBeTruthy();
    expect(takeBack(), "Take back reads busy in the second after the refusal").toHaveAttribute(
      "aria-busy",
      "true"
    );
    expect(takeBack()).toHaveAttribute("aria-disabled", "true");
    await user.click(takeBack());
    await tick(0);
    expect(states, "a press on the held Take back takes nothing back").not.toHaveBeenCalled();

    await tick(heldFrom + SECOND_PRESS_MS - 10 - performance.now());
    expect(takeBack(), "Take back is held until the second ends").toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await tick(20);
    expect(takeBack()).not.toHaveAttribute("aria-disabled");
    expect(takeBack()).not.toHaveAttribute("aria-busy");
    await user.click(takeBack());
    await tick(0);
    expect(states).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    view.unmount();
    reads.mockRestore();
  }
});

test("Take back answer from the Change answer form keeps the words written there as the open ask's draft", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  answerAskStates().mockResolvedValue(reopenedWrite(reopened));
  const reads = spyOn(api, "getAsk").mockResolvedValue(
    thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
  );
  const { view } = renderCard(
    <AskCard ask={before} initialThread={thread(before)} mode="change" />
  );
  try {
    await view.findByRole("button", { name: "Save answer" });
    const field = view.container.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
    if (field === null) throw new Error("the Change answer form drew no answer field");
    await user.clear(field);
    await user.type(field, "First note, and hold until the audit lands.");
    await user.click(view.getByRole("button", { name: "Take back answer" }));

    await waitFor(() =>
      expect(view.queryByRole("button", { name: "Save answer" })).not.toBeInTheDocument()
    );
    expect(view.container.querySelector("[data-ask-answer]")).toHaveValue(
      "First note, and hold until the audit lands."
    );
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});

test("while Take back answer is out, the Change answer form holds Save answer and sends no answer", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const result = Promise.withResolvers<Result<"/api/v2/asks/{id}/state", "put">>();
  answerAskStates().mockReturnValue(result.promise);
  const answers = answerAskAnswers();
  const reads = spyOn(api, "getAsk").mockResolvedValue(
    thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }])
  );
  const { view } = renderCard(
    <AskCard ask={before} initialThread={thread(before)} mode="change" />
  );
  try {
    await view.findByRole("button", { name: "Save answer" });
    await user.click(view.getByRole("radio", { name: "Hold" }));
    await user.click(view.getByRole("button", { name: "Take back answer" }));
    await view.findByRole("button", { name: /Taking back/ });

    const save = view.getByRole("button", { name: "Save answer" });
    await user.click(save);
    expect(answers).not.toHaveBeenCalled();
    expect(save).toHaveAttribute("aria-disabled", "true");

    result.resolve(reopenedWrite(reopened));
    await waitFor(() =>
      expect(view.queryByRole("button", { name: "Save answer" })).not.toBeInTheDocument()
    );
    expect(answers).not.toHaveBeenCalled();
  } finally {
    result.resolve(reopenedWrite(reopened));
    view.unmount();
    reads.mockRestore();
  }
});

test("a take-back made in another view closes the Change answer form and keeps its words as the open ask's draft", async () => {
  const user = userEvent.setup();
  const before = answeredAsk();
  const reopened = answeredAsk({ answer: null, state: "open" });
  const withdrawn = thread(reopened, [{ ...firstAnswer, withdrawn_at: "2026-10-08T01:30:00Z" }]);
  const reads = spyOn(api, "getAsk").mockResolvedValue(withdrawn);
  let ended = 0;
  const { queryClient, view } = renderCard(
    <AskCard
      ask={before}
      initialThread={thread(before)}
      mode="change"
      onChangeEnd={() => {
        ended += 1;
      }}
    />
  );
  try {
    await view.findByRole("button", { name: "Save answer" });
    const field = view.container.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
    if (field === null) throw new Error("the Change answer form drew no answer field");
    await user.clear(field);
    await user.type(field, "Hold until the audit lands.");

    act(() => {
      queryClient.setQueryData(["ask-thread", before.id], withdrawn);
    });

    await waitFor(() =>
      expect(view.queryByRole("button", { name: "Save answer" })).not.toBeInTheDocument()
    );
    await waitFor(() => expect(ended).toBe(1));
    const open = view.container.querySelector("[data-ask-answer]");
    expect(open).toHaveValue("Hold until the audit lands.");
    expect(document.activeElement).toBe(open);
  } finally {
    view.unmount();
    reads.mockRestore();
  }
});

test("the Change answer form draws no Clear selection: Take back answer is how an answer goes", async () => {
  const before = answeredAsk();
  const { view } = renderCard(
    <AskCard ask={before} initialThread={thread(before)} mode="change" />
  );
  try {
    await view.findByRole("button", { name: "Save answer" });
    expect(view.queryByRole("button", { name: "Clear selection" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("someone else's answer opened for change offers no Take back answer", async () => {
  const theirs = answeredAsk({ answer: { ...firstAnswer, user: "bob" } });
  const { view } = renderCard(
    <AskCard ask={theirs} initialThread={thread(theirs)} mode="change" />
  );
  try {
    await waitFor(() => expect(view.container.textContent).not.toBe(""));
    expect(view.queryByRole("button", { name: "Take back answer" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});
