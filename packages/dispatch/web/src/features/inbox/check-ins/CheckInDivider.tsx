import type { CheckInReminderView } from "@legion/contracts/dispatch-api-v2";
import { TextButton } from "@legion/design/ui";
import { type ReactNode, useId, useState } from "react";

import { Timestamp, timeTitle, useRelativeTimeTick } from "../../../components/list/age";
import { textMutedOnCanvas } from "../../../theme/classes";
import { AgentName } from "../../refs/AgentName";
import { DividerLine } from "./DividerLine";
import { checkInGroupWords, durationWords } from "./words";

function samePrompts(
  reminders: readonly CheckInReminderView[]
): readonly (readonly CheckInReminderView[])[] {
  const runs: CheckInReminderView[][] = [];
  for (const reminder of reminders) {
    const run = runs.at(-1);
    const last = run?.at(-1);
    const same = last?.text === reminder.text && last.session_id === reminder.session_id;
    if (run !== undefined && same) {
      run.push(reminder);
    } else {
      runs.push([reminder]);
    }
  }
  return runs;
}

function Unanswered({ at }: { at: string }): ReactNode {
  useRelativeTimeTick();
  return (
    <time dateTime={at} title={timeTitle(new Date(at))}>
      {durationWords(Date.now() - Date.parse(at))}
    </time>
  );
}

export function CheckInDivider({
  reminders,
  unanswered,
}: {
  reminders: readonly CheckInReminderView[];
  unanswered: boolean;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const listId = useId();
  const first = reminders[0];
  if (first === undefined) return null;
  return (
    <div data-check-in-count={reminders.length} data-check-in-line={first.id}>
      <DividerLine>
        <span className="flex min-w-0">
          <TextButton
            aria-controls={open ? listId : undefined}
            aria-expanded={open}
            onClick={() => setOpen((was) => !was)}
            tone="inherit"
            wrap
          >
            <span>
              {checkInGroupWords(reminders.length, unanswered)}{" "}
              {unanswered && reminders.length > 1 ? (
                <Unanswered at={first.recorded_at} />
              ) : (
                <Timestamp at={first.recorded_at} />
              )}
            </span>
          </TextButton>
        </span>
      </DividerLine>
      {open ? (
        <ol className={`mb-2 flex flex-col gap-2 text-xs ${textMutedOnCanvas}`} id={listId}>
          {samePrompts(reminders).map((run) => {
            const head = run[0];
            if (head === undefined) return null;
            return (
              <li data-check-in-reminder={head.id} data-check-in-times={run.length} key={head.id}>
                <p className="font-semibold">
                  {head.session_id === "" ? (
                    <AgentName actor={{ id: "dispatch", kind: "system" }} />
                  ) : (
                    <AgentName
                      inline
                      sessionId={head.session_id}
                      storedTitle={head.session_title === "" ? undefined : head.session_title}
                    />
                  )}{" "}
                  ·{" "}
                  {run.map((reminder, index) => (
                    <span key={reminder.id}>
                      {index === 0 ? null : ", "}
                      <Timestamp at={reminder.recorded_at} />
                    </span>
                  ))}
                </p>
                <p className="whitespace-pre-wrap [overflow-wrap:anywhere]" data-check-in-text="">
                  {head.text}
                </p>
              </li>
            );
          })}
        </ol>
      ) : null}
    </div>
  );
}
