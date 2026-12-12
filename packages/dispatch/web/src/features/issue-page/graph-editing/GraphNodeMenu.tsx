import {
  type KeyboardEvent as ReactKeyboardEvent,
  type ReactNode,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { pageHeaderControl, pageMenu, pageMenuItem } from "../../../theme/classes";
import { pageMutedText } from "../../../theme/shell-classes";
import type { OutlineHost } from "../outline/outline-source";
import { authorText, pageChrome } from "../page-structure";
import {
  buildGraphNodeMenu,
  GRAPH_EDIT_WORDS,
  type GraphMenuEntry,
  type GraphNodeFacts,
  graphMoveKey,
  moveOfEntry,
  movesTakeKeys,
  retypeOptions,
} from "./graph-editing-model";
import type { GraphEditing } from "./useGraphEditing";

export interface GraphNodeMenuProps {
  readonly editing: GraphEditing;
  readonly facts: GraphNodeFacts;
  readonly placementKey: string;
  readonly view: OutlineHost;
  /** The host's real Lens catalogue items (not another menu wrapper). Mounted only when Lens
   *  opens, so opening a node menu sends no Lens catalogue read. */
  readonly renderLensItems: (close: () => void) => ReactNode;
}

/**
 * Mount in a row's actions, inside its `[data-node-row]`. The native row listener handles `m`
 * only on that row itself, so an editor's Escape remains its own. Structural keys also work in
 * that row's editor, but never in controls, menus, Conversation or filters. Grey entries remain
 * arrow-reachable buttons; aria-disabled never becomes the native disabled attribute.
 */
export function GraphNodeMenu(props: GraphNodeMenuProps): ReactNode {
  const { editing, placementKey, renderLensItems, view } = props;
  const facts = editing.ready ? props.facts : { ...props.facts, transportReady: false };
  const root = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const panel = useRef<HTMLDivElement>(null);
  const parentToFocus = useRef<"retype" | "lens" | undefined>(undefined);
  const latest = useRef(props);
  latest.current = { ...props, facts };
  const [submenu, setSubmenu] = useState<"retype" | "lens" | undefined>();
  const [position, setPosition] = useState({ left: 8, top: 8, width: 320 });
  const open = view === "graph" && editing.state.menu?.placementKey === placementKey;
  const remove = editing.state.removes.get(facts.nodeId);
  const entries = buildGraphNodeMenu(facts, remove);
  const hasMenu = entries.length > 0;

  const returnFocus = (): void => {
    const row = root.current?.closest<HTMLElement>("[data-node-row]");
    (row ?? trigger.current)?.focus({ preventScroll: true });
  };
  const close = (): void => {
    returnFocus();
    setSubmenu(undefined);
    editing.closeMenu();
  };

  useLayoutEffect(() => {
    if (!hasMenu || view !== "graph") return;
    const row = root.current?.closest<HTMLElement>("[data-node-row]");
    if (row === undefined || row === null) return;
    const keyDown = (event: KeyboardEvent): void => {
      const current = latest.current;
      if (current.view !== "graph" || event.defaultPrevented || inputMethodKey(event)) return;
      const plain = !event.altKey && !event.ctrlKey && !event.metaKey && !event.shiftKey;
      if (event.target === row && event.key === "m" && plain) {
        event.preventDefault();
        current.editing.openMenu(current.facts, current.placementKey);
        return;
      }
      const target = event.target;
      if (!(target instanceof HTMLElement)) return;
      if (target.closest("[data-transient-node]") !== null) return;
      const inEditor = target.matches('[data-node-editor] [contenteditable="true"]');
      if (target !== row && !inEditor) return;
      const direction = graphMoveKey(event);
      if (direction === undefined || !movesTakeKeys(current.facts)) return;
      event.preventDefault();
      current.editing.move(current.facts, direction);
    };
    row.addEventListener("keydown", keyDown);
    return () => row.removeEventListener("keydown", keyDown);
  }, [hasMenu, view]);

  useLayoutEffect(() => {
    if (!open) return;
    const place = (): void => {
      const anchor = trigger.current?.getBoundingClientRect();
      if (anchor === undefined) return;
      const width = Math.min(320, window.innerWidth - 16);
      const left = Math.max(8, Math.min(anchor.right - width, window.innerWidth - width - 8));
      const height = panel.current?.getBoundingClientRect().height ?? 0;
      const below = anchor.bottom + 4;
      const top = Math.max(8, Math.min(below, window.innerHeight - height - 8));
      setPosition((previous) => {
        if (previous.left === left && previous.top === top && previous.width === width) {
          return previous;
        }
        return { left, top, width };
      });
    };
    place();
    window.addEventListener("resize", place);
    window.addEventListener("scroll", place, true);
    return () => {
      window.removeEventListener("resize", place);
      window.removeEventListener("scroll", place, true);
    };
  }, [open, submenu]);

  useLayoutEffect(() => {
    if (!open) {
      parentToFocus.current = undefined;
      setSubmenu(undefined);
      return;
    }
    if (submenu === undefined && parentToFocus.current !== undefined) {
      const parent = parentToFocus.current;
      parentToFocus.current = undefined;
      panel.current?.querySelector<HTMLElement>(`[data-graph-entry="${parent}"]`)?.focus();
    } else {
      const menus = panel.current?.querySelectorAll<HTMLElement>('[role="menu"]');
      const active = submenu === undefined ? panel.current : menus?.[0];
      active?.querySelector<HTMLElement>('[role="menuitem"]')?.focus();
    }
  }, [open, submenu]);

  useEffect(() => {
    if (!open) return;
    const outside = (event: PointerEvent): void => {
      if (!(event.target instanceof Node) || root.current?.contains(event.target) !== true) {
        latest.current.editing.closeMenu();
      }
    };
    document.addEventListener("pointerdown", outside);
    return () => document.removeEventListener("pointerdown", outside);
  }, [open]);

  const pick = (entry: GraphMenuEntry): void => {
    if (!entry.enabled) return;
    if (entry.id === "retype" || entry.id === "lens") {
      setSubmenu(entry.id);
      return;
    }
    if (entry.id === "delete") {
      editing.pickDelete(facts);
      returnFocus();
      return;
    }
    returnFocus();
    const move = moveOfEntry(entry.id);
    if (move !== undefined) {
      editing.closeMenu();
      editing.move(facts, move);
    } else if (entry.id === "new-below" || entry.id === "new-under") {
      editing.openDraft(facts, entry.id === "new-below" ? "below" : "under");
    }
  };

  const menuKeys = (event: ReactKeyboardEvent<HTMLDivElement>): void => {
    event.stopPropagation();
    if (inputMethodKey(event)) return;
    const target = event.target;
    if (!(target instanceof HTMLElement)) return;
    const menu = target.closest<HTMLElement>('[role="menu"]');
    if (menu === null) return;
    const stops = [
      ...menu.querySelectorAll<HTMLElement>('[role="menuitem"], [data-graph-menu-stop]'),
    ].filter((one) => one.closest('[role="menu"]') === menu);
    const at = stops.indexOf(target);
    if (["ArrowUp", "ArrowDown", "Home", "End"].includes(event.key)) {
      event.preventDefault();
      let next = 0;
      if (event.key === "End") next = stops.length - 1;
      else if (event.key === "ArrowUp") next = (at - 1 + stops.length) % stops.length;
      else if (event.key === "ArrowDown") next = (at + 1) % stops.length;
      stops[next]?.focus();
    } else if (event.key === "ArrowRight") {
      const entry = entries.find((one) => one.id === target.dataset.graphEntry);
      if (entry?.submenu === true && entry.enabled) {
        event.preventDefault();
        pick(entry);
      }
    } else if (event.key === "Escape" || event.key === "ArrowLeft") {
      if (submenu !== undefined) {
        event.preventDefault();
        parentToFocus.current = submenu;
        setSubmenu(undefined);
      } else if (event.key === "Escape") {
        event.preventDefault();
        close();
      }
    } else if (event.key === "Tab") {
      close();
    }
  };

  if (entries.length === 0 || view !== "graph") return null;
  const countFailed = remove?.phase === "count-failed";
  const container = remove?.phase === "count-refused" ? remove.refusal.container : undefined;
  return (
    <div className="inline-flex min-w-0" data-graph-node-menu="" ref={root}>
      <button
        aria-expanded={open}
        aria-haspopup="menu"
        aria-label={GRAPH_EDIT_WORDS.menu}
        className={pageHeaderControl}
        data-row-action="node-menu"
        onClick={() => {
          if (open) close();
          else editing.openMenu(facts, placementKey);
        }}
        onMouseDown={(event) => event.preventDefault()}
        ref={trigger}
        tabIndex={-1}
        type="button"
        {...pageChrome}
      >
        <span aria-hidden="true">⋯</span>
      </button>
      {open ? (
        <div
          aria-label={GRAPH_EDIT_WORDS.menu}
          className={`${pageMenu} !fixed !m-0 !min-w-0 max-h-[calc(100dvh-16px)] overflow-y-auto [overflow-wrap:anywhere]`}
          onBlur={(event) => {
            const to = event.relatedTarget;
            if (to instanceof Node && !root.current?.contains(to)) editing.closeMenu();
          }}
          onKeyDown={menuKeys}
          ref={panel}
          role="menu"
          style={position}
          tabIndex={-1}
        >
          {entries.map((entry) => (
            <div className="min-w-0" key={entry.id} role="none">
              <div className="flex min-w-0 items-start" role="none">
                <button
                  aria-disabled={!entry.enabled || undefined}
                  aria-expanded={entry.submenu ? submenu === entry.id : undefined}
                  aria-haspopup={entry.submenu ? "menu" : undefined}
                  className={`${pageMenuItem} min-w-0 flex-1 whitespace-normal aria-disabled:opacity-60`}
                  data-graph-entry={entry.id}
                  data-graph-menu-stop=""
                  onClick={() => pick(entry)}
                  role="menuitem"
                  tabIndex={-1}
                  type="button"
                  {...pageChrome}
                >
                  {entry.label}
                  {entry.detail === undefined ? null : ` ${entry.detail}`}
                  {entry.reason === undefined ? null : (
                    <span className={`ml-2 text-xs ${pageMutedText}`}>{entry.reason}</span>
                  )}
                </button>
                {entry.id === "delete" && countFailed ? (
                  <button
                    className={pageHeaderControl}
                    data-graph-menu-stop=""
                    onClick={() => {
                      panel.current
                        ?.querySelector<HTMLElement>("[data-graph-entry=delete]")
                        ?.focus();
                      editing.retryCount(facts);
                    }}
                    tabIndex={-1}
                    type="button"
                    {...pageChrome}
                  >
                    {GRAPH_EDIT_WORDS.retry}
                  </button>
                ) : null}
              </div>
              {entry.id === "delete" && container !== undefined ? (
                <Link
                  className="block px-2 underline"
                  data-graph-menu-stop=""
                  tabIndex={-1}
                  to={container.href}
                  {...authorText}
                >
                  {container.words}
                </Link>
              ) : null}
              {entry.id === submenu ? (
                <div
                  aria-label={entry.label}
                  className="ml-2 flex min-w-0 flex-col border-l border-page-line pl-2"
                  role="menu"
                  tabIndex={-1}
                >
                  {submenu === "lens"
                    ? renderLensItems(close)
                    : retypeOptions(facts).map((option) => (
                        <button
                          aria-disabled={!option.enabled || undefined}
                          className={`${pageMenuItem} whitespace-normal aria-disabled:opacity-60`}
                          data-graph-menu-stop=""
                          key={option.kind}
                          onClick={() => {
                            if (!option.enabled) return;
                            returnFocus();
                            editing.retype(facts, option.kind);
                          }}
                          role="menuitem"
                          tabIndex={-1}
                          type="button"
                          {...pageChrome}
                        >
                          {option.label}
                          {option.attribute === undefined ? null : ` · ${option.attribute.name}`}
                          {option.reason === undefined ? null : (
                            <span className={`ml-2 text-xs ${pageMutedText}`}>{option.reason}</span>
                          )}
                        </button>
                      ))}
                </div>
              ) : null}
            </div>
          ))}
        </div>
      ) : null}
    </div>
  );
}
