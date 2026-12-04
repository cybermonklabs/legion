import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { drawnMermaidSource } from "./mermaid-diagrams";
import type { SliceYield } from "./useRenderedMarkdown";

/** The small part of a paint the DOM cannot describe after a portal takes over. */
export interface PaintOutlet {
  opaque?: boolean;
  reference?: { readonly address: string; readonly words: string; readonly shell: Element };
}

export type PaintOutlets = ReadonlyMap<Node, PaintOutlet>;

// Element Timing instrumentation can mark a node after the Markdown paint.
const PAINT_TIMING = "elementtiming";

function opaque(node: Node, outlet: PaintOutlet | undefined): boolean {
  return (
    outlet?.opaque === true ||
    (node instanceof Element &&
      (node.hasAttribute("data-dispatch-ask-header") ||
        node.hasAttribute("data-dispatch-ask-footer")))
  );
}

/** Assigns equal detached and live subtrees the same ID, without reading HTML back from either.
 * A drawn diagram compares as its source; a portal compares as its shell, not React's children. */
function* identify(
  node: Node,
  outlets: PaintOutlets,
  ids: Map<Node, number>,
  interned: Map<string, number>,
  ignoreGeneratedBlockIds: boolean,
  timings?: Set<Node>
): Generator<SliceYield, number> {
  const source = drawnMermaidSource(node) ?? node;
  const outlet = outlets.get(source);
  const shell = outlet?.reference?.shell ?? source;
  let children: number[] | undefined;
  const ownsChildren = opaque(source, outlet);
  if (!ownsChildren) {
    for (let child = source.firstChild; child !== null; child = child.nextSibling) {
      children ??= [];
      children.push(
        yield* identify(child, outlets, ids, interned, ignoreGeneratedBlockIds, timings)
      );
    }
  }
  let attributes: [string, string][] | undefined;
  if (shell instanceof Element) {
    for (const { name, value } of shell.attributes) {
      if (name === PAINT_TIMING) {
        // Visit these paths even in equal subtrees so an explicitly supplied marker can change.
        if (timings !== undefined) {
          for (let at: Node | null = node; at !== null && !timings.has(at); at = at.parentNode) {
            timings.add(at);
          }
        }
      } else if (
        name !== BLOCK_ID_ATTRIBUTE ||
        !ignoreGeneratedBlockIds ||
        shell.hasAttribute("data-proof-block-type")
      ) {
        // Parsing plain Markdown mints fresh IDs. Stored and typed block IDs can be link targets.
        attributes ??= [];
        attributes.push([name, value]);
      }
    }
  }
  const key = JSON.stringify([
    shell.nodeType,
    shell.nodeName,
    shell.nodeValue,
    attributes?.sort(),
    outlet?.reference?.words,
    outlet?.reference?.address,
    ownsChildren,
    children,
  ]);
  let id = interned.get(key);
  if (id === undefined) {
    id = interned.size;
    interned.set(key, id);
  }
  ids.set(node, id);
  yield;
  return id;
}

/** Count just enough to decide whether a subtree can be attached as one piece. */
function nodeCount(node: Node, limit: number): number {
  let count = 1;
  for (let child = node.firstChild; child !== null && count < limit; child = child.nextSibling) {
    count += nodeCount(child, limit - count);
  }
  return count;
}

/** Put the detached paint into the page. Match equal siblings before pairing compatible shells.
 * Move retained nodes into their new order in place. Undo only actual page writes, so cancelling
 * a batch never removes and restores an untouched node. */
export function* reconcileMarkdown(
  root: HTMLElement,
  draft: HTMLElement,
  previous: PaintOutlets | undefined,
  next: PaintOutlets,
  openMermaid: Node | undefined,
  batchLimit: number,
  ignoreGeneratedBlockIds: boolean
): Generator<SliceYield, ReadonlyMap<Node, Node>> {
  const outlets = new Map<Node, Node>();
  const ids = new Map<Node, number>();
  const timings = new Set<Node>();
  const undo: (() => void)[] = [];
  let left = batchLimit;

  function* spent(count: number): Generator<SliceYield> {
    left -= count;
    if (left <= 0) {
      left = batchLimit;
      yield "page";
    }
  }

  function* attach(parent: Node, node: ChildNode, before: Node | null): Generator<SliceYield> {
    const size = batchLimit === Infinity ? 1 : nodeCount(node, batchLimit + 1);
    if (size <= batchLimit) {
      parent.insertBefore(node, before);
      undo.push(() => node.remove());
      yield* spent(size);
      return;
    }
    // Attach only the shell; putting the whole subtree in at once defeats the layout batch.
    const waiting = document.createDocumentFragment();
    while (node.firstChild !== null) waiting.appendChild(node.firstChild);
    parent.insertBefore(node, before);
    undo.push(() => node.remove());
    yield* spent(1);
    while (waiting.firstChild !== null) yield* attach(node, waiting.firstChild, null);
  }

  function* remove(parent: Node, node: ChildNode): Generator<SliceYield> {
    let size = batchLimit === Infinity ? 1 : nodeCount(node, batchLimit + 1);
    // Never take apart a portal or a drawn figure, even when the whole thing is being removed.
    if (
      size > batchLimit &&
      !opaque(node, previous?.get(node)) &&
      drawnMermaidSource(node) === undefined
    ) {
      while (node.firstChild !== null) yield* remove(node, node.firstChild);
      size = 1;
    }
    const after = node.nextSibling;
    node.remove();
    undo.push(() => parent.insertBefore(node, after));
    yield* spent(size);
  }

  function* move(parent: Node, node: ChildNode, before: Node | null): Generator<SliceYield> {
    const size = batchLimit === Infinity ? 1 : nodeCount(node, batchLimit);
    // A live subtree moves intact, so give a large move its own layout batch.
    if (size > left) {
      left = batchLimit;
      yield "page";
    }
    const after = node.nextSibling;
    parent.insertBefore(node, before);
    undo.push(() => parent.insertBefore(node, after));
    yield* spent(size);
  }

  function setAttribute(node: Element, name: string, value: string | null): number {
    const write = (nextValue: string | null): void => {
      if (nextValue === null) node.removeAttribute(name);
      else node.setAttribute(name, nextValue);
    };
    const held = node.getAttribute(name);
    if (held === value) return 0;
    write(value);
    undo.push(() => write(held));
    return 1;
  }

  function kind(node: Node, outlets: PaintOutlets | undefined): string {
    const source = drawnMermaidSource(node) ?? node;
    const outlet = outlets?.get(source);
    if (!opaque(source, outlet) && outlet?.reference === undefined) return source.nodeName;
    return `${source.nodeName}:${opaque(source, outlet)}:${outlet?.reference?.address ?? ""}`;
  }

  function* patch(parent: Node, live: ChildNode, fresh: ChildNode): Generator<SliceYield> {
    const diagram = drawnMermaidSource(live);
    const before = previous?.get(live);
    const after = next.get(fresh);
    const equal = ids.get(live) === ids.get(fresh);
    if (diagram !== undefined && equal && fresh !== openMermaid) return;
    if (diagram !== undefined) {
      const following = live.nextSibling;
      yield* remove(parent, live);
      yield* attach(parent, fresh, following);
      return;
    }
    if (after !== undefined) outlets.set(fresh, live);
    if (live instanceof Element && fresh instanceof Element) {
      let writes = 0;
      const hasTiming = timings.has(fresh);
      if (hasTiming) {
        const value = fresh.getAttribute(PAINT_TIMING);
        if (value !== null) writes += setAttribute(live, PAINT_TIMING, value);
      }
      if (!equal) {
        const painted = before?.reference?.shell ?? live;
        for (let index = painted.attributes.length - 1; index >= 0; index -= 1) {
          const { name } = painted.attributes[index];
          if (name !== PAINT_TIMING && !fresh.hasAttribute(name)) {
            writes += setAttribute(live, name, null);
          }
        }
        for (const { name, value } of fresh.attributes) {
          // A reference portal may have changed href, aria-label or missing-target attributes.
          // Only a change in the detached paint, not a difference from those live values, is ours.
          if (name !== PAINT_TIMING && painted.getAttribute(name) !== value) {
            writes += setAttribute(live, name, value);
          }
        }
      }
      if (writes > 0) yield* spent(writes);
      if (
        !opaque(fresh, after) &&
        (!equal || hasTiming || next.size > 0 || openMermaid !== undefined)
      ) {
        yield* patchChildren(live, fresh);
      }
    } else if (live.nodeValue !== fresh.nodeValue) {
      const held = live.nodeValue;
      live.nodeValue = fresh.nodeValue;
      undo.push(() => {
        live.nodeValue = held;
      });
      yield* spent(1);
    }
    yield;
  }

  function* patchChildren(parent: Node, fresh: Node): Generator<SliceYield> {
    const old = Array.from(parent.childNodes);
    const incoming = Array.from(fresh.childNodes);
    let start = 0;
    let oldEnd = old.length;
    let newEnd = incoming.length;
    while (start < oldEnd && start < newEnd && ids.get(old[start]) === ids.get(incoming[start])) {
      yield* patch(parent, old[start], incoming[start]);
      start += 1;
    }
    while (
      start < oldEnd &&
      start < newEnd &&
      ids.get(old[oldEnd - 1]) === ids.get(incoming[newEnd - 1])
    ) {
      oldEnd -= 1;
      newEnd -= 1;
      yield;
    }

    let before: ChildNode | null = old[oldEnd] ?? null;
    if (start === oldEnd) {
      // No change, or only insertions. Do not build a sibling index.
      for (let at = start; at < newEnd; at += 1) yield* attach(parent, incoming[at], before);
    } else if (start === newEnd) {
      for (let at = start; at < oldEnd; at += 1) yield* remove(parent, old[at]);
    } else {
      const kept = new Map<ChildNode, ChildNode>();
      const used = new Set<ChildNode>();

      function* pair<Key>(
        keyOf: (node: Node, paint: PaintOutlets | undefined) => Key
      ): Generator<SliceYield> {
        const available = new Map<Key, ChildNode[]>();
        // Index backwards so duplicate keys pair in their original order.
        for (let at = oldEnd - 1; at >= start; at -= 1) {
          const node = old[at];
          if (!used.has(node)) {
            const key = keyOf(node, previous);
            const matches = available.get(key);
            if (matches === undefined) available.set(key, [node]);
            else matches.push(node);
          }
          yield;
        }
        for (let at = start; at < newEnd; at += 1) {
          const node = incoming[at];
          if (!kept.has(node)) {
            const match = available.get(keyOf(node, next))?.pop();
            if (match !== undefined) {
              kept.set(node, match);
              used.add(match);
            }
          }
          yield;
        }
      }

      yield* pair((node) => ids.get(node));
      if (kept.size < Math.min(oldEnd - start, newEnd - start)) {
        // A growing list can keep its old items even if a new paragraph precedes it.
        yield* pair(kind);
      }

      let firstKept: ChildNode | undefined;
      for (let at = start; at < oldEnd; at += 1) {
        const node = old[at];
        if (!used.has(node)) yield* remove(parent, node);
        else {
          firstKept ??= node;
          yield;
        }
      }
      before = firstKept ?? before;
      for (let at = start; at < newEnd; at += 1) {
        const node = incoming[at];
        const live = kept.get(node);
        if (live === undefined) yield* attach(parent, node, before);
        else {
          if (live !== before) yield* move(parent, live, before);
          before = live.nextSibling;
          yield* patch(parent, live, node);
        }
      }
    }
    while (oldEnd < old.length) yield* patch(parent, old[oldEnd++], incoming[newEnd++]);
  }

  let complete = false;
  try {
    if (previous === undefined) {
      // Pending/fallback text is not a settled Markdown paint. It must not stand beside the
      // first formatted batch, but it does come back if that first paint is cancelled.
      while (root.firstChild !== null) yield* remove(root, root.firstChild);
      while (draft.firstChild !== null) yield* attach(root, draft.firstChild, null);
    } else {
      const interned = new Map<string, number>();
      for (let node = root.firstChild; node !== null; node = node.nextSibling) {
        yield* identify(node, previous, ids, interned, ignoreGeneratedBlockIds);
      }
      for (let node = draft.firstChild; node !== null; node = node.nextSibling) {
        yield* identify(node, next, ids, interned, ignoreGeneratedBlockIds, timings);
      }
      yield* patchChildren(root, draft);
    }
    complete = true;
    return outlets;
  } finally {
    if (!complete) {
      for (let index = undo.length - 1; index >= 0; index -= 1) undo[index]();
    }
  }
}
