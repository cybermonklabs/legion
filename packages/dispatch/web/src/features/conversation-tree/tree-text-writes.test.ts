import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { keptTab, memoryFiles } from "../../__tests__/kept-sends-harness";
import { api, type WriteRequest } from "../../api/client";
import "../writes/kinds";
import { plainWrite, Writes } from "../writes/write-store";
import { nodeOperationsRequest } from "./conversation-wire";

function signedIn(): QueryClient {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

const NODE = "dispatch://requirement/r1";

const WRITES: readonly {
  readonly what: string;
  readonly label: string;
  readonly request: WriteRequest;
  readonly again: boolean;
}[] = [
  {
    again: false,
    label: "Save the words",
    request: { body: { body: "Old words." }, method: "PATCH", path: "/api/v1/comments/c1" },
    what: "the words of a post",
  },
  {
    again: false,
    label: "Save the words",
    request: { body: { question: "Old words?" }, method: "PATCH", path: "/api/v2/asks/a1" },
    what: "the words of a question",
  },
  {
    again: false,
    label: "Save the words",
    request: nodeOperationsRequest("ACME-1", [
      { node: NODE, op: "text", revision: "4", text: "Old words." },
    ]),
    what: "the words of a requirement",
  },
  {
    again: false,
    label: "Undo",
    request: { body: { body: "Words before." }, method: "PATCH", path: "/api/v1/comments/c1" },
    what: "the undo of the words of a post",
  },
  {
    again: true,
    label: "Move the row",
    request: nodeOperationsRequest("ACME-1", [
      { node: NODE, op: "move", revision: "4", under: "dispatch://post/c1" },
    ]),
    what: "a move of a row",
  },
];

for (const { again, label, request, what } of WRITES) {
  test(`${what} that an earlier page of the tree kept unanswered ${again ? "goes out again" : "is not sent again, and is not kept,"} when the page loads within five minutes`, async () => {
    await onFakeClock(async () => {
      const tab = keptTab();
      const hang = Promise.withResolvers<never>();
      const send = spyOn(api, "send").mockImplementation(((
        sent: WriteRequest,
        bounds?: { readonly sent?: (request: WriteRequest) => void }
      ) => {
        bounds?.sent?.(sent);
        return hang.promise;
      }) as never);
      const before = new Writes(signedIn(), tab.page(), memoryFiles());
      try {
        void before
          .run({
            detail: null,
            issue: "ACME-1",
            kind: plainWrite,
            label,
            presentation: "indicator",
            request,
          })
          .catch(() => {});
        await settle();
        const [key = ""] = before.rows().map((write) => write.key);
        expect(tab.kept(key)).toMatchObject({ kind: "write", label });

        const after = new Writes(signedIn(), tab.page(), memoryFiles());
        after.resume("alice");
        await settle();
        expect(send).toHaveBeenCalledTimes(again ? 2 : 1);
        if (!again) expect(tab.kept(key)).toBeUndefined();
      } finally {
        hang.reject(new Error("the page ended"));
        send.mockRestore();
        tab.close();
      }
    });
  });
}
