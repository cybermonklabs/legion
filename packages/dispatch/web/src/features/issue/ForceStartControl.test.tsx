import { expect, spyOn, test } from "bun:test";
import { FORCE_START_REQUEST_WINDOW_MS } from "@legion/contracts/dispatch-api-constants";
import type { ForceStartRequestState } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { ApiError, api, type WriteRequest } from "../../api/client";
import { whoAmIScopesQueryKey } from "../settings/dispatch-scope-choices";
import { ForceStartControl } from "./ForceStartControl";

const ID = "01234567-0000-4000-8000-000000000001";
const path = "/api/v2/issues/CORE-1/force-start-requests";
function draw() {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { kind: "user", login: "operator@example.com" });
  render(
    <QueryClientProvider client={client}>
      <ForceStartControl issueKey="CORE-1" />
    </QueryClientProvider>
  );
  return client;
}

for (const [label, scopes, visible] of [
  ["force-start alone", ["force-start"], true],
  ["person with force-start", ["person", "force-start"], true],
  ["person without the scope", ["person", "p0"], false],
  ["read-only", ["read", "force-start"], false],
  ["no scope", [], false],
] as const) {
  test(`Force start visibility: ${label}`, async () => {
    const read = spyOn(api, "whoAmIScopes").mockResolvedValue([...scopes]);
    const client = draw();
    try {
      await waitFor(() =>
        expect(client.getQueryState(whoAmIScopesQueryKey)?.status).toBe("success")
      );
      expect(screen.queryByRole("button", { name: "Force start CORE-1" }) !== null).toBe(visible);
    } finally {
      cleanup();
      client.clear();
      read.mockRestore();
    }
  });
}

test("a pending scope read offers no control, then a failed refresh hides cached authority", async () => {
  const answer = Promise.withResolvers<string[]>();
  const read = spyOn(api, "whoAmIScopes").mockReturnValue(answer.promise);
  const client = draw();
  try {
    expect(screen.queryByRole("button", { name: "Force start CORE-1" })).toBeNull();
    await act(async () => answer.resolve(["force-start"]));
    expect(await screen.findByRole("button", { name: "Force start CORE-1" })).toBeDefined();
    read.mockRejectedValue(new Error("scope read failed"));
    await act(async () => {
      await client.invalidateQueries({ queryKey: whoAmIScopesQueryKey });
    });
    expect(client.getQueryState(whoAmIScopesQueryKey)?.status).toBe("error");
    expect(client.getQueryData<string[]>(whoAmIScopesQueryKey)).toEqual(["force-start"]);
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
    const read = spyOn(api, "whoAmIScopes").mockResolvedValue(["force-start"]);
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
      read.mockRestore();
      send.mockRestore();
    }
  });
}

test("pending recovery reads the original request and shows the daemon's later result", async () => {
  const read = spyOn(api, "whoAmIScopes").mockResolvedValue(["force-start"]);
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
    read.mockRestore();
    send.mockRestore();
    recover.mockRestore();
  }
});

test("an unconfigured project shows Dispatch's named refusal and no started result", async () => {
  const read = spyOn(api, "whoAmIScopes").mockResolvedValue(["force-start"]);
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
    read.mockRestore();
    send.mockRestore();
  }
});
