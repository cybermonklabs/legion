import { beforeAll, expect, spyOn, test } from "bun:test";
import {
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { precedes } from "../../__tests__/document-order";
import { pickNamed } from "../../__tests__/list-picks";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerAskHandOns, answerIssueComments } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { Ask } from "../../api/types";
import { type PageWords, PageWordsProvider } from "../../components/tooltips";
import { identifyBrowserUser, startBrowserVisit } from "../../lib/browser-timings";
import * as rum from "../../lib/rum";
import type { AgentNames } from "../conversation/CachedAuthor";
import { answeredAsk, renderCard } from "../inbox/ask-card-fixture";
import { useAskAnswerForm } from "../inbox/useAskAnswerForm";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { AskBody } from "./AskBody";
import { type AskTextRenderer, markdownText } from "./ask-text";

// The ask body (dispatch://INFRA-5702/spec#b-r-ask-body, #b-r-ask-reads) drawn on its own, as a
// caller with no card around it draws it: with the form `useAskAnswerForm` answers, which reads no
// thread here (`readThread: false`). A write of the form goes out through the client, so a case
// that sends one it does not answer itself fails by the network report (`__tests__/network.ts`).

// Every row mounts the form's label of the question (`useQuestionLabel`), which reads the question
// through the Markdown engine, a module loaded on first use (`markdown-engine.ts`), and the rows
// run in random order. A row that mounts before the engine has loaded gets the label when the load
// ends. Where that is between two of the row's waits, React reports the update outside `act`, as
// "the ask body sends no request" did in its last tick. So the engine is loaded before the rows
// begin, and each row draws the label in the commit that mounts it.
beforeAll(warmMarkdownRenderer);

/** A read the body has no business making: it fails, so a case that makes one fails. */
const refuse = (): Promise<never> => Promise.reject(new Error("the ask body sent a request"));

/** The asker: a person, whose name every surface draws as it is, from no read. */
const ASKER = { id: "carol", kind: "user" } as const;

/** An open question asked by `ASKER`, which waits on the reader. */
function openAsk(overrides: Partial<Ask> = {}): Ask {
  return answeredAsk({ answer: null, author: ASKER, state: "open", ...overrides });
}

/** An open approval request for version 12 of `spec.md`, after an approval of version 11. */
function approvalAsk(): Ask {
  return openAsk({
    approval: {
      approved: { at: "2026-10-05T14:30:00Z", by: { id: "alice", kind: "user" }, version: 11 },
      artifact_id: "artifact-1",
      documents: null,
      name: "spec.md",
      requested_version: 12,
      version: 12,
    },
    approval_artifact: { name: "spec.md", primary: true, project: "CORE", slug: "spec-md" },
    kind: "approval",
    options: [{ label: "Approve" }, { label: "Request changes" }],
    question: "Approve spec.md (version 12)?",
  });
}

/** A renderer that draws each text as it is, as a caller that hands its own renderer does. */
const plainText: AskTextRenderer = (text) => <p>{text.markdown}</p>;

function Body({
  agentNames = "live",
  ask,
  frame = "card",
  renderText = markdownText,
  urgencyWord = false,
}: {
  agentNames?: AgentNames;
  ask: Ask;
  frame?: "block" | "card";
  renderText?: AskTextRenderer;
  urgencyWord?: boolean;
}): ReactNode {
  const form = useAskAnswerForm({
    ask,
    getAskThread: refuse,
    readThread: false,
  });
  return (
    <AskBody
      agentNames={agentNames}
      ask={ask}
      documentLink
      form={form}
      frame={frame}
      renderText={renderText}
      urgencyWord={urgencyWord}
    />
  );
}

/** Draws `node` with the reader signed in as `alice`, a fact the shell's cache already holds, so
 *  nothing is read for it. */
function draw(node: ReactNode) {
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
  const { view } = renderCard(node, queryClient);
  return view;
}

/** The ask body's root, the one element its mark names. */
function bodyOf(container: HTMLElement): HTMLElement {
  const bodies = container.querySelectorAll<HTMLElement>("[data-ask-body]");
  expect(bodies).toHaveLength(1);
  const body = bodies[0];
  if (body === undefined) throw new Error("no ask body was drawn");
  return body;
}

/** Each table of the issue page's list, its words being their keys: a surface with no tooltips,
 *  for the body to be drawn on, which the body reads no word of. */
function wordsByKey<Table>(): Table {
  return new Proxy({}, { get: (_table, key) => String(key) }) as Table;
}

const NO_TOOLTIPS: PageWords = {
  ANSWER_LINES: wordsByKey(),
  AUTHOR_KIND_WORDS: wordsByKey(),
  CONTROL_LABELS: wordsByKey(),
  PROPERTY_LABELS: wordsByKey(),
  STATE_LINES: wordsByKey(),
  authorText: { "data-author-text": "" },
  pageChrome: { "data-page-chrome": "" },
};

test("the question is drawn whole, with its picture", async () => {
  const view = draw(
    <Body
      ask={openAsk({
        question:
          "Which release path?\n\nThe map shows both.\n\n![Rollout map](dispatch://CORE-1/artifact/rollout-png@v1)",
      })}
    />
  );
  try {
    const body = within(bodyOf(view.container));
    expect(await body.findByText("Which release path?")).toBeTruthy();
    expect(body.getByText("The map shows both.")).toBeTruthy();
    expect(await body.findByRole("img", { name: "Rollout map" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("each option keeps its description, its role and the option mark", async () => {
  const single = draw(
    <Body
      ask={openAsk({ options: [{ description: "Release it", label: "Ship" }, { label: "Hold" }] })}
    />
  );
  try {
    const body = within(bodyOf(single.container));
    const ship = await body.findByRole("radio", { name: "Ship Release it" });
    expect(ship).toHaveAttribute("data-ask-option", "");
    expect(await body.findByRole("radio", { name: "Hold" })).toHaveAttribute("data-ask-option", "");
  } finally {
    single.unmount();
  }
  const multiple = draw(<Body ask={openAsk({ multiple: true })} />);
  try {
    const body = within(bodyOf(multiple.container));
    expect(await body.findByRole("checkbox", { name: "Ship" })).toHaveAttribute(
      "data-ask-option",
      ""
    );
  } finally {
    multiple.unmount();
  }
});

test("Other keeps its role, and carries no option mark and no description", async () => {
  const view = draw(<Body ask={openAsk()} />);
  try {
    const root = bodyOf(view.container);
    const other = await within(root).findByRole("radio", { name: "Other" });
    expect(other).not.toHaveAttribute("data-ask-option");
    expect(root.querySelectorAll("[data-ask-option]")).toHaveLength(2);
  } finally {
    view.unmount();
  }
});

test("the answer box stands in place under the options with Answer, and Save answer beside Cancel while an answer changes", async () => {
  const user = userEvent.setup();
  const open = draw(<Body ask={openAsk()} />);
  try {
    const body = within(bodyOf(open.container));
    const hold = await body.findByRole("radio", { name: "Hold" });
    const box = body.getByRole("textbox", { name: "Your answer" });
    expect(box).toHaveAttribute("data-ask-answer", "");
    const answer = body.getByRole("button", { name: "Answer" });
    expect(precedes(hold, box)).toBe(true);
    expect(precedes(box, answer)).toBe(true);
    expect(body.queryByRole("button", { name: "Add a note or answer in your own words" })).toBe(
      null
    );
  } finally {
    open.unmount();
  }

  const mine = draw(<Body ask={answeredAsk({ author: ASKER })} />);
  try {
    const body = within(bodyOf(mine.container));
    await user.click(await body.findByRole("button", { name: "Change answer" }));
    const box = within(bodyOf(mine.container)).getByRole("textbox", { name: "Your answer" });
    expect((box as HTMLTextAreaElement).value).toBe("First note");
    const save = within(bodyOf(mine.container)).getByRole("button", { name: "Save answer" });
    const cancel = within(bodyOf(mine.container)).getByRole("button", { name: "Cancel" });
    expect(save.parentElement).toBe(cancel.parentElement);
    expect(precedes(save, cancel)).toBe(true);
  } finally {
    mine.unmount();
  }
});

test("Ask back stands beside Answer, and a question-shaped answer offers Ask back instead and Answer with it anyway", async () => {
  const user = userEvent.setup();
  const view = draw(<Body ask={openAsk()} />);
  try {
    const body = within(bodyOf(view.container));
    // With nothing to send, Ask back and Answer each refuse with their reason and are not
    // disabled: a press keeps the focus and sends nothing.
    const askBack = await body.findByRole("button", { name: "Ask back" });
    const answer = body.getByRole("button", { name: "Answer" });
    for (const [send, reason] of [
      [askBack, "Write something first."],
      [answer, "Pick an option or write an answer."],
    ] as const) {
      expect(send).toBeEnabled();
      expect(send).toHaveAttribute("aria-disabled", "true");
      expect(send).toHaveAccessibleDescription(reason);
      await user.click(send);
      expect(send).toHaveFocus();
    }
    expect(body.queryByText(/^(Sending…|Answering…|Could not send)/)).toBe(null);
    await user.click(body.getByRole("textbox", { name: "Your answer" }));
    await user.paste("Can we wait for the freeze?");
    expect(body.getByRole("button", { name: "Ask back" })).toBeEnabled();
    expect(body.getByRole("button", { name: "Ask back" })).not.toHaveAttribute("aria-disabled");
    await user.click(body.getByRole("button", { name: "Answer" }));
    const choice = await body.findByRole("group", { name: "Your answer reads as a question" });
    expect(within(choice).getByRole("button", { name: "Ask back instead" })).toBeTruthy();
    expect(within(choice).getByRole("button", { name: "Answer with it anyway" })).toBeTruthy();
  } finally {
    view.unmount();
  }
});

test("an approval request draws its mark, its document, Approve and Request changes, and the approval it follows with Show diff", async () => {
  const view = draw(<Body ask={approvalAsk()} />);
  try {
    const body = within(bodyOf(view.container));
    expect(body.getByText("Approval requested")).toBeTruthy();
    expect(body.getByRole("link", { name: /spec\.md/ })).toBeTruthy();
    expect(await body.findByRole("radio", { name: "Approve" })).toBeTruthy();
    expect(await body.findByRole("radio", { name: "Request changes" })).toBeTruthy();
    expect(body.queryByRole("radio", { name: "Other" })).toBe(null);
    const line = body.getByText(/^Approved at version 11 on/);
    expect(line.textContent).toBe("Approved at version 11 on 2026-10-05 by alice");
    expect(body.getByRole("button", { name: "Show diff" })).toBeTruthy();
    // An approval request is answered with Approve or Request changes, and has no Decline.
    expect(body.queryByRole("button", { name: "Decline to answer" })).toBe(null);
  } finally {
    view.unmount();
  }
});

test("an anchored ask draws its quote and its document, and a block ask its Open in document link", async () => {
  const anchored = draw(
    <Body
      ask={{
        ...openAsk({
          anchor: {
            artifact_id: "artifact-design",
            block_id: "section-1",
            mark_id: "mark-1",
            orphaned: false,
            quote: "The chosen passage.",
            version: 1,
          },
        }),
        anchor_artifact: {
          name: "Design notes",
          primary: false,
          project: "CORE",
          slug: "design-notes",
        },
      }}
    />
  );
  try {
    const body = within(bodyOf(anchored.container));
    expect(body.getByRole("link", { name: "Design notes" })).toHaveAttribute(
      "href",
      "/issues/CORE-1/artifacts/design-notes#b-section-1"
    );
    expect(body.getByText("The chosen passage.")).toBeTruthy();
  } finally {
    anchored.unmount();
  }
  const block = draw(
    <Body
      ask={openAsk({
        block_artifact: { id: "artifact-design", primary: false, slug: "design-notes" },
        block_id: "decision-1",
      })}
    />
  );
  try {
    expect(
      within(bodyOf(block.container)).getByRole("link", { name: "Open in document" })
    ).toHaveAttribute("href", "/issues/CORE-1/artifacts/design-notes#b-decision-1");
  } finally {
    block.unmount();
  }
});

test("an open question says whom it waits on, and draws Hand on and Decline", async () => {
  const mine = draw(<Body ask={openAsk()} />);
  try {
    const body = within(bodyOf(mine.container));
    expect((await body.findByTestId("turn-ask-1")).textContent).toBe("Waiting on you");
    expect(body.getByRole("button", { name: pickNamed("Hand this question to") })).toBeTruthy();
    expect(body.getByRole("button", { name: "Decline to answer" })).toBeTruthy();
  } finally {
    mine.unmount();
  }
  const theirs = draw(<Body ask={openAsk({ waiting_on: "agent" })} />);
  try {
    const body = within(bodyOf(theirs.container));
    expect((await body.findByTestId("turn-ask-1")).textContent).toBe("Waiting on carol");
  } finally {
    theirs.unmount();
  }
});

// R6 of INFRA-3135, a reader keeps what they can do on main (the red team's check (a) of
// 2026-11-27 19:0xZ): main's hand-on was a native select, whose open list headed the people with
// `<option disabled value="">Nobody</option>`, the option it held where the server names nobody.
// The shared list keeps that row: first, held, marked picked where the ask names nobody, and taken
// by no press.
test("the hand-on list heads its people with Nobody, picked where the ask names nobody and taken by no press", async () => {
  const user = userEvent.setup();
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  const handAskTo = answerAskHandOns().mockImplementation(refuse);
  const view = draw(<Body ask={openAsk()} />);
  // The list is portalled to the body, outside the card's own container.
  const page = within(document.body);
  try {
    await user.click(
      within(bodyOf(view.container)).getByRole("button", {
        name: pickNamed("Hand this question to"),
      })
    );
    const list = await page.findByRole("listbox", { name: "Hand this question to options" });
    await within(list).findByRole("option", { name: "bob" });
    const nobody = within(list).getByRole("option", { name: "Nobody" });
    expect(within(list).getAllByRole("option")[0]).toBe(nobody);
    expect(nobody).toHaveAttribute("aria-disabled", "true");
    expect(nobody).toHaveAttribute("aria-selected", "true");
    await user.click(nobody);
    expect(page.getByRole("listbox", { name: "Hand this question to options" })).toBe(list);
    expect(handAskTo).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    handAskTo.mockRestore();
    listUsers.mockRestore();
  }
});

test("a settled ask draws its record, with its badge, inside the element its test id names", async () => {
  const declined = draw(
    <Body
      ask={openAsk({
        resolution: {
          actor: { id: "alice", kind: "user" },
          at: "2026-10-08T03:00:00Z",
          kind: "declined",
          reason: "Not mine to answer.",
        },
        state: "resolved",
      })}
    />
  );
  try {
    const record = within(declined.container).getByTestId("ask-ask-1");
    expect(record.querySelector("[data-ask-body]")).not.toBe(null);
    expect(within(record).getByTestId("ask-resolution-badge").textContent).toBe("Declined");
    expect(within(record).queryByRole("textbox")).toBe(null);
  } finally {
    declined.unmount();
  }
  const answered = draw(<Body ask={answeredAsk({ author: ASKER })} />);
  try {
    const record = within(answered.container).getByTestId("ask-ask-1");
    expect(record.querySelector("[data-ask-body]")).not.toBe(null);
    expect(record.textContent).toContain("Answered by");
    expect(within(record).getByRole("button", { name: "Change answer" })).toBeTruthy();
  } finally {
    answered.unmount();
  }
});

test("the first line draws the kind, the author and the time on a line of its own above the question", async () => {
  const card = draw(<Body ask={approvalAsk()} />);
  try {
    const body = bodyOf(card.container);
    const words = await within(body).findByText("Approve spec.md (version 12)?");
    const kind = within(body).getByText("question", { exact: true });
    // The line's end holds what leads it and who asked in a part of their own, beside the label
    // and the copy control (`CardAskHeader`), so it is found by its own mark.
    const end = kind.closest<HTMLElement>("[data-ask-card-end]");
    if (end === null) throw new Error("the kind stands in no line");
    // The line's end and the words share one row, the end first, and the end holds none of the
    // words: they have a line of their own under it.
    expect(end.parentElement?.contains(words)).toBe(true);
    expect(end.contains(words)).toBe(false);
    expect(precedes(end, words)).toBe(true);
    // On the line: the approval's mark beside the kind, then who asked, then when.
    const mark = within(end).getByText("Approval requested");
    const author = within(end).getByText("carol");
    const time = end.querySelector("time");
    if (time === null) throw new Error("the first line draws no time");
    expect(precedes(mark, kind)).toBe(true);
    expect(precedes(kind, author)).toBe(true);
    expect(precedes(author, time)).toBe(true);
    // The first time the body draws is the first line's.
    expect(body.querySelector("time")).toBe(time);
    expect(body.querySelector("[data-ask-bullet]")).not.toBe(null);
  } finally {
    card.unmount();
  }

  // In a document's ask block the block draws the question and the kind; the line keeps who
  // asked and when.
  const block = draw(<Body ask={openAsk()} frame="block" />);
  try {
    const body = within(bodyOf(block.container));
    await body.findByRole("radio", { name: "Ship" });
    expect(body.queryByText("Which release path?")).toBe(null);
    expect(body.queryByText("question", { exact: true })).toBe(null);
    expect(body.getByText("carol")).toBeTruthy();
    expect(bodyOf(block.container).querySelector("time")).not.toBe(null);
    expect(bodyOf(block.container).querySelector("[data-ask-bullet]")).toBe(null);
  } finally {
    block.unmount();
  }
});

test("inside NoTooltips no time carries a title", async () => {
  const outside = draw(<Body ask={approvalAsk()} />);
  try {
    const body = bodyOf(outside.container);
    await within(body).findByRole("radio", { name: "Approve" });
    const times = [...body.querySelectorAll("time")];
    // The first line's time, and the earlier approval's.
    expect(times).toHaveLength(2);
    for (const time of times) expect(time.hasAttribute("title")).toBe(true);
  } finally {
    outside.unmount();
  }
  const inside = draw(
    <PageWordsProvider words={NO_TOOLTIPS}>
      <Body ask={approvalAsk()} />
    </PageWordsProvider>
  );
  try {
    const body = bodyOf(inside.container);
    await within(body).findByRole("radio", { name: "Approve" });
    const times = [...body.querySelectorAll("time")];
    expect(times).toHaveLength(2);
    for (const time of times) expect(time.hasAttribute("title")).toBe(false);
  } finally {
    inside.unmount();
  }
});

test("the ask body sends no request", async () => {
  // A client that fails any call: every request the page makes goes through `fetch`.
  const request = spyOn(globalThis, "fetch").mockRejectedValue(
    new Error("the ask body sent a request")
  );
  const view = draw(
    <Body agentNames="cache" ask={approvalAsk()} renderText={plainText} urgencyWord />
  );
  try {
    const body = within(bodyOf(view.container));
    expect(await body.findByRole("radio", { name: "Approve" })).toBeTruthy();
    expect(body.getByRole("textbox", { name: "Reason" })).toBeTruthy();
    expect(body.getByRole("button", { name: pickNamed("Hand this question to") })).toBeTruthy();
    // Every read the body could start has had its chance to.
    await waitFor(() => expect(body.getByText(/^Approved at version 11/)).toBeTruthy());
    const tick = Promise.withResolvers<void>();
    setTimeout(tick.resolve, 0);
    await tick.promise;
    expect(request).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    request.mockRestore();
  }
});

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
  const mark = spyOn(rum, "rumMark").mockImplementation(() => {});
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

test("the urgency word stands beside the kind where the caller sets it, and nowhere else", async () => {
  const set = draw(<Body ask={openAsk({ urgency: "high" })} urgencyWord />);
  try {
    const body = bodyOf(set.container);
    const kind = await within(body).findByText("question", { exact: true });
    const high = within(body).getByText("High", { exact: true });
    // The urgency word, then the mark between them, then the kind: side by side on one line.
    expect(high.parentElement).toBe(kind.parentElement);
    expect(high.nextElementSibling?.nextElementSibling).toBe(kind);
  } finally {
    set.unmount();
  }
  const unset = draw(<Body ask={openAsk({ urgency: "high" })} />);
  try {
    const body = bodyOf(unset.container);
    await within(body).findByText("question", { exact: true });
    expect(within(body).queryByText("High", { exact: true })).toBe(null);
  } finally {
    unset.unmount();
  }
  // An ask of urgency med or low carries no word, wherever it is set.
  const med = draw(<Body ask={openAsk({ urgency: "med" })} urgencyWord />);
  try {
    const body = bodyOf(med.container);
    await within(body).findByText("question", { exact: true });
    expect(within(body).queryByText("Medium", { exact: true })).toBe(null);
  } finally {
    med.unmount();
  }
});

/** `client` with what its cache holds kept fresh, as `draw`'s is, so the body reads nothing. */
function heldReads(client: QueryClient): QueryClient {
  client.setDefaultOptions({
    mutations: { retry: false },
    queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
  });
  return client;
}

// A Retry pressed on the body's own kept question back is a press in the page: where Dispatch
// refuses it, the body keeps its note of the question back, which says Dispatch's refusal as the
// one alert, inside the body, while Pending changes still names the write with no alert of its own
// (b-c-refused-retry).
test("a kept question back's refused own Retry is the body's one alert, in Dispatch's words, and no alert of Pending changes", async () => {
  const ask = openAsk();
  const posted = answerIssueComments().mockImplementation(() => new Promise<never>(() => {}));
  // Page 1: Ask back goes out, and Dispatch never answers it.
  const before = heldReads(signedInClient());
  const first = renderCard(<Body ask={ask} />, before);
  let key = "";
  let kept: Record<string, unknown> = {};
  try {
    const user = userEvent.setup();
    const body = within(bodyOf(first.view.container));
    await user.click(await body.findByRole("textbox", { name: "Your answer" }));
    await user.paste("Ship what, exactly?");
    await user.click(body.getByRole("button", { name: "Ask back" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(1));
    key = posted.mock.calls[0]?.[2].key ?? "";
    kept = keptWriteOf(key);
    expect(kept.subject).toBe(`clarification:${ask.id}`);
  } finally {
    first.view.unmount();
    writesOf(before).clear();
  }

  // Page 2, after the reload: the body beside Pending changes.
  const { client, writes } = reloadWith(key, kept);
  const second = renderCard(
    <>
      <PendingWritesIndicator />
      <Body ask={ask} />
    </>,
    heldReads(client)
  );
  try {
    const body = bodyOf(second.view.container);
    const note = await within(body).findByText(/^Dispatch has not confirmed your clarification:/);
    expect(screen.queryByRole("alert")).toBeNull();
    const refused = Promise.withResolvers<never>();
    posted.mockImplementation(() => refused.promise);
    await userEvent
      .setup()
      .click(within(note.parentElement as HTMLElement).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(posted).toHaveBeenCalledTimes(2));
    const words = "the comment cannot be posted";
    await act(async () => {
      refused.reject(new ApiError(422, { code: "COMMENT_INVALID", error: words }));
    });
    await waitFor(() => expect(screen.getAllByRole("alert")).toHaveLength(1));
    const alert = screen.getByRole("alert");
    expect(alert.textContent).toContain(words);
    expect(bodyOf(second.view.container)).toContainElement(alert);
    const corner = screen.getByTestId("pending-writes");
    expect(corner).not.toContainElement(alert);
    expect(within(corner).getAllByRole("listitem")).toHaveLength(1);
    expect(
      within(corner).getByText(/^Not saved: Question back on .* — the comment cannot be posted$/)
    ).toBeInTheDocument();
    expect(within(corner).queryByRole("alert")).toBeNull();
  } finally {
    second.view.unmount();
    writes.clear();
  }
});
