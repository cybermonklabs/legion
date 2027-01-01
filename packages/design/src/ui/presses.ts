export function hearPresses<T>(
  page: Document,
  begin: (event: PointerEvent) => T,
  done: (from: Element | null, start: T) => void
): () => void {
  let press: {
    readonly from: Element | null;
    readonly primary: boolean;
    readonly start: T;
  } | null = null;
  const notePress = (event: PointerEvent) => {
    press = { from: page.activeElement, primary: event.button === 0, start: begin(event) };
  };
  const endPress = () => {
    if (press === null) return;
    const { from, start } = press;
    press = null;
    done(from, start);
  };
  const notePointerUp = () => {
    if (press !== null && (!press.primary || page.activeElement !== press.from)) endPress();
  };
  const view = page.defaultView;
  page.addEventListener("pointerdown", notePress, true);
  page.addEventListener("pointerup", notePointerUp, true);
  page.addEventListener("pointercancel", endPress, true);
  page.addEventListener("dragend", endPress, true);
  page.addEventListener("contextmenu", endPress, true);
  page.addEventListener("click", endPress, true);
  view?.addEventListener("blur", endPress);
  return () => {
    page.removeEventListener("pointerdown", notePress, true);
    page.removeEventListener("pointerup", notePointerUp, true);
    page.removeEventListener("pointercancel", endPress, true);
    page.removeEventListener("dragend", endPress, true);
    page.removeEventListener("contextmenu", endPress, true);
    page.removeEventListener("click", endPress, true);
    view?.removeEventListener("blur", endPress);
  };
}
