import { expect, jest, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { jump, realClock } from "../../__tests__/fake-clock";
import { keptLongAgo, keyMinted } from "../../__tests__/kept-sends-harness";
import { ApiError, api } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { enqueueBroadcast } from "../agents/broadcast-queue";
import { heldSends } from "../conversation/held-sends";
import { agentKey, agentSend, request } from "../conversation/held-sends-fixture";
import { KeptWrites } from "./KeptWrites";
import { SEND_DEADLINE_MS } from "./keyed-write";
import { plainWrite, type Writes, writesOf } from "./write-store";

/** The sign-in page's list of what a lapsed session keeps, over one app's write queue, which the
 *  test drives directly: the rows are the queue's, whichever surface made them. */
function mountKept(): { client: QueryClient; unmount: () => void } {
  const client = new DispatchQueryClient({ defaultOptions: { mutations: { retry: false } } });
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

/** alice's session lapses: the page draws the sign-in page, and the store keeps her writes. */
function lapse(client: QueryClient): void {
  act(() => writesOf(client).signedIn(undefined));
}

// A write the reader stopped before their session lapsed may have landed: the sign-in page says
// that Dispatch has not confirmed it and what it may have been, in the write's own word for what
// it does once it lands - alone, with no retry sentence because that page offers Discard and no
// Retry, and never that it was not saved.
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

// A composer's send and a broadcast name what each does once it lands: a message is delivered, a
// comment posted, and a broadcast, which is a message, delivered. Stopped before the session
// lapsed, each may have landed, and the sign-in page says it may have been that, in that word -
// alone, with no retry sentence, and never that it may have been saved.
test("unknown outcome: a stopped message, comment and broadcast on the sign-in page read Not confirmed with delivered, posted and delivered", async () => {
  jest.useFakeTimers();
  const { client, unmount } = mountKept();
  const writes = writesOf(client);
  const down = () => Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "down" }));
  // Each attempt tells its request before anything goes out, as the client's routes do: the
  // request went out, so the write may have landed.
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

    // Every row's line in one comparison, so a row that fails says what the page drew instead.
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

// A write a reload interrupted after its request went out may have landed as much as one the
// reader stopped, and the sign-in page says the same of it, with no retry sentence.
test("unknown outcome: a write a reload interrupted after its request went out reads Not confirmed on the sign-in page", () => {
  const { client, unmount } = mountKept();
  try {
    keptLongAgo(keyMinted(Date.now()), "Reply on “Ship it?”", "posted", "POST", {
      status: "sending",
    });
    act(() => writesOf(client).resume("alice"));
    lapse(client);

    const kept = screen.getByRole("region", { name: "Kept changes" });
    const line = within(kept).getByText(
      "Not confirmed: Reply on “Ship it?” — it may have been posted."
    );
    expect(
      within(line.closest("li") as HTMLElement).getByRole("button", { name: "Discard" })
    ).toBeTruthy();
    expect(within(kept).queryByText(/Retry/)).toBeNull();
    expect(within(kept).queryByText(/Not saved/)).toBeNull();
  } finally {
    unmount();
  }
});

// Dispatch's refusal made nothing, and a write a reload interrupted before its request went out
// never reached Dispatch: each was not saved, and says so.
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
    expect(within(kept).getByText("Reply on “Ship it?” — Not saved")).toBeTruthy();
    expect(within(kept).getByText("Answer to “Ship it?” — Not saved")).toBeTruthy();
    expect(within(kept).queryByText(/Not confirmed/)).toBeNull();
  } finally {
    unmount();
  }
});

/** A store whose person, alice, pressed a write for each of `labels` that Dispatch refused, and
 *  whose session then lapsed: the writes the sign-in page's kept list shows, each with Discard. */
async function refusedWhileSignedOut(labels: readonly string[]): Promise<{
  readonly client: QueryClient;
  readonly writes: Writes;
}> {
  const client = new DispatchQueryClient({ defaultOptions: { mutations: { retry: false } } });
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
        write: () => Promise.reject(new ApiError(422, { code: "ISSUE_INPUT", error: "refused" })),
      })
      .catch((error: unknown) => error);
  }
  writes.signedIn(undefined);
  expect(writes.rows().map((row) => [row.label, row.status, row.login])).toEqual(
    labels.map((label) => [label, "refused", "alice"])
  );
  return { client, writes };
}

// Discarding the last row of the sign-in page's kept list removes the list from the page, so
// focus moves to the sign-in page's link instead of dropping to the page body.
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

// A Discard pressed with the pointer hands the focus on to no other control. Chromium focuses a
// button that the pointer presses and draws it no focus ring, so a hand-off would put the focus,
// unseen, on the next row's Discard, and the next Space or Enter would discard that write too.
// happy-dom matches `:focus-visible` on every focused element, so this row makes the pressed
// button answer as Chromium does after a pointer press.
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
    const matches = discard.matches.bind(discard);
    spyOn(discard, "matches").mockImplementation(
      (selectors: string) => selectors !== ":focus-visible" && matches(selectors)
    );

    await user.click(discard);
    expect(kept.querySelector(`[data-kept-write="${first}"]`)).toBeNull();
    const next = within(kept).getByRole("button", { name: "Discard" });
    expect(
      next,
      "a Discard pressed with the pointer moved the focus to the next Discard"
    ).not.toHaveFocus();
  } finally {
    view.unmount();
  }
});
