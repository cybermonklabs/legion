import { expect, test } from "bun:test";
import type { Issue, IssueDetails } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { settle } from "../../__tests__/fake-clock";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError } from "../../api/client";
import type { UserIssueState } from "../../api/types";
import { issue as marginIssue } from "../margin/margin-fixture";
import { narrowIssue } from "./issue-fixtures";
import {
  type DraftField,
  type IssueHeaderWrites,
  useIssueHeaderWrites,
} from "./useIssueHeaderWrites";

const issue: IssueDetails = {
  ...marginIssue,
  children: [],
  last_seq: 250,
  parent: null,
  route: null,
  status: "todo",
};

const state: UserIssueState = { last_read_seq: 0, pinned: false, pinned_items: [], seq: 0 };

const typed: Readonly<Record<DraftField, string>> = {
  parent: "CORE-2",
  route: "role:reviewer",
  title: "A title saved before the close",
};

const fields: DraftField[] = ["title", "route", "parent"];

const ends = {
  accepted: null,
  refused: new ApiError(422, { code: "INVALID", error: "Refused" }),
  "out of reach": new ApiError(404, { code: "ISSUE_NOT_FOUND", error: "No such issue" }),
} as const;

type End = keyof typeof ends;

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

function renderWrites(held: "status" | DraftField) {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) =>
    createElement(QueryClientProvider, { client }, children);
  const front = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) => {
    if (input[held] !== undefined) return front.promise;
    return narrowIssue({
      ...issue,
      parent: input.parent ?? issue.parent,
      route: input.route ?? issue.route,
      status: input.status ?? issue.status,
      title: input.title ?? issue.title,
    });
  });
  const sent = () => patchIssue.mock.calls.map(([, input]) => Object.keys(input).join());
  const hook = renderHook(({ shown }) => useIssueHeaderWrites(shown, state), {
    initialProps: { shown: issue },
    wrapper,
  });
  const end = () => {
    hook.unmount();
    patchIssue.mockRestore();
    client.clear();
  };
  return { end, front, hook, sent };
}

const behindAField = fields.flatMap((field) =>
  (Object.keys(ends) as End[]).map((end) => [field, end] as const)
);

test.each(behindAField)(
  "Close issue pressed while the %s is being saved, which is then %s",
  async (field, end) => {
    const { end: cleanUp, front, hook, sent } = renderWrites(field);
    try {
      act(() => press(hook.result.current, field));
      await waitFor(() => expect(sent()).toEqual([field]));
      act(() => hook.result.current.requestStatus("done"));
      await act(settle);
      expect(sent(), `the close left before the ${field}'s save ended`).toEqual([field]);
      expect(hook.result.current.pendingStatus, "the close is not kept").toBe("done");
      expect(hook.result.current.statusWrite.isPending, "the close is not kept").toBe(true);

      const refusal = ends[end];
      await act(async () => {
        if (refusal === null) front.resolve(narrowIssue({ ...issue, [field]: typed[field] }));
        else front.reject(refusal);
        await front.promise.catch(() => undefined);
      });
      if (end === "out of reach") {
        await waitFor(() => expect(hook.result.current.statusWrite.isPending).toBe(false));
        for (let turn = 0; turn < 3; turn += 1) await act(settle);
        expect(sent(), "the close was sent to an issue out of reach").toEqual([field]);
        expect(hook.result.current.pendingStatus).toBeUndefined();
      } else {
        await waitFor(() => expect(sent()).toEqual([field, "status"]));
        await waitFor(() => expect(hook.result.current.statusWrite.isPending).toBe(false));
        for (let turn = 0; turn < 3; turn += 1) await act(settle);
        expect(sent(), "the close was sent twice").toEqual([field, "status"]);
      }
    } finally {
      cleanUp();
    }
  }
);

test.each(behindAField)(
  "Close issue pressed while the %s is being saved, by a reader who then leaves the issue, and the save is %s",
  async (field, end) => {
    const { end: cleanUp, front, hook, sent } = renderWrites(field);
    try {
      act(() => press(hook.result.current, field));
      await waitFor(() => expect(sent()).toEqual([field]));
      act(() => hook.result.current.requestStatus("done"));
      await act(settle);
      hook.unmount();

      const refusal = ends[end];
      await act(async () => {
        if (refusal === null) front.resolve(narrowIssue({ ...issue, [field]: typed[field] }));
        else front.reject(refusal);
        await front.promise.catch(() => undefined);
      });
      if (end !== "out of reach") await waitFor(() => expect(sent()).toEqual([field, "status"]));
      for (let turn = 0; turn < 3; turn += 1) await act(settle);
      expect(sent(), "what left after the reader had gone").toEqual(
        end === "out of reach" ? [field] : [field, "status"]
      );
    } finally {
      cleanUp();
    }
  }
);

const closedElsewhere: IssueDetails = {
  ...issue,
  closed_at: "2026-09-12T10:00:00Z",
  status: "done",
};

test.each(fields)(
  "Reopen pressed while the %s is being saved and the issue was closed elsewhere is kept and goes once that save has ended",
  async (field) => {
    const { end: cleanUp, front, hook, sent } = renderWrites(field);
    try {
      act(() => press(hook.result.current, field));
      await waitFor(() => expect(sent()).toEqual([field]));
      hook.rerender({ shown: closedElsewhere });
      act(() => hook.result.current.requestStatus("backlog"));
      await act(settle);
      expect(sent(), `the reopen left before the ${field}'s save ended`).toEqual([field]);
      expect(hook.result.current.pendingStatus, "the reopen is not kept").toBe("backlog");
      expect(hook.result.current.statusWrite.isPending, "the reopen is not kept").toBe(true);

      await act(async () => {
        front.resolve(narrowIssue({ ...closedElsewhere, [field]: typed[field] }));
        await front.promise;
      });
      await waitFor(() => expect(sent()).toEqual([field, "status"]));
      await waitFor(() => expect(hook.result.current.statusWrite.isPending).toBe(false));
      for (let turn = 0; turn < 3; turn += 1) await act(settle);
      expect(sent(), "the reopen was sent twice").toEqual([field, "status"]);
    } finally {
      cleanUp();
    }
  }
);

test.each(fields)(
  "the %s saved while Close issue is being sent leaves once the close has ended",
  async (field) => {
    const { end: cleanUp, front, hook, sent } = renderWrites("status");
    try {
      act(() => hook.result.current.requestStatus("done"));
      await waitFor(() => expect(sent()).toEqual(["status"]));
      act(() => press(hook.result.current, field));
      await act(settle);
      expect(sent(), `the ${field} left before the close ended`).toEqual(["status"]);

      await act(async () => {
        front.resolve(narrowIssue({ ...issue, status: "done" }));
        await front.promise;
      });
      await waitFor(() => expect(sent()).toEqual(["status", field]));
      for (let turn = 0; turn < 3; turn += 1) await act(settle);
      expect(sent(), `the ${field} was sent twice`).toEqual(["status", field]);
    } finally {
      cleanUp();
    }
  }
);
