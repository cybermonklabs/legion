import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";

import { issueCollaboratorsQuery } from "../../api/queries";
import type { Actor, Agent, IssueCollaboratorAgent, IssueDetails } from "../../api/types";
import { MultiSelect } from "../../components/MultiSelect";
import { pageMutedText } from "../../theme/shell-classes";
import { AskAvatar } from "../ask-body/ask-agent";
import { useAgents } from "../conversation/useAgents";
import { type AgentText, useAgentText } from "../refs/AgentName";
import { registeredAgent } from "../refs/agent-registry";
import { EVENT_FRESH } from "../refs/reference-target";
import { recordedRoles, roleHolders } from "../refs/role-holders";
import { AgentNameText } from "../refs/SessionName";

/** The agent a single choice picked: the address a write to it names, a role it holds or its
 *  session, and the name its row showed at the time of the pick. */
export interface ChosenAgent {
  readonly name: string;
  readonly target: string;
}

/** What a row of the single choice says of its agent's state: running or unresponsive in the
 *  registry, or not running, as a role of the issue that no running session holds. */
type ChoiceState = "not-running" | "running" | "unresponsive";

/** The single choice's words, which its host gives in its own words file. */
export interface AgentChoiceWords {
  /** The trigger's words while no agent is chosen: "Choose an agent". */
  readonly choose: string;
  /** The failed registry read's line, with no retry of its own: the shell's poller reads the
   *  registry again by itself. */
  readonly failed: string;
  /** The visible label over the trigger, and the list's name: "Agent". */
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
  /** The issue whose own agents the list offers first. */
  readonly issue: Pick<IssueDetails, "claim" | "key" | "route_holder">;
  /** The visible label and the start of the trigger's name in place of `words.label`, as "Agent
   *  (optional)" in New thread's post mode, where the pick may stay empty. */
  readonly label?: string;
  readonly onChoose: (chosen: ChosenAgent) => void;
  /** The trigger's current name, including its last live name after the agent stops being listed.
   *  Presentation only: this never changes `chosen` or calls `onChoose` again. */
  readonly onDisplayNameChange?: (name: string | undefined) => void;
  /** The list stands open as the form mounts, with the caret in its filter. */
  readonly opened: boolean;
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

/** The row of the session `sessionId` under `title`, the title the registry or the issue's agents
 *  give it, which names the row and its avatar's session; `target` is the address a write to it
 *  names. */
function sessionChoice(
  sessionId: string,
  title: string,
  state: ChoiceState,
  target: string,
  text: Pick<AgentText, "sessionShown">
): Choice {
  return {
    actor: { id: sessionId, kind: "session", origin: { session_title: title } },
    name: text.sessionShown(sessionId, title),
    state,
    target,
  };
}

/** The list's line while it shows no option: the loading line until the rows are read, the
 *  filter's own line where its words match no name, no line beside the failed registry read's own,
 *  and else the line that no agent is listed. */
function emptyLine(
  words: AgentChoiceWords,
  loaded: boolean,
  searched: string,
  failed: boolean
): string {
  if (!loaded) return words.loading;
  if (searched !== "") return words.noMatch(searched);
  if (failed) return "";
  return words.none;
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
 * An own agent the registry does not list is a row all the same, not running: a role as above,
 * else its session, by the title the issue's agents or its claim record. So where the registry
 * lists no agent, or the Legion registry did not answer and the issue's agents carry no role
 * (`legion_registry: "unavailable"`), the issue still offers its own agents.
 */
function agentChoices(
  agents: readonly Agent[],
  collaborators: readonly IssueCollaboratorAgent[],
  holders: {
    readonly claim: string | undefined;
    readonly claimTitle: string | undefined;
    readonly route: string | undefined;
  },
  text: Pick<AgentText, "sessionShown">
): readonly Choice[] {
  const held = roleHolders(agents);
  const live = new Map<string, Choice>();
  for (const agent of agents) {
    if (live.has(agent.session_id)) continue;
    const role = (agent.roles ?? []).find((one) => held.get(one) === agent);
    live.set(
      agent.session_id,
      sessionChoice(
        agent.session_id,
        agent.title,
        agent.state === "unresponsive" ? "unresponsive" : "running",
        role === undefined ? `session:${agent.session_id}` : `role:${role}`,
        text
      )
    );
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
  const recorded = recordedRoles(collaborators);
  const roles = new Set<string>();
  // A role the issue's agents record: its live holder's row, else its newest session's, not
  // running, addressed by the role.
  const placeRoleOf = (token: string, agent: IssueCollaboratorAgent) => {
    if (roles.has(token)) return;
    roles.add(token);
    const holder = held.get(token);
    const shown = recorded.get(token) ?? agent;
    if (holder !== undefined) placeLive(holder.session_id);
    else if (live.has(shown.session_id)) placeLive(shown.session_id);
    else {
      const title = shown.title ?? "";
      place(
        shown.session_id,
        sessionChoice(shown.session_id, title, "not-running", `role:${token}`, text)
      );
    }
  };
  // An own session: live, else the role the issue's agents record of it, else its session, not
  // running, by the title recorded of it. A session no record names has no name to draw.
  const byId = new Map(collaborators.map((agent) => [agent.session_id, agent]));
  const placeOwn = (sessionId: string | undefined, fallbackTitle?: string) => {
    if (sessionId === undefined || placed.has(sessionId)) return;
    if (live.has(sessionId)) {
      placeLive(sessionId);
      return;
    }
    const agent = byId.get(sessionId);
    if (agent !== undefined && agent.legion !== null) {
      placeRoleOf(agent.legion.role_token, agent);
      return;
    }
    const title = agent === undefined ? fallbackTitle : (agent.title ?? fallbackTitle ?? "");
    if (title === undefined) return;
    place(sessionId, sessionChoice(sessionId, title, "not-running", `session:${sessionId}`, text));
  };
  placeOwn(holders.route);
  placeOwn(holders.claim, holders.claimTitle);
  for (const agent of collaborators) {
    if (agent.legion === null) placeOwn(agent.session_id);
    else placeRoleOf(agent.legion.role_token, agent);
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

/**
 * The single choice of an agent (dispatch://INFRA-6935, spec R4, content NEW-4 to NEW-15), as the
 * pinned layouts draw it: its label ("Agent"), then the shared `MultiSelect` in single mode at the
 * page's control height, with the options Threads turns on. Its trigger reads "Choose an agent",
 * else the chosen agent's avatar and name, and ends in its chevron. Its panel stands at the
 * trigger's width, at most 560 px, with its own scroll; it holds the filter, the shared
 * `SearchBox` (`formFilter`), and the options: the agent's avatar (the ask card's `AskAvatar`), its
 * name, its state at the right end, and on the chosen option its mark. The list stands open as the
 * form mounts where its host asks, with the caret in the filter.
 *
 * The keys stay in the filter: ArrowDown and ArrowUp walk the options, Enter chooses the one they
 * mark, and Tab closes the list and goes on to what follows the trigger. A press on an option
 * chooses it. A choice closes the list. The filter keeps an option whose name holds its words, in
 * any case.
 *
 * It reads the registry, kept fresh by the shell's poller while the form is mounted, and the
 * issue's agents, and draws its options once both have answered (`agentChoices`), in places the
 * reads that follow keep (`keptInPlace`). Until then the list says it loads, a filter that names no
 * agent gets its own line, and a failed registry read its line, with no Retry: the poller reads
 * it again by itself.
 */
function AgentChoiceList({ choice }: { readonly choice: AgentChoice }): ReactNode {
  const { chosen, issue, words } = choice;
  const live = useAgents(true, true);
  const collaborators = useQuery({ ...issueCollaboratorsQuery(issue.key), ...EVENT_FRESH });
  const text = useAgentText();
  const [open, setOpen] = useState(choice.opened);
  // The filter's words, which the list's line for no match says back.
  const [query, setQuery] = useState("");
  const settled = !live.isPending && !collaborators.isPending;
  const route = issue.route_holder ?? undefined;
  const claimed = issue.claim?.actor.kind === "session" ? issue.claim.actor : undefined;
  const claim = claimed?.id;
  const claimTitle = claimed?.origin?.session_title;
  const fresh = useMemo(
    () =>
      settled
        ? agentChoices(
            live.agents,
            collaborators.data?.agents ?? [],
            { claim, claimTitle, route },
            text
          )
        : undefined,
    [claim, claimTitle, collaborators.data, live.agents, route, settled, text]
  );
  // The options in their places, kept from the first read on (`keptInPlace`).
  const kept = useRef<{
    readonly from: readonly Choice[];
    readonly rows: ReadonlyMap<string, Choice>;
  } | null>(null);
  if (fresh !== undefined && kept.current?.from !== fresh) {
    kept.current = { from: fresh, rows: keptInPlace(kept.current?.rows ?? null, fresh) };
  }
  const rows = kept.current?.rows;
  const byTarget = new Map([...(rows?.values() ?? [])].map((row) => [row.target, row]));
  // Keep the selected label separate from the pick's stored name. A fresh collaborator can carry
  // an older title once the session leaves the registry; only a listed row replaces this snapshot.
  const display = useRef<{ readonly chosen: ChosenAgent; readonly name: string } | undefined>(
    undefined
  );
  if (chosen === undefined) {
    display.current = undefined;
  } else {
    const listed = fresh?.find(
      (row) => row.target === chosen.target && row.state !== "not-running"
    );
    const name =
      listed?.name ??
      (display.current?.chosen === chosen
        ? display.current.name
        : (byTarget.get(chosen.target)?.name ?? chosen.name));
    if (display.current?.chosen !== chosen || display.current.name !== name) {
      display.current = { chosen, name };
    }
  }
  const displayName = display.current?.name;
  useLayoutEffect(() => {
    choice.onDisplayNameChange?.(displayName);
  }, [choice.onDisplayNameChange, displayName]);
  const searched = query.trim();
  return (
    // The single choice's own mark, which the default form does not draw: a browser row tells
    // New thread's chooser from a `MultiSelect` drawn in its place by it (spec R4, c-picker).
    <div className="flex w-full max-w-[35rem] min-w-0 flex-col gap-1" data-agent-choice="">
      {/* The field's label in the layouts' look, 12 px and quiet, as the box's label under it. */}
      <span className={`text-xs font-medium ${pageMutedText}`}>{choice.label ?? words.label}</span>
      <MultiSelect
        emptyMessage={emptyLine(words, rows !== undefined, searched, live.isError)}
        error={live.isError ? words.failed : null}
        formFilter
        errorAtHead
        label={words.label}
        mode="single"
        onOpenChange={(next) => {
          setOpen(next);
          // The next open starts its own search (`MultiSelect`), with the character typed on the
          // closed trigger, if one opened it, which `onQueryChange` hands over before the open.
          if (!next) setQuery("");
        }}
        onPick={(target) => {
          const picked = byTarget.get(target);
          if (picked !== undefined) choice.onChoose({ name: picked.name, target: picked.target });
        }}
        onQueryChange={setQuery}
        open={open}
        optionAvatar={(target) => {
          const actor = byTarget.get(target)?.actor;
          return actor === undefined ? null : <AskAvatar actor={actor} text={text} tone="page" />;
        }}
        optionDetail={(target) => {
          const state = byTarget.get(target)?.state;
          return state === undefined ? undefined : words.states[state];
        }}
        optionLabel={(target) =>
          target === chosen?.target ? displayName : byTarget.get(target)?.name
        }
        options={[...byTarget.keys()]}
        panelHeight={{ desktop: 288, phone: 201 }}
        renderOptionLabel={(name) => <AgentNameText name={name} />}
        panelWidth={{ max: 560 }}
        searchLabel={words.search}
        size="page"
        triggerAriaLabel={choice.label}
        // The trigger's words start at its left, its chevron at its right end, as the layouts draw
        // the chooser (`new-open`, `new-chosen`): a button centres its words by default.
        triggerTextClassName="text-start"
        value={chosen?.target}
      >
        {chosen === undefined ? words.choose : undefined}
      </MultiSelect>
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
