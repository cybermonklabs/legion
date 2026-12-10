import { nativeEditInProgress, refusesTyping } from "./textarea-edit";

/**
 * Keeps a run of typing whole, in Chromium, in a box whose ask draft another mounted box shows.
 *
 * One ask's unsent answer (`inbox/answer-drafts.ts`) or reply (`inbox/reply-drafts.ts`) can stand
 * in several boxes at once: an issue's Conversation card and its margin's Needs you card, two rows
 * of the Inbox drawer, a document's decision block and the same block in a tab kept hidden. Each
 * key typed in one box writes the value of every other, and Chromium ends the run of typing in the
 * focused box at each such write, so one undo takes back one character where a plain textarea
 * takes back the run. Firefox and WebKit keep the run.
 *
 * Every box stays a native textarea that shows the draft as it changes, and the browser's own undo
 * is the only undo. Where the startup probe finds the split (`probeSharedDraftGuard`), a write of
 * a registered box while another box of the same draft holds the focus runs inside a `selectAll`
 * command on the focused box, whose `selectstart` the focused box cancels: the write is the plain
 * one, made at once, neither the focused box's selection nor the focus moves, and Chromium keeps
 * the run (`writeBox`). A deletion in the focused box empties the other boxes inside the same
 * command before the deletion runs, and gives them the draft back as its `input` arrives
 * (`prepareDeletion`): a deletion that empties the focused box then leaves nothing to write.
 *
 * This relies on Chromium behaviour that no standard promises. If a Chromium release changes it,
 * this row of `e2e/textarea-undo.e2e.ts` fails:
 *   ask answer shared with the margin: a typed run and a deletion to empty undo as in a plain textarea while the margin's box follows
 * A probe that stops finding the split turns the guard off, which the row's check of the boxes'
 * `SHARED_DRAFT_GUARD_ATTRIBUTE` catches; a boundary that stops keeping the run leaves the row's
 * undo unlike the plain textarea's.
 *
 * Each listener the guard adds is on a registered textarea, none on the window or the document,
 * and it handles no undo. A deletion's preparation reads whether the deletion was cancelled once
 * every listener of the focused box itself has passed it, so a cancellation on the box, in either
 * order of registration, leaves the other boxes alone. No ancestor of a registered box cancels a
 * deletion's `beforeinput` after the box's own listeners: the new issue page's row editor cancels
 * Backspace, Delete and editing chords earlier, in its `keydown` capture (`confineKey`,
 * `issue-page/node-caret.ts`), and a key cancelled there fires no `beforeinput`, so nothing is
 * prepared. An ancestor that came to cancel the `beforeinput` later would leave the other boxes
 * emptied until the deletion's timer, which gives each its text, selection, height and scroll back
 * but cannot give back the browser's undo of what was typed in it before.
 */

/** The store a shared draft is kept in: the asks' answers or their replies. */
export type SharedDraftStore = "answer" | "reply";

/** One ask's unsent draft in one store, which every box registered under it shows. */
export interface SharedDraft {
  readonly askId: string;
  readonly store: SharedDraftStore;
}

/** The attribute a registered box carries while it is registered: what the startup probe found,
 *  `on` where the guard runs and `off` where the browser keeps the run without it. */
export const SHARED_DRAFT_GUARD_ATTRIBUTE = "data-shared-draft-guard";

/** What the startup probe found. Undefined until it runs, as in a unit test, where nothing is
 *  registered. */
let guard: "on" | "off" | undefined;

/** One registered box of a draft. */
interface Box {
  readonly field: HTMLTextAreaElement;
  /** Every registered box of the draft, this one included. */
  readonly draft: Set<Box>;
  /** The box's value, read through its own `value` accessor: React's value tracker's. */
  readonly read: () => string;
  /** A write through the box's own `value` accessor, which keeps React's value tracker with it. */
  readonly write: (value: unknown) => void;
  /** An input method is composing in the box. */
  composing: boolean;
  /** The other boxes a deletion in this box emptied before it ran, until its `input` or its
   *  timer gives them the draft back. */
  emptied: Emptied | undefined;
}

/** The boxes one deletion emptied, as each stood. */
interface Emptied {
  readonly event: InputEvent;
  readonly boxes: readonly Held[];
}

/** A box as it stood before a deletion emptied it. */
interface Held {
  readonly box: Box;
  readonly direction: "backward" | "forward" | "none";
  readonly end: number;
  readonly maxHeight: string;
  readonly minHeight: string;
  readonly scrollLeft: number;
  readonly scrollTop: number;
  readonly start: number;
  readonly value: string;
}

/** The registered boxes of each draft, by its store and its ask. */
const drafts = new Map<string, Set<Box>>();

/** The guard's own `selectAll` is running: a write made inside it is plain. */
let selecting = false;

/**
 * Runs once at startup, before any box is drawn, and decides whether the guard runs: in a frame
 * of its own, off screen and never focused, it types two letters into an editable region by the
 * browser's own command and undoes them, which takes back both where the browser keeps the run;
 * then it does the same with a write of a textarea of the frame between the two letters. An undo
 * that then takes back only the second letter is the split the guard is for. The frame goes
 * before the probe returns. It adds no listener, moves neither the page's focus nor its selection,
 * runs no script inside the frame, and passes the page's CSP. A browser that refuses a step of it
 * is one the guard does not run in.
 */
export function probeSharedDraftGuard(page: Document = document): void {
  guard = splitsRunOnWrite(page) ? "on" : "off";
}

function splitsRunOnWrite(page: Document): boolean {
  if (typeof page.execCommand !== "function") return false;
  const frame = page.createElement("iframe");
  frame.tabIndex = -1;
  frame.setAttribute("aria-hidden", "true");
  frame.style.cssText =
    "position:fixed;left:-10000px;top:0;width:100px;height:100px;opacity:0;pointer-events:none";
  page.body.append(frame);
  try {
    const inner = frame.contentDocument;
    const selection = inner?.getSelection() ?? null;
    if (inner === null || selection === null) return false;
    const region = inner.createElement("div");
    const peer = inner.createElement("textarea");
    inner.body.append(region, peer);
    const range = inner.createRange();
    range.selectNodeContents(region);
    range.collapse(true);
    selection.addRange(range);
    // Editable only once the caret is in it, so nothing takes the focus.
    region.contentEditable = "true";
    const kept =
      inner.execCommand("insertText", false, "a") &&
      inner.execCommand("insertText", false, "b") &&
      inner.execCommand("undo") &&
      region.textContent === "";
    if (!kept) return false;
    region.textContent = "";
    selection.collapse(region, 0);
    inner.execCommand("insertText", false, "a");
    peer.value = region.textContent ?? "";
    inner.execCommand("insertText", false, "b");
    inner.execCommand("undo");
    return region.textContent === "a";
  } catch {
    return false;
  } finally {
    frame.remove();
  }
}

/** The `value` accessor a box answers with now: React's value tracker's own, else the one its
 *  prototype holds. */
function valueAccessor(field: HTMLTextAreaElement): PropertyDescriptor | undefined {
  for (let holder: object | null = field; holder !== null; holder = Object.getPrototypeOf(holder)) {
    const found = Object.getOwnPropertyDescriptor(holder, "value");
    if (found !== undefined) return found;
  }
  return undefined;
}

/**
 * Registers `field`, a mounted textarea that shows `draft`, until the returned function is called:
 * on its unmount, or when it comes to show another draft. Only a box of an ask's unsent answer or
 * reply is registered, never one changing a recorded answer, which holds its own text. The box
 * carries `SHARED_DRAFT_GUARD_ATTRIBUTE` while registered. Where the guard runs, the box's `value`
 * accessor wraps React's own, which every write still reaches, a write of the value the box holds
 * included: `replaceInTextareaByOwner` makes one to bring React's value tracker up to a native
 * edit. Before the startup probe has run, nothing is registered.
 */
export function registerSharedDraftField(
  field: HTMLTextAreaElement,
  draft: SharedDraft
): () => void {
  if (guard === undefined) return () => {};
  field.setAttribute(SHARED_DRAFT_GUARD_ATTRIBUTE, guard);
  const unmark = () => field.removeAttribute(SHARED_DRAFT_GUARD_ATTRIBUTE);
  const accessor = guard === "on" ? valueAccessor(field) : undefined;
  const get = accessor?.get;
  const set = accessor?.set;
  if (get === undefined || set === undefined) return unmark;
  const own = Object.getOwnPropertyDescriptor(field, "value");
  const key = `${draft.store}:${draft.askId}`;
  const boxes = drafts.get(key) ?? new Set<Box>();
  drafts.set(key, boxes);
  const box: Box = {
    composing: false,
    draft: boxes,
    emptied: undefined,
    field,
    read: () => get.call(field),
    write: (value) => set.call(field, value),
  };
  boxes.add(box);
  const installed: PropertyDescriptor = {
    configurable: true,
    enumerable: accessor?.enumerable,
    get: box.read,
    set: (value: unknown) => writeBox(box, value),
  };
  Object.defineProperty(field, "value", installed);
  const prepare = (event: InputEvent) => prepareDeletion(box, event);
  const settle = () => settleDeletion(box);
  const composing = () => {
    box.composing = true;
  };
  const composed = () => {
    box.composing = false;
  };
  field.addEventListener("beforeinput", prepare, true);
  field.addEventListener("input", settle, true);
  field.addEventListener("compositionstart", composing);
  field.addEventListener("compositionend", composed);
  return () => {
    field.removeEventListener("beforeinput", prepare, true);
    field.removeEventListener("input", settle, true);
    field.removeEventListener("compositionstart", composing);
    field.removeEventListener("compositionend", composed);
    // React's own accessor goes back, unless another has been put in place over the guard's.
    if (Object.getOwnPropertyDescriptor(field, "value")?.set === installed.set) {
      if (own === undefined) Reflect.deleteProperty(field, "value");
      else Object.defineProperty(field, "value", own);
    }
    boxes.delete(box);
    if (boxes.size === 0 && drafts.get(key) === boxes) drafts.delete(key);
    unmark();
  };
}

/** The box of `box`'s draft that holds the focus and takes typing, whose run a plain write of
 *  `box` would end. Undefined where there is none, and where no command may start: inside the
 *  guard's own, inside one of the app's native edits (`nativeEditInProgress`), and while an input
 *  method composes in the focused box, whose word a command would end. A focused box that holds
 *  nothing has nothing to select, so a plain write is all there is. */
function typingBox(box: Box): Box | undefined {
  if (selecting || nativeEditInProgress()) return undefined;
  const focused = box.field.ownerDocument.activeElement;
  for (const other of box.draft) {
    if (other === box || other.field !== focused) continue;
    return other.composing || other.read() === "" || refusesTyping(other.field) ? undefined : other;
  }
  return undefined;
}

/**
 * A write of `box`'s value, as React makes it when the draft changes. While another box of the
 * draft is typed in (`typingBox`), the write is made inside a `selectAll` command on that box,
 * from that box's own `selectstart`, which it cancels and stops there, so neither its selection
 * nor the focus moves. Every other write, and a write the command did not reach, is the plain one,
 * which nothing above the box is asked to make. Either way it goes through React's own accessor,
 * so it moves the box's selection and scroll as a plain write does.
 */
function writeBox(box: Box, value: unknown): void {
  const typing = box.read() === value ? undefined : typingBox(box);
  if (typing === undefined) {
    box.write(value);
    return;
  }
  const source = typing.field;
  let written = false;
  const write = (event: Event) => {
    event.preventDefault();
    event.stopImmediatePropagation();
    box.write(value);
    written = true;
  };
  source.addEventListener("selectstart", write, true);
  selecting = true;
  try {
    source.ownerDocument.execCommand("selectAll", false);
  } finally {
    selecting = false;
    source.removeEventListener("selectstart", write, true);
  }
  if (!written) box.write(value);
}

function hold(box: Box): Held {
  const { field } = box;
  return {
    box,
    direction: field.selectionDirection,
    end: field.selectionEnd,
    maxHeight: field.style.maxHeight,
    minHeight: field.style.minHeight,
    scrollLeft: field.scrollLeft,
    scrollTop: field.scrollTop,
    start: field.selectionStart,
    value: box.read(),
  };
}

/** Gives an emptied box back the height it was held at and both its scroll positions. */
function restoreGeometry({
  box: { field },
  maxHeight,
  minHeight,
  scrollLeft,
  scrollTop,
}: Held): void {
  field.style.minHeight = minHeight;
  field.style.maxHeight = maxHeight;
  // The textarea's own scroll box, given back where it stood before the deletion emptied it: a
  // box no place-keeping of the page watches, whose text alone it moves.
  field.scrollTop = scrollTop;
  field.scrollLeft = scrollLeft;
}

/**
 * Before a deletion the reader makes in `box` runs, empties each other box of the draft that holds
 * text (`writeBox`), so a deletion that empties `box` leaves those boxes nothing to write while
 * `box` holds nothing to select. A deletion with nothing to delete - at the start going back, at
 * the end going forward - is left alone, as is one made in a composition. The boxes are emptied
 * only once every listener of `box` itself has passed the deletion, and only where none cancelled
 * it, the focus and the selection are where they were, and `box` takes typing. Each emptied box
 * keeps its height while it is empty. Its `input` gives each the draft (`settleDeletion`); where
 * none comes - the deletion made no edit, or something cancelled it afterwards - the timer gives
 * each back its text and selection. Either way each box gets its height and both scroll positions
 * back.
 */
function prepareDeletion(box: Box, event: InputEvent): void {
  const { field } = box;
  if (box.draft.size < 2 || !event.isTrusted || event.isComposing || box.composing) return;
  if (!event.inputType.startsWith("delete")) return;
  const value = box.read();
  if (value === "") return;
  const { selectionEnd: end, selectionStart: start } = field;
  if (
    start === end &&
    ((event.inputType.endsWith("Backward") && start === 0) ||
      (event.inputType.endsWith("Forward") && end === value.length))
  ) {
    return;
  }
  // Added during the dispatch at `box`, after every listener `box` already holds, so it reads
  // whether any of them cancelled the deletion.
  const passed = (last: InputEvent) => {
    field.removeEventListener("beforeinput", passed);
    if (
      last !== event ||
      event.defaultPrevented ||
      field.ownerDocument.activeElement !== field ||
      box.read() !== value ||
      field.selectionStart !== start ||
      field.selectionEnd !== end ||
      refusesTyping(field)
    ) {
      return;
    }
    const held = [...box.draft].filter((other) => other !== box && other.read() !== "").map(hold);
    if (held.length === 0) return;
    box.emptied = { boxes: held, event };
    // Every height is read before any is written, so no write forces a layout before a read.
    const heights = held.map(({ box: other }) => ({
      field: other.field,
      height: `${other.field.getBoundingClientRect().height}px`,
    }));
    for (const { field: other, height } of heights) {
      other.style.minHeight = height;
      other.style.maxHeight = height;
    }
    for (const { box: other } of held) other.field.value = "";
  };
  field.addEventListener("beforeinput", passed);
  setTimeout(() => {
    field.removeEventListener("beforeinput", passed);
    const emptied = box.emptied;
    if (emptied?.event !== event) return;
    box.emptied = undefined;
    for (const each of emptied.boxes) {
      if (each.box.read() === "") {
        each.box.field.value = each.value;
        each.box.field.setSelectionRange(each.start, each.end, each.direction);
      }
      restoreGeometry(each);
    }
  }, 0);
}

/** A deletion's `input`, at `box` before anything above it: each box the deletion emptied takes
 *  the draft as the deletion left it, and its height and scroll back. */
function settleDeletion(box: Box): void {
  const emptied = box.emptied;
  if (emptied === undefined) return;
  box.emptied = undefined;
  for (const each of emptied.boxes) {
    each.box.field.value = box.read();
    restoreGeometry(each);
  }
}
