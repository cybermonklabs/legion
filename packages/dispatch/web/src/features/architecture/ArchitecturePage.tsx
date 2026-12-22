import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useMemo, useRef } from "react";
import { Link } from "react-router-dom";

import { api } from "../../api/client";
import { architectureSourcesQuery } from "../../api/queries";
import { readWithinBound } from "../../api/read-bound";
import type {
  ArchitectureTree,
  ArchitectureTreeComponent,
  ArchitectureTreeSource,
} from "../../api/types";
import { Chip } from "../../components/Chip";
import { heldPress } from "../../components/held-press";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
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
  surfaceBg,
  textMutedOnSurface,
  textSecondaryOnCanvas,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { isPlainClick } from "../refs/picture-lightbox";
import { ARCHITECTURE_COMPONENT_PARAM } from "../refs/routes";
import { Timestamp } from "../refs/Timestamp";
import { useKeymap, useKeymapScope } from "../shell/keymap";
import { closestMatching, roveFocus } from "../shell/roving";
import { endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { AttachmentLists, type AttachmentView } from "./AttachmentLists";
import { ComponentDetails, type ComponentLinkProps } from "./ComponentDetails";
import {
  type ComponentIndex,
  type ComponentTone,
  childComponents,
  componentPath,
  componentTone,
  distrustedSources,
  indexComponents,
  sourceState,
} from "./logic/architecture-model";

const ROW_SELECTOR = "[data-component-row]";
const rowFocusRing = `outline-none focus-visible:ring-2 ${focusVisibleRing}`;

function rowAround(node: Element | null): HTMLElement | null {
  return closestMatching(node, ROW_SELECTOR);
}

type PaneView = AttachmentView | "no-work";

const VIEWS: readonly PaneView[] = ["none", "no-work", "retired", "unassigned"];

/** The pane's address: `?component=<id>` names the level and the details, `?view=` a side list
 *  or the no-tracked-work filter. Each is absent while it names nothing, and a view this build
 *  does not know reads as none. */
const PANE_ADDRESS = {
  [ARCHITECTURE_COMPONENT_PARAM]: textParam(),
  view: choiceParam<PaneView | "">(["", ...VIEWS], ""),
};

/** The pane's address as the page reads it, and the ways the page changes it. */
interface PaneState {
  /** The component `?component=` names, or null while it names none. */
  readonly component: string | null;
  /** The props of a link to `component`, "" for the roots (`usePaneState`). */
  readonly componentLink: (component: string) => ComponentLinkProps;
  /** A key's move to the level of `component`, "" for the roots: every other parameter of the
   *  address stays, and the view goes. */
  readonly moveTo: (component: string) => void;
  /** Turns the view to `view`, or off with null, and leaves the component as it is. */
  readonly setView: (view: PaneView | null) => void;
  /** The side list or the filter `?view=` names, or null while it names none. */
  readonly view: PaneView | null;
}

/**
 * The pane's address (`PANE_ADDRESS`), read and moved through `lib/page-address.ts`. A change of
 * the view alone is a filter, so `setView` replaces the history entry, as every write of that
 * module does. A move to another component is navigation: it pushes one entry
 * through `useAddressNavigate`, so Back goes up to the level the reader came from, as the
 * breadcrumb does. `go` decides it once for a key's move and a link's click alike: a move to the
 * component the address names already changes only the view, and replaces the entry.
 *
 * A key's move (`moveTo`) keeps every other parameter of the address. A link (`componentLink`)
 * goes to the address of its component alone, which is its `href`: a plain click moves the page
 * through `go`, and a click with a modifier key or another button is left to the browser (a new
 * tab, say).
 */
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

/**
 * The project's Architecture tab (LEGION-191 slice 1a): the component model as a tree of rows
 * with fill bars and `D/N issues done`, a chevron into a component's children with a breadcrumb
 * back, a component's details below the rows, and the Unassigned / Not architectural lists with
 * the component picker. Reads `GET /projects/{key}/architecture`; the live socket's event feed
 * refreshes it (`api/event-refresh.ts`) on an issue write that moves a status, a parent or a
 * component attachment (or does not say what it moved), on any other write of an issue the tree
 * lists (a work row shows its title, status, priority, links and `updated_at`; a side list its
 * title and status), and on every import event, so a bar moves in place when an issue closes.
 */
export function ArchitecturePage({ project }: { project: string }): ReactNode {
  const queryClient = useQueryClient();
  const tree = useQuery({
    queryKey: ["architecture", project],
    queryFn: () => api.getArchitecture(project),
    staleTime: 15_000,
  });
  // A rejected model comes back 200 with the reason in last_error; either way the tree's source
  // line settles from the refetch. A refusal of the request itself is the shell's to show, with
  // every other write's (`PendingWritesIndicator`).
  const readTree = () =>
    Promise.all([
      queryClient.invalidateQueries({ queryKey: ["architecture", project] }),
      // Its key prefixes the project's own list, so both refresh.
      queryClient.invalidateQueries({ queryKey: architectureSourcesQuery().queryKey }),
    ]);
  const refresh = useKeyedWrite({
    label: (repo: string) => `Refresh of ${project}'s architecture source ${repo}`,
    method: "POST",
    write: (repo, bounds) => api.syncArchitectureSource(project, repo, bounds),
    // Dispatch records an access failure it refuses with on the source's row, so a refused
    // Refresh reads the tree again too, though its press has ended.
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
        message="Could not load the architecture."
        onRetry={() => void tree.refetch()}
        retrying={tree.isFetching}
      />
    );
  }
  return (
    <ArchitectureTreeView
      onRefresh={(repo) => refresh.mutate(repo)}
      project={project}
      refresh={
        refresh.isPending
          ? {
              error: null,
              pending: true,
              repo: refresh.variables,
            }
          : null
      }
      tree={tree.data}
    />
  );
}

/** The latest Refresh: which source it asked for, whether it is still out, and the error of the
 *  request itself if it failed. */
interface RefreshState {
  readonly error: string | null;
  readonly pending: boolean;
  readonly repo: string;
}

function ArchitectureTreeView({
  onRefresh,
  project,
  refresh,
  tree,
}: {
  onRefresh: (repo: string) => void;
  project: string;
  refresh: RefreshState | null;
  tree: ArchitectureTree;
}): ReactNode {
  const { component: selectedId, componentLink, moveTo, setView, view } = usePaneState();
  // Go marshals an empty slice as `null`, so each of the tree's lists is read as the empty list
  // it means.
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
  // The level is the selected component when it has children, else its parent (the roots when
  // nothing is selected or the selection is a root leaf).
  const levelId =
    selected === undefined ? null : hasChildren(selected.id) ? selected.id : selected.parent;
  const level = levelId === null ? undefined : index.get(levelId);
  const rows =
    view === "no-work"
      ? components.filter((component) => !component.external && component.total === 0)
      : childComponents(components, levelId);
  const now = Date.now();
  const distrusted = distrustedSources(sources, now);
  // The empty state belongs to a project none of whose sources has imported a model yet.
  const neverImported =
    components.length === 0 && sources.every((source) => source.last_commit === null);

  // Focus follows a keyboard level change once the new rows have rendered: the effect runs
  // after every render and acts only when a level change armed it.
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
    // Movement is what the arrow keys are for; a palette row that moves the cursor helps nobody.
    // Every binding here moves the focus to a row, a level or a component's page.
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
      // Both keys do the same thing, so the palette offers it; a row presses Enter.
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
      // Out of the palette: on a row with children `open` above already goes into them, and on
      // a leaf this row would do nothing.
      effect: "moves the reader",
      id: "descend",
      keys: ["l", "ArrowRight"],
      label: "Into the focused component's children",
      palette: false,
      run: descend,
      when: () => rowAround(document.activeElement) !== null,
    },
    {
      // Both keys do the same thing, and its `when` needs no focused row, so it is a row.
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
      <header className={`space-y-1 text-sm ${textSecondaryOnCanvas}`}>
        {sources.map((source) => (
          <SourceLine
            key={source.repo}
            now={now}
            onRefresh={() => onRefresh(source.repo)}
            refresh={refresh}
            source={source}
          />
        ))}
        <p className="flex flex-wrap items-center gap-x-2 gap-y-1" data-testid="architecture-scope">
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
        className={`flex flex-wrap items-center gap-1 text-sm ${textSecondaryOnCanvas}`}
      >
        {view === "no-work" ? (
          <>
            <span className="font-medium">Components with no tracked work</span>
            <button
              className={`ml-2 min-h-11 text-xs font-medium md:min-h-0 ${linkText} ${linkHoverText}`}
              onClick={() => setView(null)}
              type="button"
            >
              Clear filter
            </button>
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
          key={selected.id}
          project={project}
          tree={tree}
        />
      ) : null}
    </div>
  );
}

/** One source's header line: `repo/branch · at <sha8> · checked <time>` (or `never synced`) with
 *  its own Refresh, which imports that source alone; under it, when the source's last import
 *  failed, the error and the commit its components still come from. */
function SourceLine({
  now,
  onRefresh,
  refresh,
  source,
}: {
  now: number;
  onRefresh: () => void;
  refresh: RefreshState | null;
  source: ArchitectureTreeSource;
}): ReactNode {
  const state = sourceState(source, now);
  const mine = refresh !== null && refresh.repo === source.repo;
  const refreshing = mine && refresh.pending;
  return (
    <div data-testid="architecture-source">
      <p className="flex flex-wrap items-center gap-x-2 gap-y-1">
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
        <button
          aria-label={refreshing ? `Refreshing ${source.repo}…` : `Refresh ${source.repo}`}
          className={`min-h-11 font-medium refused:cursor-not-allowed refused:opacity-50 md:min-h-0 ${linkText} ${linkHoverText}`}
          {...heldPress(refresh?.pending === true, onRefresh)}
          type="button"
        >
          {refreshing ? "Refreshing…" : "Refresh"}
        </button>
        {mine && refresh.error !== null ? (
          <span className={`text-xs ${dangerText}`} role="alert">
            {refresh.error}
          </span>
        ) : null}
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
    <button
      aria-pressed={active}
      className={`min-h-11 md:min-h-0 ${active ? "font-semibold" : ""} ${linkText} ${linkHoverText}`}
      onClick={onToggle}
      type="button"
    >
      {count} {label}
    </button>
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
        className={`rounded-xl border p-3 ${surfaceBg} ${cardHoverBorder} ${rowFocusRing} ${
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
              {/* Below 1280 px, where a pointer of the device is coarse, `styles.css` makes the
                  link inline-flex. As an inline-level box a `block` link shrink-wraps to its
                  nowrap title and widens the page. A nowrap title straight inside an inline-flex
                  link is an anonymous flex item that cannot shrink. So the link is a flex item
                  (its width comes from the flex algorithm) and the title a `min-w-0` item
                  that truncates inside it. */}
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
                className={`shrink-0 rounded-full px-2 py-0.5 text-xs font-medium ${badgeLow.bg} ${badgeLow.text}`}
              >
                external
              </span>
            ) : null}
            {tone === "done-with-gaps" ? (
              <span
                className={`shrink-0 rounded-full px-2 py-0.5 text-xs font-medium ${badgeHigh.bg} ${badgeHigh.text}`}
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
