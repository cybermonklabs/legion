import { expect, jest, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { until } from "@legion/test-fixtures/wait";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";

import { stubFailedCopy } from "../../__tests__/clipboard";
import { jump, realClock } from "../../__tests__/fake-clock";
import {
  keptLongAgo,
  keptTab,
  keyMinted,
  sameKeyRetryWords,
} from "../../__tests__/kept-sends-harness";
import { watchMoves } from "../../__tests__/laid-out-rows";
import { answerSends } from "../../__tests__/send-answers";
import { sentRequest } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, type WriteBounds, type WriteMethod } from "../../api/client";
import { composerSend, heldSends } from "../conversation/held-sends";
import { PendingSendTurn } from "../conversation/PendingSendTurn";
import { saveCommentEdit } from "../conversation/send-request";
import { useSessionSends } from "../conversation/useSessionSends";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { indexedDbFiles } from "./kept-files";
import { FIRST_BACKOFF_MS, SEND_DEADLINE_MS, SendStoppedError } from "./keyed-write";
import { PendingWritesIndicator } from "./PendingWritesIndicator";
import { useKeyedWrite } from "./useKeyedWrite";
import { KEPT_SEND_RESUME_MS, resetWriteStorage } from "./write-storage";
import { defineWriteKind, plainWrite, type Writes, writesOf } from "./write-store";
import { expiredRetryNote, sameKeyRetryNote } from "./write-words";

/** One write the indicator shows, labelled `label`, its attempt `write`, which makes a request of
 *  `method`. */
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
const verdict = new ApiError(422, { code: "KEY_REUSED", error: "the key names another write" });

/** The shell's indicator over one app's write queue, which the test drives directly: the rows are
 *  the queue's, whichever surface made them. */
function mountIndicator(children?: ReactNode): { client: QueryClient; unmount: () => void } {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { gcTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const view = render(
    <>
      {children}
      <PendingWritesIndicator />
    </>,
    { wrapper }
  );
  return { client, unmount: () => view.unmount() };
}

async function settle(): Promise<void> {
  await act(async () => {
    for (let turn = 0; turn < 20; turn += 1) await Promise.resolve();
  });
}

// Nothing pending, nothing on screen: the indicator is chrome, and an empty one would sit over the
// page for ever.
test("the indicator shows nothing while no write is out", () => {
  const { unmount } = mountIndicator();
  try {
    expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
  } finally {
    unmount();
  }
});

// Legacy comment saves visible in the shell are checked on take-up even when stopped or old.
// Reads do not resend the edit, and a failed read offers Check again rather than a same-key Retry.
// The record that page kept is not this build's to write: it stays byte for byte through every
// read, failed or not, until the reader uses or discards the edit or a read shows that it landed.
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

// A save of an edit held to the body its editor read is kept as a write Pending changes shows, so
// that the build before this one, which takes it up in no editor, lists it there
// (`WriteKind.keptInIndicator`). In this build it is its editor's while it is out: Pending changes
// lists nothing of it in the page that pressed it, nor once a reload has taken it up again out.
// Taken up stopped, it may have landed, so Pending changes lists it with Retry and Discard, as it
// lists every stopped write, beside its editor's own note; it stays held to the If-Match it was
// pressed with.
for (const left of ["out", "stopped"] as const) {
  test(`a kept save of an edit ${left} is taken up again by its editor, and listed in Pending changes only once stopped`, async () => {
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
      // The page goes, and the tab keeps the save as that page left it.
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
      const indicator = screen.queryByTestId("pending-writes");
      expect({
        pressed,
        takenUp: {
          held: held?.status,
          ifMatch: held?.request.edit?.ifMatch,
          sent: send.mock.calls.slice(sends).map(([made]) => made.ifMatch),
          shown:
            indicator === null
              ? null
              : {
                  discard: within(indicator).queryByRole("button", { name: "Discard" }) !== null,
                  retry: within(indicator).queryByRole("button", { name: "Retry" }) !== null,
                },
        },
      }).toEqual({
        pressed: { held: "sending", kept: "indicator", shown: null },
        takenUp: {
          held: left === "stopped" ? "refused" : "sending",
          ifMatch: '"3"',
          sent: left === "stopped" ? [] : ['"3"'],
          shown: left === "stopped" ? { discard: true, retry: true } : null,
        },
      });
    } finally {
      taking?.unmount();
      pressing.unmount();
      send.mockRestore();
    }
  });
}

// What a write is, how many are out, and what the reader may do about each: the count while they
// are within their deadline, the "not confirmed" line and Stop trying once one is late, and -
// once the reader stops it - its name with Retry and Discard. A write that lands leaves.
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

    // Stop trying ends the first one: it names itself with what it may have been, and offers
    // Retry and Discard.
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

    // Discard drops the refusal; the pin write lands, and the indicator goes with it.
    await user.click(within(indicator).getByRole("button", { name: "Discard" }));
    await settle();
    expect(screen.queryByText("CORE-1 set to done")).not.toBeInTheDocument();

    // The pin write is stopped too; its attempt in flight then fails, and its Retry lands, so the
    // indicator goes with the last write it held.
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

/** The indicator on a page as the shell draws it: after a control the reader comes to it from
 *  (`Elsewhere`, drawn while `elsewhere` holds), before another control and a line of plain text,
 *  and beside the page's main region, which takes the focus as `app.tsx`'s does. */
function ShellPage({ elsewhere }: { readonly elsewhere: boolean }): ReactNode {
  return (
    <>
      {elsewhere ? <button type="button">Elsewhere</button> : null}
      <PendingWritesIndicator />
      <button type="button">Other</button>
      <p>Page text</p>
      <main id="main-content" tabIndex={-1} />
    </>
  );
}

/** Mounts `ShellPage` over one app's write queue; answers the queue, what takes `Elsewhere` off
 *  the page, and the unmount. */
function mountOnPage(signedIn = true): {
  dropElsewhere: () => void;
  unmount: () => void;
  writes: Writes;
} {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  if (signedIn) {
    client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  }
  const wrapper = ({ children }: { children: ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  const view = render(<ShellPage elsewhere />, { wrapper });
  return {
    dropElsewhere: () => view.rerender(<ShellPage elsewhere={false} />),
    unmount: () => view.unmount(),
    writes: writesOf(client),
  };
}

/** Presses the sign-out that leaves the indicator when stopped, unlike a kept write. */
async function lateSignOut(writes: Writes, attempt: Promise<never>): Promise<HTMLElement> {
  act(() => {
    void writes
      .run({
        detail: null,
        endsWithSession: true,
        inline: true,
        kind: plainWrite,
        label: "Sign out",
        method: "POST",
        presentation: "indicator",
        write: () => attempt,
      })
      .catch(() => undefined);
  });
  await settle();
  await jump(SEND_DEADLINE_MS);
  return within(screen.getByTestId("pending-writes")).getByRole("button", { name: "Stop trying" });
}

// Stop trying, pressed by keyboard, keeps the focus while the write's last attempt is out: it
// reads Stopping… and refuses a press (`aria-disabled`) rather than turn disabled, which in
// Chromium would move the focus to the page's body (`emulateChromiumFocusFixup` does that here),
// so a second Enter stops nothing more. Once that attempt fails - at once here, while Stopping…
// still holds the press live (`armHandOff`) - sign-out is refused and the indicator goes: the
// focus goes back to the control it came from, rather than staying on the page's body.
test("a Stop trying pressed by keyboard keeps the focus while it stops, and gives it back as the indicator goes", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const stopBlurring = emulateChromiumFocusFixup();
  const attempt = Promise.withResolvers<never>();
  const { unmount, writes } = mountOnPage();
  const stops = spyOn(writes, "stop");
  try {
    const stop = await lateSignOut(writes, attempt.promise);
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
    expect(stop, "Stop trying lost the focus while its write's last attempt is out").toHaveFocus();
    await user.keyboard("{Enter}");
    await settle();
    expect(stops, "a second Enter on Stopping… stopped the write again").toHaveBeenCalledTimes(1);
    expect(stop).toHaveFocus();

    attempt.reject(refusal);
    await settle();
    await jump(30 * 60_000);
    expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
    expect(elsewhere).toHaveFocus();
  } finally {
    stops.mockRestore();
    unmount();
    stopBlurring();
    realClock();
  }
});

// Where the control the focus came from has left the page, the focus goes to the page's main
// region, which the shell focuses on a page change too. A Discard of the last write the indicator
// holds takes it away as Stop trying does.
test("a Discard that takes the indicator away gives the focus to the main region once its origin has gone", async () => {
  const user = userEvent.setup();
  const { dropElsewhere, unmount, writes } = mountOnPage();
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
  } finally {
    unmount();
  }
});

// A focus the reader took out of the indicator before it went stays where they took it: on
// another control, or on the page's body once they pressed the page's plain text.
test("a focus the reader took out of the indicator stays where they took it as the indicator goes", async () => {
  for (const away of ["Other", "Page text"] as const) {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const stopBlurring = emulateChromiumFocusFixup();
    const attempt = Promise.withResolvers<never>();
    const { unmount, writes } = mountOnPage();
    try {
      await lateSignOut(writes, attempt.promise);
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

// While the indicator is still drawn after a press, the focus stays in it: in the row of the
// control that went, else on the indicator's first control. A write not marked inline stays once
// it is stopped, so the Stop trying pressed by keyboard gives its focus to that row's Retry, not to
// the first row's Stop trying; that row's Discard then takes the row away, and the focus goes to
// the first control left, the other write's Stop trying.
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
  } finally {
    unmount();
    stopBlurring();
    realClock();
  }
});

/** Runs two writes Dispatch refuses; answers the indicator and the second write's Discard. */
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

// A focus a pointer press put in the indicator is not handed on: Chromium focuses a pressed
// button and draws it no focus ring, so moving that focus onto the other row's control would put
// it, unseen, where the next Space or Enter presses that control. A Discard pressed by pointer
// that takes its row away leaves the focus where the browser does.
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

// A focus the reader takes out of the indicator by keyboard is forgotten as it lands outside it.
// The control it went to can leave the page later, which drops the focus to the page's body with
// no event; a row the focus had been in that goes after that moves nothing, since the reader had
// left the indicator, rather than pull the focus back onto the indicator's next control.
test("a focus the reader took out of the indicator by keyboard stays on the body as its row goes, once the control it went to has left the page", async () => {
  const user = userEvent.setup();
  const { dropElsewhere, unmount, writes } = mountOnPage();
  try {
    const { indicator } = await twoRefusedWrites(writes);
    const row = within(indicator)
      .getByText(/^Not saved: CORE-1 set to done/)
      .closest("li") as HTMLElement;
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    act(() => elsewhere.focus());
    await user.tab();
    expect(within(row).getByRole("button", { name: "Retry" })).toHaveFocus();
    await user.tab({ shift: true });
    expect(elsewhere).toHaveFocus();

    dropElsewhere();
    expect(document.body).toHaveFocus();
    act(() => {
      writes.discard(Number(row.getAttribute("data-pending-write")));
    });
    await settle();
    expect(within(indicator).queryByText(/CORE-1/)).not.toBeInTheDocument();
    expect(
      document.body,
      "the reader had taken the focus out of the indicator, and its row's going pulled it back in"
    ).toHaveFocus();
  } finally {
    unmount();
  }
});

/** Taps `target` as a touch screen does, on the fake clock: the `pointerdown` as the finger
 *  lands; then, once it lifts - a tap is held longer than a timer of no delay waits - the
 *  `pointerup`, and only after it the `mousedown` that moves the focus, onto the button tapped or
 *  else off any control, and the `click`. */
async function tap(target: HTMLElement): Promise<void> {
  act(() => {
    target.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerType: "touch" }));
  });
  await jump(100);
  act(() => {
    target.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, pointerType: "touch" }));
    target.dispatchEvent(new MouseEvent("mousedown", { bubbles: true }));
    const button = target.closest("button");
    if (button !== null) button.focus();
    else if (document.activeElement instanceof HTMLElement) document.activeElement.blur();
    target.dispatchEvent(new MouseEvent("mouseup", { bubbles: true }));
    target.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  });
  await jump(0);
}

// On a touch screen the browser moves the focus of a tap only as the finger lifts, after the
// tap's `pointerup` (`tap`), well after its `pointerdown`. That focus is the pointer's all the
// same, which the indicator does not hand on: a Discard tapped that takes its row away moves the
// focus to no other row's control.
test("a Discard tapped on a touch screen that takes its row away moves the focus to no other row's control", async () => {
  jest.useFakeTimers();
  const { unmount, writes } = mountOnPage();
  try {
    const { discard, indicator } = await twoRefusedWrites(writes);

    await tap(discard);
    await settle();
    expect(within(indicator).queryByText(/CORE-2/)).not.toBeInTheDocument();
    expect(document.body).toHaveFocus();
  } finally {
    unmount();
    realClock();
  }
});

// Where a tap elsewhere left the focus is read once the tap is done, as the finger lifts on a
// touch screen (`tap`): a keyboard reader who stopped a write and then tapped the page's plain
// text, which leaves the focus on the page's body, keeps it there as the indicator goes.
test("a tap on the page's plain text keeps the focus off the indicator's origin as the indicator goes", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const stopBlurring = emulateChromiumFocusFixup();
  const attempt = Promise.withResolvers<never>();
  const { unmount, writes } = mountOnPage();
  try {
    const stop = await lateSignOut(writes, attempt.promise);
    act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
    await user.tab();
    await user.keyboard("{Enter}");
    await settle();
    expect(stop).toHaveFocus();
    await tap(screen.getByText("Page text"));
    expect(document.body).toHaveFocus();

    attempt.reject(refusal);
    await jump(30 * 60_000);
    expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
    expect(document.body).toHaveFocus();
  } finally {
    unmount();
    stopBlurring();
    realClock();
  }
});

// A key ends a pointer press no `click` ended, as when the pointer is dragged off the control
// before it is let go: the focus the keyboard then moves into the indicator is noted, so the Stop
// trying pressed by keyboard gives the focus back as the indicator goes.
test("a key after a pointer press no click ended lets the indicator note where the keyboard takes the focus", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const stopBlurring = emulateChromiumFocusFixup();
  const attempt = Promise.withResolvers<never>();
  const { unmount, writes } = mountOnPage();
  try {
    const stop = await lateSignOut(writes, attempt.promise);
    act(() => {
      stop.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
    });
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    act(() => elsewhere.focus());
    await user.tab();
    expect(stop).toHaveFocus();
    await user.keyboard("{Enter}");
    await settle();

    attempt.reject(refusal);
    await settle();
    await jump(30 * 60_000);
    expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
    expect(elsewhere).toHaveFocus();
  } finally {
    unmount();
    stopBlurring();
    realClock();
  }
});

// A touch that scrolls the indicator's list ends in a `pointercancel` and no `click`, which ends
// the press as a key does. The touch lands on the Stop trying the reader pressed by keyboard, so
// that press stays armed (`armHandOff` ends an armed press at a pointer press outside its control)
// and the going of Stop trying, once its write is refused, is a loss the reader caused: the focus
// Stop trying hands to its row's Retry then is noted as the focus coming in, so the Discard the
// reader then presses gives the focus back to where it came from as the indicator goes.
test("a touch press on the indicator that the browser cancels lets it note the focus it hands on", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const stopBlurring = emulateChromiumFocusFixup();
  const attempt = Promise.withResolvers<never>();
  const { unmount, writes } = mountOnPage();
  try {
    indicatorWrite(writes, "CORE-1 set to done", "PATCH", () => attempt.promise);
    await settle();
    await jump(SEND_DEADLINE_MS);
    const indicator = screen.getByTestId("pending-writes");
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    act(() => elsewhere.focus());
    await user.tab();
    const stop = within(indicator).getByRole("button", { name: "Stop trying" });
    expect(stop).toHaveFocus();
    await user.keyboard("{Enter}");
    await settle();
    act(() => {
      for (const type of ["pointerdown", "pointercancel"]) {
        stop.dispatchEvent(new PointerEvent(type, { bubbles: true, pointerType: "touch" }));
      }
    });

    attempt.reject(refusal);
    await settle();
    await jump(30 * 60_000);
    expect(within(indicator).getByRole("button", { name: "Retry" })).toHaveFocus();
    await user.tab();
    expect(within(indicator).getByRole("button", { name: "Discard" })).toHaveFocus();
    await user.keyboard("{Enter}");
    await settle();
    expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
    expect(
      elsewhere,
      "the focus Retry took from the Stop trying it replaced was not noted as coming from Elsewhere"
    ).toHaveFocus();
  } finally {
    unmount();
    stopBlurring();
    realClock();
  }
});

// A press elsewhere that leaves the focus in the indicator - on a control whose `mousedown` is
// prevented, as a toolbar's button keeps the focus where it was - forgets nothing: the Stop
// trying the reader then presses by keyboard gives the focus back as the indicator goes.
test("a press elsewhere that leaves the focus in the indicator keeps where the focus came from", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const stopBlurring = emulateChromiumFocusFixup();
  const attempt = Promise.withResolvers<never>();
  const { unmount, writes } = mountOnPage();
  const other = screen.getByRole("button", { name: "Other" });
  const keepFocus = (event: MouseEvent) => event.preventDefault();
  other.addEventListener("mousedown", keepFocus);
  try {
    const stop = await lateSignOut(writes, attempt.promise);
    const elsewhere = screen.getByRole("button", { name: "Elsewhere" });
    act(() => elsewhere.focus());
    await user.tab();
    await user.click(other);
    expect(stop).toHaveFocus();
    await user.keyboard("{Enter}");
    await settle();
    expect(stop).toHaveFocus();

    attempt.reject(refusal);
    await settle();
    await jump(30 * 60_000);
    expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
    expect(elsewhere).toHaveFocus();
  } finally {
    other.removeEventListener("mousedown", keepFocus);
    unmount();
    stopBlurring();
    realClock();
  }
});

// A write that ends by itself is no press of the reader's: with nothing armed (`armHandOff`), the
// going of its Stop trying while it holds the focus is answered as the page answered such a loss
// before it had any hand-off (`components/focus-place.ts`). The indicator moves no focus and
// scrolls nothing, whether the write lands and its row goes or Dispatch refuses it and its row
// draws Retry in Stop trying's place: the focus stays on the page's body.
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

/** Lays the indicator's list out as a browser draws it, which happy-dom does not: a box that
 *  scrolls (`overflow-y-auto`), scrolled so that each row whose words `away` matches stands above
 *  its top, out of the reader's sight, and every other row inside it; and the control the reader
 *  comes to the indicator from (`Elsewhere`) scrolled off the window's top. Answers what gives
 *  happy-dom its own boxes back. */
function scrollAway(away: RegExp): () => void {
  const style = document.createElement("style");
  style.textContent = ".overflow-y-auto{overflow-y:auto}";
  document.head.append(style);
  const real = Element.prototype.getBoundingClientRect;
  const boxes = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
    this: Element
  ) {
    // The box the named writes scroll in, under the panel's status line.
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

/** Focuses `control` as a keyboard reader reaches it: from `Elsewhere`, a Tab at a time. */
async function tabTo(user: UserEvent, control: HTMLElement): Promise<void> {
  act(() => screen.getByRole("button", { name: "Elsewhere" }).focus());
  for (let tabs = 0; tabs < 10 && document.activeElement !== control; tabs += 1) {
    await user.tab();
  }
  expect(control).toHaveFocus();
}

// The reader's own press arms the indicator's hand-off (`armOnPress`). Stop trying once a sign-out
// is refused, Retry and Discard at once, each pressed by keyboard, take away the row the press was
// made in, and the focus goes on, with nothing scrolled, to the first control of the indicator the
// reader can see: past the row before it, scrolled out of the list's sight, to the row after it.
// Where no control of the indicator is in sight, nor the control they came to it from, the focus
// goes to the page's main region.
for (const press of ["Stop trying", "Retry", "Discard"] as const) {
  test(`a ${press} pressed by keyboard that takes its row away puts the focus on a control of the indicator in sight, else on the main region`, async () => {
    for (const shown of [true, false]) {
      jest.useFakeTimers();
      const user = userOnFakeClock();
      const last = Promise.withResolvers<never>();
      // With no login to hold, the sign-out can end while the rows on either side stay put.
      const { unmount, writes } = mountOnPage(press !== "Stop trying");
      const laidOut = scrollAway(/CORE-1/);
      const moves = watchMoves();
      try {
        indicatorWrite(writes, "CORE-1 set to done", "PATCH", () => Promise.reject(verdict));
        if (press === "Stop trying") {
          act(() => {
            void writes
              .run({
                detail: null,
                endsWithSession: true,
                inline: true,
                kind: plainWrite,
                label: "Sign out",
                method: "POST",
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
        const label = press === "Stop trying" ? /Sign out/ : /CORE-2/;
        const indicator = screen.getByTestId("pending-writes");
        const second = within(indicator).getByText(label).closest("li") as HTMLElement;
        await tabTo(user, within(second).getByRole("button", { name: press }));

        const asked = moves.focused.length;
        await user.keyboard("{Enter}");
        if (press === "Stop trying") last.reject(refusal);
        await settle();
        expect(within(indicator).queryByText(label)).not.toBeInTheDocument();
        const landed = shown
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
      } finally {
        moves.restore();
        laidOut();
        unmount();
        realClock();
      }
    }
  });
}

// A press whose row stays takes nothing away: Stop trying pressed by keyboard stays in its row,
// reading Stopping… while its write's last attempt is out, and keeps the focus, though the press
// armed the indicator's hand-off and the row before it is scrolled out of sight; the indicator
// asks for no focus and no scroll.
test("a Stop trying pressed by keyboard whose row stays keeps the focus, with nothing moved", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { unmount, writes } = mountOnPage();
  const laidOut = scrollAway(/CORE-1/);
  const moves = watchMoves();
  try {
    indicatorWrite(writes, "CORE-1 set to done", "PATCH", () => Promise.reject(verdict));
    indicatorWrite(writes, "CORE-2 set to done", "PATCH", () => new Promise(() => undefined));
    await settle();
    await jump(SEND_DEADLINE_MS);
    const stop = within(screen.getByTestId("pending-writes")).getByRole("button", {
      name: "Stop trying",
    });
    await tabTo(user, stop);

    const asked = moves.focused.length;
    await user.keyboard("{Enter}");
    await settle();
    expect(stop).toHaveTextContent("Stopping…");
    expect(stop).toHaveFocus();
    expect(moves.focused.slice(asked)).toEqual([]);
    expect(moves.scrolled).toEqual([]);
  } finally {
    moves.restore();
    laidOut();
    unmount();
    realClock();
  }
});

// A write Dispatch refused says so in its own words, in a line that is no `alert`, and its Retry
// asks again - under a key of its own, since Dispatch replays the refusal it stored under the
// first.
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
      within(indicator).getByText("Not saved: CORE-1 set to done — the key names another write")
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

const patch = { body: { status: "done" }, method: "PATCH", path: "/api/v1/issues/CORE-1" } as const;

// W37. A write waiting its turn behind another on its line was never sent: it reads "Waiting to
// send", never "Saving" or "Sending", and offers Discard, which drops it with nothing sent.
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

// W40. An upload whose body is still going up says how far it has got, and is never "still trying"
// past its deadline until an attempt of it has actually failed; then it is.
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

// A write whose key Dispatch has forgotten is never asked again under it. The key matters only
// once something has gone out under it - this attempt tells its request as `api.patchIssue`
// does, and then ends without Dispatch's verdict - so the attempt that would follow is the one
// the spent key stops. The indicator says the key ran out and what a Retry of it would do -
// save the change a second time if the first one was saved - and offers Retry and Discard, as
// it does for any refusal.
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
    // Its line is no `alert`, as no line of a refused write is, whatever ended it.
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

/** A write that carries the reader's own text, which the line offers to copy when a conflict
 *  refuses it: a priority's title, as far as the line is concerned. */
const draftedWrite = defineWriteKind<{ readonly text: string }>({
  draft: (write) => write.detail.text,
  kept: (value): value is { readonly text: string } =>
    typeof value === "object" && value !== null && typeof Reflect.get(value, "text") === "string",
  name: "test-line-draft",
});

/** Has `writes` take up a write a reload kept refused by Dispatch's `status` and `code`, as the
 *  app does once signed in: the write is of `kind`, with `detail` its record. */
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

// A refusal only the reader can settle - another person changed what the write goes over - is
// refused the same way however often its body is sent: the line says so in its own words and
// offers no Retry, only the reader's own text, drawn as written, to copy, and Discard.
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

// When neither the clipboard nor the legacy fallback copies the reader's draft from a conflict,
// the button says so rather than claiming "Copied".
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

// A conflict a page mounted now settles with the reader is that page's: the line draws nothing
// of it while the page holds it, and draws it again, with the reader's text to copy and no
// Retry, once the page has gone and handed it back.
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

// The issue page's Advances picker shows its refusal itself, but a write a reload took up is
// the line's: refused 409 ADVANCES_REVISION, it says another person changed it, with no Retry
// that would send the stale revision again, and no text to copy, since it carried none.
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

// A new priority whose id one already carries is refused the same way for the same title: the
// line says why, and offers the title to copy rather than a Retry.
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

// Any other refusal of a write carrying the reader's text reads as every refusal does, in a line
// that is no `alert`, with Retry and Discard: a 500 says nothing of what the write goes over.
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

/** Presses a write of `method` labelled `label` whose every attempt Dispatch answers `503`, waits
 *  it late and stops it; answers the indicator, which then shows it stopped, and its unmount. */
async function stoppedIn(method: WriteMethod, label: string) {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { client, unmount } = mountIndicator();
  indicatorWrite(writesOf(client), label, method, (bounds) => {
    bounds.sent?.({ method, path: "/api/v1/issues/CORE-1" });
    return Promise.reject(refusal);
  });
  await settle();
  await jump(SEND_DEADLINE_MS);
  const indicator = screen.getByTestId("pending-writes");
  await user.click(within(indicator).getByRole("button", { name: "Stop trying" }));
  await jump(30 * 60_000);
  return { indicator, unmount };
}

// A `PUT` or a `DELETE` sends no key (`goesUnderKey`), and the store knows that of each write
// from its press (`Write.keyed`): a stopped one says its Retry sends the same change again, not
// that it asks again under the same key.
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

// A write a reload interrupted too long ago, after its request went out, comes back as one the
// reader stopped, for the reader to Retry: a `PUT` kept from its press as one that sends no key
// (`KeptWrite.keyed`) says it may have been made and that its Retry sends the same change again,
// not that it asks again under the same key.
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

function refuseStorage(): never {
  throw new DOMException("Storage refused the write", "QuotaExceededError");
}

function replaceSetItem(replace: Storage["setItem"]): () => void {
  const storage = window.sessionStorage;
  const setItem = storage.setItem;
  Object.defineProperty(storage, "setItem", { configurable: true, value: replace, writable: true });
  return () => {
    Object.defineProperty(storage, "setItem", {
      configurable: true,
      value: setItem,
      writable: true,
    });
  };
}

function pendingRow(label: string): HTMLElement {
  const indicator = screen.getByRole("region", { name: "Pending changes" });
  const row = within(indicator)
    .getByText(
      (text) => text === label || text.startsWith(`${label} `) || text.includes(`: ${label}`)
    )
    .closest("li");
  if (row === null) throw new Error(`Pending changes has no row for ${label}`);
  return row;
}

function storageWarning(what: string): string {
  return `This browser refused to keep ${what}, so a reload loses it.`;
}

function asksBeforeUnload(): boolean {
  const leaving = new Event("beforeunload", { cancelable: true });
  window.dispatchEvent(leaving);
  return leaving.defaultPrevented;
}

test("storage-refused surface inventory says which changes will not survive a reload", async () => {
  // The write-what and stopped-note censuses check the production call sites. Here their
  // press-time words go through the real store and the shell, in each presentation.
  const surfaces = [
    { label: "Answer", what: "your answer", inline: true },
    { label: "Review", what: "your review", inline: () => "claim" as const },
    { label: "Approval", what: "your approval", inline: true },
    { label: "Reply", what: "your reply", inline: true },
    { label: "Ask back", what: "your clarification", inline: true },
    { label: "Change decision", what: "your change", inline: true },
    { label: "Comment", what: "your comment", presentation: "composer" },
    { label: "Message reply", what: "your message", presentation: "composer" },
    { label: "Thread message", what: "your message", inline: true },
    { label: "Broadcast", what: "this change", useDefault: true },
    { label: "Hand on", what: "the hand-on of this question", inline: true },
    { label: "Snooze", what: "the snooze", inline: true },
    { label: "Un-snooze", what: "the un-snooze", inline: true },
    { label: "Snooze one", what: "the snooze of 1 ask" },
    { label: "Snooze many", what: "the snooze of 3 asks" },
    { label: "Dismiss", what: "the dismissal of 2 threads", inline: true },
    { label: "Move named threads", what: "the move of 1 thread back to the Inbox", inline: true },
    {
      label: "Move all",
      what: "the move of every selected thread back to the Inbox",
      inline: true,
    },
    { label: "Rename document", what: "the title “Plan”", inline: true },
    { label: "Session groups", what: "the rename of the group Core", inline: true },
    { label: "Read mark", what: "this change", useDefault: true, presentation: "quiet" },
  ] satisfies readonly {
    label: string;
    what: string;
    inline?: true | (() => "claim");
    presentation?: "composer" | "quiet";
    useDefault?: true;
  }[];

  jest.useFakeTimers();
  const user = userOnFakeClock();
  let restore: (() => void) | undefined;
  let unmount: (() => void) | undefined;
  try {
    restore = replaceSetItem(refuseStorage);
    const page = mountIndicator();
    unmount = page.unmount;
    const writes = writesOf(page.client);
    for (const { label, what, inline, presentation = "indicator", useDefault } of surfaces) {
      const answer = Promise.withResolvers<unknown>();
      const conflict = typeof inline === "function";
      act(() => {
        void writes
          .run({
            detail: null,
            inline,
            kind: plainWrite,
            label,
            method: "PATCH",
            presentation,
            what: useDefault ? undefined : what,
            write: () => answer.promise,
          })
          .catch(() => undefined);
      });
      const row = writes.rows()[0];
      expect(row).toMatchObject({ label, storageRefused: true, what });
      expect(row && sessionStorage.getItem(`dispatch.write:${row.key}`)).toBeNull();
      const warning = storageWarning(what);
      expect(pendingRow(label)).toHaveTextContent(`${warning} It is still being sent.`);
      expect(asksBeforeUnload()).toBe(true);

      await jump(SEND_DEADLINE_MS);
      expect(writes.rows()[0]?.status).toBe("late");
      expect(pendingRow(label)).toHaveTextContent(`${warning} It is still being sent.`);
      const stop = within(pendingRow(label)).queryByRole("button", { name: "Stop trying" });
      if (presentation === "quiet" || conflict || presentation === "composer" || !inline) {
        if (presentation === "quiet") expect(stop).toBeNull();
        await act(async () => {
          answer.reject(
            conflict
              ? new ApiError(409, { code: "PRIORITY_CHANGED", error: "the title was written" })
              : verdict
          );
        });
      } else {
        if (stop === null) throw new Error(`No Stop trying for ${label}`);
        await user.click(stop);
        await act(async () => answer.reject(refusal));
        await settle();
      }

      if (presentation === "quiet") {
        expect(writes.rows()).toEqual([]);
      } else {
        expect(writes.rows()[0]).toMatchObject({ claimed: conflict, status: "refused" });
        const stoppedOrRefused = pendingRow(label);
        expect(stoppedOrRefused).toHaveTextContent(warning);
        expect(stoppedOrRefused).not.toHaveTextContent("It is still being sent.");
        expect(asksBeforeUnload()).toBe(true);
        const retry = within(stoppedOrRefused).queryByRole("button", { name: "Retry" });
        if (conflict || presentation === "composer") expect(retry).toBeNull();
        else expect(retry).toBeInTheDocument();
        await user.click(within(stoppedOrRefused).getByRole("button", { name: "Discard" }));
      }
      expect(screen.queryByTestId("pending-writes")).not.toBeInTheDocument();
      expect(asksBeforeUnload()).toBe(false);
    }
  } finally {
    restore?.();
    unmount?.();
    realClock();
  }
});

const unreadableLabel = "A change kept by another version of Dispatch";
const rejectedRecord = defineWriteKind<null>({
  kept: (value): value is null => value === null,
  name: "indicator-rejected-record",
});
const unreadableRequest = { body: { status: "done" }, method: "PATCH", path: "/x" };

function seedKept(key: string, fields: Record<string, unknown>, raw?: string) {
  const slot = `dispatch.write:${key}`;
  const bytes =
    raw ??
    JSON.stringify({
      carried: "PATCH",
      detail: null,
      key,
      kind: plainWrite.name,
      label: "Kept change",
      login: "alice",
      presentation: "indicator",
      pressedAt: Date.now(),
      request: unreadableRequest,
      sent: true,
      state: { status: "sending" },
      target: null,
      version: 1,
      ...fields,
    });
  sessionStorage.setItem(slot, bytes);
  return { bytes, slot };
}

test.each([
  {
    title:
      "an unreadable kept write shows Reload and Discard under its label until Discard (cannot read)",
    fields: { kind: "retired-kind" },
  },
  {
    title:
      "a kept write whose record its kind rejects shows Reload and Discard without breaking sibling writes",
    fields: { detail: { wrong: true }, kind: rejectedRecord.name },
    sibling: true,
  },
  {
    title: "a kept write of another format version stays shown with Reload and Discard",
    fields: { version: 2 },
  },
  {
    title: "an entry that does not parse shows the generic label with Reload and Discard",
    fields: {},
    raw: "{broken json",
  },
  {
    title:
      "an entry with no login shows only the generic label and puts neither private-label-7698 nor its key in the DOM",
    fields: { label: "private-label-7698", login: undefined },
  },
  {
    title: "a kept upload whose file this build cannot read shows Discard",
    fields: {
      request: { form: [{ file: true, name: "file" }], method: "POST", path: "/upload" },
    },
    missingFile: true,
  },
  {
    title: "an unreadable upload with an old file shows Reload and Discard, which removes both",
    fields: {
      kind: "retired-kind",
      request: { form: [{ file: true, name: "file" }], method: "POST", path: "/upload" },
    },
    oldFile: true,
  },
])("$title", async ({ fields, missingFile, oldFile, raw, sibling }) => {
  const user = userEvent.setup();
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const send = spyOn(api, "send").mockResolvedValue({} as never);
  const { unmount, writes } = mountOnPage();
  const key = keyMinted(Date.now() - (oldFile ? IDEMPOTENCY_KEY_TTL_MS + 1 : 0));
  const { bytes, slot } = seedKept(key, fields, raw);
  const siblingKey = keyMinted(Date.now() - 100);
  if (sibling) {
    seedKept(siblingKey, {
      label: "Healthy sibling",
      request: { ...unreadableRequest, path: "/healthy" },
    });
  }
  const files = indexedDbFiles();
  try {
    if (oldFile) {
      const date = spyOn(Date, "now").mockReturnValue(Date.now() - IDEMPOTENCY_KEY_TTL_MS - 1);
      try {
        expect(await files.put(key, "alice", new File(["old bytes"], "old.md"))).toBe(true);
      } finally {
        date.mockRestore();
      }
    }
    const origin = screen.getByRole("button", { name: "Elsewhere" });
    act(() => origin.focus());
    act(() => writes.resume("alice"));
    if (missingFile) {
      // Let the async kept-files lookup finish before checking the slot, so a build that drops
      // missing-file uploads removes it before this assertion runs.
      await act(async () => {
        await files.get(key);
      });
    }
    expect(sessionStorage.getItem(slot)).toBe(bytes);
    const indicator = await screen.findByRole("region", { name: "Pending changes" });
    const panel = within(indicator);
    const row = panel.getByRole("listitem");
    expect(row).toHaveTextContent(
      raw !== undefined || ("login" in fields && fields.login === undefined)
        ? unreadableLabel
        : "Kept change"
    );
    expect(row).toHaveAttribute("data-pending-write", expect.stringMatching(/^unreadable:\d+$/));
    expect(panel.queryByRole("status")).toBeNull();
    expect(indicator.outerHTML).not.toContain("private-label-7698");
    expect(indicator.outerHTML).not.toContain(key);
    expect(send.mock.calls.map(([request]) => request.path)).toEqual(sibling ? ["/healthy"] : []);
    if (oldFile) expect((await files.get(key))?.name).toBe("old.md");
    const reloadButton = within(row).queryByRole("button", { name: "Reload" });
    if (missingFile) {
      expect(reloadButton).toBeNull();
    } else {
      if (reloadButton === null) throw new Error("The unreadable entry cannot be reloaded");
      await user.tab();
      expect(reloadButton).toHaveFocus();
      await user.keyboard("{Enter}");
      expect(reload).toHaveBeenCalledTimes(1);
      expect(sessionStorage.getItem(slot)).toBe(bytes);
    }
    const discard = within(row).getByRole("button", { name: "Discard" });
    await user.tab();
    expect(discard).toHaveFocus();
    await user.keyboard("{Enter}");
    expect(sessionStorage.getItem(slot)).toBeNull();
    expect(screen.queryByRole("region", { name: "Pending changes" })).toBeNull();
    expect(origin).toHaveFocus();
    if (oldFile) {
      await until(
        "the discarded file to be removed",
        async () => (await files.get(key)) === undefined
      );
    }
  } finally {
    unmount();
    send.mockRestore();
    reload.mockRestore();
    sessionStorage.removeItem(slot);
    if (sibling) sessionStorage.removeItem(`dispatch.write:${siblingKey}`);
    if (oldFile) await files.delete(key);
  }
});

test.each([
  [
    "a write whose storage setItem throws will not survive a reload while out and after server refusal",
    false,
  ],
  [
    "an inline write whose storage refused leaves the indicator at Dispatch refusal (will not survive a reload)",
    true,
  ],
] as const)("%s", async (_title, inline) => {
  let restore: (() => void) | undefined;
  let unmount: (() => void) | undefined;
  try {
    restore = replaceSetItem(refuseStorage);
    const page = mountIndicator();
    unmount = page.unmount;
    const writes = writesOf(page.client);
    const answer = Promise.withResolvers<unknown>();
    act(() => {
      void writes
        .run({
          detail: null,
          inline,
          kind: plainWrite,
          label: "Change CORE-1",
          method: "PATCH",
          presentation: "indicator",
          what: "the change to CORE-1",
          write: () => answer.promise,
        })
        .catch(() => undefined);
    });
    expect(writes.rows()).toMatchObject([{ status: "sending", storageRefused: true }]);
    const warning = storageWarning("the change to CORE-1");
    expect(pendingRow("Change CORE-1")).toHaveTextContent(`${warning} It is still being sent.`);
    expect(asksBeforeUnload()).toBe(true);
    await act(async () => answer.reject(verdict));
    if (inline) {
      expect(writes.rows()).toEqual([]);
    } else {
      const row = pendingRow("Change CORE-1");
      expect(row).toHaveTextContent(verdict.message);
      expect(row).toHaveTextContent(warning);
      expect(row).not.toHaveTextContent("It is still being sent.");
      expect(asksBeforeUnload()).toBe(true);
      await userEvent.setup().click(within(row).getByRole("button", { name: "Discard" }));
    }
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(asksBeforeUnload()).toBe(false);
  } finally {
    restore?.();
    unmount?.();
  }
});

test("a page with no storage will not survive a reload for composer and quiet writes", async () => {
  const own = Object.getOwnPropertyDescriptor(window, "sessionStorage");
  Object.defineProperty(window, "sessionStorage", { configurable: true, get: refuseStorage });
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  try {
    for (const presentation of ["composer", "quiet"] as const) {
      const answer = Promise.withResolvers<unknown>();
      act(() => {
        void writes
          .run({
            detail: null,
            kind: plainWrite,
            label: presentation,
            method: "PATCH",
            presentation,
            write: () => answer.promise,
          })
          .catch(() => undefined);
      });
      expect(writes.rows()).toMatchObject([{ storageRefused: true }]);
      expect(pendingRow(presentation)).toHaveTextContent(
        `${storageWarning("this change")} It is still being sent.`
      );
      expect(asksBeforeUnload()).toBe(true);
      await act(async () => answer.resolve({}));
      expect(screen.queryByTestId("pending-writes")).toBeNull();
      expect(asksBeforeUnload()).toBe(false);
    }
  } finally {
    unmount();
    resetWriteStorage();
    if (own === undefined) Reflect.deleteProperty(window, "sessionStorage");
    else Object.defineProperty(window, "sessionStorage", own);
  }
});

test("an upload whose kept-files put answers false will not survive a reload", async () => {
  const file = new File(["document"], "plan.md");
  const read = Promise.withResolvers<ArrayBuffer>();
  const readFile = spyOn(file, "arrayBuffer").mockReturnValue(read.promise);
  const answer = Promise.withResolvers<unknown>();
  const attempt = jest.fn(() => answer.promise);
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  try {
    act(() => {
      void writes
        .run({
          detail: null,
          file,
          kind: plainWrite,
          label: "Upload plan",
          method: "POST",
          presentation: "indicator",
          what: "the upload",
          write: attempt,
        })
        .catch(() => undefined);
    });
    expect(writes.rows()).toMatchObject([{ storageRefused: false }]);
    expect(attempt).not.toHaveBeenCalled();
    expect(screen.getByTestId("pending-writes")).not.toHaveTextContent(
      storageWarning("the upload")
    );
    await act(async () =>
      read.reject(new DOMException("Could not keep the file", "NotReadableError"))
    );
    expect(writes.rows()).toMatchObject([{ storageRefused: true }]);
    expect(attempt).toHaveBeenCalledTimes(1);
    expect(pendingRow("Upload plan")).toHaveTextContent(
      `${storageWarning("the upload")} It is still being sent.`
    );
    expect(asksBeforeUnload()).toBe(true);
    await act(async () => answer.resolve({}));
    expect(asksBeforeUnload()).toBe(false);
  } finally {
    unmount();
    readFile.mockRestore();
  }
});

function InlineSurface(): ReactNode {
  const write = useKeyedWrite({
    inline: true,
    label: () => "Save draft",
    method: "PATCH",
    what: () => "the draft",
    write: (_input: null, bounds) => api.patchIssue("CORE-1", { title: "Draft" }, bounds),
  });
  return (
    <>
      <button onClick={() => write.mutate(null)} type="button">
        Save
      </button>
      {write.error instanceof SendStoppedError ? (
        <p role="alert">Draft save not confirmed</p>
      ) : null}
    </>
  );
}

test.each([
  ["a stopped write stays kept in the page and leaving asks", false],
  [
    "a stopped write stays kept and says at once it will not survive a reload when storage refused it",
    true,
  ],
] as const)("%s", async (_title, storageRefused) => {
  jest.useFakeTimers();
  let restore: (() => void) | undefined;
  let unmount: (() => void) | undefined;
  const attempt = Promise.withResolvers<never>();
  const patch = spyOn(api, "patchIssue").mockImplementation((_key, _input, bounds) => {
    bounds?.sent?.({ body: { title: "Draft" }, method: "PATCH", path: "/api/v1/issues/CORE-1" });
    return attempt.promise;
  });
  try {
    if (storageRefused) restore = replaceSetItem(refuseStorage);
    const { client, unmount: unmountPage } = mountIndicator(<InlineSurface />);
    unmount = unmountPage;
    const user = userOnFakeClock();
    await user.click(screen.getByRole("button", { name: "Save" }));
    await jump(SEND_DEADLINE_MS + 1_000);
    await user.click(within(pendingRow("Save draft")).getByRole("button", { name: "Stop trying" }));
    await act(async () => attempt.reject(refusal));
    await jump(0);
    const rows = writesOf(client).rows();
    expect(rows).toMatchObject([
      { claimed: false, refusal: expect.any(SendStoppedError), status: "refused", storageRefused },
    ]);
    const slot = `dispatch.write:${rows[0]?.key}`;
    if (storageRefused) expect(sessionStorage.getItem(slot)).toBeNull();
    else expect(sessionStorage.getItem(slot)).toContain('"kind":"stopped"');
    expect(asksBeforeUnload()).toBe(true);
    const row = pendingRow("Save draft");
    expect(row).not.toHaveAttribute("role", "alert");
    expect(within(row).queryByRole("alert")).toBeNull();
    expect(screen.getByRole("alert")).toHaveTextContent("Draft save not confirmed");
    expect(within(row).getByRole("button", { name: "Retry" })).toBeVisible();
    if (storageRefused) {
      expect(row).toHaveTextContent(storageWarning("the draft"));
      expect(row).not.toHaveTextContent("It is still being sent.");
    }
    act(() => within(row).getByRole("button", { name: "Discard" }).click());
    await jump(0);
    expect(sessionStorage.getItem(slot)).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(asksBeforeUnload()).toBe(false);
  } finally {
    restore?.();
    unmount?.();
    patch.mockRestore();
    realClock();
  }
});

function SessionSurface(): ReactNode {
  const sends = useSessionSends("planner-session");
  return (
    <>
      <button
        onClick={() => sends.send(["agent-composer"], "Status please", "steer")}
        type="button"
      >
        Send a message
      </button>
      {sends.pending.map((held) => (
        <PendingSendTurn held={held} key={held.id} sends={sends} />
      ))}
    </>
  );
}

/** The test reset retires the page's storage and empties it. A browser reload keeps the bytes. */
function reloadWithKept(slot: string): void {
  const bytes = sessionStorage.getItem(slot);
  if (bytes === null) throw new Error("No kept entry to reload");
  resetWriteStorage();
  sessionStorage.setItem(slot, bytes);
}

test("a stopped write stays kept as a composer send and after a reload shows in the indicator with Retry under its key and Discard", async () => {
  await warmMarkdownRenderer();
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const send = spyOn(api, "createAgentMessage").mockRejectedValue(refusal);
  try {
    for (const action of ["Retry", "Discard"] as const) {
      const page = mountIndicator(<SessionSurface />);
      let key: string | undefined;
      try {
        await user.click(screen.getByRole("button", { name: "Send a message" }));
        expect(screen.queryByTestId("pending-writes")).toBeNull();
        await jump(SEND_DEADLINE_MS + 1_000);
        expect(screen.queryByTestId("pending-writes")).toBeNull();
        const turn = within(screen.getByTestId("agent-send-held"));
        await user.click(turn.getByRole("button", { name: "Stop trying" }));
        await jump(60_000);
        const rows = writesOf(page.client).rows();
        expect(rows).toMatchObject([{ claimed: false, status: "refused" }]);
        key = rows[0]?.key;
        expect(sessionStorage.getItem(`dispatch.write:${key}`)).toContain('"kind":"stopped"');
        expect(turn.getByRole("button", { name: "Retry" })).toBeVisible();
        const row = pendingRow("Message");
        expect(row).not.toHaveAttribute("role", "alert");
        expect(within(row).getByRole("button", { name: "Retry" })).toBeVisible();
        expect(within(row).getByRole("button", { name: "Discard" })).toBeVisible();
      } finally {
        page.unmount();
      }
      reloadWithKept(`dispatch.write:${key}`);

      const reloaded = mountIndicator();
      try {
        const calls = send.mock.calls.length;
        act(() => writesOf(reloaded.client).resume("alice"));
        expect(writesOf(reloaded.client).rows()).toMatchObject([{ key, status: "refused" }]);
        expect(send).toHaveBeenCalledTimes(calls);
        expect(screen.queryByTestId("agent-send-held")).toBeNull();
        const row = within(pendingRow("Message"));
        expect(row.getByRole("button", { name: "Retry" })).toBeVisible();
        expect(row.getByRole("button", { name: "Discard" })).toBeVisible();
        if (action === "Retry") {
          send.mockResolvedValueOnce({
            body: "Status please",
            deliveries: [],
            id: "message-1",
          } as never);
        }
        await user.click(row.getByRole("button", { name: action }));
        await settle();
        expect(send).toHaveBeenCalledTimes(calls + (action === "Retry" ? 1 : 0));
        if (action === "Retry") expect(send.mock.calls.at(-1)?.[2]?.key).toBe(key);
        expect(sessionStorage.getItem(`dispatch.write:${key}`)).toBeNull();
        expect(screen.queryByTestId("pending-writes")).toBeNull();
      } finally {
        reloaded.unmount();
        resetWriteStorage();
      }
    }
  } finally {
    send.mockRestore();
    realClock();
  }
});

test.each([
  ["a stopped write stays kept across a reload with Retry and Discard", "Discard"],
  ["a stopped write stays kept and its Retry after a reload goes under its key", "Retry"],
  [
    "a stopped write stays kept when its Retry from Pending changes fails to keep, and a reload before the answer brings it back under its key",
    "Retry without storage",
  ],
] as const)("%s", async (_title, action) => {
  const user = userEvent.setup();
  const key = keyMinted(Date.now());
  const { slot } = seedKept(key, {
    label: "Kept stop",
    state: { refusal: { kind: "stopped" }, status: "refused" },
  });
  const answer = Promise.withResolvers<void>();
  const send = spyOn(api, "send").mockImplementation(async () => {
    await answer.promise;
    return {} as never;
  });
  const page = mountIndicator();
  try {
    act(() => writesOf(page.client).resume("alice"));
    const bytes = sessionStorage.getItem(slot);
    expect(bytes).toContain('"kind":"stopped"');
    expect(writesOf(page.client).rows()).toMatchObject([
      { key, refusal: new SendStoppedError(), status: "refused" },
    ]);
    expect(send).not.toHaveBeenCalled();
    expect(asksBeforeUnload()).toBe(true);
    const row = pendingRow("Kept stop");
    expect(row).toHaveTextContent("Not confirmed: Kept stop — it may have been saved.");
    expect(within(row).getByRole("button", { name: "Retry" })).toBeVisible();
    expect(within(row).getByRole("button", { name: "Discard" })).toBeVisible();
    if (action === "Discard") {
      await user.click(within(row).getByRole("button", { name: "Discard" }));
      expect(sessionStorage.getItem(slot)).toBeNull();
      expect(asksBeforeUnload()).toBe(false);
      expect(screen.queryByTestId("pending-writes")).toBeNull();
      return;
    }

    let restore: (() => void) | undefined;
    try {
      if (action === "Retry without storage") restore = replaceSetItem(refuseStorage);
      await user.click(within(row).getByRole("button", { name: "Retry" }));
    } finally {
      restore?.();
    }
    expect(send).toHaveBeenCalledTimes(1);
    expect(send.mock.calls[0]?.[1].key).toBe(key);
    if (action === "Retry without storage") {
      expect(sessionStorage.getItem(slot)).toBe(bytes);
      expect(screen.getByTestId("pending-writes")).not.toHaveTextContent(/reload loses it/);
      page.unmount();
      reloadWithKept(slot);
      const second = mountIndicator();
      try {
        act(() => writesOf(second.client).resume("alice"));
        expect(sessionStorage.getItem(slot)).toBe(bytes);
        expect(pendingRow("Kept stop")).toHaveTextContent(
          "Not confirmed: Kept stop — it may have been saved."
        );
        expect(
          within(pendingRow("Kept stop")).getByRole("button", { name: "Retry" })
        ).toBeVisible();
        expect(
          within(pendingRow("Kept stop")).getByRole("button", { name: "Discard" })
        ).toBeVisible();
        expect(send).toHaveBeenCalledTimes(1);
      } finally {
        second.unmount();
      }
    } else {
      await act(async () => answer.resolve());
      expect(sessionStorage.getItem(slot)).toBeNull();
      expect(screen.queryByTestId("pending-writes")).toBeNull();
    }
  } finally {
    page.unmount();
    send.mockRestore();
    sessionStorage.removeItem(slot);
  }
});

test("a composer write whose storage refused while queued will not survive a reload", async () => {
  const { client, unmount } = mountIndicator();
  const writes = writesOf(client);
  const sends = answerSends();
  const answer = Promise.withResolvers<unknown>();
  const queued = jest.fn(async () => ({}));
  const preceding = "Earlier change";
  const send = (label: string, attempt: () => Promise<unknown>) => {
    act(() => {
      void writes
        .run({
          detail: null,
          kind: plainWrite,
          label,
          presentation: "composer",
          request: sends.answer({ ...patch }, attempt),
          target: "issue:CORE-1",
          what: "your comment",
        })
        .catch(() => undefined);
    });
  };
  try {
    send(preceding, () => answer.promise);
    expect(writes.rows()).toMatchObject([{ status: "sending", storageRefused: false }]);
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    let restore: (() => void) | undefined;
    try {
      restore = replaceSetItem(refuseStorage);
      send("Later comment", queued);
      expect(writes.rows()).toMatchObject([
        { label: preceding, status: "sending" },
        { label: "Later comment", status: "queued", storageRefused: true },
      ]);
      expect(queued).not.toHaveBeenCalled();
      const row = pendingRow("Later comment");
      expect(row).toHaveTextContent("Waiting to send");
      expect(row).toHaveTextContent(`${storageWarning("your comment")} It is still being sent.`);
      expect(within(screen.getByTestId("pending-writes")).queryByRole("status")).toBeNull();
      await userEvent.setup().click(within(row).getByRole("button", { name: "Discard" }));
      expect(screen.queryByTestId("pending-writes")).toBeNull();
    } finally {
      restore?.();
    }
    await act(async () => answer.resolve({}));
    expect(queued).not.toHaveBeenCalled();
  } finally {
    sends.restore();
    unmount();
  }
});

// A write the reader stopped may have landed: its row says that Dispatch has not confirmed it and
// what it may have been, in the write's own word for what it does once it lands, never that it
// was not saved, and its Retry asks again under the write's own key. Its line is no `alert`, as
// no line of a refused write is, whatever ended it.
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

/** Has the store of `client` take up, as the app does once signed in, a write of alice's kept in
 *  the tab, pressed longer ago than a page makes one again on its own, that was still out when the
 *  page went: labelled `label`, doing `made` once it lands, its key having carried `carried` -
 *  `null` where no request went out under it (`keptLongAgo`). */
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

// A write a reload interrupted after its request went out may have landed as much as one the
// reader stopped: its row says so, in the write's own word for what it does once it lands, and
// offers Retry under its key and Discard, with no `alert`. It never says it was not saved.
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

// A write a reload interrupted before any request of it went out never reached Dispatch: its row
// alone says it was not saved, because the page closed before it went out, and what its Retry
// does. Its line is no `alert`, as no line of a refused write is, whatever ended it.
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
