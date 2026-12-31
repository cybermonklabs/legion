import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useState,
  useSyncExternalStore,
} from "react";
import { createPortal } from "react-dom";
import { useLocation } from "react-router-dom";

import { whoAmIQuery } from "../../../api/queries";
import { askOpenRun } from "../open-ask";
import { usePanelCovers } from "../panel/panel-covers";
import { panelRun, subscribePanel } from "../panel/panel-store";
import { choicesFit, type Ticks } from "../plan-card/plan-review";
import type { ChangePlan, ChangeRun } from "../plan-card/run-api";
import { runEnded } from "../plan-card/run-api";
import {
  endSeen,
  forgetRun,
  keptChoices,
  keptRuns,
  seeEnd,
  subscribeKeptRuns,
} from "../plan-card/run-store";
import { useRun, useRunRead } from "../plan-card/useRun";
import { FilingNotice } from "./FilingNotice";
import { chipKind, chipWord } from "./going-words";
import { PagePlanBar } from "./PagePlanBar";
import { setPagePlan, useDrawnOnPage } from "./page-plan";
import { RunChip } from "./RunChip";

const NO_TICKS: Ticks = {};

const BAR_PHASES: Readonly<Record<string, true>> = { landing: true, result: true, review: true };

type DrewHere = { readonly named: string; readonly path: string } | undefined;

function ticksOf(id: string | undefined, plan: ChangePlan | undefined): Ticks {
  const kept = keptChoices(id);
  return kept !== undefined && plan !== undefined && choicesFit(kept, plan) ? kept.ticks : NO_TICKS;
}

function titleOf(run: ChangeRun | undefined, typed: string): string {
  const words = run?.words ?? typed;
  return words.length > 60 ? `${words.slice(0, 59)}…` : words;
}

export function GoingOnPage({
  barOpen,
  corner,
  onOpen,
}: {
  readonly barOpen: boolean;
  readonly corner?: RefObject<HTMLElement | null>;
  readonly onOpen: () => void;
}): ReactNode {
  const [host, setHost] = useState<HTMLElement | null>(null);
  useLayoutEffect(() => setHost(corner?.current ?? null), [corner]);
  const notice = <FilingNotice barOpen={barOpen} />;
  return (
    <>
      {host === null ? notice : createPortal(notice, host)}
      <RunOnPage barOpen={barOpen} host={host} onOpen={onOpen} />
    </>
  );
}

function RunOnPage({
  barOpen,
  host,
  onOpen,
}: {
  readonly barOpen: boolean;
  readonly host: HTMLElement | null;
  readonly onOpen: () => void;
}): ReactNode {
  const login = useQuery(whoAmIQuery()).data?.login;
  const kept = useSyncExternalStore(subscribeKeptRuns, keptRuns);
  const mine = login === undefined ? undefined : kept.find((run) => run.login === login);
  const id = mine?.id;
  const atSide = useSyncExternalStore(subscribePanel, panelRun);
  const covered = usePanelCovers();
  const hidden =
    barOpen ||
    (id !== undefined && atSide !== undefined && (atSide.id === id || atSide.earlier.includes(id)));
  const live = useRun(hidden ? undefined : id, login);
  const read = useRunRead(hidden ? id : undefined);
  const run = live.run ?? read.run;
  const plan = run?.plan ?? undefined;
  useSyncExternalStore(subscribeKeptRuns, () => keptChoices(id));
  const seen = useSyncExternalStore(subscribeKeptRuns, () => endSeen(id));
  const ended = run !== undefined && runEnded(run.state);
  useEffect(() => {
    if (hidden && ended && id !== undefined) seeEnd(id);
  }, [ended, hidden, id]);
  const ticks = ticksOf(id, plan);
  useEffect(() => {
    setPagePlan(id === undefined || plan === undefined ? undefined : { plan, runId: id, ticks });
  }, [id, plan, ticks]);
  useEffect(() => () => setPagePlan(undefined), []);
  const drawn = useDrawnOnPage();
  const { pathname } = useLocation();
  const [drewHere, setDrewHere] = useState<DrewHere>(undefined);
  const named = id === undefined || plan === undefined ? undefined : `${id}:${plan.plan}`;
  const inReview = live.phase === "review";
  useEffect(() => {
    setDrewHere((held) => {
      if (drawn.length > 0 && named !== undefined) {
        return held?.named === named && held.path === pathname ? held : { named, path: pathname };
      }
      return inReview ? undefined : held;
    });
  }, [drawn, inReview, named, pathname]);
  const drewThis = named !== undefined && drewHere?.named === named && drewHere.path === pathname;
  if (hidden || covered || id === undefined || run === undefined) return null;
  if (plan !== undefined && drewThis && BAR_PHASES[live.phase] === true) {
    return (
      <PagePlanBar
        model={{
          approve: live.approve,
          busy: live.local.busy,
          drawn: drawn.length,
          edits: live.edits,
          onOpen: () => {
            askOpenRun(id, "bar");
            onOpen();
          },
          phase: live.phase,
          plan,
          readable: live.readable,
          reject: live.reject,
          ticks,
          undo: run.undoable ? live.undoRun : undefined,
          undone: live.local.undo,
        }}
      />
    );
  }
  const kind = seen ? undefined : chipKind(run);
  const word = chipWord(run);
  if (kind === undefined || word === undefined) return null;
  const shown = (
    <RunChip
      kind={kind}
      onDismiss={runEnded(run.state) ? () => forgetRun(id) : undefined}
      onOpen={() => {
        askOpenRun(id, "bar");
        onOpen();
      }}
      title={titleOf(run, mine?.typed ?? "")}
      word={word}
    />
  );
  return host === null ? shown : createPortal(shown, host);
}
