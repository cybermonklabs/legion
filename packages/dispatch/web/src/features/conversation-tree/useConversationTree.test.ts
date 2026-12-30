import { afterEach, expect, spyOn, test } from "bun:test";

import { ApiError, api, isReadRefusal } from "../../api/client";
import type { ConversationPage } from "./conversation-wire";
import { samplePage } from "./tree-fixtures";
import { CURSOR_RESTARTS, readWholeTree, treeRetry } from "./useConversationTree";

let restore: (() => void) | undefined;

afterEach(() => {
  restore?.();
  restore = undefined;
});

function serve(answer: (cursor: string | null, read: number) => ConversationPage | ApiError) {
  const cursors: (string | null)[] = [];
  const get = spyOn(api, "get").mockImplementation((async (
    _path: string,
    _params: unknown,
    query: { cursor?: string }
  ) => {
    const cursor = query.cursor ?? null;
    cursors.push(cursor);
    const answered = answer(cursor, cursors.length);
    if (answered instanceof ApiError) throw answered;
    return answered;
  }) as never);
  restore = () => get.mockRestore();
  return cursors;
}

const [firstNode, ...laterNodes] = samplePage().nodes;
const first: ConversationPage = {
  ...samplePage(),
  cursor: "after-first",
  nodes: firstNode === undefined ? [] : [firstNode],
};
const second: ConversationPage = { ...samplePage(), cursor: null, nodes: laterNodes };
const refused = () => new ApiError(400, { code: "INVALID_QUERY" });

test("a refused cursor reads the tree again from the first page, and answers every page of the last read", async () => {
  const cursors = serve((cursor, read) => {
    if (cursor === null) return first;
    return read === 2 ? refused() : second;
  });
  const pages = await readWholeTree("CORE-1", new AbortController().signal);
  expect(cursors).toEqual([null, "after-first", null, "after-first"]);
  expect(pages.pageParams).toEqual([null, "after-first"]);
  expect(pages.pages.flatMap((page) => [...page.nodes])).toEqual([...samplePage().nodes]);
});

test("a cursor refused on every read gives up after the last restart, with an error that is no refusal of the tree", async () => {
  const cursors = serve((cursor) => (cursor === null ? first : refused()));
  const error = await readWholeTree("CORE-1", new AbortController().signal).then(
    () => undefined,
    (failure: unknown) => failure
  );
  expect(error).toMatchObject({ cause: { code: "INVALID_QUERY", status: 400 } });
  expect(isReadRefusal(error)).toBe(false);
  expect(treeRetry(0, error as Error)).toBe(false);
  expect(cursors).toHaveLength(2 * (CURSOR_RESTARTS + 1));
});

test("a refusal of the first page is answered at once", async () => {
  const cursors = serve(() => refused());
  await expect(readWholeTree("CORE-1", new AbortController().signal)).rejects.toMatchObject({
    status: 400,
  });
  expect(cursors).toEqual([null]);
});

test("a refusal of a later page for another reason than the query is answered at once, with no restart", async () => {
  const cursors = serve((cursor) =>
    cursor === null ? first : new ApiError(400, { code: "INVALID_INPUT" })
  );
  await expect(readWholeTree("CORE-1", new AbortController().signal)).rejects.toMatchObject({
    code: "INVALID_INPUT",
  });
  expect(cursors).toEqual([null, "after-first"]);
});

test("the query client does not read the tree again after a refused query, and still retries a busy server", () => {
  expect(treeRetry(0, refused())).toBe(false);
  expect(treeRetry(0, new ApiError(503, { code: "DATABASE_BUSY" }))).toBe(true);
});
