import { Button } from "@legion/design/ui";
import { useQueryClient } from "@tanstack/react-query";
import { type MouseEvent, type ReactNode, useEffect } from "react";

import { keepFiling } from "../going/page/filing-store";
import type { RunContext, RunPlace } from "../going/plan-card/run-api";
import { useRun } from "../going/plan-card/useRun";
import { type ApprovalMode, MODE_LABELS } from "../going/RunControls";
import { issueKeyParts } from "../refs/issue-key-parts";
import { buildIssuePath } from "../refs/page-routes";
import { isKeyOfAnotherRequest } from "../writes/keyed-write";
import {
  type FileNewIssue,
  filedIssue,
  fileNewIssue,
  MAY_HAVE_BEEN_MADE,
  modeSentAgain,
  notFiledYetWords,
  unfiledReason,
  useFiling,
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

export interface NewIssueOffer extends Offer<(shown: ApprovalMode | undefined) => ReactNode> {
  readonly file: (mode: ApprovalMode | undefined) => void;
}

function modeWords(mode: ApprovalMode | undefined): string {
  return mode === undefined ? "your saved setting" : MODE_LABELS[mode];
}

export function useNewIssueOffer({
  context,
  file = fileNewIssue,
  login,
  offered,
  onFiled,
  onOpen,
  onPlan,
  place,
  project,
  words,
}: {
  readonly context: RunContext;
  readonly file?: FileNewIssue;
  readonly login: string | undefined;
  readonly offered: boolean;
  readonly onFiled?: () => void;
  readonly onOpen: (key: string) => void;
  readonly onPlan?: (run: string) => void;
  readonly place: RunPlace;
  readonly project: string | undefined;
  readonly words: string;
}): NewIssueOffer | undefined {
  const queryClient = useQueryClient();
  const [here, setState] = useWordsState<OfferState>(words);
  const run = here?.kind === "filing" ? here.run : undefined;
  const live = useRun(run, login);
  const issue = filedIssue(live.run);
  const plan = live.run?.state === "waiting" ? live.run.plan : undefined;
  const waiting = plan?.state === "waiting" ? (plan.rows ?? []).length : undefined;
  const working =
    here?.kind === "making" || (run !== undefined && !live.ended && waiting === undefined);
  const filed = run !== undefined && live.ended && issue !== "" && waiting === undefined;
  useEffect(() => {
    if (issue === "") return;
    void queryClient.invalidateQueries({ queryKey: ["issues"] });
  }, [issue, queryClient]);
  useEffect(() => {
    if (filed) onFiled?.();
  }, [filed, onFiled]);
  const filing = useFiling(file);
  const { lost } = filing;
  const first =
    lost !== undefined && lost.login === login && lost.words === words ? lost : undefined;
  const accept = (mode: ApprovalMode | undefined) => {
    const sent = filing.send({ context, login, mode, words });
    if (sent === undefined) return;
    setState({ kind: "making", words });
    sent.then(
      (started) => {
        setState({ kind: "filing", run: started.id, words });
        keepFiling({ ...started.write, place, project: project ?? "", run: started.id });
      },
      (error: unknown) => {
        setState(
          isKeyOfAnotherRequest(error) && first !== undefined
            ? {
                kind: "refused",
                refusal: `Dispatch already has the first filing, sent with ${modeWords(first.mode)}, and ran nothing new.`,
                words,
              }
            : unconfirmedPress(error, words, "The request did not reach Dispatch.")
        );
      }
    );
  };
  const againWords = (shown: ApprovalMode | undefined) => {
    if (first === undefined || shown === undefined) return undefined;
    const sends = modeSentAgain(first.mode, shown);
    return sends === shown
      ? undefined
      : `Try again sends it with ${modeWords(sends)}, the mode it was first sent with.`;
  };
  const said = (shown: ApprovalMode | undefined) =>
    filed ? null : (
      <FilingSaid
        again={againWords(shown)}
        onOpen={onOpen}
        onPlan={run === undefined || onPlan === undefined ? undefined : () => onPlan(run)}
        onRetry={offered && project !== undefined ? () => accept(shown) : undefined}
        reason={unfiledReason(live.run)}
        state={working ? undefined : here}
        waiting={waiting}
      />
    );
  if (!offered || project === undefined) {
    return here === undefined ? undefined : { file: accept, row: undefined, said };
  }
  const row: OfferRow | undefined = working
    ? {
        busy: true,
        id: NEW_ISSUE_OPTION_ID,
        kind: "offer",
        label: `Filing in ${project}…`,
        select: () => undefined,
      }
    : here === undefined || here.kind === "refused" || here.kind === "unanswered"
      ? {
          id: NEW_ISSUE_OPTION_ID,
          kind: "offer",
          label: `File as a new issue in ${project}: ${words}`,
          select: () => accept(undefined),
          step: { verb: `File as a new issue in ${project}`, words },
        }
      : undefined;
  return { file: accept, row, said };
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
  return issueKeyParts(reason).map((part) =>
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

function Failed({
  again,
  children,
  onRetry,
}: {
  readonly again?: string | undefined;
  readonly children: ReactNode;
  readonly onRetry: (() => void) | undefined;
}): ReactNode {
  return (
    <div className={`${barNoteClassName} flex items-center justify-between gap-2`}>
      <p data-testid="search-new-issue-said" role="alert">
        {children}
        {again === undefined || onRetry === undefined ? null : ` ${again}`}
      </p>
      {onRetry === undefined ? null : (
        <Button onClick={onRetry} variant="secondary">
          Try again
        </Button>
      )}
    </div>
  );
}

function FilingSaid({
  again,
  onOpen,
  onPlan,
  onRetry,
  reason,
  state,
  waiting,
}: {
  readonly again: string | undefined;
  readonly onOpen: (key: string) => void;
  readonly onPlan?: (() => void) | undefined;
  readonly onRetry: (() => void) | undefined;
  readonly reason?: string | undefined;
  readonly state: OfferState | undefined;
  readonly waiting?: number | undefined;
}): ReactNode {
  if (state === undefined || state.kind === "making") {
    return null;
  }
  if (state.kind === "refused") {
    return (
      <Failed again={again} onRetry={onRetry}>
        Could not make the issue. {state.refusal}
      </Failed>
    );
  }
  if (state.kind === "unanswered") {
    return (
      <Failed again={again} onRetry={onRetry}>
        {MAY_HAVE_BEEN_MADE}
      </Failed>
    );
  }
  if (waiting !== undefined) {
    return (
      <div className={`${barNoteClassName} flex items-center justify-between gap-2`}>
        <span data-testid="search-new-issue-said" role="status">
          {notFiledYetWords(waiting)}
        </span>
        {onPlan === undefined ? null : (
          <Button onClick={onPlan} variant="secondary">
            Open the plan
          </Button>
        )}
      </div>
    );
  }
  return (
    <Failed onRetry={onRetry}>
      {reason === undefined || reason === "" ? (
        "Dispatch filed no issue."
      ) : (
        <>
          Dispatch filed no issue: <KeyedReason onOpen={onOpen} reason={reason} />
        </>
      )}
    </Failed>
  );
}
