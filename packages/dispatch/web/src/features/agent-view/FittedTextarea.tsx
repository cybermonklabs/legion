import {
  type ComponentPropsWithRef,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";

type FittedTextareaProps = ComponentPropsWithRef<"textarea"> & {
  /** Called with the box's height, in pixels, each time it changes. */
  onHeightChange?: (height: number) => void;
};

/**
 * A textarea as tall as its text, up to its CSS `max-height`, past which it scrolls inside itself:
 * the live view's message box. assistant-ui's own box (react-textarea-autosize) copies the whole
 * draft into a hidden textarea and lays it out twice on every change, which on a draft near the
 * box's 32,000-character limit costs more than the 200 ms a key press may take. This one reads its
 * height off itself. While the text grows at the same width, `scrollHeight` as the box stands is
 * enough, and it is the layout the browser makes for the edit anyway. Where the text may have
 * shrunk (fewer characters or fewer lines), or the box's width or font changed, it drops its height
 * to `auto` to read it, and keeps where the box was scrolled.
 */
export function FittedTextarea({
  onHeightChange,
  ref,
  ...textarea
}: FittedTextareaProps): ReactNode {
  const node = useRef<HTMLTextAreaElement | null>(null);
  const read = useRef({ length: -1, lines: -1, width: -1 });
  const heightChanged = useRef(onHeightChange);
  heightChanged.current = onHeightChange;

  const fit = useCallback((whole: boolean) => {
    const box = node.current;
    if (box === null) return;
    const text = box.value;
    const { length } = text;
    let lines = 1;
    for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) lines++;
    const width = box.clientWidth;
    const last = read.current;
    const shrinkable = whole || length < last.length || lines < last.lines || width !== last.width;
    read.current = { length, lines, width };
    const border = box.offsetHeight - box.clientHeight;
    const before = box.style.height;
    if (shrinkable) {
      const top = box.scrollTop;
      box.style.height = "auto";
      box.style.height = `${box.scrollHeight + border}px`;
      box.scrollTop = top;
    } else if (box.scrollHeight > box.clientHeight) {
      box.style.height = `${box.scrollHeight + border}px`;
    }
    if (heightChanged.current !== undefined && box.style.height !== before) {
      heightChanged.current(box.offsetHeight);
    }
  }, []);

  useLayoutEffect(() => fit(false));

  useEffect(() => {
    const fonts = node.current?.ownerDocument.fonts;
    const refit = () => fit(true);
    fonts?.addEventListener("loadingdone", refit);
    return () => fonts?.removeEventListener("loadingdone", refit);
  }, [fit]);

  const attach = useCallback(
    (element: HTMLTextAreaElement | null) => {
      node.current = element;
      if (typeof ref === "function") return ref(element);
      if (ref) ref.current = element;
      return undefined;
    },
    [ref]
  );
  return <textarea {...textarea} ref={attach} />;
}
