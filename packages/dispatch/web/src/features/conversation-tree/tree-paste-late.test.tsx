import { afterEach, expect, test } from "bun:test";
import { screen, waitFor } from "@testing-library/react";
import { http } from "msw";

import { onBrowserLocks } from "../../__tests__/browser-locks";
import { answerRequests } from "../../__tests__/network";
import { issueAsksQuery } from "../../api/queries";
import { answered, KEY, READER, sampleAsks, treeNode } from "./tree-fixtures";
import { resetTreeLineStores } from "./tree-line-store";
import { readLines } from "./tree-lines";
import { openTree, rest, withServer } from "./tree-row-edit-fixtures";
import { TREE_WORDS } from "./tree-words";

const QUESTION = "Which photo comes first?";
const ANSWERED_AT = "2026-12-20T11:00:00Z";
const ASKS = sampleAsks([
  answered(treeNode({ id: "a-ask-9", kind: "ask", text: QUESTION }), {
    at: ANSWERED_AT,
    by: { id: "bob", kind: "user" },
    selected: ["Oldest"],
    text: "It was taken first.",
  }),
]).map((ask) => ({ ...ask, block_id: "q-9" }));

afterEach(() => {
  resetTreeLineStores();
  window.localStorage.clear();
});

test("the answer of a pasted answered question stands under it when the page's asks are still on their way at the paste", () =>
  onBrowserLocks(() =>
    withServer(async (server) => {
      server.nodes = [];
      const asksCome = Promise.withResolvers<void>();
      answerRequests(
        http.get("/api/v1/issues/:key/collaborators", () => Response.json([])),
        http.get("/api/v1/issues/:key/asks", async () => {
          await asksCome.promise;
          return Response.json(ASKS);
        })
      );
      const tree = await openTree(READER.id, undefined, null);
      await waitFor(() => expect(tree.view.container.querySelector("[role=tree]")).not.toBeNull());
      const field = () =>
        screen.getByRole<HTMLTextAreaElement>("textbox", { name: TREE_WORDS.fieldLabel });
      await waitFor(() => expect(document.activeElement).toBe(field()));
      expect(tree.client.getQueryData(issueAsksQuery(KEY).queryKey)).toBeUndefined();
      await tree.user.paste(
        `The log keeps each photo.\n\n:::ask{#q-9 state="answered" answered_by="bob" answered_at="${ANSWERED_AT}"}\n${QUESTION}\n:::`
      );
      await rest(50);
      asksCome.resolve();
      await waitFor(() => expect(server.nodes.map(({ text }) => text)).toContain(QUESTION));
      await waitFor(() =>
        expect(readLines(READER.id, KEY).filter(({ stored }) => stored === undefined)).toEqual([])
      );
      const question = server.nodes.find(({ text }) => text === QUESTION);
      expect(
        server.nodes.filter(({ parent }) => parent?.id === undefined).map(({ text }) => text)
      ).toEqual(["The log keeps each photo.", QUESTION]);
      expect(
        server.nodes.filter(({ parent }) => parent?.id === question?.id).map(({ text }) => text)
      ).toEqual(["Oldest\n\nIt was taken first."]);
    })
  ));
