import { Listbox, ListboxOption, PaletteScope } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useId, useMemo, useRef, useState } from "react";

import { issueCollaboratorsQuery } from "../../../api/queries";
import type { Message, MessageDeliveryMode } from "../../../api/types";
import { SearchBox } from "../../../components/SearchBox";
import { pageInkText, pageMutedText } from "../../../theme/shell-classes";
import { plainDelivery } from "../../conversation/delivery";
import { useCachedAgentText } from "../../refs/AgentName";
import { useAgentRows } from "../../refs/agent-registry";
import { type MentionOption, mentionOptions, stoppedRoleOptions } from "../../refs/party-options";
import { DetailAndSeen } from "../../refs/RefPickerList";
import { EVENT_FRESH } from "../../refs/reference-queries";
import { authorText, pageChrome } from "../page-structure";
import { THREADS_WORDS } from "../page-words";
import { MessageBox } from "./MessageBox";

interface Party {
  readonly option: MentionOption;
  readonly delivery: MessageDeliveryMode;
}

export function NewThread({
  issueKey,
  onSent,
}: {
  readonly issueKey: string;
  readonly onSent: (message: Message) => void;
}): ReactNode {
  const text = useCachedAgentText();
  const live = useAgentRows();
  const collaborators = useQuery({ ...issueCollaboratorsQuery(issueKey), ...EVENT_FRESH });
  const [chosen, setChosen] = useState<string>();
  const [filter, setFilter] = useState("");
  const listId = useId();
  const settled = !live.isPending && !collaborators.isPending;
  const stoppedNow = useMemo(
    () =>
      settled && live.current
        ? stoppedRoleOptions(live.agents, collaborators.data?.agents ?? [], text)
        : undefined,
    [collaborators.data, live.agents, live.current, settled, text]
  );
  const lastStopped = useRef<readonly MentionOption[]>([]);
  if (stoppedNow !== undefined) lastStopped.current = stoppedNow;
  const stopped = lastStopped.current;
  const parties = useMemo((): readonly Party[] => {
    if (!settled) return [];
    return [
      ...mentionOptions(live.agents, text).map((option) => ({
        delivery: plainDelivery([option.capabilities]),
        option,
      })),
      ...stopped.map((option) => ({ delivery: "aside" as const, option })),
    ];
  }, [live.agents, settled, stopped, text]);
  const party = parties.find((one) => one.option.target === chosen);
  const needle = filter.trim().toLocaleLowerCase();

  return (
    <div className="flex min-w-0 flex-col gap-3" data-new-thread="">
      <div className="flex min-w-0 flex-col gap-2">
        <span
          className={`text-sm font-medium ${pageInkText}`}
          id={`${listId}-name`}
          {...pageChrome}
        >
          {THREADS_WORDS.chooser}
        </span>
        <SearchBox
          className="w-full"
          combobox={{ controls: listId, expanded: true }}
          label={THREADS_WORDS.chooser_filter}
          maxLength={null}
          onChange={setFilter}
          placeholder={THREADS_WORDS.chooser_filter}
          size="compact"
          value={filter}
        />
        <PaletteScope name="page">
          <Listbox
            aria-labelledby={`${listId}-name`}
            className="max-h-72 min-w-0 scroll-p-1 overflow-y-auto p-1"
            id={listId}
          >
            {parties
              .filter(
                ({ option }) =>
                  needle === "" ||
                  option.title.toLocaleLowerCase().includes(needle) ||
                  option.detail.toLocaleLowerCase().includes(needle)
              )
              .map(({ option }) => (
                <ListboxOption
                  active={false}
                  data-thread-party={option.target}
                  key={option.target}
                  mark="check"
                  onClick={() => setChosen(option.target)}
                  selected={option.target === chosen}
                >
                  <span className="flex min-w-0 flex-col [overflow-wrap:anywhere]">
                    <span className="font-medium" {...authorText}>
                      {option.title}
                    </span>
                    <span className={`text-xs ${pageMutedText}`} {...authorText}>
                      <DetailAndSeen detail={option.detail} seen={option.lastSeen} />
                    </span>
                  </span>
                </ListboxOption>
              ))}
          </Listbox>
        </PaletteScope>
      </div>
      <div data-thread-box="new">
        <MessageBox
          address={
            party === undefined
              ? undefined
              : { thread: { delivery: party.delivery, target: party.option.target } }
          }
          autoFocus
          issueKey={issueKey}
          label={THREADS_WORDS.message_box}
          onSent={onSent}
          sendKey={["threads-new-thread", issueKey]}
        />
      </div>
    </div>
  );
}
