import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClientProvider, useInfiniteQuery } from "@tanstack/react-query";
import { act, cleanup, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";

import { seedChunk } from "../../__tests__/registry-states";
import { answerAgreements } from "../../__tests__/send-answers";
import { api } from "../../api/client";
import { myAnswersQuery, whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { namesValues } from "../refs/agent-registry";
import {
  DoneActLine,
  DoneActWords,
  DoneControl,
  type DoneView,
  DoneViewContext,
  useDoneView,
} from "./DoneControls";
import { type DoneAnswer, REQUEST_CHANGES } from "./done";
import { answerEntry, answeredAsk, answersPage, replyEntry, throughToken } from "./done-fixture";
import type { AnsweredAsk } from "./list-row";

const restores: { mockRestore: () => void }[] = [];

afterEach(() => {
  cleanup();
  for (const mock of restores.splice(0)) mock.mockRestore();
});

function client(): DispatchQueryClient {
  const queryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  seedChunk(queryClient, namesValues({ sessions: ["session-agent"] }), []);
  return queryClient;
}

function handledParts(): string[] {
  const handled = document.querySelector<HTMLElement>("[data-done-handled]") as HTMLElement;
  return [...handled.children].map((part) => part.textContent ?? "");
}

function view() {
  const changed: AnsweredAsk[] = [];
  const done: DoneView = {
    changeAnswer: (answered) => changed.push(answered),
    changeEnded: () => undefined,
    changeOpened: () => undefined,
    changeOwed: () => false,
    changing: undefined,
    keepPlace: () => undefined,
  };
  return { changed, done };
}

function renderLine(answered: AnsweredAsk, done: DoneView = view().done) {
  return render(
    <QueryClientProvider client={client()}>
      <DoneViewContext value={done}>
        <DoneActWords answered={answered} />
        <DoneActLine answered={answered} />
      </DoneViewContext>
    </QueryClientProvider>
  );
}

function MarkedLine(): ReactNode {
  const answers = useInfiniteQuery(myAnswersQuery());
  const answer = answers.data?.pages[0]?.items?.[0];
  if (answer === undefined) return null;
  const answered = answeredAsk([answer]);
  return (
    <DoneViewContext value={view().done}>
      <DoneActLine answered={answered} />
    </DoneViewContext>
  );
}

test("Done is a toggle, pressed while Done shows, and one press asks for the other view", async () => {
  const user = userEvent.setup();
  const presses: string[] = [];
  const { rerender } = render(<DoneControl done={false} onPress={() => presses.push("press")} />);
  const control = screen.getByRole("button", { name: "Done" });
  expect(control).toHaveAttribute("aria-pressed", "false");
  expect(control).toHaveAttribute("data-done-control", "");
  await user.click(control);
  expect(presses).toEqual(["press"]);
  rerender(<DoneControl done onPress={() => presses.push("press")} />);
  expect(screen.getByRole("button", { name: "Done" })).toHaveAttribute("aria-pressed", "true");
});

test("Agree marks the current answer by its event id, reads the mark back, and a second press takes it off", async () => {
  const user = userEvent.setup();
  let stored = answerEntry({ event_id: 101 });
  const reads = spyOn(api, "listMyAnswers").mockImplementation(async () => answersPage([stored]));
  restores.push(reads);
  const agreements = answerAgreements().mockImplementation(async (id, body) => {
    stored = {
      ...stored,
      agreement: body.agreed
        ? { agreed_at: "2026-10-08T07:00:00Z", change: null, through_token: null }
        : null,
    };
    return {
      agreed: body.agreed === true,
      agreed_at: body.agreed ? "2026-10-08T07:00:00Z" : null,
      answer_event_id: body.answer_event_id ?? 0,
      ask_id: id,
    };
  });
  render(
    <QueryClientProvider client={client()}>
      <MarkedLine />
    </QueryClientProvider>
  );
  await screen.findByRole("button", { name: "Agree" });
  const agree = () => document.querySelector<HTMLElement>('[data-done-agree="101"]') as HTMLElement;
  expect(agree()).toHaveAttribute("aria-pressed", "false");
  expect(agree().textContent).toBe("Agree");

  await user.click(agree());
  await waitFor(() => expect(agreements).toHaveBeenCalledTimes(1));
  expect(agreements.mock.calls[0]?.slice(0, 2)).toEqual([
    "ask-1",
    { agreed: true, answer_event_id: 101 },
  ]);
  await waitFor(() => expect(agree()).toHaveAttribute("aria-pressed", "true"));
  await waitFor(() => expect(reads).toHaveBeenCalledTimes(2));
  expect(agree().textContent).toBe("✓Agreed");

  await user.click(agree());
  await waitFor(() => expect(agreements).toHaveBeenCalledTimes(2));
  expect(agreements.mock.calls[1]?.slice(0, 2)).toEqual([
    "ask-1",
    { agreed: false, answer_event_id: 101 },
  ]);
  await waitFor(() => expect(reads).toHaveBeenCalledTimes(3));
  expect(agree()).toHaveAttribute("aria-pressed", "false");
  expect(agree().textContent).toBe("Agree");
});

test("Agree holds its press on an answer missing the agreement field", async () => {
  const user = userEvent.setup();
  const agreements = answerAgreements();
  const oldAnswer = answerEntry();
  Reflect.deleteProperty(oldAnswer, "agreement");
  renderLine(answeredAsk([oldAnswer]));
  const agree = document.querySelector<HTMLElement>('[data-done-agree="101"]') as HTMLElement;
  expect(agree).toHaveAttribute("aria-disabled", "true");
  await user.click(agree);
  expect(agreements).not.toHaveBeenCalled();
});

test("a mark on a replaced answer draws no mark on the answer that replaced it", () => {
  const replaced: DoneAnswer["agreement"] = {
    agreed_at: "2026-10-08T04:00:00Z",
    change: {
      answer_event_id: 102,
      at: "2026-10-08T05:00:00Z",
      by: { id: "alice", kind: "user" },
    },
    through_token: null,
  };
  const answered = answeredAsk([
    answerEntry({ at: "2026-10-08T05:00:00Z", event_id: 102 }),
    answerEntry({ agreement: replaced, current: false, event_id: 101 }),
  ]);
  renderLine(answered);
  const agree = document.querySelector('[data-done-agree="102"]');
  expect(agree).toHaveAttribute("aria-pressed", "false");
  expect(agree?.textContent).toBe("Agree");
  expect(document.querySelector('[data-done-agree="101"]')).toBeNull();
});

test("Agree is not offered on a replaced answer", () => {
  renderLine(answeredAsk([answerEntry({ current: false })]));
  expect(document.querySelector("[data-done-agree]")).toBeNull();
  expect(screen.queryByRole("button", { name: "Agree" })).toBeNull();
});

test.each<[string, Partial<DoneAnswer>, string | undefined, boolean]>([
  ["a current answer to an answered question", {}, undefined, true],
  ["an approval", { ask_kind: "approval" }, "An approval can't be changed", true],
  ["a closed question", { ask_state: "resolved" }, "Closed, so it can't be changed", true],
  ["a question open again", { ask_state: "open" }, "Open again: answer it from the Inbox", true],
  ["an answer replaced since", { current: false }, "Changed since", false],
])("%s: Change answer or its reason, and Agree", (_case, overrides, reason, agrees) => {
  renderLine(answeredAsk([answerEntry(overrides)]));
  const line = document.querySelector<HTMLElement>("[data-done-act-line]") as HTMLElement;
  expect(line).not.toBeNull();
  const change = within(line).queryByRole("button", { name: "Change answer" });
  const unchangeable = line.querySelector("[data-done-unchangeable]");
  if (reason === undefined) {
    expect(change).toHaveAttribute("data-done-change", "ask-1");
    expect(unchangeable).toBeNull();
  } else {
    expect(change).toBeNull();
    expect(unchangeable?.textContent).toBe(reason);
  }
  expect(line.querySelector("[data-done-agree]") !== null).toBe(agrees);
});

test("Change answer hands Done the row's answered ask in one press", async () => {
  const user = userEvent.setup();
  const answered = answeredAsk([answerEntry()]);
  const { changed, done } = view();
  renderLine(answered, done);
  await user.click(screen.getByRole("button", { name: "Change answer" }));
  expect(changed).toEqual([answered]);
});

test("an ask the reader only replied on draws no act line, and reads Replied", () => {
  renderLine(answeredAsk([replyEntry()]));
  expect(document.querySelector("[data-done-act-line]")).toBeNull();
  expect(document.querySelector("[data-done-handled]")?.textContent).toBe("Replied");
});

test.each<[string, Partial<DoneAnswer>, string]>([
  ["an answer", {}, "answered through your token"],
  ["an approval", { ask_kind: "approval" }, "approved through your token"],
  [
    "a request of changes",
    {
      answer: {
        at: "2026-10-08T03:00:00Z",
        selected: [REQUEST_CHANGES],
        text: "No.",
        user: "alice",
      },
      ask_kind: "approval",
    },
    "requested changes through your token",
  ],
])(
  "%s through an approve-scoped token names the agent and the token",
  async (_case, overrides, words) => {
    renderLine(
      answeredAsk([
        answerEntry({ through_token: throughToken(["person", "approve"]), ...overrides }),
      ])
    );
    await act(async () => {});
    expect(document.querySelector("[data-done-handled]")).toHaveAttribute("data-done-token", "");
    expect(handledParts()).toEqual(["ship-bot", words]);
  }
);

test("an approve token's answer whose act names no session is named by the token", () => {
  renderLine(
    answeredAsk([answerEntry({ through_token: { scopes: ["approve"], token_name: "nightly" } })])
  );
  expect(document.querySelector("[data-done-handled]")).toHaveAttribute("data-done-token", "");
  expect(handledParts()).toEqual(["nightly", "answered through your token"]);
});

test("an answer through a token without approve reads Answered and names no agent", () => {
  renderLine(answeredAsk([answerEntry({ through_token: throughToken(["person"]) })]));
  const handled = document.querySelector("[data-done-handled]");
  expect(handled).not.toHaveAttribute("data-done-token");
  expect(handled?.textContent).toBe("Answered");
  expect(document.body.textContent).not.toContain("through your token");
});

test("Done's view keeps one value while its state holds, and its presses call the newest render's", () => {
  const state = {
    changeEnded: () => undefined,
    changeOpened: () => undefined,
    changeOwed: () => false,
  };
  const calls: string[] = [];
  const presses = (render: string) => ({
    changeAnswer: (answered: AnsweredAsk) => calls.push(`${render} change ${answered.id}`),
    keepPlace: (answered: AnsweredAsk) => calls.push(`${render} keep ${answered.id}`),
  });
  const hook = renderHook(
    ({
      changing,
      done,
      render,
    }: {
      changing: DoneView["changing"];
      done: boolean;
      render: string;
    }) => useDoneView(done, { ...state, changing }, presses(render)),
    { initialProps: { changing: undefined as DoneView["changing"], done: true, render: "first" } }
  );
  const first = hook.result.current;
  hook.rerender({ changing: undefined, done: true, render: "second" });
  expect(hook.result.current).toBe(first);
  const answered = answeredAsk([answerEntry()]);
  first?.changeAnswer(answered, document.body);
  first?.keepPlace(answered);
  expect(calls).toEqual([`second change ${answered.id}`, `second keep ${answered.id}`]);
  const changing = { askId: answered.id, open: true, press: 1, takeFocus: () => true };
  hook.rerender({ changing, done: true, render: "third" });
  expect(hook.result.current).not.toBe(first);
  expect(hook.result.current?.changing).toBe(changing);
  hook.rerender({ changing, done: false, render: "fourth" });
  expect(hook.result.current).toBeUndefined();
});
