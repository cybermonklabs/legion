import { ISSUE_LABEL_MAX, MAX_ISSUE_LABELS } from "@legion/contracts/dispatch-api-constants";
import { goTrimSpace } from "@legion/contracts/go-blank";
import { stepCharacters } from "@legion/contracts/text-cut";
import { useCallback, useMemo } from "react";
import type { Query } from "../../api/paths";
import {
  addressPath,
  choiceParam,
  flagParam,
  repeatedParam,
  textParam,
  useAddressNavigate,
  useAddressParams,
  usePageAddress,
} from "../../lib/page-address";
import { isIssueStatus } from "../project/board-model";

const VIEW = choiceParam(["all", "mine", "triage", "pinned"] as const, "all");
const GROUP = choiceParam(["", "project", "status", "priority"] as const, "");
const SORT = choiceParam(["rank", "priority", "updated", "created"] as const, "rank");
const REPEATED = repeatedParam();
const TEXT = textParam();
const ROOTS = flagParam();
const FILTERS = ["project", "status", "priority", "label"] as const;
const SEARCH_LIMIT = 200;
const REPO_LABEL_PREFIX = "repo:";
const REPO_LABEL_MAX = REPO_LABEL_PREFIX.length + 39 + 1 + 100;

export const issuePriorityFilters: readonly string[] = ["0", "1", "2", "3", "none"];

export interface IssuesAcrossParams {
  readonly view: "all" | "mine" | "triage" | "pinned";
  readonly group?: "project" | "status" | "priority" | undefined;
  readonly sort?: "rank" | "priority" | "updated" | "created" | undefined;
  readonly assignee?: string | undefined;
  readonly withoutLabel?: readonly string[] | undefined;
  readonly subtree?: boolean | undefined;
  readonly project: readonly string[];
  readonly status: readonly string[];
  readonly priority: readonly string[];
  readonly label: readonly string[];
  readonly q: string;
  readonly roots: boolean;
  readonly parent: string;
}

function distinctValues(values: readonly string[]): string[] {
  return [...new Set(values.map((value) => value.trim()).filter(Boolean))].sort();
}

export function normalizeLabelFilter(value: string): string | undefined {
  const label = goTrimSpace(value);
  const limit = label.toLowerCase().startsWith(REPO_LABEL_PREFIX)
    ? REPO_LABEL_MAX
    : ISSUE_LABEL_MAX;
  return label.length > 0 && label.length <= limit ? label : undefined;
}

function labelFilters(values: readonly string[]): string[] {
  const labels = values.map(normalizeLabelFilter).filter((label) => label !== undefined);
  return [...new Set(labels)].sort().slice(0, MAX_ISSUE_LABELS);
}

export function readIssuesAcrossAddress(params: URLSearchParams): IssuesAcrossParams {
  const view = VIEW.read(params, "view");
  const roots = ROOTS.read(params, "roots");
  const q = TEXT.read(params, "q");
  const parent = roots ? "" : TEXT.read(params, "parent").trim();
  const group = GROUP.read(params, "group");
  const sort = SORT.read(params, "sort");
  const assignee = view === "mine" ? "" : TEXT.read(params, "assignee").trim();
  const withoutLabel = labelFilters(REPEATED.read(params, "without_label"));
  return {
    view,
    project: distinctValues(REPEATED.read(params, "project")),
    status:
      view === "triage"
        ? []
        : distinctValues(REPEATED.read(params, "status")).filter(isIssueStatus),
    priority: distinctValues(REPEATED.read(params, "priority")).filter((value) =>
      issuePriorityFilters.includes(value)
    ),
    label: labelFilters(REPEATED.read(params, "label")),
    q: q.slice(0, stepCharacters(q, 0, SEARCH_LIMIT)),
    roots,
    parent,
    ...(parent && ROOTS.read(params, "subtree") ? { subtree: true } : {}),
    ...(group ? { group } : {}),
    ...(sort !== "rank" ? { sort } : {}),
    ...(assignee ? { assignee } : {}),
    ...(withoutLabel.length ? { withoutLabel } : {}),
  };
}

export function writeIssuesAcrossAddress(address: IssuesAcrossParams): URLSearchParams {
  const result = new URLSearchParams();
  VIEW.write(result, "view", address.view);
  for (const field of FILTERS) {
    if (field === "status" && address.view === "triage") continue;
    REPEATED.write(
      result,
      field,
      field === "label" ? labelFilters(address.label) : distinctValues(address[field])
    );
  }
  TEXT.write(result, "q", address.q.slice(0, stepCharacters(address.q, 0, SEARCH_LIMIT)));
  ROOTS.write(result, "roots", address.roots);
  if (!address.roots) TEXT.write(result, "parent", address.parent.trim());
  if (!address.roots && address.parent.trim() && address.subtree) ROOTS.write(result, "subtree", true);
  if (address.view !== "mine") TEXT.write(result, "assignee", address.assignee?.trim() ?? "");
  REPEATED.write(result, "without_label", labelFilters(address.withoutLabel ?? []));
  GROUP.write(result, "group", address.group ?? "");
  SORT.write(result, "sort", address.sort ?? "rank");
  return result;
}

export function changeIssuesAcrossAddress(
  current: IssuesAcrossParams,
  patch: Partial<IssuesAcrossParams>
): IssuesAcrossParams {
  const next = { ...current, ...patch };
  if (patch.roots) next.parent = "";
  else if (patch.parent?.trim()) next.roots = false;
  return readIssuesAcrossAddress(writeIssuesAcrossAddress(next));
}

export function acrossParams(address: IssuesAcrossParams): Query<"/api/v2/issues", "get"> {
  const statuses = address.view === "triage" ? ["triage"] : address.status;
  const query: Query<"/api/v2/issues", "get"> = {
    ...(statuses.length === 0 ? { open: true } : { status: [...statuses] }),
    sort: address.sort === "updated" ? "-updated"
      : address.sort === "created" ? "-created" : address.sort ?? "rank",
  };
  for (const field of ["project", "priority", "label"] as const) {
    if (address[field].length > 0) query[field] = [...address[field]];
  }
  if (address.view === "pinned") query.pinned = true;
  if (address.view === "mine") query.assignee = "me";
  else if (address.assignee) query.assignee = address.assignee;
  if (address.withoutLabel?.length) query.without_label = [...address.withoutLabel];
  if (address.group) query.group = address.group;
  const q = address.q.trim();
  if (q) query.q = q;
  if (address.roots) query.roots = true;
  else if (address.parent && address.subtree) query.ancestor = address.parent;
  else if (address.parent) query.parent = address.parent;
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
      if (next.toString() !== params.toString()) {
        navigate(addressPath(pathname, next, hash), { replace });
      }
    },
    [address, hash, navigate, params, pathname]
  );
  return [address, change] as const;
}
