import { expect, test } from "bun:test";

import type { Actor, ReferenceTarget } from "@legion/contracts";
import { plainReferenceNames, referenceSeed } from "../priorities/description-titles";
import { parseNodeReference } from "../refs/routes";
import { drawnTarget } from "./drawn-titles";

const alice: Actor = { id: "alice", kind: "user" };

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

test("an issue the read answers draws as its status and key, by its address and by its bare key", () => {
  const { answer } = seed();
  const issue = {
    href: "dispatch://CORE-2",
    label: "CORE-2, In progress, Fix the thing",
    length: undefined,
    path: "/issues/CORE-2",
    status: "in_progress",
    title: "CORE-2",
  };
  expect(answer("dispatch://CORE-2")).toEqual(issue);
  expect(answer("CORE-2")).toEqual(issue);
});

test("an issue the read answers gone draws as its words, and is read no more", () => {
  const { answer } = seed();
  expect(answer("dispatch://CORE-9")).toBeNull();
  expect(answer("CORE-9")).toBeNull();
});

test("an ask and a comment the read answers draw as their citations, edited and deleted marked", () => {
  const { answer } = seed();
  expect(answer("dispatch://CORE-1/ask/ask-1")).toEqual({
    href: "dispatch://CORE-1/ask/ask-1",
    length: undefined,
    path: "/issues/CORE-1/asks/ask-1",
    title: "CORE-1 · question by alice",
  });
  expect(answer("dispatch://CORE-1/comment/c-1")).toEqual({
    href: "dispatch://CORE-1/comment/c-1",
    length: undefined,
    path: "/issues/CORE-1/comments/c-1",
    title: "CORE-1 · comment by alice · edited",
  });
  expect(answer("dispatch://CORE-1/comment/c-2")).toEqual({
    href: "dispatch://CORE-1/comment/c-2",
    length: undefined,
    path: "/issues/CORE-1/comments/c-2",
    title: "CORE-1 · comment by alice · Deleted by alice",
  });
  expect(answer("dispatch://CORE-1/comment/c-2#b-p1")).toBeNull();
});

test("a whole document the read answers draws as its name, or as the deleted line", () => {
  const { answer } = seed();
  expect(answer("dispatch://CORE-1/artifact/design")).toEqual({
    href: "dispatch://CORE-1/artifact/design",
    length: undefined,
    path: "/issues/CORE-1/artifacts/design",
    title: "design.md",
  });
  expect(answer("dispatch://CORE-1/artifact/old")).toEqual({
    href: "dispatch://CORE-1/artifact/old",
    length: undefined,
    path: "/issues/CORE-1/artifacts/old",
    title: "Deleted by alice",
  });
});

test("a document's block and a reference the read did not answer are left to the editor's reads", () => {
  const { answer } = seed();
  expect(answer("dispatch://CORE-1/artifact/design#b-intro")).toBeUndefined();
  expect(answer("dispatch://CORE-7/ask/ask-9")).toBeUndefined();
  expect(answer("CORE-5")).toBeUndefined();
});

test("the titles a text is drawn with before its editor take the same answers and reader", () => {
  const { titles } = seed();
  expect(titles.targets.get("dispatch://CORE-1/ask/ask-1")).toEqual({
    href: "dispatch://CORE-1/ask/ask-1",
    length: undefined,
    path: "/issues/CORE-1/asks/ask-1",
    title: "CORE-1 · question by alice",
  });
  expect(titles.targets.get("CORE-9")).toBeNull();
  expect(titles.mentions.get("dispatch://agent/s1")).toBeUndefined();
  expect(titles.scan("See CORE-2 here.")).toEqual([{ end: 10, key: "CORE-2", start: 4 }]);
});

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

test("a drawn address keeps the tab its author wrote, and one that writes an id short takes the whole id", () => {
  const whole = "0910c380-c038-4585-a4ef-a9b213993f8a";
  const drawn = (words: string, reference: string) => {
    const route = parseNodeReference(reference);
    if (route === undefined) throw new Error(`no route: ${reference}`);
    return drawnTarget(
      { address: true, length: undefined, mention: false, reference, route, words },
      { known: true, pointer: "CORE-1", status: "todo", title: "Ship the release" }
    )?.href;
  };
  expect(drawn("dispatch://CORE-1/plan", "dispatch://CORE-1")).toBe("dispatch://CORE-1/plan");
  for (const short of ["0910c380", "0910c380-c038", "0910C380"]) {
    expect(drawn(`dispatch://CORE-1/message/${short}`, `dispatch://CORE-1/message/${whole}`)).toBe(
      `dispatch://CORE-1/message/${whole}`
    );
  }
});
