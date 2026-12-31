import { type ReactNode, useState } from "react";

import { PeoplePicker, peopleWith } from "../../components/PeoplePicker";
import { QueryError } from "../../components/QueryError";
import { usePageWords } from "../../components/tooltips";
import { badgeLow, badgePrimary, pageAvatar, pageLabelChip, pagePaneBg } from "../../theme/classes";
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
import { useIssueFieldRefusal } from "./issue-field-refusal";
import { useIssueAssignee } from "./useIssueAssignee";

const UNASSIGNED = "";

export function assigneeControlName(issueKey: string): string {
  return `Assignee of ${issueKey}`;
}

export function AssigneeControl({
  assignee: host,
  disabled = false,
  issueKey,
  variant = "badge",
}: {
  assignee: string | null;
  disabled?: boolean;
  issueKey: string;
  variant?: "badge" | "header";
}): ReactNode {
  const page = usePageWords();
  const [wanted, setWanted] = useState(false);
  const [open, setOpen] = useState(false);
  const write = useIssueAssignee(issueKey, host);
  const failure = write.error ?? `Could not update the assignee of ${issueKey}.`;
  useIssueFieldRefusal(write.failed && write.stopped === undefined ? failure : null);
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
  return (
    <>
      <span
        className={`${variant === "header" ? badgeSelectHeaderWrapper : page === null ? badgeSelectWrapper : badgeSelectPageWrapper} ${disabled ? "opacity-50" : ""}`}
        {...badgeReachHandlers(() => setWanted(true))}
      >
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
            variant === "header" ? badgeSelectHeaderTrigger : badgeSelectPageTrigger
          }
          value={value}
          wanted={wanted}
        >
          {variant === "header" ? (
            <span
              className={`inline-flex min-w-0 max-w-full items-center gap-1 text-sm leading-5 [overflow-wrap:anywhere] ${
                assignee === null ? pageQuietText : pageInkText
              }`}
              {...mark}
            >
              {assignee === null ? null : (
                <span
                  aria-hidden="true"
                  className={`inline-grid size-5 shrink-0 place-items-center rounded-full text-xs leading-5 font-semibold before:content-[attr(data-initial)] ${pageAvatar}`}
                  data-initial={assignee.charAt(0).toUpperCase()}
                />
              )}
              <span className="min-w-0 [overflow-wrap:anywhere]">{label}</span>
            </span>
          ) : (
            <span className={`${badgeSelectPageBadge} ${badgeTone}`} {...mark}>
              {label}
            </span>
          )}
        </PeoplePicker>
      </span>
      {write.failed ? (
        <QueryError
          message={failure}
          onRetry={write.retry}
          retrying={write.pending}
        />
      ) : null}
    </>
  );
}
