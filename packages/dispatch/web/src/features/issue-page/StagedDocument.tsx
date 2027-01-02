import type { Artifact } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type Ref,
  type RefObject,
  useImperativeHandle,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { whoAmIQuery } from "../../api/queries";
import { KEPT_SCROLLER, overflows } from "../../components/scroll-box-names";
import { STAGED_DOCUMENT_LABEL } from "../../components/scroller-labels";
import { HOST_WRITES_ATTRIBUTE } from "../../lib/textarea-edit";
import type { EditorHandle } from "../doc/editor";
import { type DocumentToolbar, ProofDocument } from "../doc/ProofDocument";
import { EVENT_FRESH } from "../refs/reference-queries";
import { useReportAdmission } from "./document-admission";
import { DocumentStage } from "./document-stage";
import { EDITOR_BOX_ATTRIBUTE } from "./node-caret";

export const ROW_EDITOR_UNDO = "local";

export function StagedDocument({
  artifact,
  isClosed,
  issueKey,
  onEditorConstructed,
  onEditorHandle,
  onToolbarChange,
  onVersionChange,
  showDiff,
}: {
  artifact: Artifact;
  isClosed: boolean;
  issueKey: string;
  onEditorConstructed?: (editor: Pick<EditorHandle, "view">) => void;
  onEditorHandle?: (handle: EditorHandle | undefined) => void;
  onToolbarChange: (toolbar: DocumentToolbar | undefined) => void;
  onVersionChange: (version: number | null) => void;
  showDiff: boolean;
}): ReactNode {
  const user = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH });
  const reportAdmission = useReportAdmission();
  const box = useRef<HTMLDivElement>(null);
  const editorMade = useRef(false);
  const [takesTyping, setTakesTyping] = useState(false);
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    setTakesTyping(takesTypingIn(element, isClosed, editorMade.current));
    if (isClosed) return;
    const observer = new MutationObserver(() => {
      const readOnly = articleReadOnly(element);
      setTakesTyping(takesTypingIn(element, isClosed, editorMade.current));
      if (readOnly === true || (readOnly === false && editorMade.current)) {
        reportAdmission(artifact.id, readOnly);
      }
    });
    observer.observe(element, { attributeFilter: [READ_ONLY_ATTRIBUTE], subtree: true });
    return () => observer.disconnect();
  }, [artifact.id, isClosed, reportAdmission]);
  const takeEditor = (handle: EditorHandle | undefined) => {
    editorMade.current = handle !== undefined;
    const readOnly =
      handle === undefined || isClosed || box.current === null
        ? undefined
        : articleReadOnly(box.current);
    setTakesTyping(takesTypingIn(box.current, isClosed, editorMade.current));
    if (readOnly !== undefined) reportAdmission(artifact.id, readOnly);
    onEditorHandle?.(handle);
  };
  return (
    <DocumentStage artifactId={artifact.id}>
      <EditorBox ref={box} takesTyping={takesTyping}>
        {user.data === undefined ? (
          <p>Loading document…</p>
        ) : (
          <ProofDocument
            artifact={artifact}
            highlight={undefined}
            highlightTerm={undefined}
            insertions="files"
            isClosed={isClosed}
            key={artifact.id}
            onEditorConstructed={onEditorConstructed}
            onEditorHandle={takeEditor}
            onToolbarChange={onToolbarChange}
            onVersionChange={onVersionChange}
            owner={{ key: issueKey, kind: "issue" }}
            showDiff={showDiff}
            undo={ROW_EDITOR_UNDO}
            user={user.data}
            version={undefined}
          />
        )}
      </EditorBox>
    </DocumentStage>
  );
}

export function EditorBox({
  children,
  ref,
  takesTyping,
}: {
  children: ReactNode;
  ref?: Ref<HTMLDivElement>;
  takesTyping: boolean;
}): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  useImperativeHandle(ref, () => box.current as HTMLDivElement, []);
  useMarkWhileScrolling(box, !takesTyping);
  useMarkWritable(box);
  return (
    <div className="min-w-0 [overflow-anchor:none]">
      <div
        className="dispatch-edit-cue -mx-1 -mb-1 [--document-line-top:0px] max-h-[calc(100dvh-var(--issue-identity-height,0px)-var(--issue-composer-height,0px))] overflow-y-auto overscroll-contain px-1 pb-1 [&_.ProseMirror]:[overflow-wrap:anywhere]!"
        ref={box}
        {...(takesTyping ? KEPT_OUT : NAMED_REGION)}
        {...{ [EDITOR_BOX_ATTRIBUTE]: "", [HOST_WRITES_ATTRIBUTE]: "" }}
      >
        {children}
      </div>
    </div>
  );
}

const KEPT_OUT = { tabIndex: -1 } as const;

const NAMED_REGION = {
  "aria-label": STAGED_DOCUMENT_LABEL,
  role: "region",
} as const;

function useMarkWhileScrolling(box: RefObject<HTMLElement | null>, enabled: boolean): void {
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null || !enabled) return;
    const mark = (): void => {
      if (overflows(element)) element.setAttribute(KEPT_SCROLLER, "");
      else element.removeAttribute(KEPT_SCROLLER);
    };
    const sizes = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(mark);
    const watched = new Set<Element>();
    const watch = (): void => {
      if (sizes !== undefined) {
        const wanted = new Set<Element>([element, ...element.children]);
        for (const target of watched) {
          if (wanted.has(target)) continue;
          sizes.unobserve(target);
          watched.delete(target);
        }
        for (const target of wanted) {
          if (watched.has(target)) continue;
          sizes.observe(target);
          watched.add(target);
        }
      }
      mark();
    };
    const children = new MutationObserver(watch);
    children.observe(element, { childList: true });
    watch();
    return () => {
      children.disconnect();
      sizes?.disconnect();
      element.removeAttribute(KEPT_SCROLLER);
    };
  }, [box, enabled]);
}

const READ_ONLY_ATTRIBUTE = "data-read-only";

function articleReadOnly(box: HTMLElement): boolean | undefined {
  const mark = box.querySelector(".dispatch-doc")?.getAttribute(READ_ONLY_ATTRIBUTE);
  return mark === undefined || mark === null ? undefined : mark === "true";
}

function takesTypingIn(box: HTMLElement | null, isClosed: boolean, editorMade: boolean): boolean {
  return !isClosed && editorMade && box !== null && articleReadOnly(box) === false;
}

export const WRITABLE_DOCUMENT_ATTRIBUTE = "data-writable-document";
const WRITABLE_DOCUMENT = `.dispatch-doc[${READ_ONLY_ATTRIBUTE}="false"]`;

function markWritable(box: HTMLElement): void {
  box.toggleAttribute(WRITABLE_DOCUMENT_ATTRIBUTE, box.querySelector(WRITABLE_DOCUMENT) !== null);
}

function useMarkWritable(box: RefObject<HTMLElement | null>): void {
  useLayoutEffect(() => {
    if (box.current !== null) markWritable(box.current);
  });
  useLayoutEffect(() => {
    const element = box.current;
    if (element === null) return;
    const observer = new MutationObserver(() => markWritable(element));
    observer.observe(element, { attributeFilter: [READ_ONLY_ATTRIBUTE], subtree: true });
    return () => observer.disconnect();
  }, [box]);
}
