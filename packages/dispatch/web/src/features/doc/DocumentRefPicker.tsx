import {
  type DispatchWritingBoxRow,
  dispatchWritingBox,
} from "@legion/contracts/dispatch-writing-boxes";
import type {
  EditorReferencePicker,
  ReferenceInsertion,
  ReferencePickerCaret,
} from "@legion/proof-editor";
import { type ReactNode, useEffect, useMemo, useRef, useState } from "react";
import { dateInsertion, savedDateMention } from "../refs/date-mention";
import { LazyDateMentionPicker, type OpenDateMention } from "../refs/LazyDateMentionPicker";
import { RefPickerList } from "../refs/RefPickerList";
import { type RefPickerInsertion, readTrigger } from "../refs/ref-picker";
import { isTimeAddress } from "../refs/time-link";
import { useRefPicker } from "../refs/useRefPicker";
import type { EditorHandle } from "./editor";

const LIST_GAP_PX = 4;

const DOCUMENT_BODY = dispatchWritingBox("document-body", "document-text");

function documentInsertion(insertion: RefPickerInsertion): ReferenceInsertion {
  const { end, link, start, text, trigger } = insertion;
  return link === undefined
    ? { end, start, text, trigger }
    : { end, href: link.href, start, text: link.words, trigger };
}

function opensDoor(caret: ReferencePickerCaret | undefined): boolean {
  return caret !== undefined && readTrigger(caret.text, caret.text.length, "marks") !== undefined;
}

function focusEditor(editor: EditorHandle | undefined): void {
  const view = editor?.view;
  if (view !== undefined && !view.isDestroyed) view.focus();
}

export function DocumentRefPicker({
  editor,
  enabled,
  issueKey,
  project,
  writing = DOCUMENT_BODY,
}: {
  editor: EditorHandle | undefined;
  enabled: boolean;
  issueKey?: string;
  project?: string;
  writing?: DispatchWritingBoxRow;
}): ReactNode {
  const [caret, setCaret] = useState<ReferencePickerCaret | undefined>(undefined);
  const [dateRequest, setDateRequest] = useState<OpenDateMention>();
  const dateIsOpen = useRef(false);
  dateIsOpen.current = dateRequest !== undefined;
  const picker = useRefPicker({
    caret: caret?.text.length ?? 0,
    delivers: writing.delivers,
    enabled: caret !== undefined,
    issueKey,
    links: "marks",
    onDatePick: (range) => {
      if (caret === undefined || editor === undefined) return false;
      const bounds = new DOMRect(caret.left, caret.top, 0, caret.bottom - caret.top);
      const focused = document.activeElement;
      setDateRequest({
        anchor: { getBoundingClientRect: () => bounds },
        focus: focused instanceof HTMLElement ? focused : null,
        restoreFocus: () => focusEditor(editor),
        onPick: (date) => editor.insertReference(documentInsertion(dateInsertion(date, range))),
      });
      return true;
    },
    project,
    text: caret?.text ?? "",
  });
  const pickerNow = useRef(picker);
  pickerNow.current = picker;
  const editorNow = useRef(editor);
  editorNow.current = editor;
  const drawn = useRef<ReferencePickerCaret | undefined>(undefined);

  const bridge = useMemo<EditorReferencePicker>(
    () => ({
      clearLinkAfterDeletion: isTimeAddress,
      onCaret: (reported) => {
        if (dateIsOpen.current && reported === undefined) return;
        if (!opensDoor(drawn.current) && !opensDoor(reported)) return;
        drawn.current = reported;
        setCaret(reported);
      },
      openLink: (link, method) => {
        if (dateIsOpen.current) return false;
        const saved = savedDateMention(link.href, link.words);
        if (saved === undefined) return false;
        dateIsOpen.current = true;
        const focused = document.activeElement;
        setDateRequest({
          anchor: link.anchor,
          focus: focused instanceof HTMLElement ? focused : null,
          keepFocus: method === "hover",
          ...(method === "keyboard" ? { restoreFocus: () => focusEditor(editorNow.current) } : {}),
          saved,
          onPick: (date) => link.replace(date.href, date.words),
        });
        return true;
      },
      pressKey: (key) => {
        const result = pickerNow.current.pressKey(key);
        if (result.action === "ignored") return false;
        if (result.action === "took") {
          editorNow.current?.insertReference(documentInsertion(result.insertion));
        }
        return true;
      },
    }),
    []
  );

  useEffect(() => {
    if (!enabled) return;
    editor?.setReferencePicker(bridge);
    return () => {
      editor?.setReferencePicker(null);
      drawn.current = undefined;
      setCaret(undefined);
      setDateRequest(undefined);
    };
  }, [bridge, editor, enabled]);

  if (!enabled) return null;
  return (
    <>
      {caret === undefined || !picker.open ? null : (
        <div
          className="fixed z-(--layer-popup) w-80"
          style={{ left: `${caret.left}px`, top: `${caret.bottom + LIST_GAP_PX}px` }}
        >
          <RefPickerList
            onTake={(insertion) => editor?.insertReference(documentInsertion(insertion))}
            picker={picker}
          />
        </div>
      )}
      {dateRequest === undefined ? null : (
        <LazyDateMentionPicker request={dateRequest} onClose={() => setDateRequest(undefined)} />
      )}
    </>
  );
}
