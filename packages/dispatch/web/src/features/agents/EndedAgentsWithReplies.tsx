import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { userAgentStateQuery } from "../../api/queries";
import type { Agent } from "../../api/types";
import { useKept, useKeptRows, whileShown } from "../../components/kept";
import { LabelPill } from "../../components/Pill";
import { textMutedOnCanvas } from "../../theme/classes";
import { borderDefault, card } from "../../theme/shell-classes";
import { AgentName } from "../refs/AgentName";

import { unreadRepliesLabel } from "./unread";

/** One ended session that replied: its id, and how many of its replies the viewer has not read. */
type EndedRow = readonly [sessionID: string, unread: number];

/**
 * Sessions that answered the viewer and are no longer in the live list. The unread count sums
 * every session that replied, and a session often answers and then exits, so each of them keeps
 * a row here whose name links to its live view, where its replies are read: the badge is always
 * one the viewer can clear, and a reply is never lost because its session ended.
 *
 * Its replies are read elsewhere - another of the viewer's sessions - while the viewer may be
 * typing in a box of this page, so a row whose replies are read stays mounted and hidden where it
 * stood (`useKeptRows`), and the section stays, hidden, once it shows no row
 * (`components/kept.tsx`).
 */
export function EndedAgentsWithReplies({ live }: { live: readonly Agent[] }): ReactNode {
  const states = useQuery(userAgentStateQuery()).data ?? {};
  const ended: EndedRow[] = Object.entries(states)
    .map(([sessionID, state]) => [sessionID, state.unread_replies ?? 0] as const)
    .filter(
      ([sessionID, unread]) => unread > 0 && !live.some((agent) => agent.session_id === sessionID)
    );
  const rows = useKeptRows(ended, ([sessionID]) => sessionID);
  const section = useKept(ended.length === 0 ? undefined : true);
  if (section === undefined) return null;
  const title = "Replied, no longer connected";
  return (
    <section
      // A row kept last, hidden, gives the row before it no gap under it.
      className="mt-5 space-y-3 [&>:not(:has(~:not([hidden])))]:mb-0"
      hidden={section.hidden}
      {...whileShown(section, { "aria-label": title })}
    >
      <h2 className={`text-xs font-semibold uppercase ${textMutedOnCanvas}`}>{title}</h2>
      {rows.map(({ key, kept }) => (
        <article
          className={`flex flex-wrap items-center gap-x-3 gap-y-1 rounded-xl border px-3 py-1.5 ${card} ${borderDefault}`}
          hidden={kept.hidden}
          key={key}
        >
          <AgentName
            className="min-w-0 truncate text-sm font-semibold"
            sessionId={kept.value[0]}
            storedTitle={undefined}
          />
          <span className="ml-auto">
            <LabelPill selected>{unreadRepliesLabel(kept.value[1])}</LabelPill>
          </span>
        </article>
      ))}
    </section>
  );
}
