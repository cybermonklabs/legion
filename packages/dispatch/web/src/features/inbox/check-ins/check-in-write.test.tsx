import { expect, mock, spyOn, test } from "bun:test";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { http } from "msw";
import type { ReactNode } from "react";

import { onFakeClock, tick } from "../../../__tests__/fake-clock";
import { answerRequests } from "../../../__tests__/network";
import { issueCheckInQuery } from "../../../api/check-ins";
import { api, type IssueCheckInPart, REQUEST_DEADLINE_MS } from "../../../api/client";
import { inboxThreadsQuery, issueQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import { issue } from "../../margin/margin-fixture";
import { writesOf } from "../../writes/useWrites";
import { useCheckInWrite } from "./check-in-write";

const checkIn = {
  id: "check-in-1",
  interval_hours: 4,
  mark: { kind: "", since: null },
  next_due_at: "2027-01-01T16:00:00.123456Z",
  now: "2027-01-01T12:00:00.000000Z",
  owner: "alice",
  prompt: "What is ready to ship?",
  session_id: "planner",
  session_title: "Release bot",
  state: "active",
  thread_id: "comment-1",
} as const;

function shownCheckInWrite(observeCheckIn = false) {
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const issueKey = issueQuery(issue.key).queryKey;
  const checkInKey = issueCheckInQuery(issue.key).queryKey;
  client.setQueryData(issueKey, issue);
  client.setQueryData(checkInKey, { check_in: checkIn });
  const hook = renderHook(
    () => {
      useQuery({ ...issueCheckInQuery(issue.key), enabled: observeCheckIn });
      return useCheckInWrite(issue.key);
    },
    {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  return { checkInKey, client, hook, issueKey };
}

test("a check-in save uses the returned part without merging or refreshing the issue", async () => {
  const sent: { body: unknown; key: string | null }[] = [];
  const changed = { ...checkIn, interval_hours: 2 } satisfies NonNullable<
    IssueCheckInPart["check_in"]
  >;
  answerRequests(
    http.patch(`/api/v2/issues/${issue.key}`, async ({ request }) => {
      sent.push({ body: await request.json(), key: request.headers.get("Idempotency-Key") });
      return Response.json({ ...issue, check_in: changed, status: "done", title: "Stale issue" });
    })
  );
  const { checkInKey, client, hook, issueKey } = shownCheckInWrite();
  try {
    await act(async () => {
      await expect(
        hook.result.current.mutateAsync({ change: { interval_hours: 2 }, kind: "interval" })
      ).resolves.toEqual({ check_in: changed });
    });
    expect(sent).toEqual([
      { body: { check_in: { interval_hours: 2 } }, key: expect.stringMatching(/\S/) },
    ]);
    expect(client.getQueryState(checkInKey)?.isInvalidated).toBe(true);
    expect(client.getQueryData<typeof issue>(issueKey)).toEqual(issue);
    expect(client.getQueryState(issueKey)?.isInvalidated).toBe(false);
  } finally {
    hook.unmount();
    client.clear();
  }
});

test.each(["a later read", "access eviction"] as const)(
  "the check-in saved before %s does not replace newer cache state when its answer arrives late",
  async (change) => {
    const started = Promise.withResolvers<void>();
    const delayed = Promise.withResolvers<Response>();
    answerRequests(
      http.patch(`/api/v2/issues/${issue.key}`, () => {
        started.resolve();
        return delayed.promise;
      }),
      http.get(`/api/v2/issues/${issue.key}`, () => Response.json({ ...issue, check_in: null }))
    );
    const { checkInKey, client, hook } = shownCheckInWrite();
    try {
      await act(async () => {
        const save = hook.result.current.mutateAsync({
          change: { interval_hours: 2 },
          kind: "interval",
        });
        await started.promise;
        if (change === "a later read") {
          await client.fetchQuery({ ...issueCheckInQuery(issue.key), staleTime: 0 });
        } else {
          client.removeQueries({ queryKey: checkInKey });
        }
        delayed.resolve(Response.json({ ...issue, check_in: { ...checkIn, interval_hours: 2 } }));
        await save;
      });
      expect(client.getQueryData<IssueCheckInPart>(checkInKey)).toEqual(
        change === "a later read" ? { check_in: null } : undefined
      );
    } finally {
      hook.unmount();
      client.clear();
    }
  }
);

test("an ownership refusal rereads the check-in and offers no Retry", async () => {
  const sent: unknown[] = [];
  const reads: (string | null)[] = [];
  const changed = { ...checkIn, owner: "bob" };
  answerRequests(
    http.patch(`/api/v2/issues/${issue.key}`, async ({ request }) => {
      sent.push(await request.json());
      return Response.json(
        { code: "CHECK_IN_NOT_OWNER", error: "Only the owner can change this check-in." },
        { status: 403 }
      );
    }),
    http.get(`/api/v2/issues/${issue.key}`, ({ request }) => {
      reads.push(new URL(request.url).searchParams.get("include"));
      return Response.json({ ...issue, check_in: changed });
    })
  );
  const { checkInKey, client, hook, issueKey } = shownCheckInWrite(true);
  try {
    await act(async () => {
      await expect(
        hook.result.current.mutateAsync({ change: { state: "active" }, kind: "resume" })
      ).rejects.toMatchObject({ code: "CHECK_IN_NOT_OWNER", status: 403 });
    });
    expect(sent).toEqual([{ check_in: { state: "active" } }]);
    expect(hook.result.current.error).toMatchObject({ code: "CHECK_IN_NOT_OWNER", status: 403 });
    const refused = writesOf(client)
      .rows()
      .find((row) => row.label === "Check-in resumed");
    expect(refused).toMatchObject({ claimed: false, issue: issue.key, status: "refused" });
    expect({
      checkIn: client.getQueryData<IssueCheckInPart>(checkInKey),
      reads,
      retry: hook.result.current.retry,
    }).toEqual({ checkIn: { check_in: changed }, reads: ["check_in"], retry: undefined });
    expect(client.getQueryData<typeof issue>(issueKey)).toEqual(issue);
    expect(client.getQueryState(issueKey)?.isInvalidated).toBe(false);
  } finally {
    hook.unmount();
    client.clear();
  }
});

test("a saved check-in whose answer was lost rereads the check-in but leaves the issue alone", async () => {
  answerRequests(
    http.patch(`/api/v2/issues/${issue.key}`, () =>
      Response.json(
        { code: "ANSWER_NOT_KEPT", error: "Dispatch kept no copy of this answer" },
        { headers: { "Idempotency-Replayed": "?1" }, status: 200 }
      )
    )
  );
  const { checkInKey, client, hook, issueKey } = shownCheckInWrite();
  try {
    await act(async () => {
      await expect(
        hook.result.current.mutateAsync({ change: { interval_hours: 2 }, kind: "interval" })
      ).resolves.toBeNull();
    });
    expect(client.getQueryState(checkInKey)?.isInvalidated).toBe(true);
    expect(client.getQueryState(issueKey)?.isInvalidated).toBe(false);
  } finally {
    hook.unmount();
    client.clear();
  }
});

test.each(["create", "move"] as const)(
  "the menu that gave a thread its check-in (%s) closes at the bound of a list read that never answers",
  async (kind) => {
    await onFakeClock(async () => {
      const saved = spyOn(api, "putIssueCheckIn").mockResolvedValue({ check_in: checkIn });
      const client = new DispatchQueryClient({
        defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
      });
      client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
      const close = mock();
      const list = inboxThreadsQuery().queryKey;
      client.setQueryData(list, { rows: [] } as never);
      const hook = renderHook(
        () => {
          useQuery({
            queryFn: () => Promise.withResolvers<never>().promise,
            queryKey: list as readonly unknown[],
            staleTime: Number.POSITIVE_INFINITY,
          });
          return useCheckInWrite(issue.key, close);
        },
        {
          wrapper: ({ children }: { children: ReactNode }) => (
            <QueryClientProvider client={client}>{children}</QueryClientProvider>
          ),
        }
      );
      try {
        act(() => hook.result.current.mutate({ change: { thread_id: checkIn.thread_id }, kind }));
        await tick(REQUEST_DEADLINE_MS - 1_000);
        expect(saved).toHaveBeenCalledTimes(1);
        expect(close).not.toHaveBeenCalled();
        await tick(2_000);
        expect(close).toHaveBeenCalledTimes(1);
      } finally {
        hook.unmount();
        client.clear();
        saved.mockRestore();
      }
    });
  }
);
