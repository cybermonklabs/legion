import { Button } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect } from "react";

import { newSendKey } from "../../lib/send-key";
import type { RunContext } from "../going/plan-card/run-api";
import { useRun } from "../going/plan-card/useRun";
import { filedIssue, filedTitle, fileNewIssue, leftOut } from "./new-issue";
import {
  barNoteClassName,
  type Offer,
  type OfferRow,
  type UnconfirmedPress,
  unconfirmedPress,
  useWordsState,
} from "./offer";

export const NEW_ISSUE_GROUP_ID = "search-group-new-issue";
export const NEW_ISSUE_OPTION_ID = "search-option-new-issue";

type OfferState =
  | { readonly kind: "making"; readonly words: string }
  | { readonly kind: "filing"; readonly run: string; readonly words: string }
  | UnconfirmedPress;

export type FileNewIssue = typeof fileNewIssue;

export function useNewIssueOffer({
  context,
  file = fileNewIssue,
  login,
  offered,
  onOpen,
  project,
  words,
}: {
  readonly context: RunContext;
  readonly file?: FileNewIssue;
  readonly login: string | undefined;
  readonly offered: boolean;
  readonly onOpen: (key: string) => void;
  readonly project: string | undefined;
  readonly words: string;
}): Offer | undefined {
  const queryClient = useQueryClient();
  const [here, setState] = useWordsState<OfferState>(words);
  const run = here?.kind === "filing" ? here.run : undefined;
  const live = useRun(run, login);
  const issue = filedIssue(live.run, live.local.filed);
  const undone = live.local.undo !== undefined;
  useEffect(() => {
    if (issue === "") return;
    void queryClient.invalidateQueries({ queryKey: ["issues"] });
  }, [issue, queryClient]);
  if (!offered || project === undefined) {
    return here === undefined
      ? undefined
      : { row: undefined, said: <FilingSaid issue={issue} state={here} /> };
  }
  const accept = () => {
    setState({ kind: "making", words });
    file({ context, key: newSendKey(), login, words }).then(
      (started) => setState({ kind: "filing", run: started.id, words }),
      (error: unknown) => {
        setState(unconfirmedPress(error, words, "the request did not reach Dispatch."));
      }
    );
  };
  const openRow: OfferRow | undefined =
    issue === "" || undone
      ? undefined
      : {
          id: NEW_ISSUE_OPTION_ID,
          kind: "offer",
          label: `Open ${issue}`,
          select: () => onOpen(issue),
        };
  return {
    row:
      here === undefined || here.kind === "refused" || here.kind === "stopped"
        ? {
            id: NEW_ISSUE_OPTION_ID,
            kind: "offer",
            label: `File as a new issue in ${project}: ${words}`,
            select: accept,
            step: { verb: `File as a new issue in ${project}`, words },
          }
        : openRow,
    said: (
      <FilingSaid
        issue={issue}
        notes={leftOut(live.local.steps)}
        onUndo={live.run?.undoable === true && !undone ? live.undoRun : undefined}
        reason={live.run?.stop_reason ?? undefined}
        state={here}
        title={filedTitle(live.run)}
        undone={undone}
        working={run !== undefined && !live.ended}
      />
    ),
  };
}

function FilingSaid({
  issue,
  notes = [],
  onUndo,
  reason,
  state,
  title = "",
  undone = false,
  working = false,
}: {
  readonly issue: string;
  readonly notes?: readonly string[];
  readonly onUndo?: (() => void) | undefined;
  readonly reason?: string | undefined;
  readonly state: OfferState | undefined;
  readonly title?: string;
  readonly undone?: boolean;
  readonly working?: boolean;
}): ReactNode {
  if (state === undefined) {
    return null;
  }
  if (state.kind === "refused") {
    return (
      <p className={barNoteClassName} data-testid="search-new-issue-said" role="alert">
        Could not make the issue: {state.refusal}
      </p>
    );
  }
  if (state.kind === "stopped") {
    return (
      <p className={barNoteClassName} data-testid="search-new-issue-said" role="alert">
        The issue may have been made. Open the project to see whether it was: pressing File as a new
        issue again files another one.
      </p>
    );
  }
  if (state.kind === "making" || (working && issue === "")) {
    return (
      <p className={barNoteClassName} role="status">
        Making the issue…
      </p>
    );
  }
  if (working) {
    return (
      <p className={barNoteClassName} role="status">
        Filing {title === "" ? issue : `“${title}” ${issue}`}…
      </p>
    );
  }
  if (issue === "") {
    return (
      <p className={barNoteClassName} data-testid="search-new-issue-said" role="alert">
        {reason === undefined || reason === ""
          ? "Dispatch filed no issue."
          : `Dispatch filed no issue: ${reason}`}
      </p>
    );
  }
  return (
    <div className={`${barNoteClassName} flex items-center justify-between gap-2`}>
      <span data-testid="search-new-issue-said" role="status">
        {undone
          ? `Filed ${issue} and closed it again.`
          : `Filed ${title === "" ? issue : `“${title}” ${issue}`}.`}
        {notes.map((note) => ` ${note}`).join("")}
      </span>
      {onUndo === undefined ? null : (
        <Button onClick={onUndo} variant="secondary">
          Undo
        </Button>
      )}
    </div>
  );
}
