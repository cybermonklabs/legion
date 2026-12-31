import { InlineTextarea, type InlineTextareaProps } from "@legion/design/ui";
import { type ReactNode, useLayoutEffect, useRef } from "react";

import { takeNormalized } from "../features/conversation/textarea-edit";
import { useTextareaHistory } from "../features/conversation/textarea-history";
import { focusWithinBorder, textPrimaryOnSurface } from "../theme/classes";
import { borderTransparent, textareaBorderTransparent } from "../theme/shell-classes";

// biome-ignore lint/plugin: 22 px is the size of the app's page headings, and the type scale has no step of 22 px
export const headingBox = `min-w-0 break-words rounded-lg border px-2 py-1 text-[22px] leading-7 font-semibold tracking-tight md:py-0 ${borderTransparent} ${textPrimaryOnSurface}`;

const EDITOR_FILLS_BOX =
  "[&_textarea]:-inset-x-[calc(2*var(--spacing)+1px)] [&_textarea]:-inset-y-[calc(var(--spacing)+1px)] [&_textarea]:h-[calc(100%+2*var(--spacing)+2px)] [&_textarea]:w-[calc(100%+4*var(--spacing)+2px)] [&_textarea]:border [&_textarea]:px-2 [&_textarea]:py-1 md:[&_textarea]:-inset-y-px md:[&_textarea]:h-[calc(100%+2px)] md:[&_textarea]:py-0";

function oneLine(text: string): string {
  return text.replace(/\n/gu, " ");
}

export function HeadingEditor({
  onWrite,
  value,
  ...props
}: Omit<InlineTextareaProps, "focusShownBy" | "onChange" | "ref"> & {
  readonly onWrite: (text: string) => void;
}): ReactNode {
  const editor = useRef<HTMLTextAreaElement | null>(null);
  const attachHistory = useTextareaHistory({
    hostRef: editor,
    normalize: oneLine,
    value,
    write: (text) => onWrite(oneLine(text)),
  });
  useLayoutEffect(() => {
    const node = editor.current;
    if (node === null) return;
    node.focus();
    node.setSelectionRange(node.value.length, node.value.length);
  }, []);
  return (
    <span
      className={`grid max-xl:any-pointer-coarse:min-h-[min(44px,2.75rem)] ${headingBox} ${focusWithinBorder} ${EDITOR_FILLS_BOX} ${textareaBorderTransparent}`}
    >
      <InlineTextarea
        {...props}
        focusShownBy="container"
        onChange={(event) => onWrite(takeNormalized(event.target, oneLine))}
        ref={attachHistory}
        value={value}
      />
    </span>
  );
}
