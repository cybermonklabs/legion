import { afterEach, beforeEach, expect, jest, type Mock, test } from "bun:test";
import {
  GOING_ERROR_ANSWER_FAILED,
  GOING_ERROR_ANSWER_STOPPED,
  GOING_ERROR_ANSWER_SUPERSEDED,
  GOING_ERROR_SERVER_RESTARTED,
} from "@legion/contracts";
import { act, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";

import { realClock, tick } from "../../__tests__/fake-clock";
import { userOnFakeClock } from "../../__tests__/user";
import {
  ApiError,
  type api,
  NetworkError,
  REQUEST_DEADLINE_MS,
  RequestTimeoutError,
} from "../../api/client";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  expectKeptFor,
  type GoingBarSpies,
  type OpenedStream,
  pauseRest,
  renderBar,
  send,
  spyOnGoingBar,
  type,
} from "./going-bar-fixture";
import { forgetAnsweredRun } from "./useGoingAnswer";
import { MEANING_PAUSE_MS } from "./useTieredSearch";

// How the bar's answer is stopped or replaced, as the person meets it: the card's Stop and Esc in
// the box, which cancel its run on Dispatch and say so once Dispatch took the cancel, the cancel
// the next keystroke sends, the endings a stopped, superseded or restarted run's stream brings,
// and a replace frame. The clock is held, as in AnswerPanel.test.tsx, so which of the bar's timers
// has fired is the row's to decide.

let streams: OpenedStream[];
let createGoingRequest: Mock<typeof api.createGoingRequest>;
let cancelGoingRequest: Mock<typeof api.cancelGoingRequest>;
let spies: GoingBarSpies;

beforeEach(() => {
  jest.useFakeTimers();
  spies = spyOnGoingBar();
  ({ cancelGoingRequest, createGoingRequest, streams } = spies);
});

afterEach(() => {
  spies.restore();
  forgetAnsweredRun();
  realClock();
});

// The keystroke's cancel names its reason: where the bar asks the words now in the box, a newer
// question takes the run's place, so the cancel says the run was superseded - for a run whose
// request was still out too, cancelled with that reason the moment its id is known. Emptying the
// box asks no newer question: its cancel gives no reason, which Dispatch reads as a stop.
test("the keystroke's cancel says a newer question superseded the run, one whose request was still out included, and emptying the box says nothing, a stop", async () => {
  const user = userOnFakeClock();
  const bar = renderBar();
  const reasons = () => cancelGoingRequest.mock.calls.map(([id, , reason]) => [id, reason]);
  try {
    await type(user, "astrolabe");
    await tick(pauseRest);
    await waitFor(() => expect(streams).toHaveLength(1));
    send(streams[0], { data: { text: "The first answer" }, event: "text" });
    await user.clear(screen.getByRole("combobox", { name: "Search" }));
    await waitFor(() => expect(reasons()).toEqual([["run-1", undefined]]));

    // The next question's request is held, and one more letter types past it while it is out.
    const answered = Promise.withResolvers<void>();
    createGoingRequest.mockImplementationOnce(async (input) => {
      await answered.promise;
      return {
        author: { id: "alice", kind: "user" },
        created_at: new Date().toISOString(),
        ends_at: new Date(Date.now() + 60_000).toISOString(),
        id: "run-late",
        project: input.project ?? "",
        words: input.words,
      };
    });
    await type(user, "sextant");
    await tick(pauseRest);
    await waitFor(() => expect(createGoingRequest).toHaveBeenCalledTimes(2));
    await user.keyboard("s");
    await tick(0);
    expect(reasons()).toEqual([["run-1", undefined]]);
    await act(async () => answered.resolve());
    await waitFor(() =>
      expect(reasons()).toEqual([
        ["run-1", undefined],
        ["run-late", "superseded"],
      ])
    );
  } finally {
    bar.unmount();
  }
});

// The person can stop the short answer at any time (R3): the card offers Stop beside Open in
// panel, in its style, while the answer is asked or streams. Stop cancels the run on Dispatch,
// once, and lets its stream go; the card keeps the text it drew, settled, says the person stopped
// it, and offers Stop no more. The press leaves the focus in the box.
test("Stop on the card of a streaming answer cancels its run once, keeps its text, and says the person stopped it", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const bar = renderBar();
  try {
    await type(user, "astrolabe");
    await tick(pauseRest);
    await waitFor(() => expect(streams).toHaveLength(1));
    const card = await screen.findByTestId("going-answer");
    // Asked and not yet streaming, the card offers Stop already.
    expect(card).toHaveAttribute("data-state", "asking");
    expect(within(card).getByRole("button", { name: "Stop" })).toBeInTheDocument();

    send(streams[0], { data: { text: "The first answer" }, event: "text" });
    await waitFor(() => expect(card).toHaveAttribute("data-state", "streaming"));
    const stop = within(card).getByRole("button", { name: "Stop" });
    expect(stop).toHaveAttribute("data-testid", "going-answer-stop");
    const open = within(card).getByRole("button", { name: "Open in panel" });
    expect(stop.parentElement).toBe(open.parentElement);
    expect(stop.className).toBe(open.className);
    expect(cancelGoingRequest).not.toHaveBeenCalled();

    await user.click(stop);
    await waitFor(() => expect(card).toHaveAttribute("data-state", "stopped"));
    expect(cancelGoingRequest.mock.calls.map(([id, , reason]) => [id, reason])).toEqual([
      ["run-1", undefined],
    ]);
    expect(streams[0]?.signal.aborted).toBe(true);
    expect(screen.getByTestId("going-answer-text").textContent).toBe("The first answer");
    // The card says so once Dispatch took the cancel.
    expect(await screen.findByTestId("going-answer-stopped")).toHaveTextContent(
      "You stopped this answer."
    );
    expect(within(card).queryByRole("button", { name: "Stop" })).toBeNull();
    expect(screen.queryByTestId("going-answer-status")).toBeNull();
    expect(card).toHaveAttribute("aria-busy", "false");
    expect(screen.getByRole("combobox", { name: "Search" })).toHaveFocus();
    // A frame the let-go stream still delivers is drawn nowhere.
    send(streams[0], { data: { text: " and more" }, event: "text" });
    await tick(0);
    expect(screen.getByTestId("going-answer-text").textContent).toBe("The first answer");
  } finally {
    bar.unmount();
  }
  // Closing the bar after the stop cancels nothing more.
  expect(cancelGoingRequest).toHaveBeenCalledTimes(1);
});

// Stop is offered only while the answer to the words in the box is asked or streams: never once
// it ended or failed, since nothing of it is still to come, and never on an answer the person
// typed past before the pause asks the newer words, since the keystroke already cancelled its run
// and no newer run is out to stop.
test("the card offers Stop only while the answer to the words in the box streams: not once it ended or failed, nor on an answer typed past before the newer words are asked", async () => {
  const user = userOnFakeClock();
  const bar = renderBar();
  try {
    await type(user, "astrolabe");
    await tick(pauseRest);
    await waitFor(() => expect(streams).toHaveLength(1));
    send(streams[0], { data: { text: "The first answer" }, event: "text" });
    await waitFor(() => expect(screen.getByRole("button", { name: "Stop" })).toBeInTheDocument());
    send(streams[0], { data: { items: 0, words: 3 }, event: "end" });
    await waitFor(() =>
      expect(screen.getByTestId("going-answer")).toHaveAttribute("data-state", "ended")
    );
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
    expect(screen.getByRole("button", { name: "Open in panel" })).toBeInTheDocument();

    await user.keyboard("s");
    await tick(MEANING_PAUSE_MS);
    await waitFor(() => expect(streams).toHaveLength(2));
    send(streams[1], { data: { text: "The second answer" }, event: "text" });
    await waitFor(() => expect(screen.getByRole("button", { name: "Stop" })).toBeInTheDocument());
    // One more letter: the answer still streaming is kept as the earlier words', with no Stop.
    await user.keyboard("e");
    await expectKeptFor("astrolabes");
    expect(screen.getByTestId("going-answer")).toHaveAttribute("data-state", "stale");
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();

    await tick(MEANING_PAUSE_MS);
    await waitFor(() => expect(streams).toHaveLength(3));
    send(streams[2], { data: { code: GOING_ERROR_ANSWER_FAILED }, event: "error" });
    await waitFor(() =>
      expect(screen.getByTestId("going-answer")).toHaveAttribute("data-state", "failed")
    );
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
  } finally {
    bar.unmount();
  }
  // The keystroke cancelled the run it typed past, as superseded; the run that ended and the one
  // that failed were never cancelled.
  expect(cancelGoingRequest.mock.calls.map(([id, , reason]) => [id, reason])).toEqual([
    ["run-2", "superseded"],
  ]);
});

/** The two ways the person stops the answer to the words in the box: the card's Stop, and Esc in
 *  the box. */
const STOPS: readonly (readonly [string, (user: UserEvent) => Promise<void>])[] = [
  ["the card's Stop", (user) => user.click(screen.getByRole("button", { name: "Stop" }))],
  ["Esc in the box", (user) => user.keyboard("{Escape}")],
];

// The person can stop the answer at any time (R3), the answer to words typed past another too:
// once the pause asks the newer words, and before any frame of their run comes, the card still
// shows the answer typed past in that run's place, offers Stop, and the hints say Esc Stop. The
// card's Stop, or Esc in the box, stops the newer run: its cancel gives no reason, a stop, and the
// card says the person stopped the answer; the bar stays open, with the words in its box.
for (const [way, press] of STOPS) {
  test(`${way} stops the newer run of words typed past an answer before its first frame, and the box keeps the words`, async () => {
    await warmMarkdownRenderer();
    const user = userOnFakeClock();
    let closed = 0;
    const bar = renderBar(undefined, () => {
      closed += 1;
    });
    const reasons = () => cancelGoingRequest.mock.calls.map(([id, , reason]) => [id, reason]);
    try {
      await type(user, "astrolabe");
      await tick(pauseRest);
      await waitFor(() => expect(streams).toHaveLength(1));
      send(streams[0], { data: { text: "The first answer" }, event: "text" });
      await screen.findByTestId("going-answer-text");
      await user.keyboard("s");
      await expectKeptFor("astrolabe");
      const hints = screen.getByTestId("search-keyboard-hints");
      // Before the pause no newer run is out: there is nothing to stop.
      expect(hints).toHaveTextContent("Esc Close");
      expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();

      await tick(MEANING_PAUSE_MS);
      await waitFor(() => expect(streams).toHaveLength(2));
      const card = screen.getByTestId("going-answer");
      expect(card).toHaveAttribute("data-state", "stale");
      await waitFor(() => expect(hints).toHaveTextContent("Esc Stop"));
      expect(within(card).getByRole("button", { name: "Stop" })).toBeInTheDocument();
      expect(reasons()).toEqual([["run-1", "superseded"]]);

      await press(user);
      await waitFor(() =>
        expect(screen.getByTestId("going-answer")).toHaveAttribute("data-state", "stopped")
      );
      expect(reasons()).toEqual([
        ["run-1", "superseded"],
        ["run-2", undefined],
      ]);
      expect(streams[1]?.signal.aborted).toBe(true);
      expect(await screen.findByTestId("going-answer-stopped")).toHaveTextContent(
        "You stopped this answer."
      );
      expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
      expect(hints).toHaveTextContent("Esc Close");
      expect(closed).toBe(0);
      const box = screen.getByRole("combobox", { name: "Search" });
      expect(box).toHaveValue("astrolabes");
      expect(box).toHaveFocus();
    } finally {
      bar.unmount();
    }
    expect(cancelGoingRequest).toHaveBeenCalledTimes(2);
  });
}

// Stop pressed from the keyboard - the focus on it, then Enter - stops the answer as a press of
// the pointer does, and the focus is back in the box, so the person types on: the button leaves
// with the answer it stopped, and would take the focus with it.
test("Enter on the card's Stop, focused, stops the answer, and the box holds the focus", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const bar = renderBar();
  try {
    await type(user, "astrolabe");
    await tick(pauseRest);
    await waitFor(() => expect(streams).toHaveLength(1));
    send(streams[0], { data: { text: "The first answer" }, event: "text" });
    const stop = await screen.findByRole("button", { name: "Stop" });
    act(() => stop.focus());
    expect(stop).toHaveFocus();

    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(screen.getByTestId("going-answer")).toHaveAttribute("data-state", "stopped")
    );
    expect(cancelGoingRequest.mock.calls.map(([id, , reason]) => [id, reason])).toEqual([
      ["run-1", undefined],
    ]);
    expect(screen.queryByRole("button", { name: "Stop" })).toBeNull();
    expect(screen.getByRole("combobox", { name: "Search" })).toHaveFocus();
  } finally {
    bar.unmount();
  }
});

// The card says the person stopped the answer only once Dispatch took the stop: a cancel that
// fails is sent once more, and where that fails too, the card says the stop did not reach Dispatch
// and that the answer may go on, and never that the person stopped it.
test("a stop whose cancel fails twice is sent twice, and the card says it did not reach Dispatch and the answer may go on", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const bar = renderBar();
  cancelGoingRequest.mockRejectedValue(new Error("Dispatch could not be reached."));
  try {
    await type(user, "astrolabe");
    await tick(pauseRest);
    await waitFor(() => expect(streams).toHaveLength(1));
    send(streams[0], { data: { text: "The first answer" }, event: "text" });
    await user.click(await screen.findByRole("button", { name: "Stop" }));

    const lost = await screen.findByTestId("going-answer-stop-failed");
    expect(lost.textContent).toBe("Your stop did not reach Dispatch, so this answer may go on.");
    expect(lost).toHaveAttribute("role", "alert");
    expect(cancelGoingRequest.mock.calls.map(([id, , reason]) => [id, reason])).toEqual([
      ["run-1", undefined],
      ["run-1", undefined],
    ]);
    const card = screen.getByTestId("going-answer");
    expect(card).toHaveAttribute("data-state", "stopped");
    expect(screen.queryByTestId("going-answer-stopped")).toBeNull();
    expect(card.textContent).not.toContain("You stopped this answer.");
    expect(screen.getByTestId("going-answer-text").textContent).toBe("The first answer");
    expect(within(card).queryByRole("button", { name: "Stop" })).toBeNull();
  } finally {
    bar.unmount();
  }
  // Closing the bar after the stop sends no third.
  expect(cancelGoingRequest).toHaveBeenCalledTimes(2);
});

// A stop whose first cancel fails and whose second reaches Dispatch is a stop: while the cancel
// is out the card says nothing of it, and once Dispatch took it the card says the person stopped
// the answer.
test("a stop whose first cancel fails and whose second reaches Dispatch says the person stopped the answer, and nothing before", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const bar = renderBar();
  const first = Promise.withResolvers<never>();
  const second = Promise.withResolvers<void>();
  cancelGoingRequest
    .mockImplementationOnce(() => first.promise)
    .mockImplementationOnce(async (id) => {
      await second.promise;
      return { cancelled_at: new Date().toISOString(), id };
    });
  try {
    await type(user, "astrolabe");
    await tick(pauseRest);
    await waitFor(() => expect(streams).toHaveLength(1));
    send(streams[0], { data: { text: "The first answer" }, event: "text" });
    await user.click(await screen.findByRole("button", { name: "Stop" }));
    const card = screen.getByTestId("going-answer");
    await waitFor(() => expect(card).toHaveAttribute("data-state", "stopped"));
    expect(screen.queryByTestId("going-answer-stopped")).toBeNull();
    expect(screen.queryByTestId("going-answer-stop-failed")).toBeNull();

    await act(async () => first.reject(new Error("Dispatch could not be reached.")));
    await waitFor(() => expect(cancelGoingRequest).toHaveBeenCalledTimes(2));
    expect(screen.queryByTestId("going-answer-stopped")).toBeNull();
    expect(screen.queryByTestId("going-answer-stop-failed")).toBeNull();

    await act(async () => second.resolve());
    expect(await screen.findByTestId("going-answer-stopped")).toHaveTextContent(
      "You stopped this answer."
    );
    expect(screen.queryByTestId("going-answer-stop-failed")).toBeNull();
    expect(cancelGoingRequest.mock.calls.map(([id, , reason]) => [id, reason])).toEqual([
      ["run-1", undefined],
      ["run-1", undefined],
    ]);
  } finally {
    bar.unmount();
  }
});

/** Holds the request that starts the next run until the row settles it: resolved, it answers the
 *  run `run-held`; rejected, it fails with the row's error. */
function holdCreate() {
  const held = Promise.withResolvers<void>();
  createGoingRequest.mockImplementationOnce(async (input) => {
    await held.promise;
    return {
      author: { id: "alice", kind: "user" },
      created_at: new Date().toISOString(),
      ends_at: new Date(Date.now() + 60_000).toISOString(),
      id: "run-held",
      project: input.project ?? "",
      words: input.words,
    };
  });
  return held;
}

/** Asks "astrolabe" and presses the card's Stop while the request that starts its run is out,
 *  and answers the card, settled as stopped with neither note, and nothing cancelled yet. */
async function stopWhileAsked(user: UserEvent): Promise<HTMLElement> {
  await type(user, "astrolabe");
  await tick(pauseRest);
  await waitFor(() => expect(createGoingRequest).toHaveBeenCalledTimes(1));
  await user.click(await screen.findByRole("button", { name: "Stop" }));
  const card = screen.getByTestId("going-answer");
  await waitFor(() => expect(card).toHaveAttribute("data-state", "stopped"));
  expect(screen.queryByTestId("going-answer-stopped")).toBeNull();
  expect(screen.queryByTestId("going-answer-stop-failed")).toBeNull();
  expect(cancelGoingRequest).not.toHaveBeenCalled();
  return card;
}

// The person can stop the answer while the request that starts its run is still out: the card
// settles as stopped at once, with neither note, and the run is cancelled the moment its id is
// known, with no reason, a stop. Once Dispatch took that cancel the card says the person stopped
// the answer, and no stream of the run is opened.
test("a stop while the run's request is out cancels the run once its id is known, and the card says the person stopped it", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const bar = renderBar();
  const created = holdCreate();
  try {
    await stopWhileAsked(user);
    await act(async () => created.resolve());
    expect(await screen.findByTestId("going-answer-stopped")).toHaveTextContent(
      "You stopped this answer."
    );
    expect(cancelGoingRequest.mock.calls.map(([id, , reason]) => [id, reason])).toEqual([
      ["run-held", undefined],
    ]);
    expect(screen.queryByTestId("going-answer-stop-failed")).toBeNull();
    expect(streams).toHaveLength(0);
  } finally {
    bar.unmount();
  }
  expect(cancelGoingRequest).toHaveBeenCalledTimes(1);
});

/** The failures of the request that starts a run which say nothing of whether Dispatch took it:
 *  the connection dropped, Dispatch went silent past the deadline, or it answered a 5xx. */
const CREATE_FAILURES: readonly (readonly [string, Error])[] = [
  ["a NetworkError", new NetworkError("/api/v1/going/requests", new TypeError("Failed to fetch"))],
  ["a RequestTimeoutError", new RequestTimeoutError("/api/v1/going/requests", REQUEST_DEADLINE_MS)],
  ["a 503", new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" })],
];

// A stop while the run's request is out reaches no run where that request then fails in a way
// that says nothing of whether Dispatch took it: the run may have started, and goes on with no id
// to cancel it by. The card never says the person stopped the answer: it says the stop did not
// reach Dispatch and that the answer may go on, and nothing is cancelled.
for (const [failure, error] of CREATE_FAILURES) {
  test(`a stop while the run's request is out, which then fails with ${failure}, says the stop did not reach Dispatch and the answer may go on`, async () => {
    await warmMarkdownRenderer();
    const user = userOnFakeClock();
    const bar = renderBar();
    const created = holdCreate();
    try {
      const card = await stopWhileAsked(user);
      await act(async () => created.reject(error));
      const lost = await screen.findByTestId("going-answer-stop-failed");
      expect(lost.textContent).toBe("Your stop did not reach Dispatch, so this answer may go on.");
      expect(lost).toHaveAttribute("role", "alert");
      expect(card).toHaveAttribute("data-state", "stopped");
      expect(screen.queryByTestId("going-answer-stopped")).toBeNull();
      expect(card.textContent).not.toContain("You stopped this answer.");
      expect(screen.queryByTestId("going-answer-unreachable")).toBeNull();
    } finally {
      bar.unmount();
    }
    expect(cancelGoingRequest).not.toHaveBeenCalled();
  });
}

// A stop while the run's request is out that Dispatch then refuses (a 4xx) took: Dispatch started
// no run of the request, so nothing is left to cancel, and the card says the person stopped the
// answer, with no failure of the request.
test("a stop while the run's request is out, which Dispatch then refuses, says the person stopped the answer and cancels nothing", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const bar = renderBar();
  const created = holdCreate();
  try {
    await stopWhileAsked(user);
    await act(async () =>
      created.reject(new ApiError(400, { code: "CAP_EXCEEDED", error: "the words are too long" }))
    );
    expect(await screen.findByTestId("going-answer-stopped")).toHaveTextContent(
      "You stopped this answer."
    );
    expect(screen.queryByTestId("going-answer-stop-failed")).toBeNull();
    expect(screen.queryByTestId("going-answer-unreachable")).toBeNull();
  } finally {
    bar.unmount();
  }
  expect(cancelGoingRequest).not.toHaveBeenCalled();
});

/** How the held cancel of a stop settles once the person typed on - Dispatch takes it, or it and
 *  the one sent again both fail - and the note, by its test id and its words, the card owes. */
const HELD_CANCELS: readonly (readonly [string, boolean, string, string])[] = [
  ["reaches Dispatch", true, "going-answer-stopped", "You stopped this answer."],
  [
    "fails twice",
    false,
    "going-answer-stop-failed",
    "Your stop did not reach Dispatch, so this answer may go on.",
  ],
];

// A stop whose cancel is still out as the person types on settles the card the panel keeps for
// the words typed past: drawn as it stood at the keystroke, with neither note while the cancel is
// out, it says the person stopped the answer once Dispatch took the cancel, and that the stop did
// not reach Dispatch and the answer may go on where both cancels failed.
for (const [ending, reaches, note, words] of HELD_CANCELS) {
  test(`a stop whose cancel ${ending} after the person typed on gives the card kept for the earlier words its note`, async () => {
    await warmMarkdownRenderer();
    const user = userOnFakeClock();
    const bar = renderBar();
    const first = Promise.withResolvers<void>();
    const second = Promise.withResolvers<void>();
    cancelGoingRequest
      .mockImplementationOnce(async (id) => {
        await first.promise;
        return { cancelled_at: new Date().toISOString(), id };
      })
      .mockImplementationOnce(async (id) => {
        await second.promise;
        return { cancelled_at: new Date().toISOString(), id };
      });
    try {
      await type(user, "astrolabe");
      await tick(pauseRest);
      await waitFor(() => expect(streams).toHaveLength(1));
      send(streams[0], { data: { text: "The first answer" }, event: "text" });
      await user.click(await screen.findByRole("button", { name: "Stop" }));
      await waitFor(() =>
        expect(screen.getByTestId("going-answer")).toHaveAttribute("data-state", "stopped")
      );

      // One more letter while the cancel is out: the card is kept for the words typed past, as it
      // stood, with neither note yet.
      await user.keyboard("s");
      await expectKeptFor("astrolabe");
      expect(screen.getByTestId("going-answer")).toHaveAttribute("data-state", "stale");
      expect(screen.queryByTestId("going-answer-stopped")).toBeNull();
      expect(screen.queryByTestId("going-answer-stop-failed")).toBeNull();

      if (reaches) {
        await act(async () => first.resolve());
      } else {
        await act(async () => first.reject(new Error("Dispatch could not be reached.")));
        await waitFor(() => expect(cancelGoingRequest).toHaveBeenCalledTimes(2));
        await act(async () => second.reject(new Error("Dispatch could not be reached.")));
      }
      expect(await screen.findByTestId(note)).toHaveTextContent(words);
      expect(screen.getByTestId("going-answer")).toHaveAttribute("data-state", "stale");
      expect(screen.getByTestId("going-answer-text").textContent).toBe("The first answer");
      expect(
        screen.queryByTestId(reaches ? "going-answer-stop-failed" : "going-answer-stopped")
      ).toBeNull();
      expect(cancelGoingRequest.mock.calls.map(([id, , reason]) => [id, reason])).toEqual(
        reaches
          ? [["run-1", undefined]]
          : [
              ["run-1", undefined],
              ["run-1", undefined],
            ]
      );
    } finally {
      bar.unmount();
    }
  });
}

// A short answer its server ended as it shut down (`GOING_ERROR_SERVER_RESTARTED`) was stopped by
// no person: the card keeps the words that streamed before, says Dispatch restarted and to ask
// again, with no full-answer step, and says nothing of a stop.
test("an answer its server ended as it shut down says Dispatch restarted and to ask again, and not that the person stopped it", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const bar = renderBar();
  try {
    await type(user, "astrolabe");
    await tick(pauseRest);
    await waitFor(() => expect(streams).toHaveLength(1));
    send(
      streams[0],
      { data: { text: "The first answer" }, event: "text" },
      { data: { code: GOING_ERROR_SERVER_RESTARTED }, event: "error" }
    );
    await waitFor(() =>
      expect(screen.getByTestId("going-answer-error").textContent).toBe(
        "Dispatch restarted while it answered. Ask again."
      )
    );
    const card = screen.getByTestId("going-answer");
    expect(card).toHaveAttribute("data-state", "failed");
    expect(screen.getByTestId("going-answer-text").textContent).toBe("The first answer");
    expect(screen.queryByTestId("going-answer-stopped")).toBeNull();
    expect(card.textContent).not.toContain("You stopped this answer.");
    expect(card.textContent).not.toContain("Ask for the full answer.");
    expect(card.textContent).not.toContain(GOING_ERROR_SERVER_RESTARTED);
    expect(within(card).queryByRole("button", { name: "Stop" })).toBeNull();
  } finally {
    bar.unmount();
  }
  expect(cancelGoingRequest).not.toHaveBeenCalled();
});

// A reader that did not stop the answer - a reload, another tab - reads the person's stop as the
// stream's ending (`GOING_ERROR_ANSWER_STOPPED`): the card settles it as its own Stop does, keeping
// the words that streamed, with the note and no alert, and this card cancels nothing.
test("an answer whose stream ends with ANSWER_STOPPED settles as stopped, with the note and no alert", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const bar = renderBar();
  try {
    await type(user, "astrolabe");
    await tick(pauseRest);
    await waitFor(() => expect(streams).toHaveLength(1));
    send(
      streams[0],
      { data: { text: "The first answer" }, event: "text" },
      { data: { code: GOING_ERROR_ANSWER_STOPPED }, event: "error" }
    );
    const card = screen.getByTestId("going-answer");
    await waitFor(() => expect(card).toHaveAttribute("data-state", "stopped"));
    expect(screen.getByTestId("going-answer-stopped")).toHaveTextContent(
      "You stopped this answer."
    );
    expect(screen.getByTestId("going-answer-text").textContent).toBe("The first answer");
    expect(screen.queryByTestId("going-answer-error")).toBeNull();
    expect(within(card).queryByRole("alert")).toBeNull();
    expect(within(card).queryByRole("button", { name: "Stop" })).toBeNull();
    expect(card).toHaveAttribute("aria-busy", "false");
    expect(card.textContent).not.toContain(GOING_ERROR_ANSWER_STOPPED);
  } finally {
    bar.unmount();
  }
  expect(cancelGoingRequest).not.toHaveBeenCalled();
});

// A newer question of the same person replaced the answer (`GOING_ERROR_ANSWER_SUPERSEDED`): the
// card keeps the words that streamed and says so, with no full-answer step, since the newer
// question is the one answered now, and says nothing of a stop.
test("an answer whose stream ends with ANSWER_SUPERSEDED says a newer question replaced it, with no full-answer step", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const bar = renderBar();
  try {
    await type(user, "astrolabe");
    await tick(pauseRest);
    await waitFor(() => expect(streams).toHaveLength(1));
    send(
      streams[0],
      { data: { text: "The first answer" }, event: "text" },
      { data: { code: GOING_ERROR_ANSWER_SUPERSEDED }, event: "error" }
    );
    await waitFor(() =>
      expect(screen.getByTestId("going-answer-error").textContent).toBe(
        "A newer question replaced this answer."
      )
    );
    const card = screen.getByTestId("going-answer");
    expect(card).toHaveAttribute("data-state", "failed");
    expect(screen.getByTestId("going-answer-text").textContent).toBe("The first answer");
    expect(card.textContent).not.toContain("Ask for the full answer.");
    expect(card.textContent).not.toContain(GOING_ERROR_ANSWER_SUPERSEDED);
    expect(screen.queryByTestId("going-answer-stopped")).toBeNull();
    expect(within(card).queryByRole("button", { name: "Stop" })).toBeNull();
  } finally {
    bar.unmount();
  }
  expect(cancelGoingRequest).not.toHaveBeenCalled();
});

// The server may replace an answer some of whose words had already streamed (R3): where its check
// refuses the reply, or where the model's next answer does not extend a preamble that streamed. Its
// replace frame voids every frame of the answer before it - the text, the items, the cut and the
// changed lines - and the frames after it are the answer from its first word, under a line that
// says Dispatch replaced the first.
test("a replace frame voids every frame of the answer before it, and the card draws the answer after it alone, saying Dispatch replaced the first", async () => {
  await warmMarkdownRenderer();
  const user = userOnFakeClock();
  const bar = renderBar();

  try {
    await type(user, "astrolabe");
    await tick(pauseRest);
    await waitFor(() => expect(streams).toHaveLength(1));
    send(
      streams[0],
      { data: { text: "For LEGION\\-3\\, Dispatch holds no answer\\." }, event: "text" },
      {
        data: { href: "/issues/LEGION-3", id: "LEGION-3", kind: "issue", title: "Instruments" },
        event: "item",
      },
      { data: { words: 120 }, event: "cut" },
      { data: { dropped: 1 }, event: "changed" }
    );
    await tick(0);
    const first = await screen.findByTestId("going-answer-text");
    await waitFor(() =>
      expect(within(first).getByTestId("item-chip")).toHaveTextContent("LEGION-3TodoInstruments")
    );
    expect(screen.getByTestId("going-answer-cut")).toBeInTheDocument();
    expect(screen.getByTestId("going-answer-changed")).toBeInTheDocument();
    expect(screen.queryByTestId("going-answer-replaced")).not.toBeInTheDocument();

    // The replace frame alone: nothing of the first answer stays, and the card says it was
    // replaced.
    send(streams[0], { data: {}, event: "replace" });
    await waitFor(() => expect(screen.getByTestId("going-answer-replaced")).toBeInTheDocument());
    const replaced = screen.getByTestId("going-answer");
    expect(within(replaced).queryByTestId("going-answer-text")).not.toBeInTheDocument();
    expect(replaced.querySelectorAll("a")).toHaveLength(0);
    expect(within(replaced).queryByTestId("going-answer-cut")).not.toBeInTheDocument();
    expect(within(replaced).queryByTestId("going-answer-changed")).not.toBeInTheDocument();

    // The frames after it are the answer, from its first word.
    send(
      streams[0],
      { data: { text: "The astrolabe is kept in the tower\\." }, event: "text" },
      {
        data: { href: "/issues/LEGION-9", id: "LEGION-9", kind: "issue", title: "Instruments" },
        event: "item",
      },
      { data: { items: 1, words: 7 }, event: "end" }
    );
    await waitFor(() =>
      expect(
        within(screen.getByTestId("going-answer-item")).getByTestId("item-chip")
      ).toHaveTextContent("LEGION-9TodoInstruments")
    );
    const card = screen.getByTestId("going-answer");
    expect(card).toHaveAttribute("data-state", "ended");
    expect(within(card).getByTestId("going-answer-text").textContent).toBe(
      "The astrolabe is kept in the tower."
    );
    expect([...card.querySelectorAll("a")].map((link) => link.getAttribute("href"))).toEqual([
      "/issues/LEGION-9",
    ]);
    expect(card.textContent).not.toContain("holds no answer");
    expect(card.textContent).not.toContain("LEGION-3");
    expect(within(card).queryByTestId("going-answer-cut")).not.toBeInTheDocument();
    expect(within(card).queryByTestId("going-answer-changed")).not.toBeInTheDocument();
    expect(within(card).getByTestId("going-answer-replaced")).toHaveTextContent(
      /^Dispatch replaced the first answer\.$/u
    );
  } finally {
    bar.unmount();
  }
});
