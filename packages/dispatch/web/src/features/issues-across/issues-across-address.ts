import { useCallback, useMemo } from "react";

import {
  addressPath,
  choiceParam,
  repeatedParam,
  textParam,
  useAddressNavigate,
  useAddressParams,
  usePageAddress,
} from "../../lib/page-address";

const VIEW = choiceParam(["mine", "triage", "pinned", "all"] as const, "all");
const GROUP = choiceParam(["", "project", "status", "priority"] as const, "");
const SORT = choiceParam(["rank", "priority", "updated", "created"] as const, "rank");
const LAYOUT = choiceParam(["list", "board"] as const, "list");
const TEXT = textParam();
const REPEATED = repeatedParam();
const ARRAY_FIELDS = ["project", "status", "priority", "label", "withoutLabel"] as const;
const URL_KEY = {
  project: "project",
  status: "status",
  priority: "priority",
  label: "label",
  withoutLabel: "without_label",
} as const;

export interface IssuesAcrossParams {
  view: "mine" | "triage" | "pinned" | "all";
  project: string[];
  status: string[];
  priority: string[];
  label: string[];
  withoutLabel: string[];
  assignee?: string;
  q?: string;
  group?: "project" | "status" | "priority";
  sort: "rank" | "priority" | "updated" | "created";
  roots: boolean;
  parent?: string;
  subtree: boolean;
  layout: "list" | "board";
}

export function readIssuesAcrossAddress(params: URLSearchParams): IssuesAcrossParams {
  const view = VIEW.read(params, "view");
  const roots = params.get("roots") === "1";
  const parent = roots ? undefined : TEXT.read(params, "parent") || undefined;
  return {
    view,
    project: [...new Set(REPEATED.read(params, "project").filter(Boolean))].sort(),
    status:
      view === "triage" ? [] : [...new Set(REPEATED.read(params, "status").filter(Boolean))].sort(),
    priority: [...new Set(REPEATED.read(params, "priority").filter(Boolean))].sort(),
    label: [...new Set(REPEATED.read(params, "label").filter(Boolean))].sort(),
    withoutLabel: [...new Set(REPEATED.read(params, "without_label").filter(Boolean))].sort(),
    assignee: view === "mine" ? undefined : TEXT.read(params, "assignee") || undefined,
    q: TEXT.read(params, "q") || undefined,
    group: GROUP.read(params, "group") || undefined,
    sort: SORT.read(params, "sort"),
    roots,
    parent,
    subtree: parent !== undefined && params.get("subtree") === "1",
    layout: LAYOUT.read(params, "layout"),
  };
}

export function writeIssuesAcrossAddress(address: IssuesAcrossParams): URLSearchParams {
  const result = new URLSearchParams();
  VIEW.write(result, "view", address.view);
  for (const field of ARRAY_FIELDS) {
    REPEATED.write(
      result,
      URL_KEY[field],
      field === "status" && address.view === "triage" ? [] : address[field]
    );
  }
  TEXT.write(result, "assignee", address.view === "mine" ? "" : (address.assignee ?? ""));
  TEXT.write(result, "q", address.q ?? "");
  GROUP.write(result, "group", address.group ?? "");
  SORT.write(result, "sort", address.sort);
  if (address.roots) result.set("roots", "1");
  else if (address.parent) {
    TEXT.write(result, "parent", address.parent);
    if (address.subtree) result.set("subtree", "1");
  }
  LAYOUT.write(result, "layout", address.layout);
  return result;
}

export function changeIssuesAcrossAddress(
  current: IssuesAcrossParams,
  patch: Partial<IssuesAcrossParams>
): IssuesAcrossParams {
  const next = { ...current, ...patch };
  if (patch.roots === true) {
    next.parent = undefined;
    next.subtree = false;
  } else if (patch.parent) next.roots = false;
  return readIssuesAcrossAddress(writeIssuesAcrossAddress(next));
}

export function acrossParams(address: IssuesAcrossParams): Record<string, string | string[]> {
  const sort =
    address.sort === "updated" || address.sort === "created" ? `-${address.sort}` : address.sort;
  const query: Record<string, string | string[]> = { sort };
  for (const field of ARRAY_FIELDS) {
    if (address[field].length !== 0) query[URL_KEY[field]] = address[field];
  }
  if (address.view === "triage") query.status = ["triage"];
  if (address.view === "pinned") query.pinned = "true";
  const assignee = address.view === "mine" ? "me" : address.assignee;
  if (assignee) query.assignee = [assignee];
  if (address.q) query.q = address.q;
  if (address.group) query.group = address.group;
  if (address.roots) query.roots = "true";
  else if (address.parent) query[address.subtree ? "ancestor" : "parent"] = address.parent;
  return query;
}

export function useIssuesAcrossAddress() {
  const params = useAddressParams();
  const { hash, pathname } = usePageAddress();
  const navigate = useAddressNavigate();
  const address = useMemo(() => readIssuesAcrossAddress(params), [params]);
  const change = useCallback(
    (patch: Partial<IssuesAcrossParams>, replace = false) => {
      const next = writeIssuesAcrossAddress(changeIssuesAcrossAddress(address, patch));
      if (next.toString() !== params.toString())
        navigate(addressPath(pathname, next, hash), { replace });
    },
    [address, hash, navigate, params, pathname]
  );
  return [address, change] as const;
}
