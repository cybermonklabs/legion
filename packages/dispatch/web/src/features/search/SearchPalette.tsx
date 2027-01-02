import type { Project, SearchOperator } from "@legion/contracts";
import {
  SEARCH_BROADENED_NOTICE,
  SEARCH_DEGRADED_INDEXES_BUILDING,
  SEARCH_DEGRADED_MEANING_PARTIAL,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
  searchWordsLeftOutNotice,
} from "@legion/contracts/dispatch-api-constants";
import type { SearchResult } from "@legion/contracts/dispatch-api-v2";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
<<<<<<< HEAD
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
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import { Badge, Field, Input, Kbd, Listbox, ListboxGroup, ListboxRow } from "@legion/design/ui";
=======
import { Button, Field, Input, Kbd, Listbox, ListboxGroup, ListboxRow } from "@legion/design/ui";
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import { type UseQueryResult, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Fragment,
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
<<<<<<< HEAD
import { signedInLogin } from "../../api/query-client";
import { ControlRow, type FilterTriggerProps } from "../../components/list/ControlRow";
import { StatusBadge } from "../../components/list/status";
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import { ControlRow, type FilterTriggerProps } from "../../components/list/ControlRow";
import { StatusBadge } from "../../components/list/status";
=======
import type { FilterTriggerProps } from "../../components/list/ControlRow";
import { StatusBadge, StatusGlyph } from "../../components/list/status";
import { statusTone } from "../../components/list/status-glyph";
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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
  selectedCardBg,
  selectedCardBorder,
  textMutedOnSelectedCard,
  textPrimaryOnSurface,
  textSecondaryOnSurfaceMuted,
} from "../../theme/classes";
import {
  borderDefault,
<<<<<<< HEAD
  surfaceBg,
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
  card,
=======
  borderTransparent,
  card,
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
  surfaceMutedBg,
  textMutedOnSurface,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { NO_MODEL_WORDS } from "../going/answer-status";
<<<<<<< HEAD
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import { issueStatuses, statusText } from "../project/board-model";
=======
import { HISTORY_PATH } from "../going/history/history-route";
import { askInPanel, keepAtSide } from "../going/panel/panel-store";
import { StepWords } from "../going/plan-card/DoRow";
import { NewReply } from "../going/plan-card/NewReply";
import { Spinner } from "../going/plan-card/plan-parts";
import { QueuedWords } from "../going/plan-card/QueuedWords";
import { RunHead } from "../going/plan-card/RunHead";
import { loadRunView, useRunView } from "../going/plan-card/run-view-store";
import { ASK_OPTION_ID, DO_OPTION_ID, usePlanBar } from "../going/plan-card/usePlanBar";
import { issueStatuses, statusText } from "../project/board-model";
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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
<<<<<<< HEAD
import { useAnswerCardPreview } from "./AnswerCardPreference";
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import type { KeymapAction } from "../shell/keymap";
import { useCloseOnNavigation, useDialog } from "../shell/useDialog";
import { signedInLogin } from "../writes/write-store";
import { useAnswerCardPreview } from "./AnswerCardPreference";
=======
import { DIALOG_SCOPE, type KeymapAction, MOD_KEY_LABEL, useKeymap } from "../shell/keymap";
import { OPEN_NEW_TAB_ACTION, openInNewTab } from "../shell/new-tab";
import {
  PHONE_VIEWPORT_QUERY,
  useCloseOnNavigation,
  useDialog,
  useMediaQuery,
} from "../shell/useDialog";
import { signedInLogin } from "../writes/write-store";
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
import { AskHitStatus } from "./AskHitStatus";
import { BarBox, BoxFoot } from "./BarBox";
import { CONTINUE_OPTION_ID, useContinueRow } from "./continue-row";
import { NEW_ISSUE_GROUP_ID, NEW_ISSUE_OPTION_ID, useNewIssueOffer } from "./NewIssueOffer";
import { barNoteClassName, type Offer, type OfferRow } from "./offer";
import { reportOpenedHit } from "./opened-hits";
import type { Opening } from "./opening";
import { type RecentItem, readRecents } from "./recents";
import { SearchOperators } from "./SearchOperators";
import {
  type SearchBarFilters,
  type SearchFilterName,
  searchFilterChips,
  searchRequest,
} from "./search-filters";
import {
  exactHits,
  groupResults,
  kindLabel,
  optionId,
  searchOperators,
  searchResultProse,
  snippetCut,
} from "./search-model";
import { useBarScope } from "./useBarScope";
import { type FirstLine, useFirstLine } from "./useFirstLine";
import { useTieredSearch } from "./useTieredSearch";

const GoingCard = lazy(() => import("./GoingCard"));

const emptyResults: SearchResult[] = [];
const emptyProjects: Project[] = [];
const ACTIONS_GROUP_ID = "search-group-actions";
const MORE_ACTIONS_GROUP_ID = "search-group-more-actions";
const PROJECTS_GROUP_ID = "search-group-projects";
const CONTINUE_GROUP_ID = "search-group-continue";
const RECENT_GROUP_ID = "search-group-recent";
<<<<<<< HEAD
const RECENTS_SHOWN = 5;
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
=======
const RESULTS_ID = "search-results";
const ALL_HITS_ID = "search-option-all-hits";
function boxPlaceholder(asks: boolean, changes: boolean): string {
  if (asks) return "Search or ask…";
  return changes ? "Search or say what to change…" : "Search…";
}
const NEXT_STEP_ID = "search-next-step";
const SECOND_ROW_NAMES: Readonly<Record<string, string>> = {
  [ASK_OPTION_ID]: "Ask",
  [NEW_ISSUE_OPTION_ID]: "New issue",
};
const ISSUE_KEY_LEAD = new RegExp(`^(${issueKeyPattern}) (.+)$`, "u");
const BAND = `flex min-w-0 items-center border-y px-3 py-1 text-xs font-semibold first:border-t-0 ${borderDefault} ${surfaceMutedBg} ${textSecondaryOnSurfaceMuted}`;
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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

interface AllHitsRow {
  id: string;
  kind: "all-hits";
}

type PaletteRow = ActionRow | AllHitsRow | OfferRow | ProjectRow | RecentRow | ResultRow;

type PageRow = ProjectRow | RecentRow | ResultRow;

type Press = "plain" | typeof OPEN_NEW_TAB_ACTION | "none";

function pressOf(event: {
  readonly altKey: boolean;
  readonly ctrlKey: boolean;
  readonly metaKey: boolean;
  readonly shiftKey: boolean;
}): Press {
  if (!event.ctrlKey && !event.metaKey) return "plain";
  return event.altKey || event.shiftKey || (event.ctrlKey && event.metaKey)
    ? "none"
    : OPEN_NEW_TAB_ACTION;
}

function isPageRow(row: PaletteRow): row is PageRow {
  return row.kind === "project" || row.kind === "recent" || row.kind === "result";
}

function rowPath(row: PageRow): string {
  if (row.kind === "project")
    return buildProjectPath({ kind: "project", project: row.project.key });
  return row.kind === "recent" ? row.item.path : row.result.href;
}

const STEP_DOING: Readonly<Record<string, string>> = {
  [ASK_OPTION_ID]: "Ask",
  [CONTINUE_OPTION_ID]: "Continue",
  [DO_OPTION_ID]: "Plan",
  [NEW_ISSUE_OPTION_ID]: "File",
};

function doingOf(row: PaletteRow): string {
  if (row.kind === "action") return "Run";
  if (row.kind === "all-hits") return "Show all";
  if (row.kind === "offer") return STEP_DOING[row.id] ?? "Open";
  return "Open";
}

function answersQuestions(capability: object | undefined): boolean {
  return capability !== undefined && "can_answer" in capability && capability.can_answer === true;
}

function answersRefused(capability: object | undefined): boolean {
  return capability !== undefined && "can_answer" in capability && capability.can_answer === false;
}

const OPTION_SPACING = {
  head: "pt-2 pb-1 pointer-fine:min-h-0",
  line: "flex flex-col justify-center pt-0 pb-1 pointer-fine:min-h-0 touch-floor:pb-0",
  row: "py-2 pointer-fine:min-h-9",
} as const;

function PaletteOption({
  active,
  children,
  id,
  layout = "",
  marked = true,
  onSelect,
  reference,
  spacing = OPTION_SPACING.row,
}: {
  active: boolean;
  children: ReactNode;
  id: string;
  layout?: string;
  marked?: boolean;
  onSelect: (press: Press) => void;
  reference?: DispatchReferenceRoute;
  spacing?: string;
}): ReactNode {
  return (
    <ReferenceHostIs host="control">
      <ListboxRow
        active={active}
        className={`cursor-pointer px-3 touch-floor:min-h-11! ${spacing} ${layout} ${active && marked ? selectedCardBg : ""}`}
        id={id}
        onClick={(event) => onSelect(pressOf(event))}
        onKeyDown={(event) => {
          if (event.key === "Enter" || event.key === " ") {
            event.preventDefault();
            onSelect(pressOf(event));
          }
        }}
        {...(reference === undefined ? undefined : referenceTriggerProps(reference))}
      >
        {children}
        {active && marked ? (
          <div
            aria-hidden="true"
            className={`pointer-events-none absolute inset-0 border ${selectedCardBorder}`}
          />
        ) : null}
      </ListboxRow>
    </ReferenceHostIs>
  );
}

interface HitHead {
  readonly id: string;
  readonly key: string | undefined;
  readonly name: string | undefined;
  readonly status: string | undefined;
}

function plainWords(text: string): string {
  return text
    .replace(/[…*_`\\]/gu, "")
    .replace(/\s+/gu, " ")
    .trim()
    .toLowerCase();
}

function HitHeadLine({ head, muted }: { head: HitHead; muted: boolean }): ReactNode {
  return (
    <div
      aria-hidden="true"
      aria-label={`${head.key}: ${head.name}`}
      className="flex min-w-0 items-center gap-2 text-sm"
      data-status={head.status}
      id={`search-group-${head.id}`}
      role="presentation"
    >
      {head.status === undefined ? (
        <span className={textMutedOnSurface}>
          <RefKindIcon kind="document" />
        </span>
      ) : (
        <span className={`inline-flex shrink-0 ${statusTone(head.status)}`}>
          <StatusGlyph decorative status={head.status} testId={false} />
        </span>
      )}
      <span
        className={`shrink-0 text-xs font-semibold ${muted ? textMutedOnSelectedCard : textSecondaryOnSurface}`}
      >
        {head.key}
      </span>
      <span
        className={`min-w-0 flex-1 truncate ${muted ? textMutedOnSelectedCard : textPrimaryOnSurface}`}
      >
        {head.name}
      </span>
      {head.status === undefined ? null : (
        <span className="shrink-0 text-xs">
          <StatusBadge status={head.status} />
        </span>
      )}
    </div>
  );
}

function HitOption({
  active,
  head,
  muted,
  onSelect,
  result,
}: {
  active: boolean;
  head: HitHead | undefined;
  muted: boolean;
  onSelect: (press: Press) => void;
  result: SearchResult;
}): ReactNode {
  const prose = searchResultProse(result);
  const deleted = postDeletion(result);
  const cut = snippetCut(result.snippet_tree);
  const said = plainWords(prose.markdown);
  const repeats =
    head !== undefined &&
    deleted === null &&
    result.ask === undefined &&
    result.artifact === undefined &&
    (said === "" || plainWords(head.name ?? "").includes(said));

  return (
    <PaletteOption
      active={active}
      id={optionId(result)}
      onSelect={onSelect}
      reference={nodeRouteFromHref(result.href)}
      spacing={head === undefined ? OPTION_SPACING.line : OPTION_SPACING.head}
    >
      {head === undefined ? null : <HitHeadLine head={head} muted={muted} />}
      <div
        className={
          repeats
            ? "sr-only"
            : `flex min-w-0 items-baseline gap-2 pl-6 text-xs ${head === undefined ? "" : "mt-1"} ${
                muted ? textMutedOnSelectedCard : textSecondaryOnSurface
              }`
        }
      >
        <span className="shrink-0 font-medium">{kindLabel(result.kind)}</span>
        {result.artifact === undefined ? null : (
          <span className="max-w-40 shrink-0 truncate">{result.artifact.name}</span>
        )}
        <EditedMark at={result.edited_at} className="shrink-0" deleted={deleted} />
        {deleted === null ? (
          <MarkdownPreview
            className={`min-w-0 flex-1 text-xs ${muted ? textMutedOnSelectedCard : textSecondaryOnSurface}`}
            highlightClassName={`rounded px-0.5 ${searchHitBg} ${searchHitText}`}
            lead={cut.start ? "…" : undefined}
            lines={1}
            linkLook="text"
            markdown={prose.markdown}
            source={prose.source}
            surface="search-result"
            taskComments={prose.taskComments}
            trail={cut.end ? "…" : undefined}
            tree={result.snippet_tree}
            wholeText
          />
        ) : (
          <DeletedBody className="block min-w-0 flex-1 text-xs" deleted={deleted} />
        )}
      </div>
      {result.ask === undefined ? null : (
        <div className="pl-6">
          <AskHitStatus ask={result.ask} linkLook="text" muted={muted} source={prose.source} />
        </div>
      )}
    </PaletteOption>
  );
}

function CommandLabel({ label }: { label: string }): ReactNode {
  const keyed = ISSUE_KEY_LEAD.exec(label);
  if (keyed === null) {
    return <span className={`min-w-0 truncate text-sm ${textPrimaryOnSurface}`}>{label}</span>;
  }
  return (
    <span className={`flex min-w-0 items-baseline gap-2 text-sm ${textPrimaryOnSurface}`}>
      <span className={`shrink-0 text-xs font-semibold ${textSecondaryOnSurface}`}>{keyed[1]}</span>
      <span className="min-w-0 truncate">{keyed[2]}</span>
    </span>
  );
}

function CommandOption({
  active,
  busy = false,
  children,
  id,
  label,
  onSelect,
  step,
}: {
  active: boolean;
  busy?: boolean;
  children: ReactNode;
  id: string;
  label: string;
  onSelect: (press: Press) => void;
  step: OfferRow["step"];
}): ReactNode {
  return (
    <PaletteOption
      active={active}
      id={id}
      layout="flex items-center justify-between gap-4"
      onSelect={onSelect}
    >
      {step === undefined ? (
        <>
          <BusyLabel busy={busy} label={label} />
          {children}
        </>
      ) : (
        <span className="flex min-w-0 flex-1 items-center gap-2">
          <StepWords active={active} verb={step.verb} words={step.words} />
        </span>
      )}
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

function BusyLabel({ busy, label }: { busy: boolean; label: string }): ReactNode {
  if (!busy) return <CommandLabel label={label} />;
  return (
    <span aria-busy="true" className="flex min-w-0 flex-1 items-center gap-2">
      <Spinner />
      <CommandLabel label={label} />
    </span>
  );
}

interface CommandSection {
  bare?: boolean;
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
    bare: row?.step !== undefined,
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
  onSelect: (row: PaletteRow, press: Press) => void;
  section: CommandSection;
}): ReactNode {
  if (section.options.length === 0) {
    return null;
  }
  const options = section.options.map(({ label, row }) => (
    <CommandOption
      active={row.id === activeId}
      busy={row.kind === "offer" && row.busy === true}
      id={row.id}
      key={row.id}
      label={label}
      onSelect={(press) => onSelect(row, press)}
      step={row.kind === "offer" ? row.step : undefined}
    >
      <CommandHint row={row} />
    </CommandOption>
  ));
  if (section.bare === true) {
    return (
      <fieldset aria-label={section.label} className="min-w-0">
        {options}
      </fieldset>
    );
  }
  return (
    <>
      <div aria-hidden="true" className={BAND} id={section.id} role="presentation">
        {section.label}
      </div>
      <ListboxGroup aria-labelledby={section.id}>{options}</ListboxGroup>
    </>
  );
}

interface KeyHint {
  readonly keys: readonly string[];
  readonly words: string;
}

function Hints({ hints }: { readonly hints: readonly KeyHint[] }): ReactNode {
  return hints.map((hint, at) => (
    <span className="inline-flex items-center gap-1" key={hint.words}>
      {at === 0 ? null : <span aria-hidden="true">·</span>}
      {hint.keys.map((key) => (
        <Kbd key={key}>{key}</Kbd>
      ))}
      {hint.words}
    </span>
  ));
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
  operators,
  projects,
}: {
  filters: SearchBarFilters;
  onFilters: (filters: SearchBarFilters) => void;
  operators: readonly SearchOperator[];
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
        <SearchOperators inUse={operators} />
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
      className="flex flex-col [--search-field-height:--spacing(16)] in-data-dialog-foot:scroll-pt-(--search-field-height)"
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
<<<<<<< HEAD
  const [markedIn, setMarkedIn] = useState("");
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
  const [active, setActive] = useState<{ readonly hits: string; readonly id: string | null }>({
    hits: "",
    id: null,
  });
  const inputRef = useRef<HTMLInputElement>(null);
=======
  const [active, setActive] = useState<{
    readonly hits: string;
    readonly id: string | null;
    readonly picked: boolean;
  }>({ hits: "", id: null, picked: false });
  const [kept, setKept] = useState<{ readonly line: FirstLine; readonly words: string }>();
  const inputRef = useRef<HTMLTextAreaElement>(null);
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
  const listRef = useRef<HTMLDivElement>(null);
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [filters, setFilters] = useState<SearchBarFilters>({});
  const scope = useBarScope(openedAt);
  const whoAmI = useQuery(whoAmIQuery());
  const [recents] = useState(() => readRecents(whoAmI.data?.login).slice(0, RECENTS_SHOWN));
  const { actions } = openedAt;
<<<<<<< HEAD
  const takeCaret = useTakeCaret(early, inputRef);
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: inputRef, onClose, open: true });
  useTakeCaret(early, inputRef);
=======
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: inputRef, onClose, open: true });
  const runView = useRunView();
  useEffect(() => {
    void loadRunView().catch(() => undefined);
  }, []);
  const phone = useMediaQuery(PHONE_VIEWPORT_QUERY);
  const [allHits, setAllHits] = useState(false);
  const compact = phone && !allHits;
  useKeymap(DIALOG_SCOPE, [
    {
      effect: "moves nothing",
      id: "search-keep-at-side",
      inEditable: true,
      keys: "$mod+Shift+k",
      label: "Keep the conversation at the side",
      run: () => {
        keepAtTheSide();
      },
    },
  ]);
  useTakeCaret(early, inputRef);
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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
  const results = search.data?.items ?? emptyResults;
  const broadened = search.data?.query?.broadened === true;
  const wordsLeftOut = search.data?.query?.words_left_out ?? 0;
  const operators = broadened ? [] : searchOperators(search.data?.query?.operators);
  const narrowing = useSearchNarrowing({ filters, onFilters: setFilters, operators, projects });
  const degraded = search.data?.degraded;
  const lifted = exactHits(results, searchText);
  const groups = groupResults([...lifted, ...results.filter((result) => !lifted.includes(result))]);
  const typedKey = TYPED_ISSUE_KEY.test(searchText);
  const keyOrTitle = typedKey || lifted.length > 0;
  const login = whoAmI.data?.login;
  const capabilityRead = useQuery(goingCapabilityQuery());
  const capability = capabilityRead.data;
  const capabilityWaits = capabilityRead.isPending && capabilityRead.fetchStatus === "fetching";
  const keptEnter = useRef(false);
  const configured = capability?.answer.configured;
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
  const actionNamed = actionOptions.some((option) => option.leads);
  const canAnswer = answersQuestions(capability);
  const named = keyOrTitle || actionNamed;
  const canChange = capability?.can_change === true;
  const asks = canAnswer && canChange && configured === true && login !== undefined;
  const promptAsks =
    (capabilityRead.isPending || (canAnswer && canChange && configured === true)) &&
    (whoAmI.isPending || login !== undefined);
  const answered = useFirstLine({
    asks: canChange && login !== undefined && !named && searchText.trim() !== "",
    context: scope.context,
    paused: pausedAt !== undefined,
    words: searchText,
  });
  const showHits = queryEnabled && !waitingForQuery && search.data !== undefined;
  const newIssue = useNewIssueOffer({
    context: scope.context,
    login,
    offered: queryEnabled && !typedKey && canChange,
    onOpen: (key) => {
      navigate(buildIssuePath({ key, kind: "issue" }));
      onClose();
    },
    onFiled: onClose,
    onPlan: (id) => {
      if (login === undefined) return;
      keepAtSide({ draft: "", earlier: [], id, login, place: scope.place, typed: "" });
      onClose();
    },
    place: scope.place,
    project: scope.targets.project,
    words: searchText,
  });
  const drawnLine: FirstLine =
    answered?.line === "file" && newIssue === undefined ? "do" : (answered?.line ?? "search");
  const deciding = answered?.deciding === true;
  const line = !named && kept?.words === searchText ? kept.line : drawnLine;
  const fileLeads = line === "file" && newIssue !== undefined;
  const changeBar = usePlanBar({
    asks,
    canChange,
    inputRef,
    keyOrTitle: named,
    line,
    login,
    onReturn: setQuery,
    opens: "bar",
    place: scope.place,
    typed: query,
    words: searchText,
  });
  const fileOffered =
    newIssue?.row === undefined || newIssue.row.busy === true
      ? newIssue?.row
      : { ...newIssue.row, select: () => newIssue.file(changeBar.controls?.mode.sent) };
  const listed = changeBar.view === undefined;
  const listedBefore = useRef(listed);
  useLayoutEffect(() => {
    const was = listedBefore.current;
    listedBefore.current = listed;
    if (listed && !was) inputRef.current?.focus();
  }, [listed]);
  const hitsShown = showHits && results.length > 0;
  const stepsBelow = actionNamed || ((keyOrTitle || !changeBar.marked) && hitsShown);
  const lead: OfferRow | undefined = fileLeads
    ? fileOffered
    : stepsBelow
      ? undefined
      : changeBar.lead;
  const leadMarked = lead !== undefined && (fileLeads || changeBar.marked);
  const doRow = changeBar.lead?.line === "do" ? changeBar.lead : changeBar.foot;
  const askRow = changeBar.lead?.line === "ask" ? changeBar.lead : changeBar.askBelow;
  const fileBelow = answered?.fileSecond === true && !fileLeads ? fileOffered : undefined;
  const fileRow = fileLeads ? undefined : fileOffered;
  const secondRows: readonly OfferRow[] = (
    !leadMarked
      ? []
      : fileLeads
        ? [askRow, doRow]
        : lead === askRow
          ? [fileRow]
          : [askRow, fileBelow]
  ).filter((row): row is OfferRow => row !== undefined);
  const leadRows = lead === undefined ? [] : [lead];
  const footDoRows = [changeBar.lead, doRow].filter(
    (row, place, all): row is NonNullable<typeof row> =>
      row !== undefined && all.indexOf(row) === place && row !== lead && !secondRows.includes(row)
  );
  const answerAllowed =
    queryEnabled &&
    !keyOrTitle &&
    listed &&
    !fileLeads &&
    !deciding &&
    changeBar.lead?.line !== "do";
  const project = filters.project ?? "";
  const [cardInput] = useState(() => ({ current: { context: scope.context, words: searchText } }));
  cardInput.current.context = scope.context;
  cardInput.current.words = searchText;
  const stopAnswer = useRef<() => boolean>(undefined);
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
  const continueRow = useContinueRow(searchText === "" && listed, login);
  const recentRows: RecentRow[] =
    searchText === ""
      ? recents.map((item) => ({ id: `search-option-recent-${item.path}`, item, kind: "recent" }))
      : [];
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
          head:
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
                },
          rows: (compact ? ownerResults.slice(0, 1) : ownerResults).map(
            (result): ResultRow => ({
              id: optionId(result),
              kind: "result",
              rank: shown.offset + (placeOf.get(result) ?? -1) + 1,
              result,
              searchId: shown.search_id,
            })
          ),
        }));
  const firstHidden =
    shown === undefined || !compact
      ? undefined
      : groups.find((group) => group.results.length > 1)?.results[1];
  const allHitsRows: AllHitsRow[] =
    firstHidden === undefined ? [] : [{ id: ALL_HITS_ID, kind: "all-hits" }];
  const fileAfterHit =
    fileBelow !== undefined && !leadMarked && hitGroups.length > 0 ? [fileBelow] : [];
  const commandSections: readonly CommandSection[] = [
    {
      bare: true,
      id: CONTINUE_GROUP_ID,
      label: "Continue",
      options: continueRow === undefined ? [] : [{ label: continueRow.label, row: continueRow }],
    },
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
  const newIssueSection = offerSection(
    NEW_ISSUE_GROUP_ID,
    "New issue",
    fileLeads || fileAfterHit.length > 0 || secondRows.some((row) => row.id === NEW_ISSUE_OPTION_ID)
      ? undefined
      : newIssue === undefined
        ? undefined
        : { row: fileOffered, said: newIssue.said }
  );
  const moreActions: CommandSection = {
    id: MORE_ACTIONS_GROUP_ID,
    label: "More actions",
    options: actionOptions.filter((option) => !option.leads),
  };
  const footSections: readonly CommandSection[] = [moreActions, newIssueSection];
  const footRows =
    footSections.reduce((count, section) => count + section.options.length, 0) + footDoRows.length;
  const rows: PaletteRow[] = [
    ...leadRows,
    ...secondRows,
    ...commandSections.flatMap((section) => section.options.map((option) => option.row)),
    ...hitGroups.slice(0, 1).flatMap((group) => group.rows),
    ...fileAfterHit,
    ...hitGroups.slice(1).flatMap((group) => group.rows),
    ...allHitsRows,
    ...footSections.flatMap((section) => section.options.map((option) => option.row)),
    ...footDoRows,
  ];
  const listedQuery = showHits ? asked : "";
<<<<<<< HEAD
  const reranked = listedQuery !== "" && listedQuery === markedIn;
  const list = useListboxRows({
    marksFirst: !reranked && rows.length > footRows,
    onPick: () => {
      if (activeRow !== undefined) selectRow(activeRow);
    },
    rows: rows.map((row) => row.id),
  });
  const activeIndex = rows.findIndex((row) => row.id === list.active);
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
  const chosen = rows.findIndex((row) => row.id === active.id);
  const reranked = listedQuery !== "" && listedQuery === active.hits;
  const activeIndex = chosen === -1 && !reranked && rows.length > footRows ? 0 : chosen;
=======
  const chosen = rows.findIndex((row) => row.id === active.id);
  const reranked = listedQuery !== "" && listedQuery === active.hits;
  const exact =
    lifted[0] === undefined
      ? -1
      : rows.findIndex((row) => row.kind === "result" && row.result === lifted[0]);
  const searchOut = waitingForQuery || (queryEnabled && search.isFetching);
  const firstPick =
    exact !== -1
      ? exact
      : deciding && !leadMarked
        ? -1
        : lead === undefined || leadMarked
          ? 0
          : rows.length - footRows > 1
            ? 1
            : searchOut
              ? -1
              : 0;
  const leadFirst = leadMarked && exact === -1;
  const outranked =
    !active.picked &&
    chosen !== -1 &&
    chosen !== exact &&
    (exact !== -1 ||
      [...secondRows, ...fileAfterHit, ...footDoRows].some((row) => row.id === rows[chosen]?.id) ||
      (leadFirst && chosen !== 0) ||
      (rows[0]?.id === CONTINUE_OPTION_ID && chosen !== 0));
  const leadArrived = !active.picked && active.id === null && lead !== undefined && firstPick === 0;
  const activeIndex =
    (chosen === -1 && (!reranked || leadArrived)) || outranked
      ? rows.length > footRows
        ? firstPick
        : -1
      : chosen;
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
  const activeRow = rows[activeIndex];
  const shownId = activeRow?.id ?? null;
<<<<<<< HEAD
  const shownIn = !answerCard || shownId !== null || reranked ? listedQuery : "";
  if (shownIn !== markedIn) setMarkedIn(shownIn);
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
  const highlightedQuery = !answerCard || shownId !== null || reranked ? listedQuery : "";
  if (shownId !== active.id || highlightedQuery !== active.hits) {
    setActive({ hits: highlightedQuery, id: shownId });
  }
=======
  const nothingYet =
    activeRow === undefined &&
    (capabilityWaits || deciding || waitingForQuery || (queryEnabled && search.isPending));
  const highlightedQuery = shownId !== null || reranked ? listedQuery : "";
  if (shownId !== active.id || highlightedQuery !== active.hits) {
    setActive({
      hits: highlightedQuery,
      id: shownId,
      picked: active.picked && shownId === active.id,
    });
  }
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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

  const toPanel = (words: string) => {
    askInPanel({
      level: changeBar.controls?.level,
      line: "ask",
      mode: changeBar.controls?.mode.sent,
      place: scope.place,
      words,
    });
    onClose();
  };
  const keepAtTheSide = () => {
    const given = changeBar.handOff?.();
    if (given === undefined) return false;
    keepAtSide(given);
    onClose();
    return true;
  };
  const reportOpened = (row: PaletteRow) => {
    if (row.kind !== "result" || row.searchId === undefined) return;
    reportOpenedHit({
      id: row.result.id,
      kind: row.result.kind,
      login: signedInLogin(queryClient),
      rank: row.rank,
      searchId: row.searchId,
    });
  };
  const selectRow = (row: PaletteRow, press: Press = "plain") => {
    keptEnter.current = false;
    if (press === "none") return;
    if (press === OPEN_NEW_TAB_ACTION && isPageRow(row)) {
      reportOpened(row);
      openInNewTab(rowPath(row));
      inputRef.current?.focus();
      return;
    }
    if (row.kind === "offer") {
      if (row.id === NEW_ISSUE_OPTION_ID && press !== "plain") return;
      if (row.id === ASK_OPTION_ID) {
        toPanel(searchText);
        return;
      }
      row.select();
      return;
    }
    if (row.kind === "all-hits") {
      setAllHits(true);
      if (firstHidden !== undefined) {
        setActive({ hits: listedQuery, id: optionId(firstHidden), picked: true });
      }
      return;
    }
    if (row.kind === "action") {
      onAction(row.action.run);
    } else {
      reportOpened(row);
      navigate(rowPath(row));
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
  const firstMore = rows.length - footRows;
  const walkable = searchOut && activeIndex < firstMore ? firstMore : rows.length;
<<<<<<< HEAD
  const handleKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (list.keys(event, { within: walkable })) return;
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
  const handleKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    if (inputMethodKey(event)) {
      return;
    }
=======
  const handleKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (inputMethodKey(event)) {
      return;
    }
    if (event.key === "Escape" || event.key === "ArrowDown" || event.key === "ArrowUp") {
      keptEnter.current = false;
    }
    const press = event.key === "Enter" ? pressOf(event) : "plain";
    const opensRow = listed && press !== "plain";
    if (!opensRow && changeBar.onKeyDown(event)) {
      return;
    }
    if (
      event.key === "/" &&
      !event.altKey &&
      !event.ctrlKey &&
      !event.metaKey &&
      searchText === "" &&
      changeBar.box === undefined
    ) {
      event.preventDefault();
      narrowing.onOpenChange?.(true);
      return;
    }
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
    if (event.key === "Escape" && stopAnswer.current?.()) {
      event.preventDefault();
      event.stopPropagation();
      return;
    }
<<<<<<< HEAD
    if (scope.handleKey(event)) event.preventDefault();
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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
=======
    if (scope.handleKey(event)) {
      event.preventDefault();
      return;
    }
    const box = event.currentTarget;
    const lineAbove = box.value.slice(0, box.selectionStart).includes("\n");
    const lineBelow = box.value.slice(box.selectionEnd).includes("\n");
    if (
      ((event.key === "ArrowDown" && !lineBelow) || (event.key === "ArrowUp" && !lineAbove)) &&
      walkable > 0
    ) {
      event.preventDefault();
      const delta = event.key === "ArrowDown" ? 1 : -1;
      const next =
        activeIndex === -1
          ? delta === 1
            ? 0
            : walkable - 1
          : stepActive(activeIndex, delta, walkable);
      setActive({ hits: listedQuery, id: rows[next]?.id ?? null, picked: true });
      if (kept?.words !== searchText) setKept({ line, words: searchText });
    } else if (event.key === "Enter" && (press !== "plain" || !event.shiftKey)) {
      event.preventDefault();
      if (event.repeat) return;
      if (activeRow !== undefined) {
        selectRow(activeRow, press);
      } else if (
        press === "plain" &&
        nothingYet &&
        (capabilityWaits || deciding) &&
        searchText.length >= 2
      ) {
        keptEnter.current = true;
      }
    }
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
  };
  useEffect(() => {
    if (!keptEnter.current || nothingYet) return;
    keptEnter.current = false;
    if (activeRow !== undefined) selectRow(activeRow);
  });
  const stepOption = (row: OfferRow, marked: boolean) => (
    <PaletteOption
      active={activeRow?.id === row.id}
      id={row.id}
      layout="flex items-center gap-2"
      marked={marked}
      onSelect={(press) => selectRow(row, press)}
    >
      {row.step === undefined ? (
        <BusyLabel busy={row.busy === true} label={row.label} />
      ) : (
        <StepWords active={activeRow?.id === row.id} verb={row.step.verb} words={row.step.words} />
      )}
      {deciding && row.id === ASK_OPTION_ID ? (
        <span
          aria-hidden="true"
          className="size-1.5 shrink-0 animate-pulse rounded-full bg-current opacity-40"
          data-line-deciding=""
        />
      ) : null}
    </PaletteOption>
  );
  const leadActive = lead !== undefined && activeRow?.id === lead.id;
  const answerCardShown =
    answerAllowed &&
    !answersRefused(capability) &&
    configured === true &&
    login !== undefined &&
    pausedAt !== undefined;
  const answer = answerCardShown ? (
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
        onOpenInPanel={() => toPanel(searchText)}
        key={`${project}\0${login}\0${searchText}`}
        login={login}
        project={project}
        started={pausedAt}
        stopRef={stopAnswer}
        words={searchText}
      />
    </Suspense>
  ) : null;
  const restRows = rows.length - leadRows.length;
  const runOpen = changeBar.box !== undefined;
  const listShown = listed && (rows.length > 0 || answer !== null);
  const hitsHead = hitGroups.every((group) => group.head.status !== undefined)
    ? "Issues"
    : "Issues and documents";
  const boxBlock = (
    <div className={`shrink-0 p-3 ${runOpen ? `border-t ${borderDefault}` : ""}`}>
      <BarBox
        chips={
          runOpen
            ? []
            : narrowings.map(({ label, name }) => ({
                key: name,
                label,
                remove: () => setFilters({ ...filters, ...FILTER_REMOVALS[name] }),
              }))
        }
        combobox={{
          activeId: listed ? activeRow?.id : undefined,
          controls: leadActive ? NEXT_STEP_ID : RESULTS_ID,
          expanded: listed && rows.length > 0,
        }}
        filter={runOpen ? undefined : { ...narrowing, count: narrowings.length }}
        inputRef={inputRef}
        label={changeBar.box?.label ?? "Search"}
        onChange={
          changeBar.box?.onChange ??
          ((value) => {
            keptEnter.current = false;
            setQuery(value);
            setAllHits(false);
            setActive({ hits: "", id: null, picked: false });
          })
        }
        onKeyDown={handleKeyDown}
        onStop={changeBar.stop}
        placeholder={
          changeBar.box?.placeholder ?? boxPlaceholder(promptAsks, capability?.can_change === true)
        }
        scope={
          changeBar.place === undefined
            ? scope.chip
            : changeBar.place.scope === undefined
              ? undefined
              : { scope: changeBar.place.scope, widen: undefined }
        }
        value={changeBar.box?.value ?? query}
      />
      <BoxFoot controls={changeBar.controls} hint={changeBar.box?.hint} />
    </div>
  );
  return (
    <>
<<<<<<< HEAD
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
              controls: "search-results",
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
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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
=======
      {/* biome-ignore lint/plugin/literal-style: the backdrop stays under the palette's filter panel, which AnchoredPanel portals to the body at z-index 300, below every layer variable. */}
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop50}`} onClick={onClose} />
      {/* biome-ignore lint/plugin/literal-style: the palette stays under its own filter panel, which AnchoredPanel portals to the body at z-index 300, below every layer variable. */}
      <div className="pointer-events-none fixed inset-x-0 top-12 bottom-0 z-50 flex items-start justify-center xl:top-20 xl:bottom-4 xl:px-4">
        {/* biome-ignore lint/plugin/native-control: a base-ui Dialog would trap focus out of the filter panel that AnchoredPanel portals to the body, and close on a press in it. */}
        <div
          aria-label="Search"
          aria-modal="true"
          className={`pointer-events-auto flex h-full max-h-full w-full flex-col overflow-hidden rounded-b-lg border shadow-2xl md:max-w-180 md:rounded-lg ${runOpen ? "md:h-[80dvh]" : "md:h-auto"} ${card} ${borderDefault}`}
          ref={dialog.containerRef}
          role="dialog"
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
        >
<<<<<<< HEAD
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
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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
                  setQuery(value);
                  setActive({ hits: "", id: null });
                },
                onKeyDown: handleKeyDown,
                placeholder: "Search Dispatch",
                ref: inputRef,
                value: query,
              }}
              trigger={{ ...narrowing, count: narrowings.length }}
=======
          {changeBar.head === undefined || runView === undefined ? (
            <div
              className={`hidden shrink-0 items-center justify-end border-b px-3 py-2 touch-floor:flex ${borderDefault}`}
              data-bar-close=""
            >
              <Button onClick={onClose} variant="secondary-compact">
                Close
              </Button>
            </div>
          ) : (
            <RunHead
              onClose={onClose}
              onHistory={() => {
                onClose();
                void navigate(HISTORY_PATH);
              }}
              onNew={changeBar.fresh}
              onSide={changeBar.handOff === undefined ? undefined : keepAtTheSide}
              title={changeBar.head.title}
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
            />
<<<<<<< HEAD
          </div>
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
      {sendToAgent === undefined ? null : <SendToAgentSaid {...sendToAgent.said} />}
      {newIssue === undefined ? null : <NewIssueSaid {...newIssue.said} />}
      {tooShort ? (
        <p className={`shrink-0 px-3 py-3 text-sm ${textMutedOnSurface}`}>
          Type at least 2 characters
        </p>
      ) : tooLong ? (
        <p className={`shrink-0 px-3 py-3 text-sm ${textMutedOnSurface}`}>
          Search with a short phrase: {searchText.length} characters is over the {SEARCH_QUERY_MAX}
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
||||||| parent of cedfa063d7bf (part 4 page difference over 0ee9ea843752)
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
          {sendToAgent === undefined ? null : <SendToAgentSaid {...sendToAgent.said} />}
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
=======
          )}
          {runOpen ? null : boxBlock}
          {changeBar.view === undefined || runView === undefined ? null : (
            <div className="relative flex min-h-0 flex-1 flex-col">
              <runView.RunView {...changeBar.view} />
              <NewReply reply={changeBar.newReply} />
            </div>
          )}
          {changeBar.view === undefined ? null : <QueuedWords queued={changeBar.queued} />}
          {runOpen ? boxBlock : null}
          {changeBar.kept === undefined || runView === undefined ? null : (
            <runView.KeptRunLine {...changeBar.kept} />
          )}
          {answerAllowed && configured === false ? (
            <p className={barNoteClassName} data-testid="going-cannot-answer" role="status">
              {NO_MODEL_WORDS}
            </p>
          ) : null}
          {listShown ? (
            <div
              className={`max-h-[60vh] min-h-20 flex-1 overflow-y-auto border-t ${borderDefault}`}
              ref={listRef}
            >
              {lead === undefined ? (
                answer === null ? null : (
                  <div className="p-3" data-testid="going-answer-slot">
                    {answer}
                  </div>
                )
              ) : (
                <div
                  className={`border ${leadActive ? `${selectedCardBg} ${selectedCardBorder}` : borderTransparent}`}
                >
                  <Listbox
                    aria-label="Next step"
                    grouped
                    id={NEXT_STEP_ID}
                    onMouseDown={(event) => event.preventDefault()}
                  >
                    {stepOption(lead, false)}
                  </Listbox>
                  {answer === null ? null : (
                    <div className="px-3 pb-3" data-testid="going-answer-slot">
                      {answer}
                    </div>
                  )}
                </div>
              )}
              {restRows === 0 ? null : (
                <Listbox
                  aria-label="Search results"
                  grouped
                  id={RESULTS_ID}
                  onMouseDown={(event) => event.preventDefault()}
                >
                  {secondRows.map((row) => (
                    <fieldset
                      aria-label={SECOND_ROW_NAMES[row.id] ?? "Change"}
                      className="min-w-0"
                      key={row.id}
                    >
                      {stepOption(row, true)}
                    </fieldset>
                  ))}
                  {commandSections.map((section) => (
                    <CommandGroup
                      activeId={activeRow?.id}
                      key={section.id}
                      onSelect={selectRow}
                      section={section}
                    />
                  ))}
                  {hitGroups.length === 0 ? null : (
                    <div aria-hidden="true" className={BAND}>
                      {hitsHead}
                    </div>
                  )}
                  {hitGroups.map(({ head, rows: hitRows }, place) => {
                    const muted = head.status === "done";
                    return (
                      <Fragment key={head.id}>
                        <fieldset
                          aria-labelledby={`search-group-${head.id}`}
                          className={`min-w-0 pb-1 ${place === 0 ? "" : `border-t ${borderDefault}`}`}
                        >
                          {hitRows.map((row, place) => (
                            <HitOption
                              active={activeRow?.id === row.id}
                              head={place === 0 ? head : undefined}
                              key={row.id}
                              muted={muted}
                              onSelect={(press) => selectRow(row, press)}
                              result={row.result}
                            />
                          ))}
                        </fieldset>
                        {place === 0
                          ? fileAfterHit.map((row) => (
                              <fieldset
                                aria-label="New issue"
                                className={`min-w-0 border-t ${borderDefault}`}
                                key={row.id}
                              >
                                {stepOption(row, true)}
                              </fieldset>
                            ))
                          : null}
                      </Fragment>
                    );
                  })}
                  {allHitsRows.map((row) => (
                    <fieldset
                      aria-label="All hits"
                      className={`min-w-0 border-t ${borderDefault}`}
                      key={row.id}
                    >
                      <PaletteOption
                        active={activeRow?.id === row.id}
                        id={row.id}
                        layout="flex items-center"
                        onSelect={(press) => selectRow(row, press)}
                      >
                        <span className={`text-sm ${textPrimaryOnSurface}`}>
                          Show all {results.length} hits
                        </span>
                      </PaletteOption>
                    </fieldset>
                  ))}
                  {footSections.map((section) => (
                    <CommandGroup
                      activeId={activeRow?.id}
                      key={section.id}
                      onSelect={selectRow}
                      section={section}
                    />
                  ))}
                  {footDoRows.map((row) => (
                    <fieldset
                      aria-label={row.line === "ask" ? "Ask" : "Change"}
                      className={`min-w-0 border-t ${borderDefault}`}
                      key={row.id}
                    >
                      {stepOption(row, true)}
                    </fieldset>
                  ))}
                </Listbox>
              )}
            </div>
          ) : null}
          <div className={`shrink-0 border-t empty:hidden ${borderDefault}`}>
            {listed ? newIssue?.said : null}
            {listed &&
            searchText.length >= 2 &&
            capabilityRead.isError &&
            capability === undefined ? (
              <div className="shrink-0 p-3" data-testid="search-capability-failed">
                <QueryError
                  error={capabilityRead.error}
                  message="Could not check whether the bar can ask or change things, so it only searches."
                  onRetry={() => capabilityRead.refetch()}
                  retrying={capabilityRead.isFetching}
                />
              </div>
            ) : null}
            {!listed || searchText === "" ? null : tooShort ? (
              <p className={barNoteClassName}>Type at least 2 characters</p>
            ) : tooLong ? (
              <p className={barNoteClassName}>
                Search with a short phrase: {searchText.length} characters is over the{" "}
                {SEARCH_QUERY_MAX}-character limit
              </p>
            ) : waitingForQuery || search.isPending ? (
              <p className={barNoteClassName}>Searching…</p>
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
              <p className={barNoteClassName}>No results for &quot;{searchText}&quot;</p>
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
            {degraded && listed ? (
              <p
                className={`shrink-0 px-3 py-2 text-xs not-first:pt-0 ${textMutedOnSurface}`}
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
            {broadened && listed && !leadMarked ? (
              <p
                className={`shrink-0 px-3 py-2 text-xs not-first:pt-0 ${textMutedOnSurface}`}
                data-testid="search-broadened"
                role="status"
              >
                {SEARCH_BROADENED_NOTICE}
              </p>
            ) : null}
            {wordsLeftOut > 0 && listed ? (
              <p
                className={`shrink-0 px-3 py-2 text-xs not-first:pt-0 ${textMutedOnSurface}`}
                data-testid="search-words-left-out"
                role="status"
              >
                {searchWordsLeftOutNotice(wordsLeftOut)}
              </p>
            ) : null}
          </div>
          <div
            className={`hidden shrink-0 flex-wrap items-center gap-x-1 gap-y-1 border-t px-3 py-2 text-xs ${listed ? "pointer-fine:flex" : ""} ${borderDefault} ${textMutedOnSurface}`}
            data-testid="search-keyboard-hints"
          >
            <Hints
              hints={[
                ...(activeRow === undefined ||
                (activeRow.kind === "offer" && activeRow.busy === true)
                  ? []
                  : [{ keys: ["↵"], words: doingOf(activeRow) }]),
                ...(activeRow !== undefined && isPageRow(activeRow)
                  ? [{ keys: [MOD_KEY_LABEL, "↵"], words: "New tab" }]
                  : []),
                ...(walkable > 0 ? [{ keys: ["↑", "↓"], words: "Move" }] : []),
                ...(scope.narrows ? [{ keys: ["Tab"], words: "Block you are writing in" }] : []),
                ...(scope.widens && query === ""
                  ? [{ keys: ["Backspace"], words: "Whole project" }]
                  : []),
                { keys: ["Esc"], words: "Close" },
              ]}
            />
            <span className="ml-auto">
              <Button
                onClick={() => {
                  onClose();
                  void navigate(HISTORY_PATH);
                }}
                variant="secondary-compact"
              >
                History
              </Button>
            </span>
          </div>
>>>>>>> cedfa063d7bf (part 4 page difference over 0ee9ea843752)
        </div>
      ) : results.length === 0 ? (
        <p className={`shrink-0 px-3 py-3 text-sm [overflow-wrap:anywhere] ${textMutedOnSurface}`}>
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
              {degraded === SEARCH_DEGRADED_MEANING_TIMEOUT ? "timed out" : "is not running"}, so a
              hit that uses other words may be missing.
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
    </>
  );
}
