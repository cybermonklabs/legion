import {
  SEARCH_DEGRADED_INDEXES_BUILDING,
  SEARCH_DEGRADED_MEANING_TIMEOUT,
} from "@legion/contracts/dispatch-api-constants";
import { snippetSegments } from "@legion/contracts/dispatch-snippet";
import { SEARCH_QUERY_MAX } from "@legion/contracts/dispatch-tools-constants";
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
  useMemo,
  useRef,
  useState,
} from "react";
import { useNavigate } from "react-router-dom";

import { goingCapabilityQuery, projectsQuery, whoAmIQuery } from "../../api/queries";
import type { Project, SearchResult } from "../../api/types";
import { ControlRow, type FilterTriggerProps } from "../../components/ControlRow";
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
import type { CardTrial } from "./useGoingBar";
import { useTieredSearch } from "./useTieredSearch";

// Mount the answer reader only when the typing pause asks for a card.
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

/** A hit, with what the bar reports of it when it is opened (`reportOpenedHit`): the record id
 *  of the answer it was listed from, undefined for an answer of a build before the record, and
 *  its rank in that answer - its 1-based place in the answer's `results` plus the answer's
 *  `offset`, not its place on screen, which the groups by owner reorder. */
interface ResultRow {
  id: string;
  kind: "result";
  rank: number;
  result: SearchResult;
  searchId: string | undefined;
}

/** An item the person opened lately, which the bar lists back while its box is empty. */
interface RecentRow {
  id: string;
  item: RecentItem;
  kind: "recent";
}

/** One selectable line, whatever it came from: arrows, Enter and `aria-activedescendant` see
 *  only these. An offer's row (`OfferRow`) carries its own press, so the dialog never reaches
 *  back into the offer to run it. */
type PaletteRow = ActionRow | OfferRow | ProjectRow | RecentRow | ResultRow;

/** One row of the listbox, a hit or a command: the selected outline and fill, and a click, Enter
 *  or Space selecting it. `layout` arranges the row's own content. */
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
  /** A hit's target, which makes the row a `RefPreview` trigger. */
  reference?: DispatchReferenceRoute;
}): ReactNode {
  // A row is one button in all but its tag: a click or Enter anywhere in it opens what it
  // found, so nothing drawn inside it is a link of its own.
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
  result,
}: {
  active: boolean;
  muted: boolean;
  onSelect: () => void;
  result: SearchResult;
}): ReactNode {
  // The server reads the hit's snippet for display and marks the words that matched in the
  // tree it sends (`snippet_tree`): `ts_headline` returns a body whole when it fits its
  // 24-word window and cuts a longer one to that window around the match, and the server
  // balances that cut before it reads it, so nothing here parses or marks anything. The
  // sentinels the server leaves in `snippet` itself come out for the literal text a preview
  // falls back to where no tree reached it. The tree is a cut of the hit's text, which may have
  // dropped the task around a `<!-- -->` or the words after it, so it is drawn with a cut's scope:
  // the comments the server judged on the whole text to be the task form's
  // (`snippet_tree_task_comments`), and none where it names none (`EMPTY_CUT`).
  const source = snippetSegments(result.snippet)
    .map((segment) => segment.text)
    .join("");
  // The route table carries the kind as a plain string; a kind this build has no icon or label
  // for keeps its own word and draws no icon, rather than borrowing another kind's.
  const kind = searchResultKind(result.kind);
  // The hit's snippet is the record's own text, cut: the row names the record (`result.id`), the
  // kind it was indexed under, which is what a `#id` in it resolves against, and the issue it is
  // on, its owner. A kind that names no reference source - a project, an agent - answers none
  // (`textSourceKind`).
  const record = textSourceOf(
    textSourceKind(result.kind),
    result.id,
    result.owner.kind === "issue" ? result.owner.key : undefined
  );
  // A delete takes the post's windows with its body, so a deleted post is no hit once the
  // delete commits. The mark is the backstop for a hit of one all the same, whose snippet is
  // empty: the deleted line stands where the snippet would, as it does in the referenced-by
  // list.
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
        {/* A comment or a message its author edited says so, as its byline does. */}
        <EditedMark at={result.edited_at} className="shrink-0" deleted={deleted} />
      </div>
      {deleted === null ? (
        // The server spells a snippet to be read whole: one from its source's start keeps the
        // U+FEFF the source opens with, its byte order mark, and one cut from later that opens
        // with the character has a line feed in front of it (`pieceSpelled` in `pmdoc`), so the
        // snippet is read as a whole text, as the server reads its tree (`DisplaySnippetJSON`).
        <MarkdownPreview
          className={`mt-1 text-sm ${muted ? textMutedOnSelectedCard : textPrimaryOnSurface}`}
          highlightClassName={`rounded px-0.5 ${searchHitBg} ${searchHitText}`}
          lead={cut.start ? "…" : undefined}
          lines={2}
          linkLook="text"
          markdown={source}
          source={record}
          surface="search-result"
          taskComments={cutScope(result.snippet_tree_task_comments ?? [])}
          trail={cut.end ? "…" : undefined}
          tree={result.snippet_tree}
          wholeText
        />
      ) : (
        <DeletedBody className="mt-1 block text-sm" deleted={deleted} />
      )}
      {result.ask === undefined ? null : (
        <AskHitStatus ask={result.ask} muted={muted} source={record} />
      )}
    </PaletteOption>
  );
}

/** An action or project row: a label and an optional trailing hint. */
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

/** One labelled run of command rows: the Recent items the bar opens on, the Actions a query
 *  leads to, the More actions it matches further in, the Projects it names, the New issue it
 *  offers for words that matched nothing, or the send to this issue's own agent. */
interface CommandSection {
  id: string;
  label: string;
  options: readonly {
    hint: ReactNode;
    label: string;
    row: ActionRow | OfferRow | ProjectRow | RecentRow;
  }[];
}

/** The section one offer is listed in: its own row where it has one to press, and no row at
 *  all where it has none. The two offers are the same section built from the same parts, so
 *  they are built here once rather than written out twice. */
function offerSection(id: string, label: string, offer: Offer | undefined): CommandSection {
  const row = offer?.row;
  return {
    id,
    label,
    options: row === undefined ? [] : [{ hint: null, label: row.label, row }],
  };
}

/* The heading is `aria-hidden` for the same reason as an owner row: the group below takes its
   name from it, and a reader would otherwise hear it twice. The group is a `fieldset` named by the
   heading, as each hit owner's group is, so a reader hears where the list changes from what this
   page can do to what the query found. */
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

/** What a chip removed puts back, under the name `searchFilterChips` gives it. */
const FILTER_REMOVALS: Record<SearchFilterName, SearchBarFilters> = {
  author: { author: undefined },
  project: { project: undefined },
  status: { status: undefined },
  updatedSince: { updatedSince: undefined },
};

/** The two lists the panel opens inside itself, which `useNestedPanels` keeps one open at a time,
 *  as the Delivery page's facets are. */
type FilterListName = "project" | "status";

/** The Author box keeps its draft renders inside the filter panel. */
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

  // Escape in the box drops what was typed. The key is read in the window's capture phase, ahead
  // of the panel's own handler (`AnchoredPanel`), which stops it at the document before the box
  // could hear it, so the text is gone whichever of the blur and the shut that handler sets off
  // runs first. An Escape that ends an IME composition is the input method's (`inputMethodKey`),
  // and the panel stays open with the text in its box.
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
        // An Enter that ends or moves an input method's composition is the composition's
        // (`inputMethodKey`).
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

/**
 * The four narrowings the bar offers, as the props of the control bar's one trigger (`ControlRow`,
 * **Filter**) and the content of the panel it opens: a project, an issue status, an author and
 * the day since which the item was last written. Each is a control in the panel while it is unset
 * and a chip in the bar once the person has chosen, which the panel lists at its top too, and
 * pressing that chip drops that narrowing alone and brings its control back.
 *
 * The project and the status are each picked from the shared list's single-pick mode
 * (`MultiSelect`), a text box over the options that narrows them. Its `option` rows join neither
 * the rows this dialog's arrows walk nor the hits a reader is told there are: the list is
 * portalled to the body (`AnchoredPanel`), outside the dialog. A pick takes its control out of
 * the panel, and the panel hands the focus to the control now at its place (`PanelTrigger`).
 *
 * The author is typed rather than picked: an item's author is a person's login or a session id,
 * and no list holds both. What the person typed is taken, which narrows the search and empties
 * the box, when they press Enter, leave the box or shut the panel, so a half-typed login never
 * searches. Escape in the box is a cancel: it drops what was typed, narrows nothing and shuts the
 * panel, and the box is empty when the panel opens again.
 *
 * The Project list is drawn from the bar's one read of the projects, which can still be out or
 * have failed when the panel opens: it says which, as the Agents composer's Issue list does,
 * rather than call an unread list empty.
 */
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
  // The box's text as `takeAuthor` reads it, written with `author`: an Escape empties it before
  // the panel's own handler moves the focus off the box and shuts the panel, each of which takes
  // the author, all inside the one key and so before React has drawn the emptied box.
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
      // Shutting the panel is leaving the author box as much as moving off it is: a press
      // outside takes the box away with the panel, before it could lose focus on its own. An
      // Escape has emptied the box by then, so its shut takes nothing.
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
        {/* The date box carries its words on screen: a browser draws an empty one as its own
              date format and nothing else, so without them a reader cannot tell what the box
              narrows. */}
        {filters.updatedSince === undefined ? (
          <label className={`inline-flex items-center gap-2 text-sm ${textSecondaryOnSurface}`}>
            Updated since
            <input
              className={`min-h-11 rounded-lg border px-3 py-2 text-sm ${inputClasses(true)}`}
              onChange={(event) => {
                // A date the reader types is taken once its year is whole: an engine reports a
                // valid date from the year's first digit (Chromium reads `2` as the year 0002),
                // and taking that would narrow to a year the reader is still typing and draw
                // the box away from under their next keys. The box holds no `value` of its
                // own: React puts a controlled empty value back after every change it hands
                // here, so Chromium's date would be emptied at each digit before its year is
                // whole.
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
  open,
}: {
  onClose: () => void;
  open: boolean;
}): ReactNode {
  // A chosen row runs once the bar is gone and `useDialog`'s cleanup has put focus back on
  // whatever opened it: run inside the bar, with focus in its input, it would act on nothing,
  // and a row that moves focus would have its move undone by that cleanup a moment later.
  const pendingAction = useRef<(() => void) | null>(null);
  // On the commit that closes the bar React runs every passive-effect cleanup, the unmounted
  // bar's `useDialog` among them, before any passive-effect setup, so focus is back by the
  // time this effect runs the chosen row.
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
  // Mounted once per open, so each open starts on its first row with the rows, the chip and the
  // writing cursor of the page it opened over, and a closed bar holds no search of its own.
  return (
    <PaletteDialog
      onAction={(run) => {
        pendingAction.current = run;
      }}
      onClose={onClose}
    />
  );
}

function PaletteDialog({
  onAction,
  onClose,
}: {
  onAction: (run: () => void) => void;
  onClose: () => void;
}): ReactNode {
  const [query, setQuery] = useState("");
  // The highlight: the row the reader sees highlighted, held by its id, beside the query whose
  // hits were listed when it was last decided ("" while none were). The two are one state
  // because they are read together, to tell a fresh query's first hits - which take the head -
  // from the same query's hits re-ranked, which never move the highlight.
  const [active, setActive] = useState<{ readonly hits: string; readonly id: string | null }>({
    hits: "",
    id: null,
  });
  const inputRef = useRef<HTMLInputElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const [filters, setFilters] = useState<SearchBarFilters>({});
  // What the bar will act on, in the words the chip says it in: the line above the box, the
  // two keys that move it, and what each offer acts on at the level they have left it at.
  const scope = useBarScope(query);
  // The person's recent items, read from the browser on the render that opens the bar: the
  // keystroke that opens it makes no request, which is what lets the list paint at once. They
  // are one person's own, so they wait for the signed-in identity the shell already read.
  const whoAmI = useQuery(whoAmIQuery());
  const [recents] = useState(() => readRecents(whoAmI.data?.login));
  // The rows this open offers, decided on its first render, while focus is still on whatever
  // opened the bar, since `useDialog` moves it into the input in the commit that render makes.
  // Read any later and a `when()` that asks what is focused would answer "the bar", withdrawing
  // every row bound to the card, row or control the reader was actually on.
  const [actions] = useState(() => appKeymap.actions());
  const dialog = useDialog<HTMLDivElement>({ initialFocusRef: inputRef, onClose, open: true });
  // Every global key is masked while any dialog is open; the palette keeps `$mod+k` as its own
  // close, so pressing it twice still opens and closes.
  useKeymap(DIALOG_SCOPE, [
    {
      // The focus goes back to whatever opened the bar.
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
  // The server refuses a longer query; name the limit here instead of sending it.
  const tooLong = searchText.length > SEARCH_QUERY_MAX;
  const queryEnabled = !tooShort && !tooLong;

  // The chips narrow every leg of the search, so they belong to the request and to the key the
  // answer is kept under: a chip added or dropped is another search, not another reading of
  // this one. The page's project rides with them, under the parameter that narrows nothing,
  // and it is the chip's project at every level because every level sits in one project.
  const narrowed = searchRequest(filters, scope.targets.project);
  // What is on, in the words the person chose it in: one chip of the row for each narrowing,
  // and the control of that narrowing stays out of the panel while its chip is up.
  const narrowings = searchFilterChips(filters);
  // The one search the list reads, in two tiers the hook answers as one. Everything below -
  // the hits, the operators the query was read as, the degraded line and the message under the
  // list - reads this one answer, so the list, what it says about itself and the highlight all
  // speak of one search.
  const {
    asked,
    paused,
    search,
    waiting: waitingForQuery,
  } = useTieredSearch({ enabled: queryEnabled, request: narrowed, words: searchText });
  // The project chip's own list, which every open of the bar offers, and the rows a query that
  // names a project leads to.
  const projects = useQuery(projectsQuery());
  const narrowing = useSearchNarrowing({ filters, onFilters: setFilters, projects });
  const results = search.data?.results ?? emptyResults;
  // What search made of the words, read from its own answer rather than parsed a second time
  // here, and whether meaning search ran at all. A Dispatch that predates either field answers
  // neither, so the bar marks no operator and says nothing about meaning search.
  const operators = searchOperators(search.data?.query?.operators);
  const degraded = search.data?.degraded;
  const groups = groupResults(results);
  const keyOrTitle =
    /^[a-z][a-z0-9]{1,9}-[1-9][0-9]*$/iu.test(searchText) ||
    results.some((result) => searchResultTitle(result)?.toLowerCase() === needle);
  const configured = useQuery(goingCapabilityQuery()).data?.answer.configured;
  const answerAllowed = queryEnabled && !keyOrTitle;
  const login = whoAmI.data?.login;
  const project = filters.project ?? "";
  const cardInput = useRef({ context: scope.context, words: searchText });
  cardInput.current = { context: scope.context, words: searchText };
  const trial = useMemo<CardTrial | undefined>(
    () =>
      answerAllowed && paused && configured === true && login !== undefined
        ? { input: cardInput, login, project, words: searchText, started: performance.now() }
        : undefined,
    [answerAllowed, paused, configured, login, project, searchText]
  );
  const [stoppedBeforeDraw, setStoppedBeforeDraw] = useState<CardTrial>();
  const stopAnswer = () => {
    if (trial === undefined || trial.stopped) return false;
    if (trial.stop !== undefined) return trial.stop();
    trial.stopped = true;
    setStoppedBeforeDraw(trial);
    return true;
  };
  const focusSearch = () => inputRef.current?.focus();
  // An action whose label the query starts (every action, while the query is empty) is the one
  // the reader is typing, and it heads the list. One that holds the query further in (`issue` in
  // `Close issue`, `status` in `Move card to the next status`) is a coincidence of words: it is
  // listed below the hits and never highlighted for the reader, so a search and Enter opens a
  // hit, and such an action runs only once the reader has arrowed to it.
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
  // Projects are rows of the one bar, found by typing: `g p` opens the bar as every other key
  // does, and the project a reader is after is one or two letters away. With an empty box they
  // are not listed at all - every project of a Dispatch would bury the recent items and the
  // actions a reader opened the bar for.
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
  // What the person opened lately, listed while the box is empty: with words in the box the
  // hits answer them, and a recent item among the hits would be the same item twice.
  const recentRows: RecentRow[] =
    searchText === ""
      ? recents.map((item) => ({ id: `search-option-recent-${item.path}`, item, kind: "recent" }))
      : [];
  // The hits answer the query in the box, so a query still in flight shows none: the message
  // below the list says which of "type more", "searching", "failed" and "nothing" it is. A
  // refresh that fails keeps the answer the query already has, and so do the hits. Each row
  // carries what opening it reports: the record id of the answer the list shows, of whichever
  // tier, and the hit's rank in that answer, read from its place in `results` rather than in
  // its group.
  const showHits = queryEnabled && !waitingForQuery && search.data !== undefined;
  const shown = showHits ? search.data : undefined;
  // Each hit's place in `results`, its first where it is there twice, as `indexOf` finds it, read
  // once here rather than searched for again for every row.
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
  // Words the search answered and matched nothing with: the bar offers them as a new issue,
  // under the rows this page can do and the projects they name, and never above them - the
  // offer is the last thing left when nothing else answers.
  const newIssue = useNewIssueOffer({
    offered: showHits && results.length === 0,
    onOpen: (key) => {
      navigate(buildIssuePath({ key, kind: "issue" }));
      onClose();
    },
    project: scope.targets.project,
    words: searchText,
  });
  // The words in the box as a message to the agent on the issue the chip names, offered only
  // while a live session holds that issue's claim. It asks whatever the words are: the row is
  // what sends, and it sits among the foot rows below, so no Enter aimed at a hit sends
  // anything.
  const sendToAgent = useSendToAgentOffer({
    block: scope.targets.block,
    issue: scope.targets.issue,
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
  // The three sections at the foot of the list, which the highlight never starts on and the
  // arrows reach last: a More action is a coincidence of words, and each offer is a write, so
  // none of them runs on an Enter the reader meant for the row above. The two offers come
  // under the actions, because they are the rows that write.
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
  // The order the foot is listed and walked in, written once: the rows, the count the highlight
  // rule keeps off them, and the groups drawn below all read this one array.
  const footSections: readonly CommandSection[] = [
    moreActions,
    sendToAgentSection,
    newIssueSection,
  ];
  const footRows = footSections.reduce((count, section) => count + section.options.length, 0);
  // What the list shows, in the order it shows it: the arrows walk this same list.
  const rows: PaletteRow[] = [
    ...commandSections.flatMap((section) => section.options.map((option) => option.row)),
    ...hitGroups.flatMap((group) => group.rows),
    ...footSections.flatMap((section) => section.options.map((option) => option.row)),
  ];
  // The hits the highlight is decided against: the query they answer, "" while the list holds
  // none.
  const listedQuery = showHits ? asked : "";
  // The highlight is the row the reader sees highlighted, held by its id: hits arriving below
  // the actions, or an answer re-ranking them, leave it on that row. The first hits of a query
  // send it to the head, and the head it lands on is then adopted, so a row coming back does
  // not take the highlight back from it. The head is the first row unless that is one of the
  // foot rows - the two offers and the More actions, which come last: with only those listed,
  // nothing is highlighted, and Enter runs nothing until the reader arrows.
  // A row that leaves a list already answering this query takes the highlight with it and
  // leaves it on no row: that is the pause's fused order dropping a row the keystrokes' hits
  // held. Sending it to the head there would move the selection under the reader's hand, and
  // the next Enter would open a row they never chose - so nothing is highlighted, and Enter
  // does nothing, until they arrow.
  const chosen = rows.findIndex((row) => row.id === active.id);
  const reranked = listedQuery !== "" && listedQuery === active.hits;
  const activeIndex = chosen === -1 && !reranked && rows.length > footRows ? 0 : chosen;
  const activeRow = rows[activeIndex];
  const shownId = activeRow?.id ?? null;
  // An empty keyword answer hasn't chosen a row yet; let the first hit from the whole search
  // take the highlight. Once a row was highlighted, remember this query even if it drops out.
  const highlightedQuery = shownId !== null || reranked ? listedQuery : "";
  if (shownId !== active.id || highlightedQuery !== active.hits) {
    setActive({ hits: highlightedQuery, id: shownId });
  }
  // Focus stays in the input while the arrows move the highlight (`aria-activedescendant`), so
  // the list scrolls the highlighted row into its own view: an issue page offers more rows than
  // the list's height holds. It does again whenever the list's own height changes (the window
  // shrinks, or the message under it grows), since the row did not move but its view did.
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
      // The rows that write, each pressed through the row it carries rather than through the
      // offer behind it. The new issue is made with the bar still open, so the person reads
      // what was made and, with no session named, that nothing was started on it; that press
      // closes the bar itself, by opening the issue. Pressing the send is the approval, and
      // the approval is what sends: the bar stays open, so the person reads that it went and
      // to whom.
      row.select();
      return;
    }
    if (row.kind === "action") {
      onAction(row.action.run);
    } else {
      // A hit opened is reported before the bar navigates and closes, through the sender that
      // outlives the bar, so its one retry a second later is still sent once the bar is gone.
      // An answer that carried no record id has no search to report it under.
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
  // While the search the list shows is out - its first answer, or a refetch behind a cached one
  // - its hits can still arrive above the More actions, so an arrow aimed at the list now would
  // land on whatever row then sits there: until the search answers, the arrows walk only the
  // rows above the More actions, and with none they do nothing. A highlight the reader moved
  // into the More actions after an earlier answer keeps moving over the whole list. The pause's
  // search running behind a painted keyword list is not this case: it re-ranks rows already
  // listed, and the highlight is held by id, so no row moves out from under an arrow.
  // `isFetching`, not the message's `isPending`: with a stale cached answer `isPending` is false
  // while the refetch runs.
  const searchOut = waitingForQuery || (queryEnabled && search.isFetching);
  const firstMore = rows.length - footRows;
  const walkable = searchOut && activeIndex < firstMore ? firstMore : rows.length;
  const handleKeyDown = (event: KeyboardEvent<HTMLInputElement>) => {
    // A key that is part of an input method's composition, or the one that ends it
    // (`inputMethodKey`), is the composition's, and its default stays the browser's: it moves no
    // highlight, moves no chip (Tab, Backspace) and picks no row.
    if (inputMethodKey(event)) {
      return;
    }
    if (event.key === "Escape" && stopAnswer()) {
      event.preventDefault();
      event.stopPropagation();
      return;
    }
    if (scope.handleKey(event)) {
      // The browser's own move is what this cancels: the box is the dialog's first focusable,
      // so the dialog's Tab trap, which acts at either end, leaves this key alone.
      event.preventDefault();
    } else if ((event.key === "ArrowDown" || event.key === "ArrowUp") && walkable > 0) {
      event.preventDefault();
      const delta = event.key === "ArrowDown" ? 1 : -1;
      // From no highlight, Down takes the first row and Up the last.
      const next =
        activeIndex === -1
          ? delta === 1
            ? 0
            : walkable - 1
          : stepActive(activeIndex, delta, walkable);
      setActive({ hits: listedQuery, id: rows[next]?.id ?? null });
    } else if (event.key === "Enter" && activeRow !== undefined) {
      // Enter picks the highlighted row. An Enter that ends or moves an input method's
      // composition does not reach here: the guard above leaves it to the composition.
      event.preventDefault();
      selectRow(activeRow);
    }
  };

  return (
    <>
      <div aria-hidden="true" className={`fixed inset-0 z-40 ${backdrop50}`} onClick={onClose} />
      {/* The wrapper holds the palette's place: below the top bar, to the screen's foot (1rem
          short of it from `xl`). The dialog is a column no taller than that, in which only the
          list scrolls, and the list keeps one row's height, so a short window cuts the key hints
          and then the message rather than the row the reader is on. */}
      <div className="pointer-events-none fixed inset-x-0 top-12 bottom-0 z-50 flex items-start justify-center xl:top-20 xl:bottom-4 xl:px-4">
        <div
          aria-label="Search"
          aria-modal="true"
          className={`pointer-events-auto flex max-h-full w-full flex-col overflow-hidden rounded-b-lg border shadow-2xl xl:max-w-2xl xl:rounded-lg ${card} ${borderDefault}`}
          ref={dialog.containerRef}
          role="dialog"
        >
          {scope.header}
          {/* The search bar's control bar, in the dialog's own strip rather than a row added to
              it: the box the words are typed in, the panel the four narrowings are added from,
              and a chip for each narrowing that is on. The strip keeps the dialog's padding and
              its rule, so the bar itself is one line as tall as its controls. */}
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
                // The bar names the limit rather than cutting the words a reader typed, so its
                // box takes a query over it (the message below the list says so).
                maxLength: null,
                onChange: (value) => {
                  setQuery(value);
                  // A new query is a new list, so the highlight is undecided again and the first
                  // hits to answer it take the head.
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
          {/* What the words themselves can do, between the controls and the hits: the three
              operator forms. The line saying that meaning search did not run is NOT here: it
              arrives with an answer, so a narrowing that degraded the search would push every
              hit down the dialog, and a search's answer moves no hit. It is drawn with
              the other notes about the answer, under the hits. */}
          <div className={`shrink-0 border-b ${borderDefault}`}>
            <SearchOperators inUse={operators} />
          </div>
          {answerAllowed && configured === false ? (
            <p className={barNoteClassName} data-testid="going-cannot-answer" role="status">
              {NO_MODEL_WORDS}
            </p>
          ) : null}
          {trial === undefined ? null : (
            <Suspense
              fallback={
                <section aria-label="Answer" className="shrink-0 px-3 py-2">
                  <p className={barNoteClassName} role="status">
                    {stoppedBeforeDraw === trial ? "You stopped this answer." : "Answering…"}
                  </p>
                  {stoppedBeforeDraw === trial ? null : (
                    <button
                      onClick={() => {
                        stopAnswer();
                        focusSearch();
                      }}
                      type="button"
                    >
                      Stop
                    </button>
                  )}
                </section>
              }
            >
              <GoingCard
                focusSearch={focusSearch}
                key={`${trial.project}\0${trial.login}\0${trial.words}`}
                trial={trial}
              />
            </Suspense>
          )}
          {rows.length === 0 ? null : (
            // Its options are out of the tab order (the arrows in the search box move through
            // them), and Firefox makes a box that scrolls a Tab stop of its own, so the list is
            // named for when the focus lands on it.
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
                    {/* The group's own row: a label for the hits under it, on the recessed
                        surface so the hits read as the list and this reads as its heading.
                        Its status is the lifecycle label the rest of the product shows -
                        `Needs review`, never the raw value. */}
                    {/* `aria-hidden` because the group below takes its name from this row: a
                        reader would otherwise hear the owner twice, once as the row and once
                        as the group's label. `aria-labelledby` computes a name from a hidden
                        element, so the group keeps it. */}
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
                      {header.status === undefined ? null : (
                        <span
                          className={`rounded-full px-2 py-0.5 font-medium ${badgeLow.bg} ${badgeLow.text}`}
                        >
                          {statusText(header.status)}
                        </span>
                      )}
                    </div>
                    {/* The hits of one owner are a group named by the row above them, so a
                        reader who cannot see that row still hears which issue or document a
                        hit belongs to. The options stay direct children of the group and the
                        listbox's own arrow navigation is untouched. A `fieldset` carries the
                        group role implicitly; `min-w-0` overrides its UA `min-inline-size:
                        min-content`, which a long hit would otherwise widen the palette to. */}
                    <fieldset aria-labelledby={`search-group-${header.id}`} className="min-w-0">
                      {hitRows.map((row) => (
                        <ResultOption
                          active={activeRow?.id === row.id}
                          muted={muted}
                          key={row.id}
                          onSelect={() => selectRow(row)}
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
          {/* What the bar says about what it sent and what it made from these words, above the
              message that says the search found none: each is an answer to that search. */}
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
            // Projects are rows of this list too, so a query that found none has to say
            // whether that is because the list of them never arrived.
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
          {/* What the answer itself says, under the hits rather than over them: a search that
              ran on words alone, or one that read around a search index still being built after
              a deploy, arrives with the answer, and a notice between the controls and the first
              hit would move every hit each time an answer changed. */}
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
          {/* The palette is a keyboard surface and never said so: the keys that drive it sit
              at its foot, quieter than any hit above them - and only where there is a pointer
              that can hover, since a touch reader has none of these keys and the row would
              cost them 33px of hits. */}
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
