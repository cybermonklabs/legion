import { InlineTextarea, type InlineTextareaProps } from "@legion/design/ui";
import { type ReactNode, useLayoutEffect, useRef } from "react";

import { useTextareaHistory } from "../features/conversation/textarea-history";
import { focusWithinBorder, textPrimaryOnSurface } from "../theme/classes";
import { borderTransparent } from "../theme/shell-classes";

export const headingBox = `min-w-0 break-words rounded-lg border px-2 py-1 text-[22px] leading-7 font-semibold tracking-tight md:py-0 ${borderTransparent} ${textPrimaryOnSurface}`;

const EDITOR_FILLS_BOX =
  "[&_textarea]:-inset-x-[calc(2*var(--spacing)+1px)] [&_textarea]:-inset-y-[calc(var(--spacing)+1px)] [&_textarea]:h-[calc(100%+2*var(--spacing)+2px)] [&_textarea]:w-[calc(100%+4*var(--spacing)+2px)] [&_textarea]:px-[calc(2*var(--spacing)+1px)] [&_textarea]:py-[calc(var(--spacing)+1px)] md:[&_textarea]:-inset-y-px md:[&_textarea]:h-[calc(100%+2px)] md:[&_textarea]:py-px";

function oneLine(text: string): string {
  return text.replace(/\s*\n\s*/gu, " ");
}

export function HeadingEditor({
  onWrite,
  value,
  ...props
}: Omit<InlineTextareaProps, "focusShownBy" | "onChange" | "ref"> & {
  readonly onWrite: (text: string) => void;
}): ReactNode {
  const editor = useRef<HTMLTextAreaElement | null>(null);
  const write = (text: string) => onWrite(oneLine(text));
  const attachHistory = useTextareaHistory({
    hostRef: editor,
    normalize: oneLine,
    value,
    write,
  });
  useLayoutEffect(() => {
    const node = editor.current;
    if (node === null) return;
    node.focus();
    node.setSelectionRange(node.value.length, node.value.length);
  }, []);
  return (
    <span className={`block ${headingBox} ${focusWithinBorder} ${EDITOR_FILLS_BOX}`}>
      <InlineTextarea
        {...props}
        focusShownBy="container"
        onChange={(event) => write(event.target.value)}
        ref={attachHistory}
        value={value}
      />
    </span>
  );
}
