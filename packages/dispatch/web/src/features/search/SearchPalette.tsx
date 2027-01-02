import type { Project } from "@legion/contracts";
import {
  LONG_FILES_FAILED_NOTICE,
  LONG_FILES_FILLING_NOTICE,
  LONG_FILES_HEADING,
  longFilesOnlyNotice,
  longFilesTimedOutNotice,
  SEARCH_BROADENED_NOTICE,
  SEARCH_DEGRADED_INDEXES_BUILDING,
  SEARCH_DEGRADED_MEANING_PARTIAL,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
  searchedFileBytes,
  searchedFileHitNotice,
  searchedFilesNotice,
  searchWordsLeftOutNotice,
} from "@legion/contracts/dispatch-api-constants";
import type { SearchOwner, SearchResult } from "@legion/contracts/dispatch-api-v2";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
import {
  Badge,
  Field,
  Input,
  Kbd,
  Listbox,
  ListboxGroup,
  ListboxRow,
  useListboxRows,
} from "@legion/design/ui";
import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  lazy,
  type ReactNode,
  type RefObject,
  Suspense,
  useEffect,
  useEffectEvent,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useNavigate } from "react-router-dom";
import { goingCapabilityQuery, projectsQuery, whoAmIQuery } from "../../api/queries";
import { signedInLogin } from "../../api/query-client";
import { ControlRow, type FilterTriggerProps } from "../../components/list/ControlRow";
import { StatusBadge } from "../../components/list/status";
import { MultiSelect } from "../../components/MultiSelect";
import { PeoplePicker } from "../../components/PeoplePicker";
import { QueryError } from "../../components/QueryError";
import { useNestedPanels } from "../../components/useNestedPanels";
import type { KeymapAction } from "../../hooks/keymap";
import { useCloseOnNavigation } from "../../hooks/useDialog";
import { issueStatuses, statusText } from "../../lib/issue-status";
import { placeInView } from "../../lib/readers-place";
import {
  searchHitBg,
  searchHitText,
  textPrimaryOnSurface,
  textSecondaryOnSurfaceMuted,
} from "../../theme/classes";
import {
  borderDefault,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { NO_MODEL_WORDS } from "../going/answer-status";
import { RefKindIcon } from "../refs/kind-icons";
import { MarkdownPreview } from "../refs/MarkdownPreview";
import { DeletedBody, EditedMark } from "../refs/PostMarks";
import { buildIssuePath, buildProjectPath, issueKeyPattern } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { ReferenceHostIs } from "../refs/reference-host";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { type DispatchReferenceRoute, nodeRouteFromHref } from "../refs/routes";
import { AppDialog } from "../shell/AppDialog";
import { type EarlyWords, useTakeCaret } from "../shell/early-words";
import { KeyHints } from "../shell/KeyHints";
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
  longFileOptionId,
  optionId,
  ownerId,
  searchOperators,
  searchResultKind,
  searchResultProse,
  searchResultTitle,
  snippetCut,
} from "./search-model";
import { useBarScope } from "./useBarScope";
import { type LongFiles, useLongFiles } from "./useLongFiles";
import { useTieredSearch } from "./useTieredSearch";

const GoingCard = lazy(() => import("./GoingCard"));

const emptyResults: SearchResult[] = [];
const emptyProjects: Project[] = [];
const ACTIONS_GROUP_ID = "search-group-actions";
const MORE_ACTIONS_GROUP_ID = "search-group-more-actions";
const PROJECTS_GROUP_ID = "search-group-projects";
const RECENT_GROUP_ID = "search-group-recent";
const RECENTS_SHOWN = 5;
const LONG_FILES_LIST_ID = "search-long-files";
const LONG_FILES_HEADING_ID = "search-long-files-heading";
const MORE_LONG_FILES_ID = "search-option-more-long-files-";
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
  fileBytes: number | undefined;
  id: string;
  kind: "result";
  place?: { rank: number; searchId: string };
  result: SearchResult;
}

interface ResultRowGroup {
  id: string;
  owner: SearchOwner;
  rows: readonly ResultRow[];
}

interface MoreRow {
  id: string;
  kind: "more";
  select: () => void;
}

interface RecentRow {
  id: string;
  item: RecentItem;
  kind: "recent";
}

type PaletteRow = ActionRow | MoreRow | OfferRow | ProjectRow | RecentRow | ResultRow;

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
  fileBytes,
  id,
  muted,
  onSelect,
  preview,
  result,
}: {
  active: boolean;
  fileBytes: number | undefined;
  id: string;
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
      id={id}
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
        {fileBytes === undefined ? null : (
          <p className={`mt-1 text-xs ${muted ? textMutedOnSurfaceMuted : textSecondaryOnSurface}`}>
            {searchedFileHitNotice(fileBytes)}
          </p>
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
  children?: ReactNode;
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

function ResultGroup({
  activeId,
  group: { id, owner, rows },
  onSelect,
  preview,
}: {
  activeId: string | undefined;
  group: ResultRowGroup;
  onSelect: (row: PaletteRow) => void;
  preview: boolean;
}): ReactNode {
  const header =
    owner.kind === "issue"
      ? { key: owner.key, name: owner.title, status: owner.status }
      : { key: owner.project, name: owner.name, status: undefined };
  const muted = header.status === "done";
  return (
    <>
      <div
        aria-hidden="true"
        aria-label={`${header.key}: ${header.name}`}
        className={`flex min-w-0 items-center gap-2 border-b px-3 py-1 text-xs ${borderDefault} ${surfaceMutedBg} ${
          muted ? textMutedOnSurfaceMuted : ""
        }`}
        data-status={header.status}
        id={id}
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
      <ListboxGroup aria-labelledby={id}>
        {rows.map((row) => (
          <ResultOption
            active={activeId === row.id}
            fileBytes={row.fileBytes}
            id={row.id}
            key={row.id}
            muted={muted}
            onSelect={() => onSelect(row)}
            preview={preview}
            result={row.result}
          />
        ))}
      </ListboxGroup>
    </>
  );
}

function LongFilesSection({
  activeId,
  files,
  groups,
  more,
  onSelect,
  preview,
}: {
  activeId: string | undefined;
  files: LongFiles;
  groups: readonly ResultRowGroup[];
  more: MoreRow | undefined;
  onSelect: (row: PaletteRow) => void;
  preview: boolean;
}): ReactNode {
  const { failed, filling, reading, readingMore, timedOut } = files;
  if (reading) {
    return (
      <p
        className={`border-t ${borderDefault} ${barNoteClassName}`}
        data-testid="search-long-files-reading"
        role="status"
      >
        Still searching long files…
      </p>
    );
  }
  const found = groups.reduce((count, { rows }) => count + rows.length, 0);
  const notes = [
    ...(timedOut ? [longFilesTimedOutNotice(found)] : []),
    ...(filling ? [LONG_FILES_FILLING_NOTICE] : []),
    ...(failed ? [LONG_FILES_FAILED_NOTICE] : []),
  ];
  if (found === 0 && notes.length === 0) return null;
  return (
    <section className={`shrink-0 border-t ${borderDefault}`} data-testid="search-long-files">
      {found > 0 || timedOut || filling ? (
        <h2 className="px-3 pt-3 pb-2 text-sm font-semibold" id={LONG_FILES_HEADING_ID}>
          {LONG_FILES_HEADING}
        </h2>
      ) : null}
      {found === 0 ? null : (
        <Listbox
          aria-labelledby={LONG_FILES_HEADING_ID}
          className={`border-t ${borderDefault}`}
          grouped
          id={LONG_FILES_LIST_ID}
          onMouseDown={(event) => event.preventDefault()}
        >
          {groups.map((group) => (
            <ResultGroup
              activeId={activeId}
              group={group}
              key={group.id}
              onSelect={onSelect}
              preview={preview}
            />
          ))}
          {more === undefined ? null : (
            <div className="p-1" role="presentation">
              <CommandOption
                active={more.id === activeId}
                id={more.id}
                label={readingMore ? "Loading…" : "Show more"}
                onSelect={() => onSelect(more)}
              />
            </div>
          )}
        </Listbox>
      )}
      {notes.map((note) => (
        <p className={barNoteClassName} key={note} role="status">
          {note}
        </p>
      ))}
    </section>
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
  const inputRef = useRef<HTMLInputElement>(null);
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
    <AppDialog
      backdrop={50}
      className="flex flex-col"
      initialFocusRef={inputRef}
      label="Search"
      onClose={onClose}
      padded={false}
      placement="under-bar"
      width="2xl"
    >
      <PaletteContents
        early={early}
        inputRef={inputRef}
        onAction={(run) => {
          pendingAction.current = run;
        }}
        onClose={onClose}
        openedAt={openedAt}
      />
    </AppDialog>
  );
}

function PaletteContents({
  early,
  inputRef,
  onAction,
  onClose,
  openedAt,
}: {
  early: EarlyWords;
  inputRef: RefObject<HTMLInputElement | null>;
  onAction: (run: () => void) => void;
  onClose: () => void;
  openedAt: Opening;
}): ReactNode {
  const [query, setQuery] = useState(early.text);
  const [markedIn, setMarkedIn] = useState("");
  const listRef = useRef<HTMLDivElement>(null);
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [filters, setFilters] = useState<SearchBarFilters>({});
  const scope = useBarScope(query, openedAt);
  const whoAmI = useQuery(whoAmIQuery());
  const [recents] = useState(() => readRecents(whoAmI.data?.login).slice(0, RECENTS_SHOWN));
  const { actions } = openedAt;
  const takeCaret = useTakeCaret(early, inputRef);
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
  const longFiles = useLongFiles({
    enabled: queryEnabled && !waitingForQuery,
    request: searchRequest(filters),
    words: searchText,
  });
  const projects = useQuery(projectsQuery());
  const narrowing = useSearchNarrowing({ filters, onFilters: setFilters, projects });
  const results = search.data?.items ?? emptyResults;
  const broadened = search.data?.query?.broadened === true;
  const wordsLeftOut = search.data?.query?.words_left_out ?? 0;
  const longFilesRead = !longFiles.failed && !longFiles.timedOut;
  const resultsBytes = search.data?.file_bytes_searched;
  const answeredFileBytes = longFilesRead ? (longFiles.fileBytes ?? resultsBytes) : resultsBytes;
  const fileBytes = resultsBytes === undefined || longFiles.reading ? undefined : answeredFileBytes;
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
  const hitGroups: readonly ResultRowGroup[] =
    shown === undefined
      ? []
      : groups.map(({ owner, results: ownerResults }) => ({
          id: `search-group-${ownerId(owner)}`,
          owner,
          rows: ownerResults.map(
            (result): ResultRow => ({
              fileBytes: searchedFileBytes(result, longFilesRead),
              id: optionId(result),
              kind: "result",
              place:
                shown.search_id === undefined
                  ? undefined
                  : {
                      rank: shown.offset + (placeOf.get(result) ?? -1) + 1,
                      searchId: shown.search_id,
                    },
              result,
            })
          ),
        }));
  const showsLongFiles =
    queryEnabled && !waitingForQuery && (search.data !== undefined || search.isError);
  const longFileGroups: readonly ResultRowGroup[] = showsLongFiles
    ? longFiles.pages.flatMap((page, index) =>
        groupResults(page).map(({ owner, results: files }) => ({
          id: `search-group-long-files-${index}-${ownerId(owner)}`,
          owner,
          rows: files.map(
            (result): ResultRow => ({
              fileBytes: searchedFileBytes(result, true),
              id: longFileOptionId(result),
              kind: "result",
              result,
            })
          ),
        }))
      )
    : [];
  const longFileRows = longFileGroups.flatMap((group) => group.rows);
  const moreLongFiles: MoreRow | undefined =
    longFileRows.length === 0 || longFiles.more === undefined
      ? undefined
      : {
          id: `${MORE_LONG_FILES_ID}${longFileRows.length}`,
          kind: "more",
          select: longFiles.more,
        };
  const listRows: readonly PaletteRow[] =
    moreLongFiles === undefined ? longFileRows : [...longFileRows, moreLongFiles];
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
    ...listRows,
  ];
  const resultRows = rows.length - listRows.length;
  const firstMore = resultRows - footRows;
  const listedQuery = showHits ? asked : "";
  const reranked = listedQuery !== "" && listedQuery === markedIn;
  const list = useListboxRows({
    marksFirst: !reranked && firstMore > 0,
    onPick: () => {
      if (activeRow !== undefined) selectRow(activeRow);
    },
    rowOf: (marked) => {
      if (!marked.startsWith(MORE_LONG_FILES_ID)) return undefined;
      const shownBefore = Number(marked.slice(MORE_LONG_FILES_ID.length));
      return (longFileRows[shownBefore] ?? longFileRows.at(-1))?.id;
    },
    rows: rows.map((row) => row.id),
  });
  const activeIndex = rows.findIndex((row) => row.id === list.active);
  const activeRow = rows[activeIndex];
  const shownId = activeRow?.id ?? null;
  const shownIn = !answerCard || shownId !== null || reranked ? listedQuery : "";
  if (shownIn !== markedIn) setMarkedIn(shownIn);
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
    if (row.kind === "offer" || row.kind === "more") {
      row.select();
      return;
    }
    if (row.kind === "action") {
      onAction(row.action.run);
    } else {
      if (row.kind === "result" && row.place !== undefined) {
        reportOpenedHit({
          ...row.place,
          id: row.result.id,
          kind: row.result.kind,
          login: signedInLogin(queryClient),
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
  const walkable = searchOut && activeIndex < firstMore ? firstMore : rows.length;
  const handleKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (list.keys(event, { within: walkable })) return;
    if (event.key === "Escape" && stopAnswer.current?.()) {
      event.preventDefault();
      event.stopPropagation();
      return;
    }
    if (scope.handleKey(event)) event.preventDefault();
  };

  return (
    <>
      <div className="flex max-h-[inherit] not-last:shrink-0 flex-col overflow-y-auto [--search-field-height:--spacing(16)] in-data-dialog-foot:scroll-pt-(--search-field-height)">
        {scope.header}
        <div
          className={`shrink-0 border-b p-3 in-data-dialog-foot:sticky in-data-dialog-foot:top-0 in-data-dialog-foot:z-(--layer-page-bar) ${surfaceBg} ${borderDefault}`}
        >
          <ControlRow
            chips={narrowings.map(({ label, name }) => ({
              key: name,
              label,
              remove: () => setFilters({ ...filters, ...FILTER_REMOVALS[name] }),
            }))}
            search={{
              combobox: {
                activeId: activeRow?.id,
                controls:
                  longFileRows.length === 0
                    ? "search-results"
                    : resultRows === 0
                      ? LONG_FILES_LIST_ID
                      : `search-results ${LONG_FILES_LIST_ID}`,
                expanded: rows.length > 0,
              },
              label: "Search",
              maxLength: null,
              onChange: (value) => {
                setQuery(value);
                setMarkedIn("");
                list.setActive(undefined);
              },
              onKeyDown: handleKeyDown,
              placeholder: "Search Dispatch",
              ref: takeCaret,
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
            <div className="shrink-0 p-3" data-testid="going-answer-slot">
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
            </div>
          </Suspense>
        ) : null}
        {resultRows === 0 ? null : (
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
            {hitGroups.map((group) => (
              <ResultGroup
                activeId={activeRow?.id}
                group={group}
                key={group.id}
                onSelect={selectRow}
                preview={answerCard}
              />
            ))}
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
        {sendToAgent === undefined ? null : <SendToAgentSaid {...sendToAgent.said} />}
        {newIssue === undefined ? null : <NewIssueSaid {...newIssue.said} />}
        {tooShort ? (
          <p className={`shrink-0 px-3 py-3 text-sm ${textMutedOnSurface}`}>
            Type at least 2 characters
          </p>
        ) : tooLong ? (
          <p className={`shrink-0 px-3 py-3 text-sm ${textMutedOnSurface}`}>
            Search with a short phrase: {searchText.length} characters is over the{" "}
            {SEARCH_QUERY_MAX}
            -character limit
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
          <p
            className={`shrink-0 px-3 py-3 text-sm [overflow-wrap:anywhere] ${textMutedOnSurface}`}
          >
            {longFileRows.length > 0
              ? longFilesOnlyNotice(searchText)
              : `No results for "${searchText}"${longFiles.reading ? " yet" : ""}`}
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
                {degraded === SEARCH_DEGRADED_MEANING_TIMEOUT ? "timed out" : "is not running"}, so
                a hit that uses other words may be missing.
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
        {fileBytes === undefined ? null : (
          <p
            className={`shrink-0 px-3 pb-2 text-xs ${textMutedOnSurface}`}
            data-testid="search-files-in-part"
            role="status"
          >
            {searchedFilesNotice(fileBytes)}
          </p>
        )}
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
      {showsLongFiles ? (
        <LongFilesSection
          activeId={activeRow?.id}
          files={longFiles}
          groups={longFileGroups}
          more={moreLongFiles}
          onSelect={selectRow}
          preview={answerCard}
        />
      ) : null}
    </>
  );
}
