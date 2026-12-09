import { beforeAll, expect, spyOn, test } from "bun:test";
import {
  DISPATCH_TIMING_HEADER,
  DISPATCH_TIMING_ID_HEADER,
} from "@legion/contracts/dispatch-api-limits";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { whoAmIQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { Ask } from "../../api/types";
import { identifyBrowserUser, startBrowserVisit } from "../../lib/browser-timings";
import * as rum from "../../lib/rum";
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
  const queryClient = new DispatchQueryClient({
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
