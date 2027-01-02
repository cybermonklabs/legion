import { expect, spyOn, test } from "bun:test";
import { QueryClient } from "@tanstack/react-query";

import { onFakeClock, settle } from "../../__tests__/fake-clock";
import { keptTab, memoryFiles } from "../../__tests__/kept-sends-harness";
import { api, type WriteRequest } from "../../api/client";
import "../../writes.generated";
import { conflictWords } from "../writes/conflicts";
import { plainWrite, writeDraft } from "../writes/write-kind";
import type { Write } from "../writes/write-rows";
import { Writes } from "../writes/write-store";
import { nodeOperationsRequest } from "./conversation-wire";
import { keptLinesEntry, rowLineKey } from "./kept-lines";
import { IDS } from "./tree-fixtures";
import type { Line } from "./tree-lines";

function signedIn(): QueryClient {
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

const NODE = `dispatch://requirement/${IDS.r1}`;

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
    label: "Save the words",
    request: nodeOperationsRequest("ACME-1", [
      { node: `dispatch://check/${IDS.c1}`, op: "text", revision: "4", text: "Old words." },
    ]),
    what: "the words of a check",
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

const ROWS: Readonly<Record<string, { readonly row: string; readonly kind: Line["kind"] }>> = {
  "the undo of the words of a post": { kind: "post", row: "comment/c1" },
  "the words of a check": { kind: "check", row: `check/${IDS.c1}` },
  "the words of a post": { kind: "post", row: "comment/c1" },
  "the words of a question": { kind: "question", row: "ask/a1" },
  "the words of a requirement": { kind: "requirement", row: `requirement/${IDS.r1}` },
};

function wordsOf({ body }: WriteRequest): string {
  const sent = body as {
    readonly body?: string;
    readonly question?: string;
    readonly ops?: readonly { readonly text?: string }[];
  };
  return sent.body ?? sent.question ?? sent.ops?.[0]?.text ?? "";
}

function notSaved(writes: Writes): readonly (readonly [string | undefined, string | undefined])[] {
  return writes
    .rows()
    .map((write: Write) => [
      write.status === "refused" ? conflictWords(write.refusal) : write.status,
      writeDraft(write),
    ]);
}

for (const { label, request, what } of WRITES.filter(({ again }) => !again)) {
  for (const landed of [false, true]) {
    test(`${what} that an earlier page kept unanswered is not sent over newer words of the same row that stand in this browser: they stay, and the earlier words ${landed ? "are named nowhere, since they are the saved ones" : "are shown once as not saved, to copy, also after the next load"}`, async () => {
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
        const entry = keptLinesEntry("alice", "ACME-1");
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
          const { kind = "post", row = "" } = ROWS[what] ?? {};
          const words = wordsOf(request);
          const draft: Line = {
            after: null,
            key: rowLineKey(row),
            kind,
            parent: null,
            savedText: landed ? words : "Newer saved words.",
            text: "Words of the newer page.",
          };
          localStorage.setItem(entry, JSON.stringify([draft]));

          for (const load of ["the first load", "the next load"]) {
            const after = new Writes(signedIn(), tab.page(), memoryFiles());
            after.resume("alice");
            await settle();
            expect(send, load).toHaveBeenCalledTimes(1);
            expect(JSON.parse(localStorage.getItem(entry) ?? "[]"), load).toEqual([draft]);
            expect(notSaved(after), load).toEqual(
              landed ? [] : [["Not saved because newer words stand in the row", words]]
            );
          }
        } finally {
          hang.reject(new Error("the page ended"));
          send.mockRestore();
          localStorage.removeItem(entry);
          tab.close();
        }
      });
    });
  }
}
