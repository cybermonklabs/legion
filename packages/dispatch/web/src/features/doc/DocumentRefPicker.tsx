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

import { RefPickerList } from "../refs/RefPickerList";
import { type RefPickerInsertion, readTrigger } from "../refs/ref-picker";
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
  const picker = useRefPicker({
    caret: caret?.text.length ?? 0,
    delivers: writing.delivers,
    enabled: caret !== undefined,
    issueKey,
    links: "marks",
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
      onCaret: (reported) => {
        if (!opensDoor(drawn.current) && !opensDoor(reported)) return;
        drawn.current = reported;
        setCaret(reported);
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
    };
  }, [bridge, editor, enabled]);

  if (!enabled || caret === undefined || !picker.open) return null;
  return (
    <div
      className="fixed z-(--layer-popup) w-80"
      style={{ left: `${caret.left}px`, top: `${caret.bottom + LIST_GAP_PX}px` }}
    >
      <RefPickerList
        onTake={(insertion) => editor?.insertReference(documentInsertion(insertion))}
        picker={picker}
      />
    </div>
  );
}
