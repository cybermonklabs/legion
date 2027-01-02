import { useQueries, useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { createPortal } from "react-dom";
import { useLocation } from "react-router-dom";

import { whoAmIQuery } from "../../../api/queries";
import { usePanelFocusReturn } from "../../../components/panel-focus-return";
import { askOpenRun, runGoingOn } from "../open-ask";
import { usePanelCovers } from "../panel/panel-covers";
import { panelRun, panelState, subscribePanel } from "../panel/panel-store";
import { type Choices, choicesFit } from "../plan-card/plan-review";
import { planTitle } from "../plan-card/plan-rows";
import type { ChangePlan, ChangeRun } from "../plan-card/run-api";
import { runEnded, runGone } from "../plan-card/run-api";
import { runQuery } from "../plan-card/run-reads";
import {
  endSeen,
  forgetRun,
  type KeptRun,
  keptChoices,
  keptRuns,
  markGone,
  runIsGone,
  subscribeKeptRuns,
} from "../plan-card/run-store";
import { useRun, useRunRead } from "../plan-card/useRun";
import { FilingNotice } from "./FilingNotice";
import { type ChipKind, chipKind, chipWord } from "./going-words";
import { PagePlanBar } from "./PagePlanBar";
import { setPagePlan, useDrawnOnPage } from "./page-plan";
import { RunChip } from "./RunChip";
import { type NoticeHold, useHeldNotice } from "./useHeldNotice";

const BAR_PHASES: Readonly<Record<string, true>> = { landing: true, result: true, review: true };

type DrewHere = { readonly named: string; readonly path: string } | undefined;

const NO_CHOICES: Pick<Choices, "edits" | "ticks" | "values"> = {
  edits: {},
  ticks: {},
  values: {},
};

function choicesOf(
  id: string | undefined,
  plan: ChangePlan | undefined
): Pick<Choices, "edits" | "ticks" | "values"> {
  const kept = keptChoices(id);
  return kept !== undefined && plan !== undefined && choicesFit(kept, plan) ? kept : NO_CHOICES;
}

const URGENCY: Readonly<Record<ChipKind, number>> = {
  approval: 0,
  done: 3,
  failed: 1,
  stopped: 4,
  working: 2,
};

const OTHERS_READ_MS = 5_000;

const NO_KEPT: readonly KeptRun[] = [];

type AtSide = ReturnType<typeof panelRun>;

function shownAtSide(id: string, atSide: AtSide): boolean {
  return atSide !== undefined && (atSide.id === id || atSide.earlier.includes(id));
}

function useRanked(
  mine: readonly KeptRun[],
  atSide: AtSide
): { readonly first: string | undefined; readonly more: number } {
  const free = mine.filter((one) => !shownAtSide(one.id, atSide));
  const seen = useSyncExternalStore(subscribeKeptRuns, () =>
    free.map((one) => (endSeen(one.id) ? "1" : "0")).join("")
  );
  const reads = useQueries({
    queries: free.map((one) => ({
      ...runQuery(one.id),
      enabled: free.length > 1,
      refetchInterval: (query: { readonly state: { readonly data: ChangeRun | undefined } }) =>
        query.state.data === undefined || runEnded(query.state.data.state) ? false : OTHERS_READ_MS,
    })),
  });
  const gone = free
    .filter((_one, at) => runGone(reads[at]?.error))
    .map((one) => one.id)
    .join(" ");
  useEffect(() => {
    for (const id of gone.split(" ")) if (id !== "") markGone(id);
  }, [gone]);
  const kinds = free.map((one, at) => ({
    id: one.id,
    kind: seen[at] === "1" ? undefined : chipKind(reads[at]?.data),
  }));
  const shown = kinds.filter((one) => one.kind !== undefined);
  const first = shown.reduce<(typeof shown)[number] | undefined>(
    (best, one) =>
      best?.kind === undefined || (one.kind !== undefined && URGENCY[one.kind] < URGENCY[best.kind])
        ? one
        : best,
    undefined
  );
  return {
    first: first?.id ?? mine[0]?.id,
    more: first === undefined ? 0 : shown.length - 1,
  };
}

function titleOf(run: ChangeRun | undefined, typed: string, first: string | undefined): string {
  const rows = run?.plan?.rows ?? [];
  const words = rows.length > 0 ? planTitle(rows) : (first ?? run?.words ?? typed);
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

export const END_NOTICE_MS = 6_000;

const NOTICE_WORDS: Readonly<Partial<Record<ChipKind, string>>> = {
  approval: "Review",
  done: "Open",
  failed: "Open",
};

function useEndNotice(
  id: string | undefined,
  kind: ChipKind | undefined,
  quiet: boolean
): { readonly hold: NoticeHold; readonly shown: boolean } {
  const before = useRef<{ readonly id: string | undefined; readonly kind: ChipKind | undefined }>({
    id: undefined,
    kind: undefined,
  });
  const [notice, setNotice] = useState<string | undefined>(undefined);
  useEffect(() => {
    const was = before.current;
    before.current = { id, kind };
    if (quiet || id === undefined || kind === undefined || NOTICE_WORDS[kind] === undefined) return;
    if (was.id === id && was.kind === "working") setNotice(`${id}:${kind}`);
  }, [id, kind, quiet]);
  const shown = !quiet && notice !== undefined && notice === `${id}:${kind}`;
  const hold = useHeldNotice(shown, END_NOTICE_MS, () => setNotice(undefined));
  return { hold, shown };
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
  const atSide = useSyncExternalStore(subscribePanel, panelRun);
  const chipPlace = usePanelFocusReturn<HTMLParagraphElement>();
  const ranked = useRanked(
    login === undefined ? NO_KEPT : kept.filter((run) => run.login === login),
    atSide
  );
  const mine = kept.find((run) => run.id === ranked.first);
  const id = mine?.id;
  const covered = usePanelCovers();
  const atPanel = id !== undefined && shownAtSide(id, atSide);
  const hidden = barOpen || atPanel;
  const live = useRun(hidden ? undefined : id, login);
  const read = useRunRead(hidden ? id : undefined);
  const run = live.run ?? read.run;
  const plan = run?.plan ?? undefined;
  const firstTurn = mine?.earlier?.find((one) => !runIsGone(one));
  const firstRun = useRunRead(firstTurn).run;
  const first =
    firstTurn === undefined
      ? undefined
      : (mine?.facts?.runs.get(firstTurn)?.said[0] ?? firstRun?.words);
  useSyncExternalStore(subscribeKeptRuns, () => keptChoices(id));
  const seen = useSyncExternalStore(subscribeKeptRuns, () => endSeen(id));
  const panelOpen = useSyncExternalStore(subscribePanel, () => panelState().open);
  const kindNow = run === undefined || seen ? undefined : chipKind(run);
  const notice = useEndNotice(id, kindNow, hidden || barOpen || panelOpen);
  const goesOn = !atPanel && (kindNow === "working" || kindNow === "approval") ? id : undefined;
  useEffect(() => {
    runGoingOn(goesOn);
    return () => runGoingOn(undefined);
  }, [goesOn]);
  const { edits, ticks, values } = choicesOf(id, plan);
  useEffect(() => {
    setPagePlan(
      id === undefined || plan === undefined ? undefined : { edits, plan, runId: id, ticks, values }
    );
  }, [edits, id, plan, ticks, values]);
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
          edits,
          left: live.local.steps.filter((step) => step.kind === "left"),
          onOpen: () => {
            askOpenRun(id, "bar");
            onOpen();
          },
          phase: live.phase,
          plan,
          pressedEarly: live.pressedEarly,
          readable: live.readable,
          reject: live.reject,
          ticks,
          undo: run.undoable ? live.undoRun : undefined,
          undone: live.undo,
          values,
          waitsForChanges: live.waitsForChanges,
        }}
      />
    );
  }
  const kind = kindNow;
  const word = chipWord(run);
  if (kind === undefined || word === undefined) return null;
  const shown = (
    <RunChip
      hold={notice.hold}
      kind={kind}
      more={ranked.more}
      notice={notice.shown ? NOTICE_WORDS[kind] : undefined}
      onDismiss={runEnded(run.state) ? () => forgetRun(id) : undefined}
      onOpen={() => {
        askOpenRun(id, "bar");
        onOpen();
      }}
      place={chipPlace}
      title={titleOf(run, mine?.typed ?? "", first)}
      word={word}
    />
  );
  return host === null ? shown : createPortal(shown, host);
}
