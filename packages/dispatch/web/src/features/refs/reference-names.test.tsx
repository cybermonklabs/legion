import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import type { ReactNode } from "react";

import {
  PublishedReferenceNames,
  type PublishedReferences,
  ReferenceNamesProvider,
  useKnownReferences,
  usePublishReferenceNames,
} from "./reference-names";

function Publisher({ published }: { published: PublishedReferences }): ReactNode {
  usePublishReferenceNames(published);
  return null;
}

function publication(statuses: Readonly<Record<string, string>>): PublishedReferences {
  const references = Object.keys(statuses);
  return {
    ambiguous: new Set(),
    asked: new Set(references),
    deleted: new Map(),
    edited: new Set(),
    gone: new Set(),
    readings: new Map(references.map((reference) => [reference, { words: "title" }])),
    statuses: new Map(Object.entries(statuses)),
    unnamed: new Set(),
  };
}

interface Read {
  statuses: [string, string][];
  names: [string, string][];
}

function Reader({ read }: { read: Read }): ReactNode {
  const { names, statuses } = useKnownReferences();
  read.statuses = [...statuses].sort(([left], [right]) => left.localeCompare(right));
  read.names = [...names].sort(([left], [right]) => left.localeCompare(right));
  return null;
}

function store(publications: readonly (PublishedReferences | undefined)[], read: Read): ReactNode {
  return (
    <ReferenceNamesProvider>
      {publications.map((published, at) =>
        published === undefined ? null : (
          // biome-ignore lint/suspicious/noArrayIndexKey: each slot is one publisher throughout.
          <Publisher key={at} published={published} />
        )
      )}
      <Reader read={read} />
    </ReferenceNamesProvider>
  );
}

test("two publishers' statuses merge, the last to publish standing where both answer one issue", () => {
  const read: Read = { names: [], statuses: [] };
  const first = publication({ "dispatch://CORE-1": "in_progress", "dispatch://CORE-2": "todo" });
  const second = publication({ "dispatch://CORE-1": "done", "dispatch://CORE-3": "testing" });
  const view = render(store([first, second], read));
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
    view.rerender(store([answered, second], read));
    expect(read.statuses).toEqual([
      ["dispatch://CORE-1", "needs_review"],
      ["dispatch://CORE-2", "todo"],
      ["dispatch://CORE-3", "testing"],
    ]);

    view.rerender(store([answered, second, publication({})], read));
    expect(read.statuses).toEqual([
      ["dispatch://CORE-1", "needs_review"],
      ["dispatch://CORE-2", "todo"],
      ["dispatch://CORE-3", "testing"],
    ]);

    view.rerender(store([answered, undefined, publication({})], read));
    expect(read.statuses).toEqual([
      ["dispatch://CORE-1", "needs_review"],
      ["dispatch://CORE-2", "todo"],
    ]);
    view.rerender(store([], read));
    expect(read.statuses).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a reader under a page's own subtree reads the statuses the store holds", () => {
  const read: Read = { names: [], statuses: [] };
  const page = publication({ "dispatch://CORE-1": "in_progress" });
  const other = publication({ "dispatch://CORE-2": "done" });
  const view = render(
    <ReferenceNamesProvider>
      <Publisher published={page} />
      <Publisher published={other} />
      <PublishedReferenceNames published={page}>
        <Reader read={read} />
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
