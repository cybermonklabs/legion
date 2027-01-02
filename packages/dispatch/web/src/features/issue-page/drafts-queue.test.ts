import { expect, jest, test } from "bun:test";
import type { Issue, IssueDetails } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { realClock, tick } from "../../__tests__/fake-clock";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { ApiError, NetworkError } from "../../api/client";
import type { UserIssueState } from "../../api/types";
import { issue as marginIssue } from "../margin/margin-fixture";
import { narrowIssue } from "./issue-fixtures";
import {
  type DraftField,
  type IssueHeaderWrites,
  useIssueHeaderWrites,
} from "./useIssueHeaderWrites";

const issue: IssueDetails = { ...marginIssue, last_seq: 250, parent: null, route: null };

const state: UserIssueState = { last_read_seq: 0, pinned: false, pinned_items: [], seq: 0 };

const typed: Readonly<Record<DraftField, string>> = {
  parent: "CORE-2",
  route: "role:reviewer",
  title: "A title typed behind another save",
};

const fields: readonly DraftField[] = ["title", "route", "parent"];

type Outcome = "accepted" | "refused" | "unanswered";

const outcomes: readonly Outcome[] = ["accepted", "refused", "unanswered"];

const cases = fields.flatMap((front) =>
  fields
    .filter((second) => second !== front)
    .flatMap((second) => outcomes.map((outcome) => [front, second, outcome] as const))
);

function press(writes: IssueHeaderWrites, field: DraftField): void {
  const { drafts } = writes;
  if (field === "title") {
    drafts.writeTitle(typed.title);
    drafts.requestTitleSubmit();
  } else if (field === "route") {
    drafts.writeRoute(typed.route);
    drafts.requestRouteSubmit();
  } else {
    drafts.writeParent(typed.parent);
    drafts.requestParentSubmit();
  }
}

test.each(cases)(
  "a %s save, then a %s press, the first answered %s: the queued one is sent exactly once and the first keeps its draft and its own answer",
  async (front, second, outcome) => {
    const client = new QueryClient({
      defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
    });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const wrapper = ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children);
    const held = Promise.withResolvers<Issue>();
    let answered: IssueDetails = issue;
    const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) => {
      if (input[front] === undefined) {
        return narrowIssue({
          ...answered,
          parent: input.parent ?? answered.parent,
          route: input.route ?? answered.route,
          title: input.title ?? answered.title,
        });
      }
      if (outcome === "unanswered") {
        throw new NetworkError(`/api/v1/issues/${issue.key}`, new TypeError("Failed to fetch"));
      }
      return held.promise;
    });
    const sentOf = (field: DraftField) =>
      patchIssue.mock.calls.filter(([, input]) => input[field] !== undefined).length;
    jest.useFakeTimers();
    const hook = renderHook(() => useIssueHeaderWrites(issue, state), { wrapper });
    try {
      act(() => press(hook.result.current, front));
      await tick(500);
      expect(sentOf(front), `the ${front} did not leave`).toBeGreaterThanOrEqual(1);
      act(() => press(hook.result.current, second));
      await tick(500);
      expect(sentOf(second), `the ${second} left before the ${front} answered`).toBe(0);

      if (outcome === "unanswered") {
        await stopTheLateWrite(client);
      } else {
        await act(async () => {
          if (outcome === "accepted") {
            answered = { ...issue, [front]: typed[front] };
            held.resolve(narrowIssue(answered));
          } else {
            held.reject(new ApiError(422, { code: "INVALID", error: "Refused" }));
          }
          await held.promise.catch(() => undefined);
        });
      }
      await tick(5_000);
      expect(sentOf(second), `the queued ${second} was not sent`).toBe(1);
      const frontSends = sentOf(front);
      await tick(60_000);
      expect(sentOf(second), `the queued ${second} was sent again`).toBe(1);
      expect(sentOf(front), `the ${front} was sent again after its end`).toBe(frontSends);
      if (outcome !== "unanswered") expect(frontSends, `the ${front} was sent twice`).toBe(1);

      const writes = hook.result.current;
      expect(writes.drafts[front], `the ${front}'s draft`).toBe(typed[front]);
      expect(writes.fieldWrites[front].isError, `the ${front}'s own answer`).toBe(
        outcome !== "accepted"
      );
      expect(writes.fieldWrites[second].isError, `the ${second}'s own answer`).toBe(false);
    } finally {
      realClock();
      hook.unmount();
      patchIssue.mockRestore();
      client.clear();
    }
  }
);
