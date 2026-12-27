import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useId, useMemo, useState } from "react";

import { issueCollaboratorsQuery } from "../../../api/queries";
import type { CommentWithTrees, MessageDeliveryMode } from "../../../api/types";
import { SearchBox } from "../../../components/SearchBox";
import { pageFocusedRow, pageRowHoverBg } from "../../../theme/classes";
import { focusVisibleRing, pageInkText, pageMutedText } from "../../../theme/shell-classes";
import { plainDelivery } from "../../conversation/delivery";
import { useCachedAgentText } from "../../refs/AgentName";
import { useAgentRows } from "../../refs/agent-registry";
import { type MentionOption, mentionOptions, stoppedRoleOptions } from "../../refs/party-options";
import { DetailAndSeen } from "../../refs/RefPickerList";
import { EVENT_FRESH } from "../../refs/reference-target";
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
  readonly onSent: (comment: CommentWithTrees) => void;
}): ReactNode {
  const text = useCachedAgentText();
  const live = useAgentRows();
  const collaborators = useQuery({ ...issueCollaboratorsQuery(issueKey), ...EVENT_FRESH });
  const [chosen, setChosen] = useState<string>();
  const [filter, setFilter] = useState("");
  const listId = useId();
  const settled = !live.isPending && !collaborators.isPending;
  const parties = useMemo((): readonly Party[] => {
    if (!settled) return [];
    const stopped = live.current
      ? stoppedRoleOptions(live.agents, collaborators.data?.agents ?? [], text)
      : [];
    return [
      ...mentionOptions(live.agents, text).map((option) => ({
        delivery: plainDelivery([option.capabilities]),
        option,
      })),
      ...stopped.map((option) => ({ delivery: "aside" as const, option })),
    ];
  }, [collaborators.data, live.agents, live.current, settled, text]);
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
        <div
          aria-labelledby={`${listId}-name`}
          className="flex max-h-72 min-w-0 flex-col overflow-y-auto"
          id={listId}
          role="listbox"
        >
          {parties
            .filter(
              ({ option }) =>
                needle === "" ||
                option.title.toLocaleLowerCase().includes(needle) ||
                option.detail.toLocaleLowerCase().includes(needle)
            )
            .map(({ option }) => (
              <button
                aria-selected={option.target === chosen}
                className={`flex min-w-0 flex-col items-start rounded-[7px] px-2 py-1 text-left ${focusVisibleRing} ${option.target === chosen ? pageFocusedRow : pageRowHoverBg}`}
                data-thread-party={option.target}
                key={option.target}
                onClick={() => setChosen(option.target)}
                role="option"
                type="button"
              >
                <span
                  className={`min-w-0 text-sm font-medium [overflow-wrap:anywhere] ${pageInkText}`}
                  {...authorText}
                >
                  {option.title}
                </span>
                <span
                  className={`min-w-0 text-xs [overflow-wrap:anywhere] ${pageMutedText}`}
                  {...authorText}
                >
                  <DetailAndSeen detail={option.detail} seen={option.lastSeen} />
                </span>
              </button>
            ))}
        </div>
      </div>
      <div data-thread-box="new">
        <MessageBox
          party={
            party === undefined
              ? undefined
              : {
                  delivery: party.delivery,
                  target: party.option.target,
                  title: party.option.title,
                }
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
