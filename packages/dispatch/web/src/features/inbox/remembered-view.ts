import { useCallback } from "react";

import { INBOX_FILTER_FIELDS } from "../refs/page-routes";
import { useUserPreference } from "../shell/userPreference";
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
      group: group === "priority" && sort !== "priority-rank" ? undefined : group,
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

function readNarrowing(stored: string | null): InboxNarrowing {
  return stored === null ? {} : narrowingOf(parseInboxSearch(stored));
}

function writeNarrowing(value: InboxNarrowing): string {
  return buildInboxPath(value).slice(1);
}

export function useRememberedView(): [InboxNarrowing, (changes: InboxNarrowing) => void] {
  const [remembered, setRemembered] = useUserPreference(
    "inbox.view",
    readNarrowing,
    writeNarrowing
  );
  const remember = useCallback(
    (changes: InboxNarrowing) => {
      const narrowing = narrowingOf({ ...remembered, ...changes });
      if (writeNarrowing(narrowing) !== writeNarrowing(remembered)) setRemembered(narrowing);
    },
    [remembered, setRemembered]
  );
  return [remembered, remember];
}
