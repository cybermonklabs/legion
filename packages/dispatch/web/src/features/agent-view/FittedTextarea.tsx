import {
  type ComponentPropsWithRef,
  type ReactNode,
  useCallback,
  useLayoutEffect,
  useRef,
} from "react";

/**
 * A textarea as tall as its text, up to its CSS `max-height`, past which it scrolls inside itself:
 * the live view's message box. assistant-ui's own box (react-textarea-autosize) copies the whole
 * draft into a hidden textarea and lays it out twice on every change, which on a draft near the
 * box's 32,000-character limit costs more than the 200 ms a key press may take. This one reads its
 * height off itself. Where characters were only added at the end of the text, at the same width,
 * the breaks they allow can only add rows, so `scrollHeight` as the box stands is enough; past the
 * cap it is the layout the browser makes for the edit anyway.
 * Characters put in anywhere else can open a break that lets a wrapped word move up a row, so any
 * other change of the text, of the box's width, of the window or of the font drops its height to
 * `auto` to read it, keeping where the box was scrolled. Each reading but the one past the cap is
 * taken with the box's overflow hidden, as a scrollbar that takes width would wrap the text
 * narrower than the box then draws it.
 */
export function FittedTextarea({ ref, ...textarea }: ComponentPropsWithRef<"textarea">): ReactNode {
  const node = useRef<HTMLTextAreaElement | null>(null);
  /** The text and width the last fit read, and the height it wrote. */
  const read = useRef({ height: Number.NaN, text: "", width: -1 });

  const fit = useCallback((whole: boolean) => {
    const box = node.current;
    if (box === null) return;
    const text = box.value;
    const width = box.offsetWidth;
    const last = read.current;
    const appended = text.length > last.text.length && text.startsWith(last.text);
    const shrinkable = whole || width !== last.width || (text !== last.text && !appended);
    const border = box.offsetHeight - box.clientHeight;
    const measured = () => {
      box.style.overflowY = "hidden";
      const height = box.scrollHeight + border;
      box.style.overflowY = "";
      return height;
    };
    let height = last.height;
    if (shrinkable) {
      // The box's cell keeps its height while the box stands at `auto`, so the transcript above
      // it in the same column keeps its size, and the browser does not clamp its scroll.
      const cell = box.parentElement;
      const held = cell?.style.minHeight ?? "";
      if (cell !== null) cell.style.minHeight = `${cell.offsetHeight}px`;
      const top = box.scrollTop;
      box.style.height = "auto";
      height = measured();
      box.style.height = `${height}px`;
      // The box's own scroll inside itself, put back where the reading at `auto` moved it; the
      // document's scroll, and the reader's place in it, are the held cell's to keep.
      box.scrollTop = top;
      if (cell !== null) cell.style.minHeight = held;
    } else if (box.scrollHeight > box.clientHeight) {
      // Its CSS `max-height` holds the box below the height last written once the text runs past
      // the cap, and a text past the cap that only grew stays past it, so the box's own reading is
      // enough there.
      const capped = box.offsetHeight < last.height;
      height = capped ? box.scrollHeight + border : measured();
      box.style.height = `${height}px`;
    }
    read.current = { height, text, width };
  }, []);

  useLayoutEffect(() => fit(false));

  useLayoutEffect(() => {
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
