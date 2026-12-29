import { expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";

import { signedInClient } from "../../__tests__/reloaded-write";
import { api } from "../../api/client";
import {
  endPressOnLeaving,
  focusGoesWithPlace,
  takeFocusOfReplaced,
} from "../../components/focus-place";
import { enqueueBroadcast } from "../agents/broadcast-queue";
import { heldSends } from "../conversation/held-sends";
import { agentKey, request } from "../conversation/held-sends-fixture";
import { useComposerSend } from "../conversation/useComposerSend";
import { writePin } from "../issue/pin-write";
import { useIssueFieldWrite } from "../issue/useIssueFieldWrite";
import { press } from "../search/offer";
import { useKeyedWrite } from "./useKeyedWrite";
import { writesOf } from "./write-store";

const never = () => new Promise<never>(() => {});

function inApp<T>(client: QueryClient, hook: () => T): T {
  return renderHook(hook, {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  }).result.current;
}

const WAYS: Record<string, (client: QueryClient) => () => unknown> = {
  "a field of an issue": (client) => {
    const { submit } = inApp(client, () => useIssueFieldWrite("CORE-1", "due_date", null));
    return () => submit("2027-03-04");
  },
  "a hook of its own": (client) => {
    const { mutate } = inApp(client, () =>
      useKeyedWrite({ label: () => "Release", method: "POST", write: never })
    );
    return () => mutate();
  },
  "a message": (client) => () => heldSends(client).send(agentKey, request),
  "a message with a picture still to upload": (client) => {
    const sends = inApp(client, () =>
      useComposerSend(agentKey, { landed: () => undefined, refused: () => undefined })
    );
    return () => sends.send(() => request, request.draft, never);
  },
  "a new issue from the search": (client) => () => {
    press(writesOf(client), "New issue", "POST", never).catch(() => undefined);
  },
  "a pin of an issue": (client) => () => writePin(client, "CORE-1", { id: "comment-1", op: "pin" }),
  broadcast: (client) => () =>
    enqueueBroadcast(writesOf(client), {
      input: { body: "Stop the build", delivery: "aside", session_ids: ["ses-1"] },
      key: "send-1",
      picked: false,
      selected: ["ses-1"],
    }),
};

test.each(Object.keys(WAYS))(
  "%s, written with no press armed, hands the focus to an error that takes the page's place",
  async (way) => {
    const request = spyOn(api, "send").mockImplementation(never);
    const pin = spyOn(api, "putIssueState").mockImplementation(never);
    const state = spyOn(api, "getMyState").mockImplementation(never);
    const client = signedInClient();
    const main = document.createElement("main");
    const control = document.createElement("button");
    const retry = document.createElement("button");
    main.append(control);
    document.body.append(main);
    try {
      const write = WAYS[way]?.(client);
      control.focus();
      await act(async () => write?.());
      await act(() => new Promise((done) => setTimeout(done, 50)));
      const goes = focusGoesWithPlace();
      control.replaceWith(retry);
      takeFocusOfReplaced(retry, { goes });
      expect(document.activeElement).toBe(retry);
    } finally {
      cleanup();
      endPressOnLeaving();
      main.remove();
      act(() => {
        writesOf(client).clear();
        client.clear();
      });
      request.mockRestore();
      pin.mockRestore();
      state.mockRestore();
    }
  }
);
