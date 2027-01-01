import { Badge, Button, IconButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  type MouseEventHandler,
  type ReactNode,
  type Ref,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";
import { usePageRead } from "../../api/page-error";
import { issueQuery } from "../../api/queries";
import type {
  ArchitectureComponentRead,
  ArchitectureTree,
  ArchitectureTreeDependency,
  ArchitectureTreeIssue,
} from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { StatusPill } from "../../components/list/status";
import { TruncatedText } from "../../components/TruncatedText";
import { textPrimaryOnSurface } from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  card,
  dangerText,
  linkHoverText,
  linkText,
  pressClearance,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { classifyIssueQueryParagraph } from "../doc/document-paragraphs";
import { placeInView } from "../doc/readers-place";
import { GitHubLink } from "../issue/GitHubLink";
import { statusText } from "../project/board-model";
import { MarkdownBody } from "../refs/MarkdownBody";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { StandaloneParagraphClassifier } from "../refs/standalone-paragraphs";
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

export interface ComponentLinkProps {
  readonly onClick: MouseEventHandler<HTMLAnchorElement>;
  readonly to: string;
}

export function ComponentDetails({
  component,
  componentLink,
  dependencyLink,
  headingRef,
  project,
  tree,
}: {
  component: ArchitectureComponentRead;
  componentLink: (id: string) => ComponentLinkProps;
  dependencyLink: (id: string) => ComponentLinkProps;
  headingRef: Ref<HTMLHeadingElement>;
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
      className={`rounded-lg border p-4 ${card} ${borderDefault}`}
      data-testid="component-details"
      ref={section}
    >
      <header className="flex flex-wrap items-baseline gap-x-3 gap-y-1 [overflow-wrap:anywhere]">
        <h2
          className={`text-xl font-semibold ${textPrimaryOnSurface}`}
          id={headingId}
          ref={headingRef}
          tabIndex={-1}
        >
          {component.title}
        </h2>
        <code className={`text-xs ${textMutedOnSurface}`}>{component.id}</code>
        {component.external ? <Badge>external</Badge> : null}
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
              <Button
                aria-expanded={showDone}
                icon={showDone ? "chevron-down" : "chevron-right"}
                onClick={() => setShowDone((current) => !current)}
                variant="ghost"
              >
                {`${showDone ? "Hide" : "Show"} ${done.length} done`}
              </Button>
              {showDone ? (
                <ul
                  aria-label={`Done work on ${component.title}`}
                  className="space-y-1 xl:any-pointer-coarse:mt-2"
                >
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
          {}
          <StandaloneParagraphClassifier.Provider value={classifyIssueQueryParagraph}>
            <MarkdownBody
              taskComments={WHOLE_TEXT}
              markdown={component.prose}
              standaloneParagraphs
              surface="component-prose"
              tree={component.prose_tree}
              wholeText
            />
          </StandaloneParagraphClassifier.Provider>
        </div>
      )}
      <dl
        className={`mt-2 grid gap-x-4 gap-y-1 text-sm [overflow-wrap:anywhere] sm:grid-cols-[auto_1fr] ${textSecondaryOnSurface}`}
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
        <dd className="min-w-0">
          {dependencies.length === 0 ? (
            <span className={textMutedOnSurface}>Nothing</span>
          ) : (
            <DependencyDiagram
              componentLink={dependencyLink}
              dependencies={dependencies}
              title={component.title}
            />
          )}
        </dd>
      </dl>
    </section>
  );
}

type DependencyTarget = ArchitectureTreeDependency & { title: string | undefined };

const dependencyDashes = { build: undefined, runtime: "4 3", unspecified: "1 3" };

function DependencyDiagram({
  componentLink,
  dependencies,
  title,
}: {
  componentLink: (id: string) => ComponentLinkProps;
  dependencies: readonly DependencyTarget[];
  title: string;
}): ReactNode {
  const label = `${title} depends on`;
  return (
    <figure aria-label={label} className="max-w-lg">
      <div
        className={`w-fit max-w-full rounded-lg border px-3 py-2 font-medium [overflow-wrap:anywhere] ${borderStrong} ${surfaceMutedBg} ${textPrimaryOnSurface}`}
      >
        {title}
      </div>
      <ul aria-label={label} className="ml-3">
        {dependencies.map((dependency) => (
          <DependencyBranch
            componentLink={componentLink}
            dependency={dependency}
            key={dependency.id}
          />
        ))}
      </ul>
    </figure>
  );
}

function DependencyBranch({
  componentLink,
  dependency,
}: {
  componentLink: (id: string) => ComponentLinkProps;
  dependency: DependencyTarget;
}): ReactNode {
  const kindId = useId();
  const { id, kind, title } = dependency;
  return (
    <li
      className={`relative grid grid-cols-[1.75rem_minmax(0,1fr)] items-center before:absolute before:inset-y-0 before:left-0 before:border-l before:border-current last:before:bottom-1/2 ${textSecondaryOnSurface}`}
    >
      <svg
        aria-hidden="true"
        className="pointer-events-none h-3 w-7"
        fill="none"
        stroke="currentColor"
        strokeWidth="1.5"
        viewBox="0 0 28 12"
      >
        <path d="M0 6h27" strokeDasharray={dependencyDashes[kind ?? "unspecified"]} />
        <path d="m22 2 5 4-5 4" />
      </svg>
      <div className={`my-1 min-w-0 rounded-lg border ${borderDefault} ${surfaceBg}`}>
        {title === undefined ? (
          <code
            className="block px-3 py-2 text-xs [overflow-wrap:anywhere]"
            title="Not in the current model"
          >
            {id}
          </code>
        ) : (
          <Link
            aria-describedby={kindId}
            className={`flex min-h-11 items-center rounded-lg px-3 py-2 font-medium ${linkText} ${linkHoverText}`}
            data-dependency-target={id}
            {...componentLink(id)}
          >
            <span className="min-w-0 [overflow-wrap:anywhere]">{title}</span>
          </Link>
        )}
        <span className="block px-3 pb-2 text-xs" id={kindId}>
          {kind ?? "Kind unspecified"}
        </span>
      </div>
    </li>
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
      <div
        className={`flex flex-wrap items-center gap-x-3 gap-y-1 px-2 py-1 xl:any-pointer-coarse:py-2 ${pressClearance}`}
      >
        <IconButton
          aria-expanded={expanded}
          icon={expanded ? "chevron-down" : "chevron-right"}
          label={expanded ? `Collapse children of ${issue.key}` : `Expand children of ${issue.key}`}
          onClick={onToggle}
        />
        {}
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
        <StatusPill status={issue.status}>{statusText(issue.status)}</StatusPill>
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
  const query = issueQuery(parent);
  const detail = useQuery(query);
  const { replaced } = usePageRead(query.queryKey, detail);
  if (detail.isPending) {
    return <p className={`px-3 pb-2 text-xs ${textMutedOnSurface}`}>Loading children…</p>;
  }
  if (replaced || detail.data === undefined) {
    return <p className={`px-3 pb-2 text-xs ${dangerText}`}>Could not load the children.</p>;
  }
  const children = detail.data.children ?? [];
  if (children.length === 0) {
    return <p className={`px-3 pb-2 text-xs ${textMutedOnSurface}`}>No child issues.</p>;
  }
  return (
    <ul aria-label={`Children of ${parent}`} className="space-y-1 px-3 pb-2 pl-8">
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
            <StatusPill status={child.status}>{statusText(child.status)}</StatusPill>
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
