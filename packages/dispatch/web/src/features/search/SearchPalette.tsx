import type { Project } from "@legion/contracts";
import {
  SEARCH_BROADENED_NOTICE,
  SEARCH_DEGRADED_INDEXES_BUILDING,
  SEARCH_DEGRADED_MEANING_PARTIAL,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
  searchWordsLeftOutNotice,
} from "@legion/contracts/dispatch-api-constants";
import type { SearchResult } from "@legion/contracts/dispatch-api-v2";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import { Badge, Field, Input, Kbd, Listbox, ListboxGroup, ListboxRow } from "@legion/design/ui";
import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Fragment,
  type KeyboardEvent,
  lazy,
  type ReactNode,
  Suspense,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useNavigate } from "react-router-dom";
import { goingCapabilityQuery, projectsQuery, whoAmIQuery } from "../../api/queries";
import { ControlRow, type FilterTriggerProps } from "../../components/list/ControlRow";
import { StatusBadge } from "../../components/list/status";
import { MultiSelect } from "../../components/MultiSelect";
import { PeoplePicker } from "../../components/PeoplePicker";
import { QueryError } from "../../components/QueryError";
import { useNestedPanels } from "../../components/useNestedPanels";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import {
  searchHitBg,
  searchHitText,
  textPrimaryOnSurface,
  textSecondaryOnSurfaceMuted,
} from "../../theme/classes";
import {
  backdrop50,
  borderDefault,
  card,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { searchDraftTime, useUnsentDrafts } from "../conversation/unsent-drafts";
import { placeInView } from "../doc/readers-place";
import { NO_MODEL_WORDS } from "../going/answer-status";
import { issueStatuses, statusText } from "../project/board-model";
import { RefKindIcon } from "../refs/kind-icons";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { DeletedBody, EditedMark } from "../refs/PostMarks";
import { buildIssuePath, buildProjectPath, issueKeyPattern } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { type DispatchReferenceRoute, nodeRouteFromHref } from "../refs/routes";
import { type EarlyWords, useTakeCaret } from "../shell/early-words";
import { KeyHints } from "../shell/KeyHints";
import type { KeymapAction } from "../shell/keymap";
import { useCloseOnNavigation, useDialog } from "../shell/useDialog";
import { plainWrite, signedInLogin, useWriteSelection } from "../writes/write-store";
import { useAnswerCardPreview } from "./AnswerCardPreference";
import { AskHitStatus } from "./AskHitStatus";
import { NEW_ISSUE_GROUP_ID, NewIssueSaid, useNewIssueOffer } from "./NewIssueOffer";
import { barNoteClassName, type Offer, type OfferRow } from "./offer";
import { reportOpenedHit } from "./opened-hits";
import type { Opening } from "./opening";
import { type RecentItem, readRecents } from "./recents";
import { SearchOperators } from "./SearchOperators";
import { SEND_TO_AGENT_GROUP_ID, SendToAgentSaid, useSendToAgentOffer } from "./SendToAgentOffer";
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
  searchResultProse,
  searchResultTitle,
  snippetCut,
  stepActive,
} from "./search-model";
import { sendToAgent } from "./send-to-agent";
import { useBarScope } from "./useBarScope";
import { useTieredSearch } from "./useTieredSearch";

const GoingCard = lazy(() => import("./GoingCard"));

const emptyResults: SearchResult[] = [];
const emptyProjects: Project[] = [];
const ACTIONS_GROUP_ID = "search-group-actions";
const MORE_ACTIONS_GROUP_ID = "search-group-more-actions";
const PROJECTS_GROUP_ID = "search-group-projects";
const RECENT_GROUP_ID = "search-group-recent";
const TYPED_ISSUE_KEY = new RegExp(`^${issueKeyPattern}$`, "iu");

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
  onSelect,
  reference,
}: {
  active: boolean;
  children: ReactNode;
  id: string;
  onSelect: () => void;
  reference?: DispatchReferenceRoute;
}): ReactNode {
  return (
    <ReferenceHostIs host="control">
      <ListboxRow
        active={active}
        id={id}
        onClick={onSelect}
        onKeyDown={(event) => {
          if (event.key === "Enter" || event.key === " ") {
            event.preventDefault();
            onSelect();
          }
        }}
        {...(reference === undefined ? undefined : referenceTriggerProps(reference))}
      >
        {children}
      </ListboxRow>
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
  const prose = searchResultProse(result);
  const kind = searchResultKind(result.kind);
  const deleted = postDeletion(result);
  const cut = snippetCut(result.snippet_tree);

  return (
    <PaletteOption
      active={active}
      id={optionId(result)}
      onSelect={onSelect}
      reference={nodeRouteFromHref(result.href)}
    >
      <div className="min-w-0 flex-1">
        <div
          className={`flex min-w-0 items-center gap-2 text-xs ${
            muted ? textMutedOnSurfaceMuted : textSecondaryOnSurface
          }`}
        >
          {kind === undefined ? null : <RefKindIcon kind={kind} />}
          <Badge>{kindLabel(result.kind)}</Badge>
          {result.artifact === undefined ? null : (
            <span className="truncate">{result.artifact.name}</span>
          )}
          <EditedMark at={result.edited_at} className="shrink-0" deleted={deleted} />
        </div>
        {deleted === null ? (
          <MarkdownPreview
            className={`mt-1 text-sm ${muted ? textMutedOnSurfaceMuted : textPrimaryOnSurface}`}
            highlightClassName={`rounded px-0.5 ${searchHitBg} ${searchHitText}`}
            lead={preview && cut.start ? "…" : undefined}
            lines={2}
            linkLook={preview ? "text" : undefined}
            markdown={prose.markdown}
            source={prose.source}
            surface="search-result"
            taskComments={prose.taskComments}
            trail={preview && cut.end ? "…" : undefined}
            tree={result.snippet_tree}
            wholeText
          />
        ) : (
          <DeletedBody className="mt-1 block" deleted={deleted} onGrey />
        )}
        {result.ask === undefined ? null : (
          <AskHitStatus
            ask={result.ask}
            linkLook={preview ? "text" : undefined}
            muted={muted}
            source={prose.source}
          />
        )}
      </div>
    </PaletteOption>
  );
}

function CommandOption({
  active,
  children,
  id,
  label,
  onSelect,
}: {
  active: boolean;
  children: ReactNode;
  id: string;
  label: string;
  onSelect: () => void;
}): ReactNode {
  return (
    <PaletteOption active={active} id={id} onSelect={onSelect}>
      <span className={`min-w-0 flex-1 truncate ${textPrimaryOnSurface}`}>{label}</span>
      {children}
    </PaletteOption>
  );
}

type CommandRow = ActionRow | OfferRow | ProjectRow | RecentRow;

function CommandHint({ row }: { row: CommandRow }): ReactNode {
  if (row.kind === "action") {
    return <KeyHints keys={row.action.keys} />;
  }
  if (row.kind === "project") {
    return (
      <span className={`shrink-0 font-mono text-xs ${textMutedOnSurfaceMuted}`}>
        {row.project.key}
      </span>
    );
  }
  return null;
}

interface CommandSection {
  id: string;
  label: string;
  options: readonly { label: string; row: CommandRow }[];
}

function offerSection(
  id: string,
  label: string,
  offer: Offer<unknown> | undefined
): CommandSection {
  const row = offer?.row;
  return {
    id,
    label,
    options: row === undefined ? [] : [{ label: row.label, row }],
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
        className={`flex min-w-0 items-center border-b px-3 py-1 text-xs font-semibold ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnSurfaceMuted}`}
        id={section.id}
        role="presentation"
      >
        {section.label}
      </div>
      <ListboxGroup aria-labelledby={section.id}>
        {section.options.map(({ label, row }) => (
          <CommandOption
            active={row.id === activeId}
            id={row.id}
            key={row.id}
            label={label}
            onSelect={() => onSelect(row)}
          >
            <CommandHint row={row} />
          </CommandOption>
        ))}
      </ListboxGroup>
    </>
  );
}

const FILTER_REMOVALS: Record<SearchFilterName, SearchBarFilters> = {
  author: { author: undefined },
  project: { project: undefined },
  status: { status: undefined },
  updatedSince: { updatedSince: undefined },
};

type FilterListName = "author" | "project" | "status";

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
  const set = (patch: SearchBarFilters) => onFilters({ ...filters, ...patch });
  return {
    onOpenChange: setOpen,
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
          <PeoplePicker
            {...filterList("author")}
            label="Author"
            mode="single"
            onPick={(author) => set({ author })}
            typed={{ accepts: "text", label: (text) => `Use ${text}` }}
          />
        ) : null}
        {filters.updatedSince === undefined ? (
          <Field label="Updated since">
            <Input
              onChange={(event) => {
                const { value } = event.target;
                if (Number(value.slice(0, 4)) >= 1000) {
                  set({ updatedSince: value });
                }
              }}
              type="date"
            />
          </Field>
        ) : null}
      </>
    ),
  };
}

export function SearchPalette({
  early,
  onClose,
  openedAt,
}: {
  early: EarlyWords;
  onClose: () => void;
  openedAt: Opening | undefined;
}): ReactNode {
  const pendingAction = useRef<(() => void) | null>(null);
  useEffect(() => {
    if (openedAt !== undefined) {
      return;
    }
    const run = pendingAction.current;
    pendingAction.current = null;
    run?.();
  }, [openedAt]);

  if (openedAt === undefined) {
    return null;
  }
  return (
    <PaletteDialog
      early={early}
      onAction={(run) => {
        pendingAction.current = run;
      }}
      onClose={onClose}
      openedAt={openedAt}
    />
  );
}

function PaletteDialog({
  early,
  onAction,
  onClose,
  openedAt,
}: {
  early: EarlyWords;
  onAction: (run: () => void) => void;
  onClose: () => void;
  openedAt: Opening;
}): ReactNode {
  const [typed, setQuery] = useState<
    { readonly text: string; readonly draftKey?: string } | undefined
  >(early.text === "" ? undefined : { text: early.text });
  const [active, setActive] = useState<{ readonly hits: string; readonly id: string | null }>({
    hits: "",
    id: null,
  });
  const inputRef = useRef<HTMLInputElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [filters, setFilters] = useState<SearchBarFilters>({});
  const scope = useBarScope(openedAt);
  const drafts = useUnsentDrafts();
  const keptSend = drafts.useSearchSend(scope.targets.issue);
  const issue = scope.targets.issue;
  const savedRow = useWriteSelection(
    `search-draft:${issue ?? ""}`,
    issue === undefined ? [] : [{ kind: plainWrite.name }],
    (rows) =>
      rows
        .filter(
          (row) =>
            row.status === "refused" &&
            row.draftOnly !== undefined &&
            row.issue === issue &&
            row.login === signedInLogin(queryClient)
        )
        .sort((a, b) => searchDraftTime(a, a.pressedAt) - searchDraftTime(b, b.pressedAt))
        .at(-1)
  );
  const savedDraft =
    savedRow?.status === "refused" && savedRow.draftOnly !== undefined
      ? {
          draftPressedAt: searchDraftTime(savedRow, savedRow.pressedAt),
          key: savedRow.key,
          text: savedRow.draftOnly,
        }
      : undefined;
  const restored =
    savedDraft !== undefined &&
    (keptSend === undefined || searchDraftTime(savedDraft) >= searchDraftTime(keptSend))
      ? savedDraft
      : keptSend;
  const query = typed?.text ?? restored?.text ?? "";
  const draftKey = typed === undefined ? restored?.key : typed.draftKey;
  const whoAmI = useQuery(whoAmIQuery());
  const [recents] = useState(() => readRecents(whoAmI.data?.login));
  const { actions } = openedAt;
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: inputRef, onClose, open: true });
  useTakeCaret(early, inputRef);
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
  const results = search.data?.items ?? emptyResults;
  const broadened = search.data?.query?.broadened === true;
  const wordsLeftOut = search.data?.query?.words_left_out ?? 0;
  const operators = broadened ? [] : searchOperators(search.data?.query?.operators);
  const degraded = search.data?.degraded;
  const groups = groupResults(results);
  const keyOrTitle =
    TYPED_ISSUE_KEY.test(searchText) ||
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
  const actionOptions = actions
    .filter((action) => action.label.toLowerCase().includes(needle))
    .map((action) => {
      const row: ActionRow = {
        action,
        id: `search-option-action-${action.scope}-${action.id}`,
        kind: "action",
      };
      return {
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
  const agentOffer = useSendToAgentOffer({
    block: scope.targets.block,
    issue: scope.targets.issue,
    offered: !answerCard,
    send: (writes, write) => {
      const pressed = { text: query, draftKey };
      setQuery(pressed);
      return sendToAgent(writes, write, {
        text: pressed.text,
        onDraftReplaced:
          draftKey === undefined
            ? undefined
            : () => {
                drafts.forgetSearchSend(write.issue, draftKey);
                const prior = writes
                  .picked({ key: draftKey })
                  .find(
                    (row) =>
                      row.status === "refused" &&
                      row.draftOnly !== undefined &&
                      row.issue === write.issue
                  );
                if (prior !== undefined) writes.discard(prior.id);
              },
        keepDraft: (key, draftPressedAt) => {
          if (!drafts.keepSearchSend(write.issue, { draftPressedAt, key, text: pressed.text })) {
            return false;
          }
          setQuery((input) => (input === pressed ? { text: pressed.text, draftKey: key } : input));
          return true;
        },
      });
    },
    words: searchText,
  });
  const commandSections: readonly CommandSection[] = [
    {
      id: RECENT_GROUP_ID,
      label: "Recent",
      options: recentRows.map((row) => ({ label: row.item.label, row })),
    },
    {
      id: ACTIONS_GROUP_ID,
      label: "Actions",
      options: actionOptions.filter((option) => option.leads),
    },
    {
      id: PROJECTS_GROUP_ID,
      label: "Projects",
      options: projectRows.map((row) => ({ label: row.project.name, row })),
    },
  ];
  const newIssueSection = offerSection(NEW_ISSUE_GROUP_ID, "New issue", newIssue);
  const sendToAgentSection = offerSection(SEND_TO_AGENT_GROUP_ID, "This issue's agent", agentOffer);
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
  const activeIndex = chosen === -1 && !reranked && rows.length > footRows ? 0 : chosen;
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
  const entered = useRef(early.entered);
  const openEntered = useEffectEvent(() => {
    if (entered.current !== true) return;
    entered.current = false;
    if (activeRow?.kind === "recent" || activeRow?.kind === "project") selectRow(activeRow);
  });
  useEffect(() => openEntered(), []);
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
      setActive({ hits: listedQuery, id: rows[next]?.id ?? null });
    } else if (event.key === "Enter" && activeRow !== undefined) {
      event.preventDefault();
      selectRow(activeRow);
    }
  };

  return (
    <>
      {/* biome-ignore lint/plugin/literal-style: the backdrop stays under the palette's filter panel, which AnchoredPanel portals to the body at z-index 300, below every layer variable. */}
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop50}`} onClick={onClose} />
      {/* biome-ignore lint/plugin/literal-style: the palette stays under its own filter panel, which AnchoredPanel portals to the body at z-index 300, below every layer variable. */}
      <div className="pointer-events-none fixed inset-x-0 top-12 bottom-0 z-50 flex items-start justify-center xl:top-20 xl:bottom-4 xl:px-4">
        {/* biome-ignore lint/plugin/native-control: a base-ui Dialog would trap focus out of the filter panel that AnchoredPanel portals to the body, and close on a press in it. */}
        <div
          aria-label="Search"
          aria-modal="true"
          className={`pointer-events-auto flex max-h-full w-full flex-col overflow-hidden rounded-b-lg border shadow-2xl xl:max-w-2xl xl:rounded-lg ${card} ${borderDefault}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          {scope.header}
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
                  setQuery({ text: value, draftKey });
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
          <div className={`shrink-0 border-b ${borderDefault}`}>
            <SearchOperators inUse={operators} />
          </div>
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
                project={project}
                started={pausedAt}
                stopRef={stopAnswer}
                words={searchText}
              />
            </Suspense>
          ) : null}
          {rows.length === 0 ? null : (
            <Listbox
              aria-label="Search results"
              className="max-h-[60vh] min-h-20 flex-1 overflow-y-auto"
              grouped
              id="search-results"
              onMouseDown={(event) => event.preventDefault()}
              ref={listRef}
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
                    <div
                      aria-hidden="true"
                      aria-label={`${header.key}: ${header.name}`}
                      className={`flex min-w-0 items-center gap-2 border-b px-3 py-1 text-xs ${borderDefault} ${surfaceMutedBg} ${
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
                    <ListboxGroup aria-labelledby={`search-group-${header.id}`}>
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
                    </ListboxGroup>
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
            </Listbox>
          )}
          {agentOffer === undefined ? null : <SendToAgentSaid {...agentOffer.said} />}
          {newIssue === undefined ? null : <NewIssueSaid {...newIssue.said} />}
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
                error={search.error}
                message="Search failed."
                onRetry={() => search.refetch()}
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
                error={projects.error}
                message="Could not load projects."
                onRetry={() => projects.refetch()}
                retrying={projects.isFetching}
              />
            </div>
          ) : null}
          {degraded ? (
            <p
              className={`shrink-0 px-3 pb-2 text-xs ${textMutedOnSurface}`}
              data-testid="search-degraded"
              role="status"
            >
              {degraded === SEARCH_DEGRADED_INDEXES_BUILDING ? (
                "The search indexes are still being built after a deploy, so a hit may be missing or ranked lower."
              ) : degraded === SEARCH_DEGRADED_MEANING_PARTIAL ? (
                "Part of the meaning search did not run, so some results were found by their words only, and one that uses other words may be missing."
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
          {wordsLeftOut > 0 ? (
            <p
              className={`shrink-0 px-3 pb-2 text-xs ${textMutedOnSurface}`}
              data-testid="search-words-left-out"
              role="status"
            >
              {searchWordsLeftOutNotice(wordsLeftOut)}
            </p>
          ) : null}
          <div
            className={`hidden shrink-0 flex-wrap items-center gap-x-3 gap-y-1 border-t px-3 py-2 text-xs pointer-fine:flex ${borderDefault} ${textMutedOnSurface}`}
            data-testid="search-keyboard-hints"
          >
            <span className="inline-flex items-center gap-1">
              <Kbd>↑</Kbd>
              <Kbd>↓</Kbd>
              to move
            </span>
            <span className="inline-flex items-center gap-1">
              <Kbd>Enter</Kbd>
              to open
            </span>
            <span className="inline-flex items-center gap-1">
              <Kbd>Esc</Kbd>
              to close
            </span>
          </div>
        </div>
      </div>
    </>
  );
}
