import { expect, jest, spyOn, test } from "bun:test";
import { FORCE_START_REQUEST_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";
import type { ForceStartRequestState } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApiError, api, type WriteRequest } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { AuthenticatedUser } from "../../api/types";
import { ForceStartControl } from "./ForceStartControl";

const ID = "01234567-0000-4000-8000-000000000001";
const path = "/api/v2/issues/CORE-1/force-start-requests";
const signedIn: AuthenticatedUser = {
  event_head: "0",
  kind: "user",
  login: "operator@example.com",
};
const grantedUser: AuthenticatedUser = { ...signedIn, force_start: true };
function draw(
  user: AuthenticatedUser | null = grantedUser,
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  if (user !== null) client.setQueryData(whoAmIQuery().queryKey, user);
  render(
    <QueryClientProvider client={client}>
      <ForceStartControl issueKey="CORE-1" />
    </QueryClientProvider>
  );
  return client;
}

for (const [label, forceStart, visible] of [
  ["explicit stored grant", true, true],
  ["without a stored grant", false, false],
  ["older server without the field", undefined, false],
] as const) {
  test(`Force start visibility: ${label}`, () => {
    const authRead = spyOn(api, "whoAmI").mockResolvedValue(grantedUser);
    const scopeRead = spyOn(api, "whoAmIScopes").mockResolvedValue(["force-start"]);
    const client = draw(
      forceStart === undefined ? signedIn : { ...signedIn, force_start: forceStart }
    );
    try {
      expect(screen.queryByRole("button", { name: "Force start CORE-1" }) !== null).toBe(visible);
      expect(authRead).not.toHaveBeenCalled();
      expect(scopeRead).not.toHaveBeenCalled();
    } finally {
      cleanup();
      client.clear();
      authRead.mockRestore();
      scopeRead.mockRestore();
    }
  });
}

test("a pending sign-in read offers no control, then a failed refresh hides cached authority", async () => {
  const answer = Promise.withResolvers<AuthenticatedUser>();
  const read = spyOn(api, "whoAmI").mockReturnValue(answer.promise);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  // AuthGate owns the fetch. The control only observes its answer.
  const first = client.fetchQuery(whoAmIQuery());
  draw(null, client);
  try {
    expect(screen.queryByRole("button", { name: "Force start CORE-1" })).toBeNull();
    expect(read).toHaveBeenCalledTimes(1);
    await act(async () => {
      answer.resolve(grantedUser);
      await first;
    });
    expect(await screen.findByRole("button", { name: "Force start CORE-1" })).toBeDefined();
    expect(read).toHaveBeenCalledTimes(1);
    read.mockRejectedValue(new Error("sign-in read failed"));
    await act(async () => {
      await client.fetchQuery(whoAmIQuery()).catch(() => undefined);
    });
    expect(client.getQueryState(whoAmIQuery().queryKey)?.status).toBe("error");
    expect(client.getQueryData<AuthenticatedUser>(whoAmIQuery().queryKey)).toEqual(grantedUser);
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Force start CORE-1" })).toBeNull()
    );
  } finally {
    cleanup();
    client.clear();
    read.mockRestore();
  }
});

for (const state of ["started", "refused", "pending"] as const) {
  test(`the keyed create sends one request and shows ${state} truthfully`, async () => {
    const answer = Promise.withResolvers<unknown>();
    const send = spyOn(api, "send").mockImplementation(() => answer.promise as never);
    const client = draw();
    try {
      const user = userEvent.setup();
      await user.click(await screen.findByRole("button", { name: "Force start CORE-1" }));
      await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
      const [request, bounds] = send.mock.calls[0] ?? [];
      expect(request).toMatchObject({ method: "POST", path, body: {} });
      expect(typeof bounds?.key).toBe("string");
      expect(bounds?.login).toBe("operator@example.com");
      expect(FORCE_START_REQUEST_WINDOW_MS).toBe(60_000);
      expect(bounds?.deadlineMs).toBe(75_000);
      expect(bounds?.deadlineMs).toBeGreaterThan(FORCE_START_REQUEST_WINDOW_MS);
      expect(bounds?.deadlineMs).toBe((request as WriteRequest).deadlineMs);
      expect(screen.queryByRole("status")).toBeNull();
      await user.click(screen.getByRole("button", { name: "Force start CORE-1" }));
      expect(send).toHaveBeenCalledTimes(1);
      await act(async () =>
        answer.resolve({
          issue: "CORE-1",
          request_id: ID,
          state,
          ...(state === "refused"
            ? { code: "DEPENDENCY_UNFINISHED", message: "CORE-2 is not done." }
            : {}),
        })
      );
      const result = await screen.findByRole("status");
      expect(result.textContent).toContain(ID);
      expect(result.textContent).toContain(
        state === "started"
          ? "Started."
          : state === "refused"
            ? "Refused: DEPENDENCY_UNFINISHED: CORE-2 is not done."
            : "Pending. No outcome is known."
      );
      if (state !== "started") expect(result.textContent).not.toContain("Started.");
      if (state === "pending")
        expect(screen.getByRole("button", { name: "Check result" })).toBeDefined();
    } finally {
      cleanup();
      client.clear();
      send.mockRestore();
    }
  });
}

test("pending recovery reads the original request and shows the daemon's later result", async () => {
  const answer = Promise.withResolvers<unknown>();
  const send = spyOn(api, "send").mockImplementation(() => answer.promise as never);
  const recovery = Promise.withResolvers<ForceStartRequestState>();
  const recover = spyOn(api, "forceStartRequestState").mockReturnValue(recovery.promise);
  const client = draw();
  try {
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: "Force start CORE-1" }));
    await act(async () => answer.resolve({ issue: "CORE-1", request_id: ID, state: "pending" }));
    await user.click(await screen.findByRole("button", { name: "Check result" }));
    expect(recover).toHaveBeenCalledWith("CORE-1", ID);
    await act(async () =>
      recovery.resolve({
        request: {} as never,
        result: { issue: "CORE-1", request_id: ID, state: "started" },
      })
    );
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("Started."));
    expect(send).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("button", { name: "Check result" })).toBeNull();
  } finally {
    cleanup();
    client.clear();
    send.mockRestore();
    recover.mockRestore();
  }
});

test("a moved issue keeps its pending Force start request and checks that same request", async () => {
  const answer = Promise.withResolvers<unknown>();
  const send = spyOn(api, "send").mockImplementation(() => answer.promise as never);
  const recover = spyOn(api, "forceStartRequestState").mockResolvedValue({
    request: {} as never,
    result: { issue: "CORE-1", request_id: ID, state: "started" },
  });
  const client = draw();
  try {
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: "Force start CORE-1" }));
    await act(async () => answer.resolve({ issue: "CORE-1", request_id: ID, state: "pending" }));
    await screen.findByRole("button", { name: "Check result" });

    cleanup();
    draw(null, client);
    await user.click(screen.getByRole("button", { name: "Check result" }));
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("Started."));
    expect(recover).toHaveBeenCalledWith("CORE-1", ID);
    expect(send).toHaveBeenCalledTimes(1);
  } finally {
    cleanup();
    client.clear();
    send.mockRestore();
    recover.mockRestore();
  }
});

test("an offscreen issue can check the same pending Force start after cache eviction", async () => {
  const answer = Promise.withResolvers<unknown>();
  const send = spyOn(api, "send").mockImplementation(() => answer.promise as never);
  const recover = spyOn(api, "forceStartRequestState").mockResolvedValue({
    request: {} as never,
    result: { issue: "CORE-1", request_id: ID, state: "started" },
  });
  const cacheLifetime = 5 * 60_000;
  const client = draw(
    grantedUser,
    new QueryClient({ defaultOptions: { queries: { gcTime: cacheLifetime, retry: false } } })
  );
  try {
    const user = userEvent.setup();
    await user.click(await screen.findByRole("button", { name: "Force start CORE-1" }));
    await act(async () => answer.resolve({ issue: "CORE-1", request_id: ID, state: "pending" }));
    await screen.findByRole("button", { name: "Check result" });

    jest.useFakeTimers();
    cleanup();
    const control = ["inactive-query"] as const;
    client.setQueryData(control, "cached");
    expect(client.getQueryData<string>(control)).toBe("cached");
    act(() => jest.advanceTimersByTime(cacheLifetime + 1));
    expect(client.getQueryData(control)).toBeUndefined();
    jest.useRealTimers();

    draw(grantedUser, client);
    expect(screen.getByRole("button", { name: "Force start CORE-1" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    await user.click(screen.getByRole("button", { name: "Check result" }));
    await waitFor(() => expect(screen.getByRole("status").textContent).toContain("Started."));
    expect(recover).toHaveBeenCalledWith("CORE-1", ID);
    expect(send).toHaveBeenCalledTimes(1);
  } finally {
    jest.useRealTimers();
    cleanup();
    client.clear();
    send.mockRestore();
    recover.mockRestore();
  }
});

test("an unconfigured project shows Dispatch's named refusal and no started result", async () => {
  const answer = Promise.withResolvers<never>();
  const send = spyOn(api, "send").mockImplementation(() => answer.promise);
  const client = draw();
  try {
    await userEvent
      .setup()
      .click(await screen.findByRole("button", { name: "Force start CORE-1" }));
    await act(async () =>
      answer.reject(
        new ApiError(404, {
          code: "LEGION_NOT_CONFIGURED",
          error: "This project has no Legion daemon.",
        })
      )
    );
    expect((await screen.findByRole("alert")).textContent).toContain(
      "This project has no Legion daemon."
    );
    expect(screen.queryByRole("status")).toBeNull();
  } finally {
    cleanup();
    client.clear();
    send.mockRestore();
  }
});
