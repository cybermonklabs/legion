import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { api } from "../../api/client";
import { newIssueSettingsQuery } from "../../api/queries";
import { stoppedWriteNote } from "../writes/keyed-write";
import { useWrites } from "../writes/useWrites";
import type { Writes } from "../writes/write-store";
import { type FiledIssue, fileNewIssue, type NewIssueWrite } from "./new-issue";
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
  | { readonly filed: FiledIssue | undefined; readonly kind: "made"; readonly words: string }
  | UnconfirmedPress;

interface NewIssueSaidProps {
  readonly state: OfferState | undefined;
}

export type FileNewIssue = (
  writes: Writes,
  write: NewIssueWrite
) => Promise<FiledIssue | undefined>;

export function useNewIssueOffer({
  file = fileNewIssue,
  firstMessage,
  offered,
  onOpen,
  project,
  words,
}: {
  readonly file?: FileNewIssue;
  readonly firstMessage: boolean;
  readonly offered: boolean;
  readonly onOpen: (key: string) => void;
  readonly project: string | undefined;
  readonly words: string;
}): Offer<NewIssueSaidProps> | undefined {
  const queryClient = useQueryClient();
  const writes = useWrites();
  const settings = useQuery({
    ...newIssueSettingsQuery(),
    enabled: offered && project !== undefined,
  });
  const [here, setState] = useWordsState<OfferState>(words);
  if (!offered || project === undefined || settings.data === undefined) {
    return here === undefined ? undefined : { row: undefined, said: { state: here } };
  }
  const filed = here?.kind === "made" ? here.filed : undefined;
  const accept = () => {
    setState({ kind: "making", words });
    api
      .getNewIssueSettings()
      .then((fresh) => file(writes, { firstMessage, project, settings: fresh, words }))
      .then(
        (made) => {
          void queryClient.invalidateQueries({ queryKey: ["issues"] });
          setState({ filed: made, kind: "made", words });
          if (made !== undefined && made.session !== "" && made.refused === undefined) {
            onOpen(made.issue.key);
          }
        },
        (error: unknown) => {
          setState(unconfirmedPress(error, words, "the write did not reach Dispatch."));
        }
      );
  };
  const openRow: OfferRow | undefined =
    filed === undefined
      ? undefined
      : {
          id: NEW_ISSUE_OPTION_ID,
          kind: "offer",
          label: `Open ${filed.issue.key}`,
          select: () => onOpen(filed.issue.key),
        };
  return {
    row:
      here === undefined || here.kind === "refused" || here.kind === "stopped"
        ? {
            id: NEW_ISSUE_OPTION_ID,
            kind: "offer",
            label: `Make a new issue from “${words}”`,
            select: accept,
          }
        : openRow,
    said: { state: here },
  };
}

export function NewIssueSaid({ state }: NewIssueSaidProps): ReactNode {
  if (state === undefined) {
    return null;
  }
  if (state.kind === "making") {
    return (
      <p className={barNoteClassName} role="status">
        Making the issue…
      </p>
    );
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
        {stoppedWriteNote("the new issue", "made", {
          anew: "Pressing Make a new issue again sends it as a new create.",
          stopped: state.stopped,
        })}
      </p>
    );
  }
  const filed = state.filed;
  if (filed === undefined) {
    return (
      <p className={barNoteClassName} data-testid="search-new-issue-said" role="status">
        The issue is made, and Dispatch had no answer naming it.
      </p>
    );
  }
  if (filed.refused !== undefined) {
    const { refused } = filed;
    return (
      <p className={barNoteClassName} data-testid="search-new-issue-said" role="alert">
        {refused.kind === "stopped"
          ? `${filed.issue.key} is made. ${stoppedWriteNote(refused.what, "made", {
              anew: `Nothing here makes it again: open ${filed.issue.key} to see whether it was.`,
              stopped: refused.stopped,
            })}`
          : `${filed.issue.key} is made; ${refused.what} was refused: ${refused.refusal}`}
      </p>
    );
  }
  return (
    <p className={barNoteClassName} data-testid="search-new-issue-said" role="status">
      {filed.session === ""
        ? `${filed.issue.key} is made. No conversation was started: this Dispatch names no session for a new issue.`
        : filed.firstMessage
          ? `${filed.issue.key} is made, and its first message went to the session ${filed.session}.`
          : `${filed.issue.key} is made and routed to the session ${filed.session}.`}
    </p>
  );
}
