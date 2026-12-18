import {
  type ComponentPropsWithRef,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";

/** Whether `next` is `last` with characters put in at one place and none taken out. */
function onlyInserted(last: string, next: string): boolean {
  const added = next.length - last.length;
  if (added <= 0) return false;
  let start = 0;
  while (start < last.length && last.charCodeAt(start) === next.charCodeAt(start)) start++;
  for (let at = start; at < last.length; at++) {
    if (last.charCodeAt(at) !== next.charCodeAt(at + added)) return false;
  }
  return true;
}

/**
 * A textarea as tall as its text, up to its CSS `max-height`, past which it scrolls inside itself:
 * the live view's message box. assistant-ui's own box (react-textarea-autosize) copies the whole
 * draft into a hidden textarea and lays it out twice on every change, which on a draft near the
 * box's 32,000-character limit costs more than the 200 ms a key press may take. This one reads its
 * height off itself. Where characters were only put in, at the same width, the text can only have
 * grown, so `scrollHeight` as the box stands is enough, and past the cap it is the layout the
 * browser makes for the edit anyway. Any other change of the text, of the box's width, of the
 * window or of the font drops its height to `auto` to read it, keeping where the box was scrolled.
 * Each reading but the one past the cap is taken with the box's overflow hidden, as a scrollbar
 * that takes width would wrap the text narrower than the box then draws it.
 */
export function FittedTextarea({ ref, ...textarea }: ComponentPropsWithRef<"textarea">): ReactNode {
  const node = useRef<HTMLTextAreaElement | null>(null);
  const read = useRef({ text: "", width: -1 });

  const fit = useCallback((whole: boolean) => {
    const box = node.current;
    if (box === null) return;
    const text = box.value;
    const width = box.offsetWidth;
    const last = read.current;
    const shrinkable =
      whole || width !== last.width || (text !== last.text && !onlyInserted(last.text, text));
    read.current = { text, width };
    const border = box.offsetHeight - box.clientHeight;
    const measured = () => {
      box.style.overflowY = "hidden";
      const height = box.scrollHeight + border;
      box.style.overflowY = "";
      return height;
    };
    if (shrinkable) {
      // The box's cell keeps its height while the box stands at `auto`, so the transcript above
      // it in the same column keeps its size, and the browser does not clamp its scroll.
      const cell = box.parentElement;
      const held = cell?.style.minHeight ?? "";
      if (cell !== null) cell.style.minHeight = `${cell.offsetHeight}px`;
      const top = box.scrollTop;
      box.style.height = "auto";
      box.style.height = `${measured()}px`;
      // The box's own scroll inside itself, put back where the reading at `auto` moved it; the
      // document's scroll, and the reader's place in it, are the held cell's to keep.
      box.scrollTop = top;
      if (cell !== null) cell.style.minHeight = held;
    } else if (box.scrollHeight > box.clientHeight) {
      // A text past the cap that only grew stays past it, so the box's own reading is enough.
      const capped = box.offsetHeight < Number.parseFloat(box.style.height);
      box.style.height = `${capped ? box.scrollHeight + border : measured()}px`;
    }
  }, []);

  useLayoutEffect(() => fit(false));

  useEffect(() => {
    const fonts = node.current?.ownerDocument.fonts;
    const view = node.current?.ownerDocument.defaultView;
    const refit = () => fit(true);
    fonts?.addEventListener("loadingdone", refit);
    view?.addEventListener("resize", refit);
    return () => {
      fonts?.removeEventListener("loadingdone", refit);
      view?.removeEventListener("resize", refit);
    };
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
