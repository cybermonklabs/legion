import type { DocumentJSON, EarlyInput } from "@legion/proof-editor";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import {
  type EditorReferences,
  type OfferedReference,
  type ReferenceTitles,
  readsReferences,
  textblockCandidates,
} from "@legion/proof-editor/reference-titles";
import {
  type ClipboardEvent as ReactClipboardEvent,
  type ComponentProps,
  createElement,
  type FocusEvent as ReactFocusEvent,
  type KeyboardEvent as ReactKeyboardEvent,
  type MouseEvent as ReactMouseEvent,
  type PointerEvent as ReactPointerEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { dispatchHrefOf } from "../doc/document-references";
import { scanReferences } from "../doc/drawn-titles";
import type { EditorHandle } from "../doc/editor";
import { isPlainClick } from "../refs/picture-lightbox";
import { drawnTree } from "../refs/task-comments";
import type { PaintMarkdown } from "../refs/useRenderedMarkdown";
import {
  type DescriptionEntrance,
  descriptionPaint,
  PriorityDescription,
} from "./PriorityDescription";

const NO_OFFERS: readonly OfferedReference[] = [];
const TASK_BOX = "input[data-task-checkbox]";
const LIVE_EDITOR = '[contenteditable="true"]';
const MOVED_PX = 4;
const SHORTCUT_KEY = /^[\x20-\x7e]$/;

type Spot = { readonly left: number; readonly top: number };

type Step =
  | { readonly kind: "caret"; readonly at: Spot }
  | { readonly kind: "range"; readonly anchor: Spot; readonly head: Spot }
  | { readonly kind: "block"; readonly at: Spot }
  | { readonly kind: "task"; readonly index: number }
  | Extract<EarlyInput, { readonly kind: "text" | "paste" | "key" }>;

type View = EditorHandle["view"];

function offeredIn(
  tree: ProseMirrorNode,
  previous: readonly OfferedReference[]
): readonly OfferedReference[] {
  const offered = new Map<string, OfferedReference>();
  tree.descendants((block) => {
    if (!block.isTextblock) return true;
    if (readsReferences(block)) {
      for (const { key, mention } of textblockCandidates(block, scanReferences)) {
        offered.set(`${mention ? 1 : 0}${key}`, { key, mention });
      }
    }
    return false;
  });
  const keys = [...offered.values()].sort((left, right) =>
    left.key === right.key
      ? Number(left.mention) - Number(right.mention)
      : left.key < right.key
        ? -1
        : 1
  );
  const same =
    keys.length === previous.length &&
    keys.every(
      (one, index) => one.key === previous[index]?.key && one.mention === previous[index]?.mention
    );
  return same ? previous : keys;
}

function drawTaskBoxes(body: ParentNode): void {
  for (const item of body.querySelectorAll<HTMLLIElement>('li[data-item-type="task"]')) {
    const checked = item.getAttribute("data-checked") === "true";
    item.classList.add(
      "proof-task-item",
      checked ? "proof-task-item-checked" : "proof-task-item-unchecked"
    );
    const box = document.createElement("input");
    box.type = "checkbox";
    box.className = "proof-task-checkbox";
    box.checked = checked;
    box.dataset.taskCheckbox = "true";
    box.setAttribute("contenteditable", "false");
    box.setAttribute("aria-label", checked ? "Mark task as incomplete" : "Mark task as complete");
    item.prepend(box);
  }
}

function characterSpot(field: HTMLElement, text: Text, offset: number): Spot {
  const end = offset >= text.length;
  const character = document.createRange();
  character.setStart(text, end ? text.length - 1 : offset);
  character.setEnd(text, end ? text.length : offset + 1);
  const { bottom, left, right, top } = character.getBoundingClientRect();
  const origin = field.getBoundingClientRect();
  return {
    left: (end ? right - 1 : left + 1) - origin.left,
    top: (top + bottom) / 2 - origin.top,
  };
}

function spotAt(field: HTMLElement, node: Node, offset: number): Spot | undefined {
  const point = document.createRange();
  point.setStart(node, offset);
  const texts = document.createTreeWalker(field, NodeFilter.SHOW_TEXT);
  let last: Text | undefined;
  for (let next = texts.nextNode(); next !== null; next = texts.nextNode()) {
    const text = next as Text;
    if (text.length === 0) continue;
    if (text === node) return characterSpot(field, text, offset);
    if (point.comparePoint(text, 0) >= 0) return characterSpot(field, text, 0);
    last = text;
  }
  return last === undefined ? undefined : characterSpot(field, last, last.length);
}

function selectedIn(field: HTMLElement): Step | undefined {
  const selection = document.getSelection();
  if (selection === null || selection.isCollapsed) return undefined;
  const { anchorNode, anchorOffset, focusNode, focusOffset } = selection;
  if (anchorNode === null || focusNode === null) return undefined;
  if (!field.contains(anchorNode) || !field.contains(focusNode)) return undefined;
  const anchor = spotAt(field, anchorNode, anchorOffset);
  const head = spotAt(field, focusNode, focusOffset);
  return anchor === undefined || head === undefined ? undefined : { anchor, head, kind: "range" };
}

function positioned(view: View, field: HTMLElement, steps: readonly Step[]): EarlyInput[] {
  const origin = field.getBoundingClientRect();
  const at = ({ left, top }: Spot) =>
    view.posAtCoords({ left: origin.left + left, top: origin.top + top })?.pos;
  const tasks: number[] = [];
  view.state.doc.descendants((node, position) => {
    if (typeof node.attrs.checked === "boolean") tasks.push(position + 1);
    return true;
  });
  const inputs: EarlyInput[] = [];
  for (const step of steps) {
    if (step.kind === "caret" || step.kind === "range") {
      const anchor = at(step.kind === "caret" ? step.at : step.anchor);
      const head = at(step.kind === "caret" ? step.at : step.head);
      if (anchor !== undefined && head !== undefined) inputs.push({ anchor, head, kind: "select" });
    } else if (step.kind === "block") {
      const position = at(step.at);
      if (position !== undefined) inputs.push({ at: position, kind: "block" });
    } else if (step.kind === "task") {
      const position = tasks[step.index];
      if (position !== undefined) inputs.push({ at: position, kind: "task" });
    } else {
      inputs.push(step);
    }
  }
  return inputs;
}

function seedFirst(
  answers: ReferenceTitles | undefined,
  seeded: ReferenceTitles | undefined
): ReferenceTitles | undefined {
  if (answers === undefined || seeded === undefined) return answers ?? seeded;
  return {
    ...answers,
    targets: { get: (key) => answers.targets.get(key) ?? seeded.targets.get(key) },
  };
}

function useDescriptionEntrance(offer: (mine: string) => void): DescriptionEntrance {
  const [requested, setRequested] = useState(false);
  const [ready, setReady] = useState(false);
  const [answers, setAnswers] = useState<EditorReferences>();
  const box = useRef<HTMLDivElement>(null);
  const pointer = useRef<{ readonly x: number; readonly y: number } | undefined>(undefined);
  const steps = useRef<Step[]>([]);
  const shown = useRef("");
  const stepsOn = useRef("");
  const inside = useRef(false);
  const keys = useRef(NO_OFFERS);
  const told = useRef<EditorReferences | undefined>(undefined);
  const offers = useRef(offer);
  offers.current = offer;

  useEffect(() => {
    if (!requested || ready) return;
    const away = (event: PointerEvent) => {
      if (!(event.target instanceof Node && box.current?.contains(event.target))) {
        inside.current = false;
      }
    };
    document.addEventListener("pointerdown", away, true);
    return () => document.removeEventListener("pointerdown", away, true);
  }, [ready, requested]);

  const references = useMemo(
    () => ({
      setReferences(next: EditorReferences | null) {
        told.current = next ?? undefined;
        if (next === null) return;
        setAnswers(next);
        next.onKeys(keys.current);
      },
    }),
    []
  );

  const paint = useCallback(
    (seeded: ReferenceTitles | undefined): PaintMarkdown => {
      const draw = descriptionPaint(seedFirst(answers, seeded));
      return (element, parsed, engine, taskComments) => {
        const offered = offeredIn(drawnTree(parsed, taskComments), keys.current);
        if (offered !== keys.current) {
          keys.current = offered;
          told.current?.onKeys(offered);
        }
        draw(element, parsed, engine, taskComments, drawTaskBoxes);
      };
    },
    [answers]
  );

  const onReveal = useCallback((handle: EditorHandle, drawn: string) => {
    const field = box.current;
    const active = document.activeElement;
    const kept =
      field !== null &&
      (field.contains(active) || (inside.current && (active === null || active === document.body)));
    const taken = steps.current;
    steps.current = [];
    if (field !== null && taken.length > 0 && handle.view.editable) {
      if (stepsOn.current === drawn) {
        handle.replayEarlyInput(positioned(handle.view, field, taken));
      } else {
        const theirs = handle.view.state.doc.toJSON() as DocumentJSON;
        const theirText = handle.getMarkdown();
        handle.setMarkdown(stepsOn.current);
        handle.replayEarlyInput(positioned(handle.view, field, taken));
        const mine = handle.getMarkdown();
        handle.setDocumentJSON(theirs);
        if (mine !== theirText) offers.current(mine);
      }
    }
    if (kept) handle.view.focus();
    setReady(true);
  }, []);

  const take = (step: Step) => {
    const taken = steps.current;
    if (taken.length === 0) stepsOn.current = shown.current;
    const last = taken.at(-1);
    const aims = (one: Step | undefined) =>
      one?.kind === "caret" || one?.kind === "range" || one?.kind === "block";
    if (aims(step) && aims(last)) taken[taken.length - 1] = step;
    else if (step.kind === "text" && last?.kind === "text") {
      taken[taken.length - 1] = { kind: "text", text: last.text + step.text };
    } else taken.push(step);
    setRequested(true);
  };

  const takeSelected = (selected: Step | undefined) => {
    if (selected === undefined) return;
    take(selected);
    document.getSelection()?.collapseToEnd();
  };

  const field: DescriptionEntrance["field"] = ({ describedBy, description, label, writes }) => {
    shown.current = description;
    if (ready) return undefined;
    return {
      "aria-busy": requested || undefined,
      "aria-describedby": describedBy,
      "aria-label": label,
      "aria-multiline": true,
      "aria-readonly": !writes || undefined,
      onBlurCapture: ({ currentTarget, relatedTarget }: ReactFocusEvent<HTMLDivElement>) => {
        if (relatedTarget instanceof Node && !currentTarget.contains(relatedTarget)) {
          inside.current = false;
          pointer.current = undefined;
        }
      },
      onClickCapture: (event: ReactMouseEvent<HTMLDivElement>) => {
        const start = pointer.current;
        pointer.current = undefined;
        const { clientX, clientY, currentTarget, nativeEvent, target } = event;
        if (nativeEvent.button !== 0 || !(target instanceof Element)) return;
        if (target.closest(LIVE_EDITOR) !== null) return;
        const task = target.closest<HTMLInputElement>(TASK_BOX);
        if (task !== null) event.preventDefault();
        const link = task === null ? target.closest<HTMLAnchorElement>("a[href]") : null;
        if (!writes) {
          if (link !== null && dispatchHrefOf(link) === null && isPlainClick(nativeEvent)) {
            event.preventDefault();
            window.open(link.href, "_blank", "noopener,noreferrer");
          }
          return;
        }
        if (start !== undefined && Math.hypot(clientX - start.x, clientY - start.y) >= MOVED_PX) {
          return;
        }
        if (link !== null) {
          const opens = nativeEvent.ctrlKey || nativeEvent.metaKey || nativeEvent.detail === 0;
          if (dispatchHrefOf(link) !== null || opens) return;
          event.preventDefault();
        } else if (task === null && target.closest("button") !== null) {
          return;
        }
        const origin = currentTarget.getBoundingClientRect();
        const spot = (x: number, y: number) => ({ left: x - origin.left, top: y - origin.top });
        if (task !== null) {
          const drawn = [...currentTarget.querySelectorAll(TASK_BOX)].filter(
            (one) => one.closest(LIVE_EDITOR) === null
          );
          take({ index: drawn.indexOf(task), kind: "task" });
        } else if (nativeEvent.detail >= 3) {
          take({ at: spot(clientX, clientY), kind: "block" });
        } else {
          const word = nativeEvent.detail === 2 ? selectedIn(currentTarget) : undefined;
          take(word ?? { at: spot(clientX, clientY), kind: "caret" });
        }
        currentTarget.focus({ preventScroll: true });
      },
      onFocus: (event: ReactFocusEvent<HTMLDivElement>) => {
        inside.current = true;
        if (writes && event.target === event.currentTarget && pointer.current === undefined) {
          setRequested(true);
        }
      },
      onKeyDown: (event: ReactKeyboardEvent<HTMLDivElement>) => {
        const { altKey, ctrlKey, currentTarget, key, metaKey, nativeEvent, shiftKey, target } =
          event;
        if (!writes || target !== currentTarget || metaKey || (ctrlKey && !altKey)) return;
        if (altKey && !ctrlKey && SHORTCUT_KEY.test(key)) return;
        if (nativeEvent.isComposing || key === "Dead" || key === "Process") {
          setRequested(true);
          return;
        }
        const selected = selectedIn(currentTarget);
        if (key === "Enter" && !requested && selected === undefined) {
          event.preventDefault();
          setRequested(true);
        } else if (key === "Enter" || key === "Backspace" || key === "Delete") {
          event.preventDefault();
          takeSelected(selected);
          take({ key, kind: "key", shiftKey });
        } else if ([...key].length === 1) {
          event.preventDefault();
          takeSelected(selected);
          take({ kind: "text", text: key });
        }
      },
      onPaste: (event: ReactClipboardEvent<HTMLDivElement>) => {
        const { clipboardData, currentTarget, target } = event;
        if (!writes || (target instanceof Element && target.closest(LIVE_EDITOR) !== null)) return;
        event.preventDefault();
        takeSelected(selectedIn(currentTarget));
        const html = clipboardData.getData("text/html");
        take({ html, kind: "paste", text: clipboardData.getData("text/plain") });
      },
      onPointerDownCapture: ({ button, clientX, clientY }: ReactPointerEvent<HTMLDivElement>) => {
        inside.current = true;
        pointer.current = button === 0 ? { x: clientX, y: clientY } : undefined;
      },
      ref: box,
      role: "textbox",
      style: requested ? { cursor: "progress" } : undefined,
      tabIndex: writes ? 0 : undefined,
    };
  };

  return { field, onReveal, paint, references, requested };
}

/** The priority page's description: its editor arrives when the reader starts to edit. */
export function PriorityDescriptionOnDemand(
  props: Omit<ComponentProps<typeof PriorityDescription>, "entrance">
): ReactNode {
  const { kept, onKeptChange } = props;
  const entrance = useDescriptionEntrance((mine) => onKeptChange?.([...(kept ?? []), mine]));
  return createElement(PriorityDescription, { ...props, entrance });
}
