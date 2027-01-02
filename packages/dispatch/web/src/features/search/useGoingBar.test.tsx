import { expect, spyOn, test } from "bun:test";
import { act, renderHook, waitFor } from "@testing-library/react";

import { AnswerNotKeptError, ApiError, api, NetworkError } from "../../api/client";
import { type CardTrial, useGoingBar } from "./useGoingBar";

const lost = () =>
  new NetworkError("/api/v2/going-requests/going-1/cancellation", new TypeError("Failed to fetch"));

test.each([
  ["it was made", () => new ApiError(409, { code: "KEY_COMMITTED", error: "made" }), undefined],
  [
    "it is at work",
    () => new ApiError(409, { code: "KEY_IN_FLIGHT", error: "at work" }),
    undefined,
  ],
  [
    "no copy of its answer",
    () => new AnswerNotKeptError("ANSWER_NOT_KEPT", 200, "made"),
    undefined,
  ],
  ["nothing again", lost, true],
] as const)(
  "a stop whose first answer is lost is sent again under its key, and answered with %s it says stopFailed only when no stop is known",
  async (_answer, second, stopFailed) => {
    const made = Promise.withResolvers<never>();
    const create = spyOn(api, "createGoingRequest").mockReturnValue(made.promise);
    const cancel = spyOn(api, "cancelGoingRequest")
      .mockRejectedValueOnce(lost())
      .mockRejectedValueOnce(second());
    const words = "What waits on me?";
    const context = {
      block: "",
      blocks: [],
      issue: "",
      issues: [],
      path: "/",
      project: "CORE",
      selection: "",
      session: "",
    };
    const trial: CardTrial = {
      input: { current: { context, words } },
      login: "alice",
      project: "CORE",
      started: performance.now(),
      words,
    };
    const bar = renderHook(() => useGoingBar(trial));
    try {
      await waitFor(() => expect(create).toHaveBeenCalledTimes(1));
      act(() => void bar.result.current.stopAnswer());
      await act(async () => made.resolve({ id: "going-1" } as never));
      await waitFor(() => expect(cancel).toHaveBeenCalledTimes(2));
      await act(async () => {});
      const [first, again] = cancel.mock.calls.map(([, , bounds]) => bounds.key);
      expect(again).toBe(first as string);
      expect(bar.result.current.answer).toMatchObject({ state: "stopped" });
      expect(bar.result.current.answer.stopFailed).toBe(stopFailed);
    } finally {
      bar.unmount();
      create.mockRestore();
      cancel.mockRestore();
    }
  }
);
