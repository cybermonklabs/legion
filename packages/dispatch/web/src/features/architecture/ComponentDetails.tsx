import { useQuery } from "@tanstack/react-query";
import { type MouseEventHandler, type ReactNode, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { issueQuery } from "../../api/queries";
import type {
  ArchitectureComponentRead,
  ArchitectureTree,
  ArchitectureTreeDependency,
  ArchitectureTreeIssue,
} from "../../api/types";
import { ChevronIcon, DisclosureToggle } from "../../components/DisclosureToggle";
import { Timestamp } from "../../components/list/age";
import { StatusPill } from "../../components/list/status";
import { TruncatedText } from "../../components/TruncatedText";
import { badgeLow, textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  disclosureButtonText,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { placeInView } from "../doc/readers-place";
import { GitHubLink } from "../issue/GitHubLink";
import { statusText } from "../project/board-model";
import { MarkdownBody } from "../refs/MarkdownBody";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { WHOLE_TEXT } from "../refs/task-comments";
import { expansionStorageKey, placeChild, splitWork } from "./logic/architecture-model";

function readExpansion(storageKey: string): string[] {
  try {
    const raw = window.sessionStorage.getItem(storageKey);
    const parsed: unknown = raw === null ? [] : JSON.parse(raw);
    return Array.isArray(parsed) ? parsed.filter((key) => typeof key === "string") : [];
  } catch {
    return [];
  }
}

/** What a link to a component carries: the address of that component, which is its `href`, and
 *  the click that moves the page there (`componentLink` in `ArchitecturePage.tsx`). */
export interface ComponentLinkProps {
  readonly onClick: MouseEventHandler<HTMLAnchorElement>;
  readonly to: string;
}

/**
 * A component's details, full width under the rows once `?component=` names it (spec items 7,
 * 9–11): **Work** — its own issue rows, unfinished first by lifecycle status then newest
 * activity, the done ones behind `Show N done`; then **Code & definition** — the prose, the
 * repository whose architecture files define it (its source), `paths` in that repository,
 * what it depends on as links to those components, each with the edge's kind (build or runtime,
 * none for an edge stored before the kinds), and the `external` badge. A Dispatch from before
 * the kinds sends `depends_on` alone, and the list is read from it, with no kinds. History is not
 * in this slice. A row's chevron expands the issue's children in place; which rows are expanded
 * is kept in `sessionStorage` per project and component, and on mount with `?component=` set the
 * section scrolls into view once, so Back from an issue page lands where the reader left.
 */
export function ComponentDetails({
  component,
  componentLink,
  project,
  tree,
}: {
  component: ArchitectureComponentRead;
  componentLink: (id: string) => ComponentLinkProps;
  project: string;
  tree: ArchitectureTree;
}): ReactNode {
  const storageKey = expansionStorageKey(project, component.id);
  const [expanded, setExpanded] = useState<string[]>(() => readExpansion(storageKey));
  const [showDone, setShowDone] = useState(false);
  const section = useRef<HTMLElement>(null);
  useEffect(() => {
    const drawn = section.current;
    if (drawn !== null) placeInView(drawn, { block: "nearest" });
  }, []);
  const toggleExpanded = (key: string) => {
    setExpanded((current) => {
      const next = current.includes(key)
        ? current.filter((candidate) => candidate !== key)
        : [...current, key];
      window.sessionStorage.setItem(storageKey, JSON.stringify(next));
      return next;
    });
  };
  const issues = component.issues ?? [];
  const { done, open } = splitWork(issues);
  /** The rows of one Work list, open or done. */
  const workRows = (list: readonly ArchitectureTreeIssue[]): ReactNode =>
    list.map((issue) => (
      <WorkRow
        component={component.id}
        componentLink={componentLink}
        expanded={expanded.includes(issue.key)}
        issue={issue}
        key={issue.key}
        onToggle={() => toggleExpanded(issue.key)}
        tree={tree}
      />
    ));
  const headingId = `component-details-${component.id}`;
  const edges: readonly ArchitectureTreeDependency[] =
    component.dependencies ?? (component.depends_on ?? []).map((id) => ({ id, kind: null }));
  const dependencies = edges.map(({ id, kind }) => ({
    id,
    kind,
    title: (tree.components ?? []).find((candidate) => candidate.id === id)?.title,
  }));
  return (
    <section
      aria-labelledby={headingId}
      className={`rounded-xl border p-4 ${card} ${borderDefault}`}
      data-testid="component-details"
      ref={section}
    >
      <header className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <h2 className={`text-lg font-semibold ${textPrimaryOnSurface}`} id={headingId}>
          {component.title}
        </h2>
        <code className={`text-xs ${textMutedOnSurface}`}>{component.id}</code>
        {component.external ? (
          <span
            className={`rounded-full px-2 py-0.5 text-xs font-medium ${badgeLow.bg} ${badgeLow.text}`}
          >
            external
          </span>
        ) : null}
        {component.external ? null : (
          <span className={`text-sm ${textSecondaryOnSurface}`}>
            {component.done}/{component.total} issues done
            {component.total !== component.own_total
              ? ` · ${component.own_done}/${component.own_total} on this component itself`
              : null}
          </span>
        )}
      </header>

      <h3 className={`mt-4 text-sm font-semibold ${textSecondaryOnSurface}`}>Work</h3>
      {issues.length === 0 ? (
        <p className={`mt-1 text-sm ${textMutedOnSurface}`}>
          {component.external
            ? "External components carry no work."
            : "No issues name this component or anything inside it."}
        </p>
      ) : (
        <>
          {open.length === 0 ? (
            <p className={`mt-1 text-sm ${textMutedOnSurface}`}>Every issue here is done.</p>
          ) : (
            <ul aria-label={`Open work on ${component.title}`} className="mt-1 space-y-1">
              {workRows(open)}
            </ul>
          )}
          {done.length === 0 ? null : (
            <div className="mt-2">
              <DisclosureToggle
                expanded={showDone}
                label={`${showDone ? "Hide" : "Show"} ${done.length} done`}
                onToggle={() => setShowDone((current) => !current)}
                textClassName={textSecondaryOnSurface}
              />
              {showDone ? (
                <ul aria-label={`Done work on ${component.title}`} className="space-y-1">
                  {workRows(done)}
                </ul>
              ) : null}
            </div>
          )}
        </>
      )}

      <h3 className={`mt-4 text-sm font-semibold ${textSecondaryOnSurface}`}>
        Code &amp; definition
      </h3>
      {component.prose.trim() === "" ? (
        <p className={`mt-1 text-sm ${textMutedOnSurface}`}>No description in the model.</p>
      ) : (
        <div className={`mt-1 text-sm ${textSecondaryOnSurface}`}>
          {/* No `source`: why a component's prose is no record is the reading list's
              `component-prose` (`DISPATCH_READING_SURFACES`). */}
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={component.prose}
            surface="component-prose"
            tree={component.prose_tree}
            wholeText
          />
        </div>
      )}
      <dl
        className={`mt-2 grid gap-x-4 gap-y-1 text-sm sm:grid-cols-[auto_1fr] ${textSecondaryOnSurface}`}
      >
        <dt className="font-medium">Repository</dt>
        <dd>
          <code className="text-xs">{component.source}</code>
        </dd>
        <dt className="font-medium">Paths</dt>
        <dd>
          {(component.paths ?? []).length === 0 ? (
            <span className={textMutedOnSurface}>None declared</span>
          ) : (
            <ul className="flex flex-wrap gap-x-3 gap-y-1">
              {(component.paths ?? []).map((path) => (
                <li key={path}>
                  <code className="text-xs">{path}</code>
                </li>
              ))}
            </ul>
          )}
        </dd>
        <dt className="font-medium">Depends on</dt>
        <dd>
          {dependencies.length === 0 ? (
            <span className={textMutedOnSurface}>Nothing</span>
          ) : (
            <ul
              aria-label={`${component.title} depends on`}
              className="flex flex-wrap gap-x-3 gap-y-1"
            >
              {dependencies.map((dependency) => (
                <li key={dependency.id}>
                  {dependency.title === undefined ? (
                    <code className="text-xs" title="Not in the current model">
                      {dependency.id}
                    </code>
                  ) : (
                    <Link
                      className={`${linkText} ${linkHoverText}`}
                      {...componentLink(dependency.id)}
                    >
                      {dependency.title}
                    </Link>
                  )}
                  {dependency.kind === null ? null : (
                    <span className={`text-xs ${textMutedOnSurface}`}> {dependency.kind}</span>
                  )}
                </li>
              ))}
            </ul>
          )}
        </dd>
      </dl>
    </section>
  );
}

function AttachedMarker({ issue }: { issue: ArchitectureTreeIssue }): ReactNode {
  if (issue.attached === "inherited") {
    return <span className={`text-xs ${textMutedOnSurface}`}>inherited</span>;
  }
  if (issue.attached === "contained" && issue.via !== undefined) {
    return <span className={`text-xs ${textMutedOnSurface}`}>in {issue.via}</span>;
  }
  return null;
}

/** One issue of a component's Work section (spec decision 3: key, title, status, newest
 *  activity, PR links — not assignee, not priority), with a chevron that expands its children. */
function WorkRow({
  component,
  componentLink,
  expanded,
  issue,
  onToggle,
  tree,
}: {
  component: string;
  componentLink: (id: string) => ComponentLinkProps;
  expanded: boolean;
  issue: ArchitectureTreeIssue;
  onToggle: () => void;
  tree: ArchitectureTree;
}): ReactNode {
  return (
    <li className={`rounded-lg border ${borderDefault}`} data-testid={`work-${issue.key}`}>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 px-2 py-1">
        <button
          aria-expanded={expanded}
          aria-label={
            expanded ? `Collapse children of ${issue.key}` : `Expand children of ${issue.key}`
          }
          className={`grid size-11 shrink-0 place-items-center rounded md:size-8 ${disclosureButtonText}`}
          onClick={onToggle}
          type="button"
        >
          <ChevronIcon expanded={expanded} />
        </button>
        {/* Below `sm` the title takes the rest of its own line (basis-full, minus the
            chevron) so the pill and timestamp wrap under it instead of squeezing a
            90 px title into "CORE-1 · We"; from `sm` everything shares one row. */}
        <div className="flex min-w-0 flex-1 basis-[calc(100%-3.5rem)] items-center sm:basis-0">
          <Link
            className={`flex min-w-0 flex-1 font-medium ${linkText} ${linkHoverText}`}
            to={buildIssuePath({ key: issue.key, kind: "issue" })}
            {...referenceTriggerProps({ key: issue.key, kind: "issue" })}
          >
            <TruncatedText className="min-w-0 flex-1">
              {issue.key} · {issue.title}
            </TruncatedText>
          </Link>
        </div>
        <StatusPill>{statusText(issue.status)}</StatusPill>
        <Timestamp at={issue.updated_at} className={`text-xs ${textMutedOnSurface}`} />
        {(issue.external_links ?? []).map((link) => (
          <span className="flex items-center" key={link.url}>
            <GitHubLink link={link} />
          </span>
        ))}
        <AttachedMarker issue={issue} />
      </div>
      {expanded ? (
        <IssueChildren
          component={component}
          componentLink={componentLink}
          parent={issue.key}
          tree={tree}
        />
      ) : null}
    </li>
  );
}

/** The expanded children of a work row (spec item 9), read from the issue's own detail (the
 *  `["issue", key]` query the issue page shares) and placed against the tree: a child whose row
 *  is this component's renders as a full row; one counted under another component, declared not
 *  architectural, or unassigned renders dimmed with a note saying which. */
function IssueChildren({
  component,
  componentLink,
  parent,
  tree,
}: {
  component: string;
  componentLink: (id: string) => ComponentLinkProps;
  parent: string;
  tree: ArchitectureTree;
}): ReactNode {
  const detail = useQuery(issueQuery(parent));
  if (detail.isPending) {
    return <p className={`px-3 pb-2 text-xs ${textMutedOnSurface}`}>Loading children…</p>;
  }
  if (detail.isError) {
    return <p className={`px-3 pb-2 text-xs ${dangerText}`}>Could not load the children.</p>;
  }
  const children = detail.data.children ?? [];
  if (children.length === 0) {
    return <p className={`px-3 pb-2 text-xs ${textMutedOnSurface}`}>No child issues.</p>;
  }
  return (
    <ul aria-label={`Children of ${parent}`} className="space-y-1 px-3 pb-2 pl-12">
      {children.map((child) => {
        const placement = placeChild(tree, component, child.key);
        const dimmed = placement.kind !== "here";
        return (
          <li
            className={`flex flex-wrap items-center gap-x-3 gap-y-1 text-sm ${dimmed ? "opacity-60" : ""}`}
            data-placement={placement.kind}
            key={child.key}
          >
            <Link
              className={`flex min-w-0 max-w-full ${linkText} ${linkHoverText}`}
              to={buildIssuePath({ key: child.key, kind: "issue" })}
              {...referenceTriggerProps({ key: child.key, kind: "issue" })}
            >
              <TruncatedText className="min-w-0 flex-1">
                {child.key} · {child.title}
              </TruncatedText>
            </Link>
            <StatusPill>{statusText(child.status)}</StatusPill>
            {placement.kind === "elsewhere" ? (
              <Link
                className={`text-xs ${textSecondaryOnSurface} ${linkHoverText}`}
                {...componentLink(placement.component)}
              >
                elsewhere · {placement.component}
              </Link>
            ) : placement.kind === "not-architectural" ? (
              <span className={`text-xs ${textMutedOnSurface}`}>not architectural</span>
            ) : placement.kind === "unassigned" ? (
              <span className={`text-xs ${textMutedOnSurface}`}>unassigned</span>
            ) : placement.kind === "uncounted" ? (
              <span className={`text-xs ${textMutedOnSurface}`}>not counted</span>
            ) : null}
          </li>
        );
      })}
    </ul>
  );
}
