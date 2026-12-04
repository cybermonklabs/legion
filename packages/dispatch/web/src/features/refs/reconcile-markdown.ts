import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { TYPED_BLOCK_TYPE_ATTRIBUTE } from "../doc/typed-block-drawing";
import { drawnMermaidSource } from "./mermaid-diagrams";

/** `"page"` ends the task so the browser can lay out the batch just written. `undefined`
 *  lets the scheduler decide when to yield based on the time spent in the task. */
export type SliceYield = "page" | undefined;

/** The small part of a paint the DOM cannot describe after a portal takes over. */
export interface PaintOutlet {
  opaque?: boolean;
  reference?: { readonly address: string; readonly words: string };
}

export type PaintOutlets = ReadonlyMap<HTMLElement, PaintOutlet>;

// Element Timing instrumentation can mark a node after the Markdown paint.
const PAINT_TIMING = "elementtiming";

/** Keep only authored values, never live attribute edits by portals or row focus management. */
const authoredAttributes = new WeakMap<Element, ReadonlyMap<string, string>>();

function rememberAttributes(node: Element): void {
  let attributes: Map<string, string> | undefined;
  for (const { name, value } of node.attributes) {
    if (name === PAINT_TIMING) continue;
    attributes ??= new Map();
    attributes.set(name, value);
  }
  if (attributes !== undefined) authoredAttributes.set(node, attributes);
}

function outletOf(node: Node, outlets: PaintOutlets | undefined): PaintOutlet | undefined {
  return node instanceof HTMLElement ? outlets?.get(node) : undefined;
}

/** Assigns equal detached and live subtrees the same ID, without reading HTML back from either.
 * A drawn diagram compares as its source; a portal compares without React's children. */
function* identify(
  node: Node,
  outlets: PaintOutlets,
  ids: Map<Node, number>,
  interned: Map<string, number>,
  ignoreGeneratedBlockIds: boolean,
  timings?: Set<Node>
): Generator<SliceYield, number> {
  const source = drawnMermaidSource(node) ?? node;
  const outlet = outletOf(source, outlets);
  let children: number[] | undefined;
  const ownsChildren = outlet?.opaque === true;
  if (!ownsChildren) {
    for (let child = source.firstChild; child !== null; child = child.nextSibling) {
      children ??= [];
      children.push(
        yield* identify(child, outlets, ids, interned, ignoreGeneratedBlockIds, timings)
      );
    }
  }
  let attributes: [string, string][] | undefined;
  if (source instanceof Element) {
    if (timings !== undefined) {
      rememberAttributes(source);
      if (source.hasAttribute(PAINT_TIMING)) {
        // Visit equal subtrees too when the new paint explicitly supplies a timing marker.
        for (let at: Node | null = node; at !== null && !timings.has(at); at = at.parentNode) {
          timings.add(at);
        }
      }
    }
    const authored = authoredAttributes.get(source);
    if (authored !== undefined) {
      // Parsing plain Markdown mints fresh IDs. Stored and typed block IDs can be link targets.
      const ignoreId = ignoreGeneratedBlockIds && !authored.has(TYPED_BLOCK_TYPE_ATTRIBUTE);
      for (const attribute of authored) {
        if (ignoreId && attribute[0] === BLOCK_ID_ATTRIBUTE) continue;
        attributes ??= [];
        attributes.push(attribute);
      }
    }
  }
  const key = JSON.stringify([
    source.nodeType,
    source.nodeName,
    source.nodeValue,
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
): Generator<SliceYield, ReadonlyMap<HTMLElement, HTMLElement>> {
  const outlets = new Map<HTMLElement, HTMLElement>();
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

  // A first paint needs no identity pass. Remember attributes only as nodes reach the page.
  function rememberSubtree(node: Node): void {
    if (node instanceof Element) rememberAttributes(node);
    for (let child = node.firstChild; child !== null; child = child.nextSibling) {
      rememberSubtree(child);
    }
  }

  function* attach(parent: Node, node: ChildNode, before: Node | null): Generator<SliceYield> {
    const size = batchLimit === Infinity ? 1 : nodeCount(node, batchLimit + 1);
    if (size <= batchLimit) {
      if (previous === undefined) rememberSubtree(node);
      parent.insertBefore(node, before);
      undo.push(() => node.remove());
      yield* spent(size);
      return;
    }
    // Attach only the shell; putting the whole subtree in at once defeats the layout batch.
    const waiting = document.createDocumentFragment();
    while (node.firstChild !== null) waiting.appendChild(node.firstChild);
    if (previous === undefined && node instanceof Element) rememberAttributes(node);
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
      outletOf(node, previous)?.opaque !== true &&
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
    const outlet = outletOf(source, outlets);
    if (outlet?.opaque !== true && outlet?.reference === undefined) return source.nodeName;
    return `${source.nodeName}:${outlet.opaque === true}:${outlet.reference?.address ?? ""}`;
  }

  function* patch(parent: Node, live: ChildNode, fresh: ChildNode): Generator<SliceYield> {
    const diagram = drawnMermaidSource(live);
    const equal = ids.get(live) === ids.get(fresh);
    if (diagram !== undefined && equal && fresh !== openMermaid) return;
    if (diagram !== undefined) {
      const following = live.nextSibling;
      yield* remove(parent, live);
      yield* attach(parent, fresh, following);
      return;
    }
    const outlet = outletOf(fresh, next);
    if (outlet !== undefined) {
      if (!(fresh instanceof HTMLElement && live instanceof HTMLElement)) {
        throw new Error("A Markdown outlet matched a node that is not an HTML element.");
      }
      outlets.set(fresh, live);
    }
    if (live instanceof Element && fresh instanceof Element) {
      let writes = 0;
      const hasTiming = timings.has(fresh);
      if (hasTiming) {
        const value = fresh.getAttribute(PAINT_TIMING);
        if (value !== null) writes += setAttribute(live, PAINT_TIMING, value);
      }
      if (!equal) {
        const painted = authoredAttributes.get(live);
        const incoming = authoredAttributes.get(fresh);
        let changed = false;
        if (painted !== undefined) {
          for (const name of painted.keys()) {
            if (!incoming?.has(name)) {
              changed = true;
              writes += setAttribute(live, name, null);
            }
          }
        }
        if (incoming !== undefined) {
          for (const [name, value] of incoming) {
            if (painted?.get(name) !== value) {
              changed = true;
              writes += setAttribute(live, name, value);
            }
          }
        }
        if (changed) {
          if (incoming === undefined) authoredAttributes.delete(live);
          else authoredAttributes.set(live, incoming);
          undo.push(() => {
            if (painted === undefined) authoredAttributes.delete(live);
            else authoredAttributes.set(live, painted);
          });
        }
      }
      if (writes > 0) yield* spent(writes);
      if (
        outlet?.opaque !== true &&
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

      function* pairSharedChildren<Key extends number | string>(
        evidence: (shell: Node, paint: PaintOutlets | undefined) => Generator<Key | undefined>
      ): Generator<SliceYield> {
        const maxScoredShells = 8;
        const byKind = new Map<string, Map<Key, ChildNode[]>>();
        let common: Set<ChildNode[]> | undefined;
        // Rare evidence scores each candidate. Common evidence keeps an ordered queue instead.
        for (let at = oldEnd - 1; at >= start; at -= 1) {
          const live = old[at];
          if (used.has(live)) continue;
          const shell = kind(live, previous);
          for (const id of evidence(live, previous)) {
            if (id !== undefined) {
              let index = byKind.get(shell);
              if (index === undefined) {
                index = new Map();
                byKind.set(shell, index);
              }
              const matches = index.get(id);
              if (matches === undefined) index.set(id, [live]);
              else if (matches.at(-1) !== live) {
                matches.push(live);
                if (matches.length === maxScoredShells + 1) {
                  common ??= new Set();
                  common.add(matches);
                }
              }
            }
            yield;
          }
          yield;
        }

        const byScore = new Map<number, [ChildNode, ChildNode][]>();
        for (let at = start; at < newEnd; at += 1) {
          const fresh = incoming[at];
          if (kept.has(fresh)) continue;
          const index = byKind.get(kind(fresh, next));
          if (index !== undefined) {
            const seen = new Set<Key>();
            const scores = new Map<ChildNode, number>();
            for (const id of evidence(fresh, next)) {
              const matches = id === undefined ? undefined : index.get(id);
              if (
                id !== undefined &&
                matches !== undefined &&
                matches.length <= maxScoredShells &&
                !seen.has(id)
              ) {
                seen.add(id);
                // Score in old order, the same order in which the queues are drained.
                for (let i = matches.length - 1; i >= 0; i -= 1) {
                  const live = matches[i];
                  scores.set(live, (scores.get(live) ?? 0) + 1);
                }
              }
              yield;
            }
            for (const [live, score] of scores) {
              const pairs = byScore.get(score);
              if (pairs === undefined) byScore.set(score, [[fresh, live]]);
              else pairs.push([fresh, live]);
              yield;
            }
          }
          yield;
        }
        for (const [, pairs] of [...byScore].sort(([a], [b]) => b - a)) {
          for (const [fresh, live] of pairs) {
            if (!kept.has(fresh) && !used.has(live)) {
              kept.set(fresh, live);
              used.add(live);
            }
            yield;
          }
        }

        if (common === undefined) return;
        for (let at = start; at < newEnd; at += 1) {
          const fresh = incoming[at];
          const index = kept.has(fresh) ? undefined : byKind.get(kind(fresh, next));
          if (index !== undefined) {
            for (const id of evidence(fresh, next)) {
              const matches = id === undefined ? undefined : index.get(id);
              if (matches !== undefined && common.has(matches)) {
                let live = matches.pop();
                while (live !== undefined && used.has(live)) {
                  yield;
                  live = matches.pop();
                }
                if (live !== undefined) {
                  kept.set(fresh, live);
                  used.add(live);
                  break;
                }
              }
              yield;
            }
          }
          yield;
        }
      }

      function* childIds(shell: Node): Generator<number | undefined> {
        for (let child = shell.firstChild; child !== null; child = child.nextSibling) {
          yield ids.get(child);
        }
      }

      function* pairSharedDescendants(): Generator<SliceYield> {
        const paths = new Map<string, number>();
        // A descendant is useful only down the same chain of compatible shells. Intern each
        // path one step at a time so its key does not grow with the depth of the tree.
        function* descendantIds(
          shell: Node,
          paint: PaintOutlets | undefined,
          path?: number
        ): Generator<string | undefined> {
          for (let child = shell.firstChild; child !== null; child = child.nextSibling) {
            const id = ids.get(child);
            yield path === undefined || id === undefined ? undefined : `${path}:${id}`;
            const first = child.firstChild;
            if (first === null || !ids.has(first)) continue;
            const key = JSON.stringify([path, kind(child, paint)]);
            let childPath = paths.get(key);
            if (childPath === undefined) {
              childPath = paths.size;
              paths.set(key, childPath);
            }
            yield* descendantIds(child, paint, childPath);
          }
        }
        yield* pairSharedChildren(descendantIds);
      }

      yield* pair((node) => ids.get(node));
      const pairLimit = Math.min(oldEnd, newEnd) - start;
      const choiceLimit = Math.min(pairLimit, Math.max(oldEnd, newEnd) - start - 1);
      // Give unchanged children first choice, then look inside changed wrappers before pairing
      // by kind alone. If only one old and one new shell remain, kind already decides.
      if (kept.size < choiceLimit) yield* pairSharedChildren(childIds);
      if (kept.size < choiceLimit) yield* pairSharedDescendants();
      if (kept.size < pairLimit) yield* pair(kind);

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
