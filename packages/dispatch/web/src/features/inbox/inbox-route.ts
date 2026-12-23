import { useCallback, useEffect, useMemo } from "react";

import { INBOX_PATH } from "../../app-route-paths";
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
  type InboxSort,
} from "../refs/routes";
import { EVERYONE_FILTER_VALUE } from "./sections";

export interface InboxRoute {
  agent?: string;
  item?: string;
  section?: "needs-you";
  q?: string;
  assignees?: readonly string[];
  show?: "done";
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
const SHOW = choiceParam(INBOX_SHOWS, "inbox");
const SORT = choiceParam(INBOX_SORTS, "newest");
const GROUP = choiceParam(INBOX_GROUP_BYS, "priority");
const REPEATED = repeatedParam();

const OLD_TYPES: Readonly<Record<string, string>> = { message: "comment", reply: "comment" };

function chosenValues(params: URLSearchParams, field: InboxFilterField): string[] {
  const vocabulary = INBOX_FILTER_VOCABULARY[field];
  const chosen: string[] = [];
  for (const list of REPEATED.read(params, field)) {
    for (const part of list.split(",")) {
      const word = part.trim();
      const value = (field === "type" ? OLD_TYPES[word] : undefined) ?? word;
      if (value === "" || chosen.includes(value)) continue;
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
  const show = params.get("show") === SHOW_DISMISSED ? "done" : SHOW.read(params, "show");
  if (show !== "inbox") {
    route.show = show;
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
  const sort = SORT.read(params, "sort");
  if (sort !== "newest") {
    route.sort = sort;
  }
  const group = GROUP.read(params, "group");
  if (group !== "priority") {
    route.group = group;
  }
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
  SHOW.write(query, "show", route.show ?? "inbox");
  TEXT.write(query, "answered_by", route.show === "done" ? (route.answeredBy ?? []).join(",") : "");
  SORT.write(query, "sort", route.sort ?? "newest");
  GROUP.write(query, "group", route.group ?? "priority");
  for (const field of INBOX_FILTER_FIELDS) {
    TEXT.write(query, field, (route.filters?.[field] ?? []).join(","));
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
