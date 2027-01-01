import { Button } from "@legion/design/ui";
import { type ReactNode, useEffect, useState, useSyncExternalStore } from "react";
import { useNavigate } from "react-router-dom";
import { refusedOutright } from "../../../api/client";
import { newSendKey } from "../../../lib/send-key";
import { textPrimaryOnSurface } from "../../../theme/classes";
import { borderDefault, surfaceBg, textMutedOnSurface } from "../../../theme/shell-classes";
import { buildIssuePath } from "../../refs/page-routes";
import {
  filedIssue,
  filedTitle,
  leftOut,
  MAY_HAVE_BEEN_MADE,
  notFiledYetWords,
  unfiledReason,
  useFiling,
} from "../../search/new-issue";
import { keepAtSide } from "../panel/panel-store";
import { Spinner } from "../plan-card/plan-parts";
import { undoneWords, undoStateOf } from "../plan-card/result-words";
import { useRun } from "../plan-card/useRun";
import { errorWords } from "../run-states";
import {
  type Filing,
  forgetFiling,
  keepFiling,
  keepFilingAgain,
  keptFiling,
  subscribeFiling,
} from "./filing-store";
import { useHeldNotice } from "./useHeldNotice";

export const FILED_SHOWN_MS = 10_000;

const CARD = `pointer-events-auto flex w-full max-w-[min(28rem,calc(100vw-2rem))] items-center gap-3 rounded-lg border px-3 py-2 text-sm shadow-lg ${surfaceBg} ${borderDefault} ${textPrimaryOnSurface}`;

function filedWords(issue: string, title: string, notes: readonly string[]): string {
  const named = title === "" ? `Filed ${issue}.` : `Filed ${issue} “${title}”.`;
  return [named, ...notes].join(" ");
}

function Notice({
  filing,
  speak,
}: {
  readonly filing: Filing;
  readonly speak: (words: string) => void;
}): ReactNode {
  const navigate = useNavigate();
  const live = useRun(filing.run, filing.login);
  const [refused, setRefused] = useState<string | undefined>(undefined);
  const unanswered = filing.again?.lost === true;
  const filingAgain = useFiling();
  const run = live.run;
  const issue = filedIssue(run);
  const waiting = run?.state === "waiting" && run.plan?.state === "waiting";
  const ended = live.ended && run !== undefined;
  const filed = ended && issue !== "" && !waiting;
  const plan = run?.plan ?? undefined;
  const reversed =
    plan === undefined || live.undo === undefined
      ? undefined
      : {
          all: undoStateOf(plan.rows ?? [], plan, live.undo) === "all",
          said: undoneWords(plan.rows ?? [], plan, live.undo),
        };
  const undone = reversed?.all === true;
  const forget = () => forgetFiling(filing.run);
  const hold = useHeldNotice(filed, FILED_SHOWN_MS, forget, reversed?.said);
  const reason = refused ?? unfiledReason(run);
  const said = waiting
    ? notFiledYetWords((run.plan?.rows ?? []).length)
    : !ended
      ? ""
      : !filed
        ? unanswered
          ? MAY_HAVE_BEEN_MADE
          : reason === undefined
            ? "Dispatch filed no issue."
            : `Dispatch filed no issue: ${reason}`
        : undone
          ? `Filed ${issue} and closed it again.`
          : [
              filedWords(
                issue,
                filedTitle(run),
                leftOut(live.local.steps.map((step) => step.label))
              ),
              ...(reversed === undefined
                ? []
                : [reversed.said.endsWith(".") ? reversed.said : `${reversed.said}.`]),
            ].join(" ");
  useEffect(() => {
    if (said !== "") speak(said);
  }, [said, speak]);
  if (!ended && !waiting) {
    return (
      <div aria-busy="true" className={CARD} data-filing="working" data-testid="going-filing">
        <Spinner />
        <span className="min-w-0 flex-1 truncate">Filing in {filing.project}…</span>
      </div>
    );
  }
  if (waiting) {
    return (
      <div className={CARD} data-filing="waiting" data-testid="going-filing" {...hold}>
        <span className="min-w-0 flex-1">{said}</span>
        <Button
          onClick={() => {
            if (filing.login !== undefined) {
              keepAtSide({
                draft: "",
                earlier: [],
                id: filing.run,
                login: filing.login,
                place: filing.place,
                typed: "",
              });
            }
            forget();
          }}
          variant="secondary-compact"
        >
          Review
        </Button>
      </div>
    );
  }
  if (!filed) {
    return (
      <div className={CARD} data-filing="failed" data-testid="going-filing">
        <span className="min-w-0 flex-1">{said}</span>
        <Button
          onClick={() => {
            const key = filing.again?.key ?? newSendKey();
            const sent = filingAgain.send(
              {
                context: filing.context,
                login: filing.login,
                mode: filing.mode,
                words: filing.words,
              },
              key
            );
            if (sent === undefined) return;
            setRefused(undefined);
            keepFilingAgain(filing.run, { key, lost: false });
            sent.then(
              (started) => keepFiling({ ...filing, again: undefined, run: started.id }),
              (error: unknown) => {
                if (refusedOutright(error)) {
                  keepFilingAgain(filing.run, undefined);
                  setRefused(errorWords(error, "") || undefined);
                } else keepFilingAgain(filing.run, { key, lost: true });
              }
            );
          }}
          pending={filingAgain.busy}
          variant="secondary-compact"
        >
          Try again
        </Button>
        <button
          aria-label="Hide this notice"
          className={`-m-1 min-h-8 rounded px-2 ${textMutedOnSurface}`}
          onClick={forget}
          type="button"
        >
          ×
        </button>
      </div>
    );
  }
  return (
    <div className={CARD} data-filing="filed" data-testid="going-filing" {...hold}>
      <span className="min-w-0 flex-1">{said}</span>
      {undone ? null : (
        <Button
          onClick={() => {
            forget();
            void navigate(buildIssuePath({ key: issue, kind: "issue" }));
          }}
          variant="secondary-compact"
        >
          Open
        </Button>
      )}
      {reversed !== undefined || run?.undoable !== true ? null : (
        <Button onClick={live.undoRun} variant="secondary-compact">
          Undo
        </Button>
      )}
    </div>
  );
}

export function FilingNotice({ barOpen }: { readonly barOpen: boolean }): ReactNode {
  const filing = useSyncExternalStore(subscribeFiling, keptFiling);
  const [spoken, setSpoken] = useState("");
  if (filing === undefined && spoken !== "") setSpoken("");
  return (
    <>
      <p aria-live="polite" className="sr-only" data-testid="going-filing-spoken" role="status">
        {spoken}
      </p>
      {filing === undefined || barOpen ? null : (
        <Notice filing={filing} key={filing.run} speak={setSpoken} />
      )}
    </>
  );
}
