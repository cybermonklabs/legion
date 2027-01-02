import { expect, jest } from "bun:test";
import type { Issue, UpdateIssueInput } from "@legion/contracts";
import type { QueryClient } from "@tanstack/react-query";
import { act, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { ApiError, NetworkError } from "../api/client";
import { realClock, tick } from "./fake-clock";
import type { answerIssuePatches } from "./send-answers";
import { stopTheLateWrite } from "./stop-late-write";
import { userOnFakeClock } from "./user";

export const SECOND_SAVES = ["lands", "is refused", "gets no answer"] as const;

export type SecondSave =
  | (typeof SECOND_SAVES)[number]
  | "is refused for good"
  | "meets an issue closed since";

const FINAL_CODES: Record<SavingBox["field"], string> = {
  due_date: "DUE_DATE_INPUT",
  repo: "PRECONDITION_FAILED",
  title: "CAP_EXCEEDED",
};

export interface SavingBox {
  readonly answer: (input: UpdateIssueInput) => Issue;
  readonly client: QueryClient;
  readonly close?: () => void;
  readonly field: "due_date" | "repo" | "title";
  readonly line: () => HTMLElement;
  readonly patch: ReturnType<typeof answerIssuePatches>;
  readonly type: (user: UserEvent, value: string) => Promise<void>;
  readonly values: readonly [string, string];
}

function refusal(code = "REVISION_CONFLICT"): ApiError {
  return new ApiError(409, { code, error: "the issue changed" });
}

export async function pressRetryBesideSavingBox(
  { answer, client, close, field, line, patch, type, values: [refused, typed] }: SavingBox,
  second: SecondSave,
  reach: (user: UserEvent, retry: HTMLElement) => Promise<void> = (user, retry) => user.click(retry)
): Promise<void> {
  const sent = () => patch.mock.calls.map(([, input]) => input);
  const save = Promise.withResolvers<Issue>();
  patch.mockImplementationOnce(() => Promise.reject(refusal()));
  const user = userEvent.setup();
  try {
    await type(user, refused);
    await user.keyboard("{Enter}");
    const retry = await waitFor(() => within(line()).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(retry).not.toHaveAttribute("aria-disabled"));
    expect(sent()).toEqual([{ [field]: refused }]);

    await type(user, typed);
    if (second === "gets no answer") {
      patch.mockRejectedValue(new NetworkError("/api/v1/issues", new TypeError("Failed to fetch")));
      jest.useFakeTimers();
      await reach(userOnFakeClock(), retry);
      await tick(1_000);
    } else {
      patch.mockImplementationOnce(() => save.promise);
      await reach(user, retry);
      await waitFor(() => expect(patch).toHaveBeenCalledTimes(2));
    }
    expect(document.activeElement, "the pressed Retry lost the focus while the save is out").toBe(
      retry
    );
    expect(retry, "Retry takes a press while the save is out").toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(line(), "the old failure is said of the new save").not.toHaveTextContent(
      "the issue changed"
    );

    if (second === "gets no answer") {
      await stopTheLateWrite(client);
    } else if (second === "is refused") {
      await act(async () => save.reject(refusal()));
    } else if (second === "is refused for good" || second === "meets an issue closed since") {
      await act(async () => {
        if (second === "is refused for good") return save.reject(refusal(FINAL_CODES[field]));
        close?.();
        save.reject(refusal("ISSUE_CLOSED"));
      });
      await waitFor(() => expect(retry).not.toBeInTheDocument());
      await act(() => new Promise((resolve) => setTimeout(resolve, 0)));
    } else {
      await act(async () => save.resolve(answer({ [field]: typed })));
      await waitFor(() => expect(retry).not.toBeInTheDocument());
      await act(() => new Promise((resolve) => setTimeout(resolve, 0)));
    }
    if (second !== "is refused" && second !== "gets no answer") {
      expect(document.activeElement, "Retry went and the focus fell to the page").not.toBe(
        document.body
      );
    } else {
      expect(document.activeElement, "Retry lost the focus as the save failed").toBe(retry);
      expect(retry, "Retry still refuses a press after the save failed").not.toHaveAttribute(
        "aria-disabled"
      );
    }
    const [, ...later] = sent();
    if (second !== "gets no answer") expect(later).toHaveLength(1);
    expect(new Set(later.map((input) => JSON.stringify(input)))).toEqual(
      new Set([JSON.stringify({ [field]: typed })])
    );
  } finally {
    if (second === "gets no answer") realClock();
  }
}
