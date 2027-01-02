import { useCallback, useEffect } from "react";
import { useUserPreference } from "../../hooks/userPreference";
import { INBOX_FILTER_FIELDS } from "../refs/page-routes";
import { buildInboxPath, type InboxRoute, parseInboxSearch } from "./inbox-route";

export type InboxNarrowing = Pick<InboxRoute, "assignees" | "filters" | "group" | "sort">;

const VIEW_PARAMS = [
  "agent",
  "item",
  "section",
  "q",
  "assignee",
  "show",
  "answered_by",
  "sort",
  "group",
  ...INBOX_FILTER_FIELDS,
];

export function narrowingOf(route: InboxRoute): InboxNarrowing {
  const { assignees, filters, group, sort } = route;
  return parseInboxSearch(
    buildInboxPath({
      assignees,
      filters,
      group: group === "priority" ? undefined : group,
      sort: sort === "newest" ? undefined : sort,
    }).slice(1)
  );
}

export function withRemembered(
  route: InboxRoute,
  remembered: InboxNarrowing,
  address?: string
): InboxRoute {
  if (
    Object.keys(remembered).length === 0 ||
    route.agent !== undefined ||
    route.item !== undefined ||
    route.section !== undefined ||
    route.q !== undefined ||
    route.show !== undefined ||
    route.answeredBy !== undefined ||
    route.sort !== undefined ||
    route.group !== undefined ||
    Object.keys(narrowingOf(route)).length !== 0
  ) {
    return route;
  }
  if (address !== undefined) {
    const params = new URLSearchParams(address);
    if (VIEW_PARAMS.some((field) => params.has(field))) return route;
  }
  return { ...route, ...remembered };
}

interface StoredView {
  readonly narrowing: InboxNarrowing;
  readonly needsMigration: boolean;
}

function readNarrowing(stored: string | null): StoredView {
  const params = new URLSearchParams(stored ?? "");
  const narrowing = narrowingOf(parseInboxSearch(params.toString()));
  const filters = narrowing.filters;
  const types = filters?.type;
  if (params.get("v") === "1" || types?.includes("reply") !== true) {
    return { narrowing, needsMigration: false };
  }
  return {
    narrowing: {
      ...narrowing,
      filters: { ...filters, type: [...new Set([...types, "check-in"])] },
    },
    needsMigration: true,
  };
}

function writeNarrowing(value: StoredView): string {
  const params = new URLSearchParams(buildInboxPath(value.narrowing).slice(1));
  params.set("v", "1");
  return params.toString();
}

export function useRememberedView(): [InboxNarrowing, (changes: InboxNarrowing) => void] {
  const [{ narrowing: remembered, needsMigration }, setRemembered] = useUserPreference(
    "inbox.view",
    readNarrowing,
    writeNarrowing
  );
  useEffect(() => {
    if (needsMigration) setRemembered({ narrowing: remembered, needsMigration: false });
  }, [needsMigration, remembered, setRemembered]);
  const remember = useCallback(
    (changes: InboxNarrowing) => {
      const narrowing = narrowingOf({ ...remembered, ...changes });
      if (buildInboxPath(narrowing) !== buildInboxPath(remembered)) {
        setRemembered({ narrowing, needsMigration: false });
      }
    },
    [remembered, setRemembered]
  );
  return [remembered, remember];
}
