import { useCallback, useEffect, useMemo } from "react";
import { EVERYONE_FILTER_VALUE } from "../../api/inbox-one-read";
import { labelKey } from "../../components/list/label-match";
import { INBOX_PATH } from "../../lib/app-route-paths";
import {
  addressPath,
  choiceParam,
  copyAddress,
  repeatedParam,
  textParam,
  useAddressNavigate,
  useAddressParams,
  useNavigationState,
  usePageAddress,
} from "../../lib/page-address";
import { INBOX_FILTER_FIELDS, type InboxFilterField } from "../refs/page-routes";
import {
  INBOX_ANSWERED_BY,
  INBOX_FILTER_VOCABULARY,
  INBOX_GROUP_BYS,
  INBOX_SHOWS,
  INBOX_SORTS,
  type InboxAnsweredBy,
  type InboxGroupBy,
  type InboxShow,
  type InboxSort,
  inboxFilterType,
} from "../refs/routes";

export interface InboxRoute {
  agent?: string;
  item?: string;
  section?: "needs-you";
  q?: string;
  assignees?: readonly string[];
  show?: InboxShow;
  answeredBy?: readonly InboxAnsweredBy[];
  sort?: InboxSort;
  group?: InboxGroupBy;
  filters?: Partial<Record<InboxFilterField, readonly string[]>>;
}

function allowsSection(route: InboxRoute): boolean {
  return route.agent === undefined && route.show !== "done";
}

const SHOW_DISMISSED = "dismissed";

const TEXT = textParam();
const SECTION = choiceParam<"" | "needs-you">(["needs-you"], "");
const REPEATED = repeatedParam();

function chosenValues(params: URLSearchParams, field: InboxFilterField): string[] {
  const vocabulary = INBOX_FILTER_VOCABULARY[field];
  const key = field === "label" ? labelKey : (value: string) => value;
  const chosen: string[] = [];
  for (const list of REPEATED.read(params, field)) {
    for (const part of field === "label" ? [list] : list.split(",")) {
      const word = part.trim();
      const value = field === "type" ? inboxFilterType(word) : word;
      if (value === "" || chosen.some((one) => key(one) === key(value))) continue;
      if (vocabulary !== undefined && !vocabulary.includes(value)) continue;
      chosen.push(value);
    }
  }
  return chosen;
}

function inboxRouteOf(params: URLSearchParams): InboxRoute {
  const route: InboxRoute = {};
  const agent = TEXT.read(params, "agent");
  if (agent !== "") {
    route.agent = agent;
  }
  const item = TEXT.read(params, "item").trim();
  if (item !== "") {
    route.item = item;
  }
  const section = SECTION.read(params, "section");
  const q = TEXT.read(params, "q");
  if (q !== "") {
    route.q = q;
  }
  const assignees: string[] = [];
  let everyone = false;
  for (const raw of REPEATED.read(params, "assignee")) {
    const value = raw.trim().toLowerCase();
    if (value === "") continue;
    if (value === EVERYONE_FILTER_VALUE) {
      everyone = true;
      continue;
    }
    if (!assignees.includes(value)) assignees.push(value);
  }
  if (assignees.length > 0 || everyone) {
    route.assignees = assignees;
  }
  const requestedView = params.get("show");
  const show =
    requestedView === SHOW_DISMISSED
      ? "done"
      : INBOX_SHOWS.find((choice) => choice === requestedView);
  if (show !== undefined) route.show = show;
  if (show === "done") {
    const answeredBy: InboxAnsweredBy[] = [];
    for (const list of REPEATED.read(params, "answered_by")) {
      for (const part of list.split(",")) {
        const value = INBOX_ANSWERED_BY.find((word) => word === part.trim());
        if (value !== undefined && !answeredBy.includes(value)) answeredBy.push(value);
      }
    }
    if (answeredBy.length > 0) route.answeredBy = answeredBy;
  }
  if (section !== "" && allowsSection(route)) {
    route.section = section;
  }
  const sort = params.get("sort");
  const sortChoice = INBOX_SORTS.find((choice) => choice === sort);
  if (sortChoice !== undefined) route.sort = sortChoice;
  const group = params.get("group");
  const groupChoice = INBOX_GROUP_BYS.find((choice) => choice === group);
  if (groupChoice !== undefined) route.group = groupChoice;
  const filters: Partial<Record<InboxFilterField, readonly string[]>> = {};
  for (const field of INBOX_FILTER_FIELDS) {
    const chosen = chosenValues(params, field);
    if (chosen.length > 0) filters[field] = chosen;
  }
  if (Object.keys(filters).length > 0) {
    route.filters = filters;
  }
  return route;
}

export function parseInboxSearch(search: string): InboxRoute {
  return inboxRouteOf(copyAddress(search));
}

export function buildInboxPath(route: InboxRoute = {}): string {
  const query = copyAddress();
  TEXT.write(query, "agent", route.agent ?? "");
  TEXT.write(query, "item", route.item ?? "");
  if (allowsSection(route)) {
    SECTION.write(query, "section", route.section ?? "");
  }
  TEXT.write(query, "q", route.q ?? "");
  if (route.assignees !== undefined) {
    const cleared = route.assignees.length === 0;
    REPEATED.write(query, "assignee", cleared ? [EVERYONE_FILTER_VALUE] : route.assignees);
  }
  TEXT.write(query, "show", route.show ?? "");
  TEXT.write(query, "answered_by", route.show === "done" ? (route.answeredBy ?? []).join(",") : "");
  TEXT.write(query, "sort", route.sort ?? "");
  TEXT.write(query, "group", route.group ?? "");
  for (const field of INBOX_FILTER_FIELDS) {
    const chosen = route.filters?.[field] ?? [];
    if (field === "label") REPEATED.write(query, field, chosen);
    else TEXT.write(query, field, chosen.join(","));
  }
  return addressPath(INBOX_PATH, query);
}

export function useInboxRoute(): readonly [
  InboxRoute,
  (next: InboxRoute, state?: unknown) => void,
] {
  const params = useAddressParams();
  const { pathname } = usePageAddress();
  const state = useNavigationState();
  const go = useAddressNavigate();
  const route = useMemo(() => inboxRouteOf(params), [params]);
  const setRoute = useCallback(
    (next: InboxRoute, state?: unknown) => go(buildInboxPath(next), { state }),
    [go]
  );
  const stale =
    pathname === "/" &&
    ((!allowsSection(route) && params.has("section")) || params.get("show") === SHOW_DISMISSED);
  useEffect(() => {
    if (stale) go(buildInboxPath(route), { state });
  }, [go, route, stale, state]);
  return [route, setRoute] as const;
}
