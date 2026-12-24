import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import type { DocumentJSON, TextSelection, YDoc } from "@legion/proof-editor";
import "@legion/proof-editor/style.css";
import type { ProseMirrorNode } from "@legion/proof-editor/display";
import {
  drawReferenceTitle,
  type ReferenceTarget as EditorReferenceTarget,
  type OfferedReference,
  type ReferenceTitles,
  readsReferences,
  serializeWithTitles,
  textblockCandidates,
} from "@legion/proof-editor/reference-titles";
import { replaceEqualDeep, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type FocusEvent as ReactFocusEvent,
  type KeyboardEvent as ReactKeyboardEvent,
  type MouseEvent as ReactMouseEvent,
  type ReactNode,
  type PointerEvent as ReactPointerEvent,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { whoAmIQuery } from "../../api/queries";
import type { DisplayTree, ReferenceTarget } from "../../api/types";
import { hasFocusVisibleRing, textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, dangerText } from "../../theme/shell-classes";
import { colorForLogin } from "../doc/connection";
import { DocumentRefPicker } from "../doc/DocumentRefPicker";
import { DocumentReferences, useReferenceClick } from "../doc/document-references";
import { scanReferences } from "../doc/drawn-titles";
import { createDoc, type EditorHandle } from "../doc/editor";
import { EDITOR_BOXES } from "../doc/editor-attributes";
import { DocumentRuntime } from "../doc/runtime";
import { compiledBlockSchema } from "../doc/schema";
import { MarkdownBody, markFirstTextBlock } from "../refs/MarkdownBody";
import { ReadTogether } from "../refs/reference-reads-together";
import { watchPicturePath } from "../refs/reference-target";
import { drawnTree, WHOLE_TEXT } from "../refs/task-comments";
import type { PaintMarkdown } from "../refs/useRenderedMarkdown";
import { referenceSeed } from "./description-titles";
import {
  answered,
  arrival,
  NOTHING_KEPT,
  type SentText,
  usedOn,
  type WriteAnswer,
} from "./field-arrival";
import { ChangedMeanwhile, SAVE_AFTER_MS } from "./InPlaceField";

const NONE_WRITTEN = "No description is written.";
const DESCRIPTION_BOX = dispatchWritingBox("priority-description", "priority-description");
const NOT_MARKDOWN =
  "Dispatch cannot read this description as markdown, so it cannot be edited on this page.";
const NO_OFFERS: readonly OfferedReference[] = [];
const TASK_BOX = "input[data-task-checkbox]";
const MOVED_PX = 4;

function editorBoxes(body: ReactNode): ReactNode {
  return (
    <div className={EDITOR_BOXES.root}>
      <div className={EDITOR_BOXES.container}>{body}</div>
    </div>
  );
}

function offeredIn(tree: ProseMirrorNode): readonly OfferedReference[] {
  const offered = new Map<string, OfferedReference>();
  tree.descendants((block) => {
    if (!block.isTextblock) return true;
    if (readsReferences(block)) {
      for (const { key, mention } of textblockCandidates(block, scanReferences)) {
        offered.set(`${mention}:${key}`, { key, mention });
      }
    }
    return false;
  });
  return [...offered.values()];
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

function descriptionPaint(
  titles: ReferenceTitles | undefined,
  offer: ((keys: readonly OfferedReference[]) => void) | undefined
): PaintMarkdown {
  return (element, parsed, { renderSpec, serializer }, taskComments) => {
    const tree = drawnTree(parsed, taskComments);
    offer?.(offeredIn(tree));
    let bodyFragment: DocumentFragment;
    if (titles === undefined) {
      bodyFragment = document.createDocumentFragment();
      serializer.serializeFragment(tree.content, undefined, bodyFragment);
    } else {
      const slots: [HTMLElement, EditorReferenceTarget][] = [];
      bodyFragment = serializeWithTitles(
        tree,
        serializer,
        renderSpec,
        titles,
        document,
        (target) => {
          const slot = document.createElement("span");
          slots.push([slot, target]);
          return slot;
        }
      );
      for (const [slot, target] of slots) {
        slot.replaceWith(drawReferenceTitle(document, target, titles.statusMark));
      }
    }
    drawTaskBoxes(bodyFragment);
    element.replaceChildren(bodyFragment);
    markFirstTextBlock(element, element.getAttribute("elementtiming"));
  };
}

type Press = { readonly left: number; readonly top: number } | { readonly task: number };

function handOver(
  view: EditorHandle["view"],
  box: HTMLElement,
  at: Press | undefined,
  typed: string
): void {
  if (!view.editable) return;
  if (at !== undefined && "task" in at) {
    view.dom.querySelectorAll<HTMLInputElement>(TASK_BOX)[at.task]?.click();
  } else if (at !== undefined) {
    const { left, top } = box.getBoundingClientRect();
    const place = view.posAtCoords({ left: left + at.left, top: top + at.top });
    if (place !== null) {
      const selection = view.state.selection.constructor as typeof TextSelection;
      view.dispatch(view.state.tr.setSelection(selection.near(view.state.doc.resolve(place.pos))));
    }
  }
  view.focus();
  if (typed !== "") view.dispatch(view.state.tr.insertText(typed));
}

interface Held {
  readonly handle: EditorHandle;
  base: string;
  made: string;
  readonly madeOn: Map<string, string>;
  from: string;
  sent: readonly SentText[];
  timer: number | undefined;
  fromTree: boolean;
}

interface Latest {
  readonly description: string;
  readonly send: (held: Held, entry: SentText, on: string) => void;
  readonly reading: DisplayTree | undefined;
}

interface Failure {
  readonly reason: string;
  readonly text: string;
}

function stop(held: Held): void {
  window.clearTimeout(held.timer);
  held.timer = undefined;
}

function heldText(held: Held): string {
  return held.fromTree ? held.base : held.handle.getMarkdown();
}

function write(held: Held, send: Latest["send"], markdown: string, on = held.made): void {
  stop(held);
  if (held.fromTree) return;
  held.base = markdown;
  held.made = markdown;
  held.madeOn.set(markdown, on);
  const entry: SentText = { state: "out", text: markdown };
  held.sent = [...held.sent, entry];
  send(held, entry, on);
}

function save(held: Held, send: Latest["send"]): void {
  stop(held);
  const markdown = held.handle.getMarkdown();
  if (markdown !== held.base) write(held, send, markdown);
}

function draw(
  handle: EditorHandle,
  markdown: string,
  tree: DisplayTree | undefined,
  undoable = false
): boolean {
  if (tree === undefined) handle.setMarkdown(markdown, { undoable });
  else handle.setDocumentJSON(tree as DocumentJSON);
  return tree !== undefined;
}

function redraw(
  held: Held,
  markdown: string,
  tree: DisplayTree | undefined,
  fail: (failure: Failure) => void
): void {
  held.base = held.handle.getMarkdown();
  held.from = markdown;
  try {
    held.fromTree = draw(held.handle, markdown, tree);
    held.base = held.handle.getMarkdown();
    held.made = held.base;
  } catch (error) {
    fail({ reason: error instanceof Error ? error.message : String(error), text: markdown });
  }
  stop(held);
}

function follow(held: Held, latest: Latest, fail: (failure: Failure) => void): void {
  if (held.fromTree === (latest.reading !== undefined)) return;
  if (held.sent.some((one) => one.state === "out" || one.state === "landed")) return;
  if (heldText(held) !== held.base) return;
  redraw(held, latest.description, latest.reading, fail);
}

function rest(held: Held, latest: Latest, fail: (failure: Failure) => void): void {
  save(held, latest.send);
  follow(held, latest, fail);
}

export function PriorityDescription({
  boxed = true,
  canWrite,
  deferEditor = false,
  description,
  descriptionTree,
  descriptionTreeExact,
  kept: keptByPage,
  keptMadeOn,
  label,
  onKeptChange,
  onSave,
  references,
}: {
  boxed?: boolean;
  canWrite: boolean;
  deferEditor?: boolean;
  description: string;
  descriptionTree: DisplayTree | undefined;
  descriptionTreeExact: boolean | undefined;
  kept?: readonly string[];
  keptMadeOn?: (text: string) => string | undefined;
  label: string;
  onKeptChange?: (kept: readonly string[]) => void;
  onSave: (next: string, from: string, on: string) => Promise<WriteAnswer>;
  references?: readonly ReferenceTarget[] | undefined;
}): ReactNode {
  const root = useRef<HTMLDivElement>(null);
  const field = useRef<HTMLDivElement>(null);
  const pointer = useRef<{ readonly x: number; readonly y: number } | undefined>(undefined);
  const press = useRef<Press | undefined>(undefined);
  const typed = useRef("");
  const held = useRef<Held | undefined>(undefined);
  const seen = useRef(description);
  const [ownKept, setOwnKept] = useState(NOTHING_KEPT);
  const kept = keptByPage ?? ownKept;
  const setKept = onKeptChange ?? setOwnKept;
  const unreadable = descriptionTree !== undefined && descriptionTreeExact === false;
  const writes = canWrite && !unreadable;
  const reading = writes ? undefined : descriptionTree;
  const fromMarkdown = reading === undefined;
  const [editor, setEditor] = useState<EditorHandle | undefined>(undefined);
  const [failure, setFailure] = useState<Failure>();
  const send = (current: Held, entry: SentText, on: string) => {
    void onSave(entry.text, current.from, on).then((answer) => {
      current.sent = answered(current.sent, entry, answer);
      if (answer === "landed" || held.current !== current) return;
      follow(current, latest.current, setFailure);
    });
  };
  const live = { description, kept, reading, send, setKept, writes };
  const latest = useRef(live);
  latest.current = live;
  const { createEditor } = useContext(DocumentRuntime);
  const login = useQuery(whoAmIQuery()).data?.login;
  const queryClient = useQueryClient();
  const followReference = useReferenceClick();
  const why = useId();

  const none = description.trim() === "";
  const seed = useMemo(() => referenceSeed(references), [references]);
  const [offered, setOffered] = useState(NO_OFFERS);
  const [answers, setAnswers] = useState<ReferenceTitles>();
  const titles = useMemo((): ReferenceTitles | undefined => {
    const known = seed?.titles;
    if (answers === undefined || known === undefined) return answers ?? known;
    return {
      ...answers,
      targets: { get: (key) => answers.targets.get(key) ?? known.targets.get(key) },
    };
  }, [answers, seed]);
  const offer = useMemo(
    () =>
      deferEditor
        ? (keys: readonly OfferedReference[]) => setOffered((was) => replaceEqualDeep(was, keys))
        : undefined,
    [deferEditor]
  );
  const standIn = useMemo(
    () => ({
      className: EDITOR_BOXES.view,
      paint: descriptionPaint(titles, offer),
      wrap: editorBoxes,
    }),
    [offer, titles]
  );
  const failed = failure?.text === description ? failure.reason : undefined;
  const drawn = failed === undefined && (canWrite || !none);
  const [requested, setRequested] = useState(!deferEditor);
  const mountEditor = drawn && requested;
  const [revealed, setRevealed] = useState(false);
  const awaiting = deferEditor && drawn && !revealed;
  const fromStandIn = useMemo(
    () => (awaiting ? { keys: offered, onTitles: setAnswers } : undefined),
    [awaiting, offered]
  );
  const asTextbox = awaiting
    ? {
        "aria-busy": requested || undefined,
        "aria-describedby": unreadable ? why : undefined,
        "aria-label": label,
        "aria-multiline": true,
        "aria-readonly": true,
        role: "textbox",
        tabIndex: writes ? 0 : undefined,
      }
    : undefined;

  useEffect(() => {
    const parent = root.current;
    if (!mountEditor || parent === null || login === undefined) return;
    let mounted = true;
    let ydoc: YDoc | undefined;
    let handle: EditorHandle | undefined;
    const onUpdate = () => {
      const current = held.current;
      if (current === undefined) return;
      stop(current);
      current.timer = window.setTimeout(
        () => rest(current, latest.current, setFailure),
        SAVE_AFTER_MS
      );
    };
    const mount = async () => {
      const doc = await createDoc();
      if (!mounted) {
        doc.destroy();
        return;
      }
      ydoc = doc;
      const created = await createEditor(parent, {
        access: latest.current.writes ? "edit" : "read",
        awareness: null,
        blockSchema: compiledBlockSchema,
        heatMapMode: "hidden",
        onAskBlockHosts: () => {},
        proofMarks: false,
        user: { color: colorForLogin(login), name: login },
        watchPicture: (route, onPicture) => watchPicturePath(queryClient, route, onPicture),
        ydoc: doc,
      });
      handle = created;
      if (!mounted) {
        void created.destroy();
        return;
      }
      const { description: from, reading: tree } = latest.current;
      const fromTree = created.getMarkdown() !== from && draw(created, from, tree);
      const base = created.getMarkdown();
      const current: Held = {
        base,
        from,
        fromTree,
        handle: created,
        made: base,
        madeOn: new Map(),
        sent: [],
        timer: undefined,
      };
      seen.current = from;
      held.current = current;
      doc.on("update", onUpdate);
      setEditor(created);
    };
    mount().catch((error: unknown) => {
      void handle?.destroy();
      handle = undefined;
      if (mounted) {
        setFailure({
          reason: error instanceof Error ? error.message : String(error),
          text: latest.current.description,
        });
      }
    });

    return () => {
      mounted = false;
      const current = held.current;
      held.current = undefined;
      if (current !== undefined) save(current, latest.current.send);
      ydoc?.off("update", onUpdate);
      void handle?.destroy();
      ydoc?.destroy();
      setEditor(undefined);
      setRevealed(false);
    };
  }, [createEditor, login, mountEditor, queryClient]);

  useLayoutEffect(() => {
    if (!editor) return;
    editor.reveal();
    const box = field.current;
    if (deferEditor && box !== null && box.contains(document.activeElement)) {
      handOver(editor.view, box, press.current, typed.current);
    }
    press.current = undefined;
    typed.current = "";
    setRevealed(true);
  }, [deferEditor, editor]);

  useEffect(() => {
    if (editor === undefined) return;
    editor.setAccess(writes ? "edit" : "read");
    const box = editor.view.dom;
    box.setAttribute("aria-label", label);
    if (writes) box.removeAttribute("aria-readonly");
    else box.setAttribute("aria-readonly", "true");
    if (unreadable) box.setAttribute("aria-describedby", why);
    else box.removeAttribute("aria-describedby");
  }, [editor, label, unreadable, why, writes]);

  useEffect(() => {
    if (description === seen.current) return;
    seen.current = description;
    const current = held.current;
    if (current === undefined) return;
    const { kept: mine, setKept: keep } = latest.current;
    const next = arrival(description, heldText(current), {
      base: current.base,
      kept: mine,
      made: current.made,
      sent: current.sent,
    });
    current.sent = next.sent;
    current.base = next.base;
    current.made = next.made;
    current.from = description;
    if (next.kept !== mine) keep(next.kept);
    if (next.take) redraw(current, description, latest.current.reading, setFailure);
  }, [description]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: the text and the form it is drawn in are the triggers; the editor reads both as they stand (`latest`)
  useEffect(() => {
    const current = held.current;
    if (current !== undefined) follow(current, latest.current, setFailure);
  }, [description, fromMarkdown]);

  useEffect(() => {
    const leave = () => {
      if (held.current !== undefined) rest(held.current, latest.current, setFailure);
    };
    window.addEventListener("pagehide", leave);
    return () => window.removeEventListener("pagehide", leave);
  }, []);

  const putBack = (text: string) => {
    const current = held.current;
    const known = usedOn(text, kept, (one) => current?.madeOn.get(one) ?? keptMadeOn?.(one));
    setKept(NOTHING_KEPT);
    if (current === undefined || !writes) {
      const over = current?.from ?? seen.current;
      void onSave(text, over, known ?? over);
      return;
    }
    current.fromTree = draw(current.handle, text, undefined, true);
    write(current, send, current.handle.getMarkdown(), known ?? current.made);
  };

  const pointAtField = (event: ReactPointerEvent<HTMLDivElement>) => {
    pointer.current = event.button === 0 ? { x: event.clientX, y: event.clientY } : undefined;
  };

  const enterField = (event: ReactFocusEvent<HTMLDivElement>) => {
    if (writes && event.target === event.currentTarget && pointer.current === undefined) {
      setRequested(true);
    }
  };

  const pressField = (event: ReactMouseEvent<HTMLDivElement>) => {
    const start = pointer.current;
    pointer.current = undefined;
    const { button, clientX, clientY, currentTarget: box, target } = event;
    if (button !== 0 || !(target instanceof Element)) return;
    const task = target.closest<HTMLInputElement>(TASK_BOX);
    if (task !== null) event.preventDefault();
    if (!writes) return;
    if (task !== null) {
      press.current = { task: [...box.querySelectorAll(TASK_BOX)].indexOf(task) };
    } else {
      const dragged =
        start !== undefined && Math.hypot(clientX - start.x, clientY - start.y) >= MOVED_PX;
      if (dragged || target.closest("a, button") !== null) return;
      const { left, top } = box.getBoundingClientRect();
      press.current = { left: clientX - left, top: clientY - top };
    }
    setRequested(true);
    box.focus({ preventScroll: true });
  };

  const typeInField = (event: ReactKeyboardEvent<HTMLDivElement>) => {
    if (!writes || event.target !== event.currentTarget || event.nativeEvent.isComposing) return;
    if (event.key === "Enter") {
      event.preventDefault();
      setRequested(true);
    } else if (event.key.length === 1 && !event.ctrlKey && !event.metaKey && !event.altKey) {
      event.preventDefault();
      typed.current += event.key;
      setRequested(true);
    }
  };

  return (
    <>
      {none ? (
        <p className={textMutedOnCanvas}>
          {canWrite ? `${NONE_WRITTEN} Write one below.` : NONE_WRITTEN}
        </p>
      ) : null}
      {failed === undefined ? null : (
        <p className={dangerText} role="alert">
          This description could not be drawn: {failed}
        </p>
      )}
      {drawn ? (
        // biome-ignore lint/a11y/useKeyWithClickEvents lint/a11y/noStaticElementInteractions: dispatch:// link clicks bubble here, as they do on a document; the editor handles the keyboard's activation of its own links.
        <div
          {...asTextbox}
          className={`dispatch-doc dispatch-description rounded-md px-2 py-1 has-focus-visible:ring-2 ${boxed ? `border ${borderDefault}` : "-mx-2"} ${hasFocusVisibleRing}`}
          data-read-only={!writes}
          onBlur={(event) => {
            if (
              event.relatedTarget instanceof Node &&
              event.currentTarget.contains(event.relatedTarget)
            )
              return;
            pointer.current = undefined;
            if (held.current !== undefined) rest(held.current, latest.current, setFailure);
          }}
          onClick={followReference}
          onClickCapture={awaiting ? pressField : undefined}
          onFocus={awaiting ? enterField : undefined}
          onKeyDown={awaiting ? typeInField : undefined}
          onPointerDownCapture={awaiting ? pointAtField : undefined}
          ref={field}
        >
          <div ref={root} />
          {editor !== undefined ? null : none ? (
            editorBoxes(<div className={EDITOR_BOXES.view} />)
          ) : (
            <MarkdownBody
              editor={standIn}
              markdown={description}
              resolveReferences={false}
              surface="priority-description"
              taskComments={WHOLE_TEXT}
              tree={descriptionTree}
              variant="editor"
            />
          )}
          <ReadTogether waiting={!deferEditor && !unreadable}>
            <DocumentReferences
              editor={editor}
              preview={fromStandIn}
              seed={seed}
              source={undefined}
            />
          </ReadTogether>
          <DocumentRefPicker editor={editor} enabled={writes} writing={DESCRIPTION_BOX} />
        </div>
      ) : null}
      {drawn && unreadable ? (
        <p className={textMutedOnCanvas} id={why}>
          {NOT_MARKDOWN}
        </p>
      ) : null}
      {kept.length === 0 ? null : (
        <ChangedMeanwhile
          label={label}
          mine={kept}
          onKeepTheirs={() => setKept(NOTHING_KEPT)}
          onUse={putBack}
        />
      )}
    </>
  );
}
