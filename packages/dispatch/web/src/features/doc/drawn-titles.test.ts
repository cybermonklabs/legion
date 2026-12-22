import { expect, test } from "bun:test";

import type { Actor, ReferenceTarget } from "../../api/types";
import { plainReferenceNames, referenceSeed } from "../priorities/description-titles";

const alice: Actor = { id: "alice", kind: "user" };

/** What the priorities read answers for a description's references (`description_references`),
 *  each member as GET /api/v1/reference-targets answers one: one of each kind the seed answers,
 *  and the kinds it leaves to the editor's own reads. */
const MEMBERS: readonly ReferenceTarget[] = [
  {
    gone: false,
    kind: "issue",
    name: "Fix the thing",
    ref: "dispatch://CORE-2",
    status: "in_progress",
  },
  { gone: true, kind: "issue", name: "", ref: "dispatch://CORE-9" },
  {
    author: alice,
    gone: false,
    kind: "ask",
    name: "Which way round?",
    ref: "dispatch://CORE-1/ask/ask-1",
  },
  {
    author: alice,
    edited_at: "2026-12-01T00:00:00Z",
    gone: false,
    kind: "comment",
    name: "The order moved below sales.",
    ref: "dispatch://CORE-1/comment/c-1",
  },
  {
    author: alice,
    deleted_at: "2026-12-02T00:00:00Z",
    deleted_by: alice,
    gone: false,
    kind: "comment",
    name: "",
    ref: "dispatch://CORE-1/comment/c-2",
  },
  {
    author: alice,
    deleted_at: "2026-12-02T00:00:00Z",
    deleted_by: alice,
    gone: false,
    kind: "comment",
    name: "",
    ref: "dispatch://CORE-1/comment/c-2#b-p1",
  },
  { gone: false, kind: "artifact", name: "design.md", ref: "dispatch://CORE-1/artifact/design" },
  {
    deleted_at: "2026-12-03T00:00:00Z",
    deleted_by: alice,
    gone: false,
    kind: "artifact",
    name: "old.md",
    ref: "dispatch://CORE-1/artifact/old",
  },
  { gone: false, kind: "block", name: "Intro", ref: "dispatch://CORE-1/artifact/design#b-intro" },
];

function seed() {
  const seeded = referenceSeed(MEMBERS);
  if (seeded === undefined) throw new Error("the read's references seeded nothing");
  return seeded;
}

test("a read that answers no reference seeds nothing, so each is drawn as its words", () => {
  expect(referenceSeed(undefined)).toBeUndefined();
  expect(referenceSeed([])).toBeUndefined();
});

// An issue draws as its status mark and its key, named by its key, its status's words and its
// title, as the editor's own read of it draws it - whether the text writes its address or its
// bare key, since the read answered the key as an issue's.
test("an issue the read answers draws as its status and key, by its address and by its bare key", () => {
  const { answer } = seed();
  const issue = {
    href: "dispatch://CORE-2",
    label: "CORE-2, In progress, Fix the thing",
    length: undefined,
    status: "in_progress",
    title: "CORE-2",
  };
  expect(answer("dispatch://CORE-2")).toEqual(issue);
  expect(answer("CORE-2")).toEqual(issue);
});

// The read answered that the issue does not exist: the editor draws the words its author wrote,
// and reads it no more (null, not undefined).
test("an issue the read answers gone draws as its words, and is read no more", () => {
  const { answer } = seed();
  expect(answer("dispatch://CORE-9")).toBeNull();
  expect(answer("CORE-9")).toBeNull();
});

// A post written as its address reads as its citation, its author named as the names store
// names an actor, with the mark of an edit or the deleted line, as the editor's reads name it.
test("an ask and a comment the read answers draw as their citations, edited and deleted marked", () => {
  const { answer } = seed();
  expect(answer("dispatch://CORE-1/ask/ask-1")).toEqual({
    href: "dispatch://CORE-1/ask/ask-1",
    length: undefined,
    title: "CORE-1 · question by alice",
  });
  expect(answer("dispatch://CORE-1/comment/c-1")).toEqual({
    href: "dispatch://CORE-1/comment/c-1",
    length: undefined,
    title: "CORE-1 · comment by alice · edited",
  });
  expect(answer("dispatch://CORE-1/comment/c-2")).toEqual({
    href: "dispatch://CORE-1/comment/c-2",
    length: undefined,
    title: "CORE-1 · comment by alice · Deleted by alice",
  });
  // A block of a deleted comment has no words left to name it by: it draws as its address.
  expect(answer("dispatch://CORE-1/comment/c-2#b-p1")).toBeNull();
});

test("a whole document the read answers draws as its name, or as the deleted line", () => {
  const { answer } = seed();
  expect(answer("dispatch://CORE-1/artifact/design")).toEqual({
    href: "dispatch://CORE-1/artifact/design",
    length: undefined,
    title: "design.md",
  });
  expect(answer("dispatch://CORE-1/artifact/old")).toEqual({
    href: "dispatch://CORE-1/artifact/old",
    length: undefined,
    title: "Deleted by alice",
  });
});

// A block of a document is named by its own text, which the editor reads itself, and a reference
// the read did not answer is the editor's to read too: undefined, never null, so it is read.
test("a document's block and a reference the read did not answer are left to the editor's reads", () => {
  const { answer } = seed();
  expect(answer("dispatch://CORE-1/artifact/design#b-intro")).toBeUndefined();
  expect(answer("dispatch://CORE-7/ask/ask-9")).toBeUndefined();
  expect(answer("CORE-5")).toBeUndefined();
});

// The text drawn before the editor is built takes the same answers, and the editor's own reader.
test("the titles a text is drawn with before its editor take the same answers and reader", () => {
  const { answer, titles } = seed();
  expect(titles.targets.get("dispatch://CORE-1/ask/ask-1")).toEqual(
    answer("dispatch://CORE-1/ask/ask-1")
  );
  expect(titles.targets.get("CORE-9")).toBeNull();
  expect(titles.mentions.get("dispatch://agent/s1")).toBeUndefined();
  expect(titles.scan("See CORE-2 here.")).toEqual([{ end: 10, key: "CORE-2", start: 4 }]);
});

// A closed row's one-line excerpt reads each reference the read answered by the name the seed
// draws for it, by its own address, and reads none of them itself: an issue by its title and
// status, a post by its citation, a document by its name; one answered gone, and a block of a
// deleted post, by its words (null). A document's block is left out, for the line to read.
test("a one-line excerpt reads the references the read answered by the seed's names", () => {
  expect(plainReferenceNames(undefined)).toBeUndefined();
  expect(plainReferenceNames([])).toBeUndefined();
  const names = plainReferenceNames(MEMBERS);
  expect(names === undefined ? undefined : Object.fromEntries(names)).toEqual({
    "dispatch://CORE-1/artifact/design": {
      mention: undefined,
      name: "design.md",
      pointer: "design.md",
    },
    "dispatch://CORE-1/artifact/old": {
      mention: undefined,
      name: "Deleted by alice",
      pointer: "Deleted by alice",
    },
    "dispatch://CORE-1/ask/ask-1": {
      mention: undefined,
      name: "CORE-1 · question by alice",
      pointer: "CORE-1 · question by alice",
    },
    "dispatch://CORE-1/comment/c-1": {
      mention: undefined,
      name: "CORE-1 · comment by alice · edited",
      pointer: "CORE-1 · comment by alice · edited",
    },
    "dispatch://CORE-1/comment/c-2": {
      mention: undefined,
      name: "CORE-1 · comment by alice · Deleted by alice",
      pointer: "CORE-1 · comment by alice · Deleted by alice",
    },
    "dispatch://CORE-1/comment/c-2#b-p1": null,
    "dispatch://CORE-2": {
      mention: undefined,
      name: "Fix the thing",
      pointer: "Fix the thing",
      status: "in_progress",
    },
    "dispatch://CORE-9": null,
  });
});
