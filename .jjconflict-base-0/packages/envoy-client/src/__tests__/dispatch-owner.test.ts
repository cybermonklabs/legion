import { expect, test } from "bun:test";

import { dispatchRefFromUrl } from "../dispatch-execute";
import { type ParsedDispatchRef, parseDispatchRef } from "../dispatch-owner";

test("a block of an issue's spec names the block, decoded, and the document it is in", () => {
  expect(parseDispatchRef("dispatch://CORE-1/spec#b-d%C3%A9cision%3A1")).toEqual({
    owner: { kind: "issue", issue: "CORE-1" },
    kind: "block",
    id: "spec",
    block: "décision:1",
    holder: "dispatch://CORE-1/spec",
  });
});

// If this test fails because it is brittle, delete it.
test("a block of an issue's document and of a project's document", () => {
  expect(parseDispatchRef("dispatch://CORE-1/artifact/notes-md#b-ship%5Fit")).toEqual({
    owner: { kind: "issue", issue: "CORE-1" },
    kind: "block",
    id: "notes-md",
    block: "ship_it",
    holder: "dispatch://CORE-1/artifact/notes-md",
  });
  expect(parseDispatchRef("dispatch://CORE/artifact/handbook-md#b-x")).toEqual({
    owner: { kind: "project", project: "CORE" },
    kind: "block",
    id: "handbook-md",
    artifact: "handbook-md",
    block: "x",
    holder: "dispatch://CORE/artifact/handbook-md",
  });
});

test("a block pinned to a version of its document carries the pin; an encoded @ is the id's", () => {
  expect(parseDispatchRef("dispatch://CORE-1/spec#b-ship-it@v2")).toEqual({
    owner: { kind: "issue", issue: "CORE-1" },
    kind: "block",
    id: "spec",
    block: "ship-it",
    holder: "dispatch://CORE-1/spec",
    pin: "2",
  });
  expect(parseDispatchRef("dispatch://CORE/artifact/handbook-md#b-d%C3%A9cision%3A1@v12")).toEqual({
    owner: { kind: "project", project: "CORE" },
    kind: "block",
    id: "handbook-md",
    artifact: "handbook-md",
    block: "décision:1",
    holder: "dispatch://CORE/artifact/handbook-md",
    pin: "12",
  });
  expect(parseDispatchRef("dispatch://CORE-1/spec#b-it%40v2")).toEqual({
    owner: { kind: "issue", issue: "CORE-1" },
    kind: "block",
    id: "spec",
    block: "it@v2",
    holder: "dispatch://CORE-1/spec",
  });
});

test.each([
  "dispatch://CORE-1/spec#b-",
  "dispatch://CORE-1/spec#b-%ZZ",
  "dispatch://CORE-1/spec#b-%00",
  "dispatch://CORE-1/spec#b-@v2",
  "dispatch://CORE-1/spec#b-ship-it@v",
  "dispatch://CORE-1/spec#b-ship-it@v0",
  "dispatch://CORE-1/spec#b-ship-it@v01",
  "dispatch://CORE-1/spec#b-ship-it@vx",
  "dispatch://CORE-1/spec#b-a@b",
  "dispatch://CORE-1/spec#b-ship-it@v2@v3",
  "dispatch://CORE-1/spec#b-ship-it@v9223372036854775808",
  "dispatch://CORE-1/artifact/spec@v2#b-x",
  "dispatch://CORE/artifact/handbook-md@v2#b-x",
  "dispatch://CORE-1#b-x",
  "dispatch://CORE-1/log#b-x",
  "dispatch://CORE/artifact/handbook-md/message/33333333-3333-4333-8333-333333333333#b-x",
  "dispatch://CORE-1/message/33333333-3333-4333-8333-333333333333#b-b2@v1",
  "dispatch://CORE/artifact/handbook-md@v3/comment/88888888-8888-4888-8888-888888888888#b-b2",
  "dispatch://CORE/artifact/handbook-md@v3/ask/22222222-2222-4222-8222-222222222222#b-b3",
])("%s names nothing", (ref) => {
  expect(parseDispatchRef(ref)).toBeNull();
});

test.each([
  ["dispatch://CORE-1/log", "log", "log"],
  ["dispatch://CORE-1/activity", "log", "activity"],
  ["dispatch://CORE-1/children", "children", "children"],
  ["dispatch://CORE-1/comments", "comments", "comments"],
] as const)("%s names the issue's %s", (ref, kind, id) => {
  expect(parseDispatchRef(ref)).toEqual({ owner: { kind: "issue", issue: "CORE-1" }, kind, id });
});

test.each([
  ["dispatch://CORE-1/verification", { kind: "tab", id: "verification" }],
  ["dispatch://CORE-1/plan", { kind: "tab", id: "plan" }],
  ["dispatch://CORE-1/artifact/notes-md", { kind: "artifact", id: "notes-md" }],
  ["dispatch://CORE-1/artifact/notes-md@v2", { kind: "artifact", id: "notes-md", version: 2 }],
  ["dispatch://CORE-1/ask/a1", { kind: "ask", id: "a1" }],
  ["dispatch://CORE-1/comment/c1", { kind: "comment", id: "c1" }],
  ["dispatch://CORE-1/message/m1", { kind: "message", id: "m1" }],
] as const)("%s names its own part of the issue", (ref, part) => {
  expect(parseDispatchRef(ref)).toEqual({ owner: { kind: "issue", issue: "CORE-1" }, ...part });
});

// If this test fails because it is brittle, delete it.
test("a block of a comment or a message names the block and the item it is in", () => {
  const comment = "11111111-1111-4111-8111-111111111111";
  const message = "33333333-3333-4333-8333-333333333333";
  const commentBlock: ParsedDispatchRef = {
    owner: { kind: "issue", issue: "CORE-1" },
    kind: "block",
    id: comment,
    block: "b2",
    holder: `dispatch://CORE-1/comment/${comment}`,
    item: { kind: "comment", id: comment },
  };
  expect(parseDispatchRef(`dispatch://CORE-1/comment/${comment}#b-b2`)).toEqual(commentBlock);
  expect(parseDispatchRef(`dispatch://CORE-1/comment/${comment}#b-b2@v1`)).toEqual({
    ...commentBlock,
    pin: "1",
  });
  expect(parseDispatchRef(`dispatch://CORE-1/message/${message}#b-b2`)).toEqual({
    owner: { kind: "issue", issue: "CORE-1" },
    kind: "block",
    id: message,
    block: "b2",
    holder: `dispatch://CORE-1/message/${message}`,
    item: { kind: "message", id: message },
  });
  const projectBlock: ParsedDispatchRef = {
    owner: { kind: "project", project: "CORE" },
    kind: "block",
    id: comment,
    artifact: "handbook-md",
    block: "b2",
    holder: `dispatch://CORE/artifact/handbook-md/comment/${comment}`,
    item: { kind: "comment", id: comment },
  };
  const projectReference = `dispatch://CORE/artifact/handbook-md/comment/${comment}#b-b2`;
  expect(parseDispatchRef(projectReference)).toEqual(projectBlock);
  expect(parseDispatchRef(`${projectReference}@v3`)).toEqual({ ...projectBlock, pin: "3" });
  const server = "http://dispatch.test";
  expect(dispatchRefFromUrl(`${server}/issues/CORE-1/comments/${comment}#b-b2`, server)).toBe(
    `dispatch://CORE-1/comment/${comment}#b-b2`
  );
  expect(dispatchRefFromUrl(`${server}/issues/CORE-1/messages/${message}#b-b2`, server)).toBe(
    `dispatch://CORE-1/message/${message}#b-b2`
  );
});

// If this test fails because it is brittle, delete it.
test("a part of an ask names the part and the ask it is in", () => {
  const ask = "22222222-2222-4222-8222-222222222222";
  const askBlock: ParsedDispatchRef = {
    owner: { kind: "issue", issue: "CORE-1" },
    kind: "block",
    id: ask,
    block: "b3",
    holder: `dispatch://CORE-1/ask/${ask}`,
    item: { kind: "ask", id: ask },
  };
  expect(parseDispatchRef(`dispatch://CORE-1/ask/${ask}#b-b3`)).toEqual(askBlock);
  expect(parseDispatchRef(`dispatch://CORE-1/ask/${ask}#b-b3@v2`)).toEqual({
    ...askBlock,
    pin: "2",
  });
  expect(parseDispatchRef(`dispatch://CORE/artifact/handbook-md/ask/${ask}#b-b3`)).toEqual({
    owner: { kind: "project", project: "CORE" },
    kind: "block",
    id: ask,
    artifact: "handbook-md",
    block: "b3",
    holder: `dispatch://CORE/artifact/handbook-md/ask/${ask}`,
    item: { kind: "ask", id: ask },
  });
  const server = "http://dispatch.test";
  expect(dispatchRefFromUrl(`${server}/issues/CORE-1/asks/${ask}#b-b3`, server)).toBe(
    `dispatch://CORE-1/ask/${ask}#b-b3`
  );
});

test("a document's name can hold # before the block it names", () => {
  const comment = "11111111-1111-4111-8111-111111111111";
  const owner = { kind: "project", project: "CORE" } as const;
  for (const name of ["C# notes.md", "a#b#c.md"]) {
    const document = `dispatch://CORE/artifact/${name}`;
    expect(parseDispatchRef(`${document}#b-goal`)).toEqual({
      owner,
      kind: "block",
      id: name,
      artifact: name,
      block: "goal",
      holder: document,
    });
    for (const kind of ["ask", "comment"] as const) {
      expect(parseDispatchRef(`${document}/${kind}/${comment}#b-b2@v3`)).toEqual({
        owner,
        kind: "block",
        id: comment,
        artifact: name,
        block: "b2",
        holder: `${document}/${kind}/${comment}`,
        pin: "3",
        item: { kind, id: comment },
      });
    }
  }
});

test("a comment on a document whose name holds #b- is read as a block of the shorter name", () => {
  const comment = "11111111-1111-4111-8111-111111111111";
  const holder = "dispatch://CORE/artifact/C# notes";
  expect(parseDispatchRef(`${holder}#b-1.md/comment/${comment}`)).toEqual({
    owner: { kind: "project", project: "CORE" },
    kind: "block",
    id: "C# notes",
    artifact: "C# notes",
    block: `1.md/comment/${comment}`,
    holder,
  });
});

test("a block id that holds #b- as written is read whole", () => {
  expect(parseDispatchRef("dispatch://CORE-1/spec#b-a#b-c")).toMatchObject({
    kind: "block",
    id: "spec",
    block: "a#b-c",
  });
});

test.each([
  ["CORE-1", { kind: "issue", issue: "CORE-1" }],
  ["CORE", { kind: "project", project: "CORE" }],
] as const)("a long-named %s document and its block parse", (owner, parsedOwner) => {
  const slug = "a".repeat(2683);
  const document = `dispatch://${owner}/artifact/${slug}`;
  const project = parsedOwner.kind === "project" ? { artifact: slug } : {};
  expect(parseDispatchRef(document)).toEqual({ owner: parsedOwner, kind: "artifact", id: slug });
  expect(parseDispatchRef(`${document}#b-%C3%A9`)).toEqual({
    owner: parsedOwner,
    kind: "block",
    id: slug,
    block: "é",
    holder: document,
    ...project,
  });
});

test("a block id of any length parses, pinned or not, from its reference and its page", () => {
  const id = `${"a".repeat(3200)}é`;
  const reference = `dispatch://CORE-1/spec#b-${"a".repeat(3200)}%C3%A9`;
  const block: ParsedDispatchRef = {
    owner: { kind: "issue", issue: "CORE-1" },
    kind: "block",
    id: "spec",
    block: id,
    holder: "dispatch://CORE-1/spec",
  };
  expect(parseDispatchRef(reference)).toEqual(block);
  expect(parseDispatchRef(`${reference}@v2`)).toEqual({ ...block, pin: "2" });
  const server = "http://dispatch.test";
  expect(
    dispatchRefFromUrl(`${server}/issues/CORE-1/spec#b-${"a".repeat(3200)}%c3%a9`, server)
  ).toBe(reference);
});

test.each([
  ["an issue", "dispatch://CORE-1", "0"],
  ["an issue's comment", "dispatch://CORE-1/comment/", "a"],
  ["an issue's message", "dispatch://CORE-1/message/", "a"],
  ["an ask on a project's document", "dispatch://CORE/artifact/plan-md/ask/", "a"],
  ["an item id counted decoded", "dispatch://CORE-1/comment/", "%C3%A9"],
] as const)("%s of any length parses", (_name, prefix, character) => {
  expect(parseDispatchRef(`${prefix}${character.repeat(3000)}`)).not.toBeNull();
});
