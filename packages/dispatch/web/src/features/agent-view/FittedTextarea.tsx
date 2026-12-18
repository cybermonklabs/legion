import {
  type ComponentPropsWithRef,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
} from "react";

/**
 * A textarea as tall as its text, up to its CSS `max-height`, past which it scrolls inside itself:
 * the live view's message box. assistant-ui's own box (react-textarea-autosize) copies the whole
 * draft into a hidden textarea and lays it out twice on every change, which on a draft near the
 * box's 32,000-character limit costs more than the 200 ms a key press may take. This one reads its
 * height off itself. Where the text only grew, at the same width, `scrollHeight` as the box stands
 * is enough, and past the cap it is the layout the browser makes for the edit anyway. Where it
 * changed any other way (no longer than before, or with fewer lines), or the box's width, the
 * window or the font changed, it drops its height to `auto` to read it, and keeps where the box was
 * scrolled. A longer text that wraps into fewer rows keeps its height until the next of those.
 * Under the cap it reads the height with its overflow hidden, as a scrollbar that takes width
 * would wrap the text narrower than the box then draws it.
 */
export function FittedTextarea({ ref, ...textarea }: ComponentPropsWithRef<"textarea">): ReactNode {
  const node = useRef<HTMLTextAreaElement | null>(null);
  const read = useRef({ lines: 1, text: "", width: -1 });

  const fit = useCallback((whole: boolean) => {
    const box = node.current;
    if (box === null) return;
    const text = box.value;
    const width = box.offsetWidth;
    const last = read.current;
    let lines = last.lines;
    let shrinkable = whole || width !== last.width;
    if (text !== last.text) {
      lines = 1;
      for (let at = text.indexOf("\n"); at !== -1; at = text.indexOf("\n", at + 1)) lines++;
      shrinkable ||= text.length <= last.text.length || lines < last.lines;
    }
    read.current = { lines, text, width };
    const border = box.offsetHeight - box.clientHeight;
    const measured = () => {
      box.style.overflowY = "hidden";
      const height = box.scrollHeight + border;
      box.style.overflowY = "";
      return height;
    };
    if (shrinkable) {
      const top = box.scrollTop;
      box.style.height = "auto";
      box.style.height = `${measured()}px`;
      box.scrollTop = top;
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
