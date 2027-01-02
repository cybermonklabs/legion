import { PersonAvatar } from "@legion/design/forms";
import { ChipText } from "@legion/design/ui";
import { type ReactNode, useState } from "react";

import { PeoplePicker, peopleWith } from "../../components/PeoplePicker";
import { QueryError } from "../../components/QueryError";
import { PagePalette, usePageWords } from "../../components/tooltips";
import { pageInkText, pageQuietText } from "../../theme/shell-classes";
import {
  badgeReachHandlers,
  badgeSelectHeaderWrapper,
  badgeSelectPageWrapper,
  badgeSelectWrapper,
} from "./badge-select";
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
  const assignee = write.shown;
  const value = assignee ?? UNASSIGNED;
  const label = assignee ?? page?.CONTROL_LABELS.unassigned ?? "Unassigned";
  const mark = assignee === null ? page?.pageChrome : page?.authorText;
  return (
    <>
      <span
        className={
          variant === "header"
            ? badgeSelectHeaderWrapper
            : page === null
              ? badgeSelectWrapper
              : badgeSelectPageWrapper
        }
        {...badgeReachHandlers(() => setWanted(true))}
      >
        <PeoplePicker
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
          triggerLook="bare"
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
              {assignee === null ? null : (
                <PersonAvatar solid value={{ kind: "person", name: assignee }} />
              )}
              <span className="min-w-0 [overflow-wrap:anywhere]">{label}</span>
            </span>
          ) : (
            <PagePalette>
              <ChipText
                label={label}
                marks={mark}
                tone={page === null && assignee !== null ? "info" : "label"}
                wrap
              />
            </PagePalette>
          )}
        </PeoplePicker>
      </span>
      {write.failed ? (
        <QueryError
          message={write.error ?? `Could not update the assignee of ${issueKey}.`}
          onRetry={write.retry}
          retrying={write.pending}
        />
      ) : null}
    </>
  );
}
