import type { CommentWithTrees, MessageDeliveryMode } from "@legion/contracts";
import { Listbox, ListboxOption, PaletteScope, useListbox } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useId, useMemo, useRef, useState } from "react";

import { issueCollaboratorsQuery } from "../../api/queries";
import { SearchBox } from "../../components/SearchBox";
import { pageInkText, pageMutedText } from "../../theme/shell-classes";
import { plainDelivery } from "../conversation/delivery";
import { useCachedAgentText } from "../refs/AgentName";
import { useAgentRows } from "../refs/agent-registry";
import { type MentionOption, mentionOptions, stoppedRoleOptions } from "../refs/party-options";
import { DetailAndSeen } from "../refs/RefPickerList";
import { EVENT_FRESH } from "../refs/reference-queries";
import { MessageBox } from "./MessageBox";
import { MESSAGE_WORDS } from "./message-words";

interface Party {
  readonly option: MentionOption;
  readonly delivery: MessageDeliveryMode;
}

export function NewMessageThread({
  issueKey,
  onSent,
}: {
  readonly issueKey: string;
  readonly onSent: (comment: CommentWithTrees) => void;
}): ReactNode {
  const text = useCachedAgentText();
  const live = useAgentRows();
  const collaborators = useQuery({ ...issueCollaboratorsQuery(issueKey), ...EVENT_FRESH });
  const [chosen, setChosen] = useState<string>();
  const listId = useId();
  const settled = !live.isPending && !collaborators.isPending;
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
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
=======
  const options = useMemo(() => mentionOptions(live.agents, text), [live.agents, text]);
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  const parties = useMemo((): ReadonlyMap<string, Party> => {
    if (!settled) return new Map();
    const listed: readonly Party[] = [
      ...options.map((option) => ({ delivery: plainDelivery([option.capabilities]), option })),
      ...stopped.map((option) => ({ delivery: "aside" as const, option })),
    ];
    return new Map(listed.map((one) => [one.option.target, one]));
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
  }, [live.agents, settled, stopped, text]);
=======
  }, [collaborators.data, live.agents, live.current, options, settled, text]);
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  const party = chosen === undefined ? undefined : parties.get(chosen);
  const rowId = (target: string) => `${listId}-option-${encodeURIComponent(target)}`;
  const list = useListbox({
    labelOf: (target) => {
      const option = parties.get(target)?.option;
      return option === undefined ? target : `${option.title}\n${option.detail}`;
    },
    normalize: (words) => words.toLocaleLowerCase(),
    onMark: (target) =>
      document.getElementById(rowId(target))?.scrollIntoView({ block: "nearest" }),
    onPick: setChosen,
    options: [...parties.keys()],
    startOn: null,
  });

  return (
    <div className="flex min-w-0 flex-col gap-3" data-new-thread="">
      <div className="flex min-w-0 flex-col gap-2">
        <span
          className={`text-sm font-medium ${pageInkText}`}
          id={`${listId}-name`}
          data-page-chrome=""
        >
          {MESSAGE_WORDS.agent}
        </span>
        <SearchBox
          combobox={{
            activeId: list.active === undefined ? undefined : rowId(list.active),
            controls: listId,
            expanded: true,
          }}
          label={MESSAGE_WORDS.agent_filter}
          maxLength={null}
          onBlur={() => list.setActive(null)}
          onChange={list.search}
          onKeyDown={list.keys}
          placeholder={MESSAGE_WORDS.agent_filter}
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
              const option = parties.get(target)?.option;
              if (option === undefined) return null;
              return (
                <ListboxOption
                  active={option.target === list.active}
                  data-thread-party={option.target}
                  id={rowId(option.target)}
                  key={option.target}
                  mark="check"
                  onClick={() => setChosen(option.target)}
                  selected={option.target === chosen}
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
      <div data-thread-box="new">
        <MessageBox
          options={live.current ? options : []}
          party={
            party === undefined
              ? undefined
              : { delivery: party.delivery, target: party.option.target }
          }
          autoFocus
          issueKey={issueKey}
          label={MESSAGE_WORDS.box}
          onSent={onSent}
          sendKey={["threads-new-thread", issueKey]}
        />
      </div>
    </div>
  );
}
