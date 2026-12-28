import { afterEach, beforeEach, expect, test } from "bun:test";
import { waitFor } from "@testing-library/react";

import { type BlockPlaces, watchBlockPlaces } from "./block-places";
import { blockOffsets } from "./marks";

class ReportedSizes {
  static built: ReportedSizes[] = [];
  readonly observed = new Set<Element>();
  readonly callback: ResizeObserverCallback;

  constructor(callback: ResizeObserverCallback) {
    this.callback = callback;
    ReportedSizes.built.push(this);
  }

  observe(target: Element): void {
    this.observed.add(target);
  }

  unobserve(target: Element): void {
    this.observed.delete(target);
  }

  disconnect(): void {
    this.observed.clear();
  }
}

const browserRecords = globalThis.MutationObserver;

class AskedRecords {
  static built: AskedRecords[] = [];
  readonly #records: MutationObserver;
  #options: MutationObserverInit | undefined;
  readonly #removed: MutationObserver[] = [];

  constructor(callback: MutationCallback) {
    this.#records = new browserRecords((records) =>
      callback(this.#asked(records), this as unknown as MutationObserver)
    );
    AskedRecords.built.push(this);
  }

  observe(target: Node, options?: MutationObserverInit): void {
    this.#options = options;
    this.#records.observe(target, options);
  }

  keepRecording(removed: Node): void {
    const kept = new browserRecords(() => {});
    kept.observe(removed, this.#options);
    this.#removed.push(kept);
  }

  takeRecords(): MutationRecord[] {
    return this.#asked(this.#records.takeRecords());
  }

  disconnect(): void {
    this.#records.disconnect();
    for (const kept of this.#removed.splice(0)) kept.disconnect();
  }

  #asked(taken: MutationRecord[]): MutationRecord[] {
    const records = [...taken];
    for (const kept of this.#removed.splice(0)) {
      records.push(...kept.takeRecords());
      kept.disconnect();
    }
    if (this.#options?.attributeOldValue === true) return records;
    return records.map((record) => ({
      ...record,
      oldValue: record.type === "attributes" ? null : record.oldValue,
    }));
  }
}

const browserSizes = globalThis.ResizeObserver;

beforeEach(() => {
  ReportedSizes.built = [];
  AskedRecords.built = [];
  globalThis.ResizeObserver = ReportedSizes as unknown as typeof ResizeObserver;
  globalThis.MutationObserver = AskedRecords as unknown as typeof MutationObserver;
});

afterEach(() => {
  globalThis.ResizeObserver = browserSizes;
  globalThis.MutationObserver = browserRecords;
  document.body.replaceChildren();
});

function resized(...sizes: [Element, number, number][]): void {
  const [observer] = ReportedSizes.built;
  if (observer === undefined) throw new Error("no watcher observes sizes");
  const entries = sizes
    .filter(([target]) => observer.observed.has(target))
    .map(
      ([target, inlineSize, blockSize]) =>
        ({ borderBoxSize: [{ blockSize, inlineSize }], target }) as unknown as ResizeObserverEntry
    );
  observer.callback(entries, observer as unknown as ResizeObserver);
}

function keepRecording(removed: Node): void {
  const [observer] = AskedRecords.built;
  if (observer === undefined) throw new Error("no watcher observes the DOM");
  observer.keepRecording(removed);
}

async function recorded(): Promise<void> {
  await Promise.resolve();
}

const LAID_OUT = { first: 10, list: 50, item: 50, "item-text": 60, last: 120 };

const ROOT_CLASS = "ProseMirror editor";

interface DrawnEditor {
  block(id: string): Element;
  lay(tops: Record<string, number>): void;
  layout: { boxReads: number; rootTop: number };
  places: BlockPlaces;
  reports: { changed: number; laidOut: number };
  root: HTMLElement;
}

function editor(): DrawnEditor {
  const root = document.body.appendChild(document.createElement("div"));
  root.className = ROOT_CLASS;
  root.innerHTML =
    '<p data-block-id="first">First <span class="ref">words</span></p>' +
    '<ul data-block-id="list"><li data-block-id="item">Item <p data-block-id="item-text">Item text</p></li></ul>' +
    '<p data-block-id="last">Last</p>';
  const layout = { boxReads: 0, rootTop: 100 };
  root.getBoundingClientRect = () => new DOMRect(0, layout.rootTop, 600, 400);
  const block = (id: string) => {
    const found = root.querySelector(`[data-block-id="${id}"]`);
    if (found === null) throw new Error(`no block ${id}`);
    return found;
  };
  const lay = (tops: Record<string, number>) => {
    for (const [id, top] of Object.entries(tops)) {
      block(id).getBoundingClientRect = () => {
        layout.boxReads += 1;
        return new DOMRect(0, layout.rootTop + top, 600, 20);
      };
    }
  };
  lay(LAID_OUT);
  const reports = { changed: 0, laidOut: 0 };
  const places = watchBlockPlaces(root, {
    changed: () => {
      reports.changed += 1;
    },
    laidOut: () => {
      reports.laidOut += 1;
    },
  });
  return { block, lay, layout, places, reports, root };
}

test("every block is read once, and its place kept while nothing that can move a block changes", async () => {
  const { block, layout, places, root } = editor();
  try {
    resized([root, 600, 400]);
    expect([...places.read()]).toEqual([
      ["first", 10],
      ["list", 50],
      ["item", 50],
      ["item-text", 60],
      ["last", 120],
    ]);
    expect(places.reads).toBe(1);
    expect(layout.boxReads).toBe(5);

    const text = block("first").firstChild;
    if (text === null) throw new Error("the paragraph holds no text");
    text.textContent = "First typed ";
    const cursor = document.createElement("span");
    cursor.className = "cursor";
    block("last").appendChild(cursor);
    root.setAttribute("class", ROOT_CLASS);
    resized([root, 600, 400]);
    await recorded();

    const kept = [...places.read()];
    expect(places.reads).toBe(1);
    expect(layout.boxReads).toBe(5);
    expect(kept).toEqual([...blockOffsets(root)]);
  } finally {
    places.dispose();
  }
});

const movingChanges: { name: string; change: (drawn: DrawnEditor) => void }[] = [
  {
    name: "a block resized",
    change: ({ block, lay }) => {
      lay({ last: 140 });
      resized([block("item-text"), 600, 40]);
    },
  },
  {
    name: "the root resized",
    change: ({ lay, root }) => {
      lay({ list: 70, item: 70, "item-text": 80, last: 140 });
      resized([root, 500, 400]);
    },
  },
  {
    name: "a block added",
    change: ({ block, lay, root }) => {
      const added = document.createElement("p");
      added.setAttribute("data-block-id", "added");
      root.insertBefore(added, block("last"));
      lay({ added: 120, last: 140 });
    },
  },
  {
    name: "a block removed",
    change: ({ block, lay }) => {
      block("first").remove();
      lay({ list: 10, item: 10, "item-text": 20, last: 80 });
    },
  },
  {
    name: "two blocks swapped",
    change: ({ block, lay, root }) => {
      root.insertBefore(block("last"), block("first"));
      lay({ last: 10, first: 50, list: 90, item: 90, "item-text": 100 });
    },
  },
  {
    name: "a block drawn again under its id, as a heading with a wider margin",
    change: ({ block, lay }) => {
      const again = document.createElement("h2");
      again.setAttribute("data-block-id", "last");
      block("last").replaceWith(again);
      lay({ last: 130 });
    },
  },
  {
    name: "a block given another id",
    change: ({ block }) => block("last").setAttribute("data-block-id", "renamed"),
  },
  {
    name: "a block's class, which changes its margin",
    change: ({ block, lay }) => {
      block("first").setAttribute("class", "spaced");
      lay({ first: 20, list: 60, item: 60, "item-text": 70, last: 130 });
    },
  },
  {
    name: "an inline style whose margin moves the next block while every block keeps its size",
    change: ({ block, lay }) => {
      block("item-text").setAttribute("style", "margin-bottom:40px");
      lay({ last: 150 });
    },
  },
  {
    name: "an element between blocks",
    change: ({ block, lay, root }) => {
      root.insertBefore(document.createElement("div"), block("last"));
      lay({ last: 160 });
    },
  },
  {
    name: "text in a block that holds a block",
    change: ({ block, lay }) => {
      const text = block("item").firstChild;
      if (text === null) throw new Error("the item holds no text");
      text.textContent = "Item grown onto a second line ";
      lay({ "item-text": 80, last: 140 });
    },
  },
  {
    name: "an attribute of the root",
    change: ({ lay, root }) => {
      root.setAttribute("class", "focused");
      lay({ first: 18, list: 58, item: 58, "item-text": 68, last: 128 });
    },
  },
  {
    name: "a scroll inside the editor",
    change: ({ block, lay }) => {
      lay({ item: 30, "item-text": 40 });
      block("list").dispatchEvent(new Event("scroll"));
    },
  },
];

for (const { name, change } of movingChanges) {
  test(`every block's place follows ${name}`, async () => {
    const drawn = editor();
    const { places, root } = drawn;
    try {
      resized([root, 600, 400]);
      expect([...places.read()]).toEqual(Object.entries(LAID_OUT));
      change(drawn);
      await recorded();
      const fresh = [...blockOffsets(root)];
      expect(fresh).not.toEqual(Object.entries(LAID_OUT));
      expect([...places.read()]).toEqual(fresh);
    } finally {
      places.dispose();
    }
  });
}

test("an attribute changed and restored refreshes positions left by its transition", async () => {
  const { lay, places, root } = editor();
  try {
    resized([root, 600, 400]);
    expect(places.read().get("last")).toBe(120);
    root.setAttribute("class", `${ROOT_CLASS} wide`);
    root.setAttribute("class", ROOT_CLASS);
    lay({ last: 140 });
    await recorded();
    expect([...places.read()]).toEqual(Object.entries({ ...LAID_OUT, last: 140 }));
  } finally {
    places.dispose();
  }
});

test("a block with no box is read again where the root's top moved in the window", () => {
  const { layout, places, root } = editor();
  try {
    const hidden = root.appendChild(document.createElement("div"));
    hidden.hidden = true;
    const folded = hidden.appendChild(document.createElement("p"));
    folded.setAttribute("data-block-id", "folded");
    folded.getBoundingClientRect = () => new DOMRect();
    resized([root, 600, 400]);
    expect([...places.read()]).toEqual([...Object.entries(LAID_OUT), ["folded", -100]]);

    layout.rootTop = 40;
    expect([...places.read()]).toEqual([...Object.entries(LAID_OUT), ["folded", -40]]);
  } finally {
    places.dispose();
  }
});

test("a block drawn after the watch began is watched for its size", async () => {
  const { block, lay, places } = editor();
  try {
    const added = document.createElement("li");
    added.setAttribute("data-block-id", "added");
    block("list").append(added);
    lay({ added: 80, last: 140 });
    await recorded();
    expect(places.read().get("last")).toBe(140);

    lay({ last: 160 });
    resized([added, 600, 40]);
    expect(places.read().get("last")).toBe(160);
  } finally {
    places.dispose();
  }
});

test("a block taken into another editor and given another id is watched there no more", async () => {
  const { block, lay, layout, places, reports, root } = editor();
  try {
    resized([root, 600, 400]);
    expect([...places.read()]).toEqual(Object.entries(LAID_OUT));
    const other = document.body.appendChild(document.createElement("div"));
    const list = block("list");
    const text = block("item-text");
    other.append(list);
    keepRecording(list);
    text.setAttribute("data-block-id", "taken");
    lay({ last: 50 });
    await recorded();
    expect(reports).toEqual({ changed: 2, laidOut: 0 });

    places.settle();
    resized([root, 600, 330], [text, 600, 20]);
    expect(reports).toEqual({ changed: 2, laidOut: 1 });
    const left = Object.entries({ first: 10, last: 50 });
    expect([...places.read()]).toEqual(left);
    const settled = { boxReads: layout.boxReads, reads: places.reads };

    resized([text, 600, 40]);
    expect(reports).toEqual({ changed: 2, laidOut: 1 });
    expect([...places.read()]).toEqual(left);
    expect({ boxReads: layout.boxReads, reads: places.reads }).toEqual(settled);
  } finally {
    places.dispose();
  }
});

test("a settle is answered by the next layout's report, which a resize alone is not", () => {
  const { block, places, reports, root } = editor();
  try {
    places.read();
    resized([block("last"), 600, 40]);
    expect(reports).toEqual({ changed: 1, laidOut: 0 });

    places.settle();
    resized([root, 600, 400]);
    expect(reports).toEqual({ changed: 1, laidOut: 1 });

    resized([root, 600, 400]);
    expect(reports).toEqual({ changed: 1, laidOut: 1 });
  } finally {
    places.dispose();
  }
});

test("a queued timer does not answer a settle before the next layout", async () => {
  const { places, reports, root } = editor();
  try {
    resized([root, 600, 400]);
    expect(places.read().get("last")).toBe(120);
    places.settle();

    const afterTheNextFrame = Promise.withResolvers<void>();
    window.requestAnimationFrame(() => window.setTimeout(afterTheNextFrame.resolve, 0));
    await afterTheNextFrame.promise;
    expect(reports.laidOut, "no layout has reported").toBe(0);

    resized([root, 600, 400]);
    expect(reports.laidOut).toBe(1);
    expect(places.read().get("last")).toBe(120);
    expect(places.reads).toBe(1);
  } finally {
    places.dispose();
  }
});

test("a settle with no layout report reads every block after the next frame", async () => {
  const { lay, places, reports } = editor();
  try {
    expect(places.read().get("last")).toBe(120);
    places.settle();
    lay({ last: 140 });
    expect(reports.laidOut).toBe(0);
    await waitFor(() => expect(reports.laidOut).toBe(1));
    expect(places.read().get("last")).toBe(140);
  } finally {
    places.dispose();
  }
});

test("a settle whose root is skipped before its layout report ends with the places it keeps", async () => {
  const { places, reports, root } = editor();
  try {
    resized([root, 600, 400]);
    expect(places.read().get("last")).toBe(120);
    places.settle();
    root.checkVisibility = () => false;
    await waitFor(() => expect(reports.laidOut).toBe(1));
    expect(places.read().get("last")).toBe(120);
    expect(places.reads).toBe(1);

    places.settle();
    await waitFor(() => expect(reports.laidOut).toBe(2));
  } finally {
    places.dispose();
  }
});

test("dispose stops every watch and drops a settle still waiting", async () => {
  const { block, places, reports, root } = editor();
  places.settle();
  places.dispose();
  resized([block("last"), 600, 40], [root, 500, 400]);
  block("first").remove();
  await recorded();
  const sentinel = Promise.withResolvers<void>();
  window.requestAnimationFrame(() => window.setTimeout(sentinel.resolve, 0));
  await sentinel.promise;
  expect(reports).toEqual({ changed: 0, laidOut: 0 });
});

test("opposite block resizes invalidate places even when the root keeps the same height", () => {
  const { block, lay, places, root } = editor();
  try {
    resized([root, 600, 400]);
    expect(places.read().get("item-text")).toBe(60);
    lay({ list: 80, item: 80, "item-text": 90, last: 150 });
    resized([block("first"), 600, 50], [block("last"), 600, 10], [root, 600, 400]);
    expect([...places.read()]).toEqual(
      Object.entries({ ...LAID_OUT, list: 80, item: 80, "item-text": 90, last: 150 })
    );
  } finally {
    places.dispose();
  }
});

test("duplicates keep their first DOM occurrence, including after a same-id reorder", () => {
  const { places, root } = editor();
  try {
    const duplicate = document.createElement("p");
    duplicate.setAttribute("data-block-id", "first");
    duplicate.getBoundingClientRect = () => new DOMRect(0, 400, 600, 20);
    root.append(duplicate);
    expect(places.read().get("first")).toBe(10);

    root.prepend(duplicate);
    expect(places.read().get("first")).toBe(300);
    expect([...places.read()]).toEqual([...blockOffsets(root)]);
  } finally {
    places.dispose();
  }
});
