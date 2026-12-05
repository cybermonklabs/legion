import { useQuery } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";

import { issueCollaboratorsQuery } from "../../api/queries";
import type { Actor, Agent, IssueCollaboratorAgent, IssueDetails } from "../../api/types";
import { pageControlPadding } from "../../components/control-names";
import { MultiSelect } from "../../components/MultiSelect";
import { SearchBox } from "../../components/SearchBox";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import {
  pageFailedText,
  pageHairBorder,
  pageMarkBg,
  pagePaperBg,
  pageRowHoverBg,
} from "../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../theme/shell-classes";
import { AskAvatar } from "../ask-body/ask-agent";
import { useAgents } from "../conversation/useAgents";
import { type AgentText, useAgentText } from "../refs/AgentName";
import { registeredAgent } from "../refs/agent-registry";
import { EVENT_FRESH } from "../refs/reference-target";
import { recordedRoles, roleHolders } from "../refs/role-holders";

/** The agent a single choice picked: the address a write to it names, a role it holds or its
 *  session, and the name its row shows. */
export interface ChosenAgent {
  readonly name: string;
  readonly target: string;
}

/** What a row of the single choice says of its agent's state: running or unresponsive in the
 *  registry, or not running, as a role of the issue that no running session holds. */
type ChoiceState = "not-running" | "running" | "unresponsive";

/** The single choice's words, which its host gives in its own words file. */
export interface AgentChoiceWords {
  /** The line under the list where the registry's read failed, with no retry of its own: the
   *  shell's poller reads the registry again by itself. */
  readonly failed: string;
  /** The list's visible label and name: "Agent". */
  readonly label: string;
  /** The list's line while the registry and the issue's agents are read. */
  readonly loading: string;
  /** The list's line where no agent is listed at all. */
  readonly none: string;
  /** The list's line where the filter matches the name of no agent, made from the words typed. */
  readonly noMatch: (words: string) => string;
  /** The name and the placeholder of the list's filter. */
  readonly search: string;
  /** Each row's detail, its agent's state. */
  readonly states: Readonly<Record<ChoiceState, string>>;
}

/** The single choice, which its host turns on (`AgentRecipientList`'s `choice`). */
export interface AgentChoice {
  /** The agent picked now, absent while the host holds none. */
  readonly chosen: ChosenAgent | undefined;
  /** The caret stands in the filter as the form mounts. */
  readonly focusOnMount: boolean;
  /** The issue whose own agents the list offers first. */
  readonly issue: Pick<IssueDetails, "claim" | "key" | "route_holder">;
  /** The list's label in place of `words.label`, as "Agent (optional)" in New thread's post mode,
   *  where the pick may stay empty. */
  readonly label?: string;
  readonly onChoose: (chosen: ChosenAgent) => void;
  readonly words: AgentChoiceWords;
}

/** One row of the single choice: one agent. */
interface Choice extends ChosenAgent {
  /** The session the row draws, or the newest one of a role no running session holds. */
  readonly actor: Actor;
  readonly state: ChoiceState;
}

/** The sort of rows by name, then by address, so two agents of one name keep one order. */
function byName(left: Choice, right: Choice): number {
  return (
    left.name.localeCompare(right.name) ||
    (left.target < right.target ? -1 : left.target > right.target ? 1 : 0)
  );
}

/** A session's actor, with the title the registry or the issue's agents give it. */
function sessionActor(sessionId: string, title: string): Actor {
  return { id: sessionId, kind: "session", origin: { session_title: title } };
}

/**
 * The rows of the single choice (dispatch://INFRA-6935, spec R4, content NEW-7 and NEW-8): one per
 * agent. A session the registry lists is one row, addressed by the first role it holds, so a write
 * reaches whoever holds that role, else by its session. A role the issue's agents record that no
 * running session holds is one row too, drawn by its newest session, unless that session runs and
 * is a row of its own.
 *
 * The issue's own agents come first: the route's holder, the claim's holder, then the issue's
 * agents in the order the server gives them (its Legion roles in workflow order, then the agents
 * who wrote in its threads). Every other agent follows by name. No `last_seen` decides a place.
 */
function agentChoices(
  agents: readonly Agent[],
  collaborators: readonly IssueCollaboratorAgent[],
  holders: { readonly claim: string | undefined; readonly route: string | undefined },
  text: Pick<AgentText, "sessionShown">
): readonly Choice[] {
  const held = roleHolders(agents);
  const live = new Map<string, Choice>();
  for (const agent of agents) {
    if (live.has(agent.session_id)) continue;
    const role = (agent.roles ?? []).find((one) => held.get(one) === agent);
    live.set(agent.session_id, {
      actor: sessionActor(agent.session_id, agent.title),
      name: text.sessionShown(agent.session_id, agent.title),
      state: agent.state === "unresponsive" ? "unresponsive" : "running",
      target: role === undefined ? `session:${agent.session_id}` : `role:${role}`,
    });
  }
  const first: Choice[] = [];
  const placed = new Set<string>();
  const place = (sessionId: string, choice: Choice | undefined) => {
    if (choice === undefined || placed.has(sessionId)) return;
    placed.add(sessionId);
    first.push(choice);
  };
  const placeLive = (sessionId: string | undefined) => {
    if (sessionId !== undefined) place(sessionId, live.get(sessionId));
  };
  placeLive(holders.route);
  placeLive(holders.claim);
  const recorded = recordedRoles(collaborators);
  const roles = new Set<string>();
  for (const agent of collaborators) {
    if (agent.legion === null) {
      placeLive(agent.session_id);
      continue;
    }
    const token = agent.legion.role_token;
    if (roles.has(token)) continue;
    roles.add(token);
    const holder = held.get(token);
    const shown = recorded.get(token) ?? agent;
    if (holder !== undefined) placeLive(holder.session_id);
    else if (live.has(shown.session_id)) placeLive(shown.session_id);
    else {
      const title = shown.title ?? "";
      place(shown.session_id, {
        actor: sessionActor(shown.session_id, title),
        name: text.sessionShown(shown.session_id, title),
        state: "not-running",
        target: `role:${token}`,
      });
    }
  }
  const rest = [...live.entries()]
    .filter(([sessionId]) => !placed.has(sessionId))
    .map(([, choice]) => choice)
    .sort(byName);
  return [...first, ...rest];
}

/**
 * The rows as they stand while the form is mounted, by the session each draws: every read after
 * the first keeps each row in its place with what that read says of it now, a row whose agent it
 * no longer lists as not running, and puts each agent it lists first after every row, so no row
 * moves while the reader picks (spec R4).
 */
function keptInPlace(
  kept: ReadonlyMap<string, Choice> | null,
  fresh: readonly Choice[]
): ReadonlyMap<string, Choice> {
  const now = new Map(fresh.map((choice) => [choice.actor.id, choice]));
  if (kept === null) return now;
  const next = new Map<string, Choice>();
  for (const [sessionId, choice] of kept) {
    next.set(sessionId, now.get(sessionId) ?? { ...choice, state: "not-running" });
  }
  for (const [sessionId, choice] of now) {
    if (!next.has(sessionId)) next.set(sessionId, choice);
  }
  return next;
}

/** A row of the list, at the page's control height, its words wrapping (`MultiSelect`'s rows at
 *  the page's size draw the same). */
const ROW = `flex w-full items-center gap-2 border-b text-left text-sm last:border-b-0 ${pageControlPadding} ${pageLineBorder} ${pageInkText}`;

/**
 * The single choice of an agent (dispatch://INFRA-6935, spec R4, content NEW-5 and NEW-7 to
 * NEW-15). Its groups, in their order: the label ("Agent"); the filter, the shared `SearchBox`,
 * which holds the caret as the form mounts where its host asks; the list the filter narrows, each
 * row the agent's avatar (the ask card's `AskAvatar`), its name, its state and, on the chosen row,
 * its mark; and, where the registry's read failed, the failed line under the list.
 *
 * The keys stay in the filter: ArrowDown and ArrowUp walk the rows, Enter chooses the one they
 * mark, and Tab leaves the filter for what follows the form, since no row is a tab stop. A press
 * on a row chooses it. The filter keeps a row whose name holds its words, in any case.
 *
 * It reads the registry, kept fresh by the shell's poller while the form is mounted, and the
 * issue's agents, and draws its rows once both have answered (`agentChoices`), in places the
 * reads that follow keep (`keptInPlace`). Until then the list says it loads, a filter that names no
 * agent gets its own line, and a failed registry read its line, with no Retry: the poller reads
 * it again by itself.
 */
function AgentChoiceList({ choice }: { readonly choice: AgentChoice }): ReactNode {
  const { chosen, issue, words } = choice;
  const live = useAgents(true, true);
  const collaborators = useQuery({ ...issueCollaboratorsQuery(issue.key), ...EVENT_FRESH });
  const text = useAgentText();
  const id = useId();
  const listId = `${id}-list`;
  const labelId = `${id}-label`;
  const rowId = (target: string) => `${id}-row-${encodeURIComponent(target)}`;
  const [query, setQuery] = useState("");
  // The row the arrows marked, undefined while they marked none.
  const [marked, setMarked] = useState<string>();
  const filter = useRef<HTMLInputElement>(null);
  const settled = !live.isPending && !collaborators.isPending;
  const route = issue.route_holder ?? undefined;
  const claim = issue.claim?.actor.kind === "session" ? issue.claim.actor.id : undefined;
  const fresh = useMemo(
    () =>
      settled
        ? agentChoices(live.agents, collaborators.data?.agents ?? [], { claim, route }, text)
        : undefined,
    [claim, collaborators.data, live.agents, route, settled, text]
  );
  // The rows in their places, kept from the first read on (`keptInPlace`).
  const kept = useRef<{
    readonly from: readonly Choice[];
    readonly rows: ReadonlyMap<string, Choice>;
  } | null>(null);
  if (fresh !== undefined && kept.current?.from !== fresh) {
    kept.current = { from: fresh, rows: keptInPlace(kept.current?.rows ?? null, fresh) };
  }
  const rows = kept.current === null ? [] : [...kept.current.rows.values()];
  const needle = query.trim().toLocaleLowerCase();
  const shown =
    needle === "" ? rows : rows.filter((row) => row.name.toLocaleLowerCase().includes(needle));
  const active =
    shown.find((row) => row.target === marked) ??
    (needle === "" ? shown.find((row) => row.target === chosen?.target) : undefined) ??
    shown[0];

  // The caret goes in as the form mounts, where its host asks, and only then.
  const focusOnMount = useRef(choice.focusOnMount);
  useEffect(() => {
    if (focusOnMount.current) filter.current?.focus();
  }, []);

  const mark = (row: Choice) => {
    setMarked(row.target);
    document.getElementById(rowId(row.target))?.scrollIntoView({ block: "nearest" });
  };
  const keys = (event: KeyboardEvent<HTMLInputElement>) => {
    // A key that ends or moves an input method's composition is the input method's.
    if (inputMethodKey(event) || shown.length === 0) return;
    const at = active === undefined ? -1 : shown.indexOf(active);
    if (event.key === "ArrowDown") {
      event.preventDefault();
      const next = shown[(at + 1) % shown.length];
      if (next !== undefined) mark(next);
    } else if (event.key === "ArrowUp") {
      event.preventDefault();
      const next = shown[(at - 1 + shown.length) % shown.length];
      if (next !== undefined) mark(next);
    } else if (event.key === "Enter" && active !== undefined) {
      event.preventDefault();
      choice.onChoose({ name: active.name, target: active.target });
    }
  };
  const empty =
    fresh === undefined && kept.current === null
      ? words.loading
      : shown.length > 0
        ? undefined
        : needle !== ""
          ? words.noMatch(query.trim())
          : live.isError
            ? undefined
            : words.none;

  return (
    <div className="flex w-full max-w-[35rem] min-w-0 flex-col gap-2">
      <span className={`text-sm font-medium ${pageInkText}`} id={labelId}>
        {choice.label ?? words.label}
      </span>
      <SearchBox
        className="w-full"
        combobox={{
          activeId: active === undefined ? undefined : rowId(active.target),
          controls: listId,
          expanded: true,
        }}
        label={words.search}
        maxLength={null}
        onChange={(value) => {
          setQuery(value);
          setMarked(undefined);
        }}
        onKeyDown={keys}
        placeholder={words.search}
        ref={filter}
        size="compact"
        value={query}
      />
      <div
        aria-labelledby={labelId}
        className={`max-h-72 min-w-0 overflow-y-auto rounded-lg border ${pageHairBorder} ${pagePaperBg}`}
        id={listId}
        role="listbox"
        // The list scrolls, and a browser makes a scrolling box a tab stop of its own where no
        // tab stop is in it: here no row is one, and one Tab goes from the filter to what
        // follows the form.
        tabIndex={-1}
      >
        {shown.map((row) => {
          const picked = row.target === chosen?.target;
          return (
            <button
              aria-label={`${row.name}, ${words.states[row.state]}`}
              aria-selected={picked}
              className={`${ROW} ${row === active ? pageMarkBg : pageRowHoverBg}`}
              // The address the row chooses, which the host's checks find the row by.
              data-agent-choice={row.target}
              id={rowId(row.target)}
              key={row.actor.id}
              onClick={() => choice.onChoose({ name: row.name, target: row.target })}
              // A press keeps the caret where it is, as `MultiSelect`'s rows do; the host moves
              // it on as the press chooses.
              onMouseDown={(event) => event.preventDefault()}
              role="option"
              tabIndex={-1}
              type="button"
            >
              <AskAvatar actor={row.actor} tone="page" />
              <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">{row.name}</span>
              <span className={`shrink-0 text-xs ${pageMutedText}`}>{words.states[row.state]}</span>
              <span aria-hidden="true" className="w-4 shrink-0 text-center">
                {picked ? "✓" : ""}
              </span>
            </button>
          );
        })}
        {empty === undefined ? null : (
          <p className={`px-3 py-2 text-sm ${pageQuietText}`}>{empty}</p>
        )}
      </div>
      {live.isError ? (
        <p className={`text-sm ${pageFailedText}`} role="alert">
          {words.failed}
        </p>
      ) : null}
    </div>
  );
}

interface RecipientsProps {
  readonly disabled?: boolean;
  readonly label: string;
  readonly onChange: (selected: string[]) => void;
  readonly selected: readonly string[];
  readonly triggerClassName?: string;
}

type AgentRecipientListProps =
  | (RecipientsProps & { readonly choice?: undefined })
  | {
      /** Turns on the single choice of one agent (`AgentChoice`). None by default: the list picks
       *  any number of sessions, as the Inbox's compose dialog draws it. */
      readonly choice: AgentChoice;
    };

/**
 * The one list of agents a page picks whom it writes to. By default it is the searchable list of
 * agent sessions to send to, drawn first by the Inbox's `ComposeDialog`, which picks any number.
 * With `choice` it is New thread's single choice of one agent (`AgentChoiceList`).
 */
export function AgentRecipientList(props: AgentRecipientListProps): ReactNode {
  if (props.choice !== undefined) return <AgentChoiceList choice={props.choice} />;
  return (
    <Recipients
      disabled={props.disabled}
      label={props.label}
      onChange={props.onChange}
      selected={props.selected}
      triggerClassName={props.triggerClassName}
    />
  );
}

/**
 * The searchable list of agent sessions to send to, drawn first by the Inbox's `ComposeDialog`.
 * It reads the live registry and keeps a picked session in the list under its last title if the
 * registry stops listing it, so the reader can still see and change that pick.
 */
function Recipients({
  disabled,
  label,
  onChange,
  selected,
  triggerClassName,
}: RecipientsProps): ReactNode {
  const { agents, isError, isPending, refetch } = useAgents(true, true);
  const text = useAgentText();
  const [open, setOpen] = useState(false);
  const seen = useRef<Map<string, string> | null>(null);
  seen.current ??= new Map();
  const titles = seen.current;
  for (const agent of agents) titles.set(agent.session_id, agent.title);

  const options = [
    ...agents.map((agent) => agent.session_id),
    ...selected.filter((sessionId) => registeredAgent(agents, sessionId) === undefined),
  ];

  return (
    <MultiSelect
      disabled={disabled}
      emptyMessage={
        isPending
          ? "Loading agents…"
          : agents.length === 0
            ? "No agent is connected."
            : "No agent matches that."
      }
      error={isError ? "Could not load agents." : null}
      label={label}
      onChange={onChange}
      onOpenChange={(next) => {
        setOpen(next);
        // The list reads the registry again as it opens, inside the shell poller's 15 s,
        // so a session started or ended since the last poll is listed as it is now.
        if (next) void refetch();
      }}
      open={open}
      optionLabel={(sessionId) => text.sessionText(sessionId, titles.get(sessionId))}
      options={options}
      searchLabel="Search agents"
      selected={selected}
      triggerClassName={triggerClassName}
    />
  );
}
