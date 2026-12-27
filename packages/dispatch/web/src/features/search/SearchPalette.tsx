import {
  SEARCH_BROADENED_NOTICE,
  SEARCH_DEGRADED_INDEXES_BUILDING,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
} from "@legion/contracts/dispatch-api-constants";
import { snippetSegments } from "@legion/contracts/dispatch-snippet";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { Button } from "@legion/design/ui";
import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Fragment,
  type KeyboardEvent,
  lazy,
  type ReactNode,
  type Ref,
  type RefObject,
  Suspense,
  useEffect,
  useImperativeHandle,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useNavigate } from "react-router-dom";

import { goingCapabilityQuery, projectsQuery, whoAmIQuery } from "../../api/queries";
import type { Project, SearchResult } from "../../api/types";
import { ControlRow, type FilterTriggerProps } from "../../components/list/ControlRow";
import { StatusBadge } from "../../components/list/status";
import { MultiSelect } from "../../components/MultiSelect";
import { QueryError } from "../../components/QueryError";
import { SearchBox } from "../../components/SearchBox";
import { useNestedPanels } from "../../components/useNestedPanels";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import {
  badgeLow,
  searchHitBg,
  searchHitText,
  selectedCardBg,
  selectedCardBorder,
  textMutedOnSelectedCard,
  textPrimaryOnSurface,
  textSecondaryOnSurfaceMuted,
} from "../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  inputClasses,
  kbdHint,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { placeInView } from "../doc/readers-place";
import { NO_MODEL_WORDS } from "../going/answer-status";
import type { CommandInput } from "../going/CommandPanel";
import { issueStatuses, statusText } from "../project/board-model";
import { RefKindIcon } from "../refs/kind-icons";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { DeletedBody, EditedMark } from "../refs/PostMarks";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { type DispatchReferenceRoute, nodeRouteFromHref } from "../refs/routes";
import { cutScope } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { appKeymap, DIALOG_SCOPE, type KeymapAction, useKeymap } from "../shell/keymap";
import { KeyHints } from "../shell/ShortcutHelp";
import { useCloseOnNavigation, useDialog } from "../shell/useDialog";
import { signedInLogin } from "../writes/write-store";
import { useAnswerCardPreview } from "./AnswerCardPreference";
import { AskHitStatus } from "./AskHitStatus";
import { NEW_ISSUE_GROUP_ID, useNewIssueOffer } from "./NewIssueOffer";
import { barNoteClassName, type Offer, type OfferRow } from "./offer";
import { reportOpenedHit } from "./opened-hits";
import { type RecentItem, readRecents } from "./recents";
import { SearchOperators } from "./SearchOperators";
import { SEND_TO_AGENT_GROUP_ID, useSendToAgentOffer } from "./SendToAgentOffer";
import {
  type SearchBarFilters,
  type SearchFilterName,
  searchFilterChips,
  searchRequest,
} from "./search-filters";
import {
  groupResults,
  kindLabel,
  optionId,
  searchOperators,
  searchResultKind,
  searchResultTitle,
  snippetCut,
  stepActive,
} from "./search-model";
import { useBarScope } from "./useBarScope";
import { useTieredSearch } from "./useTieredSearch";

const GoingCard = lazy(() => import("./GoingCard"));

const emptyResults: SearchResult[] = [];
const emptyProjects: Project[] = [];
const ACTIONS_GROUP_ID = "search-group-actions";
const MORE_ACTIONS_GROUP_ID = "search-group-more-actions";
const PROJECTS_GROUP_ID = "search-group-projects";
const RECENT_GROUP_ID = "search-group-recent";

interface ActionRow {
  action: KeymapAction;
  id: string;
  kind: "action";
}

interface ProjectRow {
  id: string;
  kind: "project";
  project: Project;
}

interface ResultRow {
  id: string;
  kind: "result";
  rank: number;
  result: SearchResult;
  searchId: string | undefined;
}

interface RecentRow {
  id: string;
  item: RecentItem;
  kind: "recent";
}

type PaletteRow = ActionRow | OfferRow | ProjectRow | RecentRow | ResultRow;

function PaletteOption({
  active,
  children,
  id,
  layout = "",
  onSelect,
  reference,
}: {
  active: boolean;
  children: ReactNode;
  id: string;
  layout?: string;
  onSelect: () => void;
  reference?: DispatchReferenceRoute;
}): ReactNode {
  return (
    <ReferenceHostIs host="control">
      <div
        aria-selected={active}
        className={`relative isolate min-h-11 cursor-pointer border-b px-3 py-2 last:border-b-0 ${layout} ${
          active ? selectedCardBorder : borderDefault
        }`}
        id={id}
        onClick={onSelect}
        onKeyDown={(event) => {
          if (event.key === "Enter" || event.key === " ") {
            event.preventDefault();
            onSelect();
          }
        }}
        onMouseDown={(event) => event.preventDefault()}
        role="option"
        tabIndex={-1}
        {...(reference === undefined ? undefined : referenceTriggerProps(reference))}
      >
        {active ? (
          <div
            aria-hidden="true"
            className={`pointer-events-none absolute inset-0 -z-10 ${selectedCardBg}`}
          />
        ) : null}
        {children}
      </div>
    </ReferenceHostIs>
  );
}

function ResultOption({
  active,
  muted,
  onSelect,
  preview,
  result,
}: {
  active: boolean;
  muted: boolean;
  onSelect: () => void;
  preview: boolean;
  result: SearchResult;
}): ReactNode {
  const source = snippetSegments(result.snippet)
    .map((segment) => segment.text)
    .join("");
  const kind = searchResultKind(result.kind);
  const record = textSourceOf(
    textSourceKind(result.kind),
    result.id,
    result.owner.kind === "issue" ? result.owner.key : undefined,
    result.question_document
  );
  const deleted = postDeletion(result);
  const cut = snippetCut(result.snippet_tree);

  return (
    <PaletteOption
      active={active}
      id={optionId(result)}
      onSelect={onSelect}
      reference={nodeRouteFromHref(result.href)}
    >
      <div
        className={`flex min-w-0 items-center gap-2 text-xs ${
          muted ? textMutedOnSelectedCard : textSecondaryOnSurface
        }`}
      >
        {kind === undefined ? null : <RefKindIcon kind={kind} />}
        <span className={`rounded-full px-2 py-0.5 font-medium ${badgeLow.bg} ${badgeLow.text}`}>
          {kind === undefined ? result.kind : kindLabel(kind)}
        </span>
        {result.artifact === undefined ? null : (
          <span className="truncate">{result.artifact.name}</span>
        )}
        {}
        <EditedMark at={result.edited_at} className="shrink-0" deleted={deleted} />
      </div>
      {deleted === null ? (
        <MarkdownPreview
          className={`mt-1 text-sm ${muted ? textMutedOnSelectedCard : textPrimaryOnSurface}`}
          highlightClassName={`rounded px-0.5 ${searchHitBg} ${searchHitText}`}
          lead={preview && cut.start ? "…" : undefined}
          lines={2}
          linkLook={preview ? "text" : undefined}
          markdown={source}
          source={record}
          surface="search-result"
          taskComments={cutScope(result.snippet_tree_task_comments ?? [])}
          trail={preview && cut.end ? "…" : undefined}
          tree={result.snippet_tree}
          wholeText
        />
      ) : (
        <DeletedBody className="mt-1 block text-sm" deleted={deleted} />
      )}
      {result.ask === undefined ? null : (
        <AskHitStatus
          ask={result.ask}
          linkLook={preview ? "text" : undefined}
          muted={muted}
          source={record}
        />
      )}
    </PaletteOption>
  );
}

function CommandOption({
  active,
  hint,
  id,
  label,
  onSelect,
}: {
  active: boolean;
  hint: ReactNode;
  id: string;
  label: string;
  onSelect: () => void;
}): ReactNode {
  return (
    <PaletteOption
      active={active}
      id={id}
      layout="flex items-center justify-between gap-4"
      onSelect={onSelect}
    >
      <span className={`min-w-0 truncate text-sm ${textPrimaryOnSurface}`}>{label}</span>
      {hint}
    </PaletteOption>
  );
}

interface CommandSection {
  id: string;
  label: string;
  options: readonly {
    hint: ReactNode;
    label: string;
    row: ActionRow | OfferRow | ProjectRow | RecentRow;
  }[];
}

function offerSection(id: string, label: string, offer: Offer | undefined): CommandSection {
  const row = offer?.row;
  return {
    id,
    label,
    options: row === undefined ? [] : [{ hint: null, label: row.label, row }],
  };
}

function CommandGroup({
  activeId,
  onSelect,
  section,
}: {
  activeId: string | undefined;
  onSelect: (row: PaletteRow) => void;
  section: CommandSection;
}): ReactNode {
  if (section.options.length === 0) {
    return null;
  }
  return (
    <>
      <div
        aria-hidden="true"
        className={`flex min-w-0 items-center border-b px-3 py-1.5 text-xs font-semibold ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnSurfaceMuted}`}
        id={section.id}
        role="presentation"
      >
        {section.label}
      </div>
      <fieldset aria-labelledby={section.id} className="min-w-0">
        {section.options.map(({ hint, label, row }) => (
          <CommandOption
            active={row.id === activeId}
            hint={hint}
            id={row.id}
            key={row.id}
            label={label}
            onSelect={() => onSelect(row)}
          />
        ))}
      </fieldset>
    </>
  );
}

const FILTER_REMOVALS: Record<SearchFilterName, SearchBarFilters> = {
  author: { author: undefined },
  project: { project: undefined },
  status: { status: undefined },
  updatedSince: { updatedSince: undefined },
};

type FilterListName = "project" | "status";

function AuthorFilter({
  clearRef,
  keptText,
  takeAuthor,
}: {
  clearRef: Ref<() => void>;
  keptText: RefObject<string>;
  takeAuthor: () => void;
}): ReactNode {
  const [author, setAuthor] = useState(() => keptText.current);
  const authorBox = useRef<HTMLInputElement>(null);
  useImperativeHandle(clearRef, () => () => setAuthor(""), []);

  useEffect(() => {
    const listening = new AbortController();
    window.addEventListener(
      "keydown",
      (event) => {
        if (
          event.key === "Escape" &&
          !inputMethodKey(event) &&
          event.target === authorBox.current
        ) {
          keptText.current = "";
          setAuthor("");
        }
      },
      { capture: true, signal: listening.signal }
    );
    return () => listening.abort();
  }, [keptText]);

  return (
    <SearchBox
      className="w-full"
      label="Author"
      onBlur={takeAuthor}
      onChange={(text) => {
        keptText.current = text;
        setAuthor(text);
      }}
      onKeyDown={(event) => {
        if (event.key === "Enter" && !inputMethodKey(event)) {
          event.preventDefault();
          takeAuthor();
        }
      }}
      placeholder="Author"
      ref={authorBox}
      value={author}
    />
  );
}

function useSearchNarrowing({
  filters,
  onFilters,
  projects,
}: {
  filters: SearchBarFilters;
  onFilters: (filters: SearchBarFilters) => void;
  projects: UseQueryResult<Project[]>;
}): FilterTriggerProps {
  const projectList = projects.data ?? emptyProjects;
  const [open, setOpen] = useState(false);
  const filterList = useNestedPanels<FilterListName>(open);
  const typedAuthor = useRef("");
  const clearAuthor = useRef<(() => void) | null>(null);
  const set = (patch: SearchBarFilters) => onFilters({ ...filters, ...patch });
  const takeAuthor = () => {
    const typed = typedAuthor.current.trim();
    if (typed !== "") {
      typedAuthor.current = "";
      clearAuthor.current?.();
      set({ author: typed });
    }
  };
  return {
    onOpenChange: (next) => {
      if (!next) takeAuthor();
      setOpen(next);
    },
    open,
    stacked: true,
    children: () => (
      <>
        {filters.project === undefined ? (
          <MultiSelect
            {...filterList("project")}
            emptyMessage={
              projects.isPending
                ? "Loading projects…"
                : projects.isError || projectList.length > 0
                  ? "No project matches that."
                  : "No projects yet"
            }
            error={projects.isError ? "Could not load projects." : null}
            label="Project"
            mode="single"
            onPick={(project) => set({ project })}
            options={projectList.map((project) => project.key)}
            searchLabel="Search projects"
          />
        ) : null}
        {filters.status === undefined ? (
          <MultiSelect
            {...filterList("status")}
            emptyMessage="No status matches that."
            label="Status"
            mode="single"
            onPick={(status) => set({ status })}
            optionLabel={statusText}
            options={issueStatuses}
            searchLabel="Search statuses"
          />
        ) : null}
        {filters.author === undefined ? (
          <AuthorFilter clearRef={clearAuthor} keptText={typedAuthor} takeAuthor={takeAuthor} />
        ) : null}
        {}
        {filters.updatedSince === undefined ? (
          <label className={`inline-flex items-center gap-2 text-sm ${textSecondaryOnSurface}`}>
            Updated since
            <input
              className={`min-h-11 rounded-lg border px-3 py-2 text-sm ${inputClasses(true)}`}
              onChange={(event) => {
                const { value } = event.target;
                if (Number(value.slice(0, 4)) >= 1000) {
                  set({ updatedSince: value });
                }
              }}
              type="date"
            />
          </label>
        ) : null}
      </>
    ),
  };
}

export function SearchPalette({
  onClose,
  onCommand,
  onHistory,
  open,
}: {
  onClose: () => void;
  onCommand?: ((input: CommandInput) => void) | undefined;
  onHistory?: () => void;
  open: boolean;
}): ReactNode {
  const pendingAction = useRef<(() => void) | null>(null);
  useEffect(() => {
    if (open) {
      return;
    }
    const run = pendingAction.current;
    pendingAction.current = null;
    run?.();
  }, [open]);

  if (!open) {
    return null;
  }
  return (
    <PaletteDialog
      onAction={(run) => {
        pendingAction.current = run;
      }}
      onClose={onClose}
      onCommand={onCommand}
      onHistory={onHistory}
    />
  );
}

function PaletteDialog({
  onAction,
  onClose,
  onCommand,
  onHistory,
}: {
  onAction: (run: () => void) => void;
  onClose: () => void;
  onCommand: ((input: CommandInput) => void) | undefined;
  onHistory: (() => void) | undefined;
}): ReactNode {
  const [query, setQuery] = useState("");
  const [active, setActive] = useState<{ readonly hits: string; readonly id: string | null }>({
    hits: "",
    id: null,
  });
  const inputRef = useRef<HTMLInputElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [filters, setFilters] = useState<SearchBarFilters>({});
  const scope = useBarScope(query);
  const whoAmI = useQuery(whoAmIQuery());
  const [recents] = useState(() => readRecents(whoAmI.data?.login));
  const [actions] = useState(() => appKeymap.actions());
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: inputRef, onClose, open: true });
  useKeymap(DIALOG_SCOPE, [
    {
      effect: "moves the reader",
      id: "search-close",
      inEditable: true,
      keys: "$mod+k",
      label: "Close search",
      run: onClose,
    },
  ]);
  const searchText = query.trim();
  const needle = searchText.toLowerCase();
  const tooShort = searchText.length < 2;
  const tooLong = searchText.length > SEARCH_QUERY_MAX;
  const queryEnabled = !tooShort && !tooLong;

  const narrowed = searchRequest(filters, scope.targets.project);
  const narrowings = searchFilterChips(filters);
  const {
    asked,
    pausedAt,
    search,
    waiting: waitingForQuery,
  } = useTieredSearch({ enabled: queryEnabled, request: narrowed, words: searchText });
  const projects = useQuery(projectsQuery());
  const narrowing = useSearchNarrowing({ filters, onFilters: setFilters, projects });
  const results = search.data?.results ?? emptyResults;
  const broadened = search.data?.query?.broadened === true;
  const operators = broadened ? [] : searchOperators(search.data?.query?.operators);
  const degraded = search.data?.degraded;
  const groups = groupResults(results);
  const keyOrTitle =
    /^[a-z][a-z0-9]{1,9}-[1-9][0-9]*$/iu.test(searchText) ||
    results.some((result) => searchResultTitle(result)?.toLowerCase() === needle);
  const [answerCard] = useAnswerCardPreview();
  const configured = useQuery({ ...goingCapabilityQuery(), enabled: answerCard }).data?.answer
    .configured;
  const answerAllowed = answerCard && queryEnabled && !keyOrTitle;
  const login = whoAmI.data?.login;
  const project = filters.project ?? "";
  const [cardInput] = useState(() => ({ current: { context: scope.context, words: searchText } }));
  cardInput.current.context = scope.context;
  cardInput.current.words = searchText;
  const stopAnswer = useRef<() => boolean>(undefined);
  const [selectedHitFor, selectHitFor] = useState("");
  const canOpenPanel = answerAllowed && configured && login !== undefined && onCommand;
  const openPanel = (line: "ask" | "do", mode: "ask" | "auto_review" = "ask") => {
    if (!canOpenPanel) return;
    canOpenPanel({ words: searchText, context: scope.context, line, mode });
    onClose();
  };
  const actionOptions = actions
    .filter((action) => action.label.toLowerCase().includes(needle))
    .map((action) => {
      const row: ActionRow = {
        action,
        id: `search-option-action-${action.scope}-${action.id}`,
        kind: "action",
      };
      return {
        hint: <KeyHints keys={action.keys} />,
        label: action.label,
        leads: action.label.toLowerCase().startsWith(needle),
        row,
      };
    });
  const projectRows: ProjectRow[] =
    needle === ""
      ? []
      : (projects.data ?? emptyProjects)
          .filter((project) => `${project.key} ${project.name}`.toLowerCase().includes(needle))
          .map((project) => ({
            id: `search-option-project-${project.key}`,
            kind: "project",
            project,
          }));
  const recentRows: RecentRow[] =
    searchText === ""
      ? recents.map((item) => ({ id: `search-option-recent-${item.path}`, item, kind: "recent" }))
      : [];
  const showHits = queryEnabled && !waitingForQuery && search.data !== undefined;
  const shown = showHits ? search.data : undefined;
  const placeOf = new Map<SearchResult, number>();
  for (const [place, result] of results.entries()) {
    if (!placeOf.has(result)) {
      placeOf.set(result, place);
    }
  }
  const hitGroups =
    shown === undefined
      ? []
      : groups.map(({ owner, results: ownerResults }) => ({
          owner,
          rows: ownerResults.map(
            (result): ResultRow => ({
              id: optionId(result),
              kind: "result",
              rank: shown.offset + (placeOf.get(result) ?? -1) + 1,
              result,
              searchId: shown.search_id,
            })
          ),
        }));
  const newIssue = useNewIssueOffer({
    firstMessage: !answerCard,
    offered: showHits && results.length === 0,
    onOpen: (key) => {
      navigate(buildIssuePath({ key, kind: "issue" }));
      onClose();
    },
    project: scope.targets.project,
    words: searchText,
  });
  const sendToAgent = useSendToAgentOffer({
    block: scope.targets.block,
    issue: scope.targets.issue,
    offered: !answerCard,
    words: searchText,
  });
  const commandSections: readonly CommandSection[] = [
    {
      id: RECENT_GROUP_ID,
      label: "Recent",
      options: recentRows.map((row) => ({
        hint: null,
        label: row.item.label,
        row,
      })),
    },
    {
      id: ACTIONS_GROUP_ID,
      label: "Actions",
      options: actionOptions.filter((option) => option.leads),
    },
    {
      id: PROJECTS_GROUP_ID,
      label: "Projects",
      options: projectRows.map((row) => ({
        hint: (
          <span className={`shrink-0 font-mono text-xs ${textMutedOnSurface}`}>
            {row.project.key}
          </span>
        ),
        label: row.project.name,
        row,
      })),
    },
  ];
  const newIssueSection = offerSection(NEW_ISSUE_GROUP_ID, "New issue", newIssue);
  const sendToAgentSection = offerSection(
    SEND_TO_AGENT_GROUP_ID,
    "This issue's agent",
    sendToAgent
  );
  const moreActions: CommandSection = {
    id: MORE_ACTIONS_GROUP_ID,
    label: "More actions",
    options: actionOptions.filter((option) => !option.leads),
  };
  const footSections: readonly CommandSection[] = [
    moreActions,
    sendToAgentSection,
    newIssueSection,
  ];
  const footRows = footSections.reduce((count, section) => count + section.options.length, 0);
  const rows: PaletteRow[] = [
    ...commandSections.flatMap((section) => section.options.map((option) => option.row)),
    ...hitGroups.flatMap((group) => group.rows),
    ...footSections.flatMap((section) => section.options.map((option) => option.row)),
  ];
  const listedQuery = showHits ? asked : "";
  const chosen = rows.findIndex((row) => row.id === active.id);
  const reranked = listedQuery !== "" && listedQuery === active.hits;
  const askFirst = canOpenPanel && selectedHitFor !== searchText;
  const activeIndex = askFirst ? -1 : chosen === -1 && !reranked && rows.length > footRows ? 0 : chosen;
  const activeRow = rows[activeIndex];
  const shownId = activeRow?.id ?? null;
  const highlightedQuery = !answerCard || shownId !== null || reranked ? listedQuery : "";
  if (shownId !== active.id || highlightedQuery !== active.hits) {
    setActive({ hits: highlightedQuery, id: shownId });
  }
  useLayoutEffect(() => {
    if (shownId === null) {
      return;
    }
    const keepInView = () => {
      const highlighted = document.getElementById(shownId);
      if (highlighted !== null) placeInView(highlighted, { block: "nearest" });
    };
    keepInView();
    const list = listRef.current;
    if (list === null) {
      return;
    }
    const sizes = new ResizeObserver(keepInView);
    sizes.observe(list);
    return () => sizes.disconnect();
  }, [shownId]);

  useCloseOnNavigation(true, onClose);

  const selectRow = (row: PaletteRow) => {
    if (row.kind === "offer") {
      row.select();
      return;
    }
    if (row.kind === "action") {
      onAction(row.action.run);
    } else {
      if (row.kind === "result" && row.searchId !== undefined) {
        reportOpenedHit({
          id: row.result.id,
          kind: row.result.kind,
          login: signedInLogin(queryClient),
          rank: row.rank,
          searchId: row.searchId,
        });
      }
      navigate(
        row.kind === "project"
          ? buildProjectPath({ kind: "project", project: row.project.key })
          : row.kind === "recent"
            ? row.item.path
            : row.result.href
      );
    }
    onClose();
  };
  const searchOut = waitingForQuery || (queryEnabled && search.isFetching);
  const firstMore = rows.length - footRows;
  const walkable = searchOut && activeIndex < firstMore ? firstMore : rows.length;
  const handleKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (inputMethodKey(event)) {
      return;
    }
    if (event.key === "Escape" && stopAnswer.current?.()) {
      event.preventDefault();
      event.stopPropagation();
      return;
    }
    if (scope.handleKey(event)) {
      event.preventDefault();
    } else if ((event.key === "ArrowDown" || event.key === "ArrowUp") && walkable > 0) {
      event.preventDefault();
      const delta = event.key === "ArrowDown" ? 1 : -1;
      const next =
        activeIndex === -1
          ? delta === 1
            ? 0
            : walkable - 1
          : stepActive(activeIndex, delta, walkable);
      selectHitFor(searchText);
      setActive({ hits: listedQuery, id: rows[next]?.id ?? null });
    } else if (
      canOpenPanel &&
      ((event.key === "Enter" && askFirst) ||
        (event.key.toLowerCase() === "k" && event.shiftKey && (event.metaKey || event.ctrlKey)))
    ) {
      event.preventDefault();
      openPanel("ask");
    } else if (event.key === "Enter" && activeRow !== undefined) {
      event.preventDefault();
      selectRow(activeRow);
    }
  };

  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop50}`} onClick={onClose} />
      {}
      <div className="pointer-events-none fixed inset-x-0 top-12 bottom-0 z-50 flex items-start justify-center xl:top-20 xl:bottom-4 xl:px-4">
        <div
          aria-label="Search"
          aria-modal="true"
          className={`pointer-events-auto flex max-h-full w-full flex-col overflow-hidden rounded-b-lg border shadow-2xl xl:max-w-2xl xl:rounded-lg ${card} ${borderDefault}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          {scope.header}
          {}
          <div className={`shrink-0 border-b p-3 ${borderDefault}`}>
            <ControlRow
              chips={narrowings.map(({ label, name }) => ({
                key: name,
                label,
                remove: () => setFilters({ ...filters, ...FILTER_REMOVALS[name] }),
              }))}
              search={{
                combobox: {
                  activeId: activeRow?.id,
                  controls: "search-results",
                  expanded: rows.length > 0,
                },
                label: "Search",
                maxLength: null,
                onChange: (value) => {
                  setQuery(value);
                  selectHitFor("");
                  setActive({ hits: "", id: null });
                },
                onKeyDown: handleKeyDown,
                placeholder: "Search Dispatch",
                ref: inputRef,
                value: query,
              }}
              trigger={{ ...narrowing, count: narrowings.length }}
            />
          </div>
          {}
          <div className={`shrink-0 border-b ${borderDefault}`}>
            <SearchOperators inUse={operators} />
          </div>
          {answerCard && login && !searchText && onHistory ? (
            <Button onClick={() => { onHistory(); onClose(); }} type="button" variant="secondary-compact">
              Command history
            </Button>
          ) : null}
          {answerAllowed && configured === false ? (
            <p className={barNoteClassName} data-testid="going-cannot-answer" role="status">
              {NO_MODEL_WORDS}
            </p>
          ) : null}
          {answerAllowed && configured && login !== undefined && pausedAt !== undefined ? (
            <Suspense
              fallback={
                <p className={barNoteClassName} role="status">
                  Answering…
                </p>
              }
            >
              <GoingCard
                input={cardInput}
                inputRef={inputRef}
                key={`${project}\0${login}\0${searchText}`}
                login={login}
                onOpen={canOpenPanel ? () => openPanel("ask") : undefined}
                onPropose={canOpenPanel ? (mode) => openPanel("do", mode) : undefined}
                project={project}
                started={pausedAt}
                stopRef={stopAnswer}
                words={searchText}
              />
            </Suspense>
          ) : null}
          {rows.length === 0 ? null : (
            <div
              aria-label="Search results"
              className="max-h-[60vh] min-h-20 flex-1 overflow-y-auto"
              id="search-results"
              ref={listRef}
              role="listbox"
            >
              {commandSections.map((section) => (
                <CommandGroup
                  activeId={activeRow?.id}
                  key={section.id}
                  onSelect={selectRow}
                  section={section}
                />
              ))}
              {hitGroups.map(({ owner, rows: hitRows }) => {
                const header =
                  owner.kind === "issue"
                    ? {
                        id: `issue:${owner.key}`,
                        key: owner.key,
                        name: owner.title,
                        status: owner.status,
                      }
                    : {
                        id: `document:${owner.artifact_id}`,
                        key: owner.project,
                        name: owner.name,
                        status: undefined,
                      };
                const muted = header.status === "done";
                return (
                  <Fragment key={header.id}>
                    {}
                    {}
                    <div
                      aria-hidden="true"
                      aria-label={`${header.key}: ${header.name}`}
                      className={`flex min-w-0 items-center gap-2 border-b px-3 py-1.5 text-xs ${borderDefault} ${surfaceMutedBg} ${
                        muted ? textMutedOnSurfaceMuted : ""
                      }`}
                      data-status={header.status}
                      id={`search-group-${header.id}`}
                      role="presentation"
                    >
                      <span className="font-semibold">{header.key}</span>
                      <span
                        className={`min-w-0 flex-1 truncate ${
                          muted ? textMutedOnSurfaceMuted : textSecondaryOnSurfaceMuted
                        }`}
                      >
                        {header.name}
                      </span>
                      {header.status === undefined ? null : <StatusBadge status={header.status} />}
                    </div>
                    {}
                    <fieldset aria-labelledby={`search-group-${header.id}`} className="min-w-0">
                      {hitRows.map((row) => (
                        <ResultOption
                          active={activeRow?.id === row.id}
                          muted={muted}
                          key={row.id}
                          onSelect={() => selectRow(row)}
                          preview={answerCard}
                          result={row.result}
                        />
                      ))}
                    </fieldset>
                  </Fragment>
                );
              })}
              {footSections.map((section) => (
                <CommandGroup
                  activeId={activeRow?.id}
                  key={section.id}
                  onSelect={selectRow}
                  section={section}
                />
              ))}
            </div>
          )}
          {}
          {sendToAgent?.said}
          {newIssue?.said}
          {tooShort ? (
            <p className={`shrink-0 px-3 py-3 text-sm ${textMutedOnSurface}`}>
              Type at least 2 characters
            </p>
          ) : tooLong ? (
            <p className={`shrink-0 px-3 py-3 text-sm ${textMutedOnSurface}`}>
              Search with a short phrase: {searchText.length} characters is over the{" "}
              {SEARCH_QUERY_MAX}-character limit
            </p>
          ) : waitingForQuery || search.isPending ? (
            <p className={`shrink-0 px-3 py-3 text-sm ${textMutedOnSurface}`}>Searching…</p>
          ) : search.isError && search.data === undefined ? (
            <div className="shrink-0 p-3">
              <QueryError
                message="Search failed."
                onRetry={() => {
                  void search.refetch();
                }}
                retrying={search.isFetching}
              />
            </div>
          ) : results.length === 0 ? (
            <p className={`shrink-0 px-3 py-3 text-sm ${textMutedOnSurface}`}>
              No results for &quot;{searchText}&quot;
            </p>
          ) : search.data?.total !== undefined &&
            (search.data.total > results.length || search.data.total_capped === true) ? (
            <p className={barNoteClassName}>
              Showing the best {results.length} of {search.data.total}
              {search.data.total_capped === true ? "+" : ""} matches
            </p>
          ) : projects.isError && needle !== "" ? (
            <div className="shrink-0 p-3">
              <QueryError
                message="Could not load projects."
                onRetry={() => {
                  void projects.refetch();
                }}
                retrying={projects.isFetching}
              />
            </div>
          ) : null}
          {}
          {degraded ? (
            <p
              className={`shrink-0 px-3 pb-2 text-xs ${textMutedOnSurface}`}
              data-testid="search-degraded"
              role="status"
            >
              {degraded === SEARCH_DEGRADED_INDEXES_BUILDING ? (
                "The search indexes are still being built after a deploy, so a hit may be missing or ranked lower."
              ) : (
                <>
                  Searching words only: meaning search{" "}
                  {degraded === SEARCH_DEGRADED_MEANING_TIMEOUT ? "timed out" : "is not running"},
                  so a hit that uses other words may be missing.
                </>
              )}
            </p>
          ) : null}
          {broadened ? (
            <p
              className={`shrink-0 px-3 pb-2 text-xs ${textMutedOnSurface}`}
              data-testid="search-broadened"
              role="status"
            >
              {SEARCH_BROADENED_NOTICE}
            </p>
          ) : null}
          {}
          <div
            className={`hidden shrink-0 flex-wrap items-center gap-x-3 gap-y-1 border-t px-3 py-2 text-xs pointer-fine:flex ${borderDefault} ${textMutedOnSurface}`}
            data-testid="search-keyboard-hints"
          >
            <span className="inline-flex items-center gap-1">
              <kbd className={`rounded px-1 py-0.5 font-medium ${kbdHint}`}>↑</kbd>
              <kbd className={`rounded px-1 py-0.5 font-medium ${kbdHint}`}>↓</kbd>
              to move
            </span>
            <span className="inline-flex items-center gap-1">
              <kbd className={`rounded px-1 py-0.5 font-medium ${kbdHint}`}>Enter</kbd>
              to open
            </span>
            <span className="inline-flex items-center gap-1">
              <kbd className={`rounded px-1 py-0.5 font-medium ${kbdHint}`}>Esc</kbd>
              to close
            </span>
          </div>
        </div>
      </div>
    </>
  );
}
