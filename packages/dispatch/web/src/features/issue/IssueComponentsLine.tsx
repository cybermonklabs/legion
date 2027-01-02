import type { IssueComponents, IssueDetails } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useState } from "react";
import { Link } from "react-router-dom";
import { api } from "../../api/client";
import { projectArchitectureSourcesQuery } from "../../api/queries";
import { useFailedRead } from "../../api/query-client";
import { CappedGroup } from "../../components/CappedGroup";
import { QueryError } from "../../components/QueryError";
import {
  type PageWords,
  usePageWords,
  useTooltips,
  withoutEllipsis,
} from "../../components/tooltips";
import {
  badgeHigh,
  badgePrimary,
  pageFailedText,
  pageLabelChip,
  pageWaitingChip,
} from "../../theme/classes";
import {
  dangerText,
  linkHoverText,
  linkText,
  pageInkText,
  pageMutedText,
  pageQuietText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { ComponentPicker } from "../architecture/ComponentPicker";
import { MarkdownBody } from "../refs/MarkdownBody";
import { buildIssuePath } from "../refs/page-routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import { ARCHITECTURE_SOURCES_HEADING_ID } from "../settings/ArchitectureSourcesSection";
import { useDetailsRefusal } from "./HeaderDetails";
import { useIssueComponents } from "./useIssueComponents";

export const SOURCES_LOADING = "Loading architecture sources…";
export const NO_SOURCE = "This project has no architecture source to take components from.";
export const ADD_SOURCE = "Add one in Settings";
export const ADD_SOURCE_PATH = `/settings#${ARCHITECTURE_SOURCES_HEADING_ID}`;

function editsOwnSet(components: Pick<IssueComponents, "inherited_from" | "mode">): boolean {
  return components.mode === "explicit" && components.inherited_from === null;
}

export function componentsControlName(
  issueKey: string,
  inside: {
    readonly components: Pick<IssueComponents, "inherited_from" | "mode">;
    readonly saving: boolean;
    readonly words: Pick<PageWords, "ANSWER_LINES" | "CONTROL_LABELS">;
  } | null
): string {
  if (inside === null || (!inside.saving && editsOwnSet(inside.components))) {
    return `Edit components of ${issueKey}`;
  }
  const { words } = inside;
  const drawn = inside.saving
    ? withoutEllipsis(words.ANSWER_LINES.saving_components)
    : words.CONTROL_LABELS.components_set;
  return `${drawn} ${words.CONTROL_LABELS.control_name_of} ${issueKey}`;
}

export function componentChipIds(
  components: Pick<IssueComponents, "ids" | "mode" | "unknown">
): readonly string[] {
  return components.mode === "explicit"
    ? [...(components.ids ?? []), ...(components.unknown ?? [])]
    : [];
}

export const COMPONENT_CHIP = "[data-component-chip]";

export type ComponentSources =
  | { readonly state: "none" }
  | {
      readonly error: unknown;
      readonly failure: number;
      readonly retry: () => void;
      readonly retrying: boolean;
      readonly state: "failed";
    };

export function IssueComponentsLine({
  children: saySources,
  inRow = false,
  issue,
  limit,
  onAdd,
  whenRefused,
}: {
  children?: (sources: ComponentSources) => ReactNode;
  inRow?: boolean;
  issue: Pick<
    IssueDetails,
    "components" | "components_reason_tree" | "key" | "project" | "status" | "title"
  >;
  limit?: number;
  onAdd?: (count: number) => void;
  whenRefused?: ReactNode;
}): ReactNode {
  const tooltips = useTooltips();
  const page = usePageWords();
  const inDetails = page !== null && inRow;
  const { components } = issue;
  const drawnChips =
    limit === undefined ? undefined : new Set(componentChipIds(components).slice(0, limit));
  const sourcesQuery = projectArchitectureSourcesQuery(issue.project);
  const sources = useQuery(sourcesQuery);
  const failedSources = useFailedRead(sourcesQuery.queryKey);
  const [pickerOpen, setPickerOpen] = useState(false);
  const chosen = editsOwnSet(components) ? (components.ids ?? []) : [];
  const namesComponents = components.mode === "explicit" && (components.ids ?? []).length > 0;
  const tree = useQuery({
    queryKey: ["architecture", issue.project],
    queryFn: () => api.getArchitecture(issue.project),
    enabled: pickerOpen || (inDetails && namesComponents),
  });
  const componentName = (id: string) =>
    inDetails
      ? ((tree.data?.components ?? []).find((component) => component.id === id)?.title ?? id)
      : id;
  const part = "min-w-0 [overflow-wrap:anywhere]";
  const value = "max-w-full [overflow-wrap:anywhere]";
  const quiet = page === null ? textMutedOnSurface : pageQuietText;
  const write = useIssueComponents(issue);
  useDetailsRefusal(write.error, write.stopped);
  const inheritedFrom =
    components.inherited_from === null ? null : (
      <span className={`${part} text-xs ${quiet}`} {...page?.pageChrome}>
        {page?.CONTROL_LABELS.components_inherited_from ?? "inherited from"}{" "}
        <Link
          className={`dispatch-inline-link underline ${page === null ? `${linkText} ${linkHoverText}` : `${pageInkText} ${value}`}`}
          to={buildIssuePath({ key: components.inherited_from, kind: "issue" })}
          {...page?.authorText}
        >
          {components.inherited_from}
        </Link>
      </span>
    );
  const reasonBody = (
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={components.reason ?? ""}
      surface="issue-components-reason"
      tree={issue.components_reason_tree}
      variant="inline"
      wholeText
    />
  );
  const chips = [
    ...(components.ids ?? []).map((id) => (
      <span
        className={`inline-flex min-h-5 ${part} items-center rounded-full px-2 text-xs font-medium ${page === null ? `${badgePrimary.bg} ${badgePrimary.text}` : pageLabelChip}`}
        data-component-chip={limit === undefined ? undefined : ""}
        hidden={drawnChips?.has(id) === false}
        key={id}
        {...page?.authorText}
      >
        {componentName(id)}
      </span>
    )),
    ...(components.unknown ?? []).map((id) => (
      <span
        className={`inline-flex min-h-5 ${part} items-center rounded-full px-2 text-xs font-medium ${page === null ? `${badgeHigh.bg} ${badgeHigh.text}` : pageWaitingChip}`}
        data-component-chip={limit === undefined ? undefined : ""}
        hidden={drawnChips?.has(id) === false}
        key={`retired-${id}`}
        title={tooltips ? `${id} is no longer in the project's architecture model` : undefined}
        {...page?.pageChrome}
      >
        {page === null ? (
          <>retired: {id}</>
        ) : (
          <>
            {page.CONTROL_LABELS.components_retired}:{" "}
            <span className={value} {...page.authorText}>
              {id}
            </span>
          </>
        )}
      </span>
    )),
  ];
  return (
    <div
      className={`flex min-w-0 flex-wrap items-center gap-2 text-sm ${page === null ? textSecondaryOnSurface : inDetails ? pageInkText : pageMutedText}`}
      data-testid="issue-components"
    >
      {page === null || inDetails ? null : (
        <span className="font-medium" {...page.pageChrome}>
          {`${page.PROPERTY_LABELS.components}:`}
        </span>
      )}
      {components.mode === "inherit" ? (
        <span className={quiet} {...page?.pageChrome}>
          {page?.CONTROL_LABELS.components_not_attached ?? "Not attached"}
        </span>
      ) : components.mode === "none" ? (
        <span className={page === null ? quiet : `min-w-0 ${quiet}`} {...page?.pageChrome}>
          {page === null ? "None" : page.CONTROL_LABELS.components_none} — {}
          {page === null ? (
            reasonBody
          ) : (
            <span className={value} {...page.authorText}>
              {reasonBody}
            </span>
          )}
        </span>
      ) : page === null ? (
        <CappedGroup className="contents" label="components" name="components">
          {chips}
        </CappedGroup>
      ) : (
        chips
      )}
      {inheritedFrom}
      {page === null || saySources === undefined
        ? null
        : sources.data === undefined
          ? failedSources === undefined
            ? null
            : saySources({
                error: failedSources.error,
                failure: sources.errorUpdateCount,
                retry: () => void sources.refetch({ cancelRefetch: false }),
                retrying: sources.isFetching,
                state: "failed",
              })
          : sources.data.length === 0
            ? saySources({ state: "none" })
            : null}
      {page !== null ? null : sources.isPending ? (
        <span className={`${part} text-xs ${quiet}`} role="status">
          {SOURCES_LOADING}
        </span>
      ) : sources.data === undefined ? (
        <QueryError
          error={sources.error}
          message="Components unavailable: this project's architecture sources could not be read."
          onRetry={() => sources.refetch()}
          retrying={sources.isFetching}
        />
      ) : sources.data.length === 0 ? (
        <span className={`${part} text-xs ${quiet}`}>
          {NO_SOURCE}{" "}
          <Link
            className={`dispatch-inline-link underline ${linkText} ${linkHoverText}`}
            to={ADD_SOURCE_PATH}
          >
            {ADD_SOURCE}
          </Link>
        </span>
      ) : null}
      {(sources.data?.length ?? 0) === 0 ? null : (
        <ComponentPicker
          components={tree.data?.components ?? []}
          error={tree.error === null ? null : tree.error.message}
          loading={tree.data === undefined && tree.error === null}
          onOpenChange={setPickerOpen}
          onSave={(ids) => {
            if (ids.some((id) => !chosen.includes(id))) onAdd?.(ids.length);
            void write.submit(ids.length === 0 ? { mode: "inherit" } : { ids, mode: "explicit" });
          }}
          saving={write.pending}
          selected={chosen}
          triggerAriaLabel={componentsControlName(
            issue.key,
            page === null ? null : { components, saving: write.pending, words: page }
          )}
        >
          {page === null ? (
            editsOwnSet(components) ? (
              "+"
            ) : (
              "Set components"
            )
          ) : (
            <span {...page.pageChrome}>
              {editsOwnSet(components) ? "+" : page.CONTROL_LABELS.components_set}
            </span>
          )}
        </ComponentPicker>
      )}
      {write.error === null ? null : whenRefused}
      {write.error === null ? null : (
        <span
          className={`${value} text-xs ${page === null ? dangerText : pageFailedText}`}
          role="alert"
          {...page?.authorText}
        >
          {write.error}
        </span>
      )}
    </div>
  );
}
