import { type ListboxSearchProps, usePopupLayer } from "@legion/design/ui";
import {
  type CSSProperties,
  type ReactNode,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { ErrorBoundary } from "../features/shell/ErrorBoundary";
import { PANEL_ATTRIBUTE, WAITING_PANEL_ATTRIBUTE } from "../features/shell/keymap";
import { inputMethodKey } from "../hooks/inputMethodKey";
import { card } from "../theme/shell-classes";
import { FieldSearch } from "./field-list";
import { firstFocusableIn } from "./focus-place";
import type { PanelDismissal, PanelPopoverProps } from "./PanelPopoverBody";
import { usePanelNesting } from "./panel-nesting";
import { loadPanelParts } from "./panel-parts-store";
import { waitingPlace } from "./waiting-place";

const WIDTH = 294;
const GAP = 4;
const WORDS_AFTER_MS = 300;

const PANEL_MARK = { [PANEL_ATTRIBUTE]: "" };
const WAITING_MARK = { [WAITING_PANEL_ATTRIBUTE]: "" };

interface Failure {
  readonly error: unknown;
}

function Words({
  className,
  failure,
  late,
}: {
  className: string | undefined;
  failure: Failure | undefined;
  late: boolean;
}): ReactNode {
  if (failure !== undefined) throw failure.error;
  return (
    <p className={className} role="status">
      {late ? "Loading…" : null}
    </p>
  );
}

export function WaitingPanel({
  align,
  anchorRef,
  className,
  "data-palette": palette,
  focusOnOpen = true,
  giveBack,
  id,
  label,
  onComposing,
  onOpenChange,
  returnFocusRef = anchorRef,
  search,
}: PanelPopoverProps & {
  readonly onComposing: (composing: boolean) => void;
  readonly search: ListboxSearchProps | undefined;
}): ReactNode {
  const [box, setBox] = useState<HTMLDivElement | null>(null);
  const [place, setPlace] = useState<CSSProperties>();
  const [late, setLate] = useState(false);
  const [failure, setFailure] = useState<Failure>();
  const { container, layer } = usePopupLayer();
  const parent = container != null && "current" in container ? container.current : container;
  const close = useRef((how: PanelDismissal) => onOpenChange(false, how));
  close.current = (how) => onOpenChange(false, how);
  const goBack = useRef(giveBack);
  goBack.current = giveBack;
  usePanelNesting(box, anchorRef, () => close.current("dialog"));

  useEffect(() => {
    let waiting = true;
    const timer = setTimeout(() => setLate(true), WORDS_AFTER_MS);
    loadPanelParts().catch((error: unknown) => {
      if (waiting) setFailure({ error });
    });
    return () => {
      waiting = false;
      clearTimeout(timer);
    };
  }, []);

  useLayoutEffect(() => {
    const follow = () => {
      const at = anchorRef.current?.getBoundingClientRect();
      if (at !== undefined) setPlace(waitingPlace(at, { align, gap: GAP, width: WIDTH }));
    };
    follow();
    window.addEventListener("resize", follow);
    window.addEventListener("scroll", follow, true);
    return () => {
      window.removeEventListener("resize", follow);
      window.removeEventListener("scroll", follow, true);
    };
  }, [align, anchorRef]);

  useLayoutEffect(() => {
    const moveOn = ({ target, type }: Event) => {
      if (!(target instanceof Node)) return;
      const own = [box, anchorRef.current, returnFocusRef.current];
      if (own.some((element) => element?.contains(target))) return;
      close.current(type === "click" ? "press" : "tab");
    };
    const cancelOnEscape = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || inputMethodKey(event)) return;
      event.preventDefault();
      event.stopPropagation();
      if (goBack.current === undefined) returnFocusRef.current?.focus();
      else goBack.current();
      close.current("escape");
    };
    document.addEventListener("click", moveOn, true);
    document.addEventListener("focusin", moveOn, true);
    document.addEventListener("input", moveOn, true);
    window.addEventListener("keydown", cancelOnEscape, true);
    return () => {
      document.removeEventListener("click", moveOn, true);
      document.removeEventListener("focusin", moveOn, true);
      document.removeEventListener("input", moveOn, true);
      window.removeEventListener("keydown", cancelOnEscape, true);
    };
  }, [anchorRef, box, returnFocusRef]);

  useEffect(() => () => onComposing(false), [onComposing]);

  useLayoutEffect(() => {
    if (box === null) return;
    if (failure === undefined) {
      if (focusOnOpen) firstFocusableIn(box, () => true)?.focus({ preventScroll: true });
      return;
    }
    if (focusOnOpen || document.activeElement === anchorRef.current)
      box.focus({ preventScroll: true });
  }, [anchorRef, box, failure, focusOnOpen]);

  const searchBox = failure === undefined ? search : undefined;
  const look =
    failure !== undefined
      ? "rounded-lg"
      : `rounded-lg border text-sm ${searchBox === undefined ? "p-3" : "p-1"}`;
  return createPortal(
    <div
      className={`fixed w-[294px] overflow-y-auto ${layer} ${
        late || failure !== undefined || searchBox !== undefined
          ? `shadow-lg ${look} ${card}`
          : "opacity-0"
      } ${searchBox === undefined ? "" : className}`}
      data-palette={searchBox === undefined ? undefined : palette}
      id={id}
      onCompositionEnd={() => setTimeout(onComposing, 0, false)}
      onCompositionStart={() => onComposing(true)}
      ref={setBox}
      style={place}
      tabIndex={-1}
      {...PANEL_MARK}
      {...(focusOnOpen ? WAITING_MARK : undefined)}
    >
      <ErrorBoundary region={label === undefined ? "this panel" : `the ${label} panel`}>
        {searchBox === undefined ? null : <FieldSearch headRef={null} input={searchBox} />}
        <Words
          className={searchBox === undefined ? undefined : "px-3 py-1"}
          failure={failure}
          late={late}
        />
      </ErrorBoundary>
    </div>,
    parent ?? document.body
  );
}
