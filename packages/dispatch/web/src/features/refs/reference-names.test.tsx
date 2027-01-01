import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import { type ReactNode, useLayoutEffect } from "react";

import {
  type KnownReferences,
  linkTitleMax,
  PublishedReferenceNames,
  type PublishedReferences,
  ReferenceNamesProvider,
  useKnownReferences,
  usePublishReferenceNames,
} from "./reference-names";
import { parseNodeReference } from "./routes";
import { referenceTargetKind } from "./target-id";

function Publisher({ published }: { published: PublishedReferences }): ReactNode {
  usePublishReferenceNames(published);
  return null;
}

function publication(
  statuses: Readonly<Record<string, string>>,
  words = "title"
): PublishedReferences {
  const references = Object.keys(statuses);
  return {
    ambiguous: new Set(),
    asked: new Set(references),
    deleted: new Map(),
    edited: new Set(),
    gone: new Set(),
    readings: new Map(references.map((reference) => [reference, { words }])),
    statuses: new Map(Object.entries(statuses)),
    unnamed: new Set(),
  };
}

interface Read {
  statuses: [string, string][];
  names: [string, string][];
}

type OnRead = (known: KnownReferences) => void;

function reader(): { readonly onRead: OnRead; readonly read: Read } {
  const read: Read = { names: [], statuses: [] };
  const onRead: OnRead = (known) => {
    read.statuses = [...known.statuses].sort(([left], [right]) => left.localeCompare(right));
    read.names = [...known.names].sort(([left], [right]) => left.localeCompare(right));
  };
  return { onRead, read };
}

function Reader({ onRead }: { onRead: OnRead }): ReactNode {
  const known = useKnownReferences();
  useLayoutEffect(() => {
    onRead(known);
  }, [known, onRead]);
  return null;
}

function store(
  publications: readonly (PublishedReferences | undefined)[],
  onRead: OnRead
): ReactNode {
  return (
    <ReferenceNamesProvider>
      {publications.map((published, at) =>
        published === undefined ? null : (
          // biome-ignore lint/suspicious/noArrayIndexKey: each slot is one publisher throughout.
          <Publisher key={at} published={published} />
        )
      )}
      <Reader onRead={onRead} />
    </ReferenceNamesProvider>
  );
}

test("two publishers' statuses merge, the last to publish standing where both answer one issue", () => {
  const { onRead, read } = reader();
  const first = publication({ "dispatch://CORE-1": "in_progress", "dispatch://CORE-2": "todo" });
  const second = publication({ "dispatch://CORE-1": "done", "dispatch://CORE-3": "testing" });
  const view = render(store([first, second], onRead));
  try {
    expect(read.statuses).toEqual([
      ["dispatch://CORE-1", "done"],
      ["dispatch://CORE-2", "todo"],
      ["dispatch://CORE-3", "testing"],
    ]);
    expect(read.names.map(([reference]) => reference)).toEqual([
      "dispatch://CORE-1",
      "dispatch://CORE-2",
      "dispatch://CORE-3",
    ]);

    const answered = publication({
      "dispatch://CORE-1": "needs_review",
      "dispatch://CORE-2": "todo",
    });
    view.rerender(store([answered, second], onRead));
    expect(read.statuses).toEqual([
      ["dispatch://CORE-1", "needs_review"],
      ["dispatch://CORE-2", "todo"],
      ["dispatch://CORE-3", "testing"],
    ]);

    view.rerender(store([answered, second, publication({})], onRead));
    expect(read.statuses).toEqual([
      ["dispatch://CORE-1", "needs_review"],
      ["dispatch://CORE-2", "todo"],
      ["dispatch://CORE-3", "testing"],
    ]);

    view.rerender(store([answered, undefined, publication({})], onRead));
    expect(read.statuses).toEqual([
      ["dispatch://CORE-1", "needs_review"],
      ["dispatch://CORE-2", "todo"],
    ]);
    view.rerender(store([], onRead));
    expect(read.statuses).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a reader under a page's own subtree reads the statuses the store holds", () => {
  const { onRead, read } = reader();
  const page = publication({ "dispatch://CORE-1": "in_progress" });
  const other = publication({ "dispatch://CORE-2": "done" });
  const view = render(
    <ReferenceNamesProvider>
      <Publisher published={page} />
      <Publisher published={other} />
      <PublishedReferenceNames published={page}>
        <Reader onRead={onRead} />
      </PublishedReferenceNames>
    </ReferenceNamesProvider>
  );
  try {
    expect(read.statuses).toEqual([
      ["dispatch://CORE-1", "in_progress"],
      ["dispatch://CORE-2", "done"],
    ]);
  } finally {
    view.unmount();
  }
});

test("a publication that changes only statuses keeps the names the store projected, and a new name replaces them", () => {
  const seen: ReadonlyMap<string, string>[] = [];
  const onRead: OnRead = (known) => {
    seen.push(known.names);
  };
  const view = render(store([publication({ "dispatch://CORE-1": "todo" })], onRead));
  try {
    const projected = seen.at(-1);
    expect([...(projected ?? [])]).toEqual([["dispatch://CORE-1", "title"]]);
    const reads = seen.length;
    view.rerender(store([publication({ "dispatch://CORE-1": "done" })], onRead));
    expect(seen.length, "the new status reached no reader").toBeGreaterThan(reads);
    expect(seen.at(-1), "a new status projected the names again").toBe(projected);
    view.rerender(store([publication({ "dispatch://CORE-1": "done" }, "renamed")], onRead));
    expect([...(seen.at(-1) ?? [])]).toEqual([["dispatch://CORE-1", "renamed"]]);
  } finally {
    view.unmount();
  }
});

test("a link's title is cut at 60 characters for an ask, a block, a comment and a message, and for no other target", () => {
  const id = "0195f3a4-7b2c-7d10-9a3e-5c1d2e3f4a5b";
  const cut = Object.fromEntries(
    [
      "dispatch://CORE-1",
      "dispatch://CORE-1/artifact/spec-md",
      "dispatch://CORE-1/artifact/spec-md#b-p1",
      `dispatch://CORE-1/ask/${id}`,
      `dispatch://CORE-1/comment/${id}`,
      `dispatch://CORE-1/message/${id}`,
      `dispatch://requirement/${id}`,
      `dispatch://check/${id}`,
      "dispatch://agent/ses-1",
      "dispatch://role/reviewer",
      "dispatch://person/alice@example.com",
      "dispatch://CORE/component/web",
    ].map((address) => {
      const route = parseNodeReference(address);
      if (route === undefined) throw new Error(`${address} names no target`);
      return [referenceTargetKind(route), linkTitleMax(route)];
    })
  );
  expect(cut).toEqual({
    ask: 60,
    block: 60,
    check: Number.POSITIVE_INFINITY,
    comment: 60,
    component: Number.POSITIVE_INFINITY,
    document: Number.POSITIVE_INFINITY,
    issue: Number.POSITIVE_INFINITY,
    message: 60,
    person: Number.POSITIVE_INFINITY,
    requirement: Number.POSITIVE_INFINITY,
    role: Number.POSITIVE_INFINITY,
    session: Number.POSITIVE_INFINITY,
  });
  expect(linkTitleMax(undefined)).toBe(Number.POSITIVE_INFINITY);
});
