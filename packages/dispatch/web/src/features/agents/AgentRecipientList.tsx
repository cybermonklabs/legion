import { Listbox, ListboxOption, PaletteScope, useListbox } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useId, useMemo, useRef, useState } from "react";

import { issueCollaboratorsQuery } from "../../api/queries";
import { MultiSelect } from "../../components/MultiSelect";
import { SearchBox } from "../../components/SearchBox";
import { pageInkText, pageMutedText } from "../../theme/shell-classes";
import { plainDelivery } from "../conversation/delivery";
import { useCachedAgentText } from "../refs/AgentName";
import { registeredAgent, useAgentRows } from "../refs/agent-registry";
import { mentionOptions, stoppedRoleOptions } from "../refs/party-options";
import { DetailAndSeen } from "../refs/RefPickerList";
import { EVENT_FRESH } from "../refs/reference-queries";
import { type AgentChoices, type AgentParty, issueAgentsFirst, keptInPlace } from "./agent-choices";

interface AgentChoice {
  readonly chosen: string | undefined;
  readonly filterLabel: string;
  readonly issueKey: string;
  readonly label: string;
  readonly onChoose: (party: AgentParty) => void;
}

interface RecipientsProps {
  readonly disabled?: boolean;
  readonly label: string;
  readonly onChange: (selected: string[]) => void;
  readonly selected: readonly string[];
  readonly triggerRef?: RefObject<HTMLButtonElement | null> | undefined;
}

type AgentRecipientListProps =
  | (RecipientsProps & { readonly choice?: undefined })
  | { readonly choice: AgentChoice };

export function AgentRecipientList(props: AgentRecipientListProps): ReactNode {
  return props.choice === undefined ? (
    <Recipients {...props} />
  ) : (
    <AgentChoiceList choice={props.choice} />
  );
}

function Recipients({
  disabled,
  label,
  onChange,
  selected,
  triggerRef,
}: RecipientsProps): ReactNode {
  const { agents, isError, isPending, refetch } = useAgentRows();
  const text = useCachedAgentText();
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
        if (next) void refetch();
      }}
      open={open}
      optionLabel={(sessionId) => text.sessionText(sessionId, titles.get(sessionId))}
      options={options}
      searchLabel="Search agents"
      selected={selected}
      triggerRef={triggerRef}
      triggerSizing="fill"
    />
  );
}

function AgentChoiceList({ choice }: { readonly choice: AgentChoice }): ReactNode {
  const { chosen, onChoose } = choice;
  const text = useCachedAgentText();
  const live = useAgentRows();
  const collaborators = useQuery({ ...issueCollaboratorsQuery(choice.issueKey), ...EVENT_FRESH });
  const listId = useId();
  const settled = !live.isPending && !collaborators.isPending;
  const fresh = useMemo(() => {
    if (!settled) return undefined;
    const issueAgents = collaborators.data?.agents ?? [];
    const stopped = live.current ? stoppedRoleOptions(live.agents, issueAgents, text) : [];
    return issueAgentsFirst(
      [
        ...mentionOptions(live.agents, text).map((option) => ({
          delivery: plainDelivery([option.capabilities]),
          option,
        })),
        ...stopped.map((option) => ({ delivery: "aside" as const, option })),
      ],
      issueAgents
    );
  }, [collaborators.data, live.agents, live.current, settled, text]);
  const [placed, setPlaced] = useState<{
    readonly from: AgentChoices;
    readonly kept: AgentChoices;
  }>();
  if (fresh !== undefined && placed?.from !== fresh) {
    setPlaced({ from: fresh, kept: keptInPlace(placed?.kept ?? null, fresh) });
  }
  const parties = placed?.kept.parties;
  const choose = (target: string) => {
    const party = parties?.get(target);
    if (party !== undefined) onChoose(party);
  };
  const rowId = (target: string) => `${listId}-option-${encodeURIComponent(target)}`;
  const list = useListbox({
    labelOf: (target) => {
      const option = parties?.get(target)?.option;
      return option === undefined ? target : `${option.title}\n${option.detail}`;
    },
    normalize: (words) => words.toLocaleLowerCase(),
    onMark: (target) =>
      document.getElementById(rowId(target))?.scrollIntoView({ block: "nearest" }),
    onPick: choose,
    options: placed === undefined ? [] : [...placed.kept.own, ...placed.kept.rest],
    startOn: null,
  });

  return (
    <div className="flex min-w-0 flex-col gap-2" data-agent-choice="">
      <span
        className={`text-sm font-medium ${pageInkText}`}
        id={`${listId}-name`}
        data-page-chrome=""
      >
        {choice.label}
      </span>
      <SearchBox
        combobox={{
          activeId: list.active === undefined ? undefined : rowId(list.active),
          controls: listId,
          expanded: true,
        }}
        label={choice.filterLabel}
        maxLength={null}
        onBlur={() => list.setActive(null)}
        onChange={list.search}
        onKeyDown={list.keys}
        placeholder={choice.filterLabel}
        size="compact"
        value={list.query}
      />
      <PaletteScope name="page">
        <Listbox
          aria-labelledby={`${listId}-name`}
          className="max-h-72 min-w-0 scroll-p-1 overflow-y-auto p-1"
          id={listId}
        >
          {list.visible.map((target) => {
            const option = parties?.get(target)?.option;
            if (option === undefined) return null;
            return (
              <ListboxOption
                active={target === list.active}
                data-thread-party={target}
                id={rowId(target)}
                key={target}
                mark="check"
                onClick={() => choose(target)}
                selected={target === chosen}
                tabIndex={-1}
              >
                <span className="flex min-w-0 flex-col [overflow-wrap:anywhere]">
                  <span className="font-medium" data-author-text="">
                    {option.title}
                  </span>
                  <span className={`text-xs ${pageMutedText}`} data-author-text="">
                    <DetailAndSeen detail={option.detail} seen={option.lastSeen} />
                  </span>
                </span>
              </ListboxOption>
            );
          })}
        </Listbox>
      </PaletteScope>
    </div>
  );
}
