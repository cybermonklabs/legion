import { Button, CLEARANCE_FOR_32, TextButton } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useLayoutEffect, useMemo, useRef } from "react";
import { Link } from "react-router-dom";

import { api } from "../../api/client";
import { projectArchitectureSourcesQuery } from "../../api/queries";
import { readWithinBound } from "../../api/read-bound";
import type {
  ArchitectureTree,
  ArchitectureTreeComponent,
  ArchitectureTreeSource,
} from "../../api/types";
import { Chip } from "../../components/Chip";
import { armHeldClick } from "../../components/held-press";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp, useTickedReading } from "../../components/list/age";
import { QueryError } from "../../components/QueryError";
import { TruncatedText } from "../../components/TruncatedText";
import {
  addressPath,
  choiceParam,
  copyAddress,
  textParam,
  useAddressFields,
  useAddressNavigate,
  useAddressParams,
  useHistoryEntry,
  usePageAddress,
  withAddressFields,
} from "../../lib/page-address";
import {
  badgeHigh,
  badgeLow,
  cardHoverBorder,
  inlineWarningText,
  progressFill,
  progressFillDone,
  progressTrack,
  textMutedOnCanvas,
  textPrimaryOnSurface,
  trustWarningBorder,
} from "../../theme/classes";
import {
  borderDefault,
  borderStrong,
  calloutDangerBg,
  calloutDangerBorder,
  dangerText,
  focusVisibleRing,
  linkHoverText,
  linkText,
  pressClearance,
  surfaceBg,
  textMutedOnSurface,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { isPlainClick } from "../refs/picture-lightbox";
import { ARCHITECTURE_COMPONENT_PARAM } from "../refs/routes";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { closestMatching, roveFocus } from "../shell/roving";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { AttachmentLists, type AttachmentView } from "./AttachmentLists";
import { ComponentDetails } from "./ComponentDetails";
import {
  type ComponentLinkProps,
  type DependencyDirection,
  dependencyLinkKey,
} from "./DependencyDiagram";
import {
  type ComponentIndex,
  type ComponentTone,
  childComponents,
  componentPath,
  componentTone,
  distrustedSources,
  indexComponents,
  type SourceState,
  sourceState,
} from "./logic/architecture-model";

const ROW_SELECTOR = "[data-component-row]";
const rowFocusRing = `outline-none focus-visible:ring-2 ${focusVisibleRing}`;

function rowAround(node: Element | null): HTMLElement | null {
  return closestMatching(node, ROW_SELECTOR);
}

type PaneView = AttachmentView | "no-work";

const VIEWS: readonly PaneView[] = ["none", "no-work", "retired", "unassigned"];

const PANE_ADDRESS = {
  [ARCHITECTURE_COMPONENT_PARAM]: textParam(),
  view: choiceParam<PaneView | "">(["", ...VIEWS], ""),
};

interface PaneState {
  readonly component: string | null;
  readonly componentLink: (component: string) => ComponentLinkProps;
  readonly moveTo: (component: string) => void;
  readonly setView: (view: PaneView | null) => void;
  readonly view: PaneView | null;
}

function usePaneState(): PaneState {
  const [fields, setFields] = useAddressFields(PANE_ADDRESS);
  const params = useAddressParams();
  const { pathname } = usePageAddress();
  const navigate = useAddressNavigate();
  const named = fields[ARCHITECTURE_COMPONENT_PARAM];
  const go = (to: string, component: string) => navigate(to, { replace: component === named });
  return {
    component: named === "" ? null : named,
    componentLink: (component) => {
      const to = addressPath(
        pathname,
        withAddressFields(copyAddress(), PANE_ADDRESS, {
          [ARCHITECTURE_COMPONENT_PARAM]: component,
        })
      );
      return {
        onClick: (event) => {
          if (event.defaultPrevented || !isPlainClick(event.nativeEvent)) return;
          event.preventDefault();
          go(to, component);
        },
        to,
      };
    },
    moveTo: (component) =>
      go(
        addressPath(
          pathname,
          withAddressFields(params, PANE_ADDRESS, {
            [ARCHITECTURE_COMPONENT_PARAM]: component,
            view: "",
          })
        ),
        component
      ),
    setView: (view) => setFields({ view: view ?? "" }),
    view: fields.view === "" ? null : fields.view,
  };
}

export function ArchitecturePage({ project }: { project: string }): ReactNode {
  const queryClient = useQueryClient();
  const tree = useQuery({
    queryKey: ["architecture", project],
    queryFn: () => api.getArchitecture(project),
    staleTime: 15_000,
  });
  const readTree = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: ["architecture", project] }),
      queryClient.invalidateQueries({
        queryKey: projectArchitectureSourcesQuery(project).queryKey,
      }),
    ]);
  const refresh = useKeyedWrite({
    label: (repo: string) => `Refresh of ${project}'s architecture source ${repo}`,
    method: "POST",
    write: (repo, bounds) => api.syncArchitectureSource(project, repo, bounds),
    onError: (error) => {
      if (!endedWithoutVerdict(error)) void readTree();
    },
    reread: () => readWithinBound(readTree()),
  });

  if (tree.isPending) {
    return <LoadingSkeleton label="Loading architecture" />;
  }
  if (tree.isError) {
    return (
      <QueryError
        error={tree.error}
        message="Could not load the architecture."
        onRetry={() => tree.refetch()}
        retrying={tree.isFetching}
      />
    );
  }
  return (
    <ArchitectureTreeView
      onRefresh={(repo) => refresh.mutate(repo)}
      project={project}
      refreshingRepo={refresh.isPending ? refresh.variables : null}
      tree={tree.data}
    />
  );
}

function sourcesKey(sources: readonly ArchitectureTreeSource[], now: number): string {
  return [
    sources.map((source) => sourceState(source, now)).join(" "),
    ...distrustedSources(sources, now),
  ].join("\n");
}

function sourceStateWord(word: string | undefined): SourceState {
  if (word === "never-synced" || word === "stale" || word === "fresh") {
    return word;
  }
  throw new Error(`Not a source state: ${word}`);
}

function drawnSources(
  sources: readonly ArchitectureTreeSource[],
  key: string
): {
  distrusted: ReadonlySet<string>;
  lines: { source: ArchitectureTreeSource; state: SourceState }[];
} {
  const [states = "", ...distrusted] = key.split("\n");
  const words = states.split(" ");
  return {
    distrusted: new Set(distrusted),
    lines: sources.map((source, index) => ({ source, state: sourceStateWord(words[index]) })),
  };
}

function ArchitectureTreeView({
  onRefresh,
  project,
  refreshingRepo,
  tree,
}: {
  onRefresh: (repo: string) => void;
  project: string;
  refreshingRepo: string | null;
  tree: ArchitectureTree;
}): ReactNode {
  const { component: selectedId, componentLink, moveTo, setView, view } = usePaneState();
  const components = useMemo(() => tree.components ?? [], [tree]);
  const sources = tree.sources ?? [];
  const { childCounts, index } = useMemo(() => {
    const counts = new Map<string, number>();
    for (const component of components) {
      if (component.parent !== null) {
        counts.set(component.parent, (counts.get(component.parent) ?? 0) + 1);
      }
    }
    return { childCounts: counts, index: indexComponents({ components }) };
  }, [components]);
  const hasChildren = (id: string) => (childCounts.get(id) ?? 0) > 0;
  const selected = selectedId === null ? undefined : index.get(selectedId);
  const levelId =
    selected === undefined ? null : hasChildren(selected.id) ? selected.id : selected.parent;
  const level = levelId === null ? undefined : index.get(levelId);
  const rows =
    view === "no-work"
      ? components.filter((component) => !component.external && component.total === 0)
      : childComponents(components, levelId);
  const sourcesWords = useTickedReading((now) => sourcesKey(sources, now), sources.length > 0);
  const { distrusted, lines } = drawnSources(sources, sourcesWords);
  const neverImported =
    components.length === 0 && sources.every((source) => source.last_commit === null);

  const { key: entryKey, navigationType } = useHistoryEntry();
  const detailsHeading = useRef<HTMLHeadingElement>(null);
  const previousEntry = useRef(entryKey);
  const keyboardDestination = useRef<{ id: string; link: string } | null>(null);
  const dependencyReturns = useRef(new Map<string, { entryKey: string; link: string }>());
  const dependencyLink = (id: string, direction: DependencyDirection): ComponentLinkProps => {
    const link = componentLink(id);
    return {
      ...link,
      onClick: (event) => {
        if (
          !event.defaultPrevented &&
          isPlainClick(event.nativeEvent) &&
          event.detail === 0 &&
          id !== selectedId
        ) {
          keyboardDestination.current = { id, link: dependencyLinkKey(direction, id) };
        }
        link.onClick(event);
      },
    };
  };
  useLayoutEffect(() => {
    const departedEntry = previousEntry.current;
    if (departedEntry === entryKey) return;
    previousEntry.current = entryKey;
    const destination = keyboardDestination.current;
    keyboardDestination.current = null;
    const heading = detailsHeading.current;
    if (navigationType === "PUSH" && destination !== null && destination.id === selectedId) {
      dependencyReturns.current.set(entryKey, { entryKey: departedEntry, link: destination.link });
      heading?.focus();
      return;
    }
    if (navigationType !== "POP" || document.activeElement !== document.body) return;
    const origin = dependencyReturns.current.get(departedEntry);
    if (origin?.entryKey !== entryKey) return;
    const links = heading
      ?.closest("section")
      ?.querySelectorAll<HTMLAnchorElement>("[data-dependency-link]");
    const link = Array.from(links ?? []).find(
      (anchor) => anchor.dataset.dependencyLink === origin.link
    );
    (link ?? heading)?.focus();
  }, [entryKey, navigationType, selectedId]);

  const pendingFocus = useRef<string | null>(null);
  useEffect(() => {
    const target = pendingFocus.current;
    if (target === null) {
      return;
    }
    pendingFocus.current = null;
    const node =
      target === ""
        ? document.querySelector<HTMLElement>(ROW_SELECTOR)
        : document.querySelector<HTMLElement>(`[data-component-row="${target}"]`);
    node?.focus();
  });

  const rove = (delta: 1 | -1) =>
    roveFocus(
      [...document.querySelectorAll<HTMLElement>(ROW_SELECTOR)],
      rowAround(document.activeElement),
      delta
    );
  const focusedRowId = () => rowAround(document.activeElement)?.dataset.componentRow;
  const descend = () => {
    const id = focusedRowId();
    if (id === undefined || !hasChildren(id)) {
      return;
    }
    pendingFocus.current = "";
    moveTo(id);
  };
  const ascend = () => {
    if (level === undefined) {
      return;
    }
    pendingFocus.current = level.id;
    moveTo(level.parent ?? "");
  };
  useKeymapScope("architecture");
  useKeymap("architecture", [
    {
      effect: "moves the reader",
      id: "next",
      keys: "j",
      label: "Next component",
      palette: false,
      run: () => rove(1),
    },
    {
      effect: "moves the reader",
      id: "previous",
      keys: "k",
      label: "Previous component",
      palette: false,
      run: () => rove(-1),
    },
    {
      effect: "moves the reader",
      id: "arrows",
      keys: ["ArrowDown", "ArrowUp"],
      label: "Next / previous component while one is focused",
      run: (event) => rove(event.key === "ArrowDown" ? 1 : -1),
      when: () => rowAround(document.activeElement) !== null,
    },
    {
      effect: "moves the reader",
      id: "open",
      keys: ["Enter", "o"],
      label: "Open the focused component: its children, else its details",
      palette: true,
      run: () => {
        const id = focusedRowId();
        if (id === undefined) {
          return;
        }
        if (hasChildren(id)) {
          descend();
        } else {
          rowAround(document.activeElement)?.querySelector("a")?.click();
        }
      },
      when: () => document.activeElement?.matches(ROW_SELECTOR) === true,
    },
    {
      effect: "moves the reader",
      id: "descend",
      keys: ["l", "ArrowRight"],
      label: "Into the focused component's children",
      palette: false,
      run: descend,
      when: () => rowAround(document.activeElement) !== null,
    },
    {
      effect: "moves the reader",
      id: "ascend",
      keys: ["h", "ArrowLeft"],
      label: "Up one level",
      palette: true,
      run: ascend,
      when: () => level !== undefined,
    },
    {
      effect: "moves the reader",
      id: "back",
      inEditable: true,
      keys: "Escape",
      label: "Back to the component row, then out",
      run: () => {
        const active = document.activeElement;
        const row = rowAround(active);
        if (row === active) {
          (active as HTMLElement).blur();
        } else {
          row?.focus();
        }
      },
      when: () => rowAround(document.activeElement) !== null,
    },
  ]);

  const path = levelId === null ? [] : componentPath(index, levelId);
  return (
    <div className="space-y-4" data-testid="architecture-pane">
      <header
        className={`flex flex-col gap-y-1 text-sm ${CLEARANCE_FOR_32} ${textSecondaryOnCanvas}`}
      >
        {lines.map(({ source, state }) => (
          <SourceLine
            key={source.repo}
            onRefresh={() => onRefresh(source.repo)}
            refreshingRepo={refreshingRepo}
            source={source}
            state={state}
          />
        ))}
        <p
          className={`flex flex-wrap items-center gap-x-2 gap-y-1 ${CLEARANCE_FOR_32}`}
          data-testid="architecture-scope"
        >
          <span>
            {tree.totals.issues_done}/{tree.totals.issues_total} issues done
          </span>
          <span aria-hidden="true">·</span>
          <ScopeLink
            active={view === "no-work"}
            count={tree.totals.components_without_work}
            label={
              tree.totals.components_without_work === 1
                ? "component with no tracked work"
                : "components with no tracked work"
            }
            onToggle={() => setView(view === "no-work" ? null : "no-work")}
          />
          <span aria-hidden="true">·</span>
          <ScopeLink
            active={view === "unassigned"}
            count={tree.totals.unassigned}
            label="unassigned"
            onToggle={() => setView(view === "unassigned" ? null : "unassigned")}
          />
          <span aria-hidden="true">·</span>
          <ScopeLink
            active={view === "none"}
            count={tree.totals.not_architectural}
            label="not architectural"
            onToggle={() => setView(view === "none" ? null : "none")}
          />
          {tree.totals.retired_links === 0 ? null : (
            <>
              <span aria-hidden="true">·</span>
              <Chip
                onClick={() => setView(view === "retired" ? null : "retired")}
                selected={view === "retired"}
                size="compact"
                tone="high"
              >
                {tree.totals.retired_links}{" "}
                {tree.totals.retired_links === 1 ? "issue points" : "issues point"} at retired
                components
              </Chip>
            </>
          )}
        </p>
      </header>

      <nav
        aria-label="Component level"
        className={`flex flex-wrap items-center gap-1 text-sm [overflow-wrap:anywhere] ${textSecondaryOnCanvas}`}
      >
        {view === "no-work" ? (
          <>
            <span className="font-medium">Components with no tracked work</span>
            <span className="ml-2 flex">
              <Button onClick={() => setView(null)} variant="link">
                Clear filter
              </Button>
            </span>
          </>
        ) : (
          <>
            {path.length === 0 ? (
              <span className="font-medium">All components</span>
            ) : (
              <Link
                className={`min-h-11 md:min-h-0 ${linkText} ${linkHoverText}`}
                {...componentLink("")}
              >
                All components
              </Link>
            )}
            {path.map((crumb, position) => (
              <span className="flex items-center gap-1" key={crumb.id}>
                <span aria-hidden="true">/</span>
                {position === path.length - 1 ? (
                  <span className="font-medium">{crumb.title}</span>
                ) : (
                  <Link className={`${linkText} ${linkHoverText}`} {...componentLink(crumb.id)}>
                    {crumb.title}
                  </Link>
                )}
              </span>
            ))}
          </>
        )}
      </nav>

      {selectedId !== null && selected === undefined ? (
        <p className={`text-sm ${inlineWarningText}`} role="status">
          Component {selectedId} is not in the current model
        </p>
      ) : null}

      {neverImported ? (
        <p className={textMutedOnCanvas} data-testid="architecture-empty">
          No model imported yet — Refresh reads .dispatch/architecture from{" "}
          {sources.map((source) => `${source.repo}/${source.branch}`).join(", ")}.
        </p>
      ) : rows.length === 0 ? (
        <p className={textMutedOnCanvas}>
          {view === "no-work" ? "Every component has tracked work." : "No components here."}
        </p>
      ) : (
        <ul aria-label="Components" className="space-y-2">
          {rows.map((component) => (
            <ComponentRow
              component={component}
              componentLink={componentLink}
              components={components}
              distrusted={distrusted.has(component.source)}
              hasChildren={hasChildren(component.id)}
              index={index}
              key={component.id}
              selected={component.id === selectedId}
              showPath={view === "no-work"}
            />
          ))}
        </ul>
      )}

      {view !== null && view !== "no-work" ? (
        <AttachmentLists project={project} tree={tree} view={view} />
      ) : selected !== undefined ? (
        <ComponentDetails
          component={selected}
          componentLink={componentLink}
          dependencyLink={dependencyLink}
          headingRef={detailsHeading}
          key={selected.id}
          project={project}
          tree={tree}
        />
      ) : null}
    </div>
  );
}

function SourceLine({
  onRefresh,
  refreshingRepo,
  source,
  state,
}: {
  onRefresh: () => void;
  refreshingRepo: string | null;
  source: ArchitectureTreeSource;
  state: SourceState;
}): ReactNode {
  const refreshing = refreshingRepo === source.repo;
  return (
    <div data-testid="architecture-source">
      <p
        className={`flex flex-wrap items-center gap-x-2 gap-y-1 xl:any-pointer-coarse:min-h-11 ${pressClearance}`}
      >
        <span className={`font-medium ${textSecondaryOnCanvas}`}>
          {source.repo}/{source.branch}
        </span>
        {source.last_commit === null ? null : (
          <>
            <span aria-hidden="true">·</span>
            <span>
              at <code className="text-xs">{source.last_commit.slice(0, 8)}</code>
            </span>
          </>
        )}
        <span aria-hidden="true">·</span>
        {state === "never-synced" || source.last_sync_at === null ? (
          <span>never synced</span>
        ) : (
          <span className={state === "stale" ? inlineWarningText : undefined}>
            checked <Timestamp at={source.last_sync_at} />
            {state === "stale" ? " (stale)" : null}
          </span>
        )}
        <span aria-hidden="true">·</span>
        <Button
          aria-label={refreshing ? `Refreshing ${source.repo}…` : `Refresh ${source.repo}`}
          onClick={(event) => {
            armHeldClick(event);
            onRefresh();
          }}
          pending={refreshing}
          refused={
            refreshingRepo === null || refreshing ? undefined : "Another source is refreshing."
          }
          variant="link"
        >
          {refreshing ? "Refreshing…" : "Refresh"}
        </Button>
      </p>
      {source.last_error === null ? null : (
        <div
          className={`mt-1 rounded-lg border p-3 text-sm ${calloutDangerBorder} ${calloutDangerBg} ${dangerText}`}
          role="alert"
        >
          Last import failed: {source.last_error}
          {source.last_commit === null
            ? null
            : ` · showing the model from ${source.last_commit.slice(0, 8)}`}
        </div>
      )}
    </div>
  );
}

function ScopeLink({
  active,
  count,
  label,
  onToggle,
}: {
  active: boolean;
  count: number;
  label: string;
  onToggle: () => void;
}): ReactNode {
  return (
    <span
      className={`inline-flex min-h-11 md:min-h-0 xl:any-pointer-coarse:min-h-11 ${active ? "font-semibold" : ""} ${linkText} ${linkHoverText}`}
    >
      <TextButton aria-pressed={active} onClick={onToggle} tone="inherit" wrap>
        {count} {label}
      </TextButton>
    </span>
  );
}

const TONE_LABEL: Record<ComponentTone, string> = {
  done: "all issues done",
  "done-with-gaps": "all issues done, contains components with no tracked work",
  external: "external",
  "no-work": "no tracked work",
  partial: "in progress",
  untouched: "not started",
};

function ComponentRow({
  component,
  componentLink,
  components,
  distrusted,
  hasChildren,
  index,
  selected,
  showPath,
}: {
  component: ArchitectureTreeComponent;
  componentLink: (id: string) => ComponentLinkProps;
  components: readonly ArchitectureTreeComponent[];
  distrusted: boolean;
  hasChildren: boolean;
  index: ComponentIndex;
  selected: boolean;
  showPath: boolean;
}): ReactNode {
  const tone = componentTone(component, components);
  const percent = component.total === 0 ? 0 : Math.round((component.done / component.total) * 100);
  const parents = showPath ? componentPath(index, component.id).slice(0, -1) : [];
  return (
    <li>
      <article
        aria-current={selected ? "true" : undefined}
        aria-label={`${component.title}, ${tone === "external" ? "external" : tone === "no-work" ? "no tracked work" : `${component.done}/${component.total} issues done`}`}
        className={`rounded-lg border p-3 ${surfaceBg} ${cardHoverBorder} ${rowFocusRing} ${
          distrusted
            ? `border-dashed ${trustWarningBorder}`
            : selected
              ? borderStrong
              : borderDefault
        }`}
        data-component-row={component.id}
        tabIndex={-1}
      >
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2 md:flex-nowrap">
          <div className="flex min-w-0 flex-1 items-center gap-2">
            {hasChildren ? (
              <Link
                aria-label={`Open the components inside ${component.title}`}
                className={`grid size-11 shrink-0 place-items-center rounded-lg md:size-8 ${textSecondaryOnSurface}`}
                {...componentLink(component.id)}
              >
                <svg aria-hidden="true" className="h-4 w-4" fill="none" viewBox="0 0 16 16">
                  <path
                    d="M6 4l4 4-4 4"
                    stroke="currentColor"
                    strokeLinecap="round"
                    strokeLinejoin="round"
                    strokeWidth="1.5"
                  />
                </svg>
              </Link>
            ) : (
              <span aria-hidden="true" className="size-11 shrink-0 md:size-8" />
            )}
            <div className="min-w-0 flex-1">
              {parents.length === 0 ? null : (
                <p className={`truncate text-xs ${textMutedOnSurface}`}>
                  {parents.map((parent) => parent.title).join(" / ")}
                </p>
              )}
              {}
              <div className="flex min-w-0">
                <Link
                  className={`flex min-h-11 min-w-0 flex-1 items-center py-2 font-medium md:min-h-0 md:py-0 ${textPrimaryOnSurface} ${linkHoverText}`}
                  {...componentLink(component.id)}
                >
                  <TruncatedText className="min-w-0 flex-1" title={component.title}>
                    {component.title}
                  </TruncatedText>
                </Link>
              </div>
            </div>
            {tone === "external" ? (
              <span
                className={`inline-flex min-h-5 shrink-0 items-center rounded-full px-2 text-xs font-medium ${badgeLow.bg} ${badgeLow.text}`}
              >
                external
              </span>
            ) : null}
            {tone === "done-with-gaps" ? (
              <span
                className={`inline-flex min-h-5 shrink-0 items-center rounded-full px-2 text-xs font-medium ${badgeHigh.bg} ${badgeHigh.text}`}
              >
                contains components with no tracked work
              </span>
            ) : null}
          </div>
          {tone === "external" ? null : (
            <div className="flex w-full items-center gap-3 md:w-80 md:shrink-0">
              {tone === "no-work" ? (
                <div
                  aria-hidden="true"
                  className={`h-2 flex-1 rounded-full border border-dashed ${borderStrong}`}
                  data-tone={tone}
                />
              ) : (
                <div
                  aria-hidden="true"
                  className={`h-2 flex-1 overflow-hidden rounded-full ${tone === "done" ? progressFillDone : progressTrack}`}
                  data-tone={tone}
                >
                  {tone === "partial" || tone === "done-with-gaps" ? (
                    <div
                      className={`h-full rounded-full ${progressFill}`}
                      data-testid="progress-fill"
                      style={{ width: `${percent}%` }}
                    />
                  ) : null}
                </div>
              )}
              <span
                className={`w-32 shrink-0 text-right text-sm ${textSecondaryOnSurface}`}
                title={TONE_LABEL[tone]}
              >
                {tone === "no-work"
                  ? "No tracked work"
                  : `${component.done}/${component.total} issues done`}
              </span>
            </div>
          )}
        </div>
      </article>
    </li>
  );
}
