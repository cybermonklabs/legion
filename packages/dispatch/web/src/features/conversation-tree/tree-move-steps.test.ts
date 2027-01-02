import { afterEach, expect, test } from "bun:test";
import { moveDirection, moveKeys } from "@legion/proof-editor/outliner-keys";
import { ApiError } from "../../api/client";
import { assembleTree } from "./assemble";
import type { ConversationNode, NodeOperation } from "./conversation-wire";
import { answered, KEY, READER, treeNode } from "./tree-fixtures";
import { movedLine } from "./tree-line-order";
import type { Line } from "./tree-lines";
import { type MoveWay, movePlaces } from "./tree-move-places";
import { nodeTurns } from "./tree-node-turns";
import { addressRow, placedNodes } from "./tree-placing";

const rowsOf = (nodes: readonly ConversationNode[]) =>
  nodes.map((node) => `${node.kind}/${node.id}${node.parent ? ` < ${node.parent.id}` : ""}`);

const post = (id: string, parent: ConversationNode | null = null, made = "10:00") =>
  treeNode(
    { author: [READER], id, kind: "comment", made_at: `2026-12-20T${made}:00Z`, text: id },
    parent
  );

test("addressRow reads the row a node address names, and null for the issue", () => {
  expect(addressRow(`dispatch://${KEY}/comment/c-1`)).toBe("comment/c-1");
  expect(addressRow(`dispatch://${KEY}/ask/a-1`)).toBe("ask/a-1");
  expect(addressRow("dispatch://requirement/r-1")).toBe("requirement/r-1");
  expect(addressRow(`dispatch://${KEY}`)).toBeNull();
});

test("placedNodes draws a placed row first, or right after the row it follows, under the parent it names, reusing the parent another row under it reads", () => {
  const top = post("top");
  const nodes = [top, post("a"), post("b"), post("under", top)];
  expect(
    rowsOf(placedNodes(nodes, new Map([["comment/b", { after: null, under: null }]])))
  ).toEqual(["comment/b", "comment/top", "comment/a", "comment/under < top"]);
  expect(
    rowsOf(placedNodes(nodes, new Map([["comment/top", { after: "comment/b", under: null }]])))
  ).toEqual(["comment/a", "comment/b", "comment/top", "comment/under < top"]);
  const into = placedNodes(
    nodes,
    new Map([["comment/a", { after: "comment/under", under: "comment/top" }]])
  );
  expect(rowsOf(into)).toEqual([
    "comment/top",
    "comment/b",
    "comment/under < top",
    "comment/a < top",
  ]);
  expect(into[3]?.parent).toBe(nodes[3]?.parent ?? null);
});

test("placedNodes makes the parent of a row placed under a row nothing stands under yet, and leaves the read as it is for a row or a parent it does not hold", () => {
  const nodes = [post("a"), post("b")];
  const under = placedNodes(nodes, new Map([["comment/b", { after: null, under: "comment/a" }]]));
  expect(rowsOf(under)).toEqual(["comment/b < a", "comment/a"]);
  expect(under[0]?.parent).toMatchObject({ id: "a", kind: "comment" });
  expect(placedNodes(nodes, new Map([["comment/gone", { after: null, under: null }]]))).toBe(nodes);
  expect(placedNodes(nodes, new Map([["comment/b", { after: null, under: "comment/gone" }]]))).toBe(
    nodes
  );
  expect(placedNodes(nodes, new Map([["comment/b", { after: "comment/gone", under: null }]]))).toBe(
    nodes
  );
});

const line = (key: string, after: string | null, parent: string | null = null): Line => ({
  after,
  key,
  kind: "post",
  parent,
  text: key,
});

test("movedLine moves one line: the line after it takes its old place, and it goes first of the lines after its new anchor", () => {
  const lines = [line("x", "row-1"), line("y", "x"), line("z", "row-2")];
  expect(movedLine(lines, "x", { after: "row-2", parent: null })).toEqual([
    line("y", "row-1"),
    line("x", "row-2"),
    line("z", "row-2"),
  ]);
  expect(movedLine(lines, "y", { after: null, parent: "row-1" })).toEqual([
    line("x", "row-1"),
    line("z", "row-2"),
    line("y", null, "row-1"),
  ]);
  expect(movedLine(lines, "gone", { after: null, parent: null })).toBe(lines);
});

const ground = (nodes: readonly ConversationNode[]) => ({
  issueKey: KEY,
  mayWrite: true,
  reader: READER.id,
  tree: assembleTree(nodes),
  zoom: null,
});

const placeOf = (nodes: readonly ConversationNode[], id: string, way: MoveWay) => {
  const given = ground(nodes);
  const row = given.tree.rows.get(id);
  if (row === undefined) throw new Error(`no row ${id}`);
  return movePlaces(given, row, way);
};

test("Up and Down step a row among the rows beside it, first and last stop it, and no row passes a question's answer", () => {
  const question = answered(treeNode({ author: [READER], id: "q", kind: "ask", text: "Which?" }), {
    at: "2026-12-20T11:00:00Z",
  });
  const nodes = [question, post("p1", question), post("p2", question)];
  const under = `dispatch://${KEY}/ask/q`;
  expect(placeOf(nodes, "comment/p1", "down")).toMatchObject({
    address: `dispatch://${KEY}/comment/p1`,
    back: { after: under, under },
    to: { after: `dispatch://${KEY}/comment/p2`, under },
  });
  expect(placeOf(nodes, "comment/p2", "up")).toMatchObject({ to: { after: under, under } });
  expect(typeof placeOf(nodes, "comment/p2", "down")).toBe("string");
  expect(typeof placeOf(nodes, "comment/p1", "up")).toBe("string");
});

test("under a requirement, a check steps only among its checks and another row only among the others", () => {
  const rule = treeNode({
    id: "r",
    kind: "requirement",
    revision: "4",
    state: "proposed",
    text: "R",
  });
  const check = (id: string) =>
    treeNode(
      {
        id,
        kind: "check",
        revision: "5",
        serves: ["dispatch://requirement/r"],
        state: "proposed",
        text: id,
      },
      rule
    );
  const nodes = [rule, post("p1", rule), check("c1"), post("p2", rule), check("c2")];
  expect(ground(nodes).tree.rows.get("requirement/r")?.children).toEqual([
    "check/c1",
    "check/c2",
    "comment/p1",
    "comment/p2",
  ]);
  expect(typeof placeOf(nodes, "check/c2", "down")).toBe("string");
  expect(typeof placeOf(nodes, "comment/p1", "up")).toBe("string");
  expect(placeOf(nodes, "check/c1", "down")).toMatchObject({
    to: { after: "dispatch://check/c2", under: "dispatch://requirement/r" },
  });
  expect(placeOf(nodes, "comment/p2", "up")).toMatchObject({
    to: { after: "dispatch://requirement/r", under: "dispatch://requirement/r" },
  });
});

const agent = Object.getOwnPropertyDescriptor(window.navigator, "userAgent");
afterEach(() => {
  if (agent !== undefined) Object.defineProperty(window.navigator, "userAgent", agent);
  else Reflect.deleteProperty(window.navigator, "userAgent");
});

for (const [platform, userAgent] of [
  ["a Mac", "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_0)"],
  ["Linux", "Mozilla/5.0 (X11; Linux x86_64)"],
]) {
  test(`on ${platform} the key map's move keys and the editor's moveDirection take the same presses, and never Ctrl+Shift`, () => {
    Object.defineProperty(window.navigator, "userAgent", { configurable: true, value: userAgent });
    const keys = moveKeys();
    const held = keys.up.startsWith("$mod") ? "metaKey" : "altKey";
    expect(keys.up.replace(/^[^+]+/u, "")).toBe("+Shift+ArrowUp");
    expect(keys.down.replace(/^[^+]+/u, "")).toBe("+Shift+ArrowDown");
    expect(held).toBe(platform === "a Mac" ? "metaKey" : "altKey");
    for (const key of ["ArrowUp", "ArrowDown"]) {
      for (let mask = 0; mask < 16; mask += 1) {
        const flags = {
          altKey: (mask & 1) !== 0,
          ctrlKey: (mask & 2) !== 0,
          metaKey: (mask & 4) !== 0,
          shiftKey: (mask & 8) !== 0,
        };
        const only = Object.entries(flags)
          .filter(([, on]) => on)
          .map(([name]) => name)
          .sort();
        const moves = only.join() === [held, "shiftKey"].sort().join();
        const way = moveDirection(new KeyboardEvent("keydown", { key, ...flags }));
        expect(way, `${key} with ${only.join("+") || "nothing"}`).toBe(
          moves ? (key === "ArrowUp" ? -1 : 1) : undefined
        );
      }
    }
  });
}

const op = (node: string, revision?: string): NodeOperation => ({
  node,
  op: "move",
  under: `dispatch://${KEY}`,
  ...(revision === undefined ? {} : { revision }),
});

test("nodeTurns sends each batch after the one before it ends, with the revision the answers gave its node; a failed try that is tried again keeps the next batch waiting, every try sends the same operations, and a batch that ends for good lets the next one go", async () => {
  const turns = nodeTurns();
  const sent: NodeOperation[][] = [];
  const gates: (() => void)[] = [];
  let reached = Promise.withResolvers<void>();
  const send = (ops: readonly NodeOperation[]) => {
    sent.push([...ops]);
    reached.resolve();
    reached = Promise.withResolvers<void>();
    const { promise, resolve } = Promise.withResolvers<void>();
    gates.push(resolve);
    return promise.then(() => ({
      nodes: ops.map((each) => ({
        address: each.node,
        revision: String(Number(each.revision ?? "0") + 1),
        state: "proposed" as const,
      })),
    }));
  };
  const rule = "dispatch://requirement/r";
  const first = [op(rule, "4")];
  const other = [op("dispatch://requirement/s", "9")];
  let next = reached.promise;
  const one = turns.send(first, send);
  const two = turns.send([op(rule, "4")], send);
  const three = turns.send(other, send);
  await next;
  expect(sent, "the second batch waits for the first to end").toEqual([first]);
  next = reached.promise;
  gates[0]?.();
  await one;
  await next;
  expect(sent[1]).toEqual([op(rule, "5")]);
  next = reached.promise;
  gates[1]?.();
  await two;
  await next;
  expect(sent[2]).toEqual(other);
  gates[2]?.();
  await three;

  const retried = [op(rule, "5")];
  let offline = true;
  const flaky = (ops: readonly NodeOperation[]) => {
    if (!offline) return send(ops);
    sent.push([...ops]);
    return Promise.reject(new Error("offline"));
  };
  await expect(turns.send(retried, flaky)).rejects.toThrow("offline");
  expect(sent.at(-1)).toEqual([op(rule, "6")]);
  const waiting = turns.send([op(rule, "5")], send);
  offline = false;
  next = reached.promise;
  const retry = turns.send(retried, flaky);
  await next;
  expect(sent.at(-1), "a try again sends what the first try sent").toEqual([op(rule, "6")]);
  next = reached.promise;
  gates.at(-1)?.();
  await retry;
  await next;
  expect(sent.at(-1), "the next batch went after the one tried again had landed").toEqual([
    op(rule, "7"),
  ]);
  gates.at(-1)?.();
  await waiting;

  const refused = [op(rule, "8")];
  await expect(
    turns.send(refused, () => Promise.reject(new ApiError(409, { code: "NODE_CHANGED" })))
  ).rejects.toBeInstanceOf(ApiError);
  next = reached.promise;
  const after = turns.send([op(rule, "8")], send);
  turns.ended(refused);
  await next;
  expect(sent.at(-1)).toEqual([op(rule, "8")]);
  gates.at(-1)?.();
  await after;
});
