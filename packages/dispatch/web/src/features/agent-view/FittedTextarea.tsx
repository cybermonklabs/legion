import {
  type ComponentPropsWithRef,
  type ReactNode,
  useCallback,
  useLayoutEffect,
  useRef,
} from "react";

export function FittedTextarea({ ref, ...textarea }: ComponentPropsWithRef<"textarea">): ReactNode {
  const node = useRef<HTMLTextAreaElement | null>(null);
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
      const cell = box.parentElement;
      const held = cell?.style.minHeight ?? "";
      if (cell !== null) cell.style.minHeight = `${cell.offsetHeight}px`;
      const top = box.scrollTop;
      box.style.height = "auto";
      height = measured();
      box.style.height = `${height}px`;
      // document's scroll, and the reader's place in it, are the held cell's to keep.
      box.scrollTop = top;
      if (cell !== null) cell.style.minHeight = held;
    } else if (box.scrollHeight > box.clientHeight) {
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
