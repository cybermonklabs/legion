import { Button, Row, RowFragment, RowGrid, RowState, RowWords } from "@legion/design";
import { ChevronIcon, DisclosureToggle } from "@legion/design/components/DisclosureToggle";
import { StatusPill } from "@legion/design/components/Pill";
import { TruncatedText } from "@legion/design/components/TruncatedText";
import { placeInView } from "@legion/design/shell/readers-place";
import { textPrimaryOnSurface } from "@legion/design/theme/classes";
import {
  borderDefault,
  card,
  dangerText,
  disclosureButtonText,
  linkHoverText,
  linkText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "@legion/design/theme/shell-classes";
import { useQuery } from "@tanstack/react-query";
import { type MouseEventHandler, type ReactNode, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { issueQuery } from "../../api/queries";
import type {
  ArchitectureComponentRead,
  ArchitectureTree,
  ArchitectureTreeIssue,
} from "../../api/types";
import { GitHubLink } from "../issue/GitHubLink";
import { statusText } from "../project/board-model";
import { MarkdownBody } from "../refs/MarkdownBody";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { Timestamp } from "../refs/Timestamp";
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
 * `depends_on` as links to those components, and the `external` badge. History is not in this
 * slice. A row's chevron expands the issue's children in place; which rows are expanded is kept
 * in `sessionStorage` per project and component, and on mount with `?component=` set the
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
  const dependencies = (component.depends_on ?? []).map((id) => ({
    id,
    title: (tree.components ?? []).find((candidate) => candidate.id === id)?.title,
  }));
  return (
    <section
      aria-labelledby={headingId}
      className={`rounded-card border p-4 ${card} ${borderDefault}`}
      data-testid="component-details"
      ref={section}
    >
      <Row>
        <RowGrid>
          <RowWords>
            <div className="flex flex-wrap items-baseline gap-x-3 gap-y-1">
              <h2 className={`type-title font-semibold ${textPrimaryOnSurface}`} id={headingId}>
                {component.title}
              </h2>
              <code className={`type-meta ${textMutedOnSurface}`}>{component.id}</code>
            </div>
          </RowWords>
          <RowState>
            <span className={`type-meta ${textMutedOnSurface}`}>
              {component.external
                ? "external"
                : `${component.done}/${component.total} issues done${
                    component.total !== component.own_total
                      ? ` · ${component.own_done}/${component.own_total} on this component itself`
                      : ""
                  }`}
            </span>
          </RowState>
        </RowGrid>
      </Row>

      <h3 className={`mt-4 type-body font-semibold ${textSecondaryOnSurface}`}>Work</h3>
      {issues.length === 0 ? (
        <p className={`mt-1 type-body ${textMutedOnSurface}`}>
          {component.external
            ? "External components carry no work."
            : "No issues name this component or anything inside it."}
        </p>
      ) : (
        <>
          {open.length === 0 ? (
            <p className={`mt-1 type-body ${textMutedOnSurface}`}>Every issue here is done.</p>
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

      <h3 className={`mt-4 type-body font-semibold ${textSecondaryOnSurface}`}>
        Code &amp; definition
      </h3>
      {component.prose.trim() === "" ? (
        <p className={`mt-1 type-body ${textMutedOnSurface}`}>No description in the model.</p>
      ) : (
        <div className={`mt-1 type-body ${textSecondaryOnSurface}`}>
          {/* No `source`: why a component's prose is no record is the reading list's
              `component-prose` (`DISPATCH_READING_SURFACES`). */}
          <MarkdownBody
            markdown={component.prose}
            surface="component-prose"
            tree={component.prose_tree}
          />
        </div>
      )}
      <dl
        className={`mt-2 grid gap-x-4 gap-y-1 type-body sm:grid-cols-[auto_1fr] ${textSecondaryOnSurface}`}
      >
        <dt className="font-medium">Repository</dt>
        <dd>
          <code className="type-meta">{component.source}</code>
        </dd>
        <dt className="font-medium">Paths</dt>
        <dd>
          {(component.paths ?? []).length === 0 ? (
            <span className={textMutedOnSurface}>None declared</span>
          ) : (
            <ul className="flex flex-wrap gap-x-3 gap-y-1">
              {(component.paths ?? []).map((path) => (
                <li key={path}>
                  <code className="type-meta">{path}</code>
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
            <ul className="flex flex-wrap gap-x-3 gap-y-1">
              {dependencies.map((dependency) => (
                <li key={dependency.id}>
                  <Link
                    className={`${linkText} ${linkHoverText}`}
                    {...componentLink(dependency.id)}
                  >
                    {dependency.title ?? dependency.id}
                  </Link>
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
    return <span className={`type-meta ${textMutedOnSurface}`}>inherited</span>;
  }
  if (issue.attached === "contained" && issue.via !== undefined) {
    return <span className={`type-meta ${textMutedOnSurface}`}>in {issue.via}</span>;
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
    <li className={`rounded-card border ${borderDefault}`} data-testid={`work-${issue.key}`}>
      <Row className="px-2 py-1">
        <RowGrid composition="fragments">
          <RowFragment id="work-fold" place="fold">
            <Button
              aria-expanded={expanded}
              aria-label={
                expanded ? `Collapse children of ${issue.key}` : `Expand children of ${issue.key}`
              }
              className={`size-11 shrink-0 md:size-8 ${disclosureButtonText}`}
              iconOnly
              onClick={onToggle}
              variant="ghost"
            >
              <ChevronIcon expanded={expanded} />
            </Button>
          </RowFragment>
          <RowFragment id="work-title" place="words">
            <Link
              className={`flex min-w-0 flex-1 font-medium ${linkText} ${linkHoverText}`}
              to={buildIssuePath({ key: issue.key, kind: "issue" })}
              {...referenceTriggerProps({ key: issue.key, kind: "issue" })}
            >
              <TruncatedText className="min-w-0 flex-1">
                {issue.key} · {issue.title}
              </TruncatedText>
            </Link>
          </RowFragment>
          <RowFragment id="work-status" place="status">
            <StatusPill>{statusText(issue.status)}</StatusPill>
          </RowFragment>
          <RowFragment id="work-time" place="attribution">
            <Timestamp
              at={issue.updated_at}
              className={`type-meta ${textMutedOnSurface}`}
              ownStop
            />
          </RowFragment>
          <RowFragment id="work-context" place="context">
            {(issue.external_links ?? []).map((link) => (
              <span className="flex items-center" key={link.url}>
                <GitHubLink link={link} />
              </span>
            ))}
            <AttachedMarker issue={issue} />
          </RowFragment>
        </RowGrid>
      </Row>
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
    return <p className={`px-3 pb-2 type-meta ${textMutedOnSurface}`}>Loading children…</p>;
  }
  if (detail.isError) {
    return <p className={`px-3 pb-2 type-meta ${dangerText}`}>Could not load the children.</p>;
  }
  const children = detail.data.children ?? [];
  if (children.length === 0) {
    return <p className={`px-3 pb-2 type-meta ${textMutedOnSurface}`}>No child issues.</p>;
  }
  return (
    <ul aria-label={`Children of ${parent}`} className="space-y-1 px-3 pb-2 pl-8">
      {children.map((child) => {
        const placement = placeChild(tree, component, child.key);
        const dimmed = placement.kind !== "here";
        return (
          <li
            className={`flex flex-wrap items-center gap-x-3 gap-y-1 type-body ${dimmed ? "opacity-60" : ""}`}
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
                className={`type-meta ${textSecondaryOnSurface} ${linkHoverText}`}
                {...componentLink(placement.component)}
              >
                elsewhere · {placement.component}
              </Link>
            ) : placement.kind === "not-architectural" ? (
              <span className={`type-meta ${textMutedOnSurface}`}>not architectural</span>
            ) : placement.kind === "unassigned" ? (
              <span className={`type-meta ${textMutedOnSurface}`}>unassigned</span>
            ) : placement.kind === "uncounted" ? (
              <span className={`type-meta ${textMutedOnSurface}`}>not counted</span>
            ) : null}
          </li>
        );
      })}
    </ul>
  );
}
