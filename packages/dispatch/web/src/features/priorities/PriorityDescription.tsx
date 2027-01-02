import { dispatchWritingBox } from "@legion/contracts/dispatch-writing-boxes";
import type { DocumentJSON, YDoc } from "@legion/proof-editor";
import "@legion/proof-editor/style.css";
import type { DisplayTree, ReferenceTarget } from "@legion/contracts";
import {
  drawReferenceTitle,
  type ReferenceTarget as EditorReferenceTarget,
  type ReferenceTitles,
  serializeWithTitles,
} from "@legion/proof-editor/reference-titles";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { whoAmIQuery } from "../../api/queries";
import { hasFocusVisibleRing, textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, dangerText } from "../../theme/shell-classes";
import { colorForLogin } from "../doc/connection";
import { DocumentRefPicker } from "../doc/DocumentRefPicker";
import { DocumentReferences } from "../doc/document-references";
import { createDoc, type EditorHandle } from "../doc/editor";
import { EDITOR_BOXES } from "../doc/editor-attributes";
import { EditorTableControls, useEditorTableFrames } from "../doc/editor-table-frames";
import { DocumentRuntime } from "../doc/runtime";
import { compiledBlockSchema } from "../doc/schema";
import { useLinkOpener } from "../refs/link-open";
import { finishBlock, MarkdownBody, markFirstTextBlock } from "../refs/MarkdownBody";
import { loadedTablePart } from "../refs/markdown-engine";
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

function EditorBoxes({ children }: { children: ReactNode }): ReactNode {
  return (
    <div className={EDITOR_BOXES.root}>
      <div className={EDITOR_BOXES.container}>{children}</div>
    </div>
  );
}

function descriptionPaint(titles: ReferenceTitles | undefined): PaintMarkdown {
  return (
    element,
    parsed,
    { renderSpec, serializer: unmarked },
    taskComments,
    beforeAttach,
    tableKey
  ) => {
    const tree = drawnTree(parsed, taskComments);
    const serializer =
      tableKey === undefined
        ? unmarked
        : (loadedTablePart()?.serializerMarkingTables(unmarked, tree) ?? unmarked);
    let bodyFragment: DocumentFragment;
    if (titles === undefined) {
      bodyFragment = document.createDocumentFragment();
      serializer.serializeFragment(tree.content, undefined, bodyFragment);
      beforeAttach?.(bodyFragment);
    } else {
      const slots: [HTMLElement, EditorReferenceTarget, boolean][] = [];
      bodyFragment = serializeWithTitles(
        tree,
        serializer,
        renderSpec,
        titles,
        document,
        (target, inLink) => {
          const slot = document.createElement("span");
          slots.push([slot, target, inLink]);
          return slot;
        }
      );
      beforeAttach?.(bodyFragment);
      for (const [slot, target, inLink] of slots) {
        slot.replaceWith(drawReferenceTitle(document, target, titles.statusMark, inLink));
      }
    }
    element.replaceChildren(bodyFragment);
    finishBlock(element, "editor");
    markFirstTextBlock(element, element.getAttribute("elementtiming"));
  };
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

function draw(held: Held, markdown: string, tree: DisplayTree | undefined, undoable = false): void {
  if (tree === undefined) held.handle.setMarkdown(markdown, { undoable });
  else held.handle.setDocumentJSON(tree as DocumentJSON);
  held.fromTree = tree !== undefined;
}

function take(held: Held, markdown: string, tree: DisplayTree | undefined): void {
  if (held.handle.getMarkdown() !== markdown) draw(held, markdown, tree);
  held.base = held.handle.getMarkdown();
  held.made = held.base;
  held.from = markdown;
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
    draw(held, markdown, tree);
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
  description,
  descriptionTree,
  descriptionTreeExact,
  kept: keptByPage,
  keptMadeOn,
  label,
  onKeptChange,
  onSave,
  references,
  tableKey,
}: {
  boxed?: boolean;
  canWrite: boolean;
  description: string;
  descriptionTree: DisplayTree | undefined;
  descriptionTreeExact: boolean | undefined;
  kept?: readonly string[];
  keptMadeOn?: (text: string) => string | undefined;
  label: string;
  onKeptChange?: (kept: readonly string[]) => void;
  onSave: (next: string, from: string, on: string) => Promise<WriteAnswer>;
  references?: readonly ReferenceTarget[] | undefined;
  tableKey: string;
}): ReactNode {
  const root = useRef<HTMLDivElement>(null);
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
  const latest = useRef({ description, kept, reading, send, setKept, writes });
  latest.current = { description, kept, reading, send, setKept, writes };
  const { createEditor } = useContext(DocumentRuntime);
  const login = useQuery(whoAmIQuery()).data?.login;
  const queryClient = useQueryClient();
  const openLink = useLinkOpener();
  const why = useId();
  const { indexedTableKey, openTableFrames, tables } = useEditorTableFrames(
    tableKey,
    undefined,
    false
  );

  const none = description.trim() === "";
  const seed = useMemo(() => referenceSeed(references), [references]);
  const titles = seed?.titles;
  const standIn = useMemo(
    () => ({
      Boxes: EditorBoxes,
      className: EDITOR_BOXES.view,
      paint: descriptionPaint(titles),
    }),
    [titles]
  );
  const failed = failure?.text === description ? failure.reason : undefined;
  const drawn = failed === undefined && (canWrite || !none);

  useEffect(() => {
    const parent = root.current;
    if (!drawn || parent === null || login === undefined) return;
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
        openLink,
        proofMarks: false,
        tableFrames: openTableFrames(),
        user: { color: colorForLogin(login), name: login },
        watchPicture: (route, onPicture) => watchPicturePath(queryClient, route, onPicture),
        ydoc: doc,
      });
      handle = created;
      if (!mounted) {
        void created.destroy();
        return;
      }
      const current: Held = {
        base: "",
        from: "",
        fromTree: false,
        handle: created,
        made: "",
        madeOn: new Map(),
        sent: [],
        timer: undefined,
      };
      take(current, latest.current.description, latest.current.reading);
      seen.current = latest.current.description;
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
    };
  }, [createEditor, drawn, login, openLink, openTableFrames, queryClient]);

  useLayoutEffect(() => {
    editor?.reveal();
  }, [editor]);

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
    draw(current, text, undefined, true);
    write(current, send, current.handle.getMarkdown(), known ?? current.made);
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
        // biome-ignore lint/a11y/noStaticElementInteractions: leaving the editor ends the edit; the wrapper only observes blur.
        <div
          className={`dispatch-doc dispatch-description rounded-md px-2 py-1 has-focus-visible:ring-2 ${boxed ? `border ${borderDefault}` : "-mx-2"} ${hasFocusVisibleRing}`}
          data-read-only={!writes}
          onBlur={(event) => {
            if (
              event.relatedTarget instanceof Node &&
              event.currentTarget.contains(event.relatedTarget)
            )
              return;
            if (held.current !== undefined) rest(held.current, latest.current, setFailure);
          }}
        >
          <div ref={root} />
          {editor !== undefined ? null : none ? (
            <EditorBoxes>
              <div className={EDITOR_BOXES.view} />
            </EditorBoxes>
          ) : (
            <MarkdownBody
              editor={standIn}
              markdown={description}
              resolveReferences={false}
              surface="priority-description"
              tableKey={indexedTableKey}
              taskComments={WHOLE_TEXT}
              tree={descriptionTree}
              variant="editor"
            />
          )}
          <ReadTogether waiting={!unreadable}>
            <DocumentReferences editor={editor} seed={seed} source={undefined} />
            <EditorTableControls tables={tables} />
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
