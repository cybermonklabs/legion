import type { ComponentPropsWithRef, KeyboardEvent, ReactNode } from "react";

import { roveFocus } from "../features/shell/roving";

type MenuSurfaceProps =
  | ({ as: "div" } & Omit<ComponentPropsWithRef<"div">, "onKeyDown" | "role">)
  | ({ as: "span" } & Omit<ComponentPropsWithRef<"span">, "onKeyDown" | "role">);

function walk(event: KeyboardEvent<HTMLElement>): void {
  const { currentTarget: menu, key, target } = event;
  if (key !== "ArrowDown" && key !== "ArrowUp") return;
  // React also bubbles events from portalled child panels, which handle their own keys.
  if (!(target instanceof HTMLElement) || !menu.contains(target)) return;
  event.preventDefault();
  const items = menu.querySelectorAll<HTMLElement>('[role="menuitem"], [role="menuitemcheckbox"]');
  roveFocus([...items], target, key === "ArrowDown" ? 1 : -1);
}

/** Draws the menu and handles its arrow keys. The caller owns placement, visibility and dismissal. */
export function MenuSurface({ as, ref, ...props }: MenuSurfaceProps): ReactNode {
  return as === "span" ? (
    <span {...props} onKeyDown={walk} ref={ref} role="menu" />
  ) : (
    <div {...props} onKeyDown={walk} ref={ref} role="menu" />
  );
}
