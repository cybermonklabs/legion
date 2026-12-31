import { Button } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type MouseEvent, type ReactNode, useEffect } from "react";

import { newSendKey } from "../../lib/send-key";
import type { RunContext } from "../going/plan-card/run-api";
import { useRun } from "../going/plan-card/useRun";
import { buildIssuePath } from "../refs/page-routes";
import {
  filedIssue,
  filedTitle,
  fileNewIssue,
  leftOut,
  reasonParts,
  unfiledReason,
} from "./new-issue";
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
  listed = [],
  login,
  offered,
  onOpen,
  onPlan,
  project,
  words,
}: {
  readonly context: RunContext;
  readonly file?: FileNewIssue;
  readonly listed?: readonly string[];
  readonly login: string | undefined;
  readonly offered: boolean;
  readonly onOpen: (key: string) => void;
  readonly onPlan?: (run: string) => void;
  readonly project: string | undefined;
  readonly words: string;
}): Offer<NewIssueSaidProps> | undefined {
  const queryClient = useQueryClient();
  const [here, setState] = useWordsState<OfferState>(words);
  const run = here?.kind === "filing" ? here.run : undefined;
  const live = useRun(run, login);
  const issue = filedIssue(live.run);
  const undone = live.local.undo !== undefined;
  const plan = live.run?.state === "waiting" ? live.run.plan : undefined;
  useEffect(() => {
    if (issue === "") return;
    void queryClient.invalidateQueries({ queryKey: ["issues"] });
  }, [issue, queryClient]);
  const said = (
    <FilingSaid
      issue={issue}
      notes={leftOut(live.local.steps)}
      onOpen={onOpen}
      onPlan={run === undefined || onPlan === undefined ? undefined : () => onPlan(run)}
      onUndo={live.run?.undoable === true && !undone ? live.undoRun : undefined}
      reason={unfiledReason(live.run)}
      state={here}
      title={filedTitle(live.run)}
      undone={undone}
      waiting={plan?.state === "waiting" ? (plan.rows ?? []).length : undefined}
      working={run !== undefined && !live.ended}
    />
  );
  if (!offered || project === undefined) {
    return here === undefined ? undefined : { row: undefined, said };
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
    issue === "" || undone || listed.includes(issue)
      ? undefined
      : {
          doing: "to open",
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
    said,
  };
}

function KeyedReason({
  onOpen,
  reason,
}: {
  readonly onOpen: (key: string) => void;
  readonly reason: string;
}): ReactNode {
  const open = (event: MouseEvent<HTMLAnchorElement>, key: string) => {
    if (event.button !== 0 || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey) {
      return;
    }
    event.preventDefault();
    onOpen(key);
  };
  return reasonParts(reason).map((part) =>
    part.issue ? (
      <a
        className="dispatch-inline-link font-mono underline"
        href={buildIssuePath({ key: part.text, kind: "issue" })}
        key={part.at}
        onClick={(event) => open(event, part.text)}
      >
        {part.text}
      </a>
    ) : (
      <span key={part.at}>{part.text}</span>
    )
  );
}

function FilingSaid({
  issue,
  notes = [],
  onOpen,
  onPlan,
  onUndo,
  reason,
  state,
  title = "",
  undone = false,
  waiting,
  working = false,
}: {
  readonly issue: string;
  readonly notes?: readonly string[];
  readonly onOpen: (key: string) => void;
  readonly onPlan?: (() => void) | undefined;
  readonly onUndo?: (() => void) | undefined;
  readonly reason?: string | undefined;
  readonly state: OfferState | undefined;
  readonly title?: string;
  readonly undone?: boolean;
  readonly waiting?: number | undefined;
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
  if (state.kind === "filing" && waiting !== undefined) {
    return (
      <div className={`${barNoteClassName} flex items-center justify-between gap-2`}>
        <span data-testid="search-new-issue-said" role="status">
          {`Nothing is filed yet: a plan of ${waiting} ${waiting === 1 ? "change" : "changes"} waits for your approval.`}
        </span>
        {onPlan === undefined ? null : (
          <Button onClick={onPlan} variant="secondary">
            Open the plan
          </Button>
        )}
      </div>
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
        {reason === undefined || reason === "" ? (
          "Dispatch filed no issue."
        ) : (
          <>
            Dispatch filed no issue: <KeyedReason onOpen={onOpen} reason={reason} />
          </>
        )}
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
