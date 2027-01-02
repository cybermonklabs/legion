import { PersonAvatar } from "@legion/design/forms";
import { CONTROL_TARGET } from "@legion/design/ui";
import { type ReactNode, useState } from "react";

import { PeoplePicker, peopleWith } from "../../components/PeoplePicker";
import { QueryError } from "../../components/QueryError";
import { usePageWords } from "../../components/tooltips";
import { badgeLow, badgePrimary, pageLabelChip, pagePaneBg } from "../../theme/classes";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import {
  badgeReachHandlers,
  badgeSelectHeaderTrigger,
  badgeSelectHeaderWrapper,
  badgeSelectPageBadge,
  badgeSelectPageTrigger,
  badgeSelectPageWrapper,
  badgeSelectWrapper,
} from "./badge-select";
import { useIssueAssignee } from "./useIssueAssignee";

const UNASSIGNED = "";

export function assigneeControlName(issueKey: string): string {
  return `Assignee of ${issueKey}`;
}

export interface AssigneeControlFailure {
  readonly message: string;
  readonly retry: (() => void) | undefined;
  readonly retrying: boolean;
  readonly stopped: Error | undefined;
}

export function AssigneeControl({
  assignee: host,
  children: sayFailure,
  disabled = false,
  issueKey,
  variant = "badge",
}: {
  assignee: string | null;
  children?: (failure: AssigneeControlFailure) => ReactNode;
  disabled?: boolean;
  issueKey: string;
  variant?: "badge" | "header";
}): ReactNode {
  const page = usePageWords();
  const [wanted, setWanted] = useState(false);
  const [open, setOpen] = useState(false);
  const write = useIssueAssignee(issueKey, host);
  const assignee = write.shown;
  const value = assignee ?? UNASSIGNED;
  const tone = assignee === null ? badgeLow : badgePrimary;
  const badgeTone =
    page === null
      ? `${tone.bg} ${tone.text}`
      : assignee === null
        ? `${pagePaneBg} ${pageQuietText}`
        : pageLabelChip;
  const label = assignee ?? page?.CONTROL_LABELS.unassigned ?? "Unassigned";
  const mark = assignee === null ? page?.pageChrome : page?.authorText;
  const message = write.error ?? `Could not update the assignee of ${issueKey}.`;
  return (
    <>
      <span
        className={`${variant === "header" ? `${badgeSelectHeaderWrapper} gap-2` : page === null ? badgeSelectWrapper : badgeSelectPageWrapper} ${disabled ? "opacity-50" : ""}`}
        {...badgeReachHandlers(() => setWanted(true))}
      >
        {variant === "header" && assignee !== null ? (
          <PersonAvatar solid value={{ kind: "person", name: assignee }} />
        ) : null}
        <PeoplePicker
          chevron={false}
          disabled={disabled}
          label={assigneeControlName(issueKey)}
          mode="single"
          onOpenChange={setOpen}
          onPick={(picked) => {
            if (picked !== value) write.submit(picked === UNASSIGNED ? null : picked);
          }}
          open={open}
          optionLabel={(login) => (login === UNASSIGNED ? "Unassigned" : login)}
          rows={(logins) => [UNASSIGNED, ...peopleWith(assignee, logins)]}
          triggerClassName={
            variant === "header"
              ? `${badgeSelectHeaderTrigger} ${CONTROL_TARGET}`
              : badgeSelectPageTrigger
          }
          value={value}
          wanted={wanted}
        >
          {variant === "header" ? (
            <span
              className={`inline-flex min-w-0 max-w-full items-center gap-2 text-sm [overflow-wrap:anywhere] ${
                assignee === null ? pageQuietText : pageInkText
              }`}
              {...mark}
            >
              <span className="min-w-0 [overflow-wrap:anywhere]">{label}</span>
            </span>
          ) : (
            <span className={`${badgeSelectPageBadge} ${badgeTone}`} {...mark}>
              {label}
            </span>
          )}
        </PeoplePicker>
      </span>
      {!write.failed ? null : sayFailure === undefined ? (
        <QueryError message={message} onRetry={write.retry} retrying={write.pending} />
      ) : (
        sayFailure({ message, retry: write.retry, retrying: write.pending, stopped: write.stopped })
      )}
    </>
  );
}
