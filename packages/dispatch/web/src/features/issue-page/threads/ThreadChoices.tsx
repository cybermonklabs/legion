import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useRef, useState } from "react";
import { flushSync } from "react-dom";

import { issueCollaboratorsQuery } from "../../../api/queries";
import type { Actor, IssueDetails } from "../../../api/types";
import { badged } from "../../../components/bar-look";
import { ControlRow, type PhoneRowParts } from "../../../components/ControlRow";
import type { DisplayMenuSection } from "../../../components/DisplayMenu";
import { PlusIcon } from "../../../components/design-controls";
import type { FilterChip } from "../../../components/filter-chips";
import { MultiSelect } from "../../../components/MultiSelect";
import type { SegmentedPart } from "../../../components/SegmentedControl";
import { useNestedPanels } from "../../../components/useNestedPanels";
import { PhoneSearchOpen, PhoneShape, phoneControl } from "../../inbox/phone-controls";
import { useAgentText } from "../../refs/AgentName";
import {
  THREAD_CHOICES,
  THREAD_KINDS,
  THREAD_SORT_ORDERS,
  THREAD_SORTS,
  THREAD_STATES,
  type ThreadChoice,
  type ThreadFilters,
  type ThreadsRoute,
} from "../../refs/page-routes";
import { EVENT_FRESH } from "../../refs/reference-target";
import { THREAD_ORDER_LABELS, THREAD_ORDERS, useThreadOrder } from "../../threads/thread-order";
import { authorText } from "../page-structure";
import { ANSWER_LINES, EMPTY_STATE_LINES, THREADS_WORDS } from "../page-words";
import { FailedReadLine } from "../slots/failed-read-line";
import { filterCount, type ListView, personActor } from "./thread-address";
import { THREADS_CONTROL } from "./thread-controls";

/** The choice that is on when Threads opens on an address that names none (content CH-2): All,
 *  since Waiting on me would read a thread for each of its rows no page of All holds, which
 *  opening Threads sends none of (plan check 14). */
export const FIRST_CHOICE: ThreadChoice = "all";

/** What a control of the bar changes of the list's view; the rest of the address stays. */
export type ListChange = Partial<Pick<ThreadsRoute, "choice" | "filters" | "order" | "q" | "sort">>;

/** The word of a kind of Filter's Kind field, for a value the address holds. */
function kindWord(value: string): string | undefined {
  const kind = THREAD_KINDS.find((one) => one === value);
  return kind === undefined ? undefined : THREADS_WORDS.kind_filters[kind];
}

/** The word of a state of Filter's State field, for a value the address holds. */
function stateWord(value: string): string | undefined {
  const state = THREAD_STATES.find((one) => one === value);
  return state === undefined ? undefined : THREADS_WORDS.state_filters[state];
}

/** Each field of Filter, the inner list it opens. */
type FilterField = "kind" | "state" | "with";

/** View's rows at Threads' control height, 28 px, and 36 px below 768 px or with a coarse pointer
 *  (dispatch://INFRA-6935/comment/bb282216-45bb-4c58-b1d8-686f5b5452a6; content U8), in place of
 *  the 44 px rows `DisplayMenu` draws by default. The fine pointer's 28 px holds from 768 px
 *  alone, so a phone with a mouse keeps 36 px. */
const VIEW_ROW_HEIGHT = "min-h-9 md:pointer-fine:min-h-7";

/**
 * The list's control bar (dispatch://INFRA-6935, content SF-1, CH-1 to CH-10, NEW-1, PH-2):
 * `main`'s shared `ControlRow`, filled as the Inbox fills its own (`features/inbox/Inbox.tsx`),
 * with the bar's three ways to fit its own width turned on (`ControlRowFit`, content O22). Its
 * groups are the bar's, in its one order: the search box ("Search threads"); the switch of the
 * four choices ("Thread list"), Waiting on me with its count; Filter with its count, Clear filters
 * beside it, and the chips of the fields that narrow, behind "+N more" where they do not fit; then
 * View and New thread, the bar's one filled main action.
 *
 * Every control writes the list's view through `onChange`, which rebuilds the whole address from
 * the route, so no control drops another's parameter. A chip is one per field, in the shared form
 * of a table column's chip ("Kind: Question, Decision"), and its press takes its field off. With
 * holds one person or agent: a pick replaces the one before it (content SF-7).
 *
 * Where the bar's narrow line does not fit its width, the bar draws Threads' one phone bar
 * (`ThreadsPhoneBar`) and the switch, Filter and View in the panel "Thread options" opens.
 */
export function ThreadsBar({
  choice,
  onChange,
  issue,
  onNewThread,
  people,
  reader,
  view,
  waitingCount,
}: {
  /** The choice that is on. */
  readonly choice: ThreadChoice;
  /** The issue's route and claim holders precede its other agents in With. */
  readonly issue: IssueDetails;
  readonly onChange: (next: ListChange) => void;
  /** Opens New thread (content NEW-1, R10). */
  readonly onNewThread: () => void;
  /** Each author of the records the list holds, whom With offers after the issue's agents. */
  readonly people: readonly Actor[];
  /** The reader's login, which With offers first. */
  readonly reader: string | undefined;
  readonly view: ListView;
  /** Waiting on me's count (content CH-3), undefined while its read has not answered or failed. */
  readonly waitingCount: number | undefined;
}): ReactNode {
  const text = useAgentText();
  const [threadOrder, setThreadOrder] = useThreadOrder();
  const [filterOpen, setFilterOpen] = useState(false);
  const [viewOpen, setViewOpen] = useState(false);
  const fieldPanel = useNestedPanels<FilterField>(filterOpen);
  // Collaborators merges event authors with the issue's Legion registry, but does not inspect
  // the issue's route (`issue_collaborators.go:issueCollaboratorsOf`). The current issue read
  // already resolves route_holder, so no extra request is needed to include that session.
  const [agentsWanted, setAgentsWanted] = useState(false);
  const collaborators = useQuery({
    ...issueCollaboratorsQuery(issue.key),
    ...EVENT_FRESH,
    enabled: agentsWanted,
  });
  const agentsFailed =
    agentsWanted &&
    (collaborators.isError || collaborators.data?.legion_registry === "unavailable");
  const loadingAgents = agentsWanted && collaborators.isPending;
  const known = new Map(people.map((person) => [person.id, person]));
  for (const agent of collaborators.data?.agents ?? []) {
    if (agent.title !== null || !known.has(agent.session_id)) {
      known.set(agent.session_id, {
        id: agent.session_id,
        kind: "session",
        origin: { session_title: agent.title ?? undefined },
      });
    }
  }
  // With's order (SF-7): the reader, the route holder, the claim holder, the issue's other agents,
  // then authors of the rows read. Session ids deduplicate the groups, not their displayed names.
  const offered = new Map<string, Actor>();
  if (reader !== undefined) offered.set(reader, { id: reader, kind: "user" });
  if (issue.route_holder !== null && !offered.has(issue.route_holder)) {
    offered.set(
      issue.route_holder,
      known.get(issue.route_holder) ?? { id: issue.route_holder, kind: "session" }
    );
  }
  const claimant = issue.claim?.actor;
  if (claimant?.kind === "session" && !offered.has(claimant.id)) {
    offered.set(claimant.id, known.get(claimant.id) ?? claimant);
  }
  for (const agent of collaborators.data?.agents ?? []) {
    const actor = known.get(agent.session_id);
    if (actor !== undefined && !offered.has(actor.id)) offered.set(actor.id, actor);
  }
  for (const person of people) {
    if (!offered.has(person.id)) offered.set(person.id, person);
  }
  // A phone's list whose address holds a search opens with the box open (content PH-2).
  const [searching, setSearching] = useState(view.q !== "");
  const searchBox = useRef<HTMLInputElement>(null);

  const filters = (next: ThreadFilters) =>
    onChange({
      filters: {
        kind: next.kind ?? view.kind,
        state: next.state ?? view.state,
        with: next.with ?? (view.with === undefined ? [] : [view.with]),
      },
    });
  const nameOf = (value: string) => text.author(offered.get(value) ?? personActor(value));
  const withOptions = [
    ...offered.keys(),
    ...(view.with === undefined || offered.has(view.with) ? [] : [view.with]),
  ];

  const chips: FilterChip[] = [];
  if (view.kind.length > 0) {
    chips.push({
      key: "column:kind",
      label: `${THREADS_WORDS.fields.kind}: ${view.kind.map((one) => THREADS_WORDS.kind_filters[one]).join(", ")}`,
      remove: () => filters({ kind: [] }),
    });
  }
  if (view.state.length > 0) {
    chips.push({
      key: "column:state",
      label: `${THREADS_WORDS.fields.state}: ${[
        ...view.state.map((one) => THREADS_WORDS.state_filters[one]),
        THREADS_WORDS.asks_only,
      ].join(", ")}`,
      remove: () => filters({ state: [] }),
    });
  }
  if (view.with !== undefined) {
    chips.push({
      key: "column:with",
      label: `${THREADS_WORDS.fields.with}: ${nameOf(view.with)}`,
      remove: () => filters({ with: [] }),
    });
  }
  const narrowing = filterCount(view);

  const waiting: SegmentedPart = {
    count: waitingCount,
    label: THREADS_WORDS.choices.waiting,
    short: THREADS_WORDS.waiting_short,
    value: "waiting",
  };
  const parts: readonly [SegmentedPart, SegmentedPart, ...SegmentedPart[]] = [
    waiting,
    { label: THREADS_WORDS.choices.mine, value: "mine" },
    { label: THREADS_WORDS.choices.all, value: "all" },
    { label: THREADS_WORDS.choices.agents, value: "agents" },
  ];
  const sections: readonly DisplayMenuSection[] = [
    {
      id: "sort",
      label: THREADS_WORDS.sort_by,
      onChange: (next) => {
        const sort = THREAD_SORTS.find((one) => one === next);
        if (sort !== undefined) onChange({ sort });
      },
      options: THREAD_SORTS.map((one) => ({ label: THREADS_WORDS.sorts[one], value: one })),
      value: view.sort,
    },
    {
      id: "sort-order",
      label: THREADS_WORDS.sort_order,
      onChange: (next) => {
        const order = THREAD_SORT_ORDERS.find((one) => one === next);
        if (order !== undefined) onChange({ order });
      },
      options: THREAD_SORT_ORDERS.map((one) => ({
        label: THREADS_WORDS.sort_orders[one],
        value: one,
      })),
      value: view.order,
    },
    {
      id: "thread-order",
      label: THREADS_WORDS.thread_order,
      onChange: (next) => {
        const order = THREAD_ORDERS.find((one) => one === next);
        if (order !== undefined) setThreadOrder(order);
      },
      options: THREAD_ORDERS.map((one) => ({ label: THREAD_ORDER_LABELS[one], value: one })),
      value: threadOrder,
    },
  ];

  // Filter's three fields, each the shared multi-select, one list open at a time. Built here and
  // handed to the trigger as the render prop it takes, so a shut panel costs nothing.
  const fields = (): ReactNode => (
    <div className="flex w-full shrink-0 flex-col items-start gap-2 [&>[data-field-choices]]:w-full">
      <MultiSelect
        {...fieldPanel("kind")}
        emptyMessage={EMPTY_STATE_LINES.threads_no_kind}
        label={THREADS_WORDS.fields.kind}
        onChange={(next) => filters({ kind: THREAD_KINDS.filter((one) => next.includes(one)) })}
        optionLabel={kindWord}
        options={THREAD_KINDS}
        placement="inline"
        searchLabel={THREADS_WORDS.field_search.kind}
        selected={view.kind}
        size="page"
      />
      <MultiSelect
        {...fieldPanel("state")}
        emptyMessage={EMPTY_STATE_LINES.threads_no_state}
        label={THREADS_WORDS.fields.state}
        onChange={(next) => filters({ state: THREAD_STATES.filter((one) => next.includes(one)) })}
        optionLabel={stateWord}
        options={THREAD_STATES}
        placement="inline"
        searchLabel={THREADS_WORDS.field_search.state}
        selected={view.state}
        size="page"
      />
      <MultiSelect
        {...fieldPanel("with")}
        open={fieldPanel("with").open && !agentsFailed}
        onOpenChange={(open) => {
          if (open) setAgentsWanted(true);
          fieldPanel("with").onOpenChange(open);
        }}
        emptyMessage={
          loadingAgents ? THREADS_WORDS.loading_people : EMPTY_STATE_LINES.threads_no_person
        }
        label={THREADS_WORDS.fields.with}
        // One pick: the value the reader ticks now takes the place of the one before it.
        onChange={(next) => {
          const picked = next.find((one) => one !== view.with);
          filters({ with: picked === undefined ? [] : [picked] });
        }}
        optionLabel={nameOf}
        options={loadingAgents ? [] : withOptions}
        placement="inline"
        searchLabel={THREADS_WORDS.field_search.with}
        selected={view.with === undefined ? [] : [view.with]}
        size="page"
      />
      {agentsFailed ? (
        <FailedReadLine
          controlClassName={THREADS_CONTROL}
          failure={collaborators.errorUpdateCount}
          inlineAction
          message={ANSWER_LINES.threads_people_unreadable}
          onRetry={() => void collaborators.refetch()}
          retrying={collaborators.isFetching}
        />
      ) : null}
    </div>
  );

  return (
    <ControlRow
      chips={chips}
      clear={narrowing === 0 ? undefined : () => filters({ kind: [], state: [], with: [] })}
      display={{
        align: "right",
        label: THREADS_WORDS.view,
        onOpenChange: setViewOpen,
        open: viewOpen,
        optionClassName: VIEW_ROW_HEIGHT,
        sections,
      }}
      fit={{ narrow: true, phone: true, wholeMore: true }}
      // New thread's mark is the 16 px icon of the design language, not `main`'s text glyph,
      // which draws at 16 px, off the design's type sizes (content U8).
      main={{ icon: <PlusIcon />, label: THREADS_WORDS.new_thread, onPress: onNewThread }}
      phone={{
        bar: (row) => (
          <ThreadsPhoneBar
            choice={choice}
            narrowing={narrowing}
            onCloseSearch={() => {
              onChange({ q: "" });
              setSearching(false);
            }}
            onOpenSearch={() => {
              flushSync(() => setSearching(true));
              searchBox.current?.focus();
            }}
            row={row}
            searching={searching}
            waitingCount={waitingCount}
          />
        ),
        label: THREADS_WORDS.options,
      }}
      search={{
        label: THREADS_WORDS.search,
        onChange: (q) => onChange({ q }),
        placeholder: THREADS_WORDS.search,
        ref: searchBox,
        value: view.q,
      }}
      switch={{
        label: THREADS_WORDS.choice_list,
        // A press writes the choice into the address, the one that is on as well, so an address
        // that named none names it once the reader has pressed it (content CH-5). The view
        // writes nothing where the address already says it (`ThreadsView`'s `change`).
        onChange: (next) => {
          const on = THREAD_CHOICES.find((one) => one === next);
          if (on !== undefined) onChange({ choice: on });
        },
        parts,
        value: choice,
      }}
      trigger={{
        children: fields,
        count: narrowing,
        label: THREADS_WORDS.filter,
        onOpenChange: setFilterOpen,
        open: filterOpen,
        stacked: true,
      }}
    />
  );
}
/**
 * Threads' one bar on a phone (content PH-2), the list's control bar's head wherever the bar's
 * narrow line does not fit its width (`ControlRow`'s `phone`), as the Inbox draws `PhoneInboxBar`.
 * In this order: the choice that is on, with Waiting on me's count while it is on, in the bar's
 * name place; "Search threads"; "Thread options", which opens the panel of the switch, Filter and
 * View, and carries the count of the fields that narrow as a badge; and New thread, the row's main
 * action, as its filled icon, last. "Search threads" opens the search box in the choice's place
 * with "Close search" after it, which empties the box, puts the choice back and gives the focus
 * back to "Search threads".
 */
function ThreadsPhoneBar({
  choice,
  narrowing,
  onCloseSearch,
  onOpenSearch,
  row,
  searching,
  waitingCount,
}: {
  readonly choice: ThreadChoice;
  /** How many of Filter's fields narrow the list. */
  readonly narrowing: number;
  readonly onCloseSearch: () => void;
  readonly onOpenSearch: () => void;
  /** What the bar hands its phone head: its search box, its main action and its panel's control. */
  readonly row: PhoneRowParts;
  readonly searching: boolean;
  readonly waitingCount: number | undefined;
}): ReactNode {
  const searchButton = useRef<HTMLButtonElement>(null);
  const counted = choice === "waiting" && waitingCount !== undefined && waitingCount > 0;
  return (
    <header className="flex h-11 min-w-0 items-center gap-1" data-threads-phone-bar="">
      {searching ? (
        <PhoneSearchOpen
          closeLabel={THREADS_WORDS.close_search}
          onCloseSearch={onCloseSearch}
          searchBox={row.search}
          searchButton={searchButton}
        />
      ) : (
        <>
          <span
            className="min-w-0 flex-1 truncate text-sm font-semibold"
            data-threads-phone-choice=""
          >
            {THREADS_WORDS.choices[choice]}
            {counted ? (
              <>
                {" "}
                <span className="tabular-nums" {...authorText}>
                  {waitingCount}
                </span>
              </>
            ) : null}
          </span>
          <button
            aria-label={THREADS_WORDS.search}
            className={phoneControl}
            onClick={onOpenSearch}
            ref={searchButton}
            type="button"
          >
            <PhoneShape shape="search" />
          </button>
        </>
      )}
      <button
        {...row.options}
        aria-description={
          narrowing === 0
            ? undefined
            : `${narrowing} ${narrowing === 1 ? THREADS_WORDS.active_filters.one : THREADS_WORDS.active_filters.many}`
        }
        aria-label={THREADS_WORDS.options}
        className={row.main == null ? `-mr-2.5 ${phoneControl}` : phoneControl}
        type="button"
      >
        {badged(<PhoneShape shape="options" />, narrowing)}
      </button>
      {row.main == null ? null : <span className="-mr-2.5 flex shrink-0">{row.main}</span>}
    </header>
  );
}
