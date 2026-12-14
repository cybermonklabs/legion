import { expect, test } from "bun:test";
import { render } from "@testing-library/react";
import type { ReactNode } from "react";

import { displayTree } from "../../__tests__/display-trees";
import { warmMarkdownRenderer } from "./markdown-engine";
import {
  PublishedReferenceNames,
  type PublishedReferences,
  ReferenceNamesProvider,
  useKnownReferences,
  usePublishReferenceNames,
} from "./reference-names";

/**
 * The names store (`reference-names.tsx`) carries each issue's status a page's batched read
 * answered beside its name, which the mark beside a reference to the issue draws. Every page on
 * screen publishes its own read, and the store hands readers one map of them all: where two
 * publishers answer one issue, the one that published last stands, since a publisher publishes
 * again each time its read answers anew and so holds the newest answer.
 */

/** Publishes `published` for as long as it is drawn, as a page publishes its batched read. */
function Publisher({ published }: { published: PublishedReferences }): ReactNode {
  usePublishReferenceNames(published);
  return null;
}

/** What a page publishes of its batched read: each issue named by `title` and answered with its
 *  status, made anew on every call, as the page's own read makes its parts anew each time it
 *  answers. A page whose read named no issue publishes an empty `statuses`. */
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

/** What every reader below last read: the statuses and the names, as plain entries. */
interface Read {
  statuses: [string, string][];
  names: [string, string][];
}

/** Reads the store's statuses and names into `read` on every render, as a surface does. */
function Reader({ read }: { read: Read }): ReactNode {
  const { names, statuses } = useKnownReferences();
  read.statuses = [...statuses].sort(([left], [right]) => left.localeCompare(right));
  read.names = [...names].sort(([left], [right]) => left.localeCompare(right));
  return null;
}

/** The store with each of `publications` published in order, the first drawn first, and a reader
 *  of it. */
function store(publications: readonly (PublishedReferences | undefined)[], read: Read): ReactNode {
  return (
    <ReferenceNamesProvider>
      {publications.map((published, at) =>
        published === undefined ? null : (
          // A publisher's place is its identity, so one that leaves keeps the others' keys.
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
    // The second published after the first, so its answer for CORE-1 stands.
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

    // The first's read answers anew: it published last now, so its answer stands.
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

    // A page whose read names no issue publishes no statuses, and leaves the others' standing.
    view.rerender(store([answered, second, publication({})], read));
    expect(read.statuses).toEqual([
      ["dispatch://CORE-1", "needs_review"],
      ["dispatch://CORE-2", "todo"],
      ["dispatch://CORE-3", "testing"],
    ]);

    // A publisher that leaves takes its own statuses with it, and no other's.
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

// A page's own subtree reads the page's value in the render that draws it
// (`PublishedReferenceNames`), and a status, which names nothing without its name, is the store's
// alone, as a name is: the subtree reads the statuses the store merged.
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

/** What a reader of the store saw of one reference in each of its renders: whether the page asks
 *  for it, and its name. */
interface Seen {
  readonly asked: boolean;
  readonly name: string | undefined;
}

/** Records, on every render, what the store says of `reference` (`Seen`). */
function Watcher({ reference, seen }: { reference: string; seen: Seen[] }): ReactNode {
  const { asked, names } = useKnownReferences();
  seen.push({ asked: asked.has(reference), name: names.get(reference) });
  return null;
}

// A post the page's read names - a comment here - is named by its citation (`citedPostName`),
// which reads no projection of its words, so the store names it in the render that takes the
// page's value: every render in which a reader holds the comment among the references the page
// asks for holds its name as well. Named a render later, by a projection's own report, every
// reader of the store drew once more for it: on the issue page, the Contents list and each row,
// once for the read and again for its names.
test("a post the page publishes is named in the render that takes the page's value", () => {
  const reference = "dispatch://CORE-1/comment/c1";
  const page: PublishedReferences = {
    ...publication({}),
    asked: new Set([reference]),
    readings: new Map([
      [reference, { cited: { author: { id: "alice", kind: "user" } }, words: "The comment." }],
    ]),
  };
  const seen: Seen[] = [];
  const view = render(
    <ReferenceNamesProvider>
      <Publisher published={page} />
      <Watcher reference={reference} seen={seen} />
    </ReferenceNamesProvider>
  );
  try {
    expect(seen.at(-1)?.name, "the store never named the comment").toContain("CORE-1 · comment");
    expect(
      seen.filter(({ asked, name }) => asked && name === undefined),
      "a reader drew the comment asked for and not named"
    ).toEqual([]);
  } finally {
    view.unmount();
  }
});

// An issue named by its title and a block by its words are named in the render that takes the
// page's value too, once the reader's engine has loaded: a projection's own report named them in
// a commit of its own, and every reader of the store - each row of the issue page among them -
// drew again for that commit, after the one in which it drew them asked for and unnamed.
test("a reading the page publishes is named in the render that takes the page's value once the engine has loaded", async () => {
  await warmMarkdownRenderer();
  const issue = "dispatch://CORE-7";
  const block = "dispatch://CORE-1/artifact/plan-md#b-t1";
  const tree = displayTree("Hang the lanterns first.");
  if (tree === undefined) throw new Error("the engine refused the block's words");
  const page: PublishedReferences = {
    ...publication({ [issue]: "in_progress" }),
    asked: new Set([issue, block]),
    readings: new Map([
      [issue, { words: "The cited issue" }],
      [block, { tree }],
    ]),
  };
  const issueSeen: Seen[] = [];
  const blockSeen: Seen[] = [];
  const view = render(
    <ReferenceNamesProvider>
      <Publisher published={page} />
      <Watcher reference={issue} seen={issueSeen} />
      <Watcher reference={block} seen={blockSeen} />
    </ReferenceNamesProvider>
  );
  try {
    expect(issueSeen.at(-1)?.name, "the store never named the issue").toBe("The cited issue");
    expect(blockSeen.at(-1)?.name, "the store never named the block").toBe(
      "Hang the lanterns first."
    );
    expect(
      [...issueSeen, ...blockSeen].filter(({ asked, name }) => asked && name === undefined),
      "a reader drew a reference asked for and not named"
    ).toEqual([]);
  } finally {
    view.unmount();
  }
});
