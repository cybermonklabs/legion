import type { PropertyGroupFold } from "@legion/design/compositions";
import { useEffect, useRef } from "react";
import { flushSync } from "react-dom";

import { useUserPreference } from "../../../hooks/userPreference";
import { DETAILS_ROW_REQUEST_EVENT, type DetailsRow } from "../details-rows";
import type { PropertyGroupName } from "../page-structure";

export const PROPERTY_GROUPS = [
  "people",
  "labels",
  "where",
  "review",
  "code",
  "about",
] as const satisfies readonly PropertyGroupName[];

export type { PropertyGroupName };

export const GROUP_OF_ROW: Readonly<Record<DetailsRow, PropertyGroupName>> = {
  advances: "where",
  assignee: "people",
  "blocked-by": "where",
  claim: "people",
  collaborators: "people",
  components: "code",
  "due-date": "where",
  labels: "labels",
  parent: "where",
  repository: "code",
  route: "people",
};

export interface PropertyFolds {
  readonly fold: (group: PropertyGroupName) => PropertyGroupFold;
  readonly isOpen: (group: PropertyGroupName) => boolean;
}

export function usePropertyFolds(drawerBox: HTMLElement | null): PropertyFolds {
  const [shut, setShut] = useUserPreference<readonly PropertyGroupName[]>(
    "issue.property-groups",
    (stored) =>
      stored === null ? [] : PROPERTY_GROUPS.filter((group) => stored.split(",").includes(group)),
    (groups) => groups.join(",")
  );
  const isOpen = (group: PropertyGroupName) => !shut.includes(group);
  const setOpen = (group: PropertyGroupName, open: boolean) =>
    setShut(open ? shut.filter((name) => name !== group) : [...shut, group]);
  const latest = useRef({ isOpen, setOpen });
  latest.current = { isOpen, setOpen };
  useEffect(() => {
    if (drawerBox === null) return;
    const openForRow = (event: Event) => {
      if (!(event instanceof CustomEvent)) return;
      const group = GROUP_OF_ROW[event.detail as DetailsRow];
      if (group === undefined || latest.current.isOpen(group)) return;
      flushSync(() => latest.current.setOpen(group, true));
    };
    drawerBox.addEventListener(DETAILS_ROW_REQUEST_EVENT, openForRow);
    return () => drawerBox.removeEventListener(DETAILS_ROW_REQUEST_EVENT, openForRow);
  }, [drawerBox]);
  return {
    fold: (group) => ({ onOpenChange: (open) => setOpen(group, open), open: isOpen(group) }),
    isOpen,
  };
}
