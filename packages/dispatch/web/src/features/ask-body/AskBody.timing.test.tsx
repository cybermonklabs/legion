import { beforeAll, expect, spyOn, test } from "bun:test";
import {
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { spyOnTimingMarks } from "../../__tests__/first-screen-timing";

import { draftFrame, END_FRAME, holdStreams } from "../../__tests__/held-streams";
import { whoAmIQuery } from "../../api/queries";
import type { Ask, AskRewriteAnswer, TextRewrite } from "../../api/types";
import { identifyBrowserUser, startBrowserVisit } from "../../lib/browser-timings";
import * as rum from "../../lib/rum";
import { TIMING_MARK } from "../../lib/timing-contract";
import { renderCard } from "../inbox/ask-card-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { Body, bodyOf, openAsk } from "./ask-body-fixture";

// The row mounts the form's label of the question (`useQuestionLabel`), which reads the question
// through the Markdown engine, a module loaded on first use (`markdown-engine.ts`). So the engine
// is loaded before the row begins, and the row draws the label in the commit that mounts it.
beforeAll(warmMarkdownRenderer);

/** A press the browser made: React hands the handlers this native event, and the named presses
 *  time only trusted ones. */
function trustedClick(target: Element): void {
  const event = new MouseEvent("click", { bubbles: true, cancelable: true, button: 0 });
  Object.defineProperty(event, "isTrusted", { value: true });
  target.dispatchEvent(event);
}

// The issue page draws the body in its Conversation, where a press of Answer is the named press
// of the answer (`TIMING_MARK.askAnswer`): its write asks Dispatch to time it. The margin's press
// asks nothing (`margin-answer-timing.test.tsx`).
test("a trusted press of Answer in the issue page's Conversation sends the answer timed", async () => {
  const ask = openAsk({ id: "00000000-0000-4000-8000-0000000000a2" });
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOnTimingMarks();
  const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  Object.defineProperty(document, "hidden", { configurable: true, value: false });
  const originalURL = location.href;
  const main = document.createElement("main");
  main.id = "main-content";
  const conversation = document.createElement("section");
  conversation.id = "issue-conversation-panel";
  main.append(conversation);
  document.body.append(main);
  const answered: Ask = {
    ...ask,
    answer: { at: "2026-10-08T02:00:00Z", selected: ["Ship"], text: null, user: "alice" },
    state: "answered",
  };
  // The real transport, answered with a valid timing ID as Dispatch answers a timed write.
  const answerPath = `/api/v1/asks/${ask.id}/answer`;
  async function answerFetch(input: RequestInfo | URL): Promise<Response> {
    const url = new URL(input instanceof Request ? input.url : String(input), location.href);
    if (url.pathname !== answerPath) {
      throw new Error(`unexpected request ${url.pathname}`);
    }
    return Response.json(answered, {
      headers: { [DISPATCH_TIMING_ID_HEADER]: "6b8adbc8-9422-4055-9250-4d858c646d17" },
    });
  }
  answerFetch.preconnect = () => {};
  const fetchAnswer = spyOn(globalThis, "fetch").mockImplementation(answerFetch);
  const queryClient = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const issueKey = ask.issue_key;
  if (issueKey === null) throw new Error("the row's ask names no issue");
  const path = buildIssuePath({ key: issueKey, kind: "conversation" });
  history.replaceState(null, "", path);
  startBrowserVisit(path, "/issues/:key/*", "issue", issueKey);
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <Body ask={ask} />
      </QueryClientProvider>
    </MemoryRouter>,
    { container: conversation }
  );
  try {
    const body = within(bodyOf(view.container));
    const ship = await body.findByRole("radio", { name: "Ship" });
    await act(async () => trustedClick(ship));
    await act(async () => trustedClick(body.getByRole("button", { name: "Answer" })));
    const write = await waitFor(() => {
      const sent = fetchAnswer.mock.calls.find(([input]) => input === answerPath);
      if (sent === undefined) throw new Error("the answer was not sent");
      return sent[1];
    });
    expect(write?.method).toBe("POST");
    expect(new Headers(write?.headers).get(DISPATCH_TIMING_HEADER)).toBe("1");
    // The answer lands, and the body draws its record in place of the form.
    await within(view.container).findByRole("button", { name: "Change answer" });
  } finally {
    view.unmount();
    identifyBrowserUser(undefined);
    main.remove();
    history.replaceState(null, "", originalURL);
    if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
    else Object.defineProperty(document, "hidden", hidden);
    fetchAnswer.mockRestore();
    startView.mockRestore();
    reset.mockRestore();
    mark.mockRestore();
    tracking.mockRestore();
  }
});

/** The ask `ask` as its read carries a rewrite in state `state`, which ran after any press. */
function rewrittenRead(ask: Ask, state: TextRewrite["state"], question = ask.question): Ask {
  return openAsk({
    ...ask,
    question,
    rewrite: {
      at: new Date(Date.now() + 60_000).toISOString(),
      by: "person",
      original: { body: ask.question },
      state,
    },
  });
}

/** Dispatch's answer to a press of Rewrite on `ask`: the run started. */
function startedRun(ask: Ask): AskRewriteAnswer {
  return {
    ask_id: ask.id,
    rewrite: {
      at: new Date().toISOString(),
      by: "person",
      original: { body: ask.question },
      state: "rewriting",
    },
    started: true,
  };
}

/** Draws the body of `ask` with Rewrite's write `rewrite`, with the page's clock and RUM in the
 *  row's hands: `clock.now` is what `performance.now()` answers, and `marks()` the page's
 *  `dispatch.model-aid` actions so far. `press` presses Rewrite in the card's menu, or, given
 *  `instructions`, Rewrite with instructions… and Enter on them typed in its box. */
function drawRewrite(ask: Ask, rewrite: (id: string) => Promise<AskRewriteAnswer>) {
  const clock = { now: 1_000 };
  const now = spyOn(performance, "now").mockImplementation(() => clock.now);
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  const drawn = renderCard(<Body ask={ask} rewrite={rewrite} />, queryClient);
  const user = userEvent.setup();
  return {
    ...drawn,
    clock,
    marks: () =>
      mark.mock.calls
        .filter(([name]) => name === TIMING_MARK.modelAid)
        .map(([, context]) => context),
    press: async (instructions?: string) => {
      const body = bodyOf(drawn.view.container);
      await user.click(within(body).getByRole("button", { name: "More actions" }));
      const page = within(document.body);
      if (instructions === undefined) {
        await user.click(page.getByRole("menuitem", { name: "Rewrite" }));
        return;
      }
      await user.click(page.getByRole("menuitem", { name: "Rewrite with instructions…" }));
      await within(body).findByRole("textbox", { name: "Rewrite with instructions" });
      await user.keyboard(`${instructions}{Enter}`);
    },
    restore: () => {
      mark.mockRestore();
      now.mockRestore();
    },
  };
}

test("a press of Rewrite sends one model-aid action, shown, timed from the press to the render that draws the rewrite", async () => {
  const ask = openAsk();
  const card = drawRewrite(ask, () => Promise.resolve(startedRun(ask)));
  try {
    await card.press();
    await within(card.view.container).findByRole("status");
    // A read the press did not cause, drawn before it: the read still carries no rewrite.
    expect(card.marks()).toEqual([]);
    card.clock.now = 1_640;
    card.rerender(
      <Body
        ask={rewrittenRead(ask, "rewritten", "Clearer?")}
        rewrite={() => Promise.resolve(startedRun(ask))}
      />
    );
    await within(card.view.container).findByRole("button", { name: "Rewritten" });
    // A refine of the same run draws new words under the same badge: the press is measured.
    card.rerender(
      <Body
        ask={rewrittenRead(ask, "rewritten", "Clearer still?")}
        rewrite={() => Promise.resolve(startedRun(ask))}
      />
    );
    await within(card.view.container).findByText("Clearer still?");
    expect(card.marks()).toEqual([
      { aid: "rewrite", first_word_ms: 640, instructions: false, outcome: "shown", whole_ms: 640 },
    ]);
  } finally {
    card.view.unmount();
    card.restore();
  }
});

// A press of Rewrite with instructions is measured as Rewrite's are, from the send, and says so,
// so that the after window can be split by whether a press gave instructions (check c-speed).
test("a press of Rewrite with instructions sends its model-aid action marked as one with instructions", async () => {
  const ask = openAsk();
  const card = drawRewrite(ask, () => Promise.resolve(startedRun(ask)));
  try {
    await card.press("Make it shorter.");
    await within(card.view.container).findByRole("status");
    card.clock.now = 1_520;
    card.rerender(
      <Body
        ask={rewrittenRead(ask, "rewritten", "Shorter?")}
        rewrite={() => Promise.resolve(startedRun(ask))}
      />
    );
    await within(card.view.container).findByText("Shorter?");
    expect(card.marks()).toEqual([
      { aid: "rewrite", first_word_ms: 520, instructions: true, outcome: "shown", whole_ms: 520 },
    ]);
  } finally {
    card.view.unmount();
    card.restore();
  }
});

test("a press of Rewrite whose draft shows sends its first word at the draft's render and its whole answer at the rewrite's", async () => {
  const ask = openAsk();
  const streams = holdStreams();
  const card = drawRewrite(ask, () => Promise.resolve(startedRun(ask)));
  try {
    await card.press();
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    card.clock.now = 1_400;
    act(() => streams.reads[0]?.give(draftFrame({ body: "Clear" })));
    await within(card.view.container).findByText("Clear");
    expect(card.marks()).toEqual([]);
    card.clock.now = 2_100;
    card.rerender(
      <Body
        ask={rewrittenRead(ask, "rewritten", "Clearer?")}
        rewrite={() => Promise.resolve(startedRun(ask))}
      />
    );
    await within(card.view.container).findByText("Clearer?");
    expect(card.marks()).toEqual([
      {
        aid: "rewrite",
        first_word_ms: 400,
        instructions: false,
        outcome: "shown",
        whole_ms: 1_100,
      },
    ]);
  } finally {
    card.view.unmount();
    card.restore();
    streams.readStream.mockRestore();
  }
});

test("a press of Rewrite whose draft shows and then fails sends one model-aid action, failed, with no time", async () => {
  const ask = openAsk();
  const streams = holdStreams();
  const card = drawRewrite(ask, () => Promise.resolve(startedRun(ask)));
  try {
    await card.press();
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() => streams.reads[0]?.give(draftFrame({ body: "Clear" })));
    await within(card.view.container).findByText("Clear");
    card.rerender(
      <Body ask={rewrittenRead(ask, "failed")} rewrite={() => Promise.resolve(startedRun(ask))} />
    );
    await within(card.view.container).findByRole("button", { name: "Rewrite failed" });
    expect(card.marks()).toEqual([{ aid: "rewrite", instructions: false, outcome: "failed" }]);
  } finally {
    card.view.unmount();
    card.restore();
    streams.readStream.mockRestore();
  }
});

test("the press after a refused rewrite times its first word from its own run's draft, not the refused one", async () => {
  const ask = openAsk();
  const streams = holdStreams();
  const at = (minute: number) => new Date(Date.UTC(2026, 9, 8, 1, minute)).toISOString();
  const read = (minute: number, state: TextRewrite["state"], question = ask.question) =>
    openAsk({
      ...ask,
      question,
      rewrite: { at: at(minute), by: "person", original: { body: ask.question }, state },
    });
  let answer = 1;
  const rewrite = (): Promise<AskRewriteAnswer> =>
    Promise.resolve({
      ask_id: ask.id,
      rewrite: {
        at: at(answer),
        by: "person",
        original: { body: ask.question },
        state: "rewriting",
      },
      started: true,
    });
  const card = drawRewrite(ask, rewrite);
  try {
    await card.press();
    await waitFor(() => expect(streams.reads).toHaveLength(1));
    act(() => streams.reads[0]?.give(draftFrame({ body: "Clear" })));
    await within(card.view.container).findByText("Clear");
    act(() => streams.reads[0]?.give(END_FRAME));
    card.rerender(<Body ask={read(2, "failed")} rewrite={rewrite} />);
    await within(card.view.container).findByRole("button", { name: "Rewrite failed" });

    answer = 3;
    card.clock.now = 5_000;
    await card.press();
    await waitFor(() => expect(streams.reads).toHaveLength(2));
    expect(within(card.view.container).queryByText("Clear")).toBeNull();
    card.clock.now = 5_700;
    act(() => streams.reads[1]?.give(draftFrame({ body: "Plain" })));
    await within(card.view.container).findByText("Plain");
    card.clock.now = 6_200;
    card.rerender(<Body ask={read(4, "rewritten", "Plainer?")} rewrite={rewrite} />);
    await within(card.view.container).findByText("Plainer?");
    expect(card.marks()).toEqual([
      { aid: "rewrite", instructions: false, outcome: "failed" },
      {
        aid: "rewrite",
        first_word_ms: 700,
        instructions: false,
        outcome: "shown",
        whole_ms: 1_200,
      },
    ]);
  } finally {
    card.view.unmount();
    card.restore();
    streams.readStream.mockRestore();
  }
});

test("a refused press of Rewrite sends one model-aid action, failed, with no time", async () => {
  const ask = openAsk();
  const card = drawRewrite(ask, () => Promise.reject(new Error("Quota exceeded")));
  try {
    await card.press();
    await within(card.view.container).findByRole("button", { name: "Rewrite failed" });
    expect(card.marks()).toEqual([{ aid: "rewrite", instructions: false, outcome: "failed" }]);
  } finally {
    card.view.unmount();
    card.restore();
  }
});

test("a press of Rewrite whose card goes before the rewrite is drawn sends one model-aid action, abandoned", async () => {
  const ask = openAsk();
  const held = Promise.withResolvers<AskRewriteAnswer>();
  const card = drawRewrite(ask, () => held.promise);
  try {
    await card.press();
    await within(card.view.container).findByRole("status");
    card.view.unmount();
    await act(async () => {});
    expect(card.marks()).toEqual([{ aid: "rewrite", instructions: false, outcome: "abandoned" }]);
  } finally {
    card.restore();
  }
});

test("a rewrite of another ask drawn in the card after a press sends nothing for that ask, and the press ends abandoned", async () => {
  const ask = openAsk();
  const other = openAsk({ id: "ask-other", question: "Which region first?" });
  const held = Promise.withResolvers<AskRewriteAnswer>();
  const rewrite = () => held.promise;
  const card = drawRewrite(ask, rewrite);
  try {
    await card.press();
    await within(card.view.container).findByRole("status");
    card.rerender(
      <Body
        ask={rewrittenRead(other, "rewritten", "Which region moves first?")}
        rewrite={rewrite}
      />
    );
    await within(card.view.container).findByRole("button", { name: "Rewritten" });
    // The card draws the first ask again, its rewrite in place by now: that press has ended.
    card.rerender(<Body ask={rewrittenRead(ask, "rewritten", "Clearer?")} rewrite={rewrite} />);
    await within(card.view.container).findByText("Clearer?");
    expect(card.marks()).toEqual([{ aid: "rewrite", instructions: false, outcome: "abandoned" }]);
  } finally {
    card.view.unmount();
    card.restore();
  }
});
