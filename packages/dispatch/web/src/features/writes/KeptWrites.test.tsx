import { expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";

import { jump, realClock } from "../../__tests__/fake-clock";
import { keyMinted } from "../../__tests__/kept-sends-harness";
import { ApiError, type WriteMethod } from "../../api/client";
import { KeptWrites } from "./KeptWrites";
import { SEND_DEADLINE_MS } from "./keyed-write";
import { KEPT_SEND_RESUME_MS, type KeptState } from "./write-storage";
import { plainWrite, writesOf } from "./write-store";

/** The sign-in page's list of what a lapsed session keeps, over one app's write queue, which the
 *  test drives directly: the rows are the queue's, whichever surface made them. */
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

/** alice's session lapses: the page draws the sign-in page, and the store keeps her writes. */
function lapse(client: QueryClient): void {
  act(() => writesOf(client).signedIn(undefined));
}

/** The words every same-key Retry ends with, of a write that does `made` once it lands. */
const sameKeyRetry = (made: string) =>
  `Retry asks again under the same key, so it is ${made} at most once if you retry within 24 hours of the first try. After that Dispatch no longer knows the key: a Retry is a new write and may be ${made} twice.`;

/** A write of alice's kept in the tab under `key`, pressed longer ago than a page makes one again
 *  on its own: labelled `label`, doing `made` once it lands, its key having carried `carried` -
 *  `null` where no request went out under it - and standing where `state` says it stood when the
 *  page went. The app's store takes it up once alice signs in (`Writes.resume`). */
function keptInTab(
  key: string,
  label: string,
  made: string,
  carried: WriteMethod | null,
  state: KeptState
): void {
  window.sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      carried,
      detail: null,
      key,
      keyed: true,
      kind: plainWrite.name,
      label,
      login: "alice",
      made,
      presentation: "indicator",
      pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1,
      request: { body: { body: "Yes" }, method: "POST", path: "/api/v1/asks/ask-1/comments" },
      sent: carried !== null,
      state,
      target: null,
      version: 1,
    })
  );
}

// A write the reader stopped before their session lapsed may have landed: the sign-in page says
// that Dispatch has not confirmed it and what it may have been, in the write's own word for what
// it does once it lands, and what its Retry does once they are back - never that it was not saved.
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
      `Not confirmed: Approval on Design notes — it may have been made. ${sameKeyRetry("made")}`
    );
    expect(
      within(line.closest("li") as HTMLElement).getByRole("button", { name: "Discard" })
    ).toBeTruthy();
    expect(within(kept).queryByText(/Not saved/)).toBeNull();
  } finally {
    unmount();
    realClock();
  }
});

// A write a reload interrupted after its request went out may have landed as much as one the
// reader stopped, and the sign-in page says the same of it.
test("unknown outcome: a write a reload interrupted after its request went out reads Not confirmed on the sign-in page", () => {
  const { client, unmount } = mountKept();
  try {
    keptInTab(keyMinted(Date.now()), "Reply on “Ship it?”", "posted", "POST", {
      status: "sending",
    });
    act(() => writesOf(client).resume("alice"));
    lapse(client);

    const kept = screen.getByRole("region", { name: "Kept changes" });
    const line = within(kept).getByText(
      `Not confirmed: Reply on “Ship it?” — it may have been posted. ${sameKeyRetry("posted")}`
    );
    expect(
      within(line.closest("li") as HTMLElement).getByRole("button", { name: "Discard" })
    ).toBeTruthy();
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
    keptInTab(keyMinted(Date.now() - 1), "Reply on “Ship it?”", "posted", "POST", {
      refusal: { code: "NOT_FOUND", kind: "api", message: "no such ask", status: 404 },
      status: "refused",
    });
    keptInTab(keyMinted(Date.now()), "Answer to “Ship it?”", "saved", null, { status: "queued" });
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
