import { expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { jump, realClock } from "../../__tests__/fake-clock";
import { keptLongAgo, keyMinted } from "../../__tests__/kept-sends-harness";
import { keptWriteOf } from "../../__tests__/reloaded-write";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { enqueueBroadcast } from "../agents/broadcast-queue";
import { heldSends } from "../conversation/held-sends";
import { agentKey, agentSend, request } from "../conversation/held-sends-fixture";
import { KeptWrites } from "./KeptWrites";
import { SEND_DEADLINE_MS, SendStoppedError } from "./keyed-write";
import { defineWriteKind, plainWrite, type Writes, writesOf } from "./write-store";

function mountKept(): { client: QueryClient; unmount: () => void } {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const view = render(<KeptWrites />, { wrapper });
  return { client, unmount: () => view.unmount() };
}

async function settle(): Promise<void> {
  await act(async () => {
    for (let turn = 0; turn < 20; turn += 1) await Promise.resolve();
  });
}

function lapse(client: QueryClient): void {
  act(() => writesOf(client).signedIn(undefined));
}

test("unknown outcome: a stopped write on the sign-in page reads Not confirmed with what it may have been", async () => {
  jest.useFakeTimers();
  const { client, unmount } = mountKept();
  const writes = writesOf(client);
  try {
    act(() => {
      void writes
        .run({
          detail: null,
          kind: plainWrite,
          label: "Approval on Design notes",
          made: "made",
          method: "POST",
          presentation: "indicator",
          write: (bounds) => {
            bounds.sent?.({ method: "POST", path: "/api/v1/artifacts/doc-1/reviews" });
            return Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
          },
        })
        .catch(() => undefined);
    });
    await settle();
    await jump(SEND_DEADLINE_MS);
    act(() => {
      writes.stop(writes.rows()[0]?.id ?? 0);
    });
    await jump(30 * 60_000);
    lapse(client);

    const kept = screen.getByRole("region", { name: "Kept changes" });
    const line = within(kept).getByText(
      "Not confirmed: Approval on Design notes — it may have been made."
    );
    expect(
      within(line.closest("li") as HTMLElement).getByRole("button", { name: "Discard" })
    ).toBeTruthy();
    expect(within(kept).queryByText(/Retry/)).toBeNull();
    expect(within(kept).queryByText(/Not saved/)).toBeNull();
  } finally {
    unmount();
    realClock();
  }
});

test("unknown outcome: on the sign-in page a write refused after a lost answer reads Not confirmed, and one refused at once Not saved", async () => {
  jest.useFakeTimers();
  const { client, unmount } = mountKept();
  const writes = writesOf(client);
  const refused = (label: string, answers: Error[]) =>
    writes
      .run({
        detail: null,
        kind: plainWrite,
        label,
        made: "made",
        method: "POST",
        presentation: "indicator",
        write: (bounds) => {
          bounds.sent?.({ method: "POST", path: "/api/v1/artifacts/doc-1/reviews" });
          return Promise.reject(answers.shift());
        },
      })
      .catch(() => undefined);
  const forbidden = () =>
    new ApiError(403, { code: "FORBIDDEN", error: "not yours" }, undefined, undefined, true);
  try {
    act(() => {
      void refused("Approval on Design notes", [
        new ApiError(503, { code: "UNAVAILABLE", error: "down" }),
        forbidden(),
      ]);
      void refused("Approval on Meeting notes", [forbidden()]);
    });
    await settle();
    await jump(10_000);
    lapse(client);

    const kept = screen.getByRole("region", { name: "Kept changes" });
    const drawn = within(kept)
      .getAllByRole("listitem")
      .map((row) => row.querySelector("span")?.textContent ?? "");
    expect(drawn.sort()).toEqual([
      "Approval on Meeting notes — Not saved",
      "Not confirmed: Approval on Design notes — it may have been made.",
    ]);
  } finally {
    unmount();
    realClock();
  }
});

test("unknown outcome: a stopped message, comment and broadcast on the sign-in page read Not confirmed with delivered, posted and delivered", async () => {
  jest.useFakeTimers();
  const { client, unmount } = mountKept();
  const writes = writesOf(client);
  const down = () => Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
  const createAgentMessage = spyOn(api, "createAgentMessage").mockImplementation(
    (sessionID, input, bounds) => {
      bounds.sent?.({ body: input, method: "POST", path: `/api/v1/agents/${sessionID}/messages` });
      return down();
    }
  );
  const createComment = spyOn(api, "createComment").mockImplementation((key, input, bounds) => {
    bounds.sent?.({ body: input, method: "POST", path: `/api/v1/issues/${key}/comments` });
    return down();
  });
  const createBroadcast = spyOn(api, "createBroadcast").mockImplementation((input, bounds) => {
    bounds.sent?.({ body: input, method: "POST", path: "/api/v1/broadcasts" });
    return down();
  });
  try {
    act(() => {
      heldSends(client).send(agentKey, agentSend);
      heldSends(client).send(["conversation-composer", "CORE-1"], request);
      enqueueBroadcast(writes, {
        input: { body: "Status, everyone", delivery: "btw", session_ids: ["planner-session"] },
        key: "broadcast-1",
        picked: false,
        selected: ["planner-session"],
      });
    });
    await settle();
    await jump(SEND_DEADLINE_MS);
    act(() => {
      for (const row of writes.rows()) writes.stop(row.id);
    });
    await jump(30 * 60_000);
    lapse(client);

    const kept = screen.getByRole("region", { name: "Kept changes" });
    const drawn = within(kept)
      .getAllByRole("listitem")
      .map((row) => row.querySelector("span")?.textContent ?? "");
    expect(drawn.sort()).toEqual([
      "Not confirmed: Broadcast to 1 — it may have been delivered.",
      "Not confirmed: Comment — it may have been posted.",
      "Not confirmed: Message — it may have been delivered.",
    ]);
    expect(within(kept).queryByText(/Retry/)).toBeNull();
  } finally {
    createAgentMessage.mockRestore();
    createComment.mockRestore();
    createBroadcast.mockRestore();
    unmount();
    realClock();
  }
});

test("unknown outcome: a write a reload interrupted after its request went out reads Not confirmed on the sign-in page", () => {
  const { client, unmount } = mountKept();
  try {
    keptLongAgo(keyMinted(Date.now()), "Reply on “Ship it?”", "posted", "POST", {
      status: "sending",
    });
    act(() => writesOf(client).resume("alice"));
    lapse(client);

    const kept = screen.getByRole("region", { name: "Kept changes" });
    const line = within(kept).getByText("Not confirmed: Reply — it may have been posted.");
    expect(within(kept).queryByText(/Ship it/)).toBeNull();
    expect(
      within(line.closest("li") as HTMLElement).getByRole("button", { name: "Discard" })
    ).toBeTruthy();
    expect(within(kept).queryByText(/Retry/)).toBeNull();
    expect(within(kept).queryByText(/Not saved/)).toBeNull();
  } finally {
    unmount();
  }
});

test("a refusal by Dispatch and a write no request carried read Not saved on the sign-in page", () => {
  const { client, unmount } = mountKept();
  try {
    keptLongAgo(keyMinted(Date.now() - 1), "Reply on “Ship it?”", "posted", "POST", {
      refusal: { code: "NOT_FOUND", kind: "api", message: "no such ask", status: 404 },
      status: "refused",
    });
    keptLongAgo(keyMinted(Date.now()), "Answer to “Ship it?”", "saved", null, { status: "queued" });
    act(() => writesOf(client).resume("alice"));
    lapse(client);

    const kept = screen.getByRole("region", { name: "Kept changes" });
    expect(within(kept).getByText("Reply — Not saved")).toBeTruthy();
    expect(within(kept).getByText("Answer — Not saved")).toBeTruthy();
    expect(within(kept).queryByText(/Ship it/)).toBeNull();
    expect(within(kept).queryByText(/Not confirmed/)).toBeNull();
  } finally {
    unmount();
  }
});

for (const { action, body, label, route } of [
  {
    action: "Create version",
    body: { summary: "My version summary" },
    label: "New version of Quarterly release plan",
    route: "versions",
  },
  {
    action: "Rebuild",
    body: {},
    label: "Rebuild of Quarterly release plan",
    route: "rebuild",
  },
]) {
  test(`a legacy kept document write hides its refused title (${route})`, async () => {
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
    const artifactId = "574032a8-8957-418f-ad3b-8de42f720058";
    const pressedAt = Date.now();
    const key = keyMinted(pressedAt);
    const savedRequest = { body, method: "POST", path: `/api/v1/artifacts/${artifactId}/${route}` };
    sessionStorage.setItem(
      `dispatch.write:${key}`,
      JSON.stringify({
        carried: "POST",
        detail: null,
        key,
        keyed: true,
        kind: "write",
        label,
        login: "alice",
        made: "saved",
        presentation: "indicator",
        pressedAt,
        request: savedRequest,
        sent: true,
        state: { refusal: { kind: "stopped" }, status: "refused" },
        target: null,
        version: 1,
      })
    );
    const writes = writesOf(client);
    writes.resume("alice");
    const view = render(
      <QueryClientProvider client={client}>
        <KeptWrites />
      </QueryClientProvider>
    );
    const unavailable = new ApiError(503, { code: "UNAVAILABLE", error: "The server is down" });
    const denied = new ApiError(404, { code: "ARTIFACT_NOT_FOUND", error: "Artifact not found" });
    const read = spyOn(api, "getArtifact")
      .mockRejectedValueOnce(unavailable)
      .mockRejectedValueOnce(denied)
      .mockRejectedValue(unavailable);
    const query = {
      queryKey: ["artifact", artifactId],
      queryFn: () => api.getArtifact(artifactId),
    };
    try {
      const kept = within(screen.getByRole("region", { name: "Kept changes" }));
      expect(kept.getByText(label, { exact: false })).toBeInTheDocument();
      await act(async () => {
        await expect(client.fetchQuery(query)).rejects.toBe(unavailable);
      });
      expect(kept.getByText(label, { exact: false })).toBeInTheDocument();

      await act(async () => {
        await expect(client.fetchQuery(query)).rejects.toBe(denied);
      });
      expect(kept.queryByText(/Quarterly release plan/)).toBeNull();
      expect(kept.getByText(action, { exact: false })).toBeInTheDocument();
      expect(kept.getByRole("button", { name: "Discard" })).toBeInTheDocument();
      expect(keptWriteOf(key).request).toEqual(savedRequest);

      await act(async () => {
        await expect(client.fetchQuery(query)).rejects.toBe(unavailable);
      });
      expect(kept.getByText(action, { exact: false })).toBeInTheDocument();
      expect(kept.queryByText(/Quarterly release plan/)).toBeNull();

      view.unmount();
      const reopened = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
      reopened.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
      writesOf(reopened).resume("alice");
      const afterReload = render(
        <QueryClientProvider client={reopened}>
          <KeptWrites />
        </QueryClientProvider>
      );
      try {
        const reloaded = within(screen.getByRole("region", { name: "Kept changes" }));
        expect(reloaded.getByRole("button", { name: "Discard" })).toBeInTheDocument();
        expect(reloaded.queryByText(/Quarterly release plan/)).toBeNull();
        expect(read).toHaveBeenCalledTimes(3);
        expect(keptWriteOf(key).request).toEqual(savedRequest);
      } finally {
        afterReload.unmount();
        writesOf(reopened).clear();
        reopened.clear();
      }
    } finally {
      view.unmount();
      read.mockRestore();
      writes.clear();
      client.clear();
    }
  });
}

async function refusedWhileSignedOut(labels: readonly string[]): Promise<{
  readonly client: QueryClient;
  readonly writes: Writes;
}> {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const writes = writesOf(client);
  for (const label of labels) {
    await writes
      .run({
        detail: null,
        kind: plainWrite,
        label,
        method: "PATCH",
        presentation: "indicator",
        write: (bounds) => {
          bounds.sent?.({ method: "PATCH", path: "/api/v1/issues/CORE-1" });
          return Promise.reject(new ApiError(422, { code: "ISSUE_INPUT", error: "refused" }));
        },
      })
      .catch((error: unknown) => error);
  }
  writes.signedIn(undefined);
  expect(writes.rows().map((row) => [row.label, row.status, row.login])).toEqual(
    labels.map((label) => [label, "refused", "alice"])
  );
  return { client, writes };
}

test("Discard on the last row of the sign-in page's kept list moves focus to the sign-in link", async () => {
  const user = userEvent.setup();
  const { client } = await refusedWhileSignedOut(["CORE-1 set to done"]);
  const view = render(
    <QueryClientProvider client={client}>
      <main>
        <section>
          <a href="/auth/start">Sign in with Google</a>
          <KeptWrites />
        </section>
      </main>
    </QueryClientProvider>
  );
  try {
    const signIn = screen.getByRole("link", { name: "Sign in with Google" });
    const kept = screen.getByRole("region", { name: "Kept changes" });
    const discard = within(kept).getByRole("button", { name: "Discard" });
    act(() => discard.focus());
    expect(discard).toHaveFocus();

    await user.keyboard("{Enter}");
    expect(screen.queryByRole("region", { name: "Kept changes" })).not.toBeInTheDocument();
    expect(
      signIn,
      "Discard on the last row left focus on the body instead of the sign-in link"
    ).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("Discard on the last row of the not-kept list moves focus to the kept list's Discard", async () => {
  const user = userEvent.setup();
  const { client, writes } = await refusedWhileSignedOut(["CORE-1 set to done"]);
  writes.signedIn("alice");
  await writes
    .run({
      detail: null,
      kind: plainWrite,
      label: "Approval of a machine login",
      method: "POST",
      presentation: "indicator",
      stored: false,
      write: () => Promise.reject(new ApiError(422, { code: "RECORD", error: "refused" })),
    })
    .catch((error: unknown) => error);
  writes.signedIn(undefined);
  const view = render(
    <QueryClientProvider client={client}>
      <KeptWrites />
    </QueryClientProvider>
  );
  try {
    const dropped = screen.getByRole("region", { name: "Changes not kept" });
    act(() => within(dropped).getByRole("button", { name: "Discard" }).focus());
    await user.keyboard("{Enter}");
    expect(dropped).not.toBeInTheDocument();
    const kept = screen.getByRole("region", { name: "Kept changes" });
    expect(within(kept).getByRole("button", { name: "Discard" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

const discardIn = (row: Element) =>
  within(row as HTMLElement).getByRole("button", { name: "Discard" });

test("a change that leaves the sign-in page by itself hands the focus on its Discard to the next one, and the last to the sign-in link", async () => {
  const { client, writes } = await refusedWhileSignedOut([
    "CORE-1 set to done",
    "CORE-2 set to todo",
  ]);
  const view = render(
    <QueryClientProvider client={client}>
      <main>
        <a href="/auth/start">Sign in with Google</a>
        <KeptWrites />
      </main>
    </QueryClientProvider>
  );
  const goes = (row: Element | undefined) =>
    act(() => {
      writes.discard(Number(row?.getAttribute("data-kept-write")));
    });
  try {
    const [first, second] = screen.getAllByRole("listitem");
    if (first === undefined || second === undefined) throw new Error("two changes are not listed");
    act(() => discardIn(first).focus());
    goes(first);
    expect(first).not.toBeInTheDocument();
    expect(discardIn(second)).toHaveFocus();
    goes(second);
    expect(second).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Sign in with Google" })).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("a stopped change that a later one replaces on the sign-in page moves to the other list with the focus on its Discard", async () => {
  const numbered = defineWriteKind<number>({
    kept: (value): value is number => typeof value === "number",
    name: "kept-writes-numbered",
    outdates: ({ detail: later }, { detail: earlier }) => earlier < later,
  });
  const { client, unmount } = mountKept();
  const writes = writesOf(client);
  const change = (detail: number, write: () => Promise<unknown>) =>
    act(async () => {
      void writes
        .run({
          detail,
          kind: numbered,
          label: `Change ${detail}`,
          presentation: "indicator",
          request: { body: { detail }, method: "PATCH", path: "/api/v1/issues/CORE-1" },
          write,
        })
        .catch(() => undefined);
    });
  const later = Promise.withResolvers<unknown>();
  try {
    await change(1, () => Promise.reject(new SendStoppedError()));
    await settle();
    await change(2, () => later.promise);
    await settle();
    lapse(client);
    const kept = screen.getByRole("region", { name: "Kept changes" });
    const discard = within(kept).getByRole("button", { name: "Discard" });
    act(() => discard.focus());

    await act(async () => later.resolve({}));
    await settle();
    const notKept = screen.getByRole("region", { name: "Changes not kept" });
    expect(within(notKept).getByRole("listitem")).toHaveTextContent("Change 1");
    expect(discard).not.toBeInTheDocument();
    expect(discardIn(notKept)).toHaveFocus();
  } finally {
    unmount();
  }
});

test("Discard pressed with the pointer on the sign-in page's kept list moves no focus to the next Discard", async () => {
  const user = userEvent.setup();
  const { client, writes } = await refusedWhileSignedOut([
    "CORE-1 set to done",
    "CORE-2 set to todo",
  ]);
  const first = writes.rows().find((row) => row.label === "CORE-1 set to done")?.id;
  const view = render(
    <QueryClientProvider client={client}>
      <KeptWrites />
    </QueryClientProvider>
  );
  try {
    const kept = screen.getByRole("region", { name: "Kept changes" });
    const row = kept.querySelector(`[data-kept-write="${first}"]`) as HTMLElement;
    const discard = within(row).getByRole("button", { name: "Discard" });
    const selectorTest: { matches(selectors: string): boolean } = discard;
    const matches = discard.matches.bind(discard);
    spyOn(selectorTest, "matches").mockImplementation(
      (selectors: string) => selectors !== ":focus-visible" && matches(selectors)
    );

    await user.click(discard);
    expect(kept.querySelector(`[data-kept-write="${first}"]`)).toBeNull();
    expect(within(kept).getByRole("button", { name: "Discard" })).toBeInTheDocument();
    expect(kept).toHaveFocus();
  } finally {
    view.unmount();
  }
});
