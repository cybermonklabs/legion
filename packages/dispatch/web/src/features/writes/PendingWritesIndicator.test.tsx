import { expect, jest, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useLayoutEffect, useRef } from "react";
import { MemoryRouter } from "react-router-dom";

import { stubFailedCopy } from "../../__tests__/clipboard";
import { jump, realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import {
  keptLongAgo,
  keptTab,
  keyMinted,
  sameKeyRetryWords,
} from "../../__tests__/kept-sends-harness";
import { watchMoves } from "../../__tests__/laid-out-rows";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { keptWriteOf } from "../../__tests__/reloaded-write";
import { watchScrolls } from "../../__tests__/scroll-box";
import { answerSends } from "../../__tests__/send-answers";
import { sentRequest } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ApiError,
  api,
  askHandOnRequest,
  claimReleaseRequest,
  type WriteBounds,
  type WriteMethod,
} from "../../api/client";
import { useFocusAfterPress } from "../../components/press-focus";
import { readsThePage } from "../../lib/page-main";
import { composerSend, heldSends } from "../conversation/held-sends";
import { saveCommentEdit } from "../conversation/send-request";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { FIRST_BACKOFF_MS, SEND_DEADLINE_MS } from "./keyed-write";
import { PendingWritesIndicator } from "./PendingWritesIndicator";
import { writesOf } from "./useWrites";
import { defineWriteKind, plainWrite } from "./write-kind";
import { KEPT_SEND_RESUME_MS } from "./write-storage";
import type { Writes } from "./write-store";
import { expiredRetryNote, sameKeyRetryNote } from "./write-words";

pressEachControlAtItsOwnPlace();

function indicatorWrite(
  writes: Writes,
  label: string,
  method: WriteMethod,
  write: (bounds: WriteBounds) => Promise<unknown>
): void {
  act(() => {
    void writes
      .run({ detail: null, kind: plainWrite, label, method, presentation: "indicator", write })
      .catch(() => undefined);
  });
}

const refusal = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });
const verdict = new ApiError(409, {
  code: "STATUS_REFUSED",
  error: "the status cannot change now",
});

function mountIndicator(): { client: QueryClient; unmount: () => void } {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const view = render(<PendingWritesIndicator />, { wrapper });
  return { client, unmount: () => view.unmount() };
}

async function settle(): Promise<void> {
  await act(async () => {
    for (let turn = 0; turn < 20; turn += 1) await Promise.resolve();
  });
}

for (const left of ["stopped", "pressed long ago"] as const) {
  test(`a legacy kept edit ${left} in Pending changes reads automatically and offers only a read-specific retry`, async () => {
    const user = userEvent.setup();
    const firstRead = Promise.withResolvers<never>();
    const answer = { blocks: [], body: "Base", id: "comment-1", indexed: false };
    const read = spyOn(api, "getCommentBody")
      .mockReturnValueOnce(firstRead.promise)
      .mockResolvedValue({ answer, etag: '"3"' });
    const patch = spyOn(api, "saveCommentBody").mockResolvedValue(undefined);
    const send = spyOn(api, "send").mockResolvedValue(undefined as never);
    const { client, unmount } = mountIndicator();
    try {
      const key = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS - 1);
      const request = sentRequest("My kept edit", null, {
        edit: { base: "Base", id: "comment-1", olderBuild: true, save: saveCommentEdit },
        sendKey: key,
      });
      const detail = composerSend.keep?.({
        draft: { ask: request.ask, draft: request.draft },
        mutationKey: ["comment-edit", "comment-1"],
        request,
        rowKey: key,
      });
      if (detail === undefined) throw new Error("expected a kept composer record");
      const name = `dispatch.write:${key}`;
      const bytes = JSON.stringify({
        carried: "PATCH",
        detail: {
          ...detail,
          request: { ...detail.request, edit: { base: "Base", id: "comment-1" } },
        },
        key,
        keyed: true,
        kind: composerSend.name,
        label: "Comment edit",
        login: "alice",
        made: "saved",
        presentation: "indicator",
        pressedAt: left === "pressed long ago" ? Date.now() - KEPT_SEND_RESUME_MS - 1 : Date.now(),
        request: {
          body: { body: "My kept edit" },
          method: "PATCH",
          path: "/api/v1/comments/comment-1",
        },
        sent: true,
        state:
          left === "stopped"
            ? { refusal: { kind: "stopped" }, status: "refused" }
            : { status: "sending" },
        target: null,
        version: 1,
      });
      sessionStorage.setItem(name, bytes);
      act(() => writesOf(client).resume("alice"));
      await waitFor(() => expect(read).toHaveBeenCalledTimes(1));
      const pending = screen.getByRole("region", { name: "Pending changes" });
      const checking = pending.textContent ?? "";
      expect(checking).toContain("Checking whether your edit was saved");
      expect(checking).not.toContain("Saving");
      act(() => firstRead.reject(refusal));
      const check = await within(pending).findByRole("button", { name: "Check again" });
      const failed = pending.textContent ?? "";
      expect(failed).not.toMatch(/Retry|sends it again|not saved|Not saved/);
      const keptThroughFailure = sessionStorage.getItem(name) === bytes;
      await user.click(check);
      await within(pending).findByText(
        "This comment does not hold your kept edit. Open its editor to compare it with the current comment. Nothing was sent."
      );
      expect(within(pending).queryByRole("button", { name: /Retry|Check again/ })).toBeNull();
      expect(pending.textContent).toContain("My kept edit");
      expect({
        kept: { afterCheck: sessionStorage.getItem(name) === bytes, keptThroughFailure },
        patch: patch.mock.calls,
        read: read.mock.calls.length,
        send: send.mock.calls,
      }).toEqual({
        kept: { afterCheck: true, keptThroughFailure: true },
        patch: [],
        read: 2,
        send: [],
      });
    } finally {
      unmount();
      read.mockRestore();
      patch.mockRestore();
      send.mockRestore();
    }
  });
}

for (const left of ["out", "stopped"] as const) {
  test(`a kept save of an edit ${left} stays out of this build's Pending changes, pressed and taken up again`, async () => {
    const send = spyOn(api, "send").mockImplementation((request, bounds) => {
      bounds.sent?.(request);
      return Promise.withResolvers<never>().promise;
    });
    const editKey = ["comment-edit", "comment-1"];
    const name = "dispatch.write:send-edit";
    const pressing = mountIndicator();
    let taking: { readonly client: QueryClient; readonly unmount: () => void } | undefined;
    try {
      const request = sentRequest("My edit", null, {
        edit: {
          base: "Base",
          blocks: undefined,
          id: "comment-1",
          ifMatch: '"3"',
          save: saveCommentEdit,
        },
        sendKey: "send-edit",
      });
      act(() => {
        heldSends(pressing.client).send(editKey, request);
      });
      await settle();
      const kept: unknown = JSON.parse(sessionStorage.getItem(name) ?? "null");
      if (kept === null || typeof kept !== "object") {
        throw new Error("expected the save kept in the tab");
      }
      const pressed = {
        held: heldSends(pressing.client).get(editKey)?.status,
        kept: "presentation" in kept ? kept.presentation : undefined,
        shown: screen.queryByTestId("pending-writes"),
      };
      act(() => writesOf(pressing.client).clear());
      sessionStorage.setItem(
        name,
        JSON.stringify(
          left === "stopped"
            ? { ...kept, state: { refusal: { kind: "stopped" }, status: "refused" } }
            : kept
        )
      );
      const sends = send.mock.calls.length;
      taking = mountIndicator();
      const { client } = taking;
      act(() => writesOf(client).resume("alice"));
      await settle();
      const held = heldSends(client).get(editKey);
      expect({
        pressed,
        takenUp: {
          held: held?.status,
          ifMatch: held?.request.edit?.ifMatch,
          sent: send.mock.calls.slice(sends).map(([made]) => made.ifMatch),
          shown: screen.queryByTestId("pending-writes"),
        },
      }).toEqual({
        pressed: { held: "sending", kept: "indicator", shown: null },
        takenUp: {
          held: left === "stopped" ? "refused" : "sending",
          ifMatch: '"3"',
          sent: left === "stopped" ? [] : ['"3"'],
          shown: null,
        },
      });
    } finally {
      taking?.unmount();
      pressing.unmount();
      send.mockRestore();
    }
  });
}

test("the indicator counts the writes out, names a late one, and clears when it lands", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const tab = keptTab();
  const patchIssue = spyOn(api, "patchIssue").mockRejectedValue(refusal);
  const held = Promise.withResolvers<never>();
  const putIssueState = spyOn(api, "putIssueState").mockReturnValue(held.promise);
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);

  try {
    indicatorWrite(writes, "CORE-1 set to done", "PATCH", (bounds) =>
      api.patchIssue("CORE-1", { status: "done" }, bounds)
    );
    indicatorWrite(writes, "CORE-2 pinned", "PUT", (bounds) =>
      api.putIssueState("CORE-2", { pinned: true }, bounds)
    );
    await settle();

    const indicator = await screen.findByTestId("pending-writes");
    expect(within(indicator).getByRole("status").textContent).toBe("Saving 2 changes…");
    expect(
      within(indicator).queryByRole("button", { name: "Stop trying" })
    ).not.toBeInTheDocument();

    await jump(SEND_DEADLINE_MS);
    expect(within(indicator).getByRole("status").textContent).toBe(
      "Dispatch has not confirmed 2 changes — still trying"
    );
    expect(within(indicator).getByText("CORE-1 set to done")).toBeTruthy();
    expect(within(indicator).getByText("CORE-2 pinned")).toBeTruthy();
    expect(within(indicator).getAllByRole("button", { name: "Stop trying" })).toHaveLength(2);

    await user.click(
      within(indicator).getAllByRole("button", { name: "Stop trying" })[0] as Element
    );
    await jump(30 * 60_000);
    expect(
      within(indicator).getByText(/^Not confirmed: CORE-1 set to done — it may have been saved\./)
    ).toBeTruthy();
    expect(within(indicator).getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(within(indicator).getByRole("button", { name: "Discard" })).toBeTruthy();
    expect(within(indicator).getByRole("status").textContent).toBe(
      "Dispatch has not confirmed 1 change — still trying"
    );

    await user.click(within(indicator).getByRole("button", { name: "Discard" }));
    await settle();
    expect(screen.queryByText("CORE-1 set to done")).not.toBeInTheDocument();

    await user.click(within(indicator).getByRole("button", { name: "Stop trying" }));
    await settle();
    held.reject(refusal);
    await jump(30 * 60_000);
    expect(within(indicator).getByRole("button", { name: "Retry" })).toBeTruthy();

    putIssueState.mockResolvedValueOnce({ pinned: true } as never);
    await user.click(within(indicator).getByRole("button", { name: "Retry" }));
    await settle();
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument());
  } finally {
    unmount();
    patchIssue.mockRestore();
    putIssueState.mockRestore();
    tab.close();
    realClock();
  }
});

function ShellPage({ elsewhere }: { readonly elsewhere: boolean }): ReactNode {
  return (
    <>
      {elsewhere ? <button type="button">Elsewhere</button> : null}
      <PendingWritesIndicator />
      <button type="button">Other</button>
      <p>Page text</p>
      <main aria-label="Main content" id="main-content" tabIndex={-1} />
    </>
  );
}

function PressRule(): null {
  const main = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    main.current = document.getElementById("main-content");
  });
  useFocusAfterPress(main);
  return null;
}

function mountOnPage({ pressRule = false }: { readonly pressRule?: boolean } = {}): {
  dropElsewhere: () => void;
  unmount: () => void;
  writes: Writes;
} {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>
      {children}
      {pressRule ? (
        <MemoryRouter>
          <PressRule />
        </MemoryRouter>
      ) : null}
    </QueryClientProvider>
  );
  const view = render(<ShellPage elsewhere />, { wrapper });
  return {
    dropElsewhere: () => view.rerender(<ShellPage elsewhere={false} />),
    unmount: () => view.unmount(),
    writes: writesOf(client),
  };
}

async function lateInlineWrite(writes: Writes, attempt: Promise<never>): Promise<HTMLElement> {
  act(() => {
    void writes
      .run({
        detail: null,
        inline: true,
        kind: plainWrite,
        label: "CORE-1 set to done",
        method: "PATCH",
        presentation: "indicator",
        write: () => attempt,
      })
      .catch(() => undefined);
  });
  await settle();
  await jump(SEND_DEADLINE_MS);
  return within(screen.getByTestId("pending-writes")).getByRole("button", { name: "Stop trying" });
}

test.each([false, true])(
  "a Stop trying pressed by keyboard keeps focus while it stops and returns to its origin or the named main as the indicator goes (scrolled away: %j)",
  async (scrolledAway) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const stopBlurring = emulateChromiumFocusFixup();
    const attempt = Promise.withResolvers<never>();
    const { unmount, writes } = mountOnPage({ pressRule: true });
    const stops = spyOn(writes, "stop");
    const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
    let restoreStopBox = () => {};
    let stopWatching = () => {};
    const scrolls: unknown[] = [];
    try {
      const stop = await lateInlineWrite(writes, attempt.promise);
      const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
      act(() => elsewhere.focus());
      await user.tab();
      expect(stop).toHaveFocus();
      await user.keyboard("{Enter}");
      await settle();
      expect(stop).toHaveTextContent("Stopping…");
      expect(
        stop,
        "Stopping… does not refuse a press while its write's last attempt is out"
      ).toHaveAttribute("aria-disabled", "true");
      expect(
        stop,
        "Stop trying lost the focus while its write's last attempt is out"
      ).toHaveFocus();
      await user.keyboard("{Enter}");
      await settle();
      expect(stops, "a second Enter on Stopping… stopped the write again").toHaveBeenCalledTimes(1);
      expect(stop).toHaveFocus();
      if (scrolledAway) {
        const stopBox = spyOn(stop, "getBoundingClientRect").mockReturnValue(
          new DOMRect(0, -900, 100, 40)
        );
        restoreStopBox = () => stopBox.mockRestore();
        Object.defineProperty(window, "scrollY", {
          configurable: true,
          value: 900,
          writable: true,
        });
        act(() => void document.dispatchEvent(new Event("scroll")));
        await settle();
        expect(stop).toHaveFocus();
      }
      stopWatching = watchScrolls((scroll) => scrolls.push(scroll));

      attempt.reject(refusal);
      await settle();
      await jump(30 * 60_000);
      expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
      const target = scrolledAway ? screen.getByRole("main") : elsewhere;
      expect(target).toHaveFocus();
      expect(readsThePage()).toBe(scrolledAway);
      expect(scrolls).toEqual([]);
      if (scrolledAway) {
        const activated: string[] = [];
        const clicked = () => activated.push("clicked");
        document.addEventListener("click", clicked);
        try {
          await user.keyboard("{Enter} ");
          expect(activated).toEqual([]);
          expect(target).toHaveFocus();
        } finally {
          document.removeEventListener("click", clicked);
        }
      }
    } finally {
      stopWatching();
      restoreStopBox();
      if (scrollY === undefined) Reflect.deleteProperty(window, "scrollY");
      else Object.defineProperty(window, "scrollY", scrollY);
      stops.mockRestore();
      unmount();
      stopBlurring();
      realClock();
    }
  }
);

test("a Discard that takes the indicator away gives the focus to the main region once its origin has gone", async () => {
  const user = userEvent.setup();
  const { dropElsewhere, unmount, writes } = mountOnPage({ pressRule: true });
  try {
    indicatorWrite(writes, "CORE-1 set to done", "PATCH", () => Promise.reject(verdict));
    await settle();
    const indicator = await screen.findByTestId("pending-writes");
    act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
    await user.tab();
    await user.tab();
    expect(within(indicator).getByRole("button", { name: "Discard" })).toHaveFocus();

    dropElsewhere();
    await user.keyboard("{Enter}");
    await settle();
    expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
    expect(document.getElementById("main-content")).toHaveFocus();
    expect(readsThePage()).toBe(true);
  } finally {
    unmount();
  }
});

test("a focus the reader took out of the indicator stays where they took it as the indicator goes", async () => {
  for (const away of ["Other", "Page text"] as const) {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const stopBlurring = emulateChromiumFocusFixup();
    const attempt = Promise.withResolvers<never>();
    const { unmount, writes } = mountOnPage();
    try {
      await lateInlineWrite(writes, attempt.promise);
      act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
      await user.tab();
      await user.keyboard("{Enter}");
      await settle();
      const there = screen.getByText(away);
      await user.click(there);
      const kept = away === "Other" ? there : document.body;
      expect(kept).toHaveFocus();

      attempt.reject(refusal);
      await jump(30 * 60_000);
      expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
      expect(kept).toHaveFocus();
    } finally {
      unmount();
      stopBlurring();
      realClock();
    }
  }
});

test("an Enter just after a stopped change landed late sends no other change", async () => {
  await onPageOnFakeClock(async (user, writes) => {
    const attempt = Promise.withResolvers<void>();
    const sent: string[] = [];
    indicatorWrite(writes, ONE, "PATCH", () => {
      sent.push(ONE);
      return Promise.reject(verdict);
    });
    indicatorWrite(writes, TWO, "PATCH", () => attempt.promise);
    await settle();
    await jump(SEND_DEADLINE_MS);
    act(() => screen.getByRole("button", { name: "Stop trying" }).focus());
    await user.keyboard("{Enter}");
    await tick(5_000);
    attempt.resolve();
    await settle();
    const retry = screen.getByRole("button", { name: "Retry" });
    expect(retry).toHaveFocus();
    await user.keyboard("{Enter}");
    await settle();
    expect(sent).toEqual([ONE]);

    await tick(1_000);
    await user.keyboard("{Enter}");
    await settle();
    expect(sent).toEqual([ONE, ONE]);
  });
});

test("a press that leaves the indicator drawn keeps the focus in it, in the same row first", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const stopBlurring = emulateChromiumFocusFixup();
  const first = Promise.withResolvers<never>();
  const second = Promise.withResolvers<never>();
  const { unmount, writes } = mountOnPage();
  try {
    indicatorWrite(writes, "CORE-1 set to done", "PATCH", () => first.promise);
    indicatorWrite(writes, "CORE-2 set to done", "PATCH", () => second.promise);
    await settle();
    await jump(SEND_DEADLINE_MS);
    const indicator = screen.getByTestId("pending-writes");
    const [firstStop, secondStop] = within(indicator).getAllByRole("button", {
      name: "Stop trying",
    });
    act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
    await user.tab();
    await user.tab();
    expect(secondStop).toHaveFocus();
    await user.keyboard("{Enter}");
    await settle();
    expect(secondStop).toHaveFocus();

    second.reject(refusal);
    await settle();
    await jump(30 * 60_000);
    const line = within(indicator).getByText(/^Not confirmed: CORE-2 set to done/);
    const stopped = within(line.closest("li") as HTMLElement);
    expect(stopped.getByRole("button", { name: "Retry" })).toHaveFocus();

    await user.tab();
    expect(stopped.getByRole("button", { name: "Discard" })).toHaveFocus();
    await user.keyboard("{Enter}");
    await settle();
    expect(within(indicator).queryByText(/CORE-2/)).not.toBeInTheDocument();
    expect(firstStop).toHaveFocus();

    const stopping = () => writes.rows().map((row) => row.status === "late" && row.stopping);
    await user.keyboard("{Enter}");
    await settle();
    expect(stopping(), "a second Enter stopped the next change").toEqual([false]);
    await tick(1_000);
    await user.keyboard("{Enter}");
    await settle();
    expect(stopping()).toEqual([true]);
  } finally {
    unmount();
    stopBlurring();
    realClock();
  }
});

async function twoRefusedWrites(
  writes: Writes
): Promise<{ discard: HTMLElement; indicator: HTMLElement }> {
  indicatorWrite(writes, "CORE-1 set to done", "PATCH", () => Promise.reject(verdict));
  indicatorWrite(writes, "CORE-2 set to done", "PATCH", () => Promise.reject(verdict));
  await settle();
  const indicator = screen.getByTestId("pending-writes");
  const line = within(indicator).getByText(/^Not saved: CORE-2 set to done/);
  const discard = within(line.closest("li") as HTMLElement).getByRole("button", {
    name: "Discard",
  });
  return { discard, indicator };
}

test("a Discard pressed by pointer that takes its row away moves the focus to no other row's control", async () => {
  const user = userEvent.setup();
  const { unmount, writes } = mountOnPage();
  try {
    const { discard, indicator } = await twoRefusedWrites(writes);

    await user.click(discard);
    await settle();
    expect(within(indicator).queryByText(/CORE-2/)).not.toBeInTheDocument();
    expect(document.body).toHaveFocus();
  } finally {
    unmount();
  }
});

const ONE = "CORE-1 set to done";
const TWO = "CORE-2 set to done";

async function twoRefusedRows(
  writes: Writes,
  again: () => Promise<unknown>
): Promise<{ attempts: string[]; row: (label: string) => ReturnType<typeof within> }> {
  const attempts: string[] = [];
  for (const label of [ONE, TWO]) {
    indicatorWrite(writes, label, "PATCH", () => {
      attempts.push(label);
      const first = attempts.filter((sent) => sent === label).length === 1;
      return first ? Promise.reject(verdict) : again();
    });
  }
  await settle();
  const indicator = screen.getByTestId("pending-writes");
  const row = (label: string) =>
    within(
      within(indicator)
        .getByText(new RegExp(`^Not saved: ${label}`))
        .closest("li") as HTMLElement
    );
  return { attempts, row };
}

for (const beside of [true, false]) {
  test(`a Retry pressed by pointer that takes its row away, ${beside ? "beside another change" : "the only one"}, puts the focus on the page's main content before its answer`, async () => {
    const user = userEvent.setup();
    const stopBlurring = emulateChromiumFocusFixup();
    const { unmount, writes } = mountOnPage({ pressRule: true });
    const answer = Promise.withResolvers<null>();
    try {
      const { attempts, row } = await twoRefusedRows(writes, () => answer.promise);
      if (!beside) act(() => writes.discard(writes.rows()[1]?.id ?? 0));
      const retry = row(ONE).getByRole("button", { name: "Retry" });
      await user.click(retry);
      await settle();
      expect(attempts).toEqual([ONE, TWO, ONE]);
      expect(retry).not.toBeInTheDocument();
      expect(document.getElementById("main-content")).toHaveFocus();
      expect(readsThePage()).toBe(true);

      answer.resolve(null);
      await settle();
      expect(document.getElementById("main-content")).toHaveFocus();
      expect(readsThePage()).toBe(true);
    } finally {
      unmount();
      stopBlurring();
    }
  });
}

for (const [press, by] of [
  ["Retry", "keyboard"],
  ["Discard", "pointer"],
] as const) {
  test(`a ${press} pressed by ${by} on the only change leaves the page's own keys working`, async () => {
    const user = userEvent.setup();
    const stopBlurring = emulateChromiumFocusFixup();
    const { unmount, writes } = mountOnPage({ pressRule: true });
    try {
      let tries = 0;
      indicatorWrite(writes, ONE, "PATCH", () => {
        tries += 1;
        return tries === 1 ? Promise.reject(verdict) : new Promise(() => undefined);
      });
      await settle();
      const pressed = screen.getByRole("button", { name: press });
      if (by === "pointer") await user.click(pressed);
      else {
        act(() => pressed.focus());
        await user.keyboard("{Enter}");
      }
      await settle();
      await afterFrameAndTasks();
      expect(pressed).not.toBeInTheDocument();
      expect(document.getElementById("main-content")).toHaveFocus();
      expect(readsThePage()).toBe(true);
    } finally {
      unmount();
      stopBlurring();
    }
  });
}

for (const press of ["Retry", "Discard"] as const) {
  test(`a ${press} pressed by keyboard hands the focus on after a clicked Stop trying of another change went with its answer`, async () => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const stopBlurring = emulateChromiumFocusFixup();
    const { unmount, writes } = mountOnPage({ pressRule: true });
    const late = Promise.withResolvers<never>();
    const again = Promise.withResolvers<never>();
    try {
      let tries = 0;
      indicatorWrite(writes, ONE, "PATCH", () => late.promise);
      indicatorWrite(writes, TWO, "PATCH", () => {
        tries += 1;
        return tries === 1 ? Promise.reject(verdict) : again.promise;
      });
      await settle();
      await jump(SEND_DEADLINE_MS);
      const stop = screen.getByRole("button", { name: "Stop trying" });
      const line = screen.getByText(new RegExp(`^Not saved: ${TWO}`));
      const pressed = within(line.closest("li") as HTMLElement).getByRole("button", {
        name: press,
      });
      await user.click(stop);
      for (let tabs = press === "Retry" ? 1 : 2; tabs > 0; tabs -= 1) await user.tab();
      late.reject(refusal);
      await settle();
      expect(stop).not.toBeInTheDocument();
      expect(pressed).toHaveFocus();

      await tick(1_000);
      await user.keyboard("{Enter}");
      await tick(1_000, 100);
      expect(pressed).not.toBeInTheDocument();
      expect(screen.getByRole("button", { name: "Retry" })).toHaveFocus();
    } finally {
      unmount();
      stopBlurring();
      realClock();
    }
  });
}

for (const { beside, by, lands } of [
  { beside: true, by: "a click", lands: "main" },
  { beside: false, by: "a click", lands: "main" },
  { beside: true, by: "Tab, then a click", lands: "Retry" },
  { beside: false, by: "Tab, then a click", lands: "main" },
  { beside: true, by: "a click, then a click elsewhere", lands: "body" },
] as const) {
  test(`Stop trying pressed by ${by}, ${beside ? "beside another change" : "the only one"}, leaves the focus on ${{ body: "the page, where the reader put it", main: "the page's main content", Retry: "the next change" }[lands]} once its change is saved`, async () => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const stopBlurring = emulateChromiumFocusFixup();
    const { unmount, writes } = mountOnPage({ pressRule: true });
    const late = Promise.withResolvers<null>();
    try {
      indicatorWrite(writes, ONE, "PATCH", () => late.promise);
      if (beside) indicatorWrite(writes, TWO, "PATCH", () => Promise.reject(verdict));
      await settle();
      await jump(SEND_DEADLINE_MS);
      const stop = screen.getByRole("button", { name: "Stop trying" });
      if (by === "Tab, then a click") act(() => stop.focus());
      await user.click(stop);
      await tick(5_000, 500);
      expect(stop).toHaveFocus();
      if (lands === "body") await user.click(screen.getByText("Page text"));

      late.resolve(null);
      await tick(1_000, 100);
      expect(stop).not.toBeInTheDocument();
      const place = {
        body: () => document.body,
        main: () => screen.getByRole("main"),
        Retry: () => screen.getByRole("button", { name: "Retry" }),
      }[lands]();
      expect(place).toHaveFocus();
      expect(readsThePage()).toBe(lands !== "Retry");
    } finally {
      unmount();
      stopBlurring();
      realClock();
    }
  });
}

async function onPageOnFakeClock(
  body: (user: UserEvent, writes: Writes) => Promise<void>
): Promise<void> {
  jest.useFakeTimers();
  const stopBlurring = emulateChromiumFocusFixup();
  const { unmount, writes } = mountOnPage();
  try {
    await body(userOnFakeClock(), writes);
  } finally {
    unmount();
    stopBlurring();
    realClock();
  }
}

test("Enter pressed twice on one row's Retry sends no other change until a second has passed", async () => {
  await onPageOnFakeClock(async (user, writes) => {
    const { attempts, row } = await twoRefusedRows(writes, () => Promise.resolve(undefined));
    const next = row(TWO).getByRole("button", { name: "Retry" });
    act(() => row(ONE).getByRole("button", { name: "Retry" }).focus());
    await user.keyboard("{Enter}");
    await settle();
    expect(screen.queryByText(new RegExp(ONE))).not.toBeInTheDocument();
    expect(next).toHaveFocus();

    await tick(150);
    await user.keyboard("{Enter}");
    await settle();
    expect(attempts).toEqual([ONE, TWO, ONE]);

    await tick(1_000);
    await user.keyboard("{Enter}");
    await settle();
    expect(attempts).toEqual([ONE, TWO, ONE, TWO]);
  });
});

test("Enter pressed twice on one row's Discard takes that change away and sends no other", async () => {
  await onPageOnFakeClock(async (user, writes) => {
    const { attempts, row } = await twoRefusedRows(writes, () => Promise.resolve(undefined));
    const next = row(TWO).getByRole("button", { name: "Retry" });
    act(() => row(ONE).getByRole("button", { name: "Discard" }).focus());
    await user.keyboard("{Enter}");
    await settle();
    expect(screen.queryByText(new RegExp(ONE))).not.toBeInTheDocument();
    expect(next).toHaveFocus();

    await tick(150);
    await user.keyboard("{Enter}");
    await settle();
    expect(attempts).toEqual([ONE, TWO]);
    expect(next).toBeInTheDocument();
  });
});

test("a Retry refused again sends again at once, and another row's Discard waits out the second for a like press alone", async () => {
  await onPageOnFakeClock(async (user, writes) => {
    const { attempts, row } = await twoRefusedRows(
      writes,
      () => new Promise((_, reject) => setTimeout(() => reject(verdict), 150))
    );
    act(() => row(ONE).getByRole("button", { name: "Retry" }).focus());
    await user.keyboard("{Enter}");
    await settle();
    expect(screen.queryByText(new RegExp(ONE))).not.toBeInTheDocument();
    await tick(150);
    await settle();
    act(() => row(ONE).getByRole("button", { name: "Retry" }).focus());
    await tick(150);
    await user.keyboard("{Enter}");
    await settle();
    expect(attempts).toEqual([ONE, TWO, ONE, ONE]);

    const discard = row(TWO).getByRole("button", { name: "Discard" });
    act(() => discard.focus());
    await tick(150);
    await user.keyboard("{Enter}");
    await settle();
    expect(discard).toBeInTheDocument();

    await user.keyboard(" ");
    await settle();
    expect(screen.queryByText(new RegExp(TWO))).not.toBeInTheDocument();
    expect(attempts).toEqual([ONE, TWO, ONE, ONE]);
  });
});

test("a second Enter after a Retry never discards the change it retried", async () => {
  await onPageOnFakeClock(async (user, writes) => {
    const { row } = await twoRefusedRows(writes, () => Promise.reject(verdict));
    act(() => row(ONE).getByRole("button", { name: "Retry" }).focus());
    await user.keyboard("{Enter}");
    await settle();
    const discard = row(ONE).getByRole("button", { name: "Discard" });
    act(() => discard.focus());
    await tick(150);
    await user.keyboard("{Enter}");
    await settle();
    expect(discard).toBeInTheDocument();

    await tick(1_000);
    await user.keyboard("{Enter}");
    await settle();
    expect(screen.queryByText(new RegExp(ONE))).not.toBeInTheDocument();
  });
});

test("Enter on one row's Discard and again on the next row's Discard takes the first change away alone", async () => {
  await onPageOnFakeClock(async (user, writes) => {
    const { attempts, row } = await twoRefusedRows(writes, () => Promise.resolve(undefined));
    const next = row(TWO).getByRole("button", { name: "Discard" });
    act(() => row(ONE).getByRole("button", { name: "Discard" }).focus());
    await user.keyboard("{Enter}");
    await settle();
    expect(screen.queryByText(new RegExp(ONE))).not.toBeInTheDocument();

    act(() => next.focus());
    await tick(150);
    await user.keyboard("{Enter}");
    await settle();
    expect(next).toBeInTheDocument();

    await tick(1_000);
    await user.keyboard("{Enter}");
    await settle();
    expect(screen.queryByText(new RegExp(TWO))).not.toBeInTheDocument();
    expect(attempts).toEqual([ONE, TWO]);
  });
});

test("a write that lands by itself, or is refused, while its Stop trying holds the focus leaves the focus on the body and scrolls nothing", async () => {
  for (const end of ["lands", "is refused"] as const) {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const second = Promise.withResolvers<unknown>();
    const { unmount, writes } = mountOnPage();
    const moves = watchMoves();
    try {
      indicatorWrite(writes, "CORE-1 set to done", "PATCH", () => new Promise(() => undefined));
      indicatorWrite(writes, "CORE-2 set to done", "PATCH", () => second.promise);
      await settle();
      await jump(SEND_DEADLINE_MS);
      const indicator = screen.getByTestId("pending-writes");
      const [, secondStop] = within(indicator).getAllByRole("button", {
        name: "Stop trying",
      });
      act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
      await user.tab();
      await user.tab();
      expect(secondStop).toHaveFocus();

      const asked = moves.focused.length;
      if (end === "lands") second.resolve(null);
      else second.reject(verdict);
      await settle();
      expect(secondStop, `the write that ${end} kept its Stop trying`).not.toBeInTheDocument();
      if (end === "is refused") {
        expect(
          within(indicator).getByRole("button", { name: "Retry" }),
          "the Retry a refused write's row draws took the focus"
        ).not.toHaveFocus();
      }
      expect(
        document.body,
        `a write that ${end} by itself moved the focus off the page's body`
      ).toHaveFocus();
      expect(moves.focused.slice(asked)).toEqual([]);
      expect(moves.scrolled).toEqual([]);
    } finally {
      moves.restore();
      unmount();
      realClock();
    }
  }
});

function scrollAway(away: RegExp): () => void {
  const style = document.createElement("style");
  style.textContent = ".overflow-y-auto{overflow-y:auto}";
  document.head.append(style);
  const real = Element.prototype.getBoundingClientRect;
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    if (this.matches('[data-testid="pending-writes"] [aria-label="Each pending change"]')) {
      return new DOMRect(0, 400, 400, 192);
    }
    if (this.matches("button") && this.textContent === "Elsewhere") {
      return new DOMRect(0, -200, 80, 28);
    }
    const row = this.closest("[data-pending-write]");
    if (row === null) return real.call(this);
    return new DOMRect(0, away.test(row.textContent ?? "") ? 300 : 450, 80, 28);
  });
  return () => {
    boxes.mockRestore();
    style.remove();
  };
}

async function tabTo(user: UserEvent, control: HTMLElement): Promise<void> {
  act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
  for (let tabs = 0; tabs < 10 && document.activeElement !== control; tabs += 1) {
    await user.tab();
  }
  expect(control).toHaveFocus();
}

// If this test fails because it is brittle, delete it.
for (const press of ["Stop trying", "Retry", "Discard"] as const) {
  test(`a ${press} pressed by keyboard that takes its row away puts the focus on a control of the indicator in sight, else on a named region without scrolling`, async () => {
    for (const { shown, scrolledAway } of [
      { shown: true, scrolledAway: false },
      { shown: false, scrolledAway: false },
      ...(press === "Stop trying"
        ? [
            { shown: true, scrolledAway: true },
            { shown: false, scrolledAway: true },
          ]
        : []),
    ]) {
      jest.useFakeTimers();
      const user = userOnFakeClock();
      const last = Promise.withResolvers<never>();
      const { unmount, writes } = mountOnPage();
      const laidOut = scrollAway(/CORE-1/);
      const moves = watchMoves();
      const scrolls: unknown[] = [];
      let stopWatching = () => {};
      const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
      let restorePressedBox = () => {};
      try {
        indicatorWrite(writes, "CORE-1 set to done", "PATCH", () => Promise.reject(verdict));
        if (press === "Stop trying") {
          act(() => {
            void writes
              .run({
                detail: null,
                inline: true,
                kind: plainWrite,
                label: "CORE-2 set to done",
                method: "PATCH",
                presentation: "indicator",
                write: () => last.promise,
              })
              .catch(() => undefined);
          });
        } else {
          let attempts = 0;
          indicatorWrite(writes, "CORE-2 set to done", "PATCH", () => {
            attempts += 1;
            return attempts === 1 ? Promise.reject(verdict) : last.promise;
          });
        }
        if (shown) {
          indicatorWrite(writes, "CORE-3 set to done", "PATCH", () => Promise.reject(verdict));
        }
        await settle();
        if (press === "Stop trying") await jump(SEND_DEADLINE_MS);
        const indicator = screen.getByTestId("pending-writes");
        const second = within(indicator)
          .getByText(/CORE-2/)
          .closest("li") as HTMLElement;
        const pressed = within(second).getByRole("button", { name: press });
        await tabTo(user, pressed);

        const asked = moves.focused.length;
        await user.keyboard("{Enter}");
        if (scrolledAway) {
          const pressedBox = spyOn(pressed, "getBoundingClientRect").mockReturnValue(
            new DOMRect(0, -900, 100, 40)
          );
          restorePressedBox = () => pressedBox.mockRestore();
          Object.defineProperty(window, "scrollY", {
            configurable: true,
            value: 900,
            writable: true,
          });
          act(() => void document.dispatchEvent(new Event("scroll")));
          await settle();
          expect(pressed).toHaveFocus();
        }
        stopWatching = watchScrolls((scroll) => scrolls.push(scroll));
        if (press === "Stop trying") last.reject(refusal);
        await settle();
        expect(within(indicator).queryByText(/CORE-2/)).not.toBeInTheDocument();
        const landed = scrolledAway
          ? indicator
          : shown
            ? within(
                within(indicator)
                  .getByText(/CORE-3/)
                  .closest("li") as HTMLElement
              ).getByRole("button", { name: "Retry" })
            : document.getElementById("main-content");
        if (landed === null) throw new Error("the page draws no main content");
        expect(landed).toHaveFocus();
        expect(moves.focused.slice(asked)).toEqual([
          { options: { preventScroll: true }, target: landed },
        ]);
        expect(moves.scrolled).toEqual([]);
        expect(scrolls).toEqual([]);
        if (scrolledAway) {
          const activated: string[] = [];
          indicator.addEventListener("click", () => activated.push("clicked"));
          await user.keyboard("{Enter} ");
          expect(landed).toHaveFocus();
          expect(activated).toEqual([]);
          await user.tab();
          expect(within(indicator).getAllByRole("button")[0]).toHaveFocus();
        }
      } finally {
        stopWatching();
        restorePressedBox();
        if (scrollY === undefined) Reflect.deleteProperty(window, "scrollY");
        else Object.defineProperty(window, "scrollY", scrollY);
        moves.restore();
        laidOut();
        unmount();
        realClock();
      }
    }
  });
}

test("a refused write names Dispatch's reason in a line that is no alert, and Retry sends it again", async () => {
  const user = userEvent.setup();
  const tab = keptTab();
  const patchIssue = spyOn(api, "patchIssue").mockRejectedValueOnce(verdict);
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);

  try {
    indicatorWrite(writes, "CORE-1 set to done", "PATCH", (bounds) =>
      api.patchIssue("CORE-1", { status: "done" }, bounds)
    );
    await settle();

    const indicator = await screen.findByTestId("pending-writes");
    expect(
      within(indicator).getByText("Not saved: CORE-1 set to done — the status cannot change now")
    ).toBeTruthy();
    expect(within(indicator).queryByRole("alert")).toBeNull();
    expect(within(indicator).queryByRole("status")).not.toBeInTheDocument();

    patchIssue.mockResolvedValueOnce({ key: "CORE-1" } as never);
    await user.click(within(indicator).getByRole("button", { name: "Retry" }));
    await settle();
    expect(patchIssue).toHaveBeenCalledTimes(2);
    expect(patchIssue.mock.calls[1]?.[2]?.key).not.toBe(patchIssue.mock.calls[0]?.[2]?.key);
    await waitFor(() => expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument());
  } finally {
    unmount();
    patchIssue.mockRestore();
    tab.close();
  }
});

test("the writes indicator keeps the ownership refusal and offers only Discard", async () => {
  const { client, unmount } = mountIndicator();
  const reason = "Only the person who turned on the check-in can move it.";
  try {
    indicatorWrite(writesOf(client), "Check-in moved", "PATCH", async () => {
      throw new ApiError(403, { code: "CHECK_IN_NOT_OWNER", error: reason });
    });
    const indicator = within(await screen.findByTestId("pending-writes"));
    await indicator.findByText(`Not saved: Check-in moved — ${reason}`);
    expect(indicator.getByRole("button", { name: "Discard" })).toBeVisible();
    expect(indicator.queryByRole("button", { name: "Retry" })).toBeNull();
  } finally {
    unmount();
  }
});

const patch = { body: { status: "done" }, method: "PATCH", path: "/api/v1/issues/CORE-1" } as const;

test("a write waiting its turn reads Waiting to send and can be discarded", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  const sends = answerSends();
  let secondSent = 0;
  try {
    const press = (label: string, answer: () => Promise<unknown>) =>
      act(() => {
        void writes
          .run({
            detail: null,
            kind: plainWrite,
            label,
            presentation: "indicator",
            request: sends.answer({ ...patch }, answer),
            target: "issue:CORE-1",
          })
          .catch(() => undefined);
      });
    press("CORE-1 set to backlog", () => Promise.withResolvers<never>().promise);
    press("CORE-1 set to done", async () => {
      secondSent += 1;
      return {};
    });
    await settle();
    const indicator = screen.getByTestId("pending-writes");
    expect(within(indicator).getByRole("status").textContent).toBe("Saving 1 change…");
    expect(indicator).toHaveTextContent("CORE-1 set to done — Waiting to send");
    await user.click(within(indicator).getByRole("button", { name: "Discard" }));
    await settle();
    expect(indicator.textContent).not.toContain("Waiting to send");
    expect(writes.rows().map((row) => row.label)).toEqual(["CORE-1 set to backlog"]);
    expect(secondSent).toBe(0);
  } finally {
    sends.restore();
    unmount();
    realClock();
  }
});

test("an upload in progress reads Uploading… N% until an attempt fails", async () => {
  jest.useFakeTimers();
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  const first = Promise.withResolvers<never>();
  let attempts = 0;
  try {
    indicatorWrite(writes, "Upload of spec.md", "POST", (bounds) => {
      attempts += 1;
      bounds.sent?.({
        body: { name: "spec.md" },
        method: "POST",
        path: "/api/v1/issues/CORE-1/artifacts",
      });
      if (attempts > 1) return Promise.withResolvers<never>().promise;
      bounds.progress?.(40, 100);
      return first.promise;
    });
    await settle();
    await jump(SEND_DEADLINE_MS + 1_000);
    const indicator = screen.getByTestId("pending-writes");
    expect(within(indicator).getByRole("status").textContent).toBe("Saving 1 change…");
    expect(indicator).toHaveTextContent("Upload of spec.md — Uploading… 40%");
    expect(indicator.textContent).not.toContain("still trying");

    first.reject(refusal);
    await settle();
    expect(within(indicator).getByRole("status").textContent).toBe(
      "Dispatch has not confirmed 1 change — still trying"
    );
    expect(indicator.textContent).not.toContain("Uploading…");
  } finally {
    unmount();
    realClock();
  }
});

test("a write whose key has run out says a Retry saves it again, with Retry and Discard", async () => {
  const spent = keyMinted(Date.now() - IDEMPOTENCY_KEY_TTL_MS);
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  let attempts = 0;

  try {
    act(() => {
      void writes
        .run({
          detail: null,
          key: spent,
          kind: plainWrite,
          label: "CORE-1 set to done",
          method: "PATCH",
          presentation: "indicator",
          write: (bounds) => {
            attempts += 1;
            bounds.sent?.({
              body: { status: "done" },
              method: "PATCH",
              path: "/api/v1/issues/CORE-1",
            });
            return Promise.reject(refusal);
          },
        })
        .catch(() => undefined);
    });
    await settle();
    await jump(FIRST_BACKOFF_MS);
    await settle();

    const indicator = screen.getByTestId("pending-writes");
    expect(
      within(indicator).getByText(
        `Not confirmed: CORE-1 set to done — it may have been saved. ${expiredRetryNote("saved")}`
      )
    ).toBeTruthy();
    expect(within(indicator).queryByRole("alert")).toBeNull();
    expect(attempts).toBe(1);
    expect(within(indicator).getByRole("button", { name: "Retry" })).toBeTruthy();

    await user.click(within(indicator).getByRole("button", { name: "Discard" }));
    await settle();
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    unmount();
    realClock();
  }
});

const draftedWrite = defineWriteKind<{ readonly text: string }>({
  draft: (write) => write.detail.text,
  kept: (value): value is { readonly text: string } =>
    typeof value === "object" && value !== null && typeof Reflect.get(value, "text") === "string",
  name: "test-line-draft",
});

function resumedRefusal(
  writes: Writes,
  write: { kind: string; detail: unknown; label: string },
  refusal: { status: number; code: string; message: string }
): void {
  const key = keyMinted(Date.now());
  sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      ...write,
      carried: "PATCH",
      key,
      login: "alice",
      presentation: "indicator",
      pressedAt: Date.now(),
      request: { body: { advances: [], advances_revision: 41 }, method: "PATCH", path: "/x" },
      sent: true,
      state: { refusal: { ...refusal, kind: "api" }, status: "refused" },
      target: null,
      version: 1,
    })
  );
  act(() => writes.resume("alice"));
}

test("a conflict reads why, offers the reader's text to copy and Discard, and no Retry", async () => {
  const user = userEvent.setup();
  const writeText = jest.fn(async (_text: string) => undefined);
  const clipboard = navigator.clipboard;
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  const text = "My title,\n  on two lines";
  try {
    act(() => {
      void writes
        .run({
          detail: { text },
          kind: draftedWrite,
          label: "Rename the priority “P1”",
          method: "PATCH",
          presentation: "indicator",
          write: () =>
            Promise.reject(
              new ApiError(409, { code: "PRIORITY_CHANGED", error: "the title was written" })
            ),
        })
        .catch(() => undefined);
    });
    await settle();
    const indicator = await screen.findByTestId("pending-writes");
    expect(
      within(indicator).getByText(
        "Not saved because another person changed it: Rename the priority “P1”"
      )
    ).toBeTruthy();
    expect(within(indicator).queryByText(/^Not saved:/)).toBeNull();
    expect(within(indicator).getByRole("note", { name: "Your text:" }).textContent).toBe(text);
    expect(within(indicator).queryByRole("button", { name: "Retry" })).toBeNull();

    await user.click(within(indicator).getByRole("button", { name: "Copy your text" }));
    expect(writeText).toHaveBeenCalledWith(text);
    expect(await within(indicator).findByRole("button", { name: "Copied" })).toBeTruthy();

    await user.click(within(indicator).getByRole("button", { name: "Discard" }));
    await settle();
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    unmount();
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: clipboard });
  }
});

test("a conflict's Copy your text button reports copy failure rather than Copied when copying fails", async () => {
  const user = userEvent.setup();
  const restoreCopy = stubFailedCopy();
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  const text = "My title,\n  on two lines";
  try {
    act(() => {
      void writes
        .run({
          detail: { text },
          kind: draftedWrite,
          label: "Rename the priority “P1”",
          method: "PATCH",
          presentation: "indicator",
          write: () =>
            Promise.reject(
              new ApiError(409, { code: "PRIORITY_CHANGED", error: "the title was written" })
            ),
        })
        .catch(() => undefined);
    });
    await settle();
    const indicator = await screen.findByTestId("pending-writes");

    await user.click(within(indicator).getByRole("button", { name: "Copy your text" }));
    expect(
      await within(indicator).findByRole("button", { name: "Copy failed - select the text" })
    ).toBeTruthy();
    expect(within(indicator).queryByRole("button", { name: "Copied" })).toBeNull();
  } finally {
    unmount();
    restoreCopy();
  }
});

test("a conflict a page holds is not on the line, and is again once the page hands it back", async () => {
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  try {
    resumedRefusal(
      writes,
      { detail: { text: "My title" }, kind: draftedWrite.name, label: "Rename the priority “P1”" },
      { code: "PRIORITY_CHANGED", message: "the title was written", status: 409 }
    );
    await settle();
    const id = writes.rows()[0]?.id ?? 0;
    expect(await screen.findByTestId("pending-writes")).toBeTruthy();
    act(() => {
      expect(writes.claim(id)).toBe(true);
    });
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(writes.rows()).toMatchObject([{ claimed: true, status: "refused" }]);

    act(() => writes.unclaim(id));
    const indicator = await screen.findByTestId("pending-writes");
    expect(
      within(indicator).getByText(
        "Not saved because another person changed it: Rename the priority “P1”"
      )
    ).toBeTruthy();
    expect(within(indicator).getByRole("note", { name: "Your text:" }).textContent).toBe(
      "My title"
    );
    expect(within(indicator).queryByRole("button", { name: "Retry" })).toBeNull();
  } finally {
    unmount();
  }
});

test("a resumed Advances refusal reads as a conflict, with no Retry and nothing to copy", async () => {
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  try {
    resumedRefusal(
      writes,
      { detail: null, kind: plainWrite.name, label: "Advances of CORE-9" },
      { code: "ADVANCES_REVISION", message: "advances revision 41 is stale", status: 409 }
    );
    await settle();
    const indicator = await screen.findByTestId("pending-writes");
    expect(
      within(indicator).getByText("Not saved because another person changed it: Advances of CORE-9")
    ).toBeTruthy();
    expect(within(indicator).queryByRole("button", { name: "Retry" })).toBeNull();
    expect(within(indicator).queryByRole("button", { name: "Copy your text" })).toBeNull();
    expect(within(indicator).getByRole("button", { name: "Discard" })).toBeTruthy();
  } finally {
    unmount();
  }
});

test("an Agree refused because its answer was replaced says so, with Discard and no Retry", async () => {
  const user = userEvent.setup();
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  try {
    resumedRefusal(
      writes,
      { detail: null, kind: plainWrite.name, label: "Answer agreed" },
      { code: "ANSWER_NOT_CURRENT", message: "the answer was replaced", status: 409 }
    );
    await settle();
    const indicator = await screen.findByTestId("pending-writes");
    expect(
      within(indicator).getByText(
        "Not saved because a newer answer replaced the one it was for: Answer agreed"
      )
    ).toBeTruthy();
    expect(within(indicator).queryByRole("button", { name: "Retry" })).toBeNull();
    await user.click(within(indicator).getByRole("button", { name: "Discard" }));
    await settle();
    expect(screen.queryByTestId("pending-writes")).toBeNull();
  } finally {
    unmount();
  }
});

test("a new priority whose id is taken reads why, with its title to copy and no Retry", async () => {
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  try {
    resumedRefusal(
      writes,
      { detail: { text: "Evals now" }, kind: draftedWrite.name, label: "New priority “Evals now”" },
      { code: "PRIORITY_EXISTS", message: "a priority evals-now is written", status: 409 }
    );
    await settle();
    const indicator = await screen.findByTestId("pending-writes");
    expect(
      within(indicator).getByText(
        "Not saved because a priority with that id already exists: New priority “Evals now”"
      )
    ).toBeTruthy();
    expect(within(indicator).getByRole("note", { name: "Your text:" }).textContent).toBe(
      "Evals now"
    );
    expect(within(indicator).queryByRole("button", { name: "Retry" })).toBeNull();
  } finally {
    unmount();
  }
});

test("a 500 refusal still reads Not saved with its reason in a line that is no alert, Retry and Discard", async () => {
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  try {
    resumedRefusal(
      writes,
      { detail: { text: "Mine" }, kind: draftedWrite.name, label: "Rename the priority “P1”" },
      { code: "INTERNAL", message: "the server failed", status: 500 }
    );
    await settle();
    const indicator = await screen.findByTestId("pending-writes");
    expect(
      within(indicator).getByText("Not saved: Rename the priority “P1” — the server failed")
    ).toBeTruthy();
    expect(within(indicator).queryByRole("alert")).toBeNull();
    expect(within(indicator).getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(within(indicator).getByRole("button", { name: "Discard" })).toBeTruthy();
    expect(within(indicator).queryByRole("button", { name: "Copy your text" })).toBeNull();
  } finally {
    unmount();
  }
});

async function stoppedIn(method: WriteMethod, label: string, path = "/api/v1/issues/CORE-1") {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { client, unmount } = mountIndicator();
  indicatorWrite(writesOf(client), label, method, (bounds) => {
    bounds.sent?.({ method, path });
    return Promise.reject(refusal);
  });
  await settle();
  await jump(SEND_DEADLINE_MS);
  const indicator = screen.getByTestId("pending-writes");
  await user.click(within(indicator).getByRole("button", { name: "Stop trying" }));
  await jump(30 * 60_000);
  return { indicator, unmount };
}

test("a stopped write that sends no key says its Retry sends the same change again", async () => {
  const { indicator, unmount } = await stoppedIn("DELETE", "Source removed");
  try {
    expect(
      within(indicator).getByText(
        "Not confirmed: Source removed — it may have been saved. A Retry sends the same change again, which is the same however often it is made."
      )
    ).toBeTruthy();
  } finally {
    unmount();
    realClock();
  }
});

test("a stopped write that goes under its key says its Retry asks again under that key", async () => {
  const { indicator, unmount } = await stoppedIn("PATCH", "CORE-1 set to done");
  try {
    expect(
      within(indicator).getByText(
        `Not confirmed: CORE-1 set to done — it may have been saved. ${sameKeyRetryNote("saved")}`
      )
    ).toBeTruthy();
  } finally {
    unmount();
    realClock();
  }
});

test.each([
  {
    label: "Ask handed to bob",
    made: "made",
    request: askHandOnRequest("ask-1", "bob"),
    unsure: "Not confirmed: Ask handed to bob — it may have been made.",
  },
  {
    label: "Claim on CORE-1 released",
    made: "saved",
    request: claimReleaseRequest("CORE-1"),
    unsure: "Not confirmed: Claim on CORE-1 released — it may have been saved.",
  },
])(
  "a stopped $label does not say that a Retry makes no difference, now or after a reload",
  async ({ label, made, request, unsure }) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const first = mountIndicator();
    const said = () =>
      within(screen.getByTestId("pending-writes")).getByText(/^Not confirmed/).textContent;
    let unmount = first.unmount;
    try {
      act(() => {
        void writesOf(first.client)
          .run({
            detail: null,
            kind: plainWrite,
            label,
            made,
            method: request.method,
            presentation: "indicator",
            write: (bounds) => {
              bounds.sent?.(request);
              return Promise.reject(refusal);
            },
          })
          .catch(() => undefined);
      });
      await settle();
      await jump(SEND_DEADLINE_MS);
      await user.click(screen.getByRole("button", { name: "Stop trying" }));
      await jump(30 * 60_000);
      expect(said()).toBe(unsure);
      expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();

      const key = writesOf(first.client).rows()[0]?.key ?? "";
      const kept = keptWriteOf(key);
      first.unmount();
      const second = mountIndicator();
      unmount = second.unmount;
      window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(kept));
      act(() => writesOf(second.client).resume("alice"));
      await settle();
      expect(said()).toBe(unsure);
    } finally {
      unmount();
      realClock();
      window.sessionStorage.clear();
    }
  }
);

test("a stopped PUT that went under its key says how long its Retry is the same change, and what to check after that", async () => {
  const path = "/api/v2/members/member%40example.com";
  const { indicator, unmount } = await stoppedIn("PUT", "Member kind for member", path);
  try {
    expect(within(indicator).getByText(/^Not confirmed/u).textContent).toBe(
      "Not confirmed: Member kind for member — it may have been saved. Retry sends it again. If " +
        "you retry within 24 hours of the first try, Dispatch makes this change only once. After " +
        "24 hours, a Retry is a new write, so check first that nobody has made a newer change."
    );
  } finally {
    unmount();
    realClock();
  }
});

test("a write a reload interrupted says what its Retry does by whether it sends a key", async () => {
  const key = "kept-pin";
  window.sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      carried: "PUT",
      detail: null,
      key,
      keyed: false,
      kind: plainWrite.name,
      label: "CORE-2 pinned",
      login: "alice",
      presentation: "indicator",
      pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1,
      request: { body: { pinned: true }, method: "PUT", path: "/api/v1/me/issues/CORE-2/state" },
      sent: true,
      state: { status: "sending" },
      target: null,
      version: 1,
    })
  );
  const { client, unmount } = mountIndicator();
  try {
    act(() => writesOf(client).resume("alice"));
    expect(
      await screen.findByText(
        "Not confirmed: CORE-2 pinned — it may have been saved. A Retry sends the same change again, which is the same however often it is made."
      )
    ).toBeTruthy();
  } finally {
    unmount();
    window.sessionStorage.removeItem(`dispatch.write:${key}`);
  }
});

test("unknown outcome: a stopped write reads Not confirmed with what it may have been, with no alert, and its Retry keeps its key", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { client, unmount } = mountIndicator();
  const keys: string[] = [];
  try {
    act(() => {
      void writesOf(client)
        .run({
          detail: null,
          kind: plainWrite,
          label: "Reply on “Ship it?”",
          made: "posted",
          method: "POST",
          presentation: "indicator",
          write: (bounds) => {
            keys.push(bounds.key);
            bounds.sent?.({ method: "POST", path: "/api/v1/asks/ask-1/comments" });
            return Promise.reject(refusal);
          },
        })
        .catch(() => undefined);
    });
    await settle();
    await jump(SEND_DEADLINE_MS);
    const indicator = screen.getByTestId("pending-writes");
    await user.click(within(indicator).getByRole("button", { name: "Stop trying" }));
    await jump(30 * 60_000);
    const line = within(indicator).getByText(
      `Not confirmed: Reply on “Ship it?” — it may have been posted. ${sameKeyRetryWords("posted")}`
    );
    expect(within(indicator).queryByText(/Not saved/)).toBeNull();
    expect(within(indicator).queryByRole("alert")).toBeNull();

    const tried = keys.length;
    await user.click(
      within(line.closest("li") as HTMLElement).getByRole("button", { name: "Retry" })
    );
    await settle();
    expect(keys.length).toBeGreaterThan(tried);
    expect(new Set(keys)).toEqual(new Set([keys[0]]));
  } finally {
    unmount();
    realClock();
  }
});

function resumedInterrupted(
  client: QueryClient,
  label: string,
  made: string,
  carried: WriteMethod | null
): void {
  keptLongAgo(keyMinted(Date.now()), label, made, carried, {
    status: carried === null ? "queued" : "sending",
  });
  act(() => writesOf(client).resume("alice"));
}

test("unknown outcome: a write a reload interrupted after its request went out reads Not confirmed with what it may have been, with no alert", async () => {
  const { client, unmount } = mountIndicator();
  try {
    resumedInterrupted(client, "Approval of spec.md", "recorded", "POST");
    const indicator = await screen.findByTestId("pending-writes");
    const line = within(indicator).getByText(
      `Not confirmed: Approval of spec.md — it may have been recorded. ${sameKeyRetryWords("recorded")}`
    );
    const row = within(line.closest("li") as HTMLElement);
    expect(row.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(row.getByRole("button", { name: "Discard" })).toBeTruthy();
    expect(within(indicator).queryByText(/Not saved|Not sent/)).toBeNull();
    expect(within(indicator).queryByRole("alert")).toBeNull();
  } finally {
    unmount();
  }
});

test("nothing went out: a write a reload interrupted before its request went out reads Not saved, closed before it went out, with no alert", async () => {
  const { client, unmount } = mountIndicator();
  try {
    resumedInterrupted(client, "Answer to “Ship it?”", "saved", null);
    const indicator = await screen.findByTestId("pending-writes");
    const line = within(indicator).getByText(
      `Not saved: Answer to “Ship it?” — this page was closed before it went out. ${sameKeyRetryWords("saved")}`
    );
    const row = within(line.closest("li") as HTMLElement);
    expect(row.getByRole("button", { name: "Retry" })).toBeTruthy();
    expect(row.getByRole("button", { name: "Discard" })).toBeTruthy();
    expect(within(indicator).queryByRole("alert")).toBeNull();
  } finally {
    unmount();
  }
});

for (const reader of ["stays", "clicks text"] as const) {
  test(`when the reader ${reader}, a control that Stop trying gave the focus back to leaves it on ${reader === "stays" ? "the page's main content" : "the body"} as it goes a second later`, async () => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const stopBlurring = emulateChromiumFocusFixup();
    const attempt = Promise.withResolvers<never>();
    const { dropElsewhere, unmount, writes } = mountOnPage({ pressRule: true });
    try {
      await lateInlineWrite(writes, attempt.promise);
      const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
      act(() => elsewhere.focus());
      await user.tab();
      await user.keyboard("{Enter}");
      attempt.reject(refusal);
      await settle();
      expect(elsewhere).toHaveFocus();
      if (reader === "clicks text") await user.click(screen.getByText("Page text"));
      await jump(1_000);
      act(() => dropElsewhere());
      await settle();
      expect(reader === "stays" ? screen.getByRole("main") : document.body).toHaveFocus();
    } finally {
      unmount();
      stopBlurring();
      realClock();
    }
  });
}
