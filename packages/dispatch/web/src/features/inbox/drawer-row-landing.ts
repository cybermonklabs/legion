import type { RefObject } from "react";

import { ROW_ATTRIBUTE } from "./inbox-row";
import { usePendingLanding } from "./ReadingView";

interface DrawerLanding {
  find: (row: HTMLElement) => HTMLElement | null;
  act: (control: HTMLElement) => void;
}

/** A key opens its row before acting on the control in that row's card. */
export function useDrawerRowLanding({
  listRef,
  open,
  openId,
}: {
  listRef: RefObject<HTMLElement | null>;
  open: (id: string) => void;
  openId: string | undefined;
}): (id: string, landing: DrawerLanding) => void {
  const hold = usePendingLanding<DrawerLanding>({
    find: (list, { id, target }) => {
      const row = list.querySelector<HTMLElement>(`[${ROW_ATTRIBUTE}="${CSS.escape(id)}"]`);
      const control = row === null ? null : target.find(row);
      return control === null ? null : () => target.act(control);
    },
    openId,
    rootRef: listRef,
  });
  return (id, landing) => {
    hold(id, landing);
    open(id);
  };
}
