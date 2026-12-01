/**
 * One `MutationObserver` for each tree of the page, which keeps every box of its rows out of the
 * tab order, in place of one observer for each box: a row's words, its facts, its options and its
 * answer's choices each made one (`RowText.tsx`'s `useOutOfTabOrder`), about 500 for a large
 * issue's Conversation, which its mount made and its leave disconnected one by one; and each cut
 * statement's words of the Verification view made one more, which watches its controls' tab order
 * as well (`CutWords.tsx`'s `useCutOutOfTabOrder`).
 *
 * A box under a tree - the element of `role="tree"` a view draws its rows in - is watched by its
 * tree's observer, made with the tree's first box and disconnected with its last. It takes each
 * change under the tree to every box that holds the change's target and watches changes of its
 * kind, as that box's own observer took it: every box a change of the children under it, and a
 * box that asked for an attribute (`attributeFilter`) a change of that attribute under it. The
 * tree's observer watches each attribute some box of it asked for, from the first such box on.
 * Each box's pass runs once for the changes of one delivery, as an observer's callback runs once
 * for the records it is handed. A box takes no change made before it was watched, as its own
 * observer saw none made before it observed: as a box is watched, the changes the observer holds
 * are first handed to the boxes watched before it. A box no tree holds - a view that draws no
 * tree, a case that draws a box alone - is watched by an observer of its own, as before.
 */

/** The element a view draws its rows in. */
const TREE = '[role="tree"]';

/** What a box's watch makes and lets go of, as a `MutationObserver` of its own is made and
 *  disconnected: `RowText.tsx`'s `useOutOfTabOrder` and `CutWords.tsx`'s `useCutOutOfTabOrder`
 *  make it under that name. A box is watched with its subtree's children, and with the
 *  attributes its options name (`attributeFilter`) where they ask for attributes. */
export type TabOrderObserver = new (
  pass: () => void
) => Pick<MutationObserver, "disconnect" | "observe">;

/** The attributes a box's watch asked for, none where it asked for its children alone. */
type Watched = ReadonlySet<string>;

/** No attribute: a box that watches its children alone. */
const CHILDREN_ALONE: Watched = new Set();

/** The observer of one tree, and the boxes it watches, each with the passes it runs and the
 *  attributes each pass watches. */
class TreeWatch {
  readonly #boxes = new Map<Node, Map<() => void, Watched>>();
  #observer: MutationObserver | undefined;
  /** Every attribute the observer watches: each one a box asked for since it was made. */
  readonly #attributes = new Set<string>();
  readonly #root: Element;
  /** A box's watch on this tree (`TabOrderObserver`). */
  readonly Observer: TabOrderObserver;

  constructor(root: Element) {
    this.#root = root;
    const watch = this;
    this.Observer = class {
      readonly #pass: () => void;
      #box: Node | undefined;
      constructor(pass: () => void) {
        this.#pass = pass;
      }
      observe(box: Node, options?: MutationObserverInit): void {
        if (this.#box !== undefined) return;
        this.#box = box;
        // The attributes a box watches are the ones its options name (`attributeFilter`).
        const filter = options?.attributeFilter;
        watch.add(box, this.#pass, filter === undefined ? CHILDREN_ALONE : new Set(filter));
      }
      disconnect(): void {
        if (this.#box === undefined) return;
        watch.remove(this.#box, this.#pass);
        this.#box = undefined;
      }
    };
  }

  /** Watches `box`, whose pass is `pass`, from now on, with the attributes `watched` names. */
  add(box: Node, pass: () => void, watched: Watched): void {
    const made = this.#observer === undefined;
    const observer = this.#observer ?? new MutationObserver((records) => this.#hand(records));
    this.#observer = observer;
    if (!made) this.#hand(observer.takeRecords());
    const asked = this.#attributes.size;
    for (const attribute of watched) this.#attributes.add(attribute);
    // Watched with the tree's first box, and again with every attribute that box or a later one
    // asks for first: watching a node again changes what is watched and keeps the observer.
    if (made || this.#attributes.size > asked) {
      observer.observe(this.#root, {
        childList: true,
        subtree: true,
        ...(this.#attributes.size === 0
          ? {}
          : { attributeFilter: [...this.#attributes], attributes: true }),
      });
    }
    const passes = this.#boxes.get(box);
    if (passes === undefined) this.#boxes.set(box, new Map([[pass, watched]]));
    else passes.set(pass, watched);
  }

  /** Lets go of `box`'s `pass`, and of the tree's observer with its last box, which drops what
   *  it held, as each box's own observer dropped its records as it was disconnected. */
  remove(box: Node, pass: () => void): void {
    const passes = this.#boxes.get(box);
    passes?.delete(pass);
    if (passes?.size === 0) this.#boxes.delete(box);
    if (this.#boxes.size > 0) return;
    this.#observer?.disconnect();
    this.#observer = undefined;
    this.#attributes.clear();
  }

  /** Runs, once each, the passes of every box that holds a target of `records` and watches the
   *  record's kind: a change of children, or one of the attributes the pass watches. */
  #hand(records: readonly MutationRecord[]): void {
    const due = new Set<() => void>();
    for (const record of records) {
      const attribute = record.type === "attributes" ? record.attributeName : undefined;
      for (let node: Node | null = record.target; node !== null && node !== this.#root; ) {
        for (const [pass, watched] of this.#boxes.get(node) ?? []) {
          if (attribute === undefined || (attribute !== null && watched.has(attribute))) {
            due.add(pass);
          }
        }
        node = node.parentNode;
      }
    }
    for (const pass of due) pass();
  }
}

/** Each tree's watch, made with the first box watched under it. */
const watches = new WeakMap<Element, TreeWatch>();

/** What `box`'s watch is made with (`TabOrderObserver`): its tree's observer where a tree holds
 *  it, else a `MutationObserver` of its own. */
export function tabOrderObserver(box: Element): TabOrderObserver {
  const root = box.parentElement?.closest(TREE) ?? null;
  if (root === null) return globalThis.MutationObserver;
  let watch = watches.get(root);
  if (watch === undefined) {
    watch = new TreeWatch(root);
    watches.set(root, watch);
  }
  return watch.Observer;
}
